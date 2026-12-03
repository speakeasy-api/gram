# AI Integrations

This package owns organization-level AI provider configuration and usage sync state. Cursor is the first provider implemented here, but the data model and service naming are intentionally provider-oriented so future integrations can reuse the same configuration and polling primitives.

## Data Model

AI integrations are split across two Postgres tables:

- `ai_integration_configs` stores provider configuration: organization, provider, encrypted API key, enabled flag, soft-delete metadata, and the telemetry project used for usage rows.
- `ai_integration_syncs` stores sync scheduling state: the completed inclusive query cursor (`poll_watermark_at`), scheduler cursor (`next_poll_after`), and final failure metadata.

A config can run several independent sync pipelines, so `ai_integration_syncs` rows are unique per `(ai_integration_config_id, schedule)`. The `schedule` column names the pipeline with provider-style values: one schedule per provider shares the provider's name (`cursor`, `anthropic_compliance`) and backs config-level reads, and the other pipelines get their own names (`anthropic_analytics_usage` and `anthropic_analytics_cost` for the Admin Analytics reports, each tracking its own endpoint's finalization watermark and failure state). All schedules are peers. The `kind` column records how the schedule checkpoints progress: `cursor` rows resume from `last_cursor_id`, `time` rows resume from `poll_watermark_at`. New time-kind rows start with the epoch watermark — the never-synced sentinel that has the time-window poller begin with its initial lookback — while cursor-kind rows start at now. Upserting a config eagerly creates every schedule its provider runs, and candidate listing lazily creates any schedule an active config is missing (see Important Invariants).

Time-kind schedules share one runner: the generic poller in `time_window_poller.go` walks the range from the schedule's watermark to the source's upper bound in windows, bulk-writes each fetched page's telemetry rows, and advances the watermark only after every page in a window is durable. Providers implement the small `source` interface: an upper-bound probe, a page fetch, and `RetryAfter` translation for provider rate-limit errors. The Cursor usage poller and both Anthropic Admin Analytics reports run on it.

Configuration and sync state are separate because provider credentials are user-managed settings, while polling metadata is operational state owned by background workers.

Cursor setup is organization-level. Anthropic and Codex compliance imports also require `external_organization_id`: Anthropic uses the Claude organization ID, while Codex cost import uses the OpenAI API organization ID (`org-*`). Today each integration attaches to the organization's first-created project automatically. A new config's time-kind schedules start at the epoch watermark, so the first poll covers the initial lookback (24 hours); replacing a key resets the provider-named schedule's watermark to one lookback ago. Re-entering a key that could no longer be read is different: if the scope is unchanged, each schedule resumes where it stopped, as long as that position is under 30 days old. Either way `next_poll_after` is in the past, so the config is due immediately.

Replacing an API key creates a new config generation: the old active `ai_integration_configs` row is soft-deleted, and a new active row is inserted with its own sync row. Settings-only updates, such as toggling `enabled` without supplying a new key, update the active row in place. Imported telemetry is not deleted when keys are replaced or integrations are deleted; each imported row carries `gram.ai_integration.config_id` so historical usage can be traced back to the config generation that imported it.

## Cursor Usage Polling

Cursor usage metrics come from Cursor's Admin API, not from hooks or OTEL. The background pipeline polls Cursor's usage event endpoint, transforms each event into the shared `telemetry_logs` schema, and writes token/cost data with `gram.event.source = "api"` and `gram.resource.urn = "cursor:usage:metrics"`. Cursor-specific metadata is stored under `cursor.*` attributes.

The polling workflows are implemented in `internal/background/ai_integration_usage_poller.go`. The background activity entrypoint lives in `internal/background/activities/poll_cursor_usage_metrics.go`, while Cursor API paging, event mapping, user hydration, and telemetry writes live in this package.

```text
Five-minute Temporal Schedule
        |
        v
+-----------------------------------+
| AIUsagePollerCoordinatorWorkflow  |
+-----------------------------------+
        |
        | candidate cutoff = workflow.Now()
        | bounded child capacity
        | stable child workflow ID per org + provider
        v
+-----------------------------------------------+
| GetAIIntegrationsCandidates activity          |
|                                               |
| Postgres: ai_integration_syncs                |
| - select next due LIMIT batch                 |
| - return config ID, organization ID, provider |
| - no claiming write or row lock               |
+-----------------------------------------------+
Coordinator starts one bounded batch, waits for it to complete, then fetches more:

+----------------------+     +----------------------+     +----------------------+
| config A             |     | config B             |     | config C             |
| start stable child   |     | start stable child   |     | start stable child   |
+----------+-----------+     +----------+-----------+     +----------+-----------+
           |                            |                            |
           v                            v                            v
+----------------------+     +----------------------+     +----------------------+
| AIUsagePollerWorkflow|     | AIUsagePollerWorkflow|     | AIUsagePollerWorkflow|
+----------+-----------+     +----------+-----------+     +----------+-----------+
           |                            |                            |
           v                            v                            v
+----------------------+     +----------------------+     +----------------------+
| SyncAIIntegration    |     | SyncAIIntegration    |     | SyncAIIntegration    |
| Usage activity       |     | Usage activity       |     | Usage activity       |
|                      |     |                      |     |                      |
| per-activity endTime |     | per-activity endTime |     | per-activity endTime |
| Cursor pages         |     | Cursor pages         |     | Cursor pages         |
| 429 sleep + heartbeat|     | 429 sleep + heartbeat|     | 429 sleep + heartbeat|
| bulk ClickHouse write|     | bulk ClickHouse write|     | bulk ClickHouse write|
| record poll state    |     | record poll state    |     | record poll state    |
+----------+-----------+     +----------+-----------+     +----------+-----------+
           |                            |                            |
           v                            v                            v
+----------------------+     +----------------------+     +----------------------+
| child complete       |     | child complete       |     | child complete       |
| OR activity timeout  |     | OR activity timeout  |     | OR activity timeout  |
+----------+-----------+     +----------+-----------+     +----------+-----------+
           |                            |                            |
           v                            v                            v
+---------------------------------------------------+
| Coordinator                                       |
|                                                   |
| waits for the current child batch to complete     |
| fetches next due LIMIT batch after the batch ends |
+---------------------------------------------------+
```

## Important Invariants

Credentials are verified before they are stored. Any upsert that would start polling on an unanswered credential — a new or changed API key or external scope, or re-enabling an integration — probes every sync schedule the provider runs with the cheapest read that schedule already makes (the upper-bound or first-page fetch, narrowed to one record). A 401/403/404 is the provider refusing the configuration: when every schedule is refused the save fails with the provider's own message and nothing is written, so no config generation exists and the poll loop never starts. Providers entitle their feeds separately (Anthropic's Compliance API and Admin Analytics reports are distinct grants), so a partial refusal still saves; the refused schedules are recorded and paused inside the upsert transaction itself, reaching the same state repeated poll rejections would after `AutoPauseAfterRejectedPolls`, without the polls. Committing the pause with the config is what keeps the refused feed out of the poll loop — both scheduled candidate selection and the post-commit immediate start skip an auto-paused schedule, and there is no window in which the schedule is due but unmarked. Anything else a probe sees — an outage, a timeout, a 429 — says nothing about the credentials and never blocks a save. Probes are bounded by `credentialProbeTimeout` and skipped for saves that change no credential (the enabled toggle off, a billing mode edit), which reuse an answer the provider already gave.

Provider failures do not fail the poll activity. When a poll ends in a provider rejection or a provider outage and that outcome is recorded on the schedule row, `PollAIData` returns success to Temporal: the failure is durable in Postgres, shown in the dashboard, and the schedule owns the retry cadence (backoff, plus auto-pause for rejections), so re-running the activity cannot change the provider's answer. Unrecorded failures and failures that are Speakeasy's own still fail the activity, which keeps activity-failure alerting pointed at unexpected errors instead of at one misconfigured integration's schedules.

Temporal workflow IDs are the per-org/provider mutex for scheduled polling. Each scheduled child workflow uses `v1:ai-usage-poller:{organizationID}:{provider}`. If another coordinator tries to start the same provider/org while a child is already open, Temporal rejects the duplicate start and the coordinator skips that config for the run.

New enabled config generations also start a best-effort immediate child workflow after the upsert transaction commits. That workflow uses `v1:ai-usage-poller:config:{configID}`, so a newly replaced key is not blocked by an older in-flight scheduled poll for the same org/provider. If the immediate start fails, the config remains due and the five-minute coordinator is the fallback.

The coordinator runs every five minutes, while each config is due when `next_poll_after <= runTime`. It starts a bounded batch of child workflows, waits for that batch to complete, then fetches the next due `LIMIT` batch. The stable workflow ID prevents another poll for the same provider/org from starting if a previous child workflow is still open.

Candidate listing asserts schedules before it reads. `ListUsagePollCandidates` first ensures every active config (enabled, not deleted, holding an API key) has a sync row for each schedule its provider runs, creating missing ones due immediately. This is forward-looking only — rows belonging to disabled or deleted configs are never extended. It then returns the due `(config, schedule)` pairs ordered by `(next_poll_after, organization_id, schedule)`, limited to the coordinator's child concurrency. Candidate rows include only the config ID, organization ID, organization slug, provider, schedule, and kind; `SyncAIIntegrationUsage` loads and decrypts the full config by ID. The coordinator does not use offset or keyset pagination because each started batch completes and moves out of the due window before the next fetch.

Polling concurrency is primarily enforced by the coordinator's bounded child batch size. `SyncAIIntegrationUsage` is still routed to the dedicated AI integration usage task queue, whose worker sets `MaxConcurrentActivityExecutionSize` as an additional guardrail.

Cursor windows are non-overlapping on success. Cursor includes both request bounds, so each request starts at `poll_watermark_at + 1ms` and ends at the activity's `endTime`. On success, `poll_watermark_at` advances to `endTime`, `next_poll_after` advances to `endTime + 1h`, and failure metadata is cleared. On the final failed `SyncAIIntegrationUsage` activity attempt, `poll_watermark_at` is left unchanged, the final error is recorded, and `next_poll_after` is rescheduled with failure backoff: the schedule's base interval doubled per consecutive final failure, bounded by a ceiling of a few hours, anchored on the later of the attempt's `endTime` and the recording time. A success resets the streak and the base cadence. A child workflow can wait behind the dedicated activity task queue; while it is still open, later coordinators skip the same provider/org via the stable workflow ID.

Child workflow failures are isolated. The coordinator waits for the current child batch to finish and continues fetching later candidates instead of failing the whole coordinator run.

ClickHouse and Postgres are not updated atomically. If ClickHouse insert succeeds but the success sync-state update fails before a retry advances `poll_watermark_at`, the same window can be re-inserted. Rows carry provider-specific event hashes — `cursor.event_hash`, `claude_chat.event_hash`, `codex.compliance.event_hash` — but ClickHouse enforces no uniqueness, so a hash only prevents double counting where a writer checks it. The Codex compliance COSTS importer does: it drops events already ingested for the project before writing (`telemetry.LogBulkDeduped`), which makes a re-inserted window a no-op for that feed. The Cursor and Claude Chat importers do **not**, so re-inserting one of their windows still double counts, and consumers needing exact-once sums from those two must dedupe by `(gram_project_id, <provider event hash>)` themselves. If the final activity attempt fails before inserting, the failure is recorded and only `next_poll_after` advances so that provider/org does not block later work.

Cost fields are intentionally separate. `gen_ai.usage.cost` currently uses `tokenUsage.totalCents / 100`. Cursor's charged amount is also stored as `cursor.charged_cents` so billing semantics can be adjusted later without losing data.

Codex cost data comes from OpenAI's Compliance Logs Platform `COSTS` files. The poller lists `GET /v1/compliance/{organizations|workspaces}/{id}/logs?event_type=COSTS&after=<watermark>`, downloads each returned JSONL file, verifies `file_sha256`, and writes one telemetry row per cost event. The feed mixes product surfaces: only events with `payload.product == "codex"` land under `codex:usage:metrics` (the URN the codex.cost.usd stream and ClickHouse agent-usage predicates match on); ChatGPT, Work, and unknown surfaces land under `chatgpt:usage:metrics`, which the summary MVs admit as agent usage; Work rows carry the `chatgpt-work` hook source (ChatGPT and unknown surfaces carry `chatgpt`) so the per-product split survives summarization — hook_source is a summary GROUP BY dimension while `codex.compliance.product` (the exact raw surface, still stamped on every row) is not, and the summaries outlive the raw-row TTL. Codex rows meter cost only: their token counts are moved off the `gen_ai.usage.*` keys at ingest because the agent-usage predicates would sum them on top of the Codex OTEL stream (the token source of truth), double counting metering for orgs running both feeds. The raw counts are preserved under `codex.compliance.{input,cached_input,output,total}_tokens`, which nothing sums — deliberately, because the COSTS feed also covers Codex surfaces the device OTEL stream never sees (cloud-delegated tasks, GitHub code review; the surface is in `codex.compliance.surface`/`client`), so a later pass can partition metering by surface and promote the counts for OTEL-invisible usage instead of re-deriving them. Non-Codex rows keep `gen_ai.usage.*` token counts since the compliance feed is ChatGPT/Work's only usage source. Each row stores `codex.compliance.event_hash`, derived from the upstream `event_id`, and the importer enforces it: the feed delivers the same `event_id` in more than one log file, so before writing a page it drops events already ingested for the project. An event with no `timestamp` falls back to its payload `day`/`hour` bucket rather than the log file's end time, so that repeated deliveries of one event agree on their event time and the dedupe lookup can find the copy already written. Upstream `CREDITS` billing values are converted to `gen_ai.usage.cost` dollars at `$0.04` per credit while retaining the raw `codex.compliance.cost_unit`. The poll watermark advances to the API's `last_end_time`; empty pages leave the watermark unchanged but still schedule the next attempt from the current poll completion time. The first Codex poll looks back 30 days (`codexComplianceInitialLookback`) rather than the shared 24-hour default: COSTS files are hourly per-user aggregates cheap to backfill, and an org's Codex history usually predates the key being configured.

Claude Chat content comes from Anthropic's Compliance API under the `anthropic_compliance` schedule, which reads two feeds per run. The activity feed is window-polled for `claude_chat_created` between the schedule watermark (less a five-minute overlap) and the run's end time (less the feed's one-minute indexing lag); a created activity carries the actor's user agent, which classifies the chat as Claude web or desktop, and IP address; both are stamped on its messages. The org-wide chat list, ordered by `updated_at` and walked forward from the schedule's `last_cursor_id`, is the only feed that reports a chat receiving new messages: the activity feed has no message-level activity, and `claude_chat_updated` records metadata edits (name, model) only, so it is not read. Every chat either feed yields has its messages fetched past the per-chat message cursor in `ai_integration_config_chats`, and a chat the list yields inherits source, user agent and IP from its newest stored message so one chat never splits across sources. Chats the list returns with `deleted_at` set are skipped; their content is gone. A chat whose messages endpoint answers 404 (content hard-deleted through the Compliance API or by retention, while the activity feed or the chat list can still name it) is skipped and counted as unavailable instead of failing the run, which would otherwise register as a provider rejection and pause the schedule; any other error still fails the run. The stored chat-list cursor carries a `chats:` prefix. A stored value without it is the activity feed token this schedule kept before it walked the chat list; it is treated as no cursor, so the first run after that change restarts from the bounded 24-hour window. Replays are idempotent: chat upserts are keyed by external chat id and messages by `(chat_id, external_message_id)`.

ChatGPT conversation content comes from the same Compliance Logs Platform, but under a different provider (`chatgpt_compliance`) because the scope differs: `CONVERSATION_MESSAGE` files are served per ChatGPT workspace (`GET /v1/compliance/workspaces/{workspace-uuid}/logs`), not per API organization, so the config's `external_organization_id` holds a workspace UUID. The importer reuses the COSTS poller machinery (time-window watermark, `file_sha256` verification, 30-day initial lookback) but sinks into the external chat tables like the Anthropic compliance import: one `UpsertExternalChat` per conversation (title, external id, resolved user) and one `chat_messages` row per user/assistant message event, deduplicated by `(chat_id, external_message_id)` so replayed windows are idempotent. Messages carry source `chatgpt` and the feed's `author.client_type` (e.g. `desktop_web`) in `user_agent`. The old stateful `/workspaces/{id}/conversations` endpoint is deprecated upstream (410) — the log-file feed is the only supported conversation surface.

The API returns poll status derived from sync state, not from a separate column. A config is `pending` before its first success or failure, `success` when `last_poll_success_at` is set without a later failure, and `failed` when failure metadata is present. The dashboard shows this status in the integration card, including the persisted error message for failed polls.

## Adding Providers

Keep shared config and poll-state behavior in this package. Provider-specific API calls and event mapping should stay behind background activities, with the provider value deciding which implementation runs.

When adding a provider:

1. Add the provider constant and validation.
2. Reuse `ai_integration_configs` for credentials and enablement.
3. Reuse `ai_integration_syncs` for query cursors, scheduler state, and failure metadata. Declare the provider's schedules in `syncSchedulesFor` so upserts start every pipeline the provider runs.
4. Add provider-specific polling inside the activity layer.
5. Emit telemetry with the shared `gen_ai.usage.*` attributes where possible.
6. Store provider-specific fields under a provider namespace, such as `cursor.*`.

## Gemini app compliance import (Google Vault)

`gemini_compliance` imports managed `gemini.google.com` text transcripts through
Google Vault. It does not import Gemini API/Vertex AI traffic, Workspace side-panel
conversations, attachments, media, or token/cost estimates.

The import is behind the `gemini-conversations-import` flag, targeted by
organization slug, while it is rebuilt to work without an uploaded service
account key. With the flag off, the dashboard hides setup (AI Integrations keeps a
delete-only row for a saved connection) and the server refuses
saves, `listOrgUnits`, retries and resuming a paused sync. Scheduled syncs
record a "turned off" message and check again an hour later instead of calling
Google. A sync already running when the flag turns off stops before its next
download or export, keeping its saved progress. These skips don't count as
failures, so they never lead to an auto-pause. Reading, pausing and deleting a saved connection still work, so an
admin can remove a stored key. An "on" counts only if the flag definitions were
confirmed in the last five minutes, so turning the flag off works even while
PostHog refreshes are failing. Local dev turns the flag on, as the dashboard
does there; PR previews treat a missing flag as off, as the server does.

Setup is two saves. The encrypted `api_key` holds only the Google service
account JSON key file, unchanged; the non-secret settings live in the config's
`settings` column so the dashboard can redisplay and edit them without the key.

1. **Credentials.** Save the key file with `delegated_user`, the Workspace admin
   the service account acts as. Speakeasy checks them with Google and finds or
   creates its own open Vault matter, `Speakeasy Gemini import`, storing its ID as
   `external_organization_id` (an explicit matter UUID is still accepted). The
   connection is saved but held: it cannot sync without an export scope.
2. **Scope.** `listOrgUnits` returns the organizational units the delegated admin
   can read, including the root (`/`). Saving one as `org_unit_id` validates it
   against that list, stores its path, and starts syncing. Select the root for
   organization-wide coverage: Vault documents `ENTIRE_ORG` as Gmail-only, so the
   importer uses an explicit `ORG_UNIT` query. Changing the unit restarts the
   backfill for the new scope.

Enable the Vault API and the Admin SDK API, and authorize the service account's
client ID for domain-wide delegation with
`https://www.googleapis.com/auth/ediscovery`,
`https://www.googleapis.com/auth/devstorage.read_only` and
`https://www.googleapis.com/auth/admin.directory.orgunit.readonly`. Directory calls
use a separate token holding only the last scope. The delegated admin needs a
Vault license, the Manage Matters, Manage Searches and Manage Exports privileges,
and permission to read organizational units; covered users need Vault licenses.
`ediscovery` grants all of Vault for every service, so the importer's Gemini-only
corpus is enforced in code, not by Google; prefer a dedicated delegated admin.
Saves only call Google when the key, admin, matter or unit changes, or when the
connection is turned on. Credentials never leave through read APIs or error bodies.

### Export lifecycle and guarantees

- Reuses the existing integration polling workflow, with one hourly activity per
  connected schedule and no workflows/timers per message. Incremental Temporal cost
  is approximately 720 child starts + 720 activities/month per enabled organization
  per namespace, plus retries; no new fleet-wide schedule is introduced.
- First sync starts 30 UTC days before connection, imports one completed UTC-day
  window at a time, and includes a 48-hour overlap. Once caught up, each export
  rechecks the latest two completed days. Current-day chats appear after UTC
  midnight; Google indexing lag beyond the overlap is not a completeness guarantee.
- A versioned cursor checkpoints the export ID, exact query window, completed-date
  watermark, and sequence. Deterministic names recover a lost create response;
  pending jobs resume across activity retries and process restarts. Export polling
  is scheduled from wall-clock time, never the historical/pending watermark.
  A periodic activity heartbeat also covers long downloads and archive parsing.
- Downloads all returned artifacts through authenticated, fixed-host, bounded
  requests. ZIP/XML complexity and total expanded size are bounded. Counts and
  error reports are validated before any transcript callbacks. Empty windows need
  explicit successful zero-count evidence; unknown or partial content fails closed.
- Failed jobs and source-reported partial exports are deleted after surfacing an
  error so retry recreates the same window. Expired jobs are recreated without
  skipping progress. Local parse/write failures retain the remote export for
  replay. Successful remote artifacts expire according to Google's 15-day policy.
- Messages go through `ChatMessageWriter.WriteExternal`, including normal outbox
  publication. Stable owner/conversation/turn/role identities deduplicate overlaps
  and replay; unresolved owners preserve their observed email without inventing
  a connected user. Transcripts carry source `gemini`, provider `google`, model,
  timestamp, and zero unreported usage. Turn visitation is chronological and
  archive-order independent; conversation creation uses the earliest observed
  turn while title/last-activity metadata reflect the latest observed turn.
  Identical text turns with identical
  timestamps and no exported request ID cannot be distinguished.

### Export format validation

The conversation parser has been checked locally against a real Google Vault XML
export. It supports `GeminiUserConversationHistory/User/Email`, conversation and
turn wrappers, `Prompt/Text`, `PrimaryResponse/{ResponseId,Text}`, request/parent
IDs, model version, and timestamps. The local input stays outside the repository;
committed regression fixtures reproduce only its structure with synthetic values.
Legacy flat element variants remain supported.

Google does not publish an XML schema or concrete XML example on the referenced
export-contents page. Unknown rich content is rejected without advancing progress.
Conversation-XML verification is separate from validating a complete export's
count/error reports and an authenticated API export/download cycle. Unsupported
layouts require a parser update, not skipping the file.

Sources: [Query](https://developers.google.com/workspace/vault/reference/rest/v1/Query),
[exports](https://developers.google.com/workspace/vault/guides/exports),
[Gemini export contents](https://knowledge.workspace.google.com/vault/exports/vault-export-contents).

Platform MCP assessment: no AI integration provider has a Platform MCP tool,
and Gemini setup needs a service account private key, which agent tools must not
handle. `listOrgUnits` only serves that setup flow, so it adds no MCP tool either;
schedule status and pause stay in the shared per-provider schedule API. Command K
keeps the existing AI Integrations page action; fixed provider entries have no
separately named resource detail route to index.
