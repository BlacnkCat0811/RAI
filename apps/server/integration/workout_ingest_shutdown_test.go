//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"rai/server/internal/syncing"
)

// A Worker stopping (deploy or restart) during an import hands the row back
// as claimed: the attempt is not spent, no back-off is scheduled, and the
// next Worker imports it normally.
func TestWorkoutIngestShutdownReleasesWithoutSpendingAttempt(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	api, worker, _ := runtimeRoles(t, f)
	limited := *f
	limited.s = api
	id := syncing.NewID()
	acceptIngest(t, &limited, f.p, ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121, 130))

	// The import waits on the dataset row; the Worker is stopped meanwhile
	// (well before the 500ms lock timeout would fail it).
	tx, err := f.s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SELECT 1 FROM datasets WHERE id=$1 FOR UPDATE`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(ctx)
	time.AfterFunc(150*time.Millisecond, stop)
	outcome, err := worker.ProcessNextWorkoutIngest(stopping)
	_ = tx.Rollback(ctx)
	if err != nil || !outcome.Claimed || outcome.Status != "released" || outcome.ErrorCode != "" {
		t.Fatalf("shutdown outcome: %+v %v", outcome, err)
	}
	var state string
	var attempts int
	var leased, backedOff bool
	if err = f.s.Pool.QueryRow(ctx, `SELECT state,attempts,lease_until IS NOT NULL,next_attempt_at>clock_timestamp()
 FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, id).Scan(&state, &attempts, &leased, &backedOff); err != nil {
		t.Fatal(err)
	}
	if state != "accepted" || attempts != 0 || leased || backedOff {
		t.Fatalf("released row: state=%s attempts=%d leased=%v backedOff=%v", state, attempts, leased, backedOff)
	}
	if outcome := processIngest(t, worker); outcome.Status != "committed" || outcome.Attempts != 1 {
		t.Fatalf("next import: %+v", outcome)
	}
}
