//go:build integration

package integration

import (
	"context"
	"testing"

	"rai/server/internal/syncing"
	"rai/server/internal/training"
)

// Completing a session with an analysed run stores the run's model evidence
// hash beside source_run_id (it is not an analysis run UUID); the completion
// and the next plan publication both succeed.
func TestTrainingFeedbackLinksAnalysedRunOnPostgres(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	run := syncing.NewID()
	runStackDay(t, f, []stackDayRun{{run, -1, "11.0", steadyHR}}, stackDayOptions{})
	if _, err := f.s.Pool.Exec(ctx, `INSERT INTO analysis_model_channels SELECT (jsonb_populate_record(NULL::analysis_model_channels, to_jsonb(c)||'{"channel":"active"}')).*
 FROM analysis_model_channels c WHERE c.dataset_id=$1 AND c.channel='candidate'
 ON CONFLICT (dataset_id,channel) DO UPDATE SET stack_id=EXCLUDED.stack_id`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	var evidence string
	if err := f.s.Pool.QueryRow(ctx, `SELECT COALESCE(r.feature->'evidence'->>'inputHash','') FROM model_workout_results r
 JOIN analysis_model_channels c ON c.dataset_id=r.dataset_id AND c.stack_id=r.stack_id AND c.channel='active'
 WHERE r.dataset_id=$1 AND r.workout_uuid=$2`, f.p.DatasetID, run).Scan(&evidence); err != nil || evidence == "" {
		t.Fatalf("analysed run has no evidence hash: %v", err)
	}
	p := createPublishedV4(t, f)
	var session training.Session
	for _, s := range p.Effective.Sessions {
		if s.Status == "scheduled" && s.Type != "REST" {
			session = s
			break
		}
	}
	if session.ID == "" {
		t.Fatal("no executable session")
	}
	ex, err := f.s.StartTrainingExecution(ctx, f.p, training.StartRequest{CommandID: syncing.NewID(), ExecutionID: syncing.NewID(), PlanID: p.ID, EffectiveID: p.Effective.ID, SessionID: session.ID})
	if err != nil {
		t.Fatal(err)
	}
	done, err := f.s.ChangeTrainingExecution(ctx, f.p, ex.ID, training.ExecutionChange{CommandID: syncing.NewID(), ExpectedRevision: ex.Revision, Operation: "complete", WorkoutID: run})
	if err != nil || done.Status != "completed" || done.WorkoutID != run {
		t.Fatalf("completion %+v %v", done, err)
	}
	var stored string
	var runID *string
	var status string
	if err = f.s.Pool.QueryRow(ctx, `SELECT source_run_id::text,COALESCE(source_evidence,''),feedback->>'status' FROM training_feedback WHERE dataset_id=$1 AND execution_id=$2 AND execution_revision=$3`,
		f.p.DatasetID, ex.ID, done.Revision).Scan(&runID, &stored, &status); err != nil {
		t.Fatal(err)
	}
	if runID != nil || stored != evidence || status == "completed" {
		t.Fatalf("feedback source run %v evidence match %v status %s", runID != nil, stored == evidence, status)
	}
	// The worker's publication writes the same feedback again (no-op) and succeeds.
	processTrainingJobs(t, f, datasetNow(t, f))
	var run2 string
	if err = f.s.Pool.QueryRow(ctx, `SELECT status FROM training_generation_runs WHERE dataset_id=$1 AND plan_id=$2 ORDER BY started_at DESC LIMIT 1`, f.p.DatasetID, p.ID).Scan(&run2); err != nil || run2 != "SUCCEEDED" {
		t.Fatalf("publication after completion: %s %v", run2, err)
	}
	var n int
	if err = f.s.Pool.QueryRow(ctx, `SELECT count(*) FROM training_feedback WHERE dataset_id=$1 AND execution_id=$2`, f.p.DatasetID, ex.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("feedback rows %d %v", n, err)
	}
}
