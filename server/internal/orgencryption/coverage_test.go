package orgencryption_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

// countedStore is a copy store that reports fixed counts. Coverage calls none
// of its other CopyStore methods.
type countedStore struct {
	orgencryption.CopyStore

	columns orgencryption.CopyColumns
	counts  orgencryption.CopyCounts
}

func (s countedStore) Columns() orgencryption.CopyColumns { return s.columns }

func (s countedStore) Count(context.Context, string) (orgencryption.CopyCounts, error) {
	return s.counts, nil
}

// storesFor gives every listed use case one movable store reporting the given
// counts.
func storesFor(counts orgencryption.CopyCounts, useCases ...orgencryption.UseCase) []orgencryption.CoverageStores {
	stores := make([]orgencryption.CoverageStores, 0, len(useCases))
	for _, useCase := range useCases {
		stores = append(stores, orgencryption.CoverageStores{
			UseCase: useCase,
			Stores:  []orgencryption.CopyStore{countedStore{CopyStore: nil, columns: orgencryption.CopyColumns{UseCase: useCase, PlatformColumn: "", OrgColumn: ""}, counts: counts}},
			Movable: true,
		})
	}

	return stores
}

func (ti *transitionInstance) coverage(t *testing.T, stores ...orgencryption.CoverageStores) (orgencryption.Mode, map[orgencryption.UseCase]orgencryption.CoverageStatus) {
	t.Helper()

	coverage, err := ti.transitions.Coverage(t.Context(), ti.orgID, stores)
	require.NoError(t, err)

	byUseCase := make(map[orgencryption.UseCase]orgencryption.CoverageStatus, len(coverage.UseCases))
	for _, entry := range coverage.UseCases {
		byUseCase[entry.UseCase] = entry.Status
	}

	return coverage.KeyMode, byUseCase
}

// recordTransition writes a transition row directly, standing in for the
// enroll, finalize and clear steps a feature's migration takes.
func (ti *transitionInstance) recordTransition(t *testing.T, useCase orgencryption.UseCase, state orgencryption.TransitionState, clearedAt pgtype.Timestamptz) {
	t.Helper()

	_, err := repo.New(ti.conn).CreateEncryptionTransition(t.Context(), repo.CreateEncryptionTransitionParams{
		OrganizationID:          ti.orgID,
		UseCase:                 string(useCase),
		State:                   string(state),
		PlatformCopiesClearedAt: clearedAt,
	})
	require.NoError(t, err)
}

func cleared() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true}
}

func TestCoverage_NothingIsProtectedWithoutAConfiguration(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	ti.recordTransition(t, orgencryption.UseCaseSlackWorkspaceTokens, orgencryption.TransitionStateOrgKMS, cleared())

	keyMode, byUseCase := ti.coverage(t, storesFor(orgencryption.CopyCounts{}, orgencryption.UseCaseSlackWorkspaceTokens, orgencryption.UseCaseDeviceIntegrationCredentials)...)
	require.Empty(t, keyMode)
	require.NotEmpty(t, byUseCase)
	for useCase, status := range byUseCase {
		require.NotEqual(t, orgencryption.CoverageStatusProtected, status, "use case %q cannot be protected without an organization key", useCase)
	}

	require.Equal(t, orgencryption.CoverageStatusNewValuesOnly, byUseCase[orgencryption.UseCaseTailscaleGatewayState])
	require.Equal(t, orgencryption.CoverageStatusNotMoved, byUseCase[orgencryption.UseCaseDeviceIntegrationCredentials])
	require.Equal(t, orgencryption.CoverageStatusNotAvailable, byUseCase[orgencryption.UseCaseChatTranscripts])
}

func TestCoverage_ReportsEachStatusOnTheCustomerKey(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.NoError(t, err)

	keyMode, byUseCase := ti.coverage(t, storesFor(orgencryption.CopyCounts{}, orgencryption.UseCaseSlackWorkspaceTokens)...)
	require.Equal(t, orgencryption.ModeCustomerManaged, keyMode)

	require.Equal(t, orgencryption.CoverageStatusProtected, byUseCase[orgencryption.UseCaseTailscaleGatewayState], "values never sealed with the platform key are protected")
	require.Equal(t, orgencryption.CoverageStatusNotMoved, byUseCase[orgencryption.UseCaseSlackWorkspaceTokens])
	require.Equal(t, orgencryption.CoverageStatusNewValuesOnly, byUseCase[orgencryption.UseCaseAIIntegrationKeys])
	require.Equal(t, orgencryption.CoverageStatusNewValuesOnly, byUseCase[orgencryption.UseCaseChannelsMessages])
	require.Equal(t, orgencryption.CoverageStatusNotAvailable, byUseCase[orgencryption.UseCaseChatTranscripts])
}

func TestCoverage_UnmovableUseCasesAreNotAvailable(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	ti.provision(t)
	unmovable := orgencryption.CoverageStores{UseCase: orgencryption.UseCaseMarketplaceTokens, Stores: nil, Movable: false}

	_, byUseCase := ti.coverage(t, unmovable)
	require.Equal(t, orgencryption.CoverageStatusNotAvailable, byUseCase[orgencryption.UseCaseMarketplaceTokens], "no move is promised without a way to move")
	require.Equal(t, orgencryption.CoverageStatusNotAvailable, byUseCase[orgencryption.UseCaseAIProviderKeys], "no stores at all")
}

func TestCoverage_DualWriteIsMoving(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	_, err := ti.transitions.Enroll(t.Context(), ti.orgID, orgencryption.UseCaseSlackWorkspaceTokens, orgencryption.SystemActor())
	require.NoError(t, err)

	keyMode, byUseCase := ti.coverage(t, storesFor(orgencryption.CopyCounts{}, orgencryption.UseCaseSlackWorkspaceTokens)...)
	require.Equal(t, orgencryption.ModeSpeakeasyManaged, keyMode, "enrolling provisions a managed key")
	require.Equal(t, orgencryption.CoverageStatusMoving, byUseCase[orgencryption.UseCaseSlackWorkspaceTokens])
}

func TestCoverage_OrgKMSIsProtectedOnlyOnceCopiesAreGone(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		clearedAt pgtype.Timestamptz
		counts    orgencryption.CopyCounts
		want      orgencryption.CoverageStatus
	}{
		{name: "cleared with no platform copies", clearedAt: cleared(), counts: orgencryption.CopyCounts{}, want: orgencryption.CoverageStatusProtected},
		{name: "clear not finished", clearedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, counts: orgencryption.CopyCounts{}, want: orgencryption.CoverageStatusMoving},
		{name: "late platform copy", clearedAt: cleared(), counts: orgencryption.CopyCounts{PlatformCopies: 1}, want: orgencryption.CoverageStatusMoving},
		{name: "unattributed values", clearedAt: cleared(), counts: orgencryption.CopyCounts{Unattributed: 1}, want: orgencryption.CoverageStatusMoving},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ti := newTransitionInstance(t)
			ti.provision(t)
			ti.recordTransition(t, orgencryption.UseCaseSlackWorkspaceTokens, orgencryption.TransitionStateOrgKMS, tc.clearedAt)

			_, byUseCase := ti.coverage(t, storesFor(tc.counts, orgencryption.UseCaseSlackWorkspaceTokens)...)
			require.Equal(t, tc.want, byUseCase[orgencryption.UseCaseSlackWorkspaceTokens])
		})
	}
}

func TestCoverage_ClearedUseCaseWithoutStoresIsNotProtected(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	ti.provision(t)
	ti.recordTransition(t, orgencryption.UseCaseSlackWorkspaceTokens, orgencryption.TransitionStateOrgKMS, cleared())

	_, byUseCase := ti.coverage(t)
	require.Equal(t, orgencryption.CoverageStatusNotAvailable, byUseCase[orgencryption.UseCaseSlackWorkspaceTokens], "without stores the copies cannot be counted or moved")
}

func TestCoverage_AlwaysOrgKMSUseCasesAreNeverProtected(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	ti.provision(t)
	// Even a recorded clear does not make it protected: nothing counts its
	// platform-key copies, so a stray timestamp must not be trusted.
	useCases := []orgencryption.UseCase{
		orgencryption.UseCaseAIIntegrationKeys,
		orgencryption.UseCaseOAuthClientSecrets,
		orgencryption.UseCaseOAuthSessionTokens,
		orgencryption.UseCaseTailscaleOAuthClients,
	}
	for _, useCase := range useCases {
		ti.recordTransition(t, useCase, orgencryption.TransitionStateOrgKMS, cleared())
	}

	_, byUseCase := ti.coverage(t)
	for _, useCase := range useCases {
		require.Equal(t, orgencryption.CoverageStatusNewValuesOnly, byUseCase[useCase], "use case %q", useCase)
	}
}
