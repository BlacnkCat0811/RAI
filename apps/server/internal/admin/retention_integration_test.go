//go:build integration

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"

	"github.com/jackc/pgx/v5"
)

// Synthetic rows only. Stacks: "live" (active), "prev" (previous), the
// current build's release stack (no channel), and retired "old" and "fb".
func TestRetentionRemovesOnlyRetiredStacksAndSupersededDayRuns(t *testing.T) {
	ctx := context.Background()
	dsn := isolatedDatabase(t)
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	const ds = "20000000-0000-4000-8000-000000000001"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(sql, err)
		}
	}
	exec(`INSERT INTO datasets(id,epoch,service_id,timezone) VALUES($1,'20000000-0000-4000-8000-000000000002','20000000-0000-4000-8000-000000000003','UTC')`, ds)
	exec(`INSERT INTO analysis_model_channels(dataset_id,channel,stack_id,config_sha256,assignment_version) VALUES
 ($1,'active','live',decode(repeat('00',32),'hex'),2),($1,'previous','prev',decode(repeat('00',32),'hex'),1)`, ds)
	exec(`INSERT INTO jobs(id,dataset_id,kind,scope_key,target_generation,state) VALUES('20000000-0000-4000-8000-0000000000aa',$1,'analysis.model_stack_v2','model/live/athlete/day/v2/2026-10-01',1,'succeeded')`, ds)
	// Raw-fact triggers need a collector; this fixture only needs the row
	// that per-stack Workout results reference.
	exec(`SET session_replication_role=replica`)
	exec(`INSERT INTO workouts(dataset_id,workout_uuid,event_start,event_end,activity_type,duration_us,source_bundle_id,content_sha256,entity_revision,payload)
 VALUES($1,'20000000-0000-4000-8000-0000000000bb','2026-10-01T06:00:00Z','2026-10-01T07:00:00Z',37,3600000000,'synthetic.test',decode(repeat('11',32),'hex'),1,'{}')`, ds)
	exec(`SET session_replication_role=DEFAULT`)
	release := modelmanifest.StackID()
	today := time.Now().UTC().Format(time.DateOnly)
	n := 0
	// run inserts a finished run (RUNNING when finished is empty) with one artifact.
	run := func(stack, scope, key, finished string, published bool) string {
		t.Helper()
		n++
		id := "20000000-0000-4000-8001-" + strings.Repeat("0", 12-len(itoa(n))) + itoa(n)
		alg, schema := "rai.load_focus", "rai.load_focus/1"
		if key == "running_fitness" {
			alg, schema = "rai.running_fitness", "rai.running_fitness/1"
		}
		full := "model/" + stack + "/" + scope
		exec(`INSERT INTO analysis_runs(dataset_id,id,job_id,fencing_token,scope_key,target_generation,algorithm_name,algorithm_version,input_version,input_hash,input_from,input_through,lineage,status)
 VALUES($1,$2,'20000000-0000-4000-8000-0000000000aa',1,$3,$5,$4,'v1','synthetic',decode(repeat('22',32),'hex'),now(),now(),'{}','RUNNING')`, ds, id, full, alg, n)
		exec(`INSERT INTO analysis_artifacts(dataset_id,run_id,artifact_key,schema_version,content_sha256,payload)
 VALUES($1::uuid,$2,$3,$4,decode(repeat('33',32),'hex'),jsonb_build_object('schemaVersion',$4::text,'datasetID',$1::uuid::text,'generation',$5::bigint,'pad',repeat('x',2000)))`, ds, id, key, schema, n)
		if finished != "" {
			exec(`UPDATE analysis_runs SET status='SUCCEEDED',finished_at=$3::timestamptz WHERE dataset_id=$1 AND id=$2`, ds, id, finished)
		}
		if published {
			day := scope[len(scope)-10:]
			if !strings.Contains(scope, "/day/") {
				day = "2026-10-01"
			}
			exec(`INSERT INTO analysis_publications(dataset_id,scope_key,metric_family,day,published_run_id,generation) VALUES($1,$2,$3,$4::date,$5,$6)`,
				ds, full, "model_product_v2/"+key, day, id, n)
		}
		return id
	}
	day := "athlete/day/v2/2026-10-01"
	oldPublished := run("old", day, "load_focus", "2026-10-01T12:00:00Z", true)
	oldWorkout := run("old", "workout/20000000-0000-4000-8000-0000000000bb", "load_focus", "2026-10-01T12:00:00Z", false)
	oldRunning := run("old", day, "load_focus", "", false)
	fbReferenced := run("fb", "athlete/day/v2/2026-10-02", "load_focus", "2026-10-02T12:00:00Z", false)
	// A legacy ledger row referencing the run (its insert checks are skipped).
	exec(`SET session_replication_role=replica`)
	exec(`INSERT INTO analysis_load_ledger(dataset_id,run_id,local_date,workout_uuid,model_version,feature_run_id,contribution,quality)
 VALUES($1,$2,'2026-10-02','20000000-0000-4000-8000-0000000000bb','rai.training_load.hrr_integral/v1',$2,1,'complete')`, ds, fbReferenced)
	exec(`SET session_replication_role=DEFAULT`)
	fitnessEarly := run("live", day, "running_fitness", "2026-10-01T10:00:00Z", false)
	fitnessAtTheTime := run("live", day, "running_fitness", "2026-10-01T20:00:00Z", false)
	fitnessPublished := run("live", day, "running_fitness", "2026-10-05T08:00:00Z", true)
	focusReplaced := run("live", day, "load_focus", "2026-10-01T10:00:00Z", false)
	todayReplaced := run("live", "athlete/day/v2/"+today, "load_focus", time.Now().UTC().Format(time.RFC3339), false)
	liveWorkout := run("live", "workout/20000000-0000-4000-8000-0000000000bb", "load_focus", "2026-10-01T12:00:00Z", false)
	prevReplaced := run("prev", day, "load_focus", "2026-10-01T10:00:00Z", false)
	prevPublished := run("prev", day, "load_focus", "2026-10-02T10:00:00Z", true)
	releasePublished := run(release, day, "load_focus", "2026-10-02T10:00:00Z", true)
	for _, stack := range []string{"old", "live"} {
		exec(`INSERT INTO model_workout_results(dataset_id,stack_id,workout_uuid,fact_generation,source_epoch,feature,exposure) VALUES($1,$2,'20000000-0000-4000-8000-0000000000bb',1,'e','{}','{}')`, ds, stack)
	}

	// The guard still holds outside the purge path.
	if _, err := c.Exec(ctx, `DELETE FROM analysis_runs WHERE dataset_id=$1 AND id=$2`, ds, focusReplaced); err == nil || !strings.Contains(err.Error(), "RA040") {
		t.Fatal("run deleted without the purge setting", err)
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('rai.retention_purge','on',true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM analysis_artifacts WHERE dataset_id=$1 AND run_id=$2`, ds, oldRunning); err == nil || !strings.Contains(err.Error(), "RA040") {
		t.Fatal("running run's artifact deleted", err)
	}
	_ = tx.Rollback(ctx)

	count := func() (runs, artifacts, publications, workouts int) {
		t.Helper()
		if err := c.QueryRow(ctx, `SELECT (SELECT count(*) FROM analysis_runs),(SELECT count(*) FROM analysis_artifacts),(SELECT count(*) FROM analysis_publications),(SELECT count(*) FROM model_workout_results)`).Scan(&runs, &artifacts, &publications, &workouts); err != nil {
			t.Fatal(err)
		}
		return
	}
	r0, a0, p0, w0 := count()
	var b bytes.Buffer
	if err := Operations(ctx, dsn, []string{"retention-dry-run"}, &b); err != nil {
		t.Fatal(err)
	}
	var dry Inventory
	if err := json.Unmarshal(b.Bytes(), &dry); err != nil || dry.Retention == nil {
		t.Fatal("dry run output", err, b.String())
	}
	groups := map[string]RetentionGroup{}
	for _, g := range dry.Retention.Groups {
		groups[g.Kind+"/"+g.Stack] = g
	}
	if g := groups["retired_stack/old"]; g.Runs != 2 || g.Artifacts != 2 || g.Publications != 1 || g.WorkoutRows != 1 || g.ArtifactBytes <= 0 {
		t.Fatalf("retired stack plan %+v", g)
	}
	if g := groups["superseded_day_run/live"]; g.Runs != 2 || g.Publications != 0 {
		t.Fatalf("superseded live plan %+v", g)
	}
	if g := groups["superseded_day_run/prev"]; g.Runs != 1 {
		t.Fatalf("superseded prev plan %+v", g)
	}
	if len(dry.Retention.Groups) != 3 || dry.Retention.EstimatedBytes <= 0 || !strings.Contains(strings.Join(dry.Retention.RetainedStacks, ","), release) {
		t.Fatalf("plan %+v", dry.Retention)
	}
	if r, a, p, w := count(); r != r0 || a != a0 || p != p0 || w != w0 {
		t.Fatal("dry run changed rows")
	}

	if err := Operations(ctx, dsn, []string{"retention-apply"}, &b); err == nil {
		t.Fatal("apply ran without --confirm")
	}
	b.Reset()
	if err := Operations(ctx, dsn, []string{"retention-apply", "--confirm"}, &b); err != nil {
		t.Fatal(err)
	}
	var applied RetentionApplied
	if err := json.Unmarshal(b.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	if d := applied.Deleted; d.Runs != 5 || d.Artifacts != 5 || d.Publications != 1 || d.WorkoutResults != 1 || !applied.Vacuumed || applied.Batches != 1 {
		t.Fatalf("applied %+v", applied)
	}
	exists := func(id string) bool {
		var ok bool
		if err := c.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM analysis_runs WHERE dataset_id=$1 AND id=$2)`, ds, id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for name, id := range map[string]string{"oldPublished": oldPublished, "oldWorkout": oldWorkout, "fitnessEarly": fitnessEarly, "focusReplaced": focusReplaced, "prevReplaced": prevReplaced} {
		if exists(id) {
			t.Fatal("candidate kept:", name)
		}
	}
	for name, id := range map[string]string{"oldRunning": oldRunning, "fbReferenced": fbReferenced, "fitnessAtTheTime": fitnessAtTheTime, "fitnessPublished": fitnessPublished,
		"todayReplaced": todayReplaced, "liveWorkout": liveWorkout, "prevPublished": prevPublished, "releasePublished": releasePublished} {
		if !exists(id) {
			t.Fatal("retained run deleted:", name)
		}
	}
	var liveRows, workouts int
	if err := c.QueryRow(ctx, `SELECT (SELECT count(*) FROM model_workout_results WHERE stack_id='live'),(SELECT count(*) FROM workouts)`).Scan(&liveRows, &workouts); err != nil || liveRows != 1 || workouts != 1 {
		t.Fatal("retained workout rows or raw facts changed", err, liveRows, workouts)
	}
	// A second run finds nothing left to do.
	b.Reset()
	if err := Operations(ctx, dsn, []string{"retention-apply", "--confirm"}, &b); err != nil {
		t.Fatal(err)
	}
	applied = RetentionApplied{}
	if err := json.Unmarshal(b.Bytes(), &applied); err != nil || applied.Deleted != (RetentionDeleted{}) || len(applied.Before.Groups) != 0 {
		t.Fatalf("second apply %+v %v", applied, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
