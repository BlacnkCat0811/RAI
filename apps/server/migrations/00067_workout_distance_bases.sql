-- +goose Up
-- Performance cache only; no fact, input, publication or channel is rewritten
-- and no result changes.
--
-- The statistics page needs, for every running Workout of a period, its
-- distance distribution. Building it reads the Workout's raw samples (about
-- 65 ms each). The part that does not depend on the HR reference (distance
-- per pace zone, per exact heart-rate value, conflict flags, official total)
-- is stored here once per Workout fact generation, written by the worker's
-- day job. A read applies the HR reference in memory. A row of an older fact
-- generation or another policy is ignored, and a missing row falls back to
-- reading the raw samples, with the same result.
CREATE TABLE workout_distance_bases (
    dataset_id uuid NOT NULL REFERENCES datasets(id),
    workout_uuid uuid NOT NULL,
    fact_generation bigint NOT NULL CHECK (fact_generation >= 0),
    policy text NOT NULL CHECK (length(policy) BETWEEN 1 AND 100),
    -- built: base holds the base. failed: the Workout's own facts cannot be
    -- read. live: the base would exceed the size bound; reads use raw samples.
    status text NOT NULL CHECK (status IN ('built','failed','live')),
    base jsonb CHECK (base IS NULL OR jsonb_typeof(base)='object' AND octet_length(base::text)<=65536),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (dataset_id, workout_uuid),
    FOREIGN KEY (dataset_id, workout_uuid) REFERENCES workouts(dataset_id, workout_uuid) ON DELETE CASCADE,
    CHECK ((status='built') = (base IS NOT NULL))
);

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_worker') THEN
  GRANT SELECT, INSERT, UPDATE ON workout_distance_bases TO rai_worker;
 END IF;
 IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='rai_api') THEN
  GRANT SELECT ON workout_distance_bases TO rai_api;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- No Down: cached rows are rebuilt from facts; keep them across binary rollback.
