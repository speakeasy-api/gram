# Transactional email in local development

Delivery is opt-in. The application defaults to the legacy Loops provider; merely
supplying `RESEND_API_KEY` does not switch providers. Repository-wide `mise.toml`
is also used by automation, so Resend defaults are not added there.

To enable Resend locally, merge these nonsecret settings into the existing
`[env]` section of your ignored `mise.local.toml` (do not replace the file):

```toml
GRAM_ENVIRONMENT = "local"
GRAM_EMAIL_PROVIDER = "resend"
GRAM_EMAIL_FROM = "platform@notifications.dev.speakeasy.com"
GRAM_EMAIL_REPLY_TO = "platform@speakeasy.com"
```

Supply `RESEND_API_KEY` securely to the local server and worker processes through
your secret manager or ignored local configuration. Never commit the key or put
it in command-line arguments, logs, or screenshots. Restart both processes after
changing their environment. This setup enables real sends when application flows
trigger email; it does not itself send a test message.

Once these nonsecret settings are configured, the key alone controls local
Resend delivery: an empty key or the placeholder `unset` drops transactional
emails. Published templates and a verified nonproduction sender domain are also
required. Outside `local`, selecting Resend without its key fails startup.

Keep `LOOPS_API_KEY` configured separately if local workflows or best-effort
contact enrollment are needed. Resend does not use `GRAM_EMAIL_TEMPLATE_IDS`.
Switching back to `GRAM_EMAIL_PROVIDER = "loops"` deliberately restores legacy
delivery and requires the Loops key and complete legacy template-ID mapping.

## Organization delivery policy

Both runtime entrypoints configure `WithEligibility(NewDatabaseEligibility(db))`
against the primary database. Every provider attempt checks the explicit organization
ID; a recipient address, audience membership, account tier, or template name never
identifies the organization. Legacy `Send` / `SendIdempotent` fail with
`ErrMissingOrganization` when policy is configured. Provider constructors remain
usable without a policy for isolated tests; runtime wiring must always install one.

Manual suppression is `organization_metadata.non_marketing_email_suppressed_at`.
Automatic suppression is independently derived from a trial with `demoted_at IS
NOT NULL AND converted_at IS NULL`, including demotions that predate this feature.
Clearing manual suppression does not restore a demoted trial; converting or
re-arming a trial does not clear manual suppression. Missing organizations and
failed database reads fail closed, including for exception templates.

### Template inventory

| Templates                                                                                               | Suppressed | Reason                                                        |
| ------------------------------------------------------------------------------------------------------- | ---------- | ------------------------------------------------------------- |
| `weekly_usage_summary`, `trial_ending_soon`                                                             | Yes        | Usage and lifecycle engagement                                |
| `team_invite`, `enterprise_admin_onboarding`, `setup_task_assignment`                                   | Yes        | Organization onboarding and setup                             |
| `access_request`, `directory_review_pending`                                                            | Yes        | Organization access operations                                |
| `openrouter_chat_credits_threshold`, `openrouter_internal_credits_threshold`, `custom_domain_unhealthy` | Yes        | Operational notifications                                     |
| `payg_activated`                                                                                        | No         | Necessary confirmation of metered billing activation and rate |
| `access_paused`                                                                                         | No         | Final explanation of lost access                              |
| `leaked_api_key_revoked`                                                                                | No         | Security notification following credential revocation         |

Only the concrete `AccessPaused`, `LeakedAPIKeyRevoked`, and `PaygActivated` Go
types receive exceptions. `PaygActivated` confirms that metered charges are active,
states the rate, and links to payment/invoice controls; it is not an engagement
message. There is no generic transactional, severity, caller-selected bypass,
or template-key exception. New template types default to suppression and require
an explicit inventory review.

### Durable work and concurrency

A suppression transition advances the durable
`non_marketing_email_suppression_cutoff_at`. Database triggers preserve this
watermark when manual suppression is set or cleared and when a trial is demoted,
re-armed, or converted after demotion. Thus clearing the current reason does not
make old queued work eligible. No per-recipient suppression state is stored.

Durable callers attach the **original** event creation time with
`WithQueuedAt(ctx, createdAt)` on every attempt. Nonexception events at or before
the cutoff return `ErrSuppressed`, even after eligibility is restored. Direct
user actions can omit the timestamp and use current eligibility. Never substitute
the retry time for the original timestamp. Workers must acknowledge
`ErrSuppressed` as a terminal skip, not return a retryable activity failure.
Provider and database errors retain their normal retry behavior.

Database-backed delivery admission starts a READ COMMITTED transaction, takes a
`FOR SHARE` lock on the explicit organization row, and reads eligibility in a
**separate statement after acquiring that lock**. A suppression commit that wins
the lock is therefore visible before delivery. The lock stays held until the
provider call returns. Suppression precedes send-budget reservations and charges.
Manual suppression updates and automatic trial cutoff triggers require a
conflicting organization row lock: neither can commit between the eligibility
read and provider submission. Concurrent sends can share the admission lock;
all must finish before a waiting suppression update commits. Already-submitted
requests and provider-accepted messages cannot be recalled.

Admission never locks a trial row. Lifecycle writers may hold that row while
waiting for the organization lock; the eligibility read uses ordinary MVCC and
does not wait for their uncommitted trial version. That writer cannot commit
until its cutoff trigger acquires the organization lock. This avoids introducing
an organization-to-trial lock-order inversion. An update in another organization
does not conflict with the admission row lock.

Holding a database connection and row lock across provider I/O deliberately makes
suppression commits wait for in-flight submission. Caller cancellation aborts
admission, and a deferred rollback releases the lease on success or failure.
Rollback failures after successful delivery do not turn that delivery into a
retry. The optional `DispatchEligibility` interface implements this admission
protocol; `Check` alone is a nonserialized preview/test policy. Runtime always
installs `DatabaseEligibility`, which implements the dispatch protocol.
Configure the service once before concurrent use; do not mutate its policy while
sending.

Tests use captured transports only; none make live email-provider requests.

## Marketing journeys are independent

Deployed transactional email uses Resend. Loops contact synchronization and
`trial_started` events serve marketing journeys and are outside the organization's
non-marketing email suppression policy. Manual suppression, its retained cutoff,
and transactional dispatch admission must not gate those updates or events.
Invitation and onboarding sends do not enroll recipients; invitation acceptance
maintains the contact independently of suppression.
Marketing subscription preferences remain authoritative: unsubscribed contacts
are not enrolled in journeys.

Existing provider-managed Loops marketing queues are not a blocker for the
transactional suppression guarantee and require no transactional cutover.
Organization suppression must not unsubscribe contacts or clear contact-wide
`trialActive` properties, which can be shared across organizations. Trial lifecycle
synchronization continues independently. No live provider configuration is changed
by this feature.

## Polled credit-alert occurrence identity

OpenRouter credit thresholds record their first observation in the PostgreSQL
email-occurrence ledger before eligibility or recipient resolution. The key
contains organization, key type, threshold, cap generation, and the UTC calendar
billing month. Repeated polls in that month recover the same timestamp even if
all Redis reservations and generation caches are lost; SQL audit history restores
the cap generation. Redis controls retry backoff and delivery deduplication, not
suppression history. Occurrence rows have no TTL and must not be deleted merely
to re-arm alerts.

The monitoring query snapshots poll start and visible suppression together.
A poll collected while a manual clear is uncommitted must stay suppressed even
if the alert activity first runs after commit, when the cutoff may predate the
poll. The recorder persists that decision alongside its own admission checks.
PAYG alerts validate the generation and cap under the billing lock before
recording the occurrence and again before delivery. A stale observation must
not retire the new cap's threshold.

The metric's original poll time identifies the UTC billing month. Missing,
future, and prior-month timestamps cannot authorize a send. A fresh poll in a
new month is a new occurrence, subject to the existing Redis rollover grace.

### Durable occurrence identity

Recurring detectors use
`NewDatabaseEligibility(db).RecordOccurrence(ctx, orgID, eventKey, observedAt)`
**before eligibility checks**, even when the organization is currently suppressed.
The returned timestamp is the immutable first observation; pass it to
`WithQueuedAt` for all subsequent attempts. Database failures fail closed rather
than substituting the current time.

`organization_email_occurrences` persists these observations without a TTL.
A unique index on `(organization_id, event_key)` preserves event identity; a
surrogate UUID is the primary key. Billing/operational events span the organization
rather than any one project, so this table intentionally has no `project_id`.
Organization deletion detaches records through `ON DELETE SET NULL`; detached
records cannot match delivery lookups. Cache expiration, process restarts, and
monthly Redis key cleanup do not reset observations.
A conflict preserves the original timestamp atomically, including concurrent
recording from multiple workers.

Keys identify logical events, not delivery attempts or recipients. Credit alert
keys must include billing month, threshold, and the applicable generation: the
same threshold in a new billing month is new work; a retry after suppression is
not. Losing a Redis delivery marker may cause another attempt, but its persisted
original timestamp still falls behind the suppression cutoff and prevents replay.

## Trial reminder window identity

The trial row's `created_at` survives rearm and cannot date a fresh reminder.
The trial lifecycle trigger atomically writes nullable `reminder_generation_at`
on insert, rearm, or an active window's `ends_at` change. On rearm it retains the
suppression cutoff before dating the fresh generation. Resolving or retrying a
reminder never refreshes this timestamp, even if initial scheduling failed.
Legacy rows with a null generation conservatively use `created_at`.

Background workflows carry the generation timestamp as `TrialQueuedAt` into the
send activity. Later suppression permanently retires that generation's queued
reminder. Activities queued before this field existed retain their original trial
creation time as a conservative backlog timestamp.
