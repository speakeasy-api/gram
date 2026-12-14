package mcpservers_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

func setSkillsAudience(ctx context.Context, ti *testInstance, id string, audience string) (*types.McpServer, error) {
	server, err := ti.service.SetSkillsAudience(ctx, &gen.SetSkillsAudiencePayload{
		ID:               id,
		SkillsAudience:   types.McpServerSkillsAudience(audience),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	return server, err //nolint:wrapcheck // returned for oops-code assertions on the chain
}

// createPublicRemoteServer creates a public MCP server over a remote backend.
func createPublicRemoteServer(t *testing.T, ctx context.Context, ti *testInstance, name string) *types.McpServer {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
		Name:                  name,
		EnvironmentID:         nil,
		RemoteMcpServerID:     &backendID,
		TunneledMcpServerID:   nil,
		ToolsetID:             nil,
		UnproxiedMcpServerID:  nil,
		ToolVariationsGroupID: nil,
		Visibility:            types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	return created
}

// createPublicHostedServer creates a public MCP server over a toolset and
// returns it with the toolset's id.
func createPublicHostedServer(t *testing.T, ctx context.Context, ti *testInstance, name string) (*types.McpServer, uuid.UUID) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset, err := toolsetsrepo.New(ti.conn).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   name + " toolset",
		Slug:                   "skills-audience-" + uuid.NewString(),
		Description:            conv.ToPGText("skills audience fixture"),
		DefaultEnvironmentSlug: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)

	toolsetID := toolset.ID.String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
		Name:                  name,
		EnvironmentID:         nil,
		RemoteMcpServerID:     nil,
		TunneledMcpServerID:   nil,
		ToolsetID:             &toolsetID,
		UnproxiedMcpServerID:  nil,
		ToolVariationsGroupID: nil,
		Visibility:            types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	return created, toolset.ID
}

func TestSetSkillsAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server, _ := createPublicHostedServer(t, ctx, ti, "skills audience")
	require.Equal(t, types.McpServerSkillsAudience("members"), server.SkillsAudience, "members only is the default")

	beforeUpdates, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerUpdate)
	require.NoError(t, err)

	widened, err := setSkillsAudience(ctx, ti, server.ID, "all_users")
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("all_users"), widened.SkillsAudience)

	afterUpdates, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpServerUpdate)
	require.NoError(t, err)
	require.Equal(t, beforeUpdates+1, afterUpdates)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionMcpServerUpdate, server.ID)
	require.NoError(t, err)
	var before, after map[string]any
	require.NoError(t, json.Unmarshal(record.BeforeSnapshot, &before))
	require.NoError(t, json.Unmarshal(record.AfterSnapshot, &after))
	require.Equal(t, "members", before["SkillsAudience"])
	require.Equal(t, "all_users", after["SkillsAudience"])

	fetched, err := getMcpServerByID(ctx, ti, server.ID)
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("all_users"), fetched.SkillsAudience)

	narrowed, err := setSkillsAudience(ctx, ti, server.ID, "members")
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), narrowed.SkillsAudience)
}

func TestSetSkillsAudience_PrivateServerCannotServeAllUsers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fixture := createRemoteServerFixture(t, ctx, ti, "skills audience private")

	_, err := setSkillsAudience(ctx, ti, fixture.server.ID, "all_users")
	requireOopsCode(t, err, oops.CodeBadRequest)

	// Members only is always allowed.
	set, err := setSkillsAudience(ctx, ti, fixture.server.ID, "members")
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), set.SkillsAudience)
}

func TestSetSkillsAudience_RemoteServerCannotServeAllUsers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server := createPublicRemoteServer(t, ctx, ti, "skills audience remote")

	_, err := setSkillsAudience(ctx, ti, server.ID, "all_users")
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSetSkillsAudience_WideningRequiresSkillRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server, toolsetID := createPublicHostedServer(t, ctx, ti, "skills audience writer")

	// A server writer who cannot read the project's skills may not publish
	// them beyond the organization.
	writerOnly := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPRead, toolsetID.String()),
		authz.NewGrant(authz.ScopeMCPWrite, toolsetID.String()),
	)
	_, err := setSkillsAudience(writerOnly, ti, server.ID, "all_users")
	requireOopsCode(t, err, oops.CodeForbidden)

	// Narrowing needs only the server write.
	narrowed, err := setSkillsAudience(writerOnly, ti, server.ID, "members")
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), narrowed.SkillsAudience)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	writerAndReader := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPRead, toolsetID.String()),
		authz.NewGrant(authz.ScopeMCPWrite, toolsetID.String()),
		authz.NewGrant(authz.ScopeSkillRead, authCtx.ProjectID.String()),
	)
	widened, err := setSkillsAudience(writerAndReader, ti, server.ID, "all_users")
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("all_users"), widened.SkillsAudience)
}

func TestSetSkillsAudience_InvalidAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server := createPublicRemoteServer(t, ctx, ti, "skills audience invalid")

	_, err := setSkillsAudience(ctx, ti, server.ID, "everyone")
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSetSkillsAudience_UnknownServerNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := setSkillsAudience(ctx, ti, uuid.NewString(), "members")
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestSetSkillsAudience_RBAC_ReadGrantDenied(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server := createPublicRemoteServer(t, ctx, ti, "skills audience read-only")

	scoped := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPRead, server.ID))
	_, err := setSkillsAudience(scoped, ti, server.ID, "all_users")
	requireOopsCode(t, err, oops.CodeForbidden)

	fetched, err := getMcpServerByID(ctx, ti, server.ID)
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), fetched.SkillsAudience)
}

// Leaving public visibility clears the opt-in, so making the server public
// again does not quietly resume sharing: a server writer without skill
// access could otherwise publish skills linked while it was private.
func TestSetSkillsAudience_LeavingPublicClearsOptIn(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server, toolsetID := createPublicHostedServer(t, ctx, ti, "skills audience lapses")
	_, err := setSkillsAudience(ctx, ti, server.ID, "all_users")
	require.NoError(t, err)

	backing := toolsetID.String()
	private, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: server.ID, ToolsetID: &backing, Visibility: types.McpServerVisibility("private"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), private.SkillsAudience)

	public, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: server.ID, ToolsetID: &backing, Visibility: types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("members"), public.SkillsAudience, "sharing needs a fresh opt-in")

	// Saving a public server keeps the opt-in.
	_, err = setSkillsAudience(ctx, ti, server.ID, "all_users")
	require.NoError(t, err)
	saved, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: server.ID, Name: new("skills audience renamed"), ToolsetID: &backing, Visibility: types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerSkillsAudience("all_users"), saved.SkillsAudience)
}
