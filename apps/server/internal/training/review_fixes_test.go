package training

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// weekSessions returns the base sessions of the week starting at start.
func weekSessions(b Base, start string) []Session {
	out := []Session{}
	for _, s := range b.Sessions {
		if s.Date >= start && s.Date < day(start, 7) {
			out = append(out, s)
		}
	}
	return out
}

func runSeconds(xs []Session) float64 {
	sum := 0.0
	for _, s := range xs {
		if s.Type != "REST" && s.Type != "RACE" && s.Status != "skipped" && s.Status != "cancelled" {
			sum += s.DurationS
		}
	}
	return sum
}

// A generated week never exceeds its budget tolerance, also when quality,
// long and recovery runs alone exceed it (7 days, 210 minutes: 248 before).
func TestV4GeneratedWeekStaysWithinBudget(t *testing.T) {
	for days := 2; days <= 7; days++ {
		for _, minutes := range []float64{60, 90, 150, 180, 210, 240, 300, 420, 600} {
			in := v4Context("2026-11-16")
			in.Config.AvailableDays = nil
			for d := 8 - days; d <= 7; d++ {
				in.Config.AvailableDays = append(in.Config.AvailableDays, d)
			}
			in.Config.BaselineWeeklyS = Ptr(minutes * 60)
			in.Workouts = nil
			b, e := Generate(in)
			if e != nil {
				t.Fatalf("%d days %.0f min: %v", days, minutes, e)
			}
			checkV4(t, b)
			for _, w := range b.Weeks {
				if w.Detail != "current" && w.Detail != "next" {
					continue
				}
				got := runSeconds(weekSessions(b, w.Start))
				if got > w.BudgetS*in.Coach.OverBudget+1e-9 {
					t.Fatalf("%d days %.0f min %s week: %.0f min planned, budget %.0f", days, minutes, w.Detail, got/60, w.BudgetS/60)
				}
				if got != w.PlannedS {
					t.Fatalf("%s summary %.0f != sessions %.0f", w.Detail, w.PlannedS, got)
				}
			}
		}
	}
	in := v4Context("2026-11-16")
	in.Config.AvailableDays = []int{1, 2, 3, 4, 5, 6, 7}
	in.Config.BaselineWeeklyS = Ptr(210 * 60.0)
	in.Workouts = nil
	b, _ := Generate(in)
	if !slices.Contains(b.Recommendations, "weekly_budget_cap") {
		t.Fatalf("cap not explained: %v", b.Recommendations)
	}
}

// A goal time the config accepts (up to 24 hours) is a valid race session.
func TestV4RaceTargetBeyondSixHours(t *testing.T) {
	in := raceContext("2026-11-16", "2026-11-22", 42.195)
	in.Config.Goal.TargetTimeS = Ptr(6.5 * 3600)
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	if r := byDate(b, "2026-11-22"); r.Type != "RACE" || r.DurationS != 23400 {
		t.Fatalf("race %+v", r)
	}
	long := Session{Date: "2026-11-22", Type: "LONG", DurationS: 23400}
	if ValidateSession(long) == nil {
		t.Fatal("non-race session above 6 hours accepted")
	}
}

// A plan created in race week follows the race-week budget at once.
func TestV4FirstPlanInRaceWeekTapers(t *testing.T) {
	in := raceContext("2026-11-16", "2026-11-22", 10)
	in.Workouts = nil
	in.Config.BaselineWeeklyS = Ptr(275 * 60.0)
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	w := week(b, "current")
	if w.Phase != "race" || w.State != "race" || w.BudgetS != 110*60 {
		t.Fatalf("race week %+v", w)
	}
	if got := runSeconds(weekSessions(b, w.Start)); got > w.BudgetS {
		t.Fatalf("race week planned %.0f min over %.0f", got/60, w.BudgetS/60)
	}
}

// A low-base runner who completes every session leaves the single-session
// floor once and does not fall back into it.
func TestV4LowBaseFloorExitsOnce(t *testing.T) {
	in := v4Context("2026-11-16")
	in.Workouts = history("2026-11-16", 8, []int{2}, 20)
	bases := simulate(t, in, 7*7, asPlanned)
	budgets := []float64{}
	for i := 6; i < len(bases); i += 7 {
		budgets = append(budgets, week(bases[i], "current").BudgetS/60)
	}
	exited := false
	for _, b := range budgets {
		if b > 30 {
			exited = true
		} else if exited {
			t.Fatalf("floor re-entered after exit: %v", budgets)
		}
	}
	if !exited {
		t.Fatalf("floor never exited: %v", budgets)
	}
}

// A ready day known today that lies in next week also keeps quality off the
// next week's preview.
func TestV4SessionRecoveryCoversNextWeekPreview(t *testing.T) {
	in := v4Context("2026-11-22") // Sunday
	in.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	ready, _ := time.ParseInLocation("2006-01-02", "2026-11-27", loc)
	in.Signals = []Signal{{Name: "ready_after", Algorithm: SessionRecoveryAlgorithm, Version: "v1", Quality: "complete", Value: Ptr(float64(ready.UnixMicro()))}}
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	checkV4(t, b)
	for _, s := range weekSessions(b, "2026-11-23") {
		if s.Date < "2026-11-27" && (s.Type == "TEMPO" || s.Type == "INTERVAL") {
			t.Fatalf("quality before the ready day: %+v", s)
		}
	}
}

// A generated quality session the user moves is a fixed key day at its new
// date: it never shares the day with the generated long run, and keeps the
// hard spacing on regeneration.
func TestV4MovedGeneratedQualityKeepsSpacing(t *testing.T) {
	in := v4Context("2026-11-16")
	base, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	var q Session
	for _, s := range weekSessions(base, "2026-11-16") {
		if s.Type == "TEMPO" || s.Type == "INTERVAL" {
			q = s
			break
		}
	}
	if q.ID == "" {
		t.Fatal("no generated quality session")
	}
	target := "2026-11-22" // the long-run day
	anchor := q
	in.Overrides = []Override{{ID: "o1", SessionID: q.ID, Operation: "move", Path: "date", Value: []byte(fmt.Sprintf("%q", target)), Anchor: &anchor, Revision: 1, Status: "active"}}
	for i, asOf := range []string{"2026-11-16", "2026-11-17", "2026-11-18"} {
		in = next(in, base, asOf)
		b, e := Generate(in)
		if e != nil {
			t.Fatal(e)
		}
		checkV4(t, b)
		eff, e := ResolveEffectiveVersion(b, in.Overrides, MergeVersion)
		if e != nil {
			t.Fatal(e)
		}
		keys := map[string][]string{}
		for _, s := range eff.Sessions {
			if s.Date >= asOf && s.Status == "scheduled" && isKey(s.Type) {
				keys[s.Date] = append(keys[s.Date], s.Type)
			}
		}
		if got := keys[target]; len(got) != 1 || got[0] != q.Type {
			t.Fatalf("run %d: key sessions on %s: %v", i, target, got)
		}
		dates := []string{}
		for d := range keys {
			dates = append(dates, d)
		}
		slices.Sort(dates)
		for j := 1; j < len(dates); j++ {
			a, _ := time.Parse(layout, dates[j-1])
			c, _ := time.Parse(layout, dates[j])
			if c.Sub(a).Hours()/24 < float64(in.Coach.HardSpacingDays) {
				t.Fatalf("run %d: key sessions too close: %v", i, keys)
			}
		}
		base = b
	}
}

// The week summary counts the user-added session the user sees, and a run on
// its day completes that session instead of marking the slot unplanned.
func TestV4UserSessionInSummaryAndOutcome(t *testing.T) {
	in := v4Context("2026-11-16")
	test := Session{ID: "11111111-2222-4333-8444-555555555555", Date: "2026-11-19", Type: "TEMPO", DurationS: 3300, Effort: 9, Origin: "user_added", Status: "scheduled",
		Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	in.Overrides = []Override{{ID: "o1", SessionID: test.ID, Operation: "add", Anchor: &test, Revision: 1, Status: "active"}}
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	eff, e := ResolveEffectiveVersion(b, in.Overrides, MergeVersion)
	if e != nil {
		t.Fatal(e)
	}
	if w, got := week(b, "current"), runSeconds(weekSessions(eff, "2026-11-16")); w.PlannedS != got {
		t.Fatalf("summary %.0f min, effective sessions %.0f min", w.PlannedS/60, got/60)
	}
	in = next(in, b, "2026-11-20")
	in.Workouts = append(in.Workouts, Workout{ID: "test-run", Date: "2026-11-19", DurationS: Ptr(3300.0)})
	b, e = Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	eff, e = ResolveEffectiveVersion(b, in.Overrides, MergeVersion)
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range eff.Sessions {
		if s.Date != "2026-11-19" {
			continue
		}
		switch {
		case s.ID == test.ID && s.Outcome != "done":
			t.Fatalf("user session outcome %q", s.Outcome)
		case s.ID != test.ID && s.Outcome != "":
			t.Fatalf("slot under the user session marked %q", s.Outcome)
		}
	}
	// The Tuesday session was missed, so the week is replanned: its summary
	// is what was run on the closed days plus the effective sessions ahead.
	ahead := []Session{}
	for _, s := range weekSessions(eff, "2026-11-16") {
		if s.Date >= "2026-11-20" {
			ahead = append(ahead, s)
		}
	}
	if w, got := week(b, "current"), 3300+runSeconds(ahead); w.PlannedS != got {
		t.Fatalf("after the test: summary %.0f min, run plus sessions ahead %.0f min", w.PlannedS/60, got/60)
	}
}

// A goal can be set on a plan that started more than two years ago; the
// horizon is checked against today when the goal is set.
func TestV4GoalLongAfterStart(t *testing.T) {
	c := v4Context("2029-01-15").Config
	c.Goal = Goal{Type: "running", Date: "2029-02-18", DistanceM: 10000}
	if e := c.Validate("Asia/Shanghai"); e != nil {
		t.Fatal(e)
	}
	c.Goal.Date = "2026-11-15"
	if c.Validate("Asia/Shanghai") == nil {
		t.Fatal("goal before the start week accepted")
	}
}

// Legacy (training_plan/v3) plans read the schema4 adapter's v3 HR reference.
func TestV3AcceptsHRReferenceV3FromSchema4(t *testing.T) {
	in := syntheticContext()
	in.Config.BaselineWeeklyM = Ptr(30000)
	in.Config.PreviousLongM = Ptr(12000)
	in.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	in.Signals = []Signal{
		{Name: "hr_max", Algorithm: "hr_reference", Version: "v3", Quality: "estimated", Value: Ptr(190)},
		{Name: "hr_rest", Algorithm: "hr_reference", Version: "v3", Quality: "complete", Value: Ptr(50)},
	}
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	n := 0
	for _, s := range b.Sessions {
		if s.TargetHR != nil {
			n++
		}
	}
	if n == 0 {
		t.Fatal("v3 HR reference gave no target")
	}
}

func TestV4RecoveryOverflowProtectsCurrentAndNextWeek(t *testing.T) {
	in := v4Context("2026-11-19")
	in.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	at, _ := time.ParseInLocation(time.DateOnly, in.AsOf, loc)
	for _, c := range []struct {
		low, high                 float64
		overflowLow, overflowHigh bool
		through, reason           string
	}{
		{120, 167.75, false, false, "2026-11-25", "session_recovery_pending"},
		{120, 168, false, true, "2026-11-26", "session_recovery_horizon_exceeded"},
		{168, 168, true, true, "2026-11-26", "session_recovery_horizon_exceeded"},
	} {
		sig := Signal{Name: "ready_after", Algorithm: SessionRecoveryAlgorithm, Version: "v1", Quality: "available",
			RecoveryWindow: &RecoveryWindow{EvaluationAt: at.UnixMicro(), LowHours: c.low, HighHours: c.high, OverflowLow: c.overflowLow, OverflowHigh: c.overflowHigh}}
		if !c.overflowHigh {
			sig.Value = Ptr(float64(at.UnixMicro()) + c.high*3.6e9)
		}
		in.Signals = []Signal{sig}
		b, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}
		changed := 0
		for _, s := range b.Sessions {
			if s.Date < in.AsOf || s.Date > c.through {
				continue
			}
			if s.Type == "TEMPO" || s.Type == "INTERVAL" {
				t.Fatalf("scheduled quality on %s while constrained through %s", s.Date, c.through)
			}
			if slices.Contains(s.Reasons, c.reason) {
				changed++
			}
		}
		if changed == 0 {
			t.Fatalf("no session explained the recovery constraint %s", c.reason)
		}
	}
}

// A generated quality session moved to a later day and run there stays done
// after that day passes: the frozen REST slot it replaced does not turn the
// run into an unplanned one on the next day's regeneration.
func TestV4MovedGeneratedQualityKeepsOutcomeNextDay(t *testing.T) {
	in := v4Context("2026-11-16")
	base, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	var q Session
	for _, s := range weekSessions(base, "2026-11-16") {
		if s.Type == "TEMPO" || s.Type == "INTERVAL" {
			q = s
			break
		}
	}
	if q.ID == "" {
		t.Fatal("no generated quality session")
	}
	target := "2026-11-20"
	if q.Date >= target {
		t.Fatalf("quality session already on or after %s: %+v", target, q)
	}
	anchor := q
	in.Overrides = []Override{{ID: "o1", SessionID: q.ID, Operation: "move", Path: "date", Value: []byte(fmt.Sprintf("%q", target)), Anchor: &anchor, Revision: 1, Status: "active"}}
	outcome := func(b Base) string {
		eff, e := ResolveEffectiveVersion(b, in.Overrides, MergeVersion)
		if e != nil {
			t.Fatal(e)
		}
		for _, s := range eff.Sessions {
			if s.ID == q.ID {
				if s.Date != target {
					t.Fatalf("moved session on %s, want %s", s.Date, target)
				}
				return s.Outcome
			}
		}
		t.Fatal("moved session missing")
		return ""
	}
	for _, asOf := range []string{"2026-11-17", "2026-11-18", "2026-11-19"} {
		in = next(in, base, asOf)
		if base, e = Generate(in); e != nil {
			t.Fatal(e)
		}
	}
	in = next(in, base, target)
	in.Workouts = append(in.Workouts, Workout{ID: "moved-run", Date: target, DurationS: Ptr(q.DurationS)})
	if base, e = Generate(in); e != nil {
		t.Fatal(e)
	}
	checkV4(t, base)
	if got := outcome(base); got != "done" {
		t.Fatalf("on the day: outcome %q", got)
	}
	for _, asOf := range []string{"2026-11-21", "2026-11-23"} {
		in = next(in, base, asOf)
		if base, e = Generate(in); e != nil {
			t.Fatal(e)
		}
		checkV4(t, base)
		if got := outcome(base); got != "done" {
			t.Fatalf("as of %s: outcome %q", asOf, got)
		}
	}
}
