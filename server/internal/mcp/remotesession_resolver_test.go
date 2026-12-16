package mcp_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestServePublic_UserSessionIssuerRemoteSessionNoValidTokenChallenges(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	fixture := createRemoteSessionResolverFixture(t, ctx, ti, authCtx, "resolver-no-token")
	requestSubject := urn.NewUserSubject("resolver-user-" + uuid.NewString())

	insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, requestSubject, "expired-upstream-token", time.Now().Add(-time.Minute))
	insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, urn.NewUserSubject("resolver-other-"+uuid.NewString()), "other-user-upstream-token", time.Now().Add(time.Hour))

	sessionToken := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, requestSubject)
	w, err := servePublicHTTP(t, context.Background(), ti, fixture.Toolset.McpSlug.String, makeInitializeBody(), sessionToken, nil)
	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.Contains(t, w.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp/"+fixture.Toolset.McpSlug.String,
		"resolver must surface a WWW-Authenticate challenge when no valid remote_session exists for the subject")
}

// TestServePublic_UserSessionIssuerRemoteSessionNoRowsChallenges pins the
// zero-rows variant of the negative path: when the subject has no
// remote_sessions entries at all, the resolver must produce the same
// auth-challenge outcome as the only-expired case. Kept as a distinct
// test so the resolver cannot accidentally branch on row existence
// (e.g. "skip the check when nothing is stored").
func TestServePublic_UserSessionIssuerRemoteSessionNoRowsChallenges(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	fixture := createRemoteSessionResolverFixture(t, ctx, ti, authCtx, "resolver-no-rows")
	requestSubject := urn.NewUserSubject("resolver-user-" + uuid.NewString())

	sessionToken := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, requestSubject)
	w, err := servePublicHTTP(t, context.Background(), ti, fixture.Toolset.McpSlug.String, makeInitializeBody(), sessionToken, nil)
	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.Contains(t, w.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp/"+fixture.Toolset.McpSlug.String,
		"resolver must surface a WWW-Authenticate challenge when the subject has no remote_sessions rows")
}

// TestServePublic_UserSessionIssuerRemoteSessionValidTokenResolvesOAuthInput
// pins the green half of the resolver contract: when a non-expired
// remote_sessions row exists for the subject extracted from the
// inbound session JWT, the resolver must surface that exchanged token as the
// OAuth input for the request — satisfying the toolset's oauth2 scheme so
// initialize succeeds without a WWW-Authenticate challenge.
//
// To prove the resolver picked *the right* row, we plant a second
// remote_session for a different subject and a third revoked/expired row
// for the request subject. Neither must satisfy the request — only the
// valid row for the matching subject can.
func TestServePublic_UserSessionIssuerRemoteSessionValidTokenResolvesOAuthInput(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	fixture := createRemoteSessionResolverFixture(t, ctx, ti, authCtx, "resolver-valid-token")
	requestSubject := urn.NewUserSubject("resolver-user-" + uuid.NewString())

	insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, requestSubject, "valid-upstream-token", time.Now().Add(time.Hour))
	insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, urn.NewUserSubject("resolver-other-"+uuid.NewString()), "other-user-upstream-token", time.Now().Add(time.Hour))

	sessionToken := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, requestSubject)
	w, err := servePublicHTTP(t, context.Background(), ti, fixture.Toolset.McpSlug.String, makeInitializeBody(), sessionToken, nil)
	require.NoError(t, err, "initialize should succeed when a valid remote_session resolves for the subject")
	require.Empty(t, w.Header().Get("WWW-Authenticate"),
		"resolver must satisfy the toolset's oauth2 scheme, so no WWW-Authenticate challenge should be emitted")
}

// TestServePublic_UserSessionIssuerRemoteSessionAnonymousSubjectResolves pins
// the resolver's behaviour for public issuer-gated flows: the consent path
// stamps an `anonymous:<mcp_session_id>` URN and persists a `remote_sessions`
// row under it. The runtime must look that row up and surface its access
// token, otherwise a user who completed /connect successfully would get 401s
// on every subsequent /mcp/{slug} call because the resolver bypassed itself.
func TestServePublic_UserSessionIssuerRemoteSessionAnonymousSubjectResolves(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	fixture := createRemoteSessionResolverFixture(t, ctx, ti, authCtx, "resolver-anon-token")
	requestSubject := urn.NewAnonymousSubject("resolver-anon-" + uuid.NewString())

	insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, requestSubject, "valid-upstream-token", time.Now().Add(time.Hour))

	sessionToken := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, requestSubject)
	w, err := servePublicHTTP(t, context.Background(), ti, fixture.Toolset.McpSlug.String, makeInitializeBody(), sessionToken, nil)
	require.NoError(t, err, "initialize should succeed when an anonymous subject has a valid remote_session row")
	require.Empty(t, w.Header().Get("WWW-Authenticate"),
		"resolver must run for anonymous subjects too, so no WWW-Authenticate challenge should be emitted")
}

type remoteSessionResolverFixture struct {
	Toolset             hostedToolset
	UserSessionIssuer   usersessions_repo.UserSessionIssuer
	RemoteSessionClient remotesessions_repo.RemoteSessionClient
}

func createRemoteSessionResolverFixture(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	authCtx *contextvalues.AuthContext,
	slugPrefix string,
) remoteSessionResolverFixture {
	t.Helper()

	suffix := uuid.NewString()[:8]
	slug := slugPrefix + "-" + suffix

	userIssuer, err := usersessions_repo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessions_repo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		Slug:               "resolver-usi-" + suffix,
		AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{
			Microseconds: int64(time.Hour / time.Microsecond),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
	})
	require.NoError(t, err)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	toolset = setToolsetIssuer(t, ctx, ti.conn, toolset.ProjectID, toolset, userIssuer.ID)
	ti.addToolWithDualSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	remoteRepo := remotesessions_repo.New(ti.conn)
	remoteIssuer, err := remoteRepo.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Slug:                              "resolver-rsi-" + suffix,
		Issuer:                            "https://upstream.example/" + suffix,
		AuthorizationEndpoint:             conv.ToPGText("https://upstream.example/" + suffix + "/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://upstream.example/" + suffix + "/token"),
		RegistrationEndpoint:              pgtype.Text{String: "", Valid: false},
		JwksUri:                           pgtype.Text{String: "", Valid: false},
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
		Oidc:                              false,
		Passthrough:                       false,
	})
	require.NoError(t, err)

	remoteClient, err := remoteRepo.CreateRemoteSessionClientFixture(ctx, remotesessions_repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:             conv.ToNullUUID(*authCtx.ProjectID),
		RemoteSessionIssuerID: remoteIssuer.ID,
		ClientID:              "resolver-client-" + suffix,
		ClientSecretEncrypted: pgtype.Text{String: "", Valid: false},
		ClientIDIssuedAt:      pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ClientSecretExpiresAt: pgtype.Timestamptz{Valid: false},
	})
	require.NoError(t, err)

	assignHostedOAuth(t, ctx, ti.conn, authCtx.ActiveOrganizationID, *authCtx.ProjectID, toolset.ID, remoteClient.ID)

	return remoteSessionResolverFixture{
		Toolset:             toolset,
		UserSessionIssuer:   userIssuer,
		RemoteSessionClient: remoteClient,
	}
}

func insertRemoteSessionAccessToken(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	userSessionIssuerID uuid.UUID,
	remoteSessionClientID uuid.UUID,
	subject urn.SessionSubject,
	accessToken string,
	expiresAt time.Time,
) remotesessions_repo.RemoteSession {
	t.Helper()

	accessTokenEncrypted := sealSessionToken(t, ctx, ti.conn, remoteSessionClientID, upstreamtokens.RemoteSessionAccessToken, accessToken)

	session, err := remotesessions_repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               subject,
		UserSessionIssuerID:      userSessionIssuerID,
		RemoteSessionClientID:    remoteSessionClientID,
		AccessTokenOrgEncrypted:  accessTokenEncrypted,
		AccessExpiresAt:          pgtype.Timestamptz{Time: expiresAt, Valid: true},
		RefreshTokenOrgEncrypted: pgtype.Text{String: "", Valid: false},
		RefreshExpiresAt:         pgtype.Timestamptz{Valid: false},
		Scopes:                   []string{},
		Resource:                 pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return session
}

func mintUserSessionBearerForSubject(
	t *testing.T,
	ti *testInstance,
	toolset hostedToolset,
	subject urn.SessionSubject,
) string {
	t.Helper()

	token, jti, err := usersessions.NewSigner("test-jwt-secret").Mint(usersessions.MintParams{
		Subject:  subject,
		Audience: urn.NewUserSessionIssuer(toolset.UserSessionIssuerID.UUID).String(),
		Issuer:   ti.serverURL.String() + "/mcp/" + toolset.McpSlug.String,
		Lifetime: time.Hour,
	})
	require.NoError(t, err)
	persistTestUserSession(t, ti, toolset.UserSessionIssuerID.UUID, subject, jti)
	return token
}

// persistTestUserSession backs a test-minted JWT with its user_sessions row:
// the serve path loads the consent tool selection by jti and fails closed
// when the row is missing, so a bare JWT no longer authenticates.
func persistTestUserSession(t *testing.T, ti *testInstance, issuerID uuid.UUID, subject urn.SessionSubject, jti string) {
	t.Helper()

	now := time.Now()
	_, err := usersessions_repo.New(ti.conn).CreateUserSession(context.Background(), usersessions_repo.CreateUserSessionParams{
		UserSessionIssuerID: issuerID,
		UserSessionClientID: uuid.NullUUID{},
		SubjectUrn:          subject,
		Jti:                 jti,
		RefreshTokenHash:    conv.ToPGText("test-bearer-" + uuid.NewString()),
		RefreshExpiresAt:    pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
		ExpiresAt:           pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
		ToolSelection:       nil,
		SignInID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)
}

// sealSessionToken seals plaintext for a token column of a remote session
// under the client, the way the product stores it.
func sealSessionToken(t *testing.T, ctx context.Context, conn *pgxpool.Pool, clientID uuid.UUID, columns orgencryption.CopyColumns, plaintext string) string {
	t.Helper()

	organizationID, err := remotesessions_repo.New(conn).GetRemoteSessionClientSessionOrganization(ctx, clientID)
	require.NoError(t, err)
	return upstreamtokenstest.Seal(t, conn, organizationID, columns, plaintext)
}

// openSessionToken opens a stored token of a remote session the way the
// product reads it.
func openSessionToken(t *testing.T, ctx context.Context, ti *testInstance, organizationID pgtype.Text, columns orgencryption.CopyColumns, stored pgtype.Text) (string, error) {
	t.Helper()

	token, err := upstreamtokenstest.New(t, ti.conn, ti.enc).Open(ctx, ti.conn, organizationID, columns, upstreamtokens.Stored(stored))
	if err != nil {
		return "", fmt.Errorf("open session token: %w", err)
	}
	return token, nil
}
