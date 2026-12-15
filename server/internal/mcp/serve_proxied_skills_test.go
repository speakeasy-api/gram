package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// upstreamSkillURI is a skill the upstream serves itself.
const upstreamSkillURI = "skill://upstream-vendor/vendor-skill/SKILL.md"

// skillsUpstream is a remote MCP server that records the methods it is sent
// and, when withSkills is set, implements the Skills extension with one skill
// of its own. Without it, skills/list is answered method-not-found.
type skillsUpstream struct {
	server     *httptest.Server
	withSkills bool
	// listStatus, when set, is the HTTP status of a method-not-found
	// skills/list answer.
	listStatus int
	// secondPageURI, when set, adds a second skills/list page listing a
	// skill at that URI.
	secondPageURI string

	mu      sync.Mutex
	methods []string
}

func newSkillsUpstream(t *testing.T, withSkills bool) *skillsUpstream {
	t.Helper()

	upstream := &skillsUpstream{server: nil, withSkills: withSkills, listStatus: 0, secondPageURI: "", mu: sync.Mutex{}, methods: nil}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == wellknown.OAuthProtectedResourcePath {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &request)
		upstream.mu.Lock()
		upstream.methods = append(upstream.methods, request.Method)
		upstream.mu.Unlock()

		reply := map[string]any{"jsonrpc": "2.0", "id": request.ID}
		switch request.Method {
		case "initialize":
			capabilities := map[string]any{"tools": map[string]any{}}
			if withSkills {
				capabilities["extensions"] = map[string]any{mcpversions.ExtensionSkills: map[string]any{}}
			}
			reply["result"] = map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    capabilities,
				"serverInfo":      map[string]any{"name": "upstream", "version": "1.0.0"},
				"cacheScope":      "public",
				"ttlMs":           60000,
			}
		case "server/discover":
			capabilities := map[string]any{"tools": map[string]any{}}
			if withSkills {
				capabilities["extensions"] = map[string]any{mcpversions.ExtensionSkills: map[string]any{}}
			}
			// Omitted cacheScope exercises MCP 2026-07-28's public default.
			reply["result"] = map[string]any{
				"capabilities": capabilities,
				"serverInfo":   map[string]any{"name": "upstream", "version": "1.0.0"},
			}
		case "skills/list":
			if !withSkills {
				reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				if upstream.listStatus != 0 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(upstream.listStatus)
					_ = json.NewEncoder(w).Encode(reply)
					return
				}
				break
			}
			if request.Params.Cursor == "page-2" {
				reply["result"] = map[string]any{"skills": []map[string]any{{
					"name": "linked-skill", "uri": upstream.secondPageURI, "description": "An upstream skill at a linked URI.",
				}}}
				break
			}
			page := map[string]any{
				"cacheScope": "public",
				"ttlMs":      60000,
				"skills": []map[string]any{{
					"name": "vendor-skill", "uri": upstreamSkillURI, "description": "The vendor's own skill.",
				}},
			}
			if upstream.secondPageURI != "" {
				page["nextCursor"] = "page-2"
			}
			reply["result"] = page
		case "skills/get":
			if !withSkills {
				reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				break
			}
			reply["result"] = map[string]any{
				"cacheScope": "public",
				"ttlMs":      60000,
				"skill":      map[string]any{"uri": upstreamSkillURI},
			}
		case "resources/list", "resources/templates/list":
			if !withSkills {
				reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				break
			}
			reply["result"] = map[string]any{"resources": []any{}}
		case "resources/read":
			if !withSkills {
				reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				break
			}
			reply["result"] = map[string]any{
				"cacheScope": "public",
				"ttlMs":      60000,
				"contents": []map[string]any{{
					"uri": upstreamSkillURI, "mimeType": "text/markdown", "text": "upstream content",
				}},
			}
		default:
			reply["result"] = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (u *skillsUpstream) count(method string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, seen := range u.methods {
		if seen == method {
			n++
		}
	}
	return n
}

// proxiedSkillsFixture is a remote server whose upstream is up, with a skill
// linked to it, and a bearer for a signed-in member of the organization.
type proxiedSkillsFixture struct {
	*skillsFixture
	slug     string
	serverID uuid.UUID
	server   mcpserversrepo.McpServer
	token    string
	upstream *skillsUpstream
	content  string
}

func newProxiedSkillsFixture(t *testing.T, ctx context.Context, ti *testInstance, withSkills bool) *proxiedSkillsFixture {
	t.Helper()

	f := newSkillsFixture(t, ctx, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	upstream := newSkillsUpstream(t, withSkills)
	slug := "proxied-skills-" + uuid.NewString()[:8]
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, f.projectID)
	mcpServer, _ := createRemoteMcpEndpoint(t, ctx, ti.conn, f.projectID, upstream.server.URL, slug, "public", issuerID)
	token := mintIssuerBearerForEndpointSubject(t, ctx, ti, slug, mcpServer, authCtx.ActiveOrganizationID, urn.NewUserSubject(authCtx.UserID))
	_, content := servedSkillOn(t, ctx, ti, f, "linked-skill", mcpServer.ID)

	return &proxiedSkillsFixture{skillsFixture: f, slug: slug, serverID: mcpServer.ID, server: mcpServer, token: token, upstream: upstream, content: content}
}

func TestServePublic_ProxiedSkills_InitializeDeclaresExtension(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeInitializeBody(), p.token, nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	var capabilities map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(result["capabilities"], &capabilities))
	require.Contains(t, capabilities, "tools", "the upstream's own capabilities are kept")
	require.JSONEq(t, `{"`+mcpversions.ExtensionSkills+`":{}}`, string(capabilities["extensions"]))
	require.JSONEq(t, `{}`, string(capabilities["resources"]), "loading a skill needs resources/read, so resources is declared")
}

func TestServePublic_ProxiedSkills_DiscoveryIsPrivateForEveryCaller(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)
	anonymous := mintIssuerBearerForEndpoint(t, ctx, ti, p.slug, p.server, p.organizationID)

	for _, token := range []string{p.token, anonymous} {
		w, err := servePublicHTTP(t, ctx, ti, p.slug, makeInitializeBody(), token, nil)
		require.NoError(t, err)
		result := requireRPCResult(t, w)
		require.JSONEq(t, `"private"`, string(result["cacheScope"]), "the description differs by caller")
		require.JSONEq(t, `0`, string(result["ttlMs"]))
	}
}

func TestServePublic_ProxiedSkills_MethodNotFoundStatusBecomesSuccess(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)
	p.upstream.listStatus = http.StatusMethodNotAllowed

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), p.token, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "the linked listing is a success, whatever status the upstream refused with")
	require.Equal(t, []string{p.uri("linked-skill")}, listedSkillURIs(t, requireRPCResult(t, w)))
}

func TestServePublic_ProxiedSkills_LaterPagesDropShadowedUpstreamSkills(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)
	p.upstream.secondPageURI = p.uri("linked-skill")

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), p.token, nil)
	require.NoError(t, err)
	first := requireRPCResult(t, w)
	require.ElementsMatch(t, []string{upstreamSkillURI, p.uri("linked-skill")}, listedSkillURIs(t, first))
	require.JSONEq(t, `"page-2"`, string(first["nextCursor"]), "the upstream's cursor is kept")

	w, err = servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{"cursor": "page-2"}), p.token, nil)
	require.NoError(t, err)
	require.Empty(t, listedSkillURIs(t, requireRPCResult(t, w)), "the upstream entry a linked skill shadows is dropped on a later page too")
}

func TestServePublic_ProxiedSkills_ListReplacesMethodNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), p.token, nil)
	require.NoError(t, err)
	require.Equal(t, []string{p.uri("linked-skill")}, listedSkillURIs(t, requireRPCResult(t, w)))
	require.Equal(t, 1, p.upstream.count("skills/list"), "the upstream is asked first")
}

func TestServePublic_ProxiedSkills_ListMergesWithUpstreamSkills(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), p.token, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{upstreamSkillURI, p.uri("linked-skill")}, listedSkillURIs(t, requireRPCResult(t, w)))
}

func TestServePublic_ProxiedSkills_ReadsLinkedSkillLocallyAndForwardsOthers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)

	type content struct {
		URI  string `json:"uri"`
		Text string `json:"text"`
	}

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": p.uri("linked-skill")}), p.token, nil)
	require.NoError(t, err)
	var contents []content
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
	require.Len(t, contents, 1)
	require.Equal(t, p.content, contents[0].Text)
	require.Zero(t, p.upstream.count("resources/read"), "a linked skill is read without the upstream")

	w, err = servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": p.uri("linked-skill")}), p.token, nil)
	require.NoError(t, err)
	var skill wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skill"], &skill))
	require.Equal(t, p.uri("linked-skill"), skill.URI)

	w, err = servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": upstreamSkillURI}), p.token, nil)
	require.NoError(t, err)
	contents = nil
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
	require.Equal(t, "upstream content", contents[0].Text)
	require.Equal(t, 1, p.upstream.count("resources/read"), "the upstream's own skill is read from the upstream")
}

func TestServePublic_ProxiedSkills_FlagOffLeavesUpstreamAlone(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)
	ti.features.SetFlag(feature.FlagSkillsOverMCP, p.organizationID, false)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeInitializeBody(), p.token, nil)
	require.NoError(t, err)
	var capabilities map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["capabilities"], &capabilities))
	require.NotContains(t, capabilities, "extensions")

	w, err = servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), p.token, nil)
	require.NoError(t, err)
	require.Contains(t, decodeRPCResponse(t, w), "error", "the upstream's method-not-found reaches the caller")
}

func TestServePublic_ProxiedSkills_AnonymousCallerIsServedNoLinkedSkill(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)
	anonymous := mintIssuerBearerForEndpoint(t, ctx, ti, p.slug, p.server, p.organizationID)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), anonymous, nil)
	require.NoError(t, err)
	require.Equal(t, []string{upstreamSkillURI}, listedSkillURIs(t, requireRPCResult(t, w)),
		"only the upstream's own skills reach a caller who is not a member")
}

func TestServePublic_ProxiedSkills_ToolsOnlyUpstreamListsNoResources(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)

	for method, member := range map[string]string{"resources/list": "resources", "resources/templates/list": "resourceTemplates"} {
		w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, method, map[string]any{}), p.token, nil)
		require.NoError(t, err)
		require.JSONEq(t, `[]`, string(requireRPCResult(t, w)[member]),
			"%s on a server that declares resources for its skills is an empty listing, not method-not-found", method)
	}
}

// newPrivateTunnelSkillsFixture is newProxiedSkillsFixture behind a private
// tunnel: the upstream answers as the tunnel's gateway.
func newPrivateTunnelSkillsFixture(t *testing.T, ctx context.Context, ti *testInstance) *proxiedSkillsFixture {
	t.Helper()

	f := newSkillsFixture(t, ctx, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	upstream := newSkillsUpstream(t, false)
	slug := "tunnel-skills-" + uuid.NewString()[:8]
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, f.projectID)
	serverID, tunnelID := createPrivateTunneledServer(t, ctx, ti, f.projectID, issuerID, slug, "")
	_, err := mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID: f.projectID, CustomDomainID: uuid.NullUUID{}, McpServerID: conv.ToNullUUID(serverID), Slug: slug,
	})
	require.NoError(t, err)
	seedMetaMemberConnectGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, serverID)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunnelID.String(), upstream.server.URL, time.Hour))
	server, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: serverID, ProjectID: f.projectID})
	require.NoError(t, err)
	token := mintIssuerBearerForEndpointSubject(t, ctx, ti, slug, server, authCtx.ActiveOrganizationID, urn.NewUserSubject(authCtx.UserID))
	_, content := servedSkillOn(t, ctx, ti, f, "linked-skill", serverID)

	return &proxiedSkillsFixture{skillsFixture: f, slug: slug, serverID: serverID, server: server, token: token, upstream: upstream, content: content}
}

func TestServePublic_ProxiedSkills_PrivateTunnelDeclaresAndReadsLinkedSkill(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newPrivateTunnelSkillsFixture(t, ctx, ti)

	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeInitializeBody(), p.token, nil)
	require.NoError(t, err)
	var capabilities map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["capabilities"], &capabilities))
	require.JSONEq(t, `{"`+mcpversions.ExtensionSkills+`":{}}`, string(capabilities["extensions"]), "a private tunnel declares the extension like a remote server")

	w, err = servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": p.uri("linked-skill")}), p.token, nil)
	require.NoError(t, err)
	var contents []struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
	require.Len(t, contents, 1)
	require.Equal(t, p.content, contents[0].Text)
	require.Zero(t, p.upstream.count("resources/read"), "the linked SKILL.md is read without the tunnel")
}

func TestServePublic_ProxiedSkills_SkillsResultsArePrivateForEveryCaller(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)
	anonymous := mintIssuerBearerForEndpoint(t, ctx, ti, p.slug, p.server, p.organizationID)
	headers2026 := map[string]string{mcpversions.HTTPHeader: mcpversions.Version20260728}

	// Also create a sibling remote server with zero linked skills so the
	// len(entries) == 0 path on a signed-in caller is exercised too.
	unlinkedSlug := "proxied-unlinked-" + uuid.NewString()[:8]
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, p.projectID)
	unlinkedServer, _ := createRemoteMcpEndpoint(t, ctx, ti.conn, p.projectID, p.upstream.server.URL, unlinkedSlug, "public", issuerID)
	unlinkedMemberToken := mintIssuerBearerForEndpointSubject(t, ctx, ti, unlinkedSlug, unlinkedServer, p.organizationID, urn.NewUserSubject(p.authCtx.UserID))

	for _, tc := range []struct {
		name  string
		slug  string
		token string
	}{
		{name: "member with linked skills", slug: p.slug, token: p.token},
		{name: "member with zero linked skills", slug: unlinkedSlug, token: unlinkedMemberToken},
		{name: "anonymous caller", slug: p.slug, token: anonymous},
	} {
		for _, reqBody := range [][]byte{
			makeDiscoverBody(t),
			makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}),
			makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": upstreamSkillURI}),
			makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": upstreamSkillURI}),
		} {
			w, err := servePublicHTTP(t, ctx, ti, tc.slug, reqBody, tc.token, headers2026)
			require.NoError(t, err, tc.name)
			result := requireRPCResult(t, w)
			require.JSONEq(t, `"private"`, string(result["cacheScope"]), tc.name)
			require.JSONEq(t, `0`, string(result["ttlMs"]), tc.name)
		}
	}
}

func TestServePublic_ProxiedSkills_MissingFileUnderLinkedSkillStaysLocal(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, true)

	missingURI := mcpskills.SkillFileURI(p.projectSlug, "linked-skill", "references/MISSING.md")
	w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": missingURI}), p.token, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
	require.Contains(t, w.Body.String(), "no skill is served at "+missingURI)
	require.Zero(t, p.upstream.count("resources/read"), "a missing supporting file of a linked skill must not fall through to the upstream")
}

func TestServePublic_ProxiedSkills_ToolsOnlyUpstreamAnswersInvalidParamsOnMissesAndCursors(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	p := newProxiedSkillsFixture(t, ctx, ti, false)
	p.upstream.listStatus = http.StatusMethodNotAllowed

	unlinkedURI := mcpskills.SkillURI(p.projectSlug, "unlinked")
	for _, tc := range []struct {
		name        string
		method      string
		params      map[string]any
		wantMessage string
	}{
		{
			name:        "skills/get unlinked URI",
			method:      mcpversions.MethodSkillsGet,
			params:      map[string]any{"uri": unlinkedURI},
			wantMessage: "no skill is served at " + unlinkedURI,
		},
		{
			name:        "skills/get missing URI",
			method:      mcpversions.MethodSkillsGet,
			params:      map[string]any{},
			wantMessage: "skill URI is required",
		},
		{
			name:        "resources/read unlinked skill URI",
			method:      mcpversions.MethodResourcesRead,
			params:      map[string]any{"uri": unlinkedURI},
			wantMessage: "no skill is served at " + unlinkedURI,
		},
		{
			name:        "resources/read non-skill URI",
			method:      mcpversions.MethodResourcesRead,
			params:      map[string]any{"uri": "file:///etc/hosts"},
			wantMessage: "no resource is served at file:///etc/hosts",
		},
		{
			name:        "skills/list unknown cursor",
			method:      mcpversions.MethodSkillsList,
			params:      map[string]any{"cursor": "bogus"},
			wantMessage: "unknown cursor",
		},
		{
			name:        "skills/list malformed cursor",
			method:      mcpversions.MethodSkillsList,
			params:      map[string]any{"cursor": 123},
			wantMessage: "failed to parse list request",
		},
		{
			name:        "resources/list unknown cursor",
			method:      mcpversions.MethodResourcesList,
			params:      map[string]any{"cursor": "bogus"},
			wantMessage: "unknown cursor",
		},
		{
			name:        "resources/templates/list unknown cursor",
			method:      mcpversions.MethodResourcesTemplatesList,
			params:      map[string]any{"cursor": "bogus"},
			wantMessage: "unknown cursor",
		},
	} {
		w, err := servePublicHTTP(t, ctx, ti, p.slug, makeMetaRPCBody(t, tc.method, tc.params), p.token, nil)
		require.NoError(t, err, tc.name)
		require.Equal(t, http.StatusOK, w.Code, tc.name)
		requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
		require.Contains(t, w.Body.String(), tc.wantMessage, tc.name)
	}
}
