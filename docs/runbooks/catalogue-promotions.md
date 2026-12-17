# Remote MCP catalogue promotion

Staff review healthy remote MCP deployments and publish explicitly approved
provider metadata into the shared catalogue from the admin dashboard or Admin
MCP. Publishing records the catalogue entry and pending setup-guide delivery
atomically. Staff track qualification and guide progress in the admin workflow.

## Configure delivery

Configure the process running the shared worker (`worker`, or `start` when it
runs the worker). Linear intake and GitHub guide delivery are independent:
configure either, both or neither.

| Variable                                     | Purpose                                                                                                                                       |
| -------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `GRAM_CATALOG_PROMOTION_DELIVERY_PAUSED`     | Set `true` to suspend guide delivery and intake while retaining pending jobs, candidate discovery, and progress metrics. Defaults to `false`. |
| `GRAM_CATALOG_INTAKE_LINEAR_API_KEY`         | Linear API key for factory intake tickets. Environment only. Requirements below.                                                              |
| `GRAM_CATALOG_INTAKE_LINEAR_TEAM_ID`         | Team that receives intake tickets. Unset leaves intake pending.                                                                               |
| `GRAM_CATALOG_INTAKE_LINEAR_PROJECT_ID`      | Project for intake tickets. Optional for filing, required for factory routing.                                                                |
| `GRAM_CATALOG_INTAKE_LINEAR_DELEGATE_ID`     | Factory agent user the tickets are delegated to. Optional for filing, required for factory pickup.                                            |
| `GRAM_CATALOG_GUIDES_GITHUB_APP_ID`          | GitHub App that files guide requests.                                                                                                         |
| `GRAM_CATALOG_GUIDES_GITHUB_INSTALLATION_ID` | That App's installation on the guide repository's owner.                                                                                      |
| `GRAM_CATALOG_GUIDES_GITHUB_PRIVATE_KEY`     | The App's PEM private key. Environment only.                                                                                                  |
| `GRAM_CATALOG_GUIDES_GITHUB_REPOSITORY`      | Guide repository, default `speakeasy-api/mcp-setup-docs`.                                                                                     |

Credentials are environment-only; there are no command-line credential flags.

**Linear key.** Create the key as a dedicated Linear service account, not an
employee, so tickets are not attributed to a person and the key survives staff
changes. Restrict it to the intake team with **Read** plus **Create and update
issues** only, Linear's narrowest issue-writing permission. Leave **Write**,
**Create comments** and full access off. The worker's only write is
`issueCreate`, which also sets the delegate, so it never updates an issue. Read
finds a previously filed issue before retrying and checks the team, project and
delegate. Do not reuse the
factory delegate's OAuth app: requesting a different scope set replaces that
app's credentials. Missing credentials leave work pending; rejected credentials
stop the batch without charging the ticket a retry.

**GitHub App.** Guide delivery authenticates as a GitHub App and mints one-hour
installation tokens in-process, restricted to the guide repository and to
Issues read/write, Contents read, Pull requests read and Metadata read. No
GitHub token is stored. Use a dedicated App installed only on the guide
repository with exactly those permissions, rather than the plugin publishing
App, which holds repository administration rights on another organization.
Store the private key in Secret Manager and restart workers after rotating it.
The worker refuses to start with a partial App configuration or the retired
`GRAM_CATALOG_GUIDES_GITHUB_TOKEN`. Without an App, guide requests that
promotion still owns stop at `docs_not_configured`.

Cloud KMS signing (the App key imported into an `ASYMMETRIC_SIGN` RS256 key, as
in `kms-signing.tf`) would keep the key out of the pod entirely. It is deferred:
the worker's Kubernetes service account maps to the shared application service
account, so a KMS grant would let every server workload sign App tokens. It needs
a worker-only Google service account first.

Set `GRAM_CATALOG_PROMOTION_DELIVERY_PAUSED` to hold both guide delivery and
intake while keeping discovery and progress metrics active. A Temporal pause
on `v1:catalog-promotion-docs:<task queue>` (`:main` on the shared worker)
stops the shared delivery schedule, including intake and its progress metrics.
The admin, MCP, and private ingress processes do not consume these delivery
settings or construct the GitHub delivery client. Provision credentials only to
the intended shared worker process.

App installation tokens trigger Actions, so the **Guide draft** workflow fires.
Actions' built-in `GITHUB_TOKEN` suppresses most follow-on workflow events and
is unsuitable for this integration. The repository needs its `guide:draft`
label, enabled **Guide draft** workflow, `OPENROUTER_API_KEY`, and configured
publisher credentials. Missing or invalid credentials never count as queued
delivery.

The worker requests Issues write, Contents read, Pull requests read and
Metadata read together when it mints each token. If the App lacks any one of
them, GitHub refuses the token, so every direct delivery stops at
`docs_not_configured`, including reconciliation of earlier request issues. The
same happens when the installation is on a different owner: the worker refuses
a token GitHub grants for another owner's repository of the same name. Fix the
App or installation, then retry each promotion. A lookup refused after a
successful mint also stops at `docs_not_configured`. No guide request is filed
while either fails. GitHub rate limits and outages while minting are retried
automatically, after GitHub's stated delay when it gives one.

### Linear-only delivery

Intake can run without the GitHub App. While intake is configured, delivery
holds every unattempted guide that has a pending intake ticket, so a new
approval hands its guide to the factory (`docs_outcome = 'factory'`) and never
files a GitHub request. The worker then needs no GitHub access. The factory checks the guide
repository for a published guide, an active request or an open PR itself, as
the ticket instructs, and the **Guide draft** workflow preflights existing
factory work.

Three cases still need GitHub delivery or a manual owner:

- guides promotion already attempted, including earlier `docs_not_configured`
  approvals;
- approvals made before intake existed, which have no intake UUID and are not
  held even with no guide attempts;
- guides intake releases after a confirmed non-create.

All three stop at `docs_not_configured` and wait for staff. Reconcile them by
hand rather than retrying them in bulk.

Each delivery run settles a `docs_not_configured` request once the setup guide
export pinned in the server binary ships a guide with its approved slug, and
guide delivery targets the default guide repository. The request becomes
`existing_guide` without any GitHub or Linear call, so nothing is filed or
retried. An endpoint match alone never settles a request.

A guide merged after the pinned version stays invisible until the module bump
deploys, and nothing settles while the delivery schedule or the worker's
delivery pause holds delivery. If a merged guide with the approved slug is
expected in the default repository, wait until the bump that ships it has
deployed and an unpaused delivery run has completed, then check whether the
request settled. Otherwise reconcile straight away: a missing GitHub App can
park an approval before its first guide request was filed, so there may be no
guide to wait for. Either way, check published guides, open guide PRs and
request issues by both slug and endpoint, because an older approval's slug can
differ from the guide that shipped for it. If nothing accounts for the
promotion, confirm delivery config with a production operator and retry it
only after the user confirms.

Ship generated database migrations in a separate migration-only PR and apply
them before merging and deploying the API and worker change. Configure external
delivery only in the intended shared worker. Local and preview environments
should leave credentials unset and set delivery paused. Every public guide
request comes from a staff-approved promotion.

The delivery pause switch takes effect when workers restart with the updated
configuration. Roll it out to every worker polling the shared queue. To halt
an already-running batch, cancel that Temporal workflow as well; its heartbeats
allow cancellation to reach blocked requests. An external request already
accepted by GitHub cannot be undone by cancellation. Reconciliation recovers
its receipt on the next permitted attempt.

## Staff UI and MCP

The admin catalogue workflow opens on active candidates, newest first by discovery
creation time, with status filters for all candidates, rejected, archived, and
published entries. Reject and Archive remove unpublished candidates from the active
queue and suspend automatic qualification until Restore. These actions preserve the
source and are distinct from unpublishing a catalogue entry. Restore requires fresh
eligibility before publication. Each change checks the reviewed curation revision.

The review form suggests an editable title, catalogue name, guide slug, shared
endpoint, authentication, and observed documentation URL where available. Source
metadata is untrusted and may be private: staff must check each value and explicitly
confirm it is suitable for public distribution. Credentials, query strings, fragments,
and arbitrary endpoint paths are not suggested. Descriptions and missing official
documentation references require staff input; the form does not invent them.
Suggestions never overwrite edits on refresh. Guide status and retry information
remain visible through the Published filter after promotion.

When the shared endpoint matches exactly one existing setup guide, the form
suggests that guide's slug. Under the slug field, the form shows one of three
messages as the slug is edited:

- **Neutral note:** the slug is the guide for this server's endpoint.
  Publishing links to that guide and requests no new one, which is expected.
- **Amber warning:** another guide already uses the slug. Publishing would
  still link to that guide and request no new one, so keep the slug only if it
  is the same provider.
- **Muted hint:** no guide uses the slug, so publishing requests a new guide.
  The hint names the pinned guides version.

The check uses the guides embedded in the server (`setupguides.PinnedVersion`),
so it can lag the docs repository's `main`; delivery rechecks GitHub before
requesting a guide. Admin MCP promotion runs the same exact-slug check and
reports it in the `setup_guide` receipt field after publishing, with only two
messages: any slug that already belongs to a guide gets the warning wording,
including this server's own endpoint guide, and a free slug gets the
pinned-version note. Neither blocks publication, so check the slug with the
user before promoting.

Enable staff Admin MCP using `GRAM_ADMIN_MCP_ENABLED` and its independent
`GRAM_ADMIN_MCP_SIGNING_KEY`. For writes, set `GRAM_ADMIN_MCP_WRITES_ENABLED=true`,
which exposes every write the server implements whose optional dependencies are
available.
Write tools apply immediately. There is no server-side preview or approval, so
the agent must show the exact change and get your explicit confirmation before
calling one.

Admin MCP uses the same business service and canonical targets as the dashboard.
`list_registry_promotion_candidates` accepts the same status filters and returns
newest-first pages. Use `curate_registry_promotion_candidate` to reject, archive, or
restore an exact candidate.
Private source-derived suggestions are confined to the staff review form; Admin MCP
retains bounded evidence and requires independently supplied public metadata.
Retrying documentation changes only the delivery attempt state, never the
approved public metadata or catalogue publication. Completed guide receipts
remain completed. Retained promotions can be recovered after their source
project is deleted; organization, promotion ID, and delivery revision remain
checked against the stored receipt.

Platform MCP assessment: shared catalogue publication and guide recovery remain
staff capabilities. Customer Platform MCP remains a consumer through existing
catalogue discovery tools and native catalogue rollout rules. No customer
publishing or recovery tool is added.

Demo seed assessment: one synthetic, ineligible candidate is seeded with
organization-scoped cleanup and postflight checks. The demo organization is
excluded from qualification. The fixture does not publish a global entry or
create a guide request.

## Eligibility and public review

Qualification observes the last 14 days after the latest source configuration
change. A candidate needs at least 10 successful direct calls across two UTC
days, activity within 48 hours, and no observed errors or unknown outcomes.
Missing or disabled telemetry does not demonstrate health. Custom connection
headers and disabled deployments are ineligible. Evidence must be refreshed
within 15 minutes before promotion.

Staff supplies the public provider identity, title, description, endpoint,
documentation URL, guide slug, and authentication mode (`none` or `oauth`).
The catalogue publishes the provider identity, title, description, endpoint, and
documentation URL. The guide slug and authentication mode go to the guide factory.
Do not include customer identifiers, private endpoints, credentials, connection
headers, or customer-specific instructions.
Verify the endpoint and setup information against public primary sources.
The approved endpoint must match the observed deployment. Credentials, URL
query strings, private hostnames, and unsupported ports are rejected. Source
credentials and private display names are never copied automatically.

Promotion excludes endpoints already in the native catalogue and serializes
competing promotions of the same endpoint. Existing manual registry creation
retains its support for entries or versions sharing an endpoint and does not
participate in promotion endpoint locking. Avoid creating a manual entry while
promoting the same provider. Existing native catalogue rollout remains unchanged.

## Guide lifecycle and recovery

1. Promotion atomically publishes a catalogue entry and records pending delivery.
2. The dispatcher reconciles a GitHub issue by stable public guide slug. An
   earlier request issue always wins, including while its factory PR is open.
3. Without one, it checks the default branch for `guides/<slug>/meta.yaml`. If
   present, it records `existing_guide` with a link to the guide and files nothing.
   GitHub also answers 404 when the token lacks Contents read, so a missing file
   only counts as absent once the `guides` directory reads successfully.
4. Otherwise it looks for an open PR changing any file under `guides/<slug>/`. If
   one exists, it records `guide_in_review` with a link to the PR and files nothing.
5. Otherwise it creates the issue, then separately adds `guide:draft`.
6. The existing factory researches, drafts, reviews, validates, and opens a PR.
7. A maintainer reviews and merges the PR; existing repository workflows publish it.

The checks exist because the factory researches and rewrites a whole guide on
every trigger. A guide written outside promotion (for example, alongside the
catalogue change itself) must use the same slug staff choose at promotion, or
promotion requests a second guide. The review form's slug warning helps staff
pick the existing slug.

`existing_guide` is final: promotion never refreshes an existing guide. Refreshes
go through the setup docs repository's `guide:stale` sweep. `guide_in_review`
rechecks the PR daily without counting as a failure. When the PR merges, the next
check records `existing_guide`. When it closes unmerged, the next check files a
request as normal. A PR still open 14 days after it was first seen becomes
`needs_attention` with `docs_guide_pr_stalled`. Merge or close it, then retry. A
retry restarts the 14-day clock.

Claiming intake reserves an unattempted guide (`factory_pending`) before the
worker contacts Linear. The reservation survives lease expiry, missing worker
credentials and lost responses. A receipt changes it to `factory`, which means
handoff, not publication. A previously attempted guide stays with promotion.
Only a confirmed non-create releases the reservation. An exhausted create
budget or a withdrawn overlay with an earlier attempt triggers lookup by issue
UUID, not another create. If lookup fails permanently, reconcile that UUID in
Linear before releasing any guide. Never start a second draft on a timeout.

### Intake rollout and rollback

**Before enabling delivery**

- [ ] Credential owner: confirm the Linear key belongs to the service account,
      is restricted to the intake team with the permissions above, and can read
      the team, project and delegate by ID (see below). Record the Secret
      Manager name only. A GitHub Actions catalogue audit key does not configure
      workers. If guide delivery is in scope, confirm the guide App's ID,
      installation and permissions, and record only its key's Secret Manager name.
- [ ] Factory owner: confirm the team, project and agent user IDs for
      `GRAM_CATALOG_INTAKE_LINEAR_TEAM_ID`, `GRAM_CATALOG_INTAKE_LINEAR_PROJECT_ID`
      and `GRAM_CATALOG_INTAKE_LINEAR_DELEGATE_ID`. The last two are optional for
      filing an issue, but required here for project routing and factory pickup.
- [ ] Guide owner: inventory all unfinished guides still owned by promotion,
      not just `docs_not_configured` failures. Include approvals without an
      intake UUID and guides already attempted or queued. Check published
      guides, request issues and open PRs. Keep GitHub delivery available, or
      name a manual owner, until each guide is reconciled. Do not bulk retry
      old approvals.
- [ ] Release owner: confirm access to the shared Temporal namespace and identify
      all workers polling the queue. Use worker-only secret references, never
      shared environment settings. Stage delivery paused. Add each key's first
      Secret Manager version before the opt-in merges: the worker's secret
      reference is required, so new worker pods cannot start without it. After
      a credential rotation, verify secret sync and restart workers to pick up
      the new values.

**Check the Linear key by ID without filing anything.** Read the key into the
shell from Secret Manager and keep it out of history and logs. Compare each
returned ID with the configured value; display names are not evidence.

```graphql
query ($team: String!, $project: String!, $delegate: String!) {
  viewer {
    id
  }
  team(id: $team) {
    id
  }
  project(id: $project) {
    id
    teams {
      nodes {
        id
      }
    }
  }
  user(id: $delegate) {
    id
    active
  }
}
```

The viewer must be the service account, the project must list the team, and
the delegate must be active. Read access does not prove that the key may set
`delegateId` on create. The first verified approval below proves it. If Linear
refuses the delegate, no ticket is filed. A permission error leaves the approval
pending without using a retry. An input rejection on the first attempt releases
the guide back to promotion and needs staff attention.

**Cutover**

- Enable intake and guide delivery separately; intake can go first (see
  Linear-only delivery). Deploy an image with GitHub App support to every
  worker before setting the guide App values. Older images ignore them, so
  their guide requests stop at `docs_not_configured`.
- Workers with GitHub App support refuse to start while
  `GRAM_CATALOG_GUIDES_GITHUB_TOKEN` is set, even with delivery paused. In an
  environment that still injects it, pause and drain delivery, remove the
  injection before any new worker starts, and keep delivery paused until App
  authentication is verified. Check every source: chart values, shared env and
  secrets, and manual overrides.
- Apply `20261211233224_catalogue-promotion-intake.sql` before any image whose
  generated queries read it. Verify the applied version, not just migration CI.
- Pause the shared Temporal delivery schedule and drain running jobs before
  enabling intake. Older workers do not honour reservations and their local
  guide pause may still allow Linear writes.
- Pause approvals during the API cutover or reconcile approvals without an
  intake UUID afterwards. Existing approvals are not automatically backfilled.
- With delivery paused, verify the API rollout and catalogue sync. Recheck
  guide ownership and review every approval with an `intake_issue_id` but no
  `intake_filed_at`, including delayed retries. Approvals made without Linear
  credentials can already have UUIDs. Once configured, the worker automatically
  selects up to 50 due approvals per run, oldest first, regardless of guide
  status. Keep delivery paused until every pending dispatch is safe for the
  configured team, project and delegate.
- Check the image and configuration references on every worker, not token
  values. Once all support reservations, clear the worker pause, wait for the
  rollout to finish and recheck the queue before resuming the schedule.
- Verify one new staff-approved promotion with an unattempted, unqueued guide
  (`docs_attempts = 0`, `docs_queued_at IS NULL`). Track its `intake_issue_id`
  across runs until processed. A backlog can delay it beyond the first run.
  Confirm `intake_filed_at` is set and `docs_outcome = 'factory'`. The stored
  issue URL must point to one ticket in the expected team and project that
  assigns the guide to the factory for the correct slug. Verify the delegate
  starts work and check the following run for duplicate tickets or requests.
- Before rollback, pause and drain again. Keep the columns. Reconcile outstanding
  UUIDs and guide assignments before resuming workers that ignore reservations.

`queued` means the factory accepted the issue trigger. It does not mean the guide
has been generated, merged, or published. Follow the linked issue and factory
workflow for subsequent progress. Factory runs marked `guide:blocked` require
operator input through the existing repository process. The dispatcher checks
historical label events because the factory removes the trigger while processing;
it does not automatically repeat a previously triggered factory run.

Transient failures use persisted delayed retries, starting at one hour with
exponential backoff. Five consecutive failed or interrupted attempts require
staff attention. Each attempt is bounded, and a failed record moves behind other
due work. Rate-limit responses defer the next attempt until at least the
provider's retry time; manual retry cannot bypass this delay. Invalid
configuration, conflicting metadata, and other permanent failures become
`needs_attention`. Resolve the
underlying problem, then explicitly retry from the admin UI or Admin MCP.
Success receipts are never cleared by retrying another attempt.

Guide issue reconciliation scans at most 100 pages of 100 issues, events or open
PRs, and also obeys the attempt deadline. Reaching a history limit blocks creation to
avoid duplicates; large repositories may require indexed reconciliation.
The changed-files check is the exception. GitHub lists at most 3000 changed
files per PR, and a larger PR only counts as changing a guide when one of the
listed files is in that guide's folder. An open guide PR whose folder only
appears after the first 3000 files is missed, so a duplicate request can be
filed. That trade-off keeps one oversized, unrelated PR from blocking every new
guide request while it stays open. The worker caches each open PR's changed
guide folders by head commit, so later checks list files only for new or
updated PRs.
An issue with the same marker but a different body requires manual reconciliation.
Preserve the original body and put factory questions and answers in comments.

A crash after GitHub accepts a write but before Postgres saves its receipt is
recovered by issue/label reconciliation. Database locking serializes effects
for a promotion; public guide slugs are unique. Operator retry preserves the
same public identity and does not repeat catalogue publication.

## Scheduling, bounds, and monitoring

One shared-worker schedule runs hourly, with overlapping runs skipped and a
bounded catch-up window. Each tick has two activities: candidate discovery and
guide dispatch. Delivery still runs if discovery fails. Activities attempt once
per tick; persisted due times control later attempts. Preview queues do not
register the shared schedule. There are no per-tenant workflows or per-call signals.

Each activity selects at most 50 records with a three-minute batch deadline.
Source checks have a ten-second deadline and guide attempts have a 45-second
deadline, so one slow record cannot consume the full activity timeout. A
five-second independent cleanup budget preserves attempt receipts during
cancellation. Heartbeats carry no tenant
information. Durable database receipts, rather than heartbeat payloads, determine
what work remains after restart.

Progress gauges are exported through the existing Temporal metrics handler:

- `catalog_promotion_pending_docs`: guide requests waiting for automatic delivery, excluding those waiting on an open guide PR.
- `catalog_promotion_needs_attention`: requests needing staff intervention.
- `catalog_promotion_oldest_pending_seconds`: age of the oldest request awaiting automatic delivery, excluding those waiting on an open guide PR.
- `catalog_promotion_guide_in_review`: requests waiting on an open guide PR.
- `catalog_promotion_last_discovery_timestamp_seconds`: latest persisted discovery attempt.
- `catalog_promotion_discovery_failures`: sources whose latest discovery failed.
- `catalog_promotion_delivery_paused`: whether this worker has delivery paused.
- `catalog_promotion_batch_failures`: failed activity batches, tagged by phase.

Alert on sustained backlog age, any requests needing attention, and stale
discovery when sources exist. A successful workflow alone does not establish
that every source qualified or every guide was generated. Metric-read failures
fail the dispatch activity rather than silently reporting success. These metric
signals ship with the implementation; deployment-specific alert rules must be
configured in the monitoring system.

Temporal actions/month: about 720 starts + 1,440 activities = 2,160 per shared
namespace, plus delivered heartbeats for active batches. A conservative ceiling
before SDK throttling is approximately 46,800 actions if both activities consume
their full ten-minute timeout every hour (one initial heartbeat plus one every
20 seconds). Normal budgeted batches cost less. The schedule count is fixed;
database and telemetry work scales with the bounded batch of remote deployments.
A fleet of 500 sources requires roughly ten hourly discovery batches, with more
time when failures or record deadlines exhaust the batch budget.

## Code replacements that require credentials

A draft or a replacement missing its required OAuth client leaves the live
promotion in place. For a same-name replacement, discovery and Add still use
that overlay. A differently named replacement matching its endpoint is stored
as a draft without claiming the overlay's Okta names. Once code takes over,
removing credentials does not free the endpoint for republication: restoring
credentials could otherwise expose two listings without a seed run. Provision
the client first, then have the operator run `gram app-seed --name mcp-catalogue`
with the current deployed build and normal environment settings, or let the
next deployment run the seed. Saving the credential alone does not run the
seed. Verify that the code entry is published and the old overlay is retired.

## Rollout verification

Run domain, transport, Temporal, admin MCP, and UI tests without production
credentials. In staging, use a public test provider and dedicated guide repository.
Verify one catalogue entry, one guide issue and factory run, visible retry state,
and recovery after a lost response. Confirm pausing preserves pending jobs and
resuming does not repeat completed effects. Confirm the eventual guide PR before
enabling production delivery. Promote one slug that already has a guide and
confirm no issue is filed (`existing_guide`). Promote one slug with an open guide
PR and confirm `guide_in_review`, then `existing_guide` after the PR merges.
