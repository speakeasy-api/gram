package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.temporal.io/sdk/client"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var (
	ErrCustomDomainNotFound             = errors.New("custom domain not found")
	ErrCustomDomainPinned               = errors.New("custom domain is pinned by an active network ingress")
	ErrCustomDomainReconcileUnavailable = errors.New("custom domain cleanup reconciliation is unavailable")
)

// CustomDomainLifecycle handles post-commit Temporal workflow actions for
// staff custom-domain deletions.
type CustomDomainLifecycle interface {
	TerminateCustomDomainRegistration(ctx context.Context, orgID string, domain string, customDomainID uuid.UUID, reason string) error
	ExecuteCustomDomainReconcile(ctx context.Context, customDomainID uuid.UUID) (client.WorkflowRun, error)
}

// DeletedCustomDomain summarizes a custom domain soft-deleted inside a
// transaction so the caller can dispatch post-commit workflow cleanup.
type DeletedCustomDomain struct {
	// ID is the deleted custom domain row ID.
	ID uuid.UUID

	// OrganizationID is the canonical organization that owned the domain.
	OrganizationID string

	// Domain is the deleted hostname.
	Domain string

	// Verified reports whether the domain was verified before deletion.
	Verified bool

	// Activated reports whether the domain was activated before deletion.
	Activated bool

	// NeedsReconcile reports whether Kubernetes cleanup reconciliation must
	// run for this tombstone after commit.
	NeedsReconcile bool

	// DeletedEndpointCount is the count of child MCP endpoints cascaded.
	DeletedEndpointCount int
}

// SetCustomDomainTargetSuffix sets the normalized parent DNS name of
// per-domain CNAME targets. Empty leaves targets out of listCustomDomains.
func (s *Service) SetCustomDomainTargetSuffix(suffix string) {
	s.customDomainTargetSuffix = suffix
}

// SetCustomDomainLifecycle wires the Temporal workflow client used to
// terminate pending registration runs and dispatch cleanup reconciliation
// after staff delete a custom domain.
func (s *Service) SetCustomDomainLifecycle(lifecycle CustomDomainLifecycle) {
	s.customDomainLifecycle = lifecycle
}

// SetPublicationRequests configures organization package publication requests
// written when staff custom-domain deletions cascade attached MCP endpoints.
func (s *Service) SetPublicationRequests(requests plugins.PublicationRequests) {
	s.publicationRequests = requests
}

// DeleteCustomDomainTx locks and soft-deletes one exact custom domain inside
// the caller's transaction, cascades child MCP endpoint deletions, checkpoints
// Kubernetes resource identity when provisioned resources may exist, enqueues
// organization package publication when endpoints are cascaded, and writes all
// corresponding audit events atomically.
func DeleteCustomDomainTx(
	ctx context.Context,
	tx pgx.Tx,
	auditLogger *audit.Logger,
	organizationID string,
	customDomainID uuid.UUID,
	actor urn.Principal,
	actorDisplayName *string,
	canReconcile bool,
	publicationRequests plugins.PublicationRequests,
) (DeletedCustomDomain, error) {
	var zero DeletedCustomDomain

	domainsRepo := customdomainsrepo.New(tx)
	domain, err := domainsRepo.LockCustomDomainByIDAndOrganization(ctx, customdomainsrepo.LockCustomDomainByIDAndOrganizationParams{
		ID:             customDomainID,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		tombstone, tombstoneErr := domainsRepo.GetPendingDeletedCustomDomainByIDAndOrganization(ctx, customdomainsrepo.GetPendingDeletedCustomDomainByIDAndOrganizationParams{
			ID:             customDomainID,
			OrganizationID: organizationID,
		})
		if errors.Is(tombstoneErr, pgx.ErrNoRows) {
			// A tombstone without stored names can still hold ingresses left by
			// an interrupted Apply, so a retry redispatches its ID-scoped
			// cleanup when reconciliation is available.
			if !canReconcile {
				return zero, ErrCustomDomainNotFound
			}
			tombstone, tombstoneErr = domainsRepo.GetDeletedCustomDomainByIDAndOrganization(ctx, customdomainsrepo.GetDeletedCustomDomainByIDAndOrganizationParams{
				ID:             customDomainID,
				OrganizationID: organizationID,
			})
			if errors.Is(tombstoneErr, pgx.ErrNoRows) ||
				(tombstoneErr == nil && tombstone.ProvisionerKind != "" && tombstone.ProvisionerKind != string(k8s.ProvisionerKindIngress)) {
				return zero, ErrCustomDomainNotFound
			}
		}
		if tombstoneErr != nil {
			return zero, fmt.Errorf("load pending custom domain tombstone: %w", tombstoneErr)
		}
		if !canReconcile {
			return zero, ErrCustomDomainReconcileUnavailable
		}
		return DeletedCustomDomain{
			ID:                   tombstone.ID,
			OrganizationID:       organizationID,
			Domain:               tombstone.Domain,
			Verified:             tombstone.Verified,
			Activated:            tombstone.Activated,
			NeedsReconcile:       true,
			DeletedEndpointCount: 0,
		}, nil
	}
	if err != nil {
		return zero, fmt.Errorf("lock custom domain: %w", err)
	}

	pinned, err := networkingressrepo.New(tx).HasActiveNetworkIngressForCustomDomain(ctx, networkingressrepo.HasActiveNetworkIngressForCustomDomainParams{
		OrganizationID: organizationID,
		CustomDomainID: uuid.NullUUID{UUID: domain.ID, Valid: true},
	})
	if err != nil {
		return zero, fmt.Errorf("check custom domain network ingress pin: %w", err)
	}
	if pinned {
		return zero, ErrCustomDomainPinned
	}

	needsReconcile := domain.Verified ||
		domain.Activated ||
		(domain.IngressName.Valid && domain.IngressName.String != "") ||
		(domain.CertSecretName.Valid && domain.CertSecretName.String != "")
	if needsReconcile && !canReconcile {
		return zero, ErrCustomDomainReconcileUnavailable
	}

	routeBefore, err := domainsRepo.GetCustomDomainRouteConfig(ctx, customdomainsrepo.GetCustomDomainRouteConfigParams{
		ID:             domain.ID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return zero, fmt.Errorf("load custom domain route config: %w", err)
	}
	beforeView := mv.BuildCustomDomainView(domain, false, routeBefore.RootMcpEndpointID)

	deletedEndpoints, err := mcpendpointsrepo.New(tx).SoftDeleteMCPEndpointsByCustomDomainID(ctx, domain.ID)
	if err != nil {
		return zero, fmt.Errorf("soft-delete child mcp endpoints: %w", err)
	}
	for _, endpoint := range deletedEndpoints {
		if err := auditLogger.LogMcpEndpointDelete(ctx, tx, audit.LogMcpEndpointDeleteEvent{
			OrganizationID:   organizationID,
			ProjectID:        endpoint.ProjectID,
			Actor:            actor,
			ActorDisplayName: actorDisplayName,
			ActorSlug:        nil,
			McpEndpointURN:   urn.NewMcpEndpoint(endpoint.ID),
			Slug:             endpoint.Slug,
		}); err != nil {
			return zero, fmt.Errorf("log child mcp endpoint deletion: %w", err)
		}
	}

	if needsReconcile && (domain.ProvisionerKind == "" || domain.ProvisionerKind == string(k8s.ProvisionerKindIngress)) {
		if resourceName, secretName, nameErr := k8s.ResourceNamesForBinding(domain.Domain, domain.IngressName.String); nameErr == nil {
			if rows, err := domainsRepo.EnsureCustomDomainResourceNames(ctx, customdomainsrepo.EnsureCustomDomainResourceNamesParams{
				IngressName:    conv.ToPGText(resourceName),
				CertSecretName: conv.ToPGText(secretName),
				ID:             domain.ID,
				OrganizationID: organizationID,
			}); err != nil {
				return zero, fmt.Errorf("checkpoint custom domain resource identity: %w", err)
			} else if rows != 1 {
				return zero, fmt.Errorf("checkpoint custom domain resource identity: expected 1 row, updated %d", rows)
			}
		}
	}

	rows, err := domainsRepo.DeleteCustomDomainByIDAndOrganization(ctx, customdomainsrepo.DeleteCustomDomainByIDAndOrganizationParams{
		ID:             domain.ID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return zero, fmt.Errorf("soft-delete custom domain: %w", err)
	}
	if rows != 1 {
		return zero, ErrCustomDomainNotFound
	}

	if err := auditLogger.LogCustomDomainDelete(ctx, tx, audit.LogCustomDomainDeleteEvent{
		OrganizationID:             organizationID,
		Actor:                      actor,
		ActorDisplayName:           actorDisplayName,
		ActorSlug:                  nil,
		CustomDomainURN:            urn.NewCustomDomain(domain.ID),
		DomainName:                 domain.Domain,
		CustomDomainSnapshotBefore: beforeView,
	}); err != nil {
		return zero, fmt.Errorf("log custom domain deletion: %w", err)
	}

	if len(deletedEndpoints) > 0 {
		if err := publicationRequests.Organization(ctx, tx, organizationID, actor.String()); err != nil {
			return zero, fmt.Errorf("enqueue custom domain publication: %w", err)
		}
	}

	// Without stored names, an Apply interrupted before it stored them can
	// still have left hostname-derived ingresses carrying this row's ID. The
	// tombstone reconcile removes only ingresses annotated with exactly this ID,
	// so it runs whenever reconciliation is available.
	isIngress := domain.ProvisionerKind == "" || domain.ProvisionerKind == string(k8s.ProvisionerKindIngress)
	return DeletedCustomDomain{
		ID:                   domain.ID,
		OrganizationID:       organizationID,
		Domain:               domain.Domain,
		Verified:             domain.Verified,
		Activated:            domain.Activated,
		NeedsReconcile:       needsReconcile || (canReconcile && isIngress),
		DeletedEndpointCount: len(deletedEndpoints),
	}, nil
}

func (s *Service) DeleteCustomDomain(ctx context.Context, payload *gen.DeleteCustomDomainPayload) (*gen.AdminDeleteCustomDomainResult, error) {
	organizationID := strings.TrimSpace(payload.OrganizationID)
	if organizationID == "" {
		return nil, oops.E(oops.CodeBadRequest, errors.New("empty organization_id"), "organization_id is required").LogWarn(ctx, s.logger)
	}
	customDomainID, err := uuid.Parse(payload.CustomDomainID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid custom_domain_id").LogWarn(ctx, s.logger)
	}

	actor, displayName, _ := adminActor(ctx)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin custom domain deletion").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	deleted, err := DeleteCustomDomainTx(ctx, dbtx, s.audit, organizationID, customDomainID, actor, displayName, s.customDomainLifecycle != nil, s.publicationRequests)
	switch {
	case errors.Is(err, ErrCustomDomainNotFound):
		return nil, oops.E(oops.CodeNotFound, err, "custom domain not found").LogWarn(ctx, s.logger)
	case errors.Is(err, ErrCustomDomainPinned):
		return nil, oops.E(oops.CodeConflict, err, "custom domain is pinned by an active network ingress").LogWarn(ctx, s.logger)
	case errors.Is(err, ErrCustomDomainReconcileUnavailable):
		return nil, oops.E(oops.CodeUnavailable, err, "custom domain cleanup reconciliation is unavailable").LogWarn(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "delete custom domain").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit custom domain deletion").LogError(ctx, s.logger)
	}

	reconcileDispatched := false
	if s.customDomainLifecycle != nil {
		if err := s.customDomainLifecycle.TerminateCustomDomainRegistration(ctx, deleted.OrganizationID, deleted.Domain, deleted.ID, "custom domain deleted by staff"); err != nil {
			s.logger.WarnContext(ctx, "terminate custom domain registration workflow", attr.SlogError(err), attr.SlogURLDomain(deleted.Domain))
		}
		if deleted.NeedsReconcile {
			if _, err := s.customDomainLifecycle.ExecuteCustomDomainReconcile(ctx, deleted.ID); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "dispatch custom domain cleanup reconciliation").LogError(ctx, s.logger)
			}
			reconcileDispatched = true
		}
	}

	s.logger.InfoContext(ctx, "staff deleted custom domain",
		attr.SlogOrganizationID(deleted.OrganizationID),
		attr.SlogURLDomain(deleted.Domain),
	)

	return &gen.AdminDeleteCustomDomainResult{
		ID:                   deleted.ID.String(),
		OrganizationID:       deleted.OrganizationID,
		Domain:               deleted.Domain,
		Verified:             deleted.Verified,
		Activated:            deleted.Activated,
		DeletedEndpointCount: deleted.DeletedEndpointCount,
		ReconcileDispatched:  reconcileDispatched,
	}, nil
}

func (s *Service) ListCustomDomains(ctx context.Context, payload *gen.ListCustomDomainsPayload) (*gen.AdminListCustomDomainsResult, error) {
	rows, err := repo.New(s.db).AdminListCustomDomains(ctx, repo.AdminListCustomDomainsParams{
		OrganizationID:   conv.PtrToPGText(payload.OrganizationID),
		DnsRoutingMethod: conv.PtrToPGText(payload.DNSRoutingMethod),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list custom domains").LogError(ctx, s.logger)
	}

	views := make([]*gen.AdminCustomDomain, len(rows))
	for i, row := range rows {
		var dnsTarget *string
		if target, ok := customdomains.DNSTarget(s.customDomainTargetSuffix, row.DnsTargetToken); ok {
			dnsTarget = &target
		}
		healthStatus := conv.FromPGText[string](row.HealthStatus)
		healthIssue := conv.FromPGText[string](row.HealthIssue)
		// A domain an earlier worker disabled for a DNS issue is unverified and
		// unhealthy, and keeps the stored health that explains the disable.
		disabledForHealth := !row.Verified && row.HealthStatus.String == "unhealthy"
		if !disabledForHealth && (!row.DnsCheckedAt.Valid || !row.HealthCheckedAt.Valid || !row.DnsCheckedAt.Time.Equal(row.HealthCheckedAt.Time) || customdomains.IsDNSHealthIssue(customdomains.HealthIssue(row.HealthIssue.String))) {
			healthStatus = new("unknown")
			healthIssue = nil
		}
		views[i] = &gen.AdminCustomDomain{
			ID:                     row.ID.String(),
			OrganizationID:         row.OrganizationID,
			OrganizationName:       row.OrganizationName,
			OrganizationSlug:       row.OrganizationSlug,
			Domain:                 row.Domain,
			Verified:               row.Verified,
			Activated:              row.Activated,
			DNSTargetToken:         conv.FromPGText[string](row.DnsTargetToken),
			DNSTarget:              dnsTarget,
			DNSRoutingMethod:       conv.FromPGText[string](row.DnsRoutingMethod),
			DNSConfigurationStatus: conv.FromPGText[string](row.DnsConfigurationStatus),
			DNSCheckedAt:           conv.PtrEmpty(conv.FromPGTimestamptz(row.DnsCheckedAt)),
			HealthStatus:           healthStatus,
			HealthIssue:            healthIssue,
			HealthCheckedAt:        conv.PtrEmpty(conv.FromPGTimestamptz(row.HealthCheckedAt)),
			CreatedAt:              row.CreatedAt.Time.Format(time.RFC3339),
		}
	}

	return &gen.AdminListCustomDomainsResult{CustomDomains: views}, nil
}
