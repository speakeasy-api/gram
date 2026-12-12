package platformmcp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/sessionlifetime"
)

func personReport(self, readsAll bool) *mcpconnectionhealth.PersonReport {
	name := "Linear"
	now := time.Now()
	return &mcpconnectionhealth.PersonReport{
		LoggingEnabled: true, RecordedSince: now.Add(-30 * 24 * time.Hour), ReadsAll: readsAll, Self: self, Person: nil,
		Server: &gen.ConnectionServer{ID: uuid.NewString(), Kind: "mcp", Name: &name}, ServerDeleted: false,
		Connections: []mcpconnectionattempts.PersonConnection{{
			ServerKind: "mcp", ServerID: "s", MemberID: "", AppKey: "dcr", ClientFamily: "cursor", ClientVersion: "1.2",
			Reference: uuid.New(), StartedAt: now.Add(-time.Hour),
			Ending:    mcpconnectionattempts.Ending{Step: "mcp_request", Outcome: mcpconnectionattempts.OutcomeFailed, Reason: "provider_unreachable", At: now.Add(-time.Hour)},
			SubReason: "", InProgress: false, ProviderHost: "api.example.com", SignInProviderID: "provider-1", EarlierReason: "static_key_rejected", LastConnectedAt: now.Add(-48 * time.Hour),
			Failing: []mcpconnectionattempts.PersonFailure{{Part: mcpconnectionattempts.PartServer, ServiceClientID: "", Reason: "provider_unreachable", OpeningReason: "static_key_rejected", Step: "mcp_request", OpenedAt: now.Add(-2 * time.Hour), Start: mcpconnectionattempts.StartEarliestSeen, LastFailureAt: now.Add(-time.Hour), Failures: 3, LastWorkedAt: now.Add(-48 * time.Hour)}},
		}, {
			ServerKind: "mcp", ServerID: "s", MemberID: "", AppKey: "dcr", ClientFamily: "claude-code", ClientVersion: "",
			Reference: uuid.New(), StartedAt: now.Add(-time.Minute),
			Ending:    mcpconnectionattempts.Ending{Step: "inbound_authorize", Outcome: mcpconnectionattempts.OutcomeAbandoned, Reason: "", At: now.Add(-time.Minute)},
			SubReason: "", InProgress: false, ProviderHost: "", SignInProviderID: "", EarlierReason: "", LastConnectedAt: time.Time{}, Failing: nil,
		}},
		Names: map[string]string{}, SignInProviders: map[string]string{"provider-1": "Example Docs"}, ChangedAfterFailure: []mcpconnectionattempts.Change{{SubjectID: "s", Action: "mcp-server:update-upstream-auth-requirement", ByAdmin: true, At: now.Add(-30 * time.Minute)}},
		SignIns: mcpconnectionhealth.PersonSignIns{SignIns: []mcpconnectionhealth.PersonSignIn{
			{AppClientID: uuid.New(), ResourceUnrecorded: false, Lifetime: sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInBy, At: now.Add(14 * 24 * time.Hour), Idle: 0, IdleUntil: time.Time{}, Legacy: true}},
			{AppClientID: uuid.New(), ResourceUnrecorded: false, Lifetime: sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInIdle, At: now.Add(90 * 24 * time.Hour), Idle: 7 * 24 * time.Hour, IdleUntil: now.Add(7 * 24 * time.Hour), Legacy: false}},
			{AppClientID: uuid.New(), ResourceUnrecorded: false, Lifetime: sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInEnded, At: now.Add(-time.Hour), Idle: 0, IdleUntil: time.Time{}, Legacy: false}},
		}, Truncated: false},
		SignInsUnknown:  "",
		Services:        []mcpconnectionhealth.PersonServiceConnection{{ServiceClientID: uuid.Nil, Lifetime: sessionlifetime.Lifetime{Kind: sessionlifetime.KindRefreshes, At: time.Time{}, Soon: false}, Reconnect: sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectNoSetEnd, At: time.Time{}, Idle: 0}}},
		ServicesUnknown: "", Registrations: []mcpconnectionhealth.ServiceRegistration{{ID: uuid.Nil, Name: "GitHub"}},
	}
}

func TestExplainMCPConnection_OwnConnection(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_own")
	f.health.report = personReport(true, false)
	got, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: f.health.report.Server.ID, PersonReference: "", AttemptReference: ""})
	require.NoError(t, err)
	require.Equal(t, f.project.ID, *f.health.project)
	require.Equal(t, "you", got.About)
	require.Len(t, got.Connections, 2)
	failed := got.Connections[0]
	require.Equal(t, "Cursor", failed.App.Name)
	require.Equal(t, "Speakeasy could not reach the service or the server, or it did not answer in time.", failed.Latest.WhatHappened, "a reason recorded for the service and the server names both")
	require.Empty(t, failed.UpstreamHost, "the host is only for people who read every log")
	require.Empty(t, failed.SignInProvider, "the sign-in provider is only for people who read every log")
	require.Empty(t, failed.Latest.Technical)
	require.Equal(t, "The server rejected the saved key.", failed.EarlierDifferentReason.WhatHappened, "your own connection reads in your words")
	require.Len(t, failed.Failing, 1)
	require.Equal(t, "connecting to the service", failed.Failing[0].Part, "the part reads as the problem tools name it")
	require.Equal(t, "earliest_seen", failed.Failing[0].FailingSinceStart, "the tool passes the read's start kind through")
	unfinished := got.Connections[1]
	require.Equal(t, "didnt_finish", unfinished.Latest.Outcome)
	require.Equal(t, "This attempt didn't finish, and the record doesn't say why.", unfinished.Latest.WhatHappened)
	require.Len(t, got.SetupChangedAfterFailure, 1)
	require.Equal(t, "The MCP server's service sign-in requirement was changed.", got.SetupChangedAfterFailure[0].Change, "a change reads in words, never as the audit action")

	require.Len(t, got.SignIns, 3)
	require.Equal(t, "app 1 of 3", got.SignIns[0].App)
	require.Regexp(t, `^You'll need to sign in again by .+\.$`, got.SignIns[0].Says)
	require.True(t, got.SignIns[0].LegacyFixedEnd)
	require.Regexp(t, `^It signs out after 7 days without use, and you'll need to sign in again by .+ at the latest\.$`, got.SignIns[1].Says)
	require.Regexp(t, `^This sign-in ended on .+\.$`, got.SignIns[2].Says)
	require.Equal(t, "GitHub", got.Services[0].Service)
	require.Equal(t, "Has no set end.", got.Services[0].Says)
	require.NotEmpty(t, got.DeadlineNote)

	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	for _, verdict := range []string{"what_to_do", "who_fixes", "\"action\""} {
		require.NotContains(t, string(encoded), verdict)
	}
}

func TestExplainMCPConnection_SomeoneElse(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_other")
	report := personReport(false, true)
	name, email := "Dana Lee", "dana.lee@acme.example"
	report.Person = &gen.ConnectionPerson{SubjectUrn: "user:other", Kind: "user", UserID: new("other"), Name: &name, Email: &email}
	report.SignInsUnknown, report.ServicesUnknown = mcpconnectionhealth.DeadlinesNotPermitted, mcpconnectionhealth.DeadlinesNotPermitted
	report.SignIns, report.Services = mcpconnectionhealth.PersonSignIns{SignIns: nil, Truncated: false}, nil
	f.health.report = report
	reference, err := f.service.references.Encode(f.principal, subjectKindAccessMember, "other", time.Now())
	require.NoError(t, err)

	got, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: report.Server.ID, PersonReference: reference, AttemptReference: ""})
	require.NoError(t, err)
	require.Equal(t, "other", f.health.query.UserID, "the reference names the person")
	require.Equal(t, "Dana Lee", got.About)
	require.Equal(t, "d***@a***", got.MaskedEmail)
	require.Equal(t, "api.example.com", got.Connections[0].UpstreamHost)
	require.Equal(t, "Example Docs", got.Connections[0].SignInProvider)
	require.Empty(t, got.Connections[1].SignInProvider, "a connection whose ending names no provider names none")
	require.Equal(t, "The server, or the API one of its tools calls, rejected the credential saved for it.", got.Connections[0].EarlierDifferentReason.WhatHappened, "someone else's connection reads in the administrator's words")
	require.Contains(t, got.SignInsUnknown, "organization administrators")
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), email)
	require.NotContains(t, string(encoded), "user:other")
}

func TestExplainMCPConnection_Refusals(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_refusals")
	f.health.err = mcpconnectionhealth.ErrPersonNotVisible
	_, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "", AttemptReference: ""})
	requireRefusal(t, err, "not_found")
	require.Contains(t, err.Error(), "View tool logs")

	f.health.err = mcpconnectionhealth.ErrServerNotFound
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "", AttemptReference: ""})
	requireRefusal(t, err, "not_found")
	require.Contains(t, err.Error(), "No MCP server or gateway with that server_id")
	require.NotContains(t, err.Error(), "switched on")

	f.health.err = mcpconnectionhealth.ErrAttemptNotAvailable
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: "", PersonReference: "", AttemptReference: uuid.NewString()})
	requireRefusal(t, err, "not_found")
	require.Contains(t, err.Error(), "kept for 30 days")

	f.health.err = mcpconnectionhealth.ErrAgentAttempt
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: "", PersonReference: "", AttemptReference: uuid.NewString()})
	requireRefusal(t, err, "not_supported")

	f.health.err = nil
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "forged", AttemptReference: ""})
	requireRefusal(t, err, "invalid_request")
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: "", PersonReference: "", AttemptReference: ""})
	requireRefusal(t, err, "invalid_request")
}

func TestExplainMCPConnection_LogsOffAndNothingRecorded(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_empty")
	report := personReport(true, false)
	report.Connections = nil
	f.health.report = report
	got, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: report.Server.ID, PersonReference: "", AttemptReference: ""})
	require.NoError(t, err)
	require.Contains(t, got.Message, "That does not mean the connection works.")

	report.LoggingEnabled = false
	got, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: report.Server.ID, PersonReference: "", AttemptReference: ""})
	require.NoError(t, err)
	require.False(t, got.LoggingEnabled)
	require.Contains(t, got.Message, "Nothing here means the connections are healthy")
}

func TestExplainMCPConnectionAudiences(t *testing.T) {
	t.Parallel()
	require.True(t, explainMCPConnectionMeta.servesAudience(AudienceExternal))
	require.True(t, explainMCPConnectionMeta.servesAudience(AudienceAssistant))
	require.Equal(t, ExternalAuthorizationMember, explainMCPConnectionMeta.Authorization)
	require.Empty(t, explainMCPConnectionMeta.DiscoveryScopes, "every member may read their own connection")
}

// A display name that is an email, hidden members and a removed server leave nothing the reader can't use.
func TestExplainMCPConnection_EmailNameHiddenMembersRemovedServer(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_masked")
	report := personReport(false, true)
	email := "dana.lee@acme.example"
	report.Person = &gen.ConnectionPerson{SubjectUrn: "user:other", Kind: "user", UserID: new("other"), Name: &email, Email: &email}
	report.ConnectionsHidden, report.ServerDeleted = true, true
	f.health.report = report
	reference, err := f.service.references.Encode(f.principal, subjectKindAccessMember, "other", time.Now())
	require.NoError(t, err)

	got, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: report.Server.ID, PersonReference: reference, AttemptReference: ""})
	require.NoError(t, err)
	require.Equal(t, "d***@a***", got.About)
	require.True(t, got.ConnectionsNotShown)
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), email)
}

// A qualified success keeps its sentence, durations stay exact, service wording claims no renewal, and a routed connection names its gateway.
func TestExplainMCPConnection_Wording(t *testing.T) {
	t.Parallel()
	unverified := eventOf(mcpconnectionattempts.Ending{Step: "provider_refresh", Outcome: mcpconnectionattempts.OutcomeConnected, Reason: mcpconnectionattempts.CodeRefreshedUnverified.String(), At: time.Now()}, uuid.Nil, "", false, true, false)
	require.NotEqual(t, "Connected.", unverified.WhatHappened)
	require.Equal(t, "Connected.", eventOf(mcpconnectionattempts.Ending{Step: "mcp_request", Outcome: mcpconnectionattempts.OutcomeConnected, Reason: "", At: time.Now()}, uuid.Nil, "", false, true, false).WhatHappened)

	require.Equal(t, "2 hours 30 minutes", formatLength(150*time.Minute))
	require.Equal(t, "2 days 12 hours", formatLength(60*time.Hour))
	require.Equal(t, "1 hour 1 second", formatLength(time.Hour+time.Second))
	require.Equal(t, "Has no set end, but ends after 1 day without use.", serviceDeadline("Example", sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectIdle, At: time.Time{}, Idle: 24 * time.Hour}).Says)
	require.Contains(t, serviceDeadline("Example", sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectMayEndBy, At: time.Now().Add(48 * time.Hour), Idle: 24 * time.Hour}).Says, "It also ends after 1 day without use.")

	report := personReport(true, false)
	gateway := uuid.NewString()
	report.Connections[0].ServerID, report.Connections[0].MemberID = gateway, report.Server.ID
	report.Names[gateway] = "Tools"
	out := personOutput("p", report)
	require.Equal(t, gateway, out.Connections[0].ViaGateway.GatewayID)
	require.Equal(t, "Tools", out.Connections[0].ViaGateway.Name)
	require.Nil(t, out.Connections[0].Member)
}

// An all-zero attempt reference is refused as a reference, not read as a missing server.
func TestExplainMCPConnection_ZeroAttemptReference(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_person_zero_ref")
	_, err := f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "", AttemptReference: uuid.Nil.String()})
	requireRefusal(t, err, "invalid_request")
}

// A report whose every attempt went through a route the caller can't see says so, not that nothing was recorded.
func TestExplainMCPConnection_OnlyHiddenAttempts(t *testing.T) {
	t.Parallel()
	r := personReport(true, false)
	r.Connections, r.ConnectionsHidden = nil, true
	out := personOutput("p", r)
	require.True(t, out.ConnectionsNotShown)
	require.Contains(t, out.Message, "No recorded attempts are visible to you")
	require.NotContains(t, out.Message, "were recorded")

	r.ConnectionsHidden = false
	require.Contains(t, personOutput("p", r).Message, "No connection attempts to this server were recorded")
}

func TestExplainMCPConnection_NamesPartsAndChangesInWords(t *testing.T) {
	t.Parallel()
	require.Equal(t, "the app connecting to Speakeasy", failingPartLabel(mcpconnectionattempts.PartAppSignIn))
	require.Equal(t, "connecting to the service", failingPartLabel(mcpconnectionattempts.PartServiceSignIn))
	require.Equal(t, "connecting to the service", failingPartLabel(mcpconnectionattempts.PartServer))
	for action, want := range map[string]string{
		"meta-mcp:add_member":                         "The gateway was changed.",
		"user-session-issuer:delete":                  "The MCP sign-in was removed.",
		"remote-session-client:update":                "The service connection was changed.",
		"auth-client:disable":                         "The service connection was turned off.",
		"toolset:create":                              "The MCP server was added.",
		"something-new:rotate":                        "A setting was changed.",
		"mcp-server:update-upstream-auth-requirement": "The MCP server's service sign-in requirement was changed.",
		"mcp-server:update":                           "The MCP server was changed.",
	} {
		require.Equal(t, want, changeLabel(action), action)
	}
	changed := eventOf(mcpconnectionattempts.Ending{Step: "mcp_request", Outcome: mcpconnectionattempts.OutcomeFailed, Reason: "connection_changed", At: time.Now()}, uuid.Nil, "gateway_member_changed", false, false, true)
	require.Equal(t, "gateway_member_changed", changed.SubReason, "the recorded sub-reason still tells which setting changed")
}
