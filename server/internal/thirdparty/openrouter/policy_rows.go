package openrouter

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// ErrFederationRequired is returned when an organization's key type has only a
// policy-only row and this process is not configured to federate it: there is
// no key of its own to use, and none is ever minted for it.
var ErrFederationRequired = errors.New("openrouter: inference requires workload identity federation")

// policyOnly reports whether row is a policy-only row: it holds an
// organization's monthly limit and disable causes for a key type the
// organization uses through federated access tokens, and there is no upstream
// key of its own. The row is then the only record of that policy, so changes
// to it are local and nothing is sent to OpenRouter.
func policyOnly(row repo.OpenrouterApiKey) bool {
	return !row.KeyHash.Valid
}

// ensurePolicyRow returns the organization's row for keyType, creating a
// policy-only row when there is none. A new row starts as a minted key's row
// would: enabled, with the organization's default monthly limit. Creation
// takes the billing and provisioning locks in the order key minting does, so
// it serializes with billing changes and with concurrent first requests.
func (o *OpenRouter) ensurePolicyRow(ctx context.Context, orgID string, keyType KeyType) (repo.OpenrouterApiKey, error) {
	params := repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(keyType)}
	row, err := o.repo.GetOpenRouterAPIKey(ctx, params)
	switch {
	case err == nil:
		return row, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return repo.OpenrouterApiKey{}, fmt.Errorf("read openrouter policy row: %w", err)
	}

	dbtx, err := o.db.Begin(ctx)
	if err != nil {
		return repo.OpenrouterApiKey{}, fmt.Errorf("begin openrouter policy row creation: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := AcquireAPIKeyBillingTransactionLock(ctx, dbtx, orgID, keyType); err != nil {
		return repo.OpenrouterApiKey{}, fmt.Errorf("lock openrouter key billing: %w", err)
	}
	if err := AcquireAPIKeyProvisioningTransactionLock(ctx, dbtx, orgID, keyType); err != nil {
		return repo.OpenrouterApiKey{}, fmt.Errorf("lock openrouter key provisioning: %w", err)
	}

	txRepo := o.repo.WithTx(dbtx)
	row, err = txRepo.GetOpenRouterAPIKey(ctx, params)
	switch {
	case err == nil:
		return row, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return repo.OpenrouterApiKey{}, fmt.Errorf("read openrouter policy row: %w", err)
	}

	org, err := o.orgRepo.WithTx(dbtx).GetOrganizationMetadata(ctx, orgID)
	if err != nil {
		return repo.OpenrouterApiKey{}, fmt.Errorf("read organization for openrouter policy row: %w", err)
	}

	row, err = txRepo.CreateOpenRouterPolicyRow(ctx, repo.CreateOpenRouterPolicyRowParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		MonthlyCredits: int64(o.defaultLimitForOrg(ctx, dbtx, org)),
	})
	if err != nil {
		// The locks make a conflict impossible short of a soft-deleted row,
		// which the read above does not return; fail rather than guess.
		return repo.OpenrouterApiKey{}, fmt.Errorf("create openrouter policy row: %w", err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return repo.OpenrouterApiKey{}, fmt.Errorf("commit openrouter policy row: %w", err)
	}

	return row, nil
}

// errPolicyRow wraps a policy row failure for the inference path.
func (o *OpenRouter) errPolicyRow(ctx context.Context, err error) error {
	return oops.E(oops.CodeUnexpected, err, "error reading open router key data").LogError(ctx, o.logger)
}
