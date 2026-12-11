# PostgreSQL evidence adapters

`NewPostgresSources(*pgxpool.Pool)` returns four independently failing sources.
It requires a pool so a failed statement cannot abort sibling reads, and performs no writes.
Call through `Read` for window validation and per-source context deadlines.

## Configuration and security audit

Sources `configuration_audit` and `security_audit` reuse the existing
`ListAuditLogs` and `securityevent.List` tenant/time/cursor foundations through
dedicated SQLc evidence queries selecting only classification fields (no snapshots,
metadata, user directory joins, or customer payloads). Reads select the exact
persisted organization, all users/projects, and `[From, To)`. Neither live project
status nor current membership controls historical attribution. Pages are 51 rows;
the budget is 20 pages. Sequence order is not assumed to be timestamp order.
Reaching the budget or encountering a later-page error preserves positive
observations but leaves the source incomplete.

The persisted principal types are `user` and `api_key` (`urn.PrincipalTypeAPIKey`),
not `key`. System surfaces, system principals, legacy `user:system`, and internal
maintenance are excluded. Staff admin, Admin MCP and platform break-glass surfaces
are reported separately. Agent/workload principals are delegated to the GRW-496
adapter and excluded in SQL before the page limit. Malformed tenant, actor or timestamp data and missing/unknown surfaces
make a read incomplete, preserving qualifying observations from other rows.
Known human/API actors with missing or unknown surfaces retain their verified
timestamps in `UnclassifiedLatest`, unless the rows are internal.

User/dashboard, user/Platform MCP, and user/project-assistant audit rows are also incomplete evidence: `audit.SurfaceFromContext`
does not persist `IsSupportSession` or legacy impersonation, and audit rows have
no session linkage to recover that distinction. The Platform MCP OAuth callback
accepts impersonated provider logins (`platformmcp/oauthhttp.go`), so that surface
also cannot prove customer rather than staff origin. Assistant chats can inherit
these sessions and their user-attributed audits do not establish customer provenance. Such rows populate
`UnclassifiedLatest`, preserving their observed time without pretending customer
or staff attribution. They make the source incomplete; an otherwise empty source
remains unavailable. Other trustworthy positives survive. Explicit
admin surfaces remain positive staff evidence. Channels user admission explicitly
rejects support and legacy impersonation (`channels/authn/service.go`); unlike
dashboard rows, those request-attributed rows can qualify. This is an existing
historical attribution gap, not authorization to add a collector.

Current `securityevent` writers record admitted workload sign-ins (hourly
coalescing) and admission withdrawals. They do not record authentication failures.
Dashboard logins are not assumed to be audit events.

The PostgreSQL table definitions in `server/database/schema.sql` specify no audit
TTL. No time-based audit pruning policy was identified in the current audit
queries or background workflows. The `DELETE FROM audit_logs` in
`audit/securityevent/queries.sql` moves historical runtime events to the security
store; it is not age-based retention. These repository facts do not guarantee
90-day production retention or establish what historical rows remain deployed.

## API-key last access

`api_key_last_access` uses SQLc `LatestAPIKeyActivity`, selecting only the latest
existing `api_keys.last_accessed_at`. The query spans organization keys and all
projects, checks project/organization attribution, and retains revoked/expired
keys, principal/managed key shapes and soft-deleted projects. Existing key-list
queries cannot substitute: they omit some of these categories.

This is a mutable snapshot, not request history. Authentication updates it at most
once a minute; later use overwrites earlier use. An older historical window can
therefore appear empty even when a key was used in that interval. Subsequent
handler failure does not erase use. Some existing touches precede downstream
admission checks, so it conservatively defers shutdown rather than proving exact
admission. No staff/support/surface provenance is persisted in this field.
Touches populate `UnclassifiedLatest`, never confirmed customer `Latest`, and
leave the source incomplete. This includes a valid key followed by a rejected
project selection. Hard-deleted rows no longer contribute evidence.

## Provider-authenticated sign-ins

`sign_in` uses SQLc `LatestSignInActivity` over existing `sign_ins`. There is no
`org_sign_in_events` table in this checkout. `signins.RecordExchange` resolves the
WorkOS organization locally and skips impersonation, absent sessions and
organization mismatches. Dashboard login and MCP authorization use this recorder;
the flow is not separately persisted.

The adapter selects `idp_authenticated_at`, the actual provider authentication
instant. `authenticated_at` is code-exchange start time and must not renew old
login evidence. Sign-out tombstones lack an authentication method and provider
time, so cannot qualify. An enriched marker with a verified provider time does
qualify even when its method remains empty. When only a verified email enriches
a marker and provider time remains unknown, a database-local email-presence flag
marks the read incomplete without assigning a timestamp. Marker creation predates
the exchange and `updated_at` can reflect unrelated changes; neither dates the
enrichment. A retained enriched marker makes any window ending after its creation
incomplete, including a window starting after creation. This conservative
uncertainty cannot be narrowed using the existing records. The email itself is never selected into
results or returned by the adapter; bare markers still contribute no evidence. Subsequent revocation does not erase historical activity.
Recording is best effort and provider timestamps can be absent. A successful
provider exchange can subsequently fail local policy, so this source does not
prove local admission or reconstruct missing login records. Missing provider
times on rows created by genuine exchanges (with a nonempty method) retain the
organization-local row creation time as
unclassified evidence, never as a fresh login. Verified positives survive alongside
these uncertain observations.

`UpsertSignIn` inherits provider and exchange times across organizations. A row
must have been created locally before the window ends. If a row for
the same user/session exists in another organization, the provider timestamp is
unclassified rather than attributed as a fresh authentication in the target org.
Shared sessions do not persist which organization supplied the provider time;
even a first-created local sign-out marker can later inherit it. Row creation
is only a local observation fence, not a replacement login time.

`server/internal/signins/signins.go` explicitly leaves pruning revoked and expired
`sign_ins` rows as a retention-sweep TODO. Its `MaxAge = 7 * 24 * time.Hour` bounds
how long a sign-in can back a grant, not how long the row is retained. The pending
pruning follow-up is neither a guaranteed 90-day history nor an indefinite
retention contract; deployed retention has not been verified.

## Boundaries and verification

The SQLc aggregates return nullable positive/uncertain timestamps, select no credentials
or customer payloads, and run under the shared reader's context deadline. All SQL
lives in `queries.sql`; both bounds are rounded up to microsecond precision so
PostgreSQL reads exactly the requested half-open interval; generated bindings live in `repo/` and are registered in
`server/database/sqlc.yaml`.

`Complete` means the query exhausted its available evidence, not that retention or
historical recording is sufficient for inactivity classification. Historical
HTTP request logs are outside the required recurring composition; they can be
used in the mandatory final broad scan before demotion. These adapters do not
implement the complementary MCP/workload sources, collection, lifecycle policy,
or inactivity classification.

Focused tests use fake query functions/DBTX to check filters, classification,
bounds, pagination, partial errors and generated-query contracts. SQLc generation
validates the SQL. `TestPostgresActivityIntegration` additionally executes both
new SQLc timestamp queries through testenv PostgreSQL, using existing fixture queries and scoped synthetic fixtures for cross-user/project
and tenant isolation, revoked keys/sign-ins, project mismatch, enriched sign-out
markers, inherited timestamps, pre-pagination actor exclusion, real statement
failure isolation, and sub-microsecond half-open bounds.
