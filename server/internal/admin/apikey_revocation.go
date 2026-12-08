package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// PreviewAPIKeyRevocation lists the live API keys a staff revocation would
// revoke. It takes no row locks, so a preview never delays authentication's
// usage writes; the set can change before the operator confirms, and
// RevokeAPIKeys locks and rechecks every selected key. The transaction only
// lets target resolution and the listing share the helpers revocation uses,
// and is rolled back.
func (s *Service) PreviewAPIKeyRevocation(ctx context.Context, payload *gen.PreviewAPIKeyRevocationPayload) (*gen.AdminAPIKeyRevocationPreview, error) {
	logger := s.logger.With(attr.SlogEvent("admin.api_keys.revocation_preview"))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin api key revocation preview").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	target, err := s.apiKeyRevocationTarget(ctx, tx, payload.Scope, payload.Values)
	if err != nil {
		return nil, s.mapAPIKeyRevocationError(ctx, logger, err)
	}
	rows, err := keys.StaffListAPIKeysForRevocationTx(ctx, tx, target)
	if err != nil {
		return nil, s.mapAPIKeyRevocationError(ctx, logger, err)
	}

	return &gen.AdminAPIKeyRevocationPreview{Keys: s.revocableAPIKeys(rows)}, nil
}

// RevokeAPIKeys revokes the keys the operator selected (key_ids) from a staff
// target's preview, provided each is still live and still matches the target.
// Unselected keys are untouched. Each revoked key is
// soft-deleted, loses its policy grants and gets an api_key:revoke audit entry
// naming the staff operator, all in one transaction. API key authentication
// reads api_keys on every request and nothing caches a key in Redis, so the
// keys stop working the moment this commits.
func (s *Service) RevokeAPIKeys(ctx context.Context, payload *gen.RevokeAPIKeysPayload) (*gen.AdminAPIKeyRevocationResult, error) {
	logger := s.logger.With(attr.SlogEvent("admin.api_keys.revoke"))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin api key revocation").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	target, err := s.apiKeyRevocationTarget(ctx, tx, payload.Scope, payload.Values)
	if err != nil {
		return nil, s.mapAPIKeyRevocationError(ctx, logger, err)
	}

	selected := make([]uuid.UUID, 0, len(payload.KeyIds))
	for _, raw := range payload.KeyIds {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "key_ids must be API key IDs").LogWarn(ctx, logger)
		}
		selected = append(selected, id)
	}

	// Each audit entry names the operator, so a revocation without one is
	// refused rather than recorded as the system.
	if authCtx, ok := contextvalues.GetAdminAuthContext(ctx); !ok || authCtx == nil || authCtx.OIDCSubject == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "a staff operator is required to revoke api keys").LogWarn(ctx, logger)
	}
	actor, actorDisplayName, _ := adminActor(ctx)
	revoked, err := keys.StaffRevokeAPIKeysTx(ctx, tx, s.audit, target, selected, actor, actorDisplayName)
	if err != nil {
		return nil, s.mapAPIKeyRevocationError(ctx, logger, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit api key revocation").LogError(ctx, logger)
	}

	logger.InfoContext(ctx, "staff revoked api keys",
		attr.SlogValueAny(map[string]any{"scope": payload.Scope, "revoked_count": len(revoked)}),
	)

	return &gen.AdminAPIKeyRevocationResult{
		RevokedCount: len(revoked),
		RevokedKeys:  s.revocableAPIKeys(revoked),
	}, nil
}

var errAPIKeyRevocationOrganizationNotFound = errors.New("organization not found")

// apiKeyRevocationTarget resolves the operator's input. A key scope takes
// exactly one key ID or full key; projects are named by ID; organizations by
// ID or slug, resolved to IDs here so the revocation filters on the immutable
// column.
func (s *Service) apiKeyRevocationTarget(ctx context.Context, tx pgx.Tx, scope string, values []string) (keys.StaffRevocationTarget, error) {
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, nil, "values must not be blank")
		}
		trimmed = append(trimmed, value)
	}
	if len(trimmed) == 0 {
		return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, nil, "at least one value is required")
	}
	if len(trimmed) > keys.MaxStaffRevocationTargets {
		return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, nil, "at most %d values per revocation", keys.MaxStaffRevocationTargets)
	}

	switch scope {
	case "key":
		if len(trimmed) != 1 {
			return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, nil, "a key revocation names exactly one key")
		}
		target, err := keys.StaffKeyTarget(trimmed[0])
		if err != nil {
			return keys.StaffRevocationTarget{}, fmt.Errorf("key revocation target: %w", err)
		}
		return target, nil
	case "project":
		projectIDs := make([]uuid.UUID, 0, len(trimmed))
		for _, value := range trimmed {
			projectID, err := uuid.Parse(value)
			if err != nil {
				return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, err, "project %q must be a project ID", value)
			}
			projectIDs = append(projectIDs, projectID)
		}
		return keys.StaffProjectsTarget(projectIDs...), nil
	case "organization":
		organizationIDs := make([]string, 0, len(trimmed))
		for _, value := range trimmed {
			organization, err := repo.New(tx).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{ID: value, AllowSlug: true})
			if errors.Is(err, pgx.ErrNoRows) {
				return keys.StaffRevocationTarget{}, fmt.Errorf("%w: %q", errAPIKeyRevocationOrganizationNotFound, value)
			}
			if err != nil {
				return keys.StaffRevocationTarget{}, oops.E(oops.CodeUnexpected, err, "resolve organization")
			}
			organizationIDs = append(organizationIDs, organization.ID)
		}
		return keys.StaffOrganizationsTarget(organizationIDs...), nil
	default:
		return keys.StaffRevocationTarget{}, oops.E(oops.CodeBadRequest, nil, "scope must be one of key, project, organization")
	}
}

func (s *Service) mapAPIKeyRevocationError(ctx context.Context, logger *slog.Logger, err error) error {
	var shareable *oops.ShareableError
	switch {
	case errors.As(err, &shareable):
		return shareable
	case errors.Is(err, keys.ErrInvalidStaffRevocationTarget):
		return oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, logger)
	case errors.Is(err, keys.ErrStaffRevocationChanged):
		return oops.E(oops.CodeConflict, err, "a selected key was revoked, expired or no longer matches this target since the preview; find keys again before revoking").LogWarn(ctx, logger)
	case errors.Is(err, keys.ErrStaffRevocationTooLarge):
		return oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errAPIKeyRevocationOrganizationNotFound):
		return oops.E(oops.CodeNotFound, err, "%s", err.Error()).LogWarn(ctx, logger)
	default:
		return oops.E(oops.CodeUnexpected, err, "revoke api keys").LogError(ctx, logger)
	}
}

func (s *Service) revocableAPIKeys(rows []keysrepo.StaffListAPIKeysForRevocationRow) []*gen.AdminRevocableAPIKey {
	out := make([]*gen.AdminRevocableAPIKey, 0, len(rows))
	for _, row := range rows {
		kind := "legacy"
		if row.SubjectUrn.Valid {
			kind = "agent"
		}
		key := &gen.AdminRevocableAPIKey{
			ID:                   row.ID.String(),
			OrganizationID:       row.OrganizationID,
			OrganizationInternal: s.staffOrg.Is(row.OrganizationID),
			ProjectID:            nil,
			ProjectName:          conv.FromPGText[string](row.ProjectName),
			ProjectSlug:          conv.FromPGText[string](row.ProjectSlug),
			Name:                 row.Name,
			KeyPrefix:            row.KeyPrefix,
			Scopes:               row.Scopes,
			Kind:                 kind,
			LitellmInstanceName:  conv.FromPGText[string](row.LitellmInstanceName),
			CreatedByEmail:       conv.FromPGText[string](row.CreatedByEmail),
			CreatedAt:            row.CreatedAt.Time.UTC().Format("2006-01-02T15:04:05.999999Z07:00"),
			LastAccessedAt:       nil,
			ExpiresAt:            nil,
		}
		if row.ProjectID.Valid {
			key.ProjectID = conv.PtrEmpty(row.ProjectID.UUID.String())
		}
		if row.LastAccessedAt.Valid {
			key.LastAccessedAt = conv.PtrEmpty(row.LastAccessedAt.Time.UTC().Format("2006-01-02T15:04:05.999999Z07:00"))
		}
		if row.ExpiresAt.Valid {
			key.ExpiresAt = conv.PtrEmpty(row.ExpiresAt.Time.UTC().Format("2006-01-02T15:04:05.999999Z07:00"))
		}
		out = append(out, key)
	}
	return out
}

// SearchAPIKeyRevocationTargets finds the projects or organizations a staff
// revocation can name, so the operator picks them by name instead of pasting
// IDs. Each carries its live key count and whether it is internal (owned by
// the Speakeasy staff organization).
func (s *Service) SearchAPIKeyRevocationTargets(ctx context.Context, payload *gen.SearchAPIKeyRevocationTargetsPayload) (*gen.AdminAPIKeyRevocationTargets, error) {
	logger := s.logger.With(attr.SlogEvent("admin.api_keys.revocation_targets"))

	query := pgtype.Text{String: "", Valid: false}
	if payload.Q != nil && strings.TrimSpace(*payload.Q) != "" {
		query = conv.ToPGText(strings.TrimSpace(*payload.Q))
	}
	limit := conv.SafeInt32(payload.Limit)

	switch payload.Scope {
	case "organization":
		rows, err := repo.New(s.db).AdminSearchAPIKeyRevocationOrganizations(ctx, repo.AdminSearchAPIKeyRevocationOrganizationsParams{Q: query, RowLimit: limit})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "search organizations").LogError(ctx, logger)
		}
		targets := make([]*gen.AdminAPIKeyRevocationTarget, 0, len(rows))
		for _, row := range rows {
			targets = append(targets, &gen.AdminAPIKeyRevocationTarget{
				ID:               row.ID,
				Name:             row.Name,
				Slug:             row.Slug,
				OrganizationID:   row.ID,
				OrganizationName: row.Name,
				OrganizationSlug: row.Slug,
				Internal:         s.staffOrg.Is(row.ID),
				LiveKeyCount:     row.LiveKeyCount,
			})
		}
		return &gen.AdminAPIKeyRevocationTargets{Targets: targets}, nil
	case "project":
		rows, err := repo.New(s.db).AdminSearchAPIKeyRevocationProjects(ctx, repo.AdminSearchAPIKeyRevocationProjectsParams{Q: query, RowLimit: limit})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "search projects").LogError(ctx, logger)
		}
		targets := make([]*gen.AdminAPIKeyRevocationTarget, 0, len(rows))
		for _, row := range rows {
			targets = append(targets, &gen.AdminAPIKeyRevocationTarget{
				ID:               row.ID.String(),
				Name:             row.Name,
				Slug:             row.Slug,
				OrganizationID:   row.OrganizationID,
				OrganizationName: row.OrganizationName,
				OrganizationSlug: row.OrganizationSlug,
				Internal:         s.staffOrg.Is(row.OrganizationID),
				LiveKeyCount:     row.LiveKeyCount,
			})
		}
		return &gen.AdminAPIKeyRevocationTargets{Targets: targets}, nil
	default:
		return nil, oops.E(oops.CodeBadRequest, nil, "scope must be project or organization").LogWarn(ctx, logger)
	}
}
