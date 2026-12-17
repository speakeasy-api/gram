package orgencryptionapi_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/org_encryption"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/productfeaturestest"
)

func TestStartWithKey_StartsOnACustomerKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")

	started, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, "customer_managed", started.KeyMode)
	require.Equal(t, "active", started.ConfigState)
	require.Equal(t, key.ID, started.KeyID)
	require.Nil(t, started.SwitchCompletesAt)

	config, err := ti.service.GetConfig(asReader(t, ctx), &gen.GetConfigPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, started.ID, config.ID)

	err = ti.service.DeleteKey(asAdmin(t, ctx), &gen.DeleteKeyPayload{ID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestStartWithKey_ConflictsOnceConfigured(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ti.provision(t)
	key := ti.createKey(t, ctx, "customer-kek")

	_, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestStartWithKey_RequiresAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")

	_, err := ti.service.StartWithKey(asReader(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestStartWithKey_RejectsAnUnknownKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: "0190e5a4-0000-7000-8000-000000000000", SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestStartWithKey_RejectsAManagedKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ti.provision(t)
	config, err := ti.service.GetConfig(asReader(t, ctx), &gen.GetConfigPayload{SessionToken: nil})
	require.NoError(t, err)

	_, err = ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: config.KeyID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestStartWithKey_RequiresTheEntitlement(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")
	productfeaturestest.Disable(t, ctx, ti.conn, ti.features, ti.orgID, productfeatures.FeatureCustomerManagedEncryptionKeys)

	_, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestStartWithKey_DrawsOnTheKeyCheckBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")

	// Exhaust the per-organization budget through verifyKey.
	var err error
	for range 20 {
		if _, err = ti.service.VerifyKey(asAdmin(t, ctx), &gen.VerifyKeyPayload{ID: key.ID, SessionToken: nil}); err != nil {
			break
		}
	}
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	_, err = ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	_, err = ti.service.GetConfig(asReader(t, ctx), &gen.GetConfigPayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestKeyCheckBudget_IsChargedOnlyForEligibleRequests(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ti.provision(t)
	key := ti.createKey(t, ctx, "customer-kek")

	var err error
	for range 20 {
		if _, err = ti.service.VerifyKey(asAdmin(t, ctx), &gen.VerifyKeyPayload{ID: key.ID, SessionToken: nil}); err != nil {
			break
		}
	}
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	// Each request below is refused, or does nothing, before any key check,
	// so the exhausted budget never shows.
	_, err = ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ti.service.CompleteSwitch(asAdmin(t, ctx), &gen.CompleteSwitchPayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ti.service.RollbackSwitch(asAdmin(t, ctx), &gen.RollbackSwitchPayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	resumed, err := ti.service.Resume(asAdmin(t, ctx), &gen.ResumePayload{SessionToken: nil})
	require.NoError(t, err, "resuming an active configuration does nothing")
	require.Equal(t, "active", resumed.ConfigState)

	// An eligible switch does check the key, and is refused for the budget.
	_, err = ti.service.SwitchKey(asAdmin(t, ctx), &gen.SwitchKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)
}

// exhaustKeyCheckBudget spends the organization's key check budget through
// verifyKey.
func (ti *testInstance) exhaustKeyCheckBudget(t *testing.T, ctx context.Context, keyID string) {
	t.Helper()

	var err error
	for range 20 {
		if _, err = ti.service.VerifyKey(asAdmin(t, ctx), &gen.VerifyKeyPayload{ID: keyID, SessionToken: nil}); err != nil {
			break
		}
	}
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)
}

func TestKeyCheckBudget_ChargesEligibleSwitchSteps(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ti.provision(t)
	key := ti.createKey(t, ctx, "customer-kek")
	_, err := ti.service.SwitchKey(asAdmin(t, ctx), &gen.SwitchKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	require.NoError(t, err)
	ti.exhaustKeyCheckBudget(t, ctx, key.ID)

	// Switching to the key already in use is refused before any check.
	_, err = ti.service.SwitchKey(asAdmin(t, ctx), &gen.SwitchKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ti.service.CompleteSwitch(asAdmin(t, ctx), &gen.CompleteSwitchPayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	_, err = ti.service.RollbackSwitch(asAdmin(t, ctx), &gen.RollbackSwitchPayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	_, err = ti.service.RotateDataKey(asAdmin(t, ctx), &gen.RotateDataKeyPayload{UseCase: string(orgencryption.UseCaseTailscaleGatewayState), SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)
}

func TestKeyCheckBudget_ChargesResumingASuspendedConfiguration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ti.provision(t)
	key := ti.createKey(t, ctx, "customer-kek")
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "test suspension", orgencryption.SystemActor()))
	ti.exhaustKeyCheckBudget(t, ctx, key.ID)

	_, err := ti.service.Resume(asAdmin(t, ctx), &gen.ResumePayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeRateLimitExceeded)

	// The health probe is Speakeasy's own work and is never charged.
	require.NoError(t, ti.fixture.Provisioner.Check(t.Context(), ti.orgID))
	config, err := ti.service.GetConfig(asReader(t, ctx), &gen.GetConfigPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, "active", config.ConfigState)
}

func TestKeyCheckBudget_RotationWithoutADataKeyIsRefusedBeforeTheBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")
	_, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	require.NoError(t, err)
	ti.exhaustKeyCheckBudget(t, ctx, key.ID)

	// No feature has encrypted yet, so there is no data key to rotate.
	_, err = ti.service.RotateDataKey(asAdmin(t, ctx), &gen.RotateDataKeyPayload{UseCase: string(orgencryption.UseCaseTailscaleGatewayState), SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}
