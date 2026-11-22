package runfitness

import (
	"math"
	"testing"

	"rai/server/internal/workoutdomain"
	wf "rai/server/internal/workoutfeatures"
)

// netFeatures is features() with a measured net grade per window instead of
// the per-second Minetti speed (which is set deliberately wrong to show it
// is not read).
func netFeatures(n int, speed, hr, net, noise float64) *wf.RunFitnessFeatures {
	f := features(n, speed, hr)
	for i := range f.Segments {
		f.Segments[i].NetGrade, f.Segments[i].ElevationNoise = f64(net), f64(noise)
		f.Segments[i].FlatSpeed = f64(speed * 1.12)
	}
	return f
}

func TestHumidityCountsOnlyWarmAndInRange(t *testing.T) {
	p := DefaultPolicy()
	for _, c := range []struct {
		temp, hum *float64
		w         float64
		reason    string
	}{
		{f64(22), f64(.9), .8, "humid_conditions"},
		{f64(12), f64(.9), 1, ""},
		{f64(22), f64(.6), 1, ""},
		{f64(22), f64(90), 1, ""}, // a leftover percentage is missing, not humid
		{nil, f64(90), .8, "weather_missing"},
		{f64(28), f64(.9), .7 * .8, "humid_conditions"},
	} {
		f := features(3, 3, 150)
		f.TemperatureC, f.Humidity = c.temp, c.hum
		w, _, reasons := conditionWeight(p, f, false)
		if math.Abs(w-c.w) > 1e-12 || c.reason != "" && !contains(reasons, c.reason) || c.reason == "" && contains(reasons, "humid_conditions") {
			t.Fatalf("temp %v hum %v: w=%v reasons=%v", c.temp, c.hum, w, reasons)
		}
	}
}

// netPolicy enables the optional net-grade mode (off by default: endpoint
// differencing averages random altitude noise but not slow barometric drift,
// which made it lose the walk-forward backtest to per-second correction).
func netPolicy() Policy {
	p := DefaultPolicy()
	p.GradeMode = GradeNetShrunk
	return p
}

func TestDefaultGradeIsPerSecondAndIgnoresNetGrade(t *testing.T) {
	p := DefaultPolicy()
	seg := netFeatures(1, 2.6, 150, .02, 1).Segments[0]
	if g := SegmentGrade(p, seg, false); p.GradeMode != GradePerSecond || g.Speed != *seg.FlatSpeed || g.Shrunk {
		t.Fatalf("default must read the per-second flat speed: %+v", g)
	}
}

func TestNetGradeShrinksNoiseAndKeepsRealClimbs(t *testing.T) {
	p := netPolicy()
	seg := netFeatures(1, 2.6, 150, .004, 1.4).Segments[0]
	g := SegmentGrade(p, seg, false)
	if g.Exclude != "" || g.Grade == nil || !(*g.Grade > 0 && *g.Grade < .004) || g.Shrunk {
		t.Fatalf("small net grade on a quiet route: %+v", g)
	}
	if math.Abs(g.Speed/2.6-workoutdomain.GradeAdjustment(*g.Grade)) > 1e-12 || g.Speed > 2.6*1.03 {
		t.Fatalf("speed must follow the shrunk net grade, not the per-second flat speed: %v", g.Speed)
	}
	noisy := seg
	noisy.ElevationNoise = f64(8)
	gn := SegmentGrade(p, noisy, false)
	if !gn.Shrunk || !(*gn.Grade < *g.Grade) || !(gn.Quality < g.Quality) {
		t.Fatalf("a noisy profile must shrink harder and weigh less: %+v vs %+v", gn, g)
	}
	climb := netFeatures(1, 2.6, 150, .03, 1).Segments[0]
	gc := SegmentGrade(p, climb, false)
	if gc.Exclude != "" || *gc.Grade < .027 || gc.Speed < 2.6*1.12 {
		t.Fatalf("a real 3%% climb must stay corrected: %+v", gc)
	}
	steep := netFeatures(1, 2.6, 150, .06, 1).Segments[0]
	if SegmentGrade(p, steep, false).Exclude != "grade_slope_only" {
		t.Fatal("a 6% net grade is not used to estimate flat ability")
	}
}

// One steep 100 m cell no longer discards a flat window; a cell above the
// hard limit still does.
func TestGradeSpikeDownWeightsInsteadOfDropping(t *testing.T) {
	for _, net := range []bool{true, false} {
		p := DefaultPolicy()
		seg := features(1, 2.6, 150).Segments[0]
		if net {
			p = netPolicy()
			seg = netFeatures(1, 2.6, 150, 0, 1).Segments[0]
		}
		base := SegmentGrade(p, seg, false)
		seg.MaxAbsGrade = f64(.10)
		spike := SegmentGrade(p, seg, false)
		if spike.Exclude != "" || math.Abs(spike.Quality-base.Quality*p.GradeSpikeQuality) > 1e-12 {
			t.Fatalf("net=%v spike: %+v base %+v", net, spike, base)
		}
		seg.MaxAbsGrade = f64(.16)
		if SegmentGrade(p, seg, false).Exclude != "grade_too_steep" {
			t.Fatalf("net=%v: a 16%% cell must drop the window", net)
		}
	}
}

// Warm-up, a hard effort, then a slow cool-down whose heart rate lags: the
// cool-down windows are excluded and the run scores as its warm-up.
func TestPostHighEffortRecoveryExcluded(t *testing.T) {
	warm := features(4, 2.6, 141)
	want := single("w", "2026-11-01", warm).HR.Score
	f := features(6, 2.6, 141)
	peakHR := testRef.RestHR + .90*(testRef.MaxHR-testRef.RestHR)
	for i := 4; i < 6; i++ {
		s := &f.Segments[i]
		s.Speed, s.HR, s.MinSpeed = 2.3, 151, 2.2
		s.FlatSpeed = f64(2.3)
		s.PriorPeakHR, s.PriorPeakSpeed = f64(peakHR), f64(3.3)
	}
	r := single("c", "2026-11-01", f)
	if !contains(r.Reasons, "post_high_effort_recovery") || math.Abs(r.HR.Score-want) > 1e-9 {
		t.Fatalf("cool-down not isolated: score %.2f want %.2f reasons %v", r.HR.Score, want, r.Reasons)
	}
	for _, s := range r.HR.Segments[4:] {
		if s.Status != "excluded" || s.Reason != "post_high_effort_recovery" {
			t.Fatalf("%+v", s)
		}
	}
	// Steady, negative-split and slightly fading runs are not recoveries.
	for _, c := range []struct{ peakHRR, peakSpeed float64 }{{.80, 3.3}, {.90, 2.6}, {.90, 2.65}} {
		g := features(6, 2.6, 141)
		for i := 1; i < 6; i++ {
			g.Segments[i].PriorPeakHR = f64(testRef.RestHR + c.peakHRR*(testRef.MaxHR-testRef.RestHR))
			g.Segments[i].PriorPeakSpeed = f64(c.peakSpeed)
		}
		if r := single("n", "2026-11-01", g); contains(r.Reasons, "post_high_effort_recovery") {
			t.Fatalf("false recovery for %+v", c)
		}
	}
}

// The heart-rate trend gates a window but no longer weights it, so late
// plateau windows do not outweigh early ones.
func TestSteadyWeightIgnoresHeartRateTrend(t *testing.T) {
	a, b := features(5, 3, 150), features(5, 3, 150)
	for i := range b.Segments {
		b.Segments[i].HRTrend = 1.8
	}
	qa, qb := single("a", "2026-11-01", a).HR.Quality, single("b", "2026-11-01", b).HR.Quality
	if qa != qb {
		t.Fatalf("quality %v vs %v", qa, qb)
	}
}

func TestLongRunQualityIgnoresDriftWeight(t *testing.T) {
	short := single("s", "2026-11-01", features(10, 3, 145)).HR.Quality
	long := single("l", "2026-11-01", features(30, 3, 145)).HR.Quality
	if math.Abs(short-long) > 1e-12 {
		t.Fatalf("long-run quality %v, short %v", long, short)
	}
}

func TestRunningTimeNormalisationShapeAndCap(t *testing.T) {
	p := DefaultPolicy()
	at := func(mid float64) wf.RunFitnessSegment {
		seg := features(1, 3, 150).Segments[0]
		seg.RunningAt = mid - seg.Seconds/2
		return seg
	}
	if got := DriftAdjustment(p, at(p.DriftTRef)); math.Abs(got-1) > 1e-12 {
		t.Fatalf("reference time must be neutral: %v", got)
	}
	// Early windows are lowered (heart rate still catching up), late ones
	// raised by the slow drift.
	want := math.Exp(p.DriftGamma*(210-p.DriftTRef)/60 - p.KineticsLog*(math.Exp(-210/p.KineticsTau)-math.Exp(-p.DriftTRef/p.KineticsTau)))
	if got := DriftAdjustment(p, at(210)); math.Abs(got-want) > 1e-12 || !(got < .95) {
		t.Fatalf("early window %v, want %v", got, want)
	}
	if got := DriftAdjustment(p, at(3600)); !(got > 1.03 && got < math.Exp(p.DriftMaxLog+p.KineticsLog)) {
		t.Fatalf("late window %v", got)
	}
	p.KineticsLog = 0
	p.DriftGamma = .004
	if got := DriftAdjustment(p, at(p.DriftTRef+900)); math.Abs(got-math.Exp(.004*15)) > 1e-12 {
		t.Fatalf("drift-only adjustment %v", got)
	}
	if got := DriftAdjustment(p, at(7290)); math.Abs(got-math.Exp(p.DriftMaxLog)) > 1e-12 {
		t.Fatalf("cap %v", got)
	}
	p.DriftGamma = 0
	if DriftAdjustment(p, at(210)) != 1 {
		t.Fatal("both terms disabled must leave A unchanged")
	}
}

// kineticRun builds n windows at one pace whose heart rate follows the
// default running-time shape around a true A.
func kineticRun(n int, a float64) *wf.RunFitnessFeatures {
	p := DefaultPolicy()
	f := features(n, 3, 150)
	for i := range f.Segments {
		apparent := a / DriftAdjustment(p, f.Segments[i])
		r := RefIntensity * 3 / apparent
		f.Segments[i].HR = testRef.RestHR + r*(testRef.MaxHR-testRef.RestHR)
	}
	return f
}

func TestSingleScoreDoesNotDependOnRunLength(t *testing.T) {
	off := DefaultPolicy()
	off.DriftGamma, off.KineticsLog = 0, 0
	score := func(p Policy, n int) float64 {
		f := kineticRun(15, 2.8)
		f.Segments = f.Segments[:n]
		r := SingleWithPolicy(p, SingleInput{WorkoutID: "k", Day: "2026-11-01", SourceEpoch: "watch", Features: f, Reference: testRef})
		return r.HR.Score
	}
	if d := score(DefaultPolicy(), 4) - score(DefaultPolicy(), 15); math.Abs(d) > .05 {
		t.Fatalf("default: first 14 minutes minus whole run %v", d)
	}
	if d := score(off, 4) - score(off, 15); d < 3 {
		t.Fatalf("without normalisation early windows should inflate a short run: %v", d)
	}
	r := single("k", "2026-11-01", kineticRun(6, 2.8))
	if !contains(r.Reasons, "drift_normalized") || math.Abs(r.HR.A-2.8) > 1e-9 {
		t.Fatalf("normalised A %v reasons %v", r.HR.A, r.Reasons)
	}
}
