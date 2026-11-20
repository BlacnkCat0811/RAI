-- +goose Up
ALTER TABLE workout_ingests
 ADD COLUMN id bigint GENERATED ALWAYS AS IDENTITY,
 ADD COLUMN payload_sha256 bytea,
 ADD COLUMN legacy_identity boolean NOT NULL DEFAULT true;
UPDATE workout_ingests SET payload_sha256=sha256(raw_json) WHERE raw_json IS NOT NULL;
ALTER TABLE workout_ingests
 ALTER COLUMN legacy_identity SET DEFAULT false,
 DROP CONSTRAINT workout_ingests_pkey,
 ADD PRIMARY KEY (id),
 ADD CONSTRAINT workout_ingests_snapshot_key UNIQUE(dataset_id,workout_uuid,payload_sha256),
 ADD CONSTRAINT workout_ingests_payload_identity CHECK (
   raw_json IS NULL OR (payload_sha256 IS NOT NULL AND octet_length(payload_sha256)=32
                        AND octet_length(raw_json)=payload_bytes));
CREATE INDEX workout_ingests_status ON workout_ingests(dataset_id,workout_uuid,id DESC);
CREATE INDEX workout_ingests_pending_workout ON workout_ingests(dataset_id,workout_uuid,id) WHERE state='accepted';

-- +goose StatementBegin
CREATE FUNCTION rai_clear_deleted_workout_ingests() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public AS $$
BEGIN
 IF NEW.sample_type='HKWorkoutTypeIdentifier' THEN
   PERFORM pg_advisory_xact_lock(hashtextextended('rai.workout_ingest:'||NEW.dataset_id::text, 0));
   UPDATE workout_ingests SET raw_json=NULL,
     state=CASE WHEN state='accepted' THEN 'rejected' ELSE state END,
     error_code=CASE WHEN state='accepted' THEN 'workout_deleted' ELSE error_code END,
     finished_at=CASE WHEN state='accepted' THEN clock_timestamp() ELSE finished_at END,
     lease_until=NULL
   WHERE dataset_id=NEW.dataset_id AND workout_uuid=NEW.sample_uuid AND raw_json IS NOT NULL;
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER clear_deleted_workout_ingests AFTER INSERT ON entity_tombstones
 FOR EACH ROW WHEN (NEW.sample_type='HKWorkoutTypeIdentifier')
 EXECUTE FUNCTION rai_clear_deleted_workout_ingests();

-- No Down: collapsing multiple receipts for a Workout would destroy accepted uploads.
