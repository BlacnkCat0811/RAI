package postgres

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"rai/server/internal/syncing"
)

type workoutSampleIdentity struct {
	Type   string                   `json:"type"`
	UUID   string                   `json:"uuid"`
	Source *syncing.HealthKitSource `json:"source,omitempty"`
}

type workoutRouteIdentity struct {
	RouteID string                   `json:"routeID"`
	Source  *syncing.HealthKitSource `json:"source,omitempty"`
}

// This is an internal read model, never an upload payload. The authoritative
// protocol-6 bytes (and their digest) remain in workout_ingests.raw_json. Only
// identities actually projected into facts and their shared source belong in
// JSONB, so arbitrary extensions cannot prevent the fact transaction committing.
type workoutImportProjection struct {
	ProtocolVersion   int                     `json:"protocolVersion"`
	ProjectionVersion int                     `json:"projectionVersion"`
	WorkoutSource     syncing.HealthKitSource `json:"workoutSource"`
	Samples           []workoutSampleIdentity `json:"samples"`
	Routes            []workoutRouteIdentity  `json:"routes"`
}

func workoutImportJSON(bundle syncing.WorkoutBundle, raw []byte) ([]byte, error) {
	if bundle.ProtocolVersion != 6 {
		return raw, nil
	}
	if bundle.SourceTable == nil {
		return nil, syncing.Fail(422, "unsupported_payload")
	}
	table := bundle.SourceTable
	p := workoutImportProjection{ProtocolVersion: 6, ProjectionVersion: 2,
		WorkoutSource: table.Workout,
		Samples:       make([]workoutSampleIdentity, 0, len(table.Samples)),
		Routes:        make([]workoutRouteIdentity, 0, len(table.Routes))}
	override := func(source syncing.HealthKitSource) *syncing.HealthKitSource {
		if reflect.DeepEqual(source, table.Workout) {
			return nil
		}
		return &source
	}
	for _, key := range slices.Sorted(maps.Keys(table.Samples)) {
		kind, id, _ := strings.Cut(key, ":")
		p.Samples = append(p.Samples, workoutSampleIdentity{Type: kind, UUID: id, Source: override(table.Samples[key])})
	}
	for _, id := range slices.Sorted(maps.Keys(table.Routes)) {
		p.Routes = append(p.Routes, workoutRouteIdentity{RouteID: id, Source: override(table.Routes[id])})
	}
	return json.Marshal(p)
}

func workoutImportSources(raw []byte) (*syncing.BundleSourceTable, error) {
	var header struct {
		ProjectionVersion json.RawMessage `json:"projectionVersion"`
		Source            json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return nil, err
	}
	// Valid wire payloads always have a root source. Do not interpret a producer's
	// unknown projectionVersion/workoutSource extensions as our internal format.
	if len(header.Source) != 0 {
		return syncing.WorkoutPayloadSourceTable(raw)
	}
	var version int
	if json.Unmarshal(header.ProjectionVersion, &version) != nil || (version != 1 && version != 2) {
		return nil, syncing.Fail(422, "unsupported_payload")
	}
	var p workoutImportProjection
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.ProtocolVersion != 6 || p.WorkoutSource.Validate() != nil {
		return nil, syncing.Fail(422, "unsupported_payload")
	}
	table := &syncing.BundleSourceTable{Workout: p.WorkoutSource,
		Samples: make(map[string]syncing.HealthKitSource, len(p.Samples)),
		Routes:  make(map[string]syncing.HealthKitSource, len(p.Routes))}
	for _, sample := range p.Samples {
		source := p.WorkoutSource
		if sample.Source != nil {
			source = *sample.Source
		}
		table.Samples[sample.Type+":"+sample.UUID] = source
	}
	for _, route := range p.Routes {
		source := p.WorkoutSource
		if route.Source != nil {
			source = *route.Source
		}
		table.Routes[route.RouteID] = source
	}
	return table, nil
}
