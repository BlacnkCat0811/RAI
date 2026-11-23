package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"time"

	"rai/server/internal/modelrelease"

	"github.com/jackc/pgx/v5"
)

// Retention of derived model history. Only finished runs of model stacks
// (scope model/...) of live datasets, with their artifacts, results and
// publication pointers, and the per-stack Workout rows of retired stacks are
// candidates. Raw facts, receipts, tombstones, jobs, scopes, training history
// and model inputs are never touched; recomputing a retired stack needs only
// the raw facts.
//
// A stack is retained when a dataset channel (active, candidate, previous)
// names it or this binary can read it (modelrelease). In a retained stack a
// day run is removed only when its day is before the dataset's local today,
// no publication points to it, and it is not the last running-fitness run
// that finished before its day ended (the published-at-the-time history,
// run_fitness_day_runs). Runs referenced by training feedback or the legacy
// load ledger are kept everywhere.
const retentionCandidates = `WITH live AS (SELECT id,timezone FROM datasets WHERE retired_at IS NULL),
retained AS (
 SELECT l.id AS dataset_id,s AS stack FROM live l CROSS JOIN unnest($1::text[]) s
 UNION SELECT c.dataset_id,c.stack_id FROM analysis_model_channels c JOIN live l ON l.id=c.dataset_id
),
runs AS (
 SELECT r.dataset_id,r.id,r.scope_key,r.finished_at,r.status,split_part(r.scope_key,'/',2) AS stack,l.timezone,
  CASE WHEN r.scope_key ~ '^model/[^/]+/athlete/day/v2/[0-9]{4}-[0-9]{2}-[0-9]{2}$' THEN right(r.scope_key,10)::date END AS day
 FROM analysis_runs r JOIN live l ON l.id=r.dataset_id
 WHERE r.scope_key LIKE 'model/%' AND r.status<>'RUNNING'
),
referenced AS (
 SELECT dataset_id,source_run_id AS id FROM training_feedback WHERE source_run_id IS NOT NULL
 UNION SELECT dataset_id,run_id FROM analysis_load_ledger
 UNION SELECT dataset_id,feature_run_id FROM analysis_load_ledger WHERE feature_run_id IS NOT NULL
),
at_the_time AS (
 SELECT DISTINCT ON (x.dataset_id,x.scope_key) x.dataset_id,x.id
 FROM runs x JOIN analysis_artifacts a ON a.dataset_id=x.dataset_id AND a.run_id=x.id AND a.artifact_key='running_fitness'
 WHERE x.day IS NOT NULL AND x.status='SUCCEEDED' AND x.finished_at < ((x.day+1)::timestamp AT TIME ZONE x.timezone)
 ORDER BY x.dataset_id,x.scope_key,x.finished_at DESC,x.id
),
candidates AS (
 SELECT x.dataset_id,x.id,x.stack,CASE WHEN t.stack IS NULL THEN 'retired_stack' ELSE 'superseded_day_run' END AS kind
 FROM runs x LEFT JOIN retained t ON t.dataset_id=x.dataset_id AND t.stack=x.stack
 WHERE NOT EXISTS (SELECT 1 FROM referenced f WHERE f.dataset_id=x.dataset_id AND f.id=x.id)
  AND (t.stack IS NULL OR (x.day IS NOT NULL AND x.day < (clock_timestamp() AT TIME ZONE x.timezone)::date
   AND NOT EXISTS (SELECT 1 FROM analysis_publications p WHERE p.dataset_id=x.dataset_id AND p.published_run_id=x.id)
   AND NOT EXISTS (SELECT 1 FROM at_the_time k WHERE k.dataset_id=x.dataset_id AND k.id=x.id)))
)`

// retiredWorkoutRows selects the per-stack Workout rows of retired stacks.
const retiredWorkoutRows = `WITH live AS (SELECT id FROM datasets WHERE retired_at IS NULL),
retained AS (
 SELECT l.id AS dataset_id,s AS stack FROM live l CROSS JOIN unnest($1::text[]) s
 UNION SELECT c.dataset_id,c.stack_id FROM analysis_model_channels c JOIN live l ON l.id=c.dataset_id
)`

type RetentionGroup struct {
	Kind             string `json:"kind"`
	Stack            string `json:"stack"`
	Runs             int64  `json:"runs"`
	RunBytes         int64  `json:"run_bytes"`
	Artifacts        int64  `json:"artifacts"`
	ArtifactBytes    int64  `json:"artifact_bytes"`
	Results          int64  `json:"results"`
	Publications     int64  `json:"publications"`
	PublicationBytes int64  `json:"publication_bytes"`
	WorkoutRows      int64  `json:"workout_rows"`
	WorkoutBytes     int64  `json:"workout_bytes"`
}

// RetentionPlan is aggregate-only: stack names and counts, no dataset IDs or
// health values. Bytes are stored column/row sizes (TOAST-compressed), not
// counting index and page overhead.
type RetentionPlan struct {
	RetainedStacks []string         `json:"retained_stacks"`
	Groups         []RetentionGroup `json:"groups"`
	EstimatedBytes int64            `json:"estimated_bytes"`
}

type RetentionDeleted struct {
	Runs           int64 `json:"runs"`
	Artifacts      int64 `json:"artifacts"`
	Results        int64 `json:"results"`
	Publications   int64 `json:"publications"`
	WorkoutResults int64 `json:"workout_results"`
	WorkoutFailure int64 `json:"workout_failures"`
}

type RetentionApplied struct {
	Mode     string           `json:"mode"`
	Before   RetentionPlan    `json:"before"`
	Deleted  RetentionDeleted `json:"deleted"`
	Batches  int              `json:"batches"`
	Vacuumed bool             `json:"vacuumed"`
}

func releaseStacks() []string {
	var out []string
	for _, h := range modelrelease.Manifests() {
		if len(h) >= 16 {
			out = append(out, "rai-v2-"+h[:16])
		}
	}
	return out
}

func retentionPlan(ctx context.Context, tx pgx.Tx, release []string) (RetentionPlan, error) {
	plan := RetentionPlan{RetainedStacks: []string{}, Groups: []RetentionGroup{}}
	rows, err := tx.Query(ctx, `WITH live AS (SELECT id FROM datasets WHERE retired_at IS NULL)
SELECT DISTINCT s FROM (SELECT unnest($1::text[]) s UNION SELECT c.stack_id FROM analysis_model_channels c JOIN live l ON l.id=c.dataset_id) x ORDER BY 1`, release)
	if err != nil {
		return plan, err
	}
	for rows.Next() {
		var s string
		if err = rows.Scan(&s); err != nil {
			rows.Close()
			return plan, err
		}
		plan.RetainedStacks = append(plan.RetainedStacks, s)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return plan, err
	}
	groups := map[[2]string]*RetentionGroup{}
	group := func(kind, stack string) *RetentionGroup {
		k := [2]string{kind, stack}
		if groups[k] == nil {
			groups[k] = &RetentionGroup{Kind: kind, Stack: stack}
		}
		return groups[k]
	}
	rows, err = tx.Query(ctx, retentionCandidates+`
SELECT c.kind,c.stack,count(*),coalesce(sum(pg_column_size(r.*)),0),
 coalesce(sum(a.n),0),coalesce(sum(a.bytes),0),coalesce(sum(x.n),0),coalesce(sum(p.n),0),coalesce(sum(p.bytes),0)
FROM candidates c JOIN analysis_runs r ON r.dataset_id=c.dataset_id AND r.id=c.id
LEFT JOIN LATERAL (SELECT count(*) n,sum(pg_column_size(a.payload)) bytes FROM analysis_artifacts a WHERE a.dataset_id=c.dataset_id AND a.run_id=c.id) a ON true
LEFT JOIN LATERAL (SELECT count(*) n FROM analysis_results x WHERE x.dataset_id=c.dataset_id AND x.run_id=c.id) x ON true
LEFT JOIN LATERAL (SELECT count(*) n,sum(pg_column_size(p.*)) bytes FROM analysis_publications p WHERE p.dataset_id=c.dataset_id AND p.published_run_id=c.id) p ON true
GROUP BY 1,2`, release)
	if err != nil {
		return plan, err
	}
	for rows.Next() {
		var kind, stack string
		var v [7]int64
		if err = rows.Scan(&kind, &stack, &v[0], &v[1], &v[2], &v[3], &v[4], &v[5], &v[6]); err != nil {
			rows.Close()
			return plan, err
		}
		g := group(kind, stack)
		g.Runs, g.RunBytes, g.Artifacts, g.ArtifactBytes, g.Results, g.Publications, g.PublicationBytes = v[0], v[1], v[2], v[3], v[4], v[5], v[6]
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return plan, err
	}
	rows, err = tx.Query(ctx, retiredWorkoutRows+`
SELECT m.stack_id,count(*),coalesce(sum(m.bytes),0) FROM (
 SELECT dataset_id,stack_id,pg_column_size(w.*) bytes FROM model_workout_results w
 UNION ALL SELECT dataset_id,stack_id,pg_column_size(f.*) FROM model_workout_failures f) m
JOIN live l ON l.id=m.dataset_id
WHERE NOT EXISTS (SELECT 1 FROM retained t WHERE t.dataset_id=m.dataset_id AND t.stack=m.stack_id)
GROUP BY 1`, release)
	if err != nil {
		return plan, err
	}
	for rows.Next() {
		var stack string
		var n, bytes int64
		if err = rows.Scan(&stack, &n, &bytes); err != nil {
			rows.Close()
			return plan, err
		}
		g := group("retired_stack", stack)
		g.WorkoutRows, g.WorkoutBytes = n, bytes
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return plan, err
	}
	for _, g := range groups {
		plan.Groups = append(plan.Groups, *g)
		plan.EstimatedBytes += g.RunBytes + g.ArtifactBytes + g.PublicationBytes + g.WorkoutBytes
	}
	sort.Slice(plan.Groups, func(i, j int) bool {
		if plan.Groups[i].Kind != plan.Groups[j].Kind {
			return plan.Groups[i].Kind < plan.Groups[j].Kind
		}
		return plan.Groups[i].Stack < plan.Groups[j].Stack
	})
	return plan, nil
}

const retentionBatch = 500

// retentionApply deletes the candidates in short batches. Each batch selects
// its candidates again in its own transaction, so a run published, referenced
// or retained meanwhile is not deleted; a lock wait fails the batch instead of
// stalling the Worker. Space is reusable after VACUUM; returning it to the
// filesystem needs a separate, manual VACUUM FULL in a maintenance window.
func retentionApply(ctx context.Context, url string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return errors.New("operations connection failed")
	}
	defer conn.Close(ctx)
	release := releaseStacks()
	result := RetentionApplied{Mode: "applied"}
	if err := func() error {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='300s'; SET LOCAL lock_timeout='2s'`); err != nil {
			return err
		}
		result.Before, err = retentionPlan(ctx, tx, release)
		return err
	}(); err != nil {
		return errors.New("retention inspection failed")
	}
	for {
		n, err := retentionDeleteBatch(ctx, conn, release, &result.Deleted)
		if err != nil {
			return errors.New("retention batch failed; completed batches are kept, rerun to continue")
		}
		if n == 0 {
			break
		}
		result.Batches++
	}
	if err := func() error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='300s'; SET LOCAL lock_timeout='2s'`); err != nil {
			return err
		}
		for _, x := range []struct {
			table string
			count *int64
		}{{"model_workout_results", &result.Deleted.WorkoutResults}, {"model_workout_failures", &result.Deleted.WorkoutFailure}} {
			tag, err := tx.Exec(ctx, retiredWorkoutRows+`
DELETE FROM `+x.table+` m USING live l WHERE l.id=m.dataset_id
 AND NOT EXISTS (SELECT 1 FROM retained t WHERE t.dataset_id=m.dataset_id AND t.stack=m.stack_id)`, release)
			if err != nil {
				return err
			}
			*x.count = tag.RowsAffected()
		}
		return tx.Commit(ctx)
	}(); err != nil {
		return errors.New("retention workout rows failed")
	}
	if _, err := conn.Exec(ctx, `VACUUM (ANALYZE) analysis_artifacts, analysis_results, analysis_publications, analysis_runs, model_workout_results, model_workout_failures`); err != nil {
		return errors.New("retention vacuum failed; deletions are committed")
	}
	result.Vacuumed = true
	return json.NewEncoder(out).Encode(result)
}

func retentionDeleteBatch(ctx context.Context, conn *pgx.Conn, release []string, deleted *RetentionDeleted) (int, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='120s'; SET LOCAL lock_timeout='2s'; SELECT set_config('rai.retention_purge','on',true)`); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, retentionCandidates+` SELECT dataset_id::text,id::text FROM candidates ORDER BY dataset_id,id LIMIT $2`, release, retentionBatch)
	if err != nil {
		return 0, err
	}
	var datasets, ids []string
	for rows.Next() {
		var d, id string
		if err = rows.Scan(&d, &id); err != nil {
			rows.Close()
			return 0, err
		}
		datasets, ids = append(datasets, d), append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(ids) == 0 {
		return 0, err
	}
	const batch = ` IN (SELECT d,r FROM unnest($1::uuid[],$2::uuid[]) b(d,r))`
	var last int64
	for _, x := range []struct {
		sql   string
		count *int64
	}{
		{`DELETE FROM analysis_artifacts WHERE (dataset_id,run_id)` + batch, &deleted.Artifacts},
		{`DELETE FROM analysis_results WHERE (dataset_id,run_id)` + batch, &deleted.Results},
		{`DELETE FROM analysis_publications WHERE (dataset_id,published_run_id)` + batch, &deleted.Publications},
		{`DELETE FROM analysis_runs WHERE status<>'RUNNING' AND (dataset_id,id)` + batch, &deleted.Runs},
	} {
		tag, err := tx.Exec(ctx, x.sql, datasets, ids)
		if err != nil {
			return 0, err
		}
		*x.count += tag.RowsAffected()
		last = tag.RowsAffected()
	}
	// Every selected run must go, or the next batch would select it again.
	if last != int64(len(ids)) {
		return 0, errors.New("retention batch deleted fewer runs than selected")
	}
	return len(ids), tx.Commit(ctx)
}
