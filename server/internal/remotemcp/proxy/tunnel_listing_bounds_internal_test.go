package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestTunnelListingsKeepAnnotationsBeyondRemoteLimits(t *testing.T) {
	t.Parallel()

	tools := make([]map[string]any, MaxTunnelToolListSize)
	for idx := range tools {
		tools[idx] = map[string]any{"name": fmt.Sprintf("tool_%d", idx), "inputSchema": map[string]any{"type": "object"}}
	}
	tools[0]["inputSchema"] = map[string]any{"type": "object", "description": strings.Repeat("s", maxUpstreamToolSchemaBytes+1)}
	tools[len(tools)-1]["annotations"] = map[string]any{"destructiveHint": true}
	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent-one")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"tools": tools}})
	})
	p := newTestListingProxy(t, upstream.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)
	cold, err := p.ListUpstreamTools(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, cold, len(tools))
	require.Nil(t, cold[0].InputSchema)
	live, err := p.ListSessionTools(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, cold, live)
	last := live[len(live)-1]
	require.Equal(t, tools[len(tools)-1]["name"], last.Name)
	require.NotNil(t, last.Annotations)
	require.Equal(t, new(true), last.Annotations.DestructiveHint)
}
