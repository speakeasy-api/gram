package admin

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// Every active organization without an organization MCP sign-in gets a shared
// default one, audited, and a second run creates nothing.
func TestCreateDefaultUserSessionIssuersCreatesOnceForEveryOrganization(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{Email: "operator@example.test", OIDCSubject: "staff-subject"})

	now := time.Now().UTC()
	orgIDs := []string{"org_default_issuer_a", "org_default_issuer_b"}
	for _, orgID := range orgIDs {
		require.NoError(t, testrepo.New(conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
			ID: orgID, Name: orgID, Slug: orgID, GramAccountType: "enterprise",
			FreeTrialStartedAt: conv.ToPGTimestamptz(now), FreeTrialEndsAt: conv.ToPGTimestamptz(now.Add(14 * 24 * time.Hour)),
		}))
		tx := testenv.BeginTx(t, ctx, conn)
		require.NoError(t, productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, orgID))
		require.NoError(t, tx.Commit(ctx))
	}

	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	count, err := svc.CountOrganizationsWithoutUserSessionIssuer(ctx, &gen.CountOrganizationsWithoutUserSessionIssuerPayload{})
	require.NoError(t, err)
	require.GreaterOrEqual(t, count.Count, int64(len(orgIDs)))

	runAll := func() (created int) {
		var cursor *string
		for {
			res, err := svc.CreateDefaultUserSessionIssuers(ctx, &gen.CreateDefaultUserSessionIssuersPayload{Cursor: cursor})
			require.NoError(t, err)
			require.Empty(t, res.Failures)
			created += res.Created
			if res.NextCursor == nil {
				return created
			}
			cursor = res.NextCursor
		}
	}

	created := runAll()
	require.GreaterOrEqual(t, created, len(orgIDs))
	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before+int64(created), after)

	for _, orgID := range orgIDs {
		rows, err := usersessionsrepo.New(conn).ListOrganizationUserSessionIssuers(ctx, usersessionsrepo.ListOrganizationUserSessionIssuersParams{
			OrganizationID:         orgID,
			IncludeOrganizational:  true,
			IncludeProjectSpecific: false,
			Cursor:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			LimitValue:             10,
		})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		issuer := rows[0].UserSessionIssuer
		require.Equal(t, "default", issuer.Slug)
		require.True(t, authserver.IssuerInSharedMode(issuer))
		require.False(t, issuer.UseAuthenticationHost)
	}

	require.Zero(t, runAll())
}
