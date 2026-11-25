//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

// The read-time raw snapshot is loaded once per input state: reopening the
// detail and replaying the pace review reuse it with the same result, and a new
// model input (which source selection may read) loads it again.
func TestRawReadCacheReusesSnapshotUntilInputsChange(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	target := syncing.NewID()
	runStackDay(t, f, []stackDayRun{{id: syncing.NewID(), day: -6, version: "11.0", hr: steadyHR}, {id: target, day: -1, version: "11.0", hr: steadyHR}},
		stackDayOptions{payloads: map[string]func(*fixture, string, time.Time) []byte{target: stackPacePayload(t)}})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	// A change before the run ended leaves no usable published review.
	var start time.Time
	if err := f.s.Pool.QueryRow(ctx, `SELECT event_start FROM workouts WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, target).Scan(&start); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_model_stack_invalidate($1,$2,$2,NULL)`, f.p.DatasetID, start); err != nil {
		t.Fatal(err)
	}
	replay := func() string {
		t.Helper()
		v, err := f.s.WorkoutPaceAnalysis(ctx, f.p, target)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	detail := func() string {
		t.Helper()
		v, err := f.s.WorkoutDetail(ctx, f.p, target)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	postgres.ResetRawReadCache()
	postgres.ResetWorkoutDetailCache()
	loads := postgres.RawReadCacheLoads()
	firstReplay, firstDetail := replay(), detail()
	first := postgres.RawReadCacheLoads() - loads
	if first < 1 {
		t.Fatal("the replay did not read the raw snapshot")
	}
	// The pace replay and the detail page read the same snapshot under the
	// active stack, so the second one reuses the first load.
	if first != 1 {
		t.Fatalf("detail and pace replay loaded the snapshot %d times", first)
	}
	if replay() != firstReplay || detail() != firstDetail {
		t.Fatal("cached snapshot changed the result")
	}
	if n := postgres.RawReadCacheLoads() - loads; n != first {
		t.Fatalf("reopening loaded again (%d loads after %d)", n, first)
	}

	measured := time.Now().AddDate(0, 0, -30).UTC().Format(time.RFC3339)
	if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: syncing.NewID(), Kind: "hr_reference", SubjectKey: "athlete", EffectiveFrom: measured,
		Provenance: "synthetic integration reference", Payload: modelinput.Payload{"maxHR": 191.0, "restingHR": 51.0, "measuredAt": measured,
			"restingMeasuredAt": measured, "method": "user_entered", "unit": "bpm"}}); err != nil {
		t.Fatal(err)
	}
	afterInput := replay()
	if n := postgres.RawReadCacheLoads() - loads; n <= first {
		t.Fatalf("a new model input did not reload the snapshot (%d loads)", n)
	}
	postgres.ResetRawReadCache()
	if cold := replay(); cold != afterInput {
		t.Fatalf("cached replay differs from a cold one:\n%s\n%s", afterInput, cold)
	}
}
