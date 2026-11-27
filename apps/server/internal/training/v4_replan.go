package training

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
)

// In-week layer of training_plan/v4.6.
//
// The current week starts as its template. While the runner follows it (no
// missed or short session, no unplanned run, no schedule-relevant user change,
// nothing holding today back) the remaining days stay the template, byte for
// byte. Once the week deviates, the remaining days [open .. Sunday] are laid
// out again from what is left of the week's budget, and they stay replanned
// until the week ends: the closed days then no longer match the template, so
// falling back to it would lose what an earlier day moved.
//
// The budget is the only total: generated sessions, user sessions and every
// run of the week count against it. User sessions are never cut; generated
// work makes room for them. Template days are kept first, the days with a run
// are the fatigue anchors, single sessions never exceed the template's own
// easy and long durations, and weeks that reduce volume (recovery, return,
// taper, post-race) never make missed volume up.

// weekFacts are the facts of the current week the in-week layer works from.
type weekFacts struct {
	w, td, open int // open: the first day still to plan
	// Closed days: the effective plan, what was run and what counts.
	plannedClosed, actualClosed, credited float64
	// band: the run minutes the dead band set aside (credited as planned or
	// as nothing); beyond ExtraVolumeS in all the week counts what was run.
	band                       float64
	shortfall, extraDay, drift bool
	creditedRuns               int
	ranKey, newRun             [7]bool
	doneFocus                  []string
	userQuality                int
	longDone, stridesDone      bool
	// Sessions the user gave up (skipped, cancelled): not made up.
	waivedS     float64
	waivedRuns  int
	waivedFocus []string
	waivedLong  bool
	// waivedDay: what was given up on each day of the week, so that a run
	// on that day is not counted on top of it.
	waivedDay     [7]float64
	waivedDayRuns [7]int
	// userClosed: user sessions (added or moved) on closed days;
	// userOther: one of the user's sessions is not a quality session.
	userClosed int
	userOther  bool
	// Open days fixed by the user, and generated slots that must keep their
	// content because an override applies to them. userFixed and userFixedS
	// are the part the user scheduled (added, moved, or a changed duration or
	// type); a slot kept only for a note or target is generated work.
	fixedS                  float64
	fixedRuns               int
	userFixedS              float64
	userFixed               int
	fixedOther, longFixed   bool
	fixed, fixedKey, fixedQ [7]bool
	locked                  [7]bool
	fixedFocus              []string
	// The week's reference: template sizes and the template without user
	// sessions.
	easyCap, longCap float64
	pureRuns         int
	pureLong         bool
}

func ceil60(v float64) float64 { return math.Ceil(v/60) * 60 }

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// raceEve rests the eve of the race in a week's template, also when it
// closes the week before the race week.
func (g *v4) raceEve(w int, tmpl []Session) {
	for d := range tmpl {
		if i := 7*w + d; g.goal != nil && i == g.goal.idx-1 && tmpl[d].Type != "REST" {
			tmpl[d] = g.rest(i, "pre_race_rest")
		}
	}
}

// pureTemplate is the week's template without any user session: the plan's
// own number of runs and its long run.
func (g *v4) pureTemplate(w int, s WeekSummary) []Session {
	uk, mk, pn, n := g.userKey, g.movedKey, g.pinned, len(g.recs)
	g.userKey, g.movedKey, g.pinned = map[int]float64{}, map[int]float64{}, map[int]Session{}
	out := g.template(w, s)
	g.userKey, g.movedKey, g.pinned = uk, mk, pn
	g.recs = g.recs[:n]
	g.raceEve(w, out)
	return out
}

// resolved is a week's sessions merged with the overrides (user-added and
// moved sessions included, wherever they now lie), sorted.
func (g *v4) resolved(week []Session) []Session {
	if m, e := ResolveEffectiveVersion(Base{Sessions: append([]Session(nil), week...), Recommendations: []string{}}, g.in.Overrides, MergeVersion); e == nil {
		return m.Sessions
	}
	return week
}

// displacedBy is the day layer that took the key session off day i, as day
// i published it: daily readiness or session recovery replaced that day's own
// key session. Empty when the day kept it (a missed session).
func (g *v4) displacedBy(i int) string {
	x, ok := g.prevSessions[i]
	if !ok || x.ChangedFrom == nil || x.ChangedFrom.Date != x.Date || !isKey(x.ChangedFrom.Type) || x.ChangedFrom.Type == "RACE" {
		return ""
	}
	switch x.ChangedFrom.Reason {
	case "daily_readiness_reschedule", "session_recovery_reschedule":
		return x.ChangedFrom.Reason
	}
	return ""
}

// mergedWeek is week w as the user sees it: the resolved sessions dated in w.
func (g *v4) mergedWeek(w int, week []Session) []Session {
	out := []Session{}
	for _, s := range g.resolved(week) {
		if i, e := g.idx(s.Date); e == nil && floorDiv(i, 7) == w {
			out = append(out, s)
		}
	}
	return out
}

// mergedPlannedS is the running time week w schedules as the user sees it:
// sessions moved in or out, edited, skipped or cancelled included.
func (g *v4) mergedPlannedS(w int, week []Session) float64 {
	sum := 0.0
	for _, s := range g.mergedWeek(w, week) {
		if s.Status == "scheduled" && isRun(s.Type) {
			sum += s.DurationS
		}
	}
	return sum
}

// filler is the template's non-key run of week w on day d: an easy run (with
// strides when asked), or the easy or recovery run of a post-race or return
// week.
func (g *v4) filler(w, d int, dur float64, s WeekSummary, strides bool) Session {
	i, wr := 7*w+d, "week_state_"+s.State
	if s.Phase == "post" || s.State == "return" {
		focus := "aerobic_base"
		if s.Phase == "post" && g.goal != nil && w == g.goal.week+1 {
			focus = "recovery"
		}
		x := g.easy(i, dur, focus, wr)
		if s.Phase == "post" {
			x.Reasons = append(x.Reasons, "post_event_recovery")
		}
		return x
	}
	focus := "aerobic_base"
	if strides {
		focus = "strides"
	}
	return g.easy(i, dur, focus, wr)
}

func (g *v4) restToday() bool {
	return g.sig.readiness != nil && !g.sig.estimated && *g.sig.readiness < g.p.ReadinessRest
}

func (g *v4) lowToday() bool {
	return (g.sig.readiness != nil && *g.sig.readiness < g.p.ReadinessLow) || g.acwr() > g.p.ACWRRecover
}

func (g *v4) weekFacts(w int, week, tmpl, pure []Session, s WeekSummary) *weekFacts {
	p := g.p
	f := &weekFacts{w: w, td: g.today - 7*w}
	f.open = f.td
	if g.closedToday() {
		f.open = f.td + 1
	}
	special := s.Phase == "post" || s.State == "return"
	filler := func(x Session) bool {
		if special {
			return isRun(x.Type)
		}
		return x.Type == "EASY"
	}
	pureEasy := 0.0
	for _, x := range tmpl {
		if filler(x) {
			f.easyCap = max(f.easyCap, x.DurationS)
		}
		if x.Type == "LONG" {
			f.longCap = max(f.longCap, x.DurationS)
		}
	}
	for _, x := range pure {
		if isRun(x.Type) {
			f.pureRuns++
		}
		if filler(x) {
			pureEasy = max(pureEasy, x.DurationS)
		}
		if x.Type == "LONG" {
			f.pureLong = true
			if f.longCap == 0 {
				f.longCap = x.DurationS
			}
		}
	}
	if f.easyCap == 0 {
		f.easyCap = pureEasy
	}
	if f.easyCap == 0 {
		f.easyCap = p.MinSessionS
		if f.pureRuns > 0 {
			f.easyCap = max(p.MinSessionS, min(p.MaxEasyS, ceil60(s.BudgetS/float64(f.pureRuns))))
		}
	}
	planned := [7]float64{}
	closed := [7][]Session{}
	// hasPlan: a closed day with a scheduled run, also one without a
	// duration (a user session given by its distance only).
	hasPlan := [7]bool{}
	waive := func(x Session, d int) {
		f.waivedS += x.DurationS
		f.waivedRuns++
		if d >= 0 && d < 7 {
			f.waivedDay[d] += x.DurationS
			f.waivedDayRuns[d]++
		}
		switch x.Type {
		case "LONG":
			f.waivedLong = true
		case "TEMPO", "INTERVAL":
			f.waivedFocus = append(f.waivedFocus, x.Focus)
		}
	}
	// Open slots an override applies to keep their published content when
	// the user changed their schedule or they carry a run: laying such a slot
	// out again (or resting it) would drop the session the change applies to.
	// A rest day with only a note stays open. view is the week with that
	// content, so what counts is what those days will show.
	view := slices.Clone(week)
	for d := f.open; d < 7; d++ {
		id := week[d].ID
		if !g.locked[id] {
			continue
		}
		x, ok := g.prevSessions[7*w+d]
		if !ok {
			x = week[d]
		}
		if g.givenUp[id] || g.reshaped[id] || isRun(x.Type) {
			f.locked[d] = true
			view[d] = x
		}
	}
	for _, x := range g.resolved(view) {
		i, e := g.idx(x.Date)
		if e != nil || !isRun(x.Type) {
			continue
		}
		d := i - 7*w
		generated := x.Origin == "generated"
		if floorDiv(i, 7) != w {
			// A generated session of this week the user moved to another
			// week is given up here; it counts in the week it went to.
			if generated && x.Slot >= 7*w && x.Slot < 7*w+7 {
				waive(x, x.Slot-7*w)
			}
			continue
		}
		moved := generated && x.Date != g.date(x.Slot)
		if x.Status != "scheduled" || g.skipped[i] {
			// Given up (cancelled, skipped, or its day's execution marked
			// skipped; a session moved onto a day is the one executed
			// there): generated work is waived, a user session simply
			// leaves the plan.
			if generated {
				waive(x, d)
			}
			continue
		}
		user := x.Origin == "user_added"
		if (user || moved) && x.Type != "TEMPO" && x.Type != "INTERVAL" {
			f.userOther = true
		}
		if d < f.open {
			planned[d] += x.DurationS
			hasPlan[d] = true
			closed[d] = append(closed[d], x)
			if user || moved {
				f.userClosed++
			}
			continue
		}
		edited := generated && !moved && f.locked[d]
		if !user && !moved && !edited {
			continue
		}
		scheduled := user || moved || g.reshaped[x.ID]
		f.fixed[d] = true
		f.fixedS += x.DurationS
		f.fixedRuns++
		if scheduled {
			f.userFixedS += x.DurationS
			f.userFixed++
		}
		switch x.Type {
		case "TEMPO", "INTERVAL":
			f.fixedKey[d], f.fixedQ[d] = true, true
			if user {
				f.userQuality++
			} else {
				f.fixedFocus = append(f.fixedFocus, x.Focus)
			}
		case "LONG":
			f.fixedKey[d], f.longFixed = true, true
			f.fixedOther = f.fixedOther || scheduled
		default:
			f.fixedOther = f.fixedOther || scheduled
		}
	}
	// dayCredit: what each closed day counts against the budget; counted: the
	// day's run counted as one of the week's runs without a plan of its own.
	dayCredit, counted := [7]float64{}, [7]bool{}
	for d := 0; d < f.open; d++ {
		i := 7*w + d
		pre := slices.Contains(week[d].Reasons, "plan_not_started")
		f.plannedClosed += planned[d]
		if hasPlan[d] && planned[d] == 0 {
			// Without a duration, the session planned what was run.
			f.plannedClosed += g.runS[i]
		}
		f.actualClosed += g.runS[i]
		credited := f.credited
		// What the day counts against the budget. A run within the dead
		// band of its plan counts as planned and a short unplanned run as
		// nothing, so that a few minutes more or less do not reshape the
		// days ahead; missed, short and long-unplanned days count what was
		// run.
		switch {
		case planned[d] > 0 && g.runS[i] < p.DoneRatio*planned[d]:
			f.shortfall = true
			f.credited += g.runS[i]
		case planned[d] > 0:
			f.creditedRuns++
			if math.Abs(g.runS[i]-planned[d]) <= p.ExtraVolumeS {
				f.credited += planned[d]
				f.band += g.runS[i] - planned[d]
			} else {
				f.credited += g.runS[i]
			}
		case hasPlan[d] && g.runN[i] > 0:
			// A planned session without a duration: the run is that session
			// and counts what was run.
			f.creditedRuns++
			f.credited += g.runS[i]
		case hasPlan[d]:
			f.shortfall = true
		case g.runN[i] > 0 && g.runS[i] >= p.DoneRatio*f.easyCap:
			// An unplanned run of a meaningful length: it counts as one of
			// the week's runs and is a new fatigue anchor.
			f.creditedRuns++
			f.extraDay = f.extraDay || !pre
			f.newRun[d] = !isRun(tmpl[d].Type)
			f.credited += g.runS[i]
		default:
			f.band += g.runS[i]
		}
		dayCredit[d] = f.credited - credited
		counted[d] = !hasPlan[d] && dayCredit[d] > 0
		for _, x := range closed[d] {
			// Only a completed session is done and anchors the spacing of key
			// days, as for the days of last week (keyDays): a key session
			// broken off after a few minutes is still owed.
			if !g.done(i, x) {
				continue
			}
			if isKey(x.Type) {
				f.ranKey[d] = true
			}
			switch x.Type {
			case "LONG":
				f.longDone = true
			case "TEMPO", "INTERVAL":
				if x.Origin == "user_added" {
					f.userQuality++
				} else {
					f.doneFocus = append(f.doneFocus, x.Focus)
				}
			}
			if x.Focus == "strides" {
				f.stridesDone = true
			}
		}
		if !pre && !userDay(week[d]) && (week[d].Type != tmpl[d].Type || math.Abs(week[d].DurationS-tmpl[d].DurationS) >= 60) {
			f.drift = true
		}
	}
	if math.Abs(f.band) > p.ExtraVolumeS {
		// The small differences add up to more than the dead band.
		f.credited = f.actualClosed
		for d := 0; d < f.open; d++ {
			dayCredit[d] = g.runS[7*w+d]
		}
	}
	for d := 0; d < f.open; d++ {
		if f.waivedDayRuns[d] == 0 {
			continue
		}
		// A run on a day whose session was given up stands for that session,
		// so the day is not counted twice: the part of what the day counts
		// beyond its own plan (a session moved or added there keeps its run).
		extra := dayCredit[d]
		if hasPlan[d] {
			extra = 0
			if planned[d] > 0 {
				extra = dayCredit[d] - planned[d]
			}
		}
		if extra > 0 {
			f.waivedS -= min(extra, f.waivedDay[d])
		}
		if counted[d] {
			f.waivedRuns--
		}
	}
	return f
}

// userDay reports a slot that gave way to a user session: the session's own
// day or a run shortened or rested for its budget. Such a day differs from
// the template because of the user's session, which keeps its own causes.
func userDay(x Session) bool {
	if slices.Contains(x.Reasons, "user_session_day") || slices.Contains(x.Reasons, "user_key_session_day") {
		return true
	}
	return x.ChangedFrom != nil && (x.ChangedFrom.Reason == "user_session_budget" || x.ChangedFrom.Reason == "user_key_session_budget")
}

// replannedBefore: the previous version already laid out this week's
// remaining days again (an open day carries an in-week change). The week
// stays replanned to its end, also when the cause is gone: a replanning
// without deviation reproduces the template anyway.
func (g *v4) replannedBefore(w int) bool {
	x, ok := g.prevWeeks[w]
	if !ok || x.Detail != "current" || x.ConfigRevision != g.in.ConfigRevision || x.DecidedOn < g.date(7*w) {
		return false
	}
	for i := max(g.today, 7*w); i < 7*w+7; i++ {
		if s, ok := g.prevSessions[i]; ok && (s.ChangedFrom != nil || userDay(s)) {
			return true
		}
	}
	return false
}

// scheduleOverride reports a user change that bears on week w's schedule: an
// added, moved, skipped or cancelled session, a changed duration or type, or a
// skipped execution. Notes, targets and effort do not move anything.
func (g *v4) scheduleOverride(w int) bool {
	in := func(date string) bool {
		i, e := g.idx(date)
		return e == nil && floorDiv(i, 7) == w
	}
	for _, o := range ActiveOverrides(g.in.Overrides) {
		if o.Status != "active" {
			continue
		}
		switch o.Operation {
		case "add", "move", "skip", "delete":
		case "edit":
			if o.Path != "durationS" && o.Path != "type" {
				continue
			}
		default:
			continue
		}
		if o.Anchor != nil && (in(o.Anchor.Date) || (o.Anchor.Origin == "generated" && o.Anchor.Slot >= 0 && in(g.date(o.Anchor.Slot)))) {
			return true
		}
		var to string
		if o.Operation == "move" && json.Unmarshal(o.Value, &to) == nil && in(to) {
			return true
		}
	}
	for i := 7 * w; i < 7*w+7; i++ {
		if g.skipped[i] {
			return true
		}
	}
	return false
}

// needsReplan is the trigger gate: false while the week follows its template.
func (g *v4) needsReplan(f *weekFacts, tmpl []Session) bool {
	if f.shortfall || f.extraDay || f.drift || math.Abs(f.actualClosed-f.plannedClosed) > g.p.ExtraVolumeS || g.scheduleOverride(f.w) || g.replannedBefore(f.w) {
		return true
	}
	if f.open == f.td {
		x := tmpl[f.td]
		if (g.restToday() && isRun(x.Type)) || (g.lowToday() && isKey(x.Type) && x.Type != "RACE") {
			return true
		}
	}
	if ri, _, ok := g.readyIdx(); ok {
		for d := max(f.open, 0); d < 7; d++ {
			if 7*f.w+d < ri && (tmpl[d].Type == "TEMPO" || tmpl[d].Type == "INTERVAL") {
				return true
			}
		}
	}
	return false
}

// inWeek applies the in-week and day layers to the current week w (not a race
// week): nothing while the week follows its template, else replan.
func (g *v4) inWeek(w int, week, tmpl []Session, s *WeekSummary) {
	f := g.weekFacts(w, week, tmpl, g.pureTemplate(w, *s), *s)
	if !g.needsReplan(f, tmpl) {
		return
	}
	g.replan(f, week, tmpl, s)
	g.replanned = true
}

// replan lays out the remaining days of the current week.
func (g *v4) replan(f *weekFacts, week, tmpl []Session, s *WeekSummary) {
	p := g.p
	w, td := f.w, f.td
	B := s.BudgetS
	today := f.open == td
	rest := today && g.restToday()
	low := today && g.lowToday()
	ri, riReason, recovering := g.readyIdx()
	wr := "week_state_" + s.State

	// 1. Open days and the budget left for generated work.
	avail := []int{}
	for d := f.open; d < 7; d++ {
		i := 7*w + d
		_, pinned := g.pinned[i]
		switch {
		case !g.avail[d] || f.fixed[d] || f.locked[d] || pinned || tmpl[d].Type == "RACE":
		case g.goal != nil && (i == g.goal.idx || i == g.goal.idx-1):
		case d == td && rest:
		default:
			avail = append(avail, d)
		}
	}
	if rest && isRun(tmpl[td].Type) && !isKey(tmpl[td].Type) && !f.fixed[td] && !f.locked[td] {
		// Very low readiness rests today; the run is not made up.
		f.waivedS += tmpl[td].DurationS
		f.waivedRuns++
	}
	rem := max(0, B-f.credited-f.waivedS-f.fixedS)
	noMakeup := s.Phase == "taper" || s.Phase == "post" || s.State == "recover" || s.State == "return" || s.State == "taper" || s.State == "post"
	if noMakeup {
		left := 0.0
		for _, d := range avail {
			if isRun(tmpl[d].Type) {
				left += tmpl[d].DurationS
			}
		}
		rem = min(rem, left)
	}

	// 2. How many generated runs.
	left := max(0, f.pureRuns-f.creditedRuns-f.fixedRuns-f.waivedRuns)
	if left == 0 && rem >= p.MinSessionS && len(avail) > 0 && !noMakeup {
		left = 1
	}
	n := 0
	switch {
	case len(avail) == 0 || left == 0:
	case rem >= p.MinSessionS:
		n = min(len(avail), left, int(rem/p.MinSessionS))
	case rem > 0 && f.credited+f.fixedS+p.MinSessionS <= B*p.OverBudget:
		n = 1
	}

	// 3. Days: template days first unless next to an unplanned run; then the
	// day farthest from every run (long-run day first, template days and
	// earlier days on ties). Adjacent days are allowed when nothing else is.
	prio := map[int]int{}
	for k, d := range g.chooseDays(len(g.days)) {
		prio[d] = k
	}
	anchors := []int{}
	for d := -2; d < f.open; d++ {
		if g.runN[7*w+d] > 0 {
			anchors = append(anchors, d)
		}
	}
	for d := f.open; d < 7; d++ {
		if f.fixed[d] {
			anchors = append(anchors, d)
		}
	}
	dist := func(d int, chosen []int) int {
		best := math.MaxInt
		for _, a := range append(append([]int(nil), anchors...), chosen...) {
			best = min(best, absInt(d-a))
		}
		return best
	}
	keep := []int{}
	for _, d := range avail {
		near := false
		for a := 0; a < f.open; a++ {
			near = near || (f.newRun[a] && absInt(d-a) < 2)
		}
		if isRun(tmpl[d].Type) && !near {
			keep = append(keep, d)
		}
	}
	if len(keep) > n {
		sort.SliceStable(keep, func(a, b int) bool {
			x, y := keep[a], keep[b]
			if (x == g.longDay) != (y == g.longDay) {
				return x == g.longDay
			}
			if dx, dy := dist(x, nil), dist(y, nil); dx != dy {
				return dx > dy
			}
			return x < y
		})
		keep = keep[:n]
	}
	chosen := keep
	for len(chosen) < n {
		best, bestD := -1, -1
		if slices.Contains(avail, g.longDay) && !slices.Contains(chosen, g.longDay) {
			best = g.longDay
		} else {
			for _, d := range avail {
				if slices.Contains(chosen, d) {
					continue
				}
				dd := dist(d, chosen)
				if best < 0 || dd > bestD || (dd == bestD && isRun(tmpl[d].Type) && !isRun(tmpl[best].Type)) {
					best, bestD = d, dd
				}
			}
		}
		chosen = append(chosen, best)
	}
	slices.Sort(chosen)

	// 4. Key sessions: the long run, then the quality sessions still owed.
	keyAt := map[int]bool{}
	// Last weekend's key days as they were done: moved, user-added and
	// generated key sessions with a run that completed them.
	for _, d := range g.keyDays(w, week, 7) {
		if d < 0 {
			keyAt[d] = true
		}
	}
	for d := 0; d < 7; d++ {
		if (d < f.open && f.ranKey[d]) || (d >= f.open && f.fixedKey[d]) {
			keyAt[d] = true
		}
	}
	for _, d := range []int{7, 8} {
		if _, ok := g.fixedKey(7*w + d); ok {
			keyAt[d] = true
		}
	}
	spaced := func(d int) bool {
		for k := range keyAt {
			if absInt(d-k) < p.HardSpacingDays {
				return false
			}
		}
		return true
	}
	assigned := map[int]Session{}
	origin := map[int]int{}
	dropped, recoveryHit, todayHit := false, false, false
	if f.pureLong && !f.longDone && !f.waivedLong && !f.longFixed {
		long := f.longCap
		if long == 0 {
			long = floor60(min(max(B*p.LongShare, p.LongMinS), g.longMax()))
		}
		cands := []int{}
		switch {
		case g.longDay == td && (low || rest):
			// Today's readiness takes the long run off its day: it moves to a
			// later chosen day of this week now, as a quality session does, so
			// tomorrow shows what today did.
			for _, d := range chosen {
				if d > td {
					cands = append(cands, d)
				}
			}
		default:
			// Prefer the configured long-run day when chosen, then fall back to
			// the closest remaining chosen days (later day first on a tie) so
			// an adjacent unplanned run, a fixed session on longDay, or a key
			// session next to longDay moves the long run instead of dropping it
			// silently.
			cands = append(cands, chosen...)
			sort.SliceStable(cands, func(a, b int) bool {
				x, y := cands[a], cands[b]
				dx, dy := absInt(x-g.longDay), absInt(y-g.longDay)
				if dx != dy {
					return dx < dy
				}
				if (x > g.longDay) != (y > g.longDay) {
					return x > g.longDay
				}
				return x < y
			})
		}
		placed := false
		for _, d := range cands {
			if (d == td && low) || !spaced(d) || (d != g.longDay && rem < p.LongMinS) {
				continue
			}
			assigned[d], origin[d], keyAt[d], placed = g.longRun(7*w+d, long, *s), g.longDay, true, true
			break
		}
		dropped = !placed && g.longDay < f.open
	}
	owed := append([]string(nil), s.HardFocus...)
	take := func(focus string) {
		if k := slices.Index(owed, focus); k >= 0 {
			owed = slices.Delete(owed, k, k+1)
		} else if len(owed) > 0 {
			owed = owed[:len(owed)-1]
		}
	}
	for _, xs := range [][]string{f.doneFocus, f.waivedFocus, f.fixedFocus} {
		for _, x := range xs {
			take(x)
		}
	}
	for k := 0; k < f.userQuality; k++ {
		take("")
	}
	longAt := -1
	for d, x := range assigned {
		if x.Type == "LONG" {
			longAt = d
		}
	}
	lvl := g.level(*s)
	for _, focus := range owed {
		o := -1
		for d, x := range tmpl {
			if (x.Type == "TEMPO" || x.Type == "INTERVAL") && x.Focus == focus {
				o = d
				break
			}
		}
		hit := false
		if o >= f.open && recovering && 7*w+o < ri {
			recoveryHit, hit = true, true
		}
		if o == td && today && (low || rest) {
			todayHit, hit = true, true
		}
		cands := []int{}
		for _, d := range chosen {
			if _, ok := assigned[d]; ok || (d == td && low) || (recovering && 7*w+d < ri) || !spaced(d) {
				continue
			}
			cands = append(cands, d)
		}
		sort.SliceStable(cands, func(a, b int) bool {
			x, y := cands[a], cands[b]
			if (x == o) != (y == o) {
				return x == o
			}
			if longAt >= 0 {
				if dx, dy := absInt(x-longAt), absInt(y-longAt); dx != dy {
					return dx > dy
				}
			}
			return x < y
		})
		if len(cands) == 0 {
			switch {
			case o >= 0 && o < f.open:
				dropped = true
			case !hit:
				g.recs = append(g.recs, "quality_session_not_placed")
			}
			continue
		}
		d := cands[0]
		assigned[d], origin[d], keyAt[d] = g.hard(7*w+d, focus, lvl, wr), o, true
	}

	// Recovery after a key day, easy runs on the other days.
	keyDay := func(d int) bool {
		if keyAt[d] {
			return true
		}
		_, ok := g.fixedKey(7*w + d)
		return ok
	}
	recovery, easy := []int{}, []int{}
	for _, d := range chosen {
		if _, ok := assigned[d]; ok {
			continue
		}
		// Monday follows the template's rule: the week repeats, so its Sunday
		// key session stands for last week's.
		if keyDay(d-1) || (d == 0 && isKey(tmpl[6].Type)) || (d == td && low && isKey(tmpl[td].Type)) {
			recovery = append(recovery, d)
		} else {
			easy = append(easy, d)
		}
	}

	// 5. Durations within the budget and the per-session caps.
	keys := func() []int {
		out := []int{}
		for d := range assigned {
			out = append(out, d)
		}
		slices.Sort(out)
		return out
	}
	used := 0.0
	for _, d := range keys() {
		used += assigned[d].DurationS
	}
	spare := rem - used - float64(len(recovery))*p.RecoverySessionS
	sort.SliceStable(easy, func(a, b int) bool { return prio[easy[a]] < prio[easy[b]] })
	for len(easy) > 1 && spare/float64(len(easy)) < p.MinSessionS {
		easy = easy[:len(easy)-1]
	}
	slices.Sort(easy)
	each := 0.0
	if len(easy) > 0 {
		each = floor60(max(p.MinSessionS, min(spare/float64(len(easy)), f.easyCap)))
	}
	limit := B * p.OverBudget
	if f.userFixedS > 0 {
		limit = B
	}
	if noMakeup {
		// A rescheduled key session replaces other work; it never adds to it.
		limit = min(limit, f.credited+f.fixedS+rem)
	}
	total := func() float64 {
		t := f.credited + f.fixedS + float64(len(recovery))*p.RecoverySessionS + float64(len(easy))*each
		for _, d := range keys() {
			t += assigned[d].DurationS
		}
		return t
	}
	for len(recovery) > 0 && total() > limit {
		recovery = recovery[:len(recovery)-1]
	}
	if longAt >= 0 && total() > limit && assigned[longAt].DurationS > p.LongMinS {
		x := assigned[longAt]
		assigned[longAt] = g.longRun(x.Slot, max(p.LongMinS, floor60(x.DurationS-(total()-limit))), *s)
	}
	if len(easy) > 0 && total() > limit {
		each = max(p.MinSessionS, floor60(each-(total()-limit)/float64(len(easy))))
	}
	for len(easy) > 0 && total() > limit {
		easy = easy[:len(easy)-1]
	}
	// Key sessions that still do not fit give way: quality sessions (latest
	// first), then the long run, which is at its minimum by now.
	freed := []int{}
	ks := keys()
	for k := len(ks) - 1; k >= 0 && total() > limit; k-- {
		if t := assigned[ks[k]].Type; t == "TEMPO" || t == "INTERVAL" {
			delete(assigned, ks[k])
			freed = append(freed, ks[k])
		}
	}
	if longAt >= 0 && total() > limit {
		delete(assigned, longAt)
		freed = append(freed, longAt)
		longAt = -1
	}
	gaveWay := map[int]bool{}
	if len(easy) == 0 && len(freed) > 0 {
		// Every easy run is gone by now. A day whose key session gave way
		// runs easy instead when one still fits.
		sort.SliceStable(freed, func(a, b int) bool { return prio[freed[a]] < prio[freed[b]] })
		left := rem - float64(len(recovery))*p.RecoverySessionS
		for _, d := range keys() {
			left -= assigned[d].DurationS
		}
		if e := floor60(min(max(p.MinSessionS, min(left, f.easyCap)), limit-total())); e >= p.MinSessionS {
			easy, each = []int{freed[0]}, e
		}
		for _, d := range freed {
			gaveWay[d] = true
		}
	}
	if f.userFixedS > 0 && total() > limit {
		if f.fixedOther {
			g.recs = append(g.recs, "user_session_exceeds_budget")
		} else {
			g.recs = append(g.recs, "user_key_session_exceeds_budget")
		}
	}

	// 6. The days, with what each change replaced and why.
	cause := "daily_schedule_rebalanced"
	switch {
	case (f.userFixed > 0 || f.userClosed > 0) && !f.shortfall && !f.extraDay && !f.drift && f.waivedS == 0 && math.Abs(f.actualClosed-f.plannedClosed) <= p.ExtraVolumeS:
		cause = "user_key_session_budget"
		if f.fixedOther || f.userOther {
			cause = "user_session_budget"
		}
	case f.actualClosed-f.plannedClosed > p.ExtraVolumeS && !f.shortfall && f.waivedS == 0:
		cause = "extra_volume_rebalanced"
	}
	firstEasy := -1
	if len(easy) > 0 && s.Strides && !f.stridesDone {
		firstEasy = easy[0]
	}
	reasons := []string{}
	for d := f.open; d < 7; d++ {
		i := 7*w + d
		old := tmpl[d]
		if f.locked[d] {
			if x, ok := g.prevSessions[i]; ok {
				week[d] = x
			} else {
				week[d] = old
			}
			continue
		}
		if f.fixed[d] {
			code := "user_session_day"
			if f.fixedQ[d] {
				code = "user_key_session_day"
			}
			if old.Type == "REST" && slices.Contains(old.Reasons, code) {
				week[d] = old
			} else {
				week[d] = g.rest(i, code)
			}
			continue
		}
		var x Session
		reason, from := cause, d
		key, isAssigned := assigned[d]
		switch {
		case isAssigned:
			x = key
			if o := origin[d]; o >= 0 && o != d {
				from = o
				switch by := g.displacedBy(7*w + o); {
				case o < f.open && by == "daily_readiness_reschedule":
					// Moved off its day by that day's readiness: still why.
					reason = by
				case o < f.open && by == "session_recovery_reschedule":
					reason = by
				case o < f.open:
					reason = "missed_key_session_moved"
				case o == td && today && (low || rest):
					reason = "daily_readiness_reschedule"
				case recovering && 7*w+o < ri:
					reason = "session_recovery_reschedule"
				default:
					reason = "daily_schedule_rebalanced"
				}
			} else if x.Type != old.Type || x.Focus != old.Focus {
				reason = "daily_schedule_rebalanced"
			}
		case slices.Contains(recovery, d):
			if d == td && low && isKey(old.Type) {
				x, reason = g.easy(i, p.RecoverySessionS, "recovery", "daily_readiness_reschedule"), "daily_readiness_reschedule"
			} else {
				x, reason = g.easy(i, p.RecoverySessionS, "recovery", wr), "daily_schedule_rebalanced"
			}
		case slices.Contains(easy, d):
			x = g.filler(w, d, each, *s, d == firstEasy)
			switch {
			case gaveWay[d]:
				// Its key session gave way to the budget: the week's cause.
			case recovering && 7*w+d < ri && (old.Type == "TEMPO" || old.Type == "INTERVAL"):
				x.Reasons = append(x.Reasons, riReason)
				reason = "session_recovery_reschedule"
			case old.Type != x.Type || x.DurationS > old.DurationS:
				// A run on a rest day, a different kind of run, or a longer
				// one: the remaining week was laid out again.
				reason = "daily_schedule_rebalanced"
			}
		default:
			switch {
			case d == td && rest && isRun(old.Type):
				x, reason = g.rest(i, "readiness_rest"), "daily_readiness_reschedule"
			case isRun(old.Type):
				x = g.rest(i, cause)
			default:
				week[d] = old
				continue
			}
		}
		if from == d && x.Type == old.Type && x.Focus == old.Focus && x.DurationS == old.DurationS {
			week[d] = old
			continue
		}
		// Another quality focus (threshold for VO2max intervals) is another
		// session; an easy run gaining or losing strides is not worth a note.
		if from != d || x.Type != old.Type || (x.Focus != old.Focus && (x.Type == "TEMPO" || x.Type == "INTERVAL")) || math.Abs(x.DurationS-old.DurationS) >= 60 {
			if x.Type != "REST" && reason != "session_recovery_reschedule" && !slices.Contains(x.Reasons, reason) {
				x.Reasons = append(x.Reasons, reason)
			}
			x.ChangedFrom = &ChangedFrom{Date: g.date(7*w + from), Type: old.Type, Focus: old.Focus, DurationS: old.DurationS, Reason: reason}
			switch reason {
			case "session_recovery_reschedule":
				if riReason != "" {
					reasons = append(reasons, riReason)
				} else {
					// Recovered since: the move itself is the reason.
					reasons = append(reasons, reason)
				}
			case "user_session_budget", "user_key_session_budget":
			default:
				reasons = append(reasons, reason)
			}
		}
		week[d] = x
	}
	if dropped {
		reasons = append(reasons, "missed_key_session_dropped")
	}
	if recoveryHit {
		reasons = append(reasons, riReason)
	}
	if todayHit {
		reasons = append(reasons, "daily_readiness_reschedule")
	}
	s.Reasons = dedupe(append(s.Reasons, reasons...))

	// The week's plan: what counts of the closed days and the sessions ahead.
	ahead := 0.0
	for _, x := range g.mergedWeek(w, week) {
		i, _ := g.idx(x.Date)
		if i-7*w >= f.open && x.Status == "scheduled" && isRun(x.Type) && !g.skipped[i] {
			ahead += x.DurationS
		}
	}
	g.weekPlanned = f.credited + ahead
}
