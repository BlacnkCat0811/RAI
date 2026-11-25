package training

import (
	"encoding/json"
	"math"
	"regexp"
	"testing"
)

func watchSeconds(w WatchWorkout) float64 {
	sum := 0.0
	add := func(st *WatchStep, n int) {
		if st != nil && st.Goal.Seconds != nil {
			sum += float64(n) * *st.Goal.Seconds
		}
	}
	add(w.Warmup, 1)
	add(w.Cooldown, 1)
	for _, b := range w.Blocks {
		for i := range b.Steps {
			add(&b.Steps[i], b.Iterations)
		}
	}
	return sum
}

func genSession(typ, focus string, dur float64, steps []Step) Session {
	return Session{ID: StableID("plan", 3), Slot: 3, Date: "2026-11-26", Type: typ, Origin: "generated", Status: "scheduled",
		DurationS: dur, Effort: 5, Steps: steps, Focus: focus, Reasons: []string{}}
}

func mustBuild(t *testing.T, s Session, goal *GoalStatus) WatchWorkout {
	t.Helper()
	w, ok := BuildWatchWorkout("plan", s, goal)
	if !ok {
		t.Fatalf("no watch workout for %s/%s", s.Type, s.Focus)
	}
	return w
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

func TestWatchWorkoutStepTotalsMatchEveryGeneratedStructure(t *testing.T) {
	type spec struct {
		typ, focus string
		dur        float64
		steps      []Step
	}
	var specs []spec
	for _, f := range []string{"tempo", "threshold", "vo2max", "race_wakeup", "race_pace"} {
		for _, cat := range []string{"", "5k", "10k", "half", "marathon"} {
			for lvl := 0; lvl <= 4; lvl++ {
				ws := hardSpec(f, cat, lvl)
				specs = append(specs, spec{ws.Type, f, ws.DurationS, ws.Steps})
			}
		}
	}
	for _, d := range []float64{1800, 2700, 3600} {
		specs = append(specs, spec{"EASY", "strides", d, stridesSteps(d)})
	}
	for _, d := range []float64{3600, 5400, 7200} {
		if st := longRacePaceSteps(d, "marathon", 3); st != nil {
			specs = append(specs, spec{"LONG", "long_race_pace", d, st})
		}
	}
	for _, sp := range specs {
		s := genSession(sp.typ, sp.focus, sp.dur, sp.steps)
		if err := ValidateSession(s); err != nil {
			t.Fatalf("%s/%s invalid: %v", sp.typ, sp.focus, err)
		}
		w := mustBuild(t, s, nil)
		if got := watchSeconds(w); got != sp.dur {
			t.Fatalf("%s/%s: steps total %v, session %v", sp.typ, sp.focus, got, sp.dur)
		}
	}
}

func TestWatchWorkoutQualitySessions(t *testing.T) {
	pace := 270.0
	ws := hardSpec("tempo", "", 2)
	s := genSession(ws.Type, "tempo", ws.DurationS, ws.Steps)
	s.PaceSPerKM, s.TargetHR = &pace, Ptr(165.0)
	w := mustBuild(t, s, nil)
	if w.Warmup == nil || w.Cooldown == nil || w.Warmup.SpeedRange != nil || w.Warmup.HeartRateRange != nil || w.Cooldown.SpeedRange != nil {
		t.Fatalf("tempo warm-up/cool-down must exist without alerts: %+v", w)
	}
	work := w.Blocks[0].Steps[0]
	speed := 1000 / pace
	if len(w.Blocks) != 1 || w.Blocks[0].Iterations != 1 || work.SpeedRange == nil || !near(work.SpeedRange.Low, speed*.97) || !near(work.SpeedRange.High, speed*1.03) || work.SpeedMetric != "average" || work.HeartRateRange != nil {
		t.Fatalf("tempo main step: %+v", w.Blocks)
	}

	ws = hardSpec("threshold", "", 3)
	s = genSession(ws.Type, "threshold", ws.DurationS, ws.Steps)
	s.PaceSPerKM = &pace
	w = mustBuild(t, s, nil)
	b := w.Blocks[0]
	if b.Iterations != 4 || len(b.Steps) != 2 || b.Steps[0].Kind != "work" || b.Steps[1].Kind != "recovery" {
		t.Fatalf("threshold block: %+v", b)
	}
	if !near(b.Steps[0].SpeedRange.Low, speed*.975) || !near(b.Steps[0].SpeedRange.High, speed*1.025) || b.Steps[1].SpeedRange != nil || b.Steps[1].HeartRateRange != nil {
		t.Fatalf("threshold alerts: %+v", b.Steps)
	}

	// Without a pace the work step falls back to heart rate; vo2max has no
	// numeric heart rate, so it carries no alert at all.
	s.PaceSPerKM, s.TargetHR = nil, Ptr(170.0)
	w = mustBuild(t, s, nil)
	if hr := w.Blocks[0].Steps[0].HeartRateRange; hr == nil || hr.Low != 164 || hr.High != 175 {
		t.Fatalf("threshold HR fallback: %+v", w.Blocks[0].Steps[0])
	}
	ws = hardSpec("vo2max", "", 1)
	s = genSession(ws.Type, "vo2max", ws.DurationS, ws.Steps)
	w = mustBuild(t, s, nil)
	if st := w.Blocks[0].Steps[0]; st.SpeedRange != nil || st.HeartRateRange != nil {
		t.Fatalf("vo2max without targets must carry no alert: %+v", st)
	}
}

func TestWatchWorkoutStridesAndLongRacePace(t *testing.T) {
	pace := 360.0
	s := genSession("EASY", "strides", 2700, stridesSteps(2700))
	s.PaceSPerKM = &pace
	w := mustBuild(t, s, nil)
	if w.Warmup == nil || w.Warmup.SpeedRange == nil || w.Warmup.DisplayName != "轻松跑" {
		t.Fatalf("strides easy section needs the easy band: %+v", w.Warmup)
	}
	if !near(w.Warmup.SpeedRange.Low, 1000/(pace*1.08)) || !near(w.Warmup.SpeedRange.High, 1000/(pace*.97)) {
		t.Fatalf("easy band: %+v", w.Warmup.SpeedRange)
	}
	b := w.Blocks[0]
	if b.Iterations != 8 || b.Steps[0].SpeedRange != nil || b.Steps[0].HeartRateRange != nil || b.Steps[0].DisplayName != "加速跑" {
		t.Fatalf("strides must not carry the easy ceiling: %+v", b)
	}
	if w.Cooldown == nil || w.Cooldown.SpeedRange != nil {
		t.Fatalf("strides cool-down: %+v", w.Cooldown)
	}

	steps := longRacePaceSteps(5400, "half", 2)
	s = genSession("LONG", "long_race_pace", 5400, steps)
	s.PaceSPerKM = &pace
	race := 300.0
	w = mustBuild(t, s, &GoalStatus{RacePaceSPerKM: &race})
	if w.Warmup.SpeedRange == nil || w.Cooldown.SpeedRange == nil {
		t.Fatalf("long run easy sections need the easy band: %+v", w)
	}
	work := w.Blocks[0].Steps[0]
	if work.SpeedRange == nil || !near(work.SpeedRange.Low, 1000/race*.97) || !near(work.SpeedRange.High, 1000/race*1.03) || work.DisplayName != "比赛配速" {
		t.Fatalf("race-pace block: %+v", work)
	}
	w = mustBuild(t, s, nil)
	if st := w.Blocks[0].Steps[0]; st.SpeedRange != nil || st.HeartRateRange != nil {
		t.Fatalf("race-pace block without a race pace carries no alert: %+v", st)
	}
}

func TestWatchWorkoutSingleSessions(t *testing.T) {
	s := genSession("RECOVERY", "recovery", 1800, nil)
	s.TargetHR = Ptr(130.0)
	w := mustBuild(t, s, nil)
	st := w.Blocks[0].Steps[0]
	if st.SpeedRange != nil || st.HeartRateRange == nil || st.HeartRateRange.Low != 118 || st.HeartRateRange.High != 134 || *st.Goal.Seconds != 1800 {
		t.Fatalf("recovery: %+v", st)
	}
	if w.Completion == nil || w.Completion.MinRunS == nil || *w.Completion.MinRunS != 900 {
		t.Fatalf("completion: %+v", w.Completion)
	}

	s = genSession("EASY", "aerobic_base", 2400, nil)
	s.TargetHR = Ptr(145.0)
	w = mustBuild(t, s, nil)
	if hr := w.Blocks[0].Steps[0].HeartRateRange; hr == nil || hr.Low != 135 || hr.High != 151 {
		t.Fatalf("easy HR fallback: %+v", w.Blocks[0].Steps[0])
	}
	s.TargetHR = Ptr(65.0)
	w = mustBuild(t, s, nil)
	if hr := w.Blocks[0].Steps[0].HeartRateRange; hr.Low != 60 {
		t.Fatalf("HR floor: %+v", hr)
	}

	race := genSession("RACE", "goal_event", 6000, nil)
	race.DistanceM, race.PaceSPerKM, race.TargetHR = 21097.5, Ptr(284.0), Ptr(170.0)
	w = mustBuild(t, race, nil)
	st = w.Blocks[0].Steps[0]
	if st.Goal.Type != "distance" || *st.Goal.Meters != 21097.5 || st.SpeedRange == nil || st.HeartRateRange != nil {
		t.Fatalf("race: %+v", st)
	}
	race.DurationS = 0
	race.PaceSPerKM = nil
	w = mustBuild(t, race, nil)
	if w.Completion == nil || w.Completion.MinRunM == nil || *w.Completion.MinRunM != math.Round(.5*21097.5) || w.Completion.MinRunS != nil {
		t.Fatalf("distance completion: %+v", w.Completion)
	}

	// A duration override clears the structure (effective.go); the session
	// then runs as one timed block.
	ws := hardSpec("tempo", "", 0)
	s = genSession(ws.Type, "tempo", ws.DurationS, ws.Steps)
	if err := ApplyField(&s, "durationS", json.RawMessage(`3000`)); err != nil {
		t.Fatal(err)
	}
	w = mustBuild(t, s, nil)
	if w.Warmup != nil || len(w.Blocks) != 1 || *w.Blocks[0].Steps[0].Goal.Seconds != 3000 {
		t.Fatalf("unstructured tempo: %+v", w)
	}

	// A user-edited recovery pace is kept through the loose easy band; an
	// unedited one (even with a frozen Z1 pace) stays on heart rate.
	rec := genSession("RECOVERY", "recovery", 1800, nil)
	rec.TargetHR, rec.PaceSPerKM = Ptr(130.0), Ptr(400.0)
	w = mustBuild(t, rec, nil)
	if st := w.Blocks[0].Steps[0]; st.SpeedRange != nil || st.HeartRateRange == nil {
		t.Fatalf("generated recovery keeps heart rate: %+v", st)
	}
	rec.Modified = true
	w = mustBuild(t, rec, nil)
	if r := w.Blocks[0].Steps[0].SpeedRange; r == nil || !near(r.Low, round3(1000/(400*1.08))) || !near(r.High, round3(1000/(400*.97))) {
		t.Fatalf("edited recovery pace band: %+v", w.Blocks[0].Steps[0])
	}
	rec.PaceSPerKM = nil
	w = mustBuild(t, rec, nil)
	if st := w.Blocks[0].Steps[0]; st.SpeedRange != nil || st.HeartRateRange == nil || st.HeartRateRange.Low != 118 {
		t.Fatalf("edited recovery without pace keeps heart rate: %+v", st)
	}

	// Strides and race-pace long runs lose their structure on a duration
	// override; the title and step name fall back to the session type.
	for _, c := range []struct {
		typ, focus, title, step string
		steps                   []Step
	}{
		{"EASY", "strides", "RAI 轻松跑 · 50分钟", "轻松跑", stridesSteps(2700)},
		{"LONG", "long_race_pace", "RAI 长距离跑 · 50分钟", "长距离跑", []Step{{Kind: "warmup", DurationS: 1800, Effort: 3}, {Kind: "work", DurationS: 2400, Effort: 6}, {Kind: "cooldown", DurationS: 1200, Effort: 3}}},
	} {
		x := genSession(c.typ, c.focus, 2700, c.steps)
		if err := ApplyField(&x, "durationS", json.RawMessage(`3000`)); err != nil {
			t.Fatal(err)
		}
		w = mustBuild(t, x, nil)
		if w.DisplayName != c.title || len(w.Blocks) != 1 || w.Blocks[0].Steps[0].DisplayName != c.step {
			t.Fatalf("%s after duration override: %q / %+v", c.focus, w.DisplayName, w.Blocks[0].Steps[0])
		}
	}

	if _, ok := BuildWatchWorkout("plan", Session{Type: "EASY", Status: "scheduled", Date: "2026-11-26"}, nil); ok {
		t.Fatal("a session without a goal must not map")
	}
}

func TestWatchWorkoutManualSessions(t *testing.T) {
	// The App's field-test session: user added, structured, no targets.
	steps := []Step{{Kind: "warmup", DurationS: 900, Effort: 3}, {Kind: "work", DurationS: 1800, Effort: 9}, {Kind: "cooldown", DurationS: 600, Effort: 2}}
	s := Session{ID: "11111111-1111-4111-8111-111111111111", Date: "2026-11-27", Type: "TEMPO", Origin: "user_added", Status: "scheduled", DurationS: 3300, Effort: 9, Steps: steps}
	w := mustBuild(t, s, nil)
	if w.Completion != nil {
		t.Fatalf("user-added sessions carry no completion threshold: %+v", w.Completion)
	}
	for _, st := range []*WatchStep{w.Warmup, &w.Blocks[0].Steps[0], w.Cooldown} {
		if st.SpeedRange != nil || st.HeartRateRange != nil {
			t.Fatalf("field test steps carry no alert: %+v", st)
		}
	}
	if watchSeconds(w) != 3300 {
		t.Fatalf("field test total: %v", watchSeconds(w))
	}
	s.PaceSPerKM = Ptr(250.0)
	w = mustBuild(t, s, nil)
	if r := w.Blocks[0].Steps[0].SpeedRange; r == nil || !near(r.Low, 4*.97) || !near(r.High, 4*1.03) {
		t.Fatalf("manual pace band: %+v", w.Blocks[0].Steps[0])
	}
	s.PaceSPerKM, s.TargetHR = nil, Ptr(160.0)
	w = mustBuild(t, s, nil)
	if hr := w.Blocks[0].Steps[0].HeartRateRange; hr == nil || hr.Low != 152 || hr.High != 166 {
		t.Fatalf("manual HR band: %+v", w.Blocks[0].Steps[0])
	}
	// A distance-only manual run.
	d := Session{ID: s.ID, Date: s.Date, Type: "EASY", Origin: "user_added", Status: "scheduled", DistanceM: 8000}
	w = mustBuild(t, d, nil)
	if g := w.Blocks[0].Steps[0].Goal; g.Type != "distance" || *g.Meters != 8000 {
		t.Fatalf("distance goal: %+v", g)
	}
}

var uuidV5ish = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestWatchPlanIDIsStableAndSensitive(t *testing.T) {
	pace := 300.0
	ws := hardSpec("threshold", "", 2)
	s := genSession(ws.Type, "threshold", ws.DurationS, ws.Steps)
	s.PaceSPerKM = &pace
	a := mustBuild(t, s, nil)
	if !uuidV5ish.MatchString(a.PlanID) {
		t.Fatalf("plan ID format: %s", a.PlanID)
	}
	if b := mustBuild(t, s, nil); b.PlanID != a.PlanID {
		t.Fatal("same session, different plan ID")
	}
	// Unrelated fields of the session do not enter the projection.
	s2 := s
	s2.Notes, s2.Outcome, s2.Reasons = "changed", "partial", []string{"x"}
	if b := mustBuild(t, s2, nil); b.PlanID != a.PlanID {
		t.Fatal("notes/outcome changed the plan ID")
	}
	for name, mut := range map[string]func(*Session){
		"pace": func(x *Session) { x.PaceSPerKM = Ptr(301.0) },
		"date": func(x *Session) { x.Date = "2026-11-27" },
		"id":   func(x *Session) { x.ID = StableID("plan", 4) },
		"steps": func(x *Session) {
			x.Steps = append([]Step(nil), x.Steps...)
			x.Steps[1].Repeats++
			x.DurationS += float64(x.Steps[1].DurationS + x.Steps[1].RecoveryS)
		},
	} {
		c := s
		mut(&c)
		if b := mustBuild(t, c, nil); b.PlanID == a.PlanID {
			t.Fatalf("%s change kept the plan ID", name)
		}
	}
	if b, _ := BuildWatchWorkout("other-plan", s, nil); b.PlanID == a.PlanID {
		t.Fatal("plan change kept the plan ID")
	}
}

func TestDecorateEffectiveWatchWorkouts(t *testing.T) {
	mk := func(slot int, date, typ, status, outcome string) Session {
		s := genSession(typ, "", 1800, nil)
		s.ID, s.Slot, s.Date, s.Status, s.Outcome = StableID("plan", slot), slot, date, status, outcome
		if typ == "REST" {
			s.DurationS, s.Effort = 0, 0
		}
		return s
	}
	sessions := []Session{
		mk(0, "2026-11-24", "EASY", "scheduled", ""),        // before asOf
		mk(1, "2026-11-25", "EASY", "scheduled", "done"),    // done today
		mk(2, "2026-11-25", "EASY", "scheduled", "partial"), // partial stays
		mk(3, "2026-11-26", "REST", "scheduled", ""),        // rest
		mk(4, "2026-11-26", "EASY", "skipped", ""),          // skipped
		mk(5, "2026-11-27", "EASY", "cancelled", ""),        // cancelled
		mk(6, "2026-11-27", "LONG", "scheduled", ""),        // future
		mk(7, "2026-11-25", "EASY", "scheduled", "missed"),  // missed
	}
	eff := Effective{PlanID: "plan", Base: Base{AsOf: "2026-11-25", Sessions: sessions}}
	DecorateEffectiveWatchWorkouts(&eff)
	want := map[int]bool{2: true, 6: true}
	for i, s := range eff.Sessions {
		if (s.WatchWorkout != nil) != want[i] {
			t.Fatalf("session %d (%s %s %s): watchWorkout=%v", i, s.Type, s.Status, s.Outcome, s.WatchWorkout != nil)
		}
	}
	for _, s := range sessions {
		if s.WatchWorkout != nil {
			t.Fatal("decoration changed the caller's sessions")
		}
	}
	// Without asOf (training_plan/v3) every scheduled running session maps.
	eff = Effective{PlanID: "plan", Base: Base{Sessions: sessions[:1]}}
	DecorateEffectiveWatchWorkouts(&eff)
	if eff.Sessions[0].WatchWorkout == nil {
		t.Fatal("v3 plan session not decorated")
	}

	p := Plan{Effective: &Effective{PlanID: "plan", Base: Base{AsOf: "2026-11-25", Sessions: sessions}}}
	orig := p.Effective
	DecoratePlanWatchWorkouts(&p)
	if p.Effective == orig || p.Effective.Sessions[2].WatchWorkout == nil || orig.Sessions[2].WatchWorkout != nil {
		t.Fatal("plan decoration must work on a copy")
	}
	DecoratePlanWatchWorkouts(&Plan{})
	DecorateEffectiveWatchWorkouts(nil)

	// Persisted bytes stay the same: an undecorated session omits the field.
	b, _ := json.Marshal(sessions[0])
	if regexp.MustCompile(`watchWorkout`).Match(b) {
		t.Fatal("undecorated session serializes watchWorkout")
	}
}
