package admin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

type stubCustomDomainLifecycle struct {
	terminatedIDs     []uuid.UUID
	reconciledIDs     []uuid.UUID
	failNextReconcile bool
}

func (s *stubCustomDomainLifecycle) TerminateCustomDomainRegistration(_ context.Context, _ string, _ string, customDomainID uuid.UUID, _ string) error {
	s.terminatedIDs = append(s.terminatedIDs, customDomainID)
	return nil
}

func (s *stubCustomDomainLifecycle) ExecuteCustomDomainReconcile(_ context.Context, customDomainID uuid.UUID) (client.WorkflowRun, error) {
	if s.failNextReconcile {
		s.failNextReconcile = false
		return nil, errors.New("temporal unavailable")
	}
	s.reconciledIDs = append(s.reconciledIDs, customDomainID)
	return nil, nil
}

func withAdminOperatorContext(ctx context.Context) context.Context {
	return contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{
		SessionID:   "sess-delete-domain",
		OIDCSubject: "sub-delete-domain",
		Email:       "operator@example.com",
		Name:        "Staff Operator",
	})
}

func TestDeleteCustomDomain_DeletesPendingClaimAndDispatchesUnrecordedCleanup(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)
	lifecycle := &stubCustomDomainLifecycle{}
	svc.SetCustomDomainLifecycle(lifecycle)

	seedOrg(t, ctx, conn, orgFixture{id: "org_pending_del", name: "Pending Org", slug: "pending-org"})
	domainID := seedCustomDomain(t, ctx, conn, "org_pending_del", "pending.example.com", false)
	seedCustomDomainRouting(t, ctx, conn, "org_pending_del", domainID, "tokstaffdel01", "")

	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)

	res, err := svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_pending_del",
		CustomDomainID: domainID.String(),
	})
	require.NoError(t, err)
	require.Equal(t, domainID.String(), res.ID)
	require.Equal(t, "org_pending_del", res.OrganizationID)
	require.Equal(t, "pending.example.com", res.Domain)
	require.False(t, res.Verified)
	require.False(t, res.Activated)
	require.Equal(t, 0, res.DeletedEndpointCount)
	require.True(t, res.ReconcileDispatched)

	require.Equal(t, []uuid.UUID{domainID}, lifecycle.terminatedIDs)
	// The tombstone reconcile removes only ingresses carrying this row's ID.
	require.Equal(t, []uuid.UUID{domainID}, lifecycle.reconciledIDs)

	_, err = customdomainsrepo.New(conn).GetCustomDomainByID(ctx, domainID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = customdomainsrepo.New(conn).GetPendingDeletedCustomDomainByOrganization(ctx, "org_pending_del")
	require.ErrorIs(t, err, pgx.ErrNoRows)

	afterDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+1, afterDeletes)

	entry, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, "org_pending_del", entry.OrganizationID)
	require.Equal(t, "sub-delete-domain", entry.ActorID)
	require.Equal(t, string(audit.SurfaceAdmin), *entry.ActingSurface)
	require.Contains(t, string(entry.BeforeSnapshot), "tokstaffdel01")
}

func TestDeleteCustomDomain_DeletesPendingClaimWithoutLifecycle(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)

	seedOrg(t, ctx, conn, orgFixture{id: "org_pending_nolife", name: "No Life", slug: "no-life"})
	domainID := seedCustomDomain(t, ctx, conn, "org_pending_nolife", "nolife.example.com", false)

	res, err := svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_pending_nolife",
		CustomDomainID: domainID.String(),
	})
	require.NoError(t, err)
	require.False(t, res.ReconcileDispatched)

	_, err = customdomainsrepo.New(conn).GetCustomDomainByID(ctx, domainID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestDeleteCustomDomain_DeletesVerifiedDomainAndDispatchesReconcile(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)
	lifecycle := &stubCustomDomainLifecycle{}
	svc.SetCustomDomainLifecycle(lifecycle)

	seedOrg(t, ctx, conn, orgFixture{id: "org_verified_del", name: "Verified Org", slug: "verified-org"})
	domainID := seedCustomDomain(t, ctx, conn, "org_verified_del", "verified.example.com", true)

	proj, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "proj-verified",
		Slug:           "proj-verified",
		OrganizationID: "org_verified_del",
	})
	require.NoError(t, err)
	remote := remotemcptest.SeedServer(t, ctx, conn, remotemcprepo.CreateServerParams{
		ProjectID:     proj.ID,
		TransportType: "streamable-http",
		Url:           "https://remote-verified.example.com/mcp",
	})
	srv, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                uuid.Must(uuid.NewV7()),
		ProjectID:         proj.ID,
		RemoteMcpServerID: uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:        "public",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:       proj.ID,
		CustomDomainID:  uuid.NullUUID{UUID: domainID, Valid: true},
		McpServerID:     uuid.NullUUID{UUID: srv.ID, Valid: true},
		MetaMcpServerID: uuid.NullUUID{},
		Slug:            "ep-verified",
	})
	require.NoError(t, err)

	beforeEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)

	res, err := svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_verified_del",
		CustomDomainID: domainID.String(),
	})
	require.NoError(t, err)
	require.True(t, res.Verified)
	require.True(t, res.Activated)
	require.Equal(t, 1, res.DeletedEndpointCount)
	require.True(t, res.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{domainID}, lifecycle.terminatedIDs)
	require.Equal(t, []uuid.UUID{domainID}, lifecycle.reconciledIDs)

	afterEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.Equal(t, beforeEndpointDeletes+1, afterEndpointDeletes)

	tombstone, err := customdomainsrepo.New(conn).GetPendingDeletedCustomDomainByOrganization(ctx, "org_verified_del")
	require.NoError(t, err)
	require.Equal(t, domainID, tombstone.ID)
}

func TestDeleteCustomDomain_RefusesVerifiedDomainWithoutLifecycle(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)

	seedOrg(t, ctx, conn, orgFixture{id: "org_verified_nolife", name: "Verified No Life", slug: "verified-no-life"})
	domainID := seedCustomDomain(t, ctx, conn, "org_verified_nolife", "verified-nolife.example.com", true)

	_, err := svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_verified_nolife",
		CustomDomainID: domainID.String(),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnavailable, oopsErr.Code)

	got, err := customdomainsrepo.New(conn).GetCustomDomainByID(ctx, domainID)
	require.NoError(t, err)
	require.Equal(t, domainID, got.ID)
}

func TestDeleteCustomDomain_RejectsWrongOrganization(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)

	seedOrg(t, ctx, conn, orgFixture{id: "org_owner_a", name: "Owner A", slug: "owner-a"})
	seedOrg(t, ctx, conn, orgFixture{id: "org_other_b", name: "Other B", slug: "other-b"})
	domainID := seedCustomDomain(t, ctx, conn, "org_owner_a", "owner-a.example.com", false)

	_, err := svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_other_b",
		CustomDomainID: domainID.String(),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)

	got, err := customdomainsrepo.New(conn).GetCustomDomainByID(ctx, domainID)
	require.NoError(t, err)
	require.Equal(t, "org_owner_a", got.OrganizationID)
}

func TestDeleteCustomDomain_RejectsPinnedDomain(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)
	svc.SetCustomDomainLifecycle(&stubCustomDomainLifecycle{})

	seedOrg(t, ctx, conn, orgFixture{id: "org_pinned", name: "Pinned", slug: "pinned"})
	domainID := seedCustomDomain(t, ctx, conn, "org_pinned", "pinned.example.com", true)

	_, err := networkingressrepo.New(conn).CreateNetworkIngress(ctx, networkingressrepo.CreateNetworkIngressParams{
		ID:                     uuid.Must(uuid.NewV7()),
		OrganizationID:         "org_pinned",
		Provider:               "tailscale",
		Hostname:               "pinned-ingress",
		EndpointNamespaceKind:  "custom_domain",
		CustomDomainID:         uuid.NullUUID{UUID: domainID, Valid: true},
		Enabled:                true,
		IdentityRequired:       false,
		AttestorNamespace:      "ns",
		AttestorServiceAccount: "sa",
		ProviderResources:      []byte(`{}`),
		Runtime:                pgtype.Text{String: "gateway", Valid: true},
	})
	require.NoError(t, err)

	_, err = svc.DeleteCustomDomain(ctx, &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_pinned",
		CustomDomainID: domainID.String(),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	got, err := customdomainsrepo.New(conn).GetCustomDomainByID(ctx, domainID)
	require.NoError(t, err)
	require.Equal(t, domainID, got.ID)
}

func TestDeleteCustomDomain_RouteRequiresAuthentication(t *testing.T) {
	t.Parallel()

	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-auth", "operator@example.com")))
	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	for _, body := range []string{
		`{"organization_id":"org_x","custom_domain_id":"` + uuid.NewString() + `"}`,
		`{"custom_domain_id":"not-a-uuid"}`,
		"",
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/customDomains.delete", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, "body %q", body)
	}
}

func TestDeleteCustomDomain_RetryAfterReconcileDispatchFailureRedispatchesWithoutDuplicateAudit(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = withAdminOperatorContext(ctx)
	lifecycle := &stubCustomDomainLifecycle{failNextReconcile: true}
	svc.SetCustomDomainLifecycle(lifecycle)
	svc.SetPublicationRequests(plugins.PublicationRequests{Enabled: true})

	seedOrg(t, ctx, conn, orgFixture{id: "org_retry_del", name: "Retry Org", slug: "retry-org"})
	domainID := seedCustomDomain(t, ctx, conn, "org_retry_del", "retry.example.com", true)
	proj, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Retry Project",
		Slug:           "retry-project",
		OrganizationID: "org_retry_del",
	})
	require.NoError(t, err)
	remote := remotemcptest.SeedServer(t, ctx, conn, remotemcprepo.CreateServerParams{
		ProjectID:     proj.ID,
		TransportType: "streamable-http",
		Url:           "https://retry-remote.example.com/mcp",
	})
	srv, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                uuid.Must(uuid.NewV7()),
		ProjectID:         proj.ID,
		RemoteMcpServerID: uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:        "public",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:       proj.ID,
		CustomDomainID:  uuid.NullUUID{UUID: domainID, Valid: true},
		McpServerID:     uuid.NullUUID{UUID: srv.ID, Valid: true},
		MetaMcpServerID: uuid.NullUUID{},
		Slug:            "retry-ep",
	})
	require.NoError(t, err)

	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)

	payload := &gen.DeleteCustomDomainPayload{
		OrganizationID: "org_retry_del",
		CustomDomainID: domainID.String(),
	}
	_, err = svc.DeleteCustomDomain(ctx, payload)
	require.Error(t, err)
	require.Empty(t, lifecycle.reconciledIDs)

	outboxAfterDelete, err := testrepo.New(conn).ListPublishOutboxRows(ctx)
	require.NoError(t, err)
	pubCountAfterDelete := 0
	for _, row := range outboxAfterDelete {
		if row.OrganizationID == "org_retry_del" && row.Topic == "gram.plugins.v1.OrganizationPublicationRequested" {
			pubCountAfterDelete++
		}
	}
	require.Equal(t, 1, pubCountAfterDelete, "cascading domain endpoints must enqueue organization publication")

	res, err := svc.DeleteCustomDomain(ctx, payload)
	require.NoError(t, err)
	require.True(t, res.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{domainID}, lifecycle.reconciledIDs)

	outboxAfterRetry, err := testrepo.New(conn).ListPublishOutboxRows(ctx)
	require.NoError(t, err)
	pubCountAfterRetry := 0
	for _, row := range outboxAfterRetry {
		if row.OrganizationID == "org_retry_del" && row.Topic == "gram.plugins.v1.OrganizationPublicationRequested" {
			pubCountAfterRetry++
		}
	}
	require.Equal(t, 1, pubCountAfterRetry, "reconcile-only tombstone retry must not enqueue duplicate publication")

	afterDeletes, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+1, afterDeletes, "retry after dispatch failure must not duplicate delete audit events")
}
