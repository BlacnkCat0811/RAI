package postgres

import (
	"container/list"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	wf "rai/server/internal/workoutfeatures"
)

// The detail page's running-fitness step and the read-time pace review both
// build pace zones from the Workout's raw feature snapshot (stackRaw), a second
// full read of its samples, series and route. The read cache below lets them
// share one snapshot and keeps it while the page is reopened. Worker paths do
// not use it.
//
// The snapshot depends on more than the Workout's facts, so the key, read in
// the request's own snapshot, holds every input of loadWorkoutFeatureFacts:
// the dataset epoch, the Workout's fact generation (advanced by every write of
// its facts), its route fingerprint, the model inputs (count: they are
// append-only, revocations included) that source selection reads, the latest
// deletion barrier, and the successful runs of the feature scope whose lineage
// locates deletion barriers. The snapshot's AsOf is the first reader's instant;
// with no new model input since, a later instant selects the same inputs, and
// the pace builders do not read AsOf. Every returned snapshot is shared and
// read-only.
const (
	rawCacheMaxEntries = 16
	rawCacheMaxWeight  = 2_000_000
	rawCacheTTL        = 10 * time.Minute
)

type rawCacheEntry struct {
	key    string
	raw    *wf.RawWorkoutSnapshot
	weight int
	at     time.Time
}

type rawFlight struct {
	done chan struct{}
	raw  *wf.RawWorkoutSnapshot
	err  error
}

var rawCache = struct {
	sync.Mutex
	order    *list.List
	entries  map[string]*list.Element
	weight   int
	inflight map[string]*rawFlight
}{order: list.New(), entries: map[string]*list.Element{}, inflight: map[string]*rawFlight{}}

// rawCacheLoads counts snapshot loads made on a miss (tests).
var rawCacheLoads atomic.Int64

// RawReadCacheLoads reports how many snapshot loads missed the cache.
func RawReadCacheLoads() int64 { return rawCacheLoads.Load() }

// ResetRawReadCache drops every cached snapshot (performance tests).
func ResetRawReadCache() {
	rawCache.Lock()
	defer rawCache.Unlock()
	rawCache.order.Init()
	rawCache.entries = map[string]*list.Element{}
	rawCache.weight = 0
}

// cachedStackRaw returns what stackRaw(ctx, tx, Lease{dataset, generation},
// stack, id, now, 0) reads in tx's snapshot. Errors are never cached.
func cachedStackRaw(ctx context.Context, tx pgx.Tx, dataset, stack, id string, generation int64) (*wf.RawWorkoutSnapshot, error) {
	load := func() (*wf.RawWorkoutSnapshot, error) {
		return stackRaw(ctx, tx, Lease{DatasetID: dataset, TargetGeneration: generation}, stack, id, time.Now().UTC(), 0)
	}
	var epoch, routes string
	var inputs, barrier, runs int64
	if err := tx.QueryRow(ctx, `SELECT d.epoch::text,
 (SELECT count(*)::text||':'||COALESCE(max(r.sealed_at)::text,'') FROM workout_routes r WHERE r.dataset_id=d.id AND r.workout_uuid=$2::uuid),
 (SELECT count(*) FROM athlete_model_inputs i WHERE i.dataset_id=d.id),
 (SELECT COALESCE(max(t.deleted_rev),0) FROM entity_tombstones t WHERE t.dataset_id=d.id),
 (SELECT count(*) FROM analysis_runs r WHERE r.dataset_id=d.id AND r.scope_key=$3 AND r.status='SUCCEEDED')
 FROM datasets d WHERE d.id=$1`, dataset, id, "model/"+stack+"/workout/"+id).Scan(&epoch, &routes, &inputs, &barrier, &runs); err != nil {
		return nil, err
	}
	key := strings.Join([]string{dataset, epoch, stack, strings.ToLower(id), strconv.FormatInt(generation, 10), routes,
		strconv.FormatInt(inputs, 10), strconv.FormatInt(barrier, 10), strconv.FormatInt(runs, 10)}, "|")

	rawCache.Lock()
	if el, ok := rawCache.entries[key]; ok {
		e := el.Value.(*rawCacheEntry)
		if time.Since(e.at) < rawCacheTTL {
			rawCache.order.MoveToFront(el)
			rawCache.Unlock()
			analysis.Mark(ctx, "raw_hit")
			return e.raw, nil
		}
		removeRawEntry(el)
	}
	if f, ok := rawCache.inflight[key]; ok {
		rawCache.Unlock()
		select {
		case <-f.done:
			analysis.Mark(ctx, "raw_shared")
			if f.err == nil {
				return f.raw, nil
			}
			return load()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &rawFlight{done: make(chan struct{})}
	rawCache.inflight[key] = f
	rawCache.Unlock()

	// Deferred so a panic in load still releases the key and its waiters
	// (they see an error and load on their own).
	f.err = errFlightAborted
	defer func() {
		rawCache.Lock()
		delete(rawCache.inflight, key)
		if f.err == nil {
			storeRawEntry(key, f.raw)
		}
		rawCache.Unlock()
		close(f.done)
	}()
	rawCacheLoads.Add(1)
	f.raw, f.err = load()
	analysis.Mark(ctx, "raw_miss")
	return f.raw, f.err
}

// errFlightAborted marks a shared load whose leader did not return (it
// panicked); followers fall back to their own load.
var errFlightAborted = errors.New("shared load aborted")

func storeRawEntry(key string, raw *wf.RawWorkoutSnapshot) {
	weight := rawPoints(raw) + 1
	if weight > rawCacheMaxWeight {
		return
	}
	if el, ok := rawCache.entries[key]; ok {
		removeRawEntry(el)
	}
	rawCache.entries[key] = rawCache.order.PushFront(&rawCacheEntry{key: key, raw: raw, weight: weight, at: time.Now()})
	rawCache.weight += weight
	for rawCache.order.Len() > rawCacheMaxEntries || rawCache.weight > rawCacheMaxWeight {
		removeRawEntry(rawCache.order.Back())
	}
}

func removeRawEntry(el *list.Element) {
	e := el.Value.(*rawCacheEntry)
	rawCache.order.Remove(el)
	delete(rawCache.entries, e.key)
	rawCache.weight -= e.weight
}

// prefetchDetailRaw starts loading the raw snapshot the detail page's
// running-fitness step will ask for, on its own read-only connection, while
// the request reads the Workout's facts. The step then joins this load through
// cachedStackRaw. Both sides compute the key in their own snapshots, so a
// commit in between only makes the step load its own snapshot; nothing is
// shared across different inputs. Failures are dropped: the step loads again.
func (s *Store) prefetchDetailRaw(ctx context.Context, dataset, id string) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	act, err := activeFitnessRelease(ctx, tx, dataset)
	if err != nil {
		return
	}
	var generation int64
	if tx.QueryRow(ctx, `SELECT generation FROM dirty_scopes WHERE dataset_id=$1 AND scope_key='workout:HKWorkoutTypeIdentifier:'||$2`, dataset, id).Scan(&generation) != nil {
		return
	}
	if _, err = cachedStackRaw(ctx, tx, dataset, act.stack, id, generation); err == nil {
		_ = tx.Commit(ctx)
	}
}
