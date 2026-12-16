package middleware

import (
	"net/http"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// sharedOAuthCORSMethod returns the browser-readable method and whether path
// belongs to a shared or Channels OAuth namespace. An empty method keeps
// authorize, consent, and unknown routes out of credentialed platform CORS.
// Classification is independent of the request method, including preflights.
func sharedOAuthCORSMethod(path string) (method string, shared bool) {
	if resource, ok := strings.CutPrefix(path, wellknown.OAuthProtectedResourcePath); ok && isChannelsEndpoint(resource, "mcp") {
		return http.MethodGet, true
	}
	if isChannelsEndpoint(path, "api") || isChannelsEndpoint(path, "mcp") {
		// The API retains platform CORS; MCP has its own bearer-only policy.
		return "", false
	}
	switch path {
	case "/.well-known/oauth-authorization-server/channels/oauth":
		return http.MethodGet, true
	case "/channels/oauth/register", "/channels/oauth/token", "/channels/oauth/revoke":
		return http.MethodPost, true
	}
	for _, namespace := range []string{
		"/channels",
		wellknown.OAuthAuthorizationServerPath + "/channels",
		wellknown.OAuthProtectedResourcePath + "/channels",
	} {
		if path == namespace || strings.HasPrefix(path, namespace+"/") {
			// Never let consent or malformed/sibling routes fall through to
			// credentialed platform CORS, including in local development.
			return "", true
		}
	}

	if issuerID, ok := strings.CutPrefix(path, wellknown.OAuthAuthorizationServerPath+authserver.SharedPathPrefix); ok {
		if issuerID != "" && !strings.Contains(issuerID, "/") {
			return http.MethodGet, true
		}
		return "", true
	}

	rest, ok := strings.CutPrefix(path, authserver.SharedPathPrefix)
	if !ok {
		return "", false
	}
	issuerID, endpoint, found := strings.Cut(rest, "/")
	if !found || issuerID == "" {
		return "", true
	}
	switch "/" + endpoint {
	case wellknown.OAuthAuthorizationServerPath:
		return http.MethodGet, true
	case "/token", "/register", "/revoke":
		return http.MethodPost, true
	default:
		return "", true
	}
}

// authenticationHostOAuthCORSMethod returns the browser-readable method for a
// request on the authentication host, or "" for none. The host serves OAuth
// authorization servers and nothing else, so every path it does not classify
// as public, authorize, consent and the consent assets included, receives no
// CORS policy rather than the credentialed platform one.
//
// Shared and Channels OAuth routes keep their own classification; Channels MCP
// and API routes get none. A per-endpoint or organization gateway
// authorization server's metadata is readable with GET, and its token,
// registration and revocation endpoints with POST.
func authenticationHostOAuthCORSMethod(path string) string {
	if method, shared := sharedOAuthCORSMethod(path); shared {
		return method
	}
	if base, ok := strings.CutPrefix(path, wellknown.OAuthAuthorizationServerPath); ok && isMCPAuthorizationServerBase(base) {
		return http.MethodGet
	}
	base, endpoint, found := cutLastSegment(path)
	if !found || !isMCPAuthorizationServerBase(base) {
		return ""
	}
	switch endpoint {
	case "token", "register", "revoke":
		return http.MethodPost
	default:
		return ""
	}
}

// isMCPAuthorizationServerBase reports whether path is the root of a
// per-endpoint or organization gateway authorization server: /mcp/{slug},
// /mcp/gateway/{organization} or
// /mcp/gateway/{organization}/projects/{project}. The endpoint whose slug is
// "gateway" is the one-segment form.
func isMCPAuthorizationServerBase(path string) bool {
	rest, ok := strings.CutPrefix(path, "/mcp/")
	if !ok {
		return false
	}
	segments := strings.Split(rest, "/")
	if slices.Contains(segments, "") {
		return false
	}
	switch len(segments) {
	case 1:
		return true
	case 2:
		return segments[0] == "gateway"
	case 4:
		return segments[0] == "gateway" && segments[2] == "projects"
	default:
		return false
	}
}

// cutLastSegment splits path before its final segment.
func cutLastSegment(path string) (base, segment string, found bool) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}
