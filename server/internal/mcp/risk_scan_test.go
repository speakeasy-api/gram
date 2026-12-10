package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	assetsrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpfeedback"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/message"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	templatesrepo "github.com/speakeasy-api/gram/server/internal/templates/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func scanAttributes(recorder *tracetest.SpanRecorder, surface string) []map[attribute.Key]string {
	var events []map[attribute.Key]string
	for _, span := range recorder.Ended() {
		if span.Name() != "mcp.risk.scan" {
			continue
		}
		attrs := make(map[attribute.Key]string)
		for _, kv := range span.Attributes() {
			attrs[kv.Key] = kv.Value.Emit()
		}
		if attrs["gram.mcp.risk.scan.surface"] == surface {
			events = append(events, attrs)
		}
	}
	return events
}

type hostedPolicyLookup struct {
	policy         policycore.Policy
	scopedServerID uuid.UUID
}

func (l hostedPolicyLookup) ListEnabledForMCP(_ context.Context, _ string, _ uuid.UUID, target policycore.MCPTarget) ([]policycore.Policy, error) {
	if target.ServerID != l.scopedServerID {
		return []policycore.Policy{}, nil
	}
	return []policycore.Policy{l.policy}, nil
}

type hostedPolicyDetector struct{}

func (hostedPolicyDetector) ScanMCPPolicy(context.Context, policycore.Policy, risk.MCPScanRequest) ([]scanners.Finding, error) {
	return []scanners.Finding{{RuleID: "hosted.block", Description: "Blocked hosted input", Tags: []string{}, Source: "gitleaks", Confidence: 1}}, nil
}

type hostedPolicyListLookup struct {
	policies       []policycore.Policy
	scopedServerID uuid.UUID
}

func (l hostedPolicyListLookup) ListEnabledForMCP(_ context.Context, _ string, _ uuid.UUID, target policycore.MCPTarget) ([]policycore.Policy, error) {
	if target.ServerID != l.scopedServerID {
		return nil, nil
	}
	return l.policies, nil
}

type hostedResponsePolicyDetector struct{}

func (hostedResponsePolicyDetector) ScanMCPPolicy(_ context.Context, _ policycore.Policy, request risk.MCPScanRequest) ([]scanners.Finding, error) {
	if request.MessageType != message.ToolResponse || !strings.Contains(request.Text, "person@example.com") {
		return nil, nil
	}
	return []scanners.Finding{{
		RuleID: "pii.email", Description: "Email detected", Match: "person@example.com",
		StartPos: 0, EndPos: 18, Tags: []string{}, Source: "presidio", Confidence: 1,
	}}, nil
}

type hostedFindingChannel chan *riskv1.Finding

func (p hostedFindingChannel) Publish(_ context.Context, finding *riskv1.Finding, _ ...gcp.PublishOption) gcp.PublishResult {
	p <- finding
	return gcp.NewSuccessPublishResult()
}

func (hostedFindingChannel) Stop(context.Context) error { return nil }

func TestRiskScan_ProxiedMetaMember(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	slug := "scan-meta-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, authCtx.ActiveOrganizationID, slug, issuerID)
	upstream := newRecordingUpstream(t, "ping")
	memberID := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Scan member", "scan-member", 0, upstream.url)
	subject := createTestUser(t, ctx, ti, "scan-user-"+uuid.NewString())
	bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject)

	rpc := executeMetaTool(t, ti, slug, bearer, "scan-member--ping")
	text, isError := metaToolResultText(t, rpc)
	require.False(t, isError)
	require.Equal(t, "pong from ping", text)
	upstream.requireToolCallAuth(t, "")

	scanCount := 0
	for _, span := range recorder.Ended() {
		if span.Name() == "mcp.risk.scan" {
			scanCount++
		}
	}
	require.Equal(t, 2, scanCount, "proxied members must evaluate request and response at the remote seam")
	remoteEvents := scanAttributes(recorder, mcpriskscan.SurfaceRemoteMCP)
	require.Len(t, remoteEvents, 2)
	require.Equal(t, memberID.String(), remoteEvents[0][attr.McpServerIDKey])
	require.Equal(t, "ping", remoteEvents[0][attr.ToolNameKey])
	require.Equal(t, mcpriskscan.MethodToolsCall, remoteEvents[0]["gram.mcp.risk.scan.method"])
	require.Equal(t, meta.ID.String(), remoteEvents[0]["gram.mcp.risk.scan.meta_mcp_server_id"])
	require.Equal(t, mcpriskscan.PhaseResponse, remoteEvents[1]["gram.mcp.risk.scan.phase"])
	require.Equal(t, remoteEvents[0]["gram.mcp.risk.scan.execution_id"], remoteEvents[1]["gram.mcp.risk.scan.execution_id"])
}

func TestRiskScan_PromptRetrieval(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	scanner := consumeRiskScanPayloads(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := "scan-prompt-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	server := createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "public", uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.Nil)
	_, err := templatesrepo.New(ti.conn).CreateTemplate(ctx, templatesrepo.CreateTemplateParams{
		ProjectID: *authCtx.ProjectID,
		ToolUrn:   urn.NewTool(urn.ToolKindPrompt, "prompt", "scan-greeting"),
		Name:      "scan-greeting", Prompt: "Hello {{name}}",
		Description: conv.ToPGText("Greeting"),
		Arguments:   []byte(`{"type":"object","properties":{"name":{"type":"string"}}}`),
		Engine:      conv.ToPGText("mustache"), Kind: conv.ToPGText("prompt"),
		ToolsHint: nil, ToolUrnsHint: nil,
	})
	require.NoError(t, err)

	body := makeMetaRPCBody(t, "prompts/get", map[string]any{
		"name": "scan-greeting", "arguments": map[string]any{"name": "reader"},
	})
	response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code)
	rpc := decodeRPCResponse(t, response)
	var result struct {
		Description string `json:"description"`
		Messages    []struct {
			Role    string `json:"role"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(rpc["result"], &result))
	require.Equal(t, "Greeting", result.Description)
	require.Len(t, result.Messages, 1)
	require.Equal(t, "user", result.Messages[0].Role)
	require.Equal(t, "text", result.Messages[0].Content.Type)
	require.Equal(t, "Hello reader", result.Messages[0].Content.Text)
	require.Len(t, scanner.payloads, 1)
	require.JSONEq(t, `{"name":"reader"}`, string(scanner.payloads[0]))

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 1)
	require.Equal(t, server.ID.String(), events[0][attr.McpServerIDKey])
	require.Empty(t, events[0][attr.ToolNameKey])
	require.Equal(t, mcpriskscan.MethodPromptsGet, events[0]["gram.mcp.risk.scan.method"])
	require.Equal(t, "scan-greeting", events[0]["gram.mcp.risk.scan.prompt_name"])
	require.Equal(t, mcpriskscan.PhaseRequest, events[0]["gram.mcp.risk.scan.phase"])
	require.Equal(t, "false", events[0]["gram.mcp.risk.scan.identity_stamped"])
}

type consumingRiskScan struct {
	t        *testing.T
	payloads [][]byte
	events   []mcpriskscan.Event
}

func (s *consumingRiskScan) Observe(_ context.Context, subject mcpriskscan.Subject) {
	payload := bytes.Clone(subject.Payload.Bytes())
	s.payloads = append(s.payloads, payload)
	s.events = append(s.events, subject.Event)
}

func consumeRiskScanPayloads(t *testing.T, ti *testInstance) *consumingRiskScan {
	t.Helper()
	scanner := &consumingRiskScan{t: t, payloads: nil, events: nil}
	noop := mcpriskscan.NewNoop(ti.tracerProvider, testenv.NewMeterProvider(t), ti.logger)
	ti.service.SetRiskScanEvaluator(mcpriskscan.PrependObserver(scanner, noop))
	return scanner
}

func TestRiskScan_HostedHTTPPreservesPayloadAndErrorResult(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	scanner := consumeRiskScanPayloads(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := "scan-http-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	server := createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "public", uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "scan_http")

	upstreamBodies := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		upstreamBodies <- string(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"rejected","detail":"preserve this body"}`))
	}))
	t.Cleanup(upstream.Close)
	arguments := json.RawMessage(`{"body":{"message":"payload survives observation","number":9007199254740993}}`)
	body := makeMetaRPCBody(t, "tools/call", map[string]any{"name": "scan_http", "arguments": arguments})
	response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", map[string]string{"Mcp-Test-Server-Url": upstream.URL})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	text, isError := metaToolResultText(t, decodeRPCResponse(t, response))
	require.True(t, isError)
	require.JSONEq(t, `{"error":"rejected","detail":"preserve this body"}`, text)
	require.JSONEq(t, `{"message":"payload survives observation","number":9007199254740993}`, <-upstreamBodies)
	require.Len(t, scanner.payloads, 2)
	require.Equal(t, string(arguments), string(scanner.payloads[0]))
	responseParts := bytes.Split(scanner.payloads[1], []byte{'\n'})
	require.Len(t, responseParts, 2)
	require.JSONEq(t, `{"error":"rejected","detail":"preserve this body"}`, string(responseParts[0]))
	require.JSONEq(t, `{"error":"rejected","detail":"preserve this body"}`, string(responseParts[1]))
	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Equal(t, authCtx.ActiveOrganizationID, events[0][attr.OrganizationIDKey])
	require.Equal(t, authCtx.ProjectID.String(), events[0][attr.ProjectIDKey])
	require.Equal(t, server.ID.String(), events[0][attr.McpServerIDKey])
	require.Equal(t, toolset.ID.String(), events[0][attr.ToolsetIDKey])
	require.Equal(t, "scan_http", events[0][attr.ToolNameKey])
	require.Equal(t, mcpriskscan.MethodToolsCall, events[0]["gram.mcp.risk.scan.method"])
	require.Equal(t, mcpriskscan.PhaseRequest, events[0]["gram.mcp.risk.scan.phase"])
	require.Equal(t, mcpriskscan.PhaseResponse, events[1]["gram.mcp.risk.scan.phase"])
	require.Equal(t, events[0]["gram.mcp.risk.scan.execution_id"], events[1]["gram.mcp.risk.scan.execution_id"])
}

func TestRiskScan_LegacyToolsetRouteResolvesWrapperServer(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "scan-legacy-" + uuid.NewString()[:8]
	toolset := createUnhostedToolset(t, ctx, ti, authCtx, slug)
	server := createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "public", uuid.NullUUID{}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "legacy_scan")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	_, err := ti.service.HandleToolsCall(ctx, &mcp.McpInputs{
		ProjectID:       *authCtx.ProjectID,
		Toolset:         toolset.Slug,
		McpEnvVariables: map[string]string{"TEST_SERVER_URL": upstream.URL},
		Mode:            mcp.ToolModeStatic,
	}, "legacy_scan", json.RawMessage(`{}`))
	require.NoError(t, err)

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Equal(t, server.ID.String(), events[0][attr.McpServerIDKey])
	require.Equal(t, toolset.ID.String(), events[0][attr.ToolsetIDKey])
}

func TestRiskScan_LegacyToolsetRouteSkipsDisabledWrapperServer(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "scan-legacy-disabled-" + uuid.NewString()[:8]
	toolset := createUnhostedToolset(t, ctx, ti, authCtx, slug)
	createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "disabled", uuid.NullUUID{}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "legacy_scan_disabled")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	_, err := ti.service.HandleToolsCall(ctx, &mcp.McpInputs{
		ProjectID:       *authCtx.ProjectID,
		Toolset:         toolset.Slug,
		McpEnvVariables: map[string]string{"TEST_SERVER_URL": upstream.URL},
		Mode:            mcp.ToolModeStatic,
	}, "legacy_scan_disabled", json.RawMessage(`{}`))
	require.NoError(t, err)

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Empty(t, events[0][attr.McpServerIDKey])
	require.Equal(t, toolset.ID.String(), events[0][attr.ToolsetIDKey])
}

func TestRiskScan_LegacyToolsetRouteLeavesAmbiguousWrapperUnattributed(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "scan-legacy-ambiguous-" + uuid.NewString()[:8]
	toolset := createUnhostedToolset(t, ctx, ti, authCtx, slug)
	createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug+"-one", "public", uuid.NullUUID{}, uuid.Nil)
	createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug+"-two", "public", uuid.NullUUID{}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "legacy_scan_ambiguous")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	_, err := ti.service.HandleToolsCall(ctx, &mcp.McpInputs{
		ProjectID:       *authCtx.ProjectID,
		Toolset:         toolset.Slug,
		McpEnvVariables: map[string]string{"TEST_SERVER_URL": upstream.URL},
		Mode:            mcp.ToolModeStatic,
	}, "legacy_scan_ambiguous", json.RawMessage(`{}`))
	require.NoError(t, err, "an ambiguous wrapper must not fail the call")

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Empty(t, events[0][attr.McpServerIDKey])
}

func TestRiskScan_LegacyToolsetRouteResolvesCanonicalWrapperOverOtherServers(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "scan-legacy-canonical-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug+"-member", "public", uuid.NullUUID{}, uuid.Nil)
	canonical := exposeCanonicalWrapper(t, ctx, ti, toolset.ProjectID, toolset.ID, slug+"-canonical", "public")
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "legacy_scan_canonical")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	_, err := ti.service.HandleToolsCall(ctx, &mcp.McpInputs{
		ProjectID:       *authCtx.ProjectID,
		Toolset:         toolset.Slug,
		McpEnvVariables: map[string]string{"TEST_SERVER_URL": upstream.URL},
		Mode:            mcp.ToolModeStatic,
	}, "legacy_scan_canonical", json.RawMessage(`{}`))
	require.NoError(t, err)

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Equal(t, canonical.ID.String(), events[0][attr.McpServerIDKey])
}

func TestRiskScan_HostedScopedBlockPolicyOnlyStopsMatchingServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := "scan-block-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	scopedServer := createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "public", uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "scan_block")
	evaluator := mcpriskscan.NewPolicyEvaluator(
		ti.logger,
		ti.tracerProvider,
		testenv.NewMeterProvider(t),
		hostedPolicyLookup{
			policy: policycore.Policy{
				ID:             uuid.New(),
				ProjectID:      *authCtx.ProjectID,
				OrganizationID: authCtx.ActiveOrganizationID,
				Name:           "Hosted policy",
				Action:         "block",
			},
			scopedServerID: scopedServer.ID,
		},
		hostedPolicyDetector{},
		gcp.NewNoopPublisher[*riskv1.Finding](),
		mcpriskscan.DefaultPolicyConfig,
	)
	ti.service.SetRiskScanEvaluator(evaluator)
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name": "scan_block", "arguments": map[string]any{"body": map[string]any{"message": "blocked"}},
	})

	response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", map[string]string{"Mcp-Test-Server-Url": upstream.URL})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code)
	rpc := decodeRPCResponse(t, response)
	var rejected struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rpc["error"], &rejected))
	require.Equal(t, int(oops.MCPCodeForbidden), rejected.Code)
	require.Contains(t, rejected.Message, "Hosted policy")
	require.Zero(t, upstreamCalls.Load())

	otherSlug := "scan-pass-" + uuid.NewString()[:8]
	otherToolset := createPublicMCPToolset(t, ctx, ti, authCtx, otherSlug)
	createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, otherToolset.ID, otherSlug, "public", uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.Nil)
	addHTTPTools(t, ctx, ti, otherToolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "scan_block")
	response, err = servePublicHTTP(t, t.Context(), ti, otherSlug, body, "", map[string]string{"Mcp-Test-Server-Url": upstream.URL})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code)
	rpc = decodeRPCResponse(t, response)
	require.Empty(t, rpc["error"])
	require.Equal(t, int32(1), upstreamCalls.Load())
}

func TestRiskScan_HostedHTTPResponsePolicies(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := "scan-response-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	server := createToolsetMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, slug, "public", uuid.NullUUID{}, uuid.Nil)
	addHTTPTools(t, ctx, ti, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "scan_response")

	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "person@example.com")
	}))
	t.Cleanup(upstream.Close)
	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name": "scan_response", "arguments": map[string]any{"body": map[string]any{"message": "allowed"}},
	})
	invoke := func() map[string]json.RawMessage {
		response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", map[string]string{"Mcp-Test-Server-Url": upstream.URL})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.Code)
		return decodeRPCResponse(t, response)
	}
	newEvaluator := func(policies []policycore.Policy, publisher gcp.Publisher[*riskv1.Finding]) *mcpriskscan.Evaluator {
		return mcpriskscan.NewPolicyEvaluator(
			ti.logger,
			ti.tracerProvider,
			testenv.NewMeterProvider(t),
			hostedPolicyListLookup{policies: policies, scopedServerID: server.ID},
			hostedResponsePolicyDetector{},
			publisher,
			mcpriskscan.DefaultPolicyConfig,
		)
	}

	ti.service.SetRiskScanEvaluator(newEvaluator(nil, gcp.NewNoopPublisher[*riskv1.Finding]()))
	text, isError := metaToolResultText(t, invoke())
	require.False(t, isError)
	require.Equal(t, "person@example.com", text)

	flagFindings := make(hostedFindingChannel, 1)
	ti.service.SetRiskScanEvaluator(newEvaluator([]policycore.Policy{{
		ID: uuid.New(), ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
		Name: "Response PII", Action: "flag",
	}}, flagFindings))
	text, isError = metaToolResultText(t, invoke())
	require.False(t, isError)
	require.Equal(t, "person@example.com", text)
	select {
	case finding := <-flagFindings:
		require.Equal(t, riskv1.Finding_ENFORCEMENT_OUTCOME_LOGGED, finding.GetEnforcementOutcome())
		require.Equal(t, mcpriskscan.PhaseResponse, finding.GetExecution().GetPhase())
	case <-time.After(time.Second):
		t.Fatal("response flag finding was not published")
	}

	userMessage := "Remove personal data before continuing."
	blockFindings := make(hostedFindingChannel, 1)
	ti.service.SetRiskScanEvaluator(newEvaluator([]policycore.Policy{{
		ID: uuid.New(), ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
		Name: "Response PII", Action: "block", UserMessage: &userMessage,
	}}, blockFindings))
	rpc := invoke()
	var rejected struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rpc["error"], &rejected))
	require.Equal(t, int(oops.MCPCodeForbidden), rejected.Code)
	require.Equal(t, userMessage, rejected.Message)
	require.NotContains(t, string(rpc["error"]), "person@example.com")
	select {
	case finding := <-blockFindings:
		require.Equal(t, riskv1.Finding_ENFORCEMENT_OUTCOME_WITHHELD, finding.GetEnforcementOutcome())
		require.Equal(t, mcpriskscan.PhaseResponse, finding.GetExecution().GetPhase())
	case <-time.After(time.Second):
		t.Fatal("withheld response finding was not published")
	}
	require.Equal(t, int32(3), upstreamCalls.Load())
}

func TestRiskScan_PromptAsToolPreservesRendering(t *testing.T) {
	t.Parallel()
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t)
	scanner := consumeRiskScanPayloads(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := "scan-template-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	toolURN := urn.NewTool(urn.ToolKindPrompt, "prompt", "scan-template")
	_, err := templatesrepo.New(ti.conn).CreateTemplate(ctx, templatesrepo.CreateTemplateParams{
		ProjectID: *authCtx.ProjectID, ToolUrn: toolURN,
		Name: "scan-template", Prompt: "Hello {{name}}",
		Description: conv.ToPGText("Greeting"),
		Arguments:   []byte(`{"type":"object","properties":{"arguments":{"type":"object","properties":{"name":{"type":"string"}}}}}`),
		Engine:      conv.ToPGText("mustache"), Kind: conv.ToPGText("prompt"),
		ToolsHint: nil, ToolUrnsHint: nil,
	})
	require.NoError(t, err)
	_, err = toolsetsrepo.New(ti.conn).CreateToolsetVersion(ctx, toolsetsrepo.CreateToolsetVersionParams{
		ToolsetID: toolset.ID, Version: 1, ToolUrns: []urn.Tool{toolURN},
		ResourceUrns: []urn.Resource{}, PredecessorID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)
	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name": "scan-template", "arguments": map[string]any{"arguments": map[string]any{"name": "reader"}},
	})
	response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	text, isError := metaToolResultText(t, decodeRPCResponse(t, response))
	require.False(t, isError)
	require.Equal(t, "Hello reader", text)
	require.Len(t, scanner.payloads, 1)
	require.JSONEq(t, `{"arguments":{"name":"reader"}}`, string(scanner.payloads[0]))

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 1)
	require.Equal(t, "scan-template", events[0][attr.ToolNameKey])
	require.Empty(t, events[0]["gram.mcp.risk.scan.prompt_name"])
	require.Equal(t, mcpriskscan.MethodToolsCall, events[0]["gram.mcp.risk.scan.method"])
	require.Equal(t, mcpriskscan.PhaseRequest, events[0]["gram.mcp.risk.scan.phase"])
}

type riskScanResourceCaller struct {
	functions.ToolCaller
	url string
}

func (c *riskScanResourceCaller) ReadResource(ctx context.Context, input functions.RunnerResourceReadRequest) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(input.Input))
	if err != nil {
		return nil, fmt.Errorf("create resource request: %w", err)
	}
	req.Header.Set("Gram-Invoke-ID", input.InvocationID.String())
	return req, nil
}

func TestRiskScan_ResourceReadKeepsIdentityAndSyntheticBody(t *testing.T) {
	t.Parallel()
	upstreamBodies := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		upstreamBodies <- string(body)
		w.Header().Set("Gram-Invoke-ID", r.Header.Get("Gram-Invoke-ID"))
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("resource contents"))
	}))
	t.Cleanup(upstream.Close)
	caller := &riskScanResourceCaller{ToolCaller: nil, url: upstream.URL}
	ctx, ti, recorder := newTestMCPServiceWithScanSpans(t, caller)
	scanner := consumeRiskScanPayloads(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID
	slug := "scan-resource-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	server := exposeCanonicalWrapper(t, ctx, ti, toolset.ProjectID, toolset.ID, slug, "public")
	deployments := deploymentsrepo.New(ti.conn)
	deploymentID, err := deployments.InsertDeployment(ctx, deploymentsrepo.InsertDeploymentParams{
		ProjectID: projectID, OrganizationID: authCtx.ActiveOrganizationID,
		UserID: authCtx.UserID, IdempotencyKey: uuid.NewString(),
	})
	require.NoError(t, err)
	err = deployments.CreateDeploymentStatus(ctx, deploymentsrepo.CreateDeploymentStatusParams{
		DeploymentID: deploymentID, Status: "completed",
	})
	require.NoError(t, err)
	asset, err := assetsrepo.New(ti.conn).CreateAsset(ctx, assetsrepo.CreateAssetParams{
		Name: "scan-resource.zip", Url: "file://scan-resource.zip", ProjectID: projectID,
		OrganizationID: authCtx.ActiveOrganizationID, Sha256: conv.ToPGText("scan-resource-asset"),
		Kind: "functions", ContentType: "application/zip", ContentLength: 1,
	})
	require.NoError(t, err)
	function, err := deployments.UpsertDeploymentFunctionsAsset(ctx, deploymentsrepo.UpsertDeploymentFunctionsAssetParams{
		DeploymentID: deploymentID, AssetID: asset.ID, Name: "scan-resource", Slug: "scan-resource",
		Runtime: string(functions.RuntimeNodeJS22), MemoryMib: pgtype.Int4{Int32: 128, Valid: true},
		Scale: pgtype.Int4{Int32: 1, Valid: true},
	})
	require.NoError(t, err)
	_, err = testrepo.New(ti.conn).CreateFunctionsAccessFixture(ctx, testrepo.CreateFunctionsAccessFixtureParams{
		ProjectID: projectID, DeploymentID: deploymentID, FunctionID: function.ID,
		EncryptionKey: conv.NewSecret([]byte("unused-runner-key")), BearerFormat: conv.ToPGText("v1"),
	})
	require.NoError(t, err)
	resourceURI := "gram://scan/resource"
	resourceURN := urn.NewResource(urn.ResourceKindFunction, "scan-resource", resourceURI)
	_, err = deployments.CreateFunctionsResource(ctx, deploymentsrepo.CreateFunctionsResourceParams{
		DeploymentID: deploymentID, FunctionID: function.ID, ResourceUrn: resourceURN,
		ProjectID: projectID, Runtime: string(functions.RuntimeNodeJS22),
		Name: "scan-resource", Description: "Scan resource", Uri: resourceURI,
		Title: conv.ToPGText("Scan resource"), MimeType: conv.ToPGText("text/plain"),
		Variables: []byte(`{}`), Meta: []byte(`{}`),
	})
	require.NoError(t, err)
	_, err = toolsetsrepo.New(ti.conn).CreateToolsetVersion(ctx, toolsetsrepo.CreateToolsetVersionParams{
		ToolsetID: toolset.ID, Version: 1, ToolUrns: []urn.Tool{}, ResourceUrns: []urn.Resource{resourceURN},
		PredecessorID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)

	body := makeMetaRPCBody(t, "resources/read", map[string]any{"uri": resourceURI})
	response, err := servePublicHTTP(t, t.Context(), ti, slug, body, "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	rpc := decodeRPCResponse(t, response)
	require.NotContains(t, rpc, "error")
	var result struct {
		Contents []struct {
			URI      string `json:"uri"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
		} `json:"contents"`
	}
	require.NoError(t, json.Unmarshal(rpc["result"], &result))
	require.Len(t, result.Contents, 1)
	require.Equal(t, resourceURI, result.Contents[0].URI)
	require.Equal(t, "resource contents", result.Contents[0].Text)
	require.Equal(t, "text/plain", result.Contents[0].MimeType)
	require.Equal(t, "{}", <-upstreamBodies)
	require.Len(t, scanner.payloads, 2)
	require.Nil(t, scanner.payloads[0], "the synthetic execution body is not caller input")
	require.Equal(t, "resource contents", string(scanner.payloads[1]))

	events := scanAttributes(recorder, mcpriskscan.SurfaceHostedMCP)
	require.Len(t, events, 2)
	require.Equal(t, authCtx.ActiveOrganizationID, events[0][attr.OrganizationIDKey])
	require.Equal(t, projectID.String(), events[0][attr.ProjectIDKey])
	require.Equal(t, server.ID.String(), events[0][attr.McpServerIDKey])
	require.Equal(t, toolset.ID.String(), events[0][attr.ToolsetIDKey])
	require.Equal(t, resourceURI, events[0][attr.ResourceURIKey])
	require.Empty(t, events[0][attr.ToolNameKey])
	require.Empty(t, events[0]["gram.mcp.risk.scan.prompt_name"])
	require.Equal(t, mcpriskscan.MethodResourcesRead, events[0]["gram.mcp.risk.scan.method"])
	require.Equal(t, mcpriskscan.PhaseRequest, events[0]["gram.mcp.risk.scan.phase"])
	require.Equal(t, mcpriskscan.PhaseResponse, events[1]["gram.mcp.risk.scan.phase"])

	requireHostedAttributionRow(t, telemetry.EventSourceResourceRead, server.ID, mcpEndpointIDForServer(t, ctx, ti, projectID, server.ID))
}

// A feedback report is screened like any other call's arguments, so a block
// policy on the server stops it before it is recorded.
func TestRiskScan_HostedBlockPolicyStopsAFeedbackReport(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	serveFeedback(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "scan-feedback-"+uuid.NewString()[:8])
	setFeedbackTool(t, ctx, ti, toolset.ID, true, "")
	ti.service.SetRiskScanEvaluator(mcpriskscan.NewPolicyEvaluator(
		ti.logger,
		ti.tracerProvider,
		testenv.NewMeterProvider(t),
		hostedPolicyLookup{
			policy: policycore.Policy{
				ID:             uuid.New(),
				ProjectID:      *authCtx.ProjectID,
				OrganizationID: authCtx.ActiveOrganizationID,
				Name:           "Hosted policy",
				Action:         "block",
			},
			scopedServerID: toolset.ID,
		},
		hostedPolicyDetector{},
		gcp.NewNoopPublisher[*riskv1.Finding](),
		mcpriskscan.DefaultPolicyConfig,
	))

	response, err := servePublicHTTP(t, t.Context(), ti, toolset.McpSlug.String, feedbackCallBody(t, mcpfeedback.DefaultToolName, map[string]any{"content": "my key is sk-live-123"}), "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code)
	rpc := decodeRPCResponse(t, response)
	var rejected struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rpc["error"], &rejected), response.Body.String())
	require.Equal(t, int(oops.MCPCodeForbidden), rejected.Code)
	require.Contains(t, rejected.Message, "Hosted policy")
	require.Empty(t, storedFeedback(t, ctx, ti, toolset.ID))
}
