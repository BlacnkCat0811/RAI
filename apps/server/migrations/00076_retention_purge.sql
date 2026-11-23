-- +goose Up
-- Retention purge for derived model history (`rai ops retention-apply`).
--
-- Model-stack runs, artifacts and results stay append-only for the API and
-- the Worker: neither role holds DELETE on these tables. The explicit owner
-- maintenance command may delete a finished run of a model stack (scope
-- `model/...`) and its artifacts and results, and only inside a transaction
-- that set `rai.retention_purge=on`. Raw facts, receipts, tombstones,
-- training history and model inputs keep the unconditional guard; no row is
-- ever updated by this path.
--
-- Deleting a run checks the publication foreign key; the index keeps that
-- check from scanning every publication per deleted run.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION rai_analysis_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Nested IFs: an expression naming OLD.status fails on tables without
    -- that column, so the table is tested first.
    IF TG_TABLE_NAME='analysis_runs' AND TG_OP='UPDATE' THEN
        IF OLD.status='RUNNING' AND (to_jsonb(NEW)-'status'-'finished_at'-'error_code') =
           (to_jsonb(OLD)-'status'-'finished_at'-'error_code') THEN RETURN NEW; END IF;
    END IF;
    IF TG_OP='DELETE' AND current_setting('rai.retention_purge',true)='on' THEN
        IF TG_TABLE_NAME='analysis_runs' THEN
            IF OLD.status<>'RUNNING' AND OLD.scope_key LIKE 'model/%' THEN RETURN OLD; END IF;
        ELSIF TG_TABLE_NAME IN ('analysis_artifacts','analysis_results') AND EXISTS (
            SELECT 1 FROM analysis_runs r WHERE r.dataset_id=OLD.dataset_id AND r.id=OLD.run_id
             AND r.status<>'RUNNING' AND r.scope_key LIKE 'model/%') THEN
            RETURN OLD;
        END IF;
    END IF;
    RAISE EXCEPTION 'analysis_immutable' USING ERRCODE='RA040';
END $$;
-- +goose StatementEnd
CREATE INDEX analysis_publications_run ON analysis_publications(dataset_id,published_run_id);

-- +goose Down
DROP INDEX IF EXISTS analysis_publications_run;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION rai_analysis_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='analysis_runs' AND TG_OP='UPDATE' AND OLD.status='RUNNING' THEN
        IF (to_jsonb(NEW)-'status'-'finished_at'-'error_code') =
           (to_jsonb(OLD)-'status'-'finished_at'-'error_code') THEN RETURN NEW; END IF;
    END IF;
    RAISE EXCEPTION 'analysis_immutable' USING ERRCODE='RA040';
END $$;
-- +goose StatementEnd
