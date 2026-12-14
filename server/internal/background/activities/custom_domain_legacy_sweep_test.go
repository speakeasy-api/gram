package activities_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// legacyFinderProvisioner records the candidates it is asked about and
// reports the configured IDs as still having legacy resources.
type legacyFinderProvisioner struct {
	*k8s.StubProvisioner
	owners     map[uuid.UUID]bool
	candidates []k8s.LegacyBindingCandidate
}

func (p *legacyFinderProvisioner) FindLegacyResourceOwners(_ context.Context, bindings []k8s.LegacyBindingCandidate) ([]uuid.UUID, error) {
	p.candidates = append(p.candidates, bindings...)
	var owners []uuid.UUID
	for _, binding := range bindings {
		if p.owners[binding.CustomDomainID] {
			owners = append(owners, binding.CustomDomainID)
		}
	}
	return owners, nil
}

func seedLegacySweepDomain(t *testing.T, repo *customdomainsRepo.Queries, orgID, domain string, verified bool) customdomainsRepo.CustomDomain {
	t.Helper()
	ctx := t.Context()
	row, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		IngressName:     pgtype.Text{},
		CertSecretName:  pgtype.Text{},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	if verified {
		_, err = repo.SetCustomDomainVerified(ctx, row.ID)
		require.NoError(t, err)
	}
	return row
}

func TestSweepLegacyResources_DispatchesOnlyVerifiedDomainsWithLegacyIngresses(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_sweep_dispatch_test")
	require.NoError(t, err)

	orgIDs := []string{"org-legacy-sweep-a", "org-legacy-sweep-b", "org-legacy-sweep-c", "org-legacy-sweep-d"}
	for _, orgID := range orgIDs {
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}
	repo := customdomainsRepo.New(conn)
	withLegacy := seedLegacySweepDomain(t, repo, orgIDs[0], "with-legacy.example.com", true)
	withoutLegacy := seedLegacySweepDomain(t, repo, orgIDs[1], "without-legacy.example.com", true)
	pending := seedLegacySweepDomain(t, repo, orgIDs[2], "pending-legacy.example.com", false)
	deleted := seedLegacySweepDomain(t, repo, orgIDs[3], "deleted-legacy.example.com", true)
	require.NoError(t, repo.DeleteCustomDomain(ctx, orgIDs[3]))

	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners: map[uuid.UUID]bool{
			withLegacy.ID: true,
			pending.ID:    true,
			deleted.ID:    true,
		},
		candidates: nil,
	}
	var dispatched []uuid.UUID
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, id uuid.UUID) error {
			dispatched = append(dispatched, id)
			return nil
		}),
	)

	result, err := reconciler.SweepLegacyResources(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, result.Dispatched)
	require.Equal(t, []uuid.UUID{withLegacy.ID}, dispatched)

	// Only live verified rows are candidates; pending claims and tombstones are
	// never reconciled by the sweep.
	candidateIDs := make([]uuid.UUID, 0, len(provisioner.candidates))
	for _, candidate := range provisioner.candidates {
		candidateIDs = append(candidateIDs, candidate.CustomDomainID)
	}
	require.ElementsMatch(t, []uuid.UUID{withLegacy.ID, withoutLegacy.ID}, candidateIDs)
	require.Empty(t, provisioner.Calls(), "the sweep never applies or deletes resources itself")
}

func TestSweepLegacyResources_DispatchFailureContinuesAndReturnsError(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_sweep_dispatch_error_test")
	require.NoError(t, err)

	orgIDs := []string{"org-legacy-sweep-err-a", "org-legacy-sweep-err-b"}
	for _, orgID := range orgIDs {
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}
	repo := customdomainsRepo.New(conn)
	first := seedLegacySweepDomain(t, repo, orgIDs[0], "err-first.example.com", true)
	second := seedLegacySweepDomain(t, repo, orgIDs[1], "err-second.example.com", true)

	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners:          map[uuid.UUID]bool{first.ID: true, second.ID: true},
		candidates:      nil,
	}
	dispatchErr := errors.New("temporal unavailable")
	var attempted []uuid.UUID
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, id uuid.UUID) error {
			attempted = append(attempted, id)
			if id == first.ID {
				return dispatchErr
			}
			return nil
		}),
	)

	result, err := reconciler.SweepLegacyResources(ctx)
	require.ErrorIs(t, err, dispatchErr)
	require.Equal(t, 1, result.Dispatched)
	require.ElementsMatch(t, []uuid.UUID{first.ID, second.ID}, attempted)
}

func TestSweepLegacyResources_NoDispatcherIsNoop(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners:          nil,
		candidates:      nil,
	}
	reconciler := activities.NewCustomDomainIngress(logger, nil, &stubProvisionerFactory{provisioner: provisioner})
	result, err := reconciler.SweepLegacyResources(t.Context())
	require.NoError(t, err)
	require.Zero(t, result.Dispatched)
	require.Empty(t, provisioner.candidates)
}

func TestSweepLegacyResources_StopsWhenContextEnds(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_sweep_cancel_test")
	require.NoError(t, err)
	orgIDs := []string{"org-legacy-sweep-cancel-a", "org-legacy-sweep-cancel-b"}
	for _, orgID := range orgIDs {
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}
	repo := customdomainsRepo.New(conn)
	first := seedLegacySweepDomain(t, repo, orgIDs[0], "cancel-first.example.com", true)
	second := seedLegacySweepDomain(t, repo, orgIDs[1], "cancel-second.example.com", true)

	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners:          map[uuid.UUID]bool{first.ID: true, second.ID: true},
		candidates:      nil,
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var dispatched []uuid.UUID
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, id uuid.UUID) error {
			dispatched = append(dispatched, id)
			cancel()
			return nil
		}),
	)

	result, err := reconciler.SweepLegacyResources(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, result.Dispatched)
	require.Len(t, dispatched, 1)
}

func TestSweepLegacyResources_PassesTombstonedPredecessorsOfTheHostname(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_sweep_predecessor_test")
	require.NoError(t, err)
	const domain = "handoff-legacy.example.com"
	orgIDs := []string{"org-legacy-sweep-old", "org-legacy-sweep-new", "org-legacy-sweep-other"}
	for _, orgID := range orgIDs {
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}
	repo := customdomainsRepo.New(conn)
	predecessor := seedLegacySweepDomain(t, repo, orgIDs[0], domain, true)
	require.NoError(t, repo.DeleteCustomDomain(ctx, orgIDs[0]))
	replacement := seedLegacySweepDomain(t, repo, orgIDs[1], domain, true)
	other := seedLegacySweepDomain(t, repo, orgIDs[2], "unrelated-legacy.example.com", true)

	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners:          nil,
		candidates:      nil,
	}
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner},
		activities.WithReconcileDispatcher(func(context.Context, uuid.UUID) error { return nil }),
	)
	_, err = reconciler.SweepLegacyResources(ctx)
	require.NoError(t, err)

	byID := map[uuid.UUID]k8s.LegacyBindingCandidate{}
	for _, candidate := range provisioner.candidates {
		byID[candidate.CustomDomainID] = candidate
	}
	require.Len(t, byID, 2)
	require.Equal(t, []uuid.UUID{predecessor.ID}, byID[replacement.ID].PredecessorIDs)
	require.Empty(t, byID[other.ID].PredecessorIDs)
}

func TestSweepLegacyResources_RetryResumesFromCheckpoint(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_sweep_checkpoint_test")
	require.NoError(t, err)
	repo := customdomainsRepo.New(conn)
	var ids []uuid.UUID
	for _, name := range []string{"a", "b", "c", "d"} {
		orgID := "org-legacy-sweep-checkpoint-" + name
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
		ids = append(ids, seedLegacySweepDomain(t, repo, orgID, "checkpoint-"+name+".example.com", true).ID)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })

	owners := map[uuid.UUID]bool{}
	for _, id := range ids {
		owners[id] = true
	}
	provisioner := &legacyFinderProvisioner{
		StubProvisioner: k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		owners:          owners,
		candidates:      nil,
	}
	var dispatched []uuid.UUID
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner},
		activities.WithSweepReconcileDispatcher(func(_ context.Context, id uuid.UUID) error {
			dispatched = append(dispatched, id)
			return nil
		}),
	)

	// A previous attempt scanned through the third domain and failed to
	// dispatch the first one.
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(reconciler.SweepLegacyResources)
	env.SetHeartbeatDetails(struct {
		Cursor uuid.UUID
		Failed []uuid.UUID
	}{Cursor: ids[2], Failed: []uuid.UUID{ids[0]}})
	_, err = env.ExecuteActivity(reconciler.SweepLegacyResources)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{ids[0], ids[3]}, dispatched)
}
