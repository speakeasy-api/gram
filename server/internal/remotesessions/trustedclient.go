package remotesessions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

var requiredIdentityProviderScopes = [...]string{"openid", "email"}

var errTrustedIdentityProviderClientIneligible = errors.New("trusted identity-provider client is ineligible")

// ValidateTrustedIdentityProviderClient checks the stored configuration Speakeasy
// will use as an OAuth client of a trusted identity provider. It deliberately
// validates the client's explicit identity provider scope allowlist, not the
// scopes requested by an MCP server. Sign-in reads the issuer's stored
// metadata, so that metadata must already serve federated sign-in.
func ValidateTrustedIdentityProviderClient(client repo.RemoteSessionClient, issuer repo.RemoteSessionIssuer) error {
	if CredentialOwner(client.CredentialOwner) == CredentialOwnerSelf {
		return fmt.Errorf("credential_owner self is not eligible for trusted identity-provider login; use a subject client")
	}
	// Interim decision: configuring trust on an issuer with no usable stored
	// metadata is refused, and the issuer must be refreshed first, instead of
	// discovering here. Revisit when federated sign-in changes.
	doc, err := federatedStoredMetadata(issuer)
	if err != nil {
		return err
	}

	effectiveScopes := client.Scope
	if len(issuer.ScopeOverride) > 0 {
		effectiveScopes = issuer.ScopeOverride
	}

	for _, required := range requiredIdentityProviderScopes {
		if !slices.Contains(effectiveScopes, required) {
			return fmt.Errorf("effective client scope must include %q", required)
		}
		if len(issuer.ScopesSupported) > 0 && !slices.Contains(issuer.ScopesSupported, required) {
			return fmt.Errorf("issuer metadata does not advertise required scope %q", required)
		}
	}
	if slices.Contains(effectiveScopes, "offline_access") && len(issuer.ScopesSupported) > 0 && !slices.Contains(issuer.ScopesSupported, "offline_access") {
		return fmt.Errorf("issuer metadata does not advertise requested scope %q", "offline_access")
	}

	secret := ""
	if hasClientSecret(client) {
		secret = "configured"
	}
	method, err := ResolveTokenEndpointAuthMethod(client.TokenEndpointAuthMethod.String, secret)
	if err != nil {
		return fmt.Errorf("invalid token endpoint authentication: %w", err)
	}
	if method == TokenEndpointAuthMethodNone {
		return fmt.Errorf("token endpoint authentication method %q is not eligible for trusted identity-provider login", method)
	}
	if method == TokenEndpointAuthMethodPrivateKeyJWT && !client.JsonWebKeySetID.Valid {
		return fmt.Errorf("private_key_jwt requires an attached JSON Web Key Set")
	}
	// Sign-in reads the stored document, where an omitted list means
	// client_secret_basic, so the gate applies the same rule to it.
	if !slices.Contains(advertisedTokenEndpointAuthMethods(doc.TokenEndpointAuthMethodsSupported), string(method)) {
		return fmt.Errorf("issuer metadata does not advertise token endpoint authentication method %q", method)
	}

	return nil
}

// ValidateTrustedIdentityProviderHosts checks the issuer's stored metadata
// hosts against the outbound network policy. It resolves DNS, so callers run it
// when trust is configured or metadata is written, never during sign-in.
func ValidateTrustedIdentityProviderHosts(ctx context.Context, policy *guardian.Policy, issuer repo.RemoteSessionIssuer) error {
	return validateFederatedMetadataHosts(ctx, policy, issuer)
}

// SameTrustedIdentityProviderHosts reports whether two reads of an issuer give
// the host policy the same inputs, so a host check of one covers the other.
func SameTrustedIdentityProviderHosts(a, b repo.RemoteSessionIssuer) bool {
	return a.Issuer == b.Issuer && bytes.Equal(a.Metadata, b.Metadata) && a.TunneledMcpServerID == b.TunneledMcpServerID
}

// validateTrustedIdentityProviderIssuerClients checks every trusted client of
// the written issuer. Host checks resolve DNS, so they run only when the write
// changed the hosts the policy sees.
func validateTrustedIdentityProviderIssuerClients(ctx context.Context, q *repo.Queries, policy *guardian.Policy, before, issuer repo.RemoteSessionIssuer) error {
	clients, err := q.ListTrustedRemoteSessionClientsByIssuerID(ctx, issuer.ID)
	if err != nil {
		return fmt.Errorf("list trusted identity-provider clients: %w", err)
	}
	for _, client := range clients {
		if err := ValidateTrustedIdentityProviderClient(client, issuer); err != nil {
			return fmt.Errorf("%w: client %s: %w", errTrustedIdentityProviderClientIneligible, client.ID, err)
		}
	}
	if len(clients) > 0 && !SameTrustedIdentityProviderHosts(before, issuer) {
		if err := validateFederatedMetadataHosts(ctx, policy, issuer); err != nil {
			if errors.Is(err, ErrFederatedHostLookupUnavailable) {
				return err
			}
			return fmt.Errorf("%w: %w", errTrustedIdentityProviderClientIneligible, err)
		}
	}
	return nil
}
