package training

import (
	"slices"
	"testing"
)

// Guards of the in-week layer of training_plan/v4.6: the long run within the
// budget, sessions the user gave up on a user session's day, overrides that
// only lock a slot's content, given-up days and broken-off key sessions.

func userEasy(id, date string, minutes float64) Override {
	s := Session{ID: id, Date: date, Type: "EASY", DurationS: minutes * 60, Effort: 3, Origin: "user_added", Status: "scheduled",
		Modified: true, Slot: -1, Reasons: []string{"user_added"}}
	return Override{ID: "o-" + id[:8], SessionID: id, Operation: "add", Anchor: &s, Revision: 2, Status: "active"}
}

func skipOf(anchor Session) Override {
	a := anchor
	return Override{ID: "o-skip-" + a.Date, SessionID: a.ID, Operation: "skip", Anchor: &a, Revision: 1, Status: "active"}
}

func noteOn(anchor Session) Override {
	a := anchor
	return Override{ID: "o-note-" + a.Date, SessionID: a.ID, Operation: "edit", Path: "notes", Value: []byte(`"note"`), Anchor: &a, Revision: 1, Status: "active"}
}

// A long run that does not fit what is left of the budget even at its
// minimum gives way to an easy run: a user session that fits the budget is
// not reported as exceeding it, and runs ahead of plan keep the week within
// the in-week tolerance.
func TestV4ReplanLongRunWithinBudget(t *testing.T) {
	in := v4Context(lowMon)
	mon := mustGenerate(t, in)
	if s := byDate(mon, lowSun); s.Type != "LONG" || s.DurationS != 3600 || week(mon, "current").BudgetS != 12000 {
		t.Fatalf("layout %+v %+v", s, week(mon, "current"))
	}

	// 160 user minutes leave 40: Sunday runs 40 easy minutes, not a 60-minute
	// long run, and the week is not over budget.
	add := in
	add.Overrides = []Override{userEasy("aaaaaaaa-3333-4444-8555-666666666666", lowMon, 160)}
	b := mustGenerate(t, add)
	wantRuns(t, "user session", b, lowTue, map[string]float64{lowSun: 40})
	if s := byDate(b, lowSun); s.ChangedFrom == nil || s.ChangedFrom.Type != "LONG" || s.ChangedFrom.Reason != "user_session_budget" {
		t.Fatalf("sunday %+v", s)
	}
	if w := week(b, "current"); w.PlannedS != 12000 || slices.Contains(b.Recommendations, "user_session_exceeds_budget") {
		t.Fatalf("week %+v %v", w, b.Recommendations)
	}

	// 190 minutes run by Saturday: Sunday is one 30-minute run (220 in all,
	// the tolerance), not a 60-minute long run (250).
	ahead := next(in, mon, lowSun)
	ahead.Workouts = append(append([]Workout(nil), in.Workouts...), run("tue", lowTue, 45), run("thu", lowThu, 50), run("sat", lowSat, 95))
	b = mustGenerate(t, ahead)
	wantRuns(t, "ahead", b, lowSun, map[string]float64{lowSun: 30})
	if w := week(b, "current"); w.PlannedS != 13200 {
		t.Fatalf("week %+v", w)
	}
}

// A generated session the user skipped keeps its slot when the user adds a
// session on the same day: no removed-base conflict (current week and
// preview, quality or not), and the run that day completes the user's
// session, not the skipped one.
func TestV4SkipThenAddSameDay(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	u := userEasy("bbbbbbbb-3333-4444-8555-666666666666", lowWed, 40)
	x := next(in, mon, lowTue)
	x.Overrides = []Override{skipOf(wed), u}
	b := mustGenerate(t, x)
	effective(t, b, x)
	x = next(x, b, lowWed)
	b = mustGenerate(t, x)
	effective(t, b, x)
	x.Workouts = append(x.Workouts, run("wed", lowWed, 40))
	for _, d := range []string{lowWed, lowThu, lowFri} {
		x = next(x, b, d)
		b = mustGenerate(t, x)
		if s := effectiveByID(t, b, x, u.SessionID); s.Outcome != "done" {
			t.Fatalf("%s: user session %+v", d, s)
		}
		if s := effectiveByID(t, b, x, wed.ID); s.Status != "skipped" || s.Outcome != "" {
			t.Fatalf("%s: skipped session %+v", d, s)
		}
	}

	// Next week's preview: skip a generated run, then add an easy run or a
	// quality session on its day.
	nextWed := byDate(mon, day(lowWed, 7))
	if nextWed.Type == "REST" {
		t.Fatalf("next week layout %+v", nextWed)
	}
	tempo := userEasy("cccccccc-3333-4444-8555-666666666666", nextWed.Date, 40)
	tempo.Anchor.Type, tempo.Anchor.Focus = "TEMPO", "tempo"
	for _, add := range []Override{userEasy("dddddddd-3333-4444-8555-666666666666", nextWed.Date, 40), tempo} {
		p := next(in, mon, lowTue)
		p.Overrides = []Override{skipOf(nextWed), add}
		b := mustGenerate(t, p)
		effective(t, b, p)
		if s := effectiveByID(t, b, p, nextWed.ID); s.Status != "skipped" || s.Type != nextWed.Type {
			t.Fatalf("%s: skipped preview session %+v", add.Anchor.Type, s)
		}
	}
}

// A note (or target) on a slot locks its content but schedules nothing: a
// rest day with a note stays available to make up a missed run, and a run
// with a note is not a user session over the budget.
func TestV4NoteDoesNotFixTheSchedule(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	x := next(in, mon, lowThu)
	x.Overrides = []Override{noteOn(byDate(mon, lowThu))}
	b := mustGenerate(t, x)
	wantRuns(t, "noted rest day", b, lowThu, map[string]float64{lowThu: 43, lowSun: 43})
	effective(t, b, x)

	x = next(in, mon, lowThu)
	x.Overrides = []Override{noteOn(byDate(mon, lowSun))}
	x.Workouts = append(append([]Workout(nil), in.Workouts...), run("tue", lowTue, 80), run("wed", lowWed, 43))
	b = mustGenerate(t, x)
	wantRuns(t, "noted run", b, lowThu, map[string]float64{lowSun: 43})
	if slices.Contains(b.Recommendations, "user_session_exceeds_budget") || slices.Contains(b.Recommendations, "user_key_session_exceeds_budget") {
		t.Fatalf("a note read as a user session %v", b.Recommendations)
	}
	effective(t, b, x)
}

// A short run on a given-up day that the dead band no longer absorbs counts
// once: Sunday keeps its 43 minutes, and a skipped or cancelled session never
// carries a run or missed outcome of its own.
func TestV4ShortRunOnGivenUpDay(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed := byDate(mon, lowWed)
	x := next(in, mon, lowTue)
	x.Overrides = []Override{skipOf(wed)}
	b := mustGenerate(t, x)
	x = next(x, b, lowThu)
	if s := effectiveByID(t, mustGenerate(t, x), x, wed.ID); s.Status != "skipped" || s.Outcome != "" {
		t.Fatalf("skipped without a run %+v", s)
	}
	x.Workouts = append(x.Workouts, run("wed", lowWed, 15))
	b = mustGenerate(t, x)
	wantRuns(t, "short run", b, lowThu, map[string]float64{lowSun: 43})
	if s := effectiveByID(t, b, x, wed.ID); s.Status != "skipped" || s.Outcome != "" {
		t.Fatalf("skipped with a run %+v", s)
	}
	del := next(in, mon, lowThu)
	del.Overrides = []Override{{ID: "o-del-wed", SessionID: wed.ID, Operation: "delete", Anchor: &wed, Revision: 1, Status: "active"}}
	del.Workouts = append(del.Workouts, run("wed-full", lowWed, 45))
	if s := effectiveByID(t, mustGenerate(t, del), del, wed.ID); s.Status != "cancelled" || s.Outcome != "" {
		t.Fatalf("cancelled with a run %+v", s)
	}
}

// Moving a generated session off its day and filling that day with a user
// session (or swapping two generated sessions) hands the old day's outcome to
// the session now on it, without leaking onto the moved session's new date.
func TestV4MoveAwayThenFillSourceDay(t *testing.T) {
	in := lowContext()
	mon := mustGenerate(t, in)
	wed, sun := byDate(mon, lowWed), byDate(mon, lowSun)
	u := userEasy("eeeeeeee-3333-4444-8555-666666666666", lowWed, 40)
	x := next(in, mon, lowTue)
	x.Overrides = []Override{moveTo("wed", wed, lowFri), u}
	b := mustGenerate(t, x)
	x = next(x, b, lowWed)
	b = mustGenerate(t, x)
	x.Workouts = append(x.Workouts, run("wed", lowWed, 40))
	x = next(x, b, lowThu)
	b = mustGenerate(t, x)
	if s := effectiveByID(t, b, x, u.SessionID); s.Outcome != "done" {
		t.Fatalf("user session on moved-from day %+v", s)
	}
	if s := effectiveByID(t, b, x, wed.ID); s.Date != lowFri || s.Outcome != "" || !watchEligible(s, lowThu) || slices.Contains(s.Reasons, "user_session_day") {
		t.Fatalf("moved session on its new day %+v", s)
	}
	// Cancelling the Wednesday user session against the same base must not
	// leave Wednesday's outcome on Friday's moved session.
	cancelled := x
	cancelled.Overrides = append(slices.Clone(x.Overrides), Override{ID: "o-del-u", SessionID: u.SessionID, Operation: "delete", Anchor: u.Anchor, Revision: 3, Status: "active"})
	if s := effectiveByID(t, b, cancelled, wed.ID); s.Date != lowFri || s.Outcome != "" {
		t.Fatalf("moved session after cancelling source-day user session %+v", s)
	}

	// Swapping Wednesday and Sunday: Wednesday's run completes Sunday's moved
	// session on Wednesday while Wednesday's session on Sunday stays pending.
	swap := next(in, mon, lowTue)
	mw, ms := moveTo("w", wed, lowSun), moveTo("s", sun, lowWed)
	ms.Revision = 2
	swap.Overrides = []Override{mw, ms}
	sb := mustGenerate(t, swap)
	swap = next(swap, sb, lowWed)
	sb = mustGenerate(t, swap)
	swap.Workouts = append(swap.Workouts, run("wed", lowWed, 43))
	swap = next(swap, sb, lowThu)
	sb = mustGenerate(t, swap)
	if s := effectiveByID(t, sb, swap, sun.ID); s.Date != lowWed || s.Outcome != "done" {
		t.Fatalf("session moved onto wednesday %+v", s)
	}
	if s := effectiveByID(t, sb, swap, wed.ID); s.Date != lowSun || s.Outcome != "" {
		t.Fatalf("session moved onto sunday %+v", s)
	}
}

// A session moved onto a day whose own session was skipped is the one the
// run that day completes: the skipped session stays given up, so the week
// ahead is the same as when the skipped day had no run at all.
func TestV4MovedSessionOnGivenUpDay(t *testing.T) {
	in := v4Context(lowMon)
	in.Config.AvailableDays = []int{1, 2, 3, 4, 5, 6, 7}
	mon := mustGenerate(t, in)
	monRec, thuRec := byDate(mon, lowMon), byDate(mon, lowThu)
	if monRec.Type != "RECOVERY" || thuRec.Type != "RECOVERY" {
		t.Fatalf("layout %+v %+v", monRec, thuRec)
	}
	// Monday's recovery run moved to Thursday, Thursday's skipped, Thursday
	// run 30 minutes ...
	moved := next(in, mon, lowFri)
	moved.Overrides = []Override{moveTo("mon", monRec, lowThu), skipOf(thuRec)}
	moved.Workouts = append(append([]Workout(nil), in.Workouts...), run("wed", lowWed, 45), run("thu", lowThu, 30))
	// ... is Monday's run on Monday and Thursday's skipped without a run.
	plain := next(in, mon, lowFri)
	plain.Overrides = []Override{skipOf(thuRec)}
	plain.Workouts = append(append([]Workout(nil), in.Workouts...), run("mon", lowMon, 30), run("wed", lowWed, 45))
	a, b := mustGenerate(t, moved), mustGenerate(t, plain)
	if got, want := effectiveMinutes(t, a, moved, lowMon), effectiveMinutes(t, b, plain, lowMon); got != want {
		t.Fatalf("moved %v minutes, plain %v", got, want)
	}
}

// A key session broken off after a few minutes is still owed and is no key
// day: the next day is not forced to recover and can take it.
func TestV4BrokenOffKeySessionIsNoAnchor(t *testing.T) {
	in := v4Context(lowMon)
	in.Config.AvailableDays = []int{1, 2, 3, 4, 5, 6, 7}
	mon := mustGenerate(t, in)
	if s := byDate(mon, lowWed); s.Type != "TEMPO" {
		t.Fatalf("layout %+v", s)
	}
	x := next(in, mon, lowThu)
	x.Workouts = append(append([]Workout(nil), in.Workouts...), run("mon", lowMon, 30), run("wed", lowWed, 3))
	b := mustGenerate(t, x)
	if s := byDate(b, lowThu); s.Type == "RECOVERY" {
		t.Fatalf("thursday recovers from a broken-off session %+v", s)
	}
	quality := 0
	for _, s := range weekSessions(b, lowThu) {
		if s.Type == "TEMPO" || s.Type == "INTERVAL" {
			quality++
		}
	}
	if quality == 0 {
		t.Fatal("the broken-off key session was not made up")
	}
}
