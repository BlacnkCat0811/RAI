package postgres

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"rai/server/internal/workoutdetail"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Overlay copies of one fact snapshot share the memo, yet each produces what
// an unshared snapshot produces, also when built concurrently and when one
// copy has no published analysis (which clears grades in its series).
func TestDetailMemoSharedAcrossOverlayCopies(t *testing.T) {
	ref := detailProjectionFixture()
	ref.AnalysisAvailable = true
	wantDetail, wantSeries := mustJSON(t, ref.buildDetail()), mustJSON(t, ref.buildSeries())
	refPending := detailProjectionFixture()
	refPending.ID = ref.ID
	wantPendingSeries := mustJSON(t, refPending.buildSeries())

	facts := detailProjectionFixture()
	facts.ID = ref.ID
	facts.memo = &detailMemo{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := facts.overlayCopy()
			d.Parameters, d.ZoneRestHR, d.ZoneMaxHR, d.Execution = ref.Parameters, ref.ZoneRestHR, ref.ZoneMaxHR, ref.Execution
			if i%2 == 0 {
				if got := mustJSON(t, d.buildSeries()); got != wantPendingSeries {
					t.Errorf("pending series differs:\n got %s\nwant %s", got, wantPendingSeries)
				}
				return
			}
			d.AnalysisAvailable = true
			if got := mustJSON(t, d.buildDetail()); got != wantDetail {
				t.Errorf("detail differs:\n got %s\nwant %s", got, wantDetail)
			}
			if got := mustJSON(t, d.buildSeries()); got != wantSeries {
				t.Errorf("series differs:\n got %s\nwant %s", got, wantSeries)
			}
		}(i)
	}
	wg.Wait()
}

func TestDetailObsIndexMatchesFilter(t *testing.T) {
	d := detailProjectionFixture()
	d.Observations = append(d.Observations, workoutdetail.Observation{Type: workoutdetail.HeartRate, StartUs: 1, EndUs: 2, Value: 140})
	for _, kind := range []string{workoutdetail.HeartRate, workoutdetail.RunningSpeed} {
		if got, want := d.obs(kind), obsByType(d.Observations, kind); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: index %+v, filter %+v", kind, got, want)
		}
	}
	if got := d.obs(workoutdetail.RunningPower); len(got) != 0 {
		t.Fatalf("missing type returned %+v", got)
	}
}

func TestDetailCacheBounds(t *testing.T) {
	ResetWorkoutDetailCache()
	t.Cleanup(ResetWorkoutDetailCache)
	detailCache.Lock()
	defer detailCache.Unlock()
	for i := 0; i < detailCacheMaxEntries+5; i++ {
		storeDetailEntry(string(rune('a'+i)), &workoutDetailData{})
	}
	if n := detailCache.order.Len(); n != detailCacheMaxEntries || len(detailCache.entries) != n {
		t.Fatalf("entries=%d map=%d", n, len(detailCache.entries))
	}
	if _, ok := detailCache.entries["a"]; ok {
		t.Fatal("least recently used entry not evicted")
	}
	heavy := &workoutDetailData{Observations: make([]workoutdetail.Observation, detailCacheMaxWeight)}
	storeDetailEntry("heavy", heavy)
	if _, ok := detailCache.entries["heavy"]; ok {
		t.Fatal("snapshot over the whole budget was kept")
	}
	half := &workoutDetailData{Observations: make([]workoutdetail.Observation, detailCacheMaxWeight/2)}
	storeDetailEntry("h1", half)
	storeDetailEntry("h2", half)
	if detailCache.weight > detailCacheMaxWeight {
		t.Fatalf("weight %d over budget", detailCache.weight)
	}
	if _, ok := detailCache.entries["h2"]; !ok {
		t.Fatal("newest entry evicted")
	}
}

func TestVerifiedFeatureArtifactChecksEachPayloadOnce(t *testing.T) {
	calls := 0
	check := func(ok bool) func() bool { return func() bool { calls++; return ok } }
	id := "00000000-0000-4000-8000-0000000000aa"
	if verifiedFeatureArtifact("d", "s", id, 1, "bad", check(false)) || verifiedFeatureArtifact("d", "s", id, 1, "bad", check(false)) {
		t.Fatal("a mismatching payload passed")
	}
	if calls != 2 {
		t.Fatalf("a mismatch must be checked every time, calls=%d", calls)
	}
	for i := 0; i < 3; i++ {
		if !verifiedFeatureArtifact("d", "s", strings.ToUpper(id), 1, "good", check(true)) {
			t.Fatal("a matching payload failed")
		}
	}
	if calls != 3 {
		t.Fatalf("a verified payload must be checked once, calls=%d", calls)
	}
	if !verifiedFeatureArtifact("d", "s", id, 2, "good", check(true)) || calls != 4 {
		t.Fatal("another generation must be checked again")
	}
}
