package skills

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/skills/server"
	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// maxSkillsRequestBodyBytes bounds request bodies of skills methods that
	// carry at most a SKILL.md and small metadata.
	maxSkillsRequestBodyBytes = 512 * 1024 // 512 KiB

	// maxSkillFilesRequestBodyBytes bounds request bodies of methods that
	// accept supporting files: skilltree.MaxTotalBytes (10 MiB) of file bytes
	// grow by 4/3 under base64 to about 13.4 MiB, plus a SKILL.md of up to
	// 64 KiB that JSON escaping can expand to at most 384 KiB. That fits the
	// server-wide request body ceiling, which applies anyway.
	maxSkillFilesRequestBodyBytes = constants.MaxRequestBodyBytes // 15 MiB

	maxSkillDisplayNameRunes = 256
	maxSkillSummaryRunes     = 1024
	maxSkillTags             = 40
	maxSkillTagRunes         = 64
)

type Service struct {
	tracer   trace.Tracer
	logger   *slog.Logger
	db       *pgxpool.Pool
	auth     *auth.Auth
	authz    *authz.Engine
	features *productfeatures.Client
	audit    *audit.Logger
	signaler ManualSuggestionSignaler
	// publisher republishes a project's marketplace packages after a skill is
	// distributed to or revoked from a plugin. Nil in tests; signalPluginPublish
	// is a no-op then.
	publisher PluginPublishSignaler
	siteURL   *url.URL
	// flags gates the skill link methods behind the skills-over-mcp rollout.
	// Nil refuses them; see WithFeatureProvider.
	flags feature.Provider
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	features *productfeatures.Client,
	auditLogger *audit.Logger,
	signaler ManualSuggestionSignaler,
	publisher PluginPublishSignaler,
	siteURL *url.URL,
) *Service {
	logger = logger.With(attr.SlogComponent("skills"))

	return &Service{
		tracer:    tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/skills"),
		logger:    logger,
		db:        db,
		auth:      auth.New(logger, db, sessions, authzEngine),
		authz:     authzEngine,
		features:  features,
		audit:     auditLogger,
		signaler:  signaler,
		publisher: publisher,
		siteURL:   siteURL,
		flags:     nil,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, skillsRequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
	// Public share pages, served outside Goa like the MCP install pages so
	// they resolve on custom domains (which point at this server, not at the
	// dashboard host).
	o11y.AttachHandler(mux, http.MethodGet, "/shared/skills/{token}", oops.ErrHandle(service.logger, service.ServeSharedSkillPage).ServeHTTP)
	o11y.AttachHandler(mux, http.MethodGet, "/shared/skills/{token}/SKILL.md", oops.ErrHandle(service.logger, service.ServeSharedSkillMarkdown).ServeHTTP)
}

func skillsRequestDecoder(r *http.Request) goahttp.Decoder {
	if r.URL.Path == srv.ApproveAllSuggestionsSkillsPath() && (r.Body == nil || r.Body == http.NoBody) {
		r.Body = io.NopCloser(strings.NewReader("{}"))
	}
	if r.Body != nil {
		limit := int64(maxSkillsRequestBodyBytes)
		switch r.URL.Path {
		case srv.CreateSkillsPath(), srv.AddVersionSkillsPath(), srv.ApproveSuggestionSkillsPath():
			limit = maxSkillFilesRequestBodyBytes
		}
		r.Body = http.MaxBytesReader(nil, r.Body, limit)
	}

	return goahttp.RequestDecoder(r)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	// These handlers enforce skill permissions themselves. Keep authentication
	// and tenant resolution, without also demanding unrelated project:read.
	switch ctx.Value(goa.MethodKey) {
	case "list", "listTags", "listSuggestions", "listFeedback", "listSuggestionFeedback",
		"get", "listUnknownActivations", "listVersions", "distribute", "undistribute", "listDistributions",
		"link", "unlink", "listLinks", "getVersionFile":
		return s.auth.AuthorizeWithHandlerProjectAccess(ctx, key, schema)
	default:
		return s.auth.Authorize(ctx, key, schema)
	}
}

// requireAccess checks permission on the project's skills and that skills
// are enabled for the organization.
func (s *Service) requireAccess(ctx context.Context, authCtx *contextvalues.AuthContext, permission func(authz.SkillCollection) authz.Check) error {
	if err := s.authz.Require(ctx, permission(authz.Skills(authz.ProjectIDOf(*authCtx.ProjectID)))); err != nil {
		return err
	}
	return s.requireSkillsEnabled(ctx, authCtx)
}

// requireSkillReadAccess accepts project-wide read grants or read grants for
// one skill. An empty skill ID retains the project-wide requirement for
// collection endpoints.
func (s *Service) requireSkillReadAccess(ctx context.Context, authCtx *contextvalues.AuthContext, skillID string) error {
	if err := s.requireSkillReadGrant(ctx, *authCtx.ProjectID, skillID); err != nil {
		return err
	}
	if skillID != "" {
		_, err := projectsrepo.New(s.db).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{
			ID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeForbidden, nil, "project does not belong to the active organization")
		case err != nil:
			return oops.E(oops.CodeUnexpected, err, "check skill project ownership").LogError(ctx, s.logger, attr.SlogOrganizationID(authCtx.ActiveOrganizationID), attr.SlogProjectID(authCtx.ProjectID.String()))
		}
	}
	return s.requireSkillsEnabled(ctx, authCtx)
}

func (s *Service) requireSkillsEnabled(ctx context.Context, authCtx *contextvalues.AuthContext) error {
	enabled, err := s.features.IsFeatureEnabled(ctx, authCtx.ActiveOrganizationID, productfeatures.FeatureSkills)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check skills feature").LogError(ctx, s.logger, attr.SlogOrganizationID(authCtx.ActiveOrganizationID), attr.SlogProjectID(authCtx.ProjectID.String()))
	}
	if !enabled {
		return oops.E(oops.CodeForbidden, nil, "skills are not enabled for this organization")
	}
	return nil
}

func (s *Service) requireSkillReadGrant(ctx context.Context, projectID uuid.UUID, skillID string) error {
	// Skill grants select either the project resource or an individual skill.
	checks := []authz.Check{authz.Skills(authz.ProjectIDOf(projectID)).Read()}
	if skillID != "" {
		checks = append(checks, authz.Skill(authz.SkillIDFrom(skillID)).Read())
	}
	return s.authz.Require(ctx, authz.Either(checks...))
}

func manifestErrorMessage(err error) string {
	message := err.Error()
	switch {
	case strings.Contains(message, "content is empty"):
		return "skill manifest content is empty"
	case strings.Contains(message, "content exceeds"), errors.Is(err, errCanonicalDocumentTooLarge):
		return "skill manifest exceeds the 65536 byte limit"
	case strings.Contains(message, "valid UTF-8"):
		return "skill manifest must be valid UTF-8"
	case strings.Contains(message, "contains NUL"):
		return "skill manifest must not contain NUL bytes"
	case strings.Contains(message, "missing opening frontmatter delimiter"):
		return "skill manifest is missing its opening frontmatter delimiter"
	case strings.Contains(message, "missing closing frontmatter delimiter"):
		return "skill manifest is missing its closing frontmatter delimiter"
	case strings.Contains(message, "name is required"):
		return "skill manifest frontmatter requires a name"
	case strings.Contains(message, "name must") || strings.Contains(message, "cannot be normalized"):
		return "skill manifest has an invalid name"
	case strings.Contains(message, "frontmatter"):
		return "skill manifest frontmatter is invalid"
	default:
		return "skill manifest is invalid"
	}
}

func loadDerivedSkillState(ctx context.Context, queries *repo.Queries, projectID, skillID uuid.UUID) (repo.GetSkillStateRow, error) {
	state, err := queries.GetSkillState(ctx, repo.GetSkillStateParams{
		ProjectID: projectID,
		SkillID:   skillID,
	})
	if err != nil {
		return repo.GetSkillStateRow{LatestVersionID: uuid.Nil, VersionCount: 0, HasValidVersion: false}, fmt.Errorf("get skill state: %w", err)
	}

	return state, nil
}

func buildSkillAuditSnapshot(skill repo.Skill, latestVersionID uuid.UUID, versionCount int64) *audit.SkillSnapshot {
	var archivedAt *string
	if skill.ArchivedAt.Valid {
		value := conv.FromPGTimestamptz(skill.ArchivedAt)
		archivedAt = &value
	}

	return &audit.SkillSnapshot{
		ID:              skill.ID.String(),
		ProjectID:       skill.ProjectID.String(),
		Name:            skill.Name,
		DisplayName:     skill.DisplayName,
		SourceKind:      skill.SourceKind,
		Classification:  skill.Classification,
		Tags:            skillTagsOrEmpty(skill.Tags),
		LatestVersionID: latestVersionID.String(),
		VersionCount:    versionCount,
		CreatedAt:       conv.FromPGTimestamptz(skill.CreatedAt),
		UpdatedAt:       conv.FromPGTimestamptz(skill.UpdatedAt),
		ArchivedAt:      archivedAt,
	}
}

func skillTagsOrEmpty(tags []string) []string {
	if tags == nil {
		return []string{}
	}
	return tags
}

func normalizeSkillTags(tags []string) ([]string, error) {
	if len(tags) == 0 {
		return []string{}, nil
	}
	normalized := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			return nil, oops.E(oops.CodeBadRequest, nil, "skill tags must not be empty")
		}
		if utf8.RuneCountInString(tag) > maxSkillTagRunes {
			return nil, oops.E(oops.CodeBadRequest, nil, "skill tags must be at most 64 Unicode code points")
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		normalized = append(normalized, tag)
	}
	if len(normalized) > maxSkillTags {
		return nil, oops.E(oops.CodeBadRequest, nil, "skills may have at most 40 tags")
	}
	return normalized, nil
}

func buildSkillDistributionAuditSnapshot(distribution repo.SkillDistribution, resolvedVersionID uuid.UUID) *audit.SkillDistributionSnapshot {
	return &audit.SkillDistributionSnapshot{
		ID:                distribution.ID.String(),
		ProjectID:         distribution.ProjectID.String(),
		SkillID:           distribution.SkillID.String(),
		PluginID:          conv.FromNullableUUID(distribution.PluginID),
		AssistantID:       conv.FromNullableUUID(distribution.AssistantID),
		PinnedVersionID:   conv.FromNullableUUID(distribution.PinnedVersionID),
		ResolvedVersionID: conv.FromNullableUUID(conv.NilableToNullUUID(resolvedVersionID)),
		Channel:           distribution.Channel,
		CreatedByUserID:   distribution.CreatedByUserID,
		RevokedAt:         conv.PtrEmpty(conv.FromPGTimestamptz(distribution.RevokedAt)),
		CreatedAt:         conv.FromPGTimestamptz(distribution.CreatedAt),
		UpdatedAt:         conv.FromPGTimestamptz(distribution.UpdatedAt),
	}
}

func resolveDerivedFromVersion(ctx context.Context, queries *repo.Queries, projectID uuid.UUID, value *string) (uuid.NullUUID, uuid.NullUUID, error) {
	if value == nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	versionID, err := uuid.Parse(*value)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeBadRequest, err, "invalid derived-from version id")
	}
	version, err := queries.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{
		ProjectID:      projectID,
		SkillVersionID: versionID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeNotFound, err, "derived-from version not found")
		}
		return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeUnexpected, err, "resolve derived-from version")
	}
	return uuid.NullUUID{UUID: versionID, Valid: true}, uuid.NullUUID{UUID: version.SkillID, Valid: true}, nil
}

// parseExpectedLatestVersion validates a caller's optimistic concurrency token.
//
// Parsing is deliberately separate from comparing. Both write paths recover
// from a stale token when the write turns out to be a replay, and a combined
// check would let those recovery paths swallow a malformed token as though it
// were merely stale — accepting a write whose concurrency claim was never
// valid in the first place.
//
// The token names the version the caller believed was current, not a counter:
// version IDs are what every skill read already returns, so a caller has one
// without a second lookup.
func parseExpectedLatestVersion(expected *string) (uuid.NullUUID, error) {
	if expected == nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	expectedID, err := uuid.Parse(*expected)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeBadRequest, err, "invalid expected latest version id")
	}
	return uuid.NullUUID{UUID: expectedID, Valid: true}, nil
}

// expectedLatestVersionStale reports whether the skill has moved on since the
// caller read it. It runs inside the transaction that performs the write, so a
// concurrent version is a conflict rather than a silent overwrite.
func expectedLatestVersionStale(expected uuid.NullUUID, latestVersionID uuid.UUID) bool {
	return expected.Valid && expected.UUID != latestVersionID
}

func errSkillVersionConflict() error {
	return oops.E(oops.CodeConflict, nil, "the skill has a newer version than the expected one; re-read the skill and retry")
}

type distributionTarget struct {
	channel     string
	pluginID    uuid.NullUUID
	assistantID uuid.NullUUID
}

func (t distributionTarget) mutationScope() authz.Scope {
	if t.channel == "plugin" {
		return authz.ScopePluginWrite
	}
	return authz.ScopeProjectWrite
}

func parseDistributionTarget(pluginID, assistantID *string) (distributionTarget, error) {
	if (pluginID == nil) == (assistantID == nil) {
		return distributionTarget{}, oops.E(oops.CodeBadRequest, nil, "exactly one of plugin_id or assistant_id is required")
	}
	if pluginID != nil {
		id, err := uuid.Parse(*pluginID)
		if err != nil {
			return distributionTarget{}, oops.E(oops.CodeBadRequest, nil, "invalid plugin id")
		}
		return distributionTarget{channel: "plugin", pluginID: uuid.NullUUID{UUID: id, Valid: true}, assistantID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}}, nil
	}
	id, err := uuid.Parse(*assistantID)
	if err != nil {
		return distributionTarget{}, oops.E(oops.CodeBadRequest, nil, "invalid assistant id")
	}
	return distributionTarget{channel: "assistant", pluginID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, assistantID: uuid.NullUUID{UUID: id, Valid: true}}, nil
}

// signalPluginPublish republishes the project's marketplace packages after a
// plugin-channel distribution changed.
func (s *Service) signalPluginPublish(ctx context.Context, target distributionTarget, authCtx *contextvalues.AuthContext) {
	if target.channel != "plugin" {
		return
	}
	s.publishPluginPackages(ctx, authCtx)
}

// signalPluginPublishForSkills republishes the project's marketplace packages
// after a committed write changed what one or more skills put into a package,
// but only when a plugin in a project with a marketplace connection carries at
// least one of them. latestOnly limits the check to distributions that follow
// the latest valid version, the only ones a new or restored version moves. A
// batch costs one query and at most one signal. Best-effort: a failed check is
// logged and skipped, since the rollout sweep still picks the project up.
func (s *Service) signalPluginPublishForSkills(ctx context.Context, authCtx *contextvalues.AuthContext, skillIDs []uuid.UUID, latestOnly bool) {
	if s.publisher == nil || len(skillIDs) == 0 {
		return
	}
	// The write has committed, so a client disconnect must not skip the check.
	published, err := repo.New(s.db).HasPublishedPluginDistributionForSkills(context.WithoutCancel(ctx), repo.HasPublishedPluginDistributionForSkillsParams{
		ProjectID:  *authCtx.ProjectID,
		SkillIds:   skillIDs,
		LatestOnly: latestOnly,
	})
	if err != nil {
		s.logger.WarnContext(ctx, "check plugin distribution after skill change",
			attr.SlogProjectID(authCtx.ProjectID.String()), attr.SlogError(err))
		return
	}
	if published {
		s.publishPluginPackages(ctx, authCtx)
	}
}

// publishPluginPackagesIfConnected republishes the project's marketplace
// packages when the project has a marketplace connection, for a committed write
// that already knows a plugin carried the change. Best-effort: a failed check is
// logged and skipped, since the rollout sweep still picks the project up.
func (s *Service) publishPluginPackagesIfConnected(ctx context.Context, authCtx *contextvalues.AuthContext) {
	if s.publisher == nil {
		return
	}
	connected, err := pluginsrepo.New(s.db).HasPluginGithubConnectionForProject(context.WithoutCancel(ctx), *authCtx.ProjectID)
	if err != nil {
		s.logger.WarnContext(ctx, "check marketplace connection after skill change",
			attr.SlogProjectID(authCtx.ProjectID.String()), attr.SlogError(err))
		return
	}
	if connected {
		s.publishPluginPackages(ctx, authCtx)
	}
}

// publishPluginPackages enqueues the debounced republish of the project's
// marketplace packages. The publisher is nil when GitHub publishing is not
// configured, so a deployment without it enqueues nothing rather than filling
// Temporal with runs that can only fail. Best-effort: a failed enqueue is
// logged and never fails the request, since the rollout sweep still picks the
// project up on its next tick. Must only be called after the triggering
// transaction has committed — the publish reads live state a rollback would
// take back.
func (s *Service) publishPluginPackages(ctx context.Context, authCtx *contextvalues.AuthContext) {
	if s.publisher == nil || authz.RefuseImpersonatedSession(ctx, "plugin publishing") != nil {
		return
	}

	// The request returning shouldn't drop the enqueue.
	if err := s.publisher.SignalPluginPublish(context.WithoutCancel(ctx), *authCtx.ProjectID, authCtx.UserID); err != nil {
		s.logger.WarnContext(ctx, "failed to signal plugin publish",
			attr.SlogProjectID(authCtx.ProjectID.String()), attr.SlogError(err))
	}
}

// recordVersion stores parsed as the skill's newest version inside dbtx. The
// boolean reports whether the write can change what a plugin tracking the
// skill's latest version packages: true for a new version, and for a replay
// that promotes an existing captured version to manual, since captured
// versions rank below manual ones when a distribution resolves its content.
func (s *Service) recordVersion(
	ctx context.Context,
	dbtx pgx.Tx,
	queries *repo.Queries,
	authCtx *contextvalues.AuthContext,
	logger *slog.Logger,
	skill repo.Skill,
	parsed parsedSkillManifest,
	createdSkill bool,
	createAudit bool,
	derivedFromVersionID uuid.NullUUID,
) (*gen.RecordSkillResult, bool, error) {
	metadataJSON, err := json.Marshal(parsed.Metadata)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "encode skill metadata").LogError(ctx, logger)
	}
	validationErrorsJSON, err := json.Marshal(parsed.ValidationErrors)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "encode skill validation errors").LogError(ctx, logger)
	}

	var beforeSnapshot *audit.SkillSnapshot
	if !createdSkill {
		stateBefore, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, false, oops.E(oops.CodeUnexpected, err, "load skill state before adding version").LogError(ctx, logger)
		}
		if err == nil {
			beforeSnapshot = buildSkillAuditSnapshot(skill, stateBefore.LatestVersionID, stateBefore.VersionCount)
		}
	}

	version, err := queries.CreateSkillVersion(ctx, repo.CreateSkillVersionParams{
		Content:          parsed.RawContent,
		CanonicalSha256:  parsed.CanonicalSHA256,
		RawSha256:        parsed.RawSHA256,
		Description:      conv.PtrToPGText(parsed.Description),
		Metadata:         metadataJSON,
		SpecValid:        parsed.SpecValid,
		ValidationErrors: validationErrorsJSON,
		CreatedByUserID:  authCtx.UserID,
		ProjectID:        *authCtx.ProjectID,
		SkillID:          skill.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		matched, getErr := queries.GetSkillVersionByHash(ctx, repo.GetSkillVersionByHashParams{
			ProjectID:       *authCtx.ProjectID,
			SkillID:         skill.ID,
			CanonicalSha256: parsed.CanonicalSHA256,
		})
		if getErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, getErr, "resolve existing skill version after insert no-op").LogError(ctx, logger)
		}
		origin, originErr := queries.GetSkillVersionOrigin(ctx, repo.GetSkillVersionOriginParams{
			ProjectID:      *authCtx.ProjectID,
			SkillID:        skill.ID,
			SkillVersionID: matched.ID,
		})
		if originErr != nil && !errors.Is(originErr, pgx.ErrNoRows) {
			return nil, false, oops.E(oops.CodeUnexpected, originErr, "resolve existing skill version origin").LogError(ctx, logger)
		}
		promotedCaptured := originErr == nil && origin.Origin == "captured"
		if deleteErr := queries.DeleteSkillVersionOrigin(ctx, repo.DeleteSkillVersionOriginParams{
			ProjectID:      *authCtx.ProjectID,
			SkillID:        skill.ID,
			SkillVersionID: matched.ID,
		}); deleteErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, deleteErr, "promote captured skill version to manual").LogError(ctx, logger)
		}
		if replayErr := ReplayOpenSuggestionOntoBase(ctx, queries, *authCtx.ProjectID, skill.ID); replayErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, replayErr, "replay open skill suggestion").LogError(ctx, logger)
		}

		state, stateErr := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
		if stateErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, stateErr, "load current skill state after version no-op").LogError(ctx, logger)
		}
		// The summary follows the promoted version only when the promotion makes
		// it current, so an edited summary on an already-current version stays.
		if promotedCaptured && beforeSnapshot != nil && beforeSnapshot.LatestVersionID != state.LatestVersionID.String() {
			skill, err = queries.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{
				ProjectID: *authCtx.ProjectID,
				ID:        skill.ID,
				Summary:   matched.Description,
			})
			if err != nil {
				return nil, false, oops.E(oops.CodeUnexpected, err, "sync promoted captured skill summary").LogError(ctx, logger)
			}
		}
		// Authored versions outrank captured ones, so a promotion changes which
		// version the skill resolves to now or after a later capture.
		if promotedCaptured {
			if auditErr := s.audit.LogSkillPromoteVersion(ctx, dbtx, audit.LogSkillPromoteVersionEvent{
				OrganizationID:      authCtx.ActiveOrganizationID,
				ProjectID:           *authCtx.ProjectID,
				Actor:               urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
				ActorDisplayName:    authCtx.Email,
				ActorSlug:           nil,
				SkillURN:            urn.NewSkill(skill.ID),
				SkillName:           skill.Name,
				SkillDisplayName:    skill.DisplayName,
				SkillSnapshotBefore: beforeSnapshot,
				SkillSnapshotAfter:  buildSkillAuditSnapshot(skill, state.LatestVersionID, state.VersionCount),
				PromotionMetadata:   audit.SkillPromotionMetadata{PromotedVersionID: matched.ID},
			}); auditErr != nil {
				return nil, false, oops.E(oops.CodeUnexpected, auditErr, "log captured skill version promotion").LogError(ctx, logger)
			}
		}
		matchedDetails, getErr := queries.GetSkillVersionDetails(ctx, repo.GetSkillVersionDetailsParams{
			ProjectID: *authCtx.ProjectID, SkillID: skill.ID, SkillVersionID: matched.ID,
		})
		if getErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, getErr, "load existing skill version details").LogError(ctx, logger)
		}
		matchedFiles, filesErr := listSkillFileViews(ctx, queries, *authCtx.ProjectID, skill.ID, matched.ID)
		if filesErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, filesErr, "load existing skill version files").LogError(ctx, logger)
		}
		matchedView, viewErr := mv.BuildSkillVersionView(matchedDetails.SkillVersion, matchedDetails.DerivedFromVersionID, manifestFrontmatter(matchedDetails.SkillVersion.Content), mv.SkillVersionSightingStats{
			FirstSeenAt: matchedDetails.FirstSeenAt, LastSeenAt: matchedDetails.LastSeenAt, SeenCount: matchedDetails.SeenCount,
		}, matchedFiles)
		if viewErr != nil {
			return nil, false, oops.E(oops.CodeUnexpected, viewErr, "build existing skill version").LogError(ctx, logger)
		}

		return &gen.RecordSkillResult{
			Skill:          mv.BuildSkillView(skill, state.LatestVersionID, state.VersionCount, state.HasValidVersion, pgtype.Text{String: "", Valid: false}, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}),
			Version:        matchedView,
			CreatedSkill:   false,
			CreatedVersion: false,
		}, promotedCaptured, nil
	}
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "create skill version").LogError(ctx, logger)
	}
	if err := insertSkillVersionFiles(ctx, queries, *authCtx.ProjectID, skill.ID, version.ID, parsed.files); err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "create skill version files").LogError(ctx, logger)
	}
	if derivedFromVersionID.Valid {
		if err := queries.CreateSkillVersionLineage(ctx, repo.CreateSkillVersionLineageParams{
			ProjectID:            *authCtx.ProjectID,
			SkillID:              skill.ID,
			SkillVersionID:       version.ID,
			DerivedFromVersionID: derivedFromVersionID.UUID,
		}); err != nil {
			return nil, false, oops.E(oops.CodeUnexpected, err, "create skill version lineage").LogError(ctx, logger)
		}
	}

	// The new version becomes the skill's current version, so the registry
	// summary follows its manifest description.
	updated, err := queries.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skill.ID,
		Summary:   conv.PtrToPGText(parsed.Description),
	})
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "update skill after adding version").LogError(ctx, logger)
	}
	if err := ReplayOpenSuggestionOntoBase(ctx, queries, *authCtx.ProjectID, skill.ID); err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "replay open skill suggestion").LogError(ctx, logger)
	}

	state, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "load skill state after adding version").LogError(ctx, logger)
	}
	afterView := mv.BuildSkillView(updated, state.LatestVersionID, state.VersionCount, state.HasValidVersion, pgtype.Text{String: "", Valid: false}, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false})
	versionView, err := mv.BuildSkillVersionView(version, derivedFromVersionID, manifestFrontmatter(version.Content), mv.SkillVersionSightingStats{
		FirstSeenAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		LastSeenAt:  pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		SeenCount:   0,
	}, skillFileViews(parsed.files))
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "build created skill version").LogError(ctx, logger)
	}

	actor := urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)
	if createAudit {
		err = s.audit.LogSkillCreate(ctx, dbtx, audit.LogSkillCreateEvent{
			OrganizationID:   authCtx.ActiveOrganizationID,
			ProjectID:        *authCtx.ProjectID,
			Actor:            actor,
			ActorDisplayName: authCtx.Email,
			ActorSlug:        nil,
			SkillURN:         urn.NewSkill(updated.ID),
			SkillName:        updated.Name,
			SkillDisplayName: updated.DisplayName,
		})
	} else {
		afterSnapshot := buildSkillAuditSnapshot(updated, state.LatestVersionID, state.VersionCount)
		err = s.audit.LogSkillAddVersion(ctx, dbtx, audit.LogSkillAddVersionEvent{
			OrganizationID:      authCtx.ActiveOrganizationID,
			ProjectID:           *authCtx.ProjectID,
			Actor:               actor,
			ActorDisplayName:    authCtx.Email,
			ActorSlug:           nil,
			SkillURN:            urn.NewSkill(updated.ID),
			SkillName:           updated.Name,
			SkillDisplayName:    updated.DisplayName,
			SkillSnapshotBefore: beforeSnapshot,
			SkillSnapshotAfter:  afterSnapshot,
		})
	}
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "log skill version mutation").LogError(ctx, logger)
	}

	return &gen.RecordSkillResult{
		Skill:          afterView,
		Version:        versionView,
		CreatedSkill:   createdSkill,
		CreatedVersion: true,
	}, true, nil
}

func (s *Service) Create(ctx context.Context, payload *gen.CreatePayload) (*gen.RecordSkillResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return nil, err
	}

	parsed, err := parseSkillManifest(payload.Content)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "%s", manifestErrorMessage(err))
	}
	files, err := validateSupportingFiles(payload.Files)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin create skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	if err := queries.LockSkillName(ctx, repo.LockSkillNameParams{
		ProjectID: *authCtx.ProjectID,
		Name:      parsed.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill name").LogError(ctx, logger)
	}

	skill, err := queries.GetSkillByNameForUpdate(ctx, repo.GetSkillByNameForUpdateParams{
		ProjectID: *authCtx.ProjectID,
		Name:      parsed.Name,
	})
	createdSkill := false
	createAudit := false
	if errors.Is(err, pgx.ErrNoRows) {
		skill, err = queries.CreateSkill(ctx, repo.CreateSkillParams{
			ProjectID:   *authCtx.ProjectID,
			Name:        parsed.Name,
			DisplayName: parsed.DisplayName,
			Summary:     conv.PtrToPGText(parsed.Description),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			skill, err = queries.GetSkillByNameForUpdate(ctx, repo.GetSkillByNameForUpdateParams{
				ProjectID: *authCtx.ProjectID,
				Name:      parsed.Name,
			})
		} else if err == nil {
			createdSkill = true
			createAudit = true
		}
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve skill by manifest name").LogError(ctx, logger)
	}
	if !createdSkill && skill.SourceKind == "captured" {
		observedState, stateErr := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
		switch {
		case stateErr == nil && observedState.VersionCount == 0, errors.Is(stateErr, pgx.ErrNoRows):
			skill, err = queries.PromoteObservedSkillToManual(ctx, repo.PromoteObservedSkillToManualParams{
				ProjectID: *authCtx.ProjectID,
				ID:        skill.ID,
			})
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "promote observed skill to manual").LogError(ctx, logger)
			}
			createAudit = true
		case stateErr != nil:
			return nil, oops.E(oops.CodeUnexpected, stateErr, "load observed skill state").LogError(ctx, logger)
		}
	}

	// The manifest may name a skill that already exists, in which case this
	// records a new version of it. Omitted files then carry its current
	// version's files forward, as addVersion does, so re-uploading a SKILL.md
	// never silently drops them; a new skill has no files to carry.
	baseVersionID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if !createdSkill {
		current, stateErr := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
		if stateErr != nil && !errors.Is(stateErr, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeUnexpected, stateErr, "load skill state before recording version").LogError(ctx, logger)
		}
		if stateErr == nil && current.LatestVersionID != uuid.Nil {
			baseVersionID = uuid.NullUUID{UUID: current.LatestVersionID, Valid: true}
		}
	}
	entries, err := files.resolve(ctx, queries, *authCtx.ProjectID, skill.ID, baseVersionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve skill version files").LogError(ctx, logger)
	}
	parsed, err = parsed.withSupportingFiles(entries)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "digest skill files").LogError(ctx, logger)
	}

	result, contentChanged, err := s.recordVersion(ctx, dbtx, queries, authCtx, logger, skill, parsed, createdSkill, createAudit, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	if err != nil {
		return nil, err
	}
	if contentChanged && !createdSkill {
		if err := guardSkillPackageContent(ctx, dbtx, *authCtx.ProjectID, skill.ID, true); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit create skill transaction").LogError(ctx, logger)
	}

	// A skill created by this call has no distributions yet.
	if contentChanged && !createdSkill {
		s.signalPluginPublishForSkills(ctx, authCtx, []uuid.UUID{skill.ID}, true)
	}

	return result, nil
}

func (s *Service) AddVersion(ctx context.Context, payload *gen.AddVersionPayload) (*gen.RecordSkillResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return nil, err
	}

	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	parsed, err := parseSkillManifest(payload.Content)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "%s", manifestErrorMessage(err))
	}
	files, err := validateSupportingFiles(payload.Files)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin add skill version transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	derivedFromVersionID, parentSkillID, err := resolveDerivedFromVersion(ctx, queries, *authCtx.ProjectID, payload.DerivedFromVersionID)
	if err != nil {
		return nil, err
	}

	if err := queries.LockSkillName(ctx, repo.LockSkillNameParams{
		ProjectID: *authCtx.ProjectID,
		Name:      parsed.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill name").LogError(ctx, logger)
	}

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skillID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get skill for version update").LogError(ctx, logger)
	}
	if parentSkillID.Valid && parentSkillID.UUID != skill.ID {
		return nil, oops.E(oops.CodeInvalid, nil, "derived-from version must belong to the skill")
	}
	if skill.Name != parsed.Name && !parentSkillID.Valid {
		return nil, oops.E(oops.CodeInvalid, nil, "manifest name does not match the skill")
	}
	expectedLatest, err := parseExpectedLatestVersion(payload.ExpectedLatestVersionID)
	if err != nil {
		return nil, err
	}
	state, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	hasState := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "load skill state before adding version").LogError(ctx, logger)
	}
	// Omitted files carry the current version's supporting files forward.
	baseVersionID := uuid.NullUUID{UUID: state.LatestVersionID, Valid: hasState && state.LatestVersionID != uuid.Nil}
	entries, err := files.resolve(ctx, queries, *authCtx.ProjectID, skill.ID, baseVersionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve skill version files").LogError(ctx, logger)
	}
	parsed, err = parsed.withSupportingFiles(entries)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "digest skill files").LogError(ctx, logger)
	}
	if expectedLatest.Valid {
		if !hasState {
			return nil, oops.E(oops.CodeUnexpected, pgx.ErrNoRows, "load skill state before adding version").LogError(ctx, logger)
		}
		if expectedLatestVersionStale(expectedLatest, state.LatestVersionID) {
			// A retried write that already landed is stale by its own token,
			// but it is not a lost update: the version it created is current
			// and carries exactly this content, so it stays the same no-op an
			// unconditional retry would get. The original write resolved
			// omitted files from the version it expected, so the replay does
			// too; inheriting from the current version instead would let a
			// stale write match another writer's tree.
			replayTree := parsed
			if !files.explicit {
				replayEntries, replayErr := files.resolve(ctx, queries, *authCtx.ProjectID, skill.ID, expectedLatest)
				if replayErr != nil {
					return nil, oops.E(oops.CodeUnexpected, replayErr, "resolve expected skill version files").LogError(ctx, logger)
				}
				replayTree, replayErr = parsed.withSupportingFiles(replayEntries)
				if replayErr != nil {
					return nil, oops.E(oops.CodeUnexpected, replayErr, "digest expected skill files").LogError(ctx, logger)
				}
			}
			matched, hashErr := queries.GetSkillVersionByHash(ctx, repo.GetSkillVersionByHashParams{
				ProjectID:       *authCtx.ProjectID,
				SkillID:         skill.ID,
				CanonicalSha256: replayTree.CanonicalSHA256,
			})
			switch {
			case errors.Is(hashErr, pgx.ErrNoRows):
				// The content is genuinely new, so the stale token is a real
				// conflict rather than a replay.
				return nil, errSkillVersionConflict()
			case hashErr != nil:
				return nil, oops.E(oops.CodeUnexpected, hashErr, "resolve skill version by hash for stale token recovery").LogError(ctx, logger)
			case matched.ID != state.LatestVersionID:
				return nil, errSkillVersionConflict()
			}
		}
	}

	result, contentChanged, err := s.recordVersion(ctx, dbtx, queries, authCtx, logger, skill, parsed, false, false, derivedFromVersionID)
	if err != nil {
		return nil, err
	}
	if contentChanged {
		if err := guardSkillPackageContent(ctx, dbtx, *authCtx.ProjectID, skill.ID, true); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit add skill version transaction").LogError(ctx, logger)
	}

	if contentChanged {
		s.signalPluginPublishForSkills(ctx, authCtx, []uuid.UUID{skill.ID}, true)
	}

	return result, nil
}

func (s *Service) RestoreVersion(ctx context.Context, payload *gen.RestoreVersionPayload) (*gen.RecordSkillResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return nil, err
	}
	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid skill id")
	}
	versionID, err := uuid.Parse(payload.VersionID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid skill version id")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin restore skill version transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: *authCtx.ProjectID, ID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill for version restore").LogError(ctx, logger)
	}
	skillBefore := skill
	stateBefore, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load skill state before version restore").LogError(ctx, logger)
	}
	if _, err := queries.GetValidSkillVersion(ctx, repo.GetValidSkillVersionParams{ProjectID: *authCtx.ProjectID, SkillID: skill.ID, VersionID: versionID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeBadRequest, err, "skill version is not a valid version of the skill")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "validate skill version restore target").LogError(ctx, logger)
	}
	targetOrigin, err := queries.GetSkillVersionOrigin(ctx, repo.GetSkillVersionOriginParams{
		ProjectID: *authCtx.ProjectID, SkillID: skill.ID, SkillVersionID: versionID,
	})
	capturedTarget := err == nil && targetOrigin.Origin == "captured"
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve skill version restore target origin").LogError(ctx, logger)
	}
	restoring := stateBefore.LatestVersionID != versionID || capturedTarget
	if restoring {
		version, promoteErr := queries.PromoteSkillVersion(ctx, repo.PromoteSkillVersionParams{ProjectID: *authCtx.ProjectID, SkillID: skill.ID, SkillVersionID: versionID})
		if promoteErr != nil {
			return nil, oops.E(oops.CodeUnexpected, promoteErr, "restore skill version").LogError(ctx, logger)
		}
		if err := queries.DeleteSkillVersionOrigin(ctx, repo.DeleteSkillVersionOriginParams{ProjectID: *authCtx.ProjectID, SkillID: skill.ID, SkillVersionID: versionID}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "promote restored skill version to manual").LogError(ctx, logger)
		}
		skill, err = queries.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{ProjectID: *authCtx.ProjectID, ID: skill.ID, Summary: version.Description})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "sync restored skill summary").LogError(ctx, logger)
		}
		if err := ReplayOpenSuggestionOntoBase(ctx, queries, *authCtx.ProjectID, skill.ID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "replay open skill suggestion").LogError(ctx, logger)
		}
	}

	stateAfter, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load skill state after version restore").LogError(ctx, logger)
	}
	details, err := queries.GetSkillVersionDetails(ctx, repo.GetSkillVersionDetailsParams{ProjectID: *authCtx.ProjectID, SkillID: skill.ID, SkillVersionID: versionID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load restored skill version").LogError(ctx, logger)
	}
	restoredFiles, err := listSkillFileViews(ctx, queries, *authCtx.ProjectID, skill.ID, versionID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load restored skill version files").LogError(ctx, logger)
	}
	versionView, err := mv.BuildSkillVersionView(details.SkillVersion, details.DerivedFromVersionID, manifestFrontmatter(details.SkillVersion.Content), mv.SkillVersionSightingStats{
		FirstSeenAt: details.FirstSeenAt, LastSeenAt: details.LastSeenAt, SeenCount: details.SeenCount,
	}, restoredFiles)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build restored skill version").LogError(ctx, logger)
	}
	if restoring {
		if err := s.audit.LogSkillRestoreVersion(ctx, dbtx, audit.LogSkillRestoreVersionEvent{
			OrganizationID: authCtx.ActiveOrganizationID, ProjectID: *authCtx.ProjectID,
			Actor: urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), ActorDisplayName: authCtx.Email, ActorSlug: nil,
			SkillURN: urn.NewSkill(skill.ID), SkillName: skill.Name, SkillDisplayName: skill.DisplayName,
			SkillSnapshotBefore: buildSkillAuditSnapshot(skillBefore, stateBefore.LatestVersionID, stateBefore.VersionCount),
			SkillSnapshotAfter:  buildSkillAuditSnapshot(skill, stateAfter.LatestVersionID, stateAfter.VersionCount),
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log skill version restore").LogError(ctx, logger)
		}
	}
	if restoring {
		if err := guardSkillPackageContent(ctx, dbtx, *authCtx.ProjectID, skill.ID, true); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit restore skill version transaction").LogError(ctx, logger)
	}
	if restoring {
		s.signalPluginPublishForSkills(ctx, authCtx, []uuid.UUID{skill.ID}, true)
	}
	return &gen.RecordSkillResult{
		Skill:   mv.BuildSkillView(skill, stateAfter.LatestVersionID, stateAfter.VersionCount, stateAfter.HasValidVersion, pgtype.Text{String: "", Valid: false}, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}),
		Version: versionView, CreatedSkill: false, CreatedVersion: false,
	}, nil
}

func (s *Service) Update(ctx context.Context, payload *gen.UpdatePayload) (*types.Skill, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return nil, err
	}
	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid skill id")
	}
	name, err := normalizeSkillName(strings.TrimSpace(payload.Name))
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid skill name")
	}
	displayName := strings.TrimSpace(payload.DisplayName)
	if displayName == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "skill display name is required")
	}
	if utf8.RuneCountInString(displayName) > maxSkillDisplayNameRunes {
		return nil, oops.E(oops.CodeBadRequest, nil, "skill display name must be at most 256 Unicode code points")
	}
	var summary *string
	if payload.Summary != nil {
		summary = conv.PtrEmpty(strings.TrimSpace(*payload.Summary))
		if summary != nil && utf8.RuneCountInString(*summary) > maxSkillSummaryRunes {
			return nil, oops.E(oops.CodeBadRequest, nil, "skill summary must be at most 1024 Unicode code points")
		}
	}
	tags, err := normalizeSkillTags(payload.Tags)
	if err != nil {
		return nil, err
	}
	expectedLatest, err := parseExpectedLatestVersion(payload.ExpectedLatestVersionID)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin update skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: *authCtx.ProjectID, ID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get skill for update").LogError(ctx, logger)
	}
	state, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load skill state before update").LogError(ctx, logger)
	}
	if expectedLatestVersionStale(expectedLatest, state.LatestVersionID) {
		// Metadata edits never create a version, so this token only goes stale
		// when someone else records one. A retry of an edit that already landed
		// is then indistinguishable from a lost update by token alone — except
		// that the values it asks for are already the values in place, which
		// makes it the same no-op the equivalent version write gets.
		if !skillMetadataMatches(skill, name, displayName, summary, tags) {
			return nil, errSkillVersionConflict()
		}
		// Returned before the write so a replay neither advances updated_at nor
		// records a second update event for an edit that already happened.
		return mv.BuildSkillView(skill, state.LatestVersionID, state.VersionCount, state.HasValidVersion, pgtype.Text{String: "", Valid: false}, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}), nil
	}

	updated, err := queries.UpdateSkillDetails(ctx, repo.UpdateSkillDetailsParams{
		Name:        name,
		DisplayName: displayName,
		Summary:     conv.PtrToPGText(summary),
		Tags:        tags,
		ProjectID:   *authCtx.ProjectID,
		ID:          skill.ID,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "an active skill already uses this name")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update skill").LogError(ctx, logger)
	}

	if err := s.audit.LogSkillUpdate(ctx, dbtx, audit.LogSkillUpdateEvent{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ProjectID:           *authCtx.ProjectID,
		Actor:               urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:    authCtx.Email,
		ActorSlug:           nil,
		SkillURN:            urn.NewSkill(updated.ID),
		SkillName:           updated.Name,
		SkillDisplayName:    updated.DisplayName,
		SkillSnapshotBefore: buildSkillAuditSnapshot(skill, state.LatestVersionID, state.VersionCount),
		SkillSnapshotAfter:  buildSkillAuditSnapshot(updated, state.LatestVersionID, state.VersionCount),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log skill update").LogError(ctx, logger)
	}
	if updated.Name != skill.Name {
		if err := guardSkillPackageContent(ctx, dbtx, *authCtx.ProjectID, skill.ID, false); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit update skill transaction").LogError(ctx, logger)
	}
	// The name is the skill's directory in every package that carries it, pinned
	// or not; the other metadata never reaches a package.
	if updated.Name != skill.Name {
		s.signalPluginPublishForSkills(ctx, authCtx, []uuid.UUID{skill.ID}, false)
	}

	return mv.BuildSkillView(updated, state.LatestVersionID, state.VersionCount, state.HasValidVersion, pgtype.Text{String: "", Valid: false}, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}), nil
}

// skillMetadataMatches reports whether a skill already carries exactly the
// metadata a write is asking for, which is what separates a replayed edit from
// one that would overwrite someone else's.
func skillMetadataMatches(skill repo.Skill, name, displayName string, summary *string, tags []string) bool {
	if skill.Name != name || skill.DisplayName != displayName {
		return false
	}
	currentSummary := ""
	if skill.Summary.Valid {
		currentSummary = skill.Summary.String
	}
	requestedSummary := ""
	if summary != nil {
		requestedSummary = *summary
	}
	if currentSummary != requestedSummary {
		return false
	}
	return slices.Equal(skillTagsOrEmpty(skill.Tags), skillTagsOrEmpty(tags))
}

// accessibleSkillIDs returns the skills at least one of these users is
// authorized to reach across the organization.
//
// The rule — a grant on the user or on a role they hold, less any block that
// withdraws it, as the header of ListAccessibleSkillsForUser spells out — lives
// in the access service's query, and is read from here rather than restated so
// the two surfaces cannot drift.
// Several users union, matching how the listing filters read: a skill shows if
// anyone named can reach it.
//
// The returned slice is never nil, so an empty result reads as "none" and not
// as "unrestricted".
func (s *Service) accessibleSkillIDs(ctx context.Context, orgID string, userIDs []string) ([]uuid.UUID, error) {
	queries := accessrepo.New(s.db)
	seen := make(map[uuid.UUID]struct{})
	ids := make([]uuid.UUID, 0)

	for _, userID := range userIDs {
		// Checked before resolving: ResolveUserPrincipals answers for a
		// non-member with the everyone principal alone rather than an error,
		// so an unknown or cross-organization id would otherwise widen the
		// listing to whatever user:all reaches instead of narrowing it.
		isMember, err := orgrepo.New(s.db).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{
			UserID:         userID,
			OrganizationID: orgID,
		})
		if err != nil {
			return nil, fmt.Errorf("check organization membership: %w", err)
		}
		if !isMember {
			return nil, fmt.Errorf("%w: user %q", authz.ErrPrincipalNotFound, userID)
		}

		principals, err := authz.ResolveUserPrincipals(ctx, s.db, orgID, userID)
		if err != nil {
			return nil, fmt.Errorf("resolve user principals: %w", err)
		}

		urns := make([]string, 0, len(principals))
		for _, p := range principals {
			urns = append(urns, p.String())
		}

		rows, err := queries.ListAccessibleSkillsForUser(ctx, accessrepo.ListAccessibleSkillsForUserParams{
			OrganizationID: orgID,
			PrincipalUrns:  urns,
		})
		if err != nil {
			return nil, fmt.Errorf("list accessible skills: %w", err)
		}

		for _, row := range rows {
			if _, ok := seen[row.ID]; ok {
				continue
			}
			seen[row.ID] = struct{}{}
			ids = append(ids, row.ID)
		}
	}

	return ids, nil
}

func (s *Service) List(ctx context.Context, payload *gen.ListPayload) (*gen.ListSkillsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Read); err != nil {
		return nil, err
	}

	sortOrder := payload.Sort
	if sortOrder == "" {
		sortOrder = "name"
	}
	cursorName := pgtype.Text{String: "", Valid: false}
	cursorUpdatedAt := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		if sortOrder == "updated" {
			updatedAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
			if decodeErr != nil {
				return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill cursor")
			}
			cursorUpdatedAt = conv.ToPGTimestamptz(updatedAt)
			cursorID = uuid.NullUUID{UUID: id, Valid: true}
		} else {
			name, decodeErr := decodeSkillCursor(*payload.Cursor)
			if decodeErr != nil {
				return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill cursor")
			}
			cursorName = conv.ToPGText(name)
		}
	}

	// "Which skills may this person reach" is an authorization question, so it
	// is answered by the access service's own query rather than restated here.
	// A nil id slice leaves the listing unrestricted; an empty one is the real
	// answer "none", and the queries distinguish the two.
	var skillIDs []uuid.UUID
	if payload.AccessibleBy != nil {
		var err error
		skillIDs, err = s.accessibleSkillIDs(ctx, authCtx.ActiveOrganizationID, payload.AccessibleBy)
		switch {
		case errors.Is(err, authz.ErrPrincipalInvalid):
			return nil, oops.E(oops.CodeBadRequest, err, "invalid accessible_by user id")
		case errors.Is(err, authz.ErrPrincipalNotFound):
			return nil, oops.E(oops.CodeNotFound, nil, "user not found in this organization")
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "resolve accessible skills").LogError(ctx, logger)
		}
	}

	queries := repo.New(s.db)
	rows, err := queries.ListSkills(ctx, repo.ListSkillsParams{
		ProjectID:       *authCtx.ProjectID,
		Search:          conv.PtrToPGTextEmpty(payload.Search),
		SourceKinds:     payload.SourceKinds,
		Classifications: payload.Classifications,
		Tags:            payload.Tags,
		SkillIds:        skillIDs,
		SortOrder:       sortOrder,
		CursorName:      cursorName,
		CursorUpdatedAt: cursorUpdatedAt,
		CursorID:        cursorID,
		PageLimit:       conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skills").LogError(ctx, logger)
	}

	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1].Skill
		encoded := encodeSkillCursor(last.Name)
		if sortOrder == "updated" {
			encoded = encodeCreatedAtIDCursor(last.UpdatedAt.Time, last.ID)
		}
		nextCursor = &encoded
	}
	totalCount := int64(0)
	if len(rows) > 0 {
		totalCount = rows[0].TotalCount
	} else {
		totalCount, err = queries.CountSkills(ctx, repo.CountSkillsParams{
			ProjectID:       *authCtx.ProjectID,
			Search:          conv.PtrToPGTextEmpty(payload.Search),
			SourceKinds:     payload.SourceKinds,
			Classifications: payload.Classifications,
			Tags:            payload.Tags,
			SkillIds:        skillIDs,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "count skills").LogError(ctx, logger)
		}
	}

	return &gen.ListSkillsResult{
		Skills:     withoutShareTokensForImpersonation(ctx, mv.BuildSkillListView(rows)...),
		TotalCount: totalCount,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) ListTags(ctx context.Context, _ *gen.ListTagsPayload) (*gen.ListSkillTagsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Read); err != nil {
		return nil, err
	}

	tags, err := repo.New(s.db).ListDistinctSkillTags(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill tags").LogError(ctx, logger)
	}
	if tags == nil {
		tags = []string{}
	}

	return &gen.ListSkillTagsResult{Tags: tags}, nil
}

func (s *Service) ListFeedback(ctx context.Context, payload *gen.ListFeedbackPayload) (*gen.ListSkillFeedbackResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Read); err != nil {
		return nil, err
	}
	if payload.Limit < 1 || payload.Limit > 50 {
		return nil, oops.E(oops.CodeBadRequest, nil, "skill feedback limit must be between 1 and 50")
	}
	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid skill id")
	}
	cursorCreatedAt := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		createdAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
		if decodeErr != nil {
			return nil, oops.E(oops.CodeBadRequest, decodeErr, "invalid skill feedback cursor")
		}
		cursorCreatedAt = conv.ToPGTimestamptz(createdAt)
		cursorID = uuid.NullUUID{UUID: id, Valid: true}
	}
	queries := repo.New(s.db)
	if _, err := queries.GetSkill(ctx, repo.GetSkillParams{ProjectID: *authCtx.ProjectID, ID: skillID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "skill not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get skill for feedback").LogError(ctx, logger)
	}
	counts, err := queries.CountSkillFeedbackOutcomes(ctx, repo.CountSkillFeedbackOutcomesParams{ProjectID: *authCtx.ProjectID, SkillID: uuid.NullUUID{UUID: skillID, Valid: true}})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count skill feedback").LogError(ctx, logger)
	}
	// Use the same clock as feedback.created_at, not the application host clock.
	windowEnd := counts.WindowEnd.Time.UTC()
	windowStart := windowEnd.Truncate(24 * time.Hour).Add(-29 * 24 * time.Hour)
	metrics, err := queries.GetSkillFeedbackMetrics(ctx, repo.GetSkillFeedbackMetricsParams{
		ProjectID: *authCtx.ProjectID, SkillID: uuid.NullUUID{UUID: skillID, Valid: true},
		WindowStart: conv.ToPGTimestamptz(windowStart), WindowEnd: conv.ToPGTimestamptz(windowEnd),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get skill feedback metrics").LogError(ctx, logger)
	}
	timelineRows, err := queries.ListSkillFeedbackTimeline(ctx, repo.ListSkillFeedbackTimelineParams{
		ProjectID: *authCtx.ProjectID, SkillID: uuid.NullUUID{UUID: skillID, Valid: true},
		WindowStart: conv.ToPGTimestamptz(windowStart), WindowEnd: conv.ToPGTimestamptz(windowEnd),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill feedback timeline").LogError(ctx, logger)
	}
	rows, err := queries.ListSkillFeedbackByID(ctx, repo.ListSkillFeedbackByIDParams{
		ProjectID: *authCtx.ProjectID, SkillID: uuid.NullUUID{UUID: skillID, Valid: true},
		CursorCreatedAt: cursorCreatedAt, CursorID: cursorID, PageLimit: conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill feedback").LogError(ctx, logger)
	}
	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1]
		encoded := encodeCreatedAtIDCursor(last.CreatedAt.Time, last.ID)
		nextCursor = &encoded
	}
	timeline := make([]*gen.SkillFeedbackTimelinePoint, len(timelineRows))
	for i, point := range timelineRows {
		timeline[i] = &gen.SkillFeedbackTimelinePoint{
			BucketStart:   conv.FromPGTimestamptz(point.BucketStart),
			FeedbackCount: point.FeedbackCount,
		}
	}
	return &gen.ListSkillFeedbackResult{
		Counts: &gen.SkillFeedbackCounts{
			Total: counts.Total, Helped: counts.Helped, PartiallyHelped: counts.PartiallyHelped,
			DidNotHelp: counts.DidNotHelp, Misleading: counts.Misleading, Harmful: counts.Harmful,
		},
		Metrics: &gen.SkillFeedbackMetrics{
			WindowStart: windowStart.Format(time.RFC3339Nano), WindowEnd: windowEnd.Format(time.RFC3339Nano),
			FeedbackInWindow: metrics.FeedbackInWindow, ActivationsInWindow: metrics.ActivationsInWindow,
			FeedbackActivationsInWindow: metrics.FeedbackActivationsInWindow,
			Unreviewed:                  metrics.Unreviewed,
			Converted:                   metrics.Converted,
		},
		Timeline: timeline, Feedback: mv.BuildSkillFeedbackListView(rows), NextCursor: nextCursor,
	}, nil
}

func (s *Service) TriggerSuggestion(ctx context.Context, payload *gen.TriggerSuggestionPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return err
	}
	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid skill id")
	}
	if _, err := repo.New(s.db).GetSkill(ctx, repo.GetSkillParams{ProjectID: *authCtx.ProjectID, ID: skillID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "skill not found")
		}
		return oops.E(oops.CodeUnexpected, err, "get skill for suggestion analysis").LogError(ctx, logger)
	}
	if err := s.signaler.SignalManual(ctx, *authCtx.ProjectID, skillID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "trigger skill suggestion analysis").LogError(ctx, logger)
	}
	return nil
}

func (s *Service) Get(ctx context.Context, payload *gen.GetPayload) (*gen.GetSkillResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireSkillReadAccess(ctx, authCtx, payload.ID); err != nil {
		return nil, err
	}

	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	queries := repo.New(s.db)
	details, err := queries.GetSkillDetails(ctx, repo.GetSkillDetailsParams{
		ProjectID: *authCtx.ProjectID,
		SkillID:   skillID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get skill details").LogError(ctx, logger)
	}

	var latestView *types.SkillVersion
	promptInjectionFindings := make([]*gen.SkillPromptInjectionFinding, 0)
	if details.LatestVersionID != uuid.Nil {
		latest, latestErr := queries.GetSkillVersionDetails(ctx, repo.GetSkillVersionDetailsParams{
			ProjectID: *authCtx.ProjectID, SkillID: skillID, SkillVersionID: details.LatestVersionID,
		})
		if latestErr != nil {
			return nil, oops.E(oops.CodeUnexpected, latestErr, "get latest skill version details").LogError(ctx, logger)
		}
		latestFiles, filesErr := listSkillFileViews(ctx, queries, *authCtx.ProjectID, skillID, details.LatestVersionID)
		if filesErr != nil {
			return nil, oops.E(oops.CodeUnexpected, filesErr, "list latest skill version files").LogError(ctx, logger)
		}
		latestView, latestErr = mv.BuildSkillVersionView(latest.SkillVersion, latest.DerivedFromVersionID, manifestFrontmatter(latest.SkillVersion.Content), mv.SkillVersionSightingStats{
			FirstSeenAt: latest.FirstSeenAt, LastSeenAt: latest.LastSeenAt, SeenCount: latest.SeenCount,
		}, latestFiles)
		if latestErr != nil {
			return nil, oops.E(oops.CodeUnexpected, latestErr, "build latest skill version").LogError(ctx, logger)
		}
		findingRows, findingErr := queries.ListSkillVersionPromptInjectionFindings(ctx, repo.ListSkillVersionPromptInjectionFindingsParams{
			ProjectID: *authCtx.ProjectID, SkillID: skillID, SkillVersionID: details.LatestVersionID,
		})
		if findingErr != nil {
			return nil, oops.E(oops.CodeUnexpected, findingErr, "list skill prompt injection findings").LogError(ctx, logger)
		}
		promptInjectionFindings = make([]*gen.SkillPromptInjectionFinding, len(findingRows))
		for i, row := range findingRows {
			promptInjectionFindings[i] = &gen.SkillPromptInjectionFinding{
				RuleID: row.RuleID, Description: row.Description, Confidence: row.Confidence,
			}
		}
	}

	windowEnd := time.Now().UTC().Truncate(time.Second)
	windowStart := windowEnd.Add(-30 * 24 * time.Hour)
	adoption, err := queries.GetSkillAdoptionStats(ctx, repo.GetSkillAdoptionStatsParams{
		WindowStart: conv.ToPGTimestamptz(windowStart), WindowEnd: conv.ToPGTimestamptz(windowEnd),
		ProjectID: *authCtx.ProjectID, SkillID: skillID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get skill adoption stats").LogError(ctx, logger)
	}
	timelineRows, err := queries.ListSkillSightingTimeline(ctx, repo.ListSkillSightingTimelineParams{
		ProjectID: *authCtx.ProjectID, SkillID: skillID,
		WindowStart: conv.ToPGTimestamptz(windowStart), WindowEnd: conv.ToPGTimestamptz(windowEnd),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill sighting timeline").LogError(ctx, logger)
	}
	machineRows, err := queries.ListActiveMachineLatestVersions(ctx, repo.ListActiveMachineLatestVersionsParams{
		ProjectID: *authCtx.ProjectID, SkillID: skillID,
		WindowStart: conv.ToPGTimestamptz(windowStart), WindowEnd: conv.ToPGTimestamptz(windowEnd),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list active skill machines").LogError(ctx, logger)
	}
	targetVersions, err := queries.ListSkillDistributionTargetVersions(ctx, repo.ListSkillDistributionTargetVersionsParams{
		ProjectID: *authCtx.ProjectID, SkillID: skillID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill distribution targets").LogError(ctx, logger)
	}

	timeline := make([]*gen.SkillSightingTimelinePoint, len(timelineRows))
	for i, row := range timelineRows {
		timeline[i] = &gen.SkillSightingTimelinePoint{
			BucketStart:     conv.FromPGTimestamptz(row.BucketStart),
			SkillVersionID:  conv.FromNullableUUID(row.SkillVersionID),
			ActivationCount: row.ActivationCount,
		}
	}
	targetVersionIDs := make([]string, len(targetVersions))
	for i, targetVersionID := range targetVersions {
		targetVersionIDs[i] = targetVersionID.String()
	}
	targetState := "ambiguous"
	if len(targetVersions) == 0 {
		targetState = "not_distributed"
	} else if len(targetVersions) == 1 {
		targetState = "single"
	}
	var activeMachines, onTargetMachines, driftedMachines, indeterminateMachines int64
	for _, row := range machineRows {
		activeMachines += row.MachineCount
		if targetState != "single" || !row.SkillVersionID.Valid {
			indeterminateMachines += row.MachineCount
		} else if row.SkillVersionID.UUID == targetVersions[0] {
			onTargetMachines += row.MachineCount
		} else {
			driftedMachines += row.MachineCount
		}
	}

	return &gen.GetSkillResult{
		Skill:                   withoutShareTokensForImpersonation(ctx, mv.BuildSkillView(details.Skill, details.LatestVersionID, details.VersionCount, details.HasValidVersion, details.ShareToken, details.LastLoadedOverMcpAt))[0],
		LatestVersion:           latestView,
		AssistantCount:          details.AssistantCount,
		PromptInjectionFindings: promptInjectionFindings,
		Adoption: &gen.SkillAdoption{
			WindowStart: windowStart.Format(time.RFC3339), WindowEnd: windowEnd.Format(time.RFC3339),
			DistinctHostnames: adoption.DistinctHostnames, ActivationsInWindow: adoption.ActivationsInWindow,
		},
		SightingTimeline: timeline,
		Drift: &gen.SkillDrift{
			WindowStart: windowStart.Format(time.RFC3339), WindowEnd: windowEnd.Format(time.RFC3339),
			TargetState: targetState, TargetVersionIds: targetVersionIDs, ActiveMachines: activeMachines,
			OnTargetMachines: onTargetMachines, DriftedMachines: driftedMachines, IndeterminateMachines: indeterminateMachines,
		},
	}, nil
}

func (s *Service) ListUnknownActivations(ctx context.Context, payload *gen.ListUnknownActivationsPayload) (*gen.ListUnknownSkillActivationsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Read); err != nil {
		return nil, err
	}

	cursorSeenAt := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		seenAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
		if decodeErr != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid unknown activation cursor")
		}
		cursorSeenAt = conv.ToPGTimestamptz(seenAt)
		cursorID = conv.ToNullUUID(id)
	}

	rows, err := repo.New(s.db).ListUnknownSkillActivations(ctx, repo.ListUnknownSkillActivationsParams{
		ProjectID: *authCtx.ProjectID, CursorSeenAt: cursorSeenAt, CursorID: cursorID,
		PageLimit: conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list unknown skill activations").LogError(ctx, logger)
	}
	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}
	activations := make([]*gen.UnknownSkillActivation, len(rows))
	for i, row := range rows {
		activations[i] = &gen.UnknownSkillActivation{
			ID: row.ID.String(), SkillName: row.SkillName, Provider: row.Provider,
			Source: conv.FromPGText[string](row.Source), SourceLevel: conv.FromPGText[string](row.SourceLevel),
			SeenAt: conv.FromPGTimestamptz(row.SeenAt), Reason: row.ReconcileErrorCode.String,
		}
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1]
		encoded := encodeCreatedAtIDCursor(last.SeenAt.Time, last.ID)
		nextCursor = &encoded
	}
	return &gen.ListUnknownSkillActivationsResult{Activations: activations, NextCursor: nextCursor}, nil
}

func (s *Service) ListVersions(ctx context.Context, payload *gen.ListVersionsPayload) (*gen.ListSkillVersionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Read); err != nil {
		return nil, err
	}

	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	cursorCreatedAt := conv.PtrToPGTimestamptz(nil)
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		createdAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
		if decodeErr != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill version cursor")
		}
		cursorCreatedAt = conv.ToPGTimestamptz(createdAt)
		cursorID = uuid.NullUUID{UUID: id, Valid: true}
	}

	queries := repo.New(s.db)
	rows, err := queries.ListSkillVersions(ctx, repo.ListSkillVersionsParams{
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skillID,
		CursorCreatedAt: cursorCreatedAt,
		CursorID:        cursorID,
		PageLimit:       conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill versions").LogError(ctx, logger)
	}
	if len(rows) == 0 {
		if _, err := queries.GetSkill(ctx, repo.GetSkillParams{
			ProjectID: *authCtx.ProjectID,
			ID:        skillID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
			}
			return nil, oops.E(oops.CodeUnexpected, err, "get skill after empty version page").LogError(ctx, logger)
		}
	}

	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}
	versionIDs := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		versionIDs[i] = row.SkillVersion.ID
	}
	fileRows, err := queries.ListSkillVersionFileMetadataForVersions(ctx, repo.ListSkillVersionFileMetadataForVersionsParams{
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skillID,
		SkillVersionIds: versionIDs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill version files").LogError(ctx, logger)
	}
	views, err := mv.BuildSkillVersionListView(rows, manifestFrontmatter, mv.GroupSkillFilesByVersion(fileRows))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build skill versions").LogError(ctx, logger)
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1]
		encoded := encodeCreatedAtIDCursor(last.SkillVersion.CreatedAt.Time, last.SkillVersion.ID)
		nextCursor = &encoded
	}

	return &gen.ListSkillVersionsResult{
		Versions:   views,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) Distribute(ctx context.Context, payload *gen.DistributePayload) (*types.SkillDistribution, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireSkillReadAccess(ctx, authCtx, payload.ID); err != nil {
		return nil, err
	}
	target, err := parseDistributionTarget(payload.PluginID, payload.AssistantID)
	if err != nil {
		return nil, err
	}
	var mutationErr error
	if target.mutationScope() == authz.ScopePluginWrite {
		mutationErr = s.authz.RequirePluginWrite(ctx, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())
	} else {
		mutationErr = s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write())
	}
	if err := mutationErr; err != nil {
		return nil, err
	}
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "distributing a skill requires a user identity")
	}

	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	pinnedVersionID, err := conv.PtrToNullUUID(payload.PinnedVersionID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid pinned version id")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin distribute skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: *authCtx.ProjectID, ID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill for distribution").LogError(ctx, logger)
	}

	var pluginName, assistantName *string
	if target.channel == "plugin" {
		plugin, targetErr := queries.GetPluginForDistribution(ctx, repo.GetPluginForDistributionParams{ProjectID: *authCtx.ProjectID, PluginID: target.pluginID.UUID})
		switch {
		case errors.Is(targetErr, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeBadRequest, nil, "plugin not found in project")
		case targetErr != nil:
			return nil, oops.E(oops.CodeUnexpected, targetErr, "validate plugin for distribution").LogError(ctx, logger)
		}
		pluginName = &plugin.Name
	} else {
		assistant, targetErr := queries.GetAssistantForDistribution(ctx, repo.GetAssistantForDistributionParams{ProjectID: *authCtx.ProjectID, AssistantID: target.assistantID.UUID})
		switch {
		case errors.Is(targetErr, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeBadRequest, nil, "assistant not found in project")
		case targetErr != nil:
			return nil, oops.E(oops.CodeUnexpected, targetErr, "validate assistant for distribution").LogError(ctx, logger)
		}
		assistantName = &assistant.Name
	}

	var resolvedVersionID uuid.UUID
	if pinnedVersionID.Valid {
		version, versionErr := queries.GetValidSkillVersion(ctx, repo.GetValidSkillVersionParams{
			ProjectID: *authCtx.ProjectID,
			SkillID:   skill.ID,
			VersionID: pinnedVersionID.UUID,
		})
		if errors.Is(versionErr, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeBadRequest, nil, "pinned version must be a valid version of the skill")
		}
		if versionErr != nil {
			return nil, oops.E(oops.CodeUnexpected, versionErr, "validate pinned skill version").LogError(ctx, logger)
		}
		resolvedVersionID = version
	} else {
		version, versionErr := queries.GetLatestValidSkillVersion(ctx, repo.GetLatestValidSkillVersionParams{
			ProjectID: *authCtx.ProjectID,
			SkillID:   skill.ID,
		})
		if errors.Is(versionErr, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeBadRequest, nil, "skill has no valid version to distribute")
		}
		if versionErr != nil {
			return nil, oops.E(oops.CodeUnexpected, versionErr, "resolve latest valid skill version").LogError(ctx, logger)
		}
		resolvedVersionID = version
	}

	lastLoadedOverMCPAt, err := queries.GetSkillLastLoadedOverMCPAt(ctx, repo.GetSkillLastLoadedOverMCPAtParams{ProjectID: *authCtx.ProjectID, SkillID: skill.ID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve last skill load over mcp").LogError(ctx, logger)
	}

	existing, err := queries.GetActiveSkillDistributionRecord(ctx, repo.GetActiveSkillDistributionRecordParams{
		ProjectID: *authCtx.ProjectID, SkillID: skill.ID, PluginID: target.pluginID,
		AssistantID: target.assistantID, Channel: target.channel,
	})
	if err == nil {
		distribution := existing.SkillDistribution
		if distribution.PinnedVersionID == pinnedVersionID {
			if err := dbtx.Commit(ctx); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "commit unchanged skill distribution transaction").LogError(ctx, logger)
			}
			return mv.BuildSkillDistributionView(distribution, skill.Name, skill.DisplayName, pluginName, assistantName, resolvedVersionID, lastLoadedOverMCPAt), nil
		}

		if target.channel == "plugin" {
			if err := configwrite.Require(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
				return nil, fmt.Errorf("authorize skill package distribution change: %w", err)
			}
		}
		beforeSnapshot := buildSkillDistributionAuditSnapshot(distribution, existing.ResolvedVersionID)
		distribution, err = queries.UpdateSkillDistribution(ctx, repo.UpdateSkillDistributionParams{
			PinnedVersionID: pinnedVersionID,
			ProjectID:       *authCtx.ProjectID,
			SkillID:         skill.ID,
			PluginID:        target.pluginID,
			AssistantID:     target.assistantID,
			Channel:         target.channel,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "update skill distribution").LogError(ctx, logger)
		}
		if err := s.audit.LogSkillUpdateDistribution(ctx, dbtx, audit.LogSkillUpdateDistributionEvent{
			OrganizationID:             authCtx.ActiveOrganizationID,
			ProjectID:                  *authCtx.ProjectID,
			Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:           authCtx.Email,
			ActorSlug:                  nil,
			SkillURN:                   urn.NewSkill(skill.ID),
			SkillName:                  skill.Name,
			SkillDisplayName:           skill.DisplayName,
			DistributionSnapshotBefore: beforeSnapshot,
			DistributionSnapshotAfter:  buildSkillDistributionAuditSnapshot(distribution, resolvedVersionID),
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log skill distribution update").LogError(ctx, logger)
		}
		if target.channel == "plugin" {
			if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
			}
		}
		if err := dbtx.Commit(ctx); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "commit skill distribution update transaction").LogError(ctx, logger)
		}

		s.signalPluginPublish(ctx, target, authCtx)

		return mv.BuildSkillDistributionView(distribution, skill.Name, skill.DisplayName, pluginName, assistantName, resolvedVersionID, lastLoadedOverMCPAt), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "get active skill distribution").LogError(ctx, logger)
	}

	if target.channel == "plugin" {
		if err := configwrite.Require(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
			return nil, fmt.Errorf("authorize skill package distribution change: %w", err)
		}
	}
	distribution, err := queries.CreateSkillDistribution(ctx, repo.CreateSkillDistributionParams{
		PinnedVersionID: pinnedVersionID,
		PluginID:        target.pluginID,
		AssistantID:     target.assistantID,
		Channel:         target.channel,
		CreatedByUserID: authCtx.UserID,
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skill.ID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create skill distribution").LogError(ctx, logger)
	}
	if err := s.audit.LogSkillDistribute(ctx, dbtx, audit.LogSkillDistributeEvent{
		OrganizationID:            authCtx.ActiveOrganizationID,
		ProjectID:                 *authCtx.ProjectID,
		Actor:                     urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:          authCtx.Email,
		ActorSlug:                 nil,
		SkillURN:                  urn.NewSkill(skill.ID),
		SkillName:                 skill.Name,
		SkillDisplayName:          skill.DisplayName,
		DistributionSnapshotAfter: buildSkillDistributionAuditSnapshot(distribution, resolvedVersionID),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log skill distribution create").LogError(ctx, logger)
	}
	if target.channel == "plugin" {
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit distribute skill transaction").LogError(ctx, logger)
	}

	s.signalPluginPublish(ctx, target, authCtx)

	return mv.BuildSkillDistributionView(distribution, skill.Name, skill.DisplayName, pluginName, assistantName, resolvedVersionID, lastLoadedOverMCPAt), nil
}

func (s *Service) Undistribute(ctx context.Context, payload *gen.UndistributePayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireSkillReadAccess(ctx, authCtx, payload.ID); err != nil {
		return err
	}
	target, err := parseDistributionTarget(payload.PluginID, payload.AssistantID)
	if err != nil {
		return err
	}
	var mutationErr error
	if target.mutationScope() == authz.ScopePluginWrite {
		mutationErr = s.authz.RequirePluginWrite(ctx, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())
	} else {
		mutationErr = s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write())
	}
	if err := mutationErr; err != nil {
		return err
	}
	if authCtx.UserID == "" {
		return oops.E(oops.CodeUnauthorized, nil, "undistributing a skill requires a user identity")
	}
	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin undistribute skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: *authCtx.ProjectID, ID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "lock skill for undistribution").LogError(ctx, logger)
	}
	existing, err := queries.GetActiveSkillDistributionRecord(ctx, repo.GetActiveSkillDistributionRecordParams{
		ProjectID: *authCtx.ProjectID, SkillID: skill.ID, PluginID: target.pluginID,
		AssistantID: target.assistantID, Channel: target.channel,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := dbtx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "commit missing skill distribution transaction").LogError(ctx, logger)
		}
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get skill distribution for revocation").LogError(ctx, logger)
	}

	distribution := existing.SkillDistribution
	beforeSnapshot := buildSkillDistributionAuditSnapshot(distribution, existing.ResolvedVersionID)
	if target.channel == "plugin" {
		if err := configwrite.Require(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
			return fmt.Errorf("authorize skill package distribution change: %w", err)
		}
	}
	revoked, err := queries.RevokeActiveSkillDistribution(ctx, repo.RevokeActiveSkillDistributionParams{
		ProjectID: *authCtx.ProjectID, SkillID: skill.ID, PluginID: target.pluginID,
		AssistantID: target.assistantID, Channel: target.channel,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke skill distribution").LogError(ctx, logger)
	}
	if err := s.audit.LogSkillUndistribute(ctx, dbtx, audit.LogSkillUndistributeEvent{
		OrganizationID:             authCtx.ActiveOrganizationID,
		ProjectID:                  *authCtx.ProjectID,
		Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:           authCtx.Email,
		ActorSlug:                  nil,
		SkillURN:                   urn.NewSkill(skill.ID),
		SkillName:                  skill.Name,
		SkillDisplayName:           skill.DisplayName,
		DistributionSnapshotBefore: beforeSnapshot,
		DistributionSnapshotAfter:  buildSkillDistributionAuditSnapshot(revoked, existing.ResolvedVersionID),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log skill undistribution").LogError(ctx, logger)
	}
	if target.channel == "plugin" {
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit undistribute skill transaction").LogError(ctx, logger)
	}

	s.signalPluginPublish(ctx, target, authCtx)

	return nil
}

func (s *Service) ListDistributions(ctx context.Context, payload *gen.ListDistributionsPayload) (*gen.ListSkillDistributionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireSkillReadAccess(ctx, authCtx, conv.PtrValOr(payload.SkillID, "")); err != nil {
		return nil, err
	}

	skillID, err := conv.PtrToNullUUID(payload.SkillID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	pluginID, err := conv.PtrToNullUUID(payload.PluginID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid plugin id")
	}

	cursorCreatedAt := conv.PtrToPGTimestamptz(nil)
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		createdAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
		if decodeErr != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill distribution cursor")
		}
		cursorCreatedAt = conv.ToPGTimestamptz(createdAt)
		cursorID = uuid.NullUUID{UUID: id, Valid: true}
	}

	rows, err := repo.New(s.db).ListActiveSkillDistributions(ctx, repo.ListActiveSkillDistributionsParams{
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skillID,
		PluginID:        pluginID,
		CursorCreatedAt: cursorCreatedAt,
		CursorID:        cursorID,
		PageLimit:       conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list skill distributions").LogError(ctx, logger)
	}

	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1]
		encoded := encodeCreatedAtIDCursor(last.SkillDistribution.CreatedAt.Time, last.SkillDistribution.ID)
		nextCursor = &encoded
	}

	return &gen.ListSkillDistributionsResult{
		Distributions: mv.BuildSkillDistributionListView(rows),
		NextCursor:    nextCursor,
	}, nil
}

// withoutShareTokensForImpersonation omits share tokens from skills read by a
// support or impersonated session. A share token is a bearer link with no
// expiry, so it would keep serving the skill after the session ends.
func withoutShareTokensForImpersonation(ctx context.Context, skills ...*types.Skill) []*types.Skill {
	if authz.RefuseImpersonatedSession(ctx, "share link access") == nil {
		return skills
	}
	for _, skill := range skills {
		if skill != nil {
			skill.ShareToken = nil
		}
	}
	return skills
}

// newShareToken returns a 256-bit random token encoded with unpadded
// URL-safe base64, which always yields 43 characters.
func newShareToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate share token: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Service) Share(ctx context.Context, payload *gen.SharePayload) (*types.SkillShareLink, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return nil, err
	}
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "sharing a skill requires a user identity")
	}
	// A share link is a bearer link with no expiry.
	if err := authz.RefuseImpersonatedSession(ctx, "skill sharing"); err != nil {
		return nil, err
	}

	skillID, err := uuid.Parse(payload.SkillID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin share skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skillID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill for sharing").LogError(ctx, logger)
	}

	existing, err := queries.GetActiveSkillShareLink(ctx, repo.GetActiveSkillShareLinkParams{
		ProjectID: *authCtx.ProjectID,
		SkillID:   skill.ID,
	})
	if err == nil {
		if err := dbtx.Commit(ctx); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "commit existing skill share link transaction").LogError(ctx, logger)
		}
		return &types.SkillShareLink{
			Token:     existing.Token,
			CreatedAt: conv.FromPGTimestamptz(existing.CreatedAt),
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "get active skill share link").LogError(ctx, logger)
	}

	// The skill row is locked above, so only a global token collision can make
	// the insert return no rows. One retry with a fresh token covers it.
	var link repo.SkillShareLink
	for attempt := range 2 {
		token, tokenErr := newShareToken()
		if tokenErr != nil {
			return nil, oops.E(oops.CodeUnexpected, tokenErr, "generate skill share token").LogError(ctx, logger)
		}
		link, err = queries.InsertSkillShareLink(ctx, repo.InsertSkillShareLinkParams{
			Token:           token,
			CreatedByUserID: authCtx.UserID,
			ProjectID:       *authCtx.ProjectID,
			SkillID:         skill.ID,
		})
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) || attempt == 1 {
			return nil, oops.E(oops.CodeUnexpected, err, "create skill share link").LogError(ctx, logger)
		}
	}

	if err := s.audit.LogSkillShareLinkCreate(ctx, dbtx, audit.LogSkillShareLinkCreateEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		SkillURN:         urn.NewSkill(skill.ID),
		SkillName:        skill.Name,
		SkillDisplayName: skill.DisplayName,
		ShareLinkURN:     urn.NewSkillShareLink(link.ID),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log skill share link create").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit share skill transaction").LogError(ctx, logger)
	}

	return &types.SkillShareLink{
		Token:     link.Token,
		CreatedAt: conv.FromPGTimestamptz(link.CreatedAt),
	}, nil
}

func (s *Service) Unshare(ctx context.Context, payload *gen.UnsharePayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return err
	}
	if authCtx.UserID == "" {
		return oops.E(oops.CodeUnauthorized, nil, "unsharing a skill requires a user identity")
	}

	skillID, err := uuid.Parse(payload.SkillID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin unshare skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skillID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := dbtx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "commit missing skill unshare transaction").LogError(ctx, logger)
		}
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock skill for unsharing").LogError(ctx, logger)
	}

	revoked, err := queries.RevokeSkillShareLink(ctx, repo.RevokeSkillShareLinkParams{
		ProjectID: *authCtx.ProjectID,
		SkillID:   skill.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := dbtx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "commit no-op unshare skill transaction").LogError(ctx, logger)
		}
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke skill share link").LogError(ctx, logger)
	}

	if err := s.audit.LogSkillShareLinkRevoke(ctx, dbtx, audit.LogSkillShareLinkRevokeEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		SkillURN:         urn.NewSkill(skill.ID),
		SkillName:        skill.Name,
		SkillDisplayName: skill.DisplayName,
		ShareLinkURN:     urn.NewSkillShareLink(revoked.ID),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log skill share link revoke").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit unshare skill transaction").LogError(ctx, logger)
	}

	return nil
}

func (s *Service) GetShared(ctx context.Context, payload *gen.GetSharedPayload) (*gen.SharedSkill, error) {
	row, err := repo.New(s.db).GetSharedSkillByToken(ctx, repo.GetSharedSkillByTokenParams{
		Token:          payload.Token,
		OrganizationID: pgtype.Text{String: "", Valid: false},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, nil, "link not found or no longer available")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get shared skill").LogError(ctx, s.logger)
	}

	return &gen.SharedSkill{
		Name:           row.Name,
		DisplayName:    row.DisplayName,
		Summary:        conv.FromPGText[string](row.Summary),
		Content:        row.Content,
		UpdatedAt:      conv.FromPGTimestamptz(row.VersionCreatedAt),
		CacheControl:   conv.PtrEmpty("private, max-age=300"),
		XRobotsTag:     conv.PtrEmpty("noindex, nofollow"),
		ReferrerPolicy: conv.PtrEmpty("no-referrer"),
	}, nil
}

func (s *Service) Archive(ctx context.Context, payload *gen.ArchivePayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return err
	}

	skillID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin archive skill transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	name, err := queries.GetSkillName(ctx, repo.GetSkillNameParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skillID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := dbtx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "commit missing skill archive transaction").LogError(ctx, logger)
		}
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get skill name for archive").LogError(ctx, logger)
	}
	if err := queries.LockSkillName(ctx, repo.LockSkillNameParams{
		ProjectID: *authCtx.ProjectID,
		Name:      name,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock skill name for archive").LogError(ctx, logger)
	}

	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skillID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := dbtx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "commit concurrent skill archive transaction").LogError(ctx, logger)
		}
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get skill for archive").LogError(ctx, logger)
	}

	state, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load skill state before archive").LogError(ctx, logger)
	}
	beforeSnapshot := buildSkillAuditSnapshot(skill, state.LatestVersionID, state.VersionCount)

	revokedDistributions, err := queries.RevokeAllSkillDistributionsBySkill(ctx, repo.RevokeAllSkillDistributionsBySkillParams{
		ProjectID: *authCtx.ProjectID,
		SkillID:   skill.ID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke skill distributions during archive").LogError(ctx, logger)
	}
	revokedPluginDistribution := false
	for _, revoked := range revokedDistributions {
		if revoked.SkillDistribution.Channel == "plugin" {
			revokedPluginDistribution = true
		}
		beforeDistribution := buildSkillDistributionAuditSnapshot(revoked.SkillDistribution, revoked.ResolvedVersionID)
		beforeDistribution.RevokedAt = nil
		beforeDistribution.UpdatedAt = conv.FromPGTimestamptz(revoked.PreviousUpdatedAt)
		if auditErr := s.audit.LogSkillUndistribute(ctx, dbtx, audit.LogSkillUndistributeEvent{
			OrganizationID:             authCtx.ActiveOrganizationID,
			ProjectID:                  *authCtx.ProjectID,
			Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:           authCtx.Email,
			ActorSlug:                  nil,
			SkillURN:                   urn.NewSkill(skill.ID),
			SkillName:                  skill.Name,
			SkillDisplayName:           skill.DisplayName,
			DistributionSnapshotBefore: beforeDistribution,
			DistributionSnapshotAfter:  buildSkillDistributionAuditSnapshot(revoked.SkillDistribution, revoked.ResolvedVersionID),
		}); auditErr != nil {
			return oops.E(oops.CodeUnexpected, auditErr, "log archived skill undistribution").LogError(ctx, logger)
		}
	}

	revokedLink, err := queries.RevokeSkillShareLink(ctx, repo.RevokeSkillShareLinkParams{
		ProjectID: *authCtx.ProjectID,
		SkillID:   skill.ID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "revoke skill share link during archive").LogError(ctx, logger)
	}
	if err == nil {
		if auditErr := s.audit.LogSkillShareLinkRevoke(ctx, dbtx, audit.LogSkillShareLinkRevokeEvent{
			OrganizationID:   authCtx.ActiveOrganizationID,
			ProjectID:        *authCtx.ProjectID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName: authCtx.Email,
			ActorSlug:        nil,
			SkillURN:         urn.NewSkill(skill.ID),
			SkillName:        skill.Name,
			SkillDisplayName: skill.DisplayName,
			ShareLinkURN:     urn.NewSkillShareLink(revokedLink.ID),
		}); auditErr != nil {
			return oops.E(oops.CodeUnexpected, auditErr, "log archived skill share link revoke").LogError(ctx, logger)
		}
	}

	archived, err := queries.ArchiveSkill(ctx, repo.ArchiveSkillParams{
		ProjectID: *authCtx.ProjectID,
		ID:        skill.ID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "archive skill").LogError(ctx, logger)
	}
	afterSnapshot := buildSkillAuditSnapshot(archived, state.LatestVersionID, state.VersionCount)

	if err := s.audit.LogSkillArchive(ctx, dbtx, audit.LogSkillArchiveEvent{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ProjectID:           *authCtx.ProjectID,
		Actor:               urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:    authCtx.Email,
		ActorSlug:           nil,
		SkillURN:            urn.NewSkill(archived.ID),
		SkillName:           archived.Name,
		SkillDisplayName:    archived.DisplayName,
		SkillSnapshotBefore: beforeSnapshot,
		SkillSnapshotAfter:  afterSnapshot,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log skill archive").LogError(ctx, logger)
	}
	if revokedPluginDistribution {
		if err := configwrite.Require(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
			return fmt.Errorf("authorize skill package distribution change: %w", err)
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit archive skill transaction").LogError(ctx, logger)
	}

	if revokedPluginDistribution {
		s.publishPluginPackagesIfConnected(ctx, authCtx)
	}

	return nil
}
