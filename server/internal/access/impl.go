package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	srv "github.com/speakeasy-api/gram/server/gen/http/access/server"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	chrepo "github.com/speakeasy-api/gram/server/internal/authz/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/database"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

var errConnectedUserNotFound = errors.New("connected user not found")

// CanonicalFoldGate reports the organization id an identity-folded query
// should run under, or "" for no fold.
type CanonicalFoldGate interface {
	CanonicalOrgFor(ctx context.Context, orgID string) string
}

type Service struct {
	aiCatalog *aivendors.Store

	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool

	// chConn is the read-write ClickHouse connection. The shadow MCP inventory
	// catalog stays on it: renaming a server inserts a row that the next list
	// must already see.
	chConn driver.Conn

	// chReadConn is the read replica. It serves the AI detection and challenge
	// aggregates, which background workers write and this service only reads.
	chReadConn driver.Conn

	auth     *auth.Auth
	authz    *authz.Engine
	roleMgr  *RoleManager
	audit    *audit.Logger
	email    *email.Service
	orgHosts *orghost.Resolver
	foldGate CanonicalFoldGate
	// serverURL is the deployment's API base URL, which MCP endpoint
	// addresses are built on. Nil leaves official-server addresses on the
	// platform domain empty.
	serverURL *url.URL
	features  feature.Provider
}

// WithServerURL sets the base URL that platform MCP endpoint addresses are
// built on, so the Shadow MCP inventory can say where an official server is
// served.
func (s *Service) WithServerURL(serverURL *url.URL) *Service {
	s.serverURL = serverURL
	return s
}

// canonicalFoldOrg resolves the org id to fold under. A nil gate means no fold.
func (s *Service) canonicalFoldOrg(ctx context.Context, orgID string) string {
	if s.foldGate == nil {
		return ""
	}
	return s.foldGate.CanonicalOrgFor(ctx, orgID)
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(aiCatalog *aivendors.Store,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	chConn driver.Conn,
	chReadConn driver.Conn,
	sessions *sessions.Manager,
	roleMgr *RoleManager,
	authz *authz.Engine,
	auditLogger *audit.Logger,
	emailService *email.Service,
	orgHosts *orghost.Resolver,
	foldGate CanonicalFoldGate,
) *Service {
	logger = logger.With(attr.SlogComponent("access"))

	return &Service{
		aiCatalog:  aiCatalog,
		tracer:     tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/access"),
		logger:     logger,
		db:         db,
		chConn:     chConn,
		chReadConn: chReadConn,
		auth:       auth.New(logger, db, sessions, authz),
		authz:      authz,
		roleMgr:    roleMgr,
		audit:      auditLogger,
		email:      emailService,
		orgHosts:   orgHosts,
		foldGate:   foldGate,
		serverURL:  nil,
		features:   nil,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

// ListRoles reads local role records and enriches them with Speakeasy's local grant state.
func (s *Service) ListRoles(ctx context.Context, _ *gen.ListRolesPayload) (*gen.ListRolesResult, error) {
	// Impersonated orgs without a WorkOS link (e.g. the demo org) can't pass
	// roleOrgContext, but the listing itself is pure Postgres — serve it.
	if s.isImpersonatingUnlinkedOrg(ctx) {
		ac, err := s.authContext(ctx)
		if err != nil {
			return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
		}
		trace.SpanFromContext(ctx).SetAttributes(
			attr.OrganizationID(ac.ActiveOrganizationID),
			attr.UserID(ac.UserID),
		)
		return s.roleMgr.ListRoles(ctx, ac.ActiveOrganizationID)
	}

	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	checks := []authz.Check{authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()}
	if ac.ProjectID != nil {
		checks = append(checks, authz.Project(authz.ProjectIDOf(*ac.ProjectID)).Read())
	}
	if err := s.authz.Require(ctx, authz.Either(checks...)); err != nil {
		return nil, err
	}
	if ac.ProjectID != nil {
		if err := s.requireProjectInOrganization(ctx, ac.ActiveOrganizationID, *ac.ProjectID); err != nil {
			return nil, err
		}
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	return s.roleMgr.ListRoles(ctx, ac.ActiveOrganizationID)
}

// GetRole returns the role definition enriched with Speakeasy's local grant
// state so callers see the complete effective role configuration in one place.
func (s *Service) GetRole(ctx context.Context, payload *gen.GetRolePayload) (*gen.Role, error) {
	ac, _, err := s.roleOrgContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessRoleID(payload.ID),
	)

	return s.roleMgr.GetRoleByID(ctx, ac.ActiveOrganizationID, payload.ID)
}

func (s *Service) CreateRole(ctx context.Context, payload *gen.CreateRolePayload) (*gen.Role, error) {
	ac, workosOrgID, err := s.adminMutationOrgContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, ac.ActiveOrganizationID); err != nil {
		return nil, err
	}

	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	created, err := s.roleMgr.CreateRole(ctx, ac.ActiveOrganizationID, workosOrgID, accessAuditActor{
		Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		DisplayName: ac.Email,
	}, payload)
	if err != nil {
		return nil, err
	}

	return created.Role, nil
}

func (s *Service) UpdateRole(ctx context.Context, payload *gen.UpdateRolePayload) (*gen.Role, error) {
	ac, workosOrgID, err := s.adminMutationOrgContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, ac.ActiveOrganizationID); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessRoleID(payload.ID),
	)

	updated, err := s.roleMgr.UpdateRole(ctx, ac.ActiveOrganizationID, workosOrgID, accessAuditActor{
		Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		DisplayName: ac.Email,
	}, payload)
	if err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(attr.AccessRoleSlug(updated.Slug))

	return updated.After, nil
}

func (s *Service) DeleteRole(ctx context.Context, payload *gen.DeleteRolePayload) error {
	ac, workosOrgID, err := s.adminMutationOrgContext(ctx)
	if err != nil {
		return err
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, ac.ActiveOrganizationID); err != nil {
		return err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessRoleID(payload.ID),
	)

	deleted, err := s.roleMgr.DeleteRole(ctx, ac.ActiveOrganizationID, workosOrgID, payload.ID, accessAuditActor{
		Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		DisplayName: ac.Email,
	})
	if err != nil {
		return err
	}
	trace.SpanFromContext(ctx).SetAttributes(attr.AccessRoleSlug(deleted.Slug))

	return nil
}

// ListScopes exposes the stable scope catalog so clients can build role editing
// UX without hardcoding permission definitions. Clients should use visibility
// to decide whether a scope is shown directly or only used as storage metadata.
func (s *Service) ListScopes(ctx context.Context, _ *gen.ListScopesPayload) (*gen.ListScopesResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	return scopeCatalogueResult(), nil
}

// scopeCatalogueResult is the catalogue as access.listScopes serves it. It is
// the same for every caller, so the dashboard's tests read a fixture of it.
func scopeCatalogueResult() *gen.ListScopesResult {
	catalog := authz.ScopeCatalog()
	result := make([]*gen.ScopeDefinition, 0, len(catalog))
	for _, entry := range catalog {
		result = append(result, scopeDefinition(entry))
	}

	tasks := authz.Tasks()
	taskModels := make([]*gen.ScopeTask, 0, len(tasks))
	for _, task := range tasks {
		scopes := make([]string, 0, len(task.Scopes))
		for _, scope := range task.Scopes {
			scopes = append(scopes, string(scope))
		}
		taskModels = append(taskModels, &gen.ScopeTask{
			Slug:   task.Slug,
			Label:  task.Label,
			Scopes: scopes,
		})
	}

	return &gen.ListScopesResult{Scopes: result, Tasks: taskModels}
}

// ListAgentPolicyScopes lists the catalogue scopes an agent policy may hold.
// It needs a session and no organization grant: an owner configuring their
// own agent holds no RBAC grant, and the list is product configuration that
// names nothing about the organization. The dashboard's agent permission
// editor reads it instead of keeping a copy of the runtime-safe set.
func (s *Service) ListAgentPolicyScopes(ctx context.Context, _ *gen.ListAgentPolicyScopesPayload) (*gen.ListAgentPolicyScopesResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	catalog := authz.ScopeCatalog()
	result := make([]*gen.ScopeDefinition, 0, len(catalog))
	for _, entry := range catalog {
		definition := scopeDefinition(entry)
		// Only what a person could also tick in a role: the runtime registry
		// decides eligibility, exception scopes are not a choice, and shared
		// auth-client access is provisioned by the auth client editor rather
		// than chosen as a permission.
		if !definition.AgentEligible || definition.Visibility != authz.ScopeVisibilityUserVisible || entry.Category == authz.ScopeCategoryMCPAuthClient {
			continue
		}
		result = append(result, definition)
	}
	return &gen.ListAgentPolicyScopesResult{Scopes: result}, nil
}

func scopeDefinition(entry authz.ScopeEntry) *gen.ScopeDefinition {
	var exclusionScope *string
	if exclusion, ok := authz.ExclusionScopeFor(entry.Scope); ok {
		exclusionScopeValue := string(exclusion)
		exclusionScope = &exclusionScopeValue
	}
	visibility, ok := authz.ScopeVisibilityFor(entry.Scope)
	if !ok {
		visibility = authz.ScopeVisibilityInternal
	}

	// A role may hold scopes its agent members cannot. Agent policy is filtered
	// against the runtime registry every time it is loaded, so those scopes are
	// dropped rather than granted; reporting eligibility here lets the role
	// editor say so instead of leaving the difference invisible. Scopes kept
	// only for managed assistants are not eligible through a role.
	agentEligible := runtimepolicy.IsRuntimeScopeSafe(runtimepolicy.CurrentRuntimeScopeRegistryVersion, entry.Scope) && !runtimepolicy.IsManagedAssistantOnlyScope(entry.Scope)

	var sensitivity *string
	if entry.Sensitive() {
		reason := string(entry.Sensitivity)
		sensitivity = &reason
	}

	return &gen.ScopeDefinition{
		Slug:          string(entry.Scope),
		Label:         entry.Label,
		Description:   entry.Description,
		ResourceType:  entry.ResourceType,
		Category:      string(entry.Category),
		Visibility:    visibility,
		AgentEligible: agentEligible,
		// Mirrors createTemporaryGrant's own check, so the dashboard offers
		// temporary access only where the API accepts it.
		TemporaryGrantable: ValidateTemporaryGrantScope(entry.Scope) == nil,
		ExclusionScope:     exclusionScope,
		Sensitive:          entry.Sensitive(),
		Sensitivity:        sensitivity,
		SubScopes:          entry.SubScopes(),
	}
}

// ListMembers returns the active organization's members. Organization readers
// use it for access management; project readers use the same roster for the
// Employee Enrollment surface.
func (s *Service) ListMembers(ctx context.Context, _ *gen.ListMembersPayload) (*gen.ListMembersResult, error) {
	// Impersonated orgs without a WorkOS link (e.g. the demo org) can't pass
	// roleOrgContext, but the listing itself is pure Postgres — serve it.
	if s.isImpersonatingUnlinkedOrg(ctx) {
		ac, err := s.authContext(ctx)
		if err != nil {
			return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
		}
		trace.SpanFromContext(ctx).SetAttributes(
			attr.OrganizationID(ac.ActiveOrganizationID),
			attr.UserID(ac.UserID),
		)
		return s.roleMgr.ListMembers(ctx, ac.ActiveOrganizationID)
	}

	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	checks := []authz.Check{authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()}
	if ac.ProjectID != nil {
		checks = append(checks, authz.Project(authz.ProjectIDOf(*ac.ProjectID)).Read())
	}
	if err := s.authz.Require(ctx, authz.Either(checks...)); err != nil {
		return nil, err
	}
	if ac.ProjectID != nil {
		if err := s.requireProjectInOrganization(ctx, ac.ActiveOrganizationID, *ac.ProjectID); err != nil {
			return nil, err
		}
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	return s.roleMgr.ListMembers(ctx, ac.ActiveOrganizationID)
}

// ListGrants returns the effective grants for the current user by combining
// direct user grants with grants inherited from their currently assigned role.
func (s *Service) ListGrants(ctx context.Context, _ *gen.ListGrantsPayload) (*gen.ListUserGrantsResult, error) {
	// Sessions in the shared demo org have no membership rows and hold the
	// read-only authz.DemoScopeGrants set, whatever else is on the request.
	// This precedes scope overrides and the enforcement check, as the demo
	// branch in authz.Engine.PrepareContext does, so the dashboard is told
	// exactly the set the server enforces.
	if ac, ok := contextvalues.GetAuthContext(ctx); ok && ac != nil && ac.ActiveOrganizationID == constants.DemoOrganizationID {
		return &gen.ListUserGrantsResult{Grants: demoScopeGrants()}, nil
	}

	// Return override scopes when active so the frontend sees the same restricted
	// set as the enforcement layer.
	if overrides, ok := s.authz.GetScopeOverrides(ctx); ok {
		return &gen.ListUserGrantsResult{Grants: listRoleGrantsFromGrants(authz.GrantsFromOverrides(overrides))}, nil
	}

	enforce, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		return nil, err
	}
	if !enforce {
		return &gen.ListUserGrantsResult{Grants: userVisibleScopeGrants()}, nil
	}

	// Admins impersonating a customer org won't have an organization_users row
	// (the Info endpoint intentionally skips that upsert). Return full scopes so
	// the MembershipSyncGuard doesn't block the dashboard. This must run before
	// roleOrgContext: impersonated orgs are not necessarily WorkOS-linked (e.g.
	// a locally provisioned org), and its 400 would mask this carve-out.
	acPre, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	// A session can exist before organization selection during login. Unlike
	// sessionless or API-key requests, RBAC still applies and PrepareContext
	// installs zero grants. Mirror that effective set so dashboard gates remain
	// closed until registration or organization selection completes.
	if acPre.ActiveOrganizationID == "" {
		return &gen.ListUserGrantsResult{Grants: nil}, nil
	}
	if contextvalues.IsSupportSession(ctx) {
		trace.SpanFromContext(ctx).SetAttributes(
			attr.OrganizationID(acPre.ActiveOrganizationID),
			attr.UserID(acPre.UserID),
		)
		return &gen.ListUserGrantsResult{Grants: userVisibleScopeGrants()}, nil
	}

	ac, _, err := s.roleOrgContext(ctx)
	if err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
		attr.SlogAccessMemberID(ac.UserID),
	)
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessMemberID(ac.UserID),
	)

	principals, err := authz.ResolveUserPrincipals(ctx, s.db, ac.ActiveOrganizationID, ac.UserID)
	switch {
	case errors.Is(err, authz.ErrPrincipalInvalid):
		return nil, oops.E(oops.CodeUnauthorized, err, "invalid user principal").LogError(ctx, logger)
	case errors.Is(err, authz.ErrPrincipalNotFound):
		return nil, oops.E(oops.CodeNotFound, nil, "current user has not joined this organization").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "resolve user principals").LogError(ctx, logger)
	}

	grants, err := authz.LoadGrants(ctx, s.db, ac.ActiveOrganizationID, principals)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load effective user grants").LogError(ctx, logger)
	}

	return &gen.ListUserGrantsResult{Grants: listRoleGrantsFromGrants(grants)}, nil
}

// UpdateMemberRoles replaces all role assignments for a member. It is
// intentionally stricter than member listing: it only mutates access for users
// Speakeasy knows are connected to the local organization.
func (s *Service) UpdateMemberRoles(ctx context.Context, payload *gen.UpdateMemberRolesPayload) (*gen.AccessMember, error) {
	ac, _, err := s.adminMutationOrgContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, ac.ActiveOrganizationID); err != nil {
		return nil, err
	}
	if len(payload.RoleIds) == 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "at least one role is required").LogError(ctx, s.logger)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessMemberID(payload.UserID),
	)

	memberUpdate, err := s.roleMgr.UpdateMemberRoles(ctx, ac.ActiveOrganizationID, payload.UserID, payload.RoleIds, accessAuditActor{
		Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		DisplayName: ac.Email,
	})
	if err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)

	// The update's After is also the audit snapshot, which leaves out
	// directory-owned data, so the response gets the member's mapped roles on a
	// copy. The roles are already committed, so a failed read only leaves the
	// mapped roles out of the response.
	result := *memberUpdate.After
	principals, err := repo.New(s.db).ListUserRolePrincipals(ctx, repo.ListUserRolePrincipalsParams{
		OrganizationID: ac.ActiveOrganizationID,
		UserID:         result.ID,
	})
	if err != nil {
		s.logger.WarnContext(ctx, "load directory mapped roles for member role update response", attr.SlogError(err))
		return &result, nil
	}
	for _, principal := range principals {
		if !principal.FromDirectoryMapping {
			continue
		}
		// A role principal URN ends in the role ID: role:<kind>:<id>.
		roleID := principal.PrincipalUrn[strings.LastIndex(principal.PrincipalUrn, ":")+1:]
		result.DirectoryRoleIds = append(result.DirectoryRoleIds, roleID)
	}
	return &result, nil
}

func (s *Service) authContext(ctx context.Context) (*contextvalues.AuthContext, error) {
	ac, ok := contextvalues.GetAuthContext(ctx)
	if !ok || ac == nil {
		return nil, errors.New("missing auth context")
	}

	return ac, nil
}

// isImpersonatingUnlinkedOrg reports whether a platform admin is impersonating
// an organization that has no WorkOS link (e.g. a locally provisioned org).
// WorkOS-backed member/role listings cannot work for such orgs, so the list
// endpoints return empty results instead of a 400 the frontend treats as
// fatal (page error boundaries and request retry loops).
func (s *Service) isImpersonatingUnlinkedOrg(ctx context.Context) bool {
	ac, ok := contextvalues.GetAuthContext(ctx)
	if !ok || ac == nil {
		return false
	}
	// The shared demo org is always impersonated (no membership rows, no
	// WorkOS link) — by any user, not just platform admins.
	if ac.ActiveOrganizationID == constants.DemoOrganizationID {
		return true
	}
	if !contextvalues.IsSupportSession(ctx) {
		return false
	}

	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return false
	}

	return !org.WorkosID.Valid || org.WorkosID.String == ""
}

// adminMutationOrgContext is roleOrgContext for a handler that changes how the
// organization is administered. It refuses a legacy API key before checking the
// WorkOS link, so the key gets the same 403 whether or not the organization is
// linked. Sessions and principal API keys keep the existing order: the WorkOS
// link first, then the handler's RequireOrgAdminMutation.
func (s *Service) adminMutationOrgContext(ctx context.Context) (*contextvalues.AuthContext, string, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, "", oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	if err := s.authz.RefuseLegacyAPIKey(ctx, ac.ActiveOrganizationID); err != nil {
		return nil, "", err
	}

	return s.roleOrgContext(ctx)
}

func (s *Service) roleOrgContext(ctx context.Context) (*contextvalues.AuthContext, string, error) {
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

func isSystemRole(roleSlug string) bool {
	return roleSlug == authz.SystemRoleAdmin || roleSlug == authz.SystemRoleMember
}

func roleGrantPayloads(grants []*gen.RoleGrant) []*authz.RoleGrant {
	out := make([]*authz.RoleGrant, 0, len(grants))
	for _, grant := range grants {
		if grant == nil {
			continue
		}

		var selectors []authz.Selector
		if grant.Selectors != nil {
			selectors = make([]authz.Selector, 0, len(grant.Selectors))
		}
		for _, s := range grant.Selectors {
			if s == nil {
				continue
			}
			selectors = append(selectors, genSelectorToAuthz(s))
		}

		out = append(out, &authz.RoleGrant{
			Scope:     grant.Scope,
			Selectors: selectors,
		})
	}

	return out
}

func genSelectorToAuthz(s *gen.Selector) authz.Selector {
	sel := authz.Selector{
		"resource_kind": s.ResourceKind,
		"resource_id":   s.ResourceID,
	}
	if s.Disposition != nil {
		sel["disposition"] = *s.Disposition
	}
	if s.Tool != nil {
		sel["tool"] = *s.Tool
	}
	if s.ProjectID != nil {
		sel["project_id"] = *s.ProjectID
	}
	if s.ServerURL != nil {
		sel["server_url"] = *s.ServerURL
	}
	if s.ClientType != nil {
		sel[authz.SelectorKeyClientType] = *s.ClientType
	}
	if s.ConnectionOwner != nil {
		sel[authz.SelectorKeyConnectionOwner] = *s.ConnectionOwner
	}
	if s.UpstreamClient != nil {
		sel[authz.SelectorKeyUpstreamClient] = *s.UpstreamClient
	}
	return sel
}

func authzSelectorToGen(sel authz.Selector) *gen.Selector {
	s := &gen.Selector{
		ResourceKind:    sel["resource_kind"],
		ResourceID:      sel["resource_id"],
		Disposition:     nil,
		Tool:            nil,
		ProjectID:       nil,
		ServerURL:       nil,
		ClientType:      nil,
		ConnectionOwner: nil,
		UpstreamClient:  nil,
	}
	if v, ok := sel["disposition"]; ok {
		s.Disposition = &v
	}
	if v, ok := sel["tool"]; ok {
		s.Tool = &v
	}
	if v, ok := sel["project_id"]; ok {
		s.ProjectID = &v
	}
	if v, ok := sel["server_url"]; ok {
		s.ServerURL = &v
	}
	if v, ok := sel[authz.SelectorKeyClientType]; ok {
		s.ClientType = &v
	}
	if v, ok := sel[authz.SelectorKeyConnectionOwner]; ok {
		s.ConnectionOwner = &v
	}
	if v, ok := sel[authz.SelectorKeyUpstreamClient]; ok {
		s.UpstreamClient = &v
	}
	return s
}

func scopedGrantToGenRoleGrant(g *authz.ScopedGrant) *gen.RoleGrant {
	var selectors []*gen.Selector
	for _, sel := range g.Selectors {
		selectors = append(selectors, authzSelectorToGen(sel))
	}
	return &gen.RoleGrant{Scope: g.Scope, Selectors: selectors}
}

// demoScopeGrants reports authz.DemoScopeGrants in the shape
// userVisibleScopeGrants uses: every scope unrestricted, no selectors.
func demoScopeGrants() []*gen.ListRoleGrant {
	grants := authz.DemoScopeGrants()
	out := make([]*gen.ListRoleGrant, 0, len(grants))
	for _, grant := range grants {
		out = append(out, &gen.ListRoleGrant{Scope: string(grant.Scope), Selectors: nil, SubScopes: nil, DirectSelectors: nil})
	}
	return out
}

// userVisibleScopeGrants returns unrestricted grants for every first-class
// permission scope. Used when RBAC is not enforced or for admin impersonation.
func userVisibleScopeGrants() []*gen.ListRoleGrant {
	return []*gen.ListRoleGrant{
		{Scope: string(authz.ScopeOrgRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		// The dashboard learns that org:admin satisfies org:demo_admin_read
		// only from sub_scopes, so this grant carries them.
		{Scope: string(authz.ScopeOrgAdmin), Selectors: nil, SubScopes: authz.CalculateSubScopes(authz.ScopeOrgAdmin), DirectSelectors: nil},
		{Scope: string(authz.ScopeProjectRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeProjectWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeMCPRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeMCPWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeMCPConnect), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeEnvironmentRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeEnvironmentWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeSkillRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeSkillWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopePluginWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAssistantRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAssistantWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeRiskPolicyEvaluate), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeRiskPolicyBypass), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeRiskPolicyBlock), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeInferenceExecute), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeChatRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeChatWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeLogRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeMemoryRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeMemoryWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAgentRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAgentWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAgentAuthorize), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeAgentTransfer), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeWorkloadRead), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeWorkloadWrite), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeDeviceAgentSync), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeOrgHooksIngest), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeDeviceAgentAuthorize), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeChannelsConnect), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeChannelsAdmin), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
		{Scope: string(authz.ScopeChannelsReadAll), Selectors: nil, SubScopes: nil, DirectSelectors: nil},
	}
}

func listRoleGrantsFromGrants(grants []authz.Grant) []*gen.ListRoleGrant {
	scoped := authz.GrantsToScopedGrants(grants)
	direct := make(map[string][]*gen.Selector)
	for scope, selectors := range authz.DirectSelectorsByScope(grants) {
		for _, sel := range selectors {
			direct[string(scope)] = append(direct[string(scope)], authzSelectorToGen(sel))
		}
	}
	out := make([]*gen.ListRoleGrant, 0, len(scoped))
	for _, g := range scoped {
		var selectors []*gen.Selector
		for _, sel := range g.Selectors {
			selectors = append(selectors, authzSelectorToGen(sel))
		}
		out = append(out, &gen.ListRoleGrant{Scope: g.Scope, SubScopes: g.SubScopes, Selectors: selectors, DirectSelectors: direct[g.Scope]})
	}
	return out
}

func connectedUser(ctx context.Context, db database.DBTX, organizationID string, userID string) (usersrepo.User, error) {
	hasRelationship, err := orgrepo.New(db).HasOrganizationUserRelationship(ctx, orgrepo.HasOrganizationUserRelationshipParams{
		OrganizationID: organizationID,
		UserID:         conv.ToPGText(userID),
	})
	if err != nil {
		return usersrepo.User{}, fmt.Errorf("check organization user relationship: %w", err)
	}
	if !hasRelationship {
		return usersrepo.User{}, errConnectedUserNotFound
	}

	user, err := usersrepo.New(db).GetUser(ctx, userID)
	if err != nil {
		return usersrepo.User{}, fmt.Errorf("get user %q: %w", userID, err)
	}

	return user, nil
}

// IsSpeakeasyStaffEmail reports whether email belongs to a Speakeasy-owned
// domain (@speakeasy.com or @speakeasyapi.dev).
func IsSpeakeasyStaffEmail(email string) bool {
	return strings.HasSuffix(email, "@speakeasy.com") || strings.HasSuffix(email, "@speakeasyapi.dev")
}

// RequireStaffForUnproxiedMcp rejects the request unless authCtx's email is
// on the Speakeasy staff domain allowlist. Shared by every package that
// gates an unproxied-MCP-server action to Speakeasy staff (unproxiedmcp's
// own create/delete, mcpservers' attach-to-backend check) so the check lives
// in exactly one place. action is the verb used in the resulting error
// message, e.g. "added", "deleted", "attached".
func RequireStaffForUnproxiedMcp(ctx context.Context, authCtx *contextvalues.AuthContext, action string, logger *slog.Logger) error {
	email := ""
	if authCtx.Email != nil {
		email = *authCtx.Email
	}
	if IsSpeakeasyStaffEmail(email) {
		return nil
	}

	return oops.E(oops.CodeForbidden, nil, "unproxied MCP servers can only be %s by Speakeasy staff", action).LogWarn(ctx, logger)
}

type challengeUserInfo struct {
	email    string
	photoURL *string
}

// activeOrgMemberUserIDs returns the Speakeasy user IDs of active members of the
// organization. The challenge UI uses it to suppress challenges raised by users
// outside the organization — e.g. Speakeasy staff impersonating a customer org,
// whose entries otherwise clutter the list while they switch accounts. Always
// returns a non-nil slice so callers unconditionally apply the suppression.
func (s *Service) activeOrgMemberUserIDs(ctx context.Context, orgID string) ([]string, error) {
	ids, err := orgrepo.New(s.db).ListActiveOrganizationUserIDs(ctx, orgID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list active org member ids").LogError(ctx, s.logger)
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, nil
}

func (s *Service) fetchChallengeUserInfo(ctx context.Context, userIDs []string) map[string]challengeUserInfo {
	userMap := make(map[string]challengeUserInfo, len(userIDs))
	if len(userIDs) == 0 {
		return userMap
	}

	users, err := usersrepo.New(s.db).GetUsersByIDs(ctx, userIDs)
	if err != nil {
		s.logger.WarnContext(ctx, "failed to batch-fetch users for challenge enrichment", attr.SlogError(err))
		return userMap
	}

	for _, u := range users {
		var photoURL *string
		if u.PhotoUrl.Valid {
			photoURL = &u.PhotoUrl.String
		}
		userMap[u.ID] = challengeUserInfo{
			email:    u.Email,
			photoURL: photoURL,
		}
	}
	return userMap
}

// challengeProjectFilter returns the project that challenge results are
// limited to. A project-bound credential is limited to its own project, and a
// request from one that names another project is refused.
func challengeProjectFilter(ctx context.Context, requested *string) (*string, error) {
	boundProjectID, bound := contextvalues.CredentialProject(ctx)
	if !bound {
		return requested, nil
	}
	if requested != nil {
		requestedID, err := uuid.Parse(*requested)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project id")
		}
		if requestedID != boundProjectID {
			return nil, oops.C(oops.CodeForbidden)
		}
	}
	return new(boundProjectID.String()), nil
}

func (s *Service) ListChallenges(ctx context.Context, payload *gen.ListChallengesPayload) (*gen.ListChallengesResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(authCtx.ActiveOrganizationID),
		attr.UserID(authCtx.UserID),
	)

	projectFilter, err := challengeProjectFilter(ctx, payload.ProjectID)
	if err != nil {
		return nil, err
	}

	chQueries := chrepo.New(s.chReadConn)

	// Fast path: fetch specific challenges by ID (used for bucket expansion).
	if len(payload.Ids) > 0 {
		challenges, err := chQueries.ListChallengesByIDs(ctx, authCtx.ActiveOrganizationID, payload.Ids)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list challenges by ids from clickhouse").LogError(ctx, s.logger)
		}
		if boundProjectID, bound := contextvalues.CredentialProject(ctx); bound {
			challenges = slices.DeleteFunc(challenges, func(c chrepo.ChallengeSummary) bool {
				return c.ProjectID != boundProjectID.String()
			})
		}
		return s.buildChallengeResult(ctx, authCtx, challenges, len(challenges))
	}

	// When resolved filter is active, skip CH-side pagination – fetch all matching rows,
	// apply the resolved filter in Go, then slice for the requested page.
	skipPagination := payload.Resolved != nil

	// Suppress challenges from users outside the org so counts and pagination
	// stay correct (filtering happens in ClickHouse, before grouping/paging).
	memberIDs, err := s.activeOrgMemberUserIDs(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}

	// The window is a filter, not a required frame: a caller that sends neither
	// bound still gets the whole history, which is what every existing caller
	// of this endpoint expects.
	from, to, err := conv.ParseOptionalTimeWindow(payload.From, payload.To)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogError(ctx, s.logger)
	}

	principalURNs, err := s.challengePrincipalURNs(ctx, authCtx.ActiveOrganizationID, payload.PrincipalUrn, true)
	if err != nil {
		return nil, err
	}

	filters := chrepo.ChallengeListFilters{
		ChallengeFilters: chrepo.ChallengeFilters{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      projectFilter,
			Outcome:        payload.Outcome,
			PrincipalURN:   payload.PrincipalUrn,
			PrincipalURNs:  principalURNs,
			Scope:          payload.Scope,
			ExcludeScopes:  payload.ExcludeScopes,
			MemberUserIDs:  memberIDs,
		},
		From:           from,
		To:             to,
		Limit:          uint64(payload.Limit),  //nolint:gosec // Goa validates 1..200
		Offset:         uint64(payload.Offset), //nolint:gosec // Goa validates >= 0
		SkipPagination: skipPagination,
	}

	var total uint64
	if !skipPagination {
		count, err := chQueries.CountChallenges(ctx, filters)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "count challenges from clickhouse").LogError(ctx, s.logger)
		}
		if count == 0 {
			return &gen.ListChallengesResult{Challenges: []*gen.AuthzChallenge{}, Total: 0}, nil
		}
		total = count
	}

	challenges, err := chQueries.ListChallenges(ctx, filters)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenges from clickhouse").LogError(ctx, s.logger)
	}

	if len(challenges) == 0 {
		return &gen.ListChallengesResult{Challenges: []*gen.AuthzChallenge{}, Total: int(total)}, nil
	}

	// Apply resolved filter post-join if requested, then paginate in Go
	// (CH-side pagination was skipped so total and page slice are correct).
	if payload.Resolved != nil {
		resolutions, err := s.lookupResolutions(ctx, authCtx.ActiveOrganizationID, challenges)
		if err != nil {
			return nil, err
		}
		wantResolved := *payload.Resolved
		filtered := challenges[:0]
		for _, c := range challenges {
			_, hasResolution := resolutions[c.ID]
			if hasResolution == wantResolved {
				filtered = append(filtered, c)
			}
		}
		challenges = filtered
		total = uint64(len(challenges))
		offset := uint64(payload.Offset) //nolint:gosec // Goa validates >= 0
		limit := uint64(payload.Limit)   //nolint:gosec // Goa validates 1..200
		if offset >= total {
			challenges = nil
		} else {
			end := min(offset+limit, total)
			challenges = challenges[offset:end]
		}
	}

	return s.buildChallengeResult(ctx, authCtx, challenges, int(total))
}

// lookupResolutions batch-fetches resolution state from PG for a set of CH challenges.
func (s *Service) lookupResolutions(ctx context.Context, orgID string, challenges []chrepo.ChallengeSummary) (map[string]repo.AuthzChallengeResolution, error) {
	ids := make([]string, len(challenges))
	for i, c := range challenges {
		ids[i] = c.ID
	}
	resolutions, err := repo.New(s.db).ListChallengeResolutions(ctx, repo.ListChallengeResolutionsParams{
		OrganizationID: orgID,
		ChallengeIds:   ids,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenge resolutions").LogError(ctx, s.logger)
	}
	m := make(map[string]repo.AuthzChallengeResolution, len(resolutions))
	for _, r := range resolutions {
		m[r.ChallengeID] = r
	}
	return m, nil
}

// lookupResolutionTemporaryGrants batch-fetches the temporary grants that
// resolved challenges point at, keyed by grant ID. A grant missing from the
// result was revoked.
func (s *Service) lookupResolutionTemporaryGrants(ctx context.Context, orgID string, resolutions []repo.AuthzChallengeResolution) (map[uuid.UUID]repo.ListChallengeResolutionTemporaryGrantsRow, error) {
	ids := make([]uuid.UUID, 0, len(resolutions))
	for _, r := range resolutions {
		if r.TemporaryGrantID.Valid {
			ids = append(ids, r.TemporaryGrantID.UUID)
		}
	}
	if len(ids) == 0 {
		return map[uuid.UUID]repo.ListChallengeResolutionTemporaryGrantsRow{}, nil
	}
	rows, err := repo.New(s.db).ListChallengeResolutionTemporaryGrants(ctx, repo.ListChallengeResolutionTemporaryGrantsParams{
		OrganizationID: orgID,
		Ids:            ids,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenge resolution temporary grants").LogError(ctx, s.logger)
	}
	m := make(map[uuid.UUID]repo.ListChallengeResolutionTemporaryGrantsRow, len(rows))
	for _, row := range rows {
		m[row.ID] = row
	}
	return m, nil
}

// resolutionTemporaryGrantView describes the temporary grant a resolution
// points at: active until its deadline by the database clock, then expired,
// or revoked once the row is gone. A grant restarted after the resolution was
// written is a later grant on the same row, so the resolution's own grant is
// reported as expired, without the later grant's deadline.
func resolutionTemporaryGrantView(r repo.AuthzChallengeResolution, grants map[uuid.UUID]repo.ListChallengeResolutionTemporaryGrantsRow) *gen.ChallengeTemporaryGrant {
	if !r.TemporaryGrantID.Valid {
		return nil
	}
	id := r.TemporaryGrantID.UUID
	grant, ok := grants[id]
	if !ok {
		return &gen.ChallengeTemporaryGrant{ID: id.String(), Status: temporaryGrantStatusRevoked, ExpiresAt: nil}
	}
	if grant.CreatedAt.Time.After(r.CreatedAt.Time) {
		return &gen.ChallengeTemporaryGrant{ID: id.String(), Status: temporaryGrantStatusExpired, ExpiresAt: nil}
	}
	status := temporaryGrantStatusExpired
	if grant.Active {
		status = temporaryGrantStatusActive
	}
	expiresAt := grant.ExpiresAt.Time.UTC().Format(time.RFC3339)
	return &gen.ChallengeTemporaryGrant{ID: id.String(), Status: status, ExpiresAt: &expiresAt}
}

// buildChallengeResult enriches CH challenge summaries with PG resolution + user data and builds the API response.
func (s *Service) buildChallengeResult(ctx context.Context, authCtx *contextvalues.AuthContext, challenges []chrepo.ChallengeSummary, total int) (*gen.ListChallengesResult, error) {
	if len(challenges) == 0 {
		return &gen.ListChallengesResult{Challenges: []*gen.AuthzChallenge{}, Total: total}, nil
	}

	resolutionMap, err := s.lookupResolutions(ctx, authCtx.ActiveOrganizationID, challenges)
	if err != nil {
		return nil, err
	}
	resolved := make([]repo.AuthzChallengeResolution, 0, len(resolutionMap))
	for _, r := range resolutionMap {
		resolved = append(resolved, r)
	}
	resolutionGrants, err := s.lookupResolutionTemporaryGrants(ctx, authCtx.ActiveOrganizationID, resolved)
	if err != nil {
		return nil, err
	}

	// Batch-lookup user photos from PG.
	userIDs := make([]string, 0, len(challenges))
	seen := make(map[string]bool)
	for _, c := range challenges {
		if c.UserID != nil && *c.UserID != "" && !seen[*c.UserID] {
			userIDs = append(userIDs, *c.UserID)
			seen[*c.UserID] = true
		}
	}
	userMap := s.fetchChallengeUserInfo(ctx, userIDs)

	principalURNs := make([]string, 0, len(challenges))
	for _, c := range challenges {
		principalURNs = append(principalURNs, c.PrincipalURN)
	}
	workloadAgents := s.challengeRowAgents(ctx, authCtx.ActiveOrganizationID, principalURNs)

	// Build response.
	result := make([]*gen.AuthzChallenge, 0, len(challenges))
	for _, c := range challenges {
		roleSlugs := c.RoleSlugs
		if roleSlugs == nil {
			roleSlugs = []string{}
		}

		var (
			pProjectID      *string
			pResourceKind   *string
			pResourceID     *string
			selector        map[string]string
			pUserEmail      *string
			pPhotoURL       *string
			pResolvedAt     *string
			pResolutionType *string
			pResolvedBy     *string
			pResolutionSlug *string
			pResolutionTG   *gen.ChallengeTemporaryGrant
		)

		if c.ProjectID != "" {
			pProjectID = &c.ProjectID
		}
		if c.ResourceKind != "" {
			pResourceKind = &c.ResourceKind
		}
		if c.ResourceID != "" {
			pResourceID = &c.ResourceID
		}
		if c.Selector != "" {
			parsed, err := authz.SelectorFromRow([]byte(c.Selector))
			if err == nil {
				selector = map[string]string(parsed)
			}
		}

		// Enrich with user data.
		if c.UserID != nil {
			if info, ok := userMap[*c.UserID]; ok {
				pUserEmail = &info.email
				pPhotoURL = info.photoURL
			}
		}
		// Fall back to CH email if PG lookup didn't have it.
		if pUserEmail == nil && c.UserEmail != nil && *c.UserEmail != "" {
			pUserEmail = c.UserEmail
		}

		// Enrich with resolution data.
		if r, ok := resolutionMap[c.ID]; ok {
			resolvedAt := r.CreatedAt.Time.Format(time.RFC3339)
			pResolvedAt = &resolvedAt
			pResolutionType = &r.ResolutionType
			pResolvedBy = &r.ResolvedBy
			if r.RoleSlug.Valid {
				pResolutionSlug = &r.RoleSlug.String
			}
			pResolutionTG = resolutionTemporaryGrantView(r, resolutionGrants)
		}

		result = append(result, &gen.AuthzChallenge{
			ID:                       c.ID,
			Timestamp:                c.Timestamp,
			OrganizationID:           c.OrganizationID,
			ProjectID:                pProjectID,
			PrincipalUrn:             c.PrincipalURN,
			PrincipalType:            c.PrincipalType,
			AgentID:                  challengeAgentID(c.PrincipalType, c.PrincipalURN, workloadAgents),
			UserEmail:                pUserEmail,
			PhotoURL:                 pPhotoURL,
			Operation:                c.Operation,
			Outcome:                  c.Outcome,
			Reason:                   c.Reason,
			Scope:                    c.Scope,
			ResourceKind:             pResourceKind,
			ResourceID:               pResourceID,
			Selector:                 selector,
			RoleSlugs:                roleSlugs,
			EvaluatedGrantCount:      int(c.EvaluatedGrantCount),
			MatchedGrantCount:        int(c.MatchedGrantCount), //nolint:gosec // small number
			ResolvedAt:               pResolvedAt,
			ResolutionType:           pResolutionType,
			ResolvedBy:               pResolvedBy,
			ResolutionRoleSlug:       pResolutionSlug,
			ResolutionTemporaryGrant: pResolutionTG,
		})
	}

	return &gen.ListChallengesResult{
		Challenges: result,
		Total:      total,
	}, nil
}

func (s *Service) ListChallengeBuckets(ctx context.Context, payload *gen.ListChallengeBucketsPayload) (*gen.ListChallengeBucketsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(authCtx.ActiveOrganizationID),
		attr.UserID(authCtx.UserID),
	)

	projectFilter, err := challengeProjectFilter(ctx, payload.ProjectID)
	if err != nil {
		return nil, err
	}

	pgQueries := repo.New(s.db)
	var resolvedChallengeIDs []string
	if payload.Resolved != nil {
		ids, err := pgQueries.ListRetainedResolvedChallengeIDs(ctx, authCtx.ActiveOrganizationID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list resolved challenge ids").LogError(ctx, s.logger)
		}
		if *payload.Resolved && len(ids) == 0 {
			return &gen.ListChallengeBucketsResult{Buckets: []*gen.ChallengeBucket{}, Total: 0}, nil
		}
		resolvedChallengeIDs = ids
	}

	// Suppress challenges from users outside the org (see activeOrgMemberUserIDs).
	memberIDs, err := s.activeOrgMemberUserIDs(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}

	principalURNs, err := s.challengePrincipalURNs(ctx, authCtx.ActiveOrganizationID, payload.PrincipalUrn, false)
	if err != nil {
		return nil, err
	}

	filters := chrepo.ChallengeBucketFilters{
		ChallengeFilters: chrepo.ChallengeFilters{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      projectFilter,
			Outcome:        payload.Outcome,
			PrincipalURN:   payload.PrincipalUrn,
			PrincipalURNs:  principalURNs,
			Scope:          payload.Scope,
			ExcludeScopes:  nil,
			MemberUserIDs:  memberIDs,
		},
		Resolved:             payload.Resolved,
		ResolvedChallengeIDs: resolvedChallengeIDs,
		Limit:                uint64(payload.Limit),  //nolint:gosec // Goa validates 1..200
		Offset:               uint64(payload.Offset), //nolint:gosec // Goa validates >= 0
	}

	chQueries := chrepo.New(s.chReadConn)

	buckets, total, err := chQueries.ListChallengeBuckets(ctx, filters)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenge buckets from clickhouse").LogError(ctx, s.logger)
	}

	if len(buckets) == 0 {
		return &gen.ListChallengeBucketsResult{
			Buckets: []*gen.ChallengeBucket{},
			Total:   int(total), //nolint:gosec // Goa models totals as int; retained challenge rows cannot approach MaxInt.
		}, nil
	}

	// Batch-lookup resolutions from PG using all challenge IDs across buckets.
	allChallengeIDs := make([]string, 0, len(buckets))
	for _, b := range buckets {
		allChallengeIDs = append(allChallengeIDs, b.ChallengeIDs...)
	}

	resolutions, err := pgQueries.ListChallengeResolutions(ctx, repo.ListChallengeResolutionsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ChallengeIds:   allChallengeIDs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenge resolutions").LogError(ctx, s.logger)
	}
	resolutionMap := make(map[string]repo.AuthzChallengeResolution, len(resolutions))
	for _, r := range resolutions {
		resolutionMap[r.ChallengeID] = r
	}
	resolutionGrants, err := s.lookupResolutionTemporaryGrants(ctx, authCtx.ActiveOrganizationID, resolutions)
	if err != nil {
		return nil, err
	}

	// Batch-lookup user photos from PG.
	userIDs := make([]string, 0, len(buckets))
	seen := make(map[string]bool)
	for _, b := range buckets {
		if b.UserID != nil && *b.UserID != "" && !seen[*b.UserID] {
			userIDs = append(userIDs, *b.UserID)
			seen[*b.UserID] = true
		}
	}
	userMap := s.fetchChallengeUserInfo(ctx, userIDs)

	principalURNs = make([]string, 0, len(buckets))
	for _, b := range buckets {
		principalURNs = append(principalURNs, b.PrincipalURN)
	}
	workloadAgents := s.challengeRowAgents(ctx, authCtx.ActiveOrganizationID, principalURNs)

	// Build response.
	result := make([]*gen.ChallengeBucket, 0, len(buckets))
	for _, b := range buckets {
		roleSlugs := b.RoleSlugs
		if roleSlugs == nil {
			roleSlugs = []string{}
		}
		challengeIDs := b.ChallengeIDs
		if challengeIDs == nil {
			challengeIDs = []string{}
		}

		var (
			pProjectID      *string
			pResourceKind   *string
			pResourceID     *string
			pUserEmail      *string
			pPhotoURL       *string
			pResolvedAt     *string
			pResolutionType *string
			pResolvedBy     *string
			pResolutionSlug *string
			pResolutionTG   *gen.ChallengeTemporaryGrant
		)

		if b.ProjectID != "" {
			pProjectID = &b.ProjectID
		}
		if b.ResourceKind != "" {
			pResourceKind = &b.ResourceKind
		}
		if b.ResourceID != "" {
			pResourceID = &b.ResourceID
		}

		// Enrich with user data.
		if b.UserID != nil {
			if info, ok := userMap[*b.UserID]; ok {
				pUserEmail = &info.email
				pPhotoURL = info.photoURL
			}
		}
		if pUserEmail == nil && b.UserEmail != nil && *b.UserEmail != "" {
			pUserEmail = b.UserEmail
		}

		// Enrich with resolution data (use the representative challenge's ID).
		if r, ok := resolutionMap[b.ID]; ok {
			resolvedAt := r.CreatedAt.Time.Format(time.RFC3339)
			pResolvedAt = &resolvedAt
			pResolutionType = &r.ResolutionType
			pResolvedBy = &r.ResolvedBy
			if r.RoleSlug.Valid {
				pResolutionSlug = &r.RoleSlug.String
			}
			pResolutionTG = resolutionTemporaryGrantView(r, resolutionGrants)
		}

		result = append(result, &gen.ChallengeBucket{
			ID:                       b.ID,
			LastSeen:                 b.LastSeen,
			FirstSeen:                b.FirstSeen,
			OrganizationID:           b.OrganizationID,
			ProjectID:                pProjectID,
			PrincipalUrn:             b.PrincipalURN,
			PrincipalType:            b.PrincipalType,
			AgentID:                  challengeAgentID(b.PrincipalType, b.PrincipalURN, workloadAgents),
			UserEmail:                pUserEmail,
			PhotoURL:                 pPhotoURL,
			Operation:                b.Operation,
			Outcome:                  b.Outcome,
			Reason:                   b.Reason,
			Scope:                    b.Scope,
			ResourceKind:             pResourceKind,
			ResourceID:               pResourceID,
			RoleSlugs:                roleSlugs,
			EvaluatedGrantCount:      int(b.EvaluatedGrantCount),
			MatchedGrantCount:        int(b.MatchedGrantCount), //nolint:gosec // small number
			ChallengeCount:           int(b.ChallengeCount),    //nolint:gosec // small number
			ChallengeIds:             challengeIDs,
			ResolvedAt:               pResolvedAt,
			ResolutionType:           pResolutionType,
			ResolvedBy:               pResolvedBy,
			ResolutionRoleSlug:       pResolutionSlug,
			ResolutionTemporaryGrant: pResolutionTG,
		})
	}

	return &gen.ListChallengeBucketsResult{
		Buckets: result,
		Total:   int(total), //nolint:gosec // Goa models totals as int; retained challenge rows cannot approach MaxInt.
	}, nil
}

func (s *Service) ResolveChallenge(ctx context.Context, payload *gen.ResolveChallengePayload) (*gen.ResolveChallengesResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(authCtx.ActiveOrganizationID),
		attr.UserID(authCtx.UserID),
	)

	challengeIDs, err := uniqueChallengeIDs(payload.ChallengeIds)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "challenge_ids must contain distinct, non-empty IDs").LogError(ctx, s.logger)
	}
	if payload.ResolutionType == "role_assigned" && (payload.RoleSlug == nil || *payload.RoleSlug == "") {
		return nil, oops.E(oops.CodeBadRequest, nil, "role_slug is required when resolution_type is role_assigned").LogError(ctx, s.logger)
	}
	if payload.ResolutionType == "role_assigned" && (payload.RoleAssignmentConfirmed == nil || !*payload.RoleAssignmentConfirmed) {
		return nil, oops.E(oops.CodeBadRequest, nil, "role_assignment_confirmed must be true because assigning a role grants all of its permissions").LogError(ctx, s.logger)
	}
	if payload.ResolutionType == "dismissed" && payload.RoleSlug != nil && *payload.RoleSlug != "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "role_slug must be empty when resolution_type is dismissed").LogError(ctx, s.logger)
	}

	resourceKind := ""
	if payload.ResourceKind != nil {
		resourceKind = *payload.ResourceKind
	}
	resourceID := ""
	if payload.ResourceID != nil {
		resourceID = *payload.ResourceID
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	if err := queries.LockChallengeResolutions(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock challenge resolutions").LogError(ctx, s.logger)
	}

	existing, err := queries.ListChallengeResolutions(ctx, repo.ListChallengeResolutionsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ChallengeIds:   challengeIDs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list challenge resolutions").LogError(ctx, s.logger)
	}
	resolved := make(map[string]struct{}, len(existing))
	for _, row := range existing {
		resolved[row.ChallengeID] = struct{}{}
	}
	unresolved := make([]string, 0, len(challengeIDs)-len(resolved))
	for _, challengeID := range challengeIDs {
		if _, ok := resolved[challengeID]; !ok {
			unresolved = append(unresolved, challengeID)
		}
	}
	if len(unresolved) == 0 {
		if err := dbtx.Commit(ctx); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "commit challenge resolution replay").LogError(ctx, s.logger)
		}
		return &gen.ResolveChallengesResult{Resolutions: nil}, nil
	}
	if len(unresolved) != len(challengeIDs) {
		return nil, oops.E(oops.CodeConflict, nil, "some challenges were already resolved; refresh and try again").LogError(ctx, s.logger)
	}

	var (
		roleSlug       *string
		reconciliation MemberRoleReconciliation
	)
	if payload.ResolutionType == "role_assigned" {
		assignedSlug, pending, err := s.assignChallengeRole(ctx, dbtx, authCtx, payload, unresolved, resourceKind, resourceID)
		if err != nil {
			return nil, err
		}
		roleSlug = &assignedSlug
		reconciliation = pending
	}

	resolvedBy := urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID).String()
	rows, err := queries.InsertChallengeResolutions(ctx, repo.InsertChallengeResolutionsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ChallengeIds:   unresolved,
		PrincipalUrn:   payload.PrincipalUrn,
		Scope:          payload.Scope,
		ResourceKind:   resourceKind,
		ResourceID:     resourceID,
		ResolutionType: payload.ResolutionType,
		RoleSlug:       conv.PtrToPGText(roleSlug),
		// Only createTemporaryGrant resolves a challenge with a grant.
		TemporaryGrantID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ResolvedBy:       resolvedBy,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "insert challenge resolutions").LogError(ctx, s.logger)
	}
	if len(rows) != len(unresolved) {
		return nil, oops.E(oops.CodeConflict, nil, "one or more challenges were resolved concurrently").LogError(ctx, s.logger)
	}

	resolutions := make([]*gen.ChallengeResolution, 0, len(rows))
	for _, row := range rows {
		resolutions = append(resolutions, &gen.ChallengeResolution{
			ID:             row.ID.String(),
			OrganizationID: row.OrganizationID,
			ChallengeID:    row.ChallengeID,
			PrincipalUrn:   row.PrincipalUrn,
			Scope:          row.Scope,
			ResourceKind:   conv.PtrEmpty(row.ResourceKind),
			ResourceID:     conv.PtrEmpty(row.ResourceID),
			ResolutionType: row.ResolutionType,
			RoleSlug:       conv.FromPGText[string](row.RoleSlug),
			ResolvedBy:     row.ResolvedBy,
			CreatedAt:      row.CreatedAt.Time.Format(time.RFC3339),
		})

		if err := s.audit.LogAccessChallengeResolve(ctx, dbtx, audit.LogAccessChallengeResolveEvent{
			OrganizationID:   authCtx.ActiveOrganizationID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName: authCtx.Email,
			ChallengeID:      row.ChallengeID,
			PrincipalURN:     row.PrincipalUrn,
			Scope:            row.Scope,
			ResolutionType:   row.ResolutionType,
			RoleSlug:         roleSlug,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log access challenge resolve").LogError(ctx, s.logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}
	if payload.ResolutionType == "role_assigned" {
		s.roleMgr.ReconcileMemberRoles(ctx, reconciliation)
	}

	return &gen.ResolveChallengesResult{Resolutions: resolutions}, nil
}

func uniqueChallengeIDs(input []string) ([]string, error) {
	if len(input) == 0 {
		return nil, errors.New("empty challenge IDs")
	}
	result := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, challengeID := range input {
		challengeID = strings.TrimSpace(challengeID)
		if challengeID == "" {
			return nil, errors.New("empty challenge ID")
		}
		if _, ok := seen[challengeID]; ok {
			return nil, errors.New("duplicate challenge ID")
		}
		seen[challengeID] = struct{}{}
		result = append(result, challengeID)
	}
	return result, nil
}

func (s *Service) assignChallengeRole(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, payload *gen.ResolveChallengePayload, challengeIDs []string, resourceKind, resourceID string) (string, MemberRoleReconciliation, error) {
	principal, err := urn.ParsePrincipal(payload.PrincipalUrn)
	if err != nil || principal.Type != urn.PrincipalTypeUser || principal.ID == urn.AllUsersPrincipalID {
		return "", MemberRoleReconciliation{}, oops.E(oops.CodeBadRequest, err, "role assignment requires one organization user").LogError(ctx, s.logger)
	}
	// ClickHouse is the durable source of the captured denial facts. The
	// organization-qualified read below validates caller-supplied IDs and the
	// complete selector before any PostgreSQL role mutation is attempted. A row
	// that has not reached ClickHouse yet remains unresolved and can be retried.
	challenges, err := chrepo.New(s.chReadConn).ListChallengesByIDs(ctx, authCtx.ActiveOrganizationID, challengeIDs)
	if err != nil {
		return "", MemberRoleReconciliation{}, oops.E(oops.CodeUnavailable, err, "denied challenges could not be verified yet").LogError(ctx, s.logger)
	}
	if err := validateChallengeAssignmentInput(challenges, challengeIDs, payload, resourceKind, resourceID); err != nil {
		return "", MemberRoleReconciliation{}, oops.E(oops.CodeConflict, err, "challenge details changed; refresh and try again").LogError(ctx, s.logger)
	}

	role, err := s.roleMgr.getLocalRoleBySlugTx(ctx, tx, authCtx.ActiveOrganizationID, *payload.RoleSlug)
	if err != nil {
		return "", MemberRoleReconciliation{}, err
	}

	_, reconciliation, err := s.roleMgr.AddMemberRoleTx(ctx, tx, authCtx.ActiveOrganizationID, principal.ID, role.ID, RoleAuditActor{
		Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		DisplayName: authCtx.Email,
	}, func(state MemberRoleState) error {
		if state.RoleSlug != *payload.RoleSlug {
			return oops.E(oops.CodeConflict, nil, "selected role changed; refresh and try again").LogError(ctx, s.logger)
		}
		rolePrincipal, parseErr := urn.ParsePrincipal(state.RolePrincipalURN)
		if parseErr != nil {
			return oops.E(oops.CodeUnexpected, parseErr, "parse challenge role principal").LogError(ctx, s.logger)
		}
		roleGrants, loadErr := authz.LoadGrants(ctx, tx, authCtx.ActiveOrganizationID, []urn.Principal{rolePrincipal})
		if loadErr != nil {
			return oops.E(oops.CodeUnexpected, loadErr, "load selected role grants").LogError(ctx, s.logger)
		}
		principals, resolveErr := authz.ResolveUserPrincipals(ctx, tx, authCtx.ActiveOrganizationID, principal.ID)
		if resolveErr != nil {
			return oops.E(oops.CodeUnexpected, resolveErr, "resolve challenged user principals").LogError(ctx, s.logger)
		}
		principals = append(principals, rolePrincipal)
		resultingGrants, loadErr := authz.LoadGrants(ctx, tx, authCtx.ActiveOrganizationID, principals)
		if loadErr != nil {
			return oops.E(oops.CodeUnexpected, loadErr, "load resulting member grants").LogError(ctx, s.logger)
		}
		for _, challenge := range challenges {
			if challenge.Selector == "" {
				return oops.E(oops.CodeConflict, nil, "this older challenge cannot grant access; dismiss it and retry the denied action").LogError(ctx, s.logger)
			}
			selector, selectorErr := challengeSelector(challenge)
			if selectorErr != nil {
				return oops.E(oops.CodeConflict, selectorErr, "challenge selector is no longer valid").LogError(ctx, s.logger)
			}
			dimensions := make(map[string]string, len(selector)-2)
			for key, value := range selector {
				if key != authz.SelectorKeyResourceKind && key != authz.SelectorKeyResourceID {
					dimensions[key] = value
				}
			}
			check := authz.RecordedCheck(authz.Scope(challenge.Scope), challenge.ResourceKind, challenge.ResourceID, dimensions)
			roleAllows, authorizeErr := authz.GrantsAuthorize(roleGrants, check)
			if authorizeErr != nil {
				return oops.E(oops.CodeBadRequest, authorizeErr, "challenge cannot be granted through this role").LogError(ctx, s.logger)
			}
			if !roleAllows {
				return oops.E(oops.CodeBadRequest, nil, "selected role does not grant the challenged access").LogError(ctx, s.logger)
			}
			resultAllows, authorizeErr := authz.GrantsAuthorize(resultingGrants, check)
			if authorizeErr != nil {
				return oops.E(oops.CodeBadRequest, authorizeErr, "resulting access cannot be evaluated").LogError(ctx, s.logger)
			}
			if !resultAllows {
				return oops.E(oops.CodeBadRequest, nil, "an existing exclusion still blocks this access").LogError(ctx, s.logger)
			}
		}
		return nil
	})
	if err != nil {
		return "", MemberRoleReconciliation{}, err
	}
	return role.Slug, reconciliation, nil
}

func challengeSelector(challenge chrepo.ChallengeSummary) (authz.Selector, error) {
	selector, err := authz.SelectorFromRow([]byte(challenge.Selector))
	if err != nil {
		return nil, fmt.Errorf("parse challenge selector: %w", err)
	}
	selectorKind, hasKind := selector[authz.SelectorKeyResourceKind]
	selectorID, hasID := selector[authz.SelectorKeyResourceID]
	if len(selector) < 2 || !hasKind || !hasID || selectorKind == "" || selectorID == "" {
		return nil, errors.New("selector is incomplete")
	}
	if selectorKind != challenge.ResourceKind || selectorID != challenge.ResourceID {
		return nil, errors.New("selector resource does not match challenge")
	}
	return selector, nil
}

func validateChallengeAssignmentInput(challenges []chrepo.ChallengeSummary, challengeIDs []string, payload *gen.ResolveChallengePayload, resourceKind, resourceID string) error {
	if len(challenges) != len(challengeIDs) {
		return errors.New("one or more challenges are no longer available")
	}
	seen := make(map[string]struct{}, len(challenges))
	for _, challenge := range challenges {
		if _, ok := seen[challenge.ID]; ok {
			return errors.New("duplicate challenge data")
		}
		seen[challenge.ID] = struct{}{}
		if challenge.Outcome != string(chrepo.OutcomeDeny) || challenge.PrincipalURN != payload.PrincipalUrn || challenge.Scope != payload.Scope || challenge.ResourceKind != resourceKind || challenge.ResourceID != resourceID {
			return errors.New("challenge does not match the requested resolution")
		}
	}
	return nil
}

// RequestAccess sends email notifications to organization administrators when a user
// requests access to a scope they don't have permission for. With the access
// requests rollout on, it also stores the request so an administrator can
// approve it as a temporary grant or deny it; asking again while that request
// is pending returns it without notifying anyone again.
func (s *Service) RequestAccess(ctx context.Context, payload *gen.RequestAccessPayload) (*gen.RequestAccessResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	if !isMemberCaller(ctx, ac) {
		return nil, oops.E(oops.CodeForbidden, nil, "access requests require a signed-in user session").LogWarn(ctx, s.logger)
	}
	// An approved request grants the requester access, and filing one emails
	// the organization's administrators, so an impersonated session cannot
	// file one.
	if err := authz.RefuseImpersonatedSession(ctx, "requesting access"); err != nil {
		return nil, err
	}
	result, _, err := s.requestAccess(ctx, ac, payload, false, false)
	return result, err
}

// requestAccess files a request for a caller who acts for a member: a
// signed-in member, or a device agent's per-user key whose owner the agent
// service has verified. It stores the request when the rollout is on, then
// emails the organization's administrators unless the request was already
// pending. With requireStored set, administrators are notified only about a
// stored request. fromDevice marks a device agent caller. It reports whether a
// new request was stored.
func (s *Service) requestAccess(ctx context.Context, ac *contextvalues.AuthContext, payload *gen.RequestAccessPayload, requireStored, fromDevice bool) (*gen.RequestAccessResult, bool, error) {
	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
	)
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
	)
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, false, err
	}

	// Get the requester's info
	requester, err := usersrepo.New(s.db).GetUser(ctx, ac.UserID)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "get requester info").LogError(ctx, logger)
	}

	// Get organization info
	org, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "get organization info").LogError(ctx, logger)
	}

	stored, err := s.recordAccessRequest(ctx, ac, org.Name, payload, fromDevice)
	if err != nil {
		return nil, false, err
	}
	created := false
	var storedView *gen.AccessRequest
	if stored != nil {
		storedView = stored.view
		created = stored.created
		if !stored.created {
			return &gen.RequestAccessResult{SentToCount: 0, Request: storedView}, false, nil
		}
	} else if requireStored {
		return &gen.RequestAccessResult{SentToCount: 0, Request: nil}, false, nil
	}

	if !s.email.Enabled() {
		return &gen.RequestAccessResult{SentToCount: 0, Request: storedView}, created, nil
	}

	// Get active organization administrators.
	admins, err := repo.New(s.db).ListActiveOrganizationAdmins(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "list organization administrators").LogError(ctx, logger)
	}

	if len(admins) == 0 {
		logger.WarnContext(ctx, "no org admins found to notify for access request")
		return &gen.RequestAccessResult{SentToCount: 0, Request: storedView}, created, nil
	}

	// The query params let the dashboard open a pre-filled grant dialog for
	// the requester and scope. Resolve an MCP's project from the
	// tenant-qualified resource rather than trusting browser state or a
	// client-supplied project id.
	link := accessLink{
		OrgSlug:         org.Slug,
		DefaultHost:     org.DefaultHost,
		Tab:             accessLinkTabRoles,
		RequesterUserID: ac.UserID,
		Scope:           payload.Scope,
		ResourceID:      conv.PtrValOr(payload.ResourceID, ""),
		ProjectID:       "",
		RequestID:       "",
	}
	if storedView != nil {
		link.RequestID = storedView.ID
		link.ResourceID = requestResourceID(storedView)
	}
	// Without a site URL there is no link, so the project need not be read.
	if s.orgHosts.SiteURL(org.DefaultHost) != nil && link.ResourceID != "" && strings.HasPrefix(payload.Scope, "mcp:") {
		projectID, resolveErr := s.resourceProjectID(ctx, ac.ActiveOrganizationID, link.ResourceID)
		if resolveErr != nil {
			logger.WarnContext(ctx, "could not resolve MCP project for access request link",
				attr.SlogError(resolveErr),
			)
		} else {
			link.ProjectID = projectID
		}
	}
	manageAccessLink := s.accessLinkURL(link)

	// Name the permission the way the role editor does, so the admin reads
	// "View tool logs" rather than a slug. An unknown slug is sent as is.
	permissionLabel := payload.Scope
	permissionDescription := ""
	if entry, ok := authz.ScopeEntryFor(authz.Scope(payload.Scope)); ok {
		permissionLabel = entry.Label
		permissionDescription = entry.Description
	}

	tmpl := email.AccessRequest{
		RequesterName:         conv.Default(requester.DisplayName, requester.Email),
		OrganizationName:      org.Name,
		ManageAccessLink:      manageAccessLink,
		PermissionLabel:       permissionLabel,
		PermissionScope:       payload.Scope,
		PermissionDescription: permissionDescription,
	}

	// Send emails to all admins
	sentCount := 0
	for _, admin := range admins {
		if admin.Email == "" {
			continue
		}
		if err := s.email.SendForOrganization(ctx, ac.ActiveOrganizationID, admin.Email, tmpl); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				continue
			}
			if errors.Is(err, email.ErrSendBudgetExceeded) {
				logger.WarnContext(ctx, "access request email suppressed by send budget",
					attr.SlogAccessRequestRecipientUserID(admin.ID),
					attr.SlogAccessRequestScope(payload.Scope),
				)
				continue
			}
			// Log but don't fail the entire request if one email fails
			logger.WarnContext(ctx, "failed to send access request email",
				attr.SlogError(err),
				attr.SlogAccessRequestRecipientUserID(admin.ID),
			)
			continue
		}
		sentCount++
	}

	if sentCount == 0 {
		logger.WarnContext(ctx, "no organization administrator could be notified for access request",
			attr.SlogAccessRequestAdminCount(len(admins)),
			attr.SlogAccessRequestScope(payload.Scope),
		)
		return &gen.RequestAccessResult{SentToCount: 0, Request: storedView}, created, nil
	}

	logger.InfoContext(ctx, "access request emails sent",
		attr.SlogAccessRequestSentCount(sentCount),
		attr.SlogAccessRequestAdminCount(len(admins)),
		attr.SlogAccessRequestScope(payload.Scope),
	)

	return &gen.RequestAccessResult{SentToCount: sentCount, Request: storedView}, created, nil
}

// Access page tabs an access request link can open on.
const (
	accessLinkTabRoles    = "roles"
	accessLinkTabRequests = "requests"
)

// accessLink is a dashboard link that opens a pre-filled grant dialog on an
// Access page tab.
type accessLink struct {
	// OrgSlug and DefaultHost name the organization and the host its
	// dashboard is served on.
	OrgSlug     string
	DefaultHost pgtype.Text

	// Tab is the Access page tab, one of the accessLinkTab constants.
	Tab string

	// RequesterUserID is the member the dialog grants to.
	RequesterUserID string

	// Scope is the scope the dialog grants.
	Scope string

	// ResourceID is the resource the scope applies to, or empty for every
	// resource of its kind.
	ResourceID string

	// ProjectID is the project an MCP resource belongs to, resolved from the
	// tenant-qualified resource, or empty.
	ProjectID string

	// RequestID is the stored request the dialog decides, or empty.
	RequestID string
}

// accessLinkURL renders link, or returns empty when the deployment has no
// site URL.
func (s *Service) accessLinkURL(link accessLink) string {
	siteURL := s.orgHosts.SiteURL(link.DefaultHost)
	if siteURL == nil {
		return ""
	}
	accessURL := siteURL.JoinPath(link.OrgSlug, "access", link.Tab)
	q := url.Values{}
	q.Set("grant_user", link.RequesterUserID)
	q.Set("scope", link.Scope)
	if link.RequestID != "" {
		q.Set("request", link.RequestID)
	}
	if link.ResourceID != "" {
		q.Set("resource_id", link.ResourceID)
	}
	if link.ProjectID != "" {
		q.Set("project_id", link.ProjectID)
	}
	accessURL.RawQuery = q.Encode()
	return accessURL.String()
}

// ListIdentityAccess returns the MCP servers and skills accessible to a user
// through RBAC grants and plugin assignments.
func (s *Service) ListIdentityAccess(ctx context.Context, payload *gen.ListIdentityAccessPayload) (*gen.ListIdentityAccessResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(ac.ActiveOrganizationID),
		attr.SlogUserID(ac.UserID),
		attr.SlogAccessMemberID(payload.UserID),
	)
	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(ac.ActiveOrganizationID),
		attr.UserID(ac.UserID),
		attr.AccessMemberID(payload.UserID),
	)

	// Membership is checked before resolving, not left to the resolver:
	// ResolveUserPrincipals answers for a non-member with the everyone
	// principal alone rather than an error, which here would return whatever
	// user:all can reach under a stranger's name — the one answer this
	// endpoint must never give.
	isMember, err := orgrepo.New(s.db).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{
		UserID:         payload.UserID,
		OrganizationID: ac.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check organization membership").LogError(ctx, logger)
	}
	if !isMember {
		return nil, oops.E(oops.CodeNotFound, nil, "user not found in this organization").LogError(ctx, logger)
	}

	principals, err := authz.ResolveUserPrincipals(ctx, s.db, ac.ActiveOrganizationID, payload.UserID)
	switch {
	case errors.Is(err, authz.ErrPrincipalInvalid):
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user id").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "resolve user principals").LogError(ctx, logger)
	}

	principalURNs := make([]string, 0, len(principals))
	for _, p := range principals {
		principalURNs = append(principalURNs, p.String())
	}

	q := repo.New(s.db)

	serverRows, err := q.ListAccessibleMCPServersForUser(ctx, repo.ListAccessibleMCPServersForUserParams{
		OrganizationID: ac.ActiveOrganizationID,
		PrincipalUrns:  principalURNs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list accessible MCP servers").LogError(ctx, logger)
	}

	skillRows, err := q.ListAccessibleSkillsForUser(ctx, repo.ListAccessibleSkillsForUserParams{
		OrganizationID: ac.ActiveOrganizationID,
		PrincipalUrns:  principalURNs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list accessible skills").LogError(ctx, logger)
	}

	servers := make([]*gen.AccessibleMCPServer, 0, len(serverRows))
	for _, row := range serverRows {
		servers = append(servers, &gen.AccessibleMCPServer{
			ID:          row.ID.String(),
			Name:        row.Name.String,
			Slug:        row.Slug.String,
			ProjectID:   row.ProjectID.String(),
			ProjectSlug: row.ProjectSlug,
		})
	}

	skills := make([]*gen.AccessibleSkill, 0, len(skillRows))
	for _, row := range skillRows {
		var displayName *string
		if row.DisplayName != "" {
			displayName = &row.DisplayName
		}
		skills = append(skills, &gen.AccessibleSkill{
			ID:          row.ID.String(),
			Name:        row.Name,
			DisplayName: displayName,
			ProjectID:   row.ProjectID.String(),
			ProjectSlug: row.ProjectSlug,
		})
	}

	return &gen.ListIdentityAccessResult{
		Servers: servers,
		Skills:  skills,
	}, nil
}
