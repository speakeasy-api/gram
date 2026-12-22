package remotesessions_test

import (
	"context"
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
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	issuersgen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// Rebuild the service with the same database and no process-local preparation
// state. Claims/results must survive losing the original service instance.
func restartPreparationService(t *testing.T, ti *testInstance) *remotesessions.Service {
	t.Helper()
	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t)
	meter := testenv.NewMeterProvider(t)
	policy, err := guardian.NewUnsafePolicy(tracer, []string{})
	require.NoError(t, err)
	origin, err := url.Parse(testServerURL)
	require.NoError(t, err)
	enc := testenv.NewEncryptionClient(t)
	return remotesessions.NewService(logger, tracer, meter, ti.conn, ti.sessionManager, authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()), enc, clientsecretstest.New(t, ti.conn, enc), ti.envEntries, policy, nil, audit.NewLogger(), origin, remotesessions.NewIdentityCommitter(logger, ti.conn, enc, clientsecretstest.New(t, ti.conn, enc), audit.NewLogger(), origin, policy, nil, nil), newRefreshService(t, logger, meter, ti.conn, enc, policy, nil, ti.redisCache), ti.features, nil)
}
func preparationDCRFixture(t *testing.T, endpoint string) (context.Context, *testInstance, remotesessions.PreparationInput, uuid.UUID) {
	t.Helper()
	ctx, ti, in := preparationFixture(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	err := testrepo.New(ti.conn).SetPreparationFixtureDCREndpoint(ctx, testrepo.SetPreparationFixtureDCREndpointParams{Endpoint: conv.ToPGText(endpoint), ID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	// The existing interactive attachment and credentials are deliberately distinct.
	interactive := in.ClientID
	err = testrepo.New(ti.conn).SetPreparationFixtureInteractiveClient(ctx, testrepo.SetPreparationFixtureInteractiveClientParams{ID: interactive, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	in.ClientID = uuid.Nil
	in.Mechanism = "dcr"
	in.TokenEndpointAuthMethod = "client_secret_basic"
	in.Scopes = []string{"read", "write"}
	return ctx, ti, in, interactive
}
func assertPreparationInteractiveUntouched(t *testing.T, ctx context.Context, ti *testInstance, id, user uuid.UUID) {
	t.Helper()
	auth, _ := contextvalues.GetAuthContext(ctx)
	record, err := testrepo.New(ti.conn).GetPreparationFixtureInteractiveClient(ctx, testrepo.GetPreparationFixtureInteractiveClientParams{ID: id, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	external := record.ClientID
	secret := record.ClientSecretEncrypted.String
	grants := record.GrantTypes
	scopes := record.Scope
	require.Equal(t, "downstream-client", external)
	require.Equal(t, "interactive-ciphertext", secret)
	require.Equal(t, []string{"authorization_code", "refresh_token"}, grants)
	require.Equal(t, []string{"openid"}, scopes)
}
func TestPreparationDCRIntegration_TimeoutRestartDoesNotReplay(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	// An unread HTTP/1 request body can delay server-side disconnect detection.
	// Explicit release keeps fixture shutdown independent of that behavior.
	release := make(chan struct{})
	defer close(release)
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, interactive := preparationDCRFixture(t, server.URL)
	timed, cancel := context.WithCancel(ctx)
	defer cancel()
	// Cancel only after the registration POST reaches HTTP, not while database
	// claim/setup work is still running on a busy test host.
	go func() {
		select {
		case <-entered:
			cancel()
		case <-timed.Done():
		}
	}()
	result, err := ti.service.PrepareIdentityChaining(timed, in)
	require.NoError(t, err)
	require.Equal(t, "indeterminate", result.State)
	require.Equal(t, int32(1), posts.Load())
	require.NotEqual(t, uuid.Nil, result.BindingID)
	restarted := restartPreparationService(t, ti)
	status, err := restarted.ReadIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "indeterminate", status.State)
	require.Equal(t, result.BindingID, status.BindingID)
	for range 3 {
		retry, err := restarted.PrepareIdentityChaining(ctx, in)
		require.NoError(t, err)
		require.Equal(t, "indeterminate", retry.State)
		require.Equal(t, result.Generation, retry.Generation)
	}
	require.Equal(t, int32(1), posts.Load())
	assertPreparationInteractiveUntouched(t, ctx, ti, interactive, in.UserSessionIssuerID)
	auth, _ := contextvalues.GetAuthContext(ctx)
	count, err := testrepo.New(ti.conn).CountPreparationFixtureIssuerClients(ctx, testrepo.CountPreparationFixtureIssuerClientsParams{ProjectID: conv.ToNullUUID(*auth.ProjectID), IssuerID: in.RemoteSessionIssuerID})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	// Simulate a process dying after the claim commit but before result commit.
	err = testrepo.New(ti.conn).AgePreparationFixtureClaim(ctx, testrepo.AgePreparationFixtureClaimParams{ID: result.BindingID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	afterCrash, err := restartPreparationService(t, ti).PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "indeterminate", afterCrash.State)
	require.Equal(t, int32(1), posts.Load())
}
func TestPreparationDCRIntegration_GrantsOmittedRecordsCallbackOrigin(t *testing.T) {
	t.Parallel()
	const registrationOrigin = "https://registration.example.test"
	var redirectURIs atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		redirectURIs.Store(request.RedirectURIs)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"client_id":"omitted-grants-client","client_secret":"omitted-grants-secret","client_secret_expires_at":0,"redirect_uris":["%s/mcp/remote_login_callback"]}`, registrationOrigin)
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, _ := preparationDCRFixture(t, server.URL)
	outbound, err := url.Parse(testServerURL)
	require.NoError(t, err)
	registration, err := url.Parse(registrationOrigin)
	require.NoError(t, err)
	service := restartPreparationService(t, ti)
	service.SetCallbackOrigins(remotesessions.CallbackOrigins{Outbound: outbound, Registration: registration})

	result, err := service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, remotesessions.PreparationStateUnknownGrants, result.State)
	require.Nil(t, result.GrantTypes)
	require.Contains(t, result.Remediation, "JWT-bearer")
	require.Contains(t, result.Remediation, "confirm its grants")
	require.Equal(t, []string{registrationOrigin + "/mcp/remote_login_callback"}, redirectURIs.Load())

	auth, _ := contextvalues.GetAuthContext(ctx)
	client, err := repo.New(ti.conn).GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{ID: result.ClientID, ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, conv.ToPGText(registrationOrigin), client.RemoteSessionClient.CallbackBaseUrl)
	require.Nil(t, client.RemoteSessionClient.GrantTypes)
}

func TestPreparationDCRIntegration_EffectiveGrantsAndNarrowedScopePersist(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, grants, state string }{
		{"confirmed", `["urn:ietf:params:oauth:grant-type:jwt-bearer"]`, "ready"},
		{"unconfirmed", `null`, "unknown_grants"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				var request map[string]json.RawMessage
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				assert.JSONEq(t, `["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:jwt-bearer"]`, string(request["grant_types"]))
				assert.JSONEq(t, `["`+testServerURL+`/mcp/remote_login_callback"]`, string(request["redirect_uris"]))
				assert.JSONEq(t, `"client_secret_basic"`, string(request["token_endpoint_auth_method"]))
				assert.NotContains(t, request, "client_secret")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"client_id":"chaining-client","client_secret":"downstream-secret","token_endpoint_auth_method":"client_secret_basic","scope":"read","grant_types":` + tc.grants + `}`))
			}))
			t.Cleanup(server.Close)
			ctx, ti, in, interactive := preparationDCRFixture(t, server.URL)
			seedRemoteMCPServerForIssuer(t, ctx, ti, in.UserSessionIssuerID, "dcr-ema", in.Resource)
			beforeAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionClientCreate)
			require.NoError(t, err)
			result, err := ti.service.PrepareIdentityChaining(ctx, in)
			require.NoError(t, err)
			require.Equal(t, tc.state, result.State)
			require.Equal(t, "provider_returned", result.GrantSource)
			require.NotEqual(t, interactive, result.ClientID)
			require.NotEqual(t, uuid.Nil, result.ClientID)
			require.Equal(t, "chaining-client", result.ExternalClientID)
			require.Equal(t, []string{"read"}, result.Scopes)
			if tc.state == "ready" {
				require.Equal(t, []string{oauthwire.GrantTypeJWTBearer}, result.GrantTypes)
			} else {
				require.Nil(t, result.GrantTypes)
			}
			wire, err := json.Marshal(result) //nolint:musttag // Verify the internal diagnostic cannot serialize credentials.
			require.NoError(t, err)
			require.NotContains(t, string(wire), "downstream-secret")
			auth, _ := contextvalues.GetAuthContext(ctx)
			record, err := testrepo.New(ti.conn).GetPreparationFixtureRegistration(ctx, testrepo.GetPreparationFixtureRegistrationParams{ID: result.BindingID, ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID})
			require.NoError(t, err)
			selected := record.RemoteSessionClientID.UUID
			scopes := record.RequestedScopes
			grants := record.GrantTypes
			ciphertext := clientRow(t, ti.conn, selected).ClientSecretOrgEncrypted.String
			require.Equal(t, result.ClientID, selected)
			require.Equal(t, result.Scopes, scopes)
			require.Equal(t, result.GrantTypes, grants)
			require.NotEmpty(t, ciphertext)
			require.NotEqual(t, "downstream-secret", ciphertext)
			if tc.state == "ready" {
				id := assertPreparationTypedClient(t, ctx, ti, result.ClientID, in.Resource)
				// Emulate a ready binding written before normal typed publication.
				err = repo.New(ti.conn).DeletePreparationTypedClientFixture(ctx, repo.DeletePreparationTypedClientFixtureParams{OrganizationID: auth.ActiveOrganizationID, ClientID: id, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
				require.NoError(t, err)
				//nolint:glint // notestingrawsql: inject or remove a test-only constraint failure in an isolated database; SQLc cannot model DDL.
				_, err = ti.conn.Exec(ctx, `ALTER TABLE mcp_auth_clients ADD CONSTRAINT reject_test_ema_retry CHECK (client_type <> 'ema')`)
				require.NoError(t, err)
				_, err = ti.service.PrepareIdentityChaining(ctx, in)
				require.Error(t, err, "already-ready DCR retries must propagate typed publication errors")
				//nolint:glint // notestingrawsql: inject or remove a test-only constraint failure in an isolated database; SQLc cannot model DDL.
				_, err = ti.conn.Exec(ctx, `ALTER TABLE mcp_auth_clients DROP CONSTRAINT reject_test_ema_retry`)
				require.NoError(t, err)
			}
			restarted := restartPreparationService(t, ti)
			for range 2 {
				again, err := restarted.PrepareIdentityChaining(ctx, in)
				require.NoError(t, err)
				require.Equal(t, result, again)
				if tc.state == "ready" {
					assertPreparationTypedClient(t, ctx, ti, result.ClientID, in.Resource)
				}
			}
			require.Equal(t, int32(1), posts.Load())
			afterAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionClientCreate)
			require.NoError(t, err)
			require.Equal(t, beforeAudit+1, afterAudit, "one durable DCR registration emits one create audit, including after idempotent retries")
			requireLatestClientCreateSnapshot(t, ctx, ti, result.ClientID.String())
			assertPreparationInteractiveUntouched(t, ctx, ti, interactive, in.UserSessionIssuerID)
		})
	}
}

func TestPreparationDCRIntegration_LifecycleRequiresExplicitUnlink(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"client update", "client delete", "issuer update"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, ti, in := preparationFixture(t)
			result, err := ti.service.PrepareIdentityChaining(ctx, in)
			require.NoError(t, err)
			require.Equal(t, "unknown_grants", result.State)
			mutate := func() error {
				var err error
				switch kind {
				case "client update":
					_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: in.ClientID.String(), Audience: conv.PtrEmpty("https://changed.example.com/")})
				case "client delete":
					err = ti.service.DeleteRemoteSessionClient(ctx, &clientsgen.DeleteRemoteSessionClientPayload{ID: in.ClientID.String()})
				default:
					_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &issuersgen.UpdateRemoteSessionIssuerPayload{ID: in.RemoteSessionIssuerID.String(), Issuer: conv.PtrEmpty("https://changed.example.com")})
				}
				if err != nil {
					return fmt.Errorf("mutate preparation fixture: %w", err)
				}
				return nil
			}
			requireOopsCode(t, mutate(), oops.CodeConflict)
			in.ExpectedGeneration = result.Generation
			unlinked, err := ti.service.UnlinkIdentityChaining(ctx, in)
			require.NoError(t, err)
			require.Equal(t, result.Generation+1, unlinked.Generation)
			require.NoError(t, mutate())
		})
	}
}

func TestPreparationDCRIntegration_UnlinkedTombstoneCleanupOnIssuerDelete(t *testing.T) {
	t.Parallel()
	ctx, ti, in := preparationFixture(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	result, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	in.ExpectedGeneration = result.Generation
	_, err = ti.service.UnlinkIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.NoError(t, ti.service.DeleteRemoteSessionClient(ctx, &clientsgen.DeleteRemoteSessionClientPayload{ID: in.ClientID.String()}))
	require.NoError(t, ti.service.DeleteRemoteSessionIssuer(ctx, &issuersgen.DeleteRemoteSessionIssuerPayload{ID: in.RemoteSessionIssuerID.String()}))
	count, err := testrepo.New(ti.conn).CountPreparationFixtureBindingByID(ctx, testrepo.CountPreparationFixtureBindingByIDParams{ID: result.BindingID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	require.Zero(t, count)
}
func TestPreparationDCRIntegration_StaleRebindIdentityAndConfirmationRetry(t *testing.T) {
	t.Parallel()
	ctx, ti, in := preparationFixture(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	err := testrepo.New(ti.conn).SetPreparationFixtureTestClientSecret(ctx, testrepo.SetPreparationFixtureTestClientSecretParams{ID: in.ClientID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	in.ConfirmGrants = []string{oauthwire.GrantTypeJWTBearer, "refresh_token"}
	first, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "ready", first.State)
	in.ConfirmGrants = []string{"refresh_token", oauthwire.GrantTypeJWTBearer, oauthwire.GrantTypeJWTBearer}
	repeated, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, first, repeated, "repeating equivalent administrator confirmation must not need or bump generation")
	replacement := seedProjectRemoteClientNoOrg(t, ctx, ti.conn, *auth.ProjectID, in.RemoteSessionIssuerID, "replacement-client")
	in.ClientID = replacement
	in.ConfirmGrants = nil
	in.ExpectedGeneration = 0
	stale, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "configuration_required", stale.State)
	require.Equal(t, uuid.Nil, stale.ClientID)
	require.NotEqual(t, "replacement-client", stale.ExternalClientID)
	require.Empty(t, stale.ExternalClientID, "a stale rebind must not pair old row identity with new external identity")
}

func TestPreparationDCRIntegration_CompletionRevalidatesReadiness(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, want string }{
		{"expired response", "manual_setup_required"},
		{"expires during lock wait", "manual_setup_required"},
		{"authentication method removed", "manual_setup_required"},
		{"discovery failed", "transient_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			var expires atomic.Int64
			requested, respond, responded := make(chan struct{}), make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				close(requested)
				<-respond
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"client_id": "recorded-resource-client", "client_secret": "recorded-resource-secret",
					"token_endpoint_auth_method": "client_secret_basic", "grant_types": []string{oauthwire.GrantTypeJWTBearer},
					"client_secret_expires_at": expires.Load(),
				})
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				close(responded)
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() {
				select {
				case <-respond:
				default:
					close(respond)
				}
			})
			ctx, ti, in, interactive := preparationDCRFixture(t, server.URL)
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			type outcome struct {
				result *remotesessions.PreparationResult
				err    error
			}
			completed := make(chan outcome, 1)
			go func() { result, err := ti.service.PrepareIdentityChaining(ctx, in); completed <- outcome{result, err} }()
			select {
			case <-requested:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			auth, _ := contextvalues.GetAuthContext(ctx)
			tx := testenv.BeginTx(t, ctx, ti.conn)
			defer func() { _ = tx.Rollback(context.Background()) }()
			// Hold the row required by completion, after the durable claim and POST.
			_, err := testrepo.New(tx).LockPreparationFixtureIssuer(ctx, testrepo.LockPreparationFixtureIssuerParams{ID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
			require.NoError(t, err)
			switch tc.name {
			case "expired response":
				expires.Store(time.Now().Add(-time.Minute).Unix())
			case "expires during lock wait":
				expires.Store(time.Now().Add(2 * time.Second).Unix())
			case "authentication method removed":
				err = testrepo.New(tx).SetPreparationFixtureIssuerPostAuth(ctx, testrepo.SetPreparationFixtureIssuerPostAuthParams{ID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
			case "discovery failed":
				err = testrepo.New(tx).FailPreparationFixtureIssuerMetadata(ctx, testrepo.FailPreparationFixtureIssuerMetadataParams{ID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
			}
			require.NoError(t, err)
			close(respond)
			select {
			case <-responded:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.name == "expires during lock wait" {
				require.Eventually(t, func() bool { return time.Now().After(time.Unix(expires.Load(), 0)) }, 5*time.Second, 10*time.Millisecond)
			}
			require.NoError(t, tx.Commit(ctx))
			var out outcome
			select {
			case out = <-completed:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.NoError(t, out.err)
			require.Equal(t, tc.want, out.result.State)
			require.Equal(t, "provider_returned", out.result.GrantSource)
			require.NotEqual(t, uuid.Nil, out.result.ClientID)
			require.Equal(t, "recorded-resource-client", out.result.ExternalClientID)
			require.Equal(t, []string{oauthwire.GrantTypeJWTBearer}, out.result.GrantTypes)
			restarted := restartPreparationService(t, ti)
			read, err := restarted.ReadIdentityChaining(ctx, in)
			require.NoError(t, err)
			require.Equal(t, tc.want, read.State)
			require.Equal(t, out.result.ClientID, read.ClientID)
			retry, err := restarted.PrepareIdentityChaining(ctx, in)
			require.NoError(t, err)
			require.Equal(t, tc.want, retry.State)
			require.Equal(t, out.result.ClientID, retry.ClientID)
			if tc.name == "discovery failed" {
				seedRemoteMCPServerForIssuer(t, ctx, ti, in.UserSessionIssuerID, "dcr-recovered-ema", in.Resource)
				err = repo.New(ti.conn).ClearPreparationIssuerMetadataErrorFixture(ctx, repo.ClearPreparationIssuerMetadataErrorFixtureParams{IssuerID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
				require.NoError(t, err)
				recovered, err := restarted.PrepareIdentityChaining(ctx, in)
				require.NoError(t, err)
				require.Equal(t, "ready", recovered.State)
				require.Equal(t, out.result.Generation, recovered.Generation, "readiness recovery retains the binding incarnation")
				assertPreparationTypedClient(t, ctx, ti, recovered.ClientID, in.Resource)
				var persisted string
				fixture1, fixtureErr := repo.New(ti.conn).GetPreparationBindingStateFixture(ctx, repo.GetPreparationBindingStateFixtureParams{BindingID: recovered.BindingID, ProjectID: *auth.ProjectID})
				require.NoError(t, fixtureErr)
				persisted = fixture1.String
				require.Equal(t, "ready", persisted)
			}
			require.Equal(t, int32(1), posts.Load(), "recorded registrations must never be replayed")
			assertPreparationInteractiveUntouched(t, ctx, ti, interactive, in.UserSessionIssuerID)
		})
	}
}

func TestPreparationDCRIntegration_ExplicitRetryAfterRejection(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if posts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"retry-client","client_secret":"retry-secret","token_endpoint_auth_method":"client_secret_basic","grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]}`))
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, _ := preparationDCRFixture(t, server.URL)
	rejected, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "provider_rejection", rejected.State)
	unchanged, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, rejected.Generation, unchanged.Generation)
	require.EqualValues(t, 1, posts.Load())
	in.ExpectedGeneration = rejected.Generation
	ready, err := restartPreparationService(t, ti).PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "ready", ready.State)
	require.Greater(t, ready.Generation, rejected.Generation)
	require.EqualValues(t, 2, posts.Load())
}

func TestPreparationDCRIntegration_CIMDProvenanceRequiresGeneration(t *testing.T) {
	t.Parallel()
	ctx, ti, in := preparationFixture(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	err := testrepo.New(ti.conn).EnablePreparationFixtureCIMD(ctx, testrepo.EnablePreparationFixtureCIMDParams{ID: in.RemoteSessionIssuerID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	err = testrepo.New(ti.conn).SetPreparationFixtureCIMDURI(ctx, testrepo.SetPreparationFixtureCIMDURIParams{ID: in.ClientID, ProjectID: conv.ToNullUUID(*auth.ProjectID)})
	require.NoError(t, err)
	preparationConfidentialClient(t, ctx, ti, in.RemoteSessionIssuerID, in.ClientID)
	// A legacy CIMD publication already serves both interactive grants.
	in.ConfirmGrants = []string{oauthwire.GrantTypeAuthorizationCode, oauthwire.GrantTypeRefreshToken, oauthwire.GrantTypeJWTBearer}
	manual, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "ready", manual.State)
	in.ConfirmGrants = nil
	in.Mechanism = "cimd"
	stale, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "configuration_required", stale.State)
	require.Equal(t, manual.Generation, stale.Generation)
	require.Equal(t, "administrator_declared", stale.GrantSource)
	in.ExpectedGeneration = manual.Generation
	published, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "published_acceptance_unverified", published.State)
	require.Greater(t, published.Generation, manual.Generation)
	require.Equal(t, "cimd_published", published.GrantSource)
}

func TestPreparationDCRIntegration_UnlinkWaitsForDurableSubmission(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"serialized-client","client_secret":"serialized-secret","token_endpoint_auth_method":"client_secret_basic","grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]}`))
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, _ := preparationDCRFixture(t, server.URL)
	type outcome struct {
		result *remotesessions.PreparationResult
		err    error
	}
	finished := make(chan outcome, 1)
	go func() { r, err := ti.service.PrepareIdentityChaining(ctx, in); finished <- outcome{r, err} }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("registration did not start")
	}
	auth, _ := contextvalues.GetAuthContext(ctx)
	claim, err := repo.New(ti.conn).GetEMABinding(ctx, repo.GetEMABindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, UserSessionIssuerID: in.UserSessionIssuerID, RemoteSessionIssuerID: in.RemoteSessionIssuerID, Resource: in.Resource})
	require.NoError(t, err)
	require.Equal(t, "in_progress", claim.State.String)
	// The competing service must reach the registration lock while the provider write is in flight.
	contender := *ti
	contender.conn = testenv.NewLockTimeoutPool(t, ti.conn, 50*time.Millisecond)
	_, err = restartPreparationService(t, &contender).UnlinkIdentityChaining(ctx, in)
	testenv.RequireLockNotAvailable(t, err)
	releaseOnce.Do(func() { close(release) })
	completed := <-finished
	require.NoError(t, completed.err)
	require.Equal(t, claim.Generation+1, completed.result.Generation, "confirmed credentials advance the claimed incarnation")
	require.Equal(t, "ready", completed.result.State)
	require.NotEqual(t, uuid.Nil, completed.result.ClientID)
	in.ExpectedGeneration = completed.result.Generation
	unlinked, err := ti.service.UnlinkIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "unlinked", unlinked.State)
	require.Equal(t, completed.result.Generation+1, unlinked.Generation)
	// The successful registration remains available for explicit reconciliation.
	count, err := testrepo.New(ti.conn).CountPreparationFixtureIssuerClients(ctx, testrepo.CountPreparationFixtureIssuerClientsParams{ProjectID: conv.ToNullUUID(*auth.ProjectID), IssuerID: in.RemoteSessionIssuerID})
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
}

func TestPreparationDCRIntegration_TypedCatalogFailureRollsBack(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"rollback-client","client_secret":"downstream-secret","token_endpoint_auth_method":"client_secret_basic","scope":"read","grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]}`))
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, _ := preparationDCRFixture(t, server.URL)
	seedRemoteMCPServerForIssuer(t, ctx, ti, in.UserSessionIssuerID, "dcr-rollback-ema", in.Resource)
	auth, _ := contextvalues.GetAuthContext(ctx)
	//nolint:glint // notestingrawsql: inject or remove a test-only constraint failure in an isolated database; SQLc cannot model DDL.
	_, err := ti.conn.Exec(ctx, `ALTER TABLE mcp_auth_clients ADD CONSTRAINT reject_test_ema CHECK (client_type <> 'ema')`)
	require.NoError(t, err)
	result, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.Error(t, err, "typed publication failure cannot be swallowed by DCR recovery")
	require.NotNil(t, result)
	require.Equal(t, "indeterminate", result.State)
	var state string
	var client uuid.NullUUID
	fixture2, fixtureErr := repo.New(ti.conn).GetPreparationBindingCompletionFixture(ctx, repo.GetPreparationBindingCompletionFixtureParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, UserIssuerID: in.UserSessionIssuerID})
	require.NoError(t, fixtureErr)
	state, client = fixture2.State.String, fixture2.RemoteSessionClientID
	require.Equal(t, "indeterminate", state, "the durable claim survives but ready completion rolls back")
	require.False(t, client.Valid)
	var clients int
	fixture3, fixtureErr := repo.New(ti.conn).CountPreparationRollbackClientsFixture(ctx, conv.ToNullUUID(*auth.ProjectID))
	require.NoError(t, fixtureErr)
	clients = int(fixture3)
	require.Zero(t, clients, "DCR credentials and typed publication are atomic")
	_, err = ti.service.PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, int32(1), posts.Load(), "an externally completed registration must never be replayed")
}

func TestPreparationDCRIntegration_KeyOutageClaimsNothing(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, interactive := preparationDCRFixture(t, server.URL)

	// The organization's key cannot seal a returned secret right now.
	suspendOrganizationKey(t, ctx, ti.conn, activeOrganizationID(t, ctx), orgencryption.UseCaseOAuthClientSecrets)
	service := restartPreparationService(t, ti)

	_, err := service.PrepareIdentityChaining(ctx, in)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
	require.Zero(t, posts.Load(), "nothing is registered when the secret could not be stored")

	status, err := service.ReadIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.NotEqual(t, "indeterminate", status.State, "a key outage leaves no claim behind, so a retry can register")
	require.NotEqual(t, "in_progress", status.State)
	assertPreparationInteractiveUntouched(t, ctx, ti, interactive, in.UserSessionIssuerID)
}

func TestPreparationDCRIntegration_HeaderFailureAllowsRetry(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"retry-client","client_secret":"retry-secret","token_endpoint_auth_method":"client_secret_basic","grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]}`))
	}))
	t.Cleanup(server.Close)
	ctx, ti, in, _ := preparationDCRFixture(t, server.URL)
	q := repo.New(ti.conn)
	require.NoError(t, q.InsertIssuerHeader(ctx, repo.InsertIssuerHeaderParams{
		RemoteSessionIssuerID: in.RemoteSessionIssuerID, IssuerUrl: "https://idp.example.com",
		Name: "X-Test", ValueOrgEncrypted: "invalid-ciphertext",
	}))
	_, err := ti.service.PrepareIdentityChaining(ctx, in)
	require.Error(t, err)
	require.Zero(t, posts.Load())
	require.NoError(t, q.DeleteIssuerHeaders(ctx, in.RemoteSessionIssuerID))
	ready, err := restartPreparationService(t, ti).PrepareIdentityChaining(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "ready", ready.State)
	require.EqualValues(t, 1, posts.Load())
}
