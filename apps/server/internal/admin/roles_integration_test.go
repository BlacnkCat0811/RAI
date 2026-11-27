//go:build integration

package admin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestRolesSQLMatchesMigrations ensures every privilege granted to rai_api or
// rai_worker across migrations is also present in deploy/postgres/roles.sql,
// and verifies critical least-privilege negative bounds.
func TestRolesSQLMatchesMigrations(t *testing.T) {
	ctx := context.Background()
	baseURL := os.Getenv("RAI_TEST_DATABASE_URL")
	cfg, err := pgx.ParseConfig(baseURL)
	if err != nil || cfg.Database != "rai_test" {
		t.Fatal("RAI_TEST_DATABASE_URL must identify isolated rai_test")
	}
	base, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	const (
		freshAPI    = "rai_api_fresh"
		freshWorker = "rai_worker_fresh"
	)
	// Register role cleanup BEFORE isolatedDatabase so LIFO drops both databases
	// before dropping cluster-wide roles.
	t.Cleanup(func() {
		_, _ = base.Exec(context.Background(),
			`DROP ROLE IF EXISTS rai_api, rai_worker, `+freshAPI+`, `+freshWorker)
		_ = base.Close(context.Background())
	})
	if _, err := base.Exec(ctx, `DROP ROLE IF EXISTS rai_api, rai_worker, `+freshAPI+`, `+freshWorker); err != nil {
		t.Fatal(err)
	}

	rawRoles, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "postgres", "roles.sql"))
	if err != nil {
		t.Fatal(err)
	}
	rolesSQL := string(rawRoles)

	// Path A: fresh installation — run all migrations first, then apply roles.sql
	// against dedicated role names.
	freshURL := isolatedDatabase(t)
	if err := Migrate(ctx, freshURL); err != nil {
		t.Fatalf("migrate fresh DB: %v", err)
	}
	freshConn, err := pgx.Connect(ctx, freshURL)
	if err != nil {
		t.Fatal(err)
	}
	defer freshConn.Close(ctx)
	freshRolesSQL := strings.ReplaceAll(strings.ReplaceAll(rolesSQL, "rai_api", freshAPI), "rai_worker", freshWorker)
	if _, err := freshConn.Exec(ctx, freshRolesSQL); err != nil {
		t.Fatalf("apply roles.sql on fresh DB: %v", err)
	}

	// Path B: upgraded installation — rai_api and rai_worker exist while all
	// migrations run (so every `IF EXISTS (SELECT 1 FROM pg_roles ...)` GRANT
	// fires), plus roles.sql grants (without re-creating the roles).
	migratedURL := isolatedDatabase(t)
	if _, err := base.Exec(ctx, `
CREATE ROLE rai_api NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION;
CREATE ROLE rai_worker NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION;`); err != nil {
		t.Fatalf("create cluster roles: %v", err)
	}
	if err := Migrate(ctx, migratedURL); err != nil {
		t.Fatalf("migrate upgraded DB: %v", err)
	}
	migratedConn, err := pgx.Connect(ctx, migratedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer migratedConn.Close(ctx)
	var grantOnlyLines []string
	for _, line := range strings.Split(rolesSQL, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "CREATE ROLE ") {
			continue
		}
		grantOnlyLines = append(grantOnlyLines, line)
	}
	if _, err := migratedConn.Exec(ctx, strings.Join(grantOnlyLines, "\n")); err != nil {
		t.Fatalf("apply roles.sql grants on migrated DB: %v", err)
	}

	// Every privilege granted by migrations must also exist in deploy/postgres/roles.sql.
	for _, pair := range []struct {
		label       string
		freshRole   string
		upgradeRole string
	}{
		{"rai_api", freshAPI, "rai_api"},
		{"rai_worker", freshWorker, "rai_worker"},
	} {
		freshPrivs := rolePrivileges(t, ctx, freshConn, pair.freshRole)
		upgradePrivs := rolePrivileges(t, ctx, migratedConn, pair.upgradeRole)
		if !slices.Equal(freshPrivs, upgradePrivs) {
			missingInRolesSQL := diffStrings(upgradePrivs, freshPrivs)
			extraInRolesSQL := diffStrings(freshPrivs, upgradePrivs)
			t.Fatalf("%s privilege drift between deploy/postgres/roles.sql and migrations:\n  missing in roles.sql: %v\n  extra in roles.sql:   %v",
				pair.label, missingInRolesSQL, extraInRolesSQL)
		}
	}

	// Least-privilege negative bounds: sensitive receipt, candidate and audit
	// tables must stay unreachable from runtime roles.
	for _, table := range []string{
		"model_input_receipts",
		"analysis_artifacts",
		"analysis_results",
		"analysis_load_ledger",
		"analysis_assignment_audit",
		"model_backfill_operations",
	} {
		for _, priv := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
			var allowed bool
			if err := freshConn.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, freshAPI, "public."+table, priv).Scan(&allowed); err != nil {
				t.Fatalf("check %s %s on %s: %v", freshAPI, priv, table, err)
			}
			if allowed {
				t.Fatalf("rai_api must not have %s on %s", priv, table)
			}
		}
	}
	for _, check := range []struct {
		role  string
		table string
		priv  string
	}{
		{freshAPI, "athlete_model_inputs", "INSERT"},
		{freshAPI, "athlete_model_inputs", "UPDATE"},
		{freshAPI, "athlete_model_inputs", "DELETE"},
		{freshAPI, "analysis_model_channels", "INSERT"},
		{freshAPI, "analysis_model_channels", "UPDATE"},
		{freshAPI, "analysis_model_channels", "DELETE"},
		{freshAPI, "analysis_publications", "INSERT"},
		{freshAPI, "analysis_publications", "UPDATE"},
		{freshAPI, "analysis_publications", "DELETE"},
		// Migration 77: Workout facts, packages and ingest state are Worker-only.
		{freshAPI, "workouts", "DELETE"},
		{freshAPI, "workout_packages", "DELETE"},
		{freshWorker, "model_input_receipts", "SELECT"},
		{freshWorker, "model_input_receipts", "INSERT"},
		{freshWorker, "athlete_model_inputs", "INSERT"},
		{freshWorker, "athlete_model_inputs", "UPDATE"},
		{freshWorker, "analysis_model_channels", "INSERT"},
		{freshWorker, "analysis_model_channels", "UPDATE"},
	} {
		var allowed bool
		if err := freshConn.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, check.role, "public."+check.table, check.priv).Scan(&allowed); err != nil {
			t.Fatalf("check %s %s on %s: %v", check.role, check.priv, check.table, err)
		}
		if allowed {
			t.Fatalf("%s must not have %s on %s", check.role, check.priv, check.table)
		}
	}
	// Column grants too: the API may insert an ingest row but never change it.
	for _, conn := range []struct {
		c    *pgx.Conn
		role string
	}{{freshConn, freshAPI}, {migratedConn, "rai_api"}} {
		var allowed bool
		if err := conn.c.QueryRow(ctx, `SELECT has_any_column_privilege($1, 'public.workout_ingests', 'UPDATE')`, conn.role).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		if allowed {
			t.Fatalf("%s must not update any workout_ingests column", conn.role)
		}
	}
}

func rolePrivileges(t *testing.T, ctx context.Context, conn *pgx.Conn, role string) []string {
	t.Helper()
	queries := []string{
		`SELECT 'table:' || c.relname || ':' || a.privilege_type
		 FROM pg_class c
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 CROSS JOIN LATERAL aclexplode(c.relacl) a
		 WHERE n.nspname = 'public' AND c.relkind IN ('r','v','m','p','f')
		   AND a.grantee = to_regrole($1)
		 ORDER BY 1`,
		`SELECT 'column:' || c.relname || '.' || att.attname || ':' || a.privilege_type
		 FROM pg_attribute att
		 JOIN pg_class c ON c.oid = att.attrelid
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 CROSS JOIN LATERAL aclexplode(att.attacl) a
		 WHERE n.nspname = 'public' AND att.attnum > 0 AND NOT att.attisdropped
		   AND a.grantee = to_regrole($1)
		 ORDER BY 1`,
		`SELECT 'function:' || p.oid::regprocedure::text || ':' || a.privilege_type
		 FROM pg_proc p
		 JOIN pg_namespace n ON n.oid = p.pronamespace
		 CROSS JOIN LATERAL aclexplode(p.proacl) a
		 WHERE n.nspname = 'public' AND a.grantee = to_regrole($1)
		 ORDER BY 1`,
	}
	var out []string
	for _, q := range queries {
		rows, err := conn.Query(ctx, q, role)
		if err != nil {
			t.Fatalf("query privileges for %s: %v", role, err)
		}
		items, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect privileges for %s: %v", role, err)
		}
		out = append(out, items...)
	}
	slices.Sort(out)
	return out
}

func diffStrings(a, b []string) []string {
	set := make(map[string]struct{}, len(b))
	for _, x := range b {
		set[x] = struct{}{}
	}
	var out []string
	for _, x := range a {
		if _, ok := set[x]; !ok {
			out = append(out, x)
		}
	}
	return out
}
