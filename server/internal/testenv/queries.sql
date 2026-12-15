-- name: InsertNetworkIngressFixture :exec
INSERT INTO network_ingresses (
    id,
    organization_id,
    provider,
    hostname,
    endpoint_namespace_kind,
    enabled,
    attestor_namespace,
    attestor_service_account,
    dns_name
) VALUES (
    @id,
    @organization_id,
    'test',
    'private',
    'platform',
    true,
    'test-ns',
    -- Unique per row, so a test can seed several active ingresses.
    'test-sa-' || CAST(CAST(@id AS uuid) AS text),
    @dns_name
);

-- name: SetNetworkIngressEnabledFixture :exec
UPDATE network_ingresses
SET enabled = @enabled
WHERE id = @id;

-- name: SoftDeleteNetworkIngressFixture :exec
UPDATE network_ingresses
SET deleted_at = clock_timestamp()
WHERE id = @id;

-- name: SetNetworkIngressObservationFixture :exec
UPDATE network_ingresses
SET status = @status,
    last_error = @last_error
WHERE organization_id = @organization_id;

-- name: InsertChatMessage :one
INSERT INTO chat_messages (chat_id, project_id, role, content)
VALUES (@chat_id, @project_id, @role, @content)
RETURNING id;

-- name: InsertKillswitchPrescriptionFixture :exec
WITH fixture_clock AS (
  SELECT clock_timestamp() - INTERVAL '1 hour' AS active_since
),
inserted_prescription AS (
  INSERT INTO killswitch_prescriptions (
    id, organization_id, definition_key, principal_kind, principal_key, resource_kind, current_version
  ) VALUES (
    @prescription_id, @organization_id, @definition_key, @principal_kind, @principal_key, @resource_kind, 1
  )
  RETURNING organization_id, id
),
inserted_version AS (
  INSERT INTO killswitch_prescription_versions (
    organization_id, prescription_id, version, state, resource_scope, starts_at, expires_at, activated_at, internal_note, external_note
  )
  SELECT
    organization_id,
    id,
    1,
    'active',
    CASE
      WHEN @resource_scope::text = 'all' AND cardinality(COALESCE(@resource_keys::text[], ARRAY[]::text[])) = 0 THEN @resource_scope::text
      WHEN @resource_scope::text = 'selected' AND cardinality(COALESCE(@resource_keys::text[], ARRAY[]::text[])) > 0 THEN @resource_scope::text
      ELSE NULL
    END,
    active_since,
    NULL,
    active_since,
    @internal_note,
    @external_note
  FROM inserted_prescription
  CROSS JOIN fixture_clock
  RETURNING organization_id, prescription_id, version
)
INSERT INTO killswitch_prescription_version_resources (
  organization_id, prescription_id, version, resource_key
)
SELECT organization_id, prescription_id, version, resource_key
FROM inserted_version
CROSS JOIN unnest(@resource_keys::text[]) AS resource(resource_key);

-- name: ForceSoftDeleteChat :exec
-- Bypasses the production SoftDeleteChat guard (which refuses to delete a chat
-- backing a live assistant thread) so tests can wedge the database into the
-- legacy/abnormal state that the runtime's self-heal exists to recover from.
UPDATE chats
SET deleted_at = clock_timestamp()
WHERE id = @id;

-- name: ForceSoftDeletePlatformMCPCatalogRegistrationFixture :exec
-- Test-only fixture for durable-provenance reads after registration lifecycle
-- state changes while the registered MCP and its plugin attachment remain live.
UPDATE platform_mcp_catalog_registrations
SET deleted_at = clock_timestamp()
WHERE id = @id;

-- name: SetPlatformMCPRegistrationOwnedIssuerFixture :exec
-- Test-only fixture: puts a registration and its MCP server on a project issuer
-- the registration owns, the state registrations made before new MCP servers
-- defaulted to the organization's MCP sign-in are still in.
WITH registration AS (
  UPDATE platform_mcp_catalog_registrations
  SET user_session_issuer_id = @user_session_issuer_id,
      user_session_issuer_owned = TRUE
  WHERE platform_mcp_catalog_registrations.id = @registration_id
  RETURNING mcp_server_id
)
UPDATE mcp_servers
SET user_session_issuer_id = @user_session_issuer_id
WHERE mcp_servers.id = (SELECT mcp_server_id FROM registration);

-- name: UpdateChatMessageCreatedAt :exec
UPDATE chat_messages
SET created_at = @created_at
WHERE id = @id;

-- name: SetProjectSlugFixture :exec
UPDATE projects
SET slug = @slug
WHERE id = @id;

-- name: UpdateRiskResultCreatedAt :exec
UPDATE risk_results
SET created_at = @created_at
WHERE id = @id;

-- name: UpdateRiskPolicyBypassRequestTimestamps :exec
UPDATE risk_policy_bypass_requests
SET created_at = @requested_at, updated_at = @requested_at
WHERE id = @id
  AND project_id = @project_id;

-- name: ListDeploymentHTTPTools :many
SELECT *
FROM http_tool_definitions
WHERE deployment_id = @deployment_id;

-- name: ListDeploymentFunctionsTools :many
SELECT *
FROM function_tool_definitions
WHERE deployment_id = @deployment_id;

-- name: SetFunctionToolVariables :exec
UPDATE function_tool_definitions
SET variables = @variables
WHERE id = @id
  AND project_id = @project_id;

-- name: CountFunctionsAccess :one
SELECT count(id)
FROM functions_access
WHERE
  project_id = @project_id
  AND deployment_id = @deployment_id;

-- name: CreateRemoteMCPServerMaterializationFailureFunctionFixture :exec
-- Defines the trigger function used to force atomic remote-MCP provisioning to
-- fail after it has created the remote source and session issuer.
CREATE OR REPLACE FUNCTION fail_remote_mcp_server_materialization() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'test materialization failure';
END;
$$ LANGUAGE plpgsql;

-- name: CreateRemoteMCPServerMaterializationFailureTriggerFixture :exec
CREATE TRIGGER fail_remote_mcp_server_materialization
BEFORE INSERT ON mcp_servers
FOR EACH ROW EXECUTE FUNCTION fail_remote_mcp_server_materialization();

-- name: ListDeploymentFunctionsResources :many
SELECT *
FROM function_resource_definitions
WHERE deployment_id = @deployment_id;

-- name: ScrubDeploymentFunctionMachineSpecs :exec
-- Simulates a legacy deployment by NULLing out memory_mib and scale, as if the row was inserted before these columns existed.
UPDATE deployments_functions SET memory_mib = NULL, scale = NULL WHERE deployment_id = @deployment_id;

-- name: SetDeploymentFunctionInfraOverrides :exec
UPDATE deployments_functions SET memory_mib_override = @memory_mib_override, scale_override = @scale_override WHERE deployment_id = @deployment_id;

-- name: GetDeploymentFunctionInfraOverrides :many
SELECT memory_mib_override, scale_override FROM deployments_functions WHERE deployment_id = @deployment_id;
-- name: SetOpenRouterKeyLifecycleFixture :execrows
-- Test-only fixture for Stripe lifecycle tests.
UPDATE openrouter_api_keys
SET disabled = @disabled,
    disable_causes = @disable_causes,
    monthly_credits = @monthly_credits
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND deleted IS FALSE;

-- name: SeedAuditLogFixture :one
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type, metadata)
VALUES (@organization_id, 'user:<USER_ID>', 'user', @action, 'subject:<SUBJECT_ID>', 'subject', jsonb_build_object('key_type', @key_type::text))
RETURNING seq;

-- name: SeedUnrelatedAuditHistoryFixture :exec
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type, metadata)
SELECT @organization_id, 'user:<USER_ID>', 'user', 'unrelated:' || n, 'subject:<SUBJECT_ID>', 'subject', jsonb_build_object('key_type', @key_type::text)
FROM generate_series(1, @event_count::int) AS n;

-- name: InstallOpenRouterAdminDisableAuditFailureFixture :exec
CREATE FUNCTION fail_admin_key_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'forced audit failure';
END
$$;

-- name: EnableOpenRouterAdminDisableAuditFailureFixture :exec
CREATE TRIGGER fail_admin_key_audit
BEFORE INSERT ON audit_logs
FOR EACH ROW
WHEN (NEW.action = 'openrouter-key:disable')
EXECUTE FUNCTION fail_admin_key_audit();

-- name: DisableOpenRouterAdminDisableAuditFailureFixture :exec
ALTER TABLE audit_logs DISABLE TRIGGER fail_admin_key_audit;

-- name: RejectPublishOutboxWritesFixture :exec
-- Test-only failure injection proving audit callers roll back when enqueueing fails.
ALTER TABLE publish_outbox ADD CONSTRAINT reject_publish_outbox_writes_fixture CHECK (false) NOT VALID;

-- name: RejectAgentPolicyGrantAuditWritesFixture :exec
-- Allow agent creation audit, then fail after the policy grant has been persisted.
ALTER TABLE audit_logs ADD CONSTRAINT reject_agent_policy_grant_audit_fixture CHECK (action <> 'agent:policy_grant_create') NOT VALID;

-- name: CountOutboxEntriesByEventType :one
-- Counts enqueued webhook events of a given type. The event type lives in a
-- Pub/Sub message attribute rather than a column now, because the outbox row
-- itself is transport-agnostic.
SELECT COUNT(*)
FROM publish_outbox
WHERE attributes->>'event_type' = @event_type::text;

-- name: ListRiskResultsAll :many
-- Fixture query used by the risk-analysis activity tests that need to
-- inspect dead-letter and "no findings" rows the production queries filter
-- out via `found IS TRUE`.
SELECT *
FROM risk_results
WHERE project_id = @project_id
  AND risk_policy_id = @risk_policy_id
ORDER BY id;

-- name: GetPublishOutboxRow :one
SELECT id, public_id, organization_id, topic, message, attributes,
       attempts, last_error, retry_after, locked_until, lease_token, created_at
FROM publish_outbox
WHERE id = @id;

-- name: GetPublishOutboxDeadLetter :one
SELECT id, public_id, organization_id, topic, message, attributes,
       attempts, last_error, enqueued_at, created_at
FROM publish_outbox_dead_letters
WHERE public_id = @public_id;

-- name: CountPublishOutboxRows :one
SELECT COUNT(*) FROM publish_outbox;

-- name: CountPublishOutboxRowsByTopic :one
SELECT COUNT(*) FROM publish_outbox
WHERE organization_id = @organization_id AND topic = @topic;

-- name: ListPublishOutboxRows :many
SELECT id, public_id, organization_id, topic, message, attributes,
       attempts, last_error, retry_after, locked_until, lease_token, created_at
FROM publish_outbox
ORDER BY id;

-- name: SeedPublishOutboxRow :one
-- Fixture insert that can set the retry/lease columns a producer never touches.
INSERT INTO publish_outbox (
    public_id, organization_id, topic, message, attributes,
    attempts, retry_after, locked_until
)
VALUES (
    COALESCE(sqlc.narg(public_id)::uuid, generate_uuidv7()),
    @organization_id, @topic, @message, @attributes,
    @attempts, sqlc.narg(retry_after), sqlc.narg(locked_until)
)
RETURNING id, public_id;

-- name: SetOrgWebhookConfig :exec
-- Sets the Svix app ID and webhooks_enabled flag on an organization.
UPDATE organization_metadata
SET svix_app_id = @svix_app_id,
    webhooks_enabled = @webhooks_enabled,
    updated_at = clock_timestamp()
WHERE id = @organization_id;

-- name: CreateOrganizationMetadataFixture :exec
-- Test-only fixture that lets seeders populate every column on
-- organization_metadata. Prefer this over CreateOrganizationMetadata when a
-- test needs to exercise filters that depend on account type, workos linkage,
-- disabled state, whitelist flag, trial window, or age. Omit created_at to keep
-- the column default.
INSERT INTO organization_metadata (
    id,
    name,
    slug,
    gram_account_type,
    workos_id,
    whitelisted,
    free_trial_started_at,
    free_trial_ends_at,
    disabled_at,
    created_at
) VALUES (
    @id,
    @name,
    @slug,
    @gram_account_type,
    sqlc.narg('workos_id')::text,
    @whitelisted,
    @free_trial_started_at,
    @free_trial_ends_at,
    sqlc.narg('disabled_at')::timestamptz,
    COALESCE(sqlc.narg('created_at')::timestamptz, clock_timestamp())
);

-- name: SetWorkosLastEventIDFixture :exec
-- Test-only fixture for seeding the WorkOS webhook cursor on an organization
-- that already exists. Deliberately kept out of
-- CreateOrganizationMetadataFixture: several branches add columns to that
-- INSERT at once, and a column added mid-list renumbers every positional
-- placeholder after it in the generated code, which a hand-resolved merge can
-- get wrong while still compiling.
UPDATE organization_metadata
SET workos_last_event_id = @workos_last_event_id
WHERE id = @id;

-- name: GetOrganizationMetadataStateFixture :one
-- Test-only fixture for asserting what a write to organization_metadata did
-- and did not touch. disabled_at comes back at full precision: the admin API
-- renders it as a second-resolution RFC3339 string, which hides a timestamp
-- that moved by microseconds. workos_last_event_id is the WorkOS webhook
-- cursor, which only the webhook path may write. created_at and updated_at are
-- the reference points for "did this write stamp the moment of the action":
-- comparing a stamp against them keeps the comparison inside the database
-- clock, which the test host's clock can drift from.
-- gram_account_type and whitelisted are the two columns trial demotion drops,
-- so a write that only extends a trial has to leave both exactly where it found
-- them.
SELECT disabled_at, workos_last_event_id, whitelisted, gram_account_type, created_at, updated_at
FROM organization_metadata
WHERE id = @id;

-- name: CountOrganizationsForWorkosIDFixture :one
-- Test-only fixture for proving that two writers converged on one row instead
-- of creating two. Every read the API offers returns at most one organization,
-- so a duplicate row is invisible through it and only a count can see it.
SELECT count(*)
FROM organization_metadata
WHERE workos_id = @workos_id::text;

-- name: CreateOrganizationUserRelationshipFixture :exec
-- Test-only fixture for seeding membership counts.
INSERT INTO organization_user_relationships (organization_id, user_id)
VALUES (@organization_id, sqlc.narg('user_id')::text);

-- name: ForceSoftDeleteOrganizationUserRelationshipsFixture :exec
-- Test-only fixture for seeding a removed member. The deleted column is
-- generated from deleted_at, so a soft delete has to set the timestamp.
UPDATE organization_user_relationships
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id;

-- name: ForceSoftDeleteUserSessionIssuer :exec
-- Test-only fixture for defensive paths that handle a dangling soft-delete FK.
UPDATE user_session_issuers
SET deleted_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: SetUserSessionIssuerCIMDAdmissionMode :exec
-- Test-only fixture: writes an issuer's CIMD admission mode as a single-column
-- update. The production UpdateUserSessionIssuer query COALESCEs every param,
-- where a Valid-but-empty pgtype.Text silently clobbers the stored value;
-- keeping that contract out of per-package test helpers is the point of this
-- narrow query.
UPDATE user_session_issuers
SET client_id_metadata_admission_mode = @client_id_metadata_admission_mode
WHERE id = @id AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: SetUserSessionIssuerDCRAdmissionMode :exec
-- Test-only fixture: writes an issuer's dynamic client registration admission
-- mode as a single-column update, NULL included, for the same reason as the
-- CIMD fixture above. It matches organization-owned issuers too, which have no
-- project.
UPDATE user_session_issuers
SET dynamic_client_registration_admission_mode = @dynamic_client_registration_admission_mode
WHERE id = @id AND deleted IS FALSE;

-- name: SetUserSessionIssuerOrganizationID :exec
-- Test-only fixture: repoints an issuer's organization so tests can observe
-- what a child row does when its parent's tenancy no longer matches its own.
-- No production path moves an issuer between organizations yet, so there is
-- no other way to reach that state.
UPDATE user_session_issuers
SET organization_id = @organization_id
WHERE id = @id AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: InsertPluginAssignmentFixture :exec
-- Test-only fixture: writes a plugin_assignments row with an EXPLICIT
-- organization_id so tests can seed a cross-tenant/stale assignment that the
-- org-scoped AddPluginAssignment (INSERT ... SELECT filtered by org) refuses to
-- create.
INSERT INTO plugin_assignments (plugin_id, organization_id, principal_urn)
VALUES (@plugin_id, @organization_id, @principal_urn);

-- name: InsertUserFixture :exec
INSERT INTO users (id, email, display_name)
VALUES (@id, @email, @display_name);

-- name: SetUserPlatformAdminFixture :exec
-- Test-only fixture: controls platform-admin eligibility for invitation flows.
UPDATE users
SET admin = @admin
WHERE id = @id;

-- name: GetOrganizationRoleAssignmentMembershipIDFixture :one
-- Test-only fixture: reads the external membership attached during reconciliation.
SELECT workos_membership_id::text
FROM organization_role_assignments
WHERE organization_id = @organization_id
  AND user_id = @user_id
  AND deleted_at IS NULL
LIMIT 1;

-- name: CountOrganizationFeaturesFixture :one
-- Test-only fixture: verifies entitlement writes roll back with trial provisioning.
SELECT count(*)
FROM organization_features
WHERE organization_id = @organization_id;

-- name: InsertDeviceAgentSyncFixture :exec
INSERT INTO device_agent_syncs (organization_id, email, first_seen_at, last_seen_at)
VALUES (@organization_id, @email, @seen_at, @seen_at);

-- name: ListDeviceAgentDeviceSyncsFixture :many
-- Reads back per-device agent heartbeats so tests can assert the write path;
-- there is no production reader until the coverage join lands.
SELECT organization_id, serial_number, email, hostname, first_seen_at, last_seen_at
FROM device_agent_device_syncs
WHERE organization_id = @organization_id
ORDER BY serial_number ASC;

-- name: ListDeviceAgentEnvironmentSyncsFixture :many
-- Reads back non-laptop agent heartbeats so tests can assert the write path,
-- and — the part that matters — assert that these rows land HERE rather than
-- in device_agent_syncs, which the coverage join reads.
SELECT organization_id, email, environment, hostname, first_seen_at, last_seen_at
FROM device_agent_environment_syncs
WHERE organization_id = @organization_id
ORDER BY environment ASC, email ASC;

-- name: ListDeviceAgentStateReportsFixture :many
-- Reads back stored agent state reports so tests can assert the upsert's
-- dedup key and what a report stores.
SELECT *
FROM device_agent_state_reports
WHERE organization_id = @organization_id
ORDER BY email ASC, serial_number ASC NULLS FIRST;

-- name: GetDeviceAgentServedEtagFixture :one
-- Reads back the etag GetPlugins last served a user, which attestation
-- compares reported applied etags against.
SELECT served_etag, served_etag_changed_at
FROM device_agent_syncs
WHERE organization_id = @organization_id
  AND email = @email;

-- name: InsertDeviceAgentStateReportFixture :exec
-- Seeds one stored state report for coverage tests; the write path is
-- agent.reportState.
INSERT INTO device_agent_state_reports (
    organization_id, email, serial_number, schema_version, generated_at, reported_at,
    applied_etag, enforcement_halted, current_blocked, speakeasyd_version, tools
)
VALUES (
    @organization_id, @email, NULLIF(@serial_number::text, ''), 1, @reported_at, @reported_at,
    NULLIF(@applied_etag::text, ''), @enforcement_halted, @current_blocked, NULLIF(@speakeasyd_version::text, ''), @tools
);

-- name: SetDeviceAgentStateReportUpdateFixture :exec
-- Sets one seeded state report's update posture and last rollback. Matches
-- the report key: an empty serial selects the serial-less report.
UPDATE device_agent_state_reports
SET auto_update = @auto_update
  , update_channel = @update_channel
  , pinned_target = @pinned_target
  , last_rollback_at = @last_rollback_at
  , last_rollback_from = @last_rollback_from
  , last_rollback_to = @last_rollback_to
WHERE organization_id = @organization_id
  AND LOWER(email) = LOWER(@email)
  AND LOWER(serial_number) IS NOT DISTINCT FROM LOWER(NULLIF(@serial_number::text, ''));

-- name: SetDeviceAgentServedEtagFixture :exec
-- Records the etag GetPlugins last served a user, as a poll would.
UPDATE device_agent_syncs
SET served_etag = @served_etag, served_etag_changed_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND email = @email;

-- name: InsertMdmDeviceFixture :exec
INSERT INTO mdm_devices (device_integration_config_id, organization_id, external_id, user_email, user_id, serial_number, missing_since)
VALUES (@device_integration_config_id, @organization_id, @external_id, NULLIF(@user_email::text, ''), sqlc.narg('user_id')::text, NULLIF(@serial_number::text, ''), sqlc.narg('missing_since')::timestamptz);

-- name: InsertDeviceAgentDeviceSyncFixture :exec
INSERT INTO device_agent_device_syncs (organization_id, serial_number, email, hostname, first_seen_at, last_seen_at)
VALUES (@organization_id, @serial_number, @email, NULLIF(@hostname::text, ''), @seen_at, @seen_at);

-- name: TouchDeviceAgentDeviceSyncFixture :exec
UPDATE device_agent_device_syncs
SET last_seen_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND serial_number = @serial_number;

-- CountLockWaitsFixture counts the backends of the current database waiting
-- on a lock, so a test can hold one until the code under test is blocked.

-- name: CountLockWaitsFixture :one
SELECT count(*)::bigint AS waiting
FROM pg_catalog.pg_stat_activity
WHERE datname = current_database()
  AND wait_event_type = 'Lock';

-- name: PauseDeviceIntegrationSyncsFixture :exec
UPDATE device_integration_syncs s
SET auto_paused_at = clock_timestamp(),
    consecutive_failures = 5
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- name: DisableDeviceIntegrationSchedulesFixture :exec
UPDATE device_integration_schedules
SET disabled_at = clock_timestamp()
WHERE device_integration_config_id = @device_integration_config_id;

-- Pushes every sync's next poll an hour out, simulating a config whose
-- schedules already ran this interval.
-- name: DeferDeviceIntegrationSyncsFixture :exec
UPDATE device_integration_syncs s
SET next_poll_after = clock_timestamp() + interval '1 hour'
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- name: GetDeviceIntegrationCredentialsCiphertext :one
SELECT credentials_encrypted
FROM device_integration_configs
WHERE id = @id;

-- name: FailDeviceIntegrationSyncsFixture :exec
UPDATE device_integration_syncs s
SET last_poll_error = @error_message,
    last_poll_failed_at = clock_timestamp(),
    last_push_digest = @last_push_digest,
    auto_paused_at = clock_timestamp(),
    consecutive_failures = 3
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- name: GetDeviceIntegrationSyncPushDigests :many
SELECT s.last_push_digest
FROM device_integration_syncs s
JOIN device_integration_schedules sch
  ON s.device_integration_schedule_id = sch.id
WHERE sch.device_integration_config_id = @device_integration_config_id;

-- name: SetDeviceIntegrationSyncPushDigestFixture :exec
UPDATE device_integration_syncs s
SET last_push_digest = @last_push_digest
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- name: InsertChatContentPartFixture :one
-- Test-only fixture: seeds a minimal chat content part so tests can anchor a
-- risk_results row to it.
INSERT INTO chat_content_parts (chat_id, project_id, kind, content_asset_url)
VALUES (@chat_id, @project_id, @kind, @content_asset_url)
RETURNING id;

-- name: InsertContentPartRiskResultFixture :exec
-- Test-only fixture: seeds a risk_results row anchored to a chat content part
-- (chat_message_id IS NULL), a shape the production InsertRiskResults copyfrom
-- cannot produce, so backfill tooling can exercise the fallback path its
-- chat_messages join takes when a finding has no chat message.
INSERT INTO risk_results (
  id, project_id, organization_id, risk_policy_id, risk_policy_version,
  chat_content_part_id, source, found, rule_id, description, tags
) VALUES (
  @id, @project_id, @organization_id, @risk_policy_id, @risk_policy_version,
  @chat_content_part_id, @source, TRUE, @rule_id, @description, @tags
);

-- name: ExpirePlatformMCPOperationReceiptFixture :one
-- Test-only fixture expiring an idempotency receipt by the database clock,
-- the clock both the replay pre-check and the locked path judge expiry with.
UPDATE platform_mcp_operation_receipts
SET expires_at = clock_timestamp() - interval '1 second'
WHERE id = @id
RETURNING expires_at;

-- name: ListPlatformMCPOperationReceiptIDsFixture :many
-- Test-only inspection of which receipts an organization still holds.
SELECT id
FROM platform_mcp_operation_receipts
WHERE organization_id = @organization_id
ORDER BY id;

-- name: GetPlatformMCPReadinessFingerprintFixture :one
-- Test-only inspection of the non-secret identity fingerprint persisted by Platform MCP.
SELECT provider_authorization_fingerprint
FROM platform_mcp_readiness
WHERE registration_id = @registration_id
ORDER BY checked_at DESC, id DESC
LIMIT 1;

-- name: ExpireRemoteSessionAccessTokenFixture :exec
-- Test-only fixture forcing the shared remote-session refresh path.
UPDATE remote_sessions
SET access_expires_at = clock_timestamp() - interval '1 minute'
WHERE id = @id;

-- name: SetRemoteSessionResourceFixture :exec
-- Test-only fixture stamping a stored RFC 8707 resource binding on a row.
UPDATE remote_sessions
SET resource = @resource
WHERE subject_urn = @subject_urn
  AND remote_session_client_id = @remote_session_client_id;

-- name: GetToolCallBlockLinksFixture :one
-- Test-only. The block page query deliberately does not expose the optional
-- foreign keys, but asserting that the salvage cleared exactly the link the
-- database rejected — and left the others alone — requires reading them off
-- the row.
SELECT chat_id, chat_message_id, risk_result_id, risk_policy_id
FROM tool_call_blocks
WHERE id = @id;

-- name: CountSkillScanRecords :one
-- Test-only fixture: counts recorded scans of a version of the named skill.
-- found_only narrows the count to prompt-injection findings; otherwise every
-- recorded scan counts, clean coverage rows included.
SELECT count(*)
FROM risk_results rr
JOIN skill_versions sv ON sv.id = rr.skill_version_id
JOIN skills s ON s.id = sv.skill_id
WHERE s.project_id = @project_id
  AND s.name = @skill_name
  AND (
    NOT @found_only::boolean
    OR (rr.source = 'prompt_injection' AND rr.found IS TRUE)
  );

-- name: ForceSoftDeleteUser :exec
-- Test-only fixture: soft-deletes a directory user to exercise deleted-row
-- filtering in identity resolution.
UPDATE users
SET deleted_at = clock_timestamp()
WHERE id = @id;

-- name: ForceSoftDeleteOrganizationUserRelationship :exec
-- Test-only fixture: soft-deletes an org membership to exercise deleted-row
-- filtering in identity resolution.
UPDATE organization_user_relationships
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND user_id = @user_id;

-- name: ForceSoftDeleteUserAccountsByEmail :exec
-- Test-only fixture: soft-deletes an org's linked accounts by email to
-- exercise deleted-row filtering in identity resolution.
UPDATE user_accounts
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND lower(email) = @email_lower::text;

-- name: GetTransactionClockFixture :one
-- Test-only. Returns the transaction timestamp and the two edges a 7-day
-- INTERVAL predicate compares against, so a boundary fixture can be seeded
-- exactly on an edge.
--
-- Postgres computes the offsets rather than the test, because INTERVAL day
-- arithmetic on timestamptz runs in the session time zone and need not come to
-- 168 hours. It must be read inside the transaction that also runs the query
-- under test: now() is the transaction timestamp, so reading it on its own
-- connection puts the fixture on an edge that has already moved.
SELECT
    now()::timestamptz AS transaction_now,
    (now() - INTERVAL '7 days')::timestamptz AS seven_days_ago,
    (now() + INTERVAL '7 days')::timestamptz AS in_seven_days;

-- name: SetOpenRouterAPIKeyCreatedAtFixture :exec
-- Test-only fixture: places a platform-managed key before a historical spend
-- range so completeness checks expect every day in that range.
UPDATE openrouter_api_keys
SET created_at = @created_at
WHERE organization_id = @organization_id;

-- name: SetOpenRouterAPIKeyClassificationFixture :exec
-- Test-only fixture: creates compatibility states that production writes reject.
UPDATE openrouter_api_keys
SET disabled = @disabled,
    disable_causes = @disable_causes::text[]
WHERE organization_id = @organization_id
  AND key_type = @key_type;

-- name: GetOpenRouterAPIKeyStateFixture :one
-- Test-only fixture: observes guarded-mutation state, including soft-deleted rows.
SELECT monthly_credits, disabled, disable_causes, deleted
FROM openrouter_api_keys
WHERE organization_id = @organization_id
  AND key_type = @key_type;

-- name: SeedTrialArmAuditFixture :one
-- Test-only fixture: records the immutable audit operation for a trial generation.
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type)
VALUES (@organization_id, 'system', 'user', 'organization:enterprise_trial_armed', @organization_id, 'organization')
RETURNING id::text;

-- name: SeedTrialStartAuditFixture :one
-- Test-only fixture: records an admin-started trial generation.
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type)
VALUES (@organization_id, 'system', 'user', 'organization:enterprise_trial_started', @organization_id, 'organization')
RETURNING id::text;

-- name: SeedTrialDemotionAuditFixture :exec
-- Test-only fixture: records the committed demotion boundary for a retry cycle.
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type)
VALUES (@organization_id, 'system', 'user', 'organization:enterprise_trial_demoted', @organization_id, 'organization');

-- name: RedemoteTrialLifecycleFixture :exec
-- Test-only fixture: starts another demotion/re-arm cycle in the same generation.
WITH demoted_trial AS (
    UPDATE trials
    SET ends_at = clock_timestamp() - interval '1 day',
        demoted_at = clock_timestamp(),
        updated_at = clock_timestamp()
    WHERE organization_id = @organization_id
)
UPDATE organization_metadata
SET gram_account_type = 'free', whitelisted = FALSE
WHERE id = @organization_id;

-- name: GetLatestTrialArmAuditIDFixture :one
-- Test-only fixture: reads the arm operation selected by the production ordering.
SELECT id::text
FROM audit_logs
WHERE organization_id = @organization_id
  AND action = 'organization:enterprise_trial_armed'
ORDER BY seq DESC, id DESC
LIMIT 1;

-- name: SeedRearmAuditMetadataFixture :exec
-- Test-only fixture: seeds a historical re-arm audit with caller-provided metadata.
INSERT INTO audit_logs (organization_id, actor_id, actor_type, action, subject_id, subject_type, metadata)
VALUES (@organization_id, 'system', 'user', 'organization:enterprise_trial_rearmed', @organization_id, 'organization', @metadata::jsonb);

-- name: RecreateTrialGenerationFixture :exec
-- Test-only fixture: replaces a trial while preserving timestamp precision.
WITH deleted AS (
    DELETE FROM trials AS doomed
    WHERE doomed.organization_id = @target_organization_id
    RETURNING doomed.organization_id
)
INSERT INTO trials (organization_id, tier, created_at, ends_at)
SELECT deleted.organization_id, @tier, @created_at, @ends_at
FROM deleted;

-- name: TryAcquireOpenRouterKeyBillingLockFixture :one
-- Test-only non-blocking probe of the production OpenRouter billing lock key.
SELECT pg_try_advisory_lock(
    hashtextextended('openrouter-' || @key_type::text || '-billing:' || @organization_id::text, 0)
);

-- name: SoftDeleteOpenRouterAPIKeyFixture :exec
-- Test-only fixture: soft-deletes one classified key row.
UPDATE openrouter_api_keys
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND key_type = @key_type;

-- name: LockOpenRouterAPIKeyForUpdateFixture :one
-- Test-only synchronization: holds a row lock even when the key is soft-deleted.
SELECT 1
FROM openrouter_api_keys
WHERE organization_id = @organization_id
  AND key_type = @key_type
FOR UPDATE;

-- name: SeedOpenRouterSpendPrivacyFixture :exec
INSERT INTO openrouter_spend_daily (organization_id, key_type, day, spend_usd)
VALUES (@organization_id, 'chat', CURRENT_DATE, sqlc.arg('spend_usd')::text::numeric);

-- name: SeedPromptTemplatePrivacyFixture :exec
INSERT INTO prompt_templates (tool_urn, project_id, history_id, name, prompt, kind)
VALUES ('tools:privacy-fixture', @project_id, generate_uuidv7(), 'Privacy fixture', @prompt, 'prompt');

-- name: LockOrganizationMetadataForUpdateNowaitFixture :one
-- Test-only lock probe: fails instead of waiting if a lifecycle handler read the organization row too early.
SELECT id
FROM organization_metadata
WHERE id = @organization_id
FOR UPDATE NOWAIT;

-- name: ListOpenRouterAPIKeyDisableCausesForUpdateNowaitFixture :many
-- Test-only lock-order probe: fails immediately if any matching key row is locked.
SELECT disable_causes
FROM openrouter_api_keys
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY key_type
FOR UPDATE NOWAIT;

-- name: SeedOpenRouterSpendRangeFixture :exec
-- Test-only fixture: records one exact daily spend amount across an inclusive
-- UTC date range.
INSERT INTO openrouter_spend_daily (organization_id, key_type, day, spend_usd)
SELECT
    sqlc.arg(organization_id)::text
  , sqlc.arg(key_type)::text
  , day::date
  , sqlc.arg(spend_usd)::text::numeric(14, 6)
FROM GENERATE_SERIES(sqlc.arg(start_day)::date, sqlc.arg(end_day)::date, INTERVAL '1 day') AS day;

-- name: DeleteOpenRouterSpendDayFixture :exec
-- Test-only fixture: creates an incomplete historical month.
DELETE FROM openrouter_spend_daily
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND day = @day;

-- name: GetSessionHandoffLinkFixture :one
-- Test-only inspection of a minted session-handoff link, so tests can assert a
-- consumed link keeps its burn bookkeeping without keeping the blob pointer.
SELECT blob_url, consumed_at, session_id
FROM session_handoff_links
WHERE token = @token;

-- name: SeedCapturedAgentChatFixture :one
-- Test-only fixture: inserts the chat row a captured agent session hangs off,
-- with the harness-native session id stored as external_chat_id and an
-- optional personal/team account attribution.
INSERT INTO chats (id, project_id, organization_id, user_id, external_chat_id, title, cwd, user_account_id)
VALUES (@id, @project_id, @organization_id, @user_id, sqlc.narg(external_chat_id), @title, sqlc.narg(cwd), sqlc.narg(user_account_id))
RETURNING id;

-- name: SetChatAgentFixture :exec
-- Test-only fixture: attributes a chat to an agent principal, as capture under
-- an agent credential does, so owner-visibility tests can seed agent sessions.
UPDATE chats
SET agent_id = @agent_id
WHERE id = @id;

-- name: SetCapturedAgentChatSummaryFixture :exec
-- Test-only fixture: stores a summary so callers can prove metadata reads do not disclose it.
UPDATE chats
SET summary = @summary
WHERE id = @id AND project_id = @project_id;

-- name: SeedCapturedAgentChatMessageFixture :one
-- Test-only fixture: inserts a captured transcript row with the full recall
-- shape — generation, tool_calls, stored payload, sender, capture source, asset
-- offload marker, and risk-analysis completion — at a deterministic created_at.
INSERT INTO chat_messages (chat_id, project_id, role, content, generation, tool_calls, content_raw, user_id, source, content_asset_url, risk_analyzed_at, created_at)
VALUES (@chat_id, @project_id, @role, @content, @generation, sqlc.narg(tool_calls), sqlc.narg(content_raw), sqlc.narg(user_id), sqlc.narg(source), sqlc.narg(content_asset_url), sqlc.narg(risk_analyzed_at), @created_at)
RETURNING id;

-- name: SeedUserAccountFixture :one
-- Test-only fixture: inserts a minimal provider account row so chats can be
-- attributed to a team or personal account.
INSERT INTO user_accounts (organization_id, external_account_uuid, account_type)
VALUES (@organization_id, @external_account_uuid, @account_type)
RETURNING id;

-- name: SeedRiskPolicyFixture :one
-- Test-only fixture: inserts an enabled standard risk policy.
INSERT INTO risk_policies (project_id, organization_id, name, sources, version)
VALUES (@project_id, @organization_id, @name, @sources, 1)
RETURNING id;

-- name: SeedRiskResultFixture :one
-- Test-only fixture: records one open finding against a chat message.
INSERT INTO risk_results (project_id, organization_id, risk_policy_id, risk_policy_version, chat_message_id, source, found, rule_id, start_pos, end_pos)
VALUES (@project_id, @organization_id, @risk_policy_id, 1, @chat_message_id, @source, TRUE, @rule_id, @start_pos, @end_pos)
RETURNING id;

-- name: GetChatSessionLinkByParentFixture :one
-- Test-only inspection of a recorded session-lineage edge from its parent end.
SELECT kind, child_chat_id, parent_session_id, target_harness, organization_id, project_id
FROM chat_session_links
WHERE parent_chat_id = @parent_chat_id;

-- name: CountChatSessionLinksByKindFixture :one
SELECT COUNT(*)
FROM chat_session_links
WHERE parent_chat_id = @parent_chat_id
  AND kind = @kind;
-- name: ForceSoftDeleteRemoteSessionIssuerFixture :exec
-- Tombstones an outbound session issuer regardless of its clients. Production
-- deletes refuse while a live client references it, so this is the only way to
-- build the state the derivation must reject.
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE id = @id;

-- name: SetMCPServerRemoteSessionIssuerFixture :execrows
-- Test-only fixture: stamps the denormalised upstream authorization server on
-- an MCP server. Server creation cannot set it — no client bindings exist yet —
-- so tests seed it after the fact, standing in for the binding resync.
--
-- Returns the row count so the caller can insist the stamp landed: one that
-- matched nothing would otherwise let a negative test pass vacuously.
UPDATE mcp_servers
SET remote_session_issuer_id = @remote_session_issuer_id
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: CreateStripeBillingMetadataFixture :exec
-- Test-only fixture: associates an organization with a Stripe customer.
INSERT INTO billing_metadata (organization_id, stripe_customer_id)
VALUES (@organization_id, @stripe_customer_id);

-- name: SetUserSessionIssuerAuthorizationServerModeFixture :execrows
-- Test-only fixture that switches an issuer's authorization server mode and
-- pinned issuer URL, ahead of a management API that sets them. Project-scoped
-- issuers carry no organization_id, so their tenancy is read through the
-- project.
UPDATE user_session_issuers AS issuer
SET authorization_server_mode = @authorization_server_mode,
    pinned_issuer_url = sqlc.narg('pinned_issuer_url')
WHERE issuer.id = @issuer_id
  AND issuer.deleted IS FALSE
  AND COALESCE(
    issuer.organization_id,
    (SELECT p.organization_id FROM projects AS p WHERE p.id = issuer.project_id)
  ) = @organization_id::text;

-- name: SetMCPServerNetworkAccessModeFixture :execrows
-- Test-only fixture for building a pre-existing non-public row so update tests
-- can prove omitted values fail closed while explicit public_only recovers.
UPDATE mcp_servers
SET network_access_mode = @network_access_mode
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: SetMetaMCPServerNetworkAccessModeFixture :execrows
-- Test-only equivalent for Meta MCP servers.
UPDATE meta_mcp_servers
SET network_access_mode = @network_access_mode
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: InsertOrganizationTierUserSessionIssuerFixture :one
-- Writes an issuer that belongs to an organization and to no project. No
-- production surface creates one: CreateUserSessionIssuer always writes a
-- project_id. Tests need such a row to exercise the organization-tier arm of
-- the issuer predicates, the delete path's sweep for owners in a project other
-- than the caller's included.
INSERT INTO user_session_issuers (
    project_id,
    organization_id,
    slug,
    authn_challenge_mode,
    session_duration
)
VALUES (NULL, @organization_id, @slug, @authn_challenge_mode, @session_duration)
RETURNING id;

-- name: SeedJsonWebKeySetFixture :one
-- Builds the external credential / external key / key set chain a
-- json_web_key_sets row needs, for tests outside the jsonwebkeysets package.
-- Those tests reference the set row and never read its keys, so this skips the
-- KMS mint that jsonwebkeysets.CreateSet performs.
WITH credential AS (
    INSERT INTO external_credentials (organization_id, provider, name)
    VALUES (@organization_id, 'gcp_iam', @name || '-credential')
    RETURNING id
), key AS (
    INSERT INTO external_keys (organization_id, external_credential_id, provider, algorithm, name)
    SELECT @organization_id, credential.id, 'gcp_kms', 'RS256', @name || '-key' FROM credential
    RETURNING id
)
INSERT INTO json_web_key_sets (organization_id, external_key_id, name)
SELECT @organization_id, key.id, @name FROM key
RETURNING id;

-- name: SeedRemoteSessionClientForKeySetFixture :exec
-- Plants an issuer and a client referencing a key set, for the jsonwebkeysets
-- delete guard and its preflight. Those live in the jsonwebkeysets package,
-- which cannot reach the remotesessions service to build the reference.
WITH issuer AS (
    INSERT INTO remote_session_issuers (organization_id, slug, issuer, authorization_endpoint, token_endpoint)
    VALUES (@organization_id, @issuer_slug, 'https://idp.example.com', 'https://idp.example.com/authorize', 'https://idp.example.com/token')
    RETURNING id
)
INSERT INTO remote_session_clients (organization_id, remote_session_issuer_id, client_id, json_web_key_set_id)
SELECT @organization_id, issuer.id, @client_id, @json_web_key_set_id FROM issuer;

-- name: ClearRemoteSessionClientKeySetFixture :execrows
-- Releases a key set the way the detach endpoint does, so the delete guard can
-- be shown to read the live reference rather than any reference.
UPDATE remote_session_clients
SET json_web_key_set_id = NULL
WHERE json_web_key_set_id = @json_web_key_set_id;

-- name: SoftDeleteRemoteSessionClientsForKeySetFixture :execrows
-- Tombstones the clients referencing a key set, so the delete guard can be
-- shown to ignore them.
UPDATE remote_session_clients
SET deleted_at = clock_timestamp()
WHERE json_web_key_set_id = @json_web_key_set_id
  AND deleted IS FALSE;

-- name: CreateOwnerlessAgentFixture :exec
INSERT INTO agents (organization_id, owner_user_id, name)
VALUES (@organization_id, NULL, @name);

-- name: DeleteOrganizationUserRelationshipFixture :exec
DELETE FROM organization_user_relationships
WHERE organization_id = @organization_id AND user_id = @user_id;

-- name: SetAgentOwnerFixture :exec
-- TEST FIXTURE ONLY. Simulates ownership transfer before the transfer API lands.
UPDATE agents
SET owner_user_id = @owner_user_id
WHERE organization_id = @organization_id AND id = @id;

-- name: SetAgentSuspendedFixture :exec
UPDATE agents SET suspended_at = clock_timestamp() WHERE id = @id;

-- name: SetAgentRevokedFixture :exec
UPDATE agents
SET suspended_at = NULL, revoked_at = clock_timestamp()
WHERE id = @id;

-- name: SoftDeleteAgentFixture :exec
UPDATE agents SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: SetAgentInvalidLifecycleFixture :exec
UPDATE agents
SET suspended_at = clock_timestamp(), revoked_at = clock_timestamp()
WHERE id = @id;

-- name: SetAgentOwnerLatchTimestampOnlyFixture :exec
UPDATE agents SET owner_reassignment_required_at = clock_timestamp() WHERE id = @id;

-- name: SetAgentOwnerLatchReasonOnlyFixture :exec
UPDATE agents SET owner_reassignment_reason = 'owner unavailable' WHERE id = @id;

-- name: SetAgentOwnerLatchFixture :exec
UPDATE agents
SET owner_reassignment_required_at = clock_timestamp(),
    owner_reassignment_reason = 'owner unavailable'
WHERE id = @id;

-- name: SetAgentRevokedAndOwnerLatchFixture :exec
UPDATE agents
SET suspended_at = NULL,
    revoked_at = clock_timestamp(),
    owner_reassignment_required_at = clock_timestamp(),
    owner_reassignment_reason = 'owner unavailable'
WHERE id = @id;

-- name: ListAgentColumnNamesFixture :many
SELECT column_name::text
FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name = 'agents'
ORDER BY ordinal_position;

-- name: CreateProjectFixture :one
INSERT INTO projects (id, name, slug, organization_id)
VALUES (@id, @name, @slug, @organization_id)
RETURNING id;

-- name: CreateToolsetFixture :one
INSERT INTO toolsets (id, organization_id, project_id, name, slug)
VALUES (@id, @organization_id, @project_id, @name, @slug)
RETURNING id;

-- name: CreateRemoteMCPServerFixture :one
INSERT INTO mcp_servers (id, project_id, toolset_id, visibility)
VALUES (@id, @project_id, @toolset_id, @visibility)
RETURNING id;

-- name: SetMCPServerVisibilityFixture :exec
UPDATE mcp_servers SET visibility = @visibility WHERE id = @id AND project_id = @project_id;

-- name: SetMCPServerNameFixture :exec
-- Test-only fixture: gives an MCP server its own display name, the label a
-- member sees for it when they connect.
UPDATE mcp_servers SET name = @name WHERE id = @id AND project_id = @project_id;

-- name: CreateMCPServerCatalogueFixtures :execrows
INSERT INTO mcp_servers (id, project_id, name, slug, toolset_id, visibility)
SELECT
    generate_uuidv7(),
    @project_id,
    @name_prefix::text || LPAD(series::text, 4, '0'),
    @slug_prefix::text || LPAD(series::text, 4, '0'),
    @toolset_id,
    @visibility
FROM generate_series(0, GREATEST(sqlc.arg(server_count)::integer - 1, -1)) AS series;

-- name: CreateMCPGatewayFixture :one
INSERT INTO meta_mcp_servers (id, organization_id, project_id, name)
VALUES (@id, @organization_id, @project_id, @name)
RETURNING id;

-- name: InstallRemoteSessionIdentityWriteMarkerFixture :exec
-- Marks every remote_sessions update that leaves updated_at, last_used_at and the
-- access token alone, the identity restatement's signature, by appending to
-- validation_reason. The token write that follows a refresh's compare-and-swap
-- in the same transaction also leaves updated_at alone, but always replaces the
-- access token.
DO $install$
BEGIN
    CREATE FUNCTION mark_remote_session_identity_write() RETURNS trigger LANGUAGE plpgsql AS $fn$
    BEGIN
        NEW.validation_reason := concat(OLD.validation_reason, 'identity-write;');
        RETURN NEW;
    END
    $fn$;
    CREATE TRIGGER mark_remote_session_identity_write
        BEFORE UPDATE ON remote_sessions FOR EACH ROW
        WHEN (OLD.updated_at = NEW.updated_at AND OLD.last_used_at IS NOT DISTINCT FROM NEW.last_used_at
            AND OLD.access_token_encrypted IS NOT DISTINCT FROM NEW.access_token_encrypted
            AND OLD.access_token_org_encrypted IS NOT DISTINCT FROM NEW.access_token_org_encrypted)
        EXECUTE FUNCTION mark_remote_session_identity_write();
END
$install$;
-- name: ListDemoSeedAgentsFixture :many
SELECT id, owner_user_id
FROM agents
WHERE organization_id = @organization_id
ORDER BY id;

-- name: InsertDemoSeedPrincipalGrantFixture :one
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors)
VALUES (@organization_id, @principal_urn, 'agent:read', '{"resource_kind":"*","resource_id":"*"}')
RETURNING row_to_json(principal_grants)::text AS grant_json;

-- name: GetDemoSeedPrincipalGrantFixture :one
SELECT row_to_json(g)::text AS grant_json
FROM principal_grants g
WHERE organization_id = @organization_id
  AND id = (@grant_json::jsonb->>'id')::uuid;

-- name: CountDemoSeedAgentGrantsFixture :one
SELECT count(*) FILTER (WHERE scope = 'mcp:auth') AS auth_grants,
       count(*) FILTER (WHERE scope <> 'mcp:auth') AS policy_grants
FROM principal_grants
WHERE organization_id = @organization_id AND principal_urn LIKE 'agent:%';

-- name: ListDemoSeedAuthGrantsFixture :many
-- Every mcp:auth and mcp:blocked_auth grant in the organization, with the
-- names that identify its principal and auth client across seed runs, and
-- the default auth permission ledger kind that provisioned it, if any.
SELECT g.principal_urn,
       coalesce(a.name, '')::text AS agent_name,
       coalesce(r.workos_slug, '')::text AS role_slug,
       g.scope,
       coalesce(ac.name, g.selectors->>'resource_id', '')::text AS auth_client,
       coalesce(g.selectors->>'client_type', '')::text AS client_type,
       coalesce(g.selectors->>'connection_owner', '')::text AS connection_owner,
       coalesce(g.selectors->>'upstream_client', '')::text AS upstream_client,
       coalesce(p.kind, '')::text AS provision_kind
FROM principal_grants g
LEFT JOIN agents a
  ON a.organization_id = g.organization_id AND g.principal_urn = 'agent:' || a.id::text
LEFT JOIN organization_roles r
  ON r.organization_id = g.organization_id AND g.principal_urn = 'role:organization:' || r.id
LEFT JOIN mcp_auth_clients ac
  ON ac.organization_id = g.organization_id AND ac.id::text = g.selectors->>'resource_id'
LEFT JOIN auth_permission_provisions p
  ON p.organization_id = g.organization_id AND p.principal_urn = g.principal_urn
 AND p.scope = g.scope AND p.selectors = g.selectors
WHERE g.organization_id = @organization_id
  AND g.scope IN ('mcp:auth', 'mcp:blocked_auth');

-- name: CountDemoSeedAPIKeysFixture :one
SELECT count(*) FROM api_keys WHERE organization_id = @organization_id;

-- name: SetAPIKeyExpiresAtFixture :exec
-- Fast-forwards or rewinds an API key's expiry so tests can observe the
-- authentication boundary a credential rotation's grace window creates.
UPDATE api_keys
SET expires_at = @expires_at
WHERE key_hash = @key_hash;

-- name: SetAPIKeysCreatedAtFixture :exec
-- Pins created_at on an organization's keys so keys.list paging tests can
-- force ties on the first half of its (created_at, id) ordering.
UPDATE api_keys
SET created_at = @created_at
WHERE organization_id = @organization_id
  AND id = ANY(@ids::uuid[]);

-- name: SetAPIKeysLastAccessedAtFixture :exec
-- Pins last_accessed_at on an organization's keys so keys.list tests can
-- place keys on either side of its last_used windows.
UPDATE api_keys
SET last_accessed_at = @last_accessed_at
WHERE organization_id = @organization_id
  AND id = ANY(@ids::uuid[]);

-- name: CountAssistantAttachments :one
-- Count stored attachments, including those whose targets are soft-deleted.
SELECT count(*) AS mcp_servers FROM assistant_mcp_servers ams
WHERE ams.project_id = @project_id AND ams.assistant_id = @assistant_id;

-- name: SetUserSessionIssuerUseAuthenticationHostFixture :execrows
-- Project-scoped issuers carry no organization_id, so their tenancy is read
-- through the project.
UPDATE user_session_issuers AS issuer
SET use_authentication_host = @use_authentication_host
WHERE issuer.id = @issuer_id
  AND COALESCE(
    issuer.organization_id,
    (SELECT p.organization_id FROM projects AS p WHERE p.id = issuer.project_id)
  ) = @organization_id::text;

-- name: CreateWorkloadIssuerFixture :one
INSERT INTO workload_issuers (organization_id, project_id, name, issuer, jwks_uri)
VALUES (@organization_id, sqlc.narg(project_id), @name, @issuer, @jwks_uri)
RETURNING id;

-- name: CreateWorkloadIdentityAdmissionFixture :exec
INSERT INTO workload_identity_admissions (organization_id, project_id, workload_issuer_id, subject)
VALUES (@organization_id, sqlc.narg(project_id), @workload_issuer_id, @subject);

-- name: CreateWorkloadIdentityRuleFixture :exec
INSERT INTO workload_identity_admissions (organization_id, project_id, workload_issuer_id, subject, match_kind)
VALUES (@organization_id, sqlc.narg(project_id), @workload_issuer_id, @subject, @match_kind);

-- name: CreateWorkloadAgentAssignmentFixture :exec
INSERT INTO workload_agent_assignments (organization_id, workload_issuer_id, subject, match_kind, agent_id)
VALUES (@organization_id, @workload_issuer_id, @subject, @match_kind, @agent_id);

-- name: SoftDeleteWorkloadIssuerFixture :execrows
UPDATE workload_issuers
SET deleted_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id;

-- name: CreateWorkloadDeviceIssuerFixture :one
INSERT INTO workload_issuers (organization_id, name, issuer, jwks_uri, allow_wildcard_admission, key_source)
VALUES (@organization_id, @name, @issuer, @jwks_uri, false, 'device_keys')
RETURNING id;

-- name: CreateWorkloadDeviceKeyFixture :exec
INSERT INTO workload_device_keys (organization_id, workload_issuer_id, subject, public_jwk, thumbprint)
VALUES (@organization_id, @workload_issuer_id, @subject, @public_jwk, @thumbprint);

-- name: SetWorkloadIssuerKeySourceFixture :execrows
UPDATE workload_issuers
SET key_source = @key_source
WHERE id = @id
  AND organization_id = @organization_id;

-- name: SoftDeleteWorkloadDeviceKeyFixture :execrows
UPDATE workload_device_keys
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND subject = @subject
  AND deleted IS FALSE;

-- name: SoftDeleteWorkloadAdmissionFixture :execrows
UPDATE workload_identity_admissions
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND subject = @subject
  AND deleted IS FALSE;

-- name: CountLiveWorkloadDeviceKeysFixture :one
SELECT count(*)
FROM workload_device_keys
WHERE organization_id = @organization_id
  AND subject = @subject
  AND deleted IS FALSE;

-- name: ExpireWorkloadDeviceJoinTokensFixture :execrows
UPDATE workload_device_join_tokens
SET expires_at = clock_timestamp() - interval '1 minute'
WHERE organization_id = @organization_id;


-- Shared attachment fixtures exercise authorization boundaries in remote-session,
-- issuer-gate, and user-session projection tests.

-- name: RevokeAttachmentByIDFixture :execrows
UPDATE principal_remote_session_bindings SET revoked_at = clock_timestamp() WHERE id = $1;

-- name: CountAttachmentAuditEventsFixture :one
SELECT count(*) FROM audit_logs
 WHERE project_id = @project_id AND organization_id = @organization_id AND subject_id = @subject_id
 AND actor_id = @actor_id AND action IN ('remote-session:attach', 'remote-session:detach')
 AND metadata->>'principal_id' = @principal_id::text AND metadata->>'binding_id' IN (@binding_id::text, @replacement_binding_id::text)
 AND metadata ? 'grant_generation';

-- name: SetAttachmentSourceSubjectFixture :execrows
UPDATE remote_sessions SET subject_urn = $1 WHERE id = $2;

-- name: EnableAttachmentSourceRefreshFixture :execrows
UPDATE remote_sessions SET refresh_token_encrypted = 'refresh-ciphertext', auto_refresh = true, updated_at = $2 WHERE id = $1;

-- name: CountAttachmentHumanSessionsFixture :one
SELECT count(*) FROM user_sessions WHERE subject_urn = $1;

-- name: ClearAttachmentRefreshClaimFixture :execrows
UPDATE remote_sessions SET last_refresh_attempt_at = NULL WHERE id = $1;

-- name: SuspendAttachmentAgentFixture :execrows
UPDATE agents SET suspended_at = now() WHERE id = $1 AND organization_id = $2;

-- name: RevokeAttachmentAgentFixture :execrows
UPDATE agents SET revoked_at = now() WHERE id = $1 AND organization_id = $2;

-- name: LatchAttachmentOwnerFixture :execrows
UPDATE agents SET owner_reassignment_required_at = now(), owner_reassignment_reason = 'owner-loss' WHERE id = $1 AND organization_id = $2;

-- name: SoftDeleteAttachmentMembershipFixture :execrows
UPDATE organization_user_relationships SET deleted_at = now() WHERE user_id = $1 AND organization_id = $2;

-- name: SoftDeleteAttachmentOwnerFixture :execrows
UPDATE users SET deleted_at = now() WHERE id = $1;

-- name: AddAttachmentReplacementOwnerMembershipFixture :execrows
INSERT INTO organization_user_relationships (organization_id, user_id) VALUES ($1, 'replacement-owner');

-- name: SoftDeleteAttachmentConfigFixture :execrows
UPDATE user_session_issuers SET deleted_at = now() WHERE id = $1 AND project_id = $2;

-- name: SoftDeleteAttachmentClientFixture :execrows
UPDATE remote_session_clients SET deleted_at = now() WHERE id = $1 AND project_id = $2;

-- name: SoftDeleteAttachmentIssuerFixture :execrows
UPDATE remote_session_issuers SET deleted_at = now() WHERE id = $1 AND project_id = $2;

-- name: SoftDeleteAttachmentProjectFixture :execrows
UPDATE projects SET deleted_at = now() WHERE id = $1;

-- name: DisableAttachmentSourceRefreshFixture :execrows
UPDATE remote_sessions SET auto_refresh = false WHERE id = $1;

-- name: SetAttachmentSourceIdentityFixture :execrows
UPDATE remote_sessions SET upstream_email = $2, upstream_display_name = $3, identity_source = $4
 WHERE id = $1 AND user_session_issuer_id = $5;

-- name: RestoreAttachmentConfigFixture :execrows
UPDATE user_session_issuers SET deleted_at = NULL WHERE id = $1 AND project_id = $2;

-- name: CreateAttachmentMembershipFixture :execrows
INSERT INTO organization_user_relationships (organization_id, user_id) VALUES ($1, $2);

-- name: SetAttachmentAgentOwnerFixture :execrows
UPDATE agents SET owner_user_id = $1 WHERE id = $2 AND organization_id = $3;

-- name: MakeAttachmentClientGlobalFixture :execrows
UPDATE remote_session_clients SET project_id = NULL, organization_id = NULL WHERE id = $1;

-- name: MakeAttachmentIssuerGlobalFixture :execrows
UPDATE remote_session_issuers SET project_id = NULL, organization_id = NULL WHERE id = $1;

-- name: SoftDeleteAttachmentSourceFixture :execrows
UPDATE remote_sessions SET deleted_at = clock_timestamp() WHERE id = $1;

-- name: CreateAttachmentAgentFixture :execrows
INSERT INTO agents (id, organization_id, owner_user_id, name) VALUES ($1, $2, $3, $4);

-- name: InsertAttachmentFixture :execrows
INSERT INTO principal_remote_session_bindings
 (project_id, organization_id, principal_id, user_session_issuer_id, remote_session_client_id, remote_session_id, attached_by_subject_id, grant_generation)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8);

-- name: TransferAttachmentToReplacementOwnerFixture :execrows
UPDATE agents SET owner_user_id = 'replacement-owner' WHERE id = $1 AND organization_id = $2;

-- name: AttachmentSourceWasUsedFixture :one
SELECT (last_used_at IS NOT NULL)::boolean AS used FROM remote_sessions WHERE id = $1;

-- name: RevokeAgentAttachmentsFixture :execrows
UPDATE principal_remote_session_bindings SET revoked_at = clock_timestamp() WHERE project_id = $1 AND principal_id = $2;

-- name: RestoreAgentAttachmentsFixture :execrows
UPDATE principal_remote_session_bindings SET revoked_at = NULL WHERE project_id = $1 AND principal_id = $2;

-- name: CreateAttachmentUpstreamAgentFixture :execrows
INSERT INTO agents (id, organization_id, owner_user_id, name) VALUES ($1, $2, $3, 'upstream-agent');

-- name: GetAttachmentSourceIDFixture :one
SELECT id FROM remote_sessions WHERE remote_session_client_id = $1 AND subject_urn = $2;

-- name: CreateAttachmentForeignProjectFixture :execrows
INSERT INTO projects (id, organization_id, name, slug) VALUES ($1, $2, 'Other attachment project', 'other-attachment');

-- name: CreateAttachmentForeignOrganizationFixture :execrows
INSERT INTO organization_metadata (id, name, slug) VALUES ('org_attachment_other', 'Other attachment organization', 'other-attachment');

-- name: InsertAttachmentFromSourceFixture :execrows
INSERT INTO principal_remote_session_bindings
    (project_id, organization_id, principal_id, user_session_issuer_id, remote_session_client_id, remote_session_id, grant_generation, attached_by_subject_id)
    SELECT @project, @organization, @agent, @requesting, @client, s.id, s.grant_generation, s.subject_urn FROM remote_sessions AS s WHERE s.id = @source;

-- name: MutateAttachmentExpiredAccessRemainsRefreshableFixture :execrows
UPDATE remote_sessions SET access_expires_at = clock_timestamp() - interval '1 hour', refresh_expires_at = clock_timestamp() + interval '1 day' WHERE id = @source;

-- name: MutateAttachmentDetachedBindingFixture :execrows
DELETE FROM principal_remote_session_bindings WHERE project_id = @project AND principal_id = @agent;

-- name: MutateAttachmentRevokedBindingFixture :execrows
UPDATE principal_remote_session_bindings SET revoked_at = clock_timestamp() WHERE project_id = @project AND principal_id = @agent;

-- name: MutateAttachmentSupersededGrantGenerationFixture :execrows
UPDATE remote_sessions SET grant_generation = grant_generation + 1 WHERE id = @source;

-- name: MutateAttachmentDeletedSourceFixture :execrows
UPDATE remote_sessions SET deleted_at = clock_timestamp() WHERE id = @source;

-- name: MutateAttachmentSuspendedAgentFixture :execrows
UPDATE agents SET suspended_at = clock_timestamp() WHERE id = @agent AND organization_id = @organization;

-- name: MutateAttachmentRevokedAgentFixture :execrows
UPDATE agents SET revoked_at = clock_timestamp() WHERE id = @agent AND organization_id = @organization;

-- name: MutateAttachmentDeletedAgentFixture :execrows
UPDATE agents SET deleted_at = clock_timestamp() WHERE id = @agent AND organization_id = @organization;

-- name: MutateAttachmentOwnerReassignmentRequiredFixture :execrows
UPDATE agents SET owner_reassignment_required_at = clock_timestamp(), owner_reassignment_reason = 'membership_removed' WHERE id = @agent AND organization_id = @organization;

-- name: MutateAttachmentDeletedOwnerFixture :execrows
UPDATE users SET deleted_at = clock_timestamp() WHERE id = @owner;

-- name: MutateAttachmentInactiveOwnerMembershipFixture :execrows
UPDATE organization_user_relationships SET deleted_at = clock_timestamp() WHERE user_id = @owner AND organization_id = @organization;

-- name: MutateAttachmentDeletedClientFixture :execrows
UPDATE remote_session_clients SET deleted_at = clock_timestamp() WHERE id = @client AND project_id = @project;

-- name: MutateAttachmentDeletedRemoteIssuerFixture :execrows
UPDATE remote_session_issuers SET deleted_at = clock_timestamp() WHERE id = (SELECT c.remote_session_issuer_id FROM remote_session_clients AS c WHERE c.id = @client) AND remote_session_issuers.project_id = @project;

-- name: MutateAttachmentDeletedProvenanceIssuerFixture :execrows
UPDATE user_session_issuers SET deleted_at = clock_timestamp() WHERE id = @provenance AND project_id = @project;

-- name: MutateAttachmentForeignProjectBindingFixture :execrows
UPDATE principal_remote_session_bindings SET project_id = @foreign_project WHERE project_id = @project AND principal_id = @agent;

-- name: MutateAttachmentForeignProjectClientFixture :execrows
UPDATE remote_session_clients SET project_id = @foreign_project WHERE id = @client AND project_id = @project;

-- name: MutateAttachmentForeignProjectRemoteIssuerFixture :execrows
UPDATE remote_session_issuers SET project_id = @foreign_project WHERE id = (SELECT c.remote_session_issuer_id FROM remote_session_clients AS c WHERE c.id = @client) AND remote_session_issuers.project_id = @project;

-- name: MutateAttachmentForeignProjectProvenanceFixture :execrows
UPDATE user_session_issuers SET project_id = @foreign_project WHERE id = @provenance AND project_id = @project;

-- name: MutateAttachmentForeignOrganizationClientFixture :execrows
UPDATE remote_session_clients SET project_id = NULL, organization_id = 'org_attachment_other' WHERE id = @client AND project_id = @project;

-- name: MutateAttachmentForeignOrganizationProvenanceFixture :execrows
UPDATE user_session_issuers SET project_id = NULL, organization_id = 'org_attachment_other' WHERE id = @provenance AND project_id = @project;

-- name: MutateAttachmentDifferentSourceSubjectFixture :execrows
UPDATE remote_sessions SET subject_urn = 'user:another-owner' WHERE id = @source;

-- name: MutateAttachmentDirectAgentSourceDoesNotBypassAttachmentFixture :execrows
UPDATE remote_sessions SET subject_urn = @agent_subject WHERE id = @source;

-- name: MutateAttachmentDifferentAttachingSubjectFixture :execrows
UPDATE principal_remote_session_bindings SET attached_by_subject_id = 'user:another-owner' WHERE project_id = @project AND principal_id = @agent;

-- name: MutateAttachmentDifferentSourceClientFixture :execrows
UPDATE principal_remote_session_bindings SET remote_session_client_id = @other_client WHERE project_id = @project AND principal_id = @agent;

-- name: MutateAttachmentDifferentRequestingIssuerFixture :execrows
UPDATE principal_remote_session_bindings SET user_session_issuer_id = @provenance WHERE project_id = @project AND principal_id = @agent;

-- name: InsertPrincipalRemoteSessionBindingFixture :one
INSERT INTO principal_remote_session_bindings (
  project_id,
  organization_id,
  principal_id,
  user_session_issuer_id,
  remote_session_client_id,
  remote_session_id,
  grant_generation,
  attached_by_subject_id
) VALUES (
  @project_id,
  @organization_id,
  @principal_id,
  @user_session_issuer_id,
  @remote_session_client_id,
  @remote_session_id,
  @grant_generation,
  @attached_by_subject_id
)
RETURNING id;

-- name: GetPrincipalRemoteSessionBindingIssuerFixture :one
SELECT user_session_issuer_id
FROM principal_remote_session_bindings
WHERE id = @id;

-- name: GetPrincipalRemoteSessionBindingSessionFixture :one
SELECT remote_session_id
FROM principal_remote_session_bindings
WHERE id = @id;

-- name: CountActivePrincipalRemoteSessionBindingsForSessionFixture :one
SELECT COUNT(*)::int
FROM principal_remote_session_bindings
WHERE remote_session_id = @remote_session_id
  AND revoked_at IS NULL;

-- name: InsertRemoteSessionEMABindingFixture :one
INSERT INTO remote_session_ema_bindings (
  project_id,
  organization_id,
  user_session_issuer_id,
  remote_session_issuer_id,
  resource,
  remote_session_client_id
) VALUES (
  @project_id,
  @organization_id,
  @user_session_issuer_id,
  @remote_session_issuer_id,
  @resource,
  @remote_session_client_id
)
RETURNING id;

-- name: GetRemoteSessionEMABindingFixture :one
SELECT user_session_issuer_id, generation
FROM remote_session_ema_bindings
WHERE id = @id;

-- name: SoftDeleteUserSessionMigrationChildrenFixture :one
-- Builds tombstones across every counted migration child table without
-- invoking production cascades that would erase the independent test cases.
WITH client AS (
  UPDATE user_session_clients SET deleted_at = clock_timestamp()
  WHERE user_session_clients.id = @client_id AND user_session_clients.deleted IS FALSE
  RETURNING user_session_clients.id
), session AS (
  UPDATE user_sessions SET deleted_at = clock_timestamp()
  WHERE user_sessions.id = @session_id AND user_sessions.deleted IS FALSE
  RETURNING user_sessions.id
), consent AS (
  UPDATE user_session_consents SET deleted_at = clock_timestamp()
  WHERE user_session_consents.id = @consent_id AND user_session_consents.deleted IS FALSE
  RETURNING user_session_consents.id
), cimd AS (
  UPDATE user_session_issuer_cimd_clients SET deleted_at = clock_timestamp()
  WHERE user_session_issuer_cimd_clients.id = @cimd_id AND user_session_issuer_cimd_clients.deleted IS FALSE
  RETURNING user_session_issuer_cimd_clients.id
), remote AS (
  UPDATE remote_sessions SET deleted_at = clock_timestamp()
  WHERE remote_sessions.id = @remote_session_id AND remote_sessions.deleted IS FALSE
  RETURNING remote_sessions.id
)
SELECT
  (SELECT count(*)::int FROM client) AS clients,
  (SELECT count(*)::int FROM session) AS sessions,
  (SELECT count(*)::int FROM consent) AS consents,
  (SELECT count(*)::int FROM cimd) AS cimd_clients,
  (SELECT count(*)::int FROM remote) AS remote_sessions;

-- name: GetUserSessionMigrationTombstonesFixture :one
SELECT
  client.user_session_issuer_id AS client_issuer_id,
  client.project_id AS client_project_id,
  session.user_session_issuer_id AS session_issuer_id,
  session.project_id AS session_project_id,
  consent.project_id AS consent_project_id,
  cimd.user_session_issuer_id AS cimd_issuer_id,
  cimd.project_id AS cimd_project_id,
  remote.user_session_issuer_id AS remote_session_issuer_id
FROM user_session_clients AS client
JOIN user_sessions AS session ON session.id = @session_id
JOIN user_session_consents AS consent ON consent.id = @consent_id
JOIN user_session_issuer_cimd_clients AS cimd ON cimd.id = @cimd_id
JOIN remote_sessions AS remote ON remote.id = @remote_session_id
WHERE client.id = @client_id;
-- name: SetRemoteSessionValidationTrackingFixture :exec
-- Test helper for ageing a grant into the keepalive re-check window without
-- waiting for it. Scoped through the owning remote_session_client's project.
UPDATE remote_sessions s
SET last_validated_at = sqlc.narg('last_validated_at')::timestamptz,
    last_refresh_attempt_at = sqlc.narg('last_refresh_attempt_at')::timestamptz,
    created_at = COALESCE(sqlc.narg('created_at')::timestamptz, s.created_at)
FROM remote_session_clients c
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND c.project_id = @project_id;

-- name: ForceRemoteSessionIssuerTokenEndpointFixture :execrows
UPDATE remote_session_issuers AS i
SET token_endpoint = @token_endpoint
FROM remote_session_clients AS c
WHERE c.id = @remote_session_client_id
  AND i.id = c.remote_session_issuer_id
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id::text));

-- TEST FIXTURE ONLY. Points a client's issuer at fake userinfo and
-- introspection endpoints so the consent page's Verify can be exercised
-- against an authorization server the test controls.
-- name: ForceRemoteSessionIssuerEnrichmentEndpointsFixture :execrows
UPDATE remote_session_issuers AS i
SET userinfo_endpoint = sqlc.narg('userinfo_endpoint')::text,
    introspection_endpoint = sqlc.narg('introspection_endpoint')::text,
    jwks_uri = COALESCE(sqlc.narg('jwks_uri')::text, i.jwks_uri)
FROM remote_session_clients AS c
WHERE c.id = @remote_session_client_id
  AND i.id = c.remote_session_issuer_id
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id::text));

-- TEST FIXTURE ONLY. Plants a token_endpoint_auth_method directly, bypassing
-- the management API's key-set checks, so tests can build states those checks
-- (requireDetachableKeySet, requirePrivateKeyJWTKeySet) must then refuse.
-- name: ForceRemoteSessionClientAuthMethodFixture :execrows
UPDATE remote_session_clients
SET token_endpoint_auth_method = @token_endpoint_auth_method
WHERE id = @id
  AND project_id = @project_id;

-- name: ForceRemoteSessionClientRegistrationFixture :execrows
-- Test fixture: stamps the lifecycle columns a rotation reads, so a test can
-- stage a client whose issuer has rejected it or whose secret has expired.
UPDATE remote_session_clients
SET client_secret_expires_at = sqlc.narg('client_secret_expires_at'),
    upstream_rejected_at = sqlc.narg('upstream_rejected_at'),
    updated_at = clock_timestamp()
WHERE remote_session_clients.id = @id
  AND remote_session_clients.deleted IS FALSE
  AND remote_session_clients.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND (remote_session_clients.organization_id IS NULL OR remote_session_clients.organization_id = @organization_id)
  AND (remote_session_clients.organization_id = @organization_id AND remote_session_clients.project_id IS NULL
    OR EXISTS (SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id AND p.organization_id = @organization_id));

-- name: ForceRemoteSessionClientCredentialOwnerFixture :execrows
-- Test fixture: sets who owns a client's outbound credential, which no
-- application query changes after creation. A 'self' owner must satisfy
-- remote_session_clients_credential_owner_check, so the client needs a
-- confidential token endpoint auth method first.
UPDATE remote_session_clients
SET credential_owner = @credential_owner,
    updated_at = clock_timestamp()
WHERE remote_session_clients.id = @id
  AND remote_session_clients.deleted IS FALSE
  AND remote_session_clients.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND (remote_session_clients.organization_id IS NULL OR remote_session_clients.organization_id = @organization_id)
  AND (remote_session_clients.organization_id = @organization_id AND remote_session_clients.project_id IS NULL
    OR EXISTS (SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id AND p.organization_id = @organization_id));

-- name: ForceRemoteSessionIssuerRegistrationEndpointFixture :execrows
-- Test fixture: sets the registration endpoint on a client's issuer, which is
-- where a rotation re-registers the client. NULL stages an issuer that
-- publishes none.
UPDATE remote_session_issuers AS i
SET registration_endpoint = sqlc.narg('registration_endpoint'),
    updated_at = clock_timestamp()
FROM remote_session_clients AS c
WHERE c.id = @client_id
  AND i.id = c.remote_session_issuer_id
  AND c.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND (c.organization_id IS NULL OR c.organization_id = @organization_id)
  AND (c.organization_id = @organization_id AND c.project_id IS NULL
    OR EXISTS (SELECT 1 FROM projects p WHERE p.id = c.project_id AND p.organization_id = @organization_id))
  AND i.project_id IS NOT DISTINCT FROM c.project_id
  AND (i.organization_id = @organization_id OR (i.organization_id IS NULL AND i.project_id IS NOT NULL));

-- name: SoftDeleteRemoteSessionClientFixture :execrows
-- Test fixture: plants a tombstoned client for management-link rejection tests
-- without coupling those tests to a second service's authorization path.
UPDATE remote_session_clients
SET deleted_at = clock_timestamp()
WHERE remote_session_clients.id = @id
  AND remote_session_clients.deleted IS FALSE
  AND remote_session_clients.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND (remote_session_clients.organization_id IS NULL OR remote_session_clients.organization_id = @organization_id)
  AND (remote_session_clients.organization_id = @organization_id AND remote_session_clients.project_id IS NULL
    OR EXISTS (SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id AND p.organization_id = @organization_id));

-- name: SoftDeleteRemoteSessionIssuerFixture :execrows
-- Test fixture: plants a tombstoned issuer for management-link rejection tests
-- without coupling those tests to a second service's authorization path.
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE remote_session_issuers.id = @id
  AND remote_session_issuers.deleted IS FALSE
  AND remote_session_issuers.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND (remote_session_issuers.organization_id IS NULL OR remote_session_issuers.organization_id = @organization_id)
  AND (remote_session_issuers.organization_id = @organization_id AND remote_session_issuers.project_id IS NULL
    OR EXISTS (SELECT 1 FROM projects p WHERE p.id = remote_session_issuers.project_id AND p.organization_id = @organization_id));

-- name: SetPreparationFixtureIssuerCapability :exec
UPDATE remote_session_issuers
SET authorization_grant_profiles_supported = ARRAY['urn:ietf:params:oauth:grant-profile:id-jag'],
    grant_types_supported = ARRAY['authorization_code','refresh_token','urn:ietf:params:oauth:grant-type:jwt-bearer'],
    metadata_fetched_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id;

-- name: SetPreparationFixtureClientGrants :exec
UPDATE remote_session_clients SET grant_types = @grant_types::text[]
WHERE id = @id AND project_id = @project_id;

-- name: GetPreparationFixtureClientGrants :one
SELECT grant_types FROM remote_session_clients WHERE id = @id AND project_id = @project_id;

-- name: CountPreparationFixtureBindings :one
SELECT count(*) FROM remote_session_ema_bindings WHERE project_id = @project_id;

-- name: SetPreparationFixtureClientSecret :exec
UPDATE remote_session_clients SET token_endpoint_auth_method = 'client_secret_basic', client_secret_encrypted = @secret, client_secret_org_encrypted = NULL, client_secret_generation = client_secret_generation + 1
WHERE id = @id AND project_id = @project_id;

-- name: SetPreparationFixtureClientSecretExpiry :exec
UPDATE remote_session_clients SET client_secret_expires_at = @expires_at
WHERE id = @id AND project_id = @project_id;

-- Scoped fixtures for DCR preparation and lifecycle integration tests.
-- name: SetPreparationFixtureDCREndpoint :exec
UPDATE remote_session_issuers SET registration_endpoint = @endpoint, token_endpoint_auth_methods_supported=ARRAY['client_secret_basic'] WHERE id = @id AND project_id = @project_id;

-- name: SetPreparationFixtureInteractiveClient :exec
UPDATE remote_session_clients SET client_secret_encrypted='interactive-ciphertext', client_secret_org_encrypted = NULL, client_secret_generation = client_secret_generation + 1, token_endpoint_auth_method='client_secret_basic', grant_types=ARRAY['authorization_code','refresh_token'], scope=ARRAY['openid'] WHERE id = @id AND project_id = @project_id;

-- name: GetPreparationFixtureInteractiveClient :one
SELECT client_id,client_secret_encrypted,grant_types,scope FROM remote_session_clients WHERE id = @id AND project_id = @project_id;

-- name: CountPreparationFixtureIssuerClients :one
SELECT count(*) FROM remote_session_clients WHERE project_id = @project_id AND remote_session_issuer_id = @issuer_id;

-- name: AgePreparationFixtureClaim :exec
UPDATE remote_session_ema_bindings SET state='in_progress', claimed_at=clock_timestamp()-interval '2 minutes' WHERE id = @id AND project_id = @project_id;

-- name: GetPreparationFixtureRegistration :one
SELECT b.remote_session_client_id,b.requested_scopes,c.grant_types,c.client_secret_encrypted FROM remote_session_ema_bindings b JOIN remote_session_clients c ON c.id=b.remote_session_client_id AND (c.project_id = b.project_id OR (c.project_id IS NULL AND c.organization_id = b.organization_id)) WHERE b.id = @id AND b.project_id = @project_id AND b.organization_id = @organization_id;

-- name: SetPreparationFixtureTrust :exec
UPDATE user_session_issuers SET trusted_remote_session_issuer_id = @issuer_id WHERE id = @id AND project_id = @project_id;

-- name: DisableDelegationOrganizationFixture :exec
-- Test-only revocation of organization-scoped delegation authority.
UPDATE organization_metadata SET disabled_at = clock_timestamp()
WHERE id = @organization_id::text;

-- name: TombstoneInternalSessionIssuerFixture :exec
-- Test-only tombstone of an organization's internal session issuer.
UPDATE internal_session_issuers SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id::text;

-- name: SoftDeleteExternalCredentialFixture :exec
-- Test-only soft delete of an external credential in its tier: a NULL
-- organization_id names the platform tier.
UPDATE external_credentials SET deleted_at = clock_timestamp()
WHERE id = @id
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
  AND project_id IS NULL;

-- name: SetGcpIamCredentialServiceAccountFixture :exec
-- Test-only re-point of a credential's impersonated account in its tier,
-- tombstones included: a NULL organization_id names the platform tier.
UPDATE gcp_iam_credentials AS gic SET impersonate_service_account = sqlc.narg(impersonate_service_account)::text
FROM external_credentials AS ec
WHERE gic.external_credential_id = @external_credential_id
  AND ec.id = gic.external_credential_id
  AND ec.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
  AND ec.project_id IS NULL;

-- name: RevokeDelegationUserIssuersFixture :exec
-- Test-only revocation of organization-scoped delegation authority.
UPDATE user_session_issuers SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id::text;

-- name: RevokeDelegationClientsFixture :exec
-- Test-only revocation of organization-scoped delegation authority.
UPDATE remote_session_clients SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id::text;

-- name: RevokeDelegationIssuersFixture :exec
-- Test-only revocation of organization-scoped delegation authority.
UPDATE remote_session_issuers SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id::text;

-- name: GetDelegationRefreshClaimFixture :one
-- Inspect persisted cleanup even after the authority has been revoked.
SELECT refresh_claim_id, last_refresh_attempt_at FROM trusted_issuer_sessions
WHERE organization_id = @organization_id::text
AND remote_session_client_id = @client_id::uuid AND subject_urn = @subject;

-- name: SeedDelegationLoaderOrganizationFixture :exec
INSERT INTO organization_metadata (id, name, slug)
VALUES (@organization_id, @name, @slug);

-- name: SeedDelegationLoaderIssuerFixture :exec
-- A NULL organization represents a globally shared issuer.
INSERT INTO remote_session_issuers (id, organization_id, slug, issuer, authorization_endpoint, token_endpoint, jwks_uri)
VALUES (@id, sqlc.narg('organization_id')::text, @slug, @issuer, sqlc.narg('authorization_endpoint')::text, sqlc.narg('token_endpoint')::text, sqlc.narg('jwks_uri')::text);

-- name: SeedDelegationLoaderClientFixture :exec
-- Permit deliberately mismatched issuer ownership to test loader isolation.
INSERT INTO remote_session_clients (id, organization_id, remote_session_issuer_id, client_id, scope, token_endpoint_auth_method)
VALUES (@id, @organization_id::text, @remote_session_issuer_id, @client_id, @scope::text[], 'client_secret_basic');

-- name: SeedDelegationUserSessionIssuerFixture :exec
-- Trust the delegation client from an organization-scoped inbound session issuer.
INSERT INTO user_session_issuers (organization_id, slug, authn_challenge_mode, session_duration, trusted_remote_session_issuer_id, trusted_remote_session_client_id)
VALUES (@organization_id, @slug, 'interactive', interval '1 hour', @trusted_remote_session_issuer_id, @trusted_remote_session_client_id);

-- name: RestoreDelegationUserIssuersFixture :exec
UPDATE user_session_issuers SET deleted_at = NULL
WHERE organization_id = @organization_id::text;

-- name: ExpireDelegationAssertionFixture :exec
-- The delegation fixtures below force lifecycle and expiry state that
-- production writes cannot produce.
UPDATE trusted_issuer_sessions SET identity_assertion_expires_at = clock_timestamp() - interval '1 hour' WHERE id = @id;

-- name: ClearDelegationGenerationFixture :exec
UPDATE trusted_issuer_sessions SET credential_generation = NULL WHERE id = @id;

-- name: BackdateDelegationRefreshAttemptFixture :exec
UPDATE trusted_issuer_sessions SET last_refresh_attempt_at = clock_timestamp() - interval '2 days' WHERE id = @id;

-- name: ExpireDelegationCredentialFixture :exec
UPDATE trusted_issuer_sessions
SET identity_assertion_expires_at = clock_timestamp() - interval '1 hour',
    refresh_expires_at = clock_timestamp() - interval '1 hour'
WHERE id = @id;

-- name: MarkDelegationObservedFixture :exec
UPDATE trusted_issuer_sessions
SET observation_status = 'durable_credential_present',
    observed_at = clock_timestamp(),
    credential_obtained_at = clock_timestamp() - interval '1 day',
    last_refresh_succeeded_at = clock_timestamp() - interval '1 hour'
WHERE id = @id;

-- name: ExpireDelegationRefreshFixture :exec
UPDATE trusted_issuer_sessions
SET refresh_token_encrypted = NULL,
    refresh_expires_at = clock_timestamp() - interval '1 day',
    identity_assertion_expires_at = NULL
WHERE id = @id;

-- name: SetStaleDelegationRefreshExpiryFixture :exec
UPDATE trusted_issuer_sessions
SET identity_assertion_encrypted = 'valid-assertion',
    identity_assertion_expires_at = clock_timestamp() + interval '1 day',
    upstream_subject_encrypted = 'subject',
    refresh_expires_at = clock_timestamp() - interval '1 day'
WHERE id = @id;

-- name: SetDelegationProjectFixture :exec
UPDATE trusted_issuer_sessions SET project_id = @project_id WHERE id = @id;

-- name: GetDelegationAssertionOrSubjectPresentFixture :one
-- Reads private credential columns that no production query exposes.
SELECT ((identity_assertion_encrypted IS NOT NULL OR identity_assertion_org_encrypted IS NOT NULL) OR (upstream_subject_encrypted IS NOT NULL OR upstream_subject_org_encrypted IS NOT NULL))::boolean AS present
FROM trusted_issuer_sessions WHERE id = @id;

-- name: GetDelegationSecretsPresentFixture :one
SELECT ((identity_assertion_encrypted IS NOT NULL OR identity_assertion_org_encrypted IS NOT NULL) OR (refresh_token_encrypted IS NOT NULL OR refresh_token_org_encrypted IS NOT NULL) OR (upstream_subject_encrypted IS NOT NULL OR upstream_subject_org_encrypted IS NOT NULL) OR (nonce_encrypted IS NOT NULL OR nonce_org_encrypted IS NOT NULL))::boolean AS present
FROM trusted_issuer_sessions WHERE id = @id;

-- name: GetDelegationSecretsAndGenerationFixture :one
SELECT ((identity_assertion_encrypted IS NOT NULL OR identity_assertion_org_encrypted IS NOT NULL) OR (refresh_token_encrypted IS NOT NULL OR refresh_token_org_encrypted IS NOT NULL) OR (upstream_subject_encrypted IS NOT NULL OR upstream_subject_org_encrypted IS NOT NULL) OR (nonce_encrypted IS NOT NULL OR nonce_org_encrypted IS NOT NULL))::boolean AS present,
       credential_generation
FROM trusted_issuer_sessions WHERE id = @id;

-- name: SeedDelegationLifecycleSessionFixture :exec
-- Fabricates trusted issuer sessions in lifecycle states production writes
-- cannot produce.
INSERT INTO trusted_issuer_sessions (id, organization_id, remote_session_client_id, subject_urn, identity_assertion_encrypted, refresh_token_encrypted, upstream_subject_encrypted, nonce_encrypted, deleted_at)
VALUES (@id, @organization_id, @remote_session_client_id, 'user:cleanup-test', 'assertion', 'refresh', 'subject', 'nonce',
        CASE WHEN @lifecycle::text = 'deleted' THEN clock_timestamp() ELSE NULL END);

-- name: OrphanDelegationSessionFixture :exec
UPDATE trusted_issuer_sessions SET remote_session_client_id = NULL, organization_id = NULL WHERE id = @id;

-- name: StripDelegationOrphanSecretsFixture :exec
UPDATE trusted_issuer_sessions
SET remote_session_client_id = NULL, identity_assertion_encrypted = NULL, refresh_token_encrypted = NULL,
    upstream_subject_encrypted = NULL, nonce_encrypted = NULL
WHERE id = @id;

-- name: StripDelegationLifecycleSecretsFixture :exec
UPDATE trusted_issuer_sessions
SET identity_assertion_encrypted = NULL, refresh_token_encrypted = NULL, upstream_subject_encrypted = NULL, nonce_encrypted = NULL,
    deleted_at = CASE WHEN @lifecycle::text = 'secret-free-deleted' THEN clock_timestamp() ELSE NULL END,
    organization_id = CASE WHEN @lifecycle::text = 'secret-free-org-orphan' THEN NULL ELSE organization_id END
WHERE id = @id;

-- name: CountPreparationFixtureBindingByID :one
SELECT count(*) FROM remote_session_ema_bindings WHERE id = @id AND project_id = @project_id;

-- name: SeedLifecycleBindingClientFixture :exec
-- Include cross-tenant and deleted clients to exercise binding ownership guards.
INSERT INTO remote_session_clients (id, project_id, organization_id, remote_session_issuer_id, client_id, deleted_at)
VALUES (@id, sqlc.narg('project_id')::uuid, sqlc.narg('organization_id')::text, @remote_session_issuer_id, @client_id, CASE WHEN @deleted::boolean THEN clock_timestamp() ELSE NULL END);

-- name: IsLifecycleBackendBlockedFixture :one
-- Observe a specific writer's lock wait instead of relying on a scheduling delay.
SELECT cardinality(pg_blocking_pids(@pid::integer)) > 0 AS blocked;

-- name: SetPreparationFixtureTestClientSecret :exec
UPDATE remote_session_clients SET token_endpoint_auth_method='client_secret_basic',client_secret_encrypted='test-ciphertext', client_secret_org_encrypted = NULL, client_secret_generation = client_secret_generation + 1 WHERE id = @id AND project_id = @project_id;

-- name: LockPreparationFixtureIssuer :one
SELECT id FROM remote_session_issuers WHERE id = @id AND project_id = @project_id FOR UPDATE;

-- name: SetPreparationFixtureIssuerPostAuth :exec
UPDATE remote_session_issuers SET token_endpoint_auth_methods_supported=ARRAY['client_secret_post'] WHERE id = @id AND project_id = @project_id;

-- name: FailPreparationFixtureIssuerMetadata :exec
UPDATE remote_session_issuers SET metadata_last_error='discovery unavailable', metadata_last_error_at=clock_timestamp(), metadata_last_error_url='https://issuer.example.com/metadata' WHERE id = @id AND project_id = @project_id;

-- name: EnablePreparationFixtureCIMD :exec
UPDATE remote_session_issuers SET client_id_metadata_document_supported = true, token_endpoint_auth_methods_supported = array_append(token_endpoint_auth_methods_supported, 'none') WHERE id = @id AND project_id = @project_id;

-- name: SetPreparationFixtureCIMDURI :exec
UPDATE remote_session_clients SET client_id_metadata_uri = 'https://gram.example.com/client.json', client_id = 'https://gram.example.com/client.json', client_secret_encrypted = NULL, client_secret_org_encrypted = NULL, client_secret_generation = client_secret_generation + 1, token_endpoint_auth_method = 'none' WHERE id = @id AND project_id = @project_id;

-- name: SetPreparationFixtureConfidentialClient :execrows
-- Identity chaining refuses public clients: make a fixture client authenticate
-- with private_key_jwt against a key set, and its issuer accept that method.
WITH issuer AS (
    UPDATE remote_session_issuers
    SET token_endpoint_auth_methods_supported = array_append(array_remove(token_endpoint_auth_methods_supported, 'private_key_jwt'), 'private_key_jwt')
    WHERE remote_session_issuers.id = @remote_session_issuer_id AND remote_session_issuers.project_id = @project_id
    RETURNING remote_session_issuers.id
)
UPDATE remote_session_clients
SET token_endpoint_auth_method = 'private_key_jwt', json_web_key_set_id = @json_web_key_set_id, client_secret_encrypted = NULL, client_secret_org_encrypted = NULL, client_secret_generation = client_secret_generation + 1,
    organization_id = @organization_id
WHERE remote_session_clients.id = @id
  AND remote_session_clients.project_id = @project_id
  AND remote_session_clients.remote_session_issuer_id IN (SELECT issuer.id FROM issuer);

-- name: MovePreparationFixtureClientProject :execrows
UPDATE remote_session_clients SET project_id = @target_project_id
WHERE id = @id AND project_id = @project_id;

-- name: MovePreparationFixtureUserIssuerProject :execrows
UPDATE user_session_issuers SET project_id = @target_project_id
WHERE id = @id AND project_id = @project_id;

-- name: MovePreparationFixtureRemoteIssuerProject :execrows
UPDATE remote_session_issuers SET project_id = @target_project_id
WHERE id = @id AND project_id = @project_id;

-- name: CountPreparationFixtureLifecycleTriggers :one
SELECT count(*) FROM pg_catalog.pg_trigger t
JOIN pg_catalog.pg_proc p ON p.oid = t.tgfoid
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname = current_schema()
AND p.proname IN ('validate_remote_session_ema_binding_scope', 'guard_remote_session_ema_lifecycle');

-- name: ClearPreparationFixtureState :exec
-- Test fixture: represent a binding created without application lifecycle defaults.
UPDATE remote_session_ema_bindings SET state = NULL, grant_source = NULL
WHERE id = @id AND project_id = @project_id AND organization_id = @organization_id;

-- name: SetUserLifecycleFixture :exec
-- Test-only fixture: independently controls local/provider deletion and login
-- timestamps, including restoring local state without clearing provider deletion.
-- Users are global identities and have no project_id.
UPDATE users
SET deleted_at = sqlc.narg('deleted_at')::timestamptz,
    workos_deleted_at = sqlc.narg('workos_deleted_at')::timestamptz,
    last_login = sqlc.narg('last_login')::timestamptz
WHERE id = @id;

-- name: CountBackendsBlockedByFixture :one
-- Follow queued row-lock waiters as well as the direct holder; UNION deduplicates paths.
WITH RECURSIVE blocked(pid) AS (
    SELECT pid FROM pg_catalog.pg_stat_activity
    WHERE datname = current_database() AND @holder_pid::integer = ANY(pg_blocking_pids(pid))
    UNION
    SELECT activity.pid FROM pg_catalog.pg_stat_activity AS activity
    JOIN blocked AS blocker ON blocker.pid = ANY(pg_blocking_pids(activity.pid))
    WHERE activity.datname = current_database()
)
SELECT count(*) FROM blocked;

-- name: IsQueryBlockedByFixture :one
WITH RECURSIVE blocked(pid) AS (
    SELECT pid FROM pg_catalog.pg_stat_activity
    WHERE datname = current_database() AND @holder_pid::integer = ANY(pg_blocking_pids(pid))
    UNION
    SELECT activity.pid FROM pg_catalog.pg_stat_activity AS activity
    JOIN blocked AS blocker ON blocker.pid = ANY(pg_blocking_pids(activity.pid))
    WHERE activity.datname = current_database()
)
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_stat_activity AS activity
    JOIN blocked USING (pid)
    WHERE activity.state = 'active' AND activity.wait_event_type = 'Lock'
      AND activity.query LIKE @query_pattern::text
);

-- name: SetLocalLockTimeoutFixture :one
SELECT set_config('lock_timeout', @timeout::text, true);

-- name: LockToolsetNowaitFixture :one
SELECT id FROM toolsets WHERE project_id = @project_id AND slug = @slug AND deleted IS FALSE FOR UPDATE NOWAIT;

-- name: LockToolsetNoKeyUpdateFixture :one
-- Parks a writer that wants the toolset row's FOR UPDATE lock while still
-- allowing rows that reference the toolset to be inserted.
--
-- FOR UPDATE is the wrong tool for that: it conflicts with the FOR KEY SHARE
-- lock PostgreSQL takes on the referenced row for a foreign key, so holding it
-- also blocks attaching an mcp_servers row to this toolset — and a test that
-- needs to do exactly that while a writer waits deadlocks itself. FOR NO KEY
-- UPDATE conflicts with FOR UPDATE but not with FOR KEY SHARE, which is the
-- combination an interleaving test needs.
SELECT id FROM toolsets WHERE project_id = @project_id AND slug = @slug AND deleted IS FALSE FOR NO KEY UPDATE NOWAIT;

-- name: LockMCPServerRowNowaitFixture :one
-- Probes whether anyone currently holds the MCP server row lock, without
-- waiting. Used to assert lock ORDER: a writer parked on the toolset row must
-- not already be holding this one, or the two rows are taken in opposite
-- orders by different paths and the pair can deadlock.
SELECT id FROM mcp_servers WHERE id = @id AND project_id = @project_id AND deleted IS FALSE FOR UPDATE NOWAIT;

-- name: LockMCPServerRowFixture :one
-- Holds the row lock a dashboard edit of this MCP server would take, so a test
-- can prove a writer pins the server-to-toolset binding before deciding what
-- to change.
SELECT id FROM mcp_servers WHERE id = @id AND project_id = @project_id AND deleted IS FALSE FOR UPDATE;

-- name: RepointMCPServerToolsetFixture :one
-- Moves an MCP server onto a different backing toolset, which is what
-- UpdateMCPServer does to toolset_id. Used to stage the race where the target
-- of a tool-exposure change moves after it was read.
--
-- The target toolset is resolved through toolsets scoped to the same project
-- and organization, not taken on trust from the caller. mcp_servers.toolset_id
-- has no composite constraint pairing it with project_id, so an unscoped
-- version of this fixture could manufacture exactly the cross-project and
-- cross-organization binding this workflow exists to refuse — and a test
-- fixture that can build an impossible state makes the suite prove nothing.
UPDATE mcp_servers AS m
SET toolset_id = (
        SELECT t.id
        FROM toolsets AS t
        JOIN projects AS p
          ON p.id = t.project_id
         AND p.organization_id = t.organization_id
         AND p.deleted IS FALSE
        WHERE t.id = @toolset_id
          AND t.project_id = @project_id
          AND t.organization_id = @organization_id
          AND t.deleted IS FALSE
    ),
    updated_at = clock_timestamp()
WHERE m.id = @id
  AND m.project_id = @project_id
  AND m.deleted IS FALSE
  -- Refuses rather than nulling the backend when the target does not resolve
  -- in this tenancy: the exclusivity CHECK requires exactly one backend, so a
  -- fixture that silently cleared it would fail far from the real cause.
  AND EXISTS (
      SELECT 1 FROM toolsets AS t
      WHERE t.id = @toolset_id
        AND t.project_id = @project_id
        AND t.organization_id = @organization_id
        AND t.deleted IS FALSE
  )
RETURNING m.id;

-- name: LockExternalOAuthMetadataNowaitFixture :one
SELECT id FROM external_oauth_server_metadata WHERE id = @id AND project_id = @project_id FOR UPDATE NOWAIT;

-- name: AcquireTestLockFixture :exec
-- Transaction-scoped advisory locks for testing the synchronization helpers themselves.
SELECT pg_advisory_xact_lock(@key::bigint);

-- name: LockPublishOutboxRowFixture :one
SELECT id FROM publish_outbox WHERE id = @id AND organization_id = @organization_id FOR UPDATE;

-- name: GetAdvisoryLockHolderFixture :one
-- Resolve a service-owned session lock by its exact application key.
SELECT locks.pid::integer FROM pg_catalog.pg_locks AS locks
WHERE locks.locktype = 'advisory' AND locks.granted
  AND locks.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
  AND locks.classid = ((hashtextextended(@key::text, 0) >> 32) & 4294967295)::oid
  AND locks.objid = (hashtextextended(@key::text, 0) & 4294967295)::oid
  AND locks.objsubid = 1;

-- name: CountAdvisoryLockWaitersFixture :one
-- Count sessions blocked on an advisory lock by its exact application key.
SELECT count(*)::integer FROM pg_catalog.pg_locks AS locks
WHERE locks.locktype = 'advisory' AND NOT locks.granted
  AND locks.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
  AND locks.classid = ((hashtextextended(@key::text, 0) >> 32) & 4294967295)::oid
  AND locks.objid = (hashtextextended(@key::text, 0) & 4294967295)::oid
  AND locks.objsubid = 1;

-- name: BackendPIDFixture :one
-- Identify a holder exposed only through a transaction-enlisted query interface.
SELECT pg_backend_pid();

-- name: InsertDeploymentAssetFixture :exec
INSERT INTO assets (id, project_id, organization_id, name, url, kind, content_type, content_length, sha256)
VALUES (@id, @project_id, @organization_id, @name, @url, @kind, @content_type, 1, @sha256);

-- name: InsertCompletedDeploymentFixture :exec
WITH created AS (
  INSERT INTO deployments (id, user_id, project_id, organization_id, idempotency_key)
  VALUES (@id, @user_id, @project_id, @organization_id, @idempotency_key)
  RETURNING id
)
INSERT INTO deployment_statuses (deployment_id, status)
SELECT id, 'completed' FROM created;

-- name: InsertDeploymentFunctionFixture :exec
INSERT INTO deployments_functions (id, deployment_id, asset_id, name, slug, runtime)
VALUES (@id, @deployment_id, @asset_id, @name, @slug, @runtime);

-- name: InsertFunctionToolDefinitionFixture :exec
INSERT INTO function_tool_definitions (tool_urn, project_id, deployment_id, function_id, runtime, name, description)
VALUES (@tool_urn, @project_id, @deployment_id, @function_id, @runtime, @name, @description);

-- name: InsertToolsetVersionFixture :exec
-- Tenant-scoped on purpose: the insert only lands when the named toolset
-- really belongs to the named project and organization, so a fixture cannot
-- reach across tenants the way a bare toolset id would let it.
INSERT INTO toolset_versions (toolset_id, version, tool_urns)
SELECT t.id, @version, @tool_urns::TEXT[]
FROM toolsets t
WHERE t.id = @toolset_id
  AND t.project_id = @project_id
  AND t.organization_id = @organization_id
  AND t.deleted IS FALSE;
-- name: DeleteRetainedCatalogSourcesFixture :exec
DELETE FROM mcp_registries;

-- name: InsertRetainedLegacyCatalogSourceFixture :exec
INSERT INTO mcp_registries (id,name,url,source_type,auth_profile,enabled,certification_state,source_key) VALUES ($1,'Legacy catalog','https://legacy.example.test','pulse_v0_1','pulse_server_credentials',true,'certified','pulse');

-- name: SetRemoteSessionIssuerOmitScopeFallbackFixture :execrows
-- Scoped to the issuer's own tier: NULL project and organization name a global issuer.
UPDATE remote_session_issuers
SET omit_scope_fallback = @omit_scope_fallback
WHERE id = @id
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text;

-- name: SetOrganizationVerifiedDomainsFixture :exec
UPDATE organization_metadata
SET verified_domains = @verified_domains::text[]
WHERE id = @id;

-- name: SeedInternalSessionIssuerFixture :one
-- An organization's Speakeasy issuer over an existing key set, for tests that
-- reference the issuer row without signing.
INSERT INTO internal_session_issuers (organization_id, issuer, json_web_key_set_id)
VALUES (@organization_id, @issuer, @json_web_key_set_id)
RETURNING id;

-- name: DisableInternalSessionIssuerFixture :execrows
UPDATE internal_session_issuers
SET disabled_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id AND id = @id AND deleted IS FALSE;

-- name: WithdrawJsonWebKeyKeepingUpdatedAtFixture :execrows
-- Soft-deletes one key without moving its updated_at, so a test can show a
-- cache notices a key change that leaves every timestamp unchanged.
UPDATE json_web_keys
SET deleted_at = updated_at
WHERE organization_id = @organization_id AND kid = @kid AND deleted IS FALSE;

-- name: CountWaitingAdvisoryLocksFixture :one
-- Advisory lock requests still waiting, so a test can tell a writer blocked.
SELECT count(*)::bigint AS waiting FROM pg_catalog.pg_locks
WHERE locktype = 'advisory' AND NOT granted
  AND database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database());

-- name: CountMcpMetadataForBackendIDFixture :one
SELECT count(*)
FROM mcp_metadata
WHERE project_id = @project_id
  AND mcp_server_id = @backend_id::uuid;

-- name: SetMcpMetadataHeaderDisplayNamesFixture :execrows
UPDATE mcp_metadata
SET header_display_names = @header_display_names
WHERE id = @id
  AND project_id = @project_id;

-- name: CountPendingSignInRevocationDeliveries :one
SELECT count(*)
FROM sign_in_revocation_deliveries
WHERE organization_id = @organization_id
  AND delivered_at IS NULL;

-- name: SeedInternalSessionIssuerSignInMethodsFixture :exec
-- Plants an organization's internal session issuer limited to the given
-- sign-in tiers, skipping the KMS provisioning the real enable performs.
WITH credential AS (
    INSERT INTO external_credentials (organization_id, provider, name)
    VALUES (@organization_id, 'gcp_iam', @name || '-credential')
    RETURNING id
), key AS (
    INSERT INTO external_keys (organization_id, external_credential_id, provider, algorithm, name)
    SELECT @organization_id, credential.id, 'gcp_kms', 'RS256', @name || '-key' FROM credential
    RETURNING id
), key_set AS (
    INSERT INTO json_web_key_sets (organization_id, external_key_id, name)
    SELECT @organization_id, key.id, @name FROM key
    RETURNING id
)
INSERT INTO internal_session_issuers (organization_id, issuer, json_web_key_set_id, allowed_sign_in_methods, allowed_microsoft_tenant_ids)
SELECT @organization_id, @issuer, key_set.id, sqlc.narg(allowed_sign_in_methods)::text[], sqlc.narg(allowed_microsoft_tenant_ids)::text[] FROM key_set;

-- name: MakeSignInRevocationDeliveriesDueFixture :exec
-- Skips the backoff so a test can retry failed deliveries at once.
UPDATE sign_in_revocation_deliveries
SET next_attempt_at = NULL,
    claimed_until = NULL
WHERE organization_id = @organization_id
  AND delivered_at IS NULL;

-- name: ListSignInRevocationDeliveriesFixture :many
SELECT id, kind, target, attempts, effective_at, next_attempt_at, claimed_until, delivered_at
FROM sign_in_revocation_deliveries
WHERE organization_id = @organization_id
ORDER BY created_at, id;

-- name: ListMCPSkillObservations :many
-- The skill observations one project recorded with one provider, oldest first.
SELECT *
FROM skill_observations
WHERE project_id = @project_id
  AND provider = @provider::text
ORDER BY seen_at ASC, id ASC;

-- name: SetDirectoryGroupWorkOSDeletedFixture :exec
-- Deletes a directory group as a WorkOS deletion does, setting both markers,
-- or with deleted false brings it back by clearing them.
UPDATE directory_groups
SET workos_deleted_at = CASE WHEN @deleted::boolean THEN clock_timestamp() END,
    deleted_at = CASE WHEN @deleted::boolean THEN clock_timestamp() END
WHERE id = @id;

-- name: SetDirectoryUserAttributesFixture :exec
UPDATE directory_users
SET attributes = @attributes::jsonb
WHERE workos_directory_user_id = @workos_directory_user_id;

-- name: SetDirectoryUserWorkOSDeletedFixture :exec
-- Deletes a directory user as a WorkOS deletion does, setting both markers.
UPDATE directory_users
SET workos_deleted_at = clock_timestamp(),
    deleted_at = clock_timestamp()
WHERE workos_directory_user_id = @workos_directory_user_id;

-- name: SoftDeleteDirectoryGroupRoleMappingsFixture :exec
UPDATE directory_role_mappings
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND directory_group_id = @directory_group_id
  AND deleted IS FALSE;

-- name: ListDirectoryReviewItemsFixture :many
-- Every review item of an organization, oldest first, with its source as a
-- group's WorkOS ID or key=value.
SELECT
  i.kind,
  COALESCE(dg.workos_directory_group_id, i.attribute_key || '=' || i.attribute_value)::text AS source,
  i.occurrence,
  i.state
FROM directory_review_items AS i
LEFT JOIN directory_groups AS dg ON dg.id = i.directory_group_id
WHERE i.organization_id = @organization_id
ORDER BY i.created_at, i.id;

-- name: SetPendingDirectoryReviewItemsStateFixture :exec
-- Resolves an organization's pending items of one kind, as an admin would.
UPDATE directory_review_items
SET state = @state, resolved_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND kind = @kind
  AND state = 'pending';

-- name: GetDirectoryReviewItemStateFixture :one
SELECT state FROM directory_review_items WHERE id = @id;

-- name: ListDirectoryReviewOrgStateIDsFixture :many
SELECT organization_id FROM directory_review_org_states ORDER BY organization_id;

-- name: DirectoryReviewAttributeOptedOutFixture :one
SELECT EXISTS (
  SELECT 1 FROM directory_review_attribute_opt_outs
  WHERE organization_id = @organization_id
    AND attribute_key = @attribute_key
    AND deleted IS FALSE
);

-- name: InsertMCPServerRemoteSessionClientFixture :exec
-- Test-only fixture: inserts an MCP server outbound client association with
-- no application checks, so a test can prove the schema itself refuses a
-- cross-tenant row.
INSERT INTO mcp_server_remote_session_clients (project_id, organization_id, mcp_server_id, remote_session_client_id, client_attachment_scope)
VALUES (
    @project_id, @organization_id, @mcp_server_id, @remote_session_client_id,
    (SELECT c.attachment_scope FROM remote_session_clients AS c WHERE c.id = @remote_session_client_id)
);

-- name: StampMCPServerUpstreamClientFixture :execrows
-- Test-only fixture: gives an MCP server an outbound client both ways, setting
-- mcp_servers.remote_session_issuer_id to the client's provider and adding the
-- association, so a test survives readers moving from one to the other.
--
-- Returns the row count so the caller can insist the stamp landed.
WITH client AS (
    SELECT c.id, c.attachment_scope, c.remote_session_issuer_id
    FROM remote_session_clients AS c
    WHERE c.id = @remote_session_client_id
), association AS (
    INSERT INTO mcp_server_remote_session_clients (project_id, organization_id, mcp_server_id, remote_session_client_id, client_attachment_scope)
    SELECT @project_id, @organization_id, @mcp_server_id, client.id, client.attachment_scope
    FROM client
)
UPDATE mcp_servers
SET remote_session_issuer_id = client.remote_session_issuer_id
FROM client
WHERE mcp_servers.id = @mcp_server_id
  AND mcp_servers.project_id = @project_id;

-- name: GetMCPServerSoleUpstreamIssuerFixture :one
-- Test-only fixture: the one-provider subquery that reader queries copy, kept
-- here so the parity test pins it against upstreamclients.ServerUpstreamIssuers.
SELECT sole.id AS remote_session_issuer_id
FROM mcp_servers AS s
LEFT JOIN remote_session_issuers AS sole
  ON sole.id = (
    SELECT CASE WHEN count(DISTINCT c.remote_session_issuer_id) = 1
                THEN (array_agg(DISTINCT c.remote_session_issuer_id))[1] END
    FROM mcp_server_remote_session_clients AS a
    JOIN remote_session_clients AS c
      ON c.id = a.remote_session_client_id
     AND c.deleted IS FALSE
    JOIN remote_session_issuers AS i
      ON i.id = c.remote_session_issuer_id
     AND i.deleted IS FALSE
    WHERE a.mcp_server_id = s.id
      AND a.deleted IS FALSE
  )
WHERE s.id = @id;

-- name: ClearMCPServerRemoteSessionClientsFixture :exec
-- Test-only fixture: removes every outbound client association of one MCP
-- server, so a table-driven test can set each case's associations afresh.
DELETE FROM mcp_server_remote_session_clients WHERE mcp_server_id = @mcp_server_id;

-- name: CopyConsentEMACredentialToProjectFixture :exec
-- TEST FIXTURE ONLY. A pending organization-issued consent in another member project.
INSERT INTO remote_session_ema_credentials (
  organization_id, project_id, user_session_issuer_id, remote_session_issuer_id,
  remote_session_client_id, resource, subject_urn, client_selection,
  remote_session_ema_binding_id, ema_binding_generation, ema_provider,
  internal_session_issuer_id, internal_session_issuer_updated_at, internal_session_issuer_key_id, sign_in_id,
  access_token_encrypted, access_expires_at
)
SELECT c.organization_id, p.id, c.user_session_issuer_id, c.remote_session_issuer_id,
       c.remote_session_client_id, c.resource, c.subject_urn, c.client_selection,
       c.remote_session_ema_binding_id, c.ema_binding_generation, c.ema_provider,
       c.internal_session_issuer_id, c.internal_session_issuer_updated_at, c.internal_session_issuer_key_id, c.sign_in_id,
       c.access_token_encrypted, c.access_expires_at
FROM remote_session_ema_credentials AS c
JOIN projects AS p ON p.id = @project_id AND p.organization_id = c.organization_id
WHERE c.id = @id AND c.organization_id = @organization_id AND c.user_session_id IS NULL;

-- name: ListUserSessionCredentialsForSubjectFixture :many
-- Test-only fixture: every session row of one subject, oldest first, with the
-- credential it belongs to, so a test can follow refresh rotation.
SELECT id, COALESCE(credential_id, id)::uuid AS credential_id, deleted
FROM user_sessions
WHERE subject_urn = @subject_urn
ORDER BY created_at, id;

-- name: CountDatabasesWithPrefixFixture :one
-- Databases whose name starts with a prefix, so a test can show clones are dropped.
SELECT count(*)::bigint AS databases FROM pg_catalog.pg_database
WHERE starts_with(datname, @prefix::text);

-- name: SeedChatMessageParticipantFixture :exec
-- Test-only fixture: records one participant snapshot on a captured message.
INSERT INTO chat_message_participants (project_id, chat_id, message_id, provider, provider_user_id, user_id)
VALUES (@project_id, @chat_id, @message_id, @provider, @provider_user_id, sqlc.narg(user_id));
-- name: ExpireAssistantInferenceCredentialForTest :exec
UPDATE api_keys SET expires_at = clock_timestamp() - interval '1 hour'
WHERE organization_id = @organization_id AND id IN (SELECT c.api_key_id FROM assistant_inference_credentials c WHERE c.project_id = @project_id AND c.id = @id);

-- name: CountOutboxRows :one
-- Counts all legacy events in an isolated cloned test database.
SELECT count(*) FROM outbox;


-- name: CurrentDatabaseTime :one
-- The database's clock, for tests that compare against timestamps the
-- database wrote.
SELECT clock_timestamp()::timestamptz AS now;

-- name: SoftDeleteHTTPToolDefinitionFixture :exec
UPDATE http_tool_definitions
SET deleted_at = clock_timestamp()
WHERE project_id = @project_id
  AND deployment_id = @deployment_id
  AND tool_urn = @tool_urn;

-- name: ExpireUserSessionFixture :execrows
-- Test-only fixture: expires a session without waiting for its access token TTL.
UPDATE user_sessions
SET expires_at = clock_timestamp() - interval '1 second'
WHERE id = @id
  AND organization_id = @organization_id::text
  AND project_id = @project_id::uuid
  AND user_session_issuer_id = @user_session_issuer_id;

-- name: ExpireUserSessionAuthorizationFixture :execrows
-- Test-only fixture: puts a live session past its refresh deadline without soft-deleting it.
UPDATE user_sessions
SET refresh_expires_at = clock_timestamp() - interval '1 second'
WHERE id = @id
  AND organization_id = @organization_id::text
  AND project_id = @project_id::uuid
  AND user_session_issuer_id = @user_session_issuer_id;

-- name: ExpireAPIKeyFixture :exec
-- Test-only fixture: puts a key's expiry in the past.
UPDATE api_keys
SET expires_at = clock_timestamp() - interval '1 minute'
WHERE id = @id
  AND organization_id = @organization_id;
-- name: CreateRemoteMCPBackendFixture :exec
INSERT INTO remote_mcp_servers (id, project_id, transport_type, url)
VALUES (@id, @project_id, 'streamable-http', @url);

-- name: CreateRemoteBackedMCPServerFixture :exec
INSERT INTO mcp_servers (id, project_id, slug, name, remote_mcp_server_id, visibility)
VALUES (@id, @project_id, @slug, @slug, @remote_mcp_server_id, @visibility);

-- name: CreateRemoteMCPCredentialHeaderFixture :exec
INSERT INTO remote_mcp_server_headers (remote_mcp_server_id, name, is_secret, value)
VALUES (@remote_mcp_server_id, 'Authorization', TRUE, @value);

-- name: SetMCPServerRequiresUpstreamAuthFixture :exec
UPDATE mcp_servers SET requires_upstream_auth = @requires_upstream_auth WHERE id = @id;

-- name: GetMCPServerRequiresUpstreamAuthFixture :one
SELECT requires_upstream_auth FROM mcp_servers WHERE id = @id;

-- name: CreateAuthClientFixture :one
INSERT INTO mcp_auth_clients (organization_id, project_id, client_type, source, name)
VALUES (@organization_id, @project_id, @client_type, 'backfill', @name)
RETURNING id;

-- name: CreateAuthClientHeaderFixture :exec
INSERT INTO mcp_auth_client_headers (auth_client_id, organization_id, name, is_secret, value)
VALUES (@auth_client_id, @organization_id, @name, @is_secret, @value);

-- name: AssociateAuthClientFixture :exec
INSERT INTO mcp_server_auth_clients (project_id, organization_id, mcp_server_id, auth_client_id, client_attachment_scope, source)
VALUES (
    @project_id, @organization_id, @mcp_server_id, @auth_client_id,
    (SELECT ac.attachment_scope FROM mcp_auth_clients ac WHERE ac.id = @auth_client_id),
    'backfill'
);

-- name: SoftDeleteAuthClientFixture :exec
UPDATE mcp_auth_clients
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id AND deleted IS FALSE;

-- name: HardDeleteAuthClientFixture :exec
DELETE FROM mcp_auth_clients
WHERE id = @id AND organization_id = @organization_id;

-- name: SetWorkloadIssuerWildcardAdmissionForTest :execrows
-- Test-only fixture for an issuer policy change while admission waits on its lock.
UPDATE workload_issuers SET allow_wildcard_admission = @allow_wildcard_admission
WHERE organization_id = @organization_id
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND id = @id AND deleted IS FALSE;

-- name: SetWorkloadIssuerAssertionReuseFixture :exec
UPDATE workload_issuers SET allow_assertion_reuse = @allow_assertion_reuse::boolean
WHERE id = @id AND organization_id = @organization_id;

-- name: WorkloadIssuerWriteIsBlockedFixture :one
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_stat_activity
    WHERE datname = current_database()
      AND wait_event_type = 'Lock'
      AND query LIKE '%LockWorkloadIssuerForWrite%'
)::boolean;

-- name: LockMCPServerForUpdateFixture :one
-- Test-only synchronization: holds an MCP server's row lock.
SELECT id
FROM mcp_servers
WHERE id = @id
FOR UPDATE;

-- name: SetHostedToolsetVisibilityFixture :execrows
-- Sets a toolset's hosting visibility on its canonical MCP server, which owns it.
UPDATE mcp_servers
SET visibility = @visibility, updated_at = clock_timestamp()
WHERE id = @id AND toolset_id = @id AND project_id = @project_id AND deleted IS FALSE;

-- name: SetHostedToolsetIssuerFixture :execrows
UPDATE mcp_servers
SET user_session_issuer_id = @user_session_issuer_id, updated_at = clock_timestamp()
WHERE id = @id AND toolset_id = @id AND project_id = @project_id AND deleted IS FALSE;

-- name: RetireHostedToolsetEndpointsFixture :exec
UPDATE mcp_endpoints
SET deleted_at = clock_timestamp()
WHERE mcp_server_id = @id AND project_id = @project_id AND deleted IS FALSE;

-- name: CreateHostedToolsetEndpointFixture :execrows
-- Gives the canonical MCP server of a toolset an endpoint.
INSERT INTO mcp_endpoints (project_id, mcp_server_id, custom_domain_id, slug)
SELECT s.project_id, s.id, sqlc.narg('custom_domain_id')::uuid, @slug
FROM mcp_servers s
WHERE s.id = @id AND s.toolset_id = @id AND s.project_id = @project_id AND s.deleted IS FALSE;

-- name: SetRemoteSessionListFixture :exec
-- Test fixture for effective expiry and timestamp pagination.
UPDATE remote_sessions s
SET created_at = @created_at, last_used_at = sqlc.narg('last_used_at'),
    access_expires_at = sqlc.narg('access_expires_at'), refresh_expires_at = sqlc.narg('refresh_expires_at'),
    authorization_expires_at = sqlc.narg('authorization_expires_at'), refresh_token_encrypted = sqlc.narg('refresh_token_encrypted')
FROM remote_session_clients c
WHERE s.id = @id AND c.id = s.remote_session_client_id AND c.organization_id = @organization_id;

-- name: SetLegacySessionClientFixture :exec
-- Models a session written before client and issuer scope were checked together.
UPDATE user_sessions SET user_session_client_id = @user_session_client_id WHERE id = @id;

-- name: SetGatewaySessionListFixture :exec
-- Test fixture for endpoint, ordering, and expiry boundaries.
UPDATE user_sessions
SET resource = sqlc.narg('resource'), created_at = @created_at,
    last_used_at = sqlc.narg('last_used_at'), refresh_expires_at = @refresh_expires_at,
    deleted_at = sqlc.narg('deleted_at')
WHERE id = @id AND organization_id = @organization_id;

-- name: ClearOrganizationFeatureSettingFixture :execrows
-- Returns a feature setting to never configured, removing even the
-- soft-deleted row that records an explicit opt-in.
DELETE FROM organization_features WHERE organization_id = @organization_id AND feature_name = @feature_name;

-- name: SetAPIKeyCreatorFixture :exec
-- Test-only fixture: an agent key issued by another member of the organization.
UPDATE api_keys
SET created_by_user_id = @created_by_user_id
WHERE id = @id
  AND organization_id = @organization_id;

-- name: ExpirePrincipalGrantFixture :execrows
-- Test-only fixture: moves a temporary grant's deadline into the past so
-- tests can observe expiry without waiting for it.
UPDATE principal_grants
SET expires_at = clock_timestamp()
WHERE id = @id
  AND expires_at IS NOT NULL;

-- name: LapsePrincipalGrantFixture :exec
-- Test-only fixture: turns a grant into a temporary grant that has already
-- lapsed.
UPDATE principal_grants
SET expires_at = clock_timestamp() - INTERVAL '1 hour'
WHERE id = @id;

-- name: GetPrincipalGrantExpiresAtFixture :one
-- Test-only fixture: reads a grant row's deadline (NULL when permanent).
SELECT expires_at FROM principal_grants WHERE id = @id;

-- name: ExpireAPIKeyAtStatementFixture :exec
-- Test-only fixture: expires a key one second before the statement started.
UPDATE api_keys SET expires_at = statement_timestamp() - INTERVAL '1 second' WHERE id = @id AND organization_id = @organization_id;

-- name: ReorderInferenceTranscriptFixture :exec
-- Test-only fixture: assigns tied timestamps and ids in reverse transcript
-- order, which no writer produces.
UPDATE chat_messages SET created_at = '2026-01-01', id = CASE content WHEN 'EXAMPLE prompt' THEN 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid WHEN 'reply' THEN 'eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee'::uuid ELSE 'dddddddd-dddd-dddd-dddd-dddddddddddd'::uuid END WHERE chat_id = @chat_id AND project_id = @project_id;

-- name: CountPrincipalGrantsFixture :one
SELECT count(*) FROM principal_grants WHERE organization_id = @organization_id AND principal_urn = @principal_urn;

-- name: CountAgentCreationRowsFixture :one
-- Test-only fixture: every row an agent creation writes, for rollback checks.
SELECT
  (SELECT count(*) FROM agents a WHERE a.organization_id = @organization_id::text) AS agents,
  (SELECT count(*) FROM principal_grants g WHERE g.organization_id = @organization_id::text AND g.principal_urn LIKE 'agent:%') AS grants,
  (SELECT count(*) FROM audit_logs l WHERE l.organization_id = @organization_id::text) AS audits;

-- name: SetUserSessionIssuerTenancyFixture :exec
-- Test-only fixture: legacy nullable issuer tenancy.
UPDATE user_session_issuers SET project_id = @project_id, organization_id = @organization_id WHERE id = @id;

-- name: SetUserSessionTenancyFixture :exec
-- Test-only fixture: legacy nullable session tenancy.
UPDATE user_sessions SET project_id = @project_id, organization_id = @organization_id WHERE id = @id;

-- name: SetRemoteSessionClientProjectFixture :exec
-- Test-only fixture: moves the client behind a remote session to another project.
UPDATE remote_session_clients SET project_id = @project_id WHERE remote_session_clients.id = (SELECT rs.remote_session_client_id FROM remote_sessions rs WHERE rs.id = @remote_session_id::uuid);

-- name: GetUserSessionDeletedFixture :one
SELECT deleted FROM user_sessions WHERE id = @id;

-- name: GetRemoteSessionDeletedFixture :one
SELECT deleted FROM remote_sessions WHERE id = @id;

-- name: InsertOlderRemoteSessionTombstoneFixture :exec
-- Test-only fixture: an unrelated tombstone one second older than the source row.
INSERT INTO remote_sessions (subject_urn, user_session_issuer_id, remote_session_client_id, organization_id, access_token_encrypted, deleted_at)
SELECT src.subject_urn, src.user_session_issuer_id, src.remote_session_client_id,
  (SELECT org.id FROM remote_session_clients AS client
   LEFT JOIN projects AS project ON project.id = client.project_id
   JOIN organization_metadata AS org ON org.id = COALESCE(project.organization_id, client.organization_id)
   WHERE client.id = src.remote_session_client_id),
  'unrelated-old-access', src.deleted_at - interval '1 second'
FROM remote_sessions src WHERE src.id = @id::uuid;

-- name: SetRemoteSessionOrganizationFixture :exec
-- Test-only fixture: NULL reproduces a row written before remote_sessions had
-- an organization_id; any other value fakes a row that disagrees with its
-- client.
UPDATE remote_sessions SET organization_id = sqlc.narg('organization_id')::text WHERE id = @id;

-- name: GetRemoteSessionOrganizationFixture :one
-- Test-only fixture: reads a session's organization at any client scope,
-- soft-deleted or not.
SELECT organization_id, updated_at FROM remote_sessions WHERE id = @id;

-- name: RemoteSessionSharesUserSessionBoundaryFixture :one
SELECT (r.deleted_at = s.deleted_at)::boolean AS same_boundary
FROM remote_sessions r JOIN user_sessions s ON s.id = @user_session_id
WHERE r.id = @remote_session_id;

-- name: RemoteSessionHasLiveCredentialsFixture :one
SELECT (NOT deleted AND access_token_encrypted = @access_token_encrypted::text AND refresh_token_encrypted = @refresh_token_encrypted::text AND upstream_subject = @upstream_subject::text)::boolean AS preserved
FROM remote_sessions WHERE id = @id;

-- name: DeletedRemoteSessionIdentityClearedFixture :one
SELECT (upstream_subject IS NULL AND upstream_email IS NULL AND upstream_display_name IS NULL AND identity_source IS NULL AND enrichment IS NULL)::boolean AS identity_cleared
FROM remote_sessions WHERE id = @id AND deleted;

-- name: GetDeletedRemoteSessionCredentialsFixture :one
SELECT subject_urn, access_token_encrypted, refresh_token_encrypted FROM remote_sessions WHERE id = @id AND deleted;
-- name: SetAgentProjectFixture :exec
-- Moves an existing agent into a project so tests can bind it to a project
-- managed assistant without recreating the agent.
UPDATE agents
SET project_id = @project_id, updated_at = clock_timestamp()
WHERE organization_id = @organization_id AND id = @id AND deleted IS FALSE;

-- name: SetMdmDeviceOSNameFixture :exec
-- Sets the OS name an MDM reported for a device.
UPDATE mdm_devices
SET os_name = @os_name
WHERE organization_id = @organization_id
  AND external_id = @external_id;

-- name: SetDeviceAgentStateReportOSFixture :exec
-- Sets the OS a user's state reports carry, as their agent would report it.
UPDATE device_agent_state_reports
SET os = @os
WHERE organization_id = @organization_id
  AND email = @email;

-- name: InsertRetiredApprovalsServerFixture :exec
-- A project's approvals server as Speakeasy created it before the server was
-- retired. Such rows stay until a cleanup migration deletes them, and every
-- read path must treat them as gone.
INSERT INTO mcp_servers (id, project_id, name, slug, builtin_backend, visibility)
VALUES (@id, @project_id, 'Speakeasy Approvals', @slug, 'approvals', 'private');

-- name: GetRemoteMCPServerURLFixture :one
-- Reads a remote MCP server's name and upstream URL.
SELECT name, url FROM remote_mcp_servers WHERE id = @id AND deleted IS FALSE;

-- name: ListRemoteSessionTokensFixture :many
-- Reads the stored, encrypted tokens of a client's live remote sessions.
SELECT id, access_token_encrypted, refresh_token_encrypted::text AS refresh_token_encrypted, auto_refresh
FROM remote_sessions
WHERE remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
  AND (access_expires_at IS NULL OR access_expires_at > clock_timestamp())
ORDER BY id;

-- name: GetAuthClientHeaderFixture :one
-- Reads an auth client header's stored value and secrecy.
SELECT value, is_secret FROM mcp_auth_client_headers WHERE id = @id AND deleted IS FALSE;

-- name: GetRemoteMCPServerHeaderFixture :one
-- Reads a remote MCP server header's static value or forwarding source.
SELECT name, value, value_from_request_header, is_secret FROM remote_mcp_server_headers WHERE id = @id AND deleted IS FALSE;

-- name: GetEnvironmentEntryFixture :one
-- Reads one environment entry by environment and name.
SELECT value, is_secret FROM environment_entries WHERE environment_id = @environment_id AND name = @name;

-- name: GetLocalEMAWiringFixture :one
-- Reads what the local seed points the Enterprise Sign-In (ID-JAG) Server's
-- binding at: its resource, the inbound session issuer's trusted identity
-- provider and client, and the authorization server and its client.
SELECT b.resource,
       idp.issuer AS identity_provider,
       idp_client.client_id AS identity_provider_client_id,
       idp_client.client_secret_encrypted AS identity_provider_client_secret,
       vendor.issuer AS authorization_server,
       vendor.token_endpoint AS authorization_server_token_endpoint,
       vendor_client.client_id AS authorization_server_client_id
FROM remote_session_ema_bindings b
JOIN user_session_issuers usi ON usi.id = b.user_session_issuer_id
JOIN remote_session_issuers idp ON idp.id = usi.trusted_remote_session_issuer_id
JOIN remote_session_clients idp_client ON idp_client.id = usi.trusted_remote_session_client_id
JOIN remote_session_issuers vendor ON vendor.id = b.remote_session_issuer_id
JOIN remote_session_clients vendor_client ON vendor_client.id = b.remote_session_client_id
WHERE b.id = @id;

-- name: GetLocalEMATypedAuthClientResourceFixture :one
-- Reads the resource of the typed auth client the local seed records for the
-- Enterprise Sign-In (ID-JAG) Server's client.
SELECT resource FROM mcp_auth_client_emas
WHERE remote_session_client_id = @remote_session_client_id
  AND organization_id = @organization_id AND deleted IS FALSE;

-- name: SetCustomDomainHealthWithoutDNSObservation :exec
-- Models a worker that does not write the independent DNS observation columns.
UPDATE custom_domains
SET health_status = 'unhealthy', health_issue = 'check_failed', health_checked_at = @checked_at
WHERE id = @id AND organization_id = @organization_id AND deleted IS FALSE;

-- name: SetChatMemorySweepFixture :exec
-- Test-only fixture: backdates a chat and, when given, its summary and
-- memory-exclusion timestamps so the team memory sweep sees it as idle,
-- excluded or stale.
UPDATE chats
SET updated_at = @updated_at,
    summary_generated_at = COALESCE(sqlc.narg(summary_generated_at), summary_generated_at),
    memory_excluded_at = COALESCE(sqlc.narg(memory_excluded_at), memory_excluded_at)
WHERE id = @id;

-- name: SetChatMessagesCreatedAtFixture :exec
-- Test-only fixture: backdates every message in a chat so the team memory
-- sweep reads the chat's last activity as created_at.
UPDATE chat_messages SET created_at = @created_at WHERE chat_id = @chat_id;

-- name: LapseNetworkIngressCertificateLease :exec
-- Ages a connection's certificate issuance lease past any lease duration, as
-- if its holder died or stalled.
UPDATE network_ingress_certificate_states
SET updated_at = updated_at - interval '1 hour'
WHERE network_ingress_id = @network_ingress_id
  AND state_key = 'issuance-lease';
-- name: CreateFunctionsAccessFixture :one
-- Test-only fixture: stores a function runner key as given, unfenced, for
-- tests that need a deployment's function to have credentials.
-- organization_id is the project's organization, or NULL when it has no
-- metadata row. Production code writes runner keys through package
-- runnerkeys.
INSERT INTO functions_access (
    project_id
  , organization_id
  , deployment_id
  , function_id
  , encryption_key
  , bearer_format
) VALUES (
    @project_id
  , (
      SELECT p.organization_id
      FROM projects AS p
      JOIN organization_metadata AS om ON om.id = p.organization_id
      WHERE p.id = @project_id
    )
  , @deployment_id
  , @function_id
  , @encryption_key
  , @bearer_format
)
RETURNING id;

-- name: ClearFunctionsAccessOrganizationFixture :exec
-- Test-only fixture: reproduces a function runner key written before
-- functions_access had an organization_id.
UPDATE functions_access SET organization_id = NULL WHERE id = @id;

-- name: SoftDeleteFunctionsAccessFixture :exec
-- Test-only fixture: soft-deletes a function runner key.
UPDATE functions_access SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: GetFunctionsAccessRowFixture :one
-- Test-only fixture: reads a function runner key row as stored.
SELECT * FROM functions_access WHERE id = @id;

-- name: GetFunctionsAccessOrganizationFixture :one
-- Test-only fixture: reads a function runner key's organization, soft-deleted
-- or not.
SELECT organization_id, updated_at FROM functions_access WHERE id = @id;

-- name: SetAPIKeyActivityFixture :exec
-- Backdates a key's creation and last use so the plugin key reaper sees it as
-- old or recently used.
UPDATE api_keys
SET created_at = @created_at
  , last_accessed_at = sqlc.narg(last_accessed_at)
WHERE id = @id;

-- name: EditProductFixture :exec
UPDATE ai_products
SET display_name = @display_name, deleted_at = sqlc.narg('deleted_at')
WHERE id = @id;

-- Appends a NULL to every array column, which the schema allows.
-- name: AddNullArrayElementsToProductFixture :exec
UPDATE ai_products
SET bundle_ids = array_append(bundle_ids, NULL),
  binaries = array_append(binaries, NULL),
  config_dirs = array_append(config_dirs, NULL),
  process_names = array_append(process_names, NULL),
  client_info_names = array_append(client_info_names, NULL)
WHERE id = @id;

-- Stores binaries as a nested array, which the schema allows.
-- name: NestProductBinariesFixture :exec
UPDATE ai_products
SET binaries = ARRAY[ARRAY['nested-a', 'nested-b']]
WHERE id = @id;

-- Inserts even where a soft-deleted row holds the URL, unlike the seed.
-- name: InsertDocumentFixture :exec
INSERT INTO ai_product_cimd_documents (id, ai_product_id, url, display_name, enabled, is_pattern)
VALUES (@id, @ai_product_id, @url, @display_name, @enabled, @is_pattern);

-- name: EditDocumentFixture :exec
UPDATE ai_product_cimd_documents
SET url = @url, display_name = @display_name, enabled = @enabled,
    deleted_at = sqlc.narg('deleted_at')
WHERE id = @id;

-- Records a document check result and staff authorship, which no seed writes.
-- name: SetDocumentCheckFixture :exec
UPDATE ai_product_cimd_documents
SET verified_at = sqlc.narg('verified_at'),
    verification_error = sqlc.narg('verification_error'),
    created_by = sqlc.narg('created_by'),
    updated_by = sqlc.narg('updated_by')
WHERE id = @id;

-- name: SetOrganizationServingStateFixture :exec
-- Sets the two flags that decide whether an organization's MCP servers are
-- served at all.
UPDATE organization_metadata
SET whitelisted = @whitelisted,
    disabled_at = CASE WHEN @disabled::boolean THEN clock_timestamp() ELSE NULL END
WHERE id = @id;

-- name: ListCimdClientCandidatesFixture :many
SELECT * FROM cimd_client_candidates ORDER BY url;

-- name: ListCimdClientCandidateSightingsFixture :many
SELECT s.*, c.url
FROM cimd_client_candidate_sightings AS s
JOIN cimd_client_candidates AS c ON c.id = s.candidate_id
ORDER BY c.url, s.user_session_issuer_id;

-- name: SetCimdClientCandidateStatusFixture :exec
UPDATE cimd_client_candidates SET status = @status WHERE url = @url;

-- name: InsertCimdClientCandidateFixture :exec
INSERT INTO cimd_client_candidates (url) VALUES (@url);

-- name: SoftDeleteUserSessionIssuerFixture :exec
-- Soft-deletes an issuer of any tier by id.
UPDATE user_session_issuers SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: SetCimdClientCandidateReviewedAtFixture :exec
UPDATE cimd_client_candidates SET reviewed_at = @reviewed_at WHERE url = @url;

-- name: SetUserSessionClientCIMDFetchedAtFixture :exec
UPDATE user_session_clients SET client_id_metadata_fetched_at = @fetched_at WHERE id = @id;

-- name: InsertUserSessionForClientFixture :one
INSERT INTO user_sessions (project_id, organization_id, user_session_issuer_id, user_session_client_id, subject_urn, jti, refresh_expires_at, expires_at, credential_id, created_at, deleted_at)
SELECT
  iss.project_id, iss.organization_id, iss.id, cl.id, 'user:fixture', gen_random_uuid()::text,
  COALESCE(sqlc.narg('refresh_expires_at')::timestamptz, clock_timestamp() + interval '1 day'),
  COALESCE(sqlc.narg('expires_at')::timestamptz, clock_timestamp() + interval '1 hour'),
  sqlc.narg('credential_id')::uuid,
  COALESCE(sqlc.narg('created_at')::timestamptz, clock_timestamp()),
  sqlc.narg('deleted_at')::timestamptz
FROM user_session_clients AS cl
JOIN user_session_issuers AS iss ON iss.id = cl.user_session_issuer_id
WHERE cl.id = @user_session_client_id
RETURNING id;

-- name: InstallLegacyPackageFixture :exec
-- Writes the rows the retired packages feature left behind: a package owned by
-- publisher_project_id, a public 1.0.0 version that points at
-- publisher_deployment_id, and an install of that version on
-- consumer_deployment_id. deleted soft-deletes the package row. Nothing in the
-- product reads these rows any more; tests use them to prove that.
WITH package AS (
  INSERT INTO packages (name, organization_id, project_id, deleted_at)
  VALUES (
    @name, @organization_id, @publisher_project_id,
    CASE WHEN @deleted::boolean THEN clock_timestamp() END
  )
  RETURNING id
),
version AS (
  INSERT INTO package_versions (package_id, deployment_id, visibility, major, minor, patch)
  SELECT package.id, @publisher_deployment_id, 'public', 1, 0, 0
  FROM package
  RETURNING id, package_id
)
INSERT INTO deployments_packages (deployment_id, package_id, version_id)
SELECT @consumer_deployment_id, version.package_id, version.id
FROM version;

-- name: CountLegacyPackageInstallsFixture :one
-- Counts the package installs recorded on one deployment.
SELECT COUNT(*)
FROM deployments_packages
WHERE deployment_id = @deployment_id;

-- name: InsertHTTPToolDefinitionFixture :exec
-- A minimal GET tool with an empty object schema.
INSERT INTO http_tool_definitions (
  tool_urn, project_id, deployment_id, name, summary, description,
  server_env_var, http_method, path, schema_version, schema
) VALUES (
  @tool_urn, @project_id, @deployment_id, @name, @name, @name,
  'FIXTURE_SERVER_URL', 'GET', '/' || @name, '3.0.0', '{"type":"object"}'::jsonb
);

-- name: InsertDeploymentWithStatusFixture :exec
-- Test-only fixture: creates a deployment whose only status row is @status,
-- such as a failed deployment that never completed.
WITH created AS (
  INSERT INTO deployments (id, user_id, project_id, organization_id, idempotency_key)
  VALUES (@id, @user_id, @project_id, @organization_id, @idempotency_key)
  RETURNING id
)
INSERT INTO deployment_statuses (deployment_id, status)
SELECT id, @status FROM created;

-- name: SoftDeleteFunctionToolDefinitionFixture :exec
UPDATE function_tool_definitions
SET deleted_at = clock_timestamp()
WHERE project_id = @project_id
  AND deployment_id = @deployment_id
  AND tool_urn = @tool_urn;

-- name: SetHTTPToolDefinitionHintsFixture :exec
UPDATE http_tool_definitions
SET read_only_hint = sqlc.narg(read_only_hint),
    destructive_hint = sqlc.narg(destructive_hint),
    idempotent_hint = sqlc.narg(idempotent_hint),
    open_world_hint = sqlc.narg(open_world_hint)
WHERE deployment_id = @deployment_id
  AND tool_urn = @tool_urn;

-- name: SetHTTPToolDefinitionSchemaFixture :execrows
UPDATE http_tool_definitions
SET schema = @schema
WHERE deployment_id = @deployment_id;

-- name: SetFunctionToolDefinitionHintsFixture :exec
UPDATE function_tool_definitions
SET read_only_hint = sqlc.narg(read_only_hint),
    destructive_hint = sqlc.narg(destructive_hint),
    idempotent_hint = sqlc.narg(idempotent_hint),
    open_world_hint = sqlc.narg(open_world_hint)
WHERE deployment_id = @deployment_id
  AND tool_urn = @tool_urn;

-- name: SetAIIntegrationPlatformKeyFixture :exec
-- Leaves a config row as a key saved under the platform key alone sits:
-- a platform-key copy and no organization-key copy.
-- orgencryption:unfenced test fixture.
UPDATE ai_integration_configs
SET api_key_encrypted = @api_key_encrypted,
    api_key_org_encrypted = NULL
WHERE id = @id;

-- name: GetAIIntegrationKeyCopiesFixture :one
SELECT api_key_encrypted, api_key_org_encrypted
FROM ai_integration_configs
WHERE id = @id;

-- name: ListAIIntegrationSyncsFixture :many
-- Reads every sync row of a config, deleted or not.
SELECT *
FROM ai_integration_syncs
WHERE ai_integration_config_id = @ai_integration_config_id
ORDER BY schedule;

-- name: SetUserSessionClientProjectFixture :exec
-- Test fixture: build legacy placements that normal registration cannot create.
UPDATE user_session_clients
SET project_id = @project_id::uuid
WHERE id = @id::uuid;

-- name: LockAgentsTableFixture :exec
-- Blocks every read of agents until the caller's transaction ends, so a test
-- can change other state while a request waits on an agent lookup.
LOCK TABLE agents IN ACCESS EXCLUSIVE MODE;

-- name: LockNetworkIngressesTableFixture :exec
-- Blocks every read of network_ingresses until the caller's transaction ends,
-- so a test can change other state while a request waits on a live private
-- ingress authority lookup.
LOCK TABLE network_ingresses IN ACCESS EXCLUSIVE MODE;

-- name: SetOrganizationAccountTypeFixture :exec
-- Test-only fixture: puts an existing organization on the given plan.
UPDATE organization_metadata
SET gram_account_type = @gram_account_type,
    updated_at = clock_timestamp()
WHERE id = @organization_id;

-- name: LockOrganizationMetadataTableFixture :exec
-- Blocks every read of organization_metadata until the caller's transaction
-- ends, so a test can fail a request while it waits on an organization lookup.
LOCK TABLE organization_metadata IN ACCESS EXCLUSIVE MODE;

-- name: SetRemoteSessionClientLimitsFixture :exec
-- Test-only fixture: writes a Client's connection limits as stored values,
-- zero and negative included. The management API refuses those values and
-- its update query reads 0 as "remove the limit", so tests that need an
-- anomalous stored row have no other way to reach it.
UPDATE remote_session_clients
SET session_inactivity_timeout_seconds = sqlc.narg('session_inactivity_timeout_seconds'),
    session_maximum_duration_seconds = sqlc.narg('session_maximum_duration_seconds')
WHERE id = @id AND deleted IS FALSE;

-- name: InsertUserSessionWithResourceFixture :one
-- A live session of the issuer for subject_urn, bound to resource when it is
-- set, as a shared authorization server records it. refresh_token_hash is
-- NULL for a session issued without a refresh token.
INSERT INTO user_sessions (project_id, organization_id, user_session_issuer_id, subject_urn, jti, refresh_expires_at, expires_at, resource, refresh_token_hash)
SELECT
  iss.project_id, iss.organization_id, iss.id, @subject_urn::text, gen_random_uuid()::text,
  clock_timestamp() + interval '1 day', clock_timestamp() + interval '1 hour',
  sqlc.narg('resource')::text, sqlc.narg('refresh_token_hash')::text
FROM user_session_issuers AS iss
WHERE iss.id = @user_session_issuer_id
RETURNING id;


-- name: SetUserSessionClientIssuedAtFixture :exec
-- Backdates an inbound session client's registration, and soft-deletes it when
-- deleted_at is set.
UPDATE user_session_clients
SET client_id_issued_at = @issued_at, deleted_at = sqlc.narg('deleted_at')::timestamptz
WHERE id = @id;

-- name: SetUserSessionLastUsedAtFixture :exec
-- Records an inbound session's last use at an exact time.
UPDATE user_sessions SET last_used_at = @last_used_at WHERE id = @id;
