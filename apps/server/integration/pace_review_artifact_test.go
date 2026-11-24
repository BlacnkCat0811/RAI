//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/product"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/workoutdetail"
)

// The day release precomputes the pace review of each Workout starting that
// day. The stored review must be exactly what the live replay returns, and a
// dirty day must fall back to the replay instead of serving a stale review.
func TestPaceReviewPrecomputedByDayReleaseMatchesReplay(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	older := "f62f735b-fb16-43f9-b415-7a7041bca041"
	target := "f62f735b-fb16-43f9-b415-7a7041bca042"
	today, _ := runStackDay(t, f, []stackDayRun{{id: older, day: -6, version: "11.0", hr: steadyHR}, {id: target, day: -1, version: "11.0", hr: steadyHR}},
		stackDayOptions{payloads: map[string]func(*fixture, string, time.Time) []byte{older: stackPacePayload(t), target: stackPacePayload(t)}})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	day := today.AddDate(0, 0, -1).Format(time.DateOnly)
	scope := modelmanifest.DayScope(modelmanifest.StackID(), day)
	// Past days are released by the history rebuild; release this one now.
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), day); err != nil {
		t.Fatal(err)
	}
	for {
		l, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.ProcessModelStack(ctx, l, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	var payload []byte
	if err := f.s.Pool.QueryRow(ctx, `SELECT a.payload FROM analysis_publications p
 JOIN analysis_artifacts a ON a.dataset_id=p.dataset_id AND a.run_id=p.published_run_id AND a.artifact_key=$3
 WHERE p.dataset_id=$1 AND p.scope_key=$2`, f.p.DatasetID, scope, workoutdetail.PaceReviewsArtifactKey).Scan(&payload); err != nil {
		t.Fatalf("day %s has no pace reviews: %v", day, err)
	}
	var stored workoutdetail.PaceReviews
	if err := json.Unmarshal(payload, &stored); err != nil || stored.Date != day || stored.Reviews[target] == nil || stored.Reviews[older] != nil {
		t.Fatalf("reviews hold exactly the day's Workouts: %s", payload)
	}
	if stored.Reviews[target].Reference == nil || stored.Reviews[target].Reference.Source != "pre_run" {
		t.Fatalf("precomputed review lost its pre-run reference: %s", payload)
	}
	// The candidate stack publishes v2 reviews carrying the pace-zones/4
	// five-zone review with its own reference, next to the six-zone review.
	five := stored.Reviews[target].FiveZoneReview
	if stored.SchemaVersion != workoutdetail.PaceReviewsSchemaV2 || stored.ManifestSHA != hash || five == nil ||
		five.PolicyVersion != workoutdetail.PaceZonePolicyV4 || five.Summary == nil || five.Summary.PaceZonePolicyVersion != workoutdetail.PaceZonePolicyV4 {
		t.Fatalf("v2 review must carry a pace-zones/4 summary: %s", payload)
	}
	if five.Reference != nil && (five.Reference.Source != "pre_run" || five.Reference.IncludesTargetWorkout) {
		t.Fatalf("five-zone pre-run reference must exclude the target Workout: %s", payload)
	}
	if five.Summary.PaceZoneStatus == "available" && len(five.Summary.PaceZones) != 5 {
		t.Fatalf("available five-zone review must hold exactly five bands: %s", payload)
	}
	t.Logf("five-zone status=%s codes=%v", five.Summary.PaceZoneStatus, five.Summary.ExplanationCodes)
	served, err := f.s.WorkoutPaceAnalysis(ctx, f.p, target)
	if err != nil {
		t.Fatal(err)
	}
	readStatistics := func() product.RunningStatisticsWorkout {
		t.Helper()
		start := today.AddDate(0, 0, -1)
		items, err := f.s.RunningStatisticsWorkouts(ctx, f.p, start, today)
		if err != nil || len(items) != 1 || items[0].ID != target || items[0].Load == nil {
			t.Fatalf("statistics lost the target or its published load: %v", err)
		}
		return items[0]
	}
	assertZones := func(item product.RunningStatisticsWorkout, review *workoutdetail.PaceAnalysis) {
		t.Helper()
		want := review.FiveZoneReview.Summary.PaceExposure
		if len(want) != 5 || len(item.PaceZones) != len(want) {
			t.Fatalf("expected five zones, got %d from review and %d from statistics", len(want), len(item.PaceZones))
		}
		for i, zone := range item.PaceZones {
			if zone.Zone != want[i].Zone || zone.DistanceMeters != want[i].DistanceMeters {
				t.Fatalf("statistics zone %d differs from the workout review", i)
			}
		}
	}
	assertZones(readStatistics(), served.PaceAnalysis)
	// A dirty day is never served; the replay answers instead.
	if _, err := f.s.Pool.Exec(ctx, `UPDATE dirty_scopes SET generation=generation+1 WHERE dataset_id=$1 AND scope_key=$2`, f.p.DatasetID, scope); err != nil {
		t.Fatal(err)
	}
	replayed, err := f.s.WorkoutPaceAnalysis(ctx, f.p, target)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(stored.Reviews[target])
	b, _ := json.Marshal(served.PaceAnalysis)
	c, _ := json.Marshal(replayed.PaceAnalysis)
	if !bytes.Equal(a, b) {
		t.Fatalf("served review differs from the published one:\n%s\n%s", a, b)
	}
	if !bytes.Equal(a, c) {
		t.Fatalf("precomputed review differs from the live replay:\n%s\n%s", a, c)
	}
	assertZones(readStatistics(), replayed.PaceAnalysis)
}

// Statistics replays every run of its window that has no published review
// from one shared history load. Each run's zones must equal its own live
// replay (which loads its own 90-day window), and some must be available so
// the comparison is not vacuous.
func TestRunningStatisticsSharedReplayMatchesPerRunReplay(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	payload := stackPacePayload(t)
	var runs []stackDayRun
	payloads := map[string]func(*fixture, string, time.Time) []byte{}
	for i, day := range []int{-13, -10, -7, -4, -2, -1} {
		id := fmt.Sprintf("f62f735b-fb16-43f9-b415-7a7041bca1%02d", i)
		runs = append(runs, stackDayRun{id: id, day: day, version: "11.0", hr: steadyHR})
		payloads[id] = payload
	}
	today, _ := runStackDay(t, f, runs, stackDayOptions{payloads: payloads})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	// Only today is released: every past run is replayed by the read, from
	// one shared history load.
	loads := postgres.PaceSharedLoadCount()
	items, err := f.s.RunningStatisticsWorkouts(ctx, f.p, today.AddDate(0, 0, -14), today)
	if err != nil || len(items) != len(runs) {
		t.Fatalf("statistics: %d items, err=%v", len(items), err)
	}
	if n := postgres.PaceSharedLoadCount() - loads; n != 1 {
		t.Fatalf("statistics made %d shared history loads, want 1", n)
	}
	available := 0
	for _, item := range items {
		live, err := f.s.WorkoutPaceAnalysis(ctx, f.p, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		var want []workoutdetail.ZoneExposure
		if z := live.PaceAnalysis.FiveZoneReview; z != nil && z.Summary != nil && z.Summary.PaceZoneStatus == "available" {
			want = z.Summary.PaceExposure
			available++
		}
		if len(item.PaceZones) != len(want) {
			t.Fatalf("%s: statistics has %d zones, live replay %d", item.ID, len(item.PaceZones), len(want))
		}
		for i, zone := range item.PaceZones {
			if zone.Zone != want[i].Zone || zone.DistanceMeters != want[i].DistanceMeters {
				t.Fatalf("%s: zone %d differs from the live replay: %+v vs %+v", item.ID, i, zone, want[i])
			}
		}
	}
	if available < 2 {
		t.Fatalf("only %d runs have available five-zone reviews; the comparison is vacuous", available)
	}
}
