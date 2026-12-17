-- Modify "trials" table
ALTER TABLE "trials" ADD COLUMN "reminder_generation_at" timestamptz NULL;
-- Set comment to column: "reminder_generation_at" on table: "trials"
COMMENT ON COLUMN "trials"."reminder_generation_at" IS 'Durable start time of the current reminder window; null for legacy windows.
@access: confidential';
-- Create "retain_trial_email_suppression_cutoff" function
CREATE FUNCTION "retain_trial_email_suppression_cutoff" () RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  new_window boolean;
BEGIN
  IF (TG_OP = 'INSERT' AND NEW.demoted_at IS NOT NULL)
     OR (TG_OP = 'UPDATE' AND (
       NEW.demoted_at IS DISTINCT FROM OLD.demoted_at
       OR (OLD.demoted_at IS NOT NULL AND NEW.converted_at IS DISTINCT FROM OLD.converted_at)
     )) THEN
    UPDATE organization_metadata
    SET non_marketing_email_suppression_cutoff_at = GREATEST(
      non_marketing_email_suppression_cutoff_at, clock_timestamp()
    )
    WHERE id = NEW.organization_id;
  END IF;

  new_window = TG_OP = 'INSERT' OR (
    TG_OP = 'UPDATE'
    AND NEW.demoted_at IS NULL AND NEW.converted_at IS NULL
    AND (NEW.ends_at IS DISTINCT FROM OLD.ends_at
      OR (OLD.demoted_at IS NOT NULL AND NEW.demoted_at IS NULL))
  );
  IF new_window THEN
    -- Finalize only this window, not a later window in the same transaction.
    -- Generation-only updates do not create another window or cutoff.
    UPDATE trials
    SET reminder_generation_at = GREATEST(
      reminder_generation_at,
      clock_timestamp(),
      (SELECT non_marketing_email_suppression_cutoff_at + interval '1 microsecond'
       FROM organization_metadata WHERE id = NEW.organization_id)
    )
    WHERE organization_id = NEW.organization_id
      AND reminder_generation_at = NEW.reminder_generation_at
      AND demoted_at IS NULL AND converted_at IS NULL;
  END IF;
  RETURN NULL;
END;
$$;
-- Create trigger "trials_email_suppression_cutoff"
CREATE CONSTRAINT TRIGGER "trials_email_suppression_cutoff" AFTER INSERT OR UPDATE ON "trials" DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION "retain_trial_email_suppression_cutoff"();
-- Create "date_trial_email_reminder_generation" function
CREATE FUNCTION "date_trial_email_reminder_generation" () RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    NEW.reminder_generation_at = clock_timestamp();
  ELSIF NEW.demoted_at IS NULL AND NEW.converted_at IS NULL
    AND (NEW.ends_at IS DISTINCT FROM OLD.ends_at
      OR (OLD.demoted_at IS NOT NULL AND NEW.demoted_at IS NULL)) THEN
    NEW.reminder_generation_at = GREATEST(
      clock_timestamp(), OLD.reminder_generation_at + interval '1 microsecond'
    );
  END IF;
  RETURN NEW;
END;
$$;
-- Create trigger "trials_email_reminder_generation"
CREATE TRIGGER "trials_email_reminder_generation" BEFORE INSERT OR UPDATE ON "trials" FOR EACH ROW EXECUTE FUNCTION "date_trial_email_reminder_generation"();
