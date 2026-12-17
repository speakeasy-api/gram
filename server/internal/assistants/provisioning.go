package assistants

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/conv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// managedAssistantInstructions is the system prompt for the platform-managed
// assistant that powers the AI Insights sidebar. Ported from the inline prompt
// that previously lived in the dashboard (insights-sidebar.tsx); the dynamic
// "current date" line was dropped because the runtime composes time context
// separately.
//
//go:embed managed_assistant_instructions.txt
var managedAssistantInstructions string

// shippedManagedAssistantInstructions holds the SHA-256 of every version of
// managed_assistant_instructions.txt that has shipped. A managed assistant
// copies the prompt into assistants.instructions when it is created, so older
// assistants keep the version they started with. A saved prompt that matches
// one of these hashes was never edited and is safe to replace with the
// current one. Add the new hash here whenever the file changes.
var shippedManagedAssistantInstructions = map[string]struct{}{
	"8e8167b18cc482675617a19c664df4c0438662d09d4a90ef3e57fb82d63a7c8c": {},
	"2b689a080a550bb3246f0ad754f4d2ef8d097919bcc04a38f29dd75bc8413c28": {},
	"86d661fbc2826e9390514a134504bbc2a2cbd3d43d032cf8c63a152823117e1c": {},
	"74e42ada0f39448be615caeba516b84427abd7382176188269dbc384ea0355e5": {},
	"317a8cf3b9316d7d8b810ccfc70b1c82fc2c3e93a886c0806337016cf1fd475e": {},
	"98aa6db53322c6a396928b5709d31a8a5a37249e0467d6e4350aadcc452994cc": {},
	"a4cb9ab5e1611176e055a1cef69bbd1ba2b293512be8f20e56ede6a9290939df": {},
	"2c9926a47e4ff5c3d100c6a1dd60daebf0aa8bcafa57ee4d26cca5436cfa5e48": {},
	"05c5372488ef5589f93df91b1fe5f23ead57e9a78a21cb8105c658354ef2ccf0": {},
	"5611c835404ef600152cce9eb90a494780524ad6894d598c5c41205b5222a81d": {},
	"ac6083b899dda605eaed6ad73a49cae3ffe9275bbdc87d6083d5ffc58ae54453": {},
	"a94976de44bb076e7ccf4ee0ebcd518cdfb08c96a18646fc7ce6c95602ce378e": {},
	"9b65268d8c2a00603873bd6aaba80c6f91d4bc1b165bfd688f1444231e2d528b": {},
	"6723c82e34974bd50828080cc475619ee45821afd1b7b4e491ed8f0295863824": {},
	"2a4d5be7f43f08b4cebc06fe993fe3fd873667b003d9ca535a07f07aba5a60d1": {},
	"19339a0f32c40f0a13155c21ffd8719ae249514cdfabf19e312956ccf05cc219": {},
}

// currentAssistantInstructions returns the current managed prompt when stored
// is an unedited copy of any shipped version, and stored otherwise.
func currentAssistantInstructions(stored string) string {
	sum := sha256.Sum256([]byte(stored))
	if _, ok := shippedManagedAssistantInstructions[hex.EncodeToString(sum[:])]; ok {
		return managedAssistantInstructions
	}
	return stored
}

const (
	// managedAssistantModel is the default model for the platform-managed
	// assistant. Kept aligned with the in-app default chat model.
	managedAssistantModel = "anthropic/claude-opus-5"

	// Schema defaults for the assistants table, applied explicitly so the
	// managed assistant's intent is visible at the call site.
	managedAssistantWarmTTLSeconds int64 = 60
	managedAssistantMaxConcurrency int64 = 10
)

// ErrManagedAssistantNameTaken is returned by EnableManagedAssistant when a
// non-managed assistant already occupies the managed assistant's name in the
// project. The caller should ask the user to rename or remove it.
var ErrManagedAssistantNameTaken = errors.New("an assistant with the managed assistant's name already exists in this project")

// ErrAssistantTurnSkillUnavailable means at least one skill selected for a
// dashboard turn is not an active project skill with a valid version.
var ErrAssistantTurnSkillUnavailable = errors.New("one or more selected skills are unavailable")

// ErrAssistantTurnSkillContextTooLarge prevents selected skill contents from
// overwhelming the model context or the trigger event payload.
var ErrAssistantTurnSkillContextTooLarge = errors.New("selected skill context is too large")

const maxAssistantTurnSkillContextBytes = 256 * 1024

// ErrAssistantTurnAttachmentUnavailable means at least one attachment id sent
// with a dashboard turn is not a chat attachment asset in the project.
var ErrAssistantTurnAttachmentUnavailable = errors.New("one or more attachments are unavailable")

// managedAssistantName composes a project's managed-assistant display name. The
// project name is embedded so the per-project assistants stay distinguishable
// across an organization. project.name is capped at 40 chars and assistants.name
// at 120, so the composed name always fits. The user-facing dashboard surfaces
// (card, sidebar) render the plain "Project Assistant" label; this fuller name
// is what shows in org-wide / admin assistant listings.
func managedAssistantName(projectName string) string {
	return fmt.Sprintf("Project Assistant for %s", projectName)
}

// EnableManagedAssistant turns on the managed assistant for a project: it
// creates the assistant (with no toolsets attached) and records it in
// project_managed_assistants. The managed assistant exists only while this
// mapping row does — disabling or removing the project tears it down.
//
// Idempotent and safe under concurrency: the fast path returns the existing
// managed assistant, and an enable that loses a race is recovered by re-reading
// the winner. A unique violation has two causes — a concurrent enable (the
// mapping now exists, so the re-read returns it) or a non-managed assistant
// already holding the name (no mapping, so we surface ErrManagedAssistantNameTaken).
//
// createdByUserID may be empty for system-initiated enablement; it is recorded
// as NULL in that case. provisionIdentity gives a newly created managed
// assistant its dedicated agent and requires a non-empty createdByUserID.
func (s *ServiceCore) EnableManagedAssistant(
	ctx context.Context,
	organizationID string,
	projectID uuid.UUID,
	createdByUserID string,
	provisionIdentity bool,
) (assistantRecord, error) {
	existing, err := s.GetManagedAssistant(ctx, projectID)
	switch {
	case err == nil:
		// Repair managed assistants provisioned before dashboard ingress existed:
		// the trigger is provisioned lazily here so re-running enable is enough.
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
				return err
			}
			// Repair any bound agent, including a suspended or revoked one, so
			// the ceiling is in place when it becomes active again.
			if provisionIdentity && existing.IdentityState != string(assistantidentity.NeverConfigured) {
				if err := s.ensureManagedOrganizationRead(ctx, tx, organizationID, projectID, existing.ID, urn.NewPrincipal(urn.PrincipalTypeUser, createdByUserID)); err != nil {
					return err
				}
			}
			return s.ensureDashboardTrigger(ctx, tx, organizationID, projectID, existing.ID, existing.Name, true)
		}); err != nil {
			return assistantRecord{}, fmt.Errorf("heal managed assistant dashboard trigger: %w", err)
		}
		return existing, nil
	case errors.Is(err, pgx.ErrNoRows):
		// fall through to create
	default:
		return assistantRecord{}, err
	}

	projectName, err := assistantrepo.New(s.db).GetProjectName(ctx, projectID)
	if err != nil {
		return assistantRecord{}, fmt.Errorf("load project for managed assistant: %w", err)
	}
	name := managedAssistantName(projectName)

	record, err := s.createManagedAssistant(ctx, organizationID, projectID, name, createdByUserID, provisionIdentity)
	if err == nil {
		return record, nil
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		recovered, reErr := s.GetManagedAssistant(ctx, projectID)
		if reErr == nil {
			return recovered, nil
		}
		if errors.Is(reErr, pgx.ErrNoRows) {
			return assistantRecord{}, fmt.Errorf("%w: %q — rename or remove it to enable the managed assistant for this project", ErrManagedAssistantNameTaken, name)
		}
		return assistantRecord{}, reErr
	}
	return assistantRecord{}, err
}

// GetManagedAssistant resolves a project's managed assistant and hydrates its
// management read model. Returns pgx.ErrNoRows when the feature isn't enabled for the project.
func (s *ServiceCore) GetManagedAssistant(ctx context.Context, projectID uuid.UUID) (assistantRecord, error) {
	row, err := assistantrepo.New(s.db).GetManagedAssistantByProject(ctx, projectID)
	if err != nil {
		return assistantRecord{}, fmt.Errorf("get managed assistant: %w", err)
	}
	record := assistantRecordFromManagedRow(row)
	if err := s.hydrateAssistantToolSources(ctx, projectID, &record); err != nil {
		return assistantRecord{}, err
	}
	if err := s.hydrateAssistantSkills(ctx, projectID, &record); err != nil {
		return assistantRecord{}, err
	}
	if err := s.hydrateAssistantIdentityState(ctx, projectID, &record); err != nil {
		return assistantRecord{}, err
	}
	return record, nil
}

// DisableManagedAssistant turns the managed assistant off for a project: it
// removes the mapping and soft-deletes the assistant. No-op when the project
// has no managed assistant.
func (s *ServiceCore) DisableManagedAssistant(ctx context.Context, projectID uuid.UUID, actor urn.Principal, actorDisplayName *string) error {
	row, err := assistantrepo.New(s.db).GetManagedAssistantByProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("get managed assistant: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin disable managed assistant tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.identities.TombstoneAssistant(ctx, tx, projectID, row.ID, actor, actorDisplayName); err != nil {
		return fmt.Errorf("withdraw managed assistant workload identity: %w", err)
	}
	queries := assistantrepo.New(tx)
	if err := queries.DeleteProjectManagedAssistant(ctx, projectID); err != nil {
		return fmt.Errorf("delete managed assistant mapping: %w", err)
	}
	if err := queries.DeleteAssistant(ctx, assistantrepo.DeleteAssistantParams{
		AssistantID: row.ID,
		ProjectID:   projectID,
	}); err != nil {
		return fmt.Errorf("soft-delete managed assistant: %w", err)
	}
	if err := queries.RetireAssistantMCPOAuthClients(ctx, assistantrepo.RetireAssistantMCPOAuthClientsParams{
		AssistantID: row.ID,
		ProjectID:   projectID,
	}); err != nil {
		return fmt.Errorf("retire managed assistant mcp oauth clients: %w", err)
	}
	if err := s.revokeAssistantSkillDistributions(ctx, tx, projectID, row.ID, actor, actorDisplayName); err != nil {
		return err
	}

	triggerQueries := triggerrepo.New(tx)
	instances, err := triggerQueries.ListActiveTriggerInstancesByTarget(ctx, dashboardTriggerTarget(projectID, row.ID))
	if err != nil {
		return fmt.Errorf("list dashboard trigger instances: %w", err)
	}
	for _, inst := range instances {
		if _, err := triggerQueries.DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{
			ID:        inst.ID,
			ProjectID: projectID,
		}); err != nil {
			return fmt.Errorf("delete dashboard trigger instance: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit disable managed assistant tx: %w", err)
	}
	return nil
}

// dashboardTriggerTarget selects the managed assistant's dashboard direct-ingress
// trigger instance. Provisioning and teardown must key on the same target, so the
// selector lives in one place.
func dashboardTriggerTarget(projectID, assistantID uuid.UUID) triggerrepo.ListActiveTriggerInstancesByTargetParams {
	return triggerrepo.ListActiveTriggerInstancesByTargetParams{
		ProjectID:      projectID,
		DefinitionSlug: sourceKindDashboard,
		TargetKind:     bgtriggers.TargetKindAssistant,
		TargetRef:      assistantID.String(),
	}
}

// ensureDashboardTrigger provisions the direct-ingress trigger instance that
// routes dashboard sidebar messages to the managed assistant, creating one only
// when absent. Idempotent so the enable fast path can heal a managed assistant
// that predates dashboard ingress without depending on a fresh create. A new
// trigger is bound to the assistant's workload identity like any other root.
// allowReplacement is reserved for explicit enable/configuration and authorized
// user sends. Background credential repair cannot replace suspended authority.
// The caller must hold organization execution admission before any identity locks.
func (s *ServiceCore) ensureDashboardTrigger(ctx context.Context, tx pgx.Tx, organizationID string, projectID, assistantID uuid.UUID, name string, allowReplacement bool) error {
	// An active explicit replacement wins over suspended history. Missing roots
	// may only be repaired when no prior authority was retired by suspension.
	instances, err := triggerrepo.New(tx).ListActiveTriggerInstancesByTarget(ctx, dashboardTriggerTarget(projectID, assistantID))
	if err != nil {
		return fmt.Errorf("find dashboard trigger: %w", err)
	}
	if len(instances) > 0 {
		return nil
	}
	suspended, err := assistantrepo.New(tx).HasSuspendedAssistantDirectTrigger(ctx, assistantrepo.HasSuspendedAssistantDirectTriggerParams{
		ProjectID: projectID, TargetRef: assistantID.String(), DefinitionSlug: sourceKindDashboard,
	})
	if err != nil {
		return fmt.Errorf("check suspended dashboard trigger: %w", err)
	}
	if suspended && !allowReplacement {
		return errors.New("dashboard trigger was suspended; explicitly create a replacement trigger")
	}
	item, err := triggerrepo.New(tx).CreateDashboardTriggerInstance(ctx, triggerrepo.CreateDashboardTriggerInstanceParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		DefinitionSlug: sourceKindDashboard,
		Name:           name,
		EnvironmentID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     bgtriggers.TargetKindAssistant,
		TargetRef:      assistantID.String(),
		TargetDisplay:  name,
		ConfigJson:     []byte("{}"),
		Status:         StatusActive,
	})
	// ON CONFLICT DO NOTHING returns no rows when an active trigger already
	// exists for this project and target — the idempotent success path.
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create dashboard trigger instance: %w", err)
	}
	if err := s.identities.BindRootTrigger(ctx, tx, projectID, item.ID); err != nil {
		return fmt.Errorf("bind dashboard trigger workload identity: %w", err)
	}
	return nil
}

// createManagedAssistant inserts the assistant and records the managed mapping in
// a single transaction. It attaches no toolsets: a new managed assistant starts
// with only the built-in and platform tools, and an admin adds project MCP
// servers deliberately afterwards.
func (s *ServiceCore) createManagedAssistant(
	ctx context.Context,
	organizationID string,
	projectID uuid.UUID,
	name string,
	createdByUserID string,
	provisionIdentity bool,
) (assistantRecord, error) {
	var createdBy pgtype.Text
	if createdByUserID != "" {
		createdBy = conv.ToPGText(createdByUserID)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return assistantRecord{}, fmt.Errorf("begin managed assistant tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
		return assistantRecord{}, err
	}

	queries := assistantrepo.New(tx)
	created, err := queries.CreateAssistant(ctx, assistantrepo.CreateAssistantParams{
		ProjectID:       projectID,
		OrganizationID:  organizationID,
		CreatedByUserID: createdBy,
		Name:            name,
		Model:           managedAssistantModel,
		ReasoningEffort: "medium",
		Instructions:    managedAssistantInstructions,
		WarmTtlSeconds:  managedAssistantWarmTTLSeconds,
		MaxConcurrency:  managedAssistantMaxConcurrency,
		Status:          StatusActive,
	})
	if err != nil {
		return assistantRecord{}, fmt.Errorf("insert managed assistant: %w", err)
	}
	record := assistantRecordFromCreateRow(created)

	if err := queries.CreateProjectManagedAssistant(ctx, assistantrepo.CreateProjectManagedAssistantParams{
		ProjectID:   projectID,
		AssistantID: record.ID,
	}); err != nil {
		return assistantRecord{}, fmt.Errorf("insert managed assistant mapping: %w", err)
	}

	if provisionIdentity {
		if err := s.identities.Provision(ctx, tx, assistantidentity.ProvisionParams{OrganizationID: organizationID, ProjectID: projectID, AssistantID: record.ID, ActorUserID: createdByUserID, Staff: nil}); err != nil {
			return assistantRecord{}, fmt.Errorf("provision managed assistant identity: %w", err)
		}
		if err := s.ensureManagedOrganizationRead(ctx, tx, organizationID, projectID, record.ID, urn.NewPrincipal(urn.PrincipalTypeUser, createdByUserID)); err != nil {
			return assistantRecord{}, err
		}
	}
	if err := s.ensureDashboardTrigger(ctx, tx, organizationID, projectID, record.ID, name, true); err != nil {
		return assistantRecord{}, err
	}

	if err := s.auditAssistantReasoning(ctx, tx, record, nil); err != nil {
		return assistantRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return assistantRecord{}, fmt.Errorf("commit managed assistant tx: %w", err)
	}

	if err := s.hydrateAssistantIdentityState(ctx, projectID, &record); err != nil {
		return assistantRecord{}, err
	}
	return record, nil
}

func assistantRecordFromManagedRow(row assistantrepo.GetManagedAssistantByProjectRow) assistantRecord {
	return assistantRecord{
		IdentityState:   "",
		AgentID:         nil,
		ID:              row.ID,
		ProjectID:       row.ProjectID,
		OrganizationID:  row.OrganizationID,
		CreatedByUserID: conv.FromPGTextOrEmpty[string](row.CreatedByUserID),
		Name:            row.Name,
		Model:           row.Model,
		ReasoningEffort: reasoningEffortFromPGText(row.ReasoningEffort),
		Instructions:    row.Instructions,
		MCPServers:      nil,
		Skills:          nil,
		WarmTTLSeconds:  conv.SafeInt(row.WarmTtlSeconds),
		MaxConcurrency:  conv.SafeInt(row.MaxConcurrency),
		RuntimeVersion:  row.RuntimeVersion,
		Status:          row.Status,
		CreatedAt:       row.CreatedAt.Time,
		UpdatedAt:       row.UpdatedAt.Time,
		DeletedAt:       row.DeletedAt,
	}
}

// dashboardIngestPayload is the wire shape the dashboard trigger definition
// decodes in BuildDirectEvent.
type dashboardIngestPayload struct {
	Text           string                      `json:"text"`
	UserID         string                      `json:"user_id"`
	CorrelationID  string                      `json:"correlation_id"`
	IdempotencyKey string                      `json:"idempotency_key"`
	SkillContext   []dashboardTurnSkillContext `json:"skill_context,omitempty"`
	Attachments    []dashboardTurnAttachment   `json:"attachments,omitempty"`
}

// DashboardAttachmentInput names one uploaded file the caller wants attached
// to a dashboard turn. Name is the client's display name; it falls back to the
// stored asset name when empty.
type DashboardAttachmentInput struct {
	AssetID uuid.UUID
	Name    string
}

// dashboardTurnAttachment is the metadata a dashboard turn carries for one
// uploaded file. Only the asset id is authoritative — the bytes and the
// storage URL are re-resolved from the project's assets when the turn runs, so
// a stale or tampered payload cannot point the runtime at another blob.
type dashboardTurnAttachment struct {
	AssetID uuid.UUID `json:"asset_id"`
	// ProjectID scopes the asset: serving the bytes back to a reopened thread
	// needs both ids, and DecodeTurn has no project context of its own.
	ProjectID     uuid.UUID `json:"project_id"`
	Name          string    `json:"name"`
	ContentType   string    `json:"content_type"`
	ContentLength int64     `json:"content_length"`
}

type dashboardTurnSkillContext struct {
	SkillID           uuid.UUID `json:"skill_id"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	ResolvedVersionID uuid.UUID `json:"resolved_version_id"`
	Content           string    `json:"content"`
}

// DashboardSendResult is what the sendMessage endpoint returns to the dashboard.
type DashboardSendResult struct {
	ChatID   uuid.UUID
	ThreadID uuid.UUID
	Accepted bool
}

// SendDashboardMessage ingests a message from a dashboard user as a turn on the
// given assistant, routing through the dashboard trigger so it shares the
// status/filter/delivery path with every other ingress source. Returns
// pgx.ErrNoRows when the assistant does not exist in the project.
//
// userID is the calling user (attribution). chatID identifies the conversation:
// pass uuid.Nil to start a new one (a fresh chat id is minted server-side and
// returned), or an existing chat id to continue it. idempotencyKey may be empty
// — a fresh one is minted so the ingest still succeeds, but callers that want
// retry-safe dedupe should pass a stable key.
func (s *ServiceCore) SendDashboardMessage(ctx context.Context, projectID, assistantID uuid.UUID, userID string, chatID uuid.UUID, text, idempotencyKey string, skillIDs []uuid.UUID, attachments []DashboardAttachmentInput) (DashboardSendResult, error) {
	assistant, err := s.GetAssistant(ctx, projectID, assistantID)
	if err != nil {
		return DashboardSendResult{}, err
	}

	if idempotencyKey == "" {
		idempotencyKey = uuid.NewString()
	}
	// Request identity survives replacement of the dashboard trigger root.
	queries := assistantrepo.New(s.db)
	request := assistantrepo.FindDashboardMessageRequestParams{
		ProjectID: projectID, AssistantID: assistantID, IdempotencyKey: idempotencyKey, UserID: userID,
	}
	previous, err := queries.FindDashboardMessageRequest(ctx, request)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return DashboardSendResult{}, fmt.Errorf("find dashboard request: %w", err)
	}
	previouslyAdmitted := err == nil
	if previouslyAdmitted {
		chatID = previous.ChatID
		if !previous.ActiveRoot {
			return DashboardSendResult{ChatID: previous.ChatID, ThreadID: previous.ThreadID, Accepted: true}, nil
		}
	}

	skillContext := make([]dashboardTurnSkillContext, 0, len(skillIDs))
	if len(skillIDs) > 0 {
		rows, err := assistantrepo.New(s.db).ResolveAssistantTurnSkills(ctx, assistantrepo.ResolveAssistantTurnSkillsParams{
			ProjectID: projectID,
			SkillIds:  skillIDs,
		})
		if err != nil {
			return DashboardSendResult{}, fmt.Errorf("resolve dashboard turn skills: %w", err)
		}
		if len(rows) != len(skillIDs) {
			return DashboardSendResult{}, ErrAssistantTurnSkillUnavailable
		}
		totalContentBytes := 0
		for _, row := range rows {
			totalContentBytes += len(row.Content)
			skillContext = append(skillContext, dashboardTurnSkillContext{
				SkillID:           row.SkillID,
				Name:              row.Name,
				ResolvedVersionID: row.ResolvedVersionID,
				Description:       conv.FromPGTextOrEmpty[string](row.Description),
				Content:           row.Content,
			})
		}
		if totalContentBytes > maxAssistantTurnSkillContextBytes {
			return DashboardSendResult{}, ErrAssistantTurnSkillContextTooLarge
		}
	}

	turnAttachments, err := s.resolveDashboardTurnAttachments(ctx, projectID, attachments)
	if err != nil {
		return DashboardSendResult{}, err
	}

	if chatID == uuid.Nil {
		chatID = uuid.New()
	}
	correlationID := chatID.String()

	// Active-root retries re-signal their original admission without creating
	// replacement authority. New requests may establish a fresh dashboard root.
	instanceID := previous.TriggerInstanceID.UUID
	if !previouslyAdmitted {
		// A new authorized user message is intentional execution after restoration.
		// Dashboard ingress has no schedule to resume: create a fresh bound root,
		// leaving suspended roots and their queued work retired. Background credential
		// repair uses resolveDashboardTriggerInstance and cannot grant this authority.
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
				return err
			}
			return s.ensureDashboardTrigger(ctx, tx, assistant.OrganizationID, projectID, assistant.ID, assistant.Name, true)
		}); err != nil {
			return DashboardSendResult{}, fmt.Errorf("provision dashboard message ingress: %w", err)
		}

		instanceID, err = s.resolveDashboardTriggerInstance(ctx, assistant.OrganizationID, projectID, assistant.ID, assistant.Name)
		if err != nil {
			return DashboardSendResult{}, err
		}
	}

	if s.dashboardIngestor == nil {
		return DashboardSendResult{}, fmt.Errorf("dashboard ingestor is not configured")
	}

	payload, err := json.Marshal(dashboardIngestPayload{
		Text:           text,
		UserID:         userID,
		CorrelationID:  correlationID,
		IdempotencyKey: idempotencyKey,
		SkillContext:   skillContext,
		Attachments:    turnAttachments,
	})
	if err != nil {
		return DashboardSendResult{}, fmt.Errorf("marshal dashboard message: %w", err)
	}

	task, err := s.dashboardIngestor.IngestDirect(ctx, instanceID, payload, time.Now().UTC())
	if err != nil {
		return DashboardSendResult{}, fmt.Errorf("ingest dashboard message: %w", err)
	}

	result := DashboardSendResult{
		ChatID:   chatID,
		ThreadID: uuid.Nil,
		Accepted: task != nil,
	}
	if task == nil {
		if previouslyAdmitted {
			return DashboardSendResult{ChatID: previous.ChatID, ThreadID: previous.ThreadID, Accepted: true}, nil
		}
		return result, nil
	}

	// Concurrent first sends can propose different chats. Admission deduplicates
	// under its own transaction; respond with the event that actually committed.
	stored, err := queries.FindDashboardMessageRequest(ctx, request)
	if errors.Is(err, pgx.ErrNoRows) {
		result.Accepted = false
		return result, nil
	}
	if err != nil {
		return DashboardSendResult{}, fmt.Errorf("resolve admitted dashboard request: %w", err)
	}
	chatID = stored.ChatID
	result.ChatID = stored.ChatID
	result.ThreadID = stored.ThreadID
	observationCtx, cancelObservations := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelObservations()
	for _, skill := range skillContext {
		if _, err := queries.RecordAssistantSkillObservation(observationCtx, assistantrepo.RecordAssistantSkillObservationParams{
			AssistantID:    assistant.ID,
			SessionID:      chatID.String(),
			SkillVersionID: skill.ResolvedVersionID,
			ProjectID:      projectID,
			SkillID:        skill.SkillID,
		}); err != nil {
			s.logger.ErrorContext(observationCtx, "record selected assistant skill observation",
				attr.SlogError(err),
				attr.SlogProjectID(projectID.String()),
				attr.SlogAssistantID(assistant.ID.String()),
				attr.SlogChatID(chatID.String()),
				attr.SlogName(skill.Name),
			)
		}
	}

	return result, nil
}

// resolveDashboardTriggerInstance returns the managed assistant's dashboard
// trigger instance, provisioning one first to heal assistants that predate
// dashboard ingress.
func (s *ServiceCore) resolveDashboardTriggerInstance(ctx context.Context, organizationID string, projectID, assistantID uuid.UUID, name string) (uuid.UUID, error) {
	queries := triggerrepo.New(s.db)
	instances, err := queries.ListActiveTriggerInstancesByTarget(ctx, dashboardTriggerTarget(projectID, assistantID))
	if err != nil {
		return uuid.Nil, fmt.Errorf("list dashboard trigger instances: %w", err)
	}
	if len(instances) == 0 {
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
				return err
			}
			return s.ensureDashboardTrigger(ctx, tx, organizationID, projectID, assistantID, name, false)
		}); err != nil {
			return uuid.Nil, fmt.Errorf("heal dashboard trigger: %w", err)
		}
		instances, err = queries.ListActiveTriggerInstancesByTarget(ctx, dashboardTriggerTarget(projectID, assistantID))
		if err != nil {
			return uuid.Nil, fmt.Errorf("list dashboard trigger instances: %w", err)
		}
	}
	if len(instances) == 0 {
		return uuid.Nil, fmt.Errorf("dashboard trigger instance not provisioned for assistant %s", assistantID)
	}
	return instances[0].ID, nil
}
