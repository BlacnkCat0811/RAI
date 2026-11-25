package httpapi

import (
	"bytes"
	"encoding/json"
	"testing"

	"rai/server/internal/athletemodel"
	"rai/server/internal/training"
)

func watchTestEffective() training.Effective {
	pace := 300.0
	return training.Effective{PlanID: "plan", Base: training.Base{AsOf: "2026-11-25", Sessions: []training.Session{{
		ID: training.StableID("plan", 1), Slot: 1, Date: "2026-11-25", Type: "TEMPO", Origin: "generated", Status: "scheduled",
		DurationS: 3300, Effort: 7, PaceSPerKM: &pace, Focus: "threshold", Reasons: []string{},
		Steps: []training.Step{{Kind: "warmup", DurationS: 600, Effort: 2}, {Kind: "repeat", DurationS: 480, Effort: 7, Repeats: 3, RecoveryS: 120}, {Kind: "cooldown", DurationS: 600, Effort: 2}},
	}}}}
}

func TestTrainingWatchDecorationOnlyOnCurrentPlanResponses(t *testing.T) {
	eff := watchTestEffective()
	decorated := func(out any) bool {
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(b, []byte(`"watchWorkout"`))
	}
	plan := training.Plan{ID: "plan", Effective: &eff}
	for name, out := range map[string]any{
		"plan":            decorateCurrentTraining(plan),
		"effective value": decorateCurrentTraining(eff),
		"effective ptr":   decorateCurrentTraining(&eff),
	} {
		if !decorated(out) {
			t.Fatalf("%s response lacks watchWorkout", name)
		}
	}
	if decorated(eff) || decorated(plan) {
		t.Fatal("decoration changed the store's value")
	}
	// Version, audit and history reads keep the stored projection.
	for name, out := range map[string]any{
		"audit":   decorateCurrentTraining(training.Audit{Effective: eff}),
		"history": decorateCurrentTraining(training.LegacyHistory{Versions: []training.Effective{eff}}),
	} {
		if decorated(out) {
			t.Fatalf("%s response must not carry watchWorkout", name)
		}
	}
	if out := decorateCurrentTraining((*training.Effective)(nil)); out.(*training.Effective) != nil {
		t.Fatal("nil Effective")
	}
	if out := decorateCurrentTraining(training.Plan{ID: "pending"}); out.(training.Plan).Effective != nil {
		t.Fatal("pending plan")
	}
}

// The training projection is a superset of the field-test guide's watch
// workout: the App decodes both with one model. The training package cannot
// import athletemodel, so the two structs are tied together here.
func TestTrainingWatchWorkoutIsSupersetOfFieldTestWorkout(t *testing.T) {
	eff := watchTestEffective()
	training.DecorateEffectiveWatchWorkouts(&eff)
	ww := eff.Sessions[0].WatchWorkout
	if ww == nil {
		t.Fatal("no projection")
	}
	b, err := json.Marshal(ww)
	if err != nil {
		t.Fatal(err)
	}
	// Strip the training-only fields; the rest must decode strictly into the
	// field-test structure and round-trip unchanged.
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "planID")
	delete(m, "completion")
	stripStep := func(v any) {
		if st, ok := v.(map[string]any); ok {
			delete(st, "displayName")
			delete(st, "heartRateRange")
		}
	}
	stripStep(m["warmup"])
	stripStep(m["cooldown"])
	for _, blk := range m["blocks"].([]any) {
		for _, st := range blk.(map[string]any)["steps"].([]any) {
			stripStep(st)
		}
	}
	core, _ := json.Marshal(m)
	dec := json.NewDecoder(bytes.NewReader(core))
	dec.DisallowUnknownFields()
	var fw athletemodel.WatchWorkout
	if err := dec.Decode(&fw); err != nil {
		t.Fatalf("training projection is not a superset: %v", err)
	}
	back, _ := json.Marshal(fw)
	var a, z any
	_ = json.Unmarshal(core, &a)
	_ = json.Unmarshal(back, &z)
	ab, _ := json.Marshal(a)
	zb, _ := json.Marshal(z)
	if !bytes.Equal(ab, zb) {
		t.Fatalf("field-test round trip differs:\n%s\n%s", ab, zb)
	}
	// And every field-test workout decodes strictly as a training projection.
	dec = json.NewDecoder(bytes.NewReader(back))
	dec.DisallowUnknownFields()
	var tw training.WatchWorkout
	if err := dec.Decode(&tw); err != nil {
		t.Fatalf("field-test workout does not decode as training projection: %v", err)
	}
}
