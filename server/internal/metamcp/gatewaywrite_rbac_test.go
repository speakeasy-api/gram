package metamcp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/meta_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestGatewayWrites_ManageOnOneGatewayChangesThatGatewayOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	managed := seedMetaMcpServer(t, ctx, ti, "managed gateway")
	other := seedMetaMcpServer(t, ctx, ti, "other gateway")
	managedMember := addMember(t, ctx, ti, managed.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))
	otherMember := addMember(t, ctx, ti, other.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPWrite, managed.ID))

	_, err := renameGateway(writeCtx, ti, other.ID, "renamed")
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = reorderMember(writeCtx, ti, otherMember.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, removeMember(writeCtx, ti, otherMember.ID), oops.CodeForbidden)
	requireOopsCode(t, deleteGateway(writeCtx, ti, other.ID), oops.CodeForbidden)

	renamed, err := renameGateway(writeCtx, ti, managed.ID, "renamed")
	require.NoError(t, err)
	require.Equal(t, "renamed", renamed.Name)
	_, err = reorderMember(writeCtx, ti, managedMember.ID)
	require.NoError(t, err)
	require.NoError(t, removeMember(writeCtx, ti, managedMember.ID))
	require.NoError(t, deleteGateway(writeCtx, ti, managed.ID))
}

func TestGatewayWrites_CreatorCanManageAndDeleteTheGatewayTheyCreated(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	other := seedMetaMcpServer(t, ctx, ti, "someone else's gateway")

	createOnly := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()))
	createOnly = contextvalues.WithValidatedGramSession(createOnly, authCtx, false)
	created, err := ti.service.CreateMetaMcpServer(createOnly, &gen.CreateMetaMcpServerPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		Name:                "my gateway",
		UserSessionIssuerID: nil,
		Visibility:          nil,
		NetworkAccessMode:   nil,
	})
	require.NoError(t, err)

	creatorGrants, err := authz.LoadGrants(ctx, ti.conn, authCtx.ActiveOrganizationID, []urn.Principal{urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)})
	require.NoError(t, err)
	creatorCtx := authz.GrantsToContext(createOnly, creatorGrants)

	requireOopsCode(t, deleteGateway(creatorCtx, ti, other.ID), oops.CodeForbidden)
	_, err = renameGateway(creatorCtx, ti, created.ID, "renamed")
	require.NoError(t, err)
	require.NoError(t, deleteGateway(creatorCtx, ti, created.ID))
}

func TestGatewayWrites_OwnGatewayGrantOutranksARoleBlockOnTheProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "my gateway")

	roleBlock := authz.NewSelector(authz.ScopeMCPBlockedWrite, authz.WildcardResource)
	roleBlock[authz.SelectorKeyProjectID] = authCtx.ProjectID.String()
	writeCtx := withUserAndRoleGrants(t, ctx, ti,
		[]authz.Grant{authz.NewGrant(authz.ScopeMCPWrite, gateway.ID)},
		[]authz.Grant{authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, roleBlock)},
	)

	_, err := renameGateway(writeCtx, ti, gateway.ID, "renamed")
	require.NoError(t, err)
	require.NoError(t, deleteGateway(writeCtx, ti, gateway.ID))
}

func TestGatewayWrites_MissingMemberLooksForbiddenToGatewayManagers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	managed := seedMetaMcpServer(t, ctx, ti, "managed gateway")
	missingMemberID := uuid.New().String()

	gatewayManagerCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPWrite, managed.ID))
	_, err := reorderMember(gatewayManagerCtx, ti, missingMemberID)
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, removeMember(gatewayManagerCtx, ti, missingMemberID), oops.CodeForbidden)

	projectSelector := authz.NewSelector(authz.ScopeMCPWrite, authz.WildcardResource)
	projectSelector[authz.SelectorKeyProjectID] = authCtx.ProjectID.String()
	projectWriterCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrantWithSelector(authz.ScopeMCPWrite, projectSelector))
	_, err = reorderMember(projectWriterCtx, ti, missingMemberID)
	requireOopsCode(t, err, oops.CodeNotFound)
	requireOopsCode(t, removeMember(projectWriterCtx, ti, missingMemberID), oops.CodeNotFound)
}

func TestGatewayWrites_AddingAServerNeedsReadOnThatServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "gateway")
	readable := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	unreadable := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPWrite, gateway.ID),
		authz.NewGrant(authz.ScopeMCPRead, readable.String()),
	)

	_, err := addMemberAs(writeCtx, ti, gateway.ID, unreadable)
	requireOopsCode(t, err, oops.CodeForbidden)

	member, err := addMemberAs(writeCtx, ti, gateway.ID, readable)
	require.NoError(t, err)
	require.Equal(t, readable.String(), member.McpServerID)
}

func TestGatewayWrites_ProjectWideWriteKeepsWorking(t *testing.T) {
	t.Parallel()

	for name, grantFor := range map[string]func(projectID uuid.UUID) authz.Grant{
		"every server": func(uuid.UUID) authz.Grant {
			return authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource)
		},
		"every server in the project": func(projectID uuid.UUID) authz.Grant {
			selector := authz.NewSelector(authz.ScopeMCPWrite, authz.WildcardResource)
			selector[authz.SelectorKeyProjectID] = projectID.String()
			return authz.NewGrantWithSelector(authz.ScopeMCPWrite, selector)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			gateway := seedMetaMcpServer(t, ctx, ti, "gateway")
			server := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
			writeCtx := withExactAuthzGrants(t, ctx, ti.conn,
				grantFor(*authCtx.ProjectID),
				authz.NewGrant(authz.ScopeMCPRead, server.String()),
			)

			member, err := addMemberAs(writeCtx, ti, gateway.ID, server)
			require.NoError(t, err)
			_, err = renameGateway(writeCtx, ti, gateway.ID, "renamed")
			require.NoError(t, err)
			_, err = reorderMember(writeCtx, ti, member.ID)
			require.NoError(t, err)
			require.NoError(t, removeMember(writeCtx, ti, member.ID))
			require.NoError(t, deleteGateway(writeCtx, ti, gateway.ID))
		})
	}
}

func TestGatewayWrites_GrantNamingOnlyTheProjectIDManagesNoGateway(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "gateway")

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPWrite, authCtx.ProjectID.String()))

	_, err := addMemberAs(writeCtx, ti, gateway.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = renameGateway(writeCtx, ti, gateway.ID, "renamed")
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestGatewayWrites_ReorderRefusesAMemberHiddenByABlock(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "gateway")
	server := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	member := addMember(t, ctx, ti, gateway.ID, server)

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPWrite, gateway.ID),
		authz.NewGrant(authz.ScopeMCPBlockedRead, server.String()),
	)

	_, err := reorderMember(writeCtx, ti, member.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.NoError(t, removeMember(writeCtx, ti, member.ID))
}

func TestGatewayWrites_BlockOnAGatewayRefusesAnAllServersWriter(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	blocked := seedMetaMcpServer(t, ctx, ti, "blocked gateway")
	member := addMember(t, ctx, ti, blocked.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPBlockedWrite, blocked.ID),
	)

	_, err := addMemberAs(writeCtx, ti, blocked.ID, seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID))
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = renameGateway(writeCtx, ti, blocked.ID, "renamed")
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = reorderMember(writeCtx, ti, member.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, removeMember(writeCtx, ti, member.ID), oops.CodeForbidden)
	requireOopsCode(t, deleteGateway(writeCtx, ti, blocked.ID), oops.CodeForbidden)
}

func TestGatewayWrites_BlockOnAServerRefusesAddingIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	gateway := seedMetaMcpServer(t, ctx, ti, "gateway")
	blocked := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)

	writeCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blocked.String()),
	)

	_, err := addMemberAs(writeCtx, ti, gateway.ID, blocked)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func addMember(t *testing.T, ctx context.Context, ti *testInstance, gatewayID string, serverID uuid.UUID) *types.MetaMcpMember {
	t.Helper()

	member, err := addMemberAs(ctx, ti, gatewayID, serverID)
	require.NoError(t, err)
	return member
}

func addMemberAs(ctx context.Context, ti *testInstance, gatewayID string, serverID uuid.UUID) (*types.MetaMcpMember, error) {
	member, err := ti.service.AddMetaMcpMember(ctx, &gen.AddMetaMcpMemberPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		MetaMcpServerID:  gatewayID,
		McpServerID:      serverID.String(),
		SortOrder:        nil,
	})
	if err != nil {
		return nil, fmt.Errorf("add gateway member: %w", err)
	}
	return member, nil
}

func renameGateway(ctx context.Context, ti *testInstance, id, name string) (*types.MetaMcpServer, error) {
	gateway, err := ti.service.UpdateMetaMcpServer(ctx, &gen.UpdateMetaMcpServerPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		ID:                  id,
		Name:                name,
		UserSessionIssuerID: nil,
		Visibility:          nil,
		NetworkAccessMode:   nil,
		Instructions:        nil,
		DiscoveryMode:       nil,
	})
	if err != nil {
		return nil, fmt.Errorf("rename gateway: %w", err)
	}
	return gateway, nil
}

func reorderMember(ctx context.Context, ti *testInstance, memberID string) (*types.MetaMcpMember, error) {
	member, err := ti.service.UpdateMetaMcpMember(ctx, &gen.UpdateMetaMcpMemberPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               memberID,
		SortOrder:        5,
	})
	if err != nil {
		return nil, fmt.Errorf("reorder gateway member: %w", err)
	}
	return member, nil
}

func removeMember(ctx context.Context, ti *testInstance, memberID string) error {
	if err := ti.service.RemoveMetaMcpMember(ctx, &gen.RemoveMetaMcpMemberPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               memberID,
	}); err != nil {
		return fmt.Errorf("remove gateway member: %w", err)
	}
	return nil
}

func deleteGateway(ctx context.Context, ti *testInstance, id string) error {
	if err := ti.service.DeleteMetaMcpServer(ctx, &gen.DeleteMetaMcpServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               id,
	}); err != nil {
		return fmt.Errorf("delete gateway: %w", err)
	}
	return nil
}

func withUserAndRoleGrants(t *testing.T, ctx context.Context, ti *testInstance, userGrants, roleGrants []authz.Grant) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.AccountType = "enterprise"
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	user := urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)
	role := urn.NewPrincipal(urn.PrincipalTypeRole, "metamcp-rbac-grants-"+uuid.NewString())
	for principal, grants := range map[urn.Principal][]authz.Grant{user: userGrants, role: roleGrants} {
		for _, grant := range grants {
			selectors, err := grant.Selector.MarshalJSON()
			require.NoError(t, err)
			_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
				OrganizationID: authCtx.ActiveOrganizationID,
				PrincipalUrn:   principal,
				Scope:          string(grant.Scope),
				Selectors:      selectors,
			})
			require.NoError(t, err)
		}
	}

	loaded, err := authz.LoadGrants(ctx, ti.conn, authCtx.ActiveOrganizationID, []urn.Principal{user, role})
	require.NoError(t, err)
	return authz.GrantsToContext(ctx, loaded)
}
