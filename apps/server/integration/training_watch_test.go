//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rai/server/internal/httpapi"
	"rai/server/internal/syncing"
	"rai/server/internal/training"
)

// The Apple Watch projection is added on the way out of current-plan routes
// only; stored versions and history/audit reads stay unchanged.
func TestTrainingWatchWorkoutOnCurrentPlanRoutesOnPostgres(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	var zone string
	if err := f.s.Pool.QueryRow(ctx, `SELECT timezone FROM datasets WHERE id=$1`, f.p.DatasetID).Scan(&zone); err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation(zone)
	now := time.Now().In(loc)
	cfg := training.Config{Version: training.ConfigVersionV2, StartDate: mondayOf(now).Format(time.DateOnly), AvailableDays: []int{1, 2, 3, 4, 5, 6, 7}, LongRunDay: 7, BaselineWeeklyS: training.Ptr(12000)}
	planID := syncing.NewID()
	if _, err := f.s.CreateTrainingPlan(ctx, f.p, training.CreateRequest{CommandID: syncing.NewID(), PlanID: planID, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if processTrainingJobs(t, f, now) == 0 {
		t.Fatal("no training job")
	}

	runtimeAPI, _, _ := runtimeRoles(t, f)
	api := httpapi.New(runtimeAPI, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	call := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		api.ServeHTTP(res, req)
		return res.Code, res.Body.String()
	}
	check := func(name string, eff *training.Effective) map[string]string {
		t.Helper()
		if eff == nil || len(eff.Sessions) == 0 {
			t.Fatalf("%s: no effective", name)
		}
		ids := map[string]string{}
		for _, s := range eff.Sessions {
			want := s.Status == "scheduled" && s.Type != "REST" && s.Outcome != "done" && s.Outcome != "missed" && s.Date >= eff.AsOf
			if (s.WatchWorkout != nil) != want {
				t.Fatalf("%s: session %s %s %s %s watchWorkout=%v", name, s.Date, s.Type, s.Status, s.Outcome, s.WatchWorkout != nil)
			}
			if s.WatchWorkout != nil {
				if s.WatchWorkout.PlanID == "" || len(s.WatchWorkout.Blocks) == 0 || s.WatchWorkout.Completion == nil {
					t.Fatalf("%s: incomplete projection %+v", name, s.WatchWorkout)
				}
				ids[s.ID] = s.WatchWorkout.PlanID
			}
		}
		if len(ids) == 0 {
			t.Fatalf("%s: no session carries watchWorkout", name)
		}
		return ids
	}

	code, body := call("GET", "/v2/training/plans/current", "")
	var plan training.Plan
	if code != 200 || json.Unmarshal([]byte(body), &plan) != nil {
		t.Fatalf("current %d %s", code, body)
	}
	current := check("current", plan.Effective)

	code, body = call("GET", "/v2/training/plans/"+planID+"/effective", "")
	var eff training.Effective
	if code != 200 || json.Unmarshal([]byte(body), &eff) != nil {
		t.Fatalf("effective %d %s", code, body)
	}
	if ids := check("effective", &eff); len(ids) != len(current) {
		t.Fatal("effective and current projections differ")
	}

	// An override that does not touch the prescription returns a decorated
	// Effective and keeps every watch plan ID.
	var target training.Session
	for _, s := range eff.Sessions {
		if s.WatchWorkout != nil && s.Date > eff.AsOf {
			target = s
			break
		}
	}
	if target.ID == "" {
		t.Fatal("no future session with a projection")
	}
	req, _ := json.Marshal(map[string]any{"commandID": syncing.NewID(), "expectedOverrideRevision": plan.OverrideRevision, "overrideID": syncing.NewID(),
		"sessionID": target.ID, "operation": "edit", "path": "notes", "value": "synthetic"})
	code, body = call("POST", "/v2/training/plans/"+planID+"/overrides", string(req))
	var edited training.Effective
	if code != 200 || json.Unmarshal([]byte(body), &edited) != nil {
		t.Fatalf("override %d %s", code, body)
	}
	for id, pid := range check("override", &edited) {
		if current[id] != pid {
			t.Fatalf("notes edit changed watch plan ID of %s", id)
		}
	}
	// A prescription edit changes that session's plan ID only.
	req, _ = json.Marshal(map[string]any{"commandID": syncing.NewID(), "expectedOverrideRevision": edited.OverrideRevision, "overrideID": syncing.NewID(),
		"sessionID": target.ID, "operation": "edit", "path": "durationS", "value": target.DurationS + 300})
	code, body = call("POST", "/v2/training/plans/"+planID+"/overrides", string(req))
	if code != 200 || json.Unmarshal([]byte(body), &edited) != nil {
		t.Fatalf("duration override %d %s", code, body)
	}
	for id, pid := range check("duration override", &edited) {
		if (current[id] != pid) != (id == target.ID) {
			t.Fatalf("duration edit: plan ID of %s changed=%v", id, current[id] != pid)
		}
	}

	// Version, audit and history reads and the stored rows carry no projection.
	for _, path := range []string{
		"/v2/training/plans/" + planID + "/effective/" + eff.ID,
		"/v2/training/plans/" + planID + "/effective/" + eff.ID + "/audit",
		"/v2/training/plans/" + planID + "/history/versions",
	} {
		code, body = call("GET", path, "")
		if code != 200 || strings.Contains(body, "watchWorkout") {
			t.Fatalf("%s: %d carries watchWorkout=%v", path, code, strings.Contains(body, "watchWorkout"))
		}
	}
	var stored int
	if err := f.s.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM training_effective_versions WHERE dataset_id=$1 AND effective::text LIKE '%watchWorkout%')
 + (SELECT count(*) FROM training_base_versions WHERE dataset_id=$1 AND base::text LIKE '%watchWorkout%')`, f.p.DatasetID).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stored versions carry watchWorkout: %d %v", stored, err)
	}
}
