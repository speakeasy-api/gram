package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	"github.com/google/uuid"
	gen "github.com/speakeasy-api/gram/server/gen/auth"
	srv "github.com/speakeasy-api/gram/server/gen/http/auth/server"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/orgslug"
	authsessions "github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/emaildomain"
	envRepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/signins"

	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgcap"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/platformswitches"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/roledistribution/requests"
	"github.com/speakeasy-api/gram/server/internal/supporthandoff"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	"github.com/speakeasy-api/gram/server/internal/trials"
	trialsRepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
)

const dispositionAssistants = "assistants"

// nonceTTL is the maximum time a login nonce is valid. Nonces are one-time-use
// and deleted on consumption; this TTL is a safety net for abandoned flows.
const nonceTTL = 10 * time.Minute

const supportSessionTTL = 60 * time.Minute

// supportNonceBindingPrefix marks nonce bindings whose login consumed a support
// handoff. Ordinary bindings retain their existing wire format so callbacks
// already in flight during a deployment remain valid.
const supportNonceBindingPrefix = "support:"

// nonceBindingCookie is the name of the HttpOnly cookie that binds a login
// nonce to the browser session that initiated the OAuth flow. This prevents
// login CSRF where an attacker crafts a callback URL that logs the victim
// into the attacker's account.
const nonceBindingCookie = "gram_auth_nonce"

type nonceBindingKey struct{}

// withNonceBinding stores a nonce binding value in the context.
func withNonceBinding(ctx context.Context, binding string) context.Context {
	return context.WithValue(ctx, nonceBindingKey{}, binding)
}

// nonceBindingFromContext retrieves the nonce binding value from the context.
func nonceBindingFromContext(ctx context.Context) string {
	v, _ := ctx.Value(nonceBindingKey{}).(string)
	return v
}

// TestNonceBindingContext injects a nonce binding value into the context.
// Exported for use in tests only.
func TestNonceBindingContext(ctx context.Context, binding string) context.Context {
	return withNonceBinding(ctx, binding)
}

type authErr string

const (
	authErrCodeLookup authErr = "lookup_error"
	// authErrLinkInvalid asks the person to restart an expired or mismatched login.
	authErrLinkInvalid authErr = "signin_link_invalid"
	// authErrCanceled identifies an ordinary provider cancellation.
	authErrCanceled authErr = "signin_canceled"
	authErrInit     authErr = "init_error"
	// authErrSignInRevoked asks the user to sign in again: the identity
	// provider handed back a session whose sign-in was revoked.
	authErrSignInRevoked authErr = "sign_in_revoked"
	// authErrSelfServeDisabled tells a new user that staff turned self-serve
	// signup off, so no organization was created for them.
	authErrSelfServeDisabled authErr = "self_serve_disabled"
	// authErrPendingInvitation tells a user with a verified-domain organization
	// invitation to accept that invitation instead of creating an organization.
	authErrPendingInvitation authErr = "pending_invitation"
	// authErrOrganizationCreationLimited tells a new user that too many
	// organizations were created from their network address.
	authErrOrganizationCreationLimited authErr = "organization_creation_limited"
)

type AuthConfigurations struct {
	PartnerPromotionCodeResolver PartnerPromotionCodeResolver

	IDPBaseURL        string
	GramServerURL     string
	SignInRedirectURL string
	Environment       string

	// NewOrganizationDefaultHost is recorded as the default host of
	// organizations this service creates. Null records none.
	NewOrganizationDefaultHost pgtype.Text

	// OrgHosts resolves the dashboard URL of the active organization's default
	// host. Nil leaves the dashboard on whichever host it was loaded from.
	OrgHosts *orghost.Resolver
}

// Service for gram dashboard authentication endpoints

type AssistantsSubscriptionCancelScheduler interface {
	ScheduleCancelAssistantsSubscription(ctx context.Context, subscriptionID string) error
}

// AudienceEnroller adds an accepted user to the mailing audience on a
// best-effort basis.
type AudienceEnroller interface {
	AddToAudience(ctx context.Context, recipient, userID string)
}

type Service struct {
	partnerPromotionCodeResolver PartnerPromotionCodeResolver

	tracer               trace.Tracer
	logger               *slog.Logger
	db                   *pgxpool.Pool
	sessions             *authsessions.Manager
	identity             *identity.Resolver
	cfg                  AuthConfigurations
	authz                *authz.Engine
	billing              billing.Repository
	cancelSubsScheduler  AssistantsSubscriptionCancelScheduler
	posthog              *posthog.Posthog
	growth               *growthsignals.Emitter
	nonceStore           cache.Cache
	supportHandoffs      *supporthandoff.Store
	supportHandoffIssuer *supporthandoff.Issuer
	projectsRepo         *projectsRepo.Queries
	envRepo              *envRepo.Queries
	orgRepo              *orgRepo.Queries
	authzProvisioner     *authz.Provisioner
	organizationSeeder   OrganizationFeatureSeeder
	newOrgSeeder         OrganizationFeatureSeeder
	newOrgIssuer         OrganizationIssuerProvisioner
	trialBundleSeeder    EnterpriseTrialBundleSeeder
	auditLogger          *audit.Logger
	trialNotifier        trialemails.Notifier
	transferManager      *authsessions.TransferManager
	tokens               signins.TokenRevoker
	deliverer            *signins.Deliverer
	orgCreations         *orgprovision.CreationRecorder
	audience             AudienceEnroller
	loginLimiter         *ratelimit.Limiter

	// orgCreationLimiter limits self-serve organization creation per caller
	// address. Nil limits nothing.
	orgCreationLimiter *ratelimit.Limiter

	// siteOrigin is the dashboard's "scheme://host", derived from
	// cfg.SignInRedirectURL. It is the one absolute origin a post-login redirect
	// target is allowed to name.
	siteOrigin string
}

var _ gen.Service = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *authsessions.Manager,
	identityResolver *identity.Resolver,
	cfg AuthConfigurations,
	authzEngine *authz.Engine,
	billingRepo billing.Repository,
	cancelSubsScheduler AssistantsSubscriptionCancelScheduler,
	posthogClient *posthog.Posthog,
	growthEmitter *growthsignals.Emitter,
	nonceStore cache.Cache,
	authzProvisioner *authz.Provisioner,
	organizationSeeder OrganizationFeatureSeeder,
	newOrgSeeder OrganizationFeatureSeeder,
	newOrgIssuer OrganizationIssuerProvisioner,
	trialBundleSeeder EnterpriseTrialBundleSeeder,
	auditLogger *audit.Logger,
	trialNotifier trialemails.Notifier,
) *Service {
	logger = logger.With(attr.SlogComponent("auth"))
	if trialNotifier == nil {
		trialNotifier = trialemails.NoopNotifier{}
	}

	supportHandoffs := supporthandoff.NewStore(nonceStore)

	return &Service{
		partnerPromotionCodeResolver: cfg.PartnerPromotionCodeResolver,

		tracer:               tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/auth"),
		logger:               logger,
		db:                   db,
		sessions:             sessions,
		identity:             identityResolver,
		cfg:                  cfg,
		authz:                authzEngine,
		billing:              billingRepo,
		cancelSubsScheduler:  cancelSubsScheduler,
		posthog:              posthogClient,
		growth:               growthEmitter,
		nonceStore:           nonceStore,
		supportHandoffs:      supportHandoffs,
		supportHandoffIssuer: supporthandoff.NewIssuer(supportHandoffs),
		projectsRepo:         projectsRepo.New(db),
		envRepo:              envRepo.New(db),
		orgRepo:              orgRepo.New(db),
		authzProvisioner:     authzProvisioner,
		organizationSeeder:   organizationSeeder,
		newOrgSeeder:         newOrgSeeder,
		newOrgIssuer:         newOrgIssuer,
		trialBundleSeeder:    trialBundleSeeder,
		auditLogger:          auditLogger,
		trialNotifier:        trialNotifier,
		transferManager:      authsessions.NewTransferManager(nonceStore),
		tokens:               nil,
		deliverer:            signins.NewDeliverer(logger, noop.NewMeterProvider(), db, nil, sessions, sessions),
		orgCreations:         nil,
		audience:             nil,
		loginLimiter:         nil,
		orgCreationLimiter:   nil,
		siteOrigin:           parseSiteOrigin(cfg.SignInRedirectURL),
	}
}

// SetOrganizationCreationRecorder wires the counter for organizations this
// service creates. Unset records none.
func (s *Service) SetOrganizationCreationRecorder(recorder *orgprovision.CreationRecorder) {
	s.orgCreations = recorder
}

// SetOrganizationCreationLimiter limits self-serve organization creation per
// caller address. Unset limits nothing.
func (s *Service) SetOrganizationCreationLimiter(limiter *ratelimit.Limiter) {
	s.orgCreationLimiter = limiter
}

// SetAudienceEnroller attaches the best-effort mailing audience enroller called
// after a pending organization invitation is accepted during sign-in.
func (s *Service) SetAudienceEnroller(enroller AudienceEnroller) {
	s.audience = enroller
}

func FormSignInRedirectURL(siteURL string) string {
	return siteURL
}

func Attach(mux goahttp.Muxer, service *Service) {
	o11y.AttachHandler(mux, http.MethodPost, "/rpc/auth.startSupportSession", oops.ErrHandle(service.logger, service.handleStartSupportSession).ServeHTTP)

	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	server := srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)

	// Wrap Login handler: generate a random binding token, set it as an
	// HttpOnly cookie, and inject it into the context so Login() can store
	// it alongside the nonce in Redis.
	server.Login = loginNonceBindingMiddleware(service.cfg.Environment)(server.Login)

	// Charge the caller's address before the binding cookie or any nonce write.
	server.Login = service.limitLogin(server.Login)

	// Wrap Callback handler: read the binding cookie and inject it into the
	// context so validateAuthNonce() can verify it.
	server.Callback = callbackNonceBindingMiddleware(server.Callback)

	// Wrap Logout handler: have the browser drop the origin's cookies and
	// client-side storage once the session has been invalidated server-side.
	server.Logout = middleware.ClearSiteDataOnLogout(server.Logout)

	// Wrap TransferIn: give it the browser's per-transfer nonce cookies, whose
	// names Goa cannot know ahead of the request.
	server.TransferIn = transferCookieMiddleware(server.TransferIn)

	// Wrap Register: let a rate-limit refusal set Retry-After, which Goa's
	// error encoding cannot carry.
	server.Register = ratelimit.WithRetryAfterHeader(server.Register)

	srv.Mount(mux, server)
}

// loginNonceBindingMiddleware generates a random nonce-binding token, sets it
// as an HttpOnly/SameSite cookie, and stores it in the request context.
func loginNonceBindingMiddleware(env string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			binding, err := generateNonce()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}

			//nolint:exhaustruct_v5 // we only desire these fields and dont want to accidentally change behavior with some unexpected zero value
			http.SetCookie(w, &http.Cookie{
				Name:     nonceBindingCookie,
				Value:    binding,
				MaxAge:   int(nonceTTL.Seconds()),
				Path:     "/",
				Secure:   env != "local",
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
			})

			ctx := withNonceBinding(r.Context(), binding)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// callbackNonceBindingMiddleware reads the nonce-binding cookie and injects its
// value into the request context for validateAuthNonce to verify.
func callbackNonceBindingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var binding string
		if c, err := r.Cookie(nonceBindingCookie); err == nil {
			binding = c.Value
		}

		// Clear the cookie regardless of outcome — it's single-use.
		//nolint:exhaustruct_v5 // we only desire these fields and dont want to accidentally change behavior with some unexpected zero value
		http.SetCookie(w, &http.Cookie{
			Name:     nonceBindingCookie,
			Value:    "",
			MaxAge:   -1,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})

		ctx := withNonceBinding(r.Context(), binding)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	ctx, err := s.sessions.Authenticate(ctx, key)
	if err != nil {
		return ctx, err
	}
	ctx, err = s.authz.PrepareContext(ctx)
	if err != nil {
		// Keep a refusal (a disabled organization, a blocked user) as the
		// caller's 401 or 403 rather than reporting it as a server error.
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code != oops.CodeUnexpected {
			return ctx, fmt.Errorf("session admission: %w", err)
		}
		return ctx, oops.E(oops.CodeUnexpected, err, "load access grants").LogError(ctx, s.logger)
	}
	return ctx, nil
}

func (s *Service) Callback(ctx context.Context, payload *gen.CallbackPayload) (res *gen.CallbackResult, err error) {
	logger := s.logger
	var intent *signupIntent

	redirectWithError := func(code authErr, err error) (*gen.CallbackResult, error) {
		if intent != nil && intent.PartnerCode != "" {
			return s.redirectPartnerSignupError(ctx, payload, code, err, intent)
		}
		if code == authErrSelfServeDisabled || code == authErrOrganizationCreationLimited {
			logger.WarnContext(ctx, "signin refused", attr.SlogError(err), attr.SlogReason(string(code)))
		} else {
			logger.ErrorContext(ctx, "signin error", attr.SlogError(err), attr.SlogReason(string(code)))
		}
		return &gen.CallbackResult{
			Location:      s.platformHostURL(ctx, s.cfg.SignInRedirectURL) + "?" + url.Values{"signin_error": {string(code)}}.Encode(),
			SessionToken:  "",
			SessionCookie: "",
		}, nil
	}

	stateProvided := conv.PtrValOr(payload.State, "") != ""
	supportExpected := false
	if stateProvided {
		supportExpected, err = s.validateAuthNonce(ctx, payload)
		if err != nil {
			return redirectWithError(authErrLinkInvalid, err)
		}
	}

	// Consume the signup intent on every path, not only the zero-org one, so a
	// returning user who happens to carry one does not leave a key behind for
	// its full TTL. Absence is normal — an ordinary login has none.
	if state := decodeStateParam(payload); state != nil && state.Nonce != "" {
		var stored signupIntent
		err := s.nonceStore.GetAndDelete(ctx, signupIntentKey(state.Nonce), &stored)
		switch {
		case err == nil:
			intent = &stored
		case errors.Is(err, redisCache.ErrCacheMiss):
			// Ordinary login. Nothing to do.
		default:
			// Fail closed: losing a partner intent must not silently start a
			// normal enterprise trial instead.
			return redirectWithError(authErrInit, errors.New("signup intent is unavailable"))
		}
	}

	var supportLogin *supportIntent
	if state := decodeStateParam(payload); state != nil && state.Nonce != "" {
		var stored supportIntent
		err := s.nonceStore.GetAndDelete(ctx, supportIntentKey(state.Nonce), &stored)
		switch {
		case err == nil:
			supportLogin = &stored
		case errors.Is(err, redisCache.ErrCacheMiss):
		default:
			return redirectWithError(authErrInit, fmt.Errorf("consume support login intent: %w", err))
		}
	}
	// Best effort, unlike the signup intent: missing attribution only costs a
	// campaign breakdown, so it never fails the login.
	var attribution *identity.SignupAttribution
	if state := decodeStateParam(payload); state != nil && state.Nonce != "" {
		var stored identity.SignupAttribution
		err := s.nonceStore.GetAndDelete(ctx, signupAttributionKey(state.Nonce), &stored)
		switch {
		case err == nil:
			attribution = &stored
		case errors.Is(err, redisCache.ErrCacheMiss):
		default:
			logger.WarnContext(ctx, "signup attribution is unavailable", attr.SlogError(err))
		}
	}

	if supportExpected != (supportLogin != nil) {
		return redirectWithError(authErrInit, errors.New("support login intent does not match login nonce"))
	}
	if supportLogin != nil && supportLogin.OrganizationID == "" {
		return redirectWithError(authErrInit, errors.New("support login intent is missing an organization"))
	}

	if conv.PtrValOr(payload.Error, "") == oautherr.CodeAccessDenied {
		return redirectWithError(authErrCanceled, errors.New("sign-in was canceled"))
	}
	if conv.PtrValOr(payload.Code, "") == "" {
		return redirectWithError(authErrLinkInvalid, errors.New("code is required"))
	}

	// Taken before the exchange so a revocation that lands meanwhile wins.
	authenticatedAt := time.Now()
	idpUser, err := s.identity.ExchangeCodeForTokens(ctx, *payload.Code)
	if err != nil {
		if errors.Is(err, identity.ErrCodeRejected) {
			return redirectWithError(authErrLinkInvalid, err)
		}
		return redirectWithError(authErrCodeLookup, err)
	}
	if !stateProvided && idpUser.ImpersonatorEmail() == "" {
		return redirectWithError(authErrCodeLookup, errors.New("missing or invalid state parameter"))
	}

	if ie := idpUser.ImpersonatorEmail(); ie != "" {
		logger = logger.With(attr.SlogAuthImpersonatorEmail(ie))
		logger.InfoContext(ctx, "impersonating user")
		trace.SpanFromContext(ctx).SetAttributes(attr.AuthImpersonatorEmail(ie))
	}

	// Only a server-issued handoff may establish trusted support state. Legacy
	// browser-controlled override cookies and headers have no authority.
	supportOrgID := ""
	if supportLogin != nil {
		supportOrgID = supportLogin.OrganizationID
	}

	login, err := s.identity.CompleteIDPLogin(ctx, idpUser, identity.IDPLoginOptions{
		SkipMembershipSync: supportOrgID != "",
		Attribution:        attribution,
	})
	if errors.Is(err, identity.ErrUserBlocked) {
		// The generic login failure, so the page does not reveal the block.
		userblock.LogRefusal(ctx, s.logger, "dashboard_login", idpUser.Sub)
		return redirectWithError(authErrInit, err)
	}
	if err != nil {
		return redirectWithError(authErrInit, err)
	}
	userID := login.UserID
	userInfo := login.UserInfo

	sessionID, err := authsessions.NewSessionID()
	if err != nil {
		return redirectWithError(authErrInit, err)
	}
	session := authsessions.Session{
		SessionID:             sessionID,
		UserID:                userID,
		ActiveOrganizationID:  "",
		WorkOSSessionID:       idpUser.WorkOSSessionID,
		ImpersonatorEmail:     idpUser.ImpersonatorEmail(),
		SupportOrganizationID: "",
		SupportExpiresAt:      time.Time{},
	}
	recorded := signins.RecordExchange(ctx, logger, s.db, signins.ExchangeParams{
		Flow:                   signins.FlowDashboard,
		WorkOSOrganizationID:   idpUser.OrganizationID,
		ExpectedOrganizationID: "",
		UserID:                 userID,
		WorkOSSessionID:        idpUser.WorkOSSessionID,
		AuthenticationMethod:   idpUser.AuthenticationMethod,
		Evidence: signins.Evidence{
			HostedDomain:        idpUser.Evidence.HostedDomain,
			HostedDomainChecked: idpUser.Evidence.HostedDomainChecked,
			TenantID:            idpUser.Evidence.TenantID,
			VerifiedEmail:       idpUser.Evidence.VerifiedEmail,
			IDPAuthenticatedAt:  idpUser.Evidence.AuthenticatedAt,
		},
		Impersonated:    idpUser.ImpersonatorEmail() != "",
		AuthenticatedAt: authenticatedAt,
	})
	if recorded.Failed && recorded.OrganizationID != "" && s.sessions.SignInEnforced(ctx, recorded.OrganizationID) {
		// Enforcement needs every new session linked; an unlinked one could
		// never be reached by a later revocation.
		return redirectWithError(authErrInit, errors.New("sign-in could not be recorded"))
	}
	if recorded.Revoked {
		s.deliverer.DeliverNow(ctx, []string{recorded.OrganizationID}, recorded.DeliveryIDs)
	}
	if recorded.Revoked && s.sessions.SignInEnforced(ctx, recorded.OrganizationID) {
		// No dashboard session from a revoked sign-in. Ending the WorkOS
		// session makes the next login authenticate afresh.
		s.endRevokedWorkOSSession(ctx, logger, idpUser.WorkOSSessionID)
		return redirectWithError(authErrSignInRevoked, errors.New("identity provider session belongs to a revoked sign-in"))
	}

	if supportOrgID != "" {
		isAdmin, err := s.sessions.IsPlatformAdmin(ctx, userID)
		if err != nil {
			return redirectWithError(authErrInit, err)
		}
		if !isAdmin {
			return redirectWithError(authErrInit, errors.New("organization support access requires a platform admin"))
		}
		orgMetadata, err := s.orgRepo.GetOrganizationMetadata(ctx, supportOrgID)
		if err != nil {
			return redirectWithError(authErrInit, errors.New("organization support target not found"))
		}
		if orgMetadata.DisabledAt.Valid {
			return redirectWithError(authErrInit, errors.New("organization support target is disabled"))
		}
		session.ActiveOrganizationID = supportOrgID
		session.SupportOrganizationID = supportOrgID
		session.SupportExpiresAt = time.Now().Add(supportSessionTTL)
		if err := s.sessions.StoreSessionIssuedAt(ctx, session, authenticatedAt); err != nil {
			return redirectWithError(authErrInit, err)
		}
		return &gen.CallbackResult{
			Location:      s.callbackRedirectURL(ctx, payload),
			SessionToken:  session.SessionID,
			SessionCookie: session.SessionID,
		}, nil
	}

	if len(userInfo.Organizations) == 0 {
		// Signup: the user typed a company name before authenticating. Create
		// the org now so they land in the product instead of a second form.
		// A user-typed name beats a generated one, so this wins over the
		// assistants disposition below.
		if intent != nil && intent.OrgName != "" {
			org, err := s.provisionOrgForUser(ctx, userID, intent.OrgName, orgProvisionOptions{
				StripePromotionCodeID: "",
				Whitelisted:           true,
				ProvisionTrial:        intent.PartnerCode == "",
				PartnerCode:           intent.PartnerCode,
				ActorEmail:            userInfo.Email,
				CreationSource:        orgprovision.SourceSignup,
			})
			if errors.Is(err, ErrSelfServeDisabled) {
				return s.redirectPartnerSignupError(ctx, payload, authErrSelfServeDisabled, err, intent)
			}
			if errors.Is(err, ErrUserHasPendingInvitation) {
				return s.redirectPartnerSignupError(ctx, payload, authErrPendingInvitation, err, intent)
			}
			if _, limited := errors.AsType[*ratelimit.LimitedError](err); limited {
				return s.redirectPartnerSignupError(ctx, payload, authErrOrganizationCreationLimited, err, intent)
			}
			if err != nil {
				return s.redirectPartnerSignupError(ctx, payload, authErrInit, err, intent)
			}

			partnerSignup, err := s.hasPartnerSignup(ctx, org.ID)
			if err != nil {
				return s.redirectPartnerSignupError(ctx, payload, authErrInit, err, intent)
			}

			session.ActiveOrganizationID = org.ID
			if err := s.sessions.StoreSessionIssuedAt(ctx, session, authenticatedAt); err != nil {
				return s.redirectPartnerSignupError(ctx, payload, authErrInit, err, intent)
			}

			if err := s.notifySignupTrialStarted(ctx, org.ID, partnerSignup); err != nil {
				logger.ErrorContext(ctx, "failed to notify trial started", attr.SlogError(err), attr.SlogOrganizationID(org.ID), attr.SlogUserID(userID))
			}

			s.captureSignupTelemetry(ctx, userInfo.Email, intent.OrgName, org, createdViaSignup, nil, attribution)

			return &gen.CallbackResult{
				Location:      s.signupDestination(ctx, payload, org, partnerSignup),
				SessionToken:  session.SessionID,
				SessionCookie: session.SessionID,
			}, nil
		}

		if s.dispositionFromState(payload) == dispositionAssistants && (intent == nil || intent.PartnerCode == "") {
			location, err := s.autoProvisionForAssistants(ctx, userInfo, &session, authenticatedAt)
			if errors.Is(err, ErrSelfServeDisabled) {
				return redirectWithError(authErrSelfServeDisabled, err)
			}
			if errors.Is(err, ErrUserHasPendingInvitation) {
				return redirectWithError(authErrPendingInvitation, err)
			}
			if _, limited := errors.AsType[*ratelimit.LimitedError](err); limited {
				// Keep the destination, so signing in again after the refill
				// still reaches assistants provisioning.
				result, err := redirectWithError(authErrOrganizationCreationLimited, err)
				if dest := s.destinationFromState(payload); dest != "" && result != nil {
					result.Location += "&" + url.Values{"redirect": {dest}}.Encode()
				}
				return result, err
			}
			if err != nil {
				return redirectWithError(authErrInit, err)
			}
			return &gen.CallbackResult{
				Location:      location,
				SessionToken:  session.SessionID,
				SessionCookie: session.SessionID,
			}, nil
		}

		if err := s.sessions.StoreSessionIssuedAt(ctx, session, authenticatedAt); err != nil {
			return redirectWithError(authErrInit, err)
		}

		return &gen.CallbackResult{
			Location:      s.signupRegisterDestination(ctx, payload, intent),
			SessionToken:  session.SessionID,
			SessionCookie: session.SessionID,
		}, nil
	}

	// Redirects may select only one of the user's memberships. They are never
	// authority for a platform admin to enter a foreign organization.
	activeOrgID := userInfo.Organizations[0].ID
	activeOrgSelected := false
	if org, ok := s.activeOrganizationFromState(payload, userInfo.Organizations); ok {
		activeOrgID = org.ID
		activeOrgSelected = true
	}

	// Finally honor the org selected in the IDP auth flow when it is a membership.
	if !activeOrgSelected && idpUser.OrganizationID != "" {
		if org, ok := activeOrganizationFromWorkOSID(idpUser.OrganizationID, userInfo.Organizations); ok {
			activeOrgID = org.ID
		}
	}

	orgMetadata, err := s.orgRepo.GetOrganizationMetadata(ctx, activeOrgID)
	if err != nil {
		return redirectWithError(authErrInit, err)
	}

	if orgMetadata.DisabledAt.Valid {
		return redirectWithError(authErrInit, errors.New("this organization is disabled, please reach out to support@speakeasy.com for more information"))
	}

	if login.Reactivated && intent != nil && intent.OrgName != "" {
		activeOrgID, orgMetadata, err = s.applySignupWhitelist(ctx, userInfo.Organizations, activeOrgID, orgMetadata)
		if err != nil {
			return s.redirectPartnerSignupError(ctx, payload, authErrInit, err, intent)
		}
	}

	partnerBilling := false
	if intent != nil && intent.PartnerCode != "" {
		partnerBilling, err = s.hasPartnerSignup(ctx, activeOrgID)
		if err != nil {
			return s.redirectPartnerSignupError(ctx, payload, authErrInit, err, intent)
		}
	}

	// An organization mirrored from an identity-provider membership never takes
	// the zero-organization signup path, which is the only other place a
	// self-serve trial is armed. Grant that trial here, before the session is
	// stored, so the first authenticated request already sees it.
	workosOrgID := ""
	if orgMetadata.WorkosID.Valid {
		workosOrgID = orgMetadata.WorkosID.String
	}
	// An impersonated session is a staff operator wearing the customer's
	// identity. Starting a trial from it would bill the customer and record
	// the customer as the actor.
	var trialArmed bool
	if idpUser.ImpersonatorEmail() == "" && !s.selfServeDisabled(ctx) {
		var armErr error
		orgMetadata, trialArmed, armErr = s.armSelfServeTrialForExistingOrganization(ctx, orgMetadata, userID, userInfo.Email, membershipRoleForOrg(login.MembershipRoles, workosOrgID))
		if armErr != nil {
			// The arming transaction rolls back, so the organization is unchanged.
			// Login still completes: a seeding or trial write must not turn into a
			// sign-in error for an account that already has an organization.
			logger.ErrorContext(ctx, "self-serve trial was not armed; login continues",
				attr.SlogError(armErr),
				attr.SlogOrganizationID(orgMetadata.ID),
				attr.SlogUserID(userID),
			)
			trialArmed = false
		}
	}
	if trialArmed {
		if err := s.trialNotifier.TrialStarted(ctx, orgMetadata.ID); err != nil {
			logger.ErrorContext(ctx, "failed to notify trial started", attr.SlogError(err), attr.SlogOrganizationID(orgMetadata.ID), attr.SlogUserID(userID))
		}
	}

	session.ActiveOrganizationID = activeOrgID
	if err := s.sessions.StoreSessionIssuedAt(ctx, session, authenticatedAt); err != nil {
		return redirectWithError(authErrInit, err)
	}
	if inviteeEmail := conv.NormalizeEmail(userInfo.Email); inviteeEmail != "" {
		if err := s.acceptPendingInvitationForMember(ctx, activeOrgID, inviteeEmail, userID, idpUser.Sub); err != nil {
			logger.WarnContext(ctx, "failed to accept pending invite after login",
				attr.SlogError(err),
				attr.SlogOrganizationID(activeOrgID),
				attr.SlogAuthUserEmail(inviteeEmail),
			)
		}
	}

	location := s.callbackRedirectURL(ctx, payload)
	if partnerBilling {
		location = s.signupDestination(ctx, payload, orgMetadata, partnerBilling)
	}

	// An organization that lives on another platform host gets this session
	// handed over there, landing on the same destination. The session is
	// stored above and its cookie is set on this same response, so
	// transferOut on this host finds it. Impersonation sessions stay on the
	// host that started them.
	if idpUser.ImpersonatorEmail() == "" {
		destination, movable := s.organizationDestination(payload, orgMetadata.Slug)
		if partnerBilling {
			destination, movable = "/"+url.PathEscape(orgMetadata.Slug)+"/billing", true
		}
		if move, ok := s.organizationHostMove(ctx, orgMetadata.DefaultHost); ok && movable {
			return &gen.CallbackResult{
				Location:      move.transferURL(destination),
				SessionToken:  session.SessionID,
				SessionCookie: session.SessionID,
			}, nil
		}
	}

	return &gen.CallbackResult{
		Location:      location,
		SessionToken:  session.SessionID,
		SessionCookie: session.SessionID,
	}, nil
}

// organizationDestination is the post-login destination to carry to another
// host for the organization with slug orgSlug: the sanitized destination from
// state when it names that organization, and the organization's root when
// there is none. Naming the organization means that if the transfer falls
// back to a login on that host, the login selects the same organization and
// does not move the browser again.
//
// ok is false for any other destination, and the login stays on this host.
// Those are hand-offs that must finish where they started, such as the CLI
// login ("/?from_cli=true&cli_callback_url=…") or pages that keep a token in
// this host's session storage, and destinations naming an organization the
// login did not select. The dashboard moves the browser later if it needs to.
func (s *Service) organizationDestination(payload *gen.CallbackPayload, orgSlug string) (string, bool) {
	destination := s.destinationFromState(payload)
	if destination == "" {
		return "/" + url.PathEscape(orgSlug), true
	}
	if s.organizationSlugFromDestinationURL(destination) != orgSlug {
		return "", false
	}
	return destination, true
}

func (s *Service) acceptPendingInvitationForMember(ctx context.Context, organizationID, inviteeEmail, gramUserID, workosUserID string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin login invite acceptance transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	qtx := orgRepo.New(tx)
	if workosUserID != "" {
		if err := qtx.LockOrganizationWorkOSUserMembership(ctx, orgRepo.LockOrganizationWorkOSUserMembershipParams{
			OrganizationID: organizationID,
			WorkosUserID:   workosUserID,
		}); err != nil {
			return fmt.Errorf("lock organization workos user membership: %w", err)
		}
	}
	if err := qtx.LockOrganizationUserMembership(ctx, orgRepo.LockOrganizationUserMembershipParams{
		OrganizationID: organizationID,
		UserID:         gramUserID,
	}); err != nil {
		return fmt.Errorf("lock organization user membership: %w", err)
	}

	if _, err := qtx.GetOrganizationUserRelationship(ctx, orgRepo.GetOrganizationUserRelationshipParams{
		OrganizationID: organizationID,
		UserID:         conv.ToPGText(gramUserID),
	}); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("get active organization relationship: %w", err)
	}

	invite, err := qtx.AcceptPendingInvitationForMember(ctx, orgRepo.AcceptPendingInvitationForMemberParams{
		OrganizationID: organizationID,
		Email:          inviteeEmail,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("accept pending invitation: %w", err)
	}

	if invite.RoleSlug.Valid {
		if workosUserID == "" {
			return errors.New("cannot sync invite role without WorkOS user id")
		}

		orgMetadata, err := qtx.GetOrganizationMetadata(ctx, invite.OrganizationID)
		if err != nil {
			return fmt.Errorf("get invite organization metadata: %w", err)
		}
		var workosMembershipID string
		if orgMetadata.WorkosID.Valid && orgMetadata.WorkosID.String != "" {
			membershipID, err := s.identity.UpdateOrganizationMembershipRole(ctx, workosUserID, orgMetadata.WorkosID.String, invite.RoleSlug.String)
			if err != nil {
				return fmt.Errorf("update WorkOS membership role: %w", err)
			}
			workosMembershipID = membershipID
		}

		if workosMembershipID != "" {
			if err := qtx.RecordWorkOSMembershipOnActiveRelationship(ctx, orgRepo.RecordWorkOSMembershipOnActiveRelationshipParams{
				OrganizationID:     invite.OrganizationID,
				UserID:             conv.ToPGText(gramUserID),
				WorkosUserID:       conv.ToPGText(workosUserID),
				WorkosMembershipID: conv.ToPGText(workosMembershipID),
			}); err != nil {
				return fmt.Errorf("record invite workos membership: %w", err)
			}
		}

		if err := qtx.SyncUserOrganizationRoleAssignments(ctx, orgRepo.SyncUserOrganizationRoleAssignmentsParams{
			OrganizationID:     invite.OrganizationID,
			WorkosUserID:       workosUserID,
			WorkosRoleSlugs:    []string{invite.RoleSlug.String},
			UserID:             conv.ToPGText(gramUserID),
			WorkosMembershipID: conv.ToPGText(workosMembershipID),
			WorkosUpdatedAt:    pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
			WorkosLastEventID:  pgtype.Text{String: "", Valid: false},
		}); err != nil {
			return fmt.Errorf("sync invite role assignments: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit login invite acceptance transaction: %w", err)
	}

	cacheErr := s.sessions.InvalidateUserInfoCache(ctx, gramUserID)

	// Membership acceptance and role sync have persisted, so best-effort
	// audience enrollment runs independently of user-info cache invalidation.
	if s.audience != nil {
		s.audience.AddToAudience(ctx, inviteeEmail, gramUserID)
	}
	if cacheErr != nil {
		return fmt.Errorf("invalidate user info cache: %w", cacheErr)
	}

	// Reported only once the membership is durable. An invitation that was
	// accepted but whose role sync failed has not produced a member yet, and
	// the early returns above leave before this point.
	s.growth.Emit(ctx, growthsignals.ActivityEvent{
		Activity:       growthsignals.ActivityMemberJoinedOrganization,
		OrganizationID: invite.OrganizationID,
		ProjectID:      uuid.Nil,
		ActorID:        gramUserID,
		ActorType:      urn.PrincipalTypeUser,
		ActorEmail:     inviteeEmail,
		ActorName:      "",
		SubjectName:    inviteeEmail,
		ActingSurface:  "",
		AuditAction:    "",
		DashboardURL:   "",
		Extra:          map[string]string{growthsignals.PropertyRole: conv.FromPGTextOrEmpty[string](invite.RoleSlug)},
	})

	return nil
}

func (s *Service) StartSupportSession(ctx context.Context, organizationSlug string) (string, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok {
		return "", oops.C(oops.CodeUnauthorized)
	}

	isAdmin, err := s.sessions.IsPlatformAdmin(ctx, authCtx.UserID)
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error checking platform administrator").LogError(ctx, s.logger)
	}
	if !isAdmin {
		return "", oops.C(oops.CodeForbidden)
	}

	slug := strings.TrimSpace(organizationSlug)
	if slug == "" {
		return "", oops.E(oops.CodeBadRequest, nil, "organization slug is required")
	}

	organization, err := s.orgRepo.GetOrganizationMetadataBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", oops.E(oops.CodeNotFound, err, "organization not found")
	}
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error loading organization").LogError(ctx, s.logger)
	}
	if organization.DisabledAt.Valid {
		return "", oops.E(oops.CodeNotFound, nil, "organization not found")
	}

	token, err := s.supportHandoffIssuer.Issue(ctx, organization.ID)
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error starting support session").LogError(ctx, s.logger)
	}

	query := url.Values{}
	query.Set("support_handoff", token)
	query.Set("redirect", "/"+organization.Slug)
	location := url.URL{Path: "/rpc/auth.login", RawQuery: query.Encode()}

	return location.String(), nil
}

func (s *Service) Login(ctx context.Context, payload *gen.LoginPayload) (res *gen.LoginResult, err error) {
	// Preserve signup intent through identity verification. Only new organization
	// provisioning validates the offer; committed memberships must remain usable
	// when the offer changes or its billing provider is unavailable.
	partnerCode := strings.ToLower(strings.TrimSpace(conv.PtrValOr(payload.PartnerCode, "")))
	if len(partnerCode) > 80 {
		return nil, partnerSignupUnavailable()
	}

	// A company name means this login started from the sign-up page. Validate
	// before anything is minted or stored, so a rejected name leaves no orphan
	// nonce behind — and so a bad name fails before the identity-provider hop
	// rather than after it. Only when the parameter is present: a malformed
	// value must never be able to block an ordinary login.
	orgName := conv.PtrValOr(payload.OrgName, "")
	if strings.TrimSpace(orgName) != "" {
		validated, err := orgprovision.ValidateName(orgName)
		if err != nil {
			return nil, err
		}
		orgName = validated
	} else {
		orgName = ""
	}

	// An email means the sign-up page collected one to pre-fill on the identity
	// provider's screen. Validated at the same gate and for the same reasons,
	// and likewise only when present.
	//
	// Deliberately never stored: nothing server-side reads it after the
	// redirect, and stashing an unverified address alongside the company name
	// would invite a later reader to treat it as identity.
	email := strings.TrimSpace(conv.PtrValOr(payload.Email, ""))
	if email != "" {
		if err := validateSignupEmail(email); err != nil {
			return nil, err
		}
	}

	var supportGrant *supporthandoff.Grant
	if token := strings.TrimSpace(conv.PtrValOr(payload.SupportHandoff, "")); token != "" {
		grant, err := s.supportHandoffs.Consume(ctx, token)
		if err != nil {
			return nil, oops.E(oops.CodeUnauthorized, err, "invalid or expired support handoff")
		}
		supportGrant = &grant
	}

	callbackURL := s.buildCallbackURL(ctx)

	nonce, err := generateNonce()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error generating login nonce").LogError(ctx, s.logger)
	}
	// Store the nonce binding (cookie value set by middleware) so the
	// callback can verify the same browser that started login finishes it.
	binding := nonceBindingFromContext(ctx)
	storedBinding := binding
	if supportGrant != nil {
		storedBinding = supportNonceBindingPrefix + binding
	}
	if err := s.nonceStore.Set(ctx, nonceKey(nonce), storedBinding, nonceTTL); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error storing login nonce").LogError(ctx, s.logger)
	}

	// Stash the name against the nonce so the callback can create the org
	// inline. It arrives as a query param on this request and goes no further:
	// it is not encoded into the state param, so it does not travel through the
	// identity provider or come back on the redirect.
	if orgName != "" || partnerCode != "" {
		if err := s.nonceStore.Set(ctx, signupIntentKey(nonce), signupIntent{OrgName: orgName, PartnerCode: partnerCode}, nonceTTL); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error storing signup intent").LogError(ctx, s.logger)
		}
	}
	// Sign-up attribution rides the same nonce, under its own key so an
	// ordinary login carrying stray UTMs never looks like a sign-up intent.
	// The host is the one the sign-up page was served from.
	if attribution := identity.NewSignupAttribution(
		conv.PtrValOr(payload.UtmSource, ""),
		conv.PtrValOr(payload.UtmMedium, ""),
		conv.PtrValOr(payload.UtmCampaign, ""),
		conv.PtrValOr(payload.UtmTerm, ""),
		conv.PtrValOr(payload.UtmContent, ""),
		conv.PtrValOr(payload.AnalyticsSessionID, ""),
		s.platformHostURL(ctx, s.cfg.GramServerURL),
	); attribution != nil && supportGrant == nil {
		if err := s.nonceStore.Set(ctx, signupAttributionKey(nonce), *attribution, nonceTTL); err != nil {
			// Attribution is never worth failing a login over.
			s.logger.WarnContext(ctx, "failed to store signup attribution", attr.SlogError(err))
		}
	}
	if supportGrant != nil {
		if err := s.nonceStore.Set(ctx, supportIntentKey(nonce), supportIntent{OrganizationID: supportGrant.OrganizationID}, nonceTTL); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error storing support login intent").LogError(ctx, s.logger)
		}
	}

	// Only a same-origin destination is worth carrying through the identity
	// provider and back out into a Location header. Sanitizing here keeps a
	// hostile value out of the state param altogether, rather than minting one
	// and relying on the callback to disarm it later.
	destination := safeRedirectPath(conv.PtrValOr(payload.Redirect, ""), s.siteOrigin)

	state := encodeStateParam(destination, nonce)

	// The company name is what marks a login as having begun on /sign-up.
	// Every sign-up gets the hosted sign-up screen, whether or not the email
	// already has a WorkOS account: choosing the screen from a lookup would
	// let an anonymous caller learn which emails have accounts.
	screenHint := ""
	if orgName != "" {
		screenHint = "sign-up"
	}

	// A device agent, hooks plugin, or CLI sign-in is someone with an account
	// connecting a machine. Left to choose, AuthKit opens on the waitlist form
	// while the waitlist is on, which reads as a dead end from a "Sign in"
	// button. A login that began on the sign-up page keeps the choice above.
	if orgName == "" && isCLIHandoffDestination(destination) {
		screenHint = identity.ScreenHintSignIn
	}

	authURL, err := s.identity.BuildAuthorizationURL(ctx, identity.AuthorizationURLParams{
		CallbackURL:     callbackURL,
		State:           state,
		Scope:           "",
		ScopesSupported: nil,
		LoginHint:       email,
		ScreenHint:      screenHint,
		Prompt:          "",
		OrganizationID:  "",
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error building authorization URL").LogError(ctx, s.logger)
	}

	return &gen.LoginResult{
		Location: authURL.String(),
	}, nil
}

// organizationSlugFromState extracts the org slug from the state param's
// final destination URL. Returns "" if the state is missing or has no org slug.
func (s *Service) organizationSlugFromState(payload *gen.CallbackPayload) string {
	state := decodeStateParam(payload)
	if state == nil {
		return ""
	}
	return s.organizationSlugFromDestinationURL(state.FinalDestinationURL)
}

func (s *Service) activeOrganizationFromState(payload *gen.CallbackPayload, organizations []authsessions.Organization) (authsessions.Organization, bool) {
	var empty authsessions.Organization

	orgSlug := s.organizationSlugFromState(payload)
	if orgSlug == "" {
		return empty, false
	}

	for _, org := range organizations {
		if org.Slug == orgSlug {
			return org, true
		}
	}

	return empty, false
}

func activeOrganizationFromWorkOSID(workosOrgID string, organizations []authsessions.Organization) (authsessions.Organization, bool) {
	var empty authsessions.Organization

	for _, org := range organizations {
		if org.WorkosID != nil && *org.WorkosID == workosOrgID {
			return org, true
		}
	}

	return empty, false
}

func (s *Service) organizationSlugFromDestinationURL(destinationURL string) string {
	location := safeRedirectPath(destinationURL, s.siteOrigin)
	if location == "" {
		return ""
	}

	parsed, err := url.Parse(location)
	if err != nil {
		return ""
	}

	path := strings.Trim(parsed.Path, "/")
	if path == "" {
		return ""
	}

	orgSlug, _, _ := strings.Cut(path, "/")
	return orgSlug
}

func (s *Service) SwitchScopes(ctx context.Context, payload *gen.SwitchScopesPayload) (res *gen.SwitchScopesResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.SessionID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if contextvalues.IsSupportSession(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "support sessions cannot switch organizations")
	}

	userInfo, _, err := s.sessions.GetUserInfo(ctx, authCtx.UserID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error getting user info").LogError(ctx, s.logger)
	}

	selectedOrg := authCtx.ActiveOrganizationID
	if payload.OrganizationID != nil {
		selectedOrg = *payload.OrganizationID
	}

	var selected authsessions.Organization
	orgFound := false
	for _, org := range userInfo.Organizations {
		if org.ID == selectedOrg {
			selected = org
			orgFound = true
			break
		}
	}
	if !orgFound {
		return nil, oops.E(oops.CodeInvalid, nil, "organization not found in user info")
	}
	authCtx.ActiveOrganizationID = selectedOrg

	switched, created, err := s.orgRepo.UpsertOrganizationMetadataWithCreation(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          selected.ID,
		Name:        selected.Name,
		Slug:        selected.Slug,
		WorkosID:    conv.PtrToPGText(selected.WorkosID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
		// Switching into an organization says nothing about what created it,
		// and null leaves whatever was recorded alone.
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    s.cfg.NewOrganizationDefaultHost,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error upserting organization metadata").LogError(ctx, s.logger)
	}
	if created {
		s.orgCreations.RecordCreated(ctx, switched, "")
	}

	existingSession, err := s.sessions.GetSession(ctx, *authCtx.SessionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error loading existing session").LogError(ctx, s.logger)
	}
	updatedSession := existingSession
	updatedSession.ActiveOrganizationID = authCtx.ActiveOrganizationID
	if err := s.sessions.UpdateSession(ctx, existingSession, updatedSession); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error updating auth session").LogError(ctx, s.logger)
	}

	return &gen.SwitchScopesResult{
		SessionToken:  *authCtx.SessionID,
		SessionCookie: *authCtx.SessionID,
	}, nil
}

// EnterDemo points the current session at the shared demo
// organization. Any authenticated user may enter — the demo org has no
// membership rows, so downstream request auth and grant resolution rely on
// carve-outs keyed off constants.DemoOrganizationID.
func (s *Service) EnterDemo(ctx context.Context, payload *gen.EnterDemoPayload) (res *gen.EnterDemoResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.SessionID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	orgMetadata, err := s.orgRepo.GetOrganizationMetadata(ctx, constants.DemoOrganizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "demo organization is not available").LogError(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "error loading demo organization").LogError(ctx, s.logger)
	}
	if orgMetadata.DisabledAt.Valid {
		return nil, oops.E(oops.CodeNotFound, nil, "demo organization is not available")
	}

	existingSession, err := s.sessions.GetSession(ctx, *authCtx.SessionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error loading existing session").LogError(ctx, s.logger)
	}
	updatedSession := existingSession
	updatedSession.ActiveOrganizationID = constants.DemoOrganizationID
	// Entering the shared demo ends support access. Otherwise the support
	// target would no longer match the active organization and the next
	// authenticated request would reject the session.
	updatedSession.SupportOrganizationID = ""
	updatedSession.SupportExpiresAt = time.Time{}
	if err := s.sessions.UpdateSession(ctx, existingSession, updatedSession); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error updating auth session").LogError(ctx, s.logger)
	}

	return &gen.EnterDemoResult{
		SessionToken:  *authCtx.SessionID,
		SessionCookie: *authCtx.SessionID,
	}, nil
}

func (s *Service) Logout(ctx context.Context, payload *gen.LogoutPayload) (res *gen.LogoutResult, err error) {
	// Clears cookie and invalidates session
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.SessionID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.sessions.InvalidateUserInfoCache(ctx, authCtx.UserID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error invalidating user").LogError(ctx, s.logger)
	}

	// The dashboard session is cleared even when revoking its sign-in fails,
	// so a sign-out always signs out; the failure is logged for follow-up.
	signedOut, revokeErr := s.revokeSignedOutSignIn(ctx, *authCtx.SessionID, authCtx)
	if revokeErr != nil {
		s.logger.ErrorContext(ctx, "revoke sign-in on sign-out", attr.SlogError(revokeErr))
	}

	if err := s.sessions.ClearSession(ctx, authsessions.Session{
		SessionID:             *authCtx.SessionID,
		ActiveOrganizationID:  authCtx.ActiveOrganizationID,
		UserID:                authCtx.UserID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
		SupportExpiresAt:      time.Time{},
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error clearing session").LogError(ctx, s.logger)
	}
	s.deliverer.DeliverNow(ctx, signedOut.Organizations, signedOut.DeliveryIDs)
	return &gen.LogoutResult{SessionCookie: ""}, nil
}

// endRevokedWorkOSSession ends a WorkOS session whose sign-in was revoked,
// even when another organization still uses it: the user is blocked at this
// login until it ends, and other organizations' grants don't depend on it.
func (s *Service) endRevokedWorkOSSession(ctx context.Context, logger *slog.Logger, workosSessionID string) {
	if workosSessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), epochTimeout)
	defer cancel()
	if err := s.sessions.RevokeSession(ctx, workosSessionID); err != nil {
		logger.WarnContext(ctx, "end revoked workos session", attr.SlogError(err))
	}
}

func (s *Service) Info(ctx context.Context, payload *gen.InfoPayload) (res *gen.InfoResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.SessionID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	trialPendingPaymentMethod, trialCardRejection := s.trialPendingPaymentMethod(ctx, authCtx)
	trial := loadTrial(
		ctx,
		authCtx.ActiveOrganizationID,
		trialsRepo.New(s.db).GetSessionTrial,
		s.logger,
	)

	userInfo, _, err := s.sessions.GetUserInfo(ctx, authCtx.UserID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error getting user info").LogError(ctx, s.logger)
	}

	session, err := s.sessions.GetSession(ctx, *authCtx.SessionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error getting auth session").LogError(ctx, s.logger)
	}

	// Sessions in the shared demo org: append the demo org alongside real
	// memberships (there is no membership row for it), so the dashboard can
	// resolve the active org AND still offer the user's own orgs to exit to.
	// A failed lookup is an error, not a silent omission — without the entry
	// the dashboard cannot resolve the active org or offer an exit.
	if authCtx.ActiveOrganizationID == constants.DemoOrganizationID {
		orgMeta, err := s.orgRepo.GetOrganizationMetadata(ctx, constants.DemoOrganizationID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error loading demo organization").LogError(ctx, s.logger)
		}
		userInfo.Organizations = append(userInfo.Organizations, authsessions.Organization{
			ID:                 orgMeta.ID,
			Name:               orgMeta.Name,
			Slug:               orgMeta.Slug,
			WorkosID:           conv.FromPGText[string](orgMeta.WorkosID),
			UserWorkspaceSlugs: nil,
			SSOEnabled:         orgMeta.SsoEnabled.Bool,
			SCIMEnabled:        orgMeta.ScimEnabled.Bool,
		})
	} else if contextvalues.IsSupportSession(ctx) {
		// Support sessions cannot switch organizations, so expose only the
		// active target even when the platform admin is also a member.
		orgMeta, err := s.orgRepo.GetOrganizationMetadata(ctx, authCtx.ActiveOrganizationID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error loading support organization").LogError(ctx, s.logger)
		}
		userInfo.Organizations = []authsessions.Organization{{
			ID:                 orgMeta.ID,
			Name:               orgMeta.Name,
			Slug:               orgMeta.Slug,
			WorkosID:           conv.FromPGText[string](orgMeta.WorkosID),
			UserWorkspaceSlugs: nil,
			SSOEnabled:         orgMeta.SsoEnabled.Bool,
			SCIMEnabled:        orgMeta.ScimEnabled.Bool,
		}}
	}

	// Fully unpack the userInfo object
	organizations := make([]*gen.OrganizationEntry, 0, len(userInfo.Organizations))
	for _, org := range userInfo.Organizations {
		// TODO: Not the cleanest but a temporary measue while in POC phase.
		// This may actually be bettter executed from elsewhere
		projectRows, err := s.getProjectsOrSetupDefaults(ctx, org.ID)
		if err != nil {
			return nil, err
		}
		// Keep only the projects the user is allowed to see (mirrors the
		// projects.List endpoint).
		filtered := len(projectRows) > 0 && org.ID == authCtx.ActiveOrganizationID
		var decisions authz.Decisions
		if filtered {
			checks := make([]authz.Check, len(projectRows))
			for i, project := range projectRows {
				checks[i] = authz.Project(authz.ProjectIDOf(project.ID)).Read()
			}
			decisions, err = s.authz.Decide(ctx, checks...)
			if err != nil {
				return nil, err
			}
		}

		orgProjects := make([]*gen.ProjectEntry, 0, len(projectRows))
		for i, project := range projectRows {
			if filtered && !decisions.Each[i].Allowed {
				continue
			}
			orgProjects = append(orgProjects, &gen.ProjectEntry{
				ID:   project.ID.String(),
				Name: project.Name,
				Slug: types.Slug(project.Slug),
			})
		}

		organizations = append(organizations, &gen.OrganizationEntry{
			ID:                 org.ID,
			Name:               org.Name,
			Slug:               org.Slug,
			UserWorkspaceSlugs: org.UserWorkspaceSlugs,
			Projects:           orgProjects,
			SsoEnabled:         &org.SSOEnabled,
			ScimEnabled:        &org.SCIMEnabled,
		})
	}

	supportOverride := contextvalues.IsSupportSession(ctx)
	supportExpiresAt := ""
	if supportOverride {
		supportExpiresAt = session.SupportExpiresAt.UTC().Format(time.RFC3339)
	}

	// Support and impersonation sessions exist only on the host that started
	// them, so moving their browser elsewhere would sign the operator out.
	var dashboardURL *string
	if !supportOverride && session.ImpersonatorEmail == "" {
		dashboardURL, err = s.activeOrganizationDashboardURL(ctx, authCtx.ActiveOrganizationID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error resolving organization host").LogError(ctx, s.logger)
		}
	}

	// The dashboard hides controls whose requests the content rule refuses.
	contentReadable, err := s.authz.CanReadContent(ctx)
	if err != nil {
		return nil, err
	}

	// Offer metadata is optional presentation context, never billing authorization.
	// Missing or edited offers must not prevent accepted promotions being used.
	var acceptedSignupOfferFlow *string
	if flow, err := s.orgRepo.GetAcceptedSignupOfferFlow(ctx, authCtx.ActiveOrganizationID); err == nil {
		acceptedSignupOfferFlow = &flow
	} else if !errors.Is(err, pgx.ErrNoRows) {
		s.logger.WarnContext(ctx, "error loading signup offer display context", attr.SlogError(err))
	}

	return &gen.InfoResult{
		SessionToken:                   *authCtx.SessionID,
		SessionCookie:                  *authCtx.SessionID,
		ActiveOrganizationID:           authCtx.ActiveOrganizationID,
		ActiveOrganizationDashboardURL: dashboardURL,
		GramAccountType:                authCtx.AccountType,
		HasActiveSubscription:          authCtx.HasActiveSubscription,
		AcceptedSignupOfferFlow:        acceptedSignupOfferFlow,
		Whitelisted:                    authCtx.Whitelisted,
		Trial:                          trial,
		TrialPendingPaymentMethod:      trialPendingPaymentMethod,
		TrialCardRejection:             trialCardRejection,
		UserID:                         userInfo.UserID,
		UserEmail:                      userInfo.Email,
		UserSignature:                  userInfo.UserPylonSignature,
		UserDisplayName:                userInfo.DisplayName,
		UserPhotoURL:                   userInfo.PhotoURL,
		IsAdmin:                        userInfo.Admin,
		ImpersonatorEmail:              conv.PtrEmpty(session.ImpersonatorEmail),
		OrganizationOverride:           supportOverride,
		OrganizationOverrideExpiresAt:  conv.PtrEmpty(supportExpiresAt),
		ContentReadable:                &contentReadable,
		Organizations:                  organizations,
	}, nil
}

// activeOrganizationDashboardURL returns the dashboard base URL of the
// active organization's host when the dashboard, loaded on this request's
// host, should move there. Organizations without one keep the dashboard put.
func (s *Service) activeOrganizationDashboardURL(ctx context.Context, organizationID string) (*string, error) {
	if organizationID == "" {
		return nil, nil
	}
	org, err := s.orgRepo.GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("load organization metadata: %w", err)
	}
	move, ok := s.organizationHostMove(ctx, org.DefaultHost)
	if !ok {
		return nil, nil
	}
	return new(strings.TrimRight(move.siteURL.String(), "/")), nil
}

// trialPendingPaymentMethod reports whether the active organization's trial
// starts once an admin adds a card, and why the last card added could not
// start it. A lookup failure is logged and reported as not pending, which
// shows the dashboard's ordinary gate instead of failing the session.
func (s *Service) trialPendingPaymentMethod(ctx context.Context, authCtx *contextvalues.AuthContext) (bool, *gen.TrialCardRejection) {
	organizationID := authCtx.ActiveOrganizationID
	if organizationID == "" || authCtx.Whitelisted || !s.sessions.SelfServeTrialRequiresPaymentMethod(ctx, organizationID) {
		return false, nil
	}
	org, err := s.orgRepo.GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "error loading organization for trial payment method gate", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return false, nil
	}
	awaiting, err := trials.AwaitingPaymentMethod(ctx, s.db, org)
	if err != nil {
		s.logger.ErrorContext(ctx, "error checking trial payment method gate", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return false, nil
	}
	if !awaiting {
		return false, nil
	}
	card, err := trialsRepo.New(s.db).GetTrialPaymentMethod(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return true, nil
	case err != nil:
		s.logger.ErrorContext(ctx, "error loading trial card", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return true, nil
	case !card.RejectionReason.Valid:
		return true, nil
	}
	return true, &gen.TrialCardRejection{
		Reason:     card.RejectionReason.String,
		RejectedAt: conv.FromPGTimestamptz(card.UpdatedAt),
	}
}

// loadTrial returns the organization's trial unless it converted, including
// trials that have ended or been demoted so the dashboard can tell an expired
// trial apart from an organization that never trialed. A lookup failure is
// logged and reported as no trial rather than failing the whole session.
func loadTrial(
	ctx context.Context,
	organizationID string,
	getTrial func(context.Context, string) (trialsRepo.GetSessionTrialRow, error),
	logger *slog.Logger,
) *gen.Trial {
	trial, err := getTrial(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		logger.ErrorContext(
			ctx,
			"error loading trial; continuing without trial status",
			attr.SlogError(err),
			attr.SlogOrganizationID(organizationID),
		)
		return nil
	default:
		return &gen.Trial{
			StartedAt: conv.FromPGTimestamptz(trial.CreatedAt),
			EndsAt:    conv.FromPGTimestamptz(trial.EndsAt),
		}
	}
}

// applySignupWhitelist keeps the book-a-demo gate off for a signup that
// reused a Speakeasy identity. Prefer an already-whitelisted membership; otherwise
// whitelist the org the session is about to activate.
func (s *Service) applySignupWhitelist(ctx context.Context, organizations []authsessions.Organization, activeOrgID string, orgMetadata orgRepo.OrganizationMetadatum) (string, orgRepo.OrganizationMetadatum, error) {
	if orgMetadata.Whitelisted {
		return activeOrgID, orgMetadata, nil
	}

	for _, org := range organizations {
		meta, err := s.orgRepo.GetOrganizationMetadata(ctx, org.ID)
		if err != nil {
			return "", orgRepo.OrganizationMetadatum{}, fmt.Errorf("get organization metadata: %w", err)
		}
		if meta.Whitelisted {
			return org.ID, meta, nil
		}
	}

	// Whitelisting an existing organization for a signup is self-serve access,
	// so the write waits while self-serve is switched off; choosing a membership
	// that is already whitelisted, above, does not. Otherwise an identity with
	// an organization made elsewhere would get into the product through the
	// signup form. Unlike the signup check, this fails closed: if the switch
	// cannot be read, nothing is whitelisted.
	switchState, err := platformswitches.Get(ctx, s.db, platformswitches.KeySelfServeDisabled)
	if err != nil || switchState.Engaged {
		if err != nil {
			s.logger.ErrorContext(ctx, "read self-serve switch; not whitelisting for signup", attr.SlogError(err))
		}
		return activeOrgID, orgMetadata, nil
	}

	// Whitelisting would let an organization that can start a trial with a
	// card into the product without one; the card gate shows instead.
	if s.sessions.SelfServeTrialRequiresPaymentMethod(ctx, orgMetadata.ID) {
		awaiting, err := trials.AwaitingPaymentMethod(ctx, s.db, orgMetadata)
		if err != nil {
			return "", orgRepo.OrganizationMetadatum{}, fmt.Errorf("check trial payment method gate: %w", err)
		}
		if awaiting {
			return activeOrgID, orgMetadata, nil
		}
	}

	whitelisted, created, err := s.orgRepo.UpsertOrganizationMetadataWithCreation(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgMetadata.ID,
		Name:        orgMetadata.Name,
		Slug:        orgMetadata.Slug,
		WorkosID:    orgMetadata.WorkosID,
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
		// Whitelisting an existing organization is not creating one. Null so
		// the source the creating flow recorded survives this write.
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    s.cfg.NewOrganizationDefaultHost,
	})
	if err != nil {
		return "", orgRepo.OrganizationMetadatum{}, fmt.Errorf("whitelist organization for signup: %w", err)
	}
	if created {
		s.orgCreations.RecordCreated(ctx, whitelisted, "")
	}
	return whitelisted.ID, whitelisted, nil
}

// orgProvisionOptions carries the per-caller choices for a new organization.
// The choices are a struct rather than positional booleans because every call
// site then names what it asks for, and exhaustruct forces a new field to be
// answered everywhere instead of defaulting to false.
type orgProvisionOptions struct {
	PartnerCode           string
	StripePromotionCodeID string
	// Whitelisted clears the dashboard's book-a-demo gate for the organization.
	Whitelisted bool

	// ProvisionTrial arms a 14-day enterprise trial in the same transaction
	// that creates the organization. When trials wait for a validated card,
	// the organization is created without the trial and without the whitelist.
	ProvisionTrial bool

	// ActorEmail names the human this provisioning is attributed to in the
	// audit log. It travels explicitly because the signup path runs on the
	// unauthenticated callback, which has no auth context to read it from.
	// Empty stores no display name, leaving the entry showing a bare actor id.
	ActorEmail string

	// CreationSource names the flow asking for the organization, one of the
	// orgprovision source constants. It is recorded on the row for admin
	// operators to read and decides nothing.
	CreationSource string
}

// provisionOrgForUser creates an organization and attaches a user to it as the
// first member. Shared by the four paths that create orgs: self-serve register,
// signup with a company name carried through login, assistants
// auto-provisioning, and a Platform MCP workspace named during OAuth.
//
// Session mutation is deliberately left to the caller. Register updates an
// already-stored session; the callback-side callers assign
// ActiveOrganizationID on an in-memory session before storing it once.
func (s *Service) provisionOrgForUser(ctx context.Context, userID, orgName string, opts orgProvisionOptions) (orgRepo.OrganizationMetadatum, error) {
	var empty orgRepo.OrganizationMetadatum
	if s.selfServeDisabled(ctx) {
		return empty, ErrSelfServeDisabled
	}
	if err := orgcap.RequireRoomForOrganization(ctx, s.db, userID, ""); err != nil {
		return empty, fmt.Errorf("check organization cap: %w", err)
	}
	actorEmail, err := s.resolveActorEmail(ctx, userID, opts.ActorEmail)
	if err != nil {
		return empty, err
	}
	opts.ActorEmail = actorEmail
	if err := requireNoVerifiedDomainInvitation(ctx, s.orgRepo, actorEmail); err != nil {
		return empty, err
	}
	promotionCodeID, err := s.resolvePartnerSignup(ctx, opts.PartnerCode)
	if err != nil {
		return empty, err
	}
	opts.StripePromotionCodeID = promotionCodeID
	if promotionCodeID != "" {
		opts.ProvisionTrial = false
	}

	base, err := orgslug.Base(orgName)
	if err != nil {
		return empty, fmt.Errorf("derive slug base: %w", err)
	}
	slug, err := orgslug.FindUnique(ctx, s.orgRepo, base)
	if err != nil {
		return empty, fmt.Errorf("find unique slug: %w", err)
	}

	// Charged immediately before WorkOS creation: every earlier refusal and lookup, partner code resolution included, creates nothing.
	if _, err := s.orgCreationLimiter.Check(ctx, attr.SlogOrganizationCreatedSource(opts.CreationSource)); err != nil {
		return empty, fmt.Errorf("check organization creation limit: %w", err)
	}

	// Provision the WorkOS org first, then derive a deterministic UUIDv5 org ID from the WorkOS ID.
	provisionedOrg, err := s.identity.ProvisionOrgInWorkOS(ctx, orgName, userID)
	if err != nil {
		return empty, fmt.Errorf("provision org in WorkOS: %w", err)
	}

	// A trial that waits for a validated card leaves the organization behind
	// the dashboard gate until Stripe confirms one, so it is not whitelisted.
	if opts.ProvisionTrial && s.sessions.SelfServeTrialRequiresPaymentMethod(ctx, provisionedOrg.GramOrganizationID) {
		opts.ProvisionTrial = false
		opts.Whitelisted = false
	}

	// Metadata, the user relationship, the admin grant, and any trial all land
	// in one transaction, so a failure part-way cannot leave an organization a
	// user can authenticate into without access control.
	org, err := s.persistProvisionedOrganization(ctx, provisionedOrg, orgName, slug, userID, opts)
	if errors.Is(err, ErrSelfServeDisabled) {
		// Self-serve was paused while the WorkOS call was in flight. Release
		// the WorkOS membership so the abandoned organization cannot later count
		// against this user's allowance and block a retry.
		if releaseErr := s.identity.ReleaseProvisionedMembership(ctx, provisionedOrg); releaseErr != nil {
			s.logger.ErrorContext(ctx, "release WorkOS membership of refused signup", attr.SlogError(releaseErr), attr.SlogUserID(userID))
		}
		return empty, err
	}
	if err != nil {
		return empty, fmt.Errorf("persist provisioned organization: %w", err)
	}

	if err := s.sessions.InvalidateUserInfoCache(ctx, userID); err != nil {
		return empty, fmt.Errorf("invalidate user info cache: %w", err)
	}

	return org, nil
}

func (s *Service) Register(ctx context.Context, payload *gen.RegisterPayload) (err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.SessionID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if authCtx.ActiveOrganizationID != "" {
		return oops.E(oops.CodeInvalid, errors.New("user already has an active organization"), "user already has an active organization")
	}

	orgName, err := orgprovision.ValidateName(payload.OrgName)
	if err != nil {
		return err
	}

	org, err := s.provisionOrgForUser(ctx, authCtx.UserID, orgName, orgProvisionOptions{
		StripePromotionCodeID: "",
		Whitelisted:           true,
		ProvisionTrial:        strings.TrimSpace(conv.PtrValOr(payload.PartnerCode, "")) == "",
		PartnerCode:           conv.PtrValOr(payload.PartnerCode, ""),
		ActorEmail:            conv.PtrValOr(authCtx.Email, ""),
		CreationSource:        orgprovision.SourceSignup,
	})
	if err != nil {
		if errors.Is(err, ErrSelfServeDisabled) {
			return oops.E(oops.CodeForbidden, err, selfServeDisabledMessage)
		}
		if errors.Is(err, ErrUserHasPendingInvitation) {
			return oops.E(oops.CodeConflict, err, pendingInvitationMessage).LogWarn(ctx, s.logger)
		}
		if errors.Is(err, orgcap.ErrUserHasOrganization) {
			return oops.E(oops.CodeConflict, err, "user already has an organization").LogWarn(ctx, s.logger)
		}
		if limited, ok := errors.AsType[*ratelimit.LimitedError](err); ok {
			ratelimit.SetRetryAfter(ctx, limited.RetryAfter)
			return limited
		}
		if oops.IsClientFault(err) {
			return err
		}
		return oops.E(oops.CodeUnexpected, err, "error creating organization").LogError(ctx, s.logger)
	}

	existingSession, err := s.sessions.GetSession(ctx, *authCtx.SessionID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error loading existing session").LogError(ctx, s.logger)
	}
	updatedSession := existingSession
	updatedSession.ActiveOrganizationID = org.ID
	if err := s.sessions.UpdateSession(ctx, existingSession, updatedSession); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error storing session").LogError(ctx, s.logger)
	}

	return nil
}

func (s *Service) autoProvisionForAssistants(ctx context.Context, userInfo *authsessions.CachedUserInfo, session *authsessions.Session, authenticatedAt time.Time) (string, error) {
	orgName := generateLegibleOrgName()

	// Assistants is a live product for users who never asked for a trial, so a
	// trial armed here would strip their entitlements two weeks later.
	org, err := s.provisionOrgForUser(ctx, userInfo.UserID, orgName, orgProvisionOptions{
		StripePromotionCodeID: "",
		Whitelisted:           true,
		ProvisionTrial:        false,
		ActorEmail:            userInfo.Email,
		CreationSource:        orgprovision.SourceAssistants,
		PartnerCode:           "",
	})
	if err != nil {
		return "", err
	}

	projects, err := s.getProjectsOrSetupDefaults(ctx, org.ID)
	if err != nil {
		return "", fmt.Errorf("setup default project: %w", err)
	}
	if len(projects) == 0 {
		return "", errors.New("default project missing after setup")
	}

	subID, benefitErr := s.billing.AttachAssistantsBenefit(ctx, org.ID, userInfo.Email)
	if benefitErr != nil {
		s.logger.ErrorContext(ctx, "failed to attach assistants benefit", attr.SlogError(benefitErr), attr.SlogOrganizationID(org.ID))
	} else if subID != "" {
		if err := s.cancelSubsScheduler.ScheduleCancelAssistantsSubscription(ctx, subID); err != nil {
			s.logger.ErrorContext(ctx, "failed to schedule assistants subscription cancel-at-period-end", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
		}
	}

	session.ActiveOrganizationID = org.ID
	if err := s.sessions.StoreSessionIssuedAt(ctx, *session, authenticatedAt); err != nil {
		return "", fmt.Errorf("store session: %w", err)
	}

	if err := s.posthog.IdentifyUser(ctx, userInfo.Email, map[string]any{
		"disposition": dispositionAssistants,
	}); err != nil {
		s.logger.ErrorContext(ctx, "failed to set assistants disposition person property", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}

	if err := s.posthog.CaptureEvent(ctx, "gram_assistants_signup", userInfo.Email, map[string]any{
		"email":                       userInfo.Email,
		"organization_id":             org.ID,
		"organization_slug":           org.Slug,
		"disposition":                 dispositionAssistants,
		"has_assistants_subscription": subID != "",
	}); err != nil {
		s.logger.ErrorContext(ctx, "failed to capture gram_assistants_signup event", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}

	return fmt.Sprintf("/%s/projects/%s/assistants/new?disposition=%s", org.Slug, projects[0].Slug, dispositionAssistants), nil
}

// persistProvisionedOrganization writes the Speakeasy-side records for an
// organization that already exists in WorkOS, and returns the row as it stood
// before any trial arming. A trial armed under opts.ProvisionTrial joins the
// same transaction, so a failure leaves neither behind.
func (s *Service) persistProvisionedOrganization(
	ctx context.Context,
	provisionedOrg identity.ProvisionedOrganization,
	orgName string,
	slug string,
	userID string,
	opts orgProvisionOptions,
) (orgRepo.OrganizationMetadatum, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("begin organization provisioning transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	queries := orgRepo.New(tx)
	// The membership sync locks on the identity-provider user ID, so lock on the
	// same key when there is one.
	lockKey := provisionedOrg.WorkOSUserID
	if lockKey == "" {
		lockKey = userID
	}
	if err := orgcap.LockUser(ctx, tx, lockKey); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("lock organization provisioning: %w", err)
	}
	if err := orgcap.RequireRoomForOrganization(ctx, tx, userID, provisionedOrg.GramOrganizationID); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("recheck organization cap: %w", err)
	}
	// The partner path inserts with a create-only statement, so the upsert
	// below only updates that row and does not report it as created.
	created := opts.StripePromotionCodeID != ""
	if opts.StripePromotionCodeID != "" {
		// The existing create-only primitive rejects a row already inserted by
		// identity sync (or a concurrent signup). Attribution never adopts an org.
		if err := queries.CreateOrganizationMetadata(ctx, orgRepo.CreateOrganizationMetadataParams{
			ID: provisionedOrg.GramOrganizationID, Name: orgName, Slug: slug, DefaultHost: s.cfg.NewOrganizationDefaultHost,
		}); err != nil {
			return orgRepo.OrganizationMetadatum{}, fmt.Errorf("create partner signup organization: %w", err)
		}
	}

	org, upsertCreated, err := queries.UpsertOrganizationMetadataWithCreation(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          provisionedOrg.GramOrganizationID,
		Name:        orgName,
		Slug:        slug,
		WorkosID:    pgtype.Text{String: provisionedOrg.WorkOSOrganizationID, Valid: provisionedOrg.WorkOSOrganizationID != ""},
		Whitelisted: pgtype.Bool{Bool: opts.Whitelisted, Valid: true},
		// Empty writes null rather than an empty string, so "nothing recorded a
		// source" stays one value on the read side.
		CreationSource: conv.ToPGTextEmpty(opts.CreationSource),
		DefaultHost:    s.cfg.NewOrganizationDefaultHost,
	})
	if err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("create organization metadata: %w", err)
	}
	// The row comes back disabled when self-serve was paused after
	// provisionOrgForUser checked it: the insert, or the WorkOS sync inserting
	// first, quarantines it. Refuse before any membership, trial or session
	// exists; the transaction rolls back.
	if org.DisabledAt.Valid {
		return orgRepo.OrganizationMetadatum{}, ErrSelfServeDisabled
	}
	created = created || upsertCreated

	if _, err := queries.UpsertOrganizationUserRelationship(ctx, orgRepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID:     org.ID,
		UserID:             conv.ToPGText(userID),
		WorkosUserID:       conv.ToPGTextEmpty(provisionedOrg.WorkOSUserID),
		WorkosMembershipID: conv.ToPGTextEmpty(provisionedOrg.WorkOSMembershipID),
	}); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("create organization user relationship: %w", err)
	}

	if err := s.authzProvisioner.ProvisionOrganizationAdminTx(ctx, tx, org.ID, authz.InitialOrganizationAdmin{
		UserID:             userID,
		WorkOSUserID:       provisionedOrg.WorkOSUserID,
		WorkOSMembershipID: provisionedOrg.WorkOSMembershipID,
	}); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("provision organization access: %w", err)
	}

	if s.newOrgSeeder == nil {
		return orgRepo.OrganizationMetadatum{}, errors.New("new organization feature seeder is not configured")
	}
	if err := s.newOrgSeeder(ctx, tx, org.ID); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("seed organization default entitlements: %w", err)
	}

	// The organization was just created in WorkOS, so it is new even when the
	// WorkOS mirror inserted its row first.
	if s.newOrgIssuer == nil {
		return orgRepo.OrganizationMetadatum{}, errors.New("new organization issuer provisioner is not configured")
	}
	if err := s.newOrgIssuer(ctx, tx, org.ID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), conv.PtrEmpty(opts.ActorEmail)); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("provision organization inbound session issuer: %w", err)
	}

	if opts.StripePromotionCodeID != "" {
		if err := s.persistPartnerSignupTx(ctx, tx, org.ID, userID, opts.ActorEmail, opts.StripePromotionCodeID); err != nil {
			return orgRepo.OrganizationMetadatum{}, err
		}
	}
	if opts.ProvisionTrial && opts.StripePromotionCodeID == "" {
		if err := s.armEnterpriseTrialTx(ctx, tx, org, userID, opts.ActorEmail); err != nil {
			return orgRepo.OrganizationMetadatum{}, fmt.Errorf("arm enterprise trial: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return orgRepo.OrganizationMetadatum{}, fmt.Errorf("commit organization provisioning transaction: %w", err)
	}
	if created {
		s.orgCreations.RecordCreated(ctx, org, opts.ActorEmail)
		s.logger.InfoContext(ctx, "organization created",
			attr.SlogOrganizationID(org.ID),
			attr.SlogOrganizationCreatedSource(orgprovision.CreationSourceLabel(org)),
			attr.SlogOrganizationCreatedEmailDomainClass(string(emaildomain.Classify(opts.ActorEmail))),
			attr.SlogOrganizationCreatorEmailDomain(emaildomain.Domain(opts.ActorEmail)),
		)
	}

	return org, nil
}

// redirectSignupError sends a failed signup back to the page it started on.
// The sign-up page renders the selected error and a retry, retaining the
// destination for the next login attempt.
//
// Only the immediate redirect is origin-aware. Any later visit to the app hits
// the blanket zero-org redirect in the dashboard's app layout and lands on
// /register — making that split persist would mean storing the flow origin on
// the session, which is not worth it for this path.
func (s *Service) redirectSignupError(ctx context.Context, payload *gen.CallbackPayload, code authErr, err error) (*gen.CallbackResult, error) {
	if code == authErrSelfServeDisabled || code == authErrPendingInvitation || code == authErrOrganizationCreationLimited {
		s.logger.WarnContext(ctx, "signup refused", attr.SlogError(err), attr.SlogReason(string(code)))
	} else {
		s.logger.ErrorContext(ctx, "signup failed", attr.SlogError(err), attr.SlogReason(string(code)))
	}

	base := strings.TrimRight(s.platformHostURL(ctx, s.cfg.SignInRedirectURL), "/")
	location := fmt.Sprintf("%s/sign-up?signin_error=%s", base, code)
	// Keep the destination on the retry: /sign-up threads ?redirect= back
	// through the next login attempt, so a signup that arrived with one (e.g.
	// a marketing CTA deep link) still lands there once provisioning succeeds.
	if dest := s.destinationFromState(payload); dest != "" {
		location += "&redirect=" + url.QueryEscape(dest)
	}
	return &gen.CallbackResult{
		Location:      location,
		SessionToken:  "",
		SessionCookie: "",
	}, nil
}

// captureSignupTelemetry records a self-serve signup. new_org_created otherwise
// only fires client-side from the register page, which a signup never renders —
// without this the existing funnel would flatline for signup users.
//
// Reuses the onboarding_event + action shape that the register page and the
// onboarding flows already emit, so existing charts stay continuous. is_gram and
// start_time are stamped by CaptureEvent; organization_id and organization_slug
// are passed by hand because that auto-population reads the auth context and the
// callback has none.
//
// created_via is the flow tag. Not "source" (already means the OpenAPI spec's
// origin on spec_uploaded) and not "disposition" (the assistants flow token,
// which is also a URL param and a callback branch — reusing it would imply
// ?disposition=signup is a supported entry point, which it is not).
//
// Telemetry failures are logged, never returned: the org exists and the user is
// authenticated, so a dropped analytics event must not fail the request.
//
// createdVia is one of the createdVia constants. extra carries flow-specific
// properties, such as the MCP client behind a Platform MCP signup, onto both
// the onboarding event and the growth activity. attribution, when the flow
// started on the sign-up page, adds its UTMs, session and host to the event.
func (s *Service) captureSignupTelemetry(ctx context.Context, email, orgName string, org orgRepo.OrganizationMetadatum, createdVia string, extra map[string]string, attribution *identity.SignupAttribution) {
	properties := attribution.Properties()
	properties["action"] = "new_org_created"
	properties[createdViaProperty] = createdVia
	properties["company_name"] = orgName
	properties["organization_id"] = org.ID
	properties["organization_slug"] = org.Slug
	activityExtra := map[string]string{createdViaProperty: createdVia}
	for key, value := range extra {
		properties[key] = value
		activityExtra[key] = value
	}

	if err := s.posthog.CaptureEvent(ctx, "onboarding_event", email, properties); err != nil {
		s.logger.ErrorContext(ctx, "failed to capture signup onboarding_event", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}

	// Person property, so the cohort is durable rather than only queryable at
	// the moment of the event. This is what PostHog cohorts, flags, and surveys
	// target.
	if err := s.posthog.IdentifyUser(ctx, email, map[string]any{
		createdViaProperty: createdVia,
	}); err != nil {
		s.logger.ErrorContext(ctx, "failed to set signup created_via person property", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}

	s.growth.Emit(ctx, growthsignals.ActivityEvent{
		Activity:       growthsignals.ActivityOrganizationCreated,
		OrganizationID: org.ID,
		ProjectID:      uuid.Nil,
		ActorID:        email,
		ActorType:      urn.PrincipalTypeEmail,
		ActorEmail:     email,
		ActorName:      "",
		SubjectName:    orgName,
		ActingSurface:  "",
		AuditAction:    "",
		DashboardURL:   "",
		Extra:          activityExtra,
	})
}

// createdViaProperty says which flow produced an organization. It is the same
// tag the onboarding funnel already carries, repeated on the activity so a
// Slack reader can tell a self-serve signup from a platform-admin invite
// without opening PostHog.
const (
	createdViaProperty    = "created_via"
	createdViaSignup      = "signup"
	createdViaPlatformMCP = "platform_mcp"
)

func (s *Service) dispositionFromState(payload *gen.CallbackPayload) string {
	parsed, err := url.Parse(s.destinationFromState(payload))
	if err != nil {
		return ""
	}
	return parsed.Query().Get("disposition")
}

func (s *Service) getProjectsOrSetupDefaults(ctx context.Context, organizationID string) ([]projectsRepo.Project, error) {
	projects, err := s.projectsRepo.ListProjectsByOrganization(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing projects").LogError(ctx, s.logger)
	}

	// The shared demo organization is read-only and reseeded on a schedule, so
	// a visit never provisions a project in it.
	if len(projects) == 0 && organizationID != constants.DemoOrganizationID {
		project, err := s.createDefaultProject(ctx, organizationID)
		if err != nil {
			return nil, err
		}

		_, err = s.envRepo.CreateEnvironment(ctx, envRepo.CreateEnvironmentParams{
			OrganizationID: organizationID,
			ProjectID:      project.ID,
			Name:           "Default",
			Slug:           "default",
			Description:    conv.ToPGText("Default project for organization"),
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error creating default environment").LogError(ctx, s.logger)
		}

		projects = append(projects, project)
	}

	return projects, nil
}

func (s *Service) createDefaultProject(ctx context.Context, organizationID string) (projectsRepo.Project, error) {
	var empty projectsRepo.Project
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return empty, oops.E(oops.CodeUnexpected, err, "error creating default project").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	project, err := s.projectsRepo.WithTx(tx).CreateProject(ctx, projectsRepo.CreateProjectParams{
		OrganizationID: organizationID,
		Name:           "Default",
		Slug:           "default",
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return empty, oops.E(oops.CodeConflict, nil, "project already exists")
		}
		return empty, oops.E(oops.CodeUnexpected, err, "error creating default project").LogError(ctx, s.logger)
	}

	if err := requests.PublishFirstProject(ctx, tx, organizationID, project.ID); err != nil {
		return empty, oops.E(oops.CodeUnexpected, err, "error requesting role distribution").LogError(ctx, s.logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return empty, oops.E(oops.CodeUnexpected, err, "error creating default project").LogError(ctx, s.logger)
	}

	return project, nil
}

type loginState struct {
	FinalDestinationURL string `json:"final_destination_url"`
	Nonce               string `json:"nonce,omitempty"`
}

// encodeStateParam packs the post-login destination and nonce into the state
// param handed to the identity provider. The destination must already have been
// through safeRedirectPath.
func encodeStateParam(destination string, nonce string) string {
	state := loginState{
		FinalDestinationURL: destination,
		Nonce:               nonce,
	}

	jsonBytes, err := json.Marshal(state)
	if err != nil {
		return ""
	}

	return base64.RawURLEncoding.EncodeToString(jsonBytes)
}

func decodeStateParam(payload *gen.CallbackPayload) *loginState {
	if payload == nil {
		return nil
	}

	rawB64 := conv.PtrValOr(payload.State, "")
	if rawB64 == "" {
		return nil
	}

	rawJSON, err := base64.RawURLEncoding.DecodeString(rawB64)
	if err != nil {
		return nil
	}

	var state *loginState
	err = json.Unmarshal(rawJSON, &state)
	if err != nil {
		return nil
	}

	return state
}

// generateNonce produces a cryptographically random 16-byte hex string for use
// as the OAuth state nonce.
func generateNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func nonceKey(nonce string) string {
	return "auth:login_nonce:" + nonce
}

// signupIntent is what the user supplied on the sign-up page before
// authenticating. It lives only for the duration of the identity-provider round
// trip: if the user abandons the flow it expires with the nonce and nothing was
// created.
//
// Deliberately growable. Adding fields later (campaign attribution, plan) is
// additive — this is short-lived, so there is no migration and no back-compat
// window.
//
// No serialization tag, deliberately. The cache marshals with msgpack, which
// keys by the Go field name and ignores `json` tags entirely, so a
// `json:"org_name"` tag here would be inert and would misdescribe the wire
// format: the stored key is "OrgName". Producer and consumer both use this
// struct, so the round trip is symmetric either way.
type signupIntent struct {
	PartnerCode string
	OrgName     string
}

// signupIntentKey namespaces the intent separately from the nonce binding.
// Folding it into the binding value would leave a nonceTTL-long window after
// deploy where in-flight nonces are the old shape and fail to decode.
func signupIntentKey(nonce string) string {
	return "auth:signup_intent:" + nonce
}

// signupAttributionKey namespaces the sign-up attribution (see
// identity.SignupAttribution) stashed against a login nonce.
func signupAttributionKey(nonce string) string {
	return "auth:signup_attribution:" + nonce
}

type supportIntent struct {
	OrganizationID string
}

func supportIntentKey(nonce string) string {
	return "auth:support_intent:" + nonce
}

// validateAuthNonce validates that the OAuth callback was initiated by a Login call
// that Speakeasy controls, preventing CSRF attacks where an attacker crafts a
// callback URL with a stolen authorization code. Without this, the state param
// is caller-controlled base64 JSON with no server-side binding — an attacker
// can forge it freely.
//
// The nonce is stored in Redis during Login with a short TTL and consumed
// (deleted) here atomically so each nonce is single-use. The stored value is
// the nonce-binding cookie that was set on the browser during Login — this
// ties the nonce to the specific browser session, preventing login CSRF.
func (s *Service) validateAuthNonce(ctx context.Context, payload *gen.CallbackPayload) (bool, error) {
	state := decodeStateParam(payload)
	if state == nil || state.Nonce == "" {
		return false, errors.New("missing or invalid state parameter")
	}

	key := nonceKey(state.Nonce)
	var storedBinding string
	if err := s.nonceStore.GetAndDelete(ctx, key, &storedBinding); err != nil {
		return false, errors.New("invalid or expired login nonce")
	}

	supportExpected := strings.HasPrefix(storedBinding, supportNonceBindingPrefix)
	if supportExpected {
		storedBinding = strings.TrimPrefix(storedBinding, supportNonceBindingPrefix)
	}

	// Verify the cookie binding matches what was stored during Login.
	// This ensures the same browser that started the login flow is
	// completing it, preventing login CSRF attacks.
	cookieBinding := nonceBindingFromContext(ctx)
	if cookieBinding == "" || subtle.ConstantTimeCompare([]byte(storedBinding), []byte(cookieBinding)) != 1 {
		return false, errors.New("login session mismatch: nonce not bound to this browser")
	}

	return supportExpected, nil
}

// buildCallbackURL constructs the OIDC redirect_uri that the IDP will send the
// user back to after authentication. Must match what Login passes to
// BuildAuthorizationURL.
func (s *Service) buildCallbackURL(ctx context.Context) string {
	returnAddress := s.platformHostURL(ctx, strings.TrimRight(s.cfg.GramServerURL, "/"))
	if s.cfg.Environment == "local" {
		returnAddress = strings.TrimRight(s.cfg.SignInRedirectURL, "/")
	}

	return returnAddress + "/rpc/auth.callback"
}

// platformHostURL returns the base URL of the extra platform host (see
// GRAM_PLATFORM_HOSTS) the request arrived on, and fallback for every other
// request. Login cookies are host-only, so a login started on such a host has
// to call back and land on that same host. Only hosts the custom-domains
// middleware classified as platform qualify, never the raw Host header, and
// the configured server host keeps using fallback, so its behaviour and the
// local site URL override are unchanged.
func (s *Service) platformHostURL(ctx context.Context, fallback string) string {
	origin, ok := requestorigin.FromContext(ctx)
	if !ok || origin.Surface != requestorigin.SurfacePlatform || origin.BaseURL == "" {
		return fallback
	}
	if origin.BaseURL == strings.TrimRight(s.cfg.GramServerURL, "/") {
		return fallback
	}
	return origin.BaseURL
}

// callbackRedirectURL determines the redirect location after authentication.
// The state param is not signed, so a caller can hand the callback any
// destination it likes; safeRedirectPath is what keeps that destination on the
// dashboard's own origin. If no usable redirect is found, fall back to
// SignInRedirectURL.
func (s *Service) callbackRedirectURL(
	ctx context.Context,
	payload *gen.CallbackPayload,
) string {
	location := s.destinationFromState(payload)

	if location != "" {
		msg := fmt.Sprintf("Found destination URL in state: '%s'", location)
		s.logger.InfoContext(ctx, msg)

		return location
	}

	return s.platformHostURL(ctx, s.cfg.SignInRedirectURL)
}

// destinationFromState extracts the sanitized post-login destination carried
// through the IDP round trip, or "" when the state holds none worth honoring.
func (s *Service) destinationFromState(payload *gen.CallbackPayload) string {
	state := decodeStateParam(payload)
	if state == nil {
		return ""
	}
	return safeRedirectPath(state.FinalDestinationURL, s.siteOrigin)
}
