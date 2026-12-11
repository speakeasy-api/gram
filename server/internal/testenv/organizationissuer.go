package testenv

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// organizationIssuerProbeLimit reads one row past a sole issuer, which is
// enough to tell one organization issuer from several.
const organizationIssuerProbeLimit = 2

// EnsureOrganizationIssuer gives a test organization the one organization MCP
// sign-in every new organization gets, which new MCP servers and gateways sign
// in through when none is named. It does nothing when the organization already
// has one.
func EnsureOrganizationIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) {
	t.Helper()

	queries := usersessionsrepo.New(conn)
	existing, err := queries.ListLiveOrganizationUserSessionIssuerIDs(ctx, usersessionsrepo.ListLiveOrganizationUserSessionIssuerIDsParams{
		OrganizationID: organizationID,
		LimitValue:     1,
	})
	require.NoError(t, err)
	if len(existing) > 0 {
		return
	}
	_, err = queries.CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:                  conv.ToPGText(organizationID),
		Slug:                            "default",
		AuthnChallengeMode:              "interactive",
		SessionDuration:                 pgtype.Interval{Microseconds: (time.Duration(sessionlimits.DefaultIssuerMaximumHours) * time.Hour).Microseconds(), Days: 0, Months: 0, Valid: true},
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: sessionlimits.DefaultIssuerInactivitySeconds, Valid: true},
		AllowedRedirectHosts:            nil,
		TrustedRemoteSessionIssuerID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TrustedRemoteSessionClientID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		AuthorizationServerMode:         conv.ToPGText(string(authserver.ModeShared)),
		UseAuthenticationHost:           pgtype.Bool{Bool: false, Valid: true},
	})
	require.NoError(t, err)
}

// OrganizationIssuerID returns the organization MCP sign-in that
// EnsureOrganizationIssuer gives a test organization, and fails the test unless it
// is the organization's only one.
func OrganizationIssuerID(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()

	ids, err := usersessionsrepo.New(conn).ListLiveOrganizationUserSessionIssuerIDs(ctx, usersessionsrepo.ListLiveOrganizationUserSessionIssuerIDsParams{
		OrganizationID: organizationID,
		LimitValue:     organizationIssuerProbeLimit,
	})
	require.NoError(t, err)
	require.Len(t, ids, 1, "the test organization should have exactly one organization MCP sign-in")
	return ids[0]
}

// RemoveOrganizationIssuer deletes the organization MCP sign-in that
// EnsureOrganizationIssuer gives a test organization, for tests of an organization
// that has none.
func RemoveOrganizationIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) {
	t.Helper()

	_, err := usersessionsrepo.New(conn).DeleteOrganizationUserSessionIssuer(ctx, usersessionsrepo.DeleteOrganizationUserSessionIssuerParams{
		ID:             OrganizationIssuerID(t, ctx, conn, organizationID),
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
}
