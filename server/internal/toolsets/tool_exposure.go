//nolint:exhaustruct_v5 // Audit and repository literals omit optional fields intentionally.
package toolsets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tombstone"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ToolExposureChange is the incremental edit a caller asks for. Exactly one of
// Add or Remove is populated. It deliberately carries a delta rather than a
// replacement list: the whole-array write used by UpdateToolset can only be
// safe when the reader and the writer are the same transaction, and a caller
// outside that transaction cannot promise that.
type ToolExposureChange struct {
	Add    []urn.Tool
	Remove []urn.Tool
}

// ToolExposureResult reports what the append actually did, separately from what
// was asked for, so a caller can tell a real change from a no-op.
type ToolExposureResult struct {
	// VersionAfter is the version the toolset is on once this call returns:
	// the version it was read at when Changed is false, one past it otherwise.
	// It is what a caller stores so a replay can report the same outcome.
	VersionAfter int64
	// Applied names the URNs this call added or removed. Unchanged names the
	// URNs that were already in the requested state, which is a no-op rather
	// than a failure.
	Applied   []urn.Tool
	Unchanged []urn.Tool
	// RemovedPluginIDs records automatic memberships removed by this content edit.
	RemovedPluginIDs []uuid.UUID
	Changed          bool
}

// ChangeToolsetToolsInTransaction adds or removes named tools on one toolset
// inside a caller-owned transaction.
//
// The read and the write happen under the same row lock in the same
// transaction, so the new version is always computed from the committed list
// rather than from whatever the caller last saw. expectedVersion is the
// caller's separate claim about which list it was reasoning over: a mismatch
// refuses instead of appending to a list the caller never read. The caller must
// authorize the target first.
func ChangeToolsetToolsInTransaction(ctx context.Context, tx pgx.Tx, logger *slog.Logger, auditLogger *audit.Logger, actor *contextvalues.AuthContext, toolsetID uuid.UUID, expectedVersion int64, change ToolExposureChange) (ToolExposureResult, error) {
	if actor == nil || actor.ProjectID == nil || auditLogger == nil || logger == nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnauthorized, nil, "missing toolset tool exposure actor")
	}
	if len(change.Add) == 0 && len(change.Remove) == 0 {
		return ToolExposureResult{}, oops.E(oops.CodeBadRequest, nil, "no tools requested")
	}
	if len(change.Add) > 0 && len(change.Remove) > 0 {
		return ToolExposureResult{}, oops.E(oops.CodeBadRequest, nil, "a single call adds or removes tools, never both")
	}

	if err := tombstone.LockPackageWrites(ctx, tx, *actor.ProjectID); err != nil {
		return ToolExposureResult{}, fmt.Errorf("lock marketplace package writes: %w", err)
	}
	if err := admission.LockProject(ctx, tx, *actor.ProjectID); err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "lock project admission")
	}

	toolsetRepo := repo.New(tx)
	candidate, err := toolsetRepo.GetToolsetByIDAndProject(ctx, repo.GetToolsetByIDAndProjectParams{ID: toolsetID, ProjectID: *actor.ProjectID})
	if err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeNotFound, err, "toolset not found")
	}
	if candidate.OrganizationID != actor.ActiveOrganizationID {
		return ToolExposureResult{}, oops.E(oops.CodeNotFound, nil, "toolset not found")
	}
	locked, err := toolsetRepo.GetToolsetForUpdate(ctx, repo.GetToolsetForUpdateParams{Slug: candidate.Slug, ProjectID: *actor.ProjectID})
	if err != nil || locked.ID != toolsetID || locked.OrganizationID != actor.ActiveOrganizationID {
		return ToolExposureResult{}, oops.E(oops.CodeConflict, err, "toolset changed concurrently")
	}

	latest, err := toolsetRepo.GetLatestToolsetVersion(ctx, toolsetID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		latest = repo.ToolsetVersion{}
	case err != nil:
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "failed to read the toolset's current tools")
	}
	if latest.Version != expectedVersion {
		return ToolExposureResult{}, oops.E(oops.CodeConflict, nil, "the toolset's tools changed since they were read")
	}

	// applyToolExposureChange never writes through its first argument, so the
	// committed list is passed straight in rather than defensively cloned.
	after, applied, unchanged := applyToolExposureChange(latest.ToolUrns, change)
	result := ToolExposureResult{
		VersionAfter: latest.Version,
		Applied:      applied, Unchanged: unchanged, Changed: false,
	}
	if len(applied) == 0 {
		return result, nil
	}

	if err := requireToolsetPackageWrite(ctx, tx, actor, toolsetID); err != nil {
		return ToolExposureResult{}, err
	}

	beforeView, err := mv.DescribeToolset(ctx, logger, tx, mv.ProjectID(*actor.ProjectID), mv.ToolsetSlug(locked.Slug), nil, nil)
	if err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "failed to describe the toolset before changing its tools")
	}
	// Both columns are NOT NULL, and a toolset with no version yet reads back
	// as a nil slice rather than an empty one.
	resources := latest.ResourceUrns
	if resources == nil {
		resources = []urn.Resource{}
	}
	if after == nil {
		after = []urn.Tool{}
	}
	if _, err := toolsetRepo.CreateToolsetVersion(ctx, repo.CreateToolsetVersionParams{
		ToolsetID:     toolsetID,
		Version:       latest.Version + 1,
		ToolUrns:      after,
		ResourceUrns:  resources,
		PredecessorID: uuid.NullUUID{UUID: latest.ID, Valid: latest.ID != uuid.Nil},
	}); err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "failed to record the toolset's new tools")
	}
	afterView, err := mv.DescribeToolset(ctx, logger, tx, mv.ProjectID(*actor.ProjectID), mv.ToolsetSlug(locked.Slug), nil, nil)
	if err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "failed to describe the toolset after changing its tools")
	}
	if err := auditLogger.LogToolsetUpdate(ctx, tx, audit.LogToolsetUpdateEvent{
		OrganizationID:        locked.OrganizationID,
		ProjectID:             *actor.ProjectID,
		Actor:                 urn.NewPrincipal(urn.PrincipalTypeUser, actor.UserID),
		ActorDisplayName:      actor.Email,
		ActorSlug:             nil,
		ToolsetURN:            urn.NewToolset(locked.ID),
		ToolsetName:           locked.Name,
		ToolsetSlug:           locked.Slug,
		ToolsetVersionAfter:   afterView.ToolsetVersion,
		ToolsetSnapshotBefore: beforeView,
		ToolsetSnapshotAfter:  afterView,
	}); err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "failed to record the toolset tool change")
	}

	removed, err := reconcileToolsetPluginContent(ctx, tx, actor, toolsetID)
	if err != nil {
		return ToolExposureResult{}, oops.E(oops.CodeUnexpected, err, "update automatic plugin distribution")
	}
	result.RemovedPluginIDs = removed
	result.VersionAfter = latest.Version + 1
	result.Changed = true
	return result, nil
}

// applyToolExposureChange keeps the surviving order stable so a version diff
// reads as the edit that was made rather than as a reshuffle.
func applyToolExposureChange(current []urn.Tool, change ToolExposureChange) (after, applied, unchanged []urn.Tool) {
	// Tool.String concatenates four fields, so it allocates on every call. The
	// currently exposed list is unbounded while one change names at most 50
	// tools, so each exposed tool is rendered exactly once here and the result
	// is reused by whichever branch runs.
	keys := make([]string, len(current))
	present := make(map[string]bool, len(current))
	for i, tool := range current {
		keys[i] = tool.String()
		present[keys[i]] = true
	}
	applied, unchanged = []urn.Tool{}, []urn.Tool{}
	if len(change.Remove) > 0 {
		removing := make(map[string]bool, len(change.Remove))
		for _, tool := range change.Remove {
			if present[tool.String()] {
				removing[tool.String()] = true
				applied = append(applied, tool)
				continue
			}
			unchanged = append(unchanged, tool)
		}
		after = make([]urn.Tool, 0, len(current))
		for i, tool := range current {
			if !removing[keys[i]] {
				after = append(after, tool)
			}
		}
		return after, applied, unchanged
	}
	after = slices.Clone(current)
	for _, tool := range change.Add {
		if present[tool.String()] {
			unchanged = append(unchanged, tool)
			continue
		}
		present[tool.String()] = true
		after = append(after, tool)
		applied = append(applied, tool)
	}
	return after, applied, unchanged
}
