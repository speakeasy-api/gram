package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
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
		attribute.String("gram.inbound_session_issuer.attachment_scope", scope),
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
	require.Equal(t, "project", record["gram.inbound_session_issuer.attachment_scope"])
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
		description string
	}{
		"wrong content type": {contentType: "text/plain", body: validRegistrationBody, reason: "content_type", description: "Content-Type must be application/json"},
		"oversized body":     {contentType: "application/json", body: `{"client_name":"` + strings.Repeat("a", 64*1024) + `"}`, reason: "body_too_large", description: "request body exceeds 65536 bytes"},
		"invalid json":       {contentType: "application/json", body: "not json", reason: "invalid_json", description: "request body is not valid JSON"},
		"empty body":         {contentType: "application/json", body: "", reason: "invalid_json", description: "request body is not valid JSON"},
		// Valid JSON whose fields have the wrong types is still not a
		// registration request, but saying it is not JSON would mislead.
		"wrong field type": {contentType: "application/json", body: `{"redirect_uris":5}`, reason: "invalid_json", description: "request body is not a valid client registration request"},
		// A top-level null is one complete JSON value but no client metadata.
		"null metadata": {contentType: "application/json", body: "null", reason: "invalid_json", description: "request body is not a valid client registration request"},
		// A body delivered in full that stops mid-value is the client's
		// metadata, however incomplete.
		"incomplete json": {contentType: "application/json", body: `{"client_name":"cut off`, reason: "invalid_json", description: "request body is not valid JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			rec := recordConnections(t, o.ti)
			toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

			w := o.registerAt(t, ctx, toolset.McpSlug.String, tc.contentType, strings.NewReader(tc.body))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var dcrErr struct {
				Error            string `json:"error"`
				ErrorDescription string `json:"error_description"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dcrErr))
			require.Equal(t, "invalid_client_metadata", dcrErr.Error)
			require.Equal(t, tc.description, dcrErr.ErrorDescription)

			rec.RequireNothing()
			require.Equal(t, map[attribute.Set]int64{
				registrationPoint("malformed", tc.reason, "project", ""): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
			refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
			require.Equal(t, int64(1), refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)

			record := requireOneLog(t, o.logs, "DCR registration rejected")
			require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
			require.Equal(t, issuer.OrganizationID.String, record["gram.org.id"])
			require.Equal(t, "project", record["gram.inbound_session_issuer.attachment_scope"])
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
	record := requireOneLog(t, o.logs, "user_session_issuer not found")
	require.Equal(t, "error", record["gram.dcr.registration_outcome"])
	require.Equal(t, "internal", record["gram.dcr.registration_reason"])
}

// expirableContext reports its deadline exceeded once expire is called, so a
// test can let resolution finish and run the deadline out mid-request.
type expirableContext struct {
	context.Context //nolint:containedctx // the type is itself a context.Context, wrapping its parent
	once            sync.Once
	done            chan struct{}
	expired         atomic.Bool
}

func newExpirableContext(parent context.Context) *expirableContext {
	return &expirableContext{Context: parent, once: sync.Once{}, done: make(chan struct{}), expired: atomic.Bool{}}
}

func (c *expirableContext) expire() {
	c.once.Do(func() {
		c.expired.Store(true)
		close(c.done)
	})
}

func (c *expirableContext) Done() <-chan struct{} { return c.done }

func (c *expirableContext) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// A request whose deadline runs out while its body is being read did not
// prove the caller went away, so it counts as an internal error.
func TestRegister_CountsABodyReadDeadlineAsInternal(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	expiring := newExpirableContext(ctx)

	o.registerAt(t, expiring, toolset.McpSlug.String, "application/json", &hookedBody{body: nil, onRead: expiring.expire, readErr: context.DeadlineExceeded})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "internal", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	record := requireOneLog(t, o.logs, "read registration request body")
	require.Equal(t, "internal", record["gram.dcr.registration_reason"])
}

// A body that ends cleanly partway through a value after the deadline has run
// out is reported by the decoder as io.ErrUnexpectedEOF, the same error a
// client cutting its body short gives. The deadline, not the decoder, decides,
// so it still counts as an internal error rather than a canceled request.
func TestRegister_CountsABodyCutShortAfterTheDeadlineAsInternal(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	expiring := newExpirableContext(ctx)

	o.registerAt(t, expiring, toolset.McpSlug.String, "application/json", &hookedBody{body: []byte(`{"client_name":"cut`), onRead: expiring.expire, readErr: nil})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "internal", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	require.Empty(t, logRecords(t, o.logs, "DCR registration rejected"))
	record := requireOneLog(t, o.logs, "read registration request body")
	require.Equal(t, "error", record["gram.dcr.registration_outcome"])
	require.Equal(t, "internal", record["gram.dcr.registration_reason"])
}

// A body the client stopped sending says nothing about its metadata, so it is
// a canceled request rather than a malformed one, and proves no client.
func TestRegister_CountsABodyTheClientStoppedSendingAsCanceled(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]io.Reader{
		"connection reset":  &hookedBody{body: nil, onRead: nil, readErr: fmt.Errorf("read tcp: %w", syscall.ECONNRESET)},
		"connection closed": &hookedBody{body: nil, onRead: nil, readErr: fmt.Errorf("read tcp: %w", net.ErrClosed)},
		"body cut short":    io.MultiReader(strings.NewReader(`{"client_name":"cut`), &hookedBody{body: nil, onRead: nil, readErr: io.ErrUnexpectedEOF}),
		// The HTTP/2 server closes a reset stream's body with an error of its
		// own before it cancels the request context.
		"stream reset before cancellation": &hookedBody{body: nil, onRead: nil, readErr: errors.New("client disconnected")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			rec := recordConnections(t, o.ti)
			toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

			o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", body)

			require.Equal(t, map[attribute.Set]int64{
				registrationPoint("error", "canceled", "project", ""): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
			refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
			require.Zero(t, refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)
			rec.RequireNothing()
			require.Empty(t, logRecords(t, o.logs, "DCR registration rejected"))
			record := requireOneLog(t, o.logs, "read registration request body")
			require.Equal(t, "error", record["gram.dcr.registration_outcome"])
			require.Equal(t, "canceled", record["gram.dcr.registration_reason"])
		})
	}
}

// A body read the server timed out says nothing of the caller, so it is
// Speakeasy's error, and still not a malformed request.
func TestRegister_CountsABodyReadTimeoutAsInternal(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", &hookedBody{body: nil, onRead: nil, readErr: fmt.Errorf("%w", os.ErrDeadlineExceeded)})

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "internal", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
	require.Zero(t, refusals[attribute.NewSet(attr.OAuthFailureReason("register_malformed"))], refusals)
	rec.RequireNothing()
	require.Empty(t, logRecords(t, o.logs, "DCR registration rejected"))
	record := requireOneLog(t, o.logs, "read registration request body")
	require.Equal(t, "error", record["gram.dcr.registration_outcome"])
	require.Equal(t, "internal", record["gram.dcr.registration_reason"])
}

// A body is registered only when it is one client metadata document and
// nothing more. Trailing content is malformed, and a size limit or transport
// failure past the first document is classified as such, with no client
// created.
func TestRegister_ValidatesTheWholeBodyBeforeRegistering(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		body    func() io.Reader
		outcome string
		reason  string
	}{
		"second JSON value": {body: func() io.Reader { return strings.NewReader(validRegistrationBody + ` {}`) }, outcome: "malformed", reason: "invalid_json"},
		"trailing garbage":  {body: func() io.Reader { return strings.NewReader(validRegistrationBody + ` garbage`) }, outcome: "malformed", reason: "invalid_json"},
		"oversized padding": {body: func() io.Reader { return strings.NewReader(validRegistrationBody + strings.Repeat(" ", 65*1024)) }, outcome: "malformed", reason: "body_too_large"},
		"body cut after the document": {body: func() io.Reader {
			return io.MultiReader(strings.NewReader(validRegistrationBody), &hookedBody{body: nil, onRead: nil, readErr: io.ErrUnexpectedEOF})
		}, outcome: "error", reason: "canceled"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

			w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", tc.body())
			require.NotEqual(t, http.StatusCreated, w.Code, w.Body.String())
			require.Equal(t, map[attribute.Set]int64{
				registrationPoint(tc.outcome, tc.reason, "project", ""): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
			require.Empty(t, logRecords(t, o.logs, "user session client registered"))
		})
	}
}

// With a valid document and only whitespace after it, the client registers.
func TestRegister_AcceptsTrailingWhitespace(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody+"\n\t "))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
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
	require.Equal(t, "organization", record["gram.inbound_session_issuer.attachment_scope"])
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
		require.Equal(t, "project", record["gram.inbound_session_issuer.attachment_scope"], msg)
	}
}

// oauthFlowKinds returns the registration kind of every point on instrument,
// keyed by the point's stage ("" for counters without one).
func oauthFlowKinds(t *testing.T, reader *sdkmetric.ManualReader, instrument string) map[string]string {
	t.Helper()

	kinds := map[string]string{}
	for set := range collectCounterPoints(t, reader, instrument) {
		kind, ok := set.Value(attr.InboundSessionClientRegistrationKindKey)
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

// noScopeRegistrationPoint is a dcr.registrations point recorded before the
// issuer, and so its attachment scope, was known.
func noScopeRegistrationPoint(outcome, reason string) attribute.Set {
	return attribute.NewSet(
		attribute.String("gram.dcr.registration_outcome", outcome),
		attribute.String("gram.dcr.registration_reason", reason),
	)
}

// A registration that fails while resolving its endpoint because Speakeasy
// cannot reach its database is counted, so an outage does not read as a drop
// in registrations.
func TestRegister_CountsAResolutionFailureAsAnError(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	o.ti.conn.Close()

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
	require.GreaterOrEqual(t, w.Code, http.StatusInternalServerError, w.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		noScopeRegistrationPoint("error", "internal"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
}

func TestSharedRegister_CountsAResolutionFailureAsAnError(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	f := seedSharedIssuer(t, ctx, o.ti)
	o.ti.conn.Close()

	req := httptest.NewRequest(http.MethodPost, "/oauth/usi/"+f.issuer.ID.String()+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("issuerID", f.issuer.ID.String())
	require.Error(t, o.ti.service.HandleSharedRegister(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, routeCtx))))

	require.Equal(t, map[attribute.Set]int64{
		noScopeRegistrationPoint("error", "internal"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
}

// A request naming no endpoint or issuer Speakeasy serves is not a
// registration attempt.
func TestRegister_DoesNotCountAnUnknownEndpointOrIssuer(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})

	w := o.registerAt(t, ctx, "missing-"+uuid.NewString()[:8], "application/json", strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	issuerID := uuid.NewString()
	req := httptest.NewRequest(http.MethodPost, "/oauth/usi/"+issuerID+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("issuerID", issuerID)
	require.Error(t, o.ti.service.HandleSharedRegister(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, routeCtx))))

	require.Empty(t, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
}

// A registration naming a redirect host the issuer does not allow is refused
// with the RFC 7591 invalid_redirect_uri error but counted once as a policy
// denial, not invalid metadata, and logged with the issuer it was refused for.
func TestRegister_CountsARedirectHostRefusalAsDenied(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"endpoint", "shared"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			rec := recordConnections(t, o.ti)
			f := seedSharedIssuer(t, ctx, o.ti)
			setIssuerRedirectHosts(t, ctx, o.ti, f.issuer.ID, "allowed.example")
			body := `{"client_name":"host refused","redirect_uris":["https://other.example/callback"],"token_endpoint_auth_method":"none"}`

			var w *httptest.ResponseRecorder
			if route == "shared" {
				w = o.registerShared(t, ctx, f.issuer.ID.String(), "application/json", strings.NewReader(body))
			} else {
				w = o.registerAt(t, ctx, f.slugA, "application/json", strings.NewReader(body))
			}
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var dcrErr struct {
				Error            string `json:"error"`
				ErrorDescription string `json:"error_description"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dcrErr))
			require.Equal(t, "invalid_redirect_uri", dcrErr.Error)
			require.Equal(t, oauthwire.RedirectHostDeniedDescription, dcrErr.ErrorDescription)

			require.Equal(t, map[attribute.Set]int64{
				registrationPoint("denied_redirect_host", "redirect_host", "project", ""): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
			if route == "shared" {
				refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
				require.Equal(t, int64(1), refusals[attribute.NewSet(attr.OAuthFailureReason("register_redirect_host_denied"))], refusals)
				rec.RequireNothing()
			} else {
				rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
				require.Zero(t, refusalRowsWithDetail(rec, "internal_error"))
			}

			record := requireOneLog(t, o.logs, "DCR registration rejected")
			require.Equal(t, f.issuer.ID.String(), record["gram.user_session_issuer.id"])
			require.Equal(t, f.issuer.OrganizationID.String, record["gram.org.id"])
			require.Equal(t, "project", record["gram.inbound_session_issuer.attachment_scope"])
			require.Equal(t, "denied_redirect_host", record["gram.dcr.registration_outcome"])
			require.Equal(t, "redirect_host", record["gram.dcr.registration_reason"])
			require.Equal(t, "host refused", record["gram.oauth.client_name"])
		})
	}
}

// A caller over the registration rate limit is counted once as rate limited,
// not also as an error, and its refusal names the issuer it was refused for.
// The outcome is on the metric; the refusal line is the limiter's.
func TestRegister_CountsARateLimitedRegistrationOnce(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	callerCtx := requestip.WithContext(ctx, requestip.Result{Addr: randomCallerAddr(t), Source: requestip.SourceHeader})
	register := func() (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+toolset.McpSlug.String+"/register", strings.NewReader(validRegistrationBody))
		req.Header.Set("Content-Type", "application/json")
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("mcpSlug", toolset.McpSlug.String)
		w := httptest.NewRecorder()
		return w, o.ti.service.HandleRegister(w, req.WithContext(context.WithValue(callerCtx, chi.RouteCtxKey, rctx)))
	}

	// The burst of the registration rate.
	const burst = 30
	for range burst {
		w, err := register()
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	w, err := register()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)
	require.NotEmpty(t, w.Header().Get("Retry-After"))

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("registered", "", "project", "none"): burst,
		registrationPoint("rate_limited", "", "project", ""):   1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

	record := requireOneLog(t, o.logs, "too many client registrations from this address")
	require.Equal(t, issuer.ID.String(), record["gram.user_session_issuer.id"])
	require.Equal(t, "project", record["gram.inbound_session_issuer.attachment_scope"])
	require.NotContains(t, record, "gram.dcr.registration_reason")
}

// A burst of refusals for one caller writes one capped refusal line, under the
// error id the first refused caller received, and counts every refusal.
func TestRegister_CapsCallerRefusalLogs(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	callerCtx := requestip.WithContext(ctx, requestip.Result{Addr: randomCallerAddr(t), Source: requestip.SourceHeader})

	// Malformed bodies spend the caller's burst without creating clients.
	const burst = 30
	for range burst {
		w := o.registerAt(t, callerCtx, toolset.McpSlug.String, "application/json", strings.NewReader("{"))
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	first := o.registerAt(t, callerCtx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
	second := o.registerAt(t, callerCtx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
	for _, w := range []*httptest.ResponseRecorder{first, second} {
		require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
		require.NotEmpty(t, w.Header().Get("Retry-After"))
		require.Contains(t, w.Body.String(), "too many client registrations from this address")
	}

	var firstBody struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &firstBody))
	warnings := logRecords(t, o.logs, "too many client registrations from this address")
	require.Len(t, warnings, 1, o.logs.String())
	require.Equal(t, firstBody.ID, warnings[0]["error.id"])
	require.Equal(t, int64(2), collectCounterPoints(t, o.reader, instrumentDCRRegistrations)[registrationPoint("rate_limited", "", "project", "")])
}

func TestRegister_SharesIssuerBudgetAcrossAliases(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	cache := miniredis.RunT(t)
	now := time.Now().Truncate(time.Second)
	cache.SetTime(now)
	client := redis.NewClient(&redis.Options{Addr: cache.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	o.ti.service.SetRegistrationBudgetRedis(t, client)

	f := seedSharedIssuer(t, ctx, o.ti)
	other := seedSharedIssuer(t, ctx, o.ti)
	router := goahttp.NewMuxer()
	mcp.Attach(router, o.ti.service.Service, nil)
	register := func(ctx context.Context, path string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	slugA := "/mcp/" + f.slugA + "/register"
	slugB := "/mcp/" + f.slugB + "/register"
	shared := "/oauth/usi/" + f.issuer.ID.String() + "/register"
	// Spend the burst across two paths with no trusted caller address. Use
	// malformed requests to spend tokens without creating dozens of rows.
	const burst = 60
	for range burst - 1 {
		w := register(ctx, slugA, strings.NewReader("{"))
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	w := register(ctx, shared, strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	callerCtx := requestip.WithContext(ctx, requestip.Result{Addr: randomCallerAddr(t), Source: requestip.SourceHeader})
	otherPath := "/mcp/" + other.slugA + "/register"
	w = register(callerCtx, otherPath, strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	// Leave one caller token. The issuer refusal will consume it, so the
	// caller must wait 60 seconds rather than the issuer's 30 seconds.
	const callerBurst = 30
	for range callerBurst - 2 {
		w = register(callerCtx, otherPath, strings.NewReader("{"))
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}

	unreadBody := func() io.Reader {
		return &hookedBody{onRead: func() { t.Fatal("throttled registration read its body") }}
	}
	w = register(ctx, slugB, unreadBody())
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.Equal(t, "30", w.Header().Get("Retry-After"))
	w = register(callerCtx, shared, unreadBody())
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	require.Equal(t, int64(2), collectCounterPoints(t, o.reader, instrumentDCRRegistrations)[registrationPoint("rate_limited", "", "project", "")])

	cache.SetTime(now.Add(time.Minute))
	w = register(callerCtx, shared, strings.NewReader(validRegistrationBody))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// postGatewayRoute posts to an organization gateway route on the public
// listener, or on the authentication host when onAuthenticationHost is set.
func (o observedRegisterService) postGatewayRoute(t *testing.T, ctx context.Context, onAuthenticationHost bool, path string) *httptest.ResponseRecorder {
	t.Helper()

	var handler http.Handler
	if onAuthenticationHost {
		handler = newAuthenticationHostHarness(t, o.ti).handler
	} else {
		router := goahttp.NewMuxer()
		mcp.Attach(router, o.ti.service.Service, nil)
		handler = router
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	if onAuthenticationHost {
		req.Host = "auth.example.com"
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

// A gateway registration whose gateway lookup fails on Speakeasy's side is
// counted, on both mounts; an unknown gateway and the gateway's other routes
// are not.
func TestGatewayRegister_CountsALookupFailureAsAnError(t *testing.T) {
	t.Parallel()

	for name, onAuthenticationHost := range map[string]bool{"public listener": false, "authentication host": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			w := o.postGatewayRoute(t, ctx, onAuthenticationHost, "/mcp/gateway/missing-"+uuid.NewString()[:8]+"/register")
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.Empty(t, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

			o.ti.conn.Close()
			w = o.postGatewayRoute(t, ctx, onAuthenticationHost, "/mcp/gateway/missing/token")
			require.GreaterOrEqual(t, w.Code, http.StatusInternalServerError, w.Body.String())
			require.Empty(t, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

			w = o.postGatewayRoute(t, ctx, onAuthenticationHost, "/mcp/gateway/missing/register")
			require.GreaterOrEqual(t, w.Code, http.StatusInternalServerError, w.Body.String())
			require.Equal(t, map[attribute.Set]int64{
				noScopeRegistrationPoint("error", "internal"): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
		})
	}
}

// /mcp/gateway/register is first looked up as the "gateway" endpoint's own
// registration route. When that lookup fails rather than misses, it is
// counted once, on both mounts.
func TestShadowedGatewayRegister_CountsALookupFailureAsAnError(t *testing.T) {
	t.Parallel()

	for name, onAuthenticationHost := range map[string]bool{"public listener": false, "authentication host": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			o.postGatewayRoute(t, ctx, onAuthenticationHost, "/mcp/gateway/register")
			require.Empty(t, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))

			o.ti.conn.Close()
			o.postGatewayRoute(t, ctx, onAuthenticationHost, "/mcp/gateway/register")
			require.Equal(t, map[attribute.Set]int64{
				noScopeRegistrationPoint("error", "internal"): 1,
			}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
		})
	}
}

// A caller that goes away while its endpoint is being resolved is counted as
// canceled, not as Speakeasy's error.
func TestRegister_CountsACancellationDuringResolutionAsCanceled(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	canceled, cancel := context.WithCancel(ctx)
	cancel()

	o.registerAt(t, canceled, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))

	require.Equal(t, map[attribute.Set]int64{
		noScopeRegistrationPoint("error", "canceled"): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
}

// finalBytesReader returns its whole body and an error from one read, as a
// transport may when a connection breaks after the last bytes arrive.
type finalBytesReader struct {
	body []byte
	err  error
}

func (b *finalBytesReader) Read(p []byte) (int, error) {
	if len(b.body) == 0 {
		return 0, b.err
	}
	n := copy(p, b.body)
	b.body = b.body[n:]
	if len(b.body) == 0 {
		return n, b.err
	}
	return n, nil
}

// A body whose read failed is not the client's metadata even when the bytes
// that arrived decode, so no client is created.
func TestRegister_DoesNotRegisterABodyWhoseReadFailed(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)

	w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", &finalBytesReader{body: []byte(validRegistrationBody), err: io.ErrUnexpectedEOF})
	require.NotEqual(t, http.StatusCreated, w.Code, w.Body.String())

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "canceled", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	require.Empty(t, logRecords(t, o.logs, "user session client registered"))
	rec.RequireNothing()
}

// An organization lookup that fails after the shared issuer resolved keeps
// the issuer's scope on the point and names the issuer and organization on
// its log line.
func TestSharedRegister_CountsAnOrganizationLookupFailureWithItsIssuer(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	f := seedSharedIssuer(t, ctx, o.ti)

	holder := testenv.BeginTx(t, ctx, o.ti.conn)
	require.NoError(t, testrepo.New(holder).LockOrganizationMetadataTableFixture(ctx))
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/oauth/usi/"+f.issuer.ID.String()+"/register", strings.NewReader(validRegistrationBody))
		req.Header.Set("Content-Type", "application/json")
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("issuerID", f.issuer.ID.String())
		done <- o.ti.service.HandleSharedRegister(httptest.NewRecorder(), req.WithContext(context.WithValue(requestCtx, chi.RouteCtxKey, routeCtx)))
	}()
	testenv.WaitForBackendsBlockedBy(t, ctx, o.ti.conn, testenv.BackendPID(holder), 1)
	cancel()
	require.Error(t, <-done)
	require.NoError(t, holder.Rollback(ctx))

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("error", "canceled", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	records := logRecords(t, o.logs, "load organization")
	require.Len(t, records, 1, o.logs.String())
	require.Equal(t, f.issuer.ID.String(), records[0]["gram.user_session_issuer.id"])
	require.Equal(t, f.issuer.OrganizationID.String, records[0]["gram.org.id"])
}
