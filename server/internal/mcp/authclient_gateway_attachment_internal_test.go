package mcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// gatewayAttachmentKeyIssuer issued the agent's key; admittedAgentContext
	// names the same user as the key's authorizer.
	gatewayAttachmentKeyIssuer = "user_owner"

	// gatewayAttachmentLender attached their connection to the agent.
	gatewayAttachmentLender = "user_lender"
)

// gatewayAttachmentFixture is an agent on a gateway whose sign-in is not its
// member server's, holding an attachment keyed by the server's sign-in.
type gatewayAttachmentFixture struct {
	*enforcedCallerFixture

	// client is the member's one personal auth client.
	client uuid.UUID

	// gatewaySignIn is the sign-in the gateway admits callers through.
	gatewaySignIn uuid.UUID

	// agentID is the agent the connection is attached to.
	agentID uuid.UUID

	// connectionID is the lender's attached connection.
	connectionID uuid.UUID
}

func newGatewayAttachmentFixture(t *testing.T, pool *pgxpool.Pool) *gatewayAttachmentFixture {
	t.Helper()
	ctx := t.Context()
	f := newEnforcedCallerFixture(t, pool)
	client := f.adminClient(authClientTypeRemoteSession, validUUID(f.registration))
	f.attach()
	require.NoError(t, f.q.SetServerUserSessionIssuerFixture(ctx, authclientbackfill.SetServerUserSessionIssuerFixtureParams{UserSessionIssuerID: validUUID(f.signIn), ID: f.serverID}))
	gatewaySignIn := uuid.New()
	require.NoError(t, f.q.SeedUserSessionIssuerFixture(ctx, authclientbackfill.SeedUserSessionIssuerFixtureParams{ID: gatewaySignIn, ProjectID: validUUID(f.projectID), Slug: "gw-" + gatewaySignIn.String()[:8]}))

	fixtures := testrepo.New(pool)
	for _, user := range []string{gatewayAttachmentKeyIssuer, gatewayAttachmentLender} {
		require.NoError(t, fixtures.InsertUserFixture(ctx, testrepo.InsertUserFixtureParams{ID: user, Email: user + "@example.com", DisplayName: user}))
		require.NoError(t, fixtures.CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: f.orgID, UserID: pgtype.Text{String: user, Valid: true}}))
	}
	agent, err := agentsrepo.New(pool).CreateAgent(ctx, agentsrepo.CreateAgentParams{OrganizationID: f.orgID, OwnerUserID: gatewayAttachmentLender, ProjectID: validUUID(f.projectID), Name: "Attached agent"})
	require.NoError(t, err)

	lender := urn.NewUserSubject(gatewayAttachmentLender)
	f.connect(lender, "attached-token")
	sessions := remotesessionsrepo.New(pool)
	connection, err := sessions.GetActiveRemoteSessionInTenant(ctx, remotesessionsrepo.GetActiveRemoteSessionInTenantParams{
		ProjectID: f.projectID, OrganizationID: f.orgID, SubjectUrn: lender, RemoteSessionClientID: f.registration,
	})
	require.NoError(t, err)
	_, err = sessions.AttachPrincipalRemoteSessionBinding(ctx, remotesessionsrepo.AttachPrincipalRemoteSessionBindingParams{
		ProjectID: f.projectID, OrganizationID: f.orgID, PrincipalID: agent.ID, UserSessionIssuerID: f.signIn,
		RemoteSessionID: connection.ID, SubjectUrn: lender.String(),
	})
	require.NoError(t, err)

	return &gatewayAttachmentFixture{enforcedCallerFixture: f, client: client, gatewaySignIn: gatewaySignIn, agentID: agent.ID, connectionID: connection.ID}
}

// An attachment is keyed by its server's sign-in. An agent key on a gateway
// with a sign-in of its own is still served by the connection a member attached
// to it, not by the connection of whoever issued the key.
func TestAgentKeyOnAGatewayIsServedByItsAttachedConnection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// recorded gives the key a saved choice of the member's client.
		recorded bool
	}{
		{name: "without a recorded choice", recorded: false},
		{name: "with a recorded choice", recorded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, err := TestInfra.CloneTestDatabase(t, "mcp_agent_key_gateway_attachment")
			require.NoError(t, err)
			f := newGatewayAttachmentFixture(t, pool)
			f.connect(urn.NewUserSubject(gatewayAttachmentKeyIssuer), "issuer-token")

			ctx := admittedAgentContext(t, f.orgID, f.agentID)
			choices, err := f.service.newMemberChoices(ctx, &issuerGateAuthentication{
				endpoint: &ResolvedMcpEndpoint{ProjectID: f.projectID, OrganizationID: f.orgID, UserSessionIssuerID: f.gatewaySignIn},
				subject:  urn.NewAgentSubject(f.agentID),
			})
			require.NoError(t, err)
			if tc.recorded {
				recorded, err := upstreamclientsrepo.New(pool).RecordAuthClientChoice(t.Context(), upstreamclientsrepo.RecordAuthClientChoiceParams{
					CredentialKind: upstreamclients.CredentialKindAPIKey, CredentialID: choices.selector.credentialID, Source: upstreamclients.SelectionSourceAdmin,
					OrganizationID: f.orgID, AuthClientID: validUUID(f.client), McpServerID: f.serverID,
				})
				require.NoError(t, err)
				require.EqualValues(t, 1, recorded)
			}

			members := []metaMember{{serverID: f.serverID, projectID: f.projectID, slug: "member", backend: metaMemberBackendProxied}}
			choices.apply(ctx, testenv.NewLogger(t), members)
			require.NoError(t, members[0].upstreamUnavailable)
			require.Equal(t, gatewayAttachmentLender, members[0].authClient.connectionOwner)
			require.Equal(t, f.connectionID, members[0].authClient.attachedSession)

			tokens, err := choices.tokens(ctx, members[0])
			require.NoError(t, err)
			require.Equal(t, "attached-token", tokens[f.issuerID].Token)
		})
	}
}

// The attachment alone makes the member ready: whoever issued the key has no
// connection to infer it from.
func TestAgentKeyOnAGatewayInfersAMemberFromItsAttachedConnection(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_agent_key_gateway_attachment_inference")
	require.NoError(t, err)
	f := newGatewayAttachmentFixture(t, pool)

	choice, res, decided, err := f.service.newMemberChoice(admittedAgentContext(t, f.orgID, f.agentID), f.orgID, f.gatewaySignIn, urn.NewAgentSubject(f.agentID), consentAuthServer{id: f.serverID, projectID: f.projectID})
	require.NoError(t, err)
	require.True(t, decided)
	require.Equal(t, validUUID(f.client), choice)
	require.Equal(t, f.connectionID, res.attachedSession)
	require.Equal(t, f.signIn, res.attachmentIssuerID)
}

// A recheck that finds an attachment drops the authorizer an earlier check
// fell back to, so the token is read for the attachment's owner.
func TestPermissionRecheckReplacesTheAuthorizerWithAnAttachment(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_permission_recheck_attachment")
	require.NoError(t, err)
	f := newEnforcedCallerFixture(t, pool)
	client := f.adminClient(authClientTypeRemoteSession, validUUID(f.registration))
	agentID, session := uuid.New(), uuid.New()
	ctx := admittedAgentContext(t, f.orgID, agentID)
	lookup := &fakeAttachedConnections{conn: remotesessions.AttachedConnection{RemoteSessionID: session, OwnerUserID: gatewayAttachmentLender}, attached: false, err: nil, asked: nil}
	f.service.attachedConnections = lookup
	permit := authClientPermitRequest{
		OrganizationID: f.orgID, ProjectID: f.projectID, ServerID: f.serverID, ClientID: client, ClientType: authClientTypeRemoteSession, RegistrationID: validUUID(f.registration),
		CredentialKind: upstreamclients.CredentialKindAPIKey, CredentialID: uuid.New(), Subject: urn.NewAgentSubject(agentID), UserSessionIssuerID: f.signIn,
		ConnectionOwner: "", AttachedConsent: authz.AttachedConnectionConsent{},
	}
	res := gapResolution("")
	res.outcome, res.clientID, res.clientType = authClientResolved, client, authClientTypeRemoteSession

	res, err = f.service.checkAuthClientPermission(ctx, permit, res)
	require.NoError(t, err)
	require.Equal(t, gatewayAttachmentKeyIssuer, res.authorizerOwner)

	lookup.attached = true
	res, err = f.service.checkAuthClientPermission(ctx, permit, res)
	require.NoError(t, err)
	require.Equal(t, session, res.attachedSession)
	require.Equal(t, gatewayAttachmentLender, res.connectionOwner)
	require.Empty(t, res.authorizerOwner)
}
