package scanners

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
)

type FindingMetadata struct {
	RequestID         string
	ChatMessageID     string
	ContentPartID     string
	ProjectID         string
	OrganizationID    string
	RiskPolicyID      string
	RiskPolicyVersion int64

	// Shadow marks every published finding as an engine-comparison record:
	// the LLM analyzer's verdict under the shadow risk engine mode, never
	// enforced, stored by the ClickHouse writer as shadow = 1 and hidden from
	// every user-facing read path. False for the enforcing engines. Part of
	// the deterministic finding id, so the marker is immutable per id.
	Shadow bool
}

// FindingOption adds producer-specific metadata to a finding before publish.
type FindingOption func(*riskv1.Finding)

// WithFindingMCPContext attaches trusted MCP attribution and enforcement state.
func WithFindingMCPContext(attribution *riskv1.Finding_Attribution, execution *riskv1.Finding_Execution, outcome riskv1.Finding_EnforcementOutcome) FindingOption {
	return func(finding *riskv1.Finding) {
		finding.SetAttribution(attribution)
		finding.SetExecution(execution)
		finding.SetEnforcementOutcome(outcome)
	}
}

// WithFindingSurface overrides the surface derived from the finding's span
// attribution when the producer scanned a composed text (for example message
// content plus tool-call arguments). An empty surface keeps the derived one.
func WithFindingSurface(surface string) FindingOption {
	return func(finding *riskv1.Finding) {
		if surface == "" {
			return
		}
		finding.SetSurface(surface)
	}
}

// WithFindingID overrides the default content-derived finding identity.
func WithFindingID(id uuid.UUID) FindingOption {
	return func(finding *riskv1.Finding) {
		finding.SetId(id.String())
	}
}

func PublishFindings(ctx context.Context, logger *slog.Logger, pub gcp.Publisher[*riskv1.Finding], meta FindingMetadata, findings []Finding, logPrefix string, options ...FindingOption) (int, []string, error) {
	results, ruleIDs := StartPublishFindings(ctx, pub, meta, findings, options...)

	published := 0
	var publishErr error
	for _, res := range results {
		if _, err := res.Get(ctx); err != nil {
			logger.WarnContext(ctx, "failed to publish "+logPrefix+" finding", attr.SlogError(err))
			publishErr = errors.Join(publishErr, err)
			continue
		}
		published++
	}
	if publishErr != nil {
		return published, ruleIDs, fmt.Errorf("publish %s findings: %w", logPrefix, publishErr)
	}

	return published, ruleIDs, nil
}

// StartPublishFindings issues the publishes without waiting on their acks,
// returning one PublishResult per finding (in finding order) alongside the
// rule ids. Callers that run inside Temporal activities drain the results with
// their own timeout/heartbeat discipline (see risk_analysis.drainPublishAcks)
// instead of blocking on bare Get calls.
func StartPublishFindings(ctx context.Context, pub gcp.Publisher[*riskv1.Finding], meta FindingMetadata, findings []Finding, options ...FindingOption) ([]gcp.PublishResult, []string) {
	createdAt := time.Now().UTC().Format(time.RFC3339)
	results := make([]gcp.PublishResult, 0, len(findings))
	ruleIDs := make([]string, 0, len(findings))

	ids := FindingIDs(meta, findings)

	for i, finding := range findings {
		id := ids[i]
		startPos := conv.SafeInt32(finding.StartPos)
		endPos := conv.SafeInt32(finding.EndPos)
		surface := FindingSurface(finding.Source, finding.Field, finding.Path)
		msg := riskv1.Finding_builder{
			Id:                new(id.String()),
			RequestId:         &meta.RequestID,
			ChatMessageId:     conv.PtrEmpty(meta.ChatMessageID),
			ContentPartId:     conv.PtrEmpty(meta.ContentPartID),
			ProjectId:         &meta.ProjectID,
			OrganizationId:    &meta.OrganizationID,
			RiskPolicyId:      &meta.RiskPolicyID,
			RiskPolicyVersion: &meta.RiskPolicyVersion,
			CreatedAt:         &createdAt,
			RuleId:            &finding.RuleID,
			Description:       &finding.Description,
			Match:             &finding.Match,
			StartPos:          &startPos,
			EndPos:            &endPos,
			Tags:              finding.Tags,
			Source:            &finding.Source,
			Confidence:        &finding.Confidence,
			Surface:           &surface,
			Field:             &finding.Field,
			Path:              &finding.Path,
			ToolCallId:        &finding.McpLookupToolCallID,
			// Scanner output is always a finding copy. State-change republishes
			// (suppression/unsuppression) are built elsewhere and never pass
			// through here.
			EventKind: new(chrepo.EventKindFinding),
			Shadow:    &meta.Shadow,
		}.Build()
		for _, option := range options {
			option(msg)
		}

		results = append(results, pub.Publish(ctx, msg))
		ruleIDs = append(ruleIDs, finding.RuleID)
	}

	return results, ruleIDs
}

// FindingIDs returns the deterministic ClickHouse IDs for a finding batch.
//
// Repeats of the same base id (e.g. two tool calls hitting the same
// cli_destructive rule, where Match is the tool name and positions are zero)
// get an occurrence suffix so ClickHouse's uniqExact(id) does not collapse
// them. Only repeats are suffixed, so previously minted ids stay stable and
// re-publishing the same batch is deterministic.
func FindingIDs(meta FindingMetadata, findings []Finding) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(findings))
	occurrences := make(map[uuid.UUID]int, len(findings))
	for _, finding := range findings {
		baseID := deterministicFindingID(meta, finding)
		id := baseID
		if n := occurrences[baseID]; n > 0 {
			id = duplicateFindingID(baseID, n)
		}
		occurrences[baseID]++
		ids = append(ids, id)
	}
	return ids
}

// duplicateFindingID derives the id for the n-th repeat (n >= 1) of a finding
// whose deterministic id inputs collide with an earlier finding in the same
// batch. Derived from the base id rather than re-joining the parts so it can
// never collide with any base id.
func duplicateFindingID(base uuid.UUID, n int) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("gram:risk:finding:dup:"+base.String()+":"+strconv.Itoa(n)))
}

func deterministicFindingID(meta FindingMetadata, finding Finding) uuid.UUID {
	parts := []string{
		meta.RequestID,
		meta.ChatMessageID,
	}
	if meta.ContentPartID != "" {
		parts = append(parts, meta.ContentPartID)
	}
	parts = append(parts,
		meta.ProjectID,
		meta.OrganizationID,
		meta.RiskPolicyID,
		strconv.FormatInt(meta.RiskPolicyVersion, 10),
		finding.Source,
		finding.RuleID,
		strconv.Itoa(finding.StartPos),
		strconv.Itoa(finding.EndPos),
		finding.Match,
	)
	// The shadow marker is part of the identity so an organization moving
	// between the llm and shadow modes (or a redelivery across that switch)
	// never lands shadow = 1 and shadow = 0 copies under one id, which the
	// read-time per-id dedup would otherwise collapse. Appended only when set
	// so every previously minted enforcing id stays stable.
	if meta.Shadow {
		parts = append(parts, "shadow")
	}
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("gram:risk:finding:"+strings.Join(parts, "\x00")))
}
