package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/temporal"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// verificationSystemActorID attributes automatic pending-claim expiry and
	// competing-claim eviction performed by custom-domain verification.
	verificationSystemActorID          = "custom-domain-verification"
	verificationSystemActorDisplayName = "Custom Domain Verification"
)

// ErrTypeDNSNotFound is retained for its historical value: older workflow
// histories carry non-retryable application errors with this type. Verification
// reports missing or mismatched ownership TXT records as dns_pending so the
// workflow can wait out propagation. DNS routing does not gate verification.
const ErrTypeDNSNotFound = "CustomDomainDNSNotFound"

// ErrTypeCustomDomainInvalid tags non-retryable failures: malformed or
// prohibited domains, and rows that vanished or changed hands while the
// long-lived verification workflow was pending.
const ErrTypeCustomDomainInvalid = "CustomDomainInvalid"

func newCustomDomainInvalidError(ctx context.Context, logger *slog.Logger, cause error, message string) error {
	return temporal.NewNonRetryableApplicationError(message, ErrTypeCustomDomainInvalid,
		oops.E(oops.CodeBadRequest, cause, "%s", message).LogError(ctx, logger))
}

// VerifyCustomDomainStatus is the structured outcome of one verification pass.
type VerifyCustomDomainStatus string

const (
	// VerifyStatusVerified means ownership was proven and persisted.
	VerifyStatusVerified VerifyCustomDomainStatus = "verified"
	// VerifyStatusDNSPending means the ownership TXT record was missing or wrong
	// in a way indistinguishable from in-flight propagation; the workflow
	// should re-check later rather than fail.
	VerifyStatusDNSPending VerifyCustomDomainStatus = "dns_pending"
)

type VerifyCustomDomainResult struct {
	Status VerifyCustomDomainStatus
	// Reason is a short operator-facing note on why verification is pending.
	Reason string
	// RowUpdatedAt carries the database updated_at observed for a pending row
	// so timeout expiry can detect a concurrent reverify request.
	RowUpdatedAt time.Time
}

// ExpirePendingCustomDomainResult reports whether timeout expiry yielded to a
// concurrent reverify request that updated the pending row after the last check.
type ExpirePendingCustomDomainResult struct {
	ReverifyRequested bool
	// RowUpdatedAt carries the locked row updated_at when ReverifyRequested is
	// true so the workflow consumes that generation before granting one pass.
	RowUpdatedAt time.Time
}

type VerifyCustomDomain struct {
	db       *pgxpool.Pool
	logger   *slog.Logger
	audit    *audit.Logger
	resolver dns.Resolver
}

func NewVerifyCustomDomain(logger *slog.Logger, db *pgxpool.Pool, auditLogger *audit.Logger) *VerifyCustomDomain {
	return &VerifyCustomDomain{
		db:       db,
		logger:   logger,
		audit:    auditLogger,
		resolver: dns.NewNetResolver(),
	}
}

// SetResolver replaces the DNS resolver. Intended for testing.
func (d *VerifyCustomDomain) SetResolver(r dns.Resolver) {
	d.resolver = r
}

type VerifyCustomDomainArgs struct {
	OrgID  string
	Domain string
	// CustomDomainID pins verification to the row created by CreateDomain.
	// Zero for workflows scheduled before IDs were threaded through; those
	// fall back to a hostname lookup.
	CustomDomainID uuid.UUID
	CreatedBy      urn.Principal
	CreatedByName  *string
	// ProvisionerKind and IPAllowlist are unused since row creation moved to
	// the registration API; retained for Temporal argument compatibility.
	ProvisionerKind k8s.ProvisionerKind
	IPAllowlist     []string
	// ExpectedUpdatedAt is the last pending-row updated_at observed by the
	// verification loop; ExpirePending yields to a reverify if the row was
	// updated later.
	ExpectedUpdatedAt time.Time
}

// createLegacyDomainRow preserves the pre-v2 contract for workflows started
// by the old registration API, which never created the row itself. Under the
// hostname lock it refuses a hostname verified by another organization, and a
// hostname this organization has a deleted row for.
func (d *VerifyCustomDomain) createLegacyDomainRow(ctx context.Context, args VerifyCustomDomainArgs) (customdomainsRepo.CustomDomain, error) {
	var noRow customdomainsRepo.CustomDomain
	dbtx, err := d.db.Begin(ctx)
	if err != nil {
		return noRow, fmt.Errorf("begin legacy custom domain creation: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	kind := args.ProvisionerKind
	if kind == "" {
		kind = k8s.ProvisionerKindIngress
	}
	ipAllowlist := args.IPAllowlist
	if ipAllowlist == nil {
		ipAllowlist = []string{}
	}
	cdr := customdomainsRepo.New(dbtx)
	if err := cdr.LockCustomDomainName(ctx, args.Domain); err != nil {
		return noRow, fmt.Errorf("lock legacy custom domain name: %w", err)
	}
	if verified, err := cdr.GetCustomDomainByDomain(ctx, args.Domain); err == nil && verified.OrganizationID != args.OrgID {
		return noRow, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain identity mismatch"), "custom domain does not match this registration")
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return noRow, fmt.Errorf("check verified custom domain: %w", err)
	}
	// A deleted row for this organization and hostname is a durable deletion
	// marker: the claim this legacy workflow registered may be that row, so the
	// workflow stops instead of recreating a claim that was deleted.
	deleted, err := cdr.HasDeletedCustomDomainForOrganization(ctx, customdomainsRepo.HasDeletedCustomDomainForOrganizationParams{
		Domain:         args.Domain,
		OrganizationID: args.OrgID,
	})
	if err != nil {
		return noRow, fmt.Errorf("check deleted custom domain: %w", err)
	}
	if deleted {
		return noRow, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain deleted"), "custom domain no longer exists")
	}
	domain, err := cdr.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  args.OrgID,
		Domain:          args.Domain,
		IngressName:     conv.PtrToPGText(nil),
		CertSecretName:  conv.PtrToPGText(nil),
		ProvisionerKind: string(kind),
		IpAllowlist:     ipAllowlist,
	})
	if err != nil {
		return noRow, fmt.Errorf("create legacy custom domain: %w", err)
	}
	if err := d.audit.LogCustomDomainCreate(ctx, dbtx, audit.LogCustomDomainCreateEvent{
		OrganizationID:   args.OrgID,
		Actor:            args.CreatedBy,
		ActorDisplayName: args.CreatedByName,
		ActorSlug:        nil,
		CustomDomainURN:  urn.NewCustomDomain(domain.ID),
		DomainName:       domain.Domain,
	}); err != nil {
		return noRow, fmt.Errorf("log legacy custom domain creation: %w", err)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return noRow, fmt.Errorf("commit legacy custom domain creation: %w", err)
	}
	return domain, nil
}

// Do runs one verification pass. The registration API creates the pending row
// before the workflow starts; this activity only reads it, proves ownership
// via the _gram TXT record, and is the sole writer of verified=true. A row
// that is missing, deleted, or bound to another organization or hostname
// terminates the workflow instead of retrying: the identity this workflow was
// started for no longer exists — except legacy zero-ID workflows, whose row
// this activity still creates.
func (d *VerifyCustomDomain) Do(ctx context.Context, args VerifyCustomDomainArgs) (VerifyCustomDomainResult, error) {
	// Deliberately unmarked. The only audit write reachable from here is the
	// legacy domain creation below, which carries the real user who requested
	// the domain; a blanket system mark would relabel their action as ours.
	// The verification pass itself writes no audit event, so there is nothing
	// here for a system mark to attribute.
	var noResult VerifyCustomDomainResult

	if err := customdomains.ValidateDomainName(args.Domain); err != nil {
		return noResult, newCustomDomainInvalidError(ctx, d.logger, err, err.Error())
	}

	repo := customdomainsRepo.New(d.db)

	var domain customdomainsRepo.CustomDomain
	var err error
	if args.CustomDomainID != uuid.Nil {
		domain, err = repo.GetCustomDomainByID(ctx, args.CustomDomainID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return noResult, newCustomDomainInvalidError(ctx, d.logger, err, "custom domain no longer exists")
		case err != nil:
			return noResult, oops.E(oops.CodeUnexpected, err, "failed to get custom domain").LogError(ctx, d.logger)
		}
	} else {
		// Pre-v2 workflows scheduled without a row ID look up the caller's own
		// row first, reject hostnames verified by another organization, and
		// create a row only when neither exists.
		domain, err = repo.GetCustomDomainByDomainAndOrganization(ctx, customdomainsRepo.GetCustomDomainByDomainAndOrganizationParams{
			Domain:         args.Domain,
			OrganizationID: args.OrgID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			_, verifyErr := repo.GetCustomDomainByDomain(ctx, args.Domain)
			switch {
			case verifyErr == nil:
				return noResult, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain identity mismatch"), "custom domain does not match this registration")
			case errors.Is(verifyErr, pgx.ErrNoRows):
				domain, err = d.createLegacyDomainRow(ctx, args)
			default:
				return noResult, oops.E(oops.CodeUnexpected, verifyErr, "failed to check verified custom domain").LogError(ctx, d.logger)
			}
		}
		if err != nil {
			var appErr *temporal.ApplicationError
			if errors.As(err, &appErr) && appErr.NonRetryable() {
				return noResult, err
			}
			return noResult, oops.E(oops.CodeUnexpected, err, "failed to get custom domain").LogError(ctx, d.logger)
		}
	}

	if domain.OrganizationID != args.OrgID || domain.Domain != args.Domain {
		return noResult, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain identity mismatch"), "custom domain does not match this registration")
	}

	// Pending rows created before token support need a target before setup can finish.
	if !domain.DnsTargetToken.Valid {
		if _, err := customdomains.EnsureDNSTargetToken(ctx, d.db, domain.OrganizationID, domain.ID); err != nil {
			return noResult, fmt.Errorf("ensure custom domain DNS target: %w", err)
		}
	}

	txtName := "_gram." + domain.Domain
	txts, err := d.resolver.LookupTXT(ctx, txtName)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			d.logger.InfoContext(ctx, "custom domain verification TXT record not found, waiting for propagation", attr.SlogURLDomain(domain.Domain), attr.SlogError(err))
			return VerifyCustomDomainResult{Status: VerifyStatusDNSPending, Reason: fmt.Sprintf("TXT record %s not found", txtName), RowUpdatedAt: domain.UpdatedAt.Time}, nil
		}
		return noResult, oops.E(oops.CodeUnexpected, err, "failed to find TXT record for %s", txtName).LogError(ctx, d.logger)
	}
	expectedTXT := fmt.Sprintf("gram-domain-verify=%s,%s", domain.Domain, args.OrgID)
	if !slices.Contains(txts, expectedTXT) {
		// A present-but-wrong value usually means a stale record still cached
		// somewhere on the propagation path, so it is pending, not fatal.
		d.logger.InfoContext(ctx, "custom domain verification TXT record does not match expected value", attr.SlogURLDomain(domain.Domain))
		return VerifyCustomDomainResult{Status: VerifyStatusDNSPending, Reason: fmt.Sprintf("TXT record %s does not match the expected value", txtName), RowUpdatedAt: domain.UpdatedAt.Time}, nil
	}

	// Atomically promote this row to verified and remove competing unverified
	// claims held by other organizations for the same hostname.
	dbtx, err := d.db.Begin(ctx)
	if err != nil {
		return noResult, oops.E(oops.CodeUnexpected, err, "begin custom domain verification commit").LogError(ctx, d.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := customdomainsRepo.New(dbtx)
	if err := txRepo.LockCustomDomainName(ctx, domain.Domain); err != nil {
		return noResult, oops.E(oops.CodeUnexpected, err, "lock custom domain name").LogError(ctx, d.logger)
	}

	locked, err := txRepo.LockCustomDomainByIDAndOrganization(ctx, customdomainsRepo.LockCustomDomainByIDAndOrganizationParams{
		ID:             domain.ID,
		OrganizationID: args.OrgID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return noResult, newCustomDomainInvalidError(ctx, d.logger, err, "custom domain no longer exists")
	}
	if err != nil {
		return noResult, oops.E(oops.CodeUnexpected, err, "lock custom domain for verification").LogError(ctx, d.logger)
	}
	if locked.Domain != args.Domain {
		return noResult, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain identity mismatch"), "custom domain does not match this registration")
	}

	if existingVerified, err := txRepo.GetCustomDomainByDomain(ctx, locked.Domain); err == nil && existingVerified.ID != locked.ID {
		return noResult, newCustomDomainInvalidError(ctx, d.logger, errors.New("custom domain verified by another organization"), "custom domain is already verified by another organization")
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return noResult, oops.E(oops.CodeUnexpected, err, "check verified custom domain").LogError(ctx, d.logger)
	}

	// The only code path allowed to set verified=true; reconciliation
	// consumes it and manages activation only.
	if _, err := txRepo.SetCustomDomainVerified(ctx, locked.ID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return noResult, newCustomDomainInvalidError(ctx, d.logger, err, "custom domain is already verified by another organization")
		}
		return noResult, oops.E(oops.CodeUnexpected, err, "failed to mark custom domain verified").LogError(ctx, d.logger)
	}

	competing, err := txRepo.LockCompetingUnverifiedCustomDomains(ctx, customdomainsRepo.LockCompetingUnverifiedCustomDomainsParams{
		Domain:   locked.Domain,
		WinnerID: locked.ID,
	})
	if err != nil {
		return noResult, oops.E(oops.CodeUnexpected, err, "lock competing unverified custom domains").LogError(ctx, d.logger)
	}
	for _, pending := range competing {
		// A competing claim with stored resource names (provisioned before
		// verification gated Kubernetes writes) is deleted too. Its tombstone
		// keeps the names, and this claim's reconcile removes that binding,
		// scoped to the deleted claim's ID, before it applies its own route.
		if err := d.softDeleteAndAuditPendingClaim(ctx, dbtx, pending, true); err != nil {
			return noResult, oops.E(oops.CodeUnexpected, err, "remove competing custom domain claim").LogError(ctx, d.logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return noResult, oops.E(oops.CodeUnexpected, err, "commit custom domain verification").LogError(ctx, d.logger)
	}

	return VerifyCustomDomainResult{Status: VerifyStatusVerified, Reason: "", RowUpdatedAt: time.Time{}}, nil
}

// ExpirePending soft-deletes an unverified pending custom-domain claim after
// verification times out without touching Kubernetes resources. Verified,
// already-deleted, pinned, provisioned, or zero-ID rows are untouched. When
// ExpectedUpdatedAt is set and the locked row has a newer updated_at, expiry
// yields and reports ReverifyRequested so the workflow runs another check.
func (d *VerifyCustomDomain) ExpirePending(ctx context.Context, args VerifyCustomDomainArgs) (ExpirePendingCustomDomainResult, error) {
	var zero ExpirePendingCustomDomainResult
	if args.CustomDomainID == uuid.Nil {
		return zero, nil
	}

	dbtx, err := d.db.Begin(ctx)
	if err != nil {
		return zero, fmt.Errorf("begin pending custom domain expiry: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := customdomainsRepo.New(dbtx)
	pending, err := txRepo.LockCustomDomainByIDAndOrganization(ctx, customdomainsRepo.LockCustomDomainByIDAndOrganizationParams{
		ID:             args.CustomDomainID,
		OrganizationID: args.OrgID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("lock pending custom domain for expiry: %w", err)
	}
	if pending.Verified || pending.Domain != args.Domain {
		return zero, nil
	}
	if !args.ExpectedUpdatedAt.IsZero() && pending.UpdatedAt.Valid && pending.UpdatedAt.Time.After(args.ExpectedUpdatedAt) {
		return ExpirePendingCustomDomainResult{
			ReverifyRequested: true,
			RowUpdatedAt:      pending.UpdatedAt.Time,
		}, nil
	}

	if err := d.softDeleteAndAuditPendingClaim(ctx, dbtx, pending, false); err != nil {
		return zero, fmt.Errorf("expire pending custom domain: %w", err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return zero, fmt.Errorf("commit pending custom domain expiry: %w", err)
	}
	return zero, nil
}

// softDeleteAndAuditPendingClaim soft-deletes one unverified claim and records
// the audit events. A claim pinned by an active network ingress is kept. A
// claim with stored resource names is kept unless includeProvisioned is set;
// its tombstone then keeps the names for cleanup.
func (d *VerifyCustomDomain) softDeleteAndAuditPendingClaim(ctx context.Context, dbtx pgx.Tx, pending customdomainsRepo.CustomDomain, includeProvisioned bool) error {
	if !includeProvisioned && ((pending.IngressName.Valid && pending.IngressName.String != "") ||
		(pending.CertSecretName.Valid && pending.CertSecretName.String != "")) {
		d.logger.WarnContext(ctx, "skipping automatic deletion of pending custom domain with persisted resource names",
			attr.SlogOrganizationID(pending.OrganizationID),
			attr.SlogURLDomain(pending.Domain),
		)
		return nil
	}

	pinned, err := networkingressrepo.New(dbtx).HasActiveNetworkIngressForCustomDomain(ctx, networkingressrepo.HasActiveNetworkIngressForCustomDomainParams{
		OrganizationID: pending.OrganizationID,
		CustomDomainID: uuid.NullUUID{UUID: pending.ID, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("check pending custom domain network ingress pin: %w", err)
	}
	if pinned {
		d.logger.WarnContext(ctx, "skipping automatic deletion of pending custom domain pinned by active network ingress",
			attr.SlogOrganizationID(pending.OrganizationID),
			attr.SlogURLDomain(pending.Domain),
		)
		return nil
	}

	auditCtx := contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))
	actor := urn.NewPrincipal(urn.PrincipalTypeSystem, verificationSystemActorID)
	actorName := new(verificationSystemActorDisplayName)

	txRepo := customdomainsRepo.New(dbtx)
	routeBefore, err := txRepo.GetCustomDomainRouteConfig(ctx, customdomainsRepo.GetCustomDomainRouteConfigParams{
		ID:             pending.ID,
		OrganizationID: pending.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("load custom domain route config: %w", err)
	}
	beforeView := mv.BuildCustomDomainView(pending, false, routeBefore.RootMcpEndpointID)

	deletedEndpoints, err := mcpendpointsrepo.New(dbtx).SoftDeleteMCPEndpointsByCustomDomainID(ctx, pending.ID)
	if err != nil {
		return fmt.Errorf("soft-delete child mcp endpoints: %w", err)
	}
	for _, endpoint := range deletedEndpoints {
		if err := d.audit.LogMcpEndpointDelete(auditCtx, dbtx, audit.LogMcpEndpointDeleteEvent{
			OrganizationID:   pending.OrganizationID,
			ProjectID:        endpoint.ProjectID,
			Actor:            actor,
			ActorDisplayName: actorName,
			ActorSlug:        nil,
			McpEndpointURN:   urn.NewMcpEndpoint(endpoint.ID),
			Slug:             endpoint.Slug,
		}); err != nil {
			return fmt.Errorf("log child mcp endpoint deletion: %w", err)
		}
	}

	rows, err := txRepo.DeleteCustomDomainByIDAndOrganization(ctx, customdomainsRepo.DeleteCustomDomainByIDAndOrganizationParams{
		ID:             pending.ID,
		OrganizationID: pending.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("soft-delete custom domain: %w", err)
	}
	if rows != 1 {
		return fmt.Errorf("soft-delete custom domain: expected 1 row, updated %d", rows)
	}

	if err := d.audit.LogCustomDomainDelete(auditCtx, dbtx, audit.LogCustomDomainDeleteEvent{
		OrganizationID:             pending.OrganizationID,
		Actor:                      actor,
		ActorDisplayName:           actorName,
		ActorSlug:                  nil,
		CustomDomainURN:            urn.NewCustomDomain(pending.ID),
		DomainName:                 pending.Domain,
		CustomDomainSnapshotBefore: beforeView,
	}); err != nil {
		return fmt.Errorf("log custom domain deletion: %w", err)
	}
	return nil
}
