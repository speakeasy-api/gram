package metamcp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/meta_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestGatewayReads_ReadOnOneGatewayShowsThatGatewayOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	readable := seedMetaMcpServer(t, ctx, ti, "readable gateway")
	hidden := seedMetaMcpServer(t, ctx, ti, "hidden gateway")

	readCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPRead, readable.ID))

	require.Equal(t, []string{readable.ID}, listGatewayIDs(t, readCtx, ti))

	got, err := getGateway(readCtx, ti, readable.ID)
	require.NoError(t, err)
	require.Equal(t, readable.ID, got.ID)
	_, err = listGatewayMembers(readCtx, ti, readable.ID)
	require.NoError(t, err)

	_, err = getGateway(readCtx, ti, hidden.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = listGatewayMembers(readCtx, ti, hidden.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestGatewayReads_BlockOnAGatewayHidesItFromAnAllServersReader(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	readable := seedMetaMcpServer(t, ctx, ti, "readable gateway")
	blocked := seedMetaMcpServer(t, ctx, ti, "blocked gateway")

	readCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blocked.ID),
	)

	require.Equal(t, []string{readable.ID}, listGatewayIDs(t, readCtx, ti))

	_, err := getGateway(readCtx, ti, blocked.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestGatewayReads_MemberListHidesBlockedServers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "gateway with members")
	visible := addGatewayMember(t, ctx, ti, gateway.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))
	blocked := addGatewayMember(t, ctx, ti, gateway.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))

	for name, grants := range map[string][]authz.Grant{
		"gateway reader": {
			authz.NewGrant(authz.ScopeMCPRead, gateway.ID),
			authz.NewGrant(authz.ScopeMCPBlockedRead, blocked),
		},
		"reader of every server": {
			authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource),
			authz.NewGrant(authz.ScopeMCPBlockedRead, blocked),
		},
	} {
		members, err := listGatewayMembers(withExactAuthzGrants(t, ctx, ti.conn, grants...), ti, gateway.ID)
		require.NoError(t, err, name)
		require.Len(t, members.Members, 1, name)
		require.Equal(t, visible, members.Members[0].McpServerID, name)
	}
}

func addGatewayMember(t *testing.T, ctx context.Context, ti *testInstance, gatewayID string, serverID uuid.UUID) string {
	t.Helper()

	_, err := ti.service.AddMetaMcpMember(ctx, &gen.AddMetaMcpMemberPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		MetaMcpServerID:  gatewayID,
		McpServerID:      serverID.String(),
		SortOrder:        nil,
	})
	require.NoError(t, err)
	return serverID.String()
}

func TestGatewayReads_NoReadListsNoGateways(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	seedMetaMcpServer(t, ctx, ti, "gateway")

	require.Empty(t, listGatewayIDs(t, withExactAuthzGrants(t, ctx, ti.conn), ti))
}

func listGatewayIDs(t *testing.T, ctx context.Context, ti *testInstance) []string {
	t.Helper()

	result, err := ti.service.ListMetaMcpServers(ctx, &gen.ListMetaMcpServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	ids := make([]string, 0, len(result.MetaMcpServers))
	for _, gateway := range result.MetaMcpServers {
		ids = append(ids, gateway.ID)
	}
	return ids
}

func getGateway(ctx context.Context, ti *testInstance, id string) (*types.MetaMcpServer, error) {
	gateway, err := ti.service.GetMetaMcpServer(ctx, &gen.GetMetaMcpServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               id,
	})
	if err != nil {
		return nil, fmt.Errorf("get gateway: %w", err)
	}
	return gateway, nil
}

func listGatewayMembers(ctx context.Context, ti *testInstance, id string) (*gen.ListMetaMcpMembersResult, error) {
	members, err := ti.service.ListMetaMcpMembers(ctx, &gen.ListMetaMcpMembersPayload{
		MetaMcpServerID:  id,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("list gateway members: %w", err)
	}
	return members, nil
}
