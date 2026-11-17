//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	"rai/server/internal/modelmanifest"
)

func TestAthleteReadFailureDiagnostics(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	runStackDay(t, f, nil, stackDayOptions{})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	api, _, _ := runtimeRoles(t, f)
	blocker, err := f.s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, `LOCK TABLE analysis_artifacts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	_, err = api.ReadAthleteProduct(ctx, f.p, time.Now())
	var detail *am.ReadError
	if !errors.As(err, &detail) || detail.Step != "published_artifacts" || detail.SQLState != "55P03" || detail.DurationMS < 400 {
		t.Fatalf("missing lock-timeout diagnostics: %v", err)
	}
	if err = blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = api.ReadAthleteProduct(ctx, f.p, time.Now()); err != nil {
		t.Fatal(err)
	}
}
