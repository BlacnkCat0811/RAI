package workoutfeatures

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

// copySnapshot must equal the JSON round trip exactly (nil vs empty included)
// whenever it reports ok, and must decline input the round trip alters.
func TestCopySnapshotMatchesRoundTrip(t *testing.T) {
	cat := 3
	end := int64(9)
	yes := true
	cases := map[string]func(*RawWorkoutSnapshot){
		"synthetic": func(*RawWorkoutSnapshot) {},
		"empty_and_nil": func(s *RawWorkoutSnapshot) {
			s.Quantities = []Quantity{}
			s.Statistics = nil
			s.Events = []Event{}
			s.Availability = map[string]State{}
			s.Metadata = nil
			s.Routes[0].Points = []RoutePoint{}
			s.Series = []Series{{Fact: FactRef{"series", "a", "h", Present}, Points: nil}, {Points: []Quantity{}}}
		},
		"raw_values": func(s *RawWorkoutSnapshot) {
			s.Metadata = json.RawMessage(` { "a" : "<b>&" , "n": 1.50 } `)
			s.Quantities[0].Metadata = json.RawMessage(`{}`)
			s.Quantities[1].Metadata = json.RawMessage{}
			s.Quantities[2].Category = &cat
			s.Enrichments = []Enrichment{{Fact: FactRef{"enrichment", "e", "h", Present}, Metadata: nil, RouteAvailable: &yes, Distance: ptr(5)}, {Metadata: json.RawMessage(`[1, 2]`)}}
			s.Activities = []Activity{{ID: "x", End: &end, Configuration: nil, Metadata: json.RawMessage{}, Events: []Event{{Type: 1, Metadata: json.RawMessage(`null`)}}, Statistics: []Statistic{{Type: HR, Average: ptr(150)}}}}
			s.Events = []Event{{Type: 3, Metadata: json.RawMessage(`{"k":"v"}`)}}
			s.Provenance = append(s.Provenance, Source{Epoch: "e2", Descriptor: json.RawMessage{}})
			s.Availability = map[string]State{"route:x": Missing, "series:y": Condensed}
			through := int64(4)
			s.Parameters[0].EffectiveThrough = &through
		},
		"unicode": func(s *RawWorkoutSnapshot) { s.Quantities[0].Unit = "°C – ok  " },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := synthetic(120)
			mutate(&s)
			if _, ok := copySnapshot(s); !ok {
				t.Fatal("declined valid input")
			}
			want, err := normalize(s, roundTrip)
			if err != nil {
				t.Fatal(err)
			}
			got, err := normalize(s, deepCopy)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				i := 0
				for i < len(g) && i < len(w) && g[i] == w[i] {
					i++
				}
				lo := max(0, i-150)
				t.Fatalf("normalize differs at %d (json equal=%v)\n got …%.250s\nwant …%.250s", i, string(g) == string(w), g[lo:], w[lo:])
			}
			// The copy shares no memory with its input.
			if len(got.Quantities) == 0 {
				return
			}
			got.Quantities[0].Value = -1
			if s.Quantities[0].Value == -1 {
				t.Fatal("copy aliases input")
			}
		})
	}
	for name, mutate := range map[string]func(*RawWorkoutSnapshot){
		"nan":          func(s *RawWorkoutSnapshot) { s.Quantities[0].Value = math.NaN() },
		"inf_pointer":  func(s *RawWorkoutSnapshot) { s.Routes[0].Points[0].Altitude = ptr(math.Inf(1)) },
		"invalid_utf8": func(s *RawWorkoutSnapshot) { s.Quantities[0].Fact.ID = "a\xffb" },
		"invalid_key":  func(s *RawWorkoutSnapshot) { s.Availability = map[string]State{"\xfe": Missing} },
		"invalid_raw":  func(s *RawWorkoutSnapshot) { s.Quantities[0].Metadata = json.RawMessage(`{} x`) },
	} {
		t.Run("declines_"+name, func(t *testing.T) {
			s := synthetic(60)
			mutate(&s)
			if _, ok := copySnapshot(s); ok {
				t.Fatal("accepted input the round trip alters or rejects")
			}
			// Normalize keeps its previous behaviour through the round trip.
			n1, e1 := Normalize(s)
			if _, e2 := roundTrip(s); (e1 == nil) == (e2 != nil) && e2 != nil {
				t.Fatalf("normalize %v, round trip %v", e1, e2)
			}
			_ = n1
		})
	}
}
