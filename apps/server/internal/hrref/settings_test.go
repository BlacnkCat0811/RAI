package hrref

import (
	"testing"
	"time"
)

func TestSettingsSeparateDatesAndStableHistoricalIdentity(t *testing.T) {
	target := time.UnixMicro(base)
	measured := target.Add(24 * time.Hour)
	known := measured.Add(time.Hour)
	max := Setting{Value: 190, Basis: "user_setting", Method: "user_entered", MeasuredAt: &measured, Unit: "bpm"}
	rest := Setting{Value: 50, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	e := Event{ID: "test", From: target.Add(-time.Hour), Known: known, Provenance: "synthetic", Order: 1, Patch: Patch{MaxHR: &max, RestingHR: &RestSetting{Mode: "manual", ManualValue: &rest}}}
	in := Input{AsOf: known.UnixMicro(), WorkoutStart: base, SourceEpoch: "e"}
	s, a, err := ResolveSettings([]Event{e}, in, "test-stack")
	if err != nil || s.HRMax == nil || s.RestingHR == nil || a.MaxHR.Status != "estimated" || a.RestingHR.MeasuredAt != nil {
		t.Fatalf("settings resolution: %v", err)
	}
	in.AsOf += 300 * day
	_, b, err := ResolveSettings([]Event{e}, in, "test-stack")
	if err != nil || a.InputHash != b.InputHash {
		t.Fatal("audit time changed reference identity")
	}
	max.Basis = "measured"
	e.Patch.MaxHR = &max
	s, _, err = ResolveSettings([]Event{e}, in, "test-stack")
	if err != nil || s.HRMax != nil {
		t.Fatal("future measurement used for historical workout")
	}
}
func TestSettingsClearingAndIndependentComponents(t *testing.T) {
	at := time.UnixMicro(base)
	max := &Setting{Value: 190, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	rest := &Setting{Value: 50, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	xs := []Event{{ID: "original", Order: 1, From: at.Add(-24 * time.Hour), Known: at, Patch: Patch{MaxHR: max, RestingHR: &RestSetting{Mode: "manual", ManualValue: rest}}}, {ID: "clear", Order: 2, From: at, Known: at, Patch: Patch{RestingHR: &RestSetting{Mode: "automatic"}}}}
	saved := Saved(xs, at, at)
	if saved.MaxHR == nil || saved.RestingHR == nil || saved.RestingHR.ManualValue != nil || saved.RestingHR.Mode != "automatic" {
		t.Fatal("clear revived old setting or erased max")
	}
}

func TestSettingsTiedLegacyConflictFailsClosed(t *testing.T) {
	at := time.UnixMicro(base)
	a := Setting{Value: 190, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	b := a
	b.Value = 195
	events := []Event{{ID: "a", From: at, Known: at, Provenance: "synthetic", Patch: Patch{MaxHR: &a}}, {ID: "b", From: at, Known: at, Provenance: "synthetic", Patch: Patch{MaxHR: &b}}}
	_, e, err := ResolveSettings(events, Input{AsOf: base, WorkoutStart: base, SourceEpoch: "e"}, "test")
	if err != ErrConflict || e.MaxHR.Value != nil || e.MaxHR.Status != "unavailable" {
		t.Fatal("conflict silently selected a value")
	}
}

func TestSettingsFirstHRMaxCoversEarlierWorkouts(t *testing.T) {
	saved := time.UnixMicro(base)
	max := Setting{Value: 190, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	first := Event{ID: "first", From: saved, Known: saved, Provenance: "synthetic", Order: 1, Patch: Patch{MaxHR: &max}}
	earlier := saved.Add(-200 * 24 * time.Hour)
	in := Input{AsOf: saved.Add(time.Hour).UnixMicro(), WorkoutStart: earlier.UnixMicro(), SourceEpoch: "e"}
	s, e, err := ResolveSettings([]Event{first}, in, "test-stack")
	if err != nil || s.HRMax == nil || s.HRMax.Value != 190 || e.MaxHR.Status != "estimated" || !contains(e.MaxHR.Reasons, ReasonHRMaxBackfilled) {
		t.Fatalf("first HRmax did not cover an earlier Workout: %v %+v", err, e.MaxHR)
	}
	if e.MaxHR.EffectiveFrom == nil || !e.MaxHR.EffectiveFrom.Equal(saved) {
		t.Fatal("evidence must keep the setting's real effective date")
	}
	// A later Workout uses the setting normally, without the backfill reason.
	in.WorkoutStart = saved.Add(time.Minute).UnixMicro()
	_, e, err = ResolveSettings([]Event{first}, in, "test-stack")
	if err != nil || e.MaxHR.Value == nil || contains(e.MaxHR.Reasons, ReasonHRMaxBackfilled) {
		t.Fatal("Workout after the setting marked as backfilled")
	}
	// Two settings: the earliest one covers earlier Workouts, never the newer one.
	newer := max
	newer.Value = 185
	second := Event{ID: "second", From: saved.Add(30 * 24 * time.Hour), Known: saved.Add(30 * 24 * time.Hour), Provenance: "synthetic", Order: 2, Patch: Patch{MaxHR: &newer}}
	in.AsOf, in.WorkoutStart = second.Known.Add(time.Hour).UnixMicro(), earlier.UnixMicro()
	s, _, err = ResolveSettings([]Event{second, first}, in, "test-stack")
	if err != nil || s.HRMax == nil || s.HRMax.Value != 190 {
		t.Fatal("backfill did not use the earliest setting")
	}
	// A setting not yet known at the evaluation instant is never used.
	in.AsOf = saved.Add(-time.Hour).UnixMicro()
	if s, _, _ = ResolveSettings([]Event{first}, in, "test-stack"); s.HRMax != nil {
		t.Fatal("unknown setting used")
	}
}

func TestSettingsFirstHRMaxDoesNotFillExplicitGap(t *testing.T) {
	at := time.UnixMicro(base)
	max := Setting{Value: 190, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	through := at.Add(10 * 24 * time.Hour)
	ended := Event{ID: "ended", From: at, Known: at, Through: &through, Provenance: "synthetic", Order: 1, Patch: Patch{MaxHR: &max}}
	later := Event{ID: "later", From: at.Add(40 * 24 * time.Hour), Known: at.Add(40 * 24 * time.Hour), Provenance: "synthetic", Order: 2, Patch: Patch{MaxHR: &max}}
	gap := at.Add(20 * 24 * time.Hour)
	s, e, err := ResolveSettings([]Event{ended, later}, Input{AsOf: later.Known.Add(time.Hour).UnixMicro(), WorkoutStart: gap.UnixMicro(), SourceEpoch: "e"}, "test")
	if err != nil || s.HRMax != nil || e.MaxHR.Value != nil {
		t.Fatal("a gap between settings was filled")
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
