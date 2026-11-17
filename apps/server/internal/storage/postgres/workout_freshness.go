package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
)

// loadWorkoutFreshnessData reads what freshness reports: the Workout's facts
// (from the detail facts cache, or one load shared with the page's concurrent
// detail and series reads), the sync batch counts and the published load. It
// is the full reference read (ReferenceWorkoutFreshness) with the cache.
func (s *Store) loadWorkoutFreshnessData(ctx context.Context, p syncing.Principal, id string) (*workoutDetailData, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	facts, err := cachedWorkoutFacts(ctx, tx, p, id)
	if err != nil {
		return nil, err
	}
	d := facts.overlayCopy()
	if err = loadWorkoutBatches(ctx, tx, p, id, d); err != nil {
		return nil, err
	}
	if err = loadDetailOverlay(ctx, tx, p, id, d, false); err != nil {
		return nil, err
	}
	return d, tx.Commit(ctx)
}

// ReferenceWorkoutFreshness builds freshness from the full, uncached detail
// snapshot (with the sync batch counts). It is the slow reference the
// lightweight read is verified against.
func (s *Store) ReferenceWorkoutFreshness(ctx context.Context, p syncing.Principal, id string) (workoutdetail.Freshness, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return workoutdetail.Freshness{}, err
	}
	defer tx.Rollback(ctx)
	d, err := loadWorkoutDetailTx(ctx, tx, p, id, false)
	if err != nil {
		return workoutdetail.Freshness{}, err
	}
	return d.buildFreshness(), tx.Commit(ctx)
}
