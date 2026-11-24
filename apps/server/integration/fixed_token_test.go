//go:build integration

package integration

import (
	"context"
	"testing"

	"rai/server/internal/syncing"
)

// The fixed token follows the active dataset across retirements and new
// datasets, prefers real datasets over synthetic ones, and leaves enrolled
// per-device tokens working.
func TestFixedDeviceTokenFollowsActiveDataset(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	const fixed = "synthetic-fixed-token-0123456789-abcdefghijklmnop"
	f.s.SetFixedDeviceToken(fixed)

	p, err := f.s.Authenticate(ctx, fixed)
	if err != nil || p.DatasetID != f.enrollment.DatasetID || p.DeviceID != f.enrollment.DeviceID || !p.CanCollect || p.DatasetRetired {
		t.Fatalf("fixed token on first dataset: %+v %v", p, err)
	}
	if p, err := f.s.Authenticate(ctx, f.enrollment.Token); err != nil || p.DeviceID != f.enrollment.DeviceID {
		t.Fatalf("enrolled token stopped working: %+v %v", p, err)
	}

	// Replace the dataset: retire the first, enroll a second.
	second := struct{ dataset, epoch, service, device, collector string }{
		syncing.NewID(), syncing.NewID(), syncing.NewID(), syncing.NewID(), syncing.NewID(),
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.s.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE datasets SET retired_at=now() WHERE id=$1`, f.enrollment.DatasetID)
	exec(`INSERT INTO datasets(id,epoch,service_id) VALUES($1,$2,$3)`, second.dataset, second.epoch, second.service)
	exec(`INSERT INTO devices(dataset_id,id,token_sha256,can_collect) VALUES($1,$2,sha256(gen_random_uuid()::text::bytea),true)`, second.dataset, second.device)
	exec(`INSERT INTO collector_leases(dataset_id,device_id,collector_epoch) VALUES($1,$2,$3)`, second.dataset, second.device, second.collector)

	p, err = f.s.Authenticate(ctx, fixed)
	if err != nil || p.DatasetID != second.dataset || p.DeviceID != second.device || p.DatasetRetired {
		t.Fatalf("fixed token did not follow the new dataset: %+v %v", p, err)
	}
	m, err := f.s.Metadata(ctx, p)
	if err != nil || m.DatasetStatus != "active" || m.CollectorEpoch != second.collector || m.DatasetEpoch != second.epoch {
		t.Fatalf("handshake metadata for fixed token: %+v %v", m, err)
	}

	// A newer synthetic dataset does not take the token from the real one.
	synthetic := syncing.NewID()
	syntheticDevice := syncing.NewID()
	exec(`INSERT INTO datasets(id,epoch,service_id,synthetic_test) VALUES($1,$2,$3,true)`, synthetic, syncing.NewID(), syncing.NewID())
	exec(`INSERT INTO devices(dataset_id,id,token_sha256,can_collect) VALUES($1,$2,sha256(gen_random_uuid()::text::bytea),true)`, synthetic, syntheticDevice)
	exec(`INSERT INTO collector_leases(dataset_id,device_id,collector_epoch) VALUES($1,$2,$3)`, synthetic, syntheticDevice, syncing.NewID())
	if p, err = f.s.Authenticate(ctx, fixed); err != nil || p.DatasetID != second.dataset {
		t.Fatalf("synthetic dataset took the fixed token: %+v %v", p, err)
	}

	exec(`UPDATE datasets SET retired_at=now() WHERE retired_at IS NULL`)
	_, err = f.s.Authenticate(ctx, fixed)
	requireCode(t, err, "no_active_dataset")

	f.s.SetFixedDeviceToken("")
	_, err = f.s.Authenticate(ctx, fixed)
	requireCode(t, err, "unauthorized")
}
