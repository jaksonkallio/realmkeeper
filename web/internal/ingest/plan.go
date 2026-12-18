// Package ingest turns batches of mod events into rows for the stats store, and serves the HTTP
// endpoint the mod POSTs to.
package ingest

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/factions"
)

// A batch becomes two things:
//
//   - Events: what happened (joins, deaths, kills, blocks placed...), appended to the world's
//     event log (see internal/events). Blocks change too often for an event each, so a batch's
//     are counted per player per minute and block into one blocks-placed (or blocks-broken) event.
//   - State: what is true now (who exists, sampled player state, faction membership, the realm's
//     schedule), written to tables in the same transaction.
//
// The mapping from mod event type to these lives in Build.

// SnapshotBucket is the resolution player_snapshots are stored at: the latest sample per player
// per bucket is kept. The mod samples more often (every 5s by default) for live views; history
// doesn't need that resolution.
const SnapshotBucket = time.Minute

// BlockBucket is the resolution blocks are counted at, matching SnapshotBucket so counts and
// player state line up on the same timeline.
const BlockBucket = time.Minute

// Counted actions: the values of player_action_counts.action, which the stats projection fills
// from the event log.
const (
	ActionBlockBroken    = "block_broken"
	ActionBlockPlaced    = "block_placed"
	ActionCreatureKilled = "creature_killed"
	ActionChatMessage    = "chat_message"
)

// LogEvent is an event for the world's log: one of the events types and its payload.
type LogEvent struct {
	Type    string
	Payload any
}

// Snapshot is a sampled player state, for player_snapshots.
type Snapshot struct {
	EventID       string
	OccurredAt    time.Time
	GameTotalDays *float64
	Position      *Position
	PlayerUID     string
	Bucket        time.Time // OccurredAt truncated to SnapshotBucket
	GameMode      string
	Health        *float64
	MaxHealth     *float64
	Saturation    *float64
}

// WorldInfo carries descriptive fields from server_start, used to fill in the worlds row.
type WorldInfo struct {
	WorldName   string
	Seed        *int64
	GameVersion string
	// The default spawn, where the in-game HUD's coordinates are measured from; nil if not sent.
	SpawnX, SpawnZ *float64
}

// RealmReport is the realm's schedule as last reported in a batch. It replaces what is stored, provided it is newer.
type RealmReport struct {
	// ReportedAt is truncated to the microsecond, Postgres' precision, so the store can compare it with what it saved.
	ReportedAt time.Time
	Name       string
	Enforced   bool
	TimeZone   string
	StartsAt   *time.Time
	EndsAt     *time.Time
	Schedules  []RealmScheduleEntry
	// Sessions are the coming sessions with a known start, earliest first.
	Sessions []RealmSession
}

type RealmScheduleEntry struct {
	DaysOfWeek      []string
	DaysOfMonth     []int
	At              string
	DurationMinutes int
	Description     string
}

type RealmSession struct {
	StartsAt time.Time
	EndsAt   *time.Time // nil: open-ended
}

// GroupMembership is one group a player belongs to. Groups are Vintage Story's player groups,
// shown on the site as factions.
type GroupMembership struct {
	GroupUID int
	Name     string
	Level    string // "owner", "op" or "member"
	Style    GroupStyle
}

// GroupStyle is a faction's heraldry as the mod reports it: palette and crest names, which the
// site resolves (unknown names are ignored there), and a motto.
type GroupStyle struct {
	PrimaryColor   string
	SecondaryColor string
	Crest          string
	Motto          string
}

// GroupState is a player's complete group membership as of one snapshot. It replaces whatever
// was stored before, provided it is newer.
type GroupState struct {
	ObservedAt time.Time
	Groups     []GroupMembership
}

// PlayerSeen is the latest sighting of a player in the batch.
type PlayerSeen struct {
	Name      string
	FirstSeen time.Time
	LastSeen  time.Time
}

// Plan is everything one batch writes, already aggregated.
type Plan struct {
	// Events are what the batch says happened, for the world's log: its events in batch order,
	// then each player's blocks.
	Events []LogEvent

	World   *WorldInfo
	Players map[string]PlayerSeen // by player uid
	// Snapshots holds at most one sample per player per SnapshotBucket: the latest in the batch.
	Snapshots []Snapshot
	snapIdx   map[snapshotKey]int

	// Groups holds each player's latest group membership in the batch, by player uid. Only
	// snapshots that carry a groups field contribute.
	Groups map[string]GroupState

	// Realm is the latest realm_schedule in the batch, if any.
	Realm *RealmReport

	// Skipped counts events that were not stored: unknown types (likely a newer mod) or events
	// missing data they need. Keyed by "type: reason".
	Skipped map[string]int

	blocks map[blockKey]*blockTally
}

// Build classifies events into a Plan. It never fails: an event it cannot use is counted in
// Skipped and the rest are kept.
func Build(evs []Event) *Plan {
	p := &Plan{
		Players: map[string]PlayerSeen{},
		Skipped: map[string]int{},
		snapIdx: map[snapshotKey]int{},
		Groups:  map[string]GroupState{},
		blocks:  map[blockKey]*blockTally{},
	}
	for i := range evs {
		if err := p.add(&evs[i]); err != nil {
			p.Skipped[fmt.Sprintf("%s: %v", evs[i].Type, err)]++
		}
	}
	p.flushBlocks()
	return p
}

func (p *Plan) log(typ string, payload any) {
	p.Events = append(p.Events, LogEvent{Type: typ, Payload: payload})
}

func (p *Plan) add(e *Event) error {
	occ := events.Occurrence{EventID: e.ID, At: e.OccurredAt.UTC()}
	if e.GameTime != nil {
		days := e.GameTime.TotalDays
		occ.GameTotalDays = &days
	}
	if e.Position != nil {
		occ.Position = &events.Position{X: e.Position.X, Y: e.Position.Y, Z: e.Position.Z, Dimension: e.Position.Dimension}
	}

	// Server-level events have no player.
	switch e.Type {
	case TypeServerStart:
		var d ServerStartData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.World = &WorldInfo{WorldName: d.WorldName, Seed: d.Seed, GameVersion: d.GameVersion}
		if d.DefaultSpawn != nil {
			x, z := d.DefaultSpawn.X, d.DefaultSpawn.Z
			p.World.SpawnX, p.World.SpawnZ = &x, &z
		}
		p.log(events.ServerStarted, events.ServerStartedPayload{
			Occurrence: occ, GameVersion: d.GameVersion, WorldName: d.WorldName, Seed: d.Seed,
			SpawnX: p.World.SpawnX, SpawnZ: p.World.SpawnZ,
		})
		return nil
	case TypeServerStop:
		p.log(events.ServerStopped, events.ServerStoppedPayload{Occurrence: occ})
		return nil
	case TypeRealmSchedule:
		var d RealmScheduleData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.setRealm(occ.At, d)
		return nil
	}

	if !isKnownPlayerType(e.Type) {
		return fmt.Errorf("unknown event type")
	}
	if e.Player == nil || e.Player.UID == "" {
		return fmt.Errorf("missing player")
	}
	uid := e.Player.UID

	// Decode before recording anything, so an event skipped for bad data leaves no trace.
	switch e.Type {
	case TypePlayerFirstJoin:
		p.log(events.PlayerFirstJoined, events.PlayerFirstJoinedPayload{Occurrence: occ, PlayerUID: uid})

	case TypePlayerJoin:
		var d PlayerJoinData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.log(events.PlayerJoined, events.PlayerJoinedPayload{Occurrence: occ, PlayerUID: uid, Role: d.Role})

	case TypePlayerLeave:
		var d PlayerLeaveData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.log(events.PlayerLeft, events.PlayerLeftPayload{Occurrence: occ, PlayerUID: uid, Reason: d.Reason, SessionSeconds: d.SessionSeconds})

	case TypePlayerRespawn:
		p.log(events.PlayerRespawned, events.PlayerRespawnedPayload{Occurrence: occ, PlayerUID: uid})

	case TypePlayerDeath:
		var d PlayerDeathData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		died := events.PlayerDiedPayload{
			Occurrence: occ, PlayerUID: uid,
			DamageSource: d.DamageSource, DamageType: d.DamageType, PvP: d.PvP,
			KillerEntityCode: d.KillerEntityCode, SourceEntityCode: d.SourceEntityCode,
		}
		if d.KillerPlayer != nil && d.KillerPlayer.UID != "" {
			died.KillerPlayerUID = d.KillerPlayer.UID
			// The killer was online at that moment, so this counts as a genuine sighting of them.
			p.seePlayer(d.KillerPlayer, occ.At)
		}
		p.log(events.PlayerDied, died)

	case TypePlayerSnapshot:
		var d PlayerSnapshotData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.addSnapshot(Snapshot{
			EventID: e.ID, OccurredAt: occ.At, GameTotalDays: occ.GameTotalDays, Position: e.Position,
			PlayerUID: uid, Bucket: occ.At.Truncate(SnapshotBucket),
			GameMode: d.GameMode, Health: d.Health, MaxHealth: d.MaxHealth, Saturation: d.Saturation,
		})
		if d.Groups != nil {
			p.setGroups(uid, occ.At, *d.Groups)
		}

	case TypeBlockBroken:
		var d BlockBrokenData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.countBlock(uid, events.BlocksBroken, d.BlockCode, occ.At)

	case TypeBlockPlaced:
		var d BlockPlacedData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.countBlock(uid, events.BlocksPlaced, d.BlockCode, occ.At)

	case TypeCreatureKilled:
		var d CreatureKilledData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.log(events.CreatureKilled, events.CreatureKilledPayload{
			Occurrence: occ, PlayerUID: uid, EntityCode: d.EntityCode,
			DamageSource: d.DamageSource, DamageType: d.DamageType, SourceEntityCode: d.SourceEntityCode,
		})

	case TypeChatMessage:
		// Message text (when the mod sends it) is deliberately not kept.
		var d ChatMessageData
		if err := e.DecodeData(&d); err != nil {
			return err
		}
		p.log(events.ChatMessageSent, events.ChatMessageSentPayload{Occurrence: occ, PlayerUID: uid, ChannelID: d.ChannelID, Length: d.Length})
	}
	p.seePlayer(e.Player, occ.At)
	return nil
}

type blockKey struct {
	PlayerUID string
	Type      string // events.BlocksPlaced or events.BlocksBroken
}

type blockCountKey struct {
	Minute time.Time
	Code   string
}

type blockTally struct {
	first  time.Time
	counts map[blockCountKey]int64
}

func (p *Plan) countBlock(uid, typ, code string, at time.Time) {
	k := blockKey{uid, typ}
	t := p.blocks[k]
	if t == nil {
		t = &blockTally{first: at, counts: map[blockCountKey]int64{}}
		p.blocks[k] = t
	}
	if at.Before(t.first) {
		t.first = at
	}
	t.counts[blockCountKey{at.Truncate(BlockBucket), code}]++
}

// flushBlocks turns the batch's block tallies into events, one per player and type, in a stable
// order.
func (p *Plan) flushBlocks() {
	keys := make([]blockKey, 0, len(p.blocks))
	for k := range p.blocks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].PlayerUID != keys[j].PlayerUID {
			return keys[i].PlayerUID < keys[j].PlayerUID
		}
		return keys[i].Type > keys[j].Type // placed before broken
	})
	for _, k := range keys {
		t := p.blocks[k]
		payload := events.BlocksPayload{PlayerUID: k.PlayerUID, At: t.first}
		for ck, n := range t.counts {
			payload.Counts = append(payload.Counts, events.BlockCount{Minute: ck.Minute, Code: ck.Code, Count: n})
		}
		sort.Slice(payload.Counts, func(i, j int) bool {
			a, b := payload.Counts[i], payload.Counts[j]
			if !a.Minute.Equal(b.Minute) {
				return a.Minute.Before(b.Minute)
			}
			return a.Code < b.Code
		})
		p.log(k.Type, payload)
	}
	p.blocks = nil
}

func isKnownPlayerType(t string) bool {
	switch t {
	case TypePlayerFirstJoin, TypePlayerJoin, TypePlayerLeave, TypePlayerRespawn,
		TypePlayerDeath, TypePlayerSnapshot, TypeBlockBroken, TypeBlockPlaced,
		TypeCreatureKilled, TypeChatMessage:
		return true
	}
	return false
}

func (p *Plan) seePlayer(pl *Player, at time.Time) {
	seen, ok := p.Players[pl.UID]
	if !ok || at.Before(seen.FirstSeen) {
		seen.FirstSeen = at
	}
	if !ok || !at.Before(seen.LastSeen) {
		seen.Name = pl.Name
		seen.LastSeen = at
	}
	p.Players[pl.UID] = seen
}

type snapshotKey struct {
	PlayerUID string
	Bucket    time.Time
}

// addSnapshot keeps only the latest sample per player per bucket. The store applies the same rule
// against rows from earlier batches.
func (p *Plan) addSnapshot(s Snapshot) {
	k := snapshotKey{s.PlayerUID, s.Bucket}
	if i, ok := p.snapIdx[k]; ok {
		if s.OccurredAt.After(p.Snapshots[i].OccurredAt) {
			p.Snapshots[i] = s
		}
		return
	}
	p.snapIdx[k] = len(p.Snapshots)
	p.Snapshots = append(p.Snapshots, s)
}

// setGroups records a player's membership from a snapshot, keeping the newest in the batch.
func (p *Plan) setGroups(uid string, at time.Time, groups []SnapshotGroup) {
	if cur, ok := p.Groups[uid]; ok && !at.After(cur.ObservedAt) {
		return
	}
	state := GroupState{ObservedAt: at, Groups: []GroupMembership{}}
	seen := map[int]bool{}
	for _, g := range groups {
		switch g.Level {
		case "owner", "op", "member":
		default:
			continue // not a real membership (or a level this service doesn't know)
		}
		if seen[g.UID] {
			continue
		}
		seen[g.UID] = true
		state.Groups = append(state.Groups, GroupMembership{GroupUID: g.UID, Name: g.Name, Level: g.Level, Style: GroupStyle{
			PrimaryColor: g.PrimaryColor, SecondaryColor: g.SecondaryColor, Crest: g.Crest, Motto: factions.CleanMotto(g.Motto),
		}})
	}
	p.Groups[uid] = state
}

// SortedGroupPlayerUIDs returns the uids with a group state, in a stable order (see
// SortedPlayerUIDs).
func (p *Plan) SortedGroupPlayerUIDs() []string {
	uids := make([]string, 0, len(p.Groups))
	for uid := range p.Groups {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	return uids
}

// SortedPlayerUIDs returns player uids in a stable order. Concurrent batches upsert rows in the
// same order so they can't deadlock on each other.
func (p *Plan) SortedPlayerUIDs() []string {
	uids := make([]string, 0, len(p.Players))
	for uid := range p.Players {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	return uids
}

// Stored is how many events the plan writes somewhere (everything not skipped).
func (p *Plan) Stored(total int) int {
	skipped := 0
	for _, n := range p.Skipped {
		skipped += n
	}
	return total - skipped
}

// setRealm keeps the newest realm_schedule in the batch.
func (p *Plan) setRealm(at time.Time, d RealmScheduleData) {
	at = at.Truncate(time.Microsecond)
	if p.Realm != nil && !at.After(p.Realm.ReportedAt) {
		return
	}
	r := &RealmReport{
		ReportedAt: at, Name: strings.TrimSpace(d.Realm), Enforced: d.Enforced, TimeZone: d.TimeZone,
		StartsAt: utcPtr(d.StartsAt), EndsAt: utcPtr(d.EndsAt),
		Schedules: []RealmScheduleEntry{}, Sessions: []RealmSession{},
	}
	for _, s := range d.Schedules {
		r.Schedules = append(r.Schedules, RealmScheduleEntry{DaysOfWeek: s.DaysOfWeek, DaysOfMonth: s.DaysOfMonth, At: s.At, DurationMinutes: s.DurationMinutes, Description: s.Description})
	}
	seen := map[time.Time]bool{}
	for _, s := range d.Sessions {
		// A session with no start is the open-ended stretch of a realm with no Start bound: the
		// realm's bounds already say it.
		if s.StartsAt == nil || (s.EndsAt != nil && !s.EndsAt.After(*s.StartsAt)) {
			continue
		}
		start := s.StartsAt.UTC().Truncate(time.Microsecond)
		if seen[start] {
			continue
		}
		seen[start] = true
		r.Sessions = append(r.Sessions, RealmSession{StartsAt: start, EndsAt: utcPtr(s.EndsAt)})
	}
	sort.Slice(r.Sessions, func(i, j int) bool { return r.Sessions[i].StartsAt.Before(r.Sessions[j].StartsAt) })
	p.Realm = r
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC().Truncate(time.Microsecond)
	return &u
}
