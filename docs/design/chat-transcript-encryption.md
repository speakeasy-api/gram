# Chat transcript encryption (DNO-1573)

Six `chat_messages` columns are protected fields: `content`, `content_raw`, `tool_calls`, `tool_outcome_notes`, `tool_call_summaries` and `storage_error`. `chat_message_transcripts` holds them encrypted with the organization's key. `transcriptstore.Transcripts` is their only writer and serves chat loads; other reads stay plaintext until rollout step 5.

## Modes

- **Plaintext:** no transcript.
- **Shadow** (`GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS` or the `chat-transcript-shadow` flag): plaintext and transcript. Reads and updates decrypt the transcript and compare it with the plaintext; a mismatch is logged by field size, never contents, and plaintext wins. `Backfill` reseals from plaintext; run it in shadow mode to prepare a project for its first encrypted activation.
- **Encrypted** (`GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS` or the `chat-transcript-encrypted` flag): transcript only, plaintext columns empty; inserts never write plaintext; a missing transcript is an error. A project on both lists fails startup. Existing messages are not migrated: a message with no transcript fails every read.

A project only moves forward: plaintext, then shadow, then encrypted. Moving back is not a supported configuration change: a project removed from its list or flag is a configuration fault, so restore its mode instead of treating the removal as a rollback. After cutover, an encrypted project with a message without a current transcript is a repair case; it does not go back to shadow mode. `Transcripts.Mode` gives a project the highest of its list mode, its flag mode and the mode this process already used for it, so a flag turned off or not yet loaded never moves a project back.

The flags are PostHog flags evaluated locally on each read and write, targeted by the `project_id` person property. A flip reaches every process within a minute with no restart. The first seal for a flagged project provisions its organization's key. The encrypted flag takes effect only once every message has a current transcript; until then the project stays in shadow mode, checked again each minute. A process waits at startup, up to 30 seconds, for the first flag definitions before it serves; one whose definitions never load sees only the lists, so keep an encrypted project on `GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS` too. For up to a minute processes can disagree: a stale writer still in shadow mode keeps plaintext beside the transcript, which the step 6 scrub empties. A correctly configured encrypted writer clears it.

## Reads

Every query that reads the protected fields lives in `transcriptstore/internal/plainrepo`, so only `Transcripts` can call it. Each one joins the message's transcript, which `Transcripts` opens with the rules above. The `no-plaintext-transcript-read` glint rule rejects a read, an insert or a raw update of them anywhere else.

SQL that derives a value from the protected fields instead of returning them reads the metadata every write stores beside the row (`tool_call_count`, `content_bytes`, `content_raw_bytes`, `tool_calls_bytes`), so it holds in encrypted mode: entry totals, the empty-prompt filter, the Platform MCP 128 KiB caps and the signal-evaluation history budget. The size checks and the entry totals use a plaintext column instead wherever it holds a value: it is the current body in plaintext and shadow mode, even after a writer that predates the metadata changed it. The metadata answers for them only when the column is empty, as encrypted mode leaves it. `chat_message_tool_call_ids` stays in the schema, but the application no longer writes or reads it. The SQL text match (`ListSearchWindowedMessages`, `SearchPlatformChatMessages` with a pattern) refuses an encrypted project.

`streams` only reads, so it opens transcripts without a writer or key provisioning, and builds organization encryption only when a project keeps transcripts. A process without organization encryption gets read-only `Transcripts`: a read for a listed project logs an error and counts `chat.transcript_shadow.plaintext_reads` with `gram.outcome:unopened`. A shadow read fails in local development and is served elsewhere; an encrypted read always fails, since its plaintext is empty. A process that does not list a project at all, as while a configuration change rolls out, fails a read that loads a transcript-only message with `ErrTranscriptNotOpened`, so the caller retries instead of reading an empty body. Only rows that loaded no body are checked, so plaintext reads cost no extra query. A write through them is refused.

## Search

SQL cannot match ciphertext, so for a listed project `SearchChat` (`chat.load` with `query`) and `SearchPlatformChats` (`search_chats`) scan messages in keyset chunks of 200. Each chunk is a joined read, opened with the rules above, and Go matches what each message serves with the SQL `ILIKE` rules, reading JSON as `jsonb::text` prints it. So a search matches exactly what a read would show: the transcript, or the plaintext when there is none or, in shadow mode, when they disagree. `chat.load` scans one chunk per call and returns a cursor; `search_chats` scans up to 1,000 messages and reports `scan_incomplete`.

## Writes

Writers open their transaction with `Begin`, which loads the key before `BEGIN`, so KMS runs outside the transaction; only the active key is cached. `transcriptstore` runs every chat message insert, and `UpdateChatMessage` every change. Both use one protector: it reads the protected fields once, writes them (empty in encrypted mode) with their metadata in the same statement, and, outside plaintext mode, seals that same value, all in one transaction. A failure rolls back; a sanity-check mismatch is logged.

Legacy transcripts with an unkeyed `source_hash` read as missing until `Backfill` reseals them.

`chat.transcript_shadow.read.messages` and `.update.checks` count every outcome.

## Rollout

1. Deploy with an empty allowlist and both flags off.
2. Turn on the shadow flag for one internal project and run a full backfill.
3. Watch `stale`, `hydrate_mismatch`, `sanity_mismatch` and `error` for a week; each must stay at zero.
4. Widen the shadow flag project by project, backfilling each.
5. Move the remaining plaintext SQL (counts and sizes) behind `Transcripts`. Done: it reads metadata.
6. Encrypted mode is configurable. Teach backfill to empty plaintext; turn on the encrypted flag for one project, add it to the encrypted list, scrub, then the rest.
7. Drop `source_hash` in gated steps: retire every writer that sets it, then backfill until no row carries it, then deploy code that no longer names it, then drop the column once no serving or rollback-eligible binary uses it (see `joinedRow.current`).
