package syncing

import (
	"testing"
	"time"
)

func TestWorkoutIngestRetrySchedule(t *testing.T) {
	want := []time.Duration{5 * time.Second, 30 * time.Second, 5 * time.Minute, time.Hour, 6 * time.Hour}
	if WorkoutIngestAttempts != len(want)+1 {
		t.Fatalf("attempts=%d, want %d", WorkoutIngestAttempts, len(want)+1)
	}
	var total time.Duration
	for i, delay := range want {
		if got := WorkoutIngestRetryDelay(i + 1); got != delay {
			t.Fatalf("delay after attempt %d = %s, want %s", i+1, got, delay)
		}
		total += delay
	}
	if total < 6*time.Hour {
		t.Fatalf("transient retries span only %s", total)
	}
	for _, attempt := range []int{0, -1, WorkoutIngestAttempts, WorkoutIngestAttempts + 1} {
		if got := WorkoutIngestRetryDelay(attempt); got != 0 {
			t.Fatalf("delay after attempt %d = %s, want 0", attempt, got)
		}
	}
	// The lease outlives the processing budget, so a live attempt keeps its row.
	if WorkoutIngestLease <= WorkoutIngestProcessingBudget {
		t.Fatalf("lease %s does not cover the processing budget %s", WorkoutIngestLease, WorkoutIngestProcessingBudget)
	}
}

func TestWorkoutIngestReactivatableCodes(t *testing.T) {
	for _, code := range []string{WorkoutIngestAttemptsExhausted, "json_decode_timeout"} {
		if !WorkoutIngestReactivatable(code) {
			t.Fatalf("%s should be reactivatable", code)
		}
	}
	for _, code := range []string{"", "workout_ingest_rejected", "unsupported_payload", "workout_ingest_mismatch",
		"workout_identity_conflict", "sample_identity_conflict", "collector_fenced", "workout_deleted",
		"processing_failed", "processing_timeout", "workout_ingest_lease_lost"} {
		if WorkoutIngestReactivatable(code) {
			t.Fatalf("%s must stay final", code)
		}
	}
}
