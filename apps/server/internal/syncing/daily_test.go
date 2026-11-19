package syncing

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func dailyWireFixture() DailyBatch {
	return DailyBatch{Version: 1, DatasetID: NewID(), DatasetEpoch: NewID(), CollectorEpoch: NewID(), StreamID: NewID(), BatchID: NewID(), ClientSeq: 1,
		SampleType: DailyHRV, BootstrapStartUs: 1700000000000000, ObservedAtUs: 1700001000000000, HasMore: false,
		Facts: []DailyFact{{UUID: NewID(), StartUs: 1700001000000000, EndUs: 1700001000000000, Quantity: &Quantity{Value: 42, Unit: "ms"}, Source: HealthKitSource{BundleID: "synthetic", Version: "1"}, Metadata: map[string]any{"HKAlgorithmVersion": 2}}}, DeletedUUIDs: []string{}}
}
func TestDailyStrictWireAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		mutate     func(*DailyBatch)
	}{
		{"version", "unsupported_version", func(b *DailyBatch) { b.Version = 3 }},
		{"type", "unsupported_type", func(b *DailyBatch) { b.SampleType = "future" }},
		{"unit", "unsupported_unit", func(b *DailyBatch) { b.Facts[0].Quantity.Unit = "s" }},
		{"category", "invalid_category", func(b *DailyBatch) {
			b.SampleType = DailySleep
			b.Facts[0].Quantity = nil
			v := 99
			b.Facts[0].Category = &v
		}},
		{"metadata", "unsupported_metadata", func(b *DailyBatch) { b.Facts[0].Metadata["future"] = 1 }},
		{"string_number", "invalid_payload", func(b *DailyBatch) { b.Facts[0].Metadata["HKAlgorithmVersion"] = "2" }},
		{"timezone", "invalid_payload", func(b *DailyBatch) { b.Facts[0].Metadata["HKTimeZone"] = "Invalid/Timezone" }},
		{"source", "source_invalid", func(b *DailyBatch) { b.Facts[0].Source.BundleID = "" }},
		{"sync_pair", "invalid_payload", func(b *DailyBatch) { b.Facts[0].Metadata["HKMetadataKeySyncVersion"] = 2 }},
		{"limit", "batch_too_large", func(b *DailyBatch) {
			for i := 0; i < MaxDailyChanges; i++ {
				b.DeletedUUIDs = append(b.DeletedUUIDs, NewID())
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := dailyWireFixture()
			tc.mutate(&b)
			b.QueryFingerprint = DailyFingerprint(b.SampleType, b.BootstrapStartUs)
			raw, _ := json.Marshal(b)
			_, err := DecodeDailyBatch(raw)
			var e *Error
			if !errors.As(err, &e) || e.Code != tc.code {
				t.Fatalf("code=%v expected=%s", err, tc.code)
			}
		})
	}
	b := dailyWireFixture()
	b.QueryFingerprint = DailyFingerprint(b.SampleType, b.BootstrapStartUs)
	raw, _ := json.Marshal(b)
	if _, err := DecodeDailyBatch(raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"hasMore":false`, `"hasMore":false,"hasMore":true`, 1),
		strings.Replace(string(raw), `"hasMore":false`, `"hasMore":null`, 1),
		strings.Replace(string(raw), `"hasMore":false`, `"HasMore":false`, 1),
		strings.Replace(string(raw), `"startUs":1700001000000000,`, "", 1),
		strings.Replace(string(raw), `"source":{`, `"source":{"permissionGranted":true,`, 1),
	} {
		if _, err := DecodeDailyBatch([]byte(bad)); err == nil {
			t.Fatal("invalid shape accepted")
		}
	}
}

// A history stream reads one fixed older window of resting HR. Its first page
// spans up to 430 days regardless of first-page discovery time. The fingerprint
// binds the window, and no fact starts after the window end.
func TestDailyHistoryStreamWindow(t *testing.T) {
	const day = int64(24 * 3600 * 1_000_000)
	observed := int64(1790000000000000)
	history := func() DailyBatch {
		b := dailyWireFixture()
		b.SampleType = DailyRHR
		b.BootstrapStartUs = observed - 400*day
		end := observed - 90*day
		b.QueryEndUs = &end
		b.ObservedAtUs = observed
		b.Facts[0].Quantity = &Quantity{Value: 52, Unit: "count/min"}
		b.Facts[0].StartUs, b.Facts[0].EndUs = observed-200*day, observed-200*day
		b.QueryFingerprint = b.Fingerprint()
		return b
	}
	decode := func(b DailyBatch) error {
		raw, _ := json.Marshal(b)
		_, err := DecodeDailyBatch(raw)
		return err
	}
	if err := decode(history()); err != nil {
		t.Fatalf("valid history page: %v", err)
	}
	for _, delay := range []int64{30, 31, 365} {
		b := history()
		b.ObservedAtUs += delay * day
		if err := decode(b); err != nil {
			t.Fatalf("first page generated %d days later: %v", delay, err)
		}
	}
	b := history()
	if b.QueryFingerprint == DailyFingerprint(b.SampleType, b.BootstrapStartUs) {
		t.Fatal("history and forward streams share a fingerprint")
	}
	forward := history()
	forward.QueryEndUs = nil
	forward.QueryFingerprint = forward.Fingerprint()
	if err := decode(forward); err == nil {
		t.Fatal("a forward stream looked back 400 days")
	}
	for _, tc := range []struct {
		name, code string
		mutate     func(*DailyBatch)
	}{
		{"hrv", "unsupported_type", func(b *DailyBatch) { b.SampleType = DailyHRV; b.Facts[0].Quantity.Unit = "ms" }},
		{"lookback", "invalid_payload", func(b *DailyBatch) { b.BootstrapStartUs = *b.QueryEndUs - 431*day }},
		{"empty_window", "invalid_payload", func(b *DailyBatch) { *b.QueryEndUs = b.BootstrapStartUs }},
		{"future_end", "invalid_payload", func(b *DailyBatch) { *b.QueryEndUs = observed + 1 }},
		{"fact_after_end", "invalid_payload", func(b *DailyBatch) { b.Facts[0].StartUs, b.Facts[0].EndUs = *b.QueryEndUs+1, *b.QueryEndUs+1 }},
		{"fact_before_start", "invalid_payload", func(b *DailyBatch) {
			b.Facts[0].StartUs, b.Facts[0].EndUs = b.BootstrapStartUs-day, b.BootstrapStartUs-day
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := history()
			tc.mutate(&b)
			b.QueryFingerprint = b.Fingerprint()
			var e *Error
			if err := decode(b); !errors.As(err, &e) || e.Code != tc.code {
				t.Fatalf("code=%v expected=%s", err, tc.code)
			}
		})
	}
	// The fingerprint must name the window, not just the start.
	b = history()
	b.QueryFingerprint = DailyFingerprint(b.SampleType, b.BootstrapStartUs)
	if err := decode(b); err == nil {
		t.Fatal("forward fingerprint accepted on a history page")
	}
	raw, _ := json.Marshal(history())
	if _, err := DecodeDailyBatch([]byte(strings.Replace(string(raw), `"queryEndUs":`+fmt.Sprint(observed-90*day), `"queryEndUs":null`, 1))); err == nil {
		t.Fatal("null queryEndUs accepted")
	}
	// A later page of a history stream keeps the 400-day window.
	b = history()
	prev := NewID()
	b.ClientSeq, b.PreviousBatchID = 2, &prev
	if err := decode(b); err != nil {
		t.Fatal(err)
	}
}
