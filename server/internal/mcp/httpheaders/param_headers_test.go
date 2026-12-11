package httpheaders_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
)

// paramSchema annotates a string, an integer, a boolean, and a nested string.
const paramSchema = `{
	"type": "object",
	"properties": {
		"owner": {"type": "string", "x-mcp-header": "Owner"},
		"count": {"type": "integer", "x-mcp-header": "Count"},
		"draft": {"type": "boolean", "x-mcp-header": "Draft"},
		"target": {"type": "object", "properties": {"region": {"type": "string", "x-mcp-header": "Region"}}},
		"path": {"type": "string"}
	}
}`

// TestParamHeadersMatchTheSDK covers every value form against the MCP Go SDK:
// a client that has listed the tool generates its own headers, and the
// server accepts the call only when they match the body. ParamHeaders must
// produce the same headers for the same arguments.
func TestParamHeadersMatchTheSDK(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		arguments string
		headers   int
	}{
		{name: "plain string", arguments: `{"owner":"octo","path":"README.md"}`, headers: 1},
		{name: "non-ASCII string", arguments: `{"owner":"ōcto"}`, headers: 1},
		{name: "surrounding space", arguments: `{"owner":" octo "}`, headers: 1},
		{name: "surrounding tab", arguments: `{"owner":"\tocto"}`, headers: 1},
		{name: "sentinel-like literal", arguments: `{"owner":"=?base64?b2N0bw==?="}`, headers: 1},
		{name: "empty string", arguments: `{"owner":""}`, headers: 1},
		{name: "integer", arguments: `{"count":42}`, headers: 1},
		{name: "integer-valued decimal", arguments: `{"count":3.0}`, headers: 1},
		{name: "boolean", arguments: `{"draft":false}`, headers: 1},
		{name: "nested", arguments: `{"target":{"region":"eu-west-1"}}`, headers: 1},
		{name: "null", arguments: `{"owner":null}`, headers: 0},
		{name: "absent", arguments: `{"path":"README.md"}`, headers: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sent := sdkParamHeaders(t, json.RawMessage(tc.arguments))
			ours, err := httpheaders.ParamHeaders(json.RawMessage(paramSchema), json.RawMessage(tc.arguments))
			require.NoError(t, err)
			if ours == nil {
				ours = http.Header{}
			}
			require.Len(t, sent, tc.headers)
			require.Equal(t, sent, ours)
		})
	}
}

// sdkParamHeaders calls the annotated tool through an SDK client that has
// listed it, and returns the Mcp-Param-* headers the server accepted.
func sdkParamHeaders(t *testing.T, arguments json.RawMessage) http.Header {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "lookup", InputSchema: json.RawMessage(paramSchema)}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	var mu sync.Mutex
	sent := http.Header{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(httpheaders.MethodHeader) == "tools/call" {
			mu.Lock()
			for name, values := range r.Header {
				if httpheaders.IsParamHeader(name) {
					sent[name] = values
				}
			}
			mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)

	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: upstream.URL, HTTPClient: upstream.Client(), MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	_, err = session.ListTools(t.Context(), nil)
	require.NoError(t, err)

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lookup", Arguments: arguments})
	require.NoError(t, err)
	require.False(t, result.IsError)

	mu.Lock()
	defer mu.Unlock()
	return sent.Clone()
}

func TestParamHeadersWithoutAnnotationsReturnsNone(t *testing.T) {
	t.Parallel()

	headers, err := httpheaders.ParamHeaders(json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`), json.RawMessage(`{"path":"README.md"}`))
	require.NoError(t, err)
	require.Empty(t, headers)
}

func TestParamHeadersIgnoresARootAnnotation(t *testing.T) {
	t.Parallel()

	headers, err := httpheaders.ParamHeaders(json.RawMessage(`{"type":"string","x-mcp-header":"Root"}`), json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Empty(t, headers)
}

func TestParamHeadersRejectsInvalidAnnotations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		schema string
	}{
		{name: "number type", schema: `{"properties":{"a":{"type":"number","x-mcp-header":"A"}}}`},
		{name: "empty name", schema: `{"properties":{"a":{"type":"string","x-mcp-header":""}}}`},
		{name: "not a token", schema: `{"properties":{"a":{"type":"string","x-mcp-header":"A B"}}}`},
		{name: "duplicate name", schema: `{"properties":{"a":{"type":"string","x-mcp-header":"Dup"},"b":{"type":"string","x-mcp-header":"dup"}}}`},
		{name: "not an object", schema: `[]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := httpheaders.ParamHeaders(json.RawMessage(tc.schema), json.RawMessage(`{"a":"x","b":"y"}`))
			require.Error(t, err)
		})
	}
}

func TestParamHeadersRejectsADeepSchema(t *testing.T) {
	t.Parallel()

	var schema strings.Builder
	for range 40 {
		schema.WriteString(`{"type":"object","properties":{"n":`)
	}
	schema.WriteString(`{"type":"string"}`)
	for range 40 {
		schema.WriteString(`}}`)
	}
	_, err := httpheaders.ParamHeaders(json.RawMessage(schema.String()), json.RawMessage(`{}`))
	require.ErrorContains(t, err, "depth limit")
}

func TestParamHeadersErrorsOmitArgumentContent(t *testing.T) {
	t.Parallel()

	_, err := httpheaders.ParamHeaders(json.RawMessage(paramSchema), json.RawMessage(`{"owner": "secret-value`))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-value")
}
