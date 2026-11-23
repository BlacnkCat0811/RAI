//go:build integration

package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"
	"rai/server/internal/admin"
	"rai/server/internal/httpapi"
	"rai/server/internal/storage/postgres"
	"rai/server/internal/syncing"
	"rai/server/migrations"
)

// ingestRaw builds the exact raw protocol-6 bytes a client would upload.
func ingestRaw(t *testing.T, datasetID, datasetEpoch, collectorEpoch, workoutID string, value float64) []byte {
	t.Helper()
	return ingestRawSamples(t, datasetID, datasetEpoch, collectorEpoch, workoutID, value)
}

// ingestRawSamples builds a snapshot whose heart-rate stream carries one sample
// per value, so a later snapshot can append samples the way a Watch that
// finishes syncing after the first upload would.
func ingestRawSamples(t *testing.T, datasetID, datasetEpoch, collectorEpoch, workoutID string, values ...float64) []byte {
	t.Helper()
	start := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	startUs := start.UnixMicro()
	source := `{"bundleID":"com.apple.health","productType":"Watch7,1"}`
	samples := make([]string, len(values))
	for i, v := range values {
		samples[i] = fmt.Sprintf("[%d,%d,%g]", int64(i)*1000000, int64(i)*1000000+500000, v)
	}
	return []byte(fmt.Sprintf(`{
		"protocolVersion":6,
		"datasetID":%q,"datasetEpoch":%q,"collectorEpoch":%q,"workoutID":%q,
		"startUs":%d,"endUs":%d,
		"source":%s,
		"workout":{"activityType":37,"durationUs":60000000},
		"streams":[{"type":%q,"unit":"count/min","status":"complete",
			"samples":[%s]}],
		"routes":[]
	}`, datasetID, datasetEpoch, collectorEpoch, workoutID,
		startUs, start.Add(time.Minute).UnixMicro(), source, kind, strings.Join(samples, ",")))
}

func ingestEnvelope(t *testing.T, raw []byte) syncing.WorkoutIngestEnvelope {
	t.Helper()
	envelope, err := syncing.DecodeWorkoutIngestEnvelope(raw)
	if err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return envelope
}

func acceptIngest(t *testing.T, f *fixture, p syncing.Principal, raw []byte) syncing.WorkoutIngestReceipt {
	t.Helper()
	body, err := f.s.AcceptWorkoutIngest(context.Background(), p, ingestEnvelope(t, raw), raw)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	var receipt syncing.WorkoutIngestReceipt
	if err = json.Unmarshal(body, &receipt); err != nil {
		t.Fatalf("decode acceptance: %v (%s)", err, body)
	}
	return receipt
}

func ingestStatus(t *testing.T, s *postgres.Store, p syncing.Principal, workoutID string) syncing.WorkoutIngestStatus {
	t.Helper()
	status, err := s.WorkoutIngest(context.Background(), p, workoutID)
	if err != nil {
		t.Fatalf("status %s: %v", workoutID, err)
	}
	return status
}

func processIngest(t *testing.T, s *postgres.Store) syncing.WorkoutIngestOutcome {
	t.Helper()
	outcome, err := s.ProcessNextWorkoutIngest(context.Background())
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if !outcome.Claimed {
		t.Fatalf("ingest not claimed: %+v", outcome)
	}
	return outcome
}

// processAllIngests drains the due queue for a test that only needs terminal
// states, returning the outcomes in claim order.
func processAllIngests(t *testing.T, s *postgres.Store) []syncing.WorkoutIngestOutcome {
	t.Helper()
	var outcomes []syncing.WorkoutIngestOutcome
	for i := 0; i < 20; i++ {
		outcome, err := s.ProcessNextWorkoutIngest(context.Background())
		if err != nil {
			t.Fatalf("process: %v", err)
		}
		if !outcome.Claimed {
			return outcomes
		}
		outcomes = append(outcomes, outcome)
	}
	t.Fatal("ingest queue did not drain")
	return nil
}

func ingestRow(t *testing.T, s *postgres.Store, dataset, workoutID string) (raw []byte, state string, attempts int, next *time.Time) {
	t.Helper()
	err := s.Pool.QueryRow(context.Background(), `SELECT raw_json,state,attempts,next_attempt_at FROM workout_ingests
		WHERE dataset_id=$1 AND workout_uuid=$2 ORDER BY id DESC LIMIT 1`, dataset, workoutID).Scan(&raw, &state, &attempts, &next)
	if err != nil {
		t.Fatalf("ingest row: %v", err)
	}
	return raw, state, attempts, next
}

func ingestRowCount(t *testing.T, s *postgres.Store, dataset string) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM workout_ingests WHERE dataset_id=$1`, dataset).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func countFor(t *testing.T, s *postgres.Store, table, dataset, workoutID string) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()+
		` x WHERE x.dataset_id=$1 AND x.workout_uuid=$2`, dataset, workoutID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWorkoutUUIDIngestAcceptCommitReplay(t *testing.T) {
	f := setup(t)
	workoutID := syncing.NewID()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)

	receipt := acceptIngest(t, f, f.p, raw)
	if receipt.WorkoutID != workoutID || receipt.IngestStatus != "accepted" || receipt.AcceptedAt.IsZero() {
		t.Fatalf("acceptance: %+v", receipt)
	}
	if status := ingestStatus(t, f.s, f.p, workoutID); status.IngestStatus != "accepted" || status.AcceptedAt == nil {
		t.Fatalf("status before worker: %+v", status)
	}
	stored, state, attempts, _ := ingestRow(t, f.s, f.p.DatasetID, workoutID)
	if !bytes.Equal(stored, raw) || state != "accepted" || attempts != 0 {
		t.Fatalf("stored raw not exact: state=%s attempts=%d equal=%v", state, attempts, bytes.Equal(stored, raw))
	}

	outcome := processIngest(t, f.s)
	if outcome.Status != "committed" || outcome.WorkoutID != workoutID {
		t.Fatalf("worker outcome: %+v", outcome)
	}
	status := ingestStatus(t, f.s, f.p, workoutID)
	if status.IngestStatus != "committed" || status.AnalysisStatus != "queued" || len(status.AnalysisJobIDs) != 0 ||
		status.CommitRevision == nil || *status.CommitRevision < 1 {
		t.Fatalf("committed status: %+v", status)
	}
	if count(t, f, "health_samples") != 1 || count(t, f, "workout_samples") != 1 || count(t, f, "workouts") != 1 {
		t.Fatalf("facts missing: samples=%d associations=%d workouts=%d",
			count(t, f, "health_samples"), count(t, f, "workout_samples"), count(t, f, "workouts"))
	}
	var retired, dirty int
	if err := f.s.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM jobs WHERE kind LIKE 'analysis.%' AND kind<>'analysis.model_stack_v2'),
		(SELECT count(*) FROM dirty_scopes WHERE scope_key LIKE 'workout:%' AND generation>clean_generation)`).Scan(&retired, &dirty); err != nil || retired != 0 || dirty != 1 {
		t.Fatalf("schema 53 ingest: retired jobs=%d dirty workout scopes=%d err=%v", retired, dirty, err)
	}
	stored, state, _, _ = ingestRow(t, f.s, f.p.DatasetID, workoutID)
	if state != "committed" || !bytes.Equal(stored, raw) {
		t.Fatalf("committed row: state=%s raw_retained=%v", state, bytes.Equal(stored, raw))
	}

	// Byte-identical bytes replay the first acceptance and write nothing.
	replay := acceptIngest(t, f, f.p, raw)
	if replay.IngestStatus != "accepted" || !replay.AcceptedAt.Equal(receipt.AcceptedAt) {
		t.Fatalf("replay changed acceptance: %+v", replay)
	}
	if ingestRowCount(t, f.s, f.p.DatasetID) != 1 {
		t.Fatal("replay created a second ingest row")
	}
	if _, state, _, _ = ingestRow(t, f.s, f.p.DatasetID, workoutID); state != "committed" {
		t.Fatalf("identical replay reopened the row: %s", state)
	}
	if count(t, f, "health_samples") != 1 {
		t.Fatal("replay wrote facts")
	}
}

// A newer snapshot of an already committed Workout (the Watch finished syncing
// more samples after the first upload) keeps both requests and queues a fresh analysis.
func TestWorkoutUUIDIngestCommittedSnapshotAppended(t *testing.T) {
	f := setup(t)
	workoutID := syncing.NewID()
	first := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)
	acceptIngest(t, f, f.p, first)
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("first commit: %+v", outcome)
	}
	firstStatus := ingestStatus(t, f.s, f.p, workoutID)
	if !firstStatus.Imported {
		t.Fatalf("committed Workout not imported: %+v", firstStatus)
	}
	firstRevision := *firstStatus.CommitRevision

	second := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121, 130)
	receipt := acceptIngest(t, f, f.p, second)
	if receipt.IngestStatus != "accepted" {
		t.Fatalf("replacement acceptance: %+v", receipt)
	}
	stored, state, attempts, _ := ingestRow(t, f.s, f.p.DatasetID, workoutID)
	if state != "accepted" || attempts != 0 || !bytes.Equal(stored, second) {
		t.Fatalf("replacement row: state=%s attempts=%d exact=%v", state, attempts, bytes.Equal(stored, second))
	}
	if pending := ingestStatus(t, f.s, f.p, workoutID); pending.IngestStatus != "accepted" || !pending.Imported {
		t.Fatalf("queued supplement hid the import: %+v", pending)
	}
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("replacement commit: %+v", outcome)
	}
	status := ingestStatus(t, f.s, f.p, workoutID)
	if status.IngestStatus != "committed" || status.CommitRevision == nil || *status.CommitRevision <= firstRevision ||
		status.AnalysisStatus != "queued" {
		var rc string
		_ = f.s.Pool.QueryRow(context.Background(), `SELECT commit_receipt::text FROM workout_ingests WHERE workout_uuid=$1 ORDER BY id DESC LIMIT 1`, workoutID).Scan(&rc)
		t.Fatalf("replaced status: %+v first=%d receipt=%s", status, firstRevision, rc)
	}
	if count(t, f, "health_samples") != 2 || count(t, f, "workouts") != 1 || ingestRowCount(t, f.s, f.p.DatasetID) != 2 {
		t.Fatalf("replacement facts: samples=%d workouts=%d", count(t, f, "health_samples"), count(t, f, "workouts"))
	}

	// A snapshot that contradicts committed facts is rejected, honestly, and
	// the earlier facts stay in place.
	conflicting := bytes.Replace(second, []byte(`"durationUs":60000000`), []byte(`"durationUs":59000000`), 1)
	acceptIngest(t, f, f.p, conflicting)
	if outcome := processIngest(t, f.s); outcome.Status != "rejected" {
		t.Fatalf("conflicting outcome: %+v", outcome)
	}
	if count(t, f, "health_samples") != 2 {
		t.Fatal("conflicting snapshot changed facts")
	}
	// The latest snapshot's rejection is reported beside the import, not
	// instead of it, in the single and the batch answer alike.
	rejected := ingestStatus(t, f.s, f.p, workoutID)
	if rejected.IngestStatus != "rejected" || rejected.ErrorCode == "" || !rejected.Imported {
		t.Fatalf("rejected supplement status: %+v", rejected)
	}
	items, err := f.s.WorkoutIngestStatuses(context.Background(), f.p, []string{workoutID})
	if err != nil || len(items) != 1 || items[0].IngestStatus != "rejected" || items[0].ErrorCode != rejected.ErrorCode ||
		!items[0].Imported {
		t.Fatalf("rejected supplement batch status: %+v %v", items, err)
	}
}

func TestWorkoutUUIDIngestPendingSnapshotsKeepOriginalBytes(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	api, worker, _ := runtimeRoles(t, f)
	limited := *f
	limited.s = api
	id := syncing.NewID()
	second := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121, 130)
	first := bytes.Replace(second, []byte("[0,500000,121],"), nil, 1)
	first = bytes.Replace(first, []byte(`"protocolVersion":6`), []byte(`"protocolVersion":6,"future":"synthetic"`), 1)
	receipts := []syncing.WorkoutIngestReceipt{
		acceptIngest(t, &limited, f.p, first),
		acceptIngest(t, &limited, f.p, second),
	}
	if receipts[0].AcceptedAt.Equal(receipts[1].AcceptedAt) {
		t.Fatal("distinct snapshots received the same receipt")
	}
	for i := 0; i < 2; i++ {
		if outcome := processIngest(t, worker); outcome.Status != "committed" {
			t.Fatalf("snapshot %d: %+v", i, outcome)
		}
		if n := countFor(t, f.s, "workout_samples", f.p.DatasetID, id); n != i+1 {
			t.Fatalf("snapshot %d: got %d samples", i, n)
		}
	}
	third := bytes.Replace(second, []byte(`"durationUs":60000000`), []byte(`"durationUs":59000000`), 1)
	acceptIngest(t, &limited, f.p, third)
	if outcome := processIngest(t, worker); outcome.Status != "rejected" {
		t.Fatalf("conflicting snapshot: %+v", outcome)
	}
	for i, raw := range [][]byte{first, second, third} {
		var stored []byte
		if err := f.s.Pool.QueryRow(ctx, `SELECT raw_json FROM workout_ingests
			WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`,
			f.p.DatasetID, id, raw).Scan(&stored); err != nil || !bytes.Equal(raw, stored) {
			t.Fatalf("snapshot %d lost its original bytes: %v", i, err)
		}
		if i < len(receipts) && !acceptIngest(t, &limited, f.p, raw).AcceptedAt.Equal(receipts[i].AcceptedAt) {
			t.Fatalf("snapshot %d replay changed its receipt", i)
		}
	}
	if n := ingestRowCount(t, f.s, f.p.DatasetID); n != 3 {
		t.Fatalf("replay changed the ledger: %d rows", n)
	}
}

// A rejected upload can be sent again; the client is no longer stuck with a
// permanent failure.
func TestWorkoutUUIDIngestRejectedCanBeRetried(t *testing.T) {
	f := setup(t)
	workoutID := syncing.NewID()
	foreign := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, syncing.NewID(), 121)
	envelope := ingestEnvelope(t, foreign)
	envelope.WorkoutID = workoutID
	if _, err := f.s.AcceptWorkoutIngest(context.Background(), f.p, envelope, foreign); err != nil {
		t.Fatal(err)
	}
	if outcome := processIngest(t, f.s); outcome.Status != "rejected" {
		t.Fatalf("expected rejection: %+v", outcome)
	}
	good := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)
	receipt := acceptIngest(t, f, f.p, good)
	if receipt.IngestStatus != "accepted" {
		t.Fatalf("retry acceptance: %+v", receipt)
	}
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("retry commit: %+v", outcome)
	}
	if status := ingestStatus(t, f.s, f.p, workoutID); status.IngestStatus != "committed" || status.ErrorCode != "" {
		t.Fatalf("retried status: %+v", status)
	}
}

func TestWorkoutUUIDIngestBatchStatuses(t *testing.T) {
	f := setup(t)
	committed, pending, rejected, unknown := syncing.NewID(), syncing.NewID(), syncing.NewID(), syncing.NewID()
	for _, id := range []string{committed} {
		acceptIngest(t, f, f.p, ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121))
	}
	processIngest(t, f.s)
	acceptIngest(t, f, f.p, ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, pending, 121))
	bad := []byte(`{"protocolVersion":6}`)
	badEnvelope := syncing.WorkoutIngestEnvelope{DatasetID: f.p.DatasetID, DatasetEpoch: f.enrollment.DatasetEpoch,
		CollectorEpoch: f.enrollment.CollectorEpoch, WorkoutID: rejected, ProtocolVersion: 6}
	if _, err := f.s.AcceptWorkoutIngest(context.Background(), f.p, badEnvelope, bad); err != nil {
		t.Fatal(err)
	}
	// Drain the rejected row but leave `pending` accepted by pushing it into the future.
	if _, err := f.s.Pool.Exec(context.Background(), `UPDATE workout_ingests SET next_attempt_at=clock_timestamp()+interval '1 hour'
		WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, pending); err != nil {
		t.Fatal(err)
	}
	processIngest(t, f.s)

	items, err := f.s.WorkoutIngestStatuses(context.Background(), f.p, []string{unknown, rejected, pending, committed})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id, state string
		imported  bool
	}{{unknown, "not_found", false}, {rejected, "rejected", false}, {pending, "accepted", false}, {committed, "committed", true}}
	if len(items) != len(want) {
		t.Fatalf("items: %+v", items)
	}
	for i, w := range want {
		if items[i].WorkoutID != w.id || items[i].IngestStatus != w.state || items[i].Imported != w.imported {
			t.Fatalf("item %d: %+v want %s imported=%v", i, items[i], w.state, w.imported)
		}
	}
	if items[1].ErrorCode == "" || items[3].CommitRevision == nil {
		t.Fatalf("details missing: %+v %+v", items[1], items[3])
	}

	server := httpapi.New(f.s, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	body, _ := json.Marshal(map[string]any{"workoutIDs": []string{committed, unknown}})
	req := httptest.NewRequest("POST", "/v2/sync/workout-ingests/status", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, req)
	if recorder.Code != 200 || !bytes.Contains(recorder.Body.Bytes(), []byte(`"not_found"`)) ||
		!bytes.Contains(recorder.Body.Bytes(), []byte(`"imported":true`)) ||
		!bytes.Contains(recorder.Body.Bytes(), []byte(`"imported":false`)) {
		t.Fatalf("HTTP batch: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestWorkoutUUIDIngestHTTPAcceptAndStatus(t *testing.T) {
	f := setup(t)
	workoutID := syncing.NewID()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)
	server := httpapi.New(f.s, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	post := func(id string, body []byte) *httptest.ResponseRecorder {
		var wire bytes.Buffer
		writer := multipart.NewWriter(&wire)
		part, err := writer.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="workout.json"`},
			"Content-Type":        {"application/json"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(body); err != nil {
			t.Fatal(err)
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v2/sync/workout-ingests/"+id, &wire)
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, req)
		return recorder
	}
	status := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/v2/sync/workout-ingests/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+f.enrollment.Token)
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, req)
		return recorder
	}

	first := post(workoutID, raw)
	if first.Code != 200 {
		t.Fatalf("POST: %d %s", first.Code, first.Body.String())
	}
	var accepted syncing.WorkoutIngestReceipt
	if err := json.Unmarshal(first.Body.Bytes(), &accepted); err != nil ||
		accepted.IngestStatus != "accepted" || accepted.WorkoutID != workoutID {
		t.Fatalf("acceptance body: %v %s", err, first.Body.String())
	}
	if replay := post(workoutID, raw); replay.Code != 200 {
		t.Fatalf("replay POST: %d %s", replay.Code, replay.Body.String())
	} else {
		var receipt syncing.WorkoutIngestReceipt
		if err := json.Unmarshal(replay.Body.Bytes(), &receipt); err != nil ||
			!receipt.AcceptedAt.Equal(accepted.AcceptedAt) {
			t.Fatalf("replay acceptance changed: %v %s", err, replay.Body.String())
		}
	}
	if mismatch := post(syncing.NewID(), raw); mismatch.Code != 422 ||
		!bytes.Contains(mismatch.Body.Bytes(), []byte(`"workout_ingest_mismatch"`)) {
		t.Fatalf("path/body mismatch: %d %s", mismatch.Code, mismatch.Body.String())
	}

	before := status(workoutID)
	if before.Code != 200 || !bytes.Contains(before.Body.Bytes(), []byte(`"ingestStatus":"accepted"`)) {
		t.Fatalf("status before worker: %d %s", before.Code, before.Body.String())
	}
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("worker: %+v", outcome)
	}
	after := status(workoutID)
	if after.Code != 200 {
		t.Fatalf("status after worker: %d %s", after.Code, after.Body.String())
	}
	var committed syncing.WorkoutIngestStatus
	if err := json.Unmarshal(after.Body.Bytes(), &committed); err != nil {
		t.Fatal(err)
	}
	if committed.IngestStatus != "committed" || committed.AnalysisStatus != "queued" ||
		len(committed.AnalysisJobIDs) != 0 || committed.CommitRevision == nil {
		t.Fatalf("committed status: %+v", committed)
	}
	conflicting := bytes.Replace(raw, []byte(`"durationUs":60000000`), []byte(`"durationUs":59000000`), 1)
	if accepted := post(workoutID, conflicting); accepted.Code != 200 {
		t.Fatalf("conflicting snapshot acceptance: %d %s", accepted.Code, accepted.Body.String())
	}
	if outcome := processIngest(t, f.s); outcome.Status != "rejected" || outcome.ErrorCode != "workout_identity_conflict" {
		t.Fatalf("conflicting snapshot outcome: %+v", outcome)
	}
	if replay := post(workoutID, conflicting); replay.Code != 409 ||
		!bytes.Contains(replay.Body.Bytes(), []byte(`"code":"workout_identity_conflict"`)) {
		t.Fatalf("rejected snapshot replay: %d %s", replay.Code, replay.Body.String())
	}
	if replay := post(workoutID, raw); replay.Code != 200 || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("committed snapshot replay: %d %s", replay.Code, replay.Body.String())
	}
	missing := status(syncing.NewID())
	if missing.Code != 404 || !bytes.Contains(missing.Body.Bytes(), []byte(`"workout_ingest_not_found"`)) {
		t.Fatalf("missing status: %d %s", missing.Code, missing.Body.String())
	}
}

func TestWorkoutUUIDIngestUsesTransactionLocalIdleBudget(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.s.Pool.Exec(ctx, `
		CREATE FUNCTION check_workout_idle_budget() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF current_setting('idle_in_transaction_session_timeout')::interval <
				current_setting('transaction_timeout')::interval OR
				current_setting('idle_in_transaction_session_timeout')::interval <= interval '5 seconds' THEN
				RAISE EXCEPTION 'workout import idle budget too short';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER check_workout_idle_budget BEFORE INSERT ON workouts
			FOR EACH ROW EXECUTE FUNCTION check_workout_idle_budget();
	`); err != nil {
		t.Fatal(err)
	}
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, syncing.NewID(), 121)
	acceptIngest(t, f, f.p, raw)
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("workout import: %+v", outcome)
	}
	var idleBudget string
	if err := f.s.Pool.QueryRow(ctx, `SHOW idle_in_transaction_session_timeout`).Scan(&idleBudget); err != nil || idleBudget != "5s" {
		t.Fatalf("pool idle budget after commit: %q %v", idleBudget, err)
	}
}

func TestWorkoutUUIDIngestDatasetScoped(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	workoutID := syncing.NewID()
	rawA := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)
	acceptIngest(t, f, f.p, rawA)
	if outcome := processIngest(t, f.s); outcome.Status != "committed" {
		t.Fatalf("dataset A worker: %+v", outcome)
	}

	credential := preparedCredential(t)
	result, err := admin.NewDataset(ctx, f.s.Pool, newDatasetRequest(f), credential)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.s.Authenticate(ctx, credential.Token)
	if err != nil {
		t.Fatal(err)
	}
	if b.DatasetID != result.Enrollment.DatasetID || b.DatasetID == f.p.DatasetID {
		t.Fatalf("dataset B identity: %+v", b)
	}
	if _, err = f.s.WorkoutIngest(ctx, b, workoutID); err == nil {
		t.Fatal("dataset B sees dataset A ingest status")
	} else {
		requireSyncCode(t, err, "workout_ingest_not_found")
	}
	// The same UUID is a fresh identity in dataset B, not an already-imported
	// duplicate of dataset A.
	rawB := ingestRaw(t, b.DatasetID, credential.DatasetEpoch, credential.CollectorEpoch, workoutID, 144)
	receipt := acceptIngest(t, f, b, rawB)
	if receipt.IngestStatus != "accepted" {
		t.Fatalf("dataset B acceptance: %+v", receipt)
	}
	var outcome syncing.WorkoutIngestOutcome
	for i := 0; i < 5; i++ {
		outcome = processIngest(t, f.s)
		if outcome.WorkoutID == workoutID {
			break
		}
	}
	if outcome.Status != "committed" {
		t.Fatalf("dataset B worker: %+v", outcome)
	}
	if status := ingestStatus(t, f.s, b, workoutID); status.IngestStatus != "committed" {
		t.Fatalf("dataset B status: %+v", status)
	}
	if got := countFor(t, f.s, "workouts", b.DatasetID, workoutID); got != 1 {
		t.Fatalf("dataset B workouts=%d", got)
	}
}

func TestWorkoutUUIDIngestLeaseRecoveryAndInvalidRaw(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	leased := syncing.NewID()
	acceptIngest(t, f, f.p, ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, leased, 121))

	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET attempts=1,
		lease_until=clock_timestamp()+interval '1 hour' WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, leased); err != nil {
		t.Fatal(err)
	}
	if outcome, err := f.s.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
		t.Fatalf("valid lease was claimed: %+v %v", outcome, err)
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET attempts=$3 WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, leased, syncing.WorkoutIngestAttempts); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.RecoverExpiredWorkoutIngests(ctx); err != nil || n != 0 {
		t.Fatalf("recovery touched live final lease: %d %v", n, err)
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET
		lease_until=clock_timestamp()-interval '1 second' WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, leased); err != nil {
		t.Fatal(err)
	}
	if outcome, err := f.s.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
		t.Fatalf("expired final lease was reclaimed: %+v %v", outcome, err)
	}
	if n, err := f.s.RecoverExpiredWorkoutIngests(ctx); err != nil || n != 1 {
		t.Fatalf("recovery: %d %v", n, err)
	}
	status := ingestStatus(t, f.s, f.p, leased)
	if status.IngestStatus != "rejected" || status.ErrorCode != "processing_attempts_exhausted" {
		t.Fatalf("exhausted status: %+v", status)
	}
	if raw, state, attempts, _ := ingestRow(t, f.s, f.p.DatasetID, leased); raw == nil || state != "rejected" || attempts != syncing.WorkoutIngestAttempts {
		t.Fatalf("exhausted row: state=%s attempts=%d raw=%v", state, attempts, raw)
	}

	invalidID := syncing.NewID()
	invalidRaw := []byte(`{"protocolVersion":6}`)
	envelope := syncing.WorkoutIngestEnvelope{DatasetID: f.p.DatasetID, DatasetEpoch: f.enrollment.DatasetEpoch,
		CollectorEpoch: f.enrollment.CollectorEpoch, WorkoutID: invalidID, ProtocolVersion: 6}
	if _, err := f.s.AcceptWorkoutIngest(ctx, f.p, envelope, invalidRaw); err != nil {
		t.Fatal(err)
	}
	outcomes := processAllIngests(t, f.s)
	if len(outcomes) != 1 || outcomes[0].Status != "rejected" || outcomes[0].ErrorCode != "unsupported_payload" {
		t.Fatalf("invalid raw outcome: %+v", outcomes)
	}
	if raw, state, _, _ := ingestRow(t, f.s, f.p.DatasetID, invalidID); raw == nil || state != "rejected" {
		t.Fatalf("invalid raw row: state=%s raw=%v", state, raw)
	}
	if status := ingestStatus(t, f.s, f.p, invalidID); status.ErrorCode != "unsupported_payload" {
		t.Fatalf("invalid raw status: %+v", status)
	}

	mismatched := syncing.NewID()
	foreignRaw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, syncing.NewID(), 121)
	mismatchEnvelope := ingestEnvelope(t, foreignRaw)
	mismatchEnvelope.WorkoutID = mismatched
	if _, err := f.s.AcceptWorkoutIngest(ctx, f.p, mismatchEnvelope, foreignRaw); err != nil {
		t.Fatal(err)
	}
	outcomes = processAllIngests(t, f.s)
	if len(outcomes) != 1 || outcomes[0].Status != "rejected" || outcomes[0].ErrorCode != "workout_ingest_mismatch" {
		t.Fatalf("mismatched outcome: %+v", outcomes)
	}
	if countFor(t, f.s, "workouts", f.p.DatasetID, mismatched) != 0 {
		t.Fatal("mismatched raw wrote a workout")
	}
}

func TestWorkoutUUIDIngestWorkerFenced(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	workoutID := syncing.NewID()
	acceptIngest(t, f, f.p, ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121))
	if _, err := f.s.Pool.Exec(ctx, `UPDATE collector_leases SET collector_epoch=gen_random_uuid()
		WHERE dataset_id=$1 AND device_id=$2`, f.p.DatasetID, f.p.DeviceID); err != nil {
		t.Fatal(err)
	}
	outcome := processIngest(t, f.s)
	if outcome.Status != "rejected" || outcome.ErrorCode != "collector_fenced" {
		t.Fatalf("fenced worker: %+v", outcome)
	}
	if countFor(t, f.s, "workouts", f.p.DatasetID, workoutID) != 0 ||
		countFor(t, f.s, "workout_samples", f.p.DatasetID, workoutID) != 0 {
		t.Fatal("fenced worker wrote facts")
	}
	if status := ingestStatus(t, f.s, f.p, workoutID); status.IngestStatus != "rejected" || status.ErrorCode != "collector_fenced" {
		t.Fatalf("fenced status: %+v", status)
	}
	if raw, state, _, _ := ingestRow(t, f.s, f.p.DatasetID, workoutID); raw == nil || state != "rejected" {
		t.Fatalf("fenced row: state=%s raw=%v", state, raw)
	}
}

func runtimeRoles(t *testing.T, f *fixture) (api, worker *postgres.Store, workerRole string) {
	t.Helper()
	ctx := context.Background()
	suffix := strings.ReplaceAll(syncing.NewID(), "-", "")
	apiRole, workerRole := "rai_api_"+suffix, "rai_worker_"+suffix
	raw, err := os.ReadFile("../../../deploy/postgres/roles.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.ReplaceAll(strings.ReplaceAll(string(raw), "rai_api", apiRole), "rai_worker", workerRole)
	if _, err = f.s.Pool.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Removing runtime grants on a year of synthetic artifacts can exceed
		// the online 2 s statement budget. Give only test teardown an admin
		// transaction budget; runtime reads retain their production settings.
		tx, e := f.s.Pool.Begin(context.Background())
		if e != nil {
			t.Error(e)
			return
		}
		defer tx.Rollback(context.Background())
		if _, e = tx.Exec(context.Background(), "SET LOCAL statement_timeout='30s'"); e != nil {
			t.Error(e)
			return
		}
		if _, e = tx.Exec(context.Background(), "DROP OWNED BY "+pgx.Identifier{apiRole}.Sanitize()+", "+
			pgx.Identifier{workerRole}.Sanitize()+"; DROP ROLE "+pgx.Identifier{apiRole}.Sanitize()+", "+
			pgx.Identifier{workerRole}.Sanitize()); e != nil {
			t.Error(e)
			return
		}
		if e = tx.Commit(context.Background()); e != nil {
			t.Error(e)
		}
	})
	open := func(role string) *postgres.Store {
		dsn := f.s.Pool.Config().ConnString()
		sep := "&"
		if !strings.Contains(dsn, "?") {
			sep = "?"
		}
		s, e := postgres.Open(ctx, dsn+sep+"options=-crole%3D"+role, 2)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(s.Pool.Close)
		return s
	}
	api, worker = open(apiRole), open(workerRole)
	if err = api.RuntimeRoleSafe(ctx); err != nil {
		t.Fatal(err)
	}
	if err = worker.RuntimeRoleSafe(ctx); err != nil {
		t.Fatal(err)
	}
	return api, worker, workerRole
}

func TestWorkoutUUIDIngestRestrictedRuntimeRoles(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	api, worker, _ := runtimeRoles(t, f)
	workoutID := syncing.NewID()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, 121)
	body, err := api.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, raw), raw)
	if err != nil {
		t.Fatalf("API role acceptance: %v", err)
	}
	var receipt syncing.WorkoutIngestReceipt
	if err = json.Unmarshal(body, &receipt); err != nil || receipt.IngestStatus != "accepted" {
		t.Fatalf("API receipt: %v %s", err, body)
	}
	if _, err = api.ProcessNextWorkoutIngest(ctx); err == nil {
		t.Fatal("API role claimed ingest work")
	}
	outcome, err := worker.ProcessNextWorkoutIngest(ctx)
	if err != nil || !outcome.Claimed || outcome.Status != "committed" {
		t.Fatalf("worker role process: %+v %v", outcome, err)
	}
	status, err := api.WorkoutIngest(ctx, f.p, workoutID)
	if err != nil || status.IngestStatus != "committed" || len(status.AnalysisJobIDs) != 0 {
		t.Fatalf("API status: %+v %v", status, err)
	}
	if count(t, f, "health_samples") != 1 || count(t, f, "workout_samples") != 1 || count(t, f, "workouts") != 1 {
		t.Fatal("restricted worker facts missing")
	}
	fresh := syncing.NewID()
	freshRaw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, fresh, 122)
	if _, err = worker.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, freshRaw), freshRaw); err == nil {
		t.Fatal("worker role accepted a new ingest")
	}
}

func TestWorkoutUUIDIngestTransientRetryLimit(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	api, worker, workerRole := runtimeRoles(t, f)
	failing := syncing.NewID()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, failing, 121)
	first := acceptIngest(t, f, f.p, raw)
	newer := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, failing, 121, 130)
	acceptIngest(t, f, f.p, newer)
	if _, err := f.s.Pool.Exec(ctx, "REVOKE INSERT ON health_samples FROM "+pgx.Identifier{workerRole}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt < syncing.WorkoutIngestAttempts; attempt++ {
		outcome := processIngest(t, worker)
		if outcome.Status != "retry" || outcome.ErrorCode != "processing_failed" || outcome.Attempts != attempt {
			t.Fatalf("attempt %d: %+v", attempt, outcome)
		}
		var waitSeconds float64
		if err := f.s.Pool.QueryRow(ctx, `SELECT extract(epoch FROM next_attempt_at-clock_timestamp())::float8 FROM workout_ingests
			WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`, f.p.DatasetID, failing, raw).Scan(&waitSeconds); err != nil {
			t.Fatal(err)
		}
		if want := syncing.WorkoutIngestRetryDelay(attempt).Seconds(); waitSeconds > want || waitSeconds < want-10 {
			t.Fatalf("attempt %d retry wait %.1fs, want about %.0fs", attempt, waitSeconds, want)
		}
		// Postpone the first snapshot to verify that a due newer one waits.
		if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET next_attempt_at=clock_timestamp()+interval '1 hour'
			WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`, f.p.DatasetID, failing, raw); err != nil {
			t.Fatal(err)
		}
		if outcome, err := worker.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
			t.Fatalf("newer snapshot skipped retrying snapshot: %+v %v", outcome, err)
		}
		if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET next_attempt_at=clock_timestamp()
			WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`, f.p.DatasetID, failing, raw); err != nil {
			t.Fatal(err)
		}
	}
	outcome := processIngest(t, worker)
	if outcome.Status != "rejected" || outcome.ErrorCode != "processing_attempts_exhausted" || outcome.Attempts != syncing.WorkoutIngestAttempts {
		t.Fatalf("final attempt: %+v", outcome)
	}
	var stored []byte
	var state, code string
	var settled bool
	if err := f.s.Pool.QueryRow(ctx, `SELECT raw_json,state,error_code,finished_at IS NOT NULL AND lease_until IS NULL
		FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`,
		f.p.DatasetID, failing, raw).Scan(&stored, &state, &code, &settled); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, raw) || state != "rejected" || code != outcome.ErrorCode || !settled {
		t.Fatalf("exhausted snapshot: state=%s code=%s settled=%v exact=%v", state, code, settled, bytes.Equal(stored, raw))
	}
	if count(t, f, "workouts") != 0 || count(t, f, "workout_samples") != 0 ||
		count(t, f, "workout_imports") != 0 {
		t.Fatal("failed ingest left facts or an import receipt")
	}
	if _, err := f.s.Pool.Exec(ctx, "GRANT INSERT ON health_samples TO "+pgx.Identifier{workerRole}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if outcome := processIngest(t, worker); outcome.Status != "committed" || outcome.Attempts != 1 {
		t.Fatalf("newer snapshot: %+v", outcome)
	}
	if countFor(t, f.s, "workout_samples", f.p.DatasetID, failing) != 2 {
		t.Fatal("newer snapshot did not commit both samples")
	}
	// An exact re-upload through the restricted API role queues the stored
	// bytes again under the original receipt; attempts restart.
	body, err := api.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, raw), raw)
	if err != nil {
		t.Fatalf("exhausted snapshot replay: %v", err)
	}
	var replay syncing.WorkoutIngestReceipt
	if err = json.Unmarshal(body, &replay); err != nil || replay.IngestStatus != "accepted" || !replay.AcceptedAt.Equal(first.AcceptedAt) {
		t.Fatalf("reactivated receipt: %+v (first %+v) %v", replay, first, err)
	}
	if err := f.s.Pool.QueryRow(ctx, `SELECT state,COALESCE(error_code,''),finished_at IS NULL AND lease_until IS NULL AND attempts=0
		FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$2 AND payload_sha256=sha256($3::bytea)`,
		f.p.DatasetID, failing, raw).Scan(&state, &code, &settled); err != nil {
		t.Fatal(err)
	}
	if state != "accepted" || code != "" || !settled {
		t.Fatalf("reactivated row: state=%s code=%s reset=%v", state, code, settled)
	}
	if outcome := processIngest(t, worker); outcome.Status != "committed" || outcome.Attempts != 1 {
		t.Fatalf("reactivated snapshot: %+v", outcome)
	}
	if countFor(t, f.s, "workout_samples", f.p.DatasetID, failing) != 2 {
		t.Fatal("reactivated subset snapshot changed the committed samples")
	}
	if ingestRowCount(t, f.s, f.p.DatasetID) != 2 {
		t.Fatal("reactivation inserted a new snapshot row")
	}
	// Replaying a committed snapshot keeps returning the original receipt.
	if again := acceptIngest(t, f, f.p, raw); again.IngestStatus != "accepted" || !again.AcceptedAt.Equal(first.AcceptedAt) {
		t.Fatalf("committed replay: %+v", again)
	}
	if outcome, err := worker.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
		t.Fatalf("committed snapshot was reopened: %+v %v", outcome, err)
	}
}

func TestWorkoutUUIDIngestContentRejectionReplayStaysFinal(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	mismatched := syncing.NewID()
	foreignRaw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, syncing.NewID(), 121)
	envelope := ingestEnvelope(t, foreignRaw)
	envelope.WorkoutID = mismatched
	if _, err := f.s.AcceptWorkoutIngest(ctx, f.p, envelope, foreignRaw); err != nil {
		t.Fatal(err)
	}
	if outcome := processIngest(t, f.s); outcome.Status != "rejected" || outcome.ErrorCode != "workout_ingest_mismatch" {
		t.Fatalf("content rejection: %+v", outcome)
	}
	var rejection *syncing.Error
	if body, err := f.s.AcceptWorkoutIngest(ctx, f.p, envelope, foreignRaw); body != nil ||
		!errors.As(err, &rejection) || rejection.Status != 409 || rejection.Code != "workout_ingest_mismatch" {
		t.Fatalf("content rejection replay: %s %v", body, err)
	}
	// The database function enforces the same code list on its own.
	var reopened bool
	if err := f.s.Pool.QueryRow(ctx, `SELECT rai_reactivate_workout_ingest($1,$2,sha256($3::bytea))`,
		f.p.DatasetID, mismatched, foreignRaw).Scan(&reopened); err != nil || reopened {
		t.Fatalf("function reopened a content rejection: %v %v", reopened, err)
	}
	if n, err := f.s.RequeueWorkoutIngests(ctx, f.p.DatasetID, "workout_ingest_mismatch", true); err == nil {
		t.Fatalf("operator requeued a content rejection: %+v", n)
	}
	if outcome, err := f.s.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
		t.Fatalf("content rejection was reopened: %+v %v", outcome, err)
	}
}

// exhaustIngest accepts a snapshot and records it as the server's processing
// failure, as the worker does after the last transient attempt.
func exhaustIngest(t *testing.T, f *fixture, workoutID string, value float64) []byte {
	t.Helper()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, workoutID, value)
	acceptIngest(t, f, f.p, raw)
	if _, err := f.s.Pool.Exec(context.Background(), `UPDATE workout_ingests SET state='rejected',error_code=$3,
		attempts=$4,finished_at=clock_timestamp(),lease_until=NULL WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, workoutID, syncing.WorkoutIngestAttemptsExhausted, syncing.WorkoutIngestAttempts); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestWorkoutUUIDIngestReactivationRespectsBacklogAndDeletion(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	exhausted := syncing.NewID()
	raw := exhaustIngest(t, f, exhausted, 121)
	// Fill the parse backlog with synthetic pending snapshots.
	if _, err := f.s.Pool.Exec(ctx, `INSERT INTO workout_ingests(dataset_id,workout_uuid,raw_json,payload_bytes,payload_sha256,
		device_id,dataset_epoch,collector_epoch,state,accepted_at,next_attempt_at)
		SELECT dataset_id,gen_random_uuid(),convert_to(g::text,'UTF8'),octet_length(convert_to(g::text,'UTF8')),
			sha256(convert_to(g::text,'UTF8')),device_id,dataset_epoch,collector_epoch,'accepted',clock_timestamp(),
			clock_timestamp()+interval '1 hour'
		FROM workout_ingests, generate_series(1,$3) g WHERE dataset_id=$1 AND workout_uuid=$2`,
		f.p.DatasetID, exhausted, syncing.MaxWorkoutIngestBacklog); err != nil {
		t.Fatal(err)
	}
	var full *syncing.Error
	if body, err := f.s.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, raw), raw); body != nil ||
		!errors.As(err, &full) || full.Status != 429 || full.Code != "workout_ingest_backlog_exceeded" {
		t.Fatalf("reactivation over quota: %s %v", body, err)
	}
	if _, state, _, _ := ingestRow(t, f.s, f.p.DatasetID, exhausted); state != "rejected" {
		t.Fatalf("over-quota replay changed the row: %s", state)
	}
	plan, err := f.s.RequeueWorkoutIngests(ctx, f.p.DatasetID, syncing.WorkoutIngestAttemptsExhausted, true)
	if err != nil || plan.Eligible != 1 || plan.Requeued != 0 || plan.Remaining != 1 || plan.Applied {
		t.Fatalf("operator requeue over quota: %+v %v", plan, err)
	}
	if _, err = f.s.Pool.Exec(ctx, `DELETE FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid<>$2`, f.p.DatasetID, exhausted); err != nil {
		t.Fatal(err)
	}
	// A Workout deletion always wins over a reactivation.
	deleted := syncing.NewID()
	deletedRaw := exhaustIngest(t, f, deleted, 122)
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO entity_tombstones(dataset_id,sample_type,sample_uuid,deleted_rev,reason)
		VALUES($1,$2,$3,1,'explicit_delete')`, f.p.DatasetID, syncing.WorkoutType, deleted); err != nil {
		t.Fatal(err)
	}
	var gone *syncing.Error
	if body, err := f.s.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, deletedRaw), deletedRaw); body != nil ||
		!errors.As(err, &gone) || gone.Code != "workout_deleted" {
		t.Fatalf("deleted replay: %s %v", body, err)
	}
	dry, err := f.s.RequeueWorkoutIngests(ctx, f.p.DatasetID, syncing.WorkoutIngestAttemptsExhausted, false)
	if err != nil || dry.Eligible != 1 || dry.Requeued != 1 || dry.Applied {
		t.Fatalf("operator dry run: %+v %v", dry, err)
	}
	if _, state, _, _ := ingestRow(t, f.s, f.p.DatasetID, exhausted); state != "rejected" {
		t.Fatalf("dry run changed the row: %s", state)
	}
	applied, err := f.s.RequeueWorkoutIngests(ctx, f.p.DatasetID, syncing.WorkoutIngestAttemptsExhausted, true)
	if err != nil || applied.Eligible != 1 || applied.Requeued != 1 || applied.Remaining != 0 || !applied.Applied {
		t.Fatalf("operator requeue: %+v %v", applied, err)
	}
	outcomes := processAllIngests(t, f.s)
	if len(outcomes) != 1 || outcomes[0].WorkoutID != exhausted || outcomes[0].Status != "committed" {
		t.Fatalf("requeued processing: %+v", outcomes)
	}
	if status := ingestStatus(t, f.s, f.p, deleted); status.IngestStatus != "deleted" || status.Imported {
		t.Fatalf("deleted Workout status: %+v", status)
	}
}

func TestWorkoutUUIDIngestCommitsAfterTransientFailure(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	_, worker, workerRole := runtimeRoles(t, f)
	recovered := syncing.NewID()
	recoveredRaw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, recovered, 131)
	if _, err := f.s.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, recoveredRaw), recoveredRaw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(ctx, "REVOKE INSERT ON health_samples FROM "+pgx.Identifier{workerRole}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	outcome, err := worker.ProcessNextWorkoutIngest(ctx)
	if err != nil || outcome.Status != "retry" {
		t.Fatalf("first transient attempt: %+v %v", outcome, err)
	}
	if _, err = f.s.Pool.Exec(ctx, "GRANT INSERT ON health_samples TO "+pgx.Identifier{workerRole}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Pool.Exec(ctx, `UPDATE workout_ingests SET next_attempt_at=clock_timestamp()
		WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, recovered); err != nil {
		t.Fatal(err)
	}
	outcome, err = worker.ProcessNextWorkoutIngest(ctx)
	if err != nil || outcome.Status != "committed" {
		t.Fatalf("recovered attempt: %+v %v", outcome, err)
	}
	if status := ingestStatus(t, f.s, f.p, recovered); status.IngestStatus != "committed" || status.AnalysisStatus != "queued" {
		t.Fatalf("recovered status: %+v", status)
	}
	if countFor(t, f.s, "workouts", f.p.DatasetID, recovered) != 1 {
		t.Fatal("recovered ingest missing workout")
	}
}

func TestWorkoutUUIDIngestRecoversUnleasedExhaustedSnapshot(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := syncing.NewID()
	raw := ingestRaw(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121)
	acceptIngest(t, f, f.p, raw)
	if _, err := f.s.Pool.Exec(ctx, `UPDATE workout_ingests
		SET attempts=$3, next_attempt_at=clock_timestamp()+interval '1 hour'
		WHERE dataset_id=$1 AND workout_uuid=$2`, f.p.DatasetID, id, syncing.WorkoutIngestAttempts+1); err != nil {
		t.Fatal(err)
	}
	newer := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121, 130)
	acceptIngest(t, f, f.p, newer)
	if outcome, err := f.s.ProcessNextWorkoutIngest(ctx); err != nil || outcome.Claimed {
		t.Fatalf("newer snapshot skipped accepted snapshot: %+v %v", outcome, err)
	}
	if n, err := f.s.RecoverExpiredWorkoutIngests(ctx); err != nil || n != 1 {
		t.Fatalf("recovery of exhausted snapshot without lease: %d %v", n, err)
	}
	if n, err := f.s.RecoverExpiredWorkoutIngests(ctx); err != nil || n != 0 {
		t.Fatalf("recovery was not idempotent: %d %v", n, err)
	}
	if outcome := processIngest(t, f.s); outcome.Status != "committed" || outcome.Attempts != 1 {
		t.Fatalf("newer snapshot after recovery: %+v", outcome)
	}
}

func TestWorkoutUUIDIngestMigrationRetainsLegacyFactsAndDeletionBarrier(t *testing.T) {
	ctx := context.Background()
	f := setupWithMigration(t, func(ctx context.Context, url string) error {
		db, err := sql.Open("pgx", url)
		if err != nil {
			return err
		}
		defer db.Close()
		provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
		if err != nil {
			return err
		}
		_, err = provider.UpTo(ctx, 72)
		return err
	})
	id := syncing.NewID()
	full := ingestRawSamples(t, f.p.DatasetID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch, id, 121, 130)
	first := bytes.Replace(full, []byte("[0,500000,121],"), nil, 1)
	b, err := syncing.DecodeWorkoutPayloadJSON(first)
	if err != nil || len(b.Samples) != 1 {
		t.Fatalf("legacy fixture decode: %v", err)
	}
	w, sample := b.Workout, b.Samples[0]
	wRaw, wHash := w.Canonical()
	_, sampleHash := sample.Canonical()
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO workouts(dataset_id,workout_uuid,event_start,event_end,activity_type,duration_us,
		source_bundle_id,content_sha256,entity_revision,payload)
		VALUES($1,$2,$3,$4,37,60000000,$5,$6,1,$7)`,
		f.p.DatasetID, id, time.UnixMicro(*w.StartUs), time.UnixMicro(*w.EndUs), w.Source.BundleID, wHash, wRaw); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO health_samples(dataset_id,sample_uuid,sample_type,event_start,event_end,value_numeric,
		unit,source_bundle_id,content_sha256,entity_revision) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,1)`,
		f.p.DatasetID, sample.UUID, sample.Type, time.UnixMicro(*sample.StartUs), time.UnixMicro(*sample.EndUs),
		sample.Quantity.Value, sample.Quantity.Unit, sample.Source.BundleID, sampleHash); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO workout_samples(dataset_id,workout_uuid,sample_type,sample_uuid) VALUES($1,$2,$3,$4)`,
		f.p.DatasetID, id, sample.Type, sample.UUID); err != nil {
		t.Fatal(err)
	}
	var accepted time.Time
	if err = f.s.Pool.QueryRow(ctx, `INSERT INTO workout_ingests(dataset_id,workout_uuid,raw_json,payload_bytes,device_id,dataset_epoch,
		collector_epoch,state,accepted_at,next_attempt_at,finished_at,commit_revision)
		VALUES($1,$2,$3,octet_length($3::bytea),$4,$5,$6,'committed',now(),now(),now(),1)
		RETURNING accepted_at`, f.p.DatasetID, id, first, f.p.DeviceID, f.enrollment.DatasetEpoch, f.enrollment.CollectorEpoch).
		Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	// Pre-71 imports kept the wire payload in JSONB.
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO workout_imports(dataset_id,workout_uuid,bundle_sha256,payload,receipt)
		VALUES($1,$2,sha256($3::bytea),convert_from($3,'UTF8')::jsonb,'{}')`, f.p.DatasetID, id, first); err != nil {
		t.Fatal(err)
	}
	if err = admin.Migrate(ctx, f.s.Pool.Config().ConnString()); err != nil {
		t.Fatal(err)
	}
	if r := acceptIngest(t, f, f.p, first); !r.AcceptedAt.Equal(accepted) {
		t.Fatal("migration changed acceptance receipt")
	}
	acceptIngest(t, f, f.p, full)
	if o := processIngest(t, f.s); o.Status != "committed" || count(t, f, "workout_samples") != 2 {
		t.Fatalf("legacy sample was duplicated or supplement rejected: %+v", o)
	}
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO entity_tombstones(dataset_id,sample_type,sample_uuid,deleted_rev,reason)
		VALUES($1,$2,$3,2,'synthetic');`, f.p.DatasetID, sample.Type, sample.UUID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Pool.Exec(ctx, `DELETE FROM health_samples WHERE dataset_id=$1 AND sample_type=$2 AND sample_uuid=$3`,
		f.p.DatasetID, sample.Type, sample.UUID); err != nil {
		t.Fatal(err)
	}
	acceptIngest(t, f, f.p, append(full, ' '))
	if o := processIngest(t, f.s); o.ErrorCode != "workout_legacy_child_deleted" || count(t, f, "workout_samples") != 1 {
		t.Fatalf("legacy deletion barrier was bypassed: %+v", o)
	}

	// Explicit root deletion clears all snapshot bodies and fences new uploads.
	if _, err = f.s.Pool.Exec(ctx, `INSERT INTO entity_tombstones(dataset_id,sample_type,sample_uuid,deleted_rev,reason)
		VALUES($1,$2,$3,3,'synthetic')`, f.p.DatasetID, syncing.WorkoutType, id); err != nil {
		t.Fatal(err)
	}
	var retained int
	if err = f.s.Pool.QueryRow(ctx, `SELECT count(*) FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$2 AND raw_json IS NOT NULL`,
		f.p.DatasetID, id).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("root deletion left raw bodies: %d %v", retained, err)
	}
	_, err = f.s.AcceptWorkoutIngest(ctx, f.p, ingestEnvelope(t, full), full)
	requireSyncCode(t, err, "workout_deleted")
}
