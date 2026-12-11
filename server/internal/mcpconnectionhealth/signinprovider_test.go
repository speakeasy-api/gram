package mcpconnectionhealth_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// signInProvider adds a sign-in provider of the organization, owned by project unless it is nil.
func (ti *testInstance) signInProvider(ctx context.Context, t *testing.T, project uuid.UUID, name, issuer string) uuid.UUID {
	t.Helper()
	params := remotesessionsrepo.CreateRemoteSessionIssuerParams{
		ProjectID: uuid.NullUUID{UUID: project, Valid: project != uuid.Nil},
		Slug:      "provider-" + uuid.NewString()[:8],
		Issuer:    issuer,
		Name:      pgtype.Text{String: name, Valid: name != ""},

		ScopesSupported:                           []string{},
		GrantTypesSupported:                       []string{},
		AuthorizationGrantProfilesSupported:       []string{},
		ResponseTypesSupported:                    []string{},
		TokenEndpointAuthMethodsSupported:         []string{},
		CodeChallengeMethodsSupported:             []string{},
		IntrospectionEndpointAuthMethodsSupported: []string{},
		IDTokenSigningAlgValuesSupported:          []string{},
		ClaimsSupported:                           []string{},
		ScopeOverride:                             []string{},
	}
	// Project providers carry their organization too, as production ones do.
	params.OrganizationID = pgtype.Text{String: ti.org, Valid: true}
	provider, err := remotesessionsrepo.New(ti.conn).CreateRemoteSessionIssuer(ctx, params)
	require.NoError(t, err)
	return provider.ID
}

// insertRows records one attempt of rows a second apart; the last is final.
func (ti *testInstance) insertRows(t *testing.T, scope mcpconnectionattempts.Scope, rows ...func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error)) uuid.UUID {
	t.Helper()
	started := ti.now.Add(-time.Hour)
	a := mcpconnectionattempts.AttemptAt(uuid.New(), started, scope)
	out := make([]mcpconnectionattempts.Row, len(rows))
	for i, row := range rows {
		r, err := row(a, started.Add(time.Duration(i+1)*time.Second), i == len(rows)-1)
		require.NoError(t, err)
		out[i] = r
	}
	require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), ti.ch, out))
	return a.ID()
}

// open is step on a row that never ends the attempt.
func open(s mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error) {
	return func(a mcpconnectionattempts.Attempt, at time.Time, _ bool) (mcpconnectionattempts.Row, error) {
		return mcpconnectionattempts.RowAt(a, s, what, false, at, opts...)
	}
}

func step(s mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error) {
	return func(a mcpconnectionattempts.Attempt, at time.Time, final bool) (mcpconnectionattempts.Row, error) {
		return mcpconnectionattempts.RowAt(a, s, what, final, at, opts...)
	}
}

func TestGetAttempt_NamesTheSignInProviderOnTheEnding(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	subject := urn.NewUserSubject(ti.userID)
	person := mcpconnectionattempts.Subject(&subject)

	named := ti.signInProvider(ctx, t, ti.project, "Example Docs", "https://auth.docs.example.com")
	unnamed := ti.signInProvider(ctx, t, ti.project, "", "https://auth.unnamed.example.com/tenant")
	shared := ti.signInProvider(ctx, t, uuid.Nil, "Shared Tracker", "https://auth.tracker.example.com")
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Other", Slug: "other-" + uuid.NewString()[:8], OrganizationID: ti.org})
	require.NoError(t, err)
	otherProjects := ti.signInProvider(ctx, t, other.ID, "Other Project Provider", "https://auth.other.example.com")
	platform, err := remotesessionsrepo.New(ti.conn).CreateRemoteSessionIssuer(ctx, remotesessionsrepo.CreateRemoteSessionIssuerParams{
		ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, OrganizationID: pgtype.Text{String: "", Valid: false},
		Slug: "platform-" + uuid.NewString()[:8], Issuer: "https://auth.platform.example.com", Name: pgtype.Text{String: "Platform Provider", Valid: true},
		ScopesSupported: []string{}, GrantTypesSupported: []string{}, AuthorizationGrantProfilesSupported: []string{}, ResponseTypesSupported: []string{},
		TokenEndpointAuthMethodsSupported: []string{}, CodeChallengeMethodsSupported: []string{}, IntrospectionEndpointAuthMethodsSupported: []string{},
		IDTokenSigningAlgValuesSupported: []string{}, ClaimsSupported: []string{}, ScopeOverride: []string{},
	})
	require.NoError(t, err)
	removed := ti.signInProvider(ctx, t, ti.project, "Removed Provider", "https://auth.removed.example.com")
	_, err = remotesessionsrepo.New(ti.conn).DeleteRemoteSessionIssuer(ctx, remotesessionsrepo.DeleteRemoteSessionIssuerParams{ID: removed, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}})
	require.NoError(t, err)

	proxied := mcpconnectionattempts.ServerScope(ti.org, ti.project, uuid.New(), mcpconnectionattempts.AppDCR)
	gateway := mcpconnectionattempts.GatewayScope(ti.org, ti.project, ti.server, mcpconnectionattempts.AppDCR)
	hosted := mcpconnectionattempts.ToolsetScope(ti.org, ti.project, uuid.New(), mcpconnectionattempts.AppDCR)
	issuer := mcpconnectionattempts.UserSessionIssuer(ti.issuer)

	for name, tc := range map[string]struct {
		scope mcpconnectionattempts.Scope
		rows  []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error)
		want  string
	}{
		"proxied server request the provider refused": {proxied, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected, person, issuer, mcpconnectionattempts.RemoteSessionIssuer(named)),
		}, "Example Docs"},
		"gateway member request": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected, person, mcpconnectionattempts.Member(uuid.New()), mcpconnectionattempts.RemoteSessionIssuer(shared)),
		}, "Shared Tracker"},
		"hosted server names no provider": {hosted, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidBearerToken, person),
		}, ""},
		"service sign-in with a provider": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.ResultSignedIn, person, issuer),
			step(mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeInvalidGrant, person, issuer, mcpconnectionattempts.RemoteSessionIssuer(unnamed)),
		}, "auth.unnamed.example.com/tenant"},
		"MCP sign-in without a provider": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeInvalidGrant, person, issuer),
		}, ""},
		"a provider on an earlier step only": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.ResultSignedIn, person, mcpconnectionattempts.RemoteSessionIssuer(named)),
			step(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInvalidGrant, person, issuer),
		}, ""},
		"a platform provider": {proxied, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected, person, mcpconnectionattempts.RemoteSessionIssuer(platform.ID)),
		}, "Platform Provider"},
		"MCP sign-in ending that names a provider": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeInvalidGrant, person, issuer, mcpconnectionattempts.RemoteSessionIssuer(named)),
		}, "Example Docs"},
		"an unfinished attempt names its latest row's provider": {gateway, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			open(mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.ResultSignedIn, person, mcpconnectionattempts.RemoteSessionIssuer(named)),
			open(mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.ResultRefreshed, person, mcpconnectionattempts.RemoteSessionIssuer(shared)),
		}, "Shared Tracker"},
		"another project's provider": {proxied, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected, person, mcpconnectionattempts.RemoteSessionIssuer(otherProjects)),
		}, ""},
		"a removed provider": {proxied, []func(mcpconnectionattempts.Attempt, time.Time, bool) (mcpconnectionattempts.Row, error){
			step(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected, person, mcpconnectionattempts.RemoteSessionIssuer(removed)),
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := ti.insertRows(t, tc.scope, tc.rows...)
			res, err := ti.service.GetAttempt(ctx, &gen.GetAttemptPayload{Reference: id.String()})
			require.NoError(t, err)
			require.True(t, *res.Found)
			if tc.want == "" {
				require.Nil(t, res.Attempt.SignInProvider)
				return
			}
			require.NotNil(t, res.Attempt.SignInProvider)
			require.Equal(t, tc.want, res.Attempt.SignInProvider.Name)
		})
	}
}

// A person's report names the sign-in provider of each connection only for a caller who reads every log.
func TestGetPersonReport_NamesTheSignInProviderForLogReaders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	server := ti.mcpServer(t, ti.project, ti.issuer, "provider-"+uuid.NewString()[:8], "https://mcp.example.com/provider")
	provider := ti.signInProvider(ctx, t, ti.project, "Example Docs", "https://auth.docs.example.com")
	me := urn.NewUserSubject(ti.userID)
	ti.attemptAs(t, mcpconnectionattempts.ServerScope(ti.org, ti.project, server, mcpconnectionattempts.AppDCR), me, time.Hour, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected,
		mcpconnectionattempts.RemoteSessionIssuer(provider))

	own, err := ti.service.GetPersonReport(withServerRead(t, ctx, authz.ScopeProjectRead), mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Len(t, own.Connections, 1)
	require.Equal(t, provider.String(), own.Connections[0].SignInProviderID)
	require.Empty(t, own.SignInProviders, "only for a caller who reads every log")

	reader, err := ti.service.GetPersonReport(withServerRead(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead), mcpconnectionhealth.PersonQuery{ServerID: server, UserID: "", AttemptID: uuid.Nil})
	require.NoError(t, err)
	require.Equal(t, map[string]string{provider.String(): "Example Docs"}, reader.SignInProviders)
}
