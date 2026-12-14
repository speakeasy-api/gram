package activities_test

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	customdomainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/dns"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func newPassingDNSResolverConfig(targetCNAME, domain, orgID string) dns.MockResolverConfig {
	return dns.MockResolverConfig{
		LookupCNAMEFunc: func(context.Context, string) (string, error) { return targetCNAME, nil },
		LookupNetIPFunc: func(context.Context, string, string) ([]netip.Addr, error) { return nil, fmt.Errorf("no A record") },
		LookupTXTFunc: func(context.Context, string) ([]string, error) {
			return []string{fmt.Sprintf("gram-domain-verify=%s,%s", domain, orgID)}, nil
		},
	}
}

type testInstance struct {
	conn     *pgxpool.Pool
	repo     *customdomainsRepo.Queries
	resolver dns.Resolver
}

const testTargetCNAME = "target.gram.ai."

func newTestInstance(t *testing.T, orgID, domain string) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()

	conn, err := infra.CloneTestDatabase(t, "verify_domain_test")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	return ctx, &testInstance{
		conn:     conn,
		repo:     customdomainsRepo.New(conn),
		resolver: dns.NewMockResolver(newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)),
	}
}

func newActivity(t *testing.T, ti *testInstance) *activities.VerifyCustomDomain {
	t.Helper()

	logger := testenv.NewLogger(t)
	activity := activities.NewVerifyCustomDomain(logger, ti.conn, audit.NewLogger())
	activity.SetResolver(ti.resolver)

	return activity
}

// dropLiveHostnameIndexForTest removes the index that allows one live row per
// hostname. A later migration drops it; until then, tests of concurrent pending
// claims remove it from their private database clone.
func dropLiveHostnameIndexForTest(t *testing.T, ctx context.Context, conn *pgxpool.Pool) {
	t.Helper()
	//nolint:glint // notestingrawsql: schema-only rollout simulation in a private test database; never expose destructive DDL through production SQLc methods.
	_, err := conn.Exec(ctx, `DROP INDEX IF EXISTS custom_domains_domain_key`)
	require.NoError(t, err)
}

func createDomainRow(t *testing.T, ctx context.Context, ti *testInstance, orgID, domain string) customdomainsRepo.CustomDomain {
	t.Helper()

	row, err := ti.repo.CreateCustomDomain(ctx, customdomainsRepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		IngressName:     pgtype.Text{},
		CertSecretName:  pgtype.Text{},
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	return row
}

func TestVerifyCustomDomain_VerifiesAndPersists(t *testing.T) {
	t.Parallel()

	const orgID = "org-verify-persist"
	const domain = "verify-persist.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)

	got, err := ti.repo.GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.True(t, got.Verified, "TXT success must persist verified=true")
	require.False(t, got.Activated, "verification must not activate the domain")
}

func TestVerifyCustomDomain_MissingRowTerminates(t *testing.T) {
	t.Parallel()

	const orgID = "org-missing-row"
	const domain = "missing-row.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  uuid.Must(uuid.NewV7()),
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)

	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, activities.ErrTypeCustomDomainInvalid, appErr.Type())
	require.True(t, appErr.NonRetryable(), "a vanished row must terminate the workflow")
}

func TestVerifyCustomDomain_DeletedRowTerminates(t *testing.T) {
	t.Parallel()

	const orgID = "org-deleted-row"
	const domain = "deleted-row.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	require.NoError(t, ti.repo.DeleteCustomDomain(ctx, orgID))
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)

	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, activities.ErrTypeCustomDomainInvalid, appErr.Type())
	require.True(t, appErr.NonRetryable())
}

func TestVerifyCustomDomain_HostnameReuseTerminatesStaleWorkflow(t *testing.T) {
	t.Parallel()

	const orgID = "org-hostname-reuse"
	const domain = "hostname-reuse.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// The stale workflow's row was deleted and the hostname re-registered
	// under a new row; the stale workflow still carries the old row's ID.
	stale := createDomainRow(t, ctx, ti, orgID, domain)
	require.NoError(t, ti.repo.DeleteCustomDomain(ctx, orgID))
	successor := createDomainRow(t, ctx, ti, orgID, domain)
	require.NotEqual(t, stale.ID, successor.ID)

	activity := newActivity(t, ti)
	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  stale.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)

	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.True(t, appErr.NonRetryable())

	got, err := ti.repo.GetCustomDomainByID(ctx, successor.ID)
	require.NoError(t, err)
	require.False(t, got.Verified, "the successor row must not be verified by the stale workflow")
}

func TestVerifyCustomDomain_LegacyArgsWithoutIDCreateMissingRow(t *testing.T) {
	t.Parallel()

	const orgID = "org-legacy-create"
	const domain = "legacy-create.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	activity := newActivity(t, ti)

	// Workflows started by the pre-v2 API rely on this activity to create the
	// row; a missing row on the zero-ID path is creation, not termination.
	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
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

	got, err := ti.repo.GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.Equal(t, orgID, got.OrganizationID)
	require.True(t, got.Verified)
}

func TestVerifyCustomDomain_LegacyArgsWithoutIDVerifyByHostname(t *testing.T) {
	t.Parallel()

	const orgID = "org-legacy-args"
	const domain = "legacy-args.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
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

func TestVerifyCustomDomain_ExistingDomainDifferentOrg(t *testing.T) {
	t.Parallel()

	const ownerOrg = "org-owner"
	const otherOrg = "org-other"
	const domain = "owned.example.com"
	ctx, ti := newTestInstance(t, otherOrg, domain)
	row := createDomainRow(t, ctx, ti, ownerOrg, domain)
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           otherOrg,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "custom domain does not match this registration")

	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.True(t, appErr.NonRetryable())
}

func TestVerifyCustomDomain_TransientDBError(t *testing.T) {
	t.Parallel()

	const orgID = "org-transient"
	const domain = "transient.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	activity := newActivity(t, ti)

	// Close the pool to simulate a transient DB error during the row lookup.
	ti.conn.Close()

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)

	var appErr *temporal.ApplicationError
	if fmt.Sprintf("%T", err) == "*temporal.ApplicationError" {
		require.ErrorAs(t, err, &appErr)
		require.False(t, appErr.NonRetryable(), "infrastructure failures must stay retryable")
	}
}

func TestVerifyCustomDomain_InvalidDomain(t *testing.T) {
	t.Parallel()

	const orgID = "org-invalid"
	ctx, ti := newTestInstance(t, orgID, "x.example.com")
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          "not a valid domain!!!",
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "domain is invalid")

	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.True(t, appErr.NonRetryable())
}

func TestVerifyCustomDomain_ProhibitedDomain(t *testing.T) {
	t.Parallel()

	const orgID = "org-prohibited"
	ctx, ti := newTestInstance(t, orgID, "x.example.com")
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          "docs.getgram.ai",
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "prohibited")
}

func TestVerifyCustomDomain_CNAMEMismatchProceedsToOwnership(t *testing.T) {
	t.Parallel()

	const orgID = "org-cname-mismatch"
	const domain = "cname-mismatch.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// A CNAME pointing elsewhere is advisory (proxied/CDN setups do this);
	// the TXT ownership record decides verification.
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupCNAMEFunc = func(context.Context, string) (string, error) { return "wrong.target.com.", nil }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_TXTRecordMismatchIsPending(t *testing.T) {
	t.Parallel()

	const orgID = "org-txt-mismatch"
	const domain = "txt-mismatch.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// A wrong TXT value is indistinguishable from a stale record still
	// propagating, so the pass reports pending instead of failing.
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupTXTFunc = func(context.Context, string) ([]string, error) { return []string{"wrong-value"}, nil }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusDNSPending, result.Status)
	require.Contains(t, result.Reason, "TXT record")

	got, err := ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.NoError(t, err)
	require.False(t, got.Verified)
}

func TestVerifyCustomDomain_DNSLookupFailsNoARecord(t *testing.T) {
	t.Parallel()

	const orgID = "org-dns-fail"
	const domain = "dns-fail.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// CNAME fails and the address lookup errors in a non-NXDOMAIN way.
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupCNAMEFunc = func(context.Context, string) (string, error) { return "", fmt.Errorf("no CNAME") }
	cfg.LookupNetIPFunc = func(context.Context, string, string) ([]netip.Addr, error) { return nil, fmt.Errorf("no A record") }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_CNAMEFailsButARecordExists(t *testing.T) {
	t.Parallel()

	const orgID = "org-a-record"
	const domain = "a-record.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// Both hosts resolve to the same A record, so verification can fall back after CNAME fails.
	ti.resolver = dns.NewMockResolver(dns.MockResolverConfig{
		LookupCNAMEFunc: func(context.Context, string) (string, error) { return "", fmt.Errorf("no CNAME") },
		LookupNetIPFunc: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.2.3.4")}, nil
		},
		LookupTXTFunc: func(context.Context, string) ([]string, error) {
			return []string{fmt.Sprintf("gram-domain-verify=%s,%s", domain, orgID)}, nil
		},
	})

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_ApexMatchesConfiguredARecords(t *testing.T) {
	t.Parallel()

	const orgID = "org-apex-configured"
	const domain = "apex-configured.example"
	ctx, ti := newTestInstance(t, orgID, domain)

	// The apex resolves straight to the configured static ingress IP; the
	// CNAME target itself does not resolve at all. Verification must not
	// depend on live resolution of the CNAME target when static IPs match.
	ti.resolver = dns.NewMockResolver(dns.MockResolverConfig{
		LookupCNAMEFunc: func(context.Context, string) (string, error) { return "", fmt.Errorf("no CNAME") },
		LookupNetIPFunc: func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
			if host == domain {
				return []netip.Addr{netip.MustParseAddr("34.127.46.134")}, nil
			}
			return nil, fmt.Errorf("expected target does not resolve")
		},
		LookupTXTFunc: func(context.Context, string) ([]string, error) {
			return []string{fmt.Sprintf("gram-domain-verify=%s,%s", domain, orgID)}, nil
		},
	})

	row := createDomainRow(t, ctx, ti, orgID, domain)
	logger := testenv.NewLogger(t)
	activity := activities.NewVerifyCustomDomain(logger, ti.conn, audit.NewLogger())
	activity.SetResolver(ti.resolver)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_CanonicalNameIsDomainAndARecordMatches(t *testing.T) {
	t.Parallel()

	const orgID = "org-flattened-record"
	const domain = "flattened-record.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	ti.resolver = dns.NewMockResolver(dns.MockResolverConfig{
		LookupCNAMEFunc: func(context.Context, string) (string, error) { return domain + ".", nil },
		LookupNetIPFunc: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.2.3.4")}, nil
		},
		LookupTXTFunc: func(context.Context, string) ([]string, error) {
			return []string{fmt.Sprintf("gram-domain-verify=%s,%s", domain, orgID)}, nil
		},
	})

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)
	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})

	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_CNAMEFailsAndARecordPointsElsewhere(t *testing.T) {
	t.Parallel()

	const orgID = "org-a-record-mismatch"
	const domain = "a-record-mismatch.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	ti.resolver = dns.NewMockResolver(dns.MockResolverConfig{
		LookupCNAMEFunc: func(context.Context, string) (string, error) { return "", fmt.Errorf("no CNAME") },
		LookupNetIPFunc: func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
			if host == domain {
				return []netip.Addr{netip.MustParseAddr("1.2.3.4")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("5.6.7.8")}, nil
		},
		LookupTXTFunc: func(context.Context, string) ([]string, error) {
			return []string{fmt.Sprintf("gram-domain-verify=%s,%s", domain, orgID)}, nil
		},
	})

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)
	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})

	// A records pointing elsewhere (forwarding proxies) are advisory; the TXT
	// ownership record decides verification.
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_SpecialTestDomainAllowed(t *testing.T) {
	t.Parallel()

	const orgID = "org-special"
	const domain = "chat.speakeasy.com"
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	// Should not be rejected as prohibited
	if err != nil {
		require.NotContains(t, err.Error(), "domain is prohibited")
	}
}

func TestVerifyCustomDomain_TXTLookupError(t *testing.T) {
	t.Parallel()

	const orgID = "org-txt-error"
	const domain = "txt-error.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	// TXT lookup fails entirely
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupTXTFunc = func(context.Context, string) ([]string, error) { return nil, fmt.Errorf("DNS timeout") }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	_, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to find TXT record")
}

func TestVerifyCustomDomain_RoutingNXDOMAINDoesNotBlockOwnership(t *testing.T) {
	t.Parallel()

	const orgID = "org-nxdomain-cname"
	const domain = "nxdomain-cname.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	nxdomain := &net.DNSError{Err: "no such host", Name: domain, IsNotFound: true}
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupCNAMEFunc = func(context.Context, string) (string, error) { return "", nxdomain }
	cfg.LookupNetIPFunc = func(context.Context, string, string) ([]netip.Addr, error) { return nil, nxdomain }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err, "NXDOMAIN is in-flight propagation, not a failure")
	require.Equal(t, activities.VerifyStatusVerified, result.Status)
}

func TestVerifyCustomDomain_NXDOMAINOnTXTIsPending(t *testing.T) {
	t.Parallel()

	const orgID = "org-nxdomain-txt"
	const domain = "nxdomain-txt.example.com"
	ctx, ti := newTestInstance(t, orgID, domain)

	txtName := "_gram." + domain
	nxdomain := &net.DNSError{Err: "no such host", Name: txtName, IsNotFound: true}
	cfg := newPassingDNSResolverConfig(testTargetCNAME, domain, orgID)
	cfg.LookupTXTFunc = func(context.Context, string) ([]string, error) { return nil, nxdomain }
	ti.resolver = dns.NewMockResolver(cfg)

	row := createDomainRow(t, ctx, ti, orgID, domain)
	activity := newActivity(t, ti)

	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusDNSPending, result.Status)
	require.Contains(t, result.Reason, txtName)

	got, err := ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.NoError(t, err)
	require.False(t, got.Verified)
}

// Verify ErrNoRows is what sqlc returns for missing rows (sanity check).
func TestGetCustomDomainByDomain_ReturnsErrNoRows(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestInstance(t, "org-sanity", "x.example.com")

	_, err := ti.repo.GetCustomDomainByDomain(ctx, "nonexistent.example.com")
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestVerifyCustomDomain_EvictsCompetingPendingClaim(t *testing.T) {
	t.Parallel()

	const (
		orgA   = "org-competing-a"
		orgB   = "org-competing-b"
		domain = "contested.example.com"
	)
	ctx, ti := newTestInstance(t, orgB, domain)
	dropLiveHostnameIndexForTest(t, ctx, ti.conn)
	_, err := orgRepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgA,
		Name:        orgA,
		Slug:        orgA,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	rowA := createDomainRow(t, ctx, ti, orgA, domain)
	_, err = ti.repo.AssignCustomDomainDNSTargetToken(ctx, customdomainsRepo.AssignCustomDomainDNSTargetTokenParams{
		DnsTargetToken: "tokcompetinga1",
		ID:             rowA.ID,
		OrganizationID: orgA,
	})
	require.NoError(t, err)

	projA, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "proj-a",
		Slug:           "proj-a",
		OrganizationID: orgA,
	})
	require.NoError(t, err)
	remoteA := remotemcptest.SeedServer(t, ctx, ti.conn, remotemcprepo.CreateServerParams{
		ProjectID:     projA.ID,
		TransportType: "streamable-http",
		Url:           "https://remote-a.example.com/mcp",
	})
	srvA, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                uuid.Must(uuid.NewV7()),
		ProjectID:         projA.ID,
		RemoteMcpServerID: uuid.NullUUID{UUID: remoteA.ID, Valid: true},
		Visibility:        "public",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:       projA.ID,
		CustomDomainID:  uuid.NullUUID{UUID: rowA.ID, Valid: true},
		McpServerID:     uuid.NullUUID{UUID: srvA.ID, Valid: true},
		MetaMcpServerID: uuid.NullUUID{},
		Slug:            "ep-a",
	})
	require.NoError(t, err)

	rowB := createDomainRow(t, ctx, ti, orgB, domain)
	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	beforeEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)

	activity := newActivity(t, ti)
	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgB,
		Domain:          domain,
		CustomDomainID:  rowB.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-b"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)

	verifiedOwner, err := ti.repo.GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.Equal(t, rowB.ID, verifiedOwner.ID)
	require.Equal(t, orgB, verifiedOwner.OrganizationID)
	require.True(t, verifiedOwner.Verified)

	_, err = ti.repo.GetCustomDomainByOrganization(ctx, orgA)
	require.ErrorIs(t, err, pgx.ErrNoRows, "competing pending claim must be removed after another organization verifies")
	_, err = ti.repo.GetCustomDomainByID(ctx, rowA.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	remainingEndpoints, err := mcpendpointsrepo.New(ti.conn).ListMCPEndpointsByCustomDomainID(ctx, rowA.ID)
	require.NoError(t, err)
	require.Empty(t, remainingEndpoints)

	afterDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+1, afterDeletes)
	afterEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.Equal(t, beforeEndpointDeletes+1, afterEndpointDeletes)

	latestDelete, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, orgA, latestDelete.OrganizationID)
	require.Equal(t, rowA.ID.String(), latestDelete.SubjectID)
	require.NotNil(t, latestDelete.ActingSurface)
	require.Equal(t, string(audit.SurfaceSystem), *latestDelete.ActingSurface)
	require.Contains(t, string(latestDelete.BeforeSnapshot), "tokcompetinga1")
	latestEndpointDelete, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.NotNil(t, latestEndpointDelete.ActingSurface)
	require.Equal(t, string(audit.SurfaceSystem), *latestEndpointDelete.ActingSurface)

	// Organization A's pending workflow terminates non-retryably on its next pass.
	_, err = activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgA,
		Domain:          domain,
		CustomDomainID:  rowA.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, activities.ErrTypeCustomDomainInvalid, appErr.Type())
	require.True(t, appErr.NonRetryable())
}

func TestVerifyCustomDomain_ExpirePendingDeletesUnverifiedClaim(t *testing.T) {
	t.Parallel()

	const (
		orgID  = "org-expire-pending"
		domain = "expire-pending.example.com"
	)
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	_, err := ti.repo.AssignCustomDomainDNSTargetToken(ctx, customdomainsRepo.AssignCustomDomainDNSTargetTokenParams{
		DnsTargetToken: "tokexpire001",
		ID:             row.ID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	proj, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "proj-expire",
		Slug:           "proj-expire",
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	remoteExpire := remotemcptest.SeedServer(t, ctx, ti.conn, remotemcprepo.CreateServerParams{
		ProjectID:     proj.ID,
		TransportType: "streamable-http",
		Url:           "https://remote-expire.example.com/mcp",
	})
	srvExpire, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                uuid.Must(uuid.NewV7()),
		ProjectID:         proj.ID,
		RemoteMcpServerID: uuid.NullUUID{UUID: remoteExpire.ID, Valid: true},
		Visibility:        "public",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:       proj.ID,
		CustomDomainID:  uuid.NullUUID{UUID: row.ID, Valid: true},
		McpServerID:     uuid.NullUUID{UUID: srvExpire.ID, Valid: true},
		MetaMcpServerID: uuid.NullUUID{},
		Slug:            "ep-expire",
	})
	require.NoError(t, err)

	beforeDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	beforeEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)

	activity := newActivity(t, ti)
	args := activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	}
	expireRes, err := activity.ExpirePending(ctx, args)
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)

	_, err = ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = ti.repo.GetCustomDomainByOrganization(ctx, orgID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = ti.repo.GetPendingDeletedCustomDomainByOrganization(ctx, orgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "expired unverified claims must not checkpoint Kubernetes resource names")

	afterDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, beforeDeletes+1, afterDeletes)
	afterEndpointDeletes, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.Equal(t, beforeEndpointDeletes+1, afterEndpointDeletes)

	latestDelete, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.NotNil(t, latestDelete.ActingSurface)
	require.Equal(t, string(audit.SurfaceSystem), *latestDelete.ActingSurface)
	require.Contains(t, string(latestDelete.BeforeSnapshot), "tokexpire001")
	latestEndpointDelete, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionMcpEndpointDelete)
	require.NoError(t, err)
	require.NotNil(t, latestEndpointDelete.ActingSurface)
	require.Equal(t, string(audit.SurfaceSystem), *latestEndpointDelete.ActingSurface)

	// Repeated expiry is idempotent and writes no duplicate audit event.
	expireRes, err = activity.ExpirePending(ctx, args)
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)
	afterRepeat, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, afterDeletes, afterRepeat)
}

func TestVerifyCustomDomain_ExpirePendingSkipsVerifiedDomain(t *testing.T) {
	t.Parallel()

	const (
		orgID  = "org-expire-verified"
		domain = "expire-verified.example.com"
	)
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	_, err := ti.repo.SetCustomDomainVerified(ctx, row.ID)
	require.NoError(t, err)

	activity := newActivity(t, ti)
	expireRes, err := activity.ExpirePending(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)

	got, err := ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.NoError(t, err)
	require.True(t, got.Verified)
}

func TestVerifyCustomDomain_ExpirePendingSkipsZeroID(t *testing.T) {
	t.Parallel()

	const (
		orgID  = "org-expire-zero-id"
		domain = "expire-zero-id.example.com"
	)
	ctx, ti := newTestInstance(t, orgID, domain)
	replacement := createDomainRow(t, ctx, ti, orgID, domain)

	activity := newActivity(t, ti)
	expireRes, err := activity.ExpirePending(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  uuid.Nil,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)

	got, err := ti.repo.GetCustomDomainByID(ctx, replacement.ID)
	require.NoError(t, err)
	require.Equal(t, replacement.ID, got.ID)
}

func TestVerifyCustomDomain_ExpirePendingSkipsProvisionedClaim(t *testing.T) {
	t.Parallel()

	const (
		orgID  = "org-expire-provisioned"
		domain = "expire-provisioned.example.com"
	)
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	_, err := ti.repo.UpdateCustomDomainResourceNames(ctx, customdomainsRepo.UpdateCustomDomainResourceNamesParams{
		IngressName:     pgtype.Text{String: "expire-provisioned-example-com", Valid: true},
		CertSecretName:  pgtype.Text{String: "expire-provisioned-example-com-tls", Valid: true},
		ProvisionerKind: "ingress",
		ID:              row.ID,
	})
	require.NoError(t, err)

	activity := newActivity(t, ti)
	expireRes, err := activity.ExpirePending(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgID,
		Domain:          domain,
		CustomDomainID:  row.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)

	got, err := ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, row.ID, got.ID)
}

func TestVerifyCustomDomain_ExpirePendingYieldsWhenReverifyUpdatedRow(t *testing.T) {
	t.Parallel()

	const (
		orgID  = "org-expire-reverify-race"
		domain = "expire-reverify-race.example.com"
	)
	ctx, ti := newTestInstance(t, orgID, domain)
	row := createDomainRow(t, ctx, ti, orgID, domain)
	observedUpdatedAt := row.UpdatedAt.Time

	// Touching the row under reverify advances updated_at past the last check.
	touched, err := ti.repo.TouchPendingCustomDomainForReverify(ctx, customdomainsRepo.TouchPendingCustomDomainForReverifyParams{
		ID:             row.ID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	require.True(t, touched.UpdatedAt.Time.After(observedUpdatedAt))

	activity := newActivity(t, ti)
	expireRes, err := activity.ExpirePending(ctx, activities.VerifyCustomDomainArgs{
		OrgID:             orgID,
		Domain:            domain,
		CustomDomainID:    row.ID,
		CreatedBy:         urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:     nil,
		ProvisionerKind:   "",
		IPAllowlist:       nil,
		ExpectedUpdatedAt: observedUpdatedAt,
	})
	require.NoError(t, err)
	require.True(t, expireRes.ReverifyRequested)
	require.True(t, expireRes.RowUpdatedAt.Equal(touched.UpdatedAt.Time))

	got, err := ti.repo.GetCustomDomainByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, row.ID, got.ID)
}

func TestVerifyCustomDomain_PreservesPinnedPendingClaimOnExpiryAndEviction(t *testing.T) {
	t.Parallel()

	const (
		orgA   = "org-pinned-a"
		orgB   = "org-pinned-b"
		domain = "pinned-pending.example.com"
	)
	ctx, ti := newTestInstance(t, orgB, domain)
	dropLiveHostnameIndexForTest(t, ctx, ti.conn)
	_, err := orgRepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgA,
		Name:        orgA,
		Slug:        orgA,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	rowA := createDomainRow(t, ctx, ti, orgA, domain)
	_, err = networkingressrepo.New(ti.conn).CreateNetworkIngress(ctx, networkingressrepo.CreateNetworkIngressParams{
		ID:                     uuid.Must(uuid.NewV7()),
		OrganizationID:         orgA,
		Provider:               "tailscale",
		Hostname:               "pinned-pending-ingress",
		EndpointNamespaceKind:  "custom_domain",
		CustomDomainID:         uuid.NullUUID{UUID: rowA.ID, Valid: true},
		Enabled:                true,
		IdentityRequired:       false,
		AttestorNamespace:      "ns",
		AttestorServiceAccount: "sa",
		ProviderResources:      []byte(`{}`),
		Runtime:                pgtype.Text{String: "gateway", Valid: true},
	})
	require.NoError(t, err)

	activity := newActivity(t, ti)

	// Expiry preserves a pending claim pinned by an active network ingress.
	expireRes, err := activity.ExpirePending(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgA,
		Domain:          domain,
		CustomDomainID:  rowA.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-a"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.False(t, expireRes.ReverifyRequested)
	gotA, err := ti.repo.GetCustomDomainByID(ctx, rowA.ID)
	require.NoError(t, err)
	require.Equal(t, rowA.ID, gotA.ID)

	// Competing verification succeeds for org B while preserving org A's pinned row.
	rowB := createDomainRow(t, ctx, ti, orgB, domain)
	result, err := activity.Do(ctx, activities.VerifyCustomDomainArgs{
		OrgID:           orgB,
		Domain:          domain,
		CustomDomainID:  rowB.ID,
		CreatedBy:       urn.NewPrincipal(urn.PrincipalTypeUser, "user-b"),
		CreatedByName:   nil,
		ProvisionerKind: "",
		IPAllowlist:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, activities.VerifyStatusVerified, result.Status)

	verifiedOwner, err := ti.repo.GetCustomDomainByDomain(ctx, domain)
	require.NoError(t, err)
	require.Equal(t, rowB.ID, verifiedOwner.ID)

	gotA, err = ti.repo.GetCustomDomainByID(ctx, rowA.ID)
	require.NoError(t, err)
	require.False(t, gotA.Verified)
}
