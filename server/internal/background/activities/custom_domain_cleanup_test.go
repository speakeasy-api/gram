package activities_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func seedCleanupOrgs(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgIDs ...string) {
	t.Helper()
	for _, orgID := range orgIDs {
		_, err := orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}
}

func routeConfig(t *testing.T, ctx context.Context, repo *customdomainsRepo.Queries, row customdomainsRepo.CustomDomain) customdomainsRepo.GetCustomDomainRouteConfigRow {
	t.Helper()
	got, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             row.ID,
		OrganizationID: row.OrganizationID,
	})
	require.NoError(t, err)
	return got
}

func TestVerifyCustomDomain_LegacyArgsWithoutIDStopForDeletedClaim(t *testing.T) {
	t.Parallel()

	const orgID = "org-legacy-deleted"
	const domain = "legacy-deleted.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	createDomainRow(t, ctx, ti, orgID, domain)
	require.NoError(t, ti.repo.DeleteCustomDomain(ctx, orgID))

	_, err := newActivity(t, ti).Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, activities.ErrTypeCustomDomainInvalid, appErr.Type())
	require.True(t, appErr.NonRetryable())

	_, err = ti.repo.GetCustomDomainByOrganization(ctx, orgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a deleted claim must not be recreated")
}

func TestVerifyCustomDomain_LegacyArgsWithoutIDIgnoreOtherOrganizationsDeletedClaims(t *testing.T) {
	t.Parallel()

	const orgID = "org-legacy-other-deleted"
	const otherOrgID = "org-legacy-other-deleted-b"
	const domain = "legacy-other-deleted.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	seedCleanupOrgs(t, ctx, ti.conn, otherOrgID)
	createDomainRow(t, ctx, ti, otherOrgID, domain)
	require.NoError(t, ti.repo.DeleteCustomDomain(ctx, otherOrgID))

	result, err := newActivity(t, ti).Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_RemovesProvisionedCompetingClaimBeforeWinnerApplies(t *testing.T) {
	t.Parallel()

	const (
		loserOrg  = "org-provisioned-loser"
		winnerOrg = "org-provisioned-winner"
		domain    = "provisioned-contest.example.com"
		// Names stored by a pending claim provisioned before verification
		// gated Kubernetes writes.
		loserIngress = "provisioned-contest-example-com"
		loserSecret  = "provisioned-contest-example-com-tls"
	)
	ctx, ti := newTestInstance(t, winnerOrg, domain)
	dropLiveHostnameIndexForTest(t, ctx, ti.conn)
	seedCleanupOrgs(t, ctx, ti.conn, loserOrg)

	loser, err := ti.repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  loserOrg,
		Domain:          domain,
		IngressName:     pgtype.Text{String: loserIngress, Valid: true},
		CertSecretName:  pgtype.Text{String: loserSecret, Valid: true},
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	winner := createDomainRow(t, ctx, ti, winnerOrg, domain)

	result, err := newActivity(t, ti).Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           winnerOrg,
		Domain:          domain,
		CustomDomainID:  winner.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "winner"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)

	// The losing claim is deleted and its tombstone keeps the stored names.
	tombstone := routeConfig(t, ctx, ti.repo, loser)
	require.True(t, tombstone.Deleted)
	require.Equal(t, loserIngress, tombstone.IngressName.String)
	require.Equal(t, loserSecret, tombstone.CertSecretName.String)

	logger := testenv.NewLogger(t)
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, ti.conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: winner.ID}))

	calls := stub.Calls()
	require.GreaterOrEqual(t, len(calls), 2)
	require.Equal(t, "Delete", calls[0].Method, "the losing claim's binding is removed before the winner applies")
	require.Equal(t, loser.ID, calls[0].CustomDomainID)
	require.Equal(t, loserIngress, calls[0].ResourceName)
	require.Equal(t, loserSecret, calls[0].SecretName)
	require.Equal(t, "Apply", calls[1].Method)
	require.Equal(t, winner.ID, calls[1].CustomDomainID)

	cleaned := routeConfig(t, ctx, ti.repo, loser)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_WithdrawnHandoffRecipientRemovesPredecessorBinding(t *testing.T) {
	t.Parallel()

	const (
		oldOrgID = "org-withdrawn-handoff-old"
		newOrgID = "org-withdrawn-handoff-new"
		domain   = "withdrawn-handoff.example.com"
	)
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "withdrawn_handoff_test")
	require.NoError(t, err)
	seedCleanupOrgs(t, ctx, conn, oldOrgID, newOrgID)

	sharedName, sharedSecret, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	repo := customdomainsRepo.New(conn)
	predecessor, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: sharedName, Valid: true},
		CertSecretName:  pgtype.Text{String: sharedSecret, Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, predecessor.ID)
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))

	recipient, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, recipient.ID)
	require.NoError(t, err)

	var dispatched []uuid.UUID
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(
		logger,
		conn,
		&stubProvisionerFactory{provisioner: stub},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, customDomainID uuid.UUID) error {
			dispatched = append(dispatched, customDomainID)
			return nil
		}),
	)

	// The predecessor hands the hostname to the recipient and keeps its names.
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: predecessor.ID}))
	require.Equal(t, []uuid.UUID{recipient.ID}, dispatched)
	require.True(t, routeConfig(t, ctx, repo, predecessor).IngressName.Valid)

	// The recipient is deleted before its Apply rewrote the resources.
	require.NoError(t, repo.DeleteCustomDomain(ctx, newOrgID))
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: recipient.ID}))

	calls := stub.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, predecessor.ID, calls[0].CustomDomainID, "the predecessor's binding is removed under its own ID")
	require.Equal(t, sharedName, calls[0].ResourceName)
	require.Equal(t, "DeleteUnrecordedBinding", calls[1].Method)
	require.Equal(t, recipient.ID, calls[1].CustomDomainID)

	cleaned := routeConfig(t, ctx, repo, predecessor)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_UnrecordedTombstoneDefersToLiveVerifiedOwner(t *testing.T) {
	t.Parallel()

	const (
		deletedOrgID = "org-unrecorded-deleted"
		ownerOrgID   = "org-unrecorded-owner"
		domain       = "unrecorded-live-owner.example.com"
	)
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "unrecorded_live_owner_test")
	require.NoError(t, err)
	seedCleanupOrgs(t, ctx, conn, deletedOrgID, ownerOrgID)

	repo := customdomainsRepo.New(conn)
	deleted, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  deletedOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, deletedOrgID))

	owner, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  ownerOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, owner.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	var dispatched []uuid.UUID
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, customDomainID uuid.UUID) error {
			dispatched = append(dispatched, customDomainID)
			return nil
		}),
	)
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: deleted.ID}))
	require.Empty(t, stub.Calls(), "nothing is deleted while a live verified claim binds the derived names")
	require.Equal(t, []uuid.UUID{owner.ID}, dispatched)

	// The owner's Apply takes over the derived names and clears the deleted
	// row's pending obligation.
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: owner.ID}))
	require.False(t, routeConfig(t, ctx, repo, deleted).IngressName.Valid)
	for _, call := range stub.Calls() {
		require.NotEqual(t, deleted.ID, call.CustomDomainID, "the deleted row's cleanup never runs against the live owner's names")
	}
}

// missingPrimaryProvisioner fails every Apply the way IngressProvisioner does
// when the primary ingress disappears before an auxiliary write.
type missingPrimaryProvisioner struct {
	k8s.StubProvisioner
	onApply func()
}

func (p *missingPrimaryProvisioner) Apply(context.Context, k8s.RouteConfig) (k8s.SetupResult, error) {
	if p.onApply != nil {
		p.onApply()
	}
	return k8s.SetupResult{}, fmt.Errorf("write root ingress: %w", k8s.ErrPrimaryIngressMissing)
}

func TestReconcileCustomDomain_MissingPrimaryDuringApplyKeepsStoredNames(t *testing.T) {
	t.Parallel()

	const (
		orgID       = "org-missing-primary"
		domain      = "missing-primary.example.com"
		ingressName = "missing-primary-resource"
		secretName  = "missing-primary-secret"
	)
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "missing_primary_test")
	require.NoError(t, err)
	seedCleanupOrgs(t, ctx, conn, orgID)

	repo := customdomainsRepo.New(conn)
	row, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: ingressName, Valid: true},
		CertSecretName:  pgtype.Text{String: secretName, Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, row.ID)
	require.NoError(t, err)

	// The claim is deleted while its Apply runs, so the failed Apply belongs to
	// a claim that no longer owns the hostname.
	provisioner := &missingPrimaryProvisioner{
		StubProvisioner: *k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger),
		onApply: func() {
			require.NoError(t, repo.DeleteCustomDomain(ctx, orgID))
		},
	}
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner}, activities.WithSetupSleep(0))
	err = reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: row.ID})
	require.ErrorIs(t, err, k8s.ErrPrimaryIngressMissing)

	got := routeConfig(t, ctx, repo, row)
	require.True(t, got.Deleted)
	require.Equal(t, ingressName, got.IngressName.String, "the cleanup checkpoint is kept for the retry")
	require.Equal(t, secretName, got.CertSecretName.String)
	require.Empty(t, provisioner.Calls(), "no delete runs until the retry")
}

func TestReconcileCustomDomain_UnrecordedHandoffKeepsObligationWhenRecipientIsWithdrawn(t *testing.T) {
	t.Parallel()

	const (
		oldOrgID = "org-unrecorded-handoff-old"
		newOrgID = "org-unrecorded-handoff-new"
		domain   = "unrecorded-handoff.example.com"
	)
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "unrecorded_handoff_test")
	require.NoError(t, err)
	seedCleanupOrgs(t, ctx, conn, oldOrgID, newOrgID)

	repo := customdomainsRepo.New(conn)
	predecessor, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))

	recipient, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, recipient.ID)
	require.NoError(t, err)

	var dispatched []uuid.UUID
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub},
		activities.WithReconcileDispatcher(func(_ context.Context, customDomainID uuid.UUID) error {
			dispatched = append(dispatched, customDomainID)
			return nil
		}),
	)

	// The unrecorded tombstone defers to the verified recipient and records
	// the derived names as its pending cleanup obligation.
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: predecessor.ID}))
	require.Empty(t, stub.Calls())
	require.Equal(t, []uuid.UUID{recipient.ID}, dispatched)
	derivedName, derivedSecret, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	recorded := routeConfig(t, ctx, repo, predecessor)
	require.Equal(t, derivedName, recorded.IngressName.String)
	require.Equal(t, derivedSecret, recorded.CertSecretName.String)

	// The recipient is deleted before it applied; its cleanup removes the
	// predecessor's binding under the predecessor's ID.
	require.NoError(t, repo.DeleteCustomDomain(ctx, newOrgID))
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: recipient.ID}))
	calls := stub.Calls()
	require.NotEmpty(t, calls)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, predecessor.ID, calls[0].CustomDomainID)
	require.Equal(t, derivedName, calls[0].ResourceName)
	require.False(t, routeConfig(t, ctx, repo, predecessor).IngressName.Valid)
}

func TestReconcileCustomDomain_TombstoneCleanupSkipsLegacySweepWhenLiveOwnerUsesLegacyBinding(t *testing.T) {
	t.Parallel()

	const (
		deletedOrgID = "org-legacy-live-deleted"
		ownerOrgID   = "org-legacy-live-owner"
		domain       = "legacy-live-owner.example.com"
	)
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "legacy_live_owner_test")
	require.NoError(t, err)
	seedCleanupOrgs(t, ctx, conn, deletedOrgID, ownerOrgID)

	derivedName, derivedSecret, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	repo := customdomainsRepo.New(conn)
	deleted, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  deletedOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: derivedName, Valid: true},
		CertSecretName:  pgtype.Text{String: derivedSecret, Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, deletedOrgID))

	// The live owner still binds its unhashed legacy name.
	owner, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  ownerOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: "legacy-live-owner-example-com", Valid: true},
		CertSecretName:  pgtype.Text{String: "legacy-live-owner-example-com-tls", Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, owner.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub})

	// The tombstone's derived ingresses carrying its ID are removed without
	// the legacy-name sweep that could reach the owner's legacy ingress.
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: deleted.ID}))
	calls := stub.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "DeleteUnrecordedBinding", calls[0].Method)
	require.Equal(t, deleted.ID, calls[0].CustomDomainID)
	require.False(t, routeConfig(t, ctx, repo, deleted).IngressName.Valid)
}
