package postgres

import (
	"testing"
	"time"

	"rai/server/internal/hrref"
	rf "rai/server/internal/runfitness"
)

func TestRevokedWorkoutEffortDoesNotRestoreOlderConfirmation(t *testing.T) {
	first := time.Unix(10, 0)
	second := first.Add(time.Minute)
	third := second.Add(time.Minute)
	payload := []byte(`{"workoutID":"example","mode":"maximal_time_trial","userConfirmed":true,"segment":{"startOffsetSeconds":900,"durationSeconds":1800,"protocol":"rai.tt30/1"}}`)
	inputs := []stackInput{
		{ID: "earlier", Kind: "workout_effort", From: first, Known: first, Payload: payload},
		{ID: "latest", Kind: "workout_effort", From: second, Known: second, Payload: payload},
		{ID: "undo", Kind: "revocation", From: third, Known: third, Revokes: "latest"},
	}
	if got := stackEfforts(inputs, second); len(got) != 1 || got[0].ID != "latest" {
		t.Fatalf("expected exactly the most recent confirmation, got %+v", got)
	}
	if got := stackEfforts(inputs, third); len(got) != 0 {
		t.Fatalf("revocation restored an earlier confirmation: %+v", got)
	}
}

// A personal HRmax saved before the run plus a standard automatic resting
// baseline is a complete reference: running fitness keeps the standard HRmax
// sensitivity. Saving it after the run keeps the estimate.
func TestFitnessReferenceProspectiveUserSettingIsNotEstimated(t *testing.T) {
	day0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	saved := day0.Add(8 * time.Hour)
	max := hrref.Setting{Value: 190, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	ev := hrref.Event{ID: "max", From: day0, Known: saved, Provenance: "synthetic", Order: 1, Patch: hrref.Patch{MaxHR: &max}}
	var daily []hrref.DailyRHR
	for k := 1; k <= 20; k++ {
		v := 50.0
		d := day0.AddDate(0, 0, -k)
		daily = append(daily, hrref.DailyRHR{Date: hrref.LocalDate(d), Start: d.UnixMicro(), Value: &v, SourceEpoch: "e", RunID: "r", Hash: "h", Live: true})
	}
	resolve := func(run time.Time) *rf.Reference {
		snap, _, err := hrref.ResolveSettings([]hrref.Event{ev}, hrref.Input{AsOf: day0.Add(24 * time.Hour).UnixMicro(), WorkoutStart: run.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
		if err != nil {
			t.Fatal(err)
		}
		ref, conflict := fitnessReference(snap, false)
		if conflict || ref == nil {
			t.Fatalf("no reference for %v", run)
		}
		return ref
	}
	if ref := resolve(day0.Add(18 * time.Hour)); ref.Estimated || ref.MaxBasis != "measured" {
		t.Fatalf("prospective personal HRmax degraded: %+v", ref)
	}
	if ref := resolve(day0.Add(6 * time.Hour)); !ref.Estimated {
		t.Fatalf("run before the save must stay estimated: %+v", ref)
	}
}
