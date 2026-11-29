package mcp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// The dcr.registrations instrument and its attribute values are a wire
// contract: dashboards and monitors are written against these literals.
const instrumentDCRRegistrations = "dcr.registrations"

const registerUserAgent = "observability-test/1.0"

// observedRegisterService is a service whose metrics and logs a test reads.
type observedRegisterService struct {
	ti     *testInstance
	reader *sdkmetric.ManualReader
	logs   *syncBuffer
}

func newObservedRegisterService(t *testing.T, identityResolver mcp.IdentityResolver) (context.Context, observedRegisterService) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}))
	ctx, ti := newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, logger, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), identityResolver, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, nil)
	return ctx, observedRegisterService{ti: ti, reader: reader, logs: logs}
}

// registerAt posts body to the per-endpoint registration route of slug.
func (o observedRegisterService) registerAt(t *testing.T, ctx context.Context, slug, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()

	router := goahttp.NewMuxer()
	mcp.Attach(router, o.ti.service.Service, nil)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+slug+"/register", body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", registerUserAgent)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// registerShared posts body to the shared authorization server of issuerID.
func (o observedRegisterService) registerShared(t *testing.T, ctx context.Context, issuerID, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/oauth/usi/"+issuerID+"/register", body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", registerUserAgent)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("issuerID", issuerID)
	w := httptest.NewRecorder()
	require.NoError(t, o.ti.service.HandleSharedRegister(w, req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, routeCtx))))
	return w
}

func registrationPoint(outcome, reason, scope, authMethod string) attribute.Set {
	attrs := []attribute.KeyValue{
		attribute.String("gram.dcr.registration_outcome", outcome),
		attribute.String("gram.user_session_issuer.attachment_scope", scope),
	}
	if reason != "" {
		attrs = append(attrs, attribute.String("gram.dcr.registration_reason", reason))
	}
	if authMethod != "" {
		attrs = append(attrs, attribute.String("gram.oauth.registered_auth_method", authMethod))
	}
	return attribute.NewSet(attrs...)
}

// requireOneLog returns the single record logged with msg, and requires that
// it names the issuer and organization exactly once each.
func requireOneLog(t *testing.T, logs *syncBuffer, msg string) map[string]any {
	t.Helper()

	records := logRecords(t, logs, msg)
	require.Len(t, records, 1, logs.String())
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, `"msg":"`+msg+`"`) {
			require.Equal(t, 1, strings.Count(line, `"gram.user_session_issuer.id"`), line)
			require.Equal(t, 1, strings.Count(line, `"gram.org.id"`), line)
		}
	}
	return records[0]
}

const validRegistrationBody = `{"client_name":"observed client","redirect_uris":["http://localhost:3000/callback"],"token_endpoint_auth_method":"none"}`

func TestRegister_CountsAndLogsARegistration(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("registered", "", "project", "none"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

	record := requireOneLog(t, o.logs, "user session client registered")
	require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
	require.Equal(t, issuer.OrganizationID.String, record["gram.org.id"])
	require.Equal(t, "project", record["gram.user_session_issuer.attachment_scope"])
	require.Equal(t, "registered", record["gram.dcr.registration_outcome"])
	// The INC-531 log monitor matches on these.
	require.Equal(t, "observed client", record["gram.oauth.client_name"])
	require.NotEmpty(t, record["gram.oauth.client_id"])
	require.Equal(t, registerUserAgent, record["http.request.header.user_agent"])
}

// A malformed request is counted and logged, but proves no client, so it
// writes no connection attempt row: only the refusal count.
func TestRegister_CountsMalformedRequestsWithoutARow(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		contentType string
		body        string
		reason      string
	}{
		"wrong content type": {contentType: "text/plain", body: validRegistrationBody, reason: "content_type"},
		"oversized body":     {contentType: "application/json", body: `{"client_name":"` + strings.Repeat("a", 64*1024) + `"}`, reason: "body_too_large"},
		"invalid json":       {contentType: "application/json", body: "not json", reason: "invalid_json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			rec := recordConnections(t, o.ti)
			toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

			w := o.registerAt(t, ctx, toolset.McpSlug.String, tc.contentType, strings.NewReader(tc.body))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

			rec.RequireNothing()
			require.Equal(t, map[attribute.Set]int64{
				registrationPoint("malformed", tc.reason, "project", ""): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
			refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
			require.Equal(t, int64(1), refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)

			record := requireOneLog(t, o.logs, "DCR registration rejected")
			require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
			require.Equal(t, issuer.OrganizationID.String, record["gram.org.id"])
			require.Equal(t, "project", record["gram.user_session_issuer.attachment_scope"])
			require.Equal(t, "malformed", record["gram.dcr.registration_outcome"])
			require.Equal(t, tc.reason, record["gram.dcr.registration_reason"])
			require.Equal(t, registerUserAgent, record["http.request.header.user_agent"])
		})
	}
}

func TestRegister_CountsAndLogsInvalidMetadata(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(`{"client_name":"no redirects","redirect_uris":[]}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("invalid", "invalid_redirect_uri", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

	record := requireOneLog(t, o.logs, "DCR registration rejected")
	require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
	require.Equal(t, "invalid", record["gram.dcr.registration_outcome"])
	require.Equal(t, "invalid_redirect_uri", record["gram.dcr.registration_reason"])
	require.Equal(t, "no redirects", record["gram.oauth.client_name"])
}

// hookedBody serves a request body and runs onRead on its first read, after
// the handler has resolved the endpoint and before it writes anything. The
// JSON decoder stops once it has a whole value, so it may never reach io.EOF.
type hookedBody struct {
	body    []byte
	onRead  func()
	readErr error
}

func (b *hookedBody) Read(p []byte) (int, error) {
	if b.onRead != nil {
		b.onRead()
		b.onRead = nil
	}
	if b.readErr != nil {
		return 0, b.readErr
	}
	if len(b.body) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.body)
	b.body = b.body[n:]
	return n, nil
}

// refusalRowsWithDetail counts the connection rows recorded with detail.
func refusalRowsWithDetail(rec *mcpconnectionattemptstest.Recording, detail string) int {
	count := 0
	for _, row := range rec.Rows() {
		if row.SubReason == detail {
			count++
		}
	}
	return count
}

// A request that ends without an outcome of its own still counts once, as an
// error, and a caller that went away is not a failure to attribute to a server.
func TestRegister_CountsACanceledRequestAsAnError(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", &hookedBody{body: []byte(validRegistrationBody), onRead: cancel, readErr: nil})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "canceled", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	rec.RequireNothing()
}

// A registration that fails on Speakeasy's side, here because its issuer was
// retired between resolution and the insert, counts once as an internal error
// and is attributed to the server once.
func TestRegister_CountsAnInternalFailureAsAnError(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	retire := func() {
		require.NoError(t, testrepo.New(o.ti.conn).ForceSoftDeleteUserSessionIssuer(ctx, testrepo.ForceSoftDeleteUserSessionIssuerParams{ID: issuer.ID, ProjectID: issuer.ProjectID.UUID}))
	}

	o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", &hookedBody{body: []byte(validRegistrationBody), onRead: retire, readErr: nil})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "internal", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeInternalError)
	require.Equal(t, 1, refusalRowsWithDetail(rec, "internal_error"))
}

// A body that cannot be read says nothing about the client's metadata, so it
// is an error rather than a malformed request.
func TestRegister_CountsABodyReadFailureAsAnError(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", &hookedBody{body: nil, onRead: nil, readErr: errors.New("connection reset")})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "internal", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
	require.Zero(t, refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)
	rec.RequireNothing()
	require.Empty(t, logRecords(t, o.logs, "DCR registration rejected"))
}

// failingWriter accepts headers but fails every body write.
type failingWriter struct {
	*httptest.ResponseRecorder
}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("client went away")
}

// Once the client row exists the request counts as registered, even when the
// response cannot be written.
func TestRegister_CountsARegistrationWhoseResponseFailedOnce(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+toolset.McpSlug.String+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", toolset.McpSlug.String)
	require.Error(t, o.ti.service.HandleRegister(failingWriter{httptest.NewRecorder()}, req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))))

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("registered", "", "project", "none"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	record := requireOneLog(t, o.logs, "user session client registered")
	require.Equal(t, "registered", record["gram.dcr.registration_outcome"])
}

func TestRegister_CountsAnOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	authCtx := requireProjectAuthContext(t, ctx)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	issuer, err := usersessions_repo.New(o.ti.conn).CreateOrganizationUserSessionIssuer(ctx, usersessions_repo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:               conv.ToPGText(authCtx.ActiveOrganizationID),
		Slug:                         "org-dcr-" + uuid.NewString()[:8],
		AuthnChallengeMode:           "chain",
		SessionDuration:              pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
		TrustedRemoteSessionIssuerID: uuid.NullUUID{},
		TrustedRemoteSessionClientID: uuid.NullUUID{},
	})
	require.NoError(t, err)
	toolset = setToolsetIssuer(t, ctx, o.ti.conn, *authCtx.ProjectID, toolset, issuer.ID)

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("registered", "", "organization", "none"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	record := requireOneLog(t, o.logs, "user session client registered")
	require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
	require.Equal(t, authCtx.ActiveOrganizationID, record["gram.org.id"])
	require.Equal(t, "organization", record["gram.user_session_issuer.attachment_scope"])
}

func TestSharedRegister_CountsAndLogsOutcomes(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	f := seedSharedIssuer(t, ctx, o.ti)

	registered := o.registerShared(t, ctx, f.issuer.ID.String(), "application/json", strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, registered.Code, registered.Body.String())
	malformed := o.registerShared(t, ctx, f.issuer.ID.String(), "application/json", strings.NewReader("not json"))
	require.Equal(t, http.StatusBadRequest, malformed.Code, malformed.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("registered", "", "project", "none"):        1,
		registrationPoint("malformed", "invalid_json", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
	require.Equal(t, int64(1), refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)

	for _, msg := range []string{"user session client registered", "DCR registration rejected"} {
		record := requireOneLog(t, o.logs, msg)
		require.Equal(t, f.issuer.ID.String(), record["gram.user_session_issuer.id"], msg)
		require.Equal(t, f.issuer.OrganizationID.String, record["gram.org.id"], msg)
		require.Equal(t, "project", record["gram.user_session_issuer.attachment_scope"], msg)
	}
}

// oauthFlowKinds returns the registration kind of every point on instrument,
// keyed by the point's stage ("" for counters without one).
func oauthFlowKinds(t *testing.T, reader *sdkmetric.ManualReader, instrument string) map[string]string {
	t.Helper()

	kinds := map[string]string{}
	for set := range collectCounterPoints(t, reader, instrument) {
		kind, ok := set.Value(attr.UserSessionClientRegistrationKindKey)
		require.True(t, ok, "%s point without a registration kind: %v", instrument, set.ToSlice())
		stage, _ := set.Value(attr.OAuthFlowStageKey)
		kinds[stage.AsString()] = kind.AsString()
	}
	return kinds
}

func TestAuthorize_TagsFlowWithRegistrationKind(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{buildAuthURLErr: context.DeadlineExceeded})
	toolset, _, client := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	q := url.Values{"response_type": {"code"}, "client_id": {client.ClientID}, "redirect_uri": {client.RedirectUris[0]}, "state": {"s"}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"}}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", toolset.McpSlug.String)
	req := httptest.NewRequest(http.MethodGet, "/mcp/"+toolset.McpSlug.String+"/authorize?"+q.Encode(), nil)
	require.Error(t, o.ti.service.HandleAuthorize(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))))

	require.Equal(t, map[string]string{"": "dcr"}, oauthFlowKinds(t, o.reader, "oauth.flow.started"))
	require.Equal(t, map[string]string{"authorize": "dcr"}, oauthFlowKinds(t, o.reader, "oauth.flow.failed"))
}

func TestSharedToken_TagsCompletedFlowWithRegistrationKind(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	ctx, ti := newTestMCPServiceWithMeterProvider(t, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	f := seedSharedIssuer(t, ctx, ti)

	sharedTokens(t, ctx, ti, f, f.resource(ti, f.slugA))

	require.Equal(t, map[string]string{"": "dcr"}, oauthFlowKinds(t, reader, "oauth.flow.started"))
	require.Equal(t, map[string]string{"": "dcr"}, oauthFlowKinds(t, reader, "oauth.flow.completed"))
}

func TestCIMDAuthorize_TagsFlowWithRegistrationKind(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	_, ti, ds, toolset := newTestCIMDServiceWithMeterProvider(t, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())

	require.Equal(t, map[string]string{"": "cimd"}, oauthFlowKinds(t, reader, "oauth.flow.started"))
}
