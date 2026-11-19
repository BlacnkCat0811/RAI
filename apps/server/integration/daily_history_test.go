//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	rc "rai/server/internal/recovery"
	"rai/server/internal/syncing"
	tl "rai/server/internal/trainingload"
)

// A resting-HR history stream fills the window behind the forward stream's
// 90-day bootstrap: a run 150 days back has no resting baseline (and no load)
// until the history page commits, then the next release computes its load.
// The history stream is a separate, immutable, ordered stream whose window is
// bound to its identity; it never becomes the coverage of the forward stream.
func TestDailyRestingHRHistoryStreamGivesOldRunsALoad(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	recent, old := syncing.NewID(), syncing.NewID()
	forward := make([]int, 0, 85)
	for age := 1; age <= 85; age++ {
		forward = append(forward, age)
	}
	today, artifact := runStackDay(t, f, []stackDayRun{
		{id: recent, day: -3, version: "11.0", hr: steadyHR},
		{id: old, day: -150, version: "11.0", hr: steadyHR},
	}, stackDayOptions{maxOnly: true, dailyRHRAges: forward, seed: func(today time.Time) {
		// HRmax known long before the old run, so only resting HR is missing.
		measured := today.AddDate(0, 0, -300).Format(time.RFC3339)
		if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: syncing.NewID(), Kind: "hr_reference", SubjectKey: "athlete",
			EffectiveFrom: measured, Provenance: "synthetic integration reference",
			Payload: modelinput.Payload{"maxHR": 190.0, "measuredAt": measured, "method": "user_entered", "unit": "bpm"}}); err != nil {
			t.Fatal(err)
		}
	}})
	stack := modelmanifest.StackID()
	load := func(id string) tl.Result {
		t.Helper()
		var b []byte
		if err := f.s.Pool.QueryRow(ctx, `SELECT load FROM model_workout_results WHERE dataset_id=$1 AND stack_id=$2 AND workout_uuid=$3`, f.p.DatasetID, stack, id).Scan(&b); err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		var r tl.Result
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if load(recent).Load == nil {
		t.Fatal("recent run lost its forward-stream baseline")
	}
	if r := load(old); r.Load != nil || !slices.Contains(r.ReasonCodes, "rhr_observations_insufficient") || slices.Contains(r.ReasonCodes, "hrmax_missing") {
		t.Fatalf("old run before resting-HR history: load=%v reasons=%v", r.Load, r.ReasonCodes)
	}
	var recoveryBefore rc.V4Result
	artifact("physiological_recovery", &recoveryBefore)
	coverageBefore, err := f.s.DailyCoverage(ctx, f.p)
	if err != nil {
		t.Fatal(err)
	}

	// The App's history window: 400 days back up to the forward stream's
	// bootstrap (runStackDay starts it 90 days before now).
	now := time.Now()
	end := now.AddDate(0, 0, -90).UnixMicro()
	// The flow was created 31 days before its first successful query.
	start := now.Add(-431 * 24 * time.Hour).UnixMicro()
	stream := syncing.NewID()
	page := func(seq int64, prev *string, end int64, ages []int) syncing.DailyBatch {
		b := syncing.DailyBatch{Version: 1, DatasetID: f.enrollment.DatasetID, DatasetEpoch: f.enrollment.DatasetEpoch, CollectorEpoch: f.enrollment.CollectorEpoch,
			StreamID: stream, BatchID: syncing.NewID(), ClientSeq: seq, PreviousBatchID: prev, SampleType: syncing.DailyRHR,
			BootstrapStartUs: start, QueryEndUs: &end, ObservedAtUs: now.UnixMicro(), Facts: []syncing.DailyFact{}, DeletedUUIDs: []string{}}
		for _, age := range ages {
			at := today.AddDate(0, 0, -age).Add(6 * time.Hour).UnixMicro()
			b.Facts = append(b.Facts, syncing.DailyFact{UUID: syncing.NewID(), StartUs: at, EndUs: at,
				Quantity: &syncing.Quantity{Value: 50, Unit: "count/min"}, Source: syncing.HealthKitSource{BundleID: "com.apple.health", ProductType: "Watch7,1", Version: "11.0"}})
		}
		b.QueryFingerprint = b.Fingerprint()
		return b
	}
	marshal := func(b syncing.DailyBatch) []byte {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	ages := []int{}
	for age := 95; age <= 240; age++ {
		ages = append(ages, age)
	}
	first := page(1, nil, end, ages)
	first.HasMore = true
	raw := marshal(first)
	receipt, _, err := commitDaily(t, f, raw)
	if err != nil {
		t.Fatal(err)
	}
	var r syncing.DailyReceipt
	if err = json.Unmarshal(receipt, &r); err != nil || r.IngestStatus != "committed" || r.Counts.Inserted != len(ages) {
		t.Fatalf("history receipt %s: %v", receipt, err)
	}
	if again, _, err := commitDaily(t, f, raw); err != nil || !bytes.Equal(again, receipt) {
		t.Fatalf("replay changed the receipt: %v", err)
	}
	// The window is part of the stream identity.
	moved := page(2, &first.BatchID, end-24*3600*1_000_000, nil)
	if _, _, err = commitDaily(t, f, marshal(moved)); err == nil {
		t.Fatal("history page with a moved window accepted")
	}
	requireCode(t, err, "stream_identity_conflict")
	last := page(2, &first.BatchID, end, nil)
	if _, _, err = commitDaily(t, f, marshal(last)); err != nil {
		t.Fatal(err)
	}
	var stored *int64
	if err = f.s.Pool.QueryRow(ctx, `SELECT query_end_us FROM daily_health_coverage WHERE dataset_id=$1 AND stream_id=$2`, f.p.DatasetID, stream).Scan(&stored); err != nil || stored == nil || *stored != end {
		t.Fatalf("history window not stored: %v %v", stored, err)
	}
	// HRV history streams are refused.
	hrv := page(1, nil, end, nil)
	hrv.StreamID, hrv.SampleType = syncing.NewID(), syncing.DailyHRV
	hrv.QueryFingerprint = hrv.Fingerprint()
	if _, _, err = commitDaily(t, f, marshal(hrv)); err == nil {
		t.Fatal("HRV history stream accepted")
	}
	requireCode(t, err, "unsupported_type")

	// Coverage stays the forward stream's.
	coverageAfter, err := f.s.DailyCoverage(ctx, f.p)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range coverageAfter {
		if c.SampleType == syncing.DailyRHR && (c.SampleCount != coverageBefore[i].SampleCount || c.BootstrapComplete != coverageBefore[i].BootstrapComplete || !c.QueryCompleted) {
			t.Fatalf("history stream replaced forward coverage: before %+v after %+v", coverageBefore[i], c)
		}
	}

	if processStackJobs(t, f) == 0 {
		t.Fatal("resting-HR history did not trigger a new release")
	}
	got := load(old)
	if got.Load == nil || *got.Load <= 0 {
		t.Fatalf("old run still has no load after resting-HR history: load=%v reasons=%v", got.Load, got.ReasonCodes)
	}
	if load(recent).Load == nil {
		t.Fatal("recent run lost its load")
	}
	var recoveryAfter rc.V4Result
	artifact("physiological_recovery", &recoveryAfter)
	if recoveryAfter.Mode != recoveryBefore.Mode || recoveryAfter.Components["rhr"].InputBasis != recoveryBefore.Components["rhr"].InputBasis {
		t.Fatalf("history stream changed recovery coverage: mode %s -> %s, rhr basis %s -> %s", recoveryBefore.Mode, recoveryAfter.Mode,
			recoveryBefore.Components["rhr"].InputBasis, recoveryAfter.Components["rhr"].InputBasis)
	}
}
