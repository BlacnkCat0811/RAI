package postgres

import (
	"context"
	"errors"
	"fmt"
	"rai/server/internal/modelinput"
	"time"

	"github.com/jackc/pgx/v5"

	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

// RunFitnessExportSchema identifies the offline running-fitness backtest
// export. The file holds one person's health-derived features: it stays on
// the operator's machine and is never committed, logged or uploaded.
const RunFitnessExportSchema = "rai.run_fitness_backtest_export/1"

// runFitnessExportBlockDays bounds one load (the stack loader caps a query at
// vo2.MaxWorkouts Workouts).
const runFitnessExportBlockDays = 60

var (
	ErrRunFitnessExportDataset = errors.New("dataset not found or retired")
	ErrRunFitnessExportRange   = errors.New("invalid export day range")
)

// RunFitnessExportWorkout is exactly the single-run input the day stack
// builds for one Workout (stackSingle), in the revised view at CapturedAt.
type RunFitnessExportWorkout struct {
	ID                string                 `json:"id"`
	Day               string                 `json:"day"`
	Start             int64                  `json:"startUs"`
	End               int64                  `json:"endUs"`
	KnownAt           int64                  `json:"knownAtUs"`
	SourceEpoch       string                 `json:"sourceEpoch"`
	Features          *wf.RunFitnessFeatures `json:"features"`
	Reference         *rf.Reference          `json:"reference,omitempty"`
	ReferenceConflict bool                   `json:"referenceConflict,omitempty"`
	Effort            *rf.Effort             `json:"effort,omitempty"`
}

type RunFitnessExport struct {
	Schema        string `json:"schemaVersion"`
	DatasetID     string `json:"datasetID"`
	StackID       string `json:"stackID"`
	Timezone      string `json:"timezone"`
	From          string `json:"from"`
	Through       string `json:"through"`
	CapturedAt    int64  `json:"capturedAtUs"`
	FeaturePolicy string `json:"featurePolicy"`
	PolicyHash    string `json:"policyHash"`
	// LatestSource is the source the day stack would select without an
	// explicit choice (the latest usable Workout's stable source identity).
	LatestSource string                    `json:"latestSource"`
	Workouts     []RunFitnessExportWorkout `json:"workouts"`
	// Excluded counts Workouts the day stack would not score, by reason.
	Excluded map[string]int `json:"excluded"`
}

// ExportRunFitness reads the running-fitness inputs of dataset for local days
// [from, through] in one read-only repeatable-read snapshot, through the same
// loaders, reference resolution, overlap rules and effort labels as the day
// stack. It writes nothing.
func (s *Store) ExportRunFitness(ctx context.Context, dataset, stack, from, through string, captured time.Time) (RunFitnessExport, error) {
	out := RunFitnessExport{Schema: RunFitnessExportSchema, DatasetID: dataset, StackID: stack, From: from, Through: through, CapturedAt: captured.UnixMicro(),
		FeaturePolicy: wf.RunFitnessPolicy(), PolicyHash: rf.ConfigHash(), Workouts: []RunFitnessExportWorkout{}, Excluded: map[string]int{}}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `SELECT timezone FROM datasets WHERE id=$1 AND retired_at IS NULL`, dataset).Scan(&out.Timezone); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return out, ErrRunFitnessExportDataset
		}
		return out, err
	}
	loc, err := time.LoadLocation(out.Timezone)
	if err != nil {
		return out, err
	}
	first, err1 := time.ParseInLocation(time.DateOnly, from, loc)
	last, err2 := time.ParseInLocation(time.DateOnly, through, loc)
	if err1 != nil || err2 != nil || last.Before(first) {
		return out, ErrRunFitnessExportRange
	}
	if end := last.AddDate(0, 0, 1); end.After(captured) {
		last = captured.In(loc)
	} else {
		last = end
	}
	// Features computed here (cache misses) need a snapshot generation >= 1,
	// as in a day release; the dataset's latest generation stands in for the
	// release target. It is recorded in the features only, never in the
	// single-run input.
	var generation int64
	if err = tx.QueryRow(ctx, `SELECT GREATEST(COALESCE(max(generation),1),1) FROM dirty_scopes WHERE dataset_id=$1`, dataset).Scan(&generation); err != nil {
		return out, err
	}
	inputs, err := stackInputs(ctx, tx, dataset, captured, stackInputQuery{from: captured, through: captured, schemas: []string{modelinput.SchemaOverlap}})
	if err != nil {
		return out, err
	}
	_, resolutions, _ := stackAnnotations(inputs, captured, captured)
	labels := map[string]stackEffort{}
	var all []stackPendingLoad
	allAmbiguous := map[string]bool{}
	for block := first; block.Before(last); block = block.AddDate(0, 0, runFitnessExportBlockDays) {
		blockEnd := block.AddDate(0, 0, runFitnessExportBlockDays)
		if blockEnd.After(last) {
			blockEnd = last
		}
		// stackWorkouts is inclusive at both ends; drop the shared boundary.
		workouts, err := stackWorkouts(ctx, tx, Lease{DatasetID: dataset, TargetGeneration: generation}, stack, block, blockEnd, captured, 0, nil)
		if err != nil {
			return out, fmt.Errorf("load workouts: %w", err)
		}
		kept := workouts[:0]
		for _, w := range workouts {
			if w.end < blockEnd.UnixMicro() || blockEnd.Equal(last) {
				kept = append(kept, w)
			}
		}
		inputs, err := inputsForWorkouts(ctx, tx, dataset, captured, block, blockEnd, kept)
		if err != nil {
			return out, err
		}
		for id, label := range stackEffortLabels(stackEfforts(inputs, captured)) {
			labels[id] = label
		}
		resting, err := stackRestingHRFacts(ctx, tx, dataset, block.AddDate(0, 0, -120), blockEnd, captured)
		if err != nil {
			return out, err
		}
		suppressed, ambiguous := stackOverlap(kept, resolutions, captured)
		for _, w := range kept {
			w.raw = nil // features only; release raw snapshots at once
			if suppressed[w.id] {
				out.Excluded["overlap_suppressed"]++
				continue
			}
			allAmbiguous[w.id] = ambiguous[w.id]
			all = append(all, stackPendingLoad{w, stackWorkoutLoad(w, inputs, captured, resting, loc, stack, 0, ambiguous[w.id])})
		}
	}
	out.LatestSource = stackFitnessSource(all, "", allAmbiguous)
	for _, p := range all {
		w := p.w
		switch {
		case p.r.failure != "":
			out.Excluded["workout_failure"]++
			continue
		case allAmbiguous[w.id]:
			out.Excluded["overlap_ambiguous"]++
			continue
		case w.feature.RunFitness == nil:
			out.Excluded["features_missing"]++
			continue
		}
		ref, conflict := fitnessReference(p.r.ref, p.r.refConflict)
		x := RunFitnessExportWorkout{ID: w.id, Day: time.UnixMicro(w.start).In(loc).Format(time.DateOnly), Start: w.start, End: w.end, KnownAt: w.known.UnixMicro(),
			SourceEpoch: w.sourceEpoch, Features: w.feature.RunFitness, Reference: ref, ReferenceConflict: conflict}
		if e, ok := labels[w.id]; ok {
			x.Effort = &rf.Effort{Kind: e.Kind, ID: e.ID, Segment: e.Segment}
			x.KnownAt = max(x.KnownAt, e.KnownAt)
		}
		out.Workouts = append(out.Workouts, x)
	}
	return out, tx.Commit(ctx)
}

// SingleInput is the export row as the day stack's single-run input.
func (w RunFitnessExportWorkout) SingleInput() rf.SingleInput {
	return rf.SingleInput{WorkoutID: w.ID, Day: w.Day, Start: w.Start, End: w.End, KnownAt: w.KnownAt, SourceEpoch: w.SourceEpoch,
		Features: w.Features, Reference: w.Reference, ReferenceConflict: w.ReferenceConflict, Effort: w.Effort}
}
