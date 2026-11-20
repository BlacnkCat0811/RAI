package postgres

import (
	"testing"
	"time"
)

func TestRevokedWorkoutEffortDoesNotRestoreOlderConfirmation(t *testing.T) {
	first := time.Unix(10, 0)
	second := first.Add(time.Minute)
	third := second.Add(time.Minute)
	payload := []byte(`{"workoutID":"example","mode":"maximal_time_trial","userConfirmed":true,"segment":{"startOffsetSeconds":900,"durationSeconds":1800,"protocol":"rai.tt30/1"}}`)
	inputs := []stackInput{
		{ID: "earlier", Kind: "workout_effort", From: first, Known: first, Payload: payload},
		{ID: "latest", Kind: "workout_effort", From: second, Known: second, Payload: payload},
		{ID: "undo", Kind: "revocation", From: third, Known: third, Revokes: "latest"},
	}
	if got := stackEfforts(inputs, second); len(got) != 1 || got[0].ID != "latest" {
		t.Fatalf("expected exactly the most recent confirmation, got %+v", got)
	}
	if got := stackEfforts(inputs, third); len(got) != 0 {
		t.Fatalf("revocation restored an earlier confirmation: %+v", got)
	}
}
