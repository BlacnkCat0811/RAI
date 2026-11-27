package training

import (
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// training_plan/v4: a rolling, adaptive plan.
//
//   - Two modes. With a goal the weeks are phased backwards from the race
//     (pre, base, build, peak, taper, race, post); without one, or once the race
//     and its recovery are over, each week follows the runner's training.
//   - Three layers of adaptation: a week decision from last week's completed
//     volume, load and readiness; in-week rebalancing after missed key sessions
//     or extra volume; and today's readiness and session recovery.
//   - Time is the prescription and every generated run lasts at least
//     MinSessionS; a small budget means fewer sessions, never shorter ones.
//   - The past is frozen: days before AsOf come verbatim from the previous base
//     and a week decision, once taken in its week, is reused. Without a new
//     fact the output is byte-identical.

const layout = "2006-01-02"

type v4Goal struct {
	idx, week                         int
	cat                               string
	catM                              float64
	taper, peak, build, maxPrep, post int
	minPrep                           int
	taperF                            []float64
	longMax                           float64
	racePace                          *float64
	status                            GoalStatus
}

type v4Signals struct {
	readiness          *float64
	estimated          bool
	acute, chronic     *float64
	hrMax, hrRest      *float64
	paces              PaceTargets
	focusPaces         PaceTargets
	predictions        map[string]float64
	readyAfter         *float64
	recoveryWindow     *RecoveryWindow
	readinessAvailable bool
}

type v4 struct {
	in           Context
	p            CoachParameters
	loc          *time.Location
	anchor       time.Time
	today, cur   int
	days         []int
	avail        [7]bool
	longDay      int
	runS         map[int]float64
	runN         map[int]int
	firstWeek    int
	hasRuns      bool
	focus        [3]float64
	focusRuns    int
	sig          v4Signals
	goal         *v4Goal
	prevSessions map[int]Session
	prevWeeks    map[int]WeekSummary
	locked       map[string]bool
	// givenUp: generated sessions (by ID) the user skipped or cancelled.
	// reshaped: generated sessions whose duration or type the user edited.
	// Other edits (notes, targets, effort) lock a slot's content without
	// fixing its place in the week's schedule.
	givenUp  map[string]bool
	reshaped map[string]bool
	// userKey: slot -> duration of the user-added quality sessions
	// (TEMPO/INTERVAL, e.g. a field test) that are still scheduled.
	userKey map[int]float64
	// movedKey: target slot -> duration of generated quality sessions the
	// user moved to another day; pinned: their own slots, which keep the
	// previous content so the move keeps applying to the same session.
	movedKey map[int]float64
	pinned   map[int]Session
	// movedDone: past slot -> duration of generated sessions the user moved
	// there. Past days are frozen, so these only decide the outcome the REST
	// slot hands to the moved session (outcomeKey).
	movedDone map[int]float64
	// userRun and movedRun are userKey and movedKey for the other running
	// sessions (EASY, LONG, RECOVERY): they count against the week's budget
	// and their generated slot rests (user_session_day), without the spacing
	// of quality days.
	userRun  map[int]float64
	movedRun map[int]float64
	// movedRunIn: the part of movedRun that came from another week. The
	// template of the target week does not hold it (its slot lies in the
	// other week), so it counts against that week like a user session.
	movedRunIn map[int]float64
	// movedKeyIn: the quality sessions of movedKey that came from another
	// week; the target week counts them like user-added quality sessions.
	movedKeyIn map[int]float64
	// movedAway: generated sessions (by ID) the user moved off their own day.
	// Their slot carries no outcome: the effective plan shows the session on
	// the day it was moved to, where the REST slot hands it its outcome.
	movedAway map[string]bool
	// pinnedTo: pinned slot -> the day its session was moved to.
	pinnedTo map[int]int
	// skipped: days with a training execution the user marked skipped.
	skipped map[int]bool
	// weekPlanned is the current week's PlannedS when the in-week replanning
	// laid out its remaining days (replanned).
	weekPlanned float64
	replanned   bool
	recs        []string
}

func generateV4(in Context) (Base, error) {
	out := Base{Sessions: []Session{}, Recommendations: []string{}}
	if in.Coach == nil || (*in.Coach != V2Parameters() && *in.Coach != V3Parameters()) || in.Config.Validate(in.Timezone) != nil {
		return out, ErrInvalid
	}
	g, e := newV4(in)
	if e != nil {
		return out, e
	}
	return g.run()
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
func round60(v float64) float64 { return math.Round(v/60) * 60 }
func floor60(v float64) float64 { return math.Floor(v/60) * 60 }

func (g *v4) idx(s string) (int, error) {
	d, e := time.ParseInLocation(layout, s, g.loc)
	if e != nil || d.Format(layout) != s {
		return 0, ErrInvalid
	}
	return int(math.Round(d.Sub(g.anchor).Hours() / 24)), nil
}
func (g *v4) date(i int) string { return g.anchor.AddDate(0, 0, i).Format(layout) }

func newV4(in Context) (*v4, error) {
	g := &v4{in: in, p: *in.Coach, runS: map[int]float64{}, runN: map[int]int{}, prevSessions: map[int]Session{}, prevWeeks: map[int]WeekSummary{}, locked: map[string]bool{}, givenUp: map[string]bool{}, reshaped: map[string]bool{}, userKey: map[int]float64{}, movedKey: map[int]float64{}, pinned: map[int]Session{}, movedDone: map[int]float64{},
		userRun: map[int]float64{}, movedRun: map[int]float64{}, movedRunIn: map[int]float64{}, movedKeyIn: map[int]float64{}, movedAway: map[string]bool{}, pinnedTo: map[int]int{}, skipped: map[int]bool{}}
	g.loc, _ = time.LoadLocation(in.Timezone)
	g.anchor, _ = time.ParseInLocation(layout, in.Config.StartDate, g.loc)
	t, e := g.idx(in.AsOf)
	if e != nil {
		return nil, ErrInvalid
	}
	g.today = max(t, 0)
	g.cur = g.today / 7
	for _, d := range in.Config.AvailableDays {
		g.avail[d-1] = true
	}
	for d := 0; d < 7; d++ {
		if g.avail[d] {
			g.days = append(g.days, d)
		}
	}
	g.longDay = in.Config.LongRunDay - 1
	g.firstWeek = math.MaxInt
	for _, w := range in.Workouts {
		i, e := g.idx(w.Date)
		if e != nil {
			return nil, ErrInvalid
		}
		if i > g.today || i <= g.today-g.p.HistoryDays {
			continue
		}
		if w.DurationS != nil && (!Finite(*w.DurationS) || *w.DurationS < 0) {
			return nil, ErrInvalid
		}
		if w.DurationS != nil {
			g.runS[i] += *w.DurationS
		}
		g.runN[i]++
		g.hasRuns = true
		g.firstWeek = min(g.firstWeek, floorDiv(i, 7))
		if i > g.today-28 && w.FocusLow != nil && w.FocusHigh != nil && w.FocusAnaerobic != nil &&
			Finite(*w.FocusLow) && Finite(*w.FocusHigh) && Finite(*w.FocusAnaerobic) {
			g.focus[0] += max(*w.FocusLow, 0)
			g.focus[1] += max(*w.FocusHigh, 0)
			g.focus[2] += max(*w.FocusAnaerobic, 0)
			g.focusRuns++
		}
	}
	for _, s := range in.PreviousSessions {
		if s.Origin != "generated" || s.Slot < 0 || g.date(s.Slot) != s.Date || ValidateSession(s) != nil {
			continue
		}
		g.prevSessions[s.Slot] = s
	}
	for _, w := range in.PreviousWeeks {
		if w.Detail != "outline" {
			g.prevWeeks[w.Index] = w
		}
	}
	for _, o := range ActiveOverrides(in.Overrides) {
		if o.Status != "active" || o.Operation == "revoke" {
			continue
		}
		g.locked[o.SessionID] = true
		switch {
		case o.Operation == "skip" || o.Operation == "delete":
			g.givenUp[o.SessionID] = true
		case o.Operation == "edit" && (o.Path == "durationS" || o.Path == "type"):
			g.reshaped[o.SessionID] = true
		}
	}
	for _, f := range in.Feedback {
		if f.Status != "skipped" {
			continue
		}
		// A day still ahead is not given up by an execution skipped early;
		// it is planned like any other until it comes.
		if i, e := g.idx(f.Date); e == nil && i <= g.today {
			g.skipped[i] = true
		}
	}
	g.collectUserSessions()
	g.parseSignals()
	if in.Config.HasGoal() {
		if e := g.buildGoal(); e != nil {
			return nil, e
		}
	}
	return g, nil
}

func (g *v4) parseSignals() {
	adapter := ""
	if g.in.ObservedModelBinding != nil {
		adapter = g.in.ObservedModelBinding.Adapter
	}
	v2 := adapter == "schema2-v2" || adapter == "schema3-v1" || adapter == "schema4-v1"
	newAdapter := adapter == "schema3-v1" || adapter == "schema4-v1"
	g.sig.paces = PaceTargets{}
	g.sig.focusPaces = PaceTargets{}
	g.sig.predictions = map[string]float64{}
	pacePolicy := g.in.PaceTargetPolicy
	for _, s := range g.in.Signals {
		if s.Name == "readiness" && (newAdapter && s.Version != "v4" || !newAdapter && s.Version == "v4") {
			continue
		}
		if s.Algorithm == PaceAlgorithm && s.Version == "v1" && adapter == "schema4-v1" {
			if s.Value != nil && Finite(*s.Value) && s.Quality == "complete" {
				if d, ok := strings.CutPrefix(s.Name, "predict_"); ok && *s.Value > 0 {
					g.sig.predictions[d] = *s.Value
				} else if pacePolicy == "" {
					if zone, ok := strings.CutPrefix(s.Name, "pace_"); ok && !strings.HasPrefix(s.Name, "pace_target_") {
						g.sig.paces[zone] = *s.Value
					}
				} else if pacePolicy == PaceTargetPolicyV1 {
					if key, ok := strings.CutPrefix(s.Name, "pace_target_"); ok {
						g.sig.focusPaces[key] = *s.Value
					}
				}
				// Any unknown non-empty pacePolicy deliberately disables automatic focus paces.
			}
			continue
		}
		// The schema4 adapter resolves the v3 HR reference with its own quality;
		// an estimated reference still yields an HR target, never a harder one.
		if s.Algorithm == "hr_reference" && s.Version == "v3" && adapter == "schema4-v1" {
			if s.Value != nil && Finite(*s.Value) && *s.Value > 0 && (s.Quality == "complete" || s.Quality == "estimated") {
				switch s.Name {
				case "hr_max":
					g.sig.hrMax = s.Value
				case "hr_rest":
					g.sig.hrRest = s.Value
				}
			}
			continue
		}
		if s.Name == "ready_after" && s.Algorithm == SessionRecoveryAlgorithm {
			if newAdapter {
				if s.Value != nil && Finite(*s.Value) {
					g.sig.readyAfter = s.Value
				}
				g.sig.recoveryWindow = s.RecoveryWindow
			}
			continue
		}
		if !v2 || s.Value == nil || !Finite(*s.Value) || (s.Version != "v2" && !(s.Name == "readiness" && (s.Version == "v3" || s.Version == "v4"))) {
			continue
		}
		estimated := s.Version == "v4" && s.Name == "readiness" && s.Mode == "estimated" && s.Quality == "estimated"
		if s.Quality != "complete" && !estimated && !(s.Quality == "partial" && s.Algorithm == "rai.load_state.exp_finite") {
			continue
		}
		switch {
		case s.Name == "readiness" && s.Algorithm == "rai.readiness.training":
			g.sig.readiness, g.sig.estimated = s.Value, estimated
		case s.Name == "hr_max" && s.Algorithm == "hr_reference":
			g.sig.hrMax = s.Value
		case s.Name == "hr_rest" && s.Algorithm == "hr_reference":
			g.sig.hrRest = s.Value
		case s.Name == "acute" && s.Algorithm == "rai.load_state.exp_finite":
			g.sig.acute = s.Value
		case s.Name == "chronic" && s.Algorithm == "rai.load_state.exp_finite":
			g.sig.chronic = s.Value
		}
	}
}

func (g *v4) acwr() float64 {
	if g.sig.acute == nil || g.sig.chronic == nil || *g.sig.chronic <= 0 {
		return 0
	}
	return *g.sig.acute / *g.sig.chronic
}

// Goal tables: taper, peak and build weeks, the longest and shortest useful
// preparation, post-race recovery weeks and the taper volume factors (index 0
// is the week right before the race week).
func (g *v4) buildGoal() error {
	c := g.in.Config.Goal
	i, e := g.idx(c.Date)
	if e != nil {
		return ErrInvalid
	}
	x := &v4Goal{idx: i, week: floorDiv(i, 7)}
	x.cat, x.catM = raceCategory(c.DistanceM)
	switch x.cat {
	case "5k":
		x.taper, x.peak, x.build, x.maxPrep, x.minPrep, x.post, x.taperF, x.longMax = 1, 2, 4, 12, 4, 1, []float64{.7}, g.p.LongMax5KS
	case "10k":
		x.taper, x.peak, x.build, x.maxPrep, x.minPrep, x.post, x.taperF, x.longMax = 1, 2, 5, 14, 4, 1, []float64{.7}, g.p.LongMax10KS
	case "half":
		x.taper, x.peak, x.build, x.maxPrep, x.minPrep, x.post, x.taperF, x.longMax = 1, 3, 6, 16, 6, 2, []float64{.7}, g.p.LongMaxHalfS
	default:
		x.taper, x.peak, x.build, x.maxPrep, x.minPrep, x.post, x.taperF, x.longMax = 2, 3, 8, 20, 8, 2, []float64{.6, .75}, g.p.LongMaxFullS
	}
	st := GoalStatus{Date: c.Date, DistanceM: c.DistanceM, Category: x.cat, DaysToRace: i - g.today, PrepStart: g.date(7 * max(0, x.week-x.maxPrep+1)), TargetTimeS: c.TargetTimeS, Reasons: []string{}}
	if x.week+1 < x.minPrep {
		st.Reasons = append(st.Reasons, "goal_short_notice")
	}
	var predicted *float64
	if p, ok := g.sig.predictions[x.cat]; ok {
		// Riegel scaling from the nearest predicted distance.
		predicted = Ptr(math.Round(p * math.Pow(c.DistanceM/x.catM, 1.06)))
		st.PredictedTimeS = predicted
	}
	km := c.DistanceM / 1000
	switch {
	case c.TargetTimeS == nil:
		st.Assessment = "finish"
		if predicted != nil {
			x.racePace = Ptr(*predicted / km)
		} else {
			st.Reasons = append(st.Reasons, "goal_prediction_unavailable")
		}
	case predicted == nil:
		st.Assessment = "unknown"
		st.Reasons = append(st.Reasons, "goal_prediction_unavailable")
	default:
		gap := (*predicted - *c.TargetTimeS) / *predicted
		st.GapRatio = Ptr(math.Round(gap*1000) / 1000)
		switch {
		case gap <= g.p.GoalOnTrack:
			st.Assessment = "on_track"
		case gap <= g.p.GoalAmbitious:
			st.Assessment = "ambitious"
		default:
			st.Assessment = "out_of_reach"
		}
		if gap <= g.p.GoalAmbitious {
			x.racePace = Ptr(*c.TargetTimeS / km)
		} else {
			x.racePace = Ptr(*predicted / km)
			st.Reasons = append(st.Reasons, "goal_pace_capped_to_ability")
		}
	}
	if x.racePace != nil {
		st.RacePaceSPerKM = Ptr(math.Round(*x.racePace))
	}
	x.status = st
	g.goal = x
	return nil
}

// phase of week w. "fitness" without a goal or after the race's recovery.
func (g *v4) phase(w int) string {
	x := g.goal
	if x == nil {
		return "fitness"
	}
	before := x.week - w
	switch {
	case before < 0:
		if -before <= x.post {
			return "post"
		}
		return "fitness"
	case before == 0:
		return "race"
	case before <= x.taper:
		return "taper"
	case before <= x.taper+x.peak:
		return "peak"
	case before <= x.taper+x.peak+x.build:
		return "build"
	case before < x.maxPrep:
		return "base"
	}
	return "pre"
}

func (g *v4) weekActual(w int) float64 {
	sum := 0.0
	for d := 0; d < 7; d++ {
		sum += g.runS[7*w+d]
	}
	return sum
}

// baseline is the median running time of the active weeks (weeks with at
// least one run) among the BaselineWeeks weeks ending with week end. Weeks
// without runs are left out: intermittent runners train in blocks separated
// by breaks, and averaging the empty weeks in would put the level far below
// what a training week actually holds. Breaks are handled by the return
// state, not by diluting the volume. Weeks that start in the future or are
// not wholly inside the history window are not counted either.
func (g *v4) baseline(end int) (float64, bool) {
	// Replay the original v2 policy, including zero weeks after the first
	// recorded run. The revision is part of the immutable generation context.
	if g.p.Version == ParameterVersionV2 {
		sum, n := 0.0, 0
		for k := end - 3; k <= end; k++ {
			if !g.hasRuns || k < g.firstWeek || 7*k > g.today {
				continue
			}
			sum += g.weekActual(k)
			n++
		}
		if n == 0 {
			return 0, false
		}
		return sum / float64(n), true
	}
	var xs []float64
	for k := end - g.p.BaselineWeeks + 1; k <= end; k++ {
		if 7*k > g.today || 7*k <= g.today-g.p.HistoryDays {
			continue
		}
		if a := g.weekActual(k); a > 0 {
			xs = append(xs, a)
		}
	}
	if len(xs) == 0 {
		return 0, false
	}
	slices.Sort(xs)
	n := len(xs)
	if n%2 == 1 {
		return xs[n/2], true
	}
	return (xs[n/2-1] + xs[n/2]) / 2, true
}

func (g *v4) lastRun(at int) (int, bool) {
	for i := at; i > at-g.p.HistoryDays; i-- {
		if g.runN[i] > 0 {
			return i, true
		}
	}
	return 0, false
}

func (g *v4) loadFocus() string {
	total := g.focus[0] + g.focus[1] + g.focus[2]
	if g.focusRuns < g.p.FocusMinRuns || total <= 0 {
		return "load_focus_unavailable"
	}
	short := []float64{g.p.FocusLowMin - g.focus[0]/total, g.p.FocusHighMin - g.focus[1]/total, g.p.FocusAnaerobicMin - g.focus[2]/total}
	best, code := 0.0, "load_focus_balanced"
	for i, name := range []string{"load_focus_low_aerobic_shortage", "load_focus_high_aerobic_shortage", "load_focus_anaerobic_shortage"} {
		if short[i] > best {
			best, code = short[i], name
		}
	}
	return code
}

func (g *v4) sessionCount(s WeekSummary) int {
	if s.SingleSession {
		return 1
	}
	n := min(len(g.days), int(s.BudgetS/g.p.MinSessionS))
	if n < 2 {
		n = min(2, len(g.days))
	}
	return n
}

// decide takes the week decision for week w at day at. preview decisions
// (next week) assume the current week is completed as planned and ignore
// today's readiness and load ratio, which belong to the current week.
func (g *v4) decide(w int, prev *WeekSummary, at int, preview bool) WeekSummary {
	p := g.p
	s := WeekSummary{Index: w, Start: g.date(7 * w), Phase: g.phase(w), DecidedOn: g.date(at), ConfigRevision: g.in.ConfigRevision, Reasons: []string{}}
	avg, hist := g.baseline(w - 1)
	level := 0.0
	if prev != nil {
		level = prev.LevelS
	}
	baseline := 0.0
	if g.in.Config.BaselineWeeklyS != nil {
		baseline = *g.in.Config.BaselineWeeklyS
	}
	last, ran := g.lastRun(at)
	gap := p.HistoryDays
	if ran {
		gap = at - last
	}
	// Return after a break: a share of the active-week baseline before it, by
	// the length of the break; six weeks or more start over from the
	// cold-start week.
	returning := func() {
		s.State = "return"
		ref := 0.0
		if ran {
			ref, _ = g.baseline(floorDiv(last, 7))
		}
		f := 0.0
		switch {
		case gap < 21:
			f = .7
		case gap < 42:
			f = .5
		}
		level = max(ref*f, p.ColdStartWeekS)
	}
	streak := 0
	switch {
	case prev == nil || prev.State == "untracked":
		switch {
		case g.hasRuns && gap >= p.ReturnGapDays:
			returning()
		case hist && avg > 0:
			s.State, level = "start", avg
		case baseline > 0:
			s.State, level = "start", baseline
			s.Reasons = append(s.Reasons, "cold_start_user_baseline")
		default:
			s.State, level = "start", p.ColdStartWeekS
			s.Reasons = append(s.Reasons, "cold_start_conservative")
		}
		// A plan created inside the taper, race or post-race weeks starts
		// from the same level but follows the phase's budget at once, as the
		// later weeks do (a break only overrides the taper).
		if s.Phase == "race" || s.Phase == "post" || (s.Phase == "taper" && s.State != "return") {
			s.State = s.Phase
		}
	case g.hasRuns && !preview && gap >= p.ReturnGapDays && s.Phase != "race" && s.Phase != "post":
		// Only a break in recorded running is a break: with no runs in the
		// history window at all (nothing synced yet) the plan keeps its level.
		returning()
	case s.Phase == "taper" || s.Phase == "race" || s.Phase == "post":
		s.State = s.Phase
	default:
		// Sessions given up or not made up leave TargetS above PlannedS:
		// completion is measured against the most the week planned.
		planned := max(prev.PlannedS, prev.TargetS)
		if planned <= 0 {
			planned = prev.BudgetS
		}
		actual := g.weekActual(w - 1)
		if preview {
			actual = max(actual, planned)
		}
		completion := 1.0
		if planned > 0 {
			completion = actual / planned
		}
		ratio := 0.0
		lowReady := false
		if !preview {
			ratio = g.acwr()
			lowReady = g.sig.readiness != nil && *g.sig.readiness < p.ReadinessWeekLow
		}
		switch {
		case prev.ProgressStreak >= p.ProgressStreak || ratio > p.ACWRRecover || lowReady:
			s.State = "recover"
			switch {
			case ratio > p.ACWRRecover:
				s.Reasons = append(s.Reasons, "load_ramp_guard")
			case lowReady:
				s.Reasons = append(s.Reasons, "readiness_week_low")
			default:
				s.Reasons = append(s.Reasons, "planned_recovery_week")
			}
		case completion < p.CompleteHold:
			s.State = "regress"
			if hist && avg > 0 {
				level = min(level, avg)
			}
		case completion < p.CompleteProgress || ratio > p.ACWRHold || prev.State == "recover":
			s.State = "hold"
			if ratio > p.ACWRHold {
				s.Reasons = append(s.Reasons, "load_ramp_guard")
			}
		case s.Phase == "peak":
			// The peak holds the volume reached; it does not build further.
			s.State = "hold"
			s.Reasons = append(s.Reasons, "phase_peak_hold")
		default:
			s.State = "progress"
			level = min(max(level, actual)*(1+p.Progression), level*(1+p.ProgressionCap))
			streak = prev.ProgressStreak + 1
		}
		if preview {
			s.Reasons = append(s.Reasons, "week_preview")
		}
	}
	s.ProgressStreak = streak
	if level <= 0 {
		level = p.ColdStartWeekS
	}
	level = min(level, p.MaxWeekS)
	s.LevelS = round60(level)
	peakRef := 0.0
	if prev != nil {
		peakRef = prev.PeakS
	}
	budget := s.LevelS
	switch s.State {
	case "recover":
		budget = s.LevelS * p.RecoveryFactor
	case "taper":
		ref := peakRef
		if ref == 0 {
			ref = s.LevelS
		}
		budget = ref * g.goal.taperF[g.goal.week-w-1]
	case "race":
		ref := peakRef
		if ref == 0 {
			ref = s.LevelS
		}
		budget = ref * .4
	case "post":
		budget = s.LevelS * .5
	}
	s.PeakS = peakRef
	if s.Phase == "base" || s.Phase == "build" || s.Phase == "peak" {
		s.PeakS = max(peakRef, budget)
	}
	// Floors: a very small history gets one 30-minute run a week until it
	// has been completed for FloorWeeksExit weeks in a row.
	s.LowBase = (hist && avg < p.LowBaseWeekS) || (!hist && baseline < p.LowBaseWeekS)
	if hist && avg > 0 && 2*p.MinSessionS > p.LowFloorFactor*avg && s.State != "return" {
		floorDone := 0
		switch {
		case prev != nil && prev.SingleSession && g.weekActual(w-1) >= prev.PlannedS && prev.PlannedS > 0:
			floorDone = prev.FloorWeeks + 1
		case prev != nil && !prev.SingleSession && prev.FloorWeeks >= p.FloorWeeksExit:
			// Once exited the floor stays exited; a week that falls short is
			// handled by the regular hold and regress states.
			floorDone = prev.FloorWeeks
		}
		s.FloorWeeks = floorDone
		if floorDone < p.FloorWeeksExit {
			s.SingleSession = true
		}
	}
	if s.SingleSession {
		budget = p.MinSessionS
		s.Reasons = append(s.Reasons, "low_base_floor")
	} else if budget < 2*p.MinSessionS {
		budget = 2 * p.MinSessionS
		s.Reasons = append(s.Reasons, "minimum_session_floor")
	}
	s.BudgetS = round60(min(budget, p.MaxWeekS))
	g.focusFor(w, &s)
	s.Reasons = append([]string{"week_state_" + s.State, "phase_" + s.Phase}, s.Reasons...)
	return s
}

func (g *v4) cat() string {
	if g.goal == nil {
		return ""
	}
	return g.goal.cat
}

// focusFor chooses the week's quality sessions and whether an easy run gets
// strides. Race phases follow the goal; fitness weeks fill the largest gap of
// the 28-day load focus.
func (g *v4) focusFor(w int, s *WeekSummary) {
	cat := g.cat()
	short := cat == "5k" || cat == "10k"
	var list []string
	switch s.Phase {
	case "race", "post":
	case "taper":
		list = []string{"race_pace"}
	case "base":
		list, s.Strides = []string{"tempo"}, true
	case "build":
		if short {
			list, s.Strides = []string{"vo2max", "threshold"}, true
		} else {
			list = []string{"threshold", "tempo"}
		}
	case "peak":
		if short {
			list = []string{"race_pace", "vo2max"}
		} else {
			list = []string{"race_pace", "threshold"}
		}
	default:
		s.Focus = g.loadFocus()
		switch s.Focus {
		case "load_focus_low_aerobic_shortage":
		case "load_focus_unavailable":
			rot := []string{"tempo", "threshold", "vo2max"}
			list = []string{rot[w%3], rot[(w+1)%3]}
		default:
			list = []string{"threshold", "vo2max"}
			if w%2 == 1 {
				list = []string{"vo2max", "threshold"}
			}
			s.Strides = s.Focus == "load_focus_anaerobic_shortage"
		}
	}
	n := g.sessionCount(*s)
	h := 0
	switch {
	case s.LowBase || s.State == "recover" || s.State == "return" || s.SingleSession || n < 2 || len(list) == 0:
	case s.Phase == "taper" || s.Phase == "base":
		h = 1
	case s.BudgetS >= g.p.TwoHardWeekS && len(g.days) >= g.p.TwoHardDays && n >= 4:
		h = 2
	default:
		h = 1
	}
	if h == 1 && len(list) == 2 && s.Phase == "build" && w%2 == 1 {
		list = []string{list[1], list[0]}
	}
	s.HardFocus = append([]string(nil), list[:min(h, len(list))]...)
	if s.LowBase || s.State == "recover" || s.State == "return" || s.SingleSession {
		s.Strides = false
	}
}

func (g *v4) longMax() float64 {
	if g.goal != nil && g.phase(g.cur) != "fitness" && g.phase(g.cur) != "pre" {
		return g.goal.longMax
	}
	return g.p.LongMaxS
}

func circular(a, b int) int {
	d := a - b
	if d < 0 {
		d = -d
	}
	return min(d, 7-d)
}

// chooseDays returns n available days in priority order: the long-run day
// first, then the day farthest from those already chosen (earliest on ties).
func (g *v4) chooseDays(n int) []int {
	out := []int{}
	if n <= 0 {
		return out
	}
	if g.avail[g.longDay] {
		out = append(out, g.longDay)
	}
	for len(out) < n {
		best, bestD := -1, -1
		for _, d := range g.days {
			if slices.Contains(out, d) {
				continue
			}
			dist := 7
			for _, c := range out {
				dist = min(dist, circular(c, d))
			}
			if dist > bestD {
				best, bestD = d, dist
			}
		}
		if best < 0 {
			break
		}
		out = append(out, best)
	}
	return out
}

func (g *v4) newSession(i int, typ, focus string, dur float64, effort int, steps []Step, reasons ...string) Session {
	s := Session{ID: StableID(g.in.PlanID, i), Slot: i, Date: g.date(i), Type: typ, Origin: "generated", Status: "scheduled", DurationS: dur, Effort: effort, Steps: steps, Focus: focus, Purpose: focusPurpose[focus], Reasons: append([]string{}, reasons...)}
	if typ == "REST" {
		s.DurationS, s.Effort, s.Focus, s.Purpose = 0, 0, "", ""
	}
	return s
}

func (g *v4) rest(i int, reasons ...string) Session {
	if len(reasons) == 0 {
		reasons = []string{"minimum_recovery"}
	}
	return g.newSession(i, "REST", "", 0, 0, nil, reasons...)
}

func (g *v4) easy(i int, dur float64, focus string, reasons ...string) Session {
	switch focus {
	case "recovery":
		return g.newSession(i, "RECOVERY", focus, dur, 2, nil, append([]string{"recovery_after_hard_session"}, reasons...)...)
	case "strides":
		return g.newSession(i, "EASY", focus, dur, 4, stridesSteps(dur), append([]string{"aerobic_base", "strides_neuromuscular"}, reasons...)...)
	}
	return g.newSession(i, "EASY", "aerobic_base", dur, 3, nil, append([]string{"aerobic_base"}, reasons...)...)
}

func (g *v4) level(s WeekSummary) int {
	l := int(s.BudgetS/3600) - 2
	switch s.Phase {
	case "peak":
		l++
	case "taper":
		l -= 2
	}
	return clampLevel(l)
}

func (g *v4) hard(i int, focus string, lvl int, reasons ...string) Session {
	spec := hardSpec(focus, g.cat(), lvl)
	code := "quality_" + focus
	return g.newSession(i, spec.Type, focus, spec.DurationS, spec.Effort, spec.Steps, append([]string{code}, reasons...)...)
}

// template lays out a decided week before any in-week adaptation.
func (g *v4) template(w int, s WeekSummary) []Session {
	out := make([]Session, 7)
	for d := range 7 {
		reason := "minimum_recovery"
		if g.avail[d] {
			reason = "session_count_by_budget"
		}
		out[d] = g.rest(7*w+d, reason)
	}
	wr := "week_state_" + s.State
	switch {
	case s.Phase == "race" && g.goal != nil && g.goal.week == w:
		g.raceWeek(w, s, out)
		return out
	case s.Phase == "post" || s.State == "return":
		n := g.sessionCount(s)
		each := floor60(max(g.p.MinSessionS, min(s.BudgetS/float64(n), g.p.MaxEasyS)))
		focus := "aerobic_base"
		if s.Phase == "post" && g.goal != nil && w == g.goal.week+1 {
			focus = "recovery"
		}
		for _, d := range g.chooseDays(n) {
			x := g.easy(7*w+d, each, focus, wr)
			if s.Phase == "post" {
				x.Reasons = append(x.Reasons, "post_event_recovery")
			}
			out[d] = x
		}
		return out
	}
	p := g.p
	B := s.BudgetS
	n := g.sessionCount(s)
	order := g.chooseDays(n)
	// User-added quality sessions from today on (a field test) are fixed key
	// days: the generated slot that day rests, no generated quality session
	// sits within the hard spacing, their time counts against the budget and
	// the next day recovers.
	userDays, userUsed := []int{}, 0.0
	for d := 0; d < 7; d++ {
		if dur, ok := g.fixedKey(7*w + d); ok && 7*w+d >= g.today {
			userDays = append(userDays, d)
			userUsed += dur
		}
	}
	order = slices.DeleteFunc(order, func(d int) bool {
		_, moved := g.pinned[7*w+d]
		return moved || slices.Contains(userDays, d)
	})
	hasLong := n >= 2 && B*p.LongShare >= p.LongMinS
	longDay := -1
	if hasLong && slices.Contains(order, g.longDay) {
		longDay = g.longDay
	} else {
		hasLong = false
	}
	if hasLong && g.nearUserKey(7*w+longDay) {
		hasLong, longDay = false, -1
	}
	// Quality days: away from the long run and from each other.
	cands := []int{}
	for _, d := range order {
		if d != longDay && !g.nearUserKey(7*w+d) {
			cands = append(cands, d)
		}
	}
	sort.SliceStable(cands, func(a, b int) bool {
		if longDay < 0 {
			return cands[a] < cands[b]
		}
		da, db := circular(cands[a], longDay), circular(cands[b], longDay)
		if da != db {
			return da > db
		}
		return cands[a] < cands[b]
	})
	need := max(0, len(s.HardFocus)-len(userDays))
	hardDays := []int{}
	for _, d := range cands {
		if len(hardDays) == need {
			break
		}
		ok := longDay < 0 || circular(d, longDay) >= p.HardSpacingDays
		for _, h := range append(append([]int{}, hardDays...), userDays...) {
			ok = ok && circular(d, h) >= p.HardSpacingDays
		}
		if ok {
			hardDays = append(hardDays, d)
		}
	}
	sort.Ints(hardDays)
	lvl := g.level(s)
	used := 0.0
	key := map[int]bool{}
	for i, d := range hardDays {
		x := g.hard(7*w+d, s.HardFocus[i], lvl, wr)
		out[d] = x
		used += x.DurationS
		key[d] = true
	}
	if hasLong {
		key[longDay] = true
	}
	for _, d := range userDays {
		out[d] = g.rest(7*w+d, "user_key_session_day")
		key[d] = true
	}
	used += userUsed
	recovery := []int{}
	for _, d := range order {
		if key[d] {
			continue
		}
		if _, ok := g.fixedKey(7*w + d - 1); ok {
			recovery = append(recovery, d)
			continue
		}
		for k := range key {
			if (k+1)%7 == d {
				recovery = append(recovery, d)
				break
			}
		}
	}
	easyDays := []int{}
	for _, d := range order {
		if !key[d] && !slices.Contains(recovery, d) {
			easyDays = append(easyDays, d)
		}
	}
	long := 0.0
	if hasLong {
		long = floor60(min(max(B*p.LongShare, p.LongMinS), g.longMax()))
	}
	rem := B - used - long - float64(len(recovery))*p.RecoverySessionS
	for len(easyDays) > 0 && rem/float64(len(easyDays)) < p.MinSessionS {
		easyDays = easyDays[:len(easyDays)-1]
	}
	if len(easyDays) == 0 && hasLong && rem > 0 {
		long = floor60(min(long+rem, g.longMax()))
	}
	if len(hardDays) < need {
		g.recs = append(g.recs, "quality_session_not_placed")
	}
	// With no easy run left the fixed parts (quality, long run, recovery runs)
	// can still exceed the budget. Keep the week within the in-week tolerance:
	// recovery runs rest first (latest first), then the long run shortens to
	// its minimum, then quality sessions rest (latest first).
	if len(easyDays) == 0 {
		limit := B * p.OverBudget
		total := func() float64 { return used + long + float64(len(recovery))*p.RecoverySessionS }
		capped := false
		for len(recovery) > 0 && total() > limit {
			d := recovery[len(recovery)-1]
			recovery = recovery[:len(recovery)-1]
			out[d] = g.rest(7*w+d, "weekly_budget_cap")
			capped = true
		}
		if hasLong && total() > limit && long > p.LongMinS {
			long = max(p.LongMinS, floor60(long-(total()-limit)))
			capped = true
		}
		for i := len(hardDays) - 1; i >= 0 && total() > limit; i-- {
			d := hardDays[i]
			used -= out[d].DurationS
			out[d] = g.rest(7*w+d, "weekly_budget_cap")
			hardDays = slices.Delete(hardDays, i, i+1)
			capped = true
		}
		if capped {
			g.recs = append(g.recs, "weekly_budget_cap")
		}
	}
	if hasLong {
		out[longDay] = g.longRun(7*w+longDay, long, s)
	}
	for _, d := range recovery {
		out[d] = g.easy(7*w+d, p.RecoverySessionS, "recovery", wr)
	}
	if len(easyDays) > 0 {
		each := floor60(min(rem/float64(len(easyDays)), p.MaxEasyS))
		sort.Ints(easyDays)
		for i, d := range easyDays {
			focus := "aerobic_base"
			if s.Strides && i == 0 {
				focus = "strides"
			}
			out[d] = g.easy(7*w+d, each, focus, wr)
		}
	}
	return out
}

// longRun is the week's long run of the given duration on slot i: aerobic, or
// with race-pace segments in the peak of a half or full marathon plan.
func (g *v4) longRun(i int, long float64, s WeekSummary) Session {
	focus := "long_aerobic"
	var steps []Step
	if s.Phase == "peak" && (g.cat() == "half" || g.cat() == "marathon") {
		if st := longRacePaceSteps(long, g.cat(), g.level(s)); st != nil {
			focus, steps = "long_race_pace", st
		}
	}
	effort := 4
	if focus == "long_race_pace" {
		effort = 5
	}
	return g.newSession(i, "LONG", focus, long, effort, steps, "aerobic_base", "long_run_progression", "week_state_"+s.State)
}

// raceWeek: the race on its date, a short sharpening session three to four
// days before, easy 30-minute runs on other days before the eve, and rest or
// short recovery runs after.
func (g *v4) raceWeek(w int, s WeekSummary, out []Session) {
	x := g.goal
	rd := x.idx - 7*w
	if rd < 0 || rd >= len(out) {
		// Not this goal's race week; template only calls this for it.
		return
	}
	c := g.in.Config.Goal
	race := g.newSession(x.idx, "RACE", "goal_event", 0, 9, nil, "goal_event")
	race.DistanceM = c.DistanceM
	if c.TargetTimeS != nil {
		race.DurationS = math.Round(*c.TargetTimeS)
		if pace := math.Round(*c.TargetTimeS / (c.DistanceM / 1000)); pace >= 120 && pace <= 1800 {
			race.PaceSPerKM = Ptr(pace)
		}
	} else if x.status.PredictedTimeS != nil && *x.status.PredictedTimeS <= 86400 {
		race.DurationS = *x.status.PredictedTimeS
	}
	out[rd] = race
	budget := int(s.BudgetS / g.p.MinSessionS)
	used := 0
	wake := -1
	for _, d := range []int{rd - 3, rd - 4, rd - 2, rd - 5} {
		if d >= 0 && g.avail[d] {
			wake = d
			break
		}
	}
	if wake >= 0 && budget > 0 {
		out[wake] = g.hard(7*w+wake, "race_wakeup", 0, "taper")
		used++
	}
	for d := 0; d < rd-1 && used < budget; d++ {
		if g.avail[d] && d != wake {
			out[d] = g.easy(7*w+d, g.p.MinSessionS, "aerobic_base", "taper")
			used++
		}
	}
	if rd-1 >= 0 {
		out[rd-1] = g.rest(7*w+rd-1, "pre_race_rest")
	}
	for d := rd + 1; d < 7; d++ {
		if d >= rd+2 && g.avail[d] && (x.cat == "5k" || x.cat == "10k") {
			out[d] = g.easy(7*w+d, g.p.MinSessionS, "recovery", "post_event_recovery")
		} else {
			out[d] = g.rest(7*w+d, "post_event_recovery")
		}
	}
}

// collectUserSessions finds the user-added sessions as the overrides leave
// them (moved, skipped or cancelled ones included). Quality sessions are fixed
// quality days of the week layout; the other running sessions are fixed days
// that count against the week's budget.
func (g *v4) collectUserSessions() {
	merged, e := ResolveEffectiveVersion(Base{Sessions: []Session{}, Recommendations: []string{}}, g.in.Overrides, MergeVersion)
	if e != nil {
		return
	}
	for _, s := range merged.Sessions {
		i, e := g.idx(s.Date)
		switch {
		case e != nil:
		case s.IsScheduledUserQuality():
			g.userKey[i] += s.DurationS
		case s.Origin == "user_added" && s.Status == "scheduled" && isRun(s.Type):
			g.userRun[i] += s.DurationS
		}
	}
	// Generated sessions the user moved to another day from today on are
	// fixed there in the same way (quality sessions as quality days). Ones
	// moved to a past day only keep that day's outcome on the moved session.
	prev := make([]Session, 0, len(g.prevSessions))
	for _, s := range g.prevSessions {
		prev = append(prev, s)
	}
	SortSessions(prev)
	moved, e := ResolveEffectiveVersion(Base{Sessions: prev, Recommendations: []string{}}, g.in.Overrides, MergeVersion)
	if e != nil {
		return
	}
	for _, s := range moved.Sessions {
		if s.Origin == "generated" && s.Slot >= 0 && s.Date != g.date(s.Slot) {
			g.movedAway[s.ID] = true
		}
		if s.Origin != "generated" || s.Status != "scheduled" || !isRun(s.Type) || s.Date == g.date(s.Slot) {
			continue
		}
		orig, ok := g.prevSessions[s.Slot]
		i, e := g.idx(s.Date)
		switch {
		case e != nil || !ok || orig.ID != s.ID:
		case i >= g.today && (s.Type == "TEMPO" || s.Type == "INTERVAL"):
			g.movedKey[i] += s.DurationS
			g.pinned[s.Slot], g.pinnedTo[s.Slot] = orig, i
			if floorDiv(s.Slot, 7) != floorDiv(i, 7) {
				g.movedKeyIn[i] += s.DurationS
			}
		case i >= g.today:
			g.movedRun[i] += s.DurationS
			g.pinned[s.Slot], g.pinnedTo[s.Slot] = orig, i
			if floorDiv(s.Slot, 7) != floorDiv(i, 7) {
				g.movedRunIn[i] += s.DurationS
			}
		default:
			g.movedDone[i] += s.DurationS
		}
	}
}

func isRun(t string) bool { return t != "REST" && t != "RACE" && t != "" }

// fixedKey reports a user-fixed quality day: a user-added session or a
// generated one the user moved there.
func (g *v4) fixedKey(i int) (float64, bool) {
	if d, ok := g.userKey[i]; ok {
		return d, true
	}
	d, ok := g.movedKey[i]
	return d, ok
}

// fixedRun reports a user-fixed day of another running session.
func (g *v4) fixedRun(i int) (float64, bool) {
	u, a := g.userRun[i]
	m, b := g.movedRun[i]
	return u + m, a || b
}

// outcomeKey is the user-fixed duration of a day for scoring it: quality and
// other user sessions, and the past days a generated session was moved to.
// Without these, the day after such a run scored its frozen REST slot as an
// unplanned run, and that "extra" replaced the user session's done or partial.
func (g *v4) outcomeKey(i int) (float64, bool) {
	sum, any := 0.0, false
	for _, m := range []map[int]float64{g.userKey, g.movedKey, g.userRun, g.movedRun, g.movedDone} {
		if d, ok := m[i]; ok {
			sum, any = sum+d, true
		}
	}
	return sum, any
}

func (g *v4) nearUserKey(i int) bool {
	for k := range g.movedKey {
		if int(math.Abs(float64(i-k))) < g.p.HardSpacingDays {
			return true
		}
	}
	for k := range g.userKey {
		if int(math.Abs(float64(i-k))) < g.p.HardSpacingDays {
			return true
		}
	}
	return false
}

// Reserve user days after adaptation too: missed sessions and daily
// rescheduling must keep the spacing of quality days, including across
// calendar weeks. Every user session counts against the week's budget and keeps
// its prescription; only future generated work is cut to fit, respecting the
// minimum duration of a generated run.
func (g *v4) reserveUserKeySessions(w int, week []Session, s *WeekSummary) {
	manualKey, manualRun := 0.0, 0.0
	// movedRuns: a generated run moved to another day of this week. The
	// template spread the whole budget over the other days while the moved
	// session keeps its own time, so the week needs room for it too.
	movedRuns := false
	for i := 7 * w; i < 7*w+7; i++ {
		manualKey += g.userKey[i] + g.movedKeyIn[i]
		manualRun += g.userRun[i] + g.movedRunIn[i]
		if to, ok := g.pinnedTo[i]; ok && i >= g.today && floorDiv(to, 7) == w && g.pinned[i].Type != "TEMPO" && g.pinned[i].Type != "INTERVAL" {
			movedRuns = true
		}
	}
	for d, x := range week {
		i := 7*w + d
		if g.frozen(i) {
			continue
		}
		// A slot the user changed keeps that change on the same session.
		if _, ok := g.pinned[i]; ok || x.Type == "RACE" || g.locked[x.ID] {
			continue
		}
		if _, ok := g.fixedKey(i); ok {
			week[d] = g.rest(i, "user_key_session_day")
		} else if _, ok := g.fixedRun(i); ok {
			week[d] = g.rest(i, "user_session_day")
		} else if g.nearUserKey(i) && isKey(x.Type) {
			week[d] = g.easy(i, max(g.p.MinSessionS, min(x.DurationS, g.p.RecoverySessionS)), "recovery", "user_key_session_spacing")
		}
	}
	if manualKey+manualRun == 0 && !movedRuns {
		return
	}
	budget, exceeds := "user_key_session_budget", "user_key_session_exceeds_budget"
	if manualRun > 0 || movedRuns {
		budget, exceeds = "user_session_budget", "user_session_exceeds_budget"
	}
	// The week as the user sees it: generated work, user sessions and moved
	// sessions where they now lie.
	excess := g.mergedPlannedS(w, week) - s.BudgetS
	for _, quality := range []bool{false, true} {
		for d := len(week) - 1; d >= 0 && excess > 0; d-- {
			x := week[d]
			if g.frozen(7*w+d) || x.Type == "REST" || x.Type == "RACE" || isKey(x.Type) != quality || g.locked[x.ID] {
				continue
			}
			cut := min(x.DurationS, math.Ceil(excess/60)*60)
			remaining := x.DurationS - cut
			if remaining < g.p.MinSessionS || quality {
				week[d] = g.rest(7*w+d, budget)
				excess -= x.DurationS
			} else {
				week[d] = g.easy(7*w+d, remaining, "aerobic_base", budget)
				excess -= cut
			}
		}
	}
	if excess > 0 {
		g.recs = append(g.recs, exceeds)
	}
}

// keepTouched keeps a generated session the user changed (skipped, cancelled
// or edited) on its own day when a user session took that day: resting the
// slot would turn the change into a removed-base conflict, and a session
// given up plans nothing anyway. Past days already show what was published.
func (g *v4) keepTouched(w int, week []Session) {
	for d, x := range week {
		i := 7*w + d
		prev, ok := g.prevSessions[i]
		if _, pinned := g.pinned[i]; pinned || !ok || g.frozen(i) || !g.locked[prev.ID] || !isRun(prev.Type) || x.Type != "REST" || !userDay(x) {
			continue
		}
		week[d] = prev
	}
}

func isKey(t string) bool { return t == "LONG" || t == "TEMPO" || t == "INTERVAL" || t == "RACE" }

func (g *v4) done(i int, s Session) bool {
	if g.runN[i] == 0 {
		return false
	}
	return s.DurationS <= 0 || g.runS[i] >= g.p.DoneRatio*s.DurationS
}

// keyDays lists the days of week w (as day offsets, previous-week days
// negative) that carry a key session in the merged plan: a done key session in
// the past, any key session still ahead, user-added or user-moved key work.
func (g *v4) keyDays(w int, week []Session, skip int) []int {
	all := append([]Session(nil), week...)
	for _, d := range []int{-2, -1} {
		if s, ok := g.prevSessions[7*w+d]; ok {
			all = append(all, s)
		}
	}
	merged, e := ResolveEffectiveVersion(Base{Sessions: all, Recommendations: []string{}}, g.in.Overrides, MergeVersion)
	if e != nil {
		merged = Base{Sessions: all}
	}
	out := []int{}
	for _, s := range merged.Sessions {
		i, e := g.idx(s.Date)
		if e != nil || floorDiv(i, 7) < w-1 || floorDiv(i, 7) > w || i-7*w == skip || !isKey(s.Type) || s.Status != "scheduled" {
			continue
		}
		if i < g.today && !g.done(i, s) {
			continue
		}
		out = append(out, i-7*w)
	}
	return out
}

func (g *v4) open(i int) bool { return i > g.today || (i == g.today && g.runN[i] == 0) }

// closedToday: today has a run or an execution the user marked skipped, so the
// remaining week starts tomorrow.
func (g *v4) closedToday() bool { return !g.open(g.today) || g.skipped[g.today] }

// frozen: a day whose prescription no longer changes (past, or today once
// closed).
func (g *v4) frozen(i int) bool { return i < g.today || (i == g.today && g.closedToday()) }

// templateS is what week w's decision planned: its template without user
// sessions (from the plan's start on), or the user-added sessions still
// scheduled when they plan more (generated work gives way to them).
func (g *v4) templateS(w int, s WeekSummary, week []Session) float64 {
	sum, user := 0.0, 0.0
	for d, x := range g.pureTemplate(w, s) {
		if isRun(x.Type) && !slices.Contains(week[d].Reasons, "plan_not_started") {
			sum += x.DurationS
		}
	}
	for _, x := range g.mergedWeek(w, week) {
		if x.Origin == "user_added" && x.Status == "scheduled" && isRun(x.Type) {
			user += x.DurationS
		}
	}
	return max(sum, user)
}

// place finds the earliest open EASY day of week w at or after from that keeps
// the spacing to every other key day. -1 when there is none.
func (g *v4) place(w int, week []Session, from int, skip int) int {
	keys := g.keyDays(w, week, skip)
	for d := max(from, 0); d < 7; d++ {
		i := 7*w + d
		s := week[d]
		if g.frozen(i) || s.Type != "EASY" || g.locked[s.ID] || s.ChangedFrom != nil {
			continue
		}
		ok := true
		for _, k := range keys {
			if k != d && int(math.Abs(float64(k-d))) < g.p.HardSpacingDays {
				ok = false
			}
		}
		if ok {
			return d
		}
	}
	return -1
}

func (g *v4) moveInto(week []Session, d int, content Session, origin, reason string) {
	old := week[d]
	moved := content
	moved.ID, moved.Slot, moved.Date = old.ID, old.Slot, old.Date
	moved.Steps = append([]Step(nil), content.Steps...)
	moved.Reasons = append(append([]string(nil), content.Reasons...), reason)
	moved.ChangedFrom = &ChangedFrom{Date: origin, Type: old.Type, Focus: old.Focus, DurationS: old.DurationS, Reason: reason}
	moved.PaceSPerKM, moved.TargetHR, moved.DistanceM, moved.Outcome = nil, nil, 0, ""
	week[d] = moved
}

// adapt applies the in-week and day layers to the current week w. tmpl is the
// week's template, which supplies the content of a key session that an
// earlier day layer displaced from a day that is now in the past.
func (g *v4) adapt(w int, week, tmpl []Session, s *WeekSummary) {
	p := g.p
	// 1. Missed key sessions move to a later open easy day of this week. A key
	// session is identified by the day it was first planned on (its origin); it
	// is satisfied when any copy of it was run.
	type missed struct {
		origin  string
		content Session
	}
	satisfied := map[string]bool{}
	contents := map[string]Session{}
	origins := []string{}
	// why: the reason a key session left its day, when daily readiness
	// moved it off that day rather than the day being missed.
	why := map[string]string{}
	clean := func(x Session) Session {
		c := x
		c.ChangedFrom, c.Outcome = nil, ""
		c.Steps = append([]Step(nil), x.Steps...)
		c.Reasons = slices.DeleteFunc(append([]string(nil), x.Reasons...), func(r string) bool {
			return r == "missed_key_session_moved" || r == "daily_readiness_reschedule" || r == "session_recovery_reschedule" || r == "session_recovery_horizon_exceeded" || r == "daily_schedule_rebalanced"
		})
		return c
	}
	for d := 0; d < 7; d++ {
		i := 7*w + d
		x := week[d]
		if !g.frozen(i) || g.locked[x.ID] {
			continue
		}
		var content Session
		origin := x.Date
		switch {
		case isKey(x.Type) && x.Type != "RACE":
			content = clean(x)
			if x.ChangedFrom != nil && x.ChangedFrom.Date != "" {
				origin = x.ChangedFrom.Date
			}
		case x.ChangedFrom != nil && isKey(x.ChangedFrom.Type) && x.ChangedFrom.Type != "RACE" &&
			(x.ChangedFrom.Reason == "daily_readiness_reschedule" || x.ChangedFrom.Reason == "session_recovery_reschedule") &&
			tmpl[d].Type == x.ChangedFrom.Type:
			// Displaced here by a day layer; its run on this day does not count.
			content = clean(tmpl[d])
			if x.ChangedFrom.Reason == "daily_readiness_reschedule" {
				why[origin] = x.ChangedFrom.Reason
			}
			if _, seen := contents[origin]; !seen {
				origins = append(origins, origin)
				contents[origin] = content
			}
			continue
		default:
			continue
		}
		if _, seen := contents[origin]; !seen {
			origins = append(origins, origin)
			contents[origin] = content
		}
		// Done, or given up through a skipped execution: not made up.
		satisfied[origin] = satisfied[origin] || g.done(i, x) || g.skipped[i]
	}
	todo := []missed{}
	for _, o := range origins {
		if !satisfied[o] {
			todo = append(todo, missed{o, contents[o]})
		}
	}
	sort.SliceStable(todo, func(a, b int) bool {
		la, lb := todo[a].content.Type == "LONG", todo[b].content.Type == "LONG"
		if la != lb {
			return la
		}
		return todo[a].origin < todo[b].origin
	})
	for _, m := range todo {
		if d := g.place(w, week, g.today-7*w, -1); d >= 0 {
			reason := "missed_key_session_moved"
			if r, ok := why[m.origin]; ok {
				reason = r
			}
			g.moveInto(week, d, m.content, m.origin, reason)
			s.Reasons = append(s.Reasons, reason)
		} else {
			s.Reasons = append(s.Reasons, "missed_key_session_dropped")
		}
	}
	// 2. Extra volume comes out of the remaining easy runs.
	planned, actual := 0.0, 0.0
	for d := 0; d < 7; d++ {
		i := 7*w + d
		if !g.frozen(i) {
			continue
		}
		actual += g.runS[i]
		if week[d].Type != "REST" && week[d].Type != "RACE" {
			planned += week[d].DurationS
		}
	}
	if need := actual - planned; need > p.ExtraVolumeS {
		remaining := 0.0
		for d := 0; d < 7; d++ {
			if !g.frozen(7*w+d) && week[d].Type != "REST" && week[d].Type != "RACE" {
				remaining += week[d].DurationS
			}
		}
		changed := false
		for d := 6; d >= 0 && need > 0; d-- {
			x := week[d]
			if g.frozen(7*w+d) || x.Type != "EASY" || g.locked[x.ID] || x.ChangedFrom != nil {
				continue
			}
			cut := floor60(min(x.DurationS-p.MinSessionS, need))
			if cut <= 0 {
				continue
			}
			nx := g.easy(x.Slot, x.DurationS-cut, x.Focus, "week_state_"+s.State, "extra_volume_rebalanced")
			nx.ChangedFrom = &ChangedFrom{Date: x.Date, Type: x.Type, Focus: x.Focus, DurationS: x.DurationS, Reason: "extra_volume_rebalanced"}
			week[d] = nx
			need -= cut
			remaining -= cut
			changed = true
		}
		if actual+remaining > s.BudgetS*p.OverBudget {
			for d := 6; d >= 0; d-- {
				x := week[d]
				if !g.frozen(7*w+d) && x.Type == "EASY" && !g.locked[x.ID] && (x.ChangedFrom == nil || x.ChangedFrom.Reason == "extra_volume_rebalanced") {
					r := g.rest(x.Slot, "extra_volume_rebalanced")
					r.ChangedFrom = &ChangedFrom{Date: x.Date, Type: x.Type, Focus: x.Focus, DurationS: x.DurationS, Reason: "extra_volume_rebalanced"}
					if x.ChangedFrom != nil {
						r.ChangedFrom.DurationS = x.ChangedFrom.DurationS
					}
					week[d] = r
					changed = true
					break
				}
			}
		}
		if changed {
			s.Reasons = append(s.Reasons, "extra_volume_rebalanced")
		}
	}
	// 3. Today: low readiness or an acute load spike turns today's quality
	// into a recovery run (or rest when complete readiness is very low).
	td := g.today - 7*w
	if td >= 0 && td < 7 && !g.frozen(g.today) && !g.locked[week[td].ID] {
		x := week[td]
		ratio := g.acwr()
		low := (g.sig.readiness != nil && *g.sig.readiness < p.ReadinessLow) || ratio > p.ACWRRecover
		rest := g.sig.readiness != nil && !g.sig.estimated && *g.sig.readiness < p.ReadinessRest
		if (rest && x.Type != "REST" && x.Type != "RACE") || (low && isKey(x.Type) && x.Type != "RACE") {
			if isKey(x.Type) {
				if d := g.place(w, week, td+1, td); d >= 0 {
					c := x
					c.ChangedFrom = nil
					g.moveInto(week, d, c, x.Date, "daily_readiness_reschedule")
				}
			}
			var nx Session
			if rest {
				nx = g.rest(x.Slot, "readiness_rest")
			} else {
				nx = g.easy(x.Slot, p.RecoverySessionS, "recovery", "daily_readiness_reschedule")
			}
			nx.ChangedFrom = &ChangedFrom{Date: x.Date, Type: x.Type, Focus: x.Focus, DurationS: x.DurationS, Reason: "daily_readiness_reschedule"}
			week[td] = nx
			s.Reasons = append(s.Reasons, "daily_readiness_reschedule")
		}
	}
	// 4. Session recovery: no quality session before the estimated ready day.
	g.sessionRecovery(w, week, s)
	s.Reasons = dedupe(s.Reasons)
}

// sessionRecovery keeps quality sessions off the days before the estimated
// ready day of the last session (session_recovery readyAfter). It applies to
// the current week and to the next week's preview: a ready day known today can
// lie in next week.
func (g *v4) sessionRecovery(w int, week []Session, s *WeekSummary) {
	ri, reason, ok := g.readyIdx()
	if !ok {
		return
	}
	for d := 0; d < 7; d++ {
		i := 7*w + d
		x := week[d]
		if i >= ri || g.frozen(i) || g.locked[x.ID] || (x.Type != "TEMPO" && x.Type != "INTERVAL") {
			continue
		}
		if t := g.place(w, week, ri-7*w, d); t >= 0 {
			c := x
			c.ChangedFrom = nil
			g.moveInto(week, t, c, x.Date, "session_recovery_reschedule")
		}
		nx := g.easy(x.Slot, max(g.p.MinSessionS, floor60(x.DurationS*.75)), "aerobic_base", reason)
		nx.ChangedFrom = &ChangedFrom{Date: x.Date, Type: x.Type, Focus: x.Focus, DurationS: x.DurationS, Reason: "session_recovery_reschedule"}
		week[d] = nx
		s.Reasons = append(s.Reasons, reason)
	}
}

// readyIdx is the first day a quality session may take again after the last
// session (session_recovery readyAfter), with the reason code of the bound.
// ok is false when nothing holds quality sessions back after today.
func (g *v4) readyIdx() (int, string, bool) {
	reason := "session_recovery_pending"
	var ready time.Time
	if bound := g.sig.recoveryWindow; bound != nil && bound.OverflowHigh {
		// The upper bound reaches beyond the forecast. Keep quality sessions
		// off the entire last forecast day until a later evaluation narrows it.
		horizon := time.UnixMicro(bound.EvaluationAt + int64(bound.HighHours*3.6e9)).In(g.loc)
		ready = horizon.AddDate(0, 0, 1)
		reason = "session_recovery_horizon_exceeded"
	} else if g.sig.readyAfter != nil {
		ready = time.UnixMicro(int64(*g.sig.readyAfter)).In(g.loc)
	} else {
		return 0, "", false
	}
	ri, err := g.idx(ready.Format(layout))
	if err != nil || ri <= g.today {
		return 0, "", false
	}
	return ri, reason, true
}

func dedupe(xs []string) []string {
	out := []string{}
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func (g *v4) plannedS(week []Session) float64 {
	sum := 0.0
	for _, s := range week {
		if s.Type != "REST" && s.Type != "RACE" {
			sum += s.DurationS
		}
	}
	return sum
}

func (g *v4) run() (Base, error) {
	p := g.p
	out := Base{Sessions: []Session{}, Recommendations: []string{}, AsOf: g.in.AsOf, Mode: "fitness"}
	ws := max(0, g.cur-p.WindowWeeks)
	out.WindowStart = g.date(7 * ws)
	var prev *WeekSummary
	weeks := []WeekSummary{}
	for w := ws; w <= g.cur+1; w++ {
		var s WeekSummary
		switch {
		case w < g.cur:
			if x, ok := g.prevWeeks[w]; ok {
				s = x
			} else {
				s = WeekSummary{Index: w, Start: g.date(7 * w), Phase: g.phase(w), State: "untracked", Reasons: []string{"week_state_untracked"}}
				if prev != nil {
					s.LevelS, s.PeakS = prev.LevelS, prev.PeakS
				}
			}
		case w == g.cur:
			if x, ok := g.prevWeeks[w]; ok && x.DecidedOn >= g.date(7*w) && x.ConfigRevision == g.in.ConfigRevision && x.Detail != "next" {
				s = x
				s.Reasons = slices.DeleteFunc(append([]string(nil), x.Reasons...), func(r string) bool {
					switch r {
					case "missed_key_session_moved", "missed_key_session_dropped", "extra_volume_rebalanced", "daily_readiness_reschedule", "session_recovery_pending", "session_recovery_horizon_exceeded", "daily_schedule_rebalanced":
						return true
					}
					return false
				})
			} else {
				s = g.decide(w, prev, g.today, false)
			}
		default:
			s = g.decide(w, prev, g.today, true)
		}
		var tmpl []Session
		if w < g.cur {
			// Every day of a past week is what was published (or not
			// started), set below. Laying the week out again would read
			// today's goal against the week's kept summary (a completed race
			// week against a new goal) and add recommendations for days that
			// are already closed.
			tmpl = make([]Session, 7)
			for d := range tmpl {
				tmpl[d] = g.rest(7*w+d, "plan_not_started")
			}
		} else {
			tmpl = g.template(w, s)
		}
		for d := range tmpl {
			// The eve of the race is a rest day even when it closes the week
			// before the race week.
			if i := 7*w + d; g.goal != nil && i == g.goal.idx-1 && tmpl[d].Type != "REST" {
				tmpl[d] = g.rest(i, "pre_race_rest")
			}
		}
		for d := range tmpl {
			if x, ok := g.pinned[7*w+d]; ok {
				tmpl[d] = x
			}
		}
		week := append([]Session(nil), tmpl...)
		for d := 0; d < 7; d++ {
			i := 7*w + d
			if i >= g.today {
				break
			}
			if x, ok := g.prevSessions[i]; ok {
				week[d] = x
			} else {
				week[d] = g.rest(i, "plan_not_started")
			}
		}
		// Once today has a run (or a skipped execution) today's prescription
		// is the one published before it, so that a session moved onto today
		// or a downshift made this morning stays what was run.
		if w == g.cur && g.closedToday() {
			if x, ok := g.prevSessions[g.today]; ok {
				week[g.today-7*w] = x
			}
		}
		g.keepTouched(w, week)
		switch {
		case w < g.cur:
			s.Detail = "past"
		case w == g.cur:
			s.Detail = "current"
			if s.Phase == "race" && g.goal != nil {
				g.adapt(w, week, tmpl, &s)
			} else {
				g.inWeek(w, week, tmpl, &s)
			}
		default:
			s.Detail = "next"
			g.sessionRecovery(w, week, &s)
			s.Reasons = dedupe(s.Reasons)
		}
		if w != g.cur || !g.replanned {
			g.reserveUserKeySessions(w, week, &s)
		}
		for d := range week {
			x := &week[d]
			i := 7*w + d
			if i >= g.today && x.Type != "REST" && x.Type != "RACE" && x.PaceSPerKM == nil && x.TargetHR == nil {
				var rp *float64
				if g.goal != nil {
					rp = g.goal.racePace
				}
				targetsV4(x, g.in.PaceTargetPolicy, g.sig.focusPaces, g.sig.paces, rp, g.sig.hrMax, g.sig.hrRest)
			}
			x.Outcome = ""
			if i < g.today || (i == g.today && g.runN[i] > 0) {
				manual, userDay := g.outcomeKey(i)
				moved := x.Origin == "generated" && g.movedAway[x.ID]
				givenUp := x.Origin == "generated" && g.givenUp[x.ID]
				switch {
				case (x.Type == "REST" || givenUp || moved) && userDay:
					// The day belongs to the user's session (also when a
					// generated session given up or moved away keeps its
					// slot); the effective plan moves this outcome onto that
					// session. A session given by its distance only is done
					// by any run that day.
					switch {
					case g.runN[i] > 0 && (manual <= 0 || g.runS[i] >= .8*manual):
						x.Outcome = "done"
					case g.runN[i] > 0:
						x.Outcome = "partial"
					case i < g.today:
						x.Outcome = "missed"
					}
					if x.Outcome != "" && !slices.Contains(x.Reasons, "user_session_day") && !slices.Contains(x.Reasons, "user_key_session_day") {
						// A user session added or moved onto a day already
						// frozen (or sharing a kept slot): mark the slot so
						// the effective plan hands this outcome to it.
						x.Reasons = append(slices.Clone(x.Reasons), "user_session_day")
					}
				case moved || givenUp:
					// A session moved to another day is scored there; one the
					// user skipped or cancelled is not scored as run or missed.
					if x.Type != "REST" && slices.Contains(x.Reasons, "user_session_day") {
						x.Reasons = slices.DeleteFunc(slices.Clone(x.Reasons), func(r string) bool { return r == "user_session_day" })
					}
				case x.Type == "REST" && g.runN[i] > 0:
					x.Outcome = "extra"
				case x.Type == "REST":
				case g.runN[i] > 0 && (x.DurationS <= 0 || g.runS[i] >= .8*x.DurationS):
					x.Outcome = "done"
				case g.runN[i] > 0:
					x.Outcome = "partial"
				case i < g.today:
					x.Outcome = "missed"
				}
			}
			if e := g.validate(*x); e != nil {
				return Base{}, e
			}
		}
		if w >= g.cur || s.PlannedS == 0 {
			// The week's plan is what the user sees: the generated and
			// user sessions merged with the overrides (moved in or out,
			// edited, skipped or cancelled). A replanned week counts its
			// closed days by what was run, so a missed session made up
			// later is not counted twice.
			s.PlannedS = g.mergedPlannedS(w, week)
			if w == g.cur && g.replanned {
				s.PlannedS = g.weekPlanned
			}
		}
		if w == g.cur {
			// TargetS: what the week's decision planned, when the week now
			// plans less. Sessions given up or not made up never lower it;
			// the user removing their own sessions does.
			s.TargetS = 0
			if t := g.templateS(w, s, week); t > s.PlannedS {
				s.TargetS = t
			}
		}
		if w <= g.cur {
			s.ActualS = Ptr(g.weekActual(w))
		}
		out.Sessions = append(out.Sessions, week...)
		weeks = append(weeks, s)
		prev = &weeks[len(weeks)-1]
	}
	// Outline weeks of a race plan: phase and projected volume to the end of
	// the post-race recovery.
	if g.goal != nil {
		last := min(g.goal.week+g.goal.post, g.cur+60)
		level, peak, streak := prev.LevelS, prev.PeakS, prev.ProgressStreak
		for w := g.cur + 2; w <= last; w++ {
			ph := g.phase(w)
			s := WeekSummary{Index: w, Start: g.date(7 * w), Detail: "outline", Phase: ph, State: "projected", Reasons: []string{"phase_" + ph}}
			budget := level
			switch ph {
			case "taper":
				budget = max(peak, level) * g.goal.taperF[g.goal.week-w-1]
			case "race":
				budget = max(peak, level) * .4
			case "post":
				budget = level * .5
			case "peak":
				streak = 0
			default:
				if streak >= p.ProgressStreak {
					budget, streak = level*p.RecoveryFactor, 0
				} else {
					level = min(level*(1+p.Progression), p.MaxWeekS)
					budget, streak = level, streak+1
				}
			}
			if ph == "base" || ph == "build" || ph == "peak" {
				peak = max(peak, budget)
			}
			s.LevelS, s.BudgetS, s.PeakS = round60(level), round60(max(budget, 2*p.MinSessionS)), round60(peak)
			s.PlannedS = s.BudgetS
			g.focusFor(w, &s)
			weeks = append(weeks, s)
		}
	}
	out.Weeks = weeks
	// Mode, goal status and plan-level explanations.
	curPhase := g.phase(g.cur)
	if g.goal != nil {
		st := g.goal.status
		st.Phase = curPhase
		if curPhase == "fitness" {
			st.Completed = true
			st.Reasons = append(st.Reasons, "goal_completed_auto_fitness")
		} else {
			out.Mode = "race"
			if curPhase == "pre" {
				st.Reasons = append(st.Reasons, "goal_prep_not_started")
			}
		}
		out.GoalStatus = &st
	}
	out.Recommendations = append(out.Recommendations, "mode_"+out.Mode)
	for _, s := range weeks {
		if s.Detail == "current" {
			out.Recommendations = append(out.Recommendations, s.Reasons...)
		}
	}
	if g.sig.readiness == nil {
		out.Recommendations = append(out.Recommendations, "readiness_unavailable")
	} else if g.sig.estimated {
		out.Recommendations = append(out.Recommendations, "load_only_advisory")
	}
	out.Recommendations = dedupe(append(out.Recommendations, g.recs...))
	return out, nil
}

func (g *v4) validate(s Session) error {
	if e := ValidateSession(s); e != nil {
		return e
	}
	if s.Origin == "generated" && s.Type != "REST" && s.Type != "RACE" && s.DurationS < g.p.MinSessionS {
		return ErrInvalid
	}
	return nil
}
