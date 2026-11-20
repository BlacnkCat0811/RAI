package runfitness

import (
	"math"
	"slices"
	"testing"
	"time"

	wf "rai/server/internal/workoutfeatures"
)

// ttWorkout is a synthetic field test: 180 s steady windows from the start,
// warm-up at 2.8 m/s, main segment at main m/s, cool-down at 2.5 m/s. gap
// removes the steady windows of the given main-segment minutes (a stop).
func ttWorkout(warmup, mainSecs, cooldown float64, main func(i int) float64, gap [2]float64) SingleInput {
	total := warmup + mainSecs + cooldown
	d, _ := time.Parse(time.DateOnly, "2026-11-01")
	start := d.Add(7 * time.Hour)
	f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: bptr(false), TemperatureC: f64(15), Humidity: f64(.5),
		Elapsed: total, RunningSeconds: total, Segments: []wf.RunFitnessSegment{}}
	dist := 0.0
	for i := 0; float64(i+1)*180 <= total; i++ {
		at := float64(i) * 180
		v := 2.8
		switch {
		case at >= warmup && at+180 <= warmup+mainSecs:
			v = main(int((at - warmup) / 180))
			if at-warmup >= gap[0]*60 && at-warmup < gap[1]*60 {
				continue
			}
		case at >= warmup+mainSecs:
			v = 2.5
		}
		dist += v * 180
		f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: start.Add(time.Duration(at) * time.Second).UnixMicro(),
			End: start.Add(time.Duration(at+180) * time.Second).UnixMicro(), Seconds: 180, RunningAt: at, Speed: v, FlatSpeed: f64(v), Grade: f64(0), MaxAbsGrade: f64(0),
			HR: 165, SpeedCV: .02, MinSpeed: v * .97, Coverage: 1, GradeSupport: 1, SpeedEpoch: "watch", HREpoch: "watch"})
	}
	f.DistanceM = f64(dist)
	return SingleInput{WorkoutID: "tt", Day: "2026-11-01", Start: start.UnixMicro(), End: start.Add(time.Duration(total) * time.Second).UnixMicro(),
		SourceEpoch: "watch", Features: f, Reference: testRef}
}

func even(v float64) func(int) float64 { return func(int) float64 { return v } }

func codes(cs []TestCheck) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Code)
	}
	return out
}

func recordMain(in SingleInput, start, duration int64) SingleInput {
	from := in.Start + start*1e6
	in.Features.TT30Main = &wf.RecordedTestMain{StartUs: from, EndUs: from + duration*1e6, DurationUs: duration * 1e6}
	return in
}

func TestSuggestFindsMainSegmentAndMatchesScoring(t *testing.T) {
	in := recordMain(ttWorkout(900, 1800, 600, even(3.6), [2]float64{}), 900, 1800)
	s, ok := SuggestTestSegment(in, TestProtocolTT30)
	if !ok || s.StartOffset != 900 || s.Coverage < .999 || s.Expected != "supported" || len(s.Checks) != 0 {
		t.Fatalf("suggestion %+v", s)
	}
	// Confirming exactly this segment is what the model scores.
	in.Effort = &Effort{Kind: "maximal_time_trial", ID: "e", Segment: &EffortSegment{StartOffset: s.StartOffset, Duration: 1800, Protocol: TestProtocolTT30}}
	r := Single(in)
	if r.Race == nil || r.Race.Status != "supported" || math.Abs(r.Race.DistanceM-*s.DistanceM) > 1e-6 || math.Abs(*s.MeanSpeed-3.6) > 1e-9 {
		t.Fatalf("scored %+v vs suggestion %+v", r.Race, s)
	}
}

func TestSuggestToleratesOffGridWarmup(t *testing.T) {
	// Warm-up of 13 minutes: windows stay on the 180 s grid, the suggestion
	// must still land within a minute of the real start and be countable.
	in := recordMain(ttWorkout(780, 1800, 600, even(3.6), [2]float64{}), 780, 1800)
	s, ok := SuggestTestSegment(in, TestProtocolTT30)
	if !ok || math.Abs(s.StartOffset-780) > 60+1e-9 || s.Expected == "not_counted" {
		t.Fatalf("suggestion %+v", s)
	}
}

func TestInterruptedTT30CannotBeScoredFromOtherSteps(t *testing.T) {
	in := ttWorkout(900, 472, 600, even(3.1), [2]float64{})
	// Without a recorded main step the preview requires explicit bounds.
	s, fits := SuggestTestSegment(in, TestProtocolTT30)
	if !fits || s.Expected != "not_counted" || !slices.Contains(codes(s.Checks), "test_main_confirmation_required") {
		t.Fatalf("unstructured suggestion %+v", s)
	}
	in = recordMain(in, 900, 472)
	s, fits = SuggestTestSegment(in, TestProtocolTT30)
	if fits || !s.RecordedMain || s.StartOffset != 900 || s.Duration != 472 || s.Expected != "not_counted" {
		t.Fatalf("interrupted suggestion %+v", s)
	}
	in.Effort = &Effort{Kind: "maximal_time_trial", Segment: &EffortSegment{StartOffset: 0, Duration: 1800, Protocol: TestProtocolTT30}}
	if r := Single(in); r.Race != nil {
		t.Fatalf("legacy mixed-step label scored: %+v", r.Race)
	}
}

func TestConfirmedTestKeepsItsActualDuration(t *testing.T) {
	in := ttWorkout(900, 1800, 600, even(3.6), [2]float64{})
	seg := EffortSegment{StartOffset: 900, Duration: 1680, Protocol: TestProtocolTT30}
	in.Effort = &Effort{Kind: "maximal_time_trial", ID: "e", Segment: &seg}
	preview, scored := EvaluateConfirmedTestSegment(in, TestProtocolTT30, seg), Single(in)
	if preview.Duration != seg.Duration || scored.Race == nil || preview.DistanceM == nil || math.Abs(*preview.DistanceM-scored.Race.DistanceM) > 1e-6 || preview.Expected != scored.Race.Status {
		t.Fatalf("confirmed preview %+v vs model %+v", preview, scored.Race)
	}
}

func TestEvaluateFlagsStopsSplitsIndoorAndShortRecords(t *testing.T) {
	stop := ttWorkout(900, 1800, 600, even(3.6), [2]float64{6, 15})
	if s := EvaluateTestSegment(stop, TestProtocolTT30, 900); !slices.Contains(codes(s.Checks), "segment_coverage_low") || s.Expected != "not_counted" || !TestInvalid(s.Checks) {
		t.Fatalf("a 9-minute stop must make the test uncountable: %+v", s)
	}
	fade := ttWorkout(900, 1800, 600, func(i int) float64 { return 3.9 - .06*float64(i) }, [2]float64{})
	if s := EvaluateTestSegment(fade, TestProtocolTT30, 900); !slices.Contains(codes(s.Checks), "positive_split_large") || TestInvalid(s.Checks) {
		t.Fatalf("a fading pace is advice only: %+v", s)
	}
	indoor := ttWorkout(900, 1800, 600, even(3.6), [2]float64{})
	indoor.Features.Indoor = bptr(true)
	if s := EvaluateTestSegment(indoor, TestProtocolTT30, 900); !slices.Contains(codes(s.Checks), "indoor_not_counted") || s.Expected != "not_counted" {
		t.Fatalf("treadmill: %+v", s)
	}
	short := ttWorkout(300, 1200, 0, even(3.6), [2]float64{})
	if s, ok := SuggestTestSegment(short, TestProtocolTT30); ok || !slices.Contains(codes(s.Checks), "record_too_short") {
		t.Fatalf("25-minute record: %+v", s)
	}
	hot := ttWorkout(900, 1800, 600, even(3.6), [2]float64{})
	hot.Features.TemperatureC = f64(31)
	if s := EvaluateTestSegment(hot, TestProtocolTT30, 900); !slices.Contains(codes(s.Checks), "weather_downweighted") || !slices.Contains(codes(s.Checks), "weather_no_upgrade") {
		t.Fatalf("31 C: %+v", s)
	}
	est := ttWorkout(900, 1800, 600, even(3.6), [2]float64{})
	est.Reference = &Reference{MaxHR: 160, RestHR: 50, MaxBasis: "age_estimated", RestBasis: "user", Hash: "r"}
	est.Features.PeakHR15 = f64(171)
	if s := EvaluateTestSegment(est, TestProtocolTT30, 900); !slices.Contains(codes(s.Checks), "hr_reference_estimated") || !slices.Contains(codes(s.Checks), "hrmax_review_suggested") {
		t.Fatalf("estimated reference: %+v", s)
	}
}

func TestPacingSourcesAndCurve(t *testing.T) {
	vT, v6, bl := 3.5, 3.9, 1.1
	params := Params{VT: &vT, V6: &v6, BL: &bl}
	dim := Dimension{Status: "supported", Range: &Range{Low: 2.5, High: 4.5}}
	p := SuggestTestPacing(TestProtocolTT30, params, dim, "fresh", nil)
	want := Curve{VT: vT, V6: v6, BL: bl}.Speed(1800)
	// A wide model range must not widen the pacing band.
	if p.Basis != "state" || *p.StartSpeed != vT || math.Abs(*p.TargetSpeed-want) > 1e-12 || !(want > vT) ||
		math.Abs(p.TargetRange.Low-want*.98) > 1e-12 || math.Abs(p.TargetRange.High-want*1.02) > 1e-12 {
		t.Fatalf("state pacing %+v (want %v)", p, want)
	}
	// Prior-based threshold: no state pacing; a valid 10K gives the neutral curve.
	prior := Dimension{Status: "prior_based"}
	if p := SuggestTestPacing(TestProtocolTT30, params, prior, "fresh", nil); p.Basis != "perceived_effort_only" || p.TargetSpeed != nil || !slices.Contains(p.Reasons, "threshold_evidence_missing") {
		t.Fatalf("prior without input %+v", p)
	}
	tenK := &RecentPerformance{DistanceM: 10000, Seconds: 2700}
	p = SuggestTestPacing(TestProtocolTT30, params, prior, "fresh", tenK)
	nvT, _ := neutralVT(10000.0/2700, 2700)
	if p.Basis != "recent_performance" || math.Abs(*p.StartSpeed-nvT) > 1e-12 || !(*p.TargetSpeed > nvT && *p.TargetSpeed < 10000.0/2700*1.05) {
		t.Fatalf("10K pacing %+v", p)
	}
	if p := SuggestTestPacing(TestProtocolTT30, params, dim, "stale", &RecentPerformance{DistanceM: 1000, Seconds: 200}); p.Basis != "perceived_effort_only" ||
		!slices.Contains(p.Reasons, "threshold_evidence_not_fresh") || !slices.Contains(p.Reasons, "recent_performance_invalid") {
		t.Fatalf("stale state with invalid input %+v", p)
	}
}

func TestRetestDueStatus(t *testing.T) {
	d := func(n int) *int { return &n }
	for _, c := range []struct {
		days *int
		want string
	}{{nil, "never"}, {d(10), "not_due"}, {d(56), "due"}, {d(83), "due"}, {d(84), "overdue"}} {
		if got := TestDueStatus(c.days); got != c.want {
			t.Fatalf("%v: %s want %s", c.days, got, c.want)
		}
	}
}

// speedWorkout: warm-up, a six-minute effort at v, cool-down; the features
// carry the fastest 360 s window starting offset seconds into the effort.
func speedWorkout(v float64, offset float64) SingleInput {
	in := ttWorkout(900, 360, 600, even(v), [2]float64{})
	from := in.Start + int64((900+offset)*1e6)
	in.Features.Best = append(in.Features.Best, wf.RunFitnessBest{Duration: 360, Start: from, End: from + 360e6, Speed: v, FlatSpeed: f64(v), MaxGap: 1})
	return in
}

func TestSpeedTestScoresBest360InsideSegment(t *testing.T) {
	in := speedWorkout(4.5, 5)
	s, ok := SuggestTestSegment(in, TestProtocolSpeed6)
	if !ok || s.StartOffset != 900 || s.Coverage != 1 || s.Expected != "supported" || *s.MeanSpeed != 4.5 || TestInvalid(s.Checks) {
		t.Fatalf("speed suggestion %+v", s)
	}
	in.Effort = &Effort{Kind: "speed_test", ID: "e", Segment: &EffortSegment{StartOffset: 900, Duration: 360, Protocol: TestProtocolSpeed6}}
	r := Single(in)
	if r.Race == nil || r.Race.Basis != "main_segment_best360" || r.Race.Status != "supported" || r.Race.Seconds != 360 || math.Abs(r.Race.DistanceM-4.5*360) > 1e-9 {
		t.Fatalf("scored %+v", r.Race)
	}
	// A segment marked well away from the fastest window is not a speed test.
	far := EvaluateTestSegment(speedWorkout(4.5, 5), TestProtocolSpeed6, 0)
	if !slices.Contains(codes(far.Checks), "speed_window_outside_segment") || far.Expected != "not_counted" {
		t.Fatalf("far segment %+v", far)
	}
	// Without a flat speed the result is limited, never dropped.
	noFlat := speedWorkout(4.5, 5)
	noFlat.Features.Best[len(noFlat.Features.Best)-1].FlatSpeed = nil
	if s := EvaluateTestSegment(noFlat, TestProtocolSpeed6, 900); s.Expected != "limited" {
		t.Fatalf("no flat speed %+v", s)
	}
}

func TestSpeedTestPacingIsEvenAtV6(t *testing.T) {
	vT, v6, bl := 3.5, 3.9, 1.1
	p := SuggestTestPacing(TestProtocolSpeed6, Params{VT: &vT, V6: &v6, BL: &bl}, Dimension{Status: "supported"}, "fresh", nil)
	if p.Basis != "state" || math.Abs(*p.TargetSpeed-v6) > 1e-12 || *p.StartSpeed != *p.TargetSpeed || math.Abs(p.TargetRange.High-v6*1.02) > 1e-12 {
		t.Fatalf("speed pacing %+v", p)
	}
}
