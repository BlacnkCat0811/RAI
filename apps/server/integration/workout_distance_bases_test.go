//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

// The day job stores a distance base for each running Workout, and the
// statistics read built from those bases equals the one built from raw
// samples and each Workout's detail. A base of an older fact generation is
// ignored.
func TestDistanceBasesMatchLiveDistributions(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	var ids []string
	raws := map[string][]byte{}
	for d := 7; d >= 3; d -= 2 {
		id := syncing.NewID()
		ids = append(ids, id)
		raw := realisticRun(f, id, time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d), 30+d, d)
		raws[id] = raw
		acceptIngest(t, f, f.p, raw)
		processIngest(t, f.s)
	}
	runStackDay(t, f, nil, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	// Production runs the day job and the reads under the restricted runtime
	// roles of deploy/postgres/roles.sql: rebuild every base as the worker.
	api, worker, _ := runtimeRoles(t, f)
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM workout_distance_bases WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}

	day := now.Format(time.DateOnly)
	dayJob := func() {
		t.Helper()
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), day); err != nil {
			t.Fatal(err)
		}
		lease, err := worker.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if status, err := worker.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
			t.Fatal(status, err)
		}
	}
	current := func() (n int) {
		t.Helper()
		if err := f.s.Pool.QueryRow(ctx, `SELECT count(*) FROM workout_distance_bases b JOIN dirty_scopes d ON d.dataset_id=b.dataset_id
 AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||b.workout_uuid::text WHERE b.dataset_id=$1 AND b.status='built' AND b.fact_generation=d.generation`, f.p.DatasetID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Today's job builds at most two bases; the next one completes the set.
	for i := 0; i < 2 && current() < len(ids); i++ {
		dayJob()
	}
	if n := current(); n != len(ids) {
		t.Fatalf("day jobs stored %d bases, want %d", n, len(ids))
	}
	from, to := now.AddDate(0, 0, -10), now
	read := func() string {
		t.Helper()
		postgres.ResetDistributionCache()
		items, err := api.WorkoutDistanceDistributions(ctx, f.p, from, to)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(items)
		return string(b)
	}
	fromBases := read()
	for _, id := range ids {
		detail, err := f.s.WorkoutDetail(ctx, f.p, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(detail.DistanceDistribution)
		if !strings.Contains(fromBases, fmt.Sprintf(`"workoutID":"%s","status":"available","distanceDistribution":%s`, id, b)) {
			t.Fatalf("base distribution of %s differs from detail:\n%s\n%s", id, fromBases, b)
		}
	}
	// Without bases the read builds from raw samples: the same result.
	if _, err := f.s.Pool.Exec(ctx, `DELETE FROM workout_distance_bases WHERE dataset_id=$1`, f.p.DatasetID); err != nil {
		t.Fatal(err)
	}
	if live := read(); live != fromBases {
		t.Fatalf("live read differs from base read:\n live=%s\n base=%s", live, fromBases)
	}
	// A planted base of an older fact generation is never served.
	if _, err := f.s.Pool.Exec(ctx, `INSERT INTO workout_distance_bases(dataset_id,workout_uuid,fact_generation,policy,status,base)
 SELECT $1,$2::uuid,COALESCE(d.generation,0)-1,'distance-base/1:distance-zones/v1','failed',NULL FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 WHERE w.dataset_id=$1 AND w.workout_uuid=$2::uuid`, f.p.DatasetID, ids[0]); err != nil {
		t.Fatal(err)
	}
	if stale := read(); stale != fromBases {
		t.Fatalf("a stale base was served:\n%s", stale)
	}
	// Later day jobs rebuild the deleted bases and replace the stale one.
	for i := 0; i < 2 && current() < len(ids); i++ {
		dayJob()
	}
	if n := current(); n != len(ids) {
		t.Fatalf("after later day jobs %d current bases, want %d", n, len(ids))
	}
	if again := read(); again != fromBases {
		t.Fatal("rebuilt bases changed the result")
	}
}
