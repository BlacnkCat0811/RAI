package trainingload

import (
	"math"
	"testing"
	"time"
)

func unknownRun(active float64, days map[string]float64) Result {
	r := Result{ActiveSeconds: ptr(active)}
	for d, s := range days {
		r.Days = append(r.Days, Contribution{Day: d, ActiveSeconds: ptr(s)})
	}
	return r
}

func TestImputeLoadPrefersOwnHRThenRecentMedian(t *testing.T) {
	loc := time.UTC
	start := time.Date(2026, 11, 20, 7, 0, 0, 0, loc).UnixMicro()
	day := int64(24 * time.Hour / time.Microsecond)
	history := []ImputeHistory{
		{End: start - 1*day, AU: 60, ActiveSeconds: 3600}, // 1/60
		{End: start - 3*day, AU: 90, ActiveSeconds: 3600}, // 1/40
		{End: start - 5*day, AU: 30, ActiveSeconds: 3600}, // 1/120
		{End: start + 1*day, AU: 999, ActiveSeconds: 60},  // after the run: ignored
		{End: start - 60*day, AU: 999, ActiveSeconds: 60}, // outside 28 days
	}

	// Enough own HR: its observed intensity is scaled to the active time.
	own := unknownRun(3000, map[string]float64{"2026-11-20": 3000})
	own.ObservedLoad, own.ValidHRSeconds = ptr(20), 800
	got, ok := ImputeLoad(own, start, history, loc)
	if !ok || got.Method != ImputeOwnHR || math.Abs(got.Load-75) > 1e-9 {
		t.Fatalf("own HR: %+v %v", got, ok)
	}

	// Too little own HR: the median rate of the 28 days before, split by day.
	short := unknownRun(1800, map[string]float64{"2026-11-19": 600, "2026-11-20": 1200})
	short.ObservedLoad, short.ValidHRSeconds = ptr(5), 120
	got, ok = ImputeLoad(short, start, history, loc)
	if !ok || got.Method != ImputeRecent28d || math.Abs(got.Rate-1./60) > 1e-12 ||
		math.Abs(got.Load-30) > 1e-9 || math.Abs(got.Days["2026-11-19"]-10) > 1e-9 || math.Abs(got.Days["2026-11-20"]-20) > 1e-9 {
		t.Fatalf("recent median: %+v %v", got, ok)
	}

	// Fewer than three runs in 28 days: the 90-day window.
	sparse := []ImputeHistory{history[0], {End: start - 40*day, AU: 60, ActiveSeconds: 3600}, {End: start - 80*day, AU: 60, ActiveSeconds: 3600}}
	got, ok = ImputeLoad(short, start, sparse, loc)
	if !ok || got.Method != ImputeRecent90d || math.Abs(got.Load-30) > 1e-9 {
		t.Fatalf("90-day fallback: %+v %v", got, ok)
	}

	// No evidence, a measured load, no active time or an unsupported run: none.
	if _, ok := ImputeLoad(short, start, history[:2], loc); ok {
		t.Fatal("imputed from two runs")
	}
	measured := unknownRun(1800, map[string]float64{"2026-11-20": 1800})
	measured.Load = ptr(40)
	if _, ok := ImputeLoad(measured, start, history, loc); ok {
		t.Fatal("imputed a measured load")
	}
	if _, ok := ImputeLoad(Result{}, start, history, loc); ok {
		t.Fatal("imputed without active time")
	}
	unsupported := unknownRun(1800, map[string]float64{"2026-11-20": 1800})
	unsupported.ReasonCodes = []string{"unsupported_input"}
	if _, ok := ImputeLoad(unsupported, start, history, loc); ok {
		t.Fatal("imputed an unsupported workout")
	}
}
