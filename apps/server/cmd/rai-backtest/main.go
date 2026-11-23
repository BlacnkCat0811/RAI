// Command rai-backtest replays running fitness v1 under candidate policies
// on a local export written by `rai analysis export-run-fitness`, and reports
// walk-forward heart-rate and race prediction errors. It never connects to a
// database or the network and writes nothing but its report to stdout.
//
// The export holds one person's health-derived features: keep it on the
// local machine; never commit, upload or paste it.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	rf "rai/server/internal/runfitness"
	"rai/server/internal/runfitness/backtest"
	"rai/server/internal/storage/postgres"
	wf "rai/server/internal/workoutfeatures"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "rai-backtest:", err)
		os.Exit(1)
	}
}

const usage = `usage: rai-backtest -in EXPORT.json [-races RESULTS.json] [-sweep diagnose|beta|tau|window|share|time] [-candidates FILE] [-source latest|all|EPOCH] [-splits YYYY-MM-DD,...] [-json]`

type options struct {
	in, sweep, candidates, source, splits, races string
	asJSON                                       bool
}

// CandidateSpec is one entry of a -candidates file: a name and the policy
// fields (JSON names of runfitness.Policy) that differ from the default.
type CandidateSpec struct {
	Name   string          `json:"name"`
	Policy json.RawMessage `json:"policy"`
}

type output struct {
	Schema   string            `json:"schemaVersion"`
	Data     dataSummary       `json:"data"`
	Baseline baselineReport    `json:"baseline"`
	Splits   []backtest.Report `json:"splits,omitempty"`
	// BestBySplit repeats each split's winner; a robust choice wins them all.
	BestBySplit []string `json:"bestBySplit,omitempty"`
}

type dataSummary struct {
	StackID       string         `json:"stackID"`
	From          string         `json:"from"`
	Through       string         `json:"through"`
	Source        string         `json:"source"`
	Workouts      int            `json:"workouts"`
	SourceSkipped int            `json:"skippedOtherSources"`
	Excluded      map[string]int `json:"excludedAtExport"`
	PolicyMatch   bool           `json:"exportPolicyMatchesBinary"`
}

type baselineReport struct {
	Targets     int                         `json:"heartRateTargets"`
	Predicted   int                         `json:"predicted"`
	RaceTargets int                         `json:"raceTargets"`
	Overall     backtest.Metrics            `json:"overall"`
	ByTemp      map[string]backtest.Metrics `json:"byTemperature"`
	ByStatus    map[string]backtest.Metrics `json:"byStateStatus"`
	ByTime      map[string]backtest.Metrics `json:"byRunningTime"`
	ByRoute     map[string]backtest.Metrics `json:"byRoute"`
	Stability   backtest.Stability          `json:"stability"`
	Kappa       float64                     `json:"driftBPMPerMinute"`
	// Races lists each confirmed whole-workout race: the pre-run prediction
	// in sequence (earlier races count as evidence) and alone (only
	// training evidence, the other races removed).
	Races []raceRow `json:"races,omitempty"`
}

func run(args []string, out io.Writer) error {
	var o options
	fs := flag.NewFlagSet("rai-backtest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.in, "in", "", "")
	fs.StringVar(&o.sweep, "sweep", "diagnose", "")
	fs.StringVar(&o.candidates, "candidates", "", "")
	fs.StringVar(&o.source, "source", "latest", "")
	fs.StringVar(&o.splits, "splits", "", "")
	fs.StringVar(&o.races, "races", "", "")
	fs.BoolVar(&o.asJSON, "json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || o.in == "" {
		return errors.New(usage)
	}
	raw, err := os.ReadFile(o.in)
	if err != nil {
		return errors.New("export file unreadable")
	}
	var export postgres.RunFitnessExport
	if err := json.Unmarshal(raw, &export); err != nil || export.Schema != postgres.RunFitnessExportSchema {
		return errors.New("not a running-fitness backtest export")
	}
	workouts, data := select_(export, o.source)
	if o.races != "" {
		rs, err := officialRaces(o.races, export.Timezone)
		if err != nil {
			return err
		}
		workouts = append(workouts, rs...)
	}
	if len(workouts) == 0 {
		return errors.New("no workouts for the selected source")
	}
	cands, err := candidates(o)
	if err != nil {
		return err
	}
	res := output{Schema: "rai.run_fitness_backtest_report/1", Data: data}
	ref := rf.DefaultPolicy()
	base, err := backtest.Evaluate(ref, backtest.Candidate{Name: "default", Policy: ref}, workouts)
	if err != nil {
		return err
	}
	res.Baseline = baseline(base)
	if res.Baseline.Races, err = raceRows(ref, workouts, base); err != nil {
		return err
	}
	if len(cands) > 1 {
		splits, err := splitDays(o.splits, workouts)
		if err != nil {
			return err
		}
		for _, s := range splits {
			rep, err := backtest.Compare(ref, cands, workouts, s)
			if err != nil {
				return err
			}
			res.Splits = append(res.Splits, rep)
			res.BestBySplit = append(res.BestBySplit, rep.Best)
		}
	}
	if o.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	return printText(out, res)
}

// select_ converts the export and keeps one source the way the day stack
// does: by default the latest usable Workout's source; other devices are not
// fused without cross-calibration.
func select_(e postgres.RunFitnessExport, source string) ([]backtest.Workout, dataSummary) {
	if source == "latest" {
		source = e.LatestSource
	}
	d := dataSummary{StackID: e.StackID, From: e.From, Through: e.Through, Source: source, Excluded: e.Excluded, PolicyMatch: e.PolicyHash == rf.ConfigHash()}
	var ws []backtest.Workout
	for _, w := range e.Workouts {
		if source != "all" && w.SourceEpoch != source {
			d.SourceSkipped++
			continue
		}
		ws = append(ws, backtest.Workout{ID: w.ID, Day: w.Day, Start: w.Start, End: w.End, KnownAt: w.KnownAt, SourceEpoch: w.SourceEpoch,
			Features: w.Features, Reference: w.Reference, ReferenceConflict: w.ReferenceConflict, Effort: w.Effort})
	}
	d.Workouts = len(ws)
	return ws, d
}

// candidates returns the default policy first (the incumbent wins ties)
// followed by the sweep preset or the -candidates file.
func candidates(o options) ([]backtest.Candidate, error) {
	out := []backtest.Candidate{{Name: "default", Policy: rf.DefaultPolicy()}}
	var specs []CandidateSpec
	if o.candidates != "" {
		b, err := os.ReadFile(o.candidates)
		if err != nil {
			return nil, errors.New("candidates file unreadable")
		}
		if err := json.Unmarshal(b, &specs); err != nil {
			return nil, errors.New("candidates file must be a JSON array of {name, policy}")
		}
	} else {
		var err error
		if specs, err = preset(o.sweep); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{"default": true}
	for _, s := range specs {
		if s.Name == "" || seen[s.Name] {
			return nil, fmt.Errorf("candidate name %q empty or repeated", s.Name)
		}
		seen[s.Name] = true
		p, err := overlay(s.Policy)
		if err != nil {
			return nil, fmt.Errorf("candidate %s: %w", s.Name, err)
		}
		if rf.Hash(p) == rf.ConfigHash() {
			continue // identical to the default
		}
		out = append(out, backtest.Candidate{Name: s.Name, Policy: p})
	}
	return out, nil
}

func preset(name string) ([]CandidateSpec, error) {
	spec := func(field string, values ...float64) []CandidateSpec {
		var out []CandidateSpec
		for _, v := range values {
			out = append(out, CandidateSpec{Name: fmt.Sprintf("%s=%g", field, v), Policy: json.RawMessage(fmt.Sprintf(`{%q:%g}`, field, v))})
		}
		return out
	}
	switch name {
	case "diagnose":
		return nil, nil
	case "beta":
		return spec("beta", .90, .95, 1.05, 1.10, 1.15, 1.20), nil
	case "tau":
		return spec("dailyTauDays", 7, 10, 14, 28, 35), nil
	case "window":
		return spec("dailyWindowDays", 21, 28, 35, 56), nil
	case "share":
		return spec("maxDailyShare", .20, .22, .25, .30, .35), nil
	case "time":
		// Running-time normalisation of single-run windows: off, the
		// pre-1.4 linear drift, and the early kinetics amplitude x decay.
		out := []CandidateSpec{
			{Name: "off", Policy: json.RawMessage(`{"driftGammaPerMinute":0,"kineticsLog":0}`)},
			{Name: "linear=0.004", Policy: json.RawMessage(`{"driftGammaPerMinute":0.004,"kineticsLog":0,"driftReferenceSeconds":600}`)},
		}
		for _, k := range []float64{.08, .12, .16, .20} {
			for _, tau := range []float64{480, 720, 960} {
				out = append(out, CandidateSpec{Name: fmt.Sprintf("kinetics=%g,tau=%g", k, tau),
					Policy: json.RawMessage(fmt.Sprintf(`{"kineticsLog":%g,"kineticsTauSeconds":%g}`, k, tau))})
			}
		}
		return out, nil
	}
	return nil, errors.New("unknown -sweep preset (diagnose|beta|tau|window|share|time)")
}

// overlay applies JSON policy fields to the default; unknown fields and
// windows or decays that the state calculation cannot use are rejected.
func overlay(raw json.RawMessage) (rf.Policy, error) {
	p := rf.DefaultPolicy()
	if len(raw) == 0 {
		return p, errors.New("policy overrides required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("policy overrides: %v", err)
	}
	switch {
	case !(p.Beta > 0 && p.DailyTau > 0 && p.DriftWeight >= 0 && p.DriftWeight <= 1):
		return p, errors.New("beta and dailyTauDays must be positive, driftWeight within [0,1]")
	case !(p.MaxDailyShare > 0 && p.MaxDailyShare <= 1):
		return p, errors.New("maxDailyShare must be within (0,1]")
	case !(p.DriftGamma >= 0 && p.DriftTRef >= 0 && p.DriftMaxLog >= 0 && p.GradeTrueSD > 0 && p.GradeNoiseM >= 0):
		return p, errors.New("drift parameters must be non-negative and gradeTrueSD positive")
	case !(p.KineticsLog >= 0 && (p.KineticsLog == 0 || p.KineticsTau > 0)):
		return p, errors.New("kineticsLog must be non-negative and needs a positive kineticsTauSeconds")
	case p.DailyWindow <= p.DailyTaper || p.DailyTaper <= 0:
		return p, errors.New("dailyWindowDays must exceed a positive dailyTaperDays")
	case p.RaceWindow <= p.RaceTaper || p.RaceTaper <= 0 || !(p.RaceTau > 0):
		return p, errors.New("raceWindowDays must exceed a positive raceTaperDays and raceTauDays must be positive")
	}
	return p, nil
}

func baseline(run backtest.Run) baselineReport {
	b := baselineReport{Targets: run.Targets, Predicted: len(run.Residuals), RaceTargets: run.RaceTargets, Overall: backtest.Summarize(run, nil, nil),
		ByTemp: map[string]backtest.Metrics{}, ByStatus: map[string]backtest.Metrics{}}
	for _, bucket := range []string{"missing", "<5C", "5-15C", "15-25C", ">25C"} {
		m := backtest.SummarizeWhere(run, nil, nil, func(r backtest.Residual) bool { return tempBucket(r.TemperatureC) == bucket })
		m.Races, m.RaceMAPE, m.RaceBias = 0, 0, 0
		if m.Segments > 0 {
			b.ByTemp[bucket] = m
		}
	}
	b.ByTime, b.ByRoute = map[string]backtest.Metrics{}, map[string]backtest.Metrics{}
	for _, bucket := range timeBuckets {
		m := backtest.SummarizeWhere(run, nil, nil, func(r backtest.Residual) bool { return timeBucket(r.Minutes) == bucket })
		m.Races, m.RaceMAPE, m.RaceBias = 0, 0, 0
		if m.Segments > 0 {
			b.ByTime[bucket] = m
		}
	}
	for _, route := range []string{"small_loop", "open", "unknown"} {
		m := backtest.SummarizeWhere(run, nil, nil, func(r backtest.Residual) bool { return r.Route == route })
		m.Races, m.RaceMAPE, m.RaceBias = 0, 0, 0
		if m.Segments > 0 {
			b.ByRoute[route] = m
		}
	}
	b.Stability, b.Kappa = backtest.StabilityOf(run, nil), run.Kappa
	statuses := map[string]bool{}
	for _, r := range run.Residuals {
		statuses[r.StateStatus] = true
	}
	for s := range statuses {
		m := backtest.SummarizeWhere(run, nil, nil, func(r backtest.Residual) bool { return r.StateStatus == s })
		m.Races, m.RaceMAPE, m.RaceBias = 0, 0, 0
		b.ByStatus[s] = m
	}
	return b
}

var timeBuckets = []string{"0-15min", "15-30min", "30-60min", ">60min"}

func timeBucket(m float64) string {
	switch {
	case m < 15:
		return "0-15min"
	case m < 30:
		return "15-30min"
	case m < 60:
		return "30-60min"
	}
	return ">60min"
}

func tempBucket(t *float64) string {
	switch {
	case t == nil:
		return "missing"
	case *t < 5:
		return "<5C"
	case *t < 15:
		return "5-15C"
	case *t <= 25:
		return "15-25C"
	}
	return ">25C"
}

// splitDays parses -splits or picks the days at 50%, 67% and 80% of the
// history, so a choice must hold on more than one later period.
func splitDays(flagValue string, ws []backtest.Workout) ([]string, error) {
	if flagValue != "" {
		var out []string
		for _, s := range strings.Split(flagValue, ",") {
			s = strings.TrimSpace(s)
			if _, err := time.Parse(time.DateOnly, s); err != nil {
				return nil, fmt.Errorf("invalid split day %q", s)
			}
			out = append(out, s)
		}
		return out, nil
	}
	days := make([]string, 0, len(ws))
	for _, w := range ws {
		days = append(days, w.Day)
	}
	sort.Strings(days)
	first, _ := time.Parse(time.DateOnly, days[0])
	last, _ := time.Parse(time.DateOnly, days[len(days)-1])
	span := last.Sub(first).Hours() / 24
	var out []string
	for _, f := range []float64{.5, .67, .8} {
		d := first.AddDate(0, 0, int(math.Round(span*f))).Format(time.DateOnly)
		if len(out) == 0 || out[len(out)-1] != d {
			out = append(out, d)
		}
	}
	return out, nil
}

func printText(out io.Writer, r output) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	d := r.Data
	fmt.Fprintf(w, "export %s..%s  source %q  workouts %d (other sources skipped %d)  excluded at export %v\n", d.From, d.Through, d.Source, d.Workouts, d.SourceSkipped, d.Excluded)
	if !d.PolicyMatch {
		fmt.Fprintln(w, "note: the export was written by a binary with a different running-fitness policy; features are reused as exported")
	}
	b := r.Baseline
	fmt.Fprintf(w, "\nbaseline (current policy): %d of %d heart-rate targets predicted, %d races\n", b.Predicted, b.Targets, b.RaceTargets)
	fmt.Fprintf(w, "residual drift %.3f bpm/min; stability: within-run detrended SD %.2f (%d runs), single median |change| %.2f, max long-term day jump %.2f, run-length bias %+.2f (%d long runs)\n",
		b.Kappa, b.Stability.WithinRunSD, b.Stability.WithinRuns, b.Stability.SingleMAD, b.Stability.MaxDayJump, b.Stability.RunLengthBias, b.Stability.RunLengthRuns)
	fmt.Fprintln(w, "group\tworkouts\tsegments\tworkout MAE\tsegment MAE\tbias\tslope/0.1HRR\trun slope\t")
	row := func(name string, m backtest.Metrics) {
		fmt.Fprintf(w, "%s\t%d\t%d\t%.2f\t%.2f\t%+.2f\t%+.2f\t%+.2f\t\n", name, m.Workouts, m.Segments, m.WorkoutMAE, m.SegmentMAE, m.Bias, m.SlopePer10HRR, m.RunSlopePer10HRR)
	}
	row("all", b.Overall)
	for _, k := range timeBuckets {
		if m, ok := b.ByTime[k]; ok {
			row("time "+k, m)
		}
	}
	for _, k := range []string{"small_loop", "open", "unknown"} {
		if m, ok := b.ByRoute[k]; ok {
			row("route "+k, m)
		}
	}
	for _, k := range []string{"missing", "<5C", "5-15C", "15-25C", ">25C"} {
		if m, ok := b.ByTemp[k]; ok {
			row("temp "+k, m)
		}
	}
	statuses := make([]string, 0, len(b.ByStatus))
	for s := range b.ByStatus {
		statuses = append(statuses, s)
	}
	sort.Strings(statuses)
	for _, s := range statuses {
		row("state "+s, b.ByStatus[s])
	}
	if b.Overall.Races > 0 {
		fmt.Fprintf(w, "races predicted %d: mean |error| %.1f%%, bias %+.1f%% (positive = predicted slower)\n", b.Overall.Races, b.Overall.RaceMAPE, b.Overall.RaceBias)
		fmt.Fprintln(w, "race\tdistance\tactual s\tin sequence\tsupport\talone (training only)\t")
		for _, r := range b.Races {
			alone := "-"
			if r.AloneErrorPct != nil {
				alone = fmt.Sprintf("%+.1f%%", *r.AloneErrorPct)
			}
			fmt.Fprintf(w, "%s\t%s\t%.0f\t%+.1f%%\t%s\t%s\t\n", r.Day, r.Distance, r.Actual, r.ErrorPct, r.Support, alone)
		}
	}
	for _, rep := range r.Splits {
		fmt.Fprintf(w, "\nsplit %s (chosen on train calibrated WMAE only; %d common targets) best: %s\n", rep.Split, rep.CommonKeys, rep.Best)
		fmt.Fprintln(w, "candidate\tcoverage\ttrain cWMAE\ttest cWMAE\ttest vs default\ttest WMAE\ttest bias\ttest slope\trun slope\twithin SD\tsingle |chg|\tLT jump\trun-length bias\ttest races\ttest race err%\t")
		def := rep.Candidates[0].Test.CalibratedWorkoutMAE
		for _, c := range rep.Candidates {
			rel := 0.0
			if def > 0 {
				rel = (c.Test.CalibratedWorkoutMAE/def - 1) * 100
			}
			mark := ""
			if c.Name == rep.Best {
				mark = " *"
			}
			fmt.Fprintf(w, "%s%s\t%.0f%%\t%.2f\t%.2f\t%+.1f%%\t%.2f\t%+.2f\t%+.2f\t%+.2f\t%.2f\t%.2f\t%.2f\t%+.2f\t%d\t%.1f\t\n", c.Name, mark, c.Coverage*100, c.Train.CalibratedWorkoutMAE, c.Test.CalibratedWorkoutMAE, rel,
				c.Test.WorkoutMAE, c.Test.Bias, c.Test.SlopePer10HRR, c.Test.RunSlopePer10HRR, c.Stability.WithinRunSD, c.Stability.SingleMAD, c.Stability.MaxDayJump, c.Stability.RunLengthBias, c.Test.Races, c.Test.RaceMAPE)
		}
	}
	if len(r.BestBySplit) > 0 {
		fmt.Fprintf(w, "\nbest by split: %s\n", strings.Join(r.BestBySplit, ", "))
	}
	return w.Flush()
}

// OfficialRace is one entry of a -races file: an official result (net time)
// recorded without, or apart from, a Workout in the export.
type OfficialRace struct {
	Day          string   `json:"day"`
	Start        string   `json:"start,omitempty"` // RFC 3339; default 08:00 local
	DistanceM    float64  `json:"distanceM"`
	Seconds      float64  `json:"seconds"`
	TemperatureC *float64 `json:"temperatureC,omitempty"`
	Humidity     *float64 `json:"humidity,omitempty"` // 0-1
}

// officialSource marks official results; they are kept whatever -source
// selects.
const officialSource = "official-results"

func officialRaces(path, timezone string) ([]backtest.Workout, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("races file unreadable")
	}
	var rs []OfficialRace
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, errors.New("races file must be a JSON array of {day, distanceM, seconds}")
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		loc = time.UTC
	}
	var out []backtest.Workout
	for _, r := range rs {
		day, err := time.ParseInLocation(time.DateOnly, r.Day, loc)
		if err != nil || !(r.DistanceM >= 1000 && r.DistanceM <= 50000) || !(r.Seconds > 0) || r.Seconds/r.DistanceM*1000 < 150 || r.Seconds/r.DistanceM*1000 > 900 {
			return nil, fmt.Errorf("race %q: need a valid day, 1-50 km and a pace of 150-900 s/km", r.Day)
		}
		start := day.Add(8 * time.Hour)
		if r.Start != "" {
			if start, err = time.Parse(time.RFC3339, r.Start); err != nil || start.In(loc).Format(time.DateOnly) != r.Day {
				return nil, fmt.Errorf("race %q: start must be RFC 3339 on that day", r.Day)
			}
		}
		d, sec := r.DistanceM, r.Seconds
		f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, Policy: wf.RunFitnessPolicy(), DistanceCheck: "consistent", Indoor: ptr(false), TemperatureC: r.TemperatureC, Humidity: r.Humidity,
			Elapsed: sec, DistanceM: &d, RunningSeconds: sec, Segments: []wf.RunFitnessSegment{}, Best: []wf.RunFitnessBest{}, Blocks: []wf.RunFitnessBlock{}}
		end := start.Add(time.Duration(sec * float64(time.Second)))
		id := "official-race-" + r.Day
		out = append(out, backtest.Workout{ID: id, Day: r.Day, Start: start.UnixMicro(), End: end.UnixMicro(), KnownAt: end.UnixMicro(), SourceEpoch: officialSource,
			Features: f, Effort: &rf.Effort{Kind: "race", ID: id}})
	}
	return out, nil
}

func ptr[T any](v T) *T { return &v }

type raceRow struct {
	Day           string   `json:"day"`
	Distance      string   `json:"distance"`
	Actual        float64  `json:"actualSeconds"`
	Predicted     float64  `json:"predictedSeconds"`
	ErrorPct      float64  `json:"errorPercent"` // predicted/actual - 1, x100
	Support       string   `json:"support"`
	AloneErrorPct *float64 `json:"aloneErrorPercent,omitempty"`
}

// raceRows lists the reference policy's race predictions in sequence and,
// for each race, alone: every other race removed, so only training evidence
// predicts it.
func raceRows(ref rf.Policy, workouts []backtest.Workout, run backtest.Run) ([]raceRow, error) {
	var rows []raceRow
	for _, r := range run.Races {
		row := raceRow{Day: r.Day, Distance: r.Distance, Actual: r.Actual, Predicted: r.Predicted, ErrorPct: (math.Exp(r.LogError()) - 1) * 100, Support: r.Support}
		var alone []backtest.Workout
		for _, w := range workouts {
			if w.ID == r.WorkoutID || w.Effort == nil || w.Effort.Kind != "race" {
				alone = append(alone, w)
			}
		}
		a, err := backtest.Evaluate(ref, backtest.Candidate{Name: "alone", Policy: ref}, alone)
		if err != nil {
			return nil, err
		}
		for _, x := range a.Races {
			if x.WorkoutID == r.WorkoutID && x.Distance == r.Distance {
				row.AloneErrorPct = ptr((math.Exp(x.LogError()) - 1) * 100)
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
