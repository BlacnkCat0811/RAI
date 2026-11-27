package postgres

import (
	"container/list"
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	"rai/server/internal/syncing"
)

// The detail page reads /detail and /series at the same time, and both need
// the same Workout facts (samples, series points, route). The facts cache
// lets one request load them and the other reuse them, and keeps them while
// the page is polled or reopened.
//
// The key is read in the request's own snapshot: the dataset and its epoch,
// the Workout's fact generation (its 'workout:HKWorkoutTypeIdentifier:<id>'
// dirty scope) and a fingerprint of its routes (count and latest seal). Every
// write of the facts loadWorkoutFactsTx reads advances that generation in the
// same transaction: a bundle that changes anything bumps it directly, a
// deleted sample through the workout_samples cascade trigger, a sealed series
// through its trigger; route deletions count as a bundle change. The
// deletion-only path that skips the bump runs only for a deleted Workout,
// which has no detail. The route fingerprint is a cheap second guard for
// route rows changed outside the sync paths (with the TTL below). Writes to
// other Workouts or daily health facts leave the key alone, so the entry
// survives them. The analysis overlay is never cached.
const (
	detailCacheMaxEntries = 32
	// detailCacheMaxWeight bounds memory by observations plus route points
	// (about 100 bytes each once decoded).
	detailCacheMaxWeight = 2_000_000
	// detailCacheTTL also retires entries a tool outside the sync paths might
	// have made stale.
	detailCacheTTL = 10 * time.Minute
)

type detailCacheEntry struct {
	key    string
	facts  *workoutDetailData
	weight int
	at     time.Time
}

type detailFlight struct {
	done  chan struct{}
	facts *workoutDetailData
	err   error
}

var detailCache = struct {
	sync.Mutex
	order    *list.List // front is most recently used
	entries  map[string]*list.Element
	weight   int
	inflight map[string]*detailFlight
}{order: list.New(), entries: map[string]*list.Element{}, inflight: map[string]*detailFlight{}}

// detailCacheLoads counts fact loads made on a cache miss.
var detailCacheLoads atomic.Int64

// WorkoutDetailCacheLoads reports how many fact loads missed the cache; tests
// use it to see whether a read was served from the cache.
func WorkoutDetailCacheLoads() int64 { return detailCacheLoads.Load() }

// ResetWorkoutDetailCache drops every cached fact snapshot. Performance tests
// use it to measure the cold read.
func ResetWorkoutDetailCache() {
	detailCache.Lock()
	defer detailCache.Unlock()
	detailCache.order.Init()
	detailCache.entries = map[string]*list.Element{}
	detailCache.weight = 0
}

// detailFactsKey reads the cache key of the Workout's facts in tx's snapshot.
func detailFactsKey(ctx context.Context, tx pgx.Tx, p syncing.Principal, id string) (string, error) {
	var epoch, routes string
	var generation int64
	if err := tx.QueryRow(ctx, `SELECT d.epoch::text,
 COALESCE((SELECT s.generation FROM dirty_scopes s WHERE s.dataset_id=d.id AND s.scope_key='workout:HKWorkoutTypeIdentifier:'||$2::uuid::text),0),
 (SELECT count(*)::text||':'||COALESCE(max(r.sealed_at)::text,'') FROM workout_routes r WHERE r.dataset_id=d.id AND r.workout_uuid=$2::uuid)
 FROM datasets d WHERE d.id=$1`, p.DatasetID, id).Scan(&epoch, &generation, &routes); err != nil {
		return "", err
	}
	return p.DatasetID + "|" + epoch + "|" + strings.ToLower(id) + "|" + strconv.FormatInt(generation, 10) + "|" + routes, nil
}

// peekWorkoutFacts returns the cached facts for key, or nil; it never loads.
func peekWorkoutFacts(key string) *workoutDetailData {
	detailCache.Lock()
	defer detailCache.Unlock()
	el, ok := detailCache.entries[key]
	if !ok {
		return nil
	}
	e := el.Value.(*detailCacheEntry)
	if time.Since(e.at) >= detailCacheTTL {
		return nil
	}
	detailCache.order.MoveToFront(el)
	return e.facts
}

// cachedWorkoutFacts returns the Workout's facts as loadWorkoutFactsTx reads
// them in tx's snapshot. Concurrent requests for the same key share one load.
// The result is shared: callers take overlayCopy and never modify facts.
func cachedWorkoutFacts(ctx context.Context, tx pgx.Tx, p syncing.Principal, id string) (*workoutDetailData, error) {
	key, err := detailFactsKey(ctx, tx, p, id)
	if err != nil {
		return nil, err
	}

	detailCache.Lock()
	if el, ok := detailCache.entries[key]; ok {
		e := el.Value.(*detailCacheEntry)
		if time.Since(e.at) < detailCacheTTL {
			detailCache.order.MoveToFront(el)
			detailCache.Unlock()
			analysis.Mark(ctx, "facts_hit")
			return e.facts, nil
		}
		removeDetailEntry(el)
	}
	if f, ok := detailCache.inflight[key]; ok {
		detailCache.Unlock()
		select {
		case <-f.done:
			analysis.Mark(ctx, "facts_shared")
			if f.err == nil {
				return f.facts, nil
			}
			// The leader's request failed (it may have been cancelled): load
			// in this request's own snapshot, which has the same revision.
			return loadWorkoutFactsTx(ctx, tx, p, id)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &detailFlight{done: make(chan struct{})}
	detailCache.inflight[key] = f
	detailCache.Unlock()

	// Deferred so a panic in the load still releases the key and its waiters.
	f.err = errFlightAborted
	defer func() {
		detailCache.Lock()
		delete(detailCache.inflight, key)
		if f.err == nil {
			storeDetailEntry(key, f.facts)
		}
		detailCache.Unlock()
		close(f.done)
	}()
	detailCacheLoads.Add(1)
	f.facts, f.err = loadWorkoutFactsTx(ctx, tx, p, id)
	analysis.Mark(ctx, "facts_miss")
	return f.facts, f.err
}

// storeDetailEntry adds facts and evicts least recently used entries over the
// bounds. A snapshot heavier than the whole budget is not kept. Callers hold
// the lock.
func storeDetailEntry(key string, facts *workoutDetailData) {
	weight := len(facts.Observations) + len(facts.RoutePoints) + 1
	if weight > detailCacheMaxWeight {
		return
	}
	if el, ok := detailCache.entries[key]; ok {
		removeDetailEntry(el)
	}
	detailCache.entries[key] = detailCache.order.PushFront(&detailCacheEntry{key: key, facts: facts, weight: weight, at: time.Now()})
	detailCache.weight += weight
	for detailCache.order.Len() > detailCacheMaxEntries || detailCache.weight > detailCacheMaxWeight {
		removeDetailEntry(detailCache.order.Back())
	}
}

func removeDetailEntry(el *list.Element) {
	e := el.Value.(*detailCacheEntry)
	detailCache.order.Remove(el)
	delete(detailCache.entries, e.key)
	detailCache.weight -= e.weight
}
