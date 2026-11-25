package athletemodel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	rd "rai/server/internal/readiness"
	rc "rai/server/internal/recovery"
	rf "rai/server/internal/runfitness"
	sr "rai/server/internal/sessionrecovery"
	tl "rai/server/internal/trainingload"
	wf "rai/server/internal/workoutfeatures"
)

func syntheticFitness(date string, n int) rf.State {
	ref := &rf.Reference{MaxHR: 190, RestHR: 50, MaxBasis: "measured", RestBasis: "user", Hash: "synthetic"}
	var obs []rf.SingleResult
	start, _ := time.Parse(time.DateOnly, "2026-10-01")
	for i := 0; i < n; i++ {
		d := start.AddDate(0, 0, i)
		f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: new(bool), TemperatureC: number(15), Humidity: number(.5), RunningSeconds: 1800}
		for k := 0; k < 9; k++ {
			f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: int64(120+k*180) * 1e6, End: int64(300+k*180) * 1e6, Seconds: 180, RunningAt: float64(120 + k*180),
				Speed: 3, FlatSpeed: number(3), Grade: number(0), MaxAbsGrade: number(0), HR: 145, SpeedCV: .02, MinSpeed: 2.9, Coverage: 1, GradeSupport: 1, SpeedEpoch: "w", HREpoch: "w"})
		}
		obs = append(obs, rf.Single(rf.SingleInput{WorkoutID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), Day: d.Format(time.DateOnly), Start: d.Add(7 * time.Hour).UnixMicro(), End: d.Add(8 * time.Hour).UnixMicro(), Features: f, Reference: ref}))
	}
	return rf.CalculateState(rf.StateInput{DatasetID: "synthetic", Date: date, Observations: obs})
}

func TestRunningFitnessSharedContract(t *testing.T) {
	s := NewSnapshotV4(1794369600000000, 1, "Asia/Shanghai", "2026-11-11", Assignment{Channel: "active", StackID: "synthetic-v4", Version: 1})
	at := s.AsOf
	score := 70.
	evidence := at - 24*sr.Hour
	recovery := rc.V3Result{V2Result: rc.V2Result{Result: rc.Result{ModelVersion: rc.ModelV3, Schema: rc.SchemaV3, Status: "available", Quality: "estimated", Score: &score, BaselineState: "established", Confidence: .3, AsOf: at}}, Mode: "estimated", BaselineNights: 28, TrendNights: 6, EvidenceAt: &evidence, ValidBefore: at + 12*sr.Hour, MissingComponents: []string{"hrv"}, Components: map[string]rc.V3Component{"hrv": {State: "missing_after_sync", Trend: number(50), TrendNights: 6, BaselineNights: 28, EvidenceAt: &evidence, Source: "synthetic-watch"}}}
	s.PhysiologicalRecovery = ProjectRecoveryV3(recovery, at, at)
	s.TrainingReadiness = ProjectReadinessV4(rd.V4Result{Result: rd.Result{ModelVersion: rd.ModelV4, Schema: rd.SchemaV4, AsOf: at, Status: "available", Quality: "estimated", Score: &score, ValidBefore: at + 12*sr.Hour}, Mode: "estimated", PhysiologicalCap: &score, SessionCap: number(80), Range: &rd.ScoreRange{Low: 70, High: 72}, EvidenceAt: &evidence, WeeklyCap: number(100)}, at, at)
	session := ProjectSessionRecovery(sr.Result{Schema: sr.Schema, AsOf: at, Status: "available", Mode: "estimated", RemainingHours: number(20), Range: &sr.Range{Low: 18, High: 20}, Scope: "recorded_running_next_hard_session", ValidBefore: at + 12*sr.Hour}, at, at)
	s.SessionRecovery = &session
	focus := ProjectFocus(tl.FocusResult{AsOf: at, Windows: []tl.FocusWindow{{WindowDays: 7, Buckets: tl.Buckets{Low: 100, High: 30, Unclassified: 20}, UnknownWorkouts: 1, ClassifiedCoverage: number(130. / 150), Denominator: "known_load", Method: "hrr_proxy"}}}, at, at)
	s.LoadFocus = &focus
	fitness := ProjectRunningFitness(syntheticFitness("2026-10-25", 25), "synthetic-publication", at, at)
	s.RunningFitness = &fitness
	b, e := json.MarshalIndent(s, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	b = append(b, '\n')
	for _, path := range []string{"../../../../contracts/fixtures/running-fitness-v4.json", "../../../../ios/RAI/Tests/ProductCoreTests/Fixtures/RunningFitnessV4.json"} {
		if os.Getenv("RAI_UPDATE_M7_GOLDENS") == "1" {
			if e := os.WriteFile(path, b, 0644); e != nil {
				t.Fatal(e)
			}
		}
		want, e := os.ReadFile(path)
		if e != nil || !bytes.Equal(b, want) {
			t.Fatal("shared v4 fixture differs", e)
		}
	}
	v := s.RunningFitness.Value
	if s.SchemaVersion != Schema4 || s.RunningAbility.Value != nil || v == nil || v.Overall.Score == nil || v.Dimensions.Speed.Rating != nil || len(v.Zones.Zones) != 6 || len(v.Predictions) != 4 {
		t.Fatal("schema4 running fitness contract")
	}
}

func TestSchema4ResponseStateAndLimitedReasons(t *testing.T) {
	s := NewSnapshotV4(1794369600000000, 1, "UTC", "2026-10-03", Assignment{Channel: "active", StackID: "s", Version: 1})
	fitness := ProjectRunningFitness(syntheticFitness("2026-10-03", 3), "p", s.AsOf, s.AsOf)
	s.RunningFitness = &fitness
	focus := ProjectFocus(tl.FocusResult{AsOf: s.AsOf}, s.AsOf, s.AsOf)
	s.LoadFocus = &focus
	SetProjectedResponseState(&s)
	if s.ResponseState != "partial_response" {
		t.Fatalf("schema4 response state %s", s.ResponseState)
	}
	if fitness.Envelope.State != Limited || len(fitness.Envelope.ProductReasonCodes) != 0 || fitness.Envelope.PrimaryReason != "" {
		t.Fatalf("limited fitness reasons %+v", fitness.Envelope.ProductReasonCodes)
	}
}

func TestProjectRecoveryV3ComponentRelativeToBaseline(t *testing.T) {
	const at int64 = 1794369600000000
	base := func(status string, target rc.SleepTargetValue, comps map[string]rc.V3Component) Metric[RecoveryValue] {
		score := 80.
		if status == "expired" || status == "source_conflict" {
			score = 0
		}
		r := rc.V3Result{
			V2Result: rc.V2Result{
				Result:      rc.Result{ModelVersion: rc.ModelV4, Schema: rc.SchemaV4, Status: status, Quality: "complete", Score: &score, BaselineState: "provisional", Confidence: .6, AsOf: at},
				SleepTarget: target,
			},
			Mode:        "complete",
			ValidBefore: at + 12*sr.Hour,
			Components:  comps,
		}
		return ProjectRecoveryV3(r, at, at)
	}

	t.Run("normal_and_exact_deadband_boundaries", func(t *testing.T) {
		m := base("available", rc.SleepTargetValue{Hours: 8.0, Source: "habit_median_28d"}, map[string]rc.V3Component{
			"hrv":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 8, AdverseZ: number(1.0)},
			"rhr":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 13, AdverseZ: number(-0.5)},
			"sleep": {State: "observed", InputBasis: "observed", Used: number(7.5)},
		})
		if m.Value.HRV != (ComponentState{Availability: "observed", RelativeToBaseline: "no_adverse_deviation"}) ||
			m.Value.RHR != (ComponentState{Availability: "observed", RelativeToBaseline: "no_adverse_deviation"}) ||
			m.Value.Sleep != (ComponentState{Availability: "observed", RelativeToBaseline: "no_adverse_deviation"}) {
			t.Fatalf("unexpected normal component states: hrv=%+v rhr=%+v sleep=%+v", m.Value.HRV, m.Value.RHR, m.Value.Sleep)
		}
		wantFacts := []string{"recovery.score", "recovery.hrv.no_adverse_deviation", "recovery.rhr.no_adverse_deviation", "recovery.sleep.no_adverse_deviation"}
		if len(m.Explanation.SupportingFacts) != len(wantFacts) {
			t.Fatalf("unexpected supporting facts: %+v", m.Explanation.SupportingFacts)
		}
		for i, want := range wantFacts {
			if m.Explanation.SupportingFacts[i].Code != want {
				t.Fatalf("supporting fact %d = %q want %q", i, m.Explanation.SupportingFacts[i].Code, want)
			}
		}
	})

	t.Run("adverse_deviations_above_deadband", func(t *testing.T) {
		m := base("available", rc.SleepTargetValue{Hours: 8.0, Source: "typed"}, map[string]rc.V3Component{
			"hrv":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 10, AdverseZ: number(1.01)},
			"rhr":   {State: "historical_mean", InputBasis: "recent_mean", BaselineNights: 10, AdverseZ: number(1.5)},
			"sleep": {State: "observed", InputBasis: "observed", Used: number(7.49)},
		})
		if m.Value.HRV.RelativeToBaseline != "below_baseline" ||
			m.Value.RHR.RelativeToBaseline != "above_baseline" ||
			m.Value.Sleep.RelativeToBaseline != "below_baseline" {
			t.Fatalf("unexpected adverse states: hrv=%+v rhr=%+v sleep=%+v", m.Value.HRV, m.Value.RHR, m.Value.Sleep)
		}
		if m.Explanation.SupportingFacts[1].Code != "recovery.hrv.below_baseline" ||
			m.Explanation.SupportingFacts[2].Code != "recovery.rhr.above_baseline" ||
			m.Explanation.SupportingFacts[3].Code != "recovery.sleep.below_baseline" {
			t.Fatalf("explanation facts did not reflect adverse states: %+v", m.Explanation.SupportingFacts)
		}
	})

	t.Run("bootstrap_defaults_user_entered_and_unavailable_target_stay_unknown", func(t *testing.T) {
		m := base("available", rc.SleepTargetValue{Hours: 8.0, Source: "default_baseline"}, map[string]rc.V3Component{
			"hrv":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 0, AdverseZ: number(0)},
			"rhr":   {State: "user_entered", InputBasis: "user_entered", BaselineNights: 0, AdverseZ: number(0)},
			"sleep": {State: "default_baseline", InputBasis: "default_baseline", Used: number(8.0)},
		})
		if m.Value.HRV.RelativeToBaseline != "unknown" || m.Value.RHR.RelativeToBaseline != "unknown" || m.Value.Sleep.RelativeToBaseline != "unknown" {
			t.Fatalf("bootstrap/default inputs must stay unknown: hrv=%+v rhr=%+v sleep=%+v", m.Value.HRV, m.Value.RHR, m.Value.Sleep)
		}
		unavail := base("available", rc.SleepTargetValue{TargetUnavailable: true}, map[string]rc.V3Component{
			"sleep": {State: "observed", InputBasis: "observed", Used: number(6.0)},
		})
		if unavail.Value.Sleep.RelativeToBaseline != "unknown" {
			t.Fatalf("sleep without target must stay unknown: %+v", unavail.Value.Sleep)
		}
	})

	t.Run("expired_or_conflicted_results_stay_unknown", func(t *testing.T) {
		comps := map[string]rc.V3Component{
			"hrv":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 14, AdverseZ: number(2.0)},
			"rhr":   {State: "observed", InputBasis: "recent_mean", BaselineNights: 14, AdverseZ: number(2.0)},
			"sleep": {State: "observed", InputBasis: "observed", Used: number(5.0)},
		}
		for _, status := range []string{"expired", "source_conflict"} {
			m := base(status, rc.SleepTargetValue{Hours: 8.0, Source: "typed"}, comps)
			if m.Value.HRV.RelativeToBaseline != "unknown" || m.Value.RHR.RelativeToBaseline != "unknown" || m.Value.Sleep.RelativeToBaseline != "unknown" {
				t.Fatalf("status %s must keep unknown: hrv=%+v rhr=%+v sleep=%+v", status, m.Value.HRV, m.Value.RHR, m.Value.Sleep)
			}
		}
		syncPending := base("available", rc.SleepTargetValue{Hours: 8.0, Source: "typed"}, map[string]rc.V3Component{
			"hrv":   {State: "sync_pending", BaselineNights: 14, AdverseZ: number(0)},
			"rhr":   {State: "source_changed", BaselineNights: 14, AdverseZ: number(0)},
			"sleep": {State: "conflict", Used: number(6.0)},
		})
		if syncPending.Value.HRV.RelativeToBaseline != "unknown" || syncPending.Value.RHR.RelativeToBaseline != "unknown" || syncPending.Value.Sleep.RelativeToBaseline != "unknown" {
			t.Fatalf("non-settled component states must stay unknown: hrv=%+v rhr=%+v sleep=%+v", syncPending.Value.HRV, syncPending.Value.RHR, syncPending.Value.Sleep)
		}
	})
}
