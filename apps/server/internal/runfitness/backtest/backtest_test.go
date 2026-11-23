package backtest

import (
	"fmt"
	"math"
	"testing"
	"time"

	rf "rai/server/internal/runfitness"
)

func week() []Session {
	return []Session{
		{time.Monday, .62, 10},
		{time.Wednesday, .80, 6},
		{time.Friday, .60, 8},
		{time.Saturday, .70, 12},
	}
}

func athlete(beta float64, a func(int) float64) Athlete {
	return Athlete{MaxHR: 190, RestHR: 50, Beta: beta, RT: .85, BL: 1.10, A: a, DayNoise: .01, HRNoise: 1.5, SpeedJitter: .01, RunningTime: RunningTimeOf(rf.DefaultPolicy())}
}

func constant(v float64) func(int) float64 { return func(int) float64 { return v } }

func synth(t *testing.T, c SyntheticConfig) []Workout {
	t.Helper()
	ws, err := Synthesize(c)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func withBeta(b float64) rf.Policy { p := rf.DefaultPolicy(); p.Beta = b; return p }
func withTau(tau float64) rf.Policy {
	p := rf.DefaultPolicy()
	p.DailyTau = tau
	return p
}

func find(rep Report, name string) CandidateReport {
	for _, c := range rep.Candidates {
		if c.Name == name {
			return c
		}
	}
	return CandidateReport{}
}

func TestSyntheticIsDeterministicAndPassesReferenceFilter(t *testing.T) {
	c := SyntheticConfig{StartDay: "2026-01-05", Days: 28, Seed: 7, Athlete: athlete(1, constant(2.8)), Week: week()}
	a, b := synth(t, c), synth(t, c)
	if len(a) != 16 || rf.Hash(a) != rf.Hash(b) {
		t.Fatalf("synthetic history not deterministic: %d workouts", len(a))
	}
	for _, w := range a {
		if n := len(targets(rf.DefaultPolicy(), rf.DefaultPolicy(), w)); n != len(w.Features.Segments) {
			t.Fatalf("%s: %d of %d synthetic segments pass the reference policy", w.ID, n, len(w.Features.Segments))
		}
	}
}

// The pre-run state must not see the target Workout or anything later:
// changing a Workout's own heart rate cannot change its own prediction.
func TestNoLeakageFromTargetOrLaterWorkouts(t *testing.T) {
	c := SyntheticConfig{StartDay: "2026-01-05", Days: 42, Seed: 3, Athlete: athlete(1, constant(2.8)), Week: week()}
	ws := synth(t, c)
	base, err := Evaluate(rf.DefaultPolicy(), Candidate{"default", rf.DefaultPolicy()}, ws)
	if err != nil {
		t.Fatal(err)
	}
	last := len(ws) - 1
	for k := range ws[last].Features.Segments {
		ws[last].Features.Segments[k].HR += 15
	}
	changed, _ := Evaluate(rf.DefaultPolicy(), Candidate{"default", rf.DefaultPolicy()}, ws)
	for key, r := range base.Residuals {
		got := changed.Residuals[key]
		if math.Abs(got.PredictedHR-r.PredictedHR) > 1e-9 {
			t.Fatalf("prediction for %v moved after editing the last workout", key)
		}
	}
	if base.Missing == 0 || len(base.Residuals) == 0 {
		t.Fatalf("expected the first day(s) unpredicted and the rest predicted: missing %d, predicted %d", base.Missing, len(base.Residuals))
	}
}

// A correctly specified model on a stable athlete predicts heart rate to
// about the injected noise, with no bias or intensity slope.
func TestWellSpecifiedModelIsUnbiased(t *testing.T) {
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 120, Seed: 11, Athlete: athlete(1, constant(2.8)), Week: week()})
	run, err := Evaluate(rf.DefaultPolicy(), Candidate{"default", rf.DefaultPolicy()}, ws)
	if err != nil {
		t.Fatal(err)
	}
	m := Summarize(run, nil, nil)
	if m.Workouts < 60 || math.Abs(m.Bias) > .6 || math.Abs(m.SlopePer10HRR) > .3 || m.SegmentMAE > 3 {
		t.Fatalf("well-specified metrics: %+v", m)
	}
}

// With a true beta of 1.15 the fixed beta=1 policy leaves an intensity slope;
// the sweep must select a beta near the truth on train and keep it on test.
func TestRecoversBeta(t *testing.T) {
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 180, Seed: 5, Athlete: athlete(1.15, constant(2.8)), Week: week()})
	var cs []Candidate
	for _, b := range []float64{1.0, .9, 1.05, 1.10, 1.15, 1.20, 1.30} {
		cs = append(cs, Candidate{Name: betaName(b), Policy: withBeta(b)})
	}
	rep, err := Compare(rf.DefaultPolicy(), cs, ws, "2026-04-15")
	if err != nil {
		t.Fatal(err)
	}
	def := find(rep, betaName(1))
	if rep.Best != betaName(1.15) && rep.Best != betaName(1.10) && rep.Best != betaName(1.20) {
		t.Fatalf("best %s, report %+v", rep.Best, rep)
	}
	best := find(rep, rep.Best)
	if !(best.Test.WorkoutMAE < def.Test.WorkoutMAE) || math.Abs(def.Train.SlopePer10HRR) < 1 || math.Abs(best.Train.SlopePer10HRR) > math.Abs(def.Train.SlopePer10HRR)/3 {
		t.Fatalf("default %+v best %+v", def, best)
	}
}

// When fitness drops 12% over three weeks, a short decay tracks it and a
// long one lags: the sweep prefers the shorter tau.
func TestPrefersShortDecayWhenFitnessChanges(t *testing.T) {
	a := func(i int) float64 {
		switch {
		case i < 70:
			return 2.9
		case i < 91:
			return 2.9 * (1 - .12*float64(i-70)/21)
		default:
			return 2.9 * .88
		}
	}
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 140, Seed: 9, Athlete: athlete(1, a), Week: week()})
	cs := []Candidate{{"tau21", withTau(21)}, {"tau7", withTau(7)}, {"tau42", withTau(42)}}
	rep, err := Compare(rf.DefaultPolicy(), cs, ws, "2026-01-05")
	if err != nil {
		t.Fatal(err)
	}
	t7, t21, t42 := find(rep, "tau7").Test, find(rep, "tau21").Test, find(rep, "tau42").Test
	if !(t7.WorkoutMAE < t21.WorkoutMAE && t21.WorkoutMAE < t42.WorkoutMAE) || !(t42.Bias > t7.Bias) {
		t.Fatalf("tau7 %+v\ntau21 %+v\ntau42 %+v", t7, t21, t42)
	}
}

// Races test the curve: with true bL 1.14 the bL prior 1.10 predicts the
// half marathon too fast (negative log error), measured without leakage.
func TestRaceTargetsUsePreRunPrediction(t *testing.T) {
	at := athlete(1, constant(2.8))
	at.BL = 1.14
	at.DayNoise = 0
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 100, Seed: 2, Athlete: at, Week: week(), Races: []SyntheticRace{{Day: 60, DistanceM: 21097.5}, {Day: 95, DistanceM: 21097.5}}})
	run, err := Evaluate(rf.DefaultPolicy(), Candidate{"default", rf.DefaultPolicy()}, ws)
	if err != nil {
		t.Fatal(err)
	}
	if run.RaceTargets != 2 || len(run.Races) == 0 {
		t.Fatalf("races %d, predicted %+v", run.RaceTargets, run.Races)
	}
	first := run.Races[0]
	if first.Day != "2026-03-06" || first.Distance != "half" || !(first.LogError() < -.005) {
		t.Fatalf("first race residual %+v (log error %.4f)", first, first.LogError())
	}
	m := Summarize(run, nil, nil)
	if m.Races != len(run.Races) || !(m.RaceBias < 0) {
		t.Fatalf("race metrics %+v", m)
	}
}

func TestCompareRejectsBadInput(t *testing.T) {
	if _, err := Compare(rf.DefaultPolicy(), nil, nil, "2026-01-01"); err == nil {
		t.Fatal("no candidates accepted")
	}
	if _, err := Compare(rf.DefaultPolicy(), []Candidate{{"d", rf.DefaultPolicy()}}, nil, "bad"); err == nil {
		t.Fatal("bad split accepted")
	}
	if _, err := Evaluate(rf.DefaultPolicy(), Candidate{"d", rf.DefaultPolicy()}, []Workout{{ID: "x", Day: "nope"}}); err == nil {
		t.Fatal("bad day accepted")
	}
}

func TestPolicyVariantsKeepDefaultHash(t *testing.T) {
	if rf.Hash(rf.DefaultPolicy()) != rf.ConfigHash() {
		t.Fatal("default policy hash must equal production ConfigHash")
	}
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 14, Seed: 1, Athlete: athlete(1, constant(2.8)), Week: week()})
	s := rf.Single(input(ws[0]))
	if s.ConfigHash != rf.ConfigHash() || rf.SingleWithPolicy(withBeta(1.1), input(ws[0])).ConfigHash == rf.ConfigHash() {
		t.Fatal("policy variants must carry their own config hash")
	}
}

func betaName(b float64) string { return fmt.Sprintf("beta%.2f", b) }

func TestBacktestNeedsCommonTrainingTargetsToRank(t *testing.T) {
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 28, Seed: 11, Athlete: athlete(1, constant(2.8)), Week: week()})
	p := rf.DefaultPolicy()
	empty := p
	empty.MinSpeed = 10
	report, err := Compare(p, []Candidate{{"default", p}, {"no_support", empty}}, ws, "2026-01-22")
	if err != nil || report.CommonKeys != 0 || report.Best != "" || report.Candidates[0].Coverage <= 0 {
		t.Fatalf("no common targets: %+v %v", report, err)
	}
	for _, c := range report.Candidates {
		if c.Train.Workouts != 0 || c.Test.Workouts != 0 {
			t.Fatalf("individual targets scored in common comparison: %+v", c)
		}
	}
	report, err = Compare(p, []Candidate{{"first", p}, {"second", p}}, ws, "2026-01-05")
	if err != nil || report.CommonKeys <= 0 || report.Best != "" || report.Candidates[0].Test.Workouts <= 0 {
		t.Fatalf("test-only common targets: %+v %v", report, err)
	}
}

func TestDriftSlopeIsWithinRunAndWalkForward(t *testing.T) {
	// Three earlier runs whose heart rate rises 0.5 bpm/min at constant
	// speed, on top of different day levels; a later run is not used.
	var prior [][]target
	var days []int
	for run, level := range []float64{140, 150, 160} {
		var ts []target
		for k := 0; k < 6; k++ {
			m := 5 + 3*float64(k)
			ts = append(ts, target{speed: 3, hr: level + .5*m, minutes: m})
		}
		prior, days = append(prior, ts), append(days, run)
	}
	if got := driftSlope(prior, days, 3); math.Abs(got-.5) > 1e-9 {
		t.Fatalf("slope %v", got)
	}
	if got := driftSlope(prior, days, 2); got != 0 {
		t.Fatalf("fewer than three earlier runs must give 0, got %v", got)
	}
}

func TestStabilityMetrics(t *testing.T) {
	run := Run{DayScores: map[string]float64{"2026-01-01": 40, "2026-01-03": 41, "2026-01-05": 38.5}}
	lin := []WindowTrace{{5, 45}, {8, 44}, {11, 43}, {14, 42}}
	run.Singles = []SingleTrace{{Day: "2026-01-01", Score: 40, Windows: lin}, {Day: "2026-01-03", Score: 43}, {Day: "2026-01-20", Score: 30}}
	st := StabilityOf(run, nil)
	if st.WithinRuns != 1 || st.WithinRunSD > 1e-9 {
		t.Fatalf("a linear trend has no detrended spread: %+v", st)
	}
	if st.SingleMAD != 3 || st.MaxDayJump != 2.5 {
		t.Fatalf("changes: %+v", st)
	}
}

// withoutRunningTime disables both running-time terms (the pre-1.4 policy).
func withoutRunningTime() rf.Policy {
	p := rf.DefaultPolicy()
	p.DriftGamma, p.KineticsLog = 0, 0
	return p
}

// An athlete whose early windows overstate A (heart rate still catching up):
// without the running-time normalisation the first 15 minutes of a long run
// score clearly higher than the whole run and heart rate is predicted worse;
// the default normalisation removes both.
func TestRunningTimeNormalisationOnKineticAthlete(t *testing.T) {
	long := append(week(), Session{time.Sunday, .65, 16})
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 120, Seed: 13, Athlete: athlete(1, constant(2.8)), Week: long})
	rep, err := Compare(rf.DefaultPolicy(), []Candidate{{"default", rf.DefaultPolicy()}, {"off", withoutRunningTime()}}, ws, "2026-03-01")
	if err != nil {
		t.Fatal(err)
	}
	def, off := find(rep, "default"), find(rep, "off")
	if rep.Best != "default" || !(def.Test.CalibratedWorkoutMAE < off.Test.CalibratedWorkoutMAE) {
		t.Fatalf("best %s: default %+v off %+v", rep.Best, def.Test, off.Test)
	}
	if def.Stability.RunLengthRuns < 5 || math.Abs(def.Stability.RunLengthBias) > .5 || off.Stability.RunLengthBias < 2 {
		t.Fatalf("run-length bias default %+v off %+v", def.Stability, off.Stability)
	}
}

// The calibrated error removes the train-period mean workout error only.
func TestCalibratedErrorRemovesTrainOffset(t *testing.T) {
	run := Run{Residuals: map[SegmentKey]Residual{}}
	add := func(id, day string, start int64, err float64) {
		k := SegmentKey{id, start}
		run.Residuals[k] = Residual{Key: k, Day: day, HR: 150 + err, PredictedHR: 150}
	}
	add("a", "2026-01-01", 1, -4)
	add("a", "2026-01-01", 2, -2)
	add("b", "2026-01-02", 1, -4)
	add("c", "2026-02-01", 1, -1)
	keys := CommonKeys([]Run{run})
	train := workoutMeans(run, keys, func(d string) bool { return d < "2026-01-15" })
	if len(train) != 2 || train[0] != -3 || train[1] != -4 {
		t.Fatalf("train means %v", train)
	}
	test := workoutMeans(run, keys, func(d string) bool { return d >= "2026-01-15" })
	if got := meanAbsAround(test, -3.5); math.Abs(got-2.5) > 1e-12 || meanAbsAround(nil, 1) != 0 {
		t.Fatalf("calibrated %v", got)
	}
}

// A race calibrates the curve, but when fitness then improves the old race
// must not pin the next prediction: with race evidence fading over 28 days
// and sigmaRace 0.05 (policy 1.5) the second race is predicted better than
// with the pre-1.5 42 days and 0.03.
func TestImprovingAthleteIsNotPinnedToAnOldRace(t *testing.T) {
	a := func(i int) float64 { return 2.6 * (1 + .10*math.Min(1, math.Max(0, float64(i-40))/50)) }
	at := athlete(1, a)
	at.DayNoise = 0
	ws := synth(t, SyntheticConfig{StartDay: "2026-01-05", Days: 110, Seed: 17, Athlete: at, Week: week(),
		Races: []SyntheticRace{{Day: 35, DistanceM: 21097.5}, {Day: 105, DistanceM: 21097.5}}})
	old := rf.DefaultPolicy()
	old.RaceTau, old.SigmaRace = 42, .03
	errAt := func(p rf.Policy) float64 {
		run, err := Evaluate(rf.DefaultPolicy(), Candidate{"c", p}, ws)
		if err != nil || len(run.Races) != 2 || run.Races[1].Support != "direct" {
			t.Fatalf("races %+v %v", run.Races, err)
		}
		return math.Abs(run.Races[1].LogError())
	}
	if def, prev := errAt(rf.DefaultPolicy()), errAt(old); !(def < prev) {
		t.Fatalf("second race |log error| default %.4f, pre-1.5 %.4f", def, prev)
	}
}
