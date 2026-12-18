package mcpservers_test

// The resolver under test (remotemcp.ToolDispositionResolver) lives in the
// remotemcp package, but its integration test lives here: it reads the
// mcp_server_tool_metadata rows this package owns, and the remote-backed-server
// + metadata fixtures (createRemoteBackedMcpServer, AddToolMetadataBatch) are
// one-liners here versus a full FK chain to hand-roll in remotemcp. ti.dispositions
// is the same resolver instance wired as the service's cache invalidator, so
// writes and reads share one cache.

import (
	"testing"

	"github.com/google/uuid"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tooldisposition"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestToolDispositionResolver_DerivesFromMetadata(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	_, err := ti.service.AddToolMetadataBatch(ctx, &gen.AddToolMetadataBatchPayload{
		McpServerID: serverID,
		Tools: []*gen.ToolMetadataForm{
			{ToolName: "list_items", Title: nil, ReadOnlyHint: new(true), DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
			{ToolName: "delete_item", Title: nil, ReadOnlyHint: new(false), DestructiveHint: new(true), IdempotentHint: nil, OpenWorldHint: nil},
			// Reviewed with no behavior class (every hint unset): recorded as
			// unannotated, so only a tool missing from the map is unknown.
			{ToolName: "ping", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
		},
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	got, err := ti.dispositions.Dispositions(ctx, serverID, authCtx.ProjectID.String())
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"list_items":  "read_only",
		"delete_item": "destructive",
		"ping":        "unannotated",
	}, got)

	annotations, err := ti.dispositions.ToolAnnotations(
		ctx,
		uuid.MustParse(serverID),
		*authCtx.ProjectID,
		"delete_item",
	)
	require.NoError(t, err)
	require.NotNil(t, annotations)
	require.NotNil(t, annotations.DestructiveHint)
	require.True(t, *annotations.DestructiveHint)
}

func TestToolDispositionResolver_UnknownServerResolvesEmpty(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// A remote-backed server with no recorded metadata resolves (successfully)
	// to an empty map — the negative-cache case.
	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	got, err := ti.dispositions.Dispositions(ctx, serverID, authCtx.ProjectID.String())
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestToolDispositionResolver_ServiceWriteInvalidatesCache proves the write path
// evicts the read cache: a delete through the service is reflected on the next
// resolve rather than waiting out the TTL, because the service shares this
// resolver as its cache invalidator.
func TestToolDispositionResolver_ServiceWriteInvalidatesCache(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := createRemoteBackedMcpServer(t, ctx, ti)
	_, err := ti.service.AddToolMetadataBatch(ctx, &gen.AddToolMetadataBatchPayload{
		McpServerID: serverID,
		Tools: []*gen.ToolMetadataForm{
			{ToolName: "list_items", Title: nil, ReadOnlyHint: new(true), DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
		},
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// Warm the cache.
	first, err := ti.dispositions.Dispositions(ctx, serverID, authCtx.ProjectID.String())
	require.NoError(t, err)
	require.Equal(t, "read_only", first["list_items"])

	// A delete through the service invalidates the cached view...
	err = ti.service.DeleteToolMetadata(ctx, &gen.DeleteToolMetadataPayload{
		McpServerID:      serverID,
		ToolName:         "list_items",
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// ...so the next resolve reflects the deletion immediately.
	second, err := ti.dispositions.Dispositions(ctx, serverID, authCtx.ProjectID.String())
	require.NoError(t, err)
	require.Empty(t, second)
}

func TestToolDispositionResolver_InvalidServerIDFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	_, err := ti.dispositions.Dispositions(ctx, "not-a-uuid", authCtx.ProjectID.String())
	require.Error(t, err)
}

func TestToolDispositionResolver_InvalidProjectIDFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	// Warm the cache for this server first, so the bad-project rejection can't
	// be skipped by a subsequent cache hit.
	_, err := ti.dispositions.Dispositions(ctx, serverID, authCtx.ProjectID.String())
	require.NoError(t, err)

	_, err = ti.dispositions.Dispositions(ctx, serverID, "not-a-uuid")
	require.Error(t, err)
}

func TestToolCatalog_RecordMissingToolsAddsOnlyNewToolsAndAuditsAsSystem(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := authCtx.ProjectID.String()

	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	_, err := ti.service.AddToolMetadataBatch(ctx, &gen.AddToolMetadataBatchPayload{
		McpServerID: serverID,
		Tools: []*gen.ToolMetadataForm{
			{ToolName: "edited", Title: nil, ReadOnlyHint: new(true), DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
		},
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// Reading first fills the cache, proving the write evicts it.
	_, err = ti.dispositions.ToolCatalog(ctx, serverID, projectID)
	require.NoError(t, err)

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerToolMetadataUpdate)
	require.NoError(t, err)

	err = ti.dispositions.RecordMissingTools(ctx, authCtx.ActiveOrganizationID, serverID, projectID, tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""}, []tooldisposition.ToolRecord{
		{ToolName: "edited", Title: nil, ReadOnlyHint: nil, DestructiveHint: new(true), IdempotentHint: nil, OpenWorldHint: nil},
		{ToolName: "delete_item", Title: nil, ReadOnlyHint: nil, DestructiveHint: new(true), IdempotentHint: nil, OpenWorldHint: nil},
		{ToolName: "ping", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
	})
	require.NoError(t, err)

	catalog, err := ti.dispositions.ToolCatalog(ctx, serverID, projectID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"edited":      "read_only",
		"delete_item": "destructive",
		"ping":        "unannotated",
	}, catalog, "existing entries keep their labels and a tool with no hints is recorded as unannotated")

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerToolMetadataUpdate)
	require.NoError(t, err)
	require.Equal(t, before+1, after)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionMcpServerToolMetadataUpdate)
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType)

	// Nothing new: no write and no audit entry.
	err = ti.dispositions.RecordMissingTools(ctx, authCtx.ActiveOrganizationID, serverID, projectID, tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""}, []tooldisposition.ToolRecord{
		{ToolName: "ping", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
	})
	require.NoError(t, err)

	unchanged, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerToolMetadataUpdate)
	require.NoError(t, err)
	require.Equal(t, after, unchanged)
}

func TestToolCatalog_RecordMissingToolsEvictsAStaleViewWhenNothingIsNew(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := authCtx.ProjectID.String()

	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	// Reading first caches a view with no tools.
	catalog, err := ti.dispositions.ToolCatalog(ctx, serverID, projectID)
	require.NoError(t, err)
	require.Empty(t, catalog)

	// Written behind the cache, as when another request's eviction failed.
	_, err = repo.New(ti.conn).AddMCPServerToolMetadata(ctx, repo.AddMCPServerToolMetadataParams{
		ProjectID:   *authCtx.ProjectID,
		McpServerID: uuid.MustParse(serverID),
		Tools:       []byte(`[{"tool_name":"ping"}]`),
	})
	require.NoError(t, err)

	err = ti.dispositions.RecordMissingTools(ctx, authCtx.ActiveOrganizationID, serverID, projectID, tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""}, []tooldisposition.ToolRecord{
		{ToolName: "ping", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
	})
	require.NoError(t, err)

	catalog, err = ti.dispositions.ToolCatalog(ctx, serverID, projectID)
	require.NoError(t, err)
	require.Contains(t, catalog, "ping")
}

func TestToolCatalog_RecordMissingToolsAuditsAsSystemWhenAnAgentTriggersIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := createRemoteBackedMcpServer(t, ctx, ti)
	agentCtx := contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()))

	err := ti.dispositions.RecordMissingTools(agentCtx, authCtx.ActiveOrganizationID, serverID, authCtx.ProjectID.String(), tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""}, []tooldisposition.ToolRecord{
		{ToolName: "ping", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
	})
	require.NoError(t, err)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionMcpServerToolMetadataUpdate)
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType)
}

func TestToolCatalog_RecordMissingToolsTrimsNamesAndSkipsBlankOnes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := authCtx.ProjectID.String()

	serverID := createRemoteBackedMcpServer(t, ctx, ti)

	err := ti.dispositions.RecordMissingTools(ctx, authCtx.ActiveOrganizationID, serverID, projectID, tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""}, []tooldisposition.ToolRecord{
		{ToolName: " foo ", Title: nil, ReadOnlyHint: nil, DestructiveHint: new(true), IdempotentHint: nil, OpenWorldHint: nil},
		{ToolName: "  ", Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
	})
	require.NoError(t, err)

	catalog, err := ti.dispositions.ToolCatalog(ctx, serverID, projectID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"foo": "destructive"}, catalog)
}

func TestToolCatalog_RebindingBackendClearsStoredDispositionsAndRejectsStaleWrites(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := authCtx.ProjectID.String()

	tunnelA := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	tunnelB := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
		Name:                  "rebindable tunneled server",
		EnvironmentID:         nil,
		UserSessionIssuerID:   nil,
		RemoteMcpServerID:     nil,
		TunneledMcpServerID:   &tunnelA,
		ToolsetID:             nil,
		UnproxiedMcpServerID:  nil,
		ToolVariationsGroupID: nil,
		Visibility:            types.McpServerVisibility("private"),
		NetworkAccessMode:     nil,
	})
	require.NoError(t, err)

	err = ti.dispositions.RecordMissingTools(
		ctx,
		authCtx.ActiveOrganizationID,
		created.ID,
		projectID,
		tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: tunnelA},
		[]tooldisposition.ToolRecord{
			{ToolName: "query", Title: nil, ReadOnlyHint: new(true), DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
		},
	)
	require.NoError(t, err)

	// Warm the cache on tunnelA's read-only disposition.
	beforeCatalog, err := ti.dispositions.ToolCatalog(ctx, created.ID, projectID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"query": "read_only"}, beforeCatalog)

	// A non-rebind update (renaming without changing TunneledMcpServerID) keeps stored metadata intact.
	renamed := "rebindable tunneled server renamed"
	_, err = ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       nil,
		ID:                     created.ID,
		Name:                   &renamed,
		EnvironmentID:          nil,
		UserSessionIssuerID:    nil,
		ClearUserSessionIssuer: nil,
		RemoteMcpServerID:      nil,
		TunneledMcpServerID:    &tunnelA,
		ToolsetID:              nil,
		UnproxiedMcpServerID:   nil,
		ToolVariationsGroupID:  nil,
		Visibility:             types.McpServerVisibility("private"),
		NetworkAccessMode:      nil,
	})
	require.NoError(t, err)

	keptCatalog, err := ti.dispositions.ToolCatalog(ctx, created.ID, projectID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"query": "read_only"}, keptCatalog)

	// Rebind the MCP server to tunnelB: prior tool metadata and cached dispositions must be cleared.
	_, err = ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       nil,
		ID:                     created.ID,
		Name:                   &renamed,
		EnvironmentID:          nil,
		UserSessionIssuerID:    nil,
		ClearUserSessionIssuer: nil,
		RemoteMcpServerID:      nil,
		TunneledMcpServerID:    &tunnelB,
		ToolsetID:              nil,
		UnproxiedMcpServerID:   nil,
		ToolVariationsGroupID:  nil,
		Visibility:             types.McpServerVisibility("private"),
		NetworkAccessMode:      nil,
	})
	require.NoError(t, err)

	afterRebindCatalog, err := ti.dispositions.ToolCatalog(ctx, created.ID, projectID)
	require.NoError(t, err)
	require.Empty(t, afterRebindCatalog, "rebinding to another tunnel must clear prior dispositions and evict the cache")

	// An in-flight catalog discovery started against tunnelA before the rebind must fail closed.
	err = ti.dispositions.RecordMissingTools(
		ctx,
		authCtx.ActiveOrganizationID,
		created.ID,
		projectID,
		tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: tunnelA},
		[]tooldisposition.ToolRecord{
			{ToolName: "stale_tool", Title: nil, ReadOnlyHint: new(true), DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil},
		},
	)
	require.ErrorIs(t, err, tooldisposition.ErrServerBackendChanged)

	afterStaleWriteCatalog, err := ti.dispositions.ToolCatalog(ctx, created.ID, projectID)
	require.NoError(t, err)
	require.Empty(t, afterStaleWriteCatalog)

	// Discovery against the newly bound tunnelB records tunnelB's destructive disposition for the same tool name.
	err = ti.dispositions.RecordMissingTools(
		ctx,
		authCtx.ActiveOrganizationID,
		created.ID,
		projectID,
		tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: tunnelB},
		[]tooldisposition.ToolRecord{
			{ToolName: "query", Title: nil, ReadOnlyHint: new(false), DestructiveHint: new(true), IdempotentHint: nil, OpenWorldHint: nil},
		},
	)
	require.NoError(t, err)

	tunnelBCatalog, err := ti.dispositions.ToolCatalog(ctx, created.ID, projectID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"query": "destructive"}, tunnelBCatalog)
}
