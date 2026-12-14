package mcpservers_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/metamcp/visibility"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	"github.com/speakeasy-api/gram/server/internal/risk/policylifecycle"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestDeleteMcpServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	projectIssuerID := createProjectIssuer(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID)

	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		Name:                "test mcp server",
		EnvironmentID:       nil,
		UserSessionIssuerID: &projectIssuerID,
		RemoteMcpServerID:   &serverID,
		ToolsetID:           nil,
		Visibility:          types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	require.NotNil(t, created.UserSessionIssuerID)
	issuerID := uuid.MustParse(*created.UserSessionIssuerID)

	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerDelete)
	require.NoError(t, err)
	beforeIssuerCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionIssuerDelete)
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               created.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerDelete)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
	afterIssuerCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionIssuerDelete)
	require.NoError(t, err)
	require.Equal(t, beforeIssuerCount+1, afterIssuerCount)

	_, err = usersessionsrepo.New(ti.conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{
		ID:        issuerID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Confirm subsequent get returns not-found.
	_, err = ti.service.GetMcpServer(ctx, &gen.GetMcpServerPayload{
		ID:               &created.ID,
		Slug:             nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestDeleteMcpServer_CleansUpRiskPolicies(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	firstBackendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	first, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "policy owner",
		RemoteMcpServerID: &firstBackendID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	firstID := uuid.MustParse(first.ID)

	secondBackendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	second, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "remaining policy target",
		RemoteMcpServerID: &secondBackendID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	secondID := uuid.MustParse(second.ID)

	lifecyclePolicy := seedMCPScopedRiskPolicy(t, ctx, ti, "lifecycle policy", []uuid.UUID{firstID})
	multiServerPolicy := seedMCPScopedRiskPolicy(t, ctx, ti, "shared policy", []uuid.UUID{firstID, secondID})
	repeatedPolicy := seedMCPScopedRiskPolicy(t, ctx, ti, "repeated policy", []uuid.UUID{firstID, firstID})
	allServersPolicy := seedRiskPolicyWithRawMCPScope(t, ctx, ti, "all servers policy",
		[]byte(`{"all_servers": true, "servers": [{"mcp_server_id": "`+first.ID+`", "tools": ["search"]}]}`))
	nullAllServersPolicy := seedRiskPolicyWithRawMCPScope(t, ctx, ti, "null all servers policy",
		[]byte(`{"all_servers": null, "servers": [{"mcp_server_id": "`+first.ID+`"}]}`))
	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyDelete)
	require.NoError(t, err)
	beforeUpdates, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyUpdate)
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{ID: first.ID})
	require.NoError(t, err)

	queries := riskrepo.New(ti.conn)
	_, err = queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        lifecyclePolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	name, err := queries.GetRiskPolicyNameIncludingDeleted(ctx, riskrepo.GetRiskPolicyNameIncludingDeletedParams{
		ID:        lifecyclePolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, lifecyclePolicy.Name, name)

	shared, err := queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        multiServerPolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err, "a policy with another live target must survive")
	require.JSONEq(t, `{"servers": [{"mcp_server_id": "`+second.ID+`"}]}`, string(shared.McpScope), "the deleted server must leave the surviving scope")
	requirePrunedPolicy(t, ctx, ti, multiServerPolicy, shared, first.ID)
	sharedScope := policycore.Project(shared, nil).MCPScope
	owned, err := queries.ListRiskPolicyMCPScopeServerIDs(ctx, riskrepo.ListRiskPolicyMCPScopeServerIDsParams{
		ProjectID:    *authCtx.ProjectID,
		McpServerIds: []uuid.UUID{secondID},
	})
	require.NoError(t, err)
	require.NoError(t, policycore.ValidateMCPScopeOwnership(sharedScope, owned, nil), "the surviving policy must still pass the save-time ownership check")

	_, err = queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        repeatedPolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a scope naming only the deleted server targets nothing")

	everyServer, err := queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        allServersPolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err, "an all-servers policy survives losing its listed server")
	require.JSONEq(t, `{"all_servers": true, "servers": []}`, string(everyServer.McpScope))
	requirePrunedPolicy(t, ctx, ti, allServersPolicy, everyServer, first.ID)

	_, err = queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        nullAllServersPolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a null all_servers reads as false, so the emptied scope would apply everywhere and the policy goes")

	afterDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+3, afterDeletes)
	afterUpdates, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyUpdate)
	require.NoError(t, err)
	require.Equal(t, beforeUpdates+2, afterUpdates)
}

func TestRiskPolicyLifecycleRepair_SoftDeletesExistingOrphans(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	server, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "legacy policy owner",
		RemoteMcpServerID: &backendID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	serverID := uuid.MustParse(server.ID)
	policy := seedMCPScopedRiskPolicy(t, ctx, ti, "legacy orphan", []uuid.UUID{serverID})
	platformPolicy := seedMCPScopedRiskPolicy(t, ctx, ti, "platform policy", []uuid.UUID{
		platformtools.PlatformToolsetID(platformtools.PlatformMCPReadToolsetSlug),
	})

	_, err = mcpserversrepo.New(ti.conn).DeleteMCPServer(ctx, mcpserversrepo.DeleteMCPServerParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)

	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyDelete)
	require.NoError(t, err)
	cleaner := policylifecycle.NewCleaner(testenv.NewTracerProvider(t), audit.NewLogger())
	deleted, err := cleaner.RepairOrphans(ctx, ti.conn)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{policy.ID}, deleted)

	_, err = riskrepo.New(ti.conn).GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        policy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = riskrepo.New(ti.conn).GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        platformPolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err, "a platform toolset policy has no server row but is not orphaned")
	afterDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRiskPolicyDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+1, afterDeletes)
	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionRiskPolicyDelete)
	require.NoError(t, err)
	require.Equal(t, policylifecycle.OrphanRepairActorDisplayName, record.ActorDisplay)

	deleted, err = cleaner.RepairOrphans(ctx, ti.conn)
	require.NoError(t, err)
	require.Empty(t, deleted, "the repair must be idempotent")
}

func TestRiskPolicyLifecycleCleanup_ToleratesMalformedMCPScope(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	owner, _ := createDisabledRemoteServer(t, ctx, ti, *authCtx.ProjectID, "policy owner")
	live, _ := createDisabledRemoteServer(t, ctx, ti, *authCtx.ProjectID, "live policy target")

	lifecyclePolicy := seedMCPScopedRiskPolicy(t, ctx, ti, "lifecycle policy", []uuid.UUID{uuid.MustParse(owner.ID)})
	nullServersPolicy := seedRiskPolicyWithRawMCPScope(t, ctx, ti, "null servers", []byte(`{"servers": null}`))
	nonBooleanAllServersPolicy := seedRiskPolicyWithRawMCPScope(t, ctx, ti, "non-boolean all servers",
		[]byte(`{"all_servers": "not-a-boolean", "servers": [{"mcp_server_id": "`+live.ID+`"}]}`))
	stringAllServersPolicy := seedRiskPolicyWithRawMCPScope(t, ctx, ti, "string all servers",
		[]byte(`{"all_servers": "true", "servers": [{"mcp_server_id": "`+owner.ID+`"}]}`))

	err := ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{ID: owner.ID})
	require.NoError(t, err)

	deleted, err := policylifecycle.NewCleaner(testenv.NewTracerProvider(t), audit.NewLogger()).RepairOrphans(ctx, ti.conn)
	require.NoError(t, err)
	require.Empty(t, deleted)

	queries := riskrepo.New(ti.conn)
	_, err = queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        lifecyclePolicy.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	for _, policy := range []riskrepo.RiskPolicy{nullServersPolicy, nonBooleanAllServersPolicy, stringAllServersPolicy} {
		_, err = queries.GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
			ID:        policy.ID,
			ProjectID: *authCtx.ProjectID,
		})
		require.NoError(t, err, "policy %q must survive", policy.Name)
	}
}

func TestDeleteMcpServer_DetachesFromPlugins(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              "detach test server",
		EnvironmentID:     nil,
		RemoteMcpServerID: &backendID,
		ToolsetID:         nil,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	attached, err := plugins.AttachToDefaultPlugin(ctx, tx, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: uuid.MustParse(created.ID), Valid: true},
		DisplayName:    "detach test server",
	})
	require.NoError(t, err)
	require.NotNil(t, attached)
	require.NoError(t, tx.Commit(ctx))

	beforeRemoveCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerRemove)
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               created.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	servers, err := pluginsrepo.New(ti.conn).ListPluginServers(ctx, attached.PluginID)
	require.NoError(t, err)
	require.Empty(t, servers, "deleting the mcp server must soft-delete its plugin attachments")

	afterRemoveCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerRemove)
	require.NoError(t, err)
	require.Equal(t, beforeRemoveCount+1, afterRemoveCount)

	// The display name is free again: a replacement server with the same name
	// attaches under the original, un-suffixed name — the scenario where a
	// stale attachment from a deleted server blocked enabling its successor.
	replacementBackendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	replacement, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              "detach test server",
		EnvironmentID:     nil,
		RemoteMcpServerID: &replacementBackendID,
		ToolsetID:         nil,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)

	tx2 := testenv.BeginTx(t, ctx, ti.conn)
	reattached, err := plugins.AttachToDefaultPlugin(ctx, tx2, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: uuid.MustParse(replacement.ID), Valid: true},
		DisplayName:    "detach test server",
	})
	require.NoError(t, err)
	require.NotNil(t, reattached)
	require.NoError(t, tx2.Commit(ctx))
	require.Equal(t, "detach test server", reattached.Server.DisplayName)
}

func TestDeleteMcpServer_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

	createServer := func(name string) string {
		backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
		server, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
			Name: name, RemoteMcpServerID: &backendID, Visibility: types.McpServerVisibility("disabled"),
		})
		require.NoError(t, err)
		return server.ID
	}
	attachedID := createServer("Attached server")
	unattachedID := createServer("Unattached server")
	tx := testenv.BeginTx(t, ctx, ti.conn)
	attached, err := plugins.AttachToDefaultPlugin(ctx, tx, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID, ProjectID: *authCtx.ProjectID,
		McpServerID: uuid.NullUUID{UUID: uuid.MustParse(attachedID), Valid: true}, DisplayName: "Attached server",
	})
	require.NoError(t, err)
	require.NotNil(t, attached)
	require.NoError(t, tx.Commit(ctx))

	q := pluginsrepo.New(ti.conn)
	_, err = q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *authCtx.ProjectID, OrganizationID: pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true},
		InstallationID: 1, RepoOwner: "owners", RepoName: "marketplace",
	})
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(supportCtx, &gen.DeleteMcpServerPayload{ID: attachedID})
	var refusal *oops.ShareableError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	live, err := q.ListPluginServers(ctx, attached.PluginID)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.NoError(t, ti.service.DeleteMcpServer(supportCtx, &gen.DeleteMcpServerPayload{ID: unattachedID}))

	// Disconnecting permits the same deletion, and proves the prior refusal
	// also rolled back the server tombstone.
	require.NoError(t, q.DeleteGitHubConnection(ctx, *authCtx.ProjectID))
	require.NoError(t, ti.service.DeleteMcpServer(supportCtx, &gen.DeleteMcpServerPayload{ID: attachedID}))
	live, err = q.ListPluginServers(ctx, attached.PluginID)
	require.NoError(t, err)
	require.Empty(t, live)
}

func TestDeleteMcpServer_NotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	err := ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestDeleteMcpServer_PreservesIssuerWithAnotherActiveOwner(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	firstBackendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	projectIssuerID := createProjectIssuer(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	first, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		Name:                "first shared issuer server",
		EnvironmentID:       nil,
		UserSessionIssuerID: &projectIssuerID,
		RemoteMcpServerID:   &firstBackendID,
		ToolsetID:           nil,
		Visibility:          types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	require.NotNil(t, first.UserSessionIssuerID)
	sharedIssuerID := uuid.MustParse(*first.UserSessionIssuerID)

	secondBackendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	second, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              "second shared issuer server",
		EnvironmentID:     nil,
		RemoteMcpServerID: &secondBackendID,
		ToolsetID:         nil,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)

	serverRepo := mcpserversrepo.New(ti.conn)
	secondRow, err := serverRepo.GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
		ID:        uuid.MustParse(second.ID),
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)

	_, err = serverRepo.UpdateMCPServer(ctx, mcpserversrepo.UpdateMCPServerParams{
		Name:                  secondRow.Name,
		Slug:                  secondRow.Slug,
		EnvironmentID:         secondRow.EnvironmentID,
		UserSessionIssuerID:   uuid.NullUUID{UUID: sharedIssuerID, Valid: true},
		RemoteMcpServerID:     secondRow.RemoteMcpServerID,
		TunneledMcpServerID:   secondRow.TunneledMcpServerID,
		ToolsetID:             secondRow.ToolsetID,
		ToolVariationsGroupID: secondRow.ToolVariationsGroupID,
		Visibility:            secondRow.Visibility,
		ID:                    secondRow.ID,
		ProjectID:             secondRow.ProjectID,
	})
	require.NoError(t, err)

	beforeIssuerCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionIssuerDelete)
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               first.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	_, err = usersessionsrepo.New(ti.conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{
		ID:        sharedIssuerID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)

	afterIssuerCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionIssuerDelete)
	require.NoError(t, err)
	require.Equal(t, beforeIssuerCount, afterIssuerCount)
}

func TestDeleteMcpServer_CascadesSoftDeleteToSlugs(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// Create a frontend and two slugs that both point at it.
	serverID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	frontend, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              "test mcp server",
		EnvironmentID:     nil,
		RemoteMcpServerID: &serverID,
		ToolsetID:         nil,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)

	frontendUUID := uuid.MustParse(frontend.ID)
	slugRepo := mcpendpointsrepo.New(ti.conn)
	for _, v := range []string{"-one", "-two"} {
		_, err := slugRepo.CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
			ProjectID:      *authCtx.ProjectID,
			CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			McpServerID:    uuid.NullUUID{UUID: frontendUUID, Valid: true},
			Slug:           authCtx.OrganizationSlug + v,
		})
		require.NoError(t, err)
	}

	beforeSlugDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)

	// Delete the frontend.
	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               frontend.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// Both child slugs must now be absent from the active set.
	remaining, err := slugRepo.ListMCPEndpointsByProject(ctx, *authCtx.ProjectID)
	require.NoError(t, err)
	for _, s := range remaining {
		require.NotEqual(t, frontendUUID, s.McpServerID.UUID, "slug pointing at deleted frontend should have been soft-deleted")
	}

	// The cascade must produce one mcp-endpoint:delete audit event per child slug.
	afterSlugDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.Equal(t, beforeSlugDeletes+2, afterSlugDeletes)
}

func TestDeleteMcpServer_RBACForbidden(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	fixture := createRemoteServerFixture(t, ctx, ti, "rbac forbidden delete")

	denied := withExactAuthzGrants(t, ctx, ti.conn)

	err := ti.service.DeleteMcpServer(denied, &gen.DeleteMcpServerPayload{
		ID:               fixture.server.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestDeleteMcpServer_SoftDeletesMetaMcpMemberships(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              "meta member server",
		EnvironmentID:     nil,
		RemoteMcpServerID: &remoteID,
		ToolsetID:         nil,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	serverUUID := uuid.MustParse(created.ID)

	meta, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(ctx, metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ProjectID:           *authCtx.ProjectID,
		Name:                "membership holder",
		UserSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:          visibility.Private,
	})
	require.NoError(t, err)

	membership, err := metamcprepo.New(ti.conn).CreateMetaMCPMember(ctx, metamcprepo.CreateMetaMCPMemberParams{
		ProjectID:       *authCtx.ProjectID,
		MetaMcpServerID: meta.ID,
		McpServerID:     serverUUID,
		SortOrder:       0,
	})
	require.NoError(t, err)

	removeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMetaMcpServerRemoveMember)
	require.NoError(t, err)

	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{
		ID:               created.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// The live-filtered membership lookup must no longer see the row.
	_, err = metamcprepo.New(ti.conn).GetMetaMCPMember(ctx, metamcprepo.GetMetaMCPMemberParams{
		ID:        membership.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// The meta MCP server itself must survive its member's deletion.
	_, err = metamcprepo.New(ti.conn).GetMetaMCPServer(ctx, metamcprepo.GetMetaMCPServerParams{
		ID:             meta.ID,
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
	})
	require.NoError(t, err)

	removeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMetaMcpServerRemoveMember)
	require.NoError(t, err)
	require.Equal(t, removeBefore+1, removeAfter)
}

func TestDeleteMcpServer_DetachesFromAssistants(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ar := assistantsrepo.New(ti.conn)
	assistant, err := ar.CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
		Name: "attachment test assistant", Model: "test-model", Status: "active", MaxConcurrency: 1,
	})
	require.NoError(t, err)
	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Other project", Slug: "other-project", OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	otherAssistant, err := ar.CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID: otherProject.ID, OrganizationID: authCtx.ActiveOrganizationID,
		Name: "other assistant", Model: "test-model", Status: "active", MaxConcurrency: 1,
	})
	require.NoError(t, err)
	otherBackendID := seedRemoteMcpServer(t, ctx, ti.conn, otherProject.ID)
	otherTarget, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: otherProject.ID,
		Name: pgtype.Text{String: "Other server", Valid: true}, Slug: pgtype.Text{String: "other-server", Valid: true},
		RemoteMcpServerID: uuid.NullUUID{UUID: otherBackendID, Valid: true}, Visibility: "private",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID: otherProject.ID, McpServerID: uuid.NullUUID{UUID: otherTarget.ID, Valid: true}, Slug: "other-server-endpoint",
	})
	require.NoError(t, err)
	_, err = ar.AddAssistantMcpServers(ctx, []assistantsrepo.AddAssistantMcpServersParams{{
		AssistantID: otherAssistant.ID, McpServerID: otherTarget.ID, ProjectID: otherProject.ID,
	}})
	require.NoError(t, err)
	otherBefore, err := ar.LoadAssistantMcpServers(ctx, assistantsrepo.LoadAssistantMcpServersParams{
		AssistantIds: []uuid.UUID{otherAssistant.ID}, ProjectID: otherProject.ID,
	})
	require.NoError(t, err)
	require.Len(t, otherBefore, 1)
	var ids []string
	var deleteID string
	for i, name := range []string{"deleted target", "retained target"} {
		backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
		created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{Name: name, RemoteMcpServerID: &backendID, Visibility: types.McpServerVisibility("private")})
		require.NoError(t, err)
		_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
			ProjectID: *authCtx.ProjectID, McpServerID: uuid.NullUUID{UUID: uuid.MustParse(created.ID), Valid: true}, Slug: "endpoint-" + created.ID,
		})
		require.NoError(t, err)
		ids = append(ids, created.ID)
		if i == 0 {
			deleteID = created.ID
		}
		_, err = ar.AddAssistantMcpServers(ctx, []assistantsrepo.AddAssistantMcpServersParams{{
			AssistantID: assistant.ID, McpServerID: uuid.MustParse(created.ID), ProjectID: *authCtx.ProjectID,
		}})
		require.NoError(t, err)
	}
	err = mcpserversrepo.New(ti.conn).DeleteAssistantMCPServersByMCPServer(ctx, mcpserversrepo.DeleteAssistantMCPServersByMCPServerParams{
		McpServerID: uuid.MustParse(ids[0]), ProjectID: otherProject.ID,
	})
	require.NoError(t, err)
	before, err := ar.LoadAssistantMcpServers(ctx, assistantsrepo.LoadAssistantMcpServersParams{
		AssistantIds: []uuid.UUID{assistant.ID}, ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Len(t, before, 2, "a different project cannot detach these attachments")
	err = ti.service.DeleteMcpServer(ctx, &gen.DeleteMcpServerPayload{ID: deleteID})
	require.NoError(t, err)
	counts, err := testrepo.New(ti.conn).CountAssistantAttachments(ctx, testrepo.CountAssistantAttachmentsParams{
		ProjectID: *authCtx.ProjectID, AssistantID: assistant.ID,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, counts, "deleted target must be physically detached")
	remaining, err := ar.LoadAssistantMcpServers(ctx, assistantsrepo.LoadAssistantMcpServersParams{
		AssistantIds: []uuid.UUID{assistant.ID}, ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	require.Equal(t, uuid.MustParse(ids[1]), remaining[0].McpServerID, "unrelated target must remain")
	otherAfter, err := ar.LoadAssistantMcpServers(ctx, assistantsrepo.LoadAssistantMcpServersParams{
		AssistantIds: []uuid.UUID{otherAssistant.ID}, ProjectID: otherProject.ID,
	})
	require.NoError(t, err)
	require.Equal(t, otherBefore, otherAfter, "another project's independent attachments must survive deletion")

	core := assistants.NewServiceCore(testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, nil, nil, nil, nil, nil, nil, nil, nil, audit.NewLogger(), nil, nil)
	reloaded, err := core.GetAssistant(ctx, *authCtx.ProjectID, assistant.ID)
	require.NoError(t, err)
	require.Len(t, reloaded.MCPServers, 1)
	name := "updated assistant"
	updated, err := core.UpdateAssistant(ctx, *authCtx.ProjectID, reloaded.ID, &name, nil, nil, nil, []*types.AssistantMCPServerRef{{McpServerSlug: reloaded.MCPServers[0].ServerSlug.String}}, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, name, updated.Name)
}

// requirePrunedPolicy checks one policy's own prune: same version, newer updated_at, and an audit row dropping the server.
func requirePrunedPolicy(t *testing.T, ctx context.Context, ti *testInstance, before, after riskrepo.RiskPolicy, deletedServerID string) {
	t.Helper()
	require.Equal(t, before.Version, after.Version, "dropping a dead target must not bump the version")
	require.True(t, after.UpdatedAt.Time.After(before.UpdatedAt.Time), "the prune must move updated_at so a stale editor conflicts")
	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionRiskPolicyUpdate, before.ID.String())
	require.NoError(t, err)
	require.Contains(t, string(record.BeforeSnapshot), deletedServerID)
	require.NotContains(t, string(record.AfterSnapshot), deletedServerID)
}

func seedMCPScopedRiskPolicy(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	name string,
	serverIDs []uuid.UUID,
) riskrepo.RiskPolicy {
	t.Helper()

	servers := make([]map[string]string, 0, len(serverIDs))
	for _, serverID := range serverIDs {
		servers = append(servers, map[string]string{"mcp_server_id": serverID.String()})
	}
	scope, err := json.Marshal(map[string]any{"servers": servers})
	require.NoError(t, err)

	return seedRiskPolicyWithRawMCPScope(t, ctx, ti, name, scope)
}

// seedRiskPolicyWithRawMCPScope stores scope verbatim, so tests can seed
// shapes the API normalizes away.
func seedRiskPolicyWithRawMCPScope(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	name string,
	scope []byte,
) riskrepo.RiskPolicy {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	policy, err := riskrepo.New(ti.conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:                   uuid.New(),
		ProjectID:            *authCtx.ProjectID,
		OrganizationID:       authCtx.ActiveOrganizationID,
		Name:                 name,
		PolicyType:           "standard",
		Sources:              []string{"gitleaks"},
		PresidioEntities:     nil,
		AnalyzerConfig:       []byte(`{}`),
		PromptInjectionRules: nil,
		DisabledRules:        nil,
		CustomRuleIds:        nil,
		McpScope:             scope,
		Enabled:              true,
		Action:               "flag",
		AudienceType:         "everyone",
		ShadowMcpDisposition: pgtype.Text{String: "", Valid: false},
		AutoName:             false,
		UserMessage:          pgtype.Text{String: "", Valid: false},
		Prompt:               pgtype.Text{String: "", Valid: false},
		ModelConfig:          nil,
		Score:                pgtype.Float8{Float64: 0, Valid: false},
	})
	require.NoError(t, err)
	return policy
}
