// Package workloadpolicy implements the management API for an organization's
// workload identity trust policy: the external issuers it trusts, the subjects
// those issuers may present, and the agent each admitted workload inherits its
// policy from.
//
// Named for what it manages rather than after the Goa service (workloadIdentities)
// or the table prefix, so it cannot be mistaken for the workloadidentity package
// it sits beside. That one is the verification path's lookups, is imported by the
// token endpoint, and must stay free of the auth, audit and mv dependencies this
// package needs.
package workloadpolicy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/workload_identities/server"
	"github.com/speakeasy-api/gram/server/gen/types"
	gen "github.com/speakeasy-api/gram/server/gen/workload_identities"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/server/internal/workloadadmission"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy/catalog"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

type Service struct {
	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool
	auth   *auth.Auth
	authz  *authz.Engine
	audit  *audit.Logger
	repo   *repo.Queries

	// catalog is the platforms the Access Hub offers to trust.
	catalog catalog.Source

	// sharedHosts are the hosts the deployment serves shared authorization
	// servers on, which the token endpoints it lists are derived from.
	sharedHosts authserver.Hosts

	// registerLimiter bounds device enrollment across the fleet, which needs
	// no credential but a join token; registerTokenLimiter bounds retries of
	// one join token, so one organization's replays never spend another's.
	registerLimiter      *ratelimit.Limiter
	registerTokenLimiter *ratelimit.Limiter
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	sharedHosts authserver.Hosts,
	limitStore ratelimit.Store,
) *Service {
	logger = logger.With(attr.SlogComponent("workloadpolicy.api"))
	return &Service{
		tracer:  tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/workloadpolicy"),
		logger:  logger,
		db:      db,
		auth:    auth.New(logger, db, sessions, authzEngine),
		authz:   authzEngine,
		audit:   auditLogger,
		repo:    repo.New(db),
		catalog: catalog.Embedded(),

		sharedHosts: sharedHosts,

		registerLimiter:      ratelimit.New(limitStore, "workload-device-register", registerDeviceRate),
		registerTokenLimiter: ratelimit.New(limitStore, "workload-device-register-token", registerDeviceTokenRate),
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

// tenancy is the caller's organization and selected project, resolved once per
// request. Both are needed on every query: organization_id is the tenancy
// boundary, and project_id narrows within it rather than replacing it, because
// the trust policy has an organization tier whose rows carry no project. A
// dashboard session reads and writes the organization tier alone unless it
// explicitly selects an authorized project. API keys are already project-bound.
type tenancy struct {
	organizationID string
	projectID      uuid.NullUUID
	actor          urn.Principal
	actorEmail     *string
}

func (s *Service) resolve(ctx context.Context, permission func(authz.WorkloadCollection) authz.Check, explicitProject *string) (tenancy, error) {
	selectedProject := explicitProject != nil
	if selectedProject {
		if strings.TrimSpace(*explicitProject) == "" {
			return tenancy{}, oops.E(oops.CodeInvalid, nil, "an explicit project slug must not be empty")
		}
		// Session authentication does not evaluate the optional project security
		// scheme. Resolve it here through the same organization-bound, project-read
		// authorization used by other project APIs; never trust the header itself.
		if original, ok := contextvalues.GetAuthContext(ctx); ok && original != nil {
			cloned := *original
			if _, byKey := contextvalues.APIKeyAuthorization(ctx); !byKey {
				// Dashboard context projects are incidental, not credential boundaries.
				cloned.ProjectID = nil
				cloned.ProjectSlug = nil
			}
			ctx = contextvalues.SetAuthContext(ctx, &cloned)
		}
		var err error
		ctx, err = s.auth.Authorize(ctx, *explicitProject, &security.APIKeyScheme{Name: constants.ProjectSlugSecuritySchema, Scopes: nil, RequiredScopes: nil})
		if err != nil {
			return tenancy{}, err
		}
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return tenancy{}, oops.C(oops.CodeUnauthorized)
	}

	// The trust policy is configured for the organization as a whole, so the
	// organization is the resource the check names. There is no per-workload
	// resource a grant could narrow to, which is why the dashboard treats this
	// scope as unrestricted.
	if err := s.authz.Require(ctx, permission(authz.Workloads(authz.OrgIDFrom(authCtx.ActiveOrganizationID)))); err != nil {
		return tenancy{}, err
	}

	// API keys are already project-bound. Sessions select a project only by an
	// explicit, validated slug; an incidental context project is not selection.
	projectID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if _, byKey := contextvalues.APIKeyAuthorization(ctx); (byKey || selectedProject) && authCtx.ProjectID != nil {
		projectID = conv.ToNullUUID(*authCtx.ProjectID)
	}

	return tenancy{
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      projectID,
		actor:          urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		actorEmail:     authCtx.Email,
	}, nil
}

// requestedTier resolves the project_id a write should carry. project_scoped is
// opt-in: the organization tier is the default because that is what a federated
// platform's issuer is, and a caller that has not thought about tiers should not
// silently write a row only one project can see.
// The contract declares Default(false), so the value arrives decided and this
// takes a plain bool rather than re-deriving the default from a nil pointer.
func (t tenancy) requestedTier(projectScoped bool) (uuid.NullUUID, error) {
	if !projectScoped {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	if !t.projectID.Valid {
		return uuid.NullUUID{}, oops.E(oops.CodeInvalid, nil, "project_scoped requires a caller that names a project; send its slug in Gram-Project")
	}
	return t.projectID, nil
}

// requireWritableTier refuses a legacy API key that would change the
// organization tier. Such a key passes the workload:write check without
// holding it, so the project it names is the only limit on what it may
// change, and an organization-tier row applies to every project.
func (s *Service) requireWritableTier(ctx context.Context, projectID uuid.NullUUID) error {
	if projectID.Valid || !authz.IsLegacyAPIKey(ctx) {
		return nil
	}
	return oops.E(oops.CodeForbidden, nil, "an API key can change workload identities for its own project only, not for the whole organization").LogWarn(ctx, s.logger)
}

// requireAssignmentConfinedToProject refuses a legacy API key's agent
// assignment that could change the agent of a workload admitted outside the
// key's project. requireWritableTier confines the admission row, but the
// assignment is keyed on (issuer, match_kind, subject) and resolved with no
// project boundary, so a project-tier write under an organization-tier issuer
// can reach workloads the organization tier or another project admitted.
//
// Callers hold the issuer's write lock, which AdmitSubject takes before it
// inserts an admission, so no overlapping admission can be written under the
// issuer between this check and the assignment.
func (s *Service) requireAssignmentConfinedToProject(ctx context.Context, q *repo.Queries, organizationID string, projectID uuid.NullUUID, issuerID uuid.UUID, matchKind workloadidentity.MatchKind, subject string) error {
	if !authz.IsLegacyAPIKey(ctx) {
		return nil
	}

	stem := subject
	if matchKind == workloadidentity.MatchKindWildcard {
		stem = workloadidentity.WildcardStem(subject)
	}

	overlaps, err := q.AdmissionOutsideProjectOverlapsRule(ctx, repo.AdmissionOutsideProjectOverlapsRuleParams{
		OrganizationID:   organizationID,
		WorkloadIssuerID: issuerID,
		ProjectID:        projectID.UUID,
		Wildcard:         matchKind == workloadidentity.MatchKindWildcard,
		Stem:             stem,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error checking where the workload's agent assignment applies").LogError(ctx, s.logger)
	}
	if !overlaps {
		return nil
	}
	return oops.E(oops.CodeForbidden, nil, "an API key cannot assign the agent of a subject that is also admitted outside its own project").LogWarn(ctx, s.logger)
}

// loadPolicy reads the whole visible policy. Every write returns it, so a client
// replaces its view rather than merging into it and cannot show a stale list
// after a mutation.
func (s *Service) loadPolicy(ctx context.Context, dbtx repo.DBTX, t tenancy) (*gen.WorkloadIdentityPolicy, error) {
	q := repo.New(dbtx)

	issuers, err := q.ListWorkloadIssuers(ctx, repo.ListWorkloadIssuersParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing workload issuers").LogError(ctx, s.logger)
	}

	admissions, err := q.ListWorkloadAdmissions(ctx, repo.ListWorkloadAdmissionsParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing admitted workload subjects").LogError(ctx, s.logger)
	}

	return &gen.WorkloadIdentityPolicy{
		Issuers:    mv.BuildWorkloadIssuerListView(issuers),
		Admissions: mv.BuildWorkloadAdmissionListView(admissions),
	}, nil
}

func (s *Service) List(ctx context.Context, payload *gen.ListPayload) (*gen.WorkloadIdentityPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Read, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	return s.loadPolicy(ctx, s.db, t)
}

// AgentSignIn lists every rule naming one agent. A session holds workload:read
// for the whole organization, so it reads every project and the answer is
// complete. An API key reads its own project and the organization tier only.
func (s *Service) AgentSignIn(ctx context.Context, payload *gen.AgentSignInPayload) (*gen.AgentWorkloadSignIn, error) {
	agentID, err := uuid.Parse(payload.AgentID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "agent_id is not a valid uuid")
	}

	t, err := s.resolve(ctx, authz.WorkloadCollection.Read, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	_, byKey := contextvalues.APIKeyAuthorization(ctx)
	if byKey {
		if err := s.authz.Require(ctx, authz.Agent(authz.AgentIDOf(agentID)).Read()); err != nil {
			return nil, err
		}
	} else if _, _, err := agentmanagement.NewAuthorizer(s.authz).RequireAgent(ctx, s.db, agentID, agentmanagement.OwnedAgentRead); err != nil {
		return nil, fmt.Errorf("authorize agent sign-in read: %w", err)
	}

	scope := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if byKey {
		// A key without a project still must not read every project: the nil
		// project matches none, leaving the organization tier.
		scope = uuid.NullUUID{UUID: t.projectID.UUID, Valid: true}
	}
	rows, err := repo.New(s.db).ListAgentWorkloadAdmissions(ctx, repo.ListAgentWorkloadAdmissionsParams{
		OrganizationID: t.organizationID,
		AgentID:        agentID,
		ProjectID:      scope,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing the agent's workload rules").LogError(ctx, s.logger)
	}

	shadowed, err := s.shadowedAgentAdmissions(ctx, repo.New(s.db), t.organizationID, rows)
	if err != nil {
		return nil, err
	}

	return &gen.AgentWorkloadSignIn{
		Admissions: mv.BuildAgentWorkloadAdmissionListView(rows, shadowed),
		Complete:   !byKey,
	}, nil
}

// shadowedAgentAdmissions finds the project rules under an organization issuer
// that the project's own issuer at a matching URL overrides, as verification
// prefers the project's row.
func (s *Service) shadowedAgentAdmissions(ctx context.Context, q *repo.Queries, organizationID string, rows []repo.ListAgentWorkloadAdmissionsRow) (map[uuid.UUID]bool, error) {
	shadowed := map[uuid.UUID]bool{}
	inherited := func(row repo.ListAgentWorkloadAdmissionsRow) bool {
		return row.ProjectID.Valid && !row.IssuerProjectID.Valid
	}
	seen := map[uuid.UUID]struct{}{}
	var projects []uuid.UUID
	for _, row := range rows {
		if !inherited(row) {
			continue
		}
		if _, ok := seen[row.ProjectID.UUID]; !ok {
			seen[row.ProjectID.UUID] = struct{}{}
			projects = append(projects, row.ProjectID.UUID)
		}
	}
	if len(projects) == 0 {
		return shadowed, nil
	}

	own, err := q.ListProjectWorkloadIssuerURLs(ctx, repo.ListProjectWorkloadIssuerURLsParams{
		OrganizationID: organizationID,
		ProjectIds:     projects,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error checking which issuer the agent's rules resolve to").LogError(ctx, s.logger)
	}
	stored := map[uuid.UUID]map[string]struct{}{}
	for _, issuer := range own {
		urls, ok := stored[issuer.ProjectID.UUID]
		if !ok {
			urls = map[string]struct{}{}
			stored[issuer.ProjectID.UUID] = urls
		}
		urls[issuer.Issuer] = struct{}{}
	}

	// An assertion the organization issuer answers carries one of these
	// spellings; the project's own row wins if it is stored as any of them.
	candidates := map[string][]string{}
	for _, row := range rows {
		if !inherited(row) {
			continue
		}
		spellings, ok := candidates[row.IssuerUrl]
		if !ok {
			if canonical, err := issuerurl.Parse(row.IssuerUrl); err == nil {
				spellings = canonical.MatchCandidates()
			}
			candidates[row.IssuerUrl] = spellings
		}
		urls := stored[row.ProjectID.UUID]
		for _, spelling := range spellings {
			if _, ok := urls[spelling]; ok {
				shadowed[row.ID] = true
				break
			}
		}
	}
	return shadowed, nil
}

func (s *Service) ListPlatforms(ctx context.Context, payload *gen.ListPlatformsPayload) (*gen.WorkloadPlatformCatalog, error) {
	if _, err := s.resolve(ctx, authz.WorkloadCollection.Read, payload.ProjectSlugInput); err != nil {
		return nil, err
	}

	platforms, err := s.catalog.Platforms(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load the platform catalog").LogError(ctx, s.logger)
	}

	return mv.BuildWorkloadPlatformCatalogView(platforms), nil
}

func (s *Service) GetCustomFlows(ctx context.Context, payload *gen.GetCustomFlowsPayload) (*gen.WorkloadCustomFlows, error) {
	if _, err := s.resolve(ctx, authz.WorkloadCollection.Read, payload.ProjectSlugInput); err != nil {
		return nil, err
	}

	flows, err := s.catalog.CustomFlows(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load the custom flows").LogError(ctx, s.logger)
	}

	return mv.BuildWorkloadCustomFlowsView(flows), nil
}

func (s *Service) ListTokenEndpoints(ctx context.Context, payload *gen.ListTokenEndpointsPayload) (*types.WorkloadTokenEndpoints, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Read, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	// A project-bound caller sees that project's issuers alongside the
	// organization's; an organization-wide dashboard session sees every project's.
	rows, err := usersessions_repo.New(s.db).ListSharedUserSessionIssuersInOrganization(ctx, usersessions_repo.ListSharedUserSessionIssuersInOrganizationParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list token endpoints").LogError(ctx, s.logger)
	}

	// MCP servers are served on the server URL's host, whichever host their
	// issuer's authorization server is on, unless the organization pins MCP
	// traffic to its custom domain with an IP allowlist: the platform host then
	// refuses it, so the domain is the host a platform must call.
	serverURL, err := url.Parse(s.sharedHosts.ServerURL)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read the server URL").LogError(ctx, s.logger)
	}
	mcpHost, err := s.mcpHost(ctx, t.organizationID, serverURL.Host)
	if err != nil {
		return nil, err
	}

	items := make([]*types.WorkloadTokenEndpoint, 0, len(rows))
	for _, row := range rows {
		issuer := row.UserSessionIssuer
		authorizationServer, err := s.sharedHosts.SharedAuthorizationServer(issuer)
		switch {
		case errors.Is(err, authserver.ErrPinnedIssuerURLInvalid), errors.Is(err, authserver.ErrHostNotServed):
			// The issuer's MCP servers fall back to per-endpoint authorization
			// servers, so there is no shared token endpoint to point a platform at.
			s.logger.WarnContext(ctx, "skip inbound session issuer without a served shared authorization server", attr.SlogError(err))
			continue
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "failed to build token endpoint").LogError(ctx, s.logger)
		}
		items = append(items, mv.BuildWorkloadTokenEndpointView(issuer, row.ProjectName.String, authorizationServer.IssuerURL, authorizationServer.TokenEndpoint, mcpHost))
	}

	return &types.WorkloadTokenEndpoints{Items: items}, nil
}

// mcpHost is the host an organization's MCP servers are reached on: its
// custom domain when that domain carries an IP allowlist and is serving, since
// the allowlist locks the platform host out, and platformHost otherwise.
func (s *Service) mcpHost(ctx context.Context, organizationID string, platformHost string) (string, error) {
	lockdown, err := customdomains.OrganizationLockdown(ctx, s.db, organizationID)
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "failed to read the organization's custom domain").LogError(ctx, s.logger)
	}
	if lockdown.ServingHost == "" {
		return platformHost, nil
	}
	return lockdown.ServingHost, nil
}

// requireTrustDomain enforces the WIMSE identifier draft's guidance that a trust
// domain is a fully qualified domain name: never an IP address, never a
// single-label host. An issuer is a trust anchor for machine identity, and both
// of those forms name something whose ownership cannot be established.
func requireTrustDomain(raw string, field string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return oops.E(oops.CodeInvalid, err, "%s is not a valid URL", field)
	}

	host := parsed.Hostname()
	if net.ParseIP(host) != nil {
		return oops.E(oops.CodeInvalid, nil, "%s must name a domain, not an IP address", field)
	}
	if !strings.Contains(strings.TrimSuffix(host, "."), ".") {
		return oops.E(oops.CodeInvalid, nil, "%s must be a fully qualified domain name", field)
	}

	return nil
}

const (
	maxTags                 = 40
	maxTagRunes             = 64
	maxIssuerDescriptionLen = 500
)

// normalizeTags trims, rejects blanks, and drops duplicates, keeping the order
// the operator entered. Issuers and admissions share the limits, which match the
// CHECK on each table's column, so a list this accepts is one the insert can
// store.
func normalizeTags(tags []string) ([]string, error) {
	if len(tags) == 0 {
		return []string{}, nil
	}

	normalized := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			return nil, oops.E(oops.CodeInvalid, nil, "tags must not be blank")
		}
		// Postgres text cannot hold a NUL byte, so the insert would fail.
		if strings.ContainsRune(tag, 0) {
			return nil, oops.E(oops.CodeInvalid, nil, "tags must not contain a NUL character")
		}
		if utf8.RuneCountInString(tag) > maxTagRunes {
			return nil, oops.E(oops.CodeInvalid, nil, "tags must be at most %d characters", maxTagRunes)
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		normalized = append(normalized, tag)
	}

	if len(normalized) > maxTags {
		return nil, oops.E(oops.CodeInvalid, nil, "at most %d tags are allowed", maxTags)
	}

	return normalized, nil
}

// validateJWKSURI applies the rules a JWKS URI is held to wherever one is
// written. It is the only field the verification path reads, so an http
// spelling would put key retrieval on the network in the clear.
func validateJWKSURI(raw string) error {
	if _, err := issuerurl.ParseHTTPSOnly(raw); err != nil {
		return oops.E(oops.CodeInvalid, err, "jwks_uri must be an https URL")
	}
	return requireTrustDomain(raw, "jwks_uri")
}

// normalizeIssuerName trims a name and refuses one that is blank after it or
// holds a NUL byte, which Postgres text cannot store.
func normalizeIssuerName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", oops.E(oops.CodeInvalid, nil, "name must not be blank")
	}
	if strings.ContainsRune(name, 0) {
		return "", oops.E(oops.CodeInvalid, nil, "name must not contain a NUL character")
	}
	return name, nil
}

// normalizeIssuerDescription trims a description and checks it as it will be
// stored. An empty result is stored as none.
func normalizeIssuerDescription(raw string) (string, error) {
	description := strings.TrimSpace(raw)
	if utf8.RuneCountInString(description) > maxIssuerDescriptionLen {
		return "", oops.E(oops.CodeInvalid, nil, "description must be at most %d characters", maxIssuerDescriptionLen)
	}
	if strings.ContainsRune(description, 0) {
		return "", oops.E(oops.CodeInvalid, nil, "description must not contain a NUL character")
	}
	return description, nil
}

// normalizeAdmissionName trims an admission's label. An empty result is stored
// as none, which is how an edit clears it.
func normalizeAdmissionName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if strings.ContainsRune(name, 0) {
		return "", oops.E(oops.CodeInvalid, nil, "name must not contain a NUL character")
	}
	return name, nil
}

// IssuerSnapshot is the audited state of an issuer row.
func IssuerSnapshot(row repo.WorkloadIssuer) *audit.WorkloadIssuerSnapshot {
	return &audit.WorkloadIssuerSnapshot{
		Name:                   row.Name,
		Issuer:                 row.Issuer,
		JwksURI:                row.JwksUri,
		Description:            conv.FromPGTextOrEmpty[string](row.Description),
		Tags:                   conv.DefaultSlice(row.Tags, []string{}),
		AllowWildcardAdmission: row.AllowWildcardAdmission,
		AllowAssertionReuse:    row.AllowAssertionReuse.Valid && row.AllowAssertionReuse.Bool,
		Tier:                   workloadadmission.Tier(row.ProjectID),
	}
}

func (s *Service) RegisterIssuer(ctx context.Context, payload *gen.RegisterIssuerPayload) (*gen.RegisteredWorkloadIssuerPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}
	// Issuer and subject trust lets an outside identity obtain agent
	// sessions after the caller's session ends.
	if err := authz.RefuseImpersonatedSession(ctx, "workload identity trust changes"); err != nil {
		return nil, err
	}

	projectID, err := t.requestedTier(payload.ProjectScoped)
	if err != nil {
		return nil, err
	}
	if err := s.requireWritableTier(ctx, projectID); err != nil {
		return nil, err
	}

	// SEP-1933 requires https for both, and the jwks_uri is the security-critical
	// one: it is the only field the verification path reads, so an http spelling
	// would put key retrieval on the network in the clear.
	if _, err := issuerurl.ParseHTTPSOnly(payload.Issuer); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "issuer must be an https URL with no query or fragment")
	}
	if err := requireTrustDomain(payload.Issuer, "issuer"); err != nil {
		return nil, err
	}
	// Device issuers are Speakeasy's own and verify against per-device keys. An
	// operator row at the same URL would verify against a key set of its
	// choosing instead, so the prefix is reserved.
	if workloadidentity.IsUnderDeviceIssuerPrefix(s.sharedHosts.ServerURL, payload.Issuer) {
		return nil, oops.E(oops.CodeInvalid, nil, "issuer is reserved for Speakeasy device enrollment")
	}
	if err := validateJWKSURI(payload.JwksURI); err != nil {
		return nil, err
	}

	name, err := normalizeIssuerName(payload.Name)
	if err != nil {
		return nil, err
	}

	description, err := normalizeIssuerDescription(conv.PtrValOr(payload.Description, ""))
	if err != nil {
		return nil, err
	}

	// Defaulted here rather than in the design: a Goa default on a bool makes the
	// generated Go client send true for an explicit false.
	allowWildcard := conv.PtrValOr(payload.AllowWildcardAdmission, true)

	tags, err := normalizeTags(payload.Tags)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	// Stored as supplied, not canonicalized: admission matches the raw column,
	// and rewriting the operator's spelling here would change what an assertion
	// has to present.
	row, err := q.CreateWorkloadIssuer(ctx, repo.CreateWorkloadIssuerParams{
		OrganizationID:         t.organizationID,
		ProjectID:              projectID,
		Name:                   name,
		Description:            conv.ToPGTextEmpty(description),
		Tags:                   tags,
		Issuer:                 strings.TrimSpace(payload.Issuer),
		JwksUri:                strings.TrimSpace(payload.JwksURI),
		AllowWildcardAdmission: allowWildcard,
		AllowAssertionReuse:    pgtype.Bool{Bool: conv.PtrValOr(payload.AllowAssertionReuse, false), Valid: true},
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, oops.E(oops.CodeConflict, err, "an issuer named %q already exists at this tier", name)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error registering workload issuer").LogError(ctx, s.logger)
	}

	if err := s.audit.LogWorkloadIssuerCreate(ctx, dbtx, audit.LogWorkloadIssuerCreateEvent{
		OrganizationID:      t.organizationID,
		ProjectID:           projectID,
		Actor:               t.actor,
		ActorDisplayName:    t.actorEmail,
		ActorSlug:           nil,
		IssuerURN:           urn.NewWorkloadIssuer(row.ID),
		IssuerName:          row.Name,
		IssuerSnapshotAfter: IssuerSnapshot(row),
		Metadata:            nil,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error recording workload issuer registration").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return &gen.RegisteredWorkloadIssuerPolicy{
		IssuerID:   new(row.ID.String()),
		Issuers:    policy.Issuers,
		Admissions: policy.Admissions,
	}, nil
}

func (s *Service) UpdateIssuer(ctx context.Context, payload *gen.UpdateIssuerPayload) (*gen.WorkloadIdentityPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}
	// Issuer and subject trust lets an outside identity obtain agent
	// sessions after the caller's session ends.
	if err := authz.RefuseImpersonatedSession(ctx, "workload identity trust changes"); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "id is not a valid uuid")
	}

	// Every supplied field is validated before any row is read, so a bad edit is
	// refused the same way whether or not the issuer exists.
	var name *string
	if payload.Name != nil {
		normalized, err := normalizeIssuerName(*payload.Name)
		if err != nil {
			return nil, err
		}
		name = &normalized
	}

	var jwksURI *string
	if payload.JwksURI != nil {
		if err := validateJWKSURI(*payload.JwksURI); err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(*payload.JwksURI)
		jwksURI = &trimmed
	}

	var description *string
	if payload.Description != nil {
		normalized, err := normalizeIssuerDescription(*payload.Description)
		if err != nil {
			return nil, err
		}
		description = &normalized
	}

	// A nil slice is an omitted field; an empty one clears the tags.
	var tags []string
	if payload.Tags != nil {
		tags, err = normalizeTags(payload.Tags)
		if err != nil {
			return nil, err
		}
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	getParams := repo.GetWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
		ID:             id,
	}

	// Tenancy-scoped, and read before the organization-wide lock, so a caller
	// cannot contend on a sibling project's issuer row it has no access to.
	located, err := q.GetWorkloadIssuer(ctx, getParams)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "workload issuer not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading workload issuer").LogError(ctx, s.logger)
	}
	if err := s.requireWritableTier(ctx, located.ProjectID); err != nil {
		return nil, err
	}

	if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: t.organizationID,
		ID:             id,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "workload issuer not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error locking the workload issuer").LogError(ctx, s.logger)
	}

	// Read again under the lock, so the fields this edit leaves alone are merged
	// from the row as it stands rather than one a concurrent edit has replaced.
	existing, err := q.GetWorkloadIssuer(ctx, getParams)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "workload issuer not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading workload issuer").LogError(ctx, s.logger)
	}

	params := repo.UpdateWorkloadIssuerParams{
		Name:                existing.Name,
		Description:         existing.Description,
		Tags:                conv.DefaultSlice(existing.Tags, []string{}),
		JwksUri:             existing.JwksUri,
		AllowAssertionReuse: existing.AllowAssertionReuse,
		OrganizationID:      t.organizationID,
		ProjectID:           t.projectID,
		ID:                  id,
	}
	if payload.AllowAssertionReuse != nil {
		params.AllowAssertionReuse = pgtype.Bool{Bool: *payload.AllowAssertionReuse, Valid: true}
	}
	if name != nil {
		params.Name = *name
	}
	if description != nil {
		params.Description = conv.ToPGTextEmpty(*description)
	}
	if tags != nil {
		params.Tags = tags
	}
	if jwksURI != nil {
		params.JwksUri = *jwksURI
	}

	row, err := q.UpdateWorkloadIssuer(ctx, params)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, oops.E(oops.CodeConflict, err, "an issuer named %q already exists at this tier", params.Name)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error updating workload issuer").LogError(ctx, s.logger)
	}

	if err := s.audit.LogWorkloadIssuerUpdate(ctx, dbtx, audit.LogWorkloadIssuerUpdateEvent{
		OrganizationID:       t.organizationID,
		ProjectID:            row.ProjectID,
		Actor:                t.actor,
		ActorDisplayName:     t.actorEmail,
		ActorSlug:            nil,
		IssuerURN:            urn.NewWorkloadIssuer(row.ID),
		IssuerName:           row.Name,
		IssuerSnapshotBefore: IssuerSnapshot(existing),
		IssuerSnapshotAfter:  IssuerSnapshot(row),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error recording workload issuer update").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return policy, nil
}

func (s *Service) WithdrawIssuer(ctx context.Context, payload *gen.WithdrawIssuerPayload) (*gen.WorkloadIdentityPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "id is not a valid uuid")
	}
	// The rules the caller reviewed, or nil when it asked for no check. A
	// check of an empty set is an empty, non-nil map.
	var expected map[string]struct{}
	if payload.CheckExpectedRules != nil && *payload.CheckExpectedRules {
		expected = make(map[string]struct{}, len(payload.ExpectedRules))
		for _, rule := range payload.ExpectedRules {
			expected[rule] = struct{}{}
		}
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	// Tenancy-scoped, so an issuer in another organization is a not-found rather
	// than something checked after the fact.
	existing, err := q.GetWorkloadIssuer(ctx, repo.GetWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
		ID:             id,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "workload issuer not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading workload issuer").LogError(ctx, s.logger)
	}
	if err := s.requireWritableTier(ctx, existing.ProjectID); err != nil {
		return nil, err
	}

	// Held before the cascade, so a concurrent admit cannot insert a child between
	// the children being tombstoned and the issuer being withdrawn.
	if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: t.organizationID,
		ID:             id,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error locking the workload issuer").LogError(ctx, s.logger)
	}

	// ON DELETE CASCADE only fires on a hard delete, so the children have to be
	// tombstoned here or a withdrawn issuer leaves admissions in the active set
	// pointing at a tombstone — invisible in the list, still a row.
	admissions, err := q.SoftDeleteWorkloadAdmissionsByIssuer(ctx, repo.SoftDeleteWorkloadAdmissionsByIssuerParams{
		OrganizationID:   t.organizationID,
		WorkloadIssuerID: id,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error withdrawing admitted subjects").LogError(ctx, s.logger)
	}

	assignments, err := q.SoftDeleteWorkloadAgentAssignmentsByIssuer(ctx, repo.SoftDeleteWorkloadAgentAssignmentsByIssuerParams{
		OrganizationID:   t.organizationID,
		WorkloadIssuerID: id,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error clearing workload agent assignments").LogError(ctx, s.logger)
	}

	// Which agent each cascaded subject held, so the per-row audit entries
	// describe what was actually revoked rather than only that it was.
	agentBySubject := make(map[string]uuid.UUID, len(assignments))
	for _, assignment := range assignments {
		agentBySubject[assignment.MatchKind+"\x00"+assignment.Subject] = assignment.AgentID
	}

	// The issuer is locked, and assignment changes take the same lock, so the
	// rows just tombstoned are all of them. Anything other than what the
	// caller reviewed, including a reassigned agent, rolls the withdrawal back.
	if expected != nil && !sameRules(expected, admissions, agentBySubject) {
		return nil, oops.E(oops.CodeConflict, nil, "the access rules under this issuer changed; review them and try again")
	}

	// An admission whose admit is in the security log has its history there, so
	// its cascaded withdrawal goes there too. Kit runtimes no longer audit their
	// own admits, so their newer admissions have no history and are withdrawn in
	// the configuration log with the issuer. The issuer withdrawal below is a
	// configuration change either way.
	admissionIDs := make([]uuid.UUID, 0, len(admissions))
	for _, admission := range admissions {
		admissionIDs = append(admissionIDs, admission.ID)
	}
	runtimeAdmitted, err := securityevent.RuntimeAdmittedSubjects(ctx, dbtx, t.organizationID, admissionIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error classifying cascaded workload withdrawals").LogError(ctx, s.logger)
	}

	// One entry per affected row, cause before effect: a single event on the
	// issuer would not let the log answer when a given subject stopped being
	// admitted.
	for _, admission := range admissions {
		assignedAgent := ""
		if agentID, ok := agentBySubject[admission.MatchKind+"\x00"+admission.Subject]; ok {
			assignedAgent = agentID.String()
		}

		withdrawal := audit.LogWorkloadAdmissionWithdrawEvent{
			OrganizationID:          t.organizationID,
			ProjectID:               admission.ProjectID,
			Actor:                   t.actor,
			ActorDisplayName:        t.actorEmail,
			ActorSlug:               nil,
			AdmissionURN:            urn.NewWorkloadAdmission(admission.ID),
			AdmissionDisplayName:    admission.Subject,
			AdmissionSnapshotBefore: workloadadmission.Snapshot(admission, existing, assignedAgent),
		}
		if runtimeAdmitted[admission.ID] {
			err = securityevent.LogWorkloadAdmissionWithdraw(ctx, dbtx, withdrawal)
		} else {
			err = s.audit.LogWorkloadAdmissionWithdraw(ctx, dbtx, withdrawal)
		}
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error recording cascaded workload withdrawal").LogError(ctx, s.logger)
		}
	}

	deleted, err := q.SoftDeleteWorkloadIssuer(ctx, repo.SoftDeleteWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
		ID:             id,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error withdrawing workload issuer").LogError(ctx, s.logger)
	}

	if err := s.audit.LogWorkloadIssuerDelete(ctx, dbtx, audit.LogWorkloadIssuerDeleteEvent{
		OrganizationID:       t.organizationID,
		ProjectID:            deleted.ProjectID,
		Actor:                t.actor,
		ActorDisplayName:     t.actorEmail,
		ActorSlug:            nil,
		IssuerURN:            urn.NewWorkloadIssuer(deleted.ID),
		IssuerName:           deleted.Name,
		IssuerSnapshotBefore: IssuerSnapshot(deleted),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error recording workload issuer withdrawal").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return policy, nil
}

// requireSubjectAgentAuthorization preserves API-key scope enforcement while
// using live membership, ownership, and grants for human assignment requests.
//
// Either way it returns holding a lock on the live agent row that conflicts
// with deleting the agent, so call it before LockWorkloadIssuerForWrite. A
// delete that got there first makes it wait and then refuse; one that starts
// later waits for dbtx and withdraws the assignment it wrote.
func (s *Service) requireSubjectAgentAuthorization(ctx context.Context, dbtx pgx.Tx, organizationID string, agentID uuid.UUID) error {
	if _, byKey := contextvalues.APIKeyAuthorization(ctx); byKey {
		if err := s.authz.Require(ctx, authz.Agent(authz.AgentIDOf(agentID)).Authorize()); err != nil {
			return err
		}

		// The session path below locks the agent row as it authorizes. A key
		// is authorized without reading the row, so it is locked here.
		_, err := repo.New(dbtx).LockAgentForAssignment(ctx, repo.LockAgentForAssignmentParams{OrganizationID: organizationID, ID: agentID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeNotFound, err, "agent not found")
		case err != nil:
			return oops.E(oops.CodeUnexpected, err, "error locking agent").LogError(ctx, s.logger)
		}

		return nil
	}
	_, _, err := agentmanagement.NewAuthorizer(s.authz).RequireAgentForUpdate(ctx, dbtx, agentID, agentmanagement.OwnedAgentAuthorize)
	if err != nil {
		return fmt.Errorf("authorize workload subject agent: %w", err)
	}
	return nil
}

// admissionIssuerByID resolves the issuer a caller named by id for an
// admission. The row must sit at the tier being written, and its stored URL
// must be one the request's URL matches, as an assertion carrying that URL as
// iss is matched: a rule under a row no such assertion resolves to would be
// saved but never used.
func (s *Service) admissionIssuerByID(ctx context.Context, q *repo.Queries, organizationID string, projectID uuid.NullUUID, rawID string, canonical issuerurl.Canonical) (repo.WorkloadIssuer, error) {
	id, err := uuid.Parse(rawID)
	if err != nil {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeInvalid, err, "issuer_id is not a valid uuid")
	}
	row, err := q.GetWorkloadIssuer(ctx, repo.GetWorkloadIssuerParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		ID:             id,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return repo.WorkloadIssuer{}, oops.E(oops.CodeNotFound, err, "workload issuer not found")
		}
		return repo.WorkloadIssuer{}, oops.E(oops.CodeUnexpected, err, "error resolving workload issuer").LogError(ctx, s.logger)
	}
	// GetWorkloadIssuer also returns the organization's rows to a project
	// caller, which a project rule may inherit; never another project's.
	inherited := projectID.Valid && !row.ProjectID.Valid
	if row.ProjectID != projectID && !inherited {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeInvalid, nil, "issuer %q is not at the tier being written", row.Name)
	}
	candidates := canonical.MatchCandidates()
	if !slices.Contains(candidates, row.Issuer) {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeInvalid, nil, "issuer %q is stored as %q, which assertions carrying %q as iss do not match", row.Name, row.Issuer, canonical.String())
	}
	// Lookup tolerates a trailing slash or default port; verification then
	// compares iss with the stored URL exactly, so a pin must match as written.
	if row.Issuer != canonical.Raw() {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeInvalid, nil, "issuer %q is stored as %q, but assertions carry %q as iss and are verified against the stored URL exactly", row.Name, row.Issuer, canonical.Raw())
	}
	// Verification picks one row among those an assertion matches at a tier,
	// so naming any other would save a rule it never consults.
	matching, err := q.FindWorkloadIssuersByIssuer(ctx, repo.FindWorkloadIssuersByIssuerParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		Issuers:        candidates,
	})
	if err != nil {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeUnexpected, err, "error resolving workload issuer").LogError(ctx, s.logger)
	}
	sameTier := 0
	for _, candidate := range matching {
		// A project's own row takes precedence over an inherited one.
		if inherited && candidate.ProjectID.Valid {
			return repo.WorkloadIssuer{}, oops.E(oops.CodeConflict, nil, "issuer %q is not the one %q resolves to in this project: its own issuer %q takes precedence", row.Name, canonical.String(), candidate.Name)
		}
		if candidate.ProjectID == row.ProjectID {
			sameTier++
		}
	}
	if sameTier > 1 {
		return repo.WorkloadIssuer{}, oops.E(oops.CodeInvalid, nil, "%q matches %d trusted issuers at the same tier; withdraw the duplicates first", canonical.String(), sameTier)
	}
	return row, nil
}

func (s *Service) AdmitSubject(ctx context.Context, payload *gen.AdmitSubjectPayload) (*gen.AdmittedWorkloadSubjectPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}
	// Issuer and subject trust lets an outside identity obtain agent
	// sessions after the caller's session ends.
	if err := authz.RefuseImpersonatedSession(ctx, "workload identity trust changes"); err != nil {
		return nil, err
	}

	projectID, err := t.requestedTier(payload.ProjectScoped)
	if err != nil {
		return nil, err
	}
	if err := s.requireWritableTier(ctx, projectID); err != nil {
		return nil, err
	}

	agentID, err := uuid.Parse(payload.AgentID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "agent_id is not a valid uuid")
	}

	tags, err := normalizeTags(payload.Tags)
	if err != nil {
		return nil, err
	}

	matchKind, err := workloadidentity.ParseMatchKind(payload.MatchKind)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "match_kind is not a recognised subject match kind")
	}

	canonical, err := issuerurl.ParseHTTPSOnly(payload.Issuer)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "issuer must be an https URL with no query or fragment")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	var issuerRow repo.WorkloadIssuer
	if payload.IssuerID != nil {
		issuerRow, err = s.admissionIssuerByID(ctx, q, t.organizationID, projectID, *payload.IssuerID, canonical)
		if err != nil {
			return nil, err
		}
	} else {
		// Resolve, do not validate: the lookup is tenancy-scoped, so naming an issuer
		// the caller cannot see is impossible rather than guarded. The composite
		// foreign key is the backstop, not the first line.
		//
		// Scoped to the tier being written, not to the selected project. An
		// organization-tier admission that bound itself to a project-tier issuer
		// would be visible to every other project through the admission list's join,
		// and would outlive that project's own view of the issuer.
		var issuers []repo.WorkloadIssuer
		issuers, err = q.FindWorkloadIssuersByIssuer(ctx, repo.FindWorkloadIssuersByIssuerParams{
			OrganizationID: t.organizationID,
			ProjectID:      projectID,
			Issuers:        canonical.MatchCandidates(),
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error resolving workload issuer").LogError(ctx, s.logger)
		}
		if len(issuers) == 0 {
			return nil, oops.E(oops.CodeNotFound, nil, "no trusted issuer matches %q at this tier; register it first", payload.Issuer)
		}
		// The same issuer URL may legitimately be registered at both tiers, and the
		// verification path gives the project row precedence, so follow it rather
		// than asking an operator to withdraw a row that is doing its job.
		//
		// Precedence resolves ACROSS tiers only. Within the winning tier the issuer
		// column is not unique — two rows may share a URL under different names — and
		// picking one would silently decide which jwks_uri verifies this subject and
		// whether wildcards are permitted for it. That stays a refusal.
		candidates := issuers
		projectTier := make([]repo.WorkloadIssuer, 0, len(issuers))
		for _, candidate := range issuers {
			if candidate.ProjectID.Valid {
				projectTier = append(projectTier, candidate)
			}
		}
		if len(projectTier) > 0 {
			candidates = projectTier
		}
		if len(candidates) > 1 {
			return nil, oops.E(oops.CodeInvalid, nil, "%q matches %d trusted issuers at the same tier; withdraw the duplicates first", payload.Issuer, len(candidates))
		}
		issuerRow = candidates[0]
	}

	// The early, legible refusal. The issuer's permission is re-checked on every
	// lookup, which is what makes clearing it revoke rules already written.
	if err := workloadidentity.ValidateSubjectRule(matchKind, payload.Subject, issuerRow.AllowWildcardAdmission); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "subject rule refused: %s", err.Error())
	}

	// Tenancy-scoped for the same reason as the issuer: another organization's
	// agent is a not-found, not a rejected insert.
	agent, err := q.GetOrganizationAgent(ctx, repo.GetOrganizationAgentParams{
		OrganizationID: t.organizationID,
		ID:             agentID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "agent not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent").LogError(ctx, s.logger)
	}

	if err := s.requireSubjectAgentAuthorization(ctx, dbtx, t.organizationID, agent.ID); err != nil {
		return nil, err
	}

	// Held before the children are written, so a concurrent withdrawal of this
	// issuer either happens first — making the insert below a foreign-key failure
	// against a tombstone the caller is told about — or waits and cascades over
	// these rows instead of leaving them behind it.
	if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: t.organizationID,
		ID:             issuerRow.ID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "the issuer was withdrawn while admitting this subject")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error locking the workload issuer").LogError(ctx, s.logger)
	}

	// The selected issuer may have changed while this transaction waited for
	// its lock. Validate the live policy, not the pre-lock snapshot, and a
	// pinned issuer against the rows registered since.
	if payload.IssuerID != nil {
		issuerRow, err = s.admissionIssuerByID(ctx, q, t.organizationID, projectID, issuerRow.ID.String(), canonical)
		if err != nil {
			return nil, err
		}
	} else if issuerRow, err = q.GetWorkloadIssuer(ctx, repo.GetWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      projectID,
		ID:             issuerRow.ID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "the issuer was withdrawn while admitting this subject")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading workload issuer").LogError(ctx, s.logger)
	}
	if err := workloadidentity.ValidateSubjectRule(matchKind, payload.Subject, issuerRow.AllowWildcardAdmission); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "subject rule refused: %s", err.Error())
	}
	if err := s.requireAssignmentConfinedToProject(ctx, q, t.organizationID, projectID, issuerRow.ID, matchKind, payload.Subject); err != nil {
		return nil, err
	}

	admission, err := q.CreateWorkloadAdmission(ctx, repo.CreateWorkloadAdmissionParams{
		OrganizationID:   t.organizationID,
		ProjectID:        projectID,
		WorkloadIssuerID: issuerRow.ID,
		Subject:          payload.Subject,
		MatchKind:        string(matchKind),
		Name:             conv.PtrToPGTextEmpty(payload.Name),
		Tags:             tags,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, oops.E(oops.CodeConflict, err, "that subject is already admitted at this tier")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error admitting workload subject").LogError(ctx, s.logger)
	}

	// Same transaction as the admission: a subject admitted with no agent is
	// refused at the token endpoint for having no agent, so that half-configured
	// state must not be reachable from here.
	if _, err := q.UpsertWorkloadAgentAssignment(ctx, repo.UpsertWorkloadAgentAssignmentParams{
		OrganizationID:   t.organizationID,
		WorkloadIssuerID: issuerRow.ID,
		Subject:          payload.Subject,
		MatchKind:        string(matchKind),
		AgentID:          agent.ID,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error assigning the workload's agent").LogError(ctx, s.logger)
	}

	if err := s.audit.LogWorkloadAdmissionAdmit(ctx, dbtx, audit.LogWorkloadAdmissionAdmitEvent{
		OrganizationID:         t.organizationID,
		ProjectID:              projectID,
		Actor:                  t.actor,
		ActorDisplayName:       t.actorEmail,
		ActorSlug:              nil,
		AdmissionURN:           urn.NewWorkloadAdmission(admission.ID),
		AdmissionDisplayName:   admission.Subject,
		AdmissionSnapshotAfter: workloadadmission.Snapshot(admission, issuerRow, agent.ID.String()),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error recording workload admission").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return &gen.AdmittedWorkloadSubjectPolicy{
		AdmissionID:      new(admission.ID.String()),
		WorkloadIssuerID: new(issuerRow.ID.String()),
		Issuers:          policy.Issuers,
		Admissions:       policy.Admissions,
	}, nil
}

func (s *Service) UpdateSubject(ctx context.Context, payload *gen.UpdateSubjectPayload) (*gen.WorkloadIdentityPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "id is not a valid uuid")
	}

	// Every supplied field is validated before any row is read, so a bad edit is
	// refused the same way whether or not the admission exists.
	var name *string
	if payload.Name != nil {
		normalized, err := normalizeAdmissionName(*payload.Name)
		if err != nil {
			return nil, err
		}
		name = &normalized
	}

	// A nil slice is an omitted field; an empty one clears the tags.
	var tags []string
	if payload.Tags != nil {
		tags, err = normalizeTags(payload.Tags)
		if err != nil {
			return nil, err
		}
	}

	var agentID *uuid.UUID
	if payload.AgentID != nil {
		parsed, err := uuid.Parse(*payload.AgentID)
		if err != nil {
			return nil, oops.E(oops.CodeInvalid, err, "agent_id is not a valid uuid")
		}
		agentID = &parsed
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	// Read once to learn which issuer to lock. Tenancy-scoped, so another
	// organization's or a sibling project's admission is a not-found.
	located, err := q.GetWorkloadAdmission(ctx, repo.GetWorkloadAdmissionParams{
		OrganizationID: t.organizationID,
		ID:             id,
		ProjectID:      t.projectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "admission not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading admission").LogError(ctx, s.logger)
	}
	if err := s.requireWritableTier(ctx, located.ProjectID); err != nil {
		return nil, err
	}

	// Resolved exactly as admission resolves it: another organization's agent
	// is a not-found, not a rejected write.
	var agent *repo.GetOrganizationAgentRow
	if agentID != nil {
		row, err := q.GetOrganizationAgent(ctx, repo.GetOrganizationAgentParams{
			OrganizationID: t.organizationID,
			ID:             *agentID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "agent not found")
			}
			return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent").LogError(ctx, s.logger)
		}
		if err := s.requireSubjectAgentAuthorization(ctx, dbtx, t.organizationID, row.ID); err != nil {
			return nil, err
		}
		agent = &row
	}

	// Every write under this issuer serializes here, so the fields this edit
	// leaves alone are merged from the row as it stands, and a concurrent
	// withdrawal cannot strip the assignment this edit repoints.
	if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: t.organizationID,
		ID:             located.WorkloadIssuerID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "admission not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error locking the workload issuer").LogError(ctx, s.logger)
	}

	// Re-read under the lock: the first read may predate a withdrawal or an edit
	// that committed while this transaction waited.
	existing, err := q.GetWorkloadAdmission(ctx, repo.GetWorkloadAdmissionParams{
		OrganizationID: t.organizationID,
		ID:             id,
		ProjectID:      t.projectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "admission not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading admission").LogError(ctx, s.logger)
	}

	issuerRow, err := q.GetWorkloadIssuer(ctx, repo.GetWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
		ID:             existing.WorkloadIssuerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "the admission's issuer no longer exists")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading the admission's issuer").LogError(ctx, s.logger)
	}

	live, err := q.GetWorkloadAgentAssignmentForSubject(ctx, repo.GetWorkloadAgentAssignmentForSubjectParams{
		OrganizationID:   t.organizationID,
		WorkloadIssuerID: existing.WorkloadIssuerID,
		MatchKind:        existing.MatchKind,
		Subject:          existing.Subject,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error reading the workload's agent assignment").LogError(ctx, s.logger)
	}

	agentBefore := ""
	if len(live) > 0 {
		agentBefore = live[0].AgentID.String()
	}
	agentAfter := agentBefore

	if agent != nil {
		matchKind, err := workloadidentity.ParseMatchKind(existing.MatchKind)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error reading the admission's match kind").LogError(ctx, s.logger)
		}
		if err := s.requireAssignmentConfinedToProject(ctx, q, t.organizationID, existing.ProjectID, existing.WorkloadIssuerID, matchKind, existing.Subject); err != nil {
			return nil, err
		}
	}

	params := repo.UpdateWorkloadAdmissionParams{
		Name:           existing.Name,
		Tags:           conv.DefaultSlice(existing.Tags, []string{}),
		OrganizationID: t.organizationID,
		ID:             id,
		ProjectID:      t.projectID,
	}
	if name != nil {
		params.Name = conv.ToPGTextEmpty(*name)
	}
	if tags != nil {
		params.Tags = tags
	}

	updated, err := q.UpdateWorkloadAdmission(ctx, params)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error updating the admitted subject").LogError(ctx, s.logger)
	}

	if agent != nil {
		// Repointed in place, in the same transaction as the admission, so the
		// workload is never without an agent. The assignment is keyed on the
		// (issuer, match_kind, subject) tuple rather than on this admission, so an
		// admission of the same subject at the other tier follows it too.
		if _, err := q.UpsertWorkloadAgentAssignment(ctx, repo.UpsertWorkloadAgentAssignmentParams{
			OrganizationID:   t.organizationID,
			WorkloadIssuerID: existing.WorkloadIssuerID,
			Subject:          existing.Subject,
			MatchKind:        existing.MatchKind,
			AgentID:          agent.ID,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error reassigning the workload's agent").LogError(ctx, s.logger)
		}
		agentAfter = agent.ID.String()
	}

	if err := s.audit.LogWorkloadAdmissionUpdate(ctx, dbtx, audit.LogWorkloadAdmissionUpdateEvent{
		OrganizationID:          t.organizationID,
		ProjectID:               updated.ProjectID,
		Actor:                   t.actor,
		ActorDisplayName:        t.actorEmail,
		ActorSlug:               nil,
		AdmissionURN:            urn.NewWorkloadAdmission(updated.ID),
		AdmissionDisplayName:    updated.Subject,
		AdmissionSnapshotBefore: workloadadmission.Snapshot(existing, issuerRow, agentBefore),
		AdmissionSnapshotAfter:  workloadadmission.Snapshot(updated, issuerRow, agentAfter),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error recording workload admission update").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return policy, nil
}

func (s *Service) WithdrawSubject(ctx context.Context, payload *gen.WithdrawSubjectPayload) (*gen.WithdrawnWorkloadSubjectPolicy, error) {
	t, err := s.resolve(ctx, authz.WorkloadCollection.Write, payload.ProjectSlugInput)
	if err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "id is not a valid uuid")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	q := repo.New(dbtx)

	existing, err := q.GetWorkloadAdmission(ctx, repo.GetWorkloadAdmissionParams{
		OrganizationID: t.organizationID,
		ID:             id,
		ProjectID:      t.projectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "admission not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading admission").LogError(ctx, s.logger)
	}
	if err := s.requireWritableTier(ctx, existing.ProjectID); err != nil {
		return nil, err
	}

	issuerRow, err := q.GetWorkloadIssuer(ctx, repo.GetWorkloadIssuerParams{
		OrganizationID: t.organizationID,
		ProjectID:      t.projectID,
		ID:             existing.WorkloadIssuerID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "the admission's issuer no longer exists")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error reading the admission's issuer").LogError(ctx, s.logger)
	}

	// Every write under this issuer serializes here, before any child row is read
	// or written: a concurrent withdrawal of the other tier, and a concurrent
	// admit that would otherwise insert a tier after this one counted none
	// remaining and then lose its agent to the delete below.
	if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: t.organizationID,
		ID:             existing.WorkloadIssuerID,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error locking the workload issuer").LogError(ctx, s.logger)
	}

	// What follows from the withdrawal — the tuple's agent assignment and device
	// key once no tier admits it, and the audit entry — is shared with agent
	// deletion, which withdraws the same rules.
	withdrawn, err := workloadadmission.Withdraw(ctx, dbtx, s.audit, workloadadmission.Actor{Principal: t.actor, DisplayName: t.actorEmail}, issuerRow, repo.SoftDeleteWorkloadAdmissionParams{
		OrganizationID: t.organizationID,
		ID:             id,
		ProjectID:      t.projectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error withdrawing the admitted subject").LogError(ctx, s.logger)
	}

	policy, err := s.loadPolicy(ctx, dbtx, t)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, s.logger)
	}

	return &gen.WithdrawnWorkloadSubjectPolicy{
		WithdrawnTier: workloadadmission.Tier(withdrawn.ProjectID),
		Issuers:       policy.Issuers,
		Admissions:    policy.Admissions,
	}, nil
}

// isUniqueViolation reports a partial unique index rejecting a duplicate, which
// on these tables is always an operator re-entering something that already
// exists rather than a fault.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}

// sameRules reports whether the withdrawn admissions, each with its assigned
// agent, are exactly the expected admission_id:agent_id set.
func sameRules(expected map[string]struct{}, withdrawn []repo.WorkloadIdentityAdmission, agentBySubject map[string]uuid.UUID) bool {
	if len(withdrawn) != len(expected) {
		return false
	}
	for _, admission := range withdrawn {
		agent := ""
		if id, ok := agentBySubject[admission.MatchKind+"\x00"+admission.Subject]; ok {
			agent = id.String()
		}
		if _, ok := expected[admission.ID.String()+":"+agent]; !ok {
			return false
		}
	}
	return true
}
