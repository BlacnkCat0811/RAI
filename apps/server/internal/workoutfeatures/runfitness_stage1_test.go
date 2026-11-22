package workoutfeatures

import (
	"encoding/json"
	"math"
	"testing"
)

func TestNormalizeHumidityFraction(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want float64
		ok   bool
	}{{.5, .5, true}, {50, .5, true}, {.9, .9, true}, {90, .9, true}, {1, 1, true}, {0, 0, true}, {100, 1, true},
		{-1, 0, false}, {105, 0, false}, {math.NaN(), 0, false}, {math.Inf(1), 0, false}} {
		got, ok := NormalizeHumidityFraction(c.in)
		if ok != c.ok || math.Abs(got-c.want) > 1e-12 {
			t.Fatalf("%v: got %v %v", c.in, got, ok)
		}
	}
}

// HealthKit reports HKWeatherHumidity as a percentage under unit "1"; every
// model downstream reads a 0–1 fraction.
func TestEnvironmentHumidityPercentBecomesFraction(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want *float64
	}{{"59", ptr(.59)}, {"0.59", ptr(.59)}, {"105", nil}, {"-3", nil}} {
		s := synthetic(600)
		s.Metadata = json.RawMessage(`{"HKIndoorWorkout":false,"HKWeatherTemperature":{"value":20,"unit":"degC"},"HKWeatherHumidity":{"value":` + c.raw + `,"unit":"1"}}`)
		f := compute(t, s)
		got := f.Environment.Humidity
		if (got == nil) != (c.want == nil) || got != nil && math.Abs(*got-*c.want) > 1e-12 {
			t.Fatalf("%s: environment humidity %v", c.raw, got)
		}
		if rf := f.RunFitness.Humidity; (rf == nil) != (got == nil) || rf != nil && *rf != *got {
			t.Fatalf("%s: run-fitness humidity %v", c.raw, rf)
		}
	}
}

// The segment net grade differences the smoothed window ends, so altitude
// noise that makes 100 m cells read steep leaves a flat route flat, while a
// real climb is measured.
func TestRunFitnessNetGradeFromRouteEnds(t *testing.T) {
	for _, c := range []struct {
		name  string
		alt   func(i int) float64
		grade float64
	}{
		{"noisy flat", func(i int) float64 { return 100 + 1.5*math.Sin(float64(i)*0.9) }, 0},
		{"steady 3% climb", func(i int) float64 { return 100 + .03*3*float64(i) }, .03},
	} {
		s := synthetic(1800)
		for i := range s.Routes[0].Points {
			s.Routes[0].Points[i].Altitude = ptr(c.alt(i))
		}
		f := compute(t, s)
		rf := f.RunFitness
		if rf.RouteExtentM == nil || math.Abs(*rf.RouteExtentM-5400) > 60 {
			t.Fatalf("%s: extent %v", c.name, rf.RouteExtentM)
		}
		for i, seg := range rf.Segments {
			if seg.NetGrade == nil || seg.ElevationNoise == nil || *seg.ElevationNoise != 1 {
				t.Fatalf("%s segment %d: net grade %v noise %v", c.name, i, seg.NetGrade, seg.ElevationNoise)
			}
			if math.Abs(*seg.NetGrade-c.grade) > .003 {
				t.Fatalf("%s segment %d: net grade %.4f want %.3f", c.name, i, *seg.NetGrade, c.grade)
			}
		}
	}
}

func TestNetGradeNeedsPointsOnOneTrack(t *testing.T) {
	var profile []ElevationSample
	for i := 0; i < 180; i++ {
		track := 0
		if i >= 90 {
			track = 1
		}
		profile = append(profile, ElevationSample{At: int64(i) * 1e6, Altitude: 100, Distance: float64(i) * 3, VAcc: 1, Track: track})
	}
	if g, n := netGrade(profile, 0, 180e6); g != nil || n != nil {
		t.Fatal("a window across two tracks has no net grade")
	}
	if g, _ := netGrade(profile[:8], 0, 180e6); g != nil {
		t.Fatal("too few points must give no net grade")
	}
	if g, _ := netGrade(profile, 0, 90e6); g == nil || *g != 0 {
		t.Fatalf("one-track window: %v", g)
	}
}

func TestPriorPeaksSeeOnlyEarlierSameActiveInterval(t *testing.T) {
	n := 1200
	sec := make([]rfSecond, n)
	hr, speed := make([]float64, n), make([]float64, n)
	for i := range sec {
		hr[i], speed[i] = 150, 3
		if i >= 300 && i < 330 {
			hr[i] = 180
		}
		if i >= 300 && i < 360 {
			speed[i] = 4
		}
	}
	h, v := priorPeaks(sec, hr, speed, 700)
	if h == nil || v == nil || *h != 180 || *v != 4 {
		t.Fatalf("peaks inside 600 s: %v %v", h, v)
	}
	h, v = priorPeaks(sec, hr, speed, 1000)
	if *h != 150 || *v != 3 {
		t.Fatalf("peaks older than 600 s must not count: %v %v", *h, *v)
	}
	for i := 0; i < 500; i++ {
		sec[i].active = 1 // an earlier active interval
	}
	h, _ = priorPeaks(sec, hr, speed, 700)
	if *h != 150 {
		t.Fatalf("another active interval must not count: %v", *h)
	}
	if h, v := priorPeaks(sec, hr, speed, 0); h != nil || v != nil {
		t.Fatal("no prior seconds, no peaks")
	}
}
