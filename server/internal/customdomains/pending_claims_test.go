package customdomains_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/domains"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

func seedOrganization(t *testing.T, ctx context.Context, ti *serviceTestInstance, orgID string) {
	t.Helper()

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgID,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
}

func orgAdminContext(t *testing.T, baseCtx context.Context, orgID, userID, email string) context.Context {
	t.Helper()

	authCtx := &contextvalues.AuthContext{
		ActiveOrganizationID: orgID,
		UserID:               userID,
		Email:                new(email),
		AccountType:          string(billing.TierEnterprise),
	}
	ctx := contextvalues.SetAuthContext(baseCtx, authCtx)
	return authztest.WithExactGrants(t, ctx, authz.Grant{
		Scope:    authz.ScopeOrgAdmin,
		Selector: authz.NewSelector(authz.ScopeOrgAdmin, orgID),
	})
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

func TestCreateDomain_UnverifiedClaimDoesNotBlockAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestCustomDomainsService(t)
	dropLiveHostnameIndexForTest(t, ctx, ti.conn)
	const (
		orgA       = "org_pending_a"
		orgB       = "org_pending_b"
		domainName = "shared-claim.example.com"
	)
	seedOrganization(t, ctx, ti, orgA)
	seedOrganization(t, ctx, ti, orgB)

	ctxA := orgAdminContext(t, ctx, orgA, "user-a", "a@example.com")
	ctxB := orgAdminContext(t, ctx, orgB, "user-b", "b@example.com")

	claimA, err := ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: domainName})
	require.NoError(t, err)
	require.False(t, claimA.Verified)

	claimB, err := ti.service.CreateDomain(ctxB, &gen.CreateDomainPayload{Domain: domainName})
	require.NoError(t, err)
	require.False(t, claimB.Verified)
	require.NotEqual(t, claimA.ID, claimB.ID)

	// Each organization sees its own pending claim.
	rowA, err := ti.repo.GetCustomDomainByOrganization(ctx, orgA)
	require.NoError(t, err)
	require.Equal(t, claimA.ID, rowA.ID.String())

	rowB, err := ti.repo.GetCustomDomainByOrganization(ctx, orgB)
	require.NoError(t, err)
	require.Equal(t, claimB.ID, rowB.ID.String())
}

func TestCreateDomain_UnverifiedClaimConflictsUntilDeletedWithLiveHostnameIndex(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestCustomDomainsService(t)
	const (
		orgA       = "org_live_index_a"
		orgB       = "org_live_index_b"
		domainName = "live-index-claim.example.com"
	)
	seedOrganization(t, ctx, ti, orgA)
	seedOrganization(t, ctx, ti, orgB)

	ctxA := orgAdminContext(t, ctx, orgA, "user-a", "a@example.com")
	ctxB := orgAdminContext(t, ctx, orgB, "user-b", "b@example.com")

	_, err := ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: domainName})
	require.NoError(t, err)

	_, err = ti.service.CreateDomain(ctxB, &gen.CreateDomainPayload{Domain: domainName})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	// Expiry and staff deletion both soft-delete the pending claim.
	require.NoError(t, ti.repo.DeleteCustomDomain(ctx, orgA))
	claimB, err := ti.service.CreateDomain(ctxB, &gen.CreateDomainPayload{Domain: domainName})
	require.NoError(t, err)
	require.Equal(t, orgB, claimB.OrganizationID)
}

func TestCreateDomain_UnverifiedClaimBlocksSameOrganizationFromDifferentDomain(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestCustomDomainsService(t)
	const orgA = "org_single_pending"
	seedOrganization(t, ctx, ti, orgA)

	ctxA := orgAdminContext(t, ctx, orgA, "user-a", "a@example.com")

	_, err := ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: "first.example.com"})
	require.NoError(t, err)

	_, err = ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: "second.example.com"})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	// Re-registering the same hostname by the same organization succeeds as a reverify.
	reverify, err := ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: "first.example.com"})
	require.NoError(t, err)
	require.Equal(t, "first.example.com", reverify.Domain)
}

func TestCreateDomain_VerifiedClaimBlocksAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestCustomDomainsService(t)
	const (
		orgA       = "org_verified_owner"
		orgB       = "org_verified_contender"
		domainName = "verified-owner.example.com"
	)
	seedOrganization(t, ctx, ti, orgA)
	seedOrganization(t, ctx, ti, orgB)

	ctxA := orgAdminContext(t, ctx, orgA, "user-a", "a@example.com")
	ctxB := orgAdminContext(t, ctx, orgB, "user-b", "b@example.com")

	claimA, err := ti.service.CreateDomain(ctxA, &gen.CreateDomainPayload{Domain: domainName})
	require.NoError(t, err)
	_, err = ti.repo.SetCustomDomainVerified(ctx, uuid.MustParse(claimA.ID))
	require.NoError(t, err)

	_, err = ti.service.CreateDomain(ctxB, &gen.CreateDomainPayload{Domain: domainName})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	_, err = ti.repo.GetCustomDomainByOrganization(ctx, orgB)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}
