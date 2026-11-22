package runfitness

import (
	"math"
	"testing"
	"time"
)

func shareItems(ws ...float64) []evidenceItem {
	var out []evidenceItem
	for i, w := range ws {
		d := time.Date(2026, 10, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		out = append(out, evidenceItem{o: fitObs{kind: obsA, w: w, day: d, workout: d}})
	}
	return out
}

func dayShares(items []evidenceItem) (map[string]float64, float64) {
	by, total := map[string]float64{}, 0.0
	for _, it := range items {
		if it.o.kind == obsA {
			by[it.o.day] += it.o.w
			total += it.o.w
		}
	}
	return by, total
}

func TestCapDailyShareWaterFills(t *testing.T) {
	// One dominant recent day and one heavy older day among seven.
	items := shareItems(.1, .1, .1, .1, .1, .5, 1.0)
	if !capDailyShare(items, .25) {
		t.Fatal("expected a cap")
	}
	by, total := dayShares(items)
	for d, w := range by {
		if w/total > .25+1e-9 {
			t.Fatalf("%s share %.4f", d, w/total)
		}
	}
	for i := 0; i < 5; i++ {
		if items[i].o.w != .1 {
			t.Fatalf("uncapped day changed: %v", items[i].o.w)
		}
	}
	if math.Abs(items[5].o.w-items[6].o.w) > 1e-12 || math.Abs(items[6].o.w/total-.25) > 1e-9 {
		t.Fatalf("capped days must share the limit: %v %v total %v", items[5].o.w, items[6].o.w, total)
	}
	// A race item is never scaled.
	race := append(shareItems(.1, .1, .1, .1, 1), evidenceItem{o: fitObs{kind: obsRace, w: 2, day: "2026-10-05"}, race: true})
	capDailyShare(race, .25)
	if race[5].o.w != 2 {
		t.Fatal("race weight changed")
	}
}

func TestCapDailyShareNoOps(t *testing.T) {
	for _, c := range []struct {
		name  string
		items []evidenceItem
		limit float64
	}{
		{"disabled", shareItems(.1, .1, .1, .1, 1), 1},
		{"already within", shareItems(.2, .2, .2, .2, .2), .25},
		{"too few days", shareItems(.1, .1, 1), .25},
	} {
		before := append([]evidenceItem(nil), c.items...)
		if capDailyShare(c.items, c.limit) {
			t.Fatalf("%s: unexpected cap", c.name)
		}
		for i := range before {
			if before[i].o.w != c.items[i].o.w {
				t.Fatalf("%s: weights changed", c.name)
			}
		}
	}
}

// Off by default; when enabled it bounds the newest run's share and marks
// the state, and the newest run then moves the long-term score less.
func TestDailyShareCapInState(t *testing.T) {
	obs := easyHistory(5, 3, 145)
	for i := range obs {
		obs[i].Day = days("2026-10-01", 40)[i*6] // a low-frequency runner: one run every sixth day
	}
	low := single("low", "2026-10-31", features(9, 2.7, 150))
	obs = append(obs, low)
	in := StateInput{DatasetID: "d", Date: "2026-10-31", Observations: obs}
	base := CalculateState(in)
	if contains(base.Reasons, "daily_share_capped") {
		t.Fatal("cap must be off by default")
	}
	p := DefaultPolicy()
	p.MaxDailyShare = .25
	capped := CalculateStateWithPolicy(p, in)
	if !contains(capped.Reasons, "daily_share_capped") {
		t.Fatalf("expected cap: %v", capped.Reasons)
	}
	share := 0.0
	total := 0.0
	for _, e := range capped.Evidence {
		if e.Type == "hr_normalized" {
			total += e.Weight
			if e.WorkoutID == "low" {
				share += e.Weight
			}
		}
	}
	if share/total > .25+1e-9 {
		t.Fatalf("newest share %.3f", share/total)
	}
	if !(*capped.Overall.Score > *base.Overall.Score) {
		t.Fatalf("a capped low run must pull less: %.2f vs %.2f", *capped.Overall.Score, *base.Overall.Score)
	}
}
