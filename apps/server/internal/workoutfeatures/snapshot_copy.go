package workoutfeatures

import (
	"encoding/json"
	"unicode/utf8"
)

// copySnapshot returns what Normalize's JSON round trip would produce,
// json.Unmarshal(json.Marshal(in)), without serializing the snapshot. It
// reports false when the round trip could change or reject a value (a
// non-finite number, invalid UTF-8 or an invalid raw JSON value); the caller
// then uses the round trip itself, so behaviour is unchanged for such input.
//
// Round-trip rules reproduced here: nil and empty slices/maps stay nil and
// empty; pointers are fresh copies; an empty raw value is dropped by
// omitempty fields and becomes JSON null in the others. Raw values are
// otherwise copied as they are: every raw field is canonicalized by
// Normalize afterwards, which removes the compaction and HTML escaping the
// round trip would have applied.
func copySnapshot(in RawWorkoutSnapshot) (RawWorkoutSnapshot, bool) {
	c := copier{ok: true}
	out := in
	out.EnergyKcal = c.float(in.EnergyKcal)
	c.str(in.WorkoutSourceEpoch, in.DatasetID, in.WorkoutID, in.AlgorithmVersion)
	c.policy(in.Policy)
	c.fact(in.Fact)
	out.Distance = c.float(in.Distance)
	out.Metadata = c.raw(in.Metadata, false)
	if in.Enrichments != nil {
		out.Enrichments = make([]Enrichment, len(in.Enrichments))
		for i, x := range in.Enrichments {
			c.fact(x.Fact)
			c.str(x.SourceBundleID)
			x.Distance, x.EnergyKcal = c.float(x.Distance), c.float(x.EnergyKcal)
			if x.RouteAvailable != nil {
				v := *x.RouteAvailable
				x.RouteAvailable = &v
			}
			x.Metadata = c.raw(x.Metadata, false)
			out.Enrichments[i] = x
		}
	}
	out.Quantities = c.quantities(in.Quantities)
	out.Statistics = c.statistics(in.Statistics)
	if in.Series != nil {
		out.Series = make([]Series, len(in.Series))
		for i, x := range in.Series {
			c.fact(x.Fact)
			c.str(x.ParentID, x.Type, x.Source)
			x.Points = c.quantities(x.Points)
			out.Series[i] = x
		}
	}
	if in.Routes != nil {
		out.Routes = make([]Route, len(in.Routes))
		for i, x := range in.Routes {
			c.fact(x.Fact)
			c.str(x.Source)
			if x.Points != nil {
				points := make([]RoutePoint, len(x.Points))
				for j, p := range x.Points {
					c.finite(p.Latitude, p.Longitude)
					p.Altitude, p.HorizontalAccuracy, p.VerticalAccuracy = c.float(p.Altitude), c.float(p.HorizontalAccuracy), c.float(p.VerticalAccuracy)
					p.Speed, p.Course = c.float(p.Speed), c.float(p.Course)
					points[j] = p
				}
				x.Points = points
			}
			out.Routes[i] = x
		}
	}
	out.Events = c.events(in.Events)
	if in.Activities != nil {
		out.Activities = make([]Activity, len(in.Activities))
		for i, x := range in.Activities {
			c.str(x.ID)
			if x.End != nil {
				v := *x.End
				x.End = &v
			}
			x.Configuration = c.raw(x.Configuration, false)
			x.Metadata = c.raw(x.Metadata, true)
			x.Events = c.events(x.Events)
			x.Statistics = c.statistics(x.Statistics)
			out.Activities[i] = x
		}
	}
	if in.Provenance != nil {
		out.Provenance = make([]Source, len(in.Provenance))
		for i, x := range in.Provenance {
			c.str(x.Epoch, x.BundleID, x.Classification)
			x.Descriptor = c.raw(x.Descriptor, true)
			out.Provenance[i] = x
		}
	}
	if in.Parameters != nil {
		out.Parameters = make([]Parameter, len(in.Parameters))
		for i, x := range in.Parameters {
			c.str(x.ID, x.Hash, x.Supersedes, x.Provenance)
			c.finite(x.RestHR, x.MaxHR)
			if x.EffectiveThrough != nil {
				v := *x.EffectiveThrough
				x.EffectiveThrough = &v
			}
			out.Parameters[i] = x
		}
	}
	if in.References != nil {
		out.References = make([]FactRef, len(in.References))
		for i, x := range in.References {
			c.fact(x)
			out.References[i] = x
		}
	}
	if in.Availability != nil {
		out.Availability = make(map[string]State, len(in.Availability))
		for k, v := range in.Availability {
			c.str(k, string(v))
			out.Availability[k] = v
		}
	}
	return out, c.ok
}

type copier struct{ ok bool }

func (c *copier) str(xs ...string) {
	for _, x := range xs {
		if !utf8.ValidString(x) {
			c.ok = false
		}
	}
}
func (c *copier) finite(xs ...float64) {
	for _, x := range xs {
		if !finite(x) {
			c.ok = false
		}
	}
}
func (c *copier) float(p *float64) *float64 {
	if p == nil {
		return nil
	}
	c.finite(*p)
	v := *p
	return &v
}
func (c *copier) fact(f FactRef) { c.str(f.Kind, f.ID, f.Hash, string(f.State)) }
func (c *copier) policy(p Policy) {
	c.str(p.Version, p.SourcePolicy)
	c.finite(p.HorizontalAccuracyM, p.VerticalAccuracyM, p.MaxSpeedMPS, p.HRSpikeBPM)
}

// raw copies a raw JSON value as the round trip leaves it before
// canonicalization (see copySnapshot).
func (c *copier) raw(b json.RawMessage, omitempty bool) json.RawMessage {
	if len(b) == 0 {
		if omitempty {
			return nil
		}
		return json.RawMessage("null")
	}
	if !json.Valid(b) {
		c.ok = false
	}
	return append(json.RawMessage(nil), b...)
}
func (c *copier) quantities(xs []Quantity) []Quantity {
	if xs == nil {
		return nil
	}
	out := make([]Quantity, len(xs))
	for i, q := range xs {
		if q.Category != nil {
			v := *q.Category
			q.Category = &v
		}
		c.fact(q.Fact)
		c.str(q.Type, q.Unit, q.Source, string(q.Support))
		c.finite(q.Value)
		q.Metadata = c.raw(q.Metadata, true)
		out[i] = q
	}
	return out
}
func (c *copier) statistics(xs []Statistic) []Statistic {
	if xs == nil {
		return nil
	}
	out := make([]Statistic, len(xs))
	for i, x := range xs {
		c.str(x.Unit, x.Type)
		x.Sum, x.Average, x.Maximum, x.Minimum = c.float(x.Sum), c.float(x.Average), c.float(x.Maximum), c.float(x.Minimum)
		out[i] = x
	}
	return out
}
func (c *copier) events(xs []Event) []Event {
	if xs == nil {
		return nil
	}
	out := make([]Event, len(xs))
	for i, x := range xs {
		x.Metadata = c.raw(x.Metadata, true)
		out[i] = x
	}
	return out
}
