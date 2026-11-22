package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rf "rai/server/internal/runfitness"
	"rai/server/internal/storage/postgres"
)

// syntheticFIT is a minimal 20-minute synthetic running activity (file_id,
// session and 1 Hz records); no real recording is involved.
func syntheticFIT(startFIT uint32, hr byte) []byte {
	le := binary.LittleEndian
	var d []byte
	def := func(lt byte, global uint16, fields [][3]byte) {
		d = append(d, 0x40|lt, 0, 0)
		d = le.AppendUint16(d, global)
		d = append(d, byte(len(fields)))
		for _, f := range fields {
			d = append(d, f[0], f[1], f[2])
		}
	}
	def(0, 0, [][3]byte{{0, 1, 0}, {1, 2, 0x84}, {2, 2, 0x84}})
	d = append(d, 0, 4)
	d = le.AppendUint16(d, 294)
	d = le.AppendUint16(d, 804)
	def(1, 20, [][3]byte{{253, 4, 0x86}, {0, 4, 0x85}, {1, 4, 0x85}, {3, 1, 2}, {6, 2, 0x84}, {2, 2, 0x84}})
	const seconds = 1200
	for s := uint32(0); s <= seconds; s++ {
		lon := float64(s) * 3 / 6371008.8 * 180 / math.Pi
		d = append(d, 1)
		d = le.AppendUint32(d, startFIT+s)
		d = le.AppendUint32(d, 0)
		d = le.AppendUint32(d, uint32(int32(lon/180*(1<<31))))
		d = append(d, hr)
		d = le.AppendUint16(d, 3000)
		d = le.AppendUint16(d, (30+500)*5)
	}
	def(2, 18, [][3]byte{{2, 4, 0x86}, {5, 1, 0}, {7, 4, 0x86}, {8, 4, 0x86}, {9, 4, 0x86}})
	d = append(d, 2)
	d = le.AppendUint32(d, startFIT)
	d = append(d, 1)
	d = le.AppendUint32(d, seconds*1000)
	d = le.AppendUint32(d, seconds*1000)
	d = le.AppendUint32(d, seconds*300)
	h := []byte{12, 0x20, 0, 0, 0, 0, 0, 0, '.', 'F', 'I', 'T'}
	le.PutUint32(h[4:8], uint32(len(d)))
	return append(append(h, d...), 0, 0)
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readExport(t *testing.T, path string) postgres.RunFitnessExport {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var e postgres.RunFitnessExport
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestConvertsDeduplicatesAndNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "export")
	write(t, filepath.Join(in, "a", "run.fit"), syntheticFIT(1100000000, 150))
	write(t, filepath.Join(in, "b", "copy.FIT"), syntheticFIT(1100000030, 150))
	write(t, filepath.Join(in, "later.fit"), syntheticFIT(1100090000, 152))
	write(t, filepath.Join(in, "junk.fit"), []byte("not a fit file at all"))
	write(t, filepath.Join(in, "notes.txt"), []byte("ignored"))
	out := filepath.Join(dir, "fit-export.json")
	var stdout bytes.Buffer
	args := []string{"-out", out, "-max-hr", "190", "-rest-hr", "50", "-timezone", "Asia/Shanghai", in}
	if err := run(args, &stdout); err != nil {
		t.Fatal(err)
	}
	e := readExport(t, out)
	if e.Schema != postgres.RunFitnessExportSchema || e.PolicyHash != rf.ConfigHash() || len(e.Workouts) != 2 || e.Excluded["duplicate"] != 1 || e.Excluded["malformed"] != 1 {
		t.Fatalf("export %d workouts, excluded %v", len(e.Workouts), e.Excluded)
	}
	w := e.Workouts[0]
	if w.Features == nil || len(w.Features.Segments) == 0 || w.Reference == nil || w.Reference.MaxHR != 190 || w.SourceEpoch != e.LatestSource || w.Day != e.From {
		t.Fatalf("workout %+v", w)
	}
	if info, _ := os.Stat(out); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if s := stdout.String(); !strings.Contains(s, "workouts 2") || strings.Contains(s, "150") {
		t.Fatalf("stdout must carry counts only: %q", s)
	}
	if err := run(args, &bytes.Buffer{}); err == nil {
		t.Fatal("an existing export must not be overwritten")
	}
	// The reference export supplies the heart-rate reference and timezone.
	refPath := filepath.Join(dir, "cloud.json")
	ref := postgres.RunFitnessExport{Schema: postgres.RunFitnessExportSchema, Timezone: "UTC",
		Workouts: []postgres.RunFitnessExportWorkout{{ID: "x", Reference: &rf.Reference{MaxHR: 185, RestHR: 48, MaxBasis: "measured", RestBasis: "user", Hash: "h"}}}}
	b, _ := json.Marshal(ref)
	write(t, refPath, b)
	out2 := filepath.Join(dir, "fit-export-2.json")
	if err := run([]string{"-out", out2, "-reference", refPath, filepath.Join(in, "later.fit")}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if e := readExport(t, out2); len(e.Workouts) != 1 || e.Timezone != "UTC" || e.Workouts[0].Reference.MaxHR != 185 {
		t.Fatalf("reference export %+v", e)
	}
}

func TestRejectsBadArguments(t *testing.T) {
	dir := t.TempDir()
	fit := filepath.Join(dir, "run.fit")
	write(t, fit, syntheticFIT(1100000000, 150))
	junk := filepath.Join(dir, "junk.fit")
	write(t, junk, []byte("x"))
	out := filepath.Join(dir, "o.json")
	for _, args := range [][]string{
		{},
		{"-out", out},
		{fit},
		{"-out", out, "-max-hr", "190", "-rest-hr", "50", fit},                              // no timezone
		{"-out", out, "-max-hr", "150", "-rest-hr", "160", "-timezone", "UTC", fit},         // max below rest
		{"-out", out, "-reference", fit, "-max-hr", "190", fit},                             // both
		{"-out", out, "-reference", junk, fit},                                              // not an export
		{"-out", out, "-max-hr", "190", "-rest-hr", "50", "-timezone", "Nowhere/City", fit}, // zone
		{"-out", out, "-max-hr", "190", "-rest-hr", "50", "-timezone", "UTC", junk},         // nothing converts
		{"-out", out, "-max-hr", "190", "-rest-hr", "50", "-timezone", "UTC", filepath.Join(dir, "missing")},
	} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("failed runs must not leave an export")
	}
}
