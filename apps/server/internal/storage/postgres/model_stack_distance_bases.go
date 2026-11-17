package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"rai/server/internal/analysis"
	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
)

// Each day job also fills workout_distance_bases, the HR-reference-free part
// of the statistics distance distribution, for a few running Workouts that
// have no base for their current fact generation (newest first). New
// Workouts get theirs with the job their upload triggers; older ones fill in
// over later jobs. The base is a cache only: a missing row makes the read
// build the distribution from the raw samples instead, with the same result.
//
// Today's job is the one a user waits on after an upload, so it builds only a
// couple (enough for the runs just uploaded); jobs of other days fill more.
const (
	distanceBasesToday   = 2
	distanceBasesPerJob  = 8
	distanceBaseBudget   = 1500 * time.Millisecond
	distanceBaseBytesMax = 60_000
)

// distanceBaseRow is one base to store with its status: built (base set),
// failed (the Workout's own facts cannot be read; the read reports it failed,
// as the live path does) or live (too large to store; reads use raw samples).
type distanceBaseRow struct {
	id, status string
	generation int64
	base       []byte
}

type distanceBases []distanceBaseRow

// distanceBaseKey marks the day-release value carrying distance bases. It is
// written to workout_distance_bases, never published.
const distanceBaseKey = "workout_distance_bases"

// stackDistanceBases builds missing bases inside the job's read-only snapshot.
// Every Workout is read in its own savepoint: a storage error stops the
// filling for this job without failing the day release.
func stackDistanceBases(ctx context.Context, tx pgx.Tx, dataset string, limit int) (distanceBases, error) {
	started := time.Now()
	rows, err := tx.Query(ctx, `SELECT w.workout_uuid::text,COALESCE(d.generation,0)
 FROM workouts w
 LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 LEFT JOIN workout_distance_bases b ON b.dataset_id=w.dataset_id AND b.workout_uuid=w.workout_uuid
  AND b.fact_generation=COALESCE(d.generation,0) AND b.policy=$2
 WHERE w.dataset_id=$1 AND w.activity_type=37 AND b.workout_uuid IS NULL
 ORDER BY w.event_start DESC,w.workout_uuid DESC LIMIT $3`, dataset, workoutdetail.DistanceBasePolicy, limit)
	if err != nil {
		return nil, err
	}
	type target struct {
		id         string
		generation int64
	}
	targets, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (target, error) {
		var x target
		return x, r.Scan(&x.id, &x.generation)
	})
	if err != nil {
		return nil, err
	}
	var out distanceBases
	p := syncing.Principal{DatasetID: dataset}
	for _, x := range targets {
		if time.Since(started) > distanceBaseBudget {
			break
		}
		row, stopped, err := buildDistanceBase(ctx, tx, p, x.id, x.generation)
		if err != nil {
			return nil, err
		}
		if stopped != "" {
			// Visible in the job log's phases (a code, never a value or ID).
			analysis.Mark(ctx, "distance_bases_stopped_"+stopped)
			break
		}
		out = append(out, row)
	}
	return out, nil
}

// buildDistanceBase reads one Workout's facts in a savepoint. A non-empty
// stopped (the SQLSTATE, or "storage") is a storage error that ends this
// job's filling; err is a cancellation.
func buildDistanceBase(ctx context.Context, tx pgx.Tx, p syncing.Principal, id string, generation int64) (distanceBaseRow, string, error) {
	row := distanceBaseRow{id: id, status: "built", generation: generation}
	stop := func(err error) (distanceBaseRow, string, error) {
		if ctx.Err() != nil {
			return row, "", ctx.Err()
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			return row, pe.Code, nil
		}
		return row, "storage", nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return stop(err)
	}
	defer sp.Rollback(ctx)
	d, err := loadWorkoutFactsTx(ctx, sp, p, id)
	var se *syncing.Error
	switch {
	case err == nil:
		_, events := d.measured()
		base := workoutdetail.BuildDistanceBase(d.Start.UnixMicro(), d.End.UnixMicro(), d.distanceMeters(), d.Observations, events)
		if row.base, err = json.Marshal(base); err != nil || len(row.base) > distanceBaseBytesMax {
			// Too many distinct heart-rate values to store: reads stay live.
			row.status, row.base = "live", nil
		}
	case errors.As(err, &se) && se.Status < 500:
		row.status = "failed"
	default:
		return stop(err)
	}
	if err := sp.Commit(ctx); err != nil {
		return stop(err)
	}
	return row, "", nil
}

// writeDistanceBases stores bases in the publish transaction. A row never
// moves back to an older fact generation, and a Workout deleted since the
// job read it is skipped.
func writeDistanceBases(ctx context.Context, tx pgx.Tx, dataset string, rows distanceBases) error {
	for _, r := range rows {
		var base any
		if r.base != nil {
			base = r.base
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workout_distance_bases(dataset_id,workout_uuid,fact_generation,policy,status,base)
 SELECT $1,$2::uuid,$3,$4,$5,$6::jsonb WHERE EXISTS(SELECT 1 FROM workouts WHERE dataset_id=$1 AND workout_uuid=$2::uuid)
 ON CONFLICT(dataset_id,workout_uuid) DO UPDATE SET fact_generation=EXCLUDED.fact_generation,policy=EXCLUDED.policy,
  status=EXCLUDED.status,base=EXCLUDED.base,updated_at=now()
 WHERE workout_distance_bases.fact_generation<=EXCLUDED.fact_generation`,
			dataset, r.id, r.generation, workoutdetail.DistanceBasePolicy, r.status, base); err != nil {
			return err
		}
	}
	return nil
}
