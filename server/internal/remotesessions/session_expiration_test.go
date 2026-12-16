package remotesessions_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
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

func TestGetActiveRemoteSessionEnforcesClientLifetime(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-session-expiration")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-session-expiration")
	err := repo.New(ti.conn).SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32((30 * time.Minute) / time.Second), Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
		ID:                              clientID,
		ProjectID:                       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	require.NoError(t, err)

	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "upstream-access-token")
	subject := urn.NewUserSubject("session-expiration-subject")
	q := repo.New(ti.conn)
	upsert := func() repo.RemoteSession {
		t.Helper()
		session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn:              subject,
			UserSessionIssuerID:     userIssuerID,
			RemoteSessionClientID:   clientID,
			AccessTokenOrgEncrypted: accessEnc,
			AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
			Scopes:                  []string{},
		})
		require.NoError(t, err)
		return session
	}
	lookup := func() (repo.RemoteSession, error) {
		return q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
	}
	var session repo.RemoteSession
	age := func(authorizedAt, lastUsedAt time.Time) {
		t.Helper()
		err := q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
			AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true},
			LastUsedAt:   pgtype.Timestamptz{Time: lastUsedAt, Valid: true},
			ID:           session.ID,
			ProjectID:    uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		})
		require.NoError(t, err)
	}

	session = upsert()
	require.True(t, session.AuthorizedAt.Valid)
	require.False(t, session.LastUsedAt.Valid)

	age(time.Now().Add(-2*time.Hour), time.Now().Add(-45*time.Minute))
	_, err = lookup()
	require.NoError(t, err, "a timeout below one hour is enforced as one hour")

	age(time.Now().Add(-2*time.Hour), time.Now().Add(-61*time.Minute))
	_, err = lookup()
	require.ErrorIs(t, err, pgx.ErrNoRows, "inactivity ends the session")

	age(time.Now().Add(-2*time.Hour), time.Now().Add(-time.Minute))
	_, err = lookup()
	require.NoError(t, err, "recent real use keeps the session active")

	age(time.Now().Add(-9*time.Hour), time.Now().Add(-time.Minute))
	_, err = lookup()
	require.ErrorIs(t, err, pgx.ErrNoRows, "activity cannot extend the maximum duration")

	reauthorized := upsert()
	require.True(t, reauthorized.AuthorizedAt.Valid)
	require.WithinDuration(t, time.Now(), reauthorized.AuthorizedAt.Time, time.Second)
	require.False(t, reauthorized.LastUsedAt.Valid, "a new authorization starts a new inactivity window")
	_, err = lookup()
	require.NoError(t, err)
}

func TestExpiredRemoteSessionIsNotResolvedOrReportedActive(t *testing.T) {
	t.Parallel()

	ctx, env := newSyntheticExpiryEnv(t, "client-lifetime", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"live-access","refresh_token":"live-refresh","token_type":"Bearer","expires_in":3600}`)
	})
	err := env.q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32((30 * time.Minute) / time.Second), Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
		ID:                              env.clientID,
		ProjectID:                       uuid.NullUUID{UUID: env.projectID, Valid: true},
	})
	require.NoError(t, err)
	err = env.q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true},
		LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-61 * time.Minute), Valid: true},
		ID:           env.session.ID,
		ProjectID:    uuid.NullUUID{UUID: env.projectID, Valid: true},
	})
	require.NoError(t, err)

	require.Equal(t, remotesessions.RemoteSessionExpired, sessionStatus(t, ctx, env))
	requireNoToken(t, ctx, env)
}

func TestAttachedAgentGrantHonorsClientLifetime(t *testing.T) {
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
			projectID, organizationID := *auth.ProjectID, auth.ActiveOrganizationID
			enc := testenv.NewEncryptionClient(t)
			manager := newResolveManager(t, ti.conn, enc)
			userIssuer := createUserSessionIssuer(t, ctx, ti.conn, "attached-lifetime")
			clientID, remoteIssuerID := seedActiveClient(t, ctx, ti.conn, projectID, userIssuer, organizationID, "attached-lifetime-upstream")
			subject := urn.NewUserSubject(auth.UserID)
			cipher := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "attached-token")
			q := repo.New(ti.conn)
			source, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
				SubjectUrn: subject, UserSessionIssuerID: userIssuer,
				RemoteSessionClientID: clientID, AccessTokenOrgEncrypted: cipher,
				AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), Scopes: []string{},
			})
			require.NoError(t, err)
			principalID := uuid.New()
			_, err = testrepo.New(ti.conn).CreateAttachmentAgentFixture(ctx, testrepo.CreateAttachmentAgentFixtureParams{ID: principalID, OrganizationID: organizationID, OwnerUserID: auth.UserID, Name: "attached-lifetime-agent"})
			require.NoError(t, err)
			_, err = testrepo.New(ti.conn).InsertAttachmentFixture(ctx, testrepo.InsertAttachmentFixtureParams{ProjectID: projectID, OrganizationID: organizationID, PrincipalID: principalID, UserSessionIssuerID: userIssuer, RemoteSessionClientID: clientID, RemoteSessionID: source.ID, GrantGeneration: source.GrantGeneration, AttachedBySubjectID: subject.String()})
			require.NoError(t, err)
			agentCtx := contextvalues.WithAuthenticatedActor(ctx, auth, urn.NewPrincipal(urn.PrincipalTypeAgent, principalID.String()))
			resolve := func() (remotesessions.ResolvedAuthorization, error) {
				return manager.ResolveAuthorization(agentCtx, remotesessions.RefreshAttribution{}, projectID, organizationID, userIssuer, remoteIssuerID, urn.NewAgentSubject(principalID), "")
			}
			eligible := func() []repo.RemoteSession {
				t.Helper()
				rows, err := q.ListEligiblePrincipalRemoteSessionBindings(ctx, repo.ListEligiblePrincipalRemoteSessionBindingsParams{ProjectID: projectID, OrganizationID: organizationID, PrincipalID: principalID, UserSessionIssuerID: userIssuer})
				require.NoError(t, err)
				return rows
			}

			resolved, err := resolve()
			require.NoError(t, err)
			require.Equal(t, "attached-token", resolved.AccessToken)
			require.Len(t, eligible(), 1)

			err = q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
				SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32((30 * time.Minute) / time.Second), Valid: true},
				SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
				ID:                              clientID,
				ProjectID:                       uuid.NullUUID{UUID: projectID, Valid: true},
			})
			require.NoError(t, err)
			err = q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
				AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(tt.authorizedAt), Valid: true},
				LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(tt.lastUsedAt), Valid: true},
				ID:           source.ID,
				ProjectID:    uuid.NullUUID{UUID: projectID, Valid: true},
			})
			require.NoError(t, err)

			_, err = resolve()
			require.ErrorIs(t, err, remotesessions.ErrNoValidToken, "the provider token is still live, but the grant has expired locally")
			require.Empty(t, eligible())
		})
	}
}

// A refresh that blocks past the inactivity deadline must not release its
// token, nor reopen the grant through the activity stamp.
func TestBlockedRefreshPastLifetimeDeadlineReleasesNoToken(t *testing.T) {
	t.Parallel()

	var expire atomic.Pointer[func()]
	ctx, env := newSyntheticExpiryEnv(t, "client-lifetime-refresh", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			if fn := expire.Load(); fn != nil {
				(*fn)()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"live-access","refresh_token":"live-refresh","token_type":"Bearer","expires_in":1}`)
	})
	projectID := uuid.NullUUID{UUID: env.projectID, Valid: true}
	require.NoError(t, env.q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(time.Hour / time.Second), Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{},
		ID:                              env.clientID,
		ProjectID:                       projectID,
	}))
	// The refresh request is in flight when the grant crosses its deadline.
	// Runs inside the provider's handler, so it reports with assert, not require.
	crossDeadline := func() {
		assert.NoError(t, env.q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
			AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true},
			LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-61 * time.Minute), Valid: true},
			ID:           env.session.ID,
			ProjectID:    projectID,
		}))
	}
	expire.Store(&crossDeadline)

	requireNoToken(t, ctx, env)
	_, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: env.subject, RemoteSessionClientID: env.clientID})
	require.ErrorIs(t, err, pgx.ErrNoRows, "the activity stamp must not reopen the expired grant")
}

// A reconnect that lands after a token was resolved, while the resolution
// was blocked, replaces the grant's generation; the previous generation's
// token must not be released.
func TestResolvedTokenAcrossReconnectIsNotReleased(t *testing.T) {
	t.Parallel()

	ctx, env := newSyntheticExpiryEnv(t, "reconnect-before-recheck", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"live-access","refresh_token":"live-refresh","token_type":"Bearer","expires_in":3600}`)
	})
	before := activeSession(t, ctx, env)
	var bumped int64
	var bumpErr error
	env.mgr.SetBeforeResolvedRecheck(func() {
		bumped, bumpErr = testrepo.New(env.db).MutateAttachmentSupersededGrantGenerationFixture(ctx, env.session.ID)
	})

	requireNoToken(t, ctx, env)
	require.NoError(t, bumpErr)
	require.Equal(t, int64(1), bumped, "the reconnect must land between resolution and recheck")
	after := activeSession(t, ctx, env)
	require.Equal(t, before.GrantGeneration+1, after.GrantGeneration)
	require.Equal(t, before.LastUsedAt, after.LastUsedAt, "resolution never stamps use")
}

// A registration without either limit never expires its grants locally,
// however old or idle they are.
func TestGetActiveRemoteSessionWithoutClientLimitsNeverExpires(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-session-unlimited")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-session-unlimited")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "upstream-access-token")
	subject := urn.NewUserSubject("session-unlimited-subject")
	q := repo.New(ti.conn)
	session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-365 * 24 * time.Hour), Valid: true},
		LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-300 * 24 * time.Hour), Valid: true},
		ID:           session.ID,
		ProjectID:    uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	}))

	_, err = q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
	require.NoError(t, err, "unset limits never expire a grant")
}
