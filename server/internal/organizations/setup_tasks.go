package organizations

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	setupTaskStatusTodo            = "todo"
	setupTaskStatusInProgress      = "in_progress"
	setupTaskStatusAwaitingSupport = "awaiting_support"
	setupTaskStatusDone            = "done"
)

// setupTaskCompletion says how a task's effective status reaches done.
type setupTaskCompletion string

const (
	// setupTaskCompletionManual: an admin marks the task done.
	setupTaskCompletionManual setupTaskCompletion = "manual"
	// setupTaskCompletionFact: organization facts force the task done.
	setupTaskCompletionFact setupTaskCompletion = "fact"
	// setupTaskCompletionChildren: a group is done once every visible card
	// under it is done. Groups are never marked by hand.
	setupTaskCompletionChildren setupTaskCompletion = "children"
)

type setupTaskDefinition struct {
	Key           string
	Title         string
	Description   string
	Prerequisites []string
	// HiddenByDefault keeps optional tasks off the default board. Persisted
	// visibility and explicit playbook selections override this default.
	HiddenByDefault bool

	// Parent is the setupTaskGroups key this card sits under, or empty for a
	// top-level card. Cards of one group are contiguous in the catalog.
	Parent string

	// Methods are the support matrix integration method slugs the card
	// configures. A card with none, such as identity, applies to every stack.
	Methods []string

	// Plans, when set, narrows the card to organizations whose recorded stack
	// names one of these support matrix plan slugs, on top of the Methods
	// check. Empty means any plan.
	Plans []string

	// Completion is manual or fact; groups derive theirs from their cards.
	Completion setupTaskCompletion
}

// setupTaskGroup nests cards one level. A group has no card of its own: it is
// hidden when every card under it is, done when every visible card is, and
// it cannot be assigned or marked by hand.
type setupTaskGroup struct {
	Key         string
	Title       string
	Description string
}

// setupTaskGroups lists the groups cards may name as Parent. A group appears
// in the wizard where its first card does.
var setupTaskGroups = []setupTaskGroup{
	{Key: "agent-observability", Title: "Set up agent observability", Description: "Connect coding agents to Speakeasy hook telemetry and confirm traffic arrives."},
	{Key: "claude-desktop", Title: "Set up Claude Desktop observability", Description: "Capture Claude Desktop conversations through the observability plugin in Cowork."},
}

// setupTaskCatalog lists every setup card in wizard order. To add a card:
//  1. Add an entry here, under a group if it belongs to one and next to that
//     group's other cards. Only an optional card is HiddenByDefault.
//  2. Add its content to SETUP_CARDS in client/dashboard/src/pages/setup/setup-cards.tsx.
//  3. Add it to the playbooks that should walk it, from the admin dashboard.
//  4. Optionally mark it done from organization facts in projectSetupTasks.
//
// Tests on both sides fail if the catalog, SETUP_CARDS, groups, and presets
// disagree. The catalog is mirrored into onboarding_steps at start-up.
var setupTaskCatalog = []setupTaskDefinition{
	// Core setup: identity, vendor controls, then approved MCP distribution.
	{Key: "identity-provider", Title: "Set up identity provider", Description: "Verify a domain, connect single sign-on, and sync people and groups from the identity provider.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: nil, Plans: nil, Completion: setupTaskCompletionFact},
	{Key: "anthropic-admin-controls", Title: "Set up Anthropic admin controls", Description: "Configure Claude.ai server-managed settings and organization controls for Claude Code and Cowork.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: []string{"settings", "otel"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "cursor-admin-controls", Title: "Set up Cursor admin controls", Description: "Publish the plugin marketplace and import it as a Cursor team marketplace.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: []string{"cursor-marketplace"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "distribute-servers", Title: "Distribute MCP servers", Description: "Publish the plugin marketplace and distribute approved MCP servers through it.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: []string{"device", "plugins"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "claude-plugin-registration", Title: "Distribute MCP servers to Claude Desktop", Description: "Sync the plugin marketplace in Claude.ai and make approved MCP servers available in Claude Desktop.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: []string{"plugins"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "platform-mcp", Title: "Set up Platform MCP", Description: "Connect Platform MCP and distribute its catalog.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: nil, Plans: nil, Completion: setupTaskCompletionManual},
	// Optional observability and advanced integrations. Explicit playbooks and
	// saved visibility continue to select these cards.
	{Key: "enable-logging", Title: "Enable logging", Description: "Record tool calls, I/O, and agent sessions.", Prerequisites: nil, HiddenByDefault: true, Parent: "", Methods: nil, Plans: nil, Completion: setupTaskCompletionFact},
	{Key: "anthropic-observability", Title: "Set up Anthropic observability", Description: "Turn on Anthropic inference hooks in Claude.ai so Claude conversations reach Speakeasy, and confirm traffic arrives.", Prerequisites: nil, HiddenByDefault: true, Parent: "", Methods: []string{"inference"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "instrument-agents", Title: "Set up observability in other platforms", Description: "Install the device agent so Claude Code, Cursor, OpenAI Codex, and other coding agents get the observability plugin and distributed MCP servers, and confirm traffic arrives.", Prerequisites: nil, HiddenByDefault: true, Parent: "agent-observability", Methods: nil, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "confirm-traffic", Title: "Confirm traffic", Description: "Verify that instrumented agents are sending hook events.", Prerequisites: []string{"instrument-agents"}, HiddenByDefault: true, Parent: "agent-observability", Methods: nil, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "claude-org-instructions", Title: "Add Claude organization instructions", Description: "Enable the Claude Desktop observability plugin and network access for conversation capture. On Team, add organization instructions that move conversations into Cowork.", Prerequisites: nil, HiddenByDefault: true, Parent: "claude-desktop", Methods: []string{"cowork-org-instructions"}, Plans: []string{"anthropic-team", "anthropic-enterprise"}, Completion: setupTaskCompletionFact},
	{Key: "additional-agent-config", Title: "Configure integrations", Description: "Import usage, spend, and conversations from the Anthropic, Cursor, and OpenAI admin and compliance APIs.", Prerequisites: nil, HiddenByDefault: true, Parent: "", Methods: []string{"anthropic-api", "cursor-api", "openai-api", "conversations"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "litellm", Title: "Set up LiteLLM", Description: "Point a LiteLLM proxy at Speakeasy so its traffic is scanned by risk policies and lands in observability, and confirm traffic arrives.", Prerequisites: nil, HiddenByDefault: true, Parent: "", Methods: []string{"litellm"}, Plans: nil, Completion: setupTaskCompletionManual},
	{Key: "private-network", Title: "Set up private network access", Description: "Connect Tailscale in organization settings to serve MCP endpoints privately. Enter credentials only in the dashboard, never in an agent conversation.", Prerequisites: nil, HiddenByDefault: true, Parent: "", Methods: nil, Plans: nil, Completion: setupTaskCompletionManual},
	// Policy setup comes last, after optional observability and integrations.
	{Key: "configure-policies", Title: "Configure policies", Description: "Choose the organization's initial risk policies.", Prerequisites: nil, HiddenByDefault: false, Parent: "", Methods: nil, Plans: nil, Completion: setupTaskCompletionManual},
}

var validSetupTaskStatuses = []string{
	setupTaskStatusTodo,
	setupTaskStatusInProgress,
	setupTaskStatusAwaitingSupport,
	setupTaskStatusDone,
}

func (s *Service) ListSetupTasks(ctx context.Context, payload *gen.ListSetupTasksPayload) (*gen.ListSetupTasksResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	repo := orgrepo.New(s.db)
	includeHidden := payload.IncludeHidden != nil && *payload.IncludeHidden && ac.IsAdmin
	optionalCapture := false
	if payload.TaskKey != nil && *payload.TaskKey == "claude-org-instructions" {
		// An exact optional-task lookup is not permission to list hidden tasks.
		// Recheck stack eligibility independently of persisted/playbook visibility.
		verdicts, _, err := cardApplicability(ctx, repo, ac.ActiveOrganizationID, []string{*payload.TaskKey})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "judge optional setup task")
		}
		optionalCapture = verdicts[*payload.TaskKey].applies
	}
	tasks, err := projectSetupTasks(ctx, repo, ac.ActiveOrganizationID, includeHidden || optionalCapture)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "project setup tasks").LogError(ctx, s.logger)
	}
	tasks = slices.DeleteFunc(tasks, func(task *gen.SetupTask) bool {
		if payload.TaskKey != nil && task.Key != *payload.TaskKey {
			return true
		}
		return task.Hidden && !includeHidden && !optionalCapture
	})

	return &gen.ListSetupTasksResult{Tasks: tasks}, nil
}

func (s *Service) UpdateSetupTask(ctx context.Context, payload *gen.UpdateSetupTaskPayload) (*gen.SetupTask, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	if setupTaskDefinitionForKey(payload.TaskKey) == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "unknown setup task").LogError(ctx, s.logger)
	}
	if payload.Status != nil && !slices.Contains(validSetupTaskStatuses, *payload.Status) {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid setup task status").LogError(ctx, s.logger)
	}
	clearAssignee := payload.ClearAssignee != nil && *payload.ClearAssignee
	if payload.Assignee == nil && payload.Status == nil && payload.Hidden == nil && !clearAssignee {
		return nil, oops.E(oops.CodeBadRequest, nil, "setup task update is empty").LogError(ctx, s.logger)
	}
	if payload.Assignee != nil && clearAssignee {
		return nil, oops.E(oops.CodeBadRequest, nil, "assignee and clear_assignee cannot both be set").LogError(ctx, s.logger)
	}

	adminErr := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin())
	if (payload.Assignee != nil || clearAssignee) && adminErr != nil {
		return nil, adminErr
	}
	if payload.Hidden != nil {
		if _, _, err := auth.RequirePlatformAdmin(ctx, s.logger); err != nil {
			return nil, err
		}
		if err := authz.RequireWritable(ctx); err != nil {
			return nil, err
		}
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin setup task update").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	repo := orgrepo.New(tx)

	organization, err := repo.LockOrganizationForSetupTaskUpdate(ctx, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock organization setup tasks").LogError(ctx, s.logger)
	}
	beforeTasks, err := projectSetupTasks(ctx, repo, ac.ActiveOrganizationID, payload.TaskKey == "claude-org-instructions")
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "project setup tasks before update").LogError(ctx, s.logger)
	}
	before := setupTaskByKey(beforeTasks, payload.TaskKey)
	if before == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "unknown setup task").LogError(ctx, s.logger)
	}

	if payload.Status != nil && adminErr != nil {
		if !setupTaskAssignedTo(before, ac) {
			return nil, adminErr
		}
		// A member may move their own task, which checks no write scope.
		if err := authz.RequireWritable(ctx); err != nil {
			return nil, err
		}
	}
	if payload.Status != nil && *payload.Status != setupTaskStatusTodo && len(before.BlockedBy) > 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "blocked setup tasks must remain todo").LogError(ctx, s.logger)
	}

	if payload.TaskKey == "claude-org-instructions" && payload.Status != nil &&
		*payload.Status == setupTaskStatusDone && before.Status != setupTaskStatusDone && !before.CompletedByFact {
		return nil, oops.E(oops.CodeBadRequest, nil, "capture a Cowork conversation before completing this setup task").LogError(ctx, s.logger)
	}

	emptyText := pgtype.Text{String: "", Valid: false}
	emptyTime := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	stored := orgrepo.OrganizationSetupTask{
		OrganizationID: ac.ActiveOrganizationID,
		TaskKey:        setupTaskStateKey(payload.TaskKey),
		Status:         setupTaskStatusTodo,
		AssigneeUserID: emptyText,
		AssigneeEmail:  emptyText,
		HiddenAt:       emptyTime,
		CreatedAt:      emptyTime,
		UpdatedAt:      emptyTime,
	}
	row, err := repo.GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{OrganizationID: ac.ActiveOrganizationID, TaskKey: setupTaskStateKey(payload.TaskKey)})
	if errors.Is(err, pgx.ErrNoRows) && payload.TaskKey == "claude-org-instructions" {
		// Copy legacy capture setup progress on its first edit, leaving the
		// historical record intact and MCP distribution independent.
		row, err = repo.GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{OrganizationID: ac.ActiveOrganizationID, TaskKey: "claude-plugin-registration"})
		row = legacyCaptureSetupState(row)
		row.TaskKey = payload.TaskKey
	}
	if err == nil {
		stored = row
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "get setup task state").LogError(ctx, s.logger)
	} else if before.Hidden {
		stored.HiddenAt = pgtype.Timestamptz{Time: time.Now().UTC(), InfinityModifier: pgtype.Finite, Valid: true}
	}

	if payload.Status != nil {
		stored.Status = *payload.Status
	}
	if payload.Assignee != nil {
		userID, email, err := validateSetupTaskAssignee(ctx, repo, ac.ActiveOrganizationID, payload.Assignee)
		if err != nil {
			return nil, err
		}
		stored.AssigneeUserID = userID
		stored.AssigneeEmail = email
		if payload.Status == nil && before.Status == setupTaskStatusTodo && len(before.BlockedBy) == 0 {
			stored.Status = setupTaskStatusInProgress
		}
	} else if clearAssignee {
		stored.AssigneeUserID = emptyText
		stored.AssigneeEmail = emptyText
	}
	if payload.Hidden != nil {
		if *payload.Hidden {
			stored.HiddenAt = pgtype.Timestamptz{Time: time.Now().UTC(), InfinityModifier: pgtype.Finite, Valid: true}
		} else {
			stored.HiddenAt = emptyTime
		}
	}

	updated, err := repo.UpsertOrganizationSetupTask(ctx, orgrepo.UpsertOrganizationSetupTaskParams{
		OrganizationID: stored.OrganizationID,
		TaskKey:        stored.TaskKey,
		Status:         stored.Status,
		AssigneeUserID: stored.AssigneeUserID,
		AssigneeEmail:  stored.AssigneeEmail,
		HiddenAt:       stored.HiddenAt,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "update setup task").LogError(ctx, s.logger)
	}

	afterTasks, err := projectSetupTasks(ctx, repo, ac.ActiveOrganizationID, payload.TaskKey == "claude-org-instructions")
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "project setup tasks after update").LogError(ctx, s.logger)
	}
	after := setupTaskByKey(afterTasks, payload.TaskKey)
	if err := s.audit.LogOrganizationSetupTaskUpdated(ctx, tx, audit.LogOrganizationSetupTaskUpdatedEvent{
		OrganizationID: ac.ActiveOrganizationID,
		Actor:          urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID), ActorDisplayName: ac.Email, ActorSlug: nil,
		OrganizationName: organization.Name, OrganizationSlug: organization.Slug, TaskKey: payload.TaskKey,
		SetupTaskSnapshotBefore: setupTaskAuditSnapshot(before), SetupTaskSnapshotAfter: setupTaskAuditSnapshot(after),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log setup task update").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit setup task update").LogError(ctx, s.logger)
	}

	if payload.Assignee != nil && !sameSetupTaskAssignee(before.Assignee, after.Assignee) {
		detached := context.WithoutCancel(ctx)
		go func() {
			emailCtx, cancel := context.WithTimeout(detached, 10*time.Second)
			defer cancel()
			s.sendSetupTaskAssignmentEmail(emailCtx, ac, organization, after, updated.UpdatedAt.Time)
		}()
	}

	return after, nil
}

func (s *Service) sendSetupTaskAssignmentEmail(ctx context.Context, ac *contextvalues.AuthContext, organization orgrepo.OrganizationMetadatum, task *gen.SetupTask, assignmentTime time.Time) {
	if s.email == nil || task == nil || task.Assignee == nil || strings.TrimSpace(task.Assignee.Email) == "" {
		return
	}

	assignerName := strings.TrimSpace(conv.PtrValOr(ac.Email, ac.UserID))
	if user, err := userrepo.New(s.db).GetUser(ctx, ac.UserID); err == nil {
		if displayName := strings.TrimSpace(user.DisplayName); displayName != "" {
			assignerName = displayName
		} else if userEmail := strings.TrimSpace(user.Email); userEmail != "" {
			assignerName = userEmail
		}
	}

	ctx = email.WithQueuedAt(ctx, assignmentTime)
	recipient := conv.NormalizeEmail(task.Assignee.Email)
	setupLink := fmt.Sprintf("%s/%s/setup?task=%s", strings.TrimRight(s.orgHosts.SiteURL(organization.DefaultHost).String(), "/"), organization.Slug, setupTaskLinkKey(task.Key))
	idempotencyKey := "setup-task-assignment:" + email.RecipientIdempotencyKey(recipient, ac.ActiveOrganizationID, task.Key)
	tmpl := email.SetupTaskAssignment{
		AssignerName:     assignerName,
		OrganizationName: organization.Name,
		TaskTitle:        task.Title,
		TaskDescription:  task.Description,
		SetupLink:        setupLink,
	}
	if err := s.email.SendIdempotentForOrganization(ctx, ac.ActiveOrganizationID, recipient, idempotencyKey, tmpl); err != nil {
		if errors.Is(err, email.ErrSuppressed) {
			return
		}
		if errors.Is(err, email.ErrSendBudgetExceeded) {
			s.logger.WarnContext(ctx, "setup task assignment email suppressed by send budget", attr.SlogOrganizationID(ac.ActiveOrganizationID))
			return
		}
		s.logger.ErrorContext(ctx, "failed to send setup task assignment email", attr.SlogError(err), attr.SlogOrganizationID(ac.ActiveOrganizationID))
	}
}

// setupTaskLinkKey distinguishes new distribution emails from pre-split capture
// assignment links, which used the public registration key.
func setupTaskLinkKey(key string) string {
	if key == "claude-plugin-registration" {
		return "claude-mcp-distribution"
	}
	return key
}

// setupTaskStateKey keeps the public registration slug stable while giving MCP
// distribution its own progress record. Legacy registration state belongs to capture.
func setupTaskStateKey(key string) string {
	if key == "claude-plugin-registration" {
		return "claude-mcp-distribution"
	}
	return key
}

// legacyCaptureSetupState preserves setup progress without mistaking completed
// registration for a captured conversation.
func legacyCaptureSetupState(state orgrepo.OrganizationSetupTask) orgrepo.OrganizationSetupTask {
	if state.Status == setupTaskStatusDone {
		state.Status = setupTaskStatusInProgress
	}
	return state
}

func sameSetupTaskAssignee(before, after *gen.SetupTaskAssignee) bool {
	if before == nil || after == nil {
		return before == nil && after == nil
	}
	if before.UserID != nil && after.UserID != nil {
		return *before.UserID == *after.UserID
	}
	return conv.NormalizeEmail(before.Email) == conv.NormalizeEmail(after.Email)
}

func projectSetupTasks(ctx context.Context, repo *orgrepo.Queries, organizationID string, includeHiddenCapture bool) ([]*gen.SetupTask, error) {
	rows, err := repo.ListOrganizationSetupTasks(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list setup task state")
	}
	members, err := repo.ListOrganizationUsers(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list setup task assignees")
	}
	facts, err := repo.GetSetupTaskCompletionFacts(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get setup task completion facts")
	}

	stateByKey := make(map[string]orgrepo.OrganizationSetupTask, len(rows))
	for _, row := range rows {
		stateByKey[row.TaskKey] = row
	}
	// An assigned playbook decides what the wizard walks and in what order;
	// without one, the saved visibility and the catalog defaults do.
	playbookOrder, followPlaybook, err := assignedPlaybookOrder(ctx, repo, organizationID)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]bool, len(playbookOrder))
	for _, key := range playbookOrder {
		selected[key] = true
	}
	// The recorded stack hides a card none of whose methods it can use, with or
	// without a playbook, since staff can edit the stack after assigning one.
	// Without a recorded stack nothing is hidden: an unknown stack is not an
	// unsupported one.
	cardKeys := make([]string, 0, len(setupTaskCatalog))
	for _, definition := range setupTaskCatalog {
		cardKeys = append(cardKeys, definition.Key)
	}
	verdicts, stackRecorded, err := cardApplicability(ctx, repo, organizationID, cardKeys)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "judge setup tasks against the onboarding stack")
	}
	membersByID := make(map[string]orgrepo.ListOrganizationUsersRow, len(members))
	membersByEmail := make(map[string]orgrepo.ListOrganizationUsersRow, len(members))
	slices.SortFunc(members, func(a, b orgrepo.ListOrganizationUsersRow) int {
		if result := cmp.Compare(conv.NormalizeEmail(a.UserEmail), conv.NormalizeEmail(b.UserEmail)); result != 0 {
			return result
		}
		aNormalized := a.UserEmail == conv.NormalizeEmail(a.UserEmail)
		bNormalized := b.UserEmail == conv.NormalizeEmail(b.UserEmail)
		if aNormalized != bNormalized {
			if aNormalized {
				return -1
			}
			return 1
		}
		if result := a.CreatedAt.Time.Compare(b.CreatedAt.Time); result != 0 {
			return result
		}
		return cmp.Compare(a.UserID.String, b.UserID.String)
	})
	for _, member := range members {
		if member.UserID.Valid {
			membersByID[member.UserID.String] = member
		}
		normalizedEmail := conv.NormalizeEmail(member.UserEmail)
		if _, exists := membersByEmail[normalizedEmail]; !exists {
			membersByEmail[normalizedEmail] = member
		}
	}

	tasks := make([]*gen.SetupTask, 0, len(setupTaskCatalog))
	for _, definition := range setupTaskCatalog {
		state, persisted := stateByKey[setupTaskStateKey(definition.Key)]
		// Preserve historical setup progress without treating registration as
		// evidence that a conversation was captured.
		if !persisted && definition.Key == "claude-org-instructions" {
			state, persisted = stateByKey["claude-plugin-registration"]
			state = legacyCaptureSetupState(state)
		}
		status := setupTaskStatusTodo
		// Persisted visibility overrides the catalog default in both directions.
		hidden := definition.HiddenByDefault
		var assignee *gen.SetupTaskAssignee
		if persisted {
			status = state.Status
			hidden = state.HiddenAt.Valid
			assignee = setupTaskAssigneeView(state, membersByID, membersByEmail)
		}
		if followPlaybook {
			hidden = !selected[definition.Key]
		}
		if verdict, judged := verdicts[definition.Key]; stackRecorded && judged && !verdict.applies {
			hidden = true
		}
		completedByFact := definition.Completion == setupTaskCompletionFact && setupTaskFact(definition.Key, facts)
		// Avoid probing organization-wide message history for hidden capture
		// unless this request actually needs the hidden card.
		if definition.Key == "claude-org-instructions" && (!hidden || includeHiddenCapture) {
			completedByFact, err = repo.HasClaudeCaptureEvidence(ctx, organizationID)
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "check Claude capture evidence")
			}
		}
		if completedByFact {
			status = setupTaskStatusDone
		} else if definition.Key == "claude-org-instructions" && status == setupTaskStatusDone {
			// Historical manual completion is not transcript evidence, even when
			// saved under the explicit capture key. Preserve the stored row;
			// genuine observed capture still completes above.
			status = setupTaskStatusInProgress
		}
		tasks = append(tasks, &gen.SetupTask{Key: definition.Key, Title: definition.Title, Description: definition.Description, Status: status, CompletedByFact: completedByFact, Assignee: assignee, BlockedBy: []string{}, Hidden: hidden, ParentKey: conv.PtrEmpty(definition.Parent), Group: false})
	}

	for index, definition := range setupTaskCatalog {
		if tasks[index].CompletedByFact {
			continue
		}
		for _, prerequisite := range definition.Prerequisites {
			prerequisiteTask := setupTaskByKey(tasks, prerequisite)
			if prerequisiteTask != nil && !prerequisiteTask.Hidden && prerequisiteTask.Status != setupTaskStatusDone {
				tasks[index].BlockedBy = append(tasks[index].BlockedBy, prerequisite)
				tasks[index].Status = setupTaskStatusTodo
			}
		}
	}

	if followPlaybook {
		tasks = inPlaybookOrder(tasks, playbookOrder)
	}
	return withSetupTaskGroups(tasks), nil
}

// assignedPlaybookOrder returns the cards of the organization's playbook in
// walking order, and whether a playbook is assigned at all.
func assignedPlaybookOrder(ctx context.Context, repo *orgrepo.Queries, organizationID string) ([]string, bool, error) {
	assignment, err := repo.GetOrganizationOnboardingPlaybookID(ctx, organizationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, oops.E(oops.CodeUnexpected, err, "load onboarding playbook assignment")
	}
	if !assignment.PlaybookID.Valid {
		return nil, false, nil
	}
	topLevel, err := repo.ListOrganizationOnboardingPlaybookSteps(ctx, organizationID)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "list onboarding playbook steps")
	}
	if len(topLevel) == 0 {
		// The playbook was retired: back to the saved selection.
		return nil, false, nil
	}
	return playbookCards(topLevel), true, nil
}

// inPlaybookOrder puts the playbook's cards first, in its order, and the rest
// after in catalog order.
func inPlaybookOrder(cards []*gen.SetupTask, order []string) []*gen.SetupTask {
	sorted := make([]*gen.SetupTask, 0, len(cards))
	for _, key := range order {
		if card := setupTaskByKey(cards, key); card != nil {
			sorted = append(sorted, card)
		}
	}
	for _, card := range cards {
		if !slices.Contains(order, card.Key) {
			sorted = append(sorted, card)
		}
	}
	return sorted
}

// setupTaskFact reports whether organization facts complete a fact-completed
// card.
func setupTaskFact(key string, facts orgrepo.GetSetupTaskCompletionFactsRow) bool {
	switch key {
	case "identity-provider":
		// The identity provider card covers domain verification, single
		// sign-on and directory sync, so it only completes by fact once single
		// sign-on and directory sync are configured; an admin who skips
		// directory sync marks the card done by hand.
		return facts.SsoConfigured && facts.DsyncConfigured
	case "enable-logging":
		return facts.LoggingEnabled
	default:
		return false
	}
}

// withSetupTaskGroups places each group ahead of its first card and derives
// the group's state from its cards: hidden when every card is, done when
// every visible card is, and complete by fact only when every visible card is.
func withSetupTaskGroups(cards []*gen.SetupTask) []*gen.SetupTask {
	tasks := make([]*gen.SetupTask, 0, len(cards)+len(setupTaskGroups))
	placed := make(map[string]bool, len(setupTaskGroups))
	for _, card := range cards {
		parent := conv.PtrValOr(card.ParentKey, "")
		if parent != "" && !placed[parent] {
			placed[parent] = true
			tasks = append(tasks, setupTaskGroupView(parent, cards))
		}
		tasks = append(tasks, card)
	}
	return tasks
}

func setupTaskGroupView(key string, cards []*gen.SetupTask) *gen.SetupTask {
	group := setupTaskGroupForKey(key)
	hidden, done, byFact := true, true, true
	for _, card := range cards {
		if conv.PtrValOr(card.ParentKey, "") != key || card.Hidden {
			continue
		}
		hidden = false
		if card.Status != setupTaskStatusDone {
			done = false
		}
		if !card.CompletedByFact {
			byFact = false
		}
	}
	status := setupTaskStatusTodo
	if !hidden && done {
		status = setupTaskStatusDone
	}
	return &gen.SetupTask{Key: group.Key, Title: group.Title, Description: group.Description, Status: status, CompletedByFact: !hidden && byFact, Assignee: nil, BlockedBy: []string{}, Hidden: hidden, ParentKey: nil, Group: true}
}

func setupTaskGroupForKey(key string) *setupTaskGroup {
	for index := range setupTaskGroups {
		if setupTaskGroups[index].Key == key {
			return &setupTaskGroups[index]
		}
	}
	return nil
}

func setupTaskDefinitionForKey(key string) *setupTaskDefinition {
	for index := range setupTaskCatalog {
		if setupTaskCatalog[index].Key == key {
			return &setupTaskCatalog[index]
		}
	}
	return nil
}

func setupTaskByKey(tasks []*gen.SetupTask, key string) *gen.SetupTask {
	for _, task := range tasks {
		if task.Key == key {
			return task
		}
	}
	return nil
}

func setupTaskAssigneeView(state orgrepo.OrganizationSetupTask, membersByID, membersByEmail map[string]orgrepo.ListOrganizationUsersRow) *gen.SetupTaskAssignee {
	var member orgrepo.ListOrganizationUsersRow
	var found bool
	if state.AssigneeUserID.Valid {
		member, found = membersByID[state.AssigneeUserID.String]
	} else if state.AssigneeEmail.Valid {
		member, found = membersByEmail[conv.NormalizeEmail(state.AssigneeEmail.String)]
	}
	if found {
		return &gen.SetupTaskAssignee{UserID: conv.FromPGText[string](member.UserID), Email: member.UserEmail, Name: conv.PtrEmpty(member.UserDisplayName), PhotoURL: conv.FromPGText[string](member.UserPhotoUrl)}
	}
	if state.AssigneeEmail.Valid {
		return &gen.SetupTaskAssignee{UserID: nil, Email: state.AssigneeEmail.String, Name: nil, PhotoURL: nil}
	}
	return nil
}

func validateSetupTaskAssignee(ctx context.Context, repo *orgrepo.Queries, organizationID string, input *gen.SetupTaskAssigneeInput) (pgtype.Text, pgtype.Text, error) {
	emptyText := pgtype.Text{String: "", Valid: false}
	userID := strings.TrimSpace(conv.PtrValOr(input.UserID, ""))
	rawEmail := strings.TrimSpace(conv.PtrValOr(input.Email, ""))
	if (userID == "") == (rawEmail == "") {
		return emptyText, emptyText, oops.E(oops.CodeBadRequest, nil, "assignee must contain exactly one of user_id or email")
	}
	if userID != "" {
		active, err := repo.HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{UserID: userID, OrganizationID: organizationID})
		if err != nil {
			return emptyText, emptyText, oops.E(oops.CodeUnexpected, err, "validate setup task assignee")
		}
		if !active {
			return emptyText, emptyText, oops.E(oops.CodeBadRequest, nil, "assignee must be an active organization member")
		}
		return conv.ToPGText(userID), emptyText, nil
	}
	assigneeEmail, ok := email.NormalizeMailbox(rawEmail)
	if !ok {
		return emptyText, emptyText, oops.E(oops.CodeBadRequest, nil, "assignee email must be valid")
	}
	return emptyText, conv.ToPGText(assigneeEmail), nil
}

func setupTaskAssignedTo(task *gen.SetupTask, ac *contextvalues.AuthContext) bool {
	if task.Assignee == nil {
		return false
	}
	return (task.Assignee.UserID != nil && *task.Assignee.UserID == ac.UserID) || conv.NormalizeEmail(task.Assignee.Email) == conv.NormalizeEmail(conv.PtrValOr(ac.Email, ""))
}

func setupTaskAuditSnapshot(task *gen.SetupTask) *audit.OrganizationSetupTaskSnapshot {
	if task == nil {
		return nil
	}
	var assignee *audit.OrganizationSetupTaskAssigneeSnapshot
	if task.Assignee != nil {
		assignee = &audit.OrganizationSetupTaskAssigneeSnapshot{
			UserID: task.Assignee.UserID, Email: task.Assignee.Email,
			Name: task.Assignee.Name, PhotoURL: task.Assignee.PhotoURL,
		}
	}
	return &audit.OrganizationSetupTaskSnapshot{
		Key: task.Key, Title: task.Title, Description: task.Description, Status: task.Status,
		Assignee: assignee, BlockedBy: task.BlockedBy, Hidden: task.Hidden,
	}
}

// SubmitOnboardingSurvey assigns the default playbook of the survey's use
// case, checked against the recorded stack like any assignment. Callers
// never pick steps.
func (s *Service) SubmitOnboardingSurvey(ctx context.Context, payload *gen.SubmitOnboardingSurveyPayload) (*gen.ListSetupTasksResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	queries := orgrepo.New(s.db)
	useCase, err := queries.GetOnboardingUseCaseBySlug(ctx, payload.UseCase)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeBadRequest, nil, "unknown onboarding use case").LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load onboarding use case").LogError(ctx, s.logger)
	}
	playbook, err := queries.GetOnboardingDefaultPlaybook(ctx, conv.ToNullUUID(useCase.ID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeBadRequest, nil, "use case %q has no default playbook yet", payload.UseCase).LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load default onboarding playbook").LogError(ctx, s.logger)
	}
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID)
	if _, err := AssignOrganizationOnboardingPlaybook(ctx, s.db, s.audit, ac.ActiveOrganizationID, &playbook.ID, actor, ac.Email); err != nil {
		return nil, fmt.Errorf("save onboarding survey result: %w", err)
	}
	return s.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: nil, TaskKey: nil, SessionToken: payload.SessionToken})
}
