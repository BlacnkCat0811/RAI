package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strings"
	"time"

	"rai/server/internal/syncing"

	"github.com/jackc/pgx/v5"
)

// The v6 wire has no child UUID. Identify an immutable observation by the
// projected value and its occurrence among identical observations, regardless
// of where earlier/later observations appear in a subsequent snapshot.
type snapshotFactKey [32]byte

func snapshotDigest(write func(hash.Hash)) snapshotFactKey {
	h := sha256.New()
	write(h)
	var key snapshotFactKey
	h.Sum(key[:0])
	return key
}

func snapshotSampleKey(event syncing.Event, series [][]byte) snapshotFactKey {
	return snapshotDigest(func(h hash.Hash) {
		fmt.Fprintf(h, "sample|%q|%q|%d|%d|", event.Type, event.Source.BundleID, *event.StartUs, *event.EndUs)
		if event.Quantity != nil {
			fmt.Fprintf(h, "%q|%x|", event.Quantity.Unit, event.Quantity.Value)
		} else {
			fmt.Fprintf(h, "category|%d|", *event.Category)
		}
		for _, digest := range series {
			h.Write(digest)
		}
	})
}

func snapshotRouteKey(source string, chunks [][]byte) snapshotFactKey {
	return snapshotDigest(func(h hash.Hash) {
		fmt.Fprintf(h, "route|%q|", source)
		for _, digest := range chunks {
			h.Write(digest)
		}
	})
}

func snapshotSeriesHashes(points []syncing.SeriesPoint) [][]byte {
	var hashes [][]byte
	for _, chunk := range bundleSeriesChunks(points) {
		_, digest := syncing.SeriesPointsCanonical(chunk)
		hashes = append(hashes, digest)
	}
	return hashes
}

func snapshotRouteHashes(route syncing.WorkoutBundleRoute) [][]byte {
	var hashes [][]byte
	for _, chunk := range bundleRouteChunks(route) {
		_, digest := syncing.RoutePointsCanonical(chunk)
		hashes = append(hashes, digest)
	}
	return hashes
}

// Legacy imports used wire positions. Reuse their UUIDs for identical facts
// already on disk, including ones omitted by the last snapshot.
func legacySnapshotAliases(ctx context.Context, tx pgx.Tx, dataset, workout string) (map[snapshotFactKey][]string, error) {
	var migrated bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workout_ingests
		WHERE dataset_id=$1 AND workout_uuid=$2 AND legacy_identity)`, dataset, workout).Scan(&migrated); err != nil || !migrated {
		return nil, err
	}
	// The old positional map cannot safely be reconstructed from surviving
	// rows alone once a legacy projected fact has been deleted. Keep that
	// deletion authoritative even for a reordered snapshot.
	var deleted bool
	if err := tx.QueryRow(ctx, `WITH legacy AS MATERIALIZED (
		SELECT payload FROM workout_imports WHERE dataset_id=$1 AND workout_uuid=$2
		  AND payload->>'protocolVersion'='6' AND payload->>'projectionVersion'='1'
	), ids AS (
		SELECT s->>'type' AS kind,s->>'uuid' AS id FROM legacy, jsonb_array_elements(payload->'samples') s
		UNION ALL
		SELECT $3,r->>'routeID' FROM legacy, jsonb_array_elements(payload->'routes') r
	)
	SELECT EXISTS(SELECT 1 FROM ids JOIN entity_tombstones t
		ON t.dataset_id=$1 AND t.sample_type=ids.kind AND t.sample_uuid=ids.id::uuid)`,
		dataset, workout, syncing.RouteType).Scan(&deleted); err != nil {
		return nil, err
	}
	if !deleted {
		var err error
		deleted, err = legacyWireChildDeleted(ctx, tx, dataset, workout)
		if err != nil {
			return nil, err
		}
	}
	if deleted {
		return nil, syncing.Fail(409, "workout_legacy_child_deleted")
	}

	type historicalSample struct {
		event  syncing.Event
		series string
	}
	rows, err := tx.Query(ctx, `SELECT a.sample_uuid::text,a.sample_type,h.event_start,h.event_end,
		h.source_bundle_id,h.unit,h.value_numeric,h.value_category,COALESCE(s.series_id::text,'')
		FROM workout_samples a JOIN health_samples h USING(dataset_id,sample_type,sample_uuid)
		LEFT JOIN series_uploads s USING(dataset_id,sample_type,sample_uuid)
		WHERE a.dataset_id=$1 AND a.workout_uuid=$2 AND get_byte(uuid_send(a.sample_uuid),6)>>4=5
		ORDER BY a.sample_uuid`, dataset, workout)
	if err != nil {
		return nil, err
	}
	samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (historicalSample, error) {
		var s historicalSample
		var from, to time.Time
		var source syncing.Source
		var unit *string
		var value *float64
		err := row.Scan(&s.event.UUID, &s.event.Type, &from, &to, &source.BundleID, &unit, &value, &s.event.Category, &s.series)
		start, end := from.UnixMicro(), to.UnixMicro()
		s.event.StartUs, s.event.EndUs, s.event.Source = &start, &end, &source
		if unit != nil && value != nil {
			s.event.Quantity = &syncing.Quantity{Unit: *unit, Value: *value}
		}
		return s, err
	})
	if err != nil {
		return nil, err
	}
	var seriesIDs []string
	for _, sample := range samples {
		if sample.series != "" {
			seriesIDs = append(seriesIDs, sample.series)
		}
	}
	seriesHashes, err := seriesChunkHashes(ctx, tx, dataset, seriesIDs)
	if err != nil {
		return nil, err
	}
	aliases := make(map[snapshotFactKey][]string, len(samples))
	for _, sample := range samples {
		if sample.event.Quantity == nil && sample.event.Category == nil {
			continue
		}
		key := snapshotSampleKey(sample.event, seriesHashes[sample.series])
		aliases[key] = append(aliases[key], sample.event.UUID)
	}
	rows, err = tx.Query(ctx, `SELECT route_uuid::text,source_bundle_id FROM workout_routes
		WHERE dataset_id=$1 AND workout_uuid=$2 AND state='sealed' AND get_byte(uuid_send(route_uuid),6)>>4=5
		ORDER BY route_uuid`, dataset, workout)
	if err != nil {
		return nil, err
	}
	type historicalRoute struct{ id, source string }
	routes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (historicalRoute, error) {
		var route historicalRoute
		err := row.Scan(&route.id, &route.source)
		return route, err
	})
	if err != nil {
		return nil, err
	}
	routeIDs := make([]string, 0, len(routes))
	for _, route := range routes {
		routeIDs = append(routeIDs, route.id)
	}
	routeHashes, err := routeChunkHashes(ctx, tx, dataset, routeIDs)
	if err != nil {
		return nil, err
	}
	for _, route := range routes {
		key := snapshotRouteKey(route.source, routeHashes[route.id])
		aliases[key] = append(aliases[key], route.id)
	}
	return aliases, nil
}

// Before the compact projection was introduced, the import history contained
// the v6 wire document itself. Recover its original positional IDs only when
// there are legacy-version tombstones to check.
func legacyWireChildDeleted(ctx context.Context, tx pgx.Tx, dataset, workout string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT payload FROM workout_imports
		WHERE dataset_id=$1 AND workout_uuid=$2 AND payload->>'protocolVersion'='6' AND payload ? 'source'
		AND EXISTS (SELECT 1 FROM entity_tombstones WHERE dataset_id=$1 AND get_byte(uuid_send(sample_uuid),6)>>4=5)`,
		dataset, workout)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	candidates := make(map[string]bool)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		table, err := workoutImportSources(raw)
		if err != nil {
			return false, err
		}
		for key := range table.Samples {
			_, id, _ := strings.Cut(key, ":")
			candidates[id] = true
		}
		for id := range table.Routes {
			candidates[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	ids := slices.Collect(maps.Keys(candidates))
	for _, batch := range batchIndexes(len(ids), func(i int) int { return len(ids[i]) + 32 }) {
		var deleted bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM entity_tombstones
			WHERE dataset_id=$1 AND sample_uuid=ANY($2::uuid[]))`, dataset, contiguous(ids, batch)).Scan(&deleted); err != nil || deleted {
			return deleted, err
		}
	}
	return false, nil
}

type snapshotSampleIdentity struct {
	key    snapshotFactKey
	series *syncing.WorkoutBundleSeries
}

func snapshotSampleIdentities(b *syncing.WorkoutBundle, seriesHashes [][][]byte) []snapshotSampleIdentity {
	seriesBySample := make(map[sampleKey]int, len(b.Series))
	for i, series := range b.Series {
		seriesBySample[sampleKey{series.SampleType, series.SampleUUID}] = i
	}
	identities := make([]snapshotSampleIdentity, len(b.Samples))
	for i, sample := range b.Samples {
		var hashes [][]byte
		if index, found := seriesBySample[sampleKey{sample.Type, sample.UUID}]; found {
			hashes = seriesHashes[index]
			identities[i].series = &b.Series[index]
		}
		identities[i].key = snapshotSampleKey(sample, hashes)
	}
	return identities
}

func assignSnapshotFactIDs(ctx context.Context, tx pgx.Tx, b *syncing.WorkoutBundle, workoutExists bool, samples []snapshotSampleIdentity, routes []snapshotFactKey) error {
	var aliases map[snapshotFactKey][]string
	if workoutExists {
		var err error
		aliases, err = legacySnapshotAliases(ctx, tx, b.DatasetID, b.WorkoutID)
		if err != nil {
			return err
		}
	}
	occurrences := make(map[snapshotFactKey]uint32, len(b.Samples)+len(b.Routes))
	identity := func(key snapshotFactKey) string {
		n := occurrences[key]
		occurrences[key]++
		if ids := aliases[key]; int(n) < len(ids) {
			return ids[n]
		}
		h := sha256.New()
		h.Write([]byte(b.DatasetID))
		h.Write([]byte(b.WorkoutID))
		h.Write(key[:])
		h.Write(binary.BigEndian.AppendUint32(nil, n))
		id := h.Sum(nil)
		// UUIDv8 keeps new identities disjoint from the legacy UUIDv5 namespace.
		id[6], id[8] = id[6]&0x0f|0x80, id[8]&0x3f|0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
	}
	attribution := b.SourceTable
	sampleSources := make(map[string]syncing.HealthKitSource, len(b.Samples))
	for i := range b.Samples {
		s := &b.Samples[i]
		id := identity(samples[i].key)
		sampleSources[s.Type+":"+id] = attribution.Samples[s.Type+":"+s.UUID]
		s.UUID = id
		if series := samples[i].series; series != nil {
			series.SampleUUID = id
		}
	}
	attribution.Samples = sampleSources
	routeSources := make(map[string]syncing.HealthKitSource, len(b.Routes))
	for i := range b.Routes {
		r := &b.Routes[i]
		id := identity(routes[i])
		routeSources[id] = attribution.Routes[r.RouteID]
		r.RouteID = id
	}
	attribution.Routes = routeSources
	return nil
}

// A v6 import's provenance also covers retained facts present in an older
// snapshot. Previously accepted snapshots are append-only.
func mergeWorkoutSnapshotSources(ctx context.Context, tx pgx.Tx, b *syncing.WorkoutBundle) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT payload FROM workout_imports WHERE dataset_id=$1 AND workout_uuid=$2
		AND payload->>'protocolVersion'='6' ORDER BY imported_at DESC,bundle_sha256 DESC LIMIT 1`,
		b.DatasetID, b.WorkoutID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	prior, err := workoutImportSources(raw)
	if err != nil {
		return err
	}
	for key, source := range prior.Samples {
		if _, exists := b.SourceTable.Samples[key]; !exists {
			b.SourceTable.Samples[key] = source
		}
	}
	for id, source := range prior.Routes {
		if _, exists := b.SourceTable.Routes[id]; !exists {
			b.SourceTable.Routes[id] = source
		}
	}
	return nil
}
