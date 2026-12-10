package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestAuthorizationCodeGrantRequiresMatchingRegistration(t *testing.T) {
	t.Parallel()
	service, endpoint, _ := newTokenDispatchTestService(t)
	service.userSessionGrantCache = cache.NewTypedObjectCache[UserSessionGrant](service.logger, testenv.NewMemoryCache(), cache.SuffixNone)
	client := &usersessions_repo.UserSessionClient{ID: uuid.New(), ClientID: "test-client"}
	grant := UserSessionGrant{
		Code:                "test-code",
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		UserSessionClientID: uuid.New(),
		ClientID:            client.ClientID,
		RedirectURI:         "https://client.example/callback",
		Subject:             urn.NewUserSubject("test-user"),
	}
	require.NoError(t, service.userSessionGrantCache.Store(t.Context(), grant))
	r := newTokenDispatchRequest(t, url.Values{
		"code":          {grant.Code},
		"redirect_uri":  {grant.RedirectURI},
		"code_verifier": {strings.Repeat("a", 43)},
	})
	w := httptest.NewRecorder()
	require.NoError(t, service.handleTokenAuthorizationCodeGrant(t.Context(), w, r, endpoint, nil, client, service.serverURL.String(), "none", service.logger))
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.JSONEq(t, `{"error":"invalid_grant","error_description":"code was issued to a different client"}`, w.Body.String())
	_, err := service.userSessionGrantCache.Get(t.Context(), grant.CacheKey())
	require.ErrorIs(t, err, redisCache.ErrCacheMiss)
}

// codeRedemption is what a token request redeeming a CIMD client's code as a
// DCR client recorded.
type codeRedemption struct {
	// presentingClientID is the client_id of the DCR client that presented
	// the code.
	presentingClientID string

	// failedFlowKinds counts oauth.flow.failed by registration kind.
	failedFlowKinds map[string]int64

	// rejections are the credential logs of the rejected token request.
	rejections []map[string]any
}

// redeemCIMDClientsCodeAsDCRClient stores a code issued to a CIMD client,
// bound to snapshot, and has a DCR client redeem it on baseURL. The two
// clients' registration kinds differ, so the flow failure's kind shows which
// client it was attributed to.
func redeemCIMDClientsCodeAsDCRClient(t *testing.T, ctx context.Context, service *Service, logs *bytes.Buffer, endpoint *ResolvedMcpEndpoint, baseURL string, snapshot *EndpointRef) codeRedemption {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	service.metrics = mcpmetrics.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), service.logger)
	service.userSessionGrantCache = cache.NewTypedObjectCache[UserSessionGrant](service.logger, testenv.NewMemoryCache(), cache.SuffixNone)
	presenting := &usersessions_repo.UserSessionClient{ID: uuid.New(), ClientID: "client_" + uuid.NewString()}
	grant := UserSessionGrant{
		Code:                "test-code",
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		UserSessionClientID: uuid.New(),
		ClientID:            "https://client.example/oauth/client.json",
		RedirectURI:         "https://client.example/callback",
		Subject:             urn.NewUserSubject("test-user"),
		Endpoint:            snapshot,
	}
	require.NoError(t, service.userSessionGrantCache.Store(t.Context(), grant))
	r := newTokenDispatchRequest(t, url.Values{
		"code":          {grant.Code},
		"redirect_uri":  {grant.RedirectURI},
		"code_verifier": {strings.Repeat("a", 43)},
	})
	w := httptest.NewRecorder()
	require.NoError(t, service.handleTokenAuthorizationCodeGrant(ctx, w, r, endpoint, nil, presenting, baseURL, "none", service.logger))
	require.Equal(t, http.StatusBadRequest, w.Code)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	kinds := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "oauth.flow.failed" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				kind, _ := dp.Attributes.Value(attr.InboundSessionClientRegistrationKindKey)
				kinds[kind.AsString()] += dp.Value
			}
		}
	}

	var rejections []map[string]any
	for _, event := range tokenDispatchLogEvents(t, logs) {
		if event["msg"] == "oauth authorization_code token request rejected" {
			rejections = append(rejections, event)
		}
	}
	return codeRedemption{presentingClientID: presenting.ClientID, failedFlowKinds: kinds, rejections: rejections}
}

// A code presented on an endpoint other than the one it was issued for fails
// the flow of the client it was issued to, since the presenting client is not
// yet known to own it. The credential log still names the presenting client.
func TestAuthorizationCodeGrantEndpointMismatchCountsTheGrantsClient(t *testing.T) {
	t.Parallel()

	service, endpoint, logs := newTokenDispatchTestService(t)
	snapshot := &EndpointRef{McpSlug: "another-server", RouteBase: endpoint.RouteBase}

	got := redeemCIMDClientsCodeAsDCRClient(t, t.Context(), service, logs, endpoint, service.serverURL.String(), snapshot)

	require.Equal(t, map[string]int64{"cimd": 1}, got.failedFlowKinds)
	require.Len(t, got.rejections, 1)
	require.Equal(t, "code_endpoint_mismatch", got.rejections[0][string(attr.OAuthFailureReasonKey)])
	require.Equal(t, got.presentingClientID, got.rejections[0][string(attr.OAuthClientIDKey)])
}

// A code whose private endpoint authority is no longer live is refused
// outright rather than left for a retry, and fails the flow of the client it
// was issued to. That refusal writes no credential log.
func TestAuthorizationCodeGrantRetiredPrivateAuthorityCountsTheGrantsClient(t *testing.T) {
	t.Parallel()

	service, endpoint, logs := newTokenDispatchTestService(t)
	// The cloned database holds no network ingress, so the snapshot's
	// authority has nothing live behind it.
	pool, err := TestInfra.CloneTestDatabase(t, "token_grant_retired_authority")
	require.NoError(t, err)
	service.db = pool
	origin := requestorigin.Origin{Surface: requestorigin.SurfacePrivateNetwork, BaseURL: "https://private.example.ts.net", OrganizationID: endpoint.OrganizationID, NetworkIngressID: uuid.New()}
	snapshot := &EndpointRef{McpSlug: endpoint.Slug, RouteBase: endpoint.RouteBase, BaseURL: origin.BaseURL, Authority: networkingress.Authority{
		Surface: origin.Surface, BaseURL: origin.BaseURL, OrganizationID: origin.OrganizationID, NetworkIngressID: origin.NetworkIngressID, NamespaceKind: networkingress.NamespacePlatform,
	}}

	got := redeemCIMDClientsCodeAsDCRClient(t, requestorigin.WithContext(t.Context(), origin), service, logs, endpoint, origin.BaseURL, snapshot)

	require.Equal(t, map[string]int64{"cimd": 1}, got.failedFlowKinds)
	require.Empty(t, got.rejections)
}

// A code redeemed by a client other than the one it was issued to fails the
// flow of the client it was issued to, so the failure lands under that
// client's registration kind. The credential log still names the presenting
// client.
func TestAuthorizationCodeGrantClientMismatchCountsTheGrantsClient(t *testing.T) {
	t.Parallel()

	service, endpoint, logs := newTokenDispatchTestService(t)

	got := redeemCIMDClientsCodeAsDCRClient(t, t.Context(), service, logs, endpoint, service.serverURL.String(), nil)

	require.Equal(t, map[string]int64{"cimd": 1}, got.failedFlowKinds)
	require.Len(t, got.rejections, 1)
	require.Equal(t, "code_client_mismatch", got.rejections[0][string(attr.OAuthFailureReasonKey)])
	require.Equal(t, got.presentingClientID, got.rejections[0][string(attr.OAuthClientIDKey)])
}

type unavailableSessionAuthorizationDB struct {
	usersessions_repo.DBTX
	t *testing.T
}

func (db unavailableSessionAuthorizationDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	db.t.Helper()
	require.Contains(db.t, query, "-- name: CreateUserSession :one")
	return issuerFailureRow{err: pgx.ErrNoRows}
}

func TestIssueSessionNoRowIsAuthorizationRefusal(t *testing.T) {
	t.Parallel()
	service, endpoint, _ := newTokenDispatchTestService(t)
	service.userSessionSigner = sessiontokens.NewSigner("test-jwt-secret")
	queries := usersessions_repo.New(unavailableSessionAuthorizationDB{t: t})
	client := &usersessions_repo.UserSessionClient{ID: uuid.New(), ClientID: "test-client"}
	expiresAt := time.Now().Add(time.Hour)
	response := httptest.NewRecorder()
	var minted *mintedSession
	var issueErr error
	oops.OAuthErrHandle(service.logger, func(w http.ResponseWriter, r *http.Request) error {
		minted, issueErr = service.issueSession(r.Context(), client, queries, sessionIssuance{
			UserSessionIssuerID:    endpoint.UserSessionIssuerID,
			AuthorizationExpiresAt: &expiresAt,
			Subject:                urn.NewUserSubject("test-user"),
		}, service.logger)
		return issueErr
	}).ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/token", nil))
	require.Nil(t, minted)
	require.ErrorIs(t, issueErr, pgx.ErrNoRows)
	require.Equal(t, http.StatusBadRequest, response.Code)
	var body oautherr.RFC6749Error
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, oautherr.CodeInvalidGrant, body.Code)
	require.Equal(t, "authorization is no longer available; start authorization again", body.Description)
}

func TestWriteRefreshTokenReplayRejectsDifferentCacheKey(t *testing.T) {
	t.Parallel()

	service, endpoint, clientRow, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/test/token", nil)
	err := service.writeRefreshTokenReplay(
		t.Context(),
		nil,
		w,
		r,
		endpoint,
		clientRow,
		"https://gram.example",
		"none",
		"userSessionRefreshReplay:different",
		"",
		replay,
		testenv.NewLogger(t),
	)
	require.ErrorContains(t, err, "refresh token replay response key mismatch")
}

func TestWriteRefreshTokenReplayRejectsExpiredCredentials(t *testing.T) {
	t.Parallel()

	service, endpoint, clientRow, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(-time.Second))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/test/token", nil)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	err := service.writeRefreshTokenReplay(
		t.Context(),
		nil,
		w,
		r,
		endpoint,
		clientRow,
		"https://gram.example",
		"none",
		"userSessionRefreshReplay:expected",
		"",
		replay,
		logger,
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.JSONEq(t, `{"error":"invalid_grant","error_description":"refresh_token has expired"}`, w.Body.String())
	require.Contains(t, logs.String(), `"gram.oauth.failure_reason":"refresh_token_expired"`)
}

func TestWriteRefreshTokenReplayRecomputesRemainingLifetimes(t *testing.T) {
	t.Parallel()

	expiresAt := time.Now().Add(10 * time.Minute)
	service, endpoint, clientRow, replay := newRefreshTokenReplayTestFixture(t, expiresAt)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/test/token", nil)
	err := service.writeRefreshTokenReplay(
		t.Context(), nil, w, r, endpoint, clientRow, "https://gram.example", "none",
		"userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t),
	)
	require.NoError(t, err)

	var response tokenResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.InDelta(t, 600, response.ExpiresIn, 2)
	require.InDelta(t, 600, response.AuthorizationExpiresIn, 2)
}

func TestWriteRefreshTokenReplayFailurePrecedesClientBinding(t *testing.T) {
	t.Parallel()

	service, endpoint, clientRow, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	plaintext, err := service.enc.Decrypt(replay.Ciphertext)
	require.NoError(t, err)
	var payload userSessionRefreshReplayPayload
	require.NoError(t, json.Unmarshal([]byte(plaintext), &payload))
	payload.ClientID = uuid.New()
	payload.ErrorDescription = "refresh_token is unknown or already used"
	payload.FailureReason = "refresh_token_unknown_or_already_used"
	payload.Subject = nil
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	replay.Ciphertext, err = service.enc.Encrypt(encoded)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/test/token", nil)
	err = service.writeRefreshTokenReplay(
		t.Context(), nil, w, r, endpoint, clientRow, "https://gram.example", "none",
		"userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.JSONEq(t, `{"error":"invalid_grant","error_description":"refresh_token is unknown or already used"}`, w.Body.String())
}

func TestStoreRefreshTokenReplayFailureDoesNotOverwriteSuccess(t *testing.T) {
	t.Parallel()

	service, _, clientRow, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	service.userSessionRefreshReplayCache = cache.NewTypedObjectCache[userSessionRefreshReplay](
		testenv.NewLogger(t), cache.NewRedisCacheAdapter(client), cache.SuffixNone,
	)
	require.NoError(t, service.userSessionRefreshReplayCache.Store(t.Context(), replay))

	stored := service.storeRefreshTokenReplayFailure(
		t.Context(), replay.Key, clientRow.ID, nil,
		"refresh_token_unknown_or_already_used",
		"refresh_token is unknown or already used", testenv.NewLogger(t),
	)
	require.False(t, stored)

	got, err := service.userSessionRefreshReplayCache.Get(t.Context(), replay.Key)
	require.NoError(t, err)
	plaintext, err := service.enc.Decrypt(got.Ciphertext)
	require.NoError(t, err)
	var payload userSessionRefreshReplayPayload
	require.NoError(t, json.Unmarshal([]byte(plaintext), &payload))
	require.Empty(t, payload.ErrorDescription)
	require.Equal(t, "refresh-token", payload.Response.RefreshToken)
}

func TestWriteRefreshTokenReplayRecordsServedEvent(t *testing.T) {
	t.Parallel()

	service, endpoint, clientRow, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/test/token", nil)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	err := service.writeRefreshTokenReplay(
		t.Context(),
		nil,
		w,
		r,
		endpoint,
		clientRow,
		"https://gram.example",
		"none",
		"userSessionRefreshReplay:expected",
		"",
		replay,
		logger,
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, logs.String(), `"msg":"oauth refresh_token replay served"`)
}

func newRefreshTokenReplayTestFixture(
	t *testing.T,
	expiresAt time.Time,
) (*Service, *ResolvedMcpEndpoint, *usersessions_repo.UserSessionClient, userSessionRefreshReplay) {
	t.Helper()

	enc, err := encryption.NewWithBytes(make([]byte, 32))
	require.NoError(t, err)
	clientID := uuid.New()
	var clientRow usersessions_repo.UserSessionClient
	clientRow.ID = clientID
	clientRow.ClientID = "client-id"
	endpoint := &ResolvedMcpEndpoint{
		AudienceURN:          "toolset:test",
		CIMDAdmissionModeRaw: pgtype.Text{},
		CustomDomainID:       uuid.NullUUID{},
		IsPublic:             false,
		McpServerID:          uuid.NullUUID{},
		OrganizationID:       "org_test",
		ProjectID:            uuid.New(),
		RouteBase:            mcproute.MCP,
		Slug:                 "test",
		ToolsetID:            uuid.NullUUID{},
		UpstreamResource:     "",
		UserSessionIssuerID:  uuid.New(),
	}
	subject := urn.NewUserSubject("user-id")
	payload := userSessionRefreshReplayPayload{
		AccessExpiresAt:        expiresAt,
		AudienceURN:            endpoint.AudienceURN,
		AuthorizationExpiresAt: expiresAt,
		ClientID:               clientID,
		EndpointIssuer:         "https://gram.example/mcp/test",
		ErrorDescription:       "",
		FailureReason:          "",
		JTI:                    strings.Repeat("a", 43),
		ReplayKey:              "userSessionRefreshReplay:expected",
		Response: tokenResponse{
			AccessToken:            "access-token",
			TokenType:              "Bearer",
			ExpiresIn:              3600,
			RefreshToken:           "refresh-token",
			AuthorizationExpiresIn: 3600,
		},
		Subject: &subject,
	}
	plaintext, err := json.Marshal(payload)
	require.NoError(t, err)
	ciphertext, err := enc.Encrypt(plaintext)
	require.NoError(t, err)

	service := (&Service{aiCatalog: aivendorstest.NewStore()})
	service.enc = enc
	service.metrics = &mcpmetrics.Metrics{}
	service.userSessionSigner = sessiontokens.NewSigner("test-jwt-secret")
	service.replayLiveness = func(context.Context, *ResolvedMcpEndpoint, uuid.UUID, string, string) (string, bool, error) {
		return "", true, nil
	}
	return service, endpoint, &clientRow, userSessionRefreshReplay{
		Key:        payload.ReplayKey,
		Ciphertext: ciphertext,
		ttl:        0,
	}
}

func TestRefreshTokenReplayTTL(t *testing.T) {
	t.Parallel()

	now := time.Now()
	require.Equal(t, time.Hour, refreshTokenReplayTTL(now.Add(time.Hour), now))
	require.Equal(t, refreshTokenReplayGracePeriod, refreshTokenReplayTTL(now.Add(time.Second), now))
	require.Equal(t, refreshTokenReplayGracePeriod, refreshTokenReplayTTL(time.Time{}, now))
}

func TestStoredRefreshTokenReplayOutlivesGracePeriod(t *testing.T) {
	t.Parallel()

	service, _, clientRow, _ := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	service.userSessionRefreshReplayCache = cache.NewTypedObjectCache[userSessionRefreshReplay](
		testenv.NewLogger(t), cache.NewRedisCacheAdapter(client), cache.SuffixNone,
	)

	successKey := "userSessionRefreshReplay:success"
	subject := urn.NewUserSubject("user-id")
	require.NoError(t, service.storeRefreshTokenReplay(t.Context(), successKey, userSessionRefreshReplayPayload{
		AccessExpiresAt:        time.Now().Add(time.Hour),
		AudienceURN:            "toolset:test",
		AuthorizationExpiresAt: time.Now().Add(time.Hour),
		ClientID:               clientRow.ID,
		EndpointIssuer:         "https://gram.example/mcp/test",
		ErrorDescription:       "",
		FailureReason:          "",
		JTI:                    strings.Repeat("a", 43),
		ReplayKey:              "",
		Resource:               "",
		Response: tokenResponse{
			AccessToken:            "access-token",
			TokenType:              "Bearer",
			ExpiresIn:              3600,
			RefreshToken:           "refresh-token",
			AuthorizationExpiresIn: 3600,
		},
		Subject: &subject,
	}))
	failureKey := "userSessionRefreshReplay:failure"
	require.True(t, service.storeRefreshTokenReplayFailure(
		t.Context(), failureKey, clientRow.ID, nil,
		"refresh_token_unknown_or_already_used",
		"refresh_token is unknown or already used", testenv.NewLogger(t),
	))

	// A process that shares the credential presents the old refresh token
	// well after the winner rotated it.
	mr.FastForward(refreshTokenReplayGracePeriod + 10*time.Minute)

	_, err := service.userSessionRefreshReplayCache.Get(t.Context(), successKey)
	require.NoError(t, err, "a successful rotation stays replayable until its access token expires")
	_, err = service.userSessionRefreshReplayCache.Get(t.Context(), failureKey)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "a cached failure expires after the grace period")

	mr.FastForward(time.Hour)
	_, err = service.userSessionRefreshReplayCache.Get(t.Context(), successKey)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "the replay ends when the successor access token expires")
}

func TestRefreshReplayLookupOutage(t *testing.T) {
	t.Parallel()
	service, endpoint, client, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	rec := mcpconnectionattemptstest.New(t)
	endpoint.McpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	service.replayLiveness = func(context.Context, *ResolvedMcpEndpoint, uuid.UUID, string, string) (string, bool, error) {
		return "refresh_token_replay_lookup_failed", false, errors.New("database unavailable")
	}
	tracker := rec.Recorder.Track(connectionScope(endpoint, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
	w := httptest.NewRecorder()
	err := service.writeRefreshTokenReplay(t.Context(), tracker, w, httptest.NewRequest(http.MethodPost, "/token", nil), endpoint, client, "https://example.com", "none", "userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t))
	tracker.Finish(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "temporarily_unavailable")
	require.NotContains(t, w.Body.String(), "invalid_grant")
	rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInternalError)
	require.Len(t, rec.Rows(), 1)
}

// closedPool fails every query with a store error, without a database.
func closedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://127.0.0.1:1/none")
	require.NoError(t, err)
	pool.Close()
	return pool
}

func TestRefreshReplayResignLookupOutage(t *testing.T) {
	t.Parallel()
	service, endpoint, client, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	service.db = closedPool(t)
	rec := mcpconnectionattemptstest.New(t)
	endpoint.McpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	tracker := rec.Recorder.Track(connectionScope(endpoint, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
	w := httptest.NewRecorder()
	err := service.writeRefreshTokenReplay(t.Context(), tracker, w, httptest.NewRequest(http.MethodPost, "/token", nil), endpoint, client, "https://example.com", "none", "userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t))
	tracker.Finish(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "temporarily_unavailable")
	row := rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInternalError)
	require.Equal(t, refreshReplayLookupFailed, row.SubReason)
	require.Len(t, rec.Rows(), 1)
}

func TestRefreshReplayResignLookupClientDisconnectRecordsNothing(t *testing.T) {
	t.Parallel()
	service, endpoint, client, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	service.db = closedPool(t)
	rec := mcpconnectionattemptstest.New(t)
	endpoint.McpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	tracker := rec.Recorder.Track(connectionScope(endpoint, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	err := service.writeRefreshTokenReplay(ctx, tracker, w, httptest.NewRequest(http.MethodPost, "/token", nil), endpoint, client, "https://example.com", "none", "userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t))
	tracker.Finish(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	rec.RequireNothing()
}

func TestRefreshReplayLookupClientDisconnectRecordsNothing(t *testing.T) {
	t.Parallel()
	service, endpoint, client, replay := newRefreshTokenReplayTestFixture(t, time.Now().Add(time.Hour))
	rec := mcpconnectionattemptstest.New(t)
	endpoint.McpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	service.replayLiveness = func(context.Context, *ResolvedMcpEndpoint, uuid.UUID, string, string) (string, bool, error) {
		return "refresh_token_replay_lookup_failed", false, context.Canceled
	}
	tracker := rec.Recorder.Track(connectionScope(endpoint, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	err := service.writeRefreshTokenReplay(ctx, tracker, w, httptest.NewRequest(http.MethodPost, "/token", nil), endpoint, client, "https://example.com", "none", "userSessionRefreshReplay:expected", "", replay, testenv.NewLogger(t))
	tracker.Finish(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	rec.RequireNothing()
}
