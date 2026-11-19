-- +goose Up
-- Expand-only. A daily history stream reads one bounded, older window of a
-- daily type ([bootstrap_start_us, query_end_us)) so an existing install can
-- extend resting-HR history behind its forward stream without re-uploading or
-- restarting that stream's anchor. NULL keeps every existing stream a forward
-- (open-ended) stream; coverage readers use only forward streams.
ALTER TABLE daily_health_coverage
 ADD COLUMN query_end_us bigint,
 ADD CONSTRAINT daily_history_window CHECK (query_end_us IS NULL OR query_end_us > bootstrap_start_us);
-- No Down: do not discard facts or synchronization evidence.
