-- Modify "registry_promotion_candidates" table
ALTER TABLE "registry_promotion_candidates" ADD COLUMN "intake_issue_id" uuid NULL, ADD COLUMN "intake_issue_url" text NULL, ADD COLUMN "intake_filed_at" timestamptz NULL, ADD COLUMN "intake_failures" integer NOT NULL DEFAULT 0, ADD COLUMN "intake_next_attempt_at" timestamptz NULL, ADD COLUMN "intake_needs_attention" boolean NOT NULL DEFAULT false, ADD COLUMN "intake_lease_until" timestamptz NULL, ADD COLUMN "intake_lease_token" uuid NULL, ADD COLUMN "intake_error" text NULL;
-- Set comment to column: "intake_issue_id" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_issue_id" IS 'Linear issue ID chosen when promotion is approved, so retries file the factory intake ticket once. NULL means no intake ticket was requested (promotions approved before intake existed).
@access: confidential';
-- Set comment to column: "intake_issue_url" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_issue_url" IS 'URL of the filed factory intake ticket.
@access: confidential';
-- Set comment to column: "intake_filed_at" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_filed_at" IS 'When the factory intake ticket was filed; NULL while pending.
@access: confidential';
-- Set comment to column: "intake_failures" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_failures" IS 'Consecutive failed attempts to file the intake ticket.
@access: confidential';
-- Set comment to column: "intake_next_attempt_at" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_next_attempt_at" IS 'Earliest time delivery retries filing the intake ticket.
@access: confidential';
-- Set comment to column: "intake_needs_attention" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_needs_attention" IS 'Intake filing is parked for staff after repeated or permanent failures.
@access: confidential';
-- Set comment to column: "intake_lease_until" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_lease_until" IS 'Lease that stops two workers filing the same intake ticket at once.
@access: confidential';
-- Set comment to column: "intake_lease_token" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_lease_token" IS 'Fences a late reply from an expired intake lease.
@access: confidential';
-- Set comment to column: "intake_error" on table: "registry_promotion_candidates"
COMMENT ON COLUMN "registry_promotion_candidates"."intake_error" IS 'Error code from the last failed intake attempt.
@access: confidential';
