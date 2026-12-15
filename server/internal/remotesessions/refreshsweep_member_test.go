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
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	signinsrepo "github.com/speakeasy-api/gram/server/internal/signins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// memberRefreshWindow runs the refresh sweep queries under a member refresh policy.
type memberRefreshWindow struct {
	sweepWindow
	policy remotesessions.BackgroundRefreshPolicy
}

func newMemberRefreshWindow(policy remotesessions.BackgroundRefreshPolicy) memberRefreshWindow {
	return memberRefreshWindow{sweepWindow: newSweepWindow(), policy: policy}
}

func (w memberRefreshWindow) claimParams() repo.ClaimDueRemoteSessionRefreshCandidatesParams {
	params := w.sweepWindow.claimParams()
	params.MemberRefreshRolloutAt = w.policy.RolloutAtParam()
	params.MemberRefreshIdleCutoff = w.policy.IdleCutoffParam(w.now)
	return params
}

func (w memberRefreshWindow) candidateParams(id uuid.UUID, org string) repo.GetDueRemoteSessionRefreshCandidateParams {
	params := w.sweepWindow.candidateParams(id, org)
	params.MemberRefreshRolloutAt = w.policy.RolloutAtParam()
	params.MemberRefreshIdleCutoff = w.policy.IdleCutoffParam(w.now)
	return params
}

// claimed reports whether the claim returned id, and whether the per-candidate
// re-read agrees with it.
func (w memberRefreshWindow) claimed(t *testing.T, ctx context.Context, q *repo.Queries, id uuid.UUID, org string) bool {
	t.Helper()
	_, candidateErr := q.GetDueRemoteSessionRefreshCandidate(ctx, w.candidateParams(id, org))
	if candidateErr != nil {
		require.ErrorIs(t, candidateErr, pgx.ErrNoRows)
	}
	rows, err := q.ClaimDueRemoteSessionRefreshCandidates(ctx, w.claimParams())
	require.NoError(t, err)
	found := false
	for _, row := range rows {
		if row.ID == id {
			found = true
		}
	}
	require.Equal(t, found, candidateErr == nil, "the claim and the re-read must agree")
	return found
}

func enabledPolicy(rolloutAt time.Time) remotesessions.BackgroundRefreshPolicy {
	return remotesessions.BackgroundRefreshPolicy{RolloutAt: rolloutAt}
}

// seedMemberGrant seeds a due grant with no live MCP sign-in whose subject is
// a current member of the organization.
func seedMemberGrant(t *testing.T, ctx context.Context, ti *testInstance, slug string) (uuid.UUID, string, string) {
	t.Helper()
	sessionID, org := seedSweepSession(t, ctx, ti, slug, true, true, 25*time.Hour, false)
	userID := "subject-" + slug
	seedUser(t, ctx, ti.conn, userID, slug+"@example.com", slug)
	require.NoError(t, testrepo.New(ti.conn).CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: org, UserID: conv.ToPGText(userID)}))
	return sessionID, org, userID
}

func setGrantLastUsed(t *testing.T, ctx context.Context, ti *testInstance, sessionID uuid.UUID, lastUsed pgtype.Timestamptz) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NoError(t, repo.New(ti.conn).SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: conv.ToPGTimestamptz(time.Now().Add(-200 * 24 * time.Hour)),
		LastUsedAt:   lastUsed,
		ID:           sessionID,
		ProjectID:    conv.ToNullUUID(*authCtx.ProjectID),
	}))
}

func TestMemberRefresh_LapsedSignInKeepsRefreshingWhenEnabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-lapsed")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-10*24*time.Hour)))
	q := repo.New(ti.conn)

	require.False(t, newMemberRefreshWindow(remotesessions.BackgroundRefreshPolicy{}).claimed(t, ctx, q, sessionID, org),
		"without the rollout set, a grant still needs a live sign-in")
	require.True(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, q, sessionID, org),
		"a member's grant used within the default window refreshes without a live sign-in")
}

func TestMemberRefresh_IdleBeyondDefaultWindowStops(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-idle")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-remotesessions.DefaultBackgroundRefreshIdleWindow-24*time.Hour)))

	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org))
}

func TestMemberRefresh_NeverUsedCountsAsUsedAtRollout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-never-used")
	setGrantLastUsed(t, ctx, ti, sessionID, pgtype.Timestamptz{})
	q := repo.New(ti.conn)

	require.True(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-24*time.Hour))).claimed(t, ctx, q, sessionID, org),
		"a never-used grant counts as used at a recent rollout")

	// Make it due again for the next window.
	require.NoError(t, testrepo.New(ti.conn).SetRemoteSessionValidationTrackingFixture(ctx, testrepo.SetRemoteSessionValidationTrackingFixtureParams{
		LastValidatedAt:      pgtype.Timestamptz{},
		LastRefreshAttemptAt: pgtype.Timestamptz{},
		CreatedAt:            pgtype.Timestamptz{},
		ID:                   sessionID,
		ProjectID:            conv.ToNullUUID(projectIDFromContext(t, ctx)),
	}))
	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-remotesessions.DefaultBackgroundRefreshIdleWindow-24*time.Hour))).claimed(t, ctx, q, sessionID, org),
		"a rollout further back than the default window no longer covers a never-used grant")
}

func TestMemberRefresh_ReauthorizationCountsAsUse(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-reauthorized")
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	// Re-authorized 10 days ago and not used since: last use is cleared.
	require.NoError(t, repo.New(ti.conn).SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: conv.ToPGTimestamptz(time.Now().Add(-10 * 24 * time.Hour)),
		LastUsedAt:   pgtype.Timestamptz{},
		ID:           sessionID,
		ProjectID:    conv.ToNullUUID(*authCtx.ProjectID),
	}))

	require.True(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-remotesessions.DefaultBackgroundRefreshIdleWindow-24*time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org),
		"a grant re-authorized after an old rollout counts as used when it was authorized")
}

func TestMemberRefresh_ClientInactivityTimeoutWins(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)

	live, liveOrg, _ := seedMemberGrant(t, ctx, ti, "member-client-live")
	setGrantLastUsed(t, ctx, ti, live, conv.ToPGTimestamptz(time.Now().Add(-remotesessions.DefaultBackgroundRefreshIdleWindow-24*time.Hour)))
	require.NoError(t, q.SetRemoteSessionDeadlinesFixture(ctx, repo.SetRemoteSessionDeadlinesFixtureParams{
		SessionExpiresAt:     pgtype.Timestamptz{},
		SessionIdleExpiresAt: conv.ToPGTimestamptz(time.Now().Add(24 * time.Hour)),
		ID:                   live,
	}))
	require.True(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, q, live, liveOrg),
		"a client's own inactivity timeout replaces the default window")

	expired, expiredOrg, _ := seedMemberGrant(t, ctx, ti, "member-client-expired")
	setGrantLastUsed(t, ctx, ti, expired, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))
	require.NoError(t, q.SetRemoteSessionDeadlinesFixture(ctx, repo.SetRemoteSessionDeadlinesFixtureParams{
		SessionExpiresAt:     pgtype.Timestamptz{},
		SessionIdleExpiresAt: conv.ToPGTimestamptz(time.Now().Add(-time.Minute)),
		ID:                   expired,
	}))
	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, q, expired, expiredOrg),
		"a grant past its stored inactivity deadline never refreshes")

	maxed, maxedOrg, _ := seedMemberGrant(t, ctx, ti, "member-client-maxed")
	setGrantLastUsed(t, ctx, ti, maxed, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))
	require.NoError(t, q.SetRemoteSessionDeadlinesFixture(ctx, repo.SetRemoteSessionDeadlinesFixtureParams{
		SessionExpiresAt:     conv.ToPGTimestamptz(time.Now().Add(-time.Minute)),
		SessionIdleExpiresAt: pgtype.Timestamptz{},
		ID:                   maxed,
	}))
	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, q, maxed, maxedOrg),
		"a grant past its maximum never refreshes")
}

func TestMemberRefresh_RemovedMemberStops(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-removed")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))
	require.NoError(t, testrepo.New(ti.conn).ForceSoftDeleteOrganizationUserRelationshipsFixture(ctx, org))

	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org))
}

func TestMemberRefresh_DeletedUserStops(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, userID := seedMemberGrant(t, ctx, ti, "member-deleted-user")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))
	require.NoError(t, testrepo.New(ti.conn).SetUserLifecycleFixture(ctx, testrepo.SetUserLifecycleFixtureParams{
		DeletedAt:       conv.ToPGTimestamptz(time.Now()),
		WorkosDeletedAt: pgtype.Timestamptz{},
		LastLogin:       pgtype.Timestamptz{},
		ID:              userID,
	}))

	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org))
}

func TestMemberRefresh_NonMemberStillNeedsLiveSignIn(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	// The subject has no users row or membership, as with a subject that is
	// not a person in the organization.
	sessionID, org := seedSweepSession(t, ctx, ti, "member-none", true, true, 25*time.Hour, false)
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))

	require.False(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org))
}

func TestMemberRefresh_LiveSignInStillQualifiesWhenEnabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	// No membership, but a live sign-in: the existing rule still applies.
	sessionID, org := seedSweepSession(t, ctx, ti, "member-live-sign-in", true, true, 25*time.Hour, true)

	require.True(t, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).claimed(t, ctx, repo.New(ti.conn), sessionID, org))
}

func TestMemberRefresh_RecheckFamilyMatchesRefresh(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org := seedRecheckSession(t, ctx, ti, "member-recheck", pastInterval(recheckSeed{}))
	userID := "subject-member-recheck"
	seedUser(t, ctx, ti.conn, userID, "member-recheck@example.com", "member-recheck")
	require.NoError(t, testrepo.New(ti.conn).CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: org, UserID: conv.ToPGText(userID)}))
	q := repo.New(ti.conn)

	window := newRecheckWindow()
	off := window.claimParams()
	rows, err := q.ClaimDueRemoteSessionRecheckCandidates(ctx, off)
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, sessionID, row.ID, "without the rollout set, a re-check still needs a live sign-in")
	}

	policy := enabledPolicy(time.Now().Add(-time.Hour))
	on := window.claimParams()
	on.MemberRefreshRolloutAt = policy.RolloutAtParam()
	on.MemberRefreshIdleCutoff = policy.IdleCutoffParam(window.now)
	rows, err = q.ClaimDueRemoteSessionRecheckCandidates(ctx, on)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sessionID, rows[0].ID)

	candidate := window.candidateParams(sessionID, org)
	_, err = q.GetDueRemoteSessionRecheckCandidate(ctx, candidate)
	require.ErrorIs(t, err, pgx.ErrNoRows, "the re-read applies the same rule: off without the rollout")
	candidate.MemberRefreshRolloutAt = policy.RolloutAtParam()
	candidate.MemberRefreshIdleCutoff = policy.IdleCutoffParam(window.now)
	_, err = q.GetDueRemoteSessionRecheckCandidate(ctx, candidate)
	require.NoError(t, err)

	cleared, err := q.ClearRemoteSessionRecheckLease(ctx, repo.ClearRemoteSessionRecheckLeaseParams{
		ID:                      sessionID,
		OrganizationIds:         rows[0].OrganizationIds,
		ClaimedAt:               rows[0].ClaimedAt,
		NowTs:                   conv.ToPGTimestamptz(window.now),
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(window.now),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), cleared)
}

// An administrator revoking the person's sign-ins after the grant was last
// used ends the member path, unlike a sign-in that simply expired. Use after
// the revocation, which needs a new sign-in, brings it back.
func TestMemberRefresh_AdminRevocationStops(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, userID := seedMemberGrant(t, ctx, ti, "member-revoked")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-time.Hour)))
	cutoffs, err := signinsrepo.New(ti.conn).RaiseRevocationCutoffs(ctx, signinsrepo.RaiseRevocationCutoffsParams{UserID: userID, OrganizationIds: []string{org}})
	require.NoError(t, err)
	require.Len(t, cutoffs, 1)
	q := repo.New(ti.conn)
	policy := enabledPolicy(time.Now().Add(-time.Hour))

	require.False(t, newMemberRefreshWindow(policy).claimed(t, ctx, q, sessionID, org),
		"a revocation after the last use ends the member path")

	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(cutoffs[0].Time.Add(time.Second)))
	require.True(t, newMemberRefreshWindow(policy).claimed(t, ctx, q, sessionID, org),
		"use after the revocation qualifies again")
}

// When only the member rule qualifies and the client sets no inactivity
// timeout, the send guard's deadline is the end of the default window, so a
// grant that crosses it during setup is not sent upstream. A grant that
// qualifies another way keeps its stored deadlines.
func TestMemberRefresh_SendGuardCarriesDefaultWindow(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	policy := enabledPolicy(time.Now().Add(-time.Hour))

	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-deadline")
	lastUsed := time.Now().Add(-10 * 24 * time.Hour)
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(lastUsed))
	window := newMemberRefreshWindow(policy)
	candidate, err := q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(sessionID, org))
	require.NoError(t, err)
	require.True(t, candidate.LifetimeDeadline.Valid)
	require.WithinDuration(t, lastUsed.Add(remotesessions.DefaultBackgroundRefreshIdleWindow), candidate.LifetimeDeadline.Time, time.Minute)

	live, liveOrg := seedSweepSession(t, ctx, ti, "member-deadline-live", true, true, 25*time.Hour, true)
	setGrantLastUsed(t, ctx, ti, live, conv.ToPGTimestamptz(lastUsed))
	candidate, err = q.GetDueRemoteSessionRefreshCandidate(ctx, window.candidateParams(live, liveOrg))
	require.NoError(t, err)
	require.False(t, candidate.LifetimeDeadline.Valid, "a grant with a live sign-in keeps its stored deadlines, here none")
}

// Turning the member rule on never changes the resource chosen for a grant
// that already refreshes. Here an agent attachment keeps the grant alive and a
// typed offer only the member rule admits would otherwise win.
func TestMemberRefresh_KeepsResourceOfGrantThatAlreadyRefreshes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	q := repo.New(ti.conn)
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID, Name: "Keepalive agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "member-resource-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "member-resource-runtime")
	source := createUserSessionIssuer(t, ctx, ti.conn, "member-resource-source")
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "member-resource-client")
	clientUUID, err := uuid.Parse(client)
	require.NoError(t, err)
	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), source.String(), client)
	_, err = q.AttachPrincipalRemoteSessionBinding(ctx, repo.AttachPrincipalRemoteSessionBindingParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionID: session.ID, SubjectUrn: session.SubjectUrn.String()})
	require.NoError(t, err)
	_, err = testrepo.New(ti.conn).EnableAttachmentSourceRefreshFixture(ctx, testrepo.EnableAttachmentSourceRefreshFixtureParams{ID: session.ID, UpdatedAt: conv.ToPGTimestamptz(time.Now().Add(-25 * time.Hour))})
	require.NoError(t, err)
	// A typed offer through the grant's own sign-in, which has no live session.
	seedSweepOffer(t, ctx, ti, auth.ActiveOrganizationID, *auth.ProjectID, source, clientUUID, "member-resource-offer")

	off, err := q.GetDueRemoteSessionRefreshCandidate(ctx, newMemberRefreshWindow(remotesessions.BackgroundRefreshPolicy{}).candidateParams(session.ID, auth.ActiveOrganizationID))
	require.NoError(t, err)
	on, err := q.GetDueRemoteSessionRefreshCandidate(ctx, newMemberRefreshWindow(enabledPolicy(time.Now().Add(-time.Hour))).candidateParams(session.ID, auth.ActiveOrganizationID))
	require.NoError(t, err)
	require.Equal(t, off.Resources, on.Resources)
	require.Equal(t, off.LifetimeDeadline, on.LifetimeDeadline)
}

// A member-only typed-offer grant in a disabled organization is not claimed
// for a re-check, so it never takes a lease or a batch slot.
func TestMemberRefresh_RecheckSkipsDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org := seedRecheckSession(t, ctx, ti, "member-recheck-disabled", pastInterval(recheckSeed{}))
	userID := "subject-member-recheck-disabled"
	seedUser(t, ctx, ti.conn, userID, "member-recheck-disabled@example.com", "member-recheck-disabled")
	require.NoError(t, testrepo.New(ti.conn).CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: org, UserID: conv.ToPGText(userID)}))
	require.NoError(t, testrepo.New(ti.conn).DisableDelegationOrganizationFixture(ctx, org))

	window := newRecheckWindow()
	policy := enabledPolicy(time.Now().Add(-time.Hour))
	params := window.claimParams()
	params.MemberRefreshRolloutAt = policy.RolloutAtParam()
	params.MemberRefreshIdleCutoff = policy.IdleCutoffParam(window.now)
	rows, err := repo.New(ti.conn).ClaimDueRemoteSessionRecheckCandidates(ctx, params)
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, sessionID, row.ID)
	}
}

// A claimed re-check lease is released even when the member rule's inactivity
// window closed after the claim.
func TestMemberRefresh_RecheckLeaseReleasedAfterWindowCloses(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org := seedRecheckSession(t, ctx, ti, "member-recheck-lease", pastInterval(recheckSeed{}))
	userID := "subject-member-recheck-lease"
	seedUser(t, ctx, ti.conn, userID, "member-recheck-lease@example.com", "member-recheck-lease")
	require.NoError(t, testrepo.New(ti.conn).CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: org, UserID: conv.ToPGText(userID)}))
	q := repo.New(ti.conn)

	window := newRecheckWindow()
	policy := enabledPolicy(time.Now().Add(-time.Hour))
	params := window.claimParams()
	params.MemberRefreshRolloutAt = policy.RolloutAtParam()
	params.MemberRefreshIdleCutoff = policy.IdleCutoffParam(window.now)
	rows, err := q.ClaimDueRemoteSessionRecheckCandidates(ctx, params)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sessionID, rows[0].ID)

	// Past the default window, the grant no longer qualifies...
	closed := window.now.Add(remotesessions.DefaultBackgroundRefreshIdleWindow + 24*time.Hour)
	release := repo.ClearRemoteSessionRecheckLeaseParams{
		ID:                      sessionID,
		OrganizationIds:         rows[0].OrganizationIds,
		ClaimedAt:               rows[0].ClaimedAt,
		NowTs:                   conv.ToPGTimestamptz(window.now),
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(closed),
	}
	cleared, err := q.ClearRemoteSessionRecheckLease(ctx, release)
	require.NoError(t, err)
	require.Zero(t, cleared)

	// ...but the release cutoff still frees its unused lease.
	release.MemberRefreshIdleCutoff = policy.LeaseReleaseIdleCutoffParam()
	cleared, err = q.ClearRemoteSessionRecheckLease(ctx, release)
	require.NoError(t, err)
	require.Equal(t, int64(1), cleared)
}

func TestParseBackgroundRefreshRolloutAt(t *testing.T) {
	t.Parallel()

	off, err := remotesessions.ParseBackgroundRefreshRolloutAt("  ")
	require.NoError(t, err)
	require.False(t, off.Enabled())

	on, err := remotesessions.ParseBackgroundRefreshRolloutAt("2026-12-15T00:00:00Z")
	require.NoError(t, err)
	require.True(t, on.Enabled())
	require.True(t, on.RolloutAtParam().Valid)

	_, err = remotesessions.ParseBackgroundRefreshRolloutAt("0001-01-01T00:00:00Z")
	require.Error(t, err, "the zero instant would silently turn the rule off")

	_, err = remotesessions.ParseBackgroundRefreshRolloutAt("tomorrow")
	require.Error(t, err)
}

// An attachment that cannot route does not hide a member-only placement that
// can: legacy placements come first, and member-only ones follow as the
// fallback the probe loop tries when none of those can present the grant.
func TestMemberRefresh_RecheckFallsBackWhenAttachmentCannotRoute(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	org := auth.ActiveOrganizationID
	project := *auth.ProjectID
	q := repo.New(ti.conn)
	fixtures := testrepo.New(ti.conn)
	agent, err := agentrepo.New(ti.conn).CreateAgent(ctx, agentrepo.CreateAgentParams{OrganizationID: org, OwnerUserID: auth.UserID, Name: "Keepalive agent"})
	require.NoError(t, err)
	issuer := createRemoteIssuer(t, ctx, ti, "member-fallback-provider", "")
	config := createUserSessionIssuer(t, ctx, ti.conn, "member-fallback-runtime")
	source := createUserSessionIssuer(t, ctx, ti.conn, "member-fallback-source")
	client := createRemoteClient(t, ctx, ti, issuer, config.String(), "member-fallback-client")
	clientUUID, err := uuid.Parse(client)
	require.NoError(t, err)
	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(auth.UserID), source.String(), client)
	// The attachment has neither a typed offer nor a server association, so it
	// reaches the grant but cannot route it.
	_, err = q.AttachPrincipalRemoteSessionBinding(ctx, repo.AttachPrincipalRemoteSessionBindingParams{ProjectID: project, OrganizationID: org, PrincipalID: agent.ID, UserSessionIssuerID: config, RemoteSessionID: session.ID, SubjectUrn: session.SubjectUrn.String()})
	require.NoError(t, err)
	require.NoError(t, fixtures.SetRemoteSessionValidationTrackingFixture(ctx, testrepo.SetRemoteSessionValidationTrackingFixtureParams{
		ID: session.ID, ProjectID: conv.ToNullUUID(project), CreatedAt: conv.ToPGTimestamptz(time.Now().Add(-25 * time.Hour)),
	}))
	// A typed offer through the grant's own sign-in, which has no live session,
	// so only the member rule admits it.
	offered := seedRemoteMcpServerForLogin(t, ctx, ti.conn, project, source, "member-fallback-offer", "https://member-fallback-offer.example.test/mcp")
	offerRegistration(t, ctx, ti.conn, org, project, offered, clientUUID)
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{ProjectID: project, McpServerID: conv.ToNullUUID(offered), Slug: "member-fallback-offer"})
	require.NoError(t, err)

	window := newRecheckWindow()
	policy := enabledPolicy(time.Now().Add(-time.Hour))
	params := repo.GetRemoteSessionRecheckEndpointsParams{
		ID: session.ID, UserSessionIssuerID: session.UserSessionIssuerID, UpdatedAt: session.UpdatedAt, GrantGeneration: session.GrantGeneration,
		OrganizationIds: []string{org}, NowTs: conv.ToPGTimestamptz(window.now),
	}
	endpoints, err := q.GetRemoteSessionRecheckEndpoints(ctx, params)
	require.NoError(t, err)
	require.Empty(t, endpoints, "without the rollout, the unroutable attachment leaves nothing to probe")

	params.MemberRefreshRolloutAt = policy.RolloutAtParam()
	params.MemberRefreshIdleCutoff = policy.IdleCutoffParam(window.now)
	endpoints, err = q.GetRemoteSessionRecheckEndpoints(ctx, params)
	require.NoError(t, err)
	require.Len(t, endpoints, 1, "the member-only offer is the fallback")
	require.Equal(t, "member-fallback-offer", endpoints[0].Slug)

	// Once the attachment can route, its placement comes first and the
	// member-only one stays behind it.
	attached := seedRemoteMcpServerForLogin(t, ctx, ti.conn, project, config, "member-fallback-attached", "https://member-fallback-attached.example.test/mcp")
	require.NoError(t, fixtures.InsertMCPServerRemoteSessionClientFixture(ctx, testrepo.InsertMCPServerRemoteSessionClientFixtureParams{
		ProjectID: project, OrganizationID: org, McpServerID: attached, RemoteSessionClientID: session.RemoteSessionClientID,
	}))
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{ProjectID: project, McpServerID: conv.ToNullUUID(attached), Slug: "member-fallback-attached"})
	require.NoError(t, err)
	endpoints, err = q.GetRemoteSessionRecheckEndpoints(ctx, params)
	require.NoError(t, err)
	require.Len(t, endpoints, 2)
	require.Equal(t, "member-fallback-attached", endpoints[0].Slug)
	require.Equal(t, "member-fallback-offer", endpoints[1].Slug)
}
