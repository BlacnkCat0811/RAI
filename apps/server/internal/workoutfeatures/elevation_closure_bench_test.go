package workoutfeatures

import (
	"testing"
	"time"
)

// A stationary two-hour track (every point in one cell) must stay cheap.
func TestLoopClosureStationaryTrackIsBounded(t *testing.T) {
	var profile []ElevationSample
	for i := 0; i < 7200; i++ {
		profile = append(profile, ElevationSample{At: int64(i) * 1e6, Altitude: 40 + float64(i)/600, VAcc: 1, Lat: 30, Lon: 120})
	}
	start := time.Now()
	correctLoopDrift(profile)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("closure took %v", d)
	}
}

// Features are cached and compared by content hash: the correction must be
// bit-for-bit deterministic.
func TestLoopClosureIsDeterministic(t *testing.T) {
	var first []float64
	for run := 0; run < 20; run++ {
		s := synthetic(1800)
		loopRoute(&s, 1.5)
		r := BuildRoute(s, BuildPause(s))
		if run == 0 {
			for _, x := range r.Elevation {
				first = append(first, x.Altitude)
			}
			continue
		}
		for i, x := range r.Elevation {
			if x.Altitude != first[i] {
				t.Fatalf("run %d point %d: %v != %v", run, i, x.Altitude, first[i])
			}
		}
	}
}
