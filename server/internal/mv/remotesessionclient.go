package mv

import (
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
)

// BuildRemoteSessionClientView renders a remote_session_client API view. The
// user_session_issuer attachments come from the join table via
// userSessionIssuerIDs, never the legacy remote_session_clients column.
//
// Organization-level clients have a null project_id (and a set organization_id);
// project_id serializes as an empty string for them, mirroring
// BuildRemoteSessionIssuerView. The error return is retained for call-site
// stability even though every value currently renders successfully.
func BuildRemoteSessionClientView(row repo.RemoteSessionClient, userSessionIssuerIDs []uuid.UUID) (*types.RemoteSessionClient, error) {
	projectID := ""
	if row.ProjectID.Valid {
		projectID = row.ProjectID.UUID.String()
	}

	organizationID := ""
	if row.OrganizationID.Valid {
		organizationID = row.OrganizationID.String
	}

	var issuedAt *string
	if row.ClientIDIssuedAt.Valid {
		v := row.ClientIDIssuedAt.Time.Format(time.RFC3339)
		issuedAt = &v
	}
	var expiresAt *string
	if row.ClientSecretExpiresAt.Valid {
		s := row.ClientSecretExpiresAt.Time.Format(time.RFC3339)
		expiresAt = &s
	}
	var upstreamRejectedAt *string
	if row.UpstreamRejectedAt.Valid {
		s := row.UpstreamRejectedAt.Time.Format(time.RFC3339)
		upstreamRejectedAt = &s
	}
	issuerIDs := make([]string, 0, len(userSessionIssuerIDs))
	for _, id := range userSessionIssuerIDs {
		issuerIDs = append(issuerIDs, id.String())
	}
	return &types.RemoteSessionClient{
		ID:                              row.ID.String(),
		ProjectID:                       projectID,
		OrganizationID:                  organizationID,
		RemoteSessionIssuerID:           row.RemoteSessionIssuerID.String(),
		UserSessionIssuerIds:            issuerIDs,
		ClientID:                        row.ClientID,
		DisplayName:                     conv.FromPGText[string](row.DisplayName),
		ClientIDMetadataURI:             conv.FromPGText[string](row.ClientIDMetadataUri),
		ClientIDIssuedAt:                issuedAt,
		ClientSecretExpiresAt:           expiresAt,
		UpstreamRejectedAt:              upstreamRejectedAt,
		TokenEndpointAuthMethod:         conv.FromPGText[string](row.TokenEndpointAuthMethod),
		TokenEndpointAuthAudienceFormat: conv.FromPGText[string](row.TokenEndpointAuthAudienceFormat),
		JSONWebKeySetID:                 conv.FromNullableUUID(row.JsonWebKeySetID),
		IdentityProviderConnectionID:    conv.FromNullableUUID(row.IdentityProviderConnectionID),
		Scope:                           row.Scope,
		Audience:                        conv.FromPGText[string](row.Audience),
		LegacyCallbackURL:               row.LegacyCallbackUrl,
		ForwardClientName:               row.ForwardClientName,
		SessionInactivityTimeoutSeconds: sessionlimits.View(row.SessionInactivityTimeoutSeconds),
		SessionMaximumDurationSeconds:   sessionlimits.View(row.SessionMaximumDurationSeconds),
		CredentialOwner:                 row.CredentialOwner,
		CreatedAt:                       row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                       row.UpdatedAt.Time.Format(time.RFC3339),
		GrantTypes:                      row.GrantTypes,
		// The owning service fills this in from its pinned callback origins.
		CallbackURL:          nil,
		FederatedCallbackURL: nil,
	}, nil
}

// BuildGlobalRemoteSessionClientView renders a global remote_session_client,
// serializing its NULL project_id/organization_id as empty strings (unlike
// BuildRemoteSessionClientView, which treats a null project_id as invalid).
func BuildGlobalRemoteSessionClientView(row repo.RemoteSessionClient) *types.RemoteSessionClient {
	projectID := ""
	if row.ProjectID.Valid {
		projectID = row.ProjectID.UUID.String()
	}

	// Empty for a genuine global client (organization_id NULL); read from the
	// row anyway so the field is authoritative rather than assumed.
	organizationID := ""
	if row.OrganizationID.Valid {
		organizationID = row.OrganizationID.String
	}

	var issuedAt *string
	if row.ClientIDIssuedAt.Valid {
		v := row.ClientIDIssuedAt.Time.Format(time.RFC3339)
		issuedAt = &v
	}
	var expiresAt *string
	if row.ClientSecretExpiresAt.Valid {
		s := row.ClientSecretExpiresAt.Time.Format(time.RFC3339)
		expiresAt = &s
	}
	var upstreamRejectedAt *string
	if row.UpstreamRejectedAt.Valid {
		s := row.UpstreamRejectedAt.Time.Format(time.RFC3339)
		upstreamRejectedAt = &s
	}

	return &types.RemoteSessionClient{
		ID:                              row.ID.String(),
		ProjectID:                       projectID,
		OrganizationID:                  organizationID,
		RemoteSessionIssuerID:           row.RemoteSessionIssuerID.String(),
		UserSessionIssuerIds:            []string{},
		ClientID:                        row.ClientID,
		DisplayName:                     conv.FromPGText[string](row.DisplayName),
		ClientIDMetadataURI:             conv.FromPGText[string](row.ClientIDMetadataUri),
		ClientIDIssuedAt:                issuedAt,
		ClientSecretExpiresAt:           expiresAt,
		UpstreamRejectedAt:              upstreamRejectedAt,
		TokenEndpointAuthMethod:         conv.FromPGText[string](row.TokenEndpointAuthMethod),
		TokenEndpointAuthAudienceFormat: conv.FromPGText[string](row.TokenEndpointAuthAudienceFormat),
		JSONWebKeySetID:                 conv.FromNullableUUID(row.JsonWebKeySetID),
		IdentityProviderConnectionID:    conv.FromNullableUUID(row.IdentityProviderConnectionID),
		Scope:                           row.Scope,
		Audience:                        conv.FromPGText[string](row.Audience),
		LegacyCallbackURL:               row.LegacyCallbackUrl,
		ForwardClientName:               row.ForwardClientName,
		SessionInactivityTimeoutSeconds: sessionlimits.View(row.SessionInactivityTimeoutSeconds),
		SessionMaximumDurationSeconds:   sessionlimits.View(row.SessionMaximumDurationSeconds),
		CredentialOwner:                 row.CredentialOwner,
		CreatedAt:                       row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                       row.UpdatedAt.Time.Format(time.RFC3339),
		GrantTypes:                      row.GrantTypes,
		// Global clients are shared and keep the pinned outbound origin.
		CallbackURL:          nil,
		FederatedCallbackURL: nil,
	}
}
