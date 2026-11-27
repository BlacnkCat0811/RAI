package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	am "rai/server/internal/athletemodel"
	lt "rai/server/internal/lactatethreshold"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/modelrelease"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/syncing"
)

// Field tests: read-only views over a Workout's neutral features, the
// confirmed effort labels and the published running-fitness and threshold
// states. Nothing here writes; confirming a test is the existing
// workout-efforts model input.

const fieldTestHistoryMax = 50

func fieldTestReadTx(ctx context.Context, s *Store) (pgx.Tx, error) {
	return s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}

// datasetGeneration is a snapshot generation >= 1 for computing features of
// Workouts without a cached row (see ExportRunFitness).
func datasetGeneration(ctx context.Context, tx pgx.Tx, dataset string) (int64, error) {
	var generation int64
	err := tx.QueryRow(ctx, `SELECT GREATEST(COALESCE(max(generation),1),1) FROM dirty_scopes WHERE dataset_id=$1`, dataset).Scan(&generation)
	return generation, err
}

// runFitnessWorkoutInput builds one Workout's single-run input exactly as the
// day stack does (features through the stack loader and its cache, the
// event-time heart-rate reference), without an effort label.
func runFitnessWorkoutInput(ctx context.Context, tx pgx.Tx, dataset, stack string, loc *time.Location, id string, captured time.Time) (rf.SingleInput, error) {
	var start, end time.Time
	err := tx.QueryRow(ctx, `SELECT event_start,event_end FROM workouts WHERE dataset_id=$1 AND workout_uuid::text=lower($2) AND activity_type=37`, dataset, id).Scan(&start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return rf.SingleInput{}, am.ErrRunningFitnessNotFound
	}
	if err != nil {
		return rf.SingleInput{}, err
	}
	generation, err := datasetGeneration(ctx, tx, dataset)
	if err != nil {
		return rf.SingleInput{}, err
	}
	workouts, err := stackWorkouts(ctx, tx, Lease{DatasetID: dataset, TargetGeneration: generation}, stack, end, end, captured, 0, nil)
	if err != nil {
		return rf.SingleInput{}, err
	}
	var w *stackWorkout
	for i := range workouts {
		if workouts[i].id == strings.ToLower(id) {
			w = &workouts[i]
		}
	}
	if w == nil {
		return rf.SingleInput{}, am.ErrRunningFitnessNotFound
	}
	w.raw = nil
	if w.failure != "" || w.feature.RunFitness == nil {
		return rf.SingleInput{}, am.ErrFeaturesNotReady
	}
	resting, err := stackRestingHRFacts(ctx, tx, dataset, start.AddDate(0, 0, -120), end, captured)
	if err != nil {
		return rf.SingleInput{}, err
	}
	inputs, err := stackInputs(ctx, tx, dataset, captured, stackInputQuery{from: start, through: start, schemas: hrInputSchemas, backfillMax: true})
	if err != nil {
		return rf.SingleInput{}, err
	}
	load := stackWorkoutLoad(*w, inputs, captured, resting, loc, stack, 0, false)
	ref, conflict := fitnessReference(load.ref, load.refConflict)
	return rf.SingleInput{WorkoutID: w.id, Day: time.UnixMicro(w.start).In(loc).Format(time.DateOnly), Start: w.start, End: w.end, KnownAt: w.known.UnixMicro(),
		SourceEpoch: w.sourceEpoch, Features: w.feature.RunFitness, Reference: ref, ReferenceConflict: conflict}, nil
}

// ReadFieldTestSuggestion suggests the main segment of a Workout for protocol,
// or, with startOffset, evaluates that start (the confirm screen's stepper).
func (s *Store) ReadFieldTestSuggestion(ctx context.Context, p syncing.Principal, id, protocol string, startOffset *float64) (am.FieldTestSuggestion, error) {
	defer analysis.Mark(ctx, "field_test_suggestion")
	out := am.FieldTestSuggestion{SchemaVersion: am.FieldTestSuggestionSchema, WorkoutID: strings.ToLower(id)}
	if _, ok := rf.TestProtocols[protocol]; !ok {
		return out, am.ErrFieldTestProtocol
	}
	tx, err := fieldTestReadTx(ctx, s)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	act, err := activeFitnessRelease(ctx, tx, p.DatasetID)
	if err != nil {
		return out, err
	}
	loc, err := time.LoadLocation(act.tz)
	if err != nil {
		return out, ErrModelProjection
	}
	captured := time.Now().UTC()
	in, err := runFitnessWorkoutInput(ctx, tx, p.DatasetID, act.stack, loc, id, captured)
	if err != nil {
		return out, err
	}
	analysis.Mark(ctx, "field_test_inputs")
	if startOffset != nil {
		out.Segment = rf.EvaluateTestSegment(in, protocol, *startOffset)
		out.Fits = !slices.ContainsFunc(out.Segment.Checks, func(c rf.TestCheck) bool {
			return c.Code == "record_too_short" || c.Code == "test_main_incomplete" || c.Code == "test_main_bounds_mismatch"
		})
	} else {
		out.Segment, out.Fits = rf.SuggestTestSegment(in, protocol)
	}
	return out, tx.Commit(ctx)
}

// fieldTestProtocolOf maps a confirmed effort label to its test protocol.
func fieldTestProtocolOf(e stackEffort) (string, bool) {
	if e.Segment == nil {
		return "", false
	}
	switch {
	case modelinput.IsTT30(e.Kind, e.Segment.Duration):
		return rf.TestProtocolTT30, true
	case e.Kind == "speed_test" && e.Segment.Protocol == rf.TestProtocolSpeed6:
		return rf.TestProtocolSpeed6, true
	}
	return "", false
}

type fieldTestRecord struct {
	effort     stackEffort
	start, end time.Time
}

func (r fieldTestRecord) afterDay(loc *time.Location) string {
	return r.end.In(loc).Format(time.DateOnly)
}

// fieldTestRecords resolves current labels, then applies the limit in workout
// chronology. A protocol filter keeps other test types out of the retest lookup.
func fieldTestRecords(ctx context.Context, tx pgx.Tx, dataset, protocol string, captured time.Time, limit int) ([]fieldTestRecord, error) {
	type candidate struct {
		id         string
		start, end time.Time
	}
	var out []fieldTestRecord
	var before *time.Time
	beforeID := ""
	for len(out) < limit {
		rows, err := tx.Query(ctx, `SELECT w.workout_uuid::text,w.event_start,w.event_end FROM workouts w
 WHERE w.dataset_id=$1 AND w.activity_type=37
 AND ($2::timestamptz IS NULL OR w.event_start<$2 OR (w.event_start=$2 AND w.workout_uuid::text>$3))
 AND EXISTS (SELECT 1 FROM athlete_model_inputs i WHERE i.dataset_id=w.dataset_id AND i.kind='workout_effort'
  AND i.input_schema='rai.workout_effort/1' AND lower(i.payload->>'workoutID')=w.workout_uuid::text
  AND i.created_at<=$4 AND i.effective_from<=$4 AND (i.effective_through IS NULL OR i.effective_through>$4)
  AND (i.payload->>'mode'='maximal_time_trial' AND i.payload->'segment' IS NOT NULL AND ($5='' OR $5=$6)
    OR i.payload->>'mode'='speed_test' AND i.payload->'segment'->>'protocol'=$7 AND ($5='' OR $5=$7)))
 ORDER BY w.event_start DESC,w.workout_uuid LIMIT $8`, dataset, before, beforeID, captured, protocol,
			rf.TestProtocolTT30, rf.TestProtocolSpeed6, fieldTestHistoryMax)
		if err != nil {
			return nil, err
		}
		page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
			var c candidate
			err := row.Scan(&c.id, &c.start, &c.end)
			return c, err
		})
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		ids := make([]string, 0, len(page))
		for _, c := range page {
			ids = append(ids, c.id)
		}
		inputs, err := stackInputs(ctx, tx, dataset, captured, stackInputQuery{
			from: captured, through: captured, schemas: []string{modelinput.SchemaWorkoutEffort}, workouts: ids,
		})
		if err != nil {
			return nil, err
		}
		labels := stackEffortLabels(stackEfforts(inputs, captured))
		for _, c := range page {
			if e := labels[c.id]; len(out) < limit {
				if kind, ok := fieldTestProtocolOf(e); ok && (protocol == "" || kind == protocol) {
					out = append(out, fieldTestRecord{effort: e, start: c.start, end: c.end})
				}
			}
		}
		last := page[len(page)-1]
		before, beforeID = &last.start, last.id
		if len(page) < fieldTestHistoryMax {
			break
		}
	}
	return out, nil
}

func (r fieldTestRecord) hasEvidence(st rf.State) bool {
	return slices.ContainsFunc(st.Evidence, func(e rf.EvidenceRef) bool {
		return e.WorkoutID == r.effort.WorkoutID && e.Type == r.effort.Kind
	})
}

// ReadFieldTests lists confirmed field tests (30-minute time trials and
// six-minute speed tests), newest first, with
// the model's verdict and the published states before the start day and at
// the end of the finish day.
func (s *Store) ReadFieldTests(ctx context.Context, p syncing.Principal, limit int) (am.FieldTestHistory, error) {
	defer analysis.Mark(ctx, "field_test_history")
	out := am.FieldTestHistory{SchemaVersion: am.FieldTestHistorySchema, Tests: []am.FieldTestEntry{}}
	if limit < 1 || limit > fieldTestHistoryMax {
		limit = fieldTestHistoryMax
	}
	tx, err := fieldTestReadTx(ctx, s)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	act, err := activeFitnessRelease(ctx, tx, p.DatasetID)
	if err != nil {
		return out, err
	}
	loc, err := time.LoadLocation(act.tz)
	if err != nil {
		return out, ErrModelProjection
	}
	captured := time.Now().UTC()
	tests, err := fieldTestRecords(ctx, tx, p.DatasetID, "", captured, limit)
	if err != nil {
		return out, err
	}
	var days []string
	for _, t := range tests {
		days = append(days, t.start.In(loc).AddDate(0, 0, -1).Format(time.DateOnly), t.afterDay(loc))
	}
	states, thresholds, err := publishedFitnessAndThreshold(ctx, tx, p.DatasetID, act.stack, act.tz, days)
	if err != nil {
		return out, err
	}
	analysis.Mark(ctx, "field_test_publications")
	for _, t := range tests {
		day := t.start.In(loc).Format(time.DateOnly)
		before := t.start.In(loc).AddDate(0, 0, -1).Format(time.DateOnly)
		after := t.afterDay(loc)
		protocol, _ := fieldTestProtocolOf(t.effort)
		entry := am.FieldTestEntry{WorkoutID: t.effort.WorkoutID, Day: day, StartUs: t.start.UnixMicro(), EndUs: t.end.UnixMicro(), EffortID: t.effort.ID, Protocol: protocol}
		in, err := runFitnessWorkoutInput(ctx, tx, p.DatasetID, act.stack, loc, t.effort.WorkoutID, captured)
		switch {
		case errors.Is(err, am.ErrFeaturesNotReady):
			entry.Segment = rf.TestSegment{Protocol: protocol, StartOffset: t.effort.Segment.StartOffset, Duration: t.effort.Segment.Duration, Expected: "not_counted",
				Checks: []rf.TestCheck{{Code: "features_unavailable", Level: "invalid"}}}
		case err != nil:
			return out, err
		default:
			entry.Segment = rf.EvaluateConfirmedTestSegment(in, protocol, *t.effort.Segment)
		}
		if st, ok := states[before]; ok {
			entry.Before = fieldTestSnapshot(st, thresholds[before])
		} else {
			// No clean publication of the day before (outside the backfilled
			// history or not yet published): replay the state at the end of
			// that day exactly as the pace review does. No threshold result
			// exists for a replay.
			cutoff, _ := time.ParseInLocation(time.DateOnly, day, loc)
			st, err := replayFitnessAt(ctx, tx, p.DatasetID, act.stack, loc, cutoff, captured)
			if err != nil {
				return out, err
			}
			if st.Params.A != nil || st.Params.VT != nil {
				entry.Before = fieldTestSnapshot(st, nil)
				entry.Before.Date, entry.Before.Replayed = before, true
			}
		}
		st, ok := states[after]
		entry.Updating = !ok
		entry.Status = fieldTestStatus(entry.Segment.Expected)
		if ok {
			entry.After = fieldTestSnapshot(st, thresholds[after])
			if th := thresholds[after]; th != nil && th.AnchorHash == st.InputHash {
				for _, d := range th.Diagnostics {
					if d.WorkoutID == entry.WorkoutID && slices.Contains(d.Reasons, "tt_hr_not_settled") {
						entry.Segment.Checks = append(entry.Segment.Checks, rf.TestCheck{Code: "hr_not_settled", Level: "advice"})
					}
				}
			}
			entry.Status = "not_counted"
			for _, single := range st.Singles {
				if single.WorkoutID == t.effort.WorkoutID && single.Race != nil && single.Race.Kind == t.effort.Kind {
					entry.Status = fieldTestStatus(single.Race.Status)
					break
				}
			}
			// Singles only contains workouts starting on the publication day.
			// Across midnight the finish-day release records the result in Evidence.
			if after != day && t.hasEvidence(st) {
				entry.Status = fieldTestStatus(entry.Segment.Expected)
			}
		}
		out.Tests = append(out.Tests, entry)
	}
	return out, tx.Commit(ctx)
}

func fieldTestStatus(raceStatus string) string {
	switch raceStatus {
	case "supported":
		return "counted"
	case "limited":
		return "limited"
	}
	return "not_counted"
}

func fieldTestSnapshot(st rf.State, threshold *lt.Result) *am.FieldTestSnapshot {
	out := &am.FieldTestSnapshot{Date: st.Date, ThresholdSpeedMPS: st.Dimensions.Threshold.SpeedMPS, ThresholdPace: st.Dimensions.Threshold.PaceSecKm,
		ThresholdStatus: st.Dimensions.Threshold.Status, SpeedMPS: st.Dimensions.Speed.SpeedMPS, SpeedPace: st.Dimensions.Speed.PaceSecKm,
		SpeedStatus: st.Dimensions.Speed.Status, Predictions: []rf.Prediction{}}
	for _, p := range st.Predictions {
		if p.Distance == "5k" || p.Distance == "10k" {
			out.Predictions = append(out.Predictions, p)
		}
	}
	for _, z := range st.Zones.Zones {
		switch z.Name {
		case "Z4":
			z := z
			out.Z4 = &z
		case "Z5":
			z := z
			out.Z5 = &z
		}
	}
	// The threshold belongs to this state only when it was computed from the
	// same running-fitness input.
	if threshold != nil && threshold.AnchorHash == st.InputHash {
		if threshold.Pace != nil {
			out.ThresholdPaceBase = threshold.Pace.Basis
		}
		out.ThresholdHR, out.ThresholdHRMethod, out.ThresholdHRBasis = threshold.HeartRate.BPM, threshold.HeartRate.Method, threshold.HeartRate.Basis
	}
	return out
}

// publishedFitnessAndThreshold reads the clean published running-fitness
// states and the clean lactate threshold results of the same days. Each metric
// family is published by its own run, so the threshold is located by day scope
// and family; it is attached to a state only when computed from that state's
// input (fieldTestSnapshot checks fitnessInputHash).
func publishedFitnessAndThreshold(ctx context.Context, tx pgx.Tx, dataset, stack, tz string, days []string) (map[string]rf.State, map[string]*lt.Result, error) {
	states, _, err := publishedFitnessDays(ctx, tx, dataset, stack, tz, days)
	if err != nil || len(states) == 0 {
		return states, map[string]*lt.Result{}, err
	}
	thresholds := map[string]*lt.Result{}
	scopes := make([]string, 0, len(states))
	for d := range states {
		scopes = append(scopes, modelmanifest.DayScope(stack, d))
	}
	rows, err := tx.Query(ctx, `WITH s AS MATERIALIZED (
 SELECT p.day,r.id AS run,r.target_generation,r.lineage->>'manifestSHA256' AS manifest
 FROM analysis_publications p
 JOIN analysis_runs r ON r.dataset_id=p.dataset_id AND r.id=p.published_run_id AND r.scope_key=p.scope_key AND r.target_generation=p.generation AND r.status='SUCCEEDED'
 JOIN dirty_scopes d ON d.dataset_id=p.dataset_id AND d.scope_key=p.scope_key AND d.generation=p.generation AND d.clean_generation=p.generation
 WHERE p.dataset_id=$1 AND p.scope_key=ANY($2) AND p.metric_family=$4)
SELECT s.day::text,a.payload,encode(a.content_sha256,'hex'),a.schema_version,s.target_generation,s.manifest
 FROM s `+publishedArtifactLateral("s.run", "$3")+` LIMIT 400`, dataset, scopes, lt.ArtifactKey, lt.Family)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var a publishedModelArtifact
		if err := rows.Scan(&day, &a.Payload, &a.ContentHash, &a.Schema, &a.Generation, &a.ManifestSHA); err != nil {
			return nil, nil, err
		}
		a.Algorithm, a.Version = lt.Algorithm, lt.Version
		release, ok := modelrelease.Lookup(stack, a.ManifestSHA, tz)
		if !ok {
			continue
		}
		var r lt.Result
		if !validThresholdArtifact(dataset, a, release) || json.Unmarshal(a.Payload, &r) != nil {
			continue
		}
		thresholds[day] = &r
	}
	return states, thresholds, rows.Err()
}

// ReadFieldTestGuide prepares a test: preparation advice, pacing from the
// current published running fitness (or a recent result), retest status and
// the guided watch structure.
func (s *Store) ReadFieldTestGuide(ctx context.Context, p syncing.Principal, protocol string, recent *rf.RecentPerformance, at time.Time) (am.FieldTestGuide, error) {
	defer analysis.Mark(ctx, "field_test_guide")
	pr, ok := rf.TestProtocols[protocol]
	out := am.FieldTestGuide{SchemaVersion: am.FieldTestGuideSchema, Protocol: pr, Checks: []am.FieldTestGuideCheck{}}
	if !ok {
		return out, am.ErrFieldTestProtocol
	}
	if recent != nil && !rf.ValidRecentPerformance(*recent) {
		return out, am.ErrRecentPerformance
	}
	if !syncing.ValidID(p.DatasetID) || at.IsZero() {
		return out, ErrModelProjection
	}
	// One snapshot for the model state, heart-rate settings and test history,
	// so a publication or settings change in between cannot mix two states.
	// The bound is the athlete read's own.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := fieldTestReadTx(ctx, s)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	step, started := "model_context", time.Now()
	snap, err := readAthleteProductV4Tx(ctx, tx, p, at, func(s string) { step, started = s, time.Now() })
	if err != nil {
		return out, modelReadError(err, step, started)
	}
	var params rf.Params
	var threshold rf.Dimension
	freshness := "expired"
	if m := snap.RunningFitness; m != nil && m.Value != nil {
		params, threshold, freshness = m.Value.Params, m.Value.Dimensions.Threshold, m.Value.Freshness
	}
	out.Pacing = rf.SuggestTestPacing(protocol, params, threshold, freshness, recent)
	hr, err := hrSettingsTx(ctx, tx, p, time.Now())
	if err != nil {
		return out, err
	}
	if hr.Resolved == nil || hr.Resolved.MaxHR.Value == nil || hr.Resolved.RestingHR.Value == nil {
		out.Checks = append(out.Checks, am.FieldTestGuideCheck{Code: "hr_reference_missing", Level: "advice"})
	} else if hr.Resolved.MaxHR.Basis == "age_estimated" || hr.Resolved.MaxHR.Status == "estimated" || hr.Resolved.RestingHR.Status == "estimated" {
		out.Checks = append(out.Checks, am.FieldTestGuideCheck{Code: "hr_reference_estimated", Level: "advice"})
	}
	if v := snap.TrainingReadiness.Value; v != nil && v.Score != nil && *v.Score < 60 {
		out.Checks = append(out.Checks, am.FieldTestGuideCheck{Code: "readiness_low", Level: "advice"})
	}
	if m := snap.SessionRecovery; m != nil && m.Value != nil && m.Value.RemainingHours != nil && *m.Value.RemainingHours > 0 {
		out.Checks = append(out.Checks, am.FieldTestGuideCheck{Code: "high_intensity_recovery_pending", Level: "advice"})
	}
	last, err := lastCountedFieldTest(ctx, tx, p, protocol, at)
	if err != nil {
		return out, err
	}
	loc, err := time.LoadLocation(snap.Timezone)
	if err != nil {
		return out, ErrModelProjection
	}
	today, _ := time.ParseInLocation(time.DateOnly, at.In(loc).Format(time.DateOnly), loc)
	if !last.IsZero() {
		day, _ := time.ParseInLocation(time.DateOnly, last.In(loc).Format(time.DateOnly), loc)
		days := int(today.Sub(day).Hours()/24 + .5)
		out.LastTestDay, out.DaysSinceLast = day.Format(time.DateOnly), &days
		if days < 42 {
			out.Checks = append(out.Checks, am.FieldTestGuideCheck{Code: "recent_test", Level: "advice"})
		}
	}
	out.Due = rf.TestDueStatus(out.DaysSinceLast)
	out.WatchWorkout = fieldTestWatchWorkout(pr, out.Pacing)
	return out, tx.Commit(ctx)
}

// lastCountedFieldTest only reads published evidence. The guide does not need
// test diagnostics, thresholds or any replay of the before-state.
func lastCountedFieldTest(ctx context.Context, tx pgx.Tx, p syncing.Principal, protocol string, at time.Time) (time.Time, error) {
	act, err := activeFitnessRelease(ctx, tx, p.DatasetID)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := time.LoadLocation(act.tz)
	if err != nil {
		return time.Time{}, ErrModelProjection
	}
	tests, err := fieldTestRecords(ctx, tx, p.DatasetID, protocol, at, fieldTestHistoryMax)
	if err != nil {
		return time.Time{}, err
	}
	days := make([]string, 0, len(tests))
	for _, t := range tests {
		if !t.end.After(at) {
			days = append(days, t.afterDay(loc))
		}
	}
	states, _, err := publishedFitnessDays(ctx, tx, p.DatasetID, act.stack, act.tz, days)
	if err != nil {
		return time.Time{}, err
	}
	for _, t := range tests {
		if !t.end.After(at) && t.hasEvidence(states[t.afterDay(loc)]) {
			return t.start, nil
		}
	}
	return time.Time{}, nil
}

// fieldTestWatchWorkout: warm-up, one timed main step (average-speed alert
// only when the pacing has a speed range), cool-down.
func fieldTestWatchWorkout(pr rf.TestProtocol, pacing rf.TestPacing) am.WatchWorkout {
	secs := func(v float64) am.WatchGoal { return am.WatchGoal{Type: "time", Seconds: &v} }
	main := am.WatchStep{Kind: "work", Goal: secs(pr.Seconds)}
	if pacing.TargetRange != nil {
		r := *pacing.TargetRange
		if pr.ID == rf.TestProtocolTT30 && pacing.StartSpeed != nil {
			r.Low = min(r.Low, *pacing.StartSpeed*(1-rf.TestPacingBand))
		}
		main.SpeedRange, main.Metric = &r, "average"
	}
	name := "RAI 30 分钟计时测试"
	if pr.ID == rf.TestProtocolSpeed6 {
		name = "RAI 6 分钟速度测试"
	}
	return am.WatchWorkout{DisplayName: name, Activity: "running", Location: "outdoor",
		Warmup: &am.WatchStep{Kind: "warmup", Goal: secs(pr.WarmupSecs)}, Blocks: []am.WatchBlock{{Iterations: 1, Steps: []am.WatchStep{main}}},
		Cooldown: &am.WatchStep{Kind: "cooldown", Goal: secs(pr.CooldownSecs)}}
}

// replayFitnessAt rebuilds the running-fitness state with evidence that ended
// by cutoff (Workouts of the 90 days before it), through the day-stack
// loaders, as the pace review's pre-run replay does.
func replayFitnessAt(ctx context.Context, tx pgx.Tx, dataset, stack string, loc *time.Location, cutoff, captured time.Time) (rf.State, error) {
	generation, err := datasetGeneration(ctx, tx, dataset)
	if err != nil {
		return rf.State{}, err
	}
	workouts, err := stackWorkouts(ctx, tx, Lease{DatasetID: dataset, TargetGeneration: generation}, stack, cutoff.AddDate(0, 0, -90), cutoff, captured, 0, nil)
	if err != nil {
		return rf.State{}, err
	}
	inputs, err := inputsForWorkouts(ctx, tx, dataset, captured, cutoff.AddDate(0, 0, -90), cutoff, workouts)
	if err != nil {
		return rf.State{}, err
	}
	resting, err := stackRestingHRFacts(ctx, tx, dataset, cutoff.AddDate(0, 0, -120), cutoff, captured)
	if err != nil {
		return rf.State{}, err
	}
	selected := []stackWorkout{}
	for _, w := range workouts {
		if w.end < cutoff.UnixMicro() {
			w.raw = nil
			selected = append(selected, w)
		}
	}
	_, resolutions, source := stackAnnotations(inputs, cutoff, captured)
	suppressed, ambiguous := stackOverlap(selected, resolutions, captured)
	pending := []stackPendingLoad{}
	for _, w := range selected {
		if !suppressed[w.id] {
			pending = append(pending, stackPendingLoad{w, stackWorkoutLoad(w, inputs, captured, resting, loc, stack, 0, ambiguous[w.id])})
		}
	}
	day := cutoff.AddDate(0, 0, -1)
	return stackRunFitness(dataset, 0, day, cutoff.Add(-time.Microsecond), pending, stackEfforts(inputs, captured), source, ambiguous), nil
}
