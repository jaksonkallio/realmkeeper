package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
)

// The Chronicle's storage: what the judges read and append, the writes the chronicle projectors
// make inside their transactions, and the reads the site makes of the result.

// Milestone kinds: the subject of a milestone entry, and the start of its key.
const (
	MilestoneHours        = "hours"
	MilestoneBlocksPlaced = "placed"
)

// MilestoneThresholds are the running totals worth chronicling when first reached.
type MilestoneThresholds struct {
	Hours        []int64
	BlocksPlaced []int64
}

// Milestones are the thresholds chronicled. Changing them only affects totals reached from then
// on, unless the projector (or, for hours, the playtime judge's memory) is rebuilt.
var Milestones = MilestoneThresholds{
	Hours:        []int64{10, 25, 50, 100, 250, 500, 1000},
	BlocksPlaced: []int64{1000, 10000, 50000, 100000, 500000},
}

// --- The judges ---------------------------------------------------------------------------------

// TitleJudging returns who held each title in the world at the last checkpoint judged, by
// accolade key, and that checkpoint (nil if none has been).
func (s *Store) TitleJudging(ctx context.Context, worldID string) (map[string]string, *time.Time, error) {
	holders := map[string]string{}
	var through *time.Time
	err := s.pool.QueryRow(ctx, `SELECT judged_through, holders FROM title_judging WHERE world_id = $1`, worldID).Scan(&through, &holders)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("title judging: %w", err)
	}
	return holders, through, nil
}

// ErrTitleJudgingMoved is returned by RecordTitleCheckpoint when the world's last judged
// checkpoint is no longer the one the judge read: another instance judged it first.
var ErrTitleJudgingMoved = errors.New("title judging moved on")

// RecordTitleCheckpoint appends a title-changed event for each title that changed hands at
// checkpoint at, and records the checkpoint as judged with the holders after it, together, so a
// crash can't judge a checkpoint twice or skip one.
//
// prev is the checkpoint the judge read before deciding (nil for none). If another instance has
// recorded a checkpoint since, nothing is written and ErrTitleJudgingMoved is returned, so two
// instances can never append the same decision, or wind the checkpoint back.
func (s *Store) RecordTitleCheckpoint(ctx context.Context, worldID string, prev *time.Time, at time.Time, holders map[string]string, changes []events.TitleChangedPayload) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Under READ COMMITTED, a concurrent recorder's row lock makes this wait, then re-check
		// its condition against what that recorder committed.
		var tag pgconn.CommandTag
		var err error
		if prev == nil {
			tag, err = tx.Exec(ctx, `
				INSERT INTO title_judging (world_id, judged_through, holders) VALUES ($1, $2, $3)
				ON CONFLICT (world_id) DO NOTHING`, worldID, at, holders)
		} else {
			tag, err = tx.Exec(ctx, `
				UPDATE title_judging SET judged_through = $3, holders = $4
				WHERE world_id = $1 AND judged_through = $2`, worldID, *prev, at, holders)
		}
		if err != nil {
			return fmt.Errorf("recording judged checkpoint: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrTitleJudgingMoved
		}
		pending := make([]monotonic.PendingEvent, len(changes))
		for i, c := range changes {
			pending[i] = events.New(worldID, events.TitleChanged, c)
		}
		if _, err := s.events.AppendNextTx(ctx, tx, pending...); err != nil {
			return fmt.Errorf("appending title changes: %w", err)
		}
		return nil
	})
}

// PlaytimeReached returns each hours threshold a player in the world has reached that hasn't
// been recorded yet, earliest first. Play time is counted in stored snapshot minutes, like
// everywhere else on the site; a threshold is reached at the snapshot that completes it.
func (s *Store) PlaytimeReached(ctx context.Context, worldID string, thresholds []int64) ([]events.PlaytimeReachedPayload, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.player_uid, th, s.captured_at
		FROM (
			SELECT player_uid, captured_at, row_number() OVER (PARTITION BY player_uid ORDER BY bucket) AS minute
			FROM player_snapshots WHERE world_id = $1
		) s
		JOIN unnest($2::bigint[]) AS th ON s.minute = th * 60
		WHERE NOT EXISTS (SELECT 1 FROM playtime_milestones m WHERE m.world_id = $1 AND m.player_uid = s.player_uid AND m.hours = th)
		ORDER BY s.captured_at, s.player_uid, th`, worldID, thresholds)
	if err != nil {
		return nil, fmt.Errorf("playtime reached: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (events.PlaytimeReachedPayload, error) {
		var p events.PlaytimeReachedPayload
		err := r.Scan(&p.PlayerUID, &p.Hours, &p.At)
		return p, err
	})
}

// RecordPlaytime appends a playtime-reached event for each milestone not recorded yet, and
// remembers it, together.
func (s *Store) RecordPlaytime(ctx context.Context, worldID string, reached []events.PlaytimeReachedPayload) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var pending []monotonic.PendingEvent
		for _, r := range reached {
			tag, err := tx.Exec(ctx, `
				INSERT INTO playtime_milestones (world_id, player_uid, hours, reached_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT DO NOTHING`, worldID, r.PlayerUID, r.Hours, r.At)
			if err != nil {
				return fmt.Errorf("recording playtime milestone: %w", err)
			}
			if tag.RowsAffected() == 1 {
				pending = append(pending, events.New(worldID, events.PlaytimeReached, r))
			}
		}
		if _, err := s.events.AppendNextTx(ctx, tx, pending...); err != nil {
			return fmt.Errorf("appending playtime milestones: %w", err)
		}
		return nil
	})
}

// ChronicleCheckpoints returns the checkpoints (multiples of every since the Unix epoch) after
// after and at or before until that end an interval with any activity. Snapshots arrive for
// every minute anyone is online, and nothing can change the standings while nobody is.
func (s *Store) ChronicleCheckpoints(ctx context.Context, worldID string, after *time.Time, until time.Time, every time.Duration) ([]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT cp FROM (
			SELECT DISTINCT date_bin($4, bucket, 'epoch') + $4 AS cp FROM player_snapshots
			WHERE world_id = $1 AND ($2::timestamptz IS NULL OR bucket >= $2)
		) c WHERE cp <= $3 ORDER BY cp`, worldID, after, until, every)
	if err != nil {
		return nil, fmt.Errorf("chronicle checkpoints: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[time.Time])
}

// --- Writing entries, inside a projector's transaction ------------------------------------------

// ChronicleEntry is one entry to store. Empty strings are stored as NULL for the player columns.
type ChronicleEntry struct {
	Key            string
	Kind           string
	At             time.Time
	PlayerUID      string
	OtherPlayerUID string
	GroupUID       *int
	Subject        string
	Detail         string
	Value          *float64
}

// ChronicleTx writes chronicle_entries inside a projector's transaction, so the entries commit
// together with the projector's cursor.
type ChronicleTx struct{ tx pgx.Tx }

func NewChronicleTx(tx pgx.Tx) ChronicleTx { return ChronicleTx{tx} }

// Add stores entries, ignoring any whose key is already stored, and returns the keys that were new.
func (c ChronicleTx) Add(ctx context.Context, worldID string, entries []ChronicleEntry) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	b := &pgx.Batch{}
	for _, e := range entries {
		b.Queue(`
			INSERT INTO chronicle_entries
				(world_id, entry_key, kind, occurred_at, player_uid, other_player_uid, group_uid, subject, detail, value)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (world_id, entry_key) DO NOTHING
			RETURNING entry_key`,
			worldID, e.Key, e.Kind, e.At, nullIfEmpty(e.PlayerUID), nullIfEmpty(e.OtherPlayerUID), e.GroupUID, e.Subject, e.Detail, e.Value)
	}
	br := c.tx.SendBatch(ctx, b)
	var added []string
	for range entries {
		var key string
		err := br.QueryRow().Scan(&key)
		switch {
		case err == nil:
			added = append(added, key)
		case errors.Is(err, pgx.ErrNoRows): // already stored
		default:
			br.Close()
			return nil, fmt.Errorf("adding chronicle entry: %w", err)
		}
	}
	return added, br.Close()
}

// DeleteKinds deletes every world's entries of these kinds: a projector's truncate.
func (c ChronicleTx) DeleteKinds(ctx context.Context, kinds []string) error {
	if _, err := c.tx.Exec(ctx, `DELETE FROM chronicle_entries WHERE kind = ANY($1)`, kinds); err != nil {
		return fmt.Errorf("clearing chronicle entries: %w", err)
	}
	return nil
}

// Has reports whether an entry with this key is stored.
func (c ChronicleTx) Has(ctx context.Context, worldID, key string) (bool, error) {
	var ok bool
	err := c.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chronicle_entries WHERE world_id = $1 AND entry_key = $2)`, worldID, key).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("chronicle entry: %w", err)
	}
	return ok, nil
}

// AddBlocksPlaced adds n to the player's running total of blocks placed, and returns the total
// before and after.
func (c ChronicleTx) AddBlocksPlaced(ctx context.Context, worldID, playerUID string, n int64) (before, after int64, err error) {
	err = c.tx.QueryRow(ctx, `
		INSERT INTO chronicle_block_totals (world_id, player_uid, placed) VALUES ($1, $2, $3)
		ON CONFLICT (world_id, player_uid) DO UPDATE SET placed = chronicle_block_totals.placed + excluded.placed
		RETURNING placed`, worldID, playerUID, n).Scan(&after)
	if err != nil {
		return 0, 0, fmt.Errorf("counting blocks placed: %w", err)
	}
	return after - n, after, nil
}

// ClearBlockTotals forgets every running total: the milestones projector's truncate.
func (c ChronicleTx) ClearBlockTotals(ctx context.Context) error {
	if _, err := c.tx.Exec(ctx, `TRUNCATE chronicle_block_totals`); err != nil {
		return fmt.Errorf("clearing block totals: %w", err)
	}
	return nil
}

// RivalryToldSince reports whether an entry of this kind and subject between these two players
// (in either direction) was stored at or after since.
func (c ChronicleTx) RivalryToldSince(ctx context.Context, worldID, kind, subject, a, b string, since time.Time) (bool, error) {
	var told bool
	err := c.tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM chronicle_entries
			WHERE world_id = $1 AND kind = $2 AND subject = $3 AND occurred_at >= $6
				AND ((player_uid = $4 AND other_player_uid = $5) OR (player_uid = $5 AND other_player_uid = $4))
		)`, worldID, kind, subject, a, b, since).Scan(&told)
	if err != nil {
		return false, fmt.Errorf("chronicle rivalry: %w", err)
	}
	return told, nil
}

// ProjectorVersion returns the logic version a projector's tables were built with; ok is false
// if none is recorded.
func (s *Store) ProjectorVersion(ctx context.Context, projector string) (version int, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT version FROM projector_versions WHERE projector = $1`, projector).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("projector version: %w", err)
	}
	return version, true, nil
}

func (s *Store) SetProjectorVersion(ctx context.Context, projector string, version int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO projector_versions (projector, version) VALUES ($1, $2)
		ON CONFLICT (projector) DO UPDATE SET version = excluded.version`, projector, version)
	if err != nil {
		return fmt.Errorf("setting projector version: %w", err)
	}
	return nil
}

// --- Reading entries, for display ---------------------------------------------------------------

// ChronicleRecord is a stored entry with the names it mentions, for display.
type ChronicleRecord struct {
	Key            string
	Kind           string
	At             time.Time
	PlayerUID      string
	PlayerName     string
	OtherPlayerUID string
	OtherName      string
	GroupUID       *int
	// The faction's current name and heraldry; empty when the entry has none.
	GroupName                                  string
	PrimaryColor, SecondaryColor, Crest, Motto string
	Subject                                    string
	Detail                                     string
	Value                                      *float64
}

// ChronicleCursor marks a place in the Chronicle, newest first: the entries after it are older.
type ChronicleCursor struct {
	At  time.Time
	Key string
}

// chronicleRecordQuery selects entries with the names they mention; callers add the WHERE.
const chronicleRecordQuery = `
	SELECT e.entry_key, e.kind, e.occurred_at,
		coalesce(e.player_uid, ''), coalesce(p.name, ''), coalesce(e.other_player_uid, ''), coalesce(o.name, ''),
		e.group_uid, coalesce(g.name, ''), coalesce(g.primary_color, ''), coalesce(g.secondary_color, ''),
		coalesce(g.crest, ''), coalesce(g.motto, ''),
		e.subject, e.detail, e.value
	FROM chronicle_entries e
	LEFT JOIN players p ON p.player_uid = e.player_uid
	LEFT JOIN players o ON o.player_uid = e.other_player_uid
	LEFT JOIN player_groups g ON g.world_id = e.world_id AND g.group_uid = e.group_uid
	WHERE e.world_id = $1 `

func scanChronicleRecords(rows pgx.Rows) ([]ChronicleRecord, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChronicleRecord, error) {
		var c ChronicleRecord
		err := r.Scan(&c.Key, &c.Kind, &c.At, &c.PlayerUID, &c.PlayerName, &c.OtherPlayerUID, &c.OtherName,
			&c.GroupUID, &c.GroupName, &c.PrimaryColor, &c.SecondaryColor, &c.Crest, &c.Motto,
			&c.Subject, &c.Detail, &c.Value)
		return c, err
	})
}

// ListChronicle returns up to limit entries, newest first, older than before when it's set.
func (s *Store) ListChronicle(ctx context.Context, worldID string, before *ChronicleCursor, limit int) ([]ChronicleRecord, error) {
	var at *time.Time
	var key string
	if before != nil {
		at, key = &before.At, before.Key
	}
	rows, err := s.pool.Query(ctx, chronicleRecordQuery+`
		AND ($2::timestamptz IS NULL OR (e.occurred_at, e.entry_key) < ($2, $3))
		ORDER BY e.occurred_at DESC, e.entry_key DESC
		LIMIT $4`, worldID, at, key, limit)
	if err != nil {
		return nil, fmt.Errorf("listing chronicle: %w", err)
	}
	return scanChronicleRecords(rows)
}

// ChronicleRecordsByKey returns the entries with these keys, oldest first.
func (s *Store) ChronicleRecordsByKey(ctx context.Context, worldID string, keys []string) ([]ChronicleRecord, error) {
	rows, err := s.pool.Query(ctx, chronicleRecordQuery+`
		AND e.entry_key = ANY($2)
		ORDER BY e.occurred_at, e.entry_key`, worldID, keys)
	if err != nil {
		return nil, fmt.Errorf("chronicle records: %w", err)
	}
	return scanChronicleRecords(rows)
}
