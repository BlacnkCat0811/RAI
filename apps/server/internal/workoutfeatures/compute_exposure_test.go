package workoutfeatures

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

// ComputeWithExposure must be byte-identical to the separate public paths it
// replaces in the model stack: ComputeNormalized followed by BuildHRExposure.
func TestComputeWithExposureMatchesSeparatePaths(t *testing.T) {
	variants := map[string]func(*RawWorkoutSnapshot){
		"plain": func(*RawWorkoutSnapshot) {},
		"paused": func(s *RawWorkoutSnapshot) {
			s.DurationUs -= 20e6
			s.Events = []Event{{Type: 1, Start: s.Start + 600e6, End: s.Start + 600e6}, {Type: 2, Start: s.Start + 620e6, End: s.Start + 620e6}}
		},
		"uncertain_pause": func(s *RawWorkoutSnapshot) {
			s.Events = []Event{{Type: 1, Start: s.Start + 600e6, End: s.Start + 600e6}}
		},
		"no_hr": func(s *RawWorkoutSnapshot) {
			kept := s.Quantities[:0]
			for _, q := range s.Quantities {
				if q.Type != HR {
					kept = append(kept, q)
				}
			}
			s.Quantities = kept
		},
		"no_power_steps": func(s *RawWorkoutSnapshot) {
			kept := s.Quantities[:0]
			for _, q := range s.Quantities {
				if q.Type != Power && q.Type != Steps {
					kept = append(kept, q)
				}
			}
			s.Quantities = kept
		},
		"no_route": func(s *RawWorkoutSnapshot) { s.Routes = nil },
		"indoor": func(s *RawWorkoutSnapshot) {
			s.Metadata = json.RawMessage(`{"HKIndoorWorkout":true}`)
		},
		"not_running":       func(s *RawWorkoutSnapshot) { s.ActivityType = 52 },
		"deleted":           func(s *RawWorkoutSnapshot) { s.Fact.State = Deleted },
		"no_parameter":      func(s *RawWorkoutSnapshot) { s.Parameters = nil },
		"whole_elapsed_avg": func(s *RawWorkoutSnapshot) { s.WorkoutSourceEpoch = s.Provenance[0].Epoch },
	}
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			raw := synthetic(45 * 60)
			mutate(&raw)
			n, err := Normalize(raw)
			if err != nil {
				t.Fatal(err)
			}
			wantF, wantErr := ComputeNormalized(context.Background(), n)
			var wantE HRExposure
			if wantErr == nil {
				wantE, wantErr = BuildHRExposure(n)
			}
			gotF, gotE, gotErr := ComputeWithExposure(context.Background(), n)
			if (wantErr == nil) != (gotErr == nil) || wantErr != nil && wantErr.Error() != gotErr.Error() {
				t.Fatalf("error %v, want %v", gotErr, wantErr)
			}
			if wantErr != nil {
				return
			}
			for _, pair := range [][2]any{{gotF, wantF}, {gotE, wantE}} {
				got, _ := json.Marshal(pair[0])
				want, _ := json.Marshal(pair[1])
				if !bytes.Equal(got, want) {
					t.Fatalf("output differs:\n got %s\nwant %s", got, want)
				}
			}
		})
	}
}

// The artifact bytes returned for the cache write are exactly what the
// writer would otherwise serialize, json.Marshal of the features (value or
// pointer), and nil when the Workout is deleted.
func TestComputeArtifactBytesMatchFeatureJSON(t *testing.T) {
	for _, mutate := range []func(*RawWorkoutSnapshot){
		func(*RawWorkoutSnapshot) {},
		func(s *RawWorkoutSnapshot) { s.Routes = nil },
		func(s *RawWorkoutSnapshot) { s.ActivityType = 52 },
	} {
		raw := synthetic(40 * 60)
		mutate(&raw)
		n, err := Normalize(raw)
		if err != nil {
			t.Fatal(err)
		}
		f, artifact, _, err := ComputeWithExposureArtifact(context.Background(), n)
		if err != nil {
			t.Fatal(err)
		}
		byValue, _ := json.Marshal(f)
		byPointer, _ := json.Marshal(&f)
		if !bytes.Equal(artifact, byValue) || !bytes.Equal(artifact, byPointer) {
			t.Fatal("artifact bytes differ from the features' JSON")
		}
	}
	raw := synthetic(600)
	raw.Fact.State = Deleted
	n, _ := Normalize(raw)
	if _, artifact, _, err := ComputeWithExposureArtifact(context.Background(), n); err != nil || artifact != nil {
		t.Fatalf("deleted Workout: artifact %d bytes, err %v", len(artifact), err)
	}
}
