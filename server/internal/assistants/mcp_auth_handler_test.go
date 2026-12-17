package assistants

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newMCPAuthTestService(t *testing.T, conn *pgxpool.Pool) *Service {
	t.Helper()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	meterProvider := testenv.NewMeterProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, nil)
	require.NoError(t, err)
	core := NewServiceCore(
		logger,
		tracerProvider,
		meterProvider,
		conn,
		guardianPolicy,
		testenv.NewEncryptionClient(t),
		testRuntimeBackend{backend: runtimeBackendGKE},
		nil,
		nil,
		nil,
		telemetry.NewStub(logger),
		nil,
		newTestAuditLogger(),
		testIdentityService,
		newTestAuthzEngine(t, conn),
	)
	return &Service{
		tracer:                    tracerProvider.Tracer("test"),
		logger:                    logger,
		auth:                      nil,
		authz:                     nil,
		core:                      core,
		signaler:                  nil,
		bootstrapLimiter:          nil,
		bootstrapAggregateLimiter: nil,
	}
}

func TestGetOrRegisterMCPAuthClientReusesRegistration(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_reuse")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	var registrations atomic.Int32
	requests := make(chan mcpAuthClientRegistrationRequest, 2)
	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registrations.Add(1)
		var request mcpAuthClientRegistrationRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- request
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{
			ClientID:              "stable-client",
			ClientSecret:          "stable-secret",
			ClientSecretExpiresAt: 0,
		})
	}))
	t.Cleanup(registrationServer.Close)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	first, err := service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.NoError(t, err)
	second, err := service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.NoError(t, err)

	require.Equal(t, int32(1), registrations.Load())
	require.Equal(t, first, second)
	require.Equal(t, "stable-client", first.ClientID)
	secret, err := service.core.encryptionClient.Decrypt(first.ClientSecretEncrypted)
	require.NoError(t, err)
	require.Equal(t, "stable-secret", secret)
	request := <-requests
	require.Equal(t, "Speakeasy Assistant "+assistantID.String(), request.ClientName)
	require.Equal(t, []string{redirectURI}, request.RedirectURIs)

	deleteTx := testenv.BeginTx(t, t.Context(), conn)
	deleteQueries := assistantrepo.New(deleteTx)
	err = deleteQueries.DeleteAssistant(t.Context(), assistantrepo.DeleteAssistantParams{
		AssistantID: assistantID,
		ProjectID:   projectID,
	})
	require.NoError(t, err)
	err = deleteQueries.RetireAssistantMCPOAuthClients(t.Context(), assistantrepo.RetireAssistantMCPOAuthClientsParams{
		AssistantID: assistantID,
		ProjectID:   projectID,
	})
	require.NoError(t, err)
	require.NoError(t, deleteTx.Commit(t.Context()))
	registrationDeleted, err := assistantrepo.New(conn).GetAssistantMCPOAuthClientDeleted(
		t.Context(),
		assistantrepo.GetAssistantMCPOAuthClientDeletedParams{
			ProjectID:         projectID,
			AssistantID:       assistantID,
			OauthServerIssuer: registrationServer.URL,
		},
	)
	require.NoError(t, err)
	require.True(t, registrationDeleted)
}

func TestInvalidateMCPAuthClientForcesRegistration(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_invalidation")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	var registrations atomic.Int32
	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		registrationNumber := registrations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{
			ClientID:              "client-" + fmt.Sprint(registrationNumber),
			ClientSecret:          "secret",
			ClientSecretExpiresAt: 0,
		})
	}))
	t.Cleanup(registrationServer.Close)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	first, err := service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.NoError(t, err)
	service.invalidateMCPAuthClient(t.Context(), projectID, assistantID, registrationServer.URL, first.ClientID)
	second, err := service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.NoError(t, err)

	require.Equal(t, int32(2), registrations.Load())
	require.NotEqual(t, first.ClientID, second.ClientID)
}

func TestGetOrRegisterMCPAuthClientRejectsSoonExpiringRegistration(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_expiry")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	var registrations atomic.Int32
	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		registrationNumber := registrations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{
			ClientID:              "client-" + fmt.Sprint(registrationNumber),
			ClientSecret:          "secret",
			ClientSecretExpiresAt: time.Now().Add(5 * time.Minute).Unix(),
		})
	}))
	t.Cleanup(registrationServer.Close)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	_, err = service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.ErrorContains(t, err, "client secret expires before the authorization flow")
	require.Equal(t, int32(1), registrations.Load())
}

func TestGetOrRegisterMCPAuthClientReportsRegistrationDisabled(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_registration_disabled")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "access_denied",
			"error_description": "this server does not accept dynamic client registration",
		})
	}))
	t.Cleanup(registrationServer.Close)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	_, err = service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.ErrorIs(t, err, errMCPRegistrationDisabled)
}

func TestGetOrRegisterMCPAuthClientKeepsOtherForbiddenRegistrationsGeneric(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_registration_forbidden")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client_metadata"})
	}))
	t.Cleanup(registrationServer.Close)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	_, err = service.getOrRegisterMCPAuthClient(
		t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
	)
	require.Error(t, err)
	require.NotErrorIs(t, err, errMCPRegistrationDisabled)
	require.ErrorContains(t, err, "status=403")
}

func TestGetOrRegisterMCPAuthClientSerializesFirstRegistration(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_concurrent")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	var registrations atomic.Int32
	registrationStarted := make(chan struct{}, 1)
	finishRegistration := make(chan struct{})
	var finishRegistrationOnce sync.Once
	finish := func() { finishRegistrationOnce.Do(func() { close(finishRegistration) }) }
	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		registrations.Add(1)
		registrationStarted <- struct{}{}
		<-finishRegistration
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{
			ClientID:              "concurrent-client",
			ClientSecret:          "concurrent-secret",
			ClientSecretExpiresAt: 0,
		})
	}))
	t.Cleanup(registrationServer.Close)
	t.Cleanup(finish)

	service := newMCPAuthTestService(t, conn)
	redirectURI := "https://gram.example.com/rpc/assistantMcpAuth/" + assistantID.String() + "/oauth/callback"
	results := make(chan mcpAuthClientCredentials, 2)
	errs := make(chan error, 2)
	var completed atomic.Int32
	register := func() {
		result, err := service.getOrRegisterMCPAuthClient(
			t.Context(), projectID, assistantID, registrationServer.URL, registrationServer.URL, redirectURI, mcpAuthCIMDOff,
		)
		results <- result
		errs <- err
		completed.Add(1)
	}

	go register()
	require.Eventually(t, func() bool { return len(registrationStarted) > 0 }, 30*time.Second, 25*time.Millisecond,
		"first dynamic registration did not start")
	<-registrationStarted
	secondStarted := make(chan struct{})
	go func() {
		close(secondStarted)
		register()
	}()
	<-secondStarted
	require.Never(t, func() bool { return registrations.Load() > 1 }, 500*time.Millisecond, 25*time.Millisecond,
		"a second dynamic registration started while the first claim was active")
	finish()
	require.Eventually(t, func() bool { return completed.Load() == 2 }, 30*time.Second, 25*time.Millisecond,
		"both registration callers did not complete")

	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	require.Equal(t, int32(1), registrations.Load())
	first := <-results
	second := <-results
	require.Equal(t, first, second)
}

func TestAssistantDeletionSerializesWithOAuthRegistrationClaim(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_mcp_oauth_client_delete_race")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)

	deleteTx := testenv.BeginTx(t, t.Context(), conn)
	deleteQueries := assistantrepo.New(deleteTx)
	require.NoError(t, deleteQueries.DeleteAssistant(t.Context(), assistantrepo.DeleteAssistantParams{
		AssistantID: assistantID,
		ProjectID:   projectID,
	}))

	type claimResult struct {
		rows int64
		err  error
	}
	claimDone := make(chan claimResult, 1)
	go func() {
		rows, claimErr := assistantrepo.New(conn).ClaimAssistantMCPOAuthClientRegistration(
			t.Context(),
			assistantrepo.ClaimAssistantMCPOAuthClientRegistrationParams{
				ProjectID:         projectID,
				AssistantID:       assistantID,
				OauthServerIssuer: "https://auth.example.com",
				RedirectUri:       "https://gram.example.com/oauth/callback",
				RegistrationOwner: uuid.NullUUID{UUID: uuid.New(), Valid: true},
				ClaimLease: pgtype.Interval{
					Microseconds: time.Minute.Microseconds(),
					Days:         0,
					Months:       0,
					Valid:        true,
				},
				UsableAfter: pgtype.Timestamptz{
					Time:             time.Now().Add(mcpAuthFlowTTL),
					InfinityModifier: pgtype.Finite,
					Valid:            true,
				},
			},
		)
		claimDone <- claimResult{rows: rows, err: claimErr}
	}()

	testenv.WaitForBackendsBlockedBy(t, t.Context(), conn, testenv.BackendPID(deleteTx), 1)
	require.NoError(t, deleteQueries.RetireAssistantMCPOAuthClients(
		t.Context(),
		assistantrepo.RetireAssistantMCPOAuthClientsParams{AssistantID: assistantID, ProjectID: projectID},
	))
	require.NoError(t, deleteTx.Commit(t.Context()))

	result := <-claimDone
	require.NoError(t, result.err)
	require.Zero(t, result.rows)
}

func TestBuildMCPAuthURLNamesTheAdvertisedResource(t *testing.T) {
	t.Parallel()

	withResource, err := buildMCPAuthURL("https://id.example.test/oauth/authorize", "client", "https://app.example.test/callback", "state", "challenge", "https://app.example.test/mcp/server")
	require.NoError(t, err)
	parsed, err := url.Parse(withResource)
	require.NoError(t, err)
	require.Equal(t, "https://app.example.test/mcp/server", parsed.Query().Get("resource"))

	withoutResource, err := buildMCPAuthURL("https://id.example.test/oauth/authorize", "client", "https://app.example.test/callback", "state", "challenge", "")
	require.NoError(t, err)
	parsed, err = url.Parse(withoutResource)
	require.NoError(t, err)
	require.False(t, parsed.Query().Has("resource"))
}
