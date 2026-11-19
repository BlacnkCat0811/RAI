//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	"rai/server/internal/training"
)

// The v3 HR reference read by the training adapter reaches the v4 generator:
// a legacy manual setting, an automatic resting baseline and a missing resting
// value, each through the real LoadTraining → Generate path.
func TestTrainingTargetsUseHRReferenceV3(t *testing.T) {
	for _, c := range []struct {
		name     string
		opts     stackDayOptions
		restMode string // "" when no resting signal is expected
	}{
		{"manual", stackDayOptions{}, "manual"},
		{"automatic_baseline", stackDayOptions{maxOnly: true, dailyRHRDays: 10}, "baseline"},
		{"automatic_without_facts", stackDayOptions{maxOnly: true}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			today, _ := runStackDay(t, f, nil, c.opts)
			now := datasetNow(t, f)
			if now.Format(time.DateOnly) != today.Format(time.DateOnly) {
				t.Skip("dataset day rolled over during setup")
			}
			hash, err := modelmanifest.CurrentHash()
			if err != nil {
				t.Fatal(err)
			}
			setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
			planID := syncing.NewID()
			if _, err := f.s.CreateTrainingPlan(ctx, f.p, training.CreateRequest{CommandID: syncing.NewID(), PlanID: planID, Config: training.Config{
				Version: training.ConfigVersionV2, StartDate: mondayOf(now).Format(time.DateOnly), AvailableDays: []int{2, 4, 6, 7}, LongRunDay: 7, BaselineWeeklyS: training.Ptr(9000)}}); err != nil {
				t.Fatal(err)
			}
			in, err := f.s.LoadTraining(ctx, analysis.Lease{DatasetID: f.p.DatasetID, ScopeKey: "plan:" + planID}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if in.Context.ObservedModelBinding == nil || in.Context.ObservedModelBinding.Adapter != "schema4-v1" {
				t.Fatalf("binding %+v", in.Context.ObservedModelBinding)
			}
			// The current stack enables training-pace/1: the frozen context names
			// the policy and its source verdict even with zero pace signals, and
			// never carries legacy six-zone midpoints.
			if in.Context.PaceTargetPolicy != training.PaceTargetPolicyV1 || in.Context.PaceTargetPolicyHash == "" ||
				in.Context.PaceTargetSource == nil || in.Context.PaceTargetSource.EvaluationDate != in.Context.AsOf {
				t.Fatalf("pace target policy not frozen: %q %+v", in.Context.PaceTargetPolicy, in.Context.PaceTargetSource)
			}
			for _, s := range in.Context.Signals {
				if len(s.Name) > 6 && s.Name[:6] == "pace_z" {
					t.Fatalf("legacy zone midpoint leaked into training-pace/1 context: %s", s.Name)
				}
			}
			t.Logf("pace target source %+v", *in.Context.PaceTargetSource)
			got := map[string]training.Signal{}
			for _, s := range in.Context.Signals {
				if s.Algorithm == "hr_reference" {
					got[s.Name] = s
				}
			}
			max, ok := got["hr_max"]
			if !ok || max.Version != "v3" || *max.Value != 190 || max.Quality != "estimated" {
				t.Fatalf("hr_max %+v", max)
			}
			rest, hasRest := got["hr_rest"]
			switch {
			case c.restMode == "" && hasRest:
				t.Fatalf("unexpected hr_rest %+v", rest)
			case c.restMode == "manual" && (!hasRest || *rest.Value != 50 || rest.Mode != "manual" || rest.Quality != "estimated"):
				t.Fatalf("manual hr_rest %+v", rest)
			case c.restMode == "baseline" && (!hasRest || rest.Mode[:8] != "baseline" || *rest.Value < 48 || *rest.Value > 52):
				t.Fatalf("baseline hr_rest %+v", rest)
			}
			b, err := training.Generate(in.Context)
			if err != nil {
				t.Fatal(err)
			}
			withHR := 0
			for _, s := range b.Sessions {
				if s.TargetHR != nil {
					withHR++
				}
			}
			if c.restMode == "" && withHR != 0 {
				t.Fatalf("%d sessions got an HR target without a resting HR", withHR)
			}
			if c.restMode != "" && withHR == 0 {
				t.Fatal("valid HR reference produced no HR target")
			}
		})
	}
}
