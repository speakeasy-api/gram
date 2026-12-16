package usersessions

import (
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// OrganizationIssuerCaller names the organization an organization MCP sign-in
// operation acts in and the person its audit entries record, both taken from
// the customer's session.
type OrganizationIssuerCaller struct {
	// OrganizationID is the organization the operation reads and writes.
	OrganizationID string

	// UserID is the acting person's Speakeasy user id.
	UserID string

	// DisplayName names the actor in audit entries.
	DisplayName *string
}

func (c OrganizationIssuerCaller) actor() urn.Principal {
	return urn.NewPrincipal(urn.PrincipalTypeUser, c.UserID)
}

func callerFromAuthContext(authCtx *contextvalues.AuthContext) OrganizationIssuerCaller {
	return OrganizationIssuerCaller{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         authCtx.UserID,
		DisplayName:    authCtx.Email,
	}
}
