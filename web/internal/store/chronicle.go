package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The Chronicle's storage. Ingest (and the title judge) append facts to append-only logs; the
// chronicle package projects each log into chronicle_entries with a Monotonic projector. This file
// has the log readers, the writes those projectors make inside their transactions, and the reads
// the site makes of the result.

// logOrderLock serializes appends to every chronicle log, so seq order is commit order: a reader
// that has seen seq N can never later find a row below N. Without it, two transactions could take
// seqs 100 and 101, 101 could commit first, and a projector reading past 101 would skip 100 for
// good. The two-int4 form keeps clear of golang-migrate's bigint advisory lock; 0x524B4C47 is "RKLG".
const logOrderLock = `SELECT pg_advisory_xact_lock(1380666439, 1)`

// lockLogs takes logOrderLock until tx ends. Ingest takes it after its worlds row lock, and
// nothing takes them in the other order, so the two can't deadlock.
func lockLogs(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, logOrderLock); err != nil {
		return fmt.Errorf("locking chronicle logs: %w", err)
	}
	return nil
}

// Milestone kinds (player_milestones.kind).
const (
	MilestoneHours        = "hours"
	MilestoneBlocksPlaced = "placed"
)

// MilestoneThresholds are the running totals worth recording when first reached.
type MilestoneThresholds struct {
	Hours        []int64
	BlocksPlaced []int64
}

// Milestones are the thresholds ingest records. Adding one only affects totals reached from then
// on: facts already in the log are never revised.
var Milestones = MilestoneThresholds{
	Hours:        []int64{10, 25, 50, 100, 250, 500, 1000},
	BlocksPlaced: []int64{1000, 10000, 50000, 100000, 500000},
}

// --- The logs ---------------------------------------------------------------------------------

// Log reads one append-only log in seq order. It implements monotonic.EventLogReader[pgx.Tx, E].
type Log[E any] struct {
	// query selects the log's rows from an alias with a seq column; Log adds the WHERE and ORDER.
	query string
	scan  func(pgx.CollectableRow) (E, error)
}

// LoadEvents returns up to limit rows after seq afterCounter, oldest first. A limit of 0 is none.
// It reads through the projector's own transaction: reading on the pool instead would hold one
// connection while waiting for another, which deadlocks once as many projectors are updating as
// the pool has connections.
func (l Log[E]) LoadEvents(ctx context.Context, tx pgx.Tx, afterCounter int64, limit int) ([]E, error) {
	rows, err := tx.Query(ctx, l.query+` WHERE l.seq > $1 ORDER BY l.seq LIMIT nullif($2, 0)`, afterCounter, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, l.scan)
}

// LoggedDeath is a row of player_deaths.
type LoggedDeath struct {
	Seq              int64
	WorldID          string
	EventID          string
	At               time.Time
	PlayerUID        string
	KillerPlayerUID  string
	KillerEntityCode string
	DamageSource     string
	DamageType       string
}

func (d LoggedDeath) ProjectorCounter() int64 { return d.Seq }

func (s *Store) DeathLog() Log[LoggedDeath] {
	return Log[LoggedDeath]{query: `
		SELECT l.seq, l.world_id, l.event_id, l.occurred_at, l.player_uid, coalesce(l.killer_player_uid, ''),
			coalesce(l.killer_entity_code, ''), coalesce(l.damage_source, ''), coalesce(l.damage_type, '')
		FROM player_deaths l`,
		scan: func(r pgx.CollectableRow) (LoggedDeath, error) {
			var d LoggedDeath
			err := r.Scan(&d.Seq, &d.WorldID, &d.EventID, &d.At, &d.PlayerUID, &d.KillerPlayerUID, &d.KillerEntityCode, &d.DamageSource, &d.DamageType)
			return d, err
		}}
}

// Arrival is a row of player_arrivals.
type Arrival struct {
	Seq       int64
	WorldID   string
	PlayerUID string
	At        time.Time
	// FirstInWorld is true for the world's earliest arrival in the log, which is when the
	// Chronicle says the world began. WorldBegan is when this service first saw the world, or
	// this arrival if that was earlier: a world first seen in a batch of older events began no
	// later than the first of them.
	FirstInWorld bool
	WorldBegan   time.Time
}

func (a Arrival) ProjectorCounter() int64 { return a.Seq }

func (s *Store) ArrivalLog() Log[Arrival] {
	return Log[Arrival]{query: `
		SELECT l.seq, l.world_id, l.player_uid, l.arrived_at,
			NOT EXISTS (SELECT 1 FROM player_arrivals e WHERE e.world_id = l.world_id AND e.seq < l.seq),
			least(w.first_seen_at, l.arrived_at)
		FROM player_arrivals l JOIN worlds w USING (world_id)`,
		scan: func(r pgx.CollectableRow) (Arrival, error) {
			var a Arrival
			err := r.Scan(&a.Seq, &a.WorldID, &a.PlayerUID, &a.At, &a.FirstInWorld, &a.WorldBegan)
			return a, err
		}}
}

// FactionJoin is a row of player_group_history: a player first seen in a faction.
type FactionJoin struct {
	Seq       int64
	WorldID   string
	GroupUID  int
	PlayerUID string
	At        time.Time
	// Founder is true for the faction's first member in the log: they founded it.
	Founder bool
}

func (j FactionJoin) ProjectorCounter() int64 { return j.Seq }

func (s *Store) FactionJoinLog() Log[FactionJoin] {
	return Log[FactionJoin]{query: `
		SELECT l.seq, l.world_id, l.group_uid, l.player_uid, l.first_seen_at,
			NOT EXISTS (SELECT 1 FROM player_group_history e WHERE e.world_id = l.world_id AND e.group_uid = l.group_uid AND e.seq < l.seq)
		FROM player_group_history l`,
		scan: func(r pgx.CollectableRow) (FactionJoin, error) {
			var j FactionJoin
			err := r.Scan(&j.Seq, &j.WorldID, &j.GroupUID, &j.PlayerUID, &j.At, &j.Founder)
			return j, err
		}}
}

// Milestone is a row of player_milestones.
type Milestone struct {
	Seq       int64
	WorldID   string
	PlayerUID string
	Kind      string // MilestoneHours or MilestoneBlocksPlaced
	Threshold int64
	At        time.Time
}

func (m Milestone) ProjectorCounter() int64 { return m.Seq }

func (s *Store) MilestoneLog() Log[Milestone] {
	return Log[Milestone]{query: `
		SELECT l.seq, l.world_id, l.player_uid, l.kind, l.threshold, l.reached_at FROM player_milestones l`,
		scan: func(r pgx.CollectableRow) (Milestone, error) {
			var m Milestone
			err := r.Scan(&m.Seq, &m.WorldID, &m.PlayerUID, &m.Kind, &m.Threshold, &m.At)
			return m, err
		}}
}

// TitleChange is a row of title_changes: an accolade changing hands at a checkpoint.
type TitleChange struct {
	Seq               int64
	WorldID           string
	Accolade          string
	PlayerUID         string
	PreviousPlayerUID string // empty for the title's first holder
	At                time.Time
	Value             float64
}

func (c TitleChange) ProjectorCounter() int64 { return c.Seq }

func (s *Store) TitleChangeLog() Log[TitleChange] {
	return Log[TitleChange]{query: `
		SELECT l.seq, l.world_id, l.accolade, l.player_uid, coalesce(l.previous_player_uid, ''), l.checkpoint_at, l.value
		FROM title_changes l`,
		scan: func(r pgx.CollectableRow) (TitleChange, error) {
			var c TitleChange
			err := r.Scan(&c.Seq, &c.WorldID, &c.Accolade, &c.PlayerUID, &c.PreviousPlayerUID, &c.At, &c.Value)
			return c, err
		}}
}

// --- The title judge's log ----------------------------------------------------------------------

// TitleHolders returns who holds each title in the world, by accolade key, as the log has it, and
// the last checkpoint judged (nil if none has been).
func (s *Store) TitleHolders(ctx context.Context, worldID string) (map[string]string, *time.Time, error) {
	var through *time.Time
	err := s.pool.QueryRow(ctx, `SELECT judged_through FROM title_judging WHERE world_id = $1`, worldID).Scan(&through)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("title judging: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (accolade) accolade, player_uid FROM title_changes
		WHERE world_id = $1 ORDER BY accolade, checkpoint_at DESC`, worldID)
	if err != nil {
		return nil, nil, fmt.Errorf("title holders: %w", err)
	}
	holders := map[string]string{}
	var accolade, uid string
	_, err = pgx.ForEachRow(rows, []any{&accolade, &uid}, func() error {
		holders[accolade] = uid
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("title holders: %w", err)
	}
	return holders, through, nil
}

// RecordTitleCheckpoint appends the titles that changed hands at checkpoint at, and records it as
// judged, together, so a crash can't judge a checkpoint twice or skip one.
func (s *Store) RecordTitleCheckpoint(ctx context.Context, worldID string, at time.Time, changes []TitleChange) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if len(changes) > 0 {
			if err := lockLogs(ctx, tx); err != nil {
				return err
			}
		}
		for _, c := range changes {
			if _, err := tx.Exec(ctx, `
				INSERT INTO title_changes (world_id, accolade, player_uid, previous_player_uid, checkpoint_at, value)
				VALUES ($1, $2, $3, $4, $5, $6)`,
				worldID, c.Accolade, c.PlayerUID, nullIfEmpty(c.PreviousPlayerUID), at, c.Value); err != nil {
				return fmt.Errorf("recording title change: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO title_judging (world_id, judged_through) VALUES ($1, $2)
			ON CONFLICT (world_id) DO UPDATE SET judged_through = excluded.judged_through`, worldID, at); err != nil {
			return fmt.Errorf("recording judged checkpoint: %w", err)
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

// ChronicleProjectorVersion returns the logic version a chronicle projector's entries were built
// with; ok is false if none is recorded.
func (s *Store) ChronicleProjectorVersion(ctx context.Context, projector string) (version int, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT version FROM chronicle_projector_versions WHERE projector = $1`, projector).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("chronicle projector version: %w", err)
	}
	return version, true, nil
}

func (s *Store) SetChronicleProjectorVersion(ctx context.Context, projector string, version int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO chronicle_projector_versions (projector, version) VALUES ($1, $2)
		ON CONFLICT (projector) DO UPDATE SET version = excluded.version`, projector, version)
	if err != nil {
		return fmt.Errorf("setting chronicle projector version: %w", err)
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
