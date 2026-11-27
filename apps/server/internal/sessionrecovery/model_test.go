package sessionrecovery

import (
	"math"
	"slices"
	"testing"
)

func synthetic() Input {
	b, au, l := 60., 60., 45.
	return Input{Dataset: "synthetic", Stack: "s", Generation: 1, AsOf: 200 * 24 * Hour, ValidBefore: 201 * 24 * Hour, Workouts: []Workout{{ID: "yesterday", Hash: "h", Start: 199 * 24 * Hour, End: 199*24*Hour + Hour, AU: &au, Baseline: &b, LongRef: &l, Minutes: 45}}}
}
func TestStructureAndClockProjection(t *testing.T) {
	in := synthetic()
	easy, e := Calculate(in)
	if e != nil || easy.RemainingHours == nil || *easy.RemainingHours <= 0 {
		t.Fatal("yesterday persists", e, easy)
	}
	in.Workouts[0].HighShare = .6
	in.Workouts[0].AnaerobicShare = .3
	hard, e := Calculate(in)
	if e != nil || hard.Range.High <= easy.Range.High {
		t.Fatal("equal AU must distinguish structure", e)
	}
	later, e := Freshen(hard, in.AsOf+6*Hour)
	if e != nil || math.Abs(later.Range.High-math.Max(0, hard.Range.High-6)) > .26 {
		t.Fatal("countdown", hard.Range, later.Range, e)
	}
	in.AsOf += 6 * Hour
	cold, _ := Calculate(in)
	if math.Abs(cold.Range.High-later.Range.High) > 1e-9 {
		t.Fatal("cold replay differs")
	}
	if TailBound() >= 1e-15 || hard.TailHoursError > .001 {
		t.Fatal("tail proof")
	}
	in.Workouts = append(in.Workouts, in.Workouts[0])
	if _, e := Calculate(in); e == nil {
		t.Fatal("duplicate inflated fatigue")
	}
}
func TestUnknownStructureRangeAndLimits(t *testing.T) {
	in := synthetic()
	in.Workouts[0].UnclassifiedShare = 1
	r, e := Calculate(in)
	if e != nil || r.Mode != "estimated" || r.Range.Low >= r.Range.High {
		t.Fatal(e, r)
	}
	bad := in
	bad.Workouts = slices.Clone(in.Workouts)
	bad.Workouts[0].HighShare = math.NaN()
	if _, e := Calculate(bad); e == nil {
		t.Fatal("NaN accepted")
	}
	x, e := Freshen(r, r.ValidBefore)
	if e != nil || x.RemainingHours != nil {
		t.Fatal("day boundary")
	}
}

// A run without a load baseline (a first week, or the first runs back after a
// break) withholds the result only while its worst case can still matter.
func TestOldBaselinelessRunStopsBlocking(t *testing.T) {
	in := synthetic()
	au := 60.
	old := Workout{ID: "first-week", Hash: "o", Start: 100 * 24 * Hour, End: 100*24*Hour + Hour, AU: &au, Minutes: 45}
	in.Workouts = append(in.Workouts, old)
	r, e := Calculate(in)
	if e != nil || r.Status != "available" || r.Mode != "complete" || r.RemainingHours == nil || len(r.Reasons) != 0 {
		t.Fatal("a 100-day-old run without a baseline still blocks", e, r.Status, r.Mode, r.Reasons)
	}
	recent := old
	recent.ID, recent.Start, recent.End = "last-week", 193*24*Hour, 193*24*Hour+Hour
	in.Workouts[len(in.Workouts)-1] = recent
	r, e = Calculate(in)
	if e != nil || r.Status != "insufficient_data" || r.Residual != nil || !slices.Contains(r.Reasons, "load_baseline_insufficient") {
		t.Fatal("a recent run without a baseline must withhold the result", e, r.Status, r.Reasons)
	}
}

// Missing structure or duration references on a run that has fully decayed
// do not downgrade today's result; on a recent run they do.
func TestOnlyMaterialRunsDowngradeMode(t *testing.T) {
	in := synthetic()
	b, au := 60., 60.
	old := Workout{ID: "no-hr-months-ago", Hash: "o", Start: 60 * 24 * Hour, End: 60*24*Hour + Hour, AU: &au, Baseline: &b, Minutes: 45, UnclassifiedShare: 1}
	in.Workouts = append(in.Workouts, old)
	r, e := Calculate(in)
	if e != nil || r.Mode != "complete" || len(r.Reasons) != 0 || len(r.Terms) != 2 {
		t.Fatal("a decayed unclassified run downgraded the result", e, r.Mode, r.Reasons)
	}
	in.Workouts[1].BaselineExtended = true
	in.Workouts[1].UnclassifiedShare = 0
	in.Workouts[1].Start, in.Workouts[1].End = 198*24*Hour, 198*24*Hour+Hour
	r, e = Calculate(in)
	if e != nil || r.Mode != "estimated" || !slices.Contains(r.Reasons, "load_baseline_extended") {
		t.Fatal("a recent fallback baseline must be visible", e, r.Mode, r.Reasons)
	}
}

// Unknown-load workouts are skipped completely: they neither generate residual
// fatigue terms nor add unknown burden nor withhold results without a baseline.
func TestUnknownLoadIsSkipped(t *testing.T) {
	in := synthetic()
	in.Workouts[0].AU = nil
	r, e := Calculate(in)
	if e != nil || r.Status != "available" || r.Mode != "complete" || len(r.Terms) != 0 ||
		r.UnknownBurden != 0 || r.RemainingHours == nil || *r.RemainingHours != 0 || len(r.Reasons) != 0 {
		t.Fatalf("unknown-only workout was not skipped: err=%v res=%+v", e, r)
	}
	in.Workouts[0].Baseline = nil
	rNoBase, e := Calculate(in)
	if e != nil || rNoBase.Status != "available" || rNoBase.Mode != "complete" || len(rNoBase.Terms) != 0 ||
		rNoBase.UnknownBurden != 0 || rNoBase.RemainingHours == nil || *rNoBase.RemainingHours != 0 {
		t.Fatalf("baselineless unknown workout blocked session recovery: err=%v res=%+v", e, rNoBase)
	}

	known := synthetic()
	base, e := Calculate(known)
	if e != nil {
		t.Fatal(e)
	}
	withUnknown := synthetic()
	withUnknown.Workouts = append(withUnknown.Workouts, Workout{
		ID: "short-low-hr", Hash: "u", Start: 199*24*Hour + 4*Hour, End: 199*24*Hour + 4*Hour + 189e6, Minutes: 3.15,
	})
	got, e := Calculate(withUnknown)
	if e != nil || got.Mode != base.Mode || len(got.Terms) != 1 || got.UnknownBurden != 0 ||
		got.RemainingHours == nil || base.RemainingHours == nil || *got.RemainingHours != *base.RemainingHours ||
		*got.Range != *base.Range || *got.Residual != *base.Residual {
		t.Fatalf("unknown workout affected known session recovery: got=%+v base=%+v err=%v", got, base, e)
	}
}

// An imputed AU builds a pulse like a measured one, without intensity
// structure; a run that still matters reports load_imputed and is estimated,
// an old one does not downgrade today's result.
func TestImputedLoadCountsAndDowngradesOnlyWhileMaterial(t *testing.T) {
	measured, e := Calculate(synthetic())
	if e != nil {
		t.Fatal(e)
	}
	in := synthetic()
	in.Workouts[0].Imputed = true
	r, e := Calculate(in)
	if e != nil || r.Status != "available" || r.Mode != "estimated" || !slices.Contains(r.Reasons, "load_imputed") ||
		len(r.Terms) != 1 || r.Terms[0].Unknown || r.UnknownBurden != 0 || *r.Residual != *measured.Residual || r.Confidence != .35 {
		t.Fatalf("recent imputed run: err=%v res=%+v", e, r)
	}
	in.AsOf += 20 * 24 * Hour
	in.ValidBefore += 20 * 24 * Hour
	old, e := Calculate(in)
	if e != nil || old.Mode != "complete" || slices.Contains(old.Reasons, "load_imputed") {
		t.Fatalf("an old imputed run still downgrades: err=%v res=%+v", e, old)
	}
}

func TestForecastDistinguishesOverrunningBounds(t *testing.T) {
	at := int64(1790000000e6)
	for _, c := range []struct {
		low, high         float64
		overLow, overHigh bool
	}{{1, 2.5, false, false}, {1, 4, false, true}, {3, 4, true, true}} {
		r := project(Result{Terms: []Term{{End: at, Pulse: Range{c.low, c.high}, Tau: Range{72, 72}}}}, at)
		if r.OverflowLow != c.overLow || r.OverflowHigh != c.overHigh || (r.ReadyAfter == nil) != c.overHigh {
			t.Fatalf("pulse %v–%v: unexpected overflow bounds: %+v", c.low, c.high, r)
		}
	}
}

// Results from the rollback releases carry previousConfigHash or policyOnlyHash;
// they stay readable and project unknown terms, while any other identity is refused.
func TestFreshenAcceptsRollbackIdentities(t *testing.T) {
	r, e := Calculate(synthetic())
	if e != nil || r.ConfigHash != ConfigHash() || ConfigHash() == previousConfigHash() || ConfigHash() == policyOnlyHash() {
		t.Fatal(e, r.ConfigHash)
	}
	for _, id := range []string{previousConfigHash(), policyOnlyHash()} {
		prev := r
		prev.ConfigHash = id
		prev.Terms = []Term{{ID: "old-unknown", Hash: "u", End: r.AsOf - Hour, Pulse: Range{1, 2}, Tau: Range{24, 48}, Unknown: true}}
		fresh, err := Freshen(prev, r.AsOf)
		if err != nil || fresh.UnknownBurden <= 0 {
			t.Fatalf("rollback identity %s failed: err=%v burden=%v", id, err, fresh.UnknownBurden)
		}
	}
	r.ConfigHash = Hash("other")
	if _, e := Freshen(r, r.AsOf); e == nil {
		t.Fatal("unknown identity accepted")
	}
}

func TestFreshenForReleaseConfig(t *testing.T) {
	r, e := Calculate(synthetic())
	if e != nil {
		t.Fatal(e)
	}
	r.ConfigHash = configHashFor("session-recovery-retired-policy-for-test")
	if _, e := Freshen(r, r.AsOf+Hour); e == nil {
		t.Fatal("the current code accepted an unknown identity")
	}
	if _, e := FreshenForConfig(r, r.AsOf+Hour, r.ConfigHash); e != nil {
		t.Fatal("frozen release identity refused", e)
	}
	for _, expected := range []string{ConfigHash(), ""} {
		if _, e := FreshenForConfig(r, r.AsOf+Hour, expected); e == nil {
			t.Fatalf("identity %q accepted for another artifact", expected)
		}
	}
}
