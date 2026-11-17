//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

// The detail facts cache serves what an uncached read returns, and a later
// commit that adds facts to the same Workout is visible on the next read.
func TestWorkoutDetailCacheFollowsCommits(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := syncing.NewID()
	start := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	raw := realisticRun(f, id, start, 30, 1)
	acceptIngest(t, f, f.p, raw)
	processIngest(t, f.s)

	page := func() (string, string) {
		t.Helper()
		var detail, series []byte
		errs := make(chan error, 2)
		go func() {
			v, e := f.s.WorkoutDetail(ctx, f.p, id)
			if e == nil {
				detail, e = json.Marshal(v)
			}
			errs <- e
		}()
		go func() {
			v, e := f.s.WorkoutSeries(ctx, f.p, id)
			if e == nil {
				series, e = json.Marshal(v)
			}
			errs <- e
		}()
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatal(err)
		}
		return string(detail), string(series)
	}

	postgres.ResetWorkoutDetailCache()
	coldDetail, coldSeries := page()
	for i := 0; i < 3; i++ {
		warmDetail, warmSeries := page()
		if warmDetail != coldDetail || warmSeries != coldSeries {
			t.Fatalf("cached read differs from cold read (round %d)", i)
		}
	}
	const noGCT = `"averageGroundContactTimeMs":null`
	if !strings.Contains(coldDetail, noGCT) {
		t.Fatal("fixture already has ground contact time")
	}

	// A later upload of the same Workout adds a stream: a new commit.
	var samples []string
	for a := int64(0); a+5_000_000 <= 30*60*1_000_000; a += 5_000_000 {
		samples = append(samples, fmt.Sprintf("[%d,%d,250.0]", a, a+5_000_000))
	}
	extra := fmt.Sprintf(`"streams":[{"type":"HKQuantityTypeIdentifierRunningGroundContactTime","unit":"ms","status":"complete","samples":[%s]},`, strings.Join(samples, ","))
	acceptIngest(t, f, f.p, []byte(strings.Replace(string(raw), `"streams":[`, extra, 1)))
	processIngest(t, f.s)

	newDetail, newSeries := page()
	if newDetail == coldDetail || strings.Contains(newDetail, noGCT) {
		t.Fatalf("detail did not follow the new commit: %s", newDetail)
	}
	postgres.ResetWorkoutDetailCache()
	if d, s := page(); d != newDetail || s != newSeries {
		t.Fatal("read after commit differs from a cold read")
	}
}

// A commit that does not touch the Workout (another Workout, daily facts)
// keeps its cached facts: the next page open is served without a fact load
// and equals a cold read.
func TestWorkoutDetailCacheSurvivesUnrelatedCommits(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := syncing.NewID()
	start := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
	acceptIngest(t, f, f.p, realisticRun(f, id, start, 30, 1))
	processIngest(t, f.s)
	read := func() string {
		t.Helper()
		v, err := f.s.WorkoutSeries(ctx, f.p, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	revision := func() (rev int64) {
		t.Helper()
		if err := f.s.Pool.QueryRow(ctx, `SELECT commit_rev FROM datasets WHERE id=$1`, f.p.DatasetID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	postgres.ResetWorkoutDetailCache()
	cold := read()
	before, loads := revision(), postgres.WorkoutDetailCacheLoads()

	other := syncing.NewID()
	acceptIngest(t, f, f.p, realisticRun(f, other, start.Add(-24*time.Hour), 30, 2))
	processIngest(t, f.s)
	if revision() == before {
		t.Fatal("fixture: the other Workout did not commit")
	}
	if warm := read(); warm != cold {
		t.Fatal("cached read differs from the cold read")
	}
	if n := postgres.WorkoutDetailCacheLoads(); n != loads {
		t.Fatalf("an unrelated commit invalidated the cached facts (%d loads)", n-loads)
	}
	postgres.ResetWorkoutDetailCache()
	if read() != cold {
		t.Fatal("cold read after the unrelated commit changed")
	}
}
