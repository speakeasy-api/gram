package customruleanalyzer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/scanners"
)

// Source is the detection source stamped on every Finding this analyzer emits.
// It matches the in-process custom-rule scan's source so downstream consumers
// treat async and in-process custom findings identically.
const Source = "custom"

// Handler consumes CustomRulesAnalysis scan requests, loads the project's
// selected custom (CEL) detection rules from the read replica, evaluates them
// over the message, and publishes a Finding per match into the shared Finding
// topic. It is the async counterpart to the in-process custom-rule scan in the
// risk_analysis activity: nothing consumes the findings differently yet — the
// flow exercises the async pipeline end to end, like the gitleaks analyzer.
type Handler struct {
	logger       *slog.Logger
	findingsPub  gcp.Publisher[*riskv1.Finding]
	scanner      *Scanner
	riskRecorder *metering.RiskRecorder
}

// NewHandler builds a custom-rules subscription handler from a logger, the
// scanner that loads and evaluates rules (see NewScanner), and the publisher for
// the shared Finding topic.
func NewHandler(logger *slog.Logger, scanner *Scanner, findingsPub gcp.Publisher[*riskv1.Finding], riskRecorder *metering.RiskRecorder) *Handler {
	return &Handler{
		logger:       logger.With(attr.SlogComponent("custom-rules-analyzer")),
		findingsPub:  findingsPub,
		scanner:      scanner,
		riskRecorder: riskRecorder,
	}
}

// Handle scans the request against its selected custom rules and publishes one
// Finding per matched span. Errors are classified so one bad rule cannot poison
// the subscription while we run in shadow mode: a rule-load failure is transient
// and nacks the message so it redelivers, whereas a rule evaluation error (e.g.
// a malformed CEL predicate stored in the database) is permanent and is logged
// and swallowed. A malformed project id nacks — the publisher always sets a
// valid id, so it flags a corrupt message rather than a bad rule.
func (h *Handler) Handle(ctx context.Context, m *riskv1.CustomRulesAnalysis, _ gcp.MessageMetadata) error {
	projectID, err := uuid.Parse(m.GetProjectId())
	if err != nil {
		return fmt.Errorf("invalid project id: %w", err)
	}

	toolCalls := make([]ScanToolCall, 0, len(m.GetToolCalls()))
	for _, tc := range m.GetToolCalls() {
		toolCalls = append(toolCalls, ScanToolCall{Name: tc.GetName(), Arguments: tc.GetArguments()})
	}

	startedAt := time.Now().UTC()
	result, err := h.scanner.Scan(ctx, ScanRequest{
		ProjectID:     projectID,
		CustomRuleIDs: m.GetCustomRuleIds(),
		Content:       m.GetContent(),
		Kind:          m.GetKind(),
		ToolCalls:     toolCalls,
	})
	var loadErr *loadError
	switch {
	case errors.As(err, &loadErr):
		// Transient: nack so the message redelivers once the database recovers.
		return fmt.Errorf("scan custom rules: %w", err)
	case err != nil && ctx.Err() != nil:
		// Subscriber context canceled mid-scan: nack so the delivery retries.
		return fmt.Errorf("scan custom rules interrupted: %w", ctx.Err())
	case err != nil:
		// Permanent per-rule error (for example a malformed or over-budget
		// stored predicate): log it and continue publishing findings from any
		// rules that succeeded so one bad rule cannot poison the subscription.
		h.logger.WarnContext(ctx, "custom rule scan completed with rule errors", attr.SlogError(err), attr.SlogMessageID(m.GetChatMessageId()))
	}

	findings := result.Findings

	// Issue every publish first so the Pub/Sub client can batch them, then drain
	// the futures — mirrors the publish-then-drain pattern in the gitleaks
	// handler. StartPublishFindings mints deterministic ids — a redelivered
	// message republishes under the same ids instead of duplicating ClickHouse
	// rows — and stamps the reveal metadata (surface/field/path/tool_call_id)
	// from each finding's span attribution.
	results, ruleIDs := scanners.StartPublishFindings(ctx, h.findingsPub, scanners.FindingMetadata{
		RequestID:         m.GetRequestId(),
		ChatMessageID:     m.GetChatMessageId(),
		ContentPartID:     m.GetContentPartId(),
		ProjectID:         m.GetProjectId(),
		OrganizationID:    m.GetOrganizationId(),
		RiskPolicyID:      m.GetRiskPolicyId(),
		RiskPolicyVersion: m.GetRiskPolicyVersion(),
		Shadow:            false,
	}, findings)

	// A publish failure nacks the message for redelivery: an acked request must
	// mean every finding it produced is durably on the topic. The redelivered
	// message republishes the already-published subset under the same
	// deterministic ids, so no duplicate ClickHouse rows result.
	published := 0
	var publishErr error
	for _, res := range results {
		if _, err := res.Get(ctx); err != nil {
			publishErr = errors.Join(publishErr, err)
			continue
		}
		published++
	}

	// Never log matched values — they may carry sensitive data. Counts and rule
	// ids only.
	h.logger.InfoContext(ctx, "custom rules scan complete", attr.SlogValueAny(map[string]any{
		"request_id":      m.GetRequestId(),
		"chat_message_id": m.GetChatMessageId(),
		"matches":         len(findings),
		"published":       published,
		"rule_ids":        ruleIDs,
	}))

	if publishErr != nil {
		publishErr = fmt.Errorf("publish custom rule findings: %w", publishErr)
	}

	if result.Completed {
		provenance, provenanceErr := scanners.ParseRiskProvenance(m, m.GetKind(), "async")
		if provenanceErr != nil {
			h.logger.WarnContext(ctx, "skipping custom rules usage with invalid attribution", attr.SlogError(provenanceErr))
		} else if err := h.riskRecorder.Record(ctx, metering.RiskCustomRules(), provenance, result.STokens, startedAt); err != nil {
			h.logger.ErrorContext(ctx, "record custom rules usage", attr.SlogError(err))
		}
	}
	return publishErr
}
