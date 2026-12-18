-- name: CreateTrial :exec
-- One row per organization forever: extend a trial by moving ends_at forward,
-- never by inserting a second row.
INSERT INTO trials (organization_id, tier, ends_at)
VALUES (@organization_id, @tier, @ends_at);

-- name: GetTrial :one
SELECT *
FROM trials
WHERE organization_id = @organization_id;

-- name: GetActiveTrial :one
SELECT organization_id, created_at, ends_at
FROM trials
WHERE organization_id = @organization_id
  AND converted_at IS NULL
  AND demoted_at IS NULL
  AND ends_at > now();

-- name: GetSessionTrial :one
-- Backs the trial status the dashboard renders for a session. Ended and demoted
-- rows are deliberately kept so the dashboard can tell the user their trial
-- ended, while converted rows are dropped so a paying customer never sees
-- trial UI.
SELECT organization_id, created_at, ends_at
FROM trials
WHERE organization_id = @organization_id
  AND converted_at IS NULL;

-- name: InsertTrialFixture :exec
-- Test-only fixture for exercising active trial lifecycle states.
INSERT INTO trials (organization_id, tier, created_at, ends_at, converted_at, demoted_at)
VALUES (
    @organization_id,
    @tier,
    @created_at,
    @ends_at,
    sqlc.narg('converted_at')::timestamptz,
    sqlc.narg('demoted_at')::timestamptz
);

-- name: DemoteTrialFixture :execrows
-- Test-only fixture: marks the trial demoted regardless of its end date.
UPDATE trials
SET demoted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id;

-- name: ExpireAndDemoteTrialFixture :execrows
-- Test-only fixture: moves the trial into the ended and demoted state that
-- RearmTrial accepts.
UPDATE trials
SET ends_at = clock_timestamp() - interval '1 hour',
    demoted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id;

-- name: ClearTrialReminderGenerationFixture :exec
-- Test-only fixture: models a legacy row predating durable reminder generations.
UPDATE trials
SET reminder_generation_at = NULL
WHERE organization_id = @organization_id;

-- name: TouchTrialFixture :exec
-- Test-only fixture: an unrelated row update must not refresh its reminder window.
UPDATE trials
SET updated_at = clock_timestamp()
WHERE organization_id = @organization_id;

-- name: DeleteTrialFixture :execrows
-- Test-only fixture: removes the trial row entirely.
DELETE FROM trials
WHERE organization_id = @organization_id;

-- name: ListExpiredTrials :many
SELECT organization_id
FROM trials
WHERE ends_at < clock_timestamp()
  AND converted_at IS NULL
  AND demoted_at IS NULL
ORDER BY ends_at;

-- name: MarkTrialConverted :execrows
-- Records that the trial became a signed contract. Zero rows means the trial
-- already converted.
UPDATE trials
SET converted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND converted_at IS NULL;

-- name: MarkTrialDemoted :one
-- No rows means the trial no longer meets the sweep conditions.
UPDATE trials
SET demoted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND ends_at < clock_timestamp()
  AND converted_at IS NULL
  AND demoted_at IS NULL
RETURNING *;

-- name: ExtendTrial :one
-- Operator-initiated extension. The interval is added to the existing ends_at
-- rather than to the current time: "give them another two weeks" means two weeks
-- on top of whatever the trial has left, and adding to now would silently
-- shorten a trial that still had three weeks to run.
--
-- make_interval(days => N) on a timestamptz is calendar-day arithmetic evaluated
-- in the session TimeZone, so it is 23 hours across a spring-forward rather than
-- 24. Calendar days are the right semantics for "another two weeks", and every
-- session here is UTC in any case: the database container defaults to Etc/UTC and
-- GRAM_DATABASE_URL sets no TimeZone. That is what makes the exact 24-hour
-- assertions in the tests sound, and a deployment that ever sets a non-UTC
-- session TimeZone has to revisit them.
--
-- Only a running trial can be extended, and the conditions that define running
-- are here rather than in the handler so the database enforces them. No row
-- means either that the trial cannot be extended or that the organization does
-- not exist at all; the two share an empty result but not an operator action, so
-- the handler tells them apart with a follow-up read rather than merging them.
--
-- The previous ends_at comes back from a CTE that reads the row before the
-- update rather than from subtracting the interval afterwards: the calendar-day
-- arithmetic above has no exact inverse across a daylight saving boundary, and
-- the audit entry has to carry the date the row actually held.
--
-- Every condition sits on the locking read and the UPDATE keeps only the join.
-- That placement is load-bearing under READ COMMITTED. FOR UPDATE re-evaluates
-- its own conditions against the newest row version once it stops waiting on a
-- competing writer; the UPDATE's scan cannot, because a row its snapshot already
-- rejects is skipped before the lock is ever taken. With the conditions on the
-- UPDATE, a second operator extending a trial in its last moments unblocks onto
-- a row that just gained two weeks and is told there is no running trial.
--
-- The three conditions are not equally load-bearing today, and it is worth
-- saying which is which:
--
--   * converted_at IS NULL is load-bearing. A mid-trial conversion leaves ends_at
--     in the future, so nothing else would reject it.
--   * ends_at > clock_timestamp() is load-bearing. It is the ordinary case.
--   * demoted_at IS NULL is defence in depth: no writer leaves demoted_at set
--     with ends_at in the future.
--
-- Extending a demoted trial is not re-arming it: a re-arm also revives the
-- model provider keys and restores the account type. See RearmTrial.
--
-- Two things this query deliberately does not check:
--
--   * tier. The error message and the API description both say enterprise, and
--     enterprise is the only tier the application writes, so the claim holds
--     today. schema.sql anticipates further tiers, and the first one that arrives
--     must revisit this query and that wording together, because this statement
--     would otherwise extend it while reporting an enterprise trial.
--   * organization_metadata.disabled_at. A disabled organization can still be
--     extended, on purpose. Disabled and trial state are independent axes: an
--     operator who disables an organization while investigating and re-enables it
--     afterwards should not have silently lost the ability to extend in between,
--     and a trial that keeps expiring during the investigation punishes the
--     investigation.
WITH previous AS (
    SELECT trials.organization_id, trials.ends_at
    FROM trials
    WHERE trials.organization_id = @organization_id
      AND trials.converted_at IS NULL
      AND trials.demoted_at IS NULL
      AND trials.ends_at > clock_timestamp()
    FOR UPDATE
)
UPDATE trials
SET ends_at = trials.ends_at + make_interval(days => @extend_by_days::int),
    updated_at = clock_timestamp()
FROM previous
WHERE trials.organization_id = previous.organization_id
RETURNING previous.ends_at AS previous_ends_at, trials.ends_at;

-- name: LockTrialLifecycle :one
-- Lifecycle operations lock this row before taking OpenRouter advisory locks.
SELECT tier, ends_at, converted_at, demoted_at
FROM trials
WHERE organization_id = @organization_id
FOR UPDATE;

-- name: RearmTrial :one
-- Operator-initiated reinstatement of a demoted trial. Returns the tier the
-- trial grants, which the handler writes back onto the organization.
--
-- ends_at moves to a window measured from now, not left where it is:
-- MarkTrialDemoted only demotes an already-past ends_at, so clearing demoted_at
-- alone leaves a row the next sweep demotes again.
UPDATE trials
SET demoted_at = NULL,
    ends_at = clock_timestamp() + make_interval(days => @rearm_for_days::int),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND demoted_at IS NOT NULL
  AND converted_at IS NULL
RETURNING tier, ends_at;

-- name: StartTrial :one
-- Operator-initiated grant of a new enterprise trial. Inserts when the
-- organization has never trialled, or resets an expired (not converted, not
-- demoted, already-past ends_at) trial to a fresh runway counted from now.
--
-- Demoted trials are re-arm's job: they also need keys revived and the account
-- type restored from a stamp this statement would not see. Running trials are
-- extend's job. Converted trials have become a contract.
--
-- ends_at is measured from now rather than from a previous date: an expired
-- trial's old ends_at is already past, and adding days to it can leave a row
-- the next sweep demotes again.
--
-- The organization row is locked first so a missing id and a blocked trial
-- state both come back as zero rows; the handler tells those apart the same
-- way extend and re-arm do. The trial row is locked when it exists so a
-- concurrent conversion or demotion cannot be overwritten once this statement
-- unblocks.
WITH org AS (
    SELECT organization_metadata.id
    FROM organization_metadata
    WHERE organization_metadata.id = @organization_id
    FOR UPDATE
), existing AS (
    SELECT trials.organization_id, trials.converted_at, trials.demoted_at, trials.ends_at
    FROM trials
    WHERE trials.organization_id = @organization_id
    FOR UPDATE
)
INSERT INTO trials (organization_id, tier, ends_at)
SELECT org.id, @tier, clock_timestamp() + make_interval(days => @start_for_days::int)
FROM org
LEFT JOIN existing ON existing.organization_id = org.id
WHERE existing.organization_id IS NULL
   OR (
        existing.converted_at IS NULL
        AND existing.demoted_at IS NULL
        AND existing.ends_at <= clock_timestamp()
   )
ON CONFLICT (organization_id) DO UPDATE
SET tier = EXCLUDED.tier,
    ends_at = EXCLUDED.ends_at,
    updated_at = clock_timestamp()
WHERE trials.converted_at IS NULL
  AND trials.demoted_at IS NULL
  AND trials.ends_at <= clock_timestamp()
RETURNING tier, ends_at;

-- name: RestoreOrganizationFromTrialSource :one
-- Undoes DemoteOrganizationToFree's two writes. whitelisted is set
-- unconditionally because demotion cleared it and the signup arming path never
-- writes it, so replaying that path would leave the book-a-demo gate up.
UPDATE organization_metadata
SET gram_account_type = @account_type,
    whitelisted = TRUE,
    updated_at = clock_timestamp()
WHERE id = @organization_id
RETURNING name, slug;

-- name: DemoteOrganizationToFreeSource :one
-- Drops the organization to the free tier and back behind the dashboard
-- book-a-demo gate. Returns the pre-update account type.
-- The UPDATE joins the CTE so that the locking read runs first: a row this
-- statement has already updated is invisible to FOR UPDATE.
WITH previous AS (
    SELECT organization_metadata.id, organization_metadata.gram_account_type
    FROM organization_metadata
    WHERE organization_metadata.id = @organization_id
    FOR UPDATE
)
UPDATE organization_metadata
SET gram_account_type = 'free',
    whitelisted = FALSE,
    updated_at = clock_timestamp()
FROM previous
WHERE organization_metadata.id = previous.id
RETURNING organization_metadata.name, organization_metadata.slug, previous.gram_account_type AS previous_account_type;

-- name: ChangeTrialEndDate :one
-- Lock before checking lifecycle state, just as ExtendTrial does. Validate the
-- requested and locked previous ends again after acquiring the lock. A blocker
-- may roll back without changing the row after its old deadline has passed.
WITH previous AS (
    SELECT trials.organization_id, trials.ends_at
    FROM trials
    WHERE trials.organization_id = @organization_id
      AND trials.converted_at IS NULL
      AND trials.demoted_at IS NULL
      AND trials.ends_at > clock_timestamp()
    FOR UPDATE
)
UPDATE trials
SET ends_at = @ends_at::timestamptz,
    updated_at = clock_timestamp()
FROM previous
WHERE trials.organization_id = previous.organization_id
  AND previous.ends_at > clock_timestamp()
  AND @ends_at::timestamptz > clock_timestamp()
RETURNING previous.ends_at AS previous_ends_at, trials.ends_at;

-- name: HasAcceptedPlatformAdminInvitation :one
-- Reports whether a Speakeasy staff member invited someone into the
-- organization and the invitation was accepted. Staff invitations are how a
-- prospect created in the admin app is offered a trial.
SELECT EXISTS (
  SELECT 1
  FROM organization_invitations invitation
  JOIN users inviter ON inviter.id = invitation.inviter_user_id
  WHERE invitation.organization_id = @organization_id
    AND invitation.state = 'accepted'
    AND inviter.admin
    AND inviter.deleted_at IS NULL
);

-- name: RecordTrialPaymentMethod :execrows
-- Records the card an organization offered to start its trial. A later attempt
-- replaces a rejected card; zero rows means an accepted card is already
-- recorded, so a replayed or second Checkout keeps the card that started the
-- trial.
INSERT INTO trial_payment_methods (
    organization_id
  , stripe_customer_id
  , stripe_payment_method_id
  , card_fingerprint
  , card_funding
  , stripe_checkout_session_id
  , rejection_reason
)
VALUES (
    @organization_id
  , @stripe_customer_id
  , @stripe_payment_method_id
  , @card_fingerprint
  , @card_funding
  , @stripe_checkout_session_id
  , sqlc.narg('rejection_reason')
)
ON CONFLICT (organization_id) DO UPDATE SET
    stripe_customer_id = EXCLUDED.stripe_customer_id
  , stripe_payment_method_id = EXCLUDED.stripe_payment_method_id
  , card_fingerprint = EXCLUDED.card_fingerprint
  , card_funding = EXCLUDED.card_funding
  , stripe_checkout_session_id = EXCLUDED.stripe_checkout_session_id
  , rejection_reason = EXCLUDED.rejection_reason
  , updated_at = clock_timestamp()
WHERE trial_payment_methods.rejection_reason IS NOT NULL;

-- name: TrialCardStartedAnotherTrial :one
-- Reports whether the card already started another organization's trial.
SELECT EXISTS (
  SELECT 1
  FROM trial_payment_methods
  WHERE card_fingerprint = @card_fingerprint
    AND organization_id <> @organization_id
    AND rejection_reason IS NULL
);

-- name: GetTrialPaymentMethod :one
-- The latest card the organization offered to start its trial.
SELECT rejection_reason, card_funding, created_at, updated_at
FROM trial_payment_methods
WHERE organization_id = @organization_id;

-- name: ListOrganizationsSharingTrialCard :many
-- Lists the other organizations that offered the same card as this
-- organization, oldest first. A NULL rejection_reason means the card started
-- that organization's trial.
SELECT
    other.organization_id
  , organization.name AS organization_name
  , organization.slug AS organization_slug
  , other.rejection_reason
  , other.updated_at AS offered_at
FROM trial_payment_methods self
JOIN trial_payment_methods other
  ON other.card_fingerprint = self.card_fingerprint
 AND other.organization_id <> self.organization_id
JOIN organization_metadata organization ON organization.id = other.organization_id
WHERE self.organization_id = @organization_id
ORDER BY other.updated_at, other.organization_id;

-- name: LockTrialCardFingerprint :exec
-- Serializes trial starts that offer the same card, so two organizations
-- cannot both start a trial with it.
SELECT pg_advisory_xact_lock(hashtextextended('trial_card:' || @card_fingerprint::text, 0));
