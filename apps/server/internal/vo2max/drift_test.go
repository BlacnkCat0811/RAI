package vo2max

import (
	"math"
	"testing"
)

// The efficiency drift compares the two halves' integrated means. Heart rate
// that happens to match at the two half midpoints must not hide a drift the
// halves clearly have (the old estimate read one point per half).
func TestEfficiencyDriftIntegratesBothHalves(t *testing.T) {
	const s = int64(1_000_000)
	f := func(v float64) *float64 { return &v }
	var samples []Sample
	add := func(from, to int64, hr float64) {
		samples = append(samples, Sample{Start: from * s, End: to * s, HR: f(hr), Speed: f(3.0)})
	}
	// First half [0,300): HR 140, except 145-155 s at 150.
	add(0, 145, 140)
	add(145, 155, 150)
	add(155, 300, 140)
	// Second half [300,600): HR 160, except 445-455 s at 150.
	add(300, 445, 160)
	add(445, 455, 150)
	add(455, 600, 160)
	st, code := windowStats(Workout{Samples: samples}, 0, 600*s)
	if code != "" {
		t.Fatalf("window rejected: %s", code)
	}
	ef1, ef2 := 3.0/((140*290+150*10)/300.0), 3.0/((160*290+150*10)/300.0)
	want := math.Abs(ef2-ef1) / ((ef1 + ef2) / 2)
	if math.Abs(st.efDrift-want) > 1e-9 || st.efDrift <= maxEFDrift {
		t.Fatalf("drift %.4f, want %.4f (> %.2f)", st.efDrift, want, maxEFDrift)
	}
}

// Zero speed in both halves has no efficiency and fails the gate instead of
// producing NaN, which compared false against the limit.
func TestEfficiencyDriftWithoutSpeedFailsTheGate(t *testing.T) {
	const s = int64(1_000_000)
	f := func(v float64) *float64 { return &v }
	samples := []Sample{{Start: 0, End: 600 * s, HR: f(150), Speed: f(0)}}
	if _, code := windowStats(Workout{Samples: samples}, 0, 600*s); code == "" {
		t.Fatal("a window without speed passed")
	}
}
