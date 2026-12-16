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

// CORSOption configures CORSMiddleware.
type CORSOption func(*corsOptions)

type corsOptions struct {
	// onAuthenticationHost reports whether a request is addressed to the
	// authentication host. Nil when WithAuthenticationHost is not given.
	onAuthenticationHost func(*http.Request) bool
}

// WithAuthenticationHost gives the authentication host its own CORS policy.
// matches reports whether a request is addressed to it. The host serves OAuth
// authorization servers alone, so its public metadata, token, registration and
// revocation endpoints are readable from any origin without credentials, and
// every other route on it receives no CORS policy.
func WithAuthenticationHost(matches func(*http.Request) bool) CORSOption {
	return func(options *corsOptions) {
		options.onAuthenticationHost = matches
	}
}

// CORSMiddleware sets the CORS headers. platformOrigins are the origins of the
// extra platform hosts (GRAM_PLATFORM_HOSTS); a request from one of them gets
// its own origin back, so the dashboard served there can call custom-domain MCP
// endpoints. Every other request keeps serverURL.
func CORSMiddleware(env string, serverURL string, platformOrigins []string, chatSessionValidator ChatSessionValidator, opts ...CORSOption) func(next http.Handler) http.Handler {
	options := corsOptions{onAuthenticationHost: nil}
	for _, opt := range opts {
		opt(&options)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := channelsClassificationPath(r)
			onAuthenticationHost := options.onAuthenticationHost != nil && options.onAuthenticationHost(r)
			if !onAuthenticationHost && isChannelsEndpoint(path, "mcp") {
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

			// The authentication host serves OAuth alone, so it never falls
			// through to the platform policy below.
			method, oauth := sharedOAuthCORSMethod(path)
			if onAuthenticationHost {
				method, oauth = authenticationHostOAuthCORSMethod(path), true
				// The host routes on method as well as path, so a request for
				// another method reaches another handler that must not become
				// readable cross-origin.
				if method != requestedCORSMethod(r) {
					method = ""
				}
			}
			if oauth {
				// OAuth browser navigation and unknown OAuth routes receive no
				// CORS policy. Public endpoints never inherit platform credentials.
				if method != "" {
					w.Header().Set("Access-Control-Allow-Origin", "*")
					w.Header().Del("Access-Control-Allow-Credentials")
					w.Header().Set("Access-Control-Allow-Methods", method)
					allowHeaders := "Content-Type, Authorization"
					if method == http.MethodGet {
						// MCP clients send their protocol version on metadata
						// discovery, so its preflight must allow the header.
						allowHeaders += ", MCP-Protocol-Version"
					}
					w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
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

// requestedCORSMethod is the method a request asks CORS approval for: the
// Access-Control-Request-Method of a preflight, otherwise its own method.
func requestedCORSMethod(r *http.Request) string {
	if r.Method == http.MethodOptions {
		return r.Header.Get("Access-Control-Request-Method")
	}
	return r.Method
}
