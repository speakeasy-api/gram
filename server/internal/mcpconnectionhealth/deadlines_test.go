package mcpconnectionhealth_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/sessionlifetime"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, InfinityModifier: pgtype.Finite, Valid: true}
}

type signInSpec struct {
	subject  urn.SessionSubject
	issuer   uuid.UUID
	refresh  time.Time
	absolute *time.Time
	idle     time.Duration
	resource string
	hash     string
	access   *time.Time
}

func (ti *testInstance) signIn(ctx context.Context, t *testing.T, s signInSpec) uuid.UUID {
	t.Helper()
	params := usersessionsrepo.CreateUserSessionParams{
		SubjectUrn:          s.subject,
		Jti:                 uuid.NewString(),
		RefreshTokenHash:    pgtype.Text{String: uuid.NewString(), Valid: true},
		RefreshExpiresAt:    ts(s.refresh),
		ExpiresAt:           ts(ti.now.Add(time.Hour)),
		UserSessionIssuerID: s.issuer,
	}
	if s.absolute != nil {
		params.SessionAbsoluteExpiresAt = ts(*s.absolute)
	}
	if s.idle > 0 {
		params.SessionInactivityTimeoutSeconds = pgtype.Int4{Int32: int32(s.idle / time.Second), Valid: true}
	}
	if s.resource != "" {
		params.Resource = pgtype.Text{String: s.resource, Valid: true}
	}
	if s.hash != "" {
		params.RefreshTokenHash = pgtype.Text{String: s.hash, Valid: true}
	}
	if s.access != nil {
		params.ExpiresAt = ts(*s.access)
	}
	row, err := usersessionsrepo.New(ti.conn).CreateUserSession(ctx, params)
	require.NoError(t, err)
	return row.ID
}

func (ti *testInstance) signIns(ctx context.Context, t *testing.T, subject urn.SessionSubject, resource string) []mcpconnectionhealth.PersonSignIn {
	t.Helper()
	got, err := mcpconnectionhealth.ReadPersonSignIns(ctx, ti.conn, mcpconnectionhealth.PersonSignInFilter{
		OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, IssuerID: ti.issuer, Subject: subject, Resource: resource,
	}, ti.now)
	require.NoError(t, err)
	require.False(t, got.Truncated)
	return got.SignIns
}

func TestReadPersonSignIns(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p, other := urn.NewUserSubject(ti.userID), urn.NewUserSubject("user-"+uuid.NewString())
	day := 24 * time.Hour
	absolute := ti.now.Add(90 * day)
	ended := ti.now.Add(-time.Hour)

	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ti.now.Add(7 * day), absolute: &absolute, idle: 7 * day})
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ti.now.Add(14 * day)})
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ended, absolute: &ended})
	revoked := ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ti.now.Add(30 * day), absolute: &absolute})
	_, err := usersessionsrepo.New(ti.conn).RevokeUserSession(ctx, usersessionsrepo.RevokeUserSessionParams{ID: revoked, ProjectID: ti.project, OrganizationID: ti.org})
	require.NoError(t, err)
	ti.signIn(ctx, t, signInSpec{subject: other, issuer: ti.issuer, refresh: ti.now.Add(30 * day), absolute: &absolute})

	got := ti.signIns(ctx, t, p, "")
	require.Len(t, got, 3, "a revoked sign-in and another person's are left out")
	kinds := make(map[sessionlifetime.SignInKind]sessionlifetime.SignInLifetime, len(got))
	for _, s := range got {
		kinds[s.Lifetime.Kind] = s.Lifetime
	}
	require.Equal(t, 7*day, kinds[sessionlifetime.SignInIdle].Idle)
	require.WithinDuration(t, absolute, kinds[sessionlifetime.SignInIdle].At, time.Second)
	require.True(t, kinds[sessionlifetime.SignInBy].Legacy, "no absolute date recorded")
	require.WithinDuration(t, ti.now.Add(14*day), kinds[sessionlifetime.SignInBy].At, time.Second)
	require.WithinDuration(t, ended, kinds[sessionlifetime.SignInEnded].At, time.Second)

	require.Empty(t, ti.signIns(ctx, t, urn.NewUserSubject("user-"+uuid.NewString()), ""), "no sign-in")
}

// On a sign-in shared by several servers, only this server's sign-ins, and ones naming no server, are read.
func TestReadPersonSignIns_SharedSignInKeepsToTheServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	at := ti.now.Add(30 * 24 * time.Hour)
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at, resource: "https://mcp.example.com/this"})
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at, resource: "https://mcp.example.com/other"})
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at})

	got := ti.signIns(ctx, t, p, "https://mcp.example.com/this")
	require.Len(t, got, 2)
	unrecorded := 0
	for _, s := range got {
		if s.ResourceUnrecorded {
			unrecorded++
		}
	}
	require.Equal(t, 1, unrecorded, "the legacy sign-in names no server and says so")
}

func TestReadPersonSignIns_KeepsToItsOrganizationAndProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	at := ti.now.Add(30 * 24 * time.Hour)
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at})

	for _, filter := range []mcpconnectionhealth.PersonSignInFilter{
		{OrganizationID: "org-" + uuid.NewString(), ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, IssuerID: ti.issuer, Subject: p, Resource: ""},
		{OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: uuid.New(), Valid: true}, IssuerID: ti.issuer, Subject: p, Resource: ""},
		{OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, IssuerID: ti.issuer, Subject: p, Resource: ""},
	} {
		got, err := mcpconnectionhealth.ReadPersonSignIns(ctx, ti.conn, filter, ti.now)
		require.NoError(t, err)
		require.Empty(t, got.SignIns)
	}
}

// serviceClient adds a service registration under the project and returns its id.
func (ti *testInstance) serviceClient(ctx context.Context, t *testing.T) uuid.UUID {
	t.Helper()
	sessions := remotesessionsrepo.New(ti.conn)
	issuer, err := sessions.CreateRemoteSessionIssuer(ctx, remotesessionsrepo.CreateRemoteSessionIssuerParams{
		ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true},
		Slug:      "svc-" + uuid.NewString()[:8],
		Issuer:    "https://auth.example.com/" + uuid.NewString(),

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
	})
	require.NoError(t, err)
	client, err := sessions.CreateRemoteSessionClient(ctx, remotesessionsrepo.CreateRemoteSessionClientParams{
		ProjectID:               uuid.NullUUID{UUID: ti.project, Valid: true},
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-" + uuid.NewString(),
		TokenEndpointAuthMethod: pgtype.Text{String: "client_secret_post", Valid: true},
		Scope:                   []string{},
		GrantTypes:              []string{},
	})
	require.NoError(t, err)
	return client.ID
}

type connectionSpec struct {
	subject       urn.SessionSubject
	issuer        uuid.UUID
	client        uuid.UUID
	access        *time.Time
	refresh       bool
	refreshExpiry *time.Time
	authorization *time.Time
	deleted       bool
}

func optional(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return ts(*t)
}

func (ti *testInstance) serviceConnection(ctx context.Context, t *testing.T, s connectionSpec) {
	t.Helper()
	sessions := remotesessionsrepo.New(ti.conn)
	issuer := s.issuer
	if issuer == uuid.Nil {
		issuer = ti.issuer
	}
	row, err := sessions.UpsertRemoteSessionFixture(ctx, remotesessionsrepo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               s.subject,
		UserSessionIssuerID:      issuer,
		RemoteSessionClientID:    s.client,
		AccessTokenOrgEncrypted:  "encrypted",
		AccessExpiresAt:          optional(s.access),
		RefreshTokenOrgEncrypted: pgtype.Text{String: "encrypted", Valid: s.refresh},
		AuthorizationExpiresAt:   optional(s.authorization),
		RefreshExpiresAt:         optional(s.refreshExpiry),
		Scopes:                   []string{},
	})
	require.NoError(t, err)
	if s.deleted {
		_, err := sessions.RevokeRemoteSession(ctx, remotesessionsrepo.RevokeRemoteSessionParams{ID: row.ID, ProjectID: ti.project, OrganizationID: ti.org})
		require.NoError(t, err)
	}
}

// offer offers a service registration on an MCP server, as the server's sign-in setup does.
func (ti *testInstance) offer(ctx context.Context, t *testing.T, server, client uuid.UUID) {
	t.Helper()
	typed := authclientbackfill.New(ti.conn)
	authClient, err := typed.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{
		OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true},
		ClientType: authclientbackfill.TypeRemoteSession, Source: "admin", RemoteSessionClientID: uuid.NullUUID{UUID: client, Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, typed.SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
		OrganizationID: ti.org, ProjectID: ti.project, McpServerID: server, AuthClientID: authClient, Source: "admin",
	}))
}

func (ti *testInstance) services(ctx context.Context, t *testing.T, subject urn.SessionSubject, clients ...uuid.UUID) map[uuid.UUID]sessionlifetime.Reconnect {
	t.Helper()
	got, err := mcpconnectionhealth.ReadPersonServiceConnections(ctx, ti.conn, mcpconnectionhealth.PersonServiceConnectionFilter{
		OrganizationID: ti.org, ProjectID: ti.project, IssuerID: ti.issuer, GatewayID: uuid.NullUUID{}, Subject: subject, ServiceClientIDs: clients,
	}, ti.now)
	require.NoError(t, err)
	out := make(map[uuid.UUID]sessionlifetime.Reconnect, len(got))
	for _, c := range got {
		out[c.ServiceClientID] = c.Reconnect
	}
	return out
}

func TestReadPersonServiceConnections(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p, other := urn.NewUserSubject(ti.userID), urn.NewUserSubject("user-"+uuid.NewString())
	server := ti.mcpServer(t, ti.project, ti.issuer, "svc-"+uuid.NewString()[:8], "https://mcp.example.com/svc")
	hour, day := ti.now.Add(time.Hour), ti.now.Add(24*time.Hour)
	week, month := ti.now.Add(7*24*time.Hour), ti.now.Add(30*24*time.Hour)
	fixed, sliding, noEnd, accessOnly, unoffered := ti.serviceClient(ctx, t), ti.serviceClient(ctx, t), ti.serviceClient(ctx, t), ti.serviceClient(ctx, t), ti.serviceClient(ctx, t)
	for _, client := range []uuid.UUID{fixed, sliding, noEnd, accessOnly} {
		ti.offer(ctx, t, server, client)
	}
	_, sibling := ti.otherIssuerInProject(t)

	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: fixed, access: &hour, refresh: true, refreshExpiry: &month, authorization: &week})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: sliding, access: &hour, refresh: true, refreshExpiry: &month})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, issuer: sibling, client: noEnd, access: &hour, refresh: true})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: accessOnly, access: &day})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: unoffered, access: &day})
	ti.serviceConnection(ctx, t, connectionSpec{subject: other, client: fixed, access: &hour, refresh: true})

	require.Empty(t, ti.services(ctx, t, p), "no registrations named, none read")
	got := ti.services(ctx, t, p, fixed, sliding, noEnd, accessOnly)
	require.Len(t, got, 4, "only the registrations the server offers now; never another person's grant")
	require.Equal(t, sessionlifetime.ReconnectBy, got[fixed].Kind)
	require.WithinDuration(t, week, got[fixed].At, time.Second)
	require.Equal(t, sessionlifetime.ReconnectMayEndBy, got[sliding].Kind, "a refresh token's expiry may move when it renews")
	require.Equal(t, sessionlifetime.ReconnectNoSetEnd, got[noEnd].Kind, "a grant made through a sibling sign-in counts, and renewing is never a reason to reconnect")
	require.Equal(t, sessionlifetime.ReconnectBy, got[accessOnly].Kind)

	got2, err := mcpconnectionhealth.ReadPersonServiceConnections(ctx, ti.conn, mcpconnectionhealth.PersonServiceConnectionFilter{
		OrganizationID: "org-" + uuid.NewString(), ProjectID: ti.project, IssuerID: ti.issuer, GatewayID: uuid.NullUUID{}, Subject: p, ServiceClientIDs: []uuid.UUID{fixed},
	}, ti.now)
	require.NoError(t, err)
	require.Empty(t, got2, "another organization reads nothing")
}

// The registration's own limits end a connection whatever the service says.
func TestReadPersonServiceConnections_RegistrationLimits(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	server := ti.mcpServer(t, ti.project, ti.issuer, "lim-"+uuid.NewString()[:8], "https://mcp.example.com/lim")
	hour := ti.now.Add(time.Hour)
	capped, idle, revoked := ti.serviceClient(ctx, t), ti.serviceClient(ctx, t), ti.serviceClient(ctx, t)
	for _, client := range []uuid.UUID{capped, idle, revoked} {
		ti.offer(ctx, t, server, client)
	}
	registrations := remotesessionsrepo.New(ti.conn)
	_, err := registrations.UpdateRemoteSessionClient(ctx, remotesessionsrepo.UpdateRemoteSessionClientParams{ID: capped, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, SessionMaximumDurationSeconds: pgtype.Int4{Int32: 7200, Valid: true}})
	require.NoError(t, err)
	_, err = registrations.UpdateRemoteSessionClient(ctx, remotesessionsrepo.UpdateRemoteSessionClientParams{ID: idle, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 86400, Valid: true}})
	require.NoError(t, err)
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: capped, access: &hour, refresh: true})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: idle, access: &hour, refresh: true})
	ti.serviceConnection(ctx, t, connectionSpec{subject: p, client: revoked, access: &hour, refresh: true, deleted: true})

	got := ti.services(ctx, t, p, capped, idle, revoked)
	require.Len(t, got, 2, "a revoked grant is left out")
	require.Equal(t, sessionlifetime.ReconnectBy, got[capped].Kind, "the registration's maximum duration is a fixed date")
	require.WithinDuration(t, time.Now().Add(2*time.Hour), got[capped].At, time.Minute)
	require.Equal(t, sessionlifetime.ReconnectIdle, got[idle].Kind, "an inactivity limit is never no set end")
	require.Equal(t, 24*time.Hour, got[idle].Idle)
}

// Placeholder hashes are not refresh tokens: those sign-ins end with their access token.
func TestReadPersonSignIns_PlaceholderHashesDoNotRenew(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	for _, prefix := range []string{"dashboard-mint:", "id-jag:"} {
		p := urn.NewUserSubject("user-" + uuid.NewString())
		expired := ti.now.Add(-time.Minute)
		ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ti.now.Add(24 * time.Hour), hash: prefix + uuid.NewString(), access: &expired})
		got := ti.signIns(ctx, t, p, "")
		require.Len(t, got, 1, prefix)
		require.Equal(t, sessionlifetime.SignInEnded, got[0].Lifetime.Kind, prefix)
	}
}

// An organization's MCP sign-in serving a project's server mints sign-ins with no project.
func TestReadPersonSignIns_OrganizationSignInServingTheProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	issuer, err := usersessionsrepo.New(ti.conn).CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID: pgtype.Text{String: ti.org, Valid: true}, Slug: "org-" + uuid.NewString()[:8], AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{Microseconds: 0, Days: 14, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	at := ti.now.Add(30 * 24 * time.Hour)
	resource := "https://mcp.example.com/project-server"
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: issuer.ID, refresh: at, absolute: &at, resource: resource})
	got, err := mcpconnectionhealth.ReadPersonSignIns(ctx, ti.conn, mcpconnectionhealth.PersonSignInFilter{
		OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, IssuerID: issuer.ID, Subject: p, Resource: resource,
	}, ti.now)
	require.NoError(t, err)
	require.Len(t, got.SignIns, 1)
	require.False(t, got.SignIns[0].ResourceUnrecorded)
}

// More sign-ins than are read say so, and the ones read have the soonest deadlines.
func TestReadPersonSignIns_SaysWhenCutShort(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	for i := range 51 {
		at := ti.now.Add(time.Duration(i+1) * time.Hour)
		ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at})
	}
	got, err := mcpconnectionhealth.ReadPersonSignIns(ctx, ti.conn, mcpconnectionhealth.PersonSignInFilter{
		OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, IssuerID: ti.issuer, Subject: p, Resource: "",
	}, ti.now)
	require.NoError(t, err)
	require.True(t, got.Truncated)
	require.Len(t, got.SignIns, 50)
	require.WithinDuration(t, ti.now.Add(time.Hour), got.SignIns[0].Lifetime.At, time.Second)
}

// otherIssuerInProject adds a second MCP sign-in to the project.
func (ti *testInstance) otherIssuerInProject(t *testing.T) (uuid.UUID, uuid.UUID) {
	t.Helper()
	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(t.Context(), usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          ti.project,
		OrganizationID:     pgtype.Text{String: ti.org, Valid: true},
		Slug:               "sibling-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 0, Days: 14, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	return ti.project, issuer.ID
}

// The page keeps the sign-ins that end first, by the deadline that actually ends them.
func TestReadPersonSignIns_CutsShortByTheEffectiveDeadline(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	p := urn.NewUserSubject(ti.userID)
	access := ti.now.Add(time.Hour)
	ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: ti.now.Add(24 * time.Hour), hash: "dashboard-mint:" + uuid.NewString(), access: &access})
	for range 50 {
		at := ti.now.Add(2 * time.Hour)
		ti.signIn(ctx, t, signInSpec{subject: p, issuer: ti.issuer, refresh: at, absolute: &at})
	}
	got, err := mcpconnectionhealth.ReadPersonSignIns(ctx, ti.conn, mcpconnectionhealth.PersonSignInFilter{
		OrganizationID: ti.org, ProjectID: uuid.NullUUID{UUID: ti.project, Valid: true}, IssuerID: ti.issuer, Subject: p, Resource: "",
	}, ti.now)
	require.NoError(t, err)
	require.True(t, got.Truncated)
	require.WithinDuration(t, access, got.SignIns[0].Lifetime.At, time.Second)
}
