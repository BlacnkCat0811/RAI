//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"rai/server/internal/httpapi"
	"rai/server/internal/product"
	"rai/server/internal/syncing"
)

// The window list returns exactly the Workouts of the cursor list that start
// in [from, to), in the same order and with the same summaries, in one page.
func TestWorkoutWindowListMatchesCursorPages(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	for _, d := range []int{20, 6, 4, 2} {
		id := syncing.NewID()
		acceptIngest(t, f, f.p, realisticRun(f, id, time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc).AddDate(0, 0, -d), 30, d))
		processIngest(t, f.s)
	}
	from, to := now.AddDate(0, 0, -10).UTC(), now.UTC()
	all, err := f.s.ProductWorkouts(ctx, f.p, "", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, w := range all.Items {
		if w.StartUs >= from.UnixMicro() && w.StartUs < to.UnixMicro() {
			b, _ := json.Marshal(w)
			want = append(want, string(b))
		}
	}
	page, err := f.s.ProductWorkoutsInWindow(ctx, f.p, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 3 || len(page.Items) != len(want) || page.Next != "" {
		t.Fatalf("window items %d want %d (next %q)", len(page.Items), len(want), page.Next)
	}
	for i, w := range page.Items {
		if b, _ := json.Marshal(w); string(b) != want[i] {
			t.Fatalf("item %d differs:\n window=%s\n cursor=%s", i, b, want[i])
		}
	}
	if _, err := f.s.ProductWorkoutsInWindow(ctx, f.p, from, from.AddDate(0, 0, 60)); err == nil {
		t.Fatal("window above the bound must be rejected")
	}

	api := httpapi.New(f.s, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	get := func(path string) (int, []byte) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}
	window := "fromUs=" + strconv.FormatInt(from.UnixMicro(), 10) + "&toUs=" + strconv.FormatInt(to.UnixMicro(), 10)
	code, body := get("/v2/workouts?" + window)
	var response struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next"`
	}
	if code != 200 || json.Unmarshal(body, &response) != nil || len(response.Items) != 3 || response.Next != "" {
		t.Fatalf("GET window status=%d body=%s", code, body)
	}
	for _, bad := range []string{"/v2/workouts?" + window + "&limit=5", "/v2/workouts?fromUs=1", "/v2/workouts?fromUs=5&toUs=5"} {
		if code, _ := get(bad); code != 422 {
			t.Fatalf("GET %s status=%d want 422", bad, code)
		}
	}

	code, body = get("/v2/workouts/running-statistics?" + window)
	var stats struct {
		Items []product.RunningStatisticsWorkout `json:"items"`
	}
	if code != 200 || json.Unmarshal(body, &stats) != nil || len(stats.Items) != len(page.Items) {
		t.Fatalf("GET running statistics status=%d items=%d", code, len(stats.Items))
	}
	for i, w := range stats.Items {
		listed := page.Items[len(page.Items)-1-i]
		if w.ID != listed.ID || w.StartUs != listed.StartUs || w.DurationS != listed.DurationS ||
			w.DistanceM == nil || listed.DistanceM == nil || *w.DistanceM != *listed.DistanceM ||
			w.AverageHeartRateBpm == nil || w.Load != nil || w.PaceZones == nil || len(w.PaceZones) != 0 {
			t.Fatalf("unexpected statistics projection for item %d", i)
		}
		detail, err := f.s.WorkoutDetail(ctx, f.p, w.ID)
		if err != nil || detail.Workout.AverageHeartRateBpm == nil || *w.AverageHeartRateBpm != *detail.Workout.AverageHeartRateBpm {
			t.Fatalf("statistics and detail heart rate differ for item %d: %v", i, err)
		}
	}
	for _, bad := range []string{window + "&limit=5", "fromUs=1", "fromUs=5&toUs=5", "fromUs=1&toUs=4000000000000"} {
		if code, _ := get("/v2/workouts/running-statistics?" + bad); code != 422 {
			t.Fatalf("GET running statistics with %q status=%d want 422", bad, code)
		}
	}
}
