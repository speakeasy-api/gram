// tokenservice_resolve_test.go covers ResolveAccessTokens, the multi-client
// MCP-runtime resolver that returns one outbound token per
// remote_session_issuer linked to a user_session_issuer (keyed by
// remote_session_issuer_id), and its "any attached session missing/invalid →
// ErrNoValidToken" rule.
//
// The one_per_issuer index was dropped in AIS-137, so a user_session_issuer
// may hold clients on several remote issuers and the map-with-many-entries
// shape is reachable; each entry carries the credential's grant-time RFC 8707
// resource so callers can route per upstream.

package remotesessions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func newResolveManager(t *testing.T, conn *pgxpool.Pool, enc *encryption.Client) *remotesessions.ChallengeManager {
	t.Helper()

	tracerProvider := testenv.NewTracerProvider(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)
	return newChallengeManager(t,
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		testenv.NewMeterProvider(t),
		conn,
		enc,
		policy,
		nil,
		cache.NoopCache,
		mustURL(t, "http://localhost"),
	)
}

// seedActiveClient creates a remote_session_issuer + remote_session_client
// and places the client on the requested sign-in, unless userIssuerID is nil.
func seedActiveClient(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, userIssuerID uuid.UUID, organizationID, slug string) (clientID, remoteIssuerID uuid.UUID) {
	t.Helper()

	q := repo.New(conn)
	issuer, err := q.CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{UUID: projectID, Valid: true},
		Slug:                              slug,
		Issuer:                            "https://issuer.example.com/" + slug,
		AuthorizationEndpoint:             conv.ToPGText("https://issuer.example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://issuer.example.com/token"),
		RegistrationEndpoint:              pgtype.Text{String: "", Valid: false},
		JwksUri:                           pgtype.Text{String: "", Valid: false},
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_post"},
		Oidc:                              false,
		Passthrough:                       false,
	})
	require.NoError(t, err)

	client, err := q.CreateRemoteSessionClientFixture(ctx, repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:               conv.ToNullUUID(projectID),
		OrganizationID:          conv.ToPGTextEmpty(organizationID),
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "cid-" + slug,
		ClientSecretEncrypted:   pgtype.Text{String: "", Valid: false},
		ClientIDIssuedAt:        conv.ToPGTimestamptz(time.Now()),
		ClientSecretExpiresAt:   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		TokenEndpointAuthMethod: conv.ToPGText("client_secret_post"),
		Scope:                   nil,
		Audience:                pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	if userIssuerID != uuid.Nil {
		placementOrg := organizationID
		if placementOrg == "" {
			placementOrg = activeOrganizationID(t, ctx)
		}
		placeClientForSignInInProject(t, ctx, conn, projectID, placementOrg, client.ID, userIssuerID)
	}

	return client.ID, issuer.ID
}

func tokenCredentials(tokens map[uuid.UUID]remotesessions.UpstreamToken) map[uuid.UUID]remotesessions.UpstreamToken {
	result := make(map[uuid.UUID]remotesessions.UpstreamToken, len(tokens))
	for issuerID, token := range tokens {
		result[issuerID] = tokenCredential(token)
	}
	return result
}

func tokenCredential(token remotesessions.UpstreamToken) remotesessions.UpstreamToken {
	token.RemoteSessionID = uuid.Nil
	token.RemoteSessionGrantGeneration = 0
	token.RemoteSessionUpdatedAt = time.Time{}
	token.RemoteSessionResolvedFromUpdatedAt = time.Time{}
	return token
}

func TestResolveAccessTokens_SingleClientHappyPath(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-happy")
	clientID, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-happy")

	subject := urn.NewUserSubject("resolve-happy-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "upstream-access-token")
	session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)

	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{remoteIssuerID: {Token: "upstream-access-token", Resource: "", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientID}}, tokenCredentials(tokens))
	require.Equal(t, session.ID, tokens[remoteIssuerID].RemoteSessionID)
	require.Equal(t, session.UpdatedAt.Time, tokens[remoteIssuerID].RemoteSessionUpdatedAt)
}

// A person signs in to an upstream once. The issuer-bound lookup that direct
// server calls and a team gateway's member token fetch both use finds that one
// login by subject and client, whichever issuer bound to the client it was
// made through.
func TestResolveAccessTokens_LoginMadeThroughAnotherIssuerBoundToTheClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	member := createUserSessionIssuer(t, ctx, ti.conn, "usi-cross-member")
	gateway := createUserSessionIssuer(t, ctx, ti.conn, "usi-cross-gateway")
	clientID, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, member, authCtx.ActiveOrganizationID, "rsi-cross-issuer")
	placeClientForSignIn(t, ctx, ti.conn, clientID, gateway)

	for _, tc := range []struct {
		name          string
		loginThrough  uuid.UUID
		requestedOn   uuid.UUID
		subject, want string
	}{
		{name: "gateway login serves the member server", loginThrough: gateway, requestedOn: member, subject: "cross-gateway-first", want: "token-from-gateway"},
		{name: "member login serves the gateway", loginThrough: member, requestedOn: gateway, subject: "cross-member-first", want: "token-from-member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := urn.NewUserSubject(tc.subject)
			accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, tc.want)
			session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
				SubjectUrn:              subject,
				UserSessionIssuerID:     tc.loginThrough,
				RemoteSessionClientID:   clientID,
				AccessTokenOrgEncrypted: accessEnc,
				AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
				Scopes:                  []string{},
			})
			require.NoError(t, err)

			tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, tc.requestedOn, subject)
			require.NoError(t, err)
			require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{remoteIssuerID: {Token: tc.want, Resource: "", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientID}}, tokenCredentials(tokens))
			require.Equal(t, session.ID, tokens[remoteIssuerID].RemoteSessionID, "%s: the one login row serves")
		})
	}
}

// The organization gateway signs people in through the organization's own
// issuer and resolves each member's tokens in the member's project on that
// issuer. A login made on the member server's own issuer serves it there, and
// a login made through the organization gateway serves the member's issuer,
// when both issuers bind the client.
func TestResolveOrganizationGatewayTokens_LoginMadeThroughAnotherIssuerBoundToTheClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	member := createUserSessionIssuer(t, ctx, ti.conn, "usi-orggw-member")
	organization := seedOrganizationTierUserSessionIssuer(t, ctx, ti.conn, "usi-orggw-organization")
	clientID, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, member, authCtx.ActiveOrganizationID, "rsi-orggw-cross-issuer")
	placeClientForSignIn(t, ctx, ti.conn, clientID, organization)

	for _, tc := range []struct {
		name          string
		loginThrough  uuid.UUID
		requestedOn   uuid.UUID
		subject, want string
	}{
		{name: "member login serves the organization gateway", loginThrough: member, requestedOn: organization, subject: "orggw-member-first", want: "token-from-member"},
		{name: "organization gateway login serves the member server", loginThrough: organization, requestedOn: member, subject: "orggw-gateway-first", want: "token-from-organization"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := urn.NewUserSubject(tc.subject)
			accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, tc.want)
			session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
				SubjectUrn:              subject,
				UserSessionIssuerID:     tc.loginThrough,
				RemoteSessionClientID:   clientID,
				AccessTokenOrgEncrypted: accessEnc,
				AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
				Scopes:                  []string{},
			})
			require.NoError(t, err)
			want := map[uuid.UUID]remotesessions.UpstreamToken{remoteIssuerID: {Token: tc.want, Resource: "", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientID}}

			// A hosted member: every client the issuer binds in the member's project.
			available, err := mgr.ResolveAvailableAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, tc.requestedOn, subject)
			require.NoError(t, err)
			require.Equal(t, want, tokenCredentials(available))
			require.Equal(t, session.ID, available[remoteIssuerID].RemoteSessionID, "%s: the one login row serves")

			// A proxied member: only the clients associated with it.
			associated, err := mgr.ResolveAssociatedAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, tc.requestedOn, subject, map[uuid.UUID]bool{clientID: true}, true)
			require.NoError(t, err)
			require.Equal(t, want, tokenCredentials(associated))
			require.Equal(t, session.ID, associated[remoteIssuerID].RemoteSessionID, "%s: the one login row serves")
		})
	}
}

func TestResolveAuthorization_InvalidRequestIsNotReportedAsMissingAuthorization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mgr := newResolveManager(t, ti.conn, testenv.NewEncryptionClient(t))
	_, err := mgr.ResolveAuthorization(ctx, remotesessions.RefreshAttribution{}, uuid.Nil, authCtx.ActiveOrganizationID, uuid.New(), uuid.New(), urn.NewUserSubject("resolve-invalid-subject"), "")
	require.ErrorIs(t, err, remotesessions.ErrInvalidAuthorizationRequest)
	require.NotErrorIs(t, err, remotesessions.ErrNoValidToken)
}

func TestResolveAuthorization_ResolvesReviewedIssuerBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-authorization")
	clientID, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-authorization")
	subject := urn.NewUserSubject("resolve-authorization-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "authorization-access-token")
	session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)

	authorization, err := mgr.ResolveAuthorization(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, remoteIssuerID, subject, "")
	require.NoError(t, err)
	require.Equal(t, "authorization-access-token", authorization.AccessToken)
	require.Equal(t, session.ID, authorization.RemoteSessionID)
	require.Equal(t, session.UpdatedAt.Time, authorization.RemoteSessionUpdatedAt)
	require.Equal(t, clientID, authorization.RemoteSessionClientID)
	require.Equal(t, remoteIssuerID, authorization.RemoteSessionIssuerID)

	_, err = mgr.ResolveAuthorization(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, uuid.New(), subject, "")
	require.ErrorIs(t, err, remotesessions.ErrNoRemoteSessionClientBinding)
}

func TestResolveAuthorization_MissingSessionReturnsErrNoValidToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mgr := newResolveManager(t, ti.conn, testenv.NewEncryptionClient(t))
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-authorization-missing")
	_, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-authorization-missing")

	_, err := mgr.ResolveAuthorization(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, remoteIssuerID, urn.NewUserSubject("resolve-authorization-missing-subject"), "")
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)
}

func TestResolveAccessTokens_NoClientsReturnsNil(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mgr := newResolveManager(t, ti.conn, testenv.NewEncryptionClient(t))

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-empty")
	subject := urn.NewUserSubject("resolve-empty-subject")

	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Nil(t, tokens)
}

func TestResolveAccessTokens_MissingSessionReturnsErrNoValidToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mgr := newResolveManager(t, ti.conn, testenv.NewEncryptionClient(t))

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-missing")
	// Client bound, but the subject has never linked an upstream session.
	seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-missing")

	subject := urn.NewUserSubject("resolve-missing-subject")
	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)
	require.Nil(t, tokens)
}

func TestResolveAccessTokens_ExpiredAuthorizationRejectsUnexpiredAccessToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-expired-authorization")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-expired-authorization")
	subject := urn.NewUserSubject("resolve-expired-authorization-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "still-unexpired-access-token")

	_, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		AuthorizationExpiresAt:  conv.ToPGTimestamptz(time.Now().Add(-time.Minute)),
		Scopes:                  []string{},
	})
	require.NoError(t, err)

	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)
	require.Nil(t, tokens)
}

// TestResolveAccessTokens_TenantClientOnPlatformIssuer proves an existing outbound
// session on a tenant client that points at a platform issuer resolves its
// outbound token through the unchanged runtime path.
func TestResolveAccessTokens_TenantClientOnPlatformIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	platformID := seedGlobalRemoteIssuer(t, ctx, ti.conn, "resolve-platform")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "resolve-platform-usi")
	clientID := createRemoteClient(t, ctx, ti, platformID.String(), userIssuerID.String(), "resolve-platform-client")
	placeClientForSignIn(t, ctx, ti.conn, uuid.MustParse(clientID), userIssuerID)

	subject := urn.NewUserSubject("resolve-platform-subject")
	accessEnc := sealSessionToken(t, ti.conn, uuid.MustParse(clientID), upstreamtokens.RemoteSessionAccessToken, "platform-upstream-token")
	_, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   uuid.MustParse(clientID),
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)

	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{platformID: {Token: "platform-upstream-token", Resource: "", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: uuid.MustParse(clientID)}}, tokenCredentials(tokens))
}

// Two clients on distinct remote issuers bound to one user_session_issuer —
// the multi-upstream shape a meta MCP server produces. Every entry must carry
// its own token and its own grant-time resource so dispatch can route per
// upstream instead of picking arbitrarily.
func TestResolveAccessTokens_MultipleUpstreamsCarryQualifiedResources(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-multi")
	clientA, remoteIssuerA := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-multi-a")
	clientB, remoteIssuerB := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-multi-b")

	subject := urn.NewUserSubject("resolve-multi-subject")
	for _, seed := range []struct {
		clientID uuid.UUID
		token    string
		resource string
	}{
		{clientID: clientA, token: "token-a", resource: "https://a.example.com/mcp"},
		{clientID: clientB, token: "token-b", resource: "https://b.example.com/mcp"},
	} {
		accessEnc := sealSessionToken(t, ti.conn, seed.clientID, upstreamtokens.RemoteSessionAccessToken, seed.token)
		_, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn:              subject,
			UserSessionIssuerID:     userIssuerID,
			RemoteSessionClientID:   seed.clientID,
			AccessTokenOrgEncrypted: accessEnc,
			AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
			Scopes:                  []string{},
			Resource:                conv.ToPGText(seed.resource),
		})
		require.NoError(t, err)
	}

	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{
		remoteIssuerA: {Token: "token-a", Resource: "https://a.example.com/mcp", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientA},
		remoteIssuerB: {Token: "token-b", Resource: "https://b.example.com/mcp", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientB},
	}, tokenCredentials(tokens))
}

// The partial variant the meta MCP gate calls: a bound client the subject
// never linked is skipped, and the linked sibling still resolves with its
// qualified resource — one unconnected provider must not blank the session.
func TestResolveAvailableAccessTokens_SkipsUnlinkedClients(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	enc := testenv.NewEncryptionClient(t)
	mgr := newResolveManager(t, ti.conn, enc)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-partial")
	clientA, remoteIssuerA := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-partial-a")
	clientB, remoteIssuerB := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-partial-b")

	subject := urn.NewUserSubject("resolve-partial-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientA, upstreamtokens.RemoteSessionAccessToken, "token-a")
	_, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientA,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
		Resource:                conv.ToPGText("https://a.example.com/mcp"),
	})
	require.NoError(t, err)

	skipped := new(remotesessions.SkippedClients)
	tokens, err := mgr.ResolveAvailableAccessTokens(ctx, remotesessions.RefreshAttribution{}.NotingSkips(skipped), *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{
		remoteIssuerA: {Token: "token-a", Resource: "https://a.example.com/mcp", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: clientA},
	}, tokenCredentials(tokens))

	require.ErrorIs(t, skipped.Reason(*authCtx.ProjectID, remoteIssuerB, uuid.NullUUID{UUID: clientB, Valid: true}), remotesessions.ErrNoValidToken)
	require.NoError(t, skipped.Reason(*authCtx.ProjectID, remoteIssuerA, uuid.NullUUID{UUID: clientA, Valid: true}))

	// The strict variant still refuses the same shape, pinning that partial
	// resolution changed nothing for direct-endpoint callers.
	_, err = mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)
}

// Every bound client unlinked: the partial variant returns an empty map, not
// an error — the session serves and each member degrades member-scoped.
func TestResolveAvailableAccessTokens_AllUnlinkedResolvesEmpty(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mgr := newResolveManager(t, ti.conn, testenv.NewEncryptionClient(t))

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-resolve-partial-empty")
	seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-resolve-partial-empty")

	subject := urn.NewUserSubject("resolve-partial-empty-subject")
	tokens, err := mgr.ResolveAvailableAccessTokens(ctx, remotesessions.RefreshAttribution{}, *authCtx.ProjectID, authCtx.ActiveOrganizationID, userIssuerID, subject)
	require.NoError(t, err)
	require.Empty(t, tokens)
}
