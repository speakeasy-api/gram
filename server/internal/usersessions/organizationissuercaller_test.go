package usersessions_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

// The staff path refuses a consolidation its preflight blocks, just as the
// customer path does.
func TestOrganizationIssuerServiceRefusesBlockedMigration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	staff := usersessions.NewOrganizationIssuerService(testenv.NewLogger(t), testenv.NewTracerProvider(t), ti.conn, audit.NewLogger(), testHosts)
	caller := usersessions.OrganizationIssuerCaller{OrganizationID: authCtx.ActiveOrganizationID, UserID: "staff-subject", DisplayName: new("Staff Member")}

	source, err := staff.CreateOrganizationIssuer(ctx, caller, &orggen.CreateIssuerPayload{Slug: "staff-conflict-source", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	target, err := staff.CreateOrganizationIssuer(ctx, caller, &orggen.CreateIssuerPayload{Slug: "staff-conflict-target", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	sourceClient, err := seedUserSessionClient(t, ctx, ti.conn, uuid.MustParse(source.ID), "staff-duplicate-client")
	require.NoError(t, err)
	_, err = seedUserSessionClient(t, ctx, ti.conn, uuid.MustParse(target.ID), "staff-duplicate-client")
	require.NoError(t, err)
	_, err = seedUserSessionForClient(t, ctx, ti.conn, uuid.MustParse(source.ID), sourceClient.ID, urn.NewUserSubject("staff-conflict-user"))
	require.NoError(t, err)

	preflight, err := staff.PreviewOrganizationIssuerMigration(ctx, caller, &orggen.GetIssuerMigratePreflightPayload{SourceID: source.ID, TargetID: target.ID})
	require.NoError(t, err)
	require.False(t, preflight.CanMigrate)

	_, err = staff.MigrateOrganizationIssuer(ctx, caller, &orggen.MigrateIssuerPayload{SourceID: source.ID, TargetID: target.ID})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: source.ID})
	require.NoError(t, err)
}

// The staff path refuses a consolidation whose warnings were not confirmed
// with the preflight's fingerprint, and accepts it once they are.
func TestOrganizationIssuerServiceRequiresWarningsFingerprint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	staff := usersessions.NewOrganizationIssuerService(testenv.NewLogger(t), testenv.NewTracerProvider(t), ti.conn, audit.NewLogger(), testHosts)
	caller := usersessions.OrganizationIssuerCaller{OrganizationID: authCtx.ActiveOrganizationID, UserID: "staff-subject", DisplayName: new("Staff Member")}

	// Different session lengths make a warning the operator must confirm.
	source, err := staff.CreateOrganizationIssuer(ctx, caller, &orggen.CreateIssuerPayload{Slug: "staff-warning-source", AuthnChallengeMode: "chain", SessionDurationHours: 24})
	require.NoError(t, err)
	target, err := staff.CreateOrganizationIssuer(ctx, caller, &orggen.CreateIssuerPayload{Slug: "default", AuthnChallengeMode: "chain", SessionDurationHours: 48})
	require.NoError(t, err)

	preflight, err := staff.PreviewOrganizationIssuerMigration(ctx, caller, &orggen.GetIssuerMigratePreflightPayload{SourceID: source.ID, TargetID: target.ID})
	require.NoError(t, err)
	require.True(t, preflight.CanMigrate)
	require.NotEmpty(t, preflight.WarningsFingerprint)

	_, err = staff.MigrateOrganizationIssuer(ctx, caller, &orggen.MigrateIssuerPayload{SourceID: source.ID, TargetID: target.ID})
	requireOopsCode(t, err, oops.CodeConflict)

	result, err := staff.MigrateOrganizationIssuer(ctx, caller, &orggen.MigrateIssuerPayload{SourceID: source.ID, TargetID: target.ID, ConfirmedWarningsFingerprint: &preflight.WarningsFingerprint})
	require.NoError(t, err)
	require.True(t, result.SourceDeleted)
	require.Equal(t, target.ID, result.Issuer.ID)
}
