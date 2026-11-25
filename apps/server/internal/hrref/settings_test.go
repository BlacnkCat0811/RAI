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
	// A measurement taken after the Workout is never presented as measured at
	// that time: it keeps the Workout (no lost load) as a historical
	// assumption, with the real measurement date in the evidence.
	s, c, err := ResolveSettings([]Event{e}, in, "test-stack")
	if err != nil || s.HRMax == nil || c.MaxHR.Status != "estimated" || !contains(c.MaxHR.Reasons, "historical_assumption") ||
		c.MaxHR.MeasuredAt == nil || !c.MaxHR.MeasuredAt.Equal(measured) {
		t.Fatalf("future measurement presented as measured or dropped: err=%v max=%+v", err, c.MaxHR)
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

func TestSettingsProspectiveUserSettingAndSameDayAdoptedPeak(t *testing.T) {
	day0 := time.UnixMicro(base)
	known := day0.Add(8 * time.Hour)
	max := Setting{Value: 192, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	ev := Event{ID: "prospective", From: day0, Known: known, Provenance: "synthetic", Order: 1, Patch: Patch{MaxHR: &max}}
	daily := []DailyRHR{}
	for k := 1; k <= 16; k++ {
		v := 50.0
		daily = append(daily, DailyRHR{Date: LocalDate(day0.AddDate(0, 0, -k)), Start: day0.AddDate(0, 0, -k).UnixMicro(), Value: &v, SourceEpoch: "e", RunID: "r", Hash: "h", Live: true})
	}
	// A Workout after the setting was saved uses the personal HRmax as complete,
	// without falsely claiming a historical assumption or a resting-HR code.
	evening := day0.Add(18 * time.Hour)
	_, e, err := ResolveSettings([]Event{ev}, Input{AsOf: evening.Add(time.Hour).UnixMicro(), WorkoutStart: evening.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || e.MaxHR.Status != "complete" || len(e.MaxHR.Reasons) != 0 || e.MaxHR.MeasuredAt != nil || e.MaxHR.Basis != "user_setting" {
		t.Fatalf("prospective user setting degraded or mislabeled: err=%v max=%+v", err, e.MaxHR)
	}
	// A Workout between the effective day start and the save time is a
	// historical assumption.
	morning := day0.Add(6 * time.Hour)
	_, eMorning, err := ResolveSettings([]Event{ev}, Input{AsOf: evening.UnixMicro(), WorkoutStart: morning.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || eMorning.MaxHR.Status != "estimated" || !contains(eMorning.MaxHR.Reasons, "historical_assumption") {
		t.Fatalf("Workout before the save not marked historical: err=%v max=%+v", err, eMorning.MaxHR)
	}
	// A fixed resting value stays estimated even when saved before the Workout.
	rest := Setting{Value: 50, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	restEv := Event{ID: "rest", From: day0, Known: known, Provenance: "synthetic", Order: 3, Patch: Patch{RestingHR: &RestSetting{Mode: "manual", ManualValue: &rest}}}
	_, eRest, err := ResolveSettings([]Event{ev, restEv}, Input{AsOf: evening.Add(time.Hour).UnixMicro(), WorkoutStart: evening.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || eRest.MaxHR.Status != "complete" || eRest.RestingHR.Status != "estimated" || !contains(eRest.RestingHR.Reasons, "rhr_measurement_date_unknown") {
		t.Fatalf("manual resting value must stay estimated: err=%v max=%+v rest=%+v", err, eRest.MaxHR, eRest.RestingHR)
	}
	// Age-estimated HRmax stays estimated even on prospective runs.
	ageMax := Setting{Value: 192, Basis: "user_setting", Method: "age_estimated", Unit: "bpm"}
	ageEv := Event{ID: "age", From: day0, Known: known, Provenance: "synthetic", Order: 2, Patch: Patch{MaxHR: &ageMax}}
	_, eAge, err := ResolveSettings([]Event{ageEv}, Input{AsOf: evening.Add(time.Hour).UnixMicro(), WorkoutStart: evening.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || eAge.MaxHR.Status != "estimated" {
		t.Fatalf("age_estimated HRmax must stay estimated: err=%v max=%+v", err, eAge.MaxHR)
	}
	// Same-day 06:30 warm-up + 07:30 interval peak adopted at 08:00 with effectiveFrom = day0 00:00:
	// 06:30 keeps an estimated load; 07:30 and 18:00 are complete.
	older := Setting{Value: 185, Basis: "user_setting", Method: "user_entered", Unit: "bpm"}
	oldEv := Event{ID: "old", From: day0.AddDate(0, 0, -30), Known: day0.AddDate(0, 0, -30), Provenance: "synthetic", Order: 1, Patch: Patch{MaxHR: &older}}
	peakAt := day0.Add(7*time.Hour + 30*time.Minute)
	adopted := Setting{Value: 194, Basis: "measured", Method: "wearable_estimate", MeasuredAt: &peakAt, Unit: "bpm"}
	adoptEv := Event{ID: "adopted", From: day0, Known: known, Provenance: "synthetic", Order: 2, Patch: Patch{MaxHR: &adopted}}
	warmup := day0.Add(6*time.Hour + 30*time.Minute)
	sWarm, eWarm, err := ResolveSettings([]Event{oldEv, adoptEv}, Input{AsOf: known.Add(time.Hour).UnixMicro(), WorkoutStart: warmup.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || sWarm.HRMax == nil || sWarm.HRMax.Value != 194 || eWarm.MaxHR.Status != "estimated" || !contains(eWarm.MaxHR.Reasons, "historical_assumption") {
		t.Fatalf("same-day pre-measurement run dropped or marked complete: err=%v max=%+v", err, eWarm.MaxHR)
	}
	sPeak, ePeak, err := ResolveSettings([]Event{oldEv, adoptEv}, Input{AsOf: known.Add(time.Hour).UnixMicro(), WorkoutStart: peakAt.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || sPeak.HRMax == nil || sPeak.HRMax.Value != 194 || ePeak.MaxHR.Status != "complete" || contains(ePeak.MaxHR.Reasons, "historical_assumption") {
		t.Fatalf("adopted peak workout itself not complete: err=%v max=%+v", err, ePeak.MaxHR)
	}
	// One setting is one dose identity: runs before and after the measurement
	// resolve the same HRmax, while the evidence keeps the real measuredAt.
	evening18 := day0.Add(18 * time.Hour)
	sLater, _, err := ResolveSettings([]Event{oldEv, adoptEv}, Input{AsOf: evening18.Add(time.Hour).UnixMicro(), WorkoutStart: evening18.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || sLater.HRMax == nil || Hash(sWarm.HRMax) != Hash(sPeak.HRMax) || Hash(sPeak.HRMax) != Hash(sLater.HRMax) {
		t.Fatalf("one adopted setting split into per-Workout identities: err=%v warm=%+v peak=%+v later=%+v", err, sWarm.HRMax, sPeak.HRMax, sLater.HRMax)
	}
	if eWarm.MaxHR.MeasuredAt == nil || !eWarm.MaxHR.MeasuredAt.Equal(peakAt) || eWarm.MaxHR.AgeDays != nil {
		t.Fatalf("evidence lost the real measurement time or reports an age before it: %+v", eWarm.MaxHR)
	}
	if ePeak.MaxHR.AgeDays == nil || *ePeak.MaxHR.AgeDays != 0 {
		t.Fatalf("adopted peak workout age: %+v", ePeak.MaxHR.AgeDays)
	}
	// A measurement more than a day after the effective start (for example a
	// DST day or an API entry) still keeps the earlier Workout, estimated.
	lateAt := day0.Add(30 * time.Hour)
	lateMax := Setting{Value: 196, Basis: "measured", Method: "wearable_estimate", MeasuredAt: &lateAt, Unit: "bpm"}
	lateEv := Event{ID: "late", From: day0, Known: lateAt.Add(time.Hour), Provenance: "synthetic", Order: 3, Patch: Patch{MaxHR: &lateMax}}
	between := day0.Add(20 * time.Hour)
	sLate, eLate, err := ResolveSettings([]Event{oldEv, lateEv}, Input{AsOf: lateAt.Add(2 * time.Hour).UnixMicro(), WorkoutStart: between.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || sLate.HRMax == nil || sLate.HRMax.Value != 196 || eLate.MaxHR.Status != "estimated" || !contains(eLate.MaxHR.Reasons, "historical_assumption") || contains(eLate.MaxHR.Reasons, "hrmax_missing") {
		t.Fatalf("pre-measurement Workout beyond one day dropped: err=%v max=%+v", err, eLate.MaxHR)
	}
	// More than a day before the measurement: no negative age.
	early := day0.Add(2 * time.Hour)
	_, eEarly, err := ResolveSettings([]Event{oldEv, lateEv}, Input{AsOf: lateAt.Add(2 * time.Hour).UnixMicro(), WorkoutStart: early.UnixMicro(), SourceEpoch: "e", DailyRHR: daily}, "test")
	if err != nil || eEarly.MaxHR.Value == nil || eEarly.MaxHR.AgeDays != nil {
		t.Fatalf("Workout >24 h before the measurement: err=%v max=%+v age=%v", err, eEarly.MaxHR, eEarly.MaxHR.AgeDays)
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
