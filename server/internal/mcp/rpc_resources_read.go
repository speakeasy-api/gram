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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/gateway"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type resourceReadParams struct {
	URI string `json:"uri"`
}

type resourceReadResult struct {
	Contents []resourceContent `json:"contents"`
}

type resourceContent struct {
	URI      string         `json:"uri"`
	Name     *string        `json:"name,omitempty"`
	MimeType *string        `json:"mimeType,omitempty"`
	Text     string         `json:"text,omitempty"`
	Blob     string         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

func handleResourcesRead(
	ctx context.Context,
	logger *slog.Logger,
	metrics *mcpmetrics.Metrics,
	db *pgxpool.Pool,
	payload *mcpInputs,
	req *rawRequest,
	toolProxy *gateway.ToolProxy,
	env toolconfig.EnvironmentLoader,
	billingTracker billing.Tracker,
	billingRepository billing.Repository,
	telemLogger *tm.Logger,
	platformExtras []platformtools.ExternalTool,
	scan *mcpriskscan.Evaluator,
) (json.RawMessage, error) {
	var params resourceReadParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "failed to parse get resource request").LogError(ctx, logger)
	}

	if params.URI == "" {
		return nil, oops.E(oops.CodeInvalid, nil, "resource URI is required").LogError(ctx, logger)
	}

	projectID := mv.ProjectID(payload.projectID)

	toolsetHelpers := toolsets.NewToolsets(db, platformExtras...)
	toolset, err := mv.DescribeToolset(ctx, logger, db, projectID, mv.ToolsetSlug(conv.ToLower(payload.toolset)), nil, nil, platformExtras...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, logger)
	}

	toolsetID, err := uuid.Parse(toolset.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "invalid toolset ID").LogError(ctx, logger)
	}

	// Attribution must not turn an otherwise valid resource read into an error.
	if err := payload.resolveServingAttribution(ctx, logger, db, toolsetID); err != nil {
		logger.WarnContext(ctx, "failed to resolve resource serving attribution", attr.SlogError(err))
	}

	var resourceURN urn.Resource
	var resourceDef *types.FunctionResourceDefinition
	for _, resource := range toolset.Resources {
		if resource.FunctionResourceDefinition != nil && resource.FunctionResourceDefinition.URI == params.URI {
			if err := resourceURN.UnmarshalText([]byte(resource.FunctionResourceDefinition.ResourceUrn)); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "failed to parse resource URN").LogError(ctx, logger)
			}
			resourceDef = resource.FunctionResourceDefinition
			break
		}
	}

	if resourceURN.Kind == "" {
		return nil, oops.E(oops.CodeNotFound, nil, "resource not found").LogError(ctx, logger)
	}

	plan, err := toolsetHelpers.GetResourceCallPlanByURN(ctx, resourceURN, uuid.UUID(projectID))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get resource call plan").LogError(ctx, logger)
	}

	descriptor := plan.Descriptor

	ctx, logger = o11y.EnrichToolCallContext(ctx, logger, descriptor.OrganizationSlug, descriptor.ProjectSlug)

	// No plan, so no OAuth token is attached and no grant is used.
	savedConfig, userConfig, sources, _, err := resolveUserConfiguration(ctx, logger, env, payload, nil)
	if err != nil {
		return nil, err
	}

	systemConfig, err := env.LoadSystemEnv(ctx, payload.projectID, toolsetID, string(resourceURN.Kind), resourceURN.Source)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load system environment").LogError(ctx, logger)
	}

	resourceEnv := toolconfig.ToolCallEnv{
		SystemEnv:   systemConfig,
		SavedConfig: savedConfig,
		UserConfig:  userConfig,
		GramEmail:   "",
		GramChatID:  payload.chatID,
		// Resource reads reach functions through a separate payload that
		// carries no caller identity, and the functions SDK exposes none on a
		// resource handler.
		MCPClient:   toolconfig.MCPClientIdentity{Name: "", Version: "", OAuthClientID: ""},
		Credentials: nil,
	}
	// A resource is read by a function, so its variables follow the same rules as a function call.
	settings, err := loadVariableSettings(ctx, mcpmetadata_repo.New(db), payload.projectID, toolsetID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load variable settings").LogError(ctx, logger)
	}
	filterOmittedEnvVars(resourceEnv, settings)
	filterRequestVariables(ctx, logger, resourceEnv, settings, sources, true)

	// An anonymous caller of a public server must not read resources with the
	// organization's stored secrets while the organization blocks it. The
	// check reads the system environment this read runs with, after the
	// server's variable settings dropped the values the read does not send.
	// It runs before usage is counted, so a refused read is not billed.
	if err := refuseAnonymousStoredSecrets(ctx, logger, db, payload, toolset.OrganizationID, toolset.McpIsPublic, resourceEnv.SystemEnv); err != nil {
		return nil, err
	}

	rw := &resourceResponseWriter{
		statusCode: http.StatusOK,
		headers:    make(http.Header),
		body:       new(bytes.Buffer),
	}

	requestBodyBytes := []byte("{}")
	requestBytes := int64(len(requestBodyBytes))
	var outputBytes int64
	var functionCPU *float64
	var functionMem *float64
	var functionsExecutionTime *float64

	var mcpURL string
	if requestContext, _ := contextvalues.GetRequestContext(ctx); requestContext != nil {
		mcpURL = requestContext.Host + requestContext.ReqURL
	}

	err = checkToolUsageLimits(ctx, logger, toolset.OrganizationID, toolset.AccountType, billingRepository)
	if err != nil {
		return nil, err
	}

	logAttrs := tm.HTTPLogAttributes{}
	defer func() {
		// for billing purposes we still treat fetching a resource as a type of tool call right now
		go billingTracker.TrackToolCallUsage(context.WithoutCancel(ctx), billing.ToolCallUsageEvent{
			OrganizationID:        toolset.OrganizationID,
			RequestBytes:          requestBytes,
			OutputBytes:           outputBytes,
			ToolURN:               resourceURN.String(),
			ToolName:              resourceDef.Name,
			ResourceURI:           plan.Descriptor.URI,
			ProjectID:             payload.projectID.String(),
			ProjectSlug:           &descriptor.ProjectSlug,
			OrganizationSlug:      &descriptor.OrganizationSlug,
			ToolsetSlug:           &payload.toolset,
			ToolsetID:             &toolset.ID,
			MCPURL:                &mcpURL,
			MCPSessionID:          &payload.sessionID,
			MCPServerID:           optionalUUIDString(payload.servingServerID()),
			MCPEndpointID:         optionalUUIDString(payload.mcpEndpointID),
			MetaMCPServerID:       nil,
			ChatID:                nil,
			Type:                  plan.BillingType,
			ResponseStatusCode:    rw.statusCode,
			FunctionCPUUsage:      functionCPU,
			FunctionMemUsage:      functionMem,
			FunctionExecutionTime: functionsExecutionTime,
		})

		logAttrs[attr.EventSourceKey] = string(tm.EventSourceResourceRead)
		logAttrs.RecordStatusCode(rw.statusCode)
		logAttrs.RecordRequestBody(requestBytes)
		logAttrs.RecordResponseBody(outputBytes)
		logAttrs.RecordTraceContext(ctx)
		logAttrs.RecordAuthenticatedActor(ctx)
		if payload.apiKeyID != "" {
			logAttrs[attr.APIKeyIDKey] = payload.apiKeyID
		}
		if payload.externalUserID != "" {
			logAttrs[attr.ExternalUserIDKey] = payload.externalUserID
		}

		logAttrs.RecordToolsetSlug(payload.toolset)
		recordServingLogAttrs(logAttrs, payload.servingServerID(), payload.mcpEndpointID)
		logAttrs.RecordMCPURL(mcpURL)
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

	serverID := ""
	if payload.mcpServerID != nil {
		serverID = payload.mcpServerID.String()
	}
	requestSubject := mcpriskscan.NewRequest(ctx, mcpriskscan.Event{
		Surface:         mcpriskscan.SurfaceHostedMCP,
		Method:          mcpriskscan.MethodResourcesRead,
		OrganizationID:  descriptor.OrganizationID,
		ProjectID:       descriptor.ProjectID,
		ServerID:        serverID,
		MetaServerID:    payload.metaMcpServerID,
		ToolsetID:       toolset.ID,
		ToolName:        "",
		ResourceURI:     descriptor.URI,
		PromptName:      "",
		ChatID:          payload.chatID,
		ToolAnnotations: nil,
	}, mcpriskscan.BorrowPayload(nil))
	decision := scan.Scan(ctx, requestSubject)
	if decision.Denied() {
		return nil, oops.E(oops.CodeForbidden, nil, "%s", decision.UserMessage)
	}
	err = toolProxy.ReadResource(ctx, rw, strings.NewReader("{}"), resourceEnv, plan, logAttrs)
	if err != nil {
		if errors.Is(err, shutdowndrain.ErrInterrupted) {
			interruption := interruptedAtShutdown(ctx, logger, metrics, logAttrs, mcpversions.MethodResourcesRead, string(plan.Kind), err)
			rw.statusCode = http.StatusServiceUnavailable
			// Whatever the tool wrote before the interrupt is incomplete, so
			// it is not logged as the call's response.
			rw.body.Reset()
			return nil, interruption.Response
		}
		// Resource reads have no error result to carry the reason, so a
		// disabled deployment answers as a missing resource with the reason as
		// its message, logged at warn because nothing is broken.
		if errors.Is(err, functions.ErrFunctionsDisabled) {
			rw.statusCode = http.StatusNotFound
			return nil, oops.E(oops.CodeNotFound, err, "%s", functions.ErrFunctionsDisabled.Error()).LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to execute resource call").LogError(ctx, logger)
	}

	outputBytes = int64(rw.body.Len())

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

	if isMCPPassthrough(resourceDef.Meta) {
		responsePayload, parseErr := mcpriskscan.ParseResourceResultPayload(rw.body.Bytes())
		if parseErr != nil {
			responsePayload = mcpriskscan.Payload{}
		}
		decision = scan.Scan(ctx, mcpriskscan.NewResponse(requestSubject, responsePayload))
		if decision.Denied() {
			discardWithheldBody(rw.body)
			return nil, oops.E(oops.CodeForbidden, nil, "%s", decision.UserMessage)
		}
		// For MCP passthrough tools, return the raw result we get from the underlying mcp server
		bs, err := json.Marshal(result[json.RawMessage]{
			ID:             req.ID,
			Result:         json.RawMessage(rw.body.Bytes()),
			serverIdentity: serverInfoHostedToolset,
			cacheHints:     cacheHintsCallerVarying,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize MCP passthrough result").LogError(ctx, logger)
		}

		payload.backendAnswered = rw.statusCode >= 200 && rw.statusCode < 300
		payload.resultSucceeded = payload.backendAnswered
		return bs, nil
	}

	mimeType := "text/plain"
	if plan.Function != nil && plan.Function.MimeType != "" {
		mimeType = plan.Function.MimeType
	}

	isBinary := isBinaryMimeType(ctx, logger, mimeType)

	content := resourceContent{
		URI:      params.URI,
		Name:     &resourceDef.Name,
		MimeType: &mimeType,
		Text:     "",
		Blob:     "",
		Meta:     resourceDef.Meta,
	}

	if isBinary {
		content.Blob = base64.StdEncoding.EncodeToString(rw.body.Bytes())
	} else {
		content.Text = rw.body.String()
	}
	responsePayload := mcpriskscan.TextResponsePayload(nil)
	if !isBinary {
		responsePayload = mcpriskscan.TextResponsePayload(rw.body.Bytes())
	}
	decision = scan.Scan(ctx, mcpriskscan.NewResponse(requestSubject, responsePayload))
	if decision.Denied() {
		discardWithheldBody(rw.body)
		return nil, oops.E(oops.CodeForbidden, nil, "%s", decision.UserMessage)
	}

	bs, err := json.Marshal(result[resourceReadResult]{
		ID: req.ID,
		Result: resourceReadResult{
			Contents: []resourceContent{content},
		},
		serverIdentity: serverInfoHostedToolset,
		// The body is produced by invoking the resource with the caller's own
		// configuration, and MCP-* request headers reach that configuration on
		// every server regardless of visibility or authentication. Two callers
		// reading the same URI can therefore receive different content.
		cacheHints: cacheHintsCallerVarying,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize resources/read result").LogError(ctx, logger)
	}

	payload.backendAnswered = rw.statusCode >= 200 && rw.statusCode < 300
	payload.resultSucceeded = payload.backendAnswered
	return bs, nil
}

var textSuffixPattern = regexp.MustCompile(`\+(json|xml|yaml|yml|csv|toml)$`)

// isBinaryMimeType determines if a MIME type represents binary content that should be base64 encoded.
// According to MCP spec, binary resources should use base64 encoding while text resources use plain text.
func isBinaryMimeType(ctx context.Context, logger *slog.Logger, mimeType string) bool {
	parsedType, _, err := mime.ParseMediaType(mimeType)
	if err != nil {
		logger.ErrorContext(ctx, "failed to parse MIME type", attr.SlogMimeType(mimeType), attr.SlogError(err))
		return false
	}

	// Check for structured syntax suffixes that indicate text formats e.g., application/vnd.api+json, application/hal+xml, etc.
	if textSuffixPattern.MatchString(parsedType) {
		return false
	}

	// Accepted binary MIME type prefixes
	binaryPrefixes := []string{
		"image/",
		"video/",
		"audio/",
		"application/octet-stream",
		"application/pdf",
		"application/zip",
		"application/gzip",
		"application/x-gzip",
		"application/x-tar",
		"application/x-bzip",
		"application/x-bzip2",
		"application/x-7z-compressed",
		"application/x-rar-compressed",
		"application/vnd.",
		"application/x-",
		"font/",
	}

	for _, prefix := range binaryPrefixes {
		if strings.HasPrefix(parsedType, prefix) {
			return true
		}
	}

	// Treat everything else as default text
	return false
}

type resourceResponseWriter struct {
	statusCode int
	headers    http.Header
	body       *bytes.Buffer
}

func (rw *resourceResponseWriter) Header() http.Header {
	return rw.headers
}

func (rw *resourceResponseWriter) Write(b []byte) (int, error) {
	n, err := rw.body.Write(b)
	if err != nil {
		return n, fmt.Errorf("write to resource buffer: %w", err)
	}
	return n, nil
}

func (rw *resourceResponseWriter) WriteHeader(statusCode int) {
	rw.statusCode = statusCode
}
