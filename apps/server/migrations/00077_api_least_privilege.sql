-- +goose Up
-- The API role keeps only what its live routes write. Workout facts, packages
-- and ingest rows are written by the Worker (UUID ingest, protocol 6); the API
-- accepts raw snapshots and restarts a failed one through
-- rai_reactivate_workout_ingest. Removed here:
--  * UPDATE of workout_ingests: with it the API could clear accepted raw bytes
--    or rewrite Worker leases. The tombstone trigger that also writes these
--    columns fires only for Workout tombstones, which only the Worker inserts.
--  * DELETE of workouts and workout_packages: only the retired protocol 2/3
--    event path deleted them; Workout deletion is not synchronized.
-- deploy/postgres/roles.sql no longer grants them.
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_api') THEN
  REVOKE UPDATE(raw_json,state,error_code,finished_at,lease_until) ON workout_ingests FROM rai_api;
  REVOKE DELETE ON workouts, workout_packages FROM rai_api;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_api') THEN
  GRANT UPDATE(raw_json,state,error_code,finished_at,lease_until) ON workout_ingests TO rai_api;
  GRANT DELETE ON workouts, workout_packages TO rai_api;
 END IF;
END $$;
-- +goose StatementEnd
