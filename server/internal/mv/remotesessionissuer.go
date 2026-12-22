package mv

import (
	"time"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

func BuildRemoteSessionIssuerView(row repo.RemoteSessionIssuer) *types.RemoteSessionIssuer {
	projectID := ""
	if row.ProjectID.Valid {
		projectID = row.ProjectID.UUID.String()
	}

	organizationID := ""
	if row.OrganizationID.Valid {
		organizationID = row.OrganizationID.String
	}

	// An error stands only while it is newer than the last successful read. One
	// kept with a retry URL is transient, so the endpoints still follow the metadata.
	errorStands := row.MetadataLastErrorAt.Valid && (!row.MetadataFetchedAt.Valid || row.MetadataLastErrorAt.Time.After(row.MetadataFetchedAt.Time))
	transient := errorStands && conv.FromPGTextOrEmpty[string](row.MetadataLastErrorUrl) != ""
	endpointsFromMetadata := row.MetadataFetchedAt.Valid && (!errorStands || transient)
	var metadataLastError *string
	if errorStands {
		metadataLastError = conv.FromPGText[string](row.MetadataLastError)
	}

	return &types.RemoteSessionIssuer{
		EndpointsFromMetadata:               &endpointsFromMetadata,
		MetadataLastError:                   metadataLastError,
		StaticHeaderNames:                   nil,
		ID:                                  row.ID.String(),
		ProjectID:                           projectID,
		OrganizationID:                      organizationID,
		Slug:                                row.Slug,
		EmaProviders:                        nil,
		Issuer:                              row.Issuer,
		Name:                                conv.FromPGText[string](row.Name),
		LogoAssetID:                         conv.FromNullableUUID(row.LogoAssetID),
		ClientSetupDocumentationURL:         conv.FromPGText[string](row.ClientSetupDocumentationUrl),
		AuthorizationEndpoint:               conv.FromPGText[string](row.AuthorizationEndpoint),
		TokenEndpoint:                       conv.FromPGText[string](row.TokenEndpoint),
		RevocationEndpoint:                  conv.FromPGText[string](row.RevocationEndpoint),
		RegistrationEndpoint:                conv.FromPGText[string](row.RegistrationEndpoint),
		JwksURI:                             conv.FromPGText[string](row.JwksUri),
		JwksFetchedAt:                       conv.PtrEmpty(conv.FromPGTimestamptz(row.JwksFetchedAt)),
		JwksCacheExpiresAt:                  conv.PtrEmpty(conv.FromPGTimestamptz(row.JwksCacheExpiresAt)),
		ServiceDocumentation:                conv.FromPGText[string](row.ServiceDocumentation),
		OpPolicyURI:                         conv.FromPGText[string](row.OpPolicyUri),
		OpTosURI:                            conv.FromPGText[string](row.OpTosUri),
		ScopesSupported:                     row.ScopesSupported,
		GrantTypesSupported:                 row.GrantTypesSupported,
		ResponseTypesSupported:              row.ResponseTypesSupported,
		TokenEndpointAuthMethodsSupported:   row.TokenEndpointAuthMethodsSupported,
		CodeChallengeMethodsSupported:       row.CodeChallengeMethodsSupported,
		Oidc:                                row.Oidc,
		Passthrough:                         row.Passthrough,
		ClientIDMetadataDocumentSupported:   row.ClientIDMetadataDocumentSupported,
		TunneledMcpServerID:                 conv.FromNullableUUID(row.TunneledMcpServerID),
		UserinfoEndpoint:                    conv.FromPGText[string](row.UserinfoEndpoint),
		IntrospectionEndpoint:               conv.FromPGText[string](row.IntrospectionEndpoint),
		AuthorizationGrantProfilesSupported: row.AuthorizationGrantProfilesSupported,
		IntrospectionEndpointAuthMethodsSupported:  row.IntrospectionEndpointAuthMethodsSupported,
		IDTokenSigningAlgValuesSupported:           row.IDTokenSigningAlgValuesSupported,
		ClaimsSupported:                            row.ClaimsSupported,
		BackchannelLogoutSupported:                 conv.FromPGBool[bool](row.BackchannelLogoutSupported),
		AuthorizationResponseIssParameterSupported: conv.FromPGBool[bool](row.AuthorizationResponseIssParameterSupported),
		ScopeOverride:                              row.ScopeOverride,
		OmitScopeFallback:                          conv.FromPGBool[bool](row.OmitScopeFallback),
		ResourceIndicatorSupported:                 conv.FromPGBool[bool](row.ResourceIndicatorSupported),
		CreatedAt:                                  row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                                  row.UpdatedAt.Time.Format(time.RFC3339),
	}
}
