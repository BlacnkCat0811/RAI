package postgres

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/hrref"
	lt "rai/server/internal/lactatethreshold"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/modelrelease"
	rd "rai/server/internal/readiness"
	rc "rai/server/internal/recovery"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/storage/postgres/dbgen"
	"rai/server/internal/syncing"
	tl "rai/server/internal/trainingload"
	vo2 "rai/server/internal/vo2max"
	ve "rai/server/internal/vo2maxexternal"
	"rai/server/internal/workoutdetail"
	wf "rai/server/internal/workoutfeatures"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type stackInput struct {
	ID, Kind, Hash, Provenance string
	Schema                     string
	Order                      int64
	From, Known                time.Time
	Through                    *time.Time
	Supersedes, Revokes        string
	Payload                    []byte
}

type stackInputQuery struct {
	from, through time.Time
	schemas       []string
	workouts      []string
	backfillMax   bool
}

var hrInputSchemas = []string{modelinput.SchemaHRReferenceV3, modelinput.SchemaHRReference}
var workoutInputSchemas = []string{modelinput.SchemaHRReferenceV3, modelinput.SchemaHRReference,
	modelinput.SchemaWorkoutEffort, modelinput.SchemaOverlap, modelinput.SchemaSourceSelection}

// Select overlapping inputs for the consumer's effective window. Follow
// incoming supersessions and revocations even when those rows are outside the
// window: an expired replacement can still suppress an earlier input, and
// revoking that replacement can restore the earlier input.
func stackInputs(ctx context.Context, tx pgx.Tx, dataset string, captured time.Time, q stackInputQuery) ([]stackInput, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE selected(id) AS (
 (SELECT i.id FROM athlete_model_inputs i
  WHERE i.dataset_id=$1 AND i.created_at<=$2 AND i.input_schema=ANY($3::text[]) AND i.revokes_id IS NULL
    AND i.effective_from<=CASE WHEN i.kind IN ('workout_effort','workout_overlap_resolution') THEN $2 ELSE $5 END
    AND (i.kind IN ('workout_effort','workout_overlap_resolution') OR i.effective_through IS NULL OR i.effective_through>$4)
    AND (i.kind<>'workout_effort' OR $6::text[] IS NULL OR lower(i.payload->>'workoutID')=ANY($6::text[]))
    AND (i.kind<>'workout_overlap_resolution' OR $6::text[] IS NULL OR lower(i.payload->>'primaryWorkoutID')=ANY($6::text[]) OR lower(i.payload->>'duplicateWorkoutID')=ANY($6::text[]))
  UNION
  (SELECT i.id FROM athlete_model_inputs i WHERE $7 AND i.dataset_id=$1 AND i.created_at<=$2
    AND i.kind='hr_reference' AND i.input_schema=ANY($3::text[]) AND i.revokes_id IS NULL
    AND (i.input_schema='rai.hr_reference/2' OR jsonb_typeof(i.payload->'maxHR')='object')
    AND NOT EXISTS(SELECT 1 FROM athlete_model_inputs r WHERE r.dataset_id=i.dataset_id AND r.revokes_id=i.id AND r.created_at<=$2)
   ORDER BY i.effective_from,i.commit_order DESC,i.created_at DESC,i.id DESC LIMIT 1))
 UNION
 SELECT n.id FROM selected s JOIN athlete_model_inputs n ON n.dataset_id=$1 AND n.created_at<=$2
  AND (n.revokes_id=s.id OR n.supersedes_id=s.id AND n.effective_from<=CASE WHEN n.kind IN ('workout_effort','workout_overlap_resolution') THEN $2 ELSE $5 END)
 )
 SELECT i.id::text,i.kind,encode(i.content_sha256,'hex'),i.provenance,i.effective_from,i.created_at,i.effective_through,
 COALESCE(i.supersedes_id::text,''),COALESCE(i.revokes_id::text,''),i.payload,i.input_schema,i.commit_order
 FROM selected s JOIN athlete_model_inputs i ON i.dataset_id=$1 AND i.id=s.id
 ORDER BY i.created_at,i.commit_order,i.id LIMIT 1025`, dataset, captured, q.schemas, q.from, q.through, q.workouts, q.backfillMax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []stackInput{}
	for rows.Next() {
		var x stackInput
		if err := rows.Scan(&x.ID, &x.Kind, &x.Hash, &x.Provenance, &x.From, &x.Known, &x.Through, &x.Supersedes, &x.Revokes, &x.Payload, &x.Schema, &x.Order); err != nil {
			return nil, err
		}
		out = append(out, x)
		if len(out) > 1024 {
			return nil, &analysis.Failure{Code: "analysis_input_limit"}
		}
	}
	return out, rows.Err()
}

func inputsForWorkouts(ctx context.Context, tx pgx.Tx, dataset string, captured, from, through time.Time, workouts []stackWorkout) ([]stackInput, error) {
	ids := make([]string, 0, len(workouts))
	for _, w := range workouts {
		ids = append(ids, w.id)
		from = minTime(from, time.UnixMicro(w.start))
	}
	return stackInputs(ctx, tx, dataset, captured, stackInputQuery{
		from: from, through: through, schemas: workoutInputSchemas, workouts: ids, backfillMax: true,
	})
}

func effectiveStackInputs(inputs []stackInput, effective, known time.Time) []stackInput {
	removed := map[string]bool{}
	for i := len(inputs) - 1; i >= 0; i-- {
		x := inputs[i]
		if x.Known.After(known) || removed[x.ID] {
			continue
		}
		if x.Revokes != "" {
			removed[x.Revokes] = true
		}
		if !x.From.After(effective) && x.Supersedes != "" {
			removed[x.Supersedes] = true
		}
	}
	out := []stackInput{}
	for _, x := range inputs {
		if x.Revokes == "" && !removed[x.ID] && !x.Known.After(known) && !x.From.After(effective) && (x.Through == nil || effective.Before(*x.Through)) {
			out = append(out, x)
		}
	}
	return out
}

type stackPendingLoad struct {
	w stackWorkout
	r stackLoad
}

type stackWorkout struct {
	feature     wf.WorkoutFeatures
	exposure    wf.HRExposure
	raw         *wf.RawWorkoutSnapshot
	known       time.Time
	id          string
	dataset     string
	factHash    string
	sourceEpoch string
	start       int64
	end         int64
	// failure is set when this Workout's own facts could not be evaluated. The
	// Workout stays in the day as an unknown load; it never fails the release.
	failure string
	// factGeneration is the generation of the Workout's fact dirty scope; it
	// keys the per-Workout cache. cached marks feature/exposure read from it.
	factGeneration int64
	cached         bool
	// pointsOmitted marks a cached feature read without its effort points;
	// loadEffortPoints restores them for the few Workouts that need them.
	pointsOmitted bool
	// Cached per-Workout calculations and the input key each was made for.
	vo2Key, effectKey string
	vo2Cached         []byte
	effectCached      []byte
	// featureJSON is json.Marshal(feature) as produced when the features were
	// computed (nil for cached features); the cache fill stores it as is.
	featureJSON []byte
	// ownRow marks that this stack's model_workout_results row holds the
	// cached feature of the current fact generation. Otherwise the day
	// release copies the cached feature into this stack before writing loads
	// and caches.
	ownRow bool
	// cacheStack is the other model stack whose row supplied the VO2 and
	// effect caches when this stack has no current row; the copy takes them.
	cacheStack string
}

// workoutFailure reports whether err is confined to one Workout's input. Storage,
// cancellation and other technical errors still fail the whole day.
func workoutFailure(err error) (string, bool) {
	var f *analysis.Failure
	if errors.As(err, &f) && (f.Code == "analysis_invalid_input" || f.Code == "analysis_input_limit") {
		return f.Code, true
	}
	return "", false
}

// stackRawRetention: only Workouts that can still feed VO2 evidence keep their
// raw snapshot after features are computed; older ones release it at once, so
// memory and the point budget track the VO2 window instead of 186 days.
const stackRawRetentionDays = 76

// stackWorkouts reads the Workouts of a window with their cached features.
// filled carries the Workouts whose own facts failed in this job's feature
// fill; they are recorded as failed again instead of being loaded (nil when
// there was no fill).
func stackWorkouts(ctx context.Context, tx pgx.Tx, l Lease, stack string, start, at, captured time.Time, revision int64, filled map[string]featureFillFailure) ([]stackWorkout, error) {
	retainAfter := at.AddDate(0, 0, -stackRawRetentionDays).UnixMicro()
	// The per-Workout features and HR exposure depend only on the Workout's
	// facts and the feature contract, not on the model stack: they are read
	// from workout_feature_cache, which the day job fills before this
	// transaction (fillStackFeatures). This stack's row counts only when it
	// holds that same feature (same input hash, which identifies one
	// computation); the VO2 and effect caches, keyed by their exact inputs,
	// come from it or else from the newest row of another stack holding it.
	rows, err := tx.Query(ctx, `SELECT w.workout_uuid::text,w.first_received_at,w.event_start,w.event_end,encode(w.content_sha256,'hex'),
 COALESCE(d.generation,0),f.fact_generation,COALESCE(f.source_epoch,''),f.feature #- '{effort,points}',f.exposure,
 COALESCE(c.vo2_key,o.vo2_key,''),COALESCE(c.vo2_evidence,o.vo2_evidence),COALESCE(c.effect_key,o.effect_key,''),COALESCE(c.effect,o.effect),
 c.workout_uuid IS NOT NULL,COALESCE(o.stack_id,'')
 FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 LEFT JOIN workout_feature_cache f ON f.dataset_id=w.dataset_id AND f.workout_uuid=w.workout_uuid AND f.feature_contract=$6 AND f.fact_generation=COALESCE(d.generation,0)
 LEFT JOIN model_workout_results c ON c.dataset_id=w.dataset_id AND c.stack_id=$5 AND c.workout_uuid=w.workout_uuid AND c.fact_generation=COALESCE(d.generation,0)
  AND c.exposure->>'inputHash'=f.exposure->>'inputHash'
 LEFT JOIN LATERAL (SELECT p.stack_id,p.vo2_key,p.vo2_evidence,p.effect_key,p.effect
  FROM model_workout_results p WHERE c.workout_uuid IS NULL AND f.workout_uuid IS NOT NULL AND p.dataset_id=w.dataset_id AND p.workout_uuid=w.workout_uuid AND p.stack_id<>$5
  AND p.fact_generation=COALESCE(d.generation,0) AND (p.vo2_key IS NOT NULL OR p.effect_key IS NOT NULL)
  AND p.exposure->>'inputHash'=f.exposure->>'inputHash' ORDER BY p.updated_at DESC,p.stack_id LIMIT 1) o ON true
 WHERE w.dataset_id=$1 AND w.event_end>=$2 AND w.event_end<=$3 AND w.activity_type=37
 ORDER BY w.event_end,w.workout_uuid LIMIT $4`, l.DatasetID, start, at, vo2.MaxWorkouts+1, stack, featureContract())
	if err != nil {
		return nil, err
	}
	type candidate struct {
		w                 stackWorkout
		cachedGen         *int64
		feature, exposure []byte
	}
	ids, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var x candidate
		var from, through time.Time
		err := row.Scan(&x.w.id, &x.w.known, &from, &through, &x.w.factHash, &x.w.factGeneration, &x.cachedGen, &x.w.sourceEpoch, &x.feature, &x.exposure,
			&x.w.vo2Key, &x.w.vo2Cached, &x.w.effectKey, &x.w.effectCached, &x.w.ownRow, &x.w.cacheStack)
		x.w.dataset = l.DatasetID
		x.w.start, x.w.end = from.UnixMicro(), through.UnixMicro()
		return x, err
	})
	if err != nil {
		return nil, err
	}
	if len(ids) > vo2.MaxWorkouts {
		return nil, &analysis.Failure{Code: "analysis_input_limit"}
	}
	out := make([]stackWorkout, len(ids))
	// Cache misses are loaded one after another on the transaction (pgx runs
	// one query at a time) while a few workers compute features from the
	// snapshots already loaded, so computation overlaps the next loads. The
	// results are then applied in Workout order, exactly as the former serial
	// loop did: the first technical error, cancellation or point-budget
	// overflow in that order decides the outcome.
	results := make([]stackComputed, len(ids))
	jobs := make(chan int, stackComputeWorkers())
	var retainedPoints atomic.Int64
	var wg sync.WaitGroup
	for range cap(jobs) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i].compute(ctx, &out[i], retainAfter, &retainedPoints)
			}
		}()
	}
	loaded := len(ids)
	var loadErr error
	for i, c := range ids {
		w := c.w
		// Cache hit: same fact generation and the current feature contract.
		if c.cachedGen != nil && *c.cachedGen == w.factGeneration {
			var f wf.WorkoutFeatures
			var e wf.HRExposure
			if json.Unmarshal(c.feature, &f) == nil && json.Unmarshal(c.exposure, &e) == nil && cachedFeatureValid(f, e, w.id) {
				w.feature, w.exposure, w.cached, w.pointsOmitted = f, e, true, true
				out[i] = w
				continue
			}
		}
		w.sourceEpoch, w.vo2Key, w.effectKey, w.vo2Cached, w.effectCached, w.cacheStack = "", "", "", nil, nil, ""
		// The fill already found this fact generation unreadable.
		if x, ok := filled[w.id]; ok && x.generation == w.factGeneration {
			w.failure = x.code
			out[i] = w
			continue
		}
		// Retained snapshots already over budget: the ordered pass below
		// fails the release, so nothing more needs loading.
		if retainedPoints.Load() > stackRawPointBudget {
			loaded = i
			break
		}
		n, err := stackRaw(ctx, tx, l, stack, w.id, captured, revision)
		if err != nil {
			code, isolated := workoutFailure(err)
			if !isolated {
				loaded, loadErr = i, err
				break
			}
			w.failure = code
			out[i] = w
			continue
		}
		w.sourceEpoch = n.WorkoutSourceEpoch
		out[i] = w
		results[i].raw = n
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	points := 0
	for i := range loaded {
		r := &results[i]
		if r.raw == nil && !r.done {
			continue // cache hit or a Workout whose own facts failed to load
		}
		if r.err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			out[i].failure, _ = workoutFailure(featureFailure(r.err))
			continue
		}
		if r.retained != nil {
			if points += r.points; points > stackRawPointBudget {
				return nil, &analysis.Failure{Code: "analysis_input_limit"}
			}
			out[i].raw = r.retained
		}
	}
	if loadErr != nil {
		return nil, loadErr
	}
	if loaded < len(ids) {
		// Stopped early on the point budget; the ordered pass must have failed.
		return nil, &analysis.Failure{Code: "analysis_input_limit"}
	}
	return out, nil
}

// stackRawPointBudget bounds the raw points kept for VO2 evidence.
const stackRawPointBudget = 2_000_000

// stackComputeWorkers is the number of concurrent feature computations of a
// day job: enough to keep up with loading, bounded so a job cannot occupy
// every core or hold many snapshots in memory at once.
func stackComputeWorkers() int { return min(4, max(1, runtime.GOMAXPROCS(0)/2)) }

// stackComputed is one Workout's feature computation in stackWorkouts.
type stackComputed struct {
	raw      *wf.RawWorkoutSnapshot // loaded snapshot, released after computing
	done     bool
	err      error
	retained *wf.RawWorkoutSnapshot // kept for VO2 evidence
	points   int
}

// compute fills w's features and exposure from its loaded snapshot. Only
// the snapshots that can still feed VO2 evidence are retained; whether the
// release stays within the point budget is decided in Workout order.
func (r *stackComputed) compute(ctx context.Context, w *stackWorkout, retainAfter int64, retainedPoints *atomic.Int64) {
	n := r.raw
	r.raw, r.done = nil, true
	f, artifact, e, err := wf.ComputeWithExposureArtifact(ctx, *n)
	if err != nil {
		r.err = err
		return
	}
	w.feature, w.featureJSON, w.exposure = f, artifact, e
	if w.end > retainAfter && stackVO2RawNeeded(f) {
		r.retained, r.points = n, rawPoints(n)
		retainedPoints.Add(int64(r.points))
	}
}

// stackRaw loads one Workout's facts as the v2 stack reads them.
func stackRaw(ctx context.Context, tx pgx.Tx, l Lease, stack, id string, captured time.Time, revision int64) (*wf.RawWorkoutSnapshot, error) {
	in := analysis.Snapshot{Generation: l.TargetGeneration, Revision: revision}
	featureLease := l
	featureLease.ScopeKey = "model/" + stack + "/workout/" + id
	if err := loadWorkoutFeatureFacts(ctx, tx, featureLease, &in, captured, id, false); err != nil {
		return nil, err
	}
	return in.FeatureInput, nil
}

func rawPoints(n *wf.RawWorkoutSnapshot) int {
	total := len(n.Quantities)
	for _, x := range n.Series {
		total += len(x.Points)
	}
	for _, x := range n.Routes {
		total += len(x.Points)
	}
	return total
}

func workoutReference(w stackWorkout, inputs []stackInput, captured time.Time, daily []hrref.DailyRHR) (hrref.Snapshot, error) {
	start := time.UnixMicro(w.start)
	var refs []hrref.Reference
	for _, row := range effectiveStackInputs(inputs, start, captured) {
		if row.Kind != "hr_reference" || row.Schema == hrref.InputSchemaV3 {
			continue
		}
		var x struct {
			Max    float64   `json:"maxHR"`
			Rest   float64   `json:"restingHR"`
			MaxAt  time.Time `json:"measuredAt"`
			RestAt time.Time `json:"restingMeasuredAt"`
			Method string    `json:"method"`
			Unit   string    `json:"unit"`
		}
		if json.Unmarshal(row.Payload, &x) != nil || x.MaxAt.IsZero() {
			continue // pre-registry inputs without measurements cannot establish a reference
		}
		epoch := w.sourceEpoch
		if epoch == "" {
			continue
		}
		r := hrref.Reference{Schema: hrref.Schema, ID: row.ID, DatasetID: w.dataset, SubjectKey: "athlete", EffectiveFrom: row.From.UnixMicro(),
			KnownAt: row.Known.UnixMicro(), SourceEpoch: epoch, Provenance: row.Provenance, ContentHash: row.Hash,
			HRMax: &hrref.Measurement{Value: x.Max, MeasuredAt: x.MaxAt.UnixMicro(), RecordedAt: row.Known.UnixMicro(), Method: x.Method, Unit: x.Unit}}
		if x.Rest > 0 && !x.RestAt.IsZero() {
			r.RestingHR = &hrref.Measurement{Value: x.Rest, MeasuredAt: x.RestAt.UnixMicro(), RecordedAt: row.Known.UnixMicro(), Method: x.Method, Unit: x.Unit}
		}
		refs = append(refs, r)
	}
	return hrref.Resolve(hrref.Input{AsOf: captured.UnixMicro(), WorkoutStart: w.start, SourceEpoch: w.sourceEpoch, References: refs, DailyRHR: daily})
}

// stackRestingHRFacts loads the daily resting-HR facts behind every Workout's
// 28-day resting baseline. Even the recovery input's 180-day fallback horizon
// is not enough: a Workout up to 186 days back needs the 28 days before
// it, otherwise every Workout older than about two weeks has no baseline and
// no load. Manual entries are excluded, as in the recovery model.
func stackRestingHRFacts(ctx context.Context, tx pgx.Tx, dataset string, from, at, captured time.Time) (*rc.Input, error) {
	rows, err := dbgen.New(tx).RecoveryDailyFacts(ctx, dbgen.RecoveryDailyFactsParams{DatasetID: dataset, Column2: []string{rc.RHR},
		EventEnd: pgtype.Timestamptz{Time: from, Valid: true}, EventEnd_2: pgtype.Timestamptz{Time: at.Add(time.Microsecond), Valid: true}})
	if err != nil {
		return nil, err
	}
	if len(rows) > 8192 {
		return nil, &analysis.Failure{Code: "analysis_input_limit"}
	}
	out := &rc.Input{}
	for _, row := range rows {
		if !row.ValueNumeric.Valid || row.Unit != "count/min" || row.FirstReceivedAt.Time.After(captured) {
			continue
		}
		var meta map[string]json.RawMessage
		if json.Unmarshal(row.Metadata, &meta) != nil {
			return nil, analysis.Invalid()
		}
		var source syncing.HealthKitSource
		if err := json.Unmarshal(meta["RAI:dailySource"], &source); err != nil {
			source.BundleID = row.SourceBundleID
		}
		if source.BundleID == "" || source.BundleID != row.SourceBundleID || source.Classification(nil) == "user_entered" {
			continue
		}
		var manual bool
		if raw, ok := meta["HKWasUserEntered"]; ok && (json.Unmarshal(raw, &manual) != nil || manual) {
			continue
		}
		v := row.ValueNumeric.Float64
		if !(v >= hrref.MinBPM && v < hrref.MaxBPM) {
			continue
		}
		out.Facts = append(out.Facts, rc.Fact{Type: rc.RHR, ID: row.SampleUuid, Hash: row.Hash, Start: row.EventStart.Time.UnixMicro(),
			End: row.EventEnd.Time.UnixMicro(), KnownAt: row.FirstReceivedAt.Time.UnixMicro(), Revision: row.EntityRevision, Value: &v,
			Epoch: restingSourceEpoch(source, meta["HKAlgorithmVersion"])})
	}
	return out, nil
}

func dailyRHRFacts(in *rc.Input, workoutStart int64, loc *time.Location) []hrref.DailyRHR {
	if in == nil {
		return nil
	}
	start := time.UnixMicro(workoutStart).In(loc)
	from := start.AddDate(0, 0, -29)
	byDate := map[string]hrref.DailyRHR{}
	selected := map[string]rc.Fact{}
	// Every reading whose whole interval ends before the run is a pre-workout
	// observation, including the run day's own morning reading. HealthKit's
	// daily resting HR sample starts at midnight but ends when it was
	// computed, so a sample still open at the start may already contain
	// post-run heart rate and is excluded, as is any later version of the day.
	// hrref applies the 28-day and recent-7-day rules.
	for _, f := range in.Facts {
		end := max(f.End, f.Start)
		if f.Type != rc.RHR || f.Value == nil || f.Start < from.UnixMicro() || f.Start >= start.UnixMicro() || end > start.UnixMicro() {
			continue
		}
		key := time.UnixMicro(f.Start).In(loc).Format(time.DateOnly)
		// Prefer the last completed observation, then its immutable UUID.
		// Sync order only controls visibility to the computation snapshot.
		if old, ok := selected[key]; ok && (old.End > end || old.End == end && old.ID >= f.ID) {
			continue
		}
		f.End = end
		selected[key] = f
		byDate[key] = hrref.DailyRHR{Date: key, Start: f.Start, Value: f.Value, SourceEpoch: f.Epoch, RunID: f.ID, Hash: f.Hash, Live: true}
	}
	out := make([]hrref.DailyRHR, 0, len(byDate))
	for _, v := range byDate {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b hrref.DailyRHR) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

func effectiveOverlapResolutions(inputs []stackInput, at, captured time.Time) []stackInput {
	removed := map[string]bool{}
	for i := len(inputs) - 1; i >= 0; i-- {
		x := inputs[i]
		if x.Known.After(captured) || removed[x.ID] {
			continue
		}
		if x.Revokes != "" {
			removed[x.Revokes] = true
		}
		if x.Kind == "workout_overlap_resolution" && !x.From.After(captured) && x.Supersedes != "" {
			removed[x.Supersedes] = true
		}
	}
	out := []stackInput{}
	for _, x := range inputs {
		if x.Kind == "workout_overlap_resolution" && x.Revokes == "" && !removed[x.ID] &&
			!x.Known.After(captured) && !x.From.After(captured) &&
			(x.Through == nil || at.Before(*x.Through)) {
			out = append(out, x)
		}
	}
	return out
}

func stackAnnotations(inputs []stackInput, at, captured time.Time) ([]rc.SleepTarget, []hrref.Resolution, string) {
	var targets []rc.SleepTarget
	var resolutions []hrref.Resolution
	epochs := map[string]bool{}
	for _, row := range effectiveStackInputs(inputs, at, captured) {
		switch row.Kind {
		case "sleep_target":
			var x rc.SleepTarget
			if json.Unmarshal(row.Payload, &x) == nil {
				x.ID, x.EffectiveFrom, x.KnownAt, x.Source = row.ID, row.From.UnixMicro(), row.Known.UnixMicro(), "user_entered"
				targets = append(targets, x)
			}
		case "source_context_selection":
			var x struct {
				SourceEpoch string `json:"sourceEpoch"`
			}
			if json.Unmarshal(row.Payload, &x) == nil && x.SourceEpoch != "" {
				epochs[x.SourceEpoch] = true
			}
		}
	}
	for _, row := range effectiveOverlapResolutions(inputs, at, captured) {
		var x hrref.Resolution
		if json.Unmarshal(row.Payload, &x) == nil {
			x.ID, x.KnownAt = row.ID, row.Known.UnixMicro()
			resolutions = append(resolutions, x)
		}
	}
	epoch := ""
	if len(epochs) > 1 {
		epoch = "conflict"
	}
	if len(epochs) == 1 {
		for key := range epochs {
			epoch = key
		}
	}
	return targets, resolutions, epoch
}

func computeModelStackDay(ctx context.Context, tx pgx.Tx, l Lease, stack string, date, at, captured time.Time, revision int64, epoch, collector string, filled map[string]featureFillFailure) ([]stackArtifact, error) {
	from := date.AddDate(0, 0, -workoutLoadJobDays)
	analysis.Mark(ctx, "inputs")
	workouts, err := stackWorkouts(ctx, tx, l, stack, from, at, captured, revision, filled)
	if err != nil {
		return nil, err
	}
	analysis.Mark(ctx, "workouts")
	inputs, err := inputsForWorkouts(ctx, tx, l.DatasetID, captured, from, at, workouts)
	if err != nil {
		return nil, err
	}

	sleepInputs, err := stackInputs(ctx, tx, l.DatasetID, minTime(at, captured), stackInputQuery{
		from: at, through: at, schemas: []string{modelinput.SchemaSleepTarget},
	})
	if err != nil {
		return nil, err
	}
	targets, _, _ := stackAnnotations(sleepInputs, at, minTime(at, captured))
	_, resolutions, source := stackAnnotations(inputs, at, captured)
	efforts := stackEfforts(inputs, captured)
	suppressed, ambiguous := stackOverlap(workouts, resolutions, captured)
	generation := l.TargetGeneration
	in := analysis.Snapshot{Generation: generation, Revision: revision}
	if err := loadRecoveryFactsForConfig(ctx, tx, l, &in, at, captured, date, epoch, collector, l.ID, rc.DefaultV4Config(date.Location().String())); err != nil {
		return nil, err
	}
	// The v2 stack groups daily health facts by the software-version-free
	// source identity, so a watchOS update neither restarts the 28-day
	// baselines nor splits one night into conflicting sources.
	for i := range in.RecoveryInput.Facts {
		in.RecoveryInput.Facts[i].Epoch = in.RecoveryInput.Facts[i].StableEpoch
	}
	restingHR, err := stackRestingHRFacts(ctx, tx, l.DatasetID, from.AddDate(0, 0, -30), at, captured)
	if err != nil {
		return nil, err
	}
	analysis.Mark(ctx, "daily_facts")
	var ledger []tl.LedgerLoad
	var loads []rd.WorkoutLoad
	var evidence []vo2.Evidence
	loc := date.Location()
	fromDay := from.Format(time.DateOnly)
	var pending []stackPendingLoad
	var vo2Rows []workoutCacheRow
	vo2Points := 0
	for _, workout := range workouts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, end := workout.id, time.UnixMicro(workout.end)
		if suppressed[id] {
			continue
		}
		r := stackWorkoutLoad(workout, inputs, captured, restingHR, loc, stack, generation, ambiguous[id])
		pending = append(pending, stackPendingLoad{workout, r})
		if r.failure != "" || ambiguous[id] {
			continue
		}
		if r.doseRef != nil && stackVO2RawNeeded(workout.feature) && end.After(at.AddDate(0, 0, -76)) && (source == "" || r.doseRef.SourceEpoch == source) &&
			workout.feature.Environment.Indoor != nil && !*workout.feature.Environment.Indoor {
			// The VO2 evaluation of a Workout depends only on its facts and HR
			// reference: an earlier evaluation with the same inputs is reused
			// without reloading the raw samples.
			key := stackVO2Key(workout, *r.doseRef, r.ref, loc)
			if workout.vo2Key == key {
				if v, ok := cachedVO2Evidence(workout.vo2Cached); ok {
					if v != nil {
						evidence = append(evidence, *v)
					}
					continue
				}
			}
			// Cached Workouts load their raw facts only when VO2 needs them.
			if workout.raw == nil {
				n, err := stackRaw(ctx, tx, l, stack, workout.id, captured, revision)
				if err != nil {
					if _, isolated := workoutFailure(err); !isolated {
						return nil, err
					}
				} else if vo2Points += rawPoints(n); vo2Points > 2_000_000 {
					return nil, &analysis.Failure{Code: "analysis_input_limit"}
				} else {
					workout.raw = n
				}
			}
			// A Workout VO2 evaluation error stays with that Workout: no evidence.
			if workout.raw != nil {
				v, err := stackVO2Evidence(workout, *r.doseRef, r.ref, loc)
				if err == nil && v != nil {
					evidence = append(evidence, *v)
				}
				if err == nil || errors.As(err, new(*analysis.Failure)) {
					// An evaluation error is as deterministic as a result.
					if err != nil {
						v = nil
					}
					vo2Rows = append(vo2Rows, workoutCacheRow{id: workout.id, key: key, value: featureJSON(v)})
				}
				workout.raw = nil
			}
		}
	}
	// Running fitness v1: single results and the day state. HR-less runs keep
	// an unknown load; no ability estimate is fed back into load.
	analysis.Mark(ctx, "load_vo2")
	fitness, fitnessInputs := stackRunFitnessDetail(l.DatasetID, generation, date, at, pending, efforts, source, ambiguous)
	// Lactate threshold v1: the running-fitness vT is its pace anchor, the
	// same Workouts and source feed its heart-rate estimate.
	threshold := stackLactateThreshold(l.DatasetID, generation, date, at, pending, ambiguous, fitness, fitnessInputs)
	analysis.Mark(ctx, "fitness_threshold")
	// Per-Workout results: newly computed features/exposures fill the cache,
	// and each Workout's v2 load is recorded for product readers by exactly
	// one release (see ownsWorkoutLoad).
	var results []stackArtifact
	for _, p := range pending {
		writeLoad := ownsWorkoutLoad(date, captured, p.w.end)
		if p.r.failure != "" {
			if writeLoad {
				results = append(results, stackArtifact{key: workoutResultKey, value: workoutResultRow{
					id: p.w.id, generation: p.w.factGeneration, failure: p.r.failure,
				}})
			}
			continue
		}
		row := workoutResultRow{id: p.w.id, generation: p.w.factGeneration, epoch: p.w.sourceEpoch}
		if !p.w.cached {
			f, e := p.w.feature, p.w.exposure
			row.feature, row.featureJSON, row.exposure = &f, p.w.featureJSON, &e
		}
		if writeLoad {
			load := p.r.load
			row.load = &load
		}
		if row.feature != nil || row.load != nil {
			results = append(results, stackArtifact{key: workoutResultKey, value: row})
		}
	}
	for _, p := range pending {
		id, r := p.w.id, p.r
		row := rd.WorkoutLoad{ID: id, End: p.w.end, FactHash: p.w.factHash, Hash: tl.Hash(r.load), Model: rd.LoadModelV2,
			ConfigHash: r.load.ConfigHash, AU: r.load.Load, Quality: r.load.Quality, Compatible: !ambiguous[id], Conflict: ambiguous[id]}
		for _, d := range r.load.Days {
			v := d.Load
			if ambiguous[id] {
				v = nil
			}
			row.Days = append(row.Days, rd.DailyLoad{Day: d.Day, AU: v, Quality: d.Quality})
		}
		if r.doseRef != nil {
			row.ParameterID = r.doseRef.ID
		}
		loads = append(loads, row)
	}
	// Runs without a measured load get an accumulation-only imputed load: it
	// enters the load state and session fatigue, never rd.WorkoutLoad.AU and
	// so never a baseline, training level or the run's own result.
	imputed := stackImputedLoads(pending, loads, ambiguous, from, loc)
	for _, p := range pending {
		id := p.w.id
		for _, d := range p.r.load.Days {
			if d.Day < fromDay {
				continue
			}
			x := tl.LedgerLoad{WorkoutID: id, Day: d.Day, Load: d.Load, Quality: d.Quality}
			if ambiguous[id] {
				x.Load = nil
			}
			if m, ok := imputed[id]; ok && x.Load == nil {
				if v, ok := m.Days[d.Day]; ok {
					x.Imputed, x.Quality = &v, "approximate"
				}
			}
			ledger = append(ledger, x)
		}
	}
	day := date.Format(time.DateOnly)
	stateInput := tl.StateInput{Calendar: date.Location(), Timezone: date.Location().String(), DatasetID: l.DatasetID,
		Generation: generation, From: day, Through: day, HistoryFrom: from.Format(time.DateOnly), Loads: ledger}
	previous, err := previousLoadCheckpoint(ctx, tx, l.DatasetID, stack, date.AddDate(0, 0, -1).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	analysis.Mark(ctx, "load_state_prepare")
	state, checkpoint, incremental, err := tl.CalculateLoadStateV2Incremental(stateInput, previous)
	if err != nil {
		return nil, analysis.Invalid()
	}
	if incremental {
		analysis.Mark(ctx, "load_state_incremental")
	} else {
		analysis.Mark(ctx, "load_state_rebuild")
	}
	state.Checkpoint = &checkpoint
	state.Scope = tl.ScopeStateV2For(stack)
	var referenceHash, sourceEpoch string
	if len(evidence) > 0 {
		last := evidence[len(evidence)-1]
		referenceHash, sourceEpoch = last.ReferenceHash, last.SourceEpoch
	}
	ownedInput := vo2.AggregateInput{DatasetID: l.DatasetID, Generation: generation, AsOf: at.UnixMicro(), ComputedAt: captured.UnixMicro(),
		Timezone: date.Location().String(), ReferenceHash: referenceHash, SourceEpoch: sourceEpoch, Evidence: evidence, View: "revised"}
	owned, err := vo2.Aggregate(ownedInput)
	if err != nil {
		return nil, analysis.Invalid()
	}

	typedRHR, referenceConflict := recoveryRestingHR(inputs, at, captured)
	recoveryInput := rc.V4Input{V2Input: rc.V2Input{Input: *in.RecoveryInput, SleepTargets: targets}, RestingHR: typedRHR, ReferenceConflict: referenceConflict}
	recovery, err := rc.CalculateV4(recoveryInput)
	if err != nil {
		return nil, analysis.Invalid()
	}
	if err := loadExternalFacts(ctx, tx, l, &in, at, captured, epoch, collector, l.ID); err != nil {
		return nil, err
	}
	stableExternalInput(in.ExternalInput)
	external, err := ve.Calculate(*in.ExternalInput)
	if err != nil {
		return nil, analysis.Invalid()
	}
	analysis.Mark(ctx, "state_recovery_external")
	recoveryID := syncing.NewID()
	// The same day release computes structure -> fatigue -> readiness in that
	// order. Running fitness consumes only neutral Workout features.
	prior, err := newPreRunReferences(ctx, tx, l.DatasetID, stack, date, pending, efforts, source, ambiguous)
	if err != nil {
		return nil, err
	}
	optimized, effects, effectRows, ready, err := optimizedStackOutputs(ctx, tx, l, stack, date, at, captured, workouts, pending, prior, loads, imputed, state, recovery, func(w stackWorkout) bool {
		return ownsWorkoutLoad(date, captured, w.end)
	})
	if err != nil {
		return nil, err
	}
	analysis.Mark(ctx, "effect_session_readiness")
	artifacts := []stackArtifact{
		{key: "load_state", schema: tl.StateSchemaV2, algorithm: tl.StateAlgorithmV2, version: tl.VersionV2, value: state,
			inputHash: featureHash(stateInput)},
		{key: rf.ArtifactKey, schema: rf.Schema, algorithm: rf.Algorithm, version: rf.Version, value: fitness, inputHash: fitness.InputHash},
		{key: lt.ArtifactKey, family: lt.Family, schema: lt.Schema, algorithm: lt.Algorithm, version: lt.Version, value: threshold, inputHash: threshold.InputHash},
		{key: ve.ArtifactKey, schema: ve.Schema, algorithm: ve.Algorithm, version: "v1", value: external, inputHash: featureHash(in.ExternalInput)},
		{key: vo2.ArtifactKey, schema: vo2.Schema, algorithm: vo2.Algorithm, version: vo2.Version, value: owned, inputHash: featureHash(ownedInput)},
		{key: "physiological_recovery", schema: rc.SchemaV4, algorithm: rc.Algorithm, version: "v4", value: recovery, runID: recoveryID, inputHash: featureHash(recoveryInput)},
		{key: "training_readiness", schema: rd.SchemaV4, algorithm: rd.Algorithm, version: "v4", value: ready, inputHash: ready.InputHash},
	}
	artifacts = append(artifacts, optimized...)
	artifacts = append(artifacts, modelResearchArtifacts(workouts, state, ready.Result, l.DatasetID, generation, stack, at.UnixMicro())...)
	for i := range results {
		if row, ok := results[i].value.(workoutResultRow); ok && row.load != nil {
			for _, a := range optimized {
				if focus, ok := a.value.(tl.FocusResult); ok {
					for _, f := range focus.Workouts {
						if f.WorkoutID == row.id {
							v := f
							row.load.Focus = &v
						}
					}
				}
			}
			if effect, ok := effects[row.id]; ok {
				row.load.Effect = &effect
			}
			results[i].value = row
		}
	}
	artifacts = append(artifacts, results...)
	var copies []workoutCacheCopy
	for _, w := range workouts {
		if w.cached && !w.ownRow && w.failure == "" {
			copies = append(copies, workoutCacheCopy{id: w.id, from: w.cacheStack, generation: w.factGeneration})
		}
	}
	artifacts = append(artifacts, stackArtifact{key: workoutCacheKey, value: workoutCaches{vo2: vo2Rows, effect: effectRows, copies: copies}})
	reviews, err := stackPaceReviews(ctx, tx, l.DatasetID, stack, date, at, generation, captured, inputs, workouts, restingHR)
	if err != nil {
		return nil, err
	}
	analysis.Mark(ctx, "pace_reviews")
	paceComp := modelmanifest.Current().PaceReview
	artifacts = append(artifacts, stackArtifact{
		key: paceComp.ArtifactKey, family: workoutdetail.PaceReviewsFamilyV2, schema: paceComp.Schema,
		algorithm: paceComp.ModelID, version: paceComp.Version, value: reviews, inputHash: featureHash(reviews),
	})
	if date.Format(time.DateOnly) == captured.In(date.Location()).Format(time.DateOnly) {
		for _, w := range workouts {
			if w.failure != "" {
				continue
			}
			artifacts = append(artifacts, stackArtifact{key: wf.ArtifactKey, schema: wf.Schema, algorithm: wf.Algorithm, version: wf.Version, value: w.feature, inputHash: w.feature.Evidence.InputHash})
		}
	}
	return artifacts, nil
}

// workoutLoadJobDays is how far back a day release reads Workouts.
const workoutLoadJobDays = 186

// stackImputedLoads imputes a load for each evaluated, non-ambiguous run
// without a measured one, from its own HR or from measured runs of the same
// source (rd.WorkoutLoad.AU, never another imputed load). Only runs whose
// whole lookback lies inside the loaded window qualify, so a run's imputed
// value does not change as the window slides; older ones stay skipped, where
// their weight in the chronic load is below about a tenth.
func stackImputedLoads(pending []stackPendingLoad, loads []rd.WorkoutLoad, ambiguous map[string]bool, from time.Time, loc *time.Location) map[string]tl.Imputation {
	byID := make(map[string]stackWorkout, len(pending))
	for _, p := range pending {
		byID[p.w.id] = p.w
	}
	history := map[string][]tl.ImputeHistory{}
	for _, x := range loads {
		w, ok := byID[x.ID]
		if !ok || x.AU == nil || !x.Compatible || x.Conflict || w.feature.Timing.Active == nil {
			continue
		}
		history[w.sourceEpoch] = append(history[w.sourceEpoch], tl.ImputeHistory{End: x.End, AU: *x.AU, ActiveSeconds: *w.feature.Timing.Active})
	}
	earliest := from.AddDate(0, 0, tl.ImputeHistoryDays).UnixMicro()
	out := map[string]tl.Imputation{}
	for _, p := range pending {
		if p.r.failure != "" || ambiguous[p.w.id] || p.r.load.Load != nil || p.w.start < earliest {
			continue
		}
		if m, ok := tl.ImputeLoad(p.r.load, p.w.start, history[p.w.sourceEpoch], loc); ok {
			out[p.w.id] = m
		}
	}
	return out
}

// ownsWorkoutLoad decides which release records a Workout's own v2 load.
// Day jobs select Workouts by end time, so ownership uses the end too. Today's
// release records every Workout of its window. A Workout that ended before
// that window is recorded by the release of the local day it ended on (a run
// across midnight belongs to the day that sees it), so history within the
// backfill gets a per-Workout load and no Workout is written by two releases.
// A Workout's load depends only on its facts and the revised HR reference,
// not on the release that computes it.
func ownsWorkoutLoad(date, captured time.Time, workoutEnd int64) bool {
	loc := date.Location()
	day := date.Format(time.DateOnly)
	now := captured.In(loc)
	todayFrom := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -workoutLoadJobDays)
	end := time.UnixMicro(workoutEnd).In(loc)
	if !end.Before(todayFrom) {
		return day == now.Format(time.DateOnly)
	}
	return end.Format(time.DateOnly) == day
}

type stackLoad struct {
	load        tl.Result
	ref         hrref.Snapshot
	doseRef     *tl.Reference
	refConflict bool
	failure     string
}

// stackWorkoutLoad resolves one Workout's HR reference and v2 load. Every error
// that belongs to this Workout's own facts or reference becomes an explicit
// unknown load on that Workout; none of them fails the day release.
func stackWorkoutLoad(w stackWorkout, inputs []stackInput, captured time.Time, restingHR *rc.Input, loc *time.Location, stack string, generation int64, ambiguous bool) stackLoad {
	if w.failure != "" {
		return stackLoad{load: failedStackLoad(w, loc, stack, generation, w.failure), failure: w.failure}
	}
	start, end := time.UnixMicro(w.start), time.UnixMicro(w.end)
	var ref hrref.Snapshot
	var err error
	daily := dailyRHRFacts(restingHR, w.start, loc)
	if modelrelease.UsesHRSettings(stack) {
		ref, _, err = hrref.ResolveSettings(workoutReferenceEvents(inputs, time.UnixMicro(w.start), captured), hrref.Input{AsOf: captured.UnixMicro(), WorkoutStart: w.start, SourceEpoch: w.sourceEpoch, DailyRHR: daily}, stack)
	} else {
		ref, err = workoutReference(w, inputs, captured, daily)
	}
	conflict := errors.Is(err, hrref.ErrConflict)
	invalidRef := err != nil && !conflict && !errors.Is(err, hrref.ErrNotEffective)
	var doseRef *tl.Reference
	if !invalidRef {
		doseRef = doseReference(ref)
	}
	load, err := tl.CalculateTrainingLoadV2(tl.V2Input{WorkoutInput: tl.WorkoutInput{
		Calendar: loc, Timezone: loc.String(), CalendarIdentity: tl.CalendarIdentity(loc, start, end),
		Feature: w.feature, Exposure: w.exposure, FeatureRunID: w.feature.Evidence.InputHash,
	}, Reference: doseRef, ReferenceConflict: conflict, ReferenceInvalid: invalidRef, OverlapUnknown: ambiguous}, generation)
	if err != nil {
		return stackLoad{load: failedStackLoad(w, loc, stack, generation, "analysis_invalid_input"), failure: "analysis_invalid_input"}
	}
	load.ReferenceEvidence = ref.Evidence
	if ref.Evidence != nil {
		if load.Evidence == nil {
			load.Evidence = map[string]string{}
		}
		load.Evidence["referencePolicy"] = hrref.PolicyV3
		load.Evidence["referenceInputHash"] = ref.Evidence.InputHash
		load.ReasonCodes = append(load.ReasonCodes, ref.Evidence.MaxHR.Reasons...)
		load.ReasonCodes = append(load.ReasonCodes, ref.Evidence.RestingHR.Reasons...)
		slices.Sort(load.ReasonCodes)
		load.ReasonCodes = slices.Compact(load.ReasonCodes)
		if load.Load != nil && (ref.Evidence.MaxHR.Status == "estimated" || ref.Evidence.RestingHR.Status == "estimated") {
			load.Quality = "estimated"
			for i := range load.Days {
				load.Days[i].Quality = "estimated"
			}
		}
	}
	load.Scope = tl.ScopeV2For(w.id, stack)
	return stackLoad{load: load, ref: ref, doseRef: doseRef, refConflict: conflict}
}

// doseReference turns a resolved snapshot into the load/VO2 dose reference.
// Its identity is the explicit HRmax (and an explicit resting HR, if any). A
// rolling 28-day resting baseline changes with every Workout; it is recorded as
// evidence, never as identity, so VO2 evidence under one HRmax reference pools
// across Workouts instead of each Workout forming its own group.
func doseReference(ref hrref.Snapshot) *tl.Reference {
	if ref.HRMax == nil || ref.RestingHR == nil {
		return nil
	}
	rest := ref.RestingHR
	if rest.Baseline {
		rest = nil
	}
	stableHash := hrref.Hash(struct {
		Max, Rest *hrref.Resolved
		Epoch     string
	}{ref.HRMax, rest, ref.SourceEpoch})
	if ref.Evidence != nil {
		stableHash = hrref.Hash(struct{ Identity, Policy string }{stableHash, hrref.PolicyV3})
	}
	out := &tl.Reference{ID: ref.HRMax.ReferenceID, Hash: stableHash, RestHR: ref.RestingHR.Value, MaxHR: ref.HRMax.Value,
		MeasuredAt: ref.HRMax.MeasuredAt, RecordedAt: ref.HRMax.RecordedAt, Provenance: ref.HRMax.Method, SourceEpoch: ref.SourceEpoch}
	if ref.RestingHR.Baseline {
		out.Baseline, out.BaselineRun, out.BaselineHash = true, ref.RestingHR.Method, hrref.Hash(ref.RestingHR)
	}
	return out
}

// failedStackLoad is the explicit unknown load of a Workout whose own input
// could not be evaluated. It keeps one unknown ledger day so the load state and
// readiness weigh the gap instead of silently treating it as rest.
func failedStackLoad(w stackWorkout, loc *time.Location, stack string, generation int64, code string) tl.Result {
	reason := "workout_invalid_input"
	if code == "analysis_input_limit" {
		reason = "workout_input_limit"
	}
	return tl.Result{Schema: tl.SchemaV2, DatasetID: w.dataset, WorkoutID: w.id, InputGeneration: generation, Model: tl.AlgorithmV2, ModelVersion: tl.VersionV2,
		ConfigHash: tl.ConfigHashV2(), Scope: tl.ScopeV2For(w.id, stack), Status: "invalid_input", Unit: tl.Unit, Method: "unavailable", Quality: "insufficient",
		QualityTier: tl.TierUnknown, ReasonCodes: []string{reason}, Evidence: map[string]string{"factHash": w.factHash},
		Days: []tl.Contribution{{Day: time.UnixMicro(w.start).In(loc).Format(time.DateOnly), Quality: "insufficient"}}}
}

func stackOverlap(workouts []stackWorkout, resolutions []hrref.Resolution, at time.Time) (map[string]bool, map[string]bool) {
	var in []hrref.Workout
	for _, w := range workouts {
		if w.failure != "" {
			continue
		}
		f := w.feature
		x := hrref.Workout{ID: f.WorkoutID, DatasetID: f.DatasetID, ActivityType: f.ActivityType, Start: f.Timing.Start, End: f.Timing.End, ActiveCertain: f.Timing.Active != nil}
		for _, a := range w.exposure.Active {
			x.Active = append(x.Active, hrref.Interval{Start: a.Start, End: a.End})
		}
		in = append(in, x)
	}
	overlaps := hrref.Detect(in)
	pairs := map[[2]string]bool{}
	for _, o := range overlaps {
		pairs[[2]string{o.First, o.Second}], pairs[[2]string{o.Second, o.First}] = true, true
	}
	resolutions = slices.DeleteFunc(resolutions, func(r hrref.Resolution) bool { return !pairs[[2]string{r.PrimaryID, r.DuplicateID}] })
	resolved := hrref.ApplyResolutions(in, resolutions, at.UnixMicro())
	suppressed, ambiguous := map[string]bool{}, map[string]bool{}
	for _, id := range resolved.Suppressed {
		suppressed[id] = true
	}
	for _, id := range resolved.Conflicts {
		ambiguous[id] = true
	}
	// Opposing or chained resolutions cannot suppress a primary as well.
	for _, r := range resolutions {
		if suppressed[r.PrimaryID] {
			ambiguous[r.PrimaryID], ambiguous[r.DuplicateID] = true, true
		}
	}
	for id := range ambiguous {
		delete(suppressed, id)
	}
	for _, o := range overlaps {
		if !suppressed[o.First] && !suppressed[o.Second] {
			ambiguous[o.First], ambiguous[o.Second] = true, true
		}
	}
	return suppressed, ambiguous
}

// These necessary conditions come from the same normalized timeline used by
// stackVO2Evidence. Without active 25min, speed distance or any grade support,
// that evaluator cannot create one window. References never repair these gaps.
func stackVO2RawNeeded(f wf.WorkoutFeatures) bool {
	return f.Timing.Active != nil && *f.Timing.Active >= 25*60 && f.Distance.SpeedIntegral != nil && *f.Distance.SpeedIntegral > 0 && f.Route.GradeCoverage > 0
}

func stackVO2Evidence(w stackWorkout, dose tl.Reference, ref hrref.Snapshot, loc *time.Location) (*vo2.Evidence, error) {
	f, n := w.feature, w.raw
	if f.Environment.Indoor == nil || *f.Environment.Indoor || f.Timing.Active == nil || f.Environment.State == wf.Ambiguous {
		return nil, nil
	}
	sourceSupported := false
	for _, s := range n.Provenance {
		if s.Epoch == n.WorkoutSourceEpoch && s.Classification == "apple_watch" {
			sourceSupported = true
			break
		}
	}
	if !sourceSupported {
		return nil, nil
	}
	t := wf.BuildTimeline(*n)
	input := vo2.Workout{ID: f.WorkoutID, DatasetID: f.DatasetID, Generation: f.Generation, ActivityType: f.ActivityType, Outdoor: true,
		Start: n.Start, End: n.End, Day: time.UnixMicro(n.End).In(loc).Format(time.DateOnly), KnownAt: w.known.UnixMicro(),
		DistanceM: f.Distance.SpeedIntegral, RecordedDistanceM: n.Distance, TemperatureC: f.Environment.TemperatureC}
	if f.Environment.Humidity != nil {
		p := *f.Environment.Humidity * 100
		input.HumidityPct = &p
	}
	last := n.Start
	for _, a := range t.Pause.Active {
		if a.Start > last {
			input.Pauses = append(input.Pauses, vo2.Pause{Start: last, End: a.Start})
		}
		last = a.End
	}
	if last < n.End {
		input.Pauses = append(input.Pauses, vo2.Pause{Start: last, End: n.End})
	}
	// Align three ordered, nonoverlapping support series. Unknown spans remain
	// absent, and downstream window gates still enforce common time coverage.
	h, s, g := 0, 0, 0
	for h < len(t.HeartRate.Spans) && s < len(t.Speed.Spans) && g < len(t.Route.Grades) {
		hr, speed, grade := t.HeartRate.Spans[h], t.Speed.Spans[s], t.Route.Grades[g]
		start, end := max(hr.Start, speed.Start, grade.Start), min(hr.End, speed.End, grade.End)
		if end > start {
			mid := start + (end-start)/2
			hv, sv, gv := spanValue(hr, mid), spanValue(speed, mid), spanValue(grade, mid)
			input.Samples = append(input.Samples, vo2.Sample{Start: start, End: end, HR: &hv, Speed: &sv, Grade: &gv})
		}
		if hr.End == end {
			h++
		}
		if speed.End == end {
			s++
		}
		if grade.End == end {
			g++
		}
	}
	v, err := vo2.EvaluateWorkout(input, vo2.Reference{MaxHR: dose.MaxHR, RestHR: dose.RestHR, MaxMeasured: ref.HRMax.MeasuredAt,
		RestMeasured: ref.RestingHR.MeasuredAt, ReferenceID: dose.ID, Hash: dose.Hash, SourceEpoch: dose.SourceEpoch})
	if err != nil {
		return nil, analysis.Invalid()
	}
	if !v.Qualified {
		return nil, nil
	}
	return &vo2.Evidence{ReferenceEstimated: ref.Evidence != nil && (ref.Evidence.MaxHR.Status == "estimated" || ref.Evidence.RestingHR.Status == "estimated"), WorkoutID: v.WorkoutID, Day: v.Day, At: v.End, SourceEpoch: v.SourceEpoch, ReferenceHash: v.ReferenceHash,
		V: *v.CandidateV, Q: v.Quality, HRMean: *v.MedianHR, SpeedMPS: *v.MedianSpeedMPS, MaxHR: v.MaxHR, RestHR: v.RestHR,
		KnownAt: max(v.KnownAt, v.End), EnvironmentKnown: v.EnvironmentKnown}, nil
}

func spanValue(s wf.Span, at int64) float64 {
	return s.V0 + (s.V1-s.V0)*float64(at-s.Start)/float64(s.End-s.Start)
}

const workoutResultKey = "model_workout_result"

// workoutResultRow is one model_workout_results write: feature/exposure only
// when newly computed (cache fill), load only from the release that owns it
// (ownsWorkoutLoad).
type workoutResultRow struct {
	id, epoch  string
	failure    string
	generation int64
	feature    *wf.WorkoutFeatures
	// featureJSON, when set, is json.Marshal(feature) from the computation.
	featureJSON []byte
	exposure    *wf.HRExposure
	load        *tl.Result
}

func writeWorkoutResult(ctx context.Context, tx pgx.Tx, dataset, stack string, r workoutResultRow) error {
	if r.failure != "" {
		_, err := tx.Exec(ctx, `INSERT INTO model_workout_failures(dataset_id,stack_id,workout_uuid,fact_generation,error_code)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(dataset_id,stack_id,workout_uuid) DO UPDATE SET
 fact_generation=EXCLUDED.fact_generation,error_code=EXCLUDED.error_code,failed_at=clock_timestamp()`,
			dataset, stack, r.id, r.generation, r.failure)
		return err
	}
	// Only the release owning the Workout's load resolves a failure; a cache fill
	// by another release must not hide a failed current result before its
	// replacement is published.
	if r.load != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM model_workout_failures WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`, dataset, stack, r.id); err != nil {
			return err
		}
	}
	var load []byte
	if r.load != nil {
		load = featureJSON(r.load)
	}
	if r.feature != nil {
		feature := r.featureJSON
		if feature == nil {
			feature = featureJSON(r.feature)
		}
		_, err := tx.Exec(ctx, `INSERT INTO model_workout_results(dataset_id,stack_id,workout_uuid,fact_generation,source_epoch,feature,exposure,load)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(dataset_id,stack_id,workout_uuid) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,source_epoch=EXCLUDED.source_epoch,
 feature=EXCLUDED.feature,exposure=EXCLUDED.exposure,load=COALESCE(EXCLUDED.load,model_workout_results.load),updated_at=clock_timestamp()`,
			dataset, stack, r.id, r.generation, r.epoch, feature, featureJSON(r.exposure), load)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE model_workout_results SET load=$4,updated_at=clock_timestamp()
 WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`, dataset, stack, r.id, load)
	return err
}

// writeWorkoutLoads records the owned load of Workouts whose cached features
// were reused. A load equal to the stored one is not rewritten, so an
// unchanged Workout keeps its row, its updated_at and produces no dead tuple;
// a published load also resolves an earlier failure of the Workout. The
// comparison ignores the audit fields that change with every release even
// when the load does not: the day job generation, the HR reference
// evaluation instant and the focus input hash derived from both. No reader
// interprets them; the stored row keeps the values of the release that last
// changed the load.
func writeWorkoutLoads(ctx context.Context, tx pgx.Tx, dataset, stack string, rows []workoutResultRow) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	loads := make([]string, len(rows))
	for i, r := range rows {
		ids[i], loads[i] = r.id, string(featureJSON(r.load))
	}
	if _, err := tx.Exec(ctx, `DELETE FROM model_workout_failures WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=ANY($3::uuid[])`, dataset, stack, ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE model_workout_results r SET load=v.load,updated_at=clock_timestamp()
 FROM unnest($3::uuid[],$4::jsonb[]) v(id,load)
 WHERE r.dataset_id=$1 AND r.stack_id=$2 AND r.workout_uuid=v.id AND (r.load-'inputGeneration')#-'{heartRateReference,evaluatedAtUs}'#-'{loadFocus,inputHash}'
  IS DISTINCT FROM (v.load-'inputGeneration')#-'{heartRateReference,evaluatedAtUs}'#-'{loadFocus,inputHash}'`, dataset, stack, ids, loads)
	return err
}

// previousLoadCheckpoint reads the checkpoint of the previous day's published
// load state of this stack, if any. A missing or unreadable one only means a
// full rebuild.
func previousLoadCheckpoint(ctx context.Context, tx pgx.Tx, dataset, stack, day string) (*tl.StateCheckpoint, error) {
	var payload []byte
	err := tx.QueryRow(ctx, `SELECT a.payload->'checkpoint' FROM analysis_publications p
 JOIN analysis_artifacts a ON a.dataset_id=p.dataset_id AND a.run_id=p.published_run_id AND a.artifact_key='load_state'
 WHERE p.dataset_id=$1 AND p.scope_key=$2 AND p.metric_family='model_product_v2/load_state'`, dataset, modelmanifest.DayScope(stack, day)).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) || len(payload) == 0 || string(payload) == "null" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cp tl.StateCheckpoint
	if json.Unmarshal(payload, &cp) != nil {
		return nil, nil
	}
	return &cp, nil
}

// stackPaceReviews precomputes the read-time pace review of every Workout
// that starts on this local day, from the inputs the release already loaded.
// The day scope is invalidated by every fact or input the review reads (each
// invalidation runs from its own time to now), so a clean publication of
// this day carries reviews of the current facts.
func stackPaceReviews(ctx context.Context, tx pgx.Tx, dataset, stack string, date, at time.Time, generation int64, captured time.Time,
	inputs []stackInput, workouts []stackWorkout, resting *rc.Input) (workoutdetail.PaceReviews, error) {
	day := date.Format(time.DateOnly)
	paceComp := modelmanifest.Current().PaceReview
	manifest, err := modelmanifest.CurrentHash()
	if err != nil {
		return workoutdetail.PaceReviews{}, err
	}
	out := workoutdetail.PaceReviews{
		SchemaVersion: paceComp.Schema, DatasetID: dataset, Generation: generation, Date: day, StackID: stack,
		ManifestSHA: manifest, ConfigHash: paceComp.ConfigHash,
		Reviews: map[string]*workoutdetail.PaceAnalysis{},
	}
	rel := &paceRelease{stack: stack, tz: date.Location().String(), manifest: manifest, fiveZone: true}
	pre := &paceInputs{inputs: inputs, workouts: workouts, resting: resting}
	for _, w := range workouts {
		start := time.UnixMicro(w.start)
		if start.In(date.Location()).Format(time.DateOnly) != day || w.end > at.UnixMicro() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		a, err := computePaceAnalysis(ctx, tx, dataset, w.id, start, time.UnixMicro(w.end), w.factGeneration, captured, rel, nil, pre)
		if err != nil {
			return out, err
		}
		out.Reviews[w.id] = a
	}
	return out, nil
}
