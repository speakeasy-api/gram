package mcpendpoints_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// foreignDomainCallTimeout bounds each endpoint save while another
// transaction holds the foreign domain's row lock. A save that queues on that
// lock runs into this deadline; a save that skips the row returns at once.
const foreignDomainCallTimeout = 5 * time.Second

// seedForeignCustomDomain inserts a live custom domain owned by an
// organization other than the caller's.
func seedForeignCustomDomain(t *testing.T, ctx context.Context, conn *pgxpool.Pool) uuid.UUID {
	t.Helper()

	domain, err := customdomainsrepo.New(conn).CreateCustomDomain(ctx, customdomainsrepo.CreateCustomDomainParams{
		OrganizationID: "org-" + uuid.NewString(),
		Domain:         "foreign-" + uuid.NewString() + ".example.com",
		IngressName:    pgtype.Text{String: "", Valid: false},
		CertSecretName: pgtype.Text{String: "", Valid: false},
		IpAllowlist:    []string{},
	})
	require.NoError(t, err)
	return domain.ID
}

// holdCustomDomainRowLock takes the domain row lock in an open transaction,
// as the owning organization's own writers do, and keeps it until the test
// ends.
func holdCustomDomainRowLock(t *testing.T, ctx context.Context, conn *pgxpool.Pool, domainID uuid.UUID) {
	t.Helper()

	tx := testenv.BeginTx(t, ctx, conn)
	_, err := customdomainsrepo.New(tx).LockCustomDomainByID(ctx, domainID)
	require.NoError(t, err)
}

// requireShareableError asserts that err is a shareable error and returns it.
func requireShareableError(t *testing.T, err error) *oops.ShareableError {
	t.Helper()

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	return shareable
}

// requireSameShareableError asserts that both errors are invalid-request
// errors with the same code and public message.
func requireSameShareableError(t *testing.T, foreign, missing *oops.ShareableError) {
	t.Helper()

	require.Equal(t, oops.CodeInvalid, foreign.Code)
	require.Equal(t, missing.Code, foreign.Code)
	require.Equal(t, missing.Error(), foreign.Error())
}

func TestCreateMcpEndpoint_ForeignCustomDomainMatchesMissingDomainWithoutLockingIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServerID := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	foreignDomainID := seedForeignCustomDomain(t, ctx, ti.conn)
	holdCustomDomainRowLock(t, ctx, ti.conn, foreignDomainID)

	create := func(domainID uuid.UUID) *oops.ShareableError {
		callCtx, cancel := context.WithTimeout(ctx, foreignDomainCallTimeout)
		defer cancel()
		_, err := ti.service.CreateMcpEndpoint(callCtx, &gen.CreateMcpEndpointPayload{
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
			CustomDomainID:   new(domainID.String()),
			McpServerID:      conv.PtrEmpty(mcpServerID),
			Slug:             types.McpEndpointSlug("scoped-" + uuid.NewString()[:8]),
		})
		return requireShareableError(t, err)
	}

	foreignErr := create(foreignDomainID)
	missingErr := create(uuid.New())
	requireSameShareableError(t, foreignErr, missingErr)
}

func TestUpdateMcpEndpoint_ForeignCustomDomainMatchesMissingDomainWithoutLockingIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServerID := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	created, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		CustomDomainID:   nil,
		McpServerID:      conv.PtrEmpty(mcpServerID),
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-scoped"),
	})
	require.NoError(t, err)

	foreignDomainID := seedForeignCustomDomain(t, ctx, ti.conn)
	holdCustomDomainRowLock(t, ctx, ti.conn, foreignDomainID)

	update := func(domainID uuid.UUID) *oops.ShareableError {
		callCtx, cancel := context.WithTimeout(ctx, foreignDomainCallTimeout)
		defer cancel()
		_, err := ti.service.UpdateMcpEndpoint(callCtx, &gen.UpdateMcpEndpointPayload{
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
			ID:               created.ID,
			CustomDomainID:   new(domainID.String()),
			McpServerID:      conv.PtrEmpty(mcpServerID),
			Slug:             types.McpEndpointSlug("scoped"),
		})
		return requireShareableError(t, err)
	}

	foreignErr := update(foreignDomainID)
	missingErr := update(uuid.New())
	requireSameShareableError(t, foreignErr, missingErr)
}
