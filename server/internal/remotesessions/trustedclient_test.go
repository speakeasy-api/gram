package remotesessions_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

func trustedIdentityProviderPair() (repo.RemoteSessionClient, repo.RemoteSessionIssuer) {
	var client repo.RemoteSessionClient
	client.ID = uuid.New()
	client.Scope = []string{"openid", "email"}
	client.ClientSecretEncrypted = pgtype.Text{String: "encrypted", Valid: true}
	client.TokenEndpointAuthMethod = pgtype.Text{String: "client_secret_basic", Valid: true}

	var issuer repo.RemoteSessionIssuer
	issuer.Issuer = "https://idp.example.test"
	issuer.Metadata = []byte(`{"issuer":"https://idp.example.test","authorization_endpoint":"https://idp.example.test/authorize","token_endpoint":"https://idp.example.test/token","jwks_uri":"https://idp.example.test/jwks","id_token_signing_alg_values_supported":["RS256"]}`)
	issuer.ScopesSupported = []string{"openid", "email"}
	issuer.TokenEndpointAuthMethodsSupported = []string{"client_secret_basic"}
	return client, issuer
}

func TestValidateTrustedIdentityProviderClientRejectsExcludedOfflineAccess(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.Scope = append(client.Scope, "offline_access")

	err := remotesessions.ValidateTrustedIdentityProviderClient(client, issuer)
	require.ErrorContains(t, err, "offline_access")
}

func TestValidateTrustedIdentityProviderClientAllowsOfflineAccessWhenMetadataOmitsScopes(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.Scope = append(client.Scope, "offline_access")
	issuer.ScopesSupported = nil

	require.NoError(t, remotesessions.ValidateTrustedIdentityProviderClient(client, issuer))
}

func TestValidateTrustedIdentityProviderClientRejectsIncompleteScopeOverride(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	issuer.ScopeOverride = []string{"openid"}

	err := remotesessions.ValidateTrustedIdentityProviderClient(client, issuer)
	require.ErrorContains(t, err, "email")
}

func TestValidateTrustedIdentityProviderClientUsesScopeOverrideAsEffectiveScopes(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.Scope = []string{"offline_access"}
	issuer.ScopeOverride = []string{"openid", "email"}

	require.NoError(t, remotesessions.ValidateTrustedIdentityProviderClient(client, issuer))
}

func TestValidateTrustedIdentityProviderClientRejectsPublicClient(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.ClientSecretEncrypted = pgtype.Text{}
	client.TokenEndpointAuthMethod = pgtype.Text{String: "none", Valid: true}
	issuer.TokenEndpointAuthMethodsSupported = []string{"none"}

	err := remotesessions.ValidateTrustedIdentityProviderClient(client, issuer)
	require.ErrorContains(t, err, "not eligible")
}

func TestValidateTrustedIdentityProviderClientRejectsSelfClient(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.CredentialOwner = string(remotesessions.CredentialOwnerSelf)

	err := remotesessions.ValidateTrustedIdentityProviderClient(client, issuer)
	require.ErrorContains(t, err, "credential_owner self")
}

func TestValidateTrustedIdentityProviderClientAllowsPrivateKeyJWT(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	client.ClientSecretEncrypted = pgtype.Text{}
	client.TokenEndpointAuthMethod = pgtype.Text{String: "private_key_jwt", Valid: true}
	client.JsonWebKeySetID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	issuer.TokenEndpointAuthMethodsSupported = []string{"private_key_jwt"}
	issuer.Metadata = []byte(strings.Replace(string(issuer.Metadata), `}`, `,"token_endpoint_auth_methods_supported":["private_key_jwt"]}`, 1))

	require.NoError(t, remotesessions.ValidateTrustedIdentityProviderClient(client, issuer))
}

func TestValidateTrustedIdentityProviderClientRequiresStoredOpenIDMetadata(t *testing.T) {
	t.Parallel()

	client, issuer := trustedIdentityProviderPair()
	stored := issuer.Metadata

	issuer.Metadata = nil
	require.ErrorContains(t, remotesessions.ValidateTrustedIdentityProviderClient(client, issuer), "no usable stored metadata")

	issuer.Metadata = []byte(strings.Replace(string(stored), `,"id_token_signing_alg_values_supported":["RS256"]`, "", 1))
	require.ErrorContains(t, remotesessions.ValidateTrustedIdentityProviderClient(client, issuer), "OpenID Connect")
}

// The gate reads the same stored document sign-in does, where an omitted
// token_endpoint_auth_methods_supported means client_secret_basic and an
// empty list advertises nothing. A projected column cannot widen it.
func TestValidateTrustedIdentityProviderClientReadsStoredAuthMethods(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, methods, method string
		ok                    bool
	}{
		{"omitted defaults to basic", "", "client_secret_basic", true},
		{"omitted rejects post", "", "client_secret_post", false},
		{"empty list", `[]`, "client_secret_basic", false},
		{"advertised", `["client_secret_post"]`, "client_secret_post", true},
		{"not advertised", `["client_secret_post"]`, "client_secret_basic", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, issuer := trustedIdentityProviderPair()
			client.TokenEndpointAuthMethod = pgtype.Text{String: tc.method, Valid: true}
			issuer.TokenEndpointAuthMethodsSupported = []string{"client_secret_basic", "client_secret_post"}
			if tc.methods != "" {
				issuer.Metadata = []byte(strings.Replace(string(issuer.Metadata), `}`, `,"token_endpoint_auth_methods_supported":`+tc.methods+`}`, 1))
			}
			err := remotesessions.ValidateTrustedIdentityProviderClient(client, issuer)
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "token endpoint authentication method")
		})
	}
}

func TestSameTrustedIdentityProviderHosts(t *testing.T) {
	t.Parallel()

	_, issuer := trustedIdentityProviderPair()
	require.True(t, remotesessions.SameTrustedIdentityProviderHosts(issuer, issuer))

	renamed := issuer
	renamed.Name = pgtype.Text{String: "renamed", Valid: true}
	require.True(t, remotesessions.SameTrustedIdentityProviderHosts(issuer, renamed))

	moved := issuer
	moved.Metadata = []byte(strings.Replace(string(issuer.Metadata), "/token", "/oauth/token", 1))
	require.False(t, remotesessions.SameTrustedIdentityProviderHosts(issuer, moved))

	tunneled := issuer
	tunneled.TunneledMcpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	require.False(t, remotesessions.SameTrustedIdentityProviderHosts(issuer, tunneled))
}
