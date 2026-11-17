//go:build integration && modelperf

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"rai/server/internal/analysis"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
	"rai/server/internal/training"
)

type publicationQuery struct {
	sql  string
	args []any
}
type publicationTracer struct {
	mu      sync.Mutex
	queries map[string]publicationQuery
}

func (p *publicationTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if (strings.HasPrefix(strings.TrimSpace(d.SQL), "SELECT") || strings.HasPrefix(strings.TrimSpace(d.SQL), "WITH")) && strings.Contains(d.SQL, "analysis_published_artifacts") {
		p.mu.Lock()
		p.queries[d.SQL] = publicationQuery{d.SQL, append([]any(nil), d.Args...)}
		p.mu.Unlock()
	}
	return ctx
}
func (*publicationTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Exercise the actual runtime queries against a year of real Worker publications,
// including all product slots. EXPLAIN emits only counts/timings, never payloads.
func TestPublishedReadPlans(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	today, _ := runStackDay(t, f, nil, stackDayOptions{})
	stack := modelmanifest.StackID()
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", stack, hash)
	for days := 365; days > 0; days-- {
		day := today.AddDate(0, 0, -days)
		if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, stack, day.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
		lease, err := f.s.Claim(ctx, []string{modelmanifest.StackJobKind})
		if err != nil {
			t.Fatal(err)
		}
		if status, err := f.s.ProcessModelStack(ctx, lease, time.Now()); err != nil || status != "SUCCEEDED" {
			t.Fatalf("history publication: %s %v", status, err)
		}
	}
	if _, err := f.s.Pool.Exec(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	api, worker, _ := runtimeRoles(t, f)
	planID := syncing.NewID()
	now := datasetNow(t, f)
	if _, err := f.s.CreateTrainingPlan(ctx, f.p, training.CreateRequest{CommandID: syncing.NewID(), PlanID: planID, Config: training.Config{Version: training.ConfigVersionV2, StartDate: mondayOf(now).Format(time.DateOnly), AvailableDays: []int{2, 4, 6, 7}, LongRunDay: 7, BaselineWeeklyS: training.Ptr(9000)}}); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []struct {
		name string
		s    *postgres.Store
	}{{"athlete", api}, {"training", worker}} {
		tracer := &publicationTracer{queries: map[string]publicationQuery{}}
		reader, err := postgres.OpenWithTracer(ctx, lane.s.Pool.Config().ConnString(), 1, tracer)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reader.Pool.Close)
		var durations []time.Duration
		for i := 0; i < 8; i++ {
			start := time.Now()
			if lane.name == "athlete" {
				snapshot, readErr := reader.ReadAthleteProduct(ctx, f.p, time.Now())
				err = readErr
				if err == nil && (snapshot.TrainingLoad.Envelope.PublishedAt == nil || snapshot.SessionRecovery == nil || snapshot.SessionRecovery.Envelope.PublishedAt == nil || snapshot.LoadFocus == nil || snapshot.LoadFocus.Envelope.PublishedAt == nil || snapshot.RunningFitness == nil || snapshot.RunningFitness.Envelope.PublishedAt == nil) {
					t.Fatal("bounded read omitted a published product slot")
				}
			} else {
				_, err = reader.LoadTraining(ctx, analysis.Lease{DatasetID: f.p.DatasetID, ScopeKey: "plan:" + planID}, time.Now())
			}
			durations = append(durations, time.Since(start))
			if err != nil {
				t.Fatalf("%s read: %v", lane.name, err)
			}
		}
		t.Logf("PUBLISHED_READ lane=%s days=366 p50_ms=%.2f p95_ms=%.2f", lane.name, percentile(durations, .5), percentile(durations, .95))
		if len(tracer.queries) == 0 {
			t.Fatal("no publication reads captured")
		}
		planNumber := 0
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			tx, err := reader.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout='30s'; SET LOCAL plan_cache_mode='%s'", mode)); err != nil {
				t.Fatal(err)
			}
			for _, q := range tracer.queries {
				planNumber++
				name := fmt.Sprintf("publication_plan_%d", planNumber)
				if _, err = tx.Prepare(ctx, name, q.sql); err != nil {
					t.Fatal(err)
				}
				parameters := make([]string, len(q.args))
				for i := range parameters {
					parameters[i] = fmt.Sprintf("$%d", i+1)
				}
				// EXPLAIN EXECUTE exercises the prepared query's actual generic
				// or custom plan. Simple protocol lets pgx quote the arguments
				// as SQL literals; SQL EXECUTE itself cannot bind $n parameters.
				query := "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE " + name + "(" + strings.Join(parameters, ",") + ")"
				args := append([]any{pgx.QueryExecModeSimpleProtocol}, q.args...)
				var raw []byte
				if err = tx.QueryRow(ctx, query, args...).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var plan []map[string]any
				if err = json.Unmarshal(raw, &plan); err != nil {
					t.Fatal(err)
				}
				nodes := []string{}
				var visit func(map[string]any)
				visit = func(n map[string]any) {
					if n["Relation Name"] == "analysis_runs" || n["Relation Name"] == "analysis_artifacts" {
						if loops, ok := n["Actual Loops"].(float64); ok && loops > 64 {
							t.Error("current-value read expanded historical artifacts")
						}
					}
					nodes = append(nodes, fmt.Sprintf("%v[%v] rows=%v loops=%v removed=%v hits=%v", n["Node Type"], n["Relation Name"], n["Actual Rows"], n["Actual Loops"], n["Rows Removed by Join Filter"], n["Shared Hit Blocks"]))
					if children, ok := n["Plans"].([]any); ok {
						for _, child := range children {
							visit(child.(map[string]any))
						}
					}
				}
				visit(plan[0]["Plan"].(map[string]any))
				t.Logf("PUBLISHED_PLAN lane=%s mode=%s execution_ms=%v nodes=%s", lane.name, mode, plan[0]["Execution Time"], strings.Join(nodes, "; "))
			}
			if err = tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
