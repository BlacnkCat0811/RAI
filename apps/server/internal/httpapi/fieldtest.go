package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	am "rai/server/internal/athletemodel"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/syncing"
)

// fieldTestStore is the running-ability test centre: three read-only views.
// Confirming a test is the existing workout-efforts model input.
type fieldTestStore interface {
	ReadFieldTestGuide(context.Context, syncing.Principal, string, *rf.RecentPerformance, time.Time) (am.FieldTestGuide, error)
	ReadFieldTests(context.Context, syncing.Principal, int) (am.FieldTestHistory, error)
	ReadFieldTestSuggestion(context.Context, syncing.Principal, string, string, *float64) (am.FieldTestSuggestion, error)
}

func fieldTestError(err error) error {
	switch {
	case errors.Is(err, am.ErrFieldTestProtocol):
		return syncing.Fail(422, "invalid_test_protocol")
	case errors.Is(err, am.ErrRecentPerformance):
		return syncing.Fail(422, "invalid_recent_performance")
	case errors.Is(err, am.ErrFeaturesNotReady):
		return syncing.Fail(409, "features_not_ready")
	}
	return runningFitnessError(err)
}

func (a *API) fieldTests(w http.ResponseWriter, r *http.Request, p syncing.Principal) error {
	s, ok := a.store.(fieldTestStore)
	if !ok {
		return syncing.Fail(503, "running_fitness_unavailable")
	}
	q := r.URL.Query()
	allowed := map[string]map[string]bool{
		"GET /v2/analysis/running-fitness/test-guide": {"protocol": true, "recentDistanceM": true, "recentSeconds": true},
		"GET /v2/analysis/running-fitness/tests":      {"limit": true},
		"GET /v2/workouts/{id}/test-suggestion":       {"protocol": true, "startOffsetSeconds": true},
	}[r.Pattern]
	for k, v := range q {
		if !allowed[k] || len(v) != 1 {
			return syncing.Fail(422, "invalid_field_test_query")
		}
	}
	protocol := q.Get("protocol")
	if protocol == "" {
		protocol = rf.TestProtocolTT30
	}
	switch r.Pattern {
	case "GET /v2/analysis/running-fitness/test-guide":
		var recent *rf.RecentPerformance
		if q.Has("recentDistanceM") || q.Has("recentSeconds") {
			d, err1 := strconv.ParseFloat(q.Get("recentDistanceM"), 64)
			t, err2 := strconv.ParseFloat(q.Get("recentSeconds"), 64)
			if err1 != nil || err2 != nil {
				return syncing.Fail(422, "invalid_recent_performance")
			}
			recent = &rf.RecentPerformance{DistanceM: d, Seconds: t}
		}
		out, err := s.ReadFieldTestGuide(r.Context(), p, protocol, recent, time.Now().UTC())
		if err != nil {
			return fieldTestError(err)
		}
		respond(w, 200, out)
	case "GET /v2/analysis/running-fitness/tests":
		limit := 20
		if q.Has("limit") {
			n, err := strconv.Atoi(q.Get("limit"))
			if err != nil || n < 1 || n > 50 {
				return syncing.Fail(422, "invalid_limit")
			}
			limit = n
		}
		out, err := s.ReadFieldTests(r.Context(), p, limit)
		if err != nil {
			return fieldTestError(err)
		}
		respond(w, 200, out)
	case "GET /v2/workouts/{id}/test-suggestion":
		id, err := pathID(r)
		if err != nil {
			return err
		}
		var start *float64
		if q.Has("startOffsetSeconds") {
			n, err := strconv.Atoi(q.Get("startOffsetSeconds"))
			if err != nil || n < 0 || n > 86400 {
				return syncing.Fail(422, "invalid_start_offset")
			}
			v := float64(n)
			start = &v
		}
		out, err := s.ReadFieldTestSuggestion(r.Context(), p, id, protocol, start)
		if err != nil {
			return fieldTestError(err)
		}
		respond(w, 200, out)
	default:
		return syncing.Fail(404, "not_found")
	}
	return nil
}
