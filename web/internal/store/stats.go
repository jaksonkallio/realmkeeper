package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
	"github.com/jaksonkallio/realmkeeper/web/internal/projection"
)

// StatsTables are the tables the stats projection owns: everything the site's stats are read
// from, apart from state (snapshots, factions) that ingest keeps itself.
var StatsTables = []string{"player_action_counts", "player_joins", "player_leaves", "player_deaths", "player_group_history"}

// StatsName is the stats projector's name, under which Monotonic keeps its cursor.
const StatsName = "stats"

// StatsVersion is the stats projector's logic version: bump it whenever a change would derive
// different rows from the same events, and the stats tables are rebuilt on startup.
const StatsVersion = 1

// StatsProjector projects the world event log into the stats tables. changed, if set, is told
// which players' stats changed in each world, once the change is committed.
func StatsProjector(changed func(worldID string, playerUIDs []string)) projection.Def {
	type key struct{ world, player string }
	var touched []key
	seen := map[key]bool{}
	return projection.Def{
		Name: StatsName, Version: StatsVersion,
		Dispatch: StatsDispatch(func(worldID, playerUID string) {
			k := key{worldID, playerUID}
			if !seen[k] {
				seen[k] = true
				touched = append(touched, k)
			}
		}),
		Begin: func() { touched, seen = nil, map[key]bool{} },
		Committed: func() {
			if changed == nil {
				return
			}
			byWorld := map[string][]string{}
			var worlds []string
			for _, k := range touched {
				if _, ok := byWorld[k.world]; !ok {
					worlds = append(worlds, k.world)
				}
				byWorld[k.world] = append(byWorld[k.world], k.player)
			}
			for _, w := range worlds {
				changed(w, byWorld[w])
			}
		},
	}
}

// StatsDispatch is the stats projector's handlers. touched is told each player whose stats an
// event changed, inside the projector's transaction: it is only real once that commits.
func StatsDispatch(touched func(worldID, playerUID string)) *monotonic.Dispatch[pgx.Tx] {
	d := monotonic.NewDispatch[pgx.Tx]()
	on := func(eventType string, apply func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error)) {
		d.On(events.Aggregate, eventType, func(ctx context.Context, tx pgx.Tx, e monotonic.AggregateEvent) error {
			players, err := apply(ctx, tx, e.AggregateID, e.Event)
			if err != nil {
				return fmt.Errorf("projecting %s: %w", e.Event.Type, err)
			}
			for _, p := range players {
				touched(e.AggregateID, p)
			}
			return nil
		})
	}

	on(events.PlayerJoined, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.PlayerJoinedPayload](e)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO player_joins (event_id, world_id, player_uid, occurred_at, role) VALUES ($1, $2, $3, $4, $5)`,
			p.EventID, worldID, p.PlayerUID, p.At, nullIfEmpty(p.Role))
		return []string{p.PlayerUID}, err
	})
	on(events.PlayerLeft, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.PlayerLeftPayload](e)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO player_leaves (event_id, world_id, player_uid, occurred_at, reason, session_seconds) VALUES ($1, $2, $3, $4, $5, $6)`,
			p.EventID, worldID, p.PlayerUID, p.At, nullIfEmpty(p.Reason), p.SessionSeconds)
		return []string{p.PlayerUID}, err
	})
	on(events.PlayerDied, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.PlayerDiedPayload](e)
		if err != nil {
			return nil, err
		}
		x, y, z, dim := eventPosArgs(p.Position)
		_, err = tx.Exec(ctx, `
			INSERT INTO player_deaths (event_id, world_id, player_uid, occurred_at, x, y, z, dimension,
				damage_source, damage_type, killer_player_uid, killer_entity_code)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			p.EventID, worldID, p.PlayerUID, p.At, x, y, z, dim,
			nullIfEmpty(p.DamageSource), nullIfEmpty(p.DamageType), nullIfEmpty(p.KillerPlayerUID), nullIfEmpty(p.KillerEntityCode))
		touched := []string{p.PlayerUID}
		if p.KillerPlayerUID != "" && p.KillerPlayerUID != p.PlayerUID {
			touched = append(touched, p.KillerPlayerUID) // their kill count changed too
		}
		return touched, err
	})
	on(events.CreatureKilled, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.CreatureKilledPayload](e)
		if err != nil {
			return nil, err
		}
		return []string{p.PlayerUID}, addCount(ctx, tx, worldID, p.PlayerUID, ingest.ActionCreatureKilled, p.EntityCode, p.At, 1)
	})
	on(events.ChatMessageSent, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.ChatMessageSentPayload](e)
		if err != nil {
			return nil, err
		}
		return []string{p.PlayerUID}, addCount(ctx, tx, worldID, p.PlayerUID, ingest.ActionChatMessage, "", p.At, 1)
	})
	blocks := func(action string) func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		return func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
			p, err := monotonic.ParsePayload[events.BlocksPayload](e)
			if err != nil {
				return nil, err
			}
			minutes := make([]time.Time, len(p.Counts))
			codes := make([]string, len(p.Counts))
			counts := make([]int64, len(p.Counts))
			for i, c := range p.Counts {
				minutes[i], codes[i], counts[i] = c.Minute, c.Code, c.Count
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO player_action_counts (world_id, player_uid, action, subject, bucket, count)
				SELECT $1, $2, $3, c.code, c.minute, c.n FROM unnest($4::timestamptz[], $5::text[], $6::bigint[]) AS c(minute, code, n)
				ON CONFLICT (world_id, player_uid, action, subject, bucket) DO UPDATE
				SET count = player_action_counts.count + excluded.count`,
				worldID, p.PlayerUID, action, minutes, codes, counts)
			return []string{p.PlayerUID}, err
		}
	}
	on(events.BlocksPlaced, blocks(ingest.ActionBlockPlaced))
	on(events.BlocksBroken, blocks(ingest.ActionBlockBroken))
	on(events.FactionJoined, func(ctx context.Context, tx pgx.Tx, worldID string, e monotonic.AcceptedEvent) ([]string, error) {
		p, err := monotonic.ParsePayload[events.FactionJoinedPayload](e)
		if err != nil {
			return nil, err
		}
		// The first join is the one kept: a player who leaves and rejoins was a member since then.
		_, err = tx.Exec(ctx, `
			INSERT INTO player_group_history (world_id, group_uid, player_uid, joined_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, worldID, p.GroupUID, p.PlayerUID, p.At)
		return []string{p.PlayerUID}, err
	})

	d.OnTruncate(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `TRUNCATE `+joinIdents(StatsTables))
		return err
	})
	return d
}

// StatsCaughtUp reports whether the stats projection has projected every event logged so far
// that it reads, with no rebuild pending. It's false until the projector first runs.
func (s *Store) StatsCaughtUp(ctx context.Context) (bool, error) {
	var types []string
	for _, f := range StatsDispatch(func(string, string) {}).EventFilters() {
		types = append(types, f.EventType)
	}
	var caughtUp bool
	err := s.pool.QueryRow(ctx, `
		SELECT NOT p.truncate_requested AND NOT EXISTS (
			SELECT 1 FROM events e
			WHERE e.global_counter > p.global_counter AND e.aggregate_type = $2 AND e.event_type = ANY($3))
		FROM projector_state p WHERE p.projector_name = $1`, StatsName, events.Aggregate, types).Scan(&caughtUp)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stats caught up: %w", err)
	}
	return caughtUp, nil
}

func addCount(ctx context.Context, tx pgx.Tx, worldID, playerUID, action, subject string, at time.Time, n int64) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO player_action_counts (world_id, player_uid, action, subject, bucket, count)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (world_id, player_uid, action, subject, bucket) DO UPDATE
		SET count = player_action_counts.count + excluded.count`,
		worldID, playerUID, action, subject, at.Truncate(ingest.BlockBucket), n)
	return err
}

func eventPosArgs(p *events.Position) (x, y, z, dim any) {
	if p == nil {
		return nil, nil, nil, nil
	}
	return p.X, p.Y, p.Z, p.Dimension
}

func joinIdents(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += ", "
		}
		out += pgx.Identifier{n}.Sanitize()
	}
	return out
}
