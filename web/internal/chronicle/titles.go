package chronicle

import (
	"context"
	"log/slog"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/accolades"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Titles aren't events the game reports: they are decided by replaying the standings at fixed
// checkpoints. The judge does that, and appends each title that changed hands to the
// title_changes log, which the titles projector then chronicles like any other log.
//
// The judge keeps no state of its own: who holds each title is the latest change in the log, and
// the last checkpoint judged is stored with the changes it produced.

const (
	// CheckpointEvery is how often the standings are judged. Checkpoints are aligned to the
	// clock, so they fall at the same moments whenever they're judged.
	CheckpointEvery = 10 * time.Minute
	// Settle is how long after a checkpoint it is judged: the mod retries batches that failed,
	// and stats arriving after a checkpoint was judged are not counted in it.
	Settle = 2 * time.Minute

	// judgeEvery is how often the judge looks for settled checkpoints.
	judgeEvery = time.Minute
)

// JudgeStore is what the title judge reads and writes. Implemented by store.Store.
type JudgeStore interface {
	ListWorlds(ctx context.Context) ([]store.World, error)
	TitleHolders(ctx context.Context, worldID string) (map[string]string, *time.Time, error)
	ChronicleCheckpoints(ctx context.Context, worldID string, after *time.Time, until time.Time, every time.Duration) ([]time.Time, error)
	AccoladeMetricsAsOf(ctx context.Context, worldID string, q store.MetricsQuery, asOf *time.Time) ([]store.PlayerMetrics, error)
	RecordTitleCheckpoint(ctx context.Context, worldID string, at time.Time, changes []store.TitleChange) error
}

type titleJudge struct {
	store JudgeStore
	log   *slog.Logger
	now   func() time.Time
}

func (j *titleJudge) run(ctx context.Context) {
	t := time.NewTicker(judgeEvery)
	defer t.Stop()
	for {
		j.judgeAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (j *titleJudge) judgeAll(ctx context.Context) {
	worlds, err := j.store.ListWorlds(ctx)
	if err != nil {
		j.log.Error("chronicle: listing worlds", "err", err)
		return
	}
	for _, w := range worlds {
		if err := j.judgeWorld(ctx, w.WorldID); err != nil && ctx.Err() == nil {
			j.log.Error("chronicle: judging titles", "world_id", w.WorldID, "err", err)
		}
	}
}

// judgeWorld judges every settled checkpoint in the world not judged yet.
func (j *titleJudge) judgeWorld(ctx context.Context, worldID string) error {
	holders, through, err := j.store.TitleHolders(ctx, worldID)
	if err != nil {
		return err
	}
	checkpoints, err := j.store.ChronicleCheckpoints(ctx, worldID, through, j.now().Add(-Settle), CheckpointEvery)
	if err != nil {
		return err
	}
	if len(checkpoints) > 50 {
		j.log.Info("chronicle: judging title history", "world_id", worldID, "checkpoints", len(checkpoints))
	}
	for _, cp := range checkpoints {
		metrics, err := j.store.AccoladeMetricsAsOf(ctx, worldID, accolades.Query, &cp)
		if err != nil {
			return err
		}
		var changes []store.TitleChange
		for _, s := range accolades.Rank(metrics) {
			if s.Champion == nil || s.Champion.UID == holders[s.Key] {
				continue
			}
			changes = append(changes, store.TitleChange{
				Accolade: s.Key, PlayerUID: s.Champion.UID, PreviousPlayerUID: holders[s.Key], Value: s.Champion.Value,
			})
		}
		if err := j.store.RecordTitleCheckpoint(ctx, worldID, cp, changes); err != nil {
			return err
		}
		for _, c := range changes {
			holders[c.Accolade] = c.PlayerUID
		}
	}
	return nil
}
