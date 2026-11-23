//go:build integration && modelperf

package integration

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
)

// resetDetailCache drops cached detail facts so a read measures the cold path.
func resetDetailCache() { postgres.ResetWorkoutDetailCache() }

func percentile(ds []time.Duration, q float64) float64 {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(math.Ceil(q*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	return float64(s[i]) / float64(time.Millisecond)
}

// TestModelPerfRealistic measures the day release and the detail reads on
// ~120 realistic synthetic runs over 186 days. It logs timings only.
func TestModelPerfRealistic(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	seedDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	var latest string
	var testIDs []string
	runs := 0
	for d := 185; d >= 0; d-- {
		if d%3 == 1 { // rest days
			continue
		}
		at := seedDay.AddDate(0, 0, -d).Add(7 * time.Hour)
		if d == 0 {
			at = now.Add(-90 * time.Minute)
			if at.Before(seedDay) {
				at = seedDay.Add(time.Minute)
			}
		}
		id := syncing.NewID()
		minutes := 40 + (d*7)%40
		if d == 0 {
			minutes = 45
		}
		acceptIngest(t, f, f.p, realisticRun(f, id, at, minutes, d))
		// Like the worker, retry a transient processing_timeout (local disk
		// fsync stalls can exceed the ingest budget); only a terminal failure
		// or repeated timeouts fail the seed.
		for attempt := 1; ; attempt++ {
			o := processIngest(t, f.s)
			if o.Status == "committed" {
				break
			}
			if o.Status != "retry" || attempt >= 3 {
				t.Fatalf("synthetic ingestion failed after %d attempts: %+v", attempt, o)
			}
			t.Logf("SEED_RETRY workout=%d attempt=%d code=%s", runs, attempt, o.ErrorCode)
			if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET next_attempt_at=clock_timestamp() WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, id); err != nil {
				t.Fatal(err)
			}
		}
		latest = id
		if d%15 == 0 && d > 0 && d <= 90 {
			testIDs = append(testIDs, id)
		}
		runs++
	}
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	day := today.Format(time.DateOnly)
	stack := modelmanifest.StackID()
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", stack, hash)
	run := func(cold bool) (time.Duration, map[string]time.Duration) {
		if cold {
			if _, e := f.s.Pool.Exec(ctx, `DELETE FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack); e != nil {
				t.Fatal(e)
			}
			// A feature contract change: no cached feature of any stack applies.
			if _, e := f.s.Pool.Exec(ctx, `DELETE FROM workout_feature_cache WHERE dataset_id=$1`, f.p.DatasetID); e != nil {
				t.Fatal(e)
			}
		}
		if _, e := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, day); e != nil {
			t.Fatal(e)
		}
		lease, e := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if e != nil {
			t.Fatal(e)
		}
		pctx, phases := analysis.WithPhases(ctx)
		started := time.Now()
		status, e := f.s.ProcessModelStack(pctx, lease, time.Now())
		if e != nil || status != "SUCCEEDED" {
			t.Fatal(status, e)
		}
		return time.Since(started), phases.Durations()
	}
	report := func(label string, n int, cold bool) {
		var ds []time.Duration
		sum := map[string]time.Duration{}
		var alloc uint64
		for i := -1; i < n; i++ {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			d, phases := run(cold)
			runtime.ReadMemStats(&after)
			if i < 0 {
				continue
			}
			ds = append(ds, d)
			alloc += after.TotalAlloc - before.TotalAlloc
			for k, v := range phases {
				sum[k] += v
			}
		}
		keys := make([]string, 0, len(sum))
		for k := range sum {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%.1f", k, float64(sum[k])/float64(n)/float64(time.Millisecond)))
		}
		t.Logf("MODEL_PERF %s runs=%d n=%d p50_ms=%.1f p95_ms=%.1f alloc_mean_mb=%.1f phases_mean_ms[%s]", label, runs, n,
			percentile(ds, .5), percentile(ds, .95), float64(alloc)/float64(n)/1e6, strings.Join(parts, " "))
	}
	report("day_warm", 6, false)
	report("day_cold", 2, true)
	report("day_warm_after_cold", 2, false)

	read := func(label string, n int, fn func() error) {
		var ds []time.Duration
		for i := -1; i < n; i++ {
			started := time.Now()
			if err := fn(); err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if i >= 0 {
				ds = append(ds, time.Since(started))
			}
		}
		t.Logf("READ_PERF %s n=%d p50_ms=%.1f p95_ms=%.1f", label, n, percentile(ds, .5), percentile(ds, .95))
	}
	read("detail", 10, func() error { _, e := f.s.WorkoutDetail(ctx, f.p, latest); return e })
	read("series", 10, func() error { _, e := f.s.WorkoutSeries(ctx, f.p, latest); return e })
	// Opening the detail page reads detail and series concurrently.
	openPage := func() error {
		errs := make(chan error, 2)
		go func() { _, e := f.s.WorkoutDetail(ctx, f.p, latest); errs <- e }()
		go func() { _, e := f.s.WorkoutSeries(ctx, f.p, latest); errs <- e }()
		return errors.Join(<-errs, <-errs)
	}
	read("page_open_cold", 10, func() error { resetDetailCache(); return openPage() })
	read("page_open_warm", 10, openPage)
	read("freshness", 10, func() error { _, e := f.s.WorkoutFreshness(ctx, f.p, latest); return e })
	// The home reads the list and overview alongside the athlete model.
	read("home_workouts", 10, func() error { _, e := f.s.ProductWorkouts(ctx, f.p, "", 20, ""); return e })
	read("home_overview", 10, func() error { _, e := f.s.ProductOverview(ctx, f.p); return e })
	// The statistics page of the last 30 days (about 20 runs).
	monthFrom, monthTo := now.AddDate(0, 0, -30).UTC(), now.Add(time.Minute).UTC()
	monthRuns := 0
	read("distributions_month_cold", 3, func() error {
		postgres.ResetDistributionCache()
		resetDetailCache()
		items, e := f.s.WorkoutDistanceDistributions(ctx, f.p, monthFrom, monthTo)
		monthRuns = len(items)
		return e
	})
	read("distributions_month_warm", 10, func() error {
		_, e := f.s.WorkoutDistanceDistributions(ctx, f.p, monthFrom, monthTo)
		return e
	})
	t.Logf("READ_PERF distributions_month runs=%d", monthRuns)
	read("statistics_month_list", 10, func() error {
		_, e := f.s.ProductWorkouts(ctx, f.p, "", 50, "")
		return e
	})
	read("athlete", 10, func() error { _, e := f.s.ReadAthleteProduct(ctx, f.p, time.Now().UTC()); return e })
	// Path identity: a published hit builds no speed signal or fitness state;
	// a replay builds the target's speed signal once and at most one fitness
	// state per needed cutoff (pre-run, post-run).
	pacePath := func(label string, n int) {
		sig0, st0 := workoutdetail.PaceSignalBuildCount(), postgres.PaceStateBuildCount()
		read(label, n, func() error { _, e := f.s.WorkoutPaceAnalysis(ctx, f.p, latest); return e })
		calls := int64(n + 1)
		sig, st := workoutdetail.PaceSignalBuildCount()-sig0, postgres.PaceStateBuildCount()-st0
		t.Logf("READ_PATH %s calls=%d signal_builds=%d state_builds=%d", label, calls, sig, st)
		switch label {
		case "pace_published", "pace_today_dirty":
			if sig != 0 || st != 0 {
				t.Fatalf("%s must be served from the published review: signal=%d state=%d", label, sig, st)
			}
		case "pace_replay":
			if sig != calls || st < calls || st > 2*calls {
				t.Fatalf("%s must build one signal and one state per needed cutoff: signal=%d state=%d calls=%d", label, sig, st, calls)
			}
		}
	}
	pacePath("pace_published", 10)
	// A later sync makes today dirty again: the review of a run that ended
	// before the new fact must not need a 90-day replay.
	if _, e := f.s.Pool.Exec(ctx, `SELECT rai_model_stack_invalidate($1,clock_timestamp(),clock_timestamp(),NULL)`, f.p.DatasetID); e != nil {
		t.Fatal(e)
	}
	pacePath("pace_today_dirty", 5)
	read("athlete_today_dirty", 5, func() error { _, e := f.s.ReadAthleteProduct(ctx, f.p, time.Now().UTC()); return e })
	read("running_statistics_week", 2, func() error {
		_, e := f.s.RunningStatisticsWorkouts(ctx, f.p, now.AddDate(0, 0, -7), monthTo)
		return e
	})
	read("running_statistics_month", 2, func() error {
		_, e := f.s.RunningStatisticsWorkouts(ctx, f.p, monthFrom, monthTo)
		return e
	})
	// A change before the run ended (as right after the run's own upload)
	// leaves no usable published review: the read replays 90 days.
	var latestStart time.Time
	if e := f.s.Pool.QueryRow(ctx, `SELECT event_start FROM workouts WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, latest).Scan(&latestStart); e != nil {
		t.Fatal(e)
	}
	if _, e := f.s.Pool.Exec(ctx, `SELECT rai_model_stack_invalidate($1,$2,$2,NULL)`, f.p.DatasetID, latestStart); e != nil {
		t.Fatal(e)
	}
	pacePath("pace_replay", 5)
	// Prepare confirmed tests whose before-state has no daily publication.
	// The guide only needs the published retest verdicts, even on this cold path.
	for _, id := range testIDs {
		if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{
			ID: syncing.NewID(), Kind: "workout_effort", SubjectKey: "athlete",
			EffectiveFrom: now.Add(-time.Hour).Format(time.RFC3339), Provenance: "synthetic model performance",
			Payload: modelinput.Payload{"workoutID": id, "mode": "maximal_time_trial", "userConfirmed": true,
				"segment": map[string]any{"startOffsetSeconds": 600.0, "durationSeconds": 1800.0, "protocol": modelinput.ProtocolTT30, "confirmedActualBounds": true}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	read("field_test_guide", 10, func() error {
		_, e := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolTT30, nil, time.Now().UTC())
		return e
	})
}
