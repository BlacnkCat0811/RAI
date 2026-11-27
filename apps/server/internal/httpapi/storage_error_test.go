package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	diag "rai/server/internal/diagnostics"
	"rai/server/internal/syncing"
)

type sqlStateError string

func (e sqlStateError) Error() string    { return "synthetic database failure" }
func (e sqlStateError) SQLState() string { return string(e) }

type failingCoverage struct {
	syncing.Store
	err error
}

func (s failingCoverage) DailyCoverage(context.Context, syncing.Principal) ([]syncing.DailyCoverage, error) {
	return nil, s.err
}
func (s failingCoverage) VO2Coverage(context.Context, syncing.Principal) (syncing.VO2Coverage, error) {
	return syncing.VO2Coverage{}, s.err
}

// A busy database reaches the client as a retryable 503 with its own code
// (the iOS daily flow retries exactly these), not as 500 internal_error.
func TestDailyAndVO2StorageErrorsKeepTheirCause(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{sqlStateError("55P03"), 503, "database_lock_timeout"},
		{sqlStateError("57014"), 503, "database_statement_timeout_or_cancel"},
		{context.DeadlineExceeded, 503, "request_timeout"},
		{errors.New("unknown storage failure"), 503, "temporarily_unavailable"},
		{syncing.Fail(409, "dataset_retired"), 409, "dataset_retired"},
	}
	for _, c := range cases {
		api := &API{store: failingCoverage{err: c.err}, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
		for name, handler := range map[string]func() error{
			"daily": func() error {
				return api.dailyCoverage(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), syncing.Principal{})
			},
			"vo2": func() error {
				return api.vo2Coverage(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), syncing.Principal{})
			},
		} {
			w := httptest.NewRecorder()
			api.fail(w, handler())
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != c.status || body.Code != c.code {
				t.Fatalf("%s %v: got %d %q, want %d %q", name, c.err, w.Code, body.Code, c.status, c.code)
			}
			if c.status == 503 && w.Header().Get("Retry-After") == "" {
				t.Fatalf("%s %v: missing Retry-After", name, c.err)
			}
		}
	}
}

func TestTransientStoragePassesOnlyRetryableCauses(t *testing.T) {
	for err, want := range map[error]bool{
		sqlStateError("55P03"): true,
		sqlStateError("25P04"): true,
		sqlStateError("23505"): false,
		context.Canceled:       true,
		errors.New("other"):    false,
	} {
		if transientStorage(err) != want {
			t.Fatalf("%v: want %v", err, want)
		}
	}
}

type failingAthleteStore struct {
	syncing.Store
	err error
}

func (s failingAthleteStore) ReadAthleteProduct(context.Context, syncing.Principal, time.Time) (am.AthleteModelSnapshot, error) {
	return am.AthleteModelSnapshot{}, s.err
}
func (s failingAthleteStore) ReadAthleteHistory(context.Context, syncing.Principal, string, string, string, int, string, string) (am.HistoryPage, error) {
	return am.HistoryPage{}, s.err
}
func (s failingAthleteStore) ReadAthleteDiagnostics(context.Context, syncing.Principal, time.Time) (diag.ProductSnapshot, error) {
	return diag.ProductSnapshot{}, s.err
}

// Athlete product, diagnostics and history pass timeout and lock errors through
// so clients receive the exact retryable 503 code with Retry-After, while other
// failures still fall back to their endpoint-specific *_unavailable code.
func TestAthleteStorageErrorsKeepTransientCause(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		status   int
		wantCode map[string]string
	}{
		{
			name:   "wrapped lock timeout",
			err:    &am.ReadError{Step: "published_artifacts", SQLState: "55P03", DurationMS: 500, Err: sqlStateError("55P03")},
			status: 503,
			wantCode: map[string]string{
				"product":     "database_lock_timeout",
				"diagnostics": "database_lock_timeout",
				"history":     "database_lock_timeout",
			},
		},
		{
			name:   "statement timeout",
			err:    sqlStateError("57014"),
			status: 503,
			wantCode: map[string]string{
				"product":     "database_statement_timeout_or_cancel",
				"diagnostics": "database_statement_timeout_or_cancel",
				"history":     "database_statement_timeout_or_cancel",
			},
		},
		{
			name:   "deadline exceeded",
			err:    context.DeadlineExceeded,
			status: 503,
			wantCode: map[string]string{
				"product":     "request_timeout",
				"diagnostics": "request_timeout",
				"history":     "request_timeout",
			},
		},
		{
			name:   "other failure",
			err:    errors.New("unknown storage failure"),
			status: 503,
			wantCode: map[string]string{
				"product":     "athlete_model_unavailable",
				"diagnostics": "athlete_diagnostics_unavailable",
				"history":     "athlete_model_unavailable",
			},
		},
	}
	for _, c := range cases {
		api := &API{store: failingAthleteStore{err: c.err}, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
		handlers := map[string]func() error{
			"product": func() error {
				return api.athleteProduct(httptest.NewRecorder(), httptest.NewRequest("GET", "/v2/analysis/athlete?schemaVersion=rai.athlete_model/4", nil), syncing.Principal{})
			},
			"diagnostics": func() error {
				return api.athleteDiagnostics(httptest.NewRecorder(), httptest.NewRequest("GET", "/v2/analysis/athlete/diagnostics", nil), syncing.Principal{})
			},
			"history": func() error {
				return api.athleteHistory(httptest.NewRecorder(), httptest.NewRequest("GET", "/v2/analysis/athlete/history?metric=trainingLoad", nil), syncing.Principal{})
			},
		}
		for name, h := range handlers {
			w := httptest.NewRecorder()
			api.fail(w, h())
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != c.status || body.Code != c.wantCode[name] {
				t.Fatalf("%s/%s: got %d %q, want %d %q", c.name, name, w.Code, body.Code, c.status, c.wantCode[name])
			}
			if c.status == 503 && w.Header().Get("Retry-After") == "" {
				t.Fatalf("%s/%s: missing Retry-After", c.name, name)
			}
		}
	}
}
