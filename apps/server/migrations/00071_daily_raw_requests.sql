-- +goose Up
-- Preserve exact daily request bytes alongside the existing JSONB envelope.
-- Prior receipts and hashes remain intact; original bytes cannot be recovered
-- from an envelope already normalized as JSONB.
ALTER TABLE sync_batches
 ADD COLUMN raw_request bytea,
 ADD CONSTRAINT sync_batch_raw_request_matches_hash CHECK (
   raw_request IS NULL OR (octet_length(raw_request) <= 524288 AND sha256(raw_request) = payload_sha256)
 );

-- Resolve follow-up events from the inputs in the consumer's window.
CREATE INDEX model_inputs_supersedes ON athlete_model_inputs(dataset_id,supersedes_id) WHERE supersedes_id IS NOT NULL;
CREATE INDEX model_inputs_revokes ON athlete_model_inputs(dataset_id,revokes_id) WHERE revokes_id IS NOT NULL;
CREATE INDEX model_inputs_effort_workout ON athlete_model_inputs(dataset_id,lower(payload->>'workoutID')) WHERE kind='workout_effort';

-- No Down: keep raw requests and their synchronization evidence.
