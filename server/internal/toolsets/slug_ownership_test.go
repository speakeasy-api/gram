package toolsets_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
)

func TestEnsureGeneratedMcpSlugRejectsLongerOrgPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	longerOrgID := "org_longer_" + uuid.NewString()[:8]
	longerOrgSlug := authCtx.OrganizationSlug + "-corp"
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:             longerOrgID,
		Name:           "Longer Org",
		Slug:           longerOrgSlug,
		WorkosID:       pgtype.Text{String: longerOrgID, Valid: true},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	resolved, err := toolsets.EnsureGeneratedMcpSlugForTest(
		ctx,
		tx,
		testenv.NewLogger(t),
		authCtx.OrganizationSlug,
		authCtx.ActiveOrganizationID,
		*authCtx.ProjectID,
		longerOrgSlug+"-x",
	)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(resolved, authCtx.OrganizationSlug+"-"))
	require.False(t, strings.HasPrefix(resolved, longerOrgSlug+"-"))
	require.NoError(t, tx.Commit(ctx))
}
