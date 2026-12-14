package chatsessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// SessionEpochChecker checks the parent dashboard session against user-wide revocation.
type SessionEpochChecker interface {
	// SessionPredatesEpoch applies the user cutoff to the parent session issuance.
	SessionPredatesEpoch(ctx context.Context, userID, sessionID string) (bool, error)
	// CheckUserBlock rejects a user staff blocked from the platform.
	CheckUserBlock(ctx context.Context, userID string) error
}

// Manager handles chat session token lifecycle
type Manager struct {
	logger             *slog.Logger
	revokedTokensCache cache.TypedCacheObject[RevokedToken]
	db                 *pgxpool.Pool
	jwtSecret          string
	sessionEpochs      SessionEpochChecker
	authority          *authorityCache
}

// RevokedToken represents a revoked chat session token in the cache
type RevokedToken struct {
	JTI       string    `json:"jti"`
	RevokedAt time.Time `json:"revoked_at"`
}

// CacheKey returns the cache key for a revoked token
func (r RevokedToken) CacheKey() string {
	return fmt.Sprintf("chat_session_revoked:%s", r.JTI)
}

// TTL returns the TTL for the cache entry (24 hours for revoked tokens)
func (r RevokedToken) TTL() time.Duration {
	return 24 * time.Hour
}

// NewManager creates a new chat sessions manager
func NewManager(logger *slog.Logger, db *pgxpool.Pool, redisClient *redis.Client, jwtSecret string, sessionEpochs SessionEpochChecker) *Manager {
	logger = logger.With(attr.SlogComponent("chat_sessions"))

	// Budget distinct authority loads against a quarter of the shared pool,
	// with a minimum of one and cap of 16. This does not reserve connections;
	// actual production sizing and contention still need measurement.
	maxLoads := 1
	if db != nil {
		maxLoads = max(1, min(16, int(db.Config().MaxConns)/4))
	}
	m := &Manager{
		logger:             logger,
		db:                 db,
		revokedTokensCache: cache.NewTypedObjectCache[RevokedToken](logger.With(attr.SlogCacheNamespace("chat_session_revoked")), cache.NewRedisCacheAdapter(redisClient), cache.SuffixNone),
		jwtSecret:          jwtSecret,
		sessionEpochs:      sessionEpochs,
		authority:          newAuthorityCache(maxLoads),
	}
	m.authority.load = m.readAuthority
	return m
}

// RevokeToken adds a token JTI to the revoked tokens cache
func (m *Manager) RevokeToken(ctx context.Context, jti string) error {
	revokedToken := RevokedToken{
		JTI:       jti,
		RevokedAt: time.Now(),
	}

	err := m.revokedTokensCache.Store(ctx, revokedToken)
	if err != nil {
		return fmt.Errorf("store revoked token: %w", err)
	}

	return nil
}

// IsTokenRevoked checks if a token JTI is in the revoked tokens cache. A
// cache miss (no entry under that JTI) means the token is not revoked.
// Any other cache error is surfaced to the caller — never silently
// treated as "not revoked", which would fail open on Redis outages.
func (m *Manager) IsTokenRevoked(ctx context.Context, jti string) (bool, error) {
	cacheKey := fmt.Sprintf("chat_session_revoked:%s", jti)
	_, err := m.revokedTokensCache.Get(ctx, cacheKey)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			return false, nil
		}
		return false, fmt.Errorf("get revoked token: %w", err)
	}

	return true, nil
}

func (m *Manager) Authorize(ctx context.Context, token string) (context.Context, error) {
	// An earlier scheme of this request refused it as a write in the
	// read-only demo; keep that answer.
	if err := authz.PriorReadOnlyRefusal(ctx); err != nil {
		return ctx, fmt.Errorf("read-only organization: %w", err)
	}
	claims, invalidToken, err := m.ValidateToken(ctx, token)
	if invalidToken {
		return ctx, oops.E(oops.CodeUnauthorized, err, "unauthorized access")
	}
	if err != nil {
		// Not a verdict on the token — surface as a server fault rather than
		// telling the caller to re-authenticate.
		return ctx, oops.E(oops.CodeUnexpected, err, "validate chat session token").LogError(ctx, m.logger)
	}

	// Any token carrying a user, including an API key's creator, stops working
	// once staff block that user.
	if claims.UserID != "" {
		if m.sessionEpochs == nil {
			return ctx, oops.E(oops.CodeUnexpected, nil, "session epoch checker is not configured").LogError(ctx, m.logger)
		}
		if err := m.sessionEpochs.CheckUserBlock(ctx, claims.UserID); err != nil {
			return ctx, fmt.Errorf("chat session user: %w", err)
		}
	}

	// API-key tokens can carry their creator's user ID, but do not inherit a
	// dashboard session. User tokens without a session ID have unknown issuance.
	if claims.APIKeyID == "" && claims.UserID != "" {
		if m.sessionEpochs == nil {
			return ctx, oops.E(oops.CodeUnexpected, nil, "session epoch checker is not configured").LogError(ctx, m.logger)
		}

		sessionID := ""
		if claims.SessionID != nil {
			sessionID = *claims.SessionID
		}

		predates, err := m.sessionEpochs.SessionPredatesEpoch(ctx, claims.UserID, sessionID)
		if err != nil {
			return ctx, oops.E(oops.CodeUnavailable, err, "error checking session validity").LogError(ctx, m.logger)
		}
		if predates {
			return ctx, oops.C(oops.CodeUnauthorized)
		}
	}

	// Parse project ID from string to UUID
	projectID, err := uuid.Parse(claims.ProjectID)
	if err != nil {
		return ctx, fmt.Errorf("failed to parse project ID: %w", err)
	}

	if err := m.checkAuthority(ctx, claims, projectID); err != nil {
		return ctx, err
	}

	// A bounded refresh can block past JWT expiry. Never establish auth from
	// a token that expired while waiting, even if its shared authority is valid.
	if claims.ExpiresAt != nil && !time.Now().Before(claims.ExpiresAt.Time) {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	if err := ctx.Err(); err != nil {
		return ctx, fmt.Errorf("authorize chat session: %w", err)
	}

	// Set auth context from JWT claims
	externalUserID := ""
	if claims.ExternalUserID != nil {
		externalUserID = *claims.ExternalUserID
	}

	authCtx := &contextvalues.AuthContext{
		ActiveOrganizationID:  claims.OrgID,
		ProjectID:             &projectID,
		OrganizationSlug:      claims.OrganizationSlug,
		ProjectSlug:           &claims.ProjectSlug,
		UserID:                claims.UserID,
		ExternalUserID:        externalUserID,
		APIKeyID:              claims.APIKeyID,
		APIKeyName:            "",
		OrgWidePluginHooksKey: false,
		SessionID:             claims.SessionID, // When set, the authz engine loads and enforces RBAC grants for the user
		Email:                 nil,
		AccountType:           claims.AccountType,
		HasActiveSubscription: false,
		Whitelisted:           false,
		APIKeyScopes:          nil,
		IsAdmin:               false,
		SupportOrganizationID: "",
	}

	// API-key-minted chat sessions intentionally delegate the legacy key's
	// authorization profile so MCP calls retain their existing permissions. They
	// carry no direct key scopes, which lets chat access distinguish them from a
	// direct key and enforce project and owner boundaries. M2 must reject
	// principal-backed keys at token issuance or add an explicit versioned profile
	// before they can reach here.
	switch {
	case authCtx.APIKeyID != "":
		ctx = contextvalues.WithLegacyAPIKeyAuthorization(ctx, authCtx)
	case authCtx.UserID != "":
		ctx = contextvalues.WithAuthenticatedActor(
			ctx, authCtx, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		)
	default:
		ctx = contextvalues.SetAuthContext(ctx, authCtx)
	}
	if authCtx.APIKeyID == "" && authCtx.UserID != "" {
		provenance := contextvalues.ChatSessionProvenanceUnverified
		switch {
		case claims.SessionProvenance == SessionProvenanceImpersonated:
			provenance = contextvalues.ChatSessionProvenanceImpersonated
		case claims.SessionProvenance == SessionProvenanceOrdinary && claims.SessionID != nil && *claims.SessionID != "":
			provenance = contextvalues.ChatSessionProvenanceOrdinary
		}
		ctx = contextvalues.WithChatSessionProvenance(ctx, provenance)
	} else {
		ctx = contextvalues.WithChatSessionAuthorization(ctx)
	}
	// A chat session token never passes through auth.Authorize, so the
	// read-only demo's request gate runs here too.
	ctx, err = authz.GateWritableRequest(ctx)
	if err != nil {
		return ctx, fmt.Errorf("chat session in read-only organization: %w", err)
	}
	// A chat session token is bound to the project named in its claims.
	ctx = contextvalues.WithCredentialProject(ctx, projectID)
	return ctx, nil
}
