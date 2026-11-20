package runfitness

import (
	"math"
	"slices"
	"testing"
	"time"
)

func sampleEstablishedState(day string) State {
	vT := 1000.0 / 255.0 // 4:15/km
	a := 3.25
	v6 := 4.40
	bl := BL0
	return State{
		Date:            day,
		Status:          "established",
		Freshness:       "fresh",
		LatestDailyDay:  day,
		DailyValidUntil: "2026-06-11", // 2026-05-01 + 41 days
		LatestRaceDay:   day,
		RaceValidUntil:  "2026-07-29", // 2026-05-01 + 89 days
		Params:          Params{A: ptr(a), VT: ptr(vT), V6: ptr(v6), BL: ptr(bl)},
		Support:         Support{IndependentDays: 10, SpanDays: 28, Workouts: 12, Races: 3},
		Dimensions: Dimensions{
			Endurance: Dimension{Status: "supported", Basis: "daily_hr_evidence", SpeedMPS: ptr(a)},
			Threshold: Dimension{Status: "supported", Basis: "race_or_test", SpeedMPS: ptr(vT)},
			Speed:     Dimension{Status: "supported", Basis: "speed_test_calibrated", SpeedMPS: ptr(v6), Range: &Range{Low: 4.30, High: 4.50}},
		},
		Evidence: []EvidenceRef{
			{WorkoutID: "w-hr", Day: day, Type: "hr_normalized", Dimension: "endurance", Weight: 1.0, Value: a, Duration: 2400},
			{WorkoutID: "w-tt", Day: day, Type: "threshold_test", Dimension: "threshold", Weight: 2.0, Value: vT, Duration: 1800, UsedForFit: true},
			{WorkoutID: "w-s1", Day: "2026-04-20", Type: "speed_test", Dimension: "speed", Weight: 1.5, Value: 4.55, Duration: 180, UsedForFit: true},
			{WorkoutID: "w-s2", Day: day, Type: "speed_test", Dimension: "speed", Weight: 1.8, Value: v6, Duration: 360, UsedForFit: true},
		},
	}
}

func TestDeriveFiveZoneProfileFormulaAndBoundaries(t *testing.T) {
	st := sampleEstablishedState("2026-05-01")
	p := DeriveFiveZoneProfile(st, "2026-05-01")
	if p.PolicyVersion != FiveZonePolicyVersion || p.Status != FiveZoneStatusAvailable {
		t.Fatalf("unexpected profile: %+v", p)
	}
	if p.ValidUntil != "2026-06-11" || p.Support != "supported" {
		t.Fatalf("validUntil=%q support=%q", p.ValidUntil, p.Support)
	}
	if len(p.Zones) != 5 || len(p.CutSpeedsMPS) != 4 {
		t.Fatalf("expected 5 zones and 4 cuts, got %d/%d", len(p.Zones), len(p.CutSpeedsMPS))
	}
	wantNames := []string{"Z1", "Z2", "Z3", "Z4", "Z5"}
	wantLabels := []string{"recovery", "easy", "steady", "threshold", "suprathreshold"}
	wantPaces := []float64{335.5, 289.8, 268.4, 247.6} // ~5:36, 4:50, 4:28, 4:08
	for i, z := range p.Zones {
		if z.Zone != wantNames[i] || z.Label != wantLabels[i] || z.Support != "supported" {
			t.Fatalf("zone[%d]=%+v", i, z)
		}
		if i == 0 {
			if z.SlowPaceSecondsPerKm != nil || z.SlowSpeedMPS != nil {
				t.Fatalf("Z1 slow end must be nil: %+v", z)
			}
		} else if z.SlowPaceSecondsPerKm == nil || *z.SlowPaceSecondsPerKm != wantPaces[i-1] {
			t.Fatalf("zone[%d] slow=%v want %v", i, z.SlowPaceSecondsPerKm, wantPaces[i-1])
		}
		if i == 4 {
			if z.FastPaceSecondsPerKm != nil || z.FastSpeedMPS != nil {
				t.Fatalf("Z5 fast end must be nil: %+v", z)
			}
		} else if z.FastPaceSecondsPerKm == nil || *z.FastPaceSecondsPerKm != wantPaces[i] {
			t.Fatalf("zone[%d] fast=%v want %v", i, z.FastPaceSecondsPerKm, wantPaces[i])
		}
	}
	// Exact unrounded cut speeds from vT = 1000/255.
	vT := 1000.0 / 255.0
	for i, ratio := range []float64{0.76, 0.88, 0.95, 1.03} {
		if math.Abs(p.CutSpeedsMPS[i]-vT*ratio) > 1e-12 {
			t.Fatalf("cut[%d]=%v want %v", i, p.CutSpeedsMPS[i], vT*ratio)
		}
	}
	if len(FiveZonePolicyHash()) != 64 || FiveZonePolicyHash() != FiveZonePolicyHash() {
		t.Fatalf("invalid policy hash: %q", FiveZonePolicyHash())
	}
}

func TestDeriveFiveZoneProfileConditions(t *testing.T) {
	t.Run("change unconfirmed marks estimated", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Stability.ChangeUnconfirmed = true
		p := DeriveFiveZoneProfile(st, "2026-05-01")
		if p.Status != FiveZoneStatusAvailable || p.Support != "estimated" || !slices.Contains(p.ReasonCodes, "change_unconfirmed") {
			t.Fatalf("got %+v", p)
		}
	})

	t.Run("stale on validUntil inclusive marks estimated; next day expired", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		p := DeriveFiveZoneProfile(st, "2026-06-11")
		if p.Status != FiveZoneStatusAvailable || p.Support != "estimated" || p.Freshness != "stale" {
			t.Fatalf("on validUntil got %+v", p)
		}
		p2 := DeriveFiveZoneProfile(st, "2026-06-12")
		if p2.Status != FiveZoneStatusProfileExpired || len(p2.Zones) != 0 {
			t.Fatalf("day after validUntil got %+v", p2)
		}
		if !slices.Contains(p2.ReasonCodes, "mixed_reference_degraded_to_race_only") {
			t.Fatalf("expected mixed degradation reason, got %v", p2.ReasonCodes)
		}
	})

	t.Run("initial and preliminary hrr_prior allowed as estimated", func(t *testing.T) {
		for _, status := range []string{"initial", "preliminary"} {
			st := sampleEstablishedState("2026-05-01")
			st.Status = status
			st.Dimensions.Threshold = Dimension{Status: "estimated", Basis: "hrr_prior", SpeedMPS: st.Params.VT}
			p := DeriveFiveZoneProfile(st, "2026-05-01")
			if p.Status != FiveZoneStatusAvailable || p.Support != "estimated" || len(p.Zones) != 5 {
				t.Fatalf("status=%s got %+v", status, p)
			}
			for _, z := range p.Zones {
				if z.Support != "estimated" {
					t.Fatalf("status=%s zone support=%q", status, z.Support)
				}
			}
		}
	})

	t.Run("unknown estimated basis rejected as insufficient", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Dimensions.Threshold = Dimension{Status: "estimated", Basis: "unknown_prior", SpeedMPS: st.Params.VT}
		p := DeriveFiveZoneProfile(st, "2026-05-01")
		if p.Status != FiveZoneStatusEvidenceInsufficient || len(p.Zones) != 0 {
			t.Fatalf("got %+v", p)
		}
	})

	t.Run("race_only supported available as estimated until RaceValidUntil", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Status = "race_only"
		st.Freshness = "race_only"
		st.LatestDailyDay, st.DailyValidUntil = "", ""
		p := DeriveFiveZoneProfile(st, "2026-07-29")
		if p.Status != FiveZoneStatusAvailable || p.Support != "estimated" || p.ValidUntil != "2026-07-29" {
			t.Fatalf("on race validUntil got %+v", p)
		}
		p2 := DeriveFiveZoneProfile(st, "2026-07-30")
		if p2.Status != FiveZoneStatusProfileExpired {
			t.Fatalf("after race validUntil got %+v", p2)
		}
		st.Dimensions.Threshold = Dimension{Status: "estimated", Basis: "hrr_prior"}
		p3 := DeriveFiveZoneProfile(st, "2026-05-01")
		if p3.Status != FiveZoneStatusEvidenceInsufficient {
			t.Fatalf("race_only unsupported threshold got %+v", p3)
		}
	})

	t.Run("empty history with expired freshness reports insufficient not expired", func(t *testing.T) {
		empty := CalculateState(StateInput{DatasetID: "d", Date: "2026-05-01", View: "revised"})
		if empty.Freshness != "expired" {
			t.Fatalf("expected empty state freshness=expired, got %q", empty.Freshness)
		}
		p := DeriveFiveZoneProfile(empty, "2026-05-01")
		if p.Status != FiveZoneStatusEvidenceInsufficient || len(p.Zones) != 0 {
			t.Fatalf("empty history got %+v", p)
		}
	})

	t.Run("missing or unparseable dates never valid", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.DailyValidUntil = ""
		if p := DeriveFiveZoneProfile(st, "2026-05-01"); p.Status != FiveZoneStatusEvidenceInsufficient {
			t.Fatalf("empty validUntil got %+v", p)
		}
		st.DailyValidUntil = "not-a-date"
		if p := DeriveFiveZoneProfile(st, "2026-05-01"); p.Status != FiveZoneStatusEvidenceInsufficient {
			t.Fatalf("bad validUntil got %+v", p)
		}
		st = sampleEstablishedState("2026-05-01")
		if p := DeriveFiveZoneProfile(st, "bad-day"); p.Status != FiveZoneStatusEvidenceInsufficient {
			t.Fatalf("bad evalDay got %+v", p)
		}
	})

	t.Run("curve conflict takes precedence over expiry and old 6-zone conflict does not block 5-zone", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Status = "conflict"
		st.Reasons = []string{"curve_conflict"}
		if p := DeriveFiveZoneProfile(st, "2026-12-31"); p.Status != FiveZoneStatusZoneAnchorConflict {
			t.Fatalf("conflict got %+v", p)
		}
		// Legacy 6-zone fast-end conflict and nil v6/v90s must NOT affect five-zone.
		st2 := sampleEstablishedState("2026-05-01")
		st2.Params.V6, st2.Params.V90s = nil, nil
		st2.Zones.Reasons = []string{"zone_anchor_conflict"}
		if p := DeriveFiveZoneProfile(st2, "2026-05-01"); p.Status != FiveZoneStatusAvailable || len(p.Zones) != 5 {
			t.Fatalf("old 6-zone conflict must not block 5-zone: %+v", p)
		}
	})

	t.Run("illegal vT returns insufficient", func(t *testing.T) {
		for _, vt := range []*float64{nil, ptr(0.0), ptr(-1.0), ptr(math.NaN()), ptr(math.Inf(1))} {
			st := sampleEstablishedState("2026-05-01")
			st.Params.VT = vt
			if p := DeriveFiveZoneProfile(st, "2026-05-01"); p.Status != FiveZoneStatusEvidenceInsufficient {
				t.Fatalf("vt=%v got %+v", vt, p)
			}
		}
	})
}

func TestDeriveTrainingPaceTargetsWorkedExample(t *testing.T) {
	st := sampleEstablishedState("2026-05-01")
	res := DeriveTrainingPaceTargets(st, "2026-05-01")
	if res.PolicyVersion != TrainingPacePolicyVersion || res.Status != "available" || len(res.Targets) != 6 {
		t.Fatalf("got %+v", res)
	}
	want := map[string]float64{
		TrainingPaceKeyEasy:      308, // 5:08
		TrainingPaceKeyLong:      311, // 5:11
		TrainingPaceKeyTempo:     280, // 4:40
		TrainingPaceKeyThreshold: 260, // 4:20
		TrainingPaceKeyVO2Max180: 234, // 3:54
		TrainingPaceKeyVO2Max240: 237, // 3:57
	}
	for k, w := range want {
		got, ok := res.Target(k)
		if !ok {
			t.Fatalf("missing target %s", k)
		}
		if math.Round(got.PaceSecKm) != w {
			t.Fatalf("target %s pace=%.3f (round=%.0f) want %.0f", k, got.PaceSecKm, math.Round(got.PaceSecKm), w)
		}
	}
}

func TestDeriveTrainingPaceTargetsVO2MaxConservativeAndFloor(t *testing.T) {
	vT := 1000.0 / 255.0

	t.Run("conservative Range.Low=4.00 fails 1.03*vT floor", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Dimensions.Speed = Dimension{Status: "estimated", Basis: "speed_test_shape_prior", SpeedMPS: ptr(4.40), Range: &Range{Low: 4.00, High: 4.50}}
		res := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res.Target(TrainingPaceKeyVO2Max180); ok {
			t.Fatalf("expected no vo2max_180s for Range.Low=4.00: %+v", res)
		}
		if _, ok := res.Target(TrainingPaceKeyVO2Max240); ok {
			t.Fatalf("expected no vo2max_240s for Range.Low=4.00: %+v", res)
		}
		if _, ok := res.Target(TrainingPaceKeyThreshold); !ok {
			t.Fatalf("expected threshold target still available: %+v", res)
		}
	})

	t.Run("exact 1.03*vT rejected; slightly above allowed", func(t *testing.T) {
		// Solve V6 such that Curve{VT, V6}.Speed(600) == 1.03 * vT.
		z := math.Log(600.0/360.0) / math.Log(TT/360.0)
		v6Exact := math.Exp((math.Log(1.03*vT) - z*math.Log(vT)) / (1 - z))

		st := sampleEstablishedState("2026-05-01")
		st.Dimensions.Speed = Dimension{Status: "estimated", Basis: "speed_test_shape_prior", SpeedMPS: ptr(4.40), Range: &Range{Low: v6Exact, High: 4.50}}
		// Make sure Speed(600) is <= 1.03*vT (nudge down by 1 ULP if float rounding pushed above).
		if (Curve{VT: vT, V6: v6Exact, BL: BL0}).Speed(600) > 1.03*vT {
			v6Exact = math.Nextafter(v6Exact, 0)
			st.Dimensions.Speed.Range.Low = v6Exact
		}
		res := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res.Target(TrainingPaceKeyVO2Max180); ok {
			t.Fatalf("exact 1.03*vT must be rejected")
		}

		st.Dimensions.Speed.Range.Low = v6Exact * 1.001
		res2 := DeriveTrainingPaceTargets(st, "2026-05-01")
		if got, ok := res2.Target(TrainingPaceKeyVO2Max180); !ok || got.Support != "estimated" {
			t.Fatalf("slightly above 1.03*vT must be emitted as estimated: %+v", res2)
		}
	})

	t.Run("prior-only or lower_bound_only v6 never emits vo2max", func(t *testing.T) {
		for _, dim := range []Dimension{
			{Status: "insufficient_evidence", Basis: "speed_shape_prior"},
			{Status: "lower_bound_only", Basis: "speed_shape_prior", LowerBound: ptr(4.5)},
			{Status: "estimated", Basis: "speed_shape_prior", Range: &Range{Low: 4.4, High: 4.6}},
		} {
			st := sampleEstablishedState("2026-05-01")
			st.Dimensions.Speed = dim
			res := DeriveTrainingPaceTargets(st, "2026-05-01")
			if _, ok := res.Target(TrainingPaceKeyVO2Max180); ok {
				t.Fatalf("dim=%+v unexpectedly emitted vo2max", dim)
			}
		}
	})
}

func TestDeriveTrainingPaceTargetsEasyFloorAndCrossDayExpiry(t *testing.T) {
	vT := 1000.0 / 255.0

	t.Run("easy exact 0.76*vT allowed; below rejected", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Params.A = ptr(0.76 * vT)
		res := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res.Target(TrainingPaceKeyEasy); !ok {
			t.Fatalf("exact 0.76*vT must be allowed: %+v", res)
		}
		if _, ok := res.Target(TrainingPaceKeyLong); !ok {
			t.Fatalf("exact 0.76*vT must be allowed for long: %+v", res)
		}
		st.Params.A = ptr(0.759 * vT)
		res2 := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res2.Target(TrainingPaceKeyEasy); ok {
			t.Fatalf("below 0.76*vT must be rejected")
		}
		if _, ok := res2.Target(TrainingPaceKeyLong); ok {
			t.Fatalf("below 0.76*vT must be rejected for long")
		}
	})

	t.Run("preliminary allows easy and long only", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Status = "preliminary"
		st.Dimensions.Threshold = Dimension{Status: "estimated", Basis: "hrr_prior", SpeedMPS: st.Params.VT}
		res := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res.Target(TrainingPaceKeyEasy); !ok {
			t.Fatalf("preliminary must emit easy: %+v", res)
		}
		if _, ok := res.Target(TrainingPaceKeyLong); !ok {
			t.Fatalf("preliminary must emit long: %+v", res)
		}
		if _, ok := res.Target(TrainingPaceKeyTempo); ok {
			t.Fatalf("preliminary must not emit tempo")
		}
		if _, ok := res.Target(TrainingPaceKeyThreshold); ok {
			t.Fatalf("preliminary must not emit threshold")
		}
	})

	t.Run("missing daily HR evidence blocks easy and long", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Evidence = []EvidenceRef{
			{WorkoutID: "w-tt", Day: "2026-05-01", Type: "threshold_test", Dimension: "threshold", Weight: 2.0, Value: vT, Duration: 1800, UsedForFit: true},
		}
		res := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := res.Target(TrainingPaceKeyEasy); ok {
			t.Fatalf("missing daily HR evidence must block easy")
		}
	})

	t.Run("cross-day expiry of unique short test blocks vo2max while daily stays fresh", func(t *testing.T) {
		// Published 2026-05-01; unique speed test on 2026-02-01 (age 89 on May 1, age 90 on May 2 -> expired!).
		st := sampleEstablishedState("2026-05-01")
		st.Dimensions.Speed = Dimension{Status: "estimated", Basis: "speed_test_shape_prior", SpeedMPS: ptr(4.40), Range: &Range{Low: 4.30, High: 4.50}}
		st.Evidence = []EvidenceRef{
			{WorkoutID: "w-hr", Day: "2026-05-01", Type: "hr_normalized", Dimension: "endurance", Weight: 1.0, Value: 3.25, Duration: 2400},
			{WorkoutID: "w-tt", Day: "2026-04-20", Type: "threshold_test", Dimension: "threshold", Weight: 2.0, Value: vT, Duration: 1800, UsedForFit: true},
			{WorkoutID: "w-s", Day: "2026-02-01", Type: "speed_test", Dimension: "speed", Weight: 1.5, Value: 4.40, Duration: 360, UsedForFit: true},
		}
		sameDay := DeriveTrainingPaceTargets(st, "2026-05-01")
		if _, ok := sameDay.Target(TrainingPaceKeyVO2Max180); !ok {
			t.Fatalf("expected vo2max valid on pub day: %+v", sameDay)
		}
		nextDay := DeriveTrainingPaceTargets(st, "2026-05-02")
		if _, ok := nextDay.Target(TrainingPaceKeyVO2Max180); ok {
			t.Fatalf("expired unique short test must not emit vo2max on next day: %+v", nextDay)
		}
		if _, ok := nextDay.Target(TrainingPaceKeyThreshold); !ok {
			t.Fatalf("threshold still valid on next day: %+v", nextDay)
		}
	})

	t.Run("change unconfirmed, stale, conflict block all targets", func(t *testing.T) {
		st := sampleEstablishedState("2026-05-01")
		st.Stability.ChangeUnconfirmed = true
		if res := DeriveTrainingPaceTargets(st, "2026-05-01"); len(res.Targets) != 0 {
			t.Fatalf("changeUnconfirmed got %+v", res)
		}
		st = sampleEstablishedState("2026-05-01")
		// May 30 is 29 days after May 1 -> stale (still within DailyValidUntil June 11).
		if res := DeriveTrainingPaceTargets(st, "2026-05-30"); len(res.Targets) != 0 || res.Freshness != "stale" {
			t.Fatalf("stale got %+v", res)
		}
		st = sampleEstablishedState("2026-05-01")
		st.Status = "conflict"
		if res := DeriveTrainingPaceTargets(st, "2026-05-01"); len(res.Targets) != 0 || res.Status != "conflict" {
			t.Fatalf("conflict got %+v", res)
		}
	})
}

func TestCalculateStateWithThresholdContributors(t *testing.T) {
	// Unrestricted run + dropped restricted faster run + sprint-only run.
	base := SingleResult{
		WorkoutID: "w-base", Day: "2026-05-01", Start: 1, End: 2, KnownAt: 2, Status: "available",
		HR: &HRSingle{A: 3.10, Quality: 1, NetSeconds: 1800, ConditionWeight: 1, Mode: "adjusted"},
	}
	restrictedFaster := SingleResult{
		WorkoutID: "w-indoor", Day: "2026-05-01", Start: 3, End: 4, KnownAt: 4, Status: "available", Indoor: true,
		HR: &HRSingle{A: 3.80, Quality: 1, NetSeconds: 1800, ConditionWeight: 1, Mode: "adjusted"},
	}
	sprintOnly := SingleResult{
		WorkoutID: "w-sprint", Day: "2026-05-01", Start: 5, End: 6, KnownAt: 6, Status: "available",
		SprintTest: ptr(5.5),
	}
	st, contrib := CalculateStateWithThresholdContributors(StateInput{
		DatasetID: "d", Date: "2026-05-01", AsOf: 10, View: "revised",
		Observations: []SingleResult{base, restrictedFaster, sprintOnly},
	})
	if st.Status != "initial" || !contrib["w-base"] {
		t.Fatalf("expected w-base contributor, status=%s contrib=%+v", st.Status, contrib)
	}
	if contrib["w-indoor"] {
		t.Fatalf("dropped restricted run must not be marked contributor: %+v", contrib)
	}
	if contrib["w-sprint"] {
		t.Fatalf("sprint-only run must not be marked threshold contributor: %+v", contrib)
	}
}

func TestTrainingPaceReuseChecksOnlyRacesUsedForFit(t *testing.T) {
	published := "2026-10-25"
	d, err := time.Parse(time.DateOnly, published)
	if err != nil {
		t.Fatal(err)
	}
	old := raceObs("qualified", d.AddDate(0, 0, 1-DefaultPolicy().RaceWindow).Format(time.DateOnly), 7000, 1800)
	hot := raceObs("restricted", "2026-10-24", 10000, 1800)
	hot.NoUpgrade = true
	input := StateInput{Date: published, View: "revised", Observations: append(easyHistory(25, 3, 145), old, hot)}
	state := CalculateState(input)
	today := DeriveTrainingPaceTargets(state, published)
	if _, ok := today.Target(TrainingPaceKeyThreshold); !ok {
		t.Fatalf("expected a target on publication day: %v", today.ReasonCodes)
	}
	tomorrow := DeriveTrainingPaceTargets(state, "2026-10-26")
	if _, ok := tomorrow.Target(TrainingPaceKeyThreshold); ok {
		t.Fatal("a recent race excluded by the fit kept the expired threshold alive")
	}
}
