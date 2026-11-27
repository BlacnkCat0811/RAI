package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	am "rai/server/internal/athletemodel"
	diag "rai/server/internal/diagnostics"
	"rai/server/internal/syncing"
)

type athleteModelReader interface {
	ReadAthleteProduct(context.Context, syncing.Principal, time.Time) (am.AthleteModelSnapshot, error)
	ReadAthleteHistory(context.Context, syncing.Principal, string, string, string, int, string, string) (am.HistoryPage, error)
}

type athleteDiagnosticsReader interface {
	ReadAthleteDiagnostics(context.Context, syncing.Principal, time.Time) (diag.ProductSnapshot, error)
}

// runningAbility and abilityEstimate remain accepted names so retired clients
// receive 409 model_version_unsupported instead of an invalid-metric error.
var athleteMetrics = map[string]bool{"trainingReadiness": true, "physiologicalRecovery": true, "trainingLoad": true, "runningAbility": true, "raiVO2Max": true, "externalVO2Max": true, "sessionRecovery": true, "loadFocus": true, "abilityEstimate": true, "runningFitness": true}

func (a *API) athleteProduct(w http.ResponseWriter, r *http.Request, p syncing.Principal) error {
	rd, ok := a.store.(athleteModelReader)
	if !ok {
		return syncing.Fail(503, "athlete_model_unavailable")
	}
	// The server computes schema4 only. An older App (no parameter means
	// schema2) gets its own schema projected down, so it keeps showing every
	// metric whose meaning did not change instead of a blank page.
	q := r.URL.Query()
	requested := am.Schema2
	if len(q) == 1 && len(q["schemaVersion"]) == 1 {
		requested = q.Get("schemaVersion")
	}
	if len(q) > 1 || len(q) == 1 && len(q["schemaVersion"]) != 1 || requested != am.Schema2 && requested != am.Schema3 && requested != am.Schema4 {
		return syncing.Fail(422, "invalid_athlete_query")
	}
	snapshot, err := rd.ReadAthleteProduct(r.Context(), p, time.Now().UTC())
	if err == nil {
		snapshot = am.Downgrade(snapshot, requested)
	}
	if err != nil {
		if errors.Is(err, am.ErrNotActivated) {
			return syncing.Fail(409, "not_product_activated")
		}
		step, state, duration := "unknown", "", int64(0)
		var failure *am.ReadError
		if errors.As(err, &failure) {
			step, state, duration = failure.Step, failure.SQLState, failure.DurationMS
		}
		mapped, transient := transientStorageFailure(err)
		code := "athlete_model_unavailable"
		if transient {
			code = mapped.Code
		}
		a.log.Warn("athlete_read_failed", "component", "api", "operation", "GET /v2/analysis/athlete",
			"request_hash", logIdentity(w.Header().Get("X-Request-ID")),
			"failed_step", step, "sqlstate", state, "step_duration_ms", duration,
			"error_code", code)
		if transient {
			return err
		}
		return syncing.Fail(503, "athlete_model_unavailable")
	}
	respond(w, 200, snapshot)
	return nil
}

func (a *API) athleteDiagnostics(w http.ResponseWriter, r *http.Request, p syncing.Principal) error {
	rd, ok := a.store.(athleteDiagnosticsReader)
	if !ok {
		return syncing.Fail(503, "athlete_diagnostics_unavailable")
	}
	if len(r.URL.Query()) != 0 {
		return syncing.Fail(422, "invalid_athlete_query")
	}
	snapshot, err := rd.ReadAthleteDiagnostics(r.Context(), p, time.Now().UTC())
	if err != nil {
		if errors.Is(err, am.ErrNotActivated) {
			return syncing.Fail(409, "not_product_activated")
		}
		if transientStorage(err) {
			return err
		}
		return syncing.Fail(503, "athlete_diagnostics_unavailable")
	}
	respond(w, 200, snapshot)
	return nil
}

func (a *API) athleteHistory(w http.ResponseWriter, r *http.Request, p syncing.Principal) error {
	rd, ok := a.store.(athleteModelReader)
	if !ok {
		return syncing.Fail(503, "athlete_model_unavailable")
	}
	q := r.URL.Query()
	allowed := map[string]bool{"metric": true, "from": true, "to": true, "limit": true, "cursor": true, "view": true}
	for k, v := range q {
		if !allowed[k] || len(v) != 1 {
			return syncing.Fail(422, "invalid_athlete_history_query")
		}
	}
	metric := q.Get("metric")
	if !athleteMetrics[metric] {
		return syncing.Fail(422, "invalid_metric")
	}
	view := q.Get("view")
	if view == "" {
		view = "revised"
	}
	if view != "revised" && view != "as_known" {
		return syncing.Fail(422, "invalid_view")
	}
	limit := 30
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 90 {
			return syncing.Fail(422, "invalid_limit")
		}
		limit = n
	}
	from, to := q.Get("from"), q.Get("to")
	for _, d := range []string{from, to} {
		if d != "" {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				return syncing.Fail(422, "invalid_date")
			}
		}
	}
	cursor := q.Get("cursor")
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(raw) > 1024 {
			return syncing.Fail(422, "invalid_cursor")
		}
	}
	page, err := rd.ReadAthleteHistory(r.Context(), p, metric, from, to, limit, cursor, view)
	if err != nil {
		switch {
		case errors.Is(err, am.ErrHistoryCursor):
			return syncing.Fail(409, "history_cursor_mismatch")
		case errors.Is(err, am.ErrHistoricalInputUnavailable):
			return syncing.Fail(409, "historical_input_unavailable")
		case errors.Is(err, am.ErrUnsupportedRelease):
			return syncing.Fail(409, "model_version_unsupported")
		case errors.Is(err, am.ErrNotActivated):
			return syncing.Fail(409, "not_product_activated")
		case transientStorage(err):
			return err
		}
		return syncing.Fail(503, "athlete_model_unavailable")
	}
	respond(w, 200, page)
	return nil
}
