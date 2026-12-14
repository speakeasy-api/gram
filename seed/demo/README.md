# Demo org seed

Go seed for the shared demo organization — and, retargeted, for your local
development organization. It lives in `server/internal/demoseed/`, compiles
into the server binary, and runs through the `gram demo-seed` subcommand — the
SAME code path locally and in prod, versioned atomically with each deploy.
This directory holds the authoring docs:

- Postgres: `seed_NN_*.go` phases (`seeder.runPostgres` lists them in order),
  with their sqlc queries in `queries/NN_*.sql` (generated into `repo/` by
  `mise run gen:sqlc-server`). The phases run in ONE transaction, so a failed
  run leaves yesterday's data in place, and every statement gets its own
  `statement_timeout`. The first phase asserts the demo constants collide with
  nothing else and deletes the demo-scoped data; the last (postflight) phases
  fail the run on missing or leaked rows. Deliberately NOT a migration:
  migrations are append-only and the seed churns; the daily rerun is the
  upgrade path.
- ClickHouse: `ch_NN_*.go` phases (`seeder.runClickHouse`). Scoped deletes of
  raw/source tables and every incremental MV target, then fresh inserts built
  in Go and sent with `PrepareBatch`. The inserts repopulate the MV targets;
  postflight checks fail the run on missing or leaked rows.
- Shared helpers: `names.go` (deterministic ids, the chat schedule, risk
  draws, `hash64` for variety) and `roster.go` (the demo users and fixed ids).
  Both stores derive chat ids, owners, and timestamps from these, which is
  what keeps them joined.
- `PAGES.md` — the acceptance contract: which dashboard page each piece of
  data feeds and its verification status.
- `verify.md` — the agent-driven page verification playbook.

## Exact upstream-session attachment fixture

The shared seed writes two active release agents with one fictional human owner.
Both reference the same exact outbound session through
`principal_remote_session_bindings`; the requesting Example OAuth server session's issuer is
linked to its outbound client. This is intentionally inert: `.invalid` issuer,
an inert placeholder access token, no refresh token, and auto-refresh off. No real credentials
or external account IDs are included. Deterministic `gram-demo-attachment-*`
IDs come from `seeder.det`, which namespaces them by `Spec.NameSeed`. Cleanup runs before
any referenced parent deletes; postflight checks enforce two reachable
bindings and one underlying session. See `PAGES.md` and `verify.md` for UI QA.

## Fixed constants

| Thing      | Value                                                                                                        |
| ---------- | ------------------------------------------------------------------------------------------------------------ |
| Org id     | `org_gram_demo_workspace` (slug `acme-demo`, account type `enterprise` for gated pages)                      |
| Project    | `dec0de00-0000-4000-a000-000000000001` (`default` — the single demo project)                                 |
| Chat ids   | `seeder.chatID(n)` = `detUUID("gram-demo-chat-" + n)`: md5, version nibble 5, variant 8; same in both stores |
| Demo users | `user_demo_*` / `*@demo.getgram.ai`                                                                          |

Timestamps are always `now()`-relative (trailing ~12 days): the daily prod
rerun regenerates a fresh window and data never goes stale. Incremental MVs,
including billing usage's UTC-day summaries, populate their targets on INSERT.
Physical duplicate meter deliveries intentionally count independently.

## Tenants

Every id, user, and email the seed writes is built from a `demoseed.Spec`
through the `seeder` helpers (`orgID`, `projectID`, `fixed`, `det`, `name`,
`userID`, `email`), one Spec per tenant:

| Spec              | Org id                                     | Used by                                      |
| ----------------- | ------------------------------------------ | -------------------------------------------- |
| `DefaultSpec()`   | `org_gram_demo_workspace`                  | production's daily run, `mise run seed:demo` |
| `LocalSpec()`     | derived from WorkOS `org_devidp_speakeasy` | `mise run seed` — your local dev org         |
| `otherTenantSpec` | `org_gram_othr_workspace`                  | `TestDemoSeedSafety`'s adversarial fixture   |

Adding a new identifier family means adding a field to `Spec` and a helper
that builds it — a literal written straight into the seed would put the local
and test tenants' rows in the demo org's scope.
`TestSeedSourceHasNoDemoIdentifiers` catches that without needing a database.

`LocalSpec` identifies the dev-idp's default org, so logging in locally lands
you inside the seeded data. Unlike the demo org it is an ordinary org whose
grants come from real membership: none of the demo carve-outs in
`authz.Engine` key off it.

Its `OrgID` is **derived**, not equal to the WorkOS org id:
`organization_metadata.id` for any organization that came from WorkOS is
`orgid.FromWorkOSID(workos_id)` — a UUIDv5 — and the auth callback recomputes
it on every login. The demo org is the exception that makes this easy to get
wrong: its id is hand-written and never came from WorkOS. Seed under the raw
WorkOS id and the callback derives a different id, inserts a SECOND
organization, and drops you into an empty org next to the seeded one, with a
suffixed slug because the seeded row already holds `speakeasy`.

## Running

- Local development: `mise run seed`. Applies `LocalSpec`, then
  `RunLocalFixtures` — see below.
- The demo org itself: `mise run seed:demo` (wraps `gram demo-seed`), then
  verify pages with the `verify.md` playbook (playwright agent).
- Prod (target wiring, gram-infra repo — NOT a GitHub Action, NOT pg_cron;
  pg_cron is not provisioned on the Cloud SQL instance despite earlier
  assumptions): a Helm-templated Kubernetes CronJob in
  `infra/helm/gram/templates/` running the server image with
  `args: ["demo-seed"]`, synced by ArgoCD like every other workload. The
  image tag is pinned per env in `values-{env}.yaml`, so a merged seed change
  reaches prod on the next release promotion. Known wiring caveats (see the
  db-sweeper CronJob as the template): the app IAM DB user has no CREATE
  grants — use the atlas/owner Postgres URL secret; and run the Cloud SQL
  proxy as an explicit sidecar with --quitquitquit so the Job completes.

### Encrypted values

The seed stores its OAuth client secrets and session tokens through
`clientsecrets` and `upstreamtokens`, the code the server stores them with, so
the seeded organization's values follow its organization encryption state
(`platform_key`, `dual_write` or `org_kms`) like any other organization's. A
postflight fails the run if any of them is not stored as that state writes
it.

- Before its transaction, the seed commits the organization row and asks both
  stores whether they can write for it, which loads the data keys so sealing
  does not wait on KMS. Locally and in tests, an organization without a
  transition row starts each OAuth use case then, in `org_kms` on a fresh
  database, which the seed's transaction could not do: it holds the
  organization row the start locks.
- Deployed (any environment but local and test), the seed only uses keys the
  organization already has. It never creates a key or data key, never starts
  or changes a transition, and opens the organization's Speakeasy-managed key
  as its own service account instead of impersonating the organization
  encryption service account, which reaches every organization's key. It
  refuses customer-managed keys. Before writing, it records `platform_key`
  for each OAuth use case the organization has no transition for, so the
  product's first OAuth write for it (a session refresh, say) does not start
  one under a new key the CronJob has no access to. It never changes an
  existing transition. Before its transaction it only inserts a missing
  organization row, so a run that fails there leaves existing metadata alone.
- With `GRAM_ORG_ENCRYPTION_CREDENTIAL_ID` set, `gram demo-seed` refuses to run
  unless `GRAM_ENVIRONMENT` is set explicitly (`mise.toml` sets `local`). Its
  default, `local`, provisions keys with the in-process KMS stand-in, which
  must never reach a deployment's database.
- The purge never touches the organization's encryption configuration, keys or
  transition rows, so a reseed reuses the same KMS key and data keys.
  `TestDemoSeedSafety` fails if a reseed creates or changes them. The purge
  does delete the organization's unreadable-value records for the OAuth use
  cases, because it replaces the values they name.
- Without `GRAM_ORG_ENCRYPTION_CREDENTIAL_ID`, `gram demo-seed` runs without
  organization encryption in any environment: seeded organizations must then
  be in `platform_key`, and one in another state fails the run.
- The CronJob gets the server's `GRAM_ORG_ENCRYPTION_*` settings. Its service
  account needs `roles/cloudkms.cryptoKeyDecrypter` on the demo
  organization's managed key and nothing else in KMS: without it, a run for a
  seeded organization outside `platform_key` fails closed. Grant it on that
  one key (its resource name is in `gcp_kms_keys`), never on the key ring and
  never as impersonation of the organization encryption service account.
  Move the grant if the organization's key ever changes.
- Enrolling the demo organization, when it already has a managed key (its
  `organization_encryption_configs` row exists): grant decrypt on that key,
  wait for the grant to apply, then enroll it from the product, which creates
  its data keys.
- Enrolling it when it has no key yet: enrolling creates the key, so the grant
  cannot come first. Suspend the CronJob, enroll the organization, grant
  decrypt on the new key, wait for the grant to apply, then resume the
  CronJob. A run between enrolling and the grant fails closed.
- The demo Jamf device integration credential is still a raw platform-key
  placeholder. Store it through `devicecredentials` before enrolling the demo
  organization in `device-integration-credentials`.

### Billing usage summaries

The ClickHouse seed deletes the demo tenant's
`billing_meter_daily_summaries` rows before deleting its raw meter rows. The
runner waits until both deletions are visible, then the fresh
`billing_meter_readings_by_time` inserts synchronously trigger the incremental
materialized view. This makes each seed run scoped and repeatable without a
full-history reporting scan or a separate rebuild.

Summaries have UTC-day precision. Every physical delivery contributes to the
daily `SummingMergeTree`; producer-side deduplication is responsible for
preventing unwanted duplicate accounting.

## Local-only fixtures

`gram demo-seed --local` runs `RunLocalFixtures`
(`server/internal/demoseed/local.go`) after the seed, adding what a developer
needs and the shared demo org must never have:

- **You.** A `users` row derived from `git config user.email` exactly as the
  dev-idp derives it, a membership, the Admin role, platform super-admin, and
  a direct `chat:read` grant (Admin deliberately omits it, and without it the
  Agent Sessions list would hide every seeded chat because they belong to the
  fictional teammates).
- **Fixed credentials.** A `seed-key` API key, a well-known constant rather
  than a generated value — so `mise.toml` ships `GRAM_API_KEY` as a checked-in
  default and nothing is written back into `mise.local.toml` after a seed run.
  `server/.golangci.yaml` carries a narrow, commented `G101` exemption for it:
  it is a genuinely hardcoded credential, deliberately, scoped to one
  developer's database.
- **A default environment**, the global `Gram Recommended` MCP registry row
  (not tenant-scoped, so it cannot live in the seed proper).
- **Working upstream servers.** The seed has five working MCP servers: three
  named for the configuration they test, plus Linear and Notion, real
  vendors. (The local fixtures add an Enterprise Sign-In (ID-JAG) Server,
  below; it does not exist in the public demo org. Acme Wiki, a display-only
  Enterprise Managed Authorization example, is seeded disabled in both.) Most
  of the setup is shared, so the same servers work in the public demo org and
  in the local org right after `mise run seed`; the local fixtures add only
  what needs the developer's machine (below).

  Every Speakeasy server hosts the demo MCP fixture
  (`server/internal/demoseed/fixture`) under `GRAM_SERVER_URL/rpc/demoseed`
  (under `/rpc` because the deployed ingress sends `/rpc` to the API server).
  It holds fake data only (notes) and offers: an OAuth 2.1 server (sign in by
  picking an email; dynamic registration, client ID metadata documents, PKCE,
  refresh rotation, tokens bound to the requested resource), MCP endpoints
  `/mcp/oauth`, `/mcp/shared` and (locally) `/mcp/ema`, and a stub of the demo API at `/acme-api`.
  It also serves endpoints the seed does not use: a DCR-only authorization
  server at `/dcr`, `/mcp/own-token`, `/mcp/open` and a token page at
  `/tokens`.
  Its credentials live in `fixtureauth` and are checked in on purpose: they
  guard nothing real. The shared seed's last phase before postflight
  (`fixture_servers.go`) points the servers at it and gives every live seeded
  sign-in real fixture tokens:

  | Server                             | Slug                        | Tests                                                                                                                    | Reaches                                                                                                                                        |
  | ---------------------------------- | --------------------------- | ------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- |
  | OpenAPI Server                     | `openapi-server`            | A public server generated from an OpenAPI document; callers bring an OAuth token from the API's own authorization server | The fixture's API stub (`ACME_SERVER_URL` system environment); its external OAuth server (slug `openapi-server`) is the fixture's              |
  | Example OAuth                      | `example-oauth`             | Each person signs in upstream: expiry, refresh, scope pins, agent connections                                            | `/mcp/oauth`, through a client ID metadata document client; seeded sign-ins hold fixture tokens; also offers the "Shared service token" client |
  | Example Shared Credential          | `example-shared-credential` | One static shared credential for every caller                                                                            | `/mcp/shared` with the checked-in example shared token as a static Authorization header (not sensitive)                                        |
  | Enterprise Sign-In (ID-JAG) Server | `enterprise-sign-in`        | Sign-in through the company identity provider, exchanged for an ID-JAG                                                   | Local org only: `/mcp/ema` through the dev-idp (below); not seeded in the public demo org                                                      |
  | Linear                             | `linear`                    | A real vendor; each person signs in to their own Linear account                                                          | `https://mcp.linear.app/mcp` (below)                                                                                                           |
  | Notion                             | `notion`                    | A real vendor; each person signs in to their own Notion account                                                          | `https://mcp.notion.com/mcp` (below)                                                                                                           |

  Each server's endpoint is `<org>-<slug>`. The OpenAPI document
  (`server/internal/demoseed/openapi.yaml`) declares two security schemes,
  `oauth` (authorization code at the fixture) and `apiKey` (an Authorization
  header), as alternatives (`security: [{oauth: []}, {apiKey: []}]`); the seed fills in the
  deployment's fixture URL when it uploads it. Speakeasy lets a hosted server
  use one auth method, and the OpenAPI Server uses the outbound OAuth one: it
  needs no Speakeasy sign-in, and its tools forward the caller's fixture
  token to the API stub.

  The Enterprise Sign-In (ID-JAG) Server is added by `local_ema.go`, in the
  local org only, and only when the dev-idp is reachable. The dev-idp plays the company identity provider: the seed
  creates its EMA app, resource, trust rule and the developer's assignment
  over the dev-idp's control RPC, and provisions the developer in the org's
  directory (federated sign-in admits only directory-provisioned people). The
  server's own organization sign-in federates through the dev-idp; Speakeasy
  then exchanges the developer's ID token for an ID-JAG at the dev-idp and
  redeems it at the dev-idp's `/resource-as/<slug>` authorization server,
  whose access token the fixture's `/mcp/ema` checks by introspection. One
  client id (`GRAM_IDP_CLIENT_ID`) serves all three legs, with a checked-in
  local secret. A dev-idp that cannot be reached leaves the server
  display-only, as it is in the public demo org, where no identity provider
  issues ID-JAGs.

  Linear and Notion (`vendor_apps.go`) are set up in every org as an admin's
  Auto-Configure would: the vendor's authorization server, a client ID
  metadata document client served at the deployment's own URL
  (`GRAM_SERVER_URL`, which the prod CronJob sets), and the server's links to
  both. The vendor fetches the document when someone signs in, so in the
  public demo org each visitor signs in to their own account. Locally a vendor
  cannot reach the document on localhost, so the seed registers a public
  client at the vendor's `/register` and puts it in that client's place. The
  client ids are cached in `GRAM_DEMOSEED_CACHE_DIR`
  (`local/cache/demoseed-<vendor>-client.json`, gitignored) per callback URL,
  so reseeding reuses them. Signing in needs your own account, and the tools
  return your real data: mask it in any recording. Offline, the local seed
  warns and keeps the metadata document clients, which cannot sign in
  locally.

The fixtures are idempotent, and everything they write is either upserted by a
fixed id or cascades from the seeded deployment/project, so a reseed rolls
forward cleanly. There is no completion marker: the seed is fast and
idempotent, so `mise run seed` simply always runs.

Not covered, deliberately: real OpenAPI/functions **deployments** through the
API. The seed fabricates the tool stack in SQL, which is what the dashboard
reads, but it never exercises upload → parse → tool generation. Testing that
pipeline is a test's job, not the seed's.

## Iteration loop

1. Edit the seed phase (and its sqlc queries) in `server/internal/demoseed/`;
   run `mise run gen:sqlc-server` after changing a query.
2. `mise run seed:demo`, verify per `verify.md`.
3. Run the safety test (below), fix until green, tick the page in `PAGES.md`,
   commit. Prod picks the change up on the next release.

## Safety test (required CI check)

`TestDemoSeedSafety` (`server/internal/demoseed/safety_test.go`) is the
merge-blocking guard for every seed change, run by the standalone
`demo-seed-safety` job in `pr.yaml` (wired into `ci-gate`). Locally:

    mise run test:server -tags=demoseed_safety ./internal/demoseed/...

The safety test is build-tagged out of the sharded server suite, while the
package's untagged `TestSeedCELCompiles` test still runs with a plain
`mise run test:server ./internal/demoseed/`. Use the tagged command above when
you need to run the safety test.

How it works: a fake "customer" tenant is provisioned by running the seed
retargeted at `otherTenantSpec`, so the customer has rows in exactly the
tables the seed touches — automatically including tables future seed versions
add. Then the real seed runs twice, with stray demo rows planted in between,
and the test asserts:

1. **Isolation** — no row outside the demo scope is modified, deleted, or
   added (full row-fingerprint snapshots in Postgres; per-table count + hash
   of non-demo rows in ClickHouse, scoped by `organization_id` /
   `gram_project_id` columns).
2. **Cleanup** — the planted stray demo rows are wiped by the rerun, so seed
   versions can always roll forward.
3. **Idempotence** — per-table row counts are identical after every run for
   published plain MergeTree tables and the merged
   `billing_meter_daily_summaries` target. Other Summing/Aggregating MV targets
   collapse rows on `now()`-bucketed keys, so they are checked for isolation
   only.

What that means when extending the seed: scope every statement to the demo
constants, pair every insert with a delete (or upsert), keep the
`gram.deployment.id: demo-seed` marker on all telemetry rows, name ClickHouse
scoping columns `organization_id`/`gram_project_id`, and register any new
globally-unique identifier family as a `Spec` field. The `gram-demo-seed`
agent skill covers these rules in detail.

## Server changes required for user access

Access is by IMPERSONATION only — demo org never gets membership rows.

1. DONE: `auth.enterDemo` (`server/internal/auth/impl.go`) switches any
   authenticated session's active org to `org_gram_demo_workspace` — and ONLY
   that org — without a logout round-trip (unlike the admin override, which
   only takes effect at the login callback). `sessions.Authenticate` accepts
   the membership-less demo session.
2. DONE: `authz.Engine.PrepareContext` gives any demo session
   `authz.DemoScopeGrants()` — the read tier of every resource (`org:read`,
   `project:read`, `mcp:read`, `environment:read`, `chat:read`, ...),
   unrestricted, and nothing that changes state: no `org:admin`, no
   `*:write`, no `mcp:connect` — for everyone, including admins with the
   override cookie. It is the same set `access.listGrants`
   reports to the dashboard, so pages gated on a scope match what the server
   enforces. Pages gated on `org:admin` (Costs, Budgets, API keys, ...) are
   closed in the demo. Writes that any member may make (chat, dashboards,
   uploads) still show their controls and return 403 from
   `authz.RequireWritable`.
3. DONE (commit ae256351c1): transcript block lifted for the demo org in
   `chat.LoadChat` via `constants.DemoOrganizationID`.
4. DONE: `authz.Engine.ShouldEnforce` forces enforcement for the demo org
   regardless of its RBAC product feature, so every handler's write check
   refuses demo sessions. The daily `gram demo-seed` run still deletes and
   reinserts the org's data wholesale, as a backstop.
5. DONE: `ImpersonationBanner` shows "Demo org — sample data" for any session
   whose active org slug is `acme-demo` (cookie no longer required); exit
   switches back to the user's own org via `auth.switchScopes`. Entry points:
   the `/explore-demo` route (stable link target) and an "explore a live demo
   org" link on the BookDemo gate. `/explore-demo` is exempt from the
   AuthProvider whitelist gate and slug-redirect logic.
6. DONE for impersonation (commits 0f8d13113e + ae256351c1) and extended to
   demo sessions: `access.listGrants` returns the demo grant set, and
   `listMembers`/`listRoles` fall through to the pure-Postgres role manager
   reads (`isImpersonatingUnlinkedOrg` treats any demo session as
   impersonating).
7. RESOLVED by data: the demo org is seeded with
   `gram_account_type='enterprise'`, so `EnterpriseGate` pages (Logs, …) are
   unlocked. Demo identity is carried by the org id constant, never by
   account type.
8. OPEN: the auth callback's org-metadata upsert overwrites
   `gram_account_type` (observed: 'demo' → 'pro' after one impersonation
   login). The daily seed run restores it, but the server should preserve the
   demo account type so the flag is trustworthy between runs.

## Customer-data rule

Everything in this directory is committed to a public repo: fictional
companies, `*@demo.getgram.ai` emails, `EXAMPLE`/`DEMO` marked fake secrets
only. Never paste real org/project/user ids here.

### Global registry (manual administration)

An empty global registry is expected in production. Once the staff admin UI is
available, staff manually create the initial servers there; production has no
JSON import command or starter-data prerequisite.

No starter inventory is shipped, and there is no automatic local import
workflow. Tenant reseeds and `RunLocalFixtures` never populate or
reset the global catalog, including staff edits and publication state.

Existing Pulse-backed demo installations remain unchanged; this is not a Pulse
cutover. Global staff-only administration is not exposed to demo customers, and
tenant seeds create no demo-prefixed catalog copies.
