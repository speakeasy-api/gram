package organizations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	backoff "github.com/cenkalti/backoff/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/workos/workos-go/v6/pkg/workos_errors"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/organizations/server"
	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/gen/types"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agentownership"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/signins"
	telemrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	svix "github.com/svix/svix-webhooks/go"
	"github.com/svix/svix-webhooks/go/models"
)

const (
	defaultInviteExpiryDays = 7

	// enterpriseAdminOnboardingCachePrefix scopes idempotency markers for
	// enterprise admin onboarding emails in Redis.
	enterpriseAdminOnboardingCachePrefix = "enterprise-admin-onboarding:sent:"

	// enterpriseAdminOnboardingIdempotencyTTL suppresses duplicate onboarding
	// emails to the same recipient for the same organization for 24 hours,
	// matching the provider idempotency window.
	enterpriseAdminOnboardingIdempotencyTTL = 24 * time.Hour

	// enterpriseAdminOnboardingSendTimeout bounds one recipient's provider
	// send. It is shorter than enterpriseAdminOnboardingDeliveryLease so a
	// request finishes its send while it holds the recipient's lease.
	enterpriseAdminOnboardingSendTimeout = 30 * time.Second

	// enterpriseAdminOnboardingDeliveryLease is how long one request owns a
	// recipient's delivery before another request may claim it. A claim left
	// by a stopped process or a failed release expires after this lease. A
	// send that outlives it is covered by the provider idempotency key, which
	// deduplicates the same recipient and organization for 24 hours.
	enterpriseAdminOnboardingDeliveryLease = 2 * time.Minute

	// enterpriseAdminOnboardingCacheTimeout bounds the detached Redis lease
	// release after an email send fails.
	enterpriseAdminOnboardingCacheTimeout = 10 * time.Second

	// onboardingDeliveryMarkTimeout bounds one detached "sent" marker write
	// after an email is delivered. All attempts together stay well inside
	// enterpriseAdminOnboardingDeliveryLease.
	onboardingDeliveryMarkTimeout = 3 * time.Second

	// maxOnboardingDeliveryMarkAttempts is how many times a request tries to
	// write the "sent" marker after a delivered email.
	maxOnboardingDeliveryMarkAttempts = 3

	// onboardingDeliveryMarkBackoff is the delay before the second marker
	// write attempt; later attempts wait up to twice as long.
	onboardingDeliveryMarkBackoff = 200 * time.Millisecond

	// maxOnboardingDeliveryClaimAttempts allows one immediate retry when a
	// concurrent pending send releases its lease between SetIfAbsent and Get.
	maxOnboardingDeliveryClaimAttempts = 2

	// onboardingDeliveryLeasePrefix marks a cache value as a delivery lease
	// owned by the request whose token follows the prefix.
	onboardingDeliveryLeasePrefix = "pending:"

	// onboardingDeliverySent marks a recipient whose onboarding email the
	// provider accepted within enterpriseAdminOnboardingIdempotencyTTL.
	onboardingDeliverySent = "sent"

	// Suppressed occurrences are terminal without claiming delivery.
	onboardingDeliverySuppressed = "suppressed"

	// onboardingDeliveryUnownedClaim is a claim value with no owner token and a
	// 24-hour lifetime. A request replaces it with its own short lease, so an
	// abandoned unowned claim does not block the recipient; the provider
	// idempotency key deduplicates a send that overlaps one still in flight.
	onboardingDeliveryUnownedClaim = "pending"
)

// onboardingDeliveryCache is the cache capability onboarding email delivery
// needs: an atomic claim, an atomic takeover of an unowned claim, and a
// release that deletes only the caller's lease.
type onboardingDeliveryCache interface {
	cache.ConditionalCache
	cache.CompareAndSwapCache
}

// OrganizationProvider is the WorkOS surface the organizations service uses.
// *workos.Client implements it.
type OrganizationProvider interface {
	DeleteOrganizationMembership(ctx context.Context, workosMembershipID string) error
	CreateOrganizationMembership(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*workos.Member, error)
	GetOrgMembership(ctx context.Context, workosUserID, workosOrgID string) (*workos.Member, error)
	UpdateMemberRoles(ctx context.Context, membershipID string, roleSlugs []string) (*workos.Member, error)
	GetOrganizationDomainPolicy(ctx context.Context, workosOrgID string) (*workos.OrganizationDomainPolicy, error)
	ListRoles(ctx context.Context, workosOrgID string) ([]workos.Role, error)
	GenerateAdminPortalLink(ctx context.Context, workosOrgID string, intent workos.PortalIntent, opts workos.GenerateAdminPortalLinkOpts) (string, error)
	ListConnections(ctx context.Context, organizationID string) ([]workos.Connection, error)
	ListDirectories(ctx context.Context, organizationID string) ([]workos.Directory, error)
}

var _ OrganizationProvider = (*workos.Client)(nil)

// InviteIdentityProvider handles invitee identity verification and user upsert
// through the same resolver used by the normal auth flow.
type InviteIdentityProvider interface {
	AuthenticateWithMagicAuth(ctx context.Context, email string) (*identity.IDPUserInfo, error)
	UpsertUserFromIDP(ctx context.Context, idpUser *identity.IDPUserInfo) (string, error)
}

type orgFeatureChecker interface {
	// Uncached: revocation must gate the very next portal link request.
	IsFeatureEnabledUncached(ctx context.Context, organizationID string, feature productfeatures.Feature) (bool, error)
	UpdateFeatureCache(ctx context.Context, organizationID string, feature productfeatures.Feature, enabled bool)
}

type onboardingTelemetry interface {
	CaptureEvent(ctx context.Context, eventName string, distinctID string, eventProperties map[string]any) error
	IdentifyUser(ctx context.Context, distinctID string, properties map[string]any) error
}

// HookEventReader is the subset of the telemetry repo used by the onboarding
// wizard's verifyOnboardingHooksSetup poll. Decoupled from a concrete repo so
// tests can stub it.
type HookEventReader interface {
	ListRecentHookEventsForOnboarding(ctx context.Context, arg telemrepo.ListRecentHookEventsForOnboardingParams) ([]telemrepo.RecentHookEvent, error)
	CountRecentHookEventsForOnboarding(ctx context.Context, projectIDs []string, sinceUnixNano int64) (uint64, error)
}

// EmailSender dispatches typed organization transactional emails.
type EmailSender interface {
	SendForOrganization(context.Context, string, string, email.Template) error
	SendIdempotentForOrganization(context.Context, string, string, string, email.Template) error
	AddToAudience(context.Context, string, string)
}

type Service struct {
	logger            *slog.Logger
	tracer            trace.Tracer
	db                *pgxpool.Pool
	auth              *auth.Auth
	authz             *authz.Engine
	cache             cache.Cache
	sessions          *sessions.Manager
	orgs              OrganizationProvider
	invite            InviteIdentityProvider
	features          orgFeatureChecker
	hooks             HookEventReader // optional; nil disables verifyOnboardingHooksSetup
	email             EmailSender
	trial             trialemails.Notifier
	trialBundleSeeder auth.EnterpriseTrialBundleSeeder
	posthog           onboardingTelemetry
	growth            *growthsignals.Emitter
	siteURL           string            // frontend URL; used for post-callback browser redirects
	orgHosts          *orghost.Resolver // resolves the host of links sent by email
	audit             *audit.Logger
	svix              *svix.Svix
	deliverer         *signins.Deliverer
}

var _ gen.Service = (*Service)(nil)

var _ gen.Auther = (*Service)(nil)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, cacheStore cache.Cache, sessionMgr *sessions.Manager, orgs OrganizationProvider, invite InviteIdentityProvider, features orgFeatureChecker, hooks HookEventReader, authzEngine *authz.Engine, emailService EmailSender, trialNotifier trialemails.Notifier, trialBundleSeeder auth.EnterpriseTrialBundleSeeder, posthog onboardingTelemetry, growthEmitter *growthsignals.Emitter, siteURL string, orgHosts *orghost.Resolver, auditLogger *audit.Logger, svix *svix.Svix) *Service {
	logger = logger.With(attr.SlogComponent("organizations"))
	if trialNotifier == nil {
		trialNotifier = trialemails.NoopNotifier{}
	}

	return &Service{
		logger:            logger,
		tracer:            tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/organizations"),
		db:                db,
		auth:              auth.New(logger, db, sessionMgr, authzEngine),
		authz:             authzEngine,
		cache:             cacheStore,
		sessions:          sessionMgr,
		orgs:              orgs,
		invite:            invite,
		features:          features,
		hooks:             hooks,
		email:             emailService,
		trial:             trialNotifier,
		trialBundleSeeder: trialBundleSeeder,
		posthog:           posthog,
		growth:            growthEmitter,
		siteURL:           siteURL,
		orgHosts:          orgHosts,
		audit:             auditLogger,
		svix:              svix,
		deliverer:         signins.NewDeliverer(logger, noop.NewMeterProvider(), db, nil, sessionMgr, sessionMgr),
	}
}

const inviteCallbackPath = "/rpc/organizations.inviteCallback"
const setupCallbackPath = "/v1/setup/callback"

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)

	// Raw HTTP handlers for Speakeasy invite links. Opening the link shows a
	// confirmation page and changes nothing; its form posts the acceptance.
	mux.Handle("GET", inviteCallbackPath, service.handleInviteConfirmation)
	mux.Handle("POST", inviteCallbackPath, service.handleInviteCallback)

	// Raw HTTP handler for onboarding setup portal callback.
	// WorkOS success_url redirects here; we verify the setup state and redirect
	// to the appropriate wizard step in the dashboard.
	mux.Handle("GET", setupCallbackPath, service.handleSetupCallback)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) Get(ctx context.Context, _ *gen.GetPayload) (res *gen.Organization, err error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, s.logger)
	}

	return &gen.Organization{
		ID:                org.ID,
		Name:              org.Name,
		Slug:              types.Slug(org.Slug),
		AccountType:       org.GramAccountType,
		WebhooksOnboarded: org.SvixAppID.String != "",
		WebhooksEnabled:   org.WebhooksEnabled.Bool && org.SvixAppID.String != "",
		CreatedAt:         org.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:         org.UpdatedAt.Time.Format(time.RFC3339),
	}, nil
}

func (s *Service) SendInvite(ctx context.Context, payload *gen.SendInvitePayload) (*gen.OrganizationInvitation, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
	)
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	// An invitation grants membership with a role and stays redeemable after
	// the session ends. A support session may send one, because staff invite
	// the first member of an organization they set up, and the invitation
	// names the staff member as the inviter. A legacy impersonated session
	// would send it as the customer's user, so it cannot.
	if contextvalues.IsLegacyImpersonatedSession(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "sending an invitation is not available while impersonating a user").LogWarn(ctx, logger)
	}

	normalizedEmail, validEmail := email.NormalizeMailbox(payload.Email)
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.OrganizationInviteEmail(normalizedEmail),
	)

	emailDomain, ok := inviteEmailDomain(normalizedEmail)
	if !validEmail || !ok {
		return nil, oops.E(oops.CodeBadRequest, nil, "email must be a valid email address").LogWarn(ctx, logger)
	}

	_, err = userrepo.New(s.db).GetConnectedUserByEmail(ctx, userrepo.GetConnectedUserByEmailParams{
		Email:          normalizedEmail,
		OrganizationID: ac.ActiveOrganizationID,
	})
	switch {
	case err == nil:
		return nil, oops.E(oops.CodeConflict, nil, "user is already a member of this organization").LogError(ctx, logger)
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "check organization membership").LogError(ctx, logger)
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get organization metadata").LogError(ctx, logger)
	}
	if workosOrgID := conv.FromPGTextOrEmpty[string](org.WorkosID); workosOrgID != "" {
		if err := s.ensureInviteEmailDomainAllowed(ctx, logger, workosOrgID, emailDomain); err != nil {
			return nil, err
		}
	}

	rawToken, tokenHash, err := generateInviteToken()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate invite token").LogError(ctx, logger)
	}

	roleSlug := pgtype.Text{String: "", Valid: false}
	if payload.RoleID != nil && *payload.RoleID != "" {
		roleSlug, err = s.resolveInviteRoleSlug(ctx, ac.ActiveOrganizationID, *payload.RoleID, logger)
		if err != nil {
			return nil, err
		}
		span.AddEvent("invite.role_resolved", trace.WithAttributes(attr.OrganizationInviteRoleSlug(roleSlug.String)))
	}

	// Expire stale invites and create the new one in a single transaction so
	// a concurrent request cannot slip in between and claim the unique index.
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback is no-op after commit

	txRepo := orgrepo.New(tx)

	// Transition any expired-but-still-pending invites to 'expired' state so
	// the partial unique index (org_id, email) WHERE state = 'pending' does
	// not block re-inviting after an invite naturally expires.
	if err := txRepo.ExpireStaleInvitations(ctx, orgrepo.ExpireStaleInvitationsParams{
		OrganizationID: ac.ActiveOrganizationID,
		Email:          normalizedEmail,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "expire stale invitations").LogError(ctx, logger)
	}

	row, err := txRepo.CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: ac.ActiveOrganizationID,
		Email:          normalizedEmail,
		TokenHash:      tokenHash,
		InviterUserID:  conv.ToPGText(ac.UserID),
		RoleSlug:       roleSlug,
		ExpiresInDays:  int32(defaultInviteExpiryDays),
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation && pgErr.ConstraintName == "organization_invitations_org_email_pending_key" {
			return nil, oops.E(oops.CodeConflict, nil, "an invitation is already pending for this email").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create invitation").LogError(ctx, logger)
	}
	span.SetAttributes(attr.OrganizationInviteID(row.ID.String()))
	span.AddEvent("invite.created", trace.WithAttributes(
		attr.OrganizationInviteID(row.ID.String()),
		attr.OrganizationInviteEmail(normalizedEmail),
	))

	if err := s.audit.LogOrganizationInviteCreate(ctx, tx, audit.LogOrganizationInviteCreateEvent{
		OrganizationID:   ac.ActiveOrganizationID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName: ac.Email,
		ActorSlug:        nil,
		InvitationURN:    urn.NewOrganizationInvitation(row.ID),
		InviteeEmail:     row.Email,
		RoleSlug:         conv.FromPGText[string](row.RoleSlug),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization invitation creation").LogError(ctx, logger)
	}

	inviteLink := ""
	if s.email != nil {
		inviteURL, err := url.Parse(s.orgHosts.ServerURL(org.DefaultHost).String() + inviteCallbackPath)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build invite link").LogError(ctx, logger)
		}
		q := inviteURL.Query()
		q.Set("invite_token", rawToken)
		inviteURL.RawQuery = q.Encode()
		inviteLink = inviteURL.String()
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit invitation").LogError(ctx, logger)
	}

	if s.email != nil {
		// Look up inviter display name + email and org name for the email template.
		inviterName, inviterEmail := ac.UserID, ""
		if u, err := userrepo.New(s.db).GetUser(ctx, ac.UserID); err == nil {
			inviterName = strings.TrimSpace(u.DisplayName)
			inviterEmail = strings.TrimSpace(u.Email)
			if inviterName == "" {
				inviterName = inviterEmail
			}
			if inviterName == "" {
				inviterName = ac.UserID
			}
		}
		orgName := ac.ActiveOrganizationID
		if org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID); err == nil {
			orgName = org.Name
		}

		if err := s.email.SendForOrganization(ctx, ac.ActiveOrganizationID, row.Email, email.TeamInvite{
			InviteLink:       inviteLink,
			OrganizationName: orgName,
			InviterName:      inviterName,
			InviterEmail:     inviterEmail,
		}); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				span.AddEvent("invite.email_suppressed")
				result := dbInvitationToGen(&row, &ac.UserID)
				delivery := "suppressed"
				result.EmailDelivery = &delivery
				return result, nil
			}
			if errors.Is(err, email.ErrSendBudgetExceeded) {
				span.AddEvent("invite.email_suppressed_by_budget")
				// The invitee receives no link, so the invitation is revoked
				// and the caller is told to retry later.
				s.revokeUndeliveredInvite(ctx, logger, row.ID)
				return nil, oops.E(oops.CodeRateLimitExceeded, err, "Too many invitation emails were sent recently. Try again later.").LogWarn(ctx, logger,
					attr.SlogOrganizationInviteID(row.ID.String()),
				)
			} else {
				span.RecordError(err)
				span.AddEvent("invite.email_failed")
				// Revoke the invite so the user can retry — the invitee never
				// received the invite link so the invite is useless.
				s.revokeUndeliveredInvite(ctx, logger, row.ID)
				return nil, oops.E(oops.CodeUnexpected, err, "failed to send invite email").LogError(ctx, logger)
			}
		}
	}

	result := dbInvitationToGen(&row, &ac.UserID)
	delivery := "sent"
	if s.email == nil {
		delivery = "disabled"
	} else if sender, ok := s.email.(interface{ Enabled() bool }); ok && !sender.Enabled() {
		delivery = "disabled"
	}
	span.AddEvent("invite.email_" + delivery)
	result.EmailDelivery = &delivery
	return result, nil
}

// revokeUndeliveredInviteTimeout bounds revocation of an invitation whose
// email was not sent.
const revokeUndeliveredInviteTimeout = 5 * time.Second

// revokeUndeliveredInvite revokes an invitation whose email was not sent, so a
// retry does not conflict with its pending row. It runs under a bounded context
// independent of the request, so a canceled request still frees the slot.
func (s *Service) revokeUndeliveredInvite(ctx context.Context, logger *slog.Logger, inviteID uuid.UUID) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeUndeliveredInviteTimeout)
	defer cancel()
	if err := orgrepo.New(s.db).RevokeInvitation(revokeCtx, inviteID); err != nil {
		logger.ErrorContext(ctx, "revoke undelivered invitation",
			attr.SlogError(err),
			attr.SlogOrganizationInviteID(inviteID.String()),
		)
	}
}

func (s *Service) ensureInviteEmailDomainAllowed(ctx context.Context, logger *slog.Logger, workosOrgID string, emailDomain string) error {
	policy, err := s.orgs.GetOrganizationDomainPolicy(ctx, workosOrgID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get organization trusted domains").LogError(ctx, logger)
	}
	if policy == nil {
		return nil
	}

	hasTrustedDomains := false
	trustedDomains := make([]string, 0, len(policy.Domains))
	for _, domain := range policy.Domains {
		trustedDomain := normalizeInviteDomain(domain.Domain)
		if trustedDomain == "" {
			continue
		}
		hasTrustedDomains = true
		trustedDomains = append(trustedDomains, trustedDomain)
		if trustedDomain == emailDomain {
			return nil
		}
	}
	if !hasTrustedDomains {
		return nil
	}

	return oops.E(oops.CodeBadRequest, nil, "invite email must use one of this organization's trusted domains: %s", strings.Join(trustedDomains, ", ")).LogError(ctx, logger)
}

func (s *Service) resolveInviteRoleSlug(ctx context.Context, organizationID string, roleID string, logger *slog.Logger) (pgtype.Text, error) {
	if strings.TrimSpace(roleID) == "" {
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeBadRequest, nil, "role id is required").LogError(ctx, logger)
	}

	// The dashboard sends a Speakeasy local role UUID (as returned by
	// /rpc/access.listRoles). Resolve it against the local roles table to
	// recover the WorkOS slug stored on the invite for acceptance time.
	roleUUID, err := uuid.Parse(roleID)
	if err != nil {
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeBadRequest, nil, "role not found").LogError(ctx, logger)
	}

	role, err := accessrepo.New(s.db).GetOrganizationRoleByID(ctx, accessrepo.GetOrganizationRoleByIDParams{
		OrganizationID: organizationID,
		ID:             roleUUID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeBadRequest, nil, "role not found").LogError(ctx, logger)
	case err != nil:
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeUnexpected, err, "get role for invite").LogError(ctx, logger)
	}

	return conv.ToPGText(role.WorkosSlug), nil
}

func (s *Service) RevokeInvite(ctx context.Context, payload *gen.RevokeInvitePayload) error {
	ac, err := s.authContext(ctx)
	if err != nil {
		return err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
		attr.SlogOrganizationInviteID(payload.InvitationID),
	)
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return err
	}

	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.OrganizationInviteID(payload.InvitationID),
	)

	inviteID, err := uuid.Parse(payload.InvitationID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid invitation id").LogError(ctx, logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	txRepo := orgrepo.New(tx)
	invite, err := txRepo.GetInvitationByID(ctx, inviteID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.C(oops.CodeNotFound).LogError(ctx, logger)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "get invitation").LogError(ctx, logger)
	}
	if invite.OrganizationID != ac.ActiveOrganizationID {
		return oops.E(oops.CodeForbidden, nil, "invitation does not belong to this organization").LogError(ctx, logger)
	}

	span.SetAttributes(
		attr.OrganizationInviteEmail(invite.Email),
		attr.OrganizationInviteState(invite.State),
	)

	beforeSnapshot := dbInvitationToGen(&invite, conv.FromPGText[string](invite.InviterUserID))
	row, err := txRepo.RevokeInvitationForOrganization(ctx, orgrepo.RevokeInvitationForOrganizationParams{
		ID:             inviteID,
		OrganizationID: ac.ActiveOrganizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "revoke invitation").LogError(ctx, logger)
	}

	if err := s.auditInvitationRevoked(ctx, tx, ac, beforeSnapshot, &row); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log organization invitation revocation").LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit invitation revocation").LogError(ctx, logger)
	}

	span.AddEvent("invite.revoked")
	return nil
}

// revokePendingInvitationTx revokes the active organization's live invitation
// to inviteeEmail, if there is one, in the caller's transaction.
func (s *Service) revokePendingInvitationTx(ctx context.Context, tx pgx.Tx, ac *contextvalues.AuthContext, inviteeEmail string) error {
	repo := orgrepo.New(tx)
	invite, err := repo.LockPendingInvitationForEmail(ctx, orgrepo.LockPendingInvitationForEmailParams{
		OrganizationID: ac.ActiveOrganizationID,
		Email:          conv.NormalizeEmail(inviteeEmail),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get pending invitation: %w", err)
	}

	row, err := repo.RevokeInvitationForOrganization(ctx, orgrepo.RevokeInvitationForOrganizationParams{
		ID:             invite.ID,
		OrganizationID: ac.ActiveOrganizationID,
	})
	if err != nil {
		return fmt.Errorf("revoke invitation: %w", err)
	}

	return s.auditInvitationRevoked(ctx, tx, ac, dbInvitationToGen(&invite, conv.FromPGText[string](invite.InviterUserID)), &row)
}

// auditInvitationRevoked records that the caller revoked an invitation.
func (s *Service) auditInvitationRevoked(ctx context.Context, tx pgx.Tx, ac *contextvalues.AuthContext, before *gen.OrganizationInvitation, revoked *orgrepo.OrganizationInvitation) error {
	if err := s.audit.LogOrganizationInviteRevoke(ctx, tx, audit.LogOrganizationInviteRevokeEvent{
		OrganizationID:           ac.ActiveOrganizationID,
		Actor:                    urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:         ac.Email,
		ActorSlug:                nil,
		InvitationURN:            urn.NewOrganizationInvitation(revoked.ID),
		InviteeEmail:             revoked.Email,
		InvitationSnapshotBefore: before,
		InvitationSnapshotAfter:  dbInvitationToGen(revoked, conv.FromPGText[string](revoked.InviterUserID)),
	}); err != nil {
		return fmt.Errorf("audit invitation revocation: %w", err)
	}
	return nil
}

func (s *Service) UpdateInviteRole(ctx context.Context, payload *gen.UpdateInviteRolePayload) (*gen.OrganizationInvitation, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
		attr.SlogOrganizationInviteID(payload.InvitationID),
		attr.SlogAccessRoleID(payload.RoleID),
	)
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "changing an invitation's role"); err != nil {
		return nil, err
	}

	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.OrganizationInviteID(payload.InvitationID),
		attr.AccessRoleID(payload.RoleID),
	)

	inviteID, err := uuid.Parse(payload.InvitationID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid invitation id").LogError(ctx, logger)
	}

	repo := orgrepo.New(s.db)
	invite, err := repo.GetInvitationByID(ctx, inviteID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound).LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get invitation").LogError(ctx, logger)
	}
	if invite.OrganizationID != ac.ActiveOrganizationID {
		return nil, oops.E(oops.CodeForbidden, nil, "invitation does not belong to this organization").LogError(ctx, logger)
	}
	if invite.State != "pending" {
		return nil, oops.E(oops.CodeBadRequest, nil, "invitation is not pending").LogError(ctx, logger)
	}
	if invite.ExpiresAt.Valid && !invite.ExpiresAt.Time.After(time.Now()) {
		return nil, oops.E(oops.CodeBadRequest, nil, "invitation is expired").LogError(ctx, logger)
	}

	roleSlug, err := s.resolveInviteRoleSlug(ctx, ac.ActiveOrganizationID, payload.RoleID, logger)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	txRepo := orgrepo.New(tx)
	beforeSnapshot := dbInvitationToGen(&invite, conv.FromPGText[string](invite.InviterUserID))
	row, err := txRepo.UpdateInvitationRole(ctx, orgrepo.UpdateInvitationRoleParams{
		ID:             inviteID,
		OrganizationID: ac.ActiveOrganizationID,
		RoleSlug:       roleSlug,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound).LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "update invitation role").LogError(ctx, logger)
	}

	afterSnapshot := dbInvitationToGen(&row, conv.FromPGText[string](row.InviterUserID))
	if err := s.audit.LogOrganizationInviteRoleUpdate(ctx, tx, audit.LogOrganizationInviteRoleUpdateEvent{
		OrganizationID:           ac.ActiveOrganizationID,
		Actor:                    urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:         ac.Email,
		ActorSlug:                nil,
		InvitationURN:            urn.NewOrganizationInvitation(row.ID),
		InviteeEmail:             row.Email,
		InvitationSnapshotBefore: beforeSnapshot,
		InvitationSnapshotAfter:  afterSnapshot,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization invitation role update").LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit invitation role update").LogError(ctx, logger)
	}

	span.AddEvent("invite.role_updated", trace.WithAttributes(attr.OrganizationInviteRoleSlug(roleSlug.String)))
	return afterSnapshot, nil
}

func (s *Service) ListInvites(ctx context.Context, _ *gen.ListInvitesPayload) (*gen.ListInvitesResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
	)

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	rows, err := orgrepo.New(s.db).ListPendingInvitations(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list invitations").LogError(ctx, logger)
	}

	out := make([]*gen.OrganizationInvitation, 0, len(rows))
	for i := range rows {
		inviterID := conv.FromPGText[string](rows[i].InviterUserID)
		out = append(out, dbInvitationToGen(&rows[i], inviterID))
	}
	return &gen.ListInvitesResult{Invitations: out}, nil
}

// ListUsers returns Speakeasy organization members from organization_user_relationships.
// That table is the in-app source of truth for roster and RemoveUser; WorkOS owns
// invite/membership lifecycle but the dashboard "team" list should match what Speakeasy authorizes.
func (s *Service) ListUsers(ctx context.Context, _ *gen.ListUsersPayload) (*gen.ListUsersResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	rows, err := orgrepo.New(s.db).ListOrganizationUsers(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organization users").LogError(ctx, s.logger)
	}

	out := make([]*gen.OrganizationUser, 0, len(rows))
	for i := range rows {
		out = append(out, organizationUserToGen(&rows[i]))
	}
	return &gen.ListUsersResult{Users: out}, nil
}

func (s *Service) RemoveUser(ctx context.Context, payload *gen.RemoveUserPayload) error {
	ac, workosOrgID, err := s.orgContext(ctx)
	if err != nil {
		return err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
	)
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return err
	}

	if payload.UserID == ac.UserID {
		return oops.E(oops.CodeBadRequest, nil, "cannot remove yourself from the organization").LogError(ctx, logger)
	}

	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	removalRevokes := s.sessions.SignInEnforced(ctx, ac.ActiveOrganizationID)
	removedEmail := ""
	if removalRevokes {
		removedEmail = s.memberEmail(ctx, payload.UserID)
	}

	var prelockWorkOSUserID string
	if preRel, err := orgrepo.New(s.db).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: ac.ActiveOrganizationID,
		UserID:         conv.ToPGText(payload.UserID),
	}); err == nil && preRel.WorkosUserID.Valid {
		prelockWorkOSUserID = preRel.WorkosUserID.String
	}
	if prelockWorkOSUserID == "" {
		if preUser, err := userrepo.New(s.db).GetUser(ctx, payload.UserID); err == nil && preUser.WorkosID.Valid {
			prelockWorkOSUserID = preUser.WorkosID.String
		}
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	qtx := orgrepo.New(tx)

	if prelockWorkOSUserID != "" {
		if err := qtx.LockOrganizationWorkOSUserMembership(ctx, orgrepo.LockOrganizationWorkOSUserMembershipParams{
			OrganizationID: ac.ActiveOrganizationID,
			WorkosUserID:   prelockWorkOSUserID,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock organization workos user membership").LogError(ctx, logger)
		}
	}

	if err := qtx.LockOrganizationUserMembership(ctx, orgrepo.LockOrganizationUserMembershipParams{
		OrganizationID: ac.ActiveOrganizationID,
		UserID:         payload.UserID,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock organization user membership").LogError(ctx, logger)
	}

	rel, err := qtx.GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: ac.ActiveOrganizationID,
		UserID:         conv.ToPGText(payload.UserID),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "user is not a member of this organization").LogError(ctx, logger)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "get organization user relationship").LogError(ctx, logger)
	}

	user, err := userrepo.New(tx).GetUser(ctx, payload.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get user").LogError(ctx, logger)
	}

	workosUserID := conv.FromPGTextOrEmpty[string](rel.WorkosUserID)
	if workosUserID == "" {
		workosUserID = conv.FromPGTextOrEmpty[string](user.WorkosID)
	}

	membershipID := conv.FromPGTextOrEmpty[string](rel.WorkosMembershipID)
	if membershipID == "" {
		if workosUserID != "" {
			member, err := s.orgs.GetOrgMembership(ctx, workosUserID, workosOrgID)
			if err != nil {
				return oops.E(oops.CodeUnexpected, err, "remove user").LogError(ctx, logger)
			}
			if member != nil && member.ID != "" {
				membershipID = member.ID
			}
		} else {
			logger.WarnContext(ctx, "skipping WorkOS membership lookup: no workos_user_id on relationship or user",
				attr.SlogUserID(payload.UserID),
				attr.SlogWorkOSOrganizationID(workosOrgID),
			)
		}
	}

	removed, err := qtx.RemoveOrganizationUserRelationship(ctx, orgrepo.RemoveOrganizationUserRelationshipParams{
		ID:                 rel.ID,
		OrganizationID:     ac.ActiveOrganizationID,
		WorkosUserID:       conv.ToPGTextEmpty(workosUserID),
		WorkosMembershipID: conv.ToPGTextEmpty(membershipID),
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete organization user relationship").LogError(ctx, logger)
	}
	if removed.WorkosUserID.Valid && removed.WorkosUserID.String != "" {
		workosUserID = removed.WorkosUserID.String
	}
	if removed.WorkosMembershipID.Valid && removed.WorkosMembershipID.String != "" {
		membershipID = removed.WorkosMembershipID.String
	}

	if err := qtx.DeleteOrganizationRoleAssignmentsForUser(ctx, orgrepo.DeleteOrganizationRoleAssignmentsForUserParams{
		OrganizationID: ac.ActiveOrganizationID,
		UserID:         conv.ToPGText(payload.UserID),
		WorkosUserID:   conv.ToPGTextEmpty(workosUserID),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete organization role assignments").LogError(ctx, logger)
	}

	// Regaining access takes an invitation issued after the removal.
	if err := s.revokePendingInvitationTx(ctx, tx, ac, user.Email); err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke pending invitation").LogError(ctx, logger)
	}

	if err := agentownership.LatchOwnerLossByMembership(
		ctx, tx, ac.ActiveOrganizationID, payload.UserID,
		agentownership.OwnerReassignmentReasonMembershipLost,
		urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID), ac.Email,
	); err != nil {
		return oops.E(oops.CodeUnexpected, err, "latch agents after owner membership loss").LogError(ctx, logger)
	}

	// Removal revokes the member's sign-ins and grants here, as
	// revokeMemberSignIns does, wherever enforcement is on.
	var revoked signins.Revoked
	if removalRevokes {
		if revoked, err = s.revokeMember(ctx, tx, ac, payload.UserID, removedEmail); err != nil {
			return oops.E(oops.CodeUnexpected, err, "revoke removed member's sign-ins").LogError(ctx, logger)
		}
	}

	if membershipID != "" {
		if err := s.deleteRemoteOrganizationMembership(ctx, workosUserID, workosOrgID, membershipID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "remove user").LogError(ctx, logger)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	if err := s.sessions.InvalidateUserInfoCache(ctx, payload.UserID); err != nil {
		logger.WarnContext(ctx, "failed to invalidate user info cache after member removal",
			attr.SlogError(err),
			attr.SlogUserID(payload.UserID),
		)
	}

	if removalRevokes {
		s.afterMemberRevoked(ctx, ac.ActiveOrganizationID, revoked)
	}

	return nil
}

// deleteRemoteOrganizationMembership deletes membershipID in WorkOS. A 404 is
// treated as idempotent after verifying via GetOrgMembership that no
// replacement membership exists for the user and organization.
func (s *Service) deleteRemoteOrganizationMembership(ctx context.Context, workosUserID, workosOrgID, membershipID string) error {
	err := s.orgs.DeleteOrganizationMembership(ctx, membershipID)
	if err == nil {
		return nil
	}
	if !workos.IsNotFound(err) {
		return fmt.Errorf("delete WorkOS organization membership %q: %w", membershipID, err)
	}
	if workosUserID == "" {
		return nil
	}

	member, lookupErr := s.orgs.GetOrgMembership(ctx, workosUserID, workosOrgID)
	if lookupErr != nil {
		return fmt.Errorf("recheck WorkOS organization membership after not-found: %w", lookupErr)
	}
	if member == nil || member.ID == "" || member.ID == membershipID {
		return nil
	}
	if delErr := s.orgs.DeleteOrganizationMembership(ctx, member.ID); delErr != nil && !workos.IsNotFound(delErr) {
		return fmt.Errorf("delete replacement WorkOS organization membership %q: %w", member.ID, delErr)
	}
	return nil
}

func (s *Service) EnableWebhooks(ctx context.Context, payload *gen.EnableWebhooksPayload) (err error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "enabling webhooks"); err != nil {
		return err
	}

	logger := s.logger
	orgID := ac.ActiveOrganizationID

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, s.logger)
	}

	appID := conv.FromPGTextOrEmpty[string](org.SvixAppID)

	if appID == "" {
		app, err := s.svix.Application.GetOrCreate(ctx, models.ApplicationIn{
			Name:         ac.OrganizationSlug,
			Uid:          &orgID,
			Metadata:     &map[string]string{},
			RateLimit:    nil,
			ThrottleRate: nil,
		}, nil)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to create or get webhook connection").LogError(ctx, logger)
		}
		appID = app.Id
	}

	if appID == "" {
		return oops.E(oops.CodeUnexpected, nil, "malformed webhook connection details").LogError(ctx, logger)
	}

	logger = logger.With(attr.SlogOrganizationID(orgID), attr.SlogSvixAppID(appID))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to access organization details").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	var updated bool
	row, err := orgrepo.New(s.db).UpsertSvixAppID(ctx, orgrepo.UpsertSvixAppIDParams{
		ID:        orgID,
		SvixAppID: conv.ToPGText(appID),
	})
	switch {
	case err == nil:
		if row.PreviousSvixAppID.String != "" && row.PreviousSvixAppID.String != appID {
			logger.ErrorContext(ctx, "overwriting existing svix application id",
				attr.SlogSvixPreviousAppID(row.PreviousSvixAppID.String),
			)
		}
		updated = true
	case errors.Is(err, pgx.ErrNoRows):
		stored := conv.FromPGTextOrEmpty[string](row.SvixAppID)
		if stored != appID {
			return oops.E(oops.CodeUnexpected, nil, "failed to find organization details to update").LogError(ctx, logger)
		}
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to store webhook connection details").LogError(ctx, logger)
	}

	if updated {
		if err := s.audit.LogOrganizationWebhooksToggled(ctx, dbtx, audit.LogOrganizationWebhooksToggledEvent{
			OrganizationID:   orgID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
			ActorDisplayName: ac.Email,
			ActorSlug:        nil,
			OrganizationName: org.Name,
			OrganizationSlug: org.Slug,
			WebhooksEnabled:  row.WebhooksEnabled.Bool,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to log webhook toggle event").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to save webhook connection details").LogError(ctx, logger)
	}

	return nil
}

func (s *Service) DisableWebhooks(ctx context.Context, payload *gen.DisableWebhooksPayload) (err error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return err
	}

	orgID := ac.ActiveOrganizationID
	logger := s.logger.With(attr.SlogOrganizationID(orgID))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to access organization details").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, logger)
	}

	var updated bool
	row, err := orgrepo.New(s.db).SetWebhooksEnabled(ctx, orgrepo.SetWebhooksEnabledParams{
		ID:      orgID,
		Enabled: pgtype.Bool{Bool: false, Valid: true},
	})
	switch {
	case err == nil:
		updated = true
	case errors.Is(err, pgx.ErrNoRows):
		// Org didn't have svix app id to begin with, effectively a noop
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to store webhook connection details").LogError(ctx, logger)
	}

	if updated {
		if err := s.audit.LogOrganizationWebhooksToggled(ctx, dbtx, audit.LogOrganizationWebhooksToggledEvent{
			OrganizationID:   orgID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
			ActorDisplayName: ac.Email,
			ActorSlug:        nil,
			OrganizationName: org.Name,
			OrganizationSlug: org.Slug,
			WebhooksEnabled:  row.WebhooksEnabled.Bool,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to log webhook toggle event").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to save webhook connection details").LogError(ctx, logger)
	}

	return nil
}

func (s *Service) CreatePortalSession(ctx context.Context, payload *gen.CreatePortalSessionPayload) (res *gen.CreatePortalSessionResult, err error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	// A portal session outlasts the caller's session and is used outside
	// Speakeasy, so an impersonated session cannot open one at any level.
	if err := authz.RefuseImpersonatedSession(ctx, "the webhook portal"); err != nil {
		return nil, err
	}

	// See note below on why we use this pointer to a slice. It's also partly
	// because we want to get around false-positive from ineffassign linter.
	// The empty/zero-value of this slice is harmful because it grants all
	// capabilities in svix.
	var caps *[]models.AppPortalCapability
	readCheckErr := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read())
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err == nil {
		caps = new(fullSvixAppPortalCapabilities())
	} else if readCheckErr == nil {
		caps = new(minimumSvixAppPortalCapabilities())
	} else {
		return nil, readCheckErr
	}

	logger := s.logger

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, logger)
	}

	appID := conv.FromPGTextOrEmpty[string](org.SvixAppID)
	enabled := org.WebhooksEnabled.Bool

	if appID == "" || !enabled {
		return nil, oops.E(oops.CodeBadRequest, nil, "webhooks not enabled for this organization")
	}

	session, err := s.svix.Authentication.AppPortalAccess(ctx, appID, models.AppPortalAccessIn{
		// Safeguard because an empty slice grants all capabilties and so we
		// need to use a pointer to slice to mark the absence of capabilities
		// and then default to minimum capabilities in that case.
		Capabilities: conv.PtrValOr(caps, minimumSvixAppPortalCapabilities()),
		Expiry:       new(uint64(24 * 60 * 60)),
		Application:  nil,
		FeatureFlags: nil,
		ReadOnly:     nil,
		SessionId:    nil,
	}, nil)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to create webhook portal session").LogError(ctx, logger)
	}

	return &gen.CreatePortalSessionResult{
		URL:   session.Url,
		Token: session.Token,
	}, nil
}

func (s *Service) GetOnboardingStatus(ctx context.Context, payload *gen.GetOnboardingStatusPayload) (*gen.OnboardingStatusResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, s.logger)
	}

	workosOrgID := conv.FromPGTextOrEmpty[string](org.WorkosID)
	if workosOrgID == "" {
		return &gen.OnboardingStatusResult{SsoConfigured: false, DsyncConfigured: false, DomainVerified: false, VerifiedDomains: []string{}}, nil
	}

	verifiedDomains, err := s.refreshVerifiedDomains(ctx, org.ID, workosOrgID, org.VerifiedDomains)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to check domain verification").LogError(ctx, s.logger)
	}

	connections, err := s.orgs.ListConnections(ctx, workosOrgID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to check SSO connections").LogError(ctx, s.logger)
	}

	directories, err := s.orgs.ListDirectories(ctx, workosOrgID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to check directory sync").LogError(ctx, s.logger)
	}

	return &gen.OnboardingStatusResult{
		SsoConfigured:   workos.HasActiveConnection(connections),
		DsyncConfigured: workos.HasActiveDirectory(directories),
		DomainVerified:  len(verifiedDomains) > 0,
		VerifiedDomains: verifiedDomains,
	}, nil
}

// refreshVerifiedDomains returns the organization's verified domains. An empty
// stored list is re-checked against WorkOS, so it is correct right after the
// Admin Portal and for orgs verified before the event sync tracked domains.
// The live result only fills a list that is still empty: a non-empty list is
// kept current by the event sync, which may have written a newer list since
// stored was read, so the save never overwrites it.
func (s *Service) refreshVerifiedDomains(ctx context.Context, organizationID, workosOrgID string, stored []string) ([]string, error) {
	if len(stored) > 0 {
		return stored, nil
	}

	policy, err := s.orgs.GetOrganizationDomainPolicy(ctx, workosOrgID)
	if err != nil {
		return nil, fmt.Errorf("get workos organization domains: %w", err)
	}
	verified := policy.VerifiedDomains()
	if len(verified) == 0 {
		return []string{}, nil
	}

	if err := orgrepo.New(s.db).SetVerifiedDomains(ctx, orgrepo.SetVerifiedDomainsParams{ID: organizationID, VerifiedDomains: verified}); err != nil {
		return nil, fmt.Errorf("save verified domains: %w", err)
	}
	return verified, nil
}

const verifyOnboardingHooksLimit = 50

func (s *Service) VerifyOnboardingHooksSetup(ctx context.Context, payload *gen.VerifyOnboardingHooksSetupPayload) (*gen.VerifyOnboardingHooksSetupResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	if s.hooks == nil {
		// Telemetry/ClickHouse is not wired in this binary. Return an empty result
		// so the wizard can render gracefully on local OSS setups.
		return &gen.VerifyOnboardingHooksSetupResult{Events: []*gen.OnboardingHookEvent{}, LatestUnixNano: "0", TotalCount: 0}, nil
	}

	var sinceUnixNano int64
	if payload.SinceUnixNano != nil && *payload.SinceUnixNano != "" {
		parsed, parseErr := strconv.ParseInt(*payload.SinceUnixNano, 10, 64)
		if parseErr != nil {
			return nil, oops.E(oops.CodeBadRequest, parseErr, "invalid since_unix_nano cursor").LogError(ctx, s.logger)
		}
		if parsed > 0 {
			sinceUnixNano = parsed
		}
	}

	projects, err := projectsrepo.New(s.db).ListProjectsByOrganization(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list projects for organization").LogError(ctx, s.logger)
	}

	if len(projects) == 0 {
		return &gen.VerifyOnboardingHooksSetupResult{Events: []*gen.OnboardingHookEvent{}, LatestUnixNano: strconv.FormatInt(sinceUnixNano, 10), TotalCount: 0}, nil
	}

	projectIDs := make([]string, 0, len(projects))
	slugByID := make(map[string]string, len(projects))
	for _, p := range projects {
		id := p.ID.String()
		projectIDs = append(projectIDs, id)
		slugByID[id] = p.Slug
	}

	rows, err := s.hooks.ListRecentHookEventsForOnboarding(ctx, telemrepo.ListRecentHookEventsForOnboardingParams{
		ProjectIDs:    projectIDs,
		SinceUnixNano: sinceUnixNano,
		Limit:         verifyOnboardingHooksLimit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read recent hook events").LogError(ctx, s.logger)
	}

	total, err := s.hooks.CountRecentHookEventsForOnboarding(ctx, projectIDs, sinceUnixNano)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to count recent hook events").LogError(ctx, s.logger)
	}

	events := make([]*gen.OnboardingHookEvent, 0, len(rows))
	latest := sinceUnixNano
	for _, r := range rows {
		if r.TimeUnixNano > latest {
			latest = r.TimeUnixNano
		}
		ev := &gen.OnboardingHookEvent{
			TimeUnixNano: strconv.FormatInt(r.TimeUnixNano, 10),
			Source:       r.HookSource,
			ProjectSlug:  slugByID[r.GramProjectID],
			ToolName:     r.ToolName,
			EventName:    r.EventName,
			UserEmail:    r.UserEmail,
			ChatID:       r.GramChatID,
			Status:       conv.PtrEmpty(r.Status),
		}
		events = append(events, ev)
	}

	return &gen.VerifyOnboardingHooksSetupResult{
		Events:         events,
		LatestUnixNano: strconv.FormatInt(latest, 10),
		TotalCount:     int(total), //nolint:gosec // count fits int
	}, nil
}

// handleSetupCallback is the backend handler that WorkOS's success_url redirects to
// after portal completion. It authenticates the session, verifies the setup
// state with WorkOS, and redirects to a visible configured wizard task.
//
// Query params:
//   - intent: "domain_verification", "sso", or "dsync"
//   - task: optional originating identity task, matched to the portal intent
func (s *Service) handleSetupCallback(w http.ResponseWriter, r *http.Request) {
	ctx, span := s.tracer.Start(r.Context(), "organizations.handleSetupCallback")
	defer span.End()

	intent := r.URL.Query().Get("intent")
	if intent == "" {
		span.SetStatus(codes.Error, "missing intent")
		s.writeSetupCallbackError(w, r, "missing intent parameter", http.StatusBadRequest)
		return
	}
	originTask := r.URL.Query().Get("task")
	validOrigin := originTask == "" ||
		((intent == "domain_verification" || intent == "sso" || intent == "dsync") && originTask == "identity-provider")
	if !validOrigin {
		span.SetStatus(codes.Error, "invalid originating task")
		s.writeSetupCallbackError(w, r, "invalid originating task", http.StatusBadRequest)
		return
	}

	// Authenticate the user's session cookie (set by SessionMiddleware).
	sessionToken, ok := contextvalues.GetSessionTokenFromContext(ctx)
	if !ok {
		span.SetStatus(codes.Error, "unauthenticated")
		http.Redirect(w, r, s.siteURL+"/login", http.StatusTemporaryRedirect)
		return
	}

	ctx, err := s.auth.Authorize(ctx, sessionToken, &security.APIKeyScheme{
		Name:           "session",
		Scopes:         []string{},
		RequiredScopes: []string{},
	})
	if err != nil {
		span.SetStatus(codes.Error, "auth failed")
		http.Redirect(w, r, s.siteURL+"/login", http.StatusTemporaryRedirect)
		return
	}

	ac, err := s.authContext(ctx)
	if err != nil {
		span.SetStatus(codes.Error, "missing auth context")
		s.writeSetupCallbackError(w, r, "missing auth context", http.StatusUnauthorized)
		return
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		span.SetStatus(codes.Error, "forbidden")
		s.writeSetupCallbackError(w, r, "forbidden", http.StatusForbidden)
		return
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "setup callback: read org", attr.SlogError(err))
		span.SetStatus(codes.Error, "read org failed")
		s.writeSetupCallbackError(w, r, "internal error", http.StatusInternalServerError)
		return
	}

	workosOrgID := conv.FromPGTextOrEmpty[string](org.WorkosID)
	orgSlug := org.Slug

	tasks, err := projectSetupTasks(ctx, orgrepo.New(s.db), org.ID, false)
	if err != nil {
		s.logger.ErrorContext(ctx, "setup callback: project setup tasks", attr.SlogError(err))
		span.SetStatus(codes.Error, "project setup tasks failed")
		s.writeSetupCallbackError(w, r, "internal error", http.StatusInternalServerError)
		return
	}
	visible := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		visible[task.Key] = !task.Hidden
	}
	// All identity setup steps belong to the combined card. Refresh domains even
	// when DNS is still pending, but never navigate to a hidden or absent task.
	if intent == "domain_verification" && workosOrgID != "" {
		if _, err := s.refreshVerifiedDomains(ctx, org.ID, workosOrgID, org.VerifiedDomains); err != nil {
			s.logger.ErrorContext(ctx, "setup callback: check domain verification", attr.SlogError(err))
		}
	}
	nextTask := ""
	if visible["identity-provider"] {
		nextTask = "identity-provider"
	}

	redirectURL := fmt.Sprintf("%s/%s/setup", s.siteURL, orgSlug)
	if nextTask != "" {
		redirectURL += fmt.Sprintf("?task=%s", nextTask)
	}

	http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
}

func (s *Service) writeSetupCallbackError(w http.ResponseWriter, r *http.Request, description string, status int) {
	page := oauthui.AuthorizationError{
		Recovery: &oauthui.RecoveryLink{URL: strings.TrimRight(s.siteURL, "/") + "/@self/setup", Label: "Open organization setup", Fixes: false},
		Popup:    false,
		Setup:    true, Status: status, Reason: oauthui.ReasonDefault,
		ErrorID: "", Code: oautherr.CodeInvalidRequest, Description: description,
		ProviderName: "",
		AdminDetail:  "",
		CallbackURL:  "", ClientName: "", ClientID: "", ClientIDOrigin: "", ServerName: "",
	}
	switch {
	case status >= http.StatusInternalServerError:
		page.Code = oautherr.CodeServerError
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		page.Code = oautherr.CodeAccessDenied
	}
	if err := oauthui.WriteAuthorizationError(r.Context(), w, page); err != nil {
		s.logger.ErrorContext(r.Context(), "render setup callback error", attr.SlogError(err))
	}
}

func (s *Service) SendEnterpriseAdminOnboardingEmail(ctx context.Context, payload *gen.SendEnterpriseAdminOnboardingEmailPayload) (*gen.SendEnterpriseAdminOnboardingEmailResult, error) {
	ac, logger, err := auth.RequirePlatformAdmin(ctx, s.logger)
	if err != nil {
		return nil, err
	}
	if err := requireEnterpriseAdminOnboardingSession(ctx, ac, logger); err != nil {
		return nil, err
	}
	if ac.ActiveOrganizationID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "active organization is required").LogWarn(ctx, logger)
	}
	if ac.ActiveOrganizationID == constants.DemoOrganizationID {
		return nil, oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email is not available for the demo organization").LogWarn(ctx, logger)
	}
	logger = logger.With(attr.SlogOrganizationID(ac.ActiveOrganizationID))

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	recipients, validationErr := normalizeEnterpriseAdminOnboardingRecipients(payload.Recipients)
	if validationErr != nil {
		return nil, validationErr.LogWarn(ctx, logger)
	}

	if s.email == nil {
		return nil, oops.E(oops.CodeUnexpected, nil, "email service not configured").LogError(ctx, logger)
	}
	deliveryCache, ok := s.cache.(onboardingDeliveryCache)
	if !ok {
		return nil, oops.E(oops.CodeUnexpected, nil, "onboarding email idempotency cache not configured").LogError(ctx, logger)
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, logger)
	}

	setupLink := fmt.Sprintf("%s/%s/setup", strings.TrimRight(s.orgHosts.SiteURL(org.DefaultHost).String(), "/"), org.Slug)
	if check, ok := s.email.(interface{ Enabled() bool }); ok && !check.Enabled() {
		return &gen.SendEnterpriseAdminOnboardingEmailResult{
			SentCount: 0,
			SetupLink: setupLink,
		}, nil
	}

	tmpl := email.EnterpriseAdminOnboarding{SetupLink: setupLink}

	sent := 0
	for _, recipient := range recipients {
		idempotencyKey := email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", ac.ActiveOrganizationID)
		cacheKey := enterpriseAdminOnboardingCachePrefix + idempotencyKey
		// Keep the existing recipient/org cache namespace and expiry. In
		// particular, an old terminal marker must not allocate a fresh window.
		var cachedState string
		cacheErr := s.cache.Get(ctx, cacheKey, &cachedState)
		if cacheErr != nil && !errors.Is(cacheErr, redisCache.ErrCacheMiss) {
			return nil, oops.E(oops.CodeUnexpected, cacheErr, "check onboarding email delivery state").LogError(ctx, logger)
		}
		if cachedState == onboardingDeliverySent || cachedState == onboardingDeliverySuppressed {
			continue
		}
		occurrenceKey, observedAt, err := s.onboardingOccurrence(ctx, ac.ActiveOrganizationID, idempotencyKey)
		if errors.Is(err, email.ErrSuppressed) {
			continue
		}
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "record onboarding email occurrence").LogError(ctx, logger)
		}
		lease := onboardingDeliveryLeasePrefix + uuid.NewString()

		claimed, err := s.claimOnboardingDelivery(ctx, deliveryCache, cacheKey, lease, recipient, logger)
		if err != nil {
			return nil, err
		}
		if !claimed {
			continue
		}

		providerKey := email.RecipientIdempotencyKey(recipient, occurrenceKey)
		if occurrenceKey == "enterprise-admin-onboarding:"+idempotencyKey+":legacy" {
			// The first durable window also covers an uncertain pre-rollout send.
			providerKey = idempotencyKey
		}
		sendCtx, cancelSend := context.WithTimeout(ctx, enterpriseAdminOnboardingSendTimeout)
		err = s.email.SendIdempotentForOrganization(email.WithQueuedAt(sendCtx, observedAt), ac.ActiveOrganizationID, recipient, providerKey, tmpl)
		cancelSend()
		if errors.Is(err, email.ErrSuppressed) {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enterpriseAdminOnboardingCacheTimeout)
			persistErr := email.NewDatabaseEligibility(s.db).SuppressOccurrence(persistCtx, ac.ActiveOrganizationID, occurrenceKey)
			if persistErr == nil {
				var swapped bool
				swapped, persistErr = deliveryCache.CompareAndSwap(persistCtx, cacheKey, lease, onboardingDeliverySuppressed, enterpriseAdminOnboardingIdempotencyTTL)
				if persistErr == nil && !swapped {
					// Durable retirement is authoritative even after the Redis lease expires.
					logger.WarnContext(ctx, "onboarding suppression retired after delivery lease ownership changed")
				}
			}
			cancel()
			if persistErr != nil {
				return nil, oops.E(oops.CodeUnexpected, persistErr, "retire suppressed onboarding email").LogError(ctx, logger)
			}
			continue
		}
		if err != nil {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enterpriseAdminOnboardingCacheTimeout)
			_, releaseErr := deliveryCache.CompareAndDelete(releaseCtx, cacheKey, lease)
			cancel()
			if releaseErr != nil {
				logger.WarnContext(ctx, "release onboarding email lease after send error", attr.SlogError(releaseErr))
			}
			return nil, oops.E(oops.CodeUnexpected, err, "failed to send onboarding email to %s", recipient).LogError(ctx, logger)
		}

		s.markOnboardingDeliverySent(ctx, cacheKey, logger)
		sent++
	}

	return &gen.SendEnterpriseAdminOnboardingEmailResult{
		SentCount: sent,
		SetupLink: setupLink,
	}, nil
}

// markOnboardingDeliverySent records a delivered onboarding email so repeats
// are suppressed for enterpriseAdminOnboardingIdempotencyTTL. It retries a
// failed write. Without the marker, a request after the lease expires sends
// again with the same provider idempotency key: the provider deduplicates the
// email and reports success (Resend replays its original response), so that
// request writes a marker with a new full TTL and the suppression window
// starts again. If every attempt fails, the lease blocks repeats until it
// expires.
func (s *Service) markOnboardingDeliverySent(ctx context.Context, cacheKey string, logger *slog.Logger) {
	ctx = context.WithoutCancel(ctx)
	exp := backoff.NewExponentialBackOff()
	exp.InitialInterval = onboardingDeliveryMarkBackoff
	exp.MaxInterval = 2 * onboardingDeliveryMarkBackoff
	exp.RandomizationFactor = 0

	_, err := backoff.Retry(ctx, func() (struct{}, error) {
		attemptCtx, cancel := context.WithTimeout(ctx, onboardingDeliveryMarkTimeout)
		defer cancel()
		if err := s.cache.Set(attemptCtx, cacheKey, onboardingDeliverySent, enterpriseAdminOnboardingIdempotencyTTL); err != nil {
			return struct{}{}, fmt.Errorf("set onboarding delivery marker: %w", err)
		}
		return struct{}{}, nil
	}, backoff.WithBackOff(exp), backoff.WithMaxTries(maxOnboardingDeliveryMarkAttempts))
	if err != nil {
		logger.WarnContext(ctx, "mark onboarding email delivery completed", attr.SlogError(err))
	}
}

// claimOnboardingDelivery takes a short delivery lease on cacheKey for the
// calling request. Returns (true, nil) when this request owns delivery,
// (false, nil) when delivery is already confirmed, and Conflict when another
// request holds an unexpired lease for this recipient.
func (s *Service) claimOnboardingDelivery(ctx context.Context, deliveryCache onboardingDeliveryCache, cacheKey, lease, recipient string, logger *slog.Logger) (bool, error) {
	for range maxOnboardingDeliveryClaimAttempts {
		won, err := deliveryCache.SetIfAbsent(ctx, cacheKey, lease, enterpriseAdminOnboardingDeliveryLease)
		if err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "reserve onboarding email delivery").LogError(ctx, logger)
		}
		if won {
			return true, nil
		}

		var state string
		getErr := s.cache.Get(ctx, cacheKey, &state)
		if errors.Is(getErr, redisCache.ErrCacheMiss) {
			continue
		}
		if getErr != nil {
			return false, oops.E(oops.CodeUnexpected, getErr, "check onboarding email delivery state").LogError(ctx, logger)
		}

		if state == onboardingDeliverySent || state == onboardingDeliverySuppressed {
			return false, nil
		}
		if state == onboardingDeliveryUnownedClaim {
			swapped, swapErr := deliveryCache.CompareAndSwap(ctx, cacheKey, onboardingDeliveryUnownedClaim, lease, enterpriseAdminOnboardingDeliveryLease)
			if swapErr != nil {
				return false, oops.E(oops.CodeUnexpected, swapErr, "replace unowned onboarding email claim").LogError(ctx, logger)
			}
			if swapped {
				return true, nil
			}
			continue
		}
		return false, oops.E(oops.CodeConflict, nil, "onboarding email delivery for %s is already in progress; retry shortly", recipient).LogWarn(ctx, logger)
	}
	return false, oops.E(oops.CodeConflict, nil, "onboarding email delivery for %s is already in progress; retry shortly", recipient).LogWarn(ctx, logger)
}

// requireEnterpriseAdminOnboardingSession requires a signed-in Speakeasy
// session (including a validated support session started by a platform admin)
// and refuses API keys, alternate credentials, and legacy user impersonation.
func requireEnterpriseAdminOnboardingSession(ctx context.Context, ac *contextvalues.AuthContext, logger *slog.Logger) error {
	if _, byKey := contextvalues.APIKeyAuthorization(ctx); byKey || ac.APIKeyID != "" || ac.APIKeyName != "" || len(ac.APIKeyScopes) != 0 || ac.OrgWidePluginHooksKey {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email requires a signed-in platform admin session").LogWarn(ctx, logger)
	}
	if _, ok := contextvalues.GetAssistantPrincipal(ctx); ok {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email requires a signed-in platform admin session").LogWarn(ctx, logger)
	}
	if _, ok := contextvalues.GetOAuthClientID(ctx); ok {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email requires a signed-in platform admin session").LogWarn(ctx, logger)
	}
	if _, ok := contextvalues.GetActingSurface(ctx); ok {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email requires a signed-in platform admin session").LogWarn(ctx, logger)
	}
	if contextvalues.IsLegacyImpersonatedSession(ctx) {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email is not available while impersonating a user").LogWarn(ctx, logger)
	}
	if (!contextvalues.HasValidatedGramSession(ctx) && !contextvalues.IsSupportSession(ctx)) || ac.SessionID == nil || *ac.SessionID == "" {
		return oops.E(oops.CodeForbidden, nil, "enterprise admin onboarding email requires a signed-in platform admin session").LogWarn(ctx, logger)
	}
	return nil
}

// normalizeEnterpriseAdminOnboardingRecipients enforces the recipient batch
// cap, validates every address before any delivery occurs, normalizes casing
// and surrounding whitespace, and deduplicates while preserving order.
func normalizeEnterpriseAdminOnboardingRecipients(raw []string) ([]string, *oops.ShareableError) {
	if len(raw) == 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "at least one recipient is required")
	}
	if len(raw) > constants.MaxEnterpriseAdminOnboardingRecipients {
		return nil, oops.E(oops.CodeBadRequest, nil, "at most %d recipients are allowed per request", constants.MaxEnterpriseAdminOnboardingRecipients)
	}

	seen := make(map[string]struct{}, len(raw))
	recipients := make([]string, 0, len(raw))
	for _, entry := range raw {
		normalized, ok := email.NormalizeMailbox(entry)
		if !ok {
			return nil, oops.E(oops.CodeBadRequest, nil, "each recipient must be a valid email address")
		}
		if _, dup := seen[normalized]; dup {
			continue
		}
		seen[normalized] = struct{}{}
		recipients = append(recipients, normalized)
	}

	if len(recipients) == 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "at least one recipient is required")
	}
	return recipients, nil
}

func (s *Service) GenerateWorkOSAdminPortalLink(ctx context.Context, payload *gen.GenerateWorkOSAdminPortalLinkPayload) (res *gen.GenerateWorkOSAdminPortalLinkResult, err error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	// Admin portal links configure identity-provider settings that persist
	// beyond a support session, and RBAC cannot gate this because support
	// sessions hold every scope.
	if err := authz.RefuseImpersonatedSession(ctx, "admin portal setup"); err != nil {
		return nil, err
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	if err := s.requirePortalIntentEntitlement(ctx, ac, workos.PortalIntent(payload.Intent)); err != nil {
		return nil, err
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read organization details").LogError(ctx, s.logger)
	}

	workosOrgID := conv.FromPGTextOrEmpty[string](org.WorkosID)
	if workosOrgID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "organization is not linked to WorkOS")
	}

	var iopts *workos.IntentOptions
	if payload.IntentOptions != nil {
		var sso *workos.SSOIntentOptions
		if payload.IntentOptions.Sso != nil {
			sso = &workos.SSOIntentOptions{
				BookmarkSlug: conv.PtrValOr(payload.IntentOptions.Sso.BookmarkSlug, ""),
				ProviderType: conv.PtrValOr(payload.IntentOptions.Sso.ProviderType, ""),
			}
		}
		var dv *workos.DomainVerificationIntentOptions
		if payload.IntentOptions.DomainVerification != nil {
			dv = &workos.DomainVerificationIntentOptions{
				DomainName: conv.PtrValOr(payload.IntentOptions.DomainVerification.DomainName, ""),
			}
		}
		iopts = &workos.IntentOptions{
			SSO:                sso,
			DomainVerification: dv,
		}
	}
	opts := workos.GenerateAdminPortalLinkOpts{
		ReturnURL:       conv.PtrValOr(payload.ReturnURL, ""),
		SuccessURL:      conv.PtrValOr(payload.SuccessURL, ""),
		ITContactEmails: payload.ItContactEmails,
		IntentOptions:   iopts,
	}

	intent := workos.PortalIntent(payload.Intent)
	link, err := s.orgs.GenerateAdminPortalLink(ctx, workosOrgID, intent, opts)
	if err != nil {
		return nil, portalLinkError(intent, err).LogError(ctx, s.logger, attr.SlogWorkOSOrganizationID(workosOrgID))
	}
	if strings.TrimSpace(link) == "" {
		return nil, oops.E(oops.CodeGatewayError, nil, portalRetryLater, portalIntentLabel(intent)).LogError(ctx, s.logger, attr.SlogWorkOSOrganizationID(workosOrgID))
	}

	return &gen.GenerateWorkOSAdminPortalLinkResult{
		URL: link,
	}, nil
}

// portalRetryLater is the answer to every portal failure the admin can only
// wait out: unreachable, an upstream 5xx, and a success carrying no link. They
// are three faults for us and one situation for them.
const portalRetryLater = "%s setup could not be started right now. Try again in a few minutes."

// portalIntentLabel names an Admin Portal intent as the thing the admin was
// trying to set up. Capitalized because every message below opens with it.
func portalIntentLabel(intent workos.PortalIntent) string {
	switch intent {
	case workos.PortalIntentDSync:
		return "Directory Sync"
	case workos.PortalIntentSSO:
		return "Single Sign-On"
	case workos.PortalIntentDomainVerification:
		return "Domain verification"
	case workos.PortalIntentAuditLogs:
		return "Audit log export"
	case workos.PortalIntentLogStreams:
		return "Log streaming"
	default:
		return string(intent)
	}
}

// portalLinkError turns a failed Admin Portal link request into something the
// admin can act on.
//
// The messages describe the admin's setup and their next step, never our
// dependency on WorkOS: that it was WorkOS rather than Speakeasy that refused,
// and whether it refused on credentials or on a missing record, is a
// distinction only we can act on, and naming it hands the reader a dead end.
// WorkOS is named in this flow only where the admin's next action is in the
// WorkOS tab.
//
// The failing status still decides which branch runs — it is what separates
// "wait and retry" from "verify a domain" from "we have to fix this" — and the
// cause, which carries WorkOS's response body, goes to the log and the span.
//
// Only error codes declared in the shared Goa error responses are used: an
// undeclared code encodes as a bare status the SDK cannot parse, which would
// put the caller right back at an opaque failure.
func portalLinkError(intent workos.PortalIntent, cause error) *oops.ShareableError {
	label := portalIntentLabel(intent)

	var apiErr *workos.APIError
	if !errors.As(cause, &apiErr) {
		return oops.E(oops.CodeGatewayError, cause, portalRetryLater, label)
	}

	switch {
	case apiErr.StatusCode == http.StatusNotFound:
		return oops.E(oops.CodeBadRequest, cause, "%s setup is not available for this organization. Contact Speakeasy support.", label)
	case apiErr.StatusCode == http.StatusUnauthorized, apiErr.StatusCode == http.StatusForbidden:
		return oops.E(oops.CodeUnexpected, cause, "%s setup could not be started. Contact Speakeasy support.", label)
	case apiErr.StatusCode == http.StatusTooManyRequests:
		// Mapped to gateway_error, so this leaves as a 502 rather than a 429.
		// CodeUnavailable is reserved for a Speakeasy-side dependency being
		// down, and only codes declared in the shared Goa error responses keep
		// their message through the SDK, so 502 is the closest declared fit.
		return oops.E(oops.CodeGatewayError, cause, "Too many %s setup attempts. Wait a minute, then try again.", label)
	case apiErr.StatusCode >= http.StatusInternalServerError:
		return oops.E(oops.CodeGatewayError, cause, portalRetryLater, label)
	case isPortalValidationStatus(apiErr.StatusCode) && intent == workos.PortalIntentSSO:
		// A missing verified domain is the common cause of a refused SSO portal
		// session and the one precondition an admin can clear without support,
		// so it leads. It is not the only validation failure WorkOS can return
		// here — a caller passing intent options can trip others — which is why
		// the message offers support as the alternative rather than asserting
		// the diagnosis. No equivalent precondition is established for the
		// other intents, so they fall through to the generic next step.
		return oops.E(oops.CodeBadRequest, cause, "%s setup was refused. Verify a domain for this organization, then try again, or contact Speakeasy support if one is already verified.", label)
	default:
		// Everything left is a 4xx WorkOS refused for a reason we cannot name:
		// an APIError only exists for a status at or above 400, so there is no
		// lower band to fall through to.
		return oops.E(oops.CodeBadRequest, cause, "%s setup could not be started. Contact Speakeasy support if it keeps failing.", label)
	}
}

// isPortalValidationStatus reports whether WorkOS rejected the content of the
// request, as opposed to the statuses handled above or a transport-level 4xx
// such as a 408 timeout. Only a rejection carries a precondition the admin
// might be able to clear.
func isPortalValidationStatus(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

// requirePortalIntentEntitlement fails closed: an intent without an explicit
// mapping here is denied, so intents added at the design layer cannot bypass
// entitlement checks.
func (s *Service) requirePortalIntentEntitlement(ctx context.Context, ac *contextvalues.AuthContext, intent workos.PortalIntent) error {
	var feature productfeatures.Feature
	switch intent {
	case workos.PortalIntentDomainVerification:
		// Ungated: orgs need domain verification to claim domains regardless of tier.
		return nil
	case workos.PortalIntentSSO:
		feature = productfeatures.FeatureSSO
	case workos.PortalIntentDSync:
		feature = productfeatures.FeatureSCIM
	case workos.PortalIntentAuditLogs, workos.PortalIntentLogStreams:
		if !isEnterpriseAccount(ac.AccountType) {
			return oops.E(oops.CodeForbidden, nil, "an enterprise plan is required for %s", intent).LogError(ctx, s.logger)
		}
		return nil
	default:
		return oops.E(oops.CodeForbidden, nil, "unsupported admin portal intent").LogError(ctx, s.logger)
	}

	enabled, err := s.features.IsFeatureEnabledUncached(ctx, ac.ActiveOrganizationID, feature)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check admin portal entitlement").LogError(ctx, s.logger)
	}
	if !enabled {
		return oops.E(oops.CodeForbidden, nil, "organization is not entitled to %s", intent).LogError(ctx, s.logger)
	}

	return nil
}

// isEnterpriseAccount compares the session's account type against the
// enterprise tier after normalizing case and whitespace, matching how billing
// tiers are compared elsewhere.
func isEnterpriseAccount(accountType string) bool {
	return billing.Tier(strings.ToLower(strings.TrimSpace(accountType))) == billing.TierEnterprise
}

func (s *Service) authContext(ctx context.Context) (*contextvalues.AuthContext, error) {
	ac, ok := contextvalues.GetAuthContext(ctx)
	if !ok || ac == nil {
		return nil, oops.E(oops.CodeUnauthorized, errors.New("missing auth context"), "missing auth context").LogError(ctx, s.logger)
	}

	return ac, nil
}

func (s *Service) orgContext(ctx context.Context) (*contextvalues.AuthContext, string, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, "", oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, "", oops.E(oops.CodeUnexpected, err, "get organization metadata").LogError(ctx, s.logger)
	}
	if !org.WorkosID.Valid || org.WorkosID.String == "" {
		return nil, "", oops.E(oops.CodeBadRequest, nil, "organization is not linked to WorkOS").LogError(ctx, s.logger)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	return ac, org.WorkosID.String, nil
}

// generateInviteToken returns a raw token and its SHA-256 hex hash.
func generateInviteToken() (raw string, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate random bytes: %w", err)
	}
	raw = hex.EncodeToString(b)
	return raw, hashToken(raw), nil
}

func hashToken(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

func inviteEmailDomain(email string) (string, bool) {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || strings.TrimSpace(local) == "" {
		return "", false
	}
	domain = normalizeInviteDomain(domain)
	if domain == "" || strings.Contains(domain, "@") {
		return "", false
	}

	return domain, true
}

func normalizeInviteDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
}

// dbInvitationToGen maps a DB invitation row into the public API shape.
func dbInvitationToGen(row *orgrepo.OrganizationInvitation, inviterUserID *string) *gen.OrganizationInvitation {
	if row == nil {
		return nil
	}
	expiresAt := ""
	if row.ExpiresAt.Valid {
		expiresAt = row.ExpiresAt.Time.UTC().Format(time.RFC3339)
	}
	acceptedAt := ""
	if row.AcceptedAt.Valid {
		acceptedAt = row.AcceptedAt.Time.UTC().Format(time.RFC3339)
	}
	revokedAt := ""
	if row.RevokedAt.Valid {
		revokedAt = row.RevokedAt.Time.UTC().Format(time.RFC3339)
	}
	createdAt := ""
	if row.CreatedAt.Valid {
		createdAt = row.CreatedAt.Time.UTC().Format(time.RFC3339)
	}
	updatedAt := ""
	if row.UpdatedAt.Valid {
		updatedAt = row.UpdatedAt.Time.UTC().Format(time.RFC3339)
	}
	return &gen.OrganizationInvitation{
		EmailDelivery: nil,
		ID:            row.ID.String(),
		Email:         row.Email,
		State:         row.State,
		AcceptedAt:    conv.PtrEmpty(acceptedAt),
		RevokedAt:     conv.PtrEmpty(revokedAt),
		InviterUserID: inviterUserID,
		RoleSlug:      conv.FromPGText[string](row.RoleSlug),
		ExpiresAt:     conv.PtrEmpty(expiresAt),
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
	}
}

var (
	errInvitationAcceptanceRace       = errors.New("invitation is no longer pending")
	errInvitationOrganizationDisabled = errors.New("invitation organization is disabled")
)

// invitationTrial reports what an accepted invitation did for the
// organization's trial. offered is a first acceptance of a staff invitation
// into an organization with no trial; armed is whether the trial started then,
// rather than waiting for a card.
type invitationTrial struct {
	offered bool
	armed   bool
}

func (s *Service) acceptInvitationTx(ctx context.Context, inviteID uuid.UUID, organizationID, gramUserID, workosUserID string, requireSSO func(orgrepo.OrganizationMetadatum) bool) (orgrepo.OrganizationMetadatum, orgrepo.OrganizationInvitation, pgtype.Timestamptz, invitationTrial, error) {
	var emptyTS pgtype.Timestamptz

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("begin invite acceptance transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	repo := orgrepo.New(tx)
	if workosUserID != "" {
		if err := repo.LockOrganizationWorkOSUserMembership(ctx, orgrepo.LockOrganizationWorkOSUserMembershipParams{
			OrganizationID: organizationID,
			WorkosUserID:   workosUserID,
		}); err != nil {
			return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("lock organization workos user membership: %w", err)
		}
	}
	if err := repo.LockOrganizationUserMembership(ctx, orgrepo.LockOrganizationUserMembershipParams{
		OrganizationID: organizationID,
		UserID:         gramUserID,
	}); err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("lock organization user membership: %w", err)
	}

	org, err := repo.LockOrganizationForInviteAcceptance(ctx, organizationID)
	if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("lock invite organization: %w", err)
	}
	// Checked under the lock, so an organization disabled after the
	// invitation was listed gains no member.
	if org.DisabledAt.Valid {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, errInvitationOrganizationDisabled
	}
	if requireSSO != nil && requireSSO(org) {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, ErrInvitationRequiresSSO
	}

	acceptedInvite, err := repo.AcceptInvitation(ctx, inviteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, errInvitationAcceptanceRace
	}
	if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("accept invitation: %w", err)
	}

	// An invitation issued before an administrator removed the user cannot
	// restore them. Removal revokes the invitation to the account's email; this
	// covers one sent to an address the account took on later.
	previous, err := repo.GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: acceptedInvite.OrganizationID,
		UserID:         conv.ToPGText(gramUserID),
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("get existing organization relationship: %w", err)
	}
	if previous.AdminRemovedAt.Valid && !acceptedInvite.CreatedAt.Time.After(previous.AdminRemovedAt.Time) {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, errInvitationAcceptanceRace
	}

	hasOtherActiveUsers, err := repo.HasOtherActiveOrganizationUsers(ctx, orgrepo.HasOtherActiveOrganizationUsersParams{
		OrganizationID: acceptedInvite.OrganizationID,
		UserID:         gramUserID,
	})
	if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("check for other active organization users: %w", err)
	}

	eligibleInviter := false
	inviterEmail := ""
	if acceptedInvite.InviterUserID.Valid {
		inviter, inviterErr := userrepo.New(tx).LockUserForPlatformAdminCheck(ctx, acceptedInvite.InviterUserID.String)
		if inviterErr == nil {
			eligibleInviter = inviter.Admin && !inviter.DeletedAt.Valid
			inviterEmail = inviter.Email
		} else if !errors.Is(inviterErr, pgx.ErrNoRows) {
			return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("get invitation creator: %w", inviterErr)
		}
	}

	hasLifecycle := true
	if _, err := trialsrepo.New(tx).GetTrial(ctx, acceptedInvite.OrganizationID); errors.Is(err, pgx.ErrNoRows) {
		hasLifecycle = false
	} else if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("get trial lifecycle: %w", err)
	}

	rel, err := repo.UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID:     acceptedInvite.OrganizationID,
		UserID:             conv.ToPGText(gramUserID),
		WorkosUserID:       conv.ToPGTextEmpty(workosUserID),
		WorkosMembershipID: pgtype.Text{String: "", Valid: false},
	})
	if err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("create organization user relationship: %w", err)
	}

	if acceptedInvite.RoleSlug.Valid {
		if err := repo.SyncUserOrganizationRoleAssignments(ctx, orgrepo.SyncUserOrganizationRoleAssignmentsParams{
			OrganizationID:     acceptedInvite.OrganizationID,
			WorkosUserID:       workosUserID,
			WorkosRoleSlugs:    []string{acceptedInvite.RoleSlug.String},
			UserID:             conv.ToPGText(gramUserID),
			WorkosMembershipID: pgtype.Text{String: "", Valid: false},
			WorkosUpdatedAt:    pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
			WorkosLastEventID:  pgtype.Text{String: "", Valid: false},
		}); err != nil {
			return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("sync invitation role assignments: %w", err)
		}
	}

	// When trials wait for a validated card, the staff invitation only offers
	// the trial: the invitee starts it by adding one. An organization staff
	// already let into the product has no card gate to show, so it is armed.
	trialOffered := !hasOtherActiveUsers && eligibleInviter && !hasLifecycle
	trialArmed := trialOffered &&
		(org.Whitelisted || !s.sessions.SelfServeTrialRequiresPaymentMethod(ctx, acceptedInvite.OrganizationID))
	if trialArmed {
		if s.trialBundleSeeder == nil {
			return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, errors.New("enterprise trial bundle seeder is not configured")
		}
		if err := auth.ArmEnterpriseTrialTx(ctx, tx, org, acceptedInvite.InviterUserID.String, inviterEmail, s.trialBundleSeeder, s.audit); err != nil {
			return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("arm invitation enterprise trial: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return orgrepo.OrganizationMetadatum{}, orgrepo.OrganizationInvitation{}, emptyTS, invitationTrial{offered: false, armed: false}, fmt.Errorf("commit invite acceptance transaction: %w", err)
	}

	return org, acceptedInvite, rel.CreatedAt, invitationTrial{offered: trialOffered, armed: trialArmed}, nil
}

// acceptInvitation makes the user a member of the invitation's organization
// and runs everything that follows an acceptance: the trial an eligible
// invitation arms, the WorkOS membership, and the notifications. Only the
// acceptance itself can fail. A non-nil requireSSO is checked under the
// organization lock and refuses the acceptance with ErrInvitationRequiresSSO.
func (s *Service) acceptInvitation(ctx context.Context, inviteID uuid.UUID, organizationID, gramUserID, workosUserID, inviteeEmail string, requireSSO func(orgrepo.OrganizationMetadatum) bool) error {
	org, acceptedInvite, relCreatedAt, trial, err := s.acceptInvitationTx(ctx, inviteID, organizationID, gramUserID, workosUserID, requireSSO)
	if err != nil {
		return err
	}
	trialArmed := trial.armed

	if trialArmed {
		for _, feature := range productfeatures.EnterpriseAccessBundle {
			s.features.UpdateFeatureCache(ctx, acceptedInvite.OrganizationID, feature, true)
		}
	}

	s.reconcileInvitationWorkOSMembership(ctx, acceptedInvite, org, gramUserID, workosUserID, relCreatedAt)

	if trialArmed {
		if err := s.trial.TrialStarted(ctx, acceptedInvite.OrganizationID); err != nil {
			s.logger.ErrorContext(ctx, "invitation acceptance: failed to notify trial started", attr.SlogError(err), attr.SlogOrganizationID(acceptedInvite.OrganizationID))
		}
	} else if acceptedInvite.RoleSlug.Valid && acceptedInvite.RoleSlug.String == authz.SystemRoleAdmin {
		if err := s.trial.AdminAdded(ctx, acceptedInvite.OrganizationID, gramUserID); err != nil {
			s.logger.ErrorContext(ctx, "invitation acceptance: failed to notify trial admin added", attr.SlogError(err), attr.SlogOrganizationID(acceptedInvite.OrganizationID), attr.SlogUserID(gramUserID), attr.SlogOrganizationInviteID(acceptedInvite.ID.String()))
		}
	}
	// The first staff-invite acceptance creates the organization for growth
	// reporting whether its trial started now or waits for a card.
	if trial.offered {
		s.capturePlatformAdminInviteTelemetry(ctx, inviteeEmail, org)
	}
	if s.email != nil {
		s.email.AddToAudience(ctx, inviteeEmail, gramUserID)
	}

	return nil
}

func (s *Service) capturePlatformAdminInviteTelemetry(ctx context.Context, email string, org orgrepo.OrganizationMetadatum) {
	// Emitted before the PostHog guard below, because the two are configured
	// independently: a service with an emitter but no PostHog client would
	// otherwise drop every platform-admin organization from growth reporting.
	// Emit is nil-safe, so this is unconditional.
	s.emitOrganizationCreated(ctx, email, org)

	if s.posthog == nil {
		return
	}
	properties := map[string]any{
		"action":            "new_org_created",
		"created_via":       "platform_admin_invite",
		"company_name":      org.Name,
		"organization_id":   org.ID,
		"organization_slug": org.Slug,
	}
	if err := s.posthog.CaptureEvent(ctx, "onboarding_event", email, properties); err != nil {
		s.logger.ErrorContext(ctx, "failed to capture platform admin invite onboarding event", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}
	if err := s.posthog.IdentifyUser(ctx, email, map[string]any{"created_via": "platform_admin_invite"}); err != nil {
		s.logger.ErrorContext(ctx, "failed to set platform admin invite created_via person property", attr.SlogError(err), attr.SlogOrganizationID(org.ID))
	}

}

func (s *Service) reconcileInvitationWorkOSMembership(ctx context.Context, invite orgrepo.OrganizationInvitation, org orgrepo.OrganizationMetadatum, gramUserID, workosUserID string, relCreatedAt pgtype.Timestamptz) {
	if !invite.RoleSlug.Valid || !org.WorkosID.Valid || org.WorkosID.String == "" {
		return
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to begin WorkOS membership reconciliation transaction", attr.SlogError(err))
		return
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	qtx := orgrepo.New(tx)
	if workosUserID != "" {
		if err := qtx.LockOrganizationWorkOSUserMembership(ctx, orgrepo.LockOrganizationWorkOSUserMembershipParams{
			OrganizationID: invite.OrganizationID,
			WorkosUserID:   workosUserID,
		}); err != nil {
			s.logger.WarnContext(ctx, "invite callback: failed to lock WorkOS user membership", attr.SlogError(err))
			return
		}
	}
	if err := qtx.LockOrganizationUserMembership(ctx, orgrepo.LockOrganizationUserMembershipParams{
		OrganizationID: invite.OrganizationID,
		UserID:         gramUserID,
	}); err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to lock organization user membership", attr.SlogError(err))
		return
	}

	// Verify the committed relationship matches this invitation generation under
	// the membership lock before calling WorkOS or syncing local roles.
	current, err := qtx.GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: invite.OrganizationID,
		UserID:         conv.ToPGText(gramUserID),
	})
	if err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to read organization relationship before WorkOS sync", attr.SlogError(err))
		return
	}
	if current.Deleted || !current.CreatedAt.Valid || !relCreatedAt.Valid || !current.CreatedAt.Time.Equal(relCreatedAt.Time) {
		return
	}

	member, err := s.orgs.CreateOrganizationMembership(ctx, workosUserID, org.WorkosID.String, invite.RoleSlug.String)
	if err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to create WorkOS membership; checking for an existing membership", attr.SlogError(err))

		var lookupErr error
		member, lookupErr = s.orgs.GetOrgMembership(ctx, workosUserID, org.WorkosID.String)
		if lookupErr != nil {
			s.logger.WarnContext(ctx, "invite callback: failed to look up WorkOS membership", attr.SlogError(lookupErr))
			return
		}
		if member == nil {
			return
		}

		workosRoleSlugs := append([]string(nil), member.RoleSlugs...)
		if !slices.Contains(workosRoleSlugs, invite.RoleSlug.String) {
			workosRoleSlugs = append(workosRoleSlugs, invite.RoleSlug.String)
		}
		updated, updateErr := s.orgs.UpdateMemberRoles(ctx, member.ID, workosRoleSlugs)
		if updateErr != nil {
			s.logger.WarnContext(ctx, "invite callback: failed to update WorkOS membership role", attr.SlogError(updateErr))
			return
		}
		member = updated
	}

	if member == nil {
		return
	}

	if member.ID != "" {
		if err := qtx.RecordWorkOSMembershipOnActiveRelationship(ctx, orgrepo.RecordWorkOSMembershipOnActiveRelationshipParams{
			OrganizationID:     invite.OrganizationID,
			UserID:             conv.ToPGText(gramUserID),
			WorkosUserID:       conv.ToPGTextEmpty(workosUserID),
			WorkosMembershipID: conv.ToPGText(member.ID),
		}); err != nil {
			s.logger.WarnContext(ctx, "invite callback: failed to record WorkOS membership on organization relationship", attr.SlogError(err))
			return
		}
	}

	if err := qtx.SyncUserOrganizationRoleAssignments(ctx, orgrepo.SyncUserOrganizationRoleAssignmentsParams{
		OrganizationID:     invite.OrganizationID,
		WorkosUserID:       workosUserID,
		WorkosRoleSlugs:    member.RoleSlugs,
		UserID:             conv.ToPGText(gramUserID),
		WorkosMembershipID: conv.ToPGText(member.ID),
		WorkosUpdatedAt:    pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
		WorkosLastEventID:  pgtype.Text{String: "", Valid: false},
	}); err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to attach WorkOS membership locally", attr.SlogError(err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to commit WorkOS membership reconciliation", attr.SlogError(err))
	}
}

// pendingInviteByToken returns the pending, unexpired invitation for an
// invite link token. When there is none, refusal is the message shown to the
// browser.
func (s *Service) pendingInviteByToken(ctx context.Context, span trace.Span, rawToken string) (invite orgrepo.OrganizationInvitation, refusal string) {
	if rawToken == "" {
		s.logger.WarnContext(ctx, "invite callback: missing invite_token")
		return invite, "invalid invite link"
	}

	invite, err := orgrepo.New(s.db).GetInvitationByTokenHash(ctx, hashToken(rawToken))
	if err != nil {
		s.logger.WarnContext(ctx, "invite callback: invite not found", attr.SlogError(err))
		return invite, "invite not found"
	}
	span.SetAttributes(
		attr.OrganizationInviteID(invite.ID.String()),
		attr.OrganizationInviteEmail(invite.Email),
		attr.OrganizationInviteState(invite.State),
		attr.OrganizationID(invite.OrganizationID),
	)
	if invite.State != "pending" {
		span.AddEvent("invite.callback.rejected", trace.WithAttributes(attr.OrganizationInviteState(invite.State)))
		return invite, "invite already used or revoked"
	}
	if invite.ExpiresAt.Valid && invite.ExpiresAt.Time.Before(time.Now()) {
		span.AddEvent("invite.callback.rejected", trace.WithAttributes(attr.OrganizationInviteState("expired")))
		return invite, "invite expired"
	}
	span.AddEvent("invite.callback.token_validated")

	return invite, ""
}

// redirectInviteError sends the browser to the dashboard sign-in page with
// msg as the sign-in error.
func (s *Service) redirectInviteError(w http.ResponseWriter, r *http.Request, span trace.Span, msg string) {
	span.SetStatus(codes.Error, msg)
	http.Redirect(w, r, s.siteURL+"?signin_error="+url.QueryEscape(msg), http.StatusSeeOther)
}

// handleInviteConfirmation serves the page an invite link opens. It shows the
// inviting organization and the invited address and changes nothing: a link
// scanner or any other fetch of the link neither accepts the invitation nor
// signs anyone in. Acceptance is the page's form, which posts to
// handleInviteCallback with a single-use nonce bound to this browser by
// cookie. A browser signed in as a different user is told to sign out first
// and is offered no form.
func (s *Service) handleInviteConfirmation(w http.ResponseWriter, r *http.Request) {
	ctx, span := s.tracer.Start(r.Context(), "organizations.handleInviteConfirmation")
	defer span.End()

	rawToken := r.URL.Query().Get("invite_token")
	invite, refusal := s.pendingInviteByToken(ctx, span, rawToken)
	if refusal != "" {
		s.redirectInviteError(w, r, span, refusal)
		return
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, invite.OrganizationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "invite confirmation: failed to read organization", attr.SlogError(err))
		span.RecordError(err)
		s.redirectInviteError(w, r, span, "failed to load invite")
		return
	}

	page := inviteConfirmationPage{
		Styles:           "",
		OrganizationName: org.Name,
		InviteeEmail:     invite.Email,
		SignedInEmail:    "",
		Problem:          "",
		InviteToken:      rawToken,
		Nonce:            "",
		ActionPath:       "",
		SiteURL:          s.dashboardURL(r),
	}

	signedIn, err := s.signedInEmail(ctx, r)
	if err != nil {
		s.logger.ErrorContext(ctx, "invite confirmation: failed to read browser session", attr.SlogError(err))
		span.RecordError(err)
		s.redirectInviteError(w, r, span, "failed to load invite")
		return
	}
	if signedIn != "" && signedIn != invite.Email {
		span.AddEvent("invite.callback.signed_in_as_another_user")
		page.SignedInEmail = signedIn
		page.InviteToken = ""
		if err := writeInviteConfirmationPage(w, http.StatusOK, page); err != nil {
			s.logger.ErrorContext(ctx, "invite confirmation: failed to write page", attr.SlogError(err))
		}
		return
	}

	nonce, err := s.beginInviteConfirmation(ctx, w, invite.ID.String())
	if err != nil {
		s.logger.ErrorContext(ctx, "invite confirmation: failed to start confirmation", attr.SlogError(err))
		span.RecordError(err)
		s.redirectInviteError(w, r, span, "failed to load invite")
		return
	}
	page.Nonce = nonce
	span.AddEvent("invite.callback.confirmation_shown")
	if err := writeInviteConfirmationPage(w, http.StatusOK, page); err != nil {
		s.logger.ErrorContext(ctx, "invite confirmation: failed to write page", attr.SlogError(err))
	}
}

// handleInviteCallback accepts an invitation from the confirmation page's
// form. The form must carry the nonce handleInviteConfirmation issued for
// this invitation, from the browser holding its binding cookie. The invitee is
// then authenticated with a server-created WorkOS Magic Auth code, the email
// is verified, the invite is accepted, the user is added to the org, and a
// Speakeasy session is created.
func (s *Service) handleInviteCallback(w http.ResponseWriter, r *http.Request) {
	ctx, span := s.tracer.Start(r.Context(), "organizations.handleInviteCallback")
	defer span.End()

	redirectError := func(msg string) {
		s.redirectInviteError(w, r, span, msg)
	}

	// A refused confirmation is reported on this origin, with the one step
	// that recovers it, rather than as a dashboard sign-in error.
	refuseConfirmation := func(reason string, err error) {
		if err != nil {
			s.logger.WarnContext(ctx, "invite callback: "+reason, attr.SlogError(err))
		} else {
			s.logger.WarnContext(ctx, "invite callback: "+reason)
		}
		span.AddEvent("invite.callback.confirmation_refused")
		span.SetStatus(codes.Error, reason)
		page := inviteConfirmationPage{
			Styles:           "",
			OrganizationName: "",
			InviteeEmail:     "",
			SignedInEmail:    "",
			Problem:          "This confirmation expired or was already used. Open the invitation link from your email again to continue.",
			InviteToken:      "",
			Nonce:            "",
			ActionPath:       "",
			SiteURL:          s.dashboardURL(r),
		}
		if err := writeInviteConfirmationPage(w, http.StatusBadRequest, page); err != nil {
			s.logger.ErrorContext(ctx, "invite callback: failed to write page", attr.SlogError(err))
		}
	}

	// The form is served from this origin, so a cross-origin submission is
	// never the confirmation page's own.
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		refuseConfirmation("cross-origin acceptance refused", err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxInviteConfirmationFormBytes)
	if err := r.ParseForm(); err != nil {
		refuseConfirmation("unreadable confirmation form", err)
		return
	}

	confirmedInviteID, err := s.consumeInviteConfirmation(ctx, w, r, r.PostForm.Get("nonce"))
	if errors.Is(err, errInviteConfirmationRefused) {
		refuseConfirmation("confirmation nonce missing, expired, or not bound to this browser", nil)
		return
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "invite callback: could not redeem confirmation", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to accept invite")
		return
	}

	invite, refusal := s.pendingInviteByToken(ctx, span, r.PostForm.Get("invite_token"))
	if refusal != "" {
		redirectError(refusal)
		return
	}
	if subtle.ConstantTimeCompare([]byte(invite.ID.String()), []byte(confirmedInviteID)) != 1 {
		refuseConfirmation("confirmation issued for a different invitation", nil)
		return
	}

	signedIn, err := s.signedInEmail(ctx, r)
	if err != nil {
		s.logger.ErrorContext(ctx, "invite callback: failed to read browser session", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to accept invite")
		return
	}
	if signedIn != "" && signedIn != invite.Email {
		span.AddEvent("invite.callback.signed_in_as_another_user")
		org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, invite.OrganizationID)
		if err != nil {
			s.logger.ErrorContext(ctx, "invite callback: failed to read organization", attr.SlogError(err))
			redirectError("failed to accept invite")
			return
		}
		page := inviteConfirmationPage{
			Styles:           "",
			OrganizationName: org.Name,
			InviteeEmail:     invite.Email,
			SignedInEmail:    signedIn,
			Problem:          "",
			InviteToken:      "",
			Nonce:            "",
			ActionPath:       "",
			SiteURL:          s.dashboardURL(r),
		}
		if err := writeInviteConfirmationPage(w, http.StatusConflict, page); err != nil {
			s.logger.ErrorContext(ctx, "invite callback: failed to write page", attr.SlogError(err))
		}
		return
	}

	// Taken before authenticating so a sign-out everywhere that lands
	// meanwhile still ends this session.
	authenticatedAt := time.Now()
	idpUser, err := s.invite.AuthenticateWithMagicAuth(ctx, invite.Email)
	if err != nil {
		if inviteRequiresNormalLogin(err) {
			span.AddEvent("invite.callback.normal_login_redirect")
			http.Redirect(w, r, "/rpc/auth.login", http.StatusSeeOther)
			return
		}
		s.logger.ErrorContext(ctx, "invite callback: magic auth failed", attr.SlogError(err))
		span.RecordError(err)
		redirectError("invite authentication failed")
		return
	}
	if idpUser == nil {
		s.logger.ErrorContext(ctx, "invite callback: empty identity from magic auth")
		redirectError("invite authentication failed")
		return
	}
	span.SetAttributes(
		attr.WorkOSUserID(idpUser.Sub),
		attr.AuthUserEmail(idpUser.Email),
	)
	span.AddEvent("invite.callback.magic_auth_succeeded", trace.WithAttributes(
		attr.WorkOSUserID(idpUser.Sub),
		attr.AuthUserEmail(idpUser.Email),
	))

	// Verify the authenticated email matches the invite.
	inviteeEmail := conv.NormalizeEmail(idpUser.Email)
	if invite.Email != inviteeEmail {
		s.logger.WarnContext(ctx, fmt.Sprintf("invite callback: email mismatch (invite=%s, authenticated=%s)", invite.Email, inviteeEmail))
		span.AddEvent("invite.callback.email_mismatch", trace.WithAttributes(
			attr.OrganizationInviteEmail(invite.Email),
			attr.AuthUserEmail(inviteeEmail),
		))
		redirectError("email does not match invitation")
		return
	}
	idpUser.Email = inviteeEmail
	if strings.TrimSpace(idpUser.Name) == "" {
		idpUser.Name = inviteeEmail
	}

	// Provision the user via the shared identity upsert path. This handles
	// user creation, workos_id stamping, external_id sync, and PostHog events
	// using the same logic the normal auth callback uses.
	gramUserID, err := s.invite.UpsertUserFromIDP(ctx, idpUser)
	if err != nil {
		s.logger.ErrorContext(ctx, "invite callback: failed to provision user", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to create user account")
		return
	}
	// A user staff blocked from the platform cannot join an organization or
	// get a session through an invite link.
	blocked, err := userrepo.New(s.db).IsUserBlacklisted(ctx, gramUserID)
	if err != nil {
		s.logger.ErrorContext(ctx, "invite callback: failed to check user block state", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to accept invite")
		return
	}
	if blocked {
		// The generic expired-invite refusal, so the page does not reveal the block.
		userblock.LogRefusal(ctx, s.logger, "org_invite", gramUserID)
		redirectError("invite already used, revoked, or expired")
		return
	}
	span.SetAttributes(
		attr.UserID(gramUserID),
		attr.OrganizationID(invite.OrganizationID),
	)
	span.AddEvent("invite.callback.user_provisioned", trace.WithAttributes(attr.UserID(gramUserID)))

	if err := s.acceptInvitation(ctx, invite.ID, invite.OrganizationID, gramUserID, idpUser.Sub, inviteeEmail, nil); err != nil {
		if errors.Is(err, errInvitationAcceptanceRace) {
			s.logger.WarnContext(ctx, "invite callback: invite was revoked or expired before acceptance")
			span.AddEvent("invite.callback.acceptance_race_lost")
			redirectError("invite already used, revoked, or expired")
			return
		}
		if errors.Is(err, errInvitationOrganizationDisabled) {
			s.logger.WarnContext(ctx, "invite callback: invitation organization is disabled")
			span.AddEvent("invite.callback.organization_disabled")
			redirectError("this organization is disabled, please reach out to support@speakeasy.com for more information")
			return
		}
		s.logger.ErrorContext(ctx, "invite callback: failed to accept invitation", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to accept invite")
		return
	}
	span.AddEvent("invite.callback.org_membership_created")
	span.AddEvent("invite.callback.invitation_accepted")

	// Record the sign-in like any other login, so grants from this session
	// link to it and later revocations reach them.
	// Magic Auth selects no WorkOS organization; the invite's is the one.
	workosOrganizationID := idpUser.OrganizationID
	if workosOrganizationID == "" {
		if org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, invite.OrganizationID); err == nil && org.WorkosID.Valid {
			workosOrganizationID = org.WorkosID.String
		}
	}
	recorded := signins.RecordExchange(ctx, s.logger, s.db, signins.ExchangeParams{
		Flow:                   signins.FlowDashboard,
		WorkOSOrganizationID:   workosOrganizationID,
		ExpectedOrganizationID: invite.OrganizationID,
		UserID:                 gramUserID,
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
	if (recorded.Failed || recorded.Revoked) && recorded.OrganizationID != "" && s.sessions.SignInEnforced(ctx, recorded.OrganizationID) {
		s.logger.ErrorContext(ctx, "invite callback: sign-in could not back a session", attr.SlogOrganizationID(recorded.OrganizationID))
		redirectError("invite authentication failed")
		return
	}

	// Create a Speakeasy session directly. The invitee is already authenticated
	// by Magic Auth, and the WorkOS session ID is stored for logout revocation.
	sessionID := uuid.New().String()
	session := sessions.Session{
		SessionID:             sessionID,
		UserID:                gramUserID,
		ActiveOrganizationID:  invite.OrganizationID,
		WorkOSSessionID:       idpUser.WorkOSSessionID,
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
		SupportExpiresAt:      time.Time{},
	}
	if err := s.sessions.StoreSessionIssuedAt(ctx, session, authenticatedAt); err != nil {
		s.logger.ErrorContext(ctx, "invite callback: failed to store session", attr.SlogError(err))
		span.RecordError(err)
		redirectError("failed to create session")
		return
	}
	span.AddEvent("invite.callback.session_created", trace.WithAttributes(
		attr.UserID(gramUserID),
		attr.OrganizationID(invite.OrganizationID),
	))

	// Invalidate cached user info so the session picks up fresh org memberships.
	if err := s.sessions.InvalidateUserInfoCache(ctx, gramUserID); err != nil {
		s.logger.WarnContext(ctx, "invite callback: failed to invalidate user info cache", attr.SlogError(err))
	}

	//nolint:exhaustruct_v5 // only desired fields — avoid unexpected zero-value behavior
	http.SetCookie(w, &http.Cookie{
		Name:     constants.SessionCookie,
		Value:    sessionID,
		MaxAge:   constants.SessionCookieMaxAgeSeconds,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	span.AddEvent("invite.callback.cookie_set")
	s.logger.InfoContext(ctx, "invite callback: complete",
		attr.SlogUserID(gramUserID),
		attr.SlogOrganizationID(invite.OrganizationID),
		attr.SlogOrganizationInviteID(invite.ID.String()),
		attr.SlogAuthUserEmail(inviteeEmail),
	)
	http.Redirect(w, r, s.siteURL, http.StatusSeeOther)
}

func inviteRequiresNormalLogin(err error) bool {
	if _, ok := errors.AsType[*workos_errors.SSORequiredError](err); ok {
		return true
	}

	if orgAuthRequired, ok := errors.AsType[*workos_errors.OrganizationAuthenticationMethodsRequiredError](err); ok {
		return !magicAuthAllowed(orgAuthRequired.AuthMethods)
	}

	return false
}

func magicAuthAllowed(authMethods map[string]bool) bool {
	if authMethods == nil {
		return true
	}

	for method, allowed := range authMethods {
		normalized := strings.ReplaceAll(strings.ToLower(method), "_", "")
		if normalized == "magicauth" {
			return allowed
		}
	}

	return true
}

func organizationUserToGen(row *orgrepo.ListOrganizationUsersRow) *gen.OrganizationUser {
	if row == nil {
		return nil
	}
	createdAt := ""
	if row.CreatedAt.Valid {
		createdAt = row.CreatedAt.Time.UTC().Format(time.RFC3339)
	}
	updatedAt := ""
	if row.UpdatedAt.Valid {
		updatedAt = row.UpdatedAt.Time.UTC().Format(time.RFC3339)
	}
	var lastLogin *string
	if row.UserLastLogin.Valid {
		s := row.UserLastLogin.Time.UTC().Format(time.RFC3339)
		lastLogin = &s
	}
	return &gen.OrganizationUser{
		ID:                 strconv.FormatInt(row.ID, 10),
		OrganizationID:     row.OrganizationID,
		UserID:             conv.FromPGTextOrEmpty[string](row.UserID),
		Name:               row.UserDisplayName,
		Email:              row.UserEmail,
		PhotoURL:           conv.FromPGText[string](row.UserPhotoUrl),
		WorkosMembershipID: conv.FromPGText[string](row.WorkosMembershipID),
		CreatedAt:          createdAt,
		UpdatedAt:          updatedAt,
		LastLogin:          lastLogin,
	}
}

func fullSvixAppPortalCapabilities() []models.AppPortalCapability {
	return []models.AppPortalCapability{
		models.APPPORTALCAPABILITY_VIEW_BASE,
		models.APPPORTALCAPABILITY_VIEW_ENDPOINT_SECRET,
		models.APPPORTALCAPABILITY_MANAGE_ENDPOINT_SECRET,
		models.APPPORTALCAPABILITY_MANAGE_TRANSFORMATIONS,
		models.APPPORTALCAPABILITY_CREATE_ATTEMPTS,
		models.APPPORTALCAPABILITY_MANAGE_ENDPOINT,
	}
}
func minimumSvixAppPortalCapabilities() []models.AppPortalCapability {
	return []models.AppPortalCapability{models.APPPORTALCAPABILITY_VIEW_BASE}
}

// emitOrganizationCreated reports a platform-admin provisioned organization.
func (s *Service) emitOrganizationCreated(ctx context.Context, email string, org orgrepo.OrganizationMetadatum) {
	s.growth.Emit(ctx, growthsignals.ActivityEvent{
		Activity:       growthsignals.ActivityOrganizationCreated,
		OrganizationID: org.ID,
		ProjectID:      uuid.Nil,
		ActorID:        email,
		ActorType:      urn.PrincipalTypeEmail,
		ActorEmail:     email,
		ActorName:      "",
		SubjectName:    org.Name,
		ActingSurface:  string(audit.SurfaceAdmin),
		AuditAction:    "",
		DashboardURL:   "",
		Extra:          map[string]string{"created_via": "platform_admin_invite"},
	})
}
