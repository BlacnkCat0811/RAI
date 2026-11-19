//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"rai/server/internal/hrref"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	tl "rai/server/internal/trainingload"
)

// A Workout older than today's 186-day window gets its own load from the
// release of its own day, evaluated with the first HRmax setting (estimated);
// a Workout older than the recomputed history is reported outside the window
// instead of pending; saving the first HRmax setting invalidates history.
func TestHistoryWorkoutLoadAndFirstHRMaxBackfill(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	recent, old, ancient := syncing.NewID(), syncing.NewID(), syncing.NewID()
	today, _ := runStackDay(t, f, []stackDayRun{
		{id: recent, day: -3, version: "11.0", hr: steadyHR},
		{id: old, day: -250, version: "11.0", hr: steadyHR},
		{id: ancient, day: -400, version: "11.0", hr: steadyHR},
	}, stackDayOptions{dailyRHRDays: 280}) // resting HR comes from the daily baseline; only HRmax is backfilled
	stack := modelmanifest.StackID()
	// Product readers serve the active channel.
	if _, err := f.s.Pool.Exec(ctx, `INSERT INTO analysis_model_channels SELECT (jsonb_populate_record(NULL::analysis_model_channels,to_jsonb(c)||'{"channel":"active"}')).* FROM analysis_model_channels c WHERE c.dataset_id=$1 AND c.channel='candidate' ON CONFLICT(dataset_id,channel) DO NOTHING`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	load := func(id string) *tl.Result {
		t.Helper()
		var b []byte
		err := f.s.Pool.QueryRow(ctx, `SELECT load FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`, f.p.DatasetID, stack, id).Scan(&b)
		if err != nil || b == nil {
			return nil
		}
		var r tl.Result
		if json.Unmarshal(b, &r) != nil {
			t.Fatal("invalid load")
		}
		return &r
	}
	status := func() map[string]string {
		t.Helper()
		page, err := f.s.ProductWorkouts(ctx, f.p, "", 50, "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, w := range page.Items {
			out[w.ID] = w.AnalysisStatus
		}
		return out
	}
	if load(recent) == nil || load(old) != nil {
		t.Fatal("today's release must record only its own window")
	}
	if s := status(); s[recent] != "published" || s[old] != "pending" || s[ancient] != "outside_analysis_window" {
		t.Fatalf("statuses before history: %v", s)
	}

	// The old Workout's own day release records its load. The only setting
	// is effective 90 days ago, after this run: it is evaluated as estimated.
	oldDay := today.AddDate(0, 0, -250).Format(time.DateOnly)
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, oldDay); err != nil {
		t.Fatal(err)
	}
	if processStackJobs(t, f) == 0 {
		t.Fatal("historical day release did not run")
	}
	r := load(old)
	if r == nil || r.Load == nil || r.Quality != "estimated" || !slices.Contains(r.ReasonCodes, hrref.ReasonHRMaxBackfilled) {
		t.Fatalf("old Workout load: %+v", r)
	}
	if s := status(); s[old] != "published" || s[ancient] != "outside_analysis_window" {
		t.Fatalf("statuses after history: %v", s)
	}
	detail, err := f.s.WorkoutDetail(ctx, f.p, old)
	if err != nil || detail.TrainingLoad == nil {
		t.Fatal("detail does not serve the historical load", err)
	}

	// Saving the first v3 HRmax setting (effective today, as the App does)
	// invalidates the recomputed history; a later setting does not.
	scope := modelmanifest.DayScope(stack, oldDay)
	generation := func() (int64, int64) {
		t.Helper()
		var g, clean int64
		if err := f.s.Pool.QueryRow(ctx, `SELECT generation,clean_generation FROM dirty_scopes WHERE dataset_id=$1 AND scope_key=$2`, f.p.DatasetID, scope).Scan(&g, &clean); err != nil {
			t.Fatal(err)
		}
		return g, clean
	}
	if g, clean := generation(); g != clean {
		t.Fatal("historical day not clean after its release")
	}
	setting := func(from time.Time, value float64) string {
		t.Helper()
		id := syncing.NewID()
		_, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: id, SchemaVersion: modelinput.SchemaHRReferenceV3, Kind: "hr_reference",
			SubjectKey: "athlete", EffectiveFrom: from.Format(time.RFC3339), Provenance: "synthetic integration",
			Payload: modelinput.Payload{"maxHR": map[string]any{"value": value, "basis": "user_setting", "method": "user_entered", "unit": "bpm"}}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	firstID := setting(today, 192)
	first, clean := generation()
	if first == clean {
		t.Fatal("first HRmax setting did not invalidate history")
	}
	setting(today.AddDate(0, 0, 1), 193)
	if again, _ := generation(); again != first {
		t.Fatal("a later HRmax setting invalidated history again")
	}
	// Revoking the earliest setting changes what earlier Workouts use.
	if _, err := f.s.RevokeModelInput(ctx, f.p, firstID, "synthetic undo"); err != nil {
		t.Fatal(err)
	}
	if revoked, _ := generation(); revoked == first {
		t.Fatal("revoking the first HRmax setting did not invalidate history")
	}
}

func TestHistoryCrossMidnightFinishingDayPublishesLoad(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := syncing.NewID()
	today, _ := runStackDay(t, f, []stackDayRun{{id: id, day: -250, version: "11.0", hr: steadyHR}}, stackDayOptions{
		dailyRHRDays: 280,
		payloads: map[string]func(*fixture, string, time.Time) []byte{
			id: func(f *fixture, id string, start time.Time) []byte {
				return stackRun(t, f, id, start.Add(15*time.Hour+45*time.Minute), "11.0", steadyHR)
			},
		},
	})
	hash, _ := modelmanifest.CurrentHash()
	stack := modelmanifest.StackID()
	setModelChannel(t, f, "active", stack, hash)
	read := func() *float64 {
		d, err := f.s.WorkoutDetail(ctx, f.p, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.TrainingLoad == nil {
			return nil
		}
		return d.TrainingLoad.Load
	}
	var published *float64
	for _, offset := range []int{-250, -249, -250, -249} {
		day := today.AddDate(0, 0, offset).Format(time.DateOnly)
		if _, err := f.s.Pool.Exec(ctx, "SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())", f.p.DatasetID, stack, day); err != nil {
			t.Fatal(err)
		}
		if processStackJobs(t, f) == 0 {
			t.Fatalf("no release for %s", day)
		}
		value := read()
		switch {
		case published != nil && (value == nil || *value != *published):
			t.Fatal("an adjacent release or retry changed the recorded load")
		case offset == -249 && value == nil:
			t.Fatal("finish day did not publish the cross-midnight load")
		case offset == -249:
			published = value
		}
	}
}
