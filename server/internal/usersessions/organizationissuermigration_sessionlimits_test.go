package usersessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	issuersgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// Consolidation makes the target's inactivity timeout authoritative for future
// sign-ins on repointed servers, so a difference is a warning to confirm, an
// unset timeout reads differently from a configured one, and a later change
// to either side invalidates an earlier confirmation.
func TestOrganizationUserSessionIssuerMigratePreflightReportsInactivityTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sourceID := seedIssuer(t, ctx, ti, "idle-migrate-source")
	targetID := seedIssuer(t, ctx, ti, "idle-migrate-target")

	inactivityWarning := func(preflight *types.OrganizationUserSessionIssuerMigratePreflight) *types.UserSessionIssuerFieldMismatch {
		t.Helper()
		for _, warning := range preflight.Warnings {
			if warning.Field == "session_inactivity_timeout_seconds" {
				return warning
			}
		}
		return nil
	}

	preflight, err := ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: targetID.String()})
	require.NoError(t, err)
	require.Nil(t, inactivityWarning(preflight), "two unset timeouts do not differ")

	_, err = ti.service.UpdateUserSessionIssuer(ctx, &issuersgen.UpdateUserSessionIssuerPayload{ID: sourceID.String(), SessionInactivityTimeoutSeconds: new(3600)})
	require.NoError(t, err)

	preflight, err = ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: targetID.String()})
	require.NoError(t, err)
	warning := inactivityWarning(preflight)
	require.NotNil(t, warning, "removing the timeout from repointed sign-ins needs confirmation")
	require.Equal(t, "3600", warning.SourceValue)
	require.Empty(t, warning.TargetValue, "an unset timeout is empty, not a number")
	confirmed := preflight.WarningsFingerprint
	require.NotEmpty(t, confirmed)

	_, err = ti.service.UpdateUserSessionIssuer(ctx, &issuersgen.UpdateUserSessionIssuerPayload{ID: targetID.String(), SessionInactivityTimeoutSeconds: new(7200)})
	require.NoError(t, err)

	preflight, err = ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: targetID.String()})
	require.NoError(t, err)
	warning = inactivityWarning(preflight)
	require.NotNil(t, warning)
	require.Equal(t, "3600", warning.SourceValue)
	require.Equal(t, "7200", warning.TargetValue)
	require.NotEqual(t, confirmed, preflight.WarningsFingerprint)

	_, err = ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: sourceID.String(), TargetID: targetID.String(), ConfirmedWarningsFingerprint: &confirmed})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: sourceID.String(), TargetID: targetID.String(), ConfirmedWarningsFingerprint: &preflight.WarningsFingerprint})
	require.NoError(t, err)
}
