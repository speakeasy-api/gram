package remotesessions_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	orgsessionsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_sessions"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// storedSession reads a session row as stored, tombstoned or not.
func storedSession(t *testing.T, ctx context.Context, db repo.DBTX, id uuid.UUID) repo.RemoteSession {
	t.Helper()

	row, err := repo.New(db).GetRemoteSessionRowFixture(ctx, id)
	require.NoError(t, err)
	return row
}

// requireEndedReason asserts the row records want, stamped by the statement
// that cleared or removed the grant.
func requireEndedReason(t *testing.T, row repo.RemoteSession, want remotesessions.EndedReason) {
	t.Helper()

	require.Equal(t, pgtype.Text{String: string(want), Valid: true}, row.EndedReason)
	require.True(t, row.EndedAt.Valid)
	stampedBy := row.UpdatedAt.Time
	if row.DeletedAt.Valid {
		stampedBy = row.DeletedAt.Time
	}
	require.True(t, stampedBy.Equal(row.EndedAt.Time), "ended_at is the instant of the statement that ended the grant")
}

func requireNotEnded(t *testing.T, row repo.RemoteSession) {
	t.Helper()

	require.False(t, row.EndedReason.Valid, "no ended reason")
	require.False(t, row.EndedAt.Valid, "no ended time")
}

func TestEndedReason_InvalidGrantRecordsRenewalRefused(t *testing.T) {
	t.Parallel()

	active, failure, _ := refreshNowAgainstUpstreamError(t, "ended-invalid-grant", http.StatusBadRequest, `{"error":"invalid_grant"}`)
	require.Equal(t, remotesessionmetrics.RefreshOutcomeInvalidGrant, failure.Outcome)
	require.False(t, active.RefreshTokenEncrypted.Valid)
	requireEndedReason(t, active, remotesessions.EndedReasonRenewalRefused)
}

func TestEndedReason_TransientRefreshFailureRecordsNothing(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"temporarily unavailable": {status: http.StatusServiceUnavailable, body: `{"error":"temporarily_unavailable"}`},
		"server error":            {status: http.StatusInternalServerError, body: `{"error":"server_error"}`},
		"rate limited":            {status: http.StatusTooManyRequests, body: `{"error":"slow_down"}`},
		"client misconfigured":    {status: http.StatusUnauthorized, body: `{"error":"unauthorized_client"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			active, _, _ := refreshNowAgainstUpstreamError(t, "ended-transient-"+uuid.NewString()[:6], tc.status, tc.body)
			require.True(t, active.RefreshTokenEncrypted.Valid, "the grant survives")
			requireNotEnded(t, active)
		})
	}
}

// A refresh that succeeds never touches the ended columns.
func TestEndedReason_SuccessfulRefreshLeavesThem(t *testing.T) {
	t.Parallel()

	ctx, env := newSyntheticExpiryEnv(t, "ended-refresh-ok", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") != "refresh_token" {
			_, _ = w.Write([]byte(`{"access_token":"first-access","refresh_token":"first-refresh","expires_in":60}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600}`))
	})

	stampedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	stamped, err := env.q.SetRemoteSessionEndedFixture(ctx, repo.SetRemoteSessionEndedFixtureParams{
		EndedReason: string(remotesessions.EndedReasonRenewalRefused),
		EndedAt:     pgtype.Timestamptz{Time: stampedAt, InfinityModifier: pgtype.Finite, Valid: true},
		ID:          env.session.ID,
		ProjectID:   uuid.NullUUID{UUID: env.projectID, Valid: true},
	})
	require.NoError(t, err)
	require.Equal(t, env.session.UpdatedAt, stamped.UpdatedAt, "the fixture keeps the refresh CAS token")

	result, err := env.refresher.RefreshNow(ctx, stamped, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
	require.NoError(t, err)
	require.Equal(t, remotesessionmetrics.RefreshOutcomeRefreshed, result.Outcome)

	after := storedSession(t, ctx, env.db, env.session.ID)
	require.NotEqual(t, env.session.UpdatedAt, after.UpdatedAt, "the refresh wrote the row")
	require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonRenewalRefused), Valid: true}, after.EndedReason)
	require.True(t, after.EndedAt.Time.Equal(stampedAt))
}

// The reason is written by the clear itself, so a clear that loses the
// compare-and-swap records nothing either.
func TestEndedReason_ClearThatLosesTheCompareAndSwapRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, env := newSyntheticExpiryEnv(t, "ended-cas-loss", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh"}`))
	})

	_, err := env.q.ClearRemoteSessionRefreshTokenAfterInvalidGrant(ctx, repo.ClearRemoteSessionRefreshTokenAfterInvalidGrantParams{
		EndedReason:           string(remotesessions.EndedReasonRenewalRefused),
		ID:                    env.session.ID,
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
		ExpectedUpdatedAt:     pgtype.Timestamptz{Time: env.session.UpdatedAt.Time.Add(-time.Second), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	after := storedSession(t, ctx, env.db, env.session.ID)
	require.True(t, after.RefreshTokenEncrypted.Valid)
	requireNotEnded(t, after)
}

// refusedRenewalEnv links a session, then has the provider refuse its renewal with invalid_grant.
func refusedRenewalEnv(t *testing.T, slug string) (context.Context, syntheticExpiryEnv, repo.RemoteSession) {
	t.Helper()

	ctx, env := newSyntheticExpiryEnv(t, slug, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") != "refresh_token" {
			_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":3600}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	_, err := env.refresher.RefreshNow(ctx, env.session, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
	require.Error(t, err)

	refused := storedSession(t, ctx, env.db, env.session.ID)
	requireEndedReason(t, refused, remotesessions.EndedReasonRenewalRefused)
	return ctx, env, refused
}

// A fresh authorization of the live row clears both columns.
func TestEndedReason_ReconnectClearsIt(t *testing.T) {
	t.Parallel()

	ctx, env, refused := refusedRenewalEnv(t, "ended-reconnect")

	reconnected, err := env.q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{
		SubjectUrn:             refused.SubjectUrn,
		UserSessionIssuerID:    refused.UserSessionIssuerID,
		RemoteSessionClientID:  refused.RemoteSessionClientID,
		AccessExpiresAt:        pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		AuthorizationExpiresAt: pgtype.Timestamptz{},
		RefreshExpiresAt:       pgtype.Timestamptz{},
		Scopes:                 []string{},
		Resource:               pgtype.Text{},
		UpstreamSubject:        pgtype.Text{},
		UpstreamEmail:          pgtype.Text{},
		UpstreamDisplayName:    pgtype.Text{},
		IdentitySource:         pgtype.Text{},
		Enrichment:             nil,
	})
	require.NoError(t, err)
	require.Equal(t, refused.ID, reconnected.ID, "the live row is authorized again in place")
	requireNotEnded(t, reconnected)
}

// A later end never relabels a grant that already ended, live or tombstoned.
func TestEndedReason_FirstReasonWins(t *testing.T) {
	t.Parallel()

	ctx, env, refused := refusedRenewalEnv(t, "ended-first-wins")

	n, err := env.mgr.DisconnectRemoteSession(ctx, env.subject, env.projectID, env.organizationID, refused.UserSessionIssuerID, env.clientID)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	tombstone := storedSession(t, ctx, env.db, refused.ID)
	require.True(t, tombstone.DeletedAt.Valid)
	require.Equal(t, refused.EndedReason, tombstone.EndedReason)
	require.Equal(t, refused.EndedAt, tombstone.EndedAt)

	require.NoError(t, env.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: refused.ID.String()}))
	again := storedSession(t, ctx, env.db, refused.ID)
	require.Equal(t, tombstone.DeletedAt, again.DeletedAt, "a tombstone is never removed again")
	require.Equal(t, refused.EndedReason, again.EndedReason)
	require.Equal(t, refused.EndedAt, again.EndedAt)
}

func TestEndedReason_DisconnectRecordsDisconnected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-disconnect", "", "", true)

	n, err := newDisconnectChallengeManager(t, ti).DisconnectRemoteSession(ctx, fx.subject, fx.projectID, fx.organizationID, fx.userIssuerID, fx.clientID)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, fx.sessionID), remotesessions.EndedReasonDisconnected)
}

func TestEndedReason_ProjectRevokeRecordsRevokedByAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-project-revoke", "", "", true)

	require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, fx.sessionID), remotesessions.EndedReasonRevokedByAdmin)
}

func TestEndedReason_OrganizationRevokeRecordsRevokedByAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createRemoteIssuer(t, ctx, ti, "ended-org-revoke-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "ended-org-revoke-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-org-revoke-client")
	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-org-revoke"), userIssuerID.String(), clientID)

	require.NoError(t, ti.service.RevokeSession(ctx, &orgsessionsgen.RevokeSessionPayload{ID: session.ID.String()}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, session.ID), remotesessions.EndedReasonRevokedByAdmin)
}

// Revoking all of a client's sessions records the reason on each of them and
// on no other client's sessions, in this organization or another.
func TestEndedReason_RevokeAllClientSessionsRecordsOnlyThatClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createRemoteIssuer(t, ctx, ti, "ended-revoke-all-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "ended-revoke-all-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-revoke-all-client")
	siblingID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-revoke-all-sibling")
	first := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-revoke-all-a"), userIssuerID.String(), clientID)
	second := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-revoke-all-b"), userIssuerID.String(), clientID)
	sibling := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-revoke-all-a"), userIssuerID.String(), siblingID)

	otherOrg := createOrganization(t, ctx, ti.conn, "ended-revoke-all-other")
	otherIssuer := seedOrgLevelRemoteIssuer(t, ctx, ti.conn, otherOrg, "ended-revoke-all-other-issuer")
	otherClient := seedOrgLevelRemoteClient(t, ctx, ti.conn, otherOrg, otherIssuer, "ended-revoke-all-other-client")
	other := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-revoke-all-other"), userIssuerID.String(), otherClient.String())

	result, err := ti.service.RevokeAllClientSessions(ctx, &orgsessionsgen.RevokeAllClientSessionsPayload{ClientID: clientID})
	require.NoError(t, err)
	require.Equal(t, 2, result.RevokedCount)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, first.ID), remotesessions.EndedReasonRevokedByAdmin)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, second.ID), remotesessions.EndedReasonRevokedByAdmin)

	_, err = ti.service.RevokeAllClientSessions(ctx, &orgsessionsgen.RevokeAllClientSessionsPayload{ClientID: otherClient.String()})
	requireOopsCode(t, err, oops.CodeNotFound)

	for _, id := range []uuid.UUID{sibling.ID, other.ID} {
		row := storedSession(t, ctx, ti.conn, id)
		require.False(t, row.DeletedAt.Valid)
		requireNotEnded(t, row)
	}
}

func TestEndedReason_SignInEndedRecordsSignInEnded(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-sign-in", "", "", true)

	creds, err := newTestUpstreamRevoker(t, ti).SoftDeleteSubjectSessions(ctx, ti.conn, fx.subject, fx.userIssuerID, fx.projectID, fx.organizationID, uuid.Nil)
	require.NoError(t, err)
	require.Len(t, creds, 1)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, fx.sessionID), remotesessions.EndedReasonSignInEnded)
}

func TestEndedReason_IssuerRetirementRecordsIssuerDeleted(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-issuer", "", "", true)

	require.NoError(t, testrepo.New(ti.conn).ForceSoftDeleteUserSessionIssuer(ctx, testrepo.ForceSoftDeleteUserSessionIssuerParams{ID: fx.userIssuerID, ProjectID: fx.projectID}))
	creds, err := newTestUpstreamRevoker(t, ti).RetireDeletedUserSessionIssuer(ctx, ti.conn, fx.userIssuerID, fx.projectID, fx.organizationID)
	require.NoError(t, err)
	require.Len(t, creds, 1)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, fx.sessionID), remotesessions.EndedReasonIssuerDeleted)
}

// A reason left from an earlier authorization of the same row (written before
// a reconnect that did not clear it) gives way to the next end.
func TestEndedReason_StaleReasonFromAnEarlierAuthorizationIsReplaced(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-stale", "", "", true)
	live := storedSession(t, ctx, ti.conn, fx.sessionID)
	_, err := repo.New(ti.conn).SetRemoteSessionEndedFixture(ctx, repo.SetRemoteSessionEndedFixtureParams{
		EndedReason: string(remotesessions.EndedReasonRenewalRefused),
		EndedAt:     pgtype.Timestamptz{Time: live.AuthorizedAt.Time.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		ID:          fx.sessionID,
		ProjectID:   uuid.NullUUID{UUID: fx.projectID, Valid: true},
	})
	require.NoError(t, err)

	require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, fx.sessionID), remotesessions.EndedReasonRevokedByAdmin)
}

// No reason, no date: an empty reason stores NULL in both columns.
func TestEndedReason_EmptyReasonStoresNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-empty", "", "", true)

	_, err := repo.New(ti.conn).RevokeRemoteSession(ctx, repo.RevokeRemoteSessionParams{
		EndedReason:    "",
		ID:             fx.sessionID,
		ProjectID:      fx.projectID,
		OrganizationID: fx.organizationID,
	})
	require.NoError(t, err)

	row := storedSession(t, ctx, ti.conn, fx.sessionID)
	require.True(t, row.DeletedAt.Valid)
	requireNotEnded(t, row)
}

// Removing your own connection from your own signed-in session is a disconnect;
// the same removal through an API key is not, since a key's user is its creator.
func TestEndedReason_ProjectRevokeOfOwnConnection(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createRemoteIssuer(t, ctx, ti, "ended-own-revoke-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "ended-own-revoke-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-own-revoke-client")
	viaSession := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(authCtx.UserID), userIssuerID.String(), clientID)

	sessionAuth := *authCtx
	sessionAuth.SessionID = new("ended-own-revoke-session")
	sessionCtx := contextvalues.WithValidatedGramSession(ctx, &sessionAuth, false)
	require.NoError(t, ti.service.RevokeRemoteSession(sessionCtx, &gen.RevokeRemoteSessionPayload{ID: viaSession.ID.String()}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, viaSession.ID), remotesessions.EndedReasonDisconnected)

	viaKey := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(authCtx.UserID), userIssuerID.String(), clientID)
	require.NoError(t, ti.service.RevokeRemoteSession(asLegacyAPIKey(t, ctx), &gen.RevokeRemoteSessionPayload{ID: viaKey.ID.String()}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, viaKey.ID), remotesessions.EndedReasonRevokedByAdmin)
}

// A re-consent through another organization replaces the grant. Its tombstone
// records no reason of its own, drops one left from an earlier authorization,
// and keeps one from the current authorization.
func TestEndedReason_ReconsentInAnotherOrganizationRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createRemoteIssuer(t, ctx, ti, "ended-reconsent-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "ended-reconsent-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-reconsent-client")

	otherOrg := createOrganization(t, ctx, ti.conn, "ended-reconsent-other")
	otherProject, err := testrepo.New(ti.conn).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID: uuid.New(), Name: "Other", Slug: "ended-reconsent-other-project", OrganizationID: otherOrg,
	})
	require.NoError(t, err)
	otherSignIn := createUserSessionIssuerInProject(t, ctx, ti.conn, otherProject, "ended-reconsent-other-usi")

	q := repo.New(ti.conn)
	reconsent := func(subject urn.SessionSubject, endedAt func(repo.RemoteSession) time.Time) repo.RemoteSession {
		t.Helper()
		session := insertRemoteSession(t, ctx, ti.conn, subject, otherSignIn.String(), clientID)
		if endedAt != nil {
			_, err := q.SetRemoteSessionEndedFixture(ctx, repo.SetRemoteSessionEndedFixtureParams{
				EndedReason: string(remotesessions.EndedReasonRenewalRefused),
				EndedAt:     pgtype.Timestamptz{Time: endedAt(session), InfinityModifier: pgtype.Finite, Valid: true},
				ID:          session.ID,
				ProjectID:   uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
			})
			require.NoError(t, err)
		}
		n, err := q.SoftDeleteRemoteSessionConsentedInOtherOrganization(ctx, repo.SoftDeleteRemoteSessionConsentedInOtherOrganizationParams{
			SubjectUrn:            subject,
			RemoteSessionClientID: uuid.MustParse(clientID),
			OrganizationID:        authCtx.ActiveOrganizationID,
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), n)
		row := storedSession(t, ctx, ti.conn, session.ID)
		require.True(t, row.DeletedAt.Valid)
		return row
	}

	requireNotEnded(t, reconsent(urn.NewUserSubject("ended-reconsent-plain"), nil))
	requireNotEnded(t, reconsent(urn.NewUserSubject("ended-reconsent-stale"), func(s repo.RemoteSession) time.Time { return s.AuthorizedAt.Time.Add(-time.Hour) }))

	current := reconsent(urn.NewUserSubject("ended-reconsent-current"), func(s repo.RemoteSession) time.Time { return s.AuthorizedAt.Time.Add(time.Minute) })
	require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonRenewalRefused), Valid: true}, current.EndedReason)
}

// With only a maximum duration set, the grant ended at authorization plus that maximum.
func TestEndedReason_SessionLimitWithOnlyAMaximum(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createRemoteIssuer(t, ctx, ti, "ended-max-only-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "ended-max-only-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "ended-max-only-client")
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(8 * 3600)})
	require.NoError(t, err)

	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("ended-max-only"), userIssuerID.String(), clientID)
	authorizedAt := time.Now().Add(-9 * time.Hour).Truncate(time.Microsecond)
	require.NoError(t, repo.New(ti.conn).SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, InfinityModifier: pgtype.Finite, Valid: true},
		LastUsedAt:   pgtype.Timestamptz{},
		ID:           session.ID,
		ProjectID:    uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	}))

	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(0)})
	require.NoError(t, err)

	row := storedSession(t, ctx, ti.conn, session.ID)
	require.True(t, row.DeletedAt.Valid)
	require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonSessionLimitReached), Valid: true}, row.EndedReason)
	require.True(t, authorizedAt.Add(8*time.Hour).Equal(row.EndedAt.Time), "want %s, got %s", authorizedAt.Add(8*time.Hour), row.EndedAt.Time)
}

// Destroying platform-key copies after a move to customer-managed keys is not an end of the connection.
func TestEndedReason_ClearingPlatformKeyCopiesRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-platform-copy", "", "", true)

	_, err := repo.New(ti.conn).ClearRemoteSessionRefreshTokenPlatformCopies(ctx, repo.ClearRemoteSessionRefreshTokenPlatformCopiesParams{
		OrganizationID:    fx.organizationID,
		DecidedGeneration: 0,
		LimitValue:        10,
	})
	require.NoError(t, err)

	row := storedSession(t, ctx, ti.conn, fx.sessionID)
	require.False(t, row.RefreshTokenEncrypted.Valid, "the platform-key copy was cleared")
	requireNotEnded(t, row)
}

// An agent revoke retry returns the original tombstones' credentials without touching their end fields.
func TestEndedReason_AgentRevokeRetryKeepsStoredEndFields(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "ended-agent-retry", "", "", true)
	require.NoError(t, repo.New(ti.conn).SoftDeleteRemoteSessionFixture(ctx, fx.sessionID))
	tombstone := storedSession(t, ctx, ti.conn, fx.sessionID)
	requireNotEnded(t, tombstone)

	creds, err := newTestUpstreamRevoker(t, ti).SoftDeleteAgentSubjectSessions(ctx, ti.conn, fx.subject, fx.userIssuerID, fx.projectID, fx.organizationID, uuid.New(), tombstone.DeletedAt, true)
	require.NoError(t, err)
	require.Len(t, creds, 1, "the retry still returns the credentials for upstream revocation")

	after := storedSession(t, ctx, ti.conn, fx.sessionID)
	require.Equal(t, tombstone.DeletedAt, after.DeletedAt)
	requireNotEnded(t, after)
}
