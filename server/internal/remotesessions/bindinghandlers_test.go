package remotesessions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	productfeaturesrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Deny delegated management so these tests exercise the intrinsic owner path
// through the real shared authorizer, not a permissive handler callback.
type bindingOwnerOnlyEngine struct{}

func (bindingOwnerOnlyEngine) EvaluateLoadedGrants(context.Context, []authz.Grant, ...authz.Check) error {
	return oops.C(oops.CodeForbidden)
}

func (bindingOwnerOnlyEngine) GetScopeOverrides(context.Context) ([]authz.RoleGrant, bool) {
	return nil, false
}

func TestBindingsRequireOrdinaryHuman(t *testing.T) {
	t.Parallel()
	svc := &remotesessions.Service{}
	projectID := uuid.New()
	sessionID := "ordinary-session"
	auth := &contextvalues.AuthContext{UserID: "binding-user", ActiveOrganizationID: "binding-org", ProjectID: &projectID, SessionID: &sessionID}
	ordinary := contextvalues.WithValidatedGramSession(t.Context(), auth, false)
	apiAuth := *auth
	apiAuth.APIKeyID = uuid.NewString()
	tests := map[string]context.Context{
		"missing":                 t.Context(),
		"attributed-only":         contextvalues.SetAuthContext(t.Context(), auth),
		"api-key":                 contextvalues.WithValidatedGramSession(t.Context(), &apiAuth, false),
		"support":                 contextvalues.WithValidatedSupportSession(ordinary, auth),
		"impersonated":            contextvalues.WithValidatedGramSession(t.Context(), auth, true),
		"unconfigured-authorizer": ordinary,
		"oauth":                   contextvalues.SetOAuthClientID(ordinary, "oauth-client"),
		"assistant":               contextvalues.SetAssistantPrincipal(ordinary, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()}),
		"principal credential":    contextvalues.WithPrincipalCredentialAuthorization(ordinary, auth, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()), contextvalues.PrincipalCredential{}),
	}
	for name, ctx := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := svc.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(uuid.NewString()), UserSessionIssuerID: conv.PtrEmpty(uuid.NewString())})
			require.Error(t, err)
			_, err = svc.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: uuid.NewString()})
			require.Error(t, err)
			_, err = svc.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: uuid.NewString(), RemoteSessionID: uuid.NewString()})
			require.Error(t, err)
			_, err = svc.BeginBindingRefresh(ctx, &gen.BeginBindingRefreshPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: uuid.NewString(), BindingID: uuid.NewString()})
			require.Error(t, err)
			_, err = svc.CompleteBindingRefresh(ctx, &gen.CompleteBindingRefreshPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: uuid.NewString(), AttemptID: uuid.NewString()})
			require.Error(t, err)
			require.Error(t, svc.DetachBinding(ctx, &gen.DetachBindingPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: uuid.NewString(), ID: uuid.NewString()}))
		})
	}
}

func TestBindingsOwnershipReachabilityAndExactSession(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	authorizer := agentmanagement.NewAuthorizer(bindingOwnerOnlyEngine{})
	ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Session attachment agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "binding-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "binding-config")
	sourceConfig := config
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "binding-client")
	mine := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), sourceConfig.String(), client)
	mine.UpstreamEmail = conv.ToPGText("existing-account@example.com")
	mine.UpstreamDisplayName = conv.ToPGText("Existing upstream account")
	mine.IdentitySource = conv.ToPGText(remotesessions.IdentitySourceIDToken)
	_, err = testrepo.New(ti.conn).SetAttachmentSourceIdentityFixture(ctx, testrepo.SetAttachmentSourceIdentityFixtureParams{ID: mine.ID, UpstreamEmail: mine.UpstreamEmail, UpstreamDisplayName: mine.UpstreamDisplayName, IdentitySource: mine.IdentitySource, UserSessionIssuerID: sourceConfig})
	require.NoError(t, err)
	theirs := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("another-user"), sourceConfig.String(), client)

	foreignOrg := createOrganization(t, ctx, ti.conn, "binding-foreign-org")
	foreignProvider := seedOrgLevelRemoteIssuer(t, ctx, ti.conn, foreignOrg, "binding-foreign-provider")
	foreignSignIn := createTrustedOrganizationTierUserSessionIssuerForOrganization(t, ctx, ti.conn, foreignOrg, "binding-foreign-config", foreignProvider)
	foreignClient := seedOrgLevelRemoteClient(t, ctx, ti.conn, foreignOrg, foreignProvider, "binding-foreign-client")
	foreignSession := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), foreignSignIn.String(), foreignClient.String())
	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: foreignSession.ID.String()})
	requireOopsCode(t, err, oops.CodeNotFound)

	uuid.MustParse(client)
	candidates, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String())})
	require.NoError(t, err)
	require.Len(t, candidates.Items, 1)
	require.Equal(t, mine.ID.String(), candidates.Items[0].ID)
	require.Equal(t, "existing-account@example.com", *candidates.Items[0].UpstreamEmail)
	require.Equal(t, "Existing upstream account", *candidates.Items[0].UpstreamDisplayName)
	require.Equal(t, remotesessions.IdentitySourceIDToken, *candidates.Items[0].IdentitySource)
	canonical, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{})
	require.NoError(t, err)
	for _, session := range canonical.Items {
		if session.ID == mine.ID.String() {
			require.Equal(t, session, candidates.Items[0])
		} else if session.ID == theirs.ID.String() {
			require.Nil(t, session.UpstreamEmail, "unknown outbound identity is never inferred from the Speakeasy subject")
			require.Nil(t, session.UpstreamDisplayName)
			require.Nil(t, session.IdentitySource)
		}
	}
	ownerCtx := withExactAccessGrants(t, ctx, ti.conn)
	require.NotNil(t, auth.ProjectSlug)
	ownerCtx, err = ti.service.APIKeyAuth(context.WithValue(ownerCtx, goa.MethodKey, "listRemoteSessions"), *auth.ProjectSlug, &security.APIKeyScheme{Name: constants.ProjectSlugSecuritySchema})
	require.NoError(t, err, "eligible-session route delegates project authorization to the owner-aware handler")

	for _, method := range []string{"listBindings", "attachBinding", "detachBinding"} {
		bindingCtx, err := ti.service.APIKeyAuth(context.WithValue(ownerCtx, goa.MethodKey, method), *auth.ProjectSlug, &security.APIKeyScheme{Name: constants.ProjectSlugSecuritySchema})
		require.NoError(t, err, "%s delegates authorization to the owner-aware handler", method)
		switch method {
		case "listBindings":
			_, err = ti.service.ListBindings(bindingCtx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
		case "attachBinding":
			_, err = ti.service.AttachBinding(bindingCtx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: mine.ID.String()})
		case "detachBinding":
			listed, listErr := ti.service.ListBindings(bindingCtx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
			require.NoError(t, listErr)
			require.Len(t, listed.Items, 1)
			err = ti.service.DetachBinding(bindingCtx, &gen.DetachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), ID: listed.Items[0].ID})
		}
		require.NoError(t, err, "owners do not need project read permission for %s", method)
		_, err = ti.service.ListBindings(bindingCtx, &gen.ListBindingsPayload{PrincipalID: uuid.NewString(), UserSessionIssuerID: config.String()})
		requireOopsCode(t, err, oops.CodeForbidden)
	}
	_, err = ti.service.APIKeyAuth(context.WithValue(ownerCtx, goa.MethodKey, "revokeRemoteSession"), *auth.ProjectSlug, &security.APIKeyScheme{Name: constants.ProjectSlugSecuritySchema})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.ListRemoteSessions(ownerCtx, &gen.ListRemoteSessionsPayload{})
	requireOopsCode(t, err, oops.CodeForbidden)
	eligiblePayload := &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String()), Limit: conv.PtrEmpty(1)}
	eligible, err := ti.service.ListRemoteSessions(ownerCtx, eligiblePayload)
	require.NoError(t, err, "owners do not need project read permission for eligible sessions")
	require.Equal(t, candidates.Items, eligible.Items)
	require.NotNil(t, eligible.NextCursor)
	eligiblePayload.Cursor = eligible.NextCursor
	lastPage, err := ti.service.ListRemoteSessions(ownerCtx, eligiblePayload)
	require.NoError(t, err)
	require.Empty(t, lastPage.Items)
	eligiblePayload.Cursor = nil
	eligiblePayload.SubjectUrn = conv.PtrEmpty(urn.NewUserSubject("another-user").String())
	filtered, err := ti.service.ListRemoteSessions(ownerCtx, eligiblePayload)
	require.NoError(t, err)
	require.Empty(t, filtered.Items, "subject filters cannot broaden eligible listing")
	require.EqualValues(t, 1, mine.GrantGeneration, "pre-rollout sessions start at the migration default")
	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: theirs.ID.String()})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: foreignSignIn.String(), RemoteSessionID: mine.ID.String()})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(uuid.NewString()), UserSessionIssuerID: conv.PtrEmpty(config.String())})
	requireOopsCode(t, err, oops.CodeForbidden)

	attach := &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: mine.ID.String()}
	sessionAttachesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionAttach)
	require.NoError(t, err)
	agentAttachesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAgentConnectionAttach)
	require.NoError(t, err)
	binding, err := ti.service.AttachBinding(ctx, attach)
	require.NoError(t, err)
	again, err := ti.service.AttachBinding(ctx, attach)
	require.NoError(t, err)
	require.Equal(t, binding.ID, again.ID)
	// The agent's own history records each attachment the connection's does.
	sessionAttachesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionAttach)
	require.NoError(t, err)
	agentAttachesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAgentConnectionAttach)
	require.NoError(t, err)
	require.Positive(t, sessionAttachesAfter-sessionAttachesBefore)
	require.Equal(t, sessionAttachesAfter-sessionAttachesBefore, agentAttachesAfter-agentAttachesBefore)
	agentAttach, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAgentConnectionAttach, agent.ID.String())
	require.NoError(t, err)
	require.Equal(t, "agent", agentAttach.SubjectType)
	require.Equal(t, agent.Name, agentAttach.SubjectDisplay)
	require.Equal(t, auth.UserID, agentAttach.ActorID)
	attachMetadata, err := audittest.DecodeAuditData(agentAttach.Metadata)
	require.NoError(t, err)
	require.Equal(t, mine.ID.String(), attachMetadata["remote_session_id"])
	require.Equal(t, binding.ID, attachMetadata["binding_id"])
	require.Equal(t, "existing-account@example.com", attachMetadata["upstream_account"])
	tx := testenv.BeginTx(t, ctx, ti.conn)
	locked, err := repo.New(tx).LockPrincipalRemoteSessionBindings(ctx, repo.LockPrincipalRemoteSessionBindingsParams{
		ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config,
	})
	require.NoError(t, err)
	require.Len(t, locked, 1)
	competingTx := testenv.BeginTx(t, ctx, ti.conn)
	// probeTimeout bounds server-side lock acquisition without racing cancellation.
	const probeTimeout = 100 * time.Millisecond
	testenv.SetLockTimeout(t, ctx, competingTx, probeTimeout)
	_, detachErr := repo.New(competingTx).DetachPrincipalRemoteSessionBinding(ctx, repo.DetachPrincipalRemoteSessionBindingParams{
		ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID,
		UserSessionIssuerID: config, ID: uuid.MustParse(binding.ID),
	})
	testenv.RequireLockNotAvailable(t, detachErr)
	require.NoError(t, competingTx.Rollback(ctx))
	require.NoError(t, tx.Rollback(ctx))

	list, err := ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, mine.ID.String(), list.Items[0].RemoteSessionID)
	require.Equal(t, candidates.Items[0], binding.RemoteSession)
	require.Equal(t, candidates.Items[0], list.Items[0].RemoteSession)
	attachedSource, err := repo.New(ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionClientID: mine.RemoteSessionClientID})
	require.NoError(t, err)
	require.Equal(t, mine, attachedSource, "attaching an existing grant from a different reachable issuer must not reauthenticate or mutate it")

	func() {
		t.Log("inaccessible source issuer is excluded")
		_, err := testrepo.New(ti.conn).SoftDeleteAttachmentConfigFixture(ctx, testrepo.SoftDeleteAttachmentConfigFixtureParams{ID: sourceConfig, ProjectID: uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}})
		require.NoError(t, err)
		defer func() {
			_, err := testrepo.New(ti.conn).RestoreAttachmentConfigFixture(ctx, testrepo.RestoreAttachmentConfigFixtureParams{ID: sourceConfig, ProjectID: uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}})
			require.NoError(t, err)
		}()
		candidates, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String())})
		require.NoError(t, err)
		require.Empty(t, candidates.Items)
		_, err = ti.service.AttachBinding(ctx, attach)
		requireOopsCode(t, err, oops.CodeNotFound)
		listed, err := ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
		require.NoError(t, err)
		require.Len(t, listed.Items, 1)
		require.Equal(t, binding.ID, listed.Items[0].ID)
		require.Nil(t, listed.Items[0].RemoteSession, "inaccessible source identity must be omitted")
	}()

	func() {
		t.Log("owner transfer preserves explicitly delegated connections")
		nextOwner := "binding-next-owner-" + uuid.NewString()
		seedUser(t, ctx, ti.conn, nextOwner, "next-owner@example.com", "Next owner")
		_, err := testrepo.New(ti.conn).CreateAttachmentMembershipFixture(ctx, testrepo.CreateAttachmentMembershipFixtureParams{OrganizationID: auth.ActiveOrganizationID, UserID: pgtype.Text{String: nextOwner, Valid: true}})
		require.NoError(t, err)
		_, err = testrepo.New(ti.conn).SetAttachmentAgentOwnerFixture(ctx, testrepo.SetAttachmentAgentOwnerFixtureParams{OwnerUserID: nextOwner, ID: agent.ID, OrganizationID: auth.ActiveOrganizationID})
		require.NoError(t, err)
		defer func() {
			_, err := testrepo.New(ti.conn).SetAttachmentAgentOwnerFixture(ctx, testrepo.SetAttachmentAgentOwnerFixtureParams{OwnerUserID: auth.UserID, ID: agent.ID, OrganizationID: auth.ActiveOrganizationID})
			require.NoError(t, err)
		}()
		payload := &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()}
		_, err = ti.service.ListBindings(ctx, payload)
		requireOopsCode(t, err, oops.CodeForbidden)
		nextAuth := *auth
		nextAuth.UserID = nextOwner
		nextCtx := contextvalues.WithValidatedGramSession(ctx, &nextAuth, false)
		listed, err := ti.service.ListBindings(nextCtx, payload)
		require.NoError(t, err)
		require.Len(t, listed.Items, 1, "new owners can review and remove existing delegated connections")
	}()

	func() {
		t.Log("global clients preserve caller ownership and issuer reachability")
		// Set the scope before attaching: a live binding pins its client's scope.
		config := createUserSessionIssuer(t, ctx, ti.conn, "binding-global-config")
		issuer := createRemoteIssuer(t, ctx, ti, "binding-global-provider", "")
		client := createRemoteClient(t, ctx, ti, issuer, config.String(), "binding-global-client")
		mine := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), config.String(), client)
		theirs := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("another-user"), config.String(), client)
		attach := &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: mine.ID.String()}
		_, err := testrepo.New(ti.conn).MakeAttachmentClientGlobalFixture(ctx, uuid.MustParse(client))
		require.NoError(t, err)
		_, err = testrepo.New(ti.conn).MakeAttachmentIssuerGlobalFixture(ctx, uuid.MustParse(issuer))
		require.NoError(t, err)
		placeClientForSignIn(t, ctx, ti.conn, uuid.MustParse(client), config)
		candidates, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String()), RemoteSessionClientID: conv.PtrEmpty(client)})
		require.NoError(t, err)
		require.Len(t, candidates.Items, 1, "only the caller's exact registration is an attachment candidate")
		require.Equal(t, mine.ID.String(), candidates.Items[0].ID)
		attached, err := ti.service.AttachBinding(ctx, attach)
		require.NoError(t, err)
		require.Equal(t, mine.ID.String(), attached.RemoteSessionID)
		discovered, err := repo.New(ti.conn).ListRemoteSessionClientsForUserSessionIssuer(ctx, repo.ListRemoteSessionClientsForUserSessionIssuerParams{ProjectID: uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}, OrganizationID: conv.ToPGText(auth.ActiveOrganizationID), UserSessionIssuerID: config})
		require.NoError(t, err)
		require.Len(t, discovered, 1, "global attachment clients must also be discoverable by MCP")
		require.Equal(t, mine.RemoteSessionClientID, discovered[0].ClientID)
		_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: theirs.ID.String()})
		requireOopsCode(t, err, oops.CodeNotFound)
	}()

	// Reconnection must not silently move the binding to a different exact row.
	_, err = repo.New(ti.conn).RevokeRemoteSession(ctx, repo.RevokeRemoteSessionParams{ID: mine.ID, ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID})
	require.NoError(t, err)
	candidates, err = ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String()), RemoteSessionClientID: conv.PtrEmpty(client)})
	require.NoError(t, err)
	require.Empty(t, candidates.Items, "revoked upstream sessions are not attachment candidates for this registration")
	list, err = ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	require.NoError(t, err)
	require.Len(t, list.Items, 1, "revoked source bindings remain discoverable for detach")
	require.Equal(t, binding.ID, list.Items[0].ID)
	require.Nil(t, list.Items[0].RemoteSession, "revoked source bindings expose no source or subject identity")
	_, err = repo.New(ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionClientID: mine.RemoteSessionClientID})
	require.ErrorIs(t, err, pgx.ErrNoRows, "an identity-free tombstone must not authorize runtime use")
	replacement := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), sourceConfig.String(), client)
	attach.RemoteSessionID = replacement.ID.String()
	_, err = ti.service.AttachBinding(ctx, attach)
	requireOopsCode(t, err, oops.CodeConflict)
	detach := &gen.DetachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), ID: list.Items[0].ID}
	agentDetachesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAgentConnectionDetach)
	require.NoError(t, err)
	require.NoError(t, ti.service.DetachBinding(ctx, detach))
	require.NoError(t, ti.service.DetachBinding(ctx, detach))
	agentDetachesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAgentConnectionDetach)
	require.NoError(t, err)
	require.Equal(t, agentDetachesBefore+1, agentDetachesAfter, "only the detach that removed the connection is recorded")
	rebound, err := ti.service.AttachBinding(ctx, attach)
	require.NoError(t, err)
	require.NotEqual(t, binding.ID, rebound.ID)
	require.Equal(t, replacement.ID.String(), rebound.RemoteSessionID)
}

// A person who signed in through a team gateway attaches that connection to an
// agent for a member server whose issuer binds the same client. The gateway's
// issuer is provenance only: the connection stays attachable, and an existing
// attachment keeps resolving, after the gateway stops binding the client.
func TestBindingsAttachConnectionMadeThroughGatewayIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	authorizer := agentmanagement.NewAuthorizer(bindingOwnerOnlyEngine{})
	ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Gateway attachment agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "binding-gateway-provider", "")
	member := createUserSessionIssuer(t, ctx, ti.conn, "binding-gateway-member")
	gateway := createUserSessionIssuer(t, ctx, ti.conn, "binding-gateway")
	created, err := ti.service.CreateRemoteSessionClient(ctx, &clientsgen.CreateRemoteSessionClientPayload{
		RemoteSessionIssuerID: issuer,
		UserSessionIssuerIds:  []string{member.String(), gateway.String()},
		ClientID:              "binding-gateway-client",
		ClientSecret:          nil,
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
	})
	require.NoError(t, err)
	placeClientForSignIn(t, ctx, ti.conn, uuid.MustParse(created.ID), member)
	gatewayServer := placeClientForSignIn(t, ctx, ti.conn, uuid.MustParse(created.ID), gateway)
	viaGateway := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), gateway.String(), created.ID)

	// The member's own issuer lists and attaches the gateway-made connection.
	eligible := &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(member.String())}
	candidates, err := ti.service.ListRemoteSessions(ctx, eligible)
	require.NoError(t, err)
	require.Len(t, candidates.Items, 1)
	require.Equal(t, viaGateway.ID.String(), candidates.Items[0].ID)
	attached, err := ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: member.String(), RemoteSessionID: viaGateway.ID.String()})
	require.NoError(t, err)
	require.Equal(t, viaGateway.ID.String(), attached.RemoteSessionID)

	// The runtime serves the attachment from the member's issuer.
	resolved, err := repo.New(ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: member, RemoteSessionClientID: viaGateway.RemoteSessionClientID})
	require.NoError(t, err)
	require.Equal(t, viaGateway.ID, resolved.ID)

	// The gateway stops binding the client. Its login is untouched, so the
	// attachment keeps resolving and the login stays attachable.
	unlinked, err := upstreamclientsrepo.New(ti.conn).DetachMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.DetachMCPServerRemoteSessionClientParams{
		RemoteSessionClientID: viaGateway.RemoteSessionClientID, McpServerID: gatewayServer,
		ProjectID: *auth.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), unlinked)
	resolved, err = repo.New(ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: member, RemoteSessionClientID: viaGateway.RemoteSessionClientID})
	require.NoError(t, err)
	require.Equal(t, viaGateway.ID, resolved.ID)
	candidates, err = ti.service.ListRemoteSessions(ctx, eligible)
	require.NoError(t, err)
	require.Len(t, candidates.Items, 1)
	require.Equal(t, viaGateway.ID.String(), candidates.Items[0].ID)
	reattached, err := ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: member.String(), RemoteSessionID: viaGateway.ID.String()})
	require.NoError(t, err)
	require.Equal(t, attached.ID, reattached.ID)

	// Registration selection is checked separately by the serving surface.
	// An owner can pin another tenant-reachable session even when the legacy
	// member-issuer link does not exist.
	otherIssuer := createRemoteIssuer(t, ctx, ti, "binding-gateway-other-provider", "")
	gatewayOnly := createRemoteClient(t, ctx, ti, otherIssuer, gateway.String(), "binding-gateway-only-client")
	second := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), gateway.String(), gatewayOnly)
	attachment, err := ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: member.String(), RemoteSessionID: second.ID.String()})
	require.NoError(t, err)
	require.Equal(t, second.ID.String(), attachment.RemoteSessionID)
}

func TestBindingsCompatibilityParentDoesNotConfigureServerOAuth(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	configureBindingOwnerAuthorizer(ti)
	_, err := productfeaturesrepo.New(ti.conn).EnableFeature(ctx, productfeaturesrepo.EnableFeatureParams{
		OrganizationID: auth.ActiveOrganizationID, FeatureName: string(productfeatures.FeatureUpstreamAuthEnforced),
	})
	require.NoError(t, err)
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Attachment owner agent"})
	require.NoError(t, err)
	signIn := createUserSessionIssuer(t, ctx, ti.conn, "fk-only-sign-in")
	provenance := createUserSessionIssuer(t, ctx, ti.conn, "fk-only-provenance")
	provider := createRemoteIssuer(t, ctx, ti, "fk-only-provider", "")
	client := createRemoteClient(t, ctx, ti, provider, provenance.String(), "fk-only-registration")
	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), provenance.String(), client)
	q := repo.New(ti.conn)

	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: signIn.String(), RemoteSessionID: session.ID.String()})
	require.NoError(t, err)

	backend := uuid.New()
	fixtures := authclientbackfill.New(ti.conn)
	require.NoError(t, fixtures.SeedRemoteMCPServerFixture(ctx, authclientbackfill.SeedRemoteMCPServerFixtureParams{ID: backend, ProjectID: *auth.ProjectID, Url: "https://mcp.example.com/attachment-only"}))
	tx := testenv.BeginTx(t, ctx, ti.conn)
	server, err := mcpservers.CreateProjectMCPServerInTransaction(ctx, tx, audit.NewLogger(), mcpservers.MCPServerTransactionInput{
		OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, ActorUserID: auth.UserID, ActorEmail: auth.Email,
		Name: "Attachment-only sign-in server", Visibility: mcpservers.VisibilityPrivate,
		UserSessionIssuerID: conv.ToNullUUID(signIn), RemoteMCPServerID: conv.ToNullUUID(backend),
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	associations, err := upstreamclientsrepo.New(ti.conn).ListMCPServerRemoteSessionClients(ctx, upstreamclientsrepo.ListMCPServerRemoteSessionClientsParams{McpServerID: server.ID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	require.Empty(t, associations, "the physical parent is not a server association")
	offers, err := fixtures.ListServerAuthClientsFixture(ctx, server.ID)
	require.NoError(t, err)
	require.Empty(t, offers, "the physical parent is not a typed upstream offer")
	pinned, err := q.GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: signIn, RemoteSessionClientID: session.RemoteSessionClientID})
	require.NoError(t, err)
	require.Equal(t, session.ID, pinned.ID)
}

// A detach names the account the connection signed in as, falling back to the
// upstream display name when the upstream reports no email.
func TestDetachBindingRecordsUpstreamAccount(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	authorizer := agentmanagement.NewAuthorizer(bindingOwnerOnlyEngine{})
	ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Detach account agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "detach-account-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "detach-account-config")
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "detach-account-client")
	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), config.String(), client)
	_, err = testrepo.New(ti.conn).SetAttachmentSourceIdentityFixture(ctx, testrepo.SetAttachmentSourceIdentityFixtureParams{ID: session.ID, UpstreamEmail: pgtype.Text{}, UpstreamDisplayName: conv.ToPGText("Display-only account"), IdentitySource: conv.ToPGText(remotesessions.IdentitySourceIDToken), UserSessionIssuerID: config})
	require.NoError(t, err)

	binding, err := ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: session.ID.String()})
	require.NoError(t, err)
	attached, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAgentConnectionAttach, agent.ID.String())
	require.NoError(t, err)
	attachMetadata, err := audittest.DecodeAuditData(attached.Metadata)
	require.NoError(t, err)
	require.Equal(t, "Display-only account", attachMetadata["upstream_account"])

	require.NoError(t, ti.service.DetachBinding(ctx, &gen.DetachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), ID: binding.ID}))
	detached, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAgentConnectionDetach, agent.ID.String())
	require.NoError(t, err)
	detachMetadata, err := audittest.DecodeAuditData(detached.Metadata)
	require.NoError(t, err)
	require.Equal(t, binding.ID, detachMetadata["binding_id"])
	require.Equal(t, "Display-only account", detachMetadata["upstream_account"])
}

// Exercise delegated edit and authorize permissions independently.
type bindingDelegatedEngine struct{ authorizeOnly bool }

func (bindingDelegatedEngine) GetScopeOverrides(context.Context) ([]authz.RoleGrant, bool) {
	return nil, false
}

func (e bindingDelegatedEngine) EvaluateLoadedGrants(_ context.Context, _ []authz.Grant, checks ...authz.Check) error {
	for _, check := range checks {
		if e.authorizeOnly && check.Scope != authz.ScopeAgentAuthorize {
			return oops.C(oops.CodeForbidden)
		}
	}
	return nil
}

func TestEditorsAttachOnlyTheirOwnSessionsAndReplaceAssignments(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	authorizer := agentmanagement.NewAuthorizer(bindingDelegatedEngine{})
	ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})
	owner := "binding-delegating-owner-" + uuid.NewString()
	seedUser(t, ctx, ti.conn, owner, "delegating-owner@example.com", "Delegating owner")
	_, err := testrepo.New(ti.conn).CreateAttachmentMembershipFixture(ctx, testrepo.CreateAttachmentMembershipFixtureParams{OrganizationID: auth.ActiveOrganizationID, UserID: pgtype.Text{String: owner, Valid: true}})
	require.NoError(t, err)
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: owner, Name: "Delegated attachment agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "binding-delegated-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "binding-delegated-config")
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "binding-delegated-client")
	managers := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), config.String(), client)
	owners := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(owner), config.String(), client)

	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: managers.ID.String()})
	require.NoError(t, err)
	resolved, err := repo.New(ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionClientID: managers.RemoteSessionClientID})
	require.NoError(t, err)
	require.Equal(t, managers.ID, resolved.ID)

	ownerAuth := *auth
	ownerAuth.UserID = owner
	ownerCtx := contextvalues.WithValidatedGramSession(ctx, &ownerAuth, false)
	current, err := ti.service.ListBindings(ownerCtx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	require.NoError(t, err)
	require.Len(t, current.Items, 1)
	ti.service.SetBindingRefreshAttempts(remotesessions.NewBindingRefreshAttempts(testenv.NewLogger(t), ti.redisCache))
	_, err = ti.service.BeginBindingRefresh(ownerCtx, &gen.BeginBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), BindingID: current.Items[0].ID})
	requireOopsCode(t, err, oops.CodeNotFound)
	refreshAttempt, err := ti.service.BeginBindingRefresh(ctx, &gen.BeginBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), BindingID: current.Items[0].ID})
	require.NoError(t, err)
	_, err = ti.service.CompleteBindingRefresh(ownerCtx, &gen.CompleteBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), AttemptID: refreshAttempt.AttemptID})
	requireOopsCode(t, err, oops.CodeNotFound)
	cancelled, err := ti.service.CompleteBindingRefresh(ctx, &gen.CompleteBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), AttemptID: refreshAttempt.AttemptID})
	require.NoError(t, err)
	require.False(t, cancelled.Completed, "other editor cannot consume the caller's receipt")
	_, err = ti.service.AttachBinding(ownerCtx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: owners.ID.String()})
	requireOopsCode(t, err, oops.CodeConflict)
	require.NoError(t, ti.service.DetachBinding(ownerCtx, &gen.DetachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), ID: current.Items[0].ID}))
	attached, err := ti.service.AttachBinding(ownerCtx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: owners.ID.String()})
	require.NoError(t, err, "a refused attachment leaves the client's slot free for the owner")
	require.Equal(t, owners.ID.String(), attached.RemoteSessionID)

	listed, err := ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	require.NoError(t, err)
	require.Len(t, listed.Items, 1, "authorized managers can identify the owner's assignment")
	require.Equal(t, urn.NewUserSubject(owner).String(), listed.Items[0].RemoteSession.SubjectUrn)
	_, err = ti.service.AttachBinding(ownerCtx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: managers.ID.String()})
	requireOopsCode(t, err, oops.CodeNotFound)
	authorizer = agentmanagement.NewAuthorizer(bindingDelegatedEngine{authorizeOnly: true})
	_, err = ti.service.BeginBindingRefresh(ctx, &gen.BeginBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), BindingID: attached.ID})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.CompleteBindingRefresh(ctx, &gen.CompleteBindingRefreshPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), AttemptID: refreshAttempt.AttemptID})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	require.NoError(t, err)
	_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: managers.ID.String()})
	requireOopsCode(t, err, oops.CodeForbidden)
	err = ti.service.DetachBinding(ctx, &gen.DetachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), ID: attached.ID})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestListRemoteSessionsRequiresPairedEligibilityFilters(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	ctx := contextvalues.SetAuthContext(context.Background(), &contextvalues.AuthContext{ProjectID: &projectID})
	svc := &remotesessions.Service{}
	for _, payload := range []*gen.ListRemoteSessionsPayload{
		{PrincipalID: conv.PtrEmpty(uuid.NewString())},
		{UserSessionIssuerID: conv.PtrEmpty(uuid.NewString())},
	} {
		_, err := svc.ListRemoteSessions(ctx, payload)
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
}

func TestConsentBindingsRejectDifferentAgentOrIssuer(t *testing.T) {
	t.Parallel()
	svc := &remotesessions.Service{}
	svc.SetBindingAuthorizer(func(context.Context, pgx.Tx, uuid.UUID, bool) error {
		t.Fatal("mismatched scope must fail before starting a transaction")
		return nil
	})
	agent, issuer := uuid.New(), uuid.New()
	ctx := contextvalues.WithConsentBindingAuthorization(t.Context(), "human", "org", uuid.New(), agent, issuer)
	for _, scope := range [][2]string{{uuid.NewString(), issuer.String()}, {agent.String(), uuid.NewString()}} {
		_, err := svc.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: scope[0], UserSessionIssuerID: scope[1]})
		require.Error(t, err)
		_, err = svc.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: scope[0], UserSessionIssuerID: scope[1], RemoteSessionID: uuid.NewString()})
		require.Error(t, err)
		require.Error(t, svc.DetachBinding(ctx, &gen.DetachBindingPayload{PrincipalID: scope[0], UserSessionIssuerID: scope[1], ID: uuid.NewString()}))
	}
}

// A platform admin previewing roles sends a scope override with every
// dashboard request. Reading an agent's attachments under it must follow the
// same rule as the rest of the agent's pages: the override narrows the live
// grants and never refuses outright, nor widens them.
func TestBindingsReadUnderScopeOverrideNarrowsLiveGrants(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	viewer := *auth
	viewer.IsAdmin = true
	ctx = contextvalues.WithValidatedGramSession(ctx, &viewer, false)
	engine := authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	authorizer := agentmanagement.NewAuthorizer(engine)
	ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil && !write {
			_, _, err = authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, agentmanagement.OwnedAgentSetup)
		}
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})

	owner := "binding-override-owner-" + uuid.NewString()
	seedUser(t, ctx, ti.conn, owner, "override-owner@example.com", "Override owner")
	_, err := testrepo.New(ti.conn).CreateAttachmentMembershipFixture(ctx, testrepo.CreateAttachmentMembershipFixtureParams{OrganizationID: auth.ActiveOrganizationID, UserID: pgtype.Text{String: owner, Valid: true}})
	require.NoError(t, err)
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: owner, Name: "Override attachment agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "binding-override-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "binding-override-config")
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "binding-override-client")
	owners := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(owner), config.String(), client)
	ownerAuth := *auth
	ownerAuth.UserID = owner
	ownerCtx := contextvalues.WithValidatedGramSession(ctx, &ownerAuth, false)
	_, err = ti.service.AttachBinding(ownerCtx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: owners.ID.String()})
	require.NoError(t, err)

	// The viewer owns neither the agent nor the attached connection; the
	// live grant to manage agents is what lets them see it.
	editGrant := authz.NewGrant(authz.ScopeAgentWrite, authz.WildcardResource)
	selector, err := editGrant.Selector.MarshalJSON()
	require.NoError(t, err)
	granted, err := accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{OrganizationID: auth.ActiveOrganizationID, PrincipalUrn: urn.NewPrincipal(urn.PrincipalTypeUser, viewer.UserID), Scope: string(editGrant.Scope), Selectors: selector})
	require.NoError(t, err)

	list := func(ctx context.Context) (*gen.ListBindingsResult, error) {
		return ti.service.ListBindings(ctx, &gen.ListBindingsPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String()})
	}
	listed, err := list(ctx)
	require.NoError(t, err)
	require.Len(t, listed.Items, 1)

	previewing := contextvalues.SetRBACScopeOverride(ctx, "agent:write,mcp:read")
	listed, err = list(previewing)
	require.NoError(t, err, "a role preview that keeps agent management still reads the attachments")
	require.Len(t, listed.Items, 1)
	require.Equal(t, urn.NewUserSubject(owner).String(), listed.Items[0].RemoteSession.SubjectUrn)
	_, err = ti.service.ListRemoteSessions(previewing, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String())})
	require.NoError(t, err)

	_, err = list(contextvalues.SetRBACScopeOverride(ctx, "mcp:read"))
	requireOopsCode(t, err, oops.CodeForbidden)

	// Nor does an override widen: without the live grant, the same preview
	// is refused.
	_, err = accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: granted.ID, OrganizationID: auth.ActiveOrganizationID})
	require.NoError(t, err)
	_, err = list(previewing)
	requireOopsCode(t, err, oops.CodeForbidden)
}

// A grant past its registration's inactivity or maximum-duration limit is
// refused by the runtime, so it is neither offered for attachment nor
// attachable; it stays in the project's inventory.
func TestBindingsRefuseLocallyExpiredGrants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		authorizedAt time.Duration
		lastUsedAt   time.Duration
	}{
		{name: "inactivity", authorizedAt: -2 * time.Hour, lastUsedAt: -61 * time.Minute},
		{name: "maximum duration", authorizedAt: -9 * time.Hour, lastUsedAt: -time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			auth, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
			authorizer := agentmanagement.NewAuthorizer(bindingOwnerOnlyEngine{})
			ti.service.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
				predicate := agentmanagement.OwnedAgentAuthorize
				if write {
					predicate = agentmanagement.OwnedAgentSetup
				}
				_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
				if err != nil {
					return fmt.Errorf("authorize attachment owner: %w", err)
				}
				return nil
			})
			agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Expired grant agent"})
			require.NoError(t, err)
			issuer := createRemoteIssuer(t, ctx, ti, "expired-grant-provider", "")
			config := createUserSessionIssuer(t, ctx, ti.conn, "expired-grant-config")
			client := createRemoteClient(t, ctx, ti, issuer, config.String(), "expired-grant-client")
			session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), config.String(), client)
			q := repo.New(ti.conn)
			projectID := uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}
			require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
				SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32((30 * time.Minute) / time.Second), Valid: true},
				SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
				ID:                              session.RemoteSessionClientID,
				ProjectID:                       projectID,
			}))
			eligible := func() []*types.RemoteSession {
				t.Helper()
				listed, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{PrincipalID: conv.PtrEmpty(agent.ID.String()), UserSessionIssuerID: conv.PtrEmpty(config.String())})
				require.NoError(t, err)
				return listed.Items
			}
			require.Len(t, eligible(), 1, "a grant inside both limits is offered")

			require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
				AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(tt.authorizedAt), Valid: true},
				LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(tt.lastUsedAt), Valid: true},
				ID:           session.ID,
				ProjectID:    projectID,
			}))

			require.Empty(t, eligible(), "an expired grant is not offered for attachment")
			inventory, err := ti.service.ListRemoteSessions(ctx, &gen.ListRemoteSessionsPayload{})
			require.NoError(t, err)
			require.Len(t, inventory.Items, 1, "the expired grant stays in the inventory")
			_, err = ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{PrincipalID: agent.ID.String(), UserSessionIssuerID: config.String(), RemoteSessionID: session.ID.String()})
			requireOopsCode(t, err, oops.CodeNotFound)
			_, err = q.AttachPrincipalRemoteSessionBinding(ctx, repo.AttachPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, SubjectUrn: session.SubjectUrn.String(), RemoteSessionID: session.ID})
			require.ErrorIs(t, err, pgx.ErrNoRows, "the attachment write refuses an expired grant")
		})
	}
}
