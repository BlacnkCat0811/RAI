package workoutfeatures

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/rand/v2"
	"testing"
)

var trickyFloats = []float64{0, math.Copysign(0, -1), 1, -1, 3, 0.1, 1.5, 150.25, 1e-6, 9.99e-7, 1e-7, 1.23e-9, 5e-324,
	1e20, 1e21, 9.999999e20, 1.5e21, -2.5e-8, math.MaxFloat64, math.SmallestNonzeroFloat64, 1.0 / 3, 123456789.123456789, 31.230412, 121.473701}
var trickyStrings = []string{"", "a", "HKQuantityTypeIdentifierHeartRate", "count/min", "m/s", "degC", "°C", "a b", "a\"b", "a\\b", "<x>", "a&b",
	" ", "\x00", "\t", "\x7f", "\xff", "ok-UUID-0f8e", "condensed_parent"}
var trickyRaw = []string{"", "{}", "null", "[]", `{"a":1}`, `{"HKIndoorWorkout":false}`, `{"a": 1}`, `{"a":"<b>"}`, `{"a":"x\/y"}`, `{"a":"A"}`,
	`{"a":1.50}`, `[1,2,3]`, `"s"`, `{"a":"é"}`, `{}x`, `{"a":"b c"}`, `{"k":{"n":-0.0}}`}

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }
func randFloat(r *rand.Rand) float64 {
	if r.IntN(3) == 0 {
		return pick(r, trickyFloats)
	}
	return (r.Float64() - .5) * math.Pow(10, float64(r.IntN(50)-25))
}
func randFloatPtr(r *rand.Rand) *float64 {
	if r.IntN(4) == 0 {
		return nil
	}
	v := randFloat(r)
	return &v
}
func randFact(r *rand.Rand) FactRef {
	return FactRef{pick(r, trickyStrings), pick(r, trickyStrings), pick(r, trickyStrings), State(pick(r, trickyStrings))}
}
func randQuantity(r *rand.Rand) Quantity {
	q := Quantity{Fact: randFact(r), Type: pick(r, trickyStrings), Start: r.Int64() - r.Int64(), End: r.Int64N(1 << 62), Value: randFloat(r),
		Unit: pick(r, trickyStrings), Source: pick(r, trickyStrings), Support: TimeSupport(pick(r, trickyStrings)), Metadata: json.RawMessage(pick(r, trickyRaw))}
	if r.IntN(3) == 0 {
		c := r.IntN(200) - 100
		q.Category = &c
	}
	if r.IntN(5) == 0 {
		q.Metadata = nil
	}
	return q
}
func randPoint(r *rand.Rand) RoutePoint {
	return RoutePoint{Sequence: r.Int64(), At: r.Int64() - r.Int64(), Latitude: randFloat(r), Longitude: randFloat(r), Altitude: randFloatPtr(r),
		HorizontalAccuracy: randFloatPtr(r), VerticalAccuracy: randFloatPtr(r), Speed: randFloatPtr(r), Course: randFloatPtr(r)}
}

// Whenever a fast encoder accepts a value, its bytes equal json.Marshal's.
func TestFastJSONMatchesEncodingJSON(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	accepted := map[string]int{}
	check := func(name string, x any, got []byte, ok bool) {
		t.Helper()
		if !ok {
			return
		}
		accepted[name]++
		want, err := json.Marshal(x)
		if err != nil {
			t.Fatalf("%s: fast encoder accepted a value json.Marshal rejects (%v): %s", name, err, got)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s differs\n got %s\nwant %s", name, got, want)
		}
	}
	for i := 0; i < 50000; i++ {
		q := randQuantity(r)
		b, ok := appendKey(nil, q)
		check("quantity", q, b, ok)
		p := randPoint(r)
		b, ok = appendKey(nil, p)
		check("point", p, b, ok)
		f := randFact(r)
		b, ok = appendKey(nil, f)
		check("fact", f, b, ok)
		if i%50 == 0 {
			route := Route{Fact: randFact(r), Source: pick(r, trickyStrings)}
			if r.IntN(4) > 0 {
				route.Points = []RoutePoint{}
				for range r.IntN(4) {
					route.Points = append(route.Points, randPoint(r))
				}
			}
			b, ok = appendKey(nil, route)
			check("route", route, b, ok)
			series := Series{Fact: randFact(r), ParentID: pick(r, trickyStrings), Type: pick(r, trickyStrings), Source: pick(r, trickyStrings)}
			if r.IntN(4) > 0 {
				series.Points = []Quantity{}
				for range r.IntN(4) {
					series.Points = append(series.Points, randQuantity(r))
				}
			}
			b, ok = appendKey(nil, series)
			check("series", series, b, ok)
			refs := []FactRef{randFact(r), randFact(r)}
			b, ok = fastJSON(refs)
			check("refs", refs, b, ok)
		}
	}
	// Realistic snapshots must take the fast path and match byte for byte.
	for _, minutes := range []int{1, 20, 61} {
		s := synthetic(minutes * 60)
		n, err := Normalize(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []RawWorkoutSnapshot{s, n} {
			b, ok := fastJSON(x)
			if !ok {
				t.Fatal("realistic snapshot fell back to json.Marshal")
			}
			check("snapshot", x, b, ok)
		}
		n.Metadata, n.Series, n.References, n.Routes = nil, []Series{{Points: []Quantity{randQuantity(r)}}}, []FactRef{}, nil
		b, ok := fastJSON(n)
		check("snapshot_variant", n, b, ok)
	}
	for _, name := range []string{"quantity", "point", "fact", "route", "series", "refs", "snapshot"} {
		if accepted[name] == 0 {
			t.Fatalf("no %s value took the fast path", name)
		}
	}
	t.Logf("fast path accepted: %v", accepted)
}

// unique and digest keep their results with the fast keys.
func TestUniqueAndDigestUnchangedByFastKeys(t *testing.T) {
	s := synthetic(30 * 60)
	s.Quantities = append(s.Quantities, s.Quantities[:50]...)
	plain := func(xs []Quantity) []Quantity {
		type item struct {
			key   string
			value Quantity
		}
		a := []item{}
		for _, x := range xs {
			b, _ := json.Marshal(x)
			a = append(a, item{string(b), x})
		}
		for i := 1; i < len(a); i++ {
			for j := i; j > 0 && a[j].key < a[j-1].key; j-- {
				a[j], a[j-1] = a[j-1], a[j]
			}
		}
		out := []Quantity{}
		for i, x := range a {
			if i == 0 || x.key != a[i-1].key {
				out = append(out, x.value)
			}
		}
		return out
	}
	got, want := unique(s.Quantities), plain(s.Quantities)
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if !bytes.Equal(g, w) {
		t.Fatal("unique order or membership changed")
	}
	b, _ := json.Marshal(s)
	if digest(s) != func() string { h := digestBytes(b); return h }() {
		t.Fatal("snapshot digest changed")
	}
}

func digestBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
