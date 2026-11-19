package workoutdetail

import (
	"math"
	"testing"

	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

func testFiveZoneProfile(vT float64) rf.PaceProfile {
	st := rf.State{
		Date:            "2026-05-01",
		Status:          "established",
		Freshness:       "fresh",
		LatestDailyDay:  "2026-05-01",
		DailyValidUntil: "2026-06-11",
		Params:          rf.Params{VT: Ptr(vT)},
		Dimensions:      rf.Dimensions{Threshold: rf.Dimension{Status: "supported", Basis: "race_or_test"}},
	}
	return rf.DeriveFiveZoneProfile(st, "2026-05-01")
}

func speedSnapshot(durationSec, activeSec int64, speeds []wf.Quantity, events []wf.Event) wf.RawWorkoutSnapshot {
	src := wf.NewSource("com.apple.health", "apple_watch", []byte(`{"productType":"Watch7,1"}`))
	qs := make([]wf.Quantity, len(speeds))
	for i, q := range speeds {
		q.Type = wf.Speed
		q.Unit = "m/s"
		if q.Source == "" {
			q.Source = src.Epoch
		}
		if q.Fact.State == "" {
			q.Fact = wf.FactRef{State: wf.Present}
		}
		qs[i] = q
	}
	return wf.RawWorkoutSnapshot{
		WorkoutID:          "00000000-0000-4000-8000-000000000001",
		WorkoutSourceEpoch: src.Epoch,
		Start:              0,
		End:                durationSec * 1_000_000,
		DurationUs:         activeSec * 1_000_000,
		Policy:             wf.DefaultPolicy(),
		Provenance:         []wf.Source{src},
		Events:             events,
		Quantities:         qs,
	}
}

func TestBuildFiveZonePaceBoundariesAndEquality(t *testing.T) {
	vT := 1000.0 / 255.0 // 4:15/km
	profile := testFiveZoneProfile(vT)
	if profile.Status != rf.FiveZoneStatusAvailable {
		t.Fatalf("profile=%+v", profile)
	}
	cuts := profile.CutSpeedsMPS // [0.76*vT, 0.88*vT, 0.95*vT, 1.03*vT]

	checkZone := func(name string, speed float64, wantIdx int) {
		t.Helper()
		raw := speedSnapshot(20, 20, []wf.Quantity{
			{Start: 0, End: 10_000_000, Value: speed, Support: wf.IntervalObservation},
			{Start: 10_000_000, End: 20_000_000, Value: speed, Support: wf.IntervalObservation},
		}, nil)
		res := BuildFiveZonePace(raw, profile, "2026-05-01")
		if res.Status != PaceZonesAvailable || res.PolicyVersion != PaceZonePolicyV4 {
			t.Fatalf("%s: status=%s policy=%s", name, res.Status, res.PolicyVersion)
		}
		if len(res.Bands) != 5 || len(res.Exposure) != 5 {
			t.Fatalf("%s: bands=%d exp=%d", name, len(res.Bands), len(res.Exposure))
		}
		for i, exp := range res.Exposure {
			if i == wantIdx {
				if exp.DurationSeconds != 20 || exp.Fraction != 1 {
					t.Fatalf("%s: want all 20s in Z%d, got %+v", name, wantIdx+1, res.Exposure)
				}
			} else if exp.DurationSeconds != 0 || exp.Fraction != 0 {
				t.Fatalf("%s: unexpected exposure in Z%d: %+v", name, i+1, res.Exposure)
			}
		}
	}

	// Test strictly below, exact equality (enters faster zone), and strictly above each cutpoint.
	for i, c := range cuts {
		checkZone("below_cut", c-1e-4, i)
		checkZone("equal_cut", c, i+1)
		checkZone("above_cut", c+1e-4, i+1)
	}
	// Very fast sprint enters Z5 even without any v90s anchor.
	checkZone("sprint_no_v90s", 5.8, 4)
	// Valid slow jog enters Z1.
	checkZone("slow_jog_z1", 1.8, 0)
}

func TestBuildFiveZonePaceRampConservationPausesAndGaps(t *testing.T) {
	vT := 1000.0 / 255.0
	profile := testFiveZoneProfile(vT)
	// 0..10s: linear ramp from 2.5 m/s (Z1) to 4.5 m/s (Z5) -> crosses all 4 cuts!
	// 10..20s: explicit pause (deducted from analyzable denominator)
	// 20..30s: missing speed samples (unclassified, NOT Z1)
	// 30..40s: stationary speed 0 m/s (unclassified, NOT Z1)
	// 40..50s: constant 3.8 m/s (Z4)
	raw := speedSnapshot(50, 40, []wf.Quantity{
		{Start: 0, End: 0, Value: 2.5, Support: wf.InstantPoint},
		{Start: 10_000_000, End: 10_000_000, Value: 4.5, Support: wf.InstantPoint},
		{Start: 30_000_000, End: 40_000_000, Value: 0, Support: wf.IntervalObservation},
		{Start: 40_000_000, End: 50_000_000, Value: 3.8, Support: wf.IntervalObservation},
	}, []wf.Event{
		{Type: 1, Start: 10_000_000, End: 10_000_000}, // pause
		{Type: 2, Start: 20_000_000, End: 20_000_000}, // resume
	})

	ps := BuildPaceSignal(raw)
	if math.Abs(ps.AnalyzableSeconds-40) > 1e-9 {
		t.Fatalf("analyzable=%v want 40", ps.AnalyzableSeconds)
	}

	// Verify exact unrounded duration and distance conservation against supported spans.
	cuts, ok := fiveZoneBoundaries(profile)
	if !ok {
		t.Fatal("invalid cuts")
	}
	bands := make([]PaceZoneBand, 5)
	for i, z := range profile.Zones {
		bands[i] = PaceZoneBand{Zone: z.Zone, Label: z.Label, Support: z.Support}
	}
	cls := classifyZoneSpans(ps.Signal, cuts, bands, false)
	var spanDur, spanDist float64
	for _, s := range ps.Signal.Spans {
		dt := float64(s.End-s.Start) / 1e6
		vMid := (s.V0 + s.V1) / 2
		if vMid > 0 {
			spanDur += dt
			spanDist += vMid * dt
		}
	}
	if math.Abs(spanDur-20) > 1e-9 {
		t.Fatalf("expected 20s supported speed (10s ramp + 10s steady, excluding pause/gap/stationary), got %v", spanDur)
	}
	var sumDur, sumDist float64
	for i := range 5 {
		sumDur += cls.durations[i]
		sumDist += cls.distances[i]
	}
	if math.Abs(sumDur-spanDur) > 1e-9 || math.Abs(sumDist-spanDist) > 1e-9 {
		t.Fatalf("conservation mismatch dur=(%v vs %v) dist=(%v vs %v)", sumDur, spanDur, sumDist, spanDist)
	}

	res := BuildFiveZonePaceFromSignal(ps, profile, "2026-05-01")
	if res.Status != PaceZonesAvailable {
		t.Fatalf("status=%s", res.Status)
	}
	if math.Abs(res.ClassifiedSeconds-spanDur) > 1e-9 {
		t.Fatalf("classified=%v want %v", res.ClassifiedSeconds, spanDur)
	}
	// Coverage is classified (20s) / analyzable (40s active) = 0.5.
	wantCov := round(clamp(spanDur/40.0, 0, 1), 4)
	if res.Coverage != wantCov {
		t.Fatalf("coverage=%v want %v", res.Coverage, wantCov)
	}
}

func TestBuildFiveZonePaceDegradedStatesAndSharedSignal(t *testing.T) {
	vT := 1000.0 / 255.0
	profile := testFiveZoneProfile(vT)

	t.Run("valid ref with no speed preserves 5 bands and speed_unavailable", func(t *testing.T) {
		raw := speedSnapshot(600, 600, nil, nil)
		res := BuildFiveZonePace(raw, profile, "2026-05-01")
		if res.Status != PaceZonesSpeedUnavailable || len(res.Bands) != 5 || len(res.Exposure) != 0 {
			t.Fatalf("got status=%s bands=%d exp=%d", res.Status, len(res.Bands), len(res.Exposure))
		}
		if res.Bands[0].SlowPaceSecondsPerKm != nil || res.Bands[4].FastPaceSecondsPerKm != nil {
			t.Fatalf("open ends must be nil: %+v", res.Bands)
		}
	})

	t.Run("unavailable profile returns matching status and empty bands", func(t *testing.T) {
		raw := speedSnapshot(60, 60, []wf.Quantity{{Start: 0, End: 60_000_000, Value: 3.5, Support: wf.IntervalObservation}}, nil)
		for _, status := range []string{rf.FiveZoneStatusProfileExpired, rf.FiveZoneStatusZoneAnchorConflict, rf.FiveZoneStatusEvidenceInsufficient} {
			p := rf.PaceProfile{PolicyVersion: PaceZonePolicyV4, Status: status, ReasonCodes: []string{"test_reason"}, Zones: []rf.PaceProfileZone{}}
			res := BuildFiveZonePace(raw, p, "")
			if res.Status != status || len(res.Bands) != 0 || len(res.Exposure) != 0 {
				t.Fatalf("status=%s got %+v", status, res)
			}
		}
	})

	t.Run("ambiguous timing returns timing_unavailable", func(t *testing.T) {
		raw := speedSnapshot(60, 10, []wf.Quantity{{Start: 0, End: 60_000_000, Value: 3.5, Support: wf.IntervalObservation}}, nil)
		res := BuildFiveZonePace(raw, profile, "2026-05-01")
		if res.Status != "timing_unavailable" || len(res.Bands) != 0 || len(res.Exposure) != 0 {
			t.Fatalf("ambiguous timing got %+v", res)
		}
	})

	t.Run("shared PaceSignal builds once across absolute, six-zone and five-zone", func(t *testing.T) {
		raw := speedSnapshot(60, 60, []wf.Quantity{{Start: 0, End: 60_000_000, Value: 3.5, Support: wf.IntervalObservation}}, nil)
		before := PaceSignalBuildCount()
		ps := BuildPaceSignal(raw)
		_ = BuildAbsolutePaceFromSignal(ps)
		_ = BuildSupportedPaceZonesFromSignal(ps, nil)
		_ = BuildFiveZonePaceFromSignal(ps, profile, "2026-05-01")
		if got := PaceSignalBuildCount() - before; got != 1 {
			t.Fatalf("expected 1 BuildPaceSignal call, got %d", got)
		}
	})
}
