package workoutdetail

import (
	"math"
	"strings"
	"testing"
)

func TestGradeAdjustedPaceIsFlatAtZeroAndDirectional(t *testing.T) {
	flat, reasons := GradeAdjustedPace(300, 0)
	if math.Abs(flat-300) > 1e-9 || len(reasons) != 0 {
		t.Fatalf("flat=%v reasons=%v", flat, reasons)
	}
	up, _ := GradeAdjustedPace(300, 8)
	down, _ := GradeAdjustedPace(300, -8)
	if up >= 300 {
		t.Fatalf("uphill equivalent flat pace must be faster: %v", up)
	}
	if down <= 300 {
		t.Fatalf("downhill equivalent flat pace must be slower: %v", down)
	}
	_, reasons = GradeAdjustedPace(300, 80)
	if len(reasons) != 1 || reasons[0] != "grade_clamped_to_cost_model_domain" {
		t.Fatalf("missing clamp reason: %v", reasons)
	}
}

func TestSeriesSamplingPreservesExtremesAndLast(t *testing.T) {
	points := make([]MetricPoint, 5000)
	for i := range points {
		points[i] = MetricPoint{OffsetS: float64(i), Value: float64(i%100) + 1}
	}
	points[1234].Value = -50
	points[4321].Value = 999
	got := sampleMetricPoints(points, DisplaySampleLimit)
	if len(got) > DisplaySampleLimit+2 {
		t.Fatalf("too many points: %d", len(got))
	}
	var hasMin, hasMax, hasLast bool
	for _, p := range got {
		if p.Value == -50 {
			hasMin = true
		}
		if p.Value == 999 {
			hasMax = true
		}
		if p.OffsetS == points[len(points)-1].OffsetS {
			hasLast = true
		}
	}
	if !hasMin || !hasMax || !hasLast {
		t.Fatalf("sampling lost display-critical point: min=%v max=%v last=%v", hasMin, hasMax, hasLast)
	}
}

func TestBuildSplitsUsesOfficialDistanceAndGrade(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 3600*1_000_000
	speed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: end, Value: 1000.0 / 360.0, Unit: "m/s"}}
	hr := []Observation{{Type: HeartRate, StartUs: start, EndUs: end, Value: 150, Unit: "count/min"}}
	route := make([]RouteSample, 11)
	for i := range route {
		route[i] = RouteSample{AtUs: start + int64(i)*360*1_000_000, AltitudeM: Ptr(10 + float64(i)*10)}
	}
	splits, grade, _ := BuildSplits(start, end, 10_000, speed, hr, nil, route)
	if len(splits) != 10 {
		t.Fatalf("splits=%d", len(splits))
	}
	for _, s := range splits {
		if math.Abs(s.DistanceM-1000) > 0.2 || math.Abs(s.AveragePaceSPerKm-360) > 1 || s.AverageHeartRateBpm == nil || *s.AverageHeartRateBpm != 150 {
			t.Fatalf("bad split: %+v", s)
		}
		if s.Grade == nil || s.Grade.GradePercent == nil || math.Abs(*s.Grade.GradePercent-1) > 0.2 {
			t.Fatalf("bad grade: %+v pct=%v dist=%v", s.Grade, ptrValue(s.Grade.GradePercent), s.DistanceM)
		}
	}
	if grade == nil || grade.CoveredSplits != 10 || grade.GradeAdjustedPaceSPerKm == nil || *grade.GradeAdjustedPaceSPerKm >= 360 {
		t.Fatalf("bad grade summary: %+v", grade)
	}
}

func TestBuildSplitsRejectsStartupAltitudeDriftWithoutAffectingNormalHills(t *testing.T) {
	start := int64(1_700_000_000_000_000)

	// 1. Short ~430 m run whose first 75 s drops 23.5 m from cold-start settling
	//    (~15% local grade), then stays flat: split grade must be withheld.
	shortEnd := start + 190*1_000_000
	shortSpeed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: shortEnd, Value: 430.0 / 190.0, Unit: "m/s"}}
	shortRoute := make([]RouteSample, 0, 190)
	for sec := 0; sec < 190; sec++ {
		alt := 7.0
		if sec < 75 {
			alt = 30.5 - 23.5*(float64(sec)/75.0)
		}
		shortRoute = append(shortRoute, RouteSample{
			AtUs:              start + int64(sec)*1_000_000,
			Latitude:          23.12 + float64(sec)*0.00002,
			Longitude:         113.37,
			AltitudeM:         Ptr(alt),
			VerticalAccuracyM: Ptr(2.5),
			SpeedMPS:          Ptr(430.0 / 190.0),
		})
	}
	splits, grade, _ := BuildSplits(start, shortEnd, 430, shortSpeed, nil, nil, shortRoute)
	if len(splits) != 1 || splits[0].Grade == nil {
		t.Fatalf("expected 1 split with grade diagnostics, got %+v", splits)
	}
	if splits[0].Grade.GradePercent != nil || splits[0].Grade.GradeAdjustedPaceSPerKm != nil {
		t.Fatalf("startup drift should withhold grade and GAP: %+v", splits[0].Grade)
	}
	if !strings.Contains(strings.Join(splits[0].Grade.ReasonCodes, ","), "elevation_startup_drift") {
		t.Fatalf("missing elevation_startup_drift reason: %+v", splits[0].Grade.ReasonCodes)
	}
	if g := splits[0].Grade; g.GainMeters != nil || g.LossMeters != nil || g.ElevationChangeMeters != nil {
		t.Fatalf("startup drift should not be reported as terrain: %+v", g)
	}
	if grade == nil || grade.CoveredSplits != 0 || grade.GradeAdjustedPaceSPerKm != nil {
		t.Fatalf("summary GAP should stay nil when only split drifted: %+v", grade)
	}

	// 2. Multi-km run with cold-start drift only in the opening 60 s: split 1
	//    is skipped while splits 2..3 still compute normal GAP.
	multiEnd := start + 900*1_000_000
	multiSpeed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: multiEnd, Value: 3000.0 / 900.0, Unit: "m/s"}}
	multiRoute := make([]RouteSample, 0, 901)
	for sec := 0; sec <= 900; sec++ {
		alt := 10.0
		if sec <= 60 {
			alt = 35.0 - 25.0*(float64(sec)/60.0)
		}
		multiRoute = append(multiRoute, RouteSample{
			AtUs:              start + int64(sec)*1_000_000,
			Latitude:          23.12 + float64(sec)*0.00003,
			Longitude:         113.37,
			AltitudeM:         Ptr(alt),
			VerticalAccuracyM: Ptr(2.5),
			SpeedMPS:          Ptr(3000.0 / 900.0),
		})
	}
	splits, grade, _ = BuildSplits(start, multiEnd, 3000, multiSpeed, nil, nil, multiRoute)
	if len(splits) != 3 {
		t.Fatalf("expected 3 splits, got %d", len(splits))
	}
	if splits[0].Grade.GradePercent != nil || splits[1].Grade.GradePercent == nil || splits[2].Grade.GradePercent == nil {
		t.Fatalf("only opening split should be withheld: s0=%+v s1=%+v s2=%+v", splits[0].Grade, splits[1].Grade, splits[2].Grade)
	}
	if grade == nil || grade.CoveredSplits != 2 || grade.TotalSplits != 3 || grade.GradeAdjustedPaceSPerKm == nil {
		t.Fatalf("expected 2/3 covered splits with summary GAP, got %+v", grade)
	}

	// 3. Genuine steady 8% mountain descent (24 m drop over 300 m in 90 s):
	//    below the 12% startup drift threshold, so normal downhill GAP stays intact.
	hillEnd := start + 600*1_000_000
	hillSpeed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: hillEnd, Value: 2000.0 / 600.0, Unit: "m/s"}}
	hillRoute := make([]RouteSample, 0, 601)
	for sec := 0; sec <= 600; sec++ {
		distSoFar := float64(sec) * (2000.0 / 600.0)
		hillRoute = append(hillRoute, RouteSample{
			AtUs:              start + int64(sec)*1_000_000,
			Latitude:          23.12 + distSoFar/111320.0,
			Longitude:         113.37,
			AltitudeM:         Ptr(250.0 - 0.08*distSoFar),
			VerticalAccuracyM: Ptr(2.5),
			SpeedMPS:          Ptr(2000.0 / 600.0),
		})
	}
	splits, grade, _ = BuildSplits(start, hillEnd, 2000, hillSpeed, nil, nil, hillRoute)
	if len(splits) != 2 || splits[0].Grade.GradePercent == nil || splits[1].Grade.GradePercent == nil {
		t.Fatalf("real 8%% downhill should not be rejected: %+v", splits)
	}
	if grade == nil || grade.CoveredSplits != 2 || grade.GradeAdjustedPaceSPerKm == nil || *grade.GradeAdjustedPaceSPerKm <= 300 {
		t.Fatalf("real downhill GAP should stay slower than flat pace: %+v", grade)
	}
}

func TestBuildSegmentsUsesMeasuredActivitiesAndPlanLabels(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 600*1_000_000
	speed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: end, Value: 1000.0 / 300.0, Unit: "m/s"}}
	activities := []ActivityBoundary{{StartUs: start, EndUs: start + 300e6}, {StartUs: start + 300e6, EndUs: end}}
	plan := &PlanContext{LocalDate: "2026-10-31", Kind: "INTERVAL", Revision: 3, HasStructure: true, Steps: []PlannedStep{{Purpose: "warmup", DurationS: 300}, {Purpose: "work", DurationS: 300, TargetHR: Ptr(170)}}}
	segments, match, _, measured := BuildSegments(start, end, 2000, speed, nil, nil, nil, activities, nil, plan)
	if !measured || len(segments) != 2 || match == nil || match.ExplainedFraction != 1 {
		t.Fatalf("segments=%+v match=%+v measured=%v", segments, match, measured)
	}
	if segments[0].Label != "热身" || segments[1].AlertKind != "heart_rate" || segments[1].AlertUpper == nil {
		t.Fatalf("plan labels not applied: %+v", segments)
	}
}

func TestBuildHRZonesCoverageAndFractions(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	heart := []Observation{
		{Type: HeartRate, StartUs: start, EndUs: start + 60e6, Value: 100},
		{Type: HeartRate, StartUs: start + 60e6, EndUs: start + 120e6, Value: 170},
	}
	zones := BuildHRZones(start, start+120e6, 120, heart, 50, 200)
	if zones == nil || zones.HeartRateCoverage != 1 {
		t.Fatalf("zones %+v", zones)
	}
	var total float64
	for _, z := range zones.HeartRateExposure {
		total += z.Fraction
	}
	if math.Abs(total-1) > 1e-9 {
		t.Fatalf("fractions sum to %v", total)
	}
}

func TestEnvironmentRequiresAllInputsForCorrection(t *testing.T) {
	partial := BuildEnvironment(map[string]any{"HKWeatherTemperature": map[string]any{"value": 30.0, "unit": "degC"}}, Ptr(10000), Ptr(3600), nil)
	if partial == nil || partial.Status != "unavailable" || partial.Correction != nil || len(partial.ReasonCodes) != 2 {
		t.Fatalf("partial environment fabricated correction: %+v", partial)
	}
	full := BuildEnvironment(map[string]any{
		"HKWeatherTemperature": map[string]any{"value": 30.0, "unit": "degC"},
		"HKWeatherHumidity":    map[string]any{"value": 0.8, "unit": "1"},
	}, Ptr(10000), Ptr(3600), Ptr(50))
	if full == nil || full.Status != "applied" || full.Correction == nil || full.Adjusted == nil {
		t.Fatalf("full environment missing correction: %+v", full)
	}
	if full.TemperatureC == nil || *full.TemperatureC != 30 || full.HumidityPercent == nil || *full.HumidityPercent != 80 {
		t.Fatalf("raw environment observations wrong: %+v", full)
	}
}

func ptrValue(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestApplyStimulusScoresUsesPlanTargetAndConfidence(t *testing.T) {
	zones := &ZoneSummary{
		HeartRateExposure: []ZoneExposure{
			{Zone: "aerobic_base", DurationSeconds: 900, Fraction: 0.5},
			{Zone: "lactate_threshold", DurationSeconds: 600, Fraction: 0.3333},
		},
	}
	plan := &PlanContext{Kind: "TEMPO", DurationS: 1800}
	ApplyStimulusScores(zones, plan, 0.9, 1800)
	if zones.StimulusType != "lactate_threshold" || len(zones.StimulusScores) != 1 {
		t.Fatalf("stimulus %+v", zones)
	}
	score := zones.StimulusScores[0]
	if score.TargetSeconds != 1800 || score.QualifyingSeconds != 600 || math.Abs(score.Score-0.27) > 0.001 {
		t.Fatalf("score %+v", score)
	}
	if zones.StimulusConfidence == nil || *zones.StimulusConfidence != 0.81 {
		t.Fatalf("confidence %+v", zones.StimulusConfidence)
	}
}

func TestSegmentsPreferEventsOverSingleParentActivity(t *testing.T) {
	start, end := int64(1_700_000_000_000_000), int64(1_700_000_600_000_000)
	plan := &PlanContext{Kind: "INTERVAL", HasStructure: true, Steps: []PlannedStep{{Purpose: "warmup", DurationS: 300}, {Purpose: "work", DurationS: 300}}}
	for _, typ := range []int64{3, 7} {
		events := []EventBoundary{{Type: typ, StartUs: start, EndUs: start + 300e6}, {Type: typ, StartUs: start + 300e6, EndUs: end}, {Type: 8, StartUs: start + 100e6, EndUs: start + 100e6}}
		segments, match, _, measured := BuildSegments(start, end, 2000, nil, nil, nil, nil, []ActivityBoundary{{StartUs: start, EndUs: end}}, events, plan)
		if len(segments) != 2 || measured || segments[0].DurationSeconds != 300 {
			t.Fatalf("event type %d lost boundaries: segments=%+v measured=%v", typ, segments, measured)
		}
		if typ == 3 {
			if match != nil || segments[0].Label != "第 1 段" || segments[1].Label != "第 2 段" {
				t.Fatalf("lap events must stay generic: segments=%+v match=%+v", segments, match)
			}
		} else if match == nil || segments[0].Label != "热身" || segments[1].Label != "训练" {
			t.Fatalf("unique segment hierarchy did not align with plan: segments=%+v match=%+v", segments, match)
		}
	}
	for _, activities := range [][]ActivityBoundary{nil, {{StartUs: start, EndUs: end}}, {{StartUs: start, EndUs: start + 100e6}, {StartUs: start + 200e6, EndUs: end}}} {
		segments, _, _, measured := BuildSegments(start, end, 2000, nil, nil, nil, nil, activities, []EventBoundary{{Type: 8, StartUs: start + 300e6, EndUs: start + 300e6}}, nil)
		if len(segments) != 0 || measured {
			t.Fatal("invented measured steps without a subdivision")
		}
	}
}

func TestSegmentsRejectOverlappingSegmentHierarchies(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 600e6
	events := []EventBoundary{
		{Type: 7, StartUs: start, EndUs: start + 300e6},
		{Type: 7, StartUs: start + 300e6, EndUs: start + 500e6},
		{Type: 7, StartUs: start + 500e6, EndUs: end},
		{Type: 7, StartUs: start, EndUs: start + 100e6},
		{Type: 7, StartUs: start + 100e6, EndUs: start + 250e6},
		{Type: 7, StartUs: start + 250e6, EndUs: start + 400e6},
		{Type: 7, StartUs: start + 400e6, EndUs: start + 500e6},
		{Type: 7, StartUs: start + 500e6, EndUs: end},
	}
	segments, match, note, measured := BuildSegments(start, end, 0, nil, nil, nil, nil, nil, events, nil)
	if len(segments) != 0 || match != nil || measured || !strings.Contains(note, "重叠") {
		t.Fatalf("overlapping hierarchies fabricated segments: segments=%+v match=%+v note=%q measured=%v", segments, match, note, measured)
	}
	plan := &PlanContext{Kind: "INTERVAL", HasStructure: true, Steps: []PlannedStep{
		{Purpose: "warmup", DurationS: 300}, {Purpose: "work", DurationS: 200}, {Purpose: "cooldown", DurationS: 100},
	}}
	segments, match, _, measured = BuildSegments(start, end, 0, nil, nil, nil, nil, nil, events, plan)
	if len(segments) != 3 || match == nil || measured {
		t.Fatalf("plan did not select the unique three-step hierarchy: segments=%+v match=%+v measured=%v", segments, match, measured)
	}
	for i, want := range []string{"热身", "训练", "整理放松"} {
		if segments[i].Label != want {
			t.Fatalf("segment %d label=%q want %q", i+1, segments[i].Label, want)
		}
	}
}

func TestFlattenPlanStepsIncludesTrailingRecovery(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 1500e6
	steps := []PlannedStep{
		{Purpose: "warmup", DurationS: 300},
		{Purpose: "work", DurationS: 240, Repeats: 3, RecoveryS: 60, TargetHR: Ptr(170)},
		{Purpose: "cooldown", DurationS: 300},
	}
	flat := flattenPlanSteps(steps)
	if len(flat) != 8 || flat[6].Purpose != "recovery" || flat[7].Purpose != "cooldown" {
		t.Fatalf("trailing recovery missing from descriptors: %+v", flat)
	}
	var activities []ActivityBoundary
	offset := start
	for _, duration := range []int64{300, 240, 60, 240, 60, 240, 60, 300} {
		activities = append(activities, ActivityBoundary{StartUs: offset, EndUs: offset + duration*1_000_000})
		offset += duration * 1_000_000
	}
	plan := &PlanContext{Kind: "INTERVAL", HasStructure: true, Steps: steps}
	segments, match, note, measured := BuildSegments(start, end, 0, nil, nil, nil, nil, activities, nil, plan)
	if !measured || match == nil || len(segments) != 8 || segments[6].Purpose != "recovery" || segments[7].Label != "整理放松" {
		t.Fatalf("plan labels shifted past trailing recovery: segments=%+v match=%+v note=%q measured=%v", segments, match, note, measured)
	}
	if !strings.Contains(note, "缺少可用速度轨迹") {
		t.Fatalf("missing speed track not disclosed: %q", note)
	}
}

func TestSegmentsRequireExactPlanStepCount(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 900e6
	activities := []ActivityBoundary{
		{StartUs: start, EndUs: start + 300e6},
		{StartUs: start + 300e6, EndUs: start + 600e6},
		{StartUs: start + 600e6, EndUs: end},
	}
	plan := &PlanContext{Kind: "INTERVAL", HasStructure: true, Steps: []PlannedStep{{Purpose: "warmup", DurationS: 450}, {Purpose: "work", DurationS: 450}}}
	segments, match, note, _ := BuildSegments(start, end, 0, nil, nil, nil, nil, activities, nil, plan)
	if len(segments) != 3 || match != nil || !strings.Contains(note, "计划 2 步，实测 3 段") {
		t.Fatalf("partial plan labels applied: segments=%+v match=%+v note=%q", segments, match, note)
	}
	for _, segment := range segments {
		if segment.Purpose != "work" {
			t.Fatalf("generic segment carried plan purpose: %+v", segment)
		}
	}
}

func TestSegmentsPreferLapOverSegmentEvents(t *testing.T) {
	start, end := int64(1_700_000_000_000_000), int64(1_700_000_600_000_000)
	events := []EventBoundary{
		{Type: 3, StartUs: start + 300e6, EndUs: start + 300e6},
		{Type: 7, StartUs: start, EndUs: start + 100e6},
		{Type: 7, StartUs: start + 100e6, EndUs: start + 200e6},
	}
	segments, match, note, measured := BuildSegments(start, end, 0, nil, nil, nil, nil, nil, events, nil)
	if len(segments) != 2 || match != nil || measured || !strings.Contains(note, "计圈事件分段") {
		t.Fatalf("lap partition not preferred: segments=%+v match=%+v note=%q measured=%v", segments, match, note, measured)
	}
	if segments[0].DurationSeconds != 300 || segments[1].DurationSeconds != 300 {
		t.Fatalf("lap boundaries wrong: %+v", segments)
	}
}

func TestHRZonesDeduplicateAndExcludeAmbiguousIntervals(t *testing.T) {
	for _, tc := range []struct {
		name              string
		heart             []Observation
		seconds, coverage float64
	}{
		{"duplicates", []Observation{{Type: HeartRate, EndUs: 600e6, Value: 185}, {Type: HeartRate, EndUs: 600e6, Value: 185}}, 600, 1},
		{"partial conflict", []Observation{{Type: HeartRate, EndUs: 600e6, Value: 185}, {Type: HeartRate, StartUs: 300e6, EndUs: 600e6, Value: 150}}, 300, .5},
		{"below resting", []Observation{{Type: HeartRate, EndUs: 600e6, Value: 40}}, 600, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zones := BuildHRZones(0, 600e6, 600, tc.heart, 50, 200)
			if zones == nil || zones.HeartRateCoverage != tc.coverage {
				t.Fatalf("coverage %+v", zones)
			}
			var total float64
			for _, z := range zones.HeartRateExposure {
				total += z.DurationSeconds
				if tc.name == "below resting" && z.Zone == "anaerobic" && z.DurationSeconds > 0 {
					t.Fatal("below-resting heart rate classified as anaerobic")
				}
			}
			if total != tc.seconds {
				t.Fatalf("exposure %v want %v", total, tc.seconds)
			}
			ApplyStimulusScores(zones, &PlanContext{Kind: "INTERVAL", DurationS: 600}, zones.HeartRateCoverage, 600)
			if zones.StimulusScores[0].QualifyingSeconds > tc.seconds {
				t.Fatal("duplicated stimulus seconds")
			}
		})
	}
	if zones := BuildHRZones(0, 600e6, 600, []Observation{{Type: HeartRate, EndUs: 600e6, Value: 185}, {Type: HeartRate, EndUs: 600e6, Value: 150}}, 50, 200); zones != nil {
		t.Fatal("fully ambiguous heart trace produced zones")
	}
}

func TestHRZonesFiveSecondInstantSampling(t *testing.T) {
	var heart []Observation
	for sec := 0; sec <= 600; sec += 5 {
		heart = append(heart, Observation{Type: HeartRate, StartUs: int64(sec) * 1e6, EndUs: int64(sec) * 1e6, Value: 150})
	}
	zones := BuildHRZones(0, 600e6, 600, heart, 50, 200)
	if zones == nil || zones.HeartRateCoverage != 1 {
		t.Fatalf("regular sampling coverage: %+v", zones)
	}
	// First and last gaps must not be extrapolated.
	zones = BuildHRZones(0, 600e6, 600, heart[1:len(heart)-1], 50, 200)
	if math.Abs(zones.HeartRateCoverage-590.0/600) > 1e-12 {
		t.Fatalf("edges: %+v", zones)
	}
}

func TestHeartRateSupportKeepsBarriers(t *testing.T) {
	for _, middle := range []float64{0, 220, math.NaN()} {
		xs := []Observation{{Type: HeartRate, StartUs: 0, EndUs: 0, Value: 150}, {Type: HeartRate, StartUs: 5e6, EndUs: 5e6, Value: middle}, {Type: HeartRate, StartUs: 10e6, EndUs: 10e6, Value: 150}}
		if got := HeartRateSupport(xs); len(got) != 0 {
			t.Fatalf("invalid point bridged: %+v", got)
		}
	}
	xs := []Observation{{Type: HeartRate, StartUs: 0, EndUs: 0, Value: 150}, {Type: HeartRate, StartUs: 60e6, EndUs: 60e6, Value: 150}}
	if got := HeartRateSupport(xs); len(got) != 0 {
		t.Fatal("long gap bridged")
	}
}

func altitudeRoute(seconds int, alt func(sec int) float64) []RouteSample {
	out := make([]RouteSample, 0, seconds)
	for i := 0; i < seconds; i++ {
		out = append(out, RouteSample{AtUs: int64(i) * 1_000_000, AltitudeM: Ptr(alt(i)), VerticalAccuracyM: Ptr(1.5)})
	}
	return out
}

func TestElevationGainIgnoresTrackOscillationAndJitter(t *testing.T) {
	// 33 minutes on a flat 400 m track: GPS altitude swings ±1.2 m once per
	// ~150 s lap with 0.3 m second-to-second jitter. Raw edge sums report
	// >100 m here; the smoothed hysteresis estimate must stay small.
	route := altitudeRoute(33*60, func(s int) float64 {
		return 50 + 1.2*math.Sin(2*math.Pi*float64(s)/150) + 0.3*math.Sin(float64(s)*2.7)
	})
	got := ElevationGain(route)
	if got == nil || *got > 5 {
		t.Fatalf("flat track gain = %v, want <= 5 m", deref(got))
	}
}

func TestElevationGainKeepsRealClimbs(t *testing.T) {
	// Two 40 m climbs and descents with jitter: about 80 m of real ascent.
	route := altitudeRoute(1200, func(s int) float64 {
		base := 40 * (0.5 - 0.5*math.Cos(2*math.Pi*float64(s)/600))
		return 20 + base + 0.4*math.Sin(float64(s)*3.1)
	})
	got := ElevationGain(route)
	if got == nil || *got < 75 || *got > 85 {
		t.Fatalf("hill gain = %v, want about 80 m", deref(got))
	}
}

func TestElevationGainSkipsSpikesAndBadAccuracy(t *testing.T) {
	route := altitudeRoute(300, func(int) float64 { return 10 })
	route[100].AltitudeM = Ptr(80)         // spike splits the profile
	route[200].VerticalAccuracyM = Ptr(25) // unusable point is dropped
	route[200].AltitudeM = Ptr(40)
	if got := ElevationGain(route); got == nil || *got != 0 {
		t.Fatalf("spike or inaccurate point counted: %v", got)
	}
	if ElevationGain([]RouteSample{{AtUs: 0}, {AtUs: 1}}) != nil {
		t.Fatal("route without altitude must be unavailable")
	}
}

func TestWorkoutElevationGainPrefersDeviceAscent(t *testing.T) {
	route := altitudeRoute(600, func(s int) float64 { return float64(s) / 10 }) // 60 m GPS climb
	cases := []struct {
		name string
		md   map[string]any
		want float64
	}{
		{"metres", map[string]any{"HKElevationAscended": map[string]any{"unit": "m", "value": 18.36}}, 18.4},
		{"feet", map[string]any{"HKElevationAscended": map[string]any{"unit": "ft", "value": 100.0}}, 30.5},
		{"bare number", map[string]any{"HKElevationAscended": 12.0}, 12},
		{"zero is a real value", map[string]any{"HKElevationAscended": map[string]any{"unit": "m", "value": 0.0}}, 0},
		{"unknown unit falls back", map[string]any{"HKElevationAscended": map[string]any{"unit": "furlong", "value": 1.0}}, 59.0},
		{"negative falls back", map[string]any{"HKElevationAscended": map[string]any{"unit": "m", "value": -3.0}}, 59.0},
		{"missing falls back", map[string]any{}, 59.0},
	}
	for _, c := range cases {
		got := WorkoutElevationGain(c.md, route)
		if got == nil || math.Abs(*got-c.want) > 0.11 {
			t.Fatalf("%s: got %v, want %.1f", c.name, deref(got), c.want)
		}
	}
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// Flat-ground jitter does not pile up as split climb: splits use the same
// smoothing and hysteresis as the workout's route climb.
func TestSplitGainIgnoresAltitudeJitter(t *testing.T) {
	start := int64(1_700_000_000_000_000)
	end := start + 600*1_000_000
	speed := []Observation{{Type: RunningSpeed, StartUs: start, EndUs: end, Value: 2000.0 / 600.0, Unit: "m/s"}}
	route := make([]RouteSample, 0, 601)
	for sec := 0; sec <= 600; sec++ {
		alt := 20.0 + []float64{0, 1.2, -0.8, 1.5, -1.1}[sec%5]
		route = append(route, RouteSample{AtUs: start + int64(sec)*1_000_000, Latitude: 23.12 + float64(sec)*0.00003, Longitude: 113.37,
			AltitudeM: Ptr(alt), VerticalAccuracyM: Ptr(2.5), SpeedMPS: Ptr(2000.0 / 600.0)})
	}
	splits, grade, _ := BuildSplits(start, end, 2000, speed, nil, nil, route)
	if len(splits) != 2 || grade == nil || grade.GainMeters == nil {
		t.Fatalf("splits %+v grade %+v", splits, grade)
	}
	for _, s := range splits {
		if s.Grade == nil || s.Grade.GainMeters == nil || *s.Grade.GainMeters > 1 || s.Grade.LossMeters == nil || *s.Grade.LossMeters > 1 {
			t.Fatalf("jitter counted as climb: %+v", s.Grade)
		}
	}
	if *grade.GainMeters > 2 {
		t.Fatalf("summary climb from jitter: %v", *grade.GainMeters)
	}
}

// Route points recorded before the workout start (GPS warm-up) or after its
// end do not reduce the covered share.
func TestRouteQualityIgnoresSegmentsOutsideTheWorkout(t *testing.T) {
	const s = int64(1_000_000)
	route := []RouteSample{{AtUs: -120 * s}, {AtUs: -60 * s}, {AtUs: 0}, {AtUs: 600 * s}, {AtUs: 700 * s}, {AtUs: 800 * s}}
	q := RouteQuality(route, 0, 600*s)
	if q == nil || *q != 1 {
		t.Fatalf("quality %v, want 1", q)
	}
}
