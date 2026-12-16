package remotesessions_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Resolving every grant a caller holds stamps none of them. Only the token
// that is sent upstream is stamped.
func TestUpstreamTokenRecordUseStampsOnlyTheSentGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID, organizationID := *auth.ProjectID, auth.ActiveOrganizationID
	enc := testenv.NewEncryptionClient(t)
	manager := newResolveManager(t, ti.conn, enc)
	issuer := createUserSessionIssuer(t, ctx, ti.conn, "record-use")
	selectedClient, selectedIssuer := seedActiveClient(t, ctx, ti.conn, projectID, issuer, organizationID, "record-use-selected")
	otherClient, otherIssuer := seedActiveClient(t, ctx, ti.conn, projectID, issuer, organizationID, "record-use-other")
	subject := urn.NewUserSubject(auth.UserID)
	q := repo.New(ti.conn)
	seed := func(clientID uuid.UUID) uuid.UUID {
		t.Helper()
		cipher := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "token-"+clientID.String())
		session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn: subject, UserSessionIssuerID: issuer,
			RemoteSessionClientID: clientID, AccessTokenOrgEncrypted: cipher,
			AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), Scopes: []string{},
		})
		require.NoError(t, err)
		return session.ID
	}
	selected, other := seed(selectedClient), seed(otherClient)
	used := func(id uuid.UUID) bool {
		t.Helper()
		stamped, err := testrepo.New(ti.conn).AttachmentSourceWasUsedFixture(ctx, id)
		require.NoError(t, err)
		return stamped
	}

	tokens, err := manager.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, projectID, organizationID, issuer, subject)
	require.NoError(t, err)
	require.Len(t, tokens, 2)
	require.NotEqual(t, selectedIssuer, otherIssuer)
	require.False(t, used(selected), "resolution alone is not use")
	require.False(t, used(other), "resolution alone is not use")

	require.NoError(t, tokens[selectedIssuer].RecordUse(ctx, ti.conn))
	require.True(t, used(selected), "the grant sent upstream was used")
	require.False(t, used(other), "a grant resolved but not sent was not used")
}

// A token resolved while its grant was live cannot reopen the grant once it
// has expired or been replaced by a reconnect.
func TestUpstreamTokenRecordUseDoesNotReviveTheGrant(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(t *testing.T, q *repo.Queries, tq *testrepo.Queries, session repo.RemoteSession, projectID uuid.UUID)
	}{
		{name: "inactivity", change: func(t *testing.T, q *repo.Queries, _ *testrepo.Queries, session repo.RemoteSession, projectID uuid.UUID) {
			t.Helper()
			require.NoError(t, q.SetRemoteSessionLifetimeFixture(t.Context(), repo.SetRemoteSessionLifetimeFixtureParams{
				AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true},
				LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-61 * time.Minute), Valid: true},
				ID:           session.ID,
				ProjectID:    uuid.NullUUID{UUID: projectID, Valid: true},
			}))
		}},
		{name: "maximum duration", change: func(t *testing.T, q *repo.Queries, _ *testrepo.Queries, session repo.RemoteSession, projectID uuid.UUID) {
			t.Helper()
			require.NoError(t, q.SetRemoteSessionLifetimeFixture(t.Context(), repo.SetRemoteSessionLifetimeFixtureParams{
				AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-9 * time.Hour), Valid: true},
				LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
				ID:           session.ID,
				ProjectID:    uuid.NullUUID{UUID: projectID, Valid: true},
			}))
		}},
		{name: "reconnect", change: func(t *testing.T, _ *repo.Queries, tq *testrepo.Queries, session repo.RemoteSession, _ uuid.UUID) {
			t.Helper()
			bumped, err := tq.MutateAttachmentSupersededGrantGenerationFixture(t.Context(), session.ID)
			require.NoError(t, err)
			require.Equal(t, int64(1), bumped)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			auth, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			projectID, organizationID := *auth.ProjectID, auth.ActiveOrganizationID
			enc := testenv.NewEncryptionClient(t)
			manager := newResolveManager(t, ti.conn, enc)
			issuer := createUserSessionIssuer(t, ctx, ti.conn, "record-use-revive")
			clientID, clientIssuer := seedActiveClient(t, ctx, ti.conn, projectID, issuer, organizationID, "record-use-revive")
			q := repo.New(ti.conn)
			require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
				SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(time.Hour / time.Second), Valid: true},
				SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
				ID:                              clientID,
				ProjectID:                       uuid.NullUUID{UUID: projectID, Valid: true},
			}))
			subject := urn.NewUserSubject(auth.UserID)
			cipher := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "token-revive")
			session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
				SubjectUrn: subject, UserSessionIssuerID: issuer,
				RemoteSessionClientID: clientID, AccessTokenOrgEncrypted: cipher,
				AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), Scopes: []string{},
			})
			require.NoError(t, err)

			tokens, err := manager.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, projectID, organizationID, issuer, subject)
			require.NoError(t, err)
			require.Contains(t, tokens, clientIssuer)

			tt.change(t, q, testrepo.New(ti.conn), session, projectID)
			before, err := q.GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{ID: session.ID, ProjectID: projectID})
			require.NoError(t, err)

			require.NoError(t, tokens[clientIssuer].RecordUse(ctx, ti.conn))
			after, err := q.GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{ID: session.ID, ProjectID: projectID})
			require.NoError(t, err)
			require.Equal(t, before.LastUsedAt, after.LastUsedAt, "the stamp must not touch the grant")
		})
	}
}
