package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"rai/server/internal/product"
	"rai/server/internal/syncing"
	"strconv"
	"time"
)

type productReader interface {
	ProductWorkouts(context.Context, syncing.Principal, string, int, string) (product.Page, error)
	ProductOverview(context.Context, syncing.Principal) (product.Overview, error)
}

func (a *API) product(w http.ResponseWriter, r *http.Request, p syncing.Principal) error {
	s, ok := a.store.(productReader)
	if !ok {
		return syncing.Fail(503, "product_unavailable")
	}
	q := r.URL.Query()
	for k, v := range q {
		allowed := r.Pattern == "GET /v2/workouts" && (k == "before" || k == "limit" || k == "fromUs" || k == "toUs")
		if !allowed || len(v) != 1 || v[0] == "" {
			return syncing.Fail(422, "invalid_product_query")
		}
	}
	if q.Has("fromUs") || q.Has("toUs") {
		return a.productWindow(w, r, p, q)
	}
	var out any
	var err error
	switch r.Pattern {
	case "GET /v2/workouts", "GET /v2/workouts/{id}":
		limit := 20
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
			if err != nil {
				return syncing.Fail(422, "invalid_workout_query")
			}
		}
		out, err = s.ProductWorkouts(r.Context(), p, q.Get("before"), limit, r.PathValue("id"))
	case "GET /v2/product/overview":
		out, err = s.ProductOverview(r.Context(), p)
	}
	if err != nil {
		return err
	}
	respond(w, 200, out)
	return nil
}

type productWindowReader interface {
	ProductWorkoutsInWindow(context.Context, syncing.Principal, time.Time, time.Time) (product.Page, error)
}

// productWindow serves GET /v2/workouts?fromUs=&toUs=: every Workout starting
// in the window, in one page. It cannot be combined with before or limit.
func (a *API) productWindow(w http.ResponseWriter, r *http.Request, p syncing.Principal, q url.Values) error {
	if len(q) != 2 || !q.Has("fromUs") || !q.Has("toUs") {
		return syncing.Fail(422, "invalid_product_query")
	}
	from, e1 := strconv.ParseInt(q.Get("fromUs"), 10, 64)
	to, e2 := strconv.ParseInt(q.Get("toUs"), 10, 64)
	if e1 != nil || e2 != nil || from < 0 || to <= from {
		return syncing.Fail(422, "invalid_statistics_query")
	}
	s, ok := a.store.(productWindowReader)
	if !ok {
		return syncing.Fail(503, "product_unavailable")
	}
	out, err := s.ProductWorkoutsInWindow(r.Context(), p, time.UnixMicro(from), time.UnixMicro(to))
	if err != nil {
		return err
	}
	respond(w, 200, out)
	return nil
}
