// Package chronicle writes each world's Chronicle: its notable moments, from the realm's founding
// to every death, faction and title that changes hands.
//
// The Chronicle is a projection of append-only logs, never a record of its own. Ingest appends
// facts as they arrive (deaths, arrivals, faction joins, milestones), and the title judge appends
// titles changing hands; facts are recorded once and never revised. One Monotonic projector per log
// turns its facts into entries, all in the one chronicle_entries table, each projector owning its
// own entry kinds. Deleting a projector's entries and replaying its log rebuilds them exactly.
//
//	player_deaths ────────┐
//	player_arrivals ──────┤
//	player_group_history ─┼── one projector each ──► chronicle_entries
//	player_milestones ────┤
//	title_changes ────────┘
//	      ▲
//	   title judge (standings at each checkpoint)
package chronicle

import (
	"context"
	"log/slog"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/store"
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

	// pollEvery is how often each projector looks for new facts in its log.
	pollEvery = 2 * time.Second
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

// VersionStore records which logic version each projector's entries were built with.
// Implemented by store.Store.
type VersionStore interface {
	ChronicleProjectorVersion(ctx context.Context, projector string) (int, bool, error)
	SetChronicleProjectorVersion(ctx context.Context, projector string, version int) error
}

// Feed keeps every world's Chronicle up to date: it runs the title judge and every projector.
type Feed struct {
	versions   VersionStore
	projectors []projector
	judge      *titleJudge
	pub        Publisher
	mirror     Mirror
	log        *slog.Logger
	now        func() time.Time
}

// NewFeed makes a feed. pub and mirror may be nil.
func NewFeed(st *store.Store, pub Publisher, mirror Mirror, log *slog.Logger) (*Feed, error) {
	ps, err := newProjectors(st)
	if err != nil {
		return nil, err
	}
	f := &Feed{versions: st, projectors: ps, pub: pub, mirror: mirror, log: log, now: time.Now}
	f.judge = &titleJudge{store: st, log: log, now: func() time.Time { return f.now() }}
	return f, nil
}

// Run keeps the Chronicle up to date until ctx ends. Errors are logged and retried: every
// projector can always catch up from its log.
func (f *Feed) Run(ctx context.Context) {
	if err := f.rebuildChanged(ctx); err != nil {
		f.log.Error("chronicle: checking projector versions", "err", err)
	}
	go f.judge.run(ctx)
	for _, p := range f.projectors {
		go f.drive(ctx, p)
	}
	<-ctx.Done()
}

// rebuildChanged asks every projector whose logic version changed to rebuild its entries.
func (f *Feed) rebuildChanged(ctx context.Context) error {
	for _, p := range f.projectors {
		v, ok, err := f.versions.ChronicleProjectorVersion(ctx, p.name())
		if err != nil {
			return err
		}
		if ok && v == p.version() {
			continue
		}
		if ok {
			f.log.Info("chronicle: rebuilding for a new projector version", "projector", p.name(), "from", v, "to", p.version())
		}
		if err := p.requestTruncate(ctx); err != nil {
			return err
		}
		if err := f.versions.SetChronicleProjectorVersion(ctx, p.name(), p.version()); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feed) drive(ctx context.Context, p projector) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		if err := f.catchUp(ctx, p); err != nil && ctx.Err() == nil {
			f.log.Error("chronicle: projecting", "projector", p.name(), "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// catchUp projects everything in p's log so far, telling the publisher and mirror after each
// committed batch.
func (f *Feed) catchUp(ctx context.Context, p projector) error {
	for {
		res, entries, err := p.update(ctx)
		if err != nil {
			return err
		}
		f.notify(entries)
		if !res.Updated() {
			return nil
		}
	}
}

func (f *Feed) notify(entries []added) {
	keys := map[string][]string{}
	var worlds []string
	for _, e := range entries {
		if _, ok := keys[e.worldID]; !ok {
			worlds = append(worlds, e.worldID)
		}
		keys[e.worldID] = append(keys[e.worldID], e.key)
	}
	for _, w := range worlds {
		if f.pub != nil {
			f.pub.ChronicleChanged(w)
		}
		if f.mirror != nil {
			f.mirror.ChronicleAdded(w, keys[w])
		}
	}
}
