package admin

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"rai/server/internal/modelmanifest"
	"rai/server/internal/storage/postgres"
)

// RunFitnessExportCommand writes the running-fitness inputs of one dataset to
// a new local file for the offline backtest (cmd/rai-backtest). It is an
// explicit, read-only maintenance command: one read-only snapshot, no writes,
// no job. The file contains health-derived features, so it is created with
// mode 0600, never overwrites, and stdout reports only counts.
func RunFitnessExportCommand(ctx context.Context, url string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("export-run-fitness", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataset := fs.String("dataset", "", "")
	from := fs.String("from", "", "")
	through := fs.String("through", "", "")
	stack := fs.String("stack", modelmanifest.StackID(), "")
	file := fs.String("out", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *dataset == "" || *from == "" || *through == "" || *file == "" {
		return errors.New("usage: rai analysis export-run-fitness --dataset ID --from YYYY-MM-DD --through YYYY-MM-DD --out FILE [--stack ID]")
	}
	f, err := os.OpenFile(*file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("export file must not exist and must be creatable")
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(*file)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	s, err := postgres.Open(ctx, url, 2)
	if err != nil {
		return errors.New("export connection failed")
	}
	defer s.Pool.Close()
	export, err := s.ExportRunFitness(ctx, *dataset, *stack, *from, *through, time.Now().UTC())
	if errors.Is(err, postgres.ErrRunFitnessExportDataset) || errors.Is(err, postgres.ErrRunFitnessExportRange) {
		return err
	}
	if err != nil {
		return errors.New("running-fitness export failed")
	}
	enc := json.NewEncoder(f)
	if err = enc.Encode(export); err != nil {
		return errors.New("export file write failed")
	}
	if err = f.Sync(); err != nil {
		return errors.New("export file write failed")
	}
	ok = true
	// Counts only: no identifiers or health values on stdout.
	return json.NewEncoder(out).Encode(map[string]any{"schemaVersion": export.Schema, "stackID": export.StackID, "from": export.From, "through": export.Through,
		"workouts": len(export.Workouts), "excluded": export.Excluded})
}
