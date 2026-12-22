package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/idna"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/toolparams"
)

// issuerHeaders belongs to the authorization server, never to a resource or
// user grant. The zero value leaves the existing transport unchanged.
type issuerHeaders struct {
	host   string
	values http.Header
}

func (issuerHeaders) String() string         { return "[issuer headers]" }
func (h issuerHeaders) GoString() string     { return h.String() }
func (h issuerHeaders) LogValue() slog.Value { return slog.StringValue(h.String()) }

// Normalize the URL and Host override independently. Unicode case folding
// alone can conflate names that resolve to different IDNA A-labels.
func httpsAuthority(raw string) string {
	if raw == "" || strings.ContainsAny(raw, "/?#@%") || strings.HasSuffix(raw, ":") {
		return ""
	}
	u, err := url.Parse("https://" + raw)
	if err != nil || u.Hostname() == "" || u.Host != raw {
		return ""
	}
	host := u.Hostname()
	if strings.HasPrefix(raw, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return ""
		}
		host = ip.String()
	} else {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil || host == "" || strings.ContainsAny(host, ":[]") {
			return ""
		}
		host = strings.ToLower(host)
	}
	port := "443"
	if explicit := u.Port(); explicit != "" {
		n, err := strconv.ParseUint(explicit, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		port = strconv.FormatUint(n, 10)
	}
	return net.JoinHostPort(host, port)
}

func (h issuerHeaders) matches(req *http.Request) bool {
	return h.host != "" && req.URL.Scheme == "https" && req.URL.User == nil && req.URL.Opaque == "" &&
		httpsAuthority(req.URL.Host) == h.host && (req.Host == "" || httpsAuthority(req.Host) == h.host)
}

func newIssuerHeaders(issuerURL string, values map[string]string) (issuerHeaders, error) {
	var none issuerHeaders
	if len(values) == 0 {
		return none, nil
	}
	u, err := url.Parse(issuerURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return none, errors.New("static headers require an HTTPS issuer without URL credentials")
	}
	if len(values) > 16 {
		return none, errors.New("an issuer supports at most 16 static headers")
	}
	host := httpsAuthority(u.Host)
	if host == "" {
		return none, errors.New("invalid static header issuer authority")
	}
	h := issuerHeaders{host: host, values: make(http.Header, len(values))}
	for name, value := range values {
		if len(name) > 128 || !httpguts.ValidHeaderFieldName(name) || strings.Contains(name, "_") {
			return none, errors.New("invalid static header name")
		}
		key := http.CanonicalHeaderKey(name)
		if reservedIssuerHeader(key) {
			return none, fmt.Errorf("%s cannot be a static header because it controls authentication, routing or how requests are sent", key)
		}
		if _, exists := h.values[key]; exists {
			return none, errors.New("static header names must be unique ignoring case")
		}
		if strings.TrimSpace(value) == "" || len(value) > 4096 || !httpguts.ValidHeaderFieldValue(value) {
			return none, errors.New("static header values must be nonempty HTTP field values of at most 4096 bytes")
		}
		h.values.Set(key, value)
	}
	return h, nil
}

// reservedIssuerHeader reports whether a canonical header name may not be a
// static header. Static headers overwrite what a request already carries, so
// every header the request builders set themselves must be reserved: on top of
// the shared credential, framing and forwarding names, that is content
// negotiation, the user agent and DPoP proofs. Headers that reroute a request
// or belong to Speakeasy are reserved too.
func reservedIssuerHeader(key string) bool {
	if toolparams.IsReservedHeader(key) {
		return true
	}
	switch key {
	case "Accept", "Dpop", "Expect", "Set-Cookie", "User-Agent",
		"X-Original-Url", "X-Rewrite-Url", "X-Http-Method-Override", "X-Method-Override", "X-Http-Method":
		return true
	}
	for _, prefix := range []string{"Accept-", "Content-", "Gram-", "Speakeasy-", "X-Proxy-", "X-Gram-", "X-Speakeasy-", "X-Envoy-"} { // brand-ok: real header prefixes
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// replaceIssuerHeaders runs under the issuer write transaction. Omission is
// distinct from an explicit empty map, which removes all saved values.
func replaceIssuerHeaders(ctx context.Context, tx pgx.Tx, secrets *clientsecrets.Secrets, organizationID string, issuerID uuid.UUID, issuerURL string, values map[string]string) error {
	if values == nil {
		return nil
	}
	h, err := newIssuerHeaders(issuerURL, values)
	if err != nil {
		return err
	}
	q := repo.New(tx)
	if len(h.values) > 0 && secrets == nil {
		return errors.New("issuer header encryption is not configured")
	}
	if err := q.DeleteIssuerHeaders(ctx, issuerID); err != nil {
		return fmt.Errorf("clear issuer headers: %w", err)
	}
	names := make([]string, 0, len(h.values))
	for name := range h.values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		sealed, err := secrets.SealIssuerHeader(ctx, tx, organizationID, []byte(h.values.Get(name)))
		if err != nil {
			return fmt.Errorf("seal issuer header: %w", err)
		}
		err = q.InsertIssuerHeader(ctx, repo.InsertIssuerHeaderParams{RemoteSessionIssuerID: issuerID, IssuerUrl: issuerURL, Name: name, ValueOrgEncrypted: sealed})
		if err != nil {
			return fmt.Errorf("store issuer header: %w", err)
		}
	}
	return nil
}

// loadIssuerHeaders returns an issuer's saved headers, or the zero value when it
// has none. Callers authorize access to the issuer first.
func loadIssuerHeaders(ctx context.Context, db repo.DBTX, secrets *clientsecrets.Secrets, issuerID uuid.UUID) (issuerHeaders, error) {
	var none issuerHeaders
	rows, err := repo.New(db).ListIssuerHeaders(ctx, issuerID)
	if err != nil {
		return none, fmt.Errorf("load issuer headers: %w", err)
	}
	return openIssuerHeaders(ctx, db, secrets, rows)
}

// issuerEndpoint is one advertised endpoint Speakeasy sends requests to.
type issuerEndpoint struct {
	name string
	url  string
}

// issuerHostProblem explains why an issuer cannot use static headers, or
// returns "" when it can. It refuses an issuer that serves
// any endpoint Speakeasy calls from another host. Headers go only to the
// issuer's own host, so such an endpoint would be called without them.
// authorization_endpoint is exempt: the user's browser visits it, not
// Speakeasy. Omitted endpoints are never called.
func issuerHostProblem(issuerURL string, endpoints []issuerEndpoint) string {
	issuer, err := url.Parse(issuerURL)
	if err != nil {
		return "Static headers require a valid issuer URL."
	}
	host := httpsAuthority(issuer.Host)
	for _, endpoint := range endpoints {
		if endpoint.url == "" {
			continue
		}
		u, err := url.Parse(endpoint.url)
		if err != nil || u.Scheme != "https" || u.User != nil || host == "" || httpsAuthority(u.Host) != host {
			return fmt.Sprintf("Static headers are only supported when every endpoint except the authorization endpoint uses HTTPS on the issuer's host (%s). %s does not.", issuer.Host, endpoint.name)
		}
	}
	return ""
}

func savedIssuerEndpoints(issuer repo.RemoteSessionIssuer) []issuerEndpoint {
	return []issuerEndpoint{
		{name: "token_endpoint", url: issuer.TokenEndpoint.String},
		{name: "registration_endpoint", url: issuer.RegistrationEndpoint.String},
		{name: "revocation_endpoint", url: issuer.RevocationEndpoint.String},
		{name: "jwks_uri", url: issuer.JwksUri.String},
		{name: "userinfo_endpoint", url: issuer.UserinfoEndpoint.String},
		{name: "introspection_endpoint", url: issuer.IntrospectionEndpoint.String},
	}
}

func discoveredIssuerEndpoints(doc wellknown.IssuerDocument) []issuerEndpoint {
	return []issuerEndpoint{
		{name: "token_endpoint", url: doc.TokenEndpoint},
		{name: "registration_endpoint", url: doc.RegistrationEndpoint},
		{name: "revocation_endpoint", url: doc.RevocationEndpoint},
		{name: "jwks_uri", url: doc.JwksURI},
		{name: "userinfo_endpoint", url: doc.UserinfoEndpoint},
		{name: "introspection_endpoint", url: doc.IntrospectionEndpoint},
	}
}

// loadRevocationHeaders also reads a deleted issuer's headers: deleting an
// issuer revokes its sessions upstream after the delete commits.
func loadRevocationHeaders(ctx context.Context, db repo.DBTX, secrets *clientsecrets.Secrets, issuerID uuid.UUID) (issuerHeaders, error) {
	var none issuerHeaders
	deletedRows, err := repo.New(db).ListIssuerHeadersIncludingDeleted(ctx, issuerID)
	if err != nil {
		return none, fmt.Errorf("load issuer headers for revocation: %w", err)
	}
	rows := make([]repo.ListIssuerHeadersRow, 0, len(deletedRows))
	for _, row := range deletedRows {
		rows = append(rows, repo.ListIssuerHeadersRow(row))
	}
	return openIssuerHeaders(ctx, db, secrets, rows)
}

// openIssuerHeaders opens the values with the key of the organization the issuer
// belongs to. A key that cannot open them fails the request: it is never sent
// without its headers.
func openIssuerHeaders(ctx context.Context, db repo.DBTX, secrets *clientsecrets.Secrets, rows []repo.ListIssuerHeadersRow) (issuerHeaders, error) {
	var none issuerHeaders
	if len(rows) == 0 {
		return none, nil
	}
	if secrets == nil {
		return none, errors.New("issuer header encryption is not configured")
	}
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		value, err := secrets.OpenIssuerHeader(ctx, db, row.OrganizationID, row.ValueOrgEncrypted)
		if err != nil {
			return none, fmt.Errorf("read issuer header: %w", err)
		}
		values[row.Name] = value
	}
	return newIssuerHeaders(rows[0].IssuerUrl, values)
}

// wrap adds the headers to every request next sends. Only a direct Guardian
// client built without retries can carry them: an opaque transport, in
// particular a tunnel, must never receive the issuer's secrets, so it is an
// error instead of a client that leaves them out.
func (h issuerHeaders) wrap(next httpDoer) (httpDoer, error) {
	if len(h.values) == 0 {
		return next, nil
	}
	client, ok := next.(*guardian.HTTPClient)
	if !ok {
		return nil, fmt.Errorf("issuer headers cannot be sent through %T", next)
	}
	return &issuerHeaderClient{headers: h, client: client}, nil
}

type issuerHeaderClient struct {
	headers issuerHeaders
	client  *guardian.HTTPClient
}

// Do refuses a request to any host but the issuer's: the headers may not go
// there, and the request is never sent without them.
func (c *issuerHeaderClient) Do(req *http.Request) (*http.Response, error) {
	h := c.headers
	if !h.matches(req) {
		return nil, errors.New("issuer headers can only be sent to the issuer's own HTTPS host")
	}
	outbound := req.Clone(req.Context())
	for name := range h.values {
		outbound.Header.Set(name, h.values.Get(name))
	}
	resp, err := noRedirectClient(c.client).Do(outbound)
	if err != nil {
		return resp, fmt.Errorf("send issuer request: %w", err)
	}
	return resp, nil
}

// issuerHeadersError reports from a handler that an issuer's saved headers
// could not be stored or read. An unusable organization key is retryable and
// says so; values that no longer open must be entered again.
func issuerHeadersError(ctx context.Context, logger *slog.Logger, err error, action string) error {
	switch {
	case orgencryption.IsUnreadable(err):
		return oops.E(oops.CodeConflict, err, "this Authorization Server's saved static headers could not be read; enter their values again").LogWarn(ctx, logger)
	case orgencryption.IsKeyProblem(err):
		return oops.E(oops.CodeUnavailable, err, "the organization's encryption key is unavailable, so this Authorization Server's static headers cannot be used; try again shortly").LogError(ctx, logger)
	default:
		return oops.E(oops.CodeUnexpected, err, "%s", action).LogError(ctx, logger)
	}
}
