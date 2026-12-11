package mcpconnectionattempts

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

func (f *failingFixture) person(p urn.SessionSubject, serverID string, from time.Duration) []PersonConnection {
	f.t.Helper()
	got, err := ReadPersonConnections(f.t.Context(), f.ch, logsOn, PersonFilter{
		OrganizationID: f.org, ProjectID: f.project, Subject: p.String(), ServerID: serverID, From: f.at(from),
	}, f.now)
	require.NoError(f.t, err)
	return got
}

// listing writes a gateway attempt that listed its members ago before now, with one row per member.
func (f *failingFixture) listing(p urn.SessionSubject, gateway uuid.UUID, ago time.Duration, members map[uuid.UUID]Happened) uuid.UUID {
	f.t.Helper()
	at := f.at(ago)
	attempt := AttemptAt(uuid.New(), at, GatewayScope(f.org, f.project, gateway, AppDCR))
	var rows []Row
	for member, what := range members {
		r, err := RowAt(attempt, StepDiscoveryMember, what, false, at, Subject(&p), Member(member))
		require.NoError(f.t, err)
		rows = append(rows, r)
	}
	r, err := RowAt(attempt, StepDiscoveryListing, ResultListed, true, at, Subject(&p))
	require.NoError(f.t, err)
	require.NoError(f.t, AppendRows(f.t.Context(), f.ch, append(rows, r)))
	return attempt.ID()
}

func TestPersonConnections_LogsOff(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	off := func(context.Context, string) (bool, error) { return false, nil }
	_, err := ReadPersonConnections(t.Context(), f.ch, off, PersonFilter{OrganizationID: f.org, ProjectID: f.project, Subject: person().String(), ServerID: "", From: f.at(time.Hour)}, f.now)
	require.ErrorIs(t, err, ErrLogsOff)
}

func TestPersonConnections_NoAttempts(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	require.Empty(t, f.person(person(), "", 24*time.Hour))
}

func TestPersonConnections_LatestAttemptSucceeded(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 10*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, OutcomeConnected, got[0].Ending.Outcome)
	require.Equal(t, f.at(10*time.Minute), got[0].LastConnectedAt.UTC())
	require.Empty(t, got[0].Failing)
	require.Empty(t, got[0].EarlierReason)
}

// A sign-in that reached its time limit stays the connection's latest attempt, with its reason, but is not failing.
func TestPersonConnections_ASignInReachingItsTimeLimitIsShownButNotFailing(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenExpired, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, OutcomeFailed, got[0].Ending.Outcome)
	require.Equal(t, CodeRefreshTokenExpired.name, got[0].Ending.Reason)
	require.Empty(t, got[0].Failing)
}

func TestPersonConnections_SeveralAppsAreSeparate(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p), client(FamilyClaudeCode))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 2)
	byFamily := map[string]PersonConnection{}
	for _, c := range got {
		byFamily[c.ClientFamily] = c
	}
	require.Equal(t, CodeRefreshTokenRevoked.name, byFamily[FamilyCodexCLI].Ending.Reason)
	require.NotNil(t, byFamily[FamilyCodexCLI].Failing)
	require.Equal(t, OutcomeConnected, byFamily[FamilyClaudeCode].Ending.Outcome)
}

// A person's read holds their own attempts only, and another person's answer does not end their failure.
func TestPersonConnections_OnlyTheirOwnRowsAndEvidence(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeToolPermissionDenied, Subject(&other))
	f.answered(f.onServer(other, AppDCR), time.Hour)

	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, CodeProviderUnreachable.name, got[0].Ending.Reason)
	require.Len(t, got[0].Failing, 1, "another person's answer is not their evidence")
	require.True(t, got[0].Failing[0].LastWorkedAt.IsZero())

	shared := f.read(FailingNowFilter{Subject: p.String()})
	require.Empty(t, shared, "everyone's evidence shows the server answering")

	f.answered(f.onServer(p, AppDCR), 30*time.Minute)
	require.Empty(t, f.person(p, "", 24*time.Hour)[0].Failing, "their own answered request ends it")
}

func TestPersonConnections_KeepsToItsOrganizationAndProject(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(ServerScope(f.org, uuid.New(), uuid.New(), AppDCR), 20*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(ServerScope("org-"+uuid.NewString(), f.project, f.server, AppDCR), 20*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	require.Empty(t, f.person(p, "", 24*time.Hour))
}

// Attempts before logs were last turned on, or before the read's start, are not read.
func TestPersonConnections_StartsWhereLogsWereTurnedOn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	require.Len(t, f.person(p, "", 24*time.Hour), 1)
	require.Empty(t, f.person(p, "", 2*time.Hour))
}

func TestPersonConnections_AnUnfinishedAttemptIsInProgress(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	at := f.at(5 * time.Minute)
	r, err := RowAt(AttemptAt(uuid.New(), at, f.direct(AppDCR)), StepInboundAuthorize, ResultAccepted, false, at, Subject(&p))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{r}))
	got := f.person(p, "", time.Hour)
	require.Len(t, got, 1)
	require.True(t, got[0].InProgress)
	require.Equal(t, OutcomeAbandoned, got[0].Ending.Outcome)
}

// AIM-1046 case: a sign-in for another server's service says nothing about this one.
func TestPersonConnections_AnotherServersSignInIsNotThisServers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	other := uuid.New()
	f.attempt(ServerScope(f.org, f.project, other, AppDCR), 20*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p))
	f.attempt(f.direct(AppDCR), 10*time.Minute, StepMCPRequest, CodeInvalidRemoteSession, Subject(&p))
	got := f.person(p, f.server.String(), 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, f.server.String(), got[0].ServerID)
	require.Equal(t, CodeInvalidRemoteSession.name, got[0].Ending.Reason)
}

// AIM-1046 case: a sign-in recorded with no resource is judged by what its requests did.
func TestPersonConnections_ALegacySignInIsJudgedByItsRequests(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, ResultRefreshed, Subject(&p))
	f.attempt(f.direct(AppDCR), 10*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, CodeInvalidBearerToken.name, got[0].Ending.Reason)
	require.Equal(t, f.at(2*time.Hour), got[0].LastConnectedAt.UTC())
}

// AIM-1046 case: a company sign-in that served the person reads as connected, after an earlier need to sign in.
func TestPersonConnections_IdentityChainingThatWorkedIsConnected(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), time.Hour, StepMCPRequest, CodeReauthenticationRequired, Subject(&p))
	f.attempt(f.direct(AppDCR), 10*time.Minute, StepUpstreamEMA, ResultAssertionIssued, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, OutcomeConnected, got[0].Ending.Outcome)
	require.Empty(t, got[0].Failing)
}

// AIM-1046 case: with several service connections, a sign-in on one does not end another's failure.
func TestPersonConnections_SeveralServiceConnectionsStayApart(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	first, second := uuid.New(), uuid.New()
	f.attempt(f.direct(AppDCR), time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(first))
	f.attempt(f.direct(AppDCR), 10*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p), RemoteSessionClient(second))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, OutcomeConnected, got[0].Ending.Outcome, "the latest attempt worked")
	require.Len(t, got[0].Failing, 1, "the first connection is still failing")
	require.Equal(t, CodeInvalidGrant.name, got[0].Failing[0].Reason)
	require.Equal(t, first.String(), got[0].Failing[0].ServiceClientID)
}

// AIM-1046 case: an outage followed by a rejection reads as the rejection.
func TestPersonConnections_ALaterRejectionReplacesAnOutage(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepMCPRequest, CodeProviderUnavailable, Subject(&p))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, CodeProviderRejected.name, got[0].Ending.Reason)
	require.Equal(t, CodeProviderUnavailable.name, got[0].EarlierReason)
}

// AIM-1046 case: an address failure and an outage both recorded; the latest decides and the other is kept.
func TestPersonConnections_AnAddressAndAnOutageBothRecorded(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepMCPRequest, CodeAddressNotAllowed, Subject(&p))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, CodeProviderUnreachable.name, got[0].Ending.Reason)
	require.Equal(t, CodeAddressNotAllowed.name, got[0].EarlierReason)
}

// Each gateway member has its own connection, from its listing rows.
func TestPersonConnections_GatewayMembers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, working, broken := uuid.New(), uuid.New(), uuid.New()
	f.listing(p, gateway, 2*time.Hour, map[uuid.UUID]Happened{working: ResultListed, broken: ResultListed})
	ref := f.listing(p, gateway, 10*time.Minute, map[uuid.UUID]Happened{working: ResultListed, broken: CodeTunnelUnavailable})
	got := f.person(p, gateway.String(), 24*time.Hour)
	members := map[string]PersonConnection{}
	for _, c := range got {
		members[c.MemberID] = c
	}
	require.Equal(t, OutcomeConnected, members[""].Ending.Outcome, "the gateway listed")
	require.Equal(t, OutcomeConnected, members[working.String()].Ending.Outcome)
	require.Equal(t, CodeTunnelUnavailable.name, members[broken.String()].Ending.Reason)
	require.Equal(t, ref, members[broken.String()].Reference)
	require.Equal(t, f.at(2*time.Hour), members[broken.String()].LastConnectedAt.UTC())

	require.Empty(t, members[broken.String()].Failing, "a member's listings report their latest ending, not a run")

	byMember := f.person(p, broken.String(), 24*time.Hour)
	require.Len(t, byMember, 1, "only the named member's connection")
	require.Equal(t, broken.String(), byMember[0].MemberID)
}

// A removed server's attempts are still read; its name is resolved by the caller.
func TestPersonConnections_ARemovedServerIsStillRead(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	removed := uuid.New()
	f.attempt(ServerScope(f.org, f.project, removed, AppDCR), 20*time.Minute, StepMCPRequest, CodeStaticKeyRejected, Subject(&p))
	got := f.person(p, removed.String(), 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, removed.String(), got[0].ServerID)
}

// Nothing a person's read returns names the person, a session, a device or a trace.
func TestPersonConnections_CarryNoIdentifiers(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{reflect.TypeFor[PersonConnection](), reflect.TypeFor[PersonFailure](), reflect.TypeFor[Ending]()} {
		for field := range typ.Fields() {
			name := strings.ToLower(field.Name)
			for _, banned := range []string{"subject", "session", "device", "trace", "email", "user"} {
				require.NotContains(t, name, banned, "%s.%s", typ.Name(), field.Name)
			}
		}
	}
}

// rows writes one attempt's rows, the last of them final.
func (f *failingFixture) rows(scope Scope, ago time.Duration, steps ...func(Attempt, time.Time) Row) uuid.UUID {
	f.t.Helper()
	at := f.at(ago)
	attempt := AttemptAt(uuid.New(), at, scope)
	var rows []Row
	for i, step := range steps {
		rows = append(rows, step(attempt, at.Add(time.Duration(i)*time.Second)))
	}
	require.NoError(f.t, AppendRows(f.t.Context(), f.ch, rows))
	return attempt.ID()
}

func (f *failingFixture) row(step Step, what Happened, final bool, opts ...Option) func(Attempt, time.Time) Row {
	return func(a Attempt, at time.Time) Row {
		r, err := RowAt(a, step, what, final, at, opts...)
		require.NoError(f.t, err)
		return r
	}
}

// An attempt one person started and another finished is the finisher's.
func TestPersonConnections_AnAttemptIsWhoeverReceivedItsEnding(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	a, b := person(), person()
	ref := f.rows(f.direct(AppDCR), 20*time.Minute,
		f.row(StepInboundConsent, ResultReviewShown, false, Subject(&a)),
		f.row(StepInboundToken, ResultCodeIssued, true, Subject(&b)))
	require.Empty(t, f.person(a, "", 24*time.Hour), "the person who only started it got nothing")
	got := f.person(b, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, ref, got[0].Reference)
	require.Equal(t, OutcomeConnected, got[0].Ending.Outcome)
}

// The person and the failure can be on different rows of one attempt.
func TestPersonConnections_AFailureOnARowNamingNobodyIsTheirs(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.rows(f.direct(AppDCR), time.Hour,
		f.row(StepInboundToken, ResultRefreshed, false, Subject(&p)),
		f.row(StepMCPRequest, CodeTunnelUnavailable, true))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, CodeTunnelUnavailable.name, got[0].Ending.Reason)
	require.Len(t, got[0].Failing, 1)
}

// Nothing before the read's start opens or extends a failure.
func TestPersonConnections_TheStartBoundsTheFailure(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeTunnelUnavailable, Subject(&p))
	f.attempt(f.direct(AppDCR), time.Hour, StepMCPRequest, CodeTunnelUnavailable, Subject(&p))
	got := f.person(p, "", 2*time.Hour)
	require.Len(t, got, 1)
	require.Len(t, got[0].Failing, 1)
	require.Equal(t, f.at(time.Hour), got[0].Failing[0].OpenedAt.UTC())
	require.Equal(t, uint64(1), got[0].Failing[0].Failures)
}

// The results the gateway records for members: allowed worked, accepted is a pending company sign-in.
func TestPersonConnections_MemberResults(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, healthy, pending := uuid.New(), uuid.New(), uuid.New()
	f.listing(p, gateway, 10*time.Minute, map[uuid.UUID]Happened{healthy: ResultAllowed, pending: ResultAccepted})
	members := map[string]PersonConnection{}
	for _, c := range f.person(p, gateway.String(), 24*time.Hour) {
		members[c.MemberID] = c
	}
	require.Equal(t, OutcomeConnected, members[healthy.String()].Ending.Outcome)
	require.Equal(t, f.at(10*time.Minute), members[healthy.String()].LastConnectedAt.UTC())
	require.True(t, members[pending.String()].InProgress)
	require.Empty(t, members[pending.String()].Failing)
}

// Many later failures by another client do not hide a member's last success.
func TestPersonConnections_MemberHistoryIsNotCutShort(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, member := uuid.New(), uuid.New()
	f.listing(p, gateway, 3*time.Hour, map[uuid.UUID]Happened{member: ResultAllowed})
	for i := range 25 {
		f.listing(p, gateway, time.Hour-time.Duration(i)*time.Minute, map[uuid.UUID]Happened{member: CodeTunnelUnavailable})
	}
	got := f.person(p, member.String(), 24*time.Hour)
	require.Len(t, got, 1)
	require.Equal(t, f.at(3*time.Hour), got[0].LastConnectedAt.UTC())
	require.Equal(t, CodeTunnelUnavailable.name, got[0].Ending.Reason)
}

// Two service connections on one server and app can both be failing.
func TestPersonConnections_IndependentFailuresStay(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	first, second := uuid.New(), uuid.New()
	f.attempt(f.direct(AppDCR), time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(first))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(second))
	got := f.person(p, "", 24*time.Hour)
	require.Len(t, got, 1)
	var services []string
	for _, failing := range got[0].Failing {
		services = append(services, failing.ServiceClientID)
	}
	require.ElementsMatch(t, []string{first.String(), second.String()}, services)
}

func TestFailingNow_OwnEvidenceNeedsOnePerson(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	_, err := ReadFailingNow(t.Context(), f.ch, logsOn, FailingNowFilter{OrganizationID: f.org, OwnEvidence: true}, f.now)
	require.Error(t, err)
}

// Reading a gateway member's own server keeps its listings made through the gateway.
func TestPersonConnections_AMemberServerKeepsItsListings(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, member := uuid.New(), uuid.New()
	f.listing(p, gateway, 10*time.Minute, map[uuid.UUID]Happened{member: CodeTunnelUnavailable})
	got, err := ReadPersonConnections(t.Context(), f.ch, logsOn, PersonFilter{OrganizationID: f.org, ProjectID: f.project, Subject: p.String(), ServerID: member.String(), From: f.at(24 * time.Hour)}, f.now)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(got, func(c PersonConnection) bool { return c.MemberID == member.String() }), "the failed listing is the member's connection")
}

// A connection names the sign-in provider on its latest ending's row, a gateway member's from its latest listing row.
func TestPersonConnections_NameTheSignInProviderOnTheEnding(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	provider, memberProvider := uuid.New(), uuid.New()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p), RemoteSessionIssuer(provider), client(FamilyCursor))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p), client(FamilyClaudeCode))

	gateway, member := uuid.New(), uuid.New()
	at := f.at(10 * time.Minute)
	attempt := AttemptAt(uuid.New(), at, GatewayScope(f.org, f.project, gateway, AppDCR))
	listed, err := RowAt(attempt, StepDiscoveryMember, CodeProviderRejected, false, at, Subject(&p), Member(member), RemoteSessionIssuer(memberProvider))
	require.NoError(t, err)
	done, err := RowAt(attempt, StepDiscoveryListing, ResultListed, true, at, Subject(&p))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{listed, done}))

	byKey := map[string]PersonConnection{}
	for _, c := range f.person(p, "", 24*time.Hour) {
		byKey[c.ClientFamily+"/"+c.MemberID] = c
	}
	require.Equal(t, provider.String(), byKey[FamilyCursor+"/"].SignInProviderID)
	require.Empty(t, byKey[FamilyClaudeCode+"/"].SignInProviderID, "an ending that names no provider")
	require.Equal(t, memberProvider.String(), byKey["/"+member.String()].SignInProviderID)
}
