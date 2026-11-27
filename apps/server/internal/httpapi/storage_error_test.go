package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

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
