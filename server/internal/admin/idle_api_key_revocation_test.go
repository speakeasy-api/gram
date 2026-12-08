package admin

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func enableIdleKeyRevocation(t *testing.T, svc *Service) {
	t.Helper()
	svc.SetIdleAPIKeyRevocation(keys.IdleAPIKeyRevocation{
		DB:                   svc.db,
		Audit:                audit.NewLogger(),
		Flags:                &feature.InMemory{},
		Logger:               testenv.NewLogger(t),
		InternalOrganization: staff.Organization{},
		PageSize:             10,
		TimeBudget:           time.Minute,
		ReportBudget:         time.Minute,
		Now:                  time.Now,
		ListRevokedKeys:      false,
	})
}

// createNeverUsedIdleKey creates a key 60 days old that was never used, so it
// is idle on any plan.
func createNeverUsedIdleKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) keysrepo.ApiKey {
	t.Helper()
	key, err := keysrepo.New(conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  organizationID,
		ProjectID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedByUserID: "user-idle-keys",
		Name:            "ci-deploy",
		KeyPrefix:       "gram_test_ci-de",
		KeyHash:         uuid.NewString(),
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).SetAPIKeyActivityFixture(ctx, testrepo.SetAPIKeyActivityFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: time.Now().Add(-60 * 24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		LastAccessedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		ID:             key.ID,
	}))
	return key
}

func TestPreviewIdleAPIKeyRevocation_ListsIdleKeysWithoutRevokingThem(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	enableIdleKeyRevocation(t, svc)

	organizationID := createHooksRolloutOrganization(t, ctx, conn, "idle-keys-"+uuid.NewString()[:8])
	key := createNeverUsedIdleKey(t, ctx, conn, organizationID)

	preview, err := svc.PreviewIdleAPIKeyRevocation(ctx, &gen.PreviewIdleAPIKeyRevocationPayload{})
	require.NoError(t, err)
	_, err = time.Parse(time.RFC3339Nano, preview.AsOf)
	require.NoError(t, err, "as_of is the snapshot time")

	var organization *gen.AdminIdleAPIKeyOrganization
	for _, o := range preview.Organizations {
		if o.ID == organizationID {
			organization = o
		}
	}
	require.NotNil(t, organization)
	require.Equal(t, "free", organization.AccountType)
	require.Equal(t, "Hooks Rollout Org", organization.Name)
	require.True(t, organization.Enforced)
	require.Equal(t, 1, organization.IdleKeys)
	require.Len(t, organization.Keys, 1)
	require.Equal(t, key.ID.String(), organization.Keys[0].ID)
	require.Equal(t, "ci-deploy", organization.Keys[0].Name)
	require.Equal(t, "gram_test_ci-de", organization.Keys[0].KeyPrefix)
	require.Nil(t, organization.Keys[0].LastUsedAt)

	stored, err := keysrepo.New(conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: key.ID, OrganizationID: organizationID})
	require.NoError(t, err)
	require.False(t, stored.Deleted, "a dry run revokes nothing")
}

func TestPreviewIdleAPIKeyRevocation_UnavailableWithoutTheJob(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.PreviewIdleAPIKeyRevocation(ctx, &gen.PreviewIdleAPIKeyRevocationPayload{})
	requireOopsCode(t, err, oops.CodeUnavailable)
}

func TestRunIdleAPIKeyRevocation(t *testing.T) {
	t.Parallel()

	t.Run("revokes idle keys and returns them", func(t *testing.T) {
		t.Parallel()
		ctx, svc, conn := newTestAdminService(t)
		enableIdleKeyRevocation(t, svc)
		organizationID := createHooksRolloutOrganization(t, ctx, conn, "idle-run-"+uuid.NewString()[:8])
		key := createNeverUsedIdleKey(t, ctx, conn, organizationID)

		run, err := svc.RunIdleAPIKeyRevocation(withStaffOperator(ctx), &gen.RunIdleAPIKeyRevocationPayload{})
		require.NoError(t, err)
		require.False(t, run.OutOfTime)
		require.False(t, run.StoppedOnError)
		require.Equal(t, len(run.RevokedKeys), run.Revoked)

		var revoked *gen.AdminRevokedIdleAPIKey
		for _, k := range run.RevokedKeys {
			if k.ID == key.ID.String() {
				revoked = k
			}
		}
		require.NotNil(t, revoked, "the run lists the key it revoked")
		require.Equal(t, organizationID, revoked.OrganizationID)
		require.Equal(t, "Hooks Rollout Org", revoked.OrganizationName)
		require.Equal(t, "ci-deploy", revoked.Name)
		require.Equal(t, "gram_test_ci-de", revoked.KeyPrefix)
		require.Nil(t, revoked.LastUsedAt)

		stored, err := keysrepo.New(conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: key.ID, OrganizationID: organizationID})
		require.NoError(t, err)
		require.True(t, stored.Deleted, "the run revokes the key before it returns")

		// The audit entry is the daily run's, with no staff identity, so a
		// customer sees why the key went and its holder is told it was idle.
		entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionKeyRevoke, key.ID.String())
		require.NoError(t, err)
		require.Equal(t, "system", entry.ActorType)
		require.Equal(t, "idle-api-key-revoker", entry.ActorID)
		require.Equal(t, "Revoked automatically after 30 days without use", entry.ActorDisplay)
	})

	t.Run("finishes when the client disconnects", func(t *testing.T) {
		t.Parallel()
		ctx, svc, conn := newTestAdminService(t)
		enableIdleKeyRevocation(t, svc)
		organizationID := createHooksRolloutOrganization(t, ctx, conn, "idle-gone-"+uuid.NewString()[:8])
		key := createNeverUsedIdleKey(t, ctx, conn, organizationID)

		requestCtx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := svc.RunIdleAPIKeyRevocation(requestCtx, &gen.RunIdleAPIKeyRevocationPayload{})
		require.NoError(t, err)

		stored, err := keysrepo.New(conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: key.ID, OrganizationID: organizationID})
		require.NoError(t, err)
		require.True(t, stored.Deleted)
	})

	t.Run("refuses while a run is in progress", func(t *testing.T) {
		t.Parallel()
		ctx, svc, _ := newTestAdminService(t)
		enableIdleKeyRevocation(t, svc)
		svc.idleKeyRevocationRunning.Lock()
		defer svc.idleKeyRevocationRunning.Unlock()

		_, err := svc.RunIdleAPIKeyRevocation(ctx, &gen.RunIdleAPIKeyRevocationPayload{})
		requireOopsCode(t, err, oops.CodeConflict)
	})

	t.Run("unavailable without the job", func(t *testing.T) {
		t.Parallel()
		ctx, svc, _ := newTestAdminService(t)

		_, err := svc.RunIdleAPIKeyRevocation(ctx, &gen.RunIdleAPIKeyRevocationPayload{})
		requireOopsCode(t, err, oops.CodeUnavailable)
	})
}
