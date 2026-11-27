package training

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Synthetic low-volume week of training_plan/v4.6: every day available, long
// run day Sunday, eight active weeks of 2 x 43 minutes, so the week's budget
// is 86 minutes, a low base (no quality, no long run) and two 43-minute easy
// runs on Wednesday and Sunday.
const (
	lowMon = "2026-11-16"
	lowTue = "2026-11-17"
	lowWed = "2026-11-18"
	lowThu = "2026-11-19"
	lowFri = "2026-11-20"
	lowSat = "2026-11-21"
	lowSun = "2026-11-22"
)

func lowContext() Context {
	in := v4Context(lowMon)
	in.Config.AvailableDays = []int{1, 2, 3, 4, 5, 6, 7}
	in.Workouts = history(lowMon, 8, []int{3, 7}, 43)
	return in
}

func run(id, date string, minutes float64) Workout {
	return Workout{ID: id, Date: date, DurationS: Ptr(minutes * 60)}
}

func mustGenerate(t *testing.T, in Context) Base {
	t.Helper()
	b, e := Generate(in)
	if e != nil {
		t.Fatal(e)
	}
	checkV4(t, b)
	again, _ := Generate(in)
	if !reflect.DeepEqual(b, again) {
		t.Fatal("not deterministic")
	}
	return b
}

// runs maps the current week's running days to their minutes.
func runs(b Base) map[string]float64 {
	out := map[string]float64{}
	for _, s := range weekSessions(b, lowMon) {
		if s.Type != "REST" {
			out[s.Date] = s.DurationS / 60
		}
	}
	return out
}

func wantRuns(t *testing.T, label string, b Base, from string, want map[string]float64) {
	t.Helper()
	got := map[string]float64{}
	for d, m := range runs(b) {
		if d >= from {
			got[d] = m
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: runs from %s %v, want %v", label, from, got, want)
	}
}

func effective(t *testing.T, b Base, in Context) Base {
	t.Helper()
	eff, e := ResolveEffectiveVersion(b, in.Overrides, MergeVersion)
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range eff.Sessions {
		if len(s.Conflicts) > 0 {
			t.Fatalf("effective conflict %+v", s)
		}
	}
	return eff
}

func TestV4DailyReplanLowWeek(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	if w := week(mon, "current"); w.BudgetS != 5160 || w.PlannedS != 5160 || len(w.HardFocus) != 0 {
		t.Fatalf("week %+v", w)
	}
	wantRuns(t, "monday", mon, lowMon, map[string]float64{lowWed: 43, lowSun: 43})

	// Rest as planned: nothing moves.
	in = next(in, mon, lowTue)
	tue := mustGenerate(t, in)
	for _, s := range weekSessions(tue, lowTue) {
		x := byDate(mon, s.Date)
		s.Outcome, x.Outcome = "", ""
		if !reflect.DeepEqual(s, x) {
			t.Fatalf("followed plan changed %s\n%+v\n%+v", s.Date, x, s)
		}
	}

	// Wednesday morning: 43 -> 50 minutes. Sunday makes room.
	wed := byDate(tue, lowWed)
	in = next(in, tue, lowWed)
	in.Overrides = []Override{{ID: "o-edit", SessionID: wed.ID, Operation: "edit", Path: "durationS", Value: []byte("3000"), Anchor: &wed, Revision: 1, Status: "active"}}
	b := mustGenerate(t, in)
	wantRuns(t, "edit", b, lowWed, map[string]float64{lowWed: 43, lowSun: 36})
	if eff := effective(t, b, in); runSeconds(weekSessions(eff, lowMon)) != 5160 || week(b, "current").PlannedS != 5160 {
		t.Fatalf("planned %v", week(b, "current").PlannedS)
	}

	// Thursday: Wednesday was not run. Thursday and Sunday, 43 each.
	in = next(in, b, lowThu)
	thu := mustGenerate(t, in)
	wantRuns(t, "missed", thu, lowThu, map[string]float64{lowThu: 43, lowSun: 43})
	if s := byDate(thu, lowThu); s.ChangedFrom == nil || s.ChangedFrom.Type != "REST" || s.ChangedFrom.Reason != "daily_schedule_rebalanced" {
		t.Fatalf("thursday %+v", s)
	}
	if w := week(thu, "current"); w.PlannedS != 5160 || !slices.Contains(w.Reasons, "daily_schedule_rebalanced") {
		t.Fatalf("week %+v", w)
	}

	// Friday, Thursday not run either: Friday and Sunday.
	fri := mustGenerate(t, next(in, thu, lowFri))
	wantRuns(t, "missed twice", fri, lowFri, map[string]float64{lowFri: 43, lowSun: 43})

	// Thursday run for 50 minutes: the evening generation keeps Thursday as
	// it was planned (done, not extra). Seven minutes over its plan lie in
	// the dead band: Sunday stays 43 minutes (93 in all, within tolerance).
	ran := in
	ran.Workouts = append(append([]Workout(nil), in.Workouts...), run("thu", lowThu, 50))
	ran = next(ran, thu, lowThu)
	evening := mustGenerate(t, ran)
	if s := byDate(evening, lowThu); s.Type != "EASY" || s.DurationS != 2580 || s.Outcome != "done" {
		t.Fatalf("thursday after the run %+v", s)
	}
	wantRuns(t, "evening", evening, lowFri, map[string]float64{lowSun: 43})
	friRan := mustGenerate(t, next(ran, evening, lowFri))
	wantRuns(t, "after the run", friRan, lowFri, map[string]float64{lowSun: 43})
	if w := week(friRan, "current"); w.PlannedS != 5160 {
		t.Fatalf("planned %v", w.PlannedS)
	}

	// Nothing run until Saturday: Saturday and Sunday back to back.
	sat := mustGenerate(t, next(next(in, thu, lowFri), fri, lowSat))
	wantRuns(t, "saturday", sat, lowSat, map[string]float64{lowSat: 43, lowSun: 43})
	// Nothing run until Sunday: one 43-minute run, never 86.
	sun := mustGenerate(t, next(in, sat, lowSun))
	wantRuns(t, "sunday", sun, lowSun, map[string]float64{lowSun: 43})
}

func TestV4DailyReplanUnplannedRuns(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)

	// A 50-minute run on the Tuesday rest day: Wednesday rests, Sunday 36.
	early := next(in, mon, lowWed)
	early.Workouts = append(early.Workouts, run("tue", lowTue, 50))
	b := mustGenerate(t, early)
	wantRuns(t, "early", b, lowWed, map[string]float64{lowSun: 36})
	if s := byDate(b, lowWed); s.ChangedFrom == nil || s.ChangedFrom.Type != "EASY" {
		t.Fatalf("wednesday %+v", s)
	}
	if w := week(b, "current"); w.PlannedS != 5160 {
		t.Fatalf("planned %v", w.PlannedS)
	}

	// Two 20-minute runs on rest days do not count as sessions of the week:
	// the Sunday run stays (83 minutes in all, not 40).
	short := next(in, mon, lowWed)
	short.Workouts = append(short.Workouts, run("mon", lowMon, 20), run("tue", lowTue, 20))
	b = mustGenerate(t, short)
	wantRuns(t, "short", b, lowWed, map[string]float64{lowSun: 43})
	if w := week(b, "current"); w.PlannedS != 4980 {
		t.Fatalf("planned %v", w.PlannedS)
	}
}

func TestV4DailyReplanSkipIsNotMadeUp(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	in = next(in, mon, lowWed)
	in.Overrides = []Override{{ID: "o-skip", SessionID: wed.ID, Operation: "skip", Anchor: &wed, Revision: 1, Status: "active"}}
	b := mustGenerate(t, in)
	wantRuns(t, "skip", b, lowWed, map[string]float64{lowWed: 43, lowSun: 43})
	effective(t, b, in)
	for _, d := range []string{lowThu, lowFri} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
		wantRuns(t, "skip "+d, b, d, map[string]float64{lowSun: 43})
		effective(t, b, in)
	}
	if w := week(b, "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
		t.Fatalf("week %+v", w)
	}
	// The Sunday run alone completes half of the week's plan, not all of it.
	in = next(in, b, lowSun)
	in.Workouts = append(in.Workouts, run("sun", lowSun, 43))
	b = mustGenerate(t, in)
	in = next(in, b, day(lowMon, 7))
	b = mustGenerate(t, in)
	if s := week(b, "current"); s.State != "regress" {
		t.Fatalf("next week %+v", s)
	}
}

func TestV4DailyReplanUserSessionsCountInBudget(t *testing.T) {
	user := func(id, date string, minutes float64) Override {
		s := Session{ID: id, Date: date, Type: "EASY", DurationS: minutes * 60, Effort: 3, Origin: "user_added", Status: "scheduled",
			Modified: true, Slot: -1, Reasons: []string{"user_added"}}
		return Override{ID: "o-" + id[:8], SessionID: id, Operation: "add", Anchor: &s, Revision: 1, Status: "active"}
	}
	in := lowContext()
	mon := mustGenerate(t, in)
	in = next(in, mon, lowWed)

	// A 40-minute easy run added on Friday: Wednesday makes room.
	add := in
	add.Overrides = []Override{user("22222222-3333-4444-8555-666666666666", lowFri, 40)}
	b := mustGenerate(t, add)
	wantRuns(t, "add", b, lowWed, map[string]float64{lowSun: 43})
	if s := byDate(b, lowWed); s.Type != "REST" || s.ChangedFrom == nil || s.ChangedFrom.Reason != "user_session_budget" {
		t.Fatalf("wednesday %+v", s)
	}
	if s := byDate(b, lowFri); s.Type != "REST" || !slices.Contains(s.Reasons, "user_session_day") {
		t.Fatalf("friday slot %+v", s)
	}
	if w := week(b, "current"); w.PlannedS != 4980 {
		t.Fatalf("planned %v", w.PlannedS)
	}
	// The run on Friday completes the user's session.
	add = next(add, b, lowSat)
	add.Workouts = append(add.Workouts, run("fri", lowFri, 40))
	b = mustGenerate(t, add)
	for _, s := range effective(t, b, add).Sessions {
		if s.Date == lowFri && s.Origin == "user_added" && s.Outcome != "done" {
			t.Fatalf("user session %+v", s)
		}
		if s.Date == lowFri && s.Origin == "generated" && s.Outcome != "" {
			t.Fatalf("slot under the user session %+v", s)
		}
	}

	// Two 50-minute runs exceed the budget: every generated run gives way,
	// the user's sessions stay as they are.
	over := in
	over.Overrides = []Override{user("22222222-3333-4444-8555-666666666666", lowThu, 50), user("33333333-3333-4444-8555-666666666666", lowFri, 50)}
	b = mustGenerate(t, over)
	wantRuns(t, "over", b, lowWed, map[string]float64{})
	if w := week(b, "current"); w.PlannedS != 6000 || !slices.Contains(b.Recommendations, "user_session_exceeds_budget") {
		t.Fatalf("week %+v %v", w, b.Recommendations)
	}
}

// A replanned week whose facts did not change reproduces the template: an
// added and cancelled user session opens the replanning without changing
// anything, on any day of a followed plan and any configuration.
func TestV4ReplanWithoutDeviationKeepsTemplate(t *testing.T) {
	ghost := Session{ID: "44444444-3333-4444-8555-666666666666", Type: "EASY", DurationS: 2400, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	for _, ds := range [][]int{{2, 4, 6, 7}, {1, 3, 5}, {1, 2, 3, 4, 5, 6, 7}, {6, 7}, {1, 2, 3, 4, 5}} {
		for _, minutes := range []float64{30, 50, 75} {
			in := v4Context(lowMon)
			in.Config.AvailableDays, in.Config.LongRunDay = ds, ds[len(ds)-1]
			in.Workouts = history(lowMon, 8, ds, minutes)
			for i := 0; i < 14; i++ {
				asOf := day(lowMon, i)
				in.AsOf = asOf
				plain := mustGenerate(t, in)
				x := in
				g := ghost
				g.Date = day(asOf, 1)
				if (i+1)%7 == 0 {
					g.Date = asOf // keep it in the current week
				}
				x.Overrides = []Override{
					{ID: "o-add", SessionID: g.ID, Operation: "add", Anchor: &g, Revision: 1, Status: "active"},
					{ID: "o-del", SessionID: g.ID, Operation: "delete", Anchor: &g, Revision: 2, Status: "active"},
				}
				ghosted := mustGenerate(t, x)
				for k := range plain.Sessions {
					if !reflect.DeepEqual(plain.Sessions[k], ghosted.Sessions[k]) {
						t.Fatalf("days %v %v min, %s: replanning changed %s\n%+v\n%+v", ds, minutes, asOf, plain.Sessions[k].Date, plain.Sessions[k], ghosted.Sessions[k])
					}
				}
				if m := asPlanned(i, byDate(plain, asOf)); m > 0 {
					in.Workouts = append(in.Workouts, Workout{ID: "w-" + asOf, Date: asOf, DurationS: Ptr(m)})
				}
				in = next(in, plain, day(asOf, 1))
			}
		}
	}
}

// A followed plan never changes its remaining days from one day to the next.
func TestV4FollowedPlanDoesNotJitter(t *testing.T) {
	for _, ds := range [][]int{{2, 4, 6, 7}, {1, 3, 5}, {1, 2, 3, 4, 5, 6, 7}, {6, 7}, {1, 2, 3, 4, 5}} {
		for _, minutes := range []float64{30, 43, 50, 75} {
			in := v4Context(lowMon)
			in.Config.AvailableDays, in.Config.LongRunDay = ds, ds[len(ds)-1]
			in.Workouts = history(lowMon, 8, ds, minutes)
			bases := simulate(t, in, 14, asPlanned)
			for i := 0; i+1 < len(bases); i++ {
				if (i+1)%7 == 0 {
					continue // a new week decides again
				}
				for _, s := range bases[i+1].Sessions {
					if s.Date < day(lowMon, i+1) || s.Date >= day(lowMon, 7*((i+1)/7+1)) {
						continue
					}
					x := byDate(bases[i], s.Date)
					x.Outcome, s.Outcome = "", ""
					if !reflect.DeepEqual(x, s) || s.ChangedFrom != nil {
						t.Fatalf("days %v %v min, day %d: %s changed\n%+v\n%+v", ds, minutes, i+1, s.Date, x, s)
					}
				}
			}
		}
	}
}

// Session caps hold however much is missed: a 200-minute week with a long run
// and two quality sessions, nothing run until Saturday.
func TestV4ReplanCapsAfterMissedWeek(t *testing.T) {
	in := v4Context(lowMon)
	mon := mustGenerate(t, in)
	maxEasy, long := 0.0, 0.0
	for _, s := range weekSessions(mon, lowMon) {
		switch s.Type {
		case "EASY":
			maxEasy = max(maxEasy, s.DurationS)
		case "LONG":
			long = s.DurationS
		}
	}
	b := mon
	for _, d := range []string{lowTue, lowWed, lowThu, lowFri, lowSat} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
		keys := []int{}
		for k, s := range weekSessions(b, lowMon) {
			if s.Date < d {
				continue
			}
			switch {
			case s.Type == "EASY" && s.DurationS > maxEasy, s.Type == "LONG" && s.DurationS > long:
				t.Fatalf("%s: %s %v over its cap", d, s.Date, s.DurationS)
			case isKey(s.Type):
				keys = append(keys, k)
			}
		}
		for k := 1; k < len(keys); k++ {
			if keys[k]-keys[k-1] < in.Coach.HardSpacingDays {
				t.Fatalf("%s: key sessions %v too close", d, keys)
			}
		}
	}
	if !slices.Contains(week(b, "current").Reasons, "missed_key_session_dropped") {
		t.Fatalf("reasons %v", week(b, "current").Reasons)
	}
}

// A session moved onto today and run there is done: the evening generation
// keeps it on today and does not schedule it again.
func TestV4TodayStaysFrozenAfterItsRun(t *testing.T) {
	in := v4Context(lowMon)
	in.Workouts = history(lowMon, 8, []int{2, 4, 6, 7}, 35)
	b := mustGenerate(t, in)
	q := byDate(b, lowTue)
	if q.Type != "TEMPO" && q.Type != "INTERVAL" {
		t.Fatalf("tuesday %+v", q)
	}
	in = next(in, b, lowWed)
	b = mustGenerate(t, in)
	in = next(in, b, lowThu)
	morning := mustGenerate(t, in)
	if s := byDate(morning, lowThu); s.Focus != q.Focus || s.ChangedFrom == nil || s.ChangedFrom.Reason != "missed_key_session_moved" {
		t.Fatalf("morning %+v", s)
	}
	in.Workouts = append(in.Workouts, run("thu", lowThu, q.DurationS/60))
	in = next(in, morning, lowThu)
	evening := mustGenerate(t, in)
	if s := byDate(evening, lowThu); s.Focus != q.Focus || s.Outcome != "done" {
		t.Fatalf("evening %+v", s)
	}
	for _, d := range []string{lowThu, lowFri} {
		if d == lowFri {
			in = next(in, evening, lowFri)
			evening = mustGenerate(t, in)
		}
		for _, s := range weekSessions(evening, lowFri) {
			if s.Focus == q.Focus {
				t.Fatalf("%s: quality scheduled again on %s", d, s.Date)
			}
		}
		if slices.Contains(week(evening, "current").Reasons, "missed_key_session_dropped") {
			t.Fatalf("%s: reasons %v", d, week(evening, "current").Reasons)
		}
	}

	// A downshift made this morning stays after the recovery run.
	in = v4Context(lowMon)
	b = mustGenerate(t, in)
	var key Session
	for _, s := range weekSessions(b, lowMon) {
		if s.Type == "TEMPO" || s.Type == "INTERVAL" {
			key = s
		}
	}
	for d := lowTue; d <= key.Date; d = day(d, 1) {
		if s := byDate(b, day(d, -1)); s.Type != "REST" {
			in.Workouts = append(in.Workouts, run("r"+day(d, -1), day(d, -1), s.DurationS/60))
		}
		in = next(in, b, d)
		b = mustGenerate(t, in)
	}
	in.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	in.Signals = []Signal{{Name: "readiness", Algorithm: "rai.readiness.training", Version: "v4", Quality: "complete", Mode: "complete", Value: Ptr(45)}}
	morning = mustGenerate(t, in)
	if s := byDate(morning, key.Date); s.Type != "RECOVERY" {
		t.Fatalf("downshift %+v", s)
	}
	in.Workouts = append(in.Workouts, run("rec", key.Date, 30))
	in = next(in, morning, key.Date)
	evening = mustGenerate(t, in)
	if s := byDate(evening, key.Date); s.Type != "RECOVERY" || s.Outcome != "done" {
		t.Fatalf("after the recovery run %+v", s)
	}
}

// Weeks that reduce volume never make missed volume up, and the eve of a
// Monday race stays a rest day.
func TestV4ReplanTaperAndRaceEve(t *testing.T) {
	in := raceContext("2026-11-23", "2026-11-30", 10)
	mon := mustGenerate(t, in)
	if s := week(mon, "current"); s.Phase != "taper" {
		t.Fatalf("week %+v", s)
	}
	planned := func(b Base, from string) float64 {
		sum := 0.0
		for _, s := range weekSessions(b, "2026-11-23") {
			if s.Date >= from && s.Type != "REST" && s.Type != "RACE" {
				sum += s.DurationS
			}
		}
		return sum
	}
	in = next(in, mon, "2026-11-26")
	b := mustGenerate(t, in)
	if planned(b, "2026-11-26") > planned(mon, "2026-11-26") {
		t.Fatalf("taper made volume up: %v > %v", planned(b, "2026-11-26"), planned(mon, "2026-11-26"))
	}
	if s := byDate(b, "2026-11-29"); s.Type != "REST" {
		t.Fatalf("race eve %+v", s)
	}
}

func moveTo(id string, anchor Session, date string) Override {
	a := anchor
	return Override{ID: "o-move-" + id, SessionID: a.ID, Operation: "move", Path: "date", Value: []byte(fmt.Sprintf("%q", date)), Anchor: &a, Revision: 1, Status: "active"}
}

// A training execution the user marked skipped closes today and gives the
// session up: it is not made up.
func TestV4SkippedExecutionIsNotMadeUp(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	in = next(in, mon, lowWed)
	in.Feedback = []Feedback{{ExecutionID: "e1", ExecutionRevision: 2, Version: FeedbackVersion, Status: "skipped", Quality: "available", Date: lowWed, Reasons: []string{"explicit_skip"}}}
	b := mustGenerate(t, in)
	if s := byDate(b, lowWed); s.Type != "EASY" || s.DurationS != 2580 {
		t.Fatalf("skipped day keeps its prescription %+v", s)
	}
	wantRuns(t, "skipped", b, lowThu, map[string]float64{lowSun: 43})
	if w := week(b, "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
		t.Fatalf("week %+v", w)
	}
	in = next(in, b, lowThu)
	b = mustGenerate(t, in)
	wantRuns(t, "next day", b, lowThu, map[string]float64{lowSun: 43})
}

// A generated easy run moved to a later day is a fixed user day there; the
// run on that day completes it, also after the day has passed.
func TestV4MovedEasyRunKeepsOutcome(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	in = next(in, mon, lowTue)
	in.Overrides = []Override{moveTo("wed", wed, lowFri)}
	b := mustGenerate(t, in)
	if s := byDate(b, lowFri); s.Type != "REST" || !slices.Contains(s.Reasons, "user_session_day") {
		t.Fatalf("friday slot %+v", s)
	}
	if s := byDate(b, lowWed); s.ID != wed.ID || s.Type != "EASY" || s.DurationS != wed.DurationS {
		t.Fatalf("source slot keeps the moved session %+v", s)
	}
	effective(t, b, in)
	for _, d := range []string{lowWed, lowThu, lowFri} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
		effective(t, b, in)
	}
	in.Workouts = append(in.Workouts, run("fri", lowFri, 43))
	for _, d := range []string{lowFri, lowSat, lowSun} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
		eff := effective(t, b, in)
		for _, s := range eff.Sessions {
			switch {
			case s.ID == wed.ID && (s.Date != lowFri || s.Outcome != "done"):
				t.Fatalf("%s: moved session %+v", d, s)
			case s.Date == lowFri && s.ID != wed.ID && s.Outcome != "":
				t.Fatalf("%s: slot under the moved session %+v", d, s)
			}
		}
	}
}

// Moving today's own quality session takes effect today: the target day is a
// fixed quality day at once (the input carries today's and later days).
func TestV4SameDayMoveOfTodaysQuality(t *testing.T) {
	in := v4Context(lowMon)
	in.Workouts = history(lowMon, 8, []int{2, 4, 6, 7}, 35)
	mon := mustGenerate(t, in)
	q := byDate(mon, lowTue)
	if q.Type != "TEMPO" && q.Type != "INTERVAL" {
		t.Fatalf("tuesday %+v", q)
	}
	in = next(in, mon, lowTue)
	in.Overrides = []Override{moveTo("q", q, lowThu)}
	b := mustGenerate(t, in)
	if s := byDate(b, lowThu); s.Type != "REST" || !slices.Contains(s.Reasons, "user_key_session_day") {
		t.Fatalf("thursday slot %+v", s)
	}
	if s := byDate(b, lowTue); s.ID != q.ID || s.Type != q.Type {
		t.Fatalf("source slot %+v", s)
	}
	keys := []string{}
	for _, s := range effective(t, b, in).Sessions {
		if s.Date >= lowTue && s.Date < day(lowMon, 7) && s.Status == "scheduled" && isKey(s.Type) {
			keys = append(keys, s.Date)
		}
	}
	for k := 1; k < len(keys); k++ {
		if day(keys[k-1], 1) == keys[k] {
			t.Fatalf("key sessions next to each other %v", keys)
		}
	}
}

// User sessions count against next week's budget in the preview too, and a
// week whose user sessions exceeded its budget is measured against them.
func TestV4UserSessionsInPreviewAndNextDecision(t *testing.T) {
	in := lowContext()
	nextWed := day(lowWed, 7)
	u := Session{ID: "55555555-3333-4444-8555-666666666666", Date: nextWed, Type: "EASY", DurationS: 2400, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	in.Overrides = []Override{{ID: "o-next", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}}
	b := mustGenerate(t, in)
	if s := byDate(b, nextWed); s.Type != "REST" || !slices.Contains(s.Reasons, "user_session_day") {
		t.Fatalf("next week's slot %+v", s)
	}
	nw := week(b, "next")
	generated := runSeconds(weekSessions(b, day(lowMon, 7)))
	if total := generated + u.DurationS; total > nw.BudgetS || nw.PlannedS != total {
		t.Fatalf("next week %+v: generated %.0f + user %.0f", nw, generated, u.DurationS)
	}

	// Two 50-minute user runs (100 minutes > 86). Thursday run for 55
	// minutes, Friday not: the week is measured against the 100 minutes it
	// planned, 3300/6000 < 60% -> regress (3300/5160 would be a hold).
	user := func(id, date string) Override {
		s := Session{ID: id, Date: date, Type: "EASY", DurationS: 3000, Effort: 3, Origin: "user_added", Status: "scheduled",
			Modified: true, Slot: -1, Reasons: []string{"user_added"}}
		return Override{ID: "o-" + id[:8], SessionID: id, Operation: "add", Anchor: &s, Revision: 1, Status: "active"}
	}
	in = lowContext()
	b = mustGenerate(t, in)
	in.Overrides = []Override{user("66666666-3333-4444-8555-666666666666", lowThu), user("77777777-3333-4444-8555-666666666666", lowFri)}
	in.Workouts = append(in.Workouts, run("thu", lowThu, 55))
	for _, d := range []string{lowWed, lowThu, lowFri, lowSat, lowSun, day(lowMon, 7)} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
	}
	last := b.Weeks[len(b.Weeks)-3]
	if last.Start != lowMon || max(last.TargetS, last.PlannedS) != 6000 {
		t.Fatalf("last week %+v", last)
	}
	if s := week(b, "current"); s.State != "regress" {
		t.Fatalf("decision %+v", s)
	}
}

// Deleting or moving an open generated session leaves the effective plan
// without conflicts on every following day.
func TestV4DeleteAndMoveKeepEffectiveClean(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	for _, o := range []Override{
		{ID: "o-del", SessionID: wed.ID, Operation: "delete", Anchor: &wed, Revision: 1, Status: "active"},
		moveTo("wed", wed, lowThu),
	} {
		x := next(in, mon, lowTue)
		x.Overrides = []Override{o}
		b := mustGenerate(t, x)
		effective(t, b, x)
		for _, d := range []string{lowWed, lowThu, lowFri, lowSat, lowSun} {
			x = next(x, b, d)
			b = mustGenerate(t, x)
			effective(t, b, x)
		}
		if o.Operation == "delete" {
			wantRuns(t, "delete", b, lowSun, map[string]float64{lowSun: 43})
			if w := week(b, "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
				t.Fatalf("week %+v", w)
			}
		}
	}
}

// Once a week is replanned, a few minutes more or less on a planned run do
// not reshape the days ahead; a difference beyond the dead band does.
func TestV4ReplanDeadBandPerDay(t *testing.T) {
	in := lowContext()
	b := mustGenerate(t, in)
	for _, d := range []string{lowTue, lowWed, lowThu} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
	}
	wantRuns(t, "thursday", b, lowThu, map[string]float64{lowThu: 43, lowSun: 43})
	for _, tc := range []struct {
		minutes float64
		sunday  float64
	}{{38, 43}, {43, 43}, {48, 43}, {53, 43}, {55, 31}, {30, 43}} {
		x := in
		x.Workouts = append(append([]Workout(nil), in.Workouts...), run("thu", lowThu, tc.minutes))
		x = next(x, b, lowFri)
		got := mustGenerate(t, x)
		// 30 minutes is 13 short: the run counts as run (56 left), and
		// Sunday is held to the template's 43.
		wantRuns(t, fmt.Sprintf("thursday %v min", tc.minutes), got, lowFri, map[string]float64{lowSun: tc.sunday})
	}
}

// effectiveByID is the session id of the effective plan.
func effectiveByID(t *testing.T, b Base, in Context, id string) Session {
	t.Helper()
	for _, s := range effective(t, b, in).Sessions {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("session %s not in the effective plan", id)
	return Session{}
}

// effectiveMinutes sums the scheduled running time of the effective plan in
// the week starting at start.
func effectiveMinutes(t *testing.T, b Base, in Context, start string) float64 {
	t.Helper()
	sum := 0.0
	for _, s := range effective(t, b, in).Sessions {
		if s.Date >= start && s.Date < day(start, 7) && s.Status == "scheduled" && isRun(s.Type) {
			sum += s.DurationS
		}
	}
	return sum / 60
}

// A session moved to a later day is not missed when its own day passes: it
// stays startable (and on the watch) until the day it was moved to, also
// when it was moved into the next week.
func TestV4MovedSessionNotMissedBeforeItsDay(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	for _, target := range []string{lowFri, day(lowTue, 7)} {
		x := next(in, mon, lowTue)
		x.Overrides = []Override{moveTo("wed", wed, target)}
		b := mustGenerate(t, x)
		for _, d := range []string{lowWed, lowThu, lowFri} {
			x = next(x, b, d)
			b = mustGenerate(t, x)
			if s := effectiveByID(t, b, x, wed.ID); s.Date != target || s.Outcome != "" {
				t.Fatalf("moved to %s, %s: %+v", target, d, s)
			}
			if s := effectiveByID(t, b, x, wed.ID); !watchEligible(s, d) {
				t.Fatalf("moved session off the watch on %s: %+v", d, s)
			}
		}
	}
	// Its day passing without a run makes it missed, as any session.
	x := next(in, mon, lowTue)
	x.Overrides = []Override{moveTo("wed", wed, lowFri)}
	b := mustGenerate(t, x)
	for _, d := range []string{lowWed, lowThu, lowFri, lowSat} {
		x = next(x, b, d)
		b = mustGenerate(t, x)
	}
	if s := effectiveByID(t, b, x, wed.ID); s.Outcome != "missed" {
		t.Fatalf("after its day %+v", s)
	}
}

// A user session given by its distance only counts as one of the week's runs
// and is done by the run on its day, not an unplanned run.
func TestV4DistanceOnlyUserSession(t *testing.T) {
	u := Session{ID: "88888888-3333-4444-8555-666666666666", Date: lowFri, Type: "EASY", DistanceM: 8000, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	in := lowContext()
	mon := mustGenerate(t, in)
	in = next(in, mon, lowWed)
	in.Overrides = []Override{{ID: "o-dist", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}}
	b := mustGenerate(t, in)
	wantRuns(t, "added", b, lowWed, map[string]float64{lowSun: 43})
	if s := byDate(b, lowWed); s.ChangedFrom == nil || s.ChangedFrom.Reason != "user_session_budget" {
		t.Fatalf("wednesday %+v", s)
	}
	for _, ran := range []bool{true, false} {
		x := next(in, b, lowSat)
		want := "missed"
		if ran {
			x.Workouts = append(append([]Workout(nil), in.Workouts...), run("fri", lowFri, 45))
			want = "done"
		}
		sat := mustGenerate(t, x)
		if s := effectiveByID(t, sat, x, u.ID); s.Outcome != want {
			t.Fatalf("ran %v: user session %+v", ran, s)
		}
		for _, s := range effective(t, sat, x).Sessions {
			if s.Date == lowFri && s.Origin == "generated" && s.Outcome != "" {
				t.Fatalf("slot under the user session %+v", s)
			}
		}
		if w := week(sat, "current"); slices.Contains(w.Reasons, "extra_volume_rebalanced") {
			t.Fatalf("ran %v: the user's session read as extra volume %v", ran, w.Reasons)
		}
	}
}

// A generated session moved to the next week leaves this week (it is not made
// up here) and counts against the next week, whose plan shows it; a session
// moved the other way counts here and leaves the next week's plan.
func TestV4CrossWeekMove(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	nextMon := day(lowMon, 7)
	x := next(in, mon, lowTue)
	x.Overrides = []Override{moveTo("wed", wed, day(lowTue, 7))}
	b := mustGenerate(t, x)
	wantRuns(t, "moved out", b, lowTue, map[string]float64{lowWed: 43, lowSun: 43}) // Wednesday's slot keeps the moved session
	if m := effectiveMinutes(t, b, x, lowMon); m != 43 {
		t.Fatalf("this week schedules %v minutes", m)
	}
	if w := week(b, "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
		t.Fatalf("this week %+v", w)
	}
	nw := week(b, "next")
	if m := effectiveMinutes(t, b, x, nextMon); m*60 > nw.BudgetS || m*60 != nw.PlannedS {
		t.Fatalf("next week schedules %v minutes, %+v", m, nw)
	}
	if !slices.Contains(b.Recommendations, "user_session_budget") && !slices.ContainsFunc(weekSessions(b, nextMon), func(s Session) bool {
		return slices.Contains(s.Reasons, "user_session_budget")
	}) {
		t.Fatalf("next week did not make room %v", b.Recommendations)
	}
	// The other way: next week's run moved to this Saturday.
	var src Session
	for _, s := range weekSessions(b, nextMon) {
		if s.Type == "EASY" && s.ID != wed.ID {
			src = s
			break
		}
	}
	y := next(in, mon, lowTue)
	y.Overrides = []Override{moveTo("n", src, lowSat)}
	b = mustGenerate(t, y)
	if m := effectiveMinutes(t, b, y, lowMon); m*60 > week(b, "current").BudgetS {
		t.Fatalf("this week schedules %v minutes", m)
	}
	if m := effectiveMinutes(t, b, y, nextMon); m*60 != week(b, "next").PlannedS {
		t.Fatalf("next week schedules %v minutes, planned %v", m, week(b, "next").PlannedS)
	}
	// Next week's own changes show in its plan.
	z := next(in, mon, lowTue)
	z.Overrides = []Override{
		{ID: "o-edit", SessionID: src.ID, Operation: "edit", Path: "durationS", Value: []byte("3600"), Anchor: &src, Revision: 1, Status: "active"},
	}
	b = mustGenerate(t, z)
	if m := effectiveMinutes(t, b, z, nextMon); m*60 != week(b, "next").PlannedS {
		t.Fatalf("edited: next week schedules %v minutes, planned %v", m, week(b, "next").PlannedS)
	}
}

// A key session that today's readiness moved to a later day keeps that reason
// on the following days; one that was missed is reported as missed.
func TestV4ReadinessReasonSurvivesItsDay(t *testing.T) {
	in := v4Context(lowMon)
	in.Workouts = history(lowMon, 8, []int{2, 4, 6, 7}, 35)
	mon := mustGenerate(t, in)
	if s := byDate(mon, lowTue); s.Type != "TEMPO" {
		t.Fatalf("tuesday %+v", s)
	}
	low := next(in, mon, lowTue)
	low.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	low.Signals = []Signal{{Name: "readiness", Algorithm: "rai.readiness.training", Version: "v4", Quality: "complete", Mode: "complete", Value: Ptr(45)}}
	tue := mustGenerate(t, low)
	if s := byDate(tue, lowThu); s.Type != "TEMPO" || s.ChangedFrom == nil || s.ChangedFrom.Reason != "daily_readiness_reschedule" {
		t.Fatalf("thursday on tuesday %+v", s)
	}
	low.Workouts = append(low.Workouts, run("tue", lowTue, byDate(tue, lowTue).DurationS/60))
	low = next(low, tue, lowWed)
	low.Signals = []Signal{}
	wed := mustGenerate(t, low)
	if s := byDate(wed, lowThu); s.Type != "TEMPO" || s.ChangedFrom == nil || s.ChangedFrom.Reason != "daily_readiness_reschedule" {
		t.Fatalf("thursday on wednesday %+v", s)
	}
	if r := week(wed, "current").Reasons; slices.Contains(r, "missed_key_session_moved") || !slices.Contains(r, "daily_readiness_reschedule") {
		t.Fatalf("week reasons %v", r)
	}
	// Missed outright: reported as missed.
	missed := mustGenerate(t, next(next(in, mon, lowTue), mustGenerate(t, next(in, mon, lowTue)), lowWed))
	if r := week(missed, "current").Reasons; !slices.Contains(r, "missed_key_session_moved") {
		t.Fatalf("missed week reasons %v", r)
	}
}

// An execution skipped for a day still ahead does not give that day up; one
// skipped for a session moved onto its day gives that session up.
func TestV4SkippedExecutionDays(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	plain := mustGenerate(t, next(in, mon, lowWed))
	early := next(in, mon, lowWed)
	early.Feedback = []Feedback{{ExecutionID: "e1", ExecutionRevision: 2, Version: FeedbackVersion, Status: "skipped", Quality: "available", Date: lowSun, Reasons: []string{"explicit_skip"}}}
	if b := mustGenerate(t, early); !reflect.DeepEqual(b.Sessions, plain.Sessions) {
		t.Fatal("an execution skipped early changed the plan")
	}
	wed := byDate(mon, lowWed)
	x := next(in, mon, lowTue)
	x.Overrides = []Override{moveTo("wed", wed, lowThu)}
	b := mustGenerate(t, x)
	x = next(x, b, lowWed)
	b = mustGenerate(t, x)
	x = next(x, b, lowThu)
	x.Feedback = []Feedback{{ExecutionID: "e2", ExecutionRevision: 2, Version: FeedbackVersion, Status: "skipped", Quality: "available", Date: lowThu, Reasons: []string{"explicit_skip"}}}
	b = mustGenerate(t, x)
	wantRuns(t, "skipped moved session", b, lowFri, map[string]float64{lowSun: 43})
	if w := week(b, "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
		t.Fatalf("week %+v", w)
	}
}

// A run moved to another day of next week fits next week's budget: the other
// generated runs make room, and the preview's plan shows the moved run once.
func TestV4InWeekMoveInPreview(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	nextMon := day(lowMon, 7)
	var src Session
	for _, s := range weekSessions(mon, nextMon) {
		if s.Type == "EASY" {
			src = s
			break
		}
	}
	x := next(in, mon, lowTue)
	x.Overrides = []Override{moveTo("n", src, day(src.Date, 1))}
	b := mustGenerate(t, x)
	nw := week(b, "next")
	if m := effectiveMinutes(t, b, x, nextMon); m*60 > nw.BudgetS || m*60 != nw.PlannedS {
		t.Fatalf("next week schedules %v minutes, %+v", m, nw)
	}
}

// A user session added on a day already passed takes that day's outcome; the
// frozen slot under it does not keep it.
func TestV4UserSessionOnClosedDay(t *testing.T) {
	u := Session{ID: "99999999-3333-4444-8555-666666666666", Date: lowTue, Type: "EASY", DurationS: 2400, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	in := lowContext()
	b := mustGenerate(t, in)
	for _, d := range []string{lowTue, lowWed, lowThu} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
	}
	in.Workouts = append(in.Workouts, run("tue", lowTue, 40))
	in.Overrides = []Override{{ID: "o-late", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}}
	b = mustGenerate(t, in)
	if s := effectiveByID(t, b, in, u.ID); s.Outcome != "done" {
		t.Fatalf("user session %+v", s)
	}
	for _, s := range effective(t, b, in).Sessions {
		if s.Date == lowTue && s.Origin == "generated" && s.Outcome != "" {
			t.Fatalf("slot under the user session %+v", s)
		}
	}
}

// TargetS holds what the week planned from its first day on, and the user
// removing their own sessions lowers it again.
func TestV4TargetSFromTheWeeksDecision(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	// Wednesday skipped on Monday morning, the week's first generation.
	x := in
	x.Overrides = []Override{{ID: "o-skip", SessionID: wed.ID, Operation: "skip", Anchor: &wed, Revision: 1, Status: "active"}}
	if w := week(mustGenerate(t, x), "current"); w.PlannedS != 2580 || w.TargetS != 5160 {
		t.Fatalf("skipped on the first day %+v", w)
	}
	// Two 50-minute user runs, then one deleted: back to the budget.
	user := func(id, date string) Session {
		return Session{ID: id, Date: date, Type: "EASY", DurationS: 3000, Effort: 3, Origin: "user_added", Status: "scheduled",
			Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	}
	a, c := user("aaaaaaaa-3333-4444-8555-666666666666", lowThu), user("cccccccc-3333-4444-8555-666666666666", lowFri)
	y := next(in, mon, lowTue)
	y.Overrides = []Override{
		{ID: "o-a", SessionID: a.ID, Operation: "add", Anchor: &a, Revision: 1, Status: "active"},
		{ID: "o-c", SessionID: c.ID, Operation: "add", Anchor: &c, Revision: 2, Status: "active"},
	}
	b := mustGenerate(t, y)
	if w := week(b, "current"); w.PlannedS != 6000 {
		t.Fatalf("two user runs %+v", w)
	}
	y = next(y, b, lowWed)
	y.Overrides = append(y.Overrides, Override{ID: "o-del", SessionID: c.ID, Operation: "delete", Anchor: &c, Revision: 3, Status: "active"})
	if w := week(mustGenerate(t, y), "current"); w.PlannedS > 5160 || w.TargetS != 0 {
		t.Fatalf("after deleting one %+v", w)
	}
}

// Days that gave way to a user session keep the user's cause after they pass,
// and a replanned week stays replanned when its cause is withdrawn.
func TestV4UserCauseAndReplanPersistence(t *testing.T) {
	u := Session{ID: "bbbbbbbb-3333-4444-8555-666666666666", Date: lowFri, Type: "EASY", DurationS: 3000, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	add := Override{ID: "o-add", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}
	in := lowContext()
	mon := mustGenerate(t, in)
	in = next(in, mon, lowTue)
	in.Overrides = []Override{add}
	b := mustGenerate(t, in)
	sunday := func(label string, b Base) {
		t.Helper()
		if s := byDate(b, lowSun); s.ChangedFrom == nil || s.ChangedFrom.Reason != "user_session_budget" {
			t.Fatalf("%s: sunday %+v", label, s)
		}
	}
	sunday("tuesday", b)
	for _, d := range []string{lowWed, lowThu} {
		in = next(in, b, d)
		b = mustGenerate(t, in)
		sunday(d, b)
	}
	ran := in
	ran.Workouts = append(append([]Workout(nil), in.Workouts...), run("fri", lowFri, 50))
	sat := mustGenerate(t, next(next(ran, b, lowFri), mustGenerate(t, next(ran, b, lowFri)), lowSat))
	sunday("saturday", sat)

	// Withdrawn on Wednesday morning: still replanned, and without the user
	// session the replanning is the template again.
	w := next(in, mustGenerate(t, next(in, mon, lowTue)), lowWed)
	w.Overrides = []Override{add, {ID: "o-rev", Operation: "revoke", TargetID: add.ID, Revision: 2, Status: "active"}}
	g, e := newV4(w)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = g.run(); e != nil || !g.replanned {
		t.Fatalf("a replanned week fell back to its template (%v)", e)
	}
	wantRuns(t, "withdrawn", mustGenerate(t, w), lowWed, map[string]float64{lowWed: 43, lowSun: 43})
}

// A key session moved for session recovery keeps that reason after the
// recovery has ended.
func TestV4SessionRecoveryReasonSurvivesRecovery(t *testing.T) {
	in := v4Context(lowMon)
	in.Workouts = history(lowMon, 8, []int{2, 4, 6, 7}, 35)
	in.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	ready, _ := time.ParseInLocation("2006-01-02", lowWed, loc)
	in.Signals = []Signal{{Name: "ready_after", Algorithm: SessionRecoveryAlgorithm, Version: "v1", Quality: "complete", Value: Ptr(float64(ready.UnixMicro()))}}
	mon := mustGenerate(t, in)
	var moved Session
	for _, s := range weekSessions(mon, lowMon) {
		if (s.Type == "TEMPO" || s.Type == "INTERVAL") && s.ChangedFrom != nil && s.ChangedFrom.Reason == "session_recovery_reschedule" {
			moved = s
		}
	}
	if moved.Date == "" {
		t.Skip("no quality session moved for recovery in this layout")
	}
	in = next(in, mon, lowTue)
	tue := mustGenerate(t, in)
	if s := byDate(tue, lowTue); s.Type != "REST" {
		in.Workouts = append(in.Workouts, run("tue", lowTue, s.DurationS/60))
	}
	in = next(in, tue, lowWed)
	in.Signals = []Signal{}
	wed := mustGenerate(t, in)
	if s := byDate(wed, moved.Date); s.ChangedFrom == nil || s.ChangedFrom.Reason != "session_recovery_reschedule" {
		t.Fatalf("after recovery %+v", s)
	}
	if r := week(wed, "current").Reasons; slices.Contains(r, "missed_key_session_moved") || slices.Contains(r, "") {
		t.Fatalf("week reasons %v", r)
	}
}

// A run on a day whose session was given up stands for that session: the
// day is not counted twice against the week.
func TestV4RunOnGivenUpDay(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	in = next(in, mon, lowTue)
	in.Overrides = []Override{{ID: "o-skip", SessionID: wed.ID, Operation: "skip", Anchor: &wed, Revision: 1, Status: "active"}}
	b := mustGenerate(t, in)
	in = next(in, b, lowWed)
	b = mustGenerate(t, in)
	in.Workouts = append(in.Workouts, run("wed", lowWed, 40))
	b = mustGenerate(t, next(in, b, lowThu))
	wantRuns(t, "ran anyway", b, lowThu, map[string]float64{lowSun: 43})
}

// Race week: a key session given up through a skipped execution is not moved
// to a later day, and today's frozen prescription keeps a user session added
// after today's run from replacing it.
func TestV4RaceWeekSkipAndFrozenToday(t *testing.T) {
	// Friday race: easy Monday, intervals Tuesday, easy Wednesday.
	in := raceContext("2026-11-23", "2026-11-27", 10)
	in.Config.AvailableDays = []int{1, 2, 3, 4, 5, 6, 7}
	b := mustGenerate(t, in)
	if s := week(b, "current"); s.Phase != "race" {
		t.Fatalf("week %+v", s)
	}
	key, easy := byDate(b, "2026-11-24"), byDate(b, "2026-11-25")
	if key.Type != "INTERVAL" || easy.Type != "EASY" {
		t.Fatalf("race week layout %+v %+v", key, easy)
	}
	for d := day("2026-11-23", 1); d <= key.Date; d = day(d, 1) {
		in = next(in, b, d)
		b = mustGenerate(t, in)
	}
	in.Feedback = []Feedback{{ExecutionID: "e1", ExecutionRevision: 2, Version: FeedbackVersion, Status: "skipped", Quality: "available", Date: key.Date, Reasons: []string{"explicit_skip"}}}
	b = mustGenerate(t, in)
	in = next(in, b, day(key.Date, 1))
	b = mustGenerate(t, in)
	for _, s := range weekSessions(b, day(key.Date, 1)) {
		if s.ChangedFrom != nil && s.ChangedFrom.Date == key.Date {
			t.Fatalf("given-up key session moved %+v", s)
		}
	}

	// Run today, then add a session today: today's slot stays as it was.
	today := day(key.Date, 1)
	before := byDate(b, today)
	in.Workouts = append(in.Workouts, run("today", today, 30))
	u := Session{ID: "dddddddd-3333-4444-8555-666666666666", Date: today, Type: "EASY", DurationS: 1800, Effort: 3,
		Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	in = next(in, b, today)
	in.Overrides = []Override{{ID: "o-today", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}}
	after := byDate(mustGenerate(t, in), today)
	if after.Type != before.Type || after.DurationS != before.DurationS {
		t.Fatalf("today's frozen prescription changed\n%+v\n%+v", before, after)
	}
}

// The long run that today's readiness takes off its day moves to a later day
// of the week on that same day, and the next morning shows the same plan.
func TestV4ReadinessMovesLongRunOnItsDay(t *testing.T) {
	for _, score := range []float64{45, 35} { // low, rest
		in := v4Context(lowMon)
		in.Config.LongRunDay = 6 // Saturday; Sunday is also available
		b := mustGenerate(t, in)
		cur := in
		for _, d := range []string{lowTue, lowWed, lowThu, lowFri, lowSat} {
			prev := day(d, -1)
			if s := byDate(b, prev); s.Type != "REST" && s.Type != "" {
				cur.Workouts = append(cur.Workouts, run("r-"+prev, prev, s.DurationS/60))
			}
			cur = next(cur, b, d)
			b = mustGenerate(t, cur)
		}
		if s := byDate(b, lowSat); s.Type != "LONG" {
			t.Fatalf("saturday template %+v", s)
		}
		low := cur
		low.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
		low.Signals = []Signal{{Name: "readiness", Algorithm: "rai.readiness.training", Version: "v4", Quality: "complete", Mode: "complete", Value: Ptr(score)}}
		sat := mustGenerate(t, low)
		sun := byDate(sat, lowSun)
		if sun.Type != "LONG" || sun.ChangedFrom == nil || sun.ChangedFrom.Date != lowSat || sun.ChangedFrom.Reason != "daily_readiness_reschedule" {
			t.Fatalf("readiness %v: sunday as seen on saturday %+v", score, sun)
		}
		nx := low
		if x := byDate(sat, lowSat); x.Type != "REST" {
			nx.Workouts = append(nx.Workouts, run("r-sat", lowSat, x.DurationS/60))
		}
		nx = next(nx, sat, lowSun)
		nx.Signals = []Signal{}
		after := mustGenerate(t, nx)
		if got := byDate(after, lowSun); got.Type != sun.Type || got.DurationS != sun.DurationS {
			t.Fatalf("readiness %v: sunday changed overnight %+v -> %+v", score, sun, got)
		}
		if a, b := week(sat, "current").PlannedS, week(after, "current").PlannedS; a != b {
			t.Fatalf("readiness %v: planned %v -> %v", score, a, b)
		}
	}
}

// A second quality session that today's moved one crowds out is reported.
func TestV4CrowdedOutQualityIsReported(t *testing.T) {
	in := v4Context(lowMon)
	in.Workouts = history(lowMon, 8, []int{2, 4, 6, 7}, 60) // tempo + threshold week
	mon := mustGenerate(t, in)
	if h := week(mon, "current").HardFocus; len(h) != 2 {
		t.Fatalf("hard focus %v", h)
	}
	low := next(in, mon, lowTue)
	low.ObservedModelBinding = &ModelBinding{Adapter: "schema4-v1"}
	low.Signals = []Signal{{Name: "readiness", Algorithm: "rai.readiness.training", Version: "v4", Quality: "complete", Mode: "complete", Value: Ptr(45)}}
	tue := mustGenerate(t, low)
	if !slices.Contains(tue.Recommendations, "quality_session_not_placed") {
		t.Fatalf("recommendations %v", tue.Recommendations)
	}
}

// H8.1: a long run whose own day is still open but unavailable in the replan
// (pushed out of chosen by an adjacent unplanned run, or blocked from spacing
// by a key session on the day before) moves to another chosen day instead of
// vanishing silently on Saturday and reappearing on Sunday.
func TestV4LongRunDoesNotVanishWhenOwnDayIsPushedOrUnspaced(t *testing.T) {
	t.Run("adjacent unplanned run pushes longDay out of chosen", func(t *testing.T) {
		in := v4Context(lowMon)
		in.Config.LongRunDay = 6 // Saturday; Sunday is also a template run day
		b := mustGenerate(t, in)
		cur := in
		for _, d := range []string{lowTue, lowWed, lowThu, lowFri} {
			prev := day(d, -1)
			if s := byDate(b, prev); s.Type != "REST" && s.Type != "" {
				cur.Workouts = append(cur.Workouts, run("r-"+prev, prev, s.DurationS/60))
			}
			cur = next(cur, b, d)
			b = mustGenerate(t, cur)
		}
		if s := byDate(b, lowSat); s.Type != "LONG" {
			t.Fatalf("setup: saturday template %+v", s)
		}
		// Unplanned easy run on Friday pushes Saturday out of `keep` while
		// Sunday fills the single remaining run slot.
		cur.Workouts = append(cur.Workouts, run("r-fri-unplanned", lowFri, 40))
		cur = next(cur, b, lowSat)
		sat := mustGenerate(t, cur)
		sun := byDate(sat, lowSun)
		if sun.Type != "LONG" || sun.ChangedFrom == nil || sun.ChangedFrom.Date != lowSat {
			t.Fatalf("saturday view lost the long run: sat=%+v sun=%+v reasons=%v",
				byDate(sat, lowSat), sun, week(sat, "current").Reasons)
		}
		after := mustGenerate(t, next(cur, sat, lowSun))
		if got := byDate(after, lowSun); got.Type != sun.Type || got.DurationS != sun.DurationS {
			t.Fatalf("sunday changed overnight %+v -> %+v", sun, got)
		}
	})

	t.Run("key session before longDay falls back to another spaced chosen day", func(t *testing.T) {
		in := v4Context(lowMon)
		in.Config.LongRunDay = 6 // Saturday; Sunday is also available
		mon := mustGenerate(t, in)
		if s := byDate(mon, lowSat); s.Type != "LONG" {
			t.Fatalf("setup: saturday template %+v", s)
		}
		// User adds a quality session on Friday, breaking spacing for Saturday
		// while Sunday remains open and spaced (abs(6-4) = 2).
		u := Session{ID: "eeeeeeee-3333-4444-8555-666666666666", Date: lowFri, Type: "TEMPO", Focus: "tempo",
			DurationS: 2400, Effort: 7, Origin: "user_added", Status: "scheduled", Modified: true, Slot: -1,
			Reasons: []string{"user_added"}}
		in = next(in, mon, lowMon)
		in.Overrides = []Override{{ID: "o-fri-tempo", SessionID: u.ID, Operation: "add", Anchor: &u, Revision: 1, Status: "active"}}
		out := mustGenerate(t, in)
		hasLong := false
		for _, s := range weekSessions(out, lowMon) {
			if s.Type == "LONG" {
				hasLong = true
			}
		}
		if !hasLong {
			t.Fatalf("long run vanished despite spaced open Sunday: sessions=%+v reasons=%v",
				weekSessions(out, lowMon), week(out, "current").Reasons)
		}
	})
}
