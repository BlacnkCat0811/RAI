package admin

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"

	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
)

const workoutIngestsUsage = "usage: rai admin workout-ingests requeue --dataset UUID [--code processing_attempts_exhausted|json_decode_timeout] [--confirm]"

// WorkoutIngestsCommand queues Workout snapshots again that the server failed
// to process (never content rejections). Without --confirm it only counts.
// It has no HTTP entry and requires the database owner identity; the output
// is counts only.
func WorkoutIngestsCommand(ctx context.Context, url string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "requeue" {
		return errors.New(workoutIngestsUsage)
	}
	f := flag.NewFlagSet("workout-ingests requeue", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var dataset, code string
	var confirm bool
	f.StringVar(&dataset, "dataset", "", "")
	f.StringVar(&code, "code", syncing.WorkoutIngestAttemptsExhausted, "")
	f.BoolVar(&confirm, "confirm", false, "")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 || !syncing.ValidID(dataset) || !syncing.WorkoutIngestReactivatable(code) {
		return errors.New(workoutIngestsUsage)
	}
	s, err := postgres.Open(ctx, url, 2)
	if err != nil {
		return errors.New("admin connection failed")
	}
	defer s.Pool.Close()
	var owner bool
	if err = s.Pool.QueryRow(ctx, `SELECT r.rolsuper OR pg_has_role(current_user,d.datdba,'MEMBER') FROM pg_roles r JOIN pg_database d ON d.datname=current_database() WHERE r.rolname=current_user`).Scan(&owner); err != nil || !owner {
		return errors.New("admin requires database owner identity")
	}
	result, err := s.RequeueWorkoutIngests(ctx, dataset, code, confirm)
	if err != nil {
		return errors.New("workout ingest requeue failed")
	}
	return json.NewEncoder(out).Encode(result)
}
