package keys_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

type tierLookupSpy struct {
	billing.Repository
	calls  atomic.Int32
	onTier func(ctx context.Context, orgID string) (*billing.Tier, bool, error)
}

func (s *tierLookupSpy) GetCustomerTier(ctx context.Context, orgID string) (*billing.Tier, bool, error) {
	s.calls.Add(1)
	if s.onTier != nil {
		return s.onTier(ctx, orgID)
	}
	tier, active, err := s.Repository.GetCustomerTier(ctx, orgID)
	if err != nil {
		return nil, false, fmt.Errorf("stub customer tier: %w", err)
	}
	return tier, active, nil
}

func TestKeyBasedAuth_ScopeRejectionSkipsBilling(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	require.NoError(t, orgrepo.New(ti.conn).SetAccountType(ctx, orgrepo.SetAccountTypeParams{
		GramAccountType: string(billing.TierBase),
		ID:              authCtx.ActiveOrganizationID,
	}))

	rawKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            "scope-rejection-key",
		KeyPrefix:       rawKey[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	spy := &tierLookupSpy{Repository: billing.NewStubClient(logger, testenv.NewTracerProvider(t)), calls: atomic.Int32{}, onTier: nil}
	keyAuth := auth.NewKeyAuth(ti.conn, logger, spy)

	_, err = keyAuth.KeyBasedAuth(ctx, rawKey, []string{"producer"})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.Zero(t, spy.calls.Load())

	_, err = keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	require.NoError(t, err)
	require.Equal(t, int32(1), spy.calls.Load())
}

func TestKeyBasedAuth_RejectsOrgDisabledDuringBillingReconciliation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	require.NoError(t, orgrepo.New(ti.conn).SetAccountType(ctx, orgrepo.SetAccountTypeParams{
		GramAccountType: string(billing.TierBase),
		ID:              authCtx.ActiveOrganizationID,
	}))

	rawKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	created, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            "disabled-during-billing-key",
		KeyPrefix:       rawKey[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	spy := &tierLookupSpy{
		Repository: billing.NewStubClient(logger, testenv.NewTracerProvider(t)),
		calls:      atomic.Int32{},
		onTier: func(ctx context.Context, orgID string) (*billing.Tier, bool, error) {
			require.NoError(t, testrepo.New(ti.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
				Whitelisted: true,
				Disabled:    true,
				ID:          orgID,
			}))
			tier := billing.TierPro
			return &tier, true, nil
		},
	}
	keyAuth := auth.NewKeyAuth(ti.conn, logger, spy)

	_, err = keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	require.Equal(t, int32(1), spy.calls.Load())

	key, err := keysrepo.New(ti.conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: created.ID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.False(t, key.LastAccessedAt.Valid)
}
