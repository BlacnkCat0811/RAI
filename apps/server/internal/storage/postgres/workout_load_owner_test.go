package postgres

import (
	"testing"
	"time"
)

func TestOwnsWorkoutLoadWritesEachWorkoutOnce(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 11, 19, 0, 0, 0, 0, loc)
	captured := today.Add(9 * time.Hour)
	recent := today.AddDate(0, 0, -30).Add(7 * time.Hour).UnixMicro()
	old := today.AddDate(0, 0, -250).Add(7 * time.Hour).UnixMicro()
	oldDay := today.AddDate(0, 0, -250)
	if !ownsWorkoutLoad(today, captured, recent) || !ownsWorkoutLoad(today, captured, old) {
		t.Fatal("today's release must own every Workout of its window")
	}
	owners := 0
	for d := today.AddDate(0, 0, -365); d.Before(today); d = d.AddDate(0, 0, 1) {
		if ownsWorkoutLoad(d, captured, recent) {
			t.Fatalf("historical release %s wrote a Workout inside today's window", d.Format(time.DateOnly))
		}
		if ownsWorkoutLoad(d, captured, old) {
			owners++
			if !d.Equal(oldDay) {
				t.Fatalf("Workout owned by %s, not its own day", d.Format(time.DateOnly))
			}
		}
	}
	if owners != 1 {
		t.Fatalf("old Workout owned by %d historical releases", owners)
	}
	// A late-evening run belongs to its local day, not its UTC day.
	evening := time.Date(2026, 3, 1, 23, 30, 0, 0, loc)
	if !ownsWorkoutLoad(time.Date(2026, 3, 1, 0, 0, 0, 0, loc), captured, evening.UnixMicro()) {
		t.Fatal("local day ownership")
	}
}

func TestUnanalyzedStatusOutsideRecomputedHistory(t *testing.T) {
	now := time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)
	if got := unanalyzedStatus(now.AddDate(0, 0, -30), now); got != "pending" {
		t.Fatalf("recent Workout: %s", got)
	}
	if got := unanalyzedStatus(now.AddDate(0, 0, -historyBackfillDays), now); got != "pending" {
		t.Fatalf("boundary Workout: %s", got)
	}
	if got := unanalyzedStatus(now.AddDate(-2, 0, 0), now); got != analysisOutsideWindow {
		t.Fatalf("old Workout: %s", got)
	}
}
