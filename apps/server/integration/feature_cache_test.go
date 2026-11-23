//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
)

// A day job caches every Workout's features in its own transaction before the
// bounded day transaction. The cache survives a job whose release fails, the
// retry computes nothing again, the release reads the cached feature instead
// of recomputing it, and a cached row the day transaction cannot use is
// computed there and replaced.
func TestFeatureFillCommitsBeforeDayTransaction(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	var ids []string
	for d := 10; d >= 2; d -= 2 {
		id := syncing.NewID()
		at := time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d)
		acceptIngest(t, f, f.p, realisticRun(f, id, at, 35+d, d))
		processIngest(t, f.s)
		ids = append(ids, id)
	}
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	stack := modelmanifest.StackID()
	day := today.Format(time.DateOnly)

	type cacheRow struct {
		feature string
		updated time.Time
	}
	cache := func() map[string]cacheRow {
		t.Helper()
		rows, err := f.s.Pool.Query(ctx, `SELECT c.workout_uuid::text,c.feature::text,c.updated_at FROM workout_feature_cache c
 LEFT JOIN dirty_scopes d ON d.dataset_id=c.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||c.workout_uuid::text
 WHERE c.dataset_id=$1 AND c.fact_generation=COALESCE(d.generation,0)`, f.p.DatasetID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]cacheRow{}
		for rows.Next() {
			var id string
			var r cacheRow
			if err := rows.Scan(&id, &r.feature, &r.updated); err != nil {
				t.Fatal(err)
			}
			out[id] = r
		}
		return out
	}
	stackRows := func() map[string]string {
		t.Helper()
		rows, err := f.s.Pool.Query(ctx, `SELECT workout_uuid::text,feature::text FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, feature string
			if err := rows.Scan(&id, &feature); err != nil {
				t.Fatal(err)
			}
			out[id] = feature
		}
		return out
	}
	// Each published row of this stack is the cached feature itself.
	requireCopies := func(step string) map[string]cacheRow {
		t.Helper()
		c, r := cache(), stackRows()
		if len(c) != len(ids) || len(r) != len(ids) {
			t.Fatalf("%s: %d cached, %d stack rows, want %d", step, len(c), len(r), len(ids))
		}
		for _, id := range ids {
			if c[id].feature == "" || r[id] != c[id].feature {
				t.Fatalf("%s: stack row of %s is not its cached feature", step, id)
			}
		}
		return c
	}
	claimToday := func() analysis.Lease {
		t.Helper()
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, day); err != nil {
			t.Fatal(err)
		}
		l, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if l.ScopeKey != modelmanifest.DayScope(stack, day) {
			t.Fatalf("claimed %s", l.ScopeKey)
		}
		return l
	}
	requireCopies("first release")

	// A feature contract change leaves no cached feature, and this job loses
	// its lease before publishing: its release rolls back, its cache stays.
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM workout_feature_cache WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2`, f.p.DatasetID, stack); err != nil {
		t.Fatal(err)
	}
	lost := claimToday()
	if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET fencing_token=fencing_token+1 WHERE id=$1`, lost.ID); err != nil {
		t.Fatal(err)
	}
	if status, err := f.s.ProcessModelStack(ctx, lost, time.Now()); err == nil {
		t.Fatalf("release without its lease returned %s", status)
	}
	if n := len(stackRows()); n != 0 {
		t.Fatalf("failed release wrote %d stack rows", n)
	}
	filled := cache()
	if len(filled) != len(ids) {
		t.Fatalf("failed job kept %d of %d cached features", len(filled), len(ids))
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE jobs SET state='failed',lease_until=NULL WHERE id=$1`, lost.ID); err != nil {
		t.Fatal(err)
	}

	// The retry reuses every cached feature: nothing is recomputed.
	if status, err := f.s.ProcessModelStack(ctx, claimToday(), time.Now()); err != nil || status != "SUCCEEDED" {
		t.Fatal(status, err)
	}
	retried := requireCopies("retry")
	for _, id := range ids {
		if !retried[id].updated.Equal(filled[id].updated) {
			t.Fatalf("retry recomputed the cached feature of %s", id)
		}
	}

	// The release reads the cached feature: a marked cache row reaches this
	// stack's (missing) row unchanged instead of being recomputed.
	marked := ids[1]
	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_feature_cache SET feature=feature||'{"testMarker":1}' WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, marked); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`, f.p.DatasetID, stack, marked); err != nil {
		t.Fatal(err)
	}
	if status, err := f.s.ProcessModelStack(ctx, claimToday(), time.Now()); err != nil || status != "SUCCEEDED" {
		t.Fatal(status, err)
	}
	var hasMarker bool
	if err := f.s.Pool.QueryRow(ctx, `SELECT feature ? 'testMarker' FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`,
		f.p.DatasetID, stack, marked).Scan(&hasMarker); err != nil || !hasMarker {
		t.Fatalf("release recomputed the cached feature of %s (marker %v, %v)", marked, hasMarker, err)
	}
	requireCopies("marked")

	// A cached row of the current generation that fails the contract check
	// (here: no effort features) is computed in the day transaction and the
	// release replaces it.
	broken := ids[2]
	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_feature_cache SET feature=feature-'effort' WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, broken); err != nil {
		t.Fatal(err)
	}
	if status, err := f.s.ProcessModelStack(ctx, claimToday(), time.Now()); err != nil || status != "SUCCEEDED" {
		t.Fatal(status, err)
	}
	var repaired bool
	if err := f.s.Pool.QueryRow(ctx, `SELECT feature ? 'effort' FROM workout_feature_cache WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, broken).Scan(&repaired); err != nil || !repaired {
		t.Fatalf("unusable cached feature of %s was not replaced (%v, %v)", broken, repaired, err)
	}
	requireCopies("repaired")
}
