package mcp_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestServePublic_StoredGatewayRolloutDoesNotChangePeople(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuerID := createOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)
	gatewaySlug := "person-stored-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, gatewaySlug, issuerID)
	memberSlug := "person-member-" + uuid.NewString()[:8]
	memberID := seedMetaMember(t, ctx, ti.conn, *authCtx.ProjectID, gateway.ID, "person member", memberSlug, 0, mcpservers.VisibilityPrivate)
	seedUserMCPConnectGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, authCtx.UserID, memberID.String())
	token := mintEndpointUserSession(t, ti, issuerID, gatewaySlug, urn.NewUserSubject(authCtx.UserID))
	body := makeMetaRPCBody(t, "tools/call", map[string]any{"name": "list_servers", "arguments": map[string]any{}})

	before, err := servePublicHTTP(t, ctx, ti, gatewaySlug, body, token, nil)
	require.NoError(t, err)
	after, err := servePublicHTTP(t, ctx, ti, gatewaySlug, body, token, nil)
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, before.Code, before.Body.String())
	require.Equal(t, before.Body.String(), after.Body.String())
	require.Contains(t, after.Body.String(), memberSlug)
}

func TestServePublic_StoredGatewayRejectsAgentKeyScopedToAnotherProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuerID := createOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)
	gatewaySlug := "cross-project-stored-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, gatewaySlug, issuerID)
	memberID := seedMetaMember(t, ctx, ti.conn, *authCtx.ProjectID, gateway.ID, "private member", "private-"+uuid.NewString()[:8], 0, mcpservers.VisibilityPrivate)
	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
		Name:           "Cross-project gateway agent " + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	seedUserMCPConnectGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, authCtx.UserID, memberID.String())
	seedPrincipalMCPConnectGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), memberID)
	token := mintAgentKeyForProject(t, ctx, ti, agent.ID, uuid.New(), memberID)

	_, err = servePublicHTTP(t, ctx, ti, gatewaySlug, makeInitializeBody(), token, nil)

	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestServePublic_StoredGatewayAgentPrincipalCredentialInitializes(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuerID := createOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)
	gatewaySlug := "principal-stored-" + uuid.NewString()
	createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, gatewaySlug, issuerID)
	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Name:           "Stored gateway principal " + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), authz.ScopeProjectRead, authCtx.ProjectID.String())
	token, _, err := ti.principalCredentials.Mint(principalcredential.Credential{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Principal:        urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()),
		AuthorizerUserID: authCtx.UserID,
	})
	require.NoError(t, err)

	w, err := servePublicHTTP(t, ctx, ti, gatewaySlug, makeInitializeBody(), token, nil)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestServePublic_StoredGatewayBoundWorkloadRequiresReachableMember(t *testing.T) {
	t.Parallel()
	f := newWorkloadGrantFixture(t)
	ctx := f.fixtureContext(t)
	issuerURL := f.sharedIssuer(t)

	allowedSlug := "bound-workload-stored-" + uuid.NewString()
	otherSlug := "other-workload-stored-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, f.ti.conn, f.fx.target.ProjectID, f.fx.orgID, allowedSlug, f.fx.target.UserSessionIssuerID)
	seedMetaMember(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, "private workload member", "private-"+uuid.NewString()[:8], 0, mcpservers.VisibilityPrivate)
	createMetaMcpEndpoint(t, ctx, f.ti.conn, f.fx.target.ProjectID, f.fx.orgID, otherSlug, f.fx.target.UserSessionIssuerID)
	allowedResource := strings.TrimSuffix(f.ti.serverURL.String(), "/") + "/mcp/" + allowedSlug
	target, ok, err := f.ti.service.WorkloadTokenTargetFor(t.Context(), allowedResource)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, issuerURL+"/token", target.TokenEndpoint)
	require.Equal(t, target.TokenEndpoint, target.Audience)
	require.Equal(t, allowedResource, target.Resource)

	recorder := mcpconnectionattemptstest.New(t)
	f.ti.service.SetConnectionRecorder(recorder.Recorder)
	form := issuerWorkloadForm(f.assertion(t, issuerURL))
	form.Set(oauthwire.ParamResource, allowedResource)
	tokenResponse := sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), form)
	require.Equal(t, http.StatusBadRequest, tokenResponse.Code, tokenResponse.Body.String())
	require.Equal(t, "invalid_grant", decodeSharedTokenResponse(t, tokenResponse).Error)
	row := recorder.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeNoServerAccess)
	require.Equal(t, "gateway_no_reachable_members", row.SubReason)
	require.Empty(t, f.workloadSessions(t), "a refused gateway-bound grant must not mint a session")

	seedMetaMember(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, "public workload member", "public-"+uuid.NewString()[:8], 1, mcpservers.VisibilityPublic)
	form.Set(oauthwire.ParamAssertion, f.assertion(t, issuerURL))
	tokenResponse = sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), form)
	require.Equal(t, http.StatusOK, tokenResponse.Code, tokenResponse.Body.String())
	bearer := decodeSharedTokenResponse(t, tokenResponse).AccessToken
	require.NotEmpty(t, bearer)

	allowed, err := servePublicHTTP(t, t.Context(), f.ti, allowedSlug, makeInitializeBody(), bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, allowed.Code, allowed.Body.String())

	_, err = servePublicHTTP(t, t.Context(), f.ti, otherSlug, makeInitializeBody(), bearer, nil)
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestServePublic_StoredGatewayBoundWorkloadWithoutMembersIsRefused(t *testing.T) {
	t.Parallel()
	f := newWorkloadGrantFixture(t)
	ctx := f.fixtureContext(t)
	issuerURL := f.sharedIssuer(t)
	gatewaySlug := "empty-bound-workload-" + uuid.NewString()
	createMetaMcpEndpoint(t, ctx, f.ti.conn, f.fx.target.ProjectID, f.fx.orgID, gatewaySlug, f.fx.target.UserSessionIssuerID)
	resource := strings.TrimSuffix(f.ti.serverURL.String(), "/") + "/mcp/" + gatewaySlug
	target, ok, err := f.ti.service.WorkloadTokenTargetFor(t.Context(), resource)
	require.NoError(t, err)
	require.True(t, ok, "discovery does not check member reachability")
	require.Equal(t, resource, target.Resource)
	form := issuerWorkloadForm(f.assertion(t, issuerURL))
	form.Set(oauthwire.ParamResource, resource)

	response := sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), form)

	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Equal(t, "invalid_grant", decodeSharedTokenResponse(t, response).Error)
	require.Empty(t, f.workloadSessions(t), "a gateway with no reachable member must not mint a session")
}

func TestServePublic_StoredGatewayIssuerWorkloadListsAdmittedMember(t *testing.T) {
	t.Parallel()
	f := newWorkloadGrantFixture(t)
	ctx := f.fixtureContext(t)
	issuerURL := f.sharedIssuer(t)

	gatewaySlug := "workload-stored-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, f.ti.conn, f.fx.target.ProjectID, f.fx.orgID, gatewaySlug, f.fx.target.UserSessionIssuerID)
	memberSlug := "workload-member-" + uuid.NewString()[:8]
	upstream := newRecordingUpstream(t, "ping")
	member := createMetaMemberWithVisibility(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, memberSlug, upstream.url, uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
	memberID := member.mcpServerID
	seedPrincipalMCPConnectGrant(t, ctx, f.ti, f.fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, f.agentID.String()), memberID)

	tokenResponse := sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), issuerWorkloadForm(f.assertion(t, issuerURL)))
	require.Equal(t, http.StatusOK, tokenResponse.Code, tokenResponse.Body.String())
	bearer := decodeSharedTokenResponse(t, tokenResponse).AccessToken
	require.NotEmpty(t, bearer)

	initialized, err := servePublicHTTP(t, t.Context(), f.ti, gatewaySlug, makeInitializeBody(), bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, initialized.Code, initialized.Body.String())

	w, err := servePublicHTTP(t, t.Context(), f.ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "list_servers",
		"arguments": map[string]any{},
	}), bearer, nil)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), memberSlug)

	call, err := servePublicHTTP(t, t.Context(), f.ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
		"name": "execute_tool",
		"arguments": map[string]any{
			"name": memberSlug + "--ping", "arguments": map[string]any{},
		},
	}), bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, call.Code, call.Body.String())
	text, isError := metaToolResultText(t, decodeRPCResponse(t, call))
	require.False(t, isError, text)
	require.Contains(t, text, "pong from ping")
	requireTelemetryRowCount(t, `gram_project_id = ?
		   AND event_source = 'tool_call'
		   AND meta_mcp_server_id = ?
		   AND toString(attributes.gram.authorization.actor.type) = 'agent'
		   AND toString(attributes.gram.authorization.actor.id) = ?
		   AND toString(attributes.gram.workload_issuer.id) = ?
		   AND toString(attributes.gram.workload.subject) = ?`,
		1, f.fx.target.ProjectID.String(), gateway.ID.String(), f.agentID.String(), f.issuerID.String(), f.subject)
}

func TestServePublic_StoredGatewayAgentListsOnlyAdmittedMembers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuerID := createOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)
	gatewaySlug := "agent-stored-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, gatewaySlug, issuerID)
	grantedSlug := "granted-" + uuid.NewString()[:8]
	deniedSlug := "denied-" + uuid.NewString()[:8]
	publicSlug := "public-" + uuid.NewString()[:8]
	upstream := newRecordingUpstream(t, "ping")
	granted := createMetaMemberWithVisibility(t, ctx, ti.conn, *authCtx.ProjectID, gateway.ID, grantedSlug, upstream.url, uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
	seedMetaMember(t, ctx, ti.conn, *authCtx.ProjectID, gateway.ID, "denied member", deniedSlug, 1, mcpservers.VisibilityPrivate)
	seedMetaMember(t, ctx, ti.conn, *authCtx.ProjectID, gateway.ID, "public member", publicSlug, 2, mcpservers.VisibilityPublic)
	grantedServerID := granted.mcpServerID

	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
		Name:           "Stored gateway agent " + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	seedUserMCPConnectGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, authCtx.UserID, grantedServerID.String())
	seedPrincipalMCPConnectGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), grantedServerID)
	token := mintAgentKey(t, ctx, ti, agent.ID, grantedServerID)

	w, err := servePublicHTTP(t, ctx, ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "list_servers",
		"arguments": map[string]any{},
	}), token, nil)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), grantedSlug)
	require.NotContains(t, w.Body.String(), deniedSlug)
	require.Contains(t, w.Body.String(), publicSlug)

	call, err := servePublicHTTP(t, ctx, ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
		"name": "execute_tool",
		"arguments": map[string]any{
			"name": grantedSlug + "--ping", "arguments": map[string]any{},
		},
	}), token, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, call.Code, call.Body.String())
	text, isError := metaToolResultText(t, decodeRPCResponse(t, call))
	require.False(t, isError, text)
	require.Contains(t, text, "pong from ping")
	requireTelemetryRowCount(t, `gram_project_id = ?
		   AND event_source = 'tool_call'
		   AND meta_mcp_server_id = ?
		   AND toString(attributes.gram.authorization.actor.type) = 'agent'
		   AND toString(attributes.gram.authorization.actor.id) = ?`,
		1, authCtx.ProjectID.String(), gateway.ID.String(), agent.ID.String())

	selectors, err := authz.NewSelector(authz.ScopeMCPConnect, grantedServerID.String()).MarshalJSON()
	require.NoError(t, err)
	removed, err := accessrepo.New(ti.conn).DeletePrincipalGrantByIdentity(ctx, accessrepo.DeletePrincipalGrantByIdentityParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		Scope:          string(authz.ScopeMCPConnect),
		Selectors:      selectors,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), removed)

	revoked, err := servePublicHTTP(t, ctx, ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "list_servers",
		"arguments": map[string]any{},
	}), token, nil)
	require.NoError(t, err)
	require.NotContains(t, revoked.Body.String(), grantedSlug)
	require.Contains(t, revoked.Body.String(), publicSlug)
}

func TestServePublic_StoredGatewayWorkloadListsOnlyAdmittedMembers(t *testing.T) {
	t.Parallel()
	f := newWorkloadGrantFixture(t)
	ctx := f.fixtureContext(t)
	issuerURL := f.sharedIssuer(t)

	gatewaySlug := "workload-filtered-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, f.ti.conn, f.fx.target.ProjectID, f.fx.orgID, gatewaySlug, f.fx.target.UserSessionIssuerID)
	grantedSlug := "granted-" + uuid.NewString()[:8]
	deniedSlug := "denied-" + uuid.NewString()[:8]
	publicSlug := "public-" + uuid.NewString()[:8]
	grantedUpstream := newRecordingUpstream(t, "ping")
	deniedUpstream := newRecordingUpstream(t, "secret")
	granted := createMetaMemberWithVisibility(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, grantedSlug, grantedUpstream.url, uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
	createMetaMemberWithVisibility(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, deniedSlug, deniedUpstream.url, uuid.NullUUID{}, 1, mcpservers.VisibilityPrivate)
	seedMetaMember(t, ctx, f.ti.conn, f.fx.target.ProjectID, gateway.ID, "public member", publicSlug, 2, mcpservers.VisibilityPublic)
	agentPrincipal := urn.NewPrincipal(urn.PrincipalTypeAgent, f.agentID.String())
	agentGrantID := seedPrincipalMCPConnectGrant(t, ctx, f.ti, f.fx.orgID, agentPrincipal, granted.mcpServerID)

	tokenResponse := sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), issuerWorkloadForm(f.assertion(t, issuerURL)))
	require.Equal(t, http.StatusOK, tokenResponse.Code, tokenResponse.Body.String())
	bearer := decodeSharedTokenResponse(t, tokenResponse).AccessToken
	require.NotEmpty(t, bearer)

	// callTool runs one gateway tool on the workload's session and decodes the
	// JSON-RPC response.
	callTool := func(name string, arguments map[string]any) map[string]json.RawMessage {
		w, err := servePublicHTTP(t, t.Context(), f.ti, gatewaySlug, makeMetaRPCBody(t, "tools/call", map[string]any{
			"name":      name,
			"arguments": arguments,
		}), bearer, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		return decodeRPCResponse(t, w)
	}
	// absentSlug names no server on the gateway, so its answers are the control
	// a concealed member's answers must match.
	absentSlug := "absent-" + uuid.NewString()[:8]
	// requireUnknownServer asserts the gateway refuses a call naming slug with
	// the JSON-RPC error it returns for a slug that names no server at all: the
	// whole error object matches, apart from the slug it echoes.
	requireUnknownServer := func(slug, name string, argumentsFor func(slug string) map[string]any) {
		rpc := callTool(name, argumentsFor(slug))
		require.Nil(t, rpc["result"], "%s must not return a result: %s", name, rpc["result"])

		var rpcError struct {
			Message string `json:"message"`
		}
		require.NoError(t, json.Unmarshal(rpc["error"], &rpcError), "%s: %s", name, rpc["error"])
		require.Equal(t, `unknown server "`+slug+`"; call list_servers to see available servers`, rpcError.Message, name)

		control := callTool(name, argumentsFor(absentSlug))
		require.Nil(t, control["result"], "%s must not return a result for an absent server: %s", name, control["result"])
		require.JSONEq(t, string(control["error"]), strings.ReplaceAll(string(rpc["error"]), slug, absentSlug), name)
	}
	describeServer := func(slug string) map[string]any { return map[string]any{"server": slug} }
	describeTools := func(slug string) map[string]any { return map[string]any{"tools": []string{slug + "--secret"}} }
	executeSecret := func(slug string) map[string]any {
		return map[string]any{"name": slug + "--secret", "arguments": map[string]any{}}
	}
	executePing := func(slug string) map[string]any {
		return map[string]any{"name": slug + "--ping", "arguments": map[string]any{}}
	}
	// requireListed asserts list_servers offers exactly the available slugs,
	// and that no member appears as hidden or unapproved instead.
	requireListed := func(available ...string) {
		text, isError := metaToolResultText(t, callTool(metamcp.ToolListServers, map[string]any{}))
		require.False(t, isError, text)

		var listed metamcp.ListServersResult
		require.NoError(t, json.Unmarshal([]byte(text), &listed), text)
		slugs := make([]string, 0, len(listed.Servers))
		for _, server := range listed.Servers {
			slugs = append(slugs, server.Slug)
		}
		require.ElementsMatch(t, available, slugs, text)
		require.Empty(t, listed.Hidden, text)
		require.Empty(t, listed.Unapproved, text)
	}

	// The agent's one grant admits its private member. The other private member
	// is in no bucket, and the public member is listed without any grant.
	requireListed(grantedSlug, publicSlug)

	executed, isError := metaToolResultText(t, callTool(metamcp.ToolExecuteTool, executePing(grantedSlug)))
	require.False(t, isError, executed)
	require.Contains(t, executed, "pong from ping")

	// Naming the ungranted private member directly gets the answer a slug that
	// names no server gets, without reaching its upstream: describe_server and
	// execute_tool refuse it as an unknown server, and describe_tools reports
	// its tool as not found without a schema.
	requireUnknownServer(deniedSlug, metamcp.ToolDescribeServer, describeServer)
	requireUnknownServer(deniedSlug, metamcp.ToolExecuteTool, executeSecret)
	describedTools, isError := metaToolResultText(t, callTool(metamcp.ToolDescribeTools, describeTools(deniedSlug)))
	require.False(t, isError, describedTools)
	require.JSONEq(t, `{"tools":[],"not_found":["`+deniedSlug+`--secret"]}`, describedTools)
	describedAbsent, isError := metaToolResultText(t, callTool(metamcp.ToolDescribeTools, describeTools(absentSlug)))
	require.False(t, isError, describedAbsent)
	require.JSONEq(t, describedAbsent, strings.ReplaceAll(describedTools, deniedSlug, absentSlug))
	require.Zero(t, deniedUpstream.requestCount(), "an ungranted private member's upstream must never be contacted")

	// Revoking the agent's grant removes the member on the same session, and
	// its upstream receives nothing more.
	access := accessrepo.New(f.ti.conn)
	_, err := access.DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{OrganizationID: f.fx.orgID, ID: agentGrantID})
	require.NoError(t, err)

	// The admitted call's success starts a detached protected-resource
	// metadata probe that may reach the upstream at any time, so it is left
	// out of the comparison. All other traffic, initialize and tools/list
	// included, is counted.
	grantedRequests := func() []recordedRequest {
		var requests []recordedRequest
		for _, request := range grantedUpstream.journal() {
			if request.httpMethod != http.MethodGet || request.path != wellknown.OAuthProtectedResourcePath {
				requests = append(requests, request)
			}
		}
		return requests
	}

	upstreamRequests := grantedRequests()
	require.NotEmpty(t, upstreamRequests, "the admitted call must have reached the upstream")
	requireListed(publicSlug)
	requireUnknownServer(grantedSlug, metamcp.ToolDescribeServer, describeServer)
	requireUnknownServer(grantedSlug, metamcp.ToolExecuteTool, executePing)
	require.Equal(t, upstreamRequests, grantedRequests(), "a member the agent lost must not be contacted")

	// Granting again restores the member, so the owner's grant is the only
	// thing the next revocation changes.
	seedPrincipalMCPConnectGrant(t, ctx, f.ti, f.fx.orgID, agentPrincipal, granted.mcpServerID)
	requireListed(grantedSlug, publicSlug)

	// The owner's policy narrows the agent's: with the agent still granted,
	// revoking the owner's connect grant removes the member too.
	ownerSelectors, err := authz.NewSelector(authz.ScopeMCPConnect, authz.WildcardResource).MarshalJSON()
	require.NoError(t, err)
	removed, err := access.DeletePrincipalGrantByIdentity(ctx, accessrepo.DeletePrincipalGrantByIdentityParams{
		OrganizationID: f.fx.orgID,
		PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, f.fx.userID),
		Scope:          string(authz.ScopeMCPConnect),
		Selectors:      ownerSelectors,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), removed)

	upstreamRequests = grantedRequests()
	requireListed(publicSlug)
	requireUnknownServer(grantedSlug, metamcp.ToolDescribeServer, describeServer)
	requireUnknownServer(grantedSlug, metamcp.ToolExecuteTool, executePing)
	require.Equal(t, upstreamRequests, grantedRequests(), "a member the owner lost must not be contacted")
}
