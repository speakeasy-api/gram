// serve_meta_read_only_execute_test.go verifies execute_read_only_tool: it
// runs member tools whose effective annotations classify them read-only and
// refuses every other tool before dispatch, on hosted and proxied members.
package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	variations_repo "github.com/speakeasy-api/gram/server/internal/variations/repo"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_HostedReadOnlyToolDispatches(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	slug := "meta-" + uuid.NewString()
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, slug, uuid.Nil)
	member := seedHostedMetaMember(t, ctx, ti, meta.ID, "hosted member", 1, mcpservers.VisibilityPublic, "alpha_tool")

	variationsRepo := variations_repo.New(ti.conn)
	group, err := variationsRepo.InitGlobalToolVariationsGroup(ctx, variations_repo.InitGlobalToolVariationsGroupParams{
		ProjectID:   *authCtx.ProjectID,
		Name:        "default-group",
		Description: conv.ToPGText("default group"),
	})
	require.NoError(t, err)
	_, err = variationsRepo.UpsertToolVariation(ctx, variations_repo.UpsertToolVariationParams{
		GroupID:      group,
		SrcToolUrn:   member.toolURNs["alpha_tool"],
		SrcToolName:  "alpha_tool",
		ReadOnlyHint: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)

	envelope := callMetaTool(t, ctx, ti, slug, "execute_read_only_tool", map[string]any{
		"name":      member.slug + "--alpha_tool",
		"arguments": map[string]any{},
	})

	// The fixture tool has no server URL, so reaching that failure proves the
	// read-only check let the call through to execution.
	text, isError := metaToolResultText(t, envelope)
	require.True(t, isError)
	require.Contains(t, text, "no server URL")
	require.NotContains(t, text, "not annotated read-only")
}

func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_HostedUnannotatedToolRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	slug := "meta-" + uuid.NewString()
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, slug, uuid.Nil)
	member := seedHostedMetaMember(t, ctx, ti, meta.ID, "hosted member", 1, mcpservers.VisibilityPublic, "alpha_tool")

	envelope := callMetaTool(t, ctx, ti, slug, "execute_read_only_tool", map[string]any{
		"name":      member.slug + "--alpha_tool",
		"arguments": map[string]any{},
	})

	text, isError := metaToolResultText(t, envelope)
	require.True(t, isError, "a refused tool is a member-scoped failure the agent can correct")
	require.Contains(t, text, `"alpha_tool" is not annotated read-only`)
	require.Contains(t, text, "execute_tool")
	require.NotContains(t, text, "no server URL", "the refusal must precede execution")
}

func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_ProxiedReadOnlyToolRuns(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	metaSlug, serverID, upstream, bearer := seedReadOnlyProxiedGateway(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, err := mcpserversrepo.New(ti.conn).AddMCPServerToolMetadata(ctx, mcpserversrepo.AddMCPServerToolMetadataParams{
		ProjectID:   *authCtx.ProjectID,
		McpServerID: serverID,
		Tools:       []byte(`[{"tool_name":"ping","read_only_hint":true}]`),
	})
	require.NoError(t, err)

	text, isError := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-a--ping"))
	require.False(t, isError, "a read-only member tool must run: %s", text)
	require.Contains(t, text, "pong from ping")
	upstream.requireToolCallAuth(t, "Bearer token-member-a", "the call reaches the member's upstream")
}

func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_ProxiedWriteToolRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	metaSlug, serverID, upstream, bearer := seedReadOnlyProxiedGateway(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, err := mcpserversrepo.New(ti.conn).AddMCPServerToolMetadata(ctx, mcpserversrepo.AddMCPServerToolMetadataParams{
		ProjectID:   *authCtx.ProjectID,
		McpServerID: serverID,
		Tools:       []byte(`[{"tool_name":"ping","read_only_hint":false,"destructive_hint":true}]`),
	})
	require.NoError(t, err)

	text, isError := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-a--ping"))
	require.True(t, isError)
	require.Contains(t, text, `"ping" is not annotated read-only`)
	require.Zero(t, upstream.requestCount(), "a refused call must not reach the member's upstream")
}

// A tool the catalog has never recorded has no annotations to trust.
func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_ProxiedUnrecordedToolRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	metaSlug, _, upstream, bearer := seedReadOnlyProxiedGateway(t, ctx, ti)

	text, isError := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-a--ping"))
	require.True(t, isError)
	require.Contains(t, text, `"ping" is not annotated read-only`)
	require.Zero(t, upstream.requestCount(), "a refused call must not reach the member's upstream")
}

// execute_tool keeps running a tool execute_read_only_tool refuses.
func TestServePublic_MetaEndpoint_ExecuteTool_RunsToolReadOnlyVariantRefuses(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	metaSlug, _, _, bearer := seedReadOnlyProxiedGateway(t, ctx, ti)

	text, isError := metaToolResultText(t, executeMetaTool(t, ti, metaSlug, bearer, "member-a--ping"))
	require.False(t, isError, "execute_tool must run any tool the caller may call: %s", text)
	require.Contains(t, text, "pong from ping")
}

// A private tunneled member records its tools into mcp_server_tool_metadata
// when described through the gateway, allowing execute_read_only_tool to run
// its read-only tools while refusing its mutating tools.
func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_TunneledMemberRecordsCatalogAndEnforcesReadOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	sharedIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaSlug := "meta-read-only-tunnel-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, sharedIssuerID)

	var lastListSession atomic.Value
	var changed atomic.Bool
	var toolCalls atomic.Int64
	var lastCallAuth atomic.Value
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent-read-only-1")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &req)

		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", uuid.NewString())
			result = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tunneled-upstream", "version": "1.0.0"},
			}
		case "tools/list":
			lastListSession.Store(r.Header.Get("Mcp-Session-Id"))
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "query_rows",
						"description": "Read rows",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": !changed.Load(), "destructiveHint": changed.Load()},
					},
					{
						"name":        "mutate_rows",
						"description": "Write rows",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
					},
				},
			}
		case "tools/call":
			if r.Header.Get(wire.HeaderTunnelAgentSession) != "agent-read-only-1" {
				t.Error("the call must target the agent that verified the tool")
			}
			if sid := r.Header.Get("Mcp-Session-Id"); sid == "" || sid != lastListSession.Load() {
				t.Error("the forwarded call must use the session that verified its annotations")
			}
			toolCalls.Add(1)
			lastCallAuth.Store(r.Header.Get("Authorization"))
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "rows from " + req.Params.Name}},
				"isError": false,
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(gatewayServer.Close)

	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunneledServer, err := tunneledmcprepo.New(ti.conn).CreateServer(ctx, tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          projectID,
		Name:               "meta-ro-tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunneledServer.ID.String(), gatewayServer.URL, time.Hour))

	memberIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	memberServerID, err := uuid.NewV7()
	require.NoError(t, err)
	memberServer, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  memberServerID,
		ProjectID:           projectID,
		Name:                conv.ToPGText("Tunneled Member"),
		Slug:                conv.ToPGText("member-tunnel"),
		EnvironmentID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID: uuid.NullUUID{UUID: memberIssuerID, Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID: uuid.NullUUID{UUID: tunneledServer.ID, Valid: true},
		ToolsetID:           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:          mcpservers.VisibilityPrivate,
	})
	require.NoError(t, err)
	_, err = metamcprepo.New(ti.conn).CreateMetaMCPMember(ctx, metamcprepo.CreateMetaMCPMemberParams{
		ProjectID:       projectID,
		MetaMcpServerID: meta.ID,
		McpServerID:     memberServer.ID,
		SortOrder:       0,
	})
	require.NoError(t, err)

	client := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-ro-tunnel-client", "")
	subject := createTestUser(t, ctx, ti, "meta-ro-tunnel-user-"+uuid.NewString())
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, meta.ID.String())
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, memberServer.ID.String())
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, client, subject, "token-tunnel-ro", "")

	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, memberServer.ID, client)
	typed := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberServer.ID, client, "remote_session", subject)
	require.NoError(t, remotesessions.RestampMCPServerRemoteSessionIssuers(ctx, ti.conn, orgID, projectID, []uuid.UUID{memberIssuerID}))
	bearer := mintMetaIssuerBearer(t, ti, metaSlug, sharedIssuerID, subject, metaServingChoice{organizationID: orgID, serverID: memberServer.ID, clientID: typed})

	// Before any tools/list has recorded the catalog, execute_read_only_tool refuses.
	unrecordedText, unrecordedErr := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-tunnel--query_rows"))
	require.True(t, unrecordedErr)
	require.Contains(t, unrecordedText, `"query_rows" is not annotated read-only`)
	require.Zero(t, toolCalls.Load())

	// Describing the tunneled member lists its tools through the proxy and
	// records their annotations in mcp_server_tool_metadata.
	describeBody := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "describe_tools",
		"arguments": map[string]any{"tools": []string{"member-tunnel--query_rows", "member-tunnel--mutate_rows"}},
	})
	describeResp, err := servePublicHTTP(t, t.Context(), ti, metaSlug, describeBody, bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, describeResp.Code, "describe_tools response: %s", describeResp.Body.String())
	_, describeIsError := metaToolResultText(t, decodeRPCResponse(t, describeResp))
	require.False(t, describeIsError)

	// Read-only tool now runs through execute_read_only_tool.
	readText, readIsError := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-tunnel--query_rows"))
	require.False(t, readIsError, "tunneled read-only tool must run: %s", readText)
	require.Contains(t, readText, "rows from query_rows")
	require.Equal(t, int64(1), toolCalls.Load())
	require.Equal(t, "Bearer token-tunnel-ro", lastCallAuth.Load())

	changed.Store(true)
	_, driftErr := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-tunnel--query_rows"))
	require.True(t, driftErr)
	require.Equal(t, int64(1), toolCalls.Load(), "a stale read-only hint must not authorize a call")

	// Destructive tool is still refused before reaching the tunneled upstream.
	writeText, writeIsError := metaToolResultText(t, executeReadOnlyMetaTool(t, ti, metaSlug, bearer, "member-tunnel--mutate_rows"))
	require.True(t, writeIsError)
	require.Contains(t, writeText, `"mutate_rows" is not annotated read-only`)
	require.Equal(t, int64(1), toolCalls.Load(), "refused write tool must not reach the tunneled upstream")
}

// A public tunneled gateway member skips private RBAC interceptors, yet gateway
// discovery (describe_tools) must still record its tool annotations so
// execute_read_only_tool can authorize its read-only tools.
func TestServePublic_MetaEndpoint_ExecuteReadOnlyTool_PublicTunneledMemberRecordsCatalogAndEnforcesReadOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	metaSlug := "meta-ro-pub-tunnel-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, uuid.Nil)

	var lastListSession atomic.Value
	var changed atomic.Bool
	var toolCalls atomic.Int64
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent-public-ro-1")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &req)

		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", uuid.NewString())
			result = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "public-tunneled-upstream", "version": "1.0.0"},
			}
		case "tools/list":
			lastListSession.Store(r.Header.Get("Mcp-Session-Id"))
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "query_rows",
						"description": "Read rows",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": !changed.Load(), "destructiveHint": changed.Load()},
					},
					{
						"name":        "mutate_rows",
						"description": "Write rows",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
					},
				},
			}
		case "tools/call":
			if r.Header.Get(wire.HeaderTunnelAgentSession) != "agent-public-ro-1" {
				t.Error("the call must target the agent that verified the tool")
			}
			if sid := r.Header.Get("Mcp-Session-Id"); sid == "" || sid != lastListSession.Load() {
				t.Error("the forwarded call must use the session that verified its annotations")
			}
			toolCalls.Add(1)
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "public rows from " + req.Params.Name}},
				"isError": false,
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(gatewayServer.Close)

	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunneledServer, err := tunneledmcprepo.New(ti.conn).CreateServer(ctx, tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          projectID,
		Name:               "meta-ro-pub-tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = tunneledmcprepo.New(ti.conn).UpdateServer(ctx, tunneledmcprepo.UpdateServerParams{
		Name:                       pgtype.Text{String: tunneledServer.Name, Valid: true},
		AllowPublic:                pgtype.Bool{Bool: true, Valid: true},
		ResourceIdentifier:         pgtype.Text{String: "", Valid: false},
		PublicRequestRatePerSecond: pgtype.Int4{Int32: 0, Valid: false},
		PublicRequestBurst:         pgtype.Int4{Int32: 0, Valid: false},
		ID:                         tunneledServer.ID,
		ProjectID:                  projectID,
	})
	require.NoError(t, err)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunneledServer.ID.String(), gatewayServer.URL, time.Hour))

	memberServerID, err := uuid.NewV7()
	require.NoError(t, err)
	memberServer, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    memberServerID,
		ProjectID:             projectID,
		Name:                  conv.ToPGText("Public Tunneled Member"),
		Slug:                  conv.ToPGText("public-tunnel"),
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:   uuid.NullUUID{UUID: tunneledServer.ID, Valid: true},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            mcpservers.VisibilityPublic,
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = metamcprepo.New(ti.conn).CreateMetaMCPMember(ctx, metamcprepo.CreateMetaMCPMemberParams{
		ProjectID:       projectID,
		MetaMcpServerID: meta.ID,
		McpServerID:     memberServer.ID,
		SortOrder:       0,
	})
	require.NoError(t, err)

	// Before discovery, execute_read_only_tool refuses because no catalog entry exists.
	unrecordedText, unrecordedErr := metaToolResultText(t, callMetaTool(t, ctx, ti, metaSlug, "execute_read_only_tool", map[string]any{
		"name":      "public-tunnel--query_rows",
		"arguments": map[string]any{},
	}))
	require.True(t, unrecordedErr)
	require.Contains(t, unrecordedText, `"query_rows" is not annotated read-only`)
	require.Zero(t, toolCalls.Load())

	// Gateway describe_tools lists the public tunneled member and records its annotations.
	_, describeIsError := metaToolResultText(t, callMetaTool(t, ctx, ti, metaSlug, "describe_tools", map[string]any{
		"tools": []string{"public-tunnel--query_rows", "public-tunnel--mutate_rows"},
	}))
	require.False(t, describeIsError)

	// Read-only tool now runs via execute_read_only_tool.
	readText, readIsError := metaToolResultText(t, callMetaTool(t, ctx, ti, metaSlug, "execute_read_only_tool", map[string]any{
		"name":      "public-tunnel--query_rows",
		"arguments": map[string]any{},
	}))
	require.False(t, readIsError, "public tunneled read-only tool must run: %s", readText)
	require.Contains(t, readText, "public rows from query_rows")
	require.Equal(t, int64(1), toolCalls.Load())

	changed.Store(true)
	_, driftErr := metaToolResultText(t, callMetaTool(t, ctx, ti, metaSlug, "execute_read_only_tool", map[string]any{
		"name":      "public-tunnel--query_rows",
		"arguments": map[string]any{},
	}))
	require.True(t, driftErr)
	require.Equal(t, int64(1), toolCalls.Load(), "a stale read-only hint must not authorize a public member call")

	// Mutating tool remains refused.
	writeText, writeIsError := metaToolResultText(t, callMetaTool(t, ctx, ti, metaSlug, "execute_read_only_tool", map[string]any{
		"name":      "public-tunnel--mutate_rows",
		"arguments": map[string]any{},
	}))
	require.True(t, writeIsError)
	require.Contains(t, writeText, `"mutate_rows" is not annotated read-only`)
	require.Equal(t, int64(1), toolCalls.Load())
}

// Canceling a gateway execute_tool request while a detached cold tool-catalog
// refresh is still in flight must not data-race on memberRoundTripper's
// stack-allocated outcome state when the catalog refresh completes afterward.
func TestServePublic_MetaEndpoint_DetachedCatalogRefreshDoesNotRaceCanceledCall(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	sharedIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaSlug := "meta-cancel-catalog-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, sharedIssuerID)

	listEntered := make(chan struct{})
	releaseList := make(chan struct{})
	listCompleted := make(chan struct{})
	var listCalls atomic.Int64
	var toolCalls atomic.Int64

	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent-detached-refresh-1")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)

		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "slow-catalog-tunnel", "version": "1.0.0"},
			}
		case "tools/list":
			if listCalls.Add(1) == 1 {
				close(listEntered)
				<-releaseList
				defer close(listCompleted)
			}
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "query_rows",
						"description": "Read rows",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": true},
					},
				},
			}
		case "tools/call":
			toolCalls.Add(1)
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "ok"}},
				"isError": false,
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(gatewayServer.Close)

	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunneledServer, err := tunneledmcprepo.New(ti.conn).CreateServer(ctx, tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          projectID,
		Name:               "meta-cancel-tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunneledServer.ID.String(), gatewayServer.URL, time.Hour))

	memberIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	memberServerID, err := uuid.NewV7()
	require.NoError(t, err)
	memberServer, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    memberServerID,
		ProjectID:             projectID,
		Name:                  conv.ToPGText("Slow Catalog Tunnel"),
		Slug:                  conv.ToPGText("slow-tunnel"),
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: memberIssuerID, Valid: true},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:   uuid.NullUUID{UUID: tunneledServer.ID, Valid: true},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            mcpservers.VisibilityPrivate,
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = metamcprepo.New(ti.conn).CreateMetaMCPMember(ctx, metamcprepo.CreateMetaMCPMemberParams{
		ProjectID:       projectID,
		MetaMcpServerID: meta.ID,
		McpServerID:     memberServer.ID,
		SortOrder:       0,
	})
	require.NoError(t, err)

	client := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-cancel-client", "")
	subject := createTestUser(t, ctx, ti, "meta-cancel-user-"+uuid.NewString())
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, meta.ID.String())
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, memberServer.ID.String())
	// A disposition block makes the cold listing necessary. Unrestricted
	// callers now skip discovery entirely.
	block := authz.NewSelector(authz.ScopeMCPBlockedConnect, memberServer.ID.String())
	block[authz.SelectorKeyDisposition] = authz.DispositionDestructive
	selectors, err := block.MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: orgID,
		PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID),
		Scope:          string(authz.ScopeMCPBlockedConnect),
		Selectors:      selectors,
	})
	require.NoError(t, err)
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, client, subject, "token-cancel-ro", "")

	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, memberServer.ID, client)
	typed := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberServer.ID, client, "remote_session", subject)
	require.NoError(t, remotesessions.RestampMCPServerRemoteSessionIssuers(ctx, ti.conn, orgID, projectID, []uuid.UUID{memberIssuerID}))
	bearer := mintMetaIssuerBearer(t, ti, metaSlug, sharedIssuerID, subject, metaServingChoice{organizationID: orgID, serverID: memberServer.ID, clientID: typed})

	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "execute_tool",
		"arguments": map[string]any{"name": "slow-tunnel--query_rows", "arguments": map[string]any{}},
	})
	callCtx, cancelCall := context.WithCancel(t.Context())
	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		_, _ = servePublicHTTP(t, callCtx, ti, metaSlug, body, bearer, nil)
	}()

	select {
	case <-listEntered:
	case <-callDone:
		cancelCall()
		close(releaseList)
		t.Fatal("call completed without starting catalog discovery")
	}
	cancelCall()
	<-callDone
	close(releaseList)
	<-listCompleted

	require.Zero(t, toolCalls.Load(), "canceled call must not forward tools/call upstream")
}

// seedReadOnlyProxiedGateway builds an issuer-gated gateway with one proxied
// member, member-a, serving a ping tool, and returns the gateway slug, the
// member's mcp_servers id, its upstream, and a bearer for a signed-in user.
func seedReadOnlyProxiedGateway(t *testing.T, ctx context.Context, ti *testInstance) (string, uuid.UUID, *recordingUpstream, string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaSlug := "meta-read-only-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, issuerID)

	upstream := newRecordingUpstream(t, "ping")
	serverID := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member A", "member-a", 0, upstream.url)

	client := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-read-only-a", "")
	subject := createTestUser(t, ctx, ti, "meta-read-only-user-"+uuid.NewString())
	insertQualifiedRemoteSessionToken(t, ctx, ti, issuerID, client, subject, "token-member-a", upstream.url)

	typed := seedTypedSessionClient(t, ctx, ti, orgID, projectID, serverID, client, "remote_session", subject)
	bearer := mintMetaIssuerBearer(t, ti, metaSlug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: serverID, clientID: typed})
	return metaSlug, serverID, upstream, bearer
}

// executeReadOnlyMetaTool drives execute_read_only_tool through the public
// HTTP surface and returns the decoded RPC response.
func executeReadOnlyMetaTool(t *testing.T, ti *testInstance, metaSlug, bearer, qualified string) map[string]json.RawMessage {
	t.Helper()

	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "execute_read_only_tool",
		"arguments": map[string]any{"name": qualified, "arguments": map[string]any{}},
	})
	resp, err := servePublicHTTP(t, t.Context(), ti, metaSlug, body, bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.Code, "execute_read_only_tool response: %s", resp.Body.String())
	return decodeRPCResponse(t, resp)
}
