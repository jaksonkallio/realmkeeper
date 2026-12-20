package chronicle

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/accolades"
	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Titles aren't events the game reports: they are decided by replaying the standings at fixed
// checkpoints. The title judge does that, and appends a title-changed event to the world's log
// for each title that changed hands, which the titles projector then chronicles. Its memory (the
// last checkpoint judged, and who held each title then) is stored with the events it appends.
//
// The standings are read from the stats projection, so a checkpoint is judged only once it has
// settled (late batches have arrived) and only while the projection is caught up with the log.

const (
	// CheckpointEvery is how often the standings are judged. Checkpoints are aligned to the
	// clock, so they fall at the same moments whenever they're judged.
	CheckpointEvery = 10 * time.Minute
	// Settle is how long after a checkpoint it is judged: the mod retries batches that failed,
	// and stats arriving after a checkpoint was judged are not counted in it.
	Settle = 2 * time.Minute

	// judgeEvery is how often the judges look for settled checkpoints and playtime reached.
	judgeEvery = time.Minute
)

// JudgeStore is what the title judge reads and writes. Implemented by store.Store.
type JudgeStore interface {
	ListWorlds(ctx context.Context) ([]store.World, error)
	TitleJudging(ctx context.Context, worldID string) (map[string]string, *time.Time, error)
	ChronicleCheckpoints(ctx context.Context, worldID string, after *time.Time, until time.Time, every time.Duration) ([]time.Time, error)
	AccoladeMetricsAsOf(ctx context.Context, worldID string, q store.MetricsQuery, asOf *time.Time) ([]store.PlayerMetrics, error)
	RecordTitleCheckpoint(ctx context.Context, worldID string, prev *time.Time, at time.Time, holders map[string]string, changes []events.TitleChangedPayload) error
	StatsCaughtUp(ctx context.Context) (bool, error)
	PlaytimeReached(ctx context.Context, worldID string, thresholds []int64) ([]events.PlaytimeReachedPayload, error)
	RecordPlaytime(ctx context.Context, worldID string, reached []events.PlaytimeReachedPayload) error
}

// judges append what they decide to the world's log.
type judges struct {
	store JudgeStore
	log   *slog.Logger
	now   func() time.Time
}

func (j *judges) run(ctx context.Context) {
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

func (j *judges) judgeAll(ctx context.Context) {
	// Titles are judged from the stats projection, so only once it has projected everything
	// logged so far: during startup catch-up or a rebuild its counts are partial, and a
	// checkpoint, once judged, is never judged again.
	statsReady, err := j.store.StatsCaughtUp(ctx)
	if err != nil {
		j.log.Error("chronicle: checking the stats projection", "err", err)
		statsReady = false
	}
	worlds, err := j.store.ListWorlds(ctx)
	if err != nil {
		j.log.Error("chronicle: listing worlds", "err", err)
		return
	}
	for _, w := range worlds {
		if statsReady {
			if err := j.judgeTitles(ctx, w); err != nil && ctx.Err() == nil {
				j.log.Error("chronicle: judging titles", "world_id", w.WorldID, "err", err)
			}
		}
		if err := j.judgePlaytime(ctx, w.WorldID); err != nil && ctx.Err() == nil {
			j.log.Error("chronicle: judging playtime", "world_id", w.WorldID, "err", err)
		}
	}
}

// judgeTitles judges every settled checkpoint in the world not judged yet. The stats projection
// must have caught up (see judgeAll).
func (j *judges) judgeTitles(ctx context.Context, world store.World) error {
	worldID := world.WorldID
	holders, through, err := j.store.TitleJudging(ctx, worldID)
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
		var changes []events.TitleChangedPayload
		for _, s := range accolades.Rank(metrics, world.SpawnZ) {
			if s.Champion == nil || s.Champion.UID == holders[s.Key] {
				continue
			}
			changes = append(changes, events.TitleChangedPayload{
				Accolade: s.Key, PlayerUID: s.Champion.UID, PreviousPlayerUID: holders[s.Key], At: cp, Value: s.Champion.Value,
			})
		}
		after := maps.Clone(holders)
		for _, c := range changes {
			after[c.Accolade] = c.PlayerUID
		}
		if err := j.store.RecordTitleCheckpoint(ctx, worldID, through, cp, after, changes); err != nil {
			if errors.Is(err, store.ErrTitleJudgingMoved) {
				return nil // another instance is judging this world; the next round starts from what it recorded
			}
			return err
		}
		holders, through = after, &cp
	}
	return nil
}

// judgePlaytime appends a playtime-reached event for each hours milestone reached since it last
// looked. Play time is counted from snapshots, which aren't events, so it's judged rather than
// projected.
func (j *judges) judgePlaytime(ctx context.Context, worldID string) error {
	reached, err := j.store.PlaytimeReached(ctx, worldID, store.Milestones.Hours)
	if err != nil || len(reached) == 0 {
		return err
	}
	return j.store.RecordPlaytime(ctx, worldID, reached)
}
