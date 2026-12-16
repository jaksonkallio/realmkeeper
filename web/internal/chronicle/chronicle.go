// Package chronicle writes each world's Chronicle: its notable moments, from the realm's founding
// to every death, faction and title that changes hands.
//
// The Chronicle is a projection of the world event log, never a record of its own. Ingest appends
// what the game reports; the judges append what they decide (titles changing hands, playtime
// milestones). Several Monotonic projectors turn events into entries, all in the one
// chronicle_entries table, each owning its own entry kinds. Deleting a projector's entries and
// replaying the log rebuilds them exactly.
//
//	ingest ───────────────────┐
//	title judge (standings) ──┼──► world event log ──► chronicle-* projectors ──► chronicle_entries
//	playtime judge (snapshots)┘
package chronicle

import (
	"context"
	"log/slog"
	"time"
)

// Entry kinds.
const (
	KindWorldBegun      = "world_begun"
	KindArrived         = "arrived"
	KindDied            = "died"  // Detail says how (a Death* value); Subject is the creature, if one
	KindSlain           = "slain" // by another player, the entry's other player
	KindFactionFounded  = "faction_founded"
	KindFactionJoined   = "faction_joined"
	KindAccoladeClaimed = "accolade_claimed" // Subject is the accolade; the other player lost it
	KindMilestone       = "milestone"        // Subject is store.Milestone*; Value the threshold
)

// Kinds lists every entry kind.
var Kinds = []string{
	KindWorldBegun, KindArrived, KindDied, KindSlain, KindFactionFounded, KindFactionJoined,
	KindAccoladeClaimed, KindMilestone,
}

// How a player died (Detail of KindDied).
const (
	DeathCreature = "creature"
	DeathFall     = "fall"
	DeathDrown    = "drown"
	DeathFire     = "fire"
	DeathHunger   = "hunger"
	DeathPoison   = "poison"
	DeathOwnHand  = "own-hand" // /kill
	DeathOther    = "other"    // Subject is the game's damage source, if any
)

const (
	// RivalryQuiet keeps two players trading a title back and forth from filling the Chronicle:
	// once one has taken a title from the other, their further exchanges of it go untold for
	// this long.
	RivalryQuiet = 6 * time.Hour
)

// Publisher is told when a world's Chronicle gains entries. Implemented by live.Hub.
type Publisher interface {
	ChronicleChanged(worldID string)
}

// Mirror is told the keys of every entry a projector commits, to copy them elsewhere (webhooks).
// That includes a rebuild's: the mirror decides what's news. Implemented by webhook.Sender, which
// only sends entries from the last webhook.Freshness.
type Mirror interface {
	ChronicleAdded(worldID string, keys []string)
}

// Judges decide what the game doesn't report, and append it to the world event log.
type Judges struct{ j *judges }

// NewJudges makes the judges. appended, if set, is told whenever they append events.
func NewJudges(st JudgeStore, appended func(), log *slog.Logger) *Judges {
	return &Judges{&judges{store: st, log: log, now: time.Now, appended: appended}}
}

// Run judges every minute until ctx ends. Errors are logged and retried.
func (j *Judges) Run(ctx context.Context) { j.j.run(ctx) }
