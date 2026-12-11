// Consent UI + POST handler for the issuer-gated authn-challenge flow.
// GET renders the consent template; POST persists the user_session_consents
// row, mints a UserSessionGrant, and 302s back to the MCP client.

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/urls"
	"github.com/speakeasy-api/gram/server/internal/urn"
	users_repo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

//go:embed consent_template.html
var consentTemplateHTML string

var consentTemplate = template.Must(
	template.Must(template.New("consent").Funcs(template.FuncMap{
		"consentPreview":         consentPreview,
		"consentRedirectPreview": consentRedirectPreview,
		"consentClientName":      consentClientName,
	}).Parse(consentTemplateHTML)).Parse(consentpage.LogoTemplate),
)

// consentClientName collapses whitespace before the preview is measured.
func consentClientName(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// consentPreview bounds the visible portion of client-supplied text without
// cutting a UTF-8 character in half. The template exposes the full text separately.
func consentPreview(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i] + "…"
		}
		limit--
	}
	return value
}

// consentSchemePreview preserves both ends of an oversized ASCII URL scheme.
func consentSchemePreview(scheme string, limit int) string {
	if len(scheme) <= limit {
		return scheme
	}
	const suffix = 32
	return scheme[:limit-suffix-1] + "…" + scheme[len(scheme)-suffix:]
}

// consentRedirectPreview keeps the host and port of hierarchical callbacks
// visible, or the scheme for native callbacks without a host.
func consentRedirectPreview(value string) string {
	const limit = 96
	// Room for a full DNS name, scheme, and explicit port.
	const destinationLimit = 272
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" {
		return consentPreview(value, limit)
	}
	if u.Host == "" {
		if u.Scheme == "http" || u.Scheme == "https" {
			return consentPreview(value, limit)
		}
		scheme, remainder, _ := strings.Cut(value, ":")
		prefix := consentSchemePreview(scheme, destinationLimit-1) + ":"
		if len(scheme)+1 > destinationLimit {
			return prefix
		}
		return prefix + consentPreview(remainder, max(1, limit-len(prefix)))
	}

	scheme, authority, _ := strings.Cut(value, "://")
	remainder := ""
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority, remainder = authority[:i], authority[i:]
	}
	// Split the original string after parsing so Unicode hosts, ports, and
	// escaped suffixes keep their registered spelling. Omit any userinfo.
	host := authority[strings.LastIndexByte(authority, '@')+1:]
	prefix := scheme + "://"
	if u.Scheme != "http" && u.Scheme != "https" && len(prefix)+utf8.RuneCountInString(host) > destinationLimit {
		// Give the host a separate budget when a long custom scheme would
		// otherwise consume the entire preview.
		prefix = consentSchemePreview(scheme, 64) + "://"
		if preview := consentPreview(host, destinationLimit); preview != host {
			return prefix + preview
		}
	} else if preview := consentPreview(prefix+host, destinationLimit); preview != prefix+host {
		return preview
	}
	origin := prefix + host
	// Keep at least the separator so the ellipsis cannot look like it
	// truncates the hostname.
	return origin + consentPreview(remainder, max(1, limit-utf8.RuneCountInString(origin)))
}

// consentScriptData is the consent page's client-side script. It is served
// as an external file (not inlined into the template) because the ingress
// CSP forbids inline scripts.
//
//go:embed consent_script.js
var consentScriptData []byte

// consentScriptHash is the first 8 hex chars of the SHA-256 of
// consentScriptData, used to cache-bust the immutable script URL. Matches
// the install-page script convention in the mcpmetadata package.
var consentScriptHash = func() string {
	sum := sha256.Sum256(consentScriptData)
	return hex.EncodeToString(sum[:])[:8]
}()

// consentScriptURL is the path the consent template loads the script from.
// Hardcoded to the /mcp surface, like the install-page script.
var consentScriptURL = "/mcp/consent-page-" + consentScriptHash + ".js"

// remoteSetHashEmpty is the SHA-256 of an empty remote-set, used by the
// consent record's remote_set_hash column when the issuer has no remote
// session clients (the only case today). The empty case is NOT skipped —
// every consent binds to a specific hash so a later non-empty set
// invalidates prior consents.
var remoteSetHashEmpty = func() string {
	h := sha256.Sum256([]byte("[]"))
	return base64.RawURLEncoding.EncodeToString(h[:])
}()

// ConsentPath is the path the consent page's forms post to.
func (d consentTemplateData) ConsentPath() string {
	if d.SharedConsentPath != "" {
		return d.SharedConsentPath
	}
	return "/" + d.MCPRouteBase.String() + "/" + d.MCPSlug + "/connect"
}

// consentFormMaxBytes caps the consent form body to defend against memory
// exhaustion (gosec G120). The tool picker can post toolfilter.MaxTools names
// of up to consentInventoryMaxNameBytes bytes each, inflated up to 3x by URL
// encoding, with 64 KiB reserved for fixed fields.
const consentFormMaxBytes = int64(toolfilter.MaxTools*(3*consentInventoryMaxNameBytes+len("&tools=")) + consentFormFixedFieldsMaxBytes)

// consentFormFixedFieldsMaxBytes bounds non-tool fields and each encoded field,
// so parsing never buffers the complete multi-megabyte selection body.
const consentFormFixedFieldsMaxBytes = 64 << 10 // 64 KiB

// consentFormMaxFields allows every selected tool plus room for consent metadata.
const consentFormMaxFields = toolfilter.MaxTools + 64

// parseConsentForm keeps the consent budget independent of net/url's default
// 10,000-parameter limit, which also counts the form's non-tool fields.
func parseConsentForm(w http.ResponseWriter, r *http.Request) error {
	if r.PostForm == nil {
		r.Body = http.MaxBytesReader(w, r.Body, consentFormMaxBytes)
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err == nil && contentType == "application/x-www-form-urlencoded" {
			scanner := bufio.NewScanner(r.Body)
			scanner.Buffer(nil, consentFormFixedFieldsMaxBytes+1)
			scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
				if i := bytes.IndexByte(data, '&'); i >= 0 {
					return i + 1, data[:i], nil
				}
				if atEOF {
					return len(data), data, bufio.ErrFinalToken
				}
				return 0, nil, nil
			})
			form := make(url.Values)
			fields, fixedBytes := 0, 0
			for scanner.Scan() {
				fields++
				if fields > consentFormMaxFields {
					return fmt.Errorf("consent form exceeds %d fields", consentFormMaxFields)
				}
				values, err := url.ParseQuery(scanner.Text())
				if err != nil {
					return fmt.Errorf("decode consent form field: %w", err)
				}
				for key, fieldValues := range values {
					if key == "tools" {
						for _, name := range fieldValues {
							if len(name) > consentInventoryMaxNameBytes {
								return fmt.Errorf("consent tool name exceeds %d bytes", consentInventoryMaxNameBytes)
							}
						}
					} else {
						fixedBytes += len(scanner.Bytes())
						if fixedBytes > consentFormFixedFieldsMaxBytes {
							return fmt.Errorf("consent metadata exceeds %d bytes", consentFormFixedFieldsMaxBytes)
						}
					}
					form[key] = append(form[key], fieldValues...)
				}
			}
			if err := scanner.Err(); err != nil {
				return fmt.Errorf("read consent form field: %w", err)
			}
			r.PostForm = form
		}
	}
	if err := r.ParseForm(); err != nil {
		return fmt.Errorf("parse consent form: %w", err)
	}
	return nil
}

type consentApprovalError struct {
	// Message explains why this origin or capture cannot be approved.
	Message string
	// ActionURL leads to the required surface or access request.
	ActionURL string
	// ActionLabel names the recovery action when one exists.
	ActionLabel string
}

// consentTemplateData is the field set the consent template renders against.
type consentTemplateData struct {
	CatalogChanges *catalogChanges
	// GatewayDefaultMode labels the gateway default when choosing discovery.
	GatewayDefaultMode string
	// CodeModeUnavailable explains a stored code choice that is currently served as Progressive.
	CodeModeUnavailable bool
	// ShowCodeMode exposes Python execution when the runtime accepts new selections.
	ShowCodeMode bool
	// ShowDiscoveryMode exposes optional gateway connection settings.
	ShowDiscoveryMode bool
	// DashboardInspectGateway uses gateway inventory with fixed Progressive discovery.
	DashboardInspectGateway bool
	// DashboardInspectClient has a Speakeasy-provisioned name, not a self-reported one.
	DashboardInspectClient bool
	// PrefillDiscoveryMode is the mode this subject chose on its previous
	// connection; empty selects the gateway default.
	PrefillDiscoveryMode metamcp.DiscoveryMode
	ClientName           string
	// ServerName is the server's or gateway's name, or its slug when it has none.
	ServerName   string
	MCPSlug      string
	MCPRouteBase mcproute.Base
	// SharedConsentPath is the consent page path on the issuer's shared
	// authorization server when it is serving the request. Empty when the
	// endpoint's own authorization server is, whose consent page lives under
	// MCPRouteBase and MCPSlug.
	SharedConsentPath  string
	State              string
	CSRFToken          string
	SubjectDisplay     string
	RedirectURI        string
	ScriptURL          string
	RemoteSessionCards []remoteSessionCard
	// ConsentEnabled gates the "Give Access" button; the service cards, a typed choice or a gateway's inventory decide it.
	ConsentEnabled bool
	// ApprovalError blocks approval while keeping Cancel available.
	ApprovalError *consentApprovalError
	// SelfApprovalError explains why the person cannot approve for
	// themselves on a page that can still approve for an agent.
	SelfApprovalError *consentApprovalError
	// FirstParty swaps the approve/deny client-grant footer for a terminal
	// completion message: a first-party challenge has no MCP client to grant
	// to, so linking the cards is the whole job.
	FirstParty bool
	// ClientIDOrigin is the host of the client_id URL for CIMD-resolved
	// clients, empty otherwise. Surfaced because a metadata document's
	// client_name (and logo) are attacker-chosen for any accepted document;
	// the origin is the trust anchor a human can actually verify
	// (draft-ietf-oauth-client-id-metadata-document-02 §8.5).
	ClientIDOrigin string
	// LoopbackRedirectWarning is set when a CIMD client will receive the
	// authorization code on a loopback redirect: any process on the user's
	// machine can bind the same port, so the page shows a caution (MCP
	// SHOULD).
	LoopbackRedirectWarning bool
	// AutoClose marks a fully completed first-party connection: every bound
	// remote_session_client is connected. The consent script closes only this
	// terminal state; partially-linked connections (some cards still
	// disconnected) and MCP client consent remain open.
	AutoClose bool
	// SessionDurationOptions is the "Session length" picker rendered as an
	// info row wired to the approve form: presets capped at the issuer's
	// maximum, preselecting the maximum. Empty hides the picker (first-party
	// pages, or a lookup failure — the mint then falls back to the maximum).
	SessionDurationOptions []sessionDurationOption
	// ShowToolsIsland renders the "Tool access" React island mount on every
	// non-first-party client-grant page. The island hydrates the picker from
	// ConsentToolsURL and owns enabling the approve button, which the
	// template renders disabled; a missing or failed bundle therefore fails
	// closed.
	ShowToolsIsland bool
	// GatewayInventory is the captured gateway inventory used by both consent views.
	GatewayInventory string
	// ConsentToolsURL is the state-authorized inventory action the island
	// POSTs its tools/list request to.
	ConsentToolsURL string
	// ConsentToolsScriptURL is the content-hashed island bundle URL.
	ConsentToolsScriptURL string
	// ConsentToolsPrefill is the subject's stored selection serialized for
	// the island bootstrap; empty when there is no restrictive prefill.
	ConsentToolsPrefill string
	// ConsentToolsDeferred tells the island that a "not connected" inventory
	// answer only means identity chaining has not run yet, so approval
	// proceeds with the unrestricted default.
	ConsentToolsDeferred bool
	// ValidationDeadlineMS is the callback probe's absolute deadline. Only first-party pages poll because reloading interactive consent would discard unsaved tool choices.
	ValidationDeadlineMS int64
	// ConnectedCardCount is the number of RemoteSessionCards already linked or
	// holding a usable chained credential, rendered as the "n of m connected"
	// summary above the service list.
	ConnectedCardCount int
	// Styles is the compiled design-system stylesheet inlined into the
	// document head. A build artifact, never user input.
	Styles template.CSS
	// SelectedSessionDuration is the preselected length, surfaced on the
	// summary line so the session's lifetime is visible without opening the
	// configuration disclosure. Empty when there is no picker.
	SelectedSessionDuration string
	// AgentSelectionEnabled exposes the existing-agent selector only after the
	// human authorizer, rollout gates, and fixed endpoint target are verified.
	AgentSelectionEnabled bool
	AgentOptions          []consentAgentOption
	AgentSetupURL         string
	// Gateway replaces the list of services on a gateway's page with its
	// servers, or, on one server's connect page, narrows RemoteSessionCards
	// to that server's services. Nil for every other endpoint.
	Gateway *gatewayConsentView
	// UpstreamAuth is the direct server's outbound credential choice. Nil
	// for every other endpoint.
	UpstreamAuth *consentServerAuth
}

// sessionDurationOption is one <option> of the consent page's session length
// picker.
type sessionDurationOption struct {
	Hours int
	Label string
	// ShortLabel drops the "(maximum)" qualifier so the duration reads as a
	// plain phrase on the summary line ("signing in as … for 2 weeks").
	ShortLabel string
	Selected   bool
}

// remoteSessionCard is the per-remote view rendered by the {{range}} block
// in the consent template. Connect/Disconnect are POST actions
// against the non-consuming consent action endpoint, so no outbound
// authorize URL is prebuilt here.
//
// Connected, Expired and Unroutable are mutually exclusive and reflect the
// stored remote_session's usability: Connected means the runtime gate will
// accept it and forward it to this endpoint's backend; Expired means a stale
// link exists that must be re-established; Unroutable means a live link
// exists but was minted for another upstream (or before resources were
// recorded), so this endpoint's routing would never forward it; all false
// means never connected. Only Connected enables consent — the other two are
// no better than none until the user reconnects.
type remoteSessionCard struct {
	// consentPermissionsHash fingerprints the effective upstream request.
	consentPermissionsHash string
	// consentReuseReady requires a routable connection with all requested scopes.
	consentReuseReady bool

	ClientID   string
	IssuerSlug string

	// IssuerDisplay is the card's label: the resource's own name when the
	// client carries one, else the issuer's operator-set display name, else the slug. Issuer
	// branding is Speakeasy-controlled and tenant-set, unlike the
	// attacker-chosen CIMD client_name/logo_uri surfaced via
	// ClientIDOrigin, so the two stay visually separate on the page.
	IssuerDisplay string

	// IssuerLogoURL points at the issuer's logo through the public
	// assets.serveImage endpoint, empty when the issuer has no logo.
	IssuerLogoURL string

	// IssuerDocumentationURL is the documentation link (resource's, else issuer's); rendered only when non-empty.
	IssuerDocumentationURL string

	// IssuerPolicyURL is the data-usage policy link (resource's, else issuer's); rendered only when non-empty.
	IssuerPolicyURL string

	// IssuerTosURL is the terms link (resource's, else issuer's); rendered only when non-empty.
	IssuerTosURL string

	Connected  bool
	Expired    bool
	Unroutable bool
	// Reason says why an expired, unroutable or ended connection can't be used; empty otherwise.
	Reason string
	// Chained marks a card without a usable interactive link whose upstream identity chaining is configured to serve; Connect stays a fallback.
	Chained bool
	// ChainCheck is a chained card's exchange check state; the page script settles pending.
	ChainCheck string
	// ChainMessage is the user-safe reason a rejected check shows.
	ChainMessage string
	CanRefresh   bool
	// IdentityReconnect marks a connected grant lacking openid while a reconnect would request it.
	IdentityReconnect bool

	// AttachmentReconnect requires this popup to produce a fresh grant for an agent attachment.
	AttachmentReconnect bool
	// Access expiry describes the current credential. Refresh expiry is kept
	// separate because a renewable one-hour access token is not a connection
	// with "no expiry." Empty values mean the provider omitted that lifetime.
	AccessExpiresAt string
	AccessExpiresIn string
	// AuthorizationExpiresAt is the absolute end of the grant, which no amount
	// of background refreshing extends.
	AuthorizationExpiresAt string
	AuthorizationExpiresIn string

	// ConnectedAs is upstream-supplied text, rendered escaped as a secondary line.
	ConnectedAs string
	// AccountChips is upstream-supplied provider context (workspace, team, login), rendered escaped on its own line.
	AccountChips []string
	// IdentityCaveat qualifies ConnectedAs when it was not recorded as the grant's identity; rendered as a hover note.
	IdentityCaveat string

	// TokenActive is set when the provider's introspection last reported the access token active.
	TokenActive bool
	// TokenExpiresAt and TokenExpiresIn are that token's deadline: introspection's exp, else the
	// stored access expiry; empty when neither is known.
	TokenExpiresAt string
	TokenExpiresIn string

	// Unavailable: an outage on record stops this connection's expired credential being renewed.
	Unavailable bool

	// UnavailableTunnel: the outage is on a tunnel, which reconnecting also goes through.
	UnavailableTunnel bool

	// SignInAddress: the sign-in provider's address can't be used, so an administrator must fix it.
	SignInAddress bool

	// signInAddressFailure is which address problem SignInAddress is.
	signInAddressFailure guardian.AddressFailure

	// cannotStartSignIn: the provider offers no browser sign-in.
	cannotStartSignIn bool
	// signsInToTwoResources: gateway members at different resources share this card, so the login can't pick one.
	signsInToTwoResources bool
	// ConnectBlock is why Connect can't work for this person, when it can't.
	ConnectBlock connectBlocked

	// Verified, Rejected, Inactive, Unverified: the last probe's verdict; all false when none ran.
	Verified   bool
	Rejected   bool
	Inactive   bool
	Unverified bool
	// ValidatedAt and ValidatedAgo describe when that validation ran.
	ValidatedAt  string
	ValidatedAgo string
	// ValidationReason is the Speakeasy-authored explanation of a non-valid verdict.
	ValidationReason string
	// ValidationNotice is fixed page copy about a verify that did not run.
	ValidationNotice string
	// CanValidate marks a card whose credential this endpoint forwards upstream, so a check has a target.
	CanValidate bool
	// Pending marks a card whose automatic verification is still running, so the page refreshes until its verdict lands.
	Pending bool
	// SharedServerNote names, on a gateway server's connect page, the other
	// servers connecting this service also makes usable. Empty elsewhere.
	SharedServerNote string

	// remoteSessionIssuerID and projectID are the card's client's
	// authorization server and owning project, which match it to the gateway
	// servers it signs in to.
	remoteSessionIssuerID uuid.UUID
	projectID             uuid.NullUUID

	// expiredBecause, canReregister and outageUnknown say why the card needs action, for its connection row.
	expiredBecause remotesessions.ExpiryCause
	canReregister  bool
	outageUnknown  bool

	// remoteSessionID and issuerURL name the grant and provider on the card's connection row.
	remoteSessionID uuid.UUID
	issuerURL       string
}

// cardPanel is which detail lines a card renders. The status line says whether
// the grant is live; the panel describes a live grant, plus the one thing that
// stays useful when it is not: which account it was. The template checks only
// these booleans.
type cardPanel struct {
	// GrantLive is a connected card whose status line does not say reconnect.
	GrantLive bool

	ShowIdentity         bool
	ShowAccountContext   bool
	ShowToken            bool
	ShowValidationReason bool
	ShowAutoRefresh      bool
	ShowAccessEnd        bool

	// ShowLinks is the issuer's documentation, policy, and terms links; shown in every state.
	ShowLinks bool

	// ShowDetails is whether the disclosure renders at all: any line above.
	ShowDetails bool
}

// Panel decides the detail lines from the card's state.
func (c remoteSessionCard) Panel() cardPanel {
	reconnect := c.connectionDown() || c.Rejected || c.Inactive || c.Expired || c.Unroutable || c.IdentityReconnect || c.AttachmentReconnect
	hasGrant := c.Connected || c.Expired || c.Unroutable
	p := cardPanel{
		GrantLive:            c.Connected && !reconnect,
		ShowIdentity:         hasGrant && c.ConnectedAs != "",
		ShowAccountContext:   false,
		ShowToken:            false,
		ShowValidationReason: false,
		ShowAutoRefresh:      false,
		ShowAccessEnd:        false,
		ShowLinks:            c.IssuerDocumentationURL != "" || c.IssuerPolicyURL != "" || c.IssuerTosURL != "",
		ShowDetails:          false,
	}
	p.ShowAccountContext = hasGrant && len(c.AccountChips) > 0
	if p.GrantLive {
		p.ShowToken = c.TokenActive
		p.ShowValidationReason = c.Unverified && c.ValidationReason != ""
		p.ShowAutoRefresh = c.CanRefresh
		p.ShowAccessEnd = c.AuthorizationExpiresIn != ""
	}
	p.ShowDetails = p.ShowIdentity || p.ShowAccountContext || p.ShowToken || p.ShowValidationReason || p.ShowAutoRefresh || p.ShowAccessEnd || p.ShowLinks
	return p
}

// HandleConsent serves the GET (consent UI) and POST (Give Access /
// Cancel) for the issuer-gated authn-challenge flow. Mounted at
// `GET, POST /mcp/{mcpSlug}/connect`.
//
// On POST + Give Access:
//
//   - Verify the consent CSRF token stored on AuthnChallengeState.
//   - Use the subject that was already resolved into AuthnChallengeState.
//   - Persist a user_session_consents row binding (principal, client,
//     remote_set_hash). Even the empty-remote-set case is bound to a
//     specific hash so consent can't be CSRF'd past on a future issuer
//     change.
//   - Mint a UserSessionGrant in Redis carrying everything HandleToken
//     needs to mint a JWT (sub, client_id, redirect_uri, code_challenge,
//     scope) and 302 the MCP client to its registered redirect_uri with
//     `?code={code}&state={original_state}`.
func (s *Service) HandleConsent(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}
	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))
	endpoint, err := s.LoadResolvedMcpEndpointBySlug(ctx, logger, mcpSlug, mcproute.MCP)
	if err != nil {
		return err
	}
	return s.ServeConsent(w, r, endpoint)
}

// ServeConsentScript serves the consent page's client-side script with
// immutable cache headers. Mounted at `GET /mcp/consent-page-{hash}.js`.
// The hash in the path is content-derived, so a mismatch is a stale URL.
func (s *Service) ServeConsentScript(w http.ResponseWriter, r *http.Request) error {
	if chi.URLParam(r, "hash") != consentScriptHash {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}

	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(consentScriptData); err != nil {
		return oops.E(oops.CodeUnexpected, err, "write consent script response").LogError(r.Context(), s.logger)
	}
	return nil
}

// ServeConsent is the post-resolution entry point for the consent UI
// (GET) and consent POST handlers, called by HandleConsent after slug
// resolution.
func (s *Service) ServeConsent(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	switch r.Method {
	case http.MethodGet:
		return s.serveConsentGet(w, r, endpoint)
	case http.MethodPost:
		return s.serveConsentPost(w, r, endpoint)
	default:
		return oops.E(oops.CodeBadRequest, nil, "method not allowed").LogError(r.Context(), s.logger)
	}
}

func (s *Service) serveConsentGet(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) (retErr error) {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)

	stateID := r.URL.Query().Get("state")
	if stateID == "" {
		return fmt.Errorf("validate consent request: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, logger), oauthui.ReasonInvalidLink))
	}

	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			if switched := s.switchedConsentError(ctx, logger, endpoint, stateID); switched != nil {
				return switched
			}
		}
		return consentChallengeCacheError(ctx, logger, err)
	}
	if challengeState.FirstParty {
		defer func() { retErr = s.firstPartyBrowserError(retErr, challengeState.connectionPopup()) }()
	}
	if err := validateChallengeBrowser(r, challengeState, false); err != nil {
		return s.consentBrowserError(r, endpoint, challengeState, err)
	}
	logger = logger.With(attr.SlogOAuthFlowID(challengeState.FlowID))
	if err := endpoint.ValidateChallenge(ctx, challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageConsent)
		}
		return oauthAuthorityError(err).LogError(ctx, logger)
	}
	if confirmID := r.URL.Query().Get(remoteLoginConfirmParam); confirmID != "" && challengeState.remoteLoginConfirmOnConsent() {
		return s.continueRemoteLoginHop(w, r, confirmID, &challengeState)
	}
	// One snapshot covers admission and consent lookups; attempt labelling reads the store per call.
	clientCatalog := s.aiCatalog.SnapshotFor(ctx)
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, challengeState.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.Subject(challengeState.Subject), mcpconnectionattempts.FromRequest(r))
	t.Attach(challengeState.connectionAttempt(clientCatalog, endpoint))
	defer t.Finish(ctx)

	if managedRestartAtConsent(challengeState) {
		t.Continue()
		return s.completeManagedRestart(w, r, logger, endpoint, challengeState)
	}

	if challengeState.Federation != nil || browserHandoffAtOrigin(challengeState) {
		t.Continue()
		return s.completeFederatedBrowserHandoff(w, r, endpoint, challengeState)
	}

	catalogReview := challengeState.CodeReconnect.reviewReady()
	if catalogReview {
		challengeState.ClientID = challengeState.CodeReconnect.ClientID
	}
	clientName := "Speakeasy"
	clientIDOrigin := ""
	loopbackRedirectWarning := false
	var clientRowID uuid.UUID
	if !challengeState.FirstParty || catalogReview {
		client, err := s.resolveUserSessionClient(ctx, logger, endpoint, clientCatalog, challengeState.ClientID, lookupClientOnly)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				t.Refuse(ctx, mcpconnectionattempts.CodeUnknownClientID)
				return oops.E(oops.CodeBadRequest, err, "MCP sign-in client revoked").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in client").LogError(ctx, logger)
		}
		clientRowID = client.ID
		clientName = client.ClientName
		if client.ClientIDMetadataUri.Valid {
			if u, err := url.Parse(client.ClientIDMetadataUri.String); err == nil {
				clientIDOrigin = u.Host
			}
			if u, err := url.Parse(challengeState.RedirectURI); err == nil && cimd.IsLoopbackRedirectURI(u) {
				loopbackRedirectWarning = true
			}
		}
	}

	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeBadRequest, nil, "authn challenge subject is not resolved").LogWarn(ctx, logger)
	}
	// A reload invalidates approval from earlier tabs, refused or not.
	if endpoint.MetaMcpServerID.Valid {
		if err := s.consentToolInventoryCache.DeleteByPrefix(ctx, "consentToolInventory:"+stateID+":"); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "could not invalidate the previous gateway capture")
		}
	}
	access := s.decideConsentAccess(ctx, logger, endpoint, challengeState, consentApproves(challengeState, consentFocus(endpoint, challengeState, r)))
	if access.access == consentAccessRefused {
		if offered, err := s.offerAccountSwitch(w, r, logger, endpoint, challengeState, t, clientName); offered || err != nil {
			return err
		}
	}
	if refusal := access.refusal(ctx, logger, t, false); refusal != nil {
		return refusal
	}

	if isDirectHostedValidation(endpoint) {
		incomplete, err := s.hostedConsentSetupIncomplete(ctx, endpoint.OrganizationID, endpoint.ProjectID, endpoint.McpServerID.UUID)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "read hosted authentication setup").LogError(ctx, logger)
		}
		if incomplete {
			t.Refuse(ctx, mcpconnectionattempts.CodeUpstreamSignInNotSetUp)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			w.Header().Set("X-Frame-Options", "DENY")
			if _, err := w.Write([]byte("<!doctype html><html lang=\"en\"><title>Authentication setup incomplete</title><main><h1>Authentication setup incomplete</h1><p>" + hostedSetupNotice + "</p></main></html>")); err != nil {
				return fmt.Errorf("write hosted authentication setup notice: %w", err)
			}
			return nil
		}
	}

	subjectDisplay := resolveSubjectDisplay(ctx, s.db, *challengeState.Subject)

	if err := s.connectPendingSignIn(ctx, logger, endpoint, challengeState); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return err
	}

	cards, err := s.buildRemoteSessionCards(ctx, endpoint, challengeState, true, nil)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build Authorization Server session cards").LogError(ctx, logger)
	}
	validationDeadlineMS := int64(0)
	if deadlineMS, parseErr := strconv.ParseInt(r.URL.Query().Get("verifying_until"), 10, 64); parseErr == nil {
		now := time.Now()
		deadline := time.UnixMilli(deadlineMS)
		maxDeadline := now.Add(s.metaRuntime.ValidationTimeout)
		if deadline.After(now) && !deadline.After(maxDeadline) {
			clientID := r.URL.Query().Get("verifying_client")
			for i := range cards {
				if cards[i].ClientID == clientID && cards[i].Connected && cards[i].ValidatedAt == "" {
					cards[i].Pending = true
					if challengeState.FirstParty {
						validationDeadlineMS = deadlineMS
					}
					break
				}
			}
		}
	}
	if outage := r.URL.Query().Get("refresh_unavailable"); outage != "" {
		for i := range cards {
			if cards[i].ClientID == outage {
				cards[i].ValidationNotice = refreshUnavailableNotice
			}
		}
	}
	if reconnect := r.URL.Query().Get("refresh_reconnect"); reconnect != "" {
		for i := range cards {
			if cards[i].ClientID == reconnect {
				cards[i].ValidationNotice = refreshReconnectNotice(cards[i].OffersConnect())
			}
		}
	}
	if unfinished := r.URL.Query().Get("validate_unfinished"); unfinished != "" {
		for i := range cards {
			// An Unavailable card already says so, from stored state.
			if cards[i].ClientID == unfinished && !cards[i].connectionDown() {
				cards[i].ValidationNotice = validationUnfinishedNotice
			}
		}
	}
	if limited := r.URL.Query().Get("validate_limited"); limited != "" {
		for i := range cards {
			if cards[i].ClientID == limited {
				cards[i].ValidationNotice = validationLimitedNotice
			}
		}
	}
	if failed := r.URL.Query().Get("validate_failed"); failed != "" {
		for i := range cards {
			// An expired or unconnected card already names its action.
			if cards[i].ClientID == failed && cards[i].Connected {
				cards[i].ValidationNotice = verifyNoticeMessage(r.URL.Query().Get("validate_notice"))
			}
		}
	}

	// A gateway's page approves the gateway and lists its servers; the
	// services it shows are those of one server, on that server's connect
	// page. A first-party connect opened for a server lands on its page, and
	// an explicit server parameter (empty for the gateway's own page) wins,
	// except code reconnect always pins focus to its bound server.
	var gateway *gatewayConsentView
	focusServer := ""
	if endpoint.MetaMcpServerID.Valid {
		focus := consentFocus(endpoint, challengeState, r)
		if len(focus) > maxFocusServerLength {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("focus_server_too_long"))
			return oops.E(oops.CodeBadRequest, nil, "server is too long").LogError(ctx, logger)
		}
		view, focused, gerr := s.gatewayConsent(ctx, endpoint, challengeState, cards, focus, access.members, focus)
		if gerr != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, gerr, "build gateway consent").LogError(ctx, logger)
		}
		gateway = view
		cards = focused
		if view.Focus != nil {
			focusServer = view.Focus.Slug
		}
	}

	catalogFallback := challengeState.CodeReconnect != nil && r.URL.Query().Get("catalog_reconnect") == "required"
	if challengeState.CodeReconnect.catalogPending() && !catalogReview && !catalogFallback {
		for i := range cards {
			cards[i].Connected = false
			cards[i].AttachmentReconnect = true
		}
	}

	upstreamAuth, err := s.directConsentAuthChoice(ctx, endpoint, challengeState, cards, uuid.Nil)
	if err != nil && challengeState.FirstParty {
		// It only decides blocks here, which an unknown choice leaves open.
		logger.WarnContext(ctx, "read credential choices", attr.SlogError(err))
		upstreamAuth, err = nil, nil
	}
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "read credential choices").LogError(ctx, logger)
	}
	cardAuth := upstreamAuth
	if gateway != nil && gateway.Focus != nil {
		cardAuth = gateway.focusAuth
	}
	setConnectBlocks(cards, cardAuth, access)
	// A first-party page approves nothing, so it offers no credential to choose.
	if challengeState.FirstParty {
		upstreamAuth = nil
	}

	connectedCardCount := 0
	for _, c := range cards {
		// The page's count. consentCardsApprovable decides approval.
		if c.CountsConnected() {
			connectedCardCount++
		}
	}
	// Gateway capture below decides whether any member can be approved.
	consentEnabled := gateway != nil || consentCardsApprovable(cards)
	if upstreamAuth != nil {
		// The chosen credential decides, not whether some service card is
		// connected: a shared credential needs no connection at all.
		consentEnabled = upstreamAuth.Approvable()
	}

	agentSelectionEnabled := false
	agentSetupURL := ""
	var agentOptions []consentAgentOption
	if !challengeState.FirstParty && challengeState.AuthorizerUserID != "" {
		if setupURL, serr := s.agentSetupURL(ctx, logger, endpoint.OrganizationID); serr != nil {
			logger.WarnContext(ctx, "agent selection unavailable", attr.SlogError(serr))
		} else if options, aerr := access.eligibleAgents(func() ([]consentAgentOption, error) { return s.eligibleConsentAgents(ctx, challengeState, endpoint) }); aerr != nil {
			logger.WarnContext(ctx, "eligible agent selection unavailable", attr.SlogError(aerr))
		} else {
			agentSelectionEnabled = true
			agentSetupURL = setupURL
			agentOptions = options
		}
	}

	if r.URL.Query().Get("consent") != "required" && len(agentOptions) == 0 &&
		consentReuseEligible(endpoint, challengeState) && consentBrowserMatches(r, challengeState, time.Now()) &&
		consentRemoteFingerprint(endpoint, cards) != "" {
		lockedDown, lockdownErr := s.customDomainLockdownApplies(ctx, logger, endpoint.ProjectID)
		if consentToolPickerEligible(endpoint) && lockdownErr == nil && !lockedDown {
			if _, lookupErr := usersessions_repo.New(s.db).GetUserSessionConsentResource(ctx, consentResourceParams(endpoint, challengeState, clientRowID)); lookupErr == nil {
				t.Continue()
				return renderConsentReuse(w, endpoint, challengeState)
			} else if !errors.Is(lookupErr, pgx.ErrNoRows) {
				logger.WarnContext(ctx, "saved consent lookup unavailable", attr.SlogError(lookupErr))
			}
		}
	}

	// Skip the interstitial when it has nothing to ask. A server fronting a
	// single upstream that the subject has not linked yet leaves the page with
	// exactly one useful control, and the user already expressed intent by
	// starting the authorization — so send them straight to the provider and
	// let them land back here with something to approve. Multi-service pages
	// keep the list: each provider is its own consent decision, and a silent
	// chain of redirects through three login screens is worse than a list that
	// shows what is being asked for.
	// When an eligible existing agent is available, render the choice before
	// starting any human remote-credential flow. A user who chooses themselves
	// can still connect the service from the rendered cards.
	// On a gateway, only a connect opened for one server, as a tool call's
	// link opens it, goes straight on to that server's provider. A server
	// picked from the gateway's list shows its page first, which says what
	// connecting does.
	autoConnectCards := cards
	if challengeState.FirstParty && challengeState.Subject != nil {
		pendingClient := challengeState.ReauthenticateClientID
		if s.bindingRefresh != nil && challengeState.BindingRefreshAttemptID != "" {
			client, err := s.bindingRefresh.PendingClient(ctx, challengeState.BindingRefreshAttemptID, *challengeState.Subject)
			if err != nil {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return fmt.Errorf("read attachment reconnect requirement: %w", err)
			}
			if client != uuid.Nil {
				pendingClient = client
			}
		}
		if pendingClient != uuid.Nil {
			found := false
			for i := range cards {
				if cards[i].ClientID == pendingClient.String() {
					cards[i].AttachmentReconnect = true
					cards[i].ConnectBlock = connectBlock(cards[i], cardAuth, access)
					target := cards[i]
					target.Connected = false
					autoConnectCards = []remoteSessionCard{target}
					found = true
					break
				}
			}
			if !found {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
				return oops.E(oops.CodeForbidden, nil, "requested reconnect client is not available on this server")
			}
		}
	}

	autoConnect := gateway == nil || (gateway.Focus != nil && challengeState.FirstParty && challengeState.FocusServer == gateway.Focus.Slug)
	// The tools island re-reads this page to update a card in place; that read must not start a sign-in.
	cardRefresh := r.Header.Get(consentCardRefreshHeader) != ""
	if len(agentOptions) == 0 && autoConnect && !catalogFallback && !catalogReview && !cardRefresh {
		if redirected, err := s.maybeAutoConnect(ctx, w, r, logger, endpoint, challengeState, autoConnectCards, focusServer); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return err
		} else if redirected {
			t.Continue()
			return nil
		}
	}

	// First-party pages mint no user session, so there is no length to pick.
	// A lookup failure degrades to no picker rather than a failed render; the
	// mint falls back to the issuer default in that case anyway.
	// A gateway server's connect page has no approval for a length to apply to.
	var durationOptions []sessionDurationOption
	if !challengeState.FirstParty && focusServer == "" {
		if issuer, ierr := usersessions_repo.New(s.db).GetUserSessionIssuerByID(ctx, usersessions_repo.GetUserSessionIssuerByIDParams{
			ID:             endpoint.UserSessionIssuerID,
			ProjectID:      endpoint.ProjectID,
			OrganizationID: endpoint.OrganizationID,
		}); ierr == nil {
			durationOptions = buildSessionDurationOptions(issuer)
		}
	}

	// Modern single-server endpoints offer optional tool selection. Gateways
	// require a complete capture before approving any discovery mode.
	showToolsIsland := false
	if (!challengeState.FirstParty || catalogReview) && focusServer == "" {
		showToolsIsland = consentToolPickerEligible(endpoint)
	}
	var gatewayInventory string
	var approvalError *consentApprovalError
	var consentProblem mcpconnectionattempts.Happened
	if gateway != nil && gateway.Focus == nil && gateway.onlyIncompleteHostedMembers() {
		approvalError = &consentApprovalError{Message: "An administrator must finish Authorization Server setup for the gateway's hosted servers.", ActionURL: "", ActionLabel: ""}
		consentProblem = mcpconnectionattempts.CodeUpstreamSignInNotSetUp
		showToolsIsland = false
	}
	if catalogFallback {
		approvalError = &consentApprovalError{Message: "Session expired. Please reconnect.", ActionURL: "", ActionLabel: ""}
		consentProblem = mcpconnectionattempts.CodeConnectionCatalogExpired
	}
	if showToolsIsland && gateway != nil {
		lockedDown, lockErr := s.endpointCustomDomainLockdown(ctx, logger, endpoint)
		if lockErr != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return lockErr
		}
		if lockedDown {
			domain, domainErr := customdomainsrepo.New(s.db).GetCustomDomainByOrganization(ctx, endpoint.OrganizationID)
			if domainErr != nil {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return oops.E(oops.CodeUnavailable, domainErr, "could not load the gateway's custom domain")
			}
			approvalError = &consentApprovalError{Message: "This gateway's custom domain is not ready. Ask an administrator to finish setup before reconnecting your client.", ActionURL: "", ActionLabel: ""}
			consentProblem = mcpconnectionattempts.CodeCustomDomainNotReady
			if domain.Verified && domain.Activated {
				consentProblem = mcpconnectionattempts.CodeCustomDomainRequired
				gatewayURL, err := endpoint.RootURL("https://" + domain.Domain)
				if err != nil {
					t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
					return oops.E(oops.CodeUnexpected, err, "build custom-domain gateway URL").LogError(ctx, logger)
				}
				approvalError = &consentApprovalError{Message: "Reconnect your AI client using this gateway's MCP URL on its custom domain:", ActionURL: gatewayURL, ActionLabel: gatewayURL}
			}
		} else {
			gatewayInventory, err = s.captureGatewayConsentInventory(r, endpoint, challengeState, gateway)
			if err != nil {
				logger.WarnContext(ctx, "gateway consent capture failed", attr.SlogError(err))
				approvalError = &consentApprovalError{Message: "We could not load this gateway's tools, so you cannot approve it yet. Reload the page to try again. If this keeps happening, contact your administrator.", ActionURL: "", ActionLabel: ""}
				consentProblem = mcpconnectionattempts.CodeMemberToolsMissing
				if errors.Is(err, errConsentInventoryUnavailable) {
					consentProblem = mcpconnectionattempts.CodeInternalError
				}
				if denied, ok := errors.AsType[*oops.ShareableError](err); ok && denied.Code == oops.CodeForbidden {
					consentProblem = mcpconnectionattempts.CodeNoServerAccess
					approvalError.Message = "You do not have access to this gateway. Request access before approving it."
					approvalError.ActionURL = s.requestAccessURL(ctx, endpoint.connectResourceID().String(), consentServerName(endpoint))
					approvalError.ActionLabel = "Request access"
					if endpoint.IsOrganizationGateway() {
						if auth, ok := contextvalues.GetAuthContext(ctx); ok && auth != nil {
							approvalError.ActionURL = mcpaccess.AuthorizationChallengesURL(s.siteURL, auth.OrganizationSlug)
						}
					}
				}
				if errors.Is(err, errConsentInventoryTooManyTools) {
					consentProblem = mcpconnectionattempts.CodeCatalogTooLarge
					approvalError.Message = "This gateway has too many tools to approve. Ask an administrator to reduce the tool inventory."
				}
				if errors.Is(err, errConnectionCatalogTooLarge) {
					consentProblem = mcpconnectionattempts.CodeCatalogTooLarge
					approvalError.Message = "Tool definitions are too large to approve here. Ask an administrator to reduce the tool inventory."
				}
				if errors.Is(err, errConsentCaptureSuperseded) {
					consentProblem = nil
					approvalError.Message = "This page was replaced by a newer one. Reload the page to continue."
				}
			} else if !gateway.AnyReady() {
				approvalError = &consentApprovalError{Message: "No servers could be verified. Resolve the server statuses above before approving access.", ActionURL: "", ActionLabel: ""}
				consentProblem = noReadyServerHappened(gateway)
			}
		}
	} else if showToolsIsland {
		lockedDown, lerr := s.endpointCustomDomainLockdown(ctx, logger, endpoint)
		if lerr != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return lerr
		}
		showToolsIsland = !lockedDown
	}
	// With an agent to approve for, the submission judges the chosen
	// subject's credential, so the person's own status only blocks approving
	// for themselves.
	var selfApprovalError *consentApprovalError
	if approvalError == nil && upstreamAuth != nil && (upstreamAuth.Status == consentAuthNoAccess || upstreamAuth.Status == consentAuthSetupIncomplete) {
		problem := &consentApprovalError{Message: upstreamAuth.Problem(), ActionURL: "", ActionLabel: ""}
		consentProblem = mcpconnectionattempts.CodeUpstreamSignInNotSetUp
		if upstreamAuth.Status == consentAuthNoAccess {
			// No link: access to a connection comes from its audience, which can't be requested.
			consentProblem = mcpconnectionattempts.CodeNoServerAccess
		}
		if agentSelectionEnabled {
			selfApprovalError = problem
		} else {
			approvalError = problem
		}
	}
	if approvalError == nil && access.access == consentAccessAgentOnly {
		// The tool list and approval are the person's own, which they don't have.
		showToolsIsland = false
		consentEnabled = false
		selfApprovalError = access.selfApprovalProblem()
	}
	if approvalError != nil {
		showToolsIsland = false
		consentEnabled = false
		agentSelectionEnabled = false
	}

	prefillAttr := ""
	if showToolsIsland {
		if policy := s.consentStoredSessionPolicy(ctx, endpoint, *challengeState.Subject, clientRowID); policy != nil {
			prefillAttr = consentPrefillAttr(policy.Selection, policy.Catalog)
		}
	}
	var changes *catalogChanges
	if catalogReview && approvalError == nil {
		policy, previous, readErr := s.loadReconnectConnection(ctx, usersessions_repo.New(s.db), endpoint, challengeState, time.Now())
		if readErr != nil {
			s.refuseReconnect(r, logger, t, challengeState.connectionAttempt(clientCatalog, endpoint), readErr)
			return readErr
		}
		inventory, readErr := s.consentToolInventoryCache.Get(ctx, consentToolInventoryCacheKey(stateID, "", endpointToolSelectionResource(endpoint)))
		if readErr != nil {
			s.refuseReconnect(r, logger, t, challengeState.connectionAttempt(clientCatalog, endpoint), readErr)
			return fmt.Errorf("read captured review inventory: %w", readErr)
		}
		diff, diffErr := compareCatalogInventory(previous, inventory)
		if diffErr != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return fmt.Errorf("compare tool definitions: %w", diffErr)
		}
		changes = &diff
		prefillAttr = consentPrefillAttr(policy.Selection, policy.Catalog)
	}
	inventoryDeferred := gateway == nil && consentInventoryDeferred(cards, prefillAttr != "")
	gatewayModeOffered := !challengeState.FirstParty && focusServer == "" && gatewayDiscoveryOptionsOffered(endpoint)
	dashboardInspectGateway := gatewayModeOffered && challengeState.ClientID == dashboardInspectClientID
	showDiscoveryMode := gatewayModeOffered && !dashboardInspectGateway
	var prefillDiscoveryMode metamcp.DiscoveryMode
	if showDiscoveryMode {
		prefillDiscoveryMode = s.consentDiscoveryModePrefill(ctx, endpoint, *challengeState.Subject, clientRowID)
	}

	gatewayDefaultMode := ""
	codeModeAvailable := showDiscoveryMode && s.CodeModeAvailable(ctx, endpoint.OrganizationID)
	codeModeUnavailable := prefillDiscoveryMode == metamcp.DiscoveryModeCode && !codeModeAvailable
	if codeModeUnavailable {
		prefillDiscoveryMode = metamcp.DiscoveryModeProgressive
	}
	if !dashboardInspectGateway && endpoint.isGateway() && focusServer == "" {
		defaultMode, readErr := s.gatewayDefaultDiscoveryMode(ctx, endpoint)
		// Display only: an unreadable default leaves the page without it.
		if readErr != nil {
			logger.WarnContext(ctx, "read gateway discovery mode", attr.SlogError(readErr))
		}
		switch {
		case readErr != nil:
		case defaultMode == metamcp.DiscoveryModeCode:
			gatewayDefaultMode = "Code Mode"
			// admitMetaGate serves Code Mode gateways as Progressive while the
			// runtime is off or the organization is not entitled to Code Mode.
			if !s.CodeModeAvailable(ctx, endpoint.OrganizationID) {
				gatewayDefaultMode = "Progressive"
				codeModeUnavailable = true
			}
		case defaultMode == metamcp.DiscoveryModeDirect:
			gatewayDefaultMode = "Direct"
		default:
			gatewayDefaultMode = "Progressive"
		}
	}
	data := consentTemplateData{
		GatewayDefaultMode:      gatewayDefaultMode,
		CodeModeUnavailable:     codeModeUnavailable,
		ClientName:              clientName,
		DashboardInspectClient:  challengeState.ClientID == dashboardInspectClientID,
		ServerName:              consentServerName(endpoint),
		MCPSlug:                 endpoint.Slug,
		MCPRouteBase:            endpoint.RouteBase,
		SharedConsentPath:       sharedConsentPath(endpoint),
		State:                   stateID,
		CSRFToken:               challengeState.CSRFToken,
		SubjectDisplay:          subjectDisplay,
		RedirectURI:             challengeState.RedirectURI,
		ScriptURL:               consentScriptURL,
		RemoteSessionCards:      cards,
		ConsentEnabled:          consentEnabled,
		ApprovalError:           approvalError,
		SelfApprovalError:       selfApprovalError,
		FirstParty:              challengeState.FirstParty && !catalogReview,
		CatalogChanges:          changes,
		ClientIDOrigin:          clientIDOrigin,
		LoopbackRedirectWarning: loopbackRedirectWarning,
		AutoClose:               !challengeState.CodeReconnect.catalogPending() && shouldAutoCloseFirstParty(challengeState.FirstParty, cards),
		SessionDurationOptions:  durationOptions,
		ShowToolsIsland:         showToolsIsland,
		GatewayInventory:        gatewayInventory,
		ShowDiscoveryMode:       showDiscoveryMode,
		DashboardInspectGateway: dashboardInspectGateway,
		PrefillDiscoveryMode:    prefillDiscoveryMode,
		ShowCodeMode:            codeModeAvailable,
		ConsentToolsURL:         endpoint.consentPath() + "/mcp",
		ConsentToolsScriptURL:   consentToolsScriptURL,
		ConsentToolsPrefill:     prefillAttr,
		ConsentToolsDeferred:    inventoryDeferred,
		ValidationDeadlineMS:    validationDeadlineMS,
		ConnectedCardCount:      connectedCardCount,
		Styles:                  consentpage.Styles,
		SelectedSessionDuration: selectedSessionDuration(durationOptions),
		AgentSelectionEnabled:   agentSelectionEnabled,
		AgentOptions:            agentOptions,
		AgentSetupURL:           agentSetupURL,
		Gateway:                 gateway,
		UpstreamAuth:            upstreamAuth,
	}

	if catalogReview && approvalError == nil {
		s.connections.Step(ctx, challengeState.connectionAttempt(clientCatalog, endpoint), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultReviewShown, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(challengeState.Subject))
	}
	s.recordConsentPage(ctx, logger, mcpconnectionattempts.FromRequest(r), endpoint, challengeState, gateway, cards, consentProblem)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Consent cannot be embedded, even by the same origin. Do not restrict
	// form-action: consent submissions redirect to clients on other origins,
	// including loopback addresses and custom URI schemes.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	if err := consentTemplate.Execute(w, data); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "render consent template").LogError(ctx, logger)
	}
	t.Continue()
	return nil
}

func (s *Service) serveConsentPost(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) (retErr error) {
	ctx := r.Context()

	if err := parseConsentForm(w, r); err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to parse form").LogError(ctx, s.logger)
	}

	logger := endpoint.LogWith(s.logger)

	stateID := r.PostForm.Get("state")
	// evictInventory is the cleanup a redirect host refusal runs when the
	// request has not evicted the consent tool inventory yet.
	evictInventory := func() { s.evictConsentToolInventory(ctx, stateID) }
	if stateID == "" {
		return fmt.Errorf("validate consent request: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, logger), oauthui.ReasonInvalidLink))
	}

	// Preflight on a plain Get: everything that can fail for retryable
	// reasons (validation, inventory snapshot, client lookup, selection
	// parsing) runs BEFORE the challenge is consumed, so a transient failure
	// leaves the page usable. The consuming GetAndDelete below re-validates
	// against the consumed value, which stays the single-use authority.
	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			if switched := s.switchedConsentError(ctx, logger, endpoint, stateID); switched != nil {
				return switched
			}
		}
		return consentChallengeCacheError(ctx, logger, err)
	}
	if challengeState.FirstParty {
		defer func() { retErr = s.firstPartyBrowserError(retErr, challengeState.connectionPopup()) }()
	}
	if err := validateChallengeBrowser(r, challengeState, false); err != nil {
		return s.consentBrowserError(r, endpoint, challengeState, err)
	}
	logger = logger.With(attr.SlogOAuthFlowID(challengeState.FlowID))
	issuerID := endpoint.UserSessionIssuerID.String()
	mcpSlug := endpoint.Slug
	flow := mcpmetrics.OAuthFlow{IssuerID: issuerID, MCPSlug: mcpSlug, RegistrationKind: challengeState.registrationKind()}

	// The guards below (state-confusion ref check, CSRF, and the unknown-action
	// default) are deliberately NOT counted as flow failures: they are
	// attacker-controllable, so emitting `failed` here would let crafted
	// requests pollute a config's health signal. A legitimate user never
	// trips them; the rare case lands in the started-without-terminal gap.
	if err := s.validateConsentChallenge(ctx, endpoint, &challengeState, r.PostForm.Get("csrf_token")); err != nil {
		return err.LogError(ctx, logger)
	}

	// Explicit action required: fail closed on missing / unknown values so
	// a malformed form post can't trigger the approval path. Checked before
	// any flow-outcome metric is recorded, so a crafted action stays in the
	// attacker-controllable bucket the guards above describe rather than
	// counting against a config's health signal.
	action := r.PostForm.Get("action")
	if action != "approve" && action != "approve_agent" && action != "deny" && action != "reuse" {
		return oops.E(oops.CodeBadRequest, nil, `action must be "approve", "approve_agent", "reuse", or "deny"`).LogError(ctx, logger)
	}

	// One snapshot covers admission and consent lookups; attempt labelling reads the store per call.
	clientCatalog := s.aiCatalog.SnapshotFor(ctx)
	// Until the state is consumed the page stays usable, so a refusal does not end the attempt.
	attempt := challengeState.connectionAttempt(clientCatalog, endpoint)
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, challengeState.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.Subject(challengeState.Subject), mcpconnectionattempts.FromRequest(r))
	t.Attach(attempt)
	defer t.Finish(ctx)

	// A challenge can outlive the issuer policy that allowed its callback.
	// Unlike an invalid form, this is a terminal refusal. Only the POST that
	// consumes the challenge can count the failed flow.
	if challengeRedirectHostDenied(endpoint, challengeState) {
		if err := endpoint.ValidateLiveChallenge(ctx, s.db, challengeState.Endpoint); err != nil {
			t.Continue()
			if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
				s.metrics.RecordOAuthAuthorityUnavailable(ctx, issuerID, mcpSlug, mcpmetrics.OAuthFlowStageConsent)
			}
			return oauthAuthorityError(err).LogError(ctx, logger)
		}
		consumed, err := s.consumeChallenge(ctx, stateID, attempt)
		if err != nil {
			if errors.Is(err, redisCache.ErrCacheMiss) {
				t.Continue()
				if switched := s.switchedConsentError(ctx, logger, endpoint, stateID); switched != nil {
					return switched
				}
				return consentChallengeCacheError(ctx, logger, redisCache.ErrCacheMiss)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			// Cache errors can include the challenge key.
			return oops.E(oops.CodeUnavailable, nil, "authn challenge state is temporarily unavailable").LogError(ctx, logger)
		}
		t.Consumed()
		if err := s.validateConsentChallenge(ctx, endpoint, &consumed, r.PostForm.Get("csrf_token")); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return err.LogError(ctx, logger)
		}
		if err := validateChallengeBrowser(r, consumed, false); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeSessionChanged)
			return s.consentBrowserError(r, endpoint, consumed, err)
		}
		if action == "deny" && !consumed.CodeReconnect.reviewReady() {
			s.retireDeniedConsentCredentials(ctx, logger, endpoint, consumed)
		}
		return s.refuseConsentRedirectHost(ctx, logger, endpoint, challengeState.registrationKind(), t, evictInventory)
	}

	catalogReview := challengeState.CodeReconnect.reviewReady()
	if catalogReview {
		if action == "deny" {
			// An earlier approval that committed but failed to complete stands.
			approved, readErr := s.reconnectApprovalCommitted(ctx, endpoint, challengeState)
			if readErr != nil {
				// Unknown, so the review and attempt stay open for a later approval to finish.
				logger.ErrorContext(ctx, "read reconnect approval on cancel", attr.SlogError(readErr))
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			} else {
				completed := *challengeState.CodeReconnect
				completed.CatalogComplete = true
				completed.CatalogCanceled = !approved
				if err := s.updateCodeReconnect(ctx, challengeState, completed); err != nil {
					t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
					return err
				}
				if approved {
					s.endAttemptOnce(ctx, logger, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(challengeState.Subject), mcpconnectionattempts.Detail("approved_before_cancel"))
				} else {
					s.endAttemptOnce(ctx, logger, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeReviewCanceled, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(challengeState.Subject))
				}
				t.Continue()
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, err := w.Write([]byte("<!doctype html><title>Connection unchanged</title><p>No tool changes were approved. You can close this tab.</p>"))
			if err != nil {
				return fmt.Errorf("write cancelled review: %w", err)
			}
			return nil
		}
		if action != "approve" || r.PostForm.Get("agent_id") != "" {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("review_action_invalid"))
			return oops.E(oops.CodeBadRequest, nil, "approve or cancel this gateway review")
		}
	}
	reuse := action == "reuse"
	if reuse {
		if !consentReuseEligible(endpoint, challengeState) || !consentBrowserMatches(r, challengeState, time.Now()) {
			t.Continue()
			http.Redirect(w, r, consentFullPageURL(endpoint, challengeState), http.StatusSeeOther)
			return nil
		}
		agents, err := s.eligibleConsentAgents(ctx, challengeState, endpoint)
		if err != nil || len(agents) != 0 {
			t.Continue()
			http.Redirect(w, r, consentFullPageURL(endpoint, challengeState), http.StatusSeeOther)
			return nil
		}
	}

	// The RFC 9207 `iss` both branches below emit, resolved once so the deny
	// and success responses cannot disagree. It hangs off the origin the
	// challenge was minted under, not this request's: the outbound session
	// return leg re-enters consent on the platform origin, so a POST carrying
	// a custom-domain context can still be completing a flow the client
	// recorded under a different origin (or vice versa).
	issuer, err := s.issuerURL(endpoint, challengeState.mintOriginOr(s.BaseURLForRequest(r)))
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build authorization response issuer").LogError(ctx, logger)
	}

	if action == "deny" {
		// Cancel: consume the challenge, then 303 (POST → GET) the MCP client
		// back to its redirect_uri with access_denied per RFC 6749 §4.1.2.1,
		// preserving the original state. The user reached the consent screen
		// and chose "no" — a decline, not an errant config. A lost consume
		// race (double submit) reads as expired state.
		consumed, err := s.consumeChallenge(ctx, stateID, attempt)
		if err != nil {
			if errors.Is(err, redisCache.ErrCacheMiss) {
				t.Continue()
			} else {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			}
			return consentChallengeCacheError(ctx, logger, err)
		}
		t.Consumed()
		if err := s.validateConsentChallenge(ctx, endpoint, &consumed, r.PostForm.Get("csrf_token")); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return err.LogError(ctx, logger)
		}
		if err := validateChallengeBrowser(r, consumed, false); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeSessionChanged)
			return s.consentBrowserError(r, endpoint, consumed, err)
		}
		s.retireDeniedConsentCredentials(ctx, logger, endpoint, consumed)
		// Best-effort cleanup runs before the final policy read so it adds no
		// time between that read and the response.
		s.evictConsentToolInventory(ctx, stateID)
		// Cleanup already ran, so a refusal here has nothing further to undo.
		if err := s.checkConsentRedirectPolicy(ctx, logger, endpoint, consumed, t, usersessions_repo.New(s.db), nil); err != nil {
			return err
		}
		denyURL, err := buildClientRedirect(clientRedirectParams{
			RedirectURI:      consumed.RedirectURI,
			Issuer:           issuer,
			Code:             "",
			State:            consumed.State,
			ErrorCode:        "access_denied",
			ErrorDescription: "user denied consent",
		})
		if err != nil {
			// Recorded as failed, not declined: the user's decline never
			// reached the client, so this flow ended on a fault. Exactly one
			// terminal outcome is counted per started flow either way.
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "build client redirect").LogError(ctx, logger)
		}
		s.metrics.RecordOAuthFlowDeclined(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		logger.InfoContext(ctx, "oauth flow declined at consent", attr.SlogOAuthError("access_denied"))
		t.Refuse(ctx, mcpconnectionattempts.CodeCanceled)
		http.Redirect(w, r, denyURL, http.StatusSeeOther)
		return nil
	}

	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		// Reaching an approved consent POST with no resolved subject is a code
		// invariant break, not a user action — a config/code-class failure.
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		return oops.E(oops.CodeBadRequest, nil, "authn challenge subject is not resolved").LogWarn(ctx, logger)
	}
	if endpoint.MetaMcpServerID.Valid && !challengeState.FirstParty {
		lockedDown, err := s.endpointCustomDomainLockdown(ctx, logger, endpoint)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return err
		}
		if lockedDown {
			t.Refuse(ctx, mcpconnectionattempts.CodeCustomDomainRequired)
			return fmt.Errorf("approve consent: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, nil, "Start authorization from this gateway's custom domain to approve access."), oauthui.ReasonWrongServer))
		}
	}

	if isDirectHostedValidation(endpoint) {
		incomplete, err := s.hostedConsentSetupIncomplete(ctx, endpoint.OrganizationID, endpoint.ProjectID, endpoint.McpServerID.UUID)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "read hosted authentication setup").LogError(ctx, logger)
		}
		if incomplete {
			t.Refuse(ctx, mcpconnectionattempts.CodeUpstreamSignInNotSetUp)
			return fmt.Errorf("approve consent: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, nil, hostedSetupNotice).LogWarn(ctx, logger), oauthui.ReasonSignInSetup))
		}
	}
	if (action == "approve" || action == "approve_agent") && endpoint.MetaMcpServerID.Valid {
		view, _, err := s.gatewayConsent(ctx, endpoint, challengeState, nil, "", nil, "")
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "read gateway authentication setup").LogError(ctx, logger)
		}
		if view.onlyIncompleteHostedMembers() {
			t.Refuse(ctx, mcpconnectionattempts.CodeUpstreamSignInNotSetUp)
			return fmt.Errorf("approve consent: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, nil, hostedSetupNotice).LogWarn(ctx, logger), oauthui.ReasonSignInSetup))
		}
	}
	selectedAgentID := strings.TrimSpace(r.PostForm.Get("agent_id"))
	if (action == "approve_agent") != (selectedAgentID != "") {
		// A distinct action makes mixed-version consent POSTs fail closed: an
		// older server rejects approve_agent instead of silently issuing a human
		// grant while ignoring the newly introduced agent_id field.
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("agent_action_mismatch"))
		return oops.E(oops.CodeBadRequest, nil, "agent approval action and selection do not match").LogError(ctx, logger)
	}
	// One decision with the page's: a person without access approves only for an eligible agent.
	if refusal := s.decideConsentAccess(ctx, logger, endpoint, challengeState, !challengeState.FirstParty || catalogReview).refusal(ctx, logger, t, selectedAgentID == ""); refusal != nil {
		return refusal
	}
	// The credential the grant mints is the selected agent's for an agent
	// approval, so its outbound client picks are judged by the agent's own
	// connections.
	pickState := challengeState
	if selectedAgentID != "" {
		selectedAgent, err := s.authorizeConsentAgent(ctx, challengeState, endpoint, selectedAgentID)
		if err != nil {
			t.Refuse(ctx, accessHappened(err))
			return accessRefusal(err, consentAgentAuthorizationError(err, "selected agent is not eligible").LogWarn(ctx, logger))
		}
		// Keep the challenge retryable while the human connects and attaches
		// required services. Human-owned tokens alone do not authorize an agent.
		subject := urn.NewAgentSubject(selectedAgent.AgentID)
		pickState.Subject = &subject
		agentCtx, err := s.contextForSessionSubject(ctx, endpoint, subject, "", "")
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "resolve selected agent identity").LogWarn(ctx, logger)
		}
		if err := s.remoteChallengeMgr.CheckAccessTokens(agentCtx, consentRefreshAttribution(clientCatalog, r, endpoint, pickState), endpoint.ProjectID, endpoint.OrganizationID, endpoint.UserSessionIssuerID, subject, endpoint.proxiedServerID()); err != nil {
			if errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) {
				s.refuseRemoteSessionUnavailable(ctx, t, err)
				return agentConnectionsOutage(remoteSessionUnavailableError(w, err).LogWarn(ctx, logger), err)
			}
			if errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured) {
				t.Refuse(ctx, mcpconnectionattempts.CodeCredentialMisconfigured)
				return oops.E(oops.CodeFailedPrecondition, err, "%s", remoteSessionMisconfiguredDescription).LogWarn(ctx, logger)
			}
			if !errors.Is(err, remotesessions.ErrNoValidToken) {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return oops.E(oops.CodeUnavailable, err, "check agent connections").LogError(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInvalidRemoteSession)
			return oops.E(oops.CodeConflict, err, "connect and attach the required services before authorizing this agent").LogWarn(ctx, logger)
		}
	}

	// Gateway approval always binds to a complete attempt, including live
	// discovery: only successfully discovered members may be authorized.
	materializeGateway := endpoint.MetaMcpServerID.Valid && (!challengeState.FirstParty || catalogReview) && selectedAgentID == ""
	var boundInventory *consentToolInventory
	if reuse {
		boundInventory, err = s.consentReuseInventory(ctx, endpoint, challengeState, r.PostForm.Get("tool_inventory_id"))
		if err != nil || boundInventory == nil {
			t.Continue()
			http.Redirect(w, r, consentFullPageURL(endpoint, challengeState), http.StatusSeeOther)
			return nil
		}
	}
	if selectedAgentID == "" && !reuse && (r.PostForm.Get("tool_filtering") == "on" || materializeGateway) {
		if !consentToolPickerEligible(endpoint) {
			t.Continue()
			return oops.E(oops.CodeConflict, nil, "tool filtering is not available for this endpoint").LogWarn(ctx, logger)
		}

		attempt, aerr := consentAttemptID(r.PostForm.Get("tool_inventory_id"))
		if aerr != nil {
			t.Continue()
			return oops.E(oops.CodeConflict, aerr, "tool inventory is no longer available; reload the page and try again").LogWarn(ctx, logger)
		}
		inventory, found, gerr := s.getCompletedConsentInventory(ctx, endpoint, stateID, attempt)
		if gerr != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, gerr, "service temporarily unavailable").LogError(ctx, logger)
		}
		if !found {
			t.Continue()
			return oops.E(oops.CodeConflict, nil, "tool inventory is no longer available; reload the page and try again").LogWarn(ctx, logger)
		}
		boundInventory = &inventory
		if materializeGateway && len(inventory.MemberBindings) == 0 {
			t.Refuse(ctx, mcpconnectionattempts.CodeMemberToolsMissing)
			return oops.E(oops.CodeFailedPrecondition, nil, "No servers could be verified. Resolve the server statuses before approving access.")
		}
		if materializeGateway {
			admitted, merr := s.capturedMembersAdmitted(ctx, endpoint, challengeState, inventory)
			if merr != nil {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return oops.E(oops.CodeUnavailable, merr, "service temporarily unavailable").LogError(ctx, logger)
			}
			if !admitted {
				t.Continue()
				return oops.E(oops.CodeConflict, nil, "Your access to this gateway's servers changed. Reload the page and try again.").LogWarn(ctx, logger)
			}
		}
	}

	if selectedAgentID == "" && !reuse && boundInventory == nil && r.PostForm.Get("tool_inventory_id") != "" {
		if attempt, aerr := consentAttemptID(r.PostForm.Get("tool_inventory_id")); aerr == nil {
			if inventory, found, gerr := s.getCompletedConsentInventory(ctx, endpoint, stateID, attempt); gerr == nil && found {
				boundInventory = &inventory
			}
		}
	}

	var toolSelection *toolfilter.SessionSelection
	if selectedAgentID == "" && !reuse {
		toolSelection, err = chosenToolSelection(r.PostForm, boundInventory)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("tool_selection_invalid"))
			return oops.E(oops.CodeBadRequest, err, "invalid tool selection").LogError(ctx, logger)
		}
	}

	catalogMode := toolfilter.CatalogModeLive
	if materializeGateway {
		if toolSelection != nil {
			catalogMode = toolfilter.CatalogModeCached
		}
		if requested := r.PostForm.Get("tool_catalog_mode"); requested != "" {
			catalogMode = toolfilter.CatalogMode(requested)
		}
		if catalogMode != toolfilter.CatalogModeLive && catalogMode != toolfilter.CatalogModeCached {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("catalog_mode_invalid"))
			return oops.E(oops.CodeBadRequest, nil, "invalid tool catalog mode").LogWarn(ctx, logger)
		}
		if toolSelection != nil && len(toolSelection.LiveAnnotations()) > 0 {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("live_annotations_on_selection"))
			return oops.E(oops.CodeBadRequest, nil, "Specific tools must use the tools captured at consent").LogWarn(ctx, logger)
		}
		if toolSelection != nil && catalogMode != toolfilter.CatalogModeCached {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("selection_needs_cached_catalog"))
			return oops.E(oops.CodeBadRequest, nil, "Specific tools requires a cached catalog").LogWarn(ctx, logger)
		}
	}
	if catalogReview {
		return s.approveCodeReconnect(w, r, t, endpoint, challengeState, boundInventory, toolSelection, catalogMode)
	}
	toolPolicy, err := s.consentGatewayPolicy(ctx, endpoint, challengeState, selectedAgentID, r.PostForm.Get("discovery_mode"))
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return err
	}

	// Resolve the user_session_clients row id for the consent FK.
	clientRow, err := s.resolveUserSessionClient(ctx, logger, endpoint, clientCatalog, challengeState.ClientID, lookupClientOnly)
	if err != nil {
		// Client revoked mid-flow (config change) or DB error — either way the
		// approved flow can't complete.
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeUnknownClientID)
			return oops.E(oops.CodeBadRequest, err, "MCP sign-in client revoked").LogWarn(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in client").LogError(ctx, logger)
	}

	// Capture private live authority while the challenge remains retryable. A
	// transient ingress lookup failure must not consume state or persist consent.
	authorityStarted := time.Now()
	grantEndpoint, err := endpoint.EndpointRef(ctx, s.db, challengeState.mintOriginOr(s.BaseURLForRequest(r)))
	if err != nil {
		s.recordPrivateOAuthAuthority(ctx, challengeState.Endpoint.Authority, authorityStarted, err)
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, issuerID, mcpSlug, mcpmetrics.OAuthFlowStageConsent)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "capture authorization-code endpoint authority").LogError(ctx, logger)
		}
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
		return oops.E(oops.CodeBadRequest, err, "private OAuth authority is no longer valid").LogWarn(ctx, logger)
	}
	s.recordPrivateOAuthAuthority(ctx, challengeState.Endpoint.Authority, authorityStarted, nil)

	duration := desiredSessionDurationHours(r.PostForm.Get("session_duration_hours"))
	var approval *consentApprovalTransaction
	// Both authorization routes share client and resource identities. Every
	// explicit human approval must supersede older evidence, including when
	// the per-endpoint route cannot save a reusable replacement.
	if selectedAgentID == "" && !challengeState.FirstParty && challengeState.Subject.Kind == urn.SessionSubjectKindUser {
		evidence := boundInventory
		if !consentReuseEligible(endpoint, challengeState) {
			evidence = nil
		}
		approval, err = s.beginConsentApproval(ctx, endpoint, challengeState, clientRow.ID, evidence, toolSelection, duration, reuse)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "prepare consent approval").LogError(ctx, logger)
		}
		if approval == nil {
			t.Continue()
			http.Redirect(w, r, consentFullPageURL(endpoint, challengeState), http.StatusSeeOther)
			return nil
		}
		defer o11y.NoLogDefer(func() error { return approval.tx.Rollback(ctx) })
		toolSelection, duration = approval.selection, approval.duration
	}

	// Revalidate the picked typed option before consuming the challenge.
	cards, err := s.buildRemoteSessionCards(ctx, endpoint, pickState, false, nil)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "build Authorization Server session cards").LogError(ctx, logger)
	}
	upstreamPicks := inventoryUpstreamPicks(boundInventory)
	if upstreamPicks == nil {
		upstreamPicks = make(map[uuid.UUID]uuid.UUID)
	}
	postedAuthClient := r.PostForm.Get("auth_client")
	if reuse && boundInventory != nil && boundInventory.DirectAuthClient != nil && *boundInventory.DirectAuthClient != uuid.Nil {
		postedAuthClient = boundInventory.DirectAuthClient.String()
	}
	authClientPicks, err := s.consentDirectAuthClientPick(ctx, endpoint, pickState, postedAuthClient, upstreamPicks, cards)
	if err != nil {
		if errors.Is(err, errConsentNoUsableConnection) {
			t.Continue()
			// Keeps the challenge, so the person can connect and approve.
			logger.InfoContext(ctx, "consent approval refused", attr.SlogError(err))
			http.Redirect(w, r, consentFullPageURL(endpoint, challengeState), http.StatusSeeOther)
			return nil
		}
		if errors.Is(err, errConsentConfigurationChanged) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
			return oops.E(oops.CodeFailedPrecondition, err, "The credential you chose can no longer be used. Reload this page to choose again.").LogWarn(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "read credential choice").LogError(ctx, logger)
	}

	if err := s.validateDirectConsentInventory(ctx, endpoint, boundInventory, authClientPicks); err != nil {
		if errors.Is(err, errConsentConfigurationChanged) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
			return oops.E(oops.CodeFailedPrecondition, err, "The credential changed; reload the tool preview before approving.").LogWarn(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "validate consent inventory credential").LogError(ctx, logger)
	}

	if materializeGateway {
		reference, err := s.approveInitialConnectionCatalog(ctx, endpoint, challengeState, boundInventory, toolSelection, catalogMode, r.PostForm.Get("tool_filtering") != "on", duration, time.Now())
		if err != nil {
			if errors.Is(err, errConnectionCatalogTooLarge) {
				t.Refuse(ctx, mcpconnectionattempts.CodeCatalogTooLarge)
				return oops.E(oops.CodeInvalid, err, "Selected tool definitions are too large to approve. Choose fewer tools or contact an administrator.").LogWarn(ctx, logger)
			}
			if errors.Is(err, errConsentConfigurationChanged) {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
				return oops.E(oops.CodeFailedPrecondition, err, "Server configuration changed. Reload consent to review access.").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "could not save the approved tool catalog; retry consent").LogError(ctx, logger)
		}
		// consentGatewayPolicy records a mode for every connection that
		// materializes a gateway catalog, and the selection rides inside it.
		if toolPolicy == nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, nil, "gateway approval carries no connection options").LogError(ctx, logger)
		}
		toolPolicy.Selection = toolSelection
		toolPolicy.Catalog = reference
		if _, err := json.Marshal(toolPolicy); err != nil {
			return oops.E(oops.CodeInvalid, err, "invalid gateway approval; reload consent").LogWarn(ctx, logger)
		}
	}

	// Atomic GETDEL: a consent approval consumes the authn-challenge state
	// single-use. Parallel POSTs (e.g. user double-submits) lose the race
	// and get "not found or expired", so only one grant is ever minted per
	// authorization request. The consumed value is the authority — re-run
	// the guards against it in case the preflighted copy went stale.
	challengeState, err = s.consumeChallenge(ctx, stateID, attempt)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			// Lost the race to a double submit: the winner records the attempt.
			t.Continue()
			if switched := s.switchedConsentError(ctx, logger, endpoint, stateID); switched != nil {
				return switched
			}
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		}
		return consentChallengeCacheError(ctx, logger, err)
	}
	t.Consumed()
	if err := s.validateConsentChallenge(ctx, endpoint, &challengeState, r.PostForm.Get("csrf_token")); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return err.LogError(ctx, logger)
	}
	if err := validateChallengeBrowser(r, challengeState, false); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeSessionChanged)
		return s.consentBrowserError(r, endpoint, challengeState, err)
	}
	if challengeRedirectHostDenied(endpoint, challengeState) {
		return s.refuseConsentRedirectHost(ctx, logger, endpoint, challengeState.registrationKind(), t, evictInventory)
	}
	subject := *challengeState.Subject

	var agentAuthorization *AgentAuthorizationResult
	policyEndpoint := endpoint
	if selectedAgentID != "" {
		finalEndpoint, ferr := s.loadResolvedMcpEndpointByRef(ctx, challengeState.Endpoint)
		if ferr != nil {
			if removed, ok := errors.AsType[*oops.ShareableError](ferr); ok && removed.Code == oops.CodeNotFound {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
			} else {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			}
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
			return oops.E(oops.CodeForbidden, ferr, "selected agent is not eligible").LogWarn(ctx, logger)
		}
		if challengeRedirectHostDenied(finalEndpoint, challengeState) {
			return s.refuseConsentRedirectHost(ctx, logger, finalEndpoint, challengeState.registrationKind(), t, evictInventory)
		}
		agentAuthorization, ferr = s.authorizeConsentAgent(ctx, challengeState, finalEndpoint, selectedAgentID)
		if ferr != nil {
			t.Refuse(ctx, accessHappened(ferr))
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
			return accessRefusal(ferr, consumedConsentAgentAuthorizationError(ferr).LogWarn(ctx, logger))
		}
		policyEndpoint = finalEndpoint
	}

	if !challengeState.FirstParty {
		// Approval and agent eligibility do substantial work after resolving
		// the endpoint. Read the issuer again before recording consent; the
		// read is repeated after the grant is stored.
		queries := usersessions_repo.New(s.db)
		if approval != nil {
			queries = usersessions_repo.New(approval.tx)
		}
		if err := s.checkConsentRedirectPolicy(ctx, logger, policyEndpoint, challengeState, t, queries, evictInventory); err != nil {
			return err
		}
	}

	// Persist the consent record. The unique index on
	// (principal_urn, user_session_client_id, remote_set_hash) makes this
	// idempotent on re-consent for the same set; we treat the duplicate-key
	// error as a no-op (consent already on file).
	if agentAuthorization == nil && approval == nil {
		if _, err := usersessions_repo.New(s.db).CreateUserSessionConsent(ctx, usersessions_repo.CreateUserSessionConsentParams{
			SubjectUrn:          subject,
			UserSessionClientID: clientRow.ID,
			RemoteSetHash:       remoteSetHashEmpty,
		}); err != nil && !isUniqueViolation(err) {
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
			if errors.Is(err, pgx.ErrNoRows) {
				t.Refuse(ctx, mcpconnectionattempts.CodeUnknownClientID)
				return oops.E(oops.CodeNotFound, err, "oauth client not found").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "record consent").LogError(ctx, logger)
		}
	}

	code, err := generateOpaqueToken()
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "generate authorization code").LogError(ctx, logger)
	}
	if agentAuthorization != nil {
		code = agentAuthorizationCodePrefix + code
	} else if toolPolicy != nil && toolPolicy.Catalog != nil {
		code = catalogAuthorizationCodePrefix + code
	} else if toolPolicy != nil {
		code = gatewayAuthorizationCodePrefix + code
	}

	// The POST may arrive through a global continuation surface. Preserve the
	// original mint-time authority after the preflight above proves it is live.
	grantEndpoint.Authority = challengeState.Endpoint.Authority
	grant := UserSessionGrant{
		Code:                        code,
		FlowID:                      challengeState.FlowID,
		Attempt:                     attempt,
		UserSessionIssuerID:         endpoint.UserSessionIssuerID,
		UserSessionClientID:         clientRow.ID,
		ClientID:                    challengeState.ClientID,
		RedirectURI:                 challengeState.RedirectURI,
		CodeChallenge:               challengeState.CodeChallenge,
		CodeChallengeMethod:         challengeState.CodeChallengeMethod,
		Subject:                     subject,
		Endpoint:                    &grantEndpoint,
		AgentAuthorization:          agentAuthorization,
		DesiredSessionDurationHours: duration,
		ToolSelection:               legacyToolSelection(toolSelection, toolPolicy),
		SignInID:                    nil,
		GatewayPolicy:               toolPolicy,
		UpstreamClientPicks:         upstreamPicks,
		AuthClientPicks:             authClientPicks,
		CreatedAt:                   time.Now(),
	}
	// Only a human subject's own session is linked to its sign-in.
	if agentAuthorization == nil && subject.Kind == urn.SessionSubjectKindUser && subject.ID == challengeState.AuthorizerUserID {
		grant.SignInID = challengeState.SignInID
	}
	if err := s.userSessionGrantCache.Store(ctx, grant); err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "store MCP session grant").LogError(ctx, logger)
	}

	// Best-effort cleanup runs before the final policy read so it adds no
	// time between that read and the response.
	s.evictConsentToolInventory(ctx, stateID)
	if !challengeState.FirstParty {
		// Approval, agent eligibility and the grant store all take time after
		// the endpoint resolved. Read the issuer again, after all of it, before
		// committing approval or sending the code. A refusal removes the stored
		// grant and leaves any pending approval to roll back.
		queries := usersessions_repo.New(s.db)
		if approval != nil {
			queries = usersessions_repo.New(approval.tx)
		}
		// Inventory cleanup already ran above. A refusal deletes the stored
		// grant first, before recording anything.
		dropGrant := func() { s.discardStoredGrant(ctx, logger, grant.CacheKey()) }
		if err := s.checkConsentRedirectPolicy(ctx, logger, policyEndpoint, challengeState, t, queries, dropGrant); err != nil {
			return err
		}
	}

	if approval != nil {
		if err := approval.tx.Commit(ctx); err != nil {
			s.discardStoredGrant(ctx, logger, grant.CacheKey())
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "commit consent approval").LogError(ctx, logger)
		}
	}

	clientRedirect, err := buildClientRedirect(clientRedirectParams{
		RedirectURI:      challengeState.RedirectURI,
		Issuer:           issuer,
		Code:             code,
		State:            challengeState.State,
		ErrorCode:        "",
		ErrorDescription: "",
	})
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build client redirect").LogError(ctx, logger)
	}
	s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultAccepted, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(&subject), mcpconnectionattempts.UserSessionClient(clientRow.ID))
	t.Continue()
	// 303 See Other (POST → GET): the consent submit is a POST; we want
	// the user agent to GET the redirect target with NO body re-submission.
	http.Redirect(w, r, clientRedirect, http.StatusSeeOther)
	return nil
}

// validateConsentChallenge runs the consent POST's state guards: endpoint
// ref, CSRF (constant time), the first-party rejection, and subject
// resolution. Shared by the preflight Get and the post-consume revalidation
// so both read the same rules.
func (s *Service) validateConsentChallenge(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState *AuthnChallengeState, csrfToken string) *oops.ShareableError {
	if err := endpoint.ValidateChallenge(ctx, challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageConsent)
		}
		return oauthAuthorityError(err)
	}
	if challengeState.CSRFToken == "" || subtle.ConstantTimeCompare([]byte(csrfToken), []byte(challengeState.CSRFToken)) != 1 {
		return oops.E(oops.CodeBadRequest, nil, "invalid consent csrf token")
	}
	if challengeState.FirstParty && !challengeState.CodeReconnect.reviewReady() {
		return oops.E(oops.CodeBadRequest, nil, "first-party connect challenges have no approval step")
	}
	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		return oops.E(oops.CodeBadRequest, nil, "authn challenge subject is not resolved")
	}
	// A challenge minted before the capture-host rule shipped still carries its
	// callback. Refused here so neither approval nor a grant is recorded for it.
	// Callback-free first-party challenges have no redirect URI and pass.
	if oauthwire.IsCaptureRedirectURI(challengeState.RedirectURI) {
		return oops.E(oops.CodeBadRequest, nil, "redirect_uri is not permitted")
	}
	return nil
}

func challengeRedirectHostDenied(endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState) bool {
	return !challengeState.FirstParty && !oauthwire.RedirectHostAllowed(endpoint.allowedRedirectHosts, challengeState.RedirectURI)
}

// checkConsentRedirectPolicy reads the issuer's live redirect policy. On a
// refusal, cleanup runs first, before anything else is recorded, so the work
// a refusal must undo is not delayed behind diagnostics.
func (s *Service) checkConsentRedirectPolicy(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, t *mcpconnectionattempts.Tracker, q *usersessions_repo.Queries, cleanup func()) error {
	allowed, err := currentChallengeRedirectAllowed(ctx, q, endpoint, state)
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		s.metrics.RecordOAuthFlowFailed(ctx, mcpmetrics.OAuthFlow{IssuerID: endpoint.UserSessionIssuerID.String(), MCPSlug: endpoint.Slug, RegistrationKind: state.registrationKind()}, mcpmetrics.OAuthFlowStageConsent)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "read issuer redirect policy").LogError(ctx, logger)
	}
	if !allowed {
		return s.refuseConsentRedirectHost(ctx, logger, endpoint, state.registrationKind(), t, cleanup)
	}
	return nil
}

// grantDiscardTimeout bounds deleting a stored grant that will not be sent.
const grantDiscardTimeout = 5 * time.Second

// discardStoredGrant deletes a stored grant whose code will not be sent. It
// runs even when the request was canceled, since a canceled policy read is
// one reason to refuse, and the grant would otherwise stay cached until it
// expires. The diagnostic omits the key and the cache error, which embeds it.
func (s *Service) discardStoredGrant(ctx context.Context, logger *slog.Logger, key string) {
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grantDiscardTimeout)
	defer cancel()
	if _, err := s.userSessionGrantCache.GetAndDelete(deleteCtx, key); err != nil && !errors.Is(err, redisCache.ErrCacheMiss) {
		logger.WarnContext(deleteCtx, "discard refused user session grant failed")
	}
}

// refuseConsentRedirectHost ends a consent whose callback host the issuer no
// longer allows. kind is the registration kind of the flow's client. cleanup
// undoes what the request has done so far; a caller that already evicted the
// consent inventory does not pass that again.
func (s *Service) refuseConsentRedirectHost(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, kind mcpmetrics.RegistrationKind, t *mcpconnectionattempts.Tracker, cleanup func()) error {
	if cleanup != nil {
		cleanup()
	}
	s.metrics.RecordOAuthFlowFailed(ctx, mcpmetrics.OAuthFlow{IssuerID: endpoint.UserSessionIssuerID.String(), MCPSlug: endpoint.Slug, RegistrationKind: kind}, mcpmetrics.OAuthFlowStageConsent)
	t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
	return oops.E(oops.CodeBadRequest, nil, oauthwire.RedirectHostDeniedDescription).LogWarn(ctx, logger)
}

// resolveSubjectDisplay picks the friendliest label for the consent page's
// "Signing in as" row. User-kind subjects look up the gram user and prefer
// email then display_name; any miss (anonymous subject, deleted user, lookup
// error) falls back to the URN string so the UI still renders.
func resolveSubjectDisplay(ctx context.Context, db users_repo.DBTX, subject urn.SessionSubject) string {
	fallback := subject.String()
	if subject.Kind != urn.SessionSubjectKindUser {
		return fallback
	}
	user, err := users_repo.New(db).GetUser(ctx, subject.ID)
	if err != nil {
		return fallback
	}
	if user.Email != "" {
		return user.Email
	}
	if user.DisplayName != "" {
		return user.DisplayName
	}
	return fallback
}

// clientRedirectParams is the field set of one client-facing authorization
// response.
type clientRedirectParams struct {
	// Code is the authorization code on a success response, empty on an error.
	Code string

	// ErrorCode carries an RFC 6749 §4.1.2.1 error code. Empty on a success
	// response.
	ErrorCode string

	// ErrorDescription carries an RFC 6749 §4.1.2.1 error description. Empty on
	// a success response.
	ErrorDescription string

	// Issuer is the RFC 9207 `iss` parameter — the endpoint's root URL, byte
	// identical to the `issuer` advertised by the AS metadata document. Required
	// on every authorization response, success and error alike (RFC 9207 §2).
	// Clients compare it without any normalization (no case folding, default-port
	// elision, trailing-slash or percent-encoding fixups), so it must be derived
	// the same way ServeGetAuthorizationServer derives the advertised value.
	Issuer string

	// RedirectURI is the client's redirect_uri. Callers must only reach this
	// helper with a URI already validated against the registered set on the
	// client row; passing an untrusted URI turns the AS into an open redirector.
	RedirectURI string

	// State echoes the client's original `state` when it sent one.
	State string
}

// responseOwnedParams are the query parameters an authorization response
// defines. A registered redirect_uri may carry a query string of the client's
// own, which is preserved per RFC 6749 §3.1.2, but any of these it contains is
// cleared before the response is written: a client that reads `code` before
// `error` would otherwise see a redirect_uri-supplied `code=…` on a decline as
// a grant, and a redirect_uri-supplied `iss` could be chosen to pass the RFC
// 9207 §2.4 comparison the response is meant to fail. `state` is deliberately
// exempt: it is client-owned round-trip data with no spoofing value, and a
// registered redirect_uri that embeds one relies on receiving it back on every
// response. When the client sent a request `state`, the response value
// overwrites any embedded one below.
var responseOwnedParams = []string{"iss", "code", "error", "error_description"}

// buildClientRedirect produces the URL to redirect the MCP client to,
// preserving any prior query string on RedirectURI and adding `iss` plus
// `code` (success) or `error` / `error_description` (failure) and the
// original `state`.
func buildClientRedirect(p clientRedirectParams) (string, error) {
	// The issuer has to be the absolute URL the metadata document advertises.
	// A relative or empty value is one a client validating per RFC 9207 §2.4
	// discards without surfacing anything to the user, so it fails here where
	// it is still visible. url.JoinPath returns no error for an empty base, so
	// a missing origin arrives as a relative path rather than as a failure.
	if !urls.IsAbsoluteHTTP(p.Issuer) {
		return "", fmt.Errorf("authorization response issuer is not an absolute http(s) url: %q", p.Issuer)
	}
	u, err := url.Parse(p.RedirectURI)
	if err != nil {
		// Should never happen — redirect_uri was validated at HandleAuthorize
		// time. An unparseable URI has nowhere to carry the response
		// parameters, so this is terminal for the flow.
		return "", fmt.Errorf("parse client redirect_uri: %w", err)
	}
	q := u.Query()
	for _, param := range responseOwnedParams {
		q.Del(param)
	}
	q.Set("iss", p.Issuer)
	if p.Code != "" {
		q.Set("code", p.Code)
	}
	if p.ErrorCode != "" {
		q.Set("error", p.ErrorCode)
		if p.ErrorDescription != "" {
			q.Set("error_description", p.ErrorDescription)
		}
	}
	if p.State != "" {
		q.Set("state", p.State)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// isUniqueViolation reports whether err is a Postgres unique-constraint
// violation. Used to detect duplicate consent inserts (idempotent re-consent).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}

// agentConnectionsOutage presents an agent's connection outage on the sign-in error page; an address cause adds its problem to Technical details only.
func agentConnectionsOutage(outage *oops.ShareableError, err error) error {
	if address := remotesessions.OutageAddress(err); address != guardian.AddressFine {
		return fmt.Errorf("check agent connections: %w", oops.WithBrowserAdminDetail(oops.WithBrowserReason(outage, remotesessions.SignInAddressReason(address)), remotesessions.SignInAddressDetail(address)))
	}
	if remotesessions.OutageKindOf(err) != remotesessions.RefreshOutageNone {
		return fmt.Errorf("check agent connections: %w", oops.WithBrowserProvider(oops.WithBrowserReason(outage, oauthui.ReasonProviderUnavailable), remotesessions.OutageProviderHost(err)))
	}
	return outage
}

// connectionDown reports a connected card whose credential can't be renewed right now: an outage, or an address an admin must fix.
func (c remoteSessionCard) connectionDown() bool {
	return c.Unavailable || c.SignInAddress
}

// CountsConnected reports a card the page's connected count includes: linked and usable, or chained with a working exchange.
func (c remoteSessionCard) CountsConnected() bool {
	return (c.Connected && !c.connectionDown()) || c.ChainCheck == chainCheckConnected
}

// ShowsConnected reports a card whose status line says the service is connected; the tools island reads that line.
func (c remoteSessionCard) ShowsConnected() bool {
	return c.Connected && !c.connectionDown() && !c.Rejected && !c.Inactive
}

// SignInAddressStatus is the card's status line when its sign-in setup stops it; the reason stays on the connection row.
func (c remoteSessionCard) SignInAddressStatus() string {
	return c.signInAddressFailure.CardStatus(guardian.ThisSignInAddress)
}

// OffersConnect reports whether the card shows its connect or Reconnect button.
func (c remoteSessionCard) OffersConnect() bool {
	return !c.Connected || (c.Unavailable && !c.UnavailableTunnel) || c.IdentityReconnect || c.AttachmentReconnect || c.Rejected || c.Inactive
}

// needsAction reports a card with a reconnect or verification still open.
func (c remoteSessionCard) needsAction() bool {
	return c.connectionDown() || c.ValidationNotice != "" || c.IdentityReconnect || c.AttachmentReconnect || c.Rejected || c.Inactive || c.Pending || (c.CanValidate && !c.Verified)
}

// expiredConnectionOutage reads recorded state, never the provider: a page load must not spend a refresh token.
func (s *Service) expiredConnectionOutage(ctx context.Context, subject urn.SessionSubject, clientID uuid.UUID) (unavailable, tunnel, unknown bool) {
	kind, tunnelID, known := s.remoteChallengeMgr.ConnectionOutage(ctx, subject, clientID)
	switch {
	case !known:
		// Can't tell, and a green card could auto-close the tab a reconnect link opened.
		return true, tunnelID.Valid, true
	case kind == remotesessions.RefreshOutageTunnel:
		return true, true, false
	case tunnelID.Valid && s.tunnelKnownDown(ctx, tunnelID.UUID):
		return true, true, false
	}
	return kind == remotesessions.RefreshOutageProvider, false, false
}

// tunnelKnownDown reports a route table that answered with no route; a table that can't answer says nothing.
func (s *Service) tunnelKnownDown(ctx context.Context, tunnelID uuid.UUID) bool {
	if s.tunnelManager == nil || s.tunnelManager.routes == nil {
		return false
	}
	candidates, err := s.tunnelManager.routes.Candidates(ctx, tunnelID.String())
	return err == nil && len(candidates) == 0
}

// shouldAutoCloseFirstParty reports whether a first-party connect tab is fully
// terminal and safe to auto-close: every bound remote_session_client is
// connected and each probe-capable connection is verified. The runtime gate
// (remotesessions.ResolveAccessTokens) fails the
// request unless all bound clients have a usable token, so closing after only
// the first of several providers is linked would strand the user mid-flow. A
// challenge with no cards is never auto-closed — there is nothing to complete.
func shouldAutoCloseFirstParty(firstParty bool, cards []remoteSessionCard) bool {
	if !firstParty || len(cards) == 0 {
		return false
	}
	for _, c := range cards {
		// Keep actionable reconnect and verification states visible instead of
		// closing the tab before the person can act on them.
		if !c.Connected || c.needsAction() {
			return false
		}
	}
	return true
}

// consentDurationPresets are the session-length choices offered on the
// consent page, largest first. The issuer's maximum is inserted when not
// already present, and anything above the maximum is dropped.
var consentDurationPresets = []struct {
	Hours int
	Label string
}{
	{Hours: 90 * 24, Label: "90 days"},
	{Hours: 60 * 24, Label: "60 days"},
	{Hours: 30 * 24, Label: "30 days"},
	{Hours: 14 * 24, Label: "2 weeks"},
	{Hours: 7 * 24, Label: "1 week"},
	{Hours: 3 * 24, Label: "3 days"},
	{Hours: 24, Label: "1 day"},
	{Hours: 12, Label: "12 hours"},
	{Hours: 1, Label: "1 hour"},
}

// formatDurationHours renders a whole-hour count the way the presets do.
func formatDurationHours(hours int) string {
	switch {
	case hours%(7*24) == 0:
		if hours == 7*24 {
			return "1 week"
		}
		return fmt.Sprintf("%d weeks", hours/(7*24))
	case hours%24 == 0:
		if hours == 24 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", hours/24)
	case hours == 1:
		return "1 hour"
	default:
		return fmt.Sprintf("%d hours", hours)
	}
}

// buildSessionDurationOptions produces the session-length <select> options:
// presets at or below the issuer's maximum, with the maximum itself
// guaranteed present and preselected.
func buildSessionDurationOptions(issuer usersessions_repo.UserSessionIssuer) []sessionDurationOption {
	maxLifetime, ok := conv.PGIntervalToDuration(issuer.SessionDuration)
	if !ok || maxLifetime <= 0 {
		return nil
	}
	maxHours := int(maxLifetime / time.Hour)
	if maxHours < 1 {
		return nil
	}

	options := make([]sessionDurationOption, 0, len(consentDurationPresets)+1)
	seen := map[int]bool{}
	add := func(hours int, label string) {
		if hours < 1 || hours > maxHours || seen[hours] {
			return
		}
		seen[hours] = true
		options = append(options, sessionDurationOption{
			Hours:      hours,
			Label:      label,
			ShortLabel: formatDurationHours(hours),
			Selected:   hours == maxHours,
		})
	}
	add(maxHours, formatDurationHours(maxHours)+" (maximum)")
	for _, preset := range consentDurationPresets {
		add(preset.Hours, preset.Label)
	}
	return options
}

// desiredSessionDurationHours parses the approve form's session length.
// Token minting applies the issuer's authoritative maximum.
func desiredSessionDurationHours(raw string) int {
	hours, err := strconv.Atoi(raw)
	if err != nil || hours < 1 {
		return 0
	}
	return hours
}

// tokenLine is the card's "Token active" line: the introspection answer while
// its deadline (else the stored access expiry) is still ahead. An answer about
// a token that has since expired says nothing about the current one.
func tokenLine(renderedAt time.Time, token *remotesessions.IntrospectedToken, accessExpiresAt *time.Time) (active bool, expiresAt, expiresIn string) {
	if token == nil || !token.Active {
		return false, "", ""
	}
	deadline := token.ExpiresAt
	if deadline.IsZero() && accessExpiresAt != nil {
		deadline = *accessExpiresAt
	}
	if deadline.IsZero() {
		return true, "", ""
	}
	if !deadline.After(renderedAt) {
		return false, "", ""
	}
	return true, deadline.UTC().Format(time.RFC3339), formatTimeRemaining(renderedAt, deadline)
}

// issuerCardBranding resolves the branding a consent card renders for its
// identity provider: a trimmed non-empty name wins, otherwise the identifier
// the page always rendered (the slug). Callers run WithCatalogBranding first,
// so the name and logo may be the platform catalog's; the dashboard's
// formatRemoteSessionIssuerDisplay has no such fallback.
// The resource's own name outranks both, but only when the client recorded
// it for a resource this endpoint fronts (ownResource): a client shared with
// another endpoint must not lend that endpoint's name to this one.
// The logo URL points at the public assets.serveImage endpoint on the
// platform origin, the same construction mcpmetadata uses for MCP server
// logos, and is empty when the issuer has no logo.
func issuerCardBranding(c remotesessions.Client, ownResource bool, serverURL *url.URL) (display, logoURL string) {
	display = c.IssuerSlug
	if name := strings.TrimSpace(conv.PtrValOr(c.IssuerName, "")); name != "" {
		display = name
	}
	if ownResource && c.ResourceName != "" {
		display = c.ResourceName
	}
	if c.IssuerLogoAssetID.Valid {
		u := *serverURL
		u.Path = "/rpc/assets.serveImage"
		q := u.Query()
		q.Set("id", c.IssuerLogoAssetID.UUID.String())
		u.RawQuery = q.Encode()
		logoURL = u.String()
	}
	return display, logoURL
}

// cardLinks picks the documentation, policy, and terms links a card shows:
// the resource's own (RFC 9728) when the client carries any for a resource
// this endpoint fronts (ownResource), else the authorization server's (RFC 8414).
func cardLinks(c remotesessions.Client, ownResource bool) (documentation, policy, tos string) {
	if ownResource && (c.ResourceDocumentationURL != "" || c.ResourcePolicyURL != "" || c.ResourceTosURL != "") {
		return c.ResourceDocumentationURL, c.ResourcePolicyURL, c.ResourceTosURL
	}
	return c.IssuerDocumentationURL, c.IssuerPolicyURL, c.IssuerTosURL
}

// resourceDisplayOwner decides whether a client recorded its RFC 9728
// display members for a resource this endpoint routes the client's grant
// to: the single proxied server's upstream, or a meta member associated with
// the client. A client that recorded none owns none.
// Meta member rows load once, on first use, and serve every card.
type resourceDisplayOwner struct {
	endpoint *ResolvedMcpEndpoint
	load     func(ctx context.Context) ([]metamcprepo.ListMetaMCPProxiedMemberResourcesRow, error)
	loaded   bool
	// upstreams is each client's associated member resources, keyed by
	// remote_session_client_id.
	upstreams map[uuid.UUID][]metamcprepo.ListMetaMCPProxiedMemberResourcesRow
}

func (s *Service) newResourceDisplayOwner(endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState) *resourceDisplayOwner {
	return &resourceDisplayOwner{
		endpoint: endpoint,
		load: func(ctx context.Context) ([]metamcprepo.ListMetaMCPProxiedMemberResourcesRow, error) {
			if endpoint.IsOrganizationGateway() {
				rows, err := metamcprepo.New(s.db).ListOrganizationProxiedMCPServerResources(ctx, metamcprepo.ListOrganizationProxiedMCPServerResourcesParams{TypedOffers: true, OrganizationID: endpoint.OrganizationID})
				if err != nil {
					return nil, fmt.Errorf("list organization proxied MCP server resources: %w", err)
				}
				// Only servers the subject reaches lend a card their resource;
				// another server's would say it exists.
				members, err := s.consentSubjectMembers(ctx, endpoint, challengeState)
				if err != nil {
					return nil, err
				}
				admitted := make(map[uuid.UUID]bool, len(members))
				for _, member := range members {
					admitted[member.serverID] = true
				}
				converted := make([]metamcprepo.ListMetaMCPProxiedMemberResourcesRow, 0, len(rows))
				for _, row := range rows {
					if admitted[row.McpServerID] {
						converted = append(converted, metamcprepo.ListMetaMCPProxiedMemberResourcesRow(row))
					}
				}
				return converted, nil
			}
			return metamcprepo.New(s.db).ListMetaMCPProxiedMemberResources(ctx, metamcprepo.ListMetaMCPProxiedMemberResourcesParams{
				TypedOffers:     true,
				MetaMcpServerID: endpoint.MetaMcpServerID.UUID,
				ProjectID:       endpoint.ProjectID,
			})
		},
		loaded:    false,
		upstreams: nil,
	}
}

func (o *resourceDisplayOwner) owns(ctx context.Context, c remotesessions.Client) (bool, error) {
	if c.ResourceIdentifier == "" {
		return false, nil
	}
	if !o.endpoint.MetaMcpServerID.Valid {
		return wellknown.SameResource(c.ResourceIdentifier, o.endpoint.UpstreamResource), nil
	}
	if !o.loaded {
		rows, err := o.load(ctx)
		if err != nil {
			return false, fmt.Errorf("list meta MCP member resources for resource display: %w", err)
		}
		o.upstreams = make(map[uuid.UUID][]metamcprepo.ListMetaMCPProxiedMemberResourcesRow, len(rows))
		for _, row := range rows {
			o.upstreams[row.RemoteSessionClientID] = append(o.upstreams[row.RemoteSessionClientID], row)
		}
		o.loaded = true
	}
	// A client a project owns routes only to its own project's servers, so
	// only they can lend it their resource. A stored gateway's members all
	// share its project.
	return slices.ContainsFunc(o.upstreams[c.ID], func(row metamcprepo.ListMetaMCPProxiedMemberResourcesRow) bool {
		if c.ProjectID.Valid && c.ProjectID.UUID != row.ProjectID {
			return false
		}
		return wellknown.SameResource(c.ResourceIdentifier, row.UpstreamUrl)
	}), nil
}

// ownsOrFallsBack is owns as best effort: a lookup fault logs and the card
// keeps the issuer's own branding rather than failing the page or a verdict.
func (o *resourceDisplayOwner) ownsOrFallsBack(ctx context.Context, logger *slog.Logger, c remotesessions.Client) bool {
	own, err := o.owns(ctx, c)
	if err != nil {
		logger.WarnContext(ctx, "resolve resource display ownership; falling back to issuer branding", attr.SlogError(err))
		return false
	}
	return own
}

// buildRemoteSessionCards loads every remote_session_client linked to the
// endpoint's user_session_issuer and materialises a card per client. Each
// card carries a connected/disconnected state (read from remote_sessions
// for the stamped subject) plus the outbound authorize URL minted by the
// ChallengeManager. Mints fresh per-card Redis state on every render —
// the 10-min TTL keeps abandoned states from piling up.
func (s *Service) buildRemoteSessionCards(
	ctx context.Context,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	explainEnded bool,
	only []uuid.UUID,
) ([]remoteSessionCard, error) {
	clients, typed, err := s.listEndpointClientsAndRegistrations(ctx, endpoint, challengeState)
	if err != nil {
		return nil, fmt.Errorf("list outbound session clients: %w", err)
	}
	clients = subjectConnectedClients(clients)
	// only, when set, limits the cards to those registrations.
	if only != nil {
		clients = slices.DeleteFunc(clients, func(c remotesessions.Client) bool { return !slices.Contains(only, c.ID) })
	}
	if len(clients) == 0 {
		return nil, nil
	}
	clients = s.remoteChallengeMgr.WithCatalogBranding(ctx, clients)
	// Cards read the cached resource row only; the login probes. The row is
	// the one the login resolves (keyed by the endpoint's server URL, or on a
	// gateway the member the client is qualified to) and, as at login, it
	// decides only for a client whose grant is qualified to that resource. A
	// tunneled or hosted server, or a client whose grant goes elsewhere, is
	// decided by its authorization server alone; a client's own claimed
	// resource never stands in, because no login reads it.
	discoverScopes := s.remoteChallengeMgr.ResourceScopeDiscoveryEnabled()
	var serverResource remotesessions.ResourceScopes
	var serverResourceURL string
	hasServerResource := false
	if discoverScopes {
		serverResource, serverResourceURL, hasServerResource = s.remoteChallengeMgr.CachedResourceScopesForServer(ctx, endpoint.ProjectID, endpoint.McpServerID, true)
	}
	// One load decides ownership for every card. A lookup fault logs and
	// the cards keep their issuers' scopes: the reconnect hint this feeds
	// is best effort and must not fail the page.
	var resourceApplies map[uuid.UUID]bool
	if hasServerResource {
		boundIDs := make([]uuid.UUID, 0, len(clients))
		for i := range clients {
			boundIDs = append(boundIDs, clients[i].ID)
		}
		resourceApplies, err = s.remoteChallengeMgr.ResourceAppliesToClients(ctx, endpoint.OrganizationID, boundIDs, serverResourceURL)
		if err != nil {
			s.logger.WarnContext(ctx, "decide resource ownership for consent cards; falling back to issuer scopes", attr.SlogError(err))
			resourceApplies = nil
		}
	}

	statuses, routing, err := s.consentSessionRouting(ctx, endpoint, challengeState, clients, typed)
	if err != nil {
		return nil, err
	}
	// The member's scopes only feed the reconnect hint, which needs a session.
	connectedClients := make([]remotesessions.Client, 0, len(clients))
	for _, c := range clients {
		if state, ok := statuses[c.ID]; ok && state.Status == remotesessions.RemoteSessionActive {
			connectedClients = append(connectedClients, c)
		}
	}
	memberResources := s.gatewayMemberResourceScopes(ctx, endpoint, challengeState, connectedClients, discoverScopes)
	chainRequests := s.consentChainingRequests(ctx, endpoint, challengeState, clients, routing)
	var ended map[uuid.UUID]remotesessions.EndedConnection
	if explainEnded {
		ended = s.consentEndedConnections(ctx, endpoint, challengeState, clients, statuses)
	}

	cards := make([]remoteSessionCard, 0, len(clients))
	renderedAt := time.Now()
	owner := s.newResourceDisplayOwner(endpoint, challengeState)
	for _, c := range clients {
		state, hasSession := statuses[c.ID]
		unroutable := hasSession && state.Status == remotesessions.RemoteSessionActive && routing.unroutable(c, state.Resource)
		accessExpiresAt := ""
		accessExpiresIn := ""
		if state.AccessExpiresAt != nil {
			accessExpiresAt = state.AccessExpiresAt.UTC().Format(time.RFC3339)
			accessExpiresIn = formatTimeRemaining(renderedAt, *state.AccessExpiresAt)
		}
		authorizationExpiresAt := ""
		authorizationExpiresIn := ""
		if state.AuthorizationExpiresAt != nil {
			authorizationExpiresAt = state.AuthorizationExpiresAt.UTC().Format(time.RFC3339)
			authorizationExpiresIn = formatTimeRemaining(renderedAt, *state.AuthorizationExpiresAt)
		}
		ownResource := owner.ownsOrFallsBack(ctx, s.logger, c)
		issuerDisplay, issuerLogoURL := issuerCardBranding(c, ownResource, s.serverURL)
		documentationURL, policyURL, tosURL := cardLinks(c, ownResource)
		validatedAt := ""
		validatedAgo := ""
		if state.LastValidatedAt != nil {
			validatedAt = state.LastValidatedAt.UTC().Format(time.RFC3339)
			validatedAgo = formatTimeAgo(renderedAt, *state.LastValidatedAt)
		}
		// The stored inactive reason embeds the display resolved at probe
		// time; recompose it so it always names the service the title does.
		validationReason := state.ValidationReason
		if state.ValidationStatus == remotesessions.ValidationOutcomeInactive {
			validationReason = inactiveReason(issuerDisplay)
		}
		tokenActive, tokenExpiresAt, tokenExpiresIn := tokenLine(renderedAt, state.Token, state.AccessExpiresAt)
		resourceScopes := remotesessions.ResourceScopes{Pin: nil, ChallengeScopes: nil, ScopesSupported: nil, Live: false, UseDiscovered: discoverScopes}
		// A direct server's validated typed offer owns its resource scopes,
		// even without legacy issuer attachments or with alternative providers.
		_, typedOffer := typed[c.ID]
		typedTarget := typedOffer && endpoint.McpServerID.Valid && !endpoint.ToolsetID.Valid &&
			!endpoint.isGateway()
		if hasServerResource && (typedTarget || resourceApplies[c.ID]) {
			resourceScopes = serverResource
		}
		if member, ok := memberResources[c.ID]; ok {
			resourceScopes = member
		}
		requested := c.RequestedScopes(resourceScopes).Scopes
		connected := hasSession && state.Status == remotesessions.RemoteSessionActive && !unroutable
		chained := len(chainRequests[c.ID]) > 0 && !connected && !unroutable
		chainCheck := ""
		if chained {
			chainCheck = s.consentChainCheckAtRender(ctx, chainRequests[c.ID])
		}
		unavailable, unavailableTunnel, outageUnknown, signInAddressFailure := false, false, false, guardian.AddressFine
		if connected && state.AccessExpiresAt != nil && !state.AccessExpiresAt.After(renderedAt) {
			signInAddressFailure = s.remoteChallengeMgr.RecordedAddress(ctx, *challengeState.Subject, c.ID)
			if signInAddressFailure == guardian.AddressFine {
				unavailable, unavailableTunnel, outageUnknown = s.expiredConnectionOutage(ctx, *challengeState.Subject, c.ID)
			}
		}
		identityReconnect := connected && !slices.Contains(state.Scopes, "openid") && slices.Contains(requested, "openid")
		requested = slices.Clone(requested)
		slices.Sort(requested)
		permissionHash := consentEvidenceHash(struct {
			ClientID uuid.UUID
			IssuerID uuid.UUID
			Issuer   string
			Resource string
			Scopes   []string
		}{ClientID: c.ID, IssuerID: c.RemoteSessionIssuerID, Issuer: c.IssuerIdentifier, Resource: c.ResourceIdentifier, Scopes: requested})
		reuseReady := connected && state.ValidationStatus != remotesessions.ValidationOutcomeInactive && state.ValidationStatus != remotesessions.ValidationOutcomeRejectedByMember
		for _, scope := range requested {
			reuseReady = reuseReady && slices.Contains(state.Scopes, scope)
		}
		var reason string
		switch {
		case hasSession && state.Status == remotesessions.RemoteSessionExpired:
			reason = expiredReason(renderedAt, issuerDisplay, state)
		case unroutable:
			reason = unroutableReason(issuerDisplay)
		case !hasSession:
			if last, ok := ended[c.ID]; ok {
				reason = endedReason(renderedAt, last)
			}
		}
		cards = append(cards, remoteSessionCard{
			consentPermissionsHash: permissionHash,
			consentReuseReady:      reuseReady,
			ClientID:               c.ID.String(),
			IssuerSlug:             c.IssuerSlug,
			IssuerDisplay:          issuerDisplay,
			IssuerLogoURL:          issuerLogoURL,
			IssuerDocumentationURL: documentationURL,
			IssuerPolicyURL:        policyURL,
			IssuerTosURL:           tosURL,
			Connected:              connected,
			Expired:                state.Status == remotesessions.RemoteSessionExpired,
			Unroutable:             unroutable,
			Reason:                 reason,
			Chained:                chained,
			ChainCheck:             chainCheck,
			ChainMessage:           "",
			CanRefresh:             state.CanRefresh,
			IdentityReconnect:      identityReconnect,
			AttachmentReconnect:    false,
			AccessExpiresAt:        accessExpiresAt,
			AccessExpiresIn:        accessExpiresIn,
			AuthorizationExpiresAt: authorizationExpiresAt,
			AuthorizationExpiresIn: authorizationExpiresIn,
			ConnectedAs:            state.ConnectedAs,
			AccountChips:           state.AccountChips,
			IdentityCaveat:         state.IdentityCaveat,
			TokenActive:            tokenActive,
			TokenExpiresAt:         tokenExpiresAt,
			TokenExpiresIn:         tokenExpiresIn,
			Unavailable:            unavailable,
			UnavailableTunnel:      unavailableTunnel,
			SignInAddress:          signInAddressFailure != guardian.AddressFine,
			signInAddressFailure:   signInAddressFailure,
			cannotStartSignIn:      !c.CanStartSignIn(),
			signsInToTwoResources:  false,
			ConnectBlock:           connectBlocked{blocked: false, Why: "", Status: "", Reason: ""},
			Verified:               state.ValidationStatus == remotesessions.ValidationOutcomeValid,
			Rejected:               state.ValidationStatus == remotesessions.ValidationOutcomeRejectedByMember,
			Inactive:               state.ValidationStatus == remotesessions.ValidationOutcomeInactive,
			Unverified:             state.ValidationStatus == remotesessions.ValidationOutcomeUnknown,
			ValidatedAt:            validatedAt,
			ValidatedAgo:           validatedAgo,
			ValidationReason:       validationReason,
			ValidationNotice:       "",
			CanValidate:            routing.canValidate(c, state.Resource),
			Pending:                false,
			SharedServerNote:       "",
			remoteSessionIssuerID:  c.RemoteSessionIssuerID,
			projectID:              c.ProjectID,
			expiredBecause:         state.ExpiredBecause,
			canReregister:          state.CanReregister,
			outageUnknown:          outageUnknown,
			remoteSessionID:        state.ID,
			issuerURL:              c.IssuerURL,
		})
	}
	return cards, nil
}

func formatTimeRemaining(now, expiresAt time.Time) string {
	remaining := expiresAt.Sub(now)
	if remaining <= 0 {
		return "Expired"
	}

	totalMinutes := int((remaining + time.Minute - 1) / time.Minute)
	days := totalMinutes / (24 * 60)
	hours := totalMinutes % (24 * 60) / 60
	minutes := totalMinutes % 60

	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%d %s %d %s", days, pluralize(days, "day"), hours, pluralize(hours, "hour"))
	case days > 0:
		return fmt.Sprintf("%d %s", days, pluralize(days, "day"))
	case hours > 0 && minutes > 0:
		return fmt.Sprintf("%d %s %d %s", hours, pluralize(hours, "hour"), minutes, pluralize(minutes, "minute"))
	case hours > 0:
		return fmt.Sprintf("%d %s", hours, pluralize(hours, "hour"))
	default:
		return fmt.Sprintf("%d %s", minutes, pluralize(minutes, "minute"))
	}
}

// formatTimeAgo renders how long ago at was at minute resolution; a future at (clock skew) reads as just now.
func formatTimeAgo(now, at time.Time) string {
	if !at.Before(now) || now.Sub(at) < time.Minute {
		return "just now"
	}
	return formatTimeRemaining(at, now) + " ago"
}

func pluralize(value int, singular string) string {
	if value == 1 {
		return singular
	}
	return singular + "s"
}

// maybeAutoConnect sends the subject straight to the sole unlinked outbound
// provider, reporting whether it wrote a redirect. It is a no-op unless there
// is exactly one outbound session card, that card is unlinked, and this
// challenge has not auto-connected before.
//
// The latch is persisted BEFORE redirecting and is never cleared, so every
// path back to this page — the user denying consent upstream, the provider
// erroring, an explicit disconnect — renders the page with its manual
// controls instead of bouncing the user out again.
func (s *Service) maybeAutoConnect(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	cards []remoteSessionCard,
	focusServer string,
) (bool, error) {
	if challengeState.AutoConnectDone || len(cards) != 1 || cards[0].Connected || cards[0].Chained || cards[0].ConnectBlock.Blocked() {
		return false, nil
	}

	bound, err := s.listEndpointClients(ctx, endpoint, challengeState)
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "list Clients").LogError(ctx, logger)
	}
	clients := subjectConnectedClients(bound)
	var client *remotesessions.Client
	for i := range clients {
		if clients[i].ID.String() == cards[0].ClientID {
			client = &clients[i]
			break
		}
	}
	if client == nil {
		return false, nil
	}

	// Claim the latch before redirecting: a redirect the latch did not survive
	// is an infinite bounce between this page and the provider.
	//
	// CompareAndSwap rather than Store, for two reasons. Concurrent GETs would
	// both read AutoConnectDone=false and both start an outbound login; only
	// the swap winner may redirect. And a plain Store would recreate a
	// challenge that the approve POST's GetAndDelete had already consumed,
	// handing a replayed approval a live state to mint a second grant against.
	// Losing the race is not an error — it means someone else is driving this
	// challenge, so fall through and render.
	claimed := challengeState
	claimed.AutoConnectDone = true
	swapped, err := s.authnChallengeCache.CompareAndSwap(ctx, challengeState, claimed)
	if err != nil {
		logger.WarnContext(ctx, "claim auto-connect latch; falling back to the consent page", attr.SlogError(err))
		return false, nil
	}
	if !swapped {
		return false, nil
	}
	challengeState = claimed

	challengeURL, hop, err := s.buildRemoteConnectURL(r, logger, endpoint, challengeState, *client, bound, focusServer)
	if err != nil {
		// Already logged. Render the page so the user can connect manually
		// rather than seeing an error for a step they did not take.
		return false, nil
	}
	if hop {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
	}

	http.Redirect(w, r, challengeURL, http.StatusSeeOther)
	return true, nil
}

// selectedSessionDuration returns the preselected option's short label, for
// the summary line. Empty when there is no picker to describe.
func selectedSessionDuration(options []sessionDurationOption) string {
	for _, o := range options {
		if o.Selected {
			return o.ShortLabel
		}
	}
	return ""
}

// sharedConsentPath is the consent page path on the shared authorization
// server serving the endpoint's OAuth request, or "" when its own
// authorization server is serving it.
func sharedConsentPath(endpoint *ResolvedMcpEndpoint) string {
	if shared := endpoint.servingSharedAuthorizationServer(); shared != nil {
		return shared.consentPath()
	}
	return ""
}
