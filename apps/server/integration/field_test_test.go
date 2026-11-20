//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	am "rai/server/internal/athletemodel"
	"rai/server/internal/httpapi"
	"rai/server/internal/modelinput"
	"rai/server/internal/modelmanifest"
	rf "rai/server/internal/runfitness"
	"rai/server/internal/syncing"
)

// fieldTestPayload is a synthetic 55-minute field test: 15 minutes easy, 30
// minutes hard and even, 10 minutes cool-down, 5 s heart-rate and speed
// samples.
func fieldTestPayload(t *testing.T, f *fixture, id string, start time.Time) []byte {
	return fieldTestPayloadWith(t, f, id, start, 1800, 3.6, 165)
}

// fieldTestPayloadWith: 15 minutes easy, a main effort of mainSecs at
// mainSpeed and mainHR, then 10 minutes easy.
func fieldTestPayloadWith(t *testing.T, f *fixture, id string, start time.Time, mainSecs int, mainSpeed, mainHR float64) []byte {
	t.Helper()
	seconds := 900 + mainSecs + 600
	hr, speed := []string{}, []string{}
	route := []string{`[0,31.2,121.4,10,3,2,2.8,null]`}
	distance := 0.0
	for at := 0; at+5 <= seconds; at += 5 {
		h, v := 130.0, 2.8
		switch {
		case at >= 900 && at < 900+mainSecs:
			h, v = mainHR, mainSpeed
		case at >= 900+mainSecs:
			h, v = 125, 2.5
		}
		hr = append(hr, fmt.Sprintf("[%d,%d,%g]", int64(at)*1_000_000, int64(at+5)*1_000_000, h))
		speed = append(speed, fmt.Sprintf("[%d,%d,%g]", int64(at)*1_000_000, int64(at+5)*1_000_000, v))
		for j := 1; j <= 5; j++ {
			distance += v
			route = append(route, fmt.Sprintf("[%d,31.2,%.9f,10,3,2,%g,null]", int64(at+j)*1_000_000, 121.4+distance/(111195*math.Cos(31.2*math.Pi/180)), v))
		}
	}
	source := `{"bundleID":"com.apple.health","version":"11.0","productType":"Watch7,1","operatingSystemVersion":"11.0"}`
	activities := make([]string, 0, 3)
	boundaries := []int{0, 900, 900 + mainSecs, seconds}
	for i := range 3 {
		a, b := boundaries[i], boundaries[i+1]
		activities = append(activities, fmt.Sprintf(`{"startUs":%d,"endUs":%d,"durationUs":%d,"configuration":{"activityType":37,"locationType":2,"swimmingLocationType":0}}`,
			start.UnixMicro()+int64(a)*1e6, start.UnixMicro()+int64(b)*1e6, int64(b-a)*1e6))
	}
	return []byte(fmt.Sprintf(`{
		"protocolVersion":6,
		"datasetID":%q,"datasetEpoch":%q,"collectorEpoch":%q,"workoutID":%q,
		"startUs":%d,"endUs":%d,
		"source":%s,
		"metadata":{"HKTimeZone":"Asia/Shanghai","HKIndoorWorkout":false,"HKWeatherTemperature":{"value":16,"unit":"degC"},"HKWeatherHumidity":{"value":0.5,"unit":"1"}},
		"workout":{"activityType":37,"durationUs":%d,"totalDistance":{"value":%g,"unit":"m"},"activities":[%s]},
		"streams":[{"type":%q,"unit":"count/min","status":"complete","samples":[%s]},
		 {"type":"HKQuantityTypeIdentifierRunningSpeed","unit":"m/s","status":"complete","samples":[%s]}],
		"routes":[{"points":[%s]}]
	}`, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id,
		start.UnixMicro(), start.Add(time.Duration(seconds)*time.Second).UnixMicro(), source, int64(seconds)*1_000_000, distance, strings.Join(activities, ","),
		v6HRType, strings.Join(hr, ","), strings.Join(speed, ","), strings.Join(route, ",")))
}

// Synthetic data only: the test centre suggests the main segment of a field
// test, the confirmed label is scored by the existing model, and the history
// shows the published state before and after without mixing a recomputation.
func TestFieldTestSuggestConfirmAndHistory(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tt := "6a1f3c2e-1d4b-4f6a-9b1e-2c3d4e5f6a71"
	easyA, easyB := "6a1f3c2e-1d4b-4f6a-9b1e-2c3d4e5f6a72", "6a1f3c2e-1d4b-4f6a-9b1e-2c3d4e5f6a73"
	short := syncing.NewID()
	today, _ := runStackDay(t, f, []stackDayRun{{id: easyA, day: -12, version: "11.0", hr: steadyHR}, {id: easyB, day: -8, version: "11.0", hr: steadyHR}, {id: tt, day: -2, version: "11.0"}, {id: short, day: -1}},
		stackDayOptions{payloads: map[string]func(*fixture, string, time.Time) []byte{easyA: stackPacePayload(t), easyB: stackPacePayload(t), tt: func(f *fixture, id string, start time.Time) []byte {
			return fieldTestPayload(t, f, id, start)
		}, short: func(f *fixture, id string, start time.Time) []byte {
			return fieldTestPayloadWith(t, f, id, start, 472, 3.1, 160)
		}}})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	testDay, dayBefore := today.AddDate(0, 0, -2).Format(time.DateOnly), today.AddDate(0, 0, -3).Format(time.DateOnly)
	publish := func() {
		for _, d := range []string{dayBefore, testDay} {
			if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), d); err != nil {
				t.Fatal(err)
			}
		}
		processStackJobs(t, f)
	}
	publish()

	runtimeAPI, _, _ := runtimeRoles(t, f)
	s, err := f.s.ReadFieldTestSuggestion(ctx, f.p, strings.ToUpper(tt), rf.TestProtocolTT30, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Fits || s.Segment.StartOffset < 840 || s.Segment.StartOffset > 960 || s.Segment.Coverage < .90 || s.Segment.Expected != "supported" || s.Segment.MeanSpeed == nil {
		t.Fatalf("suggestion %+v", s)
	}
	page, err := runtimeAPI.ProductWorkouts(ctx, f.p, "", 1, tt)
	if err != nil || len(page.Items) != 1 || page.Items[0].Indoor == nil || *page.Items[0].Indoor {
		t.Fatalf("outdoor workout summary: %+v, %v", page, err)
	}
	// An explicit start in the warm-up cannot override the recorded work step.
	early := 0.0
	if at, err := f.s.ReadFieldTestSuggestion(ctx, f.p, tt, rf.TestProtocolTT30, &early); err != nil || at.Fits ||
		at.Segment.Expected != "not_counted" || !slices.Contains(at.Segment.Checks, rf.TestCheck{Code: "test_main_bounds_mismatch", Level: "invalid"}) {
		t.Fatalf("explicit start %+v %v", at, err)
	}
	late := 3000.0
	if at, err := f.s.ReadFieldTestSuggestion(ctx, f.p, tt, rf.TestProtocolTT30, &late); err != nil || at.Fits {
		t.Fatalf("a start leaving less than 30 minutes must not fit: %+v %v", at, err)
	}
	if _, err := f.s.ReadFieldTestSuggestion(ctx, f.p, easyA, rf.TestProtocolTT30, nil); err != nil {
		t.Fatalf("a 30-minute run still gets an evaluated suggestion: %v", err)
	}
	if _, err := f.s.ReadFieldTestSuggestion(ctx, f.p, syncing.NewID(), rf.TestProtocolTT30, nil); !errors.Is(err, am.ErrRunningFitnessNotFound) {
		t.Fatalf("unknown workout: %v", err)
	}
	if h, err := f.s.ReadFieldTests(ctx, f.p, 20); err != nil || len(h.Tests) != 0 {
		t.Fatalf("no confirmed test yet: %+v %v", h, err)
	}

	// Confirm exactly the suggested segment through the existing model input.
	effortID := syncing.NewID()
	input := modelinput.Request{ID: effortID, Kind: "workout_effort", SubjectKey: "athlete",
		EffectiveFrom: today.AddDate(0, 0, -2).Format(time.RFC3339), Provenance: "synthetic integration field test",
		Payload: modelinput.Payload{"workoutID": tt, "userConfirmed": true, "mode": "maximal_time_trial",
			"segment": map[string]any{"startOffsetSeconds": s.Segment.StartOffset, "durationSeconds": 1800.0, "protocol": modelinput.ProtocolTT30}}}
	receipt, err := runtimeAPI.CommitModelInput(ctx, f.p, input)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := runtimeAPI.CommitModelInput(ctx, f.p, input)
	if err != nil || retry.AcceptedAtUS != receipt.AcceptedAtUS || retry.InputID != effortID {
		t.Fatalf("retry %+v %v", retry, err)
	}
	duplicate := input
	duplicate.ID = syncing.NewID()
	if _, err := runtimeAPI.CommitModelInput(ctx, f.p, duplicate); !errors.Is(err, modelinput.ErrEffortAlreadyConfirmed) {
		t.Fatalf("duplicate should be rejected without a new input: %v", err)
	}
	interrupted, err := f.s.ReadFieldTestSuggestion(ctx, f.p, short, rf.TestProtocolTT30, nil)
	if err != nil || interrupted.Fits || !interrupted.Segment.RecordedMain || interrupted.Segment.Duration != 472 {
		t.Fatalf("interrupted test preview %+v %v", interrupted, err)
	}
	invalid := input
	invalid.ID = syncing.NewID()
	invalid.Payload = modelinput.Payload{"workoutID": short, "userConfirmed": true, "mode": "maximal_time_trial",
		"segment": map[string]any{"startOffsetSeconds": 0.0, "durationSeconds": 1800.0, "protocol": modelinput.ProtocolTT30, "confirmedActualBounds": true}}
	if _, err := runtimeAPI.CommitModelInput(ctx, f.p, invalid); !errors.Is(err, modelinput.ErrTT30MainIncomplete) {
		t.Fatalf("interrupted test write: %v", err)
	}
	h, err := f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(h.Tests) != 1 {
		t.Fatalf("history after confirm %+v %v", h, err)
	}
	if e := h.Tests[0]; e.WorkoutID != tt || e.Day != testDay || e.Segment.StartOffset != s.Segment.StartOffset || (e.Updating && e.After != nil) {
		t.Fatalf("entry before recompute %+v", e)
	}
	publish()
	h, err = f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(h.Tests) != 1 {
		t.Fatalf("history after recompute %+v %v", h, err)
	}
	e := h.Tests[0]
	if e.Updating || e.After == nil || e.Before == nil || e.Before.Date != dayBefore || e.After.Date != testDay || (e.Status != "counted" && e.Status != "limited") {
		t.Fatalf("entry after recompute %+v", e)
	}
	if e.Status != "counted" || e.After.ThresholdHR == nil || e.After.ThresholdHRMethod != "field_time_trial" || e.After.ThresholdSpeedMPS == nil || e.After.ThresholdPaceBase != "field_calibrated" {
		t.Fatalf("after-state threshold %+v", e.After)
	}

	g, err := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolTT30, nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if g.Due != "not_due" || g.LastTestDay != testDay || g.DaysSinceLast == nil || *g.DaysSinceLast != 2 ||
		!slices.ContainsFunc(g.Checks, func(c am.FieldTestGuideCheck) bool { return c.Code == "recent_test" }) {
		t.Fatalf("guide %+v", g)
	}
	w := g.WatchWorkout
	if w.Warmup == nil || w.Cooldown == nil || len(w.Blocks) != 1 || len(w.Blocks[0].Steps) != 1 || *w.Blocks[0].Steps[0].Goal.Seconds != 1800 ||
		(g.Pacing.TargetRange == nil) != (w.Blocks[0].Steps[0].SpeedRange == nil) {
		t.Fatalf("watch workout %+v pacing %+v", w, g.Pacing)
	}
	if _, err := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolTT30, &rf.RecentPerformance{DistanceM: 1000, Seconds: 200}, time.Now().UTC()); !errors.Is(err, am.ErrRecentPerformance) {
		t.Fatalf("invalid recent result: %v", err)
	}

	api := httpapi.New(runtimeAPI, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	get := func(path string) (int, string) {
		req := httptest.NewRequest("GET", path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		res := httptest.NewRecorder()
		api.ServeHTTP(res, req)
		return res.Code, res.Body.String()
	}
	if code, body := get("/v2/analysis/running-fitness/tests"); code != 200 || !strings.Contains(body, am.FieldTestHistorySchema) {
		t.Fatalf("tests %d %s", code, body)
	}
	if code, body := get("/v2/analysis/running-fitness/test-guide?recentDistanceM=10000&recentSeconds=2700"); code != 200 {
		t.Fatalf("guide %d %s", code, body)
	} else {
		var out am.FieldTestGuide
		if json.Unmarshal([]byte(body), &out) != nil || out.SchemaVersion != am.FieldTestGuideSchema {
			t.Fatalf("guide body %s", body)
		}
	}
	for path, want := range map[string]string{
		"/v2/workouts/" + tt + "/test-suggestion?protocol=rai.tt20/1":   "invalid_test_protocol",
		"/v2/analysis/running-fitness/test-guide?recentDistanceM=10000": "invalid_recent_performance",
		"/v2/analysis/running-fitness/tests?limit=0":                    "invalid_limit",
		"/v2/analysis/running-fitness/tests?view=x":                     "invalid_field_test_query",
		"/v2/workouts/" + tt + "/test-suggestion":                       "",
	} {
		code, body := get(path)
		if want == "" {
			if code != 200 {
				t.Fatalf("%s: %d %s", path, code, body)
			}
			continue
		}
		if code != 422 || !strings.Contains(body, want) {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
	// A dirty day never splices fresh fitness with a previous threshold.
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), testDay); err != nil {
		t.Fatal(err)
	}
	if dirty, err := f.s.ReadFieldTests(ctx, f.p, 20); err != nil || len(dirty.Tests) != 1 || !dirty.Tests[0].Updating || dirty.Tests[0].After != nil {
		t.Fatalf("dirty history %+v %v", dirty, err)
	}
	if _, err := f.s.RevokeModelInput(ctx, f.p, effortID, "synthetic field test undo"); err != nil {
		t.Fatal(err)
	}
	if h, err := f.s.ReadFieldTests(ctx, f.p, 20); err != nil || len(h.Tests) != 0 {
		t.Fatalf("revoked history %+v %v", h, err)
	}
}

func TestFieldTestAcrossMidnightUsesFinishDay(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := syncing.NewID()
	today, _ := runStackDay(t, f, []stackDayRun{{id: id, day: -2}}, stackDayOptions{
		payloads: map[string]func(*fixture, string, time.Time) []byte{
			id: func(f *fixture, id string, at time.Time) []byte {
				return fieldTestPayload(t, f, id, at.Add(15*time.Hour+30*time.Minute))
			},
		},
	})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	startDay := today.AddDate(0, 0, -2)
	finishDay := startDay.AddDate(0, 0, 1)
	beforeDay := startDay.AddDate(0, 0, -1)
	preview, err := f.s.ReadFieldTestSuggestion(ctx, f.p, id, rf.TestProtocolTT30, nil)
	if err != nil || preview.Segment.Expected != "supported" {
		t.Fatalf("preview=%s, err=%v", preview.Segment.Expected, err)
	}
	if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{
		ID: syncing.NewID(), Kind: "workout_effort", SubjectKey: "athlete",
		EffectiveFrom: startDay.Format(time.RFC3339), Provenance: "synthetic midnight test",
		Payload: modelinput.Payload{"workoutID": id, "userConfirmed": true, "mode": "maximal_time_trial",
			"segment": map[string]any{"startOffsetSeconds": preview.Segment.StartOffset, "durationSeconds": 1800.0, "protocol": modelinput.ProtocolTT30}},
	}); err != nil {
		t.Fatal(err)
	}
	publish := func(days ...time.Time) {
		t.Helper()
		for _, d := range days {
			if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), d.Format(time.DateOnly)); err != nil {
				t.Fatal(err)
			}
		}
		processStackJobs(t, f)
	}
	publish(beforeDay, startDay)
	history, err := f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(history.Tests) != 1 || !history.Tests[0].Updating || history.Tests[0].After != nil {
		t.Fatalf("start-day publication applied too early: %+v, %v", history, err)
	}
	publish(finishDay)
	history, err = f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(history.Tests) != 1 {
		t.Fatalf("history: %+v, %v", history, err)
	}
	e := history.Tests[0]
	if e.Updating || e.Status != "counted" || e.Day != startDay.Format(time.DateOnly) ||
		e.Before == nil || e.Before.Date != beforeDay.Format(time.DateOnly) || e.After == nil || e.After.Date != finishDay.Format(time.DateOnly) {
		t.Fatalf("cross-midnight test: %+v", e)
	}
	guide, err := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolTT30, nil, time.Now().UTC())
	if err != nil || guide.Due != "not_due" || guide.LastTestDay != e.Day {
		t.Fatalf("guide: %+v, %v", guide, err)
	}
}

// Without a clean publication of the day before, the before-state is replayed
// at the end of that day (pace-review semantics) and marked replayed.
func TestFieldTestBeforeStateReplayedWithoutPublication(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tt := "7b2f4d3e-2e5c-4a7b-8c2f-3d4e5f6a7b81"
	easyA, easyB := "7b2f4d3e-2e5c-4a7b-8c2f-3d4e5f6a7b82", "7b2f4d3e-2e5c-4a7b-8c2f-3d4e5f6a7b83"
	today, _ := runStackDay(t, f, []stackDayRun{{id: easyA, day: -12, version: "11.0", hr: steadyHR}, {id: easyB, day: -8, version: "11.0", hr: steadyHR}, {id: tt, day: -2, version: "11.0"}},
		stackDayOptions{payloads: map[string]func(*fixture, string, time.Time) []byte{easyA: stackPacePayload(t), easyB: stackPacePayload(t), tt: func(f *fixture, id string, start time.Time) []byte {
			return fieldTestPayload(t, f, id, start)
		}}})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: syncing.NewID(), Kind: "workout_effort", SubjectKey: "athlete",
		EffectiveFrom: today.AddDate(0, 0, -2).Format(time.RFC3339), Provenance: "synthetic integration field test",
		Payload: modelinput.Payload{"workoutID": tt, "userConfirmed": true, "mode": "maximal_time_trial",
			"segment": map[string]any{"startOffsetSeconds": 900.0, "durationSeconds": 1800.0, "protocol": modelinput.ProtocolTT30}}}); err != nil {
		t.Fatal(err)
	}
	testDay := today.AddDate(0, 0, -2).Format(time.DateOnly)
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), testDay); err != nil {
		t.Fatal(err)
	}
	processStackJobs(t, f)
	h, err := f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(h.Tests) != 1 {
		t.Fatalf("history %+v %v", h, err)
	}
	e := h.Tests[0]
	if e.Before == nil || !e.Before.Replayed || e.Before.Date != today.AddDate(0, 0, -3).Format(time.DateOnly) || e.Before.ThresholdSpeedMPS == nil || e.Before.ThresholdHR != nil {
		t.Fatalf("replayed before-state %+v", e.Before)
	}
	if e.After == nil || e.After.Replayed {
		t.Fatalf("after-state %+v", e.After)
	}
}

// Six-minute speed test: the suggestion starts at the effort, the confirmed
// label (rai.speed6/1) is scored by the fastest 360 s window and the history
// reports the speed dimension.
func TestFieldTestSpeedSixMinutes(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	st := "8c3a5e4f-3f6d-4b8c-9d3a-4e5f6a7b8c91"
	easyA, easyB := "8c3a5e4f-3f6d-4b8c-9d3a-4e5f6a7b8c92", "8c3a5e4f-3f6d-4b8c-9d3a-4e5f6a7b8c93"
	today, _ := runStackDay(t, f, []stackDayRun{{id: easyA, day: -12, version: "11.0", hr: steadyHR}, {id: easyB, day: -8, version: "11.0", hr: steadyHR}, {id: st, day: -2, version: "11.0"}},
		stackDayOptions{payloads: map[string]func(*fixture, string, time.Time) []byte{easyA: stackPacePayload(t), easyB: stackPacePayload(t), st: func(f *fixture, id string, start time.Time) []byte {
			return fieldTestPayloadWith(t, f, id, start, 360, 4.6, 178)
		}}})
	hash, _ := modelmanifest.CurrentHash()
	setModelChannel(t, f, "active", modelmanifest.StackID(), hash)
	s, err := f.s.ReadFieldTestSuggestion(ctx, f.p, st, rf.TestProtocolSpeed6, nil)
	if err != nil || !s.Fits || s.Segment.StartOffset != 900 || s.Segment.Coverage != 1 || s.Segment.Expected == "not_counted" || s.Segment.MeanSpeed == nil {
		t.Fatalf("speed suggestion %+v %v", s, err)
	}
	if _, err := f.s.CommitModelInput(ctx, f.p, modelinput.Request{ID: syncing.NewID(), Kind: "workout_effort", SubjectKey: "athlete",
		EffectiveFrom: today.AddDate(0, 0, -2).Format(time.RFC3339), Provenance: "synthetic integration speed test",
		Payload: modelinput.Payload{"workoutID": st, "userConfirmed": true, "mode": "speed_test",
			"segment": map[string]any{"startOffsetSeconds": 900.0, "durationSeconds": 360.0, "protocol": modelinput.ProtocolSpeed6}}}); err != nil {
		t.Fatal(err)
	}
	testDay := today.AddDate(0, 0, -2).Format(time.DateOnly)
	if _, err := f.s.Pool.Exec(ctx, `SELECT rai_schedule_model_day($1,$2,$3::date,clock_timestamp())`, f.p.DatasetID, modelmanifest.StackID(), testDay); err != nil {
		t.Fatal(err)
	}
	processStackJobs(t, f)
	h, err := f.s.ReadFieldTests(ctx, f.p, 20)
	if err != nil || len(h.Tests) != 1 {
		t.Fatalf("history %+v %v", h, err)
	}
	e := h.Tests[0]
	// One six-minute effort gives direct v6 evidence; the short-duration
	// shape still uses its prior, so the model honestly reports estimated.
	if e.Protocol != rf.TestProtocolSpeed6 || e.Updating || e.Status != "counted" || e.After == nil || e.After.SpeedMPS == nil || e.After.SpeedStatus != "estimated" || e.After.Z5 == nil {
		t.Fatalf("speed entry %+v after %+v", e, e.After)
	}
	g, err := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolSpeed6, nil, time.Now().UTC())
	if err != nil || g.Due != "not_due" || g.WatchWorkout.DisplayName != "RAI 6 分钟速度测试" || *g.WatchWorkout.Blocks[0].Steps[0].Goal.Seconds != 360 {
		t.Fatalf("speed guide %+v %v", g, err)
	}
	// The time trial has its own retest status.
	if g, err := f.s.ReadFieldTestGuide(ctx, f.p, rf.TestProtocolTT30, nil, time.Now().UTC()); err != nil || g.Due != "never" {
		t.Fatalf("tt30 guide after a speed test %+v %v", g, err)
	}
}
