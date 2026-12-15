package activities_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// stubProvisionerFactory wraps a single provisioner for injection in tests.
type stubProvisionerFactory struct {
	provisioner k8s.CustomDomainProvisioner
}

func (f *stubProvisionerFactory) Provisioner(_ k8s.ProvisionerKind) k8s.CustomDomainProvisioner {
	return f.provisioner
}

type blockingProvisioner struct {
	applyStarted chan struct{}
	releaseApply chan struct{}
	calls        []k8s.StubCall
}

func newBlockingProvisioner() *blockingProvisioner {
	return &blockingProvisioner{
		applyStarted: make(chan struct{}, 1),
		releaseApply: make(chan struct{}),
		calls:        nil,
	}
}

func (p *blockingProvisioner) Kind() k8s.ProvisionerKind {
	return k8s.ProvisionerKindIngress
}

func (p *blockingProvisioner) Apply(ctx context.Context, config k8s.RouteConfig) (k8s.SetupResult, error) {
	p.calls = append(p.calls, k8s.StubCall{
		Method:         "Apply",
		CustomDomainID: config.CustomDomainID,
		Domain:         config.Domain,
		ResourceName:   config.ResourceName,
		SecretName:     config.SecretName,
		IPAllowlist:    config.IPAllowlist,
		RootTarget:     config.RootTarget,
	})
	select {
	case p.applyStarted <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return k8s.SetupResult{}, fmt.Errorf("wait for apply release: %w", ctx.Err())
	case <-p.releaseApply:
		resourceName, secretName, err := k8s.ResourceNamesForBinding(config.Domain, config.ResourceName)
		if err != nil {
			return k8s.SetupResult{}, fmt.Errorf("derive resource names: %w", err)
		}
		return k8s.SetupResult{ResourceName: resourceName, SecretName: secretName}, nil
	}
}

func (p *blockingProvisioner) Get(_ context.Context, resourceName string) error {
	p.calls = append(p.calls, k8s.StubCall{Method: "Get", ResourceName: resourceName})
	return nil
}

func (p *blockingProvisioner) Delete(_ context.Context, resourceName, secretName string, owner k8s.ResourceOwner) error {
	p.calls = append(p.calls, k8s.StubCall{
		Method:         "Delete",
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		ResourceName:   resourceName,
		SecretName:     secretName,
	})
	return nil
}

func (p *blockingProvisioner) DeleteUnrecordedBinding(_ context.Context, owner k8s.ResourceOwner) error {
	p.calls = append(p.calls, k8s.StubCall{
		Method:         "DeleteUnrecordedBinding",
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
	})
	return nil
}

func (p *blockingProvisioner) Calls() []k8s.StubCall {
	return p.calls
}

// --- Delete path (no DB required) ---

func TestCustomDomainIngress_Delete_EmptyResourceName_Errors(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, nil, &stubProvisionerFactory{provisioner: stub})

	err := act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:        "org-1",
		Domain:       "test.example.com",
		Action:       activities.CustomDomainIngressActionDelete,
		IngressName:  "",
		ResourceName: "",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "resource name is empty")
}

func TestCustomDomainIngress_Delete_ResourceNameTakesPriority(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, nil, &stubProvisionerFactory{provisioner: stub})

	err := act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:        "org-1",
		Domain:       "test.example.com",
		Action:       activities.CustomDomainIngressActionDelete,
		IngressName:  "old-ingress",
		ResourceName: "preferred-resource",
	})
	require.NoError(t, err)

	calls := stub.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, "preferred-resource", calls[0].ResourceName)
}

func TestCustomDomainIngress_Delete_IngressNameFallback(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, nil, &stubProvisionerFactory{provisioner: stub})

	err := act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:       "org-1",
		Domain:      "test.example.com",
		Action:      activities.CustomDomainIngressActionDelete,
		IngressName: "legacy-ingress",
	})
	require.NoError(t, err)

	calls := stub.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, "legacy-ingress", calls[0].ResourceName)
}

// --- Setup path (requires provisioner_kind DB column from migration PR) ---

func TestCustomDomainIngress_Setup_Ingress_UpdatesDB(t *testing.T) {
	t.Parallel()

	const orgID = "org-ingress-setup"
	const domain = "ingress-setup.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "ingress_setup_test")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	setupRow, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	// Reconcile only activates verified rows; setup runs after the TXT proof.
	_, err = customdomainsRepo.New(conn).SetCustomDomainVerified(ctx, setupRow.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	err = act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:           orgID,
		Domain:          domain,
		Action:          activities.CustomDomainIngressActionSetup,
		ProvisionerKind: k8s.ProvisionerKindIngress,
	})
	require.NoError(t, err)

	// Apply → Get, in that order
	calls := stub.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, domain, calls[0].Domain)
	require.Equal(t, "Get", calls[1].Method)

	row, err := customdomainsRepo.New(conn).GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.True(t, row.Activated)
	require.True(t, row.Verified)
	require.Equal(t, "ingress", row.ProvisionerKind)
	require.True(t, row.IngressName.Valid, "IngressName must be set after setup")
}

func TestCustomDomainIngress_Reapply_AppliesAllowlist(t *testing.T) {
	t.Parallel()

	const orgID = "org-reapply"
	const domain = "reapply.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "reapply_test")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	created, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{"1.2.3.4", "10.0.0.0/8"},
	})
	require.NoError(t, err)
	_, err = customdomainsRepo.New(conn).UpdateCustomDomain(ctx, customdomainsRepo.UpdateCustomDomainParams{
		ID:              created.ID,
		Verified:        true,
		Activated:       true,
		IngressName:     pgtype.Text{String: "reapply-example-com", Valid: true},
		CertSecretName:  pgtype.Text{String: "reapply-example-com-tls", Valid: true},
		ProvisionerKind: "ingress",
	})
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	err = act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:           orgID,
		Domain:          domain,
		Action:          activities.CustomDomainIngressActionReapply,
		ProvisionerKind: k8s.ProvisionerKindIngress,
		IPAllowlist:     []string{"1.2.3.4", "10.0.0.0/8"},
	})
	require.NoError(t, err)

	// Reapply runs a single idempotent Apply with desired state from the DB —
	// no convergence Get and no activation write for an already-active domain.
	calls := stub.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, created.ID, calls[0].CustomDomainID)
	require.Equal(t, domain, calls[0].Domain)
	require.Equal(t, "reapply-example-com", calls[0].ResourceName)
	require.Equal(t, "reapply-example-com-tls", calls[0].SecretName)
	require.Equal(t, []string{"1.2.3.4", "10.0.0.0/8"}, calls[0].IPAllowlist)
}

func TestCustomDomainIngress_Setup_KindResolution_DefaultsToIngress(t *testing.T) {
	t.Parallel()

	const orgID = "org-default-kind"
	const domain = "default-kind.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "default_kind_test")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	created, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = customdomainsRepo.New(conn).SetCustomDomainVerified(ctx, created.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	// No default provisioner set and no kind in args — must resolve to ingress.
	act := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	err = act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:  orgID,
		Domain: domain,
		Action: activities.CustomDomainIngressActionSetup,
	})
	require.NoError(t, err)

	row, err := customdomainsRepo.New(conn).GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.Equal(t, "ingress", row.ProvisionerKind)
}

func TestCustomDomainIngress_Setup_WrongOrg_Errors(t *testing.T) {
	t.Parallel()

	const ownerOrg = "org-owner-ingress"
	const domain = "owner-ingress.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "wrong_org_ingress_test")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          ownerOrg,
		Name:        ownerOrg,
		Slug:        ownerOrg,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	created, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  ownerOrg,
		Domain:          domain,
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = customdomainsRepo.New(conn).SetCustomDomainVerified(ctx, created.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	act := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	err = act.Do(ctx, activities.CustomDomainIngressArgs{
		OrgID:  "org-intruder",
		Domain: domain,
		Action: activities.CustomDomainIngressActionSetup,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "custom domain does not belong to organization")
}

func TestReconcileCustomDomain_DeleteDuringApplyRemovesAppliedResource(t *testing.T) {
	t.Parallel()

	const orgID = "org-delete-during-apply"
	const domain = "delete-during-apply.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "delete_during_apply_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	// Reconcile only walks the convergence path for verified rows.
	_, err = customdomainsRepo.New(conn).SetCustomDomainVerified(ctx, customDomain.ID)
	require.NoError(t, err)

	provisioner := newBlockingProvisioner()
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner})
	reconcileResult := make(chan error, 1)
	go func() {
		reconcileResult <- reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID})
	}()

	select {
	case <-provisioner.applyStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Apply did not start")
	}
	require.NoError(t, customdomainsRepo.New(conn).DeleteCustomDomain(ctx, orgID))
	close(provisioner.releaseApply)
	require.NoError(t, <-reconcileResult)

	calls := provisioner.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, "Delete", calls[1].Method)
	expectedName, expectedSecret, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	require.Equal(t, expectedName, calls[1].ResourceName)
	require.Equal(t, expectedSecret, calls[1].SecretName)

	deleted, err := customdomainsRepo.New(conn).GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             customDomain.ID,
		OrganizationID: customDomain.OrganizationID,
	})
	require.NoError(t, err)
	require.True(t, deleted.Deleted)
	require.False(t, deleted.IngressName.Valid)
	require.False(t, deleted.CertSecretName.Valid)
}

func TestReconcileCustomDomain_DeleteDuringConvergenceConvergesToDeleted(t *testing.T) {
	t.Parallel()

	const orgID = "org-delete-during-convergence"
	const domain = "delete-during-convergence.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "delete_during_convergence_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	// Reconcile only walks the convergence path for verified rows.
	_, err = customdomainsRepo.New(conn).SetCustomDomainVerified(ctx, customDomain.ID)
	require.NoError(t, err)

	provisioner := newBlockingProvisioner()
	reconciler := activities.NewCustomDomainIngress(
		logger,
		conn,
		&stubProvisionerFactory{provisioner: provisioner},
		activities.WithSetupSleep(time.Second),
	)
	reconcileResult := make(chan error, 1)
	go func() {
		reconcileResult <- reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID})
	}()
	select {
	case <-provisioner.applyStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Apply did not start")
	}
	close(provisioner.releaseApply)
	require.Eventually(t, func() bool {
		route, routeErr := customdomainsRepo.New(conn).GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
			ID:             customDomain.ID,
			OrganizationID: customDomain.OrganizationID,
		})
		return routeErr == nil && route.IngressName.Valid
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, customdomainsRepo.New(conn).DeleteCustomDomain(ctx, orgID))
	require.NoError(t, <-reconcileResult)
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID}))

	calls := provisioner.Calls()
	require.Len(t, calls, 3)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, "Get", calls[1].Method)
	require.Equal(t, "Delete", calls[2].Method)
	expectedName, _, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	require.Equal(t, expectedName, calls[2].ResourceName)

	_, err = customdomainsRepo.New(conn).GetCustomDomainByID(ctx, customDomain.ID)
	require.Error(t, err)
	deleted, err := customdomainsRepo.New(conn).GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             customDomain.ID,
		OrganizationID: customDomain.OrganizationID,
	})
	require.NoError(t, err)
	require.False(t, deleted.IngressName.Valid)
	require.False(t, deleted.CertSecretName.Valid)
}

func TestReconcileCustomDomain_DeletedWithoutResourcesRemovesOnlyOwnUnrecordedBinding(t *testing.T) {
	t.Parallel()

	const orgID = "org-delete-unactivated"
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "delete_unactivated_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          "delete-unactivated.example.com",
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.NoError(t, customdomainsRepo.New(conn).DeleteCustomDomain(ctx, orgID))

	provisioner := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner})
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID}))
	calls := provisioner.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "DeleteUnrecordedBinding", calls[0].Method)
	require.Equal(t, customDomain.ID, calls[0].CustomDomainID)
	require.Equal(t, "delete-unactivated.example.com", calls[0].Domain)
}

func TestReconcileCustomDomain_DeletedRetriesDeleteIdempotently(t *testing.T) {
	t.Parallel()

	const orgID = "org-delete-retry"
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "delete_retry_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          "delete-retry.example.com",
		IngressName:     pgtype.Text{String: "retry-resource", Valid: true},
		CertSecretName:  pgtype.Text{String: "retry-secret", Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.NoError(t, customdomainsRepo.New(conn).DeleteCustomDomain(ctx, orgID))

	provisioner := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner})
	for range 2 {
		require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID}))
	}
	// The first pass removes the stored binding and clears the names; the
	// retry finds no names and only probes for ingresses carrying this ID.
	calls := provisioner.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, "retry-resource", calls[0].ResourceName)
	require.Equal(t, "retry-secret", calls[0].SecretName)
	require.Equal(t, "DeleteUnrecordedBinding", calls[1].Method)
	require.Equal(t, customDomain.ID, calls[1].CustomDomainID)

	deleted, err := customdomainsRepo.New(conn).GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             customDomain.ID,
		OrganizationID: customDomain.OrganizationID,
	})
	require.NoError(t, err)
	require.False(t, deleted.IngressName.Valid)
	require.False(t, deleted.CertSecretName.Valid)
}

func TestReconcileCustomDomain_NotFoundNoops(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "reconcile_not_found_test")
	require.NoError(t, err)
	provisioner := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner})
	require.NoError(t, reconciler.ReconcileCustomDomain(t.Context(), activities.ReconcileCustomDomainArgs{CustomDomainID: uuid.New()}))
	require.Empty(t, provisioner.Calls())
}

func TestReconcileCustomDomain_UnverifiedDomainSkipsProvisioningAndActivation(t *testing.T) {
	t.Parallel()

	const orgID = "org-pending-no-apply"
	const domain = "pending-no-apply.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "pending_no_apply_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		IngressName:     pgtype.Text{},
		CertSecretName:  pgtype.Text{},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	// An unverified pending claim must not provision Kubernetes resources or
	// activate until DNS TXT ownership verification succeeds.
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID}))
	require.Empty(t, stub.Calls())

	row, err := customdomainsRepo.New(conn).GetCustomDomainByID(ctx, customDomain.ID)
	require.NoError(t, err)
	require.False(t, row.Verified, "reconciliation must never set verified")
	require.False(t, row.Activated, "an unverified domain must not activate")
	require.False(t, row.IngressName.Valid, "an unverified domain must not persist ingress names")
	require.False(t, row.CertSecretName.Valid, "an unverified domain must not persist secret names")
}

func TestReconcileCustomDomain_DeletedTombstoneSkipsCleanupWhenReplacementOwnsHostname(t *testing.T) {
	t.Parallel()

	const oldOrgID = "org-tombstone-old"
	const newOrgID = "org-tombstone-replacement"
	const domain = "reused-hostname.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "tombstone_hostname_reuse_test")
	require.NoError(t, err)
	for _, orgID := range []string{oldOrgID, newOrgID} {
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
	oldRow, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: "reused-hostname-example-com", Valid: true},
		CertSecretName:  pgtype.Text{String: "reused-hostname-example-com-tls", Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, oldRow.ID)
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))

	replacement, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: "reused-hostname-example-com", Valid: true},
		CertSecretName:  pgtype.Text{String: "reused-hostname-example-com-tls", Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{"10.0.0.0/8"},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, replacement.ID)
	require.NoError(t, err)

	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: stub}, activities.WithSetupSleep(0))

	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID}))
	require.Empty(t, stub.Calls(), "delayed cleanup must not delete resources owned by a live replacement")

	cleaned, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.True(t, cleaned.Deleted)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_DeleteDuringApplyRestoresVerifiedReplacementWithoutDeleting(t *testing.T) {
	t.Parallel()

	const oldOrgID = "org-apply-race-old"
	const newOrgID = "org-apply-race-new"
	const domain = "apply-race-reuse.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "delete_during_apply_reuse_test")
	require.NoError(t, err)
	for _, orgID := range []string{oldOrgID, newOrgID} {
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
	oldRow, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{"1.1.1.1"},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, oldRow.ID)
	require.NoError(t, err)

	provisioner := newBlockingProvisioner()
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner})
	reconcileResult := make(chan error, 1)
	go func() {
		reconcileResult <- reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID})
	}()

	select {
	case <-provisioner.applyStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Apply did not start")
	}

	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))
	replacement, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{"2.2.2.2"},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, replacement.ID)
	require.NoError(t, err)

	close(provisioner.releaseApply)
	require.NoError(t, <-reconcileResult)

	calls := provisioner.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, oldRow.ID, calls[0].CustomDomainID)
	require.Equal(t, "Apply", calls[1].Method)
	require.Equal(t, replacement.ID, calls[1].CustomDomainID)
	require.Equal(t, []string{"2.2.2.2"}, calls[1].IPAllowlist)

	cleaned, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.True(t, cleaned.Deleted)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_HostnameHandoffKeepsTombstoneNamesUntilReplacementApplies(t *testing.T) {
	t.Parallel()

	const oldOrgID = "org-handoff-retry-old"
	const newOrgID = "org-handoff-retry-new"
	const domain = "handoff-retry.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "handoff_retry_dispatch_test")
	require.NoError(t, err)
	for _, orgID := range []string{oldOrgID, newOrgID} {
		_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        orgID,
			Slug:        orgID,
			WorkosID:    pgtype.Text{},
			Whitelisted: pgtype.Bool{},
		})
		require.NoError(t, err)
	}

	// The tombstone holds the hostname-derived names the replacement binds.
	sharedName, sharedSecret, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	repo := customdomainsRepo.New(conn)
	oldRow, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: sharedName, Valid: true},
		CertSecretName:  pgtype.Text{String: sharedSecret, Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, oldRow.ID)
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))

	replacement, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{"10.0.0.0/8"},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, replacement.ID)
	require.NoError(t, err)

	dispatchAttempts := 0
	var dispatched []uuid.UUID
	stub := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(
		logger,
		conn,
		&stubProvisionerFactory{provisioner: stub},
		activities.WithSetupSleep(0),
		activities.WithReconcileDispatcher(func(_ context.Context, customDomainID uuid.UUID) error {
			dispatchAttempts++
			if dispatchAttempts == 1 {
				return fmt.Errorf("temporal unavailable")
			}
			dispatched = append(dispatched, customDomainID)
			return nil
		}),
	)

	require.Error(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID}))
	retained, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.True(t, retained.IngressName.Valid, "tombstone must keep resource names until replacement handoff dispatch succeeds")

	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID}))
	require.Equal(t, []uuid.UUID{replacement.ID}, dispatched)
	require.Empty(t, stub.Calls())

	// A dispatched handoff is not complete: the tombstone keeps its names until
	// the replacement's Apply rewrites the resources with its own ID.
	pending, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.True(t, pending.IngressName.Valid, "tombstone must keep resource names until the replacement applies")

	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: replacement.ID}))
	calls := stub.Calls()
	require.NotEmpty(t, calls)
	require.Equal(t, "Apply", calls[0].Method)
	require.Equal(t, replacement.ID, calls[0].CustomDomainID)

	cleaned, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_BackfillsDNSTargetToken(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	conn, err := infra.CloneTestDatabase(t, "reconcile_backfill_token_test")
	require.NoError(t, err)
	customDomain, err := customdomainsRepo.New(conn).CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  "org-reconcile-backfill",
		Domain:          "reconcile-backfill.example.com",
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	require.False(t, customDomain.DnsTargetToken.Valid)

	provisioner := k8s.NewStubProvisioner(k8s.ProvisionerKindIngress, logger)
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner}, activities.WithSetupSleep(0))
	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID}))

	route, err := customdomainsRepo.New(conn).GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             customDomain.ID,
		OrganizationID: customDomain.OrganizationID,
	})
	require.NoError(t, err)
	require.True(t, route.DnsTargetToken.Valid)
	require.Len(t, route.DnsTargetToken.String, customdomains.DNSTargetTokenLength)
}

// ownerCheckingProvisioner runs RouteConfig.VerifyOwner before and after a
// pause inside Apply, the way IngressProvisioner gates each auxiliary write.
type ownerCheckingProvisioner struct {
	applyStarted  chan struct{}
	releaseApply  chan struct{}
	ownerCheckErr []error
	deletes       []k8s.StubCall
}

func (p *ownerCheckingProvisioner) Kind() k8s.ProvisionerKind {
	return k8s.ProvisionerKindIngress
}

func (p *ownerCheckingProvisioner) Apply(ctx context.Context, config k8s.RouteConfig) (k8s.SetupResult, error) {
	if config.VerifyOwner == nil {
		return k8s.SetupResult{}, fmt.Errorf("apply for %s has no owner check", config.CustomDomainID)
	}
	p.ownerCheckErr = append(p.ownerCheckErr, config.VerifyOwner(ctx))
	p.applyStarted <- struct{}{}
	select {
	case <-ctx.Done():
		return k8s.SetupResult{}, fmt.Errorf("wait for apply release: %w", ctx.Err())
	case <-p.releaseApply:
	}
	err := config.VerifyOwner(ctx)
	p.ownerCheckErr = append(p.ownerCheckErr, err)
	if err != nil {
		return k8s.SetupResult{}, fmt.Errorf("write root ingress: %w", err)
	}
	return k8s.SetupResult{ResourceName: "owner-check-resource", SecretName: "owner-check-secret"}, nil
}

func (p *ownerCheckingProvisioner) Get(context.Context, string) error {
	return nil
}

func (p *ownerCheckingProvisioner) Delete(_ context.Context, resourceName, secretName string, owner k8s.ResourceOwner) error {
	p.deletes = append(p.deletes, k8s.StubCall{Method: "Delete", CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, ResourceName: resourceName, SecretName: secretName})
	return nil
}

func (p *ownerCheckingProvisioner) DeleteUnrecordedBinding(_ context.Context, owner k8s.ResourceOwner) error {
	p.deletes = append(p.deletes, k8s.StubCall{Method: "DeleteUnrecordedBinding", CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
	return nil
}

func TestReconcileCustomDomain_StaleApplyFailsOwnerCheckAfterReplacementVerifies(t *testing.T) {
	t.Parallel()

	const oldOrgID = "org-owner-check-old"
	const newOrgID = "org-owner-check-new"
	const domain = "owner-check.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "stale_apply_owner_check_test")
	require.NoError(t, err)
	for _, orgID := range []string{oldOrgID, newOrgID} {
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
	oldRow, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, oldRow.ID)
	require.NoError(t, err)

	provisioner := &ownerCheckingProvisioner{
		applyStarted:  make(chan struct{}, 1),
		releaseApply:  make(chan struct{}),
		ownerCheckErr: nil,
		deletes:       nil,
	}
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner}, activities.WithSetupSleep(0))
	reconcileResult := make(chan error, 1)
	go func() {
		reconcileResult <- reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID})
	}()

	select {
	case <-provisioner.applyStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Apply did not start")
	}

	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))
	replacement, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, replacement.ID)
	require.NoError(t, err)

	close(provisioner.releaseApply)
	require.NoError(t, <-reconcileResult)

	require.Len(t, provisioner.ownerCheckErr, 2)
	require.NoError(t, provisioner.ownerCheckErr[0], "live verified owner passes the owner check")
	require.ErrorIs(t, provisioner.ownerCheckErr[1], k8s.ErrClaimNotLiveOwner)
	require.Empty(t, provisioner.deletes, "resources stay with the replacement owner's reconcile")

	stale, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.True(t, stale.Deleted)
	require.False(t, stale.Activated)
	// The stale Apply may have written ingresses carrying the old ID, so the
	// tombstone records the derived names until the replacement applies.
	derivedName, _, err := k8s.ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	require.Equal(t, derivedName, stale.IngressName.String)
}

func TestReconcileCustomDomain_StaleApplyDeletedWithoutReplacementCleansUpCheckpointedResources(t *testing.T) {
	t.Parallel()

	const orgID = "org-owner-check-cleanup"
	const domain = "owner-check-cleanup.example.com"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "stale_apply_owner_check_cleanup_test")
	require.NoError(t, err)
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	repo := customdomainsRepo.New(conn)
	row, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, row.ID)
	require.NoError(t, err)

	provisioner := &ownerCheckingProvisioner{
		applyStarted:  make(chan struct{}, 1),
		releaseApply:  make(chan struct{}),
		ownerCheckErr: nil,
		deletes:       nil,
	}
	reconciler := activities.NewCustomDomainIngress(logger, conn, &stubProvisionerFactory{provisioner: provisioner}, activities.WithSetupSleep(0))
	reconcileResult := make(chan error, 1)
	go func() {
		reconcileResult <- reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: row.ID})
	}()

	select {
	case <-provisioner.applyStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Apply did not start")
	}

	// Deletion checkpoints the resource names, then tombstones the claim while
	// Apply is between its primary write and its first auxiliary write.
	rows, err := repo.EnsureCustomDomainResourceNames(ctx, customdomainsRepo.EnsureCustomDomainResourceNamesParams{
		IngressName:    pgtype.Text{String: "owner-check-cleanup-ingress", Valid: true},
		CertSecretName: pgtype.Text{String: "owner-check-cleanup-secret", Valid: true},
		ID:             row.ID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.NoError(t, repo.DeleteCustomDomain(ctx, orgID))

	close(provisioner.releaseApply)
	require.NoError(t, <-reconcileResult)

	require.Len(t, provisioner.ownerCheckErr, 2)
	require.ErrorIs(t, provisioner.ownerCheckErr[1], k8s.ErrClaimNotLiveOwner)
	require.Len(t, provisioner.deletes, 1, "the tombstone path removes the partially applied resources")
	require.Equal(t, row.ID, provisioner.deletes[0].CustomDomainID)
	require.Equal(t, "owner-check-cleanup-ingress", provisioner.deletes[0].ResourceName)
	require.Equal(t, "owner-check-cleanup-secret", provisioner.deletes[0].SecretName)

	cleaned, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             row.ID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	require.True(t, cleaned.Deleted)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}

func TestReconcileCustomDomain_DeletedLegacyTombstoneCleansNamesReplacementDoesNotBind(t *testing.T) {
	t.Parallel()

	const oldOrgID = "org-legacy-tombstone-old"
	const newOrgID = "org-legacy-tombstone-new"
	const domain = "legacy-tombstone.example.com"
	const legacyName = "legacy-tombstone-example-com"
	const legacySecret = "legacy-tombstone-example-com-tls"
	ctx := t.Context()
	logger := testenv.NewLogger(t)

	conn, err := infra.CloneTestDatabase(t, "legacy_tombstone_cleanup_test")
	require.NoError(t, err)
	for _, orgID := range []string{oldOrgID, newOrgID} {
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
	oldRow, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  oldOrgID,
		Domain:          domain,
		IngressName:     pgtype.Text{String: legacyName, Valid: true},
		CertSecretName:  pgtype.Text{String: legacySecret, Valid: true},
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, oldRow.ID)
	require.NoError(t, err)
	require.NoError(t, repo.DeleteCustomDomain(ctx, oldOrgID))

	// The verified replacement binds hostname-derived hashed names, not the
	// tombstone's persisted legacy names.
	replacement, err := repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  newOrgID,
		Domain:          domain,
		ProvisionerKind: string(k8s.ProvisionerKindIngress),
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	_, err = repo.SetCustomDomainVerified(ctx, replacement.ID)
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

	require.NoError(t, reconciler.ReconcileCustomDomain(ctx, activities.ReconcileCustomDomainArgs{CustomDomainID: oldRow.ID}))
	require.Empty(t, dispatched)
	calls := stub.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, "Delete", calls[0].Method)
	require.Equal(t, oldRow.ID, calls[0].CustomDomainID)
	require.Equal(t, legacyName, calls[0].ResourceName)
	require.Equal(t, legacySecret, calls[0].SecretName)

	cleaned, err := repo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             oldRow.ID,
		OrganizationID: oldOrgID,
	})
	require.NoError(t, err)
	require.False(t, cleaned.IngressName.Valid)
	require.False(t, cleaned.CertSecretName.Valid)
}
