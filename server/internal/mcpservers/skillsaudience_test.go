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
	"github.com/speakeasy-api/gram/server/internal/oops"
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

func TestSetSkillsAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	server := createPublicRemoteServer(t, ctx, ti, "skills audience")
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
