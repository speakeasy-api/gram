package mcpconnectionhealth_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// withServerWrite gives the caller project:read and mcp:write on resource (a
// server id, or * for every server) in the caller's project, as the role editor
// stores them.
func withServerWrite(t *testing.T, ctx context.Context, resource string, extra ...authz.Grant) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	project := authCtx.ProjectID.String()
	grants := append([]authz.Grant{
		authz.NewGrant(authz.ScopeProjectRead, project),
		authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: resource, authz.SelectorKeyProjectID: project}),
	}, extra...)
	return authztest.WithExactGrants(t, ctx, grants...)
}

// Who reads every member's connection activity across the project.
func TestConnectionActivity_ProjectWideViewerScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		caller func(t *testing.T, ctx context.Context) context.Context
		all    bool
	}{
		{"built-in admin role", func(_ *testing.T, ctx context.Context) context.Context { return authztest.WithAdminGrants(ctx) }, true},
		{"mcp:write on every server", func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return withServerWrite(t, ctx, authz.WildcardResource)
		}, true},
		{"log:read", func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
		}, true},
		{"mcp:read on every server", func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			authCtx, _ := contextvalues.GetAuthContext(ctx)
			p := authCtx.ProjectID.String()
			return authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, p), authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: authz.WildcardResource, authz.SelectorKeyProjectID: p}))
		}, false},
		{"mcp:write on every server of another project", func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			authCtx, _ := contextvalues.GetAuthContext(ctx)
			return authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()), authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: authz.WildcardResource, authz.SelectorKeyProjectID: uuid.NewString()}))
		}, false},
		{"neither", func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return withProjectGrants(t, ctx, authz.ScopeProjectRead)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			me := urn.NewUserSubject(ti.userID)
			ti.failOn(t, ti.org, ti.project, ti.server, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
			ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
			caller := tc.caller(t, ctx)

			want := gen.ConnectionViewerScope("own")
			if tc.all {
				want = gen.ConnectionViewerScope("all")
			}
			attempts, err := ti.service.ListAttempts(caller, ti.listPayload())
			require.NoError(t, err)
			require.Equal(t, want, attempts.ViewerScope)
			problems := ti.listProblems(t, caller, nil, nil)
			require.Equal(t, want, problems.ViewerScope)
			project := ti.listProject(t, caller, nil)
			require.Equal(t, want, project.ViewerScope)
			if tc.all {
				require.Len(t, attempts.Attempts, 3)
				require.NotEmpty(t, problems.Problems)
				require.NotEmpty(t, project.Problems)
				return
			}
			require.Len(t, attempts.Attempts, 1)
			require.Empty(t, problems.Problems)
			require.Empty(t, project.Problems)
		})
	}
}

// mcp:write on one gateway opens reads limited to it, and nothing else.
func TestConnectionActivity_OneServerManager(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	managed := ti.server
	other := ti.gateway(t, "other")
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, managed, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	onManaged := ti.failOn(t, ti.org, ti.project, managed, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, managed, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	onOther := ti.failOn(t, ti.org, ti.project, other, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, other, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	caller := withServerWrite(t, ctx, managed.String())
	managedID, otherID := managed.String(), other.String()

	list := func(serverID *string, filters *gen.ConnectionAttemptFilters) *gen.ListConnectionAttemptsResult {
		t.Helper()
		payload := ti.listPayload()
		payload.ServerID = serverID
		payload.Filters = filters
		res, err := ti.service.ListAttempts(caller, payload)
		require.NoError(t, err)
		return res
	}

	// Project-wide: own attempts only.
	res := list(nil, nil)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Len(t, res.Attempts, 1)

	// The managed gateway: everyone's attempts, and only its own.
	res = list(&managedID, nil)
	require.Equal(t, gen.ConnectionViewerScope("all"), res.ViewerScope)
	require.Len(t, res.Attempts, 3)
	for _, row := range res.Attempts {
		require.Equal(t, managedID, row.Server.ID)
	}

	// Another gateway: own attempts only, which are none there.
	res = list(&otherID, nil)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Empty(t, res.Attempts)

	// A filter cannot widen the server the read is limited to.
	res = list(&managedID, &gen.ConnectionAttemptFilters{ServerIds: []string{otherID}})
	require.Empty(t, res.Attempts)
	res = list(&managedID, &gen.ConnectionAttemptFilters{MemberIds: []string{otherID}})
	require.Empty(t, res.Attempts)

	// An id that is not a server of the project falls back to own attempts.
	unknown := uuid.NewString()
	res = list(&unknown, nil)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)

	// Counts and facets follow the same rule.
	counts, err := ti.service.GetAttemptCounts(caller, &gen.GetAttemptCountsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: &managedID, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("all"), counts.ViewerScope)
	require.Equal(t, int64(3), *counts.TotalAttempts)
	for _, v := range counts.Facets.Servers {
		require.Equal(t, managedID, v.Value)
	}
	counts, err = ti.service.GetAttemptCounts(caller, &gen.GetAttemptCountsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: nil, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), counts.ViewerScope)
	require.Equal(t, int64(1), *counts.TotalAttempts)

	// An attempt's detail: readable on the managed gateway, not on another.
	got, err := ti.service.GetAttempt(caller, &gen.GetAttemptPayload{Reference: onManaged.String()})
	require.NoError(t, err)
	require.True(t, *got.Found)
	require.Equal(t, gen.ConnectionViewerScope("all"), got.ViewerScope)
	got, err = ti.service.GetAttempt(caller, &gen.GetAttemptPayload{Reference: onOther.String()})
	require.NoError(t, err)
	require.False(t, *got.Found)
	require.Equal(t, gen.ConnectionViewerScope("own"), got.ViewerScope)

	// Suspected problems can span servers, so they need the project-wide rule.
	problems := ti.listProblems(t, caller, &managedID, nil)
	require.Equal(t, gen.ConnectionViewerScope("own"), problems.ViewerScope)
	require.Empty(t, problems.Problems)
	require.Equal(t, gen.ConnectionViewerScope("own"), ti.listProject(t, caller, nil).ViewerScope)

	// The sign-in summary and denied clients follow the server rule.
	summary, err := ti.service.GetSignInSummary(caller, &gen.GetSignInSummaryPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: &otherID, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), summary.ViewerScope)
	summary, err = ti.service.GetSignInSummary(caller, &gen.GetSignInSummaryPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: &managedID, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("all"), summary.ViewerScope)
	denied, err := ti.service.ListDeniedClients(caller, &gen.ListDeniedClientsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: &otherID, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), denied.ViewerScope)
}

func (ti *testInstance) listOn(t *testing.T, ctx context.Context, serverID string, filters *gen.ConnectionAttemptFilters) *gen.ListConnectionAttemptsResult {
	t.Helper()
	payload := ti.listPayload()
	payload.ServerID = &serverID
	payload.Filters = filters
	res, err := ti.service.ListAttempts(ctx, payload)
	require.NoError(t, err)
	return res
}

func (ti *testInstance) attemptFound(t *testing.T, ctx context.Context, id uuid.UUID) bool {
	t.Helper()
	res, err := ti.service.GetAttempt(ctx, &gen.GetAttemptPayload{Reference: id.String()})
	require.NoError(t, err)
	return *res.Found
}

// serverWrite is mcp:write on resource in the caller's project.
func serverWrite(t *testing.T, ctx context.Context, resource string) authz.Grant {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: resource, authz.SelectorKeyProjectID: authCtx.ProjectID.String()})
}

func someone() urn.SessionSubject { return urn.NewUserSubject("user-" + uuid.NewString()) }

// A server's permissions name its toolset when it has one; a toolset can be
// named directly.
func TestConnectionActivity_ToolsetsName(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	toolset, err := testrepo.New(ti.conn).CreateToolsetFixture(t.Context(), testrepo.CreateToolsetFixtureParams{ID: uuid.New(), OrganizationID: ti.org, ProjectID: ti.project, Name: "hosted", Slug: "hosted-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	server, err := mcpserversrepo.New(ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: ti.project, Name: conv.ToPGText("hosted"), Slug: conv.ToPGText("hosted-" + uuid.NewString()[:8]),
		UserSessionIssuerID: uuid.NullUUID{UUID: ti.issuer, Valid: true}, ToolsetID: uuid.NullUUID{UUID: toolset, Valid: true}, Visibility: "private",
	})
	require.NoError(t, err)
	ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server.ID, mcpconnectionattempts.AppDCR), someone(), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	ti.attemptAs(t, mcpconnectionattempts.ToolsetScope(ti.org, ti.project, toolset, mcpconnectionattempts.AppDCR), someone(), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))

	onToolset := withServerWrite(t, ctx, toolset.String())
	res := ti.listOn(t, onToolset, server.ID.String(), nil)
	require.Equal(t, gen.ConnectionViewerScope("all"), res.ViewerScope)
	require.Len(t, res.Attempts, 1)
	res = ti.listOn(t, onToolset, toolset.String(), nil)
	require.Equal(t, gen.ConnectionViewerScope("all"), res.ViewerScope)
	require.Len(t, res.Attempts, 1)

	// mcp:write named on the server id itself is not its permissions id.
	onServerID := withServerWrite(t, ctx, server.ID.String())
	require.Equal(t, gen.ConnectionViewerScope("own"), ti.listOn(t, onServerID, server.ID.String(), nil).ViewerScope)
}

// Ids that are not a live server of the caller's project never read more than
// the caller's own attempts.
func TestConnectionActivity_RemovedAndForeignServers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	removed := ti.gateway(t, "removed")
	ti.failOn(t, ti.org, ti.project, removed, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	_, err := metamcprepo.New(ti.conn).DeleteMetaMCPServer(t.Context(), metamcprepo.DeleteMetaMCPServerParams{ID: removed, OrganizationID: ti.org, ProjectID: ti.project})
	require.NoError(t, err)
	res := ti.listOn(t, withServerWrite(t, ctx, removed.String()), removed.String(), nil)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Empty(t, res.Attempts)

	otherProject, otherIssuer := ti.otherProject(t)
	foreign := ti.mcpServer(t, otherProject, otherIssuer, "foreign", "https://foreign.example.com/mcp")
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	caller := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: foreign.String(), authz.SelectorKeyProjectID: otherProject.String()}),
	)
	require.Equal(t, gen.ConnectionViewerScope("own"), ti.listOn(t, caller, foreign.String(), nil).ViewerScope)
}

// An attempt's detail needs mcp:write on every server its events name.
func TestConnectionActivity_AttemptDetailNeedsEveryServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.server
	member := ti.gateway(t, "member")
	second := ti.gateway(t, "second")

	// A gateway attempt that reached a member: its events name the gateway.
	viaGateway := ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, gateway, mcpconnectionattempts.AppDCR), someone(), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(member))
	require.False(t, ti.attemptFound(t, withServerWrite(t, ctx, gateway.String()), viaGateway))
	require.False(t, ti.attemptFound(t, withServerWrite(t, ctx, member.String()), viaGateway))
	gatewayAndMember := withServerWrite(t, ctx, gateway.String(), serverWrite(t, ctx, member.String()))
	require.True(t, ti.attemptFound(t, gatewayAndMember, viaGateway))
	// The gateway's own list shows its traffic, members included, to whoever
	// manages the gateway: a gateway manager configures its member list.
	res := ti.listOn(t, withServerWrite(t, ctx, gateway.String()), gateway.String(), nil)
	require.Equal(t, gen.ConnectionViewerScope("all"), res.ViewerScope)
	require.Len(t, res.Attempts, 1)
	require.Equal(t, member.String(), res.Attempts[0].Member.ID)

	// One attempt whose events name two gateways.
	person := someone()
	at := ti.now.Add(-time.Hour)
	id := uuid.New()
	var rows []mcpconnectionattempts.Row
	for i, server := range []uuid.UUID{gateway, second} {
		a := mcpconnectionattempts.AttemptAt(id, at, mcpconnectionattempts.GatewayScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR))
		row, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, i == 1, at.Add(time.Duration(i+1)*time.Second), mcpconnectionattempts.Subject(&person))
		require.NoError(t, err)
		rows = append(rows, row)
	}
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, rows))
	require.False(t, ti.attemptFound(t, withServerWrite(t, ctx, gateway.String()), id))
	require.False(t, ti.attemptFound(t, withServerWrite(t, ctx, second.String()), id))
	both := withServerWrite(t, ctx, gateway.String(), serverWrite(t, ctx, second.String()))
	require.True(t, ti.attemptFound(t, both, id))
}

// An exception on one server keeps a project-wide manager to their own
// attempts project-wide and on that server; other servers keep the server rule.
func TestConnectionActivity_ServerWriteException(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	kept := ti.server
	excluded := ti.gateway(t, "excluded")
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, kept, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, kept, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	onExcluded := ti.failOn(t, ti.org, ti.project, excluded, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	caller := withServerWrite(t, ctx, authz.WildcardResource, authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: excluded.String(), authz.SelectorKeyProjectID: authCtx.ProjectID.String()}))

	res, err := ti.service.ListAttempts(caller, ti.listPayload())
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Len(t, res.Attempts, 1)
	payload := ti.listPayload()
	payload.Filters = &gen.ConnectionAttemptFilters{ServerIds: []string{excluded.String()}}
	res, err = ti.service.ListAttempts(caller, payload)
	require.NoError(t, err)
	require.Empty(t, res.Attempts)
	require.Equal(t, gen.ConnectionViewerScope("own"), ti.listOn(t, caller, excluded.String(), nil).ViewerScope)
	require.False(t, ti.attemptFound(t, caller, onExcluded))
	require.Equal(t, gen.ConnectionViewerScope("all"), ti.listOn(t, caller, kept.String(), nil).ViewerScope)
	require.Empty(t, ti.listProblems(t, caller, nil, nil).Problems)
}

// A grant stored on the project id itself matches the project collection but
// covers no server, so it reads only the caller's own attempts.
func TestConnectionActivity_ProjectIDGrantCoversNoServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	caller := withServerWrite(t, ctx, ti.project.String())
	res, err := ti.service.ListAttempts(caller, ti.listPayload())
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Empty(t, res.Attempts)
	require.Empty(t, ti.listProblems(t, caller, nil, nil).Problems)
}

// An exception that names no project counts only when its server is in this
// project, or cannot be found.
func TestConnectionActivity_ExceptionsWithoutProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	otherProject, otherIssuer := ti.otherProject(t)
	foreign := ti.mcpServer(t, otherProject, otherIssuer, "foreign", "https://foreign.example.com/mcp")
	local := ti.gateway(t, "local")
	unprojected := func(resource string) authz.Grant {
		return authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: resource})
	}
	scopeWith := func(exception authz.Grant) gen.ConnectionViewerScope {
		t.Helper()
		res, err := ti.service.ListAttempts(withServerWrite(t, ctx, authz.WildcardResource, exception), ti.listPayload())
		require.NoError(t, err)
		return res.ViewerScope
	}
	require.Equal(t, gen.ConnectionViewerScope("all"), scopeWith(unprojected(foreign.String())), "an exception in another project changes nothing here")
	require.Equal(t, gen.ConnectionViewerScope("own"), scopeWith(unprojected(local.String())))
	require.Equal(t, gen.ConnectionViewerScope("own"), scopeWith(unprojected(uuid.NewString())), "an exception on an unknown server counts")
}

// The project's view of the organization gateway is named by its synthetic id.
func TestConnectionActivity_ProjectGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := orggateway.ProjectGatewayID(ti.org, ti.project)
	ti.failOn(t, ti.org, ti.project, gateway, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	require.Equal(t, gen.ConnectionViewerScope("all"), ti.listOn(t, withServerWrite(t, ctx, gateway.String()), gateway.String(), nil).ViewerScope)
	require.Equal(t, gen.ConnectionViewerScope("all"), ti.listOn(t, withServerWrite(t, ctx, authz.WildcardResource), gateway.String(), nil).ViewerScope)
	require.Equal(t, gen.ConnectionViewerScope("own"), ti.listOn(t, withServerWrite(t, ctx, ti.server.String()), gateway.String(), nil).ViewerScope)
}

// A person-delegated assistant turn reads no own attempts, but may open one on
// servers its person manages.
func TestConnectionActivity_DelegatedTurnAttemptDetail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	managed := ti.server
	other := ti.gateway(t, "other")
	onManaged := ti.failOn(t, ti.org, ti.project, managed, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	onOther := ti.failOn(t, ti.org, ti.project, other, someone(), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	turn := withServerWrite(t, ctx, managed.String())
	turn = contextvalues.SetAssistantPrincipal(turn, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
	turn = authz.WithPersonDelegatedAssistantTurn(turn)

	_, err := ti.service.ListAttempts(turn, ti.listPayload())
	requireOopsCode(t, err, oops.CodeForbidden)
	require.True(t, ti.attemptFound(t, turn, onManaged))
	require.False(t, ti.attemptFound(t, turn, onOther))
}
