package auditapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"
	"golang.org/x/sync/errgroup"

	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	srv "github.com/speakeasy-api/gram/server/gen/http/auditlogs/server"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/staff"
)

const listAuditLogsPageSize = 50

type Service struct {
	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool
	auth   *auth.Auth
	authz  *authz.Engine

	// staffOrg is the deployment's Speakeasy staff organization. Its members'
	// actions in customer orgs (e.g. via the dev-tools org override) are shown
	// under a collective label instead of the staff member's email. Logs viewed
	// within the staff organization itself are not masked.
	staffOrg staff.Organization
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, sessions *sessions.Manager, authzEngine *authz.Engine, staffOrg staff.Organization) *Service {
	logger = logger.With(attr.SlogComponent("audit"))

	return &Service{
		tracer:   tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/audit"),
		logger:   logger,
		db:       db,
		auth:     auth.New(logger, db, sessions, authzEngine),
		authz:    authzEngine,
		staffOrg: staffOrg,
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

func (s *Service) List(ctx context.Context, payload *gen.ListPayload) (*gen.ListAuditLogsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, fmt.Errorf("require org read: %w", err)
	}

	projectID, err := s.resolveProjectID(ctx, authCtx.ActiveOrganizationID, conv.PtrValOrEmpty(payload.ProjectSlug, ""))
	if err != nil {
		return nil, err
	}

	params := repo.ListAuditLogsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      projectID,
		CursorSeq: pgtype.Int8{
			Int64: 0,
			Valid: false,
		},
		ActorID:                conv.PtrToPGTextEmpty(payload.ActorID),
		ActorType:              pgtype.Text{String: "", Valid: false},
		Action:                 conv.PtrToPGTextEmpty(payload.Action),
		SubjectType:            conv.PtrToPGTextEmpty(payload.SubjectType),
		SubjectID:              conv.PtrToPGTextEmpty(payload.SubjectID),
		SubjectIds:             normalizeSubjectIDs(payload.SubjectIds),
		ActingSurface:          conv.PtrToPGTextEmpty(payload.ActingSurface),
		Origin:                 conv.PtrToPGTextEmpty(payload.Origin),
		IncludeAssistantEvents: false,
		IncludeInternalEvents:  false,
		CreatedFrom:            pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		CreatedTo:              pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
	}

	// The window is a filter, not a required frame: a caller that sends
	// neither bound still gets the whole history, which is what every existing
	// caller of this endpoint expects.
	createdFrom, createdTo, err := conv.ParseOptionalTimeWindow(payload.From, payload.To)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogError(ctx, s.logger)
	}
	params.CreatedFrom = conv.PtrToPGTimestamptz(createdFrom)
	params.CreatedTo = conv.PtrToPGTimestamptz(createdTo)

	category := categoryOrDefault(payload.Category)
	if payload.Cursor != nil && *payload.Cursor != "" {
		cursor, err := audit.DecodeCursor(*payload.Cursor)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
		}
		// The two logs number their rows from different ranges, so a cursor
		// from the other log would page from the wrong place without error.
		if cursor.Category != category {
			return nil, oops.E(oops.CodeBadRequest, nil, "cursor was issued for the %s log, not the %s log", cursor.Category, category).LogError(ctx, s.logger)
		}
		params.CursorSeq = pgtype.Int8{Int64: cursor.Seq, Valid: true}
	}

	var rows []repo.ListAuditLogsRow
	if category == audit.CategorySecurity {
		rows, err = securityevent.List(ctx, s.db, params)
	} else {
		rows, err = repo.New(s.db).ListAuditLogs(ctx, params)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing audit logs").LogError(ctx, s.logger)
	}

	return s.customerPage(ctx, authCtx.ActiveOrganizationID, authCtx.UserID, params.ActorID.Valid, category, rows)
}

func (s *Service) customerPage(ctx context.Context, organizationID, viewerID string, filterByActor bool, category audit.Category, rows []repo.ListAuditLogsRow) (*gen.ListAuditLogsResult, error) {
	pageRows := rows[:min(len(rows), listAuditLogsPageSize)]
	logs := make([]*gen.AuditLog, 0, len(pageRows))
	for _, row := range pageRows {
		log, err := toAuditLog(row, category)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error building audit log response").LogError(ctx, s.logger)
		}
		logs = append(logs, log)
	}

	var nextCursor *string
	if len(rows) > listAuditLogsPageSize {
		cursor := audit.EncodeCursor(category, rows[listAuditLogsPageSize-1].Seq, rows[listAuditLogsPageSize-1].ID.String())
		nextCursor = &cursor
		logs = logs[:listAuditLogsPageSize]
	}

	actorIDs := make([]string, 0, len(logs))
	for _, log := range logs {
		if log.ActorType == "user" {
			actorIDs = append(actorIDs, log.ActorID)
		}
	}
	speakeasyActors, err := s.speakeasyActorIDs(ctx, organizationID, actorIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving audit actor identities").LogError(ctx, s.logger)
	}
	isDemoOrg := authz.IsDemoOrganization(ctx)
	var demoMembers map[string]bool
	if isDemoOrg {
		demoUserIDs := append([]string(nil), actorIDs...)
		for _, log := range logs {
			if owner := chatSessionOwnerID(log); owner != "" {
				demoUserIDs = append(demoUserIDs, owner)
			}
		}
		demoMembers, err = s.demoMemberActorIDs(ctx, demoUserIDs)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error resolving demo audit actor identities").LogError(ctx, s.logger)
		}
	}
	filteredLogs := make([]*gen.AuditLog, 0, len(logs))
	for _, log := range logs {
		isAdminActor := audit.IsStaffAdminSurface(audit.Surface(log.ActingSurface))
		isSpeakeasyActor := log.ActorType == "user" && speakeasyActors[log.ActorID]
		if shouldMaskCustomerActor(isAdminActor, isSpeakeasyActor) {
			log.ActorDisplayName = conv.PtrEmpty(audit.SpeakeasyTeamActorLabel)
			log.ActorSlug = nil
		}
		if isAdminActor {
			log.ActorID = ""
		}
		if isDemoOrg && !isAdminActor && isOtherDemoVisitor(log.ActorType, log.ActorID, viewerID, demoMembers) {
			if filterByActor {
				continue
			}
			log.ActorID = ""
			log.ActorSlug = nil
			// A Speakeasy staff actor keeps the generic team label.
			if !isSpeakeasyActor {
				log.ActorDisplayName = nil
			}
		}
		if isDemoOrg {
			if owner := chatSessionOwnerID(log); owner != "" && isOtherDemoVisitor("user", owner, viewerID, demoMembers) {
				log.SubjectSlug = nil
			}
		}
		filteredLogs = append(filteredLogs, log)
	}
	if filterByActor && len(filteredLogs) == 0 {
		nextCursor = nil
	}

	return &gen.ListAuditLogsResult{
		Logs:       filteredLogs,
		NextCursor: nextCursor,
	}, nil
}

func shouldMaskCustomerActor(isAdminActor, isSpeakeasyActor bool) bool {
	return isAdminActor || isSpeakeasyActor
}

// speakeasyActorIDs returns which of the given user actor IDs belong to the
// staff organization, so their identities can be masked in customer-facing
// feeds. It returns nil when the viewer is the staff organization itself or the
// deployment has no staff organization.
func (s *Service) speakeasyActorIDs(ctx context.Context, viewerOrganizationID string, actorIDs []string) (map[string]bool, error) {
	if !s.staffOrg.Configured() || s.staffOrg.Is(viewerOrganizationID) || len(actorIDs) == 0 {
		return nil, nil
	}

	memberIDs, err := orgrepo.New(s.db).FilterOrganizationMemberUserIDs(ctx, orgrepo.FilterOrganizationMemberUserIDsParams{
		OrganizationID: s.staffOrg.ID(),
		UserIds:        actorIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("filter speakeasy org members: %w", err)
	}

	members := make(map[string]bool, len(memberIDs))
	for _, id := range memberIDs {
		members[id] = true
	}

	return members, nil
}

// chatSessionSubjectType is the subject type of chat session audit entries.
const chatSessionSubjectType = "chat_session"

// chatSessionOwnerID returns the chat owner's user ID that a chat session
// audit entry carries in its subject slug, or "".
func chatSessionOwnerID(log *gen.AuditLog) string {
	if log.SubjectType != chatSessionSubjectType || log.SubjectSlug == nil {
		return ""
	}
	return *log.SubjectSlug
}

// isOtherDemoVisitor reports whether an audit user actor belongs to a visitor
// other than the caller who is not a seeded member of the demo organization.
func isOtherDemoVisitor(actorType, actorID, callerUserID string, demoMembers map[string]bool) bool {
	if actorType != "user" || actorID == "" || actorID == "system" || actorID == callerUserID {
		return false
	}
	return !demoMembers[actorID]
}

// demoMemberActorIDs returns which of the given user actor IDs hold an active
// membership in the demo organization (its seeded personas).
func (s *Service) demoMemberActorIDs(ctx context.Context, actorIDs []string) (map[string]bool, error) {
	if len(actorIDs) == 0 {
		return nil, nil
	}

	memberIDs, err := orgrepo.New(s.db).FilterOrganizationMemberUserIDs(ctx, orgrepo.FilterOrganizationMemberUserIDsParams{
		OrganizationID: constants.DemoOrganizationID,
		UserIds:        actorIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("filter demo org members: %w", err)
	}

	members := make(map[string]bool, len(memberIDs))
	for _, id := range memberIDs {
		members[id] = true
	}

	return members, nil
}

func (s *Service) ListFacets(ctx context.Context, payload *gen.ListFacetsPayload) (*gen.ListAuditLogFacetsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, fmt.Errorf("require org read: %w", err)
	}

	projectID, err := s.resolveProjectID(ctx, authCtx.ActiveOrganizationID, conv.PtrValOrEmpty(payload.ProjectSlug, ""))
	if err != nil {
		return nil, err
	}

	actorRows, actionRows, surfaceRows, err := s.listFacetRows(ctx, categoryOrDefault(payload.Category), authCtx.ActiveOrganizationID, projectID, conv.PtrToPGTextEmpty(payload.Origin))
	if err != nil {
		return nil, err
	}

	// Staff actor IDs are not usable as customer-facing filters. Omit those
	// facets instead of returning repeated empty IDs that match every log.
	isDemoOrg := authz.IsDemoOrganization(ctx)
	allUserActorIDs := make([]string, 0, len(actorRows))
	for _, row := range actorRows {
		if !row.IsAdminActor && row.IsUserActor {
			allUserActorIDs = append(allUserActorIDs, row.Value)
		}
	}
	var demoMembers map[string]bool
	if isDemoOrg {
		demoMembers, err = s.demoMemberActorIDs(ctx, allUserActorIDs)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "error resolving demo audit actor identities").LogError(ctx, s.logger)
		}
	}

	visibleRows := make([]repo.ListAuditActorFacetsRow, 0, len(actorRows))
	actorIDs := make([]string, 0, len(actorRows))
	for _, row := range actorRows {
		if row.IsAdminActor {
			continue
		}
		if isDemoOrg && row.IsUserActor && isOtherDemoVisitor("user", row.Value, authCtx.UserID, demoMembers) {
			continue
		}
		visibleRows = append(visibleRows, row)
		if row.IsUserActor {
			actorIDs = append(actorIDs, row.Value)
		}
	}
	actors := toAuditActorFacetOptions(visibleRows)
	speakeasyActors, err := s.speakeasyActorIDs(ctx, authCtx.ActiveOrganizationID, actorIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving audit actor identities").LogError(ctx, s.logger)
	}
	for _, actor := range actors {
		if speakeasyActors[actor.Value] {
			actor.DisplayName = audit.SpeakeasyTeamActorLabel
		}
	}

	return &gen.ListAuditLogFacetsResult{
		Actors:   actors,
		Actions:  toAuditActionFacetOptions(actionRows),
		Surfaces: toAuditSurfaceFacetOptions(surfaceRows),
	}, nil
}

// resolveProjectID returns the project that audit results are limited to. A
// project-bound credential is limited to its own project, and a request from
// one that names another project gets the same not found as for a missing one.
func (s *Service) resolveProjectID(ctx context.Context, organizationID string, projectSlug string) (uuid.NullUUID, error) {
	boundProjectID, bound := contextvalues.CredentialProject(ctx)
	if projectSlug == "" {
		if bound {
			return uuid.NullUUID{UUID: boundProjectID, Valid: true}, nil
		}
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}

	project, err := projectsrepo.New(s.db).GetProjectBySlug(ctx, projectsrepo.GetProjectBySlugParams{
		Slug:           projectSlug,
		OrganizationID: organizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return uuid.NullUUID{}, oops.C(oops.CodeNotFound)
	case err != nil:
		return uuid.NullUUID{}, oops.E(oops.CodeUnexpected, err, "error getting project by slug").LogError(ctx, s.logger, attr.SlogProjectSlug(projectSlug), attr.SlogOrganizationID(organizationID))
	case bound && project.ID != boundProjectID:
		return uuid.NullUUID{}, oops.C(oops.CodeNotFound)
	default:
		return uuid.NullUUID{UUID: project.ID, Valid: true}, nil
	}
}

// accessRequestActions are the actions whose snapshots are access requests.
// Their entries are read with the target named by its selector, since audit
// reads need only org:read.
var accessRequestActions = []audit.Action{
	audit.ActionAccessRequestCreate,
	audit.ActionAccessRequestApprove,
	audit.ActionAccessRequestDeny,
	audit.ActionAccessRequestWithdraw,
}

func toAuditLog(row repo.ListAuditLogsRow, category audit.Category) (*gen.AuditLog, error) {
	rawMetadata := row.Metadata
	if audit.HasAssistantToolCallParams(row.Action, row.SubjectType) && len(rawMetadata) > 0 {
		var err error
		rawMetadata, err = audit.StripAssistantToolCallParamsJSON(rawMetadata)
		if err != nil {
			return nil, fmt.Errorf("strip assistant audit log metadata: %w", err)
		}
	}
	var metadata map[string]any
	if len(rawMetadata) > 0 {
		metadata = make(map[string]any)
		if err := json.Unmarshal(rawMetadata, &metadata); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}

	before, after := json.RawMessage(row.BeforeSnapshot), json.RawMessage(row.AfterSnapshot)
	if slices.Contains(accessRequestActions, audit.Action(row.Action)) {
		var err error
		if before, err = access.AccessRequestAuditSnapshotForReaders(before); err != nil {
			return nil, fmt.Errorf("project access request before snapshot: %w", err)
		}
		if after, err = access.AccessRequestAuditSnapshotForReaders(after); err != nil {
			return nil, fmt.Errorf("project access request after snapshot: %w", err)
		}
	}
	if audit.HasRiskPolicyBypassNote(row.Action) {
		var err error
		if before, err = audit.StripRiskPolicyBypassNote(before); err != nil {
			return nil, fmt.Errorf("strip before snapshot: %w", err)
		}
		if after, err = audit.StripRiskPolicyBypassNote(after); err != nil {
			return nil, fmt.Errorf("strip after snapshot: %w", err)
		}
	}

	return &gen.AuditLog{
		ID:          row.ID.String(),
		ProjectID:   conv.FromNullableUUID(row.ProjectID),
		ProjectSlug: conv.FromPGText[string](row.ProjectSlug),
		ActorID:     row.ActorID,
		ActorType:   row.ActorType,
		// The directory name wins over the stored one: writers record the
		// acting user's email, so trusting the row renders the feed as a
		// column of addresses. Actors with no directory row (API keys,
		// system, deleted users) keep whatever was stored.
		ActorDisplayName: firstNonEmpty(
			conv.FromPGText[string](row.ActorUserDisplayName),
			conv.FromPGText[string](row.ActorDisplayName),
		),
		ActorSlug:          conv.FromPGText[string](row.ActorSlug),
		Action:             row.Action,
		SubjectID:          row.SubjectID,
		SubjectType:        row.SubjectType,
		SubjectDisplayName: conv.FromPGText[string](row.SubjectDisplayName),
		SubjectSlug:        conv.FromPGText[string](row.SubjectSlug),
		BeforeSnapshot:     before,
		AfterSnapshot:      after,
		Metadata:           metadata,
		ActingSurface:      actingSurfaceOrUnknown(row.ActingSurface),
		ActingClientID:     customerFacingActingClientID(row.ActingSurface, row.ActingClientID),
		Category:           new(string(category)),
		CreatedAt:          row.CreatedAt.Time.Format(createdAtLayout),
	}, nil
}

// createdAtLayout is RFC 3339 with milliseconds, as precise as a JavaScript
// date. The dashboard merges the configuration and security feeds by time,
// and whole seconds put two events of the same second in whichever order the
// feeds came in.
const createdAtLayout = "2006-01-02T15:04:05.000Z07:00"

// categoryOrDefault returns the category a request asked for. Goa validates the
// value against the enum and fills the default over HTTP; in-process callers
// that leave it blank get the audit log page's category.
func categoryOrDefault(category string) audit.Category {
	if category == "" {
		return audit.CategoryConfiguration
	}
	return audit.Category(category)
}

// listFacetRows reads the facet values of one category's log.
func (s *Service) listFacetRows(ctx context.Context, category audit.Category, organizationID string, projectID uuid.NullUUID, origin pgtype.Text) ([]repo.ListAuditActorFacetsRow, []repo.ListAuditActionFacetsRow, []repo.ListAuditSurfaceFacetsRow, error) {
	actorParams := repo.ListAuditActorFacetsParams{OrganizationID: organizationID, ProjectID: projectID, Origin: origin}
	actionParams := repo.ListAuditActionFacetsParams{OrganizationID: organizationID, ProjectID: projectID, Origin: origin}
	surfaceParams := repo.ListAuditSurfaceFacetsParams{OrganizationID: organizationID, ProjectID: projectID, Origin: origin}

	var (
		actors   []repo.ListAuditActorFacetsRow
		actions  []repo.ListAuditActionFacetsRow
		surfaces []repo.ListAuditSurfaceFacetsRow
	)
	security := category == audit.CategorySecurity
	// The three facets are independent reads, so they run together: a page
	// load waits for the slowest one rather than for all three in turn, which
	// matters most for the security log, the faster-growing of the two.
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		if security {
			actors, err = securityevent.ActorFacets(groupCtx, s.db, actorParams)
		} else {
			actors, err = repo.New(s.db).ListAuditActorFacets(groupCtx, actorParams)
		}
		if err != nil {
			return fmt.Errorf("list audit actor facets: %w", err)
		}
		return nil
	})
	group.Go(func() (err error) {
		if security {
			actions, err = securityevent.ActionFacets(groupCtx, s.db, actionParams)
		} else {
			actions, err = repo.New(s.db).ListAuditActionFacets(groupCtx, actionParams)
		}
		if err != nil {
			return fmt.Errorf("list audit action facets: %w", err)
		}
		return nil
	})
	group.Go(func() (err error) {
		if security {
			surfaces, err = securityevent.SurfaceFacets(groupCtx, s.db, surfaceParams)
		} else {
			surfaces, err = repo.New(s.db).ListAuditSurfaceFacets(groupCtx, surfaceParams)
		}
		if err != nil {
			return fmt.Errorf("list audit surface facets: %w", err)
		}
		return nil
	})
	if err := group.Wait(); err != nil {
		return nil, nil, nil, oops.E(oops.CodeUnexpected, err, "error listing audit facets").LogError(ctx, s.logger)
	}
	return actors, actions, surfaces, nil
}

// customerFacingActingClientID omits the registered OAuth client identifier
// for staff-only surfaces while preserving customer surface attribution.
func customerFacingActingClientID(surface pgtype.Text, clientID pgtype.Text) *string {
	if surface.Valid && audit.IsStaffAdminSurface(audit.Surface(surface.String)) {
		return nil
	}
	return conv.FromPGText[string](clientID)
}

// actingSurfaceOrUnknown resolves the stored surface for display.
//
// The column is nullable so that rows written before attribution existed need
// no backfill. Those rows are reported as an unknown surface, which is what
// they are; the API contract keeps the field always present so a client never
// has to decide what a missing surface means.
func actingSurfaceOrUnknown(surface pgtype.Text) string {
	if !surface.Valid || surface.String == "" {
		return string(audit.SurfaceUnknown)
	}

	return surface.String
}

// facetOptions maps one facet query's rows onto the wire type.
//
// The three facet queries return distinct generated row types that happen to
// carry the same three columns, so an accessor keeps the mapping itself in one
// place: a change to how a facet option is built cannot land for actors and be
// missed for surfaces.
func facetOptions[Row any](rows []Row, read func(Row) (value string, displayName string, count int64)) []*gen.AuditLogFacetOption {
	options := make([]*gen.AuditLogFacetOption, 0, len(rows))
	for _, row := range rows {
		value, displayName, count := read(row)
		options = append(options, &gen.AuditLogFacetOption{
			Value:       value,
			DisplayName: displayName,
			Count:       count,
		})
	}

	return options
}

func toAuditActorFacetOptions(rows []repo.ListAuditActorFacetsRow) []*gen.AuditLogFacetOption {
	return facetOptions(rows, func(row repo.ListAuditActorFacetsRow) (string, string, int64) {
		return row.Value, row.DisplayName, row.Count
	})
}

// toAuditSurfaceFacetOptions passes surface values through unlabelled, as the
// action facets do. The dashboard owns the wording for both, so the label lives
// in one place rather than being split between here and the client.
func toAuditSurfaceFacetOptions(rows []repo.ListAuditSurfaceFacetsRow) []*gen.AuditLogFacetOption {
	return facetOptions(rows, func(row repo.ListAuditSurfaceFacetsRow) (string, string, int64) {
		return row.Value, row.DisplayName, row.Count
	})
}

func toAuditActionFacetOptions(rows []repo.ListAuditActionFacetsRow) []*gen.AuditLogFacetOption {
	return facetOptions(rows, func(row repo.ListAuditActionFacetsRow) (string, string, int64) {
		return row.Value, row.DisplayName, row.Count
	})
}

// normalizeSubjectIDs trims the subject id filter and drops blank entries so a
// list that is empty once normalized reads as no filter rather than as a filter
// nothing can match.
func normalizeSubjectIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// firstNonEmpty returns the first pointer that names a non-empty string, so a
// preferred value can fall back to a stored one without either being lost when
// it is present but blank.
func firstNonEmpty(values ...*string) *string {
	for _, value := range values {
		if value != nil && *value != "" {
			return value
		}
	}
	return nil
}
