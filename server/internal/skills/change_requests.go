package skills

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Change request states stored in skill_change_requests.status.
const (
	ChangeRequestOpen   = "open"
	ChangeRequestMerged = "merged"
	ChangeRequestClosed = "closed"
)

// The schema documents the same limits on skill_change_requests.
const (
	maxChangeRequestTitleRunes       = 200
	maxChangeRequestDescriptionRunes = 4000
)

// changeRequestTarget is an authenticated request aimed at one skill.
type changeRequestTarget struct {
	authCtx *contextvalues.AuthContext
	logger  *slog.Logger
	skillID uuid.UUID
}

func (s *Service) changeRequestTarget(ctx context.Context, rawSkillID string) (changeRequestTarget, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return changeRequestTarget{}, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)
	skillID, err := uuid.Parse(rawSkillID)
	if err != nil {
		return changeRequestTarget{}, oops.E(oops.CodeBadRequest, nil, "invalid skill id")
	}
	return changeRequestTarget{authCtx: authCtx, logger: logger, skillID: skillID}, nil
}

// requireChangeRequestWrite checks write access to the project's skills and
// read access to this skill. Every change request handler returns the draft it
// acted on, so a writer the skill excludes from reading is refused before
// anything changes, as List and Get File refuse them.
func (s *Service) requireChangeRequestWrite(ctx context.Context, authCtx *contextvalues.AuthContext, skillID uuid.UUID) error {
	if err := s.requireAccess(ctx, authCtx, authz.SkillCollection.Write); err != nil {
		return err
	}
	return s.requireSkillReadGrant(ctx, *authCtx.ProjectID, skillID.String())
}

// requireLatestRevision refuses an edit or merge made against a revision of
// the change request other than the latest, so nobody merges or overwrites a
// draft they have not seen.
func requireLatestRevision(row repo.SkillChangeRequest, revision int64) error {
	if row.Revision != revision {
		return oops.E(oops.CodeConflict, nil, "the change request was edited after you opened it; reload it and try again")
	}
	return nil
}

// requireWrittenAgainstCurrent refuses a draft its author wrote against a
// version other than the skill's current one. The check runs under the skill
// lock, so the version cannot move between the check and the write.
func requireWrittenAgainstCurrent(rawBaseVersionID *string, currentVersionID uuid.UUID) error {
	if rawBaseVersionID == nil {
		return nil
	}
	baseVersionID, err := uuid.Parse(*rawBaseVersionID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, nil, "invalid base version id")
	}
	if baseVersionID != currentVersionID {
		return oops.E(oops.CodeConflict, nil, "the skill changed after you started this edit; reload it and try again")
	}
	return nil
}

func parseChangeRequestID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, nil, "invalid change request id")
	}
	return id, nil
}

// normalizeChangeRequestText trims the title and description of a change
// request and enforces their limits.
func normalizeChangeRequestText(rawTitle string, rawDescription *string) (string, *string, error) {
	title := strings.TrimSpace(rawTitle)
	if title == "" {
		return "", nil, oops.E(oops.CodeBadRequest, nil, "a change request needs a title")
	}
	if utf8.RuneCountInString(title) > maxChangeRequestTitleRunes {
		return "", nil, oops.E(oops.CodeBadRequest, nil, "change request title must be at most %d characters", maxChangeRequestTitleRunes)
	}
	if rawDescription == nil {
		return title, nil, nil
	}
	description := strings.TrimSpace(*rawDescription)
	if description == "" {
		return title, nil, nil
	}
	if utf8.RuneCountInString(description) > maxChangeRequestDescriptionRunes {
		return "", nil, oops.E(oops.CodeBadRequest, nil, "change request description must be at most %d characters", maxChangeRequestDescriptionRunes)
	}
	return title, &description, nil
}

// lockSkillForChangeRequest locks the skill row, which every write to the
// skill's versions and change requests takes first.
func lockSkillForChangeRequest(ctx context.Context, logger *slog.Logger, queries *repo.Queries, projectID, skillID uuid.UUID) (repo.Skill, error) {
	skill, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: projectID, ID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return repo.Skill{}, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return repo.Skill{}, oops.E(oops.CodeUnexpected, err, "lock skill for change request").LogError(ctx, logger)
	}
	return skill, nil
}

func lockOpenChangeRequest(ctx context.Context, logger *slog.Logger, queries *repo.Queries, projectID, skillID, id uuid.UUID) (repo.SkillChangeRequest, error) {
	row, err := queries.GetSkillChangeRequestForUpdate(ctx, repo.GetSkillChangeRequestForUpdateParams{ProjectID: projectID, SkillID: skillID, ID: id})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return repo.SkillChangeRequest{}, oops.E(oops.CodeNotFound, nil, "change request not found")
	case err != nil:
		return repo.SkillChangeRequest{}, oops.E(oops.CodeUnexpected, err, "lock change request").LogError(ctx, logger)
	}
	if row.Status != ChangeRequestOpen {
		return repo.SkillChangeRequest{}, oops.E(oops.CodeConflict, nil, "change request was already %s", row.Status)
	}
	return row, nil
}

// currentSkillVersion returns the skill's current version, the base a change
// request is written against.
func currentSkillVersion(ctx context.Context, logger *slog.Logger, queries *repo.Queries, projectID, skillID uuid.UUID) (uuid.UUID, error) {
	state, err := loadDerivedSkillState(ctx, queries, projectID, skillID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "load skill state for change request").LogError(ctx, logger)
	}
	if err != nil || state.LatestVersionID == uuid.Nil {
		return uuid.Nil, oops.E(oops.CodeConflict, nil, "skill has no version to propose a change to")
	}
	return state.LatestVersionID, nil
}

// loadChangeRequestEntries returns the validated supporting files a change
// request holds.
func loadChangeRequestEntries(ctx context.Context, queries *repo.Queries, projectID, changeRequestID uuid.UUID) ([]skilltree.Entry, error) {
	rows, err := queries.ListSkillChangeRequestFiles(ctx, repo.ListSkillChangeRequestFilesParams{ProjectID: projectID, ChangeRequestID: changeRequestID})
	if err != nil {
		return nil, fmt.Errorf("list change request files: %w", err)
	}
	files := make([]skilltree.File, len(rows))
	for i, row := range rows {
		files[i] = skilltree.File{Path: row.Path, Content: row.Content, ContentType: row.ContentType}
	}
	validated, err := validateSkillFiles(files)
	if err != nil {
		return nil, fmt.Errorf("validate change request files: %w", err)
	}
	return validated.entries, nil
}

func insertChangeRequestFiles(ctx context.Context, queries *repo.Queries, projectID, changeRequestID uuid.UUID, entries []skilltree.Entry) error {
	for _, entry := range entries {
		if err := queries.CreateSkillChangeRequestFile(ctx, repo.CreateSkillChangeRequestFileParams{
			Path:            entry.Path,
			Content:         entry.Content,
			Sha256:          entry.SHA256,
			SizeBytes:       entry.Size,
			ContentType:     entry.ContentType,
			ProjectID:       projectID,
			ChangeRequestID: changeRequestID,
		}); err != nil {
			return fmt.Errorf("create change request file %q: %w", entry.Path, err)
		}
	}
	return nil
}

// requireProposalDiffers refuses a proposal whose tree is the skill's current
// version: merging it would record nothing.
func requireProposalDiffers(ctx context.Context, logger *slog.Logger, queries *repo.Queries, projectID, skillID, currentVersionID uuid.UUID, parsed parsedSkillManifest) error {
	matched, err := queries.GetSkillVersionByHash(ctx, repo.GetSkillVersionByHashParams{
		ProjectID: projectID, SkillID: skillID, CanonicalSha256: parsed.CanonicalSHA256,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "compare change request with current version").LogError(ctx, logger)
	case matched.ID == currentVersionID:
		return oops.E(oops.CodeBadRequest, nil, "the proposed content is identical to the skill's current version")
	}
	return nil
}

func changeRequestAuditEvent(authCtx *contextvalues.AuthContext, skill repo.Skill, row repo.SkillChangeRequest) audit.LogSkillChangeRequestEvent {
	var mergedVersionID *uuid.UUID
	if row.MergedVersionID.Valid {
		mergedVersionID = &row.MergedVersionID.UUID
	}
	return audit.LogSkillChangeRequestEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		SkillURN:         urn.NewSkill(skill.ID),
		SkillName:        skill.Name,
		SkillDisplayName: skill.DisplayName,
		ChangeRequestMetadata: audit.SkillChangeRequestMetadata{
			ChangeRequestID: row.ID,
			Title:           row.Title,
			BaseVersionID:   row.BaseVersionID,
			Revision:        row.Revision,
			MergedVersionID: mergedVersionID,
		},
	}
}

func (s *Service) CreateChangeRequest(ctx context.Context, payload *gen.CreateChangeRequestPayload) (*types.SkillChangeRequest, error) {
	target, err := s.changeRequestTarget(ctx, payload.ID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireChangeRequestWrite(ctx, authCtx, target.skillID); err != nil {
		return nil, err
	}
	title, description, err := normalizeChangeRequestText(payload.Title, payload.Description)
	if err != nil {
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
		return nil, oops.E(oops.CodeUnexpected, err, "begin create change request transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := lockSkillForChangeRequest(ctx, logger, queries, *authCtx.ProjectID, target.skillID)
	if err != nil {
		return nil, err
	}
	if skill.Name != parsed.Name {
		return nil, oops.E(oops.CodeInvalid, nil, "manifest name does not match the skill")
	}
	baseVersionID, err := currentSkillVersion(ctx, logger, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, err
	}
	if err := requireWrittenAgainstCurrent(payload.BaseVersionID, baseVersionID); err != nil {
		return nil, err
	}
	// Omitted files carry the current version's supporting files forward, so
	// a change request always holds the complete proposed set.
	entries, err := files.resolve(ctx, queries, *authCtx.ProjectID, skill.ID, uuid.NullUUID{UUID: baseVersionID, Valid: true})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve change request files").LogError(ctx, logger)
	}
	parsed, err = parsed.withSupportingFiles(entries)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "digest change request files").LogError(ctx, logger)
	}
	if err := requireProposalDiffers(ctx, logger, queries, *authCtx.ProjectID, skill.ID, baseVersionID, parsed); err != nil {
		return nil, err
	}

	row, err := queries.CreateSkillChangeRequest(ctx, repo.CreateSkillChangeRequestParams{
		Title:           title,
		Description:     conv.PtrToPGText(description),
		Content:         parsed.RawContent,
		CanonicalSha256: parsed.CanonicalSHA256,
		RawSha256:       parsed.RawSHA256,
		CreatedByUserID: authCtx.UserID,
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skill.ID,
		BaseVersionID:   baseVersionID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create change request").LogError(ctx, logger)
	}
	if err := insertChangeRequestFiles(ctx, queries, *authCtx.ProjectID, row.ID, entries); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create change request files").LogError(ctx, logger)
	}
	if err := s.audit.LogSkillChangeRequestOpen(ctx, dbtx, changeRequestAuditEvent(authCtx, skill, row)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log change request").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit create change request transaction").LogError(ctx, logger)
	}

	return mv.BuildSkillChangeRequestView(row, skillFileViews(entries), baseVersionID), nil
}

func (s *Service) UpdateChangeRequest(ctx context.Context, payload *gen.UpdateChangeRequestPayload) (*types.SkillChangeRequest, error) {
	target, err := s.changeRequestTarget(ctx, payload.ID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireChangeRequestWrite(ctx, authCtx, target.skillID); err != nil {
		return nil, err
	}
	changeRequestID, err := parseChangeRequestID(payload.ChangeRequestID)
	if err != nil {
		return nil, err
	}
	title, description, err := normalizeChangeRequestText(payload.Title, payload.Description)
	if err != nil {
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
		return nil, oops.E(oops.CodeUnexpected, err, "begin update change request transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := lockSkillForChangeRequest(ctx, logger, queries, *authCtx.ProjectID, target.skillID)
	if err != nil {
		return nil, err
	}
	if skill.Name != parsed.Name {
		return nil, oops.E(oops.CodeInvalid, nil, "manifest name does not match the skill")
	}
	existing, err := lockOpenChangeRequest(ctx, logger, queries, *authCtx.ProjectID, skill.ID, changeRequestID)
	if err != nil {
		return nil, err
	}
	if err := requireLatestRevision(existing, payload.Revision); err != nil {
		return nil, err
	}
	currentVersionID, err := currentSkillVersion(ctx, logger, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, err
	}

	// Omitted files keep the files the change request already proposes.
	entries := files.entries
	if !files.explicit {
		entries, err = loadChangeRequestEntries(ctx, queries, *authCtx.ProjectID, existing.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "load change request files").LogError(ctx, logger)
		}
	}
	parsed, err = parsed.withSupportingFiles(entries)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "digest change request files").LogError(ctx, logger)
	}
	// The draft keeps its base unless the editor marks it as written against
	// the current version. Stamping a stale draft current on an ordinary edit
	// would let its merge silently undo the versions recorded since.
	baseVersionID := existing.BaseVersionID
	if payload.BaseVersionID != nil {
		if err := requireWrittenAgainstCurrent(payload.BaseVersionID, currentVersionID); err != nil {
			return nil, err
		}
		baseVersionID = currentVersionID
	}
	treeChanged := parsed.CanonicalSHA256 != existing.CanonicalSha256 || parsed.RawSHA256 != existing.RawSha256
	if treeChanged || baseVersionID != existing.BaseVersionID {
		if err := requireProposalDiffers(ctx, logger, queries, *authCtx.ProjectID, skill.ID, currentVersionID, parsed); err != nil {
			return nil, err
		}
	}

	row, err := queries.UpdateSkillChangeRequest(ctx, repo.UpdateSkillChangeRequestParams{
		Title:           title,
		Description:     conv.PtrToPGText(description),
		Content:         parsed.RawContent,
		CanonicalSha256: parsed.CanonicalSHA256,
		RawSha256:       parsed.RawSHA256,
		BaseVersionID:   baseVersionID,
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skill.ID,
		ID:              existing.ID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "update change request").LogError(ctx, logger)
	}
	if files.explicit {
		if err := queries.DeleteSkillChangeRequestFiles(ctx, repo.DeleteSkillChangeRequestFilesParams{ProjectID: *authCtx.ProjectID, ChangeRequestID: row.ID}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "replace change request files").LogError(ctx, logger)
		}
		if err := insertChangeRequestFiles(ctx, queries, *authCtx.ProjectID, row.ID, entries); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "create change request files").LogError(ctx, logger)
		}
	}
	if err := s.audit.LogSkillChangeRequestUpdate(ctx, dbtx, changeRequestAuditEvent(authCtx, skill, row)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log change request update").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit update change request transaction").LogError(ctx, logger)
	}

	return mv.BuildSkillChangeRequestView(row, skillFileViews(entries), currentVersionID), nil
}

func (s *Service) MergeChangeRequest(ctx context.Context, payload *gen.MergeChangeRequestPayload) (*gen.MergeSkillChangeRequestResult, error) {
	target, err := s.changeRequestTarget(ctx, payload.ID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireChangeRequestWrite(ctx, authCtx, target.skillID); err != nil {
		return nil, err
	}
	changeRequestID, err := parseChangeRequestID(payload.ChangeRequestID)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin merge change request transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	// A merge writes a version, so it takes the same locks, in the same
	// order, as Create: the skill name, then the skill row. The name is
	// read first without a lock; the locked row is checked against it below.
	unlocked, err := queries.GetSkill(ctx, repo.GetSkillParams{ProjectID: *authCtx.ProjectID, ID: target.skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get skill for change request merge").LogError(ctx, logger)
	}
	if err := queries.LockSkillName(ctx, repo.LockSkillNameParams{ProjectID: *authCtx.ProjectID, Name: unlocked.Name}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock skill name").LogError(ctx, logger)
	}
	skill, err := lockSkillForChangeRequest(ctx, logger, queries, *authCtx.ProjectID, target.skillID)
	if err != nil {
		return nil, err
	}
	existing, err := lockOpenChangeRequest(ctx, logger, queries, *authCtx.ProjectID, skill.ID, changeRequestID)
	if err != nil {
		return nil, err
	}
	if err := requireLatestRevision(existing, payload.Revision); err != nil {
		return nil, err
	}
	currentVersionID, err := currentSkillVersion(ctx, logger, queries, *authCtx.ProjectID, skill.ID)
	if err != nil {
		return nil, err
	}
	// The proposal is a complete tree written against its base. Recording it
	// over a newer version would silently undo whatever that version changed.
	if existing.BaseVersionID != currentVersionID {
		return nil, oops.E(oops.CodeConflict, nil, "the skill changed after this change was proposed; update the change request before merging it")
	}

	parsed, err := parseSkillManifest(existing.Content)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "parse change request manifest").LogError(ctx, logger)
	}
	if skill.Name != parsed.Name {
		return nil, oops.E(oops.CodeConflict, nil, "the skill was renamed after this change was proposed; update the change request before merging it")
	}
	entries, err := loadChangeRequestEntries(ctx, queries, *authCtx.ProjectID, existing.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load change request files").LogError(ctx, logger)
	}
	parsed, err = parsed.withSupportingFiles(entries)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "digest change request files").LogError(ctx, logger)
	}

	// The merged version derives from the version the change was written
	// against, which the stale check above proved is the current one.
	result, contentChanged, err := s.recordVersion(ctx, dbtx, queries, authCtx, logger, skill, parsed, false, false, uuid.NullUUID{UUID: existing.BaseVersionID, Valid: true})
	if err != nil {
		return nil, err
	}
	if !result.CreatedVersion {
		// The tree equals a version the skill already has. recordVersion
		// leaves the current version alone in that case, so there is nothing
		// a merge could honestly report.
		return nil, oops.E(oops.CodeConflict, nil, "the proposed content matches an existing version of the skill; restore that version instead, or close the change request")
	}
	mergedVersionID, err := uuid.Parse(result.Version.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "parse merged skill version id").LogError(ctx, logger)
	}

	row, err := queries.ResolveSkillChangeRequest(ctx, repo.ResolveSkillChangeRequestParams{
		Status:           ChangeRequestMerged,
		ResolvedByUserID: pgtype.Text{String: authCtx.UserID, Valid: true},
		MergedVersionID:  uuid.NullUUID{UUID: mergedVersionID, Valid: true},
		ProjectID:        *authCtx.ProjectID,
		SkillID:          skill.ID,
		ID:               existing.ID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "mark change request merged").LogError(ctx, logger)
	}
	// The recorded version now holds the files.
	if err := queries.DeleteSkillChangeRequestFiles(ctx, repo.DeleteSkillChangeRequestFilesParams{ProjectID: *authCtx.ProjectID, ChangeRequestID: row.ID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "remove merged change request files").LogError(ctx, logger)
	}
	if err := s.audit.LogSkillChangeRequestMerge(ctx, dbtx, changeRequestAuditEvent(authCtx, skill, row)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log change request merge").LogError(ctx, logger)
	}
	if contentChanged {
		// A support session must not change a skill whose package is published.
		if err := guardSkillPackageContent(ctx, dbtx, *authCtx.ProjectID, skill.ID, true); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, dbtx, *authCtx.ProjectID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock skill package content").LogError(ctx, logger)
		}
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit merge change request transaction").LogError(ctx, logger)
	}
	if contentChanged {
		s.signalPluginPublishForSkills(ctx, authCtx, []uuid.UUID{skill.ID}, true)
	}

	return &gen.MergeSkillChangeRequestResult{
		ChangeRequest: mv.BuildSkillChangeRequestView(row, nil, mergedVersionID),
		Skill:         result.Skill,
		Version:       result.Version,
	}, nil
}

func (s *Service) CloseChangeRequest(ctx context.Context, payload *gen.CloseChangeRequestPayload) (*types.SkillChangeRequest, error) {
	target, err := s.changeRequestTarget(ctx, payload.ID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireChangeRequestWrite(ctx, authCtx, target.skillID); err != nil {
		return nil, err
	}
	changeRequestID, err := parseChangeRequestID(payload.ChangeRequestID)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin close change request transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	skill, err := lockSkillForChangeRequest(ctx, logger, queries, *authCtx.ProjectID, target.skillID)
	if err != nil {
		return nil, err
	}
	existing, err := lockOpenChangeRequest(ctx, logger, queries, *authCtx.ProjectID, skill.ID, changeRequestID)
	if err != nil {
		return nil, err
	}
	row, err := queries.ResolveSkillChangeRequest(ctx, repo.ResolveSkillChangeRequestParams{
		Status:           ChangeRequestClosed,
		ResolvedByUserID: pgtype.Text{String: authCtx.UserID, Valid: true},
		MergedVersionID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ProjectID:        *authCtx.ProjectID,
		SkillID:          skill.ID,
		ID:               existing.ID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "close change request").LogError(ctx, logger)
	}
	fileRows, err := queries.ListSkillChangeRequestFileMetadata(ctx, repo.ListSkillChangeRequestFileMetadataParams{
		ProjectID: *authCtx.ProjectID, ChangeRequestIds: []uuid.UUID{row.ID},
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list closed change request files").LogError(ctx, logger)
	}
	if err := s.audit.LogSkillChangeRequestClose(ctx, dbtx, changeRequestAuditEvent(authCtx, skill, row)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log change request close").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit close change request transaction").LogError(ctx, logger)
	}

	return mv.BuildSkillChangeRequestView(row, mv.GroupSkillChangeRequestFiles(fileRows)[row.ID], uuid.Nil), nil
}

func (s *Service) ListChangeRequests(ctx context.Context, payload *gen.ListChangeRequestsPayload) (*gen.ListSkillChangeRequestsResult, error) {
	target, err := s.changeRequestTarget(ctx, payload.ID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireSkillReadAccess(ctx, authCtx, target.skillID.String()); err != nil {
		return nil, err
	}

	cursorCreatedAt := conv.PtrToPGTimestamptz(nil)
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.Cursor != nil {
		createdAt, id, decodeErr := decodeCreatedAtIDCursor(*payload.Cursor)
		if decodeErr != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid change request cursor")
		}
		cursorCreatedAt = conv.ToPGTimestamptz(createdAt)
		cursorID = uuid.NullUUID{UUID: id, Valid: true}
	}

	queries := repo.New(s.db)
	if _, err := queries.GetSkill(ctx, repo.GetSkillParams{ProjectID: *authCtx.ProjectID, ID: target.skillID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, nil, "skill not found")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get skill for change requests").LogError(ctx, logger)
	}
	rows, err := queries.ListSkillChangeRequests(ctx, repo.ListSkillChangeRequestsParams{
		ProjectID:       *authCtx.ProjectID,
		SkillID:         target.skillID,
		Status:          payload.Status,
		CursorCreatedAt: cursorCreatedAt,
		CursorID:        cursorID,
		PageLimit:       conv.SafeInt32(payload.Limit + 1),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list change requests").LogError(ctx, logger)
	}
	hasMore := len(rows) > payload.Limit
	if hasMore {
		rows = rows[:payload.Limit]
	}

	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	fileRows, err := queries.ListSkillChangeRequestFileMetadata(ctx, repo.ListSkillChangeRequestFileMetadataParams{
		ProjectID: *authCtx.ProjectID, ChangeRequestIds: ids,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list change request files").LogError(ctx, logger)
	}
	files := mv.GroupSkillChangeRequestFiles(fileRows)

	latestVersionID := uuid.Nil
	state, err := loadDerivedSkillState(ctx, queries, *authCtx.ProjectID, target.skillID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load skill state for change requests").LogError(ctx, logger)
	default:
		latestVersionID = state.LatestVersionID
	}

	views := make([]*types.SkillChangeRequest, len(rows))
	for i, row := range rows {
		views[i] = mv.BuildSkillChangeRequestView(row, files[row.ID], latestVersionID)
	}
	var nextCursor *string
	if hasMore {
		last := rows[len(rows)-1]
		encoded := encodeCreatedAtIDCursor(last.CreatedAt.Time, last.ID)
		nextCursor = &encoded
	}
	return &gen.ListSkillChangeRequestsResult{ChangeRequests: views, NextCursor: nextCursor}, nil
}

func (s *Service) GetChangeRequestFile(ctx context.Context, payload *gen.GetChangeRequestFilePayload) (*types.SkillVersionFileContent, error) {
	target, err := s.changeRequestTarget(ctx, payload.SkillID)
	if err != nil {
		return nil, err
	}
	authCtx, logger := target.authCtx, target.logger
	if err := s.requireSkillReadAccess(ctx, authCtx, target.skillID.String()); err != nil {
		return nil, err
	}
	changeRequestID, err := parseChangeRequestID(payload.ChangeRequestID)
	if err != nil {
		return nil, err
	}

	queries := repo.New(s.db)
	if err := requireSkillForVersionFile(ctx, logger, queries, *authCtx.ProjectID, target.skillID); err != nil {
		return nil, err
	}
	file, err := queries.GetSkillChangeRequestFile(ctx, repo.GetSkillChangeRequestFileParams{
		ProjectID:       *authCtx.ProjectID,
		SkillID:         target.skillID,
		ChangeRequestID: changeRequestID,
		Path:            payload.Path,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "change request file not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get change request file").LogError(ctx, logger)
	}

	return &types.SkillVersionFileContent{
		Path:        file.Path,
		ContentType: file.ContentType,
		Sha256:      file.Sha256,
		SizeBytes:   file.SizeBytes,
		Content:     file.Content,
	}, nil
}
