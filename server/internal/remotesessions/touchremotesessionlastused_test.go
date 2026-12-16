package remotesessions_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// The stamp runs whenever a grant's token is sent upstream, so the properties
// that matter are that it records use at all, that it coalesces within the
// cutoff window (otherwise every proxied call writes a row), that it cannot
// reach a session through another client, and that it stamps only the grant
// generation the token came from.
func TestTouchRemoteSessionLastUsed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	q := repo.New(ti.conn)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-touch-last-used")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-touch-last-used")

	subject := urn.NewUserSubject("touch-last-used-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "upstream-access-token")
	session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)
	require.False(t, session.LastUsedAt.Valid, "a freshly upserted session has never been used")

	touchGeneration := func(now time.Time, client uuid.UUID, generation int64) error {
		err := q.TouchRemoteSessionLastUsed(ctx, repo.TouchRemoteSessionLastUsedParams{
			ID:                    session.ID,
			NowTs:                 pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
			RemoteSessionClientID: client,
			GrantGeneration:       generation,
			UsedCutoff:            pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		})
		if err != nil {
			return fmt.Errorf("touch: %w", err)
		}
		return nil
	}
	touch := func(now time.Time, client uuid.UUID) error {
		return touchGeneration(now, client, session.GrantGeneration)
	}

	reload := func() repo.RemoteSession {
		t.Helper()
		got, err := q.GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{
			ID:        session.ID,
			ProjectID: *authCtx.ProjectID,
		})
		require.NoError(t, err)
		return got
	}

	first := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, touch(first, clientID))

	stamped := reload()
	require.True(t, stamped.LastUsedAt.Valid, "first use stamps the column")
	require.WithinDuration(t, first, stamped.LastUsedAt.Time, time.Second)

	// A second call inside the cutoff window must not write: this is what keeps
	// a chatty proxied session down to one row per window.
	require.NoError(t, touch(first.Add(30*time.Second), clientID))
	require.Equal(t, stamped.LastUsedAt.Time, reload().LastUsedAt.Time,
		"a touch inside the cutoff window leaves the stamp untouched")

	// Past the window, the next call advances it.
	later := first.Add(6 * time.Minute)
	require.NoError(t, touch(later, clientID))
	advanced := reload().LastUsedAt.Time
	require.WithinDuration(t, later, advanced, time.Second,
		"a touch past the cutoff window advances the stamp")

	// Another client does not reach the row even though the cutoff is long past.
	beyond := later.Add(10 * time.Minute)
	otherClientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, createUserSessionIssuer(t, ctx, ti.conn, "usi-touch-last-used-other"), authCtx.ActiveOrganizationID, "rsi-touch-last-used-other")
	require.NoError(t, touch(beyond, otherClientID))
	require.Equal(t, advanced, reload().LastUsedAt.Time, "another client must not stamp this session")

	require.NoError(t, touchGeneration(beyond, clientID, session.GrantGeneration+1))
	require.Equal(t, advanced, reload().LastUsedAt.Time, "a stale grant generation must not stamp the replacement")
}

// The stamp cannot reopen a grant whose registration limits have passed.
func TestTouchRemoteSessionLastUsedDoesNotReviveExpiredGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}

	q := repo.New(ti.conn)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-touch-expired")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-touch-expired")
	require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(time.Hour / time.Second), Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
		ID:                              clientID,
		ProjectID:                       projectID,
	}))
	subject := urn.NewUserSubject("touch-expired-subject")
	accessEnc := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "upstream-access-token")
	session, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:              subject,
		UserSessionIssuerID:     userIssuerID,
		RemoteSessionClientID:   clientID,
		AccessTokenOrgEncrypted: accessEnc,
		AccessExpiresAt:         pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		Scopes:                  []string{},
	})
	require.NoError(t, err)

	tests := []struct {
		name         string
		authorizedAt time.Duration
		lastUsedAt   time.Duration
	}{
		{name: "inactivity", authorizedAt: -2 * time.Hour, lastUsedAt: -61 * time.Minute},
		{name: "maximum duration", authorizedAt: -9 * time.Hour, lastUsedAt: -10 * time.Minute},
	}
	for _, tt := range tests {
		now := time.Now()
		lastUsed := now.Add(tt.lastUsedAt)
		require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
			AuthorizedAt: pgtype.Timestamptz{Time: now.Add(tt.authorizedAt), Valid: true},
			LastUsedAt:   pgtype.Timestamptz{Time: lastUsed, Valid: true},
			ID:           session.ID,
			ProjectID:    projectID,
		}))
		err := q.TouchRemoteSessionLastUsed(ctx, repo.TouchRemoteSessionLastUsedParams{
			ID:                    session.ID,
			RemoteSessionClientID: clientID,
			GrantGeneration:       session.GrantGeneration,
			NowTs:                 pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
			UsedCutoff:            pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		})
		require.NoError(t, err, tt.name)
		got, err := q.GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{ID: session.ID, ProjectID: *authCtx.ProjectID})
		require.NoError(t, err, tt.name)
		require.WithinDuration(t, lastUsed, got.LastUsedAt.Time, time.Millisecond, "%s: the expired grant is not stamped", tt.name)
	}
}
