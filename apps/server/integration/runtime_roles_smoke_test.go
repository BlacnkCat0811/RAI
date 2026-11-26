//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	"rai/server/internal/httpapi"
	"rai/server/internal/jobs"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	"rai/server/internal/training"

	"github.com/jackc/pgx/v5"
)

// TestRuntimeRolesOnlineContract exercises the online API read/write surface
// and background worker paths under the restricted rai_api and rai_worker roles
// from deploy/postgres/roles.sql. Owner f.s is used only to seed initial state
// and remove test job backoff delays.
func TestRuntimeRolesOnlineContract(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	workoutID := syncing.NewID()
	today, _ := runStackDay(t, f, []stackDayRun{{id: workoutID, day: -2, version: "11.0", hr: steadyHR}}, stackDayOptions{})
	hash, err := modelmanifest.CurrentHash()
	if err != nil {
		t.Fatal(err)
	}
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)

	apiStore, workerStore, _ := runtimeRoles(t, f)
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	api := httpapi.New(apiStore, log)

	call := func(method, path, idempotencyKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}

	// 1. Core read endpoints under rai_api.
	day := today.Format(time.DateOnly)
	fromUs := today.AddDate(0, 0, -7).UnixMicro()
	toUs := today.AddDate(0, 0, 1).UnixMicro()
	for _, path := range []string{
		"/ready",
		"/v2/handshake",
		"/v2/analysis/parameters",
		"/v2/analysis/vo2max-sources",
		"/v2/analysis/athlete?schemaVersion=rai.athlete_model/4",
		"/v2/analysis/athlete/diagnostics",
		"/v2/analysis/running-fitness/current",
		"/v2/analysis/running-fitness/history?from=" + day + "&to=" + day,
		"/v2/analysis/running-fitness/tests",
		"/v2/analysis/running-fitness/test-guide",
		"/v2/workouts",
		"/v2/workouts/" + workoutID + "/detail",
		"/v2/workouts/" + workoutID + "/test-suggestion",
		fmt.Sprintf("/v2/workouts/running-statistics?fromUs=%d&toUs=%d", fromUs, toUs),
		"/v2/sync/daily-facts/coverage",
		"/v2/sync/vo2max-facts/coverage",
	} {
		if rec := call("GET", path, "", ""); rec.Code != 200 {
			t.Fatalf("GET %s under rai_api: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// 2. Typed model inputs: commit, idempotent retry, conflict mapping and revocation under rai_api.
	now := time.Now().UTC().Truncate(time.Second)
	mustCommitAndReplay := func(label string, req modelinput.Request) modelinput.Receipt {
		t.Helper()
		first, err := apiStore.CommitModelInput(ctx, f.p, req)
		if err != nil {
			t.Fatalf("commit %s under rai_api: %v", label, err)
		}
		replay, err := apiStore.CommitModelInput(ctx, f.p, req)
		if err != nil {
			t.Fatalf("replay %s under rai_api: %v", label, err)
		}
		a, _ := json.Marshal(first)
		b, _ := json.Marshal(replay)
		if string(a) != string(b) {
			t.Fatalf("replay %s receipt drift: %s vs %s", label, a, b)
		}
		return first
	}

	hrReq := modelinput.Request{
		ID:            syncing.NewID(),
		SchemaVersion: modelinput.SchemaHRReferenceV3,
		Kind:          "hr_reference",
		SubjectKey:    "athlete",
		EffectiveFrom: now.Format(time.RFC3339),
		Provenance:    "synthetic_runtime_role",
		Payload: modelinput.Payload{
			"restingHR": map[string]any{"mode": "automatic", "manualValue": nil},
		},
	}
	mustCommitAndReplay("hr_reference/3", hrReq)
	hrConflict := hrReq
	hrConflict.Payload = modelinput.Payload{"maxHR": map[string]any{"value": 192.0, "basis": "user_setting", "method": "user_entered", "unit": "bpm"}}
	if _, err := apiStore.CommitModelInput(ctx, f.p, hrConflict); !errors.Is(err, modelinput.ErrConflict) {
		t.Fatalf("hr_reference/3 conflict under rai_api: got %v want ErrConflict", err)
	}
	if _, err := apiStore.RevokeModelInput(ctx, f.p, hrReq.ID, "synthetic cleanup"); err != nil {
		t.Fatalf("revoke hr_reference/3 under rai_api: %v", err)
	}

	sleepReq := modelinput.Request{
		ID:            syncing.NewID(),
		Kind:          "sleep_target",
		SubjectKey:    "athlete",
		EffectiveFrom: now.Format(time.RFC3339),
		Provenance:    "synthetic_runtime_role",
		Payload:       modelinput.Payload{"hours": 7.5},
	}
	mustCommitAndReplay("sleep_target", sleepReq)
	if _, err := apiStore.RevokeModelInput(ctx, f.p, sleepReq.ID, "synthetic cleanup"); err != nil {
		t.Fatalf("revoke sleep_target under rai_api: %v", err)
	}

	vo2SelReq := modelinput.Request{
		ID:            syncing.NewID(),
		Kind:          "vo2max_source_selection",
		SubjectKey:    "athlete",
		EffectiveFrom: now.Format(time.RFC3339),
		Provenance:    "synthetic_runtime_role",
		Payload:       modelinput.Payload{"sourceEpoch": "sha256:" + strings.Repeat("a", 64), "revoked": false},
	}
	mustCommitAndReplay("vo2max_source_selection", vo2SelReq)
	if _, err := apiStore.RevokeModelInput(ctx, f.p, vo2SelReq.ID, "synthetic cleanup"); err != nil {
		t.Fatalf("revoke vo2max_source_selection under rai_api: %v", err)
	}

	trimpReceipt := mustCommitAndReplay("trimp_parameters", modelinput.Request{
		ID:            syncing.NewID(),
		Kind:          "trimp_parameters",
		SubjectKey:    "athlete",
		EffectiveFrom: now.Format(time.RFC3339),
		Provenance:    "synthetic_runtime_role",
		Payload:       modelinput.Payload{"restingHR": 50.0, "maxHR": 190.0, "coefficientA": 0.64, "coefficientB": 1.92},
	})
	if trimpReceipt.ParameterVersion == nil {
		t.Fatal("trimp_parameters under rai_api returned nil parameterVersion")
	}

	effortReq := modelinput.Request{
		ID:            syncing.NewID(),
		Kind:          "workout_effort",
		SubjectKey:    "athlete",
		EffectiveFrom: now.Format(time.RFC3339),
		Provenance:    "synthetic_runtime_role",
		Payload:       modelinput.Payload{"workoutID": workoutID, "mode": "race", "userConfirmed": true},
	}
	mustCommitAndReplay("workout_effort", effortReq)
	if _, err := apiStore.RevokeModelInput(ctx, f.p, effortReq.ID, "synthetic cleanup"); err != nil {
		t.Fatalf("revoke workout_effort under rai_api: %v", err)
	}

	// 3. Running-fitness reanalysis start and status under rai_api (schema 57 grants).
	reanalysisBody := `{"from":"` + today.AddDate(0, 0, -2).Format(time.DateOnly) + `","to":"` + day + `","view":"revised","referencePolicy":"current_effective","algorithmVersion":"v1"}`
	reanalysisRec := call("POST", "/v2/analysis/running-fitness/reanalyses", "runtime-role-smoke-1", reanalysisBody)
	var op am.ReanalysisOperation
	if reanalysisRec.Code != 202 || json.Unmarshal(reanalysisRec.Body.Bytes(), &op) != nil || op.ID == "" {
		t.Fatalf("POST running-fitness reanalysis under rai_api: status=%d body=%s", reanalysisRec.Code, reanalysisRec.Body.String())
	}
	if rec := call("GET", "/v2/analysis/running-fitness/reanalyses/"+op.ID, "", ""); rec.Code != 200 {
		t.Fatalf("GET running-fitness reanalysis under rai_api: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Daily-health and external VO2 uploads under rai_api.
	dailyRaw, _ := dailyPage(t, f, syncing.NewID(), 1, nil, today.AddDate(0, 0, -2).UnixMicro(), 2, []string{})
	lease, err := apiStore.AcquireUpload(ctx, f.p)
	if err != nil {
		t.Fatalf("acquire upload for daily under rai_api: %v", err)
	}
	if _, err := apiStore.CommitDaily(ctx, f.p, dailyRaw, lease); err != nil {
		apiStore.ReleaseUpload(ctx, f.p, lease)
		t.Fatalf("CommitDaily under rai_api: %v", err)
	}
	apiStore.ReleaseUpload(ctx, f.p, lease)

	vo2Template, err := os.ReadFile("../../../contracts/fixtures/vo2max-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var vo2Batch syncing.VO2Batch
	if err := json.Unmarshal(vo2Template, &vo2Batch); err != nil {
		t.Fatal(err)
	}
	vo2Batch.DatasetID, vo2Batch.DatasetEpoch, vo2Batch.CollectorEpoch = f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch
	vo2Raw, err := json.Marshal(vo2Batch)
	if err != nil {
		t.Fatal(err)
	}
	lease, err = apiStore.AcquireUpload(ctx, f.p)
	if err != nil {
		t.Fatalf("acquire upload for vo2 under rai_api: %v", err)
	}
	if _, err := apiStore.CommitVO2(ctx, f.p, vo2Raw, lease); err != nil {
		apiStore.ReleaseUpload(ctx, f.p, lease)
		t.Fatalf("CommitVO2 under rai_api: %v", err)
	}
	apiStore.ReleaseUpload(ctx, f.p, lease)

	// 5. Training plan creation under rai_api + plan generation under rai_worker.
	loc, _ := time.LoadLocation("Asia/Shanghai")
	localNow := time.Now().In(loc)
	planID := syncing.NewID()
	cfg := training.Config{
		Version:         training.ConfigVersionV2,
		StartDate:       mondayOf(localNow).Format(time.DateOnly),
		AvailableDays:   []int{1, 2, 3, 4, 5, 6, 7},
		LongRunDay:      7,
		BaselineWeeklyS: training.Ptr(12000),
	}
	if _, err := apiStore.CreateTrainingPlan(ctx, f.p, training.CreateRequest{CommandID: syncing.NewID(), PlanID: planID, Config: cfg}); err != nil {
		t.Fatalf("CreateTrainingPlan under rai_api: %v", err)
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET run_after=now() WHERE dataset_id=$1 AND kind='training.plan' AND state='queued'`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	trainLease, err := workerStore.Claim(ctx, []string{"training.plan"})
	if err != nil {
		t.Fatalf("claim training.plan under rai_worker: %v", err)
	}
	jobs.Process(ctx, workerStore, trainLease, log, localNow)
	if rec := call("GET", "/v2/training/plans/current", "", ""); rec.Code != 200 {
		t.Fatalf("GET /v2/training/plans/current under rai_api: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Worker model-stack day advance, history rebuild (schema 55 grant) and job execution under rai_worker.
	if err := workerStore.AdvanceAnalysisDay(ctx, time.Now()); err != nil {
		t.Fatalf("AdvanceAnalysisDay under rai_worker: %v", err)
	}
	succeeded := 0
	for i := 0; i < 40; i++ {
		if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET run_after=now() WHERE dataset_id=$1 AND kind=$2 AND state='queued'`, f.p.DatasetID, modelmanifest.StackJobKind); err != nil {
			t.Fatal(err)
		}
		stackLease, err := workerStore.Claim(ctx, []string{modelmanifest.StackJobKind})
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatalf("claim model_stack job under rai_worker: %v", err)
		}
		status, err := workerStore.ProcessModelStack(ctx, stackLease, time.Now())
		if err != nil {
			t.Fatalf("ProcessModelStack under rai_worker: status=%s err=%v", status, err)
		}
		switch status {
		case "SUCCEEDED":
			succeeded++
		case "SUPERSEDED":
		default:
			t.Fatalf("ProcessModelStack under rai_worker: unexpected status=%s", status)
		}
	}
	if succeeded == 0 {
		t.Fatal("expected at least one SUCCEEDED model_stack job under rai_worker")
	}
	if rec := call("GET", "/v2/analysis/athlete?schemaVersion=rai.athlete_model/4", "", ""); rec.Code != 200 {
		t.Fatalf("GET athlete after rai_worker recompute: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
