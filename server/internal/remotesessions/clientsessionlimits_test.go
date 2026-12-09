package remotesessions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// A client's session inactivity timeout and maximum duration round-trip
// through update and the read endpoints: omitted leaves each unchanged, 0
// removes it, and each change lands in the update audit snapshots.
func TestUpdateRemoteSessionClient_SessionLimits(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-limits", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-limits")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "limits-client")

	got, err := ti.service.GetRemoteSessionClient(ctx, &clientsgen.GetRemoteSessionClientPayload{ID: clientID})
	require.NoError(t, err)
	require.Nil(t, got.SessionInactivityTimeoutSeconds, "a new client has no limits")
	require.Nil(t, got.SessionMaximumDurationSeconds)

	updated, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(7200),
		SessionMaximumDurationSeconds:   new(86400),
	})
	require.NoError(t, err)
	require.Equal(t, new(7200), updated.SessionInactivityTimeoutSeconds)
	require.Equal(t, new(86400), updated.SessionMaximumDurationSeconds)
	requireClientUpdateAudit(t, ti, nil, float64(7200), nil, float64(86400))

	got, err = ti.service.GetRemoteSessionClient(ctx, &clientsgen.GetRemoteSessionClientPayload{ID: clientID})
	require.NoError(t, err)
	require.Equal(t, new(7200), got.SessionInactivityTimeoutSeconds)
	require.Equal(t, new(86400), got.SessionMaximumDurationSeconds)

	listed, err := ti.service.ListRemoteSessionClients(ctx, &clientsgen.ListRemoteSessionClientsPayload{})
	require.NoError(t, err)
	require.Len(t, listed.Items, 1)
	require.Equal(t, new(7200), listed.Items[0].SessionInactivityTimeoutSeconds)

	name := "renamed"
	renamed, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, DisplayName: &name})
	require.NoError(t, err)
	require.Equal(t, new(7200), renamed.SessionInactivityTimeoutSeconds, "omitting a limit keeps it")
	require.Equal(t, new(86400), renamed.SessionMaximumDurationSeconds)

	cleared, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(0),
	})
	require.NoError(t, err)
	require.Nil(t, cleared.SessionInactivityTimeoutSeconds, "0 removes the limit")
	require.Equal(t, new(86400), cleared.SessionMaximumDurationSeconds, "the other limit is independent")
	requireClientUpdateAudit(t, ti, float64(7200), nil, float64(86400), float64(86400))

	org, err := ti.service.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(3600),
		SessionMaximumDurationSeconds:   new(0),
	})
	require.NoError(t, err)
	require.Equal(t, new(3600), org.SessionInactivityTimeoutSeconds)
	require.Nil(t, org.SessionMaximumDurationSeconds)
	requireClientUpdateAudit(t, ti, nil, float64(3600), float64(86400), nil)

	orgGot, err := ti.service.GetClient(ctx, &orgclientsgen.GetClientPayload{ID: clientID})
	require.NoError(t, err)
	require.Equal(t, new(3600), orgGot.SessionInactivityTimeoutSeconds)
	require.Nil(t, orgGot.SessionMaximumDurationSeconds)
}

func requireClientUpdateAudit(t *testing.T, ti *testInstance, inactivityBefore, inactivityAfter, maximumBefore, maximumAfter any) {
	t.Helper()

	record, err := audittest.LatestAuditLogByAction(t.Context(), ti.conn, audit.ActionRemoteSessionClientUpdate)
	require.NoError(t, err)
	before, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	after, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, inactivityBefore, before["SessionInactivityTimeoutSeconds"])
	require.Equal(t, inactivityAfter, after["SessionInactivityTimeoutSeconds"])
	require.Equal(t, maximumBefore, before["SessionMaximumDurationSeconds"])
	require.Equal(t, maximumAfter, after["SessionMaximumDurationSeconds"])
}

func TestUpdateRemoteSessionClient_SessionLimitsValidation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-limits-invalid", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-limits-invalid")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "limits-invalid-client")

	for _, seconds := range []int{1, 3599, -1} {
		_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionInactivityTimeoutSeconds: new(seconds)})
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, "session_inactivity_timeout_seconds")

		_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(seconds)})
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, "session_maximum_duration_seconds")

		_, err = ti.service.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(seconds)})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
}

// A project member keeps project:write for a client's other fields, but
// changing how long its remote sessions last needs org:admin.
func TestUpdateRemoteSessionClient_SessionLimitsRequireOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-limits-rbac", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-limits-rbac")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "limits-rbac-client")

	member := withExactAccessGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))
	admin := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
	)

	name := "member-rename"
	_, err := ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, DisplayName: &name})
	require.NoError(t, err, "other fields keep project:write")

	_, err = ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(0)})
	require.NoError(t, err, "clearing an unset limit is not a change")

	_, err = ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionInactivityTimeoutSeconds: new(3600)})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(86400)})
	requireOopsCode(t, err, oops.CodeForbidden)

	updated, err := ti.service.UpdateRemoteSessionClient(admin, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(3600),
		SessionMaximumDurationSeconds:   new(86400),
	})
	require.NoError(t, err)
	require.Equal(t, new(3600), updated.SessionInactivityTimeoutSeconds)

	_, err = ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(3600),
		SessionMaximumDurationSeconds:   new(86400),
	})
	require.NoError(t, err, "resending the stored limits is not a change")

	_, err = ti.service.UpdateRemoteSessionClient(member, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(0)})
	requireOopsCode(t, err, oops.CodeForbidden)

	got, err := ti.service.GetRemoteSessionClient(member, &clientsgen.GetRemoteSessionClientPayload{ID: clientID})
	require.NoError(t, err)
	require.Equal(t, new(86400), got.SessionMaximumDurationSeconds, "a refused change leaves the client untouched")
}

// Relaxing or removing a client's session limit must not revive a grant that
// already expired under the old limit: the update retires those grants, audits
// each as a revocation, and leaves grants still inside the limits alone.
func TestUpdateRemoteSessionClient_RelaxedLimitKeepsExpiredGrantsExpired(t *testing.T) {
	t.Parallel()

	type update func(t *testing.T, ctx context.Context, ti *testInstance, clientID string, inactivity, maximum *int)
	projectUpdate := func(t *testing.T, ctx context.Context, ti *testInstance, clientID string, inactivity, maximum *int) {
		t.Helper()
		_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionInactivityTimeoutSeconds: inactivity, SessionMaximumDurationSeconds: maximum})
		require.NoError(t, err)
	}
	orgUpdate := func(t *testing.T, ctx context.Context, ti *testInstance, clientID string, inactivity, maximum *int) {
		t.Helper()
		_, err := ti.service.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{ID: clientID, SessionInactivityTimeoutSeconds: inactivity, SessionMaximumDurationSeconds: maximum})
		require.NoError(t, err)
	}

	for name, tc := range map[string]struct {
		update update
		// relax loosens only the limit the expired grant crossed.
		relaxInactivity, relaxMaximum *int
		// expiredAuthorizedAt and expiredLastUsedAt put a grant past that limit.
		expiredAuthorizedAt, expiredLastUsedAt time.Duration
	}{
		"project, inactivity removed":  {update: projectUpdate, relaxInactivity: new(0), relaxMaximum: nil, expiredAuthorizedAt: -3 * time.Hour, expiredLastUsedAt: -2 * time.Hour},
		"project, inactivity raised":   {update: projectUpdate, relaxInactivity: new(4 * 3600), relaxMaximum: nil, expiredAuthorizedAt: -3 * time.Hour, expiredLastUsedAt: -2 * time.Hour},
		"project, maximum removed":     {update: projectUpdate, relaxInactivity: nil, relaxMaximum: new(0), expiredAuthorizedAt: -9 * time.Hour, expiredLastUsedAt: -time.Minute},
		"organization, maximum raised": {update: orgUpdate, relaxInactivity: nil, relaxMaximum: new(24 * 3600), expiredAuthorizedAt: -9 * time.Hour, expiredLastUsedAt: -time.Minute},
		"organization, both removed":   {update: orgUpdate, relaxInactivity: new(0), relaxMaximum: new(0), expiredAuthorizedAt: -3 * time.Hour, expiredLastUsedAt: -2 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}

			issuerID := createRemoteIssuer(t, ctx, ti, "rsc-relax", "")
			userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-relax")
			clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "relax-client")
			tc.update(t, ctx, ti, clientID, new(3600), new(8*3600))

			q := repo.New(ti.conn)
			setLifetime := func(session repo.RemoteSession, authorizedAgo, lastUsedAgo time.Duration) (time.Time, time.Time) {
				t.Helper()
				authorizedAt := time.Now().Add(authorizedAgo).Truncate(time.Microsecond)
				lastUsedAt := time.Now().Add(lastUsedAgo).Truncate(time.Microsecond)
				require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
					AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, InfinityModifier: pgtype.Finite, Valid: true},
					LastUsedAt:   pgtype.Timestamptz{Time: lastUsedAt, InfinityModifier: pgtype.Finite, Valid: true},
					ID:           session.ID,
					ProjectID:    projectID,
				}))
				return authorizedAt, lastUsedAt
			}
			expired := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("relax-expired"), userIssuerID.String(), clientID)
			authorizedAt, lastUsedAt := setLifetime(expired, tc.expiredAuthorizedAt, tc.expiredLastUsedAt)
			live := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("relax-live"), userIssuerID.String(), clientID)
			setLifetime(live, -10*time.Minute, -time.Minute)

			before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
			require.NoError(t, err)

			tc.update(t, ctx, ti, clientID, tc.relaxInactivity, tc.relaxMaximum)

			gotExpired, err := q.GetRemoteSessionByIDIncludingDeleted(ctx, repo.GetRemoteSessionByIDIncludingDeletedParams{ID: expired.ID, ProjectID: projectID})
			require.NoError(t, err)
			require.True(t, gotExpired.Deleted, "a grant that expired under the old limit stays expired")
			require.False(t, gotExpired.UpstreamSubject.Valid, "the tombstone keeps no identity")
			require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonSessionLimitReached), Valid: true}, gotExpired.EndedReason)
			// The old limits were a one-hour inactivity timeout and an eight-hour maximum; the earlier deadline ended it.
			endedAt := lastUsedAt.Add(time.Hour)
			if maximum := authorizedAt.Add(8 * time.Hour); maximum.Before(endedAt) {
				endedAt = maximum
			}
			require.True(t, endedAt.Equal(gotExpired.EndedAt.Time), "ended_at is when the limit expired the grant, not the edit: want %s, got %s", endedAt, gotExpired.EndedAt.Time)

			gotLive, err := q.GetRemoteSessionByIDIncludingDeleted(ctx, repo.GetRemoteSessionByIDIncludingDeletedParams{ID: live.ID, ProjectID: projectID})
			require.NoError(t, err)
			require.False(t, gotLive.Deleted, "a grant inside the old limits is untouched")
			requireNotEnded(t, gotLive)

			after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
			require.NoError(t, err)
			require.Equal(t, before+1, after, "the retired grant is audited as a revocation")
			record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
			require.NoError(t, err)
			require.Equal(t, expired.ID.String(), record.SubjectID)

			// An update that leaves the limits alone retires nothing.
			name := "renamed"
			_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, DisplayName: &name})
			require.NoError(t, err)
			unchanged, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
			require.NoError(t, err)
			require.Equal(t, after, unchanged)
		})
	}
}
