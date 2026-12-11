// Package serverissuer resolves the user_session_issuer a new MCP server or
// gateway signs in through when its caller names none. It depends only on the
// issuer table, so any package that creates servers can use it.
package serverissuer

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// organizationDefaultProbeLimit reads one row past a sole issuer, which is
// enough to tell one organization issuer from several.
const organizationDefaultProbeLimit = 2

// ErrNoOrganizationIssuer refuses a server that names no issuer in an
// organization that has no organization-owned issuer for it to take.
var ErrNoOrganizationIssuer = errors.New("this organization needs an organization MCP sign-in before it can add MCP servers or gateways: ask an organization admin to create one in the organization's MCP sign-in settings, then try again")

// ErrSeveralOrganizationIssuers refuses a server that names no issuer in an
// organization with several organization-owned issuers, since none of them is
// the default.
var ErrSeveralOrganizationIssuers = errors.New("this organization has several organization MCP sign-ins, so none is used by default: ask an organization admin to consolidate them into one")

// ErrMissingOrganizationIssuer matches both refusals, for callers that map
// them to one response.
var ErrMissingOrganizationIssuer = errors.New("organization MCP sign-in required")

type missingOrganizationIssuerError struct{ reason error }

func (e missingOrganizationIssuerError) Error() string { return e.reason.Error() }

func (e missingOrganizationIssuerError) Is(target error) bool {
	return target == ErrMissingOrganizationIssuer || target == e.reason
}

// OrganizationDefault returns the issuer a server takes when its caller names
// none: the organization's sole organization-owned issuer. With none or
// several it refuses with ErrNoOrganizationIssuer or
// ErrSeveralOrganizationIssuers, which match ErrMissingOrganizationIssuer, and
// never mints. The caller must validate and lock the returned issuer as it
// would one its caller named.
func OrganizationDefault(ctx context.Context, dbtx usersessionsrepo.DBTX, organizationID string) (uuid.UUID, error) {
	ids, err := usersessionsrepo.New(dbtx).ListLiveOrganizationUserSessionIssuerIDs(ctx, usersessionsrepo.ListLiveOrganizationUserSessionIssuerIDsParams{
		OrganizationID: organizationID,
		LimitValue:     organizationDefaultProbeLimit,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("list organization issuers: %w", err)
	}
	switch len(ids) {
	case 0:
		return uuid.Nil, missingOrganizationIssuerError{reason: ErrNoOrganizationIssuer}
	case 1:
		return ids[0], nil
	default:
		return uuid.Nil, missingOrganizationIssuerError{reason: ErrSeveralOrganizationIssuers}
	}
}
