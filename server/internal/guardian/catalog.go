package guardian

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// catalogHTTPSPort is the only port the catalog load balancer serves.
const catalogHTTPSPort = "443"

// catalogRule is the hosted MCP catalog exception to the blocklist. It admits
// the catalog address only for HTTPS requests on port 443 whose host is the
// catalog domain or one of its subdomains, so a tenant DNS name that resolves
// to the same address is refused like any other private destination.
type catalogRule struct {
	// block is the catalog load balancer's private IPv4 /32.
	block *net.IPNet

	// domain is the lower-case catalog domain, without a trailing dot.
	domain string

	// port is the destination port the rule admits.
	port string
}

// WithHostedMCPCatalog configures the catalog destination without granting
// access to ordinary clients. An empty cidr disables it. Otherwise cidr must
// be a private IPv4 /32 and domain a DNS name with at least two labels; the
// catalog address is then reachable only over HTTPS on port 443 at domain or
// a subdomain of it. MCP clients must also opt in with WithInternalCatalog.
func WithHostedMCPCatalog(cidr string, domain string) (func(*Policy), error) {
	if cidr == "" {
		return func(p *Policy) { p.internalCatalog = nil }, nil
	}

	ip, block, err := net.ParseCIDR(cidr)
	if err != nil || ip.To4() == nil || !ip.IsPrivate() || block.String() != ip.String()+"/32" {
		return nil, fmt.Errorf("internal catalog destination must be a private IPv4 /32")
	}

	normalized, err := normalizeCatalogDomain(domain)
	if err != nil {
		return nil, err
	}

	rule := &catalogRule{block: block, domain: normalized, port: catalogHTTPSPort}
	return func(p *Policy) { p.internalCatalog = rule }, nil
}

func normalizeCatalogDomain(domain string) (string, error) {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if normalized == "" {
		return "", fmt.Errorf("internal catalog domain is required when a catalog destination is set")
	}
	if net.ParseIP(normalized) != nil {
		return "", fmt.Errorf("internal catalog domain must be a DNS name, not an IP address")
	}

	if len(normalized) > maxDNSNameLength {
		return "", fmt.Errorf("internal catalog domain exceeds %d bytes", maxDNSNameLength)
	}

	labels := strings.Split(normalized, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("internal catalog domain must have at least two labels")
	}
	for _, label := range labels {
		if !validDNSLabel(label) {
			return "", fmt.Errorf("internal catalog domain %q is not a valid DNS name", domain)
		}
	}

	return normalized, nil
}

const (
	// maxDNSLabelLength is the RFC 1035 limit on one DNS label.
	maxDNSLabelLength = 63

	// maxDNSNameLength is the RFC 1035 limit on a full DNS name in text form,
	// without the trailing root dot.
	maxDNSNameLength = 253
)

func validDNSLabel(label string) bool {
	if label == "" || len(label) > maxDNSLabelLength || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// WithInternalCatalog enables the configured catalog rule for an MCP client
// or URL validation. The rule applies only to HTTPS requests on port 443 to
// the catalog domain; other destinations retain the policy's normal IP
// protections.
func WithInternalCatalog() ClientOption {
	return func(o *httpClientOptions) { o.internalCatalog = true }
}

// matchesHost reports whether host is the catalog domain or a subdomain of it.
func (r *catalogRule) matchesHost(host string) bool {
	if r == nil {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == r.domain || strings.HasSuffix(host, "."+r.domain)
}

// permitsURL reports whether a request to u may use the catalog address: an
// https URL without userinfo whose host and port the rule admits.
func (r *catalogRule) permitsURL(u *url.URL) bool {
	if r == nil || u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	port := u.Port()
	if port == "" {
		port = catalogHTTPSPort
	}
	return port == r.port && r.matchesHost(u.Hostname())
}

// permitsAddress reports whether a dial to address ("host:port", as the HTTP
// transport passes it before resolution) may use the catalog address.
func (r *catalogRule) permitsAddress(address string) bool {
	if r == nil {
		return false
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	return port == r.port && r.matchesHost(host)
}

// catalogRouter sends each request the catalog rule permits through the
// catalog transport and every other request through the ordinary one. Every
// redirect hop passes through here again and is judged on its own URL.
type catalogRouter struct {
	rule    *catalogRule
	catalog http.RoundTripper
	other   http.RoundTripper
}

func (r catalogRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.rule.permitsURL(req.URL) {
		return r.catalog.RoundTrip(req) //nolint:wrapcheck // retry policies type-assert transport errors, so they pass through unchanged
	}
	return r.other.RoundTrip(req) //nolint:wrapcheck // retry policies type-assert transport errors, so they pass through unchanged
}

// catalogDialContext dials through catalogDialer only when the dial address
// is a catalog name on the catalog port; every other dial uses dialer.
func catalogDialContext(rule *catalogRule, dialer, catalogDialer *net.Dialer) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if rule.permitsAddress(address) {
			return catalogDialer.DialContext(ctx, network, address)
		}
		return dialer.DialContext(ctx, network, address)
	}
}
