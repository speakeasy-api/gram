package assistants

import (
	"maps"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/assistants"
	"github.com/speakeasy-api/gram/server/internal/agents/lifecycle"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

var testIdentityService = assistantidentity.New("https://platform.example.invalid", audit.NewLogger())

func newTestAuthzEngine(t *testing.T, db *pgxpool.Pool) *authz.Engine {
	t.Helper()
	return authz.NewEngine(testenv.NewLogger(t), db, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
}

// seedIdentityMembers creates the organization members that own dedicated
// assistant agents. Agent owners must be organization members.
func seedIdentityMembers(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := orgrepo.New(db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{ID: "org-test", Name: "Identity tests", Slug: "identity-tests", WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{Bool: true, Valid: true}, CreationSource: pgtype.Text{}})
	require.NoError(t, err)
	for _, id := range []string{"user-1", "user-2", "user-test"} {
		_, err = usersrepo.New(db).UpsertUser(t.Context(), usersrepo.UpsertUserParams{ID: id, Email: id + "@example.invalid", DisplayName: id, PhotoUrl: pgtype.Text{}, Admin: false})
		require.NoError(t, err)
		_, err = orgrepo.New(db).UpsertOrganizationUserRelationship(t.Context(), orgrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: "org-test", UserID: pgtype.Text{String: id, Valid: true}})
		require.NoError(t, err)
	}
}

func createLegacyAssistant(t *testing.T, db *pgxpool.Pool, project uuid.UUID, name string) assistantrepo.CreateAssistantRow {
	t.Helper()
	row, err := assistantrepo.New(db).CreateAssistant(t.Context(), assistantrepo.CreateAssistantParams{ProjectID: project, OrganizationID: "org-test", CreatedByUserID: pgtype.Text{String: "user-1", Valid: true}, Name: name, Model: "openai/gpt-4o-mini", Instructions: "", WarmTtlSeconds: 300, MaxConcurrency: 1, Status: StatusActive})
	require.NoError(t, err)
	return row
}

func TestCreateAssistantProvisionsDedicatedAgent(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_create")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-create")
	core := newProvisioningCore(t, db)

	record, err := core.CreateAssistant(t.Context(), "org-test", project, "user-1", "Identity assistant", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), record.IdentityState)
	require.NotNil(t, record.AgentID)

	agentID := uuid.MustParse(*record.AgentID)
	agent, err := agentrepo.New(db).GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: agentID})
	require.NoError(t, err)
	require.Equal(t, "user-1", agent.OwnerUserID)
	require.Equal(t, record.Name, agent.Name)
	grants, err := agentrepo.New(db).ListAgentPolicyGrants(t.Context(), agentrepo.ListAgentPolicyGrantsParams{OrganizationID: "org-test", AgentID: agentID})
	require.NoError(t, err)
	policy := make([]authz.Grant, 0, len(grants))
	for _, row := range grants {
		selector, err := authz.SelectorFromRow(row.Selectors)
		require.NoError(t, err)
		policy = append(policy, authz.NewGrantWithSelector(authz.Scope(row.Scope), selector))
	}
	anyServer := uuid.NewString()
	for _, check := range []authz.Check{
		authz.MCPServer(authz.MCPServerIDFrom(anyServer), authz.ProjectIDOf(project)).Connect(),
		authz.MCPServer(authz.MCPServerIDFrom(anyServer), authz.ProjectIDOf(project)).Read(),
		{Scope: authz.ScopeSkillRead, ResourceKind: "", ResourceID: project.String(), Dimensions: nil},
	} {
		allowed, err := authz.GrantsAuthorize(policy, check)
		require.NoError(t, err)
		require.True(t, allowed, check.Scope)
	}
	allowed, err := authz.GrantsAuthorize(policy, authz.MCPServer(authz.MCPServerIDFrom(anyServer), authz.ProjectIDFrom(uuid.NewString())).Connect())
	require.NoError(t, err)
	require.False(t, allowed, "the ceiling is limited to the assistant's project")
	ref := authz.Assistant(authz.AssistantIDOf(record.ID), authz.ProjectIDOf(project))
	for _, check := range []authz.Check{ref.Read(), ref.Write()} {
		allowed, err = authz.GrantsAuthorize(policy, check)
		require.NoError(t, err)
		require.True(t, allowed, check.Scope)
	}
	allowed, err = authz.GrantsAuthorize(policy, authz.Assistant(authz.AssistantIDFrom(uuid.NewString()), authz.ProjectIDOf(project)).Write())
	require.NoError(t, err)
	require.False(t, allowed, "the agent administers only its own assistant")

	// Ordinary assistants receive an explicit permanent mcp:connect grant for
	// the assistants built-in toolset and not for managed-only built-ins.
	require.True(t, hasExactBuiltinConnectGrant(t, grants, project, platformtools.AssistantsPlatformToolsetSlug))
	require.False(t, hasExactBuiltinConnectGrant(t, grants, project, platformtools.PlatformMCPReadToolsetSlug))
	require.False(t, hasExactBuiltinConnectGrant(t, grants, project, platformtools.SpeakeasySlackPlatformToolsetSlug))

	provisioned, err := audittest.AuditLogCountByAction(t.Context(), db, audit.ActionAssistantIdentityProvision)
	require.NoError(t, err)
	require.EqualValues(t, 1, provisioned)
	created, err := audittest.AuditLogCountByAction(t.Context(), db, audit.ActionAgentCreate)
	require.NoError(t, err)
	require.EqualValues(t, 1, created)
}

func hasExactBuiltinConnectGrant(t *testing.T, rows []agentrepo.ListAgentPolicyGrantsRow, project uuid.UUID, slug string) bool {
	t.Helper()
	want := authz.NewSelector(authz.ScopeMCPConnect, platformtools.PlatformToolsetID(slug).String())
	want[authz.SelectorKeyProjectID] = project.String()
	for _, row := range rows {
		if row.Scope != string(authz.ScopeMCPConnect) || row.ExpiresAt.Valid {
			continue
		}
		got, err := authz.SelectorFromRow(row.Selectors)
		require.NoError(t, err)
		if maps.Equal(got, want) {
			return true
		}
	}
	return false
}

func TestCreateManagedAssistantProvisionsBuiltinConnectGrants(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_managed_builtins")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-managed-builtins")
	core := newProvisioningCore(t, db)

	managed, err := core.EnableManagedAssistant(t.Context(), "org-test", project, "user-1", true)
	require.NoError(t, err)
	require.NotNil(t, managed.AgentID)

	grants, err := agentrepo.New(db).ListAgentPolicyGrants(t.Context(), agentrepo.ListAgentPolicyGrantsParams{
		OrganizationID: "org-test",
		AgentID:        uuid.MustParse(*managed.AgentID),
	})
	require.NoError(t, err)
	for _, slug := range []string{
		platformtools.AssistantsPlatformToolsetSlug,
		platformtools.PlatformMCPReadToolsetSlug,
		platformtools.SpeakeasySlackPlatformToolsetSlug,
	} {
		require.True(t, hasExactBuiltinConnectGrant(t, grants, project, slug), "managed assistant must get explicit mcp:connect grant for %s", slug)
	}
}

func TestAssistantAgentNamesAcrossProjects(t *testing.T) {
	t.Parallel()
	for _, secondName := range []string{"Shared assistant", "SHARED ASSISTANT"} {
		t.Run(secondName, func(t *testing.T) {
			t.Parallel()
			db, err := assistantsInfra.CloneTestDatabase(t, "identity_name_projects")
			require.NoError(t, err)
			firstProject := newProvisioningProject(t, db, "identity-name-first")
			secondProject := newProvisioningProject(t, db, "identity-name-second")
			core := newProvisioningCore(t, db)
			var agentIDs []string
			for i, name := range []string{"Shared assistant", secondName} {
				project := []uuid.UUID{firstProject, secondProject}[i]
				record, err := core.CreateAssistant(t.Context(), "org-test", project, "user-1", name, "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
				require.NoError(t, err)
				require.Equal(t, name, record.Name)
				require.Equal(t, string(assistantidentity.Active), record.IdentityState)
				require.NotNil(t, record.AgentID)
				agentIDs = append(agentIDs, *record.AgentID)
				agent, err := agentrepo.New(db).GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: uuid.MustParse(*record.AgentID)})
				require.NoError(t, err)
				require.Equal(t, project, agent.ProjectID.UUID)
				if i == 0 {
					require.Equal(t, name, agent.Name)
				} else {
					require.Regexp(t, "^"+name+` \(assistant [0-9a-f-]{36}\)$`, agent.Name)
				}
			}
			require.NotEqual(t, agentIDs[0], agentIDs[1])
		})
	}
}

func TestAssistantAgentNameCollidesWithUserAgent(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_name_user_agent")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-name-user-agent")
	existing, err := agentrepo.New(db).CreateAgent(t.Context(), agentrepo.CreateAgentParams{OrganizationID: "org-test", OwnerUserID: "user-1", ProjectID: uuid.NullUUID{UUID: project, Valid: true}, Name: "Research assistant"})
	require.NoError(t, err)
	core := newProvisioningCore(t, db)
	record, err := core.CreateAssistant(t.Context(), "org-test", project, "user-1", "Research assistant", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), record.IdentityState)
	require.NotNil(t, record.AgentID)
	agent, err := agentrepo.New(db).GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: uuid.MustParse(*record.AgentID)})
	require.NoError(t, err)
	require.NotEqual(t, existing.ID, agent.ID)
	require.Regexp(t, `^Research assistant \(assistant [0-9a-f-]{36}\)$`, agent.Name)
	unchanged, err := agentrepo.New(db).GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: existing.ID})
	require.NoError(t, err)
	require.Equal(t, existing, unchanged)
}

func TestManagedDashboardTriggerBindsLikeAnyRoot(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_dashboard")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-dashboard")
	core := newProvisioningCore(t, db)

	legacy := createLegacyAssistant(t, db, project, "Legacy managed")
	require.NoError(t, assistantrepo.New(db).CreateProjectManagedAssistant(t.Context(), assistantrepo.CreateProjectManagedAssistantParams{ProjectID: project, AssistantID: legacy.ID}))
	root, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", project, legacy.ID, legacy.Name)
	require.NoError(t, err)
	resolution, err := testIdentityService.Resolve(t.Context(), db, "org-test", project, legacy.ID, root)
	require.NoError(t, err)
	require.Equal(t, assistantidentity.NeverConfigured, resolution.State)

	upgraded, err := core.UpgradeAssistantIdentity(t.Context(), assistantidentity.ProvisionParams{OrganizationID: "org-test", ProjectID: project, AssistantID: legacy.ID, ActorUserID: "user-2", Staff: nil})
	require.NoError(t, err)
	agent, err := agentrepo.New(db).GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: uuid.MustParse(*upgraded.AgentID)})
	require.NoError(t, err)
	require.Equal(t, legacy.Name, agent.Name)
	reused, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", project, legacy.ID, legacy.Name)
	require.NoError(t, err)
	require.Equal(t, root, reused)
	resolution, err = testIdentityService.Resolve(t.Context(), db, "org-test", project, legacy.ID, root)
	require.NoError(t, err)
	require.Equal(t, assistantidentity.Active, resolution.State)

	require.NoError(t, core.DisableManagedAssistant(t.Context(), project, urn.NewPrincipal(urn.PrincipalTypeUser, "user-2"), nil))
	require.ErrorIs(t, testIdentityService.Validate(t.Context(), db, *resolution.Identity), assistantidentity.ErrInvalidIdentity)
	fresh, err := core.EnableManagedAssistant(t.Context(), "org-test", project, "user-1", true)
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), fresh.IdentityState)
	freshRoot, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", project, fresh.ID, fresh.Name)
	require.NoError(t, err)
	resolution, err = testIdentityService.Resolve(t.Context(), db, "org-test", project, fresh.ID, freshRoot)
	require.NoError(t, err)
	require.Equal(t, assistantidentity.Active, resolution.State)
}

func TestUserAgentEditsDoNotBlockAssistantManagement(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_agent_edits")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-agent-edits")
	core := newProvisioningCore(t, db)
	record, err := core.CreateAssistant(t.Context(), "org-test", project, "user-1", "Edited agent", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)
	agents := agentrepo.New(db)
	agentID := uuid.MustParse(*record.AgentID)

	_, err = agents.RenameAgent(t.Context(), agentrepo.RenameAgentParams{OrganizationID: "org-test", ID: agentID, Name: "Renamed by a user"})
	require.NoError(t, err)
	_, err = agents.TransferAgent(t.Context(), agentrepo.TransferAgentParams{OrganizationID: "org-test", ID: agentID, OwnerUserID: "user-2"})
	require.NoError(t, err)
	got, err := core.GetAssistant(t.Context(), project, record.ID)
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), got.IdentityState)

	_, err = agents.SuspendAgent(t.Context(), agentrepo.SuspendAgentParams{OrganizationID: "org-test", ID: agentID})
	require.NoError(t, err)
	got, err = core.GetAssistant(t.Context(), project, record.ID)
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Unavailable), got.IdentityState)

	paused := StatusPaused
	_, err = core.UpdateAssistant(t.Context(), project, record.ID, nil, nil, nil, nil, nil, nil, nil, &paused, nil, nil)
	require.NoError(t, err)
	_, err = core.UpgradeAssistantIdentity(t.Context(), assistantidentity.ProvisionParams{OrganizationID: "org-test", ProjectID: project, AssistantID: record.ID, ActorUserID: "user-1", Staff: nil})
	require.NoError(t, err)
	require.NoError(t, core.DeleteAssistant(t.Context(), project, record.ID, urn.NewPrincipal(urn.PrincipalTypeUser, "user-1"), nil))
	kept, err := agents.GetAgentByID(t.Context(), agentrepo.GetAgentByIDParams{OrganizationID: "org-test", ID: agentID})
	require.NoError(t, err)
	require.Equal(t, lifecycle.Suspended, lifecycle.Derive(kept), "deleting the assistant leaves its agent as the user left it")
	require.Equal(t, "Renamed by a user", kept.Name)
}

func TestDeleteAssistantWithdrawsWorkloads(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_delete")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-delete")
	core := newProvisioningCore(t, db)
	record, err := core.EnableManagedAssistant(t.Context(), "org-test", project, "user-1", true)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", project, record.ID, record.Name)
	require.NoError(t, err)
	resolution, err := testIdentityService.Resolve(t.Context(), db, "org-test", project, record.ID, root)
	require.NoError(t, err)
	require.Equal(t, assistantidentity.Active, resolution.State)

	require.NoError(t, core.DeleteAssistant(t.Context(), project, record.ID, urn.NewPrincipal(urn.PrincipalTypeUser, "user-1"), nil))
	admitted, err := workloadidentity.IsAdmitted(t.Context(), db, workloadidentity.AdmissionParams{OrganizationID: "org-test", ProjectID: uuid.NullUUID{UUID: project, Valid: true}, WorkloadIssuerID: resolution.Identity.IssuerID, Subject: resolution.Identity.Subject})
	require.NoError(t, err)
	require.False(t, admitted)
	_, assigned, err := workloadidentity.ResolveAssignedAgent(t.Context(), db, workloadidentity.AssignmentParams{OrganizationID: "org-test", WorkloadIssuerID: resolution.Identity.IssuerID, Subject: resolution.Identity.Subject})
	require.NoError(t, err)
	require.False(t, assigned)
	states, err := assistantidentity.States(t.Context(), db, project, []uuid.UUID{record.ID})
	require.NoError(t, err)
	require.Equal(t, assistantidentity.NeverConfigured, states[record.ID].State)
}

// Every new assistant gets a dedicated agent.
func TestIdentityProvisioningIsAlwaysOn(t *testing.T) {
	t.Parallel()
	svc, ctx, project, _ := newRBACServiceWithConn(t, "identity_always_on")
	granted := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeAssistantWrite, project.String()), authz.NewGrant(authz.ScopeProjectWrite, project.String()))

	created, err := svc.CreateAssistant(granted, &gen.CreateAssistantPayload{SessionToken: nil, ProjectSlugInput: nil, Name: "Provisioned", Model: "openai/gpt-4o-mini", Instructions: "", Toolsets: nil, McpServers: nil, WarmTTLSeconds: nil, MaxConcurrency: nil, Status: nil})
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), *created.IdentityState)
	managed, err := svc.EnsureManagedAssistant(granted, &gen.EnsureManagedAssistantPayload{SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, string(assistantidentity.Active), *managed.IdentityState)
}

func TestDerivedWorkloadCeilingCarriesAssistantSelfAdministration(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "identity_ceiling")
	require.NoError(t, err)
	project := newProvisioningProject(t, db, "identity-ceiling")
	core := newProvisioningCore(t, db)
	record, err := core.EnableManagedAssistant(t.Context(), "org-test", project, "user-1", true)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", project, record.ID, record.Name)
	require.NoError(t, err)
	resolution, err := testIdentityService.Resolve(t.Context(), db, "org-test", project, record.ID, root)
	require.NoError(t, err)
	require.Equal(t, assistantidentity.Active, resolution.State)

	agentPolicy, err := runtimepolicy.LoadAgentPolicy(t.Context(), db, "org-test", urn.NewPrincipal(urn.PrincipalTypeAgent, resolution.Identity.AgentID.String()))
	require.NoError(t, err)
	grants, err := runtimepolicy.DelegatedRuntimeGrants(agentPolicy, agentPolicy, agentPolicy)
	require.NoError(t, err)
	allowed, err := authz.GrantsAuthorize(grants, authz.Assistant(authz.AssistantIDOf(record.ID), authz.ProjectIDOf(project)).Write())
	require.NoError(t, err)
	require.True(t, allowed, "the ceiling keeps the agent's own-assistant administration")
	allowed, err = authz.GrantsAuthorize(grants, authz.Assistant(authz.AssistantIDFrom(uuid.NewString()), authz.ProjectIDOf(project)).Write())
	require.NoError(t, err)
	require.False(t, allowed)
}
