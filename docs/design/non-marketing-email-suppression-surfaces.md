# Non-marketing email suppression: product surfaces

GRW-559 adds an organization-scoped staff control. It does not change marketing consent or customer email preferences. Automatic trial-demotion suppression and manual staff suppression are independent reasons: clearing the manual reason must not restore a demoted organization.

## Platform MCP

No customer Platform MCP operation is added. The target is an organization's staff-managed delivery eligibility; the actor is an authenticated staff administrator. Customer organization administration, gateway activity, and pending-trial information do not authorize changing this state. Exposing the staff override in the customer Platform MCP would cross that authorization boundary. Staff inspection and mutation belong in Admin MCP and share the admin service's authorization and audit checks.

## Command K

No customer dashboard route, resource, or permission changes. Therefore neither customer page actions nor customer resource candidates are added. The staff organization remains the resource to find by name, slug, or identifier using the existing admin command palette. Suppression is a control on that organization's existing detail page, not a separately named resource. Existing organization search must remain available; a customer command must never route to the staff override. The existing admin command-palette suite covers organization lookup and navigation (40 tests passed with `mise exec -- aube run -F admin test src/components/command-palette.test.tsx`).

## Demo seed

No new customer dashboard data is introduced. The shared demo remains an active enterprise organization so it can demonstrate enterprise features; it must not be demoted or manually suppressed merely to demonstrate a staff control. `OrgUpsertMetadata` intentionally does not overwrite manual suppression or customer opt-outs on reseed. Synthetic isolated tests cover active, unrelated free, automatically demoted, manually suppressed, and shared-recipient organizations instead. No production reseed is required. The isolated source-safety check passes: `mise run test:server -tags=demoseed_safety ./internal/demoseed/... -run TestSeedSourceHasNoDemoIdentifiers -count=1`.

## Occurrence ledger scope and retention

`organization_email_occurrences` is an explicit exception to project-scoped tables and queries. Billing and operational events belong to an organization, may precede project creation, and must have one stable identity across every project and recipient. All ledger reads and writes are scoped by organization ID; introducing an arbitrary project would weaken that identity.

The ledger has a surrogate primary key and a unique organization/event index. Its organization foreign key uses `ON DELETE SET NULL`, retaining historical observations without cascading their deletion or preventing organization deletion. Detached rows cannot match any organization-scoped delivery lookup. `created_at` defaults to the database clock, while callers supply the original observation timestamp to preserve retries.

## Audit

Manual set/clear actions are staff actions against the selected organization and must record old and new manual state independently of automatic demotion. Reading or clearing manual suppression must not mutate trial state, marketing subscription state, customer preferences, or directory review decisions. Automatic eligibility derives from authoritative trial lifecycle state, including preexisting demotions.

## Rollout and rollback

Manual staff suppression writes are default-off. The admin process flag
`--admin-email-suppression-writes-enabled` / environment variable
`GRAM_ADMIN_EMAIL_SUPPRESSION_WRITES_ENABLED` enables both setting and clearing
manual suppression through staff HTTP and Admin MCP. Admin MCP also requires its
existing `GRAM_ADMIN_MCP_WRITES_ENABLED` switch and staff write authority. Both
surfaces use the same admin service gate; reads remain available while it is off.

1. Deploy the additive database changes and suppression enforcement to **every API
   and worker sender** while leaving manual writes disabled. Wait for all old
   sender processes to drain before enabling the flag on admin processes.
2. Enable the manual-write flag only after verifying fleet-wide enforcement.
3. Before rolling back sender enforcement, disable the flag on all admin
   processes first. Disabling writes does not clear existing suppression state or
   make an older sender honor it; retain enforcement while suppression guarantees
   are required.

Automatic suppression still derives from authoritative trial demotions, including
preexisting demotions, independently of this manual-write gate. During a mixed
old/new sender rollout, old senders may therefore deliver mail that new senders
would suppress automatically. This gate is an operational ordering control for
manual writes, not an atomic fleet-wide cutover of automatic eligibility.
