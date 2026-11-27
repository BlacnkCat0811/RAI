package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	am "rai/server/internal/athletemodel"
	"rai/server/internal/product"
	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
)

// RunningStatisticsWorkouts uses one read snapshot for summary facts, published
// load, and the same personal five-zone review shown on the Workout detail.
func (s *Store) RunningStatisticsWorkouts(ctx context.Context, p syncing.Principal, from, to time.Time) ([]product.RunningStatisticsWorkout, error) {
	if !to.After(from) || to.Sub(from) > MaxDistributionWindow {
		return nil, syncing.Fail(422, "invalid_statistics_window")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT w.workout_uuid::text,w.event_start,w.event_end,w.duration_us/1000000.0,`+productDistance+`,m.load,
 (hr.payload->'average'->>'value')::float8`+productWorkoutFrom+`
 LEFT JOIN workout_statistics hr ON hr.dataset_id=w.dataset_id AND hr.workout_uuid=w.workout_uuid AND hr.sample_type=$5
 WHERE w.dataset_id=$1 AND w.activity_type=37 AND w.event_start>=$2 AND w.event_start<$3
 ORDER BY w.event_start,w.workout_uuid LIMIT $4`, p.DatasetID, from, to, MaxDistributionWorkouts+1, workoutdetail.HeartRate)
	if err != nil {
		return nil, err
	}
	type target struct {
		workout    product.RunningStatisticsWorkout
		start, end time.Time
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (target, error) {
		var t target
		w := &t.workout
		err := row.Scan(&w.ID, &t.start, &t.end, &w.DurationS, &w.DistanceM, &w.Load, &w.AverageHeartRateBpm)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	if len(targets) > MaxDistributionWorkouts {
		return nil, syncing.Fail(422, "statistics_window_too_large")
	}
	out := make([]product.RunningStatisticsWorkout, 0, len(targets))
	if len(targets) == 0 {
		return out, tx.Commit(ctx)
	}
	act, err := activeFitnessRelease(ctx, tx, p.DatasetID)
	if err != nil && !errors.Is(err, am.ErrNotActivated) && !errors.Is(err, am.ErrUnsupportedRelease) {
		return nil, err
	}
	fiveZone := err == nil && act.release.SupportsFiveZonePace()
	// Published reviews first. Every run without one is replayed; a month
	// holds about twenty, whose 90-day histories overlap almost entirely, so
	// the history is loaded once for all of them instead of once per run.
	reviews := make([]*workoutdetail.PaceAnalysis, len(targets))
	var replay []int
	if fiveZone {
		for i, t := range targets {
			review, published, err := publishedPaceReviewForRelease(ctx, tx, p.DatasetID, t.workout.ID, t.start, t.end, act)
			if err != nil {
				return nil, err
			}
			if published {
				reviews[i] = review
			} else {
				replay = append(replay, i)
			}
		}
	}
	for i := range targets {
		if targets[i].workout.AverageHeartRateBpm == nil {
			facts, err := cachedWorkoutFacts(ctx, tx, p, targets[i].workout.ID)
			var se *syncing.Error
			switch {
			case err == nil:
				targets[i].workout.AverageHeartRateBpm = facts.average(workoutdetail.HeartRate, facts.stats(), targets[i].workout.DurationS)
			case errors.As(err, &se) && se.Status == 413:
				// This Workout has no statistic and too many observations to read.
			default:
				return nil, err
			}
		}
	}
	txClosed := false
	if len(replay) > 0 {
		rel := &paceRelease{stack: act.stack, tz: act.tz, manifest: act.manifest, fiveZone: true}
		generations := make([]int64, len(replay))
		var newest int64
		for k, i := range replay {
			if err := tx.QueryRow(ctx, `SELECT generation FROM dirty_scopes WHERE dataset_id=$1 AND scope_key='workout:HKWorkoutTypeIdentifier:'||$2`, p.DatasetID, targets[i].workout.ID).Scan(&generations[k]); err != nil {
				return nil, err
			}
			newest = max(newest, generations[k])
		}
		captured := time.Now().UTC()
		var shared *paceInputs
		if len(replay) > 1 {
			// Targets are ordered by start; the shared window ends at the
			// latest end. A window too large for one load replays per run.
			latest := targets[replay[0]].end
			for _, i := range replay {
				latest = maxTime(latest, targets[i].end)
			}
			shared, err = readPaceInputs(ctx, tx, p.DatasetID, rel, newest, targets[replay[0]].start, latest, captured)
			var f *analysis.Failure
			if err != nil && !errors.As(err, &f) {
				return nil, err
			}
		}
		if shared != nil {
			// Preload each replayed run's raw snapshot inside the same
			// REPEATABLE READ transaction, then release the transaction before
			// running CPU-bound Huber pace replay so long replays never hit
			// idle_in_transaction_session_timeout.
			shared.raws = make(map[string]preloadedRaw, len(replay))
			for k, i := range replay {
				id := targets[i].workout.ID
				raw, rawErr := cachedStackRaw(ctx, tx, p.DatasetID, rel.stack, id, generations[k])
				if rawErr != nil {
					var f *analysis.Failure
					if !errors.As(rawErr, &f) {
						return nil, rawErr
					}
				}
				shared.raws[id] = preloadedRaw{raw: raw, err: rawErr}
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			txClosed = true
		}
		replayTx := tx
		if txClosed {
			replayTx = nil
		}
		for k, i := range replay {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			t := targets[i]
			review, err := computePaceAnalysis(ctx, replayTx, p.DatasetID, t.workout.ID, t.start, t.end, generations[k], captured, rel, nil, shared)
			if err != nil {
				return nil, err
			}
			reviews[i] = review
		}
	}
	if !txClosed {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
	}
	for i, t := range targets {
		w := t.workout
		w.StartUs = t.start.UnixMicro()
		w.PaceZones = []product.RunningPaceZone{}
		if review := reviews[i]; review != nil && review.FiveZoneReview != nil {
			z := review.FiveZoneReview.Summary
			if z != nil && z.PaceZonePolicyVersion == workoutdetail.PaceZonePolicyV4 && z.PaceZoneStatus == "available" {
				for _, exposure := range z.PaceExposure {
					w.PaceZones = append(w.PaceZones, product.RunningPaceZone{Zone: exposure.Zone, DistanceMeters: exposure.DistanceMeters})
				}
			}
		}
		out = append(out, w)
	}
	return out, nil
}
