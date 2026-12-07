package openrouter

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
	trialsRepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
)

const OpenRouterBaseURL = "https://openrouter.ai/api"

// KeyType selects which of an org's provisioned OpenRouter keys pays for a
// request. Each org can hold one key per type (openrouter_api_keys is keyed
// by (organization_id, key_type)): the "chat" type funds Other inference
// surfaces, while the "internal" type funds Security inference and other
// platform-initiated LLM
// usage (risk judges, title generation, chat resolutions, memory) so a burst
// of scanning inference can never exhaust the Other inference cap and 402
// customer-facing inference. Selection is an explicit request field — never
// derived from the usage source, which the completions proxy accepts from
// clients and could be spoofed onto the internal key.
type KeyType string

const (
	KeyTypeChat     KeyType = "chat"
	KeyTypeInternal KeyType = "internal"
)

// KeyDesiredState is the state a durable billing transition expects for an
// existing platform key. It travels with the event-specific workflow so an
// older opposite transition can be recognized after out-of-order delivery.
type KeyDesiredState string

const (
	KeyDesiredStateEnabled  KeyDesiredState = "enabled"
	KeyDesiredStateDisabled KeyDesiredState = "disabled"
)

func (s KeyDesiredState) Validate() error {
	switch s {
	case KeyDesiredStateEnabled, KeyDesiredStateDisabled:
		return nil
	default:
		return fmt.Errorf("invalid OpenRouter key desired state %q", s)
	}
}

// AllKeyTypes is the single definition of the valid key-type set. Validate
// and any caller that fans out across an org's keys (e.g. account-type
// limit refreshes) consume it, so adding a key type here propagates without
// hunting call sites.
var AllKeyTypes = []KeyType{KeyTypeChat, KeyTypeInternal}

var billableKeyTypes = []KeyType{KeyTypeChat, KeyTypeInternal}

// BillableKeyTypes returns the platform-managed OpenRouter keys whose spend a
// PAYG organization owns. Estimate and invoice paths must consume this set.
func BillableKeyTypes() []KeyType {
	return slices.Clone(billableKeyTypes)
}

// BillableKeyTypeStrings returns BillableKeyTypes in the shape SQL queries use.
func BillableKeyTypeStrings() []string {
	keyTypes := make([]string, len(billableKeyTypes))
	for i, keyType := range billableKeyTypes {
		keyTypes[i] = string(keyType)
	}
	return keyTypes
}

// BillableKeyPolicyFingerprint mechanically identifies the ordered canonical
// billable key set so collection and settlement can reject rolling-deployment
// handoffs that used different policies.
func BillableKeyPolicyFingerprint() string {
	sum := sha256.Sum256([]byte(strings.Join(BillableKeyTypeStrings(), "\x00")))
	return fmt.Sprintf("%x", sum)
}

// IsBillable reports whether PAYG invoices include this key type.
func (k KeyType) IsBillable() bool {
	return slices.Contains(billableKeyTypes, k.OrDefault())
}

// OrDefault resolves the zero value to the chat key, so existing callers
// that never set a key type keep their behavior.
func (k KeyType) OrDefault() KeyType {
	if k == "" {
		return KeyTypeChat
	}
	return k
}

// Validate rejects unknown key types (the zero value counts as chat). The
// allowed values are deliberately enforced here, not with a DB CHECK
// constraint, per this repo's schema conventions — and callers that create
// rows or pick workflow ids must call it so a typo cannot create a third
// key type under the chat naming pattern or clobber the chat refresh
// workflow id.
func (k KeyType) Validate() error {
	if slices.Contains(AllKeyTypes, k.OrDefault()) {
		return nil
	}
	return fmt.Errorf("invalid openrouter key type %q", string(k))
}

// Just a general allowlist for models we allow to proxy through us for playground usage, chat, or agentic usecases
// This list can stay sufficiently robust, we should just need to allow list a model before it goes through us
var allowList = map[string]bool{
	"anthropic/claude-opus-5.5":     true,
	"anthropic/claude-fable-5.1":    true,
	"anthropic/claude-opus-5":       true,
	"anthropic/claude-fable-5":      true,
	"anthropic/claude-sonnet-5.5":   true,
	"anthropic/claude-sonnet-5":     true,
	"anthropic/claude-opus-4.8":     true,
	"anthropic/claude-opus-4.7":     true,
	"anthropic/claude-sonnet-4.6":   true,
	"anthropic/claude-sonnet-4.5":   true,
	"anthropic/claude-opus-4.6":     true,
	"anthropic/claude-opus-4.5":     true,
	"anthropic/claude-haiku-4.5":    true,
	"openai/gpt-6-astra":            true,
	"openai/gpt-6-sol":              true,
	"openai/gpt-6-luna":             true,
	"openai/gpt-5.6-sol":            true,
	"openai/gpt-5.6-terra":          true,
	"openai/gpt-5.6-luna":           true,
	"openai/gpt-5.5":                true,
	"openai/gpt-5.5-pro":            true,
	"openai/gpt-5.4":                true,
	"openai/gpt-5.4-mini":           true,
	"openai/gpt-5.4-nano":           true,
	"openai/gpt-5.3-codex":          true,
	"openai/gpt-5.1":                true,
	"openai/gpt-5":                  true,
	"google/gemini-3.8-flash":       true,
	"google/gemini-3.5-flash-lite":  true,
	"google/gemini-3.5-flash":       true,
	"google/gemini-3.1-pro-preview": true,
	"google/gemini-3.1-flash-lite":  true,
	"deepseek/deepseek-v4.1-flash":  true,
	"deepseek/deepseek-v4-pro":      true,
	"deepseek/deepseek-v4-flash":    true,
	"deepseek/deepseek-v3.2":        true,
	"meta-llama/llama-4-maverick":   true,
	"x-ai/grok-4.7":                 true,
	"x-ai/grok-4.3":                 true,
	"x-ai/grok-4.20":                true,
	"qwen/qwen3.8-max-0902":         true,
	"qwen/qwen3.8-flash":            true,
	"qwen/qwen3.7-max":              true,
	"qwen/qwen3-coder":              true,
	"z-ai/glm-5.3":                  true,
	"z-ai/glm-5.3-flash":            true,
	"moonshotai/kimi-k3":            true,
	"moonshotai/kimi-k2.6":          true,
	"moonshotai/kimi-k2.5":          true,
	"mistralai/mistral-medium-3-5":  true,
	"mistralai/codestral-2508":      true,
	"mistralai/devstral-2512":       true,
	"mistralai/mistral-medium-3.1":  true,
}

// AllowedModels returns a sorted copy of the models supported by the proxy.
func AllowedModels() []string {
	models := make([]string, 0, len(allowList))
	for model, allowed := range allowList {
		if allowed {
			models = append(models, model)
		}
	}
	slices.Sort(models)
	return models
}

// IsModelAllowed checks if a model is in the allowlist
func IsModelAllowed(model string) bool {
	return allowList[model]
}

// providerFallbacks pins the model an unknown or de-listed model resolves to,
// per provider. Without this, ResolveModel's alphabetical fallback silently
// upgrades callers to whatever sorts first — for Anthropic that is the
// premium-priced claude-fable-5. Each entry names the provider's
// standard-cost workhorse; keep it allowlisted (enforced by tests).
var providerFallbacks = map[string]string{
	"anthropic":  "anthropic/claude-sonnet-5",
	"openai":     "openai/gpt-5.6-terra",
	"google":     "google/gemini-3.5-flash",
	"deepseek":   "deepseek/deepseek-v4-flash",
	"meta-llama": "meta-llama/llama-4-maverick",
	"x-ai":       "x-ai/grok-4.3",
	"qwen":       "qwen/qwen3.7-max",
	"z-ai":       "z-ai/glm-5.3-flash",
	"moonshotai": "moonshotai/kimi-k2.6",
	"mistralai":  "mistralai/mistral-medium-3-5",
}

// ResolveModel returns the model as-is if it's in the allowlist. Otherwise, it
// returns the provider's pinned fallback from providerFallbacks, or — for
// providers without a pin — the first allowed model sorted alphabetically.
// Returns empty string if no fallback is found.
func ResolveModel(model string) string {
	if allowList[model] {
		return model
	}

	provider, _, ok := strings.Cut(model, "/")
	if !ok || provider == "" {
		return ""
	}

	if fallback := providerFallbacks[provider]; fallback != "" && allowList[fallback] {
		return fallback
	}

	prefix := provider + "/"
	var candidates []string
	for m := range allowList {
		if strings.HasPrefix(m, prefix) {
			candidates = append(candidates, m)
		}
	}

	if len(candidates) == 0 {
		return ""
	}

	sort.Strings(candidates)
	return candidates[0]
}

// default credit limits per acccount type
// this can always be customized per org in the DB
// or via running OpenrouterKeyRefreshWorkflow {OrgID: "abc123", Limit: new_monthly_limit} in temporal directly
var creditsAccountTypeMap = map[string]int{
	string(billing.TierBase):       5,
	string(billing.TierPro):        100,
	string(billing.TierPayg):       100,
	string(billing.TierEnterprise): 100,
	"":                             5, // safety default
}

// AccountTypeCreditLimit returns the explicit platform-key policy for a billing
// tier. Callers that require a particular tier must handle ok=false instead of
// falling back to the free-tier limit.
func AccountTypeCreditLimit(tier billing.Tier) (limit int, ok bool) {
	limit, ok = creditsAccountTypeMap[string(tier)]
	return limit, ok
}

// DefaultCreditLimit applies the complete creation-time policy after the caller
// has resolved whether the organization is still trial-tier. The staff
// organization bypasses the tier policy.
func DefaultCreditLimit(staffOrg staff.Organization, orgID string, tier billing.Tier, activeTrial bool) (limit int, ok bool) {
	if staffOrg.Is(orgID) {
		return staffOrganizationCreditLimit, true
	}
	if activeTrial {
		return trialCreditLimit, true
	}
	return AccountTypeCreditLimit(tier)
}

// ResolveDefaultCreditLimit reads whether the organization is still trial-tier
// and applies the full mint-time policy shared by provisioning and
// legacy-key repair. The clock is not the source of truth: an un-demoted,
// unconverted trial row is still trial-tier until the demotion sweeper
// stamps demoted_at. A read failure falls through to the account type rather
// than capping a paying customer on a transient database error.
func ResolveDefaultCreditLimit(
	ctx context.Context,
	logger *slog.Logger,
	dbtx trialsRepo.DBTX,
	staffOrg staff.Organization,
	orgID string,
	tier billing.Tier,
) (limit int, ok bool) {
	if staffOrg.Is(orgID) {
		return DefaultCreditLimit(staffOrg, orgID, tier, false)
	}

	trial, err := trialsRepo.New(dbtx).GetTrial(ctx, orgID)
	activeTrial := err == nil && !trial.ConvertedAt.Valid && !trial.DemotedAt.Valid
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.WarnContext(ctx, "error reading trial; using the account type credit limit",
			attr.SlogError(err),
			attr.SlogOrganizationID(orgID),
		)
	}

	return DefaultCreditLimit(staffOrg, orgID, tier, activeTrial)
}

// trialCreditLimit caps each key an organization inside a trial holds, so its
// total trial exposure is this amount multiplied by len(AllKeyTypes). A trial
// is armed without verified intent and the credit-balance gate hard-stops the
// free tier only, so these key limits are its only spend ceiling.
//
// The limit binds when the row is created and nothing recreates it. AGE-3138 and
// AGE-3141 cover the two lifecycle edges that leaves wrong.
const trialCreditLimit = 50

// staffOrganizationCreditLimit caps each key the staff organization holds in
// place of its tier's limit.
const staffOrganizationCreditLimit = 500

type Provisioner interface {
	ProvisionAPIKey(ctx context.Context, orgID string, keyType KeyType) (string, error)

	// RefreshAPIKeyLimit sets the organization's monthly limit on its row,
	// which limit enforcement reads. Disabled unclassified rows fail closed;
	// classified disable causes must be removed explicitly.
	RefreshAPIKeyLimit(ctx context.Context, orgID string, keyType KeyType, limit *int) (int, error)
	AddAPIKeyDisableCause(ctx context.Context, orgID string, keyType KeyType, cause DisableCause) (DisableCauseChange, error)
	RemoveAPIKeyDisableCause(ctx context.Context, orgID string, keyType KeyType, cause DisableCause, limit *int) (int, DisableCauseChange, error)

	// DisableAPIKey adds the admin-lock cause, after which ProvisionAPIKey
	// refuses the organization with ErrPlatformKeyDisabled. An org with no
	// row of that type is a no-op.
	DisableAPIKey(ctx context.Context, orgID string, keyType KeyType) error

	GetCreditsUsed(ctx context.Context, orgID string, keyType KeyType) (float64, int, error)

	// GetKeyUsage issues GET /v1/key for the given API key and returns the
	// rounded monthly usage along with the upstream-configured monthly limit
	// already rounded to the int64 representation used by the DB. The limit is
	// nil when OpenRouter returns an unlimited key.
	GetKeyUsage(ctx context.Context, apiKey string) (used float64, limit *int64, err error)

	// GetModelUsage fetches generation usage by ID. Normal completion paths use
	// inline usage; this is only a fallback for streams closed before the final
	// usage chunk arrives. A generation is only visible under the key that made
	// it, so the caller must name the same key type the completion used.
	GetModelUsage(ctx context.Context, generationID string, orgID string, keyType KeyType) (*ModelUsage, error)

	UsageRecorder
}

// ExistingKeyLookup resolves an organization's inference credential for
// read-only surfaces, such as the command palette judge, that depend on it
// instead of Provisioner.
type ExistingKeyLookup interface {
	// LookupAPIKey returns the credential for the organization's key type, as
	// ProvisionAPIKey does: a disabled organization fails with
	// ErrPlatformKeyDisabled.
	LookupAPIKey(ctx context.Context, orgID string, keyType KeyType) (key string, ok bool, err error)
}

// DBTX is the database executor accepted by generated OpenRouter and
// organization queries. It lets a caller that already owns a session-level
// billing lock perform the associated reads and write on that same session.
type DBTX = repo.DBTX

type OpenRouter struct {
	env string

	// partition is the partition this process runs in. It selects the
	// endpoints.
	partition partition.Partition

	logger        *slog.Logger
	db            *pgxpool.Pool
	repo          *repo.Queries
	orgRepo       *orgRepo.Queries
	orClient      *guardian.HTTPClient
	featureClient *productfeatures.Client

	// staffOrg is the deployment's Speakeasy staff organization, whose keys
	// bypass the tier credit limits.
	staffOrg staff.Organization

	// federation issues short-lived access tokens for the identities this
	// process is admitted for. Inference and management reads have no other
	// credential: an identity without a policy fails with
	// ErrFederationRequired.
	federation *federation.Source

	// sharedKeyHashes holds, per key type, the hash of the shared key its
	// federated access tokens act as. OpenRouter reports that key's spend by
	// hash, which is what the usage ledger is checked against.
	sharedKeyHashes map[KeyType]string

	// usageCache caches metered monthly usage for limit enforcement on
	// federated inference, where OpenRouter enforces no per-organization
	// limit.
	usageCache *meteredUsageCache

	// now is the clock limit enforcement reads.
	now func() time.Time

	// inferenceURL is the partition's Endpoints.Inference outside of tests.
	inferenceURL string

	// managementURL is the partition's Endpoints.Management outside of tests.
	managementURL string
}

var _ Provisioner = (*OpenRouter)(nil)

// Option customizes an OpenRouter client without changing production defaults.
type Option func(*OpenRouter)

// WithFederation authenticates with short-lived access tokens obtained through
// workload identity federation, for each identity source is configured for.
//
// Inference identities are the only inference credential: usage is
// attributed to the organization through the user field every inference
// request carries. The shared key the tokens act as has no per-organization
// monthly limit, so the organization's limit and disable causes, held in its
// row, are enforced locally against the usage ledger.
//
// The management-read identity authenticates read-only management requests:
// spend analytics for the shared keys.
func WithFederation(source *federation.Source) Option {
	return func(openRouter *OpenRouter) {
		openRouter.federation = source
	}
}

// WithSharedKeyHashes names, per key type, the hash of the shared key that
// federated access tokens of that type act as. Empty hashes are ignored.
func WithSharedKeyHashes(hashes map[KeyType]string) Option {
	return func(openRouter *OpenRouter) {
		openRouter.sharedKeyHashes = make(map[KeyType]string, len(hashes))
		for keyType, hash := range hashes {
			if hash != "" {
				openRouter.sharedKeyHashes[keyType.OrDefault()] = hash
			}
		}
	}
}

// WithTestBaseURL points every OpenRouter request, inference and management
// alike, at a loopback HTTP test server.
func WithTestBaseURL(baseURL string) (Option, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse OpenRouter test base URL: %w", err)
	}

	host := parsed.Hostname()
	ip := net.ParseIP(host)
	if parsed.Scheme != "http" || parsed.Host == "" || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
		return nil, fmt.Errorf("OpenRouter test base URL must use HTTP and a loopback host")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, fmt.Errorf("OpenRouter test base URL must not contain userinfo, query, fragment, or a non-root path")
	}

	parsed.Path = ""
	return func(openRouter *OpenRouter) {
		openRouter.inferenceURL = parsed.String()
		openRouter.managementURL = parsed.String()
	}, nil
}

// New constructs the OpenRouter provisioner for a partition. p selects the
// partition's Endpoints, so it must be a value accepted by partition.Parse.
func New(logger *slog.Logger, tracerProvider trace.TracerProvider, guardianPolicy *guardian.Policy, db *pgxpool.Pool, env string, p partition.Partition, featureClient *productfeatures.Client, tracking billing.Tracker, staffOrg staff.Organization, options ...Option) *OpenRouter {
	orClient := guardianPolicy.PooledClient(guardian.WithDefaultRetryConfig())
	endpoints := EndpointsFor(p)

	openRouter := &OpenRouter{
		env:             env,
		partition:       p,
		logger:          logger.With(attr.SlogComponent("openrouter")),
		db:              db,
		repo:            repo.New(db),
		orgRepo:         orgRepo.New(db),
		orClient:        orClient,
		featureClient:   featureClient,
		staffOrg:        staffOrg,
		federation:      federation.Disabled(),
		sharedKeyHashes: nil,
		usageCache:      newMeteredUsageCache(),
		now:             time.Now,
		inferenceURL:    endpoints.Inference,
		managementURL:   endpoints.Management,
	}
	for _, option := range options {
		option(openRouter)
	}

	return openRouter
}

// inferenceIdentity maps a key type to the federated identity that pays for
// the same inference.
func inferenceIdentity(keyType KeyType) federation.Identity {
	if keyType.OrDefault() == KeyTypeInternal {
		return federation.IdentityInferenceInternal
	}
	return federation.IdentityInference
}

// federatedInferenceToken returns a short-lived access token for the
// identity matching keyType.
// The organization's row still holds its policy: an organization without one
// gets a policy-only row on first use, and one whose row carries a disable
// cause is refused with ErrPlatformKeyDisabled, exactly as its own key would
// be.
func (o *OpenRouter) federatedInferenceToken(ctx context.Context, orgID string, keyType KeyType) (string, error) {
	key, err := o.ensurePolicyRow(ctx, orgID, keyType)
	if err != nil {
		return "", o.errPolicyRow(ctx, err)
	}
	if EffectiveDisabled(key.Disabled, key.DisableCauses) {
		return "", fmt.Errorf("resolve %s key: %w", keyType, ErrPlatformKeyDisabled)
	}
	// The shared key the token acts as has no limit per organization, so the
	// organization's monthly limit is enforced here, against metered usage.
	if err := o.enforceMonthlyLimit(ctx, orgID, keyType, key.MonthlyCredits); err != nil {
		return "", err
	}

	token, err := o.federation.Token(ctx, inferenceIdentity(keyType))
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error obtaining openrouter access token").LogError(ctx, o.logger)
	}

	return token, nil
}

// managementReadBearer returns a federated read-only access token for a
// management request that only reads.
func (o *OpenRouter) managementReadBearer(ctx context.Context) (string, error) {
	if !o.federation.Configured(federation.IdentityManagementRead) {
		return "", fmt.Errorf("read OpenRouter management API: %w", ErrFederationRequired)
	}

	token, err := o.federation.Token(ctx, federation.IdentityManagementRead)
	if err != nil {
		return "", fmt.Errorf("obtain management access token: %w", err)
	}

	return token, nil
}

// ProvisionAPIKey returns the credential inference of keyType for orgID
// authenticates with: a short-lived federated access token. Organizations have
// no OpenRouter key of their own, so a process without a federation policy for
// keyType fails with ErrFederationRequired.
func (o *OpenRouter) ProvisionAPIKey(ctx context.Context, orgID string, keyType KeyType) (string, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return "", fmt.Errorf("provision openrouter key: %w", err)
	}
	if !o.federation.Configured(inferenceIdentity(keyType)) {
		return "", fmt.Errorf("resolve %s key: %w", keyType, ErrFederationRequired)
	}

	return o.federatedInferenceToken(ctx, orgID, keyType)
}

// LookupAPIKey resolves the credential exactly as ProvisionAPIKey does. A
// federated token needs no provisioned key, so ok is true whenever a token is
// returned.
func (o *OpenRouter) LookupAPIKey(ctx context.Context, orgID string, keyType KeyType) (string, bool, error) {
	token, err := o.ProvisionAPIKey(ctx, orgID, keyType)
	if err != nil {
		return "", false, err
	}
	return token, true, nil
}

func (o *OpenRouter) RefreshAPIKeyLimit(ctx context.Context, orgID string, keyType KeyType, limit *int) (int, error) {
	return o.refreshAPIKeyLimitInTx(ctx, orgID, keyType, limit, false)
}

// RefreshAPIKeyLimitWithDB is RefreshAPIKeyLimit using db for every local read
// and write. Callers holding a session advisory lock must use the same
// connection rather than acquiring a second pool connection while locked.
func (o *OpenRouter) RefreshAPIKeyLimitWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, limit *int) (int, error) {
	return o.refreshAPIKeyLimitWithLock(ctx, db, orgID, keyType, limit, false)
}

// ReinstateAPIKeyLimit refreshes a key after the owning lifecycle has removed
// its classified disable cause. It never classifies an ambiguous legacy key.
func (o *OpenRouter) ReinstateAPIKeyLimit(ctx context.Context, orgID string, keyType KeyType, limit *int) (int, error) {
	return o.refreshAPIKeyLimitInTx(ctx, orgID, keyType, limit, true)
}

// ReinstateAPIKeyLimitWithDB is ReinstateAPIKeyLimit using db for every local
// read and write. Callers holding a session advisory lock must pass that same
// connection instead of making the pool acquire a second connection.
func (o *OpenRouter) ReinstateAPIKeyLimitWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, limit *int) (int, error) {
	return o.refreshAPIKeyLimitWithLock(ctx, db, orgID, keyType, limit, true)
}

func (o *OpenRouter) refreshAPIKeyLimitInTx(ctx context.Context, orgID string, keyType KeyType, limit *int, reinstate bool) (int, error) {
	tx, err := o.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin OpenRouter key refresh: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	refreshed, err := o.refreshAPIKeyLimitWithLock(ctx, tx, orgID, keyType, limit, reinstate)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit OpenRouter key refresh: %w", err)
	}
	return refreshed, nil
}

func (o *OpenRouter) refreshAPIKeyLimitWithLock(ctx context.Context, db DBTX, orgID string, keyType KeyType, limit *int, reinstate bool) (int, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return 0, fmt.Errorf("refresh openrouter key limit: %w", err)
	}
	if err := repo.New(db).AcquireOpenRouterBillingLock(ctx, repo.AcquireOpenRouterBillingLockParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
	}); err != nil {
		return 0, fmt.Errorf("lock OpenRouter key refresh: %w", err)
	}
	return o.refreshAPIKeyLimit(ctx, db, orgID, keyType, limit, reinstate)
}

func (o *OpenRouter) refreshAPIKeyLimit(ctx context.Context, db DBTX, orgID string, keyType KeyType, limit *int, reinstate bool) (int, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return 0, fmt.Errorf("refresh openrouter key limit: %w", err)
	}
	if limit != nil && *limit <= 0 {
		return 0, errors.New("refresh openrouter key limit: monthly credits must be positive")
	}
	keyRepo := repo.New(db)
	key, err := keyRepo.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
	})
	if err != nil {
		return 0, fmt.Errorf("failed to get OpenRouter API key: %w", err)
	}

	if key.Disabled && key.DisableCauses == nil {
		return 0, fmt.Errorf("refresh OpenRouter API key limit: %w", ErrAPIKeyDisableCausesUnclassified)
	}

	if limit == nil && EffectiveDisabled(key.Disabled, key.DisableCauses) && !reinstate {
		// Generic refreshes must never undo a billing lockdown. An explicit
		// activation, re-subscription, or platform-admin enable is the only path
		// allowed to reinstate either platform key.
		return int(key.MonthlyCredits), nil
	}

	org, err := orgRepo.New(db).GetOrganizationMetadata(ctx, orgID)
	if err != nil {
		return 0, oops.E(oops.CodeUnexpected, err, "failed to get organization").LogError(ctx, o.logger)
	}
	if limit == nil && org.GramAccountType == string(billing.TierPayg) && !reinstate {
		// The row holds a PAYG customer's chosen inference cap. Generic tier
		// refreshes preserve it and the row's disabled state. Only an explicit
		// activation/re-subscription or setSpendCap operation passes a non-nil
		// limit.
		return int(key.MonthlyCredits), nil
	}

	var keyLimit int
	if limit != nil {
		keyLimit = *limit
	} else {
		keyLimit = o.defaultLimitForOrg(ctx, db, org)
	}

	// The row is the limit: limit enforcement reads it from here.
	_, err = keyRepo.UpdateOpenRouterKey(ctx, repo.UpdateOpenRouterKeyParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		MonthlyCredits: int64(keyLimit),
	})
	if err != nil {
		return 0, oops.E(oops.CodeUnexpected, err, "failed to update openrouter key").LogError(ctx, o.logger)
	}

	return keyLimit, nil
}

// DisableAPIKey is the legacy admin-lock entry point. It commits classified
// local intent before reconciling upstream and fails closed for unclassified
// legacy rows.
func (o *OpenRouter) DisableAPIKey(ctx context.Context, orgID string, keyType KeyType) error {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return fmt.Errorf("disable OpenRouter API key: %w", err)
	}

	return o.withOpenRouterKeyBillingLock(ctx, orgID, keyType, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin OpenRouter API key disable: %w", err)
		}
		defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

		if _, err := o.AddAPIKeyDisableCauseWithDB(ctx, tx, orgID, keyType, DisableCauseAdminLock); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit OpenRouter API key disable: %w", err)
		}

		return o.ReconcileAPIKeyDisabledWithDB(ctx, conn, orgID, keyType)
	})
}

// AddAPIKeyDisableCause records cause on the organization's row under the
// per-key billing lock. Recording it is what stops the organization's
// inference: no upstream key mirrors the row.
func (o *OpenRouter) AddAPIKeyDisableCause(ctx context.Context, orgID string, keyType KeyType, cause DisableCause) (DisableCauseChange, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return DisableCauseChange{}, fmt.Errorf("add OpenRouter API key disable cause: %w", err)
	}
	if err := cause.Validate(); err != nil {
		return DisableCauseChange{}, fmt.Errorf("add OpenRouter API key disable cause: %w", err)
	}

	var result DisableCauseChange
	err := o.withOpenRouterKeyBillingLock(ctx, orgID, keyType, func(conn *pgxpool.Conn) error {
		var addErr error
		result, addErr = o.AddAPIKeyDisableCauseWithDB(ctx, conn, orgID, keyType, cause)
		return addErr
	})
	if err != nil {
		return DisableCauseChange{}, err
	}
	return result, nil
}

// AddAPIKeyDisableCauseWithDB durably records cause. The caller must hold the
// established per-key billing advisory lock.
func (o *OpenRouter) AddAPIKeyDisableCauseWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, cause DisableCause) (DisableCauseChange, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return unchangedDisableCauseChange(), fmt.Errorf("add OpenRouter API key disable cause: %w", err)
	}
	if err := cause.Validate(); err != nil {
		return unchangedDisableCauseChange(), fmt.Errorf("add OpenRouter API key disable cause: %w", err)
	}

	keyRepo := repo.New(db)
	key, err := keyRepo.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(keyType)})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return unchangedDisableCauseChange(), nil
	case err != nil:
		return unchangedDisableCauseChange(), fmt.Errorf("read OpenRouter key before adding disable cause: %w", err)
	case key.DisableCauses == nil:
		return unchangedDisableCauseChange(), fmt.Errorf("cannot add OpenRouter disable cause: %w", ErrAPIKeyDisableCausesUnclassified)
	case slices.Contains(key.DisableCauses, string(cause)):
		return unchangedDisableCauseChange(), nil
	}

	accessChanged := len(key.DisableCauses) == 0
	if _, err = keyRepo.AddOpenRouterAPIKeyDisableCause(ctx, repo.AddOpenRouterAPIKeyDisableCauseParams{
		OrganizationID: orgID, KeyType: string(keyType), DisableCause: string(cause),
	}); errors.Is(err, pgx.ErrNoRows) {
		return unchangedDisableCauseChange(), errors.New("OpenRouter key changed concurrently while adding disable cause")
	} else if err != nil {
		return unchangedDisableCauseChange(), fmt.Errorf("persist OpenRouter API key disable cause: %w", err)
	}

	return DisableCauseChange{CauseChanged: true, KeyAccessChanged: accessChanged}, nil
}

// RemoveAPIKeyDisableCause removes only cause. Standalone calls serialize with
// all compliant key mutations through the established per-key billing lock.
func (o *OpenRouter) RemoveAPIKeyDisableCause(ctx context.Context, orgID string, keyType KeyType, cause DisableCause, limit *int) (int, DisableCauseChange, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return 0, unchangedDisableCauseChange(), fmt.Errorf("remove OpenRouter API key disable cause: %w", err)
	}
	if err := cause.Validate(); err != nil {
		return 0, unchangedDisableCauseChange(), fmt.Errorf("remove OpenRouter API key disable cause: %w", err)
	}
	if limit != nil && *limit <= 0 {
		return 0, unchangedDisableCauseChange(), errors.New("remove OpenRouter API key disable cause: monthly credits must be positive")
	}

	var keyLimit int
	var change DisableCauseChange
	err := o.withOpenRouterKeyBillingLock(ctx, orgID, keyType, func(conn *pgxpool.Conn) error {
		var removeErr error
		keyLimit, change, removeErr = o.removeAPIKeyDisableCauseWithDB(ctx, conn, orgID, keyType, cause, limit)
		return removeErr
	})
	if err != nil {
		return 0, unchangedDisableCauseChange(), err
	}
	return keyLimit, change, nil
}

// RemoveAPIKeyDisableCauseWithDB durably removes cause. The caller must hold
// the established per-key billing advisory lock.
func (o *OpenRouter) RemoveAPIKeyDisableCauseWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, cause DisableCause, limit *int) (int, DisableCauseChange, error) {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return 0, unchangedDisableCauseChange(), fmt.Errorf("remove OpenRouter API key disable cause: %w", err)
	}
	if err := cause.Validate(); err != nil {
		return 0, unchangedDisableCauseChange(), fmt.Errorf("remove OpenRouter API key disable cause: %w", err)
	}
	if limit != nil && *limit <= 0 {
		return 0, unchangedDisableCauseChange(), errors.New("remove OpenRouter API key disable cause: monthly credits must be positive")
	}
	return o.removeAPIKeyDisableCauseWithDB(ctx, db, orgID, keyType, cause, limit)
}

func (o *OpenRouter) removeAPIKeyDisableCauseWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, cause DisableCause, limit *int) (int, DisableCauseChange, error) {
	keyRepo := repo.New(db)
	key, err := keyRepo.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(keyType)})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, unchangedDisableCauseChange(), nil
	case err != nil:
		return 0, unchangedDisableCauseChange(), fmt.Errorf("read OpenRouter key before removing disable cause: %w", err)
	case key.DisableCauses == nil:
		return 0, unchangedDisableCauseChange(), fmt.Errorf("cannot remove OpenRouter disable cause: %w", ErrAPIKeyDisableCausesUnclassified)
	case !slices.Contains(key.DisableCauses, string(cause)):
		return int(key.MonthlyCredits), unchangedDisableCauseChange(), nil
	}

	accessChanged := true
	for _, existingCause := range key.DisableCauses {
		if existingCause != string(cause) {
			accessChanged = false
			break
		}
	}
	keyLimit := int(key.MonthlyCredits)
	limitChanged := false
	if accessChanged {
		if limit != nil {
			keyLimit = *limit
		} else if key.MonthlyCredits == 0 {
			org, orgErr := orgRepo.New(db).GetOrganizationMetadata(ctx, orgID)
			if orgErr != nil {
				return 0, unchangedDisableCauseChange(), oops.E(oops.CodeUnexpected, orgErr, "failed to get organization").LogError(ctx, o.logger)
			}
			keyLimit = o.defaultLimitForOrg(ctx, db, org)
		}
		limitChanged = int64(keyLimit) != key.MonthlyCredits
	}

	_, err = keyRepo.RemoveOpenRouterAPIKeyDisableCause(ctx, repo.RemoveOpenRouterAPIKeyDisableCauseParams{
		OrganizationID: orgID, KeyType: string(keyType), DisableCause: string(cause),
		MonthlyCredits: int64(keyLimit), UpdateMonthlyCredits: limitChanged,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, unchangedDisableCauseChange(), errors.New("OpenRouter key changed concurrently while removing disable cause")
	}
	if err != nil {
		return 0, unchangedDisableCauseChange(), fmt.Errorf("persist OpenRouter API key disable cause removal: %w", err)
	}

	return keyLimit, DisableCauseChange{CauseChanged: true, KeyAccessChanged: accessChanged}, nil
}

// ReconcileAPIKeyConversionPolicy projects both the persisted monthly limit and
// effective disabled state from committed local state. It serializes with key
// replacement and billing mutations so retries always reconcile one current key.
func (o *OpenRouter) ReconcileAPIKeyConversionPolicy(ctx context.Context, orgID string, keyType KeyType) error {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return fmt.Errorf("reconcile OpenRouter API key conversion policy: %w", err)
	}
	return o.withOpenRouterKeyBillingLock(ctx, orgID, keyType, func(conn *pgxpool.Conn) error {
		return o.reconcileAPIKeyPolicyWithDB(ctx, conn, orgID, keyType, true)
	})
}

// ReconcileAPIKeyDisabled serializes reconciliation with key replacement and
// every compliant billing mutation before reading committed desired state.
func (o *OpenRouter) ReconcileAPIKeyDisabled(ctx context.Context, orgID string, keyType KeyType) error {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return fmt.Errorf("reconcile OpenRouter API key disabled state: %w", err)
	}
	return o.withOpenRouterKeyBillingLock(ctx, orgID, keyType, func(conn *pgxpool.Conn) error {
		return o.ReconcileAPIKeyDisabledWithDB(ctx, conn, orgID, keyType)
	})
}

// ReconcileAPIKeyDisabledWithDB checks the organization's committed row. No
// upstream key mirrors it, so there is nothing to send; callers that still
// reconcile after committing a cause change keep working. The caller must hold
// the per-key billing advisory lock.
func (o *OpenRouter) ReconcileAPIKeyDisabledWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType) error {
	keyType = keyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return fmt.Errorf("reconcile OpenRouter API key disabled state: %w", err)
	}

	return o.reconcileAPIKeyPolicyWithDB(ctx, db, orgID, keyType, false)
}

// reconcileAPIKeyPolicyWithDB checks that the organization's row is
// classified. No upstream key mirrors the row, so the committed row is already
// the enforced state and there is nothing to send.
func (o *OpenRouter) reconcileAPIKeyPolicyWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType, _ bool) error {
	key, err := repo.New(db).GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read OpenRouter API key for disabled-state reconciliation: %w", err)
	case key.DisableCauses == nil:
		return fmt.Errorf("reconcile OpenRouter API key disabled state: %w", ErrAPIKeyDisableCausesUnclassified)
	}
	return nil
}

func (o *OpenRouter) withOpenRouterKeyBillingLock(ctx context.Context, orgID string, keyType KeyType, operation func(*pgxpool.Conn) error) error {
	conn, err := o.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection for OpenRouter key billing lock: %w", err)
	}
	queries := repo.New(conn)
	params := repo.AcquireOpenRouterKeyBillingLockParams{OrganizationID: orgID, KeyType: string(keyType)}
	if err := queries.AcquireOpenRouterKeyBillingLock(ctx, params); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		closeErr := conn.Hijack().Close(cleanupCtx)
		cancel()
		if closeErr != nil {
			o.logger.ErrorContext(ctx, "close connection after OpenRouter key billing lock failure", attr.SlogError(closeErr))
		}
		return fmt.Errorf("acquire OpenRouter key billing lock: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		unlocked, releaseErr := queries.ReleaseOpenRouterKeyBillingLock(cleanupCtx, repo.ReleaseOpenRouterKeyBillingLockParams(params))
		if releaseErr == nil && unlocked {
			conn.Release()
			return
		}
		if releaseErr == nil {
			releaseErr = errors.New("lock was not held by this session")
		}
		o.logger.ErrorContext(ctx, "release OpenRouter key billing lock", attr.SlogError(releaseErr))
		if closeErr := conn.Hijack().Close(cleanupCtx); closeErr != nil {
			o.logger.ErrorContext(ctx, "close connection with unreleased OpenRouter key billing lock", attr.SlogError(closeErr))
		}
	}()
	return operation(conn)
}

// DisableAPIKeyWithDB records the legacy admin lock in the caller's
// transaction. The caller must hold the per-key billing lock and reconcile
// upstream after commit.
func (o *OpenRouter) DisableAPIKeyWithDB(ctx context.Context, db DBTX, orgID string, keyType KeyType) error {
	_, err := o.AddAPIKeyDisableCauseWithDB(ctx, db, orgID, keyType, DisableCauseAdminLock)
	return err
}

type keyUsageResponse struct {
	Data struct {
		Limit        *float64 `json:"limit"`
		UsageMonthly *float64 `json:"usage_monthly"`
	} `json:"data"`
}

func (o *OpenRouter) GetCreditsUsed(ctx context.Context, orgID string, keyType KeyType) (float64, int, error) {
	// The row carries the ceiling the customer actually spends against, which
	// a raise or a tier change can move away from the policy amount.
	key, keyErr := o.repo.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(keyType.OrDefault()),
	})

	limit := 0
	if keyErr == nil {
		limit = int(key.MonthlyCredits)
	}

	if errors.Is(keyErr, pgx.ErrNoRows) {
		return 0, 0, nil // the key doesn't exist yet
	}
	if keyErr != nil {
		return 0, 0, fmt.Errorf("read openrouter key for usage: %w", keyErr)
	}

	// The usage ledger meters every platform-billed generation, whichever
	// credential sent it, so it is the organization's complete usage. An
	// organization key's own usage would miss its federated traffic.
	used, err := o.meteredMonthUsage(ctx, orgID, keyType, time.Now())
	if err != nil {
		return 0, limit, err
	}
	return used, limit, nil
}

// GetKeyUsage issues the upstream `/v1/key` call with the given API key and
// returns the rounded monthly usage along with the upstream-configured monthly
// limit already rounded to the int64 representation used by the DB. The
// returned limit is nil when OpenRouter reports an unlimited key. Callers that
// already have the key (e.g. the credits monitoring activity, which joins
// openrouter_api_keys in a single SQL query) can skip the org/key DB lookups
// in GetCreditsUsed. The call is authorized by the key itself, so it uses the
// inference host, which a region-restricted key accepts.
func (o *OpenRouter) GetKeyUsage(ctx context.Context, apiKey string) (float64, *int64, error) {
	return o.fetchKeyUsage(ctx, o.inferenceURL+"/v1/key", apiKey)
}

// fetchKeyUsage reads a key's monthly usage and limit from endpoint,
// `/v1/key` on the inference host, authorized by the key itself.
func (o *OpenRouter) fetchKeyUsage(ctx context.Context, endpoint string, bearer string) (float64, *int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		o.logger.ErrorContext(ctx, "failed to build openrouter key usage request", attr.SlogError(err))
		return 0, nil, fmt.Errorf("build key usage request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")

	resp, err := o.orClient.Do(req)
	if err != nil {
		o.logger.ErrorContext(ctx, "failed to send openrouter key usage request", attr.SlogError(err))
		return 0, nil, fmt.Errorf("send key usage request: %w", err)
	}

	defer o11y.NoLogDefer(func() error {
		return resp.Body.Close()
	})

	if resp.StatusCode != http.StatusOK {
		return 0, nil, errors.New("fetch OpenRouter key usage: " + resp.Status)
	}

	var usageResp keyUsageResponse
	if err := json.NewDecoder(resp.Body).Decode(&usageResp); err != nil {
		o.logger.ErrorContext(ctx, "failed to decode key usage response", attr.SlogError(err))
		return 0, nil, fmt.Errorf("decode key usage response: %w", err)
	}

	var creditsUsed float64
	if usageResp.Data.UsageMonthly != nil {
		creditsUsed = math.Round(*usageResp.Data.UsageMonthly*100) / 100
	}

	var limit *int64
	if usageResp.Data.Limit != nil {
		l := int64(math.Round(*usageResp.Data.Limit))
		limit = &l
	}

	return creditsUsed, limit, nil
}

// defaultLimitForOrg resolves the monthly credit ceiling an organization is
// entitled to by policy. It answers what a new row would start at today, not
// what an existing row carries: an operator raise leaves the row above this
// amount. The account type is the last
// resort, after the staff organization and the trial row.
//
// dbtx arrives from the caller because row creation runs inside a
// transaction that already holds an advisory lock and a pool connection, so it
// must read through that same transaction.
func (o *OpenRouter) defaultLimitForOrg(ctx context.Context, dbtx trialsRepo.DBTX, org orgRepo.OrganizationMetadatum) int {
	// A trial runs on the real enterprise tier, so the account type on its own
	// cannot tell a trial apart from a paying enterprise customer. A read
	// failure falls through to the account type rather than capping a paying
	// customer on a transient database error.
	limit, _ := ResolveDefaultCreditLimit(ctx, o.logger, dbtx, o.staffOrg, org.ID, billing.Tier(org.GramAccountType))
	return limit
}

type ModelUsage struct {
	TotalCost             *float64
	CacheDiscount         float64
	UpstreamInferenceCost float64
	Model                 string
	TokensPrompt          int
	TokensCompletion      int
	NativeTokensCached    int
	NativeTokensReasoning int
}

type generationResponse struct {
	Data struct {
		TotalCost             *float64 `json:"total_cost"`
		CacheDiscount         float64  `json:"cache_discount"`
		UpstreamInferenceCost float64  `json:"upstream_inference_cost"`
		Model                 string   `json:"model"`
		TokensPrompt          int      `json:"tokens_prompt"`
		TokensCompletion      int      `json:"tokens_completion"`
		NativeTokensCached    int      `json:"native_tokens_cached"`
		NativeTokensReasoning int      `json:"native_tokens_reasoning"`
	} `json:"data"`
}

func (o *OpenRouter) getGenerationDetails(ctx context.Context, generationID string, orgID string, keyType KeyType) (*generationResponse, int, error) {
	apiKey, err := o.generationLookupBearer(ctx, orgID, keyType.OrDefault())
	if err != nil {
		return nil, 0, err
	}

	req, err := http.NewRequestWithContext(ctx, "GET", o.inferenceURL+"/v1/generation", nil)
	if err != nil {
		return nil, 0, fmt.Errorf("create generation request: %w", err)
	}

	q := req.URL.Query()
	q.Set("id", generationID)
	req.URL.RawQuery = q.Encode()

	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := o.orClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("send generation request: %w", err)
	}

	defer o11y.NoLogDefer(func() error {
		return resp.Body.Close()
	})

	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("fetch generation from OpenRouter: %s", resp.Status)
	}

	var genResp generationResponse
	if err := json.NewDecoder(resp.Body).Decode(&genResp); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode generation response: %w", err)
	}

	return &genResp, resp.StatusCode, nil
}

// generationLookupBearer returns the credential a generation lookup must use.
// A generation is only visible under the key that produced it, so this is the
// federated identity of the key type the completion used.
func (o *OpenRouter) generationLookupBearer(ctx context.Context, _ string, keyType KeyType) (string, error) {
	identity := inferenceIdentity(keyType)
	if !o.federation.Configured(identity) {
		return "", fmt.Errorf("look up OpenRouter generation: %w", ErrFederationRequired)
	}

	token, err := o.federation.Token(ctx, identity)
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error obtaining openrouter access token").LogError(ctx, o.logger)
	}
	return token, nil
}

// GetModelUsage fetches generation details from OpenRouter when inline usage is
// unavailable, currently only for streams closed before the final usage chunk.
func (o *OpenRouter) GetModelUsage(ctx context.Context, generationID string, orgID string, keyType KeyType) (*ModelUsage, error) {
	var genResp *generationResponse
	var statusCode int
	var err error

	// This path is intentionally narrow: normal completions consume inline
	// usage, and only incomplete inline accounting reaches this fallback. Give
	// OpenRouter generation stats time to propagate without reviving the old
	// poll-on-every-completion behavior that produced error-log noise.
	delays := []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 8 * time.Second}
	for attempt, delay := range delays {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("context cancelled while fetching generation details: %w", ctx.Err())
			case <-time.After(delay):
			}
		}

		genResp, statusCode, err = o.getGenerationDetails(ctx, generationID, orgID, keyType)
		if err == nil {
			break
		}
		if statusCode != http.StatusNotFound || attempt == len(delays)-1 {
			break
		}
	}

	if err != nil {
		return nil, err
	}

	// A lookup without a cost leaves it unknown rather than zero, so the
	// generation is counted as unmetered instead of free.
	return &ModelUsage{
		TotalCost:             genResp.Data.TotalCost,
		CacheDiscount:         genResp.Data.CacheDiscount,
		UpstreamInferenceCost: genResp.Data.UpstreamInferenceCost,
		Model:                 genResp.Data.Model,
		TokensPrompt:          genResp.Data.TokensPrompt,
		TokensCompletion:      genResp.Data.TokensCompletion,
		NativeTokensCached:    genResp.Data.NativeTokensCached,
		NativeTokensReasoning: genResp.Data.NativeTokensReasoning,
	}, nil
}

// HasSignal reports whether the response carried a usage payload at all. The
// zero Usage is indistinguishable from one the provider omitted, so a caller
// that meters or measures tokens checks this before trusting a count.
func (u Usage) HasSignal() bool {
	return u.PromptTokens != 0 || u.CompletionTokens != 0 || u.TotalTokens != 0 ||
		u.Cost != nil || u.CostDetails != nil || u.PromptTokensDetails != nil || u.CompletionTokensDetails != nil
}

// ToModelUsage projects the inline OpenRouter usage payload into the
// billing-facing ModelUsage shape. Returns nil when the payload has no
// signal (no tokens and no cost) — e.g. an aborted stream that never
// reached the final usage chunk.
func (u Usage) ToModelUsage(model string) *ModelUsage {
	if !u.HasSignal() {
		return nil
	}

	out := &ModelUsage{
		TotalCost:             nil,
		CacheDiscount:         0,
		UpstreamInferenceCost: 0,
		Model:                 model,
		TokensPrompt:          u.PromptTokens,
		TokensCompletion:      u.CompletionTokens,
		NativeTokensCached:    0,
		NativeTokensReasoning: 0,
	}

	if u.Cost != nil {
		cost := *u.Cost
		out.TotalCost = &cost
	}
	if u.CostDetails != nil {
		out.UpstreamInferenceCost = u.CostDetails.UpstreamInferenceCost
		out.CacheDiscount = u.CostDetails.CacheDiscount
	}
	if u.PromptTokensDetails != nil {
		out.NativeTokensCached = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		out.NativeTokensReasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}
