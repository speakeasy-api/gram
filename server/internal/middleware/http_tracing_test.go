package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/middleware"
)

func TestHTTPTracingRedactsURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		target    string
		wantPath  string
		wantQuery string
	}{
		{
			name:      "credential query parameters",
			target:    "/oauth/callback?code=secret-code&state=secret-state&iss=https%3A%2F%2Fidp.example.com",
			wantPath:  "/oauth/callback",
			wantQuery: "code=REDACTED&state=REDACTED&iss=https%3A%2F%2Fidp.example.com",
		},
		{
			name:      "invite token",
			target:    "/invite?invite_token=secret-token",
			wantPath:  "/invite",
			wantQuery: "invite_token=REDACTED",
		},
		{
			name:      "capability path and query",
			target:    "/marketplace/abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/info/refs?service=git-upload-pack&token=secret",
			wantPath:  "/marketplace/REDACTED/info/refs",
			wantQuery: "service=git-upload-pack&token=REDACTED",
		},
		{
			name:      "nothing to redact",
			target:    "/rpc/projects.list?limit=10",
			wantPath:  "/rpc/projects.list",
			wantQuery: "limit=10",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
			wrap := middleware.HTTPTracing("http", otelhttp.WithTracerProvider(provider))

			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			originalURL := req.URL.String()
			var handled *http.Request
			wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handled = r
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(httptest.NewRecorder(), req)

			require.NotNil(t, handled)
			require.Equal(t, originalURL, handled.URL.String(), "handlers must see the real URL")
			require.Equal(t, originalURL, req.URL.String(), "the caller's request must not change")

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			require.Equal(t, spans[0].SpanContext(), trace.SpanContextFromContext(handled.Context()))
			set := attribute.NewSet(spans[0].Attributes()...)
			urlPath, ok := set.Value(attribute.Key("url.path"))
			require.True(t, ok)
			require.Equal(t, tt.wantPath, urlPath.AsString())
			urlQuery, ok := set.Value(attribute.Key("url.query"))
			require.True(t, ok)
			require.Equal(t, tt.wantQuery, urlQuery.AsString())
		})
	}
}
