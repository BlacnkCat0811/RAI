package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rf "rai/server/internal/runfitness"
	"rai/server/internal/runfitness/backtest"
	"rai/server/internal/storage/postgres"
)

// syntheticExport writes a synthetic athlete (true beta 1.15) as an export
// file, plus a few Workouts from a second source that must be skipped.
func syntheticExport(t *testing.T) string {
	t.Helper()
	ws, err := backtest.Synthesize(backtest.SyntheticConfig{StartDay: "2026-01-05", Days: 150, Seed: 4,
		Athlete: backtest.Athlete{MaxHR: 190, RestHR: 50, Beta: 1.15, RT: .85, BL: 1.10, A: func(int) float64 { return 2.8 }, DayNoise: .01, HRNoise: 1.5, SpeedJitter: .01},
		Week:    []backtest.Session{{Weekday: time.Monday, HRR: .62, Segments: 10}, {Weekday: time.Wednesday, HRR: .80, Segments: 6}, {Weekday: time.Saturday, HRR: .70, Segments: 12}}})
	if err != nil {
		t.Fatal(err)
	}
	e := postgres.RunFitnessExport{Schema: postgres.RunFitnessExportSchema, StackID: "synthetic", Timezone: "UTC", From: "2026-01-05", Through: "2026-06-03",
		PolicyHash: rf.ConfigHash(), LatestSource: "watch-a", Excluded: map[string]int{}}
	for i, w := range ws {
		src := "watch-a"
		if i%10 == 3 {
			src = "watch-b"
		}
		e.Workouts = append(e.Workouts, postgres.RunFitnessExportWorkout{ID: w.ID, Day: w.Day, Start: w.Start, End: w.End, SourceEpoch: src, Features: w.Features, Reference: w.Reference})
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiagnoseReportsBaselineSlope(t *testing.T) {
	path := syntheticExport(t)
	var out bytes.Buffer
	if err := run([]string{"-in", path, "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var r output
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Data.Source != "watch-a" || r.Data.SourceSkipped == 0 || !r.Data.PolicyMatch || len(r.Splits) != 0 {
		t.Fatalf("data %+v splits %d", r.Data, len(r.Splits))
	}
	// beta 1 against a true 1.15: easy runs read high, hard runs low.
	if r.Baseline.Predicted == 0 || r.Baseline.Overall.SlopePer10HRR > -1 || r.Baseline.ByTemp["15-25C"].Segments != r.Baseline.Overall.Segments {
		t.Fatalf("baseline %+v", r.Baseline)
	}
}

func TestBetaSweepWinsEverySplit(t *testing.T) {
	path := syntheticExport(t)
	var out bytes.Buffer
	if err := run([]string{"-in", path, "-sweep", "beta", "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var r output
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.BestBySplit) != 3 {
		t.Fatalf("splits %v", r.BestBySplit)
	}
	for i, best := range r.BestBySplit {
		if best != "beta=1.15" && best != "beta=1.1" && best != "beta=1.2" {
			t.Fatalf("split %s best %s", r.Splits[i].Split, best)
		}
		if r.Splits[i].Candidates[0].Name != "default" {
			t.Fatal("default must be listed first")
		}
	}
	out.Reset()
	if err := run([]string{"-in", path, "-sweep", "beta", "-splits", "2026-04-01"}, &out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "split 2026-04-01") || !strings.Contains(s, "best by split:") || !strings.Contains(s, "slope/0.1HRR") || !strings.Contains(s, "test cWMAE") || !strings.Contains(s, "run-length bias") {
		t.Fatalf("text report:\n%s", s)
	}
}

func TestCandidatesFileAndValidation(t *testing.T) {
	path := syntheticExport(t)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.json", `[{"name":"b115-tau14","policy":{"beta":1.15,"dailyTauDays":14}},{"name":"same","policy":{"beta":1}}]`)
	var out bytes.Buffer
	if err := run([]string{"-in", path, "-candidates", good, "-splits", "2026-04-01", "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var r output
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if n := len(r.Splits[0].Candidates); n != 2 || r.Splits[0].Best != "b115-tau14" {
		t.Fatalf("a candidate identical to the default must be dropped: %+v", r.Splits[0])
	}
	for name, body := range map[string]string{
		"unknown.json": `[{"name":"x","policy":{"betta":1.1}}]`,
		"window.json":  `[{"name":"x","policy":{"dailyWindowDays":5}}]`,
		"dup.json":     `[{"name":"default","policy":{"beta":1.1}}]`,
		"shape.json":   `{"name":"x"}`,
		"tau.json":     `[{"name":"x","policy":{"kineticsLog":0.1,"kineticsTauSeconds":0}}]`,
	} {
		if err := run([]string{"-in", path, "-candidates", write(name, body)}, &bytes.Buffer{}); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	out.Reset()
	if err := run([]string{"-in", path, "-sweep", "time", "-splits", "2026-04-01", "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	// The preset entry equal to the default (kinetics=0.16,tau=720) is dropped.
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Splits[0].Candidates) != 14 || r.Splits[0].Candidates[1].Name != "off" {
		t.Fatalf("time sweep: %v %+v", err, r.Splits)
	}
	for _, args := range [][]string{{}, {"-in", path, "-sweep", "nope"}, {"-in", path, "-sweep", "drift2"}, {"-in", path, "-source", "watch-z"}, {"-in", write("bad.json", `{"schemaVersion":"other"}`)}} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

// Official results (no Workout in the export) are race labels kept under any
// -source; each is listed in sequence and alone.
func TestOfficialRacesFile(t *testing.T) {
	path := syntheticExport(t)
	dir := t.TempDir()
	races := filepath.Join(dir, "races.json")
	body := `[{"day":"2026-03-01","distanceM":21097.5,"seconds":6300},{"day":"2026-04-12","start":"2026-04-12T07:30:00Z","distanceM":21097.5,"seconds":6250,"temperatureC":18}]`
	if err := os.WriteFile(races, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-in", path, "-races", races, "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var r output
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	rs := r.Baseline.Races
	if r.Baseline.RaceTargets != 2 || len(rs) != 2 || rs[0].Support != "prior_based" || rs[1].Support != "direct" || rs[0].AloneErrorPct == nil || rs[1].AloneErrorPct == nil ||
		math.Abs(*rs[0].AloneErrorPct-rs[0].ErrorPct) > 1e-9 || rs[1].Actual != 6250 {
		t.Fatalf("races %+v", rs)
	}
	out.Reset()
	if err := run([]string{"-in", path, "-races", races}, &out); err != nil || !strings.Contains(out.String(), "alone (training only)") {
		t.Fatalf("text report %v:\n%s", err, out.String())
	}
	for name, body := range map[string]string{
		"shape.json": `{"day":"2026-03-01"}`,
		"pace.json":  `[{"day":"2026-03-01","distanceM":21097.5,"seconds":1000}]`,
		"start.json": `[{"day":"2026-03-01","start":"2026-03-02T07:00:00Z","distanceM":21097.5,"seconds":6300}]`,
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o600)
		if err := run([]string{"-in", path, "-races", p}, &bytes.Buffer{}); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
