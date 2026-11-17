package workoutdetail

import (
	"fmt"
	"math"
	"sort"
)

// DistanceDistribution is independent of the published training model. It
// integrates the original quantity intervals, never the display-sampled series.
// Unknown distance includes gaps, ambiguous observations and missing HRR inputs.
type DistanceDistribution struct {
	PolicyVersion          string         `json:"policyVersion"`
	TotalDistanceMeters    float64        `json:"totalDistanceMeters"`
	Pace                   []DistanceZone `json:"pace"`
	HeartRate              []DistanceZone `json:"heartRate"`
	PaceUnknownMeters      float64        `json:"paceUnknownMeters"`
	HeartRateUnknownMeters float64        `json:"heartRateUnknownMeters"`
	HeartRateProfileID     string         `json:"heartRateProfileID"`
	ReasonCodes            []string       `json:"reasonCodes"`
}

type DistanceZone struct {
	Zone           string  `json:"zone"`
	DistanceMeters float64 `json:"distanceMeters"`
}

// BuildDistanceDistribution uses half-open intervals. Speed samples are
// constant over their stated interval; point samples are not extrapolated.
// Identical overlaps count once and conflicting overlaps count as unknown.
// Only excess integrated distance is scaled down to the official total: gaps
// never cause measured distance to be scaled up. HR uses that same scale.
//
// It is BuildDistanceBase followed by Distribution: the base holds everything
// that does not depend on the HR reference, so it can be stored once per
// Workout fact generation and turned into a distribution for any reference.
func BuildDistanceDistribution(startUs, endUs int64, total *float64, obs []Observation, events []EventBoundary, restHR, maxHR float64) *DistanceDistribution {
	return BuildDistanceBase(startUs, endUs, total, obs, events).Distribution(restHR, maxHR)
}

// DistanceBasePolicy versions the stored DistanceBase encoding and the
// integration rules behind it.
const DistanceBasePolicy = "distance-base/1:distance-zones/v1"

// DistanceBase is the HR-reference-independent part of a distance
// distribution: the distance in each pace zone, the distance at each exact
// heart-rate value (ascending), the conflict flags and the official total.
// Available is false when no distribution can be built at all.
type DistanceBase struct {
	Policy        string       `json:"policy"`
	Available     bool         `json:"available"`
	Total         float64      `json:"totalDistanceMeters"`
	Pace          [5]float64   `json:"pace"`
	HeartRate     [][2]float64 `json:"heartRate"`
	SpeedConflict bool         `json:"speedConflict"`
	HeartConflict bool         `json:"heartConflict"`
}

// BuildDistanceBase integrates the original speed and HR intervals once.
func BuildDistanceBase(startUs, endUs int64, total *float64, obs []Observation, events []EventBoundary) DistanceBase {
	out := DistanceBase{Policy: DistanceBasePolicy, HeartRate: [][2]float64{}}
	if total == nil || !valid(*total) || *total < 0 || endUs <= startUs {
		return out
	}
	out.Total = *total
	type edge struct {
		at    int64
		kind  int
		value float64
		delta int
	}
	edges := make([]edge, 0, len(obs)*2)
	add := func(a, b int64, kind int, value float64) {
		a, b = max64(a, startUs), min64(b, endUs)
		if b > a {
			edges = append(edges, edge{a, kind, value, 1}, edge{b, kind, value, -1})
		}
	}
	for _, o := range obs {
		if !valid(o.Value) || o.Value < 0 {
			continue
		}
		switch o.Type {
		case RunningSpeed:
			if v, ok := speedToMetersPerSecond(o.Value, o.Unit); ok && valid(v) && v >= 0 {
				add(o.StartUs, o.EndUs, 0, v)
			}
		case HeartRate:
			if o.Value > 0 && (o.Unit == "count/min" || o.Unit == "bpm") {
				add(o.StartUs, o.EndUs, 1, o.Value)
			}
		}
	}
	for _, p := range pauseIntervals(events, endUs) {
		add(p[0], p[1], 2, 1)
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].at < edges[j].at })
	active := [3]map[float64]int{{}, {}, {}}
	byHeartRate := map[float64]float64{}
	previous := startUs
	for i := 0; i < len(edges); {
		at := edges[i].at
		if at > previous && len(active[2]) == 0 {
			out.SpeedConflict = out.SpeedConflict || len(active[0]) > 1
			out.HeartConflict = out.HeartConflict || len(active[1]) > 1
			if len(active[0]) == 1 {
				for speed := range active[0] {
					if speed == 0 {
						continue
					}
					distance := speed * (float64(at-previous) / 1e6)
					if !valid(distance) {
						return DistanceBase{Policy: DistanceBasePolicy, HeartRate: [][2]float64{}} // never encode an overflow as zero
					}
					zone := 0
					for _, boundary := range []float64{240, 300, 360, 420} {
						if speed <= 1000/boundary {
							zone++
						}
					}
					out.Pace[zone] += distance
					if !valid(out.Pace[zone]) {
						return DistanceBase{Policy: DistanceBasePolicy, HeartRate: [][2]float64{}}
					}
					if len(active[1]) == 1 {
						for hr := range active[1] {
							byHeartRate[hr] += distance
						}
					}
				}
			}
		}
		for i < len(edges) && edges[i].at == at {
			e := edges[i]
			active[e.kind][e.value] += e.delta
			if active[e.kind][e.value] == 0 {
				delete(active[e.kind], e.value)
			}
			i++
		}
		previous = at
	}
	for hr, distance := range byHeartRate {
		out.HeartRate = append(out.HeartRate, [2]float64{hr, distance})
	}
	sort.Slice(out.HeartRate, func(i, j int) bool { return out.HeartRate[i][0] < out.HeartRate[j][0] })
	out.Available = true
	return out
}

// Distribution applies an HR reference (heart-rate reserve zones) to the base.
func (b DistanceBase) Distribution(restHR, maxHR float64) *DistanceDistribution {
	if !b.Available || b.Policy != DistanceBasePolicy || !valid(b.Total) || b.Total < 0 {
		return nil
	}
	total := b.Total
	out := &DistanceDistribution{PolicyVersion: "distance-zones/v1", TotalDistanceMeters: total,
		Pace:        []DistanceZone{{Zone: "under_4"}, {Zone: "4_to_5"}, {Zone: "5_to_6"}, {Zone: "6_to_7"}, {Zone: "over_7"}},
		HeartRate:   []DistanceZone{{Zone: "recovery"}, {Zone: "aerobic_base"}, {Zone: "aerobic_power"}, {Zone: "lactate_threshold"}, {Zone: "anaerobic"}},
		ReasonCodes: []string{},
	}
	for i, d := range b.Pace {
		out.Pace[i].DistanceMeters = d
	}
	hrValid := valid(restHR) && valid(maxHR) && restHR > 0 && maxHR > restHR
	if hrValid {
		out.HeartRateProfileID = fmt.Sprintf("hrr:%g:%g", restHR, maxHR)
		for _, x := range b.HeartRate {
			ratio := (x[0] - restHR) / (maxHR - restHR)
			hz := 0
			for _, boundary := range []float64{.6, .7, .8, .9} {
				if ratio >= boundary {
					hz++
				}
			}
			out.HeartRate[hz].DistanceMeters += x[1]
		}
	} else {
		out.ReasonCodes = append(out.ReasonCodes, "historical_hrr_unavailable")
	}
	if b.SpeedConflict {
		out.ReasonCodes = append(out.ReasonCodes, "ambiguous_speed_intervals_excluded")
	}
	if b.HeartConflict {
		out.ReasonCodes = append(out.ReasonCodes, "ambiguous_heart_rate_intervals_excluded")
	}
	var raw float64
	for _, z := range out.Pace {
		raw += z.DistanceMeters
	}
	if !valid(raw) {
		return nil
	}
	scale := 1.0
	if raw > total && raw > 0 {
		scale = total / raw
		out.ReasonCodes = append(out.ReasonCodes, "speed_distance_exceeds_workout_total_scaled_down")
	}
	unknown := func(zones []DistanceZone) float64 {
		remaining := total
		for i := range zones {
			zones[i].DistanceMeters = math.Min(remaining, zones[i].DistanceMeters*scale)
			remaining = math.Max(0, remaining-zones[i].DistanceMeters)
		}
		return remaining
	}
	out.PaceUnknownMeters, out.HeartRateUnknownMeters = unknown(out.Pace), unknown(out.HeartRate)
	return out
}

// WorkoutDistanceItem is one running Workout of a statistics window:
// available (with its distribution), unavailable (no distance to split) or
// failed (its own facts could not be read).
type WorkoutDistanceItem struct {
	WorkoutID    string                `json:"workoutID"`
	Status       string                `json:"status"`
	Distribution *DistanceDistribution `json:"distanceDistribution"`
}
