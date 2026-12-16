package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/templates"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/net/idna"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/serialization"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
)

type ToolCallSource string

const (
	ToolCallSourceDirect ToolCallSource = "direct"
	ToolCallSourceMCP    ToolCallSource = "mcp"

	// userEmailEnvVar is the environment variable injected into function
	// payloads when authInput.gramEmail is enabled and Speakeasy has authenticated
	// the identity accessing the MCP server.
	userEmailEnvVar = "SPEAKEASY_AI_USER_EMAIL"

	// legacyUserEmailEnvVar is the deprecated name of userEmailEnvVar. It is
	// set to the same value so existing function code keeps working.
	legacyUserEmailEnvVar = "GRAM_USER_EMAIL"
)

const (
	// httpToolCallTimeout bounds a single outbound HTTP-tool request attempt.
	httpToolCallTimeout = 60 * time.Second

	// functionRunnerCallTimeout bounds a single function-runner request attempt.
	// It sits above the runner's 5-minute per-tool-call execution budget (see
	// functions/internal/runner/handle_tool_call.go) plus slack so the runner's
	// own timeout fires first and returns a proper response, rather than the
	// caller cancelling mid-execution (which yields a non-retryable
	// context.DeadlineExceeded and a PP03 at the Fly edge).
	functionRunnerCallTimeout = 6 * time.Minute
	maxHTTPToolRedirects      = 5
)

var proxiedHeaders = []string{
	"Cache-Control",
	"Content-Language",
	"Content-Length",
	"Content-Type",
	"Expires",
	"Last-Modified",
	"Pragma",
	functions.FunctionsCPUHeader,
	functions.FunctionsMemoryHeader,
	functions.FunctionsExecutionTimeHeader,
}

type FilterRequest struct {
	Type   string `json:"type"`
	Filter string `json:"filter"`
}

type ToolCallBody struct {
	PathParameters       map[string]any    `json:"pathParameters"`
	QueryParameters      map[string]any    `json:"queryParameters"`
	HeaderParameters     map[string]any    `json:"headerParameters"`
	Body                 json.RawMessage   `json:"body"`
	ResponseFilter       *FilterRequest    `json:"responseFilter"`
	EnvironmentVariables map[string]string `json:"environmentVariables"`
	GramRequestSummary   string            `json:"gram-request-summary"`
}

type toolcallErrorSchema struct {
	Error string `json:"error"`
}

// ToolInputRejectedHeader marks a response the proxy wrote after the call's
// input failed its schema, before any request reached the tool's server.
const ToolInputRejectedHeader = "X-Gram-Tool-Input-Rejected"

// ErrToolInputRejected marks an error returned for a call body that does not
// decode, before any request reached the tool's server.
var ErrToolInputRejected = errors.New("tool input rejected")

type InstanceToolProxyConfig struct {
	Source ToolCallSource
	Logger *slog.Logger
	Tracer trace.Tracer
	Meter  metric.Meter
	Cache  cache.Cache
}

// PlatformExecutor handles execution of Platform tools.
type PlatformExecutor interface {
	ExecuteTool(ctx context.Context, plan *ToolCallPlan, env toolconfig.ToolCallEnv, requestBody io.Reader) (*PlatformResult, error)
}

// PlatformResult is the result of executing a Platform tool.
type PlatformResult struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

type ToolProxy struct {
	source        ToolCallSource
	logger        *slog.Logger
	tracer        trace.Tracer
	metrics       *metrics
	encryption    *encryption.Client
	cache         cache.Cache
	policy        *guardian.Policy
	functions     functions.ToolCaller
	platformTools PlatformExecutor
	drain         *shutdowndrain.Drain
}

func NewToolProxy(
	logger *slog.Logger,
	tracerProivder trace.TracerProvider,
	meterProvider metric.MeterProvider,
	source ToolCallSource,
	enc *encryption.Client,
	cache cache.Cache,
	policy *guardian.Policy,
	funcCaller functions.ToolCaller,
	platformTools PlatformExecutor,
	drain *shutdowndrain.Drain,
) *ToolProxy {
	tracer := tracerProivder.Tracer("github.com/speakeasy-api/gram/server/internal/gateway")
	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/gateway")

	return &ToolProxy{
		source:        source,
		logger:        logger,
		tracer:        tracer,
		metrics:       newMetrics(meter, logger),
		encryption:    enc,
		cache:         cache,
		policy:        policy,
		functions:     funcCaller,
		platformTools: platformTools,
		drain:         drain,
	}
}

func (tp *ToolProxy) Do(
	ctx context.Context,
	w http.ResponseWriter,
	requestBody io.Reader,
	env toolconfig.ToolCallEnv,
	plan *ToolCallPlan,
	attrs tm.HTTPLogAttributes,
) (err error) {
	ctx, span := tp.tracer.Start(ctx, "gateway.toolCall", trace.WithAttributes(
		attr.ToolName(plan.Descriptor.Name),
		attr.ToolID(plan.Descriptor.ID),
		attr.ProjectID(plan.Descriptor.ProjectID),
		attr.DeploymentID(plan.Descriptor.DeploymentID),
		attr.ToolCallSource(string(tp.source)),
	))
	// callerCtx is the caller's context before the shutdown drain wraps it.
	// Releasing the drain cancels the wrapped context before this deferred
	// check runs, so only callerCtx tells whether the client went away.
	callerCtx := ctx
	defer func() {
		// A call abandoned for shutdown is a deploy, and a call its client
		// abandoned is a client timeout; neither is a tool failure.
		if err != nil && !oops.IsClientFault(err) && !errors.Is(err, shutdowndrain.ErrInterrupted) && !clientCanceled(callerCtx) {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	// Every call is cancelled at the shutdown interrupt deadline, so the caller
	// can answer before the server stops waiting for in-flight requests. A call
	// that finishes regardless, such as a prompt render, keeps its result.
	ctx, release := tp.drain.Interruptible(ctx)
	defer release()
	defer func() { err = shutdownInterruptedError(ctx, err) }()

	// Capture the trace/span context onto the shared log attributes now, while the
	// gateway.toolCall span is active. The callers (mcp tool-call handler, instances
	// direct path) only call RecordTraceContext from their deferred closures against
	// the outer ctx, which has no active span — so without this, hosted/direct tool
	// call logs land in ClickHouse with an empty trace_id and never make it into the
	// trace_summaries materialized view that powers the tool-usage dashboards.
	attrs.RecordTraceContext(ctx)

	logger := tp.logger.With(
		attr.SlogProjectID(plan.Descriptor.ProjectID),
		attr.SlogDeploymentID(plan.Descriptor.DeploymentID),
		attr.SlogToolID(plan.Descriptor.ID),
		attr.SlogToolName(plan.Descriptor.Name),
		attr.SlogToolCallSource(string(tp.source)),
	)

	switch plan.Kind {
	case "":
		return oops.E(oops.CodeInvariantViolation, nil, "tool kind is not set").LogError(ctx, tp.logger)
	case ToolKindFunction:
		return tp.doFunction(ctx, logger.With(attr.SlogComponent("gateway-function-caller")), w, requestBody, env, plan.Descriptor, plan.Function, attrs)
	case ToolKindHTTP:
		return tp.doHTTP(ctx, logger.With(attr.SlogComponent("gateway-http-caller")), w, requestBody, env, plan.Descriptor, plan.HTTP, attrs)
	case ToolKindPrompt:
		return tp.doPrompt(ctx, logger.With(attr.SlogComponent("gateway-prompt-caller")), w, requestBody, env, plan.Descriptor, plan.Prompt)
	case ToolKindPlatform:
		return tp.doPlatform(ctx, logger.With(attr.SlogComponent("gateway-platform-caller")), w, requestBody, env, plan, attrs)
	default:
		return fmt.Errorf("tool type not supported: %s", plan.Kind)
	}
}

// shutdownInterruptedError returns err marked with
// [shutdowndrain.ErrInterrupted] when the shutdown drain abandoned the call
// running under ctx, and err unchanged otherwise. Steps that wait on another
// server mark their own errors with [shutdownInterrupt]; this is the fallback
// for the rest, so it only marks an error the cancellation itself caused. A
// call that completed, or failed for its own reason, before the interrupt took
// effect keeps its result even when ctx was cancelled after the fact.
func shutdownInterruptedError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, shutdowndrain.ErrInterrupted) || !errors.Is(err, context.Canceled) || !shutdowndrain.Interrupted(ctx) {
		return err
	}
	return fmt.Errorf("%w: %w", shutdowndrain.ErrInterrupted, err)
}

// shutdownInterrupt marks err, returned by step while the shutdown drain had
// interrupted the call, with [shutdowndrain.ErrInterrupted].
func shutdownInterrupt(step string, err error) error {
	return fmt.Errorf("%w: %s: %w", shutdowndrain.ErrInterrupted, step, err)
}

func (tp *ToolProxy) doPlatform(
	ctx context.Context,
	logger *slog.Logger,
	w http.ResponseWriter,
	requestBody io.Reader,
	env toolconfig.ToolCallEnv,
	plan *ToolCallPlan,
	attrRecorder tm.HTTPLogAttributes,
) error {
	span := trace.SpanFromContext(ctx)
	if tp.platformTools == nil {
		return oops.E(oops.CodeUnexpected, nil, "platform tool executor not configured").LogError(ctx, logger)
	}

	attrRecorder.RecordMethod(http.MethodPost)
	attrRecorder.RecordRoute(plan.Descriptor.URN.String())

	var responseStatusCode int
	defer func() {
		logger.InfoContext(ctx, "platform tool call",
			attr.SlogHTTPResponseStatusCode(responseStatusCode),
			attr.SlogHTTPRequestMethod(http.MethodPost),
		)
		tp.metrics.RecordToolCall(ctx, toolCallRecord{
			OrganizationID: plan.Descriptor.OrganizationID,
			URN:            plan.Descriptor.URN,
			ToolName:       plan.Descriptor.URN.Name,
			StatusCode:     responseStatusCode,
			Outcome:        toolCallOutcomeForStatus(responseStatusCode),
		})
		span.SetAttributes(attr.HTTPResponseStatusCode(responseStatusCode))
	}()

	bodyBytes, err := io.ReadAll(requestBody)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to read request body").LogError(ctx, logger)
	}

	payloadBytes, err := extractPlatformPayload(bodyBytes)
	if err != nil {
		return oops.E(oops.CodeBadRequest, fmt.Errorf("%w: %w", ErrToolInputRejected, err), "invalid request body").LogError(ctx, logger)
	}

	if len(plan.Platform.InputSchema) > 0 {
		payloadBytes, err = validateAndAttemptHealing(ctx, logger, payloadBytes, string(plan.Platform.InputSchema))
		if errors.Is(err, errToolSchemaInvalid) {
			return oops.E(oops.CodeInvalid, err, "tool input schema is invalid; the call is refused").LogError(ctx, logger)
		}
		if err != nil {
			logger.InfoContext(ctx, "platform tool request schema failed validation", attr.SlogError(err))
			responseStatusCode = http.StatusBadRequest
			attrRecorder.RecordStatusCode(responseStatusCode)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(responseStatusCode)
			if err := json.NewEncoder(w).Encode(toolcallErrorSchema{
				Error: fmt.Sprintf("The input to the tool is invalid with the attached error. Please review the tool schema closely: %s", err.Error()),
			}); err != nil {
				logger.ErrorContext(ctx, "failed to encode tool call error", attr.SlogError(err))
			}
			return nil
		}
	}

	result, err := tp.platformTools.ExecuteTool(ctx, plan, env, bytes.NewReader(payloadBytes))
	if err != nil {
		return fmt.Errorf("execute platform tool: %w", err)
	}

	if result.StatusCode == 0 {
		result.StatusCode = http.StatusOK
	}
	if result.ContentType == "" {
		result.ContentType = "application/json"
	}

	responseStatusCode = result.StatusCode
	attrRecorder.RecordStatusCode(responseStatusCode)
	attrRecorder.RecordResponseHeaders(map[string]string{
		"content-type": result.ContentType,
	})

	w.Header().Set("Content-Type", result.ContentType)
	w.WriteHeader(responseStatusCode)
	if _, err := w.Write(result.Body); err != nil {
		return fmt.Errorf("write platform tool response: %w", err)
	}

	return nil
}

// extractPlatformPayload returns the platform tool input carried by bodyBytes.
// A non-empty body, including one of only whitespace, must be a single JSON
// value with no duplicate object keys.
func extractPlatformPayload(bodyBytes []byte) ([]byte, error) {
	if len(bodyBytes) == 0 {
		return bodyBytes, nil
	}

	var payload any
	if err := decodeSingleJSONValue(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("decode tool call body: %w", err)
	}
	if err := checkNoDuplicateJSONKeys(bodyBytes); err != nil {
		return nil, fmt.Errorf("decode tool call body: %w", err)
	}

	if !looksLikeToolCallEnvelope(bodyBytes) {
		return bodyBytes, nil
	}

	toolCallBody, err := decodeToolCallBody(bodyBytes)
	if err != nil {
		return nil, fmt.Errorf("decode tool call body: %w", err)
	}

	return toolCallBody.Body, nil
}

func looksLikeToolCallEnvelope(bodyBytes []byte) bool {
	if len(bodyBytes) == 0 {
		return false
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &fields); err != nil {
		return false
	}

	var recognizedKeys int
	for _, key := range []string{
		"pathParameters",
		"queryParameters",
		"headerParameters",
		"body",
		"responseFilter",
		"environmentVariables",
		"gram-request-summary",
	} {
		if _, ok := fields[key]; ok {
			recognizedKeys++
		}
	}

	if recognizedKeys == 0 || recognizedKeys != len(fields) {
		return false
	}

	if _, ok := fields["body"]; !ok {
		return false
	}

	for _, key := range []string{
		"pathParameters",
		"queryParameters",
		"headerParameters",
		"responseFilter",
		"environmentVariables",
		"gram-request-summary",
	} {
		if _, ok := fields[key]; ok {
			return true
		}
	}

	return false
}

func (tp *ToolProxy) doFunction(
	ctx context.Context,
	logger *slog.Logger,
	w http.ResponseWriter,
	requestBody io.Reader,
	env toolconfig.ToolCallEnv,
	descriptor *ToolDescriptor,
	plan *FunctionToolCallPlan,
	attrs tm.HTTPLogAttributes,
) error {
	span := trace.SpanFromContext(ctx)
	invocationID, err := uuid.NewV7()
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to generate function invocation ID").LogError(ctx, logger)
	}

	projectID, err := uuid.Parse(descriptor.ProjectID)
	if err != nil {
		return oops.E(oops.CodeInvariantViolation, err, "invalid project id received for function tool call").LogError(ctx, logger)
	}
	deploymentID, err := uuid.Parse(descriptor.DeploymentID)
	if err != nil {
		return oops.E(oops.CodeInvariantViolation, err, "invalid deployment id received for function tool call").LogError(ctx, logger)
	}
	functionID, err := uuid.Parse(plan.FunctionID)
	if err != nil {
		return oops.E(oops.CodeInvariantViolation, err, "invalid function id received for function tool call").LogError(ctx, logger)
	}
	accessID, err := uuid.Parse(plan.FunctionsAccessID)
	if err != nil {
		return oops.E(oops.CodeInvariantViolation, err, "invalid function access id received for function tool call").LogError(ctx, logger)
	}

	var input json.RawMessage
	if err := json.NewDecoder(requestBody).Decode(&input); err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to read request body").LogError(ctx, logger)
	}

	payloadEnv := make(map[string]string)

	// Start with system environment variables (uppercase keys)
	for k, v := range env.SystemEnv.All() {
		payloadEnv[strings.ToUpper(k)] = v
	}

	// For each variable required by the function, allow saved config and user config to merge/override
	for key := range plan.Variables {
		if val := env.UserOrSavedGet(key); val != "" {
			payloadEnv[key] = val
		}
	}

	if plan.AuthInput != nil {
		if val := env.UserOrSavedGet(plan.AuthInput.Variable); val != "" {
			payloadEnv[plan.AuthInput.Variable] = val
		}
	}

	setUserEmailEnv(payloadEnv, plan.AuthInput != nil && plan.AuthInput.GramEmail, env.GramEmail)

	// The manifest does not say which declared variables a function requires,
	// so a missing one cannot refuse the call outright. When the function then
	// fails, the missing variables are the cause the caller can act on, not
	// the runner's validation dump.
	missingVariables := missingFunctionVariables(plan.Variables, payloadEnv)

	req, err := tp.functions.ToolCall(ctx, functions.RunnerToolCallRequest{
		RunnerBaseRequest: functions.RunnerBaseRequest{
			InvocationID:      invocationID,
			OrganizationID:    descriptor.OrganizationID,
			OrganizationSlug:  descriptor.OrganizationSlug,
			ProjectID:         projectID,
			ProjectSlug:       descriptor.ProjectSlug,
			DeploymentID:      deploymentID,
			FunctionsID:       functionID,
			FunctionsAccessID: accessID,
			Input:             input,
			Environment:       payloadEnv,
		},
		ToolURN:  descriptor.URN,
		ToolName: descriptor.Name,
		Meta:     toolCallMeta(env.MCPClient),
	})
	// The caller decides how a disabled deployment is reported, so this
	// is returned unlogged with the sentinel still matchable.
	if errors.Is(err, functions.ErrFunctionsDisabled) {
		return oops.E(oops.CodeNotImplemented, err, "%s", functions.ErrFunctionsDisabled.Error())
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to create function tool call request").LogError(ctx, logger)
	}

	var responseStatusCode int
	defer func() {
		rawct := w.Header().Get("content-type")
		ct, _, err := mime.ParseMediaType(rawct)
		if err != nil {
			ct = rawct
		}
		ct = ct[:min(len(ct), 100)]

		logger.InfoContext(ctx, "function tool call",
			attr.SlogHTTPResponseStatusCode(responseStatusCode),
			attr.SlogHTTPRequestMethod(req.Method),
			attr.SlogHTTPResponseHeaderContentType(ct),
		)
		// Record metrics for the tool call, some cardinality is introduced with org and tool name we will keep an eye on it
		tp.metrics.RecordToolCall(ctx, toolCallRecord{
			OrganizationID: descriptor.OrganizationID,
			URN:            descriptor.URN,
			ToolName:       descriptor.URN.Name,
			StatusCode:     responseStatusCode,
			Outcome:        toolCallOutcomeForStatus(responseStatusCode),
		})

		span.SetAttributes(attr.HTTPResponseStatusCode(responseStatusCode))
	}()

	return reverseProxyRequest(ctx, ReverseProxyOptions{
		Logger:                    logger,
		Tracer:                    tp.tracer,
		Writer:                    w,
		Request:                   req,
		URN:                       descriptor.URN.String(),
		Expression:                &FilterRequest{Type: "none", Filter: ""},
		FilterConfig:              DisableResponseFiltering,
		Policy:                    tp.policy,
		ResponseStatusCodeCapture: &responseStatusCode,
		Attributes:                attrs,
		VerifyResponse: func(resp *http.Response) error {
			if resp.Header.Get("Gram-Invoke-ID") != invocationID.String() {
				return fmt.Errorf("failed to verify function invocation ID")
			}
			if resp.StatusCode < http.StatusBadRequest || len(missingVariables) == 0 {
				return nil
			}
			named, err := namesMissingVariable(resp, missingVariables)
			if err != nil {
				return err
			}
			if !named {
				return nil
			}
			responseStatusCode = resp.StatusCode
			return oops.E(oops.CodeFailedPrecondition, nil, "server not configured: missing environment variables %s", strings.Join(missingVariables, ", ")).LogWarn(ctx, logger)
		},
		CheckRedirect:     nil,
		RetryConfig:       functionRunnerRetryConfig(),
		Timeout:           functionRunnerCallTimeout,
		DisableKeepAlives: true,
		ID:                descriptor.ID,
		Name:              descriptor.Name,
		DeploymentID:      descriptor.DeploymentID,
		ProjectID:         descriptor.ProjectID,
		ProjectSlug:       descriptor.ProjectSlug,
		OrganizationID:    descriptor.OrganizationID,
		OrganizationSlug:  descriptor.OrganizationSlug,
	})
}

// maxMissingVariablePeek bounds how much of a failed runner response is read
// for the names of missing variables.
const maxMissingVariablePeek = 64 * 1024

// namesMissingVariable reports whether a failed runner response names one of
// the missing variables, so an unrelated failure keeps the runner's answer.
// The body stays readable from its start.
func namesMissingVariable(resp *http.Response, missing []string) (bool, error) {
	peek, err := io.ReadAll(io.LimitReader(resp.Body, maxMissingVariablePeek))
	if err != nil {
		return false, fmt.Errorf("read function runner response: %w", err)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(peek), resp.Body), resp.Body}
	for _, name := range missing {
		if bytes.Contains(peek, []byte(name)) {
			return true, nil
		}
	}
	return false, nil
}

// missingFunctionVariables lists, sorted, the variables a function declares
// that the environment sent to its runner leaves unset or empty.
func missingFunctionVariables(declared map[string]*functions.ManifestVariableAttributeV0, payloadEnv map[string]string) []string {
	var missing []string
	for key := range declared {
		if payloadEnv[key] == "" {
			missing = append(missing, key)
		}
	}
	slices.Sort(missing)
	return missing
}

// toolCallMeta converts a resolved caller identity into the `_meta` block sent
// to a function runner, or nil when nothing is known about the caller. The
// values are platform-supplied: no user configuration path can reach them.
func toolCallMeta(client toolconfig.MCPClientIdentity) *functions.ToolCallMeta {
	if client.IsZero() {
		return nil
	}

	meta := &functions.ToolCallMeta{
		ClientInfo:    nil,
		OAuthClientID: client.OAuthClientID,
	}
	if client.Name != "" {
		meta.ClientInfo = &functions.MCPClientInfo{
			Name:    client.Name,
			Version: client.Version,
		}
	}

	return meta
}

func (tp *ToolProxy) doHTTP(
	ctx context.Context,
	logger *slog.Logger,
	w http.ResponseWriter,
	requestBody io.Reader,
	env toolconfig.ToolCallEnv,
	descriptor *ToolDescriptor,
	plan *HTTPToolCallPlan,
	attrRecorder tm.HTTPLogAttributes,
) error {
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attr.HTTPRoute(plan.Path), // this is just from the raw OpenAPI spec. It is not a path with any parameters filled in, so not identifiable.
	)
	logger = logger.With(
		attr.SlogHTTPRoute(plan.Path), // this is just from the raw OpenAPI spec. It is not a path with any parameters filled in, so not identifiable.
	)

	// set these values in case we hit an early validation error
	attrRecorder.RecordMethod(plan.Method)
	attrRecorder.RecordRoute(plan.Path)

	// Variable to capture status code for metrics
	var responseStatusCode int
	defer func() {
		logger.InfoContext(ctx, "http tool call",
			attr.SlogHTTPResponseStatusCode(responseStatusCode),
			attr.SlogHTTPRequestMethod(plan.Method),
			attr.SlogHTTPResponseHeaderContentType(plan.RequestContentType.Value),
		)
		// Record metrics for the tool call, some cardinality is introduced with org and tool name we will keep an eye on it
		tp.metrics.RecordToolCall(ctx, toolCallRecord{
			OrganizationID: descriptor.OrganizationID,
			URN:            descriptor.URN,
			ToolName:       descriptor.URN.Name,
			StatusCode:     responseStatusCode,
			Outcome:        toolCallOutcomeForStatus(responseStatusCode),
		})

		span.SetAttributes(attr.HTTPResponseStatusCode(responseStatusCode))
	}()

	bodyBytes, err := io.ReadAll(requestBody)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to read request body").LogError(ctx, logger)
	}

	// json.Number keeps path, query, and header parameters accurate. The body
	// must be a single JSON value whether or not the tool has a schema.
	toolCallBody, err := decodeToolCallBody(bodyBytes)
	if err != nil {
		return oops.E(oops.CodeBadRequest, fmt.Errorf("%w: %w", ErrToolInputRejected, err), "invalid request body").LogError(ctx, logger)
	}

	owned := gatewayOwnedParameters(plan)
	// effectiveSchema is the input schema the call is validated against, with
	// gateway-owned parameters left out.
	effectiveSchema := plan.Schema

	// Gateway-owned header and query parameters are left out of the schema a
	// call is validated against, and out of the arguments validated: the
	// gateway supplies or refuses them, so a call is never asked for them.
	if len(plan.Schema) > 0 {
		schema, err := withoutGatewayOwnedParameters(plan.Schema, owned)
		if err != nil {
			return oops.E(oops.CodeInvalid, err, "tool input schema is invalid; the call is refused").LogError(ctx, logger)
		}
		effectiveSchema = schema
		validationBody, err := withoutGatewayOwnedArguments(bodyBytes, owned)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to prepare tool call for validation").LogError(ctx, logger)
		}

		validatedBody, err := validateAndAttemptHealing(ctx, logger, validationBody, string(schema))
		if errors.Is(err, errToolSchemaInvalid) {
			return oops.E(oops.CodeInvalid, err, "tool input schema is invalid; the call is refused").LogError(ctx, logger)
		}

		// If still invalid after healing attempt, return error
		if err != nil {
			logger.InfoContext(ctx, "tool call request schema failed validation", attr.SlogError(err))
			responseStatusCode = http.StatusBadRequest
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(ToolInputRejectedHeader, "schema")
			w.WriteHeader(http.StatusBadRequest)
			if err := json.NewEncoder(w).Encode(toolcallErrorSchema{
				Error: fmt.Sprintf("The input to the tool is invalid with the attached error. Please review the tool schema closely: %s", err.Error()),
			}); err != nil {
				logger.ErrorContext(ctx, "failed to encode tool call error", attr.SlogError(err))
			}
			return nil
		}

		// The call dispatches the arguments that passed validation: the call as
		// sent without gateway-owned arguments, or its healed form. body keeps
		// its raw bytes unless healing rewrote it.
		validated, err := decodeToolCallBody(validatedBody)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to decode validated tool call").LogError(ctx, logger)
		}
		toolCallBody = validated
	}

	// A tool call's arguments do not set variables: those come from system
	// environment, saved configuration and request headers. The field is still
	// accepted so that a call carrying it keeps working.
	if len(toolCallBody.EnvironmentVariables) > 0 {
		logger.WarnContext(ctx, "environment variables in tool call arguments not used", attr.SlogValueInt(len(toolCallBody.EnvironmentVariables)))
	}

	// Handle path parameters
	requestPath := plan.Path
	if toolCallBody.PathParameters != nil {
		pathParams := make(map[string]string)
		for name, value := range toolCallBody.PathParameters {
			param := plan.PathParams[name]
			var settings *serialization.HTTPParameter
			if param == nil {
				logger.WarnContext(ctx, "no parameter settings found for path parameter", attr.SlogHTTPParamName(name))
			} else {
				settings = &serialization.HTTPParameter{
					Name:            param.Name,
					Style:           param.Style,
					Explode:         param.Explode,
					AllowEmptyValue: param.AllowEmptyValue,
				}
			}
			// style: simple and explode: false is the default serialization for path parameters
			params, err := serialization.ParsePathParameter(ctx, logger, name, reflect.TypeOf(value), reflect.ValueOf(value), settings)
			if err != nil {
				return oops.E(oops.CodeInvalid, err, "invalid path parameter").LogWarn(ctx, logger)
			}
			if params != nil && params[name] != "" {
				pathParams[name] = params[name]
			} else {
				logger.ErrorContext(ctx, "failed to parse path parameter", attr.SlogHTTPParamName(name))
			}
		}

		substitutedPath, subErr := substitutePathParams(requestPath, pathParams)
		if subErr != nil {
			return oops.E(oops.CodeInvalid, subErr, "invalid path parameter").LogWarn(ctx, logger)
		}
		requestPath = substitutedPath
	}

	// Get the server URL from the tool definition
	var serverURL string
	if plan.DefaultServerUrl.Valid {
		serverURL = plan.DefaultServerUrl.Value
	}

	if envServerURL := processServerEnvVars(ctx, logger, plan, env); envServerURL != "" {
		serverURL = envServerURL
	}

	if serverURL == "" {
		logger.ErrorContext(ctx, "no server URL provided for tool", attr.SlogToolName(descriptor.Name))
		return oops.E(oops.CodeInvalid, nil, "no server URL provided for tool").LogError(ctx, logger)
	}

	fullURL, err := joinServerPath(serverURL, requestPath)
	var urlErr *url.Error
	switch {
	case errors.Is(err, errPathOutsideServerBase):
		return oops.E(oops.CodeInvalid, err, "invalid request path").LogWarn(ctx, logger)
	case errors.As(err, &urlErr) && urlErr.Err != nil:
		return oops.E(oops.CodeInvalid, err, "error parsing server url: %s", urlErr.Err.Error()).LogError(ctx, logger)
	case err != nil:
		// we do not want to print the full err here because it may leak the server URL which can contain
		// sensitive information like usernames, passwords, etc.
		return oops.E(oops.CodeInvalid, err, "error parsing server url").LogError(ctx, logger)
	}

	var req *http.Request
	if strings.HasPrefix(plan.RequestContentType.Value, "application/x-www-form-urlencoded") {
		encoded := ""
		if len(toolCallBody.Body) > 0 {
			// Assume toolCallBody.Body is a JSON object (map[string]interface{})
			var formMap map[string]any
			if err := decodeSingleJSONValue(toolCallBody.Body, &formMap); err != nil {
				return oops.E(oops.CodeBadRequest, err, "failed to parse form body").LogError(ctx, logger)
			}
			values := url.Values{}
			for k, v := range formMap {
				formEncodeValue(values, k, v)
			}
			encoded = values.Encode()
		}
		req, err = http.NewRequestWithContext(
			ctx,
			plan.Method,
			fullURL,
			strings.NewReader(encoded),
		)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to build url-encoded request").LogError(ctx, logger)
		}
		req.Header.Set("Content-Type", plan.RequestContentType.Value)
	} else {
		req, err = http.NewRequestWithContext(
			ctx,
			plan.Method,
			fullURL,
			bytes.NewReader(toolCallBody.Body),
		)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to build json request").LogError(ctx, logger)
		}
		if plan.RequestContentType.Value != "" {
			req.Header.Set("Content-Type", plan.RequestContentType.Value)
		}
	}

	// A tool call sets only the query parameters the tool declares, and never
	// one that belongs to the gateway. An object argument may contain only
	// declared members, and every name a parameter serializes to is checked:
	// see declaredQueryObjectMembers and queryWireNameError.
	if toolCallBody.QueryParameters != nil {
		values := url.Values{}
		emittedBy := make(map[string]string)
		schemaRoot := sync.OnceValue(func() map[string]any { return decodeSchemaForMembers(effectiveSchema) })
		for name, value := range toolCallBody.QueryParameters {
			param := plan.QueryParams[name]
			if param == nil {
				logger.WarnContext(ctx, "query parameter not declared by tool, not sent", attr.SlogHTTPParamName(name))
				continue
			}
			if owned.Query(name) {
				logger.WarnContext(ctx, "query parameter reserved for credentials, not sent", attr.SlogHTTPParamName(name))
				continue
			}
			settings := &serialization.HTTPParameter{
				Name:            param.Name,
				Style:           param.Style,
				Explode:         param.Explode,
				AllowEmptyValue: param.AllowEmptyValue,
			}
			// An object argument may contain only the members listed in the
			// plain properties of the parameter in the effective schema.
			if member, found := undeclaredQueryObjectMember(value, declaredQueryObjectMembers(schemaRoot(), name)); found {
				return oops.E(oops.CodeBadRequest, fmt.Errorf("%w: query parameter %q has member %q, which the tool does not declare", ErrToolInputRejected, name, member), "invalid query parameter").LogWarn(ctx, logger)
			}
			// style: form and explode: true with , delimiter is default for query parameters
			params := serialization.ParseQueryParameter(ctx, logger, name, reflect.TypeOf(value), reflect.ValueOf(value), settings)
			if len(params) == 0 {
				logger.ErrorContext(ctx, "failed to parse query parameter", attr.SlogHTTPParamName(name))
				continue
			}
			for wireName, wireValues := range params {
				if wireName != name {
					if err := queryWireNameError(plan, owned, name, wireName, emittedBy); err != nil {
						return oops.E(oops.CodeBadRequest, fmt.Errorf("%w: %w", ErrToolInputRejected, err), "invalid query parameter").LogWarn(ctx, logger)
					}
				}
				emittedBy[wireName] = name
				for _, v := range wireValues {
					values.Add(wireName, v)
				}
			}
		}
		req.URL.RawQuery = values.Encode()
	}

	// Handle header parameters (non security schemes). A tool call sets only
	// the headers the tool declares, and never one that belongs to the
	// gateway: see toolparams.GatewayOwned. Security processing below runs
	// afterwards, so tenant credentials are applied last.
	if toolCallBody.HeaderParameters != nil {
		for name, value := range toolCallBody.HeaderParameters {
			param := plan.HeaderParams[name]
			if param == nil {
				logger.WarnContext(ctx, "header parameter not declared by tool, not sent", attr.SlogHTTPParamName(name))
				continue
			}
			if owned.Header(name) {
				logger.WarnContext(ctx, "header parameter is reserved, not sent", attr.SlogHTTPParamName(name))
				continue
			}
			settings := &serialization.HTTPParameter{
				Name:            param.Name,
				Style:           param.Style,
				Explode:         param.Explode,
				AllowEmptyValue: param.AllowEmptyValue,
			}
			// style: simple and explode: false is the default serialization for headers
			params := serialization.ParsePathAndHeaderParameter(ctx, logger, name, reflect.TypeOf(value), reflect.ValueOf(value), settings)
			if params != nil && params[name] != "" {
				req.Header.Set(name, params[name])
			} else {
				logger.ErrorContext(ctx, "failed to parse header parameter", attr.SlogHTTPParamName(name))
			}
		}
	}

	shouldContinue := processSecurity(ctx, logger, tp.policy, req, w, &responseStatusCode, descriptor, plan, tp.cache, env, serverURL, attrRecorder)
	if !shouldContinue {
		return nil
	}

	req.Header.Set("X-Gram-Proxy", "1")

	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "*/*")
	}

	return reverseProxyRequest(ctx, ReverseProxyOptions{
		Logger:                    logger,
		Tracer:                    tp.tracer,
		Writer:                    w,
		Request:                   req,
		URN:                       descriptor.URN.String(),
		Expression:                toolCallBody.ResponseFilter,
		FilterConfig:              plan.ResponseFilter,
		Policy:                    tp.policy,
		ResponseStatusCodeCapture: &responseStatusCode,
		Attributes:                attrRecorder,
		VerifyResponse: func(resp *http.Response) error {
			// The challenge is kept for classification only; it is not forwarded.
			if env.Credentials != nil {
				env.Credentials.Challenges = resp.Header.Values("WWW-Authenticate")
				env.Credentials.KeepCarried(resp.Request)
			}
			return nil
		},
		CheckRedirect:     checkHTTPToolRedirect,
		RetryConfig:       httpToolRetryConfig(),
		Timeout:           httpToolCallTimeout,
		ID:                descriptor.ID,
		Name:              descriptor.Name,
		DeploymentID:      descriptor.DeploymentID,
		ProjectID:         descriptor.ProjectID,
		ProjectSlug:       descriptor.ProjectSlug,
		OrganizationID:    descriptor.OrganizationID,
		OrganizationSlug:  descriptor.OrganizationSlug,
		DisableKeepAlives: false,
	})
}

type promptGetParams struct {
	Arguments map[string]any `json:"arguments"`
}

func (tp *ToolProxy) doPrompt(ctx context.Context, logger *slog.Logger, w http.ResponseWriter, requestBody io.Reader, env toolconfig.ToolCallEnv, descriptor *ToolDescriptor, plan *PromptToolCallPlan) error {
	span := trace.SpanFromContext(ctx)

	var responseStatusCode int
	defer func() {
		tp.metrics.RecordToolCall(ctx, toolCallRecord{
			OrganizationID: descriptor.OrganizationID,
			URN:            descriptor.URN,
			ToolName:       descriptor.URN.Name,
			StatusCode:     responseStatusCode,
			Outcome:        toolCallOutcomeForStatus(responseStatusCode),
		})

		span.SetAttributes(attr.HTTPResponseStatusCode(responseStatusCode))
	}()

	var params promptGetParams
	if err := json.NewDecoder(requestBody).Decode(&params); err != nil {
		responseStatusCode = http.StatusBadRequest
		return oops.E(oops.CodeBadRequest, err, "failed to parse get prompt request").LogError(ctx, logger)
	}

	promptData, err := templates.RenderTemplate(ctx, logger, plan.Prompt, plan.Kind, plan.Engine, params.Arguments)
	if err != nil {
		responseStatusCode = http.StatusBadRequest
		return oops.E(oops.CodeBadRequest, err, "failed to render template").LogError(ctx, logger)
	}

	responseStatusCode = http.StatusOK
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(responseStatusCode)
	if _, err := w.Write([]byte(promptData)); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to write prompt data").LogError(ctx, logger)
	}

	return nil
}

var (
	errHTTPToolRedirectOrigin = errors.New("tool redirect must stay on the original origin")
	errHTTPToolRedirectLimit  = fmt.Errorf("stopped after %d tool redirects", maxHTTPToolRedirects)
)

func checkHTTPToolRedirect(req *http.Request, via []*http.Request) error {
	origin, originOK := canonicalHTTPToolOrigin(via[0].URL)
	target, targetOK := canonicalHTTPToolOrigin(req.URL)
	// A scheme change includes HTTPS-to-HTTP downgrades. Reject any origin
	// change before net/http can replay a request body. Clear all copied
	// headers because tool credentials can use arbitrary header names.
	if !originOK || !targetOK || origin != target {
		clear(req.Header)
		return errHTTPToolRedirectOrigin
	}
	if len(via) > maxHTTPToolRedirects {
		return errHTTPToolRedirectLimit
	}
	return nil
}

type httpToolOrigin struct {
	scheme string
	host   string
	port   uint16
}

func canonicalHTTPToolOrigin(u *url.URL) (httpToolOrigin, bool) {
	var invalid httpToolOrigin
	var port uint16
	switch u.Scheme {
	case "http":
		port = 80
	case "https":
		port = 443
	default:
		return invalid, false
	}
	if value := u.Port(); value != "" {
		n, err := strconv.ParseUint(value, 10, 16)
		if err != nil {
			return invalid, false
		}
		port = uint16(n)
	}

	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return invalid, false
		}
		host = ip.String()
	} else {
		// Like net/http, apply IDNA Lookup only to non-ASCII hostnames.
		if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) != -1 {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return invalid, false
			}
			host = ascii
		}
		host = strings.ToLower(host)
	}
	if host == "" {
		return invalid, false
	}
	return httpToolOrigin{scheme: u.Scheme, host: host, port: port}, true
}

type ReverseProxyOptions struct {
	Logger                    *slog.Logger
	Tracer                    trace.Tracer
	Writer                    http.ResponseWriter
	Request                   *http.Request
	URN                       string
	Expression                *FilterRequest
	FilterConfig              *ResponseFilter
	Policy                    *guardian.Policy
	ResponseStatusCodeCapture *int
	VerifyResponse            func(*http.Response) error
	CheckRedirect             func(*http.Request, []*http.Request) error
	Attributes                tm.HTTPLogAttributes
	// RetryConfig is the retry policy applied to the proxied request. Callers
	// pass functionRunnerRetryConfig (POST retries on the pre-execution-safe
	// 429/503 set) for function-runner calls and httpToolRetryConfig (GET-only
	// broad preset) for outbound HTTP tool calls.
	RetryConfig retryConfig
	// Timeout bounds the whole request/response (including body read) for a
	// single attempt. It must be set per path: the outbound HTTP-tool path uses
	// a short caller timeout, while the function-runner path must allow up to the
	// runner's full execution budget (5 min, see handle_tool_call.go) plus slack
	// so a legitimately long tool call is not cancelled mid-flight (which would
	// surface as a non-retryable context.DeadlineExceeded).
	Timeout time.Duration
	// DisableKeepAlives turns off HTTP connection reuse for this path. The
	// function-runner path sets this so every attempt dials a fresh connection
	// rather than re-drawing a pooled keep-alive to a Fly machine that may have
	// been idled/suspended out from under us (which surfaces as an instant EOF).
	DisableKeepAlives bool
	// Descriptor fields
	ID               string
	Name             string
	DeploymentID     string
	ProjectID        string
	ProjectSlug      string
	OrganizationID   string
	OrganizationSlug string
}

func reverseProxyRequest(ctx context.Context, opts ReverseProxyOptions) error {
	ctx, span := opts.Tracer.Start(ctx, fmt.Sprintf("gateway_proxy.%s", opts.Name))
	defer span.End()

	attrRecorder := opts.Attributes

	toolInfo := tm.ToolInfo{
		ID:             opts.ID,
		URN:            opts.URN,
		Name:           opts.Name,
		ProjectID:      opts.ProjectID,
		DeploymentID:   opts.DeploymentID,
		OrganizationID: opts.OrganizationID,
		FunctionID:     nil,
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           opts.Policy.Dialer().DialContext,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   runtime.GOMAXPROCS(0) + 1,
		DisableKeepAlives:     opts.DisableKeepAlives,
	}

	var baseTransport http.RoundTripper = transport
	baseTransport = tm.NewToolCallLogRoundTripper(
		baseTransport,
		opts.Logger,
		opts.Tracer,
		toolInfo,
		attrRecorder,
	)

	otelTransport := otelhttp.NewTransport(
		baseTransport,
		otelhttp.WithPropagators(propagation.TraceContext{}),
	)

	client := &http.Client{
		Timeout:       opts.Timeout,
		Transport:     otelTransport,
		CheckRedirect: opts.CheckRedirect,
	}

	executeRequest := func() (*http.Response, error) {
		// Clone the request for each retry attempt
		retryReq := opts.Request.Clone(ctx)

		// Set the fresh body on the cloned request and wrap with counter
		if opts.Request.Body != nil && opts.Request.GetBody != nil {
			freshBody, err := opts.Request.GetBody()
			if err != nil {
				return nil, fmt.Errorf("retry: clone request body: %w", err)
			}

			retryReq.Body = freshBody
		}

		return client.Do(retryReq)
	}
	resp, err := retryWithBackoff(ctx, opts.RetryConfig, executeRequest)
	if err != nil {
		// net/http wraps a redirect refusal with the raw Location, which can
		// contain credentials. Keep only the policy reason for diagnostics.
		switch {
		case errors.Is(err, errHTTPToolRedirectOrigin):
			err = errHTTPToolRedirectOrigin
		case errors.Is(err, errHTTPToolRedirectLimit):
			err = errHTTPToolRedirectLimit
		}
		// The caller answers a call abandoned for shutdown itself, so it is
		// not logged as a gateway failure here. The proxied request did fail,
		// so its span still records the interrupt.
		if shutdowndrain.Interrupted(ctx) {
			span.SetStatus(codes.Error, shutdowndrain.ErrInterrupted.Error())
			captureResponseStatusCode(opts, http.StatusServiceUnavailable)
			return shutdownInterrupt("execute request", err)
		}
		if clientCanceled(ctx) {
			return oops.E(oops.CodeGatewayError, err, "failed to execute request").LogInfo(ctx, opts.Logger)
		}
		span.SetStatus(codes.Error, err.Error())
		return oops.E(oops.CodeGatewayError, err, "failed to execute request").LogError(ctx, opts.Logger)
	}

	defer o11y.LogDefer(ctx, opts.Logger, "failed to close proxied response body", func() error {
		return resp.Body.Close()
	})

	if err := opts.VerifyResponse(resp); err != nil {
		// A verifier that already explains the failure to the caller keeps
		// its own code and message, and the span status its logging chose.
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
			if !shareable.SpanHandled() {
				span.SetStatus(codes.Error, err.Error())
			}
			return shareable
		}
		span.SetStatus(codes.Error, err.Error())
		return oops.E(oops.CodeGatewayError, err, "response verification failed").LogError(ctx, opts.Logger)
	}

	if len(resp.Trailer) > 0 {
		var trailerKeys []string
		for key := range resp.Trailer {
			trailerKeys = append(trailerKeys, key)
		}
		opts.Writer.Header().Set("Trailer", strings.Join(trailerKeys, ", "))
	}

	// We proxy over approved headers
	for key, values := range resp.Header {
		for _, value := range values {
			if slices.Contains(proxiedHeaders, key) {
				opts.Writer.Header().Add(key, value)
			}
		}
	}

	// Copy cookies from response
	for _, cookie := range resp.Cookies() {
		http.SetCookie(opts.Writer, cookie)
	}

	span.SetAttributes(attr.HTTPResponseExternal(true))
	opts.Writer.Header().Set(constants.HeaderProxiedResponse, "1")

	finalStatusCode := resp.StatusCode
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		opts.Writer.WriteHeader(finalStatusCode)

		// Streaming mode: flush after each chunk
		opts.Logger.InfoContext(ctx, "streaming with flush", attr.SlogHTTPResponseHeaderContentType(resp.Header.Get("Content-Type")))

		buf := make([]byte, 32*1024)
		flusher, canFlush := opts.Writer.(http.Flusher)
		var streamedBytes int64
		var streamErr error

		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				streamedBytes += int64(n)
				if _, writeErr := opts.Writer.Write(buf[:n]); writeErr != nil {
					if clientCanceled(ctx) {
						opts.Logger.InfoContext(ctx, "client write failed", attr.SlogError(writeErr))
					} else {
						opts.Logger.ErrorContext(ctx, "client write failed", attr.SlogError(writeErr))
					}
					break
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if err != nil {
				if err != io.EOF {
					streamErr = err
				}
				break
			}
		}

		attrRecorder.RecordResponseBody(streamedBytes)
		if streamErr != nil {
			// A stream cut short by the shutdown drain is an incomplete
			// response, not a result, so the caller must not relay it.
			if shutdowndrain.Interrupted(ctx) {
				span.SetStatus(codes.Error, shutdowndrain.ErrInterrupted.Error())
				captureResponseStatusCode(opts, http.StatusServiceUnavailable)
				return shutdownInterrupt("read upstream stream", streamErr)
			}
			if clientCanceled(ctx) {
				opts.Logger.InfoContext(ctx, "upstream read failed", attr.SlogError(streamErr))
			} else {
				span.SetStatus(codes.Error, streamErr.Error())
				opts.Logger.ErrorContext(ctx, "upstream read failed", attr.SlogError(streamErr))
			}
		}
	} else {
		var body io.Reader = resp.Body

		result := handleResponseFiltering(ctx, opts.Logger, opts.FilterConfig, opts.Expression, resp)
		// The filter reads the whole body and then runs, so a body the
		// shutdown drain cut short, or a filter it stopped, surfaces here
		// rather than in the copy below.
		if result != nil && result.interruptErr != nil {
			span.SetStatus(codes.Error, shutdowndrain.ErrInterrupted.Error())
			captureResponseStatusCode(opts, http.StatusServiceUnavailable)
			return shutdownInterrupt("filter response", result.interruptErr)
		}
		if result != nil {
			opts.Writer.Header().Set("Content-Type", result.contentType)
			opts.Writer.Header().Set(constants.HeaderFilteredResponse, "1")
			span.SetAttributes(attr.HTTPResponseFiltered(true))
			finalStatusCode = result.statusCode
			body = result.resp
		}

		opts.Writer.WriteHeader(finalStatusCode)
		written, err := io.Copy(opts.Writer, body)
		attrRecorder.RecordResponseBody(written)
		if err != nil {
			// A body cut short by the shutdown drain is an incomplete
			// response, not a result, so the caller must not relay it.
			if shutdowndrain.Interrupted(ctx) {
				span.SetStatus(codes.Error, shutdowndrain.ErrInterrupted.Error())
				captureResponseStatusCode(opts, http.StatusServiceUnavailable)
				return shutdownInterrupt("copy response body", err)
			}
			if clientCanceled(ctx) {
				opts.Logger.InfoContext(ctx, "failed to copy response body", attr.SlogError(err))
			} else {
				span.SetStatus(codes.Error, err.Error())
				opts.Logger.ErrorContext(ctx, "failed to copy response body", attr.SlogError(err))
			}
		}
	}

	// Copy trailer values from upstream to client response (respecting allowlist)
	for key, values := range resp.Trailer {
		if !slices.Contains(proxiedHeaders, key) {
			continue
		}
		for _, value := range values {
			opts.Writer.Header().Add(key, value)
		}
	}

	captureResponseStatusCode(opts, finalStatusCode)

	return nil
}

// clientCanceled reports whether the caller abandoned the call under ctx. When
// an MCP client gives up on a slow tool and disconnects, net/http cancels the
// request context, and the proxied request fails with whatever error the
// transport surfaces at that moment: context.Canceled, an HTTP/2 stream
// cancellation, or a broken pipe on the client write. The context is the
// reliable signal, so the error itself is not inspected. Such a failure is not
// a gateway fault: it is logged at info level and does not mark spans as
// errored, like [oops.ShareableError.LogError] but keyed only on the context.
// A deadline, including the
// gateway's own outbound timeout, is not a cancellation and keeps full error
// severity. The shutdown drain also cancels ctx, so callers that treat a
// shutdown differently check [shutdowndrain.Interrupted] first.
func clientCanceled(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}

// captureResponseStatusCode reports statusCode to the caller when it asked
// for the response status.
func captureResponseStatusCode(opts ReverseProxyOptions, statusCode int) {
	if opts.ResponseStatusCodeCapture != nil {
		*opts.ResponseStatusCodeCapture = statusCode
	}
}

func processServerEnvVars(ctx context.Context, logger *slog.Logger, tool *HTTPToolCallPlan, env toolconfig.ToolCallEnv) string {
	if tool.ServerEnvVar == "" {
		return ""
	}

	// Each layer's values stay bound to a server URL from that layer or above
	// it, so a layer that holds any value settles the server URL, with the
	// tool's own as the fallback: system environment first, then saved
	// configuration, and a request-level server URL only when both are empty.
	if envVar := env.SystemEnv.Get(tool.ServerEnvVar); envVar != "" {
		logUnusedServerURL(ctx, logger, tool, env)
		return envVar
	}
	if env.SystemEnv.Len() > 0 {
		logUnusedServerURL(ctx, logger, tool, env)
		return ""
	}
	if envVar := env.SavedConfig.Get(tool.ServerEnvVar); envVar != "" {
		logUnusedServerURL(ctx, logger, tool, env)
		return envVar
	}
	if env.SavedConfig.Len() > 0 {
		logUnusedServerURL(ctx, logger, tool, env)
		return ""
	}

	if envVar := env.UserConfig.Get(tool.ServerEnvVar); envVar != "" {
		if env.Credentials != nil {
			env.Credentials.ServerVariable = tool.ServerEnvVar
		}
		return envVar
	}

	logger.WarnContext(ctx, "provided variables for server not found", attr.SlogEnvVarName(tool.ServerEnvVar))
	return ""
}

// logUnusedServerURL notes a request-level server URL that a configured layer took precedence over.
func logUnusedServerURL(ctx context.Context, logger *slog.Logger, tool *HTTPToolCallPlan, env toolconfig.ToolCallEnv) {
	if env.HasUserValue(tool.ServerEnvVar) {
		logger.WarnContext(ctx, "request server url not used: the server has configured values", attr.SlogEnvVarName(tool.ServerEnvVar))
	}
}

var (
	paramRegex = regexp.MustCompile(`{([^}]+)}`)

	// errInvalidPathParamValue indicates a substituted path parameter is not a
	// safe single path segment.
	errInvalidPathParamValue = errors.New("invalid path parameter value")

	// errPathOutsideServerBase indicates the joined request URL path does not
	// stay within the server base path.
	errPathOutsideServerBase = errors.New("resolved request path outside server base path")
)

func substitutePathParams(pathTemplate string, encodedParams map[string]string) (string, error) {
	if len(encodedParams) == 0 {
		return pathTemplate, nil
	}

	segments := strings.Split(pathTemplate, "/")
	for i, seg := range segments {
		matches := paramRegex.FindAllStringSubmatchIndex(seg, -1)
		if len(matches) == 0 {
			segments[i] = escapePathLiteral(seg)
			continue
		}

		var b strings.Builder
		b.Grow(len(seg))
		last := 0
		for _, loc := range matches {
			b.WriteString(escapePathLiteral(seg[last:loc[0]]))

			match := seg[loc[0]:loc[1]]
			name := seg[loc[2]:loc[3]]
			value, ok := encodedParams[name]
			if !ok {
				b.WriteString(url.PathEscape(match))
				last = loc[1]
				continue
			}

			if strings.ContainsAny(value, `/\?#`) {
				return "", fmt.Errorf("%w: %s", errInvalidPathParamValue, name)
			}
			if err := serialization.ValidatePathSegment(value); err != nil {
				return "", fmt.Errorf("%w: %s: %w", errInvalidPathParamValue, name, err)
			}

			b.WriteString(value)
			last = loc[1]
		}
		b.WriteString(escapePathLiteral(seg[last:]))

		expanded := b.String()
		if err := serialization.ValidatePathSegment(expanded); err != nil {
			return "", fmt.Errorf("%w: %w", errInvalidPathParamValue, err)
		}
		segments[i] = expanded
	}

	return strings.Join(segments, "/"), nil
}

// escapePathLiteral percent-encodes bytes in static OpenAPI path template text
// that are not legal RFC 3986 path characters, while preserving "/", RFC 3986
// path delimiters (such as parentheses), and existing valid "%XX" escapes so
// url.JoinPath retains RawPath escapes from substituted parameters.
func escapePathLiteral(s string) string {
	const upperHex = "0123456789ABCDEF"

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			b.WriteString(s[i : i+3])
			i += 2
			continue
		}
		if isValidRFC3986PathByte(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHex[c>>4])
		b.WriteByte(upperHex[c&0x0f])
	}
	return b.String()
}

func isValidRFC3986PathByte(c byte) bool {
	if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') {
		return true
	}
	switch c {
	case '-', '.', '_', '~',
		'!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=',
		':', '@', '/':
		return true
	default:
		return false
	}
}

func isHexDigit(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func joinServerPath(serverURL, requestPath string) (string, error) {
	baseURL, err := url.Parse(serverURL)
	if err != nil {
		return "", fmt.Errorf("parse server url: %w", err)
	}

	fullURL, err := url.JoinPath(serverURL, escapePathLiteral(requestPath))
	if err != nil {
		return "", fmt.Errorf("join server url path: %w", err)
	}

	joinedURL, err := url.Parse(fullURL)
	if err != nil {
		return "", fmt.Errorf("parse joined server url: %w", err)
	}

	if joinedURL.Scheme != baseURL.Scheme ||
		joinedURL.Host != baseURL.Host ||
		joinedURL.RawQuery != baseURL.RawQuery ||
		joinedURL.Fragment != baseURL.Fragment ||
		!pathWithinBase(baseURL.Path, joinedURL.Path) ||
		!pathWithinBase(baseURL.EscapedPath(), joinedURL.EscapedPath()) {
		return "", errPathOutsideServerBase
	}

	return fullURL, nil
}

func pathWithinBase(basePath, targetPath string) bool {
	cleanBase := path.Clean("/" + basePath)
	cleanTarget := path.Clean("/" + targetPath)
	if cleanBase == "/" {
		return strings.HasPrefix(cleanTarget, "/")
	}
	return cleanTarget == cleanBase || strings.HasPrefix(cleanTarget, cleanBase+"/")
}

// encodeValue recursively encodes a value into URL form format, specifically handling deep objects
func formEncodeValue(values url.Values, key string, value any) {
	switch v := value.(type) {
	case []any:
		// Handle arrays: key[0]=val1&key[1]=val2
		for i, item := range v {
			indexKey := fmt.Sprintf("%s[%d]", key, i)
			formEncodeValue(values, indexKey, item)
		}
	case map[string]any:
		// Handle objects: key[field]=value
		for k, val := range v {
			objKey := fmt.Sprintf("%s[%s]", key, k)
			formEncodeValue(values, objKey, val)
		}
	default:
		// Handle primitives
		values.Set(key, fmt.Sprintf("%v", value))
	}
}

// setUserEmailEnv sets the user email variables in payloadEnv to email when
// enabled and email is known. They are platform-controlled, so any
// user-supplied values are removed first.
func setUserEmailEnv(payloadEnv map[string]string, enabled bool, email string) {
	for _, name := range []string{userEmailEnvVar, legacyUserEmailEnvVar} {
		delete(payloadEnv, name)
		if enabled && email != "" {
			payloadEnv[name] = email
		}
	}
}
