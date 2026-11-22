// Command rai-fit-export converts running activities recorded as FIT files
// (for example a Garmin or COROS data export) into a running-fitness
// backtest export, so rai-backtest can replay another device's history
// under candidate policies. Features come from the production
// workoutfeatures extraction; nothing is written but the export file.
//
// The export holds one person's health-derived features: keep it on the
// local machine; never commit, upload or paste it. Standard output carries
// counts only.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"rai/server/internal/fitimport"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/storage/postgres"
	wf "rai/server/internal/workoutfeatures"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "rai-fit-export:", err)
		os.Exit(1)
	}
}

const usage = `usage: rai-fit-export -out EXPORT.json (-reference EXPORT.json | -max-hr BPM -rest-hr BPM) [-timezone ZONE] DIR|FILE.fit ...`

// maxFileBytes bounds one FIT file read (activity files are a few MB).
const maxFileBytes = 64 << 20

type options struct {
	out, reference, timezone string
	maxHR, restHR            float64
}

func run(args []string, stdout io.Writer) error {
	var o options
	flags := flag.NewFlagSet("rai-fit-export", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.out, "out", "", "")
	flags.StringVar(&o.reference, "reference", "", "")
	flags.StringVar(&o.timezone, "timezone", "", "")
	flags.Float64Var(&o.maxHR, "max-hr", 0, "")
	flags.Float64Var(&o.restHR, "rest-hr", 0, "")
	if err := flags.Parse(args); err != nil || o.out == "" || flags.NArg() == 0 {
		return errors.New(usage)
	}
	ref, zone, err := reference(o)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return fmt.Errorf("unknown timezone %q", zone)
	}
	paths, err := fitFiles(flags.Args())
	if err != nil {
		return err
	}
	activities, skipped := decodeAll(paths)
	exp := postgres.RunFitnessExport{Schema: postgres.RunFitnessExportSchema, DatasetID: "fit-import", StackID: "fit-import", Timezone: zone,
		CapturedAt: time.Now().UnixMicro(), FeaturePolicy: wf.RunFitnessPolicy(), PolicyHash: rf.ConfigHash(),
		Workouts: []postgres.RunFitnessExportWorkout{}, Excluded: skipped}
	for _, x := range activities {
		s, ok := fitimport.Snapshot(x.id, x.activity)
		if !ok {
			exp.Excluded["too_few_samples"]++
			continue
		}
		f, err := wf.Compute(context.Background(), s)
		if err != nil || f.RunFitness == nil {
			exp.Excluded["features_unavailable"]++
			continue
		}
		r := ref
		exp.Workouts = append(exp.Workouts, postgres.RunFitnessExportWorkout{ID: x.id, Day: time.UnixMicro(s.Start).In(loc).Format(time.DateOnly),
			Start: s.Start, End: s.End, KnownAt: s.End, SourceEpoch: s.Provenance[0].Epoch, Features: f.RunFitness, Reference: &r})
		exp.LatestSource = s.Provenance[0].Epoch
	}
	if len(exp.Workouts) == 0 {
		return errors.New("no running activity could be converted")
	}
	exp.From, exp.Through = exp.Workouts[0].Day, exp.Workouts[len(exp.Workouts)-1].Day
	b, err := json.Marshal(exp)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(o.out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("export file must not exist yet: %w", err)
	}
	if _, err = file.Write(b); err != nil {
		file.Close()
		os.Remove(o.out)
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	devices := map[string]bool{}
	for _, w := range exp.Workouts {
		devices[w.SourceEpoch] = true
	}
	fmt.Fprintf(stdout, "workouts %d (%s..%s, %d devices), files skipped or excluded %v\n", len(exp.Workouts), exp.From, exp.Through, len(devices), exp.Excluded)
	return nil
}

// reference resolves the heart-rate reference applied to every converted
// run and the local-day timezone: the latest reference (and timezone) of a
// cloud export, or explicit values.
func reference(o options) (rf.Reference, string, error) {
	zone := o.timezone
	if o.reference != "" {
		if o.maxHR != 0 || o.restHR != 0 {
			return rf.Reference{}, "", errors.New("use -reference or -max-hr/-rest-hr, not both")
		}
		b, err := os.ReadFile(o.reference)
		if err != nil {
			return rf.Reference{}, "", errors.New("reference export unreadable")
		}
		var e postgres.RunFitnessExport
		if err := json.Unmarshal(b, &e); err != nil || e.Schema != postgres.RunFitnessExportSchema {
			return rf.Reference{}, "", errors.New("reference is not a running-fitness backtest export")
		}
		for i := len(e.Workouts) - 1; i >= 0; i-- {
			if r := e.Workouts[i].Reference; r != nil {
				if zone == "" {
					zone = e.Timezone
				}
				return *r, zone, nil
			}
		}
		return rf.Reference{}, "", errors.New("reference export has no heart-rate reference")
	}
	if !(o.maxHR > o.restHR && o.restHR >= 25 && o.maxHR <= 240) {
		return rf.Reference{}, "", errors.New("need -reference, or -max-hr above -rest-hr (25..240 bpm)")
	}
	if zone == "" {
		return rf.Reference{}, "", errors.New("-timezone is required without -reference")
	}
	r := rf.Reference{MaxHR: o.maxHR, RestHR: o.restHR, MaxBasis: "measured", RestBasis: "user"}
	r.Hash = rf.Hash([]float64{r.MaxHR, r.RestHR})
	return r, zone, nil
}

// fitFiles lists .fit files under the arguments (directories recursively),
// sorted for a reproducible export.
func fitFiles(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s", a)
		}
		if !info.IsDir() {
			out = append(out, a)
			continue
		}
		err = filepath.WalkDir(a, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && strings.EqualFold(filepath.Ext(p), ".fit") {
				out = append(out, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

type decoded struct {
	id       string
	activity fitimport.Activity
}

// decodeAll decodes every file, keeps running activities and drops copies
// of one run (the copy with more samples wins), in start order.
func decodeAll(paths []string) ([]decoded, map[string]int) {
	skipped := map[string]int{}
	var all []decoded
	for _, p := range paths {
		b, err := readBounded(p)
		if err != nil {
			skipped["unreadable"]++
			continue
		}
		a, err := fitimport.Decode(b)
		switch {
		case errors.Is(err, fitimport.ErrNotActivity):
			skipped["not_running_activity"]++
			continue
		case err != nil:
			skipped["malformed"]++
			continue
		}
		all = append(all, decoded{id: filepath.Base(p), activity: a})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].activity.Start < all[j].activity.Start })
	var out []decoded
	for _, x := range all {
		if n := len(out); n > 0 && fitimport.SameRun(out[n-1].activity, x.activity) {
			skipped["duplicate"]++
			if len(x.activity.Records) > len(out[n-1].activity.Records) {
				out[n-1] = x
			}
			continue
		}
		out = append(out, x)
	}
	return out, skipped
}

func readBounded(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err == nil && len(b) > maxFileBytes {
		err = errors.New("file too large")
	}
	return b, err
}
