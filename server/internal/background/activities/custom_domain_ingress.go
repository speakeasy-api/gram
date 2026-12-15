package activities

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"go.temporal.io/sdk/activity"
)

type CustomDomainIngressAction string

const (
	CustomDomainIngressActionSetup  CustomDomainIngressAction = "setup"
	CustomDomainIngressActionDelete CustomDomainIngressAction = "delete"
	// CustomDomainIngressActionReapply is retained for Temporal compatibility.
	CustomDomainIngressActionReapply CustomDomainIngressAction = "reapply"
)

type CustomDomainIngress struct {
	db                 *pgxpool.Pool
	domains            *customdomainsRepo.Queries
	logger             *slog.Logger
	provisionerFactory k8s.ProvisionerFactory
	reconcileDispatch  func(ctx context.Context, customDomainID uuid.UUID) error
	sweepDispatch      func(ctx context.Context, customDomainID uuid.UUID) error
	setupSleep         time.Duration
}

// CustomDomainIngressOption configures a CustomDomainIngress.
type CustomDomainIngressOption func(*CustomDomainIngress)

// WithSetupSleep overrides the post-Setup convergence wait. Intended for tests.
func WithSetupSleep(d time.Duration) CustomDomainIngressOption {
	return func(c *CustomDomainIngress) {
		c.setupSleep = d
	}
}

// WithReconcileDispatcher wires a callback that schedules a replacement
// custom domain's UUID-scoped reconcile workflow during hostname handoff.
func WithReconcileDispatcher(fn func(ctx context.Context, customDomainID uuid.UUID) error) CustomDomainIngressOption {
	return func(c *CustomDomainIngress) {
		c.reconcileDispatch = fn
	}
}

// WithSweepReconcileDispatcher wires the callback the legacy resource sweep
// uses to schedule a custom domain's reconcile workflow. It must stop when its
// context ends. Without it the sweep uses the WithReconcileDispatcher callback.
func WithSweepReconcileDispatcher(fn func(ctx context.Context, customDomainID uuid.UUID) error) CustomDomainIngressOption {
	return func(c *CustomDomainIngress) {
		c.sweepDispatch = fn
	}
}

func NewCustomDomainIngress(logger *slog.Logger, db *pgxpool.Pool, k8sClient k8s.ProvisionerFactory, opts ...CustomDomainIngressOption) *CustomDomainIngress {
	c := &CustomDomainIngress{
		db:                 db,
		domains:            customdomainsRepo.New(db),
		logger:             logger,
		provisionerFactory: k8sClient,
		reconcileDispatch:  nil,
		sweepDispatch:      nil,
		setupSleep:         120 * time.Second,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

type CustomDomainIngressArgs struct {
	OrgID  string
	Domain string
	Action CustomDomainIngressAction
	// TODO: Remove IngressName in a follow-up release once all in-flight workflows have drained.
	IngressName     string // Legacy field — kept for in-flight workflow compat. Prefer ResourceName when non-empty.
	ResourceName    string // Generic resource name. Preferred over IngressName.
	CertSecretName  string
	ProvisionerKind k8s.ProvisionerKind // Empty = use activity default.
	// IPAllowlist is retained only for Temporal compatibility with workflow
	// histories created before reconciliation became DB-derived.
	IPAllowlist []string
}

type ReconcileCustomDomainArgs struct {
	CustomDomainID uuid.UUID
}

func (c *CustomDomainIngress) resolveKind(args CustomDomainIngressArgs) k8s.ProvisionerKind {
	if args.ProvisionerKind != "" {
		return args.ProvisionerKind
	}
	return k8s.ProvisionerKindIngress
}

func (c *CustomDomainIngress) Do(ctx context.Context, args CustomDomainIngressArgs) error {
	kind := c.resolveKind(args)
	provisioner := c.provisionerFactory.Provisioner(kind)

	if args.Action == CustomDomainIngressActionDelete {
		resourceName := args.ResourceName
		if resourceName == "" {
			resourceName = args.IngressName
		}
		if resourceName == "" {
			return oops.E(oops.CodeUnexpected, errors.New("resource name is empty"), "resource name is empty").LogError(ctx, c.logger)
		}
		if c.db != nil && args.Domain != "" {
			_, shared, claimErr := c.liveClaimSharingResources(ctx, uuid.Nil, args.Domain, resourceName, args.CertSecretName)
			if claimErr != nil {
				return oops.E(oops.CodeUnexpected, claimErr, "check live custom domain resource ownership").LogError(ctx, c.logger)
			}
			if shared {
				c.logger.InfoContext(ctx, "skipping custom domain resource delete: resources belong to a live custom domain",
					attr.SlogURLDomain(args.Domain),
				)
				return nil
			}
		}

		if err := provisioner.Delete(ctx, resourceName, args.CertSecretName, k8s.ResourceOwner{
			CustomDomainID: uuid.Nil,
			Domain:         args.Domain,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to delete custom domain resource").LogError(ctx, c.logger)
		}

		return nil
	}

	customDomain, err := c.domains.GetCustomDomainByDomain(ctx, args.Domain)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to get custom domain").LogError(ctx, c.logger)
	}

	if customDomain.OrganizationID != args.OrgID {
		return oops.E(oops.CodeUnauthorized, errors.New("custom domain does not belong to organization"), "custom domain does not belong to organization").LogError(ctx, c.logger)
	}

	if args.Action == CustomDomainIngressActionSetup || args.Action == CustomDomainIngressActionReapply {
		return c.ReconcileCustomDomain(ctx, ReconcileCustomDomainArgs{CustomDomainID: customDomain.ID})
	}

	return nil
}

// ReconcileCustomDomain is the single desired-state write path for custom
// domain Kubernetes resources. The domain-scoped Temporal workflow serializes
// calls and schedules another pass when desired state changes during Apply.
func (c *CustomDomainIngress) ReconcileCustomDomain(ctx context.Context, args ReconcileCustomDomainArgs) error {
	organizationID, err := c.domains.GetCustomDomainOrganizationIDForReconcile(ctx, args.CustomDomainID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load custom domain organization").LogError(ctx, c.logger)
	}
	desired, err := c.domains.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             args.CustomDomainID,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load custom domain route config").LogError(ctx, c.logger)
	}

	kind := k8s.ProvisionerKind(desired.ProvisionerKind)
	if kind == "" {
		kind = k8s.ProvisionerKindIngress
	}

	var rootTarget *string
	if desired.RootSlug != "" {
		target := "/mcp/" + desired.RootSlug
		rootTarget = &target
	}
	owner := k8s.ResourceOwner{
		CustomDomainID: desired.ID,
		Domain:         desired.Domain,
	}
	config := k8s.RouteConfig{
		CustomDomainID: desired.ID,
		PredecessorIDs: nil,
		Domain:         desired.Domain,
		ResourceName:   desired.IngressName.String,
		SecretName:     desired.CertSecretName.String,
		IPAllowlist:    desired.IpAllowlist,
		RootTarget:     rootTarget,
		VerifyOwner:    c.liveOwnerCheck(desired.ID, desired.OrganizationID, desired.Domain),
	}
	c.logger.InfoContext(ctx, "reconciling custom domain resource",
		attr.SlogCustomDomainProvisionerKind(string(kind)),
		attr.SlogURLDomain(desired.Domain),
	)

	provisioner := c.provisionerFactory.Provisioner(kind)
	if desired.Deleted {
		if (!desired.IngressName.Valid || desired.IngressName.String == "") &&
			(!desired.CertSecretName.Valid || desired.CertSecretName.String == "") {
			return c.cleanupUnrecordedTombstone(ctx, provisioner, desired)
		}
		replacement, shared, claimErr := c.liveClaimSharingResources(ctx, desired.ID, desired.Domain, desired.IngressName.String, desired.CertSecretName.String)
		switch {
		case claimErr != nil:
			return oops.E(oops.CodeUnexpected, claimErr, "check live custom domain resource ownership").LogError(ctx, c.logger)
		case shared:
			c.logger.InfoContext(ctx, "skipping deleted custom domain resource cleanup: resources belong to another live custom domain",
				attr.SlogCustomDomainProvisionerKind(string(kind)),
				attr.SlogURLDomain(desired.Domain),
			)
			return c.handOffToReplacement(ctx, desired.ID, desired.IngressName.String, desired.CertSecretName.String, replacement, false)
		default:
			// Another deleted claim's binding still on this hostname, for
			// example a predecessor whose handoff to this claim never
			// completed, can hold the primary ingress, so it goes first.
			if err := c.removeOtherTombstoneBindings(ctx, desired.ID, desired.Domain); err != nil {
				return oops.E(oops.CodeUnexpected, err, "remove other deleted custom domain resources").LogError(ctx, c.logger)
			}
			if err := c.deleteTombstoneBinding(ctx, provisioner, desired.ID, desired.Domain, desired.IngressName.String, desired.CertSecretName.String); err != nil {
				return oops.E(oops.CodeUnexpected, err, "delete custom domain resource").LogError(ctx, c.logger)
			}
		}
		if err := c.domains.ClearDeletedCustomDomainResourceNames(ctx, desired.ID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "clear deleted custom domain resource names").LogError(ctx, c.logger)
		}
		return nil
	}

	// Backfill rows created before DNS target tokens existed. Nothing routes on
	// the token yet, so a failure must not block Apply.
	backfillDNSTargetToken(ctx, c.logger, c.db, desired.OrganizationID, desired.ID, desired.Domain, desired.DnsTargetToken)

	// Only verified ownership (the _gram TXT check) may provision or mutate
	// Kubernetes resources. Pending claims share hostnames across organizations
	// until one proves ownership; their desired-state mutations stay in Postgres
	// and reconcile after verification succeeds.
	if !desired.Verified {
		return nil
	}

	// Deleted claims on this hostname whose stored names this claim does not
	// bind, for example a legacy pending claim removed at verification, can
	// keep a public Ingress that collides with this claim's at admission.
	// Remove them first; bindings this claim shares are taken over by Apply.
	if err := c.removeOtherTombstoneBindings(ctx, desired.ID, desired.Domain); err != nil {
		return oops.E(oops.CodeUnexpected, err, "remove deleted custom domain resources before apply").LogError(ctx, c.logger)
	}

	predecessorIDs, err := c.domains.ListDeletedCustomDomainIDsByDomain(ctx, desired.Domain)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list deleted predecessor custom domains").LogError(ctx, c.logger)
	}
	config.PredecessorIDs = predecessorIDs

	result, err := provisioner.Apply(ctx, config)
	if errors.Is(err, k8s.ErrPrimaryIngressMissing) {
		// A concurrent cleanup removed the primary mid-Apply. Keep every stored
		// name and retry.
		return oops.E(oops.CodeUnexpected, err, "apply custom domain route").LogError(ctx, c.logger)
	}
	if errors.Is(err, k8s.ErrResourceOwnershipConflict) || errors.Is(err, k8s.ErrClaimNotLiveOwner) {
		state, stateErr := c.loadClaimOwnership(ctx, desired.ID, desired.OrganizationID, desired.Domain)
		if stateErr == nil && !state.liveOwner {
			c.logger.InfoContext(ctx, "skipping stale custom domain apply: claim does not own the hostname",
				attr.SlogCustomDomainProvisionerKind(string(kind)),
				attr.SlogURLDomain(desired.Domain),
			)
			if state.deleted {
				// The tombstone branch removes resources this partial Apply
				// wrote, or hands them to a replacement owner, and clears the
				// cleanup checkpoint only after that step succeeds.
				return c.ReconcileCustomDomain(ctx, args)
			}
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "apply custom domain route").LogError(ctx, c.logger)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "apply custom domain route").LogError(ctx, c.logger)
	}
	if err := c.clearAdoptedPredecessorNames(ctx, desired.Domain, predecessorIDs, result); err != nil {
		return err
	}
	persisted, err := c.domains.UpdateCustomDomainResourceNames(ctx, customdomainsRepo.UpdateCustomDomainResourceNamesParams{
		IngressName:     conv.ToPGText(result.ResourceName),
		CertSecretName:  conv.PtrToPGText(conv.PtrEmpty(result.SecretName)),
		ProvisionerKind: string(kind),
		ID:              desired.ID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "persist custom domain resource names").LogError(ctx, c.logger)
	}
	if persisted.Deleted {
		replacement, shared, claimErr := c.liveClaimSharingResources(ctx, desired.ID, desired.Domain, result.ResourceName, result.SecretName)
		switch {
		case claimErr != nil:
			return oops.E(oops.CodeUnexpected, claimErr, "check live custom domain resource ownership after apply").LogError(ctx, c.logger)
		case shared:
			c.logger.InfoContext(ctx, "custom domain deletion won during apply; another live custom domain owns the hostname",
				attr.SlogCustomDomainProvisionerKind(string(kind)),
				attr.SlogURLDomain(desired.Domain),
			)
			return c.handOffToReplacement(ctx, desired.ID, result.ResourceName, result.SecretName, replacement, true)
		default:
			c.logger.InfoContext(ctx, "custom domain deletion won during apply; removing applied resource",
				attr.SlogCustomDomainProvisionerKind(string(kind)),
				attr.SlogURLDomain(desired.Domain),
			)
			if err := provisioner.Delete(ctx, result.ResourceName, result.SecretName, owner); err != nil {
				return oops.E(oops.CodeUnexpected, err, "delete custom domain resource applied after deletion").LogError(ctx, c.logger)
			}
			if err := c.domains.ClearDeletedCustomDomainResourceNames(ctx, desired.ID); err != nil {
				return oops.E(oops.CodeUnexpected, err, "clear deleted custom domain resource names").LogError(ctx, c.logger)
			}
			return nil
		}
	}
	if desired.Activated {
		return nil
	}

	timer := time.NewTimer(c.setupSleep)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return oops.E(oops.CodeUnexpected, ctx.Err(), "wait for custom domain resource convergence").LogError(ctx, c.logger)
	case <-timer.C:
	}

	if err := provisioner.Get(ctx, result.ResourceName); err != nil {
		return oops.E(oops.CodeUnexpected, err, "verify custom domain resource exists").LogError(ctx, c.logger)
	}
	// Activation re-checks verification at write time: a health auto-disable
	// during the convergence wait revokes verified, and this pass's stale
	// snapshot must not resurrect the domain.
	rows, err := c.domains.ActivateVerifiedCustomDomain(ctx, customdomainsRepo.ActivateVerifiedCustomDomainParams{
		ID:              desired.ID,
		IngressName:     conv.ToPGText(result.ResourceName),
		CertSecretName:  conv.PtrToPGText(conv.PtrEmpty(result.SecretName)),
		ProvisionerKind: string(kind),
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "reconcile custom domain").LogError(ctx, c.logger)
	}
	if rows == 0 {
		c.logger.InfoContext(ctx, "custom domain deleted or verification revoked during resource convergence; skipping activation",
			attr.SlogCustomDomainProvisionerKind(string(kind)),
			attr.SlogURLDomain(desired.Domain),
		)
	}
	return nil
}

func (c *CustomDomainIngress) restoreVerifiedReplacementRoute(ctx context.Context, replacementID uuid.UUID, organizationID string) error {
	desired, err := c.domains.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             replacementID,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) || desired.Deleted || !desired.Verified {
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load replacement custom domain route config").LogError(ctx, c.logger)
	}
	kind := k8s.ProvisionerKind(desired.ProvisionerKind)
	if kind == "" {
		kind = k8s.ProvisionerKindIngress
	}
	var rootTarget *string
	if desired.RootSlug != "" {
		target := "/mcp/" + desired.RootSlug
		rootTarget = &target
	}
	predecessorIDs, err := c.domains.ListDeletedCustomDomainIDsByDomain(ctx, desired.Domain)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list deleted predecessor custom domains").LogError(ctx, c.logger)
	}
	result, err := c.provisionerFactory.Provisioner(kind).Apply(ctx, k8s.RouteConfig{
		CustomDomainID: desired.ID,
		PredecessorIDs: predecessorIDs,
		Domain:         desired.Domain,
		ResourceName:   desired.IngressName.String,
		SecretName:     desired.CertSecretName.String,
		IPAllowlist:    desired.IpAllowlist,
		RootTarget:     rootTarget,
		VerifyOwner:    c.liveOwnerCheck(desired.ID, desired.OrganizationID, desired.Domain),
	})
	if err != nil {
		if errors.Is(err, k8s.ErrClaimNotLiveOwner) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "restore replacement custom domain route").LogError(ctx, c.logger)
	}
	return c.clearAdoptedPredecessorNames(ctx, desired.Domain, predecessorIDs, result)
}

// handOffToReplacement handles a deleted claim whose stored resource names a
// live replacement claim binds. The tombstone keeps its names until the
// replacement's Apply has rewritten the resources with its own custom domain
// ID, so a replacement that is deleted or loses verification before then
// leaves the resources with a cleanup owner. Names the replacement already
// stores were written by a completed Apply, so they are cleared here.
// restoreInline applies a verified replacement's route in this activity when
// no reconcile dispatcher is configured.
func (c *CustomDomainIngress) handOffToReplacement(ctx context.Context, tombstoneID uuid.UUID, ingressName, secretName string, replacement customdomainsRepo.CustomDomain, restoreInline bool) error {
	if replacement.Verified {
		switch {
		case c.reconcileDispatch != nil:
			if err := c.reconcileDispatch(ctx, replacement.ID); err != nil {
				return oops.E(oops.CodeUnexpected, err, "dispatch replacement custom domain reconciliation").LogError(ctx, c.logger)
			}
		case restoreInline:
			if err := c.restoreVerifiedReplacementRoute(ctx, replacement.ID, replacement.OrganizationID); err != nil {
				return err
			}
		}
	}
	if !replacementStoresNames(replacement, ingressName, secretName) {
		return nil
	}
	if err := c.domains.ClearDeletedCustomDomainResourceNames(ctx, tombstoneID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "clear deleted custom domain resource names").LogError(ctx, c.logger)
	}
	return nil
}

// replacementStoresNames reports whether a live claim stores one of the given
// resource names, which it does only after an Apply that wrote them succeeded.
func replacementStoresNames(replacement customdomainsRepo.CustomDomain, ingressName, secretName string) bool {
	return (ingressName != "" && replacement.IngressName.Valid && replacement.IngressName.String == ingressName) ||
		(secretName != "" && replacement.CertSecretName.Valid && replacement.CertSecretName.String == secretName)
}

// clearAdoptedPredecessorNames clears the stored names of deleted predecessor
// rows that bind the resources a successful Apply just rewrote with the live
// owner's custom domain ID. Their cleanup has nothing left to remove.
func (c *CustomDomainIngress) clearAdoptedPredecessorNames(ctx context.Context, domain string, predecessorIDs []uuid.UUID, result k8s.SetupResult) error {
	if len(predecessorIDs) == 0 || (result.ResourceName == "" && result.SecretName == "") {
		return nil
	}
	if err := c.domains.ClearAdoptedCustomDomainResourceNames(ctx, customdomainsRepo.ClearAdoptedCustomDomainResourceNamesParams{
		Domain:         domain,
		PredecessorIds: predecessorIDs,
		IngressName:    result.ResourceName,
		CertSecretName: result.SecretName,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "clear adopted predecessor custom domain resource names").LogError(ctx, c.logger)
	}
	return nil
}

// cleanupUnrecordedTombstone handles a deleted claim that stores no resource
// names. An Apply interrupted before it stored names can still have created
// the hostname-derived ingresses with this claim's ID, so they are removed when
// no live claim binds the derived names. Only ingresses annotated with exactly
// this claim's ID are removed. Other deleted claims' pending bindings on the
// hostname are removed first, so a withdrawn handoff recipient does not leave
// its predecessor's resources behind.
func (c *CustomDomainIngress) cleanupUnrecordedTombstone(ctx context.Context, provisioner k8s.CustomDomainProvisioner, desired customdomainsRepo.GetCustomDomainRouteConfigRow) error {
	if err := c.removeOtherTombstoneBindings(ctx, desired.ID, desired.Domain); err != nil {
		return oops.E(oops.CodeUnexpected, err, "remove other deleted custom domain resources").LogError(ctx, c.logger)
	}
	ingressName, secretName, err := k8s.ResourceNamesForBinding(desired.Domain, "")
	if err != nil {
		c.logger.WarnContext(ctx, "skipping unrecorded custom domain resource cleanup: hostname has no derivable resource names",
			attr.SlogURLDomain(desired.Domain),
			attr.SlogError(err),
		)
		return nil
	}
	replacement, shared, err := c.liveClaimSharingResources(ctx, desired.ID, desired.Domain, ingressName, secretName)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check live custom domain resource ownership").LogError(ctx, c.logger)
	}
	if shared {
		if !replacement.Verified || replacementStoresNames(replacement, ingressName, secretName) {
			// The live claim has already applied, so any ingress at the
			// derived names carries its ID.
			return nil
		}
		// The verified claim has not applied yet and would take over ingresses
		// carrying this row's ID. Record the derived names so this row keeps a
		// cleanup obligation if that claim is removed before it applies.
		if _, err := c.domains.RecordDeletedCustomDomainHandoffNames(ctx, customdomainsRepo.RecordDeletedCustomDomainHandoffNamesParams{
			IngressName:    conv.ToPGText(ingressName),
			CertSecretName: conv.ToPGText(secretName),
			ID:             desired.ID,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "record deleted custom domain handoff names").LogError(ctx, c.logger)
		}
		return c.handOffToReplacement(ctx, desired.ID, ingressName, secretName, replacement, false)
	}
	if err := provisioner.DeleteUnrecordedBinding(ctx, k8s.ResourceOwner{
		CustomDomainID: desired.ID,
		Domain:         desired.Domain,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete unrecorded custom domain resource").LogError(ctx, c.logger)
	}
	return nil
}

// removeOtherTombstoneBindings removes the Kubernetes resources still recorded
// on deleted claims for a hostname, other than excludeID, and clears their
// stored names. A binding a live claim shares is skipped: the live claim's
// Apply takes it over. Each delete is scoped to the deleted claim's own custom
// domain ID. A binding whose resources belong to another claim is logged and
// left in place so it cannot block the caller; other failures are returned
// for retry.
func (c *CustomDomainIngress) removeOtherTombstoneBindings(ctx context.Context, excludeID uuid.UUID, domain string) error {
	tombstones, err := c.domains.ListDeletedCustomDomainsWithResourceNamesByDomain(ctx, customdomainsRepo.ListDeletedCustomDomainsWithResourceNamesByDomainParams{
		Domain:    domain,
		ExcludeID: excludeID,
	})
	if err != nil {
		return fmt.Errorf("list deleted custom domains with resource names: %w", err)
	}
	var errs error
	for _, tombstone := range tombstones {
		_, shared, err := c.liveClaimSharingResources(ctx, tombstone.ID, tombstone.Domain, tombstone.IngressName.String, tombstone.CertSecretName.String)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if shared {
			continue
		}
		kind := k8s.ProvisionerKind(tombstone.ProvisionerKind)
		if kind == "" {
			kind = k8s.ProvisionerKindIngress
		}
		if err := c.deleteTombstoneBinding(ctx, c.provisionerFactory.Provisioner(kind), tombstone.ID, tombstone.Domain, tombstone.IngressName.String, tombstone.CertSecretName.String); err != nil {
			// Ownership conflicts mean those objects belong to another claim
			// and are left in place. Any other failure in the same delete is
			// returned for retry, and the names are kept either way.
			if retryable := withoutOwnershipConflicts(err); retryable != nil {
				errs = errors.Join(errs, fmt.Errorf("delete resources of deleted custom domain %s: %w", tombstone.ID, retryable))
			} else {
				c.logger.WarnContext(ctx, "leaving deleted custom domain resources that belong to another claim",
					attr.SlogURLDomain(tombstone.Domain),
					attr.SlogError(err),
				)
			}
			continue
		}
		if err := c.domains.ClearDeletedCustomDomainResourceNames(ctx, tombstone.ID); err != nil {
			errs = errors.Join(errs, fmt.Errorf("clear resource names of deleted custom domain %s: %w", tombstone.ID, err))
		}
	}
	return errs
}

// liveClaimSharingResources finds another live custom domain that binds the
// given Kubernetes resource names. A live verified claim on the same hostname
// shares them only when its own bound names (persisted, or derived from the
// hostname) match; a tombstone holding legacy names that the replacement does
// not bind keeps its own cleanup.
func (c *CustomDomainIngress) liveClaimSharingResources(ctx context.Context, excludeID uuid.UUID, domain, ingressName, secretName string) (customdomainsRepo.CustomDomain, bool, error) {
	var none customdomainsRepo.CustomDomain
	replacement, err := c.domains.GetOtherLiveCustomDomainClaimingResources(ctx, customdomainsRepo.GetOtherLiveCustomDomainClaimingResourcesParams{
		ExcludeID:      excludeID,
		Domain:         domain,
		IngressName:    ingressName,
		CertSecretName: secretName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}
	if err != nil {
		return none, false, fmt.Errorf("find live custom domain claiming resources: %w", err)
	}
	replacementIngress, replacementSecret, nameErr := k8s.ResourceNamesForBinding(replacement.Domain, replacement.IngressName.String)
	if nameErr != nil {
		// Without a derivable binding, treat the resources as shared so cleanup
		// never removes objects a live claim may serve.
		return replacement, true, nil
	}
	if replacement.CertSecretName.Valid && replacement.CertSecretName.String != "" {
		replacementSecret = replacement.CertSecretName.String
	}
	shared := (ingressName != "" && ingressName == replacementIngress) ||
		(secretName != "" && secretName == replacementSecret)
	return replacement, shared, nil
}

// claimOwnership is the system-of-record ownership state of one custom-domain
// claim for its hostname.
type claimOwnership struct {
	// liveOwner is true when the claim is live, verified, and bound to the
	// hostname. The verified-live unique index on custom_domains.domain makes
	// such a claim the sole owner of the hostname.
	liveOwner bool

	// deleted is true when the claim row is tombstoned.
	deleted bool
}

// loadClaimOwnership reloads a claim's route config to decide whether it
// owns its hostname. A missing row is reported as not owning the hostname.
func (c *CustomDomainIngress) loadClaimOwnership(ctx context.Context, customDomainID uuid.UUID, organizationID, domain string) (claimOwnership, error) {
	current, err := c.domains.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             customDomainID,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return claimOwnership{liveOwner: false, deleted: false}, nil
	}
	if err != nil {
		return claimOwnership{}, fmt.Errorf("load custom domain route config: %w", err)
	}
	return claimOwnership{
		liveOwner: !current.Deleted && current.Verified && current.Domain == domain,
		deleted:   current.Deleted,
	}, nil
}

// liveOwnerCheck builds the RouteConfig.VerifyOwner hook that re-checks, at
// each auxiliary ingress write, that the claim owns its hostname.
func (c *CustomDomainIngress) liveOwnerCheck(customDomainID uuid.UUID, organizationID, domain string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		state, err := c.loadClaimOwnership(ctx, customDomainID, organizationID, domain)
		if err != nil {
			return err
		}
		if !state.liveOwner {
			return k8s.ErrClaimNotLiveOwner
		}
		return nil
	}
}

// withoutOwnershipConflicts drops the ownership-conflict parts of a joined
// delete error and returns what remains, or nil when every part is a
// conflict.
func withoutOwnershipConflicts(err error) error {
	if err == nil || err == k8s.ErrResourceOwnershipConflict { //nolint:errorlint // the sentinel itself is the leaf being dropped
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var remaining error
		for _, part := range joined.Unwrap() {
			remaining = errors.Join(remaining, withoutOwnershipConflicts(part))
		}
		return remaining
	}
	wrapped := errors.Unwrap(err)
	if wrapped == nil {
		return err
	}
	inner := withoutOwnershipConflicts(wrapped)
	switch {
	case inner == nil:
		return nil
	case errors.Is(err, k8s.ErrResourceOwnershipConflict):
		// The chain held a conflict alongside other failures; keep the rest.
		return inner
	default:
		return err
	}
}

// deleteTombstoneBinding removes a deleted row's stored binding under the
// row's own ID. When the full delete would also run the legacy-name sweep
// while the live verified owner binds a legacy name, only the
// hostname-derived ingresses carrying exactly this row's ID are removed, so
// the owner's legacy ingress is never reached.
func (c *CustomDomainIngress) deleteTombstoneBinding(ctx context.Context, provisioner k8s.CustomDomainProvisioner, tombstoneID uuid.UUID, domain, ingressName, secretName string) error {
	owner := k8s.ResourceOwner{
		CustomDomainID: tombstoneID,
		Domain:         domain,
	}
	sweeps, err := c.deleteWouldSweepLiveLegacyBinding(ctx, tombstoneID, domain, ingressName)
	if err != nil {
		return err
	}
	if sweeps {
		c.logger.InfoContext(ctx, "removing deleted custom domain binding without the legacy-name sweep: the live owner binds a legacy name",
			attr.SlogURLDomain(domain),
		)
		if err := provisioner.DeleteUnrecordedBinding(ctx, owner); err != nil {
			return fmt.Errorf("delete derived custom domain resources: %w", err)
		}
		return nil
	}
	if err := provisioner.Delete(ctx, ingressName, secretName, owner); err != nil {
		return fmt.Errorf("delete custom domain resources: %w", err)
	}
	return nil
}

// deleteWouldSweepLiveLegacyBinding reports whether deleting a deleted row's
// binding named ingressName would also run the provisioner's legacy-name
// sweep for the hostname while the live verified owner binds a name other
// than the hostname-derived one. The sweep accepts unannotated legacy
// ingresses by hostname, so it could remove that owner's route.
func (c *CustomDomainIngress) deleteWouldSweepLiveLegacyBinding(ctx context.Context, tombstoneID uuid.UUID, domain, ingressName string) (bool, error) {
	derived, err := k8s.SanitizeDomainForK8sName(domain)
	if err != nil || ingressName != derived {
		return false, nil
	}
	owner, err := c.domains.GetCustomDomainByDomain(ctx, domain)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load live verified custom domain: %w", err)
	}
	if owner.ID == tombstoneID {
		return false, nil
	}
	bound, _, err := k8s.ResourceNamesForBinding(owner.Domain, owner.IngressName.String)
	if err != nil {
		return true, nil
	}
	return bound != derived, nil
}

// legacySweepPageSize bounds each page of the legacy resource sweep query.
const legacySweepPageSize int32 = 500

// SweepLegacyCustomDomainResourcesResult reports how many custom domains the
// legacy resource sweep scheduled for reconciliation.
type SweepLegacyCustomDomainResourcesResult struct {
	Dispatched int
}

// legacySweepCheckpoint is the legacy sweep's activity heartbeat. Cursor is
// the last domain ID the sweep attempted; Failed lists attempted IDs whose
// dispatch failed and that a retry dispatches again.
type legacySweepCheckpoint struct {
	Cursor uuid.UUID
	Failed []uuid.UUID
}

// SweepLegacyResources schedules a reconcile for every live verified custom
// domain that still has a legacy unhashed-name Ingress which Apply would
// remove. Reconcile otherwise runs only after a user action, so a domain that
// nobody edits would keep its legacy Ingresses and the IP allowlist they
// carry. The reconcile runs in the domain-scoped workflow, which serializes it
// with other changes to the domain.
//
// Each attempt reads the managed Ingresses once and dispatches in ID order.
// After each dispatch it records a checkpoint heartbeat, so a retry dispatches
// the failed IDs again and resumes the scan after the last attempted ID. A
// dispatch failure for one domain does not stop the others; the failures are
// returned joined. The sweep stops when ctx ends.
func (c *CustomDomainIngress) SweepLegacyResources(ctx context.Context) (SweepLegacyCustomDomainResourcesResult, error) {
	var result SweepLegacyCustomDomainResourcesResult
	dispatch := c.sweepDispatch
	if dispatch == nil {
		dispatch = c.reconcileDispatch
	}
	if dispatch == nil {
		return result, nil
	}
	finder, ok := c.provisionerFactory.Provisioner(k8s.ProvisionerKindIngress).(k8s.LegacyResourceFinder)
	if !ok {
		return result, nil
	}

	var candidates []k8s.LegacyBindingCandidate
	afterID := uuid.Nil
	for {
		rows, err := c.domains.ListVerifiedCustomDomainsForLegacySweep(ctx, customdomainsRepo.ListVerifiedCustomDomainsForLegacySweepParams{
			AfterID:   afterID,
			PageLimit: legacySweepPageSize,
		})
		if err != nil {
			return result, fmt.Errorf("list verified custom domains for legacy sweep: %w", err)
		}
		for _, row := range rows {
			candidates = append(candidates, k8s.LegacyBindingCandidate{
				CustomDomainID: row.ID,
				Domain:         row.Domain,
				ResourceName:   row.ResourceName,
				PredecessorIDs: row.PredecessorIds,
			})
		}
		if len(rows) < int(legacySweepPageSize) {
			break
		}
		afterID = rows[len(rows)-1].ID
	}

	owners, err := finder.FindLegacyResourceOwners(ctx, candidates)
	if err != nil {
		return result, fmt.Errorf("find custom domains with legacy resources: %w", err)
	}
	slices.SortFunc(owners, compareUUID)

	previous := legacySweepProgress(ctx)
	checkpoint := legacySweepCheckpoint{Cursor: previous.Cursor, Failed: nil}
	var queue []uuid.UUID
	for _, id := range owners {
		if compareUUID(id, previous.Cursor) > 0 || slices.Contains(previous.Failed, id) {
			queue = append(queue, id)
		}
	}

	var dispatchErrs error
	for _, id := range queue {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(dispatchErrs, fmt.Errorf("sweep legacy custom domain resources: %w", err))
		}
		if err := dispatch(ctx, id); err != nil {
			dispatchErrs = errors.Join(dispatchErrs, fmt.Errorf("dispatch reconcile for custom domain %s: %w", id, err))
			checkpoint.Failed = append(checkpoint.Failed, id)
		} else {
			result.Dispatched++
		}
		if compareUUID(id, checkpoint.Cursor) > 0 {
			checkpoint.Cursor = id
		}
		if activity.IsActivity(ctx) {
			activity.RecordHeartbeat(ctx, checkpoint)
		}
	}

	if result.Dispatched > 0 {
		c.logger.InfoContext(ctx, "scheduled reconcile for custom domains with legacy ingresses",
			attr.SlogCustomDomainLegacyReconcileCount(result.Dispatched),
		)
	}
	if dispatchErrs != nil {
		return result, dispatchErrs
	}
	return result, nil
}

func compareUUID(a, b uuid.UUID) int {
	return bytes.Compare(a[:], b[:])
}

// legacySweepProgress returns the checkpoint a previous attempt of this
// activity recorded, or an empty one.
func legacySweepProgress(ctx context.Context) legacySweepCheckpoint {
	var checkpoint legacySweepCheckpoint
	if !activity.IsActivity(ctx) || !activity.HasHeartbeatDetails(ctx) {
		return checkpoint
	}
	if err := activity.GetHeartbeatDetails(ctx, &checkpoint); err != nil {
		return legacySweepCheckpoint{Cursor: uuid.Nil, Failed: nil}
	}
	return checkpoint
}
