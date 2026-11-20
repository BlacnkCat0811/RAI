package postgres

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"rai/server/internal/hrref"
	rf "rai/server/internal/runfitness"
)

// stackEffort is a user-confirmed effort label (rai.workout_effort/1). The
// legacy "maximal_supported" mode is read as a race.
type stackEffort struct {
	ID, WorkoutID, Kind string
	AnnotatedAt         int64
	KnownAt             int64
	EffectiveThrough    *time.Time
	Segment             *rf.EffortSegment
}

func effortKind(mode string) string {
	switch mode {
	case "race", "maximal_supported":
		return "race"
	case "threshold_test", "speed_test", "sprint_test", "maximal_time_trial", "controlled_threshold":
		return mode
	}
	return ""
}

// stackEfforts resolves one decision per Workout. The latest effective
// decision replaces its predecessors even when it has since been revoked.
func stackEfforts(inputs []stackInput, captured time.Time) []stackEffort {
	latest := map[string]string{}
	for _, row := range inputs {
		if row.Kind != "workout_effort" || row.Known.After(captured) || row.From.After(captured) {
			continue
		}
		if e, ok := parseEffort(row); ok {
			latest[e.WorkoutID] = e.ID
		}
	}
	out := []stackEffort{}
	for _, row := range effectiveStackInputs(inputs, captured, captured) {
		if row.Kind == "workout_effort" {
			if e, ok := parseEffort(row); ok && latest[e.WorkoutID] == e.ID {
				out = append(out, e)
			}
		}
	}
	return out
}

func parseEffort(row stackInput) (stackEffort, bool) {
	var x struct {
		WorkoutID     string            `json:"workoutID"`
		Mode          string            `json:"mode"`
		UserConfirmed bool              `json:"userConfirmed"`
		Segment       *rf.EffortSegment `json:"segment"`
	}
	if json.Unmarshal(row.Payload, &x) != nil || !x.UserConfirmed || effortKind(x.Mode) == "" {
		return stackEffort{}, false
	}
	// Workout UUIDs are stored lowercase; HealthKit prints them uppercase.
	return stackEffort{ID: row.ID, WorkoutID: strings.ToLower(x.WorkoutID), Kind: effortKind(x.Mode), AnnotatedAt: row.From.UnixMicro(), KnownAt: row.Known.UnixMicro(),
		EffectiveThrough: row.Through, Segment: x.Segment}, true
}

// fitnessReference maps the resolved event-time HR reference. The resting
// value is rounded to 1 bpm so a new daily resting-HR fact that does not move
// the rounded reference cannot change any running-fitness output.
func fitnessReference(ref hrref.Snapshot, conflict bool) (*rf.Reference, bool) {
	if conflict {
		return nil, true
	}
	if ref.HRMax == nil || ref.RestingHR == nil {
		return nil, false
	}
	out := &rf.Reference{MaxHR: ref.HRMax.Value, RestHR: ref.RestingHR.Value, MaxBasis: "measured", RestBasis: "user"}
	out.Estimated = ref.Evidence != nil && (ref.Evidence.MaxHR.Status == "estimated" || ref.Evidence.RestingHR.Status == "estimated")
	if ref.HRMax.Method == "age_estimated" {
		out.MaxBasis = "age_estimated"
	}
	if ref.RestingHR.Baseline {
		out.RestBasis = "baseline"
		out.RestHR = math.Round(out.RestHR)
	}
	out.Hash = rf.Hash(struct {
		Max, Rest           float64
		MaxBasis, RestBasis string
		MaxID               string
	}{out.MaxHR, out.RestHR, out.MaxBasis, out.RestBasis, ref.HRMax.ReferenceID})
	if ref.Evidence != nil {
		out.Hash = rf.Hash(struct {
			Identity  string
			Estimated bool
		}{out.Hash, out.Estimated})
	}
	return out, false
}

// stackRunFitness computes every single-run result of the 90 days up to the
// evaluation day and rebuilds that day's long-term state from them. Single
// results depend only on each Workout's own features, the reference in
// effect at its start and its effort label known at evaluation time.
func stackRunFitness(dataset string, generation int64, date, at time.Time, pending []stackPendingLoad, efforts []stackEffort, source string, ambiguous map[string]bool) rf.State {
	state, _ := stackRunFitnessDetail(dataset, generation, date, at, pending, efforts, source, ambiguous)
	return state
}

func stackRunFitnessWithContributors(dataset string, generation int64, date, at time.Time, pending []stackPendingLoad, efforts []stackEffort, source string, ambiguous map[string]bool) (rf.State, map[string]bool) {
	label := stackEffortLabels(efforts)
	source = stackFitnessSource(pending, source, ambiguous)
	obs := stackFitnessObservations(date, at, pending, source, ambiguous, func(p stackPendingLoad) rf.SingleResult { return stackSingle(p, label, date.Location()) })
	state, contrib := rf.CalculateStateWithThresholdContributors(rf.StateInput{DatasetID: dataset, Date: date.Format(time.DateOnly), AsOf: at.UnixMicro(), View: "revised", Observations: obs})
	state.Generation = generation
	return state, contrib
}

// fitnessDetail carries what the lactate threshold needs from the same
// running-fitness computation: the single results, the source the state was
// computed for, and the effective effort labels.
type fitnessDetail struct {
	obs    []rf.SingleResult
	source string
	labels map[string]stackEffort
}

func stackRunFitnessDetail(dataset string, generation int64, date, at time.Time, pending []stackPendingLoad, efforts []stackEffort, source string, ambiguous map[string]bool) (rf.State, fitnessDetail) {
	label := stackEffortLabels(efforts)
	source = stackFitnessSource(pending, source, ambiguous)
	obs := stackFitnessObservations(date, at, pending, source, ambiguous, func(p stackPendingLoad) rf.SingleResult { return stackSingle(p, label, date.Location()) })
	state := rf.CalculateState(rf.StateInput{DatasetID: dataset, Date: date.Format(time.DateOnly), AsOf: at.UnixMicro(), View: "revised", Observations: obs})
	state.Generation = generation
	return state, fitnessDetail{obs: obs, source: source, labels: label}
}

// stackEffortLabels keeps the latest known effort label of each Workout.
func stackEffortLabels(efforts []stackEffort) map[string]stackEffort {
	label := map[string]stackEffort{}
	for _, e := range efforts {
		if old, ok := label[e.WorkoutID]; !ok || e.KnownAt >= old.KnownAt {
			label[e.WorkoutID] = e
		}
	}
	return label
}

// stackFitnessSource: without an explicit source selection the latest
// Workout's stable source identity is used; other devices are not fused
// without cross-calibration.
func stackFitnessSource(pending []stackPendingLoad, source string, ambiguous map[string]bool) string {
	if source == "" {
		for i := len(pending) - 1; i >= 0; i-- {
			if p := pending[i]; p.r.failure == "" && !ambiguous[p.w.id] && p.w.sourceEpoch != "" {
				return p.w.sourceEpoch
			}
		}
	}
	return source
}

// stackFitnessObservations selects the single results of the 90 local days
// ending on date from the source, among Workouts that ended by at.
func stackFitnessObservations(date, at time.Time, pending []stackPendingLoad, source string, ambiguous map[string]bool, single func(stackPendingLoad) rf.SingleResult) []rf.SingleResult {
	loc := date.Location()
	first := date.AddDate(0, 0, -89).Format(time.DateOnly)
	day := date.Format(time.DateOnly)
	var obs []rf.SingleResult
	for _, p := range pending {
		w := p.w
		if p.r.failure != "" || ambiguous[w.id] || w.feature.RunFitness == nil || source != "" && w.sourceEpoch != source || w.end > at.UnixMicro() {
			continue
		}
		d := time.UnixMicro(w.start).In(loc).Format(time.DateOnly)
		if d < first || d > day {
			continue
		}
		obs = append(obs, single(p))
	}
	return obs
}

// stackSingle is one Workout's single-run fitness with its effort label.
func stackSingle(p stackPendingLoad, label map[string]stackEffort, loc *time.Location) rf.SingleResult {
	w := p.w
	ref, conflict := fitnessReference(p.r.ref, p.r.refConflict)
	in := rf.SingleInput{WorkoutID: w.id, Day: time.UnixMicro(w.start).In(loc).Format(time.DateOnly), Start: w.start, End: w.end, KnownAt: w.known.UnixMicro(), SourceEpoch: w.sourceEpoch,
		Features: w.feature.RunFitness, Reference: ref, ReferenceConflict: conflict}
	if e, ok := label[w.id]; ok {
		in.Effort = &rf.Effort{Kind: e.Kind, ID: e.ID, Segment: e.Segment}
		in.KnownAt = max(in.KnownAt, e.KnownAt)
	}
	return rf.Single(in)
}
