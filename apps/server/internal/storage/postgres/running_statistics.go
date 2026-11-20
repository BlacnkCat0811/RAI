package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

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
	for _, t := range targets {
		w := t.workout
		w.StartUs = t.start.UnixMicro()
		w.PaceZones = []product.RunningPaceZone{}
		if w.AverageHeartRateBpm == nil {
			facts, err := cachedWorkoutFacts(ctx, tx, p, w.ID)
			var se *syncing.Error
			switch {
			case err == nil:
				w.AverageHeartRateBpm = facts.average(workoutdetail.HeartRate, facts.stats(), w.DurationS)
			case errors.As(err, &se) && se.Status == 413:
				// This Workout has no statistic and too many observations to read.
			default:
				return nil, err
			}
		}
		if fiveZone {
			review, published, err := publishedPaceReviewForRelease(ctx, tx, p.DatasetID, w.ID, t.start, t.end, act)
			if err != nil {
				return nil, err
			}
			if !published {
				d := &workoutDetailData{ID: w.ID, Start: t.start, End: t.end}
				if err := loadPaceAnalysis(ctx, tx, p, w.ID, d); err != nil {
					return nil, err
				}
				review = d.PaceAnalysis
			}
			if review != nil && review.FiveZoneReview != nil {
				z := review.FiveZoneReview.Summary
				if z != nil && z.PaceZonePolicyVersion == workoutdetail.PaceZonePolicyV4 && z.PaceZoneStatus == "available" {
					for _, exposure := range z.PaceExposure {
						w.PaceZones = append(w.PaceZones, product.RunningPaceZone{Zone: exposure.Zone, DistanceMeters: exposure.DistanceMeters})
					}
				}
			}
		}
		out = append(out, w)
	}
	return out, tx.Commit(ctx)
}
