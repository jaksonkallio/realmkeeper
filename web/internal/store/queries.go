package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Read models for the web frontend. They are shaped for display, not for the wire or for the
// ingest write path.

// ErrNotFound is returned when a requested world or player doesn't exist.
var ErrNotFound = errors.New("not found")

type World struct {
	WorldID     string
	ServerID    string
	Label       string // human name for the playthrough; may be empty
	WorldName   string // the save's own name; may be empty
	GameVersion string
	FirstSeenAt time.Time
	LastSeenAt  time.Time
	PlayerCount int
	// SpawnX and SpawnZ are the default spawn (from server_start), which the in-game HUD measures
	// coordinates from; nil until a server_start has been seen.
	SpawnX, SpawnZ *float64
}

// DisplayName is the label if set, otherwise the save's name, otherwise the id.
func (w World) DisplayName() string {
	switch {
	case w.Label != "":
		return w.Label
	case w.WorldName != "":
		return w.WorldName
	default:
		return w.WorldID
	}
}

const worldColumns = `w.world_id, w.server_id, coalesce(w.label, ''), coalesce(w.world_name, ''), coalesce(w.game_version, ''),
	w.first_seen_at, w.last_seen_at, (SELECT count(*) FROM world_players wp WHERE wp.world_id = w.world_id),
	w.spawn_x, w.spawn_z`

func scanWorld(row pgx.Row) (World, error) {
	var w World
	err := row.Scan(&w.WorldID, &w.ServerID, &w.Label, &w.WorldName, &w.GameVersion, &w.FirstSeenAt, &w.LastSeenAt, &w.PlayerCount,
		&w.SpawnX, &w.SpawnZ)
	return w, err
}

// ListWorlds returns every world, newest (by first sighting) first.
func (s *Store) ListWorlds(ctx context.Context) ([]World, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+worldColumns+` FROM worlds w ORDER BY w.first_seen_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("listing worlds: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (World, error) { return scanWorld(r) })
}

func (s *Store) GetWorld(ctx context.Context, worldID string) (World, error) {
	w, err := scanWorld(s.pool.QueryRow(ctx, `SELECT `+worldColumns+` FROM worlds w WHERE w.world_id = $1`, worldID))
	if errors.Is(err, pgx.ErrNoRows) {
		return World{}, ErrNotFound
	}
	if err != nil {
		return World{}, fmt.Errorf("getting world: %w", err)
	}
	return w, nil
}

// PlayerSummary is one player's standing in one world.
type PlayerSummary struct {
	UID         string
	Name        string
	FirstSeenAt time.Time
	LastSeenAt  time.Time // latest event of any kind

	// OnlineMinutes counts the minutes with a stored snapshot. Snapshots are only sent while a
	// player is connected, so this measures play time without trusting join/leave events.
	OnlineMinutes  int
	LastSnapshotAt *time.Time
	LastJoinAt     *time.Time
	LastLeaveAt    *time.Time

	// Latest sampled state.
	GameMode   string
	Health     *float64
	MaxHealth  *float64
	Saturation *float64

	// Latest position (absolute world coordinates), from the latest snapshot.
	LastX, LastZ  *float64
	LastDimension *int

	BlocksBroken    int64
	BlocksPlaced    int64
	CreaturesKilled int64
	ChatMessages    int64
	Deaths          int64
	PvPKills        int64
}

const playerSummaryQuery = `
SELECT wp.player_uid, p.name, wp.first_seen_at, wp.last_seen_at,
	snap.minutes, snap.last_at,
	(SELECT max(occurred_at) FROM player_joins j WHERE j.world_id = wp.world_id AND j.player_uid = wp.player_uid),
	(SELECT max(occurred_at) FROM player_leaves l WHERE l.world_id = wp.world_id AND l.player_uid = wp.player_uid),
	coalesce(latest.game_mode, ''), latest.health, latest.max_health, latest.saturation,
	latest.x, latest.z, latest.dimension,
	coalesce(c.broken, 0), coalesce(c.placed, 0), coalesce(c.killed, 0), coalesce(c.chat, 0),
	(SELECT count(*) FROM player_deaths d WHERE d.world_id = wp.world_id AND d.player_uid = wp.player_uid),
	(SELECT count(*) FROM player_deaths d WHERE d.world_id = wp.world_id AND d.killer_player_uid = wp.player_uid)
FROM world_players wp
JOIN players p USING (player_uid)
CROSS JOIN LATERAL (
	SELECT count(*)::int AS minutes, max(captured_at) AS last_at
	FROM player_snapshots s WHERE s.world_id = wp.world_id AND s.player_uid = wp.player_uid
) snap
LEFT JOIN LATERAL (
	SELECT game_mode, health, max_health, saturation, x, z, dimension
	FROM player_snapshots s WHERE s.world_id = wp.world_id AND s.player_uid = wp.player_uid
	ORDER BY bucket DESC LIMIT 1
) latest ON true
LEFT JOIN LATERAL (
	SELECT sum(count) FILTER (WHERE action = 'block_broken')    AS broken,
	       sum(count) FILTER (WHERE action = 'block_placed')    AS placed,
	       sum(count) FILTER (WHERE action = 'creature_killed') AS killed,
	       sum(count) FILTER (WHERE action = 'chat_message')    AS chat
	FROM player_action_counts c WHERE c.world_id = wp.world_id AND c.player_uid = wp.player_uid
) c ON true
WHERE wp.world_id = $1`

func scanPlayerSummary(row pgx.Row) (PlayerSummary, error) {
	var p PlayerSummary
	err := row.Scan(&p.UID, &p.Name, &p.FirstSeenAt, &p.LastSeenAt,
		&p.OnlineMinutes, &p.LastSnapshotAt, &p.LastJoinAt, &p.LastLeaveAt,
		&p.GameMode, &p.Health, &p.MaxHealth, &p.Saturation, &p.LastX, &p.LastZ, &p.LastDimension,
		&p.BlocksBroken, &p.BlocksPlaced, &p.CreaturesKilled, &p.ChatMessages, &p.Deaths, &p.PvPKills)
	return p, err
}

// ListPlayerSummaries returns every player who has been seen in the world.
func (s *Store) ListPlayerSummaries(ctx context.Context, worldID string) ([]PlayerSummary, error) {
	rows, err := s.pool.Query(ctx, playerSummaryQuery+` ORDER BY p.name`, worldID)
	if err != nil {
		return nil, fmt.Errorf("listing players: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlayerSummary, error) { return scanPlayerSummary(r) })
}

// PlayerSummaryByName looks a player up by name, case-insensitively. Vintage Story account names
// are unique, so the name is a stable enough key for URLs.
func (s *Store) PlayerSummaryByName(ctx context.Context, worldID, name string) (PlayerSummary, error) {
	p, err := scanPlayerSummary(s.pool.QueryRow(ctx, playerSummaryQuery+` AND lower(p.name) = lower($2)`, worldID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return PlayerSummary{}, ErrNotFound
	}
	if err != nil {
		return PlayerSummary{}, fmt.Errorf("getting player: %w", err)
	}
	return p, nil
}

// SeriesPoint is one stored snapshot (one per player per minute).
type SeriesPoint struct {
	At         time.Time
	Health     *float64
	MaxHealth  *float64
	Saturation *float64
}

// PlayerSeries returns the player's snapshots since the given time, oldest first.
func (s *Store) PlayerSeries(ctx context.Context, worldID, playerUID string, since time.Time) ([]SeriesPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT captured_at, health, max_health, saturation FROM player_snapshots
		WHERE world_id = $1 AND player_uid = $2 AND bucket >= $3
		ORDER BY bucket`, worldID, playerUID, since)
	if err != nil {
		return nil, fmt.Errorf("player series: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SeriesPoint, error) {
		var p SeriesPoint
		err := r.Scan(&p.At, &p.Health, &p.MaxHealth, &p.Saturation)
		return p, err
	})
}

// HourMinutes is how many snapshot minutes fell in one hour.
type HourMinutes struct {
	Hour    time.Time
	Minutes int
}

// PlayerHourlyMinutes returns online minutes per hour since the given time. Hours rather than
// days so the caller can group days in whatever timezone it displays in.
func (s *Store) PlayerHourlyMinutes(ctx context.Context, worldID, playerUID string, since time.Time) ([]HourMinutes, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT date_trunc('hour', bucket), count(*)::int FROM player_snapshots
		WHERE world_id = $1 AND player_uid = $2 AND bucket >= $3
		GROUP BY 1 ORDER BY 1`, worldID, playerUID, since)
	if err != nil {
		return nil, fmt.Errorf("player activity: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HourMinutes, error) {
		var h HourMinutes
		err := r.Scan(&h.Hour, &h.Minutes)
		return h, err
	})
}

type SubjectCount struct {
	Subject string
	Count   int64
}

// PlayerTopSubjects returns the player's most frequent subjects (block or creature codes) for
// one counter action.
func (s *Store) PlayerTopSubjects(ctx context.Context, worldID, playerUID, action string, limit int) ([]SubjectCount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT subject, sum(count) FROM player_action_counts
		WHERE world_id = $1 AND player_uid = $2 AND action = $3 AND subject <> ''
		GROUP BY subject ORDER BY sum(count) DESC, subject LIMIT $4`, worldID, playerUID, action, limit)
	if err != nil {
		return nil, fmt.Errorf("top subjects: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SubjectCount, error) {
		var sc SubjectCount
		err := r.Scan(&sc.Subject, &sc.Count)
		return sc, err
	})
}

type DeathRecord struct {
	At               time.Time
	DamageSource     string
	DamageType       string
	KillerEntityCode string
	KillerName       string // set for PvP deaths
}

// PlayerRecentDeaths returns the player's latest deaths, newest first.
func (s *Store) PlayerRecentDeaths(ctx context.Context, worldID, playerUID string, limit int) ([]DeathRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.occurred_at, coalesce(d.damage_source, ''), coalesce(d.damage_type, ''),
			coalesce(d.killer_entity_code, ''), coalesce(k.name, '')
		FROM player_deaths d LEFT JOIN players k ON k.player_uid = d.killer_player_uid
		WHERE d.world_id = $1 AND d.player_uid = $2
		ORDER BY d.occurred_at DESC LIMIT $3`, worldID, playerUID, limit)
	if err != nil {
		return nil, fmt.Errorf("recent deaths: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DeathRecord, error) {
		var d DeathRecord
		err := r.Scan(&d.At, &d.DamageSource, &d.DamageType, &d.KillerEntityCode, &d.KillerName)
		return d, err
	})
}

// GroupMember is one player's membership in one group (a faction on the site).
type GroupMember struct {
	GroupUID  int
	GroupName string
	PlayerUID string
	Level     string // "owner" (leader), "op" (officer) or "member"

	// The group's heraldry (palette and crest names, and a motto); empty when unset.
	PrimaryColor, SecondaryColor, Crest, Motto string

	// JoinedAt is when this membership was first seen (from player_group_history); nil if the
	// history doesn't have it.
	JoinedAt *time.Time
}

// ListGroupMembers returns every current group membership in the world.
func (s *Store) ListGroupMembers(ctx context.Context, worldID string) ([]GroupMember, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.group_uid, g.name, m.player_uid, m.level,
			coalesce(g.primary_color, ''), coalesce(g.secondary_color, ''), coalesce(g.crest, ''), coalesce(g.motto, ''),
			h.joined_at
		FROM player_group_members m JOIN player_groups g USING (world_id, group_uid)
		LEFT JOIN player_group_history h USING (world_id, group_uid, player_uid)
		WHERE m.world_id = $1
		ORDER BY g.name, m.group_uid, m.player_uid`, worldID)
	if err != nil {
		return nil, fmt.Errorf("listing group members: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GroupMember, error) {
		var m GroupMember
		err := r.Scan(&m.GroupUID, &m.GroupName, &m.PlayerUID, &m.Level, &m.PrimaryColor, &m.SecondaryColor, &m.Crest, &m.Motto, &m.JoinedAt)
		return m, err
	})
}

// PlayerMetrics is everything accolades are judged on, for one player in one world.
type PlayerMetrics struct {
	UID         string
	Name        string
	FirstSeenAt time.Time // in this world; breaks ties in favour of whoever was there first

	TravelBlocks   float64 // horizontal distance between consecutive minute snapshots
	BlocksPlaced   int64
	BlocksBroken   int64
	PvPKills       int64
	AnimalsSlain   int64
	MonstersSlain  int64
	CropsHarvested int64
	OresMined      int64
	MinutesPlayed  int
	DeepestY       *float64 // lowest Y seen in a snapshot; nil without any
	HighestY       *float64 // highest Y seen in a snapshot; nil without any
	MessagesSent   int64
	Deaths         int64
	FactionsJoined int64 // distinct factions (groups) ever belonged to in this world
	// The farthest north (lowest Z) and south (highest Z) reached in the overworld; nil without any.
	NorthmostZ, SouthmostZ *float64
}

// MetricsQuery says how to classify kills and filter travel. It lives with the accolade
// definitions; the store only runs it.
type MetricsQuery struct {
	MonsterCodes     []string // LIKE patterns for creature codes that count as monsters
	NonCreatureCodes []string // LIKE patterns for killable things that aren't creatures (dummies, boats)
	MaxStepBlocks    float64  // a longer jump between consecutive minutes is a teleport, not travel
	MaxStepGap       time.Duration
}

// AccoladeMetrics computes every player's metrics for the world in one query.
func (s *Store) AccoladeMetrics(ctx context.Context, worldID string, q MetricsQuery) ([]PlayerMetrics, error) {
	return s.AccoladeMetricsAsOf(ctx, worldID, q, nil)
}

// AccoladeMetricsAsOf computes the metrics as they stood at a past moment, counting only what
// happened before asOf (nil for now). The Chronicle replays standings with it.
func (s *Store) AccoladeMetricsAsOf(ctx context.Context, worldID string, q MetricsQuery, asOf *time.Time) ([]PlayerMetrics, error) {
	rows, err := s.pool.Query(ctx, `
		WITH wp AS (
			SELECT wp.player_uid, p.name, wp.first_seen_at
			FROM world_players wp JOIN players p USING (player_uid)
			WHERE wp.world_id = $1 AND ($6::timestamptz IS NULL OR wp.first_seen_at < $6)
		),
		counts AS (
			SELECT player_uid,
				sum(count) FILTER (WHERE action = 'block_placed') AS placed,
				sum(count) FILTER (WHERE action = 'chat_message') AS messages,
				sum(count) FILTER (WHERE action = 'block_broken') AS broken,
				sum(count) FILTER (WHERE action = 'block_broken' AND subject LIKE 'game:crop-%') AS crops,
				sum(count) FILTER (WHERE action = 'block_broken' AND subject LIKE 'game:ore-%') AS ores,
				sum(count) FILTER (WHERE action = 'creature_killed' AND subject LIKE ANY($2)) AS monsters,
				sum(count) FILTER (WHERE action = 'creature_killed' AND NOT (subject LIKE ANY($2)) AND NOT (subject LIKE ANY($3))) AS animals
			FROM player_action_counts WHERE world_id = $1 AND ($6::timestamptz IS NULL OR bucket < $6)
			GROUP BY player_uid
		),
		deaths AS (
			SELECT player_uid, count(*) AS deaths FROM player_deaths WHERE world_id = $1 AND ($6::timestamptz IS NULL OR occurred_at < $6) GROUP BY 1
		),
		factions AS (
			SELECT player_uid, count(*) AS joined FROM player_group_history WHERE world_id = $1 AND ($6::timestamptz IS NULL OR joined_at < $6) GROUP BY 1
		),
		pvp AS (
			SELECT killer_player_uid AS player_uid, count(*) AS kills
			FROM player_deaths
			WHERE world_id = $1 AND killer_player_uid IS NOT NULL AND killer_player_uid <> player_uid
				AND ($6::timestamptz IS NULL OR occurred_at < $6)
			GROUP BY 1
		),
		snaps AS (
			SELECT player_uid, count(*)::int AS minutes, min(y) AS deepest, max(y) AS highest,
				-- Other dimensions have their own coordinates; north and south are overworld only.
				min(z) FILTER (WHERE dimension = 0) AS northmost, max(z) FILTER (WHERE dimension = 0) AS southmost
			FROM player_snapshots WHERE world_id = $1 AND ($6::timestamptz IS NULL OR bucket < $6)
			GROUP BY 1
		),
		-- Distance between consecutive stored minutes. A step across an offline gap, a change of
		-- dimension, or an impossible jump (a teleport or respawn) isn't travel and is dropped.
		steps AS (
			SELECT player_uid,
				CASE WHEN dimension IS NOT DISTINCT FROM lag(dimension) OVER w
					AND bucket - lag(bucket) OVER w <= $5
				THEN sqrt(power(x - lag(x) OVER w, 2) + power(z - lag(z) OVER w, 2)) END AS d
			FROM player_snapshots
			WHERE world_id = $1 AND x IS NOT NULL AND z IS NOT NULL AND ($6::timestamptz IS NULL OR bucket < $6)
			WINDOW w AS (PARTITION BY player_uid ORDER BY bucket)
		),
		travel AS (
			SELECT player_uid, sum(d) AS blocks FROM steps WHERE d <= $4 GROUP BY 1
		)
		SELECT wp.player_uid, wp.name, wp.first_seen_at,
			coalesce(travel.blocks, 0), coalesce(counts.placed, 0), coalesce(counts.broken, 0),
			coalesce(pvp.kills, 0), coalesce(counts.animals, 0), coalesce(counts.monsters, 0),
			coalesce(counts.crops, 0), coalesce(counts.ores, 0), coalesce(snaps.minutes, 0), snaps.deepest,
			snaps.highest, coalesce(counts.messages, 0), coalesce(deaths.deaths, 0), coalesce(factions.joined, 0),
			snaps.northmost, snaps.southmost
		FROM wp
		LEFT JOIN counts USING (player_uid)
		LEFT JOIN pvp USING (player_uid)
		LEFT JOIN snaps USING (player_uid)
		LEFT JOIN travel USING (player_uid)
		LEFT JOIN deaths USING (player_uid)
		LEFT JOIN factions USING (player_uid)`,
		worldID, q.MonsterCodes, q.NonCreatureCodes, q.MaxStepBlocks, q.MaxStepGap, asOf)
	if err != nil {
		return nil, fmt.Errorf("accolade metrics: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlayerMetrics, error) {
		var m PlayerMetrics
		err := r.Scan(&m.UID, &m.Name, &m.FirstSeenAt, &m.TravelBlocks, &m.BlocksPlaced, &m.BlocksBroken,
			&m.PvPKills, &m.AnimalsSlain, &m.MonstersSlain, &m.CropsHarvested, &m.OresMined, &m.MinutesPlayed, &m.DeepestY,
			&m.HighestY, &m.MessagesSent, &m.Deaths, &m.FactionsJoined, &m.NorthmostZ, &m.SouthmostZ)
		return m, err
	})
}
