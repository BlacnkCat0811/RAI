package postgres

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A replay without a transaction must not read: a Workout missing from the
// preloaded snapshots returns an error instead of dereferencing a nil tx.
func TestPaceReplayWithoutTxRequiresPreloadedRaw(t *testing.T) {
	at := time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC)
	pre := &paceInputs{readTime: true, raws: map[string]preloadedRaw{}}
	rel := &paceRelease{stack: "synthetic", tz: "UTC", fiveZone: true}
	_, err := computePaceAnalysis(context.Background(), nil, "synthetic-dataset", "00000000-0000-4000-8000-000000000001",
		at, at.Add(time.Hour), 1, at.Add(2*time.Hour), rel, nil, pre)
	if !errors.Is(err, errPaceRawNotPreloaded) {
		t.Fatalf("missing preloaded raw without tx: err=%v, want errPaceRawNotPreloaded", err)
	}
}
