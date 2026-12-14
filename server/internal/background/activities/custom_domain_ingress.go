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
		// No names on tombstone = never applied or already cleaned: deletion checkpoints derived identity only when resources may exist. Never re-derive here — hostname reuse would delete a successor domain's live resources.
		if (!desired.IngressName.Valid || desired.IngressName.String == "") &&
			(!desired.CertSecretName.Valid || desired.CertSecretName.String == "") {
			return nil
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
			if replacement.Verified && c.reconcileDispatch != nil {
				if err := c.reconcileDispatch(ctx, replacement.ID); err != nil {
					return oops.E(oops.CodeUnexpected, err, "dispatch replacement custom domain reconciliation").LogError(ctx, c.logger)
				}
			}
		default:
			if err := provisioner.Delete(ctx, desired.IngressName.String, desired.CertSecretName.String, owner); err != nil {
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

	predecessorIDs, err := c.domains.ListDeletedCustomDomainIDsByDomain(ctx, desired.Domain)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list deleted predecessor custom domains").LogError(ctx, c.logger)
	}
	config.PredecessorIDs = predecessorIDs

	result, err := provisioner.Apply(ctx, config)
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
			if replacement.Verified {
				if c.reconcileDispatch != nil {
					if err := c.reconcileDispatch(ctx, replacement.ID); err != nil {
						return oops.E(oops.CodeUnexpected, err, "dispatch replacement custom domain reconciliation").LogError(ctx, c.logger)
					}
				} else if err := c.restoreVerifiedReplacementRoute(ctx, replacement.ID, replacement.OrganizationID); err != nil {
					return err
				}
			}
			if err := c.domains.ClearDeletedCustomDomainResourceNames(ctx, desired.ID); err != nil {
				return oops.E(oops.CodeUnexpected, err, "clear deleted custom domain resource names").LogError(ctx, c.logger)
			}
			return nil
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
	if _, err := c.provisionerFactory.Provisioner(kind).Apply(ctx, k8s.RouteConfig{
		CustomDomainID: desired.ID,
		PredecessorIDs: predecessorIDs,
		Domain:         desired.Domain,
		ResourceName:   desired.IngressName.String,
		SecretName:     desired.CertSecretName.String,
		IPAllowlist:    desired.IpAllowlist,
		RootTarget:     rootTarget,
		VerifyOwner:    c.liveOwnerCheck(desired.ID, desired.OrganizationID, desired.Domain),
	}); err != nil {
		if errors.Is(err, k8s.ErrClaimNotLiveOwner) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "restore replacement custom domain route").LogError(ctx, c.logger)
	}
	return nil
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
