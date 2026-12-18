# Chat transcript encryption (DNO-1573)

Six `chat_messages` columns are protected fields: `content`, `content_raw`, `tool_calls`, `tool_outcome_notes`, `tool_call_summaries` and `storage_error`. `chat_message_transcripts` holds them encrypted with the organization's key. `transcriptstore.Transcripts` is their only writer and serves chat loads; other reads stay plaintext until rollout step 5.

## Modes

- **Plaintext:** no transcript.
- **Shadow:** plaintext and transcript. Reads and updates decrypt the transcript and compare it with the plaintext; a mismatch is logged by field size, never contents, and plaintext wins. `Backfill` reseals from plaintext; run it in shadow mode to prepare a project for its first encrypted activation.
- **Encrypted:** transcript only, plaintext columns empty; inserts never write plaintext; a missing transcript is an error. Existing messages are not migrated: a message with no transcript fails every read.

`project_chat_transcript_modes` stores the mode of each project; no row means plaintext. Staff set it on the admin page **Chat transcript backfills**, for one project or a whole organization, and each change is a staff-only audit event in the same transaction. A project only moves forward: plaintext, then shadow, then encrypted.

The switch to encrypted mode checks once, when staff press the button, that the project has been in shadow mode for 5 minutes and that every message has a current transcript. The wait lets writes that began before shadow mode finish, so no message without a transcript can appear after the check. Encrypted mode is final. After cutover, a message without a current transcript is a repair case.

A write reads the mode in its own transaction, so a change reaches every writer at once, and a write that cannot read the mode fails. A read may use a mode its process read up to 10 seconds ago. That is safe: a read opens every transcript it is served, and one that expected plaintext but loads a message kept only in its transcript fails with `ErrTranscriptNotOpened` instead of serving it as empty, so the caller retries.

A process that starts before the mode table is in use does not read it. Change modes only after every process runs this version. `GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS` stores shadow mode at startup for the projects it lists, for one release.

## Reads

Every query that reads the protected fields lives in `transcriptstore/internal/plainrepo`, so only `Transcripts` can call it. Each one joins the message's transcript, which `Transcripts` opens with the rules above. The `no-plaintext-transcript-read` glint rule rejects a read, an insert or a raw update of them anywhere else.

SQL that derives a value from the protected fields instead of returning them reads the metadata every write stores beside the row (`tool_call_count`, `content_bytes`, `content_raw_bytes`, `tool_calls_bytes`), so it holds in encrypted mode: entry totals, the empty-prompt filter, the Platform MCP 128 KiB caps and the signal-evaluation history budget. The size checks and the entry totals use a plaintext column instead wherever it holds a value: it is the current body in plaintext and shadow mode, even after a writer that predates the metadata changed it. The metadata answers for them only when the column is empty, as encrypted mode leaves it. `chat_message_tool_call_ids` stays in the schema, but the application no longer writes or reads it. The SQL text match (`ListSearchWindowedMessages`, `SearchPlatformChatMessages` with a pattern) refuses an encrypted project.

`streams` only reads, so it opens transcripts without a writer or key provisioning. A process without organization encryption gets read-only `Transcripts`: a read for a project that keeps transcripts logs an error and counts `chat.transcript_shadow.plaintext_reads` with `gram.outcome:unopened`. A shadow read fails in local development and is served elsewhere; an encrypted read always fails, since its plaintext is empty. A process that still sees a project as plaintext fails a read, a correlated promotion or an update that loads a transcript-only message with `ErrTranscriptNotOpened`, so the caller retries instead of reading or rewriting an empty body. Only rows that loaded no body are checked, so plaintext reads cost no extra query. A write through them is refused.

## Search

SQL cannot match ciphertext, so for a project that keeps transcripts `SearchChat` (`chat.load` with `query`) and `SearchPlatformChats` (`search_chats`) scan messages in keyset chunks of 200. Each chunk is a joined read, opened with the rules above, and Go matches what each message serves with the SQL `ILIKE` rules, reading JSON as `jsonb::text` prints it. So a search matches exactly what a read would show: the transcript, or the plaintext when there is none or, in shadow mode, when they disagree. `chat.load` scans one chunk per call and returns a cursor; `search_chats` scans up to 1,000 messages and reports `scan_incomplete`.

## Writes

Writers open their transaction with `Begin`, which loads the key before `BEGIN`, so KMS runs outside the transaction; only the active key is cached. `transcriptstore` runs every chat message insert, and `UpdateChatMessage` every change. Both use one protector: it reads the protected fields once, writes them (empty in encrypted mode) with their metadata in the same statement, and, outside plaintext mode, seals that same value, all in one transaction. A failure rolls back; a sanity-check mismatch is logged.

Legacy transcripts with an unkeyed `source_hash` read as missing until `Backfill` reseals them.

`chat.transcript_shadow.read.messages` and `.update.checks` count every outcome.

## Rollout

1. Deploy with every project in plaintext mode.
2. Turn on shadow mode for one internal project and run a full backfill.
3. Watch `stale`, `hydrate_mismatch`, `sanity_mismatch` and `error` for a week; each must stay at zero.
4. Turn on shadow mode project by project, backfilling each.
5. Move the remaining plaintext SQL (counts and sizes) behind `Transcripts`. Done: it reads metadata.
6. Turn on encrypted mode for one project, then the rest. Teach backfill to empty the plaintext that stays from before.
7. Drop `source_hash` in gated steps: retire every writer that sets it, then backfill until no row carries it, then deploy code that no longer names it, then drop the column once no serving or rollback-eligible binary uses it (see `joinedRow.current`).
