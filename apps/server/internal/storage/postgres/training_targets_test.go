package postgres

import (
	"strings"
	"testing"

	rf "rai/server/internal/runfitness"
	"rai/server/internal/training"
)

// The adapter's prediction signals reach the v4 goal assessment unchanged:
// a 10K prediction of 2750 s against a 2700 s target is on track, and an
// ineligible prediction leaves the assessment unknown.
func TestTrainingPaceSignalsReachGoalAssessment(t *testing.T) {
	secs := 2750.0
	state := func(eligible bool) rf.State {
		return rf.State{Predictions: []rf.Prediction{{Distance: "10k", DistanceM: 10000, Status: "available", Support: "direct", Seconds: &secs, TargetEligible: eligible}}}
	}
	signals := trainingPaceSignals(state(true))
	if len(signals) != 1 || signals[0].Name != "predict_10k" || strings.HasPrefix(signals[0].Name, "pace_") {
		t.Fatalf("signals %+v", signals)
	}
	coach := training.V3Parameters()
	in := training.Context{PlanID: "00000000-0000-4000-8000-000000000001", Timezone: "Asia/Shanghai", AsOf: "2026-11-16", ConfigRevision: 1,
		Config: training.Config{Version: training.ConfigVersionV2, StartDate: "2026-11-16", AvailableDays: []int{2, 3, 4, 6, 7}, LongRunDay: 7,
			Goal: training.Goal{Type: "running", Date: "2027-01-17", DistanceM: 10000, TargetTimeS: training.Ptr(2700)}},
		Coach: &coach, Signals: signals, Feedback: []training.Feedback{}, ObservedModelBinding: &training.ModelBinding{Adapter: "schema4-v1"}}
	b, err := training.Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	if b.GoalStatus == nil || b.GoalStatus.Assessment != "on_track" {
		t.Fatalf("goal %+v", b.GoalStatus)
	}
	in.Signals = trainingPaceSignals(state(false))
	if b, err = training.Generate(in); err != nil || b.GoalStatus.Assessment != "unknown" {
		t.Fatalf("ineligible prediction %+v %v", b.GoalStatus, err)
	}
}
