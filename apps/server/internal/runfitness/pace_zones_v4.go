package runfitness

import (
	"math"
	"slices"
)

const (
	FiveZonePolicyVersion = "pace-zones/4"

	FiveZoneStatusAvailable            = "available"
	FiveZoneStatusEvidenceInsufficient = "personal_evidence_insufficient"
	FiveZoneStatusZoneAnchorConflict   = "zone_anchor_conflict"
	FiveZoneStatusProfileExpired       = "profile_expired"
)

// FiveZonePolicy centralizes every constant of the five-zone pace review
// policy (pace-zones/4). Its canonical JSON digest is FiveZonePolicyHash.
type FiveZonePolicy struct {
	Version      string     `json:"version"`
	Anchor       string     `json:"anchor"`
	CutRatios    [4]float64 `json:"cutRatios"`
	ZoneNames    [5]string  `json:"zoneNames"`
	ZoneLabels   [5]string  `json:"zoneLabels"`
	BoundaryRule string     `json:"boundaryRule"`
}

func DefaultFiveZonePolicy() FiveZonePolicy {
	return FiveZonePolicy{
		Version:      FiveZonePolicyVersion,
		Anchor:       "vT_2400s",
		CutRatios:    [4]float64{0.76, 0.88, 0.95, 1.03},
		ZoneNames:    [5]string{"Z1", "Z2", "Z3", "Z4", "Z5"},
		ZoneLabels:   [5]string{"recovery", "easy", "steady", "threshold", "suprathreshold"},
		BoundaryRule: "speed_domain_left_closed_right_open_open_ends_null",
	}
}

// FiveZonePolicyHash uniquely identifies the pace-zones/4 policy constants.
func FiveZonePolicyHash() string { return digest(DefaultFiveZonePolicy()) }

// PaceProfileZone is one zone row in the five-zone pace profile. Its JSON
// boundary fields follow WorkoutZoneSummary's units and nullable open-end
// semantics; unrounded speeds stay available in Go for exact classification.
type PaceProfileZone struct {
	Zone                 string   `json:"zone"`
	Label                string   `json:"label"`
	FastPaceSecondsPerKm *float64 `json:"fastPaceSecondsPerKm"`
	SlowPaceSecondsPerKm *float64 `json:"slowPaceSecondsPerKm"`
	Support              string   `json:"support"`
	FastSpeedMPS         *float64 `json:"-"`
	SlowSpeedMPS         *float64 `json:"-"`
}

// PaceProfile is the five-zone pace review reference derived purely from a
// verified running-fitness State on an evaluation calendar day.
type PaceProfile struct {
	PolicyVersion string            `json:"policyVersion"`
	Status        string            `json:"status"`
	ValidUntil    string            `json:"validUntil,omitempty"`
	ReasonCodes   []string          `json:"reasonCodes"`
	Zones         []PaceProfileZone `json:"zones"`

	// Internal unrounded metadata used by speed-domain review classification.
	Support      string    `json:"-"`
	Freshness    string    `json:"-"`
	CutSpeedsMPS []float64 `json:"-"`
}

// DeriveFiveZoneProfile derives pace-zones/4 solely from st's published
// threshold anchor (vT), status, validity dates and threshold evidence on
// evalDay (same dataset local calendar). v6, v90s and legacy six-zone
// zone_anchor_conflict never participate in five-zone boundaries.
func DeriveFiveZoneProfile(st State, evalDay string) PaceProfile {
	return DeriveFiveZoneProfileWithPolicy(DefaultFiveZonePolicy(), st, evalDay)
}

func DeriveFiveZoneProfileWithPolicy(p FiveZonePolicy, st State, evalDay string) PaceProfile {
	out := PaceProfile{
		PolicyVersion: p.Version,
		Status:        FiveZoneStatusEvidenceInsufficient,
		ReasonCodes:   []string{},
		Zones:         []PaceProfileZone{},
		Freshness:     st.Freshness,
	}

	// 1. Curve conflict has highest precedence at a single cutoff.
	if st.Status == "conflict" || st.Overall.Basis == "conflict" || slices.Contains(st.Reasons, "curve_conflict") {
		out.Status = FiveZoneStatusZoneAnchorConflict
		out.ReasonCodes = []string{"curve_conflict"}
		return out
	}

	// Evaluation calendar date must parse strictly; missing/invalid dates are
	// never treated as permanently valid.
	evalIdx, evalOK := dayIndex(evalDay)
	if !evalOK {
		out.ReasonCodes = []string{"invalid_evaluation_date"}
		return out
	}

	// 2. Check known source validity on evalDay (inclusive of validUntil).
	// Empty history (even with freshness=expired) reports evidence insufficient,
	// never profile_expired.
	var validUntil string
	effFreshness := st.Freshness
	switch st.Status {
	case "race_only":
		if st.LatestRaceDay != "" {
			if _, ok := dayIndex(st.LatestRaceDay); !ok {
				out.ReasonCodes = []string{"invalid_validity_date"}
				return out
			}
		}
		raceUntilIdx, ok := dayIndex(st.RaceValidUntil)
		if !ok {
			out.ReasonCodes = []string{"invalid_validity_date"}
			return out
		}
		if evalIdx > raceUntilIdx {
			out.Status = FiveZoneStatusProfileExpired
			out.Freshness = "expired"
			out.ReasonCodes = []string{"race_reference_expired"}
			return out
		}
		validUntil = st.RaceValidUntil
		effFreshness = "race_only"

	case "initial", "preliminary", "established":
		dailyUntilIdx, ok := dayIndex(st.DailyValidUntil)
		if !ok {
			out.ReasonCodes = []string{"invalid_validity_date"}
			return out
		}
		if evalIdx > dailyUntilIdx {
			out.Status = FiveZoneStatusProfileExpired
			reasons := []string{"daily_reference_expired"}
			if st.LatestRaceDay != "" {
				if raceUntilIdx, rok := dayIndex(st.RaceValidUntil); rok && evalIdx <= raceUntilIdx {
					out.Freshness = "race_only"
					reasons = append(reasons, "mixed_reference_degraded_to_race_only")
				} else {
					out.Freshness = "expired"
				}
			} else {
				out.Freshness = "expired"
			}
			out.ReasonCodes = reasons
			return out
		}
		if st.LatestDailyDay != "" {
			dailyIdx, dok := dayIndex(st.LatestDailyDay)
			if !dok {
				out.ReasonCodes = []string{"invalid_validity_date"}
				return out
			}
			switch age := evalIdx - dailyIdx; {
			case age <= 14:
				effFreshness = "fresh"
			case age <= 28:
				effFreshness = "aging"
			default:
				effFreshness = "stale"
			}
			// If evaluated on st.Date itself and state already marked stale, keep stale.
			if evalDay == st.Date && st.Freshness == "stale" {
				effFreshness = "stale"
			}
		} else {
			if st.Freshness == "expired" || st.Freshness == "race_only" {
				out.Status = FiveZoneStatusProfileExpired
				reasons := []string{"daily_reference_expired"}
				if st.Freshness == "race_only" {
					reasons = append(reasons, "mixed_reference_degraded_to_race_only")
				}
				out.ReasonCodes = reasons
				return out
			}
			if st.Freshness == "" {
				out.ReasonCodes = []string{"invalid_validity_date"}
				return out
			}
			effFreshness = st.Freshness
		}
		validUntil = st.DailyValidUntil

	default:
		// insufficient_evidence (including empty history) or unknown status.
		out.ReasonCodes = []string{"threshold_evidence_insufficient"}
		return out
	}

	out.Freshness = effFreshness

	// 3. Validate threshold anchor value & evidence eligibility.
	if st.Params.VT == nil || !finite(*st.Params.VT) || *st.Params.VT <= 0 {
		out.ReasonCodes = []string{"threshold_speed_unavailable"}
		return out
	}
	vT := *st.Params.VT

	var support string
	var reasons []string
	if st.Status == "race_only" {
		if st.Dimensions.Threshold.Status != "supported" {
			out.ReasonCodes = []string{"threshold_evidence_insufficient"}
			return out
		}
		support = "estimated"
		reasons = append(reasons, "race_only_reference")
	} else {
		switch st.Dimensions.Threshold.Status {
		case "supported":
			support = "supported"
			if st.Stability.ChangeUnconfirmed {
				support = "estimated"
				reasons = append(reasons, "change_unconfirmed")
			}
			if effFreshness == "stale" {
				support = "estimated"
				reasons = append(reasons, "evidence_stale")
			}
		case "estimated":
			if st.Dimensions.Threshold.Basis != "hrr_prior" {
				out.ReasonCodes = []string{"threshold_basis_unsupported"}
				return out
			}
			support = "estimated"
			reasons = append(reasons, "threshold_prior")
			if st.Stability.ChangeUnconfirmed {
				reasons = append(reasons, "change_unconfirmed")
			}
			if effFreshness == "stale" {
				reasons = append(reasons, "evidence_stale")
			}
		default:
			out.ReasonCodes = []string{"threshold_evidence_insufficient"}
			return out
		}
	}

	// 4. Construct the five zones from unrounded vT in speed domain.
	cuts := make([]float64, 4)
	for i, ratio := range p.CutRatios {
		c := vT * ratio
		if !finite(c) || c <= 0 || !finite(Pace(c)) || (i > 0 && c <= cuts[i-1]) {
			out.Status = FiveZoneStatusZoneAnchorConflict
			out.ReasonCodes = []string{"pace_zone_boundaries_invalid"}
			return out
		}
		cuts[i] = c
	}

	zones := make([]PaceProfileZone, 5)
	for i := 0; i < 5; i++ {
		z := PaceProfileZone{
			Zone:    p.ZoneNames[i],
			Label:   p.ZoneLabels[i],
			Support: support,
		}
		if i > 0 {
			slow := cuts[i-1]
			z.SlowSpeedMPS = ptr(slow)
			z.SlowPaceSecondsPerKm = ptr(roundPace1(Pace(slow)))
		}
		if i < 4 {
			fast := cuts[i]
			z.FastSpeedMPS = ptr(fast)
			z.FastPaceSecondsPerKm = ptr(roundPace1(Pace(fast)))
		}
		zones[i] = z
	}

	if reasons == nil {
		reasons = []string{}
	}
	out.Status = FiveZoneStatusAvailable
	out.ValidUntil = validUntil
	out.ReasonCodes = reasons
	out.Zones = zones
	out.Support = support
	out.CutSpeedsMPS = cuts
	return out
}

func roundPace1(v float64) float64 {
	return math.Round(v*10) / 10
}
