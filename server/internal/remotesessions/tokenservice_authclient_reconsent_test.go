package remotesessions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestResolveAuthClientAccessTokens_ServesAConsentFromADeletedSignIn(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-deleted-sign-in")
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	workloadCtx, caller := workloadCaller(t, ctx, f.ti.conn, auth, "ac-deleted-sign-in")
	member := f.member(t, ctx)
	f.consent(t, member, f.signInA, f.clientID, "member-token")
	require.NoError(t, testrepo.New(f.ti.conn).ForceSoftDeleteUserSessionIssuer(ctx, testrepo.ForceSoftDeleteUserSessionIssuerParams{ID: f.signInA, ProjectID: f.projectID}))

	for name, c := range map[string]struct {
		withCaller func() (context.Context, urn.SessionSubject)
	}{
		"user":     {func() (context.Context, urn.SessionSubject) { return ctx, member }},
		"workload": {func() (context.Context, urn.SessionSubject) { return workloadCtx, caller }},
	} {
		callerCtx, subject := c.withCaller()
		tokens, err := f.mgr.ResolveAuthClientAccessTokens(callerCtx, f.request(subject, f.clientID))
		require.NoError(t, err, name)
		require.Equal(t, "member-token", tokens[f.issuerID].Token, "%s: the deleted sign-in still names the consent's organization", name)
		reconnect, err := f.mgr.AuthClientNeedsReconnect(callerCtx, f.request(subject, f.clientID))
		require.NoError(t, err, name)
		require.False(t, reconnect.Needed, name)
	}
}

// twoOrganizationFixture is a global issuer on which each of two organizations
// the fixture's user belongs to owns a registration, linked to a sign-in of its
// organization, with an agent in the first organization.
type twoOrganizationFixture struct {
	authClientTokenFixture

	// clientID is the first organization's registration.
	clientID uuid.UUID

	// otherClientID is the second organization's registration.
	otherClientID uuid.UUID

	// issuerID is the global issuer both registrations belong to.
	issuerID uuid.UUID

	otherOrg                  string
	otherProject, otherSignIn uuid.UUID
	member                    urn.SessionSubject
	agentID                   uuid.UUID
}

func newTwoOrganizationFixture(t *testing.T, slug string) (context.Context, twoOrganizationFixture) {
	t.Helper()
	ctx, f := newAuthClientTokenFixture(t, slug)
	r := twoOrganizationFixture{authClientTokenFixture: f, member: f.member(t, ctx)}
	r.otherOrg, r.otherProject, r.otherSignIn = f.otherOrganizationSignIn(t, ctx, slug+"-b")
	r.issuerID = seedGlobalRemoteIssuer(t, ctx, f.ti.conn, slug+"-rsi")
	r.clientID = seedRemoteClientAtTier(t, ctx, f.ti.conn, uuid.NullUUID{}, conv.ToPGText(f.organizationID), r.issuerID, slug+"-client", f.signInA)
	r.otherClientID = seedRemoteClientAtTier(t, ctx, f.ti.conn, uuid.NullUUID{}, conv.ToPGText(r.otherOrg), r.issuerID, slug+"-client-b")
	placeClientForSignInInProject(t, ctx, f.ti.conn, r.otherProject, r.otherOrg, r.otherClientID, r.otherSignIn)
	agent, err := agentsrepo.New(f.ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{OrganizationID: f.organizationID, OwnerUserID: r.member.ID, ProjectID: conv.ToNullUUID(f.projectID), Name: slug})
	require.NoError(t, err)
	r.agentID = agent.ID
	return ctx, r
}

func (r twoOrganizationFixture) store(t *testing.T, ctx context.Context, organizationID string, signIn, clientID uuid.UUID, token string) repo.RemoteSession {
	t.Helper()
	session, err := remotesessions.StoreRemoteSessionGrant(ctx, r.ti.conn, upstreamtokenstest.New(t, r.ti.conn, r.enc), organizationID, repo.UpsertRemoteSessionGrantParams{SubjectUrn: r.member, UserSessionIssuerID: signIn, RemoteSessionClientID: clientID, AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), Scopes: []string{}}, upstreamtokens.RemoteSessionTokens{AccessToken: token, RefreshToken: "", KeepRefreshToken: false})
	require.NoError(t, err)
	return session
}

func (r twoOrganizationFixture) attachAgent(t *testing.T, ctx context.Context, session repo.RemoteSession) {
	t.Helper()
	_, err := repo.New(r.ti.conn).AttachPrincipalRemoteSessionBinding(ctx, repo.AttachPrincipalRemoteSessionBindingParams{ProjectID: r.projectID, OrganizationID: r.organizationID, PrincipalID: r.agentID, UserSessionIssuerID: r.signInA, SubjectUrn: r.member.String(), RemoteSessionID: session.ID})
	require.NoError(t, err)
}

func (r twoOrganizationFixture) agentGrant(ctx context.Context) (repo.RemoteSession, error) {
	session, err := repo.New(r.ti.conn).GetPrincipalRemoteSessionBinding(ctx, repo.GetPrincipalRemoteSessionBindingParams{ProjectID: r.projectID, OrganizationID: r.organizationID, PrincipalID: r.agentID, UserSessionIssuerID: r.signInA, RemoteSessionClientID: r.clientID})
	if err != nil {
		return session, fmt.Errorf("get agent grant: %w", err)
	}
	return session, nil
}

func TestStoreRemoteSessionGrant_ConsentInAnotherOrganizationKeepsBothGrants(t *testing.T) {
	t.Parallel()
	ctx, r := newTwoOrganizationFixture(t, "ac-consent-org")
	inOrgA := r.request(r.member, r.clientID)
	inOrgB := remotesessions.AuthClientTokenRequest{ProjectID: r.otherProject, OrganizationID: r.otherOrg, UserSessionIssuerID: r.otherSignIn, Subject: r.member, RegistrationID: r.otherClientID, SkipUnusable: false}

	first := r.store(t, ctx, r.organizationID, r.signInA, r.clientID, "org-a-token")
	r.attachAgent(t, ctx, first)
	second := r.store(t, ctx, r.otherOrg, r.otherSignIn, r.otherClientID, "org-b-token")
	require.NotEqual(t, first.ID, second.ID, "each organization's registration holds its own grant")
	require.Equal(t, r.organizationID, first.OrganizationID.String)
	require.Equal(t, r.otherOrg, second.OrganizationID.String)

	for _, c := range []struct {
		request remotesessions.AuthClientTokenRequest
		signIn  uuid.UUID
		session repo.RemoteSession
		token   string
	}{{inOrgA, r.signInA, first, "org-a-token"}, {inOrgB, r.otherSignIn, second, "org-b-token"}} {
		tokens, err := r.mgr.ResolveAuthClientAccessTokens(ctx, c.request)
		require.NoError(t, err)
		require.Equal(t, c.token, tokens[r.issuerID].Token)
		require.Equal(t, c.session.ID, tokens[r.issuerID].RemoteSessionID)

		reconnect, err := r.mgr.AuthClientNeedsReconnect(ctx, c.request)
		require.NoError(t, err)
		require.False(t, reconnect.Needed)

		tokens, err = r.mgr.ResolveClientAccessTokens(ctx, remotesessions.RefreshAttribution{}, c.request.ProjectID, c.request.OrganizationID, c.signIn, r.member, c.request.RegistrationID, false)
		require.NoError(t, err)
		require.Equal(t, c.token, tokens[r.issuerID].Token, "the sign-in's own resolution serves the same grant")
	}

	attached, err := r.agentGrant(ctx)
	require.NoError(t, err)
	require.Equal(t, first.ID, attached.ID, "the agent keeps the first organization's grant")
}

func TestStoreRemoteSessionGrant_ConsentInAnotherOrganizationKeepsTheFirstOrganizationsWorkloadsResolved(t *testing.T) {
	t.Parallel()
	ctx, r := newTwoOrganizationFixture(t, "ac-consent-workload")
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	workloadCtx, caller := workloadCaller(t, ctx, r.ti.conn, auth, "ac-consent-workload-caller")

	r.store(t, ctx, r.organizationID, r.signInA, r.clientID, "org-a-token")
	r.store(t, ctx, r.otherOrg, r.otherSignIn, r.otherClientID, "org-b-token")

	tokens, err := r.mgr.ResolveClientAccessTokens(workloadCtx, remotesessions.RefreshAttribution{}, r.projectID, r.organizationID, r.signInA, caller, r.clientID, false)
	require.NoError(t, err)
	require.Equal(t, "org-a-token", tokens[r.issuerID].Token)
}

func TestStoreRemoteSessionGrant_ReconsentInTheSameOrganizationUpdatesInPlace(t *testing.T) {
	t.Parallel()
	ctx, r := newTwoOrganizationFixture(t, "ac-reconsent-same")

	first := r.store(t, ctx, r.organizationID, r.signInA, r.clientID, "first-token")
	r.attachAgent(t, ctx, first)
	second := r.store(t, ctx, r.organizationID, r.signInB, r.clientID, "second-token")
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, r.signInA, second.UserSessionIssuerID, "provenance is unchanged")
	require.Equal(t, first.GrantGeneration+1, second.GrantGeneration)

	tokens, err := r.mgr.ResolveAuthClientAccessTokens(ctx, r.request(r.member, r.clientID))
	require.NoError(t, err)
	require.Equal(t, "second-token", tokens[r.issuerID].Token)

	attached, err := r.agentGrant(ctx)
	require.NoError(t, err)
	require.Equal(t, second.ID, attached.ID)
	require.Equal(t, second.GrantGeneration, attached.GrantGeneration, "the attachment reads current credentials from the same row")
}

func TestStoreRemoteSessionGrant_WithoutOrganizationProvenanceIsRefused(t *testing.T) {
	t.Parallel()
	ctx, r := newTwoOrganizationFixture(t, "ac-reconsent-no-org")

	first := r.store(t, ctx, r.organizationID, r.signInA, r.clientID, "first-token")
	_, err := remotesessions.StoreRemoteSessionGrant(ctx, r.ti.conn, upstreamtokenstest.New(t, r.ti.conn, r.enc), "", repo.UpsertRemoteSessionGrantParams{SubjectUrn: r.member, UserSessionIssuerID: r.signInB, RemoteSessionClientID: r.clientID, AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), Scopes: []string{}}, upstreamtokens.RemoteSessionTokens{AccessToken: "second-token", RefreshToken: "", KeepRefreshToken: false})
	require.ErrorIs(t, err, remotesessions.ErrRemoteLoginWithoutOrganization, "a state without an organization cannot write a grant")

	kept, err := repo.New(r.ti.conn).GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{ID: first.ID, ProjectID: r.projectID, OrganizationID: r.organizationID})
	require.NoError(t, err)
	require.Equal(t, first.GrantGeneration, kept.GrantGeneration, "the existing grant is untouched")
}

func TestGetActiveRemoteSessionInTenant_RefusesADeletedIssuer(t *testing.T) {
	t.Parallel()
	ctx, f := newAuthClientTokenFixture(t, "ac-active-deleted-issuer")
	subject := urn.NewUserSubject("ac-active-deleted-issuer-user")
	f.consent(t, subject, f.signInA, f.clientID, "token")
	params := repo.GetActiveRemoteSessionInTenantParams{ProjectID: f.projectID, OrganizationID: f.organizationID, SubjectUrn: subject, RemoteSessionClientID: f.clientID}
	q := repo.New(f.ti.conn)
	_, err := q.GetActiveRemoteSessionInTenant(ctx, params)
	require.NoError(t, err)

	n, err := q.SoftDeleteRemoteSessionIssuerFixture(ctx, f.issuerID)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	_, err = q.GetActiveRemoteSessionInTenant(ctx, params)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}
