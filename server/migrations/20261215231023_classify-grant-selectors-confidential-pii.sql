-- Set comment to column: "selectors" on table: "auth_permission_provisions"
COMMENT ON COLUMN "auth_permission_provisions"."selectors" IS 'The grant''s selector, as in principal_grants.selectors.
@access: confidential-pii';
-- Set comment to column: "selectors" on table: "principal_grants"
COMMENT ON COLUMN "principal_grants"."selectors" IS 'JSON selector constraints attached to a grant. Must be a non-empty JSONB object. Wildcard/unrestricted grants use {"resource_kind":"*","resource_id":"*"}. Keys come from the authz registry; values are resource ids, enums, tool names, MCP server URLs and, under connection_owner, user ids.
@access: confidential-pii';
