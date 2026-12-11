// Package fixture is the demo seed's MCP fixture: a self-contained OAuth and
// MCP server with fake data, which every Speakeasy server hosts under
// fixtureauth.PathPrefix (/rpc/demoseed). The seeded demo servers point at it,
// so they work end to end locally, in preview and in the public demo org.
// Nothing it serves is real data. Paths below are relative to the prefix:
//
//   - /mcp/oauth: an MCP endpoint protected by the fixture's own OAuth 2.1
//     authorization server. Signing in means picking (or typing) an email.
//   - /dcr/mcp/auto: the same, behind a second authorization server at /dcr
//     that takes only dynamically registered clients, so setting up its
//     sign-in exercises DCR where /mcp/oauth's uses a metadata document.
//   - /mcp/shared: an MCP endpoint that accepts the checked-in shared token
//     (fixtureauth.SharedToken), or a caller's own fixture access token.
//   - /mcp/ema: an MCP endpoint whose protected-resource metadata names the
//     dev-idp's resource authorization server, so Speakeasy reaches it
//     through Enterprise Managed Authorization (an ID-JAG exchange). Served
//     only when Config.DevIDPURL is set, which is local development only.
//   - /acme-api: a stub of the demo seed's "Acme Internal API" OpenAPI
//     document, so the seeded generated servers' tool calls return data.
//
// The authorization server implements authorization-server metadata
// (RFC 8414), protected-resource metadata (RFC 9728), dynamic client
// registration (RFC 7591), client ID metadata documents, authorization code
// with PKCE S256, refresh token rotation, resource indicators (RFC 8707) and
// token revocation (RFC 7009). Tokens are HS256 JWTs signed with a key
// checked into fixtureauth, so they survive restarts and the seed can mint
// them. State that must not survive (used refresh tokens, revocations, notes)
// lives in memory.
package fixture

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/demoseed/fixture/fixtureauth"
	"github.com/speakeasy-api/gram/server/internal/guardian"
)

//go:embed templates/*.html
var templateFS embed.FS

var (
	signInPage = template.Must(template.ParseFS(templateFS, "templates/signin.html"))
	tokensPage = template.Must(template.ParseFS(templateFS, "templates/tokens.html"))
)

// Config configures a fixture server.
type Config struct {
	// BaseURL is the fixture's external URL, e.g. https://localhost:41234. It
	// is the authorization server's issuer.
	BaseURL string
	// AccessTokenTTL is how long access tokens live. Short values make expiry
	// and refresh visible.
	AccessTokenTTL time.Duration
	// SuggestedEmails are offered on the sign-in page.
	SuggestedEmails []string
	// HTTPClient fetches client ID metadata documents and introspects
	// dev-idp access tokens. Without one, metadata document clients and the
	// Enterprise Managed Authorization endpoint are refused.
	HTTPClient *guardian.HTTPClient
	Logger     *slog.Logger
	// DevIDPURL is the dev-idp's external URL (GRAM_DEVIDP_EXTERNAL_URL).
	// Empty leaves the Enterprise Managed Authorization endpoint unserved.
	DevIDPURL string
	// NoMetadataDocuments makes the authorization server take only
	// dynamically registered clients, as fixtureauth.PathDCR's does.
	NoMetadataDocuments bool
	// RedirectOrigins, when set, are the only origins (scheme and host, e.g.
	// https://ai.speakeasy.com) the authorization servers send a sign-in back
	// to, besides loopback: Speakeasy's own callbacks, and native MCP
	// clients signing in directly (the OpenAPI Server's callers), which listen
	// on the person's own machine. Hosted on a public domain, the fixture
	// would otherwise redirect a visitor anywhere a registered client names.
	// Empty accepts any absolute redirect URI.
	RedirectOrigins []string
}

// Server is the fixture. Build it with New and serve Handler.
type Server struct {
	cfg     Config
	issuer  string
	mu      sync.Mutex
	revoked map[string]time.Time // token jti -> expiry, for used refresh tokens and revocations
	notes   map[string][]string  // identity -> notes
}

// New returns a fixture server.
func New(cfg Config) *Server {
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = time.Hour
	}
	if cfg.HTTPClient != nil {
		// A client metadata document is served at its client_id URL; never
		// follow a redirect somewhere else.
		noRedirect := *cfg.HTTPClient
		noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		cfg.HTTPClient = &noRedirect
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{
		cfg:     cfg,
		issuer:  strings.TrimRight(cfg.BaseURL, "/"),
		mu:      sync.Mutex{},
		revoked: map[string]time.Time{},
		notes:   map[string][]string{},
	}
}

// Handler serves every fixture route.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })

	// The authorization server, and PathOAuthMCP, which takes its tokens.
	s.handleOAuth(mux, fixtureauth.PathOAuthMCP)

	// A second, DCR-only authorization server under PathDCR, with its own
	// issuer, guarding PathAutoMCP. Its metadata is also served at the
	// well-known locations RFC 8414 and RFC 9728 derive from the issuer and
	// resource, which sit at the host root.
	dcr := s.dcrServer()
	dcrMux := http.NewServeMux()
	dcrMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	dcr.handleOAuth(dcrMux, fixtureauth.PathAutoMCP)
	mux.Handle(fixtureauth.PathDCR+"/", http.StripPrefix(fixtureauth.PathDCR, dcrMux))
	mux.HandleFunc("GET /.well-known/oauth-authorization-server"+fixtureauth.PathDCR, dcr.authorizationServerMetadata)
	mux.HandleFunc("GET /.well-known/openid-configuration"+fixtureauth.PathDCR, dcr.authorizationServerMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource"+fixtureauth.PathDCR+fixtureauth.PathAutoMCP, dcr.protectedResourceMetadata(fixtureauth.PathAutoMCP))

	// Personal tokens, like a vendor's "create API token" page.
	mux.HandleFunc("GET /tokens", s.tokensGet)
	mux.HandleFunc("POST /tokens", s.tokensPost)

	// MCP endpoints.
	mux.Handle(fixtureauth.PathSharedMCP, s.mcpHandler(s.authenticateShared))
	mux.Handle(fixtureauth.PathOwnTokenMCP, s.mcpHandler(s.authenticateOwnToken))
	mux.Handle(fixtureauth.PathOpenMCP, s.mcpHandler(authenticateOpen))
	if s.cfg.DevIDPURL != "" {
		mux.HandleFunc("GET /.well-known/oauth-protected-resource"+fixtureauth.PathEMAMCP, s.emaProtectedResourceMetadata)
		mux.Handle(fixtureauth.PathEMAMCP, s.mcpHandler(s.authenticateEMA))
	}

	// Demo API stub.
	mux.Handle(fixtureauth.PathAPI+"/", http.StripPrefix(fixtureauth.PathAPI, apiStub()))

	return s.logRequests(mux)
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.cfg.Logger.DebugContext(r.Context(), "request",
			attr.SlogHTTPRequestMethod(r.Method),
			attr.SlogURLOriginal(r.URL.Path),
			attr.SlogHTTPResponseStatusCode(rec.status))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// handleOAuth serves the authorization server and path, the MCP endpoint that
// takes its tokens. Each endpoint is its own protected resource: a token works
// only at the endpoint it was issued for.
func (s *Server) handleOAuth(mux *http.ServeMux, path string) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.authorizationServerMetadata)
	mux.HandleFunc("GET /.well-known/openid-configuration", s.authorizationServerMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.protectedResourceMetadata(path))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource"+path, s.protectedResourceMetadata(path))
	mux.HandleFunc("POST /oauth/register", s.register)
	mux.HandleFunc("GET /oauth/authorize", s.authorizeGet)
	mux.HandleFunc("POST /oauth/authorize", s.authorizePost)
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.HandleFunc("POST /oauth/revoke", s.revoke)
	mux.Handle(path, s.mcpHandler(s.authenticateOAuth(path)))
}

// dcrServer is the DCR-only authorization server served under PathDCR.
func (s *Server) dcrServer() *Server {
	cfg := s.cfg
	cfg.BaseURL = fixtureauth.DCRIssuer(s.issuer)
	cfg.NoMetadataDocuments = true
	return New(cfg)
}

// ---------------------------------------------------------------------------
// Metadata

func (s *Server) authorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                     s.issuer,
		"authorization_endpoint":                     s.issuer + "/oauth/authorize",
		"token_endpoint":                             s.issuer + "/oauth/token",
		"registration_endpoint":                      s.issuer + "/oauth/register",
		"revocation_endpoint":                        s.issuer + "/oauth/revoke",
		"scopes_supported":                           fixtureauth.DefaultScopes,
		"response_types_supported":                   []string{"code"},
		"grant_types_supported":                      []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":      []string{"none"},
		"revocation_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":           []string{"S256"},
		"client_id_metadata_document_supported":      !s.cfg.NoMetadataDocuments,
		"service_documentation":                      s.issuer + "/healthz",
	})
}

func (s *Server) protectedResourceMetadata(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 fixtureauth.Resource(s.issuer, path),
			"resource_name":            "Speakeasy MCP fixture (" + path + ")",
			"authorization_servers":    []string{s.issuer},
			"scopes_supported":         fixtureauth.DefaultScopes,
			"bearer_methods_supported": []string{"header"},
		})
	}
}

// emaProtectedResourceMetadata names the dev-idp resource authorization
// server, not the fixture's own, as the issuer of PathEMAMCP's tokens.
func (s *Server) emaProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 fixtureauth.Resource(s.issuer, fixtureauth.PathEMAMCP),
		"resource_name":            "Speakeasy MCP fixture (" + fixtureauth.PathEMAMCP + ")",
		"authorization_servers":    []string{fixtureauth.EMAAuthorizationServer(s.cfg.DevIDPURL)},
		"scopes_supported":         []string{fixtureauth.EMAScope},
		"bearer_methods_supported": []string{"header"},
	})
}

// ---------------------------------------------------------------------------
// Clients: dynamic registration (stateless) and metadata documents

type client struct {
	ID           string
	Name         string
	RedirectURIs []string
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		Scope                   string   `json:"scope"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "body is not JSON")
		return
	}
	if len(req.RedirectURIs) == 0 {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris is required")
		return
	}
	for _, u := range req.RedirectURIs {
		if err := s.checkRedirectURI(u); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
	}
	if req.TokenEndpointAuthMethod != "" && req.TokenEndpointAuthMethod != "none" {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "only token_endpoint_auth_method none is supported")
		return
	}
	now := time.Now()
	clientID, err := fixtureauth.RegisterClient(s.issuer, req.ClientName, req.RedirectURIs, now)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                req.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"scope":                      strings.Join(fixtureauth.DefaultScopes, " "),
	})
}

// resolveClient accepts a dynamically registered client id or the URL of a
// client ID metadata document.
func (s *Server) resolveClient(ctx context.Context, clientID string) (client, error) {
	if strings.HasPrefix(clientID, "https://") || strings.HasPrefix(clientID, "http://") {
		if s.cfg.NoMetadataDocuments {
			return client{}, errors.New("this authorization server takes only dynamically registered clients")
		}
		if err := checkMetadataDocumentURL(clientID); err != nil {
			return client{}, err
		}
		return s.fetchClientMetadataDocument(ctx, clientID)
	}
	c, err := fixtureauth.Parse(clientID, fixtureauth.KindClient)
	if err != nil {
		return client{}, fmt.Errorf("unknown client: %w", err)
	}
	if c.Issuer != s.issuer {
		return client{}, errors.New("client was registered with another fixture")
	}
	return client{ID: clientID, Name: c.ClientName, RedirectURIs: c.RedirectURIs}, nil
}

// errNoHTTPClient is returned when a request needs Config.HTTPClient and the
// fixture has none.
var errNoHTTPClient = errors.New("the fixture has no HTTP client")

func (s *Server) fetchClientMetadataDocument(ctx context.Context, docURL string) (client, error) {
	if s.cfg.HTTPClient == nil {
		return client{}, fmt.Errorf("fetch client metadata document: %w", errNoHTTPClient)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, docURL, nil)
	if err != nil {
		return client{}, fmt.Errorf("client metadata document url: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return client{}, fmt.Errorf("fetch client metadata document: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return client{}, fmt.Errorf("fetch client metadata document: status %d", resp.StatusCode)
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&doc); err != nil {
		return client{}, fmt.Errorf("decode client metadata document: %w", err)
	}
	if doc.ClientID != docURL {
		return client{}, errors.New("client metadata document client_id does not match its URL")
	}
	for _, u := range doc.RedirectURIs {
		if err := s.checkRedirectURI(u); err != nil {
			return client{}, fmt.Errorf("client metadata document: %w", err)
		}
	}
	return client{ID: docURL, Name: doc.ClientName, RedirectURIs: doc.RedirectURIs}, nil
}

// ---------------------------------------------------------------------------
// Authorization endpoint: a sign-in page where you pick an email

type authorizeRequest struct {
	ClientID            string
	RedirectURI         string
	State               string
	Scope               string
	Resource            string
	CodeChallenge       string
	CodeChallengeMethod string
}

func readAuthorizeRequest(v url.Values) authorizeRequest {
	return authorizeRequest{
		ClientID:            v.Get("client_id"),
		RedirectURI:         v.Get("redirect_uri"),
		State:               v.Get("state"),
		Scope:               v.Get("scope"),
		Resource:            v.Get("resource"),
		CodeChallenge:       v.Get("code_challenge"),
		CodeChallengeMethod: v.Get("code_challenge_method"),
	}
}

// validate checks everything that can be checked before redirecting. A bad
// client or redirect URI must not redirect, so it is reported as a page.
func (s *Server) validate(ctx context.Context, ar authorizeRequest) (client, string, error) {
	c, err := s.resolveClient(ctx, ar.ClientID)
	if err != nil {
		return client{}, "", err
	}
	if !slices.Contains(c.RedirectURIs, ar.RedirectURI) {
		return client{}, "", fmt.Errorf("redirect_uri %q is not registered for this client", ar.RedirectURI)
	}
	// Client ids are signed with a public key, so anyone can mint one naming
	// any redirect URI: check the origin again where the redirect happens.
	if err := s.checkRedirectURI(ar.RedirectURI); err != nil {
		return client{}, "", err
	}
	if ar.CodeChallenge == "" || ar.CodeChallengeMethod != "S256" {
		return c, "PKCE with code_challenge_method=S256 is required", nil
	}
	// Any absolute resource is accepted and the token is bound to it, so a
	// client signing in for another server (External OAuth) gets a token that
	// the fixture's own endpoints refuse.
	if ar.Resource != "" {
		if u, err := url.Parse(ar.Resource); err != nil || !u.IsAbs() || u.Host == "" || u.Fragment != "" {
			return c, "resource must be an absolute URL without a fragment", nil
		}
	}
	for sc := range strings.FieldsSeq(ar.Scope) {
		if !slices.Contains(fixtureauth.DefaultScopes, sc) {
			return c, "unknown scope " + sc, nil
		}
	}
	return c, "", nil
}

func (s *Server) authorizeGet(w http.ResponseWriter, r *http.Request) {
	ar := readAuthorizeRequest(r.URL.Query())
	c, redirectErr, err := s.validate(r.Context(), ar)
	if err != nil {
		http.Error(w, "Sign-in request rejected: "+err.Error(), http.StatusBadRequest)
		return
	}
	if redirectErr != "" {
		redirectWithError(w, r, ar, "invalid_request", redirectErr)
		return
	}
	if r.URL.Query().Get("response_type") != "code" {
		redirectWithError(w, r, ar, "unsupported_response_type", "only response_type=code is supported")
		return
	}
	scope := ar.Scope
	if scope == "" {
		scope = strings.Join(fixtureauth.DefaultScopes, " ")
	}
	name := c.Name
	if name == "" {
		name = "An MCP client"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = signInPage.Execute(w, map[string]any{
		"ClientName": name,
		"Scopes":     strings.Fields(scope),
		"Suggested":  s.cfg.SuggestedEmails,
		"Request":    ar,
	})
}

func (s *Server) authorizePost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ar := readAuthorizeRequest(r.PostForm)
	_, redirectErr, err := s.validate(r.Context(), ar)
	if err != nil {
		http.Error(w, "Sign-in request rejected: "+err.Error(), http.StatusBadRequest)
		return
	}
	if redirectErr != "" {
		redirectWithError(w, r, ar, "invalid_request", redirectErr)
		return
	}
	if r.PostForm.Get("action") == "deny" {
		redirectWithError(w, r, ar, "access_denied", "the user denied the request")
		return
	}
	email := strings.TrimSpace(r.PostForm.Get("email"))
	if email == "" || !strings.Contains(email, "@") {
		http.Error(w, "Enter an email address to sign in as.", http.StatusBadRequest)
		return
	}
	scope := ar.Scope
	if scope == "" {
		scope = strings.Join(fixtureauth.DefaultScopes, " ")
	}
	now := time.Now()
	code, err := fixtureauth.Sign(fixtureauth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.issuer,
			Subject:   email,
			Audience:  nil,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: nil,
			ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
			ID:        fixtureauth.NewID(),
		},
		Kind:          fixtureauth.KindCode,
		Scope:         scope,
		ClientID:      ar.ClientID,
		RedirectURI:   ar.RedirectURI,
		RedirectURIs:  nil,
		ClientName:    "",
		CodeChallenge: ar.CodeChallenge,
		Resource:      ar.Resource,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	target, _ := url.Parse(ar.RedirectURI)
	q := target.Query()
	q.Set("code", code)
	q.Set("iss", s.issuer)
	if ar.State != "" {
		q.Set("state", ar.State)
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func redirectWithError(w http.ResponseWriter, r *http.Request, ar authorizeRequest, code, desc string) {
	target, err := url.Parse(ar.RedirectURI)
	if err != nil {
		http.Error(w, desc, http.StatusBadRequest)
		return
	}
	q := target.Query()
	q.Set("error", code)
	q.Set("error_description", desc)
	if ar.State != "" {
		q.Set("state", ar.State)
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

// ---------------------------------------------------------------------------
// Token endpoint

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r)
	case "refresh_token":
		s.refresh(w, r)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	code, err := fixtureauth.Parse(f.Get("code"), fixtureauth.KindCode)
	if err != nil || code.Issuer != s.issuer {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code is invalid or expired")
		return
	}
	if !s.useOnce(code.ID, code.ExpiresAt.Time) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code was already used")
		return
	}
	if f.Get("client_id") != code.ClientID {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code was issued to another client")
		return
	}
	if f.Get("redirect_uri") != code.RedirectURI {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri does not match the authorization request")
		return
	}
	if !verifyPKCE(f.Get("code_verifier"), code.CodeChallenge) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match code_challenge")
		return
	}
	if res := f.Get("resource"); res != "" && code.Resource != "" && res != code.Resource {
		oauthError(w, http.StatusBadRequest, "invalid_target", "resource does not match the authorization request")
		return
	}
	s.issue(w, code.Email(), code.ClientID, code.Scopes(), code.Resource)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	rt, err := fixtureauth.Parse(f.Get("refresh_token"), fixtureauth.KindRefresh)
	if err != nil || rt.Issuer != s.issuer {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token is invalid or expired")
		return
	}
	if cid := f.Get("client_id"); cid != "" && cid != rt.ClientID {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token was issued to another client")
		return
	}
	// Check the requested scopes before spending the token, so a bad request
	// can be retried.
	scopes := rt.Scopes()
	if requested := strings.Fields(f.Get("scope")); len(requested) > 0 {
		for _, sc := range requested {
			if !slices.Contains(scopes, sc) {
				oauthError(w, http.StatusBadRequest, "invalid_scope", "scope "+sc+" was not granted")
				return
			}
		}
		scopes = requested
	}
	// Rotation: every refresh token works once.
	if !s.useOnce(rt.ID, rt.ExpiresAt.Time) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token was already used or revoked")
		return
	}
	s.issue(w, rt.Email(), rt.ClientID, scopes, rt.Resource)
}

// issue returns a token pair bound to resource, by default the per-user OAuth
// endpoint.
func (s *Server) issue(w http.ResponseWriter, email, clientID string, scopes []string, resource string) {
	if resource == "" {
		resource = fixtureauth.OAuthResource(s.issuer)
	}
	pair, err := fixtureauth.IssueTokens(s.issuer, resource, clientID, email, scopes, s.cfg.AccessTokenTTL, time.Now())
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  pair.AccessToken,
		"token_type":    "Bearer",
		"expires_in":    int(s.cfg.AccessTokenTTL.Seconds()),
		"refresh_token": pair.RefreshToken,
		"scope":         pair.Scope,
		"resource":      resource,
	})
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	tok := r.PostForm.Get("token")
	for _, kind := range []string{fixtureauth.KindRefresh, fixtureauth.KindAccess} {
		if c, err := fixtureauth.Parse(tok, kind); err == nil {
			s.useOnce(c.ID, c.ExpiresAt.Time)
		}
	}
	// RFC 7009: respond 200 whether or not the token was known.
	w.WriteHeader(http.StatusOK)
}

// useOnce records jti as spent and reports whether it was unspent.
func (s *Server) useOnce(jti string, exp time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, e := range s.revoked {
		if e.Before(now) {
			delete(s.revoked, id)
		}
	}
	if _, spent := s.revoked[jti]; spent {
		return false
	}
	s.revoked[jti] = exp
	return true
}

func (s *Server) isRevoked(jti string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.revoked[jti]
	return ok
}

func verifyPKCE(verifier, challenge string) bool {
	if verifier == "" || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

// ---------------------------------------------------------------------------
// MCP endpoints

type identity struct {
	Name      string
	Auth      string
	Scopes    []string
	ExpiresAt *time.Time
}

// noIdentity is the identity of a request that carries no credentials.
var noIdentity = identity{Name: "", Auth: "", Scopes: nil, ExpiresAt: nil}

type authenticator func(*http.Request) (identity, *authFailure)

type authFailure struct {
	status    int
	challenge string
	message   string
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// accessIdentity checks an access token issued by this fixture for one of
// resources.
func (s *Server) accessIdentity(tok string, resources ...string) (identity, error) {
	c, err := fixtureauth.Parse(tok, fixtureauth.KindAccess)
	if err != nil {
		return noIdentity, fmt.Errorf("check access token: %w", err)
	}
	if c.Issuer != s.issuer {
		return noIdentity, errors.New("token was issued by another fixture")
	}
	if !slices.ContainsFunc(resources, func(r string) bool { return slices.Contains(c.Audience, r) }) {
		return noIdentity, errors.New("token audience is not this server")
	}
	if s.isRevoked(c.ID) {
		return noIdentity, errors.New("token was revoked")
	}
	exp := c.ExpiresAt.Time
	return identity{Name: c.Email(), Auth: "oauth", Scopes: c.Scopes(), ExpiresAt: &exp}, nil
}

// authenticateOAuth takes OAuth tokens issued for the endpoint at path.
func (s *Server) authenticateOAuth(path string) authenticator {
	resource := fixtureauth.Resource(s.issuer, path)
	challenge := fmt.Sprintf(`Bearer resource_metadata=%q, scope=%q`,
		s.issuer+"/.well-known/oauth-protected-resource"+path,
		strings.Join(fixtureauth.DefaultScopes, " "))
	return func(r *http.Request) (identity, *authFailure) {
		tok := bearer(r)
		if tok == "" {
			return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge, message: "sign in required"}
		}
		// Like many real servers, an OAuth endpoint also takes a service
		// account key: the shared token.
		if tok == fixtureauth.SharedToken {
			return identity{Name: fixtureauth.SharedIdentity, Auth: "shared-token", Scopes: fixtureauth.DefaultScopes, ExpiresAt: nil}, nil
		}
		id, err := s.accessIdentity(tok, resource)
		if err != nil {
			return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge + `, error="invalid_token"`, message: err.Error()}
		}
		return id, nil
	}
}

// introspection is the part of an RFC 7662 response the fixture reads.
type introspection struct {
	Active   bool   `json:"active"`
	Scope    string `json:"scope"`
	Username string `json:"username"`
	Exp      int64  `json:"exp"`
	Aud      string `json:"aud"`
	Iss      string `json:"iss"`
}

// authenticateEMA takes access tokens the dev-idp's resource authorization
// server issued for PathEMAMCP. The fixture asks that server's introspection
// endpoint, which also reports revocation and the signed-in person's email.
func (s *Server) authenticateEMA(r *http.Request) (identity, *authFailure) {
	resource := fixtureauth.Resource(s.issuer, fixtureauth.PathEMAMCP)
	authServer := fixtureauth.EMAAuthorizationServer(s.cfg.DevIDPURL)
	challenge := fmt.Sprintf(`Bearer resource_metadata=%q, scope=%q`,
		s.issuer+"/.well-known/oauth-protected-resource"+fixtureauth.PathEMAMCP, fixtureauth.EMAScope)
	tok := bearer(r)
	if tok == "" {
		return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge, message: "sign in required"}
	}
	got, err := s.introspect(r.Context(), authServer+"/introspect", tok)
	if err != nil {
		s.cfg.Logger.WarnContext(r.Context(), "introspect dev-idp token", attr.SlogError(err))
		return noIdentity, &authFailure{status: http.StatusServiceUnavailable, challenge: challenge, message: "the dev-idp could not check the token"}
	}
	switch {
	case !got.Active:
		return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge + `, error="invalid_token"`, message: "token is not active"}
	case got.Aud != resource:
		return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge + `, error="invalid_token"`, message: "token audience is not this server"}
	case got.Iss != authServer:
		return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: challenge + `, error="invalid_token"`, message: "token was issued by another authorization server"}
	}
	exp := time.Unix(got.Exp, 0)
	return identity{Name: got.Username, Auth: "ema", Scopes: strings.Fields(got.Scope), ExpiresAt: &exp}, nil
}

func (s *Server) introspect(ctx context.Context, endpoint, token string) (introspection, error) {
	if s.cfg.HTTPClient == nil {
		return introspection{}, fmt.Errorf("call introspection endpoint: %w", errNoHTTPClient)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return introspection{}, fmt.Errorf("build introspection request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return introspection{}, fmt.Errorf("call introspection endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return introspection{}, fmt.Errorf("introspection endpoint returned %s", resp.Status)
	}
	var out introspection
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return introspection{}, fmt.Errorf("decode introspection response: %w", err)
	}
	return out, nil
}

// authenticateShared takes the shared token, or a caller's own token: a
// personal token or a per-user OAuth token.
func (s *Server) authenticateShared(r *http.Request) (identity, *authFailure) {
	tok := bearer(r)
	if tok == fixtureauth.SharedToken {
		return identity{Name: fixtureauth.SharedIdentity, Auth: "shared-token", Scopes: fixtureauth.DefaultScopes, ExpiresAt: nil}, nil
	}
	if tok != "" {
		if id, err := s.accessIdentity(tok, fixtureauth.Resource(s.issuer, fixtureauth.PathSharedMCP), fixtureauth.OAuthResource(s.issuer)); err == nil {
			id.Auth = "own-token"
			return id, nil
		}
	}
	return noIdentity, &authFailure{
		status:    http.StatusUnauthorized,
		challenge: `Bearer realm="mcp-fixture-shared"`,
		message:   "send the shared token or your own fixture token (from /tokens) as a bearer token",
	}
}

// authenticateOwnToken lets every request in, so a setup probe sees a working
// server, but only a request carrying the caller's own token (a personal
// token or a per-user OAuth token) gets an identity. Tools refuse to run
// without one. The token arrives in OwnTokenHeader when Speakeasy forwards
// that header, or in Authorization (with or without "Bearer ") when a typed
// pass-through client forwards it there.
func (s *Server) authenticateOwnToken(r *http.Request) (identity, *authFailure) {
	tok := strings.TrimSpace(r.Header.Get(fixtureauth.OwnTokenHeader))
	if tok == "" {
		tok = bearer(r)
	}
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("Authorization"))
	}
	if tok == "" {
		return noIdentity, nil
	}
	id, err := s.accessIdentity(tok, fixtureauth.Resource(s.issuer, fixtureauth.PathSharedMCP), fixtureauth.OAuthResource(s.issuer))
	if err != nil {
		return noIdentity, &authFailure{status: http.StatusUnauthorized, challenge: `Bearer realm="mcp-fixture-own-token"`, message: "the caller's token is not a valid fixture token"}
	}
	id.Auth = "own-token"
	return id, nil
}

// errNoIdentity is what a tool returns when the caller sent no token.
var errNoIdentity = errors.New("send your own token in the " + fixtureauth.OwnTokenHeader + " header (create one at /tokens)")

// authenticateOpen lets every request in.
func authenticateOpen(*http.Request) (identity, *authFailure) {
	return identity{Name: "anonymous", Auth: "none", Scopes: fixtureauth.DefaultScopes, ExpiresAt: nil}, nil
}

// ---------------------------------------------------------------------------
// Personal tokens

func (s *Server) tokensGet(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = tokensPage.Execute(w, map[string]any{"Suggested": s.cfg.SuggestedEmails, "Header": fixtureauth.OwnTokenHeader})
}

func (s *Server) tokensPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	email := strings.TrimSpace(r.PostForm.Get("email"))
	if email == "" || !strings.Contains(email, "@") {
		http.Error(w, "Enter an email address to create a token for.", http.StatusBadRequest)
		return
	}
	pair, err := fixtureauth.IssueTokens(s.issuer, fixtureauth.Resource(s.issuer, fixtureauth.PathSharedMCP), "personal-token", email, nil, fixtureauth.PersonalTokenTTL, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = tokensPage.Execute(w, map[string]any{"Suggested": s.cfg.SuggestedEmails, "Header": fixtureauth.OwnTokenHeader, "Email": email, "Token": pair.AccessToken})
}

func (s *Server) mcpHandler(auth authenticator) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, fail := auth(r)
		if fail != nil {
			w.Header().Set("WWW-Authenticate", fail.challenge)
			http.Error(w, fail.message, fail.status)
			return
		}
		h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcpServer(id) },
			&mcp.StreamableHTTPOptions{
				Stateless:                    true,
				JSONResponse:                 true,
				Logger:                       nil,
				EventStore:                   nil,
				SessionTimeout:               0,
				DisableLocalhostProtection:   false,
				CrossOriginProtection:        nil,
				MaxRequestBodyBytes:          0,
				PropagateRequestCancellation: false,
				OnRequestSummary:             nil,
				StreamKeepAlive:              0,
			})
		h.ServeHTTP(w, r)
	})
}

type whoamiOut struct {
	Identity  string   `json:"identity"`
	Auth      string   `json:"auth"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expires_at,omitempty"`
}

type echoIn struct {
	Text string `json:"text" jsonschema:"Text to send back"`
}

type echoOut struct {
	Text string `json:"text"`
}

type noteIn struct {
	Text string `json:"text" jsonschema:"The note to save"`
}

type notesOut struct {
	Identity string   `json:"identity"`
	Notes    []string `json:"notes"`
}

func (s *Server) mcpServer(id identity) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:        "speakeasy-mcp-fixture",
		Title:       "Speakeasy MCP fixture",
		Version:     "1.0.0",
		Description: "",
		WebsiteURL:  "",
		Icons:       nil,
	}, &mcp.ServerOptions{
		Instructions:                "",
		Logger:                      nil,
		InitializedHandler:          nil,
		PageSize:                    0,
		RootsListChangedHandler:     nil,
		ProgressNotificationHandler: nil,
		CompletionHandler:           nil,
		KeepAlive:                   0,
		KeepAliveFailureThreshold:   0,
		SubscribeHandler:            nil,
		UnsubscribeHandler:          nil,
		// Each request builds its own server with a fixed tool list, so a
		// tools/list subscription has nothing to deliver: declaring that lets
		// the SDK finish one instead of holding its stream open on
		// keep-alives. Logging is the SDK's default.
		Capabilities:              &mcp.ServerCapabilities{Experimental: nil, Extensions: nil, Completions: nil, Logging: &mcp.LoggingCapabilities{}, Prompts: nil, Resources: nil, Tools: &mcp.ToolCapabilities{ListChanged: false}},
		HasPrompts:                false,
		HasResources:              false,
		HasTools:                  true,
		SchemaCache:               nil,
		GetSessionID:              nil,
		SupportedProtocolVersions: nil,
		SetCacheable:              nil,
	})
	mcp.AddTool(srv, tool("whoami", "Show who you are signed in as and how you authenticated.", readOnly()), func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, whoamiOut, error) {
		if id.Name == "" {
			return nil, whoamiOut{}, errNoIdentity
		}
		out := whoamiOut{Identity: id.Name, Auth: id.Auth, Scopes: id.Scopes, ExpiresAt: ""}
		if id.ExpiresAt != nil {
			out.ExpiresAt = id.ExpiresAt.UTC().Format(time.RFC3339)
		}
		return nil, out, nil
	})
	mcp.AddTool(srv, tool("echo", "Send text back unchanged.", readOnly()), func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, echoOut, error) {
		if id.Name == "" {
			return nil, echoOut{}, errNoIdentity
		}
		return nil, echoOut(in), nil
	})
	mcp.AddTool(srv, tool("list_notes", "List the notes you saved. Each identity has its own notes.", readOnly()), func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, notesOut, error) {
		if id.Name == "" {
			return nil, notesOut{}, errNoIdentity
		}
		if !fixtureauth.HasScope(id.Scopes, fixtureauth.ScopeNotesRead) {
			return nil, notesOut{}, errors.New("this token lacks the notes:read scope")
		}
		return nil, notesOut{Identity: id.Name, Notes: s.listNotes(id.Name)}, nil
	})
	mcp.AddTool(srv, tool("add_note", "Save a note for the signed-in identity. Notes live in memory until the fixture restarts.", nil), func(_ context.Context, _ *mcp.CallToolRequest, in noteIn) (*mcp.CallToolResult, notesOut, error) {
		if id.Name == "" {
			return nil, notesOut{}, errNoIdentity
		}
		if !fixtureauth.HasScope(id.Scopes, fixtureauth.ScopeNotesWrite) {
			return nil, notesOut{}, errors.New("this token lacks the notes:write scope")
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, notesOut{}, errors.New("text is required")
		}
		return nil, notesOut{Identity: id.Name, Notes: s.addNote(id.Name, in.Text)}, nil
	})
	return srv
}

// tool describes a fixture tool. AddTool fills in the schemas from the
// handler's input and output types.
func tool(name, description string, annotations *mcp.ToolAnnotations) *mcp.Tool {
	return &mcp.Tool{
		Meta:         nil,
		Annotations:  annotations,
		Description:  description,
		InputSchema:  nil,
		Name:         name,
		OutputSchema: nil,
		Title:        "",
		Icons:        nil,
	}
}

// readOnly marks a tool that changes nothing.
func readOnly() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		DestructiveHint: nil,
		IdempotentHint:  false,
		OpenWorldHint:   nil,
		ReadOnlyHint:    true,
		Title:           "",
	}
}

func (s *Server) listNotes(who string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.notes[who]...)
}

// Notes live in memory and anyone can sign in as any email, so they are
// capped: a note's length, each identity's notes (oldest dropped first) and
// the identities kept (a new one clears them all once the cap is reached).
const (
	maxNoteLength      = 500
	maxNotesPerPerson  = 20
	maxNotesIdentities = 1000
)

func (s *Server) addNote(who, text string) []string {
	if len(text) > maxNoteLength {
		text = strings.ToValidUTF8(text[:maxNoteLength], "")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.notes[who]; !ok && len(s.notes) >= maxNotesIdentities {
		clear(s.notes)
	}
	notes := append(slices.Clone(s.notes[who]), text)
	if len(notes) > maxNotesPerPerson {
		notes = notes[len(notes)-maxNotesPerPerson:]
	}
	s.notes[who] = notes
	return append([]string{}, notes...)
}

// ---------------------------------------------------------------------------
// Helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// checkRedirectURI accepts an absolute URL without a fragment, on
// Config.RedirectOrigin when it is set.
func (s *Server) checkRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("redirect_uri %q must be an absolute URL", raw)
	}
	if u.Fragment != "" {
		return fmt.Errorf("redirect_uri %q must not have a fragment", raw)
	}
	if len(s.cfg.RedirectOrigins) == 0 || isLoopback(u.Hostname()) {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	for _, allowed := range s.cfg.RedirectOrigins {
		if strings.EqualFold(origin, strings.TrimRight(allowed, "/")) {
			return nil
		}
	}
	return fmt.Errorf("redirect_uri %q must be on one of %s", raw, strings.Join(s.cfg.RedirectOrigins, ", "))
}

// checkMetadataDocumentURL accepts https anywhere, and plain http only for an
// exact loopback host.
func checkMetadataDocumentURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("client_id %q is not a URL", raw)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
		return nil
	}
	return fmt.Errorf("client_id %q must be an https URL", raw)
}

func decodeSegment(seg string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return nil, fmt.Errorf("decode token segment: %w", err)
	}
	return b, nil
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// isLoopback reports whether host is localhost or a loopback address: a
// redirect there reaches the person's own machine, never another site.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
