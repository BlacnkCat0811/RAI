package postgres

import (
	"fmt"
	"testing"
	"time"

	"rai/server/internal/hrref"
	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

// Synthetic pending Workouts for the pre-run reference: steady outdoor runs
// with HR and confirmed short races that give the speed dimension evidence.
func preRunFixture(t *testing.T) (*time.Location, time.Time, func(id string, day int, hour int, race float64) stackPendingLoad) {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, loc)
	ref := hrref.Snapshot{HRMax: &hrref.Resolved{Value: 190}, RestingHR: &hrref.Resolved{Value: 50}}
	f64 := func(v float64) *float64 { return &v }
	no := false
	return loc, base, func(id string, day, hour int, race float64) stackPendingLoad {
		start := base.AddDate(0, 0, day).Add(time.Duration(hour) * time.Hour)
		f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: &no, TemperatureC: f64(15), Humidity: f64(.5)}
		secs := 9*180 + 120.0
		if race > 0 {
			secs = 600
			f.DistanceM, f.Elapsed, f.RunningSeconds = f64(race), secs, secs
		} else {
			f.DistanceM, f.Elapsed, f.RunningSeconds = f64(3*secs), secs, secs
			for i := 0; i < 9; i++ {
				f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: int64(120+i*180) * 1e6, End: int64(120+(i+1)*180) * 1e6, Seconds: 180,
					RunningAt: float64(120 + i*180), Speed: 3, FlatSpeed: f64(3), Grade: f64(0), MaxAbsGrade: f64(0), HR: 145, SpeedCV: .02, MinSpeed: 2.91,
					Coverage: 1, GradeSupport: 1, SpeedEpoch: "watch", HREpoch: "watch"})
			}
		}
		w := stackWorkout{id: id, sourceEpoch: "watch", start: start.UnixMicro(), end: start.Add(time.Duration(secs) * time.Second).UnixMicro(), known: start}
		w.feature.RunFitness = f
		return stackPendingLoad{w: w, r: stackLoad{ref: ref}}
	}
}

func preRunFor(loc *time.Location, pending []stackPendingLoad, races []string) *preRunReferences {
	var efforts []stackEffort
	for _, id := range races {
		efforts = append(efforts, stackEffort{ID: "e-" + id, WorkoutID: id, Kind: "race"})
	}
	return &preRunReferences{dataset: "d", loc: loc, inJobFrom: "2000-01-01", pending: pending, label: stackEffortLabels(efforts), ambiguous: map[string]bool{},
		singles: map[string]rf.SingleResult{}, hashes: map[string]string{}, days: map[string]*priorFitness{}}
}

// A run's reference is the state at the end of the day before it: its own
// race and later or same-day runs never inform it, and the same run gets the
// same reference whatever else the job has loaded since.
func TestPreRunReferenceUsesPreviousDayEvidenceOnly(t *testing.T) {
	loc, base, run := preRunFixture(t)
	var pending []stackPendingLoad
	for d := 0; d < 12; d++ {
		pending = append(pending, run(fmt.Sprintf("easy%02d", d), d, 7, 0))
	}
	pending = append(pending, run("race1", 12, 7, 3000), run("race2", 15, 7, 3100))
	for d := 13; d < 20; d++ {
		if d != 15 {
			pending = append(pending, run(fmt.Sprintf("easy%02d", d), d, 7, 0))
		}
	}
	target := run("target", 20, 8, 0)
	pending = append(pending, target)
	refs := preRunFor(loc, pending, []string{"race1", "race2"})
	ability, fitness := refs.at(target.w)
	if ability == nil || fitness == nil {
		t.Fatal("no pre-run reference after two races")
	}
	if want := base.AddDate(0, 0, 20).UnixMicro() - 1; ability.At != want || fitness.At != want {
		t.Fatalf("reference cutoff %d, want end of previous day %d", ability.At, want)
	}
	// The first race's own run: the day before it has HR runs only.
	if a, _ := refs.at(pending[12].w); a != nil {
		t.Fatalf("race informed its own reference: %+v", a)
	}
	// Later Workouts, including an earlier run on the target's own day,
	// leave the target's reference unchanged.
	more := append(append([]stackPendingLoad(nil), pending...), run("sameday", 20, 6, 3200), run("later", 21, 7, 3300))
	again, _ := preRunFor(loc, more, []string{"race1", "race2", "sameday", "later"}).at(target.w)
	if again == nil || again.Hash != ability.Hash || again.V6 != ability.V6 {
		t.Fatalf("reference changed with later evidence: %+v vs %+v", again, ability)
	}
}

// Workouts older than the in-job range use the published state with the
// latest evidence cutoff before their day; publication time plays no part.
func TestPreRunReferenceFallsBackToPublishedByEvidenceCutoff(t *testing.T) {
	loc, base, run := preRunFixture(t)
	target := run("old", 10, 8, 0)
	dayStart := base.AddDate(0, 0, 10).UnixMicro()
	entry := func(asOf int64, v6 float64) priorFitness {
		return priorFitnessEntry{usable: true, asOf: asOf, status: "estimated", v6: v6, vt: 4, hasVT: true}.reference()
	}
	refs := preRunFor(loc, []stackPendingLoad{target}, nil)
	refs.inJobFrom = "2099-01-01"
	refs.published = []priorFitness{entry(dayStart-2*hrref.DayUs, 4.8), entry(dayStart-1, 5.0), entry(dayStart+3600e6, 9), entry(dayStart-29*hrref.DayUs, 7)}
	a, f := refs.at(target.w)
	if a == nil || a.V6 != 5.0 || f == nil || f.VT != 4 {
		t.Fatalf("published fallback %+v", a)
	}
	refs.published = refs.published[2:]
	if a, _ := refs.at(target.w); a != nil {
		t.Fatalf("same-day or expired state used: %+v", a)
	}
}
