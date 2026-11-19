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
}

type target struct {
	key   SegmentKey
	speed float64
	hr    float64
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
	run := Run{Name: c.Name, ConfigHash: rf.Hash(c.Policy), Residuals: map[SegmentKey]Residual{}}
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
	for i, w := range ws {
		pre := days[i] - 1
		ts := targets(reference, w)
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
		for _, t := range ts {
			if a == nil || !(*a > 0) || w.Reference == nil {
				run.Missing++
				continue
			}
			ref := *w.Reference
			r := rf.RefIntensity * math.Pow(t.speed / *a, 1/c.Policy.Beta)
			run.Residuals[t.key] = Residual{Key: t.key, Day: w.Day, FlatSpeed: t.speed, HR: t.hr,
				PredictedHR: ref.RestHR + r*(ref.MaxHR-ref.RestHR), PredictedHRR: r, StateStatus: st.Status, TemperatureC: w.Features.TemperatureC}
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
	return run, nil
}

func input(w Workout) rf.SingleInput {
	return rf.SingleInput{WorkoutID: w.ID, Day: w.Day, Start: w.Start, End: w.End, KnownAt: w.KnownAt, SourceEpoch: w.SourceEpoch, Features: w.Features,
		Reference: w.Reference, ReferenceConflict: w.ReferenceConflict, Effort: w.Effort}
}

// targets are the steady segments the reference policy uses, with the speed
// the model itself would read for them (flat speed outdoors when known).
func targets(reference rf.Policy, w Workout) []target {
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
		v := seg.Speed
		if !indoor && seg.FlatSpeed != nil {
			v = *seg.FlatSpeed
		}
		out = append(out, target{SegmentKey{w.ID, seg.Start}, v, seg.HR})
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
	Races         int     `json:"races"`
	RaceMAPE      float64 `json:"raceMAPE"` // mean |ln(pred/actual)| x100
	RaceBias      float64 `json:"raceBias"` // mean ln(pred/actual) x100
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
	for _, es := range byWorkout {
		mean := 0.0
		for _, e := range es {
			mean += e
		}
		m.WorkoutMAE += math.Abs(mean / float64(len(es)))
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

// CandidateReport is one candidate's train and test scores.
type CandidateReport struct {
	Name       string  `json:"name"`
	ConfigHash string  `json:"configHash"`
	Coverage   float64 `json:"coverage"` // predicted / reference targets
	Train      Metrics `json:"train"`
	Test       Metrics `json:"test"`
}

// Report is a walk-forward comparison: the winner is chosen by train
// WorkoutMAE only (days before Split) and judged on later days.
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
		cr := CandidateReport{Name: r.Name, ConfigHash: r.ConfigHash, Train: Summarize(r, keys, train), Test: Summarize(r, keys, test)}
		if r.Targets > 0 {
			cr.Coverage = float64(len(r.Residuals)) / float64(r.Targets)
		}
		if cr.Train.Workouts > 0 && cr.Train.WorkoutMAE < best-1e-12 {
			best, rep.Best = cr.Train.WorkoutMAE, r.Name
		}
		rep.Candidates = append(rep.Candidates, cr)
	}
	return rep, nil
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
