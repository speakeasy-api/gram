package usersessions_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// Issuer consolidation rekeys attachments in attachment order, which here is
// the reverse of grant order, so it can hold the higher grant while waiting
// for the lower. Deadline maintenance takes all of a client's grants at once
// or none, so it never holds the lower grant at the same time, and neither
// operation deadlocks.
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
			SubjectUrn:              urn.NewUserSubject(subject),
			UserSessionIssuerID:     targetID,
			RemoteSessionClientID:   clientID,
			AccessTokenOrgEncrypted: "test-ciphertext",
			Scopes:                  []string{"openid"},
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

	// Another writer holds the lower grant's attachment, so the migration's
	// rekey, which locks attachment and grant together in attachment order,
	// takes the higher grant and then waits with the lower grant still free.
	holder := testenv.BeginTx(t, ctx, ti.conn)
	require.NoError(t, authclientbackfill.New(holder).LockAttachmentBinding(ctx, authclientbackfill.LockAttachmentBindingParams{BindingID: firstBinding, OrganizationID: authCtx.ActiveOrganizationID}))
	holderPID, err := testrepo.New(holder).BackendPIDFixture(ctx)
	require.NoError(t, err)

	migrated := make(chan error, 1)
	go func() {
		_, err := ti.service.MigrateIssuer(ctx, payload)
		migrated <- err
	}()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: holderPID, QueryPattern: "%"})
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond, "the migration waits for the lower grant")

	// Deadline maintenance runs on the client now. It takes every grant at
	// once or none, so it never holds the lower grant while waiting for the
	// higher one the migration holds.
	var busy atomic.Int32
	maintained := make(chan error, 1)
	go func() {
		tx, err := ti.conn.Begin(context.WithoutCancel(ctx)) //nolint:glint // notestingrawsql: transaction boundary only; the locks use generated SQLc methods.
		if err != nil {
			maintained <- err
			return
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := remotesessionsrepo.New(tx).LockRemoteSessionClientForAuthMethodWrite(ctx, remotesessionsrepo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientID, ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}}); err != nil {
			maintained <- err
			return
		}
		if _, err := sessiondeadlines.Recompute(ctx, tx, clientID, sessiondeadlines.LockOptions{Budget: 10 * time.Second, OnBusy: func() { busy.Add(1) }}); err != nil {
			maintained <- err
			return
		}
		maintained <- tx.Commit(ctx)
	}()
	require.Eventually(t, func() bool { return busy.Load() > 0 }, 5*time.Second, 10*time.Millisecond, "maintenance finds the higher grant held")

	// A failed maintenance attempt leaves the lower grant free: another
	// transaction can take it at once.
	probe := testenv.BeginTx(t, ctx, ti.conn)
	_, err = testrepo.New(probe).SetLocalLockTimeoutFixture(ctx, "200ms")
	require.NoError(t, err)
	require.NoError(t, remotesessionsrepo.New(probe).SetRemoteSessionDeadlines(ctx, remotesessionsrepo.SetRemoteSessionDeadlinesParams{
		SessionExpiresAt: pgtype.Timestamptz{}, SessionIdleExpiresAt: pgtype.Timestamptz{}, ID: first.ID, RemoteSessionClientID: clientID,
	}), "maintenance does not hold the lower grant while the higher one is held")
	require.NoError(t, probe.Rollback(ctx))

	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, <-migrated, "no deadlock with deadline maintenance")
	require.NoError(t, <-maintained)

	requireMigrationAttachment(t, ctx, ti, firstBinding, targetID, first.ID)
	requireMigrationAttachment(t, ctx, ti, secondBinding, targetID, second.ID)
}

// Attachment provisioning can hold a grant through an attachment on a third
// issuer and then need the source issuer for a later attachment on the same
// grant. The migration holds the source issuer, so it must not wait for that
// grant: the source attachment is not rekeyed when the agent already has the
// matching target attachment, and the grant's provenance is the third issuer.
func TestOrganizationUserSessionIssuerMigrateDoesNotWaitOnAGrantItLeaves(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sourceID := seedIssuer(t, ctx, ti, "leave-grant-source")
	targetID := seedIssuer(t, ctx, ti, "leave-grant-target")
	thirdID := seedIssuer(t, ctx, ti, "leave-grant-third")
	clientID := seedMigrationRemoteClient(t, ctx, ti, "leave-grant-upstream", sourceID, targetID, thirdID)
	// One agent attached on the third issuer; another on the source and the
	// matching target. All use the same login, made through the third issuer.
	login, thirdBindings := seedMigrationAttachments(t, ctx, ti, "leave-grant-third-agent", thirdID, clientID, thirdID)
	_, pairBindings := seedMigrationAttachments(t, ctx, ti, "leave-grant-pair-agent", thirdID, clientID, sourceID, targetID)
	payload := confirmedMigratePayload(t, ctx, ti, sourceID.String(), targetID.String())

	// Provisioning holds the grant through the third-issuer attachment.
	provisioning := testenv.BeginTx(t, ctx, ti.conn)
	provisioner := authclientbackfill.New(provisioning)
	require.NoError(t, provisioner.LockAttachmentSession(ctx, authclientbackfill.LockAttachmentSessionParams{BindingID: thirdBindings[thirdID], OrganizationID: authCtx.ActiveOrganizationID}))

	migrated := make(chan error, 1)
	go func() {
		_, err := ti.service.MigrateIssuer(ctx, payload)
		migrated <- err
	}()
	select {
	case err := <-migrated:
		require.NoError(t, err, "the migration completes without the held grant")
	case <-time.After(15 * time.Second):
		t.Fatal("the migration waited for a grant it does not change")
	}

	// Provisioning moves on to the source attachment and its issuer.
	require.NoError(t, provisioner.LockAttachmentIssuers(ctx, authclientbackfill.LockAttachmentIssuersParams{BindingID: pairBindings[sourceID], OrganizationID: authCtx.ActiveOrganizationID}))
	require.NoError(t, provisioning.Commit(ctx))
	requireMigrationAttachment(t, ctx, ti, pairBindings[targetID], targetID, login)
}
