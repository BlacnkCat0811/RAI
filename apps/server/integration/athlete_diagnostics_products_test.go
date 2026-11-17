//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
)

// The diagnostics read serves, for each research key, the latest clean
// release of its own family through the research view: the same day and
// published time the original single-join query selected.
func TestAthleteDiagnosticsReadsLatestResearchReleases(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	runStackDay(t, f, []stackDayRun{{id: syncing.NewID(), day: -4, version: "11.0", hr: steadyHR}, {id: syncing.NewID(), day: -2, version: "11.0", hr: steadyHR}}, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	stack := modelmanifest.StackID()
	setModelChannel(t, f, "active", stack, hash)
	snapshot, err := f.s.ReadAthleteDiagnostics(ctx, f.p, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]any{}
	for _, item := range snapshot.Items {
		got[item.Key] = [2]any{item.Day, item.PublishedAt}
	}
	// The original query (one join through the research view).
	rows, err := f.s.Pool.Query(ctx, `SELECT DISTINCT ON (a.artifact_key) a.artifact_key,p.day::text,p.published_at
FROM analysis_publications p
JOIN analysis_runs r ON r.dataset_id=p.dataset_id AND r.id=p.published_run_id AND r.scope_key=p.scope_key AND r.target_generation=p.generation
JOIN analysis_published_research_artifacts a ON a.dataset_id=r.dataset_id AND a.run_id=r.id AND a.artifact_key=ANY($3::text[])
JOIN dirty_scopes d ON d.dataset_id=p.dataset_id AND d.scope_key=p.scope_key AND d.generation=p.generation AND d.clean_generation=p.generation
WHERE p.dataset_id=$1 AND left(p.scope_key,length($2))=$2 AND p.metric_family='model_research_v1/'||a.artifact_key
 AND r.status='SUCCEEDED' AND p.day<=current_date
ORDER BY a.artifact_key,p.day DESC,p.published_at DESC,p.published_run_id`, f.p.DatasetID, "model/"+stack+"/athlete/day/v2/",
		[]string{"workout_durability", "aerobic_efficiency", "critical_speed", "load_settling"})
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for rows.Next() {
		var key, day string
		var published time.Time
		if err := rows.Scan(&key, &day, &published); err != nil {
			t.Fatal(err)
		}
		want++
		if g, ok := got[key]; !ok || g[0] != day || g[1] != published.UnixMicro() {
			t.Fatalf("%s: diagnostics %v, original query day=%s published=%d", key, g, day, published.UnixMicro())
		}
	}
	if want == 0 {
		t.Fatal("fixture published no research artifacts")
	}
}
