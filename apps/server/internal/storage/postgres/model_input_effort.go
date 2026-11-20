package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"rai/server/internal/modelinput"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/syncing"
	wf "rai/server/internal/workoutfeatures"

	"github.com/jackc/pgx/v5"
)

func (s *Store) commitWorkoutEffort(ctx context.Context, p syncing.Principal, c modelinput.Canonical, hash []byte) (modelinput.Receipt, error) {
	var out modelinput.Receipt
	if !syncing.ValidID(p.DatasetID) || !syncing.ValidID(p.DeviceID) {
		return out, modelinput.ErrNotFound
	}
	var payload struct {
		WorkoutID string `json:"workoutID"`
		Mode      string `json:"mode"`
		Segment   *struct {
			rf.EffortSegment
			ConfirmedActualBounds bool `json:"confirmedActualBounds"`
		} `json:"segment"`
	}
	if err := json.Unmarshal(c.Payload, &payload); err != nil {
		return out, modelinput.ErrInvalid
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// Serialize duplicate detection with all model writes for this dataset.
	var dataset string
	if err = tx.QueryRow(ctx, `SELECT ds.id::text FROM datasets ds WHERE ds.id=$1 AND ds.retired_at IS NULL
 AND EXISTS(SELECT 1 FROM devices d WHERE d.dataset_id=ds.id AND d.id=$2 AND d.revoked_at IS NULL AND d.can_collect) FOR UPDATE`,
		p.DatasetID, p.DeviceID).Scan(&dataset); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return out, modelinput.ErrNotFound
		}
		return out, err
	}

	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM athlete_model_inputs WHERE dataset_id=$1 AND id=$2)`,
		dataset, c.ID).Scan(&exists); err != nil {
		return out, err
	}
	// The typed commit verifies the immutable request and replays its original
	// receipt even when facts or the effective label have since changed.
	if !exists {
		if seg := payload.Segment; seg != nil && modelinput.IsTT30(payload.Mode, seg.Duration) {
			if err := validateTT30Bounds(ctx, tx, dataset, payload.WorkoutID, seg.EffortSegment, seg.ConfirmedActualBounds); err != nil {
				return out, err
			}
		}
		now := time.Now()
		if c.SupersedesID == nil && c.EffectiveThrough == nil && !c.EffectiveFrom.After(now) {
			workout := strings.ToLower(payload.WorkoutID)
			inputs, err := stackInputs(ctx, tx, dataset, now, stackInputQuery{
				from: now, through: now, schemas: []string{modelinput.SchemaWorkoutEffort}, workouts: []string{workout},
			})
			if err != nil {
				return out, err
			}
			for _, label := range stackEfforts(inputs, now) {
				sameSegment := label.Segment == nil && payload.Segment == nil ||
					label.Segment != nil && payload.Segment != nil && *label.Segment == payload.Segment.EffortSegment
				if label.Kind == effortKind(payload.Mode) && sameSegment && label.EffectiveThrough == nil {
					return out, modelinput.ErrEffortAlreadyConfirmed
				}
			}
		}
	}
	out, err = writeTypedModelInput(ctx, tx, p, c.ID, c.Kind, c.EffectiveFrom, c.EffectiveThrough,
		c.SupersedesID, nil, c.Schema, hash, c.Payload, c.Provenance)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func validateTT30Bounds(ctx context.Context, tx pgx.Tx, dataset, workout string, seg rf.EffortSegment, confirmed bool) error {
	var start, end time.Time
	err := tx.QueryRow(ctx, `SELECT event_start,event_end FROM workouts WHERE dataset_id=$1 AND workout_uuid=$2 AND activity_type=37`,
		dataset, workout).Scan(&start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return modelinput.ErrNotFound
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT event_start,event_end,duration_us,payload->'configuration' FROM workout_activities
 WHERE dataset_id=$1 AND workout_uuid=$2 ORDER BY event_start LIMIT 4`, dataset, workout)
	if err != nil {
		return err
	}
	activities, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (wf.Activity, error) {
		var a wf.Activity
		var from time.Time
		var through *time.Time
		err := row.Scan(&from, &through, &a.DurationUs, &a.Configuration)
		a.Start = from.UnixMicro()
		if through != nil {
			us := through.UnixMicro()
			a.End = &us
		}
		return a, err
	})
	if err != nil {
		return err
	}
	main := wf.TT30MainActivity(wf.RawWorkoutSnapshot{Start: start.UnixMicro(), End: end.UnixMicro(), Activities: activities})
	if main != nil && !rf.TT30MainComplete(main) {
		return modelinput.ErrTT30MainIncomplete
	}
	if seg.StartOffset+seg.Duration > end.Sub(start).Seconds() ||
		!rf.TT30MatchesRecordedMain(main, start.UnixMicro(), seg.StartOffset, seg.Duration) {
		return modelinput.ErrTT30MainBounds
	}
	if main == nil && !confirmed {
		return modelinput.ErrTT30MainUnconfirmed
	}
	return nil
}
