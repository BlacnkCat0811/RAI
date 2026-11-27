package runfitness

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	wf "rai/server/internal/workoutfeatures"
)

var testRef = &Reference{MaxHR: 190, RestHR: 50, MaxBasis: "measured", RestBasis: "user", Hash: "ref"}

func f64(v float64) *float64 { return &v }
func bptr(v bool) *bool      { return &v }

// features builds n steady 180-second segments at speed (flat, measured
// grade) and heart rate, after the warm-up, outdoors with mild weather.
func features(n int, speed, hr float64) *wf.RunFitnessFeatures {
	f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: bptr(false), TemperatureC: f64(15), Humidity: f64(.5),
		Elapsed: float64(n*180 + 120), DistanceM: f64(speed * float64(n*180+120)), RunningSeconds: float64(n*180 + 120)}
	for i := 0; i < n; i++ {
		f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: int64(120+i*180) * 1e6, End: int64(120+(i+1)*180) * 1e6, Seconds: 180,
			RunningAt: float64(120 + i*180), Speed: speed, FlatSpeed: f64(speed), Grade: f64(0), MaxAbsGrade: f64(0), HR: hr, SpeedCV: .02, MinSpeed: speed * .97,
			Coverage: 1, GradeSupport: 1, SpeedEpoch: "watch", HREpoch: "watch"})
	}
	return f
}

func single(id, day string, f *wf.RunFitnessFeatures) SingleResult {
	d, _ := time.Parse(time.DateOnly, day)
	return Single(SingleInput{WorkoutID: id, Day: day, Start: d.Add(7 * time.Hour).UnixMicro(), End: d.Add(8 * time.Hour).UnixMicro(), SourceEpoch: "watch", Features: f, Reference: testRef})
}

func TestSyntheticExampleMatchesDocument(t *testing.T) {
	// The design document's example predates running-time normalisation.
	p := DefaultPolicy()
	p.DriftGamma, p.KineticsLog = 0, 0
	f := features(4, 2.6, 141)
	r := SingleWithPolicy(p, SingleInput{WorkoutID: "w", Day: "2026-11-01", SourceEpoch: "watch", Features: f, Reference: testRef})
	if r.HR == nil || math.Abs(r.HR.A-2.8) > 1e-9 || math.Abs(r.HR.Score-48.87) > .02 {
		t.Fatalf("A/score: %+v", r.HR)
	}
	if math.Abs(r.HR.ScoreRange.Low-40.1) > .15 || math.Abs(r.HR.ScoreRange.High-57.7) > .15 {
		t.Fatalf("score sensitivity %+v", r.HR.ScoreRange)
	}
	if math.Abs(r.HR.AbilityRange.Low-23.4) > .3 || math.Abs(r.HR.AbilityRange.High-71.3) > .3 {
		t.Fatalf("ability sensitivity %+v", r.HR.AbilityRange)
	}
	if math.Abs(VTRef-3.448574) > 1e-6 || math.Abs(ARef-2.840002) > 1e-6 || math.Abs(V6Ref-3.839511) > 1e-6 {
		t.Fatalf("anchors %v %v %v", VTRef, ARef, V6Ref)
	}
}

func TestDirectionLowerHRAndFasterPaceRaiseA(t *testing.T) {
	base := single("a", "2026-11-01", features(5, 3, 150)).HR.A
	lowHR := single("b", "2026-11-01", features(5, 3, 145)).HR.A
	fast := single("c", "2026-11-01", features(5, 3.1, 150)).HR.A
	if !(lowHR > base && fast > base) {
		t.Fatal("direction", base, lowHR, fast)
	}
}

func TestShortRecordsAndSupport(t *testing.T) {
	five := single("a", "2026-11-01", features(1, 3, 150))
	if five.Status != "limited" || five.HR == nil {
		t.Fatalf("one 180s segment must be limited: %+v", five)
	}
	none := features(0, 3, 150)
	none.Elapsed = 180
	three := single("b", "2026-11-01", none)
	if three.HR != nil || three.Status != "insufficient_evidence" {
		t.Fatal("three minutes without a qualified segment must not score")
	}
	thirty := single("c", "2026-11-01", features(9, 3, 150))
	if thirty.Status != "supported" {
		t.Fatalf("30-minute steady run should be supported: %s %v", thirty.Status, thirty.Reasons)
	}
}

func TestIntensityDomains(t *testing.T) {
	// r = (HR-50)/140. 0.88 -> high edge, limited; 0.95 -> lower bound only.
	edge := single("a", "2026-11-01", features(5, 4, 50+.88*140))
	if edge.HR == nil || edge.Status != "limited" || edge.HR.Segments[0].Domain != "high_edge" {
		t.Fatalf("tempo edge %+v", edge)
	}
	above := single("b", "2026-11-01", features(5, 4.5, 50+.95*140))
	if above.HR != nil || above.HR == nil && above.Status != "insufficient_evidence" {
		t.Fatal("r>0.92 must not produce an HR A")
	}
	exceeded := single("c", "2026-11-01", features(5, 4.5, 200))
	if exceeded.HR != nil || !contains(exceeded.Reasons, "hr_reference_exceeded") {
		t.Fatal("r>1 must be isolated")
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestMissingHRAndConfirmedRace(t *testing.T) {
	f := features(0, 3, 0)
	f.Elapsed, f.DistanceM = 1500, f64(5000)
	r := Single(SingleInput{WorkoutID: "r", Day: "2026-11-01", Features: f, Reference: testRef, Effort: &Effort{Kind: "race"}})
	if r.HR != nil || r.Race == nil || r.Race.Status != "supported" {
		t.Fatalf("race without HR: %+v", r)
	}
	r = Single(SingleInput{WorkoutID: "x", Day: "2026-11-01", Features: f})
	if r.HR != nil || r.Race != nil || !contains(r.Reasons, "hr_reference_missing") {
		t.Fatal("no reference, no effort")
	}
}

func TestLongRunDriftDoesNotPunishDistance(t *testing.T) {
	short := features(15, 3, 145)
	long := features(30, 3, 145)
	for i := range long.Segments {
		if long.Segments[i].RunningAt > 3600 {
			long.Segments[i].HR += 6 // cardiovascular drift
		}
	}
	a := single("s", "2026-11-01", short).HR.Score
	b := single("l", "2026-11-01", long).HR.Score
	if a-b > 1.0 {
		t.Fatalf("drift lowered the long run by %.2f", a-b)
	}
}

func TestDeterministicUnderReordering(t *testing.T) {
	f := features(6, 3, 150)
	f.Segments[2].Speed, f.Segments[2].FlatSpeed = 3.2, f64(3.2)
	a, _ := json.Marshal(single("a", "2026-11-01", f))
	rev := *f
	rev.Segments = append([]wf.RunFitnessSegment(nil), f.Segments...)
	for i, j := 0, len(rev.Segments)-1; i < j; i, j = i+1, j-1 {
		rev.Segments[i], rev.Segments[j] = rev.Segments[j], rev.Segments[i]
	}
	b, _ := json.Marshal(single("a", "2026-11-01", &rev))
	var x, y SingleResult
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	if x.HR.A != y.HR.A || x.HR.Score != y.HR.Score {
		t.Fatal("segment order changed the result")
	}
}

func days(from string, n int) []string {
	d, _ := time.Parse(time.DateOnly, from)
	out := []string{}
	for i := 0; i < n; i++ {
		out = append(out, d.AddDate(0, 0, i).Format(time.DateOnly))
	}
	return out
}

func easyHistory(n int, speed, hr float64) []SingleResult {
	var out []SingleResult
	for i, d := range days("2026-10-01", n) {
		out = append(out, single(fmt.Sprintf("w%02d", i), d, features(9, speed, hr)))
	}
	return out
}

func TestEasyRunsOnlyGiveOverallAndAerobicNotSpeed(t *testing.T) {
	obs := easyHistory(25, 3, 145)
	st := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-25", Observations: obs})
	if st.Status != "established" || st.Overall.Score == nil || st.Overall.Basis == "none" {
		t.Fatalf("easy history should give an estimated overall score: %+v", st.Overall)
	}
	if st.Dimensions.Endurance.Status != "supported" || st.Dimensions.Speed.SpeedMPS != nil || st.Dimensions.Sprint.SpeedMPS != nil {
		t.Fatalf("speed/sprint must stay missing: %+v", st.Dimensions)
	}
	if st.Dimensions.Speed.Rating != nil {
		t.Fatal("prior must not be a measured speed rating")
	}
	if math.Abs(*st.ReferenceDailyScore-*st.Dimensions.Endurance.Rating) > 1e-12 {
		t.Fatal("aerobic rating must equal the reference daily score")
	}
}

func TestThirtyMinuteRunGivesInitialAerobicState(t *testing.T) {
	st := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-01", Observations: easyHistory(1, 3, 145)})
	if st.Status != "initial" || st.Params.A == nil || st.Dimensions.Endurance.Status != "estimated" {
		t.Fatalf("one qualified run: %+v %+v", st.Status, st.Dimensions.Endurance)
	}
}

// Closed form: without confirmed performances the joint fit equals the
// weighted Huber location of daily A, bit for bit.
func TestJointFitWithoutRacesEqualsClosedForm(t *testing.T) {
	p := DefaultPolicy()
	xs := []float64{math.Log(2.7), math.Log(2.8), math.Log(2.75), math.Log(3.4), math.Log(2.78)}
	ws := []float64{1, .8, .6, .9, .3}
	var obs []fitObs
	for i := range xs {
		obs = append(obs, fitObs{kind: obsA, x: xs[i], w: ws[i], g: [3]float64{1, 0, 0}})
	}
	f, err := Fit(p, obs)
	if err != nil {
		t.Fatal(err)
	}
	want := huberLocation(p, xs, ws)
	if f.Theta[0] != want || f.Theta[1] != 0 || f.Theta[2] != 0 || f.BL != p.BL0 {
		t.Fatalf("joint %v vs closed form %v", f.Theta, want)
	}
}

func TestFourDimensionsAtSixtyGiveSixty(t *testing.T) {
	ratio := math.Pow(2, 10/(50*BL0))
	if math.Abs(Rating(ARef*ratio, ARef)-60) > 1e-9 {
		t.Fatal("rating slope")
	}
	s, _, _ := ScoreA(ARef * ratio)
	if math.Abs(s-60) > 1e-9 {
		t.Fatalf("neutral 60-rated runner overall %v", s)
	}
	x, _, _ := ScoreA(2.9)
	if math.Abs(x-Rating(2.9, ARef)) > 1e-9 {
		t.Fatal("score and aerobic rating differ")
	}
}

func raceObs(id, day string, meters, seconds float64) SingleResult {
	f := features(0, 0, 0)
	f.DistanceM, f.Elapsed = f64(meters), seconds
	d, _ := time.Parse(time.DateOnly, day)
	return Single(SingleInput{WorkoutID: id, Day: day, Start: d.Add(8 * time.Hour).UnixMicro(), End: d.Add(8*time.Hour + time.Duration(seconds)*time.Second).UnixMicro(), Features: f, Effort: &Effort{Kind: "race"}})
}

func TestRaceAgingIsSmoothAndDailyExitHasNoStep(t *testing.T) {
	base := easyHistory(10, 3, 145)
	race := raceObs("m", "2026-10-11", 42195, 4*3600)
	var prev *float64
	var prevBL float64
	start, _ := time.Parse(time.DateOnly, "2026-10-11")
	for i := 0; i < 100; i++ {
		day := start.AddDate(0, 0, i).Format(time.DateOnly)
		st := CalculateState(StateInput{DatasetID: "d", Date: day, Observations: append(append([]SingleResult{}, base...), race)})
		if st.Overall.RawScore == nil {
			if i < 89 {
				t.Fatalf("day %d lost the score", i)
			}
			break
		}
		// Daily evidence leaves over its 7-day taper; with race evidence
		// fading over 28 days (policy 1.5) the handoff ramp is steeper but
		// still spread over days, never a jump.
		if prev != nil && math.Abs(*st.Overall.RawScore-*prev) > .75 {
			t.Fatalf("day %s step %.3f", day, *st.Overall.RawScore-*prev)
		}
		if i > 0 && *st.Params.BL > prevBL+1e-9 && prevBL > 1.10 || i > 0 && *st.Params.BL < prevBL-1e-9 && prevBL < 1.10 {
			t.Fatalf("bL not monotone toward the prior on day %d: %v -> %v", i, prevBL, *st.Params.BL)
		}
		prevBL = *st.Params.BL
		prev = st.Overall.RawScore
	}
}

func TestShortTestMovesSpeedNotMarathonShape(t *testing.T) {
	base := easyHistory(12, 3, 145)
	without := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-12", Observations: base})
	with := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-12", Observations: append(append([]SingleResult{}, base...), raceObs("t", "2026-10-12", 1800, 360))})
	if *with.Params.V6 <= *without.Params.V6 || with.Dimensions.Speed.Status != "estimated" {
		t.Fatalf("speed test must lift v6: %v -> %v (%s)", *without.Params.V6, *with.Params.V6, with.Dimensions.Speed.Status)
	}
	if *with.Params.BL != *without.Params.BL {
		t.Fatal("a 6-minute test must not change bL")
	}
	p5 := *with.Predictions[0].Seconds / *without.Predictions[0].Seconds
	pm := *with.Predictions[3].Seconds / *without.Predictions[3].Seconds
	if !(p5 < pm) {
		t.Fatalf("5K must improve more than marathon: %v vs %v", p5, pm)
	}
}

func TestPredictionsAndZonesAreOrdered(t *testing.T) {
	st := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-20", Observations: easyHistory(20, 3, 145)})
	last := 0.0
	for _, p := range st.Predictions {
		if p.Seconds == nil || *p.Seconds <= last || p.Range == nil || p.Range.Low > *p.Seconds || p.Range.High < *p.Seconds {
			t.Fatalf("prediction %+v", p)
		}
		last = *p.Seconds
	}
	c := Curve{VT: *st.Params.VT, V6: *st.Params.V6, BL: *st.Params.BL}
	for x := 360.0; x < 28000; x += 97 {
		if c.Distance(x+1) <= c.Distance(x) || c.Speed(x+1) > c.Speed(x)+1e-12 {
			t.Fatalf("curve not monotone at %v", x)
		}
	}
	var prevFast float64
	for _, z := range st.Zones.Zones[:4] {
		if z.SlowSpeed == nil || z.FastSpeed == nil || *z.FastSpeed <= *z.SlowSpeed || *z.FastPace >= *z.SlowPace {
			t.Fatalf("zone %+v", z)
		}
		if prevFast != 0 && math.Abs(*z.SlowSpeed-prevFast) > 1e-12 {
			t.Fatal("zones must be contiguous")
		}
		prevFast = *z.FastSpeed
	}
	z5 := st.Zones.Zones[4]
	if z5.Support != "prior_based" || z5.Schedulable {
		t.Fatalf("Z5 from the vT prior must be reference only: %+v", z5)
	}
	if st.Zones.Zones[5].SlowSpeed != nil {
		t.Fatal("Z6 needs direct sprint evidence")
	}
}

func TestZ5LevelsAndAnchorConflict(t *testing.T) {
	base := easyHistory(12, 3, 145)
	est := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-12", Observations: append(append([]SingleResult{}, base...), raceObs("t", "2026-10-12", 1800, 360))})
	if z := est.Zones.Zones[4]; z.Support != "estimated" || !z.Schedulable || *z.FastSpeed > est.Zones.Zones[4].FastRange.Low+1e-12 {
		t.Fatalf("estimated Z5: %+v", z)
	}
	sup := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-12", Observations: append(append([]SingleResult{}, base...),
		raceObs("t", "2026-10-12", 1800, 360), raceObs("u", "2026-10-05", 3300, 720))})
	if z := sup.Zones.Zones[4]; z.Support != "supported" || !z.Schedulable {
		t.Fatalf("supported Z5: %+v", z)
	}
	// A slow calibrated threshold (0.95 vT <= A) leaves Z3 empty.
	st := State{Status: "established", Freshness: "fresh", Dimensions: Dimensions{Threshold: Dimension{Status: "supported"}}}
	z := buildZones(DefaultPolicy(), &st, 3.0, Curve{VT: 3.1, V6: 3.6, BL: 1.1}, false, false)
	if z.Zones[2].Support != "conflict" || z.Zones[2].SlowSpeed != nil || z.Zones[3].SlowSpeed == nil || z.Zones[1].SlowSpeed == nil {
		t.Fatalf("anchor conflict %+v", z.Zones[2])
	}
}

func TestFreshnessAndRaceOnly(t *testing.T) {
	obs := easyHistory(5, 3, 145)
	for _, c := range []struct{ day, want string }{{"2026-10-10", "fresh"}, {"2026-10-25", "aging"}, {"2026-11-10", "stale"}, {"2026-11-20", "expired"}} {
		st := CalculateState(StateInput{DatasetID: "d", Date: c.day, Observations: obs})
		if st.Freshness != c.want {
			t.Fatalf("%s: %s", c.day, st.Freshness)
		}
	}
	st := CalculateState(StateInput{DatasetID: "d", Date: "2026-11-20", Observations: append(obs, raceObs("r", "2026-10-20", 10000, 2700))})
	if st.Freshness != "race_only" || st.Status != "preliminary" && st.Status != "race_only" {
		t.Fatalf("race only: %s %s", st.Freshness, st.Status)
	}
}

func TestSameDaySplitDoesNotAddSupport(t *testing.T) {
	one := single("a", "2026-10-01", features(10, 3, 145))
	half1 := single("b", "2026-10-01", features(5, 3, 145))
	half2 := single("c", "2026-10-01", features(5, 3, 145))
	half2.Start += 1
	s1 := CalculateState(StateInput{Date: "2026-10-01", Observations: []SingleResult{one}})
	s2 := CalculateState(StateInput{Date: "2026-10-01", Observations: []SingleResult{half1, half2}})
	if s2.Support.EffectiveWeight > s1.Support.EffectiveWeight+1e-12 || s2.Support.IndependentDays != 1 {
		t.Fatal("split runs on one day must not add support")
	}
	dup := CalculateState(StateInput{Date: "2026-10-01", Observations: []SingleResult{one, one}})
	if dup.Support.Workouts != 1 {
		t.Fatal("duplicate upload counted twice")
	}
}

func TestHotDayDoesNotRewriteAllDimensions(t *testing.T) {
	obs := easyHistory(12, 3, 145)
	hot := features(9, 2.7, 155)
	hot.TemperatureC = f64(33)
	obs = append(obs, single("hot", "2026-10-13", hot))
	before := CalculateState(StateInput{Date: "2026-10-13", Observations: obs[:12]})
	after := CalculateState(StateInput{Date: "2026-10-13", Observations: obs})
	if math.Abs(*after.Params.A / *before.Params.A - 1) > .03 {
		t.Fatalf("one hot run moved A by %.3f", *after.Params.A / *before.Params.A - 1)
	}
}

func TestImprovementRaisesAerobic(t *testing.T) {
	var obs []SingleResult
	for i, d := range days("2026-10-01", 20) {
		obs = append(obs, single(fmt.Sprintf("w%d", i), d, features(9, 3+float64(i)*.01, 145)))
	}
	a := CalculateState(StateInput{Date: "2026-10-10", Observations: obs})
	b := CalculateState(StateInput{Date: "2026-10-20", Observations: obs})
	if *b.Params.A <= *a.Params.A {
		t.Fatal("consistent efficiency gains must lift the aerobic anchor")
	}
}

func TestIndoorCannotRaiseEstablishedAbility(t *testing.T) {
	obs := easyHistory(10, 3, 145)
	in := features(9, 3.6, 145)
	in.Indoor = bptr(true)
	before := CalculateState(StateInput{Date: "2026-10-11", Observations: obs})
	after := CalculateState(StateInput{Date: "2026-10-11", Observations: append(obs, single("tm", "2026-10-11", in))})
	if *after.Params.A > *before.Params.A+1e-12 {
		t.Fatal("treadmill evidence raised the established anchor")
	}
}

// A day state is rebuilt from bounded evidence only: evidence older than the
// 90-day window or after the evaluation day changes nothing, and the input
// order changes no byte. This is what makes a bounded re-analysis equal to a
// full replay.
func TestDayStateIsBoundedAndOrderIndependent(t *testing.T) {
	obs := easyHistory(30, 3, 145)
	base := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-30", Observations: obs})
	old := single("old", "2026-07-01", features(9, 4, 140))
	future := single("future", "2026-11-05", features(9, 4, 140))
	extended := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-30", Observations: append(append([]SingleResult{old}, obs...), future)})
	reversed := append([]SingleResult(nil), obs...)
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	shuffled := CalculateState(StateInput{DatasetID: "d", Date: "2026-10-30", Observations: reversed})
	strip := func(s State) []byte { s.InputHash = ""; b, _ := json.Marshal(s); return b }
	if string(strip(base)) != string(strip(extended)) || string(strip(base)) != string(strip(shuffled)) {
		t.Fatal("day state depends on evidence outside its window or on input order")
	}
}

// An observed peak above the reference only suggests a review; it never
// changes the published single result.
func TestHRMaxPeakOnlySuggests(t *testing.T) {
	f := features(6, 3, 150)
	plain := single("a", "2026-11-01", f)
	g := *f
	g.PeakHR15 = f64(197)
	peaked := single("a", "2026-11-01", &g)
	if peaked.HRMaxSuggest == nil || *peaked.HRMaxSuggest != 197 || peaked.HR.A != plain.HR.A || peaked.HR.Score != plain.HR.Score {
		t.Fatal("peak must only suggest a review")
	}
}

func TestAgeEstimatedReferenceIsLimitedAndWider(t *testing.T) {
	f := features(9, 3, 145)
	measured := single("a", "2026-11-01", f)
	est := Single(SingleInput{WorkoutID: "b", Day: "2026-11-01", Features: f, Reference: &Reference{MaxHR: 190, RestHR: 50, MaxBasis: "age_estimated", RestBasis: "user", Hash: "age"}})
	if measured.Status != "supported" || est.Status != "limited" || est.HR.ScoreRange.High-est.HR.ScoreRange.Low <= measured.HR.ScoreRange.High-measured.HR.ScoreRange.Low {
		t.Fatalf("age-estimated reference: %s %+v", est.Status, est.HR.ScoreRange)
	}
}

func TestOrdinaryRunBest90sIsOnlyALowerBound(t *testing.T) {
	obs := easyHistory(10, 3, 145)
	for i := range obs {
		obs[i].Sprint90 = f64(3.1)
	}
	st := CalculateState(StateInput{Date: "2026-10-10", Observations: obs})
	sp := st.Dimensions.Sprint
	if sp.Status != "lower_bound_only" || sp.Rating != nil || st.Params.V90s != nil || sp.LowerBound == nil {
		t.Fatalf("ordinary 90s bests must not rate sprint: %+v", sp)
	}
	if z := st.Zones.Zones[5]; z.SlowSpeed != nil || z.Support == "conflict" {
		t.Fatalf("Z6 must stay empty without a sprint test: %+v", z)
	}
}

// Synthetic: a test counts only through its marked main segment.
func segmentedFeatures() (*wf.RunFitnessFeatures, int64, int64) {
	start := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC).UnixMicro()
	f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", DistanceM: f64(9000), Elapsed: 3000, Indoor: bptr(false), Segments: []wf.RunFitnessSegment{}, Best: []wf.RunFitnessBest{}}
	at := start + 120e6
	for i := 0; i < 16; i++ {
		speed := 2.6 // warm-up and cool-down
		if i >= 3 && i < 13 {
			speed = 3.8 // 30 minute main segment
		}
		f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: at, End: at + 180e6, Seconds: 180, Speed: speed, HR: 160, Coverage: 1})
		at += 180e6
	}
	return f, start, start + 3000e6
}

func TestTestsNeedMainSegment(t *testing.T) {
	f, start, end := segmentedFeatures()
	in := SingleInput{WorkoutID: "t", Day: "2026-11-01", Start: start, End: end, Features: f}
	in.Effort = &Effort{Kind: "threshold_test"}
	r := Single(in)
	if r.Race != nil || !contains(r.Reasons, "effort_segment_required") {
		t.Fatalf("whole-record test accepted: %+v", r.Race)
	}
	in.Effort = &Effort{Kind: "maximal_time_trial", Segment: &EffortSegment{StartOffset: 120 + 3*180, Duration: 1800, Protocol: "rai.tt30/1"}}
	r = Single(in)
	if r.Race == nil || r.Race.Basis != "main_segment" || r.Race.Seconds != 1800 || math.Abs(r.Race.DistanceM-3.8*1800) > 1e-6 || r.Race.Status != "supported" {
		t.Fatalf("%+v", r.Race)
	}
	in.Effort = &Effort{Kind: "controlled_threshold", Segment: &EffortSegment{StartOffset: 120 + 3*180, Duration: 1500, Protocol: "rai.controlled25/1"}}
	if r = Single(in); r.Race != nil || !contains(r.Reasons, "controlled_effort_not_maximal") {
		t.Fatalf("controlled run became a performance: %+v", r.Race)
	}
	in.Effort = &Effort{Kind: "maximal_time_trial", Segment: &EffortSegment{StartOffset: 2900, Duration: 1800, Protocol: "rai.tt30/1"}}
	if r = Single(in); r.Race != nil {
		t.Fatal("segment outside the Workout accepted")
	}
	in.Effort = &Effort{Kind: "race"}
	if r = Single(in); r.Race == nil || r.Race.Basis != "whole_workout" {
		t.Fatalf("%+v", r.Race)
	}
}

// An extreme-weather race may establish ability but never raise any anchor of
// an ability supported by unrestricted evidence, nor make vT look calibrated.
func TestExtremeWeatherRaceCannotRaiseAbility(t *testing.T) {
	obs := easyHistory(10, 3, 145)
	race := func(temp float64) SingleResult {
		r := raceObs("race", "2026-10-11", 10000, 1800)
		f := features(0, 0, 0)
		f.DistanceM, f.Elapsed, f.TemperatureC = f64(10000), 1800, f64(temp)
		d, _ := time.Parse(time.DateOnly, "2026-10-11")
		r = Single(SingleInput{WorkoutID: "race", Day: "2026-10-11", Start: d.Add(8 * time.Hour).UnixMicro(), End: d.Add(8*time.Hour + 1800*time.Second).UnixMicro(), Features: f, Effort: &Effort{Kind: "race"}})
		if r.Race == nil {
			t.Fatal("race not scored")
		}
		return r
	}
	before := CalculateState(StateInput{Date: "2026-10-11", Observations: obs})
	hot := race(33)
	if !hot.NoUpgrade {
		t.Fatal("33 C race not restricted")
	}
	after := CalculateState(StateInput{Date: "2026-10-11", Observations: append(append([]SingleResult(nil), obs...), hot)})
	for name, v := range map[string][2]float64{"A": {*before.Params.A, *after.Params.A}, "vT": {*before.Params.VT, *after.Params.VT}, "v6": {*before.Params.V6, *after.Params.V6}} {
		if v[1] > v[0]*(1+1e-9) {
			t.Fatalf("hot race raised %s from %.4f to %.4f", name, v[0], v[1])
		}
	}
	if after.Overall.Score != nil && before.Overall.Score != nil && *after.Overall.Score > *before.Overall.Score {
		t.Fatalf("hot race raised the overall score %.2f → %.2f", *before.Overall.Score, *after.Overall.Score)
	}
	if after.Dimensions.Threshold.Status == "calibrated" || after.Dimensions.Threshold.Status == "supported" {
		t.Fatalf("dropped hot race calibrated the threshold dimension: %s", after.Dimensions.Threshold.Status)
	}
	// Nor does the dropped race make the 10K prediction direct or target
	// eligible (dropped-races-not-calibrating applies to predictions too).
	for _, pr := range after.Predictions {
		if pr.Distance == "10k" && (pr.Support == "direct" || pr.TargetEligible) {
			t.Fatalf("dropped hot race made the 10K prediction %s (eligible=%v)", pr.Support, pr.TargetEligible)
		}
	}
	// The same race in mild weather is unrestricted and lifts vT.
	mild := CalculateState(StateInput{Date: "2026-10-11", Observations: append(append([]SingleResult(nil), obs...), race(15))})
	direct := false
	for _, pr := range mild.Predictions {
		direct = direct || pr.Distance == "10k" && pr.Support == "direct"
	}
	if !direct {
		t.Fatal("a kept 10K race no longer makes the 10K prediction direct")
	}
	if *mild.Params.VT <= *before.Params.VT {
		t.Fatal("mild-weather race no longer informs vT")
	}
	// Without unrestricted evidence the hot race still establishes a value.
	alone := CalculateState(StateInput{Date: "2026-10-11", Observations: []SingleResult{hot}})
	if alone.Params.VT == nil {
		t.Fatalf("hot race alone established nothing: %s %v", alone.Status, alone.Reasons)
	}
}

func TestMixedEvidenceFreshnessMatchesReevaluation(t *testing.T) {
	observations := append(easyHistory(5, 3, 145), raceObs("r", "2026-10-15", 10000, 2700))
	published := CalculateState(StateInput{Date: "2026-10-15", Observations: observations})
	legacy := published
	legacy.LatestDailyDay, legacy.DailyValidUntil, legacy.LatestRaceDay, legacy.RaceValidUntil = "", "", "", ""
	for _, day := range []string{"2026-10-19", "2026-10-20", "2026-11-02", "2026-11-03", "2026-11-15", "2026-11-16", "2027-03-01"} {
		recomputed := CalculateState(StateInput{Date: day, Observations: observations})
		for _, original := range []State{published, legacy} {
			projected := Freshen(original, day)
			if projected.Freshness != recomputed.Freshness {
				t.Fatalf("%s: projected %s, recomputed %s", day, projected.Freshness, recomputed.Freshness)
			}
			if projected.Freshness != "fresh" && projected.Freshness != "aging" {
				for _, z := range projected.Zones.Zones {
					if z.Schedulable {
						t.Fatalf("%s: stale daily anchor scheduled %s", day, z.Name)
					}
				}
			}
		}
	}
}

func TestLongDistanceFitUsesTheConfiguredGrid(t *testing.T) {
	obs := []fitObs{{kind: obsRace, x: math.Log(3.3), sigma: .04, w: 1, duration: 5400, bLDependent: true}}
	for _, step := range []float64{.001, .002, .007} {
		p := DefaultPolicy()
		p.BLStep = step
		fit, err := Fit(p, obs)
		if err != nil || fit.BL < p.BLDomain[0] || fit.BL > p.BLDomain[1] {
			t.Fatalf("step %g: bL %g, %v", step, fit.BL, err)
		}
		k := (fit.BL - p.BLDomain[0]) / step
		if fit.BL != p.BLDomain[1] && math.Abs(k-math.Round(k)) > 1e-9 {
			t.Fatalf("step %g: bL %g outside grid", step, fit.BL)
		}
	}
	for _, step := range []float64{0, -.001, 1e-15, math.Inf(1), math.NaN()} {
		p := DefaultPolicy()
		p.BLStep = step
		if _, err := Fit(p, obs); err == nil {
			t.Fatalf("accepted step %g", step)
		}
	}
}

// A complete personal reference (for example a user-set HRmax saved before the
// run) uses the ±10 bpm HRmax sensitivity; only an estimated reference widens
// it to the age-estimated ±12 bpm and limits the run.
func TestCompleteReferenceUsesMeasuredMaxSensitivity(t *testing.T) {
	p := DefaultPolicy()
	if p.MaxSensitivity != 10 || p.AgeMaxSensitive != 12 {
		t.Fatalf("HRmax sensitivities changed: %v/%v", p.MaxSensitivity, p.AgeMaxSensitive)
	}
	f := features(9, 3, 145)
	run := func(ref Reference) SingleResult {
		return Single(SingleInput{WorkoutID: "w", Day: "2026-11-01", Features: f, Reference: &ref})
	}
	complete := run(Reference{MaxHR: 190, RestHR: 50, MaxBasis: "measured", RestBasis: "user", Hash: "c"})
	estimated := run(Reference{MaxHR: 190, RestHR: 50, MaxBasis: "measured", RestBasis: "user", Hash: "e", Estimated: true})
	age := run(Reference{MaxHR: 190, RestHR: 50, MaxBasis: "age_estimated", RestBasis: "user", Hash: "a"})
	measured := single("m", "2026-11-01", f)
	if complete.HR == nil || estimated.HR == nil || age.HR == nil || measured.HR == nil {
		t.Fatal("expected HR results")
	}
	if complete.HR.ScoreRange != measured.HR.ScoreRange || complete.Status != "supported" || slices.Contains(complete.Reasons, "hr_reference_estimated") {
		t.Fatalf("complete reference: %s %v %+v", complete.Status, complete.Reasons, complete.HR.ScoreRange)
	}
	if estimated.HR.ScoreRange != age.HR.ScoreRange || estimated.Status != "limited" || !slices.Contains(estimated.Reasons, "hr_reference_estimated") {
		t.Fatalf("estimated reference: %s %v %+v", estimated.Status, estimated.Reasons, estimated.HR.ScoreRange)
	}
	if estimated.HR.ScoreRange.High-estimated.HR.ScoreRange.Low <= complete.HR.ScoreRange.High-complete.HR.ScoreRange.Low {
		t.Fatalf("estimated range must be wider: %+v vs %+v", estimated.HR.ScoreRange, complete.HR.ScoreRange)
	}
}
