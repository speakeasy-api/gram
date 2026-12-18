package remotemcp

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestOrdinaryTunnelCallAllowsBothClassifications(t *testing.T) {
	t.Parallel()
	store := &fakeToolCatalogStore{catalog: map[string]string{"ping": authz.DispositionReadOnly}}
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) { return []*mcp.Tool{{Name: "ping"}}, nil })
	catalog.backend.TunneledMCPServerID = uuid.NewString()
	interceptor := newAuthzInterceptor(t, store, catalog)
	ctx := authztest.WithExactGrants(t, blockDestructiveContext(t), authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID}))
	require.NoError(t, interceptor.InterceptToolsCallRequest(ctx, newCatalogCall(t, "ping")))
	require.ErrorIs(t, interceptor.InterceptToolsCallRequest(WithReadOnlyTunnelCall(ctx), newCatalogCall(t, "ping")), errTunnelReadOnlyUnverified)
	limited := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   catalogTestServerID,
		authz.SelectorKeyDisposition:  authz.DispositionReadOnly,
	}))
	require.ErrorContains(t, interceptor.InterceptToolsCallRequest(limited, newCatalogCall(t, "ping")), "authorize live tunnel tool")
	require.Empty(t, store.writes)
}

func TestPublicToolListingSurvivesCatalogWriteFailure(t *testing.T) {
	t.Parallel()
	store := &fakeToolCatalogStore{catalog: map[string]string{}, recordErr: errors.New("catalog unavailable")}
	recorder := &toolsListCatalogRecorderInterceptor{catalog: newCatalogSync(store, nil), logger: testenv.NewLogger(t)}
	resp := newListedResponse(t, `{"tools":[{"name":"ping","inputSchema":{"type":"object"}}]}`)
	require.NoError(t, recorder.InterceptToolsListResponse(t.Context(), resp))
	require.Len(t, resp.Result.Tools, 1)
	require.Equal(t, "ping", resp.Result.Tools[0].Name)
}

func TestUnrestrictedTunnelCallDoesNotNeedListing(t *testing.T) {
	t.Parallel()
	store := &fakeToolCatalogStore{catalog: map[string]string{"known": authz.DispositionReadOnly}}
	var lists atomic.Int32
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		lists.Add(1)
		return nil, errors.New("listing unavailable")
	})
	catalog.backend.TunneledMCPServerID = uuid.NewString()
	interceptor := newAuthzInterceptor(t, store, catalog)
	ctx := authztest.WithExactGrants(t, blockDestructiveContext(t), authz.NewGrant(authz.ScopeMCPConnect, catalogTestServerID))
	require.NoError(t, interceptor.InterceptToolsCallRequest(ctx, newCatalogCall(t, "known")))
	require.NoError(t, interceptor.InterceptToolsCallRequest(ctx, newCatalogCall(t, "uncatalogued")))
	require.Zero(t, lists.Load())
	require.ErrorContains(t, interceptor.InterceptToolsCallRequest(WithReadOnlyTunnelCall(ctx), newCatalogCall(t, "known")), "listing unavailable")
	require.Equal(t, int32(1), lists.Load())
	require.ErrorContains(t, interceptor.InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "known")), "listing unavailable")
	require.Equal(t, int32(2), lists.Load())
}
