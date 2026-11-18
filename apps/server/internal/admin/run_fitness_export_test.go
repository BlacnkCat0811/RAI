package admin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The export never overwrites a file and never reaches the database when its
// arguments are incomplete.
func TestRunFitnessExportCommandRefusesOverwriteAndBadFlags(t *testing.T) {
	ctx := context.Background()
	existing := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--dataset", "d", "--from", "2026-01-01", "--through", "2026-02-01", "--out", existing}
	if err := RunFitnessExportCommand(ctx, "postgres://invalid", args, &bytes.Buffer{}); err == nil {
		t.Fatal("existing export file accepted")
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep" {
		t.Fatal("existing file modified")
	}
	missing := filepath.Join(t.TempDir(), "new.json")
	for _, a := range [][]string{{}, {"--dataset", "d", "--out", missing}, {"--dataset", "d", "--from", "x", "--through", "y", "--out", missing, "extra"}} {
		if err := RunFitnessExportCommand(ctx, "postgres://invalid", a, &bytes.Buffer{}); err == nil {
			t.Fatalf("%v accepted", a)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("a refused export left a file behind")
	}
}
