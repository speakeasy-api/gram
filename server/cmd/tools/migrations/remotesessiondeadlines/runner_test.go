package remotesessiondeadlines_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/remotesessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// Grants authorized before the application stored deadlines, on a client whose
// limits were set before then, hold none. The backfill stores the ones the
// client's limits set, counting a legacy grant with no authorized_at from
// created_at and flooring a sub-hour inactivity timeout at an hour as the
// computed checks do. It clears deadlines left on a client whose last limit
// an older writer removed, and leaves unlimited clients, deleted clients and
// revoked grants alone. A second run changes nothing.
func TestRunStoresDeadlinesSetBeforeTheyWereWritten(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	q := remotesessionsrepo.New(pool)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)
	projectID := uuid.NullUUID{UUID: project, Valid: true}
	userIssuer := seedUserSessionIssuer(t, ctx, pool, project)
	remoteIssuer := seedGlobalRemoteIssuer(t, ctx, pool)

	limited := seedClient(t, ctx, pool, remoteIssuer, projectID)
	unlimited := seedClient(t, ctx, pool, remoteIssuer, projectID)
	deletedClient := seedClient(t, ctx, pool, remoteIssuer, projectID)
	floored := seedClient(t, ctx, pool, remoteIssuer, projectID)
	cleared := seedClient(t, ctx, pool, remoteIssuer, projectID)

	authorizedAt := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
	lastUsedAt := time.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	used := seedGrant(t, ctx, pool, userIssuer, limited)
	setLifetime(t, ctx, q, used, projectID, pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite}, pgtype.Timestamptz{Time: lastUsedAt, Valid: true, InfinityModifier: pgtype.Finite})
	legacy := seedGrant(t, ctx, pool, userIssuer, limited)
	setLifetime(t, ctx, q, legacy, projectID, pgtype.Timestamptz{}, pgtype.Timestamptz{})
	revoked := seedGrant(t, ctx, pool, userIssuer, limited)
	_, err := q.RevokeRemoteSession(ctx, remotesessionsrepo.RevokeRemoteSessionParams{EndedReason: string(remotesessions.EndedReasonRevokedByAdmin), ID: revoked, ProjectID: project, OrganizationID: org})
	require.NoError(t, err)
	free := seedGrant(t, ctx, pool, userIssuer, unlimited)
	orphan := seedGrant(t, ctx, pool, userIssuer, deletedClient)
	flooredGrant := seedGrant(t, ctx, pool, userIssuer, floored)
	setLifetime(t, ctx, q, flooredGrant, projectID, pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite}, pgtype.Timestamptz{Time: lastUsedAt, Valid: true, InfinityModifier: pgtype.Finite})

	// A writer that stores deadlines sets them; an older writer then clears
	// the client's last limit without recomputing.
	clearedGrant := seedGrant(t, ctx, pool, userIssuer, cleared)
	require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, remotesessionsrepo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{},
		ID:                              cleared,
		ProjectID:                       projectID,
	}))
	require.True(t, row(t, ctx, q, clearedGrant).SessionIdleExpiresAt.Valid, "the newer writer stored a deadline")
	setLimits(t, ctx, q, cleared, projectID, 0, 0)

	// The limits are set the way the API set them before the application
	// stored deadlines: nothing recomputes the client's grants.
	setLimits(t, ctx, q, limited, projectID, 3600, 8*3600)
	setLimits(t, ctx, q, deletedClient, projectID, 3600, 8*3600)
	// Below the one-hour floor the management API enforces on save; the
	// computed checks enforce an hour for timeouts stored before then.
	setLimits(t, ctx, q, floored, projectID, 1800, 0)
	deleted, err := testrepo.New(pool).SoftDeleteRemoteSessionClientFixture(ctx, testrepo.SoftDeleteRemoteSessionClientFixtureParams{ID: deletedClient, ProjectID: projectID, OrganizationID: conv.ToPGText(org)})
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	for _, id := range []uuid.UUID{used, legacy, revoked, free, orphan, flooredGrant} {
		requireDeadlines(t, ctx, q, id, pgtype.Timestamptz{}, pgtype.Timestamptz{})
	}

	pending := remotesessiondeadlines.Counts{LimitedClients: 2, LimitedCurrent: 0, LimitedPending: 3, LimitedPendingLegacy: 1, Unlimited: 1, UnlimitedWithDeadlines: 1}
	report, err := remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: false, BatchSize: 1})
	require.NoError(t, err)
	require.Equal(t, remotesessiondeadlines.Report{Clients: 0, Updated: 0, Before: pending, After: remotesessiondeadlines.Counts{}}, report)
	requireDeadlines(t, ctx, q, used, pgtype.Timestamptz{}, pgtype.Timestamptz{})

	done := remotesessiondeadlines.Counts{LimitedClients: 2, LimitedCurrent: 3, LimitedPending: 0, LimitedPendingLegacy: 0, Unlimited: 2, UnlimitedWithDeadlines: 0}
	report, err = remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: true, BatchSize: 1})
	require.NoError(t, err)
	require.Equal(t, remotesessiondeadlines.Report{Clients: 3, Updated: 4, Before: pending, After: done}, report)

	requireDeadlines(t, ctx, q, used, at(authorizedAt.Add(8*time.Hour)), at(lastUsedAt.Add(time.Hour)))
	legacyCreatedAt := row(t, ctx, q, legacy).CreatedAt.Time
	requireDeadlines(t, ctx, q, legacy, at(legacyCreatedAt.Add(8*time.Hour)), at(legacyCreatedAt.Add(time.Hour)))
	requireDeadlines(t, ctx, q, revoked, pgtype.Timestamptz{}, pgtype.Timestamptz{})
	requireDeadlines(t, ctx, q, free, pgtype.Timestamptz{}, pgtype.Timestamptz{})
	requireDeadlines(t, ctx, q, orphan, pgtype.Timestamptz{}, pgtype.Timestamptz{})
	requireDeadlines(t, ctx, q, flooredGrant, pgtype.Timestamptz{}, at(lastUsedAt.Add(time.Hour)))
	requireDeadlines(t, ctx, q, clearedGrant, pgtype.Timestamptz{}, pgtype.Timestamptz{})

	report, err = remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: true, BatchSize: 1})
	require.NoError(t, err)
	require.Equal(t, remotesessiondeadlines.Report{Clients: 2, Updated: 0, Before: done, After: done}, report, "a repeat run changes nothing")
}

func at(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true, InfinityModifier: pgtype.Finite}
}

func row(t *testing.T, ctx context.Context, q *remotesessionsrepo.Queries, id uuid.UUID) remotesessionsrepo.RemoteSession {
	t.Helper()
	got, err := q.GetRemoteSessionRowFixture(ctx, id)
	require.NoError(t, err)
	return got
}

func requireDeadlines(t *testing.T, ctx context.Context, q *remotesessionsrepo.Queries, id uuid.UUID, expires, idle pgtype.Timestamptz) {
	t.Helper()
	got := row(t, ctx, q, id)
	require.Equal(t, expires.Valid, got.SessionExpiresAt.Valid, "session_expires_at set")
	require.Equal(t, idle.Valid, got.SessionIdleExpiresAt.Valid, "session_idle_expires_at set")
	if expires.Valid {
		require.True(t, expires.Time.Equal(got.SessionExpiresAt.Time), "session_expires_at: want %s, got %s", expires.Time, got.SessionExpiresAt.Time)
	}
	if idle.Valid {
		require.True(t, idle.Time.Equal(got.SessionIdleExpiresAt.Time), "session_idle_expires_at: want %s, got %s", idle.Time, got.SessionIdleExpiresAt.Time)
	}
}

func setLimits(t *testing.T, ctx context.Context, q *remotesessionsrepo.Queries, clientID uuid.UUID, projectID uuid.NullUUID, inactivity, maximum int32) {
	t.Helper()
	_, err := q.UpdateRemoteSessionClient(ctx, remotesessionsrepo.UpdateRemoteSessionClientParams{
		ID:                              clientID,
		ProjectID:                       projectID,
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: inactivity, Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: maximum, Valid: true},
	})
	require.NoError(t, err)
}

// setLifetime sets a grant's stamps while its client has no limits, so its
// stored deadlines stay NULL.
func setLifetime(t *testing.T, ctx context.Context, q *remotesessionsrepo.Queries, id uuid.UUID, projectID uuid.NullUUID, authorizedAt, lastUsedAt pgtype.Timestamptz) {
	t.Helper()
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, remotesessionsrepo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: authorizedAt,
		LastUsedAt:   lastUsedAt,
		ID:           id,
		ProjectID:    projectID,
	}))
}

func seedGrant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userIssuerID, clientID uuid.UUID) uuid.UUID {
	t.Helper()
	session, err := remotesessionsrepo.New(pool).UpsertRemoteSessionGrant(ctx, remotesessionsrepo.UpsertRemoteSessionGrantParams{
		SubjectUrn:            urn.NewUserSubject("user-" + uuid.NewString()),
		UserSessionIssuerID:   userIssuerID,
		RemoteSessionClientID: clientID,
		Scopes:                []string{},
	})
	require.NoError(t, err)
	return session.ID
}

func seedOrganization(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(pool).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:       orgID,
		Name:     "Test Org",
		Slug:     orgID,
		WorkosID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	return orgID
}

func seedProject(t *testing.T, ctx context.Context, pool *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()
	// Project names and slugs are capped at 40 characters.
	slug := "p-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: organizationID})
	require.NoError(t, err)
	return project.ID
}

func seedUserSessionIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, projectID uuid.UUID) uuid.UUID {
	t.Helper()
	issuer, err := usersessionsrepo.New(pool).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		Slug:               "sign-in-" + uuid.NewString(),
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	return issuer.ID
}

func seedGlobalRemoteIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	slug := "upstream-" + uuid.NewString()
	issuer, err := remotesessionsrepo.New(pool).CreateRemoteSessionIssuer(ctx, remotesessionsrepo.CreateRemoteSessionIssuerParams{
		Slug:                              slug,
		Issuer:                            "https://" + slug + ".example.com",
		AuthorizationEndpoint:             conv.ToPGText("https://" + slug + ".example.com/authorize"),
		TokenEndpoint:                     conv.ToPGText("https://" + slug + ".example.com/token"),
		ScopesSupported:                   []string{"openid"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	return issuer.ID
}

func seedClient(t *testing.T, ctx context.Context, pool *pgxpool.Pool, remoteIssuerID uuid.UUID, projectID uuid.NullUUID) uuid.UUID {
	t.Helper()
	client, err := remotesessionsrepo.New(pool).CreateRemoteSessionClient(ctx, remotesessionsrepo.CreateRemoteSessionClientParams{
		ProjectID:             projectID,
		RemoteSessionIssuerID: remoteIssuerID,
		ClientID:              "client-" + uuid.NewString(),
	})
	require.NoError(t, err)
	return client.ID
}

// A client whose grant another transaction holds for the whole lock budget
// is skipped and listed, and its grants stay pending until a later run.
func TestRunListsBusyClientsAndLeavesThemPending(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	q := remotesessionsrepo.New(pool)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)
	projectID := uuid.NullUUID{UUID: project, Valid: true}
	userIssuer := seedUserSessionIssuer(t, ctx, pool, project)
	client := seedClient(t, ctx, pool, seedGlobalRemoteIssuer(t, ctx, pool), projectID)
	grant := seedGrant(t, ctx, pool, userIssuer, client)
	setLimits(t, ctx, q, client, projectID, 3600, 0)

	holder := testenv.BeginTx(t, ctx, pool)
	_, err := sessiondeadlines.Lock(ctx, holder, client, sessiondeadlines.LockOptions{})
	require.NoError(t, err)

	report, err := remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: true, BatchSize: 10, LockBudget: 300 * time.Millisecond})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{client}, report.BusyClients, "the busy client is listed")
	require.EqualValues(t, 1, report.After.LimitedPending, "and its grant still counts against the cut-over gate")
	requireDeadlines(t, ctx, q, grant, pgtype.Timestamptz{}, pgtype.Timestamptz{})

	require.NoError(t, holder.Rollback(ctx))
	report, err = remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: true, BatchSize: 10, LockBudget: 300 * time.Millisecond})
	require.NoError(t, err)
	require.Empty(t, report.BusyClients)
	require.Zero(t, report.After.LimitedPending, "a later run covers it")
}
