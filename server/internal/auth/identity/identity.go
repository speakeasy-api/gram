package identity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/agentownership"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/orgslug"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/pylon"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/users"
	userRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// IDPClient is the slim interface for IDP code exchange. Wraps the WorkOS
// user-management SDK so Speakeasy doesn't leak SDK types with irrelevant
// browser-flow fields (CodeVerifier, IPAddress, UserAgent).
type IDPClient interface {
	AuthenticateWithCode(ctx context.Context, clientID, code string) (*AuthenticateResult, error)
	CreateMagicAuth(ctx context.Context, email string) (*MagicAuthChallenge, error)
	AuthenticateWithMagicAuth(ctx context.Context, clientID, email, code string) (*AuthenticateResult, error)
	SetEmailVerified(ctx context.Context, userID string) error
}

// ScreenHintSignIn is the AuthKit screen_hint value for the sign-in screen.
const ScreenHintSignIn = "sign-in"

type AuthorizationURLParams struct {
	CallbackURL     string
	Scope           string
	State           string
	ScopesSupported []string

	// LoginHint pre-fills the email field on the identity provider's screen.
	// Optional; omitted from the URL when empty.
	LoginHint string

	// ScreenHint selects which AuthKit screen to land on, and only applies
	// while provider is "authkit". Omitted when empty, which leaves the choice
	// to AuthKit: it opens on the waitlist form while the waitlist is on. MCP
	// connect flows and sign-ins from a device agent, hooks plugin, or CLI set
	// ScreenHintSignIn so they always open on sign-in.
	ScreenHint string

	// Prompt "login" forces the user to authenticate again rather than
	// reuse an existing session. Omitted when empty.
	Prompt string

	// OrganizationID is a WorkOS organization AuthKit selects for the user,
	// skipping its organization picker. Omitted when empty.
	OrganizationID string
}

// AuthenticateResult holds the fields Speakeasy uses from the IDP code exchange.
type AuthenticateResult struct {
	AccessToken    string
	OrganizationID string // WorkOS org ID the user selected during auth (may be empty)
	// AuthenticationMethod is WorkOS's method for this sign-in, e.g. "SSO".
	AuthenticationMethod string
	Evidence             SignInEvidence
	User                 AuthenticatedUser
	impersonatorEmail    string
}

type MagicAuthChallenge struct {
	Email string
	Code  string
}

// AuthenticatedUser holds the user fields Speakeasy reads after IDP authentication.
type AuthenticatedUser struct {
	ID                string
	FirstName         string
	LastName          string
	Email             string
	EmailVerified     bool
	ProfilePictureURL string
	ExternalID        string
}

// WorkOSClient is the subset of workos.Client needed for identity resolution:
// org membership sync, cross-system ID synchronization, org provisioning, and
// the signup-time email lookup that keeps existing AuthKit users off the
// hosted sign-up screen.
type WorkOSClient interface {
	ListUserMemberships(ctx context.Context, userID string) ([]workos.Member, error)
	GetOrganization(ctx context.Context, orgID string) (*workos.Organization, error)
	EnsureUserExternalID(ctx context.Context, workosUserID, gramUserID string) error
	EnsureOrgExternalID(ctx context.Context, workosOrgID, gramOrgID string) error
	UpdateOrganizationExternalID(ctx context.Context, workosOrgID, externalID string) error
	CreateOrganization(ctx context.Context, name, gramOrgID string) (string, error)
	CreateOrganizationMembership(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*workos.Member, error)
	DeleteOrganizationMembership(ctx context.Context, membershipID string) error
	GetOrgMembership(ctx context.Context, workosUserID, workosOrgID string) (*workos.Member, error)
	UpdateMemberRoles(ctx context.Context, membershipID string, roleSlugs []string) (*workos.Member, error)
	GetUserByEmail(ctx context.Context, email string) (*workos.User, error)
}

// IDPUserInfo represents the user identity returned by the IDP after code exchange.
type IDPUserInfo struct {
	Sub             string  `json:"sub"`
	Email           string  `json:"email"`
	Name            string  `json:"name"`
	Picture         *string `json:"picture,omitempty"`
	ExternalID      string  `json:"-"`
	WorkOSSessionID string  `json:"-"`
	OrganizationID  string  `json:"-"` // WorkOS org ID selected during auth
	// AuthenticationMethod is WorkOS's method for this sign-in, e.g. "SSO".
	AuthenticationMethod string         `json:"-"`
	Evidence             SignInEvidence `json:"-"`
	impersonatorEmail    string
}

// ImpersonatorEmail returns the WorkOS Dashboard operator who initiated an
// impersonation session. It is empty for ordinary authentication.
func (u *IDPUserInfo) ImpersonatorEmail() string {
	if u == nil {
		return ""
	}
	return u.impersonatorEmail
}

// WithImpersonatorEmailForTest returns a copy of u carrying impersonatorEmail
// for test fixtures. It panics outside tests so production code cannot forge
// impersonation provenance.
func (u *IDPUserInfo) WithImpersonatorEmailForTest(email string) *IDPUserInfo {
	if !testing.Testing() {
		panic("identity: WithImpersonatorEmailForTest called outside tests")
	}
	var cp IDPUserInfo
	if u != nil {
		cp = *u
	}
	cp.impersonatorEmail = email
	return &cp
}

// Resolver handles identity concerns: IDP code exchange, user upsert, org
// membership sync, user-info caching, and authorization URL construction.
type Resolver struct {
	logger        *slog.Logger
	tracer        trace.Tracer
	userInfoCache cache.TypedCacheObject[sessions.CachedUserInfo]
	idpBaseURL    string
	idpClientID   string
	idpClient     IDPClient
	workosClient  WorkOSClient
	orgRepo       *orgRepo.Queries
	userRepo      *userRepo.Queries
	pylon         *pylon.Pylon
	posthog       *posthog.Posthog
	growth        *growthsignals.Emitter

	// newOrganizationDefaultHost is recorded as the default host of
	// organizations membership sync creates.
	newOrganizationDefaultHost pgtype.Text

	orgCreations *orgprovision.CreationRecorder

	// newOrganizations provisions the organizations membership sync creates.
	newOrganizations NewOrganizationProvisioning
}

// NewOrganizationProvisioning gives an organization that membership sync
// creates what an organization created from its WorkOS event starts with. Its
// packages import this one, so the server passes their functions in.
type NewOrganizationProvisioning struct {
	// SeedFeatures enables the default entitlements of an organization
	// created in tx.
	SeedFeatures func(ctx context.Context, tx pgx.Tx, organizationID string) error

	// SeedAuthClientDefaults grants the personal auth client default to an
	// organization created in tx.
	SeedAuthClientDefaults func(ctx context.Context, tx pgx.Tx, organizationID string) error

	// ProvisionIssuer creates the inbound session issuer of an organization
	// created in tx.
	ProvisionIssuer func(ctx context.Context, tx pgx.Tx, organizationID string, actor urn.Principal, actorDisplayName *string) error
}

// errNewOrganizationProvisioningUnset refuses an organization membership sync
// would create on a resolver whose SetNewOrganizationProvisioning was never
// called, so a missed wiring fails the login instead of skipping setup.
var errNewOrganizationProvisioningUnset = errors.New("new organization provisioning is not configured")

// membershipSyncActor is who the audit log names for an organization
// membership sync creates.
var membershipSyncActor = urn.NewSystemPrincipal("workos-membership-sync")

func NewResolver(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	redisClient cache.Cache,
	idpBaseURL string,
	idpClientID string,
	idpClient IDPClient,
	workosClient WorkOSClient,
	orgRepo *orgRepo.Queries,
	userRepo *userRepo.Queries,
	pylon *pylon.Pylon,
	posthog *posthog.Posthog,
	growth *growthsignals.Emitter,
	suffix cache.Suffix,
) *Resolver {
	logger = logger.With(attr.SlogComponent("identity"))
	return &Resolver{
		logger:        logger,
		tracer:        tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/auth/identity"),
		userInfoCache: cache.NewTypedObjectCache[sessions.CachedUserInfo](logger.With(attr.SlogCacheNamespace("user_info")), redisClient, suffix),
		idpBaseURL:    idpBaseURL,
		idpClientID:   idpClientID,
		idpClient:     idpClient,
		workosClient:  workosClient,
		orgRepo:       orgRepo,
		userRepo:      userRepo,
		pylon:         pylon,
		posthog:       posthog,
		growth:        growth,

		newOrganizationDefaultHost: pgtype.Text{String: "", Valid: false},
		orgCreations:               nil,
		newOrganizations:           NewOrganizationProvisioning{SeedFeatures: nil, SeedAuthClientDefaults: nil, ProvisionIssuer: nil},
	}
}

// SetNewOrganizationProvisioning wires the provisioning of organizations
// membership sync creates. Until every function is set, membership sync
// refuses to create an organization rather than leave one unprovisioned.
func (r *Resolver) SetNewOrganizationProvisioning(provisioning NewOrganizationProvisioning) {
	r.newOrganizations = provisioning
}

// SetOrganizationCreationRecorder wires the counter for organizations
// membership sync creates. Unset records none.
func (r *Resolver) SetOrganizationCreationRecorder(recorder *orgprovision.CreationRecorder) {
	r.orgCreations = recorder
}

// SetNewOrganizationDefaultHost sets the default host recorded on
// organizations membership sync creates. Unset records none.
func (r *Resolver) SetNewOrganizationDefaultHost(host pgtype.Text) {
	r.newOrganizationDefaultHost = host
}

// ExchangeCodeForTokens exchanges an authorization code for user identity
// via the WorkOS user-management SDK.
func (r *Resolver) ExchangeCodeForTokens(ctx context.Context, code string) (_ *IDPUserInfo, err error) {
	ctx, span := r.tracer.Start(ctx, "identity.exchangeCodeForTokens")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	resp, err := r.idpClient.AuthenticateWithCode(ctx, r.idpClientID, code)
	if err != nil {
		return nil, &providerError{operation: "code exchange", cause: err}
	}
	if resp == nil {
		return nil, errors.New("workos authenticate with code: empty response")
	}

	return idpUserInfoFromAuthenticateResult(resp), nil
}

func (r *Resolver) AuthenticateWithMagicAuth(ctx context.Context, email string) (_ *IDPUserInfo, err error) {
	ctx, span := r.tracer.Start(ctx, "identity.authenticateWithMagicAuth")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	challenge, err := r.idpClient.CreateMagicAuth(ctx, email)
	if err != nil {
		return nil, &providerError{operation: "magic auth creation", cause: err}
	}
	if challenge == nil || challenge.Code == "" {
		return nil, errors.New("workos create magic auth: empty code")
	}

	resp, err := r.idpClient.AuthenticateWithMagicAuth(ctx, r.idpClientID, challenge.Email, challenge.Code)
	if err != nil {
		return nil, &providerError{operation: "magic auth", cause: err}
	}
	if resp == nil {
		return nil, errors.New("workos authenticate with magic auth: empty response")
	}
	if !resp.User.EmailVerified {
		if err := r.idpClient.SetEmailVerified(ctx, resp.User.ID); err != nil {
			return nil, &providerError{operation: "email verification", cause: err}
		}
	}

	return idpUserInfoFromAuthenticateResult(resp), nil
}

func idpUserInfoFromAuthenticateResult(resp *AuthenticateResult) *IDPUserInfo {
	name := strings.TrimSpace(resp.User.FirstName + " " + resp.User.LastName)
	var picture *string
	if resp.User.ProfilePictureURL != "" {
		picture = &resp.User.ProfilePictureURL
	}

	return &IDPUserInfo{
		Sub:                  resp.User.ID,
		Email:                resp.User.Email,
		Name:                 name,
		Picture:              picture,
		ExternalID:           resp.User.ExternalID,
		WorkOSSessionID:      extractSessionIDFromJWT(resp.AccessToken),
		OrganizationID:       resp.OrganizationID,
		AuthenticationMethod: resp.AuthenticationMethod,
		Evidence:             resp.Evidence,
		impersonatorEmail:    resp.impersonatorEmail,
	}
}

func extractSessionIDFromJWT(token string) string {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return claims.SID
}

// UpsertUserResult describes the Speakeasy user selected for an IDP identity.
type UpsertUserResult struct {
	UserID      string
	Reactivated bool
}

// UpsertUserFromIDP upserts a user record from OIDC identity claims and
// returns the user ID.
func (r *Resolver) UpsertUserFromIDP(ctx context.Context, idpUser *IDPUserInfo) (string, error) {
	result, err := r.UpsertUserFromIDPWithResult(ctx, idpUser)
	return result.UserID, err
}

// UpsertUserFromIDPWithResult also reports whether login reactivated a user
// previously deleted by WorkOS.
func (r *Resolver) UpsertUserFromIDPWithResult(ctx context.Context, idpUser *IDPUserInfo) (UpsertUserResult, error) {
	return r.upsertUserFromIDP(ctx, idpUser, nil)
}

// upsertUserFromIDP is UpsertUserFromIDPWithResult with optional sign-up
// attribution, which is attached to the first-time sign-up event when this
// call creates the user.
func (r *Resolver) upsertUserFromIDP(ctx context.Context, idpUser *IDPUserInfo, attribution *SignupAttribution) (_ UpsertUserResult, err error) {
	ctx, span := r.tracer.Start(ctx, "identity.upsertUserFromIDP")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	gramUserID, admin, reactivated := r.resolveGramUserID(ctx, idpUser)
	span.SetAttributes(
		attr.AuthUserID(gramUserID),
		attr.WorkOSUserID(idpUser.Sub),
		attr.ExternalUserID(idpUser.ExternalID),
	)

	user, err := r.userRepo.UpsertUser(ctx, userRepo.UpsertUserParams{
		ID:          gramUserID,
		Email:       idpUser.Email,
		DisplayName: idpUser.Name,
		PhotoUrl:    conv.PtrToPGText(idpUser.Picture),
		Admin:       admin,
	})
	if err != nil {
		return UpsertUserResult{}, fmt.Errorf("upsert user: %w", err)
	}

	if err := r.userRepo.OverwriteUserWorkosID(ctx, userRepo.OverwriteUserWorkosIDParams{
		ID:       gramUserID,
		WorkosID: pgtype.Text{String: idpUser.Sub, Valid: true},
	}); err != nil {
		return UpsertUserResult{}, fmt.Errorf("set workos_id on user: %w", err)
	}
	if err := r.reassignWorkOSIdentity(ctx, gramUserID, idpUser.Sub); err != nil {
		return UpsertUserResult{}, err
	}

	if r.workosClient != nil {
		if err := r.workosClient.EnsureUserExternalID(ctx, idpUser.Sub, gramUserID); err != nil {
			r.logger.ErrorContext(ctx, "failed to sync external_id to workos",
				attr.SlogError(err),
				attr.SlogWorkOSUserID(idpUser.Sub),
				attr.SlogAuthUserID(gramUserID),
			)
		}
	}

	if user.WasCreated {
		properties := attribution.Properties()
		properties["email"] = user.Email
		properties["display_name"] = user.DisplayName
		if err := r.posthog.CaptureEvent(ctx, "is_first_time_user_signup", user.Email, properties); err != nil {
			r.logger.ErrorContext(ctx, "failed to capture is_first_time_user_signup event", attr.SlogError(err))
		}

		r.emitSignup(ctx, user.Email, user.DisplayName)
	}

	return UpsertUserResult{UserID: user.ID, Reactivated: reactivated}, nil
}

func (r *Resolver) reassignWorkOSIdentity(ctx context.Context, gramUserID, newWorkosID string) error {
	if gramUserID == "" || newWorkosID == "" {
		return nil
	}

	if err := r.orgRepo.ReassignOrganizationUserWorkOSID(ctx, orgRepo.ReassignOrganizationUserWorkOSIDParams{
		NewWorkosUserID: conv.ToPGText(newWorkosID),
		UserID:          conv.ToPGText(gramUserID),
	}); err != nil {
		return fmt.Errorf("reassign organization memberships to workos user: %w", err)
	}

	if err := r.orgRepo.LinkRoleAssignmentsToUser(ctx, orgRepo.LinkRoleAssignmentsToUserParams{
		UserID:       conv.ToPGText(gramUserID),
		WorkosUserID: newWorkosID,
	}); err != nil {
		return fmt.Errorf("link organization role assignments to user: %w", err)
	}
	if err := r.orgRepo.RetireCollidingOrganizationRoleAssignments(ctx, orgRepo.RetireCollidingOrganizationRoleAssignmentsParams{
		UserID:          conv.ToPGText(gramUserID),
		NewWorkosUserID: newWorkosID,
	}); err != nil {
		return fmt.Errorf("retire colliding organization role assignments: %w", err)
	}
	if err := r.orgRepo.RetireDuplicateLeftoverOrganizationRoleAssignments(ctx, orgRepo.RetireDuplicateLeftoverOrganizationRoleAssignmentsParams{
		UserID:          conv.ToPGText(gramUserID),
		NewWorkosUserID: newWorkosID,
	}); err != nil {
		return fmt.Errorf("retire duplicate leftover organization role assignments: %w", err)
	}
	if err := r.orgRepo.ReassignOrganizationRoleAssignmentWorkOSID(ctx, orgRepo.ReassignOrganizationRoleAssignmentWorkOSIDParams{
		NewWorkosUserID: newWorkosID,
		UserID:          conv.ToPGText(gramUserID),
	}); err != nil {
		return fmt.Errorf("reassign organization role assignments to workos user: %w", err)
	}

	return nil
}

func (r *Resolver) resolveGramUserID(ctx context.Context, idpUser *IDPUserInfo) (string, bool, bool) {
	if existing, err := r.userRepo.GetUserByEmail(ctx, idpUser.Email); err == nil {
		return existing.ID, existing.Admin, existing.WorkosDeletedAt.Valid
	}
	if idpUser.ExternalID != "" {
		return idpUser.ExternalID, false, false
	}
	return users.UserIDFromWorkOSID(idpUser.Sub), false, false
}

// BuildUserInfoFromDB constructs a CachedUserInfo by querying user data and
// organization memberships from the database.
func (r *Resolver) BuildUserInfoFromDB(ctx context.Context, userID string) (*sessions.CachedUserInfo, error) {
	ctx, span := r.tracer.Start(ctx, "identity.buildUserInfoFromDB")
	defer span.End()

	user, err := r.userRepo.GetUser(ctx, userID)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("get user: %w", err)
	}

	orgRows, err := r.orgRepo.ListOrganizationsForUser(ctx, conv.ToPGText(userID))
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("list organizations for user: %w", err)
	}

	organizations := make([]sessions.Organization, len(orgRows))
	for i, org := range orgRows {
		var workosID *string
		if org.WorkosID.Valid {
			workosID = &org.WorkosID.String
		}
		organizations[i] = sessions.Organization{
			ID:                 org.ID,
			Name:               org.Name,
			Slug:               org.Slug,
			WorkosID:           workosID,
			UserWorkspaceSlugs: []string{org.Slug},
			SSOEnabled:         org.SsoEnabled.Bool,
			SCIMEnabled:        org.ScimEnabled.Bool,
		}
	}

	var pylonSignature *string
	if sig, err := r.pylon.Sign(user.Email); err != nil {
		r.logger.ErrorContext(ctx, "error signing user email", attr.SlogError(err))
	} else if sig != "" {
		pylonSignature = &sig
	}

	displayName := user.DisplayName
	var photoURL *string
	if user.PhotoUrl.Valid {
		photoURL = &user.PhotoUrl.String
	}

	return &sessions.CachedUserInfo{
		UserID:             user.ID,
		Email:              user.Email,
		Admin:              user.Admin,
		DisplayName:        &displayName,
		PhotoURL:           photoURL,
		UserPylonSignature: pylonSignature,
		Organizations:      organizations,
	}, nil
}

// IDPLoginOptions controls the bootstrap that follows a successful IDP code
// exchange.
type IDPLoginOptions struct {
	// SkipMembershipSync leaves local organization memberships as they are.
	// Support logins set it so a platform admin's session never reconciles
	// memberships against WorkOS.
	SkipMembershipSync bool

	// Attribution is where a dashboard sign-up came from. Attached to the
	// first-time sign-up event when this login creates the user; nil for
	// ordinary logins and for flows that don't start on the sign-up page.
	Attribution *SignupAttribution
}

// IDPLoginResult is the Speakeasy identity established by CompleteIDPLogin.
type IDPLoginResult struct {
	// UserID is the Speakeasy user selected for the IDP identity.
	UserID string

	// Reactivated reports that the login revived a user previously deleted
	// by WorkOS.
	Reactivated bool

	// UserInfo is the user's fresh profile and organization list, read after
	// memberships were reconciled.
	UserInfo *sessions.CachedUserInfo

	// MembershipRoles are the identity-provider role slugs observed while
	// reconciling memberships. Nil when membership sync did not run.
	MembershipRoles []IDPMembershipRole
}

// IDPMembershipRole is one identity-provider membership and the roles on it.
type IDPMembershipRole struct {
	// WorkOSOrganizationID is the identity-provider organization id.
	WorkOSOrganizationID string

	// WorkOSMembershipID is the identity-provider membership id.
	WorkOSMembershipID string

	// WorkOSUserID is the identity-provider user id on the membership.
	WorkOSUserID string

	// RoleSlugs are the roles reported for the membership. An empty list means
	// none were reported, and must not be applied as "remove every role".
	RoleSlugs []string
}

// CompleteIDPLogin is the single bootstrap every IDP-backed login runs after
// the code exchange: it upserts the user, reconciles local organization
// memberships from WorkOS, and returns user info that reflects those rows.
// Every login surface (dashboard, MCP server, Platform MCP) goes through it so
// an organization access check made right after cannot disagree with WorkOS
// or with a cached organization list.
func (r *Resolver) CompleteIDPLogin(ctx context.Context, idpUser *IDPUserInfo, opts IDPLoginOptions) (IDPLoginResult, error) {
	// A user staff blocked from the platform gets no session on any login
	// surface, and nothing is written for them: not the user upsert, not the
	// membership sync. Checked by email before the upsert, then by user ID in
	// case the identity provider changed the email. Read uncached so a fresh
	// block applies at once.
	blockedEmail, err := r.userRepo.IsEmailBlacklisted(ctx, idpUser.Email)
	if err != nil {
		return IDPLoginResult{}, fmt.Errorf("check user email block: %w", err)
	}
	if blockedEmail {
		return IDPLoginResult{}, ErrUserBlocked
	}
	upserted, err := r.upsertUserFromIDP(ctx, idpUser, opts.Attribution)
	if err != nil {
		return IDPLoginResult{}, err
	}
	blocked, err := r.userRepo.IsUserBlacklisted(ctx, upserted.UserID)
	if err != nil {
		return IDPLoginResult{}, fmt.Errorf("check user block: %w", err)
	}
	if blocked {
		return IDPLoginResult{}, ErrUserBlocked
	}

	var membershipRoles []IDPMembershipRole
	if !opts.SkipMembershipSync && idpUser.Sub != "" {
		members, err := r.syncMembershipsFromWorkOS(ctx, upserted.UserID, idpUser.Sub, upserted.Reactivated)
		if err != nil {
			return IDPLoginResult{}, err
		}
		membershipRoles = idpMembershipRoles(members)
	}
	// Read the login result directly from the database, independent of cache
	// freshness. Refreshing the cache is best effort, and a membership change
	// that lands during this read leaves the cache empty.
	// Login membership gates use IsOrganizationMember rather than the cached
	// org list.
	userInfo, err := r.BuildUserInfoFromDB(ctx, upserted.UserID)
	if err != nil {
		return IDPLoginResult{}, err
	}
	userInfo, err = r.storeUserInfo(ctx, *userInfo)
	if err != nil {
		return IDPLoginResult{}, err
	}

	return IDPLoginResult{
		UserID:          upserted.UserID,
		Reactivated:     upserted.Reactivated,
		UserInfo:        userInfo,
		MembershipRoles: membershipRoles,
	}, nil
}

func idpMembershipRoles(members []workos.Member) []IDPMembershipRole {
	if len(members) == 0 {
		return nil
	}
	roles := make([]IDPMembershipRole, 0, len(members))
	for _, member := range members {
		roles = append(roles, IDPMembershipRole{
			WorkOSOrganizationID: member.OrganizationID,
			WorkOSMembershipID:   member.ID,
			WorkOSUserID:         member.UserID,
			RoleSlugs:            append([]string(nil), member.RoleSlugs...),
		})
	}
	return roles
}

// SyncMembershipsFromWorkOS refreshes local WorkOS organization memberships
// and invalidates cached user info so the next read observes the synced rows.
func (r *Resolver) SyncMembershipsFromWorkOS(ctx context.Context, gramUserID, workosUserID string) error {
	_, err := r.syncMembershipsFromWorkOS(ctx, gramUserID, workosUserID, false)
	return err
}

// SyncMembershipsFromWorkOSPreservingExisting imports current WorkOS
// memberships without pruning access restored from a deleted WorkOS identity.
func (r *Resolver) SyncMembershipsFromWorkOSPreservingExisting(ctx context.Context, gramUserID, workosUserID string) error {
	_, err := r.syncMembershipsFromWorkOS(ctx, gramUserID, workosUserID, true)
	return err
}

// syncMembershipsFromWorkOS mirrors the user's WorkOS memberships and returns
// those an active local relationship is bound to.
func (r *Resolver) syncMembershipsFromWorkOS(ctx context.Context, gramUserID, workosUserID string, preserveExisting bool) ([]workos.Member, error) {
	if r.workosClient == nil || workosUserID == "" {
		return nil, nil
	}

	// Read before WorkOS, so a relationship that changes while WorkOS answers
	// is recognized as newer than the snapshot.
	userID := conv.ToPGTextEmpty(gramUserID)
	observed, err := r.orgRepo.ListUserOrganizationRelationshipVersions(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list organization relationship versions: %w", err)
	}
	observedIDs := make([]int64, len(observed))
	observedUpdatedAts := make([]pgtype.Timestamptz, len(observed))
	for i, rel := range observed {
		observedIDs[i] = rel.ID
		observedUpdatedAts[i] = rel.UpdatedAt
	}

	members, err := r.workosClient.ListUserMemberships(ctx, workosUserID)
	if err != nil {
		return nil, fmt.Errorf("list workos memberships: %w", err)
	}

	for _, m := range members {
		if err := r.upsertOrgFromMembership(ctx, m); err != nil {
			return nil, err
		}
	}

	workosOrgIDs := make([]string, len(members))
	membershipIDs := make([]string, len(members))
	for i, m := range members {
		workosOrgIDs[i] = m.OrganizationID
		membershipIDs[i] = m.ID
	}
	tx, err := r.orgRepo.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin membership reconciliation: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	qtx := orgRepo.New(tx)
	lost, err := qtx.SetUserWorkOSMemberships(ctx, orgRepo.SetUserWorkOSMembershipsParams{
		UserID:              userID,
		PreserveExisting:    preserveExisting,
		WorkosOrgIds:        workosOrgIDs,
		WorkosMembershipIds: membershipIDs,
		ObservedIds:         observedIDs,
		ObservedUpdatedAts:  observedUpdatedAts,
	})
	if err != nil {
		return nil, fmt.Errorf("set user workos memberships: %w", err)
	}
	for _, membership := range lost {
		if err := agentownership.LatchOwnerLossByMembership(ctx, tx, membership.OrganizationID, gramUserID, agentownership.OwnerReassignmentReasonMembershipLost, agentownership.SystemActor, nil); err != nil {
			return nil, fmt.Errorf("latch agent owner membership loss: %w", err)
		}
	}
	// The snapshot's roles speak only for memberships that are still current.
	current, err := qtx.ListActiveWorkOSMembershipIDs(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list current workos memberships: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit membership reconciliation: %w", err)
	}
	members = slices.DeleteFunc(slices.Clone(members), func(m workos.Member) bool { return !slices.Contains(current, m.ID) })

	if err := r.InvalidateUserInfoCache(ctx, gramUserID); err != nil {
		return nil, fmt.Errorf("invalidate user info cache: %w", err)
	}
	return members, nil
}

func (r *Resolver) UpdateOrganizationMembershipRole(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (string, error) {
	if r.workosClient == nil || workosUserID == "" || workosOrgID == "" || roleSlug == "" {
		return "", nil
	}

	membership, err := r.workosClient.GetOrgMembership(ctx, workosUserID, workosOrgID)
	if err != nil {
		return "", fmt.Errorf("get WorkOS organization membership: %w", err)
	}
	if membership == nil || membership.ID == "" {
		return "", errors.New("WorkOS organization membership not found")
	}
	// Add the invited role to whatever roles the member already has,
	// rather than replacing them (multi-role safe).
	newSlugs := membership.RoleSlugs
	alreadyHas := slices.Contains(newSlugs, roleSlug)
	if alreadyHas {
		return membership.ID, nil
	}
	newSlugs = append(newSlugs, roleSlug)

	updated, err := r.workosClient.UpdateMemberRoles(ctx, membership.ID, newSlugs)
	if err != nil {
		return "", fmt.Errorf("update WorkOS organization membership role: %w", err)
	}
	if updated != nil && updated.ID != "" {
		return updated.ID, nil
	}
	return membership.ID, nil
}

// upsertOrgFromMembership reconciles the local org row for one WorkOS
// membership. Steady-state callers (local org already linked to this WorkOS
// org) make zero WorkOS API calls. WorkOS reads happen only when the local
// row is missing the link and we need the external_id or org name to create
// or merge it. After any local mutation we push the gram org ID back to
// WorkOS as external_id, the only place that link is authored — the
// background webhook reconcile path sets workos_id locally but never writes
// external_id remotely.
func (r *Resolver) upsertOrgFromMembership(ctx context.Context, m workos.Member) error {
	_, err := r.orgRepo.GetOrganizationByWorkosID(ctx, pgtype.Text{String: m.OrganizationID, Valid: true})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		// fall through to the create / link path below
	default:
		return fmt.Errorf("lookup org by workos id %q: %w", m.OrganizationID, err)
	}

	org, err := r.workosClient.GetOrganization(ctx, m.OrganizationID)
	if err != nil {
		return fmt.Errorf("get workos organization %q: %w", m.OrganizationID, err)
	}

	gramOrgID := org.ExternalID
	if gramOrgID == "" {
		gramOrgID = orgid.FromWorkOSID(m.OrganizationID)
	}

	slug, err := orgslug.StableBase(org.Name, m.OrganizationID)
	if err != nil {
		return fmt.Errorf("derive slug for WorkOS organization %q: %w", m.OrganizationID, err)
	}

	existingOrg, err := r.orgRepo.GetOrganizationMetadata(ctx, gramOrgID)
	switch {
	case err == nil:
		if existingOrg.WorkosID.Valid {
			// The initial lookup by workos_id missed, so the row's workos_id
			// can only be a different WorkOS org pointing at the same gram ID
			// — a real conflict.
			return fmt.Errorf("workos organization %q resolved to gram organization %q with different workos_id %q", m.OrganizationID, gramOrgID, existingOrg.WorkosID.String)
		}
		if _, err := r.orgRepo.SetOrgWorkosID(ctx, orgRepo.SetOrgWorkosIDParams{
			WorkosID:       pgtype.Text{String: m.OrganizationID, Valid: true},
			OrganizationID: gramOrgID,
		}); err != nil {
			return fmt.Errorf("set workos id for organization %q: %w", gramOrgID, err)
		}
	case errors.Is(err, pgx.ErrNoRows):
		synced, created, err := r.createOrgFromMembership(ctx, m.OrganizationID, gramOrgID, org.Name, slug)
		if err != nil {
			return err
		}
		if created {
			r.orgCreations.RecordCreated(ctx, synced, "")
		}
	default:
		return fmt.Errorf("get org metadata for workos organization %q: %w", m.OrganizationID, err)
	}

	if err := r.workosClient.EnsureOrgExternalID(ctx, m.OrganizationID, gramOrgID); err != nil {
		r.logger.ErrorContext(ctx, "failed to sync org external_id to workos",
			attr.SlogError(err),
			attr.SlogWorkOSOrganizationID(m.OrganizationID),
			attr.SlogOrganizationID(gramOrgID),
		)
	}

	return nil
}

// createOrgFromMembership inserts the organization a membership names before
// its WorkOS creation event arrives. That event then finds the row and skips
// creation, so the organization is provisioned here, in the same transaction.
func (r *Resolver) createOrgFromMembership(ctx context.Context, workosOrgID, gramOrgID, name, slug string) (orgRepo.UpsertOrganizationMetadataRow, bool, error) {
	var none orgRepo.UpsertOrganizationMetadataRow
	provisioning := r.newOrganizations
	if provisioning.SeedFeatures == nil || provisioning.SeedAuthClientDefaults == nil || provisioning.ProvisionIssuer == nil {
		return none, false, fmt.Errorf("create workos organization %q from membership: %w", workosOrgID, errNewOrganizationProvisioningUnset)
	}

	tx, err := r.orgRepo.Begin(ctx)
	if err != nil {
		return none, false, fmt.Errorf("begin organization creation for workos organization %q: %w", workosOrgID, err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	qtx := orgRepo.New(tx)

	uniqueSlug, err := orgslug.FindUnique(ctx, qtx, slug)
	if err != nil {
		return none, false, fmt.Errorf("find unique slug for workos organization %q: %w", workosOrgID, err)
	}
	synced, created, err := qtx.UpsertOrganizationMetadataWithCreation(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          gramOrgID,
		Name:        name,
		Slug:        uniqueSlug,
		WorkosID:    pgtype.Text{String: workosOrgID, Valid: true},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
		// Null, not a source of its own. WorkOS tells this path that an
		// organization exists, never what asked for it, and a row it
		// inserts first is filled in by the flow that did know.
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    r.newOrganizationDefaultHost,
	})
	if err != nil {
		return none, false, fmt.Errorf("upsert org metadata from workos %q: %w", workosOrgID, err)
	}
	if created {
		if err := r.provisionNewOrganization(ctx, tx, gramOrgID); err != nil {
			return none, false, fmt.Errorf("provision organization %q from workos membership: %w", gramOrgID, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return none, false, fmt.Errorf("commit organization creation for workos organization %q: %w", workosOrgID, err)
	}
	return synced, created, nil
}

// provisionNewOrganization seeds an organization created in tx with its
// default entitlements, the personal auth client default and its user session
// issuer, in the order the WorkOS creation event applies them.
func (r *Resolver) provisionNewOrganization(ctx context.Context, tx pgx.Tx, organizationID string) error {
	if err := r.newOrganizations.SeedFeatures(ctx, tx, organizationID); err != nil {
		return fmt.Errorf("seed default entitlements: %w", err)
	}
	if err := r.newOrganizations.SeedAuthClientDefaults(ctx, tx, organizationID); err != nil {
		return fmt.Errorf("seed auth client defaults: %w", err)
	}
	if err := r.newOrganizations.ProvisionIssuer(ctx, tx, organizationID, membershipSyncActor, nil); err != nil {
		return fmt.Errorf("provision inbound session issuer: %w", err)
	}
	return nil
}

// GetUserInfo returns cached user info, falling back to a DB lookup on cache miss.
func (r *Resolver) GetUserInfo(ctx context.Context, userID string) (*sessions.CachedUserInfo, bool, error) {
	if userInfo, err := r.userInfoCache.Get(ctx, sessions.UserInfoCacheKey(userID)); err == nil {
		return &userInfo, true, nil
	}

	userInfo, err := r.BuildUserInfoFromDB(ctx, userID)
	if err != nil {
		return nil, false, fmt.Errorf("fetch user info: %w", err)
	}
	confirmed, err := r.storeUserInfo(ctx, *userInfo)
	if err != nil {
		return nil, false, err
	}
	return confirmed, false, nil
}

// userInfoRecheckTimeout bounds the second read, and separately the cleanup
// delete, that follow a user-info cache write. Both run detached from the
// request so a cancelled request cannot skip them; one database read or one
// Redis delete finishes well within five seconds.
const userInfoRecheckTimeout = 5 * time.Second

// storeUserInfo caches userInfo, then reads the user's access from the
// database again and deletes the entry when it differs or cannot be read.
// Every membership change deletes the entry after it commits, so a change
// that commits after this second read also comes after the write and removes
// it, and a change that commits before the second read is seen by it. Either
// way the cache does not keep user info read before the change. The second
// read runs even when the write reports an error, because the write may have
// landed. It returns the second read, so the caller acts on access confirmed
// after the write, or an error when the second read fails.
func (r *Resolver) storeUserInfo(ctx context.Context, userInfo sessions.CachedUserInfo) (*sessions.CachedUserInfo, error) {
	if err := r.userInfoCache.Store(ctx, userInfo); err != nil {
		r.logger.ErrorContext(ctx, "failed to store user info in cache", attr.SlogError(err))
	}

	recheckCtx, cancelRecheck := context.WithTimeout(context.WithoutCancel(ctx), userInfoRecheckTimeout)
	defer cancelRecheck()
	current, recheckErr := r.BuildUserInfoFromDB(recheckCtx, userInfo.UserID)
	if recheckErr == nil && sameAccess(userInfo, *current) {
		return current, nil
	}

	cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), userInfoRecheckTimeout)
	defer cancelCleanup()
	if err := r.InvalidateUserInfoCache(cleanupCtx, userInfo.UserID); err != nil {
		r.logger.ErrorContext(ctx, "failed to remove changed user info from cache", attr.SlogError(err))
	}
	if recheckErr != nil {
		return nil, fmt.Errorf("recheck user info: %w", recheckErr)
	}
	return current, nil
}

// sameAccess reports whether two reads of a user's info grant the same
// platform-admin status and organization memberships.
func sameAccess(a, b sessions.CachedUserInfo) bool {
	if a.Admin != b.Admin || len(a.Organizations) != len(b.Organizations) {
		return false
	}
	ids := make(map[string]struct{}, len(a.Organizations))
	for _, org := range a.Organizations {
		ids[org.ID] = struct{}{}
	}
	for _, org := range b.Organizations {
		if _, ok := ids[org.ID]; !ok {
			return false
		}
	}
	return true
}

// IsOrganizationMember reports whether the user holds an active membership in
// an enabled organization, read from the database. Login gates use it instead
// of HasAccessToOrganization so a stale cached organization list can never
// deny a member who was just synced.
func (r *Resolver) IsOrganizationMember(ctx context.Context, organizationID, userID string) (bool, error) {
	orgs, err := r.orgRepo.ListOrganizationsForUser(ctx, conv.ToPGText(userID))
	if err != nil {
		return false, fmt.Errorf("list organizations for user: %w", err)
	}
	return slices.ContainsFunc(orgs, func(org orgRepo.ListOrganizationsForUserRow) bool {
		return org.ID == organizationID
	}), nil
}

// HasAccessToOrganization checks whether the user belongs to the given org.
func (r *Resolver) HasAccessToOrganization(ctx context.Context, organizationID, userID string) (*sessions.Organization, string, bool) {
	userInfo, _, err := r.GetUserInfo(ctx, userID)
	if err != nil {
		return nil, "", false
	}

	for _, org := range userInfo.Organizations {
		if org.ID == organizationID {
			return &org, userInfo.Email, true
		}
	}
	return nil, userInfo.Email, false
}

// InvalidateUserInfoCache removes cached user info so the next GetUserInfo
// call rebuilds it from the database.
func (r *Resolver) InvalidateUserInfoCache(ctx context.Context, userID string) error {
	if err := sessions.InvalidateCachedUserInfo(ctx, &r.userInfoCache, userID); err != nil {
		return fmt.Errorf("cache delete: %w", err)
	}
	return nil
}

const workosAuthorizeEndpoint = "https://api.workos.com/user_management/authorize"

// BuildAuthorizationURL constructs the OIDC authorization URL that the
// browser should be redirected to.
func (r *Resolver) BuildAuthorizationURL(ctx context.Context, params AuthorizationURLParams) (*url.URL, error) {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", r.idpClientID)
	q.Set("redirect_uri", params.CallbackURL)
	q.Set("state", params.State)
	q.Set("scope", "openid email profile")
	q.Set("provider", "authkit")
	// Both hints are AuthKit features. Ordinary login leaves them empty so
	// the authorization URL stays unchanged. Signup may set login_hint for
	// either screen, and screen_hint only when the address is new.
	if params.LoginHint != "" {
		q.Set("login_hint", params.LoginHint)
	}
	if params.ScreenHint != "" {
		q.Set("screen_hint", params.ScreenHint)
	}
	if params.Prompt != "" {
		q.Set("prompt", params.Prompt)
	}
	if params.OrganizationID != "" {
		q.Set("organization_id", params.OrganizationID)
	}

	authorizeBase := workosAuthorizeEndpoint
	if !strings.HasPrefix(r.idpClientID, "client_") {
		authorizeBase = r.idpBaseURL + "/authorize"
	}

	authURL, err := url.Parse(fmt.Sprintf("%s?%s", authorizeBase, q.Encode()))
	if err != nil {
		r.logger.ErrorContext(ctx, "failed to parse OIDC authorization URL", attr.SlogError(err))
		return nil, fmt.Errorf("parse OIDC authorization URL: %w", err)
	}

	return authURL, nil
}

type ProvisionedOrganization struct {
	WorkOSOrganizationID string
	GramOrganizationID   string
	WorkOSUserID         string
	WorkOSMembershipID   string
}

// ProvisionOrgInWorkOS creates a WorkOS organization, derives a deterministic
// Speakeasy org ID (UUIDv5) from the returned WorkOS org ID, sets the external_id
// on the WorkOS org to the derived Speakeasy ID, and creates an admin membership
// linking the first user.
// When no WorkOS client is configured (tests, OSS), returns a random UUID as gramOrgID.
func (r *Resolver) ProvisionOrgInWorkOS(ctx context.Context, orgName, gramUserID string) (ProvisionedOrganization, error) {
	if r.workosClient == nil {
		return ProvisionedOrganization{
			WorkOSOrganizationID: "",
			GramOrganizationID:   uuid.New().String(),
			WorkOSUserID:         "",
			WorkOSMembershipID:   "",
		}, nil
	}

	// Look up user's WorkOS ID from the database.
	user, err := r.userRepo.GetUser(ctx, gramUserID)
	if err != nil {
		return ProvisionedOrganization{}, fmt.Errorf("look up user for WorkOS provisioning: %w", err)
	}
	if !user.WorkosID.Valid {
		return ProvisionedOrganization{}, fmt.Errorf("user %s has no workos_id", gramUserID)
	}

	created, err := orgprovision.CreateInWorkOS(ctx, r.workosClient, orgName)
	if err != nil {
		return ProvisionedOrganization{}, fmt.Errorf("provision organization in WorkOS: %w", err)
	}

	membership, err := r.workosClient.CreateOrganizationMembership(ctx, user.WorkosID.String, created.WorkOSOrganizationID, "admin")
	if err != nil {
		return ProvisionedOrganization{}, fmt.Errorf("create WorkOS organization membership: %w", err)
	}

	return ProvisionedOrganization{
		WorkOSOrganizationID: created.WorkOSOrganizationID,
		GramOrganizationID:   created.GramOrganizationID,
		WorkOSUserID:         user.WorkosID.String,
		WorkOSMembershipID:   membership.ID,
	}, nil
}

// ReleaseProvisionedMembership deletes the WorkOS admin membership that
// ProvisionOrgInWorkOS created, for a signup that was refused after the WorkOS
// call (self-serve paused mid-flight). Without it, membership sync could later
// import the abandoned organization as a quarantined membership, and that
// membership would count against the user's organization allowance once
// self-serve resumes. The sync tombstones the membership on its delete event.
func (r *Resolver) ReleaseProvisionedMembership(ctx context.Context, provisioned ProvisionedOrganization) error {
	if r.workosClient == nil || provisioned.WorkOSMembershipID == "" {
		return nil
	}
	if err := r.workosClient.DeleteOrganizationMembership(ctx, provisioned.WorkOSMembershipID); err != nil {
		return fmt.Errorf("delete abandoned WorkOS organization membership: %w", err)
	}
	return nil
}

// emitSignup reports a first-time signup and says whether it was invited or
// organic. The distinction is asked for at exactly this moment because it is
// only knowable here: the user row has just been created, so a live invitation
// addressed to them means somebody asked them to join, and its absence means
// they arrived on their own. A moment later the invitation is accepted and the
// evidence is gone.
//
// A failed lookup reports neither, rather than guessing "organic" and
// overstating self-serve growth.
func (r *Resolver) emitSignup(ctx context.Context, email, displayName string) {
	extra := map[string]string{}
	// Invitations are stored normalized, and the address arriving from the IDP
	// is not. Comparing them raw classified an invited user with a mixed-case
	// address as organic, which is the exact distinction this event exists for.
	invited, err := r.orgRepo.HasPendingInvitationForEmail(ctx, conv.NormalizeEmail(email))
	switch {
	case err != nil:
		r.logger.ErrorContext(ctx, "failed to classify signup source", attr.SlogError(err))
	case invited:
		extra[growthsignals.PropertySignupSource] = growthsignals.SignupSourceInvited
	default:
		extra[growthsignals.PropertySignupSource] = growthsignals.SignupSourceOrganic
	}

	r.growth.Emit(ctx, growthsignals.ActivityEvent{
		Activity:       growthsignals.ActivityUserSignedUp,
		OrganizationID: "",
		ProjectID:      uuid.Nil,
		ActorID:        email,
		ActorType:      urn.PrincipalTypeEmail,
		ActorEmail:     email,
		ActorName:      displayName,
		SubjectName:    displayName,
		ActingSurface:  "",
		AuditAction:    "",
		DashboardURL:   "",
		Extra:          extra,
	})
}
