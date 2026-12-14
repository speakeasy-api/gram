package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/trace"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	chrepo "github.com/speakeasy-api/gram/server/internal/authz/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/database"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	// AccessRequestTTL is how long a request waits for a decision before it
	// lapses.
	AccessRequestTTL = 24 * time.Hour

	// maxAccessRequests bounds one list of requests.
	maxAccessRequests = 200

	// openChallengeLookback is how far before a request was made its
	// approval looks for the requester's denials to resolve.
	openChallengeLookback = 7 * 24 * time.Hour
	// maxResolvedChallenges bounds the denials one approval resolves.
	maxResolvedChallenges = 50
	// openChallengePageSize and openChallengePages bound how many of the
	// requester's denials an approval reads while looking for open ones.
	openChallengePageSize = 100
	openChallengePages    = 5

	AccessRequestStatusPending   = "pending"
	AccessRequestStatusApproved  = "approved"
	AccessRequestStatusDenied    = "denied"
	AccessRequestStatusExpired   = "expired"
	AccessRequestStatusWithdrawn = "withdrawn"

	// AccessRequestWildcardLabel labels an access request whose selector covers
	// every resource of its kind.
	AccessRequestWildcardLabel = "Every resource"
)

// accessRequestStatuses are the statuses a request can be listed by.
var accessRequestStatuses = []string{AccessRequestStatusPending, AccessRequestStatusApproved, AccessRequestStatusDenied, AccessRequestStatusExpired, AccessRequestStatusWithdrawn}

// AccessRequestDecidedVia names where a decision on an access request came
// from.
type AccessRequestDecidedVia string

const (
	AccessRequestDecidedViaDashboard AccessRequestDecidedVia = "dashboard"
	AccessRequestDecidedViaSlack     AccessRequestDecidedVia = "slack"
)

var (
	// ErrAccessRequestNotFound reports a request that does not exist in the
	// organization.
	ErrAccessRequestNotFound = errors.New("access request not found")
	// ErrAccessRequestNotPending reports a request that was already decided,
	// withdrawn or has lapsed.
	ErrAccessRequestNotPending = errors.New("access request is no longer pending")
	// ErrAccessRequestSelfDecision reports a requester deciding their own
	// request.
	ErrAccessRequestSelfDecision = errors.New("the requester cannot decide their own access request")
	// ErrAccessRequestNotAdmin reports a decider who is not an organization
	// administrator.
	ErrAccessRequestNotAdmin = errors.New("only organization administrators can decide access requests")
)

// WithFeatures sets the feature flag provider that gates access requests.
// Without one, access requests stay off and requestAccess only emails
// administrators.
func (s *Service) WithFeatures(features feature.Provider) *Service {
	s.features = features
	return s
}

// AccessRequestsEnabled reports whether the access requests rollout is on for
// the organization. It fails closed.
func (s *Service) AccessRequestsEnabled(ctx context.Context, organizationID, organizationSlug string) bool {
	if s.features == nil {
		return false
	}
	evaluation, err := feature.EvaluateFlag(ctx, s.features, feature.FlagAccessRequests, organizationID, feature.OrgProjectGroups(organizationSlug, ""))
	if err != nil {
		s.logger.WarnContext(ctx, "evaluate access requests flag", attr.SlogOrganizationID(organizationID), attr.SlogError(err))
	}
	return evaluation == feature.EvaluationEnabled
}

// storedAccessRequest is the request requestAccess recorded, and whether it is
// new or the requester's existing pending request for the same access.
type storedAccessRequest struct {
	view    *gen.AccessRequest
	created bool
}

// recordAccessRequest stores a pending request for a caller who acts for a
// member when the rollout is on for the organization. It returns nil when the
// rollout is off. A scope that cannot be given temporarily is refused, since
// an approval could not grant it.
//
// fromDevice indicates the caller authenticated through the device agent
// rather than an HTTP session, so project visibility checks load the member's
// live grants from the database.
func (s *Service) recordAccessRequest(ctx context.Context, ac *contextvalues.AuthContext, orgName string, payload *gen.RequestAccessPayload, fromDevice bool) (*storedAccessRequest, error) {
	if !s.AccessRequestsEnabled(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug) {
		return nil, nil
	}
	logger := s.logger.With(attr.SlogOrganizationID(ac.ActiveOrganizationID), attr.SlogUserID(ac.UserID))

	scope := authz.Scope(payload.Scope)
	if err := ValidateTemporaryGrantScope(scope); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s cannot be requested; ask an organization administrator to assign it", payload.Scope).LogError(ctx, logger)
	}

	canReadTargets := s.contextReadChecker(ctx)
	if fromDevice {
		if scope == authz.ScopeMCPConnect {
			// RequestAccessFromDevice is only called after the device agent has
			// verified the member was delivered this exact MCP server. Its
			// label is the server's own name, slug or id, which the device
			// agent already shows the member.
			canReadTargets = allowAllReadChecker()
		} else {
			canReadTargets = userReadChecker(ac.ActiveOrganizationID, ac.UserID)
		}
	}
	// The stored label is the target's own name for every reader; views apply
	// each reader's read check before showing it.
	resourceID, resourceName, err := resolveAccessRequestResource(ctx, s.db, ac.ActiveOrganizationID, orgName, scope, conv.PtrValOr(payload.ResourceID, ""), allowAllReadChecker(), true)
	if err != nil {
		var shareable *oops.ShareableError
		if !errors.As(err, &shareable) || shareable.Code == oops.CodeUnexpected {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve access request resource").LogError(ctx, logger)
		}
		return nil, err
	}
	selector := authz.NewSelector(scope, resourceID)
	if err := authz.ValidateSelector(scope, selector); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid resource: %s", err.Error()).LogWarn(ctx, logger)
	}
	selectorJSON, err := json.Marshal(selector)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "marshal selector").LogError(ctx, logger)
	}
	now := time.Now()
	duration, until, err := RequestedAccessWindow(payload.Duration, payload.RequestedUntil, now)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, logger)
	}
	requestedSeconds, requestedUntil := requestedWindowColumns(duration, until)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	if err := queries.ExpireLapsedAccessRequest(ctx, repo.ExpireLapsedAccessRequestParams{
		ResourceName:    conv.ToPGTextEmpty(resourceName),
		OrganizationID:  ac.ActiveOrganizationID,
		RequesterUserID: ac.UserID,
		Scope:           string(scope),
		Selector:        selectorJSON,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "expire lapsed access request").LogError(ctx, logger)
	}

	inserted, err := queries.InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:           ac.ActiveOrganizationID,
		RequesterUserID:          ac.UserID,
		Scope:                    string(scope),
		Selector:                 selectorJSON,
		ResourceName:             conv.ToPGTextEmpty(resourceName),
		Message:                  conv.PtrToPGTextEmpty(trimmedPtr(payload.Message)),
		ChallengeIds:             []string{},
		RequestedDurationSeconds: requestedSeconds,
		RequestedUntil:           requestedUntil,
		ExpiresAt:                pgtype.Timestamptz{Time: now.Add(AccessRequestTTL), InfinityModifier: pgtype.Finite, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Asking again while a request is pending returns that request, so
		// administrators are not notified twice.
		existing, err := queries.GetPendingAccessRequest(ctx, repo.GetPendingAccessRequestParams{
			OrganizationID:  ac.ActiveOrganizationID,
			RequesterUserID: ac.UserID,
			Scope:           string(scope),
			Selector:        selectorJSON,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "get pending access request").LogError(ctx, logger)
		}
		view, err := s.accessRequestView(ctx, dbtx, existing, noGrantExpiry, canReadTargets)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
		}
		if err := dbtx.Commit(ctx); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "commit access request").LogError(ctx, logger)
		}
		return &storedAccessRequest{view: view, created: false}, nil
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "store access request").LogError(ctx, logger)
	}

	view, err := s.accessRequestView(ctx, dbtx, inserted, noGrantExpiry, canReadTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}
	if err := s.audit.LogAccessRequestCreate(ctx, dbtx, audit.LogAccessRequestCreateEvent{
		OrganizationID:             ac.ActiveOrganizationID,
		Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:           ac.Email,
		ActorSlug:                  nil,
		AccessRequestURN:           urn.NewAccessRequest(inserted.ID),
		AccessRequestSnapshotAfter: auditAccessRequestSnapshot(view),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log access request").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit access request").LogError(ctx, logger)
	}
	return &storedAccessRequest{view: view, created: true}, nil
}

type accessRequestLookupKind int

const (
	accessRequestLookupNone accessRequestLookupKind = iota
	accessRequestLookupOrg
	accessRequestLookupProject
	accessRequestLookupMCPServer
	accessRequestLookupMCPResource
	accessRequestLookupEnvironment
	accessRequestLookupSkill
	accessRequestLookupAssistant
	accessRequestLookupChat
	accessRequestLookupAgent
)

func accessRequestLookupKindForScope(scope authz.Scope) accessRequestLookupKind {
	switch authz.ResourceKindForScope(scope) {
	case authz.ResourceKindOrg, authz.ResourceKindWorkload:
		return accessRequestLookupOrg
	case authz.ResourceKindProject:
		return accessRequestLookupProject
	case authz.ResourceKindMCP:
		if scope == authz.ScopeMCPConnect {
			return accessRequestLookupMCPServer
		}
		return accessRequestLookupMCPResource
	case authz.ResourceKindEnvironment:
		return accessRequestLookupEnvironment
	case authz.ResourceKindSkill:
		return accessRequestLookupSkill
	case authz.ResourceKindAssistant:
		return accessRequestLookupAssistant
	case authz.ResourceKindChat:
		return accessRequestLookupChat
	case authz.ResourceKindAgent:
		return accessRequestLookupAgent
	default:
		return accessRequestLookupNone
	}
}

type accessRequestTargetKey struct {
	kind accessRequestLookupKind
	id   string
}

type resolvedAccessRequestTarget struct {
	canonicalID string
	grantID     string
	name        string
	projectID   string
	isProject   bool
}

// accessRequestReadRequirement represents the authorization requirement for a
// viewer to see a resolved target's display name. A single check is evaluated
// directly; multiple checks represent authz.Either alternatives.
type accessRequestReadRequirement struct {
	alternatives []authz.Check
}

func singleReadRequirement(check authz.Check) accessRequestReadRequirement {
	return accessRequestReadRequirement{alternatives: []authz.Check{check}}
}

// accessRequestTargetReadCheck returns the authorization requirement for a
// viewer to see target's display name rather than its concrete resource ID.
func accessRequestTargetReadCheck(kind accessRequestLookupKind, id string, target resolvedAccessRequestTarget) (accessRequestReadRequirement, bool) {
	if target.isProject {
		return singleReadRequirement(authz.Project(authz.ProjectIDFrom(id)).Read()), true
	}
	switch kind {
	case accessRequestLookupMCPServer, accessRequestLookupMCPResource:
		grantID := target.grantID
		if grantID == "" {
			grantID = id
		}
		return singleReadRequirement(authz.MCPServer(authz.MCPServerIDFrom(grantID), authz.ProjectIDFrom(target.projectID)).Read()), true
	case accessRequestLookupEnvironment:
		return singleReadRequirement(authz.Project(authz.ProjectIDFrom(target.projectID)).Read()), true
	case accessRequestLookupSkill:
		return accessRequestReadRequirement{
			alternatives: []authz.Check{
				authz.Skills(authz.ProjectIDFrom(target.projectID)).Read(),
				authz.Skill(authz.SkillIDFrom(id)).Read(),
			},
		}, true
	case accessRequestLookupAssistant:
		return singleReadRequirement(authz.Assistant(authz.AssistantIDFrom(id), authz.ProjectIDFrom(target.projectID)).Read()), true
	case accessRequestLookupNone,
		accessRequestLookupOrg,
		accessRequestLookupProject,
		accessRequestLookupChat,
		accessRequestLookupAgent:
		return accessRequestReadRequirement{alternatives: nil}, false
	default:
		return accessRequestReadRequirement{alternatives: nil}, false
	}
}

func allowAllReadChecker() accessRequestReadChecker {
	return func(_ context.Context, _ database.DBTX, reqs []accessRequestReadRequirement) ([]bool, error) {
		allowed := make([]bool, len(reqs))
		for i := range allowed {
			allowed[i] = true
		}
		return allowed, nil
	}
}

type accessRequestReadChecker func(ctx context.Context, db database.DBTX, reqs []accessRequestReadRequirement) ([]bool, error)

func (s *Service) contextReadChecker(authzCtx context.Context) accessRequestReadChecker {
	return func(_ context.Context, _ database.DBTX, reqs []accessRequestReadRequirement) ([]bool, error) {
		allowed := make([]bool, len(reqs))
		if len(reqs) == 0 {
			return allowed, nil
		}
		checks := make([]authz.Check, 0, len(reqs))
		for _, req := range reqs {
			if len(req.alternatives) == 1 {
				checks = append(checks, req.alternatives[0])
			} else {
				checks = append(checks, authz.Either(req.alternatives...))
			}
		}
		decision, err := s.authz.Decide(authz.WithoutChallenges(authzCtx), checks...)
		if err != nil {
			return nil, fmt.Errorf("check access request target read: %w", err)
		}
		for i := range checks {
			if i < len(decision.Each) {
				allowed[i] = decision.Each[i].Allowed
			}
		}
		return allowed, nil
	}
}

func userReadChecker(organizationID, userID string) accessRequestReadChecker {
	return func(ctx context.Context, db database.DBTX, reqs []accessRequestReadRequirement) ([]bool, error) {
		allowed := make([]bool, len(reqs))
		if userID == "" || len(reqs) == 0 {
			return allowed, nil
		}
		principals, err := authz.ResolveUserPrincipals(ctx, db, organizationID, userID)
		if err != nil {
			return nil, fmt.Errorf("resolve principals for target read: %w", err)
		}
		grants, err := authz.LoadGrants(ctx, db, organizationID, principals)
		if err != nil {
			return nil, fmt.Errorf("load grants for target read: %w", err)
		}
		for i, req := range reqs {
			ok, err := authorizeReadRequirement(grants, req)
			if err != nil {
				return nil, fmt.Errorf("evaluate target read: %w", err)
			}
			allowed[i] = ok
		}
		return allowed, nil
	}
}

// authorizeReadRequirement evaluates a single check or an authz.Either pair
// against already-loaded grants using flat authz.GrantsAuthorize calls,
// preserving exclusion semantics without modifying shared authz.GrantsAuthorize.
func authorizeReadRequirement(grants []authz.Grant, req accessRequestReadRequirement) (bool, error) {
	if len(req.alternatives) == 0 {
		return false, nil
	}
	if len(req.alternatives) == 1 {
		ok, err := authz.GrantsAuthorize(grants, req.alternatives[0])
		if err != nil {
			return false, fmt.Errorf("authorize target read: %w", err)
		}
		return ok, nil
	}
	anyAllowed := false
	for _, alt := range req.alternatives {
		ok, err := authz.GrantsAuthorize(grants, alt)
		if err != nil {
			return false, fmt.Errorf("authorize target read alternative: %w", err)
		}
		if !ok && alt.Scope == authz.ScopeSkillRead && hasSkillReadBlock(grants, alt.ResourceID) {
			return false, nil
		}
		anyAllowed = anyAllowed || ok
	}
	return anyAllowed, nil
}

func hasSkillReadBlock(grants []authz.Grant, resourceID string) bool {
	for _, grant := range grants {
		if grant.Scope != authz.ScopeSkillBlockedRead {
			continue
		}
		blockedID := grant.Selector[authz.SelectorKeyResourceID]
		if blockedID == authz.WildcardResource || blockedID == resourceID {
			return true
		}
	}
	return false
}

// AccessRequestResourceLabel derives the display label for an access request
// from its selector and status for viewerUserID. Wildcard selectors always
// render as AccessRequestWildcardLabel. Completed rows render from their
// persisted snapshot after verifying the viewer holds read permission for the
// target (falling back to the concrete selector ID when visibility cannot be
// established or is denied). Pending rows (including expired-in-place rows
// whose DB status is still pending) resolve live against tenant resources and
// fall back to the concrete selector ID rather than unverified stored text.
func AccessRequestResourceLabel(ctx context.Context, db database.DBTX, organizationID string, scope authz.Scope, selector authz.Selector, rowStatus string, storedName pgtype.Text, viewerUserID string) (string, error) {
	resourceID := strings.TrimSpace(selector[authz.SelectorKeyResourceID])
	if resourceID == "" || resourceID == authz.WildcardResource {
		return AccessRequestWildcardLabel, nil
	}
	checker := userReadChecker(organizationID, viewerUserID)
	if rowStatus != AccessRequestStatusPending {
		return completedAccessRequestResourceLabel(ctx, db, organizationID, scope, resourceID, storedName, checker)
	}
	_, resolved, err := resolveAccessRequestResource(ctx, db, organizationID, "", scope, resourceID, checker, false)
	if err == nil {
		return resolved, nil
	}
	var shareable *oops.ShareableError
	if errors.As(err, &shareable) && (shareable.Code == oops.CodeNotFound || shareable.Code == oops.CodeBadRequest) {
		return resourceID, nil
	}
	return "", fmt.Errorf("resolve access request resource label: %w", err)
}

// storedAccessRequestLabel is the label stored with a request when it is
// decided or withdrawn: the target's own name resolved on the server, the same
// for every reader, or the target's id when it does not resolve. Views show
// it only to a reader whose read check on the target passes.
func storedAccessRequestLabel(ctx context.Context, db database.DBTX, organizationID string, row repo.AccessRequest) (string, error) {
	selector, err := authz.SelectorFromRow(row.Selector)
	if err != nil {
		return "", fmt.Errorf("read access request selector: %w", err)
	}
	resourceID := strings.TrimSpace(selector[authz.SelectorKeyResourceID])
	if resourceID == "" || resourceID == authz.WildcardResource {
		return AccessRequestWildcardLabel, nil
	}
	_, label, err := resolveAccessRequestResource(ctx, db, organizationID, "", authz.Scope(row.Scope), resourceID, allowAllReadChecker(), false)
	if err == nil {
		return label, nil
	}
	var shareable *oops.ShareableError
	if errors.As(err, &shareable) && (shareable.Code == oops.CodeNotFound || shareable.Code == oops.CodeBadRequest) {
		return resourceID, nil
	}
	return "", fmt.Errorf("resolve stored access request label: %w", err)
}

func completedAccessRequestResourceLabel(ctx context.Context, db database.DBTX, organizationID string, scope authz.Scope, resourceID string, storedName pgtype.Text, canReadTargets accessRequestReadChecker) (string, error) {
	snapshot := strings.TrimSpace(storedName.String)
	kind := accessRequestLookupKindForScope(scope)
	// An mcp:connect endpoint is named by its own live label, so a blank
	// stored label does not matter for it.
	if (!storedName.Valid || snapshot == "") && kind != accessRequestLookupMCPServer {
		return resourceID, nil
	}
	switch kind {
	case accessRequestLookupOrg:
		if resourceID == organizationID {
			return snapshot, nil
		}
		return resourceID, nil
	case accessRequestLookupProject:
		if canReadTargets == nil {
			return resourceID, nil
		}
		allowed, err := canReadTargets(ctx, db, []accessRequestReadRequirement{singleReadRequirement(authz.Project(authz.ProjectIDFrom(resourceID)).Read())})
		if err != nil {
			return "", fmt.Errorf("check completed project label read: %w", err)
		}
		if len(allowed) > 0 && allowed[0] {
			return snapshot, nil
		}
		return resourceID, nil
	case accessRequestLookupChat, accessRequestLookupAgent:
		if resourceID == organizationID {
			return snapshot, nil
		}
		if kind == accessRequestLookupAgent {
			return resourceID, nil
		}
		// Chat requests may target a project collection; authorize project:read
		// only when the ID resolves to a live project in the organization.
		byKind := make(map[accessRequestLookupKind][]string, 1)
		byKind[kind] = []string{resourceID}
		resolved, err := batchResolveAccessRequestTargets(ctx, db, organizationID, "", byKind)
		if err != nil {
			return "", err
		}
		lookupID := canonicalUUIDString(resourceID)
		target, ok := resolved[accessRequestTargetKey{kind: kind, id: lookupID}]
		if !ok || !target.isProject || canReadTargets == nil {
			return resourceID, nil
		}
		allowed, err := canReadTargets(ctx, db, []accessRequestReadRequirement{singleReadRequirement(authz.Project(authz.ProjectIDFrom(lookupID)).Read())})
		if err != nil {
			return "", err
		}
		if len(allowed) > 0 && allowed[0] {
			return snapshot, nil
		}
		return resourceID, nil
	case accessRequestLookupMCPServer,
		accessRequestLookupMCPResource,
		accessRequestLookupEnvironment,
		accessRequestLookupSkill,
		accessRequestLookupAssistant:
		byKind := make(map[accessRequestLookupKind][]string, 1)
		byKind[kind] = []string{resourceID}
		resolved, err := batchResolveAccessRequestTargets(ctx, db, organizationID, "", byKind)
		if err != nil {
			return "", err
		}
		lookupID := canonicalUUIDString(resourceID)
		target, ok := resolved[accessRequestTargetKey{kind: kind, id: lookupID}]
		if !ok {
			return resourceID, nil
		}
		req, needsRead := accessRequestTargetReadCheck(kind, lookupID, target)
		if needsRead {
			if canReadTargets == nil {
				return resourceID, nil
			}
			allowed, err := canReadTargets(ctx, db, []accessRequestReadRequirement{req})
			if err != nil {
				return "", err
			}
			if len(allowed) == 0 || !allowed[0] {
				return resourceID, nil
			}
		}
		if kind == accessRequestLookupMCPServer {
			return target.name, nil
		}
		return snapshot, nil
	case accessRequestLookupNone:
		return resourceID, nil
	default:
		return resourceID, nil
	}
}

func canonicalUUIDString(resourceID string) string {
	if parsed, err := uuid.Parse(resourceID); err == nil && parsed != uuid.Nil {
		return parsed.String()
	}
	return resourceID
}

// resolveAccessRequestResource validates rawResourceID inside organizationID
// for scope and returns the canonical selector resource ID together with the
// server-derived display label. An empty or wildcard ID covers every resource
// of the scope's kind and receives AccessRequestWildcardLabel. filing applies
// the rules a new request's target must meet (checkAccessRequestTarget);
// labelling an existing request leaves them out, so a request filed under
// other rules keeps its target's name.
func resolveAccessRequestResource(ctx context.Context, db database.DBTX, organizationID, orgName string, scope authz.Scope, rawResourceID string, canReadTargets accessRequestReadChecker, filing bool) (string, string, error) {
	resourceID := strings.TrimSpace(rawResourceID)
	if resourceID == "" || resourceID == authz.WildcardResource {
		return authz.WildcardResource, AccessRequestWildcardLabel, nil
	}

	kind := accessRequestLookupKindForScope(scope)
	if kind == accessRequestLookupNone {
		return "", "", oops.E(oops.CodeBadRequest, nil, "unsupported resource kind")
	}

	canonicalID := resourceID
	switch kind {
	case accessRequestLookupOrg:
		if resourceID != organizationID {
			return "", "", oops.E(oops.CodeNotFound, nil, "resource not found")
		}
	case accessRequestLookupChat, accessRequestLookupAgent:
		if resourceID != organizationID {
			parsed, err := parseAccessRequestUUID(resourceID)
			if err != nil {
				return "", "", err
			}
			canonicalID = parsed.String()
		}
	default:
		parsed, err := parseAccessRequestUUID(resourceID)
		if err != nil {
			return "", "", err
		}
		canonicalID = parsed.String()
	}

	byKind := make(map[accessRequestLookupKind][]string, 1)
	byKind[kind] = []string{canonicalID}
	resolved, err := batchResolveAccessRequestTargets(ctx, db, organizationID, orgName, byKind)
	if err != nil {
		return "", "", err
	}
	target, ok := resolved[accessRequestTargetKey{kind: kind, id: canonicalID}]
	if !ok {
		return "", "", oops.E(oops.CodeNotFound, nil, "resource not found")
	}
	if filing {
		if err := checkAccessRequestTarget(scope, target); err != nil {
			return "", "", err
		}
	}
	if kind == accessRequestLookupMCPResource && target.canonicalID != "" {
		canonicalID = target.canonicalID
	}
	label := target.name
	if req, needsCheck := accessRequestTargetReadCheck(kind, canonicalID, target); needsCheck {
		label = canonicalID
		if canReadTargets != nil {
			allowed, err := canReadTargets(ctx, db, []accessRequestReadRequirement{req})
			if err != nil {
				return "", "", err
			}
			if len(allowed) > 0 && allowed[0] {
				label = target.name
			}
		}
	}
	return canonicalID, label, nil
}

// skillWriteSkillTargetError refuses a skill:write request that names one
// skill: skill writes check the permission on the project's skills, so a grant
// on one skill would open nothing.
func skillWriteSkillTargetError() error {
	return oops.E(oops.CodeBadRequest, nil, "skill:write access requests must target a project or every resource")
}

// checkAccessRequestTarget refuses a concrete target whose grant the routes
// that check scope would not accept: skill:write is requested on a project,
// never on one skill.
func checkAccessRequestTarget(scope authz.Scope, target resolvedAccessRequestTarget) error {
	if scope == authz.ScopeSkillWrite && !target.isProject {
		return skillWriteSkillTargetError()
	}
	return nil
}

func parseAccessRequestUUID(resourceID string) (uuid.UUID, error) {
	parsed, err := uuid.Parse(resourceID)
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, err, "resource id is not a valid identifier")
	}
	if parsed == uuid.Nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, nil, "resource id must name a resource")
	}
	return parsed, nil
}

// batchResolveAccessRequestTargets resolves concrete resource IDs inside one
// organization with at most one database query per lookup kind.
func batchResolveAccessRequestTargets(ctx context.Context, db database.DBTX, organizationID, orgName string, byKind map[accessRequestLookupKind][]string) (map[accessRequestTargetKey]resolvedAccessRequestTarget, error) {
	out := make(map[accessRequestTargetKey]resolvedAccessRequestTarget)
	if len(byKind) == 0 {
		return out, nil
	}

	needsOrgName := false
	for kind, ids := range byKind {
		if kind == accessRequestLookupOrg || kind == accessRequestLookupChat || kind == accessRequestLookupAgent {
			if slices.Contains(ids, organizationID) {
				needsOrgName = true
				break
			}
		}
	}
	var resolvedOrgName string
	if needsOrgName {
		name, err := resolveAccessRequestOrgName(ctx, db, organizationID, orgName)
		if err != nil {
			var shareable *oops.ShareableError
			if !errors.As(err, &shareable) || shareable.Code != oops.CodeNotFound {
				return nil, err
			}
		} else {
			resolvedOrgName = name
		}
	}

	queries := repo.New(db)
	for kind, rawIDs := range byKind {
		if kind == accessRequestLookupOrg || kind == accessRequestLookupChat || kind == accessRequestLookupAgent {
			if resolvedOrgName != "" && slices.Contains(rawIDs, organizationID) {
				out[accessRequestTargetKey{kind: kind, id: organizationID}] = resolvedAccessRequestTarget{
					canonicalID: organizationID,
					grantID:     organizationID,
					name:        resolvedOrgName,
					projectID:   "",
					isProject:   false,
				}
			}
		}
		if kind == accessRequestLookupOrg {
			continue
		}

		uuids := dedupeValidUUIDs(rawIDs)
		if len(uuids) == 0 {
			continue
		}
		switch kind {
		case accessRequestLookupNone, accessRequestLookupOrg:
			continue
		case accessRequestLookupProject:
			rows, err := queries.FindAccessRequestProjectNames(ctx, repo.FindAccessRequestProjectNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request projects: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   row.ID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupMCPServer:
			rows, err := queries.FindAccessRequestMCPServerNames(ctx, repo.FindAccessRequestMCPServerNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request mcp servers: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.GrantID,
					name:        row.Name,
					projectID:   row.ProjectID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupMCPResource:
			rows, err := queries.FindAccessRequestMCPResourceNames(ctx, repo.FindAccessRequestMCPResourceNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request mcp resources: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.CanonicalID,
					grantID:     row.CanonicalID,
					name:        row.Name,
					projectID:   row.ProjectID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupEnvironment:
			rows, err := queries.FindAccessRequestEnvironmentNames(ctx, repo.FindAccessRequestEnvironmentNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request environments: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   row.ProjectID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupSkill:
			rows, err := queries.FindAccessRequestSkillNames(ctx, repo.FindAccessRequestSkillNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request skills: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   row.ProjectID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupAssistant:
			rows, err := queries.FindAccessRequestAssistantNames(ctx, repo.FindAccessRequestAssistantNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request assistants: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   row.ProjectID,
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupChat:
			rows, err := queries.FindAccessRequestChatNames(ctx, repo.FindAccessRequestChatNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request chats: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   "",
					isProject:   row.IsProject,
				}
			}
		case accessRequestLookupAgent:
			rows, err := queries.FindAccessRequestAgentNames(ctx, repo.FindAccessRequestAgentNamesParams{OrganizationID: organizationID, ResourceIds: uuids})
			if err != nil {
				return nil, fmt.Errorf("resolve access request agents: %w", err)
			}
			for _, row := range rows {
				out[accessRequestTargetKey{kind: kind, id: row.ID}] = resolvedAccessRequestTarget{
					canonicalID: row.ID,
					grantID:     row.ID,
					name:        row.Name,
					projectID:   "",
					isProject:   row.IsProject,
				}
			}
		}
	}
	return out, nil
}

func dedupeValidUUIDs(rawIDs []string) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(rawIDs))
	out := make([]uuid.UUID, 0, len(rawIDs))
	for _, raw := range rawIDs {
		parsed, err := uuid.Parse(raw)
		if err != nil || parsed == uuid.Nil {
			continue
		}
		if _, dup := seen[parsed]; dup {
			continue
		}
		seen[parsed] = struct{}{}
		out = append(out, parsed)
	}
	return out
}

func resolveAccessRequestOrgName(ctx context.Context, db database.DBTX, organizationID, orgName string) (string, error) {
	if trimmed := strings.TrimSpace(orgName); trimmed != "" {
		return trimmed, nil
	}
	org, err := orgrepo.New(db).GetOrganizationMetadata(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", oops.E(oops.CodeNotFound, err, "resource not found")
	case err != nil:
		return "", fmt.Errorf("get organization metadata: %w", err)
	}
	return org.Name, nil
}

func validateApprovedAccessRequestSelector(ctx context.Context, db database.DBTX, organizationID string, scope authz.Scope, selector authz.Selector) error {
	resourceID := strings.TrimSpace(selector[authz.SelectorKeyResourceID])
	if resourceID == "" || resourceID == authz.WildcardResource {
		return nil
	}
	if authz.ResourceKindForScope(scope) == authz.ResourceKindWorkload && resourceID != organizationID {
		return oops.E(oops.CodeBadRequest, nil, "workload access requests must target the organization or every resource")
	}
	if scope == authz.ScopeMCPConnect {
		if parsed, err := uuid.Parse(resourceID); err == nil && parsed != uuid.Nil {
			projects, err := repo.New(db).FindAccessRequestProjectNames(ctx, repo.FindAccessRequestProjectNamesParams{
				OrganizationID: organizationID,
				ResourceIds:    []uuid.UUID{parsed},
			})
			if err != nil {
				return fmt.Errorf("check mcp connect selector project: %w", err)
			}
			if len(projects) > 0 {
				return oops.E(oops.CodeBadRequest, nil, "mcp:connect access requests must target an MCP server, toolset, gateway, or every resource")
			}
		}
	}
	if scope == authz.ScopeMCPRead || scope == authz.ScopeMCPWrite {
		// A concrete MCP management approval needs a live server, toolset,
		// gateway or project in the organization: a grant on anything else
		// opens no management route.
		parsed, err := uuid.Parse(resourceID)
		if err != nil || parsed == uuid.Nil {
			return oops.E(oops.CodeBadRequest, nil, "MCP management access requests must target an MCP server, toolset, gateway, project, or every resource")
		}
		rows, err := repo.New(db).FindAccessRequestMCPResourceNames(ctx, repo.FindAccessRequestMCPResourceNamesParams{
			OrganizationID: organizationID,
			ResourceIds:    []uuid.UUID{parsed},
		})
		if err != nil {
			return fmt.Errorf("check mcp management selector target: %w", err)
		}
		if len(rows) == 0 {
			return oops.E(oops.CodeBadRequest, nil, "the MCP resource this request names does not exist; ask for access again")
		}
		for _, row := range rows {
			if row.CanonicalID != parsed.String() {
				return oops.E(oops.CodeBadRequest, nil, "MCP management access requests must target the backing toolset or project")
			}
		}
	}
	if scope == authz.ScopeSkillWrite {
		parsed, err := uuid.Parse(resourceID)
		if err != nil || parsed == uuid.Nil {
			return skillWriteSkillTargetError()
		}
		projects, err := repo.New(db).FindAccessRequestProjectNames(ctx, repo.FindAccessRequestProjectNamesParams{
			OrganizationID: organizationID,
			ResourceIds:    []uuid.UUID{parsed},
		})
		if err != nil {
			return fmt.Errorf("check skill write selector project: %w", err)
		}
		if len(projects) == 0 {
			return skillWriteSkillTargetError()
		}
	}
	return nil
}

// requestedWindowColumns turns what RequestedAccessWindow read into the
// stored columns. It does no checks of its own: RequestedAccessWindow already
// refused a duration and a deadline together, and a deadline that is past or
// more than a day away.
func requestedWindowColumns(duration time.Duration, until time.Time) (pgtype.Int4, pgtype.Timestamptz) {
	seconds := pgtype.Int4{Int32: 0, Valid: false}
	if duration > 0 {
		seconds = pgtype.Int4{Int32: conv.SafeInt32(int(duration / time.Second)), Valid: true}
	}
	deadline := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	if !until.IsZero() {
		deadline = pgtype.Timestamptz{Time: until.UTC(), InfinityModifier: pgtype.Finite, Valid: true}
	}
	return seconds, deadline
}

// isMemberCaller reports a signed-in member acting for themselves: not an API
// key, OAuth client, assistant, or non-user actor.
func isMemberCaller(ctx context.Context, ac *contextvalues.AuthContext) bool {
	if ac.UserID == "" || ac.APIKeyID != "" || ac.APIKeyName != "" || len(ac.APIKeyScopes) != 0 || ac.OrgWidePluginHooksKey {
		return false
	}
	if _, byKey := contextvalues.APIKeyAuthorization(ctx); byKey {
		return false
	}
	if _, ok := contextvalues.GetAssistantPrincipal(ctx); ok {
		return false
	}
	if _, ok := contextvalues.GetOAuthClientID(ctx); ok {
		return false
	}
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok && actor.Type != urn.PrincipalTypeUser {
		return false
	}
	return true
}

func trimmedPtr(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// ListAccessRequests lists the organization's requests for an administrator,
// and a member's own requests for anyone else.
func (s *Service) ListAccessRequests(ctx context.Context, payload *gen.ListAccessRequestsPayload) (*gen.ListAccessRequestsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	trace.SpanFromContext(ctx).SetAttributes(attr.OrganizationID(ac.ActiveOrganizationID), attr.UserID(ac.UserID))
	logger := s.logger.With(attr.SlogOrganizationID(ac.ActiveOrganizationID), attr.SlogUserID(ac.UserID))
	if !s.AccessRequestsEnabled(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug) {
		return nil, oops.C(oops.CodeNotFound)
	}

	if payload.Status != nil && !slices.Contains(accessRequestStatuses, *payload.Status) {
		return nil, oops.E(oops.CodeBadRequest, nil, "status must be one of %s", strings.Join(accessRequestStatuses, ", ")).LogError(ctx, logger)
	}

	requester := pgtype.Text{String: ac.UserID, Valid: true}
	if !payload.Mine {
		decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin())
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check organization admin").LogError(ctx, logger)
		}
		if decision.AllAllowed {
			requester = pgtype.Text{String: "", Valid: false}
		}
	}

	rows, err := repo.New(s.db).ListAccessRequests(ctx, repo.ListAccessRequestsParams{
		OrganizationID:  ac.ActiveOrganizationID,
		RequesterUserID: requester,
		Status:          conv.PtrToPGTextEmpty(payload.Status),
		MaxRows:         maxAccessRequests,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list access requests").LogError(ctx, logger)
	}
	views, err := s.accessRequestViews(ctx, s.db, rows, s.contextReadChecker(ctx))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access requests").LogError(ctx, logger)
	}
	return &gen.ListAccessRequestsResult{Requests: views}, nil
}

// DecideAccessRequest approves or denies a request from the dashboard.
func (s *Service) DecideAccessRequest(ctx context.Context, payload *gen.DecideAccessRequestPayload) (*gen.AccessRequest, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	if err := s.requireTemporaryGrantIssuer(ctx, ac.ActiveOrganizationID); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(attr.OrganizationID(ac.ActiveOrganizationID), attr.UserID(ac.UserID))
	requestID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid access request id").LogError(ctx, s.logger)
	}
	if payload.Approve && conv.PtrValOr(payload.ExpiresAt, "") == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "expires_at is required to approve").LogError(ctx, s.logger)
	}

	decided, err := s.decideAccessRequestAs(ctx, DecideAccessRequestInput{
		OrganizationID: ac.ActiveOrganizationID,
		RequestID:      requestID,
		DeciderUserID:  ac.UserID,
		DeciderEmail:   ac.Email,
		Approve:        payload.Approve,
		GrantExpiresAt: conv.PtrValOr(payload.ExpiresAt, ""),
		Via:            AccessRequestDecidedViaDashboard,
	}, s.contextReadChecker(ctx))
	switch {
	case errors.Is(err, ErrAccessRequestNotFound):
		return nil, oops.E(oops.CodeNotFound, err, "access request not found").LogError(ctx, s.logger)
	case errors.Is(err, ErrAccessRequestNotPending):
		return nil, oops.E(oops.CodeConflict, err, "access request was already decided, withdrawn or has expired").LogError(ctx, s.logger)
	case errors.Is(err, ErrAccessRequestSelfDecision):
		return nil, oops.E(oops.CodeForbidden, err, "you cannot decide your own access request").LogError(ctx, s.logger)
	case errors.Is(err, ErrAccessRequestNotAdmin):
		return nil, oops.E(oops.CodeForbidden, err, "only organization administrators can decide access requests").LogError(ctx, s.logger)
	case err != nil:
		return nil, err
	}
	return decided, nil
}

// DecideAccessRequestInput is one decision on an access request.
type DecideAccessRequestInput struct {
	// OrganizationID is the organization the request belongs to.
	OrganizationID string

	// RequestID is the request.
	RequestID uuid.UUID

	// DeciderUserID is the administrator deciding. They are checked against
	// the organization's live grants, so a click that arrives without a
	// session, such as one from Slack, is held to the same rule.
	DeciderUserID string

	// DeciderEmail names the decider in the audit log.
	DeciderEmail *string

	// Approve gives the access; false denies the request.
	Approve bool

	// GrantExpiresAt is the RFC 3339 deadline of the temporary grant an
	// approval gives. Ignored on a denial.
	GrantExpiresAt string

	// Via is where the decision came from.
	Via AccessRequestDecidedVia
}

// DecideAccessRequestAs is the only path that decides an access request: the
// dashboard and Slack both call it. It refuses a request that is not pending,
// a requester deciding their own request and a decider who is not an
// organization administrator. An approval gives the access through the same
// temporary grant path as createTemporaryGrant, so its limits, conflict
// checks, challenge resolution and audit events apply unchanged.
func (s *Service) DecideAccessRequestAs(ctx context.Context, input DecideAccessRequestInput) (*gen.AccessRequest, error) {
	return s.decideAccessRequestAs(ctx, input, userReadChecker(input.OrganizationID, input.DeciderUserID))
}

func (s *Service) decideAccessRequestAs(ctx context.Context, input DecideAccessRequestInput, deciderTargets accessRequestReadChecker) (*gen.AccessRequest, error) {
	logger := s.logger.With(attr.SlogOrganizationID(input.OrganizationID), attr.SlogUserID(input.DeciderUserID))

	current, err := repo.New(s.db).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: input.OrganizationID, ID: input.RequestID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAccessRequestNotFound
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get access request").LogError(ctx, logger)
	}
	if EffectiveAccessRequestStatus(current.AccessRequest, time.Now()) != AccessRequestStatusPending {
		return nil, ErrAccessRequestNotPending
	}
	if current.AccessRequest.RequesterUserID == input.DeciderUserID {
		return nil, ErrAccessRequestSelfDecision
	}
	// A decider staff blocked from the platform decides nothing, from the
	// dashboard or from Slack.
	blocked, err := usersrepo.New(s.db).IsUserBlacklisted(ctx, input.DeciderUserID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check decider block state").LogError(ctx, logger)
	}
	if blocked {
		userblock.LogRefusal(ctx, logger, "access_request_decision", input.DeciderUserID)
		return nil, ErrAccessRequestNotAdmin
	}
	admin, err := isOrganizationAdmin(ctx, s.db, input.OrganizationID, input.DeciderUserID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check decider is an administrator").LogError(ctx, logger)
	}
	if !admin {
		return nil, ErrAccessRequestNotAdmin
	}

	var prepared preparedTemporaryGrant
	if input.Approve {
		selector, err := authz.SelectorFromRow(current.AccessRequest.Selector)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "read access request selector").LogError(ctx, logger)
		}
		if err := validateApprovedAccessRequestSelector(ctx, s.db, input.OrganizationID, authz.Scope(current.AccessRequest.Scope), selector); err != nil {
			var shareable *oops.ShareableError
			if !errors.As(err, &shareable) || shareable.Code == oops.CodeUnexpected {
				return nil, oops.E(oops.CodeUnexpected, err, "validate access request selector").LogError(ctx, logger)
			}
			return nil, err
		}
		challengeIDs := current.AccessRequest.ChallengeIds
		if len(challengeIDs) == 0 {
			challengeIDs = s.openChallengesForRequest(ctx, current.AccessRequest, selector)
		}
		prepared, err = s.prepareTemporaryGrant(ctx, input.OrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, current.AccessRequest.RequesterUserID).String(), authz.Scope(current.AccessRequest.Scope), selector, input.GrantExpiresAt, challengeIDs)
		if err != nil {
			return nil, err
		}
	}
	answeredIDs := current.AccessRequest.ChallengeIds
	if input.Approve {
		answeredIDs = make([]string, 0, len(prepared.answered))
		for _, challenge := range prepared.answered {
			answeredIDs = append(answeredIDs, challenge.ID)
		}
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	locked, err := queries.GetAccessRequestForUpdate(ctx, repo.GetAccessRequestForUpdateParams{OrganizationID: input.OrganizationID, ID: input.RequestID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAccessRequestNotFound
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock access request").LogError(ctx, logger)
	}
	if EffectiveAccessRequestStatus(locked, time.Now()) != AccessRequestStatusPending {
		return nil, ErrAccessRequestNotPending
	}
	requesterTargets := userReadChecker(input.OrganizationID, locked.RequesterUserID)
	before, err := s.accessRequestView(ctx, dbtx, locked, noGrantExpiry, requesterTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}

	actor := urn.NewPrincipal(urn.PrincipalTypeUser, input.DeciderUserID)
	status := AccessRequestStatusDenied
	grantID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if input.Approve {
		reason := fmt.Sprintf("Approved access request %s", input.RequestID)
		grant, err := s.grantTemporary(ctx, dbtx, prepared, actor, input.DeciderEmail, reason)
		if err != nil {
			return nil, err
		}
		parsed, err := uuid.Parse(grant.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "read temporary grant id").LogError(ctx, logger)
		}
		status = AccessRequestStatusApproved
		grantID = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	storedLabel, err := storedAccessRequestLabel(ctx, dbtx, input.OrganizationID, locked)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve access request label").LogError(ctx, logger)
	}
	if _, err := queries.DecideAccessRequest(ctx, repo.DecideAccessRequestParams{
		Status:           status,
		ResourceName:     conv.ToPGTextEmpty(storedLabel),
		DecidedByUserID:  pgtype.Text{String: input.DeciderUserID, Valid: true},
		DecidedVia:       pgtype.Text{String: string(input.Via), Valid: true},
		TemporaryGrantID: grantID,
		ChallengeIds:     answeredIDs,
		OrganizationID:   input.OrganizationID,
		ID:               input.RequestID,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record access request decision").LogError(ctx, logger)
	}
	decided, err := queries.GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: input.OrganizationID, ID: input.RequestID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "reload access request").LogError(ctx, logger)
	}
	after, err := s.accessRequestView(ctx, dbtx, decided.AccessRequest, decided.GrantExpiresAt, requesterTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}
	responseView, err := s.accessRequestView(ctx, dbtx, decided.AccessRequest, decided.GrantExpiresAt, deciderTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}

	event := audit.LogAccessRequestDecideEvent{
		OrganizationID:              input.OrganizationID,
		Actor:                       actor,
		ActorDisplayName:            input.DeciderEmail,
		ActorSlug:                   nil,
		AccessRequestURN:            urn.NewAccessRequest(input.RequestID),
		AccessRequestSnapshotBefore: auditAccessRequestSnapshot(before),
		AccessRequestSnapshotAfter:  auditAccessRequestSnapshot(after),
	}
	logDecision := s.audit.LogAccessRequestDeny
	if input.Approve {
		logDecision = s.audit.LogAccessRequestApprove
	}
	if err := logDecision(ctx, dbtx, event); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log access request decision").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit access request decision").LogError(ctx, logger)
	}
	return responseView, nil
}

// GetAccessRequest reads one request for a caller that has already checked
// who may see it, such as the Slack card of a DM sent to an administrator.
func (s *Service) GetAccessRequest(ctx context.Context, organizationID string, requestID uuid.UUID) (*gen.AccessRequest, error) {
	row, err := repo.New(s.db).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: organizationID, ID: requestID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAccessRequestNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get access request: %w", err)
	}
	view, err := s.accessRequestView(ctx, s.db, row.AccessRequest, row.GrantExpiresAt, userReadChecker(organizationID, row.AccessRequest.RequesterUserID))
	if err != nil {
		return nil, fmt.Errorf("render access request: %w", err)
	}
	return view, nil
}

// WithdrawAccessRequest lets a requester take back a pending request.
func (s *Service) WithdrawAccessRequest(ctx context.Context, payload *gen.WithdrawAccessRequestPayload) (*gen.AccessRequest, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context").LogError(ctx, s.logger)
	}
	trace.SpanFromContext(ctx).SetAttributes(attr.OrganizationID(ac.ActiveOrganizationID), attr.UserID(ac.UserID))
	logger := s.logger.With(attr.SlogOrganizationID(ac.ActiveOrganizationID), attr.SlogUserID(ac.UserID))
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}
	requestID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid access request id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	locked, err := queries.GetAccessRequestForUpdate(ctx, repo.GetAccessRequestForUpdateParams{OrganizationID: ac.ActiveOrganizationID, ID: requestID})
	// Another member's request reads as missing, so ids cannot be probed.
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && locked.RequesterUserID != ac.UserID) {
		return nil, oops.E(oops.CodeNotFound, nil, "access request not found").LogError(ctx, logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock access request").LogError(ctx, logger)
	}
	if EffectiveAccessRequestStatus(locked, time.Now()) != AccessRequestStatusPending {
		return nil, oops.E(oops.CodeConflict, nil, "access request was already decided, withdrawn or has expired").LogError(ctx, logger)
	}
	requesterTargets := s.contextReadChecker(ctx)
	before, err := s.accessRequestView(ctx, dbtx, locked, noGrantExpiry, requesterTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}
	storedLabel, err := storedAccessRequestLabel(ctx, dbtx, ac.ActiveOrganizationID, locked)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve access request label").LogError(ctx, logger)
	}
	withdrawn, err := queries.WithdrawAccessRequest(ctx, repo.WithdrawAccessRequestParams{
		ResourceName:    conv.ToPGTextEmpty(storedLabel),
		OrganizationID:  ac.ActiveOrganizationID,
		ID:              requestID,
		RequesterUserID: ac.UserID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "withdraw access request").LogError(ctx, logger)
	}
	after, err := s.accessRequestView(ctx, dbtx, withdrawn, noGrantExpiry, requesterTargets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "render access request").LogError(ctx, logger)
	}
	if err := s.audit.LogAccessRequestWithdraw(ctx, dbtx, audit.LogAccessRequestWithdrawEvent{
		OrganizationID:              ac.ActiveOrganizationID,
		Actor:                       urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:            ac.Email,
		ActorSlug:                   nil,
		AccessRequestURN:            urn.NewAccessRequest(requestID),
		AccessRequestSnapshotBefore: auditAccessRequestSnapshot(before),
		AccessRequestSnapshotAfter:  auditAccessRequestSnapshot(after),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log access request withdrawal").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit access request withdrawal").LogError(ctx, logger)
	}
	return after, nil
}

// auditAccessRequestSnapshot is view as the audit log and its outbox event
// record it. Audit reads need only org:read, so the snapshot names the target
// by its selector: the resource id, or AccessRequestWildcardLabel for every
// resource of the scope's kind.
func auditAccessRequestSnapshot(view *gen.AccessRequest) *gen.AccessRequest {
	if view == nil {
		return nil
	}
	snapshot := *view
	label := AccessRequestWildcardLabel
	if resourceID := requestResourceID(view); resourceID != "" {
		label = resourceID
	}
	snapshot.ResourceName = &label
	return &snapshot
}

// AccessRequestAuditSnapshotForReaders rewrites a stored access request audit
// snapshot so ResourceName names the target by its selector, the form
// auditAccessRequestSnapshot records. Audit reads need only org:read, and an
// entry may carry the label its writer could see. An empty or null snapshot is
// returned as stored.
func AccessRequestAuditSnapshotForReaders(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return raw, nil
	}
	var snapshot map[string]any
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil, fmt.Errorf("decode access request audit snapshot: %w", err)
	}
	if snapshot == nil {
		return raw, nil
	}
	label := AccessRequestWildcardLabel
	if selector, ok := snapshot["Selector"].(map[string]any); ok {
		if resourceID, ok := selector["ResourceID"].(string); ok {
			if trimmed := strings.TrimSpace(resourceID); trimmed != "" && trimmed != authz.WildcardResource {
				label = trimmed
			}
		}
	}
	snapshot["ResourceName"] = label
	out, err := json.Marshal(snapshot)
	if err != nil {
		return nil, fmt.Errorf("encode access request audit snapshot: %w", err)
	}
	return out, nil
}

// EffectiveAccessRequestStatus reports a pending request whose window has
// passed as expired, without waiting for anything to rewrite the row.
func EffectiveAccessRequestStatus(row repo.AccessRequest, now time.Time) string {
	if row.Status == AccessRequestStatusPending && !row.ExpiresAt.Time.After(now) {
		return AccessRequestStatusExpired
	}
	return row.Status
}

func (s *Service) accessRequestView(ctx context.Context, db database.DBTX, row repo.AccessRequest, grantExpiresAt pgtype.Timestamptz, canReadTargets accessRequestReadChecker) (*gen.AccessRequest, error) {
	views, err := s.accessRequestViews(ctx, db, []repo.ListAccessRequestsRow{{AccessRequest: row, GrantExpiresAt: grantExpiresAt}}, canReadTargets)
	if err != nil {
		return nil, err
	}
	return views[0], nil
}

// accessRequestViews renders requests, batching people lookups, target
// metadata lookups, and target read checks across the list. Completed rows
// preserve their persisted snapshot when the current viewer holds read access
// to the target, and otherwise fall back to the concrete selector ID.
func (s *Service) accessRequestViews(ctx context.Context, db database.DBTX, rows []repo.ListAccessRequestsRow, canReadTargets accessRequestReadChecker) ([]*gen.AccessRequest, error) {
	ids := make([]string, 0, len(rows)*2)
	selectors := make([]authz.Selector, len(rows))
	lookupByOrg := make(map[string]map[accessRequestLookupKind][]string)
	for i, item := range rows {
		row := item.AccessRequest
		ids = append(ids, row.RequesterUserID)
		if row.DecidedByUserID.Valid {
			ids = append(ids, row.DecidedByUserID.String)
		}
		selector, err := authz.SelectorFromRow(row.Selector)
		if err != nil {
			return nil, fmt.Errorf("unmarshal access request selector: %w", err)
		}
		selectors[i] = selector
		resourceID := strings.TrimSpace(selector[authz.SelectorKeyResourceID])
		if resourceID == "" || resourceID == authz.WildcardResource {
			continue
		}
		kind := accessRequestLookupKindForScope(authz.Scope(row.Scope))
		if kind == accessRequestLookupNone {
			continue
		}
		// Pending rows resolve live for every kind. Completed rows only need
		// target metadata for kinds whose viewer read check requires owning
		// project / gateway / backing-toolset metadata (project-kind rows only
		// check project:read on resourceID directly, and org/agent/empty-name
		// rows need no lookup).
		// Pending rows, and completed mcp:connect rows (named by the endpoint's
		// live label), resolve the target whatever label is stored.
		needsLookup := row.Status == AccessRequestStatusPending || kind == accessRequestLookupMCPServer
		if !needsLookup && row.ResourceName.Valid && strings.TrimSpace(row.ResourceName.String) != "" {
			switch kind {
			case accessRequestLookupMCPServer,
				accessRequestLookupMCPResource,
				accessRequestLookupEnvironment,
				accessRequestLookupSkill,
				accessRequestLookupAssistant:
				needsLookup = true
			case accessRequestLookupChat:
				needsLookup = resourceID != row.OrganizationID
			case accessRequestLookupNone,
				accessRequestLookupOrg,
				accessRequestLookupProject,
				accessRequestLookupAgent:
				needsLookup = false
			}
		}
		if needsLookup {
			byKind := lookupByOrg[row.OrganizationID]
			if byKind == nil {
				byKind = make(map[accessRequestLookupKind][]string)
				lookupByOrg[row.OrganizationID] = byKind
			}
			byKind[kind] = append(byKind[kind], resourceID)
		}
	}
	names := make(map[string]string, len(ids))
	if len(ids) > 0 {
		people, err := repo.New(db).ListAccessRequestPeople(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("name access request people: %w", err)
		}
		for _, person := range people {
			names[person.ID] = conv.Default(person.DisplayName, person.Email)
		}
	}

	type targetReadKey struct {
		orgID string
		key   accessRequestTargetKey
	}
	resolvedByOrg := make(map[string]map[accessRequestTargetKey]resolvedAccessRequestTarget, len(lookupByOrg))
	checkKeys := make([]targetReadKey, 0)
	reqs := make([]accessRequestReadRequirement, 0)
	seenCheckKeys := make(map[targetReadKey]struct{})
	addCheck := func(key targetReadKey, req accessRequestReadRequirement) {
		if _, dup := seenCheckKeys[key]; dup {
			return
		}
		seenCheckKeys[key] = struct{}{}
		checkKeys = append(checkKeys, key)
		reqs = append(reqs, req)
	}
	for orgID, byKind := range lookupByOrg {
		resolved, err := batchResolveAccessRequestTargets(ctx, db, orgID, "", byKind)
		if err != nil {
			return nil, err
		}
		resolvedByOrg[orgID] = resolved
		for key, target := range resolved {
			if req, needsCheck := accessRequestTargetReadCheck(key.kind, key.id, target); needsCheck {
				addCheck(targetReadKey{orgID: orgID, key: key}, req)
			}
		}
	}
	for i, item := range rows {
		row := item.AccessRequest
		if row.Status == AccessRequestStatusPending {
			continue
		}
		resourceID := strings.TrimSpace(selectors[i][authz.SelectorKeyResourceID])
		if resourceID == "" || resourceID == authz.WildcardResource {
			continue
		}
		if authz.ResourceKindForScope(authz.Scope(row.Scope)) == authz.ResourceKindProject {
			key := targetReadKey{orgID: row.OrganizationID, key: accessRequestTargetKey{kind: accessRequestLookupProject, id: resourceID}}
			addCheck(key, singleReadRequirement(authz.Project(authz.ProjectIDFrom(resourceID)).Read()))
		}
	}
	allowedTargets := make(map[targetReadKey]bool, len(checkKeys))
	if len(reqs) > 0 && canReadTargets != nil {
		results, err := canReadTargets(ctx, db, reqs)
		if err != nil {
			return nil, err
		}
		for i, key := range checkKeys {
			if i < len(results) {
				allowedTargets[key] = results[i]
			}
		}
	}

	now := time.Now()
	out := make([]*gen.AccessRequest, 0, len(rows))
	for i, item := range rows {
		row := item.AccessRequest
		selector := selectors[i]
		status := EffectiveAccessRequestStatus(row, now)
		resourceID := strings.TrimSpace(selector[authz.SelectorKeyResourceID])
		kind := accessRequestLookupKindForScope(authz.Scope(row.Scope))
		lookupID := canonicalUUIDString(resourceID)
		var label string
		switch {
		case resourceID == "" || resourceID == authz.WildcardResource:
			label = AccessRequestWildcardLabel
		case row.Status != AccessRequestStatusPending && kind == accessRequestLookupMCPServer:
			// An endpoint is named by its own live label: a stored one may be
			// blank or name a backing toolset or upstream server instead.
			key := accessRequestTargetKey{kind: kind, id: lookupID}
			target, ok := resolvedByOrg[row.OrganizationID][key]
			_, needsRead := accessRequestTargetReadCheck(kind, lookupID, target)
			if ok && (!needsRead || allowedTargets[targetReadKey{orgID: row.OrganizationID, key: key}]) {
				label = target.name
			} else {
				label = resourceID
			}
		case row.Status != AccessRequestStatusPending:
			snapshot := strings.TrimSpace(row.ResourceName.String)
			if !row.ResourceName.Valid || snapshot == "" {
				label = resourceID
				break
			}
			switch kind {
			case accessRequestLookupOrg:
				if resourceID == row.OrganizationID {
					label = snapshot
				} else {
					label = resourceID
				}
			case accessRequestLookupProject:
				key := targetReadKey{orgID: row.OrganizationID, key: accessRequestTargetKey{kind: accessRequestLookupProject, id: resourceID}}
				if allowedTargets[key] {
					label = snapshot
				} else {
					label = resourceID
				}
			case accessRequestLookupChat, accessRequestLookupAgent:
				if resourceID == row.OrganizationID {
					label = snapshot
					break
				}
				if kind == accessRequestLookupAgent {
					label = resourceID
					break
				}
				key := accessRequestTargetKey{kind: kind, id: lookupID}
				target, ok := resolvedByOrg[row.OrganizationID][key]
				if ok && target.isProject && allowedTargets[targetReadKey{orgID: row.OrganizationID, key: key}] {
					label = snapshot
				} else {
					label = resourceID
				}
			case accessRequestLookupMCPServer,
				accessRequestLookupMCPResource,
				accessRequestLookupEnvironment,
				accessRequestLookupSkill,
				accessRequestLookupAssistant:
				key := accessRequestTargetKey{kind: kind, id: lookupID}
				target, ok := resolvedByOrg[row.OrganizationID][key]
				_, needsRead := accessRequestTargetReadCheck(kind, lookupID, target)
				if ok && (!needsRead || allowedTargets[targetReadKey{orgID: row.OrganizationID, key: key}]) {
					label = snapshot
				} else {
					label = resourceID
				}
			case accessRequestLookupNone:
				label = resourceID
			}
		default:
			key := accessRequestTargetKey{kind: kind, id: lookupID}
			target, ok := resolvedByOrg[row.OrganizationID][key]
			_, needsRead := accessRequestTargetReadCheck(kind, lookupID, target)
			switch {
			case !ok:
				label = resourceID
			case needsRead && !allowedTargets[targetReadKey{orgID: row.OrganizationID, key: key}]:
				label = resourceID
			default:
				label = target.name
			}
		}
		view := &gen.AccessRequest{
			ID:                       row.ID.String(),
			RequesterUserID:          row.RequesterUserID,
			RequesterName:            conv.Default(names[row.RequesterUserID], "A former member"),
			Scope:                    row.Scope,
			Selector:                 authzSelectorToGen(selector),
			ResourceName:             new(label),
			Message:                  conv.FromPGText[string](row.Message),
			RequestedDurationSeconds: nil,
			RequestedUntil:           nil,
			Status:                   status,
			DecidedByUserID:          conv.FromPGText[string](row.DecidedByUserID),
			DecidedByName:            nil,
			DecidedVia:               conv.FromPGText[string](row.DecidedVia),
			DecidedAt:                nil,
			TemporaryGrantID:         nil,
			GrantExpiresAt:           nil,
			ExpiresAt:                row.ExpiresAt.Time.UTC().Format(time.RFC3339),
			CreatedAt:                row.CreatedAt.Time.UTC().Format(time.RFC3339),
			UpdatedAt:                row.UpdatedAt.Time.UTC().Format(time.RFC3339),
		}
		if row.RequestedDurationSeconds.Valid {
			view.RequestedDurationSeconds = new(int(row.RequestedDurationSeconds.Int32))
		}
		if row.RequestedUntil.Valid {
			view.RequestedUntil = new(row.RequestedUntil.Time.UTC().Format(time.RFC3339))
		}
		if row.DecidedByUserID.Valid {
			view.DecidedByName = new(conv.Default(names[row.DecidedByUserID.String], "A former member"))
		}
		if row.DecidedAt.Valid {
			view.DecidedAt = new(row.DecidedAt.Time.UTC().Format(time.RFC3339))
		}
		if row.TemporaryGrantID.Valid {
			view.TemporaryGrantID = new(row.TemporaryGrantID.UUID.String())
		}
		if item.GrantExpiresAt.Valid {
			view.GrantExpiresAt = new(item.GrantExpiresAt.Time.UTC().Format(time.RFC3339))
		}
		out = append(out, view)
	}
	return out, nil
}

// noGrantExpiry renders a request without the deadline of a grant it gave:
// one that is pending, denied or withdrawn has none.
var noGrantExpiry = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}

// openChallengesForRequest finds the requester's unresolved denials that an
// approval of request answers: denies of the same scope, raised by the
// requester, on a resource the request's selector covers, from the week
// before the request was made onwards. The approval resolves them through the
// temporary grant, so authz_challenge_resolutions stays the record of which
// denials are resolved. Finding them is best effort: when ClickHouse cannot be
// read, the approval goes ahead without resolving any.
func (s *Service) openChallengesForRequest(ctx context.Context, request repo.AccessRequest, selector authz.Selector) []string {
	logger := s.logger.With(attr.SlogOrganizationID(request.OrganizationID), attr.SlogUserID(request.RequesterUserID))
	recipient := urn.NewPrincipal(urn.PrincipalTypeUser, request.RequesterUserID)
	outcome := string(chrepo.OutcomeDeny)
	principal := recipient.String()
	scope := request.Scope
	from := request.CreatedAt.Time.Add(-openChallengeLookback)
	// A fixed end keeps pages stable while new denials arrive.
	to := time.Now()
	queries := chrepo.New(s.chReadConn)
	seen := make(map[string]struct{}, maxResolvedChallenges)

	// Denials of other resources and ones already resolved are filtered out
	// after the read, so page until enough open ones are found or the window
	// runs out.
	ids := make([]string, 0, maxResolvedChallenges)
	for page := range openChallengePages {
		challenges, err := queries.ListChallenges(ctx, chrepo.ChallengeListFilters{
			ChallengeFilters: chrepo.ChallengeFilters{
				OrganizationID: request.OrganizationID,
				ProjectID:      nil,
				Outcome:        &outcome,
				PrincipalURN:   &principal,
				PrincipalURNs:  nil,
				Scope:          &scope,
				ExcludeScopes:  nil,
				MemberUserIDs:  nil,
			},
			From:           &from,
			To:             &to,
			Limit:          openChallengePageSize,
			Offset:         uint64(page) * openChallengePageSize,
			SkipPagination: false,
		})
		if err != nil {
			logger.WarnContext(ctx, "list denials an access request answers", attr.SlogError(err))
			return nil
		}
		covered := make([]chrepo.ChallengeSummary, 0, len(challenges))
		for _, challenge := range challenges {
			if validateChallengesForTemporaryGrant([]chrepo.ChallengeSummary{challenge}, []string{challenge.ID}, recipient, authz.Scope(scope), selector) == nil {
				covered = append(covered, challenge)
			}
		}
		if len(covered) > 0 {
			resolutions, err := s.lookupResolutions(ctx, request.OrganizationID, covered)
			if err != nil {
				logger.WarnContext(ctx, "read resolutions of denials an access request answers", attr.SlogError(err))
				return nil
			}
			for _, challenge := range covered {
				if _, resolved := resolutions[challenge.ID]; resolved {
					continue
				}
				if _, dup := seen[challenge.ID]; dup {
					continue
				}
				seen[challenge.ID] = struct{}{}
				ids = append(ids, challenge.ID)
				if len(ids) == maxResolvedChallenges {
					return ids
				}
			}
		}
		if uint64(len(challenges)) < openChallengePageSize {
			break
		}
	}
	return ids
}

// IsActiveAccessRequestDecider reports whether the member may decide the
// organization's access requests: an organization administrator by their live
// grants whose account is not blocked from the platform. Callers that show a
// request's outcome to a former decider, such as a Slack DM, use it to choose
// between the outcome and a closed card.
func IsActiveAccessRequestDecider(ctx context.Context, db database.DBTX, organizationID, userID string) (bool, error) {
	blocked, err := usersrepo.New(db).IsUserBlacklisted(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("check decider block state: %w", err)
	}
	if blocked {
		return false, nil
	}
	return isOrganizationAdmin(ctx, db, organizationID, userID)
}

// isOrganizationAdmin reports whether the member holds org:admin in the
// organization, read from their live grants. It needs no session, so a
// decision from Slack is held to the same rule as one from the dashboard, and
// it is always enforced.
func isOrganizationAdmin(ctx context.Context, db database.DBTX, organizationID, userID string) (bool, error) {
	principals, err := authz.ResolveUserPrincipals(ctx, db, organizationID, userID)
	if err != nil {
		return false, fmt.Errorf("resolve principals: %w", err)
	}
	grants, err := authz.LoadGrants(ctx, db, organizationID, principals)
	if err != nil {
		return false, fmt.Errorf("load grants: %w", err)
	}
	allowed, err := authz.GrantsAuthorize(grants, authz.Org(authz.OrgIDFrom(organizationID)).Admin())
	if err != nil {
		return false, fmt.Errorf("evaluate org:admin: %w", err)
	}
	return allowed, nil
}
