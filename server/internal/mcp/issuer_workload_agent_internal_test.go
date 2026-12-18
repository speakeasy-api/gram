package mcp

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/fixtures/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/mcpidentity"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// fakeIssuerWorkloadContext is a workload session minted for every MCP server
// of its issuer, admitted as agentID with owner as the agent's owner by an
// admission that reads nothing.
func fakeIssuerWorkloadContext(t *testing.T, orgID string, agentID uuid.UUID, owner string) (context.Context, urn.SessionSubject) {
	t.Helper()
	workloadIssuerID, external := uuid.New(), "claude-tag:channel"
	engine := authz.NewEngine(testenv.NewLogger(t), nil, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient(), authz.EngineOpts{
		AdmitWorkloadSession: func(context.Context, *pgxpool.Pool) (authz.WorkloadSessionAdmission, error) {
			return authz.WorkloadSessionAdmission{
				AgentPrincipal: urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()).String(),
				OwnerUserID:    owner,
			}, nil
		},
	})
	base := contextvalues.WithAuthenticatedActor(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: orgID}, urn.NewWorkloadPrincipal(workloadIssuerID, external))
	ctx, err := engine.AdmitWorkloadSession(base)
	require.NoError(t, err)
	return withWorkloadSessionReach(ctx, workloadSessionReachIssuer), urn.NewWorkloadSubject(workloadIssuerID, external)
}

// issuerWorkloadContext is a workload session minted for every MCP server of
// its issuer, assigned agentID, admitted from the database as the issuer gate
// admits one. The service decides auth client use with the production
// mandatory check, against the agent's and its owner's live policy: each may
// use any auth client. The owner is granted nothing else, project:read
// included, since serving the agent needs nothing more of them.
func issuerWorkloadContext(t *testing.T, f *enforcedCallerFixture, agentID uuid.UUID, owner string) (context.Context, urn.SessionSubject) {
	t.Helper()
	ctx, subject, _ := issuerWorkloadAssignment(t, f, agentID, owner)
	return ctx, subject
}

// issuerWorkloadAssignment is issuerWorkloadContext that also returns the
// workload's agent assignment.
func issuerWorkloadAssignment(t *testing.T, f *enforcedCallerFixture, agentID uuid.UUID, owner string) (context.Context, urn.SessionSubject, uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	pool := f.service.db
	workloadIssuerID, err := testrepo.New(pool).CreateWorkloadIssuerFixture(ctx, testrepo.CreateWorkloadIssuerFixtureParams{
		OrganizationID: f.orgID, ProjectID: uuid.NullUUID{}, Name: "claude-tag-" + uuid.NewString()[:8],
		Issuer: "https://workload.example.com/" + uuid.NewString(), JwksUri: "https://workload.example.com/jwks",
	})
	require.NoError(t, err)
	external := "claude-tag:channel"
	assignmentID, err := fixturerepo.New(pool).CreateWorkloadAgentAssignment(ctx, fixturerepo.CreateWorkloadAgentAssignmentParams{OrganizationID: f.orgID, WorkloadIssuerID: workloadIssuerID, Subject: external, AgentID: agentID})
	require.NoError(t, err)
	grant := func(principal urn.Principal, scope authz.Scope, resourceID string) {
		selectors, err := authz.NewSelector(scope, resourceID).MarshalJSON()
		require.NoError(t, err)
		_, err = accessrepo.New(pool).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{OrganizationID: f.orgID, PrincipalUrn: principal, Scope: string(scope), Selectors: selectors})
		require.NoError(t, err)
	}
	grant(urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()), authz.ScopeMCPAuth, authz.WildcardResource)
	grant(urn.NewPrincipal(urn.PrincipalTypeUser, owner), authz.ScopeMCPAuth, authz.WildcardResource)

	engine := authz.NewEngine(testenv.NewLogger(t), pool, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient(), authz.EngineOpts{
		AdmitWorkloadSession: runtimepolicy.AdmitWorkloadSession,
	})
	f.service.authz = engine
	f.service.authClientPermitter = nil
	f.service.authClientRefusals = newOnceLog()

	actor := urn.NewWorkloadPrincipal(workloadIssuerID, external)
	authCtx := &contextvalues.AuthContext{ActiveOrganizationID: f.orgID}
	base := contextvalues.WithPrincipalCredentialAuthorization(ctx, authCtx, actor, contextvalues.PrincipalCredential{AuthorizerUserID: "", DelegatedGrants: nil, DelegatedGrantsVersion: 0, DerivesPolicyAtAdmission: true})
	admitted, err := engine.AdmitWorkloadSession(base)
	require.NoError(t, err)
	subject := urn.NewWorkloadSubject(workloadIssuerID, external)
	// As the issuer gate stamps it. No session row backs it: a session for
	// every server of the issuer reads no stored choice.
	admitted = mcpidentity.NewValidatorBoundary().StampValidatedWorkloadSession(admitted, validatedSessionProof(t, subject), agentID)
	return withWorkloadSessionReach(admitted, workloadSessionReachIssuer), subject, assignmentID
}

// seedMember seeds user as a member of the fixture's organization.
func (f *enforcedCallerFixture) seedMember(user string) {
	f.t.Helper()
	ctx := f.t.Context()
	fixtures := testrepo.New(f.service.db)
	require.NoError(f.t, fixtures.InsertUserFixture(ctx, testrepo.InsertUserFixtureParams{ID: user, Email: user + "@example.com", DisplayName: user}))
	require.NoError(f.t, fixtures.CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: f.orgID, UserID: pgtype.Text{String: user, Valid: true}}))
}

// agentOwnedBy creates an agent the member owner owns.
func (f *enforcedCallerFixture) agentOwnedBy(owner string) uuid.UUID {
	f.t.Helper()
	agent, err := agentsrepo.New(f.service.db).CreateAgent(f.t.Context(), agentsrepo.CreateAgentParams{OrganizationID: f.orgID, OwnerUserID: owner, ProjectID: validUUID(f.projectID), Name: "Claude Tag agent " + uuid.NewString()[:8]})
	require.NoError(f.t, err)
	return agent.ID
}

// attachTo attaches the fixture's lender connection to agentID under the
// server's sign-in.
func (f *gatewayAttachmentFixture) attachTo(agentID uuid.UUID) {
	f.t.Helper()
	_, err := remotesessionsrepo.New(f.service.db).AttachPrincipalRemoteSessionBinding(f.t.Context(), remotesessionsrepo.AttachPrincipalRemoteSessionBindingParams{
		ProjectID: f.projectID, OrganizationID: f.orgID, PrincipalID: agentID, UserSessionIssuerID: f.signIn,
		RemoteSessionID: f.connectionID, SubjectUrn: urn.NewUserSubject(gatewayAttachmentLender).String(),
	})
	require.NoError(f.t, err)
}

func (f *enforcedCallerFixture) staticClient(value string) uuid.UUID {
	f.t.Helper()
	id := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	f.copyHeader(id, "X-Api-Key", false, false, text(value), pgtype.Text{})
	return id
}

// Only a workload session minted for every server of its issuer is served as
// its agent; every other caller keeps its own path.
func TestIssuerWorkloadAgent(t *testing.T) {
	t.Parallel()

	orgID, agentID := "org_"+uuid.NewString(), uuid.New()
	endpoint := &ResolvedMcpEndpoint{OrganizationID: orgID}
	ctx, workload := fakeIssuerWorkloadContext(t, orgID, agentID, "user_owner")

	got, ok := issuerWorkloadAgent(ctx, endpoint, workload)
	require.True(t, ok)
	require.Equal(t, agentID, got)

	_, ok = issuerWorkloadAgent(withWorkloadSessionReach(ctx, workloadSessionReachResource), endpoint, workload)
	require.False(t, ok, "a per-server workload session keeps the choices issuance decided")
	_, ok = issuerWorkloadAgent(ctx, &ResolvedMcpEndpoint{OrganizationID: "org_other"}, workload)
	require.False(t, ok, "another organization's endpoint")
	_, ok = issuerWorkloadAgent(ctx, endpoint, urn.NewWorkloadSubject(uuid.New(), "someone-else"))
	require.False(t, ok, "a subject that is not the authenticated workload")
	_, ok = issuerWorkloadAgent(ctx, endpoint, urn.NewUserSubject("user_1"))
	require.False(t, ok, "a person")
	_, ok = issuerWorkloadAgent(admittedAgentContext(t, orgID, agentID), endpoint, urn.NewAgentSubject(agentID))
	require.False(t, ok, "an agent key keeps its own path")
	unadmitted := withWorkloadSessionReach(contextvalues.WithAuthenticatedActor(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: orgID}, urn.NewWorkloadPrincipal(uuid.New(), "x")), workloadSessionReachIssuer)
	_, ok = issuerWorkloadAgent(unadmitted, endpoint, workload)
	require.False(t, ok, "a workload no admission assigned an agent")
}

// On a server's own endpoint, an issuer-wide workload session is served as
// its agent, decided by the production auth client check: a shared
// credential's headers, or the connection the agent's owner attached to it.
// A connection another member attached is refused, as is the owner's own
// connection when nothing is attached, and a server no single credential
// serves is refused as it is for an agent key.
func TestIssuerWorkloadDirectServerIsServedAsItsAgent(t *testing.T) {
	t.Parallel()

	t.Run("a shared static credential", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_direct_static")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		clientID := f.staticClient("shared-value")
		f.seedMember("user_owner")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		authentication := f.authentication(workload)
		_, selected, err := f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		require.NoError(t, err)
		require.True(t, selected)
		require.NotNil(t, authentication.authClient)
		require.Equal(t, clientID, authentication.authClient.clientID)
		require.True(t, authentication.chosenNoAuth, "a headers-only client sends its own headers")
		require.Equal(t, "shared-value", authentication.authClient.headers[0].StaticValue)
	})

	t.Run("the connection its owner attached to the agent", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_direct_attached")
		require.NoError(t, err)
		f := newGatewayAttachmentFixture(t, pool)
		ctx, workload := issuerWorkloadContext(t, f.enforcedCallerFixture, f.agentID, gatewayAttachmentLender)

		authentication := f.authentication(workload)
		choice, selected, err := f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		require.NoError(t, err)
		require.True(t, selected)
		require.Equal(t, validUUID(f.registration), choice.clientID)
		require.Len(t, authentication.agentKeyClients, 1)
		require.Equal(t, f.connectionID, authentication.agentKeyClients[0].connection.attachedSession)

		tokens, err := f.service.resolveAccessTokens(ctx, authentication, false)
		require.NoError(t, err)
		require.Equal(t, "attached-token", tokens[f.issuerID].Token)
	})

	t.Run("a connection another member attached is refused", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_direct_lent")
		require.NoError(t, err)
		f := newGatewayAttachmentFixture(t, pool)
		agentID := f.agentOwnedBy(gatewayAttachmentKeyIssuer)
		f.attachTo(agentID)
		ctx, workload := issuerWorkloadContext(t, f.enforcedCallerFixture, agentID, gatewayAttachmentKeyIssuer)

		authentication := f.authentication(workload)
		_, _, err = f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeForbidden, shareable.Code, "no grant authorizes another user's connection")
		require.Empty(t, authentication.agentKeyClients)
	})

	t.Run("an owner's own connection is not the agent's", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_direct_unattached")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		f.adminClient(authClientTypeRemoteSession, validUUID(f.registration))
		f.attach()
		f.seedMember("user_owner")
		f.connect(urn.NewUserSubject("user_owner"), "owner-token")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		authentication := f.authentication(workload)
		_, _, err = f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		require.Error(t, err, "nothing is attached to the agent")
		require.Empty(t, authentication.agentKeyClients)
	})

	t.Run("several shared credentials keep the refusal", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_direct_ambiguous")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		f.staticClient("one")
		f.staticClient("two")
		f.seedMember("user_owner")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		authentication := f.authentication(workload)
		_, _, err = f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		// The refusal an agent key gets for the same server.
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeForbidden, shareable.Code)
		require.False(t, authentication.chosenNoAuth, "it is never dialed anonymously")
		require.Empty(t, authentication.agentKeyClients)
	})
}

// On a gateway, an issuer-wide workload session's members are served as its
// agent's, through each member's own sign-in, as an agent key's are, decided by
// the production auth client check.
func TestIssuerWorkloadGatewayMembersAreServedAsItsAgent(t *testing.T) {
	t.Parallel()

	member := func(serverID, projectID uuid.UUID) []metaMember {
		return []metaMember{{serverID: serverID, projectID: projectID, slug: "member", backend: metaMemberBackendProxied}}
	}
	gateway := func(f *enforcedCallerFixture, signIn uuid.UUID, workload urn.SessionSubject) *issuerGateAuthentication {
		return &issuerGateAuthentication{endpoint: &ResolvedMcpEndpoint{ProjectID: f.projectID, OrganizationID: f.orgID, UserSessionIssuerID: signIn}, subject: workload}
	}

	t.Run("a shared static credential", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_gateway_static")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		clientID := f.staticClient("shared-value")
		f.seedMember("user_owner")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		choices, err := f.service.newMemberChoices(ctx, gateway(f, f.signIn, workload))
		require.NoError(t, err)
		require.True(t, choices.unchosen, "no stored choice is read")
		members := member(f.serverID, f.projectID)
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.NoError(t, members[0].upstreamUnavailable)
		require.Equal(t, clientID, members[0].authClient.clientID)
		require.True(t, members[0].upstreamNoAuth, "a headers-only client sends its own headers")
	})

	t.Run("the connection its owner attached to the agent", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_gateway_attached")
		require.NoError(t, err)
		f := newGatewayAttachmentFixture(t, pool)
		ctx, workload := issuerWorkloadContext(t, f.enforcedCallerFixture, f.agentID, gatewayAttachmentLender)

		// The gateway signs in through its own sign-in; the attachment is
		// keyed by the member server's.
		choices, err := f.service.newMemberChoices(ctx, gateway(f.enforcedCallerFixture, f.gatewaySignIn, workload))
		require.NoError(t, err)
		members := member(f.serverID, f.projectID)
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.NoError(t, members[0].upstreamUnavailable)
		require.Equal(t, gatewayAttachmentLender, members[0].authClient.connectionOwner)
		require.Equal(t, f.connectionID, members[0].authClient.attachedSession)

		tokens, err := choices.tokens(ctx, members[0])
		require.NoError(t, err)
		require.Equal(t, "attached-token", tokens[f.issuerID].Token)
	})

	t.Run("a connection another member attached is refused", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_gateway_lent")
		require.NoError(t, err)
		f := newGatewayAttachmentFixture(t, pool)
		agentID := f.agentOwnedBy(gatewayAttachmentKeyIssuer)
		f.attachTo(agentID)
		ctx, workload := issuerWorkloadContext(t, f.enforcedCallerFixture, agentID, gatewayAttachmentKeyIssuer)

		choices, err := f.service.newMemberChoices(ctx, gateway(f.enforcedCallerFixture, f.gatewaySignIn, workload))
		require.NoError(t, err)
		members := member(f.serverID, f.projectID)
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.Error(t, members[0].upstreamUnavailable, "no grant authorizes another user's connection")
		_, err = choices.tokens(ctx, members[0])
		require.Error(t, err)
	})

	t.Run("an owner's own connection is not the agent's", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_gateway_unattached")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		f.adminClient(authClientTypeRemoteSession, validUUID(f.registration))
		f.attach()
		f.seedMember("user_owner")
		f.connect(urn.NewUserSubject("user_owner"), "owner-token")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		choices, err := f.service.newMemberChoices(ctx, gateway(f, f.signIn, workload))
		require.NoError(t, err)
		members := member(f.serverID, f.projectID)
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.Error(t, members[0].upstreamUnavailable, "nothing is attached to the agent")
	})

	t.Run("several shared credentials keep the refusal", func(t *testing.T) {
		t.Parallel()
		pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_gateway_ambiguous")
		require.NoError(t, err)
		f := newEnforcedCallerFixture(t, pool)
		f.staticClient("one")
		f.staticClient("two")
		f.seedMember("user_owner")
		ctx, workload := issuerWorkloadContext(t, f, f.agentOwnedBy("user_owner"), "user_owner")

		choices, err := f.service.newMemberChoices(ctx, gateway(f, f.signIn, workload))
		require.NoError(t, err)
		members := member(f.serverID, f.projectID)
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.Error(t, members[0].upstreamUnavailable)
	})
}

// A workload reaches its agent's attachment only once the caller authorized
// it: looking one up needs the scope the proxied paths set before their auth
// client check, and reading a token needs the exact attachment that check
// permitted. A workload without that authorization, such as one resolving a
// hosted gateway member, keeps its owner's path and is served no attachment.
func TestWorkloadAttachmentNeedsExplicitAuthorization(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_attachment_scope")
	require.NoError(t, err)
	f := newGatewayAttachmentFixture(t, pool)
	ctx, _ := issuerWorkloadContext(t, f.enforcedCallerFixture, f.agentID, gatewayAttachmentLender)
	agent := urn.NewAgentSubject(f.agentID)
	req := remotesessions.AuthClientTokenRequest{ProjectID: f.projectID, OrganizationID: f.orgID, UserSessionIssuerID: f.signIn, Subject: agent, RegistrationID: f.registration}
	manager := f.service.remoteChallengeMgr

	_, attached, err := manager.AuthClientAttachedConnection(ctx, req)
	require.NoError(t, err)
	require.False(t, attached, "the agent subject alone is no authorization")
	tokens, err := manager.ResolveAuthClientAccessTokens(ctx, req)
	require.Empty(t, tokens[f.issuerID].Token, "an unauthorized workload is served no attachment: %v", err)

	lookup := withIssuerWorkloadAttachments(ctx, agent)
	conn, attached, err := manager.AuthClientAttachedConnection(lookup, req)
	require.NoError(t, err)
	require.True(t, attached)
	require.Equal(t, f.connectionID, conn.RemoteSessionID)
	tokens, err = manager.ResolveAuthClientAccessTokens(lookup, req)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken, "a lookup releases no token")
	require.Empty(t, tokens[f.issuerID].Token)
	reconnect, err := manager.AuthClientNeedsReconnect(lookup, req)
	require.NoError(t, err)
	require.True(t, reconnect.Needed, "readiness is judged only for a permitted attachment")

	other := withIssuerWorkloadAttachment(ctx, agent, uuid.New())
	tokens, err = manager.ResolveAuthClientAccessTokens(other, req)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken, "an attachment other than the permitted one serves nothing")
	require.Empty(t, tokens[f.issuerID].Token)

	permitted := withIssuerWorkloadAttachment(ctx, agent, f.connectionID)
	tokens, err = manager.ResolveAuthClientAccessTokens(permitted, req)
	require.NoError(t, err)
	require.Equal(t, "attached-token", tokens[f.issuerID].Token)
	reconnect, err = manager.AuthClientNeedsReconnect(permitted, req)
	require.NoError(t, err)
	require.False(t, reconnect.Needed)

	// The permitted attachment authorizes the workload's own agent only.
	req.Subject = urn.NewAgentSubject(uuid.New())
	tokens, _ = manager.ResolveAuthClientAccessTokens(permitted, req)
	require.Empty(t, tokens[f.issuerID].Token, "another agent's attachments are not the workload's")
}

// A workload's assignment can change while an attachment's token refreshes.
// The token is released only while live admission still assigns the workload
// the agent it was served as, with the same owner.
func TestWorkloadAttachmentRechecksAdmissionBeforeReleasingAToken(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_issuer_workload_attachment_readmit")
	require.NoError(t, err)
	f := newGatewayAttachmentFixture(t, pool)
	ctx, _, assignmentID := issuerWorkloadAssignment(t, f.enforcedCallerFixture, f.agentID, gatewayAttachmentLender)
	agent := urn.NewAgentSubject(f.agentID)
	req := remotesessions.AuthClientTokenRequest{ProjectID: f.projectID, OrganizationID: f.orgID, UserSessionIssuerID: f.signIn, Subject: agent, RegistrationID: f.registration}
	permitted := withIssuerWorkloadAttachment(ctx, agent, f.connectionID)

	tokens, err := f.service.remoteChallengeMgr.ResolveAuthClientAccessTokens(permitted, req)
	require.NoError(t, err)
	require.Equal(t, "attached-token", tokens[f.issuerID].Token)

	require.NoError(t, fixturerepo.New(pool).SoftDeleteWorkloadAgentAssignment(t.Context(), assignmentID))
	tokens, err = f.service.remoteChallengeMgr.ResolveAuthClientAccessTokens(permitted, req)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken, "the workload is no longer assigned its agent")
	require.Empty(t, tokens[f.issuerID].Token)
}

// The owner needs mcp:connect and mcp:auth, not project:read: the attached
// connection is ready and its token is released under the same permissions,
// on a server's own endpoint and on a gateway alike.
func TestIssuerWorkloadAttachmentNeedsNoOwnerProjectRead(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, name string) (*gatewayAttachmentFixture, context.Context, urn.SessionSubject) {
		t.Helper()
		pool, err := TestInfra.CloneTestDatabase(t, name)
		require.NoError(t, err)
		f := newGatewayAttachmentFixture(t, pool)
		ctx, workload := issuerWorkloadContext(t, f.enforcedCallerFixture, f.agentID, gatewayAttachmentLender)
		for _, principal := range []urn.Principal{urn.NewPrincipal(urn.PrincipalTypeAgent, f.agentID.String()), urn.NewPrincipal(urn.PrincipalTypeUser, gatewayAttachmentLender)} {
			selectors, err := authz.NewSelector(authz.ScopeMCPConnect, f.serverID.String()).MarshalJSON()
			require.NoError(t, err)
			_, err = accessrepo.New(pool).UpsertPrincipalGrant(t.Context(), accessrepo.UpsertPrincipalGrantParams{OrganizationID: f.orgID, PrincipalUrn: principal, Scope: string(authz.ScopeMCPConnect), Selectors: selectors})
			require.NoError(t, err)
		}
		admission, err := runtimepolicy.AdmitWorkloadSession(ctx, pool)
		require.NoError(t, err)
		allowed, err := authz.GrantsAuthorize(admission.Owner, authz.Project(authz.ProjectIDOf(f.projectID)).Read())
		require.NoError(t, err)
		require.False(t, allowed, "the owner may not read the project")
		return f, ctx, workload
	}

	t.Run("on the server's own endpoint", func(t *testing.T) {
		t.Parallel()
		f, ctx, workload := setup(t, "mcp_issuer_workload_no_project_read_direct")
		authentication := f.authentication(workload)
		_, _, err := f.service.directUpstreamChoice(ctx, httptest.NewRecorder(), authentication)
		require.NoError(t, err)
		tokens, err := f.service.resolveAgentKeyClientTokens(ctx, authentication, false)
		require.NoError(t, err)
		require.Equal(t, "attached-token", tokens[f.issuerID].Token)
	})

	t.Run("on a gateway", func(t *testing.T) {
		t.Parallel()
		f, ctx, workload := setup(t, "mcp_issuer_workload_no_project_read_gateway")
		choices, err := f.service.newMemberChoices(ctx, &issuerGateAuthentication{endpoint: &ResolvedMcpEndpoint{ProjectID: f.projectID, OrganizationID: f.orgID, UserSessionIssuerID: f.gatewaySignIn}, subject: workload})
		require.NoError(t, err)
		members := []metaMember{{serverID: f.serverID, projectID: f.projectID, slug: "member", backend: metaMemberBackendProxied}}
		choices.apply(ctx, testenv.NewLogger(t), members)
		require.NoError(t, members[0].upstreamUnavailable, "the member is ready")
		tokens, err := choices.tokens(ctx, members[0])
		require.NoError(t, err)
		require.Equal(t, "attached-token", tokens[f.issuerID].Token)
	})
}
