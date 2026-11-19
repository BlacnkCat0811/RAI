-- +goose Up
-- HRmax settings now apply to Workouts before the first entry (the earliest
-- setting is used and marked estimated). Saving or revoking the earliest HRmax
-- setting must therefore invalidate the recomputed history (366 days, the same
-- span as a device or timezone change) instead of only the days from its
-- effective date.
-- Every other branch is unchanged from schema 55.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION rai_model_stack_dirty_trigger() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public AS $$
DECLARE ds uuid; from_at timestamptz; through_at timestamptz; wid text; deferred boolean:=false;
BEGIN
 IF TG_TABLE_NAME='dirty_scopes' THEN
  IF TG_OP='UPDATE' AND NEW.generation=OLD.generation THEN RETURN NEW; END IF;
  IF NEW.scope_key LIKE 'workout:HKWorkoutTypeIdentifier:%' THEN
   wid:=right(NEW.scope_key,36);
  ELSIF NOT (NEW.scope_key LIKE 'daily/raw/%' OR NEW.scope_key IN
   ('external/vo2max/facts/v1','external/vo2max/selection/v1','readiness/load-coverage/v1')) THEN
   RETURN NEW;
  END IF;
  ds:=NEW.dataset_id;
  from_at:=NEW.dirty_from;
  through_at:=NEW.dirty_through;
 ELSIF TG_TABLE_NAME='athlete_model_inputs' THEN
  ds:=NEW.dataset_id;
  from_at:=LEAST(NEW.effective_from,clock_timestamp());
  through_at:=clock_timestamp();
  IF NEW.revokes_id IS NOT NULL THEN
   SELECT LEAST(effective_from,from_at) INTO from_at FROM athlete_model_inputs
    WHERE dataset_id=ds AND id=NEW.revokes_id;
  END IF;
  -- The first HRmax setting also applies to every earlier Workout
  -- (hrref first-reference backfill). Saving or revoking the earliest HRmax
  -- setting therefore invalidates the recomputed history, not only the days
  -- from its effective date.
  IF EXISTS(SELECT 1 FROM athlete_model_inputs x WHERE x.dataset_id=ds AND x.id IN (NEW.id,NEW.revokes_id)
   AND x.kind='hr_reference' AND x.schema_version='rai.hr_reference/3' AND jsonb_typeof(x.payload->'maxHR')='object'
   AND NOT EXISTS(SELECT 1 FROM athlete_model_inputs o WHERE o.dataset_id=ds AND o.id<>x.id AND o.revokes_id IS NULL
    AND o.kind='hr_reference' AND o.schema_version='rai.hr_reference/3' AND jsonb_typeof(o.payload->'maxHR')='object'
    AND o.effective_from<=x.effective_from
    AND NOT EXISTS(SELECT 1 FROM athlete_model_inputs r WHERE r.dataset_id=ds AND r.revokes_id=o.id))) THEN
   from_at:=LEAST(from_at,clock_timestamp()-interval '366 days');
  END IF;
 ELSIF TG_TABLE_NAME='health_samples' THEN
  IF TG_OP='DELETE' THEN
   IF OLD.sample_type NOT IN ('HKQuantityTypeIdentifierHeartRateVariabilitySDNN','HKQuantityTypeIdentifierRestingHeartRate','HKCategoryTypeIdentifierSleepAnalysis','HKQuantityTypeIdentifierVO2Max') THEN RETURN NULL; END IF;
   ds:=OLD.dataset_id; from_at:=OLD.event_start; through_at:=OLD.event_end;
  ELSE
   IF NEW.sample_type NOT IN ('HKQuantityTypeIdentifierHeartRateVariabilitySDNN','HKQuantityTypeIdentifierRestingHeartRate','HKCategoryTypeIdentifierSleepAnalysis','HKQuantityTypeIdentifierVO2Max') THEN RETURN NULL; END IF;
   ds:=NEW.dataset_id; from_at:=NEW.event_start; through_at:=NEW.event_end;
  END IF;
  from_at:=from_at-interval '1 day';
  deferred:=true;
 ELSIF TG_TABLE_NAME='daily_health_coverage' THEN
  ds:=NEW.dataset_id;
  from_at:=clock_timestamp();
  through_at:=clock_timestamp();
  deferred:=true;
 ELSIF TG_TABLE_NAME='devices' THEN
  IF NEW.revoked_at IS NOT DISTINCT FROM OLD.revoked_at AND NEW.can_collect IS NOT DISTINCT FROM OLD.can_collect THEN RETURN NEW; END IF;
  ds:=NEW.dataset_id;
  from_at:=clock_timestamp()-interval '366 days';
  through_at:=clock_timestamp();
 ELSIF TG_TABLE_NAME='datasets' THEN
  IF NEW.timezone IS NOT DISTINCT FROM OLD.timezone AND NEW.epoch IS NOT DISTINCT FROM OLD.epoch
   AND NEW.retired_at IS NOT DISTINCT FROM OLD.retired_at THEN RETURN NEW; END IF;
  ds:=NEW.id;
  from_at:=clock_timestamp()-interval '366 days';
  through_at:=clock_timestamp();
 ELSE
  IF TG_OP='DELETE' THEN ds:=OLD.dataset_id; ELSE ds:=NEW.dataset_id; END IF;
  from_at:=clock_timestamp()-interval '366 days';
  through_at:=clock_timestamp();
 END IF;
 IF EXISTS(SELECT 1 FROM analysis_model_channels WHERE dataset_id=ds AND extension_configs ? 'rai.model_manifest/1') THEN
  IF deferred THEN
   PERFORM rai_model_stack_defer_invalidation(ds,from_at,through_at);
  ELSE
   PERFORM rai_model_stack_invalidate(ds,from_at,through_at,wid);
  END IF;
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- No Down: an older binary keeps working against this schema; the wider
-- invalidation only queues more day recomputation.
