// cimd.go implements outbound OAuth Client ID Metadata Document (CIMD,
// draft-ietf-oauth-client-id-metadata-document) support for outbound session
// clients. A CIMD-mode client publishes a JSON metadata document at a stable
// Speakeasy URL and sends that URL as its client_id on every outbound OAuth call;
// the outbound Authorization Server dereferences the URL to fetch this
// document. The builder here renders that document; HandleClientMetadataDocument
// serves it at the public, unauthenticated endpoint.

package remotesessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/httpcache"
	"github.com/speakeasy-api/gram/server/internal/oops"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

const (
	// clientJSONWebKeySetMaxAgeSeconds lets verifiers cache client public keys
	// for an hour. Key rotation publishes pending keys before activating them
	// and retains retired keys, so both sides of the rotation overlap this
	// freshness window.
	clientJSONWebKeySetMaxAgeSeconds = 3600

	// ManagedClientJSONWebKeySetMaxAgeSeconds bounds managed JWKS caching and
	// the publish-before-sign delay required by connection key rotation.
	ManagedClientJSONWebKeySetMaxAgeSeconds = 300
)

// cimdClientName is the client_name Speakeasy publishes in every CIMD document. It
// is what the end user sees on the upstream's consent screen, so it carries the
// Speakeasy brand customers recognize. There is no per-client name column yet;
// a static value keeps the document free of any project/MCP-server-scoped state
// (clients are addressed by their globally unique id, and one client can back
// many MCP servers).
const cimdClientName = "Speakeasy"

// clientMetadataDocumentPath is the URL path prefix Speakeasy serves CIMD documents
// under. Not an IANA-registered well-known location — the CIMD draft only
// requires an HTTPS URL with a path component — but placed under /.well-known
// for parity with the sibling OAuth metadata documents.
const clientMetadataDocumentPath = "/.well-known/oauth-client/"

// ClientMetadataDocumentURL builds the platform-canonical CIMD document URL for
// a client id. serverURL is the client's pinned callback origin; the path
// component is the client's globally unique primary key. This is the value
// stored as both client_id and client_id_metadata_uri on a CIMD-mode row and
// the URL Speakeasy sends upstream as client_id.
func ClientMetadataDocumentURL(serverURL *url.URL, clientID uuid.UUID) string {
	return strings.TrimRight(serverURL.String(), "/") + clientMetadataDocumentPath + clientID.String()
}

// ClientJSONWebKeySetURL builds the platform-canonical public key set URL for
// an outbound session client. The path uses the client's globally unique primary
// key rather than its outbound client_id, which can be URL-shaped or reused by
// different issuers.
func ClientJSONWebKeySetURL(serverURL *url.URL, clientID uuid.UUID) string {
	return ClientMetadataDocumentURL(serverURL, clientID) + "/jwks.json"
}

// clientMetadataDocument is the JSON body served at the CIMD endpoint. Fields
// follow RFC 7591 client metadata as referenced by the CIMD draft. scope is a
// space-delimited string per RFC 7591 §2 (not an array).
type clientMetadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	JWKSURI                 string   `json:"jwks_uri,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope,omitempty"`
}

// BuildClientMetadataDocument renders the CIMD document for a client. clientID
// MUST equal the URL the document is served at (the CIMD invariant the upstream
// AS validates); redirectURI is Speakeasy's outbound callback for this deployment;
// tokenEndpointAuthMethod is the method the client actually uses; jwksURI is
// present only while a key set is attached; scope is the client's explicit
// upstream scopes, omitted when empty.
func BuildClientMetadataDocument(clientID, redirectURI string, tokenEndpointAuthMethod TokenEndpointAuthMethod, jwksURI string, scope []string) clientMetadataDocument {
	return BuildClientMetadataDocumentWithGrants(clientID, redirectURI, tokenEndpointAuthMethod, jwksURI, scope, []string{oauthwire.GrantTypeAuthorizationCode, oauthwire.GrantTypeRefreshToken})
}

// BuildClientMetadataDocumentWithGrants publishes only this client's recorded
// grants. NULL is unknown and advertises no grants, as does an explicit empty
// record. Publication is not proof of provider acceptance.
func BuildClientMetadataDocumentWithGrants(clientID, redirectURI string, tokenEndpointAuthMethod TokenEndpointAuthMethod, jwksURI string, scope, grants []string) clientMetadataDocument {
	responses := []string{}
	if slices.Contains(grants, oauthwire.GrantTypeAuthorizationCode) {
		responses = append(responses, oauthwire.ResponseTypeCode)
	}
	return clientMetadataDocument{
		ClientID:                clientID,
		ClientName:              cimdClientName,
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              append([]string{}, grants...),
		ResponseTypes:           responses,
		JWKSURI:                 jwksURI,
		TokenEndpointAuthMethod: string(tokenEndpointAuthMethod),
		Scope:                   strings.Join(scope, " "),
	}
}

// preflightCIMDIssuer rejects opting a client into CIMD mode against an issuer
// that cannot support it. The issuer must advertise client_id_metadata_document
// support (the CIMD-draft capability flag, parsed during discovery). It must
// also accept the "none" token endpoint auth method that CIMD's public clients
// use — but only when the issuer enumerated its supported methods; an empty set
// means the issuer did not advertise them, so we do not second-guess it.
func preflightCIMDIssuer(issuer remotesessions_repo.RemoteSessionIssuer) error {
	if !issuer.ClientIDMetadataDocumentSupported {
		return fmt.Errorf("issuer %q does not advertise client_id_metadata_document_supported", issuer.Slug)
	}
	if !SupportsClientIDMetadataDocument(issuer.ClientIDMetadataDocumentSupported, issuer.TokenEndpointAuthMethodsSupported) {
		return fmt.Errorf("issuer %q does not advertise the none token_endpoint_auth_method required for client id metadata documents", issuer.Slug)
	}
	return nil
}

// SupportsClientIDMetadataDocument reports whether an authorization server's
// metadata lets Speakeasy use a Client ID Metadata Document instead of dynamic
// client registration: it must advertise client_id_metadata_document_supported
// and, when it enumerates token endpoint auth methods, accept "none" (CIMD
// clients are public). An empty method list means the issuer did not advertise
// them, so it is not second-guessed. Every caller that chooses between CIMD,
// dynamic registration and manual setup uses this one predicate.
func SupportsClientIDMetadataDocument(clientIDMetadataDocumentSupported bool, tokenEndpointAuthMethodsSupported []string) bool {
	if !clientIDMetadataDocumentSupported {
		return false
	}
	return len(tokenEndpointAuthMethodsSupported) == 0 || slices.Contains(tokenEndpointAuthMethodsSupported, string(TokenEndpointAuthMethodNone))
}

// HandleClientMetadataDocument serves the public, unauthenticated CIMD document
// at GET /.well-known/oauth-client/{id}. The client is resolved by its globally
// unique primary key; only CIMD-mode rows (non-null client_id_metadata_uri) are
// served, everything else 404s.
func (m *ChallengeManager) HandleClientMetadataDocument(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// CIMD documents publish a platform-canonical client_id. This route is also
	// reachable on verified custom domains (the mux is host-agnostic), but a
	// document served there would advertise a custom-domain client_id that no
	// outbound /authorize ever sent, so a strict upstream AS would reject it.
	// Pin the document to the platform host: 404 when reached via a custom
	// domain.
	if customdomains.FromContext(ctx) != nil {
		return oops.E(oops.CodeNotFound, nil, "client metadata document not found")
	}

	clientID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		// An unparseable id is an unknown client, not a client error worth a 400.
		return oops.E(oops.CodeNotFound, err, "client metadata document not found")
	}

	row, err := remotesessions_repo.New(m.db).GetRemoteSessionClientForClientMetadataDocument(ctx, clientID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "client metadata document not found")
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "load client metadata document").LogError(ctx, m.logger)
	}

	// client_id is the stored canonical URL (== the value sent upstream), not a
	// host-derived one, so it always matches what the AS dereferenced. The JWKS
	// URL and redirect_uri are likewise built from the client's pinned origin
	// rather than the request host or the current server URL.
	origin := m.origins.ForClient(row.CallbackBaseUrl)
	redirectURI := RemoteLoginCallbackURL(origin)
	jwksURI := ""
	if row.HasJsonWebKeySet {
		jwksURI = ClientJSONWebKeySetURL(origin, row.ID)
	}
	doc := BuildClientMetadataDocumentWithGrants(
		row.ClientIDMetadataUri.String,
		redirectURI,
		TokenEndpointAuthMethod(row.TokenEndpointAuthMethod),
		jwksURI,
		row.Scope,
		row.GrantTypes,
	)
	if row.GrantTypes == nil {
		// The original interactive CIMD API created clients without recording
		// grants. Preserve its public authorization-code/refresh contract, not
		// registration evidence: NULL stays unknown in preparation and this
		// compatibility document never advertises identity-chaining grants.
		doc = BuildClientMetadataDocument(row.ClientIDMetadataUri.String, redirectURI, TokenEndpointAuthMethod(row.TokenEndpointAuthMethod), jwksURI, row.Scope)
	}

	body, err := json.Marshal(doc)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "marshal client metadata document").LogError(ctx, m.logger)
	}

	return httpcache.WriteCacheableJSON(ctx, clientMetadataResponseWriter{w}, r, m.logger, "application/json; charset=utf-8", 0, body)
}

// clientMetadataResponseWriter retains the shared ETag/conditional GET handling,
// but overrides its freshness policy before either a 200 or 304 is committed.
// A stable client_id does not imply immutable grant evidence: caches may store
// the document, but must revalidate before reuse, including after revocation.
// This policy is specific to metadata, not the rotation-aware JWKS endpoint.
type clientMetadataResponseWriter struct {
	http.ResponseWriter
}

func (w clientMetadataResponseWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "public, no-cache")
	w.ResponseWriter.WriteHeader(status)
}

// HandleClientJSONWebKeySet serves the public keys for an outbound session client
// at GET /.well-known/oauth-client/{id}/jwks.json. Any live client with a live
// attached set is addressable, including non-CIMD clients whose administrator
// registered this URL manually. A client without an attached set 404s.
func (m *ChallengeManager) HandleClientJSONWebKeySet(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// The registered URL always names the platform origin. Serving a
	// custom-domain variant would expose a location no counterparty was given.
	if customdomains.FromContext(ctx) != nil {
		return oops.E(oops.CodeNotFound, nil, "client JSON Web Key Set not found")
	}

	clientID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return oops.E(oops.CodeNotFound, err, "client JSON Web Key Set not found")
	}

	row, err := remotesessions_repo.New(m.db).GetRemoteSessionClientJsonWebKeySetDocument(ctx, clientID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "client JSON Web Key Set not found")
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "load client JSON Web Key Set").LogError(ctx, m.logger)
	}

	maxAge := clientJSONWebKeySetMaxAgeSeconds
	if row.Managed {
		maxAge = ManagedClientJSONWebKeySetMaxAgeSeconds
	}

	return httpcache.WriteCacheableJSON(ctx, w, r, m.logger, "application/jwk-set+json", maxAge, row.Document)
}
