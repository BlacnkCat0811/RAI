package athletemodel

import (
	"math"

	rd "rai/server/internal/readiness"
	rc "rai/server/internal/recovery"
	sr "rai/server/internal/sessionrecovery"
	tl "rai/server/internal/trainingload"
)

const (
	recoveryAutonomicAdverseZThreshold = 1.0
	recoverySleepDeficitHoursThreshold = 0.5
)

const Schema3 = "rai.athlete_model/3"
const MappingVersion3 = "rai.product_metric_mapping/3"

func NewSnapshotV3(at, revision int64, tz, date string, a Assignment) AthleteModelSnapshot {
	s := NewSnapshotV2(at, revision, tz, date, a)
	s.SchemaVersion = Schema3
	session := Missing[SessionRecoveryValue]("sessionRecovery", at, "pending")
	s.SessionRecovery = &session
	focus := Missing[LoadFocusValue]("loadFocus", at, "pending")
	s.LoadFocus = &focus
	s.PresentationOrder = []string{"trainingReadiness", "physiologicalRecovery", "sessionRecovery", "trainingLoad", "loadFocus", "runningAbility", "raiVO2Max", "externalVO2Max"}
	return s
}
func stampV3(e *Envelope, mode string, evidence *int64, valid int64) {
	e.MappingVersion = MappingVersion3
	e.Mode = mode
	e.EvidenceAt = evidence
	if valid > 0 {
		e.ValidBefore = &valid
	}
}
func ProjectRecoveryV3(r rc.V3Result, updated, at int64) Metric[RecoveryValue] {
	m := ProjectRecovery(r.Result, updated, at)
	stampV3(&m.Envelope, r.Mode, r.EvidenceAt, r.ValidBefore)
	m.Envelope.Freshness = "fresh"
	if r.Status == "expired" {
		m.Envelope.Freshness = "expired"
	}
	m.Value.Components = r.Components
	m.Value.MissingComponents = r.MissingComponents
	m.Value.BaselineNights = r.BaselineNights
	m.Value.TrendNights = r.TrendNights
	m.Value.SleepRelativeToHabit = &r.SleepTarget.RelativeToHabit
	for name, x := range r.Components {
		c := recoveryV3ComponentState(r, name, x)
		switch name {
		case "hrv":
			m.Value.HRV = c
		case "rhr":
			m.Value.RHR = c
		case "sleep":
			m.Value.Sleep = c
		}
	}
	facts := []Fact{{"recovery.score", r.Score, "score_0_100"}}
	for _, c := range []struct {
		name  string
		state ComponentState
	}{{"hrv", m.Value.HRV}, {"rhr", m.Value.RHR}, {"sleep", m.Value.Sleep}} {
		facts = append(facts, Fact{Code: "recovery." + c.name + "." + c.state.RelativeToBaseline, Unit: ""})
	}
	m.Explanation = BuildMetricExplanation(m.Envelope, facts, []string{"hrv_sdnn_resting_hr_sleep_personal_baseline_proxy", "not_diagnosis", "evidence_support_not_probability"})
	return m
}

func recoveryV3ComponentState(r rc.V3Result, name string, x rc.V3Component) ComponentState {
	c := ComponentState{Availability: x.State, RelativeToBaseline: "unknown"}
	if r.Status == "source_conflict" || r.Status == "expired" {
		return c
	}
	switch x.State {
	case "conflict", "sync_pending", "source_changed", "expired":
		return c
	}
	switch name {
	case "hrv", "rhr":
		if x.InputBasis == "default_baseline" || x.InputBasis == "user_entered" || x.BaselineNights <= 0 || x.AdverseZ == nil {
			return c
		}
		z := *x.AdverseZ
		if math.IsNaN(z) || math.IsInf(z, 0) {
			return c
		}
		if z > recoveryAutonomicAdverseZThreshold {
			if name == "hrv" {
				c.RelativeToBaseline = "below_baseline"
			} else {
				c.RelativeToBaseline = "above_baseline"
			}
		} else {
			c.RelativeToBaseline = "no_adverse_deviation"
		}
	case "sleep":
		if x.InputBasis == "default_baseline" || x.Used == nil || r.SleepTarget.TargetUnavailable || r.SleepTarget.Hours <= 0 {
			return c
		}
		used, target := *x.Used, r.SleepTarget.Hours
		if math.IsNaN(used) || math.IsInf(used, 0) || math.IsNaN(target) || math.IsInf(target, 0) {
			return c
		}
		if target-used > recoverySleepDeficitHoursThreshold {
			c.RelativeToBaseline = "below_baseline"
		} else {
			c.RelativeToBaseline = "no_adverse_deviation"
		}
	}
	return c
}
func ProjectReadinessV4(r rd.V4Result, updated, at int64) Metric[ReadinessValue] {
	m := ProjectReadiness(r.Result, updated, at)
	stampV3(&m.Envelope, r.Mode, r.EvidenceAt, r.ValidBefore)
	m.Value.Range = r.Range
	m.Value.PhysiologicalCap = r.PhysiologicalCap
	m.Value.SessionCap = r.SessionCap
	m.Value.WeeklyCap = r.WeeklyCap
	return m
}
func ProjectSessionRecovery(r sr.Result, updated, at int64) Metric[SessionRecoveryValue] {
	m := Metric[SessionRecoveryValue]{Envelope: NewEnvelopeV2("sessionRecovery", sr.Algorithm+"/v1", sr.Schema, r.Status, r.Mode, "fresh", &r.Confidence, &r.AsOf, &updated, at, r.Reasons, []string{"recorded_running"}), Trend: NoTrend("instant_state_no_long_term_trend"), Explanation: Explanation{Headline: "sessionRecovery.state", SupportingFacts: []Fact{}, Limitations: []string{"recorded_running_next_hard_session", "estimated_not_full_body_recovery"}}}
	stampV3(&m.Envelope, r.Mode, &r.AsOf, r.ValidBefore)
	v := SessionRecoveryValue{RemainingHours: r.RemainingHours, ReadyAfter: r.ReadyAfter, Overflow: r.Overflow, Scope: r.Scope}
	if r.Range != nil {
		v.Range = &rd.ScoreRange{Low: r.Range.Low, High: r.Range.High}
	}
	m.Value = &v
	return m
}
func ProjectFocus(r tl.FocusResult, updated, at int64) Metric[LoadFocusValue] {
	m := Metric[LoadFocusValue]{Envelope: NewEnvelopeV2("loadFocus", tl.FocusAlgorithm+"/v1", tl.FocusSchema, "available", "partial", "fresh", nil, &r.AsOf, &updated, at, []string{"known_load_denominator"}, []string{"recorded_running"}), Value: &LoadFocusValue{Windows: r.Windows}, Trend: NoTrend("descriptive_distribution"), Explanation: Explanation{Headline: "loadFocus.state", SupportingFacts: []Fact{}, Limitations: []string{"hrr_proxy", "anaerobic_proxy", "no_automatic_target"}}}
	stampV3(&m.Envelope, "observed", &r.AsOf, 0)
	return m
}
