package workoutfeatures

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"math"
	"strconv"
)

// Hand-written encoders for the few types that are serialized once per
// sample or route point: as unique() sort keys and inside the input hash.
// Each produces exactly the bytes json.Marshal produces, or reports false
// (for a string or raw value that would need escaping, or a non-finite
// number), in which case callers use json.Marshal itself. The byte identity
// is what keeps orders and hashes unchanged; jsonfast_test.go checks it.

type jsonBuf struct {
	b  []byte
	ok bool
	// h, when set, receives the output in pieces instead of b growing to
	// the whole document (used for hashing).
	h hash.Hash
}

// flush hands accumulated output to h once it is large.
func (w *jsonBuf) flush() {
	if w.h != nil && len(w.b) >= 32<<10 {
		w.h.Write(w.b)
		w.b = w.b[:0]
	}
}

func (w *jsonBuf) raw(s string) { w.b = append(w.b, s...) }
func (w *jsonBuf) int(v int64)  { w.b = strconv.AppendInt(w.b, v, 10) }

// str appends a string that needs no escaping under encoding/json's rules
// (printable ASCII without quote, backslash or HTML-sensitive characters).
func (w *jsonBuf) str(s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			w.ok = false
			return
		}
	}
	w.b = append(w.b, '"')
	w.b = append(w.b, s...)
	w.b = append(w.b, '"')
}

// float follows encoding/json: shortest representation, exponent form
// outside [1e-6, 1e21), and a two-digit negative exponent trimmed to one.
func (w *jsonBuf) float(f float64) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		w.ok = false
		return
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	w.b = strconv.AppendFloat(w.b, f, format, -1, 64)
	if format == 'e' {
		n := len(w.b)
		if n >= 4 && w.b[n-4] == 'e' && w.b[n-3] == '-' && w.b[n-2] == '0' {
			w.b[n-2] = w.b[n-1]
			w.b = w.b[:n-1]
		}
	}
}
func (w *jsonBuf) floatPtr(p *float64) {
	if p == nil {
		w.raw("null")
		return
	}
	w.float(*p)
}

// rawJSON appends a raw value that json.Marshal would emit unchanged: valid,
// without whitespace (hence already compact), without escape sequences and
// without characters it would escape.
func (w *jsonBuf) rawJSON(b json.RawMessage) {
	for _, c := range b {
		if c < 0x21 || c > 0x7e || c == '\\' || c == '<' || c == '>' || c == '&' {
			w.ok = false
			return
		}
	}
	if !json.Valid(b) {
		w.ok = false
		return
	}
	w.b = append(w.b, b...)
}

func (w *jsonBuf) fact(f FactRef) {
	w.raw(`{"kind":`)
	w.str(f.Kind)
	w.raw(`,"id":`)
	w.str(f.ID)
	w.raw(`,"hash":`)
	w.str(f.Hash)
	w.raw(`,"state":`)
	w.str(string(f.State))
	w.raw("}")
}
func (w *jsonBuf) quantity(q Quantity) {
	w.raw("{")
	if q.Category != nil {
		w.raw(`"category":`)
		w.int(int64(*q.Category))
		w.raw(",")
	}
	w.raw(`"fact":`)
	w.fact(q.Fact)
	w.raw(`,"type":`)
	w.str(q.Type)
	w.raw(`,"startUs":`)
	w.int(q.Start)
	w.raw(`,"endUs":`)
	w.int(q.End)
	w.raw(`,"value":`)
	w.float(q.Value)
	w.raw(`,"unit":`)
	w.str(q.Unit)
	w.raw(`,"sourceEpoch":`)
	w.str(q.Source)
	w.raw(`,"support":`)
	w.str(string(q.Support))
	if len(q.Metadata) > 0 {
		w.raw(`,"metadata":`)
		w.rawJSON(q.Metadata)
	}
	w.raw("}")
}
func (w *jsonBuf) quantities(xs []Quantity) {
	if xs == nil {
		w.raw("null")
		return
	}
	w.raw("[")
	for i, x := range xs {
		if i > 0 {
			w.raw(",")
		}
		w.quantity(x)
		w.flush()
	}
	w.raw("]")
}
func (w *jsonBuf) routePoint(p RoutePoint) {
	w.raw(`{"sequence":`)
	w.int(p.Sequence)
	w.raw(`,"atUs":`)
	w.int(p.At)
	w.raw(`,"latitude":`)
	w.float(p.Latitude)
	w.raw(`,"longitude":`)
	w.float(p.Longitude)
	w.raw(`,"altitude":`)
	w.floatPtr(p.Altitude)
	w.raw(`,"horizontalAccuracy":`)
	w.floatPtr(p.HorizontalAccuracy)
	w.raw(`,"verticalAccuracy":`)
	w.floatPtr(p.VerticalAccuracy)
	w.raw(`,"speed":`)
	w.floatPtr(p.Speed)
	w.raw(`,"course":`)
	w.floatPtr(p.Course)
	w.raw("}")
}
func (w *jsonBuf) route(r Route) {
	w.raw(`{"fact":`)
	w.fact(r.Fact)
	w.raw(`,"sourceEpoch":`)
	w.str(r.Source)
	w.raw(`,"points":`)
	if r.Points == nil {
		w.raw("null")
	} else {
		w.raw("[")
		for i, p := range r.Points {
			if i > 0 {
				w.raw(",")
			}
			w.routePoint(p)
			w.flush()
		}
		w.raw("]")
	}
	w.raw("}")
}
func (w *jsonBuf) series(s Series) {
	w.raw(`{"fact":`)
	w.fact(s.Fact)
	w.raw(`,"parentID":`)
	w.str(s.ParentID)
	w.raw(`,"type":`)
	w.str(s.Type)
	w.raw(`,"sourceEpoch":`)
	w.str(s.Source)
	w.raw(`,"points":`)
	w.quantities(s.Points)
	w.raw("}")
}

// marshal appends json.Marshal(v) for a value without a fast encoder; an
// error is recorded so the caller falls back to the plain path.
func (w *jsonBuf) marshal(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		w.ok = false
		return
	}
	w.b = append(w.b, b...)
}

// snapshot appends json.Marshal(s): the large sample, route and reference
// slices use the encoders above, everything else json.Marshal, in the
// struct's field order.
func (w *jsonBuf) snapshot(s RawWorkoutSnapshot) {
	w.raw(`{"energyKcal":`)
	w.floatPtr(s.EnergyKcal)
	w.raw(`,"workoutSourceEpoch":`)
	w.str(s.WorkoutSourceEpoch)
	w.raw(`,"enrichments":`)
	w.marshal(s.Enrichments)
	w.raw(`,"datasetID":`)
	w.str(s.DatasetID)
	w.raw(`,"workoutID":`)
	w.str(s.WorkoutID)
	w.raw(`,"generation":`)
	w.int(s.Generation)
	w.raw(`,"revision":`)
	w.int(s.Revision)
	w.raw(`,"asOfUs":`)
	w.int(s.AsOf)
	w.raw(`,"policy":`)
	w.marshal(s.Policy)
	w.raw(`,"algorithmVersion":`)
	w.str(s.AlgorithmVersion)
	w.raw(`,"fact":`)
	w.fact(s.Fact)
	w.raw(`,"startUs":`)
	w.int(s.Start)
	w.raw(`,"endUs":`)
	w.int(s.End)
	w.raw(`,"sourceDurationUs":`)
	w.int(s.DurationUs)
	w.raw(`,"distanceM":`)
	w.floatPtr(s.Distance)
	w.raw(`,"activityType":`)
	w.int(s.ActivityType)
	w.raw(`,"quantities":`)
	w.quantities(s.Quantities)
	w.raw(`,"statistics":`)
	w.marshal(s.Statistics)
	w.raw(`,"series":`)
	if s.Series == nil {
		w.raw("null")
	} else {
		w.raw("[")
		for i, x := range s.Series {
			if i > 0 {
				w.raw(",")
			}
			w.series(x)
		}
		w.raw("]")
	}
	w.raw(`,"routes":`)
	if s.Routes == nil {
		w.raw("null")
	} else {
		w.raw("[")
		for i, x := range s.Routes {
			if i > 0 {
				w.raw(",")
			}
			w.route(x)
		}
		w.raw("]")
	}
	w.raw(`,"events":`)
	w.marshal(s.Events)
	w.raw(`,"activities":`)
	w.marshal(s.Activities)
	w.raw(`,"metadata":`)
	if len(s.Metadata) == 0 {
		w.raw("null")
	} else {
		w.rawJSON(s.Metadata)
	}
	w.raw(`,"provenance":`)
	w.marshal(s.Provenance)
	w.raw(`,"parameters":`)
	w.marshal(s.Parameters)
	w.raw(`,"references":`)
	if s.References == nil {
		w.raw("null")
	} else {
		w.raw("[")
		for i, x := range s.References {
			if i > 0 {
				w.raw(",")
			}
			w.fact(x)
		}
		w.raw("]")
	}
	w.raw(`,"availability":`)
	w.marshal(s.Availability)
	w.raw("}")
}

// appendKey appends json.Marshal(x) for unique()'s sort key. ok=false means
// the caller must use json.Marshal (no fast encoder, or an unsafe value).
func appendKey[T any](b []byte, x T) ([]byte, bool) {
	w := jsonBuf{b: b, ok: true}
	switch v := any(x).(type) {
	case Quantity:
		w.quantity(v)
	case RoutePoint:
		w.routePoint(v)
	case FactRef:
		w.fact(v)
	case Route:
		w.route(v)
	case Series:
		w.series(v)
	case reading:
		w.raw(`{"Start":`)
		w.int(v.Start)
		w.raw(`,"End":`)
		w.int(v.End)
		w.raw(`,"Value":`)
		w.float(v.Value)
		w.raw(`,"Epoch":`)
		w.str(v.Epoch)
		w.raw(`,"Support":`)
		w.str(string(v.Support))
		w.raw(`,"Bad":`)
		w.b = strconv.AppendBool(w.b, v.Bad)
		w.raw("}")
	case string:
		w.str(v)
	case Reason:
		w.str(string(v))
	default:
		return b, false
	}
	return w.b, w.ok
}

// fastDigest is digest(v), the hex SHA-256 of json.Marshal(v), through the
// fast encoders for the values hashed per Workout (the snapshot and its fact
// manifest), streamed into the hash; ok=false means the plain path must be
// used.
func fastDigest(v any) (string, bool) {
	w := jsonBuf{ok: true, b: make([]byte, 0, 40<<10), h: sha256.New()}
	switch x := v.(type) {
	case RawWorkoutSnapshot:
		w.snapshot(x)
	case []FactRef:
		if x == nil {
			return "", false
		}
		w.raw("[")
		for i, f := range x {
			if i > 0 {
				w.raw(",")
			}
			w.fact(f)
			w.flush()
		}
		w.raw("]")
	default:
		return "", false
	}
	if !w.ok {
		return "", false
	}
	w.h.Write(w.b)
	return hex.EncodeToString(w.h.Sum(nil)), true
}

// fastJSON is json.Marshal(v) for the values fastDigest accepts; tests use it
// to compare the encoders with encoding/json.
func fastJSON(v any) ([]byte, bool) {
	w := jsonBuf{ok: true}
	switch x := v.(type) {
	case RawWorkoutSnapshot:
		w.snapshot(x)
	case []FactRef:
		if x == nil {
			return nil, false
		}
		w.raw("[")
		for i, f := range x {
			if i > 0 {
				w.raw(",")
			}
			w.fact(f)
		}
		w.raw("]")
	default:
		return nil, false
	}
	return w.b, w.ok
}
