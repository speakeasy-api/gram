package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/activity"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/orghost"
)

// CustomDomainHealthCheckMaxAttempts is shared by Temporal and final-attempt detection.
const CustomDomainHealthCheckMaxAttempts = 3

type CustomDomainInfrastructureChecker interface {
	CheckCustomDomainInfrastructure(ctx context.Context, check k8s.CustomDomainInfrastructureCheck) (k8s.CustomDomainInfrastructureHealth, error)
	ListManagedCustomDomainResources(ctx context.Context) ([]k8s.ManagedCustomDomainResource, error)
}

type CustomDomainHealth struct {
	db               *pgxpool.Pool
	logger           *slog.Logger
	infrastructure   CustomDomainInfrastructureChecker
	resolver         dns.Resolver
	expectedTarget   string
	expectedARecords []netip.Addr
	targetSuffix     string
	emails           *email.Service
	orgHosts         *orghost.Resolver
}

type ListCustomDomainsForHealthCheckArgs struct {
	AfterID  uuid.UUID
	PageSize int32
}

type CustomDomainHealthCheckTarget struct {
	ID             uuid.UUID
	OrganizationID string
}

type CheckCustomDomainHealthArgs struct {
	CustomDomainID uuid.UUID
	OrganizationID string
	CheckedAt      time.Time
}

type NotifyCustomDomainUnhealthyArgs struct {
	CustomDomainID uuid.UUID
	OrganizationID string
	Domain         string
	Issue          customdomains.HealthIssue
	CheckedAt      time.Time
}

func NewCustomDomainHealth(logger *slog.Logger, db *pgxpool.Pool, infrastructure CustomDomainInfrastructureChecker, expectedTarget string, expectedARecords []netip.Addr, targetSuffix string, emails *email.Service, orgHosts *orghost.Resolver) *CustomDomainHealth {
	return &CustomDomainHealth{
		db:               db,
		logger:           logger,
		infrastructure:   infrastructure,
		resolver:         dns.NewNetResolver(),
		expectedTarget:   expectedTarget,
		expectedARecords: expectedARecords,
		targetSuffix:     targetSuffix,
		emails:           emails,
		orgHosts:         orgHosts,
	}
}

func (c *CustomDomainHealth) SetResolver(resolver dns.Resolver) {
	c.resolver = resolver
}

func (c *CustomDomainHealth) List(ctx context.Context, args ListCustomDomainsForHealthCheckArgs) ([]CustomDomainHealthCheckTarget, error) {
	domains, err := customdomainsrepo.New(c.db).ListActivatedCustomDomainsForHealthCheck(ctx, customdomainsrepo.ListActivatedCustomDomainsForHealthCheckParams{
		AfterID:   args.AfterID,
		PageLimit: args.PageSize,
	})
	if err != nil {
		return nil, fmt.Errorf("list custom domains for health check: %w", err)
	}
	targets := make([]CustomDomainHealthCheckTarget, 0, len(domains))
	for _, domain := range domains {
		targets = append(targets, CustomDomainHealthCheckTarget{
			ID:             domain.ID,
			OrganizationID: domain.OrganizationID,
		})
	}
	return targets, nil
}

// Check records one domain's DNS observation and infrastructure health and
// returns the unhealthy alert to send, if any. It never deactivates or
// unverifies a domain: TXT proves ownership, and DNS that points elsewhere
// (a domain verified ahead of a migration, a proxy we cannot see through, or
// DNS moved away later) keeps its ingress and certificate until an
// organization administrator deletes the domain.
func (c *CustomDomainHealth) Check(ctx context.Context, args CheckCustomDomainHealthArgs) (NotifyCustomDomainUnhealthyArgs, error) {
	var noNotification NotifyCustomDomainUnhealthyArgs

	repository := customdomainsrepo.New(c.db)
	domain, err := repository.GetCustomDomainByIDAndOrganization(ctx, customdomainsrepo.GetCustomDomainByIDAndOrganizationParams{
		ID:             args.CustomDomainID,
		OrganizationID: args.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return noNotification, nil
	}
	if err != nil {
		return noNotification, fmt.Errorf("get custom domain for health check: %w", err)
	}

	if !domain.Activated || !domain.Verified {
		return noNotification, nil
	}
	token := backfillDNSTargetToken(ctx, c.logger, c.db, domain.OrganizationID, domain.ID, domain.Domain, domain.DnsTargetToken)
	domainTarget, _ := customdomains.DNSTarget(c.targetSuffix, token)
	route, err := repository.GetCustomDomainRouteConfig(ctx, customdomainsrepo.GetCustomDomainRouteConfigParams{
		ID:             domain.ID,
		OrganizationID: domain.OrganizationID,
	})
	if err != nil {
		return noNotification, fmt.Errorf("get custom domain route for health check: %w", err)
	}
	rootResourceName := ""
	wellKnownRootResourceName := ""
	if route.RootMcpEndpointID != uuid.Nil && domain.IngressName.Valid && domain.IngressName.String != "" {
		rootResourceName, err = k8s.RootIngressName(domain.IngressName.String)
		if err != nil {
			return noNotification, fmt.Errorf("derive custom domain root resource name: %w", err)
		}
		wellKnownRootResourceName, err = k8s.WellKnownRootIngressName(domain.IngressName.String)
		if err != nil {
			return noNotification, fmt.Errorf("derive custom domain well-known root resource name: %w", err)
		}
	}

	preserveCertificateExpiry := false

	observation := customdomains.HealthObservation{
		Status:               customdomains.HealthStatusHealthy,
		Issue:                "",
		CertificateExpiresAt: nil,
		DNSConfiguration:     "",
	}
	dnsObservation, dnsErr := customdomains.ObserveDNS(ctx, c.resolver, domain.Domain, customdomains.DNSRoutingTargets{SharedCNAME: c.expectedTarget, DomainTarget: domainTarget, TargetSuffix: c.targetSuffix, ARecords: c.expectedARecords})
	if dnsErr != nil {
		// A transient resolver failure (timeout, SERVFAIL) would otherwise
		// replace the last good observation until the next sweep, so retry and
		// record check_failed only once the retries are spent.
		if !isFinalHealthCheckAttempt(ctx) {
			return noNotification, fmt.Errorf("observe custom domain DNS: %w", dnsErr)
		}
		c.logger.WarnContext(ctx, "custom domain DNS audit incomplete", attr.SlogURLDomain(domain.Domain), attr.SlogError(dnsErr))
	}
	infrastructureHealth, infrastructureErr := c.infrastructure.CheckCustomDomainInfrastructure(ctx, k8s.CustomDomainInfrastructureCheck{
		Domain: domain.Domain, ResourceName: domain.IngressName.String,
		RootResourceName: rootResourceName, WellKnownRootResourceName: wellKnownRootResourceName,
		CertSecretName: domain.CertSecretName.String, ProvisionerKind: k8s.ProvisionerKind(domain.ProvisionerKind),
	})
	observation.DNSConfiguration = dnsObservation.Status
	if infrastructureErr != nil {
		if !isFinalHealthCheckAttempt(ctx) {
			return noNotification, fmt.Errorf("check custom domain infrastructure: %w", infrastructureErr)
		}
		c.logger.WarnContext(ctx, "custom domain infrastructure check failed", attr.SlogURLDomain(domain.Domain), attr.SlogError(infrastructureErr))
		observation.Status = customdomains.HealthStatusUnhealthy
		observation.Issue = customdomains.HealthIssueCheckFailed
		preserveCertificateExpiry = true
	} else {
		observation.CertificateExpiresAt = infrastructureHealth.CertificateExpiresAt
		if infrastructureHealth.Issue != "" {
			observation.Status = customdomains.HealthStatusUnhealthy
			observation.Issue = customdomains.HealthIssue(infrastructureHealth.Issue)
		}
	}

	var notification NotifyCustomDomainUnhealthyArgs
	var next customdomains.HealthState
	if err := pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		repository := customdomainsrepo.New(tx)
		lockedDomain, err := repository.LockCustomDomainByIDAndOrganization(ctx, customdomainsrepo.LockCustomDomainByIDAndOrganizationParams{
			ID:             domain.ID,
			OrganizationID: args.OrganizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock custom domain for health update: %w", err)
		}
		if !lockedDomain.Activated || !lockedDomain.Verified {
			return nil
		}
		current := customDomainHealthState(lockedDomain)
		if preserveCertificateExpiry {
			observation.CertificateExpiresAt = current.CertificateExpiresAt
		}
		next = customdomains.ReconcileHealthState(current, observation, args.CheckedAt)
		switch {
		case customdomains.ShouldNotifyUnhealthyTransition(current, next):
			notification = NotifyCustomDomainUnhealthyArgs{
				CustomDomainID: domain.ID,
				OrganizationID: args.OrganizationID,
				Domain:         domain.Domain,
				Issue:          next.Issue,
				CheckedAt:      args.CheckedAt,
			}
		case customdomains.IsRetryOfUnhealthyTransition(current, args.CheckedAt):
			// A previous attempt committed the transition but died before
			// reporting it; re-emit the same args so the retry returns the same
			// answer. The notify workflow ID and the email idempotency key both
			// derive from CheckedAt, so nothing is delivered twice.
			notification = NotifyCustomDomainUnhealthyArgs{
				CustomDomainID: domain.ID,
				OrganizationID: args.OrganizationID,
				Domain:         domain.Domain,
				Issue:          current.Issue,
				CheckedAt:      args.CheckedAt,
			}
		}
		if current.CheckedAt != nil && !args.CheckedAt.After(*current.CheckedAt) {
			return nil
		}
		_, err = repository.UpdateCustomDomainHealth(ctx, customdomainsrepo.UpdateCustomDomainHealthParams{
			DnsCheckedAt:           conv.ToPGTimestamptz(args.CheckedAt),
			DnsConfigurationStatus: conv.ToPGText(string(dnsObservation.Status)),
			DnsRoutingMethod:       conv.ToPGText(string(dnsObservation.Method)),
			HealthStatus:           conv.ToPGText(string(next.Status)),
			HealthIssue:            conv.ToPGTextEmpty(string(next.Issue)),
			CheckedAt:              conv.ToPGTimestamptz(*next.CheckedAt),
			UnhealthySince:         conv.PtrToPGTimestamptz(next.UnhealthySince),
			CertificateExpiresAt:   conv.PtrToPGTimestamptz(next.CertificateExpiresAt),
			ConsecutiveFailures:    pgtype.Int4{Int32: next.ConsecutiveFailures, Valid: true},
			ID:                     domain.ID,
			OrganizationID:         args.OrganizationID,
		})
		if err != nil {
			return fmt.Errorf("update custom domain health: %w", err)
		}

		return nil
	}); err != nil {
		return noNotification, fmt.Errorf("save custom domain health: %w", err)
	}

	// One line per check keeps the Datadog health breakdown that the dry-run
	// phase established. CheckedAt is nil only when the locked row vanished.
	if next.CheckedAt != nil {
		c.logger.InfoContext(ctx, "observed custom domain health",
			attr.SlogURLDomain(domain.Domain),
			attr.SlogOrganizationID(args.OrganizationID),
			attr.SlogCustomDomainHealthStatus(string(next.Status)),
			attr.SlogCustomDomainHealthIssue(string(next.Issue)),
		)
	}

	return notification, nil
}

// NotifyOrgAdmins returns delivery failures for Temporal retry; recipient keys make retries idempotent.
func (c *CustomDomainHealth) NotifyOrgAdmins(ctx context.Context, args NotifyCustomDomainUnhealthyArgs) error {
	ctx = email.WithQueuedAt(ctx, args.CheckedAt)
	organizationID := args.OrganizationID
	// Suppression is terminal even when the audience is empty or unavailable.
	var eligibilityTemplate email.CustomDomainUnhealthy
	if err := c.emails.CheckEligibility(ctx, organizationID, eligibilityTemplate); err != nil {
		if errors.Is(err, email.ErrSuppressed) {
			email.LogSuppressed(ctx, c.logger, organizationID, eligibilityTemplate, err)
			return nil
		}
		return fmt.Errorf("check custom domain health notification eligibility: %w", err)
	}
	repository := customdomainsrepo.New(c.db)

	organization, err := repository.GetOrganizationForHealthNotification(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("get organization for custom domain health notification: %w", err)
	}
	domainLink := ""
	if siteURL := c.orgHosts.SiteURL(organization.DefaultHost); siteURL != nil {
		domainLink = siteURL.JoinPath(organization.Slug, "domains").String()
	}

	recipients, resolutionErr := authz.ResolveOrganizationAdminEmails(ctx, c.db, organizationID)
	notificationErrors := []error{resolutionErr}
	for _, recipient := range recipients {
		tmpl := email.CustomDomainUnhealthy{
			Email:  recipient,
			Domain: args.Domain,
			IssueMessage: customdomains.HealthIssueMessage(args.Issue, customdomains.DNSRemediation{
				Domain:           args.Domain,
				ExpectedCNAME:    c.expectedTarget,
				ExpectedARecords: customdomains.FormatARecords(c.expectedARecords),
			}),
			DomainLink: domainLink,
		}
		idempotencyKey := recipientEmailIdempotencyKey(recipient, "custom-domain-unhealthy", args.CustomDomainID.String(), strconv.FormatInt(args.CheckedAt.UnixMicro(), 10))
		if err := c.emails.SendIdempotentForOrganization(ctx, organizationID, recipient, idempotencyKey, tmpl); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				return nil
			}
			notificationErrors = append(notificationErrors, fmt.Errorf("send custom domain health notification: %w", err))
		}
	}

	if err := errors.Join(notificationErrors...); err != nil {
		return err
	}
	// Aggregate line only after every recipient resolved cleanly, so a retried
	// activity cannot log a misleading partial count. Addresses stay out of the
	// logs. A zero count is the dead-org signal: nobody holds org:admin, so the
	// alert reached no one.
	c.logger.InfoContext(ctx, "emailed org admins about unhealthy custom domain",
		attr.SlogURLDomain(args.Domain),
		attr.SlogOrganizationID(organizationID),
		attr.SlogCustomDomainHealthIssue(string(args.Issue)),
		attr.SlogCustomDomainNotifyRecipientCount(len(recipients)),
	)
	return nil
}

// FindOrphanResources reports but never deletes unmatched managed resources.
func (c *CustomDomainHealth) FindOrphanResources(ctx context.Context) error {
	resources, err := c.infrastructure.ListManagedCustomDomainResources(ctx)
	if err != nil {
		return fmt.Errorf("list managed custom domain resources: %w", err)
	}
	if len(resources) == 0 {
		return nil
	}

	repository := customdomainsrepo.New(c.db)
	activeResources, err := repository.ListActivatedCustomDomainResources(ctx)
	if err != nil {
		return fmt.Errorf("list activated custom domain resources: %w", err)
	}
	active := make(map[k8s.ManagedCustomDomainResource]struct{}, len(activeResources)*3)
	for _, resource := range activeResources {
		active[k8s.ManagedCustomDomainResource{
			Kind:   k8s.ProvisionerKind(resource.ProvisionerKind),
			Name:   resource.ResourceName,
			Domain: resource.Domain,
		}] = struct{}{}

		if !resource.HasRootMapping || resource.ResourceName == "" {
			continue
		}
		rootName, err := k8s.RootIngressName(resource.ResourceName)
		if err != nil {
			return fmt.Errorf("derive custom domain root resource name for orphan reconciliation: %w", err)
		}
		active[k8s.ManagedCustomDomainResource{
			Kind:   k8s.ProvisionerKindIngress,
			Name:   rootName,
			Domain: resource.Domain,
		}] = struct{}{}
		wellKnownRootName, err := k8s.WellKnownRootIngressName(resource.ResourceName)
		if err != nil {
			return fmt.Errorf("derive custom domain well-known root resource name for orphan reconciliation: %w", err)
		}
		active[k8s.ManagedCustomDomainResource{
			Kind:   k8s.ProvisionerKindIngress,
			Name:   wellKnownRootName,
			Domain: resource.Domain,
		}] = struct{}{}
	}

	cutover, err := c.cutoverResources(ctx, repository)
	if err != nil {
		return err
	}

	var orphans []string
	for _, resource := range resources {
		if _, ok := active[resource]; ok {
			continue
		}
		if _, ok := cutover[resource]; ok {
			c.logger.WarnContext(ctx, "custom domain ingress pending legacy cutover",
				attr.SlogURLDomain(resource.Domain),
				attr.SlogResourceName(fmt.Sprintf("%s/%s", resource.Kind, resource.Name)),
			)
			continue
		}
		c.logger.ErrorContext(ctx, "orphaned custom domain resource: labeled as gram-managed but no live custom domain row",
			attr.SlogURLDomain(resource.Domain),
			attr.SlogResourceName(fmt.Sprintf("%s/%s", resource.Kind, resource.Name)),
		)
		orphans = append(orphans, fmt.Sprintf("%s/%s (domain %q)", resource.Kind, resource.Name, resource.Domain))
	}
	if len(orphans) > 0 {
		return fmt.Errorf("found %d orphaned custom domain resources: %s", len(orphans), strings.Join(orphans, ", "))
	}
	return nil
}

// cutoverResources returns the Ingresses that a live verified Ingress domain
// can hold while the legacy sweep's reconcile moves it to its hostname-derived
// binding: the hashed primary, root and well-known root Ingresses while the
// binding is not activated, and the legacy unhashed ones before their removal. The orphan
// scan logs them instead of reporting them as orphans.
func (c *CustomDomainHealth) cutoverResources(ctx context.Context, repository *customdomainsrepo.Queries) (map[k8s.ManagedCustomDomainResource]struct{}, error) {
	resources := map[k8s.ManagedCustomDomainResource]struct{}{}
	afterID := uuid.Nil
	for {
		rows, err := repository.ListVerifiedCustomDomainsForLegacySweep(ctx, customdomainsrepo.ListVerifiedCustomDomainsForLegacySweepParams{
			AfterID:   afterID,
			PageLimit: 500,
		})
		if err != nil {
			return nil, fmt.Errorf("list verified custom domains for orphan reconciliation: %w", err)
		}
		for _, row := range rows {
			derivedName, err := k8s.SanitizeDomainForK8sName(row.Domain)
			if err != nil || (row.ResourceName != "" && row.ResourceName != derivedName) {
				continue
			}
			legacyNames, err := k8s.LegacyIngressNamesForDomain(row.Domain)
			if err != nil {
				continue
			}
			names := legacyNames
			// An activated binding's hashed Ingresses are covered by the active
			// resource check, including its root mapping.
			if !row.Activated {
				names = append(names, derivedName)
				if rootName, err := k8s.RootIngressName(derivedName); err == nil {
					names = append(names, rootName)
				}
				if wellKnownRootName, err := k8s.WellKnownRootIngressName(derivedName); err == nil {
					names = append(names, wellKnownRootName)
				}
			}
			for _, name := range names {
				resources[k8s.ManagedCustomDomainResource{Kind: k8s.ProvisionerKindIngress, Name: name, Domain: row.Domain}] = struct{}{}
			}
		}
		if len(rows) < 500 {
			return resources, nil
		}
		afterID = rows[len(rows)-1].ID
	}
}

// Infrastructure errors retry until the final attempt, which persists check_failed.
func isFinalHealthCheckAttempt(ctx context.Context) bool {
	if !activity.IsActivity(ctx) {
		return true
	}
	return activity.GetInfo(ctx).Attempt >= CustomDomainHealthCheckMaxAttempts
}

func customDomainHealthState(domain customdomainsrepo.CustomDomain) customdomains.HealthState {
	state := customdomains.HealthState{
		Status:               conv.FromPGTextOrEmpty[customdomains.HealthStatus](domain.HealthStatus),
		Issue:                conv.FromPGTextOrEmpty[customdomains.HealthIssue](domain.HealthIssue),
		CheckedAt:            nil,
		UnhealthySince:       nil,
		CertificateExpiresAt: nil,
		ConsecutiveFailures:  domain.ConsecutiveFailures.Int32,
		DNSConfiguration:     conv.FromPGTextOrEmpty[customdomains.DNSConfigurationStatus](domain.DnsConfigurationStatus),
	}
	if state.Status == "" {
		state.Status = customdomains.HealthStatusUnknown
	}
	if domain.HealthCheckedAt.Valid {
		checkedAt := domain.HealthCheckedAt.Time.UTC()
		state.CheckedAt = &checkedAt
	}
	if domain.UnhealthySince.Valid {
		unhealthySince := domain.UnhealthySince.Time.UTC()
		state.UnhealthySince = &unhealthySince
	}
	if domain.CertificateExpiresAt.Valid {
		expiresAt := domain.CertificateExpiresAt.Time.UTC()
		state.CertificateExpiresAt = &expiresAt
	}
	currentObservation := domain.DnsCheckedAt.Valid && domain.HealthCheckedAt.Valid && domain.DnsCheckedAt.Time.Equal(domain.HealthCheckedAt.Time)
	if customdomains.IsDNSHealthIssue(state.Issue) || (state.Issue == customdomains.HealthIssueCheckFailed && !currentObservation) {
		// Workers that mix DNS into health can preserve newer DNS columns during
		// a rolling upgrade. A check_failed from those workers may also be a DNS
		// failure; neither episode establishes a previous infrastructure alert.
		state.Status = customdomains.HealthStatusUnknown
		state.Issue = ""
		state.UnhealthySince = nil
		state.ConsecutiveFailures = 0
	}
	return state
}
