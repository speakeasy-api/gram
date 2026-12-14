package email

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
)

const (
	// DefaultOrgSendBudgetTokens bounds caller-triggered platform emails
	// (access requests, invitations, and setup-task assignments) sent by one
	// organization within DefaultSendBudgetWindow. Normal onboarding and
	// access-request activity stays well under 100 emails per trailing hour.
	DefaultOrgSendBudgetTokens = 100

	// DefaultRecipientSendBudgetTokens bounds caller-triggered platform emails
	// delivered to a single recipient address within DefaultSendBudgetWindow.
	// Legitimate invites, setup-task assignments, and admin access alerts stay
	// well under 20 emails per trailing hour per recipient.
	DefaultRecipientSendBudgetTokens = 20

	// DefaultSendBudgetWindow is the trailing sliding window for platform email
	// send budgets.
	DefaultSendBudgetWindow = time.Hour

	// DefaultIdempotencyWindow suppresses duplicate sends for the same stable
	// idempotency key for 24 hours, matching Loops' provider deduplication
	// window so deduplicated retries do not spend send budget.
	DefaultIdempotencyWindow = 24 * time.Hour

	// idempotencyClaimTTL bounds an in-flight delivery reservation so a crashed
	// sender cannot block retries indefinitely.
	idempotencyClaimTTL = 30 * time.Second

	// idempotencyPersistTimeout bounds detached Redis writes when marking a
	// send complete or releasing a failed reservation.
	idempotencyPersistTimeout = 5 * time.Second

	// maxIdempotencyClaimAttempts allows one immediate retry if a concurrent
	// reservation expires between SetNX and Get.
	maxIdempotencyClaimAttempts = 2

	defaultSendBudgetNamespace = "platform-email"
)

// ErrSendBudgetExceeded is returned when a caller-triggered platform email is
// suppressed because the organization or recipient send budget is exhausted or
// unavailable.
var ErrSendBudgetExceeded = errors.New("email: send budget exceeded")

// slidingWindowAllowScript evaluates both organization and recipient trailing
// windows atomically and commits both records only when both dimensions admit
// the send.
//
// Return codes:
//
//	0 = admitted (both keys updated)
//	1 = organization limit reached (neither key modified)
//	2 = recipient limit reached (neither key modified)
var slidingWindowAllowScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local org_limit = tonumber(ARGV[3])
local recipient_limit = tonumber(ARGV[4])
local member = ARGV[5]
local cutoff = now - window

redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', cutoff)
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', cutoff)

-- A replayed call for an already admitted member reports the admission
-- without charging again.
if redis.call('ZSCORE', KEYS[1], member) and redis.call('ZSCORE', KEYS[2], member) then
  return 0
end

if redis.call('ZCARD', KEYS[1]) >= org_limit then
  return 1
end
if redis.call('ZCARD', KEYS[2]) >= recipient_limit then
  return 2
end

redis.call('ZADD', KEYS[1], now, member)
redis.call('PEXPIRE', KEYS[1], window)
redis.call('ZADD', KEYS[2], now, member)
redis.call('PEXPIRE', KEYS[2], window)
return 0
`)

// releaseClaimScript deletes an in-flight idempotency reservation only when
// the stored value matches the caller's token.
var releaseClaimScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
`)

type orgIDContextKey struct{}

// WithOrganization attaches organizationID to ctx so the email send budget can
// charge the owning organization even outside an authenticated request context.
func WithOrganization(ctx context.Context, organizationID string) context.Context {
	return context.WithValue(ctx, orgIDContextKey{}, organizationID)
}

func organizationIDFromContext(ctx context.Context) string {
	if orgID, ok := ctx.Value(orgIDContextKey{}).(string); ok && orgID != "" {
		return orgID
	}
	if ac, ok := contextvalues.GetAuthContext(ctx); ok && ac != nil && ac.ActiveOrganizationID != "" {
		return ac.ActiveOrganizationID
	}
	return ""
}

// SendBudgetConfig configures the trailing sliding-window per-organization and
// per-recipient limits for caller-triggered platform emails.
type SendBudgetConfig struct {
	// Namespace prefixes the Redis keys used by this budget. Empty defaults to
	// "platform-email".
	Namespace string

	// OrgLimit bounds sends per organization across all budgeted templates
	// within Window.
	OrgLimit int

	// RecipientLimit bounds sends per normalized recipient address across all
	// budgeted templates within Window.
	RecipientLimit int

	// Window is the trailing sliding window over which admitted sends count.
	Window time.Duration

	// IdempotencyWindow is how long a completed stable idempotency key skips
	// budget debits and repeat dispatches. Defaults to DefaultIdempotencyWindow.
	IdempotencyWindow time.Duration

	// Now returns the current time for window evaluation. Defaults to time.Now.
	Now func() time.Time
}

// DefaultSendBudgetConfig returns the production trailing-window send budget
// configuration.
func DefaultSendBudgetConfig() SendBudgetConfig {
	return SendBudgetConfig{
		Namespace:         defaultSendBudgetNamespace,
		OrgLimit:          DefaultOrgSendBudgetTokens,
		RecipientLimit:    DefaultRecipientSendBudgetTokens,
		Window:            DefaultSendBudgetWindow,
		IdempotencyWindow: DefaultIdempotencyWindow,
		Now:               time.Now,
	}
}

// SendBudget enforces one shared trailing-window cap per organization and per
// recipient across caller-triggered platform emails (access requests,
// invitations, and setup-task assignments).
type SendBudget struct {
	client            redis.UniversalClient
	namespace         string
	orgLimit          int
	recipientLimit    int
	window            time.Duration
	idempotencyWindow time.Duration
	now               func() time.Time
}

// NewSendBudget creates a SendBudget backed by Redis.
func NewSendBudget(client redis.UniversalClient, cfg SendBudgetConfig) *SendBudget {
	if client == nil {
		return nil
	}
	namespace := cfg.Namespace
	if namespace == "" {
		namespace = defaultSendBudgetNamespace
	}
	window := cfg.Window
	if window <= 0 {
		window = DefaultSendBudgetWindow
	}
	idempotencyWindow := cfg.IdempotencyWindow
	if idempotencyWindow <= 0 {
		idempotencyWindow = DefaultIdempotencyWindow
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &SendBudget{
		client:            client,
		namespace:         namespace,
		orgLimit:          cfg.OrgLimit,
		recipientLimit:    cfg.RecipientLimit,
		window:            window,
		idempotencyWindow: idempotencyWindow,
		now:               nowFn,
	}
}

func isBudgetedTemplate(key TemplateKey) bool {
	switch key {
	case TemplateKeyAccessRequest, TemplateKeyTeamInvite, TemplateKeySetupTaskAssignment:
		return true
	default:
		return false
	}
}

func hashBudgetKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (b *SendBudget) orgKey(orgID string) string {
	return fmt.Sprintf("emailbudget:%s:org:%s", b.namespace, orgID)
}

func (b *SendBudget) recipientKey(recipient string) string {
	return fmt.Sprintf("emailbudget:%s:recipient:%s", b.namespace, hashBudgetKey(conv.NormalizeEmail(recipient)))
}

func (b *SendBudget) idempotencyKey(idempotencyKey string) string {
	return fmt.Sprintf("emailbudget:%s:idemp:%s", b.namespace, hashBudgetKey(idempotencyKey))
}

func (b *SendBudget) allow(ctx context.Context, logger *slog.Logger, recipient string, template Template) error {
	if b == nil || !isBudgetedTemplate(template.Key()) {
		return nil
	}
	if b.orgLimit <= 0 || b.recipientLimit <= 0 {
		logger.WarnContext(ctx, "platform email suppressed: invalid send budget configuration",
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: invalid budget configuration", ErrSendBudgetExceeded)
	}

	orgID := organizationIDFromContext(ctx)
	if orgID == "" {
		logger.WarnContext(ctx, "platform email suppressed: missing organization for send budget",
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: missing organization", ErrSendBudgetExceeded)
	}

	nowMs := b.now().UnixMilli()
	windowMs := b.window.Milliseconds()
	member := fmt.Sprintf("%d:%s", nowMs, uuid.NewString())
	code, err := slidingWindowAllowScript.Run(
		ctx,
		b.client,
		[]string{b.orgKey(orgID), b.recipientKey(recipient)},
		nowMs,
		windowMs,
		b.orgLimit,
		b.recipientLimit,
		member,
	).Int()
	if err != nil {
		logger.WarnContext(ctx, "platform email suppressed: send budget unavailable",
			attr.SlogError(err),
			attr.SlogOrganizationID(orgID),
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: budget unavailable", ErrSendBudgetExceeded)
	}

	switch code {
	case 0:
		return nil
	case 1:
		logger.WarnContext(ctx, "platform email suppressed: organization send budget exceeded",
			attr.SlogOrganizationID(orgID),
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: organization limit reached", ErrSendBudgetExceeded)
	case 2:
		logger.WarnContext(ctx, "platform email suppressed: recipient send budget exceeded",
			attr.SlogOrganizationID(orgID),
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: recipient limit reached", ErrSendBudgetExceeded)
	default:
		logger.WarnContext(ctx, "platform email suppressed: unexpected send budget result",
			attr.SlogOrganizationID(orgID),
			attr.SlogName(string(template.Key())),
		)
		return fmt.Errorf("%w: unexpected budget result", ErrSendBudgetExceeded)
	}
}

type idempotencyClaim struct {
	client     redis.UniversalClient
	logger     *slog.Logger
	key        string
	pendingVal string
	ttl        time.Duration
}

// claimIdempotency coordinates stable idempotency keys on budgeted templates so
// already-delivered or in-flight duplicates skip budget debits and repeat
// provider calls.
func (b *SendBudget) claimIdempotency(ctx context.Context, logger *slog.Logger, idempotencyKey string, template Template) (*idempotencyClaim, bool, error) {
	if b == nil || idempotencyKey == "" || !isBudgetedTemplate(template.Key()) {
		return nil, false, nil
	}

	redisKey := b.idempotencyKey(idempotencyKey)
	pendingVal := "pending:" + uuid.NewString()
	for range maxIdempotencyClaimAttempts {
		won, err := b.client.SetNX(ctx, redisKey, pendingVal, idempotencyClaimTTL).Result()
		if err != nil {
			logger.WarnContext(ctx, "platform email suppressed: idempotency store unavailable",
				attr.SlogError(err),
				attr.SlogName(string(template.Key())),
			)
			return nil, false, fmt.Errorf("%w: idempotency store unavailable", ErrSendBudgetExceeded)
		}
		if won {
			return &idempotencyClaim{
				client:     b.client,
				logger:     logger,
				key:        redisKey,
				pendingVal: pendingVal,
				ttl:        b.idempotencyWindow,
			}, false, nil
		}

		state, err := b.client.Get(ctx, redisKey).Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			logger.WarnContext(ctx, "platform email suppressed: idempotency state unreadable",
				attr.SlogError(err),
				attr.SlogName(string(template.Key())),
			)
			return nil, false, fmt.Errorf("%w: idempotency state unreadable", ErrSendBudgetExceeded)
		}
		if state == pendingVal {
			// A replayed SET NX stored this sender's own reservation.
			return &idempotencyClaim{
				client:     b.client,
				logger:     logger,
				key:        redisKey,
				pendingVal: pendingVal,
				ttl:        b.idempotencyWindow,
			}, false, nil
		}
		if state == "sent" || strings.HasPrefix(state, "pending:") {
			return nil, true, nil
		}
	}

	logger.WarnContext(ctx, "platform email suppressed: idempotency reservation contended",
		attr.SlogName(string(template.Key())),
	)
	return nil, false, fmt.Errorf("%w: idempotency reservation contended", ErrSendBudgetExceeded)
}

func (c *idempotencyClaim) complete(ctx context.Context) {
	if c == nil {
		return
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), idempotencyPersistTimeout)
	defer cancel()
	if err := c.client.Set(persistCtx, c.key, "sent", c.ttl).Err(); err != nil {
		c.logger.WarnContext(ctx, "mark platform email idempotency completed", attr.SlogError(err))
	}
}

func (c *idempotencyClaim) release(ctx context.Context) {
	if c == nil {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), idempotencyPersistTimeout)
	defer cancel()
	if err := releaseClaimScript.Run(releaseCtx, c.client, []string{c.key}, c.pendingVal).Err(); err != nil {
		c.logger.WarnContext(ctx, "release platform email idempotency reservation", attr.SlogError(err))
	}
}
