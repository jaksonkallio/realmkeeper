// Package events defines the world event log: everything that happens in a world, as Monotonic
// events on the world's aggregate. Ingest appends what the game reports, the judges append what
// they decide (titles, playtime milestones), and every read model is a projection of the log.
//
// Events are facts: once appended they are never changed. Payloads only ever gain fields, and
// readers must accept events written before a field existed, because the log is replayed forever.
package events

import (
	"time"

	"github.com/jaksonkallio/monotonic/pkg/monotonic"
)

// Aggregate is the aggregate type every event is appended to. Its id is the world id, so a
// world's history is one stream.
const Aggregate = "world"

// Event types.
const (
	ServerStarted     = "server-started"
	ServerStopped     = "server-stopped"
	PlayerFirstJoined = "player-first-joined" // the game's own word that this is the player's first visit to the save
	PlayerJoined      = "player-joined"
	PlayerLeft        = "player-left"
	PlayerRespawned   = "player-respawned"
	PlayerDied        = "player-died"
	CreatureKilled    = "creature-killed"
	ChatMessageSent   = "chat-message-sent"
	BlocksPlaced      = "blocks-placed" // a batch's worth, counted per minute and block
	BlocksBroken      = "blocks-broken"
	FactionJoined     = "faction-joined" // seen in a snapshot's group list, not in the one before
	FactionLeft       = "faction-left"
	TitleChanged      = "title-changed"    // decided by the title judge
	PlaytimeReached   = "playtime-reached" // decided by the playtime judge
)

// PlayerEvents are the event types whose payload names a player (PlayerUID). The judges' are
// included: a player online before the mod was installed may have reported nothing but
// snapshots, so a title or milestone can be the first event that names them.
var PlayerEvents = []string{
	PlayerFirstJoined, PlayerJoined, PlayerLeft, PlayerRespawned, PlayerDied, CreatureKilled,
	ChatMessageSent, BlocksPlaced, BlocksBroken, FactionJoined, FactionLeft,
	TitleChanged, PlaytimeReached,
}

// New makes an event to append to a world's log.
func New(worldID, eventType string, payload any) monotonic.PendingEvent {
	return monotonic.PendingEvent{AggregateType: Aggregate, AggregateID: worldID, Event: monotonic.NewEvent(eventType, payload)}
}

// Occurrence is when and where a reported event happened, as the game reported it.
type Occurrence struct {
	// EventID is the mod's id for the event.
	EventID string    `json:"event_id,omitempty"`
	At      time.Time `json:"at"`
	// GameTotalDays is the in-game calendar: days since world creation.
	GameTotalDays *float64  `json:"game_total_days,omitempty"`
	Position      *Position `json:"position,omitempty"`
}

// Position is in absolute world coordinates (the in-game HUD is relative to spawn).
type Position struct {
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Z         float64 `json:"z"`
	Dimension int     `json:"dimension"`
}

// Player is the part every player event's payload has: who, and when.
type Player struct {
	PlayerUID string    `json:"player_uid"`
	At        time.Time `json:"at"`
}

type ServerStartedPayload struct {
	Occurrence
	GameVersion string `json:"game_version,omitempty"`
	WorldName   string `json:"world_name,omitempty"`
	Seed        *int64 `json:"seed,omitempty"`
	// The default spawn, where the in-game HUD's coordinates are measured from.
	SpawnX *float64 `json:"spawn_x,omitempty"`
	SpawnZ *float64 `json:"spawn_z,omitempty"`
}

type ServerStoppedPayload struct {
	Occurrence
}

type PlayerFirstJoinedPayload struct {
	Occurrence
	PlayerUID string `json:"player_uid"`
}

type PlayerJoinedPayload struct {
	Occurrence
	PlayerUID string `json:"player_uid"`
	Role      string `json:"role,omitempty"`
}

type PlayerLeftPayload struct {
	Occurrence
	PlayerUID string `json:"player_uid"`
	Reason    string `json:"reason,omitempty"`
	// SessionSeconds is the real-time length of the session this leave ends.
	SessionSeconds *float64 `json:"session_seconds,omitempty"`
}

type PlayerRespawnedPayload struct {
	Occurrence
	PlayerUID string `json:"player_uid"`
}

type PlayerDiedPayload struct {
	Occurrence
	PlayerUID    string `json:"player_uid"`
	DamageSource string `json:"damage_source,omitempty"`
	DamageType   string `json:"damage_type,omitempty"`
	PvP          bool   `json:"pvp,omitempty"`
	// KillerPlayerUID is set when another player (or the player themself) dealt the blow.
	KillerPlayerUID  string `json:"killer_player_uid,omitempty"`
	KillerEntityCode string `json:"killer_entity_code,omitempty"`
	// SourceEntityCode is the projectile or other intermediate entity, when it differs from the killer.
	SourceEntityCode string `json:"source_entity_code,omitempty"`
}

type CreatureKilledPayload struct {
	Occurrence
	PlayerUID        string `json:"player_uid"`
	EntityCode       string `json:"entity_code"`
	DamageSource     string `json:"damage_source,omitempty"`
	DamageType       string `json:"damage_type,omitempty"`
	SourceEntityCode string `json:"source_entity_code,omitempty"`
}

// ChatMessageSentPayload records that a message was sent; never what it said.
type ChatMessageSentPayload struct {
	Occurrence
	PlayerUID string `json:"player_uid"`
	ChannelID int    `json:"channel_id"`
	Length    int    `json:"length"`
}

// BlocksPayload is a batch's worth of one player placing (or breaking) blocks. Blocks change far
// too often for an event each, so one batch's are counted per minute and block code.
type BlocksPayload struct {
	PlayerUID string `json:"player_uid"`
	// At is the earliest of them.
	At     time.Time    `json:"at"`
	Counts []BlockCount `json:"counts"`
}

// BlockCount is how many blocks of one code were placed (or broken) in one minute.
type BlockCount struct {
	Minute time.Time `json:"minute"`
	Code   string    `json:"code"`
	Count  int64     `json:"count"`
}

// Total is the number of blocks in the payload.
func (p BlocksPayload) Total() int64 {
	var n int64
	for _, c := range p.Counts {
		n += c.Count
	}
	return n
}

type FactionJoinedPayload struct {
	PlayerUID string `json:"player_uid"`
	GroupUID  int    `json:"group_uid"`
	Level     string `json:"level"` // "owner", "op" or "member"
	// At is the snapshot that first listed the membership.
	At time.Time `json:"at"`
}

type FactionLeftPayload struct {
	PlayerUID string `json:"player_uid"`
	GroupUID  int    `json:"group_uid"`
	// At is the snapshot that first no longer listed the membership.
	At time.Time `json:"at"`
}

// TitleChangedPayload is an accolade changing hands at one of the title judge's checkpoints.
type TitleChangedPayload struct {
	Accolade  string `json:"accolade"`
	PlayerUID string `json:"player_uid"`
	// PreviousPlayerUID is empty for the title's first holder.
	PreviousPlayerUID string    `json:"previous_player_uid,omitempty"`
	At                time.Time `json:"at"`
	Value             float64   `json:"value"`
}

// PlaytimeReachedPayload is a player's time in the world first reaching a number of hours.
type PlaytimeReachedPayload struct {
	PlayerUID string    `json:"player_uid"`
	Hours     int64     `json:"hours"`
	At        time.Time `json:"at"`
}
