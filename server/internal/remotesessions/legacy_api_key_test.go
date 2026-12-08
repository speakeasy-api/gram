package remotesessions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	orgissuersgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_issuers"
	orgsessionsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// asLegacyAPIKey returns ctx as a legacy producer key of the same
// organization arrives: no session, transport scopes, no grants.
func asLegacyAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer", "consumer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

// errOf drops a handler's result, so a table entry can return just its error.
func errOf[T any](_ T, err error) error {
	return err
}

// orgIdentityProviderMutations calls each organization identity provider,
// client and session write. Every one accepts an API key at the transport and
// must refuse a legacy key in the handler.
var orgIdentityProviderMutations = map[string]func(context.Context, *remotesessions.Service) error{
	"createIssuer": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.CreateIssuer(ctx, newCreateIssuerPayload("attacker-idp", nil)))
	},
	"updateIssuer": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.UpdateIssuer(ctx, &orgissuersgen.UpdateIssuerPayload{ID: uuid.NewString()}))
	},
	"refreshIssuerMetadata": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.RefreshIssuerMetadata(ctx, &orgissuersgen.RefreshIssuerMetadataPayload{ID: uuid.NewString()}))
	},
	"deleteIssuer": func(ctx context.Context, s *remotesessions.Service) error {
		return s.DeleteIssuer(ctx, &orgissuersgen.DeleteIssuerPayload{ID: uuid.NewString()})
	},
	"moveIssuer": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.MoveIssuer(ctx, &orgissuersgen.MoveIssuerPayload{ID: uuid.NewString()}))
	},
	"migrateIssuer": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.MigrateIssuer(ctx, &orgissuersgen.MigrateIssuerPayload{SourceID: uuid.NewString(), TargetID: uuid.NewString()}))
	},
	"createClient": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.CreateClient(ctx, &orgclientsgen.CreateClientPayload{RemoteSessionIssuerID: uuid.NewString(), ClientID: "attacker-client"}))
	},
	"createCimdClient": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.CreateCimdClient(ctx, &orgclientsgen.CreateCimdClientPayload{RemoteSessionIssuerID: uuid.NewString()}))
	},
	"updateClient": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{ID: uuid.NewString()}))
	},
	"attachClientKeySet": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.AttachClientKeySet(ctx, &orgclientsgen.AttachClientKeySetPayload{ID: uuid.NewString(), JSONWebKeySetID: uuid.NewString()}))
	},
	"detachClientKeySet": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.DetachClientKeySet(ctx, &orgclientsgen.DetachClientKeySetPayload{ID: uuid.NewString()}))
	},
	"rotateClient": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.RotateClient(ctx, &orgclientsgen.RotateClientPayload{ID: uuid.NewString()}))
	},
	"duplicateClient": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.DuplicateClient(ctx, &orgclientsgen.DuplicateClientPayload{ID: uuid.NewString()}))
	},
	"deleteClient": func(ctx context.Context, s *remotesessions.Service) error {
		return s.DeleteClient(ctx, &orgclientsgen.DeleteClientPayload{ID: uuid.NewString()})
	},
	"removeClientFromMcpServer": func(ctx context.Context, s *remotesessions.Service) error {
		return s.RemoveClientFromMcpServer(ctx, &orgclientsgen.RemoveClientFromMcpServerPayload{ClientID: uuid.NewString(), McpServerID: uuid.NewString()})
	},
	"revokeSession": func(ctx context.Context, s *remotesessions.Service) error {
		return s.RevokeSession(ctx, &orgsessionsgen.RevokeSessionPayload{ID: uuid.NewString()})
	},
	"refreshSession": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.RefreshSession(ctx, &orgsessionsgen.RefreshSessionPayload{ID: uuid.NewString()}))
	},
	"revokeAllClientSessions": func(ctx context.Context, s *remotesessions.Service) error {
		return errOf(s.RevokeAllClientSessions(ctx, &orgsessionsgen.RevokeAllClientSessionsPayload{ClientID: uuid.NewString()}))
	},
}

func TestOrgIdentityProviderMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	keyCtx := asLegacyAPIKey(t, ctx)
	// Without the entitlement the key set writes refuse every caller, which
	// would hide whether they refuse the key.
	ti.enableCustomerManagedKeys(t, ctx, activeOrganizationID(t, ctx))

	for name, call := range orgIdentityProviderMutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			requireOopsCode(t, call(keyCtx, ti.service), oops.CodeForbidden)
		})
	}
}

// A producer key cannot register an organization identity provider that
// points at a server it controls; a signed-in admin still can.
func TestCreateIssuer_LegacyAPIKeyRefusedAndSessionAdminAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := ti.service.CreateIssuer(asLegacyAPIKey(t, ctx), newCreateIssuerPayload("attacker-idp", nil))
	requireOopsCode(t, err, oops.CodeForbidden)

	listed, err := ti.service.ListIssuers(ctx, &orgissuersgen.ListIssuersPayload{})
	require.NoError(t, err)
	for _, item := range listed.Items {
		require.NotEqual(t, "attacker-idp", item.Issuer.Slug)
	}

	created, err := ti.service.CreateIssuer(ctx, newCreateIssuerPayload("acme-idp", nil))
	require.NoError(t, err)
	require.Equal(t, "acme-idp", created.Slug)
}

// A project-tier commit refuses a legacy key only on the branch that changes a
// binding other projects share. Replacing an organization client offered on an
// organization inbound session issuer is that branch.
func TestCommitServerIdentityConfiguration_LegacyAPIKeyRefusedOnOrgWideBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	userIssuerID := seedOrganizationTierUserSessionIssuer(t, ctx, ti.conn, "legacy-key-replace-issuer")
	targetID := createServerIdentityTargetOnIssuer(t, ctx, ti, "legacy-key-replace-target", userIssuerID)
	currentProviderID := createServerIdentityProvider(t, ctx, ti, "legacy-key-replace-current", "", false, []string{"none"})
	orgClientID := bindServerIdentityClient(t, ctx, ti, "legacy-key-replace-client", currentProviderID, targetID, true)
	nextProviderID := createServerIdentityProvider(t, ctx, ti, "legacy-key-replace-next", "", false, []string{"none"})

	_, err := ti.service.CommitServerIdentityConfiguration(asLegacyAPIKey(t, ctx), autoServerIdentityPayload(targetID, nextProviderID))
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, remotesessions.OrgWideBindingMessage)
	requireClientBound(t, ctx, ti, orgClientID, userIssuerID, true)
}

// Preparation refuses a legacy key only when it would change the grants of an
// organization-owned client, and leaves them unchanged. Confirming the grants
// the client already has stays local to the project and is allowed.
func TestPrepareIdentityChaining_LegacyAPIKeyRefusedOnInheritedGrantChange(t *testing.T) {
	t.Parallel()

	ctx, ti, in := preparationFixture(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	q := repo.New(ti.conn)
	issuer, err := q.CreateRemoteSessionIssuer(ctx, repo.CreateRemoteSessionIssuerParams{
		OrganizationID: conv.ToPGText(auth.ActiveOrganizationID), Slug: "legacy-key-inherited", Issuer: "https://issuer.example.com", TokenEndpoint: conv.ToPGText("https://issuer.example.com/token"), MetadataFetchedAt: conv.ToPGTimestamptz(time.Now()), ScopesSupported: []string{"openid"}, GrantTypesSupported: []string{oauthwire.GrantTypeJWTBearer}, AuthorizationGrantProfilesSupported: []string{"urn:ietf:params:oauth:grant-profile:id-jag"}, ResponseTypesSupported: []string{"code"}, TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	})
	require.NoError(t, err)
	in.RemoteSessionIssuerID = issuer.ID
	in.ClientID = seedOrgLevelRemoteClient(t, ctx, ti.conn, auth.ActiveOrganizationID, in.RemoteSessionIssuerID, "legacy-key-inherited-client")
	existing := []string{"authorization_code"}
	_, err = q.SetEMAClientGrants(ctx, repo.SetEMAClientGrantsParams{ID: in.ClientID, ProjectID: conv.ToNullUUID(*auth.ProjectID), OrganizationID: conv.ToPGText(auth.ActiveOrganizationID), GrantTypes: existing})
	require.NoError(t, err)
	clientGrants := func() []string {
		row, err := q.GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{ID: in.ClientID, ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID})
		require.NoError(t, err)
		return row.RemoteSessionClient.GrantTypes
	}
	keyCtx := asLegacyAPIKey(t, ctx)

	in.ConfirmGrants = []string{"authorization_code", "refresh_token"}
	_, err = ti.service.PrepareIdentityChaining(keyCtx, in)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Equal(t, existing, clientGrants(), "a refused grant change must not rewrite the organization-owned client")

	in.ConfirmGrants = existing
	result, err := ti.service.PrepareIdentityChaining(keyCtx, in)
	require.NoError(t, err, "confirming unchanged grants stays local to the project")
	require.Equal(t, "manual_setup_required", result.State)
	require.Equal(t, existing, clientGrants())
}
