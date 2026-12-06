package oauthwire

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const RedirectHostDeniedDescription = "redirect_uri host is not allowed by this issuer"

var (
	redirectDNSLabel        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	numericRedirectDNSLabel = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
)

// NormalizeRedirectHosts validates an issuer policy at write time. A nil slice
// means no change on update; an explicitly empty slice clears the restriction.
func NormalizeRedirectHosts(hosts []string) ([]string, error) {
	if hosts == nil {
		return nil, nil
	}
	if len(hosts) > 100 {
		return nil, fmt.Errorf("allowed_redirect_hosts must contain at most 100 hosts")
	}
	normalized := make([]string, 0, len(hosts))
	for i, entry := range hosts {
		host := strings.TrimSpace(entry)
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			addr, err := netip.ParseAddr(host[1 : len(host)-1])
			if err == nil && addr.Is6() {
				host = addr.String()
			}
		}
		host, ok := canonicalRedirectHost(host)
		if !ok {
			return nil, fmt.Errorf("allowed_redirect_hosts entry %d must be an exact hostname or IP address without a scheme, port, path, or wildcard", i+1)
		}
		normalized = append(normalized, host)
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), nil
}

func canonicalRedirectHost(s string) (string, bool) {
	ip := s
	if !strings.Contains(ip, ":") {
		ip = strings.TrimSuffix(ip, ".")
	}
	if addr, err := netip.ParseAddr(ip); err == nil {
		// Preserve the literal address family: a mapped IPv6 host is not an exact IPv4 host match.
		return addr.String(), addr.Zone() == ""
	}
	// Require ASCII (internationalized names can be supplied as Punycode).
	// Unicode case folding can turn a different hostname into an ASCII match.
	for i := range len(s) {
		if s[i] >= 0x80 {
			return "", false
		}
	}
	host := strings.ToLower(strings.TrimSuffix(s, "."))
	// Browsers treat these suffixes as IPv4, not DNS. Only accept the
	// canonical IP literals handled above.
	lastLabel := host[strings.LastIndexByte(host, '.')+1:]
	if len(host) > 253 || numericRedirectDNSLabel.MatchString(lastLabel) {
		return "", false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !redirectDNSLabel.MatchString(label) {
			return "", false
		}
	}
	return host, true
}

// RedirectHostAllowed is an additional restriction, not a replacement for
// protocol validation or matching a client's registered redirect URIs. Native
// custom schemes route to an app rather than a network host, so they are only
// available on issuers that have not restricted destinations.
func RedirectHostAllowed(allowed []string, rawURI string) bool {
	if len(allowed) == 0 {
		return true
	}
	host, ok := RedirectHost(rawURI)
	return ok && slices.Contains(allowed, host)
}

// RedirectHost returns the allowlist hostname for an HTTP(S) redirect.
// The boolean is false when no allowlist entry can represent the URI.
func RedirectHost(rawURI string) (string, bool) {
	u, err := url.Parse(rawURI)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.Contains(rawURI, `\`) {
		return "", false
	}
	return canonicalRedirectHost(u.Hostname())
}

// ValidateRegistrationRedirectHosts checks every advertised callback before a
// registration or refreshed client document is stored.
func ValidateRegistrationRedirectHosts(allowed, uris []string) *Error {
	for _, uri := range uris {
		if !RedirectHostAllowed(allowed, uri) {
			return &Error{Code: "invalid_redirect_uri", Description: RedirectHostDeniedDescription, redirectHostDenied: true}
		}
	}
	return nil
}
