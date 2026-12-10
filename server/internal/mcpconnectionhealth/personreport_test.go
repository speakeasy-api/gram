package mcpconnectionhealth_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	problemsrepo "github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestGetPersonReport_ReadsTheCallersOwnConnection(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withServerRead(t, ctx, authz.ScopeProjectRead)
	server := ti.mcpServer(t, ti.project, ti.issuer, "own-"+uuid.NewString()[:8], "https://mcp.example.com/own")
	me := urn.NewUserSubject(ti.userID)
	ref := ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR), me, time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR), urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeToolPermissionDenied)

	report, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.True(t, report.Self)
	require.False(t, report.ReadsAll)
	require.True(t, report.LoggingEnabled)
	require.Nil(t, report.Person)
	require.Len(t, report.Connections, 1, "only the caller's own attempts")
	require.Equal(t, ref, report.Connections[0].Reference)
	require.Equal(t, mcpconnectionattempts.CodeStaticKeyRejected.String(), report.Connections[0].Ending.Reason)
	require.Equal(t, "mcp", report.Server.Kind)

	byRef, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: ref})
	require.NoError(t, err)
	require.Len(t, byRef.Connections, 1, "an own attempt's reference reads the same connection")
}

// Without log:read, someone else's connection, or their attempt, is not visible.
func TestGetPersonReport_AnotherPersonNeedsLogRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "other-"+uuid.NewString()[:8], "https://mcp.example.com/other")
	otherID := "user-" + uuid.NewString()
	ref := ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR), urn.NewUserSubject(otherID), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected)

	member := withServerRead(t, ctx, authz.ScopeProjectRead)
	_, err := ti.service.GetPersonReport(member, mcpconnectionhealth.PersonQuery{ServerID: server, UserID: otherID, AttemptID: uuid.Nil})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrPersonNotVisible)
	_, err = ti.service.GetPersonReport(member, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: ref})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrAttemptNotAvailable)

	reader := withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	report, err := ti.service.GetPersonReport(reader, mcpconnectionhealth.PersonQuery{ServerID: server, UserID: otherID, AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.False(t, report.Self)
	require.True(t, report.ReadsAll)
	require.Len(t, report.Connections, 1)
	require.Equal(t, mcpconnectionhealth.DeadlinesNotPermitted, report.SignInsUnknown, "another person's deadlines need an organization administrator")
	require.Equal(t, mcpconnectionhealth.DeadlinesNotPermitted, report.ServicesUnknown)
}

func TestGetPersonReport_SaysLoggingIsOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withServerRead(t, ctx, authz.ScopeProjectRead)
	server := ti.mcpServer(t, ti.project, ti.issuer, "off-"+uuid.NewString()[:8], "https://mcp.example.com/off")
	ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR), urn.NewUserSubject(ti.userID), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.logsOn.Store(false)

	report, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.False(t, report.LoggingEnabled)
	require.Empty(t, report.Connections)
}

// The caller's own sign-in deadlines are read for a server whose sign-in serves only it.
func TestGetPersonReport_ReadsOwnDeadlines(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withServerRead(t, ctx, authz.ScopeProjectRead)
	_, own := ti.otherIssuerInProject(t)
	server := ti.mcpServer(t, ti.project, own, "dl-"+uuid.NewString()[:8], "https://mcp.example.com/dl")
	at := ti.now.Add(30 * 24 * time.Hour)
	ti.signIn(ctx, t, signInSpec{subject: urn.NewUserSubject(ti.userID), issuer: own, refresh: at, absolute: &at})

	report, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Empty(t, report.SignInsUnknown)
	require.Len(t, report.SignIns.SignIns, 1)

	// A sign-in that serves other servers too can't be tied to this one.
	shared := ti.mcpServer(t, ti.project, ti.issuer, "sh-"+uuid.NewString()[:8], "https://mcp.example.com/sh")
	ti.signIn(ctx, t, signInSpec{subject: urn.NewUserSubject(ti.userID), issuer: ti.issuer, refresh: at, absolute: &at})
	report, err = ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: shared, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Equal(t, mcpconnectionhealth.DeadlinesSharedSignIn, report.SignInsUnknown)
	require.Empty(t, report.SignIns.SignIns)
}

func TestGetPersonReport_UnknownServerIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead)
	_, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: uuid.New(), UserID: "", AttemptID: uuid.Nil})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrServerNotFound)
}

// A removed server is named only to people who read every connection log.
func TestGetPersonReport_ARemovedServerIsOnlyForLogReaders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	removed := ti.gateway(t, "Old tools")
	n, err := problemsrepo.New(ti.conn).SoftDeleteGatewayFixture(t.Context(), problemsrepo.SoftDeleteGatewayFixtureParams{ID: removed, ProjectID: ti.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	_, err = ti.service.GetPersonReport(withProjectGrants(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: removed, UserID: "", AttemptID: uuid.Nil})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrServerNotFound)
	report, err := ti.service.GetPersonReport(withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead), mcpconnectionhealth.PersonQuery{ServerID: removed, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.True(t, report.ServerDeleted)
}

// With logs off, an attempt reference is not looked up at all.
func TestGetPersonReport_AnAttemptWithLogsOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead)
	ti.logsOn.Store(false)
	report, err := ti.service.GetPersonReport(ctx, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: uuid.New()})
	require.NoError(t, err)
	require.False(t, report.LoggingEnabled)
	require.Nil(t, report.Server)
}

// A live MCP server the caller may not read is not found, whatever they ask.
func TestGetPersonReport_AnUnreadableServerIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "hidden-"+uuid.NewString()[:8], "https://mcp.example.com/hidden")
	_, err := ti.service.GetPersonReport(withProjectGrants(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrServerNotFound)
}

// A gateway the caller may not read is not found, as on the gateway's own page.
func TestGetPersonReport_AnUnreadableGatewayIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Hidden tools")
	_, err := ti.service.GetPersonReport(withProjectGrants(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrServerNotFound)
	report, err := ti.service.GetPersonReport(withServerRead(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Equal(t, "gateway", report.Server.Kind)
}

// A gateway member the caller is blocked from is left out of the gateway's report.
func TestGetPersonReport_HidesABlockedMember(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Tools")
	member := ti.mcpServer(t, ti.project, ti.issuer, "member-"+uuid.NewString()[:8], "https://mcp.example.com/member")
	ti.failOn(t, ti.org, ti.project, gateway, urn.NewUserSubject(ti.userID), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(member))
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	open := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()), authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource))
	report, err := ti.service.GetPersonReport(open, mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.False(t, report.ConnectionsHidden)
	require.True(t, slices.ContainsFunc(report.Connections, func(c mcpconnectionattempts.PersonConnection) bool { return c.MemberID == member.String() }))

	blocked := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()), authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeMCPBlockedRead, member.String()))
	report, err = ti.service.GetPersonReport(blocked, mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.True(t, report.ConnectionsHidden)
	for _, c := range report.Connections {
		require.NotEqual(t, member.String(), c.MemberID)
	}
	require.NotContains(t, report.Names, member.String())
}

// An attempt reference explains the person who received its ending, not the one who started it.
func TestGetPersonReport_AnAttemptIsTheEndingPersons(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "credit-"+uuid.NewString()[:8], "https://mcp.example.com/credit")
	starter, receiver := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	at := ti.now.Add(-time.Hour)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), at, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR))
	first, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.ResultAccepted, false, at.Add(time.Second), mcpconnectionattempts.Subject(&starter))
	require.NoError(t, err)
	last, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, true, at.Add(2*time.Second), mcpconnectionattempts.Subject(&receiver))
	require.NoError(t, err)
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, []mcpconnectionattempts.Row{first, last}))

	report, err := ti.service.GetPersonReport(withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead), mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: a.ID()})
	require.NoError(t, err)
	require.False(t, report.Self)
	require.Len(t, report.Connections, 1, "the receiver's connection holds the attempt")
	require.Equal(t, a.ID(), report.Connections[0].Reference)
}

// An attempt on the project's view of the Organization Gateway is explained like any gateway's.
func TestGetPersonReport_TheProjectGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := orggateway.ProjectGatewayID(ti.org, ti.project)
	ref := ti.failOn(t, ti.org, ti.project, gateway, urn.NewUserSubject(ti.userID), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	report, err := ti.service.GetPersonReport(withProjectGrants(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: ref})
	require.NoError(t, err)
	require.Equal(t, "Project Gateway", *report.Server.Name)
	require.Len(t, report.Connections, 1)
}

func (ti *testInstance) place(t *testing.T, gateway, member uuid.UUID) {
	t.Helper()
	_, err := metamcprepo.New(ti.conn).CreateMetaMCPMember(t.Context(), metamcprepo.CreateMetaMCPMemberParams{ProjectID: ti.project, MetaMcpServerID: gateway, McpServerID: member, SortOrder: 0})
	require.NoError(t, err)
}

func grantsOn(t *testing.T, ctx context.Context, grants ...authz.Grant) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return authztest.WithExactGrants(t, ctx, append(grants, authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()))...)
}

// Gateway read opens a member only while it is placed in the gateway; a former member needs its own read.
func TestGetPersonReport_GatewayReadOpensOnlyCurrentMembers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Tools")
	placed := ti.mcpServer(t, ti.project, ti.issuer, "placed-"+uuid.NewString()[:8], "https://mcp.example.com/placed")
	former := ti.mcpServer(t, ti.project, ti.issuer, "former-"+uuid.NewString()[:8], "https://mcp.example.com/former")
	ti.place(t, gateway, placed)
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, gateway, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(placed))
	ti.failOn(t, ti.org, ti.project, gateway, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(former))

	report, err := ti.service.GetPersonReport(grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, gateway.String())), mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.True(t, report.ConnectionsHidden)
	require.True(t, slices.ContainsFunc(report.Connections, func(c mcpconnectionattempts.PersonConnection) bool { return c.MemberID == placed.String() }))
	require.False(t, slices.ContainsFunc(report.Connections, func(c mcpconnectionattempts.PersonConnection) bool { return c.MemberID == former.String() }))
}

// In a report on a server, its connections through a gateway the caller is blocked from are left out.
func TestGetPersonReport_HidesRoutesThroughABlockedGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Tools")
	member := ti.mcpServer(t, ti.project, ti.issuer, "routed-"+uuid.NewString()[:8], "https://mcp.example.com/routed")
	ti.place(t, gateway, member)
	ti.failOn(t, ti.org, ti.project, gateway, urn.NewUserSubject(ti.userID), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(member))

	open, err := ti.service.GetPersonReport(grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource)), mcpconnectionhealth.PersonQuery{ServerID: member, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Len(t, open.Connections, 1)
	require.Equal(t, gateway.String(), open.Connections[0].ServerID)

	blocked, err := ti.service.GetPersonReport(grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeMCPBlockedRead, gateway.String())), mcpconnectionhealth.PersonQuery{ServerID: member, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Empty(t, blocked.Connections)
	require.True(t, blocked.ConnectionsHidden)
}

// A gateway's service deadlines come only from members the caller may see.
func TestGetPersonReport_ServiceOffersOfVisibleMembersOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Tools")
	visible := ti.mcpServer(t, ti.project, ti.issuer, "vis-"+uuid.NewString()[:8], "https://mcp.example.com/vis")
	blocked := ti.mcpServer(t, ti.project, ti.issuer, "blk-"+uuid.NewString()[:8], "https://mcp.example.com/blk")
	ti.place(t, gateway, visible)
	ti.place(t, gateway, blocked)
	shown, hidden := ti.serviceClient(ctx, t), ti.serviceClient(ctx, t)
	ti.offer(ctx, t, visible, shown)
	ti.offer(ctx, t, blocked, hidden)

	report, err := ti.service.GetPersonReport(grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeMCPBlockedRead, blocked.String())), mcpconnectionhealth.PersonQuery{ServerID: gateway, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	var offered []uuid.UUID
	for _, r := range report.Registrations {
		offered = append(offered, r.ID)
	}
	require.Contains(t, offered, shown)
	require.NotContains(t, offered, hidden)
}

// An attempt someone else started but the caller received is the caller's to follow.
func TestGetPersonReport_OwnReferenceRoundTrips(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "rt-"+uuid.NewString()[:8], "https://mcp.example.com/rt")
	starter, me := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject(ti.userID)
	at := ti.now.Add(-time.Hour)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), at, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR))
	first, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.ResultAccepted, false, at.Add(time.Second), mcpconnectionattempts.Subject(&starter))
	require.NoError(t, err)
	last, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, true, at.Add(2*time.Second), mcpconnectionattempts.Subject(&me))
	require.NoError(t, err)
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, []mcpconnectionattempts.Row{first, last}))

	member := withServerRead(t, ctx, authz.ScopeProjectRead)
	report, err := ti.service.GetPersonReport(member, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: a.ID()})
	require.NoError(t, err)
	require.True(t, report.Self)
	require.Len(t, report.Connections, 1)
}

// A reference whose ending names a gateway member the caller is blocked from reads as not kept.
func TestGetPersonReport_AReferenceToABlockedMember(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway := ti.gateway(t, "Tools")
	member := ti.mcpServer(t, ti.project, ti.issuer, "ref-"+uuid.NewString()[:8], "https://mcp.example.com/ref")
	ti.place(t, gateway, member)
	ref := ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, gateway, mcpconnectionattempts.AppDCR), urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeTunnelUnavailable, mcpconnectionattempts.Member(member))

	reader := grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeLogRead, ti.project.String()))
	report, err := ti.service.GetPersonReport(reader, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: ref})
	require.NoError(t, err)
	require.False(t, report.Self)

	blocked := grantsOn(t, ctx, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeLogRead, ti.project.String()), authz.NewGrant(authz.ScopeMCPBlockedRead, member.String()))
	_, err = ti.service.GetPersonReport(blocked, mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: ref})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrAttemptNotAvailable)
}
