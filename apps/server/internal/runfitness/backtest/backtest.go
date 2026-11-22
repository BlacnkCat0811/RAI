// Package backtest replays running fitness v1 under candidate policies and
// scores each policy by how well the pre-run long-term state predicts what
// the next Workout actually showed. It is an offline research tool: pure, no
// database, clock, network or filesystem, and it must never be imported by
// the API, the Worker or storage.
//
// Two self-supervised targets are used:
//
//   - Heart rate: for every steady segment of Workout W that the reference
//     policy accepts, the state as of the end of the local day before W
//     (production's pre-run reference) predicts the segment's heart rate
//     from its flat speed, by inverting A = v*(0.70/r)^beta. Every ordinary
//     run supplies targets, so this calibrates the evidence windows, decay,
//     beta and quality weights.
//   - Race time: for every confirmed whole-workout race, the same pre-run
//     state's prediction for the matching distance is compared with the
//     elapsed time. Races are rare; they speak to the curve shape (bL), not
//     to the daily evidence parameters.
//
// Heart rate changes through a run. A candidate's A is the efficiency at
// its reference running time tRef; a window at running time t is predicted
// from the apparent A/adj(t) of the candidate's own running-time adjustment
// (rf.DriftAdjustment, 1 when disabled), plus a drift term kappa*(t - tRef):
// kappa (bpm per minute) is the within-run slope, on running time, of the
// residuals that candidate left on earlier Workouts only (walk-forward). A
// candidate whose running-time model is wrong leaves a trend that kappa can
// only fit linearly.
//
// The 0.70 reference intensity and the reference running time set A's
// scale, which heart rate cannot identify: a candidate that only moves the
// scale shifts every prediction by a near-constant bias. Compare therefore
// ranks on the calibrated WorkoutMAE, after removing the candidate's own
// train-period mean workout error, and reports the raw error beside it.
//
// The target set is fixed by the reference policy, not by the candidate, so a
// candidate cannot look better by excluding hard segments; candidates are
// compared only on targets that every candidate predicted.
package backtest

import (
	"fmt"
	"math"
	"sort"
	"time"

	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

// Workout is one replayable run: neutral features plus the heart-rate
// reference and effort label in effect for it.
type Workout struct {
	ID                string
	Day               string // local civil day, YYYY-MM-DD
	Start, End        int64  // microseconds
	KnownAt           int64
	SourceEpoch       string
	Features          *wf.RunFitnessFeatures
	Reference         *rf.Reference
	ReferenceConflict bool
	Effort            *rf.Effort
}

// Candidate is one named policy to replay.
type Candidate struct {
	Name   string
	Policy rf.Policy
}

// SegmentKey identifies one heart-rate target.
type SegmentKey struct {
	WorkoutID string
	Start     int64
}

// Residual is one heart-rate target and its prediction (bpm).
type Residual struct {
	Key          SegmentKey
	Day          string
	FlatSpeed    float64
	HR           float64
	PredictedHR  float64
	PredictedHRR float64
	StateStatus  string
	// TemperatureC is the Workout's recorded temperature (nil when missing),
	// for seasonal breakdowns.
	TemperatureC *float64
	// Minutes is the running time at the segment midpoint; Route is
	// small_loop, open or unknown (route bounding box).
	Minutes float64
	Route   string
}

func (r Residual) Error() float64 { return r.HR - r.PredictedHR }

// RaceResidual is one confirmed race against the pre-run prediction.
type RaceResidual struct {
	WorkoutID string
	Day       string
	Distance  string
	Actual    float64 // seconds
	Predicted float64 // seconds
	Support   string
}

// LogError is ln(predicted/actual): positive means the model was too slow.
func (r RaceResidual) LogError() float64 { return math.Log(r.Predicted / r.Actual) }

// Run is one candidate's replay over the whole history.
type Run struct {
	Name       string
	ConfigHash string
	// Targets is the number of reference-policy heart-rate targets; Missing
	// counts those without a usable pre-run state under this candidate.
	Targets   int
	Missing   int
	Residuals map[SegmentKey]Residual
	Races     []RaceResidual
	// RaceTargets counts confirmed whole-workout races seen.
	RaceTargets int
	// Kappa is the drift slope used for the last predicted Workout.
	Kappa float64
	// Singles and DayScores support the stability metrics: every
	// heart-rate single (day, score, used window scores and minutes) and
	// the long-term score at the end of each Workout day.
	Singles   []SingleTrace
	DayScores map[string]float64
}

// SingleTrace is one heart-rate single of a candidate.
type SingleTrace struct {
	WorkoutID string
	Day       string
	Score     float64
	Windows   []WindowTrace
	// Short is the score of the same run cut to its windows that end within
	// ShortRunSeconds, for runs of at least LongRunSeconds (nil otherwise).
	Short *float64
}

// Run-length invariance: a long run's single score should not change much
// when only its first part is scored.
const (
	ShortRunSeconds = 900
	LongRunSeconds  = 2400
)

// WindowTrace is one used window: running minutes and its own score.
type WindowTrace struct {
	Minutes, Score float64
}

// SmallLoopExtentM: routes whose bounding box fits in this are small loops.
const SmallLoopExtentM = 400

func routeKind(f *wf.RunFitnessFeatures) string {
	switch {
	case f == nil || f.RouteExtentM == nil:
		return "unknown"
	case *f.RouteExtentM <= SmallLoopExtentM:
		return "small_loop"
	}
	return "open"
}

type target struct {
	key     SegmentKey
	speed   float64
	hr      float64
	minutes float64
	// adj is the candidate's running-time adjustment of this window's A
	// (rf.DriftAdjustment): the apparent A at this time is A/adj.
	adj float64
}

// Evaluate replays one candidate. reference fixes the target set (normally
// rf.DefaultPolicy()).
func Evaluate(reference rf.Policy, c Candidate, workouts []Workout) (Run, error) {
	ws := append([]Workout(nil), workouts...)
	sort.SliceStable(ws, func(i, j int) bool {
		if ws[i].Start != ws[j].Start {
			return ws[i].Start < ws[j].Start
		}
		return ws[i].ID < ws[j].ID
	})
	days := make([]int, len(ws))
	for i, w := range ws {
		d, err := dayNumber(w.Day)
		if err != nil {
			return Run{}, fmt.Errorf("workout %s: %w", w.ID, err)
		}
		days[i] = d
	}
	singles := make([]rf.SingleResult, len(ws))
	for i, w := range ws {
		singles[i] = rf.SingleWithPolicy(c.Policy, input(w))
	}
	run := Run{Name: c.Name, ConfigHash: rf.Hash(c.Policy), Residuals: map[SegmentKey]Residual{}, DayScores: map[string]float64{}}
	horizon := max(c.Policy.RaceWindow, c.Policy.DailyWindow) + 1
	states := map[int]rf.State{}
	stateFor := func(day int) rf.State {
		if s, ok := states[day]; ok {
			return s
		}
		var obs []rf.SingleResult
		for i := range ws {
			if days[i] <= day && days[i] > day-horizon {
				obs = append(obs, singles[i])
			}
		}
		s := rf.CalculateStateWithPolicy(c.Policy, rf.StateInput{DatasetID: "backtest", Date: dayString(day), View: "revised", Observations: obs})
		states[day] = s
		return s
	}
	// Target speeds are read as the candidate does, so its A and the target
	// speeds share one speed scale, and each target carries the candidate's
	// own running-time adjustment (its A is the efficiency at its reference
	// running time).
	own := make([][]target, len(ws))
	for i, w := range ws {
		own[i] = targets(reference, c.Policy, w)
	}
	// resid holds, per already-predicted Workout, its targets with hr
	// replaced by the residual before the drift term, so kappa is the
	// running-time trend the candidate's own model leaves, walk-forward.
	resid := make([][]target, len(ws))
	tRef := c.Policy.DriftTRef / 60
	for i, w := range ws {
		pre := days[i] - 1
		ts := own[i]
		run.Targets += len(ts)
		race := wholeRace(w)
		if race {
			run.RaceTargets++
		}
		if len(ts) == 0 && !race {
			continue
		}
		st := stateFor(pre)
		a := st.Params.A
		kappa := driftSlope(resid[:i], days[:i], days[i])
		run.Kappa = kappa
		for _, t := range ts {
			if a == nil || !(*a > 0) || w.Reference == nil {
				run.Missing++
				continue
			}
			ref := *w.Reference
			r := rf.RefIntensity * math.Pow(t.speed*t.adj / *a, 1/c.Policy.Beta)
			base := ref.RestHR + r*(ref.MaxHR-ref.RestHR)
			run.Residuals[t.key] = Residual{Key: t.key, Day: w.Day, FlatSpeed: t.speed, HR: t.hr,
				PredictedHR: base + kappa*(t.minutes-tRef), PredictedHRR: r, StateStatus: st.Status,
				TemperatureC: w.Features.TemperatureC, Minutes: t.minutes, Route: routeKind(w.Features)}
			rt := t
			rt.hr = t.hr - base
			resid[i] = append(resid[i], rt)
		}
		if race {
			d, sec := *w.Features.DistanceM, w.Features.Elapsed
			for _, p := range st.Predictions {
				if p.Seconds == nil || math.Abs(p.DistanceM-d)/d > .03 {
					continue
				}
				run.Races = append(run.Races, RaceResidual{WorkoutID: w.ID, Day: w.Day, Distance: p.Distance, Actual: sec, Predicted: *p.Seconds, Support: p.Support})
			}
		}
	}
	for i, w := range ws {
		s := singles[i]
		if s.HR == nil || w.Effort != nil {
			continue
		}
		tr := SingleTrace{WorkoutID: w.ID, Day: w.Day, Score: s.HR.Score, Short: shortScore(c.Policy, w)}
		for _, u := range s.HR.Segments {
			if u.Status == "used" && u.A != nil {
				sc, _, _ := rf.ScoreA(*u.A)
				tr.Windows = append(tr.Windows, WindowTrace{Minutes: float64(u.Start-w.Start)/6e7 + u.Seconds/120, Score: sc})
			}
		}
		run.Singles = append(run.Singles, tr)
		if st := stateFor(days[i]); st.Overall.Score != nil {
			run.DayScores[w.Day] = *st.Overall.Score
		}
	}
	return run, nil
}

// driftSlope is the within-run least-squares slope (bpm per minute) of
// heart rate on running time, controlling for speed, over the targets of
// Workouts on days before day. It needs at least three Workouts with three
// targets each, else it is 0.
func driftSlope(prior [][]target, days []int, day int) float64 {
	var xs [][2]float64
	var ys []float64
	runs := 0
	for i, ts := range prior {
		if days[i] >= day || len(ts) < 3 {
			continue
		}
		var mv, mt, mh float64
		for _, t := range ts {
			mv, mt, mh = mv+t.speed, mt+t.minutes, mh+t.hr
		}
		n := float64(len(ts))
		for _, t := range ts {
			xs = append(xs, [2]float64{t.speed - mv/n, t.minutes - mt/n})
			ys = append(ys, t.hr-mh/n)
		}
		runs++
	}
	if runs < 3 {
		return 0
	}
	var a, b, c, d, e float64
	for k, x := range xs {
		a += x[0] * x[0]
		b += x[0] * x[1]
		c += x[1] * x[1]
		d += x[0] * ys[k]
		e += x[1] * ys[k]
	}
	if c < 1e-12 {
		return 0
	}
	det := a*c - b*b
	if a < 1e-12 || math.Abs(det) < 1e-12*a*c {
		return e / c // no usable speed variation: time only
	}
	return (a*e - b*d) / det
}

// shortScore is the single score of w's windows that end within
// ShortRunSeconds of running, for runs of at least LongRunSeconds.
func shortScore(p rf.Policy, w Workout) *float64 {
	if w.Features == nil || w.Features.RunningSeconds < LongRunSeconds {
		return nil
	}
	f := *w.Features
	f.Segments = nil
	for _, seg := range w.Features.Segments {
		if seg.RunningAt+seg.Seconds <= ShortRunSeconds {
			f.Segments = append(f.Segments, seg)
		}
	}
	in := input(w)
	in.Features = &f
	if s := rf.SingleWithPolicy(p, in); s.HR != nil {
		return &s.HR.Score
	}
	return nil
}

func input(w Workout) rf.SingleInput {
	return rf.SingleInput{WorkoutID: w.ID, Day: w.Day, Start: w.Start, End: w.End, KnownAt: w.KnownAt, SourceEpoch: w.SourceEpoch, Features: w.Features,
		Reference: w.Reference, ReferenceConflict: w.ReferenceConflict, Effort: w.Effort}
}

// targets are the steady segments the reference policy uses (a candidate
// cannot drop hard ones), each with the speed and running-time adjustment
// that policy speed reads for it (rf.SegmentGrade, rf.DriftAdjustment) and
// its running time.
func targets(reference, speed rf.Policy, w Workout) []target {
	if w.Features == nil || w.Reference == nil || w.ReferenceConflict {
		return nil
	}
	s := rf.SingleWithPolicy(reference, input(w))
	if s.HR == nil {
		return nil
	}
	used := map[[2]int64]bool{}
	for _, u := range s.HR.Segments {
		if u.Status == "used" {
			used[[2]int64{u.Start, u.End}] = true
		}
	}
	indoor := w.Features.Indoor != nil && *w.Features.Indoor
	var out []target
	for _, seg := range w.Features.Segments {
		if !used[[2]int64{seg.Start, seg.End}] {
			continue
		}
		v := rf.SegmentGrade(speed, seg, indoor).Speed
		out = append(out, target{SegmentKey{w.ID, seg.Start}, v, seg.HR, (seg.RunningAt + seg.Seconds/2) / 60, rf.DriftAdjustment(speed, seg)})
	}
	return out
}

func wholeRace(w Workout) bool {
	return w.Effort != nil && w.Effort.Kind == "race" && w.Effort.Segment == nil && w.Features != nil &&
		w.Features.DistanceM != nil && *w.Features.DistanceM > 0 && w.Features.Elapsed > 0
}

// Metrics summarise one run over a fixed set of targets.
type Metrics struct {
	Segments int `json:"segments"`
	Workouts int `json:"workouts"`
	// WorkoutMAE is the mean absolute per-workout mean error (bpm), the
	// primary score: segments of one run share that day's form and are not
	// independent.
	WorkoutMAE float64 `json:"workoutMAE"`
	SegmentMAE float64 `json:"segmentMAE"`
	RMSE       float64 `json:"rmse"`
	Bias       float64 `json:"bias"` // mean(actual-predicted), bpm
	// SlopePer10HRR is the least-squares slope of the error against the
	// predicted %HRR, per 0.10 HRR. A non-zero slope means easy and hard runs
	// disagree systematically (beta is wrong). Regressing on the prediction,
	// which depends only on speed, avoids regression-to-the-mean bias.
	SlopePer10HRR float64 `json:"slopePer10HRR"`
	// RunSlopePer10HRR is the same slope over per-Workout means: averaging
	// a run's windows averages out speed noise (grade, GPS) that otherwise
	// attenuates the window-level slope and favours a larger beta.
	RunSlopePer10HRR float64 `json:"runSlopePer10HRR"`
	Races            int     `json:"races"`
	RaceMAPE         float64 `json:"raceMAPE"` // mean |ln(pred/actual)| x100
	RaceBias         float64 `json:"raceBias"` // mean ln(pred/actual) x100
	// CalibratedWorkoutMAE (Compare only) is WorkoutMAE after subtracting
	// the candidate's train-period mean workout error, so a pure scale
	// shift neither wins nor loses.
	CalibratedWorkoutMAE float64 `json:"calibratedWorkoutMAE"`
}

// Filter selects targets by day; nil keeps all.
type Filter func(day string) bool

// Summarize scores a run on the given keys (nil: all of its residuals).
func Summarize(run Run, keys []SegmentKey, keep Filter) Metrics {
	return SummarizeWhere(run, keys, keep, nil)
}

// SummarizeWhere is Summarize restricted to residuals accepted by where (nil
// keeps all); races are filtered by day only.
func SummarizeWhere(run Run, keys []SegmentKey, keep Filter, where func(Residual) bool) Metrics {
	if keys == nil {
		keys = CommonKeys([]Run{run}) // sorted, so sums are reproducible
	}
	var rs []Residual
	for _, k := range keys {
		if r, ok := run.Residuals[k]; ok {
			rs = append(rs, r)
		}
	}
	var m Metrics
	byWorkout := map[string][]float64{}
	byWorkoutHRR := map[string][]float64{}
	var sx, sy, sxx, sxy, abs, sq float64
	for _, r := range rs {
		if keep != nil && !keep(r.Day) || where != nil && !where(r) {
			continue
		}
		e := r.Error()
		m.Segments++
		abs += math.Abs(e)
		sq += e * e
		m.Bias += e
		byWorkout[r.Key.WorkoutID] = append(byWorkout[r.Key.WorkoutID], e)
		byWorkoutHRR[r.Key.WorkoutID] = append(byWorkoutHRR[r.Key.WorkoutID], r.PredictedHRR)
		x := r.PredictedHRR * 10
		sx, sy, sxx, sxy = sx+x, sy+e, sxx+x*x, sxy+x*e
	}
	if m.Segments > 0 {
		n := float64(m.Segments)
		m.SegmentMAE, m.RMSE, m.Bias = abs/n, math.Sqrt(sq/n), m.Bias/n
		if den := n*sxx - sx*sx; den > 1e-12 {
			m.SlopePer10HRR = (n*sxy - sx*sy) / den
		}
	}
	var rx, ry, rxx, rxy float64
	ids := make([]string, 0, len(byWorkout))
	for id := range byWorkout {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		es := byWorkout[id]
		mean := 0.0
		for _, e := range es {
			mean += e
		}
		mean /= float64(len(es))
		m.WorkoutMAE += math.Abs(mean)
		x := 0.0
		for _, p := range byWorkoutHRR[id] {
			x += p * 10
		}
		x /= float64(len(byWorkoutHRR[id]))
		rx, ry, rxx, rxy = rx+x, ry+mean, rxx+x*x, rxy+x*mean
	}
	if n := float64(len(byWorkout)); n > 2 {
		if den := n*rxx - rx*rx; den > 1e-12 {
			m.RunSlopePer10HRR = (n*rxy - rx*ry) / den
		}
	}
	m.Workouts = len(byWorkout)
	if m.Workouts > 0 {
		m.WorkoutMAE /= float64(m.Workouts)
	}
	for _, r := range run.Races {
		if keep != nil && !keep(r.Day) {
			continue
		}
		m.Races++
		m.RaceMAPE += math.Abs(r.LogError()) * 100
		m.RaceBias += r.LogError() * 100
	}
	if m.Races > 0 {
		m.RaceMAPE /= float64(m.Races)
		m.RaceBias /= float64(m.Races)
	}
	return m
}

// CommonKeys are the heart-rate targets every run predicted, sorted.
func CommonKeys(runs []Run) []SegmentKey {
	out := []SegmentKey{}
	if len(runs) == 0 {
		return out
	}
	for k := range runs[0].Residuals {
		all := true
		for _, r := range runs[1:] {
			if _, ok := r.Residuals[k]; !ok {
				all = false
				break
			}
		}
		if all {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WorkoutID != out[j].WorkoutID {
			return out[i].WorkoutID < out[j].WorkoutID
		}
		return out[i].Start < out[j].Start
	})
	return out
}

// Stability summarises how much a candidate's outputs move, independent of
// the heart-rate targets.
type Stability struct {
	// WithinRunSD is the mean, over runs with at least four used windows,
	// of the window scores' SD after removing a linear running-time trend:
	// window noise (grade, GPS, heart rate) that the run median must absorb.
	WithinRunSD float64 `json:"withinRunDetrendedSD"`
	WithinRuns  int     `json:"withinRuns"`
	// SingleMAD is the median absolute change between consecutive ordinary
	// single scores at most 7 days apart.
	SingleMAD float64 `json:"singleRunMedianAbsChange"`
	// MaxDayJump is the largest change of the long-term score between
	// consecutive Workout days.
	MaxDayJump float64 `json:"maxLongTermDayJump"`
	// RunLengthBias is the mean, over long runs (SingleTrace.Short), of the
	// first-part score minus the whole-run score: positive when early
	// windows make short runs score higher than long ones.
	RunLengthBias float64 `json:"runLengthBias"`
	RunLengthRuns int     `json:"runLengthRuns"`
}

// StabilityOf scores the runs on days kept by keep (nil: all).
func StabilityOf(run Run, keep Filter) Stability {
	var st Stability
	var sds, changes []float64
	var prev *SingleTrace
	for i := range run.Singles {
		t := &run.Singles[i]
		if keep != nil && !keep(t.Day) {
			continue
		}
		if len(t.Windows) >= 4 {
			sds = append(sds, detrendedSD(t.Windows))
		}
		if t.Short != nil {
			st.RunLengthBias += *t.Short - t.Score
			st.RunLengthRuns++
		}
		if prev != nil {
			a, _ := dayNumber(prev.Day)
			b, _ := dayNumber(t.Day)
			if b-a <= 7 {
				changes = append(changes, math.Abs(t.Score-prev.Score))
			}
		}
		prev = t
	}
	for _, x := range sds {
		st.WithinRunSD += x / float64(len(sds))
	}
	st.WithinRuns = len(sds)
	if st.RunLengthRuns > 0 {
		st.RunLengthBias /= float64(st.RunLengthRuns)
	}
	if len(changes) > 0 {
		sort.Float64s(changes)
		st.SingleMAD = changes[len(changes)/2]
		if len(changes)%2 == 0 {
			st.SingleMAD = (changes[len(changes)/2-1] + changes[len(changes)/2]) / 2
		}
	}
	days := make([]string, 0, len(run.DayScores))
	for d := range run.DayScores {
		if keep == nil || keep(d) {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	for i := 1; i < len(days); i++ {
		st.MaxDayJump = math.Max(st.MaxDayJump, math.Abs(run.DayScores[days[i]]-run.DayScores[days[i-1]]))
	}
	return st
}

func detrendedSD(ws []WindowTrace) float64 {
	var mx, my float64
	for _, w := range ws {
		mx, my = mx+w.Minutes, my+w.Score
	}
	n := float64(len(ws))
	mx, my = mx/n, my/n
	var sxy, sxx float64
	for _, w := range ws {
		sxy += (w.Minutes - mx) * (w.Score - my)
		sxx += (w.Minutes - mx) * (w.Minutes - mx)
	}
	b := 0.0
	if sxx > 1e-12 {
		b = sxy / sxx
	}
	var ss float64
	for _, w := range ws {
		e := w.Score - my - b*(w.Minutes-mx)
		ss += e * e
	}
	return math.Sqrt(ss / (n - 2))
}

// CandidateReport is one candidate's train and test scores.
type CandidateReport struct {
	Name       string    `json:"name"`
	ConfigHash string    `json:"configHash"`
	Coverage   float64   `json:"coverage"` // predicted / reference targets
	Train      Metrics   `json:"train"`
	Test       Metrics   `json:"test"`
	Stability  Stability `json:"testStability"`
}

// Report is a walk-forward comparison: the winner is chosen by the train
// CalibratedWorkoutMAE only (days before Split) and judged on later days.
type Report struct {
	Split      string            `json:"split"`
	CommonKeys int               `json:"commonTargets"`
	Best       string            `json:"best"`
	Candidates []CandidateReport `json:"candidates"`
}

// Compare replays every candidate and selects on the train period. Ties keep
// the earlier candidate, so list the incumbent policy first.
func Compare(reference rf.Policy, candidates []Candidate, workouts []Workout, split string) (Report, error) {
	if len(candidates) == 0 {
		return Report{}, fmt.Errorf("backtest: no candidates")
	}
	if _, err := dayNumber(split); err != nil {
		return Report{}, err
	}
	runs := make([]Run, len(candidates))
	for i, c := range candidates {
		r, err := Evaluate(reference, c, workouts)
		if err != nil {
			return Report{}, err
		}
		runs[i] = r
	}
	keys := CommonKeys(runs)
	train := func(d string) bool { return d < split }
	test := func(d string) bool { return d >= split }
	rep := Report{Split: split, CommonKeys: len(keys)}
	best := math.Inf(1)
	for _, r := range runs {
		cr := CandidateReport{Name: r.Name, ConfigHash: r.ConfigHash, Train: Summarize(r, keys, train), Test: Summarize(r, keys, test), Stability: StabilityOf(r, test)}
		if r.Targets > 0 {
			cr.Coverage = float64(len(r.Residuals)) / float64(r.Targets)
		}
		trainMeans := workoutMeans(r, keys, train)
		offset := 0.0
		for _, e := range trainMeans {
			offset += e / float64(len(trainMeans))
		}
		cr.Train.CalibratedWorkoutMAE = meanAbsAround(trainMeans, offset)
		cr.Test.CalibratedWorkoutMAE = meanAbsAround(workoutMeans(r, keys, test), offset)
		if cr.Train.Workouts > 0 && cr.Train.CalibratedWorkoutMAE < best-1e-12 {
			best, rep.Best = cr.Train.CalibratedWorkoutMAE, r.Name
		}
		rep.Candidates = append(rep.Candidates, cr)
	}
	return rep, nil
}

// workoutMeans are the per-Workout mean errors over keys on kept days, in
// Workout ID order.
func workoutMeans(run Run, keys []SegmentKey, keep Filter) []float64 {
	sum, n := map[string]float64{}, map[string]int{}
	for _, k := range keys {
		r, ok := run.Residuals[k]
		if !ok || keep != nil && !keep(r.Day) {
			continue
		}
		sum[k.WorkoutID] += r.Error()
		n[k.WorkoutID]++
	}
	ids := make([]string, 0, len(sum))
	for id := range sum {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]float64, len(ids))
	for i, id := range ids {
		out[i] = sum[id] / float64(n[id])
	}
	return out
}

func meanAbsAround(xs []float64, offset float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	total := 0.0
	for _, x := range xs {
		total += math.Abs(x - offset)
	}
	return total / float64(len(xs))
}

var epoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func dayNumber(day string) (int, error) {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0, fmt.Errorf("backtest: invalid day %q", day)
	}
	return int(t.Sub(epoch).Hours() / 24), nil
}

func dayString(n int) string { return epoch.AddDate(0, 0, n).Format(time.DateOnly) }
