package trainingload

import (
	"math"
	"slices"
	"time"
)

// Imputation of runs whose v2 load is unknown (no usable HR measurement).
// The imputed load only accumulates (load state, session fatigue, readiness);
// it never becomes the run's own load and never feeds a load baseline.
const (
	// ImputeOwnHRMinSeconds is the least valid HR time from which the run's
	// own observed intensity is scaled to its whole active time.
	ImputeOwnHRMinSeconds = 600
	// ImputeHistoryMinRuns is the least number of measured runs whose median
	// load per active second values a run without enough HR of its own.
	ImputeHistoryMinRuns = 3
	ImputationPolicy     = "own-hr>=600s-scaled;else-median-au-per-active-s-28d-else-90d-min3-same-source;measured-history-only;full-lookback-in-window/v1"
)

const (
	ImputeOwnHR     = "own_hr_scaled"
	ImputeRecent28d = "recent_median_28d"
	ImputeRecent90d = "recent_median_90d"
	// ImputeHistoryDays is the longest lookback; a caller imputes only runs
	// whose whole lookback lies inside the history it loaded, so an imputed
	// value never changes as that window slides.
	ImputeHistoryDays = 90
)

// ImputeHistory is one earlier run with a measured load.
type ImputeHistory struct {
	End           int64
	AU            float64
	ActiveSeconds float64
}

// Imputation is the accumulation-only load of one run, split by local day in
// proportion to the run's active time on that day.
type Imputation struct {
	Load   float64
	Rate   float64 // AU per active second
	Method string
	Days   map[string]float64
}

// ImputeLoad values r, a run whose measured load is unknown. History holds
// measured runs of the same source; only those ending before start count
// (28 days, else 90). It reports false when the run already has a load, has no
// active time, is not a supported run, or neither evidence is available.
func ImputeLoad(r Result, start int64, history []ImputeHistory, loc *time.Location) (Imputation, bool) {
	if r.Load != nil || r.ActiveSeconds == nil || !finite(*r.ActiveSeconds) || *r.ActiveSeconds <= 0 || slices.Contains(r.ReasonCodes, "unsupported_input") {
		return Imputation{}, false
	}
	var out Imputation
	if r.ObservedLoad != nil && finite(*r.ObservedLoad) && *r.ObservedLoad >= 0 && r.ValidHRSeconds >= ImputeOwnHRMinSeconds && finite(r.ValidHRSeconds) {
		out.Rate, out.Method = *r.ObservedLoad/r.ValidHRSeconds, ImputeOwnHR
	} else {
		at := time.UnixMicro(start).In(loc)
		for _, w := range []struct {
			days   int
			method string
		}{{28, ImputeRecent28d}, {ImputeHistoryDays, ImputeRecent90d}} {
			from := at.AddDate(0, 0, -w.days).UnixMicro()
			var rates []float64
			for _, h := range history {
				if h.End < start && h.End >= from && finite(h.AU) && h.AU >= 0 && finite(h.ActiveSeconds) && h.ActiveSeconds > 0 {
					rates = append(rates, h.AU/h.ActiveSeconds)
				}
			}
			if len(rates) >= ImputeHistoryMinRuns {
				slices.Sort(rates)
				n := len(rates)
				out.Rate = rates[n/2]
				if n%2 == 0 {
					out.Rate = (rates[n/2-1] + rates[n/2]) / 2
				}
				out.Method = w.method
				break
			}
		}
		if out.Method == "" {
			return Imputation{}, false
		}
	}
	if !finite(out.Rate) || out.Rate < 0 {
		return Imputation{}, false
	}
	out.Days = map[string]float64{}
	for _, d := range r.Days {
		if d.ActiveSeconds == nil || *d.ActiveSeconds <= 0 {
			continue
		}
		v := *d.ActiveSeconds * out.Rate
		out.Days[d.Day] += v
		out.Load += v
	}
	if len(out.Days) == 0 || !finite(out.Load) || math.IsNaN(out.Load) {
		return Imputation{}, false
	}
	return out, true
}
