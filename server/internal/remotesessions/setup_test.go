package remotesessions_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	issuersgen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	assetsrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	jsonwebkeysetsrepo "github.com/speakeasy-api/gram/server/internal/jsonwebkeysets/repo"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/productfeaturestest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/tunnel/route"
)

var (
	infra                *testenv.Environment
	testIssuerTLSRootCAs *x509.CertPool
)

func TestMain(m *testing.M) {
	certificateServer := httptest.NewTLSServer(nil)
	testIssuerTLSRootCAs = x509.NewCertPool()
	testIssuerTLSRootCAs.AddCert(certificateServer.Certificate())
	certificateServer.Close()

	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res
	remotesessions.DelegationTestDatabase = res.CloneTestDatabase
	remotesessions.IssuerKeySetTestRedis = res.NewRedisClient

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
	}

	os.Exit(code)
}

// testServerURL is the default-domain base URL the test service derives MCP
// URLs from when migrating legacy client registrations.
const testServerURL = "https://app.getgram.ai"

type testInstance struct {
	service        *remotesessions.Service
	conn           *pgxpool.Pool
	sessionManager *sessions.Manager
	envEntries     *environments.EnvironmentEntries
	redisCache     *cache.RedisCacheAdapter
	tunnelRoutes   *route.RouteTable
	features       *productfeatures.Client
}

type testServiceConfig struct {
	tunnelRouting bool
	maxDBConns    int32
	lockTimeout   time.Duration
	// noProber builds the service without a protected resource prober, so
	// scope resolution ignores resource rows.
	noProber bool
}

func newTestService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()
	return newTestServiceWithConfig(t, testServiceConfig{tunnelRouting: false})
}

func newTestServiceWithConfig(t *testing.T, cfg testServiceConfig) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{}, guardian.WithTLSRootCAs(testIssuerTLSRootCAs))
	require.NoError(t, err)

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	if cfg.maxDBConns > 0 {
		poolConfig := conn.Config()
		conn.Close()
		poolConfig.MaxConns = cfg.maxDBConns
		conn, err = pgxpool.NewWithConfig(ctx, poolConfig)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
	}

	if cfg.lockTimeout > 0 {
		conn = testenv.NewLockTimeoutPool(t, conn, cfg.lockTimeout)
	}

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	redisCache := cache.NewRedisCacheAdapter(redisClient)

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	enc := testenv.NewEncryptionClient(t)
	envEntries := environments.NewEnvironmentEntries(logger, conn, enc, mcpmetadatarepo.New(conn))

	serverURL, err := url.Parse(testServerURL)
	require.NoError(t, err)
	var tunnelRoutes *route.RouteTable
	var tunnels *tunnelrouting.HTTPClient
	if cfg.tunnelRouting {
		tunnelRoutes = route.NewRouteTable()
		tunnels = tunnelrouting.NewHTTPClient(tunnelRoutes, "test-forward-token", guardianPolicy, []string{"127.0.0.0/8"})
	}

	features := productfeatures.NewClient(logger, tracerProvider, conn, redisClient)
	prober := protectedresource.NewProber(conn, guardianPolicy)
	if cfg.noProber {
		prober = nil
	}

	svc := remotesessions.NewService(
		logger,
		tracerProvider,
		testenv.NewMeterProvider(t),
		conn,
		sessionManager,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()),
		enc, clientsecretstest.New(t, conn, enc),
		envEntries,
		guardianPolicy,
		tunnels,
		audit.NewLogger(),
		serverURL,
		remotesessions.NewIdentityCommitter(logger, conn, enc, clientsecretstest.New(t, conn, enc), audit.NewLogger(), serverURL, guardianPolicy, tunnels, nil),
		newRefreshService(t, logger, testenv.NewMeterProvider(t), conn, enc, guardianPolicy, tunnels, redisCache),
		features,
		prober,
	)

	return ctx, &testInstance{
		service:        svc,
		conn:           conn,
		sessionManager: sessionManager,
		envEntries:     envEntries,
		redisCache:     redisCache,
		tunnelRoutes:   tunnelRoutes,
		features:       features,
	}
}

// newChallengeManager is remotesessions.NewChallengeManager with the
// organization encryption seams a process with organization encryption
// passes; opts are applied after them, so a test can replace either.
func newChallengeManager(t *testing.T, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider, conn *pgxpool.Pool, enc *encryption.Client, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, locks cache.Cache, serverURL *url.URL, opts ...remotesessions.ChallengeManagerOption) *remotesessions.ChallengeManager {
	t.Helper()

	seams := []remotesessions.ChallengeManagerOption{
		remotesessions.WithClientSecrets(clientsecretstest.New(t, conn, enc)),
		remotesessions.WithUpstreamTokens(upstreamtokenstest.New(t, conn, enc)),
	}

	return remotesessions.NewChallengeManager(logger, tracerProvider, meterProvider, conn, enc, policy, tunnels, locks, serverURL, append(seams, opts...)...)
}

// newRefreshService is remotesessions.NewRefreshService with the
// organization encryption seams; opts are applied after them.
func newRefreshService(t *testing.T, logger *slog.Logger, meterProvider metric.MeterProvider, conn *pgxpool.Pool, enc *encryption.Client, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, locks cache.Cache, opts ...remotesessions.RefreshOption) *remotesessions.RefreshService {
	t.Helper()

	seams := []remotesessions.RefreshOption{
		remotesessions.WithRefreshClientSecrets(clientsecretstest.New(t, conn, enc)),
		remotesessions.WithRefreshUpstreamTokens(upstreamtokenstest.New(t, conn, enc)),
	}

	return remotesessions.NewRefreshService(logger, meterProvider, conn, enc, policy, tunnels, locks, append(seams, opts...)...)
}

// sealSessionToken seals plaintext for the organization that owns clientID's
// sessions, the way the product stores a session token, so a fixture can
// plant it.
func sealSessionToken(t *testing.T, conn *pgxpool.Pool, clientID uuid.UUID, columns orgencryption.CopyColumns, plaintext string) string {
	t.Helper()

	organizationID, err := repo.New(conn).GetRemoteSessionClientTenantOrganizationID(t.Context(), clientID)
	require.NoError(t, err)
	require.NotEmpty(t, organizationID, "a session's tokens are sealed under its client's organization")

	return upstreamtokenstest.Seal(t, conn, organizationID, columns, plaintext)
}

// storeClientSecret stores plaintext as client's secret through the product's
// seam, so it lands in the column the client's owner opens.
func storeClientSecret(t *testing.T, conn *pgxpool.Pool, client repo.RemoteSessionClient, plaintext string) repo.RemoteSessionClient {
	t.Helper()

	stored, err := clientsecretstest.New(t, conn, testenv.NewEncryptionClient(t)).Set(t.Context(), conn, client.ID, clientsecrets.OwnerOf(client.OrganizationID, client.ProjectID), []byte(plaintext), client.ClientSecretExpiresAt)
	require.NoError(t, err)

	return stored
}

// openClientSecret opens client's stored secret the way the product does.
func openClientSecret(t *testing.T, conn *pgxpool.Pool, client repo.RemoteSessionClient) string {
	t.Helper()

	plaintext, err := clientsecretstest.New(t, conn, testenv.NewEncryptionClient(t)).Open(t.Context(), nil, clientsecrets.OwnerOf(client.OrganizationID, client.ProjectID), clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted))
	require.NoError(t, err)

	return plaintext
}

// clientRow reads the client row as stored, secret columns included.
func clientRow(t *testing.T, conn *pgxpool.Pool, id uuid.UUID) repo.RemoteSessionClient {
	t.Helper()

	row, err := repo.New(conn).GetRemoteSessionClientRowFixture(t.Context(), id)
	require.NoError(t, err)

	return row
}

// suspendOrganizationKey suspends the organization's key for useCase,
// creating it first, so nothing can be sealed or opened under it.
func suspendOrganizationKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, useCase orgencryption.UseCase) {
	t.Helper()

	provisionOrganizationKey(t, ctx, conn, organizationID, useCase)
	require.NoError(t, orgencryptiontest.Shared(t, conn).Provisioner.Suspend(ctx, organizationID, "customer disabled the key", orgencryption.SystemActor()))
}

// provisionOrganizationKey does what the organization's first write for
// useCase does, creating its key and recording org_kms, ahead of it, for tests whose connection budget leaves no room for
// the first write to create it.
func provisionOrganizationKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, useCase orgencryption.UseCase) {
	t.Helper()

	_, err := orgencryptiontest.Cipher(t, conn, testenv.NewEncryptionClient(t)).DecideToWrite(ctx, organizationID, useCase)
	require.NoError(t, err)
}

// openStoredToken opens a token stored in an organization column through the
// same organization encryption the product uses.
func openStoredToken(t *testing.T, conn *pgxpool.Pool, organizationID pgtype.Text, columns orgencryption.CopyColumns, stored pgtype.Text) string {
	t.Helper()

	plaintext, err := tryOpenStoredToken(t, conn, organizationID, columns, stored)
	require.NoError(t, err)

	return plaintext
}

// tryOpenStoredToken is openStoredToken for callers that cannot fail the test,
// such as a callback running off the test goroutine.
func tryOpenStoredToken(t *testing.T, conn *pgxpool.Pool, organizationID pgtype.Text, columns orgencryption.CopyColumns, stored pgtype.Text) (string, error) {
	t.Helper()

	plaintext, err := upstreamtokenstest.New(t, conn, testenv.NewEncryptionClient(t)).Open(t.Context(), nil, organizationID, columns, upstreamtokens.Stored(stored))
	if err != nil {
		return "", fmt.Errorf("open stored token: %w", err)
	}

	return plaintext, nil
}

// withExactAccessGrants installs exactly the supplied grant set on a fresh
// principal and returns a context bound to those grants. Use it to exercise
// RBAC-deny paths.
func withExactAccessGrants(t *testing.T, ctx context.Context, conn *pgxpool.Pool, grants ...authz.Grant) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	authCtx.AccountType = "enterprise"
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	principal := urn.NewPrincipal(urn.PrincipalTypeRole, "remotesessions-rbac-grants-"+uuid.NewString())
	for _, grant := range grants {
		selectors, _ := grant.Selector.MarshalJSON()
		_, err := accessrepo.New(conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			PrincipalUrn:   principal,
			Scope:          string(grant.Scope),
			Selectors:      selectors,
		})
		require.NoError(t, err)
	}

	loadedGrants, err := authz.LoadGrants(ctx, conn, authCtx.ActiveOrganizationID, []urn.Principal{principal})
	require.NoError(t, err)

	return authz.GrantsToContext(ctx, loadedGrants)
}

// mismatchedFields reduces a preflight's or candidate's mismatch set to the
// field names alone, for assertions about which fields disagree rather than
// about what their values are.
func mismatchedFields(mismatches []*types.IssuerFieldMismatch) []string {
	fields := make([]string, 0, len(mismatches))
	for _, mismatch := range mismatches {
		fields = append(fields, mismatch.Field)
	}

	return fields
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}

func createRemoteClient(t *testing.T, ctx context.Context, ti *testInstance, issuerID, userIssuerID, clientID string) string {
	t.Helper()
	created, err := ti.service.CreateRemoteSessionClient(ctx, &clientsgen.CreateRemoteSessionClientPayload{
		RemoteSessionIssuerID: issuerID,
		UserSessionIssuerIds:  []string{userIssuerID},
		ClientID:              clientID,
		ClientSecret:          nil,
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
	})
	require.NoError(t, err)
	return created.ID
}

func insertRemoteSession(t *testing.T, ctx context.Context, conn *pgxpool.Pool, principal urn.SessionSubject, userIssuerID, clientID string) repo.RemoteSession {
	t.Helper()
	userIssuerUUID, err := uuid.Parse(userIssuerID)
	require.NoError(t, err)
	clientUUID, err := uuid.Parse(clientID)
	require.NoError(t, err)

	// A session takes its client's organization only when that organization
	// exists; a session without one cannot hold a sealed token.
	ciphertext := ""
	organizationID, err := repo.New(conn).GetRemoteSessionClientTenantOrganizationID(ctx, clientUUID)
	require.NoError(t, err)
	_, err = orgrepo.New(conn).GetOrganizationMetadata(ctx, organizationID)
	if !errors.Is(err, pgx.ErrNoRows) {
		require.NoError(t, err)
		ciphertext = upstreamtokenstest.Seal(t, conn, organizationID, upstreamtokens.RemoteSessionAccessToken, "fixture-access")
	}
	row, err := repo.New(conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              principal,
		UserSessionIssuerID:     userIssuerUUID,
		RemoteSessionClientID:   clientUUID,
		AccessTokenOrgEncrypted: ciphertext,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)
	return row
}

// seedUser inserts a users row so a `user:<id>` subject URN resolves to a
// display name and email when listing outbound sessions.
func seedUser(t *testing.T, ctx context.Context, conn *pgxpool.Pool, id, email, displayName string) {
	t.Helper()
	_, err := usersrepo.New(conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          id,
		Email:       email,
		DisplayName: displayName,
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)
}

func createUserSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) uuid.UUID {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	return issuer.ID
}

// seedOrganizationTierUserSessionIssuer creates an issuer shared by every
// project in the caller's organization.
func seedOrganizationTierUserSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) uuid.UUID {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	id, err := testrepo.New(conn).InsertOrganizationTierUserSessionIssuerFixture(ctx, testrepo.InsertOrganizationTierUserSessionIssuerFixtureParams{
		OrganizationID:     conv.ToPGText(authCtx.ActiveOrganizationID),
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	return id
}

// createTrustedOrganizationTierUserSessionIssuer creates an organization-level
// inbound session issuer whose trust anchor is remoteIssuerID.
func createTrustedOrganizationTierUserSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string, remoteIssuerID uuid.UUID) uuid.UUID {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return createTrustedOrganizationTierUserSessionIssuerForOrganization(t, ctx, conn, authCtx.ActiveOrganizationID, slug, remoteIssuerID)
}

// createTrustedOrganizationTierUserSessionIssuerForOrganization bypasses the
// management API's tenant validation so lifecycle tests can cover malformed or
// legacy cross-tenant references defensively.
func createTrustedOrganizationTierUserSessionIssuerForOrganization(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID, slug string, remoteIssuerID uuid.UUID) uuid.UUID {
	t.Helper()

	issuer, err := usersessionsrepo.New(conn).CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:               conv.ToPGText(organizationID),
		Slug:                         slug,
		AuthnChallengeMode:           "interactive",
		SessionDuration:              pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
		TrustedRemoteSessionIssuerID: conv.ToNullUUID(remoteIssuerID),
		TrustedRemoteSessionClientID: uuid.NullUUID{},
	})
	require.NoError(t, err)
	return issuer.ID
}

func createTrustedClientOrganizationTierUserSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string, remoteIssuerID, remoteClientID uuid.UUID) uuid.UUID {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return createTrustedClientOrganizationTierUserSessionIssuerForOrganization(t, ctx, conn, slug, authCtx.ActiveOrganizationID, remoteIssuerID, remoteClientID)
}

func createTrustedClientOrganizationTierUserSessionIssuerForOrganization(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug, organizationID string, remoteIssuerID, remoteClientID uuid.UUID) uuid.UUID {
	t.Helper()

	issuer, err := usersessionsrepo.New(conn).CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:               conv.ToPGText(organizationID),
		Slug:                         slug,
		AuthnChallengeMode:           "interactive",
		SessionDuration:              pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
		TrustedRemoteSessionIssuerID: conv.ToNullUUID(remoteIssuerID),
		TrustedRemoteSessionClientID: conv.ToNullUUID(remoteClientID),
	})
	require.NoError(t, err)
	return issuer.ID
}

func clearTrustedRemoteSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, issuerID uuid.UUID) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	empty := ""
	_, err := usersessionsrepo.New(conn).UpdateOrganizationUserSessionIssuer(ctx, usersessionsrepo.UpdateOrganizationUserSessionIssuerParams{
		Slug:                          pgtype.Text{},
		AuthnChallengeMode:            pgtype.Text{},
		SessionDuration:               pgtype.Interval{},
		ClientIDMetadataAdmissionMode: pgtype.Text{},
		TrustedRemoteSessionIssuerID:  conv.PtrToPGText(&empty),
		TrustedRemoteSessionClientID:  conv.PtrToPGText(&empty),
		ID:                            issuerID,
		OrganizationID:                authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
}

// remoteSessionClientOrganizationID reads the persisted organization_id of a
// remote_session_client by id (scoped to its project).
func remoteSessionClientOrganizationID(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, clientID uuid.UUID) string {
	t.Helper()

	row, err := repo.New(conn).GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{
		ID:        clientID,
		ProjectID: projectID,
	})
	require.NoError(t, err)

	return row.RemoteSessionClient.OrganizationID.String
}

// createProject creates a second project in the test's organization so tests
// can exercise cross-project (cross-tenant) rejection paths.
func createProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) uuid.UUID {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	p, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	return p.ID
}

// createUserSessionIssuerInProject creates an inbound session issuer owned by an
// arbitrary project rather than the one on the auth context.
func createUserSessionIssuerInProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, slug string) uuid.UUID {
	t.Helper()
	issuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	return issuer.ID
}

// createRemoteIssuerInProject creates an outbound session issuer owned by an
// arbitrary project rather than the one on the auth context.
func createRemoteIssuerInProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, slug string) uuid.UUID {
	t.Helper()
	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         conv.ToNullUUID(projectID),
		Slug:                              slug,
		Issuer:                            "https://idp.example.com",
		AuthorizationEndpoint:             conv.ToPGText("https://idp.example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://idp.example.com/token"),
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	return issuer.ID
}

// createTestImageAsset inserts an image asset row owned by the auth context's
// project so issuer logo tests have a valid assets FK target. The sha256 is
// derived from a fresh uuid so repeated calls never collide on the
// per-project content-dedupe unique index.
func createTestImageAsset(t *testing.T, ctx context.Context, conn *pgxpool.Pool) uuid.UUID {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	sum := sha256.Sum256([]byte(uuid.NewString()))
	asset, err := assetsrepo.New(conn).CreateAsset(ctx, assetsrepo.CreateAssetParams{
		Name:           "issuer-logo.png",
		Url:            "https://assets.example.com/issuer-logo.png",
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(hex.EncodeToString(sum[:])),
		Kind:           "image",
		ContentType:    "image/png",
		ContentLength:  1024,
	})
	require.NoError(t, err)
	return asset.ID
}

// seedOrgLevelRemoteIssuer creates an organization-level (cross-project,
// project_id IS NULL) outbound session issuer owned by the supplied organization.
// Org-level issuers are addressed only by id; pass the caller's active org to
// mint an inherited issuer or a different org to exercise cross-org isolation.
func seedOrgLevelRemoteIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID, slug string) uuid.UUID {
	t.Helper()
	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{},
		OrganizationID:                    conv.ToPGText(organizationID),
		Slug:                              slug,
		Issuer:                            "https://idp.example.com",
		AuthorizationEndpoint:             conv.ToPGText("https://idp.example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://idp.example.com/token"),
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	return issuer.ID
}

// seedGlobalRemoteIssuer creates a platform (global) outbound session issuer:
// project_id IS NULL AND organization_id IS NULL, the shared catalog partition
// owned by Speakeasy platform admins. Tenants inherit it read-only and may
// attach their own clients to it.
func seedGlobalRemoteIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) uuid.UUID {
	t.Helper()
	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{},
		OrganizationID:                    pgtype.Text{String: "", Valid: false},
		Slug:                              slug,
		Issuer:                            "https://" + slug + ".example.com",
		AuthorizationEndpoint:             conv.ToPGText("https://" + slug + ".example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://" + slug + ".example.com/token"),
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	return issuer.ID
}

// seedRemoteIssuerWithURL creates an outbound session issuer at a chosen tenancy
// tier carrying a specific upstream URL. The tier-specific seeders above all
// hardcode their issuer URL, which is exactly the column resolveRemoteSessionIssuer
// matches on, so resolution tests need to set it per row.
//
// Pass a valid projectID for the project tier, a zero projectID plus an
// organizationID for the organization tier, and neither for the platform tier.
func seedRemoteIssuerWithURL(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.NullUUID, organizationID pgtype.Text, slug, issuerURL string) uuid.UUID {
	t.Helper()
	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         projectID,
		OrganizationID:                    organizationID,
		Slug:                              slug,
		Issuer:                            issuerURL,
		AuthorizationEndpoint:             conv.ToPGText(issuerURL + "/authorize"),
		TokenEndpoint:                     conv.ToPGText(issuerURL + "/token"),
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	return issuer.ID
}

// seedOrgLevelRemoteClient creates an organization-level (project_id IS NULL,
// organization_id set) remote_session_client referencing remoteIssuerID and
// places it on a server for each userSessionIssuerID. Org-level
// clients carry no project; any project in the org can bind one to its own
// user_session_issuer.
func seedOrgLevelRemoteClient(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, remoteIssuerID uuid.UUID, clientID string, userSessionIssuerIDs ...uuid.UUID) uuid.UUID {
	t.Helper()
	q := repo.New(conn)
	created, err := q.CreateRemoteSessionClientFixture(ctx, repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:             uuid.NullUUID{},
		OrganizationID:        conv.ToPGText(organizationID),
		RemoteSessionIssuerID: remoteIssuerID,
		ClientID:              clientID,
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
	})
	require.NoError(t, err)
	for _, usi := range userSessionIssuerIDs {
		placeClientForSignIn(t, ctx, conn, created.ID, usi)
	}
	return created.ID
}

func seedTrustedIdentityProviderClient(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	organizationID := conv.ToPGText(authCtx.ActiveOrganizationID)

	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{},
		OrganizationID:                    organizationID,
		Slug:                              slug,
		Issuer:                            "https://" + slug + ".example.com",
		AuthorizationEndpoint:             conv.ToPGText("https://" + slug + ".example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://" + slug + ".example.com/token"),
		ScopesSupported:                   []string{"openid", "email", "offline_access"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	client, err := repo.New(conn).CreateRemoteSessionClientFixture(ctx, repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:                       uuid.NullUUID{},
		OrganizationID:                  organizationID,
		RemoteSessionIssuerID:           issuer.ID,
		ClientID:                        slug + "-client",
		ClientSecretEncrypted:           conv.ToPGText("encrypted-test-secret"),
		ClientIDIssuedAt:                conv.ToPGTimestamptz(time.Now().UTC()),
		ClientSecretExpiresAt:           pgtype.Timestamptz{},
		TokenEndpointAuthMethod:         conv.ToPGText("client_secret_basic"),
		TokenEndpointAuthAudienceFormat: pgtype.Text{},
		Scope:                           []string{"openid", "email", "offline_access"},
		Audience:                        pgtype.Text{},
		LegacyCallbackUrl:               false,
	})
	require.NoError(t, err)
	return issuer.ID, client.ID
}

// placeClientForSignIn creates a hosted placement for a registration. A hosted
// server gives the sign-in issuer reachability without supplying a resource URL.
func placeClientForSignIn(t *testing.T, ctx context.Context, conn *pgxpool.Pool, clientID, signInID uuid.UUID) uuid.UUID {
	t.Helper()
	return placeClientForSignInInProject(t, ctx, conn, projectIDFromContext(t, ctx), activeOrganizationID(t, ctx), clientID, signInID)
}

func placeClientForSignInInProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID string, clientID, signInID uuid.UUID) uuid.UUID {
	t.Helper()
	fixture := attachFixture{ti: &testInstance{conn: conn}, projectID: projectID, orgID: organizationID}
	serverID := fixture.hostedServer(t, ctx, "registration-"+uuid.NewString(), conv.ToNullUUID(signInID))
	associateClient(t, ctx, conn, organizationID, projectID, serverID, clientID)
	return serverID
}

// seedRemoteClientAtTier creates a remote client with explicit tenancy and
// binds it to each supplied inbound session issuer.
func seedRemoteClientAtTier(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.NullUUID, organizationID pgtype.Text, remoteIssuerID uuid.UUID, clientID string, userSessionIssuerIDs ...uuid.UUID) uuid.UUID {
	t.Helper()
	q := repo.New(conn)
	created, err := q.CreateRemoteSessionClientFixture(ctx, repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:             projectID,
		OrganizationID:        organizationID,
		RemoteSessionIssuerID: remoteIssuerID,
		ClientID:              clientID,
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
	})
	require.NoError(t, err)
	for _, userSessionIssuerID := range userSessionIssuerIDs {
		placementProject := projectIDFromContext(t, ctx)
		if projectID.Valid {
			placementProject = projectID.UUID
		}
		placeClientForSignInInProject(t, ctx, conn, placementProject, activeOrganizationID(t, ctx), created.ID, userSessionIssuerID)
	}
	return created.ID
}

// attachRemoteMcpServerToIssuer creates a remote-backed server on issuerID.
// Registrations derive serverURL only from an explicit association or offer.
func attachRemoteMcpServerToIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, issuerID uuid.UUID, slug, serverURL string) uuid.UUID {
	t.Helper()
	remoteServer, err := remotemcprepo.New(conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     projectID,
		TransportType: "sse",
		Url:           serverURL,
	})
	require.NoError(t, err)
	server, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		RemoteMcpServerID:   conv.ToNullUUID(remoteServer.ID),
		Visibility:          "private",
		UserSessionIssuerID: conv.ToNullUUID(issuerID),
	})
	require.NoError(t, err)
	return server.ID
}

// seedMCPServerInOrg creates a project in the supplied organization and an MCP
// server within it, returning the MCP server id. Used to exercise cross-org
// isolation on org-admin MCP server lookups.
func seedMCPServerInOrg(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID, slug string) uuid.UUID {
	t.Helper()
	project, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	// MCP servers require exactly one backend; seed a remote MCP server to satisfy
	// the backend-exclusivity constraint.
	remoteServer, err := remotemcprepo.New(conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     project.ID,
		TransportType: "sse",
		Url:           "https://mcp.example.com",
	})
	require.NoError(t, err)

	issuerID := createUserSessionIssuerInProject(t, ctx, conn, project.ID, "usi-"+uuid.NewString()[:8])

	server, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           project.ID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		RemoteMcpServerID:   conv.ToNullUUID(remoteServer.ID),
		Visibility:          "private",
		UserSessionIssuerID: conv.ToNullUUID(issuerID),
	})
	require.NoError(t, err)
	return server.ID
}

// createOrganization seeds a second organization_metadata row so tests can
// exercise cross-organization isolation. Returns the new organization id.
func createOrganization(t *testing.T, ctx context.Context, conn *pgxpool.Pool, slug string) string {
	t.Helper()
	orgID := uuid.NewString()
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        slug,
		Slug:        slug,
		WorkosID:    pgtype.Text{String: orgID, Valid: true},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)
	return orgID
}

func createRemoteIssuer(t *testing.T, ctx context.Context, svc *testInstance, slug, regEndpoint string) string {
	t.Helper()
	authEP := "https://idp.example.com/authorize"
	tokenEP := "https://idp.example.com/token"
	regEP := regEndpoint
	created, err := svc.service.CreateRemoteSessionIssuer(ctx, &issuersgen.CreateRemoteSessionIssuerPayload{
		Slug:                              slug,
		Issuer:                            "https://idp.example.com",
		AuthorizationEndpoint:             &authEP,
		TokenEndpoint:                     &tokenEP,
		RegistrationEndpoint:              &regEP,
		JwksURI:                           nil,
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
		Oidc:                              nil,
		Passthrough:                       nil,
	})
	require.NoError(t, err)
	return created.ID
}

// withAdmin returns ctx with the auth context's IsAdmin flag flipped to true.
// Tests for admin-only endpoints opt in explicitly so non-admin paths exercise
// the realistic default produced by authztest.InitAuthContext.
func withAdmin(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	authCtx.IsAdmin = true
	return contextvalues.SetAuthContext(ctx, authCtx)
}

// requirePlatformIssuerUnchanged asserts the platform issuer row still exists in
// the global partition (NULL project_id, NULL organization_id) and was not
// renamed, i.e. no tenant-scoped mutation touched it. Reads through the
// platform-admin global query, which matches only global rows.
func requirePlatformIssuerUnchanged(t *testing.T, ctx context.Context, conn *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	row, err := repo.New(conn).GetGlobalRemoteSessionIssuerByID(ctx, id)
	require.NoError(t, err, "platform issuer should still exist in the global partition")
	require.False(t, row.ProjectID.Valid, "platform issuer project_id must stay NULL")
	require.False(t, row.OrganizationID.Valid, "platform issuer organization_id must stay NULL")
	require.False(t, row.Name.Valid, "platform issuer name must be untouched")
}

// seedProjectRemoteClientNoOrg creates a project-owned remote_session_client
// with a NULL organization_id, mirroring a legacy row from before the
// organization_id backfill. Used to prove counts and reachability do not depend
// on the client's organization_id being populated.
func seedProjectRemoteClientNoOrg(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, remoteIssuerID uuid.UUID, clientID string) uuid.UUID {
	t.Helper()
	created, err := repo.New(conn).CreateRemoteSessionClientFixture(ctx, repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:             conv.ToNullUUID(projectID),
		OrganizationID:        pgtype.Text{String: "", Valid: false},
		RemoteSessionIssuerID: remoteIssuerID,
		ClientID:              clientID,
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
	})
	require.NoError(t, err)
	return created.ID
}

// enableCustomerManagedKeys grants the entitlement the JSON Web Key Set attach
// and detach paths are gated on. Every other remote_session_client method is
// ungated, so tests that do not touch a key set never need to call this.
//
// Takes an explicit organization id rather than reading it back out of the auth
// context. The product-feature cache is Redis-backed and keyed by organization
// id, while this package's harness hands every test the same seeded
// organization, so a test asserting the *refusal* has to run against an
// organization of its own or a parallel sibling's enable lands in the very
// cache entry it reads.
func (ti *testInstance) enableCustomerManagedKeys(t *testing.T, ctx context.Context, organizationID string) {
	t.Helper()

	productfeaturestest.Enable(t, ctx, ti.conn, ti.features, organizationID, productfeatures.FeatureCustomerManagedEncryptionKeys)
}

// activeOrganizationID returns the organization the context's principal acts in.
func activeOrganizationID(t *testing.T, ctx context.Context) string {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	return authCtx.ActiveOrganizationID
}

// withOrganization rebinds the auth context to another organization and grants
// it org:admin. RBAC then passes in that organization, which is what leaves the
// entitlement as the only remaining thing that can refuse.
func withOrganization(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	authCtx.ActiveOrganizationID = organizationID
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	return withExactAccessGrants(t, ctx, conn, authz.Grant{
		Scope:    authz.ScopeOrgAdmin,
		Selector: authz.NewSelector(authz.ScopeOrgAdmin, organizationID),
	})
}

// createJsonWebKeySet builds a set through the shared testenv fixture, which
// writes the credential / external key / set chain directly. Going through the
// jsonwebkeysets service instead would mean minting a real key through a KMS
// signing client, which is more machinery than these tests need: nothing here
// reads the set's keys, only the reference to the set row.
func createJsonWebKeySet(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID, name string) uuid.UUID {
	t.Helper()

	setID, err := testrepo.New(conn).SeedJsonWebKeySetFixture(ctx, testrepo.SeedJsonWebKeySetFixtureParams{
		OrganizationID: organizationID,
		Name:           name,
	})
	require.NoError(t, err)

	return setID
}

// createJsonWebKey plants a valid public key in a fixture set without involving
// the external KMS signer. Its private half exists only long enough to derive
// the public modulus and is never persisted.
func createJsonWebKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, setID uuid.UUID, state, kid string) uuid.UUID {
	t.Helper()

	set, err := jsonwebkeysetsrepo.New(conn).GetJsonWebKeySet(ctx, jsonwebkeysetsrepo.GetJsonWebKeySetParams{
		ID:             setID,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	keyMaterial, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	publicJWK, err := json.Marshal(map[string]string{
		"alg": "RS256",
		"e":   "AQAB",
		"kid": kid,
		"kty": "RSA",
		"n":   base64.RawURLEncoding.EncodeToString(keyMaterial.N.Bytes()),
		"use": "sig",
	})
	require.NoError(t, err)

	key, err := jsonwebkeysetsrepo.New(conn).CreateJsonWebKey(ctx, jsonwebkeysetsrepo.CreateJsonWebKeyParams{
		OrganizationID:  organizationID,
		JsonWebKeySetID: setID,
		ExternalKeyID:   set.ExternalKeyID,
		State:           state,
		Kid:             kid,
		PublicJwk:       publicJWK,
	})
	require.NoError(t, err)

	return key.ID
}

func revokeJsonWebKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, keyID uuid.UUID) {
	t.Helper()

	_, err := jsonwebkeysetsrepo.New(conn).RevokeJsonWebKey(ctx, jsonwebkeysetsrepo.RevokeJsonWebKeyParams{
		ID:             keyID,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
}

// forceTokenEndpointAuthMethod writes a client auth method directly for fixture
// scenarios that need to bypass the management handler's coupling checks.
func forceTokenEndpointAuthMethod(t *testing.T, ctx context.Context, conn *pgxpool.Pool, clientID uuid.UUID, projectID uuid.UUID, method string) {
	t.Helper()

	rows, err := testrepo.New(conn).ForceRemoteSessionClientAuthMethodFixture(ctx, testrepo.ForceRemoteSessionClientAuthMethodFixtureParams{
		TokenEndpointAuthMethod: conv.ToPGText(method),
		ID:                      clientID,
		ProjectID:               conv.ToNullUUID(projectID),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
}
