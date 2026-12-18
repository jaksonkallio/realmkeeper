package chronicle

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"

	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Each projector turns one log into entries. A projector owns the entry kinds it writes: a rebuild
// deletes those and replays its log, leaving the other projectors' entries alone.
//
// Bump a projector's version whenever a change would derive different entries from the same log;
// that projector's entries are then rebuilt on startup.

func newProjectors(st *store.Store) ([]projector, error) {
	b := st.ProjectionStore()
	var errs []error
	check := func(p projector, err error) projector {
		errs = append(errs, err)
		return p
	}
	ps := []projector{
		check(newLogProjector(b, "chronicle-deaths", 1, []string{KindDied, KindSlain}, st.DeathLog(), projectDeath)),
		check(newLogProjector(b, "chronicle-arrivals", 1, []string{KindWorldBegun, KindArrived}, st.ArrivalLog(), projectArrival)),
		check(newLogProjector(b, "chronicle-factions", 1, []string{KindFactionFounded, KindFactionJoined}, st.FactionJoinLog(), projectFactionJoin)),
		check(newLogProjector(b, "chronicle-milestones", 1, []string{KindMilestone}, st.MilestoneLog(), projectMilestone)),
		check(newLogProjector(b, "chronicle-titles", 1, []string{KindAccoladeClaimed}, st.TitleChangeLog(), projectTitleChange)),
	}
	return ps, errors.Join(errs...)
}

// --- One log each -------------------------------------------------------------------------------

func projectDeath(_ context.Context, _ store.ChronicleTx, d store.LoggedDeath) (string, []store.ChronicleEntry, error) {
	return d.WorldID, []store.ChronicleEntry{deathEntry(d)}, nil
}

// projectArrival chronicles a player's arrival; the world's first arrival also begins its story.
func projectArrival(_ context.Context, _ store.ChronicleTx, a store.Arrival) (string, []store.ChronicleEntry, error) {
	var out []store.ChronicleEntry
	if a.FirstInWorld {
		out = append(out, store.ChronicleEntry{Key: "world:begun", Kind: KindWorldBegun, At: a.WorldBegan})
	}
	out = append(out, store.ChronicleEntry{Key: "arrived:" + a.PlayerUID, Kind: KindArrived, At: a.At, PlayerUID: a.PlayerUID})
	return a.WorldID, out, nil
}

func projectFactionJoin(_ context.Context, _ store.ChronicleTx, j store.FactionJoin) (string, []store.ChronicleEntry, error) {
	group := j.GroupUID
	e := store.ChronicleEntry{Kind: KindFactionJoined, At: j.At, PlayerUID: j.PlayerUID, GroupUID: &group,
		Key: "joined:" + strconv.Itoa(j.GroupUID) + ":" + j.PlayerUID}
	if j.Founder {
		e.Kind, e.Key = KindFactionFounded, "founded:"+strconv.Itoa(j.GroupUID)
	}
	return j.WorldID, []store.ChronicleEntry{e}, nil
}

func projectMilestone(_ context.Context, _ store.ChronicleTx, m store.Milestone) (string, []store.ChronicleEntry, error) {
	v := float64(m.Threshold)
	return m.WorldID, []store.ChronicleEntry{{
		Key:  m.Kind + ":" + m.PlayerUID + ":" + strconv.FormatInt(m.Threshold, 10),
		Kind: KindMilestone, At: m.At, PlayerUID: m.PlayerUID, Subject: m.Kind, Value: &v,
	}}, nil
}

// projectTitleChange chronicles a title changing hands, unless the same two players already
// traded it within RivalryQuiet: the log keeps every exchange, the Chronicle tells the first.
func projectTitleChange(ctx context.Context, tx store.ChronicleTx, c store.TitleChange) (string, []store.ChronicleEntry, error) {
	if c.PreviousPlayerUID != "" {
		told, err := tx.RivalryToldSince(ctx, c.WorldID, KindAccoladeClaimed, c.Accolade, c.PlayerUID, c.PreviousPlayerUID, c.At.Add(-RivalryQuiet))
		if err != nil || told {
			return c.WorldID, nil, err
		}
	}
	v := c.Value
	return c.WorldID, []store.ChronicleEntry{{
		Key:  "accolade:" + c.Accolade + ":" + strconv.FormatInt(c.At.Unix(), 10),
		Kind: KindAccoladeClaimed, At: c.At, PlayerUID: c.PlayerUID, OtherPlayerUID: c.PreviousPlayerUID,
		Subject: c.Accolade, Value: &v,
	}}, nil
}

// deathEntry says how a player died: slain by another player, killed by a creature, or one of
// the game's other damage sources.
func deathEntry(d store.LoggedDeath) store.ChronicleEntry {
	e := store.ChronicleEntry{Key: "death:" + d.EventID, Kind: KindDied, At: d.At, PlayerUID: d.PlayerUID}
	switch {
	case d.KillerPlayerUID != "" && d.KillerPlayerUID != d.PlayerUID:
		e.Kind, e.OtherPlayerUID = KindSlain, d.KillerPlayerUID
		return e
	case d.KillerEntityCode != "" && d.KillerEntityCode != "game:player":
		e.Detail, e.Subject = DeathCreature, d.KillerEntityCode
		return e
	}
	switch d.DamageSource {
	case "Fall":
		e.Detail = DeathFall
	case "Drown":
		e.Detail = DeathDrown
	case "Suicide":
		e.Detail = DeathOwnHand
	}
	if e.Detail == "" {
		switch d.DamageType {
		case "Fire":
			e.Detail = DeathFire
		case "Hunger":
			e.Detail = DeathHunger
		case "Poison":
			e.Detail = DeathPoison
		default:
			e.Detail, e.Subject = DeathOther, d.DamageSource
		}
	}
	return e
}

// --- The plumbing shared by every projector -----------------------------------------------------

// projector is a logProjector of any event type.
type projector interface {
	name() string
	version() int
	// update runs one Monotonic Update and returns the entries it committed.
	update(ctx context.Context) (monotonic.ProjectorUpdateResult, []added, error)
	requestTruncate(ctx context.Context) error
}

// added is an entry a projector committed.
type added struct{ worldID, key string }

// projectFunc derives the entries for one logged event, and the world they belong to.
type projectFunc[E any] func(ctx context.Context, tx store.ChronicleTx, event E) (worldID string, entries []store.ChronicleEntry, err error)

// logProjector is a Monotonic projector from one log into chronicle_entries.
type logProjector[E monotonic.Counted] struct {
	sp *monotonic.LogProjector[pgx.Tx, E]
	v  int
	// pending collects what the running Update has added; it's only real once Update commits.
	pending []added
}

func newLogProjector[E monotonic.Counted](projections monotonic.ProjectionStore[pgx.Tx], name string, version int, kinds []string,
	log monotonic.EventLogReader[pgx.Tx, E], project projectFunc[E]) (*logProjector[E], error) {
	p := &logProjector[E]{v: version}
	router := monotonic.NewFuncRouter(func(ctx context.Context, tx pgx.Tx, event E) error {
		w := store.NewChronicleTx(tx)
		worldID, entries, err := project(ctx, w, event)
		if err != nil {
			return err
		}
		keys, err := w.Add(ctx, worldID, entries)
		if err != nil {
			return err
		}
		for _, k := range keys {
			p.pending = append(p.pending, added{worldID, k})
		}
		return nil
	}).OnTruncate(func(ctx context.Context, tx pgx.Tx) error {
		return store.NewChronicleTx(tx).DeleteKinds(ctx, kinds)
	})
	sp, err := monotonic.NewLogProjector(name, log, router, projections, 0)
	p.sp = sp
	return p, err
}

func (p *logProjector[E]) name() string { return p.sp.Name() }
func (p *logProjector[E]) version() int { return p.v }

func (p *logProjector[E]) update(ctx context.Context) (monotonic.ProjectorUpdateResult, []added, error) {
	p.pending = nil
	res, err := p.sp.Update(ctx)
	if err != nil {
		return res, nil, err // rolled back: nothing pending was stored
	}
	return res, p.pending, nil
}

func (p *logProjector[E]) requestTruncate(ctx context.Context) error {
	return p.sp.RequestTruncate(ctx)
}
