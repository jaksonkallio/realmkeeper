// Package projection runs the Monotonic projectors that keep every read model up to date from
// the world event log.
//
// Each projector reads only the event types its Dispatch has handlers for, writes only its own
// tables, and keeps its cursor (in Monotonic's projector_state) in the same transaction as its
// writes. Any projector can be truncated and rebuilt from the log alone.
package projection

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaksonkallio/monotonic/pkg/monotonic"
)

// PollEvery is how often each projector looks for new events when nothing has nudged it.
const PollEvery = 2 * time.Second

// Def describes one projector.
type Def struct {
	Name string
	// Version is the projector's logic version. Bump it whenever a change would derive different
	// rows from the same events: on startup the projector is then truncated and replays the log.
	Version  int
	Dispatch *monotonic.Dispatch[pgx.Tx]
	// Begin and Committed, if set, run before and after each update. Handlers collect what they
	// changed between the two, and Committed announces it: only then is it stored. A failed
	// update is rolled back and Committed isn't called; the next Begin discards what it collected.
	Begin, Committed func()
}

// VersionStore records which logic version each projector's tables were built with.
// Implemented by store.Store.
type VersionStore interface {
	ProjectorVersion(ctx context.Context, projector string) (version int, ok bool, err error)
	SetProjectorVersion(ctx context.Context, projector string, version int) error
}

// Runner drives a set of projectors.
type Runner struct {
	versions   VersionStore
	log        *slog.Logger
	projectors []*runner

	mu     sync.Mutex
	nudges []chan struct{}
}

type runner struct {
	def Def
	p   *monotonic.Projector[pgx.Tx]
}

// NewRunner builds a projector for each def over the event log.
func NewRunner(log monotonic.Store, backend monotonic.ProjectorBackend[pgx.Tx], versions VersionStore, logger *slog.Logger, defs ...Def) (*Runner, error) {
	r := &Runner{versions: versions, log: logger}
	for _, d := range defs {
		p, err := monotonic.NewProjector(d.Name, log, d.Dispatch, backend, 0)
		if err != nil {
			return nil, fmt.Errorf("projector %s: %w", d.Name, err)
		}
		r.projectors = append(r.projectors, &runner{def: d, p: p})
	}
	return r, nil
}

// Run rebuilds any projector whose version changed, then keeps every projector caught up until
// ctx ends. Errors are logged and retried: a projector can always catch up from the log.
func (r *Runner) Run(ctx context.Context) {
	if err := r.RebuildChanged(ctx); err != nil {
		r.log.Error("projection: checking projector versions", "err", err)
	}
	var wg sync.WaitGroup
	for _, p := range r.projectors {
		nudge := make(chan struct{}, 1)
		r.mu.Lock()
		r.nudges = append(r.nudges, nudge)
		r.mu.Unlock()
		wg.Go(func() { r.drive(ctx, p, nudge) })
	}
	wg.Wait()
}

// Nudge tells every projector there are new events, so they catch up now rather than at their
// next poll. It never blocks.
func (r *Runner) Nudge() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.nudges {
		select {
		case n <- struct{}{}:
		default:
		}
	}
}

// RebuildChanged asks every projector whose logic version changed to rebuild its tables. The
// truncate happens on the projector's next update.
func (r *Runner) RebuildChanged(ctx context.Context) error {
	for _, p := range r.projectors {
		v, ok, err := r.versions.ProjectorVersion(ctx, p.def.Name)
		if err != nil {
			return err
		}
		if ok && v == p.def.Version {
			continue
		}
		if ok {
			r.log.Info("projection: rebuilding for a new projector version", "projector", p.def.Name, "from", v, "to", p.def.Version)
		}
		if err := p.p.RequestTruncate(ctx); err != nil {
			return err
		}
		if err := r.versions.SetProjectorVersion(ctx, p.def.Name, p.def.Version); err != nil {
			return err
		}
	}
	return nil
}

// CatchUp brings every projector up to the end of the log, in order.
func (r *Runner) CatchUp(ctx context.Context) error {
	for _, p := range r.projectors {
		if err := p.catchUp(ctx); err != nil {
			return fmt.Errorf("projector %s: %w", p.def.Name, err)
		}
	}
	return nil
}

// Rebuild truncates every projector and replays the whole log.
func (r *Runner) Rebuild(ctx context.Context) error {
	for _, p := range r.projectors {
		if err := p.p.RequestTruncate(ctx); err != nil {
			return err
		}
	}
	return r.CatchUp(ctx)
}

func (r *Runner) drive(ctx context.Context, p *runner, nudge <-chan struct{}) {
	t := time.NewTicker(PollEvery)
	defer t.Stop()
	for {
		if err := p.catchUp(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("projection: projecting", "projector", p.def.Name, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-nudge:
		}
	}
}

func (p *runner) catchUp(ctx context.Context) error {
	for {
		if p.def.Begin != nil {
			p.def.Begin()
		}
		res, err := p.p.Update(ctx)
		if err != nil {
			return err
		}
		if p.def.Committed != nil {
			p.def.Committed()
		}
		if !res.Updated() {
			return nil
		}
	}
}
