package usersessions_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// The dashboard's built-in Inspect client is registered on every issuer it is
// used against, under one fixed client_id. A source copy in use still merges
// into the target's copy, carrying its sessions and consents with it.
func TestOrganizationUserSessionIssuerMigrateMergesDashboardInspectClientInUse(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	repo := usersessionsrepo.New(ti.conn)

	sourceID := seedIssuer(t, ctx, ti, "inspect-merge-source")
	target, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{Slug: "inspect-merge-target", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	targetID := uuid.MustParse(target.ID)

	sourceClient, err := seedUserSessionClient(t, ctx, ti.conn, sourceID, usersessions.DashboardInspectClientID)
	require.NoError(t, err)
	targetClient, err := seedUserSessionClient(t, ctx, ti.conn, targetID, usersessions.DashboardInspectClientID)
	require.NoError(t, err)

	// One person approved the same upstream set through both issuers; another
	// only through the source.
	shared := urn.NewUserSubject("inspect-merge-shared")
	sourceShared, err := repo.CreateUserSessionConsent(ctx, usersessionsrepo.CreateUserSessionConsentParams{SubjectUrn: shared, RemoteSetHash: "shared-set", UserSessionClientID: sourceClient.ID})
	require.NoError(t, err)
	targetShared, err := repo.CreateUserSessionConsent(ctx, usersessionsrepo.CreateUserSessionConsentParams{SubjectUrn: shared, RemoteSetHash: "shared-set", UserSessionClientID: targetClient.ID})
	require.NoError(t, err)
	sourceOnlyConsent, err := seedUserSessionConsent(t, ctx, ti.conn, sourceClient.ID, urn.NewUserSubject("inspect-merge-source-only"))
	require.NoError(t, err)
	sourceSession, err := seedUserSessionForClient(t, ctx, ti.conn, sourceID, sourceClient.ID, shared)
	require.NoError(t, err)
	targetSession, err := seedUserSessionForClient(t, ctx, ti.conn, targetID, targetClient.ID, shared)
	require.NoError(t, err)

	preflight, err := ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: target.ID})
	require.NoError(t, err)
	require.True(t, preflight.CanMigrate)
	require.Empty(t, preflight.ConflictingClientIds)
	require.Equal(t, []string{usersessions.DashboardInspectClientID}, preflight.MergedClientIds)

	result, err := ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: sourceID.String(), TargetID: target.ID, ConfirmedWarningsFingerprint: &preflight.WarningsFingerprint})
	require.NoError(t, err)
	require.True(t, result.SourceDeleted)
	require.Equal(t, 1, result.ClientsMigrated)
	require.Equal(t, 2, result.ConsentsMigrated, "the shared consent is retired in favor of the target's, the other moves")
	require.Equal(t, 1, result.SessionsMigrated)

	_, err = repo.GetUserSessionClientByID(ctx, usersessionsrepo.GetUserSessionClientByIDParams{ID: sourceClient.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.ErrorIs(t, err, pgx.ErrNoRows, "the source copy is retired")
	targetClientAfter, err := repo.GetUserSessionClientByID(ctx, usersessionsrepo.GetUserSessionClientByIDParams{ID: targetClient.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetID, targetClientAfter.UserSessionIssuerID)

	_, err = repo.GetUserSessionConsentByID(ctx, usersessionsrepo.GetUserSessionConsentByIDParams{ID: sourceShared.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.ErrorIs(t, err, pgx.ErrNoRows, "the target's consent for the same subject and upstream set wins")
	targetSharedAfter, err := repo.GetUserSessionConsentByID(ctx, usersessionsrepo.GetUserSessionConsentByIDParams{ID: targetShared.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetClient.ID, targetSharedAfter.UserSessionClientID)
	sourceOnlyAfter, err := repo.GetUserSessionConsentByID(ctx, usersessionsrepo.GetUserSessionConsentByIDParams{ID: sourceOnlyConsent.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetClient.ID, sourceOnlyAfter.UserSessionClientID)
	require.Equal(t, targetID, sourceOnlyAfter.UserSessionIssuerID)

	sourceSessionAfter, err := repo.GetUserSessionByID(ctx, usersessionsrepo.GetUserSessionByIDParams{ID: sourceSession.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetID, sourceSessionAfter.UserSessionIssuerID)
	require.True(t, sourceSessionAfter.UserSessionClientID.Valid)
	require.Equal(t, targetClient.ID, sourceSessionAfter.UserSessionClientID.UUID)
	require.Equal(t, sourceSession.RefreshTokenHash, sourceSessionAfter.RefreshTokenHash, "the session's refresh token keeps working after the merge")
	targetSessionAfter, err := repo.GetUserSessionByID(ctx, usersessionsrepo.GetUserSessionByIDParams{ID: targetSession.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetClient.ID, targetSessionAfter.UserSessionClientID.UUID)

	migrateAudit, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionUserSessionIssuerMigrate)
	require.NoError(t, err)
	metadata, err := audittest.DecodeAuditData(migrateAudit.Metadata)
	require.NoError(t, err)
	require.Equal(t, []any{usersessions.DashboardInspectClientID}, metadata["merged_client_ids"])
}

// When only the source has the Inspect client, it has nothing to merge with
// and moves to the target like any other client.
func TestOrganizationUserSessionIssuerMigrateMovesDashboardInspectClientMissingOnTarget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	repo := usersessionsrepo.New(ti.conn)

	sourceID := seedIssuer(t, ctx, ti, "inspect-move-source")
	target, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{Slug: "inspect-move-target", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	targetID := uuid.MustParse(target.ID)

	sourceClient, err := seedUserSessionClient(t, ctx, ti.conn, sourceID, usersessions.DashboardInspectClientID)
	require.NoError(t, err)
	subject := urn.NewUserSubject("inspect-move-user")
	consent, err := seedUserSessionConsent(t, ctx, ti.conn, sourceClient.ID, subject)
	require.NoError(t, err)
	session, err := seedUserSessionForClient(t, ctx, ti.conn, sourceID, sourceClient.ID, subject)
	require.NoError(t, err)

	preflight, err := ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: target.ID})
	require.NoError(t, err)
	require.True(t, preflight.CanMigrate)
	require.Empty(t, preflight.ConflictingClientIds)
	require.Empty(t, preflight.MergedClientIds)

	result, err := ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: sourceID.String(), TargetID: target.ID, ConfirmedWarningsFingerprint: &preflight.WarningsFingerprint})
	require.NoError(t, err)
	require.True(t, result.SourceDeleted)
	require.Equal(t, 1, result.ClientsMigrated)

	clientAfter, err := repo.GetUserSessionClientByID(ctx, usersessionsrepo.GetUserSessionClientByIDParams{ID: sourceClient.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err, "the client row itself moves")
	require.Equal(t, targetID, clientAfter.UserSessionIssuerID)
	require.Equal(t, usersessions.DashboardInspectClientID, clientAfter.ClientID)

	consentAfter, err := repo.GetUserSessionConsentByID(ctx, usersessionsrepo.GetUserSessionConsentByIDParams{ID: consent.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, sourceClient.ID, consentAfter.UserSessionClientID)
	require.Equal(t, targetID, consentAfter.UserSessionIssuerID)
	sessionAfter, err := repo.GetUserSessionByID(ctx, usersessionsrepo.GetUserSessionByIDParams{ID: session.ID, ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.Equal(t, targetID, sessionAfter.UserSessionIssuerID)
	require.Equal(t, sourceClient.ID, sessionAfter.UserSessionClientID.UUID)
}

// The Inspect rule keys on the built-in client's fixed client_id, not on the
// row's shape: an ordinary public DCR client shared by both issuers, with the
// same live sessions and consents, still blocks.
func TestOrganizationUserSessionIssuerMigratePreflightBlocksPublicDcrClientShapedLikeInspect(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sourceID := seedIssuer(t, ctx, ti, "inspect-shape-source")
	target, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{Slug: "inspect-shape-target", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	targetID := uuid.MustParse(target.ID)

	duplicateClientID := "client_" + uuid.NewString()
	sourceClient, err := seedUserSessionClient(t, ctx, ti.conn, sourceID, duplicateClientID)
	require.NoError(t, err)
	targetClient, err := seedUserSessionClient(t, ctx, ti.conn, targetID, duplicateClientID)
	require.NoError(t, err)
	subject := urn.NewUserSubject("inspect-shape-user")
	_, err = seedUserSessionConsent(t, ctx, ti.conn, sourceClient.ID, subject)
	require.NoError(t, err)
	_, err = seedUserSessionForClient(t, ctx, ti.conn, sourceID, sourceClient.ID, subject)
	require.NoError(t, err)
	_, err = seedUserSessionForClient(t, ctx, ti.conn, targetID, targetClient.ID, subject)
	require.NoError(t, err)

	preflight, err := ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: target.ID})
	require.NoError(t, err)
	require.False(t, preflight.CanMigrate)
	require.Equal(t, []string{duplicateClientID}, preflight.ConflictingClientIds)
	require.Empty(t, preflight.MergedClientIds)

	_, err = ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: sourceID.String(), TargetID: target.ID, ConfirmedWarningsFingerprint: &preflight.WarningsFingerprint})
	requireOopsCode(t, err, oops.CodeConflict)
}
