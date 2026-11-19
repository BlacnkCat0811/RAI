package workoutdetail

import (
	"math"
	"sort"
	"sync/atomic"

	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

const (
	PaceZonePolicyV2 = "pace-zones/2"
	PaceZonePolicyV4 = rf.FiveZonePolicyVersion
)

var paceSignalBuilds atomic.Int64

// PaceSignalBuildCount returns the process-wide count of BuildPaceSignal calls
// for performance and single-pass verification tests.
func PaceSignalBuildCount() int64 { return paceSignalBuilds.Load() }

// PaceSignal holds the single pause parse and supported speed signal shared
// across five-zone, legacy six-zone, and absolute pace classification.
type PaceSignal struct {
	Start             int64
	End               int64
	TimingAmbiguous   bool
	AnalyzableSeconds float64
	Signal            wf.Signal
}

// BuildPaceSignal parses pauses and builds the supported speed signal once.
func BuildPaceSignal(raw wf.RawWorkoutSnapshot) PaceSignal {
	paceSignalBuilds.Add(1)
	ps := PaceSignal{Start: raw.Start, End: raw.End}
	pause := wf.BuildPause(raw)
	if pause.Timing.State == wf.Ambiguous {
		ps.TimingAmbiguous = true
		return ps
	}
	for _, iv := range pause.Active {
		ps.AnalyzableSeconds += float64(iv.End-iv.Start) / 1e6
	}
	ps.Signal = wf.BuildSignal(raw, pause, wf.Speed)
	return ps
}

// BuildSupportedPaceZones uses the foundation's sole source, pause, outlier and
// interpolation path. Spans are ephemeral; neither facts nor publications change.
func BuildSupportedPaceZones(raw wf.RawWorkoutSnapshot, profile *PaceZoneProfile) PaceZoneResult {
	return BuildSupportedPaceZonesFromSignal(BuildPaceSignal(raw), profile)
}

// BuildSupportedPaceZonesFromSignal classifies legacy six-zone pace boundaries
// (pace-zones/2 or pace-zones/3) using a shared PaceSignal.
func BuildSupportedPaceZonesFromSignal(ps PaceSignal, profile *PaceZoneProfile) PaceZoneResult {
	out := BuildPaceZones(ps.Start, ps.End, float64(ps.End-ps.Start)/1e6, nil, nil, profile)
	out.PolicyVersion = PaceZonePolicyV2
	// The initializer has no speed input; its missing-speed diagnostic does not
	// describe the supported signal computed below.
	codes := out.Codes[:0]
	for _, code := range out.Codes {
		if code != "speed_intervals_unavailable" {
			codes = append(codes, code)
		}
	}
	out.Codes = codes
	out.AnalyzableSeconds = 0
	if ps.TimingAmbiguous {
		out.Status = "timing_unavailable"
		out.Codes = appendOnce(out.Codes, "active_time_uncertain")
		return out
	}
	out.AnalyzableSeconds = ps.AnalyzableSeconds
	if profile == nil || profile.Expired || out.Status == PaceZonesAnchorConflict || len(out.Bands) != 6 {
		return out
	}
	for i := range out.Bands {
		if !PaceBandClassifiable(out.Bands[i].Support) {
			out.Bands[i].FastPaceSecondsPerKm, out.Bands[i].SlowPaceSecondsPerKm = nil, nil
		} else if out.Bands[i].Support != "supported" {
			out.Codes = appendOnce(out.Codes, "pace_zones_not_fully_supported")
		}
	}
	out.SpeedEvaluated = true
	for _, reason := range ps.Signal.Summary.Reasons {
		out.Codes = appendOnce(out.Codes, string(reason))
	}
	bounds, _ := paceBoundaries(profile.Zones)
	for i := 1; i < len(out.Bands); i++ {
		slow := profile.Zones.Zones[i].SlowSpeed
		if PaceBandClassifiable(out.Bands[i].Support) && (slow == nil || !valid(*slow) || math.Abs(*slow-bounds[i-1]) > 1e-9) {
			out.Status = PaceZonesAnchorConflict
			out.Codes = appendOnce(out.Codes, "pace_zone_boundaries_invalid")
			return out
		}
	}
	c := classifyZoneSpans(ps.Signal, bounds, out.Bands, true)
	out.ObservedSeconds = c.observed
	out.ReconstructedSeconds = c.reconstructed
	out.ClassifiedSeconds = c.classified
	for _, code := range c.codes {
		out.Codes = appendOnce(out.Codes, code)
	}
	if out.ClassifiedSeconds <= 0 {
		out.Status = PaceZonesSpeedUnavailable
		if c.supported > 0 {
			out.Status = "zone_evidence_insufficient"
		}
		return out
	}
	out.Status = PaceZonesAvailable
	out.Exposure = []ZoneExposure{}
	out.Coverage = round(clamp(out.ClassifiedSeconds/math.Max(out.AnalyzableSeconds, 1e-9), 0, 1), 4)
	for i, band := range out.Bands {
		out.Exposure = append(out.Exposure, ZoneExposure{
			Zone:            band.Zone,
			DurationSeconds: round(c.durations[i], 1),
			DistanceMeters:  round(c.distances[i], 1),
			Fraction:        round(c.durations[i]/out.ClassifiedSeconds, 4),
		})
	}
	return out
}

// BuildFiveZonePace classifies a Workout under pace-zones/4 using a fresh
// BuildPaceSignal call.
func BuildFiveZonePace(raw wf.RawWorkoutSnapshot, profile rf.PaceProfile, profileDate string) PaceZoneResult {
	return BuildFiveZonePaceFromSignal(BuildPaceSignal(raw), profile, profileDate)
}

// BuildFiveZonePaceFromSignal classifies a Workout under pace-zones/4 from a
// shared PaceSignal. Boundaries are evaluated in speed domain with left-closed,
// right-open intervals (speed == cutpoint enters the faster zone).
func BuildFiveZonePaceFromSignal(ps PaceSignal, profile rf.PaceProfile, profileDate string) PaceZoneResult {
	out := PaceZoneResult{
		PolicyVersion:     PaceZonePolicyV4,
		Status:            rf.FiveZoneStatusEvidenceInsufficient,
		ProfileDate:       profileDate,
		AnalyzableSeconds: ps.AnalyzableSeconds,
		Bands:             []PaceZoneBand{},
		Exposure:          []ZoneExposure{},
		Codes:             []string{},
	}
	if ps.TimingAmbiguous {
		out.AnalyzableSeconds = 0
		out.Status = "timing_unavailable"
		out.Codes = appendOnce(out.Codes, "active_time_uncertain")
		return out
	}
	if profile.PolicyVersion != PaceZonePolicyV4 {
		out.Status = PaceZonesAnchorConflict
		out.Codes = appendOnce(out.Codes, "pace_zone_policy_unsupported")
		return out
	}
	if profile.Status != rf.FiveZoneStatusAvailable {
		if profile.Status != "" {
			out.Status = profile.Status
		}
		for _, code := range profile.ReasonCodes {
			out.Codes = appendOnce(out.Codes, code)
		}
		return out
	}
	cuts, ok := fiveZoneBoundaries(profile)
	if !ok {
		out.Status = PaceZonesAnchorConflict
		out.Codes = appendOnce(out.Codes, "pace_zone_boundaries_invalid")
		return out
	}
	for i, z := range profile.Zones {
		band := PaceZoneBand{Zone: z.Zone, Label: z.Label, Support: z.Support}
		if i > 0 {
			band.SlowPaceSecondsPerKm = Ptr(round(rf.Pace(cuts[i-1]), 1))
		}
		if i < len(profile.Zones)-1 {
			band.FastPaceSecondsPerKm = Ptr(round(rf.Pace(cuts[i]), 1))
		}
		out.Bands = append(out.Bands, band)
		if z.Support != "supported" {
			out.Codes = appendOnce(out.Codes, "pace_zones_not_fully_supported")
		}
	}
	for _, code := range profile.ReasonCodes {
		out.Codes = appendOnce(out.Codes, code)
	}
	out.Codes = appendOnce(out.Codes, "pace_zones_raw_speed_not_grade_adjusted")
	out.SpeedEvaluated = true
	for _, reason := range ps.Signal.Summary.Reasons {
		out.Codes = appendOnce(out.Codes, string(reason))
	}
	c := classifyZoneSpans(ps.Signal, cuts, out.Bands, false)
	out.ObservedSeconds = c.observed
	out.ReconstructedSeconds = c.reconstructed
	out.ClassifiedSeconds = c.classified
	if out.ClassifiedSeconds <= 0 {
		out.Status = PaceZonesSpeedUnavailable
		return out
	}
	out.Status = PaceZonesAvailable
	out.Coverage = round(clamp(out.ClassifiedSeconds/math.Max(out.AnalyzableSeconds, 1e-9), 0, 1), 4)
	for i, band := range out.Bands {
		out.Exposure = append(out.Exposure, ZoneExposure{
			Zone:            band.Zone,
			DurationSeconds: round(c.durations[i], 1),
			DistanceMeters:  round(c.distances[i], 1),
			Fraction:        round(c.durations[i]/out.ClassifiedSeconds, 4),
		})
	}
	return out
}

func fiveZoneBoundaries(profile rf.PaceProfile) ([]float64, bool) {
	if len(profile.Zones) != 5 {
		return nil, false
	}
	cuts := make([]float64, 4)
	for i, z := range profile.Zones {
		if z.Zone != "Z"+string(rune('1'+i)) {
			return nil, false
		}
		if z.Support != "supported" && z.Support != "estimated" {
			return nil, false
		}
		if i == 0 && z.SlowSpeedMPS != nil {
			return nil, false
		}
		if i == 4 && z.FastSpeedMPS != nil {
			return nil, false
		}
		if i < 4 {
			if z.FastSpeedMPS == nil || !valid(*z.FastSpeedMPS) || *z.FastSpeedMPS <= 0 {
				return nil, false
			}
			cuts[i] = *z.FastSpeedMPS
			if i > 0 && cuts[i] <= cuts[i-1] {
				return nil, false
			}
		}
		if i > 0 {
			if z.SlowSpeedMPS == nil || !valid(*z.SlowSpeedMPS) || math.Abs(*z.SlowSpeedMPS-cuts[i-1]) > 1e-9 {
				return nil, false
			}
		}
	}
	if len(profile.CutSpeedsMPS) == 4 {
		for i := range 4 {
			if !valid(profile.CutSpeedsMPS[i]) || math.Abs(profile.CutSpeedsMPS[i]-cuts[i]) > 1e-9 {
				return nil, false
			}
		}
	}
	return cuts, true
}

type zoneSpanClassification struct {
	durations     []float64
	distances     []float64
	observed      float64
	reconstructed float64
	classified    float64
	supported     float64
	codes         []string
}

// classifyZoneSpans splits linear speed spans across the N-1 strictly
// ascending internal speed boundaries and integrates unrounded duration and
// distance into N bands with left-closed, right-open semantics (speed == bound
// enters the faster zone).
func classifyZoneSpans(signal wf.Signal, bounds []float64, bands []PaceZoneBand, checkSupport bool) zoneSpanClassification {
	n := len(bands)
	out := zoneSpanClassification{
		durations: make([]float64, n),
		distances: make([]float64, n),
	}
	for _, span := range signal.Spans {
		seconds := float64(span.End-span.Start) / 1e6
		if seconds <= 0 {
			continue
		}
		out.supported += seconds
		if span.Reconstructed {
			out.reconstructed += seconds
		} else {
			out.observed += seconds
		}
		cuts := []float64{0, 1}
		if span.V1 != span.V0 {
			for _, bound := range bounds {
				fraction := (bound - span.V0) / (span.V1 - span.V0)
				if fraction > 0 && fraction < 1 {
					cuts = append(cuts, fraction)
				}
			}
		}
		sort.Float64s(cuts)
		for i := 1; i < len(cuts); i++ {
			a, b := cuts[i-1], cuts[i]
			speed := span.V0 + (span.V1-span.V0)*(a+b)/2
			// Five-zone counts only valid positive speed as Z1; legacy six-zone
			// keeps its existing classification unchanged.
			if !checkSupport && (speed <= 0 || !valid(speed)) {
				continue
			}
			zone := sort.Search(len(bounds), func(j int) bool { return bounds[j] > speed })
			if checkSupport && !PaceBandClassifiable(bands[zone].Support) {
				out.codes = appendOnce(out.codes, "pace_zone_evidence_insufficient")
				continue
			}
			dt := seconds * (b - a)
			out.durations[zone] += dt
			out.distances[zone] += speed * dt // exact integral of the linear span
			out.classified += dt
		}
	}
	return out
}

// Prior-based and limited boundaries remain descriptive, explicitly estimated.
// Missing evidence and conflicts must never be rendered as zero exposure.
func PaceBandClassifiable(support string) bool {
	switch support {
	case "supported", "estimated", "limited", "prior_based":
		return true
	}
	return false
}
