package dcr

import (
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// IssuerAttachmentScope is the kind of owner an inbound session issuer is
// attached to. It is the bounded, id-free counterpart of the generated
// user_session_issuers.attachment_scope column, whose values embed the owner's
// id and so must never become a metric dimension.
type IssuerAttachmentScope string

const (
	// IssuerAttachmentScopeProject is an issuer owned by one project.
	IssuerAttachmentScopeProject IssuerAttachmentScope = "project"

	// IssuerAttachmentScopeOrganization is an issuer owned by an organization
	// and shared by all of its projects.
	IssuerAttachmentScopeOrganization IssuerAttachmentScope = "organization"

	// IssuerAttachmentScopeGlobal is a platform issuer owned by neither a
	// project nor an organization.
	IssuerAttachmentScopeGlobal IssuerAttachmentScope = "global"
)

// IssuerAttachmentScopeOf returns the scope of an issuer from its project_id
// and organization_id columns. Project ownership takes precedence over
// organization ownership, matching the generated attachment_scope column.
func IssuerAttachmentScopeOf(projectID uuid.NullUUID, organizationID pgtype.Text) IssuerAttachmentScope {
	switch {
	case projectID.Valid:
		return IssuerAttachmentScopeProject
	case organizationID.Valid:
		return IssuerAttachmentScopeOrganization
	default:
		return IssuerAttachmentScopeGlobal
	}
}
