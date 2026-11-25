package training

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
)

// Apple Watch projection of a scheduled session. It is derived on the way out
// of the current-plan routes and never stored: persisted Base and Effective
// bytes stay unchanged. The structure is a superset of the field-test guide's
// athletemodel.WatchWorkout (planID, step displayName, heartRateRange and
// completion are the additions); the App maps it to WorkoutKit without
// computing any prescription itself.

const watchWorkoutDomain = "rai.watch_workout/v1:"

type NumericRange struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

type WatchGoal struct {
	Type    string   `json:"type"` // time | distance | open
	Seconds *float64 `json:"seconds,omitempty"`
	Meters  *float64 `json:"meters,omitempty"`
}

type WatchStep struct {
	Kind           string        `json:"kind"` // warmup | work | recovery | cooldown
	DisplayName    string        `json:"displayName,omitempty"`
	Goal           WatchGoal     `json:"goal"`
	SpeedRange     *NumericRange `json:"speedRange,omitempty"`  // m/s
	SpeedMetric    string        `json:"speedMetric,omitempty"` // average | current
	HeartRateRange *NumericRange `json:"heartRateRange,omitempty"`
}

type WatchBlock struct {
	Iterations int         `json:"iterations"`
	Steps      []WatchStep `json:"steps"`
}

// WatchCompletion is how much running on the session's day counts as having
// done it when the run was not started from the scheduled watch workout. The
// App compares against it and never derives the ratio itself.
type WatchCompletion struct {
	MinRunS *float64 `json:"minRunS,omitempty"`
	MinRunM *float64 `json:"minRunM,omitempty"`
}

type WatchWorkout struct {
	PlanID      string           `json:"planID"`
	DisplayName string           `json:"displayName"`
	Activity    string           `json:"activity"`
	Location    string           `json:"location"`
	Warmup      *WatchStep       `json:"warmup,omitempty"`
	Blocks      []WatchBlock     `json:"blocks"`
	Cooldown    *WatchStep       `json:"cooldown,omitempty"`
	Completion  *WatchCompletion `json:"completion,omitempty"`
}

// WatchWorkoutPolicy holds the alert bands of the projection. Pace bands are
// multipliers of the session pace (s/km); speed bands are fractions of the
// matching speed; heart-rate bands are bpm offsets around targetHR.
var WatchWorkoutPolicy = struct {
	EasyPaceFast, EasyPaceSlow float64
	TempoSpeed, IntervalSpeed  float64
	RaceSpeed, ManualSpeed     float64
	HRFloor                    float64
	RecoveryHR, EasyHR         [2]float64
	QualityHR, ManualHR        [2]float64
	SpeedMetric                string
}{
	EasyPaceFast: .97, EasyPaceSlow: 1.08,
	TempoSpeed: .03, IntervalSpeed: .025, RaceSpeed: .03, ManualSpeed: .03,
	HRFloor:    60,
	RecoveryHR: [2]float64{-12, 4}, EasyHR: [2]float64{-10, 6},
	QualityHR: [2]float64{-6, 5}, ManualHR: [2]float64{-8, 6},
	SpeedMetric: "average",
}

// watchCompletionRatio is the share of a session that counts as done; it is
// the adaptive planner's own DoneRatio so both sides agree.
func watchCompletionRatio() float64 { return V3Parameters().DoneRatio }

// DecorateEffectiveWatchWorkouts adds watchWorkout to every session the App
// may still put on the watch: scheduled running sessions that are not done or
// missed, from the generation day on. The session slice is copied, so a
// caller's stored value is never changed. Call it on current-plan responses
// only; history and audit versions stay as stored.
func DecorateEffectiveWatchWorkouts(eff *Effective) {
	if eff == nil || len(eff.Sessions) == 0 {
		return
	}
	sessions := make([]Session, len(eff.Sessions))
	copy(sessions, eff.Sessions)
	for i := range sessions {
		s := &sessions[i]
		s.WatchWorkout = nil
		if !watchEligible(*s, eff.AsOf) {
			continue
		}
		if w, ok := BuildWatchWorkout(eff.PlanID, *s, eff.GoalStatus); ok {
			s.WatchWorkout = &w
		}
	}
	eff.Sessions = sessions
}

// DecoratePlanWatchWorkouts decorates a plan's Effective in place.
func DecoratePlanWatchWorkouts(p *Plan) {
	if p == nil || p.Effective == nil {
		return
	}
	eff := *p.Effective
	DecorateEffectiveWatchWorkouts(&eff)
	p.Effective = &eff
}

func watchEligible(s Session, asOf string) bool {
	if s.Status != "scheduled" || s.Type == "REST" || s.Outcome == "done" || s.Outcome == "missed" {
		return false
	}
	return asOf == "" || s.Date >= asOf
}

// BuildWatchWorkout maps one session. ok is false when the session has no
// positive goal to run against.
func BuildWatchWorkout(planID string, s Session, goal *GoalStatus) (WatchWorkout, bool) {
	cat := watchCategory(s)
	w := WatchWorkout{DisplayName: watchTitle(s), Activity: "running", Location: "outdoor", Blocks: []WatchBlock{}}
	if len(s.Steps) == 0 {
		g, ok := singleGoal(s)
		if !ok {
			return WatchWorkout{}, false
		}
		st := WatchStep{Kind: "work", DisplayName: watchStepName(s, cat, "single"), Goal: g}
		applyAlert(&st, watchAlert(s, cat, "single", goal))
		w.Blocks = append(w.Blocks, WatchBlock{Iterations: 1, Steps: []WatchStep{st}})
	} else {
		steps := s.Steps
		// A leading warm-up and a trailing cool-down are the workout's own
		// warm-up and cool-down; any other step is part of the main set, in order.
		if steps[0].Kind == "warmup" {
			st := timedStep("warmup", steps[0].DurationS)
			st.DisplayName = watchStepName(s, cat, "warmup")
			applyAlert(&st, watchAlert(s, cat, "warmup", goal))
			w.Warmup = &st
			steps = steps[1:]
		}
		if n := len(steps); n > 0 && steps[n-1].Kind == "cooldown" {
			st := timedStep("cooldown", steps[n-1].DurationS)
			st.DisplayName = watchStepName(s, cat, "cooldown")
			applyAlert(&st, watchAlert(s, cat, "cooldown", goal))
			w.Cooldown = &st
			steps = steps[:n-1]
		}
		for _, x := range steps {
			switch x.Kind {
			case "warmup", "cooldown", "work":
				role := "work"
				if x.Kind != "work" {
					role = x.Kind
				}
				st := timedStep("work", x.DurationS)
				st.DisplayName = watchStepName(s, cat, role)
				applyAlert(&st, watchAlert(s, cat, role, goal))
				w.Blocks = append(w.Blocks, WatchBlock{Iterations: 1, Steps: []WatchStep{st}})
			case "repeat":
				work := timedStep("work", x.DurationS)
				work.DisplayName = watchStepName(s, cat, "repeat_work")
				applyAlert(&work, watchAlert(s, cat, "repeat_work", goal))
				steps := []WatchStep{work}
				if x.RecoveryS > 0 {
					rec := timedStep("recovery", x.RecoveryS)
					rec.DisplayName = watchStepName(s, cat, "repeat_recovery")
					steps = append(steps, rec)
				}
				w.Blocks = append(w.Blocks, WatchBlock{Iterations: max(1, x.Repeats), Steps: steps})
			default:
				return WatchWorkout{}, false
			}
		}
		if len(w.Blocks) == 0 {
			// Warm-up and/or cool-down only: they become the main set.
			for _, st := range []*WatchStep{w.Warmup, w.Cooldown} {
				if st != nil {
					x := *st
					x.Kind = "work"
					w.Blocks = append(w.Blocks, WatchBlock{Iterations: 1, Steps: []WatchStep{x}})
				}
			}
			w.Warmup, w.Cooldown = nil, nil
		}
	}
	w.Completion = watchCompletion(s)
	id, err := watchPlanID(planID, s, w)
	if err != nil {
		return WatchWorkout{}, false
	}
	w.PlanID = id
	return w, true
}

func timedStep(kind string, seconds int) WatchStep {
	v := float64(seconds)
	return WatchStep{Kind: kind, Goal: WatchGoal{Type: "time", Seconds: &v}}
}

func singleGoal(s Session) (WatchGoal, bool) {
	dist := func() (WatchGoal, bool) {
		if s.DistanceM > 0 && Finite(s.DistanceM) {
			v := s.DistanceM
			return WatchGoal{Type: "distance", Meters: &v}, true
		}
		return WatchGoal{}, false
	}
	if s.Type == "RACE" {
		if g, ok := dist(); ok {
			return g, true
		}
	}
	if s.DurationS > 0 && Finite(s.DurationS) {
		v := s.DurationS
		return WatchGoal{Type: "time", Seconds: &v}, true
	}
	return dist()
}

func watchCompletion(s Session) *WatchCompletion {
	if s.Origin == "user_added" {
		return nil
	}
	r := watchCompletionRatio()
	if s.DurationS > 0 {
		v := math.Round(r * s.DurationS)
		return &WatchCompletion{MinRunS: &v}
	}
	if s.DistanceM > 0 {
		v := math.Round(r * s.DistanceM)
		return &WatchCompletion{MinRunM: &v}
	}
	return nil
}

// watchCategory names the alert policy of a session.
func watchCategory(s Session) string {
	if s.Origin == "user_added" || (s.Modified && s.Focus == "") {
		return "manual"
	}
	hasRepeat := false
	for _, x := range s.Steps {
		if x.Kind == "repeat" {
			hasRepeat = true
		}
	}
	switch s.Focus {
	case "recovery":
		return "recovery"
	case "aerobic_base", "long_aerobic":
		return "easy"
	case "strides":
		return "strides"
	case "long_race_pace":
		return "long_race_pace"
	case "tempo":
		return "tempo"
	case "threshold", "vo2max", "race_wakeup":
		return "interval"
	case "race_pace":
		if hasRepeat {
			return "interval"
		}
		return "tempo"
	case "goal_event":
		return "race"
	}
	switch s.Type {
	case "RECOVERY":
		return "recovery"
	case "EASY", "LONG":
		return "easy"
	case "TEMPO":
		if hasRepeat {
			return "interval"
		}
		return "tempo"
	case "INTERVAL":
		return "interval"
	case "RACE":
		return "race"
	}
	return "manual"
}

type watchAlertSpec struct {
	speed *NumericRange
	hr    *NumericRange
}

func applyAlert(st *WatchStep, a watchAlertSpec) {
	if a.speed != nil {
		st.SpeedRange, st.SpeedMetric = a.speed, WatchWorkoutPolicy.SpeedMetric
		return
	}
	st.HeartRateRange = a.hr
}

// watchAlert gives the single alert of a step role: single (no structure),
// warmup, work, repeat_work or cooldown. Recovery jogs never carry one.
func watchAlert(s Session, cat, role string, goal *GoalStatus) watchAlertSpec {
	p := WatchWorkoutPolicy
	main := role == "single" || role == "work" || role == "repeat_work"
	switch cat {
	case "recovery":
		if main {
			// A user-edited recovery run keeps its pace through the easy band
			// (loose on purpose); a generated one runs by heart rate. Modified
			// cannot tell an edited pace from an edited duration, and older
			// frozen contexts carry a Z1 pace, so a tight band is never used.
			if _, ok := validPace(s.PaceSPerKM); ok && s.Modified {
				return easyAlert(s)
			}
			return watchAlertSpec{hr: hrBand(s.TargetHR, p.RecoveryHR)}
		}
	case "easy":
		if main {
			return easyAlert(s)
		}
	case "strides":
		if role == "single" || role == "warmup" {
			return easyAlert(s)
		}
	case "long_race_pace":
		switch role {
		case "single", "warmup", "cooldown":
			return easyAlert(s)
		case "work", "repeat_work":
			if goal != nil {
				return watchAlertSpec{speed: speedBand(goal.RacePaceSPerKM, p.RaceSpeed)}
			}
		}
	case "tempo":
		if main {
			return paceOrHR(s, p.TempoSpeed, p.QualityHR)
		}
	case "interval":
		if main {
			return paceOrHR(s, p.IntervalSpeed, p.QualityHR)
		}
	case "race":
		if main {
			return watchAlertSpec{speed: speedBand(s.PaceSPerKM, p.RaceSpeed)}
		}
	case "manual":
		if main {
			return paceOrHR(s, p.ManualSpeed, p.ManualHR)
		}
	}
	return watchAlertSpec{}
}

func easyAlert(s Session) watchAlertSpec {
	p := WatchWorkoutPolicy
	if pace, ok := validPace(s.PaceSPerKM); ok {
		return watchAlertSpec{speed: &NumericRange{Low: round3(1000 / (pace * p.EasyPaceSlow)), High: round3(1000 / (pace * p.EasyPaceFast))}}
	}
	return watchAlertSpec{hr: hrBand(s.TargetHR, p.EasyHR)}
}

func paceOrHR(s Session, frac float64, hr [2]float64) watchAlertSpec {
	if r := speedBand(s.PaceSPerKM, frac); r != nil {
		return watchAlertSpec{speed: r}
	}
	return watchAlertSpec{hr: hrBand(s.TargetHR, hr)}
}

func validPace(p *float64) (float64, bool) {
	if p == nil || !Finite(*p) || *p < 120 || *p > 1800 {
		return 0, false
	}
	return *p, true
}

func speedBand(pace *float64, frac float64) *NumericRange {
	v, ok := validPace(pace)
	if !ok {
		return nil
	}
	speed := 1000 / v
	return &NumericRange{Low: round3(speed * (1 - frac)), High: round3(speed * (1 + frac))}
}

func hrBand(hr *float64, off [2]float64) *NumericRange {
	if hr == nil || !Finite(*hr) || *hr < 30 || *hr > 240 {
		return nil
	}
	return &NumericRange{Low: math.Max(WatchWorkoutPolicy.HRFloor, math.Round(*hr+off[0])), High: math.Round(*hr + off[1])}
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

var watchFocusTitle = map[string]string{
	"recovery": "恢复跑", "aerobic_base": "轻松跑", "strides": "轻松跑+加速跑", "long_aerobic": "长距离跑",
	"long_race_pace": "比赛配速长距离", "tempo": "节奏跑", "threshold": "阈值跑", "vo2max": "最大摄氧间歇",
	"race_pace": "比赛配速跑", "race_wakeup": "赛前激活", "goal_event": "比赛",
}

var watchTypeTitle = map[string]string{
	"EASY": "轻松跑", "LONG": "长距离跑", "TEMPO": "节奏跑", "INTERVAL": "间歇训练", "RECOVERY": "恢复跑", "RACE": "比赛",
}

// watchTitleFocus is the focus that still describes the session. A duration
// override clears the steps but keeps the focus; strides and race-pace long
// runs without their structure are then plain easy and long runs.
func watchTitleFocus(s Session) string {
	if len(s.Steps) == 0 && (s.Focus == "strides" || s.Focus == "long_race_pace") {
		return ""
	}
	return s.Focus
}

func watchTitle(s Session) string {
	t, ok := watchFocusTitle[watchTitleFocus(s)]
	if !ok {
		t = watchTypeTitle[s.Type]
	}
	if t == "" {
		t = "训练"
	}
	switch {
	case s.Type != "RACE" && s.DurationS > 0:
		return fmt.Sprintf("RAI %s · %d分钟", t, int(math.Round(s.DurationS/60)))
	case s.DistanceM > 0:
		return fmt.Sprintf("RAI %s · %.1f公里", t, s.DistanceM/1000)
	}
	return "RAI " + t
}

func watchStepName(s Session, cat, role string) string {
	switch cat {
	case "strides":
		switch role {
		case "warmup", "single":
			return "轻松跑"
		case "repeat_work", "work":
			return "加速跑"
		case "repeat_recovery":
			return "慢跑恢复"
		}
	case "long_race_pace":
		switch role {
		case "warmup":
			return "前段轻松跑"
		case "work", "repeat_work":
			return "比赛配速"
		case "cooldown":
			return "后段轻松跑"
		}
	}
	switch role {
	case "warmup":
		return "热身"
	case "cooldown":
		return "放松"
	case "work":
		return "主训练"
	case "repeat_work":
		return "快段"
	case "repeat_recovery":
		return "慢跑恢复"
	}
	if t, ok := watchFocusTitle[watchTitleFocus(s)]; ok {
		return t
	}
	if t, ok := watchTypeTitle[s.Type]; ok {
		return t
	}
	return "训练"
}

// watchPlanID is a UUID over the plan, session, date and the projection
// itself, so any change to the prescription yields a new watch plan while an
// unchanged session keeps its ID across regenerations.
func watchPlanID(planID string, s Session, w WatchWorkout) (string, error) {
	w.PlanID = ""
	b, err := json.Marshal(w)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(append([]byte(watchWorkoutDomain+planID+":"+s.ID+":"+s.Date+":"), b...))
	h[6] = (h[6] & 15) | 80
	h[8] = (h[8] & 63) | 128
	x := hex.EncodeToString(h[:16])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:], nil
}
