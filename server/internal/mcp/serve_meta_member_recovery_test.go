package mcp_test

import (
	"net/url"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestDirectGatewayMissingChoiceRecoveryTargetsOriginalGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	ti.service.manual = true // Keep the fixture from backfilling the missing choice.
	auth := requireProjectAuthContext(t, ctx)
	orgID, projectID := auth.ActiveOrganizationID, *auth.ProjectID

	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "member-recovery-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	const memberSlug = "source"
	const tool = memberSlug + "--tool_000"
	memberID := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, gateway.ID, "Source", memberSlug, 1, upstream.url)
	registration := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "recovery-"+uuid.NewString()[:8], "")
	subject := urn.NewUserSubject(mockidp.MockUserID)
	authClientID := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberID, registration, authz.AuthClientTypeRemoteSession, subject)
	insertQualifiedRemoteSessionToken(t, ctx, ti, issuer.ID, registration, subject, "fixture-token", upstream.url)

	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	require.Contains(t, callGatewayTool(t, ti, slug, connection.token, tool, map[string]any{}), "executed live")

	claims, err := usersessions.NewSigner("test-jwt-secret").Validate(connection.token, urn.NewUserSessionIssuer(issuer.ID).String())
	require.NoError(t, err)
	q := usersessionsrepo.New(ti.conn)
	policy, err := q.GetUserSessionPolicyByJTI(ctx, usersessionsrepo.GetUserSessionPolicyByJTIParams{UserSessionIssuerID: issuer.ID, Jti: claims.ID})
	require.NoError(t, err)
	choices := upstreamclientsrepo.New(ti.conn)
	selection := upstreamclientsrepo.GetAuthClientSelectionParams{
		OrganizationID: orgID, CredentialKind: upstreamclients.CredentialKindUserSession, CredentialID: policy.CredentialID,
		McpServerIds: []uuid.UUID{memberID}, TypedOnly: true,
	}
	selected, err := choices.GetAuthClientSelection(ctx, selection)
	require.NoError(t, err)
	require.Len(t, selected, 1, "consent should record the typed member choice")
	require.Equal(t, uuid.NullUUID{UUID: authClientID, Valid: true}, selected[0].AuthClientID)

	// Remove only the member choice; the session, upstream registration, and cached consent remain valid.
	require.NoError(t, q.SoftDeleteReconnectUpstreamChoices(ctx, usersessionsrepo.SoftDeleteReconnectUpstreamChoicesParams{
		OrganizationID: orgID,
		CredentialID:   policy.CredentialID,
		McpServerIds:   []uuid.UUID{memberID},
	}))

	requests := upstream.requests.Load()
	blocked := mustServeGatewayTool(t, ti, slug, connection.token, tool)
	blockedText, blockedError := metaToolResultText(t, decodeRPCResponse(t, blocked))
	require.True(t, blockedError, blockedText)
	require.Contains(t, blockedText, "Reconnect this gateway in your AI app to reauthorize it")
	require.NotContains(t, blockedText, "/connect/first-party")

	// Gateway admission did not grant the separate browser sign-in permission.
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, memberID.String())
	response := mustServeGatewayTool(t, ti, slug, connection.token, tool)
	text, isError := metaToolResultText(t, decodeRPCResponse(t, response))
	selected, err = choices.GetAuthClientSelection(ctx, selection)
	require.NoError(t, err)
	require.Empty(t, selected, "the request must not recreate this member's choice")
	require.True(t, isError, "%s", text)
	require.Equal(t, requests, upstream.requests.Load(), "recovery must not contact the upstream")

	link := regexp.MustCompile(`https?://[^\s]+/connect/first-party\?code_reconnect=[a-f0-9-]+`).FindString(text)
	require.NotEmpty(t, link, "expected a grant recovery URL in %q", text)
	recoveryURL, err := url.Parse(link)
	require.NoError(t, err)
	require.Equal(t, "/mcp/"+slug+"/connect/first-party", recoveryURL.Path)
	ticket, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+recoveryURL.Query().Get("code_reconnect"))
	require.NoError(t, err)
	require.True(t, ticket.FirstParty)
	require.Equal(t, issuer.ID, ticket.UserSessionIssuerID)
	require.NotNil(t, ticket.CodeReconnect)
	binding := ticket.CodeReconnect
	require.True(t, binding.Ticket)
	id, err := uuid.Parse(ticket.ID)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), id.Version())
	require.Equal(t, subject.ID, binding.UserID)
	require.Equal(t, memberSlug, binding.Server)
	require.Equal(t, memberID, binding.ServerID)
	require.Equal(t, policy.CredentialID, binding.CredentialID)
	require.Equal(t, connection.policy.Catalog.ID, binding.CatalogID)
	require.Equal(t, client.ClientID, binding.ClientID)

	// A second member offering the same registration at another resource
	// leaves the browser sign-in unable to tell the two apart, so the bound
	// link would never reach approval.
	sibling := newCatalogUpstream(t, 1)
	siblingID := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, gateway.ID, "Sibling", "sibling", 2, sibling.url)
	seedTypedSessionClient(t, ctx, ti, orgID, projectID, siblingID, registration, authz.AuthClientTypeRemoteSession, subject)
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, siblingID.String())
	response = mustServeGatewayTool(t, ti, slug, connection.token, tool)
	text, isError = metaToolResultText(t, decodeRPCResponse(t, response))
	require.True(t, isError, text)
	require.Contains(t, text, "Reconnect this gateway in your AI app to reauthorize it")
	require.NotContains(t, text, "/connect/first-party", "the browser sign-in can't place a registration shared across resources")
	_, err = metamcprepo.New(ti.conn).DeleteMetaMCPMembersByMCPServerID(ctx, metamcprepo.DeleteMetaMCPMembersByMCPServerIDParams{McpServerID: siblingID, ProjectID: projectID})
	require.NoError(t, err)

	remoteIssuer := clientRemoteIssuerID(t, ctx, ti.conn, projectID, orgID, registration)
	_, err = remotesessionsrepo.New(ti.conn).UpdateRemoteSessionIssuer(ctx, remotesessionsrepo.UpdateRemoteSessionIssuerParams{
		ID: remoteIssuer, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, AuthorizationEndpoint: pgtype.Text{Valid: true},
	})
	require.NoError(t, err)
	response = mustServeGatewayTool(t, ti, slug, connection.token, tool)
	text, isError = metaToolResultText(t, decodeRPCResponse(t, response))
	require.True(t, isError, text)
	require.Contains(t, text, "Reconnect this gateway in your AI app to reauthorize it")
	require.NotContains(t, text, "/connect/first-party", "browser OAuth cannot start even though the user may use this auth client")
}
