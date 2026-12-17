package assistants

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/assistants"
	srv "github.com/speakeasy-api/gram/server/gen/http/assistants/server"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type Service struct {
	tracer                    trace.Tracer
	logger                    *slog.Logger
	auth                      *auth.Auth
	authz                     *authz.Engine
	core                      *ServiceCore
	signaler                  WorkflowSignaler
	bootstrapLimiter          *ratelimit.Limiter
	bootstrapAggregateLimiter *ratelimit.Limiter
	intentCompleter           IntentCompleter
	intentLimiter             *ratelimit.Limiter
}

var (
	_ gen.Service           = (*Service)(nil)
	_ gen.Auther            = (*Service)(nil)
	_ bgtriggers.Dispatcher = (*Service)(nil)
)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	core *ServiceCore,
	signaler WorkflowSignaler,
	bootstrapStore ratelimit.Store,
) *Service {
	logger = logger.With(attr.SlogComponent("assistants"))
	return &Service{
		tracer:   tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/assistants"),
		logger:   logger,
		auth:     auth.New(logger, db, sessions, authzEngine),
		authz:    authzEngine,
		core:     core,
		signaler: signaler,
		bootstrapAggregateLimiter: ratelimit.New(bootstrapStore, "assistant-bootstrap-aggregate",
			ratelimit.PerMinute(bootstrapAggregateRatePerMin).WithBurst(bootstrapAggregateBurst),
			ratelimit.WithMetrics(meterProvider)),
		bootstrapLimiter: ratelimit.New(bootstrapStore, "assistant-bootstrap",
			ratelimit.PerMinute(bootstrapRatePerMin).WithBurst(bootstrapRateBurst),
			ratelimit.WithMetrics(meterProvider)),
		intentCompleter: nil,
		intentLimiter:   nil,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
	o11y.AttachHandler(mux, "POST", "/rpc/assistants.getThreadBootstrap", oops.ErrHandle(service.logger, service.handleGetThreadBootstrap).ServeHTTP)
	o11y.AttachHandler(mux, "POST", "/rpc/assistants.recordCompactedGeneration", oops.ErrHandle(service.logger, service.handleRecordCompactedGeneration).ServeHTTP)
	o11y.AttachHandler(mux, "POST", "/rpc/assistantMcpAuth.create", oops.ErrHandle(service.logger, service.handleCreateMCPAuthFlow).ServeHTTP)
	o11y.AttachHandler(mux, "GET", "/rpc/assistantMcpAuth/{id}/oauth/callback", oops.BrowserErrHandle(service.logger, service.handleMCPAuthCallback).ServeHTTP)
	// Public, unauthenticated outbound-CIMD document. Distinct from the
	// remote-session path at /.well-known/oauth-client/{id}: assistants are
	// addressed by assistant id, and the document identifies the assistant.
	AttachClientMetadataDocuments(mux, service.logger, service.core.db, service.core.mcpAuthOrigin(), service.core.siteURL)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) ListAssistants(ctx context.Context, _ *gen.ListAssistantsPayload) (*gen.ListAssistantsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	items, err := s.core.ListAssistants(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list assistants").LogError(ctx, s.logger)
	}

	checks := make([]authz.Check, len(items))
	for i, item := range items {
		checks[i] = authz.Assistant(authz.AssistantIDOf(item.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}

	result := &gen.ListAssistantsResult{Assistants: make([]*types.Assistant, 0, len(items))}
	for i, item := range items {
		if !decisions.Each[i].Allowed {
			continue
		}
		view, err := toHTTPAssistant(item)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
		}
		result.Assistants = append(result.Assistants, view)
	}
	return result, nil
}

func (s *Service) GetAssistant(ctx context.Context, payload *gen.GetAssistantPayload) (*types.Assistant, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	assistantID, err := parseAssistantID(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	record, err := s.core.GetAssistant(ctx, *authCtx.ProjectID, assistantID)
	if err != nil {
		return nil, mapAssistantStoreError(ctx, s.logger, err, "get assistant")
	}
	view, err := toHTTPAssistant(record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
	}
	return view, nil
}

func (s *Service) CreateAssistant(ctx context.Context, payload *gen.CreateAssistantPayload) (*types.Assistant, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Assistants(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := s.requireRuntimeAvailable(ctx); err != nil {
		return nil, err
	}
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "create assistant requires a user identity").LogError(ctx, s.logger)
	}
	canEnableMCP, err := s.requireAttachmentAccess(ctx, *authCtx.ProjectID, payload.Toolsets, payload.McpServers)
	if err != nil {
		return nil, err
	}
	canBindEnvironment, err := s.core.readableEnvironments(ctx, *authCtx.ProjectID, payload.Toolsets, payload.McpServers)
	if err != nil {
		return nil, mapAssistantStoreError(ctx, s.logger, err, "authorize assistant environments")
	}
	record, err := s.core.CreateAssistant(
		ctx,
		authCtx.ActiveOrganizationID,
		*authCtx.ProjectID,
		authCtx.UserID,
		payload.Name,
		payload.Model,
		payload.Instructions,
		payload.Toolsets,
		payload.McpServers,
		normalizeWarmTTLSeconds(payload.WarmTTLSeconds),
		normalizeMaxConcurrency(payload.MaxConcurrency),
		conv.PtrValOrEmpty(payload.Status, StatusActive),
		true,
		canEnableMCP,
		canBindEnvironment,
		normalizeReasoningEffort(payload.ReasoningEffort),
	)
	if err != nil {
		return nil, mapAssistantStoreError(ctx, s.logger, err, "create assistant")
	}
	s.startRuntimeWarmup(ctx, record)
	view, err := toHTTPAssistant(record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
	}
	return view, nil
}

func (s *Service) UpdateAssistant(ctx context.Context, payload *gen.UpdateAssistantPayload) (*types.Assistant, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	assistantID, err := parseAssistantID(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	// Switching runtime versions stops and retires the current runtime, which
	// needs a backend. Other updates, including one that keeps the expected
	// version, only change stored configuration.
	if payload.RuntimeVersion != nil && payload.ExpectedRuntimeVersion != nil && *payload.RuntimeVersion != *payload.ExpectedRuntimeVersion {
		if err := s.requireRuntimeAvailable(ctx); err != nil {
			return nil, err
		}
	}

	canEnableMCP, err := s.requireAttachmentAccess(ctx, *authCtx.ProjectID, payload.Toolsets, payload.McpServers)
	if err != nil {
		return nil, err
	}
	canBindEnvironment, err := s.core.readableEnvironments(ctx, *authCtx.ProjectID, payload.Toolsets, payload.McpServers)
	if err != nil {
		return nil, mapAssistantStoreError(ctx, s.logger, err, "authorize assistant environments")
	}
	record, err := s.core.UpdateAssistant(
		ctx,
		*authCtx.ProjectID,
		assistantID,
		payload.Name,
		payload.Model,
		payload.Instructions,
		payload.Toolsets,
		payload.McpServers,
		payload.WarmTTLSeconds,
		payload.MaxConcurrency,
		payload.Status,
		canEnableMCP,
		canBindEnvironment,
		runtimeSelectionChange{Version: payload.RuntimeVersion, ExpectedVersion: payload.ExpectedRuntimeVersion, ReasoningEffort: payload.ReasoningEffort},
	)
	if err != nil {
		return nil, mapAssistantStoreError(ctx, s.logger, err, "update assistant")
	}
	view, err := toHTTPAssistant(record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
	}
	return view, nil
}

func (s *Service) DeleteAssistant(ctx context.Context, payload *gen.DeleteAssistantPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	assistantID, err := parseAssistantID(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}
	if authCtx.UserID == "" {
		return oops.E(oops.CodeUnauthorized, nil, "deleting an assistant requires a user identity")
	}
	if err := s.core.DeleteAssistant(ctx, *authCtx.ProjectID, assistantID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), authCtx.Email); err != nil {
		return mapAssistantStoreError(ctx, s.logger, err, "delete assistant")
	}
	return nil
}

func (s *Service) SendMessage(ctx context.Context, payload *gen.SendMessagePayload) (*gen.SendMessageResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}
	assistantID, err := parseAssistantID(payload.AssistantID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}
	if err := s.requireRuntimeAvailable(ctx); err != nil {
		return nil, err
	}
	if len(payload.SkillIds) > 0 {
		if err := s.authz.Require(ctx, authz.Skills(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
			return nil, err
		}
	}
	// Messages are sent as the calling user, so a user identity is required.
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "sending a message requires a user identity").LogError(ctx, s.logger)
	}

	// chat_id names the conversation to continue; omit it to start a new one (the
	// server mints and returns a fresh id).
	var chatID uuid.UUID
	if payload.ChatID != nil && *payload.ChatID != "" {
		chatID, err = uuid.Parse(*payload.ChatID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid chat id").LogError(ctx, s.logger)
		}
	}

	// Continuing a conversation requires the caller to own it: chat ids aren't
	// user-namespaced, so without this gate one user could pin their next turn
	// onto another user's chat. uuid.Nil mints a fresh chat, so skip the check.
	// A miss is surfaced as not-found to avoid disclosing chat existence.
	if chatID != uuid.Nil {
		if err := s.core.CheckDashboardChatOwnership(ctx, *authCtx.ProjectID, chatID, authCtx.UserID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "chat not found").LogError(ctx, s.logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "resolve chat access").LogError(ctx, s.logger)
		}
	}

	idempotencyKey := ""
	if payload.IdempotencyKey != nil {
		idempotencyKey = *payload.IdempotencyKey
	}

	skillIDs := make([]uuid.UUID, 0, len(payload.SkillIds))
	seenSkillIDs := make(map[uuid.UUID]struct{}, len(payload.SkillIds))
	for _, rawSkillID := range payload.SkillIds {
		skillID, err := uuid.Parse(rawSkillID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid skill id").LogError(ctx, s.logger)
		}
		if _, exists := seenSkillIDs[skillID]; exists {
			continue
		}
		seenSkillIDs[skillID] = struct{}{}
		skillIDs = append(skillIDs, skillID)
	}

	attachments := make([]DashboardAttachmentInput, 0, len(payload.Attachments))
	for _, attachment := range payload.Attachments {
		// A JSON `null` inside the array survives decoding as a nil element.
		if attachment == nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "attachment entries cannot be null")
		}
		assetID, err := uuid.Parse(attachment.AssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid attachment asset id").LogError(ctx, s.logger)
		}
		name := ""
		if attachment.Name != nil {
			name = *attachment.Name
		}
		attachments = append(attachments, DashboardAttachmentInput{AssetID: assetID, Name: name})
	}

	// A turn must say something: empty text is only allowed when files carry it.
	if payload.Message == "" && len(attachments) == 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "message text is required when no attachments are sent")
	}

	result, err := s.core.SendDashboardMessage(ctx, *authCtx.ProjectID, assistantID, authCtx.UserID, chatID, payload.Message, idempotencyKey, skillIDs, attachments)
	if err != nil {
		if errors.Is(err, ErrAssistantTurnSkillContextTooLarge) {
			return nil, oops.E(oops.CodeBadRequest, err, "selected skill context is too large").LogError(ctx, s.logger)
		}
		if errors.Is(err, ErrAssistantTurnAttachmentUnavailable) {
			return nil, oops.E(oops.CodeBadRequest, err, "one or more attachments are unavailable").LogError(ctx, s.logger)
		}
		if errors.Is(err, ErrAssistantTurnSkillUnavailable) {
			return nil, oops.E(oops.CodeBadRequest, err, "one or more selected skills are unavailable").LogError(ctx, s.logger)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "assistant not found").LogError(ctx, s.logger)
		}
		return nil, mapAssistantStoreError(ctx, s.logger, err, "send assistant message")
	}

	var threadID *string
	if result.ThreadID != uuid.Nil {
		threadID = new(result.ThreadID.String())
	}
	return &gen.SendMessageResult{
		ChatID:   result.ChatID.String(),
		ThreadID: threadID,
		Accepted: result.Accepted,
	}, nil
}

func (s *Service) InterruptTurn(ctx context.Context, payload *gen.InterruptTurnPayload) (*gen.InterruptTurnResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}
	assistantID, err := parseAssistantID(payload.AssistantID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogError(ctx, s.logger)
	}
	// Gated exactly like sendMessage: stopping a reply you started is part of
	// talking to an assistant, so a caller who can send must be able to stop.
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}
	if err := s.requireRuntimeAvailable(ctx); err != nil {
		return nil, err
	}
	// Chat ownership is per user, so a stop needs the same user identity the
	// send carried.
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "stopping a turn requires a user identity").LogError(ctx, s.logger)
	}
	chatID, err := uuid.Parse(payload.ChatID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid chat id").LogError(ctx, s.logger)
	}

	result, err := s.core.InterruptDashboardTurn(ctx, *authCtx.ProjectID, assistantID, authCtx.UserID, chatID)
	if err != nil {
		// Chat ids are not user-namespaced, so a chat the caller does not own
		// reads as not-found rather than forbidden — same disclosure rule
		// sendMessage follows.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "chat not found").LogError(ctx, s.logger)
		}
		return nil, mapAssistantStoreError(ctx, s.logger, err, "interrupt assistant turn")
	}

	return &gen.InterruptTurnResult{
		Stopped:         result.StoppedSomething(),
		Interrupted:     result.Interrupted,
		CancelledQueued: conv.SafeInt(result.CancelledQueued),
	}, nil
}

func (s *Service) GetManagedAssistant(ctx context.Context, _ *gen.GetManagedAssistantPayload) (*types.Assistant, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	record, err := s.core.GetManagedAssistant(ctx, *authCtx.ProjectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "project assistant not provisioned")
		}
		return nil, mapAssistantStoreError(ctx, s.logger, err, "get project assistant")
	}
	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(record.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}
	view, err := toHTTPAssistant(record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
	}
	return view, nil
}

func (s *Service) EnsureManagedAssistant(ctx context.Context, _ *gen.EnsureManagedAssistantPayload) (*types.Assistant, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Assistants(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := s.requireRuntimeAvailable(ctx); err != nil {
		return nil, err
	}
	// Provisioning records the creating user, so a user identity is required.
	if authCtx.UserID == "" {
		return nil, oops.E(oops.CodeUnauthorized, nil, "the project assistant requires a user identity").LogError(ctx, s.logger)
	}

	record, err := s.core.EnableManagedAssistant(ctx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, true)
	if err != nil {
		if errors.Is(err, ErrManagedAssistantNameTaken) {
			return nil, oops.E(oops.CodeConflict, err, "an assistant with the project assistant's name already exists — rename it to enable the built-in assistant").LogError(ctx, s.logger)
		}
		return nil, mapAssistantStoreError(ctx, s.logger, err, "ensure project assistant")
	}
	s.startRuntimeWarmup(ctx, record)
	view, err := toHTTPAssistant(record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build assistant view").LogError(ctx, s.logger)
	}
	return view, nil
}

// requireAttachmentAccess requires mcp:connect on every toolset and MCP server
// a write attaches, so an assistant grant cannot widen the MCP servers an
// assistant reaches beyond what the caller could connect to. It returns which
// of them the caller may turn MCP on for (mcp:write); the write decides under
// its row locks whether that is needed.
func (s *Service) requireAttachmentAccess(ctx context.Context, projectID uuid.UUID, toolsets []*types.AssistantToolsetRef, mcpServers []*types.AssistantMCPServerRef) (func(uuid.UUID) bool, error) {
	ids, err := s.core.AttachmentTargetIDs(ctx, projectID, toolsets, mcpServers)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve assistant attachments").LogError(ctx, s.logger)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	connectChecks := make([]authz.Check, len(ids))
	writeChecks := make([]authz.Check, len(ids))
	for i, id := range ids {
		connectChecks[i] = authz.MCPServer(authz.MCPServerIDOf(id), authz.ProjectIDOf(projectID)).Connect()
		writeChecks[i] = authz.MCPServer(authz.MCPServerIDOf(id), authz.ProjectIDOf(projectID)).Write()
	}
	if err := s.authz.Require(ctx, connectChecks...); err != nil {
		return nil, err
	}
	decisions, err := s.authz.Decide(ctx, writeChecks...)
	if err != nil {
		return nil, err
	}
	return allowedResources(writeChecks, decisions), nil
}

// requireRuntimeAvailable rejects requests that need an assistant runtime
// when the deployment runs with the disabled runtime provider. It returns
// 501 rather than 503: the condition is deliberate configuration, and
// generated SDK clients retry 503 responses.
func (s *Service) requireRuntimeAvailable(ctx context.Context) error {
	if s.core.RuntimeAvailable() {
		return nil
	}
	return oops.E(oops.CodeNotImplemented, ErrRuntimeDisabled, "%s", ErrRuntimeDisabled.Error()).LogWarn(ctx, s.logger)
}

// TargetAvailable reports whether assistant triggers can run on this
// deployment, so the trigger app refuses new or updated assistant triggers
// when the runtime provider is disabled.
func (s *Service) TargetAvailable() bool {
	return s.core.RuntimeAvailable()
}

func (s *Service) Kind() string {
	return bgtriggers.TargetKindAssistant
}

func (s *Service) Dispatch(ctx context.Context, task bgtriggers.Task) error {
	result, err := s.core.EnqueueTriggerTask(ctx, task)
	if err != nil {
		return fmt.Errorf("enqueue assistant trigger task: %w", err)
	}
	if result.Dropped {
		return bgtriggers.ErrDispatchDropped
	}
	if !result.ShouldSignal || result.AssistantID == uuid.Nil {
		return nil
	}
	if err := s.signaler.SignalCoordinator(ctx, result.AssistantID); err != nil {
		return fmt.Errorf("signal assistant coordinator: %w", err)
	}
	return nil
}

// startRuntimeWarmup eagerly boots the assistant's runtime so the first turn
// doesn't pay the runtime cold-start cost. It rides the standard turn machinery:
// an event-less warmup thread reserves the runtime row, and its thread
// workflow runs Ensure, coordinator kicks and the warm window exactly as a
// turn would. Best-effort: a failure here never fails the request — the
// first turn boots lazily instead.
func (s *Service) startRuntimeWarmup(ctx context.Context, record assistantRecord) {
	if record.Status != StatusActive {
		return
	}
	result, err := s.core.EnsureWarmupThread(ctx, record.ID)
	if err != nil {
		s.logger.WarnContext(ctx, "ensure assistant warmup thread failed",
			attr.SlogAssistantID(record.ID.String()),
			attr.SlogError(err),
		)
		return
	}
	if !result.ShouldSignal {
		return
	}
	if err := s.signaler.SignalThread(ctx, result.ThreadID, result.ProjectID); err != nil {
		s.logger.WarnContext(ctx, "signal assistant warmup thread failed",
			attr.SlogAssistantID(record.ID.String()),
			attr.SlogError(err),
		)
		// Nothing drives a reserved row whose signal was lost, and admit
		// holds real turns back while it sits in `starting` — release it so
		// the first turn boots lazily instead of waiting out the reaper.
		s.core.ReleaseWarmupRuntime(ctx, record.ProjectID, record.ID, result.ThreadID)
	}
}

func mapAssistantStoreError(ctx context.Context, logger *slog.Logger, err error, message string) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pgerrcode.UniqueViolation {
		switch pgErr.ConstraintName {
		case "agents_organization_name_key":
			return oops.E(oops.CodeConflict, err, "an agent already uses this name").LogWarn(ctx, logger)
		case "assistant_agent_bindings_live_agent_key":
			return oops.E(oops.CodeConflict, err, "this agent already backs another assistant").LogWarn(ctx, logger)
		}
	}
	switch {
	case errors.Is(err, ErrRuntimeDisabled):
		return oops.E(oops.CodeNotImplemented, err, "%s", ErrRuntimeDisabled.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errRuntimeSwitchBusy):
		return oops.E(oops.CodeConflict, err, "%s", errRuntimeSwitchBusy.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errRuntimeSwitchConflict):
		return oops.E(oops.CodeConflict, err, "%s", errRuntimeSwitchConflict.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errRuntimeSwitchUnavailable):
		return oops.E(oops.CodeConflict, err, "%s", errRuntimeSwitchUnavailable.Error()).LogWarn(ctx, logger)
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, assistantidentity.ErrNotFound):
		return oops.E(oops.CodeNotFound, err, "%s", message).LogError(ctx, logger)
	case errors.Is(err, assistantidentity.ErrInvalidIdentity):
		return oops.E(oops.CodeConflict, err, "%s", message).LogWarn(ctx, logger)
	case errors.Is(err, assistantidentity.ErrActorIneligible):
		return oops.E(oops.CodeUnauthorized, err, "%s", message).LogWarn(ctx, logger)
	case errors.Is(err, errMCPEnableForbidden):
		return oops.E(oops.CodeForbidden, err, "%s", errMCPEnableForbidden.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errEnvironmentBindingForbidden):
		return oops.E(oops.CodeForbidden, err, "%s", errEnvironmentBindingForbidden.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errMCPEnableUnavailable):
		return oops.E(oops.CodeInvalid, err, "%s", errMCPEnableUnavailable.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errMCPEnablePublicSecrets):
		return oops.E(oops.CodeConflict, err, "%s", errMCPEnablePublicSecrets.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errToolsetNoMCPServer):
		return oops.E(oops.CodeBadRequest, err, "%s", hostedmcp.NoServerMessage).LogWarn(ctx, logger)
	case errors.Is(err, errAssistantValidation):
		return oops.E(oops.CodeBadRequest, err, "%s", message).LogError(ctx, logger)
	default:
		return oops.E(oops.CodeUnexpected, err, "%s", message).LogError(ctx, logger)
	}
}

// parseAssistantID parses an assistant id from a request. The nil uuid names
// no assistant, so it is refused here as a bad id rather than reaching an
// authorization check that cannot name a resource.
func parseAssistantID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("parse assistant id: %w", err)
	}
	if id == uuid.Nil {
		return uuid.Nil, errors.New("assistant id is the nil uuid")
	}
	return id, nil
}
