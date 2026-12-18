package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
)

func TestListSessionToolsStatelessMetadata(t *testing.T) {
	t.Parallel()
	version := mcpversions.Version20260728
	client := map[string]any{"name": "example", "version": "1"}
	caps := map[string]any{"roots": map[string]any{}}
	var requests sessionRequests
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, _ := requests.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[]}}`, msg.ID)
	}))
	t.Cleanup(upstream.Close)
	ctx := WithSessionTool(t.Context(), "ping", mcp.Meta{mcp.MetaKeyClientInfo: client, mcp.MetaKeyClientCapabilities: caps, "progressToken": "call-only"})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", nil)
	req.Header.Set(mcpversions.HTTPHeader, version)
	_, err := newTestListingProxy(t, upstream.URL).ListSessionTools(ctx, req)
	require.NoError(t, err)
	msg := requests.received(t, 1)[0]
	require.Equal(t, version, msg.Header.Get(mcpversions.HTTPHeader))
	require.Equal(t, mcp.Meta{mcp.MetaKeyProtocolVersion: version, mcp.MetaKeyClientInfo: client, mcp.MetaKeyClientCapabilities: caps}, msg.Params.Meta)
}
