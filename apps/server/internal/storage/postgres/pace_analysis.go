package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"rai/server/internal/analysis"
	am "rai/server/internal/athletemodel"
	rc "rai/server/internal/recovery"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/syncing"
	"rai/server/internal/workoutdetail"
	wf "rai/server/internal/workoutfeatures"
)

var paceStateBuilds atomic.Int64

// PaceStateBuildCount returns the process-wide count of running-fitness state
// evaluations performed during pace analysis, for single-cutoff-fit assertions.
func PaceStateBuildCount() int64 { return paceStateBuilds.Load() }

var paceSharedLoads atomic.Int64

// PaceSharedLoadCount returns the process-wide count of shared history loads
// made for several read-time replays at once, for path assertions.
func PaceSharedLoadCount() int64 { return paceSharedLoads.Load() }

// paceRelease is the model stack a pace review replays.
type paceRelease struct {
	stack, tz, manifest string
	fiveZone            bool
}

// errPaceRawNotPreloaded is a programming error: a replay ran without a
// transaction for a Workout whose raw snapshot was not preloaded.
var errPaceRawNotPreloaded = errors.New("pace replay raw snapshot not preloaded")

// preloadedRaw carries a Workout's raw snapshot already read in the caller's
// transaction so CPU-bound pace replay can run after releasing the transaction.
type preloadedRaw struct {
	raw *wf.RawWorkoutSnapshot
	err error
}

// paceInputs are stack inputs a day release has already loaded. The workouts
// must cover [start-90 local days, end] like the live query.
type paceInputs struct {
	inputs   []stackInput
	workouts []stackWorkout
	resting  *rc.Input
	// readTime marks inputs a read loaded for several replays at once; the
	// Workout snapshots then come from the read-time cache as for one replay.
	readTime bool
	raws     map[string]preloadedRaw
}

// readPaceInputs loads, once, what the read-time replays of several Workouts
// need: the Workouts ending in [earliest start - 90 local days, latest end],
// their inputs, and resting HR facts from 120 days before the earliest start.
// Each replay filters them to its own window exactly as its own query does,
// like the day release that publishes the same reviews from shared inputs.
func readPaceInputs(ctx context.Context, tx pgx.Tx, dataset string, rel *paceRelease, generation int64, earliest, latest, captured time.Time) (*paceInputs, error) {
	loc, err := time.LoadLocation(rel.tz)
	if err != nil {
		return nil, err
	}
	from := earliest.In(loc).AddDate(0, 0, -90)
	l := Lease{DatasetID: dataset, TargetGeneration: generation}
	workouts, err := stackWorkouts(ctx, tx, l, rel.stack, from, latest, captured, 0, nil)
	if err != nil {
		return nil, err
	}
	inputs, err := inputsForWorkouts(ctx, tx, dataset, captured, from, latest, workouts)
	if err != nil {
		return nil, err
	}
	resting, err := stackRestingHRFacts(ctx, tx, dataset, earliest.In(loc).AddDate(0, 0, -120), latest, captured)
	if err != nil {
		return nil, err
	}
	paceSharedLoads.Add(1)
	return &paceInputs{inputs: inputs, workouts: workouts, resting: resting, readTime: true}, nil
}

// loadPaceAnalysis is the live (read-time) review against the active stack.
func loadPaceAnalysis(ctx context.Context, tx pgx.Tx, p syncing.Principal, id string, d *workoutDetailData) error {
	var generation int64
	if err := tx.QueryRow(ctx, `SELECT generation FROM dirty_scopes WHERE dataset_id=$1 AND scope_key='workout:HKWorkoutTypeIdentifier:'||$2`, p.DatasetID, id).Scan(&generation); err != nil {
		return err
	}
	var rel *paceRelease
	act, relErr := activeFitnessRelease(ctx, tx, p.DatasetID)
	if relErr == nil {
		rel = &paceRelease{stack: act.stack, tz: act.tz, manifest: act.manifest, fiveZone: act.release.SupportsFiveZonePace()}
	}
	a, err := computePaceAnalysis(ctx, tx, p.DatasetID, id, d.Start, d.End, generation, time.Now().UTC(), rel, relErr, nil)
	if err != nil {
		return err
	}
	d.PaceAnalysis = a
	return nil
}

type fiveZoneCutoffFailure struct {
	status  string
	reasons []string
}

func primaryFiveZoneFailureStatus(pre, post string) string {
	for _, want := range []string{rf.FiveZoneStatusZoneAnchorConflict, rf.FiveZoneStatusProfileExpired, rf.FiveZoneStatusEvidenceInsufficient} {
		if pre == want || post == want {
			return want
		}
	}
	return rf.FiveZoneStatusEvidenceInsufficient
}

func combineFiveZoneFailureCodes(pre, post []string) []string {
	var out []string
	for _, r := range pre {
		if r != "" {
			code := "pre_run:" + r
			if !slices.Contains(out, code) {
				out = append(out, code)
			}
		}
	}
	for _, r := range post {
		if r != "" {
			code := "post_run:" + r
			if !slices.Contains(out, code) {
				out = append(out, code)
			}
		}
	}
	return out
}

// computePaceAnalysis replays the running-fitness state at the Workout start
// (pre-run) and, when a review still needs a reference, at its end (post-run
// estimate). Six-zone and five-zone share one pause/speed signal build and at
// most one running-fitness state build per actually needed cutoff.
func computePaceAnalysis(ctx context.Context, tx pgx.Tx, dataset, id string, start, end time.Time, generation int64, captured time.Time,
	rel *paceRelease, relErr error, pre *paceInputs) (*workoutdetail.PaceAnalysis, error) {
	a := workoutdetail.NewPaceAnalysis()
	enableFive := rel != nil && rel.fiveZone
	fail := func(err error) (*workoutdetail.PaceAnalysis, error) {
		var f *analysis.Failure
		if !errors.As(err, &f) {
			return nil, err
		}
		if a.Absolute.PaceZonePolicyVersion == "" {
			a.Absolute.PaceZoneStatus = "input_unavailable"
		}
		a.Personal.PaceZoneStatus = "input_unavailable"
		a.Personal.ExplanationCodes = append(a.Personal.ExplanationCodes, f.Code)
		if enableFive {
			fs := workoutdetail.NewZoneSummary()
			workoutdetail.AttachPaceZones(fs, workoutdetail.PaceZoneResult{
				PolicyVersion: workoutdetail.PaceZonePolicyV4,
				Status:        "input_unavailable",
				Bands:         []workoutdetail.PaceZoneBand{},
				Exposure:      []workoutdetail.ZoneExposure{},
				Codes:         []string{f.Code},
			})
			a.FiveZoneReview = &workoutdetail.FiveZoneReview{
				PolicyVersion: workoutdetail.PaceZonePolicyV4,
				Summary:       fs,
				Reference:     nil,
			}
		}
		return a, nil
	}
	var raw *wf.RawWorkoutSnapshot
	var err error
	if pre != nil && pre.raws != nil {
		if loaded, ok := pre.raws[id]; ok {
			raw, err = loaded.raw, loaded.err
		}
	}
	if raw == nil && err == nil && tx == nil {
		// Replays after the caller released its transaction must have every
		// snapshot preloaded; never fall through to a read on a nil tx.
		return nil, errPaceRawNotPreloaded
	}
	if raw == nil && err == nil {
		if pre == nil || pre.readTime {
			// Read-time review: share the snapshot across reopenings and with the
			// detail page, which loads it under the active stack. The stack only
			// adds deletion-barrier references the review never reads.
			stack := ""
			if rel != nil {
				stack = rel.stack
			}
			raw, err = cachedStackRaw(ctx, tx, dataset, stack, id, generation)
		} else {
			raw, err = stackRaw(ctx, tx, Lease{DatasetID: dataset, TargetGeneration: generation}, "", id, captured, 0)
		}
	}
	if err != nil {
		return fail(err)
	}
	// Shared pause parse and speed support signal for absolute, six-zone and five-zone.
	ps := workoutdetail.BuildPaceSignal(*raw)
	a.Absolute = workoutdetail.BuildAbsolutePaceFromSignal(ps)
	if a.Absolute.PaceZoneStatus == "available" {
		a.DefaultView = "absolute"
	}
	if errors.Is(relErr, am.ErrNotActivated) || errors.Is(relErr, am.ErrUnsupportedRelease) {
		a.Personal.PaceZoneStatus = "model_version_unsupported"
		return a, nil
	}
	if relErr != nil {
		return nil, relErr
	}
	loc, err := time.LoadLocation(rel.tz)
	if err != nil {
		return nil, err
	}
	from := start.In(loc).AddDate(0, 0, -90)
	var inputs []stackInput
	var workouts []stackWorkout
	var resting *rc.Input
	if pre != nil {
		inputs, resting = pre.inputs, pre.resting
		for _, w := range pre.workouts {
			if w.end >= from.UnixMicro() && w.end <= end.UnixMicro() {
				workouts = append(workouts, w)
			}
		}
	} else {
		l := Lease{DatasetID: dataset, TargetGeneration: generation}
		// Query once, then filter exact end timestamps separately for each reference.
		if workouts, err = stackWorkouts(ctx, tx, l, rel.stack, from, end, captured, 0, nil); err != nil {
			return fail(err)
		}
		if inputs, err = inputsForWorkouts(ctx, tx, dataset, captured, from, end, workouts); err != nil {
			return fail(err)
		}
		if resting, err = stackRestingHRFacts(ctx, tx, dataset, start.In(loc).AddDate(0, 0, -120), end, captured); err != nil {
			return fail(err)
		}
	}

	needSix := true
	needFive := enableFive
	if needFive && ps.TimingAmbiguous {
		fs := workoutdetail.NewZoneSummary()
		workoutdetail.AttachPaceZones(fs, workoutdetail.PaceZoneResult{
			PolicyVersion: workoutdetail.PaceZonePolicyV4,
			Status:        "timing_unavailable",
			Bands:         []workoutdetail.PaceZoneBand{},
			Exposure:      []workoutdetail.ZoneExposure{},
			Codes:         []string{"active_time_uncertain"},
		})
		a.FiveZoneReview = &workoutdetail.FiveZoneReview{
			PolicyVersion: workoutdetail.PaceZonePolicyV4,
			Summary:       fs,
			Reference:     nil,
		}
		needFive = false
	}

	var preFiveFail, postFiveFail fiveZoneCutoffFailure
	targetLower := strings.ToLower(id)
	efforts := stackEfforts(inputs, captured)

	for _, post := range []bool{false, true} {
		if !needSix && !needFive {
			break
		}
		cutoff := start
		if post {
			cutoff = end
		}
		selected := []stackWorkout{}
		for _, w := range workouts {
			if w.end > cutoff.UnixMicro() || !post && (strings.ToLower(w.id) == targetLower || w.end == cutoff.UnixMicro()) {
				continue
			}
			selected = append(selected, w)
		}
		_, resolutions, source := stackAnnotations(inputs, cutoff, captured)
		suppressed, ambiguous := stackOverlap(selected, resolutions, captured)
		pending := []stackPendingLoad{}
		for _, w := range selected {
			if suppressed[w.id] {
				continue
			}
			r := stackWorkoutLoad(w, inputs, captured, resting, loc, rel.stack, 0, ambiguous[w.id])
			pending = append(pending, stackPendingLoad{w, r})
		}
		paceStateBuilds.Add(1)
		cutoffLocal := cutoff.In(loc)
		evalDay := cutoffLocal.Format(time.DateOnly)
		state, contributors := stackRunFitnessWithContributors(dataset, 0, cutoffLocal, cutoff, pending, efforts, source, ambiguous)

		if needSix {
			profile := &workoutdetail.PaceZoneProfile{Date: state.LatestEvidenceDay, Zones: state.Zones}
			result := workoutdetail.BuildSupportedPaceZonesFromSignal(ps, profile)
			result.PolicyVersion = "pace-zones/3"
			if len(result.Bands) > 0 {
				sourceName := "pre_run"
				if post {
					sourceName = "post_run_estimate"
				}
				a.Reference = &workoutdetail.PaceReference{
					View: "revised", Freshness: state.Freshness, ManifestSHA256: rel.manifest, PolicyHash: rf.ConfigHash(),
					Source: sourceName, EvidenceCutoffAtUs: cutoff.UnixMicro(), LatestEvidenceAtUs: state.EvidenceAt,
					IncludesTargetWorkout: post, InputHash: state.InputHash, ProfileID: rf.Hash(state),
					StackID: rel.stack, Purpose: "workout_review",
				}
				workoutdetail.AttachPaceZones(a.Personal, result)
				if result.Status == "available" {
					a.DefaultView = "personal"
				}
				needSix = false
			}
		}

		if needFive {
			fiveProfile := rf.DeriveFiveZoneProfile(state, evalDay)
			if fiveProfile.Status == rf.FiveZoneStatusAvailable {
				result := workoutdetail.BuildFiveZonePaceFromSignal(ps, fiveProfile, state.LatestEvidenceDay)
				if len(result.Bands) == 5 {
					sourceName := "pre_run"
					includesTarget := false
					if post {
						sourceName = "post_run_estimate"
						includesTarget = contributors[targetLower]
					}
					ref := &workoutdetail.PaceReference{
						View: "revised", Freshness: fiveProfile.Freshness, ManifestSHA256: rel.manifest,
						PolicyHash: rf.FiveZonePolicyHash(), Source: sourceName, EvidenceCutoffAtUs: cutoff.UnixMicro(),
						LatestEvidenceAtUs: state.EvidenceAt, IncludesTargetWorkout: includesTarget,
						InputHash: state.InputHash, ProfileID: rf.Hash(fiveProfile),
						StackID: rel.stack, Purpose: "workout_review",
					}
					fs := workoutdetail.NewZoneSummary()
					workoutdetail.AttachPaceZones(fs, result)
					a.FiveZoneReview = &workoutdetail.FiveZoneReview{
						PolicyVersion: workoutdetail.PaceZonePolicyV4,
						Summary:       fs,
						Reference:     ref,
					}
					needFive = false
				} else {
					f := fiveZoneCutoffFailure{status: result.Status, reasons: result.Codes}
					if !post {
						preFiveFail = f
					} else {
						postFiveFail = f
					}
				}
			} else {
				f := fiveZoneCutoffFailure{status: fiveProfile.Status, reasons: fiveProfile.ReasonCodes}
				if !post {
					preFiveFail = f
				} else {
					postFiveFail = f
				}
			}
		}
	}

	if needSix {
		a.Personal.PaceZoneStatus = "personal_evidence_insufficient"
	}
	if enableFive && needFive {
		status := primaryFiveZoneFailureStatus(preFiveFail.status, postFiveFail.status)
		codes := combineFiveZoneFailureCodes(preFiveFail.reasons, postFiveFail.reasons)
		fs := workoutdetail.NewZoneSummary()
		workoutdetail.AttachPaceZones(fs, workoutdetail.PaceZoneResult{
			PolicyVersion:     workoutdetail.PaceZonePolicyV4,
			Status:            status,
			AnalyzableSeconds: ps.AnalyzableSeconds,
			Bands:             []workoutdetail.PaceZoneBand{},
			Exposure:          []workoutdetail.ZoneExposure{},
			Codes:             codes,
		})
		a.FiveZoneReview = &workoutdetail.FiveZoneReview{
			PolicyVersion: workoutdetail.PaceZonePolicyV4,
			Summary:       fs,
			Reference:     nil,
		}
	}
	return a, nil
}
