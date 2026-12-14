package organizations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// retiredDistributionSteps are the steps an older build mirrored before the
// Create marketplace card folded into Distribute MCP servers.
var retiredDistributionSteps = []orgrepo.UpsertOnboardingStepParams{
	{Slug: "mcp-distribution", Title: "Distribute MCP servers", Description: "", Completion: "children", HiddenByDefault: false, SortOrder: 90},
	{Slug: "create-marketplace", Title: "Create marketplace", Description: "", Completion: "fact", HiddenByDefault: false, SortOrder: 91},
}

// reviveRetiredDistributionSteps makes the old steps live again, as they were
// before this build started. Upserting a retired slug clears its deleted_at.
func reviveRetiredDistributionSteps(ctx context.Context, t *testing.T, q *orgrepo.Queries) {
	t.Helper()
	for _, step := range retiredDistributionSteps {
		_, err := q.UpsertOnboardingStep(ctx, step)
		require.NoError(t, err)
	}
}

// playbookStepSlugs reads a playbook's live steps in walking order.
func playbookStepSlugs(ctx context.Context, t *testing.T, q *orgrepo.Queries, playbookID uuid.UUID) []string {
	t.Helper()
	rows, err := q.ListOnboardingPlaybookSteps(ctx, []uuid.UUID{playbookID})
	require.NoError(t, err)
	slugs := make([]string, 0, len(rows))
	for _, row := range rows {
		slugs = append(slugs, row.Slug)
	}
	return slugs
}

// setPlaybookStepSlugs overwrites a playbook's steps, the way an older build
// would have saved them.
func setPlaybookStepSlugs(ctx context.Context, t *testing.T, q *orgrepo.Queries, playbookID uuid.UUID, slugs []string) {
	t.Helper()
	require.NoError(t, q.DeleteOnboardingPlaybookSteps(ctx, playbookID))
	for position, slug := range slugs {
		inserted, err := q.InsertOnboardingPlaybookStep(ctx, orgrepo.InsertOnboardingPlaybookStepParams{PlaybookID: playbookID, Slug: slug, Position: int32(position)})
		require.NoError(t, err)
		require.Equal(t, int64(1), inserted, slug)
	}
	require.Equal(t, slugs, playbookStepSlugs(ctx, t, q, playbookID))
}

// Builds before the Create marketplace card folded into Distribute MCP
// servers saved playbooks that list the mcp-distribution group (and, in
// principle, the create-marketplace card). Start-up moves them onto
// distribute-servers before retiring the old steps, so no playbook silently
// loses MCP distribution.
func TestSyncOnboardingStepsMovesPlaybooksOffRetiredSteps(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	q := orgrepo.New(ti.conn)
	reviveRetiredDistributionSteps(ctx, t, q)

	cases := []struct {
		name   string
		before []string
		after  []string
	}{
		{"group only", []string{"enable-logging", "mcp-distribution", "configure-policies"}, []string{"enable-logging", "distribute-servers", "configure-policies"}},
		{"card only", []string{"create-marketplace", "enable-logging"}, []string{"distribute-servers", "enable-logging"}},
		{"group and card", []string{"mcp-distribution", "enable-logging", "create-marketplace"}, []string{"distribute-servers", "enable-logging"}},
		{"successor already listed", []string{"distribute-servers", "mcp-distribution"}, []string{"distribute-servers"}},
		{"neither", []string{"enable-logging", "configure-policies"}, []string{"enable-logging", "configure-policies"}},
	}
	playbookIDs := make([]uuid.UUID, len(cases))
	for index, tc := range cases {
		playbook, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
			UseCaseID: nil, OrganizationID: &ac.ActiveOrganizationID, Name: tc.name, Description: "", IsDefault: false,
			StepSlugs: []string{"enable-logging"},
		})
		require.NoError(t, err, tc.name)
		playbookIDs[index] = mustUUID(t, playbook.ID)
		setPlaybookStepSlugs(ctx, t, q, playbookIDs[index], tc.before)
	}

	require.NoError(t, organizations.SyncOnboardingSteps(ctx, ti.conn))
	for index, tc := range cases {
		require.Equal(t, tc.after, playbookStepSlugs(ctx, t, q, playbookIDs[index]), tc.name)
	}
	steps, err := organizations.ListOnboardingSteps(ctx, ti.conn)
	require.NoError(t, err)
	for _, step := range steps {
		require.NotContains(t, []string{"mcp-distribution", "create-marketplace"}, step.Slug, "the old steps are retired")
	}

	// Bring the old steps back to life: a playbook row still pointing at one
	// would show up again. None does, and the next start changes nothing.
	reviveRetiredDistributionSteps(ctx, t, q)
	for index, tc := range cases {
		require.Equal(t, tc.after, playbookStepSlugs(ctx, t, q, playbookIDs[index]), tc.name)
	}
	require.NoError(t, organizations.SyncOnboardingSteps(ctx, ti.conn))
	for index, tc := range cases {
		require.Equal(t, tc.after, playbookStepSlugs(ctx, t, q, playbookIDs[index]), tc.name)
	}

	// A repointed playbook still validates, so staff can save it as it is.
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, playbookIDs[0], nil, cases[0].name, "", false, cases[0].after)
	require.NoError(t, err)
}

// Splitting distribution out of the Claude group must not drop it from old
// templates or assigned copies, nor reset saved registration progress.
func TestSyncOnboardingStepsPreservesLegacyClaudePlaybooks(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	recordStack(ctx, t, ti, ac.ActiveOrganizationID, [2]string{"Anthropic", "anthropic-enterprise"})
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "claude-legacy", "Claude", "")
	require.NoError(t, err)
	template, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: conv.PtrEmpty(mustUUID(t, useCase.ID)), Name: "Claude", StepSlugs: []string{"claude-plugin-registration", "claude-desktop"},
	})
	require.NoError(t, err)
	q := orgrepo.New(ti.conn)
	setPlaybookStepSlugs(ctx, t, q, mustUUID(t, template.ID), []string{"claude-desktop"})
	cloned, err := organizations.CloneOnboardingPlaybook(ctx, ti.conn, ac.ActiveOrganizationID, mustUUID(t, template.ID), nil)
	require.NoError(t, err)
	require.Equal(t, []string{"claude-desktop"}, playbookStepSlugs(ctx, t, q, mustUUID(t, cloned.ID)), "cloning preserves historical implicit distribution")

	templateID := mustUUID(t, template.ID)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test")
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &templateID, actor, nil)
	require.NoError(t, err)
	done := "done"
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-plugin-registration", Status: &done})
	require.NoError(t, err)
	require.NoError(t, organizations.SyncOnboardingSteps(ctx, ti.conn))
	require.NoError(t, organizations.SyncOnboardingSteps(ctx, ti.conn))
	require.Equal(t, []string{"claude-desktop"}, playbookStepSlugs(ctx, t, q, templateID), "saved template remains unchanged")
	result, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.Equal(t, []string{"claude-plugin-registration", "claude-desktop", "claude-org-instructions"}, listedSetupTaskKeys(ctx, t, ti))
	require.Equal(t, "done", setupTask(result.Tasks, "claude-plugin-registration").Status)
	require.False(t, setupTask(result.Tasks, "claude-plugin-registration").CompletedByFact)
	require.Empty(t, setupTask(result.Tasks, "claude-org-instructions").BlockedBy)
}
