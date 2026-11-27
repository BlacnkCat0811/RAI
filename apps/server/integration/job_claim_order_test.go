//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
)

// Claim order: today's day release, then the user's training plan, then
// history and backfill days. A candidate's year of backfill must not hold a
// plan update.
func TestJobClaimOrderPutsTrainingBeforeHistory(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	stack := modelmanifest.StackID()
	setModelChannel(t, f, "active", stack, hash)
	_, worker, _ := runtimeRoles(t, f)
	schedule := func(day string) {
		t.Helper()
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp()-interval '1 minute')`, f.p.DatasetID, stack, day); err != nil {
			t.Fatal(err)
		}
	}
	// Queued oldest first, so run_after alone would claim them in this order.
	for k := 30; k >= 28; k-- {
		schedule(today.AddDate(0, 0, -k).Format(time.DateOnly))
	}
	if _, err := f.s.Pool.Exec(ctx, `INSERT INTO jobs(id,dataset_id,kind,scope_key,target_generation,state,run_after)
 VALUES($1,$2,'training.plan',$3,1,'queued',clock_timestamp())`, syncing.NewID(), f.p.DatasetID, "plan:"+syncing.NewID()); err != nil {
		t.Fatal(err)
	}
	schedule(today.Format(time.DateOnly))
	var order []string
	for i := 0; i < 3; i++ {
		l, err := worker.Claim(ctx, []string{"training.plan", modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		kind := l.Kind
		if l.ScopeKey == modelmanifest.DayScope(stack, today.Format(time.DateOnly)) {
			kind = "today"
		} else if kind == modelmanifest.StackJobKind {
			kind = "history"
		}
		order = append(order, kind)
	}
	if order[0] != "today" || order[1] != "training.plan" || order[2] != "history" {
		t.Fatalf("claim order %v", order)
	}
}
