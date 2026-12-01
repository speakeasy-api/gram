package plugins

import (
	"errors"
	"fmt"
	"net/url"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// UnresolvedPluginServer is a plugin server left out of a read because its
// address cannot be resolved. ID is the plugin server's id.
type UnresolvedPluginServer struct {
	ID     uuid.UUID
	Reason string
}

// unresolvedAddressError is an address failure caused by the server's own
// configuration. reason is shown to administrators on plugin reads.
type unresolvedAddressError struct {
	reason string
	err    error
}

func (e *unresolvedAddressError) Error() string { return e.err.Error() }
func (e *unresolvedAddressError) Unwrap() error { return e.err }

func unresolvedAddress(reason string, err error) error {
	return &unresolvedAddressError{reason: reason, err: err}
}

// addressIssue returns the administrator-facing reason a plugin server has no
// usable address. ok is false for any other error.
func addressIssue(err error) (reason string, ok bool) {
	if e, found := errors.AsType[*unresolvedAddressError](err); found {
		return e.reason, true
	}
	return "", false
}

// packageMCPURL selects the same namespace the serving policy permits. A
// private-only member must never fall back to its public endpoint.
func packageMCPURL(modeValue pgtype.Text, publicBase, publicSlug, privateDNS, privateSlug string) (string, error) {
	mode, err := networkaccess.Effective(modeValue)
	if err != nil {
		return "", unresolvedAddress("This server has an unknown network access setting.", fmt.Errorf("resolve plugin MCP network access: %w", err))
	}
	if mode == networkaccess.ModePrivateOnly {
		if privateDNS == "" || privateSlug == "" {
			return "", unresolvedAddress("This server is private-only and has no private address. Give it a private endpoint or allow public access.", errors.New("private-only plugin MCP has no endpoint in the private ingress namespace"))
		}
		return "https://" + privateDNS + "/mcp/" + url.PathEscape(privateSlug), nil
	}
	if publicSlug == "" {
		return "", unresolvedAddress("This server has no public address. Give it an endpoint.", errors.New("plugin MCP has no public endpoint"))
	}
	return publicBase + "/mcp/" + publicSlug, nil
}

// remoteServerURL resolves a plugin server's package address. unproxied means
// the address is the vendor's own server, which must never get a Speakeasy
// credential; it wins whenever set, even if an mcp_endpoints row also exists.
func remoteServerURL(serverURL string, r repo.ListPluginsWithMcpServersForProjectRow) (mcpURL string, unproxied bool, err error) {
	if r.UnproxiedUrl.Valid {
		mode, err := networkaccess.Effective(r.NetworkAccessMode)
		if err != nil {
			return "", true, unresolvedAddress("This server has an unknown network access setting.", fmt.Errorf("unproxied plugin MCP has invalid network mode: %w", err))
		}
		if mode != networkaccess.ModePublicOnly {
			return "", true, unresolvedAddress("This server connects straight to its vendor, so it cannot be private-only. Allow public access.", errors.New("unproxied plugin MCP cannot use private network mode"))
		}
		return r.UnproxiedUrl.String, true, nil
	}

	// Custom-domain endpoints win on the public surface. The private surface
	// is pinned to the ingress's configured namespace instead.
	mcpBase := serverURL
	if cd := conv.FromPGText[string](r.EndpointCustomDomain); cd != nil {
		mcpBase = "https://" + *cd
	}
	mcpURL, err = packageMCPURL(r.NetworkAccessMode, mcpBase, r.EndpointSlug, r.PrivateDnsName.String, r.PrivateEndpointSlug)
	if err != nil {
		return "", false, err
	}
	return mcpURL, false, nil
}
