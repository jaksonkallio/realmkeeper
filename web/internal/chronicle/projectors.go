package chronicle

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/projection"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Each projector turns some of the world event log into entries. A projector owns the entry
// kinds it writes: a rebuild deletes those and replays the log, leaving the other projectors'
// entries alone.
//
// "Firsts" (a world's beginning, a player's arrival, a faction's founding) need no state of their
// own: entry keys are deterministic and the first entry stored under a key wins, so the first
// event in log order is the one told.
//
// Bump a projector's version whenever a change would derive different entries from the same
// events; that projector's entries are then rebuilt on startup.

// Projectors are the Chronicle's projectors. Each tells pub and mirror what it added, once added.
func Projectors(pub Publisher, mirror Mirror) []projection.Def {
	return []projection.Def{
		def("chronicle-deaths", 1, []string{KindDied, KindSlain}, pub, mirror, nil, map[string]projectFunc{
			events.PlayerDied: projectDeath,
		}),
		def("chronicle-arrivals", 1, []string{KindWorldBegun, KindArrived}, pub, mirror, nil, arrivalHandlers()),
		def("chronicle-factions", 1, []string{KindFactionFounded, KindFactionJoined}, pub, mirror, nil, map[string]projectFunc{
			events.FactionJoined: projectFactionJoined,
		}),
		def("chronicle-milestones", 1, []string{KindMilestone}, pub, mirror, store.ChronicleTx.ClearBlockTotals, map[string]projectFunc{
			events.BlocksPlaced:    projectBlocksPlaced,
			events.PlaytimeReached: projectPlaytime,
		}),
		def("chronicle-titles", 1, []string{KindAccoladeClaimed}, pub, mirror, nil, map[string]projectFunc{
			events.TitleChanged: projectTitleChanged,
		}),
	}
}

// --- Deaths ---------------------------------------------------------------------------------------

func projectDeath(_ context.Context, _ store.ChronicleTx, _ string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
	d, err := monotonic.ParsePayload[events.PlayerDiedPayload](e)
	if err != nil {
		return nil, err
	}
	return []store.ChronicleEntry{deathEntry(d)}, nil
}

// deathEntry says how a player died: slain by another player, killed by a creature, or one of
// the game's other damage sources.
func deathEntry(d events.PlayerDiedPayload) store.ChronicleEntry {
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

// --- Arrivals ------------------------------------------------------------------------------------

// arrivalHandlers tell the world's beginning, at its first event, and each player's arrival, at
// the first event that names them (the killer of a death names them too). The game's
// player-first-joined comes before a newcomer's other events, so it dates their arrival when
// this service saw it.
func arrivalHandlers() map[string]projectFunc {
	hs := map[string]projectFunc{
		events.ServerStarted: func(_ context.Context, _ store.ChronicleTx, _ string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
			p, err := monotonic.ParsePayload[events.ServerStartedPayload](e)
			if err != nil {
				return nil, err
			}
			return []store.ChronicleEntry{worldBegun(p.At)}, nil
		},
	}
	for _, t := range events.PlayerEvents {
		hs[t] = func(_ context.Context, _ store.ChronicleTx, _ string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
			p, err := monotonic.ParsePayload[events.Player](e)
			if err != nil {
				return nil, err
			}
			out := []store.ChronicleEntry{worldBegun(p.At), arrived(p.PlayerUID, p.At)}
			if t == events.PlayerDied {
				d, err := monotonic.ParsePayload[events.PlayerDiedPayload](e)
				if err != nil {
					return nil, err
				}
				if d.KillerPlayerUID != "" {
					out = append(out, arrived(d.KillerPlayerUID, d.At))
				}
			}
			return out, nil
		}
	}
	return hs
}

func worldBegun(at time.Time) store.ChronicleEntry {
	return store.ChronicleEntry{Key: "world:begun", Kind: KindWorldBegun, At: at}
}

func arrived(uid string, at time.Time) store.ChronicleEntry {
	return store.ChronicleEntry{Key: "arrived:" + uid, Kind: KindArrived, At: at, PlayerUID: uid}
}

// --- Factions ------------------------------------------------------------------------------------

// projectFactionJoined tells a player joining a faction; its first member founded it.
func projectFactionJoined(ctx context.Context, tx store.ChronicleTx, worldID string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
	j, err := monotonic.ParsePayload[events.FactionJoinedPayload](e)
	if err != nil {
		return nil, err
	}
	group := j.GroupUID
	founded := store.ChronicleEntry{Key: "founded:" + strconv.Itoa(group), Kind: KindFactionFounded, At: j.At, PlayerUID: j.PlayerUID, GroupUID: &group}
	told, err := tx.Has(ctx, worldID, founded.Key)
	if err != nil || !told {
		return []store.ChronicleEntry{founded}, err
	}
	return []store.ChronicleEntry{{
		Key:  "joined:" + strconv.Itoa(group) + ":" + j.PlayerUID,
		Kind: KindFactionJoined, At: j.At, PlayerUID: j.PlayerUID, GroupUID: &group,
	}}, nil
}

// --- Milestones ----------------------------------------------------------------------------------

// projectBlocksPlaced keeps each player's running total of blocks placed, and tells each
// threshold it crosses, at the minute it was crossed.
func projectBlocksPlaced(ctx context.Context, tx store.ChronicleTx, worldID string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
	p, err := monotonic.ParsePayload[events.BlocksPayload](e)
	if err != nil {
		return nil, err
	}
	before, after, err := tx.AddBlocksPlaced(ctx, worldID, p.PlayerUID, p.Total())
	if err != nil {
		return nil, err
	}
	var out []store.ChronicleEntry
	total := before
	next := 0 // index into the thresholds
	thresholds := store.Milestones.BlocksPlaced
	for next < len(thresholds) && thresholds[next] <= before {
		next++
	}
	for _, c := range p.Counts {
		total += c.Count
		for next < len(thresholds) && thresholds[next] <= total {
			out = append(out, milestone(p.PlayerUID, store.MilestoneBlocksPlaced, thresholds[next], c.Minute))
			next++
		}
	}
	if total != after {
		return nil, fmt.Errorf("blocks placed by %s: counted to %d, stored %d", p.PlayerUID, total, after)
	}
	return out, nil
}

func projectPlaytime(_ context.Context, _ store.ChronicleTx, _ string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
	p, err := monotonic.ParsePayload[events.PlaytimeReachedPayload](e)
	if err != nil {
		return nil, err
	}
	return []store.ChronicleEntry{milestone(p.PlayerUID, store.MilestoneHours, p.Hours, p.At)}, nil
}

func milestone(uid, kind string, threshold int64, at time.Time) store.ChronicleEntry {
	v := float64(threshold)
	return store.ChronicleEntry{
		Key:  kind + ":" + uid + ":" + strconv.FormatInt(threshold, 10),
		Kind: KindMilestone, At: at, PlayerUID: uid, Subject: kind, Value: &v,
	}
}

// --- Titles --------------------------------------------------------------------------------------

// projectTitleChanged tells a title changing hands, unless the same two players already traded
// it within RivalryQuiet: the log keeps every exchange, the Chronicle tells the first.
func projectTitleChanged(ctx context.Context, tx store.ChronicleTx, worldID string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error) {
	c, err := monotonic.ParsePayload[events.TitleChangedPayload](e)
	if err != nil {
		return nil, err
	}
	if c.PreviousPlayerUID != "" {
		told, err := tx.RivalryToldSince(ctx, worldID, KindAccoladeClaimed, c.Accolade, c.PlayerUID, c.PreviousPlayerUID, c.At.Add(-RivalryQuiet))
		if err != nil || told {
			return nil, err
		}
	}
	v := c.Value
	return []store.ChronicleEntry{{
		Key:  "accolade:" + c.Accolade + ":" + strconv.FormatInt(c.At.Unix(), 10),
		Kind: KindAccoladeClaimed, At: c.At, PlayerUID: c.PlayerUID, OtherPlayerUID: c.PreviousPlayerUID,
		Subject: c.Accolade, Value: &v,
	}}, nil
}

// --- The plumbing shared by every projector -----------------------------------------------------

// projectFunc derives the entries for one event in a world's log.
type projectFunc func(ctx context.Context, tx store.ChronicleTx, worldID string, e monotonic.AcceptedEvent) ([]store.ChronicleEntry, error)

// added is an entry a projector stored.
type added struct{ worldID, key string }

// def builds a chronicle projector. It stores what each handler derives, and once an update
// commits, tells pub and mirror what was new. truncate, if set, clears the projector's other
// state on a rebuild.
func def(name string, version int, kinds []string, pub Publisher, mirror Mirror,
	truncate func(store.ChronicleTx, context.Context) error, handlers map[string]projectFunc) projection.Def {
	var pending []added
	d := monotonic.NewDispatch[pgx.Tx]()
	for eventType, project := range handlers {
		d.On(events.Aggregate, eventType, func(ctx context.Context, tx pgx.Tx, e monotonic.AggregateEvent) error {
			w := store.NewChronicleTx(tx)
			entries, err := project(ctx, w, e.AggregateID, e.Event)
			if err != nil {
				return fmt.Errorf("%s: %w", e.Event.Type, err)
			}
			keys, err := w.Add(ctx, e.AggregateID, entries)
			for _, k := range keys {
				pending = append(pending, added{e.AggregateID, k})
			}
			return err
		})
	}
	d.OnTruncate(func(ctx context.Context, tx pgx.Tx) error {
		w := store.NewChronicleTx(tx)
		if truncate != nil {
			if err := truncate(w, ctx); err != nil {
				return err
			}
		}
		return w.DeleteKinds(ctx, kinds)
	})
	return projection.Def{
		Name: name, Version: version, Dispatch: d,
		Begin:     func() { pending = nil },
		Committed: func() { notify(pub, mirror, pending) },
	}
}

// notify tells pub and mirror about entries just committed, once per world.
func notify(pub Publisher, mirror Mirror, entries []added) {
	keys := map[string][]string{}
	var worlds []string
	for _, e := range entries {
		if _, ok := keys[e.worldID]; !ok {
			worlds = append(worlds, e.worldID)
		}
		keys[e.worldID] = append(keys[e.worldID], e.key)
	}
	for _, w := range worlds {
		if pub != nil {
			pub.ChronicleChanged(w)
		}
		if mirror != nil {
			mirror.ChronicleAdded(w, keys[w])
		}
	}
}
