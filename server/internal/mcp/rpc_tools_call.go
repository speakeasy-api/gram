package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contenttypes"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/gateway"
	"github.com/speakeasy-api/gram/server/internal/killswitches/mcptoolexecution"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/jwtclaims"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"github.com/speakeasy-api/gram/server/internal/otelpub"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/platformtools/threadcontext"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
)

type toolsCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`

	// Meta is the per-request metadata, decoded in the same pass as the rest
	// of the params so tools/call never re-scans its (potentially large)
	// arguments. Unsanitized until passed through Sanitize.
	Meta *mcprequests.WireMeta `json:"_meta,omitempty"`
}

func recordToolsCallIdentityCoverage(ctx context.Context, checkpoint *mcptoolexecution.IdentityCoverageCheckpoint, organizationID string, payload *mcpInputs) {
	if payload == nil || payload.identityCoverageRecorded {
		return
	}

	serverSource := mcptoolexecution.ServerSource{
		FrontingServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	}
	if payload.mcpServerID != nil {
		serverSource.FrontingServerID = uuid.NullUUID{UUID: *payload.mcpServerID, Valid: true}
	}
	checkpoint.Record(ctx, organizationID, mcpmetrics.KillswitchSurfaceHosted, serverSource)
	payload.identityCoverageRecorded = true
}

const (
	listToolsToolName     = "list_tools"
	describeToolsToolName = "describe_tools"
	executeToolToolName   = "execute_tool"
)

func handleToolsCall(
	ctx context.Context,
	logger *slog.Logger,
	metrics *mcpmetrics.Metrics,
	identityCoverage *mcptoolexecution.IdentityCoverageCheckpoint,
	authzEngine *authz.Engine,
	db *pgxpool.Pool,
	env toolconfig.EnvironmentLoader,
	payload *mcpInputs,
	req *rawRequest,
	toolProxy *gateway.ToolProxy,
	billingTracker billing.Tracker,
	billingRepository billing.Repository,
	toolsetCache *cache.TypedCacheObject[mv.ToolsetBaseContents],
	telemLogger *tm.Logger,
	toolCallLogger *otelpub.Logger,
	vectorToolStore *rag.ToolsetVectorStore,
	mcpMetadataRepo *mcpmetadata_repo.Queries,
	auditLogger *audit.Logger,
	platformExtras []platformtools.ExternalTool,
	clientInfoStore sessionClientInfoStore,
	scan *mcpriskscan.Evaluator,
	local hostedLocalTools,
) (json.RawMessage, error) {
	var params toolsCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "failed to parse tool call request").LogError(ctx, logger)
	}
	reqMeta := params.Meta.Sanitize()

	if params.Name == "" {
		return nil, oops.E(oops.CodeInvalid, nil, "tool name is required").LogError(ctx, logger)
	}

	projectID := mv.ProjectID(payload.projectID)

	toolset, err := mv.DescribeToolset(ctx, logger, db, projectID, mv.ToolsetSlug(conv.ToLower(payload.toolset)), toolsetCache, payload.toolVariationsGroupID, platformExtras...)
	if err != nil {
		return nil, err
	}
	// Direct internal callers do not pass through handleRequest's method
	// boundary, so record them once the toolset supplies the organization.
	recordToolsCallIdentityCoverage(ctx, identityCoverage, toolset.OrganizationID, payload)

	toolsetID, err := uuid.Parse(toolset.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "invalid toolset ID").LogError(ctx, logger)
	}
	// Dynamic search/describe return before execution, but still need request
	// attribution. Preserve their availability when optional lookup fails.
	attributionErr := payload.resolveServingAttribution(ctx, logger, db, toolsetID)
	attributedMCPServerID := payload.servingServerID()

	// A local tool's name is taken on the server, so it is matched before any
	// of the server's own tools and before the filters that narrow them.
	if local != nil && attributedMCPServerID != nil {
		if tool, ok := localToolNamed(local(ctx, logger, toolset.OrganizationID, payload), params.Name); ok {
			// A local tool's arguments are the agent's words like any other
			// call's, so request risk policies screen them before it answers.
			decision := scan.Scan(ctx, mcpriskscan.NewRequest(ctx, mcpriskscan.Event{
				Surface:         mcpriskscan.SurfaceHostedMCP,
				Method:          mcpriskscan.MethodToolsCall,
				OrganizationID:  toolset.OrganizationID,
				ProjectID:       payload.projectID.String(),
				ServerID:        attributedMCPServerID.String(),
				MetaServerID:    payload.metaMcpServerID,
				ToolsetID:       toolset.ID,
				ToolName:        params.Name,
				ResourceURI:     "",
				PromptName:      "",
				ChatID:          payload.chatID,
				ToolAnnotations: nil,
			}, mcpriskscan.BorrowPayload(params.Arguments)))
			if decision.HeldForApproval() {
				identity := payload.serverIdentity
				if payload.metaMcpServerID != "" {
					identity = serverInfoMetaServer
				}
				return marshalToolErrorResult(ctx, logger, req.ID, decision.UserMessage, identity)
			}
			if decision.Denied() {
				return nil, oops.E(oops.CodeForbidden, errRiskPolicyDenied, "%s", decision.UserMessage)
			}
			return answerHostedLocalToolCall(ctx, logger, clientInfoStore, payload, req.ID, tool, params.Arguments, reqMeta.ClientInfo)
		}
	}
	// A gateway let this call through only because it named a local tool, so
	// none of the server's own tools may answer it.
	if localToolsOnly(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "%s", remotemcp.ToolNotApprovedMessage).LogInfo(ctx, logger)
	}

	// Apply the ?tags= filter before any tool resolution — dynamic dispatch,
	// proxy matching, and the static name lookup all read this slice, so a
	// filtered-out tool surfaces as method-not-found.
	if len(payload.tags) > 0 {
		before := len(toolset.Tools)
		toolset.Tools = toolfilter.FilterToolsByTags(toolset.Tools, payload.tags)
		recordToolFilterSpan(ctx, len(toolset.Tools), before-len(toolset.Tools))
	}

	// The consent-screen tool selection narrows the same slice before any
	// resolution, so a deselected tool surfaces as method-not-found exactly
	// like a ?tags=-filtered one.
	if payload.toolSelection != nil {
		before := len(toolset.Tools)
		toolset.Tools = toolfilter.FilterToolsBySelection(toolset.Tools, payload.toolSelection)
		recordToolFilterSpan(ctx, len(toolset.Tools), before-len(toolset.Tools))
	}

	// Mirror tools/list: a zero-tool restrictive session exposes no dynamic
	// facade, so its search/describe/execute calls fall through to the name
	// lookup below and surface as method-not-found.
	dynamicFacade := payload.mode != ToolModeStatic
	if payload.toolSelection != nil && len(toolset.Tools) == 0 {
		dynamicFacade = false
	}

	if dynamicFacade {
		switch params.Name {
		case searchToolsToolName:
			found, searchErr := handleSearchToolsCall(ctx, logger, req.ID, params.Arguments, payload.serverIdentity, toolset, vectorToolStore)
			payload.resultSucceeded = searchErr == nil
			return found, searchErr
		case describeToolsToolName:
			described, describeErr := handleDescribeToolsCall(ctx, logger, req.ID, params.Arguments, payload.serverIdentity, toolset)
			payload.resultSucceeded = describeErr == nil
			return described, describeErr
		case executeToolToolName:
			proxyName, proxyArgs, err := processExecuteToolCall(ctx, logger, params.Arguments)
			if err != nil {
				return nil, err
			}

			// TODO: we would want some way in metrics/logging/billing to track this is a dynamic tool call
			params.Name = proxyName
			params.Arguments = proxyArgs
		}
	}

	// Strip the x-gram-toolset-id property the agent echoed back from the
	// tool's input schema (see shadowmcp.InjectToolsetIDConstant in
	// rpc_tools_list.go). It is not part of the underlying tool's real
	// schema, so passing it through would cause the executor to reject the
	// call.
	stripped, err := shadowmcp.StripToolsetIDProperty(params.Arguments)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "failed to parse tool arguments").LogError(ctx, logger)
	}
	params.Arguments = stripped

	var mcpURL string
	if requestContext, _ := contextvalues.GetRequestContext(ctx); requestContext != nil {
		mcpURL = requestContext.Host + requestContext.ReqURL
		// Count attempts even when legacy server attribution fails. Resolve the
		// optional metric identity before recording, without changing authorization.
		defer func() {
			metrics.RecordMCPToolCall(ctx, toolset.OrganizationID, mcpURL, conv.PtrValOr(optionalUUIDString(attributedMCPServerID), ""), params.Name)
		}()
	}

	toolsetHelpers := toolsets.NewToolsets(db, platformExtras...)

	if attributionErr != nil {
		return nil, oops.E(oops.CodeUnexpected, attributionErr, "resolve MCP server for toolset").LogError(ctx, logger)
	}

	// Tool variations can rename two tools onto one name, so the whole slice is
	// scanned: picking the first match would dispatch an arbitrary one of them.
	var tool *types.Tool
	for _, t := range toolset.Tools {
		baseTool, err := conv.ToBaseTool(t)
		if err != nil {
			continue
		}
		if baseTool.Name == params.Name {
			if tool != nil {
				return nil, oops.E(oops.CodeInvalid, nil, "ambiguous tool name: %q matches more than one tool in this toolset", params.Name).LogError(ctx, logger)
			}
			tool = t
		}
	}

	if tool == nil {
		return nil, oops.E(oops.CodeNotFound, errors.New("tool not found"), "tool not found").LogError(ctx, logger)
	}

	parsedURN, err := conv.GetToolURN(*tool)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get tool urn").LogError(ctx, logger)
	}
	toolURN := *parsedURN

	plan, err := toolsetHelpers.GetToolCallPlanByURN(ctx, toolURN, uuid.UUID(projectID))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed get tool call plan").LogError(ctx, logger)
	}

	// A gateway dispatch that fails before the telemetry row below is
	// registered is logged by the gateway, under this resolved tool.
	metaAttempt, _ := ctx.Value(metaToolCallAttemptKey{}).(*metaToolCallAttempt)
	if metaAttempt != nil {
		metaAttempt.descriptor = plan.Descriptor
	}

	// Per-tool RBAC check: if the user is authenticated on a private MCP,
	// verify they have mcp:connect for this specific tool (not just the server).
	// The connection-level check only validates the server; this narrows to the
	// tool and disposition dimensions. Public MCPs skip this — they're open to
	// everyone, mirroring the connection-level guard in impl.go. Both the
	// privacy read and the resource id follow the wrapper when one fronts
	// the request.
	if payload.authenticated && authzEngine != nil && payload.effectiveMCPPrivate(toolset.McpIsPublic) {
		// A tool whose annotations cannot be read is refused: classifying it
		// as unannotated would guess at a value the tool may not have.
		baseTool, err := conv.ToBaseTool(tool)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "read tool annotations for authorization").LogError(ctx, logger)
		}
		disposition := toolDisposition(ctx, logger, params.Name, baseTool.Annotations)
		if err := authzEngine.Require(ctx, authz.MCPServer(authz.MCPServerIDFrom(payload.mcpConnectResourceID(toolset.ID)), authz.ProjectIDOf(payload.projectID)).ToolCall(params.Name, disposition)); err != nil {
			return nil, fmt.Errorf("authorize MCP tool call: %w", mcpaccess.ToolPermissionDenied(err))
		}
	}

	// A gateway execute_read_only_tool call runs only tools whose annotations
	// classify them read-only, the classification per-tool RBAC uses above. It
	// runs after RBAC so a caller who may not call the tool learns nothing
	// about its annotations.
	if metaAttempt != nil && metaAttempt.dispositions == memberToolReadOnly {
		baseTool, err := conv.ToBaseTool(tool)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "read tool annotations for read-only call").LogError(ctx, logger)
		}
		if toolDisposition(ctx, logger, params.Name, baseTool.Annotations) != authz.DispositionReadOnly {
			return nil, oops.E(oops.CodeForbidden, nil, "%s", readOnlyToolRefusal(params.Name)).LogInfo(ctx, logger)
		}
	}

	savedConfig, userConfig, credentialSources, sentGrants, err := resolveUserConfiguration(ctx, logger, env, payload, plan)
	if err != nil {
		return nil, err
	}

	systemConfig, err := env.LoadSystemEnv(ctx, payload.projectID, toolsetID, string(toolURN.Kind), toolURN.Source)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load system environment").LogError(ctx, logger)
	}

	// Extract general OAuth token (no security-key binding)
	var oauthToken string
	for _, t := range payload.oauthTokenInputs {
		if len(t.securityKeys) == 0 && t.Token != "" {
			oauthToken = t.Token
			break
		}
	}

	var gramEmail string
	if payload.authenticated {
		if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx.Email != nil {
			gramEmail = *authCtx.Email
		}
	}

	clientIdentity, _ := resolveClientIdentity(ctx, logger, clientInfoStore, payload, reqMeta.ClientInfo)

	toolCallEnv := toolconfig.ToolCallEnv{
		SystemEnv:   systemConfig,
		SavedConfig: savedConfig,
		UserConfig:  userConfig,
		GramEmail:   gramEmail,
		GramChatID:  payload.chatID,
		MCPClient:   clientIdentity,
		Credentials: &toolconfig.CredentialReport{
			Sent:           nil,
			GrantFailure:   "",
			ServerVariable: "",
			Challenges:     nil,
		},
	}

	settings, err := loadVariableSettings(ctx, mcpMetadataRepo, payload.projectID, toolsetID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to filter omitted environment variables").LogError(ctx, logger)
	}
	filterOmittedEnvVars(toolCallEnv, settings)
	filterRequestVariables(ctx, logger, toolCallEnv, settings, credentialSources, plan.Kind == gateway.ToolKindFunction)

	descriptor := plan.Descriptor

	ctx, logger = o11y.EnrichToolCallContext(ctx, logger, descriptor.OrganizationSlug, descriptor.ProjectSlug)

	// An anonymous caller of a public server must not run tools with the
	// organization's stored secrets while the organization blocks it. The
	// check reads the system environment this call runs with, after the
	// server's variable settings dropped the values the call does not send.
	if err := refuseAnonymousStoredSecrets(ctx, logger, db, payload, toolset.OrganizationID, toolset.McpIsPublic, toolCallEnv.SystemEnv); err != nil {
		return nil, err
	}

	rw := &toolCallResponseWriter{
		headers:       make(http.Header),
		body:          new(bytes.Buffer),
		statusCode:    http.StatusOK,
		failure:       nil,
		resultIsError: false,
	}

	requestBodyBytes := params.Arguments
	requestBytes := int64(len(requestBodyBytes))
	var outputBytes int64
	var functionCPU *float64
	var functionMem *float64
	var functionsExecutionTime *float64

	err = checkToolUsageLimits(ctx, logger, toolset.OrganizationID, toolset.AccountType, billingRepository)
	if err != nil {
		return nil, err
	}

	if plan.Kind == gateway.ToolKindPlatform {
		if definition, ok := platformtools.FindToolDescriptor(toolURN, platformExtras...); ok {
			ctx, toolCallEnv, _, err = platformtools.PrepareThreadContext(ctx, definition, toolCallEnv, bytes.NewReader(params.Arguments), func(ctx context.Context, threadID uuid.UUID, write bool) (contextvalues.AssistantPrincipal, string, error) {
				principal, chatID, err := threadcontext.Resolve(ctx, db, authzEngine, threadID, write)
				if err != nil {
					return principal, chatID, fmt.Errorf("resolve platform thread: %w", err)
				}
				return principal, chatID, nil
			})
			if err != nil {
				return nil, platformToolCallError(ctx, logger, err, attr.SlogToolName(params.Name))
			}
		}
	}

	// Automatic and explicit assistant targets leave a durable dispatch audit
	// trail without changing the identity of the caller.
	if principal, ok := contextvalues.GetAssistantToolTarget(ctx); ok {
		recordAssistantToolCallAudit(ctx, logger, auditLogger, db, assistantToolCallAudit{
			organizationID: toolset.OrganizationID,
			projectID:      payload.projectID,
			principal:      principal,
			chatID:         toolCallEnv.GramChatID,
			toolsetSlug:    payload.toolset,
			toolName:       params.Name,
			toolURN:        toolURN,
		})
	}

	serverID := ""
	if attributedMCPServerID != nil {
		serverID = attributedMCPServerID.String()
	}
	externalUserID := payload.externalUserID
	if externalUserID == "" && oauthToken != "" {
		externalUserID = jwtclaims.UnsafeExtractSubject(oauthToken)
	}

	callerID, callerEmail := toolCallCaller(ctx, payload, descriptor.OrganizationID, gramEmail)
	agentID := ""
	if agent, ok := contextvalues.EffectiveAgent(ctx); ok {
		agentID = agent.ID
	}

	// One id names the call on its telemetry_logs row and its agent_events row.
	call := toolCall{
		id:              uuid.NewString(),
		start:           time.Now(),
		organizationID:  descriptor.OrganizationID,
		projectID:       descriptor.ProjectID,
		sessionID:       payload.sessionID,
		chatID:          toolCallEnv.GramChatID,
		toolName:        descriptor.Name,
		toolURN:         toolURN.String(),
		toolsetSlug:     payload.toolset,
		mcpServerID:     serverID,
		metaMCPServerID: payload.metaMcpServerID,
		mcpURL:          mcpURL,
		clientName:      clientIdentity.Name,
		clientVersion:   clientIdentity.Version,
		externalUserID:  externalUserID,
		userID:          callerID,
		userEmail:       callerEmail,
		agentID:         agentID,
	}

	logAttrs := tm.HTTPLogAttributes{}
	defer func() {
		go billingTracker.TrackToolCallUsage(context.WithoutCancel(ctx), billing.ToolCallUsageEvent{
			OrganizationID:        toolset.OrganizationID,
			RequestBytes:          requestBytes,
			OutputBytes:           outputBytes,
			ToolURN:               toolURN.String(),
			ToolName:              params.Name,
			ProjectID:             payload.projectID.String(),
			ProjectSlug:           &descriptor.ProjectSlug,
			OrganizationSlug:      &descriptor.OrganizationSlug,
			ToolsetSlug:           &payload.toolset,
			ToolsetID:             &toolset.ID,
			ResponseStatusCode:    rw.statusCode,
			MCPURL:                &mcpURL,
			MCPSessionID:          &payload.sessionID,
			ChatID:                conv.PtrEmpty(toolCallEnv.GramChatID),
			MCPServerID:           optionalUUIDString(attributedMCPServerID),
			MCPEndpointID:         optionalUUIDString(payload.mcpEndpointID),
			MetaMCPServerID:       conv.PtrEmpty(payload.metaMcpServerID),
			Type:                  plan.BillingType,
			ResourceURI:           "",
			FunctionCPUUsage:      functionCPU,
			FunctionMemUsage:      functionMem,
			FunctionExecutionTime: functionsExecutionTime,
		})

		logAttrs[attr.EventSourceKey] = string(tm.EventSourceToolCall)
		logAttrs[attr.ToolCallIDKey] = call.id
		logAttrs[attr.OutcomeKey] = dialect.ToolCallOutcome(rw.statusCode, rw.resultIsError)
		logAttrs[attr.ToolCallDurationKey] = time.Since(call.start).Seconds()
		logAttrs.RecordStatusCode(rw.statusCode)
		logAttrs.RecordRequestBody(requestBytes)
		logAttrs.RecordResponseBody(outputBytes)
		logAttrs.RecordTraceContext(ctx)
		logAttrs.RecordAuthenticatedActor(ctx)
		logAttrs.RecordRequestBodyContent(requestBodyBytes)
		logAttrs.RecordResponseBodyContent(rw.body.Bytes())
		// A call the gateway answered with an error has no tool output, so
		// the row carries the error's most specific client-safe message, the
		// same text its tool event records.
		if rw.failure != nil {
			message := toolCallFailureMessage(rw.failure)
			logAttrs[attr.ErrorMessageKey] = message
			if rw.body.Len() == 0 {
				logAttrs.RecordResponseBodyContent([]byte(message))
			}
		}

		if toolCallEnv.GramChatID != "" {
			logAttrs[attr.GenAIConversationIDKey] = toolCallEnv.GramChatID
		}
		if externalUserID != "" {
			logAttrs[attr.ExternalUserIDKey] = externalUserID
		}
		if payload.apiKeyID != "" {
			logAttrs[attr.APIKeyIDKey] = payload.apiKeyID
		}
		logAttrs.RecordToolsetSlug(payload.toolset)
		recordServingLogAttrs(logAttrs, attributedMCPServerID, payload.mcpEndpointID)
		if payload.metaMcpServerID != "" {
			logAttrs[attr.MetaMcpServerIDKey] = payload.metaMcpServerID
		}
		logAttrs.RecordMCPURL(mcpURL)
		logAttrs.RecordMCPClient(clientIdentity.Name, clientIdentity.Version)
		params := tm.LogParams{
			Timestamp: time.Now(),
			ToolInfo: tm.ToolInfo{
				ID:             descriptor.ID,
				URN:            descriptor.URN.String(),
				Name:           descriptor.Name,
				ProjectID:      descriptor.ProjectID,
				DeploymentID:   descriptor.DeploymentID,
				OrganizationID: descriptor.OrganizationID,
				FunctionID:     nil,
			},
			UserInfo:   tm.UserInfoByID(payload.userID),
			Attributes: logAttrs,
		}
		telemLogger.Log(ctx, params)
	}()
	if metaAttempt != nil {
		metaAttempt.logged = true
	}

	// The record is built when the call returns, so a call the scan stops still
	// shows, and published off the response path.
	defer func() {
		record := call.record(time.Now(), rw.statusCode, rw.resultIsError, rw.failure)
		go publishToolCallRecord(context.WithoutCancel(ctx), toolCallLogger, logger, call, record)
	}()

	requestSubject := mcpriskscan.NewRequest(ctx, mcpriskscan.Event{
		Surface:         mcpriskscan.SurfaceHostedMCP,
		Method:          mcpriskscan.MethodToolsCall,
		OrganizationID:  descriptor.OrganizationID,
		ProjectID:       descriptor.ProjectID,
		ServerID:        serverID,
		MetaServerID:    payload.metaMcpServerID,
		ToolsetID:       toolset.ID,
		ToolName:        descriptor.Name,
		ResourceURI:     "",
		PromptName:      "",
		ChatID:          toolCallEnv.GramChatID,
		ToolAnnotations: nil,
	}, mcpriskscan.BorrowPayload(params.Arguments))
	decision := scan.Scan(ctx, requestSubject)
	if decision.HeldForApproval() {
		// A held call is an instruction, not a refusal: the agent reads the
		// tool result, requests approval and retries.
		rw.resultIsError = true
		identity := payload.serverIdentity
		if payload.metaMcpServerID != "" {
			identity = serverInfoMetaServer
		}
		return marshalToolErrorResult(ctx, logger, req.ID, decision.UserMessage, identity)
	}
	if decision.Denied() {
		failure := oops.E(oops.CodeForbidden, errRiskPolicyDenied, "%s", decision.UserMessage)
		recordToolCallErrorStatus(ctx, rw, failure)
		return nil, failure
	}
	if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok {
		invocation.dispatched = true
	}
	// The tool's request carries these grants' tokens upstream, so each is
	// used whatever the call's outcome.
	for _, grant := range sentGrants {
		recordGrantUse(ctx, logger, db, grant)
	}
	err = toolProxy.Do(ctx, rw, bytes.NewReader(params.Arguments), toolCallEnv, plan, logAttrs)
	if err != nil {
		// A call the shutdown drain abandoned is answered before any other
		// classification, which would log it as a gateway failure.
		if errors.Is(err, shutdowndrain.ErrInterrupted) {
			interruption := interruptedAtShutdown(ctx, logger, metrics, logAttrs, mcpversions.MethodToolsCall, string(plan.Kind), err)
			rw.statusCode = http.StatusServiceUnavailable
			// Whatever the tool wrote before the interrupt is incomplete, so
			// it is not logged as the call's response.
			rw.body.Reset()
			rw.failure = interruption.Failure
			return nil, interruption.Response
		}
		// The proxy refused a body it could not decode before contacting the
		// tool's server, so a Code Mode program can fix it and call again.
		if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok && errors.Is(err, gateway.ErrToolInputRejected) {
			invocation.dispatched = false
			invocation.rejected = true
			invocation.message = "invalid request body"
		}
		// A function tool on a deployment without Functions is answered as a
		// failed tool result, so the agent reads why the tool cannot run
		// instead of a protocol error that suggests tools/call is unsupported.
		if errors.Is(err, functions.ErrFunctionsDisabled) {
			logger.WarnContext(ctx, "function tool call refused: functions are disabled", attr.SlogToolName(params.Name), attr.SlogError(err))
			rw.resultIsError = true
			identity := payload.serverIdentity
			if payload.metaMcpServerID != "" {
				identity = serverInfoMetaServer
			}
			return marshalToolErrorResult(ctx, logger, req.ID, functions.ErrFunctionsDisabled.Error(), identity)
		}
		if rejected, ok := toolCallRejection(ctx, logger, err, attr.SlogToolName(params.Name)); ok {
			recordToolCallErrorStatus(ctx, rw, rejected)
			return nil, rejected
		}
		// Preserve the original classification (e.g. CodeGatewayError for
		// upstream transport failures) instead of collapsing to CodeUnexpected.
		code := oops.CodeUnexpected
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
			code = shareable.Code
		}
		failure := oops.E(code, err, "failed to execute tool call").LogError(ctx, logger, attr.SlogToolName(params.Name))
		recordToolCallErrorStatus(ctx, rw, failure)
		return nil, failure
	}

	outputBytes = int64(rw.body.Len())

	// Classified before any branch below can return, so a refused response is still recorded.
	if plan.Kind == gateway.ToolKindHTTP {
		payload.upstreamRejection = httpToolRejectionHappened(rw.statusCode, toolCallEnv.Credentials, credentialSources)
	}

	// The proxy refused the input before contacting the tool's server, so a
	// Code Mode program can fix its arguments and call again.
	if rw.headers.Get(gateway.ToolInputRejectedHeader) != "" {
		if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok {
			invocation.dispatched = false
			invocation.rejected = true
			invocation.message = toolInputRejection(rw.body.Bytes())
		}
	}

	// Extract function metrics from headers (originally trailers from functions runner)
	if cpuStr := rw.headers.Get(functions.FunctionsCPUHeader); cpuStr != "" {
		if cpu, err := strconv.ParseFloat(cpuStr, 64); err == nil {
			functionCPU = &cpu
		}
	}
	if memStr := rw.headers.Get(functions.FunctionsMemoryHeader); memStr != "" {
		if mem, err := strconv.ParseFloat(memStr, 64); err == nil {
			functionMem = &mem
		}
	}
	if execTimeStr := rw.headers.Get(functions.FunctionsExecutionTimeHeader); execTimeStr != "" {
		if execTime, err := strconv.ParseFloat(execTimeStr, 64); err == nil {
			functionsExecutionTime = &execTime
		}
	}

	var meta map[string]any
	if tool.FunctionToolDefinition != nil {
		meta = tool.FunctionToolDefinition.Meta
	}

	// MCP passthrough tools already return properly formatted responses
	if isMCPPassthrough(meta) {
		responsePayload, parseErr := mcpriskscan.ParseToolResultPayload(rw.body.Bytes())
		if parseErr != nil {
			responsePayload = mcpriskscan.Payload{}
		}
		decision = scan.Scan(ctx, mcpriskscan.NewResponse(requestSubject, responsePayload))
		if decision.Denied() {
			discardWithheldBody(rw.body)
			failure := oops.E(oops.CodeForbidden, errRiskPolicyDenied, "%s", decision.UserMessage)
			recordToolCallErrorStatus(ctx, rw, failure)
			return nil, failure
		}
		// The call's records follow the upstream's own isError verdict.
		rw.resultIsError = dialect.MCPResultIsError(rw.body.Bytes())
		payload.backendAnswered = backendSucceeded(rw.statusCode, rw.resultIsError)
		payload.resultSucceeded = payload.backendAnswered
		bs, err := json.Marshal(result[json.RawMessage]{
			ID:             req.ID,
			Result:         json.RawMessage(rw.body.Bytes()),
			serverIdentity: payload.serverIdentity,
			cacheHints:     nil,
		})
		if err != nil {
			failure := oops.E(oops.CodeUnexpected, err, "failed to serialize MCP result").LogError(ctx, logger)
			recordToolCallErrorStatus(ctx, rw, failure)
			return nil, failure
		}

		return bs, nil
	}

	responseContent, structured, err := formatResult(*rw, plan.Kind)
	if err != nil {
		failure := oops.E(oops.CodeUnexpected, err, "failed format tool call result").LogError(ctx, logger)
		recordToolCallErrorStatus(ctx, rw, failure)
		return nil, failure
	}
	if plan.Kind != gateway.ToolKindPrompt {
		responsePayload, parseErr := mcpriskscan.ToolResultPayload(responseContent, structured)
		if parseErr != nil {
			responsePayload = mcpriskscan.Payload{}
		}
		decision = scan.Scan(ctx, mcpriskscan.NewResponse(requestSubject, responsePayload))
		if decision.Denied() {
			discardWithheldBody(rw.body)
			failure := oops.E(oops.CodeForbidden, errRiskPolicyDenied, "%s", decision.UserMessage)
			recordToolCallErrorStatus(ctx, rw, failure)
			return nil, failure
		}
	}

	bs, err := json.Marshal(result[toolCallResult]{
		ID: req.ID,
		Result: toolCallResult{
			Content:           responseContent,
			StructuredContent: structured,
			IsError:           rw.statusCode < 200 || rw.statusCode >= 300,
		},
		serverIdentity: payload.serverIdentity,
		cacheHints:     nil,
	})
	if err != nil {
		failure := oops.E(oops.CodeUnexpected, err, "failed to serialize tools/call result").LogError(ctx, logger)
		recordToolCallErrorStatus(ctx, rw, failure)
		return nil, failure
	}

	// A prompt is rendered and a platform tool is run by Speakeasy, not a backend.
	payload.resultSucceeded = backendSucceeded(rw.statusCode, false)
	payload.backendAnswered = payload.resultSucceeded && plan.Kind != gateway.ToolKindPrompt && plan.Kind != gateway.ToolKindPlatform
	return bs, nil
}

// backendSucceeded is a backend answer with a 2xx status and no isError result.
func backendSucceeded(status int, resultIsError bool) bool {
	return status >= 200 && status < 300 && !resultIsError
}

// credentialSource is who supplied a variable a tool call may send as a credential.
type credentialSource string

const (
	// credentialSourceSaved is an admin-set environment, the default for any variable not marked otherwise.
	credentialSourceSaved credentialSource = "saved"

	// credentialSourceCaller is a value the caller sent in a request header.
	credentialSourceCaller credentialSource = "caller"

	// credentialSourcePerson is the caller's own sign-in.
	credentialSourcePerson credentialSource = "person"

	// credentialSourceShared is the organization's shared sign-in.
	credentialSourceShared credentialSource = "shared"
)

// httpToolRejectionHappened says who fixes an HTTP tool call whose provider rejected its credential (see [remotemcp.CredentialRejected]),
// from the credentials the call actually sent. A caller's own credential, or none, writes nothing, and so does a
// provider the caller chose through the server URL.
func httpToolRejectionHappened(status int, report *toolconfig.CredentialReport, sources map[string]credentialSource) mcpconnectionattempts.Code {
	var none mcpconnectionattempts.Code
	if report == nil || !remotemcp.CredentialRejected(status, report.Challenges) {
		return none
	}
	sourceOf := func(credential toolconfig.AppliedCredential) credentialSource {
		if source, ok := sources[strings.ToLower(credential.Variable)]; ok && !credential.System {
			return source
		}
		return credentialSourceSaved
	}

	// The caller chose the provider; a relative token URL resolves against its URL too.
	if report.ServerVariable != "" && sourceOf(toolconfig.AppliedCredential{Variable: report.ServerVariable, System: false, ClientGrant: false, Carrier: ""}) == credentialSourceCaller {
		return none
	}

	var sent remotemcp.UpstreamCredentialSent
	for _, credential := range report.Sent {
		switch sourceOf(credential) {
		case credentialSourceCaller:
			if credential.ClientGrant {
				return none
			}
		case credentialSourcePerson:
			sent.Attached = true
		case credentialSourceShared:
			sent.Self = true
		case credentialSourceSaved:
			if credential.ClientGrant {
				sent.Self = true
			} else {
				sent.Configured = true
			}
		}
	}

	// The proxy answered 401 itself because it could not get a client credentials token.
	switch report.GrantFailure {
	case toolconfig.ClientGrantRejected:
		return mcpconnectionattempts.CodeSharedCredentialRejected
	case toolconfig.ClientGrantUnavailable:
		return mcpconnectionattempts.CodeRemoteSessionUnavailable
	case toolconfig.ClientGrantBlocked:
		return mcpconnectionattempts.CodeAddressNotAllowed
	case toolconfig.ClientGrantAddressNotFound:
		return mcpconnectionattempts.CodeAddressNotFound
	case toolconfig.ClientGrantMisconfigured:
		return mcpconnectionattempts.CodeCredentialMisconfigured
	}
	code, _ := remotemcp.UpstreamFailureHappened(status, remotemcp.AnswerRejected, sent, false, "")
	return code
}

// oauthTokenCovers reports whether dispatch writes token into the scheme's access token variable.
func oauthTokenCovers(security *gateway.HTTPToolSecurity, token oauthTokenInputs) bool {
	return (slices.Contains(security.OAuthTypes, "authorization_code") || security.Type.Value == "openIdConnect") &&
		(len(token.securityKeys) == 0 || slices.Contains(token.securityKeys, security.Key))
}

// toolCallRejection answers a failed tool execution that the caller has to fix
// — arguments naming a resource that does not exist, a payload an upstream
// rejected as malformed, a scope the configured credential never had — with a
// bad request logged at warn, and reports true. It reports false for a failure
// that Speakeasy or an upstream is answerable for, which the caller then reports as
// the server fault it is.
//
// Caller mistakes are ordinary and arrive in volume: a single misconfigured
// client can emit hundreds an hour, enough at error level to hold this
// component's error-rate monitors at their threshold and mask a genuine
// regression for a whole alert window.
//
// When the failure carries a ShareableError, the rejection answers with the
// innermost one's code and message, which name what the caller has to change
// (every ShareableError public message is written to be client-safe).
// Otherwise it answers with a generic rejection.
func toolCallRejection(ctx context.Context, logger *slog.Logger, err error, args ...slog.Attr) (*oops.ShareableError, bool) {
	if !oops.IsClientFault(err) {
		return nil, false
	}

	if inner := oops.Innermost(err); inner != nil {
		return oops.E(inner.Code, err, "%s", inner.Error()).LogWarn(ctx, logger, args...), true
	}

	return oops.E(oops.CodeBadRequest, err, "tool call was rejected as invalid or not permitted").LogWarn(ctx, logger, args...), true
}

// toolCallFailureMessage is what a failed tool call records as its error, on
// its Tool logs row and its tool event alike: the most specific client-safe
// message the failure carries.
func toolCallFailureMessage(failure *oops.ShareableError) string {
	return oops.Innermost(failure).Error()
}

// recordToolCallErrorStatus keeps deferred billing and telemetry metadata in
// sync with the status represented by an error returned from the MCP boundary.
// The response writer starts at 200 because successful tool implementations may
// write only a body, so failures that occur before WriteHeader must update it.
func recordToolCallErrorStatus(ctx context.Context, rw *toolCallResponseWriter, err error) {
	if shareableErr, ok := errors.AsType[*oops.ShareableError](err); ok {
		rw.statusCode = shareableErr.HTTPStatus(ctx)
		rw.failure = shareableErr
	}
}

func resolveUserConfiguration(
	ctx context.Context,
	logger *slog.Logger,
	env toolconfig.EnvironmentLoader,
	payload *mcpInputs,
	plan *gateway.ToolCallPlan,
) (*toolconfig.CaseInsensitiveEnv, *toolconfig.CaseInsensitiveEnv, map[string]credentialSource, []remotesessions.UpstreamToken, error) {
	savedConfig := toolconfig.NewCaseInsensitiveEnv()
	userConfig := toolconfig.NewCaseInsensitiveEnv()
	sources := make(map[string]credentialSource)
	setSaved := func(key, value string, source credentialSource) {
		savedConfig.Set(key, value)
		sources[strings.ToLower(key)] = source
	}
	setUser := func(key, value string, source credentialSource) {
		userConfig.Set(key, value)
		sources[strings.ToLower(key)] = source
	}
	// The remote-session grant behind each saved token variable. A later
	// token written to the same variable replaces the earlier one, so only
	// the grants whose token the tool receives are reported.
	grants := make(map[string]remotesessions.UpstreamToken)

	// IMPORTANT: we must only attach gram environments to authenticated payloads. Speakeasy environments contain
	// secrets owned by Speakeasy projects and should not be usable by public clients
	if payload.environment != "" && payload.authenticated {
		storedEnvVars, err := env.Load(ctx, payload.projectID, payload.environmentRef())
		switch {
		case errors.Is(err, toolconfig.ErrNotFound):
			return nil, nil, nil, nil, oops.E(oops.CodeBadRequest, err, "environment not found").LogError(ctx, logger)
		case err != nil:
			return nil, nil, nil, nil, oops.E(oops.CodeUnexpected, err, "failed to load environment").LogError(ctx, logger)
		}

		for k, v := range storedEnvVars {
			setSaved(k, v, credentialSourceSaved)
		}
	}

	for k, v := range payload.mcpEnvVariables {
		setUser(k, v, credentialSourceCaller)
	}

	// Process OAuth tokens for HTTP tools; resolved tokens take precedence over request headers.
	if plan != nil && plan.Kind == gateway.ToolKindHTTP {
		for _, security := range plan.HTTP.Security {
			for _, token := range payload.oauthTokenInputs {
				if oauthTokenCovers(security, token) {
					for _, envVar := range security.EnvVariables {
						if !strings.HasSuffix(envVar, "ACCESS_TOKEN") {
							continue
						}
						// A token the request itself carried is a per-request value, like a header.
						if token.presented {
							setUser(envVar, token.Token, token.source())
							continue
						}
						setSaved(envVar, token.Token, token.source())
						userConfig.Delete(envVar)
						grants[strings.ToLower(envVar)] = token.grant
					}
				}
			}
		}
	}

	// Process OAuth tokens for Function tools; resolved tokens take precedence over request headers.
	if plan != nil && plan.Kind == gateway.ToolKindFunction && plan.Function.AuthInput != nil {
		for _, token := range payload.oauthTokenInputs {
			if plan.Function.AuthInput.Type != "oauth2" {
				continue
			}
			// A token the request itself carried is a per-request value, like a header.
			if token.presented {
				userConfig.Set(plan.Function.AuthInput.Variable, token.Token)
				continue
			}
			savedConfig.Set(plan.Function.AuthInput.Variable, token.Token)
			userConfig.Delete(plan.Function.AuthInput.Variable)
			grants[strings.ToLower(plan.Function.AuthInput.Variable)] = token.grant
		}
	}

	sent := make([]remotesessions.UpstreamToken, 0, len(grants))
	for _, grant := range grants {
		if grant.Token != "" && !slices.ContainsFunc(sent, func(t remotesessions.UpstreamToken) bool { return t.RemoteSessionID == grant.RemoteSessionID }) {
			sent = append(sent, grant)
		}
	}
	return savedConfig, userConfig, sources, sent, nil
}

// source says whose sign-in the token is.
func (t oauthTokenInputs) source() credentialSource {
	if t.shared {
		return credentialSourceShared
	}
	return credentialSourcePerson
}

func checkToolUsageLimits(ctx context.Context, logger *slog.Logger, orgID string, accountType string, billingRepository billing.Repository) error {
	if accountType != string(billing.TierBase) {
		return nil
	}

	// we only use cached data here, we do not want to make a call to an external system in the tool call hotpath
	periodUsage, err := billingRepository.GetStoredPeriodUsage(ctx, orgID)
	// we will not fail here right now, but this cache should always be available
	if err != nil {
		logger.ErrorContext(ctx, "failed to get stored period usage", attr.SlogError(err), attr.SlogOrganizationID(orgID))
		return nil
	}

	// If the org has an active subscription, we don't need to check the tool usage limits
	if periodUsage.HasActiveSubscription {
		return nil
	}

	hardToolCallsLimit := 2 * periodUsage.IncludedToolCalls
	if hardToolCallsLimit == 0 {
		hardToolCallsLimit = 2000 // Just in case
	}

	if periodUsage.ToolCalls >= hardToolCallsLimit {
		return oops.E(oops.CodeForbidden, remotemcp.ErrToolUsageLimitReached, "tool usage limit reached").LogError(ctx, logger)
	}

	return nil
}

var dynamicExecuteToolSchema = json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {
				"type": "string",
				"description": "Exact name of the tool to execute. The key is name, not tool."
			},
			"arguments": {
				"description": "JSON payload to forward to the tool as its arguments."
			}
		},
		"required": ["name"],
		"additionalProperties": false
	}`)

type executeToolArguments struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func processExecuteToolCall(ctx context.Context, logger *slog.Logger, argsRaw json.RawMessage) (string, json.RawMessage, error) {
	var args executeToolArguments
	if len(argsRaw) == 0 {
		return "", nil, oops.E(oops.CodeInvalid, errors.New("missing execute arguments"), "execute_tool arguments are required").LogError(ctx, logger)
	}
	if err := json.Unmarshal(argsRaw, &args); err != nil {
		return "", nil, oops.E(oops.CodeBadRequest, err, "failed to parse execute_tool arguments").LogError(ctx, logger)
	}

	name := strings.TrimSpace(args.Name)
	if name == "" {
		return "", nil, oops.E(oops.CodeInvalid, errors.New("missing tool name"), "name is required for execute_tool: pass the tool's exact name as \"name\"").LogError(ctx, logger)
	}

	payload := args.Arguments
	if len(payload) != 0 {
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) > 0 && trimmed[0] == '"' {
			var payloadString string
			if err := json.Unmarshal(payload, &payloadString); err != nil {
				return "", nil, oops.E(oops.CodeBadRequest, err, "failed to parse execute_tool payload").LogError(ctx, logger)
			}
			payload = json.RawMessage(payloadString)
		}
		if !json.Valid(payload) {
			return "", nil, oops.E(oops.CodeBadRequest, errors.New("invalid payload"), "arguments must be valid JSON").LogError(ctx, logger)
		}
	}

	return name, payload, nil
}

type toolCallResponseWriter struct {
	statusCode int
	headers    http.Header
	body       *bytes.Buffer
	// failure is the error the gateway answered with; nil when the tool
	// produced the response itself.
	failure *oops.ShareableError
	// resultIsError is the upstream's isError on a forwarded result.
	resultIsError bool
}

func (w *toolCallResponseWriter) Header() http.Header {
	return w.headers
}

func (w *toolCallResponseWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
}

func (w *toolCallResponseWriter) Write(p []byte) (int, error) {
	n, err := w.body.Write(p)
	if err != nil {
		return n, fmt.Errorf("write response body: %w", err)
	}

	return n, nil
}

func discardWithheldBody(body *bytes.Buffer) {
	body.Reset()
}

// formatResult turns a tool's raw HTTP response body into an MCP content
// array. When the body is a JSON object it also returns it verbatim as
// structuredContent so spec-compliant clients (MCP 2025-06-18) receive a
// parsed object instead of having to re-parse the stringified text block.
// structured is nil for non-JSON bodies and for JSON that is not an object
// (arrays/scalars), which the spec reserves the field for.
func formatResult(rw toolCallResponseWriter, toolKind gateway.ToolKind) (content []json.RawMessage, structured json.RawMessage, err error) {
	body := rw.body.Bytes()
	if len(body) == 0 {
		// MCP requires an array of content blocks, not null or [null].
		return []json.RawMessage{}, nil, nil
	}

	ct := rw.headers.Get("content-type")
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse content type %q: %w", ct, err)
	}

	switch {
	case strings.HasPrefix(mt, "text/"), contenttypes.IsJSON(mt), contenttypes.IsYAML(mt):
		bs, err := json.Marshal(contentChunk[string, json.RawMessage]{
			Type:     "text",
			Text:     string(body),
			MimeType: nil,
			Data:     nil,
			Meta: map[string]any{
				MetaGramMimeType: mt,
			},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("serialize text content: %w", err)
		}

		if contenttypes.IsJSON(mt) {
			if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed) {
				structured = json.RawMessage(trimmed)
			}
		}

		return []json.RawMessage{bs}, structured, nil
	case strings.HasPrefix(mt, "image/"):
		encoded := base64.StdEncoding.EncodeToString(body)
		bs, err := json.Marshal(contentChunk[json.RawMessage, string]{
			Type:     "image",
			Data:     encoded,
			MimeType: &mt,
			Text:     nil,
			Meta:     nil,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("serialize image content: %w", err)
		}

		return []json.RawMessage{bs}, nil, nil
	case strings.HasPrefix(mt, "audio/"):
		encoded := base64.StdEncoding.EncodeToString(body)
		bs, err := json.Marshal(contentChunk[json.RawMessage, string]{
			Type:     "audio",
			Data:     encoded,
			MimeType: &mt,
			Text:     nil,
			Meta:     nil,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("serialize audio content: %w", err)
		}

		return []json.RawMessage{bs}, nil, nil
	default:
		return nil, nil, fmt.Errorf("unsupported content type %q", ct)
	}
}

type contentChunk[T any, D any] struct {
	Type     string         `json:"type"`
	MimeType *string        `json:"mimeType,omitempty"`
	Text     T              `json:"text,omitempty"`
	Data     D              `json:"data,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty,omitzero"`
}

type toolCallResult struct {
	Content           []json.RawMessage `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError,omitzero"`
}

// variableSettings is a server's per-variable provider settings.
type variableSettings struct {
	// providedBy maps a lowercased variable name to who provides it: "system", "user" or "none".
	providedBy map[string]string

	// complete says the settings list every variable the server sources: one
	// they do not list is sourced from nowhere. False for a server set up
	// before these settings, whose unlisted variables keep their own layers.
	complete bool
}

// loadVariableSettings reads a toolset-backed server's per-variable provider settings.
func loadVariableSettings(
	ctx context.Context,
	repo *mcpmetadata_repo.Queries,
	projectID uuid.UUID,
	toolsetID uuid.UUID,
) (variableSettings, error) {
	settings := variableSettings{providedBy: map[string]string{}, complete: false}

	rawMetadata, err := repo.GetMetadataByBackendID(ctx, mcpmetadata_repo.GetMetadataByBackendIDParams{ProjectID: projectID, BackendID: toolsetID, ToolsetBackend: true})
	if err != nil {
		// Fallback behavior for backwards compatibility
		if errors.Is(err, pgx.ErrNoRows) {
			return settings, nil
		}
		return settings, fmt.Errorf("get metadata for toolset: %w", err)
	}

	mcpMeta, err := mcpmetadata.ToMCPMetadata(ctx, repo, rawMetadata)
	if err != nil {
		return settings, fmt.Errorf("convert to mcp metadata: %w", err)
	}

	for _, config := range mcpMeta.EnvironmentConfigs {
		settings.providedBy[strings.ToLower(config.VariableName)] = config.ProvidedBy
	}
	// Fallback behavior for backwards compatibility
	settings.complete = mcpMeta.DefaultEnvironmentID != nil

	return settings, nil
}

// filterOmittedEnvVars filters environment variables based on MCP metadata configuration.
// It removes variables from SystemEnv, SavedConfig and UserConfig that are not meant to be sourced from those locations.
func filterOmittedEnvVars(env toolconfig.ToolCallEnv, settings variableSettings) {
	if !settings.complete {
		return
	}

	// Delete environment variables that are not meant to be sourced from the given location
	// E.G. if a variable is set to "system" it should not be sourced from the user config
	// Removes anything not explicitly listed as a system or user variable
	for _, key := range env.SystemEnv.Keys() {
		if settings.providedBy[key] != "system" {
			env.SystemEnv.Delete(key)
		}
	}
	for _, key := range env.SavedConfig.Keys() {
		if settings.providedBy[key] != "user" {
			env.SavedConfig.Delete(key)
		}
	}
	for _, key := range env.UserConfig.Keys() {
		if settings.providedBy[key] != "user" {
			env.UserConfig.Delete(key)
		}
	}
}

// filterRequestVariables removes request-header variables the server does not
// take from a request. It applies on every server, with or without complete
// settings:
//
//   - a variable set to "system" or "none" is never taken from a header;
//   - for a function call, a header does not replace a value that system
//     environment or saved configuration sets, unless the variable is set to
//     "user". A function reads its variables however its code chooses, so its
//     configured values stay together.
//
// sources says which UserConfig values are headers; a token the request
// presented is not one.
func filterRequestVariables(
	ctx context.Context,
	logger *slog.Logger,
	env toolconfig.ToolCallEnv,
	settings variableSettings,
	sources map[string]credentialSource,
	functionCall bool,
) {
	for _, key := range env.UserConfig.Keys() {
		if sources[key] != credentialSourceCaller {
			continue
		}
		switch settings.providedBy[key] {
		case "user":
			continue
		case "system", "none":
			logger.WarnContext(ctx, "request variable not used: the server does not take it from a request", attr.SlogEnvVarName(key))
			env.UserConfig.Delete(key)
		default:
			if functionCall && env.ConfiguredGet(key) != "" {
				logger.WarnContext(ctx, "request variable not used: the function's configured value applies", attr.SlogEnvVarName(key))
				env.UserConfig.Delete(key)
			}
		}
	}
}

// toolInputRejection extracts the proxy's input refusal from its error body.
func toolInputRejection(body []byte) string {
	var refusal struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err == nil && refusal.Error != "" {
		return refusal.Error
	}
	return strings.TrimSpace(string(body))
}
