package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

var ErrInvalidCapture = errors.New("invalid captured skill manifest")
var ErrCaptureHashConflict = errors.New("captured skill raw hash conflicts with an existing alias")

type CaptureResult struct {
	SkillID        uuid.UUID
	SkillVersionID uuid.UUID
	CreatedSkill   bool
	CreatedVersion bool
}

// CaptureSkillContent materializes an observed manifest without changing an
// existing skill's presentation or emitting a user-authored audit event.
func CaptureSkillContent(ctx context.Context, db *pgxpool.Pool, projectID uuid.UUID, content string) (*CaptureResult, error) {
	parsed, err := parseSkillManifest(content)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidCapture, manifestErrorMessage(err))
	}
	metadata, err := json.Marshal(parsed.Metadata)
	if err != nil {
		return nil, fmt.Errorf("encode captured skill metadata: %w", err)
	}
	validationErrors, err := json.Marshal(parsed.ValidationErrors)
	if err != nil {
		return nil, fmt.Errorf("encode captured skill validation errors: %w", err)
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin captured skill transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	queries := repo.New(tx)
	if err := queries.LockSkillObservationReconciliation(ctx, projectID); err != nil {
		return nil, fmt.Errorf("lock skill observation reconciliation: %w", err)
	}
	resolved, err := queries.ResolveSkillObservationVersions(ctx, repo.ResolveSkillObservationVersionsParams{
		ProjectID: projectID, RawSha256s: []string{parsed.RawSHA256},
	})
	if err != nil {
		return nil, fmt.Errorf("resolve captured skill hash: %w", err)
	}

	var skill repo.Skill
	var version repo.SkillVersion
	createdSkill, createdVersion := false, false
	switch len(resolved) {
	case 0:
		if err := queries.LockSkillName(ctx, repo.LockSkillNameParams{ProjectID: projectID, Name: parsed.Name}); err != nil {
			return nil, fmt.Errorf("lock captured skill name: %w", err)
		}
		skill, err = queries.GetSkillByNameForUpdate(ctx, repo.GetSkillByNameForUpdateParams{ProjectID: projectID, Name: parsed.Name})
		if errors.Is(err, pgx.ErrNoRows) {
			skill, err = queries.CreateCapturedSkill(ctx, repo.CreateCapturedSkillParams{
				ProjectID: projectID, Name: parsed.Name, DisplayName: parsed.DisplayName, Summary: conv.PtrToPGText(parsed.Description),
			})
			if errors.Is(err, pgx.ErrNoRows) {
				skill, err = queries.GetSkillByNameForUpdate(ctx, repo.GetSkillByNameForUpdateParams{ProjectID: projectID, Name: parsed.Name})
			} else if err == nil {
				createdSkill = true
			}
		}
		if err != nil {
			return nil, fmt.Errorf("resolve captured skill: %w", err)
		}
		// A version written with supporting files has a tree digest that
		// covers more than SKILL.md, so the manifest-only digest below would
		// miss it and insert a fileless version that then becomes current.
		// Match it by its exact SKILL.md bytes first.
		known, knownErr := queries.ListSkillVersionsByRawHash(ctx, repo.ListSkillVersionsByRawHashParams{
			ProjectID: projectID, SkillID: skill.ID, RawSha256: parsed.RawSHA256,
		})
		if knownErr != nil {
			return nil, fmt.Errorf("find captured skill versions by raw hash: %w", knownErr)
		}
		manifestOnlyKnown := slices.ContainsFunc(known, func(row repo.ListSkillVersionsByRawHashRow) bool {
			return row.CanonicalSha256 == parsed.CanonicalSHA256
		})
		switch {
		case len(known) > 1:
			// Several trees share this SKILL.md, a fileless version among
			// them or not, so the capture cannot tell which one it saw. Leave
			// the observation unassigned rather than guess.
			return nil, ErrCaptureHashConflict
		case manifestOnlyKnown:
			// Fall through to the manifest-only digest, which finds the
			// fileless version.
		case len(known) == 0:
			// No version has these exact bytes. One with supporting files
			// may still hold a canonically equal SKILL.md (CRLF line
			// endings, say); reuse it rather than make a fileless version
			// current, and leave an ambiguous capture unassigned.
			version, err = canonicalTreeMatch(ctx, queries, projectID, skill.ID, parsed)
			if err != nil {
				return nil, err
			}
		default:
			version, err = queries.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{
				ProjectID: projectID, SkillVersionID: known[0].ID,
			})
			if err != nil {
				return nil, fmt.Errorf("load captured skill version by raw hash: %w", err)
			}
		}
		if version.ID != uuid.Nil {
			break
		}
		version, err = queries.CreateSkillVersion(ctx, repo.CreateSkillVersionParams{
			Content: parsed.RawContent, CanonicalSha256: parsed.CanonicalSHA256, RawSha256: parsed.RawSHA256,
			Description: conv.PtrToPGText(parsed.Description), Metadata: metadata, SpecValid: parsed.SpecValid,
			ValidationErrors: validationErrors, CreatedByUserID: "system", ProjectID: projectID, SkillID: skill.ID,
		})
		createdVersion = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			version, err = queries.GetSkillVersionByHash(ctx, repo.GetSkillVersionByHashParams{
				ProjectID: projectID, SkillID: skill.ID, CanonicalSha256: parsed.CanonicalSHA256,
			})
		}
		if err != nil {
			return nil, fmt.Errorf("create captured skill version: %w", err)
		}
	case 1:
		skill, err = queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{
			ProjectID: projectID, ID: resolved[0].SkillID,
		})
		if err == nil {
			version, err = queries.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{
				ProjectID: projectID, SkillVersionID: resolved[0].SkillVersionID,
			})
		}
		if err != nil {
			return nil, fmt.Errorf("load captured skill by hash: %w", err)
		}
		// A files-only version committed while this capture waited for the
		// skill's row lock shares these SKILL.md bytes, and the alias can no
		// longer tell the two trees apart. Resolve again under the lock.
		recheck, err := queries.ResolveSkillObservationVersions(ctx, repo.ResolveSkillObservationVersionsParams{
			ProjectID: projectID, RawSha256s: []string{parsed.RawSHA256},
		})
		if err != nil {
			return nil, fmt.Errorf("recheck captured skill hash: %w", err)
		}
		if len(recheck) != 1 || recheck[0].SkillVersionID != resolved[0].SkillVersionID {
			return nil, ErrCaptureHashConflict
		}
	default:
		return nil, ErrCaptureHashConflict
	}
	// The raw hash alias records the digest of the version it resolves to.
	// For a version with supporting files that is its tree digest, which is
	// not the captured manifest's own digest, so use it whenever the version's
	// SKILL.md is canonically the captured one, however the version was found.
	// Otherwise keep the manifest digest, so an alias that belongs to
	// different content is still reported as a conflict.
	aliasCanonicalSHA256 := parsed.CanonicalSHA256
	if sameCapturedManifest(version, parsed) {
		aliasCanonicalSHA256 = version.CanonicalSha256
	}
	if createdVersion {
		if err := queries.InsertCapturedSkillVersionOrigin(ctx, repo.InsertCapturedSkillVersionOriginParams{
			ProjectID: projectID, SkillID: skill.ID, SkillVersionID: version.ID,
		}); err != nil {
			return nil, fmt.Errorf("record captured skill version origin: %w", err)
		}
		state, err := loadDerivedSkillState(ctx, queries, projectID, skill.ID)
		if err != nil {
			return nil, fmt.Errorf("load captured skill state: %w", err)
		}
		if state.LatestVersionID == version.ID {
			skill, err = queries.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{
				ProjectID: projectID, ID: skill.ID, Summary: conv.PtrToPGText(parsed.Description),
			})
			if err != nil {
				return nil, fmt.Errorf("sync captured skill summary: %w", err)
			}
		}
		if err := ReplayOpenSuggestionOntoBase(ctx, queries, projectID, skill.ID); err != nil {
			return nil, err
		}
	}

	matches, err := queries.StoreSkillRawHashAlias(ctx, repo.StoreSkillRawHashAliasParams{
		ProjectID: projectID, SkillID: skill.ID, SkillVersionID: version.ID,
		RawSha256: parsed.RawSHA256, CanonicalSha256: aliasCanonicalSHA256,
	})
	if err != nil {
		return nil, fmt.Errorf("store captured skill raw hash alias: %w", err)
	}
	if !matches {
		return nil, ErrCaptureHashConflict
	}
	if _, err := queries.BackfillSkillObservationsForCapturedVersion(ctx, repo.BackfillSkillObservationsForCapturedVersionParams{
		ProjectID: projectID, RawSha256: parsed.RawSHA256, CanonicalSha256: aliasCanonicalSHA256,
		SkillID: skill.ID, SkillVersionID: version.ID,
	}); err != nil {
		return nil, fmt.Errorf("backfill captured skill observations: %w", err)
	}
	if createdVersion && !createdSkill {
		if err := guardSkillPackageContent(ctx, tx, projectID, skill.ID, true); err != nil {
			return nil, err
		}
		if err := lockPluginPackageContent(ctx, tx, projectID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit captured skill transaction: %w", err)
	}

	return &CaptureResult{SkillID: skill.ID, SkillVersionID: version.ID, CreatedSkill: createdSkill, CreatedVersion: createdVersion}, nil
}

// sameCapturedManifest reports whether a stored version's SKILL.md is
// canonically the captured one, whatever supporting files the version has.
// canonicalTreeMatch finds the one version of a skill with supporting files
// whose SKILL.md is canonically the captured one. It returns a zero version
// when there is none, and ErrCaptureHashConflict when the capture cannot tell
// which version it saw: several such trees, or one tree next to a fileless
// version of the same manifest.
func canonicalTreeMatch(ctx context.Context, queries *repo.Queries, projectID, skillID uuid.UUID, parsed parsedSkillManifest) (repo.SkillVersion, error) {
	var none repo.SkillVersion
	trees, err := queries.ListSkillVersionsWithFiles(ctx, repo.ListSkillVersionsWithFilesParams{ProjectID: projectID, SkillID: skillID})
	if err != nil {
		return none, fmt.Errorf("list captured skill versions with files: %w", err)
	}
	var matched []uuid.UUID
	for _, tree := range trees {
		stored, parseErr := parseSkillManifest(tree.Content)
		if parseErr == nil && stored.canonicalContent == parsed.canonicalContent {
			matched = append(matched, tree.ID)
		}
	}
	if len(matched) == 0 {
		return none, nil
	}
	if len(matched) > 1 {
		return none, ErrCaptureHashConflict
	}
	_, err = queries.GetSkillVersionByHash(ctx, repo.GetSkillVersionByHashParams{
		ProjectID: projectID, SkillID: skillID, CanonicalSha256: parsed.CanonicalSHA256,
	})
	switch {
	case err == nil:
		return none, ErrCaptureHashConflict
	case !errors.Is(err, pgx.ErrNoRows):
		return none, fmt.Errorf("find fileless captured skill version: %w", err)
	}
	version, err := queries.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{ProjectID: projectID, SkillVersionID: matched[0]})
	if err != nil {
		return none, fmt.Errorf("load canonically matching skill version: %w", err)
	}
	return version, nil
}

func sameCapturedManifest(version repo.SkillVersion, parsed parsedSkillManifest) bool {
	if version.CanonicalSha256 == parsed.CanonicalSHA256 || version.RawSha256 == parsed.RawSHA256 {
		return true
	}
	stored, err := parseSkillManifest(version.Content)
	return err == nil && stored.canonicalContent == parsed.canonicalContent
}
