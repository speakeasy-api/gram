package orgstatus_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgstatus"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newOrganization(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	organizationID := "org-" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:             organizationID,
		Name:           "Test organization",
		Slug:           organizationID,
		WorkosID:       pgtype.Text{String: "", Valid: false},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	return conn, organizationID
}

func TestRequireEnabled_PassesEnabledOrganization(t *testing.T) {
	t.Parallel()

	conn, organizationID := newOrganization(t)

	require.NoError(t, orgstatus.RequireEnabled(t.Context(), testenv.NewLogger(t), conn, "test", organizationID))
}

func TestRequireEnabled_RefusesDisabledOrganization(t *testing.T) {
	t.Parallel()

	conn, organizationID := newOrganization(t)

	rows, err := adminrepo.New(conn).AdminDisableOrganization(t.Context(), organizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	err = orgstatus.RequireEnabled(t.Context(), testenv.NewLogger(t), conn, "test", organizationID)
	require.ErrorIs(t, err, orgstatus.ErrDisabled)
}

func TestRequireEnabled_PassesOrganizationEnabledAgain(t *testing.T) {
	t.Parallel()

	conn, organizationID := newOrganization(t)

	_, err := adminrepo.New(conn).AdminDisableOrganization(t.Context(), organizationID)
	require.NoError(t, err)
	require.ErrorIs(t, orgstatus.RequireEnabled(t.Context(), testenv.NewLogger(t), conn, "test", organizationID), orgstatus.ErrDisabled)

	rows, err := adminrepo.New(conn).AdminEnableOrganization(t.Context(), organizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	require.NoError(t, orgstatus.RequireEnabled(t.Context(), testenv.NewLogger(t), conn, "test", organizationID))
}

// An organization with no metadata row cannot have been disabled.
func TestRequireEnabled_PassesOrganizationWithoutMetadata(t *testing.T) {
	t.Parallel()

	conn, _ := newOrganization(t)

	require.NoError(t, orgstatus.RequireEnabled(t.Context(), testenv.NewLogger(t), conn, "test", "org-"+uuid.NewString()))
}
