package training

import (
	"slices"
	"testing"
)

func paceSession(focus string, steps ...Step) *Session {
	return &Session{Focus: focus, DurationS: 3600, Steps: steps}
}

func TestTargetsV4LegacyPolicyKeepsZoneMidpoints(t *testing.T) {
	s := paceSession("aerobic_base")
	targetsV4(s, "", PaceTargets{"easy": 300}, PaceTargets{"z2": 330.4}, nil, Ptr(190.0), Ptr(50.0))
	if s.PaceSPerKM == nil || *s.PaceSPerKM != 330 {
		t.Fatalf("legacy context must keep the frozen zone midpoint, got %v", s.PaceSPerKM)
	}
	if s.TargetHR == nil {
		t.Fatal("legacy context keeps its HR target")
	}
}

func TestTargetsV4TrainingPacePolicyByFocus(t *testing.T) {
	hrMax, hrRest := Ptr(190.0), Ptr(50.0)
	focus := PaceTargets{"easy": 308.2, "long": 311.4, "tempo": 280.4, "threshold": 260.2, "vo2max_180s": 234.4, "vo2max_240s": 237.4}
	legacy := PaceTargets{"z2": 400, "z3": 380, "z4": 360, "z5": 300}
	race := 275.4

	cases := []struct {
		focus  string
		steps  []Step
		pace   float64 // 0 = no pace
		hr     bool
		reason string
	}{
		{"recovery", nil, 0, true, "pace_target_effort_based"},
		{"aerobic_base", nil, 308, true, ""},
		{"strides", []Step{{Kind: "work", DurationS: 2400}, {Kind: "repeat", DurationS: 20, Repeats: 6, RecoveryS: 60}}, 308, true, ""},
		{"long_aerobic", nil, 311, true, ""},
		{"long_race_pace", nil, 311, true, ""},
		{"tempo", nil, 280, true, ""},
		{"threshold", nil, 260, true, ""},
		{"vo2max", []Step{{Kind: "warmup", DurationS: 600}, {Kind: "repeat", DurationS: 180, Repeats: 5, RecoveryS: 180}, {Kind: "cooldown", DurationS: 600}}, 234, false, ""},
		{"vo2max", []Step{{Kind: "warmup", DurationS: 600}, {Kind: "repeat", DurationS: 240, Repeats: 4, RecoveryS: 240}, {Kind: "cooldown", DurationS: 600}}, 237, false, ""},
		{"vo2max", []Step{{Kind: "repeat", DurationS: 300, Repeats: 4, RecoveryS: 180}}, 0, false, "pace_target_unavailable"},
		{"race_pace", nil, 275, true, ""},
	}
	for _, c := range cases {
		s := paceSession(c.focus, c.steps...)
		targetsV4(s, PaceTargetPolicyV1, focus, legacy, &race, hrMax, hrRest)
		if c.pace == 0 && s.PaceSPerKM != nil {
			t.Fatalf("%s/%v: unexpected pace %v", c.focus, c.steps, *s.PaceSPerKM)
		}
		if c.pace != 0 && (s.PaceSPerKM == nil || *s.PaceSPerKM != c.pace) {
			t.Fatalf("%s/%v: pace %v, want %v", c.focus, c.steps, s.PaceSPerKM, c.pace)
		}
		if (s.TargetHR != nil) != c.hr {
			t.Fatalf("%s: targetHR presence %v, want %v", c.focus, s.TargetHR != nil, c.hr)
		}
		if c.reason != "" && !slices.Contains(s.Reasons, c.reason) {
			t.Fatalf("%s: reasons %v missing %s", c.focus, s.Reasons, c.reason)
		}
		if slices.Contains(s.Reasons, "pace_zone_unavailable_hr_only") {
			t.Fatalf("%s: new policy must not emit the legacy reason", c.focus)
		}
	}
}

func TestTargetsV4TrainingPaceFallbacks(t *testing.T) {
	legacy := PaceTargets{"z2": 400, "z3": 380, "z4": 360, "z5": 300}
	for _, focus := range []string{"aerobic_base", "long_aerobic", "tempo", "threshold"} {
		s := paceSession(focus)
		targetsV4(s, PaceTargetPolicyV1, PaceTargets{}, legacy, nil, nil, nil)
		if s.PaceSPerKM != nil || !slices.Contains(s.Reasons, "pace_target_unavailable") {
			t.Fatalf("%s: zero candidates must not fall back to legacy midpoints: pace=%v reasons=%v", focus, s.PaceSPerKM, s.Reasons)
		}
		if s.DurationS != 3600 || s.DistanceM != 0 {
			t.Fatalf("%s: duration path must stay intact", focus)
		}
	}
	// Unknown non-empty policy disables automatic paces entirely.
	s := paceSession("aerobic_base")
	targetsV4(s, "training-pace/9", PaceTargets{"easy": 300}, legacy, nil, nil, nil)
	if s.PaceSPerKM != nil || !slices.Contains(s.Reasons, "pace_target_unavailable") {
		t.Fatalf("unknown policy must disable focus paces: %v %v", s.PaceSPerKM, s.Reasons)
	}
	// Out-of-range candidates are missing values.
	s = paceSession("tempo")
	targetsV4(s, PaceTargetPolicyV1, PaceTargets{"tempo": 1800.6}, nil, nil, nil, nil)
	if s.PaceSPerKM != nil {
		t.Fatalf("rounded value above 1800 must be dropped, got %v", *s.PaceSPerKM)
	}
	// long_race_pace keeps its main-segment hint wording either way.
	s = paceSession("long_race_pace")
	targetsV4(s, PaceTargetPolicyV1, PaceTargets{}, nil, nil, nil, nil)
	if s.PaceSPerKM != nil || s.Notes == "" || !slices.Contains(s.Reasons, "pace_target_unavailable") {
		t.Fatalf("long_race_pace without any number: pace=%v notes=%q reasons=%v", s.PaceSPerKM, s.Notes, s.Reasons)
	}
	race := 275.0
	s = paceSession("long_race_pace")
	targetsV4(s, PaceTargetPolicyV1, PaceTargets{}, nil, &race, nil, nil)
	if s.PaceSPerKM != nil || s.Notes != "中段主训练按比赛配速 4:35/公里，其余轻松跑。" {
		t.Fatalf("race pace only belongs in the main-segment hint: pace=%v notes=%q", s.PaceSPerKM, s.Notes)
	}
}

func TestParseSignalsSeparatesLegacyAndFocusPaces(t *testing.T) {
	v := func(x float64) *float64 { return &x }
	sigs := []Signal{
		{Name: "pace_z2", Algorithm: PaceAlgorithm, Version: "v1", Quality: "complete", Value: v(330)},
		{Name: "pace_target_easy", Algorithm: PaceAlgorithm, Version: "v1", Quality: "complete", Value: v(308)},
		{Name: "predict_10k", Algorithm: PaceAlgorithm, Version: "v1", Quality: "complete", Value: v(2700)},
	}
	bind := &ModelBinding{Adapter: "schema4-v1"}
	for _, c := range []struct {
		policy      string
		legacy, foc int
	}{{"", 1, 0}, {PaceTargetPolicyV1, 0, 1}, {"training-pace/9", 0, 0}} {
		g := &v4{in: Context{Signals: sigs, ObservedModelBinding: bind, PaceTargetPolicy: c.policy}}
		g.parseSignals()
		if len(g.sig.paces) != c.legacy || len(g.sig.focusPaces) != c.foc || g.sig.predictions["10k"] != 2700 {
			t.Fatalf("policy %q: legacy=%v focus=%v predictions=%v", c.policy, g.sig.paces, g.sig.focusPaces, g.sig.predictions)
		}
	}
}
