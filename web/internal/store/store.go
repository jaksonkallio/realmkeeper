// Package store persists ingested stats in Postgres.
package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"
	mpg "github.com/jaksonkallio/monotonic/pkg/store/postgres"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
)

type Store struct {
	pool   *pgxpool.Pool
	events *mpg.Store
}

// Open connects to Postgres. databaseURL is a libpq-style URL or DSN; any extra parameter such
// as search_path is passed through as a session setting.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting to postgres: %w", err)
	}
	return &Store{pool: pool, events: mpg.New(pool)}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Events is the world event log (Monotonic's events table).
func (s *Store) Events() *mpg.Store { return s.events }

// ProjectorBackend keeps Monotonic projectors' cursors (projector_state) in this database, and
// runs each projector batch in a transaction on it.
func (s *Store) ProjectorBackend() *mpg.ProjectorBackend { return mpg.NewProjectorBackend(s.pool) }

// Ingest stores one batch atomically: it updates the state tables and appends the batch's events
// to the world's log, in one transaction. Events whose id was already ingested are ignored, which
// makes a retried batch (the mod delivers at least once) a no-op instead of a double count.
func (s *Store) Ingest(ctx context.Context, b *ingest.Batch) (ingest.Result, error) {
	res := ingest.Result{Received: len(b.Events)}

	// READ COMMITTED, which appending to the log requires (see mpg.Store.AppendNextTx).
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Locking the worlds row first serializes batches for one world, which the faction diff
		// below relies on.
		if _, err := tx.Exec(ctx, `
			INSERT INTO worlds (world_id, server_id, mod_version) VALUES ($1, $2, $3)
			ON CONFLICT (world_id) DO UPDATE
			SET server_id = excluded.server_id, mod_version = excluded.mod_version, last_seen_at = now()`,
			b.WorldID, b.ServerID, nullIfEmpty(b.ModVersion)); err != nil {
			return fmt.Errorf("upserting world: %w", err)
		}

		fresh, dupes, err := claimEvents(ctx, tx, b)
		if err != nil {
			return err
		}
		res.Duplicates = dupes
		if len(fresh) == 0 {
			return nil
		}

		plan := ingest.Build(fresh)
		res.Stored = plan.Stored(len(fresh))
		res.Skipped = plan.Skipped

		if err := writeState(ctx, tx, b.WorldID, plan); err != nil {
			return err
		}
		factionEvents, err := writeGroupStates(ctx, tx, b.WorldID, plan)
		if err != nil {
			return err
		}

		// Last, because it holds the log's global lock until commit.
		pending := make([]monotonic.PendingEvent, 0, len(plan.Events)+len(factionEvents))
		for _, e := range plan.Events {
			pending = append(pending, events.New(b.WorldID, e.Type, e.Payload))
		}
		pending = append(pending, factionEvents...)
		if _, err := s.events.AppendNextTx(ctx, tx, pending...); err != nil {
			return fmt.Errorf("appending events: %w", err)
		}
		return nil
	})
	if err != nil {
		return ingest.Result{}, err
	}
	return res, nil
}

// claimEvents records the batch's event ids and returns only the events not seen before, in
// their original order. Events without an id can't be de-duplicated and are dropped.
func claimEvents(ctx context.Context, tx pgx.Tx, b *ingest.Batch) ([]ingest.Event, int, error) {
	ids := make([]string, 0, len(b.Events))
	for _, e := range b.Events {
		if e.ID != "" {
			ids = append(ids, e.ID)
		}
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO ingested_events (event_id, world_id)
		SELECT unnest($1::text[]), $2
		ON CONFLICT (event_id) DO NOTHING
		RETURNING event_id`, ids, b.WorldID)
	if err != nil {
		return nil, 0, fmt.Errorf("claiming event ids: %w", err)
	}
	claimed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, fmt.Errorf("claiming event ids: %w", err)
	}

	isNew := make(map[string]bool, len(claimed))
	for _, id := range claimed {
		isNew[id] = true
	}
	fresh := make([]ingest.Event, 0, len(claimed))
	for _, e := range b.Events {
		if isNew[e.ID] {
			fresh = append(fresh, e)
			delete(isNew, e.ID) // a repeat of the same id within this batch is a duplicate too
		}
	}
	return fresh, len(b.Events) - len(fresh), nil
}

// writeState queues the batch's state writes into one pgx batch: a single round trip, executed in
// order, so players exist before the rows that reference them.
func writeState(ctx context.Context, tx pgx.Tx, worldID string, p *ingest.Plan) error {
	batch := &pgx.Batch{}

	if p.World != nil {
		batch.Queue(`UPDATE worlds SET world_name = $2, seed = $3, game_version = $4,
			spawn_x = coalesce($5, spawn_x), spawn_z = coalesce($6, spawn_z) WHERE world_id = $1`,
			worldID, nullIfEmpty(p.World.WorldName), p.World.Seed, nullIfEmpty(p.World.GameVersion), p.World.SpawnX, p.World.SpawnZ)
	}

	if p.Realm != nil {
		if err := queueRealm(batch, worldID, p.Realm); err != nil {
			return err
		}
	}

	for _, uid := range p.SortedPlayerUIDs() {
		pl := p.Players[uid]
		batch.Queue(`
			INSERT INTO players (player_uid, name, first_seen_at, last_seen_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (player_uid) DO UPDATE SET
				name          = CASE WHEN excluded.last_seen_at >= players.last_seen_at THEN excluded.name ELSE players.name END,
				first_seen_at = LEAST(players.first_seen_at, excluded.first_seen_at),
				last_seen_at  = GREATEST(players.last_seen_at, excluded.last_seen_at)`,
			uid, pl.Name, pl.FirstSeen, pl.LastSeen)
		batch.Queue(`
			INSERT INTO world_players (world_id, player_uid, first_seen_at, last_seen_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (world_id, player_uid) DO UPDATE SET
				first_seen_at = LEAST(world_players.first_seen_at, excluded.first_seen_at),
				last_seen_at  = GREATEST(world_players.last_seen_at, excluded.last_seen_at)`,
			worldID, uid, pl.FirstSeen, pl.LastSeen)
	}

	for _, s := range p.Snapshots {
		x, y, z, dim := posArgs(s.Position)
		// One row per player per minute, holding the latest sample. The WHERE keeps a sample that
		// arrives late (an older one in a retried batch) from overwriting a newer one.
		batch.Queue(`
			INSERT INTO player_snapshots (world_id, player_uid, bucket, captured_at, event_id, game_total_days, x, y, z, dimension,
				game_mode, health, max_health, saturation)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (world_id, player_uid, bucket) DO UPDATE SET
				captured_at = excluded.captured_at, event_id = excluded.event_id, game_total_days = excluded.game_total_days,
				x = excluded.x, y = excluded.y, z = excluded.z, dimension = excluded.dimension,
				game_mode = excluded.game_mode, health = excluded.health, max_health = excluded.max_health,
				saturation = excluded.saturation
			WHERE excluded.captured_at > player_snapshots.captured_at`,
			worldID, s.PlayerUID, s.Bucket, s.OccurredAt, s.EventID, s.GameTotalDays, x, y, z, dim,
			nullIfEmpty(s.GameMode), s.Health, s.MaxHealth, s.Saturation)
	}

	if batch.Len() == 0 {
		return nil
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("writing state: %w", err)
	}
	return nil
}

// writeGroupStates replaces each player's group memberships with the batch's newest state, where
// it is newer than what is stored, and returns faction-joined and faction-left events for the
// difference. An older snapshot arriving late changes nothing. Batches for one world are
// serialized (each starts by upserting the worlds row), so the read-then-write can't interleave
// with another batch's.
func writeGroupStates(ctx context.Context, tx pgx.Tx, worldID string, p *ingest.Plan) ([]monotonic.PendingEvent, error) {
	uids := p.SortedGroupPlayerUIDs()
	if len(uids) == 0 {
		return nil, nil
	}

	type stored struct {
		observedAt *time.Time
		groups     map[int]bool
	}
	current := make(map[string]stored, len(uids))
	rows, err := tx.Query(ctx, `
		SELECT wp.player_uid, wp.groups_observed_at, coalesce(array_agg(m.group_uid) FILTER (WHERE m.group_uid IS NOT NULL), '{}')
		FROM world_players wp
		LEFT JOIN player_group_members m USING (world_id, player_uid)
		WHERE wp.world_id = $1 AND wp.player_uid = ANY($2)
		GROUP BY wp.player_uid, wp.groups_observed_at`, worldID, uids)
	if err != nil {
		return nil, fmt.Errorf("reading group memberships: %w", err)
	}
	var uid string
	var observedAt *time.Time
	var groups []int32
	if _, err := pgx.ForEachRow(rows, []any{&uid, &observedAt, &groups}, func() error {
		s := stored{observedAt: observedAt, groups: map[int]bool{}}
		for _, g := range groups {
			s.groups[int(g)] = true
		}
		current[uid] = s
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading group memberships: %w", err)
	}

	batch := &pgx.Batch{}
	var out []monotonic.PendingEvent
	for _, uid := range uids {
		state, was := p.Groups[uid], current[uid]
		if was.observedAt != nil && !state.ObservedAt.After(*was.observedAt) {
			continue
		}
		groups := append([]ingest.GroupMembership(nil), state.Groups...)
		sort.Slice(groups, func(i, j int) bool { return groups[i].GroupUID < groups[j].GroupUID })

		ids := make([]int32, len(groups))
		levels := make([]string, len(groups))
		now := map[int]bool{}
		for i, g := range groups {
			ids[i], levels[i] = int32(g.GroupUID), g.Level
			now[g.GroupUID] = true
			queueGroup(batch, worldID, state.ObservedAt, g)
			if !was.groups[g.GroupUID] {
				out = append(out, events.New(worldID, events.FactionJoined, events.FactionJoinedPayload{
					PlayerUID: uid, GroupUID: g.GroupUID, Level: g.Level, At: state.ObservedAt,
				}))
			}
		}
		left := make([]int, 0, len(was.groups))
		for g := range was.groups {
			if !now[g] {
				left = append(left, g)
			}
		}
		sort.Ints(left)
		for _, g := range left {
			out = append(out, events.New(worldID, events.FactionLeft, events.FactionLeftPayload{
				PlayerUID: uid, GroupUID: g, At: state.ObservedAt,
			}))
		}

		batch.Queue(`DELETE FROM player_group_members WHERE world_id = $1 AND player_uid = $2`, worldID, uid)
		batch.Queue(`
			INSERT INTO player_group_members (world_id, group_uid, player_uid, level)
			SELECT $1, g.uid, $2, g.level FROM unnest($3::int[], $4::text[]) AS g(uid, level)`,
			worldID, uid, ids, levels)
		batch.Queue(`UPDATE world_players SET groups_observed_at = $3 WHERE world_id = $1 AND player_uid = $2`,
			worldID, uid, state.ObservedAt)
	}
	if batch.Len() == 0 {
		return nil, nil
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("writing group memberships: %w", err)
	}
	return out, nil
}

// queueGroup upserts a group's name and heraldry as seen at observedAt; an older sighting
// arriving late leaves the newer one.
func queueGroup(batch *pgx.Batch, worldID string, observedAt time.Time, g ingest.GroupMembership) {
	name := g.Name
	if name == "" {
		name = fmt.Sprintf("Group %d", g.GroupUID)
	}
	batch.Queue(`
		INSERT INTO player_groups (world_id, group_uid, name, first_seen_at, last_seen_at,
			primary_color, secondary_color, crest, motto)
		VALUES ($1, $2, $3, $4, $4, $5, $6, $7, $8)
		ON CONFLICT (world_id, group_uid) DO UPDATE SET
			name            = CASE WHEN excluded.last_seen_at >= player_groups.last_seen_at THEN excluded.name ELSE player_groups.name END,
			primary_color   = CASE WHEN excluded.last_seen_at >= player_groups.last_seen_at THEN excluded.primary_color ELSE player_groups.primary_color END,
			secondary_color = CASE WHEN excluded.last_seen_at >= player_groups.last_seen_at THEN excluded.secondary_color ELSE player_groups.secondary_color END,
			crest           = CASE WHEN excluded.last_seen_at >= player_groups.last_seen_at THEN excluded.crest ELSE player_groups.crest END,
			motto           = CASE WHEN excluded.last_seen_at >= player_groups.last_seen_at THEN excluded.motto ELSE player_groups.motto END,
			first_seen_at   = LEAST(player_groups.first_seen_at, excluded.first_seen_at),
			last_seen_at    = GREATEST(player_groups.last_seen_at, excluded.last_seen_at)`,
		worldID, g.GroupUID, name, observedAt,
		nullIfEmpty(g.Style.PrimaryColor), nullIfEmpty(g.Style.SecondaryColor), nullIfEmpty(g.Style.Crest), nullIfEmpty(g.Style.Motto))
}

func posArgs(p *ingest.Position) (x, y, z, dim any) {
	if p == nil {
		return nil, nil, nil, nil
	}
	return p.X, p.Y, p.Z, p.Dimension
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
