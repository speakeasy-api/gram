package mcpconnectionhealth_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// failOn writes one failed request by person on a gateway, ago before now.
func (ti *testInstance) failOn(t *testing.T, org string, project, gateway uuid.UUID, person urn.SessionSubject, ago time.Duration, code mcpconnectionattempts.Code, opts ...mcpconnectionattempts.Option) uuid.UUID {
	t.Helper()
	return ti.attemptAs(t, mcpconnectionattempts.GatewayScope(org, project, gateway, mcpconnectionattempts.AppDCR), person, ago, mcpconnectionattempts.StepMCPRequest, code, opts...)
}

// attemptAs writes one finished attempt by person on scope, ago before now.
func (ti *testInstance) attemptAs(t *testing.T, scope mcpconnectionattempts.Scope, person urn.SessionSubject, ago time.Duration, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) uuid.UUID {
	t.Helper()
	at := ti.now.Add(-ago)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), at, scope)
	row, err := mcpconnectionattempts.RowAt(a, step, what, true, at.Add(time.Second), append(opts, mcpconnectionattempts.Subject(&person))...)
	require.NoError(t, err)
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, []mcpconnectionattempts.Row{row}))
	return a.ID()
}

// provider creates another MCP authentication provider in the project with a gateway on it.
func (ti *testInstance) provider(t *testing.T, name string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(t.Context(), usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          ti.project,
		OrganizationID:     pgtype.Text{String: ti.org, Valid: true},
		Slug:               "other-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 0, Days: 14, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	gateway, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(t.Context(), metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      ti.org,
		ProjectID:           ti.project,
		Name:                name,
		UserSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true},
		Visibility:          "private",
	})
	require.NoError(t, err)
	return issuer.ID, gateway.ID
}

// failPeople has n new people fail on a gateway with code, ago before now.
func (ti *testInstance) failPeople(t *testing.T, gateway uuid.UUID, n int, ago time.Duration, code mcpconnectionattempts.Code) []urn.SessionSubject {
	t.Helper()
	people := make([]urn.SessionSubject, n)
	for i := range people {
		people[i] = urn.NewUserSubject("user-" + uuid.NewString())
		ti.failOn(t, ti.org, ti.project, gateway, people[i], ago, code)
	}
	return people
}

// gateway creates another gateway on the provider.
func (ti *testInstance) gateway(t *testing.T, name string) uuid.UUID {
	t.Helper()
	server, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(t.Context(), metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      ti.org,
		ProjectID:           ti.project,
		Name:                name,
		UserSessionIssuerID: uuid.NullUUID{UUID: ti.issuer, Valid: true},
		Visibility:          "private",
	})
	require.NoError(t, err)
	return server.ID
}

func (ti *testInstance) listProblems(t *testing.T, ctx context.Context, serverID *string, part *gen.SuspectedProblemPart) *gen.ListSuspectedProblemsResult {
	t.Helper()
	res, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: serverID, Part: part})
	require.NoError(t, err)
	return res
}

func (ti *testInstance) getProblem(t *testing.T, ctx context.Context, id string) *gen.GetSuspectedProblemResult {
	t.Helper()
	res, err := ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: id})
	require.NoError(t, err)
	return res
}

func TestListSuspectedProblems_ListsTheProvidersProblems(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	res := ti.listProblems(t, ctx, nil, nil)
	require.True(t, res.LoggingEnabled)
	require.Len(t, res.Problems, 1)
	p := res.Problems[0]
	require.Equal(t, gen.SuspectedProblemRule("same_server"), p.Rule)
	require.Equal(t, gen.SuspectedProblemPart("service"), p.Part)
	require.Equal(t, "server", p.Scope.Kind)
	require.Equal(t, "Linear", p.Scope.Name)
	require.Equal(t, int64(2), p.PeopleCount)
	require.Nil(t, p.PeopleOnServerCount)
	require.Equal(t, "2 people can't connect to Linear", p.Headline)
	require.Equal(t, "The server, or the API one of its tools calls, rejected the credential saved for it.", p.Fact)
}

func TestListSuspectedProblems_ListsWhatEachPersonFixesLast(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	for range 7 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		ti.servedPerson(t, ti.server, person, 3*24*time.Hour)
		ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR), person, time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInvalidRemoteSession)
	}
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, ti.server, me, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, ti.server, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	res := ti.listProblems(t, ctx, nil, nil)
	require.Len(t, res.Problems, 2)
	admin := res.Problems[0]
	require.Equal(t, int64(1), admin.PeopleCount, "one person's problem an admin fixes comes before seven people's that each fixes")
	require.Equal(t, new(gen.SuspectedProblemWhoFixes("admin")), admin.WhoFixes)
	connect := res.Problems[1]
	require.Equal(t, int64(7), connect.PeopleCount)
	require.Equal(t, new(gen.SuspectedProblemWhoFixes("person")), connect.WhoFixes)
	require.Equal(t, "Connections to Linear stopped working for 7 people", connect.Headline)
	require.Equal(t, "Each of these people had calls to Linear work in the 7 days before. Now some of their calls find no usable account connection. An admin may want to look.", connect.Fact)

	got := ti.getProblem(t, ctx, connect.ID)
	require.True(t, got.Found)
	require.Equal(t, new(gen.SuspectedProblemWhoFixes("person")), got.Problem.WhoFixes)
	require.True(t, got.Problem.StoppedConnections)
	other := ti.getProblem(t, ctx, res.Problems[0].ID)
	require.True(t, other.Found)
	require.False(t, other.Problem.StoppedConnections)
}

// servedPerson writes a request by person over their own service sign-in that the gateway answered ago before now.
func (ti *testInstance) servedPerson(t *testing.T, gateway uuid.UUID, person urn.SessionSubject, ago time.Duration) {
	t.Helper()
	ti.servedOver(t, gateway, uuid.Nil, person, uuid.New(), ago)
}

// A missing account connection is listed only for 2 or more people on one server who had it working in the 7 days before.
func TestListSuspectedProblems_MissingConnectionNeedsRecentUse(t *testing.T) {
	t.Parallel()
	// Each person first failed 30 hours ago, past the one-person wait, and again an hour ago.
	const failedAgo = 30 * time.Hour
	week := 7 * 24 * time.Hour
	cases := []struct {
		name     string
		answered []time.Duration // per person, how long before now the server last answered them; 0 for never
		listed   bool
	}{
		{"never connected", []time.Duration{0, 0, 0}, false},
		{"expired after not being used for a while", []time.Duration{failedAgo + week + time.Minute, failedAgo + week + time.Minute}, false},
		{"one person refused while in recent use", []time.Duration{failedAgo + 24*time.Hour}, false},
		{"two people refused while in recent use", []time.Duration{failedAgo + 24*time.Hour, failedAgo + week - time.Minute}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			for _, answered := range tc.answered {
				person := urn.NewUserSubject("user-" + uuid.NewString())
				if answered > 0 {
					ti.servedPerson(t, ti.server, person, answered)
				}
				ti.failOn(t, ti.org, ti.project, ti.server, person, failedAgo, mcpconnectionattempts.CodeInvalidRemoteSession)
				ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession)
			}
			res := ti.listProblems(t, ctx, nil, nil)
			if !tc.listed {
				require.Empty(t, res.Problems)
				return
			}
			require.Len(t, res.Problems, 1)
			require.Equal(t, gen.SuspectedProblemRule("same_server"), res.Problems[0].Rule)
			require.Equal(t, int64(len(tc.answered)), res.Problems[0].PeopleCount)
			require.Equal(t, "Connections to Linear stopped working for 2 people", res.Problems[0].Headline)
			require.Equal(t, "Each of these people had calls to Linear work in the 7 days before. Now some of their calls find no usable account connection. An admin may want to look.", res.Problems[0].Fact)
		})
	}
}

// An answer on another of a person's connections after the failure does not hide the one before it.
func TestListSuspectedProblems_MissingConnectionKeepsEvidenceBeforeTheFailure(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	failed, working, member := uuid.New(), uuid.New(), uuid.New()
	for range 2 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		ti.servedOver(t, ti.server, member, person, failed, 2*24*time.Hour)
		ti.servedOver(t, ti.server, member, person, working, 10*time.Minute)
		ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(failed))
	}
	res := ti.listProblems(t, ctx, nil, nil)
	require.Len(t, res.Problems, 1)
	require.Equal(t, int64(2), res.Problems[0].PeopleCount)
}

// A refused refresh at a gateway counts on the member its service connection was answered on, so two people on different members are not one problem.
func TestListSuspectedProblems_GatewayRefreshesGroupByTheirMember(t *testing.T) {
	t.Parallel()
	for _, sameMember := range []bool{false, true} {
		t.Run(fmt.Sprintf("same member %v", sameMember), func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			members := []uuid.UUID{uuid.New(), uuid.New()}
			if sameMember {
				members[1] = members[0]
			}
			for _, member := range members {
				person := urn.NewUserSubject("user-" + uuid.NewString())
				client := uuid.New()
				ti.servedOver(t, ti.server, member, person, client, 2*24*time.Hour)
				ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR), person, time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			}
			got := ti.listProblems(t, ctx, nil, nil).Problems
			if !sameMember {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, int64(2), got[0].PeopleCount)
		})
	}
}

// A refused renewal, the app then told to reconnect, and requests finding no connection are one problem, listed as the renewal.
func TestListSuspectedProblems_FollowOnFailuresJoinTheRefusedRenewal(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	member := uuid.New()
	gateway := mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR)
	for range 2 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		client := uuid.New()
		ti.servedOver(t, ti.server, member, person, client, 2*24*time.Hour)
		ti.attemptAs(t, gateway, person, 3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
		ti.attemptAs(t, gateway, person, 2*time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired)
		ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.Member(member), mcpconnectionattempts.RemoteSessionClient(client))
	}
	got := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, got, 1)
	require.Equal(t, int64(2), got[0].PeopleCount)
	require.Equal(t, new(gen.SuspectedProblemWhoFixes("person")), got[0].WhoFixes)
	require.True(t, strings.HasSuffix(got[0].Headline, "stopped working for 2 people"), got[0].Headline)
	detail := ti.getProblem(t, ctx, got[0].ID)
	require.True(t, detail.Found)
	require.True(t, detail.Problem.StoppedConnections)
}

// directChain writes, for 2 people on a new direct server they used 2 days ago over client, the steps each person takes, oldest first.
func (ti *testInstance) directChain(t *testing.T, steps func(person urn.SessionSubject, at func(ago time.Duration, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option), client uuid.UUID)) {
	t.Helper()
	server := uuid.New()
	scope := mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR)
	for range 2 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		client := uuid.New()
		require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
			OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "mcp", ServerID: server.String(), MemberID: "",
			SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
			RemoteSessionClientID: client.String(), ServedAt: ti.now.Add(-2 * 24 * time.Hour), AnsweredAt: ti.now.Add(-2 * 24 * time.Hour),
		}}))
		steps(person, func(ago time.Duration, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
			ti.attemptAs(t, scope, person, ago, step, what, append(opts, mcpconnectionattempts.UserSessionIssuer(ti.issuer))...)
		}, client)
	}
}

// observedChain writes, for two people on one server they used 2 days ago, a refused renewal, then a request finding
// no connection, then the app told to reconnect as the newest row, naming the connection when namesClient.
func (ti *testInstance) observedChain(t *testing.T, ctx context.Context, namesClient bool) {
	t.Helper()
	server := uuid.New()
	scope := mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR)
	type person struct {
		subject urn.SessionSubject
		client  uuid.UUID
	}
	var people []person
	for range 2 {
		p := person{subject: urn.NewUserSubject("user-" + uuid.NewString()), client: uuid.New()}
		people = append(people, p)
		require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
			OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "mcp", ServerID: server.String(), MemberID: "",
			SubjectURN: p.subject.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
			RemoteSessionClientID: p.client.String(), ServedAt: ti.now.Add(-2 * 24 * time.Hour), AnsweredAt: ti.now.Add(-2 * 24 * time.Hour),
		}}))
		ti.attemptAs(t, scope, p.subject, 3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(p.client), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
		ti.attemptAs(t, scope, p.subject, 2*time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(p.client), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	stopped := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, stopped, 1)

	for _, p := range people {
		opts := []mcpconnectionattempts.Option{mcpconnectionattempts.UserSessionIssuer(ti.issuer)}
		if namesClient {
			opts = append(opts, mcpconnectionattempts.RemoteSessionClient(p.client))
		}
		ti.attemptAs(t, scope, p.subject, time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, opts...)
	}
	got := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, got, 1, "the reconnects join the stopped connections")
	require.Equal(t, stopped[0].ID, got[0].ID, "the stopped-connections problem keeps its key")
	require.Equal(t, int64(2), got[0].PeopleCount)
	require.Equal(t, stopped[0].Headline, got[0].Headline)
	detail := ti.getProblem(t, ctx, got[0].ID)
	require.True(t, detail.Found)
	require.True(t, detail.Problem.StoppedConnections)
}

// The observed chain, with the app told to reconnect last, stays the stopped-connections problem under its own key.
func TestListSuspectedProblems_ObservedChainEndingOnReconnectKeepsTheStoppedProblem(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	// The inbound refusal row names no service connection (TestInboundRefresh_UpstreamReconnect).
	ti.observedChain(t, ctx, false)
}

// Real attempt rows on a direct server: a refused renewal explains what follows it only when the service refused it in the open run.
func TestListSuspectedProblems_FollowOnsOnADirectServer(t *testing.T) {
	t.Parallel()
	type at = func(time.Duration, mcpconnectionattempts.Step, mcpconnectionattempts.Happened, ...mcpconnectionattempts.Option)
	reconnect := func(step at) {
		step(2*time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
	}
	cases := []struct {
		name     string
		steps    func(person urn.SessionSubject, step at, client uuid.UUID)
		problems int
	}{
		{"refused, then told to reconnect, then no connection", func(_ urn.SessionSubject, step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			reconnect(step)
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1},
		{"refused in the middle of a run that opened on an outage", func(_ urn.SessionSubject, step at, client uuid.UUID) {
			step(5*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeProviderUnreachable, mcpconnectionattempts.RemoteSessionClient(client))
			step(4*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			reconnect(step)
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1},
		{"told to reconnect, then no connection, with no refusal", func(_ urn.SessionSubject, step at, client uuid.UUID) {
			step(5*time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			step(3*time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
			reconnect(step)
		}, 2},
		{"refused, then renewed, then no connection", func(_ urn.SessionSubject, step at, client uuid.UUID) {
			step(6*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			step(5*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.ResultRefreshed, mcpconnectionattempts.RemoteSessionClient(client))
			step(3*time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
			reconnect(step)
		}, 2},
		{"refused on one service connection, told to reconnect on another", func(_ urn.SessionSubject, step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(uuid.New()))
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			ti.directChain(t, func(person urn.SessionSubject, step func(time.Duration, mcpconnectionattempts.Step, mcpconnectionattempts.Happened, ...mcpconnectionattempts.Option), client uuid.UUID) {
				tc.steps(person, step, client)
			})
			got := ti.listProblems(t, ctx, nil, nil).Problems
			require.Len(t, got, tc.problems)
			for _, p := range got {
				require.Equal(t, int64(2), p.PeopleCount)
			}
		})
	}
}

// Real attempt rows: a renewal refused with invalid_grant is an expired sign-in and lists nothing, up to the person's next sign-in.
// legacyReconnect is the cause an app told to reconnect over an expired stored grant was recorded with
// before rows named the connection and recorded the refused renewal.
var legacyReconnect = mcpconnectionattempts.Cause("grant_unusable")

func TestListSuspectedProblems_ExpiredSignInsUntilTheNextSignIn(t *testing.T) {
	t.Parallel()
	type at = func(time.Duration, mcpconnectionattempts.Step, mcpconnectionattempts.Happened, ...mcpconnectionattempts.Option)
	cases := []struct {
		name     string
		steps    func(step at, client uuid.UUID)
		problems int
		since    time.Duration
	}{
		{"expired, then told to reconnect, then no connection", func(step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 0, 0},
		{"expired, then signing in again fails", func(step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderOAuthInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1, 0},
		{"expired, then signing in again fails, then no connection", func(step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderOAuthInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1, 2 * time.Hour},
		{"expired, then signed in again, then no connection", func(step at, client uuid.UUID) {
			step(3*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.ResultSignedIn, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			ti.directChain(t, func(_ urn.SessionSubject, step func(time.Duration, mcpconnectionattempts.Step, mcpconnectionattempts.Happened, ...mcpconnectionattempts.Option), client uuid.UUID) {
				tc.steps(step, client)
			})
			got := ti.listProblems(t, ctx, nil, nil).Problems
			require.Len(t, got, tc.problems)
			for _, p := range got {
				require.Equal(t, int64(2), p.PeopleCount)
				if tc.since != 0 {
					require.Equal(t, ti.now.Add(-tc.since).Add(time.Second).UTC().Format(time.RFC3339Nano), p.Since, "the run starts again at the new sign-in")
				}
			}
		})
	}
}

// Real attempt rows: an expiry explains its follow-ons when the background renewal found it, or once its refusal is older than the day a failure stays listed.
// expiryScopes are a server as two apps reach it, and the background renewal.
type expiryScopes struct{ server, otherApp, background, orgBackground mcpconnectionattempts.Scope }

func TestListSuspectedProblems_ExpiredSignInsFoundElsewhere(t *testing.T) {
	t.Parallel()
	type at = func(time.Duration, mcpconnectionattempts.Scope, mcpconnectionattempts.Step, mcpconnectionattempts.Happened, ...mcpconnectionattempts.Option)
	cases := []struct {
		name     string
		steps    func(step at, on expiryScopes, client uuid.UUID)
		problems int
	}{
		{"the background renewal refused, then requests find no connection and the app is told to reconnect", func(step at, on expiryScopes, client uuid.UUID) {
			step(3*time.Hour, on.background, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, on.server, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
		}, 0},
		{"the background renewal of an organization connection refused, then the app is told to reconnect", func(step at, on expiryScopes, client uuid.UUID) {
			step(3*time.Hour, on.orgBackground, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
		}, 0},
		{"the app is told to reconnect, stamped with a refusal older than the read", func(step at, on expiryScopes, client uuid.UUID) {
			step(time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired,
				mcpconnectionattempts.RemoteSessionClient(client), mcpconnectionattempts.Cause(mcpconnectionattempts.CauseRenewalRefused))
		}, 0},
		{"the background renewal refused for another reason", func(step at, on expiryScopes, client uuid.UUID) {
			step(3*time.Hour, on.background, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, mcpconnectionattempts.RemoteSessionClient(client))
			step(2*time.Hour, on.server, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1},
		{"the background renewal refused, then the app is told to reconnect on a server that answered over that connection", func(step at, on expiryScopes, client uuid.UUID) {
			step(3*time.Hour, on.background, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
		}, 0},
		{"refused two days ago, the app still told to reconnect", func(step at, on expiryScopes, client uuid.UUID) {
			step(48*time.Hour, on.server, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(47*time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
			step(time.Hour, on.server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
		}, 0},
		{"refused, a new sign-in from another app failed two days ago, requests still find no connection", func(step at, on expiryScopes, client uuid.UUID) {
			step(72*time.Hour, on.server, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(48*time.Hour, on.otherApp, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderOAuthInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
			step(time.Hour, on.server, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(client))
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			serverID := uuid.New()
			on := expiryScopes{
				server:        mcpconnectionattempts.ServerScope(ti.org, ti.project, serverID, mcpconnectionattempts.AppDCR),
				otherApp:      mcpconnectionattempts.ServerScope(ti.org, ti.project, serverID, mcpconnectionattempts.AppUnverified),
				background:    mcpconnectionattempts.ProviderSessionScope(ti.org, ti.project, mcpconnectionattempts.AppBackground),
				orgBackground: mcpconnectionattempts.ProviderSessionScope(ti.org, uuid.Nil, mcpconnectionattempts.AppBackground),
			}
			for range 2 {
				person := urn.NewUserSubject("user-" + uuid.NewString())
				client := uuid.New()
				require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
					OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "mcp", ServerID: serverID.String(), MemberID: "",
					SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
					RemoteSessionClientID: client.String(), ServedAt: ti.now.Add(-4 * 24 * time.Hour), AnsweredAt: ti.now.Add(-4 * 24 * time.Hour),
				}}))
				tc.steps(func(ago time.Duration, scope mcpconnectionattempts.Scope, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
					ti.attemptAs(t, scope, person, ago, step, what, append(opts, mcpconnectionattempts.UserSessionIssuer(ti.issuer))...)
				}, on, client)
			}
			got := ti.listProblems(t, ctx, nil, nil).Problems
			require.Len(t, got, tc.problems)
			for _, p := range got {
				require.Equal(t, int64(2), p.PeopleCount)
			}
		})
	}
}

// Only failures from the person's new sign-in on make the current run: the reconnect before it is the expiry's, so one person two hours into it is not yet a problem.
func TestListSuspectedProblems_ARunAfterANewSignInStartsThere(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	server := mcpconnectionattempts.ServerScope(ti.org, ti.project, uuid.New(), mcpconnectionattempts.AppDCR)
	person, client := urn.NewUserSubject("user-"+uuid.NewString()), uuid.New()
	step := func(ago time.Duration, scope mcpconnectionattempts.Scope, s mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
		ti.attemptAs(t, scope, person, ago, s, what, append(opts, mcpconnectionattempts.UserSessionIssuer(ti.issuer))...)
	}
	step(48*time.Hour, mcpconnectionattempts.ProviderSessionScope(ti.org, ti.project, mcpconnectionattempts.AppBackground), mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
	step(47*time.Hour, server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
	step(2*time.Hour, server, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderOAuthInvalidGrant, mcpconnectionattempts.RemoteSessionClient(client))
	step(time.Hour, server, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, legacyReconnect)
	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems)
}

// A refusal at a gateway names the connection but no member; the member's later missing connection on that connection is its follow-on, however old the refusal.
func TestListSuspectedProblems_AGatewayExpiryExplainsItsMembersFollowOns(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	gateway := mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR)
	member := uuid.New()
	for range 2 {
		person, client := urn.NewUserSubject("user-"+uuid.NewString()), uuid.New()
		ti.servedOver(t, ti.server, member, person, client, 4*24*time.Hour)
		ti.attemptAs(t, gateway, person, 48*time.Hour, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant,
			mcpconnectionattempts.RemoteSessionClient(client), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
		ti.attemptAs(t, gateway, person, time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession,
			mcpconnectionattempts.Member(member), mcpconnectionattempts.RemoteSessionClient(client), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems)
}

// servedOver writes a request by person over one service connection that the gateway, or its member when not nil, answered ago before now.
func (ti *testInstance) servedOver(t *testing.T, gateway, member uuid.UUID, person urn.SessionSubject, client uuid.UUID, ago time.Duration) {
	t.Helper()
	memberID := ""
	if member != uuid.Nil {
		memberID = member.String()
	}
	require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
		OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "meta", ServerID: gateway.String(), MemberID: memberID,
		SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
		RemoteSessionClientID: client.String(), ServedAt: ti.now.Add(-ago), AnsweredAt: ti.now.Add(-ago),
	}}))
}

// Calls answered over a shared credential, not the person's own sign-in, are not their account connection working.
func TestListSuspectedProblems_MissingConnectionIgnoresSharedCredentials(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	for range 2 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
			OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "meta", ServerID: ti.server.String(), MemberID: uuid.NewString(),
			SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
			RemoteSessionClientID: "", ServedAt: ti.now.Add(-2 * 24 * time.Hour), AnsweredAt: ti.now.Add(-2 * 24 * time.Hour),
		}}))
		ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession)
	}
	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems)
}

// A refusal through a gateway member counts calls the person made to the same MCP server directly.
func TestListSuspectedProblems_MissingConnectionCountsCallsToTheServerByAnyRoute(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	member := uuid.New()
	for range 2 {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
			OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "mcp", ServerID: member.String(), MemberID: "",
			SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
			RemoteSessionClientID: uuid.NewString(), ServedAt: ti.now.Add(-2 * 24 * time.Hour), AnsweredAt: ti.now.Add(-2 * 24 * time.Hour),
		}}))
		ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.Member(member))
	}
	got := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, got, 1)
	require.Equal(t, int64(2), got[0].PeopleCount)
}

// A failure at the gateway alone counts a member's earlier answer only over the same service connection.
func TestListSuspectedProblems_MissingConnectionAtGatewayMatchesMemberByServiceConnection(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprintf("same service connection %v", same), func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
			member := uuid.New()
			for range 2 {
				person := urn.NewUserSubject("user-" + uuid.NewString())
				used, failed := uuid.New(), uuid.New()
				if same {
					failed = used
				}
				require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
					OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "meta", ServerID: ti.server.String(), MemberID: member.String(),
					SubjectURN: person.String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "",
					RemoteSessionClientID: used.String(), ServedAt: ti.now.Add(-2 * 24 * time.Hour), AnsweredAt: ti.now.Add(-2 * 24 * time.Hour),
				}}))
				ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeInvalidRemoteSession, mcpconnectionattempts.RemoteSessionClient(failed))
			}
			got := ti.listProblems(t, ctx, nil, nil).Problems
			if !same {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, int64(2), got[0].PeopleCount)
		})
	}
}

// A stopped-connections problem found on both sign-ins stays on the Speakeasy sign-in list under the same id.
func TestListSuspectedProblems_MixedStoppedConnectionsStayOnTheSignInList(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	speakeasy := new(gen.SuspectedProblemPart("speakeasy"))
	fail := func(step mcpconnectionattempts.Step) {
		person := urn.NewUserSubject("user-" + uuid.NewString())
		ti.servedPerson(t, ti.server, person, 3*24*time.Hour)
		ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR), person, time.Hour, step, mcpconnectionattempts.CodeInvalidRemoteSession)
	}
	fail(mcpconnectionattempts.StepInboundToken)
	fail(mcpconnectionattempts.StepInboundToken)
	before := ti.listProblems(t, ctx, nil, speakeasy).Problems
	require.Len(t, before, 1)

	fail(mcpconnectionattempts.StepMCPRequest)
	after := ti.listProblems(t, ctx, nil, speakeasy).Problems
	require.Len(t, after, 1)
	require.Equal(t, before[0].ID, after[0].ID)
	require.Equal(t, int64(3), after[0].PeopleCount)
	require.Len(t, ti.listProblems(t, ctx, nil, new(gen.SuspectedProblemPart("service"))).Problems, 1)
}

func TestListSuspectedProblems_FiltersByPart(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeInvalidBearerToken)

	require.Len(t, ti.listProblems(t, ctx, nil, nil).Problems, 2)
	speakeasy := ti.listProblems(t, ctx, nil, new(gen.SuspectedProblemPart("speakeasy"))).Problems
	require.Len(t, speakeasy, 1)
	require.Equal(t, "2 people can't sign in to Linear", speakeasy[0].Headline)
	service := ti.listProblems(t, ctx, nil, new(gen.SuspectedProblemPart("service"))).Problems
	require.Len(t, service, 1)
	require.Equal(t, gen.SuspectedProblemPart("service"), service[0].Part)
}

func TestListSuspectedProblems_FiltersByServerAndCountsItsPeople(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	other := ti.gateway(t, "GitHub")
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	onIt := ti.listProblems(t, ctx, new(ti.server.String()), nil).Problems
	require.Len(t, onIt, 1)
	require.Equal(t, int64(2), *onIt[0].PeopleOnServerCount)
	require.Empty(t, ti.listProblems(t, ctx, new(other.String()), nil).Problems)
}

func TestListSuspectedProblems_NeverShowsAnotherProjectOrOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	for range 2 {
		ti.failOn(t, ti.org, uuid.New(), ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, "org-"+uuid.NewString(), ti.project, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	ti.failPeople(t, ti.server, 1, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems, "one person here, the rest elsewhere")
}

func TestSuspectedProblems_WithoutLogReadAreEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	admin := withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	member := withProjectGrants(t, ctx, authz.ScopeProjectRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	listed := ti.listProblems(t, admin, nil, nil).Problems
	require.Len(t, listed, 1)

	require.Equal(t, gen.ConnectionViewerScope("all"), ti.listProblems(t, admin, nil, nil).ViewerScope)
	res := ti.listProblems(t, member, nil, nil)
	require.True(t, res.LoggingEnabled)
	require.Equal(t, gen.ConnectionViewerScope("own"), res.ViewerScope)
	require.Empty(t, res.Problems)
	got := ti.getProblem(t, member, listed[0].ID)
	require.Equal(t, gen.ConnectionViewerScope("own"), got.ViewerScope)
	require.False(t, got.Found)
	require.Nil(t, got.Problem)
}

func TestSuspectedProblems_SayLoggingIsOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProblems(t, ctx, nil, nil).Problems[0].ID
	ti.logsOn.Store(false)

	res := ti.listProblems(t, ctx, nil, nil)
	require.False(t, res.LoggingEnabled)
	require.Empty(t, res.Problems)
	got := ti.getProblem(t, ctx, id)
	require.False(t, got.LoggingEnabled)
	require.False(t, got.Found)
}

func TestSuspectedProblems_CheckTheProviderWhenLoggingIsOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.logsOn.Store(false)

	_, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: "not-a-uuid", ServerID: nil, Part: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: uuid.NewString(), ServerID: nil, Part: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: uuid.NewString(), ID: "x", ServerID: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestSuspectedProblems_NotFoundWhenTheFlagIsOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.flags.targetOrganizations()

	_, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: nil, Part: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: "x", ServerID: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestGetSuspectedProblem_UnknownOrClearedIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	people := ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeInvalidBearerToken)
	id := ti.listProblems(t, ctx, nil, nil).Problems[0].ID
	require.True(t, ti.getProblem(t, ctx, id).Found)
	require.False(t, ti.getProblem(t, ctx, "not-a-problem").Found)

	ti.insert(t, ti.org, ti.project, ti.now.Add(-time.Minute), mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.ResultCodeIssued, mcpconnectionattempts.Subject(&people[0]))
	got := ti.getProblem(t, ctx, id)
	require.True(t, got.LoggingEnabled)
	require.False(t, got.Found, "one person signed in since, so the problem cleared")
}

func TestGetSuspectedProblem_FiltersOpenExactlyItsAttempts(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	other := ti.gateway(t, "GitHub")
	p1, p2 := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	want := []string{
		ti.failOn(t, ti.org, ti.project, ti.server, p1, 2*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected).String(),
		ti.failOn(t, ti.org, ti.project, ti.server, p2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected).String(),
	}
	// Noise: the same person failing another way, and someone else failing the same way elsewhere.
	ti.failOn(t, ti.org, ti.project, ti.server, p1, 30*time.Minute, mcpconnectionattempts.CodeInvalidBearerToken)
	ti.failOn(t, ti.org, ti.project, other, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	// A success, a run that ended before the problem began, a gateway member, another project.
	ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR), p1, 20*time.Minute, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.ResultCodeIssued)
	ti.failOn(t, ti.org, ti.project, ti.server, p2, 5*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
		OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "meta", ServerID: ti.server.String(), MemberID: "", SubjectURN: p2.String(),
		AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: "", RemoteSessionClientID: "", ServedAt: ti.now.Add(-4 * time.Hour), AnsweredAt: ti.now.Add(-4 * time.Hour),
	}}))
	ti.failOn(t, ti.org, ti.project, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.Member(uuid.New()))
	ti.failOn(t, ti.org, uuid.New(), ti.server, p1, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	f := got.Problem.Filters
	require.Equal(t, []gen.ConnectionOutcome{"failed"}, f.Outcomes)
	require.Equal(t, []string{ti.server.String()}, f.ServerIds)
	require.ElementsMatch(t, []string{p1.String(), p2.String()}, f.People)
	require.Equal(t, []string{mcpconnectionattempts.CodeStaticKeyRejected.String()}, f.Reasons)

	rows, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{
		UserSessionIssuerID: ti.issuer.String(),
		From:                f.From,
		To:                  ti.rangeTo(),
		Filters: &gen.ConnectionAttemptFilters{
			Outcomes: f.Outcomes, Steps: f.Steps, ServerIds: f.ServerIds, MemberIds: f.MemberIds, People: f.People,
			Networks: f.Networks, Apps: f.Apps, AppVersions: f.AppVersions, Reasons: f.Reasons, Services: f.Services,
		},
	})
	require.NoError(t, err)
	var ids []string
	for _, r := range rows.Attempts {
		ids = append(ids, r.ID)
	}
	require.ElementsMatch(t, want, ids)

	d := got.Problem
	require.Len(t, d.Messages, 1)
	require.Equal(t, int64(2), d.Messages[0].Attempts)
	require.Equal(t, "The server rejected the saved key.", d.Messages[0].Message)
	require.NotNil(t, d.Messages[0].AdminMessage)
	require.Len(t, d.Servers, 1)
	require.Equal(t, "Linear", *d.Servers[0].Server.Name)
	require.Equal(t, int64(2), d.PeopleTotal)
	require.Len(t, d.People, 2)
	require.Equal(t, p1.String(), d.People[0].Person.SubjectUrn, "earliest failure first")
	require.Nil(t, d.Source, "a saved key rejection names no single party")
	var failed int64
	for _, b := range d.FailedPer10Minutes {
		failed += b.Attempts
	}
	require.Equal(t, int64(2), failed)
	require.False(t, d.CountsWidened)
}

func TestGetSuspectedProblem_CapsPeople(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 51, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	require.Nil(t, listed[0].Filters.People, "51 people are over the filter's cap")
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.Len(t, got.Problem.People, 50)
	require.Equal(t, int64(51), got.Problem.PeopleTotal)
	require.True(t, got.Problem.CountsWidened, "the people filter was left out")
	require.Equal(t, int64(51), got.Problem.PeopleCount)
}

func TestListSuspectedProblems_OnePersonNamesTheServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, ti.server, me, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, ti.server, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	p := listed[0]
	require.Equal(t, gen.SuspectedProblemRule("one_person"), p.Rule)
	require.Equal(t, "person", p.Scope.Kind)
	members, err := repo.New(ti.conn).ListMemberNames(ctx, repo.ListMemberNamesParams{OrganizationID: ti.org, Ids: []string{ti.userID}})
	require.NoError(t, err)
	require.Len(t, members, 1)
	require.NotEmpty(t, members[0].DisplayName)
	require.Equal(t, members[0].DisplayName, p.Scope.Name, "the caller's own name resolves")
	require.Equal(t, members[0].DisplayName+" can't connect to Linear", p.Headline)
	require.True(t, strings.HasPrefix(p.Fact, "On Linear. "), p.Fact)
	require.False(t, slices.Contains(strings.Fields(p.Headline), mcpconnectionattempts.CodeStaticKeyRejected.String()))
}

func TestSuspectedProblems_NeverShowAnOrganizationGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	gateway := uuid.New()
	for range 2 {
		ti.attemptAs(t, mcpconnectionattempts.OrganizationGatewayScope(ti.org, gateway, mcpconnectionattempts.AppDCR), urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems)
}

func TestGetSuspectedProblem_OnOneServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	other := ti.gateway(t, "GitHub")
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProblems(t, ctx, nil, nil).Problems[0].ID

	get := func(server uuid.UUID) *gen.GetSuspectedProblemResult {
		res, err := ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: id, ServerID: new(server.String())})
		require.NoError(t, err)
		return res
	}
	onIt := get(ti.server)
	require.True(t, onIt.Found)
	require.Equal(t, int64(2), *onIt.Problem.PeopleOnServerCount)
	require.False(t, get(other).Found)
}

// The same problem in another project or organization has an id this project never finds.
func TestGetSuspectedProblem_NeverFindsAnotherProjectsOrOrganizationsProblem(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherProject, otherOrg := uuid.New(), "org-"+uuid.NewString()
	for range 2 {
		ti.failOn(t, ti.org, otherProject, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, otherOrg, ti.project, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	for _, scope := range []problems.ReadScope{
		{OrganizationID: ti.org, ProjectID: otherProject, WholeOrganization: false},
		{OrganizationID: otherOrg, ProjectID: ti.project, WholeOrganization: false},
	} {
		there, err := problemsOf(problems.Read(t.Context(), ti.ch, ti.conn, mcpconnectionattemptstest.LogsOn, scope, time.Time{}, time.Now()))
		require.NoError(t, err)
		require.Len(t, there, 1)
		require.False(t, ti.getProblem(t, ctx, there[0].ID).Found)
	}
}

// A person failing on two providers' servers shows on each with only that provider's server.
func TestSuspectedProblems_SplitByProvider(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherIssuer, otherGateway := ti.provider(t, "Notion")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	for _, gateway := range []uuid.UUID{ti.server, otherGateway} {
		ti.failOn(t, ti.org, ti.project, gateway, p, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, ti.org, ti.project, gateway, p, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	for issuer, gateway := range map[uuid.UUID]uuid.UUID{ti.issuer: ti.server, otherIssuer: otherGateway} {
		res, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: issuer.String(), ServerID: nil, Part: nil})
		require.NoError(t, err)
		require.Len(t, res.Problems, 1)
		require.Equal(t, []string{gateway.String()}, res.Problems[0].Filters.ServerIds)
		got, err := ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: issuer.String(), ID: res.Problems[0].ID, ServerID: nil})
		require.NoError(t, err)
		require.True(t, got.Found)
		require.Len(t, got.Problem.Servers, 1)
		require.Equal(t, gateway.String(), got.Problem.Servers[0].Server.ID)
		require.Equal(t, int64(2), got.Problem.Servers[0].Attempts)
	}
}

// A failed sign-in on the provider's own authorization server belongs to that provider only.
func TestSuspectedProblems_ListAFailedSignInToTheProvider(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherIssuer, _ := ti.provider(t, "Notion")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	scope := mcpconnectionattempts.AuthorizationServerScope(ti.org, ti.project, ti.issuer, mcpconnectionattempts.AppDCR)
	for _, ago := range []time.Duration{30 * time.Hour, time.Hour} {
		ti.attemptAs(t, scope, p, ago, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodePKCEMismatch)
	}
	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	require.Equal(t, gen.SuspectedProblemRule("one_person"), listed[0].Rule)
	res, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: otherIssuer.String(), ServerID: nil, Part: nil})
	require.NoError(t, err)
	require.Empty(t, res.Problems)
}

// One row per person, with every server and app they fail on.
func TestGetSuspectedProblem_OneRowPerPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	other := ti.gateway(t, "GitHub")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	for _, ago := range []time.Duration{30 * time.Hour, time.Hour} {
		ti.failOn(t, ti.org, ti.project, ti.server, p, ago, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, ti.org, ti.project, other, p, ago, mcpconnectionattempts.CodeStaticKeyRejected)
		for _, app := range []mcpconnectionattempts.App{mcpconnectionattempts.AppDCR, mcpconnectionattempts.AppOtherMetadataURL} {
			ti.attemptAs(t, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, app), p, ago, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidBearerToken)
		}
	}
	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 2)
	for _, l := range listed {
		got := ti.getProblem(t, ctx, l.ID)
		require.True(t, got.Found)
		require.Len(t, got.Problem.People, 1)
		require.Equal(t, int64(1), got.Problem.PeopleTotal)
		row := got.Problem.People[0]
		if l.Part == "service" {
			require.Len(t, row.Servers, 2, "two servers fold into one row")
		} else {
			require.Len(t, row.Apps, 2, "two apps fold into one row")
		}
	}
}

// failWith writes a failed request by person on a gateway through a named app, started
// took before it failed ago before now.
func (ti *testInstance) failWith(t *testing.T, gateway uuid.UUID, person urn.SessionSubject, ago, took time.Duration, code mcpconnectionattempts.Code, family, version string, opts ...mcpconnectionattempts.Option) uuid.UUID {
	t.Helper()
	at := ti.now.Add(-ago)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), at.Add(-took), mcpconnectionattempts.GatewayScope(ti.org, ti.project, gateway, mcpconnectionattempts.AppDCR))
	row, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepMCPRequest, code, true, at, append(opts, mcpconnectionattempts.Subject(&person))...)
	require.NoError(t, err)
	row.ClientFamily, row.ClientVersion = family, version
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, []mcpconnectionattempts.Row{row}))
	return a.ID()
}

// answeredFor writes a request of another app that the gateway answered ago before now.
func (ti *testInstance) answeredFor(t *testing.T, gateway uuid.UUID, family string, ago time.Duration) {
	t.Helper()
	require.NoError(t, mcpconnectionattempts.AppendServed(t.Context(), ti.ch, []mcpconnectionattempts.Served{{
		OrganizationID: ti.org, ProjectID: ti.project, ServerKind: "meta", ServerID: gateway.String(), MemberID: "",
		SubjectURN: urn.NewUserSubject("user-" + uuid.NewString()).String(), AppKey: mcpconnectionattempts.AppDCR.String(), ClientFamily: family,
		RemoteSessionClientID: "", ServedAt: ti.now.Add(-ago), AnsweredAt: ti.now.Add(-ago),
	}}))
}

func (ti *testInstance) listFor(t *testing.T, ctx context.Context, issuer uuid.UUID) []*gen.SuspectedProblem {
	t.Helper()
	res, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: issuer.String(), ServerID: nil, Part: nil})
	require.NoError(t, err)
	return res.Problems
}

func (ti *testInstance) reassign(t *testing.T, gateway, issuer uuid.UUID) {
	t.Helper()
	n, err := repo.New(ti.conn).SetGatewayIssuerFixture(t.Context(), repo.SetGatewayIssuerFixtureParams{IssuerID: uuid.NullUUID{UUID: issuer, Valid: true}, ID: gateway, ProjectID: ti.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

// Failures recorded under a provider stay with it after their server moves to another.
func TestSuspectedProblems_RecordedProviderWinsAfterAReassignment(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherIssuer, _ := ti.provider(t, "Notion")
	for range 2 {
		ti.failOn(t, ti.org, ti.project, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	}
	ti.reassign(t, ti.server, otherIssuer)

	listed := ti.listFor(t, ctx, ti.issuer)
	require.Len(t, listed, 1, "the attempts name this provider")
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	require.Len(t, got.Problem.Messages, 1)
	require.Equal(t, int64(2), got.Problem.Messages[0].Attempts)
	require.Empty(t, ti.listFor(t, ctx, otherIssuer), "the new provider has none of these attempts")
}

// Failures that name no provider belong to the server's provider now.
func TestSuspectedProblems_UnrecordedProviderFollowsTheServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherIssuer, _ := ti.provider(t, "Notion")
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.reassign(t, ti.server, otherIssuer)

	require.Empty(t, ti.listFor(t, ctx, ti.issuer))
	require.Len(t, ti.listFor(t, ctx, otherIssuer), 1)
}

// An attempt that ran a while before it failed is still inside its problem's filters.
func TestGetSuspectedProblem_FiltersReachTheStartOfASlowAttempt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	var want []string
	for range 2 {
		want = append(want, ti.failWith(t, ti.server, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, 30*time.Minute, mcpconnectionattempts.CodeStaticKeyRejected, "", "").String())
	}
	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	f := got.Problem.Filters
	asOf, err := time.Parse(time.RFC3339Nano, got.Problem.AsOf)
	require.NoError(t, err)
	rows, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{
		UserSessionIssuerID: ti.issuer.String(), From: f.From, To: asOf.Add(time.Second).Format(time.RFC3339),
		Filters: &gen.ConnectionAttemptFilters{Outcomes: f.Outcomes, ServerIds: f.ServerIds, People: f.People, Reasons: f.Reasons},
	})
	require.NoError(t, err)
	var ids []string
	for _, r := range rows.Attempts {
		ids = append(ids, r.ID)
	}
	require.ElementsMatch(t, want, ids)
	var failed int64
	for _, m := range got.Problem.Messages {
		failed += m.Attempts
	}
	require.Equal(t, int64(2), failed)
}

// A read that runs out of time answers temporarily unavailable, whichever read stalled.
func TestSuspectedProblems_AStalledReadIsUnavailable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	mcpconnectionhealth.SetProblemsDeadline(ti.service, time.Nanosecond)

	_, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: nil, Part: nil})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
	require.Equal(t, http.StatusServiceUnavailable, shareable.HTTPStatus(ctx))
	_, err = ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: "x", ServerID: nil})
	requireOopsCode(t, err, oops.CodeUnavailable)
}

// Servers are capped at 50, and a person's folded servers at 5, each with a total.
func TestGetSuspectedProblem_CapsServers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	gateways := []uuid.UUID{ti.server}
	for i := range 50 {
		gateways = append(gateways, ti.gateway(t, fmt.Sprintf("Server %d", i)))
	}
	for _, gateway := range gateways {
		ti.failOn(t, ti.org, ti.project, gateway, p, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, ti.org, ti.project, gateway, p, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	require.Len(t, got.Problem.Servers, 50)
	require.Equal(t, int64(51), got.Problem.ServersTotal)
	require.Len(t, got.Problem.People, 1)
	require.Len(t, got.Problem.People[0].Servers, 5)
	require.Equal(t, int64(51), got.Problem.People[0].ServersTotal)
	require.True(t, got.Problem.CountsWidened, "51 servers are over the filter's cap")
}

// One person on each provider's server with the same app version is a project-wide pattern no provider lists.
func TestSuspectedProblems_AnAppVersionSplitAcrossProvidersIsNotListed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	otherIssuer, otherGateway := ti.provider(t, "Notion")
	for _, gateway := range []uuid.UUID{ti.server, otherGateway} {
		ti.failWith(t, gateway, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, time.Second, mcpconnectionattempts.CodeInvalidBearerToken, mcpconnectionattempts.FamilyClaudeCode, "2.0.1")
		ti.answeredFor(t, gateway, mcpconnectionattempts.FamilyCodexCLI, 30*time.Minute)
	}
	projectWide, err := problemsOf(problems.Read(t.Context(), ti.ch, ti.conn, mcpconnectionattemptstest.LogsOn, problems.ReadScope{OrganizationID: ti.org, ProjectID: ti.project}, time.Time{}, time.Now()))
	require.NoError(t, err)
	require.Len(t, projectWide, 1, "across the project the two people are one app version problem")
	require.Equal(t, problems.RuleSameAppVersion, projectWide[0].Rule)
	require.Empty(t, ti.listFor(t, ctx, ti.issuer))
	require.Empty(t, ti.listFor(t, ctx, otherIssuer))
}

// Another app working on the other provider's server takes no failures on this provider's servers.
func TestSuspectedProblems_AnAppVersionQualifiedElsewhereIsNotListed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	_, otherGateway := ti.provider(t, "Notion")
	second := ti.gateway(t, "GitHub")
	for _, gateway := range []uuid.UUID{ti.server, second, otherGateway} {
		ti.failWith(t, gateway, urn.NewUserSubject("user-"+uuid.NewString()), time.Hour, time.Second, mcpconnectionattempts.CodeInvalidBearerToken, mcpconnectionattempts.FamilyClaudeCode, "2.0.1")
	}
	ti.answeredFor(t, otherGateway, mcpconnectionattempts.FamilyCodexCLI, 30*time.Minute)
	projectWide, err := problemsOf(problems.Read(t.Context(), ti.ch, ti.conn, mcpconnectionattemptstest.LogsOn, problems.ReadScope{OrganizationID: ti.org, ProjectID: ti.project}, time.Time{}, time.Now()))
	require.NoError(t, err)
	require.Empty(t, projectWide, "an app version takes only the one person on the server where another app worked")
	require.Empty(t, ti.listFor(t, ctx, ti.issuer), "this provider's two people have no other app working on their servers")
}

// A stalled name lookup, after every read before it finished, answers temporarily unavailable.
func TestSuspectedProblems_AStalledNameLookupIsUnavailable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, ti.server, me, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, ti.server, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	mcpconnectionhealth.SetProblemsDeadline(ti.service, 5*time.Second)
	require.Len(t, ti.listProblems(t, ctx, nil, nil).Problems, 1, "inside the budget the one-person problem is named")

	// Only the people lookup reads users: hold it until the budget runs out.
	tx, err := ti.conn.Begin(t.Context()) //nolint:glint // notestingrawsql: the table lock that stalls the name lookup is the behaviour under test.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	_, err = tx.Exec(t.Context(), "LOCK TABLE users IN ACCESS EXCLUSIVE MODE") //nolint:glint // notestingrawsql: a table lock has no SQLc form.
	require.NoError(t, err)

	_, err = ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: ti.issuer.String(), ServerID: nil, Part: nil})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
	require.Equal(t, http.StatusServiceUnavailable, shareable.HTTPStatus(ctx))
}

// A person failing on one server from two apps is one row with both apps.
func TestGetSuspectedProblem_FoldsEveryAppOfARun(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	ti.failWith(t, ti.server, p, 2*time.Hour, time.Second, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.FamilyClaudeCode, "2.1.0")
	ti.failWith(t, ti.server, p, time.Hour, time.Second, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.FamilyCursor, "2.0.1")
	ti.failPeople(t, ti.server, 1, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	i := slices.IndexFunc(got.Problem.People, func(r *gen.SuspectedProblemPerson) bool { return r.Person.SubjectUrn == p.String() })
	require.GreaterOrEqual(t, i, 0)
	row := got.Problem.People[i]
	require.Equal(t, int64(2), row.AppsTotal)
	var names []string
	for _, a := range row.Apps {
		names = append(names, a.Name+" "+*a.Version)
	}
	require.ElementsMatch(t, []string{"Claude Code 2.1.0", "Cursor 2.0.1"}, names)
	require.Equal(t, int64(2), row.Attempts)
}

// A person failing from more apps than a run keeps still reports every app in the total.
func TestGetSuspectedProblem_CountsAppsPastTheCap(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	versions := mcpconnectionattempts.MaxEpisodeApps + 2
	for i := range versions {
		ti.failWith(t, ti.server, p, time.Duration(i+1)*time.Minute, time.Second, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.FamilyClaudeCode, fmt.Sprintf("2.1.%d", i))
	}
	ti.failPeople(t, ti.server, 1, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	i := slices.IndexFunc(got.Problem.People, func(r *gen.SuspectedProblemPerson) bool { return r.Person.SubjectUrn == p.String() })
	require.GreaterOrEqual(t, i, 0)
	require.Equal(t, int64(versions), got.Problem.People[i].AppsTotal)
	require.Len(t, got.Problem.People[i].Apps, mcpconnectionattempts.MaxEpisodeApps)
}

// Nothing is recorded while logs are off, so failures from before they were last turned on are not listed.
func TestSuspectedProblems_StartWhenLogsWereLastTurnedOn(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, 3*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	require.Len(t, ti.listProblems(t, ctx, nil, nil).Problems, 1)

	require.NoError(t, repo.New(ti.conn).TurnLogsOnFixture(t.Context(), repo.TurnLogsOnFixtureParams{OrganizationID: ti.org, CreatedAt: pgtype.Timestamptz{Time: ti.now.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}}))
	require.Empty(t, ti.listProblems(t, ctx, nil, nil).Problems, "the failures are from before logs were turned back on")
}

// A problem's recount and Connection Logs link start no earlier than when logs were last turned on.
func TestGetSuspectedProblem_CountsFromWhenLogsWereLastTurnedOn(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	p1, p2 := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	for _, p := range []urn.SessionSubject{p1, p2} {
		ti.failOn(t, ti.org, ti.project, ti.server, p, 65*time.Minute, mcpconnectionattempts.CodeStaticKeyRejected)
		ti.failOn(t, ti.org, ti.project, ti.server, p, 55*time.Minute, mcpconnectionattempts.CodeStaticKeyRejected)
	}
	on := ti.now.Add(-time.Hour)
	require.NoError(t, repo.New(ti.conn).TurnLogsOnFixture(t.Context(), repo.TurnLogsOnFixtureParams{OrganizationID: ti.org, CreatedAt: pgtype.Timestamptz{Time: on, InfinityModifier: pgtype.Finite, Valid: true}}))

	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	got := ti.getProblem(t, ctx, listed[0].ID)
	require.True(t, got.Found)
	d := got.Problem
	require.Len(t, d.Messages, 1)
	require.Equal(t, int64(2), d.Messages[0].Attempts)
	var failed int64
	for _, b := range d.FailedPer10Minutes {
		failed += b.Attempts
	}
	require.Equal(t, int64(2), failed)
	from, err := time.Parse(time.RFC3339, d.Filters.From)
	require.NoError(t, err)
	require.False(t, from.Before(on.Truncate(time.Second)), "the link starts when logs were turned back on")
}

func problemsOf(g problems.Grouped, err error) ([]problems.Problem, error) { return g.Problems, err }

// The Platform MCP's sign-in read carries each known person's email, for it to mask; the dashboard's does not.
func TestGetSignInSuspectedProblem_CarriesTheEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	me := urn.NewUserSubject(ti.userID)
	ti.failOn(t, ti.org, ti.project, ti.server, me, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	ti.failOn(t, ti.org, ti.project, ti.server, me, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	listed := ti.listProblems(t, ctx, nil, nil).Problems
	require.Len(t, listed, 1)
	payload := &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: listed[0].ID, ServerID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}

	dashboard, err := ti.service.GetSuspectedProblem(ctx, payload)
	require.NoError(t, err)
	require.Nil(t, dashboard.Problem.People[0].Person.Email)
	platform, err := ti.service.GetSignInSuspectedProblem(ctx, payload)
	require.NoError(t, err)
	require.NotNil(t, platform.Problem.People[0].Person.Email)

	// The Platform MCP reads the reasons the episodes recorded, not the dashboard's recount.
	require.NotZero(t, dashboard.Problem.Messages[0].Attempts)
	require.Len(t, platform.Problem.Messages, 1)
	require.Equal(t, mcpconnectionattempts.CodeStaticKeyRejected.String(), platform.Problem.Messages[0].Reason)
	require.Zero(t, platform.Problem.Messages[0].Attempts)
	require.Empty(t, platform.Problem.FailedPer10Minutes)
}
