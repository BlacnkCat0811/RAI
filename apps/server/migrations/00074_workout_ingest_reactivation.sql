-- +goose Up
-- An exact re-upload of a snapshot the server failed to process (not a
-- content rejection) queues the stored bytes again under their original
-- receipt. The API role may not write attempts or next_attempt_at directly:
-- with them it could claim worker leases. This narrowly scoped SECURITY
-- DEFINER function is its only way to restart one rejected snapshot. The code
-- list matches syncing.WorkoutIngestReactivatable.
-- +goose StatementBegin
CREATE FUNCTION rai_reactivate_workout_ingest(p_dataset uuid, p_workout uuid, p_sha bytea) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public AS $$
BEGIN
 UPDATE workout_ingests i
 SET state='accepted', attempts=0, error_code=NULL, finished_at=NULL, lease_until=NULL,
     next_attempt_at=clock_timestamp()
 WHERE i.dataset_id=p_dataset AND i.workout_uuid=p_workout AND i.payload_sha256=p_sha
   AND i.state='rejected' AND i.error_code IN ('processing_attempts_exhausted','json_decode_timeout')
   AND i.raw_json IS NOT NULL
   AND NOT EXISTS(SELECT 1 FROM entity_tombstones t WHERE t.dataset_id=i.dataset_id
     AND t.sample_type='HKWorkoutTypeIdentifier' AND t.sample_uuid=i.workout_uuid);
 RETURN FOUND;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION rai_reactivate_workout_ingest(uuid,uuid,bytea) FROM PUBLIC;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_api') THEN
  GRANT EXECUTE ON FUNCTION rai_reactivate_workout_ingest(uuid,uuid,bytea) TO rai_api;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION rai_reactivate_workout_ingest(uuid,uuid,bytea);
