package skills

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

// lockPluginPackageContent is the last resource lock of a skill mutation.
// The shared lock serializes its commit with the exclusive check that turns
// auto sync off, whether or not a publisher is configured. Keep all skill,
// plugin-row and admission locks before this call.
func lockPluginPackageContent(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) error {
	if err := pluginsrepo.New(tx).LockPluginPackageContentShared(ctx, projectID.String()); err != nil {
		return fmt.Errorf("lock plugin package content after skill change: %w", err)
	}
	return nil
}

// guardSkillPackageContent protects indirect changes such as a new version of
// a skill that a plugin already carries. Acquire the repository lock before
// checking distribution, so an unconnected edit cannot slip behind the first
// publish snapshot. Local skills and pinned versions remain editable when the
// edit would not change a package.
func guardSkillPackageContent(ctx context.Context, tx pgx.Tx, projectID, skillID uuid.UUID, latestOnly bool) error {
	refusal := configwrite.Refusal(ctx)
	if refusal == nil {
		return nil
	}
	if err := pluginsrepo.New(tx).LockPluginRepositoryBinding(ctx, projectID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock plugin repository binding for skill change")
	}
	published, err := repo.New(tx).HasPublishedPluginDistributionForSkills(ctx, repo.HasPublishedPluginDistributionForSkillsParams{
		ProjectID: projectID, SkillIds: []uuid.UUID{skillID}, LatestOnly: latestOnly,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check published skill distribution")
	}
	if published {
		return fmt.Errorf("authorize published skill package change: %w", refusal)
	}
	return nil
}
