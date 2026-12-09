package remotesessions_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgtype"
	adminrsgen "github.com/speakeasy-api/gram/server/gen/admin_remote_sessions"
	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// createGlobalIssuer builds a CreateGlobalIssuer payload for the given slug. The
// caller passes it to CreateGlobalIssuer under an admin context.
func createGlobalIssuer(t *testing.T, slug string) *adminrsgen.CreateGlobalIssuerPayload {
	t.Helper()
	payload := &adminrsgen.CreateGlobalIssuerPayload{
		SessionToken:                      nil,
		Slug:                              slug,
		Issuer:                            "https://" + slug + ".example.com",
		Name:                              nil,
		LogoAssetID:                       nil,
		AuthorizationEndpoint:             nil,
		TokenEndpoint:                     nil,
		RegistrationEndpoint:              nil,
		JwksURI:                           nil,
		ScopesSupported:                   nil,
		GrantTypesSupported:               nil,
		ResponseTypesSupported:            nil,
		TokenEndpointAuthMethodsSupported: nil,
		Oidc:                              nil,
		Passthrough:                       nil,
		ClientIDMetadataDocumentSupported: nil,
		UserinfoEndpoint:                  nil,
		IntrospectionEndpoint:             nil,
		IntrospectionEndpointAuthMethodsSupported:  nil,
		IDTokenSigningAlgValuesSupported:           nil,
		ClaimsSupported:                            nil,
		BackchannelLogoutSupported:                 nil,
		AuthorizationResponseIssParameterSupported: nil,
	}
	return payload
}

func TestAdminRemoteSessions_CreateGlobalIssuer_PersistsDiscoveredCapabilities(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	introspection := "https://global-capabilities.example.com/introspect"
	issParam := true
	payload := createGlobalIssuer(t, "global-capabilities")
	payload.IntrospectionEndpoint = &introspection
	payload.IntrospectionEndpointAuthMethodsSupported = []string{"client_secret_post"}
	payload.AuthorizationResponseIssParameterSupported = &issParam

	issuer, err := ti.service.CreateGlobalIssuer(ctx, payload)
	require.NoError(t, err)
	require.NotNil(t, issuer.IntrospectionEndpoint)
	require.Equal(t, introspection, *issuer.IntrospectionEndpoint)
	require.Equal(t, []string{"client_secret_post"}, issuer.IntrospectionEndpointAuthMethodsSupported)
	require.NotNil(t, issuer.AuthorizationResponseIssParameterSupported)
	require.True(t, *issuer.AuthorizationResponseIssParameterSupported)
	require.Nil(t, issuer.UserinfoEndpoint)
	require.Nil(t, issuer.BackchannelLogoutSupported)
}

func TestAdminRemoteSessions_CreateGlobalIssuer_Success(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "hubspot"))
	require.NoError(t, err)
	require.NotEmpty(t, issuer.ID)
	require.Equal(t, "hubspot", issuer.Slug)
	// Global rows serialize project_id / organization_id as empty.
	require.Empty(t, issuer.ProjectID)
	require.Empty(t, issuer.OrganizationID)
}

func TestAdminRemoteSessions_CreateGlobalIssuer_RequiresAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	// Default (non-admin) context.

	_, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "hubspot"))
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestAdminRemoteSessions_CreateGlobalIssuer_SlugConflict(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	_, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "dupe"))
	require.NoError(t, err)

	_, err = ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "dupe"))
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestAdminRemoteSessions_ListAndGetGlobalIssuers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	created, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "google-workspace"))
	require.NoError(t, err)

	list, err := ti.service.ListGlobalIssuers(ctx, &adminrsgen.ListGlobalIssuersPayload{Cursor: nil, Limit: nil, SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, created.ID, list.Items[0].Issuer.ID)
	require.Equal(t, 0, list.Items[0].GlobalClientCount)
	require.Equal(t, 0, list.Items[0].TenantClientCount)

	got, err := ti.service.GetGlobalIssuer(ctx, &adminrsgen.GetGlobalIssuerPayload{ID: created.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, created.ID, got.Issuer.ID)
	require.Equal(t, 0, got.GlobalClientCount)
	require.Equal(t, 0, got.TenantClientCount)
}

// The catalog reports the two blocker classes separately so a platform admin
// can tell which blockers they can clear here (global clients) from the ones
// only the owning organization can remove (tenant clients, which never appear
// in ListGlobalClients). A single total would say a delete is blocked without
// saying by whom.
func TestAdminRemoteSessions_GlobalIssuerClientCountsSplitGlobalFromTenant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	adminCtx := withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "count-split"))
	require.NoError(t, err)

	_, err = ti.service.CreateGlobalClient(adminCtx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "count-split-global",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	seedOrgLevelRemoteClient(t, ctx, ti.conn, authCtx.ActiveOrganizationID, uuid.MustParse(issuer.ID), "count-split-tenant")

	// A project-scoped client is the other arm of the tenant predicate
	// (project_id NOT NULL rather than organization_id NOT NULL). Seeding one
	// without an organization_id also covers the pre-backfill row shape.
	require.NotNil(t, authCtx.ProjectID)
	seedProjectRemoteClientNoOrg(t, ctx, ti.conn, *authCtx.ProjectID, uuid.MustParse(issuer.ID), "count-split-project")

	// A second platform issuer with its own clients. Without this the counts
	// would pass even if the subqueries lost their `c.remote_session_issuer_id
	// = i.id` correlation and counted every client in the table.
	other, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "count-split-other"))
	require.NoError(t, err)
	_, err = ti.service.CreateGlobalClient(adminCtx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   other.ID,
		ClientID:                "count-split-other-global",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	list, err := ti.service.ListGlobalIssuers(adminCtx, &adminrsgen.ListGlobalIssuersPayload{Cursor: nil, Limit: nil, SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, list.Items, 2)

	counts := make(map[string][2]int, len(list.Items))
	for _, item := range list.Items {
		counts[item.Issuer.ID] = [2]int{item.GlobalClientCount, item.TenantClientCount}
	}
	require.Equal(t, [2]int{1, 2}, counts[issuer.ID], "one global client, two tenant clients (org-level and project-scoped)")
	require.Equal(t, [2]int{1, 0}, counts[other.ID], "counts must not bleed between issuers")

	got, err := ti.service.GetGlobalIssuer(adminCtx, &adminrsgen.GetGlobalIssuerPayload{ID: issuer.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, 1, got.GlobalClientCount)
	require.Equal(t, 2, got.TenantClientCount)

	gotOther, err := ti.service.GetGlobalIssuer(adminCtx, &adminrsgen.GetGlobalIssuerPayload{ID: other.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, 1, gotOther.GlobalClientCount)
	require.Equal(t, 0, gotOther.TenantClientCount)
}

// A soft-deleted client stops blocking the delete, so it must stop being
// counted too — otherwise the catalog reports a blocker that no longer exists.
func TestAdminRemoteSessions_GlobalIssuerClientCountsExcludeDeleted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "count-deleted"))
	require.NoError(t, err)

	client, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "count-deleted-global",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	got, err := ti.service.GetGlobalIssuer(ctx, &adminrsgen.GetGlobalIssuerPayload{ID: issuer.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, 1, got.GlobalClientCount)

	require.NoError(t, ti.service.DeleteGlobalClient(ctx, &adminrsgen.DeleteGlobalClientPayload{ID: client.ID, SessionToken: nil}))

	got, err = ti.service.GetGlobalIssuer(ctx, &adminrsgen.GetGlobalIssuerPayload{ID: issuer.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, 0, got.GlobalClientCount)
}

func TestAdminRemoteSessions_GetGlobalIssuer_NotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	_, err := ti.service.GetGlobalIssuer(ctx, &adminrsgen.GetGlobalIssuerPayload{ID: "00000000-0000-0000-0000-000000000000", SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAdminRemoteSessions_UpdateGlobalIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	created, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "rename-me"))
	require.NoError(t, err)

	newSlug := "renamed"
	updated, err := ti.service.UpdateGlobalIssuer(ctx, &adminrsgen.UpdateGlobalIssuerPayload{
		SessionToken:                      nil,
		ID:                                created.ID,
		Slug:                              &newSlug,
		Issuer:                            nil,
		Name:                              nil,
		LogoAssetID:                       nil,
		AuthorizationEndpoint:             nil,
		TokenEndpoint:                     nil,
		RegistrationEndpoint:              nil,
		JwksURI:                           nil,
		ScopesSupported:                   nil,
		GrantTypesSupported:               nil,
		ResponseTypesSupported:            nil,
		TokenEndpointAuthMethodsSupported: nil,
		Oidc:                              nil,
		Passthrough:                       nil,
		ClientIDMetadataDocumentSupported: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "renamed", updated.Slug)
}

// TestAdminRemoteSessions_UpdateGlobalIssuer_LogoAssetID sets a logo on a
// platform issuer and then clears it with the explicit empty-string sentinel.
func TestAdminRemoteSessions_UpdateGlobalIssuer_LogoAssetID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	adminCtx := withAdmin(t, ctx)

	created, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "logo-set"))
	require.NoError(t, err)
	require.Nil(t, created.LogoAssetID)

	assetID := createTestImageAsset(t, ctx, ti.conn).String()
	updated, err := ti.service.UpdateGlobalIssuer(adminCtx, &adminrsgen.UpdateGlobalIssuerPayload{
		ID:          created.ID,
		LogoAssetID: &assetID,
	})
	require.NoError(t, err)
	require.NotNil(t, updated.LogoAssetID)
	require.Equal(t, assetID, *updated.LogoAssetID)

	empty := ""
	cleared, err := ti.service.UpdateGlobalIssuer(adminCtx, &adminrsgen.UpdateGlobalIssuerPayload{
		ID:          created.ID,
		LogoAssetID: &empty,
	})
	require.NoError(t, err)
	require.Nil(t, cleared.LogoAssetID)
}

// A malformed logo asset id is rejected as a 400 before the update query
// runs; the query casts the text parameter to uuid, so letting it through
// would surface as a Postgres cast error.
func TestAdminRemoteSessions_UpdateGlobalIssuer_InvalidLogoAssetID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	adminCtx := withAdmin(t, ctx)

	created, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "logo-bad"))
	require.NoError(t, err)

	badID := "not-a-uuid"
	_, err = ti.service.UpdateGlobalIssuer(adminCtx, &adminrsgen.UpdateGlobalIssuerPayload{
		ID:          created.ID,
		LogoAssetID: &badID,
	})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestAdminRemoteSessions_IssuerFieldsStoredTrimmed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	// Create persists the trimmed slug/issuer, not the padded input.
	payload := createGlobalIssuer(t, "padded")
	payload.Slug = "  padded  "
	payload.Issuer = "\thttps://padded.example.com \n"
	created, err := ti.service.CreateGlobalIssuer(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "padded", created.Slug)
	require.Equal(t, "https://padded.example.com", created.Issuer)

	// Update persists trimmed values too.
	newSlug := "  renamed-padded  "
	newIssuer := " https://renamed.example.com "
	updated, err := ti.service.UpdateGlobalIssuer(ctx, &adminrsgen.UpdateGlobalIssuerPayload{
		SessionToken:                      nil,
		ID:                                created.ID,
		Slug:                              &newSlug,
		Issuer:                            &newIssuer,
		Name:                              nil,
		LogoAssetID:                       nil,
		AuthorizationEndpoint:             nil,
		TokenEndpoint:                     nil,
		RegistrationEndpoint:              nil,
		JwksURI:                           nil,
		ScopesSupported:                   nil,
		GrantTypesSupported:               nil,
		ResponseTypesSupported:            nil,
		TokenEndpointAuthMethodsSupported: nil,
		Oidc:                              nil,
		Passthrough:                       nil,
		ClientIDMetadataDocumentSupported: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "renamed-padded", updated.Slug)
	require.Equal(t, "https://renamed.example.com", updated.Issuer)

	// A padded variant of an existing slug now collides instead of slipping
	// past the unique index as a visually identical duplicate.
	dupe := createGlobalIssuer(t, "renamed-padded")
	dupe.Slug = " renamed-padded "
	_, err = ti.service.CreateGlobalIssuer(ctx, dupe)
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestAdminRemoteSessions_GlobalClientLifecycle(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "client-host"))
	require.NoError(t, err)

	secret := "s3cr3t"
	client, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-abc",
		ClientSecret:            &secret,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)
	require.Equal(t, "client-abc", client.ClientID)
	require.Equal(t, issuer.ID, client.RemoteSessionIssuerID)
	// Global clients have no project and no user_session_issuer attachments.
	require.Empty(t, client.ProjectID)
	require.Empty(t, client.UserSessionIssuerIds)

	list, err := ti.service.ListGlobalClients(ctx, &adminrsgen.ListGlobalClientsPayload{
		RemoteSessionIssuerID: issuer.ID,
		Cursor:                nil,
		Limit:                 nil,
		SessionToken:          nil,
	})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, client.ID, list.Items[0].ID)

	// Issuer delete is blocked while a live client references it.
	err = ti.service.DeleteGlobalIssuer(ctx, &adminrsgen.DeleteGlobalIssuerPayload{ID: issuer.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	// Delete the client, then the issuer succeeds.
	err = ti.service.DeleteGlobalClient(ctx, &adminrsgen.DeleteGlobalClientPayload{ID: client.ID, SessionToken: nil})
	require.NoError(t, err)

	err = ti.service.DeleteGlobalIssuer(ctx, &adminrsgen.DeleteGlobalIssuerPayload{ID: issuer.ID, SessionToken: nil})
	require.NoError(t, err)
}

func TestAdminRemoteSessions_GlobalIssuerTrustedReferenceCountAndDeleteGuard(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	adminCtx := withAdmin(t, ctx)
	issuer, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "global-trusted-reference"))
	require.NoError(t, err)
	issuerID, err := uuid.Parse(issuer.ID)
	require.NoError(t, err)
	trustedIssuerID := createTrustedOrganizationTierUserSessionIssuer(t, ctx, ti.conn, "global-trusted-reference-usi", issuerID)

	loaded, err := ti.service.GetGlobalIssuer(adminCtx, &adminrsgen.GetGlobalIssuerPayload{ID: issuer.ID})
	require.NoError(t, err)
	require.Equal(t, 1, loaded.TrustedUserSessionIssuerCount)

	listed, err := ti.service.ListGlobalIssuers(adminCtx, &adminrsgen.ListGlobalIssuersPayload{})
	require.NoError(t, err)
	found := false
	for _, item := range listed.Items {
		if item.Issuer.ID == issuer.ID {
			require.Equal(t, 1, item.TrustedUserSessionIssuerCount)
			found = true
			break
		}
	}
	require.True(t, found)

	err = ti.service.DeleteGlobalIssuer(adminCtx, &adminrsgen.DeleteGlobalIssuerPayload{ID: issuer.ID})
	requireOopsCode(t, err, oops.CodeConflict)

	clearTrustedRemoteSessionIssuer(t, ctx, ti.conn, trustedIssuerID)
	require.NoError(t, ti.service.DeleteGlobalIssuer(adminCtx, &adminrsgen.DeleteGlobalIssuerPayload{ID: issuer.ID}))
}

func TestAdminRemoteSessions_GetGlobalClient(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "get-client-host"))
	require.NoError(t, err)

	created, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-get",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	got, err := ti.service.GetGlobalClient(ctx, &adminrsgen.GetGlobalClientPayload{ID: created.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)
	require.Equal(t, "client-get", got.ClientID)

	_, err = ti.service.GetGlobalClient(ctx, &adminrsgen.GetGlobalClientPayload{ID: "00000000-0000-0000-0000-000000000000", SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAdminRemoteSessions_UpdateGlobalClient(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "update-client-host"))
	require.NoError(t, err)

	created, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-update",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	newSecret := "rotated-s3cr3t"
	authMethod := "client_secret_post"
	audience := "https://api.example.com"
	updated, err := ti.service.UpdateGlobalClient(ctx, &adminrsgen.UpdateGlobalClientPayload{
		SessionToken:            nil,
		ID:                      created.ID,
		ClientSecret:            &newSecret,
		TokenEndpointAuthMethod: &authMethod,
		Scope:                   []string{"read:things"},
		Audience:                &audience,
	})
	require.NoError(t, err)
	require.Equal(t, created.ID, updated.ID)
	require.Equal(t, []string{"read:things"}, updated.Scope)
	require.Equal(t, "client_secret_post", conv.PtrValOrEmpty(updated.TokenEndpointAuthMethod, ""))
	require.Equal(t, "https://api.example.com", conv.PtrValOrEmpty(updated.Audience, ""))

	// A blank rotated secret is rejected rather than silently encrypted.
	blank := "   "
	_, err = ti.service.UpdateGlobalClient(ctx, &adminrsgen.UpdateGlobalClientPayload{
		SessionToken:            nil,
		ID:                      created.ID,
		ClientSecret:            &blank,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

// Global clients serve every org, so no org or project update can opt one into
// forwarding the client name.
func TestAdminRemoteSessions_GlobalClientCannotForwardClientName(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "forward-name-global-host"))
	require.NoError(t, err)

	created, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-forward-name-global",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)
	require.False(t, created.ForwardClientName)

	on := true
	_, err = ti.service.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{ID: created.ID, ForwardClientName: &on})
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: created.ID, ForwardClientName: &on})
	requireOopsCode(t, err, oops.CodeNotFound)

	stored, err := ti.service.GetGlobalClient(ctx, &adminrsgen.GetGlobalClientPayload{ID: created.ID, SessionToken: nil})
	require.NoError(t, err)
	require.False(t, stored.ForwardClientName)
}

func TestAdminRemoteSessions_UpdateGlobalClient_NotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	secret := "s3cr3t"
	_, err := ti.service.UpdateGlobalClient(ctx, &adminrsgen.UpdateGlobalClientPayload{
		SessionToken:            nil,
		ID:                      "00000000-0000-0000-0000-000000000000",
		ClientSecret:            &secret,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAdminRemoteSessions_ClientMethods_RequireAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	// Default (non-admin) context.

	someID := "00000000-0000-0000-0000-000000000001"

	_, err := ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   someID,
		ClientID:                "client-forbidden",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.ListGlobalClients(ctx, &adminrsgen.ListGlobalClientsPayload{
		RemoteSessionIssuerID: someID,
		Cursor:                nil,
		Limit:                 nil,
		SessionToken:          nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.GetGlobalClient(ctx, &adminrsgen.GetGlobalClientPayload{ID: someID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.UpdateGlobalClient(ctx, &adminrsgen.UpdateGlobalClientPayload{
		SessionToken:            nil,
		ID:                      someID,
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = ti.service.DeleteGlobalClient(ctx, &adminrsgen.DeleteGlobalClientPayload{ID: someID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestAdminRemoteSessions_CreateGlobalClient_RejectsNonGlobalIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	adminCtx := withAdmin(t, ctx)

	// A project-scoped issuer is not global, so the admin create must reject it.
	projectIssuer := createRemoteIssuer(t, ctx, ti, "proj-issuer", "https://idp.example.com/register")

	_, err := ti.service.CreateGlobalClient(adminCtx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   projectIssuer,
		ClientID:                "client-xyz",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

// TestDeleteGlobalIssuer_BlockedByTenantClient proves the platform-admin delete
// is blocked once a tenant attaches a client, and that the blocking client does
// not appear in the global client listing — the invisible-blocker the enriched
// 409 message calls out.
func TestDeleteGlobalIssuer_BlockedByTenantClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	adminCtx := withAdmin(t, ctx)

	globalIssuer, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "delete-guard-global"))
	require.NoError(t, err)
	issuerUUID := uuid.MustParse(globalIssuer.ID)

	// A tenant (the caller's org) attaches a client to the platform issuer.
	seedOrgLevelRemoteClient(t, ctx, ti.conn, authCtx.ActiveOrganizationID, issuerUUID, "delete-guard-tenant-client")

	// The platform admin sees zero global clients...
	list, err := ti.service.ListGlobalClients(adminCtx, &adminrsgen.ListGlobalClientsPayload{
		RemoteSessionIssuerID: globalIssuer.ID,
		Cursor:                nil,
		Limit:                 nil,
		SessionToken:          nil,
	})
	require.NoError(t, err)
	require.Empty(t, list.Items, "tenant clients never appear in the global client listing")

	// ...yet the delete is correctly blocked by the tenant-held client.
	err = ti.service.DeleteGlobalIssuer(adminCtx, &adminrsgen.DeleteGlobalIssuerPayload{
		ID:           globalIssuer.ID,
		SessionToken: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	// The platform catalog shows this verbatim, so it must not instruct the
	// admin to delete global clients when there are none to delete.
	require.Contains(t, err.Error(), "tenant-owned")
	require.NotContains(t, err.Error(), "0 global")
}

// The conflict names only the populations that actually block, so an admin is
// never told to clear clients that do not exist.
func TestDeleteGlobalIssuer_BlockedByGlobalClientOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)

	issuer, err := ti.service.CreateGlobalIssuer(ctx, createGlobalIssuer(t, "delete-guard-global-only"))
	require.NoError(t, err)

	_, err = ti.service.CreateGlobalClient(ctx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "delete-guard-global-client",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)

	err = ti.service.DeleteGlobalIssuer(ctx, &adminrsgen.DeleteGlobalIssuerPayload{
		ID:           issuer.ID,
		SessionToken: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	require.Contains(t, err.Error(), "delete them here first")
	require.NotContains(t, err.Error(), "tenant-owned")
}

// TestDeleteGlobalClient_StopsServersOfferingItPerOrganization proves the staff
// deletion stops every consuming organization's servers offering it that
// reached the client, not only the one the request runs in.
func TestDeleteGlobalClient_StopsServersOfferingItPerOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	adminCtx := withAdmin(t, ctx)
	issuer, err := ti.service.CreateGlobalIssuer(adminCtx, createGlobalIssuer(t, "global-typed"))
	require.NoError(t, err)
	client, err := ti.service.CreateGlobalClient(adminCtx, &adminrsgen.CreateGlobalClientPayload{
		SessionToken:            nil,
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "global-typed-client",
		ClientSecret:            nil,
		TokenEndpointAuthMethod: nil,
		Scope:                   nil,
		Audience:                nil,
	})
	require.NoError(t, err)
	clientID, err := uuid.Parse(client.ID)
	require.NoError(t, err)

	userIssuerID := createUserSessionIssuerInProject(t, ctx, ti.conn, projectID, "usi-global-typed")
	serverID := seedServerOnIssuer(t, ctx, ti.conn, projectID, userIssuerID, "global-typed-server")
	associate(t, ctx, ti.conn, orgID, projectID, serverID, clientID)

	// A second organization reaching the same platform-global client: the
	// grouping is what this test is for, so one organization is not enough.
	otherOrgID := "org-global-typed-" + uuid.NewString()[:8]
	fixtures := testrepo.New(ti.conn)
	require.NoError(t, fixtures.CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID: otherOrgID, Name: "Second consumer", Slug: otherOrgID,
		GramAccountType: "enterprise", WorkosID: pgtype.Text{}, Whitelisted: true,
		FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: time.Now().UTC().Add(24 * time.Hour), Valid: true},
		DisabledAt:         pgtype.Timestamptz{},
		CreatedAt:          pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
	}))
	otherProjectID, err := fixtures.CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID: uuid.New(), Name: "Second project", Slug: otherOrgID + "-project", OrganizationID: otherOrgID,
	})
	require.NoError(t, err)
	otherIssuerID := createUserSessionIssuerInProject(t, ctx, ti.conn, otherProjectID, "usi-global-typed-second")
	otherServerID := seedServerOnIssuer(t, ctx, ti.conn, otherProjectID, otherIssuerID, "global-typed-server-second")
	associate(t, ctx, ti.conn, otherOrgID, otherProjectID, otherServerID, clientID)

	recordTypedClients(t, ctx, ti.conn, orgID, serverID)
	recordTypedClients(t, ctx, ti.conn, otherOrgID, otherServerID)
	require.NotEmpty(t, offeredAuthClients(t, ctx, ti.conn, serverID),
		"the association must be offered through a link to retire")
	require.NotEmpty(t, offeredAuthClients(t, ctx, ti.conn, otherServerID),
		"the second organization's association must be offered too")

	// A typed-only offer has no association mirror for the legacy sync to
	// remove. Global retirement must tombstone the exact offer itself.
	typedOnly := seedRemoteMcpServerForLogin(t, ctx, ti.conn, projectID, userIssuerID, "global-typed-only", "https://registration.example.com/mcp")
	existingOffer := offeredAuthClients(t, ctx, ti.conn, serverID)
	require.Len(t, existingOffer, 1)
	require.NoError(t, authclientbackfill.New(ti.conn).SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
		ProjectID: projectID, OrganizationID: orgID, McpServerID: typedOnly, AuthClientID: existingOffer[0], Source: "admin",
	}))
	require.Equal(t, existingOffer, offeredAuthClients(t, ctx, ti.conn, typedOnly))

	session := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("global-typed-user"), userIssuerID.String(), client.ID)
	otherSession := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("global-typed-other-user"), otherIssuerID.String(), client.ID)

	require.NoError(t, ti.service.DeleteGlobalClient(adminCtx, &adminrsgen.DeleteGlobalClientPayload{
		ID:           client.ID,
		SessionToken: nil,
	}))
	requireEndedReason(t, storedSession(t, ctx, ti.conn, session.ID), remotesessions.EndedReasonRegistrationDeleted)
	requireEndedReason(t, storedSession(t, ctx, ti.conn, otherSession.ID), remotesessions.EndedReasonRegistrationDeleted)

	require.Empty(t, offeredAuthClients(t, ctx, ti.conn, typedOnly), "the retired typed offer is still active")
	// IsServerLinked also recognizes an admin tombstone, so this cannot pass
	// if deletion simply removed the row.
	tombstoned, err := authclientbackfill.New(ti.conn).IsServerLinked(ctx, authclientbackfill.IsServerLinkedParams{
		McpServerID: typedOnly, OrganizationID: orgID, AuthClientID: existingOffer[0],
	})
	require.NoError(t, err)
	require.True(t, tombstoned, "registration deletion did not retain the unmirrored typed offer's tombstone")
	require.Empty(t, associatedClients(t, ctx, ti.conn, projectID, serverID))
	require.Empty(t, offeredAuthClients(t, ctx, ti.conn, serverID),
		"the consuming organization's link goes with the global client")
	require.Empty(t, associatedClients(t, ctx, ti.conn, otherProjectID, otherServerID))
	require.Empty(t, offeredAuthClients(t, ctx, ti.conn, otherServerID),
		"a second organization on the same global client is reconciled too")
}
