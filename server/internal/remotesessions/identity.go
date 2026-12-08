package remotesessions

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// IdentitySourceIDToken is the identity_source value for an identity taken
// from a verified OpenID Connect ID token returned by the token endpoint.
const IdentitySourceIDToken = "id_token"

// idTokenMaxSkew is the clock difference tolerated on an ID token's temporal
// claims, in both directions.
const idTokenMaxSkew = time.Minute

// idTokenVerifyBudget bounds one verification including the key fetch; past it
// the session is stored without identity.
const idTokenVerifyBudget = 5 * time.Second

// errIDTokenSubjectMismatch reports an ID token for someone other than the
// identity the session carries.
var errIDTokenSubjectMismatch = errors.New("id token subject differs from the identity the session carries")

// errIDTokenVerificationDisabled is NoIDTokenVerifier's answer; callers treat it as silence.
var errIDTokenVerificationDisabled = errors.New("id token verification is disabled")

// ErrJWTKeySetUnavailable marks a key-set failure that says nothing about the token: source, cache, fetch, or budget.
var ErrJWTKeySetUnavailable = errors.New("issuer key set unavailable")

// ErrIssuerKeySetMisconfigured marks a key set lookup Speakeasy refused on its
// own consistency checks. It is a jwks.ErrKeyResolverFault: Speakeasy's fault,
// saying nothing about the provider or the token.
var ErrIssuerKeySetMisconfigured = fmt.Errorf("issuer key set lookup is misconfigured: %w", jwks.ErrKeyResolverFault)

// errUnknownSigningKey marks an ID token whose named kid the key set lacks; a kid-less token against several keys is not this.
var errUnknownSigningKey = errors.New("id token names a kid the key set lacks")

// unknownSigningKeyError keeps the resolver's text while also matching errUnknownSigningKey.
type unknownSigningKeyError struct{ err error }

func (e *unknownSigningKeyError) Error() string   { return e.err.Error() }
func (e *unknownSigningKeyError) Unwrap() []error { return []error{e.err, errUnknownSigningKey} }

// maxEnrichmentBytes caps the provider-controlled enrichment document; larger
// ones are dropped. UpdateRemoteSessionIdentity repeats it as the 16384 literal.
const maxEnrichmentBytes = 16 << 10

// errEnrichmentTooLarge reports an enrichment document over maxEnrichmentBytes.
var errEnrichmentTooLarge = errors.New("enrichment document exceeds the size limit")

var (
	// IDTokenKeyRefreshRate bounds how often one issuer's key set is re-fetched
	// because an ID token named an unknown kid.
	IDTokenKeyRefreshRate = ratelimit.PerMinute(10)

	// IDTokenKeyFetchRate bounds every upstream key set consult an issuer
	// causes, cold or forced.
	IDTokenKeyFetchRate = ratelimit.PerMinute(30)
)

// UpstreamIdentity is who a grant belongs to at the provider; unstated fields are zero.
type UpstreamIdentity struct {
	// Subject is the provider's stable identifier for the user.
	Subject string

	// Email is the user's email as the issuer asserted it, not necessarily
	// verified: display-only, it never keys a grant or an authorization decision.
	Email string

	// DisplayName is the best human-readable name the interface offered:
	// name, then given and family name, then a preferred username. Display-only, like Email.
	DisplayName string

	// Source is the identity_source value naming the interface.
	Source string

	// Claims is every claim returned; enrichment keeps them minus credential-shaped members.
	Claims map[string]json.RawMessage
}

// identityColumns is an identity projected onto the nullable remote_sessions
// identity columns: NULL wherever the identity is nil or the field is empty.
type identityColumns struct {
	Subject     pgtype.Text
	Email       pgtype.Text
	DisplayName pgtype.Text
	Source      pgtype.Text
}

// columns projects the identity onto its columns; a nil identity is all NULL.
func (i *UpstreamIdentity) columns() identityColumns {
	if i == nil {
		return identityColumns{
			Subject:     pgtype.Text{String: "", Valid: false},
			Email:       pgtype.Text{String: "", Valid: false},
			DisplayName: pgtype.Text{String: "", Valid: false},
			Source:      pgtype.Text{String: "", Valid: false},
		}
	}
	return identityColumns{
		Subject:     conv.ToPGTextEmpty(i.Subject),
		Email:       conv.ToPGTextEmpty(i.Email),
		DisplayName: conv.ToPGTextEmpty(i.DisplayName),
		Source:      conv.ToPGTextEmpty(i.Source),
	}
}

// IDTokenVerifier verifies an ID token and returns the identity it asserts. Safe for concurrent use.
type IDTokenVerifier interface {
	Verify(ctx context.Context, rawIDToken string, expect IDTokenExpectation) (UpstreamIdentity, error)
}

// jwksIDTokenVerifier verifies ID tokens against the issuer's published key
// set.
type jwksIDTokenVerifier struct {
	keys *jwks.KeyResolver
}

// NewIDTokenVerifier binds the key resolver an ID token verification needs.
func NewIDTokenVerifier(keys *jwks.KeyResolver) IDTokenVerifier {
	return &jwksIDTokenVerifier{keys: keys}
}

// noIDTokenVerifier answers every token with errIDTokenVerificationDisabled.
type noIDTokenVerifier struct{}

// NoIDTokenVerifier is the verifier for deployments that capture no
// identity: sessions are stored without one and nothing is logged.
func NoIDTokenVerifier() IDTokenVerifier {
	return noIDTokenVerifier{}
}

func (noIDTokenVerifier) Verify(context.Context, string, IDTokenExpectation) (UpstreamIdentity, error) {
	return UpstreamIdentity{}, errIDTokenVerificationDisabled
}

// NewIDTokenKeyResolver builds the resolver with refresh and fetch budgets charged to store.
func NewIDTokenKeyResolver(logger *slog.Logger, policy *guardian.Policy, meterProvider metric.MeterProvider, store ratelimit.Store) (*jwks.KeyResolver, error) {
	refreshLimiter := ratelimit.New(store, "remote_session_id_token_jwks_refresh", IDTokenKeyRefreshRate)
	fetchLimiter := ratelimit.New(store, "remote_session_id_token_jwks_fetch", IDTokenKeyFetchRate)
	keys, err := jwks.NewKeyResolver(jwks.NewResolver(policy, meterProvider, logger), jwks.NewMemoryCache(), refreshLimiter, fetchLimiter, logger)
	if err != nil {
		return nil, fmt.Errorf("new id token key resolver: %w", err)
	}
	return keys, nil
}

// IDTokenExpectation is what a verified ID token must say. Nonce is empty on
// a refresh (§12.2); subject is the stored identity a refresh must restate.
type IDTokenExpectation struct {
	issuer   string
	clientID string
	jwksURI  string

	// issuerID is the issuer row the key set belongs to; its cache entry and budgets are scoped to it.
	issuerID uuid.UUID

	// tunneledMcpServerID is the issuer's persisted tunnel binding; it names the key set's route.
	tunneledMcpServerID uuid.NullUUID

	// transport reads the key set over the issuer's tunnel binding; nil is direct egress.
	transport httpDoer

	// signingAlgs is the issuer's id_token_signing_alg_values_supported; empty means unadvertised.
	signingAlgs []string

	nonce   string
	subject string
}

// acceptedIDTokenAlgorithms narrows the shared allowlist to what the issuer advertises, when it advertises anything.
func acceptedIDTokenAlgorithms(advertised []string) ([]jose.SignatureAlgorithm, error) {
	allowed := jwks.AllowedSignatureAlgorithms()
	if len(advertised) == 0 {
		return allowed, nil
	}
	accepted := make([]jose.SignatureAlgorithm, 0, len(allowed))
	for _, alg := range allowed {
		if slices.Contains(advertised, string(alg)) {
			accepted = append(accepted, alg)
		}
	}
	if len(accepted) == 0 {
		return nil, errors.New("issuer advertises no id token signing algorithm this verifier accepts")
	}
	return accepted, nil
}

// Verify checks an ID token per OpenID Connect Core §3.1.3.7; the raw token is never retained or logged.
func (v *jwksIDTokenVerifier) Verify(ctx context.Context, rawIDToken string, expect IDTokenExpectation) (UpstreamIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, idTokenVerifyBudget)
	defer cancel()

	if expect.jwksURI == "" {
		return UpstreamIdentity{}, errors.New("issuer advertises no jwks_uri")
	}
	algorithms, err := acceptedIDTokenAlgorithms(expect.signingAlgs)
	if err != nil {
		return UpstreamIdentity{}, err
	}
	var claims jwt.Claims
	var all map[string]json.RawMessage
	if _, err := verifyIssuerSignedJWTWithKeyPolicy(ctx, v.keys, issuerKeySet{jwksURI: expect.jwksURI, issuerID: expect.issuerID, tunneledMcpServerID: expect.tunneledMcpServerID, transport: expect.transport}, rawIDToken, algorithms, validateJWTVerificationKeyStrength, &claims, &all); err != nil {
		return UpstreamIdentity{}, err
	}
	if claims.Expiry == nil {
		return UpstreamIdentity{}, errors.New("id token has no exp")
	}
	// Bind the token to the exact configured issuer, including any trailing slash.
	if !IssuerURLsEqual(claims.Issuer, expect.issuer) {
		return UpstreamIdentity{}, fmt.Errorf("id token issuer %q is not the grant's issuer", truncateForMessage(claims.Issuer))
	}
	now := time.Now()
	if err := claims.ValidateWithLeeway(jwt.Expected{
		Issuer:      "",
		Subject:     "",
		AnyAudience: jwt.Audience{expect.clientID},
		ID:          "",
		Time:        now,
	}, idTokenMaxSkew); err != nil {
		return UpstreamIdentity{}, fmt.Errorf("validate id token claims: %w", err)
	}
	// §3.1.3.7 steps 4 and 5: an azp claim must name this client, and one
	// is required when the token names several audiences.
	if azp := claimString(all, "azp"); (azp != "" || len(claims.Audience) > 1) && azp != expect.clientID {
		return UpstreamIdentity{}, errors.New("id token authorized party is not this client")
	}
	if claims.Subject == "" {
		return UpstreamIdentity{}, errors.New("id token has no sub")
	}
	if expect.subject != "" && claims.Subject != expect.subject {
		return UpstreamIdentity{}, errIDTokenSubjectMismatch
	}
	// An empty expectation is a state minted before the nonce existed; bounded to the login-state TTL after rollout.
	if expect.nonce != "" && claimString(all, "nonce") != expect.nonce {
		return UpstreamIdentity{}, errors.New("id token nonce does not match the authorize request")
	}

	identity := UpstreamIdentity{
		Subject:     claims.Subject,
		Email:       claimString(all, "email"),
		DisplayName: displayNameFromClaims(all),
		Source:      IdentitySourceIDToken,
		Claims:      all,
	}
	return identity, nil
}

// issuerKeySet is where one issuer row's signing keys are read from.
type issuerKeySet struct {
	jwksURI string

	// issuerID is the issuer row the key set belongs to.
	issuerID uuid.UUID

	// tunneledMcpServerID is the issuer's persisted tunnel binding; it names the route.
	tunneledMcpServerID uuid.NullUUID

	// transport reads the key set; nil is direct egress.
	transport httpDoer
}

// route names the network route the key set is read over, taken from the
// persisted binding. A transport that does not provably reach that binding's
// tunnel, or a tunnel transport without a binding, is refused.
func (k issuerKeySet) route() (string, error) {
	router, routed := k.transport.(keySetRouter)
	switch {
	case k.tunneledMcpServerID.Valid:
		want := "tunnel:" + k.tunneledMcpServerID.UUID.String()
		if !routed || router.keySetRoute() != want {
			return "", fmt.Errorf("%w: key set transport does not reach the issuer's tunnel", ErrIssuerKeySetMisconfigured)
		}
		return want, nil
	case routed:
		return "", fmt.Errorf("%w: issuer has no tunnel binding but its key set transport is a tunnel", ErrIssuerKeySetMisconfigured)
	default:
		return "direct", nil
	}
}

// verifyIssuerSignedJWT checks one signature on raw against the issuer's key
// set and decodes the claims into dest. The header comes back for checks the
// caller owns.
func verifyIssuerSignedJWT(ctx context.Context, keys *jwks.KeyResolver, keySet issuerKeySet, raw string, algorithms []jose.SignatureAlgorithm, dest ...any) (jose.Header, error) {
	return verifyIssuerSignedJWTWithKeyPolicy(ctx, keys, keySet, raw, algorithms, nil, dest...)
}

// issuerKeySetSource scopes an issuer's key set to its row and to the route it
// is read over, so two issuers, or two routes to one URL, never share a stored
// key set, a fetch flight, or a refresh budget.
func issuerKeySetSource(keySet issuerKeySet) (jwks.Source, error) {
	if keySet.issuerID == uuid.Nil {
		return jwks.Source{}, fmt.Errorf("%w: key set has no issuer", ErrIssuerKeySetMisconfigured)
	}
	route, err := keySet.route()
	if err != nil {
		return jwks.Source{}, err
	}
	source, err := jwks.NewRemoteSource(keySet.jwksURI)
	if err != nil {
		return jwks.Source{}, fmt.Errorf("issuer key set source: %w", err)
	}
	// A tunnel-bound issuer publishes its key set inside the customer network,
	// so the key that verifies its tokens is only readable over the tunnel.
	if keySet.transport != nil {
		source = source.WithTransport(keySet.transport)
	}
	scope := "remote_session_issuer:" + keySet.issuerID.String() + "|" + route
	return source.WithFetchScope(keySet.issuerID.String()).WithRefreshNamespace(scope).WithCacheKey(scope + "|" + keySet.jwksURI), nil
}

// verifyIssuerSignedJWTWithKeyPolicy is verifyIssuerSignedJWT with a per-interface check on the resolved key.
func verifyIssuerSignedJWTWithKeyPolicy(ctx context.Context, keys *jwks.KeyResolver, keySet issuerKeySet, raw string, algorithms []jose.SignatureAlgorithm, keyPolicy func(*jose.JSONWebKey) error, dest ...any) (jose.Header, error) {
	var none jose.Header
	source, err := issuerKeySetSource(keySet)
	if errors.Is(err, ErrIssuerKeySetMisconfigured) {
		return none, fmt.Errorf("issuer key set: %w", err)
	}
	if err != nil {
		return none, fmt.Errorf("issuer jwks_uri: %w: %w", ErrJWTKeySetUnavailable, err)
	}
	token, err := jwt.ParseSigned(raw, algorithms)
	if err != nil {
		return none, fmt.Errorf("parse jwt: %w", err)
	}
	if len(token.Headers) != 1 {
		return none, errors.New("jwt must carry exactly one signature")
	}
	header := token.Headers[0]
	key, err := keys.VerificationKeyForAlgorithm(ctx, source, header.KeyID, jose.SignatureAlgorithm(header.Algorithm))
	if err != nil {
		if errors.Is(err, jwks.ErrKeyNotFound) || errors.Is(err, jwks.ErrKeyAlgorithmMismatch) {
			if header.KeyID != "" && errors.Is(err, jwks.ErrKeyNotFound) {
				err = &unknownSigningKeyError{err: err}
			}
			return none, fmt.Errorf("resolve jwt signing key: %w", err)
		}
		if errors.Is(err, jwks.ErrTransportSourceUnscoped) {
			return none, fmt.Errorf("resolve jwt signing key: %w: %w", ErrIssuerKeySetMisconfigured, err)
		}
		return none, fmt.Errorf("resolve jwt signing key: %w: %w", ErrJWTKeySetUnavailable, err)
	}
	if keyPolicy != nil {
		if err := keyPolicy(key); err != nil {
			return none, fmt.Errorf("issuer signing key policy: %w", err)
		}
	}
	if err := token.Claims(key, dest...); err != nil {
		return none, fmt.Errorf("verify jwt signature: %w", err)
	}
	return header, nil
}

// RFC 7518 §§3.3, 3.5: RSA (RS* and PS*) JWT verification keys must be at least 2048 bits.
func validateJWTVerificationKeyStrength(key *jose.JSONWebKey) error {
	if public, ok := key.Key.(*rsa.PublicKey); ok && public.N.BitLen() < 2048 {
		return errors.New("rsa verification key is smaller than 2048 bits")
	}
	return nil
}

// displayNameFromClaims picks the best human-readable name the standard
// OpenID Connect claims offer.
func displayNameFromClaims(claims map[string]json.RawMessage) string {
	if name := claimString(claims, "name"); name != "" {
		return name
	}
	given, family := claimString(claims, "given_name"), claimString(claims, "family_name")
	if full := strings.TrimSpace(given + " " + family); full != "" {
		return full
	}
	return claimString(claims, "preferred_username")
}

// claimString reads a string claim, tolerating absence and other types.
func claimString(claims map[string]json.RawMessage, name string) string {
	var s string
	if raw, ok := claims[name]; ok && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// enrichmentDocument is the enrichment column: each interface's answer under
// its own key, the non-standard token response members, and the last outcome
// of every interface that was asked.
type enrichmentDocument struct {
	IDToken        map[string]json.RawMessage `json:"id_token,omitempty"`
	TokenResponse  map[string]json.RawMessage `json:"token_response,omitempty"`
	Userinfo       map[string]json.RawMessage `json:"userinfo,omitempty"`
	Introspection  map[string]json.RawMessage `json:"introspection,omitempty"`
	JWTAccessToken map[string]json.RawMessage `json:"jwt_access_token,omitempty"`
	Interfaces     map[string]interfaceRecord `json:"interfaces,omitempty"`
}

// buildEnrichment serializes the enrichment column at exchange or refresh;
// nil when there is nothing to keep.
// jwtClaims are kept under enrichment.jwt_access_token even when a stronger identity won.
func buildEnrichment(tok tokenResponse, identity *UpstreamIdentity, interfaces map[string]interfaceRecord, jwtClaims map[string]json.RawMessage) ([]byte, error) {
	doc := enrichmentDocument{
		IDToken:        nil,
		TokenResponse:  tok.extras(),
		Userinfo:       nil,
		Introspection:  nil,
		JWTAccessToken: nil,
		Interfaces:     interfaces,
	}
	if identity != nil {
		claims := retainedClaims(identity.Claims)
		// email_verified describes the email beside it; without one it is meaningless.
		if claimString(claims, "email") == "" {
			delete(claims, "email_verified")
			if len(claims) == 0 {
				claims = nil
			}
		}
		switch identity.Source {
		case IdentitySourceIDToken:
			doc.IDToken = claims
		case IdentitySourceUserinfo:
			doc.Userinfo = claims
		case IdentitySourceJWTAccessToken:
			doc.JWTAccessToken = claims
		}
	}
	if doc.JWTAccessToken == nil && len(jwtClaims) != 0 {
		claims := retainedClaims(jwtClaims)
		if claimString(claims, "email") == "" {
			delete(claims, "email_verified")
		}
		if len(claims) != 0 {
			doc.JWTAccessToken = claims
		}
	}
	if doc.IDToken == nil && doc.TokenResponse == nil && doc.Userinfo == nil && doc.JWTAccessToken == nil && len(doc.Interfaces) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal enrichment document: %w", err)
	}
	if len(raw) > maxEnrichmentBytes {
		return nil, errEnrichmentTooLarge
	}
	return raw, nil
}

// tokenResponseUnchanged reports whether every member of extras already reads the same in the stored document.
func tokenResponseUnchanged(stored []byte, extras map[string]json.RawMessage) bool {
	if len(stored) == 0 {
		return len(extras) == 0
	}
	var doc enrichmentDocument
	if err := json.Unmarshal(stored, &doc); err != nil {
		return false
	}
	for name, raw := range extras {
		have, ok := doc.TokenResponse[name]
		if !ok || !jsonValuesEqual(have, raw) {
			return false
		}
	}
	return true
}

// jsonValuesEqual compares two JSON values structurally, since jsonb reformats what it stores.
func jsonValuesEqual(a, b json.RawMessage) bool {
	var x, y any
	da := json.NewDecoder(bytes.NewReader(a))
	da.UseNumber()
	db := json.NewDecoder(bytes.NewReader(b))
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// retainedClaims strips credential-shaped members at every nesting level; nil when nothing survives.
func retainedClaims(claims map[string]json.RawMessage) map[string]json.RawMessage {
	members := make(map[string]any, len(claims))
	for name, raw := range claims {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err != nil {
			continue
		}
		members[name] = value
	}
	stripCredentialMembers(members)
	if len(members) == 0 {
		return nil
	}
	kept := make(map[string]json.RawMessage, len(members))
	for name, value := range members {
		raw, err := json.Marshal(value)
		if err != nil {
			continue
		}
		kept[name] = raw
	}
	return kept
}

// logIdentityFailure logs at warn with capped error text; the token value is never logged.
func logIdentityFailure(ctx context.Context, logger *slog.Logger, msg string, err error, attrs ...slog.Attr) {
	capped := errors.New(truncateForMessage(err.Error()))
	logger.LogAttrs(ctx, slog.LevelWarn, msg, append([]slog.Attr{attr.SlogError(capped)}, attrs...)...)
}
