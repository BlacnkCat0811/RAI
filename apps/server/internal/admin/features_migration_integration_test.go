//go:build integration

package admin

import (
	"context"
	"database/sql"
	"errors"
	"rai/server/migrations"
	"testing"

	"github.com/pressly/goose/v3"
)

func TestFeatureMigration20ToLatestRetryAndRollbackRefused(t *testing.T) {
	ctx := context.Background()
	dsn := isolatedDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.UpTo(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO datasets(id,epoch,service_id,commit_rev) VALUES('10000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000002','10000000-0000-4000-8000-000000000003',42)`); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err = db.QueryRowContext(ctx, `SELECT (to_jsonb(d) - 'synthetic_test')::text FROM datasets d`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = Migrate(ctx, dsn); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.QueryRowContext(ctx, `SELECT (to_jsonb(d) - 'synthetic_test')::text FROM datasets d`).Scan(&after); err != nil || before != after {
		t.Fatal("migration rewrote identity", err)
	}
	if err = MigrateDown(ctx, dsn); !errors.Is(err, ErrMigrationIrreversible) {
		t.Fatal("destructive rollback allowed", err)
	}
	var version, tables int
	if err = db.QueryRowContext(ctx, `SELECT (SELECT max(version_id) FROM goose_db_version WHERE is_applied),(SELECT count(*) FROM information_schema.tables WHERE table_schema='public')`).Scan(&version, &tables); err != nil || int64(version) != migrations.LatestVersion() || tables != 67 { // +model_workout_failures (59), +workout_distance_bases (67), +workout_feature_cache (75)
		t.Fatal("unexpected schema", version, tables, err)
	}
}
