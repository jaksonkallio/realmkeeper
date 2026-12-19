// Package accolades defines the titles bestowed on a world's best players and decides who holds
// them. Every accolade is computed from stats the mod already sends; nothing here needs a new
// game event.
package accolades

import (
	"fmt"
	"sort"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/humanize"

	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Format says how an accolade's value reads.
type Format int

const (
	Count      Format = iota // a number of things, with Unit
	Distance                 // blocks travelled
	Depth                    // a Y coordinate
	Hours                    // minutes, shown as whole hours
	NorthSouth               // a Z coordinate, shown as blocks north or south of spawn
)

type Definition struct {
	Key         string
	Title       string
	Description string
	Format      Format
	Unit        string // for Count: plural noun
	UnitOne     string // for Count: singular noun
	// Icon is a game-icons.net icon key (see internal/site/icons_gen.go).
	Icon string
	// LowerWins makes the lowest value the best (Delver: the deepest Y).
	LowerWins bool
	// Value extracts the player's score; ok is false when the player hasn't competed at all.
	Value func(store.PlayerMetrics) (v float64, ok bool)
	// Minimum is what it takes to hold the title at all, in the figure the site shows: a count,
	// blocks, minutes, a Y (reached or passed, so at most it for Delver), or for NorthSouth, blocks
	// north or south of spawn. Below it a player isn't champion or runner-up.
	Minimum float64
}

// Qualifies reports whether a value meets the minimum. spawnZ is the world's spawn, which north
// and south are measured from; until it's known, nobody qualifies for those.
func (d Definition) Qualifies(v float64, spawnZ *float64) bool {
	switch {
	case d.Format == NorthSouth:
		if spawnZ == nil {
			return false
		}
		offset := v - *spawnZ // south is +Z
		if d.LowerWins {
			offset = -offset
		}
		return offset >= d.Minimum
	case d.LowerWins:
		return v <= d.Minimum
	default:
		return v >= d.Minimum
	}
}

// Requirement says what Minimum asks for, e.g. "at least 300 blocks" or "Y 80 or lower", for an
// unclaimed title.
func (d Definition) Requirement() string {
	switch d.Format {
	case NorthSouth:
		dir := "south"
		if d.LowerWins {
			dir = "north"
		}
		return humanize.Count(int64(d.Minimum)) + " blocks " + dir + " of spawn"
	case Depth:
		if d.LowerWins {
			return fmt.Sprintf("Y %d or lower", int64(d.Minimum))
		}
		return fmt.Sprintf("Y %d or higher", int64(d.Minimum))
	default:
		return "at least " + d.FormatValue(d.Minimum, nil)
	}
}

// Definitions lists every accolade. Order matters: where a player holds several, the earliest
// here is the one shown beside their name in player lists.
//
// Minimums are set so a title is unlikely to be claimed in a world's first 15 minutes of play
// (by the first player to wander about, say) but likely to be claimed by the end of its first
// hour or so. Ruthless and Fickle are the exceptions: player kills and faction changes come when
// they come.
var Definitions = []Definition{
	{Key: "wayfarer", Icon: "compass", Title: "Wayfarer", Description: "Farthest travelled", Format: Distance, Minimum: 4000,
		Value: func(m store.PlayerMetrics) (float64, bool) { return m.TravelBlocks, m.TravelBlocks > 0 }},
	{Key: "builder", Icon: "brick-wall", Title: "Builder", Description: "Most blocks placed and broken", Format: Count, Unit: "blocks", UnitOne: "block", Minimum: 300,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.BlocksPlaced + m.BlocksBroken })},
	{Key: "ruthless", Icon: "crossed-swords", Title: "Ruthless", Description: "Most adventurers slain", Format: Count, Unit: "adventurers", UnitOne: "adventurer", Minimum: 1,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.PvPKills })},
	{Key: "hunter", Icon: "bow-arrow", Title: "Hunter", Description: "Most animals slain", Format: Count, Unit: "animals", UnitOne: "animal", Minimum: 5,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.AnimalsSlain })},
	{Key: "paladin", Icon: "templar-shield", Title: "Paladin", Description: "Most drifters and other monsters slain", Format: Count, Unit: "monsters", UnitOne: "monster", Minimum: 3,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.MonstersSlain })},
	{Key: "farmer", Icon: "wheat", Title: "Farmer", Description: "Most crops harvested", Format: Count, Unit: "crops", UnitOne: "crop", Minimum: 8,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.CropsHarvested })},
	// Ore needs a copper pickaxe, so even a few blocks of it take a while.
	{Key: "miner", Icon: "mining", Title: "Miner", Description: "Most ore mined", Format: Count, Unit: "ore", UnitOne: "ore", Minimum: 5,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.OresMined })},
	// Y as the in-game HUD shows it; a default world's sea level is Y 110.
	{Key: "delver", Icon: "cave-entrance", Title: "Delver", Description: "Deepest descent", Format: Depth, LowerWins: true, Minimum: 80,
		Value: func(m store.PlayerMetrics) (float64, bool) {
			if m.DeepestY == nil {
				return 0, false
			}
			return *m.DeepestY, true
		}},
	{Key: "mountaineer", Icon: "mountaintop", Title: "Mountaineer", Description: "Highest point reached", Format: Depth, Minimum: 160,
		Value: func(m store.PlayerMetrics) (float64, bool) {
			if m.HighestY == nil {
				return 0, false
			}
			return *m.HighestY, true
		}},
	// In Vintage Story north is -Z and south is +Z. The minimum is blocks from spawn, as the site
	// and the in-game HUD show it.
	{Key: "northerner", Icon: "polar-star", Title: "Northerner", Description: "Farthest north reached", Format: NorthSouth, LowerWins: true, Minimum: 1000,
		Value: func(m store.PlayerMetrics) (float64, bool) {
			if m.NorthmostZ == nil {
				return 0, false
			}
			return *m.NorthmostZ, true
		}},
	{Key: "southerner", Icon: "sun", Title: "Southerner", Description: "Farthest south reached", Format: NorthSouth, Minimum: 1000,
		Value: func(m store.PlayerMetrics) (float64, bool) {
			if m.SouthmostZ == nil {
				return 0, false
			}
			return *m.SouthmostZ, true
		}},
	{Key: "devoted", Icon: "hourglass", Title: "Devoted", Description: "Most time in the realm", Format: Hours, Minimum: 60,
		Value: func(m store.PlayerMetrics) (float64, bool) { return float64(m.MinutesPlayed), m.MinutesPlayed > 0 }},
	{Key: "herald", Icon: "trumpet-flag", Title: "Herald", Description: "Most messages sent", Format: Count, Unit: "messages", UnitOne: "message", Minimum: 25,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.MessagesSent })},

	// Gently mocking titles come last, so they never displace a better one beside a name.
	{Key: "ill-fated", Icon: "tombstone", Title: "Ill-Fated", Description: "Most deaths", Format: Count, Unit: "deaths", UnitOne: "death", Minimum: 3,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.Deaths })},
	// Belonging to one faction is loyalty, not fickleness: it takes at least two.
	{Key: "fickle", Icon: "windsock", Title: "Fickle", Description: "Most factions joined", Format: Count, Unit: "factions", UnitOne: "faction", Minimum: 2,
		Value: positive(func(m store.PlayerMetrics) int64 { return m.FactionsJoined })},
}

func positive(f func(store.PlayerMetrics) int64) func(store.PlayerMetrics) (float64, bool) {
	return func(m store.PlayerMetrics) (float64, bool) {
		v := f(m)
		return float64(v), v > 0
	}
}

// Query is how the store should classify kills and filter travel for these definitions.
var Query = store.MetricsQuery{
	// Vintage Story's hostile creatures. Everything else killable that's alive is an animal.
	MonsterCodes: []string{
		"game:drifter-%", "game:locust-%", "game:bowtorn-%", "game:shiver-%",
		"game:bell-%", "game:eidolon%", "game:erel%",
	},
	// Things a player can "kill" that aren't creatures at all.
	NonCreatureCodes: []string{"game:strawdummy%", "game:armorstand%", "game:boat%", "game:raft%", "game:mechhelper%"},
	// Sprinting on horseback covers well under 1,500 blocks a minute; a longer jump is a teleport.
	MaxStepBlocks: 1500,
	MaxStepGap:    2 * time.Minute,
}

type Holder struct {
	UID   string
	Name  string
	Value float64
}

// Standing is one accolade's current champion and runner-up; either may be nil.
type Standing struct {
	Definition
	Champion *Holder
	RunnerUp *Holder
}

// Rank decides every accolade. A player needs a value that meets the minimum to compete (see
// Definition.Value and Definition.Minimum). Ties go to whoever arrived in the world first: a
// newcomer has to beat the record, not match it. spawnZ is the world's spawn (nil if unknown).
func Rank(players []store.PlayerMetrics, spawnZ *float64) []Standing {
	out := make([]Standing, len(Definitions))
	for i, def := range Definitions {
		type entry struct {
			h     Holder
			first time.Time
		}
		var entries []entry
		for _, p := range players {
			if v, ok := def.Value(p); ok && def.Qualifies(v, spawnZ) {
				entries = append(entries, entry{Holder{UID: p.UID, Name: p.Name, Value: v}, p.FirstSeenAt})
			}
		}
		sort.SliceStable(entries, func(a, b int) bool {
			x, y := entries[a], entries[b]
			if x.h.Value != y.h.Value {
				if def.LowerWins {
					return x.h.Value < y.h.Value
				}
				return x.h.Value > y.h.Value
			}
			if !x.first.Equal(y.first) {
				return x.first.Before(y.first)
			}
			return x.h.Name < y.h.Name
		})
		out[i] = Standing{Definition: def}
		if len(entries) > 0 {
			out[i].Champion = &entries[0].h
		}
		if len(entries) > 1 {
			out[i].RunnerUp = &entries[1].h
		}
	}
	return out
}

// Held returns the accolades a player is champion of, in definition order (most prominent first).
func Held(standings []Standing, playerUID string) []Definition {
	var held []Definition
	for _, s := range standings {
		if s.Champion != nil && s.Champion.UID == playerUID {
			held = append(held, s.Definition)
		}
	}
	return held
}

// ByKey looks up an accolade's definition by its key.
func ByKey(key string) (Definition, bool) {
	for _, d := range Definitions {
		if d.Key == key {
			return d, true
		}
	}
	return Definition{}, false
}

// FormatValue renders a value in the accolade's terms, e.g. "1,204 blocks" or "312 blocks north".
// spawnZ is the world's spawn, which north and south are measured from; nil if unknown.
func (d Definition) FormatValue(v float64, spawnZ *float64) string {
	switch d.Format {
	case Distance:
		return humanize.Count(int64(v)) + " blocks"
	case NorthSouth:
		return FormatNorthSouth(v, spawnZ)
	case Depth:
		return fmt.Sprintf("Y %d", int64(v))
	case Hours:
		return humanize.Hours(int(v))
	default:
		unit := d.Unit
		if v == 1 {
			unit = d.UnitOne
		}
		return humanize.Count(int64(v)) + " " + unit
	}
}

// FormatNorthSouth describes a Z coordinate the way a player would: how far north (-Z) or south
// (+Z) of spawn it is, since the in-game HUD measures from spawn. Until the world's spawn is known
// (it arrives with server_start) it falls back to the raw coordinate.
func FormatNorthSouth(z float64, spawnZ *float64) string {
	if spawnZ == nil {
		return "Z " + humanize.Count(int64(z))
	}
	offset := int64(z - *spawnZ)
	switch {
	case offset < 0:
		return humanize.Count(-offset) + " blocks north"
	case offset > 0:
		return humanize.Count(offset) + " blocks south"
	default:
		return "at spawn"
	}
}
