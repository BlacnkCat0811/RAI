package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/hrref"
	"rai/server/internal/modelinput"
	"rai/server/internal/syncing"

	"github.com/jackc/pgx/v5"
)

// LatestAnalysisParameters returns the newest explicit TRIMP parameter set.
// No row means the athlete has not saved personal values; callers must not
// substitute defaults.
func (s *Store) LatestAnalysisParameters(ctx context.Context, p syncing.Principal) (*analysis.Parameters, error) {
	if !syncing.ValidID(p.DatasetID) {
		return nil, syncing.Fail(409, "dataset_unavailable")
	}
	var out analysis.Parameters
	err := s.Pool.QueryRow(ctx, `SELECT version,resting_hr,max_hr,coefficient_a,coefficient_b,provenance
	 FROM analysis_parameter_sets WHERE dataset_id=$1 ORDER BY version DESC LIMIT 1`, p.DatasetID).
		Scan(&out.Version, &out.RestHR, &out.MaxHR, &out.A, &out.B, &out.Provenance)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// hrReferenceAt is the latest-effective hr_reference/2 entry effective at at,
// the same choice the model stack makes (hrref.pick): newest effective date,
// then newest entry. Revoked entries are excluded.
func hrReferenceAt(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, dataset string, at time.Time) (*modelinput.HRReference, error) {
	var out modelinput.HRReference
	var payload []byte
	var from time.Time
	err := q.QueryRow(ctx, hrReferenceAtSQL, dataset, at).Scan(&out.ID, &from, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseHRReference(out.ID, from, payload), nil
}

// hrReferenceAtSQL selects (id, effective_from, payload) of the HR reference
// effective at the instant $2 of dataset $1; hrReferenceAt and batched reads
// share it.
const hrReferenceAtSQL = `SELECT i.id::text,i.effective_from,i.payload FROM athlete_model_inputs i
 WHERE i.dataset_id=$1 AND i.kind='hr_reference' AND i.input_schema='rai.hr_reference/2' AND i.revokes_id IS NULL
 AND i.effective_from<=$2 AND (i.effective_through IS NULL OR i.effective_through>$2)
 AND NOT EXISTS(SELECT 1 FROM athlete_model_inputs r WHERE r.dataset_id=i.dataset_id AND r.revokes_id=i.id)
 ORDER BY i.effective_from DESC,i.created_at DESC,i.id LIMIT 1`

// parseHRReference decodes one stored HR reference; nil when it is unusable.
func parseHRReference(id string, from time.Time, payload []byte) *modelinput.HRReference {
	var x struct {
		Max    float64  `json:"maxHR"`
		Rest   *float64 `json:"restingHR"`
		At     string   `json:"measuredAt"`
		Method string   `json:"method"`
	}
	if json.Unmarshal(payload, &x) != nil || x.Max <= 0 {
		return nil
	}
	out := modelinput.HRReference{ID: id, MaxHR: x.Max, RestingHR: x.Rest, MeasuredAt: x.At, Method: x.Method}
	out.EffectiveFrom = from.UTC().Format(time.RFC3339)
	return &out
}

// CurrentHRReference returns the HR reference effective now, or nil.
func (s *Store) CurrentHRReference(ctx context.Context, p syncing.Principal) (*modelinput.HRReference, error) {
	if !syncing.ValidID(p.DatasetID) {
		return nil, syncing.Fail(409, "dataset_unavailable")
	}
	return hrReferenceAt(ctx, s.Pool, p.DatasetID, time.Now())
}

// observedMaxHRTx is the highest sustained 15 s peak heart rate (or 30 s median
// fallback) of any running Workout in the last 365 days, from the current
// feature cache (with a current-generation fallback to the active stack's
// model_workout_results only). Only values that round into the valid setting
// range [30, 220) bpm count. It is only a suggestion for the user to confirm;
// models never use it directly.
func observedMaxHRTx(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, dataset, stack string, now time.Time, loc *time.Location) (*hrref.MaxSuggestion, error) {
	var id string
	var start time.Time
	var v *float64
	// The bounds are applied before LIMIT 1 so one out-of-range peak (one that
	// rounds to 220 bpm) cannot hide the valid ones below it. Without an
	// active stack only the stack-independent feature cache is read.
	err := q.QueryRow(ctx, `SELECT w.workout_uuid::text,w.event_start,x.peak
 FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 LEFT JOIN workout_feature_cache f ON f.dataset_id=w.dataset_id AND f.workout_uuid=w.workout_uuid
  AND f.feature_contract=$3 AND f.fact_generation=COALESCE(d.generation,0)
 LEFT JOIN LATERAL (
  SELECT p.feature FROM model_workout_results p
  WHERE p.dataset_id=w.dataset_id AND p.workout_uuid=w.workout_uuid AND p.fact_generation=COALESCE(d.generation,0)
   AND p.stack_id=$4
  ORDER BY p.updated_at DESC LIMIT 1
 ) r ON f.workout_uuid IS NULL
 CROSS JOIN LATERAL (SELECT COALESCE((f.feature->'runFitness'->>'peakHR15')::float8,(f.feature->'heartRate'->>'robustMax30sMedian')::float8,
          (r.feature->'runFitness'->>'peakHR15')::float8,(r.feature->'heartRate'->>'robustMax30sMedian')::float8) AS peak) x
 WHERE w.dataset_id=$1 AND w.activity_type=37 AND w.event_start>$2
  AND x.peak>=$5 AND x.peak<$6
 ORDER BY x.peak DESC,w.event_start DESC,w.workout_uuid LIMIT 1`, dataset, now.AddDate(-1, 0, 0), featureContract(), stack,
		hrref.MinBPM-0.5, hrref.MaxBPM-0.5).Scan(&id, &start, &v)
	if errors.Is(err, pgx.ErrNoRows) || v == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rounded := math.Round(*v)
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) || rounded < hrref.MinBPM || rounded >= hrref.MaxBPM {
		return nil, nil
	}
	return &hrref.MaxSuggestion{
		Value:         rounded,
		Date:          start.In(loc).Format(time.DateOnly),
		ObservedAt:    start.UTC().Truncate(time.Second).Format(time.RFC3339),
		WorkoutID:     id,
		PolicyVersion: hrref.SuggestionPolicy,
	}, nil
}
