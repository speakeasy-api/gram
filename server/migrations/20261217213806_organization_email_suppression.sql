-- Modify "organization_metadata" table
ALTER TABLE "organization_metadata" ADD COLUMN "non_marketing_email_suppressed_at" timestamptz NULL, ADD COLUMN "non_marketing_email_suppression_cutoff_at" timestamptz NULL;
-- Set comment to column: "non_marketing_email_suppressed_at" on table: "organization_metadata"
COMMENT ON COLUMN "organization_metadata"."non_marketing_email_suppressed_at" IS 'Manual email suppression.
@access: confidential';
-- Set comment to column: "non_marketing_email_suppression_cutoff_at" on table: "organization_metadata"
COMMENT ON COLUMN "organization_metadata"."non_marketing_email_suppression_cutoff_at" IS 'Discard queued noncritical email at or before this durable cutoff.
@access: confidential';
-- Create "retain_manual_email_suppression_cutoff" function
CREATE FUNCTION "retain_manual_email_suppression_cutoff" () RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.non_marketing_email_suppressed_at IS DISTINCT FROM OLD.non_marketing_email_suppressed_at THEN
    NEW.non_marketing_email_suppression_cutoff_at = clock_timestamp();
  END IF;
  RETURN NEW;
END;
$$;
-- Create trigger "organization_manual_email_suppression_cutoff"
CREATE TRIGGER "organization_manual_email_suppression_cutoff" BEFORE UPDATE OF "non_marketing_email_suppressed_at" ON "organization_metadata" FOR EACH ROW EXECUTE FUNCTION "retain_manual_email_suppression_cutoff"();
-- Create "organization_email_occurrences" table
CREATE TABLE "organization_email_occurrences" (
  "id" uuid NOT NULL DEFAULT gen_random_uuid(),
  "organization_id" text NULL,
  "event_key" text NOT NULL,
  "suppressed_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("id"),
  CONSTRAINT "organization_email_occurrences_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE SET NULL
);
-- Create index "organization_email_occurrences_org_event_uidx" to table: "organization_email_occurrences"
CREATE UNIQUE INDEX "organization_email_occurrences_org_event_uidx" ON "organization_email_occurrences" ("organization_id", "event_key");
-- Set comment to column: "id" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."organization_id" IS 'Organization scope; null only after organization deletion.
@access: confidential';
-- Set comment to column: "event_key" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."event_key" IS 'Application-owned event identity including billing period and threshold/generation.
@access: confidential';
-- Set comment to column: "suppressed_at" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."suppressed_at" IS 'Sticky suppression decision for this occurrence; never cleared on retry.
@access: confidential';
-- Set comment to column: "created_at" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."created_at" IS 'Original observed time, preserved across retries and cache loss.
@access: confidential';
-- Set comment to column: "updated_at" on table: "organization_email_occurrences"
COMMENT ON COLUMN "organization_email_occurrences"."updated_at" IS '@access: confidential';
