package middleware

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

var mcpOpenAccessControlRoutes = []string{
	"/.well-known/oauth-authorization-server/mcp",
	"/.well-known/oauth-protected-resource/mcp",
	"/.well-known/oauth-authorization-server/platform-mcp",
	"/.well-known/oauth-protected-resource/platform-mcp",
	"/openapi.yaml",
}

// CORSMiddleware sets the CORS headers. platformOrigins are the origins of the
// extra platform hosts (GRAM_PLATFORM_HOSTS); a request from one of them gets
// its own origin back, so the dashboard served there can call custom-domain MCP
// endpoints. Every other request keeps serverURL.
func CORSMiddleware(env string, serverURL string, platformOrigins []string, chatSessionValidator ChatSessionValidator) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := channelsClassificationPath(r)
			if isChannelsEndpoint(path, "mcp") {
				// Channels MCP authenticates with bearer tokens, never cookies.
				// Keep this exact: the dashboard API needs credentialed CORS.
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Del("Access-Control-Allow-Credentials")
				w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
				w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Authorization, MCP-Protocol-Version, Mcp-Method, Mcp-Name, Mcp-Session-Id, Last-Event-ID")
				w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id, MCP-Protocol-Version, x-trace-id")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			if method, shared := sharedOAuthCORSMethod(path); shared {
				// OAuth browser navigation and unknown shared routes receive no
				// CORS policy. Public endpoints never inherit platform credentials.
				if method != "" {
					w.Header().Set("Access-Control-Allow-Origin", "*")
					w.Header().Del("Access-Control-Allow-Credentials")
					w.Header().Set("Access-Control-Allow-Methods", method)
					w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
					// Retry-After is not CORS-safelisted, and the token and
					// registration endpoints send it with a 429.
					w.Header().Set("Access-Control-Expose-Headers", "Retry-After, x-trace-id")
				}
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			switch env {
			case "local":
				origin := r.Header.Get("Origin")
				if _, err := url.Parse(origin); err == nil {
					w.Header().Set("Access-Control-Allow-Origin", origin)
				}
			case "dev":
				w.Header().Set("Access-Control-Allow-Origin", allowedPlatformOrigin(w, r, serverURL, platformOrigins))
			case "prod":
				w.Header().Set("Access-Control-Allow-Origin", allowedPlatformOrigin(w, r, serverURL, platformOrigins))
			default:
				// No CORS headers set for unspecified environments
			}

			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
			// The 2026-07-28 Mcp-Param-{Name} family (mirrored tool
			// arguments) is deliberately absent: the family is open-ended,
			// Access-Control-Allow-Headers has no prefix wildcard, and "*"
			// is invalid alongside Allow-Credentials. Browser support for it
			// requires echoing Access-Control-Request-Headers instead of a
			// static list.
			w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, Authorization, User-Agent, Gram-Session, Gram-Project, Gram-Key, Gram-Token, idempotency-key, Gram-Admin-Override, Gram-Chat-ID, Gram-Assistant-ID, Gram-Chat-Session, MCP-Protocol-Version, Mcp-Method, Mcp-Name, Mcp-Session-Id, X-Gram-Scope-Override, X-Gram-Source, Speakeasy-AI-Key, Speakeasy-AI-Project, Speakeasy-AI-Session, Speakeasy-AI-Chat-Session, Speakeasy-AI-Environment, Speakeasy-AI-Mode, Speakeasy-AI-User-Email, Speakeasy-AI-Device-Serial, Speakeasy-AI-Device-Hostname, Speakeasy-AI-Device-Environment")
			w.Header().Set("Access-Control-Expose-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, Retry-After, x-trace-id, Gram-Session, Gram-Chat-ID, Gram-Chat-Session, Mcp-Session-Id, Gram-Required-Scope, Gram-Required-Resource-Kind")
			w.Header().Set("Access-Control-Allow-Credentials", "true")

			// Special CORS policy for OAuth well-known endpoints
			// These need to be accessible from the browser on any origin
			if slices.ContainsFunc(mcpOpenAccessControlRoutes, func(route string) bool {
				return strings.HasPrefix(r.URL.Path, route)
			}) {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Methods", "GET")
				w.Header().Del("Access-Control-Allow-Credentials")
				// "*" does not depend on Origin; keep these cacheable as one entry.
				w.Header().Del("Vary")
			}

			// Special CORS handling for chat sessions-enabled routes
			if slices.ContainsFunc(chatSessionsAllowedRoutes, func(route string) bool {
				return strings.HasPrefix(r.URL.Path, route)
			}) {
				chatSessionsCORS(chatSessionValidator)(next).ServeHTTP(w, r)
				return
			}

			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// allowedPlatformOrigin returns the request Origin when it is one of the
// platform origins and serverURL otherwise. With platform origins configured
// the answer depends on Origin, so every response says so, fallbacks included:
// a cache must not hand the server-URL answer to a platform-origin request.
func allowedPlatformOrigin(w http.ResponseWriter, r *http.Request, serverURL string, platformOrigins []string) string {
	if len(platformOrigins) == 0 {
		return serverURL
	}
	w.Header().Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if origin == "" || origin == serverURL || !slices.Contains(platformOrigins, origin) {
		return serverURL
	}
	return origin
}
