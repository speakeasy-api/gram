package usersessions_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// Issuer consolidation locks the grants it may touch in id order before it
// rekeys attachments, so it never deadlocks with remote session deadline
// maintenance, which also locks grants in id order. The two attachments here
// are ordered the reverse of their grants, and the grants already carry the
// target's provenance, so without the prelock the rekey would take the second
// grant first.
func TestOrganizationUserSessionIssuerMigrateLocksGrantsInIDOrder(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	sourceID := seedIssuer(t, ctx, ti, "lock-order-source")
	targetID := seedIssuer(t, ctx, ti, "lock-order-target")
	clientID := seedMigrationRemoteClient(t, ctx, ti, "lock-order-upstream", sourceID, targetID)

	lender := "user_" + uuid.NewString()
	_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: lender, Email: lender + "@example.com", DisplayName: lender, PhotoUrl: pgtype.Text{}, Admin: false})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: authCtx.ActiveOrganizationID, UserID: pgtype.Text{String: lender, Valid: true}})
	require.NoError(t, err)

	grant := func(subject string) remotesessionsrepo.RemoteSession {
		t.Helper()
		row, err := remotesessionsrepo.New(ti.conn).UpsertRemoteSessionFixture(ctx, remotesessionsrepo.UpsertRemoteSessionFixtureParams{
			SubjectUrn:            urn.NewUserSubject(subject),
			UserSessionIssuerID:   targetID,
			RemoteSessionClientID: clientID,
			AccessTokenEncrypted:  "test-ciphertext",
			Scopes:                []string{"openid"},
		})
		require.NoError(t, err)
		return row
	}
	first, second := grant(authCtx.UserID), grant(lender)
	if second.ID.String() < first.ID.String() {
		first, second = second, first
	}
	attach := func(login remotesessionsrepo.RemoteSession) uuid.UUID {
		t.Helper()
		agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{OrganizationID: authCtx.ActiveOrganizationID, OwnerUserID: authCtx.UserID, Name: "lock-order agent " + uuid.NewString()[:8]})
		require.NoError(t, err)
		id, err := testrepo.New(ti.conn).InsertPrincipalRemoteSessionBindingFixture(ctx, testrepo.InsertPrincipalRemoteSessionBindingFixtureParams{
			ProjectID:             *authCtx.ProjectID,
			OrganizationID:        authCtx.ActiveOrganizationID,
			PrincipalID:           agent.ID,
			UserSessionIssuerID:   sourceID,
			RemoteSessionClientID: clientID,
			RemoteSessionID:       login.ID,
			GrantGeneration:       login.GrantGeneration,
			AttachedBySubjectID:   login.SubjectUrn.String(),
		})
		require.NoError(t, err)
		return id
	}
	// The attachment to the later grant is made first, so binding order is the
	// reverse of grant order.
	secondBinding := attach(second)
	// Ids are time-ordered to the millisecond; let the clock move on.
	mark := time.Now()
	require.Eventually(t, func() bool { return time.Since(mark) > 3*time.Millisecond }, time.Second, time.Millisecond)
	firstBinding := attach(first)
	require.Less(t, secondBinding.String(), firstBinding.String(), "binding order is the reverse of grant order")

	// The preview runs the migration too, so take it before anything is held.
	payload := confirmedMigratePayload(t, ctx, ti, sourceID.String(), targetID.String())

	// Deadline maintenance holds the first grant.
	maintenance := testenv.BeginTx(t, ctx, ti.conn)
	hold := func(g remotesessionsrepo.RemoteSession) error {
		return remotesessionsrepo.New(maintenance).SetRemoteSessionDeadlines(ctx, remotesessionsrepo.SetRemoteSessionDeadlinesParams{
			SessionExpiresAt: pgtype.Timestamptz{}, SessionIdleExpiresAt: pgtype.Timestamptz{}, ID: g.ID, RemoteSessionClientID: clientID,
		})
	}
	require.NoError(t, hold(first))
	maintenancePID, err := testrepo.New(maintenance).BackendPIDFixture(ctx)
	require.NoError(t, err)

	migrated := make(chan error, 1)
	go func() {
		_, err := ti.service.MigrateIssuer(ctx, payload)
		migrated <- err
	}()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: maintenancePID, QueryPattern: "%"})
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond, "the migration waits for the first grant")

	// Maintenance moves on to the second grant: the migration does not hold it.
	require.NoError(t, hold(second), "no deadlock with the migration")
	require.NoError(t, maintenance.Commit(ctx))
	require.NoError(t, <-migrated)

	requireMigrationAttachment(t, ctx, ti, firstBinding, targetID, first.ID)
	requireMigrationAttachment(t, ctx, ti, secondBinding, targetID, second.ID)
}
