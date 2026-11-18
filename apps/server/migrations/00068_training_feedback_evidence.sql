-- +goose Up
-- Execution feedback compared against a run's per-Workout model result kept
-- that result's evidence input hash in source_run_id, a uuid referencing
-- analysis_runs. The hash is neither, so linking an analysed run failed the
-- completion (22P02) and every later plan publication. The evidence hash gets
-- its own column and joins the uniqueness key; source_run_id stays for
-- feedback that does come from an analysis run. No row is rewritten.
ALTER TABLE training_feedback
    ADD COLUMN source_evidence text CHECK (source_evidence IS NULL OR length(source_evidence) BETWEEN 1 AND 128);

-- +goose StatementBegin
DO $$
DECLARE c text;
BEGIN
 SELECT conname INTO c FROM pg_constraint
  WHERE conrelid='training_feedback'::regclass AND contype='u'
    AND pg_get_constraintdef(oid) LIKE '%(dataset_id, execution_id, execution_revision, source_run_id)%';
 IF c IS NULL THEN
  RAISE EXCEPTION 'training_feedback uniqueness constraint not found';
 END IF;
 EXECUTE format('ALTER TABLE training_feedback DROP CONSTRAINT %I', c);
END $$;
-- +goose StatementEnd

ALTER TABLE training_feedback ADD CONSTRAINT training_feedback_source_key
    UNIQUE NULLS NOT DISTINCT (dataset_id, execution_id, execution_revision, source_run_id, source_evidence);

-- +goose Down
-- No Down: feedback rows written with an evidence hash would collide under the
-- old key; keep the column across binary rollback.
