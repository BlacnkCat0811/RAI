package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	"rai/server/internal/syncing"
)

type failingAthleteReader struct {
	syncing.Store
	err error
}

func (s failingAthleteReader) ReadAthleteProduct(context.Context, syncing.Principal, time.Time) (am.AthleteModelSnapshot, error) {
	return am.AthleteModelSnapshot{}, s.err
}
func (s failingAthleteReader) ReadAthleteHistory(context.Context, syncing.Principal, string, string, string, int, string, string) (am.HistoryPage, error) {
	return am.HistoryPage{}, s.err
}
func TestAthleteReadLogsBoundedDiagnostics(t *testing.T) {
	secret := errors.New("synthetic-health-value-and-database-credential")
	for _, err := range []error{&am.ReadError{Step: "published_artifacts", SQLState: "57014", DurationMS: 2000, Err: secret}, secret, am.ErrNotActivated} {
		var buf bytes.Buffer
		api := &API{store: failingAthleteReader{err: err}, log: slog.New(slog.NewJSONHandler(&buf, nil))}
		result := api.athleteProduct(httptest.NewRecorder(), httptest.NewRequest("GET", "/v2/analysis/athlete?schemaVersion=rai.athlete_model/4", nil), syncing.Principal{})
		if errors.Is(err, am.ErrNotActivated) {
			bodyCode(t, result, 409, "not_product_activated")
			if buf.Len() != 0 {
				t.Fatal("expected non-activation logged as failure")
			}
			continue
		}
		bodyCode(t, result, 503, "athlete_model_unavailable")
		if strings.Contains(buf.String(), secret.Error()) {
			t.Fatal("database error message leaked")
		}
		if !strings.Contains(buf.String(), `"msg":"athlete_read_failed"`) {
			t.Fatal("missing failure diagnostic")
		}
		if _, ok := err.(*am.ReadError); ok {
			for _, field := range []string{`"failed_step":"published_artifacts"`, `"sqlstate":"57014"`, `"step_duration_ms":2000`} {
				if !strings.Contains(buf.String(), field) {
					t.Fatalf("missing bounded field: %s", field)
				}
			}
		}
	}
}
