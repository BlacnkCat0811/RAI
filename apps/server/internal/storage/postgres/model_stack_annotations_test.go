package postgres

import (
	"encoding/json"
	"testing"
	"time"

	"rai/server/internal/modelinput"
	wf "rai/server/internal/workoutfeatures"
)

func makeTestOverlapWorkout(id string, start, end time.Time) stackWorkout {
	active := end.Sub(start).Seconds()
	return stackWorkout{
		id:      id,
		dataset: "synthetic-dataset",
		start:   start.UnixMicro(),
		end:     end.UnixMicro(),
		feature: wf.WorkoutFeatures{
			WorkoutID:    id,
			DatasetID:    "synthetic-dataset",
			ActivityType: 37,
			Timing:       wf.Timing{Start: start.UnixMicro(), End: end.UnixMicro(), Active: &active},
		},
		exposure: wf.HRExposure{
			Active: []wf.Interval{{Start: start.UnixMicro(), End: end.UnixMicro()}},
		},
	}
}

func TestStackAnnotationsAndOverlapApplyPostRunResolutionsInRevisedView(t *testing.T) {
	runStart := time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)
	runEnd := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	historicalDayEnd := time.Date(2026, 11, 10, 23, 59, 59, 0, time.UTC)
	resolvedAt := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	captured := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

	wPrimary := makeTestOverlapWorkout("00000000-0000-4000-8000-000000000001", runStart, runEnd)
	wDup := makeTestOverlapWorkout("00000000-0000-4000-8000-000000000002", runStart.Add(5*time.Minute), runEnd.Add(-5*time.Minute))
	workouts := []stackWorkout{wPrimary, wDup}

	resPayload, _ := json.Marshal(map[string]string{
		"primaryWorkoutID":   wPrimary.id,
		"duplicateWorkoutID": wDup.id,
	})
	sourcePayload, _ := json.Marshal(map[string]string{
		"sourceEpoch": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	sleepPayload, _ := json.Marshal(map[string]any{"hours": 8.5})

	// 1. Overlap resolution and source selection submitted days AFTER the run must
	// still apply at both pace-analysis cutoff (runEnd) and historical day end.
	for _, tc := range []struct {
		name        string
		resFrom     time.Time
		resThrough  *time.Time
		cutoff      time.Time
		wantApplied bool
	}{
		{
			name:        "effective on run day, submitted later, evaluated at pace cutoff",
			resFrom:     runStart,
			cutoff:      runEnd,
			wantApplied: true,
		},
		{
			name:        "effective on submission day, submitted later, evaluated at historical day end",
			resFrom:     resolvedAt,
			cutoff:      historicalDayEnd,
			wantApplied: true,
		},
		{
			name:        "bounded effectiveThrough covering cutoff",
			resFrom:     runStart,
			resThrough:  ptrTime(runEnd.Add(time.Hour)),
			cutoff:      runEnd,
			wantApplied: true,
		},
		{
			name:        "bounded effectiveThrough expired before cutoff",
			resFrom:     runStart,
			resThrough:  ptrTime(runStart.Add(30 * time.Minute)),
			cutoff:      runEnd,
			wantApplied: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := []stackInput{
				{
					ID: "res-1", Kind: "workout_overlap_resolution", Schema: modelinput.SchemaOverlap,
					From: tc.resFrom, Through: tc.resThrough, Known: resolvedAt, Payload: resPayload,
				},
				{
					ID: "src-1", Kind: "source_context_selection", Schema: modelinput.SchemaSourceSelection,
					From: runStart, Known: resolvedAt, Payload: sourcePayload,
				},
			}
			_, resolutions, source := stackAnnotations(inputs, tc.cutoff, captured)
			if source != "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
				t.Fatalf("expected source context selection known at captured to apply, got %q", source)
			}
			suppressed, ambiguous := stackOverlap(workouts, resolutions, captured)
			if tc.wantApplied {
				if !suppressed[wDup.id] || suppressed[wPrimary.id] || ambiguous[wPrimary.id] || ambiguous[wDup.id] {
					t.Fatalf("expected duplicate suppressed and primary unambiguous; suppressed=%v ambiguous=%v", suppressed, ambiguous)
				}
			} else {
				if suppressed[wDup.id] || !ambiguous[wPrimary.id] || !ambiguous[wDup.id] {
					t.Fatalf("expected expired resolution not to apply; suppressed=%v ambiguous=%v", suppressed, ambiguous)
				}
			}
		})
	}

	// 2. Revoked overlap resolution or one known after captured must NOT apply.
	t.Run("revoked and future-known resolutions ignored", func(t *testing.T) {
		revokedInputs := []stackInput{
			{ID: "res-1", Kind: "workout_overlap_resolution", Schema: modelinput.SchemaOverlap, From: runStart, Known: resolvedAt, Payload: resPayload},
			{ID: "rev-1", Kind: "revocation", Schema: modelinput.SchemaOverlap, Known: resolvedAt.Add(time.Minute), Revokes: "res-1"},
		}
		_, resolutions, _ := stackAnnotations(revokedInputs, runEnd, captured)
		suppressed, ambiguous := stackOverlap(workouts, resolutions, captured)
		if len(suppressed) != 0 || !ambiguous[wPrimary.id] || !ambiguous[wDup.id] {
			t.Fatalf("revoked resolution must not suppress; suppressed=%v ambiguous=%v", suppressed, ambiguous)
		}

		futureKnown := []stackInput{
			{ID: "res-future", Kind: "workout_overlap_resolution", Schema: modelinput.SchemaOverlap, From: runStart, Known: captured.Add(time.Second), Payload: resPayload},
		}
		_, resolutions, _ = stackAnnotations(futureKnown, runEnd, captured)
		suppressed, ambiguous = stackOverlap(workouts, resolutions, captured)
		if len(suppressed) != 0 || !ambiguous[wPrimary.id] || !ambiguous[wDup.id] {
			t.Fatalf("resolution known after captured must not apply; suppressed=%v ambiguous=%v", suppressed, ambiguous)
		}
	})

	// 3. Sleep targets called with minTime(at, captured) preserve KnownAt <= at.
	t.Run("sleep target respects knowledge cutoff passed by caller", func(t *testing.T) {
		sleepInputs := []stackInput{
			{ID: "sleep-1", Kind: "sleep_target", Schema: modelinput.SchemaSleepTarget, From: runStart, Known: resolvedAt, Payload: sleepPayload},
		}
		targets, _, _ := stackAnnotations(sleepInputs, historicalDayEnd, minTime(historicalDayEnd, captured))
		if len(targets) != 0 {
			t.Fatalf("sleep target known after historicalDayEnd must be excluded under minTime(at, captured), got %+v", targets)
		}
	})
}

func ptrTime(t time.Time) *time.Time { return &t }
