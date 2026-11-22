package runfitness

import (
	"math"
	"slices"

	wf "rai/server/internal/workoutfeatures"
)

// Field tests (RAI running-ability test plan, 2026-11-18). These functions only
// read a Workout's neutral features and the published state; they never change
// how a confirmed test is scored. Scoring stays in Single/segmentRace.

const (
	// TestProtocolTT30 is the 30-minute maximal time trial (effort kind
	// maximal_time_trial). Its main segment calibrates vT and, through the
	// lactate threshold model, the field threshold heart rate.
	TestProtocolTT30 = "rai.tt30/1"
	// TestProtocolSpeed6 is the six-minute speed test (effort kind
	// speed_test). Its main segment is scored by the fastest 360 s window
	// inside it (speedSegmentRace) and calibrates v6 (speed dimension, Z5).
	TestProtocolSpeed6 = "rai.speed6/1"
	// TestDueDays and TestOverdueDays drive the in-app retest card; the
	// lactate threshold keeps field_calibrated for 90 days after a supported test.
	TestDueDays     = 56
	TestOverdueDays = 84
	// TestPacingBand is the relative half-width of the suggested 30-minute
	// pace band and of the watch's average-speed alert.
	TestPacingBand = .02
)

// TestProtocol describes one supported field test.
type TestProtocol struct {
	ID           string  `json:"id"`
	EffortKind   string  `json:"effortKind"`
	Seconds      float64 `json:"mainSegmentSeconds"`
	WarmupSecs   float64 `json:"warmupSeconds"`
	CooldownSecs float64 `json:"cooldownSeconds"`
}

// TestProtocols are the protocols the test centre offers.
var TestProtocols = map[string]TestProtocol{
	TestProtocolTT30:   {ID: TestProtocolTT30, EffortKind: "maximal_time_trial", Seconds: 1800, WarmupSecs: 900, CooldownSecs: 600},
	TestProtocolSpeed6: {ID: TestProtocolSpeed6, EffortKind: "speed_test", Seconds: 360, WarmupSecs: 900, CooldownSecs: 600},
}

// TestCheck is one validity finding. Level is invalid (the model will not
// count the test), limited (counted with lower quality) or advice.
type TestCheck struct {
	Code  string `json:"code"`
	Level string `json:"level"` // invalid | limited | advice
}

// TestSegment is a main segment evaluated the way segmentRace scores it.
type TestSegment struct {
	Protocol    string  `json:"protocol"`
	StartOffset float64 `json:"startOffsetSeconds"`
	Duration    float64 `json:"durationSeconds"`
	// Coverage is the share of the segment covered by steady 180 s windows
	// lying wholly inside it; MeanSpeed is their mean speed (m/s) and
	// DistanceM the segment distance segmentRace would credit.
	Coverage  float64  `json:"coverage"`
	MeanSpeed *float64 `json:"meanSpeedMPS"`
	DistanceM *float64 `json:"distanceM"`
	// HalfSplitRatio is second-half over first-half mean window speed.
	HalfSplitRatio *float64 `json:"halfSplitRatio"`
	RecordedMain   bool     `json:"recordedMain,omitempty"`
	// Expected is what the model would record if this segment were confirmed:
	// supported | limited | not_counted.
	Expected string      `json:"expectedStatus"`
	Checks   []TestCheck `json:"checks"`
}

// EvaluateTestSegment evaluates a main segment starting startOffset seconds
// after the Workout start. in is the Workout's single-run input (features and
// heart-rate reference); its effort label is ignored.
func EvaluateTestSegment(in SingleInput, protocol string, startOffset float64) TestSegment {
	pr := TestProtocols[protocol]
	return evaluateTestSegment(in, pr, startOffset)
}

// EvaluateConfirmedTestSegment preserves the confirmed duration (the protocols
// allow a small tolerance); history must preview the segment the model scored.
func EvaluateConfirmedTestSegment(in SingleInput, protocol string, segment EffortSegment) TestSegment {
	pr := TestProtocols[protocol]
	pr.Seconds = segment.Duration
	return evaluateTestSegment(in, pr, segment.StartOffset)
}

func evaluateTestSegment(in SingleInput, pr TestProtocol, startOffset float64) TestSegment {
	protocol := pr.ID
	out := TestSegment{Protocol: protocol, StartOffset: startOffset, Duration: pr.Seconds, Expected: "not_counted", Checks: []TestCheck{}}
	f := in.Features
	add := func(code, level string) { out.Checks = append(out.Checks, TestCheck{code, level}) }
	if pr.ID == "" {
		add("unknown_protocol", "invalid")
		return out
	}
	if f == nil || f.Schema == "" {
		add("features_unavailable", "invalid")
		return out
	}
	if pr.ID == TestProtocolTT30 && f.TT30Main != nil {
		out.RecordedMain = true
		if !TT30MainComplete(f.TT30Main) {
			out.StartOffset = float64(f.TT30Main.StartUs-in.Start) / 1e6
			out.Duration = float64(f.TT30Main.DurationUs) / 1e6
			add("test_main_incomplete", "invalid")
			return out
		}
		if !TT30MatchesRecordedMain(f.TT30Main, in.Start, startOffset, pr.Seconds) {
			add("test_main_bounds_mismatch", "invalid")
			return out
		}
	}
	elapsed := float64(in.End-in.Start) / 1e6
	if elapsed < pr.Seconds || startOffset < 0 || startOffset+pr.Seconds > elapsed+1e-6 {
		add("record_too_short", "invalid")
		return out
	}
	from := in.Start + int64(startOffset*1e6)
	to := from + int64(pr.Seconds*1e6)
	mid := from + int64(pr.Seconds/2*1e6)
	if pr.ID == TestProtocolSpeed6 {
		return evaluateSpeedSegment(in, pr, out, from, to)
	}
	var dist, covered, d1, c1, d2, c2 float64
	for _, w := range f.Segments {
		if w.Kind != "steady" || w.Start < from || w.End > to || !(w.Speed > 0) {
			continue
		}
		dist += w.Speed * w.Seconds
		covered += w.Seconds
		if w.End <= mid {
			d1, c1 = d1+w.Speed*w.Seconds, c1+w.Seconds
		} else if w.Start >= mid {
			d2, c2 = d2+w.Speed*w.Seconds, c2+w.Seconds
		}
	}
	out.Coverage = covered / pr.Seconds
	if covered > 0 {
		v := dist / covered
		out.MeanSpeed, out.DistanceM = ptr(v), ptr(v*pr.Seconds)
	}
	if c1 > 0 && c2 > 0 {
		out.HalfSplitRatio = ptr((d2 / c2) / (d1 / c1))
	}
	indoor := f.Indoor != nil && *f.Indoor
	switch {
	case indoor:
		add("indoor_not_counted", "invalid")
	case out.Coverage < .75:
		add("segment_coverage_low", "invalid")
	case out.Coverage < .90:
		add("segment_coverage_limited", "limited")
	}
	return finishTestSegment(in, pr, out, startOffset, indoor)
}

// finishTestSegment adds the condition and reference checks shared by every
// protocol and the model's own verdict on the segment.
func finishTestSegment(in SingleInput, pr TestProtocol, out TestSegment, startOffset float64, indoor bool) TestSegment {
	f := in.Features
	add := func(code, level string) { out.Checks = append(out.Checks, TestCheck{code, level}) }
	if f.DistanceCheck != "consistent" && !indoor {
		add("distance_cross_check_missing", "limited")
	}
	if !indoor {
		cond, noUpgrade, _ := conditionWeight(DefaultPolicy(), f, false)
		if cond < 1 {
			add("weather_downweighted", "limited")
		}
		if noUpgrade {
			add("weather_no_upgrade", "limited")
		}
	}
	if out.HalfSplitRatio != nil && *out.HalfSplitRatio < .95 {
		add("positive_split_large", "advice")
	}
	if ref := in.Reference; ref != nil {
		if ref.Estimated || ref.MaxBasis == "age_estimated" {
			add("hr_reference_estimated", "advice")
		}
		if f.PeakHR15 != nil && *f.PeakHR15 > ref.MaxHR {
			add("hrmax_review_suggested", "advice")
		}
	}
	// The model's own verdict on the same segment, never a second scoring rule.
	labelled := in
	labelled.Effort = &Effort{Kind: pr.EffortKind, ID: "test-preview", Segment: &EffortSegment{StartOffset: startOffset, Duration: pr.Seconds, Protocol: pr.ID}}
	if s := Single(labelled); s.Race != nil {
		out.Expected = s.Race.Status
	}
	return out
}

// evaluateSpeedSegment: the segment counts through its fastest 360 s window
// (coverage 1 when that window lies inside, else 0).
func evaluateSpeedSegment(in SingleInput, pr TestProtocol, out TestSegment, from, to int64) TestSegment {
	f := in.Features
	indoor := f.Indoor != nil && *f.Indoor
	b, v := SpeedTestWindow(f, from, to)
	if b != nil {
		out.Coverage, out.MeanSpeed, out.DistanceM = 1, ptr(v), ptr(v*360)
	}
	switch {
	case indoor:
		out.Checks = append(out.Checks, TestCheck{"indoor_not_counted", "invalid"})
	case b == nil:
		out.Checks = append(out.Checks, TestCheck{"speed_window_outside_segment", "invalid"})
	}
	return finishTestSegment(in, pr, out, out.StartOffset, indoor)
}

// TT30MainComplete allows two seconds for recorded step boundary precision.
func TT30MainComplete(main *wf.RecordedTestMain) bool {
	return main.DurationUs >= 1_798_000_000 && main.EndUs-main.StartUs-main.DurationUs <= 2_000_000
}

func TT30MatchesRecordedMain(main *wf.RecordedTestMain, start int64, offset, duration float64) bool {
	if main == nil {
		return true
	}
	from := start + int64(offset*1e6)
	to := from + int64(duration*1e6)
	return TT30MainComplete(main) && math.Abs(duration-1800) <= 2 &&
		from >= main.StartUs-2_000_000 && from <= main.StartUs+2_000_000 && to <= main.EndUs+2_000_000
}

// SuggestTestSegment previews the recorded TT30 work step. With no recorded
// boundaries the caller must supply the actual start before it can be scored.
func SuggestTestSegment(in SingleInput, protocol string) (TestSegment, bool) {
	pr := TestProtocols[protocol]
	if pr.ID == "" || in.Features == nil {
		return EvaluateTestSegment(in, protocol, 0), false
	}
	if protocol == TestProtocolTT30 && in.Features.TT30Main != nil {
		main := in.Features.TT30Main
		start := math.Round(float64(main.StartUs-in.Start) / 1e6)
		return EvaluateTestSegment(in, protocol, start), TT30MainComplete(main)
	}
	elapsed := float64(in.End-in.Start) / 1e6
	if elapsed < pr.Seconds {
		return EvaluateTestSegment(in, protocol, 0), false
	}
	if pr.ID == TestProtocolSpeed6 {
		// Start the segment at the minute holding the fastest 360 s window.
		start := 0.0
		if b, _ := SpeedTestWindow(in.Features, in.Start, in.End); b != nil {
			start = math.Floor(float64(b.Start-in.Start)/1e6/60) * 60
			start = math.Min(start, math.Floor((elapsed-pr.Seconds)/60)*60)
		}
		return EvaluateTestSegment(in, protocol, start), true
	}
	return TestSegment{Protocol: protocol, Duration: pr.Seconds, Expected: "not_counted",
		Checks: []TestCheck{{"test_main_confirmation_required", "advice"}}}, true
}

// RecentPerformance is a user-entered recent result used only to suggest a
// starting pace; it never becomes a model input.
type RecentPerformance struct {
	DistanceM float64 `json:"distanceM"`
	Seconds   float64 `json:"seconds"`
}

// ValidRecentPerformance: 3 km to a marathon, 150-900 s/km.
func ValidRecentPerformance(r RecentPerformance) bool {
	if !(r.DistanceM >= 3000 && r.DistanceM <= MarathonM+1 && r.Seconds > 0) {
		return false
	}
	pace := r.Seconds / (r.DistanceM / 1000)
	return pace >= 150 && pace <= 900
}

// TestPacing is the suggested pacing for one protocol.
type TestPacing struct {
	// Basis: state (current running fitness) | recent_performance (user
	// entered) | perceived_effort_only.
	Basis       string   `json:"basis"`
	StartSpeed  *float64 `json:"startSpeedMPS"`
	TargetSpeed *float64 `json:"targetSpeedMPS"`
	TargetRange *Range   `json:"targetSpeedRange"`
	Reasons     []string `json:"reasonCodes"`
}

// SuggestTestPacing uses the current curve when the threshold dimension has
// direct or estimated evidence that is fresh or aging; otherwise a valid
// recent performance through the neutral prior curve; otherwise effort only.
func SuggestTestPacing(protocol string, params Params, threshold Dimension, freshness string, recent *RecentPerformance) TestPacing {
	pr := TestProtocols[protocol]
	out := TestPacing{Basis: "perceived_effort_only", Reasons: []string{}}
	if pr.ID == "" {
		out.Reasons = append(out.Reasons, "unknown_protocol")
		return out
	}
	usable := params.VT != nil && params.V6 != nil && params.BL != nil &&
		(threshold.Status == "supported" || threshold.Status == "estimated") && (freshness == "fresh" || freshness == "aging")
	if usable {
		c := Curve{VT: *params.VT, V6: *params.V6, BL: *params.BL}
		target := c.Speed(pr.Seconds)
		// The band is a pacing band (±2 % around the target), not the model's
		// vT uncertainty range: with little evidence that range spans minutes
		// per km and would be useless on the watch.
		start := *params.VT
		if pr.ID == TestProtocolSpeed6 {
			start = target // even pace from the gun
		}
		out.Basis, out.StartSpeed, out.TargetSpeed = "state", ptr(start), ptr(target)
		out.TargetRange = &Range{Low: target * (1 - TestPacingBand), High: target * (1 + TestPacingBand)}
		return out
	}
	if params.VT == nil || threshold.Status == "prior_based" || threshold.Status == "insufficient_evidence" {
		out.Reasons = append(out.Reasons, "threshold_evidence_missing")
	} else {
		out.Reasons = append(out.Reasons, "threshold_evidence_not_fresh")
	}
	if recent != nil {
		if !ValidRecentPerformance(*recent) {
			out.Reasons = append(out.Reasons, "recent_performance_invalid")
			return out
		}
		vT, ok := neutralVT(recent.DistanceM/recent.Seconds, recent.Seconds)
		if !ok {
			out.Reasons = append(out.Reasons, "recent_performance_invalid")
			return out
		}
		c := Curve{VT: vT, V6: vT * math.Exp(c6(BS0)), BL: BL0}
		target := c.Speed(pr.Seconds)
		start := vT
		if pr.ID == TestProtocolSpeed6 {
			start = target
		}
		out.Basis, out.StartSpeed, out.TargetSpeed = "recent_performance", ptr(start), ptr(target)
		out.TargetRange = &Range{Low: target * (1 - TestPacingBand), High: target * (1 + TestPacingBand)}
	}
	return out
}

// TestDueStatus is never | not_due | due | overdue from the days since the
// last counted test.
func TestDueStatus(daysSinceLast *int) string {
	switch {
	case daysSinceLast == nil:
		return "never"
	case *daysSinceLast >= TestOverdueDays:
		return "overdue"
	case *daysSinceLast >= TestDueDays:
		return "due"
	}
	return "not_due"
}

// TestInvalid reports whether any check makes the test uncountable.
func TestInvalid(checks []TestCheck) bool {
	return slices.ContainsFunc(checks, func(c TestCheck) bool { return c.Level == "invalid" })
}
