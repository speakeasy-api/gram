package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var bodyBearingHooksRoutes = []string{
	"/rpc/hooks.cursor",
	"/rpc/hooks.ingest",
	"/rpc/hooks.uploadSkillContent",
	"/rpc/hooks.skillFeedback",
	"/rpc/hooks.otel/v1/logs",
	"/rpc/hooks.otel/v1/metrics",
}

func newHooksHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	_, ti := newTestHooksService(t)
	mux := goahttp.NewMuxer()
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// newAuthedHooksHTTPServer accepts any Gram-Key as the test project, so the
// ingest route, which authenticates before decoding, reaches its decoder.
func newAuthedHooksHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	ctx, ti := newTestHooksService(t)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return ctx, nil })
	mux := goahttp.NewMuxer()
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func postHooks(t *testing.T, server *httptest.Server, path string, body []byte, contentEncoding string) (int, goahttp.ErrorResponse) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if path == "/rpc/hooks.ingest" {
		req.Header.Set("Gram-Key", "gram_key_test")
		req.Header.Set("Gram-Project", "default")
	}
	if contentEncoding != "" {
		req.Header.Set("Content-Encoding", contentEncoding)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, resp.Body.Close()) }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var errBody goahttp.ErrorResponse
	_ = json.Unmarshal(raw, &errBody)
	return resp.StatusCode, errBody
}

func TestHooksRoutes_RejectGzipBombBeforeDecodingWithoutCredentials(t *testing.T) {
	t.Parallel()
	server := newAuthedHooksHTTPServer(t)

	bomb := gzipBytes(t, bytes.Repeat([]byte(" "), maxHooksRequestBodyBytes+1))
	require.Less(t, len(bomb), 64*1024, "the compressed body must be small for the test to be meaningful")

	for _, path := range bodyBearingHooksRoutes {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			status, body := postHooks(t, server, path, bomb, "gzip")
			require.Equal(t, http.StatusRequestEntityTooLarge, status)
			require.Equal(t, string(oops.CodeRequestTooLarge), body.Name)
		})
	}
}

func TestHooksRoutes_LegacyCodexRouteRemoved(t *testing.T) {
	t.Parallel()
	server := newHooksHTTPServer(t)

	status, _ := postHooks(t, server, "/rpc/hooks.codex", []byte(`{"hook_event_name":"Stop"}`), "")
	require.Equal(t, http.StatusNotFound, status)
}

func TestHooksRoutes_RejectOversizedPlainBody(t *testing.T) {
	t.Parallel()
	server := newAuthedHooksHTTPServer(t)

	status, body := postHooks(t, server, "/rpc/hooks.ingest", bytes.Repeat([]byte(" "), maxHooksRequestBodyBytes+1), "")
	require.Equal(t, http.StatusRequestEntityTooLarge, status)
	require.Equal(t, string(oops.CodeRequestTooLarge), body.Name)
}

func TestHooksRoutes_RejectOversizedCompressedBodyOnTheWire(t *testing.T) {
	t.Parallel()
	server := newAuthedHooksHTTPServer(t)

	// The gzip stream itself is tiny; the padding pushes the encoded request
	// over the wire limit, which must be enforced before decompression.
	body := append(gzipBytes(t, []byte(`{"schema_version":"hook.v1"}`)), make([]byte, maxHooksRequestBodyBytes)...)

	status, errBody := postHooks(t, server, "/rpc/hooks.ingest", body, "gzip")
	require.Equal(t, http.StatusRequestEntityTooLarge, status)
	require.Equal(t, string(oops.CodeRequestTooLarge), errBody.Name)
}

func TestHooksRoutes_AcceptLargeCompressedEventWithinLimit(t *testing.T) {
	t.Parallel()
	server := newAuthedHooksHTTPServer(t)

	// Larger than the skill-upload limit but well under the default, so this
	// also shows the stricter limit stays specific to skill uploads.
	prompt := strings.Repeat("x", 2*maxSkillUploadRequestBodyBytes)
	payload, err := json.Marshal(map[string]any{
		"schema_version": hookIngestSchemaV1,
		"source":         map[string]string{"adapter": "claude"},
		"session":        map[string]string{"id": "large-event"},
		"event":          map[string]string{"type": "prompt.submitted"},
		"data":           map[string]any{"prompt": map[string]string{"text": prompt}},
	})
	require.NoError(t, err)

	status, _ := postHooks(t, server, "/rpc/hooks.ingest", gzipBytes(t, payload), "gzip")
	require.Equal(t, http.StatusOK, status)
}

func TestHooksRoutes_SkillUploadKeepsStricterDecompressedLimit(t *testing.T) {
	t.Parallel()
	server := newHooksHTTPServer(t)

	content, err := json.Marshal(strings.Repeat("x", maxSkillUploadRequestBodyBytes))
	require.NoError(t, err)
	oversized := []byte(`{"schema_version":"hook.skill-content.v1","raw_sha256":"` + strings.Repeat("0", 64) + `","content":` + string(content) + `}`)
	status, body := postHooks(t, server, "/rpc/hooks.uploadSkillContent", gzipBytes(t, oversized), "gzip")
	require.Equal(t, http.StatusRequestEntityTooLarge, status)
	require.Equal(t, string(oops.CodeRequestTooLarge), body.Name)

	small := []byte(`{"schema_version":"hook.skill-content.v1","raw_sha256":"` + strings.Repeat("0", 64) + `","content":"x"}`)
	status, body = postHooks(t, server, "/rpc/hooks.uploadSkillContent", gzipBytes(t, small), "gzip")
	require.Equal(t, http.StatusUnauthorized, status, "decoding should succeed and reach authentication")
	require.Equal(t, string(oops.CodeUnauthorized), body.Name)
}

// The deprecated Claude endpoint answers every request with 200 and an empty
// result, whatever the body or credentials, and never reads the body.
func TestHooksRoutes_DeprecatedClaudeAlwaysAnswersOK(t *testing.T) {
	t.Parallel()
	server := newHooksHTTPServer(t)

	cases := map[string]struct {
		body     []byte
		encoding string
		headers  map[string]string
	}{
		"no credentials":       {body: []byte(`{"hook_event_name":"PreToolUse","tool_name":"Bash"}`)},
		"empty body":           {body: nil},
		"malformed body":       {body: []byte(`{not json`)},
		"missing event name":   {body: []byte(`{}`)},
		"oversized body":       {body: bytes.Repeat([]byte(" "), maxHooksRequestBodyBytes+1)},
		"gzip bomb":            {body: gzipBytes(t, bytes.Repeat([]byte(" "), maxHooksRequestBodyBytes+1)), encoding: "gzip"},
		"invalid api key":      {body: []byte(`{"hook_event_name":"PreToolUse"}`), headers: map[string]string{"Gram-Key": "not-a-key", "Gram-Project": "default"}},
		"invalid bearer token": {body: []byte(`{"hook_event_name":"PreToolUse"}`), headers: map[string]string{"Authorization": "Bearer not-a-token", "Gram-Project": "default"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/rpc/hooks.claude", bytes.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { require.NoError(t, resp.Body.Close()) }()
			raw, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.JSONEq(t, `{}`, string(raw))
		})
	}
}

// endlessReader yields an unbounded stream and counts how much was taken.
type endlessReader struct{ read int64 }

func (r *endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	r.read += int64(len(p))
	return len(p), nil
}

func (r *endlessReader) Close() error { return nil }

func TestHooksRequestDecoder_StopsReadingUnboundedBodyAtLimit(t *testing.T) {
	t.Parallel()

	src := &endlessReader{read: 0}
	r := httptest.NewRequest(http.MethodPost, "/rpc/hooks.claude", nil)
	r.Body = src
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/json")

	var out map[string]any
	err := newHooksRequestDecoder(testenv.NewLogger(t))(r).Decode(&out)
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	require.Equal(t, string(oops.CodeRequestTooLarge), se.Name)
	require.LessOrEqual(t, src.read, int64(maxHooksRequestBodyBytes)+1)
}

func TestHooksRequestDecoder_RejectsDeclaredOversizedBodyWithoutReading(t *testing.T) {
	t.Parallel()

	src := &endlessReader{read: 0}
	r := httptest.NewRequest(http.MethodPost, "/rpc/hooks.uploadSkillContent", nil)
	r.Body = src
	r.ContentLength = maxSkillUploadRequestBodyBytes + 1

	var out map[string]any
	err := newHooksRequestDecoder(testenv.NewLogger(t))(r).Decode(&out)
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	require.Equal(t, string(oops.CodeRequestTooLarge), se.Name)
	require.Zero(t, src.read)
}

func TestReadAtMost(t *testing.T) {
	t.Parallel()

	b, err := readAtMost(strings.NewReader("abcd"), 4)
	require.NoError(t, err)
	require.Equal(t, "abcd", string(b))

	_, err = readAtMost(strings.NewReader("abcde"), 4)
	require.ErrorIs(t, err, errHooksRequestBodyTooLarge)
}

// An anonymous or rejected credential gets the same 401 on hooks.ingest
// whatever the body holds, because credentials are checked before decoding.
func TestHooksRoutes_IngestRefusesCredentialBeforeDecoding(t *testing.T) {
	t.Parallel()
	server := newHooksHTTPServer(t)

	bodies := [][]byte{
		[]byte(`{"source":{}}`),
		[]byte(`not json`),
	}
	for _, key := range []string{"", "gram_key_rejected"} {
		for _, body := range bodies {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/rpc/hooks.ingest", bytes.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			if key != "" {
				req.Header.Set("Gram-Key", key)
				req.Header.Set("Gram-Project", "default")
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "key=%q body=%q", key, body)
		}
	}
}

// The early ingest check hands the shared authorizer the Goa service and
// method, which its read-only gate needs to refuse writes.
func TestHooksRoutes_IngestAuthorizerSeesGoaMethod(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	var service, method string
	calls := 0
	ti.service.auth = capturingAuthorizer{authed: func() context.Context { return ctx }, seen: func(c context.Context) {
		calls++
		if calls > 1 {
			return
		}
		service, _ = c.Value(goa.ServiceKey).(string)
		method, _ = c.Value(goa.MethodKey).(string)
	}}
	mux := goahttp.NewMuxer()
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	postHooks(t, server, "/rpc/hooks.ingest", []byte(`{}`), "")
	require.Equal(t, "hooks", service)
	require.Equal(t, "ingest", method)
}

type capturingAuthorizer struct {
	authed func() context.Context
	seen   func(context.Context)
}

func (a capturingAuthorizer) Authorize(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	a.seen(ctx)
	return a.authed(), nil
}

func (a capturingAuthorizer) AuthorizeWithHandlerProjectAccess(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	a.seen(ctx)
	return a.authed(), nil
}

func serveIngestWithMetrics(t *testing.T, ti *testInstance, authorization string, body string) (int, metricdata.HistogramDataPoint[float64]) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	ti.service.metrics = newMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), testenv.NewLogger(t))
	mux := goahttp.NewMuxer()
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/rpc/hooks.ingest", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	} else {
		req.Header.Set("Gram-Key", "gram_key_test")
		req.Header.Set("Gram-Project", "default")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	return resp.StatusCode, findHookEventDurationPoint(t, rm)
}

// A malformed bearer is a presented credential, as BearerChallenge treats it.
func TestHooksRoutes_IngestMalformedBearerCountsAsUnauthorized(t *testing.T) {
	t.Parallel()
	_, ti := newTestHooksService(t)

	status, point := serveIngestWithMetrics(t, ti, "Bearer not-a-device-token", `{}`)
	require.Equal(t, http.StatusUnauthorized, status)
	outcome, ok := point.Attributes.Value(attr.OutcomeKey)
	require.True(t, ok)
	require.Equal(t, hookMetricOutcomeUnauthorized, outcome.AsString())
}

func TestHooksRoutes_IngestDurationIncludesEarlyAuth(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	const authDelay = 50 * time.Millisecond
	ti.service.auth = stubAuthorizer(func() (context.Context, error) {
		<-time.After(authDelay)
		return ctx, nil
	})

	body, err := json.Marshal(map[string]any{
		"schema_version": hookIngestSchemaV1,
		"source":         map[string]string{"adapter": "claude"},
		"session":        map[string]string{"id": "auth-duration"},
		"event":          map[string]string{"type": "prompt.submitted"},
		"data":           map[string]any{"prompt": map[string]string{"text": "hi"}},
	})
	require.NoError(t, err)

	status, point := serveIngestWithMetrics(t, ti, "", string(body))
	require.Equal(t, http.StatusOK, status)
	require.EqualValues(t, 1, point.Count)
	require.GreaterOrEqual(t, point.Sum, authDelay.Seconds())
}

// The endpoint span starts after decoding, so a refused credential is traced
// by the early check's own span.
func TestHooksRoutes_IngestRefusalIsTraced(t *testing.T) {
	t.Parallel()
	_, ti := newTestHooksService(t)
	recorder := tracetest.NewSpanRecorder()
	ti.service.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")

	status, _ := serveIngestWithMetrics(t, ti, "Bearer not-a-device-token", `{}`)
	require.Equal(t, http.StatusUnauthorized, status)

	var authSpans []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "hooks.ingest.authenticate" {
			authSpans = append(authSpans, span)
		}
	}
	require.Len(t, authSpans, 1)
	require.Equal(t, codes.Error, authSpans[0].Status().Code)
}

func TestHooksRoutes_IngestEndpointSpanIsSiblingOfAuthSpan(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	ti.service.tracer = tracer
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return ctx, nil })

	reqCtx, requestSpan := tracer.Start(t.Context(), "request")
	defer requestSpan.End()
	var forwardedParent trace.SpanID
	handler := ti.service.requireIngestCredential(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		forwardedParent = trace.SpanFromContext(r.Context()).SpanContext().SpanID()
	}))
	req := httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/rpc/hooks.ingest", strings.NewReader(`{}`))
	req.Header.Set("Gram-Key", "gram_key_test")
	req.Header.Set("Gram-Project", "default")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	require.Equal(t, requestSpan.SpanContext().SpanID(), forwardedParent)
	var authSpans []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "hooks.ingest.authenticate" {
			authSpans = append(authSpans, span)
		}
	}
	require.Len(t, authSpans, 1)
	require.Equal(t, requestSpan.SpanContext().SpanID(), authSpans[0].Parent().SpanID())
}

func TestHooksRoutes_IngestAuthSpanSeparatesKeyStoreFailures(t *testing.T) {
	t.Parallel()
	authSpanStatus := func(authErr error) string {
		_, ti := newTestHooksService(t)
		recorder := tracetest.NewSpanRecorder()
		ti.service.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
		ti.service.auth = stubAuthorizer(func() (context.Context, error) { return t.Context(), authErr })
		status, _ := serveIngestWithMetrics(t, ti, "", `{}`)
		require.Equal(t, http.StatusUnauthorized, status)
		for _, span := range recorder.Ended() {
			if span.Name() == "hooks.ingest.authenticate" {
				require.Equal(t, codes.Error, span.Status().Code)
				return span.Status().Description
			}
		}
		require.Fail(t, "missing hooks.ingest.authenticate span")
		return ""
	}

	rejected := authSpanStatus(oops.C(oops.CodeUnauthorized))
	failed := authSpanStatus(oops.E(oops.CodeUnexpected, errors.New("key store unavailable"), "error loading api key details"))
	require.NotEqual(t, rejected, failed)
	require.Contains(t, failed, "error loading api key details")
}

func TestRecordIngestAuthError_SkipsWrappedHandledError(t *testing.T) {
	t.Parallel()
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	ctx, span := tracer.Start(t.Context(), "hooks.ingest.authenticate")

	inner := oops.E(oops.CodeUnexpected, errors.New("lookup failed"), "error checking project access").LogError(ctx, testenv.NewLogger(t))
	recordIngestAuthError(span, oops.E(oops.CodeUnauthorized, inner, "unauthorized"))
	span.End()

	ended := recorder.Ended()
	require.Len(t, ended, 1)
	exceptions := 0
	for _, event := range ended[0].Events() {
		if event.Name == "exception" {
			exceptions++
		}
	}
	require.Equal(t, 1, exceptions, "only LogError's own record")
}
