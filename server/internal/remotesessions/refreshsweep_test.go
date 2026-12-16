package remotesessions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	agentrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	productfeaturesrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type sweepWindow struct {
	now             time.Time
	keepaliveCutoff time.Time
}

func newSweepWindow() sweepWindow {
	now := time.Now()
	return sweepWindow{now: now, keepaliveCutoff: now.Add(-24 * time.Hour)}
}

func (w sweepWindow) claimParams() repo.ClaimDueRemoteSessionRefreshCandidatesParams {
	return repo.ClaimDueRemoteSessionRefreshCandidatesParams{
		NowTs:           conv.ToPGTimestamptz(w.now),
		KeepaliveCutoff: conv.ToPGTimestamptz(w.keepaliveCutoff),
		AttemptCutoff:   conv.ToPGTimestamptz(w.keepaliveCutoff),
		LimitValue:      1000,
	}
}

func (w sweepWindow) candidateParams(id uuid.UUID, org string) repo.GetDueRemoteSessionRefreshCandidateParams {
	return repo.GetDueRemoteSessionRefreshCandidateParams{
		ID:              id,
		OrganizationID:  org,
		NowTs:           conv.ToPGTimestamptz(w.now),
		KeepaliveCutoff: conv.ToPGTimestamptz(w.keepaliveCutoff),
	}
}

func seedGramSession(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	subject urn.SessionSubject,
	userIssuerID uuid.UUID,
	slug string,
	refreshExpiresIn time.Duration,
) {
	t.Helper()
	_, err := usersessionsrepo.New(ti.conn).CreateUserSession(ctx, usersessionsrepo.CreateUserSessionParams{
		UserSessionIssuerID: userIssuerID,
		UserSessionClientID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		SubjectUrn:          subject,
		Jti:                 "jti-" + slug,
		RefreshTokenHash:    conv.ToPGText("hash-" + slug),
		RefreshExpiresAt:    conv.ToPGTimestamptz(time.Now().Add(refreshExpiresIn)),
		ExpiresAt:           conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		SignInID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)
}

func seedSweepOffer(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID, signIn, clientID uuid.UUID, slug string) {
	t.Helper()
	serverID := seedRemoteMcpServerForLogin(t, ctx, ti.conn, projectID, signIn, slug, "https://"+slug+".example.com/mcp")
	offerRegistration(t, ctx, ti.conn, organizationID, projectID, serverID, clientID)
}

func seedSweepSession(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	slug string,
	withRefreshToken bool,
	autoRefresh bool,
	updatedAgo time.Duration,
	withGramSession bool,
) (uuid.UUID, string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	issuerID := createRemoteIssuer(t, ctx, ti, slug+"-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, slug+"-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), slug+"-client")
	clientUUID, err := uuid.Parse(clientID)
	require.NoError(t, err)

	seedSweepOffer(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, userIssuerID, clientUUID, slug)
	var refreshToken pgtype.Text
	if withRefreshToken {
		refreshToken = conv.ToPGText("refresh-ciphertext")
	}
	subject := urn.NewUserSubject("subject-" + slug)
	session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               subject,
		UserSessionIssuerID:      userIssuerID,
		RemoteSessionClientID:    clientUUID,
		AccessTokenOrgEncrypted:  "access-ciphertext",
		AccessExpiresAt:          conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		RefreshTokenOrgEncrypted: refreshToken,
		RefreshExpiresAt:         pgtype.Timestamptz{},
		Scopes:                   []string{},
		Resource:                 pgtype.Text{},
		AutoRefresh:              autoRefresh,
	})
	require.NoError(t, err)

	if updatedAgo > 0 {
		require.NoError(t, repo.New(ti.conn).SetRemoteSessionUpdatedAt(ctx, repo.SetRemoteSessionUpdatedAtParams{
			ID:        session.ID,
			ProjectID: conv.ToNullUUID(*authCtx.ProjectID),
			UpdatedAt: conv.ToPGTimestamptz(time.Now().Add(-updatedAgo)),
		}))
	}
	if withGramSession {
		seedGramSession(t, ctx, ti, subject, userIssuerID, slug, 24*time.Hour)
	}

	return session.ID, authCtx.ActiveOrganizationID
}

func TestRefreshSweep_DueSessionDiscoveredAndRechecked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org := seedSweepSession(t, ctx, ti, "sweep-due", true, true, 25*time.Hour, true)
	window := newSweepWindow()
	q := repo.New(ti.conn)

	rows, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sessionID, rows[0].ID)
	require.Equal(t, org, rows[0].OrganizationID)

	candidate, err := q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, org))
	require.NoError(t, err)
	require.Equal(t, sessionID, candidate.RemoteSession.ID)
	require.True(t, candidate.RemoteSession.LastRefreshAttemptAt.Valid)
	require.WithinDuration(t, window.now, candidate.RemoteSession.LastRefreshAttemptAt.Time, time.Millisecond)

	rows, err = q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
	require.NoError(t, err)
	require.Empty(t, rows, "a claimed failure must rotate out until the next keepalive window")
}

func TestRefreshSweep_RequiresDueRenewableSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		slug             string
		withRefreshToken bool
		autoRefresh      bool
		updatedAgo       time.Duration
		withGramSession  bool
	}{
		{name: "fresh", slug: "fresh", withRefreshToken: true, autoRefresh: true, updatedAgo: 23 * time.Hour, withGramSession: true},
		{name: "no refresh grant", slug: "no-refresh", autoRefresh: true, updatedAgo: 25 * time.Hour, withGramSession: true},
		{name: "no live Speakeasy session", slug: "no-gram", withRefreshToken: true, autoRefresh: true, updatedAgo: 25 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			sessionID, _ := seedSweepSession(
				t,
				ctx,
				ti,
				"sweep-"+tt.slug,
				tt.withRefreshToken,
				tt.autoRefresh,
				tt.updatedAgo,
				tt.withGramSession,
			)

			rows, err := repo.New(ti.conn).ClaimDueRemoteSessionRefreshCandidates(ctx, newSweepWindow().claimParams())
			require.NoError(t, err)
			for _, row := range rows {
				require.NotEqual(t, sessionID, row.ID)
			}
		})
	}
}

// TestRefreshSweep_ClaimsEverySessionWhateverItsPreference pins the claim
// sweep and the pre-refresh re-check to the same rule: automatic refresh is
// always on, so neither the stored preference nor leftover feature rows from
// the retired policy setting change eligibility.
func TestRefreshSweep_ClaimsEverySessionWhateverItsPreference(t *testing.T) {
	t.Parallel()

	cases := []struct {
		slug string
		// leftoverFeatures are rows written by the retired policy setting.
		leftoverFeatures []string
		autoRefresh      bool
	}{
		{slug: "always-no-features-opted-out", autoRefresh: false},
		{slug: "always-no-features-opted-in", autoRefresh: true},
		{slug: "always-leftover-user-opted-out", leftoverFeatures: []string{"remote_session_auto_refresh"}, autoRefresh: false},
		{slug: "always-leftover-enforced-opted-out", leftoverFeatures: []string{"remote_session_auto_refresh_enforced"}, autoRefresh: false},
	}

	for _, tt := range cases {
		ctx, ti := newTestService(t)
		sessionID, org := seedSweepSession(t, ctx, ti, "sweep-"+tt.slug, true, tt.autoRefresh, 25*time.Hour, true)
		for _, feature := range tt.leftoverFeatures {
			_, err := productfeaturesrepo.New(ti.conn).EnableFeature(ctx, productfeaturesrepo.EnableFeatureParams{OrganizationID: org, FeatureName: feature})
			require.NoError(t, err)
		}

		q := repo.New(ti.conn)
		window := newSweepWindow()

		// The re-check runs first because claiming stamps the attempt clock.
		candidate, err := q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, org))
		require.NoError(t, err, tt.slug)
		require.Equal(t, tt.autoRefresh, candidate.RemoteSession.AutoRefresh, "the stored preference is left as it was")

		rows, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
		require.NoError(t, err, tt.slug)
		claimed := false
		for _, row := range rows {
			if row.ID == sessionID {
				claimed = true
				require.Equal(t, org, row.OrganizationID)
			}
		}
		require.True(t, claimed, "claim sweep must take %s", tt.slug)
	}
}

func TestRefreshSweep_CandidateRejectsWrongOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, _ := seedSweepSession(t, ctx, ti, "sweep-wrong-org", true, true, 25*time.Hour, true)

	_, err := repo.New(ti.conn).GetDueRemoteSessionRefreshCandidate(
		ctx,
		newSweepWindow().candidateParams(sessionID, "wrong-organization"),
	)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestRefreshSweep_ExpiredGramSessionSkipped(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID, _ := seedSweepSession(t, ctx, ti, "sweep-expired-gram", true, true, 25*time.Hour, false)
	session, err := repo.New(ti.conn).GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{
		ID:        sessionID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	seedGramSession(
		t,
		ctx,
		ti,
		urn.NewUserSubject("subject-sweep-expired-gram"),
		session.UserSessionIssuerID,
		"sweep-expired-gram",
		-time.Hour,
	)

	rows, err := repo.New(ti.conn).ClaimDueRemoteSessionRefreshCandidates(ctx, newSweepWindow().claimParams())
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, sessionID, row.ID)
	}
}

func TestRefreshSweep_ClaimAdvancesPastOldestSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	firstID, _ := seedSweepSession(t, ctx, ti, "sweep-rotate-first", true, true, 26*time.Hour, true)
	secondID, _ := seedSweepSession(t, ctx, ti, "sweep-rotate-second", true, true, 25*time.Hour, true)
	window := newSweepWindow()
	params := window.claimParams()
	params.LimitValue = 1
	q := repo.New(ti.conn)

	firstPage, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, params)
	require.NoError(t, err)
	require.Len(t, firstPage, 1)
	require.Equal(t, firstID, firstPage[0].ID)

	secondPage, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, params)
	require.NoError(t, err)
	require.Len(t, secondPage, 1)
	require.Equal(t, secondID, secondPage[0].ID)
}

func seedSweepSharedGrant(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	slug string,
	gramOnIssuerB bool,
) (sessionID uuid.UUID, issuerA uuid.UUID, issuerB uuid.UUID, org string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	remoteIssuerID := createRemoteIssuer(t, ctx, ti, slug+"-issuer", "")
	issuerA = createUserSessionIssuer(t, ctx, ti.conn, slug+"-usi-a")
	issuerB = createUserSessionIssuer(t, ctx, ti.conn, slug+"-usi-b")
	clientID := createRemoteClient(t, ctx, ti, remoteIssuerID, issuerA.String(), slug+"-client")
	clientUUID, err := uuid.Parse(clientID)
	require.NoError(t, err)

	seedSweepOffer(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, issuerB, clientUUID, slug)
	subject := urn.NewUserSubject("subject-" + slug)
	session, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               subject,
		UserSessionIssuerID:      issuerA,
		RemoteSessionClientID:    clientUUID,
		AccessTokenOrgEncrypted:  "access-ciphertext",
		AccessExpiresAt:          conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		RefreshTokenOrgEncrypted: conv.ToPGText("refresh-ciphertext"),
		RefreshExpiresAt:         pgtype.Timestamptz{},
		Scopes:                   []string{},
		Resource:                 pgtype.Text{},
		AutoRefresh:              true,
	})
	require.NoError(t, err)
	require.NoError(t, repo.New(ti.conn).SetRemoteSessionUpdatedAt(ctx, repo.SetRemoteSessionUpdatedAtParams{
		ID:        session.ID,
		ProjectID: conv.ToNullUUID(*authCtx.ProjectID),
		UpdatedAt: conv.ToPGTimestamptz(time.Now().Add(-25 * time.Hour)),
	}))

	gramIssuer := issuerA
	if gramOnIssuerB {
		gramIssuer = issuerB
	}
	seedGramSession(t, ctx, ti, subject, gramIssuer, slug, 24*time.Hour)

	return session.ID, issuerA, issuerB, authCtx.ActiveOrganizationID
}

func TestRefreshSweep_FindsGrantAfterMintingIssuerSoftDeleted(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID, issuerA, _, org := seedSweepSharedGrant(t, ctx, ti, "sweep-v2-deleted-a", true)
	err := testrepo.New(ti.conn).ForceSoftDeleteUserSessionIssuer(ctx, testrepo.ForceSoftDeleteUserSessionIssuerParams{
		ID:        issuerA,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)

	window := newSweepWindow()
	q := repo.New(ti.conn)
	rows, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sessionID, rows[0].ID)
	require.Equal(t, org, rows[0].OrganizationID)

	candidate, err := q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, org))
	require.NoError(t, err)
	require.Equal(t, sessionID, candidate.RemoteSession.ID)
	require.Equal(t, issuerA, candidate.RemoteSession.UserSessionIssuerID)
}

func TestRefreshSweep_SkipsWhenLiveBindingHasNoGramSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID, issuerA, _, _ := seedSweepSharedGrant(t, ctx, ti, "sweep-v2-session-on-a", false)
	err := testrepo.New(ti.conn).ForceSoftDeleteUserSessionIssuer(ctx, testrepo.ForceSoftDeleteUserSessionIssuerParams{
		ID:        issuerA,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)

	rows, err := repo.New(ti.conn).ClaimDueRemoteSessionRefreshCandidates(ctx, newSweepWindow().claimParams())
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, sessionID, row.ID)
	}
}

// A disabled organization's grants are never refreshed, whichever path reaches
// them; the same grant is claimed while the organization is enabled.
func TestRefreshSweep_SkipsDisabledOrganization(t *testing.T) {
	t.Parallel()

	t.Run("attachment", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestService(t)
		auth, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		q := repo.New(ti.conn)
		fixtures := testrepo.New(ti.conn)
		agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Keepalive agent"})
		require.NoError(t, err)
		issuer := createRemoteIssuer(t, ctx, ti, "disabled-org-provider", "")
		config := createUserSessionIssuer(t, ctx, ti.conn, "disabled-org-runtime")
		source := createUserSessionIssuer(t, ctx, ti.conn, "disabled-org-source")
		client := createRemoteClient(t, ctx, ti, issuer, config.String(), "disabled-org-client")
		session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), source.String(), client)
		_, err = q.AttachPrincipalRemoteSessionBinding(ctx, repo.AttachPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionID: session.ID, SubjectUrn: session.SubjectUrn.String()})
		require.NoError(t, err)
		_, err = fixtures.EnableAttachmentSourceRefreshFixture(ctx, testrepo.EnableAttachmentSourceRefreshFixtureParams{ID: session.ID, UpdatedAt: conv.ToPGTimestamptz(time.Now().Add(-25 * time.Hour))})
		require.NoError(t, err)

		window := newSweepWindow()
		requireAttachmentRefreshReach(t, ctx, q, window, session.ID, auth.ActiveOrganizationID, true)
		_, err = fixtures.ClearAttachmentRefreshClaimFixture(ctx, session.ID)
		require.NoError(t, err)

		require.NoError(t, fixtures.DisableDelegationOrganizationFixture(ctx, auth.ActiveOrganizationID))
		requireAttachmentRefreshReach(t, ctx, q, window, session.ID, auth.ActiveOrganizationID, false)
	})

	t.Run("offered registration", func(t *testing.T) {
		t.Parallel()
		ctx, o := seedOfferedRegistration(t, "sweep-disabled-org", "https://issuer.example.com/sweep-disabled-org")
		sessionID := o.grant(t, ctx, o.signIn, true, true)
		seedGramSession(t, ctx, o.ti, o.subject, o.signIn, "sweep-disabled-org", 24*time.Hour)
		q := repo.New(o.ti.conn)
		fixtures := testrepo.New(o.ti.conn)
		window := newSweepWindow()

		_, err := q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, o.organization))
		require.NoError(t, err)
		rows, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, sessionID, rows[0].ID)
		_, err = fixtures.ClearAttachmentRefreshClaimFixture(ctx, sessionID)
		require.NoError(t, err)

		require.NoError(t, fixtures.DisableDelegationOrganizationFixture(ctx, o.organization))
		rows, err = q.ClaimDueRemoteSessionRefreshCandidates(ctx, window.claimParams())
		require.NoError(t, err)
		require.Empty(t, rows)
		_, err = q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, o.organization))
		require.ErrorIs(t, err, pgx.ErrNoRows, "the claim and its re-check agree")
	})
}
