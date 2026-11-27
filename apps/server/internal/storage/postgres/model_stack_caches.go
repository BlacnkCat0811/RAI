package postgres

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/hrref"
	"rai/server/internal/modelmanifest"
	te "rai/server/internal/trainingeffect"
	tl "rai/server/internal/trainingload"
	vo2 "rai/server/internal/vo2max"
	wf "rai/server/internal/workoutfeatures"
)

// workoutCacheKey marks the day-release value carrying per-Workout cache
// updates. It is written to model_workout_results, never published.
const workoutCacheKey = "workout_caches"

// workoutCacheRow is one cached calculation: the input key and its JSON value
// (JSON null when the calculation produced no result).
type workoutCacheRow struct {
	id, key string
	value   []byte
}

// workoutCacheCopy is a cached feature that this stack's row does not hold
// yet; the day release copies it into that row, with the VO2 and effect
// caches of another stack's row (from, empty when none was borrowed).
type workoutCacheCopy struct {
	id, from   string
	generation int64
}

type workoutCaches struct {
	vo2, effect []workoutCacheRow
	copies      []workoutCacheCopy
}

// The VO2 and effect caches are shared between stacks (a new stack borrows an
// older stack's row for the same inputs), so their keys carry the identity of
// every constant the calculation reads, not only the hand-edited policy name:
// a stack that changes a constant must not reuse the old results.
// vo2EvidencePolicy is the VO2 component's manifest config hash (its design
// string, edited with any formula change); effectPolicy is the training effect
// config hash, derived from the constants themselves.
var (
	vo2EvidencePolicy = sync.OnceValue(func() string {
		return "vo2-evidence/2:" + vo2.Version + ":" + modelmanifest.Current().VO2Max.ConfigHash
	})
	effectPolicy = sync.OnceValue(func() string { return "effect/2:" + te.ConfigHash() })
)

// stackVO2Key covers every input of stackVO2Evidence: the Workout's facts (fact
// generation and content hash identify the raw snapshot; first receipt is its
// known-at), its features, the HR reference and the calendar.
func stackVO2Key(w stackWorkout, dose tl.Reference, ref hrref.Snapshot, loc *time.Location) string {
	estimated := ref.Evidence != nil && (ref.Evidence.MaxHR.Status == "estimated" || ref.Evidence.RestingHR.Status == "estimated")
	return featureHash(struct {
		Policy                    string
		Workout, FactHash         string
		FactGeneration, Known     int64
		Feature                   string
		Dose                      tl.Reference
		MaxMeasured, RestMeasured int64
		Estimated                 bool
		Zone                      string
	}{vo2EvidencePolicy(), w.id, w.factHash, w.factGeneration, w.known.UnixMicro(), w.feature.Evidence.InputHash,
		dose, ref.HRMax.MeasuredAt, ref.RestingHR.MeasuredAt, estimated, loc.String()})
}

// cachedVO2Evidence decodes a cached evaluation; ok=false means unusable.
func cachedVO2Evidence(raw []byte) (*vo2.Evidence, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	if string(raw) == "null" {
		return nil, true
	}
	var v vo2.Evidence
	if json.Unmarshal(raw, &v) != nil || v.WorkoutID == "" {
		return nil, false
	}
	return &v, true
}

// stackEffectKey covers every input of te.Calculate. The effort points are
// identified by the facts they are derived from and the effort policy
// instead of being hashed point by point.
func stackEffectKey(w stackWorkout, in te.Input) string {
	in.Effort = nil
	var schema, policy string
	if w.feature.Effort != nil {
		schema, policy = w.feature.Effort.Schema, w.feature.Effort.Policy
	}
	return featureHash(struct {
		Policy                     string
		Input                      te.Input
		FactHash                   string
		FactGeneration             int64
		Feature                    string
		EffortSchema, EffortPolicy string
		HasEffort                  bool
	}{effectPolicy(), in, w.factHash, w.factGeneration, w.feature.Evidence.InputHash, schema, policy, w.feature.Effort != nil})
}

// loadEffortPoints restores the effort points of cached features that were
// read without them, in one query on the same snapshot.
func loadEffortPoints(ctx context.Context, tx pgx.Tx, dataset string, workouts []*stackWorkout) error {
	byID := map[string]*stackWorkout{}
	ids := make([]string, 0, len(workouts))
	for _, w := range workouts {
		if w.pointsOmitted && w.feature.Effort != nil {
			byID[w.id] = w
			ids = append(ids, w.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT f.workout_uuid::text,f.fact_generation,f.feature->'effort'->'points' FROM workout_feature_cache f
 WHERE f.dataset_id=$1 AND f.feature_contract=$2 AND f.workout_uuid=ANY($3::uuid[])`, dataset, featureContract(), ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var gen int64
		var raw []byte
		if err := rows.Scan(&id, &gen, &raw); err != nil {
			return err
		}
		w := byID[id]
		if w == nil || gen != w.factGeneration {
			continue
		}
		effort := *w.feature.Effort
		effort.Points = nil
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &effort.Points); err != nil {
				return err
			}
		}
		w.feature.Effort = &effort
		w.pointsOmitted = false
	}
	return rows.Err()
}

// copyWorkoutCaches copies the cached features this release read into this
// stack's rows that do not hold them, before loads and cache updates are
// written to those rows. The VO2 and effect caches come from the borrowed
// row of another stack (if any) and replace the row's own, which were keyed
// to another feature. Only a cache row still at the fact generation that was
// read is copied; this stack's load (if any) is kept, as in a cache fill.
// The copy runs inside PostgreSQL, so no feature JSON passes through Go.
func copyWorkoutCaches(ctx context.Context, tx pgx.Tx, dataset, stack string, copies []workoutCacheCopy) error {
	if len(copies) == 0 {
		return nil
	}
	ids, froms, gens := make([]string, len(copies)), make([]string, len(copies)), make([]int64, len(copies))
	for i, c := range copies {
		ids[i], froms[i], gens[i] = c.id, c.from, c.generation
	}
	_, err := tx.Exec(ctx, `INSERT INTO model_workout_results(dataset_id,stack_id,workout_uuid,fact_generation,source_epoch,feature,exposure,vo2_key,vo2_evidence,effect_key,effect)
 SELECT f.dataset_id,$2,f.workout_uuid,f.fact_generation,f.source_epoch,f.feature,f.exposure,p.vo2_key,p.vo2_evidence,p.effect_key,p.effect
 FROM unnest($3::uuid[],$4::text[],$5::bigint[]) v(id,s,g)
 JOIN workout_feature_cache f ON f.dataset_id=$1 AND f.workout_uuid=v.id AND f.feature_contract=$6 AND f.fact_generation=v.g
 LEFT JOIN model_workout_results p ON p.dataset_id=$1 AND p.stack_id=v.s AND p.workout_uuid=v.id AND p.fact_generation=v.g
  AND p.exposure->>'inputHash'=f.exposure->>'inputHash'
 ON CONFLICT(dataset_id,stack_id,workout_uuid) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,source_epoch=EXCLUDED.source_epoch,
 feature=EXCLUDED.feature,exposure=EXCLUDED.exposure,vo2_key=EXCLUDED.vo2_key,vo2_evidence=EXCLUDED.vo2_evidence,
 effect_key=EXCLUDED.effect_key,effect=EXCLUDED.effect,updated_at=clock_timestamp()`, dataset, stack, ids, froms, gens, featureContract())
	return err
}

// writeWorkoutCaches stores the cache updates of a day release.
func writeWorkoutCaches(ctx context.Context, tx pgx.Tx, dataset, stack string, c workoutCaches) error {
	for _, set := range []struct {
		rows []workoutCacheRow
		sql  string
	}{
		{c.vo2, `UPDATE model_workout_results r SET vo2_key=v.k,vo2_evidence=v.j FROM unnest($3::uuid[],$4::text[],$5::jsonb[]) v(id,k,j)
 WHERE r.dataset_id=$1 AND r.stack_id=$2 AND r.workout_uuid=v.id`},
		{c.effect, `UPDATE model_workout_results r SET effect_key=v.k,effect=v.j FROM unnest($3::uuid[],$4::text[],$5::jsonb[]) v(id,k,j)
 WHERE r.dataset_id=$1 AND r.stack_id=$2 AND r.workout_uuid=v.id`},
	} {
		if len(set.rows) == 0 {
			continue
		}
		ids, keys, values := make([]string, len(set.rows)), make([]string, len(set.rows)), make([]string, len(set.rows))
		for i, r := range set.rows {
			ids[i], keys[i], values[i] = r.id, r.key, string(r.value)
		}
		if _, err := tx.Exec(ctx, set.sql, dataset, stack, ids, keys, values); err != nil {
			return err
		}
	}
	return nil
}

// restoreArtifactEffort fills the effort points of a feature artifact built
// from a cached feature that was read without them.
func restoreArtifactEffort(ctx context.Context, tx pgx.Tx, dataset, stack string, f *wf.WorkoutFeatures) error {
	if f.Effort == nil || f.Effort.Points != nil {
		return nil
	}
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT feature->'effort'->'points' FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`,
		dataset, stack, f.WorkoutID).Scan(&raw)
	if err == pgx.ErrNoRows || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err != nil {
		return err
	}
	effort := *f.Effort
	if err := json.Unmarshal(raw, &effort.Points); err != nil {
		return err
	}
	f.Effort = &effort
	return nil
}
