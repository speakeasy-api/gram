# Historical HTTP evidence for the final broad scan

`AuthenticatedRequests{}` is deliberately an **unavailable source**, not an empty
successful query. `RequestLogBackend` is an injectable reader of **existing logs**;
this change supplies no production backend, log sink, recorder, or new collection.
Historical HTTP logs are not required for recurring inactivity checks. The
adapter is available for explicit use in the broader final scan before demotion;
production access and attribution still need the integration described below.
Their absence does not block this recurring evidence reader.

Demotion must wait for a completed final broad scan. Failed, unavailable or
incomplete scans leave demotion pending; qualifying activity cancels/resets the
inactivity action. GRW-513 owns that gate and its durable completion checks.
Neither this adapter nor a successful recurring report implements the gate.

## Repository findings

- `server/internal/middleware/logging.go:NewHTTPLoggingMiddleware` starts a wide
  event and emits an info-level `response` log after serving each HTTP request.
  It records method, route, response status, and accumulated authentication
  attributes. Read-only dashboard requests are included. Downstream errors do not
  remove the already accumulated authentication attributes. An HTTP success-only
  query would incorrectly discard activity.
- `server/internal/auth/auth.go:logAuthContext` records trusted
  `req.auth_organization_id`, user/key/project identifiers, and the boolean
  `req.auth_scheme_session`, `req.auth_scheme_api_key`, and
  `req.auth_scheme_project` outcomes. The authorization method records its outcome
  after its admission checks. A tenant field alone is not proof of admission:
  failed requests can carry context, and multiple schemes can participate in one
  request. A backend must interpret the schemes required by that route, including
  failed later checks; one true scheme is not sufficient. HTTP response status
  alone cannot distinguish failed admission from an admitted operation that fails.
- `server/internal/contextvalues/actor_telemetry.go` provides trusted organization
  and principal identifiers. It does **not** provide the validated support-session
  predicate as a request-log field. `logAuthContext` does not emit that predicate
  either. Customer versus staff-support cannot safely be inferred from actor type
  `user`, email, or absence of a support flag. Existing trustworthy correlation
  may solve this, but no such log-query correlation is implemented here.
  `contextvalues.IsSupportSession` is the runtime trusted predicate;
  `authz/challenge_logger.go` explicitly skips support sessions and listing
  operations, so challenge history is not a replacement for all dashboard reads.
- `server/cmd/gram/root.go` constructs the application slog handler with optional
  Datadog attributes. `server/internal/o11y/slog.go:NewLogHandler` writes JSON logs
  to stderr. No application query client/configuration for historical response
  logs was found in the server dependency wiring. The repository establishes log
  emission, not an authorized historical-query path or the external index's
  retention/sampling guarantees. No production access or retention was verified.
- ClickHouse `telemetry_logs` has a 90-day TTL in `server/clickhouse/schema.sql`,
  but its writer is `server/internal/telemetry/logger.go`, with explicit
  `Log`/`LogBulk` calls and feature-gated persistence. The HTTP slog middleware
  does not use that writer. That TTL therefore cannot establish 90-day coverage
  of authenticated dashboard response logs. This adapter does not falsely query
  product/tool telemetry as if it were a complete HTTP request archive.

## Backend contract and bounded semantics

The reader requires an exact trusted organization plus a nonempty half-open
`[From, To)` window of at most 90 days. It has no user/project selector, ensuring
activity from any user/project can contribute. Calls receive a five-second
maximum deadline and a 1,000-row limit. The backend must apply these bounds at
query time, return only the minimal projection, and honor cancellation. The
adapter additionally bounds processing and rejects mismatched tenant/time rows.

A backend must establish admission and explicit customer/staff/platform
classification from trusted existing data. Unknown classifications are
incomplete, not customer activity. Failed authentication, anonymous requests,
and platform maintenance do not contribute. Method and eventual response status
are intentionally absent from the normalized projection: admitted reads and
admitted failures both contribute. Staff-support timestamps remain separate.

`Complete` means the bounded query exhausted the available source, consistent
with the common `Observation` contract. Query errors, truncation, or uncertain
attribution prevent a complete read. It does **not** mean the source retained all
historical events: an exhausted query can be complete even when older records
expired or the source was sampled. Those retention and sampling limitations must
be documented separately for each backend; they cannot be inferred from this
boolean. A newest-first capped query can provide positive evidence while remaining
incomplete. Verified positive rows survive an accompanying backend error. Neither
a successful empty result nor an unavailable result proves inactivity. The
aggregate reader exposes only source/timestamp summaries.

### Access and retention status

| Source                         | Repository evidence                                                                                       | Verified historical retention                                                   | Reader status                                                                           |
| ------------------------------ | --------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| Server HTTP wide response logs | Middleware emits to the application slog handler; JSON handler writes stderr; optional Datadog attributes | Unknown; no external index, archive, sampling, or retention policy was verified | No server-side historical query client or dependency wiring identified                  |
| ClickHouse product telemetry   | Explicit telemetry logger calls; `telemetry_logs` TTL is 90 days                                          | Configured TTL is 90 days for that table, not a completeness guarantee          | Existing telemetry reader is not a demonstrated archive of dashboard HTTP response logs |

The concrete production blocker is **no identified, authorized historical HTTP
response-log backend integrated into server infrastructure**, together with no
verified normalization/correlation for route admission and staff support. This
is not evidence that requests are unrecorded, and it is not a claim that an
external query API does not exist. No production query or permission check was
attempted. If production access is required to verify the actual backend/index
and retention, request that access through C1 (ConductorOne). The adapter remains
unavailable until a real existing-log backend can be supplied.

## Verification and remaining gap

Unit tests exercise the adapter's normalized contract: classification, tenant and
window bounds, timestamp validation, partial positives, backend failures,
unconfigured versus empty sources, limit enforcement, and cancellation. They do
not establish external log availability, historical coverage, actual route-level
admission decoding, or staff correlation. The adapter table cases
exercise normalized admitted records, not a live-log end-to-end integration.
`auth/lifecycle_activity_test.go` additionally drives actual API-key and project
authorization through the existing HTTP logging middleware. It verifies that an
admitted GET ending in HTTP 500 retains admission and tenant attributes in the
emitted response log and produces persisted key evidence, while an invalid key
never reaches the handler or produces key evidence. This closes the local
admission/downstream-error regression gap, but does not test an external retained
log backend or historical support correlation.

To supply a real backend, identify and authorize the existing historical HTTP
log service, verify retention/index/sampling coverage, and implement its bounded
query plus trustworthy admission/support normalization. Recurring readers do
not include this source by default. If the final broad scan selects this source,
a nil backend reports unavailable and must not be treated as a completed scan
or permission to demote. No new recorder is necessary or introduced.
