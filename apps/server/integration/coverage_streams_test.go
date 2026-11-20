//go:build integration

package integration

import (
	"encoding/json"
	"testing"
	"time"

	"rai/server/internal/syncing"
)

// A reinstalled App loses its outbox but keeps the collector lease, so it
// opens new VO2 and daily streams while the old ones never receive another
// batch. The model inputs must read the most recently synced stream instead
// of treating the pair as ambiguous (which left VO2 and recovery stuck at
// incomplete coverage for good).
func TestModelInputsUseLatestStreamAfterReinstall(t *testing.T) {
	f := setup(t)
	var latestVO2 string
	seed := func(time.Time) {
		for install := 0; install < 2; install++ {
			now := time.Now().Add(time.Duration(install-1) * time.Minute)
			latestVO2 = commitEmptyVO2Stream(t, f, now)
			for _, kind := range []string{syncing.DailyHRV, syncing.DailyRHR, syncing.DailySleep} {
				commitEmptyDailyStream(t, f, kind, now)
			}
		}
	}
	_, artifact := runStackDay(t, f, nil, stackDayOptions{seed: seed})

	var external struct {
		Status   string   `json:"status"`
		Reasons  []string `json:"reasonCodes"`
		Coverage struct {
			Stream   string `json:"streamID"`
			Complete bool   `json:"complete"`
		} `json:"coverage"`
	}
	artifact("vo2max_external_projection", &external)
	if external.Coverage.Stream != latestVO2 || !external.Coverage.Complete || external.Status == "sync_incomplete" {
		t.Fatalf("external VO2 did not use the latest stream %s: %+v", latestVO2, external)
	}

	var recovery struct {
		Reasons  []string `json:"reasonCodes"`
		Coverage []struct {
			Type     string `json:"type"`
			Complete bool   `json:"complete"`
		} `json:"coverage"`
	}
	artifact("physiological_recovery", &recovery)
	seen := map[string]int{}
	for _, c := range recovery.Coverage {
		seen[c.Type]++
		if !c.Complete {
			t.Fatalf("recovery coverage %s incomplete: %+v", c.Type, recovery)
		}
	}
	for _, kind := range []string{syncing.DailyHRV, syncing.DailyRHR, syncing.DailySleep} {
		if seen[kind] != 1 {
			t.Fatalf("recovery coverage for %s: %d entries, want 1: %+v", kind, seen[kind], recovery.Coverage)
		}
	}
	for _, r := range recovery.Reasons {
		if r == "daily_coverage_incomplete" {
			t.Fatalf("recovery still reports incomplete coverage: %v", recovery.Reasons)
		}
	}
}

func commitEmptyVO2Stream(t *testing.T, f *fixture, now time.Time) string {
	t.Helper()
	created := now.UnixMicro()
	start := created - syncing.VO2WindowUs
	b := syncing.VO2Batch{Contract: syncing.VO2Contract, Version: 1, MetadataRegistryVersion: 1,
		DatasetID: f.enrollment.DatasetID, DatasetEpoch: f.enrollment.DatasetEpoch, CollectorEpoch: f.enrollment.CollectorEpoch,
		StreamID: syncing.NewID(), BatchID: syncing.NewID(), ClientSeq: 1, SampleType: syncing.VO2Type,
		FlowCreatedAtUs: created, BootstrapStartUs: start, QueryFingerprint: syncing.VO2Fingerprint(start), QueryCompletedAtUs: created,
		Facts: []syncing.VO2Fact{}, DeletedUUIDs: []string{}}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.s.AcquireUpload(t.Context(), f.p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.s.ReleaseUpload(t.Context(), f.p, lease)
	if _, err := f.s.CommitVO2(t.Context(), f.p, raw, lease); err != nil {
		t.Fatal(err)
	}
	return b.StreamID
}

func commitEmptyDailyStream(t *testing.T, f *fixture, kind string, now time.Time) {
	t.Helper()
	start := now.AddDate(0, 0, -90).UnixMicro()
	b := syncing.DailyBatch{Version: 1, DatasetID: f.enrollment.DatasetID, DatasetEpoch: f.enrollment.DatasetEpoch, CollectorEpoch: f.enrollment.CollectorEpoch,
		StreamID: syncing.NewID(), BatchID: syncing.NewID(), ClientSeq: 1, SampleType: kind,
		QueryFingerprint: syncing.DailyFingerprint(kind, start), BootstrapStartUs: start, ObservedAtUs: now.UnixMicro(),
		Facts: []syncing.DailyFact{}, DeletedUUIDs: []string{}}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := commitDaily(t, f, raw); err != nil {
		t.Fatal(err)
	}
}
