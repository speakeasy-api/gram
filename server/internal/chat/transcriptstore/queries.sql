-- name: LockChatMessage :one
-- Reads the whole message row and locks it for the rest of the caller's
-- transaction, so no protected fields update can land between this read and
-- the copies written from it. Every writer locks the message through this
-- statement before CurrentCiphertext locks its transcript, the same order a
-- chat deletion takes them in when it cascades from the message.
SELECT sqlc.embed(m)
FROM chat_messages m
JOIN chats c ON c.id = m.chat_id AND c.project_id = m.project_id
JOIN projects p ON p.id = c.project_id
WHERE m.id = @message_id AND m.project_id = @project_id AND p.organization_id = @organization_id
FOR NO KEY UPDATE OF m
FOR SHARE OF c, p;

-- name: LockChatMessages :many
-- LockChatMessage for a batch, locked in ID order so two batches over the same
-- messages cannot deadlock. A message that is gone, or belongs to another
-- project or organization, is left out. has_transcript reports whether it has a
-- transcript in the current format.
-- The chats and the project are locked FOR KEY SHARE, which stops them from being
-- deleted or moved to another project or organization, and lets every other
-- update through. FOR SHARE would stop those too: the batches of a backfill
-- overlap, so an update of the project would wait until the backfill is done.
-- The transcript's project is compared with IS NOT DISTINCT FROM, which cannot
-- use the index on project_id. Until the table is analyzed, that index looks as
-- cheap as the primary key for a project that has just started to seal, and each
-- batch would then read every transcript of the project.
SELECT sqlc.embed(m), (t.message_id IS NOT NULL)::boolean AS has_transcript
FROM chat_messages m
JOIN chats c ON c.id = m.chat_id AND c.project_id = m.project_id
JOIN projects p ON p.id = c.project_id
LEFT JOIN chat_message_transcripts t ON t.message_id = m.id AND t.project_id IS NOT DISTINCT FROM m.project_id AND t.source_hash IS NULL
WHERE m.id = ANY(@message_ids::uuid[]) AND m.project_id = @project_id AND p.organization_id = @organization_id
ORDER BY m.id
FOR NO KEY UPDATE OF m
FOR KEY SHARE OF c, p;

-- name: CurrentCiphertexts :many
-- The ciphertexts of the current-format transcripts of a batch of messages,
-- which a backfill compares with what it would seal. Take it only after
-- LockChatMessages has locked the messages: every writer locks a message
-- before its transcript, so the transcripts cannot change meanwhile. The
-- tenant columns are compared with IS NOT DISTINCT FROM for the reason
-- LockChatMessages gives: the lookup must go through the primary key.
SELECT message_id, ciphertext FROM chat_message_transcripts
WHERE message_id = ANY(@message_ids::uuid[])
  AND project_id IS NOT DISTINCT FROM @project_id::uuid
  AND organization_id IS NOT DISTINCT FROM @organization_id::text
  AND source_hash IS NULL;

-- name: CurrentCiphertext :one
-- The transcript an update decrypts and changes, locked until the transaction
-- ends. Take it only after LockChatMessage has locked the message. A legacy transcript
-- with source_hash may be stale, so it is not returned and the update starts
-- from the plaintext row.
SELECT ciphertext FROM chat_message_transcripts
WHERE message_id = @message_id AND project_id = @project_id AND organization_id = @organization_id
  AND source_hash IS NULL
FOR UPDATE;

-- name: WriteChatMessage :one
-- The only statement that changes an existing message's protected fields: the six protected fields
-- columns, their metadata, plus the non-protected fields the protected fields change may come with. Call it only
-- through Transcripts.UpdateChatMessage, which locks the row, applies the change
-- in Go and writes the encrypted transcript from the same value, in the
-- same transaction.
UPDATE chat_messages AS m
SET content = @content, content_raw = sqlc.narg('content_raw'), tool_calls = sqlc.narg('tool_calls'),
    tool_outcome_notes = sqlc.narg('tool_outcome_notes'), tool_call_summaries = sqlc.narg('tool_call_summaries'),
    storage_error = sqlc.narg('storage_error'), tool_outcome = sqlc.narg('tool_outcome'),
    finish_reason = sqlc.narg('finish_reason'), content_hash = sqlc.narg('content_hash'),
    risk_analyzed_at = sqlc.narg('risk_analyzed_at'),
    tool_call_count = @tool_call_count::integer, content_bytes = @content_bytes::integer,
    content_raw_bytes = @content_raw_bytes::integer, tool_calls_bytes = @tool_calls_bytes::integer
WHERE m.id = @message_id AND m.project_id = @project_id
RETURNING m.*;

-- name: CanonicalJSON :many
-- The text form Postgres stores for jsonb, for a batch of messages, so
-- protected fields are sealed and measured exactly as the columns hold them.
-- @fields is a JSON array with one object per message; an object holds
-- content_raw, tool_calls and tool_call_summaries only when they are not NULL.
-- A missing key comes back as the empty string, which no JSON value is.
SELECT (f.idx - 1)::integer AS idx,
       (CASE WHEN f.value ? 'content_raw' THEN (f.value -> 'content_raw')::text ELSE '' END)::text AS content_raw,
       (CASE WHEN f.value ? 'tool_calls' THEN (f.value -> 'tool_calls')::text ELSE '' END)::text AS tool_calls,
       (CASE WHEN f.value ? 'tool_call_summaries' THEN (f.value -> 'tool_call_summaries')::text ELSE '' END)::text AS tool_call_summaries
FROM jsonb_array_elements(@fields::jsonb) WITH ORDINALITY AS f(value, idx)
ORDER BY f.idx;

-- name: SealTranscript :execrows
-- A resealed transcript drops the legacy source_hash.
INSERT INTO chat_message_transcripts (message_id, project_id, organization_id, ciphertext)
VALUES (@message_id, @project_id, @organization_id, @ciphertext)
ON CONFLICT (message_id) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, source_hash = NULL, updated_at = clock_timestamp()
WHERE chat_message_transcripts.project_id = @project_id AND chat_message_transcripts.organization_id = @organization_id;

-- name: SealTranscripts :execrows
-- SealTranscript for a batch of locked messages. The two lists are read in
-- lockstep.
INSERT INTO chat_message_transcripts (message_id, project_id, organization_id, ciphertext)
SELECT sealed.message_id, @project_id::uuid, @organization_id::text, sealed.ciphertext
FROM (
  SELECT unnest(@message_ids::uuid[]) AS message_id,
         unnest(@ciphertexts::text[]) AS ciphertext
) AS sealed
ON CONFLICT (message_id) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, source_hash = NULL, updated_at = clock_timestamp()
WHERE chat_message_transcripts.project_id = EXCLUDED.project_id AND chat_message_transcripts.organization_id = EXCLUDED.organization_id;

-- name: Load :one
-- A transcript that still carries the legacy source_hash was sealed before protected fields
-- updates resealed it, so it may be stale: it reads as missing until backfill
-- reseals it.
SELECT m.id, m.chat_id, m.content, m.content_raw, m.tool_calls,
       m.tool_outcome_notes, m.tool_call_summaries, m.storage_error, t.ciphertext
FROM chat_messages m
JOIN chats c ON c.id = m.chat_id AND c.project_id = m.project_id
JOIN projects p ON p.id = c.project_id
JOIN chat_message_transcripts t ON t.message_id = m.id AND t.project_id = m.project_id AND t.organization_id = p.organization_id
WHERE m.id = @message_id AND m.project_id = @project_id AND p.organization_id = @organization_id
  AND t.source_hash IS NULL;

-- name: OwnsProject :one
-- Whether the project belongs to the organization. The other queries match
-- nothing for a wrong pair, which looks the same as a project with nothing left
-- to seal, so a backfill asks first.
SELECT EXISTS (
  SELECT 1 FROM projects p WHERE p.id = @project_id::uuid AND p.organization_id = @organization_id
)::boolean AS owned;

-- name: ListBackfillPage :many
-- The next messages of the project in ID order, each with whether its chat is
-- in the same project, without which it cannot be sealed. A page ends at
-- until_id when there is one. Reads no body.
SELECT m.id, (c.id IS NOT NULL)::boolean AS attributed
FROM chat_messages m
JOIN projects p ON p.id = m.project_id
LEFT JOIN chats c ON c.id = m.chat_id AND c.project_id = m.project_id
WHERE m.project_id = @project_id AND p.organization_id = @organization_id AND m.id > @after_id
  AND (sqlc.narg('until_id')::uuid IS NULL OR m.id <= sqlc.narg('until_id')::uuid)
ORDER BY m.id LIMIT @page_limit;

-- name: ListBackfillSlices :many
-- Cuts the project's messages, in ID order, into slices of slice_size: one row
-- per slice, with the last message it holds and how many messages the project
-- has up to there. An index-only scan, so it stays cheap on a project too large
-- for Progress.
SELECT numbered.id AS until_id, numbered.position::bigint AS position
FROM (
  SELECT m.id,
         row_number() OVER (ORDER BY m.id) AS position,
         lead(m.id) OVER (ORDER BY m.id) IS NULL AS is_last
  FROM chat_messages m
  WHERE m.project_id = (
    SELECT p.id FROM projects p WHERE p.id = @project_id::uuid AND p.organization_id = @organization_id
  )
) AS numbered
WHERE numbered.position % @slice_size::bigint = 0 OR numbered.is_last
ORDER BY numbered.position;

-- name: ListOrganizationCompletion :many
-- How many messages each organization has in its projects, and how many of them
-- have a current transcript. A transcript in the old format, with a
-- source_hash, does not count. The counts are index-only.
SELECT p.organization_id,
       sum(messages.total)::bigint AS messages,
       sum(transcripts.total - old_format.total)::bigint AS transcripts
FROM projects p
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_messages m WHERE m.project_id = p.id
) AS messages
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_message_transcripts t WHERE t.project_id = p.id
) AS transcripts
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_message_transcripts t WHERE t.project_id = p.id AND t.source_hash IS NOT NULL
) AS old_format
WHERE p.organization_id = ANY(@organization_ids::text[]) AND p.deleted IS FALSE
GROUP BY p.organization_id;

-- name: Progress :one
SELECT count(*) FILTER (WHERE m.project_id = c.project_id AND t.message_id IS NOT NULL AND t.source_hash IS NULL)::bigint AS current,
       count(*) FILTER (WHERE m.project_id = c.project_id AND (t.message_id IS NULL OR t.source_hash IS NOT NULL))::bigint AS waiting,
       count(*) FILTER (WHERE m.project_id IS DISTINCT FROM c.project_id)::bigint AS unattributed
FROM chats c JOIN projects p ON p.id = c.project_id
JOIN chat_messages m ON m.chat_id = c.id
LEFT JOIN chat_message_transcripts t ON t.message_id = m.id AND t.project_id = c.project_id AND t.organization_id = p.organization_id
WHERE c.project_id = @project_id AND p.organization_id = @organization_id;

-- name: HasUnsealedMessages :one
-- Whether any message of the project lacks a current transcript. Encrypted mode
-- serves no message without one. A transcript belongs to one message of its own
-- project, so the counts differ exactly when one is missing or in the old
-- format. They are index-only and read nothing of other projects, where a join
-- could walk the transcripts of all of them.
SELECT ((
  SELECT count(*) FROM chat_messages m WHERE m.project_id = @project_id::uuid
) > (
  SELECT count(*) FROM chat_message_transcripts t WHERE t.project_id = @project_id::uuid
) - (
  SELECT count(*) FROM chat_message_transcripts t WHERE t.project_id = @project_id::uuid AND t.source_hash IS NOT NULL
))::boolean AS unsealed;

-- name: UpdateMessagesMetadata :exec
-- Plaintext-free metadata for rows resealed from their own columns
-- (ResealChatMessages and Backfill), in the same transaction, while the lock of
-- LockChatMessages keeps the protected fields unchanged. Inserts and updates
-- write it with the row. A row that already holds it is not written again: the
-- table is large and has many indexes. The lists are read in lockstep.
UPDATE chat_messages AS m
SET tool_call_count = measured.tool_call_count, content_bytes = measured.content_bytes,
    content_raw_bytes = measured.content_raw_bytes, tool_calls_bytes = measured.tool_calls_bytes
FROM (
  SELECT unnest(@message_ids::uuid[]) AS message_id,
         unnest(@tool_call_counts::integer[]) AS tool_call_count,
         unnest(@content_bytes::integer[]) AS content_bytes,
         unnest(@content_raw_bytes::integer[]) AS content_raw_bytes,
         unnest(@tool_calls_bytes::integer[]) AS tool_calls_bytes
) AS measured, projects p
WHERE m.id = measured.message_id AND m.project_id = @project_id::uuid
  AND p.id = m.project_id AND p.organization_id = @organization_id
  AND (m.tool_call_count, m.content_bytes, m.content_raw_bytes, m.tool_calls_bytes)
      IS DISTINCT FROM (measured.tool_call_count, measured.content_bytes, measured.content_raw_bytes, measured.tool_calls_bytes);

-- name: InsertChatMessages :copyfrom
-- Stores new messages with their metadata. The caller supplies every id, so
-- each row is new. Run only through Transcripts.InsertChatMessages, which
-- writes the protected fields as the project's mode stores them.
INSERT INTO chat_messages (
    id
  , chat_id
  , role
  , project_id
  , content
  , content_raw
  , content_asset_url
  , storage_error
  , model
  , message_id
  , tool_call_id
  , user_id
  , external_user_id
  , finish_reason
  , tool_calls
  , prompt_tokens
  , completion_tokens
  , total_tokens
  , origin
  , user_agent
  , ip_address
  , source
  , content_hash
  , generation
  , replayed
  , created_at
  , tool_call_count
  , content_bytes
  , content_raw_bytes
  , tool_calls_bytes
)
VALUES (
    @id
  , @chat_id
  , @role
  , @project_id::uuid
  , @content
  , @content_raw
  , @content_asset_url
  , @storage_error
  , @model
  , @message_id
  , @tool_call_id
  , @user_id
  , @external_user_id
  , @finish_reason
  , @tool_calls
  , @prompt_tokens
  , @completion_tokens
  , @total_tokens
  , @origin
  , @user_agent
  , @ip_address
  , @source
  , @content_hash
  , @generation
  , @replayed
  , @created_at
  , @tool_call_count::integer
  , @content_bytes::integer
  , @content_raw_bytes::integer
  , @tool_calls_bytes::integer
);

-- name: InsertExternalChatMessage :one
-- Stores an imported message with its metadata unless one with the same
-- external message ID is already in the chat. Run only through
-- Transcripts.InsertExternalChatMessage.
INSERT INTO chat_messages (
    id
  , chat_id
  , role
  , project_id
  , content
  , content_raw
  , content_asset_url
  , storage_error
  , model
  , message_id
  , tool_call_id
  , user_id
  , external_user_id
  , external_message_id
  , finish_reason
  , tool_calls
  , prompt_tokens
  , completion_tokens
  , total_tokens
  , origin
  , user_agent
  , ip_address
  , source
  , content_hash
  , generation
  , created_at
  , tool_call_count
  , content_bytes
  , content_raw_bytes
  , tool_calls_bytes
)
VALUES (
    @id
  , @chat_id
  , @role
  , @project_id::uuid
  , @content
  , @content_raw
  , @content_asset_url
  , @storage_error
  , @model
  , @message_id
  , @tool_call_id
  , @user_id
  , @external_user_id
  , @external_message_id
  , @finish_reason
  , @tool_calls
  , @prompt_tokens
  , @completion_tokens
  , @total_tokens
  , @origin
  , @user_agent
  , @ip_address
  , @source
  , @content_hash
  , @generation
  , @created_at
  , @tool_call_count::integer
  , @content_bytes::integer
  , @content_raw_bytes::integer
  , @tool_calls_bytes::integer
)
ON CONFLICT (chat_id, external_message_id) WHERE external_message_id IS NOT NULL
DO NOTHING
RETURNING id;

-- name: UpsertCorrelatedChatMessage :one
-- Stores a message with its metadata, or promotes the earlier LiteLLM row for
-- the same turn to the native-hook source. A promotion changes attribution
-- only, so it leaves the protected fields and their metadata alone. Run only
-- through Transcripts.UpsertCorrelatedChatMessage.
INSERT INTO chat_messages (
    id
  , chat_id
  , role
  , project_id
  , content
  , content_raw
  , content_asset_url
  , storage_error
  , model
  , message_id
  , tool_call_id
  , user_id
  , external_user_id
  , external_message_id
  , finish_reason
  , tool_calls
  , prompt_tokens
  , completion_tokens
  , total_tokens
  , origin
  , user_agent
  , ip_address
  , source
  , content_hash
  , generation
  , replayed
  , created_at
  , tool_call_count
  , content_bytes
  , content_raw_bytes
  , tool_calls_bytes
)
VALUES (
    @id
  , @chat_id
  , @role
  , @project_id::uuid
  , @content
  , @content_raw
  , @content_asset_url
  , @storage_error
  , @model
  , @message_id
  , @tool_call_id
  , @user_id
  , @external_user_id
  , @external_message_id
  , @finish_reason
  , @tool_calls
  , @prompt_tokens
  , @completion_tokens
  , @total_tokens
  , @origin
  , @user_agent
  , @ip_address
  , @source
  , @content_hash
  , @generation
  , @replayed
  , @created_at
  , @tool_call_count::integer
  , @content_bytes::integer
  , @content_raw_bytes::integer
  , @tool_calls_bytes::integer
)
ON CONFLICT (chat_id, external_message_id) WHERE external_message_id IS NOT NULL
DO UPDATE SET
    source = EXCLUDED.source
  , user_id = COALESCE(EXCLUDED.user_id, chat_messages.user_id)
  , external_user_id = COALESCE(EXCLUDED.external_user_id, chat_messages.external_user_id)
  , model = COALESCE(EXCLUDED.model, chat_messages.model)
  , replayed = chat_messages.replayed OR EXCLUDED.replayed
  , created_at = EXCLUDED.created_at
  , risk_analyzed_at = NULL
WHERE chat_messages.project_id = EXCLUDED.project_id
  AND EXCLUDED.source IN ('codex', 'opencode', 'openclaw')
  AND chat_messages.source = 'litellm'
RETURNING id, content, tool_calls, model, user_id, external_user_id, source, user_agent, (xmax = 0) AS inserted;
