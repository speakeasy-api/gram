package assistants

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	goahttp "goa.design/goa/v3/http"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/externalmcp"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/httpcache"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/issuers"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	// assistantClientMetadataDocumentMaxAgeSeconds is the Cache-Control max-age
	// for served assistant CIMD documents. Longer than well-known metadata:
	// the document is keyed by an immutable assistant id and changes only if
	// the assistant is renamed or its callback moves.
	assistantClientMetadataDocumentMaxAgeSeconds = 3600

	// assistantClientMetadataDocumentPath is the URL path prefix Speakeasy serves
	// assistant CIMD documents under. Distinct from the remote-session path
	// at /.well-known/oauth-client/{id}. The CIMD draft only requires an
	// HTTPS URL with a path component.
	assistantClientMetadataDocumentPath = "/.well-known/oauth-client/assistants/"

	mcpOAuthTokenEndpointAuthNone = "none"
)

// mcpAuthCIMDMode says how an assistant's MCP sign-in may use a Client ID
// Metadata Document (CIMD) client.
type mcpAuthCIMDMode string

const (
	// mcpAuthCIMDOff registers clients dynamically and retires a stored CIMD
	// client.
	mcpAuthCIMDOff mcpAuthCIMDMode = "off"

	// mcpAuthCIMDKeepStored reuses a usable stored CIMD client but creates no
	// new one. It applies when the rollout flag has no definite answer, because
	// the lookup failed or the flag does not exist: a flag outage must not retire a working client, least of all at an
	// authorization server that offers no registration to replace it.
	mcpAuthCIMDKeepStored mcpAuthCIMDMode = "keep_stored"

	// mcpAuthCIMDOn uses a CIMD client unless a live dynamically registered
	// one is stored.
	mcpAuthCIMDOn mcpAuthCIMDMode = "on"
)

// AssistantClientMetadataDocumentURL builds the platform-canonical CIMD
// document URL for an assistant. serverURL is the Speakeasy deployment's pinned
// outbound origin, which stays fixed when the server URL moves; the path
// component is the assistant's globally unique id. This is the value stored
// as both client_id and client_id_metadata_uri on a CIMD-mode row and the URL
// Speakeasy sends upstream as client_id.
func AssistantClientMetadataDocumentURL(serverURL *url.URL, assistantID uuid.UUID) string {
	return strings.TrimRight(serverURL.String(), "/") + assistantClientMetadataDocumentPath + assistantID.String()
}

// ParseAssistantClientMetadataDocumentURL reports whether clientID is a CIMD
// document URL this deployment publishes for one of its assistants: the
// platform-canonical prefix followed by exactly one assistant id, which is
// returned. It says nothing about whether that assistant exists.
func ParseAssistantClientMetadataDocumentURL(serverURL *url.URL, clientID string) (uuid.UUID, bool) {
	if serverURL == nil {
		return uuid.Nil, false
	}
	prefix := strings.TrimRight(serverURL.String(), "/") + assistantClientMetadataDocumentPath
	rest, ok := strings.CutPrefix(clientID, prefix)
	if !ok || len(rest) != len(uuid.Nil.String()) {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

// assistantClientMetadataDocument is the JSON body served at the assistant
// CIMD endpoint. Fields follow RFC 7591 client metadata as referenced by the
// CIMD draft. client_uri smart-links the consent screen back to the assistant
// in the Speakeasy dashboard.
type assistantClientMetadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

func assistantClientName(assistantName string) string {
	name := strings.TrimSpace(assistantName)
	if name == "" {
		return "Speakeasy Assistant"
	}
	return "Speakeasy Assistant: " + name
}

func assistantDashboardURI(siteURL *url.URL, orgSlug, projectSlug, assistantID string) string {
	// The document is public and client_uri is rendered as a link on the
	// consent screen, so only an absolute HTTPS dashboard origin is emitted.
	if siteURL == nil || siteURL.Scheme != "https" || siteURL.Host == "" || siteURL.User != nil || orgSlug == "" || projectSlug == "" || assistantID == "" {
		return ""
	}
	return siteURL.JoinPath(orgSlug, "projects", projectSlug, "assistants", assistantID).String()
}

func buildAssistantClientMetadataDocument(clientID, clientName, clientURI, redirectURI string) assistantClientMetadataDocument {
	return assistantClientMetadataDocument{
		ClientID:                clientID,
		ClientName:              clientName,
		ClientURI:               clientURI,
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: mcpOAuthTokenEndpointAuthNone,
	}
}

func issuerSupportsAssistantCIMD(metadata *externalmcp.OAuthDiscoveryResult) bool {
	return metadata != nil && issuers.SupportsClientIDMetadataDocument(metadata.ClientIDMetadataDocumentSupported, metadata.TokenEndpointAuthMethodsSupported)
}

func (s *Service) assistantCIMDMode(ctx context.Context, orgID, orgSlug string) mcpAuthCIMDMode {
	// A CIMD client_id must be an HTTPS URL, so a deployment served over
	// plain HTTP stays on DCR rather than minting a client_id every
	// authorization server rejects.
	origin := s.core.mcpAuthOrigin()
	if origin == nil || origin.Scheme != "https" || orgID == "" {
		return mcpAuthCIMDOff
	}

	// IsFlagEnabled reports some provider failures as a plain false, which
	// would retire stored clients. EvaluateFlag keeps "off" and "unknown" apart.
	// A provider that is absent or failed to start also counts as unknown.
	evaluation, err := feature.EvaluateFlag(ctx, s.core.featureFlags, feature.FlagAssistantOAuthCIMD, orgID, feature.OrgProjectGroups(orgSlug, ""))
	if err != nil {
		s.logger.WarnContext(ctx, "evaluate assistant oauth cimd flag", attr.SlogError(err))
		return mcpAuthCIMDKeepStored
	}

	switch evaluation {
	case feature.EvaluationEnabled:
		return mcpAuthCIMDOn
	case feature.EvaluationDisabled:
		return mcpAuthCIMDOff
	default:
		return mcpAuthCIMDKeepStored
	}
}

func assistantOrgSlug(ctx context.Context) string {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ""
	}
	return authCtx.OrganizationSlug
}

// clientMetadataHandler serves assistant CIMD documents. It holds only what the
// document needs, so a process that does not run the assistants service can
// serve them.
type clientMetadataHandler struct {
	logger *slog.Logger
	db     *pgxpool.Pool

	// origin is the pinned outbound origin of the client_id and redirect_uri.
	// It must match the origin assistants sign in with.
	origin *url.URL

	// siteURL is the dashboard base URL client_uri links to.
	siteURL *url.URL
}

// AttachClientMetadataDocuments mounts the public, unauthenticated assistant
// CIMD documents. Every process that receives /.well-known/oauth-client
// traffic must mount them, because authorization servers, Speakeasy's own
// included, fetch the document before they accept the client. outboundOrigin is
// the deployment's pinned outbound origin.
func AttachClientMetadataDocuments(mux goahttp.Muxer, logger *slog.Logger, db *pgxpool.Pool, outboundOrigin, siteURL *url.URL) {
	h := &clientMetadataHandler{
		logger:  logger,
		db:      db,
		origin:  outboundOrigin,
		siteURL: siteURL,
	}
	o11y.AttachHandler(mux, http.MethodGet, assistantClientMetadataDocumentPath+"{id}", oops.ErrHandle(h.logger, h.serveDocument).ServeHTTP)
}

// serveDocument serves GET /.well-known/oauth-client/assistants/{id}. The
// assistant is resolved by its globally unique primary key. Only an assistant
// with a stored CIMD client has a document, because the endpoint is public and
// the document names the assistant, its organization and its project.
func (h *clientMetadataHandler) serveDocument(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// Pin the document to the platform host: a custom-domain document would
	// advertise a client_id no outbound /authorize ever sent. On any platform
	// host, client_id comes from the pinned outbound origin, so it always
	// matches the client_id an authorization server stored.
	if customdomains.FromContext(ctx) != nil {
		return oops.E(oops.CodeNotFound, nil, "client metadata document not found")
	}

	assistantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return oops.E(oops.CodeNotFound, err, "client metadata document not found")
	}

	if h.origin == nil {
		return oops.E(oops.CodeNotFound, nil, "client metadata document not found")
	}

	clientID := AssistantClientMetadataDocumentURL(h.origin, assistantID)
	row, err := assistantrepo.New(h.db).GetPublishedAssistantClientMetadata(ctx, assistantrepo.GetPublishedAssistantClientMetadataParams{
		AssistantID:         assistantID,
		ClientIDMetadataUri: pgtype.Text{String: clientID, Valid: true},
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "client metadata document not found")
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "load assistant client metadata document").LogError(ctx, h.logger)
	}

	redirectURI := assistantMCPAuthRedirectURI(h.origin, assistantID)
	doc := buildAssistantClientMetadataDocument(
		clientID,
		assistantClientName(row.Name),
		assistantDashboardURI(h.siteURL, row.OrganizationSlug, row.ProjectSlug, assistantID.String()),
		redirectURI,
	)

	body, err := json.Marshal(doc)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "marshal assistant client metadata document").LogError(ctx, h.logger)
	}

	return httpcache.WriteCacheableJSON(ctx, w, r, h.logger, "application/json; charset=utf-8", assistantClientMetadataDocumentMaxAgeSeconds, body)
}
