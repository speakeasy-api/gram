package mcpconnectionhealth_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	problemsrepo "github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// One MCP server reached directly and through a gateway is one server, linked only for a caller who may open it.
func TestGetSuspectedProblem_CountsOneServerReachedTwoWays(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "notion", "https://notion.example.com/mcp")
	ti.failDirect(t, ti.project, server, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(server))

	reader := withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	listed := ti.listProblems(t, reader, nil, nil).Problems
	require.Len(t, listed, 1)
	detail := ti.getProblem(t, reader, listed[0].ID).Problem
	require.Len(t, detail.Servers, 2, "two paths")
	require.NotNil(t, detail.ServerCount)
	require.Equal(t, int64(1), *detail.ServerCount, "one server")
	require.NotNil(t, detail.ServerLink)
	require.Equal(t, server.String(), detail.ServerLink.ID)
	require.Equal(t, "notion", *detail.ServerLink.Name)

	noServerRead := ti.getProblem(t, withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead), listed[0].ID).Problem
	require.Equal(t, int64(1), *noServerRead.ServerCount)
	require.Nil(t, noServerRead.ServerLink, "no mcp:read on the server, so no link")
}

// The organization gateway's view of a project has no stored row: it is named as what it is and never linked.
func TestGetSuspectedProblem_NamesTheOrganizationGatewaysProjectView(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	orgIssuer := ti.organizationIssuer(t)
	ti.failPeople(t, orggateway.ProjectGatewayID(ti.org, ti.project), 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listFor(t, ctx, orgIssuer.ID)
	require.Len(t, listed, 1)
	res, err := ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: orgIssuer.ID.String(), ID: listed[0].ID, ServerID: nil})
	require.NoError(t, err)
	require.True(t, res.Found)
	require.Len(t, res.Problem.Servers, 1)
	require.Equal(t, "Project Gateway", *res.Problem.Servers[0].Server.Name)
	require.Equal(t, int64(1), *res.Problem.ServerCount)
	require.Nil(t, res.Problem.ServerLink)
}

// The Project Gateway is read by its derived id, which alone leaves out the sign-in's other attempts.
func TestListAttempts_ReadsTheProjectGatewayByItsDerivedID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	orgIssuer := ti.organizationIssuer(t)
	gatewayID := orggateway.ProjectGatewayID(ti.org, ti.project)
	gateway := gatewayID.String()
	ti.failPeople(t, gatewayID, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	for range 2 {
		ti.failOn(t, ti.org, ti.project, orggateway.GatewayID(ti.org), urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(orgIssuer.ID))
	}
	all, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{UserSessionIssuerID: orgIssuer.ID.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Len(t, all.Attempts, 4, "the other attempts are the sign-in's too")

	attempts, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{UserSessionIssuerID: orgIssuer.ID.String(), ServerID: &gateway, From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Len(t, attempts.Attempts, 2)
	for _, attempt := range attempts.Attempts {
		require.Equal(t, gateway, attempt.Server.ID)
		require.Equal(t, "Project Gateway", *attempt.Server.Name)
	}

	problems, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: orgIssuer.ID.String(), ServerID: &gateway, Part: nil})
	require.NoError(t, err)
	require.Len(t, problems.Problems, 1)
	require.Equal(t, int64(2), *problems.Problems[0].PeopleOnServerCount)
}

// organizationIssuer creates an MCP sign-in for the whole organization.
func (ti *testInstance) organizationIssuer(t *testing.T) usersessionsrepo.UserSessionIssuer {
	t.Helper()
	orgIssuer, err := usersessionsrepo.New(ti.conn).CreateOrganizationUserSessionIssuer(t.Context(), usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:     conv.ToPGText(ti.org),
		Slug:               "org-gateway-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Days: 0, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	return orgIssuer
}

// A removed gateway's failures leave the problem, and its recount: the chart and messages count only what is left.
func TestGetSuspectedProblem_LeavesRemovedGatewaysOutOfItsCounts(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	removed := ti.gateway(t, "Old tools")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	// A renewal that reached no server, so the problem's filters can name none.
	noServer := mcpconnectionattempts.ProviderSessionScope(ti.org, ti.project, mcpconnectionattempts.AppBackground)
	onGateway := mcpconnectionattempts.GatewayScope(ti.org, ti.project, removed, mcpconnectionattempts.AppDCR)
	for _, ago := range []time.Duration{30 * time.Hour, time.Hour} {
		ti.attemptAs(t, noServer, p, ago, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	for _, ago := range []time.Duration{3 * time.Hour, 2 * time.Hour, 90 * time.Minute} {
		ti.attemptAs(t, onGateway, p, ago, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError)
	}
	// Two more removed gateways with no open episode: one failure too old to be current, one still in its grace.
	stale, fresh := ti.gateway(t, "Older tools"), ti.gateway(t, "Newer tools")
	ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, stale, mcpconnectionattempts.AppDCR), p, 26*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError)
	ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, fresh, mcpconnectionattempts.AppDCR), p, time.Minute, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError)

	attempts := func() (int64, int64) {
		listed := ti.listProblems(t, ctx, nil, nil).Problems
		require.Len(t, listed, 1)
		d := ti.getProblem(t, ctx, listed[0].ID).Problem
		var messages, chart int64
		for _, m := range d.Messages {
			messages += m.Attempts
		}
		for _, b := range d.FailedPer10Minutes {
			chart += b.Attempts
		}
		require.Nil(t, d.ServerCount, "one failure reached no server")
		return messages, chart
	}
	messages, chart := attempts()
	require.Equal(t, int64(7), messages)
	require.Equal(t, int64(5), chart, "the chart covers the last 24 hours")

	for _, g := range []uuid.UUID{removed, stale, fresh} {
		n, err := problemsrepo.New(ti.conn).SoftDeleteGatewayFixture(t.Context(), problemsrepo.SoftDeleteGatewayFixtureParams{ID: g, ProjectID: ti.project})
		require.NoError(t, err)
		require.Equal(t, int64(1), n)
	}
	messages, chart = attempts()
	require.Equal(t, int64(2), messages, "removed gateways' attempts are not the problem's evidence, with or without an open episode")
	require.Equal(t, int64(1), chart)

	logs, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.now.Add(-48 * time.Hour).Format(time.RFC3339), To: ti.rangeTo(), Filters: nil, ServerID: nil, Cursor: nil, Limit: nil})
	require.NoError(t, err)
	var onRemoved int
	for _, row := range logs.Attempts {
		if row.Server != nil && row.Server.ID == removed.String() {
			onRemoved += int(row.Count)
		}
	}
	require.Equal(t, 3, onRemoved, "Connection Logs still shows them")
}

// Thousands of gateways removed long ago never reach the recount's query: only the removed ones
// among the servers its attempts reached are left out.
func TestGetSuspectedProblem_ManyRemovedGatewaysKeepTheRecountSmall(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	// Enough ids that naming every one would pass ClickHouse's 256 KiB query limit.
	require.NoError(t, problemsrepo.New(ti.conn).CreateRemovedGatewaysFixture(t.Context(), problemsrepo.CreateRemovedGatewaysFixtureParams{OrganizationID: ti.org, ProjectID: ti.project, Count: 8000}))

	removed := ti.gateway(t, "Old tools")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	noServer := mcpconnectionattempts.ProviderSessionScope(ti.org, ti.project, mcpconnectionattempts.AppBackground)
	for _, ago := range []time.Duration{30 * time.Hour, time.Hour} {
		ti.attemptAs(t, noServer, p, ago, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, removed, mcpconnectionattempts.AppDCR), p, 2*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError)
	n, err := problemsrepo.New(ti.conn).SoftDeleteGatewayFixture(t.Context(), problemsrepo.SoftDeleteGatewayFixtureParams{ID: removed, ProjectID: ti.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	d := ti.getProblem(t, ctx, listed[0].ID).Problem
	var messages int64
	for _, m := range d.Messages {
		messages += m.Attempts
	}
	require.Equal(t, int64(2), messages, "the one removed gateway its attempts reached is left out")
}

// More servers in the window than any list of names would hold, and a removed gateway among them:
// the removed one is still left out, with no cap.
func TestGetSuspectedProblem_LeavesOutARemovedGatewayAmongManyServers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	noServer := mcpconnectionattempts.ProviderSessionScope(ti.org, ti.project, mcpconnectionattempts.AppBackground)
	for _, ago := range []time.Duration{30 * time.Hour, time.Hour} {
		ti.attemptAs(t, noServer, p, ago, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	// 501 live servers the provider's attempts reached, written in one batch.
	rows := make([]mcpconnectionattempts.Row, 0, 501)
	for range 501 {
		at := ti.now.Add(-3 * time.Hour)
		a := mcpconnectionattempts.AttemptAt(uuid.New(), at, mcpconnectionattempts.ServerScope(ti.org, ti.project, uuid.New(), mcpconnectionattempts.AppDCR))
		row, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError, true, at.Add(time.Second), mcpconnectionattempts.Subject(&p), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
		require.NoError(t, err)
		rows = append(rows, row)
	}
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, rows))
	removed := ti.gateway(t, "Old tools")
	ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, removed, mcpconnectionattempts.AppDCR), p, 2*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderServerError)
	n, err := problemsrepo.New(ti.conn).SoftDeleteGatewayFixture(t.Context(), problemsrepo.SoftDeleteGatewayFixtureParams{ID: removed, ProjectID: ti.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	d := ti.getProblem(t, ctx, listed[0].ID).Problem
	var messages int64
	for _, m := range d.Messages {
		messages += m.Attempts
	}
	require.Equal(t, int64(2+501), messages, "every live server counts, the removed gateway does not")
}
