//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

// A Workout import holds the dataset row for seconds. Under the Worker role a
// lease renewal must not wait for that row at all, and the write that ends a
// job may wait past the API's 500ms lock budget. A retired dataset still
// refuses renewal.
func TestWorkerLeaseSurvivesDatasetRowLock(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	_, worker, _ := runtimeRoles(t, f)
	claim := func(day string) postgres.Lease {
		t.Helper()
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), day); err != nil {
			t.Fatal(err)
		}
		l, err := worker.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	// holdDataset locks the dataset row as a Workout import does and
	// releases it after d.
	holdDataset := func(d time.Duration) <-chan struct{} {
		t.Helper()
		tx, err := f.s.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `SELECT 1 FROM datasets WHERE id=$1 FOR UPDATE`, f.p.DatasetID); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		go func() {
			time.Sleep(d)
			_ = tx.Rollback(ctx)
			close(released)
		}()
		return released
	}

	l := claim(today.Format(time.DateOnly))
	released := holdDataset(1500 * time.Millisecond)
	start := time.Now()
	if err := worker.Renew(ctx, l); err != nil {
		t.Fatalf("renewal behind a dataset row lock: %v", err)
	}
	if waited := time.Since(start); waited > 500*time.Millisecond {
		t.Fatalf("renewal waited %v for the dataset row", waited)
	}
	// Ending the job waits for the row (beyond 500ms) instead of failing.
	start = time.Now()
	if err := worker.FailAnalysis(ctx, l, "", "analysis_invalid_input", false); err != nil {
		t.Fatalf("failure write-back behind a dataset row lock: %v", err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Fatalf("failure write-back did not wait for the row lock (%v)", waited)
	}
	<-released

	// A retired dataset refuses renewal as a lost lease.
	l = claim(today.AddDate(0, 0, -1).Format(time.DateOnly))
	if _, err := f.s.Pool.Exec(ctx, `UPDATE datasets SET retired_at=clock_timestamp() WHERE id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	var e *syncing.Error
	if err := worker.Renew(ctx, l); !errors.As(err, &e) || e.Status != 409 {
		t.Fatalf("renewal on a retired dataset: %v", err)
	}
}
