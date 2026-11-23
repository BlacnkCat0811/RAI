//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"math"
	"rai/server/internal/storage/postgres"
	"testing"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	tl "rai/server/internal/trainingload"
)

// The lightweight freshness read equals the full-snapshot freshness for a
// Watch-shaped run (series, route, statistics) and a raw-sample run, before
// and after the day release publishes their load.
func TestWorkoutFreshnessMatchesFullLoader(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	day := time.Now().In(loc).AddDate(0, 0, -2)
	rich, plain := syncing.NewID(), syncing.NewID()
	acceptIngest(t, f, f.p, realisticRun(f, rich, time.Date(day.Year(), day.Month(), day.Day(), 7, 0, 0, 0, loc), 35, 1))
	processIngest(t, f.s)
	acceptIngest(t, f, f.p, stackRun(t, f, plain, time.Date(day.Year(), day.Month(), day.Day(), 18, 0, 0, 0, loc), "11.0", steadyHR))
	processIngest(t, f.s)
	compare := func(stage string) {
		for _, id := range []string{rich, plain} {
			// Uncached facts: the counting queries.
			postgres.ResetWorkoutDetailCache()
			light, err := f.s.WorkoutFreshness(ctx, f.p, id)
			if err != nil {
				t.Fatal(err)
			}
			// Facts cached by the page's series read: built from them.
			if _, err = f.s.WorkoutSeries(ctx, f.p, id); err != nil {
				t.Fatal(err)
			}
			cached, err := f.s.WorkoutFreshness(ctx, f.p, id)
			if err != nil {
				t.Fatal(err)
			}
			full, err := f.s.ReferenceWorkoutFreshness(ctx, f.p, id)
			if err != nil {
				t.Fatal(err)
			}
			a, _ := json.Marshal(light)
			b, _ := json.Marshal(full)
			if string(a) != string(b) {
				t.Fatalf("%s freshness differs:\n light=%s\n  full=%s", stage, a, b)
			}
			if c, _ := json.Marshal(cached); string(c) != string(b) {
				t.Fatalf("%s cached freshness differs:\n cached=%s\n   full=%s", stage, c, b)
			}
		}
	}
	compare("before_release")
	runStackDay(t, f, nil, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	compare("after_release")
	if _, err := f.s.WorkoutFreshness(ctx, f.p, syncing.NewID()); err == nil {
		t.Fatal("unknown workout must be not found")
	}
}

// Today's day release is claimed before an older queued history day, and a
// release whose loads did not change rewrites no per-Workout result row.
func TestTodaysReleaseFirstAndUnchangedLoadsNotRewritten(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, []stackDayRun{{id: syncing.NewID(), day: -1, version: "11.0", hr: steadyHR}, {id: syncing.NewID(), day: -3, version: "11.0", hr: steadyHR}}, stackDayOptions{})
	stack := modelmanifest.StackID()
	updated := func() map[string]time.Time {
		rows, err := f.s.Pool.Query(ctx, `SELECT workout_uuid::text,updated_at FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]time.Time{}
		for rows.Next() {
			var id string
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				t.Fatal(err)
			}
			out[id] = at
		}
		return out
	}
	before := updated()
	if len(before) != 2 {
		t.Fatalf("results %d", len(before))
	}
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	for _, d := range []string{yesterday, today.Format(time.DateOnly)} {
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET run_after=now()-interval '1 minute' WHERE dataset_id=$1 AND state='queued' AND scope_key=$2`, f.p.DatasetID, modelmanifest.DayScope(stack, yesterday)); err != nil {
		t.Fatal(err)
	}
	lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
	if err != nil {
		t.Fatal(err)
	}
	if lease.ScopeKey != modelmanifest.DayScope(stack, today.Format(time.DateOnly)) {
		t.Fatalf("claimed %s before today's release", lease.ScopeKey)
	}
	if status, err := f.s.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
		t.Fatal(status, err)
	}
	after := updated()
	for id, at := range before {
		if !after[id].Equal(at) {
			t.Fatalf("unchanged load of %s was rewritten", id)
		}
	}
}

// Cached VO2 evidence and training effects reproduce the uncached day release:
// a warm release, and a release after the caches are cleared, publish the
// same VO2 result and the same per-Workout training effects as the first.
func TestWorkoutCachesReproduceUncachedResults(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	for d := 20; d >= 1; d -= 2 {
		at := time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d)
		acceptIngest(t, f, f.p, realisticRun(f, syncing.NewID(), at, 40+d, d))
		processIngest(t, f.s)
	}
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	stack := modelmanifest.StackID()
	scope := modelmanifest.DayScope(stack, today.Format(time.DateOnly))
	// Confidence decays continuously with AsOf (today's capture time), so
	// reruns seconds apart differ in it only; it is compared with a tolerance.
	var confidences []float64
	capture := func() (string, string) {
		var vo2 string
		var confidence float64
		if err := f.s.Pool.QueryRow(ctx, `SELECT (a.payload-'generation'-'asOfUs'-'computedAtUs'-'confidence')::text,COALESCE((a.payload->>'confidence')::float8,0) FROM analysis_publications p
 JOIN analysis_artifacts a ON a.dataset_id=p.dataset_id AND a.run_id=p.published_run_id AND a.artifact_key='vo2max_submax'
 WHERE p.dataset_id=$1 AND p.scope_key=$2`, f.p.DatasetID, scope).Scan(&vo2, &confidence); err != nil {
			t.Fatal(err)
		}
		confidences = append(confidences, confidence)
		var effects string
		if err := f.s.Pool.QueryRow(ctx, `SELECT COALESCE(jsonb_object_agg(workout_uuid::text,load->'trainingEffect' ORDER BY workout_uuid),'{}')::text
 FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack).Scan(&effects); err != nil {
			t.Fatal(err)
		}
		return vo2, effects
	}
	rerun := func() {
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, today.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
		lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if status, err := f.s.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
			t.Fatal(status, err)
		}
	}
	vo2A, effectsA := capture()
	var withEvidence, withEffect int
	if err := f.s.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE vo2_evidence IS NOT NULL AND vo2_evidence<>'null'::jsonb),count(*) FILTER (WHERE effect_key IS NOT NULL)
 FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack).Scan(&withEvidence, &withEffect); err != nil {
		t.Fatal(err)
	}
	if withEvidence == 0 || withEffect == 0 {
		t.Fatalf("fixture does not exercise the caches: vo2=%d effect=%d", withEvidence, withEffect)
	}
	rerun()
	vo2B, effectsB := capture()
	if _, err := f.s.Pool.Exec(ctx, `UPDATE model_workout_results SET vo2_key=NULL,vo2_evidence=NULL,effect_key=NULL,effect=NULL WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	rerun()
	vo2C, effectsC := capture()
	if vo2A != vo2B || vo2A != vo2C {
		t.Fatalf("VO2 differs with caches:\n A=%s\n B=%s\n C=%s", vo2A, vo2B, vo2C)
	}
	for _, c := range confidences[1:] {
		if math.Abs(c-confidences[0]) > 1e-4 {
			t.Fatalf("VO2 confidence differs beyond capture-time decay: %v", confidences)
		}
	}
	if effectsA != effectsB || effectsA != effectsC {
		t.Fatalf("training effects differ with caches:\n A=%s\n B=%s\n C=%s", effectsA, effectsB, effectsC)
	}
}

// A day scope tracks the earliest change since its last clean publication,
// and only trusts it when every generation bump went through invalidation.
func TestDayScopeStaleFromTracksChangesSincePublication(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, []stackDayRun{{id: syncing.NewID(), day: -1, version: "11.0", hr: steadyHR}}, stackDayOptions{})
	scope := modelmanifest.DayScope(modelmanifest.StackID(), today.Format(time.DateOnly))
	read := func() (bool, *time.Time) {
		var trusted bool
		var from *time.Time
		if err := f.s.Pool.QueryRow(ctx, `SELECT stale_mark IS NOT DISTINCT FROM generation,stale_from FROM dirty_scopes WHERE dataset_id=$1 AND scope_key=$2`, f.p.DatasetID, scope).Scan(&trusted, &from); err != nil {
			t.Fatal(err)
		}
		return trusted, from
	}
	late := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	early := late.Add(-2 * time.Hour)
	invalidate := func(at time.Time) {
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_model_stack_invalidate($1,$2,$2,NULL)`, f.p.DatasetID, at); err != nil {
			t.Fatal(err)
		}
	}
	invalidate(late)
	if trusted, from := read(); !trusted || from == nil || !from.Equal(late) {
		t.Fatalf("first change since publication: trusted=%v from=%v", trusted, from)
	}
	invalidate(early)
	if trusted, from := read(); !trusted || from == nil || !from.Equal(early) {
		t.Fatalf("earliest change wins: trusted=%v from=%v", trusted, from)
	}
	invalidate(late)
	if _, from := read(); from == nil || !from.Equal(early) {
		t.Fatalf("a later change must not move it forward: %v", from)
	}
	// A bump that bypasses invalidation (an explicit reanalysis) is untrusted.
	if _, err := f.s.Pool.Exec(ctx, `UPDATE dirty_scopes SET generation=generation+1 WHERE dataset_id=$1 AND scope_key=$2`, f.p.DatasetID, scope); err != nil {
		t.Fatal(err)
	}
	if trusted, _ := read(); trusted {
		t.Fatal("bypassing bump must leave the marker untrusted")
	}
	invalidate(late)
	if _, from := read(); from != nil {
		t.Fatalf("untrusted marker must stay unknown until the next publication: %v", from)
	}
}

// The statistics batch returns, for every running Workout in the window, the
// same distance distribution as the Workout's detail, and serves it again
// from memory with the same result.
func TestDistanceDistributionsMatchDetail(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	var ids []string
	for d := 6; d >= 2; d -= 2 {
		id := syncing.NewID()
		ids = append(ids, id)
		acceptIngest(t, f, f.p, realisticRun(f, id, time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d), 30+d, d))
		processIngest(t, f.s)
	}
	var newest string
	save := func(today time.Time, v3 bool) {
		t.Helper()
		newest = syncing.NewID()
		schema := ""
		payload := modelinput.Payload{"maxHR": 190., "restingHR": 50., "method": "user_entered", "unit": "bpm",
			"measuredAt": today.AddDate(0, 0, -5).Format(time.RFC3339)}
		if v3 {
			schema = modelinput.SchemaHRReferenceV3
			setting := func(value float64) map[string]any {
				return map[string]any{"value": value, "unit": "bpm", "basis": "user_setting", "method": "user_entered"}
			}
			payload = modelinput.Payload{"maxHR": setting(200), "restingHR": map[string]any{"mode": "manual", "manualValue": setting(60)}}
		}
		_, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: newest, Kind: "hr_reference", SchemaVersion: schema, SubjectKey: "athlete",
			EffectiveFrom: today.AddDate(0, 0, -5).Format(time.RFC3339), Provenance: "synthetic distance-zone reference", Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
	}
	today, _ := runStackDay(t, f, nil, stackDayOptions{seed: func(today time.Time) { save(today, true) }})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	from, to := now.AddDate(0, 0, -10), now
	for round := 0; round < 4; round++ {
		switch round {
		case 2:
			if _, err := f.s.RevokeModelInput(ctx, f.p, newest, "synthetic undo"); err != nil {
				t.Fatal(err)
			}
			processStackJobs(t, f)
		case 3:
			// Reintroduce v3 after revoking all v2 inputs to verify the
			// reference and charts can be served without a legacy row.
			var legacy string
			if err := f.s.Pool.QueryRow(ctx, "SELECT id::text FROM athlete_model_inputs WHERE dataset_id=$1 AND input_schema='rai.hr_reference/2' AND revokes_id IS NULL", f.p.DatasetID).Scan(&legacy); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.RevokeModelInput(ctx, f.p, legacy, "synthetic undo"); err != nil {
				t.Fatal(err)
			}
			save(today, true)
			processStackJobs(t, f)
		}
		items, err := f.s.WorkoutDistanceDistributions(ctx, f.p, from, to)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != len(ids) {
			t.Fatalf("items %d want %d", len(items), len(ids))
		}
		for i, item := range items {
			detail, err := f.s.WorkoutDetail(ctx, f.p, item.WorkoutID)
			if err != nil {
				t.Fatal(err)
			}
			want := "hrr:50:190"
			wantMax := 190.
			if round != 2 && i > 0 || round == 3 && i == 0 {
				want, wantMax = "hrr:60:200", 200.
			}
			if round == 3 && i == 0 {
				// The first maximum backfills, but manual resting HR does
				// not backfill before its effective date.
				want = ""
			}
			if item.Distribution == nil || item.Distribution.HeartRateProfileID != want || detail.HeartRateReference == nil ||
				detail.HeartRateReference.MaxHR.Value == nil || *detail.HeartRateReference.MaxHR.Value != wantMax {
				t.Fatalf("round %d workout %d: wrong HR reference, expected %q", round, i, want)
			}
			a, _ := json.Marshal(item.Distribution)
			b, _ := json.Marshal(detail.DistanceDistribution)
			if item.WorkoutID != ids[i] || item.Status != "available" || string(a) != string(b) {
				t.Fatalf("round %d workout %d: status=%s\n batch=%s\ndetail=%s", round, i, item.Status, a, b)
			}
		}
	}
	if _, err := f.s.WorkoutDistanceDistributions(ctx, f.p, from, from.AddDate(0, 0, 60)); err == nil {
		t.Fatal("window above the bound must be rejected")
	}
}

// While a sync has today's release recomputed, the athlete read serves the
// last complete release whole and marks it updating; the new publication
// clears the mark.
func TestAthleteReadServesPreviousReleaseWhileRecomputing(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, []stackDayRun{{id: syncing.NewID(), day: -1, version: "11.0", hr: steadyHR}, {id: syncing.NewID(), day: -3, version: "11.0", hr: steadyHR}}, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	stack := modelmanifest.StackID()
	setModelChannel(t, f, "active", stack, hash)
	clean, err := f.s.ReadAthleteProduct(ctx, f.p, time.Now().UTC())
	if err != nil || clean.Updating || clean.TrainingLoad.Value == nil {
		t.Fatalf("clean release: updating=%v value=%v err=%v", clean.Updating, clean.TrainingLoad.Value, err)
	}
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_model_stack_invalidate($1,clock_timestamp(),clock_timestamp(),NULL)`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	stale, err := f.s.ReadAthleteProduct(ctx, f.p, time.Now().UTC())
	if err != nil || !stale.Updating {
		t.Fatalf("recomputing release not marked: %v %v", stale.Updating, err)
	}
	a, _ := json.Marshal(clean.TrainingLoad.Value)
	b, _ := json.Marshal(stale.TrainingLoad.Value)
	if string(a) != string(b) {
		t.Fatalf("served release differs:\n%s\n%s", a, b)
	}
	// History and training inputs stay clean-only.
	if page, err := f.s.ReadAthleteHistory(ctx, f.p, "trainingLoad", today.Format(time.DateOnly), today.Format(time.DateOnly), 10, "", "revised"); err != nil || len(page.Points) != 0 && page.Points[0].Value != nil {
		t.Fatalf("history must not serve the invalidated day: %+v %v", page.Points, err)
	}
	lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
	if err != nil {
		t.Fatal(err)
	}
	if status, err := f.s.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
		t.Fatal(status, err)
	}
	fresh, err := f.s.ReadAthleteProduct(ctx, f.p, time.Now().UTC())
	if err != nil || fresh.Updating {
		t.Fatalf("published release still updating: %v %v", fresh.Updating, err)
	}
}

// Consecutive day releases hit the incremental load-state checkpoint even with
// the real sliding HistoryFrom window, reproduce the uncached rebuild, and fall
// back to rebuilding when a past workout changes the overlapping ledger.
func TestModelStackDayIncrementalLoadStateCheckpoint(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, artifact := runStackDay(t, f, []stackDayRun{
		{id: syncing.NewID(), day: -20, version: "11.0", hr: steadyHR},
		{id: syncing.NewID(), day: -10, version: "11.0", hr: steadyHR},
		{id: syncing.NewID(), day: -2, version: "11.0", hr: steadyHR},
	}, stackDayOptions{})
	var rebuilt tl.StateResult
	artifact("load_state", &rebuilt)

	stack := modelmanifest.StackID()
	runDay := func(d time.Time) map[string]time.Duration {
		day := d.Format(time.DateOnly)
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, day); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET run_after=now()-interval '1 minute' WHERE dataset_id=$1 AND state='queued' AND scope_key=$2`,
			f.p.DatasetID, modelmanifest.DayScope(stack, day)); err != nil {
			t.Fatal(err)
		}
		lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if lease.ScopeKey != modelmanifest.DayScope(stack, day) {
			t.Fatalf("claimed %s, want %s", lease.ScopeKey, modelmanifest.DayScope(stack, day))
		}
		pctx, phases := analysis.WithPhases(ctx)
		if status, err := f.s.ProcessModelStack(pctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
			t.Fatal(status, err)
		}
		return phases.Durations()
	}

	// Build days -5..-1 in order: day -5 rebuilds, days -4..-1 advance incrementally.
	for offset := -5; offset <= -1; offset++ {
		phases := runDay(today.AddDate(0, 0, offset))
		_, inc := phases["load_state_incremental"]
		_, reb := phases["load_state_rebuild"]
		if offset == -5 && (!reb || inc) {
			t.Fatalf("day %d phases=%v, want load_state_rebuild", offset, phases)
		}
		if offset > -5 && (!inc || reb) {
			t.Fatalf("day %d phases=%v, want load_state_incremental", offset, phases)
		}
	}

	// Today now has yesterday's checkpoint and must advance incrementally to the
	// exact same values as the fresh rebuild.
	phases := runDay(today)
	if _, inc := phases["load_state_incremental"]; !inc {
		t.Fatalf("today missed incremental checkpoint: %v", phases)
	}
	var incremental tl.StateResult
	artifact("load_state", &incremental)
	if len(incremental.Days) != 1 || len(rebuilt.Days) != 1 ||
		math.Abs(*incremental.Days[0].Acute.Value-*rebuilt.Days[0].Acute.Value) > 1e-9 ||
		math.Abs(*incremental.Days[0].Chronic.Value-*rebuilt.Days[0].Chronic.Value) > 1e-9 ||
		math.Abs(*incremental.Days[0].Trend7-*rebuilt.Days[0].Trend7) > 1e-9 ||
		incremental.Days[0].Quality != rebuilt.Days[0].Quality ||
		incremental.Days[0].HistoryDaysObserved != rebuilt.Days[0].HistoryDaysObserved {
		t.Fatalf("incremental differs from rebuild: inc=%+v reb=%+v", incremental.Days, rebuilt.Days)
	}

	// A late historical workout inside [today-186, today-1] changes the
	// overlapping ledger: today must fall back to rebuilding instead of reusing
	// yesterday's stale checkpoint.
	loc := today.Location()
	lateStart := time.Date(today.Year(), today.Month(), today.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -12)
	acceptIngest(t, f, f.p, stackRun(t, f, syncing.NewID(), lateStart, "11.0", steadyHR))
	if o := processIngest(t, f.s); o.Status != "committed" {
		t.Fatalf("late ingest: %+v", o)
	}
	// Clear the queued today job from invalidation so runDay claims it cleanly.
	phases = runDay(today)
	if _, reb := phases["load_state_rebuild"]; !reb {
		t.Fatalf("stale checkpoint used after historical ledger change: %v", phases)
	}
}

// Per-Workout features depend on the facts and the feature contract, not on
// the model stack: a new stack reuses another stack's cached rows for the same
// fact generation (copying them, effort points included) and publishes the
// same results, while a row made under another feature contract is recomputed.
func TestFeatureCacheReusedAcrossModelStacks(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	for d := 12; d >= 2; d -= 2 {
		at := time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d)
		acceptIngest(t, f, f.p, realisticRun(f, syncing.NewID(), at, 35+d, d))
		processIngest(t, f.s)
	}
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	stack := modelmanifest.StackID()
	const old = "rai-v2-0000000000000000"
	type row struct{ feature, exposure, effect string }
	read := func(s string) map[string]row {
		rows, err := f.s.Pool.Query(ctx, `SELECT workout_uuid::text,feature::text,exposure::text,COALESCE(load->'trainingEffect','null')::text
 FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, s)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]row{}
		for rows.Next() {
			var id string
			var r row
			if err := rows.Scan(&id, &r.feature, &r.exposure, &r.effect); err != nil {
				t.Fatal(err)
			}
			out[id] = r
		}
		return out
	}
	rerun := func() {
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, today.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
		lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if status, err := f.s.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
			t.Fatal(status, err)
		}
	}
	// The current stack's rows become an earlier stack's; its per-Workout VO2
	// and effect caches are dropped so today's release must read the borrowed
	// rows' effort points and raw facts. The stack-independent feature cache
	// is emptied too, as before it existed: the fill must seed it from the
	// earlier stack's rows instead of recomputing them.
	retire := func() {
		if _, err := f.s.Pool.Exec(ctx, `DELETE FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, old); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(ctx, `UPDATE model_workout_results SET stack_id=$2,vo2_key=NULL,vo2_evidence=NULL,effect_key=NULL,effect=NULL
 WHERE dataset_id=$1 AND stack_id=$3`, f.p.DatasetID, old, stack); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(ctx, `DELETE FROM workout_feature_cache WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
			t.Fatal(err)
		}
	}
	cached := func() map[string]string {
		rows, err := f.s.Pool.Query(ctx, `SELECT workout_uuid::text,feature::text FROM workout_feature_cache WHERE dataset_id=$1`, f.p.DatasetID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, feature string
			if err := rows.Scan(&id, &feature); err != nil {
				t.Fatal(err)
			}
			out[id] = feature
		}
		return out
	}
	first := read(stack)
	if len(first) != 6 {
		t.Fatalf("results %d", len(first))
	}
	retire()
	rerun()
	borrowed, reused := read(old), read(stack)
	if len(reused) != len(first) {
		t.Fatalf("reused %d of %d", len(reused), len(first))
	}
	seeded := cached()
	for id, want := range first {
		got := reused[id]
		// A recomputed feature would carry this release's generation and as-of.
		if got.feature != borrowed[id].feature || got.exposure != borrowed[id].exposure {
			t.Fatalf("Workout %s recomputed instead of reusing the other stack's row", id)
		}
		if seeded[id] != borrowed[id].feature {
			t.Fatalf("feature cache of %s was not seeded from the other stack's row", id)
		}
		if got.effect != want.effect {
			t.Fatalf("training effect of %s differs: %s, want %s", id, got.effect, want.effect)
		}
	}
	var effects int
	if err := f.s.Pool.QueryRow(ctx, `SELECT count(*) FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND effect_key IS NOT NULL`,
		f.p.DatasetID, stack).Scan(&effects); err != nil {
		t.Fatal(err)
	}
	if effects == 0 {
		t.Fatal("effect cache was not written to the copied rows")
	}
	// Another feature contract is never borrowed.
	retire()
	if _, err := f.s.Pool.Exec(ctx, `UPDATE model_workout_results SET feature=jsonb_set(feature,'{runFitness,policy}','"older-policy"')
 WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, old); err != nil {
		t.Fatal(err)
	}
	rerun()
	recomputed := read(stack)
	if len(recomputed) != len(first) {
		t.Fatalf("recomputed %d of %d", len(recomputed), len(first))
	}
	refilled := cached()
	for id, got := range recomputed {
		if refilled[id] != got.feature {
			t.Fatalf("Workout %s: this stack's row is not the cached feature", id)
		}
		var x struct {
			RunFitness struct {
				Policy string `json:"policy"`
			} `json:"runFitness"`
		}
		if err := json.Unmarshal([]byte(got.feature), &x); err != nil || x.RunFitness.Policy == "older-policy" {
			t.Fatalf("Workout %s reused a row of another feature contract", id)
		}
		// A recomputed feature has a new generation and as-of, so only the
		// effect's audit input hash may change; every value is the same.
		withoutHash := func(s string) string {
			var m map[string]any
			if err := json.Unmarshal([]byte(s), &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "inputHash")
			b, _ := json.Marshal(m)
			return string(b)
		}
		if withoutHash(got.effect) != withoutHash(first[id].effect) {
			t.Fatalf("training effect of %s differs after recompute:\n got %s\nwant %s", id, got.effect, first[id].effect)
		}
	}
}
