-- name: ListRiskResultsPage :many
-- One page of findings in id order, with what the scrub would change. It does
-- not filter, so each statement reads at most page_size rows.
SELECT id
  , source
  , rule_id
  , description
  , match
  , (match IS NOT NULL OR spans IS NOT NULL)::boolean AS has_plaintext
FROM risk_results
WHERE id > @after_id::uuid
ORDER BY id
LIMIT @page_size;

-- name: ScrubRiskResults :execrows
-- Clears the matched text and, where new_description is non-empty, replaces
-- the description.
UPDATE risk_results rr
SET match = NULL
  , spans = NULL
  , description = CASE WHEN v.new_description = '' THEN rr.description ELSE v.new_description END
FROM (
  SELECT UNNEST(@ids::uuid[]) AS id
       , UNNEST(@new_descriptions::text[]) AS new_description
) v
WHERE rr.id = v.id;

-- name: SetLocalStatementTimeout :one
-- Raises the statement timeout for the rest of the transaction, for the
-- whole-table count.
SELECT set_config('statement_timeout', @statement_timeout::text, true) AS statement_timeout;

-- name: CountRiskResultsPlaintext :one
SELECT COUNT(*) FILTER (WHERE match IS NOT NULL OR spans IS NOT NULL)::bigint AS plaintext
  , COUNT(*) FILTER (
      WHERE source = 'shadow_mcp'
        AND (description LIKE '% (URL: %' OR description LIKE '% (command: %'
          OR description LIKE '% (server: %://%')
    )::bigint AS shadow_mcp_locations
  , COUNT(*) FILTER (
      WHERE rule_id IN ('identity.personal_account', 'identity.unapproved_domain')
        AND description LIKE '%@%'
    )::bigint AS account_emails
FROM risk_results;

-- name: InsertRiskResultPlaintextFixture :exec
-- Test-only fixture: a finding as older code wrote it, with matched text.
INSERT INTO risk_results (id, project_id, organization_id, risk_policy_id, risk_policy_version, chat_message_id, source, found, rule_id, description, match, spans)
VALUES (@id, @project_id, @organization_id, @risk_policy_id, 1, @chat_message_id, @source, TRUE, @rule_id, sqlc.narg(description), sqlc.narg(match), sqlc.narg(spans));

-- name: GetRiskResultPlaintextFixture :one
-- Test-only fixture.
SELECT match, spans, description FROM risk_results WHERE id = @id;
