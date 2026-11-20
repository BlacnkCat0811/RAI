//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"rai/server/internal/syncing"
)

func TestVO2SyncPreservesExtensionsAndIgnoresLegacyDeletes(t *testing.T) {
	f := setup(t)
	api, _, _ := runtimeRoles(t, f)
	ctx := context.Background()
	template, err := os.ReadFile("../../../contracts/fixtures/vo2max-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var batch syncing.VO2Batch
	if err := json.Unmarshal(template, &batch); err != nil {
		t.Fatal(err)
	}
	batch.DatasetID, batch.DatasetEpoch, batch.CollectorEpoch = f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch
	sample := batch.Facts[0].UUID
	post := func(raw []byte) []byte {
		t.Helper()
		lease, err := api.AcquireUpload(ctx, f.p)
		if err != nil {
			t.Fatal(err)
		}
		defer api.ReleaseUpload(ctx, f.p, lease)
		receipt, err := api.CommitVO2(ctx, f.p, raw, lease)
		if err != nil {
			t.Fatal(err)
		}
		var stored []byte
		if err := f.s.Pool.QueryRow(ctx, `SELECT raw_request FROM sync_batches WHERE dataset_id=$1 AND batch_id=$2`,
			f.p.DatasetID, batch.BatchID).Scan(&stored); err != nil || !bytes.Equal(stored, raw) {
			t.Fatalf("request bytes were changed: %v", err)
		}
		return receipt
	}
	raw, err := json.MarshalIndent(batch, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"metadata": {`), []byte(`"metadata": {"future":{"opaque":"\u0000"},`), 1)
	receipt := post(raw)
	if !bytes.Equal(receipt, post(raw)) {
		t.Fatal("replay changed the response")
	}

	previous := batch.BatchID
	batch.BatchID, batch.PreviousBatchID, batch.ClientSeq = syncing.NewID(), &previous, 2
	batch.DeletedUUIDs, batch.Facts = []string{sample}, []syncing.VO2Fact{}
	raw, err = json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	post(raw)
	var live, extensionProjected, deleted bool
	if err := f.s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM health_samples WHERE dataset_id=$1 AND sample_uuid=$2),
		EXISTS (SELECT 1 FROM health_samples WHERE dataset_id=$1 AND sample_uuid=$2
		  AND metadata->'RAI:vo2maxFactV1'->'typedMetadata' ? 'future'),
		EXISTS (SELECT 1 FROM entity_tombstones WHERE dataset_id=$1 AND sample_uuid=$2)`,
		f.p.DatasetID, sample).Scan(&live, &extensionProjected, &deleted); err != nil || !live || extensionProjected || deleted {
		t.Fatalf("VO2 fact state: live=%t extended=%t deleted=%t err=%v", live, extensionProjected, deleted, err)
	}
}
