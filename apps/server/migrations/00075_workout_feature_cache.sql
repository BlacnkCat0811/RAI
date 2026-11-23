-- +goose Up
-- Per-Workout features and HR exposure depend only on the Workout's facts and
-- the feature contract, not on the model stack. The day job fills this cache
-- one Workout per transaction before its bounded read-only transaction, which
-- then only reads it; so a feature contract change no longer computes every
-- Workout of the 186-day window inside that transaction, and a job that stops
-- part way keeps the Workouts it already cached.
--
-- A row is valid only for the fact generation it records (the Workout's
-- `workout:HKWorkoutTypeIdentifier:<uuid>` dirty scope) and its contract key;
-- readers ignore any other row. model_workout_results keeps the per-stack copy
-- that product readers and published releases use. Only tables and grants are
-- added; no fact, input, release or channel is rewritten.
CREATE TABLE workout_feature_cache (
    dataset_id uuid NOT NULL REFERENCES datasets(id),
    workout_uuid uuid NOT NULL,
    feature_contract text NOT NULL CHECK (length(feature_contract)=64),
    fact_generation bigint NOT NULL CHECK (fact_generation >= 0),
    source_epoch text NOT NULL,
    feature jsonb NOT NULL CHECK (jsonb_typeof(feature)='object'),
    exposure jsonb NOT NULL CHECK (jsonb_typeof(exposure)='object'),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (dataset_id, workout_uuid, feature_contract),
    FOREIGN KEY (dataset_id, workout_uuid) REFERENCES workouts(dataset_id, workout_uuid) ON DELETE CASCADE
);

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_worker') THEN
  GRANT SELECT, INSERT, UPDATE ON workout_feature_cache TO rai_worker;
 END IF;
 -- Read-time pace analysis and running ability tests read cached features.
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_api') THEN
  GRANT SELECT ON workout_feature_cache TO rai_api;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- No Down: cached rows are rebuilt from facts; keep them across binary rollback.
