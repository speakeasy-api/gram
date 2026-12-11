package mcp_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

const peopleOnlyDescription = "The organization gateway serves people only. Use a project gateway or connect to the server directly."

func requirePeopleOnlyRow(t *testing.T, row mcpconnectionattempts.Row, subject urn.SessionSubject) {
	t.Helper()
	require.Equal(t, "organization_gateway_people_only", row.SubReason)
	require.Equal(t, string(mcpconnectionattempts.WhoAdmin), row.WhoFixes)
	require.Equal(t, string(mcpconnectionattempts.OutcomeBlocked), row.Outcome)
	require.Equal(t, subject.String(), row.SubjectURN)
	meaning, ok := mcpconnectionattempts.MeaningOf(row.Reason)
	require.True(t, ok)
	require.Equal(t, "The organization gateway serves people only. It does not accept workloads or agents.", meaning.WhatHappened)
	require.Equal(t, "Use a project gateway or connect to the server directly.", meaning.WhatToDo)
	require.Equal(t, "The organization gateway serves people only, so Speakeasy refused this workload or agent.", meaning.WhatHappenedForAdmin)
}

func postWorkloadGrant(t *testing.T, ti *testInstance, endpoint *mcp.ResolvedMcpEndpoint, path, assertion, resource string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{}
	form.Set("grant_type", oauthwire.GrantTypeJWTBearer)
	form.Set("assertion", assertion)
	form.Set("resource", resource)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeToken(w, req, endpoint))
	return w
}

func requireTokenError(t *testing.T, w *httptest.ResponseRecorder, code, description string) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, map[string]string{"error": code, "error_description": description}, body)
}

// A workload asking the organization gateway for a token keeps the standard
// unsupported_grant_type and is told why. Nothing authenticates it there, so
// no row is written, even for an assertion that would verify.
func TestOrganizationGateway_WorkloadGrantRefusedWithoutARow(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	gateway := seedOrganizationGateway(t, f.ctx, f.ti)
	rec := mcpconnectionattemptstest.New(t)
	f.ti.service.SetConnectionRecorder(rec.Recorder)
	endpoint, err := f.ti.service.LoadResolvedMcpEndpointBySlug(f.ctx, testenv.NewLogger(t), gateway.organizationSlug, "mcp/gateway")
	require.NoError(t, err)
	resource := f.ti.serverURL.String() + "/mcp/gateway/" + gateway.organizationSlug
	path := "/mcp/gateway/" + gateway.organizationSlug + "/token"

	for _, assertion := range []string{"not-a-real-assertion", f.assertion(t, resource)} {
		w := postWorkloadGrant(t, f.ti, endpoint, path, assertion, resource)
		requireTokenError(t, w, "unsupported_grant_type", peopleOnlyDescription)
	}
	rec.RequireNothing()
	require.Empty(t, f.workloadSessions(t))
}

// mintGatewaySession mints a session token for the gateway, with its live session row when live.
func mintGatewaySession(t *testing.T, ti *testInstance, gateway organizationGatewayFixture, subject urn.SessionSubject, issuer string, live bool) string {
	t.Helper()
	audience := ti.serverURL.String() + "/mcp/gateway/" + gateway.organizationSlug
	if issuer == "" {
		issuer = audience
	}
	token, jti, err := usersessions.NewSigner("test-jwt-secret").Mint(usersessions.MintParams{Subject: subject, Audience: audience, Issuer: issuer, Lifetime: time.Hour})
	require.NoError(t, err)
	if live {
		persistTestUserSession(t, ti, gateway.issuerID, subject, jti)
	}
	return token
}

// A session another organization's sign-in issued is refused without naming its caller.
func TestOrganizationGateway_SessionOfAnotherSignInNamesNobody(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := seedOrganizationGateway(t, ctx, ti)
	setIssuerMode(t, ctx, ti, gateway.issuerID, "shared", "")
	workload := urn.NewWorkloadSubject(uuid.New(), "repo:elsewhere/deploy:ref:refs/heads/main")
	token := mintGatewaySession(t, ti, gateway, workload, ti.serverURL.String()+"/oauth/usi/"+uuid.NewString(), true)
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)

	_, err := serveOrganizationGatewayHTTP(t, t.Context(), ti, gateway.organizationSlug, token, listServersBody(t))
	requireOopsCode(t, err, oops.CodeUnauthorized)
	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidBearerToken)
	require.Empty(t, row.SubjectURN)
	require.Len(t, rec.Rows(), 1)
}

// A workload or agent calling the organization gateway keeps the challenge it got
// before, now with a reason, and is recorded under the people-only code. A
// credential from another organization gets the same answer and writes no row.
func TestOrganizationGateway_MachineCredentialRefusedAsPeopleOnly(t *testing.T) {
	t.Parallel()

	workloadIssuer, workloadExternal := uuid.New(), "repo:acme/deploy:ref:refs/heads/main"
	workload := urn.NewWorkloadSubject(workloadIssuer, workloadExternal)
	agentID := uuid.New()
	agent := urn.NewAgentSubject(agentID)
	cases := []struct {
		name      string
		principal *urn.Principal
		otherOrg  bool
		subject   urn.SessionSubject
		error     string
	}{
		{name: "workload principal credential", principal: new(urn.NewWorkloadPrincipal(workloadIssuer, workloadExternal)), otherOrg: false, subject: workload, error: ""},
		{name: "agent principal credential", principal: new(urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String())), otherOrg: false, subject: agent, error: ""},
		{name: "other organization's principal credential", principal: new(urn.NewWorkloadPrincipal(workloadIssuer, workloadExternal)), otherOrg: true, subject: workload, error: ""},
		{name: "workload session", principal: nil, otherOrg: false, subject: workload, error: `, error="invalid_token"`},
		{name: "agent session", principal: nil, otherOrg: false, subject: agent, error: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPService(t)
			gateway := seedOrganizationGateway(t, ctx, ti)
			authCtx := requireProjectAuthContext(t, ctx)
			setIssuerMode(t, ctx, ti, gateway.issuerID, "shared", "")
			token := mintGatewaySession(t, ti, gateway, tc.subject, ti.serverURL.String()+"/oauth/usi/"+gateway.issuerID.String(), true)
			if tc.principal != nil {
				organizationID, authorizer := authCtx.ActiveOrganizationID, ""
				if tc.otherOrg {
					organizationID = "other-org-" + uuid.NewString()
				}
				if tc.principal.Type == urn.PrincipalTypeAgent {
					authorizer = authCtx.UserID
				}
				var err error
				token, _, err = ti.principalCredentials.Mint(principalcredential.Credential{
					OrganizationID: organizationID, ProjectID: *authCtx.ProjectID,
					Principal: *tc.principal, AuthorizerUserID: authorizer,
				})
				require.NoError(t, err)
			}
			rec := mcpconnectionattemptstest.New(t)
			ti.service.SetConnectionRecorder(rec.Recorder)

			w, err := serveOrganizationGatewayHTTP(t, t.Context(), ti, gateway.organizationSlug, token, listServersBody(t))

			requireOopsCode(t, err, oops.CodeUnauthorized)
			require.Contains(t, err.Error(), peopleOnlyDescription)
			require.Equal(t, `Bearer resource_metadata="`+ti.serverURL.String()+`/.well-known/oauth-protected-resource/mcp/gateway/`+gateway.organizationSlug+`", scope="mcp:connect"`+tc.error+`, error_description="`+peopleOnlyDescription+`"`, w.Header().Get("WWW-Authenticate"))
			if tc.otherOrg {
				rec.RequireNothing()
				return
			}
			row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeOrganizationGatewayPeopleOnly)
			requirePeopleOnlyRow(t, row, tc.subject)
			require.Len(t, rec.Rows(), 1)
		})
	}
}

// A workload session whose row is gone keeps invalid_token, so its client gets a new grant.
func TestOrganizationGateway_DeletedWorkloadSessionKeepsInvalidToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := seedOrganizationGateway(t, ctx, ti)
	workload := urn.NewWorkloadSubject(uuid.New(), "repo:acme/deploy:ref:refs/heads/main")

	w, err := serveOrganizationGatewayHTTP(t, t.Context(), ti, gateway.organizationSlug, mintGatewaySession(t, ti, gateway, workload, "", false), listServersBody(t))

	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.Contains(t, w.Header().Get("WWW-Authenticate"), `error="invalid_token"`)
}

// A forged principal credential gets the same answer and writes no row.
func TestOrganizationGateway_ForgedPrincipalCredentialNotRecorded(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := seedOrganizationGateway(t, ctx, ti)
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"` + principalcredential.TokenType + `"}`))
	forged := header + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"workload"}`)) + ".c2ln"
	require.True(t, principalcredential.IsToken(forged))

	w, err := serveOrganizationGatewayHTTP(t, t.Context(), ti, gateway.organizationSlug, forged, listServersBody(t))

	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.Contains(t, w.Header().Get("WWW-Authenticate"), `error_description="`+peopleOnlyDescription+`"`)
	rec.RequireNothing()
}

// Guard: no endpoint Speakeasy builds lacks a workload session target, but if one
// did, the refusal names what is missing instead of blaming the assertion.
func TestWorkloadAssertionGrant_GuardEndpointWithoutTargetNamesWhatIsMissing(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	rec := mcpconnectionattemptstest.New(t)
	f.ti.service.SetConnectionRecorder(rec.Recorder)
	endpoint, err := f.ti.service.LoadResolvedMcpEndpointBySlug(f.ctx, testenv.NewLogger(t), f.fx.toolset.McpSlug.String, "mcp")
	require.NoError(t, err)
	endpoint.UserSessionIssuerID = uuid.Nil

	w := postWorkloadGrant(t, f.ti, endpoint, "/mcp/"+f.fx.toolset.McpSlug.String+"/token", f.assertion(t, f.advertisedIssuer), f.resource)

	requireTokenError(t, w, "invalid_grant", "This server cannot take workload sign-ins. Its Speakeasy record lacks the organization, project, sign-in settings or ID a workload session is tied to.")
	row := rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeEndpointNotAgentAddressable)
	require.Equal(t, "endpoint_not_agent_addressable", row.SubReason)
	require.Empty(t, f.workloadSessions(t))
}
