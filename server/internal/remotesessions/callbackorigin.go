package remotesessions

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// remoteLoginCallbackPath is the path of the redirect_uri Speakeasy registers with
// every outbound provider. It is served on every platform host.
const remoteLoginCallbackPath = "/" + string(canonicalCallbackRouteBase) + "/remote_login_callback"

// federatedIDPCallbackPathPrefix prefixes the per-client federated IdP redirect_uri.
const federatedIDPCallbackPathPrefix = "/" + string(canonicalCallbackRouteBase) + "/idp_callback/"

// legacyProxyCallbackPath is the oauth_proxy_servers-era redirect_uri path.
const legacyProxyCallbackPath = "/oauth/callback"

// CallbackOrigins decides which origin an outbound session client's outbound OAuth
// URLs use: its redirect_uri and, for CIMD and private_key_jwt clients, its
// client metadata document and JWKS URLs. Providers store these URLs when the
// client is registered, so a client's origin never changes after it is created.
type CallbackOrigins struct {
	// OrganizationHosts resolves new organization-owned registrations.
	OrganizationHosts *orghost.Resolver

	// Outbound is the pinned origin for clients with no recorded
	// callback_base_url. It must stay the origin those clients were registered
	// with, even when the server URL moves to another host.
	Outbound *url.URL

	// Registration is the fallback for callers without OrganizationHosts.
	// Nil records none, so those clients use Outbound.
	Registration *url.URL
}

// DefaultCallbackOrigins pins every client to serverURL and records no origin
// on new clients.
func DefaultCallbackOrigins(serverURL *url.URL) CallbackOrigins {
	return CallbackOrigins{Outbound: serverURL, Registration: nil, OrganizationHosts: nil}
}

// ForClient returns the origin of a client whose recorded callback_base_url is
// stored. A NULL or unparseable value resolves to the pinned outbound origin.
func (o CallbackOrigins) ForClient(stored pgtype.Text) *url.URL {
	if stored.Valid && stored.String != "" {
		if parsed, err := url.Parse(stored.String); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return parsed
		}
	}
	return o.Outbound
}

// NewClientBaseURL is the callback_base_url to record on a client being created
// now. Only organization-owned clients adopt the registration origin: shared
// global clients stay on the pinned outbound origin.
func (o CallbackOrigins) NewClientBaseURL(organizationOwned bool) pgtype.Text {
	if !organizationOwned || o.Registration == nil {
		return pgtype.Text{String: "", Valid: false}
	}
	return conv.ToPGText(trimOrigin(o.Registration))
}

// ResolveNewClientBaseURL resolves only new registrations. Existing clients keep
// their stored callback, and shared global clients keep the outbound origin.
func (o CallbackOrigins) ResolveNewClientBaseURL(ctx context.Context, db *pgxpool.Pool, organizationID string) (pgtype.Text, error) {
	if organizationID == "" || o.OrganizationHosts == nil {
		return o.NewClientBaseURL(organizationID != ""), nil
	}
	org, err := orgrepo.New(db).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return pgtype.Text{}, fmt.Errorf("resolve organization callback origin: %w", err)
	}
	return conv.ToPGText(trimOrigin(o.OrganizationHosts.ServerURL(org.DefaultHost))), nil
}

// ForNewClient returns the origin a client created now would use.
func (o CallbackOrigins) ForNewClient(organizationOwned bool) *url.URL {
	return o.ForClient(o.NewClientBaseURL(organizationOwned))
}

// RemoteLoginCallbackURL is the redirect_uri a client on origin registers.
func RemoteLoginCallbackURL(origin *url.URL) string {
	return trimOrigin(origin) + remoteLoginCallbackPath
}

// FederatedIDPCallbackURL is the per-client redirect_uri every federated sign-in uses.
func FederatedIDPCallbackURL(origin *url.URL, clientID uuid.UUID) string {
	return trimOrigin(origin) + FederatedIDPCallbackPath(clientID)
}

// FederatedIDPCallbackPath is the path of FederatedIDPCallbackURL.
func FederatedIDPCallbackPath(clientID uuid.UUID) string {
	return federatedIDPCallbackPathPrefix + clientID.String()
}

// ClientFederatedCallbackURL is FederatedIDPCallbackURL on the client's origin, nil for clients federation can never trust.
func (o CallbackOrigins) ClientFederatedCallbackURL(client repo.RemoteSessionClient) *string {
	if client.ProjectID.Valid || !client.OrganizationID.Valid || client.OrganizationID.String == "" || client.IdentityProviderConnectionID.Valid || CredentialOwner(client.CredentialOwner) == CredentialOwnerSelf {
		return nil
	}
	origin := o.ForClient(client.CallbackBaseUrl)
	if origin == nil {
		return nil
	}
	return new(FederatedIDPCallbackURL(origin, client.ID))
}

// LegacyProxyCallbackURL is the oauth_proxy_servers-era redirect_uri on origin.
func LegacyProxyCallbackURL(origin *url.URL) string {
	return trimOrigin(origin) + legacyProxyCallbackPath
}

// ClientCallbackURL is the redirect_uri of a client whose recorded
// callback_base_url is stored.
func (o CallbackOrigins) ClientCallbackURL(stored pgtype.Text) string {
	return RemoteLoginCallbackURL(o.ForClient(stored))
}

// RemoteLoginCallbackOrigin is the origin whose remote-login callback a login
// with client lands on. A legacy client's /oauth/callback forwards to the
// pinned outbound origin.
func (m *ChallengeManager) RemoteLoginCallbackOrigin(client Client) *url.URL {
	if client.LegacyCallbackUrl {
		return m.origins.Outbound
	}
	return m.origins.ForClient(client.CallbackBaseURL)
}

func trimOrigin(origin *url.URL) string {
	return strings.TrimRight(origin.String(), "/")
}
