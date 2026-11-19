package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
)

// MaxDistributionWindow bounds one statistics request (a calendar month plus
// slack); MaxDistributionWorkouts bounds its work.
const (
	MaxDistributionWindow   = 45 * 24 * time.Hour
	MaxDistributionWorkouts = 200
)

type WorkoutDistanceItem = workoutdetail.WorkoutDistanceItem

// distributionCache keeps computed distributions in process memory. The key
// holds every input of the calculation (fact generation and hash, enrichment
// state, the HR reference values and the policy), so an entry cannot go stale;
// GET requests never write to the database.
var distributionCache = struct {
	sync.Mutex
	m map[string]WorkoutDistanceItem
}{m: map[string]WorkoutDistanceItem{}}

const distributionCacheMax = 4096

// ResetDistributionCache drops every cached distribution. Performance tests
// use it to measure the cold read.
func ResetDistributionCache() {
	distributionCache.Lock()
	defer distributionCache.Unlock()
	distributionCache.m = map[string]WorkoutDistanceItem{}
}

// distributionHRReferenceSQL is hrReferenceAtSQL evaluated per Workout of
// the outer query, at its start.
var distributionHRReferenceSQL = strings.NewReplacer("$1", "w.dataset_id", "$2", "w.event_start").Replace(hrReferenceAtSQL)

// WorkoutDistanceDistributions returns the distance distribution of every
// running Workout that starts in [from, to), computed from the same facts and
// HR reference as the detail page, in one read-only snapshot.
func (s *Store) WorkoutDistanceDistributions(ctx context.Context, p syncing.Principal, from, to time.Time) ([]WorkoutDistanceItem, error) {
	if !to.After(from) || to.Sub(from) > MaxDistributionWindow {
		return nil, syncing.Fail(422, "invalid_statistics_window")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// One query reads every input of the cache key: the Workout's fact
	// identity, the active stack's result (its HR reference evidence) and the
	// explicit HR reference effective at the Workout start.
	rows, err := tx.Query(ctx, `SELECT w.workout_uuid::text,w.event_start,encode(w.content_sha256,'hex'),COALESCE(d.generation,0),
 (SELECT count(*)::text||':'||COALESCE(max(e.observed_at_us),0)::text FROM workout_enrichments e WHERE e.dataset_id=w.dataset_id AND e.workout_uuid=w.workout_uuid),
 q.qualification,q.load,h.id,h.effective_from,h.payload,b.status,b.base
 FROM workouts w LEFT JOIN dirty_scopes d ON d.dataset_id=w.dataset_id AND d.scope_key='workout:HKWorkoutTypeIdentifier:'||w.workout_uuid::text
 LEFT JOIN workout_distance_bases b ON b.dataset_id=w.dataset_id AND b.workout_uuid=w.workout_uuid
  AND b.fact_generation=COALESCE(d.generation,0) AND b.policy=$5
 LEFT JOIN LATERAL (SELECT r.feature->'qualification' qualification,r.load FROM model_workout_results r
  WHERE r.dataset_id=w.dataset_id AND r.stack_id=`+productActiveStack+` AND r.workout_uuid=w.workout_uuid LIMIT 1) q ON true
 LEFT JOIN LATERAL (`+distributionHRReferenceSQL+`) h(id,effective_from,payload) ON (q.load->'heartRateReference') IS NULL
 WHERE w.dataset_id=$1 AND w.activity_type=37 AND w.event_start>=$2 AND w.event_start<$3
 ORDER BY w.event_start,w.workout_uuid LIMIT $4`, p.DatasetID, from, to, MaxDistributionWorkouts+1, workoutdetail.DistanceBasePolicy)
	if err != nil {
		return nil, err
	}
	type target struct {
		id, hash, enriched string
		start              time.Time
		generation         int64
		qualification      []byte
		load               []byte
		refID              *string
		refFrom            *time.Time
		refPayload         []byte
		baseStatus         *string
		base               []byte
	}
	targets, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (target, error) {
		var x target
		return x, r.Scan(&x.id, &x.start, &x.hash, &x.generation, &x.enriched, &x.qualification, &x.load, &x.refID, &x.refFrom, &x.refPayload, &x.baseStatus, &x.base)
	})
	if err != nil {
		return nil, err
	}
	if len(targets) > MaxDistributionWorkouts {
		return nil, syncing.Fail(422, "statistics_window_too_large")
	}
	analysis.Mark(ctx, "list")
	defer analysis.Mark(ctx, "distributions")
	out := make([]WorkoutDistanceItem, 0, len(targets))
	for _, x := range targets {
		// Use the published reference when present, including unavailable
		// components. Only legacy rows fall back to an event-time setting.
		refs := &workoutDetailData{ID: x.id}
		if err := applyModelQualification(x.qualification, x.load, refs); err != nil {
			return nil, err
		}
		rest, maxHR := refs.HistoricalRestHR, refs.HistoricalMaxHR
		if refs.ReferenceEvidence == nil && x.refID != nil && x.refFrom != nil {
			if ref := parseHRReference(*x.refID, *x.refFrom, x.refPayload); ref != nil && ref.RestingHR != nil {
				rest, maxHR = *ref.RestingHR, ref.MaxHR
			}
		}
		// The worker's stored base for this fact generation needs no raw read.
		if item, ok := distributionFromBase(x.id, x.baseStatus, x.base, rest, maxHR); ok {
			out = append(out, item)
			continue
		}
		key := p.DatasetID + "|" + x.id + "|" + x.hash + "|" + strconv.FormatInt(x.generation, 10) + "|" + x.enriched + "|" +
			strconv.FormatFloat(rest, 'g', -1, 64) + "|" + strconv.FormatFloat(maxHR, 'g', -1, 64) + "|distance-zones/v1"
		distributionCache.Lock()
		item, ok := distributionCache.m[key]
		distributionCache.Unlock()
		if !ok {
			item = WorkoutDistanceItem{WorkoutID: x.id, Status: "failed"}
			// Only the synced facts feed the distribution: no analysis overlay,
			// and the detail facts cache is left to the detail page.
			d, err := loadWorkoutFactsTx(ctx, tx, p, x.id)
			var se *syncing.Error
			switch {
			case err == nil:
				_, events := d.measured()
				item.Distribution = workoutdetail.BuildDistanceDistribution(d.Start.UnixMicro(), d.End.UnixMicro(), d.distanceMeters(), d.Observations, events, rest, maxHR)
				item.Status = "unavailable"
				if item.Distribution != nil {
					item.Status = "available"
				}
			case errors.As(err, &se) && se.Status < 500:
				// This Workout's own facts cannot be read (too large, invalid).
			default:
				return nil, err
			}
			distributionCache.Lock()
			if len(distributionCache.m) >= distributionCacheMax {
				distributionCache.m = map[string]WorkoutDistanceItem{}
			}
			distributionCache.m[key] = item
			distributionCache.Unlock()
		}
		out = append(out, item)
	}
	return out, tx.Commit(ctx)
}

// distributionFromBase serves one Workout from its stored base: built gives
// the distribution for this HR reference, failed the same failed item as the
// live path. ok=false (no row, a live row, an unreadable base) means: build
// it from the raw samples.
func distributionFromBase(id string, status *string, raw []byte, rest, maxHR float64) (WorkoutDistanceItem, bool) {
	item := WorkoutDistanceItem{WorkoutID: id, Status: "failed"}
	if status == nil {
		return item, false
	}
	switch *status {
	case "failed":
		return item, true
	case "built":
		var base workoutdetail.DistanceBase
		if json.Unmarshal(raw, &base) != nil || base.Policy != workoutdetail.DistanceBasePolicy {
			return item, false
		}
		item.Distribution = base.Distribution(rest, maxHR)
		item.Status = "unavailable"
		if item.Distribution != nil {
			item.Status = "available"
		}
		return item, true
	}
	return item, false
}
