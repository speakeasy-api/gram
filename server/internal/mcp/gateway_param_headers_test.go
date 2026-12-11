package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
)

// paramHeaderUpstream records each request method and the Mcp-Param-Owner
// header of each tools/call to an MCP 2026-07-28 member whose tool mirrors its
// "owner" argument into that header.
type paramHeaderUpstream struct {
	url string

	mu      sync.Mutex
	methods []string
	owners  []string
}

func (u *paramHeaderUpstream) seen() ([]string, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.methods...), append([]string(nil), u.owners...)
}

func newParamHeaderUpstream(t *testing.T) *paramHeaderUpstream {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{
		Name:        "get_file_contents",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner": map[string]any{"type": "string", "x-mcp-header": "Owner"},
				"path":  map[string]any{"type": "string"},
			},
		},
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "contents"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	upstream := &paramHeaderUpstream{}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.Header.Get(httpheaders.MethodHeader)
		upstream.mu.Lock()
		upstream.methods = append(upstream.methods, method)
		if method == "tools/call" {
			upstream.owners = append(upstream.owners, r.Header.Get("Mcp-Param-Owner"))
		}
		upstream.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	upstream.url = httpServer.URL
	return upstream
}

// TestGatewayCachedCatalogSendsParamHeadersOnTheFirstAttempt covers a member
// tool whose argument is mirrored into an Mcp-Param header, called through a
// gateway connection whose catalog stored the approved tool definitions. The
// gateway computes the header from the approved schema, so the member accepts
// the first attempt: one tools/call, and no tool listing to recover.
func TestGatewayCachedCatalogSendsParamHeadersOnTheFirstAttempt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "params-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newParamHeaderUpstream(t)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	methodsBefore, _ := upstream.seen()

	result := callGatewayTool(t, ti, slug, connection.token, "source--get_file_contents", map[string]any{"owner": "octo", "path": "README.md"})
	require.Contains(t, result, "contents")
	require.NotContains(t, result, `"isError":true`)

	methods, owners := upstream.seen()
	require.Equal(t, []string{"octo"}, owners, "the first attempt carried the header and was accepted")
	require.NotContains(t, methods[len(methodsBefore):], "tools/list", "the call needed no listing to recover")
}
