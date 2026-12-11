package mcpconnectionhealth_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// hiddenNetworkKey is a network key no other value in a response can contain.
const hiddenNetworkKey = "f00dfacef00dfacef00dfacef00dface"

// peopleFixture is named people with failures, and every value naming them.
type peopleFixture struct {
	people   []urn.SessionSubject
	secrets  []string
	attempts []uuid.UUID
}

// seedPeople adds two named members who fail on the provider, the caller failing
// alone, and an attempt from a network with no person.
func (ti *testInstance) seedPeople(t *testing.T, ctx context.Context) peopleFixture {
	t.Helper()
	fixtures := testrepo.New(ti.conn)
	var f peopleFixture
	for _, name := range []string{"Avery Quillfeather", "Bexley Thornwhistle"} {
		id := "user-" + uuid.NewString()
		email := strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@people-hidden.test"
		require.NoError(t, fixtures.InsertUserFixture(ctx, testrepo.InsertUserFixtureParams{ID: id, Email: email, DisplayName: name}))
		require.NoError(t, fixtures.CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: ti.org, UserID: pgtype.Text{String: id, Valid: true}}))
		subject := urn.NewUserSubject(id)
		f.people = append(f.people, subject)
		f.secrets = append(f.secrets, id, subject.String(), email, name)
	}
	me := urn.NewUserSubject(ti.userID)
	members, err := repo.New(ti.conn).ListMemberNames(ctx, repo.ListMemberNamesParams{OrganizationID: ti.org, Ids: []string{ti.userID}})
	require.NoError(t, err)
	require.Len(t, members, 1)
	f.secrets = append(f.secrets, ti.userID, me.String(), members[0].Email, members[0].DisplayName, hiddenNetworkKey)

	// Both people fail on the gateway: one problem about the gateway.
	for _, person := range f.people {
		f.attempts = append(f.attempts, ti.failOn(t, ti.org, ti.project, ti.server, person, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer)))
	}
	// The caller fails alone on another gateway: a problem about one person.
	other := ti.gateway(t, "Other gateway")
	ti.failOn(t, ti.org, ti.project, other, me, 30*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	f.attempts = append(f.attempts, ti.failOn(t, ti.org, ti.project, other, me, 2*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer)))

	// A refused request from a network, with no person.
	at := ti.now.Add(-90 * time.Minute)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), at, mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR))
	row, err := mcpconnectionattempts.RowAt(a, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInvalidBearerToken, true, at.Add(time.Second), mcpconnectionattempts.UserSessionIssuer(ti.issuer))
	require.NoError(t, err)
	row.DeviceKey = hiddenNetworkKey
	require.NoError(t, mcpconnectionattempts.AppendRows(ctx, ti.ch, []mcpconnectionattempts.Row{row}))
	f.attempts = append(f.attempts, a.ID())
	return f
}

// supportSession turns ctx into a validated support session into the caller's organization.
func (ti *testInstance) supportSession(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = ti.org
	engine := authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	supportCtx, err := engine.PrepareContext(contextvalues.WithValidatedSupportSession(ctx, &support))
	require.NoError(t, err)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	return supportCtx
}

// impersonating turns ctx into a legacy impersonated session holding grants.
func impersonating(t *testing.T, ctx context.Context, grants ...authz.Grant) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	impersonated := contextvalues.WithValidatedGramSession(ctx, authCtx, true)
	require.True(t, contextvalues.IsLegacyImpersonatedSession(impersonated))
	return authztest.WithExactGrants(t, impersonated, grants...)
}

// walkResponses calls every dashboard read of the service and returns each response serialized.
func (ti *testInstance) walkResponses(t *testing.T, ctx context.Context) map[string]string {
	t.Helper()
	out := map[string]string{}
	add := func(name string, v any, err error) {
		t.Helper()
		require.NoError(t, err, name)
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		out[name] = string(raw)
	}
	issuer, from, to := ti.issuer.String(), ti.rangeFrom(), ti.rangeTo()
	for _, server := range []*string{nil, new(ti.server.String())} {
		suffix := ""
		if server != nil {
			suffix = " on the gateway"
		}
		list, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{UserSessionIssuerID: issuer, ServerID: server, From: from, To: to})
		add("listAttempts"+suffix, list, err)
		for _, row := range list.Attempts {
			got, err := ti.service.GetAttempt(ctx, &gen.GetAttemptPayload{Reference: row.ID})
			add("getAttempt "+row.ID, got, err)
		}
		counts, err := ti.service.GetAttemptCounts(ctx, &gen.GetAttemptCountsPayload{UserSessionIssuerID: issuer, ServerID: server, From: from, To: to})
		add("getAttemptCounts"+suffix, counts, err)
		summary, err := ti.service.GetSignInSummary(ctx, &gen.GetSignInSummaryPayload{UserSessionIssuerID: issuer, ServerID: server, From: from, To: to})
		add("getSignInSummary"+suffix, summary, err)
		denied, err := ti.service.ListDeniedClients(ctx, &gen.ListDeniedClientsPayload{UserSessionIssuerID: issuer, ServerID: server, From: from, To: to})
		add("listDeniedClients"+suffix, denied, err)
		problems, err := ti.service.ListSuspectedProblems(ctx, &gen.ListSuspectedProblemsPayload{UserSessionIssuerID: issuer, ServerID: server})
		add("listSuspectedProblems"+suffix, problems, err)
		for _, p := range problems.Problems {
			got, err := ti.service.GetSuspectedProblem(ctx, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: issuer, ServerID: server, ID: p.ID})
			add("getSuspectedProblem "+p.ID+suffix, got, err)
		}
	}
	project, err := ti.service.ListProjectSuspectedProblems(ctx, &gen.ListProjectSuspectedProblemsPayload{Limit: nil})
	add("listProjectSuspectedProblems", project, err)
	activity, err := ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: issuer, From: from, To: to})
	add("getSessionActivity", activity, err)
	return out
}

// A support session reads every connection health page with no person or network in any response.
func TestPeopleHidden_SupportSessionReadsNoPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)

	// An administrator sees the people, so the walk would catch them.
	admin := ti.walkResponses(t, ctx)
	all := strings.Join(mapValues(admin), "\n")
	for _, secret := range f.secrets {
		require.Contains(t, all, secret, "the fixture must name %q to an administrator", secret)
	}
	require.NotContains(t, all, "people_hidden")
	require.NotContains(t, all, `"PeopleHidden":true`)

	support := ti.walkResponses(t, ti.supportSession(t, ctx))
	require.Len(t, support, len(admin), "a support session reads the same pages")
	for name, body := range support {
		for _, secret := range f.secrets {
			require.NotContains(t, body, secret, "%s names a person", name)
		}
		if name != "getSessionActivity" {
			require.Contains(t, body, `"PeopleHidden":true`, name)
			require.Contains(t, body, `"ViewerScope":"all"`, name)
		}
	}
	require.Contains(t, strings.Join(mapValues(support), "\n"), "Person 1")
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// The structure behind the walk: numbered people, no networks or people facets, and one person's problem named "One person".
func TestPeopleHidden_SupportSessionShapes(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)
	support := ti.supportSession(t, ctx)

	list, err := ti.service.ListAttempts(support, ti.listPayload())
	require.NoError(t, err)
	require.NotEmpty(t, list.Attempts)
	people := 0
	for _, row := range list.Attempts {
		require.Nil(t, row.Network)
		if row.Person == nil {
			continue
		}
		people++
		// Pages and detail sheets show attempts side by side, so no numbers that would clash.
		require.Nil(t, row.Person.UserID)
		require.Nil(t, row.Person.Email)
		require.Equal(t, "A person", *row.Person.Name)
		require.Equal(t, "hidden", row.Person.SubjectUrn)
	}
	require.Equal(t, 3, people)

	counts, err := ti.service.GetAttemptCounts(support, &gen.GetAttemptCountsPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
	require.Empty(t, counts.Facets.People)
	require.Empty(t, counts.Facets.Networks)
	require.NotEmpty(t, counts.Facets.Servers)

	// The reference lookup support works from still finds the attempt.
	got, err := ti.service.GetAttempt(support, &gen.GetAttemptPayload{Reference: f.attempts[0].String()})
	require.NoError(t, err)
	require.True(t, *got.Found)
	require.True(t, *got.PeopleHidden)
	require.Equal(t, "A person", *got.Attempt.Person.Name)
	require.Nil(t, got.Attempt.Person.Email)

	problems := ti.listProblems(t, support, nil, nil)
	require.True(t, *problems.PeopleHidden)
	var onePerson *gen.SuspectedProblem
	for _, p := range problems.Problems {
		require.Empty(t, p.Filters.People)
		require.Empty(t, p.Filters.Networks)
		if p.Scope.Kind == "person" {
			onePerson = p
		}
	}
	require.NotNil(t, onePerson, "the caller's own failures make a problem about one person")
	require.Equal(t, "One person", onePerson.Scope.Name)
	require.True(t, strings.HasPrefix(onePerson.Headline, "One person "), onePerson.Headline)
	require.Equal(t, "hidden:1", onePerson.Scope.ID)

	detail := ti.getProblem(t, support, onePerson.ID)
	require.True(t, detail.Found)
	require.Len(t, detail.Problem.People, 1)
	require.Equal(t, "Person 1", *detail.Problem.People[0].Person.Name)
	require.NotEmpty(t, detail.Problem.Messages, "the counts still use the problem's own people")
}

// A problem about one person has an id keyed per organization while people are
// hidden: the plain id, which anyone knowing the user id could compute, finds nothing.
func TestPeopleHidden_OnePersonProblemIDIsOpaque(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.seedPeople(t, ctx)
	support := ti.supportSession(t, ctx)

	plain := map[string]string{}
	for _, p := range ti.listProblems(t, ctx, nil, nil).Problems {
		plain[p.Scope.Kind] = p.ID
	}
	hidden := map[string]string{}
	for _, p := range ti.listProblems(t, support, nil, nil).Problems {
		hidden[p.Scope.Kind] = p.ID
	}
	require.NotEmpty(t, plain["person"])
	require.NotEmpty(t, hidden["person"])
	require.NotEqual(t, plain["person"], hidden["person"])
	require.Equal(t, plain["server"], hidden["server"], "a problem about a server names nobody")

	require.False(t, ti.getProblem(t, support, plain["person"]).Found)
	require.True(t, ti.getProblem(t, support, hidden["person"]).Found)
	require.False(t, ti.getProblem(t, ctx, hidden["person"]).Found)

	project := ti.listProject(t, support, nil)
	require.True(t, *project.PeopleHidden)
	for _, p := range project.Problems {
		require.NotEqual(t, plain["person"], p.ID)
	}
}

// Without a key, problems about one person are left out rather than shown with an id that names them.
func TestPeopleHidden_NoKeyLeavesOnePersonProblemsOut(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.seedPeople(t, ctx)
	mcpconnectionhealth.SetProblemKeys(ti.service, nil)
	support := ti.supportSession(t, ctx)

	listed := ti.listProblems(t, support, nil, nil)
	require.NotEmpty(t, listed.Problems)
	for _, p := range listed.Problems {
		require.NotEqual(t, "person", p.Scope.Kind)
	}
	require.Equal(t, int64(len(listed.Problems)), listed.ProblemsTotal)
	for _, p := range ti.listProject(t, support, nil).Problems {
		require.NotEqual(t, "person", p.Scope.Kind)
	}
}

// People and network filters would pick out a known person's attempts, so they are refused.
func TestPeopleHidden_PeopleAndNetworkFiltersAreRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)
	support := ti.supportSession(t, ctx)

	for name, filters := range map[string]*gen.ConnectionAttemptFilters{
		"people":   {People: []string{f.people[0].String()}},
		"networks": {Networks: []string{hiddenNetworkKey}},
	} {
		list := ti.listPayload()
		list.Filters = filters
		_, err := ti.service.ListAttempts(support, list)
		requireOopsCode(t, err, oops.CodeBadRequest)
		_, err = ti.service.GetAttemptCounts(support, &gen.GetAttemptCountsPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo(), Filters: filters})
		requireOopsCode(t, err, oops.CodeBadRequest)

		// An administrator filters as before.
		admin, err := ti.service.ListAttempts(ctx, list)
		require.NoError(t, err, name)
		require.Len(t, admin.Attempts, 1, name)
	}

	// Other filters still work.
	list := ti.listPayload()
	list.Filters = &gen.ConnectionAttemptFilters{ServerIds: []string{ti.server.String()}}
	res, err := ti.service.ListAttempts(support, list)
	require.NoError(t, err)
	require.Len(t, res.Attempts, 3)
}

// The Platform MCP's reads name people, so they stay refused to a support session.
func TestPeopleHidden_PlatformReadsStayRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)
	support := ti.supportSession(t, ctx)
	problemID := ti.listProblems(t, ctx, nil, nil).Problems[0].ID

	_, err := ti.service.ViewerScope(support)
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.GetProjectSuspectedProblem(support, problemID)
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.ListProjectSuspectedProblemsOn(support, ti.server.String())
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.GetSignInSuspectedProblem(support, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: ti.issuer.String(), ID: problemID})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.GetPersonReport(support, mcpconnectionhealth.PersonQuery{AttemptID: f.attempts[0]})
	requireOopsCode(t, err, oops.CodeForbidden)
}

// A legacy impersonated session reads what the member reads, never more, with people hidden.
func TestPeopleHidden_ImpersonationReadsAsTheMember(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)
	project := ti.project.String()

	member := impersonating(t, ctx, authz.NewGrant(authz.ScopeProjectRead, project))
	own, err := ti.service.ListAttempts(member, ti.listPayload())
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), own.ViewerScope)
	require.True(t, *own.PeopleHidden)
	require.Len(t, own.Attempts, 1, "only the member's own attempt in the range")
	for _, row := range own.Attempts {
		require.Equal(t, "A person", *row.Person.Name)
	}
	other, err := ti.service.GetAttempt(member, &gen.GetAttemptPayload{Reference: f.attempts[0].String()})
	require.NoError(t, err)
	require.False(t, *other.Found, "another member's attempt stays out of reach")
	require.Empty(t, ti.listProblems(t, member, nil, nil).Problems)

	admin := impersonating(t, ctx, authz.NewGrant(authz.ScopeProjectRead, project), authz.NewGrant(authz.ScopeLogRead, project))
	everyone, err := ti.service.ListAttempts(admin, ti.listPayload())
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("all"), everyone.ViewerScope)
	require.True(t, *everyone.PeopleHidden)
	require.Len(t, everyone.Attempts, 4)
	raw := serialized(t, everyone)
	for _, secret := range f.secrets {
		require.NotContains(t, raw, secret)
	}

	// No grants at all: what the member reads then, their own.
	bare, err := ti.service.ListAttempts(impersonating(t, ctx), ti.listPayload())
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), bare.ViewerScope)
	require.Len(t, bare.Attempts, 1)
}

// An ordinary member reads as before: no people_hidden, names shown.
func TestPeopleHidden_MembersUnchanged(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.seedPeople(t, ctx)
	for _, caller := range []context.Context{
		withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead),
		withProjectGrants(t, ctx, authz.ScopeProjectRead),
	} {
		res, err := ti.service.ListAttempts(caller, ti.listPayload())
		require.NoError(t, err)
		require.Nil(t, res.PeopleHidden)
		for _, row := range res.Attempts {
			if row.Person != nil {
				require.NotNil(t, row.Person.UserID)
			}
		}
	}
}

// A support session never joins an administrator's shared project read, whose views name people.
func TestPeopleHidden_ProjectReadIsNotShared(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	f := ti.seedPeople(t, ctx)
	support := ti.supportSession(t, ctx)
	var flights atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	mcpconnectionhealth.SetProjectFlightHooks(ti.service, func() {
		if flights.Add(1) == 1 {
			close(started)
			<-release
		}
	}, nil, nil)

	first := make(chan *gen.ListProjectSuspectedProblemsResult, 1)
	go func() {
		res, _ := ti.service.ListProjectSuspectedProblems(ctx, &gen.ListProjectSuspectedProblemsPayload{Limit: nil})
		first <- res
	}()
	<-started
	hidden := ti.listProject(t, support, nil)
	close(release)
	shown := <-first
	require.Equal(t, int32(2), flights.Load())
	require.NotNil(t, shown)
	require.Nil(t, shown.PeopleHidden)
	require.True(t, *hidden.PeopleHidden)
	raw := serialized(t, hidden)
	for _, secret := range f.secrets {
		require.NotContains(t, raw, secret)
	}
}

// serialized is v as JSON, the generated types carrying no tags.
func serialized(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}
