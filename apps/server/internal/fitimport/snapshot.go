package fitimport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	wf "rai/server/internal/workoutfeatures"
)

// FIT manufacturer ids named in source identities.
const (
	manufacturerGarmin = 1
	manufacturerCOROS  = 294
)

// Assumed route accuracies (m): FIT records carry none. Satellite fixes of
// running watches are well inside the horizontal limit; the vertical value
// only feeds the optional net-grade noise model.
const (
	horizontalAccuracyM = 5
	verticalAccuracyM   = 1.5
)

// MinRecords is the fewest samples an activity needs to be converted.
const MinRecords = 60

// minSpeedMPS: standing-still FIT speeds are not speed observations
// (HealthKit running speed never reports them; workoutfeatures would count
// them as outliers).
const minSpeedMPS = 0.5

// Device is the stable source label of an activity (manufacturer and
// product), e.g. "garmin-3992"; one device is one source epoch.
func (a Activity) Device() string {
	kind := fmt.Sprintf("fit%d", a.Manufacturer)
	switch a.Manufacturer {
	case manufacturerGarmin:
		kind = "garmin"
	case manufacturerCOROS:
		kind = "coros"
	}
	return fmt.Sprintf("%s-%d", kind, a.Product)
}

// Indoor reports a treadmill or indoor session, or one without any position.
func (a Activity) Indoor() bool {
	if a.SubSport != nil && (*a.SubSport == 1 || *a.SubSport == 45) { // treadmill, indoor_running
		return true
	}
	for _, r := range a.Records {
		if r.Lat != nil && r.Lon != nil {
			return false
		}
	}
	return true
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func us(t float64) int64 { return int64(t * 1e6) }

// Snapshot maps an activity onto the raw Workout snapshot workoutfeatures
// computes: heart-rate and moving speed samples as instant points, positions with
// altitude as the route, FIT timer stops/starts as HealthKit pause (1) and
// resume (2) events, and the active time those events leave as the source
// duration. A trailing stop without a later start ends the Workout. The
// heart-rate reference is not part of the features and is left to the
// caller. ok is false when the activity has too few samples.
func Snapshot(id string, a Activity) (wf.RawWorkoutSnapshot, bool) {
	if len(a.Records) < MinRecords {
		return wf.RawWorkoutSnapshot{}, false
	}
	device := a.Device()
	src := wf.NewSource("com.fit."+device, "apple_watch", json.RawMessage(fmt.Sprintf(`{"bundleID":"com.fit.%s","productType":%q}`, device, device)))
	start := us(a.Start)
	end := max(us(a.Records[len(a.Records)-1].At), start+us(a.Elapsed))
	paused := false
	var events []wf.Event
	for _, e := range a.Events {
		t := us(e.At)
		if t <= start || t >= end {
			continue
		}
		if e.Start && paused {
			events = append(events, wf.Event{Type: 2, Start: t, End: t})
			paused = false
		} else if !e.Start && !paused {
			events = append(events, wf.Event{Type: 1, Start: t, End: t})
			paused = true
		}
	}
	if paused {
		end = events[len(events)-1].Start
		events = events[:len(events)-1]
	}
	active, mark := int64(0), start
	for _, e := range events {
		if e.Type == 1 {
			active += e.Start - mark
		} else {
			mark = e.Start
		}
	}
	active += end - mark
	indoor := a.Indoor()
	s := wf.RawWorkoutSnapshot{DatasetID: "fit-import", WorkoutID: id, Generation: 1, Revision: 1, AsOf: end + 1e6, Policy: wf.DefaultPolicy(),
		AlgorithmVersion: wf.Algorithm + "/" + wf.Version, Fact: wf.FactRef{Kind: "workout", ID: id, Hash: digest(id), State: wf.Present},
		Start: start, End: end, DurationUs: active, Distance: a.Distance, ActivityType: 37,
		Metadata: json.RawMessage(fmt.Sprintf(`{"HKIndoorWorkout":%t}`, indoor)), Provenance: []wf.Source{src}, Events: events}
	route := wf.Route{Fact: wf.FactRef{Kind: "route", ID: id + ":route", Hash: digest(id + ":route"), State: wf.Present}, Source: src.Epoch}
	hacc, vacc := float64(horizontalAccuracyM), verticalAccuracyM
	prev := int64(-1)
	for i, r := range a.Records {
		t := us(r.At)
		if t <= prev || t < start || t > end {
			continue
		}
		prev = t
		if r.HR != nil {
			s.Quantities = append(s.Quantities, wf.Quantity{Fact: wf.FactRef{Kind: "quantity", ID: fmt.Sprint("hr:", i), State: wf.Present},
				Type: wf.HR, Start: t, End: t, Value: *r.HR, Unit: "count/min", Source: src.Epoch, Support: wf.InstantPoint})
		}
		if r.Speed != nil && *r.Speed >= minSpeedMPS {
			s.Quantities = append(s.Quantities, wf.Quantity{Fact: wf.FactRef{Kind: "quantity", ID: fmt.Sprint("speed:", i), State: wf.Present},
				Type: wf.Speed, Start: t, End: t, Value: *r.Speed, Unit: "m/s", Source: src.Epoch, Support: wf.InstantPoint})
		}
		if !indoor && r.Lat != nil && r.Lon != nil {
			p := wf.RoutePoint{Sequence: int64(len(route.Points)), At: t, Latitude: *r.Lat, Longitude: *r.Lon, Altitude: r.Altitude,
				HorizontalAccuracy: &hacc, VerticalAccuracy: &vacc}
			route.Points = append(route.Points, p)
		}
	}
	if len(route.Points) > 1 {
		s.Routes = []wf.Route{route}
	}
	return s, true
}

// SameRun reports whether two activities are copies of one run (exports of
// several platforms often repeat it): starts within two minutes.
func SameRun(a, b Activity) bool {
	d := a.Start - b.Start
	return d > -120 && d < 120
}
