package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/mv/orgaccount"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgserving"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
)

type APIKeyScope int

const (
	APIKeyScopeInvalid  APIKeyScope = iota
	APIKeyScopeConsumer APIKeyScope = iota
	APIKeyScopeProducer APIKeyScope = iota
	APIKeyScopeChat     APIKeyScope = iota
	APIKeyScopeHooks    APIKeyScope = iota
	APIKeyScopeAgent    APIKeyScope = iota
	// APIKeyScopeAgentUser is the per-user device-agent *data* credential minted
	// by tokenExchange.exchange, and presented on data endpoints (agent.getPlugins).
	// It is deliberately narrower than APIKeyScopeAgent: the `agent` scope (the
	// org install credential) may call exchange to mint per-user keys, but
	// `agent_user` may not — so a leaked per-user key cannot mint another user's
	// key. `agent` implies `agent_user` (see Authorize), so an existing org key
	// still satisfies the data endpoints during the transition, with no
	// re-provisioning.
	APIKeyScopeAgentUser APIKeyScope = iota
)

// PluginAPIKeyNamePrefix is reserved for keys minted by plugin distribution
// flows. Historical user-created keys may still carry this prefix, so callers
// classifying org-wide hook keys must verify the token/name minting marker.
const (
	maxAgentAPIKeyLifetime = 365 * 24 * time.Hour

	PluginAPIKeyNamePrefix  = "plugins-"
	LiteLLMAPIKeyNamePrefix = "litellm-"
)

// IsLiteLLMAPIKeyName recognizes the reserved name shape used by instance keys.
// Checking the full shape preserves last-access tracking for historical user
// keys that happened to use the prefix before it was reserved.
func IsLiteLLMAPIKeyName(name string) bool {
	if _, ok := LiteLLMInstanceIDFromAPIKeyName(name); ok {
		return true
	}
	suffix, ok := strings.CutPrefix(name, LiteLLMAPIKeyNamePrefix)
	if !ok {
		return false
	}
	parts := strings.Split(suffix, "-")
	if len(parts) != 2 || len(parts[0]) != 13 || len(parts[1]) != 8 {
		return false
	}
	for _, char := range parts[0] {
		if char < '0' || char > '9' {
			return false
		}
	}
	for _, char := range parts[1] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// LiteLLMInstanceIDFromAPIKeyName returns the stable instance ID encoded in
// managed keys minted after diagnostics attribution was introduced.
func LiteLLMInstanceIDFromAPIKeyName(name string) (uuid.UUID, bool) {
	suffix, ok := strings.CutPrefix(name, LiteLLMAPIKeyNamePrefix)
	if !ok {
		return uuid.Nil, false
	}
	parts := strings.Split(suffix, "-")
	if len(parts) != 3 || len(parts[0]) != 32 || len(parts[1]) != 13 || len(parts[2]) != 8 {
		return uuid.Nil, false
	}
	for _, char := range parts[1] {
		if char < '0' || char > '9' {
			return uuid.Nil, false
		}
	}
	for _, char := range parts[2] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return uuid.Nil, false
		}
	}
	instanceID, err := uuid.Parse(parts[0])
	return instanceID, err == nil
}

// API key shapes. Every key starts with an environment prefix from
// APIKeyPrefix, followed by 64 lowercase hex characters (32 random bytes).
//
// Keys minted now also end with an 8 hex character checksum: the CRC32 (IEEE)
// of the prefix and the random part. Secret scanners can then tell a real key
// from a lookalike without asking us. Keys minted before the checksum have no
// suffix and keep working: both shapes authenticate by the SHA-256 of the
// whole key, so the stored hash scheme did not change.
const (
	apiKeyRandomHexLen   = 64
	apiKeyChecksumHexLen = 8
)

// APIKeyPattern matches an API key of either shape. It is the pattern we
// register with GitHub secret scanning, together with APIKeyPostBoundary.
// Drop the optional checksum group only once the database holds no live
// legacy key.
//
// It has no pre-match boundary on purpose: the "gram_" prefix is specific
// enough that text glued in front of it (for example "%3Dgram_live_...")
// still holds a real key, and a boundary there would only hide leaks.
const APIKeyPattern = `gram_(?:live|test|local)_[0-9a-f]{64}(?:[0-9a-f]{8})?` //nolint:gosec // G101: a key pattern, not a credential

// APIKeyPostBoundary must follow an APIKeyPattern match: a character that is
// not lowercase hex, or the end of the text. Without it a scanner can match
// the first 64 or 72 characters of a longer hex run and report a cut-off key.
// It is written without lookahead, which Go's regexp does not support.
const APIKeyPostBoundary = `[^0-9a-f]|$` //nolint:gosec // G101: a regex boundary, not a credential

var (
	apiKeyExactRegexp  = regexp.MustCompile(`^(?:` + APIKeyPattern + `)$`)
	apiKeyInTextRegexp = regexp.MustCompile(`(` + APIKeyPattern + `)(?:` + APIKeyPostBoundary + `)`)
)

// FindAPIKey returns the first API key of either shape in text, as a scanner
// with APIKeyPattern and APIKeyPostBoundary would find it. A key followed by
// more lowercase hex is not a match.
func FindAPIKey(text string) (string, bool) {
	match := apiKeyInTextRegexp.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// APIKeyShape says which key layout a string follows.
type APIKeyShape int

const (
	// APIKeyShapeUnknown is anything that is not a minted API key layout.
	APIKeyShapeUnknown APIKeyShape = iota
	// APIKeyShapeLegacy is prefix + 64 hex characters, with no checksum.
	APIKeyShapeLegacy
	// APIKeyShapeChecksummed is prefix + 64 hex characters + 8 hex checksum
	// characters. The checksum may still be wrong: see HasValidAPIKeyChecksum.
	APIKeyShapeChecksummed
)

// String names the shape for metrics and logs.
func (s APIKeyShape) String() string {
	switch s {
	case APIKeyShapeLegacy:
		return "legacy"
	case APIKeyShapeChecksummed:
		return "checksummed"
	case APIKeyShapeUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// apiKeyPrefixes are the environment prefixes a minted key can carry.
var apiKeyPrefixes = []string{APIKeyPrefix("prod"), APIKeyPrefix("dev"), APIKeyPrefix("local")}

// ClassifyAPIKeyShape reports whether key, as a whole, matches APIKeyPattern
// as a legacy key (no checksum), a checksummed key, or neither. It only checks
// the layout.
func ClassifyAPIKeyShape(key string) APIKeyShape {
	if !apiKeyExactRegexp.MatchString(key) {
		return APIKeyShapeUnknown
	}
	body, _ := cutAPIKeyPrefix(key)
	if len(body) == apiKeyRandomHexLen {
		return APIKeyShapeLegacy
	}
	return APIKeyShapeChecksummed
}

// HasValidAPIKeyChecksum reports whether key is a checksummed key whose last
// 8 characters match the CRC32 of the rest. Legacy and unknown shapes return
// false.
func HasValidAPIKeyChecksum(key string) bool {
	if ClassifyAPIKeyShape(key) != APIKeyShapeChecksummed {
		return false
	}
	split := len(key) - apiKeyChecksumHexLen
	return apiKeyChecksum(key[:split]) == key[split:]
}

// hasChecksumSlot reports whether key has a known prefix, 64 lowercase hex
// random characters and then exactly 8 more characters of any kind. No key
// minted before the checksum has that length, so such a key either carries a
// valid checksum or was never minted.
func hasChecksumSlot(key string) bool {
	body, ok := cutAPIKeyPrefix(key)
	return ok && len(body) == apiKeyRandomHexLen+apiKeyChecksumHexLen && isLowerHex(body[:apiKeyRandomHexLen])
}

func apiKeyChecksum(prefixAndRandom string) string {
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(prefixAndRandom)))
}

func cutAPIKeyPrefix(key string) (string, bool) {
	for _, prefix := range apiKeyPrefixes {
		if body, ok := strings.CutPrefix(key, prefix); ok {
			return body, true
		}
	}
	return "", false
}

func isLowerHex(s string) bool {
	for _, char := range s {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// GenerateAPIKeyMaterial mints a new checksummed API key. It returns the
// plaintext (shown to the user once), the hash to store, and the display
// prefix (the environment prefix plus the first 5 random characters).
func GenerateAPIKeyMaterial(keyPrefix string) (plaintext, keyHash, displayPrefix string, err error) {
	var randomBytes [apiKeyRandomHexLen / 2]byte
	if _, err := rand.Read(randomBytes[:]); err != nil {
		return "", "", "", fmt.Errorf("generate random token bytes: %w", err)
	}
	token := hex.EncodeToString(randomBytes[:])
	plaintext = keyPrefix + token + apiKeyChecksum(keyPrefix+token)
	keyHash, err = GetAPIKeyHash(plaintext)
	if err != nil {
		return "", "", "", fmt.Errorf("hash api key: %w", err)
	}
	return plaintext, keyHash, keyPrefix + token[:5], nil
}

// IsOrgWidePluginHooksAPIKey recognizes keys minted by plugin publish and
// observability-download flows. The generated name embeds the first six token
// characters while keyPrefix stores the first five, so authentication can
// verify minting provenance instead of trusting a formerly-unrestricted name.
//
// The name shape parsed here is mirrored by the name pattern in
// RevokePluginHooksAPIKeysByProject / ExpirePluginHooksAPIKeysByProject
// (server/internal/keys/queries.sql), which is how credential rotation picks
// the keys it may revoke or expire.
func IsOrgWidePluginHooksAPIKey(name, key, keyPrefix string) bool {
	var suffix string
	switch {
	case strings.HasPrefix(name, PluginAPIKeyNamePrefix+"hooks-download-"):
		suffix = strings.TrimPrefix(name, PluginAPIKeyNamePrefix+"hooks-download-")
	case strings.HasPrefix(name, PluginAPIKeyNamePrefix+"hooks-"):
		suffix = strings.TrimPrefix(name, PluginAPIKeyNamePrefix+"hooks-")
	default:
		return false
	}

	parts := strings.Split(suffix, "-")
	if len(parts) != 3 || len(parts[0]) != 8 || len(parts[1]) != 6 || len(parts[2]) != 6 {
		return false
	}
	const timestampLayout = "20060102-150405"
	timestamp := parts[0] + "-" + parts[1]
	parsedTimestamp, err := time.Parse(timestampLayout, timestamp)
	if err != nil || parsedTimestamp.Format(timestampLayout) != timestamp {
		return false
	}
	for _, char := range parts[2] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}

	tokenMarker := parts[2]
	return len(key) > len(keyPrefix) &&
		strings.HasPrefix(key, keyPrefix) &&
		strings.HasSuffix(keyPrefix, tokenMarker[:5]) &&
		key[len(keyPrefix)] == tokenMarker[5]
}

// DeviceAgentKeyName builds a unique, human-readable name for a minted
// device-agent API key: "device-agent:<userID>:<YYYYMMDD-HHMMSS>:<random>".
//
// The timestamp records issuance — device-agent keys are minted in
// low-frequency per-org bursts, so it is useful metadata. The random suffix is
// drawn independently of the key's secret token (via crypto/rand), so it
// guarantees uniqueness for the (organization_id, name) index without embedding
// any secret-derived bytes in a metadata field that surfaces in dashboards and
// admin tooling. Unlike the org-wide plugin/hooks keys (IsOrgWidePluginHooksAPIKey),
// device-agent keys are authorized by scope, not name, so there is no minting
// provenance to encode here.
func DeviceAgentKeyName(userID string) (string, error) {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("generate device-agent key name suffix: %w", err)
	}
	ts := time.Now().UTC().Format("20060102-150405")
	return fmt.Sprintf("device-agent:%s:%s:%s", userID, ts, hex.EncodeToString(suffix[:])), nil
}

var APIKeyScopes = map[string]APIKeyScope{
	"invalid":    APIKeyScopeInvalid,
	"consumer":   APIKeyScopeConsumer,
	"producer":   APIKeyScopeProducer,
	"chat":       APIKeyScopeChat,
	"hooks":      APIKeyScopeHooks,
	"agent":      APIKeyScopeAgent,
	"agent_user": APIKeyScopeAgentUser,
}

func (scope APIKeyScope) String() string {
	switch scope {
	case APIKeyScopeConsumer:
		return "consumer"
	case APIKeyScopeProducer:
		return "producer"
	case APIKeyScopeChat:
		return "chat"
	case APIKeyScopeHooks:
		return "hooks"
	case APIKeyScopeAgent:
		return "agent"
	case APIKeyScopeAgentUser:
		return "agent_user"
	default:
		return "invalid"
	}
}

// effectiveScopes expands a key's raw scopes with the product's one-way scope
// implications: a broader scope grants the narrower scopes it is a superset of.
//   - producer ⇒ consumer, chat
//   - agent ⇒ agent_user (the org install credential is a superset of the
//     per-user data credential, so an existing org key still reads the data
//     endpoints without re-provisioning)
//
// Implications are deliberately one-way: a consumer/chat/agent_user key never
// gains the broader scope. In particular agent_user does NOT imply agent, so a
// leaked per-user key cannot reach the mint endpoint (tokenExchange.exchange).
func effectiveScopes(scopes []string) []string {
	out := slices.Clone(scopes)
	grant := func(have, gain APIKeyScope) {
		if slices.Contains(out, have.String()) && !slices.Contains(out, gain.String()) {
			out = append(out, gain.String())
		}
	}
	grant(APIKeyScopeProducer, APIKeyScopeConsumer)
	grant(APIKeyScopeProducer, APIKeyScopeChat)
	grant(APIKeyScopeAgent, APIKeyScopeAgentUser)
	return out
}

func GetAPIKeyHash(key string) (string, error) {
	hash := sha256.Sum256([]byte(key))
	return hex.EncodeToString(hash[:]), nil
}

// APIKeyPrefix returns the full key prefix for the given environment
// (e.g., "gram_local_", "gram_test_", "gram_live_").
func APIKeyPrefix(env string) string {
	var keyEnv string
	switch env {
	case "local":
		keyEnv = "local"
	case "dev":
		keyEnv = "test"
	case "prod":
		keyEnv = "live"
	default:
		keyEnv = "local"
	}
	return "gram_" + keyEnv + "_"
}

var errAPIKeyChecksumMismatch = errors.New("api key checksum mismatch")

type ByKey struct {
	keyDB       *repo.Queries
	orgRepo     *orgRepo.Queries
	logger      *slog.Logger
	billingRepo billing.Repository
	userBlock   *userblock.Gate
}

func NewKeyAuth(db *pgxpool.Pool, logger *slog.Logger, billingRepo billing.Repository) *ByKey {
	return &ByKey{
		keyDB:       repo.New(db),
		orgRepo:     orgRepo.New(db),
		logger:      logger,
		billingRepo: billingRepo,
		userBlock:   userblock.NewGate(db),
	}
}

// InactiveAPIKeyError marks a key that exists but no longer authenticates
// because it was revoked or has expired. Message is safe to show the caller,
// who already holds the key. Transports that replace authentication errors
// with a generic message keep this one (see InactiveAPIKeyMessage).
type InactiveAPIKeyError struct {
	Message string
	// Cause is ErrIdleAPIKeyRevoked when the idle key revocation job revoked
	// the key, and nil otherwise.
	Cause error
}

func (e *InactiveAPIKeyError) Error() string {
	return e.Message
}

func (e *InactiveAPIKeyError) Unwrap() error {
	return e.Cause
}

// InactiveAPIKeyMessage returns the caller-facing message when err says the
// presented API key was revoked or has expired.
func InactiveAPIKeyMessage(err error) (string, bool) {
	var inactive *InactiveAPIKeyError
	if !errors.As(err, &inactive) {
		return "", false
	}
	return inactive.Message, true
}

// StripBearerScheme removes an optional "Bearer " scheme in any letter case,
// the way API key authentication reads a presented key.
func StripBearerScheme(key string) string {
	if len(key) >= len("bearer ") && strings.EqualFold(key[:len("bearer ")], "bearer ") {
		return key[len("bearer "):]
	}
	return key
}

// inactiveAPIKeyError explains why a key has no live row. It runs only after
// the live lookup fails, so it adds nothing to successful requests, and only
// for values shaped like an API key, so other credentials a transport tries as
// an API key first (chat-session tokens) cost no extra query. It only reports
// state to a caller who already holds the key.
func (k *ByKey) inactiveAPIKeyError(ctx context.Context, key string, keyHash string, notFound error) error {
	if !strings.HasPrefix(key, "gram_") {
		return oops.E(oops.CodeUnauthorized, notFound, "unauthorized: api key not found")
	}
	state, err := k.keyDB.GetInactiveAPIKeyStateByKeyHash(ctx, keyHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeUnauthorized, notFound, "unauthorized: api key not found")
	case err != nil:
		// The caller still gets the plain answer, but an outage here must show.
		return oops.E(oops.CodeUnauthorized, err, "unauthorized: api key not found").LogWarn(ctx, k.logger)
	case state.Deleted:
		if revoked := k.idleRevokedKeyError(ctx, keyHash); revoked != nil {
			return revoked
		}
		const message = "unauthorized: api key has been revoked; create a new key in the dashboard"
		return oops.E(oops.CodeUnauthorized, &InactiveAPIKeyError{Message: message, Cause: nil}, message)
	case state.Expired:
		const message = "unauthorized: api key has expired; create a new key in the dashboard"
		return oops.E(oops.CodeUnauthorized, &InactiveAPIKeyError{Message: message, Cause: nil}, message)
	}
	return oops.E(oops.CodeUnauthorized, notFound, "unauthorized: api key not found")
}

func (k *ByKey) KeyBasedAuth(ctx context.Context, key string, requiredScopes []string) (context.Context, error) {
	logger := k.logger
	if key == "" {
		return ctx, oops.C(oops.CodeUnauthorized)
	}

	key = StripBearerScheme(key)

	// A checksummed key with a wrong checksum was never minted, so refuse it
	// without a database lookup. Legacy keys have no checksum and skip this.
	// The message matches an unknown key so the two cannot be told apart.
	if hasChecksumSlot(key) && !HasValidAPIKeyChecksum(key) {
		loadAPIKeyInstruments().recordChecksumMismatch(ctx)
		return ctx, oops.E(oops.CodeUnauthorized, errAPIKeyChecksumMismatch, "unauthorized: api key not found")
	}

	keyHash, err := GetAPIKeyHash(key)
	if err != nil {
		return ctx, oops.E(oops.CodeUnauthorized, err, "unauthorized: invalid api key")
	}

	apiKey, err := k.keyDB.GetAPIKeyByKeyHash(ctx, keyHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ctx, k.inactiveAPIKeyError(ctx, key, keyHash, err)
	case err != nil:
		return ctx, oops.E(oops.CodeUnexpected, err, "error loading api key details")
	}

	// Managed Kit credentials were replaced by workload identity. Never let a
	// historical key re-enter through an ordinary API-key transport, regardless
	// of its runtime state or the binding's revocation timestamp.
	if apiKey.SupersededKitCredential {
		return ctx, oops.C(oops.CodeUnauthorized)
	}

	actor, credential, principalBacked, err := classifyPrincipalAPIKey(apiKey, time.Now())
	if err != nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}

	// Org and user refusals run before scope checks so a dead key answers 401
	// on every route instead of revealing it is live through a 403.
	orgMetadata, err := k.orgRepo.GetOrganizationMetadata(ctx, apiKey.OrganizationID)
	if err != nil {
		return ctx, oops.E(oops.CodeUnexpected, err, "error loading organization")
	}

	// A disabled organization and one that is not whitelisted are both cut off
	// from API access, the same as from their MCP servers.
	if err := orgServingError(orgMetadata); err != nil {
		return ctx, err
	}

	// Reject a key whose creator or, for a principal key, whose authorizing
	// user staff blocked from the platform.
	if err := k.userBlock.Check(ctx, logger, "api_key", apiKey.CreatedByUserID, credential.AuthorizerUserID); err != nil {
		return ctx, fmt.Errorf("api key user: %w", err)
	}

	scopes := []string(nil)
	if principalBacked && !principalAPIKeySupportsTransportScopes(requiredScopes) {
		return ctx, oops.C(oops.CodeForbidden)
	}
	if !principalBacked {
		scopes = effectiveScopes(apiKey.Scopes)
		for _, scope := range requiredScopes {
			if !slices.Contains(scopes, scope) {
				return ctx, oops.E(oops.CodeForbidden, nil, "api key insufficient scopes")
			}
		}
	}

	// Billing lookup and tier reconciliation run only for an admitted key.
	org := orgaccount.DescribeLoaded(ctx, logger, k.orgRepo, k.billingRepo, orgMetadata)
	// Reconciliation can return a newer row, so refuse again on what it saw.
	if err := orgServingError(org.OrganizationMetadatum); err != nil {
		return ctx, err
	}

	// Use is recorded by TouchAdmittedAPIKey once the whole request is
	// admitted, never here: a later check can still refuse the key.

	var projectID *uuid.UUID
	if apiKey.ProjectID.Valid {
		projectID = &apiKey.ProjectID.UUID
	}

	userID := apiKey.CreatedByUserID
	email := &apiKey.Email
	if principalBacked {
		// Human-shaped fields must not make the immutable authorizer look like the
		// runtime actor. Principal-safe consumers use AuthenticatedActor and the
		// separate trusted provenance fields.
		userID = ""
		email = nil
	}
	authCtx := &contextvalues.AuthContext{
		ActiveOrganizationID:  apiKey.OrganizationID,
		HasActiveSubscription: org.HasActiveSubscription,
		Whitelisted:           org.Whitelisted,
		UserID:                userID,
		Email:                 email,
		APIKeyID:              apiKey.ID.String(),
		APIKeyName:            apiKey.Name,
		OrgWidePluginHooksKey: IsOrgWidePluginHooksAPIKey(apiKey.Name, key, apiKey.KeyPrefix),
		ProjectID:             projectID,
		OrganizationSlug:      org.Slug,
		AccountType:           org.GramAccountType,
		APIKeyScopes:          scopes,
		ExternalUserID:        "",
		SessionID:             nil,
		ProjectSlug:           nil,
		IsAdmin:               false,
		SupportOrganizationID: "",
	}
	if principalBacked {
		ctx = contextvalues.WithPrincipalAPIKeyAuthorization(ctx, authCtx, actor, credential)
	} else {
		ctx = contextvalues.WithLegacyAPIKeyAuthorization(ctx, authCtx)
	}
	if projectID != nil {
		ctx = contextvalues.WithCredentialProject(ctx, *projectID)
	}

	loadAPIKeyInstruments().recordAuthenticated(ctx, key)
	return ctx, nil
}

func orgServingError(org orgRepo.OrganizationMetadatum) error {
	switch orgserving.Check(org) {
	case orgserving.RefusalNone:
		return nil
	case orgserving.RefusalNotWhitelisted:
		return oops.E(oops.CodeUnauthorized, nil, "this organization does not have access to Speakeasy, please reach out to support@speakeasy.com for more information")
	default:
		return oops.E(oops.CodeUnauthorized, nil, "this organization is disabled, please reach out to support@speakeasy.com for more information")
	}
}

// principalAPIKeySupportsTransportScopes gates which routes principal keys may
// enter. agent_user and hooks routes admit them only because their services
// require an explicit agent grant; the key-minting `agent` scope stays closed.
func principalAPIKeySupportsTransportScopes(requiredScopes []string) bool {
	if len(requiredScopes) == 0 {
		return false
	}
	for _, scope := range requiredScopes {
		switch scope {
		case APIKeyScopeProducer.String(), APIKeyScopeConsumer.String(), APIKeyScopeAgentUser.String(), APIKeyScopeHooks.String():
		default:
			return false
		}
	}
	return true
}

func classifyPrincipalAPIKey(apiKey repo.GetAPIKeyByKeyHashRow, now time.Time) (urn.Principal, contextvalues.PrincipalCredential, bool, error) {
	var emptyPrincipal urn.Principal
	// expires_at is deliberately NOT a profile signal. Scoped keys can carry an
	// expiry too -- an observability credential rotation gives the previous
	// hooks key a grace window -- and treating that as an agent-principal
	// profile would fail the validation below and 401 the key on the spot.
	// Expiry itself is enforced by GetAPIKeyByKeyHash, which never returns an
	// expired row.
	profilePresent := apiKey.SubjectUrn.Valid || apiKey.DelegatedGrants != nil || apiKey.DelegatedGrantsVersion.Valid
	if !profilePresent {
		return emptyPrincipal, contextvalues.PrincipalCredential{AuthorizerUserID: "", DelegatedGrants: nil, DelegatedGrantsVersion: 0, DerivesPolicyAtAdmission: false}, false, nil
	}
	if !apiKey.SubjectUrn.Valid || apiKey.DelegatedGrants == nil || !apiKey.DelegatedGrantsVersion.Valid || !apiKey.ExpiresAt.Valid || !apiKey.CreatedAt.Valid ||
		len(apiKey.Scopes) != 0 || apiKey.CreatedByUserID == "" || !apiKey.ExpiresAt.Time.After(now) ||
		!apiKey.ExpiresAt.Time.After(apiKey.CreatedAt.Time) || apiKey.ExpiresAt.Time.After(apiKey.CreatedAt.Time.Add(maxAgentAPIKeyLifetime)) {
		return emptyPrincipal, contextvalues.PrincipalCredential{AuthorizerUserID: "", DelegatedGrants: nil, DelegatedGrantsVersion: 0, DerivesPolicyAtAdmission: false}, true, errors.New("invalid principal-backed api key profile")
	}

	actor, err := urn.ParsePrincipal(apiKey.SubjectUrn.String)
	if err != nil || actor.Type != urn.PrincipalTypeAgent {
		return emptyPrincipal, contextvalues.PrincipalCredential{AuthorizerUserID: "", DelegatedGrants: nil, DelegatedGrantsVersion: 0, DerivesPolicyAtAdmission: false}, true, errors.New("invalid principal-backed api key subject")
	}

	return actor, contextvalues.PrincipalCredential{
		AuthorizerUserID:         apiKey.CreatedByUserID,
		DelegatedGrants:          apiKey.DelegatedGrants,
		DelegatedGrantsVersion:   apiKey.DelegatedGrantsVersion.Int32,
		DerivesPolicyAtAdmission: false,
	}, true, nil
}

func (k *ByKey) touchAPIKey(ctx context.Context, id uuid.UUID, name, organizationID string) {
	if IsLiteLLMAPIKeyName(name) {
		return
	}
	if err := k.keyDB.UpdateAPIKeyLastAccessedAt(ctx, id); err != nil {
		k.logger.WarnContext(ctx, "failed to update api key last accessed at",
			attr.SlogError(err),
			attr.SlogOrganizationID(organizationID),
		)
	}
}

// TouchAdmittedAPIKey records an API key's use once the request is admitted:
// after the key's own checks, the route's post-authentication check and
// authorization have all passed. Only an admitted request counts as use: the
// stale-key reaper reads last use, so a refused request (missing scopes, a
// disabled organization, a blocked user, a route that does not take this kind
// of key, a rejected principal profile) must not keep a key alive. LiteLLM keys
// are touched only after project-header authorization succeeds, which keeps
// rejected project mismatches out of customer-visible last use.
func (k *ByKey) TouchAdmittedAPIKey(ctx context.Context) {
	_, ok := contextvalues.APIKeyAuthorization(ctx)
	authCtx, hasAuth := contextvalues.GetAuthContext(ctx)
	if !ok || !hasAuth || authCtx == nil {
		return
	}
	id, err := uuid.Parse(authCtx.APIKeyID)
	if err != nil {
		return
	}
	k.touchAPIKey(ctx, id, authCtx.APIKeyName, authCtx.ActiveOrganizationID)
}
