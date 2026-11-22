package backtest

import (
	"fmt"
	"math"
	"time"

	rf "rai/server/internal/runfitness"
	wf "rai/server/internal/workoutfeatures"
)

// Synthetic athletes have a known ground truth, so a backtest can be checked
// for recovering it before it is trusted on anything else. Nothing here is a
// physiological model of a real person.

// Session is one weekly training slot.
type Session struct {
	Weekday  time.Weekday
	HRR      float64 // intended %HRR of the steady part
	Segments int     // number of 180 s steady segments
}

// SyntheticRace is a confirmed whole-workout race on day offset Day.
type SyntheticRace struct {
	Day       int
	DistanceM float64
}

// Athlete is the ground truth. Heart rate follows r = 0.70*(v/A')^(1/Beta)
// exactly, plus noise, where A' is A times the running-time effect; races
// follow the two-segment curve's long branch with vT = A*(RT/0.70)^Beta and
// shape BL.
type Athlete struct {
	MaxHR, RestHR float64
	Beta          float64
	RT            float64
	BL            float64
	// A is the true 70%-HRR speed (m/s) on day offset i.
	A func(i int) float64
	// DayNoise is the log-sd of day-to-day form; HRNoise the bpm sd per
	// segment; SpeedJitter the relative sd of segment speed around the
	// session's intended pace.
	DayNoise, HRNoise, SpeedJitter float64
	// RunningTime multiplies the apparent 70%-HRR speed of a window centred
	// at that running time in seconds (nil: 1), e.g. RunningTimeOf(policy):
	// early heart-rate kinetics and slow drift.
	RunningTime func(seconds float64) float64
}

// RunningTimeOf is the running-time effect that policy p's DriftAdjustment
// removes, so a synthetic athlete can carry exactly that shape.
func RunningTimeOf(p rf.Policy) func(float64) float64 {
	return func(t float64) float64 {
		return 1 / rf.DriftAdjustment(p, wf.RunFitnessSegment{RunningAt: t - 90, Seconds: 180})
	}
}

// SyntheticConfig describes a deterministic synthetic history.
type SyntheticConfig struct {
	StartDay string
	Days     int
	Seed     uint64
	Athlete  Athlete
	Week     []Session
	Races    []SyntheticRace
}

// Synthesize builds the Workouts of a synthetic history. Same config, same
// output.
func Synthesize(c SyntheticConfig) ([]Workout, error) {
	start, err := time.Parse(time.DateOnly, c.StartDay)
	if err != nil {
		return nil, fmt.Errorf("backtest: invalid start day %q", c.StartDay)
	}
	a := c.Athlete
	if !(a.MaxHR > a.RestHR && a.RestHR > 0 && a.Beta > 0 && a.A != nil) {
		return nil, fmt.Errorf("backtest: invalid athlete")
	}
	rng := splitmix{c.Seed}
	ref := &rf.Reference{MaxHR: a.MaxHR, RestHR: a.RestHR, MaxBasis: "measured", RestBasis: "user", Hash: "synthetic"}
	races := map[int]float64{}
	for _, r := range c.Races {
		races[r.Day] = r.DistanceM
	}
	var out []Workout
	for i := 0; i < c.Days; i++ {
		day := start.AddDate(0, 0, i)
		form := a.A(i) * math.Exp(a.DayNoise*rng.norm())
		begin := day.Add(7 * time.Hour)
		if d, ok := races[i]; ok {
			vT := a.A(i) * math.Pow(a.RT/rf.RefIntensity, a.Beta) * math.Exp(a.DayNoise*rng.norm())
			sec := rf.TT * math.Pow(d/(vT*rf.TT), a.BL)
			f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: ptr(false), TemperatureC: ptr(15.0), Humidity: ptr(.5),
				Elapsed: sec, DistanceM: ptr(d), RunningSeconds: sec, Segments: []wf.RunFitnessSegment{}, Best: []wf.RunFitnessBest{}, Blocks: []wf.RunFitnessBlock{}}
			out = append(out, Workout{ID: fmt.Sprintf("race-%03d", i), Day: day.Format(time.DateOnly), Start: begin.UnixMicro(),
				End: begin.Add(time.Duration(sec * float64(time.Second))).UnixMicro(), Features: f, Reference: ref, Effort: &rf.Effort{Kind: "race", ID: fmt.Sprintf("e%d", i)}})
			continue
		}
		for _, s := range c.Week {
			if s.Weekday != day.Weekday() || s.Segments <= 0 {
				continue
			}
			pace := form * math.Pow(s.HRR/rf.RefIntensity, a.Beta)
			elapsed := float64(s.Segments*180 + 120)
			f := &wf.RunFitnessFeatures{Schema: wf.RunFitnessSchema, DistanceCheck: "consistent", Indoor: ptr(false), TemperatureC: ptr(15.0), Humidity: ptr(.5),
				Elapsed: elapsed, RunningSeconds: elapsed, Segments: []wf.RunFitnessSegment{}, Best: []wf.RunFitnessBest{}, Blocks: []wf.RunFitnessBlock{}}
			dist := pace * 120
			for k := 0; k < s.Segments; k++ {
				v := pace * math.Exp(a.SpeedJitter*rng.norm())
				at := float64(120 + k*180)
				apparent := form
				if a.RunningTime != nil {
					apparent *= a.RunningTime(at + 90)
				}
				r := rf.RefIntensity * math.Pow(v/apparent, 1/a.Beta)
				hr := a.RestHR + r*(a.MaxHR-a.RestHR) + a.HRNoise*rng.norm()
				f.Segments = append(f.Segments, wf.RunFitnessSegment{Kind: "steady", Start: begin.Add(time.Duration(at) * time.Second).UnixMicro(),
					End: begin.Add(time.Duration(at+180) * time.Second).UnixMicro(), Seconds: 180, RunningAt: at, Speed: v, FlatSpeed: ptr(v),
					Grade: ptr(0.0), MaxAbsGrade: ptr(0.0), HR: hr, SpeedCV: .02, MinSpeed: v * .97, Coverage: 1, GradeSupport: 1, SpeedEpoch: "watch", HREpoch: "watch"})
				dist += v * 180
			}
			f.DistanceM = ptr(dist)
			out = append(out, Workout{ID: fmt.Sprintf("run-%03d-%d", i, s.Weekday), Day: day.Format(time.DateOnly), Start: begin.UnixMicro(),
				End: begin.Add(time.Duration(elapsed) * time.Second).UnixMicro(), Features: f, Reference: ref})
			begin = begin.Add(10 * time.Hour)
		}
	}
	return out, nil
}

func ptr[T any](v T) *T { return &v }

// splitmix is a tiny deterministic generator (SplitMix64) so synthetic data
// never depends on a global or seeded-by-clock source.
type splitmix struct{ s uint64 }

func (g *splitmix) next() uint64 {
	g.s += 0x9E3779B97F4A7C15
	z := g.s
	z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
	z = (z ^ z>>27) * 0x94D049BB133111EB
	return z ^ z>>31
}

func (g *splitmix) uniform() float64 { return (float64(g.next()>>11) + .5) / (1 << 53) }

// norm is a standard normal draw (Box-Muller, one value per call).
func (g *splitmix) norm() float64 {
	return math.Sqrt(-2*math.Log(g.uniform())) * math.Cos(2*math.Pi*g.uniform())
}
