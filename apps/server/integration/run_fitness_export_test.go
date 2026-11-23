//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

// The backtest export must hand the offline replay exactly the inputs the day
// stack used: replaying today's state from the export reproduces the
// published running-fitness state, and Workouts the stack cannot score are
// counted, not exported.
func TestRunFitnessExportReproducesPublishedState(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	corrupt := syncing.NewID()
	runs := []stackDayRun{
		{id: syncing.NewID(), day: -9, version: "11.0", hr: steadyHR},
		{id: syncing.NewID(), day: -6, version: "11.0", hr: steadyHR},
		{id: corrupt, day: -4, version: "11.0", hr: steadyHR},
		{id: syncing.NewID(), day: -2, version: "11.0", hr: steadyHR},
	}
	payloads := map[string]func(*fixture, string, time.Time) []byte{}
	for _, r := range runs {
		payloads[r.id] = stackPacePayload(t)
	}
	today, read := runStackDay(t, f, runs, stackDayOptions{corrupt: corrupt, payloads: payloads})
	var published rf.State
	read("running_fitness", &published)
	if published.Params.A == nil {
		t.Fatalf("synthetic day published no running fitness: %+v", published.Reasons)
	}

	from := today.AddDate(0, 0, -30).Format(time.DateOnly)
	through := today.Format(time.DateOnly)
	export, err := f.s.ExportRunFitness(ctx, f.p.DatasetID, modelmanifest.StackID(), from, through, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if export.Schema != postgres.RunFitnessExportSchema || export.PolicyHash != rf.ConfigHash() || export.Timezone != "Asia/Shanghai" || export.LatestSource == "" {
		t.Fatalf("export header %+v", export)
	}
	if len(export.Workouts) != 3 || export.Excluded["workout_failure"] != 1 {
		t.Fatalf("exported %d workouts, excluded %v", len(export.Workouts), export.Excluded)
	}
	var obs []rf.SingleResult
	for _, w := range export.Workouts {
		if w.ID == corrupt || w.Features == nil || w.Reference == nil || w.SourceEpoch != export.LatestSource {
			t.Fatalf("exported row %+v", w)
		}
		if w.Day > published.Date || w.End > published.AsOf {
			continue
		}
		obs = append(obs, rf.Single(w.SingleInput()))
	}
	replayed := rf.CalculateState(rf.StateInput{DatasetID: published.DatasetID, Date: published.Date, AsOf: published.AsOf, View: "revised", Observations: obs})
	same := func(a, b any) bool {
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return string(x) == string(y)
	}
	if !same(replayed.Params, published.Params) || !same(replayed.Overall, published.Overall) || replayed.Status != published.Status || !same(replayed.Evidence, published.Evidence) {
		t.Fatalf("replay differs from publication\nreplayed  %+v %+v %s\npublished %+v %+v %s", replayed.Params, replayed.Overall, replayed.Status,
			published.Params, published.Overall, published.Status)
	}

	// Without cached per-Workout rows the export computes features itself
	// (the path a never-published Workout takes) and must get the same input.
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM model_workout_results WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM workout_feature_cache WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	cold, err := f.s.ExportRunFitness(ctx, f.p.DatasetID, modelmanifest.StackID(), from, through, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(cold.Workouts) != len(export.Workouts) || cold.Excluded["workout_failure"] != 1 {
		t.Fatalf("cold export %d workouts, excluded %v", len(cold.Workouts), cold.Excluded)
	}
	for i := range cold.Workouts {
		if !same(cold.Workouts[i].SingleInput(), export.Workouts[i].SingleInput()) {
			t.Fatalf("cold export differs for %s", cold.Workouts[i].ID)
		}
	}

	if _, err := f.s.ExportRunFitness(ctx, f.p.DatasetID, modelmanifest.StackID(), through, from, time.Now().UTC()); err != postgres.ErrRunFitnessExportRange {
		t.Fatalf("reversed range: %v", err)
	}
	if _, err := f.s.ExportRunFitness(ctx, syncing.NewID(), modelmanifest.StackID(), from, through, time.Now().UTC()); err != postgres.ErrRunFitnessExportDataset {
		t.Fatalf("unknown dataset: %v", err)
	}
}
