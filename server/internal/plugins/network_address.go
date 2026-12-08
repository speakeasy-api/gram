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

// AddressIssue is why a plugin server has no usable package address. The
// values are the PluginServer.address_issue enum of the management API.
type AddressIssue string

const (
	AddressIssuePrivateNetworkNotSetUp      AddressIssue = "private_network_not_set_up"
	AddressIssueNoPrivateEndpoint           AddressIssue = "no_private_endpoint"
	AddressIssueNoPublicEndpoint            AddressIssue = "no_public_endpoint"
	AddressIssueUnproxiedRequiresPublicOnly AddressIssue = "unproxied_requires_public_only"
	AddressIssueUnknownNetworkMode          AddressIssue = "unknown_network_mode"
)

// describe completes "server X in plugin Y ..." for error messages.
func (i AddressIssue) describe() string {
	switch i {
	case AddressIssuePrivateNetworkNotSetUp:
		return "is private-only, but the organization's private network is not set up"
	case AddressIssueNoPrivateEndpoint:
		return "is private-only and has no private address"
	case AddressIssueNoPublicEndpoint:
		return "has no public address"
	case AddressIssueUnproxiedRequiresPublicOnly:
		return "connects straight to its vendor, so its network access must be Public only"
	case AddressIssueUnknownNetworkMode:
		return "has an unknown network access setting"
	default:
		return "has no usable address"
	}
}

// UnresolvedPluginServer is a plugin server left out of a read because its
// address cannot be resolved. ID is the plugin server's id.
type UnresolvedPluginServer struct {
	ID    uuid.UUID
	Issue AddressIssue
}

// ErrUnresolvedPluginServerAddress matches, via errors.Is, a publish that
// failed because a plugin server has no usable address under its own network
// settings. Only the tenant's configuration can fix it, so a retry fails too.
var ErrUnresolvedPluginServerAddress = errors.New("plugin server has no usable address")

// unresolvedAddressError is an address failure caused by the server's own
// configuration rather than by an outage.
type unresolvedAddressError struct {
	issue AddressIssue
	err   error
}

func (e *unresolvedAddressError) Error() string { return e.err.Error() }
func (e *unresolvedAddressError) Unwrap() error { return e.err }
func (e *unresolvedAddressError) Is(target error) bool {
	return target == ErrUnresolvedPluginServerAddress
}

func unresolvedAddress(issue AddressIssue, err error) error {
	return &unresolvedAddressError{issue: issue, err: err}
}

// addressIssue returns why a plugin server has no usable address. ok is false
// for any other error.
func addressIssue(err error) (issue AddressIssue, ok bool) {
	if e, found := errors.AsType[*unresolvedAddressError](err); found {
		return e.issue, true
	}
	return "", false
}

// packageMCPURL selects the same namespace the serving policy permits. A
// private-only member must never fall back to its public endpoint.
func packageMCPURL(modeValue pgtype.Text, publicBase, publicSlug, privateDNS, privateSlug string) (string, error) {
	mode, err := networkaccess.Effective(modeValue)
	if err != nil {
		return "", unresolvedAddress(AddressIssueUnknownNetworkMode, fmt.Errorf("resolve plugin MCP network access: %w", err))
	}
	if mode == networkaccess.ModePrivateOnly {
		if privateDNS == "" {
			return "", unresolvedAddress(AddressIssuePrivateNetworkNotSetUp, errors.New("private-only plugin MCP has no endpoint in the private ingress namespace: no private network DNS name"))
		}
		if privateSlug == "" {
			return "", unresolvedAddress(AddressIssueNoPrivateEndpoint, errors.New("private-only plugin MCP has no endpoint in the private ingress namespace"))
		}
		return "https://" + privateDNS + "/mcp/" + url.PathEscape(privateSlug), nil
	}
	if publicSlug == "" {
		return "", unresolvedAddress(AddressIssueNoPublicEndpoint, errors.New("plugin MCP has no public endpoint"))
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
			return "", true, unresolvedAddress(AddressIssueUnknownNetworkMode, fmt.Errorf("unproxied plugin MCP has invalid network mode: %w", err))
		}
		if mode != networkaccess.ModePublicOnly {
			return "", true, unresolvedAddress(AddressIssueUnproxiedRequiresPublicOnly, errors.New("unproxied plugin MCP cannot use private network mode"))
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
