package postgres

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	vo2 "rai/server/internal/vo2max"
	wf "rai/server/internal/workoutfeatures"
)

// A day job caches the features and HR exposure of every running Workout in
// its 186-day window in workout_feature_cache before it opens its bounded
// read-only transaction. Each Workout is loaded in its own short read
// transaction, computed outside any transaction and committed on its own, so
// a feature contract change (which leaves the new stack with no cached
// feature at all) is no longer computed inside the 45-second day transaction,
// and a job that stops part way keeps every Workout it already cached. The
// day transaction then only reads the cache; it still computes the few
// Workouts whose facts changed after the fill, exactly as before.

// featureContract keys workout_feature_cache: every identity the day job
// checks before it reuses a cached feature (see cachedFeatureValid).
var featureContract = sync.OnceValue(func() string {
	return featureHash([]string{wf.Schema, wf.Algorithm, wf.Version, wf.StackID(), wf.RunFitnessSchema, wf.RunFitnessPolicy(),
		wf.EffortSchema, wf.EffortPolicy, wf.ExposureSchema})
})

// cachedFeatureValid reports whether a cached feature and exposure belong to
// this Workout and the current feature contract.
func cachedFeatureValid(f wf.WorkoutFeatures, e wf.HRExposure, id string) bool {
	return f.WorkoutID == id && e.WorkoutID == id &&
		f.Schema == wf.Schema && f.Algorithm == wf.Algorithm && f.Version == wf.Version && f.StackID == wf.StackID() && e.Schema == wf.ExposureSchema &&
		f.RunFitness != nil && f.RunFitness.Schema == wf.RunFitnessSchema && f.RunFitness.Policy == wf.RunFitnessPolicy() &&
		f.Effort != nil && f.Effort.Schema == wf.EffortSchema && f.Effort.Policy == wf.EffortPolicy
}

// featureFillFailure is a Workout whose own facts could not be evaluated
// while the cache was filled. The day transaction records the same failure
// for that fact generation instead of loading the Workout again.
type featureFillFailure struct {
	generation int64
	code       string
}

type featureFillWindow struct {
	from, through time.Time
}

type featureFillTarget struct {
	id         string
	generation int64
}

type featureFillLoad struct {
	featureFillTarget
	raw *wf.RawWorkoutSnapshot
}

// fillStackFeatures caches the missing features of the day job's window. It
// does nothing for a job that the day transaction would not compute (stale
// generation, another manifest, a paused backfill). A technical error stops
// the fill and fails the job; the Workouts cached so far stay cached.
func (s *Store) fillStackFeatures(ctx context.Context, l Lease, stack, day, manifest string) (map[string]featureFillFailure, error) {
	window, ok, err := s.featureFillWindow(ctx, l, stack, day, manifest)
	if err != nil || !ok {
		return nil, err
	}
	if err := s.seedFeatureCache(ctx, l.DatasetID, stack, window); err != nil {
		return nil, err
	}
	targets, err := s.missingFeatures(ctx, l.DatasetID, window)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	return s.computeFeatureCache(ctx, l, stack, targets)
}

// featureFillWindow repeats the day transaction's currency checks and returns
// the Workout window it reads: event ends from 186 days before the day up to
// the end of the day or now, whichever is earlier.
func (s *Store) featureFillWindow(ctx context.Context, l Lease, stack, day, manifest string) (featureFillWindow, bool, error) {
	var timezone string
	var current bool
	var now time.Time
	err := s.Pool.QueryRow(ctx, `SELECT ds.timezone,d.generation=$3 AND rai_backfill_job_allowed($1,$4) AND EXISTS(
 SELECT 1 FROM analysis_model_channels m WHERE m.dataset_id=ds.id AND m.channel IN ('active','candidate') AND m.stack_id=$5
 AND m.extension_configs->>'rai.model_manifest/1'=$6 AND m.config_sha256=decode($6,'hex')),clock_timestamp()
 FROM datasets ds JOIN dirty_scopes d ON d.dataset_id=ds.id AND d.scope_key=$2 WHERE ds.id=$1 AND ds.retired_at IS NULL`,
		l.DatasetID, l.ScopeKey, l.TargetGeneration, l.ID, stack, manifest).Scan(&timezone, &current, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return featureFillWindow{}, false, nil
	}
	if err != nil || !current {
		return featureFillWindow{}, false, err
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return featureFillWindow{}, false, nil
	}
	date, err := time.ParseInLocation(time.DateOnly, day, loc)
	if err != nil || date.After(now) {
		return featureFillWindow{}, false, nil
	}
	return featureFillWindow{
		from:    date.AddDate(0, 0, -workoutLoadJobDays),
		through: minTime(now, date.AddDate(0, 0, 1).Add(-time.Microsecond)),
	}, true, nil
}

// seedFeatureCache copies, for Workouts of the window without a cached
// feature, a model_workout_results row of the same fact generation and
// feature contract (this stack's row first, then the newest of another
// stack). It runs inside PostgreSQL, so no JSON passes through the worker;
// rows written before this cache existed are reused instead of recomputed.
// The day transaction checks the copied contract again (cachedFeatureValid).
// The first job after this cache was introduced copies a whole window, so the
// statement gets more than the default bound.
func (s *Store) seedFeatureCache(ctx context.Context, dataset, stack string, w featureFillWindow) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='30s'`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `WITH missing AS MATERIALIZED (
 SELECT w.workout_uuid,w.workout_uuid::text id,COALESCE(d.generation,0) generation FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 WHERE w.dataset_id=$1 AND w.event_end>=$2 AND w.event_end<=$3 AND w.activity_type=37
 AND NOT EXISTS(SELECT 1 FROM workout_feature_cache f WHERE f.dataset_id=w.dataset_id AND f.workout_uuid=w.workout_uuid
  AND f.feature_contract=$5 AND f.fact_generation=COALESCE(d.generation,0)))
 INSERT INTO workout_feature_cache(dataset_id,workout_uuid,feature_contract,fact_generation,source_epoch,feature,exposure)
 SELECT DISTINCT ON (m.workout_uuid) p.dataset_id,m.workout_uuid,$5,p.fact_generation,p.source_epoch,p.feature,p.exposure
 FROM missing m JOIN model_workout_results p ON p.dataset_id=$1 AND p.workout_uuid=m.workout_uuid AND p.fact_generation=m.generation
 WHERE p.feature->>'workoutID'=m.id AND p.exposure->>'workoutID'=m.id
  AND p.feature->>'schemaVersion'=$6 AND p.feature->>'algorithm'=$7 AND p.feature->>'algorithmVersion'=$8 AND p.feature->>'stackID'=$9
  AND p.feature->'runFitness'->>'schemaVersion'=$10 AND p.feature->'runFitness'->>'policy'=$11
  AND p.feature->'effort'->>'schemaVersion'=$12 AND p.feature->'effort'->>'policy'=$13 AND p.exposure->>'schemaVersion'=$14
 ORDER BY m.workout_uuid,p.stack_id=$4 DESC,p.updated_at DESC,p.stack_id
 ON CONFLICT(dataset_id,workout_uuid,feature_contract) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,
 source_epoch=EXCLUDED.source_epoch,feature=EXCLUDED.feature,exposure=EXCLUDED.exposure,updated_at=clock_timestamp()
 WHERE workout_feature_cache.fact_generation<EXCLUDED.fact_generation`,
		dataset, w.from, w.through, stack, featureContract(), wf.Schema, wf.Algorithm, wf.Version, wf.StackID(),
		wf.RunFitnessSchema, wf.RunFitnessPolicy(), wf.EffortSchema, wf.EffortPolicy, wf.ExposureSchema); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// missingFeatures lists the Workouts of the window that have no cached
// feature for their current fact generation, in the day job's order and
// within its Workout limit.
func (s *Store) missingFeatures(ctx context.Context, dataset string, w featureFillWindow) ([]featureFillTarget, error) {
	rows, err := s.Pool.Query(ctx, `SELECT w.workout_uuid::text,COALESCE(d.generation,0) FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 WHERE w.dataset_id=$1 AND w.event_end>=$2 AND w.event_end<=$3 AND w.activity_type=37
 AND NOT EXISTS(SELECT 1 FROM workout_feature_cache f WHERE f.dataset_id=w.dataset_id AND f.workout_uuid=w.workout_uuid
  AND f.feature_contract=$4 AND f.fact_generation=COALESCE(d.generation,0))
 ORDER BY w.event_end,w.workout_uuid LIMIT $5`, dataset, w.from, w.through, featureContract(), vo2.MaxWorkouts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (featureFillTarget, error) {
		var t featureFillTarget
		return t, row.Scan(&t.id, &t.generation)
	})
}

// computeFeatureCache loads the targets one after another, each in its own
// read transaction, while up to stackComputeWorkers goroutines compute and
// store them. Stores are serialized so the fill holds at most two pooled
// connections (the worker pool has four).
func (s *Store) computeFeatureCache(ctx context.Context, l Lease, stack string, targets []featureFillTarget) (map[string]featureFillFailure, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu, store sync.Mutex
	failed := map[string]featureFillFailure{}
	var firstErr error
	stop := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
		cancel()
	}
	record := func(t featureFillTarget, code string) {
		mu.Lock()
		failed[t.id] = featureFillFailure{generation: t.generation, code: code}
		mu.Unlock()
	}
	loads := make(chan featureFillLoad, stackComputeWorkers())
	var wg sync.WaitGroup
	for range cap(loads) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for x := range loads {
				if ctx.Err() != nil {
					continue // drain after a stop
				}
				f, featureBytes, e, err := wf.ComputeWithExposureArtifact(ctx, *x.raw)
				if err != nil {
					if ctx.Err() == nil {
						code, _ := workoutFailure(featureFailure(err))
						record(x.featureFillTarget, code)
					}
					continue
				}
				if featureBytes == nil {
					featureBytes = featureJSON(f)
				}
				store.Lock()
				err = s.storeCachedFeature(ctx, l.DatasetID, x.id, x.generation, x.raw.WorkoutSourceEpoch, featureBytes, featureJSON(e))
				store.Unlock()
				if err != nil {
					stop(err)
				}
			}
		}()
	}
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		raw, generation, err := s.loadCachedFeatureFacts(ctx, l, stack, t.id)
		if err != nil {
			if code, isolated := workoutFailure(err); isolated {
				record(featureFillTarget{id: t.id, generation: generation}, code)
				continue
			}
			stop(err)
			break
		}
		if raw == nil {
			continue // no longer a running Workout
		}
		select {
		case loads <- featureFillLoad{featureFillTarget{t.id, generation}, raw}:
		case <-ctx.Done():
		}
	}
	close(loads)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return failed, nil
}

// loadCachedFeatureFacts reads one Workout's facts and their fact generation
// in one snapshot, as the day transaction's stackRaw reads them. A Workout
// that is gone or no longer a run returns nil.
func (s *Store) loadCachedFeatureFacts(ctx context.Context, l Lease, stack, id string) (*wf.RawWorkoutSnapshot, int64, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='5s'; SET LOCAL transaction_timeout='45s'`); err != nil {
		return nil, 0, err
	}
	var generation, revision int64
	var captured time.Time
	var running bool
	if err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT d.generation FROM dirty_scopes d WHERE d.dataset_id=ds.id
  AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||$2::text),0),ds.commit_rev,clock_timestamp(),
 EXISTS(SELECT 1 FROM workouts w WHERE w.dataset_id=ds.id AND w.workout_uuid=$2::uuid AND w.activity_type=37)
 FROM datasets ds WHERE ds.id=$1`, l.DatasetID, id).Scan(&generation, &revision, &captured, &running); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	if !running {
		return nil, generation, nil
	}
	raw, err := stackRaw(ctx, tx, l, stack, id, captured, revision)
	return raw, generation, err
}

// storeCachedFeature writes one cached feature. A row of a newer fact
// generation is never replaced; a Workout deleted meanwhile is skipped.
func (s *Store) storeCachedFeature(ctx context.Context, dataset, id string, generation int64, epoch string, feature, exposure []byte) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO workout_feature_cache(dataset_id,workout_uuid,feature_contract,fact_generation,source_epoch,feature,exposure)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(dataset_id,workout_uuid,feature_contract) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,
 source_epoch=EXCLUDED.source_epoch,feature=EXCLUDED.feature,exposure=EXCLUDED.exposure,updated_at=clock_timestamp()
 WHERE workout_feature_cache.fact_generation<=EXCLUDED.fact_generation`,
		dataset, id, featureContract(), generation, epoch, feature, exposure); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" {
			return nil
		}
		return err
	}
	return tx.Commit(ctx)
}

// cacheComputedFeatures stores, inside the day release's publication, the
// features the day transaction itself computed, copied from this stack's
// rows just written, so the next job finds them in the cache.
func cacheComputedFeatures(ctx context.Context, tx pgx.Tx, dataset, stack string, rows []workoutResultRow) error {
	ids := make([]string, 0, len(rows))
	gens := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids, gens = append(ids, r.id), append(gens, r.generation)
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO workout_feature_cache(dataset_id,workout_uuid,feature_contract,fact_generation,source_epoch,feature,exposure)
 SELECT r.dataset_id,r.workout_uuid,$3,r.fact_generation,r.source_epoch,r.feature,r.exposure
 FROM unnest($4::uuid[],$5::bigint[]) v(id,g)
 JOIN model_workout_results r ON r.dataset_id=$1 AND r.stack_id=$2 AND r.workout_uuid=v.id AND r.fact_generation=v.g
 ON CONFLICT(dataset_id,workout_uuid,feature_contract) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,
 source_epoch=EXCLUDED.source_epoch,feature=EXCLUDED.feature,exposure=EXCLUDED.exposure,updated_at=clock_timestamp()
 WHERE workout_feature_cache.fact_generation<=EXCLUDED.fact_generation`, dataset, stack, featureContract(), ids, gens)
	return err
}
