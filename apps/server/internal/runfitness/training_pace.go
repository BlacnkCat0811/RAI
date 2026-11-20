package runfitness

import (
	"math"
	"slices"
)

const (
	TrainingPacePolicyVersion = "training-pace/1"

	TrainingPaceKeyEasy      = "easy"
	TrainingPaceKeyLong      = "long"
	TrainingPaceKeyTempo     = "tempo"
	TrainingPaceKeyThreshold = "threshold"
	TrainingPaceKeyVO2Max180 = "vo2max_180s"
	TrainingPaceKeyVO2Max240 = "vo2max_240s"
)

// TrainingPacePolicy centralizes every parameter of the workout-focus pace
// target policy (training-pace/1). Its canonical JSON digest is
// TrainingPacePolicyHash.
type TrainingPacePolicy struct {
	Version             string  `json:"version"`
	EasyVTCapRatio      float64 `json:"easyVTCapRatio"`
	LongVTCapRatio      float64 `json:"longVTCapRatio"`
	EasyVTFloorRatio    float64 `json:"easyVTFloorRatio"`
	TempoVTRatio        float64 `json:"tempoVTRatio"`
	ThresholdVTRatio    float64 `json:"thresholdVTRatio"`
	VO2Max180Seconds    float64 `json:"vo2max180Seconds"`
	VO2Max240Seconds    float64 `json:"vo2max240Seconds"`
	VO2MaxVTCapRatio    float64 `json:"vo2maxVTCapRatio"`
	VO2MaxVTFloorRatio  float64 `json:"vo2maxVTFloorRatio"`
	MinPaceSecondsPerKm float64 `json:"minPaceSecondsPerKm"`
	MaxPaceSecondsPerKm float64 `json:"maxPaceSecondsPerKm"`
	LookbackDays        int     `json:"lookbackDays"`
}

func DefaultTrainingPacePolicy() TrainingPacePolicy {
	return TrainingPacePolicy{
		Version:             TrainingPacePolicyVersion,
		EasyVTCapRatio:      0.84,
		LongVTCapRatio:      0.82,
		EasyVTFloorRatio:    0.76,
		TempoVTRatio:        0.91,
		ThresholdVTRatio:    0.98,
		VO2Max180Seconds:    600,
		VO2Max240Seconds:    720,
		VO2MaxVTCapRatio:    1.12,
		VO2MaxVTFloorRatio:  1.03,
		MinPaceSecondsPerKm: 120,
		MaxPaceSecondsPerKm: 1800,
		LookbackDays:        42,
	}
}

// TrainingPacePolicyHash uniquely identifies the training-pace/1 constants.
func TrainingPacePolicyHash() string { return digest(DefaultTrainingPacePolicy()) }

// TrainingPaceTarget is one focus-specific pace candidate. PaceSecKm keeps
// unrounded precision for frozen storage; session projection rounds at the
// final step.
type TrainingPaceTarget struct {
	Key       string  `json:"key"`
	SpeedMPS  float64 `json:"speedMPS"`
	PaceSecKm float64 `json:"paceSecondsPerKm"`
	Support   string  `json:"support"`
}

// TrainingPaceResult holds all eligible focus pace candidates derived from a
// clean published running-fitness State re-evaluated on evalDay.
type TrainingPaceResult struct {
	PolicyVersion string               `json:"policyVersion"`
	PolicyHash    string               `json:"policyHash"`
	PublishedDate string               `json:"publishedDate,omitempty"`
	EvalDate      string               `json:"evaluationDate"`
	Status        string               `json:"status"` // available | partial | unavailable | conflict | expired
	Freshness     string               `json:"freshness"`
	ReasonCodes   []string             `json:"reasonCodes"`
	Targets       []TrainingPaceTarget `json:"targets"`
}

// Target looks up a focus target by key.
func (r TrainingPaceResult) Target(key string) (TrainingPaceTarget, bool) {
	for _, t := range r.Targets {
		if t.Key == key {
			return t, true
		}
	}
	return TrainingPaceTarget{}, false
}

// DeriveTrainingPaceTargets computes workout-focus pace candidates under
// training-pace/1, re-evaluating freshness and direct evidence windows on
// evalDay (same local calendar).
func DeriveTrainingPaceTargets(st State, evalDay string) TrainingPaceResult {
	return DeriveTrainingPaceTargetsWithPolicy(DefaultTrainingPacePolicy(), DefaultPolicy(), st, evalDay)
}

func DeriveTrainingPaceTargetsWithPolicy(tp TrainingPacePolicy, rp Policy, st State, evalDay string) TrainingPaceResult {
	out := TrainingPaceResult{
		PolicyVersion: tp.Version,
		PolicyHash:    digest(tp),
		PublishedDate: st.Date,
		EvalDate:      evalDay,
		Status:        "unavailable",
		Freshness:     st.Freshness,
		ReasonCodes:   []string{},
		Targets:       []TrainingPaceTarget{},
	}

	if st.Status == "conflict" || st.Overall.Basis == "conflict" || slices.Contains(st.Reasons, "curve_conflict") {
		out.Status = "conflict"
		out.ReasonCodes = []string{"curve_conflict"}
		return out
	}

	evalIdx, evalOK := dayIndex(evalDay)
	if !evalOK {
		out.ReasonCodes = []string{"invalid_evaluation_date"}
		return out
	}

	if st.Status == "race_only" {
		out.ReasonCodes = []string{"daily_reference_required"}
		return out
	}
	if st.Status != "preliminary" && st.Status != "established" {
		out.ReasonCodes = []string{"fitness_status_insufficient"}
		return out
	}

	// Daily reference validity and freshness re-evaluated strictly on evalDay.
	dailyIdx, dailyOK := dayIndex(st.LatestDailyDay)
	dailyUntilIdx, untilOK := dayIndex(st.DailyValidUntil)
	if !dailyOK || !untilOK {
		out.ReasonCodes = []string{"invalid_validity_date"}
		return out
	}
	if evalIdx > dailyUntilIdx {
		out.Status = "expired"
		out.Freshness = "expired"
		out.ReasonCodes = []string{"daily_reference_expired"}
		return out
	}
	age := evalIdx - dailyIdx
	if age < 0 {
		out.ReasonCodes = []string{"invalid_evaluation_date"}
		return out
	}
	switch {
	case age <= 14:
		out.Freshness = "fresh"
	case age <= 28:
		out.Freshness = "aging"
	default:
		out.Freshness = "stale"
	}
	if evalDay == st.Date && (st.Freshness == "stale" || st.Freshness == "expired" || st.Freshness == "race_only") {
		out.Freshness = st.Freshness
	}
	if out.Freshness != "fresh" && out.Freshness != "aging" {
		out.ReasonCodes = []string{"evidence_not_fresh"}
		return out
	}

	if st.Stability.ChangeUnconfirmed {
		out.ReasonCodes = []string{"change_unconfirmed"}
		return out
	}

	if st.Params.VT == nil || !finite(*st.Params.VT) || *st.Params.VT <= 0 {
		out.ReasonCodes = []string{"threshold_speed_unavailable"}
		return out
	}
	vT := *st.Params.VT

	// Validate that vT's daily reference is eligible (supported or hrr_prior).
	vtDailyValid := st.Dimensions.Threshold.Status == "supported" ||
		(st.Dimensions.Threshold.Status == "estimated" && st.Dimensions.Threshold.Basis == "hrr_prior")
	if !vtDailyValid {
		out.ReasonCodes = []string{"threshold_evidence_insufficient"}
		return out
	}

	addCandidate := func(key string, speed float64, support string) bool {
		if !finite(speed) || speed <= 0 {
			return false
		}
		pace := Pace(speed)
		if !finite(pace) || pace < tp.MinPaceSecondsPerKm || pace > tp.MaxPaceSecondsPerKm {
			return false
		}
		rounded := math.Round(pace)
		if rounded < tp.MinPaceSecondsPerKm || rounded > tp.MaxPaceSecondsPerKm {
			return false
		}
		out.Targets = append(out.Targets, TrainingPaceTarget{
			Key:       key,
			SpeedMPS:  speed,
			PaceSecKm: pace,
			Support:   support,
		})
		return true
	}

	// 1. Easy & Long easy-section candidates:
	//    fresh/aging, preliminary or established, !ChangeUnconfirmed, A > 0
	//    traceable to valid daily HR observations within DailyWindow on evalDay,
	//    valid daily vT, and candidate >= 0.76 * vT.
	hasDailyHR := hasValidDailyHREvidence(st, evalIdx, rp.DailyWindow)
	if hasDailyHR && st.Params.A != nil && finite(*st.Params.A) && *st.Params.A > 0 &&
		st.Support.IndependentDays > 0 && st.Dimensions.Endurance.Basis == "daily_hr_evidence" &&
		(st.Dimensions.Endurance.Status == "supported" || st.Dimensions.Endurance.Status == "estimated") {
		a := *st.Params.A
		floor := tp.EasyVTFloorRatio * vT
		support := st.Dimensions.Endurance.Status
		if vEasy := math.Min(a, tp.EasyVTCapRatio*vT); vEasy >= floor {
			addCandidate(TrainingPaceKeyEasy, vEasy, support)
		} else {
			out.ReasonCodes = append(out.ReasonCodes, "easy_pace_below_floor")
		}
		if vLong := math.Min(a, tp.LongVTCapRatio*vT); vLong >= floor {
			addCandidate(TrainingPaceKeyLong, vLong, support)
		} else {
			out.ReasonCodes = append(out.ReasonCodes, "long_pace_below_floor")
		}
	} else {
		out.ReasonCodes = append(out.ReasonCodes, "daily_hr_evidence_missing")
	}

	// 2. Tempo, Threshold & VO2max require established, fresh/aging,
	//    !ChangeUnconfirmed and supported threshold evidence still inside
	//    RaceWindow on evalDay.
	crossDay := evalDay > st.Date
	thresholdValid := st.Status == "established" && st.Dimensions.Threshold.Status == "supported"
	if thresholdValid && crossDay {
		thresholdValid = hasValidThresholdEvidenceOnDay(st, evalIdx, rp.RaceWindow)
	}
	if !thresholdValid {
		if st.Status != "established" {
			out.ReasonCodes = append(out.ReasonCodes, "quality_requires_established")
		} else {
			out.ReasonCodes = append(out.ReasonCodes, "threshold_evidence_insufficient")
		}
	} else {
		addCandidate(TrainingPaceKeyTempo, tp.TempoVTRatio*vT, "supported")
		addCandidate(TrainingPaceKeyThreshold, tp.ThresholdVTRatio*vT, "supported")

		// 3. VO2max additionally requires direct v6 evidence still inside RaceWindow.
		v6Anchor, v6Support, v6OK := resolveVO2MaxV6Anchor(st, evalIdx, crossDay, rp.RaceWindow)
		if !v6OK {
			out.ReasonCodes = append(out.ReasonCodes, "speed_evidence_insufficient")
		} else {
			bl := rp.BL0
			if st.Params.BL != nil && finite(*st.Params.BL) {
				bl = *st.Params.BL
			}
			c := Curve{VT: vT, V6: v6Anchor, BL: bl}
			if !c.Valid(rp) {
				out.ReasonCodes = append(out.ReasonCodes, "vo2max_curve_invalid")
			} else {
				capV := tp.VO2MaxVTCapRatio * vT
				floorV := tp.VO2MaxVTFloorRatio * vT
				emitted := false
				if v180 := math.Min(c.Speed(tp.VO2Max180Seconds), capV); finite(v180) && v180 > floorV {
					if addCandidate(TrainingPaceKeyVO2Max180, v180, v6Support) {
						emitted = true
					}
				}
				if v240 := math.Min(c.Speed(tp.VO2Max240Seconds), capV); finite(v240) && v240 > floorV {
					if addCandidate(TrainingPaceKeyVO2Max240, v240, v6Support) {
						emitted = true
					}
				}
				if !emitted {
					out.ReasonCodes = append(out.ReasonCodes, "vo2max_below_threshold_margin")
				}
			}
		}
	}

	slices.Sort(out.ReasonCodes)
	out.ReasonCodes = slices.Compact(out.ReasonCodes)
	switch len(out.Targets) {
	case 0:
		out.Status = "unavailable"
	case 6:
		out.Status = "available"
	default:
		out.Status = "partial"
	}
	return out
}

func isRaceEvidenceType(typ string) bool {
	switch typ {
	case "", "hr_normalized", "sprint_test", "demonstrated_90s":
		return false
	default:
		return true
	}
}

func hasValidDailyHREvidence(st State, evalIdx, dailyWindow int) bool {
	for _, e := range st.Evidence {
		if e.Type != "hr_normalized" || !finite(e.Weight) || e.Weight <= 0 {
			continue
		}
		d, ok := dayIndex(e.Day)
		if !ok {
			continue
		}
		if age := evalIdx - d; age >= 0 && age < dailyWindow {
			return true
		}
	}
	return false
}

func hasValidThresholdEvidenceOnDay(st State, evalIdx, raceWindow int) bool {
	for _, e := range st.Evidence {
		if !e.UsedForFit || !isRaceEvidenceType(e.Type) || e.Duration < 720 || e.Duration > 5400 {
			continue
		}
		d, ok := dayIndex(e.Day)
		if !ok {
			continue
		}
		if age := evalIdx - d; age >= 0 && age < raceWindow {
			return true
		}
	}
	return false
}

func resolveVO2MaxV6Anchor(st State, evalIdx int, crossDay bool, raceWindow int) (float64, string, bool) {
	type shortObs struct {
		day string
		dur float64
	}
	validShortOnEval := func() []shortObs {
		var xs []shortObs
		for _, e := range st.Evidence {
			if !e.UsedForFit || !isRaceEvidenceType(e.Type) || e.Duration < 180 || e.Duration > 720 {
				continue
			}
			d, ok := dayIndex(e.Day)
			if !ok {
				continue
			}
			if age := evalIdx - d; age >= 0 && age < raceWindow {
				xs = append(xs, shortObs{day: e.Day, dur: e.Duration})
			}
		}
		return xs
	}

	switch st.Dimensions.Speed.Status {
	case "supported":
		if st.Params.V6 == nil || !finite(*st.Params.V6) || *st.Params.V6 <= 0 {
			return 0, "", false
		}
		if crossDay {
			xs := validShortOnEval()
			paired := false
			for i := range xs {
				for j := range xs {
					if xs[i].day != xs[j].day && xs[j].dur/xs[i].dur >= 2 {
						paired = true
						break
					}
				}
				if paired {
					break
				}
			}
			if !paired {
				return 0, "", false
			}
		}
		return *st.Params.V6, "supported", true

	case "estimated":
		if st.Dimensions.Speed.Basis != "speed_test_shape_prior" {
			return 0, "", false
		}
		if st.Dimensions.Speed.Range == nil || !finite(st.Dimensions.Speed.Range.Low) || st.Dimensions.Speed.Range.Low <= 0 {
			return 0, "", false
		}
		if crossDay && len(validShortOnEval()) == 0 {
			return 0, "", false
		}
		return st.Dimensions.Speed.Range.Low, "estimated", true

	default:
		// speed_shape_prior, lower_bound_only, insufficient_evidence, or unknown
		return 0, "", false
	}
}
