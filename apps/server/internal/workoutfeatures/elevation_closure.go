package workoutfeatures

import "math"

// Loop-closure drift correction of the route elevation profile.
//
// Route altitude (barometric or GPS) wanders over minutes. On a loop the
// runner passes the same place again and again, and the true altitude there
// does not change, so the difference between two passes is the altitude
// drift accumulated between them. A smooth drift curve d(t) (piecewise
// linear, knots every 120 s, d at the first knot fixed at 0, second
// differences penalised) is fitted to those differences by Huber-weighted
// least squares and subtracted. Terrain that repeats every lap is
// indistinguishable from periodic drift and stays in the profile; only the
// slow, non-repeating component is removed. Open routes without revisits
// are left untouched.
const (
	closureMatchM     = 8.0   // same place: within 8 m horizontally
	closureMinLagS    = 90.0  // passes at least 90 s apart
	closureQueryStepS = 5.0   // one revisit query every 5 s
	closureKnotS      = 120.0 // drift knots
	closureSmooth     = 4.0   // second-difference penalty weight
	closureHuberM     = 2.0
	closureMinPairs   = 30
	closureMinNoiseM  = 0.5
	closurePassGapS   = 20.0 // a new visit to a cell after 20 s away
)

// ClosurePolicy is part of the run-fitness feature policy string.
const ClosurePolicy = "loop-closure-drift-match8m-lag90s-pass20s-knot120s-smooth4-huber2-min30/v1"

// ElevationClosure reports the correction: revisit pairs used, the
// residual RMS of pair differences after correction (m), and whether the
// profile was corrected.
type ElevationClosure struct {
	Pairs     int
	RMS       float64
	Corrected bool
}

// NoiseM is the per-point altitude error implied by the closure residuals
// (a pair difference holds two errors), floored; 0 when not corrected.
func (c ElevationClosure) NoiseM() float64 {
	if !c.Corrected {
		return 0
	}
	return math.Max(closureMinNoiseM, c.RMS/math.Sqrt2)
}

type closurePair struct{ ti, tj, diff float64 }

// correctLoopDrift corrects profile in place (Altitude) and reports it.
// profile must be in time order.
func correctLoopDrift(profile []ElevationSample) ElevationClosure {
	var out ElevationClosure
	if len(profile) < 2*closureMinPairs {
		return out
	}
	t0 := profile[0].At
	sec := func(at int64) float64 { return float64(at-t0) / 1e6 }
	lat0 := profile[0].Lat * math.Pi / 180
	const r = 6371008.8
	xy := func(x ElevationSample) (float64, float64) {
		return (x.Lon - profile[0].Lon) * math.Pi / 180 * math.Cos(lat0) * r, (x.Lat - profile[0].Lat) * math.Pi / 180 * r
	}
	type cellKey struct{ x, y int }
	// Each cell keeps one point per pass (the first one of each visit, a new
	// visit starting closurePassGapS after the cell's previous point), so a
	// dense or stationary track cannot make the matching quadratic.
	grid := map[cellKey][]int{}
	lastIn := map[cellKey]float64{}
	pos := make([][2]float64, len(profile))
	for i, p := range profile {
		x, y := xy(p)
		pos[i] = [2]float64{x, y}
		k := cellKey{int(math.Floor(x / closureMatchM)), int(math.Floor(y / closureMatchM))}
		t := sec(p.At)
		if last, ok := lastIn[k]; !ok || t-last >= closurePassGapS {
			grid[k] = append(grid[k], i)
		}
		lastIn[k] = t
	}
	var pairs []closurePair
	next := -math.MaxFloat64
	for i, p := range profile {
		ti := sec(p.At)
		if ti < next {
			continue
		}
		next = ti + closureQueryStepS
		cx, cy := int(math.Floor(pos[i][0]/closureMatchM)), int(math.Floor(pos[i][1]/closureMatchM))
		best, bestD := -1, closureMatchM*closureMatchM
		for dx := -1; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				for _, j := range grid[cellKey{cx + dx, cy + dy}] {
					if sec(profile[j].At) > ti-closureMinLagS {
						continue
					}
					ex, ey := pos[i][0]-pos[j][0], pos[i][1]-pos[j][1]
					if d := ex*ex + ey*ey; d <= bestD {
						best, bestD = j, d
					}
				}
			}
		}
		if best >= 0 {
			pairs = append(pairs, closurePair{ti, sec(profile[best].At), p.Altitude - profile[best].Altitude})
		}
	}
	out.Pairs = len(pairs)
	if len(pairs) < closureMinPairs {
		return out
	}
	end := sec(profile[len(profile)-1].At)
	k := int(math.Ceil(end/closureKnotS)) + 1
	if k < 3 {
		return out
	}
	d := fitDrift(pairs, k)
	if d == nil {
		return out
	}
	at := func(t float64) float64 {
		u := t / closureKnotS
		i := min(int(u), k-2)
		f := u - float64(i)
		return d[i]*(1-f) + d[i+1]*f
	}
	ss := 0.0
	for _, p := range pairs {
		e := p.diff - (at(p.ti) - at(p.tj))
		ss += e * e
	}
	for i := range profile {
		profile[i].Altitude -= at(sec(profile[i].At))
	}
	out.RMS = math.Sqrt(ss / float64(len(pairs)))
	out.Corrected = true
	return out
}

// fitDrift solves for knot values d[0..k-1] (d[0]=0) by Huber IRLS.
func fitDrift(pairs []closurePair, k int) []float64 {
	n := k - 1 // unknowns d[1..k-1]
	basis := func(t float64) (int, float64) {
		u := t / closureKnotS
		i := min(int(u), k-2)
		return i, u - float64(i)
	}
	w := make([]float64, len(pairs))
	for i := range w {
		w[i] = 1
	}
	var sol []float64
	for iter := 0; iter < 4; iter++ {
		a := make([][]float64, n)
		for i := range a {
			a[i] = make([]float64, n+1)
		}
		// Coefficients are kept in a fixed index order (no map iteration),
		// so the float sums and therefore the features are deterministic.
		type term struct {
			i int
			c float64
		}
		add := func(terms []term, rhs, wt float64) {
			for _, tp := range terms {
				if tp.i == 0 || tp.c == 0 {
					continue
				}
				for _, tq := range terms {
					if tq.i == 0 || tq.c == 0 {
						continue
					}
					a[tp.i-1][tq.i-1] += wt * tp.c * tq.c
				}
				a[tp.i-1][n] += wt * tp.c * rhs
			}
		}
		merge := func(raw ...term) []term {
			var out []term
			for _, r := range raw {
				found := false
				for k := range out {
					if out[k].i == r.i {
						out[k].c += r.c
						found = true
						break
					}
				}
				if !found {
					out = append(out, r)
				}
			}
			return out
		}
		for idx, p := range pairs {
			i, f := basis(p.ti)
			j, g := basis(p.tj)
			add(merge(term{i, 1 - f}, term{i + 1, f}, term{j, -(1 - g)}, term{j + 1, -g}), p.diff, w[idx])
		}
		for i := 1; i+1 < k; i++ {
			add([]term{{i - 1, 1}, {i, -2}, {i + 1, 1}}, 0, closureSmooth)
		}
		x := solve(a)
		if x == nil {
			return nil
		}
		sol = append([]float64{0}, x...)
		for idx, p := range pairs {
			i, f := basis(p.ti)
			j, g := basis(p.tj)
			e := math.Abs(p.diff - (sol[i]*(1-f) + sol[i+1]*f - sol[j]*(1-g) - sol[j+1]*g))
			w[idx] = 1
			if e > closureHuberM {
				w[idx] = closureHuberM / e
			}
		}
	}
	return sol
}

// solve is Gaussian elimination with partial pivoting on an augmented matrix.
func solve(a [][]float64) []float64 {
	n := len(a)
	for c := 0; c < n; c++ {
		p := c
		for r := c + 1; r < n; r++ {
			if math.Abs(a[r][c]) > math.Abs(a[p][c]) {
				p = r
			}
		}
		if math.Abs(a[p][c]) < 1e-12 {
			return nil
		}
		a[c], a[p] = a[p], a[c]
		for r := c + 1; r < n; r++ {
			f := a[r][c] / a[c][c]
			for j := c; j <= n; j++ {
				a[r][j] -= f * a[c][j]
			}
		}
	}
	x := make([]float64, n)
	for r := n - 1; r >= 0; r-- {
		v := a[r][n]
		for j := r + 1; j < n; j++ {
			v -= a[r][j] * x[j]
		}
		x[r] = v / a[r][r]
	}
	return x
}
