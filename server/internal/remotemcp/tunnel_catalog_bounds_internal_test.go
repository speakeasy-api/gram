package remotemcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestPrivateTunnelCatalogFiltersBeyondRemoteLimit(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	filter := NewToolsListMCPConnectFilterInterceptor(newCatalogTestEngine(t), store, catalogTestServerID, catalogTestProjectID, testenv.NewLogger(t))
	filter.catalog = newCatalogSync(store, nil)
	filter.catalog.backend.TunneledMCPServerID = "tunnel"
	var payload strings.Builder
	payload.WriteString(`{"tools":[`)
	for idx := range proxy.MaxUpstreamToolListSize {
		fmt.Fprintf(&payload, `{"name":"tool_%d","annotations":{"readOnlyHint":true}},`, idx)
		store.catalog[fmt.Sprintf("tool_%d", idx)] = authz.DispositionReadOnly
	}
	payload.WriteString(`{"name":"delete","annotations":{"destructiveHint":true}}]}`)
	resp := newListedResponse(t, payload.String())
	require.NoError(t, filter.InterceptToolsListResponse(blockDestructiveContext(t), resp))
	require.Len(t, resp.Result.Tools, proxy.MaxUpstreamToolListSize)
	require.Equal(t, authz.DispositionDestructive, store.catalog["delete"])

	resp.Result.Tools = append(resp.Result.Tools, make([]*mcp.Tool, proxy.MaxTunnelToolListSize+1-len(resp.Result.Tools))...)
	require.ErrorContains(t, filter.catalog.recordListed(t.Context(), resp), "tool limit")
}
