package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"rai/server/internal/training"
)

// jsonFields lists the JSON names a Go type writes, flattening embedded structs.
func jsonFields(t reflect.Type) []string {
	out := []string{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if f.Anonymous && tag == "" {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, name)
	}
	return out
}

// schemaProps reads the properties of single-line JSON components of the
// contract (the union of all names given, for oneOf branches).
func schemaProps(t *testing.T, doc []byte, names ...string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, name := range names {
		m := regexp.MustCompile(`(?m)^    ` + name + `: (\{.*\})\s*$`).FindSubmatch(doc)
		if m == nil {
			t.Fatalf("%s is not a single-line JSON component", name)
		}
		var s struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(m[1], &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for k := range s.Properties {
			out[k] = true
		}
	}
	return out
}

// The training schemas reject unknown properties, so every field the server
// writes must be declared there.
func TestOpenAPITrainingSchemasCoverGoFields(t *testing.T) {
	doc, err := os.ReadFile("../../../../contracts/openapi-v2.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		v       any
		schemas []string
		// omit: fields the response leaves out (detail-page metadata keeps
		// the arrays out of the immutable snapshot it returns).
		omit []string
	}{
		{training.Config{}, []string{"TrainingConfigV1", "TrainingConfigV2"}, nil},
		{training.Session{}, []string{"TrainingSession"}, nil},
		{training.ChangedFrom{}, []string{"TrainingChangedFrom"}, nil},
		{training.Base{}, []string{"TrainingBase"}, nil},
		{training.Effective{}, []string{"TrainingEffective"}, nil},
		{training.WeekSummary{}, []string{"TrainingWeekSummary"}, nil},
		{training.GoalStatus{}, []string{"TrainingGoalStatus"}, nil},
		{training.Context{}, []string{"TrainingContext"}, nil},
		{training.Workout{}, []string{"TrainingWorkout"}, nil},
		{training.Signal{}, []string{"TrainingSignal"}, nil},
		{training.Override{}, []string{"TrainingOverride"}, nil},
		{training.Effective{}, []string{"TrainingEffectiveMetadata"}, []string{"sessions"}},
		{training.Base{}, []string{"TrainingBaseMetadata"}, []string{"sessions"}},
		{training.Context{}, []string{"TrainingContextMetadata"}, []string{"workouts", "signals", "feedback"}},
	} {
		props := schemaProps(t, doc, c.schemas...)
		for _, f := range jsonFields(reflect.TypeOf(c.v)) {
			if !props[f] && !slices.Contains(c.omit, f) {
				t.Errorf("%T.%s missing from %v", c.v, f, c.schemas)
			}
		}
	}
}
