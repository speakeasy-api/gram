package organizations_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	admingen "github.com/speakeasy-api/gram/server/gen/admin"
	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/admin"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func seedOnboardingCatalog(t *testing.T, ti *testInstance) {
	t.Helper()
	require.NoError(t, admin.SeedSupportMatrix(t.Context(), ti.conn))
	require.NoError(t, organizations.SyncOnboardingSteps(t.Context(), ti.conn))
}

func mustUUID(t *testing.T, value string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(value)
	require.NoError(t, err)
	return id
}

func TestOnboardingUseCasesAreCreatedByStaff(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	empty, err := organizations.ListOnboardingUseCases(ctx, ti.conn)
	require.NoError(t, err)
	require.Empty(t, empty.UseCases, "nothing seeds use cases")

	created, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "security", " Security & Policies ", "Block what should not leave.")
	require.NoError(t, err)
	require.Equal(t, "Security & Policies", created.Name)
	require.Nil(t, created.DefaultPlaybookID)

	// Upper case, spaces, a trailing dash and nothing at all are not slugs.
	for _, slug := range []string{"Security", "spend controls", "spend-", ""} {
		_, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, slug, "Name", "")
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
	_, err = organizations.CreateOnboardingUseCase(ctx, ti.conn, "security", "Again", "")
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = organizations.CreateOnboardingUseCase(ctx, ti.conn, "blank", "   ", "")
	requireOopsCode(t, err, oops.CodeBadRequest)

	renamed, err := organizations.UpdateOnboardingUseCase(ctx, ti.conn, mustUUID(t, created.ID), "Security", "")
	require.NoError(t, err)
	require.Equal(t, "Security", renamed.Name)
	require.Equal(t, "security", renamed.Slug, "the slug never changes")
	_, err = organizations.UpdateOnboardingUseCase(ctx, ti.conn, uuid.New(), "Ghost", "")
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestOnboardingPlaybookStepsAreValidated(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "distribution", "Distribution", "")
	require.NoError(t, err)
	id := mustUUID(t, useCase.ID)
	attempt := func(slugs ...string) error {
		_, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{UseCaseID: &id, OrganizationID: nil, Name: "Attempt", Description: "", IsDefault: false, StepSlugs: slugs})
		if err != nil {
			return fmt.Errorf("attempt %v: %w", slugs, err)
		}
		return nil
	}
	requireOopsCode(t, attempt(), oops.CodeBadRequest)
	requireOopsCode(t, attempt("nope"), oops.CodeBadRequest)
	requireOopsCode(t, attempt("instrument-agents"), oops.CodeBadRequest)
	requireOopsCode(t, attempt("platform-mcp", "platform-mcp"), oops.CodeBadRequest)
	require.NoError(t, attempt("identity-provider"))
	// A group brings its cards in catalog order, so a prerequisite inside
	// it is met by the group itself.
	require.NoError(t, attempt("agent-observability"))
	_, err = organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{UseCaseID: conv.PtrEmpty(uuid.New()), OrganizationID: nil, Name: "Orphan", Description: "", IsDefault: false, StepSlugs: []string{"platform-mcp"}})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestOnboardingDefaultPlaybookMovesBetweenPlaybooks(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "distribution", "Distribution", "")
	require.NoError(t, err)
	id := mustUUID(t, useCase.ID)
	first, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{UseCaseID: &id, OrganizationID: nil, Name: "First", Description: "", IsDefault: true, StepSlugs: []string{"platform-mcp"}})
	require.NoError(t, err)
	require.True(t, first.IsDefault)
	second, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{UseCaseID: &id, OrganizationID: nil, Name: "Second", Description: "", IsDefault: true, StepSlugs: []string{"distribute-servers"}})
	require.NoError(t, err)
	require.True(t, second.IsDefault)

	list, err := organizations.ListOnboardingPlaybooks(ctx, ti.conn, nil)
	require.NoError(t, err)
	require.Len(t, list.Playbooks, 2)
	require.Equal(t, "Second", list.Playbooks[0].Name, "the default lists first")
	require.False(t, list.Playbooks[1].IsDefault)
	useCases, err := organizations.ListOnboardingUseCases(ctx, ti.conn)
	require.NoError(t, err)
	require.Equal(t, second.ID, *useCases.UseCases[0].DefaultPlaybookID)

	updated, err := organizations.UpdateOnboardingPlaybook(ctx, ti.conn, mustUUID(t, first.ID), nil, "First again", "Two steps", true, []string{"platform-mcp", "configure-policies"})
	require.NoError(t, err)
	require.True(t, updated.IsDefault)
	require.Len(t, updated.Steps, 2)
	list, err = organizations.ListOnboardingPlaybooks(ctx, ti.conn, nil)
	require.NoError(t, err)
	require.Equal(t, "First again", list.Playbooks[0].Name)
	require.False(t, list.Playbooks[1].IsDefault)

	remaining, err := organizations.DeleteOnboardingPlaybook(ctx, ti.conn, mustUUID(t, second.ID))
	require.NoError(t, err)
	require.Len(t, remaining.Playbooks, 1)
	_, err = organizations.DeleteOnboardingPlaybook(ctx, ti.conn, mustUUID(t, second.ID))
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestOnboardingPlaybookAssignmentFollowsTheStack(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test")
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "observability", "Observability", "")
	require.NoError(t, err)
	playbook, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: conv.PtrEmpty(mustUUID(t, useCase.ID)), OrganizationID: nil, Name: "Anthropic first", Description: "", IsDefault: true,
		StepSlugs: []string{"anthropic-observability", "enable-logging", "agent-observability"},
	})
	require.NoError(t, err)
	playbookID := mustUUID(t, playbook.ID)

	// No stack recorded: the Anthropic step cannot be judged, so the
	// assignment is refused and names it.
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &playbookID, actor, nil)
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "Set up Anthropic observability")

	// A Cursor-only stack still lacks Anthropic.
	_, err = organizations.SaveOnboardingStack(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, organizations.OnboardingStackInput{Vendors: []organizations.OnboardingStackVendorInput{{Vendor: "Cursor", PlanSlug: conv.PtrEmpty("cursor-teams")}}, MdmVendor: "none", MdmVendorName: nil}, actor, nil)
	require.NoError(t, err)
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &playbookID, actor, nil)
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "needs Anthropic")
	// A card applies when any of its methods matches the stack: Configure
	// integrations lists Anthropic's API before Cursor's, and Cursor is enough.
	integrations, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: nil, OrganizationID: &ac.ActiveOrganizationID, Name: "Integrations", Description: "", IsDefault: false, StepSlugs: []string{"additional-agent-config"},
	})
	require.NoError(t, err)
	_, err = organizations.DeleteOnboardingPlaybook(ctx, ti.conn, mustUUID(t, integrations.ID))
	require.NoError(t, err)

	// With Anthropic in the stack the assignment lands, and the wizard walks
	// the playbook in its order with the group's cards.
	_, err = organizations.SaveOnboardingStack(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, organizations.OnboardingStackInput{Vendors: []organizations.OnboardingStackVendorInput{{Vendor: "Anthropic", PlanSlug: conv.PtrEmpty("anthropic-team")}}, MdmVendor: "none", MdmVendorName: nil}, actor, nil)
	require.NoError(t, err)
	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookAssigned)
	require.NoError(t, err)
	assigned, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &playbookID, actor, nil)
	require.NoError(t, err)
	require.NotEqual(t, playbook.ID, assigned.Playbook.ID, "a shared playbook is a template; the organization walks its own copy")
	require.Equal(t, ac.ActiveOrganizationID, *assigned.Playbook.OrganizationID)
	require.Nil(t, assigned.Playbook.UseCaseID)
	require.Equal(t, "Anthropic first", assigned.Playbook.Name)
	copyID := assigned.Playbook.ID
	for _, step := range assigned.Applicability {
		require.True(t, step.Applies, step.Slug)
	}
	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookAssigned)
	require.NoError(t, err)
	require.Equal(t, before+1, after)
	entry, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookAssigned)
	require.NoError(t, err)
	var snapshot audit.OrganizationOnboardingPlaybookSnapshot
	require.NoError(t, json.Unmarshal(entry.AfterSnapshot, &snapshot))
	require.Equal(t, "observability", snapshot.UseCase, "the copy's audit names the template's use case")
	require.Equal(t, []string{"anthropic-observability", "enable-logging", "agent-observability"}, snapshot.StepSlugs)

	// Assigning the template again changes nothing: the organization keeps its
	// copy, and nothing is audited. Editing the template never reaches it.
	again, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &playbookID, actor, nil)
	require.NoError(t, err)
	require.Equal(t, copyID, again.Playbook.ID)
	unchanged, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookAssigned)
	require.NoError(t, err)
	require.Equal(t, after, unchanged)
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, playbookID, nil, "Anthropic first", "", true, []string{"anthropic-observability"})
	require.NoError(t, err)
	still, err := organizations.LoadOrganizationOnboardingPlaybook(ctx, ti.conn, ac.ActiveOrganizationID)
	require.NoError(t, err)
	require.Len(t, still.Playbook.Steps, 3, "an edit to the template never reaches the copy")

	listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	keys := make([]string, 0, len(listed.Tasks))
	for _, task := range listed.Tasks {
		keys = append(keys, task.Key)
	}
	require.Equal(t, []string{"anthropic-observability", "enable-logging", "agent-observability", "instrument-agents", "confirm-traffic"}, keys)
	require.Nil(t, setupTask(listed.Tasks, "identity-provider"), "cards outside the playbook are hidden")

	// A custom copy can drop a step and is checked against the stack too.
	custom, err := organizations.CloneOnboardingPlaybook(ctx, ti.conn, ac.ActiveOrganizationID, playbookID, nil)
	require.NoError(t, err)
	require.Equal(t, ac.ActiveOrganizationID, *custom.OrganizationID)
	require.Nil(t, custom.UseCaseID, "a copy belongs to the organization, not the use case")
	require.False(t, custom.IsDefault)
	// A playbook has a use case or an organization, never both or neither.
	for name, input := range map[string]organizations.OnboardingPlaybookInput{
		"both":    {UseCaseID: conv.PtrEmpty(mustUUID(t, useCase.ID)), OrganizationID: &ac.ActiveOrganizationID, Name: "Both", Description: "", IsDefault: false, StepSlugs: []string{"enable-logging"}},
		"neither": {UseCaseID: nil, OrganizationID: nil, Name: "Neither", Description: "", IsDefault: false, StepSlugs: []string{"enable-logging"}},
	} {
		_, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, input)
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, "not both", name)
	}
	// LiteLLM is a vendor, so Set up LiteLLM needs it in the stack.
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, mustUUID(t, custom.ID), nil, "Ours", "", false, []string{"enable-logging", "litellm"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "needs LiteLLM")
	_, err = organizations.SaveOnboardingStack(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, organizations.OnboardingStackInput{Vendors: []organizations.OnboardingStackVendorInput{{Vendor: "Anthropic", PlanSlug: conv.PtrEmpty("anthropic-team")}, {Vendor: "LiteLLM", PlanSlug: nil}}, MdmVendor: "none", MdmVendorName: nil}, actor, nil)
	require.NoError(t, err, "LiteLLM sells no plans")
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, mustUUID(t, custom.ID), nil, "Ours", "", false, []string{"enable-logging", "litellm"})
	require.NoError(t, err, "LiteLLM is in the stack")
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, mustUUID(t, custom.ID), nil, "Ours", "", false, []string{"enable-logging", "distribute-servers"})
	require.NoError(t, err, "the device agent installs from the marketplace on every stack")
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, mustUUID(t, custom.ID), nil, "Ours", "", true, []string{"enable-logging"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	mine, err := organizations.ListOnboardingPlaybooks(ctx, ti.conn, &ac.ActiveOrganizationID)
	require.NoError(t, err)
	require.Len(t, mine.Playbooks, 3, "the default, the assigned copy and the custom copy")
	other, err := organizations.ListOnboardingPlaybooks(ctx, ti.conn, conv.PtrEmpty("org_someone_else"))
	require.NoError(t, err)
	require.Len(t, other.Playbooks, 1, "another organization never sees the copy")
	all, err := organizations.ListOnboardingPlaybooks(ctx, ti.conn, nil)
	require.NoError(t, err)
	require.Len(t, all.Playbooks, 3, "unscoped, every organization's copy lists with the shared ones")
	require.Nil(t, all.Playbooks[0].OrganizationName)
	require.NotNil(t, all.Playbooks[1].OrganizationName, "a copy names its organization")
	require.NotNil(t, all.Playbooks[2].OrganizationName)
	customID := mustUUID(t, custom.ID)
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), "org_someone_else", &customID, actor, nil)
	require.Error(t, err)
	// Nor can another organization's copy be copied again for this one.
	require.NoError(t, orgrepo.New(ti.conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{ID: "org_someone_else", Name: "Someone else", Slug: "someone-else"}))
	theirs, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: nil, OrganizationID: conv.PtrEmpty("org_someone_else"), Name: "Theirs", Description: "", IsDefault: false, StepSlugs: []string{"enable-logging"},
	})
	require.NoError(t, err)
	_, err = organizations.CloneOnboardingPlaybook(ctx, ti.conn, ac.ActiveOrganizationID, mustUUID(t, theirs.ID), nil)
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "another organization")

	// Clearing the assignment returns the wizard to the saved selection, and
	// is audited as its own action.
	clearsBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookUnassigned)
	require.NoError(t, err)
	cleared, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, nil, actor, nil)
	require.NoError(t, err)
	require.Nil(t, cleared.Playbook)
	clearsAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationOnboardingPlaybookUnassigned)
	require.NoError(t, err)
	require.Equal(t, clearsBefore+1, clearsAfter)
	listed, err = ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.NotNil(t, setupTask(listed.Tasks, "identity-provider"))

	// Retiring the use case retires its shared playbooks, but the organization
	// keeps the copy it walks.
	reassigned, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &playbookID, actor, nil)
	require.NoError(t, err)
	require.NotEqual(t, copyID, reassigned.Playbook.ID, "a cleared organization gets a fresh copy")
	useCases, err := organizations.DeleteOnboardingUseCase(ctx, ti.conn, mustUUID(t, useCase.ID))
	require.NoError(t, err)
	require.Empty(t, useCases.UseCases)
	kept, err := organizations.LoadOrganizationOnboardingPlaybook(ctx, ti.conn, ac.ActiveOrganizationID)
	require.NoError(t, err)
	require.NotNil(t, kept.Playbook)
	require.Equal(t, reassigned.Playbook.ID, kept.Playbook.ID)
	listed, err = ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.Nil(t, setupTask(listed.Tasks, "identity-provider"), "the copy still decides the board")
}

func TestOrganizationWalksOnboardingPlaybookOnlyThroughItsOwnCopy(t *testing.T) {
	t.Parallel()

	org := "org_test"
	steps := []*admingen.AdminOnboardingPlaybookStep{{Slug: "enable-logging", Title: "Enable logging"}}
	template := &admingen.AdminOnboardingPlaybook{ID: "pb-template", UseCaseID: conv.PtrEmpty("uc-1"), UseCaseSlug: conv.PtrEmpty("observability"), UseCaseName: conv.PtrEmpty("Observability"), OrganizationID: nil, OrganizationName: nil, Name: "Anthropic first", Description: "", IsDefault: true, Steps: steps}
	copied := &admingen.AdminOnboardingPlaybook{ID: "pb-copy", UseCaseID: nil, UseCaseSlug: nil, UseCaseName: nil, OrganizationID: &org, OrganizationName: conv.PtrEmpty("Test"), Name: "Anthropic first", Description: "", IsDefault: false, Steps: steps}

	require.True(t, organizations.OrganizationWalksOnboardingPlaybook(copied, template), "the organization's copy of the template")
	require.True(t, organizations.OrganizationWalksOnboardingPlaybook(copied, copied), "its own custom playbook")
	require.False(t, organizations.OrganizationWalksOnboardingPlaybook(template, template), "pointed straight at a template, it still needs its copy")
	require.False(t, organizations.OrganizationWalksOnboardingPlaybook(nil, template))
}

func TestOnboardingPlaybookApplicabilityJudgesAMethodOnItsOwnVendor(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test")
	// The Cursor API is not applicable on any Cursor platform.
	for _, platform := range []string{"cursor-ide", "cursor-cli", "cursor-cloud"} {
		_, err := adminrepo.New(ti.conn).UpsertSupportMapping(ctx, adminrepo.UpsertSupportMappingParams{Applicability: "na", Conditions: "", MethodSlug: "cursor-api", PlatformSlug: platform})
		require.NoError(t, err)
	}
	// OpenCode joins the stack. Its platform has no entry for the Cursor API,
	// which must not count in the Cursor API's favour.
	_, err := organizations.SaveOnboardingStack(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, organizations.OnboardingStackInput{Vendors: []organizations.OnboardingStackVendorInput{{Vendor: "Cursor", PlanSlug: conv.PtrEmpty("cursor-teams")}, {Vendor: "OpenCode", PlanSlug: nil}}, MdmVendor: "none", MdmVendorName: nil}, actor, nil)
	require.NoError(t, err)
	// Configure integrations lists the Anthropic, Cursor and OpenAI APIs; only
	// Cursor is in the stack, and its API is ruled out on Cursor's platforms.
	_, err = organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: nil, OrganizationID: &ac.ActiveOrganizationID, Name: "Integrations", Description: "", IsDefault: false, StepSlugs: []string{"additional-agent-config"},
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "Configure integrations")
}

func TestOnboardingPlaybookSkipsAStepThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test")
	custom, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: nil, OrganizationID: &ac.ActiveOrganizationID, Name: "Ours", Description: "", IsDefault: false, StepSlugs: []string{"identity-provider"},
	})
	require.NoError(t, err)
	customID := mustUUID(t, custom.ID)
	// A newer build mirrored a step this one does not know and put it in the
	// playbook, as happens during a rollout.
	queries := orgrepo.New(ti.conn)
	_, err = queries.UpsertOnboardingStep(ctx, orgrepo.UpsertOnboardingStepParams{Slug: "future-step", Title: "Future step", Description: "", Completion: "manual", HiddenByDefault: false, SortOrder: 99})
	require.NoError(t, err)
	_, err = queries.InsertOnboardingPlaybookStep(ctx, orgrepo.InsertOnboardingPlaybookStepParams{PlaybookID: customID, Slug: "future-step", Position: 1})
	require.NoError(t, err)

	assigned, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &customID, actor, nil)
	require.NoError(t, err)
	slugs := make([]string, 0, len(assigned.Applicability))
	for _, step := range assigned.Applicability {
		slugs = append(slugs, step.Slug)
	}
	require.Equal(t, []string{"identity-provider"}, slugs, "the unknown step is skipped, not judged")
	listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.NotNil(t, setupTask(listed.Tasks, "identity-provider"))
	require.Nil(t, setupTask(listed.Tasks, "future-step"))
}

func TestOnboardingGatewayPlaybookSelectsOnlyGatewayTasks(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "gateway", "Private gateway", "")
	require.NoError(t, err)
	playbook, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: conv.PtrEmpty(mustUUID(t, useCase.ID)), OrganizationID: nil,
		Name: "Private gateway", Description: "", IsDefault: false,
		StepSlugs: []string{"platform-mcp", "private-network"},
	})
	require.NoError(t, err)
	id := mustUUID(t, playbook.ID)
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &id, urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test"), nil)
	require.NoError(t, err)
	listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.Len(t, listed.Tasks, 2)
	require.Equal(t, "platform-mcp", listed.Tasks[0].Key)
	require.Equal(t, "private-network", listed.Tasks[1].Key)
	require.False(t, listed.Tasks[1].Hidden)
	require.Empty(t, listed.Tasks[1].BlockedBy)
	require.False(t, listed.Tasks[1].CompletedByFact)
}

func TestOnboardingLegacyClaudePlaybookCanBeEditedPromotedAndAssigned(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	useCase, err := organizations.CreateOnboardingUseCase(ctx, ti.conn, "capture", "Capture", "")
	require.NoError(t, err)
	useCaseID := mustUUID(t, useCase.ID)
	template, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: &useCaseID, OrganizationID: nil, Name: "Capture", Description: "", IsDefault: false,
		StepSlugs: []string{"claude-plugin-registration", "claude-desktop"},
	})
	require.NoError(t, err)
	templateID := mustUUID(t, template.ID)
	q := orgrepo.New(ti.conn)
	legacy := []string{"claude-desktop"}
	setPlaybookStepSlugs(ctx, t, q, templateID, legacy)
	// Older stacks could record a vendor without a plan; the current form
	// requires one, so plant the saved legacy shape directly.
	require.NoError(t, q.UpsertOrganizationOnboardingStack(ctx, orgrepo.UpsertOrganizationOnboardingStackParams{
		OrganizationID: ac.ActiveOrganizationID, MdmVendor: conv.ToPGText("none"), MdmVendorName: pgtype.Text{},
	}))
	require.NoError(t, q.InsertOrganizationOnboardingVendor(ctx, orgrepo.InsertOrganizationOnboardingVendorParams{
		OrganizationID: ac.ActiveOrganizationID, Vendor: "Anthropic", PlanSlug: pgtype.Text{},
	}))
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-test")
	legacyAssigned, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &templateID, actor, nil)
	require.NoError(t, err, "implicit registration makes the legacy group applicable without a recorded plan")
	legacyAssignedID := mustUUID(t, legacyAssigned.Playbook.ID)
	// These edits must preserve the retained group's meaning, not just an
	// identical full list. A vendor-only stack also exercises applicability.
	for _, selection := range [][]string{
		{"claude-desktop", "identity-provider"},
		{"identity-provider", "claude-desktop", "configure-policies"},
		{"configure-policies", "claude-desktop", "identity-provider"},
		{"claude-desktop", "configure-policies"},
		{"claude-desktop"},
	} {
		_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, legacyAssignedID, &ac.ActiveOrganizationID, "Legacy edited", "", false, selection)
		require.NoError(t, err)
		require.Equal(t, selection, playbookStepSlugs(ctx, t, q, legacyAssignedID))
		require.Contains(t, listedSetupTaskKeys(ctx, t, ti), "claude-plugin-registration", "retained legacy groups still expand to distribution")
	}
	for _, isDefault := range []bool{false, true} {
		setPlaybookStepSlugs(ctx, t, q, templateID, legacy)
		_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, templateID, nil, "Renamed", "", isDefault, legacy)
		require.NoError(t, err)
		require.Equal(t, legacy, playbookStepSlugs(ctx, t, q, templateID))
	}
	// The same newly selected group now means capture alone, unlike the saved row.
	captureOnly, err := organizations.CreateOnboardingPlaybook(ctx, ti.conn, organizations.OnboardingPlaybookInput{
		UseCaseID: &useCaseID, OrganizationID: nil, Name: "Capture only", Description: "", IsDefault: false, StepSlugs: legacy,
	})
	require.NoError(t, err)
	captureID := mustUUID(t, captureOnly.ID)
	require.Equal(t, []string{"claude-org-instructions"}, playbookStepSlugs(ctx, t, q, captureID))
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &captureID, actor, nil)
	requireOopsCode(t, err, oops.CodeBadRequest)
	setPlaybookStepSlugs(ctx, t, q, templateID, []string{"claude-plugin-registration", "claude-desktop"})
	_, err = organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &templateID, actor, nil)
	requireOopsCode(t, err, oops.CodeBadRequest)
	recordStack(ctx, t, ti, ac.ActiveOrganizationID, [2]string{"Anthropic", "anthropic-team"})
	assigned, err := organizations.AssignOrganizationOnboardingPlaybook(ctx, ti.conn, audit.NewLogger(), ac.ActiveOrganizationID, &captureID, actor, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"claude-org-instructions"}, playbookStepSlugs(ctx, t, q, mustUUID(t, assigned.Playbook.ID)))
	keys := listedSetupTaskKeys(ctx, t, ti)
	require.Contains(t, keys, "claude-org-instructions")
	require.NotContains(t, keys, "claude-plugin-registration")
	captureAssignedID := mustUUID(t, assigned.Playbook.ID)
	for _, selection := range [][]string{
		{"identity-provider", "claude-org-instructions"},
		{"claude-org-instructions", "identity-provider"},
		{"claude-org-instructions"},
	} {
		_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, captureAssignedID, &ac.ActiveOrganizationID, "Capture edited", "", false, selection)
		require.NoError(t, err)
		require.Equal(t, selection, playbookStepSlugs(ctx, t, q, captureAssignedID))
		require.NotContains(t, listedSetupTaskKeys(ctx, t, ti), "claude-plugin-registration", "explicit capture-only rows remain independent")
	}
	// A later capture-only edit uses the same unambiguous stored representation.
	_, err = organizations.UpdateOnboardingPlaybook(ctx, ti.conn, templateID, nil, "Capture only now", "", false, legacy)
	require.NoError(t, err)
	require.Equal(t, []string{"claude-org-instructions"}, playbookStepSlugs(ctx, t, q, templateID))
}
