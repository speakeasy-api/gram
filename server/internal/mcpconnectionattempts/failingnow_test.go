package mcpconnectionattempts

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

type failingFixture struct {
	t       *testing.T
	ch      driver.Conn
	org     string
	project uuid.UUID
	server  uuid.UUID
	now     time.Time
}

func newFailingFixture(t *testing.T) *failingFixture {
	t.Helper()
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	return &failingFixture{t: t, ch: ch, org: "org-" + uuid.NewString(), project: uuid.New(), server: uuid.New(), now: time.Now().UTC()}
}

func (f *failingFixture) at(ago time.Duration) time.Time { return f.now.Add(-ago) }

// attempt writes a one-row attempt that started ago before now and ended at once.
func (f *failingFixture) attempt(scope Scope, ago time.Duration, step Step, what Happened, opts ...Option) {
	f.t.Helper()
	at := f.at(ago)
	r, err := RowAt(AttemptAt(uuid.New(), at, scope), step, what, true, at, opts...)
	require.NoError(f.t, err)
	require.NoError(f.t, AppendRows(f.t.Context(), f.ch, []Row{r}))
}

func (f *failingFixture) direct(app App) Scope { return ServerScope(f.org, f.project, f.server, app) }

// conn is p's connection to a server, gateway or toolset, as the served table keys it.
func (f *failingFixture) conn(p urn.SessionSubject, kind string, server uuid.UUID, app App) Served {
	return Served{
		OrganizationID: f.org, ProjectID: f.project, ServerKind: kind, ServerID: server.String(), MemberID: "",
		SubjectURN: p.String(), AppKey: app.key, ClientFamily: "", RemoteSessionClientID: "", ServedAt: time.Time{}, AnsweredAt: time.Time{},
	}
}

// onServer is p's connection to the direct server.
func (f *failingFixture) onServer(p urn.SessionSubject, app App) Served {
	return f.conn(p, serverKindMCP, f.server, app)
}

// served writes a request on s served ago before now that Speakeasy answered.
func (f *failingFixture) served(s Served, ago time.Duration) {
	f.t.Helper()
	s.ServedAt = f.at(ago)
	require.NoError(f.t, appendServedInto(f.t.Context(), f.ch, lastServedTable, []Served{s}))
}

// answered writes a request on s served ago before now that the server answered.
func (f *failingFixture) answered(s Served, ago time.Duration) {
	f.t.Helper()
	s.ServedAt, s.AnsweredAt = f.at(ago), f.at(ago)
	require.NoError(f.t, appendServedInto(f.t.Context(), f.ch, lastServedTable, []Served{s}))
}

func (f *failingFixture) read(filter FailingNowFilter) []FailingPerson {
	f.t.Helper()
	if filter.OrganizationID == "" {
		filter.OrganizationID = f.org
	}
	got, err := ReadFailingNow(f.t.Context(), f.ch, logsOn, filter, f.now)
	require.NoError(f.t, err)
	return got
}

func (f *failingFixture) failing() []FailingPerson { return f.read(FailingNowFilter{}) }

// client sets the client a row's User-Agent named.
func client(family string) Option { return Option{apply: func(r *Row) { r.ClientFamily = family }} }

// version sets the client version a row's User-Agent named.
func version(v string) Option { return Option{apply: func(r *Row) { r.ClientVersion = v }} }

func person() urn.SessionSubject { return urn.NewUserSubject("user-" + uuid.NewString()) }

// A sign-in reaching its time limit is not a failure: it opens no run, and does not hide or lengthen a real one.
func TestFailingNow_ASignInReachingItsTimeLimitIsNotAFailure(t *testing.T) {
	t.Parallel()
	type failed struct {
		ago  time.Duration
		what Happened
	}
	for _, tc := range []struct {
		name       string
		attempts   []failed
		wantReason string
		wantOpened time.Duration
	}{
		{"only the time limit", []failed{{26 * time.Hour, CodeRefreshTokenExpired}, {30 * time.Minute, CodeRefreshTokenExpired}}, "", 0},
		{"a real failure, then the time limit", []failed{{2 * time.Hour, CodeRefreshTokenRevoked}, {30 * time.Minute, CodeRefreshTokenExpired}}, CodeRefreshTokenRevoked.name, 2 * time.Hour},
		{"the time limit, then a real failure", []failed{{26 * time.Hour, CodeRefreshTokenExpired}, {30 * time.Minute, CodeRefreshTokenRevoked}}, CodeRefreshTokenRevoked.name, 30 * time.Minute},
		{"a real failure, a renewal, then the time limit", []failed{{2 * time.Hour, CodeRefreshTokenRevoked}, {time.Hour, ResultRefreshed}, {30 * time.Minute, CodeRefreshTokenExpired}}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFailingFixture(t)
			p := person()
			for _, a := range tc.attempts {
				f.attempt(f.direct(AppDCR), a.ago, StepInboundToken, a.what, Subject(&p))
			}
			got := f.failing()
			if tc.wantReason == "" {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, tc.wantReason, got[0].Reason)
			require.Equal(t, tc.wantReason, got[0].OpeningReason)
			require.Equal(t, f.at(tc.wantOpened), got[0].OpenedAt.UTC())
			require.Equal(t, uint64(1), got[0].Failures, "the time limit is not counted as a failure")
		})
	}
}

func TestFailingNow_ARetryLoopIsOneEpisode(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	for _, ago := range []time.Duration{40 * time.Minute, 30 * time.Minute, 20 * time.Minute} {
		f.attempt(f.direct(AppDCR), ago, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), Option{apply: func(r *Row) { r.Repeats = 9 }})
	}
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, uint64(30), got[0].Failures)
	require.Equal(t, f.at(40*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, f.at(20*time.Minute), got[0].LastFailureAt.UTC())
	require.Equal(t, PartAppSignIn, got[0].Part)
	require.True(t, got[0].LastWorkedAt.IsZero())
	require.Equal(t, p.String(), got[0].SubjectURN)
}

func TestFailingNow_BlockedDeclinedAndUnfinishedNeverFail(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepMCPRequest, CodePolicyBlocked, Subject(&p))
	f.attempt(GatewayScope(f.org, f.project, uuid.New(), AppDCR), 30*time.Minute, StepMCPRequest, CodeNeedsSignIn, Subject(&p), Member(uuid.New()))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepMCPRequest, CodeMCPToolCallsPaused, Subject(&p))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderSignIn, CodeProviderDenied, Subject(&p))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundSignIn, CodeExpired, Subject(&p))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderSignIn, CodeLoginExpired, Subject(&p))
	require.Empty(t, f.failing())
}

func TestFailingNow_RowsWithNoPersonAreNotCounted(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked)
	anonymous := urn.NewAnonymousSubject(uuid.NewString())
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&anonymous))
	require.Empty(t, f.failing())
}

func TestFailingNow_GracePeriods(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	early, late, outage, setup := person(), person(), person(), person()
	f.attempt(f.direct(AppDCR), 5*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&early))
	f.attempt(f.direct(AppDCR), 15*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&late))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepProviderRefresh, CodeProviderUnavailable, Subject(&outage))
	f.attempt(f.direct(AppDCR), time.Minute, StepMCPRequest, CodeStaticKeyRejected, Subject(&setup))

	got := map[string]bool{}
	for _, p := range f.failing() {
		got[p.SubjectURN] = true
	}
	require.Equal(t, map[string]bool{late.String(): true, setup.String(): true}, got)
}

// How recently someone must have tried is the caller's choice; the read itself lists every broken part.
func TestFailingNow_TriedSinceKeepsWhoTriedSinceThen(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	stopped, trying := person(), person()
	f.attempt(f.direct(AppDCR), 3*24*time.Hour, StepMCPRequest, CodeStaticKeyRejected, Subject(&stopped))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeStaticKeyRejected, Subject(&trying))
	f.attempt(f.direct(AppDCR), 59*time.Minute, StepMCPRequest, CodeStaticKeyRejected, Subject(&trying))

	got := map[string]time.Time{}
	for _, p := range f.failing() {
		got[p.SubjectURN] = p.OpenedAt.UTC()
	}
	require.Equal(t, map[string]time.Time{stopped.String(): f.at(3 * 24 * time.Hour), trying.String(): f.at(3 * time.Hour)}, got, "a failure days old is still broken")

	recent := f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: "", TriedSince: f.at(time.Hour)})
	require.Len(t, recent, 1)
	require.Equal(t, trying.String(), recent[0].SubjectURN)
	require.Equal(t, f.at(3*time.Hour), recent[0].OpenedAt.UTC(), "the run still opens at the first failure")
}

// An attempt with no final row reads as failed only after its live window, so TriedSince counts from then.
// TriedSince applies to the latest failure of the open run, not an older one that ended and became known late.
func TestFailingNow_TriedSinceAppliesToTheOpenRunsLatestFailure(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	started := f.at(90 * time.Minute)
	stopped, err := RowAt(AttemptAt(uuid.New(), started, f.direct(AppDCR)), StepInboundToken, CodeRefreshTokenRevoked, false, started.Add(time.Minute), Subject(&p))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{stopped}))
	f.attempt(f.direct(AppDCR), 80*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p))
	f.attempt(f.direct(AppDCR), 70*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))

	require.Len(t, f.failing(), 1)
	require.Empty(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: "", TriedSince: f.at(40 * time.Minute)}))
}

func TestFailingNow_AnAttemptThatStoppedOnAFailureIsCountedFromWhenItReadsAsFailed(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	started := f.at(90 * time.Minute)
	stopped, err := RowAt(AttemptAt(uuid.New(), started, f.direct(AppDCR)), StepInboundConsent, CodeSessionChanged, false, started.Add(time.Minute), Subject(&p))
	require.NoError(t, err)
	stillLive, err := RowAt(AttemptAt(uuid.New(), f.at(30*time.Minute), f.direct(AppOtherMetadataURL)), StepInboundConsent, CodeSessionChanged, false, f.at(29*time.Minute), Subject(&p))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{stopped, stillLive}))

	got := f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: "", TriedSince: f.at(35 * time.Minute)})
	require.Len(t, got, 1, "the attempt half an hour old may still finish, and the stopped one read as failed half an hour ago")
	require.Equal(t, AppDCR.String(), got[0].AppKey)
	require.Equal(t, started.Add(time.Minute), got[0].OpenedAt.UTC())
	require.Empty(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: "", TriedSince: f.at(25 * time.Minute)}))
}

func TestFailingNow_AnAppSignInFailureEndsOnThatAppsSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p))
	f.attempt(f.direct(AppOtherMetadataURL), 25*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppDCR), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(f.direct(AppDCR), 18*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p), client(FamilyClaudeCode))
	f.attempt(f.direct(AppDCR), 17*time.Minute, StepInboundToken, ResultRefreshed, Subject(&other), client(FamilyCodexCLI))
	got := f.failing()
	require.Len(t, got, 1, "a service sign-in, and another app's, server's, client's or person's sign-in do not show this app signed in")
	require.Equal(t, PartAppSignIn, got[0].Part)

	f.attempt(f.direct(AppDCR), 10*time.Minute, StepInboundToken, ResultRefreshReplayed, Subject(&p))
	require.Empty(t, f.failing(), "a sign-in that names no client is the app's")
}

func TestFailingNow_AnAppSignInFailureEndsOnThatAppsOwnServedRequest(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.answered(f.onServer(other, AppDCR), 30*time.Minute)
	f.answered(f.conn(p, serverKindMCP, uuid.New(), AppDCR), 30*time.Minute)
	f.answered(f.onServer(p, AppOtherMetadataURL), 30*time.Minute)
	otherClient := f.onServer(p, AppDCR)
	otherClient.ClientFamily = FamilyClaudeCode
	f.answered(otherClient, 30*time.Minute)
	f.attempt(f.direct(AppDCR), 25*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p))
	got := f.failing()
	require.Len(t, got, 1, "another person's, server's, app's or client's request, and a service sign-in, do not show this app signed in")
	require.Equal(t, f.at(30*time.Minute), got[0].ServerLastAnsweredAt.UTC(), "the server answers others")

	sameClient := f.onServer(p, AppDCR)
	sameClient.ClientFamily = FamilyCodexCLI
	f.served(sameClient, 20*time.Minute)
	require.Empty(t, f.failing(), "a request Speakeasy served got past the app's sign-in")
}

// An app that cannot sign in stays listed while other apps use the server.
func TestFailingNow_AnAppFaultIsNotEndedByTheServerAnswering(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundAuthorize, CodeRedirectURIMismatch, Subject(&p))
	f.answered(f.onServer(person(), AppDCR), 30*time.Minute)
	require.Len(t, f.failing(), 1)
}

// The app signs in to the gateway, so a request for any member, or the gateway itself, shows it signed in.
func TestFailingNow_AGatewayAppSignInFailureEndsOnAnyOwnRequestThroughIt(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	for _, member := range []string{uuid.NewString(), ""} {
		p := person()
		gateway := uuid.New()
		f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
		f.served(f.conn(p, serverKindMeta, uuid.New(), AppDCR), 30*time.Minute)
		require.Len(t, f.failing(), 1, "another gateway")

		s := f.conn(p, serverKindMeta, gateway, AppDCR)
		s.MemberID = member
		f.served(s, 20*time.Minute)
		require.Empty(t, f.failing(), "member %q", member)
	}
}

// unnamedRenewalsFail writes an unnamed app's working renewal four days ago, then expired renewals on the direct server.
func (f *failingFixture) unnamedRenewalsFail(p urn.SessionSubject, opts ...Option) {
	f.t.Helper()
	f.attempt(f.direct(AppDCR), 96*time.Hour, StepInboundToken, ResultRefreshed, append(opts, Subject(&p))...)
	f.attempt(f.direct(AppDCR), 26*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, append(opts, Subject(&p))...)
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, append(opts, Subject(&p), Option{apply: func(r *Row) { r.Repeats = 1 }})...)
}

// unnamedServed is p's unnamed metadata-URL app's connection to the direct server, as the served table stores it.
func (f *failingFixture) unnamedServed(p urn.SessionSubject) Served {
	s := f.onServer(p, AppOtherMetadataURL)
	s.ClientFamily, s.RemoteSessionClientID = FamilyOther, uuid.NewString()
	return s
}

// unnamedFamilies are the client families an unnamed app's rows can carry.
var unnamedFamilies = []struct{ name, family string }{
	{"no family", ""},
	{"other", FamilyOther},
	{"script", FamilyScript},
	{"browser", FamilyBrowser},
}

// An unnamed app that gave up its expired registration and signed in under another one got in.
func TestFailingNow_AnUnnamedAppSignInFailureEndsOnAnyOwnSignInThere(t *testing.T) {
	t.Parallel()
	for _, tc := range unnamedFamilies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFailingFixture(t)
			p := person()
			f.unnamedRenewalsFail(p, client(tc.family))
			got := f.failing()
			require.Len(t, got, 1)
			require.Equal(t, PartAppSignIn, got[0].Part)
			require.Equal(t, f.at(96*time.Hour), got[0].LastWorkedAt.UTC())

			f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
			require.Empty(t, f.failing())
		})
	}
}

func TestFailingNow_AnUnnamedAppSignInFailureEndsOnAnyOwnServedRequestThere(t *testing.T) {
	t.Parallel()
	for _, tc := range unnamedFamilies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFailingFixture(t)
			p := person()
			f.unnamedRenewalsFail(p, client(tc.family))
			require.Len(t, f.failing(), 1)

			f.answered(f.unnamedServed(p), 10*time.Minute)
			require.Empty(t, f.failing())
		})
	}
}

func TestFailingNow_AnUnnamedAppSignInFailureEndsOnANamedAppsSignInThere(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.unnamedRenewalsFail(p)
	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p), client(FamilyClaudeCode))
	require.Empty(t, f.failing())
}

func TestFailingNow_AnUnnamedAppSignInFailureStaysForOtherServersPeopleAndOrganizations(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.unnamedRenewalsFail(p)
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	otherServer := f.unnamedServed(p)
	otherServer.ServerID = uuid.NewString()
	f.answered(otherServer, 20*time.Minute)
	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&other))
	f.answered(f.unnamedServed(other), 20*time.Minute)
	otherOrg := "org-" + uuid.NewString()
	f.attempt(ServerScope(otherOrg, f.project, f.server, AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	elsewhere := f.unnamedServed(p)
	elsewhere.OrganizationID = otherOrg
	f.answered(elsewhere, 20*time.Minute)
	require.Len(t, f.failing(), 1, "another server's, person's or organization's success does not end it")
}

// The dashboard's own sign-in is the person using Speakeasy, not an app getting in.
func TestFailingNow_AnUnnamedAppSignInFailureStaysAfterTheDashboardSignsIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.unnamedRenewalsFail(p)
	f.attempt(f.direct(AppFirstParty), 20*time.Minute, StepInboundConsent, ResultComplete, Subject(&p), client(FamilyBrowser))
	require.Len(t, f.failing(), 1)
}

func TestFailingNow_AnUnnamedGatewayAppSignInFailureEndsOnAnyOwnRequestThroughAMember(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	require.Len(t, f.failing(), 1)

	s := f.conn(p, serverKindMeta, gateway, AppOtherMetadataURL)
	s.MemberID, s.ClientFamily = uuid.NewString(), FamilyOther
	f.answered(s, 20*time.Minute)
	require.Empty(t, f.failing())
}

// Another app working mid-run restarts it: only the failures after that count.
func TestFailingNow_AnotherAppWorkingInAnUnnamedRunRestartsIt(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.unnamedRenewalsFail(p)
	f.attempt(f.direct(AppOtherMetadataURL), 2*time.Hour, StepInboundToken, ResultCodeIssued, Subject(&p))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(30*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, uint64(2), got[0].Failures, "the 30 minute attempt and its one repeat")
	require.Equal(t, f.at(2*time.Hour), got[0].LastWorkedAt.UTC())
}

// A flow that switched account at consent got only the person handed the token in.
func TestFailingNow_AnAccountSwitchEndsOnlyThePersonHandedTheSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	a, b := person(), person()
	f.unnamedRenewalsFail(a)
	f.unnamedRenewalsFail(b)
	attempt := AttemptAt(uuid.New(), f.at(21*time.Minute), f.direct(AppOtherMetadataURL))
	started, err := RowAt(attempt, StepInboundSignIn, ResultComplete, false, f.at(21*time.Minute), Subject(&a))
	require.NoError(t, err)
	issued, err := RowAt(attempt, StepInboundToken, ResultCodeIssued, true, f.at(20*time.Minute), Subject(&b))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{started, issued}))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, a.String(), got[0].SubjectURN)
}

// An ending row naming no one is credited to the attempt's only user, whatever other subjects it carries.
func TestFailingNow_ASubjectlessSignInIsCreditedToTheAttemptsOnlyUser(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	key, agent := urn.NewAPIKeySubject(uuid.New()), urn.NewAgentSubject(uuid.New())
	f.unnamedRenewalsFail(p)
	attempt := AttemptAt(uuid.New(), f.at(22*time.Minute), f.direct(AppOtherMetadataURL))
	var rows []Row
	for i, who := range []urn.SessionSubject{key, p, agent} {
		r, err := RowAt(attempt, StepInboundSignIn, ResultComplete, false, f.at(22*time.Minute-time.Duration(i)*time.Second), Subject(&who))
		require.NoError(t, err)
		rows = append(rows, r)
	}
	issued, err := RowAt(attempt, StepInboundToken, ResultCodeIssued, true, f.at(20*time.Minute))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, append(rows, issued)))
	require.Empty(t, f.failing())
}

// A sign-in handed to a non-user, such as an agent approved at consent, never ends a person's failure.
func TestFailingNow_ASignInHandedToANonUserLeavesThePersonFailing(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	agent := urn.NewAgentSubject(uuid.New())
	f.unnamedRenewalsFail(p)
	attempt := AttemptAt(uuid.New(), f.at(21*time.Minute), f.direct(AppOtherMetadataURL))
	consented, err := RowAt(attempt, StepInboundConsent, ResultAccepted, false, f.at(21*time.Minute), Subject(&p))
	require.NoError(t, err)
	issued, err := RowAt(attempt, StepInboundToken, ResultCodeIssued, true, f.at(20*time.Minute), Subject(&agent))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{consented, issued}))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, p.String(), got[0].SubjectURN)
}

// A service sign-in is credited to the subject on its own row, so one made after an account switch is the new person's.
func TestFailingNow_AServiceSignInAfterAnAccountSwitchEndsOnlyThatPersonsFailure(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	a, b := person(), person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepProviderRefresh, CodeProviderUnavailable, Subject(&a))
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepProviderRefresh, CodeProviderUnavailable, Subject(&b))
	require.Len(t, f.failing(), 2)

	attempt := AttemptAt(uuid.New(), f.at(32*time.Minute), f.direct(AppDCR))
	consent, err := RowAt(attempt, StepInboundConsent, ResultReviewShown, false, f.at(32*time.Minute), Subject(&a))
	require.NoError(t, err)
	signedIn, err := RowAt(attempt, StepProviderSignIn, ResultSignedIn, false, f.at(31*time.Minute), Subject(&b), Member(f.server))
	require.NoError(t, err)
	issued, err := RowAt(attempt, StepInboundToken, ResultCodeIssued, true, f.at(30*time.Minute), Subject(&b))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{consent, signedIn, issued}))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, a.String(), got[0].SubjectURN)
}

// Later means after the last failed attempt ended; a success at or before it does not end the run.
func TestFailingNow_AnUnnamedAppSignInFailureStaysAfterAnEarlierSuccess(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.unnamedRenewalsFail(p)
	f.attempt(f.direct(AppOtherMetadataURL), 40*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.answered(f.unnamedServed(p), 30*time.Minute)
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(30*time.Minute), got[0].LastWorkedAt.UTC())
}

// A named app that signs in again under another registration got in.
func TestFailingNow_ANamedAppSignInFailureEndsOnItsSignInUnderAnotherRegistration(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p), client(FamilyCodexCLI))
	require.Empty(t, f.failing())
}

// genericThenNamed writes an attempt whose first row is generic and whose failing token row names second, ago before now.
func (f *failingFixture) genericThenNamed(p urn.SessionSubject, ago time.Duration, second string, secondVersion string) uuid.UUID {
	f.t.Helper()
	attempt := AttemptAt(uuid.New(), f.at(ago), f.direct(AppDCR))
	first, err := RowAt(attempt, StepInboundAuthorize, ResultComplete, false, f.at(ago), Subject(&p), client(FamilyScript), version("1.0"))
	require.NoError(f.t, err)
	failed, err := RowAt(attempt, StepInboundToken, CodeRefreshTokenRevoked, true, f.at(ago-time.Minute), Subject(&p), client(second), version(secondVersion))
	require.NoError(f.t, err)
	require.NoError(f.t, AppendRows(f.t.Context(), f.ch, []Row{first, failed}))
	return attempt.ID()
}

// A failure that named its app on a later row is that app's, even after a generic first row.
func TestFailingNow_AFailureNamedOnALaterRowIsThatAppsEpisode(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	id := f.genericThenNamed(p, 41*time.Minute, FamilyCodexCLI, "0.50.0")
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, FamilyCodexCLI, got[0].ClientFamily)
	require.Equal(t, "0.50.0", got[0].ClientVersion)
	require.Equal(t, []EpisodeApp{{Key: AppDCR.String(), Family: FamilyCodexCLI, Version: "0.50.0"}}, got[0].Apps)

	var logs []AttemptSummary
	filter := AttemptFilter{StartedFrom: f.at(time.Hour), StartedBefore: f.now, OrganizationID: f.org}
	require.NoError(t, ReadAttempts(t.Context(), f.ch, filter, func(s AttemptSummary) { logs = append(logs, s) }))
	require.Len(t, logs, 1)
	require.Equal(t, id, logs[0].AttemptID)
	require.Equal(t, FamilyScript, logs[0].ClientFamily, "Connection Logs keeps the earliest family")

	f.attempt(f.direct(AppOtherMetadataURL), 30*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p), client(FamilyClaudeCode))
	require.Len(t, f.failing(), 1, "another named app's sign-in")

	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p), client(FamilyCodexCLI))
	require.Empty(t, f.failing(), "the same app's sign-in")
}

func TestFailingNow_AFailureNamingNoAppKeepsItsEarliestFamily(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.genericThenNamed(p, 41*time.Minute, FamilyOther, "")
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, FamilyScript, got[0].ClientFamily)
	require.Equal(t, "1.0", got[0].ClientVersion)
}

// A named app that keeps failing stays listed while another named app works for the same person.
func TestFailingNow_ANamedAppSignInFailureStaysWhileAnotherNamedAppWorks(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p), client(FamilyClaudeCode))
	claude := f.onServer(p, AppOtherMetadataURL)
	claude.ClientFamily = FamilyClaudeCode
	f.served(claude, 10*time.Minute)
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, FamilyCodexCLI, got[0].ClientFamily)
}

func TestFailingNow_ASuccessAndALaterFailureOpenANewRun(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepInboundToken, CodeSignInRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 45*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(40*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, f.at(45*time.Minute), got[0].LastWorkedAt.UTC())
	require.Equal(t, uint64(2), got[0].Failures)
	require.Equal(t, CodeRefreshTokenRevoked.String(), got[0].OpeningReason)
}

// A run holds one part's failures, so an older failure of another part does not open it or use up its grace.
func TestFailingNow_ARunHoldsOnlyTheFailuresOfItsPart(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 6*time.Hour-time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(f.direct(AppDCR), 2*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	require.Empty(t, f.failing(), "the service sign-in failed two minutes ago, inside its grace")

	q := person()
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&q))
	f.attempt(f.direct(AppDCR), 6*time.Hour-time.Minute, StepInboundToken, ResultCodeIssued, Subject(&q))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&q))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, PartServiceSignIn, got[0].Part)
	require.Equal(t, f.at(20*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, uint64(1), got[0].Failures)
	require.Equal(t, CodeInvalidGrant.String(), got[0].OpeningReason)
}

// Another part failing and recovering later does not hide a part that is still broken.
func TestFailingNow_APartStaysBrokenWhileAnotherRecovers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	f.attempt(f.direct(AppDCR), 15*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 12*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.served(f.onServer(p, AppDCR), 11*time.Minute)
	got := f.failing()
	require.Len(t, got, 1, "a request Speakeasy served did not use the service sign-in")
	require.Equal(t, PartServiceSignIn, got[0].Part)
	require.Equal(t, f.at(50*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, uint64(2), got[0].Failures)
}

// The app signs in to the gateway, so a rejected token on calls to two members is one failure run.
func TestFailingNow_ARejectedBearerOnTwoMembersIsOneEpisode(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	scope := GatewayScope(f.org, f.project, uuid.New(), AppUnverified)
	f.attempt(scope, 40*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p), Member(uuid.New()))
	f.attempt(scope, 30*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p), Member(uuid.New()))
	got := f.failing()
	require.Len(t, got, 1)
	require.Empty(t, got[0].MemberID)
	require.Equal(t, uint64(2), got[0].Failures)
}

// Gate rejections are filed under no verified app; the sign-in that fixes them names the real one.
func TestFailingNow_ARejectedBearerEndsOnASignInByAnyAppOnTheServer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppUnverified), 40*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p))
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppDCR), 30*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p))
	got := f.failing()
	require.Len(t, got, 1, "another server's sign-in and a service sign-in do not show the app signed in")
	require.Equal(t, AppUnverified.String(), got[0].AppKey)
	require.Equal(t, PartAppSignIn, got[0].Part)

	f.attempt(f.direct(AppDCR), 20*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	require.Empty(t, f.failing())
}

// A failure filed under no verified app still names its client, so another client's sign-in or request does not end it.
func TestFailingNow_ARejectedBearerEndsOnlyOnTheSameClient(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppUnverified), 40*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p), client(FamilyClaudeCode))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p), client(FamilyCursor))
	cursor := f.onServer(p, AppDCR)
	cursor.ClientFamily = FamilyCursor
	f.served(cursor, 30*time.Minute)
	require.Len(t, f.failing(), 1, "the person's Cursor working does not show their Claude Code signed in")

	claude := f.onServer(p, AppDCR)
	claude.ClientFamily = FamilyClaudeCode
	f.served(claude, 20*time.Minute)
	require.Empty(t, f.failing())

	q := person()
	f.attempt(f.direct(AppUnverified), 40*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&q), client(FamilyClaudeCode))
	f.attempt(f.direct(AppOtherMetadataURL), 20*time.Minute, StepInboundToken, ResultRefreshed, Subject(&q), client(FamilyClaudeCode))
	require.Empty(t, f.failing(), "the same client's sign-in under any app")
}

// Served rows carry the real app a rejected token's row could not name.
func TestFailingNow_ARejectedBearerEndsOnThePersonsOwnRequestByAnyApp(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppUnverified), 40*time.Minute, StepMCPRequest, CodeInvalidBearerToken, Subject(&p))
	f.answered(f.onServer(person(), AppDCR), 30*time.Minute)
	f.answered(f.conn(p, serverKindMCP, uuid.New(), AppDCR), 30*time.Minute)
	require.Len(t, f.failing(), 1, "another person's request, and this person's on another server, do not show this person signed in")

	f.served(f.onServer(p, AppDCR), 20*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_AServiceSignInFailureEndsOnThePersonsOwnAnswerFromThatMember(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	gateway, member, otherMember := uuid.New(), uuid.New(), uuid.New()
	scope := GatewayScope(f.org, f.project, gateway, AppDCR)
	on := func(who urn.SessionSubject, m string) Served {
		s := f.conn(who, serverKindMeta, gateway, AppDCR)
		s.MemberID = m
		return s
	}
	f.attempt(scope, 40*time.Minute, StepMCPRequest, CodeInvalidRemoteSession, Subject(&p), Member(member))
	f.attempt(scope, 30*time.Minute, StepProviderToken, ResultSignedIn, Subject(&p), Member(otherMember))
	f.attempt(scope, 30*time.Minute, StepProviderToken, ResultSignedIn, Subject(&other), Member(member))
	f.attempt(scope, 30*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p))
	f.answered(on(other, member.String()), 25*time.Minute)
	f.answered(on(p, otherMember.String()), 25*time.Minute)
	f.served(on(p, member.String()), 25*time.Minute)
	f.served(on(p, ""), 25*time.Minute)
	got := f.failing()
	require.Len(t, got, 1, "another member's or person's answer, the app's own sign-in, and requests Speakeasy served do not show this sign-in works")
	require.Equal(t, member.String(), got[0].MemberID)
	require.Equal(t, PartServiceSignIn, got[0].Part)
	require.Equal(t, f.at(25*time.Minute), got[0].ServerLastAnsweredAt.UTC(), "the member serves others")

	f.answered(on(p, member.String()), 20*time.Minute)
	require.Empty(t, f.failing())
}

// A hosted call the service rejected is still served by Speakeasy in the same request, so it must not end the failure.
func TestFailingNow_AServiceSignInFailureIsNotEndedByTheRequestSpeakeasyServed(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	toolset := uuid.New()
	f.attempt(ToolsetScope(f.org, f.project, toolset, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p))
	f.served(f.conn(p, serverKindToolset, toolset, AppDCR), 40*time.Minute-time.Millisecond)
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, PartServiceSignIn, got[0].Part)

	f.answered(f.conn(p, serverKindToolset, toolset, AppDCR), 20*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_AServiceSignInFailureEndsOnlyOnAnAnswerOverTheSameServiceConnection(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	connection := uuid.New()
	using := func(p urn.SessionSubject, id uuid.UUID) Served {
		s := f.onServer(p, AppDCR)
		if id != uuid.Nil {
			s.RemoteSessionClientID = id.String()
		}
		return s
	}

	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(connection))
	f.answered(using(p, uuid.New()), 30*time.Minute)
	require.Len(t, f.failing(), 1, "another service connection")
	f.answered(using(p, connection), 20*time.Minute)
	require.Empty(t, f.failing())

	q := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&q))
	f.answered(using(q, uuid.New()), 20*time.Minute)
	require.Empty(t, f.failing(), "a failure naming no service connection is ended by any of the person's answers there")

	// A row naming no service connection may have used another one, such as a shared credential.
	r := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&r), RemoteSessionClient(connection))
	f.answered(using(r, uuid.Nil), 20*time.Minute)
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, r.String(), got[0].SubjectURN)
}

// A refresh refused because the service sign-in needs renewing is the service's part, whatever step records it.
func TestFailingNow_ARefreshRefusedForTheServiceEndsOnTheServiceSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	for _, code := range []Code{CodeUpstreamReconnectRequired, CodeUpstreamEMARefused} {
		p, q := person(), person()
		f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, code, Subject(&p))
		f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, code, Subject(&q))
		f.served(f.onServer(p, AppDCR), 30*time.Minute)
		f.served(f.onServer(q, AppDCR), 30*time.Minute)
		got := f.failing()
		require.Len(t, got, 2, "%s: the app's token still being served does not show the service sign-in works", code)
		require.Equal(t, PartServiceSignIn, got[0].Part, code.String())

		f.attempt(f.direct(AppFirstParty), 20*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server))
		f.answered(f.onServer(q, AppDCR), 20*time.Minute)
		require.Empty(t, f.failing(), code.String())
	}
}

func TestFailingNow_AServiceSignInFailureEndsOnThatMembersSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, member := uuid.New(), uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p), Member(member))
	require.Len(t, f.failing(), 1)
	// The sign-in is its own attempt, which reaches the provider and names the member.
	f.attempt(ProviderSessionScope(f.org, f.project, AppUnverified), 30*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(member), RemoteSessionClient(uuid.New()))
	require.Empty(t, f.failing())
}

func TestFailingNow_AServiceSignInFailureOnADirectServerEndsOnItsSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepProviderRefresh, CodeProviderUnavailable, Subject(&p))
	f.attempt(f.direct(AppDCR), 45*time.Minute, StepMCPRequest, CodeStoredSignInUnreadable, Subject(&p))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&other))
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppDCR), 40*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p))
	got := f.failing()
	require.Len(t, got, 1, "another person's refresh, and this person's on another server, do not show this sign-in works")
	require.Equal(t, f.at(50*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, uint64(2), got[0].Failures)

	// A check that the server lists tools proves less than a sign-in, so it does not count.
	f.attempt(f.direct(AppFirstParty), 35*time.Minute, StepProviderSignIn, ResultAllowed, Subject(&p), Member(f.server))
	require.Len(t, f.failing(), 1)

	f.attempt(f.direct(AppFirstParty), 30*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server))
	require.Empty(t, f.failing())
}

// Signing in to the service does not show the server's address answers with MCP; only the server answering the person does.
func TestFailingNow_ANotMCPAnswerEndsOnlyOnThePersonsOwnAnswer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, other := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeNotMCPResponse, Subject(&p))
	f.attempt(f.direct(AppFirstParty), 35*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server))
	f.attempt(f.direct(AppDCR), 35*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p))
	f.answered(f.onServer(other, AppDCR), 30*time.Minute)
	got := f.failing()
	require.Len(t, got, 1, "a sign-in, a refresh, or another person's answer does not end it")
	require.Equal(t, PartServiceSignIn, got[0].Part)

	f.answered(f.onServer(p, AppDCR), 20*time.Minute)
	require.Empty(t, f.failing())
}

// A scheduled refresh reaches no server, so only the service connection tells one service from another.
func TestFailingNow_ARefreshWithNoServerEndsOnTheSameServiceConnection(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	connection, otherConnection := uuid.New(), uuid.New()
	background := ProviderSessionScope(f.org, f.project, AppBackground)
	f.attempt(background, 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(connection))
	f.attempt(background, 30*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p), RemoteSessionClient(otherConnection))
	got := f.failing()
	require.Len(t, got, 1)
	require.Empty(t, got[0].ServerID)

	// A refresh a request started names the server, and the same service connection.
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepProviderRefresh, ResultAdoptedConcurrentWinner, Subject(&p), RemoteSessionClient(connection))
	require.Empty(t, f.failing())
}

// Two members of one gateway can use different services, and a row on the gateway alone names neither.
func TestFailingNow_AServiceSignInFailureOnAGatewayAloneNeedsTheSameServiceConnection(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, connection := uuid.New(), uuid.New()
	scope := GatewayScope(f.org, f.project, gateway, AppDCR)
	member := func(id string) Served {
		s := f.conn(p, serverKindMeta, gateway, AppDCR)
		s.MemberID, s.RemoteSessionClientID = uuid.NewString(), id
		return s
	}
	f.attempt(scope, 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(connection))
	f.attempt(scope, 30*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p), RemoteSessionClient(uuid.New()))
	f.attempt(scope, 30*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p))
	f.answered(member(uuid.NewString()), 30*time.Minute)
	f.answered(member(""), 30*time.Minute)
	require.Len(t, f.failing(), 1, "another service's refresh or answer, and ones naming no service, do not show this sign-in works")

	f.answered(member(connection.String()), 25*time.Minute)
	require.Empty(t, f.failing(), "a member's answer over the same service connection")

	q := person()
	f.attempt(scope, 20*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&q), RemoteSessionClient(connection))
	f.attempt(scope, 10*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&q), RemoteSessionClient(connection))
	require.Empty(t, f.failing(), "the same service connection's refresh")
}

// A gateway failure naming no service connection could be any member's, so no member's answer ends it.
func TestFailingNow_AGatewayServiceFailureNamingNoConnectionIsNotEndedByAMember(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p))
	s := f.conn(p, serverKindMeta, gateway, AppDCR)
	s.MemberID, s.RemoteSessionClientID = uuid.NewString(), uuid.NewString()
	f.answered(s, 20*time.Minute)
	require.Len(t, f.failing(), 1)
}

// A failure at a gateway's own gate names no member or service connection; the gateway serving the person again ends it.
func TestFailingNow_AGatewayGateFailureEndsWhenTheGatewayServesThePersonAgain(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	for _, code := range []Code{CodeRemoteSessionUnavailable, CodeStoredSignInUnreadable, CodeInternalError} {
		p, other := person(), person()
		gateway := uuid.New()
		f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, code, Subject(&p), client(FamilyClaudeCode))
		f.served(f.conn(p, serverKindMeta, gateway, AppDCR), 45*time.Minute)
		f.served(f.conn(other, serverKindMeta, gateway, AppDCR), 30*time.Minute)
		f.served(f.conn(p, serverKindMeta, uuid.New(), AppDCR), 30*time.Minute)
		got := f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: gateway.String(), TriedSince: time.Time{}})
		require.Len(t, got, 1, "%s: an earlier request, another person's, and another gateway's do not show the gate lets this person through", code)
		require.Equal(t, PartServiceSignIn, got[0].Part, code.String())

		f.served(f.conn(p, serverKindMeta, gateway, AppOtherMetadataURL), 20*time.Minute)
		require.Empty(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: gateway.String(), TriedSince: time.Time{}}), code.String())
	}

	// A gateway failure naming a service connection was not recorded at the gate.
	p, gateway := person(), uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(uuid.New()))
	f.served(f.conn(p, serverKindMeta, gateway, AppDCR), 20*time.Minute)
	require.Len(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: gateway.String(), TriedSince: time.Time{}}), 1)
}

// The gate could not check the token, which every request there goes through, so anyone getting through ends it.
func TestFailingNow_AGateCheckOutageEndsWhenAnyMemberAnswers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	gateway := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppUnverified), 40*time.Minute, StepMCPRequest, CodeAuthCheckUnavailable, Subject(&p), client(FamilyClaudeCode))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, PartServer, got[0].Part)
	require.True(t, got[0].ServerLastAnsweredAt.IsZero())

	s := f.conn(someone, serverKindMeta, gateway, AppDCR)
	s.MemberID = uuid.NewString()
	f.answered(s, 39*time.Minute)
	require.Empty(t, f.failing())
}

// The kill switch check runs only on tool calls, so another caller's answer does not show it works.
func TestFailingNow_AKillSwitchCheckOutageEndsOnlyOnTheCallersOwnAnswer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeKillswitchCheckUnavailable, Subject(&p))
	f.answered(f.onServer(someone, AppDCR), 30*time.Minute)
	require.Len(t, f.failing(), 1)

	f.answered(f.onServer(p, AppDCR), 20*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_AServerFailureEndsWhenItAnswersAnyone(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	f.answered(f.onServer(someone, AppDCR), 2*time.Hour)
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.answered(f.conn(someone, serverKindMCP, uuid.New(), AppDCR), 35*time.Minute)
	f.served(f.onServer(someone, AppDCR), 33*time.Minute)
	throughGateway := f.conn(someone, serverKindMeta, uuid.New(), AppDCR)
	throughGateway.MemberID = f.server.String()
	f.answered(throughGateway, 32*time.Minute)
	f.attempt(f.direct(AppDCR), 31*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p))
	f.attempt(f.direct(AppDCR), 31*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p))

	got := f.failing()
	require.Len(t, got, 1, "another server answering, Speakeasy serving, the server answering through a gateway, and the person's sign-ins are not this server answering")
	require.Equal(t, PartServer, got[0].Part)
	require.Equal(t, f.at(2*time.Hour), got[0].LastWorkedAt.UTC())
	require.Equal(t, got[0].LastWorkedAt, got[0].ServerLastAnsweredAt)

	f.answered(f.onServer(someone, AppDCR), 30*time.Minute)
	require.Empty(t, f.failing())
}

// The served table keeps only the latest time, so an answer between two failures shows only while nothing later replaced it.
func TestFailingNow_AServerRunOpensAfterTheLastAnswer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.answered(f.onServer(person(), AppDCR), 40*time.Minute)
	f.attempt(f.direct(AppDCR), 35*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.attempt(f.direct(AppDCR), 34*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(35*time.Minute), got[0].OpenedAt.UTC())
	require.Equal(t, f.at(34*time.Minute), got[0].LastFailureAt.UTC())
	require.Equal(t, f.at(40*time.Minute), got[0].LastWorkedAt.UTC())
	require.Equal(t, uint64(2), got[0].Failures)
}

// Writes for one connection fold into its row later, so the read takes the latest of them.
func TestFailingNow_UnmergedServedRowsReadAsTheLatest(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.answered(f.onServer(someone, AppDCR), 30*time.Minute)
	f.answered(f.onServer(someone, AppDCR), 50*time.Minute)
	require.Empty(t, f.failing(), "the older answer inserted last does not replace the newer one")
}

func TestFailingNow_AnotherOrganizationsServedRowsNeverEndAFailure(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p))
	elsewhere := f.onServer(p, AppDCR)
	elsewhere.OrganizationID = "org-" + uuid.NewString()
	f.answered(elsewhere, 20*time.Minute)
	got := f.failing()
	require.Len(t, got, 2)
	for _, g := range got {
		require.True(t, g.ServerLastAnsweredAt.IsZero())
	}
}

// Two apps registered the same way are two connections: one recovering leaves the other failing.
func TestFailingNow_OneAppRecoveringLeavesAnotherFailing(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 50*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyCodexCLI))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), client(FamilyClaudeCode))
	f.attempt(f.direct(AppDCR), 20*time.Minute, StepInboundToken, ResultRefreshed, Subject(&p), client(FamilyClaudeCode))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, FamilyCodexCLI, got[0].ClientFamily)
	require.Equal(t, f.at(50*time.Minute), got[0].OpenedAt.UTC())
}

// A timed-out attempt is decided by its last row, so that row names the member that failed.
func TestFailingNow_AnUnfinishedAttemptNamesTheMemberOfItsLastRow(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, first, last := uuid.New(), uuid.New(), uuid.New()
	started := f.at(90 * time.Minute)
	attempt := AttemptAt(uuid.New(), started, GatewayScope(f.org, f.project, gateway, AppDCR))
	a, err := RowAt(attempt, StepMCPRequest, CodeProviderRateLimited, false, started.Add(time.Minute), Subject(&p), Member(first))
	require.NoError(t, err)
	b, err := RowAt(attempt, StepMCPRequest, CodeProviderUnreachable, false, started.Add(2*time.Minute), Subject(&p), Member(last))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{a, b}))
	answer := f.conn(person(), serverKindMeta, gateway, AppDCR)
	answer.MemberID = first.String()
	f.answered(answer, 20*time.Minute)

	got := f.failing()
	require.Len(t, got, 1, "the first member working does not show the last one does")
	require.Equal(t, last.String(), got[0].MemberID)
	require.Equal(t, PartServer, got[0].Part)
}

func TestFailingNow_AMembersFailureEndsOnlyWhenThatMemberAnswersThroughTheGateway(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	gateway, member, otherMember := uuid.New(), uuid.New(), uuid.New()
	through := func(g, m uuid.UUID) Served {
		s := f.conn(someone, serverKindMeta, g, AppDCR)
		s.MemberID = m.String()
		return s
	}
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p), Member(member))
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p), Member(otherMember))
	f.answered(through(gateway, otherMember), 30*time.Minute)
	f.answered(through(uuid.New(), member), 30*time.Minute)
	f.served(f.conn(someone, serverKindMeta, gateway, AppDCR), 30*time.Minute)

	got := f.failing()
	require.Len(t, got, 1, "the other member answered, this one did not answer through this gateway")
	require.Equal(t, member.String(), got[0].MemberID)
	require.Len(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: member.String(), TriedSince: time.Time{}}), 1)
	require.Empty(t, f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: uuid.NewString(), TriedSince: time.Time{}}))

	f.answered(through(gateway, member), 20*time.Minute)
	require.Empty(t, f.failing())
}

// A gateway's own check failing names no member, and any member answering through it shows the check works.
func TestFailingNow_AGatewaysFailureEndsWhenAnyMemberAnswersThroughIt(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	gateway := uuid.New()
	through := func(g uuid.UUID) Served {
		s := f.conn(someone, serverKindMeta, g, AppDCR)
		s.MemberID = uuid.NewString()
		return s
	}
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeAuthCheckUnavailable, Subject(&p))
	f.answered(through(uuid.New()), 35*time.Minute)
	f.served(f.conn(someone, serverKindMeta, gateway, AppDCR), 35*time.Minute)
	require.Len(t, f.failing(), 1, "another gateway's member, and the gateway serving its own request")

	f.answered(through(gateway), 30*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_AListingFailureEndsWhenTheMemberAnswers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	gateway, member := uuid.New(), uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepDiscoveryMember, CodeTunnelUnavailable, Subject(&p), Member(member))

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, member.String(), got[0].MemberID)
	require.Equal(t, PartServer, got[0].Part)

	s := f.conn(person(), serverKindMeta, gateway, AppDCR)
	s.MemberID = member.String()
	f.answered(s, 10*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_AToolsetFailureEndsWhenItsBackendAnswers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	toolset := uuid.New()
	f.attempt(ToolsetScope(f.org, f.project, toolset, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderServerError, Subject(&p))
	f.answered(f.conn(someone, serverKindToolset, uuid.New(), AppDCR), 30*time.Minute)
	f.answered(f.conn(someone, serverKindMCP, toolset, AppDCR), 30*time.Minute)
	f.served(f.conn(someone, serverKindToolset, toolset, AppDCR), 30*time.Minute)
	got := f.failing()
	require.Len(t, got, 1, "another toolset, another kind, and a listing Speakeasy served did not answer")
	require.True(t, got[0].ServerLastAnsweredAt.IsZero())

	f.answered(f.conn(someone, serverKindToolset, toolset, AppDCR), 20*time.Minute)
	require.Empty(t, f.failing())
}

func TestFailingNow_TheProviderFilterReadsTheAttemptsProvider(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, q := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), Provider("https://auth.example.com"))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&q), Provider("https://other.example.com"))
	// A listing row's host is its member's upstream, not a provider.
	f.attempt(GatewayScope(f.org, f.project, uuid.New(), AppDCR), 40*time.Minute, StepDiscoveryMember, CodeTunnelUnavailable, Subject(&q), Member(uuid.New()), Provider("https://auth.example.com"))

	got := f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "auth.example.com", ServerID: "", TriedSince: time.Time{}})
	require.Len(t, got, 1)
	require.Equal(t, p.String(), got[0].SubjectURN)
	require.Len(t, f.failing(), 3)
}

// A company sign-in is renewed for a person, not an app or a server.
// First-party sign-in has no token step: it connects on consent.
func TestFailingNow_AFirstPartyFailureEndsOnAFirstPartySignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, q := person(), person()
	f.attempt(f.direct(AppFirstParty), 40*time.Minute, StepInboundConsent, CodeConnectionCatalogExpired, Subject(&p))
	f.attempt(f.direct(AppUnverified), 40*time.Minute, StepInboundConsent, CodeConnectionCatalogExpired, Subject(&q))
	f.attempt(f.direct(AppCodeMode), 30*time.Minute, StepInboundConsent, ResultComplete, Subject(&q))
	got := f.failing()
	require.Len(t, got, 2, "another app's consent completing is not a sign-in")

	f.attempt(f.direct(AppFirstParty), 20*time.Minute, StepInboundConsent, ResultComplete, Subject(&p))
	got = f.failing()
	require.Len(t, got, 1)
	require.Equal(t, q.String(), got[0].SubjectURN)
}

func TestFailingNow_ACompanySignInRenewalEndsOnTheNextRenewal(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	connection := uuid.New()
	company := IdentityProviderScope(f.org, AppUnverified)
	f.attempt(company, 40*time.Minute, StepSignInRenewal, CodeRenewalRefused, Subject(&p), RemoteSessionClient(connection))
	f.attempt(company, 30*time.Minute, StepSignInRenewal, ResultRenewed, Subject(&p), RemoteSessionClient(uuid.New()))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	require.Len(t, f.failing(), 1, "another company connection's renewal and a server sign-in are not this renewal")

	f.attempt(company, 20*time.Minute, StepSignInRenewal, ResultRenewed, Subject(&p), RemoteSessionClient(connection))
	require.Empty(t, f.failing())
}

func TestFailingNow_AnOrganizationWithLogsOffGetsNothing(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	got, err := ReadFailingNow(t.Context(), f.ch, func(context.Context, string) (bool, error) { return false, nil }, FailingNowFilter{OrganizationID: f.org, ProviderHost: "", ServerID: "", TriedSince: time.Time{}}, f.now)
	require.ErrorIs(t, err, ErrLogsOff)
	require.Empty(t, got)
}

// Evidence must be strictly later than the failure to end it.
func TestFailingNow_EvidenceAtTheSameTimeAsTheFailureDoesNotEndIt(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, q, someone := person(), person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.served(f.onServer(p, AppDCR), 40*time.Minute)

	toolset := uuid.New()
	f.attempt(ToolsetScope(f.org, f.project, toolset, AppDCR), 50*time.Minute, StepMCPRequest, CodeProviderServerError, Subject(&q))
	f.attempt(ToolsetScope(f.org, f.project, toolset, AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderServerError, Subject(&q))
	f.answered(f.conn(someone, serverKindToolset, toolset, AppDCR), 40*time.Minute)

	got := map[string]FailingPerson{}
	for _, g := range f.failing() {
		got[g.SubjectURN] = g
	}
	require.Len(t, got, 2)
	require.Equal(t, uint64(1), got[p.String()].Failures)
	require.Equal(t, f.at(40*time.Minute), got[p.String()].LastWorkedAt.UTC())
	require.Equal(t, StartEarliestSeen, got[p.String()].Start, "working at the failure's time is not working before it")
	require.Equal(t, uint64(1), got[q.String()].Failures, "the failure at the answer's time counts in the run")
	require.Equal(t, f.at(40*time.Minute), got[q.String()].OpenedAt.UTC())
}

func TestFailingNow_TheServerFilterKeepsADirectServer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, q := person(), person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&p))
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderUnreachable, Subject(&q))
	got := f.read(FailingNowFilter{OrganizationID: "", ProviderHost: "", ServerID: f.server.String(), TriedSince: time.Time{}})
	require.Len(t, got, 1)
	require.Equal(t, p.String(), got[0].SubjectURN)
}

func TestFailingNow_ALogsCheckErrorFailsTheRead(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	broken := errors.New("settings unavailable")
	_, err := ReadFailingNow(t.Context(), f.ch, func(context.Context, string) (bool, error) { return false, broken }, FailingNowFilter{OrganizationID: f.org, ProviderHost: "", ServerID: "", TriedSince: time.Time{}}, f.now)
	require.ErrorIs(t, err, broken)
	require.NotErrorIs(t, err, ErrLogsOff)
}

func TestFailingNow_AGatewayFailureWithNoMemberReportsWhenAnyMemberLastAnswered(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, someone := person(), person()
	gateway := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), 40*time.Minute, StepMCPRequest, CodeAuthCheckUnavailable, Subject(&p))
	for _, ago := range []time.Duration{3 * time.Hour, 2 * time.Hour} {
		s := f.conn(someone, serverKindMeta, gateway, AppDCR)
		s.MemberID = uuid.NewString()
		f.answered(s, ago)
	}
	f.served(f.conn(someone, serverKindMeta, gateway, AppDCR), 30*time.Minute)
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(2*time.Hour), got[0].ServerLastAnsweredAt.UTC(), "the latest member answer; the gateway serving its own request is not an answer")
}

func TestFailingNow_AnEpisodeNamesItsLatestFailure(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), Provider("https://old.example.com"), client(FamilyCursor), version("1.0.0"))
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p), Provider("https://auth.example.com"), client(FamilyCursor), version("1.2.0"))
	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, StepMCPRequest.String(), got[0].Step)
	require.Equal(t, "1.2.0", got[0].ClientVersion)
	require.Equal(t, "auth.example.com", got[0].ProviderHost)
	require.Equal(t, CodeInvalidGrant.String(), got[0].OpeningReason)
	require.Equal(t, CodeProviderRejected.String(), got[0].Reason)
}

// More server ids than one batch are read in batches, every row kept and none from other servers.
func TestReadServedByFamily_ReadsInBatches(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	failing := make([]FailingPerson, 0, servedByFamilyBatch+1)
	for range servedByFamilyBatch + 1 {
		failing = append(failing, FailingPerson{Episode: Episode{ServerKind: serverKindMCP, ServerID: uuid.NewString()}})
	}
	first, last := f.conn(person(), serverKindMCP, uuid.MustParse(failing[0].ServerID), AppDCR), f.conn(person(), serverKindMCP, uuid.MustParse(failing[servedByFamilyBatch].ServerID), AppDCR)
	f.served(first, time.Minute)
	f.answered(last, 2*time.Minute)
	f.served(f.conn(person(), serverKindMCP, uuid.New(), AppDCR), time.Minute)

	got, err := ReadServedByFamily(t.Context(), f.ch, f.org, uuid.Nil, failing)
	require.NoError(t, err)
	byServer := map[string]ServedByFamily{}
	for _, s := range got {
		byServer[s.ServerID] = s
	}
	require.Len(t, byServer, 2)
	require.True(t, byServer[first.ServerID].LastAnsweredAt.IsZero(), "served by Speakeasy only")
	require.Equal(t, f.at(2*time.Minute), byServer[last.ServerID].LastAnsweredAt.UTC())
}

func TestReadServedByFamily_NeverReturnsAnotherOrganizationsRows(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	other := newFailingFixture(t)
	other.server = f.server
	mine := f.onServer(person(), AppDCR)
	mine.ClientFamily = FamilyCursor
	theirs := other.onServer(person(), AppDCR)
	theirs.ClientFamily = FamilyClaudeCode
	f.served(mine, time.Minute)
	other.served(theirs, time.Minute)

	got, err := ReadServedByFamily(t.Context(), f.ch, f.org, uuid.Nil, []FailingPerson{{Episode: Episode{ServerKind: serverKindMCP, ServerID: f.server.String()}}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, FamilyCursor, got[0].ClientFamily)
	require.Equal(t, f.at(time.Minute), got[0].LastServedAt.UTC())
}

// The version comes from the row that named the client, never from another row of the attempt.
func TestFailingNow_TheVersionComesFromTheRowThatNamedTheClient(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	started := f.at(time.Hour)
	attempt := AttemptAt(uuid.New(), started, f.direct(AppDCR))
	named, err := RowAt(attempt, StepMCPRequest, CodeStaticKeyRejected, false, started, Subject(&p), client(FamilyCursor))
	require.NoError(t, err)
	generic, err := RowAt(attempt, StepMCPRequest, CodeStaticKeyRejected, true, started.Add(time.Second), Subject(&p), client(FamilyScript), version("8.7"))
	require.NoError(t, err)
	require.NoError(t, AppendRows(t.Context(), f.ch, []Row{named, generic}))

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, FamilyCursor, got[0].ClientFamily)
	require.Empty(t, got[0].ClientVersion)
}

// Reading served connections in batches of one finds what one query finds.
func TestFailingNow_ReadsServedConnectionsInBatches(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	var failures []failure
	fail := func(p urn.SessionSubject, kind string, server uuid.UUID) {
		failures = append(failures, failure{a: attemptFacts{AttemptSummary: AttemptSummary{ServerKind: kind, ServerID: server.String(), SubjectURN: p.String()}}})
	}
	// Two people on one server fall in different batches of one.
	shared := uuid.New()
	for range 2 {
		p := person()
		fail(p, serverKindMCP, shared)
		f.answered(f.conn(p, serverKindMCP, shared, AppDCR), time.Minute)
	}
	// A gateway member's row sits at a batch boundary.
	gateway, onMember := uuid.New(), person()
	fail(onMember, serverKindMeta, gateway)
	memberRow := f.conn(onMember, serverKindMeta, gateway, AppDCR)
	memberRow.MemberID = uuid.NewString()
	f.answered(memberRow, time.Minute)
	alone, server := person(), uuid.New()
	fail(alone, serverKindMCP, server)
	f.answered(f.conn(alone, serverKindMCP, server, AppDCR), time.Minute)

	oneServed, oneAnswers, err := readServed(t.Context(), f.ch, f.org, uuid.Nil, failures, servedBatch, true)
	require.NoError(t, err)
	require.Len(t, oneServed, 4)
	require.Len(t, oneAnswers, 3)
	require.True(t, slices.ContainsFunc(oneServed, func(s lastServed) bool { return s.MemberID == memberRow.MemberID }))
	served, answers, err := readServed(t.Context(), f.ch, f.org, uuid.Nil, failures, 1, true)
	require.NoError(t, err)
	require.ElementsMatch(t, oneServed, served)
	require.ElementsMatch(t, oneAnswers, answers)
	none, noAnswers, err := readServed(t.Context(), f.ch, f.org, uuid.Nil, nil, 1, true)
	require.NoError(t, err)
	require.Empty(t, none, "nothing failing reads nothing")
	require.Empty(t, noAnswers)
}

// A project's read leaves out other projects and organization gateways.
func TestFailingNow_KeepsOneProject(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	for _, scope := range []Scope{f.direct(AppDCR), ServerScope(f.org, uuid.New(), uuid.New(), AppDCR), OrganizationGatewayScope(f.org, uuid.New(), AppDCR)} {
		p := urn.NewUserSubject("user-" + uuid.NewString())
		f.attempt(scope, time.Hour, StepMCPRequest, CodeStaticKeyRejected, Subject(&p))
	}
	require.Len(t, f.failing(), 3)
	got := f.read(FailingNowFilter{ProjectID: f.project})
	require.Len(t, got, 1)
	require.Equal(t, f.project, got[0].ProjectID)
}

// Served and answered rows in another project never end this project's failures.
func TestFailingNow_ServedRowsOfAnotherProjectEndNothing(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	f.attempt(f.direct(AppDCR), time.Hour, StepMCPRequest, CodeProviderServerError, Subject(&p))
	foreign := f.onServer(p, AppDCR)
	foreign.ProjectID = uuid.New()
	f.answered(foreign, 10*time.Minute)

	require.Len(t, f.read(FailingNowFilter{ProjectID: f.project}), 1, "another project's answer does not end it")
	require.Empty(t, f.read(FailingNowFilter{}), "read across projects, the answer ends it")
}

// A project's read, and so its row cap, leaves out the failing people's other projects except their service sign-ins.
func TestFailingNow_AProjectReadsOtherProjectsOnlyForServiceSignIns(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	member := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, uuid.New(), AppDCR), 40*time.Minute, StepMCPRequest, CodeProviderRejected, Subject(&p), Member(member))
	sibling := uuid.New()
	for i := range 20 {
		f.attempt(ServerScope(f.org, sibling, uuid.New(), AppDCR), time.Duration(i+1)*time.Minute, StepMCPRequest, CodeStaticKeyRejected, Subject(&p))
		f.attempt(ServerScope(f.org, sibling, uuid.New(), AppDCR), time.Duration(i+1)*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&p))
	}
	filter := FailingNowFilter{OrganizationID: f.org, ProjectID: f.project, IssuerID: uuid.Nil, IssuerServerIDs: nil, ProviderHost: "", ServerID: "", TriedSince: time.Time{}}
	from := f.now.Add(-EpisodeLookback)
	attempts, err := readEpisodeAttempts(t.Context(), f.ch, filter, from, from, f.now)
	require.NoError(t, err)
	require.Len(t, attempts, 1, "the other project's attempts can end nothing here")
	require.Len(t, f.read(FailingNowFilter{ProjectID: f.project}), 1)

	f.attempt(OrganizationGatewayScope(f.org, uuid.New(), AppDCR), 30*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(member))
	attempts, err = readEpisodeAttempts(t.Context(), f.ch, filter, from, from, f.now)
	require.NoError(t, err)
	require.Len(t, attempts, 2, "a sign-in to the member through an organization gateway is read")
	require.Empty(t, f.read(FailingNowFilter{ProjectID: f.project}), "and ends the failure")
}

// Served-by-family rows of another project do not count for this one.
func TestReadServedByFamily_KeepsOneProject(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	foreign := f.onServer(p, AppDCR)
	foreign.ProjectID = uuid.New()
	f.answered(foreign, time.Minute)
	failing := []FailingPerson{{Episode: Episode{ServerKind: serverKindMCP, ServerID: f.server.String()}}}
	got, err := ReadServedByFamily(t.Context(), f.ch, f.org, f.project, failing)
	require.NoError(t, err)
	require.Empty(t, got)
	got, err = ReadServedByFamily(t.Context(), f.ch, f.org, uuid.Nil, failing)
	require.NoError(t, err)
	require.Len(t, got, 1)
}

// providerRead reads as one provider's page does: its project, its servers and the provider itself.
func (f *failingFixture) providerRead(issuer uuid.UUID) []FailingPerson {
	return f.read(FailingNowFilter{ProjectID: f.project, IssuerID: issuer, IssuerServerIDs: []string{f.server.String()}})
}

// failServiceSignIn has p fail to sign in to the direct server's service, stamped with issuer, 40 minutes ago, with connection.
func (f *failingFixture) failServiceSignIn(p urn.SessionSubject, issuer, connection uuid.UUID) {
	f.t.Helper()
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), UserSessionIssuer(issuer), RemoteSessionClient(connection))
	require.Len(f.t, f.providerRead(issuer), 1)
}

// Signing in to the service again through another provider's gateway, whose member is the failing server, ends it.
func TestFailingNow_AProviderPageCountsASignInThroughAnotherProvidersGateway(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, issuer := person(), uuid.New()
	f.failServiceSignIn(p, issuer, uuid.New())
	f.attempt(GatewayScope(f.org, f.project, uuid.New(), AppDCR), 20*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server), UserSessionIssuer(uuid.New()))
	require.Empty(t, f.providerRead(issuer))
}

// Signing in to the service again through the organization gateway, which has no project, ends it.
func TestFailingNow_AProviderPageCountsASignInThroughTheOrganizationGateway(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, issuer := person(), uuid.New()
	f.failServiceSignIn(p, issuer, uuid.New())
	f.attempt(OrganizationGatewayScope(f.org, uuid.New(), AppDCR), 20*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server))
	require.Empty(t, f.providerRead(issuer))
}

// A background refresh on the same service connection, with no server and no provider, ends it.
func TestFailingNow_AProviderPageCountsABackgroundRefresh(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, issuer, connection := person(), uuid.New(), uuid.New()
	f.failServiceSignIn(p, issuer, connection)
	f.attempt(ProviderSessionScope(f.org, f.project, AppBackground), 20*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p), RemoteSessionClient(connection))
	require.Empty(t, f.providerRead(issuer))
}

// The same sign-in in another organization ends nothing here.
func TestFailingNow_AProviderPageIgnoresAnotherOrganizationsSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, issuer, connection := person(), uuid.New(), uuid.New()
	f.failServiceSignIn(p, issuer, connection)
	other := "org-" + uuid.NewString()
	f.attempt(ServerScope(other, f.project, f.server, AppDCR), 20*time.Minute, StepProviderSignIn, ResultSignedIn, Subject(&p), Member(f.server))
	f.attempt(ProviderSessionScope(other, f.project, AppBackground), 20*time.Minute, StepProviderRefresh, ResultRefreshed, Subject(&p), RemoteSessionClient(connection))
	require.Len(t, f.providerRead(issuer), 1)
}

// Failures of the same person on another provider's servers, or in another project, are not this page's.
func TestFailingNow_AProviderPageKeepsOnlyItsOwnFailures(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p, issuer := person(), uuid.New()
	f.attempt(ServerScope(f.org, f.project, uuid.New(), AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), UserSessionIssuer(uuid.New()))
	f.attempt(ServerScope(f.org, uuid.New(), f.server, AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	f.attempt(f.direct(AppDCR), 40*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p), UserSessionIssuer(uuid.New()))
	require.Empty(t, f.providerRead(issuer), "another provider's server, another project, and a row stamped only with another provider")
	f.attempt(f.direct(AppDCR), 30*time.Minute, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	require.Len(t, f.providerRead(issuer), 1)
}

func TestEpisode_BackingServerIDAndOnMCPServer(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	cases := []struct {
		name    string
		episode Episode
		backing string
		onMCP   bool
	}{
		{"a direct server", Episode{ServerKind: serverKindMCP, ServerID: strings.ToUpper(id.String())}, id.String(), true},
		{"a gateway member", Episode{ServerKind: serverKindMeta, ServerID: "gw", MemberID: id.String()}, id.String(), true},
		{"a gateway with no member", Episode{ServerKind: serverKindMeta, ServerID: id.String()}, "", true},
		{"a toolset", Episode{ServerKind: serverKindToolset, ServerID: id.String()}, "", true},
		{"an authorization server", Episode{ServerKind: serverKindAuthorizationServer, ServerID: "https://auth.example.com"}, "", false},
		{"no server", Episode{ServerKind: serverKindIdentityProvider, ServerID: ""}, "", false},
		{"an MCP server with no id", Episode{ServerKind: serverKindMCP, ServerID: ""}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.backing, tc.episode.BackingServerID())
			require.Equal(t, tc.onMCP, tc.episode.OnMCPServer())
		})
	}
}

func TestReadServedByFamily_ReadsOnlyMCPServers(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	issuer := Served{OrganizationID: f.org, ProjectID: f.project, ServerKind: serverKindAuthorizationServer, ServerID: "https://auth.example.com", SubjectURN: person().String(), ClientFamily: FamilyCursor}
	f.served(issuer, time.Minute)

	got, err := ReadServedByFamily(t.Context(), f.ch, f.org, uuid.Nil, []FailingPerson{{Episode: Episode{ServerKind: serverKindAuthorizationServer, ServerID: issuer.ServerID}}})
	require.NoError(t, err)
	require.Empty(t, got)
}

// A failure whose ending names nobody, on an attempt two people touched, is neither's; one
// that names its person is theirs even when an anonymous caller started the attempt.
func TestFailingNow_APersonsReadCreditsTheEnding(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	a, b := person(), person()
	f.rows(f.direct(AppDCR), time.Hour,
		f.row(StepInboundConsent, ResultReviewShown, false, Subject(&a)),
		f.row(StepInboundToken, ResultCodeIssued, false, Subject(&b)),
		f.row(StepMCPRequest, CodeTunnelUnavailable, true))
	require.Empty(t, f.read(FailingNowFilter{Subject: a.String()}))
	require.Empty(t, f.read(FailingNowFilter{Subject: b.String()}))

	c := person()
	anonymous := urn.NewAnonymousSubject(uuid.NewString())
	f.rows(f.direct(AppDCR), time.Hour,
		f.row(StepInboundAuthorize, ResultAccepted, false, Subject(&anonymous)),
		f.row(StepMCPRequest, CodeTunnelUnavailable, true, Subject(&c)))
	require.Len(t, f.read(FailingNowFilter{Subject: c.String()}), 1)
}

// A run's start is known only when the part was seen working after the start of what was read, StartedFrom included.
func TestReadFailingNow_SaysWhetherTheRunsStartIsKnown(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	known, unknown, before := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	edge, folded := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	f.attempt(f.direct(AppDCR), 270*time.Minute, StepInboundToken, ResultCodeIssued, Subject(&edge))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&edge))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, ResultCodeIssued, Subject(&folded))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&folded), Option{apply: func(r *Row) { r.Repeats = 2 }})
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, ResultCodeIssued, Subject(&known))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&known))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&unknown))
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepInboundToken, ResultCodeIssued, Subject(&before))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&before))

	starts := func(filter FailingNowFilter) map[string]Start {
		out := map[string]Start{}
		for _, e := range f.read(filter) {
			out[e.SubjectURN] = e.Start
			require.Equal(t, f.at(2*time.Hour), e.OpenedAt)
		}
		return out
	}
	require.Equal(t, map[string]Start{
		known.String(): StartFirstFailure, unknown.String(): StartEarliestSeen, before.String(): StartFirstFailure, edge.String(): StartFirstFailure,
		folded.String(): StartEarliestSeen,
	}, starts(FailingNowFilter{}), "a folded opening row stands for earlier failures")
	require.Equal(t, map[string]Start{
		known.String(): StartFirstFailure, unknown.String(): StartEarliestSeen, before.String(): StartEarliestSeen, edge.String(): StartEarliestSeen,
		folded.String(): StartEarliestSeen,
	}, starts(FailingNowFilter{StartedFrom: f.at(5 * time.Hour)}), "a sign-in before what was read, or within its first hour, leaves the start unknown")
}

// A later row the limiter folded repeats into may hold failures from before the run's first row.
func TestReadFailingNow_ALaterFoldedRowLeavesTheStartUnknown(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, ResultCodeIssued, Subject(&p))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeSignInRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p), Option{apply: func(r *Row) { r.Repeats = 2 }})

	got := f.read(FailingNowFilter{})
	require.Len(t, got, 1)
	require.Equal(t, f.at(2*time.Hour), got[0].OpenedAt)
	require.Equal(t, StartEarliestSeen, got[0].Start)
}

// Recent use is read up to when the run's latest reason began, not when an earlier reason opened the run; another app answering does not end the run.
func TestFailingNow_RecentUseIsReadUpToTheMissingConnection(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, CodeRefreshTokenRevoked, Subject(&p))
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepInboundToken, CodeInvalidRemoteSession, Subject(&p))
	f.attempt(f.direct(AppDCR), time.Hour, StepInboundToken, CodeInvalidRemoteSession, Subject(&p))
	own := f.onServer(p, AppFirstParty)
	own.RemoteSessionClientID = uuid.NewString()
	f.answered(own, 150*time.Minute)

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(3*time.Hour), got[0].OpenedAt.UTC())
	require.Equal(t, f.at(2*time.Hour), got[0].ReasonSince.UTC())
	require.Equal(t, f.at(150*time.Minute), got[0].LastAnsweredForPersonAt.UTC())
}

// Only answers over the person's own service sign-in count as their account connection working.
func TestFailingNow_RecentUseNeedsTheirOwnSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	f.attempt(f.direct(AppDCR), time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&p))
	f.answered(f.onServer(p, AppDCR), 2*time.Hour)

	got := f.failing()
	require.Len(t, got, 1)
	require.True(t, got[0].LastAnsweredForPersonAt.IsZero(), "a shared credential answered, not their own")
}

// Calls to the same MCP server count whichever route reached it: directly, or as a member of any gateway.
func TestFailingNow_RecentUseCountsEveryRouteToTheServer(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	gatewayA, gatewayB := uuid.New(), uuid.New()
	viaGateway, direct := person(), person()
	f.attempt(GatewayScope(f.org, f.project, gatewayB, AppDCR), time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&viaGateway), Member(f.server))
	f.attempt(GatewayScope(f.org, f.project, gatewayB, AppDCR), time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&direct), Member(f.server))
	memberA := f.conn(viaGateway, serverKindMeta, gatewayA, AppDCR)
	memberA.MemberID, memberA.RemoteSessionClientID = f.server.String(), uuid.NewString()
	f.answered(memberA, 2*time.Hour)
	onServer := f.onServer(direct, AppDCR)
	onServer.RemoteSessionClientID = uuid.NewString()
	f.answered(onServer, 3*time.Hour)

	got := map[string]time.Time{}
	for _, e := range f.failing() {
		got[e.SubjectURN] = e.LastAnsweredForPersonAt.UTC()
	}
	require.Equal(t, map[string]time.Time{viaGateway.String(): f.at(2 * time.Hour), direct.String(): f.at(3 * time.Hour)}, got)
}

// A provider refusing to refresh the person's connection is read like a missing one.
func TestFailingNow_RecentUseIsReadForARefusedRefresh(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	p := person()
	connection := uuid.NewString()
	f.attempt(f.direct(AppDCR), time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&p))
	own := f.onServer(p, AppDCR)
	own.RemoteSessionClientID = connection
	f.answered(own, 2*time.Hour)

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, f.at(2*time.Hour), got[0].LastAnsweredForPersonAt.UTC())
}

// A refresh at a gateway names only its service connection: it is put on the one member the person was answered on over it.
func TestFailingNow_AGatewayRefreshIsPutOnTheMemberItsConnectionServed(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	gateway, github, linear := uuid.New(), uuid.New(), uuid.New()
	p := person()
	connection := uuid.New()
	f.attempt(GatewayScope(f.org, f.project, gateway, AppDCR), time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&p), RemoteSessionClient(connection))
	onGitHub := f.conn(p, serverKindMeta, gateway, AppDCR)
	onGitHub.MemberID, onGitHub.RemoteSessionClientID = github.String(), connection.String()
	f.answered(onGitHub, 2*time.Hour)
	onLinear := f.conn(p, serverKindMeta, gateway, AppDCR)
	onLinear.MemberID, onLinear.RemoteSessionClientID = linear.String(), uuid.NewString()
	f.answered(onLinear, 3*time.Hour)

	got := f.failing()
	require.Len(t, got, 1)
	require.Equal(t, github.String(), got[0].MemberID)
	require.Equal(t, f.at(2*time.Hour), got[0].LastAnsweredForPersonAt.UTC())
}

// A run keeps when the service first refused to renew the person's sign-in in it, and nothing before the part last worked.
func TestFailingNow_ProviderRefusedAtIsTheRunsFirstRefusal(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	refusedMidRun, renewedSince, toldOnly := person(), person(), person()
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepProviderRefresh, CodeProviderUnreachable, Subject(&refusedMidRun))
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&refusedMidRun))
	f.attempt(f.direct(AppDCR), 4*time.Hour, StepProviderRefresh, CodeUpstreamReconnectRequired, Subject(&refusedMidRun))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&refusedMidRun))
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepProviderRefresh, CodeInvalidGrant, Subject(&renewedSince))
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderRefresh, ResultRefreshed, Subject(&renewedSince))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&renewedSince))
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, Subject(&toldOnly))

	refusedAt, reasons := map[string]time.Time{}, map[string]string{}
	for _, p := range f.failing() {
		refusedAt[p.SubjectURN], reasons[p.SubjectURN] = p.ProviderRefusedAt, p.ProviderRefusalReason
	}
	require.Equal(t, map[string]time.Time{
		refusedMidRun.String(): f.at(5 * time.Hour),
		renewedSince.String():  {},
		toldOnly.String():      {},
	}, refusedAt)
	require.Equal(t, map[string]string{
		refusedMidRun.String(): CodeInvalidGrant.String(),
		renewedSince.String():  "",
		toldOnly.String():      "",
	}, reasons, "the reason is the first refusal's, and a renewal since clears it with the time")
}

// A problem read leaves out an expired sign-in and what follows only from it until the person next
// tries to sign in to the service. A row stamped with the refused renewal needs no refusal in the read;
// an older row needs one on the connection it names, or on the only connection the person used there.
func TestFailingNow_ExpiredSignInsUntilTheNextSignIn(t *testing.T) {
	t.Parallel()
	f := newFailingFixture(t)
	c := uuid.New()
	on := func(p *urn.SessionSubject, opts ...Option) []Option {
		return append([]Option{Subject(p), RemoteSessionClient(c)}, opts...)
	}
	failedSignIn, untried, expiredAgain, otherRefusal, stamped, stampedTried, unnamed, unnamedOfTwo := person(), person(), person(), person(), person(), person(), person(), person()
	retried, otherCause, otherDetail, unnamedOtherCause := person(), person(), person(), person()
	f.attempt(f.direct(AppDCR), 48*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&failedSignIn)...)
	f.attempt(f.direct(AppDCR), 4*time.Hour, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&failedSignIn)...)
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeInvalidRemoteSession, on(&failedSignIn)...)
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&untried)...)
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepMCPRequest, CodeInvalidRemoteSession, on(&untried)...)
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&expiredAgain)...)
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&expiredAgain)...)
	f.attempt(f.direct(AppDCR), 4*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&expiredAgain)...)
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepProviderRefresh, CodeUpstreamReconnectRequired, on(&otherRefusal)...)
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&otherRefusal)...)
	f.attempt(f.direct(AppDCR), 4*time.Hour, StepMCPRequest, CodeInvalidRemoteSession, on(&otherRefusal)...)
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, on(&stamped, Cause(CauseRenewalRefused))...)
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&stampedTried)...)
	f.attempt(f.direct(AppDCR), time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, on(&stampedTried, Cause(CauseRenewalRefused))...)
	// Rows written before the stamp, naming no connection.
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&unnamed)...)
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, Subject(&unnamed), Cause("grant_unusable"))
	f.attempt(f.direct(AppDCR), 5*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&unnamedOfTwo)...)
	other := f.onServer(unnamedOfTwo, AppDCR)
	other.RemoteSessionClientID = uuid.NewString()
	f.answered(other, 10*time.Hour)
	f.attempt(f.direct(AppDCR), 3*time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, Subject(&unnamedOfTwo), Cause("grant_unusable"))
	// A failure from before the refusal is not part of the run that starts at the sign-in after it.
	f.attempt(f.direct(AppDCR), 6*time.Hour, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&retried)...)
	f.attempt(f.direct(AppDCR), 2*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&retried)...)
	f.attempt(f.direct(AppDCR), time.Minute, StepProviderToken, CodeProviderOAuthInvalidGrant, on(&retried)...)
	// Failures written since, with another cause, beside an unrelated scheduled refusal.
	background := ProviderSessionScope(f.org, f.project, AppBackground)
	f.attempt(background, 2*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&otherCause)...)
	f.attempt(f.direct(AppDCR), time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, on(&otherCause, Cause("chosen_grant_unusable"))...)
	f.attempt(background, 2*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&otherDetail)...)
	f.attempt(f.direct(AppDCR), time.Hour, StepMCPRequest, CodeInvalidRemoteSession, Subject(&otherDetail), Detail("upstream_selection_unavailable"))
	f.attempt(background, 2*time.Hour, StepProviderRefresh, CodeInvalidGrant, on(&unnamedOtherCause)...)
	f.attempt(f.direct(AppDCR), time.Hour, StepInboundToken, CodeUpstreamReconnectRequired, Subject(&unnamedOtherCause), Cause("auth_client_unusable"))

	type run struct {
		opened, refused, tried time.Time
		opening                string
	}
	runs := func(filter FailingNowFilter) map[string]run {
		got := map[string]run{}
		for _, p := range f.read(filter) {
			got[p.SubjectURN+" "+p.Step] = run{opened: p.OpenedAt.UTC(), refused: p.ProviderRefusedAt.UTC(), tried: p.SignInTriedAt.UTC(), opening: p.OpeningReason}
		}
		return got
	}
	never := time.Time{}.UTC()
	require.Equal(t, map[string]run{
		failedSignIn.String() + " " + StepMCPRequest.String():        {opened: f.at(4 * time.Hour), refused: never, tried: never, opening: CodeProviderOAuthInvalidGrant.String()},
		expiredAgain.String() + " " + StepProviderToken.String():     {opened: f.at(5 * time.Hour), refused: never, tried: never, opening: CodeProviderOAuthInvalidGrant.String()},
		otherRefusal.String() + " " + StepMCPRequest.String():        {opened: f.at(6 * time.Hour), refused: f.at(6 * time.Hour), tried: f.at(5 * time.Hour), opening: CodeUpstreamReconnectRequired.String()},
		stampedTried.String() + " " + StepInboundToken.String():      {opened: f.at(2 * time.Hour), refused: never, tried: never, opening: CodeProviderOAuthInvalidGrant.String()},
		unnamedOfTwo.String() + " " + StepInboundToken.String():      {opened: f.at(3 * time.Hour), refused: never, tried: never, opening: CodeUpstreamReconnectRequired.String()},
		otherCause.String() + " " + StepInboundToken.String():        {opened: f.at(time.Hour), refused: never, tried: never, opening: CodeUpstreamReconnectRequired.String()},
		otherDetail.String() + " " + StepMCPRequest.String():         {opened: f.at(time.Hour), refused: never, tried: never, opening: CodeInvalidRemoteSession.String()},
		unnamedOtherCause.String() + " " + StepInboundToken.String(): {opened: f.at(time.Hour), refused: never, tried: never, opening: CodeUpstreamReconnectRequired.String()},
	}, runs(FailingNowFilter{WithoutExpiredSignIns: true}), "an expired sign-in and its follow-ons are left out until the next sign-in; a refusal for another reason stays")

	all := runs(FailingNowFilter{})
	require.Contains(t, all, untried.String()+" "+StepMCPRequest.String(), "a person's own view keeps the expiry")
	require.Equal(t, f.at(6*time.Hour), all[retried.String()+" "+StepProviderToken.String()].opened, "without the boundary the retry would take the older run's start")
	require.Contains(t, all, stamped.String()+" "+StepInboundToken.String())
}
