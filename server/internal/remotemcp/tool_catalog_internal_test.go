package remotemcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tooldisposition"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	catalogTestServerID  = "11111111-1111-1111-1111-111111111111"
	catalogTestProjectID = "22222222-2222-2222-2222-222222222222"
	catalogTestOrgID     = "org_catalog"
)

// fakeToolCatalogStore is an in-memory catalog deriving dispositions the way the
// production cache does for the hints these tests use.
type fakeToolCatalogStore struct {
	mu        sync.Mutex
	catalog   map[string]string
	writes    [][]tooldisposition.ToolRecord
	recordErr error
}

func (f *fakeToolCatalogStore) Dispositions(ctx context.Context, mcpServerID, projectID string) (map[string]string, error) {
	return f.ToolCatalog(ctx, mcpServerID, projectID)
}

func (f *fakeToolCatalogStore) ToolCatalog(context.Context, string, string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.catalog), nil
}

func (f *fakeToolCatalogStore) RecordMissingTools(_ context.Context, _, _, _ string, _ tooldisposition.ExpectedBackend, tools []tooldisposition.ToolRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	f.writes = append(f.writes, tools)
	for _, tool := range tools {
		if _, recorded := f.catalog[tool.ToolName]; recorded {
			continue
		}
		disposition := ""
		if tool.DestructiveHint != nil && *tool.DestructiveHint {
			disposition = authz.DispositionDestructive
		}
		f.catalog[tool.ToolName] = disposition
	}
	return nil
}

func newCatalogTestEngine(t *testing.T) *authz.Engine {
	t.Helper()
	return authz.NewEngine(testenv.NewLogger(t), nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
}

func destructiveTool(name string) *mcp.Tool {
	return &mcp.Tool{Name: name, InputSchema: map[string]any{}, Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)}}
}

func blockDestructiveContext(t *testing.T) context.Context {
	t.Helper()

	sessionID := "session_catalog"
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: catalogTestOrgID,
		UserID:               "user_catalog",
		SessionID:            &sessionID,
		AccountType:          "enterprise",
	})
	return authztest.WithExactGrants(t, ctx,
		authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID}),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID, "disposition": authz.DispositionDestructive}),
	)
}

func newCatalogSync(store *fakeToolCatalogStore, list func(context.Context, *http.Request) ([]*mcp.Tool, error)) *toolCatalogSync {
	return &toolCatalogSync{
		store:          store,
		refreshes:      newToolCatalogRefreshes(),
		organizationID: catalogTestOrgID,
		mcpServerID:    catalogTestServerID,
		projectID:      catalogTestProjectID,
		backend:        tooldisposition.ExpectedBackend{RemoteMCPServerID: "", TunneledMCPServerID: ""},
		metrics:        nil,
		listUpstream:   list,
		listSession:    list,
	}
}

func newCatalogCall(t *testing.T, name string) *proxy.ToolsCallRequest {
	t.Helper()

	return &proxy.ToolsCallRequest{
		Params:      &mcp.CallToolParamsRaw{Name: name},
		UserRequest: &proxy.UserRequest{UserHTTPRequest: httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)},
	}
}

func newAuthzInterceptor(t *testing.T, store *fakeToolCatalogStore, catalog *toolCatalogSync) *ToolsCallAuthzInterceptor {
	t.Helper()

	interceptor := NewToolsCallAuthzInterceptor(newCatalogTestEngine(t), store, catalogTestServerID, catalogTestProjectID, testenv.NewLogger(t))
	interceptor.catalog = catalog
	return interceptor
}

func TestToolsCallCatalog_UnrecordedDestructiveToolIsRecordedThenBlocked(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	listings := 0
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		listings++
		return []*mcp.Tool{destructiveTool("delete_repository")}, nil
	})

	err := newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "delete_repository"))

	require.Error(t, err, "a block on destructive tools must apply to a tool the catalog had not seen")
	require.Equal(t, 1, listings)
	require.Equal(t, authz.DispositionDestructive, store.catalog["delete_repository"])
}

func TestProxyManagerBuildTarget_PrivateRemoteCatalog(t *testing.T) {
	t.Parallel()
	call, list, recorder := targetCatalogs(t, mcpservers.VisibilityPrivate, proxy.ServerIdentity{RemoteMCPServerID: uuid.NewString()})
	require.NotNil(t, call)
	require.Same(t, call, list)
	require.NotNil(t, call.listUpstream)
	require.Nil(t, recorder)
}

func TestProxyManagerBuildTarget_PrivateTunnelCatalog(t *testing.T) {
	t.Parallel()
	call, list, recorder := targetCatalogs(t, mcpservers.VisibilityPrivate, proxy.ServerIdentity{TunneledMCPServerID: uuid.NewString()})
	require.NotNil(t, call)
	require.Same(t, call, list)
	require.NotNil(t, call.listUpstream)
	require.Nil(t, recorder)
}

func TestProxyManagerBuildTarget_NoCatalogWithoutProxiedSource(t *testing.T) {
	t.Parallel()
	call, list, recorder := targetCatalogs(t, mcpservers.VisibilityPrivate, proxy.ServerIdentity{})
	require.Nil(t, call)
	require.Nil(t, list)
	require.Nil(t, recorder)
}

func TestProxyManagerBuildTarget_PublicTunnelDirectSkipsCatalog(t *testing.T) {
	t.Parallel()
	call, list, recorder := targetCatalogs(t, mcpservers.VisibilityPublic, proxy.ServerIdentity{TunneledMCPServerID: uuid.NewString()})
	require.Nil(t, call)
	require.Nil(t, list)
	require.Nil(t, recorder)
}

func TestProxyManagerBuildTarget_PublicTunnelGatewayRecordsOnly(t *testing.T) {
	t.Parallel()
	identity := proxy.ServerIdentity{TunneledMCPServerID: uuid.NewString(), MetaMCPServerID: "meta-1"}
	call, list, recorder := targetCatalogs(t, mcpservers.VisibilityPublic, identity)
	require.Nil(t, call)
	require.Nil(t, list)
	require.NotNil(t, recorder)
	require.Nil(t, recorder.listUpstream)
	require.Equal(t, identity.TunneledMCPServerID, recorder.backend.TunneledMCPServerID)
}

func targetCatalogs(t *testing.T, visibility string, identity proxy.ServerIdentity) (*toolCatalogSync, *toolCatalogSync, *toolCatalogSync) {
	t.Helper()
	identity.McpServerID = catalogTestServerID
	logger := testenv.NewLogger(t)
	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	manager := NewProxyManager(
		logger,
		testenv.NewTracerProvider(t),
		testenv.NewMeterProvider(t),
		nil,
		nil,
		newCatalogTestEngine(t),
		nil,
		nil,
		nil,
		nil,
		store,
		nil,
		nil,
		nil,
		nil,
	)

	built := manager.BuildTarget(logger, identity, "https://upstream.example.com/mcp", nil, visibility, catalogTestOrgID, catalogTestProjectID, "", "", nil)
	var callCatalog, listCatalog, recorderCatalog *toolCatalogSync
	for _, interceptor := range built.ToolsCallRequestInterceptors {
		if authzInterceptor, ok := interceptor.(*ToolsCallAuthzInterceptor); ok {
			callCatalog = authzInterceptor.catalog
		}
	}
	for _, interceptor := range built.ToolsListResponseInterceptors {
		if filterInterceptor, ok := interceptor.(*ToolsListMCPConnectFilterInterceptor); ok {
			listCatalog = filterInterceptor.catalog
		}
		if recorderInterceptor, ok := interceptor.(*toolsListCatalogRecorderInterceptor); ok {
			recorderCatalog = recorderInterceptor.catalog
		}
	}
	return callCatalog, listCatalog, recorderCatalog
}

func TestToolsCallCatalog_RecordedToolDoesNotListUpstream(t *testing.T) {
	t.Parallel()

	// An entry with no behavior class is still recorded, so it must not trigger
	// a listing on every call.
	store := &fakeToolCatalogStore{catalog: map[string]string{"ping": ""}}
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		t.Fatal("a recorded tool must not list the upstream")
		return nil, nil
	})

	// Its class is unknown, so it could be destructive and the block on
	// destructive tools refuses it, without listing the upstream.
	require.Error(t, newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "ping")))
}

func TestToolsCallCatalog_TunnelReadOnlyRequiresLiveConfirmation(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"ping": authz.DispositionReadOnly}}
	read := &mcp.Tool{Name: "ping", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	for _, tools := range [][]*mcp.Tool{
		nil,
		{{Name: "ping"}},
		{destructiveTool("ping")},
		{read, read},
		{{Name: "ping", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(true)}}},
	} {
		catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
			return tools, nil
		})
		catalog.backend.TunneledMCPServerID = uuid.NewString()
		err := newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(WithReadOnlyTunnelCall(blockDestructiveContext(t)), newCatalogCall(t, "ping"))
		require.Error(t, err)
	}
	require.Empty(t, store.writes)
}

func TestToolsCallCatalog_TunnelRechecksIntentAndLiveGrants(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"ping": authz.DispositionIdempotent}}
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		return []*mcp.Tool{destructiveTool("ping")}, nil
	})
	catalog.backend.TunneledMCPServerID = uuid.NewString()
	interceptor := newAuthzInterceptor(t, store, catalog)
	ctx := blockDestructiveContext(t)
	// The stored disposition changed after gateway approval. A general grant
	// for the new disposition cannot turn read-only dispatch into a write.
	require.ErrorIs(t, interceptor.InterceptToolsCallRequest(WithReadOnlyTunnelCall(ctx), newCatalogCall(t, "ping")), errTunnelReadOnlyUnverified)
	// Ordinary calls must also pass the live destructive-tool block.
	require.ErrorContains(t, interceptor.InterceptToolsCallRequest(ctx, newCatalogCall(t, "ping")), "authorize live tunnel tool")
	require.Empty(t, store.writes)
}

func TestToolsCallCatalog_ToolMissingFromUpstreamIsRefused(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		return []*mcp.Tool{{Name: "other", InputSchema: map[string]any{}}}, nil
	})

	err := newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "invented"))

	var reject *proxy.RejectError
	require.ErrorAs(t, err, &reject)
	require.Equal(t, proxy.RejectCodeInvalidParams, reject.Code)
}

func TestToolsCallCatalog_FailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		listErr   error
		recordErr error
	}{
		{name: "upstream listing fails", listErr: errors.New("upstream down"), recordErr: nil},
		{name: "catalog write fails", listErr: nil, recordErr: errors.New("database down")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			store := &fakeToolCatalogStore{catalog: map[string]string{}, recordErr: tt.recordErr}
			catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
				return []*mcp.Tool{{Name: "search", InputSchema: map[string]any{}}}, tt.listErr
			})

			err := newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "search"))
			require.Error(t, err, "a tool the rules could not be checked against must not be called")
		})
	}
}

func TestToolsCallCatalog_InventedNamesAreBoundedByCooldown(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	var listings atomic.Int64
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		listings.Add(1)
		return nil, nil
	})
	now := time.Unix(1_700_000_000, 0)
	catalog.refreshes.now = func() time.Time { return now }
	ctx := blockDestructiveContext(t)

	for _, name := range []string{"a", "b", "c"} {
		_, err := catalog.callDisposition(ctx, newCatalogCall(t, name))
		require.ErrorIs(t, err, errToolNotOnUpstream)
	}
	require.EqualValues(t, 1, listings.Load(), "different names must share one listing within the cooldown")

	now = now.Add(toolCatalogRefreshCooldown)
	_, err := catalog.callDisposition(ctx, newCatalogCall(t, "d"))
	require.ErrorIs(t, err, errToolNotOnUpstream)
	require.EqualValues(t, 2, listings.Load())
}

func TestToolsCallCatalog_FailedRefreshStartsTheCooldown(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	var listings atomic.Int64
	var listErr atomic.Pointer[error]
	refused := errors.New("upstream unavailable")
	listErr.Store(&refused)
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		listings.Add(1)
		return []*mcp.Tool{{Name: "search", InputSchema: map[string]any{}}}, *listErr.Load()
	})
	now := time.Unix(1_700_000_000, 0)
	catalog.refreshes.now = func() time.Time { return now }
	ctx := blockDestructiveContext(t)

	_, err := catalog.callDisposition(ctx, newCatalogCall(t, "search"))
	require.ErrorIs(t, err, refused)
	require.EqualValues(t, 1, listings.Load())

	var repaired error
	listErr.Store(&repaired)
	_, err = catalog.callDisposition(ctx, newCatalogCall(t, "search"))
	require.ErrorIs(t, err, errToolCatalogRefreshUnavailable, "calls inside the cooldown after a failed refresh report a refresh failure rather than a missing tool")
	require.NotErrorIs(t, err, errToolNotOnUpstream)
	var reject *proxy.RejectError
	require.ErrorAs(t, err, &reject)
	require.Equal(t, proxy.RejectCodeInternalError, reject.Code)
	require.Contains(t, reject.Message, "cooldown")
	require.EqualValues(t, 1, listings.Load())

	now = now.Add(toolCatalogRefreshCooldown)
	_, err = catalog.callDisposition(ctx, newCatalogCall(t, "search"))
	require.NoError(t, err, "after the cooldown elapses, the listing runs and records the tool")
	require.EqualValues(t, 2, listings.Load())
}

func TestToolsCallCatalog_ConcurrentFailedRefreshesShareOneListing(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	release := make(chan struct{})
	var listings atomic.Int64
	refused := errors.New("upstream failed")
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		listings.Add(1)
		<-release
		return nil, refused
	})
	ctx := blockDestructiveContext(t)

	const callers = 5
	results := make(chan error, callers)
	for range callers {
		go func() {
			_, err := catalog.callDisposition(ctx, newCatalogCall(t, "search"))
			results <- err
		}()
	}

	require.Eventually(t, func() bool { return listings.Load() == 1 }, 5*time.Second, time.Millisecond)
	close(release)
	var refusedCount int
	for range callers {
		err := <-results
		if errors.Is(err, refused) {
			refusedCount++
			continue
		}
		require.ErrorIs(t, err, errToolCatalogRefreshUnavailable)
	}
	require.GreaterOrEqual(t, refusedCount, 1)
	require.EqualValues(t, 1, listings.Load())
}

func TestToolsCallCatalog_ConcurrentCallsShareOneListing(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	release := make(chan struct{})
	var listings atomic.Int64
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		listings.Add(1)
		<-release
		return []*mcp.Tool{{Name: "search", InputSchema: map[string]any{}}}, nil
	})
	ctx := blockDestructiveContext(t)

	const callers = 5
	results := make(chan error, callers)
	for range callers {
		go func() {
			_, err := catalog.callDisposition(ctx, newCatalogCall(t, "search"))
			results <- err
		}()
	}

	require.Eventually(t, func() bool { return listings.Load() == 1 }, 5*time.Second, time.Millisecond)
	close(release)
	for range callers {
		require.NoError(t, <-results, "every caller must see the tool the shared listing recorded")
	}
	require.EqualValues(t, 1, listings.Load())
}

func newListedResponse(t *testing.T, payload string) *proxy.ToolsListResponse {
	t.Helper()

	result := &mcp.ListToolsResult{}
	require.NoError(t, json.Unmarshal([]byte(payload), result))
	return &proxy.ToolsListResponse{
		RemoteMessage: &proxy.RemoteMessage{Message: &jsonrpc.Response{Result: json.RawMessage(payload)}},
		Result:        result,
	}
}

func TestToolsListCatalog_RecordsMissingToolsThenFilters(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"list_issues": authz.DispositionReadOnly}}
	interceptor := NewToolsListMCPConnectFilterInterceptor(newCatalogTestEngine(t), store, catalogTestServerID, catalogTestProjectID, testenv.NewLogger(t))
	interceptor.catalog = newCatalogSync(store, nil)

	resp := newListedResponse(t, `{"tools":[
		{"name":"list_issues","inputSchema":{"type":"object"}},
		{"name":"delete_repository","inputSchema":{"type":"object"},"annotations":{"destructiveHint":true,"readOnlyHint":false}}
	]}`)
	require.NoError(t, interceptor.InterceptToolsListResponse(blockDestructiveContext(t), resp))

	require.Len(t, resp.Result.Tools, 1, "the newly recorded destructive tool must be filtered in the same response")
	require.Equal(t, "list_issues", resp.Result.Tools[0].Name)

	require.Len(t, store.writes, 1)
	require.Len(t, store.writes[0], 1, "only the tool with no entry is written")
	written := store.writes[0][0]
	require.Equal(t, "delete_repository", written.ToolName)
	require.NotNil(t, written.ReadOnlyHint, "an explicit false must stay distinct from unset")
	require.False(t, *written.ReadOnlyHint)
}

func TestToolsListCatalog_OversizedPublicDiscoveryPreservesConsentInventory(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	catalog := newCatalogSync(store, nil)
	recorder := &toolsListCatalogRecorderInterceptor{catalog: catalog, logger: testenv.NewLogger(t)}
	resp := newListedResponse(t, `{"tools":[]}`)
	resp.Result.Tools = make([]*mcp.Tool, proxy.MaxUpstreamToolListSize+1)
	require.NoError(t, recorder.InterceptToolsListResponse(t.Context(), resp))
	require.Len(t, resp.Result.Tools, proxy.MaxUpstreamToolListSize+1)
	require.Empty(t, store.writes)
	require.ErrorContains(t, catalog.recordListed(t.Context(), resp), "tool limit")
}

func TestToolsListCatalog_NoWriteWhenEveryToolIsRecorded(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"list_issues": ""}}

	resp := newListedResponse(t, `{"tools":[{"name":"list_issues","inputSchema":{"type":"object"}}]}`)
	require.NoError(t, newCatalogSync(store, nil).recordListed(t.Context(), resp))
	require.Empty(t, store.writes)
}

func TestToolsListCatalog_WriteFailureRejectsTheListing(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}, recordErr: errors.New("database down")}
	interceptor := NewToolsListMCPConnectFilterInterceptor(newCatalogTestEngine(t), store, catalogTestServerID, catalogTestProjectID, testenv.NewLogger(t))
	interceptor.catalog = newCatalogSync(store, nil)

	resp := newListedResponse(t, `{"tools":[{"name":"delete_repository","inputSchema":{"type":"object"}}]}`)
	require.Error(t, interceptor.InterceptToolsListResponse(blockDestructiveContext(t), resp))
}

func TestToolsListCatalog_NullToolIsRejected(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{}}

	resp := newListedResponse(t, `{"tools":[null]}`)
	require.Error(t, newCatalogSync(store, nil).recordListed(t.Context(), resp))
	require.Empty(t, store.writes)
}

func TestToolsCallCatalog_PaddedToolNameReadsTheStoredRule(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"delete_repository": authz.DispositionDestructive}}
	catalog := newCatalogSync(store, func(context.Context, *http.Request) ([]*mcp.Tool, error) {
		t.Fatal("a recorded tool must not list the upstream")
		return nil, nil
	})

	err := newAuthzInterceptor(t, store, catalog).InterceptToolsCallRequest(blockDestructiveContext(t), newCatalogCall(t, "delete_repository "))
	require.Error(t, err, "a padded name must not get past a rule on the tool it spells")
}

func TestToolsListCatalog_BlankToolNameDoesNotWriteOnEveryListing(t *testing.T) {
	t.Parallel()

	store := &fakeToolCatalogStore{catalog: map[string]string{"list_issues": ""}}

	resp := newListedResponse(t, `{"tools":[{"name":"list_issues","inputSchema":{"type":"object"}},{"name":" ","inputSchema":{"type":"object"}}]}`)
	require.NoError(t, newCatalogSync(store, nil).recordListed(t.Context(), resp))
	require.Empty(t, store.writes)
}

func TestToolCatalogRefreshKey_SeparatesCallersWithoutAUserID(t *testing.T) {
	t.Parallel()

	base := &contextvalues.AuthContext{ActiveOrganizationID: catalogTestOrgID}
	first := contextvalues.WithAuthenticatedActor(t.Context(), base, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()))
	second := contextvalues.WithAuthenticatedActor(t.Context(), base, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()))

	require.NotEqual(t, toolCatalogRefreshKey(first, catalogTestServerID, ""), toolCatalogRefreshKey(second, catalogTestServerID, ""))
	require.NotEqual(t, toolCatalogRefreshKey(first, catalogTestServerID, "backend-a"), toolCatalogRefreshKey(first, catalogTestServerID, "backend-b"))
}

func TestPinCatalogListingTransport_IsolatesOuterOutcomeHooksAndProxyMutations(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(&listingUpstream{})
	t.Cleanup(upstream.Close)

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	unsafePolicy, err := guardian.NewUnsafePolicy(tracerProvider, nil)
	require.NoError(t, err)
	store := &fakeToolCatalogStore{catalog: map[string]string{}}
	manager := NewProxyManager(
		logger,
		tracerProvider,
		testenv.NewMeterProvider(t),
		nil,
		nil,
		newCatalogTestEngine(t),
		nil,
		nil,
		nil,
		nil,
		store,
		nil,
		nil,
		nil,
		nil,
	)

	built := manager.BuildTarget(
		logger,
		proxy.ServerIdentity{RemoteMCPServerID: "", TunneledMCPServerID: uuid.NewString(), McpServerID: catalogTestServerID, MetaMCPServerID: "meta-1"},
		upstream.URL,
		nil,
		mcpservers.VisibilityPrivate,
		catalogTestOrgID,
		catalogTestProjectID,
		"",
		"",
		nil,
	)
	built.GuardianPolicy = unsafePolicy

	// Pin the catalog listing transport before wrapping outer request-outcome hooks
	// and mutating live proxy fields, mirroring memberRoundTripper.RoundTrip.
	PinCatalogListingTransport(built)

	var outerInterceptorHits atomic.Int64
	built.UpstreamResponseInterceptor = func(context.Context, *http.Response) error {
		outerInterceptorHits.Add(1)
		return nil
	}
	built.UpstreamResponseRetryer = func(context.Context, *http.Response) (*proxy.UpstreamResponseRetry, error) {
		outerInterceptorHits.Add(1)
		return nil, nil
	}
	built.RemoteURL = "http://127.0.0.1:1/unreachable"

	var callCatalog *toolCatalogSync
	for _, interceptor := range built.ToolsCallRequestInterceptors {
		if authzInterceptor, ok := interceptor.(*ToolsCallAuthzInterceptor); ok {
			callCatalog = authzInterceptor.catalog
		}
	}
	require.NotNil(t, callCatalog)

	tools, err := callCatalog.listUpstream(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.NoError(t, err)
	require.Len(t, tools, 1)
	require.Equal(t, "protected", tools[0].Name)
	require.Zero(t, outerInterceptorHits.Load(), "cold catalog listing must not invoke outer gateway call outcome hooks")
}

func TestToolsCallCatalog_PaddedToolNameMatchesAToolNameBlock(t *testing.T) {
	t.Parallel()

	sessionID := "session_catalog"
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: catalogTestOrgID,
		UserID:               "user_catalog",
		SessionID:            &sessionID,
		AccountType:          "enterprise",
	})
	ctx = authztest.WithExactGrants(t, ctx,
		authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID}),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID, "tool": "delete_repository"}),
	)

	store := &fakeToolCatalogStore{catalog: map[string]string{"delete_repository": ""}}
	interceptor := newAuthzInterceptor(t, store, newCatalogSync(store, nil))

	require.Error(t, interceptor.InterceptToolsCallRequest(ctx, newCatalogCall(t, " delete_repository ")))
}
