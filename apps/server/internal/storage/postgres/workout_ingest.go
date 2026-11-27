package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"rai/server/internal/syncing"

	"github.com/jackc/pgx/v5"
)

// AcceptWorkoutIngest queues an immutable snapshot without taking the dataset
// row lock. The worker validates and projects facts in its own transaction.
func (s *Store) AcceptWorkoutIngest(ctx context.Context, p syncing.Principal, envelope syncing.WorkoutIngestEnvelope, raw []byte) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > syncing.MaxWorkoutBundleBytes {
		return nil, syncing.Fail(413, "bundle_too_large")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Serialize byte accounting across API processes without blocking the
	// worker's dataset row lock.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rai.workout_ingest:'||$1, 0))`, p.DatasetID); err != nil {
		return nil, err
	}

	var actualEpoch, collectorEpoch string
	var retired, canCollect bool
	err = tx.QueryRow(ctx, `SELECT d.epoch::text, d.retired_at IS NOT NULL,
		COALESCE((SELECT l.collector_epoch::text FROM collector_leases l
			WHERE l.dataset_id=d.id AND l.device_id=$2), ''),
		EXISTS(SELECT 1 FROM devices dv WHERE dv.dataset_id=d.id AND dv.id=$2
			AND dv.can_collect AND dv.revoked_at IS NULL)
		FROM datasets d WHERE d.id=$1`, p.DatasetID, p.DeviceID).
		Scan(&actualEpoch, &retired, &collectorEpoch, &canCollect)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, syncing.Fail(403, "dataset_forbidden")
	}
	if err != nil {
		return nil, err
	}
	if retired {
		return nil, syncing.Fail(409, "dataset_retired")
	}
	if !canCollect || collectorEpoch == "" {
		return nil, syncing.Fail(409, "collector_fenced")
	}
	if envelope.DatasetID != p.DatasetID {
		return nil, syncing.Fail(403, "dataset_forbidden")
	}
	if envelope.DatasetEpoch != actualEpoch {
		return nil, syncing.Fail(409, "dataset_epoch_changed")
	}
	if envelope.CollectorEpoch != collectorEpoch {
		return nil, syncing.Fail(409, "collector_fenced")
	}

	digest := sha256.Sum256(raw)
	var deleted, legacyImport bool
	var acceptedAt *time.Time
	var state, errorCode string
	err = tx.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM entity_tombstones WHERE dataset_id=$1 AND sample_type=$2 AND sample_uuid=$3),
		i.accepted_at, COALESCE(i.state,''), COALESCE(i.error_code,''),
		EXISTS(SELECT 1 FROM workouts WHERE dataset_id=$1 AND workout_uuid=$3)
			AND NOT EXISTS(SELECT 1 FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$3)
		FROM (SELECT 1) AS one
		LEFT JOIN workout_ingests i ON i.dataset_id=$1 AND i.workout_uuid=$3 AND i.payload_sha256=$4`,
		p.DatasetID, syncing.WorkoutType, envelope.WorkoutID, digest[:]).Scan(&deleted, &acceptedAt, &state, &errorCode, &legacyImport)
	if err != nil {
		return nil, err
	}
	if deleted {
		return nil, syncing.Fail(409, "workout_deleted")
	}
	if acceptedAt != nil {
		if state == "rejected" {
			if errorCode == "" {
				errorCode = "workout_ingest_rejected"
			}
			if !syncing.WorkoutIngestReactivatable(errorCode) {
				return nil, syncing.Fail(409, errorCode)
			}
			// The server, not the payload, failed. Queue the stored bytes
			// again under their original receipt.
			if err = workoutIngestBacklogRoom(ctx, tx, p.DatasetID, int64(len(raw))); err != nil {
				return nil, err
			}
			var reactivated bool
			if reactivated, err = reactivateWorkoutIngest(ctx, tx, p.DatasetID, envelope.WorkoutID, digest[:]); err != nil {
				return nil, err
			}
			if !reactivated {
				return nil, syncing.Fail(409, errorCode)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		return ingestAcceptedReceipt(envelope.WorkoutID, *acceptedAt)
	}
	if legacyImport {
		return nil, syncing.Fail(409, "workout_ingest_missing_receipt")
	}

	if err = workoutIngestBacklogRoom(ctx, tx, p.DatasetID, int64(len(raw))); err != nil {
		return nil, err
	}

	var insertedAt time.Time
	err = tx.QueryRow(ctx, `INSERT INTO workout_ingests(
		dataset_id,workout_uuid,raw_json,payload_bytes,payload_sha256,device_id,dataset_epoch,collector_epoch,
		state,accepted_at,next_attempt_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,'accepted',clock_timestamp(),clock_timestamp())
		RETURNING accepted_at`, p.DatasetID, envelope.WorkoutID, raw, int64(len(raw)), digest[:],
		p.DeviceID, envelope.DatasetEpoch, envelope.CollectorEpoch).Scan(&insertedAt)
	if err != nil {
		return nil, err
	}
	body, err := ingestAcceptedReceipt(envelope.WorkoutID, insertedAt)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return body, nil
}

// workoutIngestBacklogRoom enforces the parse backlog quota for one more
// queued snapshot of the given size. Callers hold the dataset ingest lock.
func workoutIngestBacklogRoom(ctx context.Context, tx pgx.Tx, dataset string, size int64) error {
	var pending int
	var pendingBytes int64
	if err := tx.QueryRow(ctx, `SELECT count(*), COALESCE(sum(payload_bytes),0) FROM workout_ingests
		WHERE dataset_id=$1 AND state='accepted'`, dataset).Scan(&pending, &pendingBytes); err != nil {
		return err
	}
	if pending >= syncing.MaxWorkoutIngestBacklog || pendingBytes+size > syncing.MaxWorkoutIngestBacklogBytes {
		return syncing.WorkoutIngestBacklogExceeded()
	}
	return nil
}

// reactivateWorkoutIngest queues one rejected snapshot again through
// rai_reactivate_workout_ingest: attempts restart and the row is due at once.
// Only reactivatable codes qualify, the raw bytes must still be stored and a
// Workout deletion always wins. The accepted_at receipt is unchanged. Callers
// hold the dataset ingest lock and check the quota.
func reactivateWorkoutIngest(ctx context.Context, tx pgx.Tx, dataset, workoutID string, digest []byte) (bool, error) {
	var reactivated bool
	err := tx.QueryRow(ctx, `SELECT rai_reactivate_workout_ingest($1,$2,$3)`, dataset, workoutID, digest).Scan(&reactivated)
	return reactivated, err
}

func ingestAcceptedReceipt(workoutID string, acceptedAt time.Time) (json.RawMessage, error) {
	body, err := json.Marshal(syncing.WorkoutIngestReceipt{WorkoutID: workoutID, IngestStatus: "accepted",
		AcceptedAt: acceptedAt.UTC()})
	if err != nil {
		return nil, err
	}
	return body, nil
}

// WorkoutIngest answers from one statement snapshot. Tombstone priority is
// checked before the ingest row, so a deletion is never hidden by an older
// acceptance or commit. Imported comes from the Workout fact row, not from the
// latest snapshot: a later snapshot that is still queued or was rejected does
// not make an imported Workout look unsent.
func (s *Store) WorkoutIngest(ctx context.Context, p syncing.Principal, workoutID string) (syncing.WorkoutIngestStatus, error) {
	if !syncing.ValidID(workoutID) {
		return syncing.WorkoutIngestStatus{}, syncing.Fail(422, "unsupported_payload")
	}
	var deleted bool
	var state *string
	var acceptedAt *time.Time
	var revision *int64
	var receipt []byte
	var errorCode *string
	var imported bool
	err := s.Pool.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM entity_tombstones t WHERE t.dataset_id=$1 AND t.sample_type=$2 AND t.sample_uuid=$3),
		i.state, i.accepted_at, i.commit_revision, i.commit_receipt, i.error_code,
		EXISTS(SELECT 1 FROM workouts w WHERE w.dataset_id=$1 AND w.workout_uuid=$3)
		FROM (SELECT 1) AS one
		LEFT JOIN LATERAL (SELECT state,accepted_at,commit_revision,commit_receipt,error_code
			FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=$3 ORDER BY id DESC LIMIT 1) i ON true`,
		p.DatasetID, syncing.WorkoutType, workoutID).
		Scan(&deleted, &state, &acceptedAt, &revision, &receipt, &errorCode, &imported)
	if err != nil {
		return syncing.WorkoutIngestStatus{}, err
	}
	if deleted {
		return syncing.WorkoutIngestStatus{WorkoutID: workoutID, IngestStatus: "deleted"}, nil
	}
	if state != nil {
		status := syncing.WorkoutIngestStatus{WorkoutID: workoutID, IngestStatus: *state, Imported: imported,
			AcceptedAt: acceptedAt}
		switch *state {
		case "committed":
			status.CommitRevision = revision
			status.AnalysisStatus = "not_required"
			status.AnalysisJobIDs = []string{}
			if len(receipt) > 0 {
				var parsed syncing.WorkoutImportReceipt
				if err = json.Unmarshal(receipt, &parsed); err != nil {
					return syncing.WorkoutIngestStatus{}, err
				}
				status.AnalysisStatus = parsed.AnalysisStatus
				status.AnalysisJobIDs = parsed.AnalysisJobIDs
				if status.CommitRevision == nil {
					value := parsed.CommitRevision
					status.CommitRevision = &value
				}
			}
		case "rejected":
			if errorCode != nil {
				status.ErrorCode = *errorCode
			}
		}
		return status, nil
	}
	if imported {
		return syncing.WorkoutIngestStatus{WorkoutID: workoutID, IngestStatus: "already_imported", Imported: true}, nil
	}
	return syncing.WorkoutIngestStatus{}, syncing.Fail(404, "workout_ingest_not_found")
}

// WorkoutIngestStatuses is the batch form of WorkoutIngest: one statement, one
// snapshot, answers in the order requested. Unknown UUIDs come back as
// "not_found" instead of failing the whole request.
func (s *Store) WorkoutIngestStatuses(ctx context.Context, p syncing.Principal, ids []string) ([]syncing.WorkoutIngestStatus, error) {
	rows, err := s.Pool.Query(ctx, `SELECT u.id::text,
		EXISTS(SELECT 1 FROM entity_tombstones t WHERE t.dataset_id=$1 AND t.sample_type=$2 AND t.sample_uuid=u.id),
		i.state, i.accepted_at, i.commit_revision, i.error_code,
		EXISTS(SELECT 1 FROM workouts w WHERE w.dataset_id=$1 AND w.workout_uuid=u.id)
		FROM unnest($3::uuid[]) WITH ORDINALITY AS u(id, ord)
		LEFT JOIN LATERAL (SELECT state,accepted_at,commit_revision,error_code
			FROM workout_ingests WHERE dataset_id=$1 AND workout_uuid=u.id ORDER BY id DESC LIMIT 1) i ON true
		ORDER BY u.ord`, p.DatasetID, syncing.WorkoutType, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]syncing.WorkoutIngestStatus, 0, len(ids))
	for rows.Next() {
		var id string
		var deleted, imported bool
		var state, errorCode *string
		var acceptedAt *time.Time
		var revision *int64
		if err = rows.Scan(&id, &deleted, &state, &acceptedAt, &revision, &errorCode, &imported); err != nil {
			return nil, err
		}
		status := syncing.WorkoutIngestStatus{WorkoutID: id}
		switch {
		case deleted:
			status.IngestStatus = "deleted"
		case state != nil:
			status.IngestStatus = *state
			status.Imported = imported
			status.AcceptedAt = acceptedAt
			if *state == "committed" {
				status.CommitRevision = revision
			}
			if *state == "rejected" && errorCode != nil {
				status.ErrorCode = *errorCode
			}
		case imported:
			status.IngestStatus = "already_imported"
			status.Imported = true
		default:
			status.IngestStatus = "not_found"
		}
		out = append(out, status)
	}
	return out, rows.Err()
}

type workoutIngestClaim struct {
	id             int64
	datasetID      string
	workoutID      string
	deviceID       string
	datasetEpoch   string
	collectorEpoch string
	attempts       int
	raw            []byte
}

func (s *Store) claimWorkoutIngest(ctx context.Context) (workoutIngestClaim, bool, error) {
	var claim workoutIngestClaim
	tx, err := s.begin(ctx)
	if err != nil {
		return claim, false, err
	}
	defer tx.Rollback(ctx)
	leaseSeconds := int64(syncing.WorkoutIngestLease / time.Second)
	err = tx.QueryRow(ctx, `WITH candidate AS (
		SELECT q.id FROM workout_ingests q
		WHERE q.state='accepted' AND raw_json IS NOT NULL
			AND q.attempts < $2
			AND next_attempt_at <= clock_timestamp()
			AND (lease_until IS NULL OR lease_until <= clock_timestamp())
			AND NOT EXISTS (SELECT 1 FROM workout_ingests earlier
				WHERE earlier.dataset_id=q.dataset_id AND earlier.workout_uuid=q.workout_uuid
					AND earlier.state='accepted' AND earlier.id<q.id)
		ORDER BY q.next_attempt_at, q.id
		FOR UPDATE SKIP LOCKED
		LIMIT 1
	)
	UPDATE workout_ingests i
	SET lease_until=clock_timestamp()+$1::bigint*interval '1 second', attempts=i.attempts+1
	FROM candidate c
	WHERE i.id=c.id
	RETURNING i.id, i.dataset_id::text, i.workout_uuid::text, i.raw_json, i.device_id::text,
		i.dataset_epoch::text, i.collector_epoch::text, i.attempts`, leaseSeconds, syncing.WorkoutIngestAttempts).
		Scan(&claim.id, &claim.datasetID, &claim.workoutID, &claim.raw, &claim.deviceID,
			&claim.datasetEpoch, &claim.collectorEpoch, &claim.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	if err != nil {
		return claim, false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return claim, false, err
	}
	return claim, true, nil
}

// ProcessNextWorkoutIngest is the worker's single parse slot. It claims one
// due row, decodes and imports the stored bytes, and finishes the ingest row in
// the same fact transaction. The caller decides when to poll again.
func (s *Store) ProcessNextWorkoutIngest(ctx context.Context) (syncing.WorkoutIngestOutcome, error) {
	claim, ok, err := s.claimWorkoutIngest(ctx)
	if err != nil || !ok {
		return syncing.WorkoutIngestOutcome{}, err
	}
	outcome := syncing.WorkoutIngestOutcome{Claimed: true, WorkoutID: claim.workoutID, Attempts: claim.attempts}
	processCtx, cancel := context.WithTimeout(ctx, syncing.WorkoutIngestProcessingBudget)
	defer cancel()
	code, permanent := s.processWorkoutIngest(processCtx, claim)
	if code == "" {
		outcome.Status = "committed"
		return outcome, nil
	}
	outcome.ErrorCode = code
	if code == "workout_ingest_lease_lost" {
		outcome.Status = "lease_lost"
		return outcome, nil
	}
	if ctx.Err() != nil && !permanent {
		// The Worker is stopping (a deploy or restart), not this import
		// failing: hand the row back as it was claimed, so a shutdown neither
		// spends one of the six attempts nor schedules a back-off.
		released, err := s.releaseWorkoutIngest(ctx, claim)
		if err != nil {
			return outcome, err
		}
		outcome.Status, outcome.ErrorCode = "released", ""
		if !released {
			outcome.Status = "lease_lost"
		}
		return outcome, nil
	}
	state, status := "rejected", "rejected"
	var next time.Time
	switch {
	case !permanent && claim.attempts < syncing.WorkoutIngestAttempts:
		state, status = "accepted", "retry"
		next = time.Now().Add(syncing.WorkoutIngestRetryDelay(claim.attempts))
	case !permanent:
		outcome.ErrorCode = syncing.WorkoutIngestAttemptsExhausted
	}
	applied, finishErr := s.finishWorkoutIngest(ctx, claim, state, outcome.ErrorCode, code == "workout_deleted", next)
	if finishErr != nil {
		return outcome, finishErr
	}
	if !applied {
		outcome.Status = "lease_lost"
		return outcome, nil
	}
	outcome.Status = status
	return outcome, nil
}

// processWorkoutIngest returns (error code, permanent). An empty code means the
// fact transaction committed and the ingest row is already committed.
func (s *Store) processWorkoutIngest(ctx context.Context, claim workoutIngestClaim) (string, bool) {
	decodeStart := time.Now()
	bundle, err := syncing.DecodeWorkoutPayloadJSON(claim.raw)
	if err != nil {
		return ingestErrorCode(err), true
	}
	if time.Since(decodeStart) > syncing.WorkoutIngestDecodeBudget {
		return "json_decode_timeout", true
	}
	if bundle.DatasetID != claim.datasetID || bundle.WorkoutID != claim.workoutID {
		return "workout_ingest_mismatch", true
	}
	principal := syncing.Principal{DatasetID: claim.datasetID, DeviceID: claim.deviceID, CanCollect: true}
	_, err = s.importWorkoutBundle(ctx, principal, bundle, claim.raw, func(ctx context.Context, tx pgx.Tx, receipt json.RawMessage, revision int64) error {
		tag, err := tx.Exec(ctx, `UPDATE workout_ingests
			SET state='committed', commit_revision=$3, commit_receipt=$4,
				finished_at=clock_timestamp(), error_code=NULL, lease_until=NULL
			WHERE id=$1 AND state='accepted' AND attempts=$2
				AND lease_until > clock_timestamp()`,
			claim.id, claim.attempts, revision, string(receipt))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return syncing.Fail(409, "workout_ingest_lease_lost")
		}
		return nil
	})
	if err == nil {
		return "", false
	}
	code, permanent := ingestFailure(err)
	if code == "workout_ingest_lease_lost" {
		// Another attempt owns the row now; this attempt must not finalize it.
		return code, true
	}
	return code, permanent
}

func ingestFailure(err error) (string, bool) {
	var failure *syncing.Error
	if errors.As(err, &failure) {
		// A missing status means a semantic failure constructed by Fail().
		if failure.Status == 0 || (failure.Status >= 400 && failure.Status < 500 && failure.Status != 408 && failure.Status != 429) {
			return failure.Code, true
		}
		return failure.Code, false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "processing_timeout", false
	}
	return "processing_failed", false
}

func ingestErrorCode(err error) string {
	var failure *syncing.Error
	if errors.As(err, &failure) && failure.Code != "" {
		return failure.Code
	}
	return "invalid_payload"
}

func (s *Store) finishWorkoutIngest(ctx context.Context, claim workoutIngestClaim, state, code string, clearRaw bool, next time.Time) (bool, error) {
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := s.Pool.Exec(finishCtx, `UPDATE workout_ingests
		SET state=$3,
			error_code=$4,
			finished_at=CASE WHEN $3='rejected' THEN clock_timestamp() ELSE NULL END,
			next_attempt_at=CASE WHEN $3='accepted' AND $5::timestamptz IS NOT NULL THEN $5::timestamptz ELSE next_attempt_at END,
			lease_until=NULL,
			raw_json=CASE WHEN $6::boolean THEN NULL ELSE raw_json END
		WHERE id=$1 AND state='accepted' AND attempts=$2
			AND lease_until > clock_timestamp()`,
		claim.id, claim.attempts, state, code, nullableTime(next), clearRaw)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// releaseWorkoutIngest returns a claimed row to the queue unchanged: the
// claim's attempt is given back and the row is due again at once.
func (s *Store) releaseWorkoutIngest(ctx context.Context, claim workoutIngestClaim) (bool, error) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := s.Pool.Exec(releaseCtx, `UPDATE workout_ingests
		SET attempts=attempts-1, lease_until=NULL, next_attempt_at=clock_timestamp()
		WHERE id=$1 AND state='accepted' AND attempts=$2 AND attempts>0
			AND lease_until > clock_timestamp()`, claim.id, claim.attempts)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func nullableTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}

// RecoverExpiredWorkoutIngests rejects exhausted rows after their final lease
// expires, including legacy exhausted rows that already released their lease.
func (s *Store) RecoverExpiredWorkoutIngests(ctx context.Context) (int, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE workout_ingests
		SET state='rejected', error_code=$2,
			finished_at=clock_timestamp(), lease_until=NULL
		WHERE state='accepted' AND attempts >= $1
			AND (lease_until IS NULL OR lease_until <= clock_timestamp())`,
		syncing.WorkoutIngestAttempts, syncing.WorkoutIngestAttemptsExhausted)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// WorkoutIngestRequeue is the count-only result of an operator requeue. It
// never carries Workout identities or payload bytes.
type WorkoutIngestRequeue struct {
	Code      string `json:"code"`
	Eligible  int    `json:"eligible"`
	Requeued  int    `json:"requeued"`
	Remaining int    `json:"remaining"`
	Applied   bool   `json:"applied"`
}

// RequeueWorkoutIngests is the operator path for snapshots the server failed
// to process, for example after a faulty worker release was fixed. It queues
// rejected rows with a reactivatable code in acceptance order while the
// backlog quota has room; the rest stay rejected for a later run. Without
// apply it only counts. Receipts, raw bytes and deletions are untouched.
func (s *Store) RequeueWorkoutIngests(ctx context.Context, dataset, code string, apply bool) (WorkoutIngestRequeue, error) {
	out := WorkoutIngestRequeue{Code: code}
	if !syncing.ValidID(dataset) || !syncing.WorkoutIngestReactivatable(code) {
		return out, syncing.Fail(422, "workout_ingest_requeue_invalid")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rai.workout_ingest:'||$1, 0))`, dataset); err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT i.id, i.payload_bytes FROM workout_ingests i
		WHERE i.dataset_id=$1 AND i.state='rejected' AND i.error_code=$2 AND i.raw_json IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM entity_tombstones t WHERE t.dataset_id=i.dataset_id
				AND t.sample_type=$3 AND t.sample_uuid=i.workout_uuid)
		ORDER BY i.id`, dataset, code, syncing.WorkoutType)
	if err != nil {
		return out, err
	}
	type candidate struct {
		id    int64
		bytes int64
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.id, &c.bytes)
	})
	if err != nil {
		return out, err
	}
	var pending int
	var pendingBytes int64
	if err = tx.QueryRow(ctx, `SELECT count(*), COALESCE(sum(payload_bytes),0) FROM workout_ingests
		WHERE dataset_id=$1 AND state='accepted'`, dataset).Scan(&pending, &pendingBytes); err != nil {
		return out, err
	}
	ids := make([]int64, 0, len(candidates))
	for _, c := range candidates {
		if pending >= syncing.MaxWorkoutIngestBacklog || pendingBytes+c.bytes > syncing.MaxWorkoutIngestBacklogBytes {
			break
		}
		ids = append(ids, c.id)
		pending++
		pendingBytes += c.bytes
	}
	out.Eligible, out.Requeued, out.Remaining = len(candidates), len(ids), len(candidates)-len(ids)
	if !apply || len(ids) == 0 {
		return out, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE workout_ingests
		SET state='accepted', attempts=0, error_code=NULL, finished_at=NULL, lease_until=NULL,
			next_attempt_at=clock_timestamp()
		WHERE dataset_id=$1 AND id=ANY($2::bigint[]) AND state='rejected' AND error_code=$3`, dataset, ids, code)
	if err != nil {
		return out, err
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return out, errors.New("workout ingest requeue changed concurrently")
	}
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	out.Applied = true
	return out, nil
}
