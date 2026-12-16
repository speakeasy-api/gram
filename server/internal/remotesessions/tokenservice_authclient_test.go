package remotesessions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// authClientTokenFixture is one project with two sign-ins, A and B, and a
// registration linked to A only.
type authClientTokenFixture struct {
	ti             *testInstance
	enc            *encryption.Client
	mgr            *remotesessions.ChallengeManager
	projectID      uuid.UUID
	organizationID string
	signInA        uuid.UUID
	signInB        uuid.UUID
	clientID       uuid.UUID
	issuerID       uuid.UUID
}

func newAuthClientTokenFixture(t *testing.T, slug string) (context.Context, authClientTokenFixture) {
	t.Helper()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	enc := testenv.NewEncryptionClient(t)
	signInA := createUserSessionIssuer(t, ctx, ti.conn, slug+"-a")
	signInB := createUserSessionIssuer(t, ctx, ti.conn, slug+"-b")
	clientID, issuerID := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, signInA, authCtx.ActiveOrganizationID, slug)
	return ctx, authClientTokenFixture{
		ti:             ti,
		enc:            enc,
		mgr:            newResolveManager(t, ti.conn, enc),
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		signInA:        signInA,
		signInB:        signInB,
		clientID:       clientID,
		issuerID:       issuerID,
	}
}

// consent stores subject's token for clientID, consented under signIn.
func (f authClientTokenFixture) consent(t *testing.T, subject urn.SessionSubject, signIn, clientID uuid.UUID, token string) repo.RemoteSession {
	t.Helper()
	return upsertLiveSession(t, t.Context(), f.ti.conn, f.enc, subject, signIn, clientID, token)
}

func upsertLiveSession(t *testing.T, ctx context.Context, conn *pgxpool.Pool, enc *encryption.Client, subject urn.SessionSubject, signIn, clientID uuid.UUID, token string) repo.RemoteSession {
	t.Helper()
	accessEnc := sealSessionToken(t, conn, clientID, upstreamtokens.RemoteSessionAccessToken, token)
	session, err := repo.New(conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     signIn,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)
	return session
}

// request resolves registrationID for subject on a server whose sign-in is B.
func (f authClientTokenFixture) request(subject urn.SessionSubject, registrationID uuid.UUID) remotesessions.AuthClientTokenRequest {
	return remotesessions.AuthClientTokenRequest{
		ProjectID:           f.projectID,
		OrganizationID:      f.organizationID,
		UserSessionIssuerID: f.signInB,
		Subject:             subject,
		RegistrationID:      registrationID,
		SkipUnusable:        false,
	}
}

func TestResolveAuthClientAccessTokens_ServesAConsentFromAnotherSignIn(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-cross-sign-in")
	subject := urn.NewUserSubject("ac-cross-sign-in-user")
	session := f.consent(t, subject, f.signInA, f.clientID, "token-from-a")

	tokens, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, f.clientID))
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]remotesessions.UpstreamToken{f.issuerID: {Token: "token-from-a", Resource: "", CredentialOwner: remotesessions.CredentialOwnerSubject, RemoteSessionClientID: f.clientID}}, tokenCredentials(tokens))
	require.Equal(t, session.ID, tokens[f.issuerID].RemoteSessionID, "the consented row itself serves, so refresh writes back to it")

	reconnect, err := f.mgr.AuthClientNeedsReconnect(ctx, f.request(subject, f.clientID))
	require.NoError(t, err)
	require.False(t, reconnect.Needed)
}

func TestResolveHostedRegistrationAccessTokens_UsesOnlyAssignedGrant(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "hosted-exact-grant")
	subject := urn.NewUserSubject("hosted-exact-user")
	sibling := seedRemoteClientAtTier(t, ctx, f.ti.conn, conv.ToNullUUID(f.projectID), conv.ToPGText(f.organizationID), f.issuerID, "hosted-exact-sibling", f.signInA)
	f.consent(t, subject, f.signInB, sibling, "same-provider-sibling-token")
	session := f.consent(t, subject, f.signInB, f.clientID, "assignment-token")
	req := f.request(subject, f.clientID)
	tokens, err := f.mgr.ResolveHostedRegistrationAccessTokens(ctx, req)
	require.NoError(t, err)
	require.Equal(t, session.ID, tokens[f.issuerID].RemoteSessionID)
	require.Equal(t, f.clientID, tokens[f.issuerID].RemoteSessionClientID)
	reconnect, err := f.mgr.HostedRegistrationNeedsReconnect(ctx, req)
	require.NoError(t, err)
	require.False(t, reconnect.Needed)

	unknown := f.request(subject, uuid.New())
	_, err = f.mgr.ResolveHostedRegistrationAccessTokens(ctx, unknown)
	require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)
	reconnect, err = f.mgr.HostedRegistrationNeedsReconnect(ctx, unknown)
	require.NoError(t, err)
	require.True(t, reconnect.Needed)

	siblingOnly := urn.NewUserSubject("hosted-sibling-only")
	f.consent(t, siblingOnly, f.signInB, sibling, "sibling-only-token")
	_, err = f.mgr.ResolveHostedRegistrationAccessTokens(ctx, f.request(siblingOnly, f.clientID))
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)
	reconnect, err = f.mgr.HostedRegistrationNeedsReconnect(ctx, f.request(siblingOnly, f.clientID))
	require.NoError(t, err)
	require.True(t, reconnect.Needed)
}

func TestResolveHostedRegistrationAccessTokens_UsesExactAgentAttachment(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "hosted-agent")
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.WithValidatedGramSession(ctx, auth, false)
	configureBindingOwnerAuthorizer(f.ti)
	agent, err := agentrepo.New(f.ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{
		OrganizationID: f.organizationID, OwnerUserID: auth.UserID, Name: "Hosted agent",
	})
	require.NoError(t, err)
	subject := urn.NewUserSubject(auth.UserID)
	session := f.consent(t, subject, f.signInA, f.clientID, "attached-hosted-token")
	_, err = f.ti.service.AttachBinding(ctx, &gen.AttachBindingPayload{
		PrincipalID: agent.ID.String(), UserSessionIssuerID: f.signInB.String(), RemoteSessionID: session.ID.String(),
	})
	require.NoError(t, err)

	request := f.request(urn.NewAgentSubject(agent.ID), f.clientID)
	tokens, err := f.mgr.ResolveHostedRegistrationAccessTokens(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, session.ID, tokens[f.issuerID].RemoteSessionID)
	require.Equal(t, "attached-hosted-token", tokens[f.issuerID].Token)

	request.UserSessionIssuerID = f.signInA
	_, err = f.mgr.ResolveHostedRegistrationAccessTokens(t.Context(), request)
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken, "a legacy issuer link is not an agent attachment")
}

func TestResolveClientAccessTokens_StillRequiresTheSignInLink(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-legacy-link")
	subject := urn.NewUserSubject("ac-legacy-link-user")
	f.consent(t, subject, f.signInA, f.clientID, "token-from-a")

	_, err := f.mgr.ResolveClientAccessTokens(ctx, remotesessions.RefreshAttribution{}, f.projectID, f.organizationID, f.signInB, subject, f.clientID, false)
	require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)
}

func TestResolveAuthClientAccessTokens_EachRegistrationServesItsOwnToken(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-two-registrations")
	otherClientID, otherIssuerID := seedActiveClient(t, ctx, f.ti.conn, f.projectID, f.signInA, f.organizationID, "ac-two-registrations-2")
	subject := urn.NewUserSubject("ac-two-registrations-user")
	f.consent(t, subject, f.signInA, f.clientID, "first-token")
	f.consent(t, subject, f.signInA, otherClientID, "second-token")

	first, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, f.clientID))
	require.NoError(t, err)
	require.Equal(t, "first-token", first[f.issuerID].Token)
	require.Len(t, first, 1)

	second, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, otherClientID))
	require.NoError(t, err)
	require.Equal(t, "second-token", second[otherIssuerID].Token)
	require.Len(t, second, 1)
}

func TestResolveAuthClientAccessTokens_NeverServesAnotherSubject(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-other-subject")
	f.consent(t, urn.NewUserSubject("ac-owner"), f.signInA, f.clientID, "owner-token")
	intruder := urn.NewUserSubject("ac-intruder")

	_, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(intruder, f.clientID))
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)

	req := f.request(intruder, f.clientID)
	req.SkipUnusable = true
	tokens, err := f.mgr.ResolveAuthClientAccessTokens(ctx, req)
	require.NoError(t, err)
	require.Empty(t, tokens)

	reconnect, err := f.mgr.AuthClientNeedsReconnect(ctx, f.request(intruder, f.clientID))
	require.NoError(t, err)
	require.True(t, reconnect.Needed)
}

func TestResolveAuthClientAccessTokens_RefusesAnotherProjectsRegistration(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-other-project")
	otherProject := createProject(t, ctx, f.ti.conn, "ac-other-project-p2")
	otherIssuer := createRemoteIssuerInProject(t, ctx, f.ti.conn, otherProject, "ac-other-project-rsi")
	otherClient := seedRemoteClientAtTier(t, ctx, f.ti.conn, conv.ToNullUUID(otherProject), conv.ToPGText(f.organizationID), otherIssuer, "ac-other-project-client")
	subject := urn.NewUserSubject("ac-other-project-user")
	f.consent(t, subject, f.signInA, otherClient, "other-project-token")

	_, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, otherClient))
	require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)

	reconnect, err := f.mgr.AuthClientNeedsReconnect(ctx, f.request(subject, otherClient))
	require.NoError(t, err)
	require.True(t, reconnect.Needed)
}

func TestResolveAuthClientAccessTokens_RefusesAnotherOrganizationsRegistration(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-other-org")
	otherOrg := createOrganization(t, ctx, f.ti.conn, "ac-other-org-tenant")
	otherIssuer := seedOrgLevelRemoteIssuer(t, ctx, f.ti.conn, otherOrg, "ac-other-org-rsi")
	otherClient := seedRemoteClientAtTier(t, ctx, f.ti.conn, uuid.NullUUID{}, conv.ToPGText(otherOrg), otherIssuer, "ac-other-org-client")
	subject := urn.NewUserSubject("ac-other-org-user")
	f.consent(t, subject, f.signInA, otherClient, "other-org-token")

	_, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, otherClient))
	require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)
}

func TestResolveAuthClientAccessTokens_RefusesADeletedRegistrationOrIssuer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		delete func(ctx context.Context, f authClientTokenFixture) (int64, error)
	}{
		{"registration", func(ctx context.Context, f authClientTokenFixture) (int64, error) {
			return repo.New(f.ti.conn).SoftDeleteRemoteSessionClientFixture(ctx, f.clientID)
		}},
		{"issuer", func(ctx context.Context, f authClientTokenFixture) (int64, error) {
			return repo.New(f.ti.conn).SoftDeleteRemoteSessionIssuerFixture(ctx, f.issuerID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAuthClientTokenFixture(t, "ac-deleted-"+tc.name)
			subject := urn.NewUserSubject("ac-deleted-user")
			f.consent(t, subject, f.signInA, f.clientID, "deleted-token")
			n, err := tc.delete(ctx, f)
			require.NoError(t, err)
			require.EqualValues(t, 1, n)

			_, err = f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, f.clientID))
			require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)

			reconnect, err := f.mgr.AuthClientNeedsReconnect(ctx, f.request(subject, f.clientID))
			require.NoError(t, err)
			require.True(t, reconnect.Needed)
		})
	}
}

func TestResolveAuthClientAccessTokens_AgentAttachmentsKeepTheSignInLink(t *testing.T) {
	t.Parallel()
	_, f := newAuthClientTokenFixture(t, "ac-agent")
	agent := urn.NewAgentSubject(uuid.New())

	// No authenticated actor: the agent subject alone marks an attachment.
	ctx := t.Context()
	_, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(agent, f.clientID))
	require.ErrorIs(t, err, remotesessions.ErrChosenClientUnbound)

	reconnect, err := f.mgr.AuthClientNeedsReconnect(ctx, f.request(agent, f.clientID))
	require.NoError(t, err)
	require.True(t, reconnect.Needed)
}

func TestResolveAuthClientAccessTokens_SharedClientsOnOneIssuerEachResolve(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-shared-issuer")
	sibling := seedRemoteClientAtTier(t, ctx, f.ti.conn, conv.ToNullUUID(f.projectID), conv.ToPGText(f.organizationID), f.issuerID, "ac-shared-issuer-sibling", f.signInA)
	subject := urn.NewUserSubject("ac-shared-issuer-user")
	f.consent(t, subject, f.signInA, f.clientID, "first-shared")
	f.consent(t, subject, f.signInA, sibling, "second-shared")

	// Both clients on one outbound issuer under one sign-in trip the legacy
	// resolver's uniqueness invariant.
	_, err := f.mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, f.projectID, f.organizationID, f.signInA, subject)
	require.Error(t, err)

	first, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, f.clientID))
	require.NoError(t, err)
	require.Equal(t, "first-shared", first[f.issuerID].Token)
	second, err := f.mgr.ResolveAuthClientAccessTokens(ctx, f.request(subject, sibling))
	require.NoError(t, err)
	require.Equal(t, "second-shared", second[f.issuerID].Token)
}

func TestResolveAuthClientAccessTokens_RejectsAnIncompleteRequest(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-incomplete")
	req := f.request(urn.NewUserSubject("ac-incomplete-user"), uuid.Nil)
	_, err := f.mgr.ResolveAuthClientAccessTokens(ctx, req)
	require.ErrorIs(t, err, remotesessions.ErrInvalidAuthorizationRequest)
	_, err = f.mgr.AuthClientNeedsReconnect(ctx, req)
	require.ErrorIs(t, err, remotesessions.ErrInvalidAuthorizationRequest)
}

// The tenant-scoped lookup behind principal credentials and workloads keeps
// its membership and reach checks without the sign-in link.
func TestGetTenantUserRemoteSessionForClient(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-tenant")
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	member := urn.NewUserSubject(authCtx.UserID)
	session := f.consent(t, member, f.signInA, f.clientID, "member-token")
	q := repo.New(f.ti.conn)
	params := func(subject urn.SessionSubject, clientID, projectID uuid.UUID, organizationID string) repo.GetTenantUserRemoteSessionForClientParams {
		return repo.GetTenantUserRemoteSessionForClientParams{ProjectID: projectID, OrganizationID: organizationID, SubjectUrn: subject, RemoteSessionClientID: clientID}
	}

	got, err := q.GetTenantUserRemoteSessionForClient(ctx, params(member, f.clientID, f.projectID, f.organizationID))
	require.NoError(t, err)
	require.Equal(t, session.ID, got.ID, "a member's session serves whichever sign-in it came through")

	_, err = q.GetTenantUserRemoteSession(ctx, repo.GetTenantUserRemoteSessionParams{SubjectUrn: member, RemoteSessionClientID: f.clientID, ProjectID: f.projectID, OrganizationID: f.organizationID, UserSessionIssuerID: f.signInB})
	require.ErrorIs(t, err, pgx.ErrNoRows, "the legacy lookup still requires the sign-in")

	nonMember := "ac-tenant-non-member"
	seedUser(t, ctx, f.ti.conn, nonMember, nonMember+"@example.com", "Non Member")
	f.consent(t, urn.NewUserSubject(nonMember), f.signInA, f.clientID, "non-member-token")
	_, err = q.GetTenantUserRemoteSessionForClient(ctx, params(urn.NewUserSubject(nonMember), f.clientID, f.projectID, f.organizationID))
	require.ErrorIs(t, err, pgx.ErrNoRows, "a user outside the organization is refused")

	otherProject := createProject(t, ctx, f.ti.conn, "ac-tenant-p2")
	_, err = q.GetTenantUserRemoteSessionForClient(ctx, params(member, f.clientID, otherProject, f.organizationID))
	require.ErrorIs(t, err, pgx.ErrNoRows, "another project cannot reach a project's registration")

	otherOrg := createOrganization(t, ctx, f.ti.conn, "ac-tenant-other-org")
	_, err = q.GetTenantUserRemoteSessionForClient(ctx, params(member, f.clientID, f.projectID, otherOrg))
	require.ErrorIs(t, err, pgx.ErrNoRows, "the project must belong to the organization")

	_, err = q.SoftDeleteRemoteSessionClientFixture(ctx, f.clientID)
	require.NoError(t, err)
	_, err = q.GetTenantUserRemoteSessionForClient(ctx, params(member, f.clientID, f.projectID, f.organizationID))
	require.ErrorIs(t, err, pgx.ErrNoRows, "a deleted registration serves nothing")
}

func TestAuthClientRemoteSessionStatuses_ReportWhatTheResolverServes(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-status")
	otherOrg := createOrganization(t, ctx, f.ti.conn, "ac-status-tenant")
	otherIssuer := seedOrgLevelRemoteIssuer(t, ctx, f.ti.conn, otherOrg, "ac-status-rsi")
	otherClient := seedRemoteClientAtTier(t, ctx, f.ti.conn, uuid.NullUUID{}, conv.ToPGText(otherOrg), otherIssuer, "ac-status-client")
	subject := urn.NewUserSubject("ac-status-user")
	session := f.consent(t, subject, f.signInA, f.clientID, "token-from-a")

	clients, err := f.mgr.ListAuthClientRegistrations(ctx, f.projectID, f.organizationID, []uuid.UUID{f.clientID, otherClient})
	require.NoError(t, err)
	require.Len(t, clients, 1, "another organization's registration is out of reach")
	require.Equal(t, f.clientID, clients[0].ID)

	statuses, err := f.mgr.AuthClientRemoteSessionStatuses(ctx, subject, f.projectID, f.organizationID, []uuid.UUID{f.clientID})
	require.NoError(t, err)
	require.Equal(t, remotesessions.RemoteSessionActive, statuses[f.clientID].Status, "a consent through another sign-in reports as the resolver serves it")
	require.Equal(t, session.ID, statuses[f.clientID].ID)

	linked, err := f.mgr.RemoteSessionStatuses(ctx, subject, f.projectID, f.organizationID, f.signInB)
	require.NoError(t, err)
	require.Empty(t, linked, "without the resolver, sign-in B has no link to the registration")

	other, err := f.mgr.AuthClientRemoteSessionStatuses(ctx, urn.NewUserSubject("ac-status-other-user"), f.projectID, f.organizationID, []uuid.UUID{f.clientID})
	require.NoError(t, err)
	require.Empty(t, other, "another user's grant never reports")
}

func TestAuthClientRemoteSessionStatuses_SkipAGrantConsentedInAnotherOrganization(t *testing.T) {
	t.Parallel()
	ctx, r := newTwoOrganizationFixture(t, "ac-status-org")
	r.store(t, ctx, r.otherOrg, r.otherSignIn, r.otherClientID, "org-b-token")

	clients := []uuid.UUID{r.clientID, r.otherClientID}
	statuses, err := r.mgr.AuthClientRemoteSessionStatuses(ctx, r.member, r.projectID, r.organizationID, clients)
	require.NoError(t, err)
	require.Empty(t, statuses, "the first organization never sees a grant consented in another")
	_, err = r.mgr.ResolveAuthClientAccessTokens(ctx, r.request(r.member, r.clientID))
	require.ErrorIs(t, err, remotesessions.ErrNoValidToken)

	inOrgB, err := r.mgr.AuthClientRemoteSessionStatuses(ctx, r.member, r.otherProject, r.otherOrg, clients)
	require.NoError(t, err)
	require.Len(t, inOrgB, 1)
	require.Equal(t, remotesessions.RemoteSessionActive, inOrgB[r.otherClientID].Status)
}

// A server's associated client resolves alone, even when the sign-in also
// binds two clients of another authorization server for other servers.
func TestResolveAssociatedAccessTokens_IgnoresAnotherProvidersDuplicateClients(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "assoc-other-duplicates")
	otherClientID, otherIssuerID := seedActiveClient(t, ctx, f.ti.conn, f.projectID, f.signInA, f.organizationID, "assoc-other-duplicates-2")
	sibling := seedRemoteClientAtTier(t, ctx, f.ti.conn, conv.ToNullUUID(f.projectID), conv.ToPGText(f.organizationID), otherIssuerID, "assoc-other-duplicates-sibling", f.signInA)
	subject := urn.NewUserSubject("assoc-other-duplicates-user")
	f.consent(t, subject, f.signInA, f.clientID, "own-token")
	f.consent(t, subject, f.signInA, otherClientID, "other-token")
	f.consent(t, subject, f.signInA, sibling, "sibling-token")

	_, err := f.mgr.ResolveAvailableAccessTokens(ctx, remotesessions.RefreshAttribution{}, f.projectID, f.organizationID, f.signInA, subject)
	require.Error(t, err, "every bound client resolving together trips the one-client-per-provider invariant")

	tokens, err := f.mgr.ResolveAssociatedAccessTokens(ctx, remotesessions.RefreshAttribution{}, f.projectID, f.organizationID, f.signInA, subject, map[uuid.UUID]bool{f.clientID: true}, true)
	require.NoError(t, err)
	require.Len(t, tokens, 1)
	require.Equal(t, "own-token", tokens[f.issuerID].Token)
	require.Equal(t, f.clientID, tokens[f.issuerID].RemoteSessionClientID)
}

// An associated client the sign-in does not bind resolves nothing: the caller
// cannot have signed in to it there.
func TestResolveAssociatedAccessTokens_SkipsAnAssociatedClientTheSignInDoesNotBind(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "assoc-unbound")
	subject := urn.NewUserSubject("assoc-unbound-user")
	f.consent(t, subject, f.signInA, f.clientID, "token-from-a")

	tokens, err := f.mgr.ResolveAssociatedAccessTokens(ctx, remotesessions.RefreshAttribution{}, f.projectID, f.organizationID, f.signInB, subject, map[uuid.UUID]bool{f.clientID: true}, true)
	require.NoError(t, err)
	require.Empty(t, tokens)
}
