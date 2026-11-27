package postgres

import (
	"encoding/json"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	"rai/server/internal/hrref"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/modelrelease"
	rc "rai/server/internal/recovery"
	"rai/server/internal/syncing"
)

func TestRecoveryTypedReferenceSelection(t *testing.T) {
	at := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	makeRow := func(id string, age int, value float64) stackInput {
		b, _ := json.Marshal(map[string]any{"restingHR": value, "restingMeasuredAt": at.AddDate(0, 0, -100)})
		return stackInput{ID: id, Kind: "hr_reference", Hash: "synthetic-" + id, From: at.AddDate(0, 0, -age), Known: at, Payload: b}
	}
	old, recent := makeRow("old", 90, 60), makeRow("recent", 1, 50)
	r, conflict := recoveryRestingHR([]stackInput{old, recent}, at, at)
	if r == nil || r.ID != "recent" || conflict {
		t.Fatal("latest effective explicit RHR was not used")
	}
	revocation := stackInput{ID: "revocation", Known: at, Revokes: "recent"}
	r, conflict = recoveryRestingHR([]stackInput{old, recent, revocation}, at, at)
	if r == nil || r.ID != "old" || conflict {
		t.Fatal("revoked RHR was still used")
	}
	tie := makeRow("tie", 1, 55)
	_, conflict = recoveryRestingHR([]stackInput{recent, tie}, at, at)
	if !conflict {
		t.Fatal("conflicting effective references were silently selected")
	}
	future := makeRow("future", -1, 40)
	r, conflict = recoveryRestingHR([]stackInput{old, future}, at, at)
	if r == nil || r.ID != "old" || conflict {
		t.Fatal("future effective input leaked into the fallback")
	}
}

func TestRecoveryTypedReferenceV3ClampsFutureEffectiveFromAndValidatesMeasuredAt(t *testing.T) {
	// User saves a manual resting HR without measuredAt when their device clock
	// is slightly ahead of server clock across midnight (effectiveFrom > created_at).
	known := time.Date(2026, 11, 10, 23, 59, 55, 0, time.UTC)
	effectiveFrom := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 11, 11, 23, 59, 59, 0, time.UTC)
	captured := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	payload, err := json.Marshal(hrref.Patch{
		RestingHR: &hrref.RestSetting{
			Mode: "manual",
			ManualValue: &hrref.Setting{
				Value:  52,
				Basis:  "user_setting",
				Method: "user_entered",
				Unit:   "bpm",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row := stackInput{
		ID:      "rhr-v3-midnight",
		Kind:    "hr_reference",
		Schema:  hrref.InputSchemaV3,
		Hash:    "synthetic-v3-hash",
		Order:   1,
		From:    effectiveFrom,
		Known:   known,
		Payload: payload,
	}

	got, conflict := recoveryRestingHR([]stackInput{row}, at, captured)
	if conflict || got == nil {
		t.Fatalf("expected valid TypedRHR for future-relative effectiveFrom, got=%+v conflict=%v", got, conflict)
	}
	if got.MeasuredAt != known.UnixMicro() || got.KnownAt != known.UnixMicro() {
		t.Fatalf("expected MeasuredAt clamped to KnownAt (%d), got MeasuredAt=%d KnownAt=%d",
			known.UnixMicro(), got.MeasuredAt, got.KnownAt)
	}

	// Verify recovery.CalculateV4 accepts the resolved TypedRHR without ErrInvalid.
	cfg := rc.DefaultV4Config("UTC")
	today := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	days := make([]rc.Day, 0, rc.HistoryDaysV4+1)
	for i := -rc.HistoryDaysV4; i <= 0; i++ {
		d := today.AddDate(0, 0, i)
		days = append(days, rc.Day{
			Date:         d.Format(time.DateOnly),
			Start:        d.UnixMicro(),
			End:          d.AddDate(0, 0, 1).UnixMicro(),
			ClockBuckets: [4]int64{d.UnixMicro(), d.Add(6 * time.Hour).UnixMicro(), d.Add(12 * time.Hour).UnixMicro(), d.Add(18 * time.Hour).UnixMicro()},
		})
	}
	v4In := rc.V4Input{
		V2Input: rc.V2Input{
			Input: rc.Input{
				Config:       cfg,
				Dataset:      "synthetic-dataset",
				DatasetEpoch: "synthetic-epoch",
				Collector:    "synthetic-collector",
				Assignment:   "synthetic-assignment",
				Generation:   1,
				AsOf:         at.UnixMicro(),
				CapturedAt:   captured.UnixMicro(),
				View:         "revised",
				Days:         days,
			},
		},
		RestingHR:         got,
		ReferenceConflict: conflict,
	}
	res, err := rc.CalculateV4(v4In)
	if err != nil {
		t.Fatalf("CalculateV4 rejected clamped v3 TypedRHR: %v", err)
	}
	rhr := res.Components["rhr"]
	if rhr.InputBasis != "user_entered" || rhr.Used == nil || *rhr.Used != 52 {
		t.Fatalf("expected user_entered RHR 52, got %+v", rhr)
	}

	// Normal same-day user setting (effectiveFrom <= created_at) preserves effectiveFrom.
	normalRow := row
	normalRow.ID = "rhr-v3-normal"
	normalRow.From = time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	normalRow.Known = time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
	got, conflict = recoveryRestingHR([]stackInput{normalRow}, at, captured)
	if conflict || got == nil || got.MeasuredAt != normalRow.From.UnixMicro() {
		t.Fatalf("expected MeasuredAt=effectiveFrom for normal v3 row, got=%+v conflict=%v", got, conflict)
	}

	// Explicit measuredAt after server created_at must be ignored instead of failing CalculateV4.
	futureMeasured := known.Add(time.Minute)
	measuredPayload, _ := json.Marshal(hrref.Patch{
		RestingHR: &hrref.RestSetting{
			Mode: "manual",
			ManualValue: &hrref.Setting{
				Value:      54,
				Basis:      "measured",
				Method:     "clinical",
				MeasuredAt: &futureMeasured,
				Unit:       "bpm",
			},
		},
	})
	skewedRow := row
	skewedRow.ID = "rhr-v3-skewed-measured"
	skewedRow.From = known.Add(-time.Hour)
	skewedRow.Payload = measuredPayload
	got, conflict = recoveryRestingHR([]stackInput{skewedRow}, at, captured)
	if conflict || got != nil {
		t.Fatalf("expected nil when explicit measuredAt > known, got=%+v conflict=%v", got, conflict)
	}
}

func TestRecoveryV4PublishedArtifactProjectsAndExpires(t *testing.T) {
	at := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	h, _ := modelmanifest.CurrentHash()
	release, ok := modelrelease.Lookup(modelmanifest.StackID(), h, "UTC")
	if !ok {
		t.Fatal("release missing")
	}
	score := 67.
	r := rc.V4Result{V2Result: rc.V2Result{Result: rc.Result{Dataset: "synthetic", Generation: 1, AsOf: at.UnixMicro(), Schema: rc.SchemaV4, ModelVersion: rc.ModelV4, Timezone: "UTC", ConfigHash: release.RecoveryConfig.Hash(), Score: &score, Status: "available", Quality: "estimated"}}, Mode: "estimated", ValidBefore: at.Add(12 * time.Hour).UnixMicro(), Components: map[string]rc.V3Component{"hrv": {State: "default_baseline", InputBasis: "default_baseline"}}}
	b, _ := json.Marshal(r)
	a := publishedModelArtifact{Payload: jsonbRoundTrip(t, b), ContentHash: rc.Hash(r), Schema: rc.SchemaV4, Algorithm: rc.Algorithm, Version: "v4", Generation: 1, ManifestSHA: h, PublishedAt: at}
	var out am.AthleteModelSnapshot
	projectOptimizedArtifacts(&out, map[string]publishedModelArtifact{"recovery": a}, "synthetic", "UTC", release, at.Add(time.Hour).UnixMicro())
	if out.PhysiologicalRecovery.Value == nil || out.PhysiologicalRecovery.Value.Score == nil || out.PhysiologicalRecovery.Envelope.Mode != "estimated" || out.PhysiologicalRecovery.Value.Components["hrv"].InputBasis != "default_baseline" {
		t.Fatal("new recovery payload failed validation or projection")
	}
	projectOptimizedArtifacts(&out, map[string]publishedModelArtifact{"recovery": a}, "synthetic", "UTC", release, r.ValidBefore)
	if out.PhysiologicalRecovery.Value.Score != nil || out.PhysiologicalRecovery.Envelope.Freshness != "expired" {
		t.Fatal("previous-day estimate did not expire")
	}
}

func TestRecoverySourceContextIncomplete(t *testing.T) {
	if recoverySourceContextIncomplete(syncing.HealthKitSource{
		BundleID:               "com.apple.health.00000000-0000-4000-8000-000000000001",
		Version:                "11.4",
		ProductType:            "Watch7,5",
		OperatingSystemVersion: "11.4.0",
	}) {
		t.Fatal("Apple Watch sample with productType must have complete source context even when device is nil")
	}
	if recoverySourceContextIncomplete(syncing.HealthKitSource{
		BundleID:               "com.apple.health.00000000-0000-4000-8000-000000000001",
		Version:                "11.4",
		OperatingSystemVersion: "11.4.0",
		Device:                 &syncing.HealthKitDevice{Model: "Watch"},
	}) {
		t.Fatal("sample with device.model must have complete source context")
	}
	for _, tc := range []syncing.HealthKitSource{
		{BundleID: "com.apple.health", Version: "11.4", OperatingSystemVersion: "11.4.0"},
		{BundleID: "com.apple.health", ProductType: "Watch7,5", OperatingSystemVersion: "11.4.0"},
		{BundleID: "com.apple.health", Version: "11.4", ProductType: "Watch7,5"},
	} {
		if !recoverySourceContextIncomplete(tc) {
			t.Fatalf("missing version/os/hardware must mark context incomplete: %+v", tc)
		}
	}
}
