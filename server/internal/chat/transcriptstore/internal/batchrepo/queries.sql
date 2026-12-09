-- name: InsertExternalChatMessages :batchone
-- The transcript store's InsertExternalChatMessage, pipelined: a batch of
-- imported messages costs one round trip, and a row whose external message ID
-- is already in the chat returns no id. Run only through
-- Transcripts.InsertExternalChatMessages.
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
