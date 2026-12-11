package risk_test

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	"github.com/speakeasy-api/gram/server/internal/attr"
	ra "github.com/speakeasy-api/gram/server/internal/background/activities/risk_analysis"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// testPepperVersion / testPepperKey are the raw keyring material backing the
// Fingerprinter the writer uses in these tests. Expected fingerprints are
// recomputed from this same material via the wantHMAC / wantTenantedHMAC
// helpers in fingerprint_test.go (same package).
const testPepperVersion = "v1"

var testPepperKey = []byte("finding-test-pepper-key-material")

// wantGlobalFingerprint mirrors the writer's global fingerprint encoding:
// base64url(HMAC-SHA256(pepper, match)).
func wantGlobalFingerprint(match string) string {
	return base64.RawURLEncoding.EncodeToString(wantHMAC(testPepperKey, []byte(match)))
}

// wantTenantFingerprint mirrors the tenant-scoped fingerprint: base64url of an
// HMAC keyed by the per-tenant key derived from the pepper via HKDF.
func wantTenantFingerprint(t *testing.T, tenantID, match string) string {
	t.Helper()
	return base64.RawURLEncoding.EncodeToString(wantTenantedHMAC(t, testPepperKey, tenantID, []byte(match)))
}

// finding builds a Finding with every field populated except the dead-letter
// reason, so the happy path (fingerprints computed) is exercised by default.
// Tests selectively clear or override fields to probe edge cases.
func finding() *riskv1.Finding {
	return riskv1.Finding_builder{
		Id:                new("finding-1"),
		RequestId:         new("req-1"),
		ChatMessageId:     new("chat-1"),
		ContentPartId:     nil,
		ProjectId:         new("proj-1"),
		OrganizationId:    new("org-1"),
		RiskPolicyId:      new("policy-1"),
		RiskPolicyVersion: new(int64(7)),
		CreatedAt:         new("2026-06-27T12:30:00Z"),
		RuleId:            new("rule-1"),
		Description:       new("a secret leaked"),
		Match:             new("hunter2"),
		StartPos:          new(int32(3)),
		EndPos:            new(int32(10)),
		Tags:              []string{"pii", "secret"},
		Source:            new("input"),
		Confidence:        new(0.95),
		Surface:           new("json_path"),
		Field:             new("tool.args"),
		Path:              new("command.0"),
		ToolCallId:        new("call_abc123"),
	}.Build()
}

// fakeCHInserter captures the rows the writer built so tests can inspect the
// ClickHouse payload. err lets tests exercise the shadow-mode error path.
type fakeCHInserter struct {
	mu    sync.Mutex
	calls int
	rows  []chrepo.RiskFindingRow
	err   error
}

func (f *fakeCHInserter) InsertRiskFindings(_ context.Context, rows []chrepo.RiskFindingRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.rows = rows
	return f.err
}

type recordingFindingCreatedEmitter struct {
	batches [][]risk.RiskFindingCreatedEvent
}

func (e *recordingFindingCreatedEmitter) Emit(_ context.Context, events []risk.RiskFindingCreatedEvent) error {
	e.batches = append(e.batches, append([]risk.RiskFindingCreatedEvent(nil), events...))
	return nil
}

func newCHWriter(t *testing.T) (*risk.FindingCHWriter, *fakeCHInserter) {
	t.Helper()
	return newCHWriterWithMeter(t, testenv.NewMeterProvider(t))
}

func newCHWriterWithMeter(t *testing.T, mp metric.MeterProvider) (*risk.FindingCHWriter, *fakeCHInserter) {
	t.Helper()
	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	// nil exclusions DB: these unit-test findings carry non-UUID project/policy
	// ids, so exclusion resolution fails-open before any DB access. Exclusion
	// filtering against a real DB is covered by the integration test below.
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), nil, mp, ins, fp, testPresetLibrary(t), nil)
	return w, ins
}

// chRows asserts InsertRiskFindings was called and returns the captured rows.
func chRows(t *testing.T, ins *fakeCHInserter) []chrepo.RiskFindingRow {
	t.Helper()
	require.NotNil(t, ins.rows, "InsertRiskFindings was never called")
	return ins.rows
}

// chFinding is finding() with a real UUIDv7 id. The CH writer parses id into a
// UUID column and skips findings whose id is not a valid UUID, so CH tests need
// a valid one (finding()'s "finding-1" is deliberately kept for the BQ tests).
func chFinding() *riskv1.Finding {
	f := finding()
	f.SetId(uuid.Must(uuid.NewV7()).String())
	return f
}

// processBatch runs the writer over msgs, failing the test on a batch-level
// error and returning the per-message rejections.
func processBatch(t *testing.T, w *risk.FindingCHWriter, ctx context.Context, msgs []*riskv1.Finding) []error {
	t.Helper()
	failed, err := w.ProcessBatch(ctx, msgs)
	require.NoError(t, err)
	return failed
}

// requireNoRejects asserts that no message in the batch was individually
// rejected.
func requireNoRejects(t *testing.T, failed []error) {
	t.Helper()
	for i, err := range failed {
		require.NoError(t, err, "message %d must not be rejected", i)
	}
}

func newPolicyFilteringWriter(t *testing.T, disabledRules []string, analyzerConfig []byte, mp metric.MeterProvider) (context.Context, *risk.FindingCHWriter, *fakeCHInserter, uuid.UUID, uuid.UUID) {
	t.Helper()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	policyID := uuid.Must(uuid.NewV7())
	_, err := riskrepo.New(ti.conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:                   policyID,
		ProjectID:            *authCtx.ProjectID,
		OrganizationID:       authCtx.ActiveOrganizationID,
		Name:                 "finding writer filters",
		PolicyType:           "standard",
		Sources:              []string{},
		PresidioEntities:     []string{},
		AnalyzerConfig:       analyzerConfig,
		PromptInjectionRules: []string{},
		DisabledRules:        disabledRules,
		CustomRuleIds:        []string{},
		McpScope:             nil,
		Enabled:              true,
		Action:               "flag",
		AudienceType:         "everyone",
		ShadowMcpDisposition: pgtype.Text{},
		AutoName:             false,
		UserMessage:          pgtype.Text{},
		Prompt:               pgtype.Text{},
		ModelConfig:          nil,
		Score:                pgtype.Float8{Float64: 5, Valid: true},
	})
	require.NoError(t, err)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, mp, ins, fp, testPresetLibrary(t), nil)
	return ctx, w, ins, *authCtx.ProjectID, policyID
}

func findingForPolicy(projectID, policyID uuid.UUID) *riskv1.Finding {
	f := chFinding()
	f.SetProjectId(projectID.String())
	f.SetRiskPolicyId(policyID.String())
	return f
}

func TestFindingCHWriter_ProcessBatch_DropsDisabledRule(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	ctx, w, ins, projectID, policyID := newPolicyFilteringWriter(t, []string{"rule-1"}, nil, mp)

	f := findingForPolicy(projectID, policyID)
	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{f}))

	require.Zero(t, ins.calls)
	point := chFilteredPoint(t, reader)
	require.Equal(t, int64(1), point.Value)
	reason, ok := point.Attributes.Value(attr.ReasonKey)
	require.True(t, ok)
	require.Equal(t, "disabled_rule", reason.AsString())
}

func TestFindingCHWriter_ProcessBatch_DropsBuiltinPreset(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	ctx, w, ins, projectID, policyID := newPolicyFilteringWriter(t, nil, nil, mp)
	f := findingForPolicy(projectID, policyID)
	f.SetSource("gitleaks")
	f.SetRuleId("secret.stripe_secret_key")
	f.SetMatch("sk_test_4eC39HqLyjWDarjtT1zdp7dc")

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{f}))
	require.Zero(t, ins.calls)
	point := chFilteredPoint(t, reader)
	require.Equal(t, int64(1), point.Value)
	reason, ok := point.Attributes.Value(attr.ReasonKey)
	require.True(t, ok)
	require.Equal(t, "builtin_preset", reason.AsString())
}

func TestFindingCHWriter_ProcessBatch_KeepsBuiltinPresetWhenDisabled(t *testing.T) {
	t.Parallel()

	ctx, w, ins, projectID, policyID := newPolicyFilteringWriter(t, nil, []byte(`{"builtin_presets":{"enabled":false}}`), testenv.NewMeterProvider(t))
	f := findingForPolicy(projectID, policyID)
	f.SetSource("gitleaks")
	f.SetRuleId("secret.stripe_secret_key")
	f.SetMatch("sk_test_4eC39HqLyjWDarjtT1zdp7dc")

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{f}))
	require.Len(t, chRows(t, ins), 1)
}

func TestFindingCHWriter_ProcessBatch_MapsAllFields(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	f := finding()
	id := uuid.Must(uuid.NewV7())
	f.SetId(id.String())

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{f}))

	require.Equal(t, 1, ins.calls)
	all := chRows(t, ins)
	require.Len(t, all, 1)
	row := all[0]

	require.Equal(t, id, row.ID)
	require.Equal(t, "req-1", row.RequestID)
	require.Equal(t, "chat-1", row.ChatMessageID)
	require.Equal(t, "proj-1", row.ProjectID)
	require.Equal(t, "org-1", row.OrganizationID)
	require.Equal(t, "policy-1", row.RiskPolicyID)
	require.Equal(t, int64(7), row.RiskPolicyVersion)
	require.Equal(t, "rule-1", row.RuleID)
	require.Equal(t, "a secret leaked", row.Description)
	require.Equal(t, "input", row.Source)
	require.InDelta(t, 0.95, row.Confidence, 0)
	require.Equal(t, []string{"pii", "secret"}, row.Tags)
	require.Equal(t, int32(3), row.StartPos)
	require.Equal(t, int32(10), row.EndPos)
	require.Empty(t, row.DeadLetterReason)
	require.True(t, time.Date(2026, 6, 27, 12, 30, 0, 0, time.UTC).Equal(row.CreatedAt))
	// Unresolvable chat_message_id: message_created_at falls back to the scan
	// time and no assistant is stamped.
	require.True(t, row.CreatedAt.Equal(row.MessageCreatedAt))
	require.Empty(t, row.AssistantID)

	// "chat-1" is not a UUID, so attribution resolution is skipped and the
	// denormalized fields stay empty. The classifier still runs: ("input",
	// "rule-1") matches nothing and falls back to custom.
	require.Empty(t, row.ChatID)
	require.Empty(t, row.UserID)
	require.Empty(t, row.ExternalUserID)
	require.Equal(t, "custom", row.Category)

	// The raw match is never stored: only its length, the shared partial-mask
	// display (maskdisplay: 7 runes = first 2 + stars + last 1), and one-way
	// fingerprints.
	require.Equal(t, uint32(len("hunter2")), row.MatchLen)
	require.Equal(t, "hu****2", row.MatchRedacted)
	require.NotContains(t, row.MatchRedacted, "hunter2")
	require.Equal(t, wantGlobalFingerprint("hunter2"), row.FingerprintGlobalHS256)
	require.Equal(t, wantTenantFingerprint(t, "org-1", "hunter2"), row.FingerprintTenantHS256)
	require.Equal(t, testPepperVersion, row.FingerprintPepperVersion)

	// Reveal metadata passes through verbatim from the message.
	require.Equal(t, "json_path", row.Surface)
	require.Equal(t, "tool.args", row.Field)
	require.Equal(t, "command.0", row.Path)
	require.Equal(t, "call_abc123", row.ToolCallID)

	// An enforcing finding never carries the engine-comparison marker.
	require.False(t, row.Shadow)
}

func TestFindingCHWriter_ProcessBatch_EmitsStableWebhookIDsOnlyForFindings(t *testing.T) {
	t.Parallel()

	ins := &fakeCHInserter{}
	emitter := &recordingFindingCreatedEmitter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), nil, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), emitter)

	f := chFinding()
	f.SetProjectId(uuid.NewString())
	f.SetRiskPolicyId(uuid.NewString())
	f.SetChatMessageId(uuid.NewString())
	f.SetAttribution(riskv1.Finding_Attribution_builder{}.Build())

	requireNoRejects(t, processBatch(t, w, t.Context(), []*riskv1.Finding{f, f}))
	requireNoRejects(t, processBatch(t, w, t.Context(), []*riskv1.Finding{f}))

	f.SetEventKind(chrepo.EventKindSuppression)
	f.SetFalsePositiveAt("2026-06-27T13:00:00Z")
	requireNoRejects(t, processBatch(t, w, t.Context(), []*riskv1.Finding{f}))

	require.Len(t, emitter.batches, 3)
	require.Len(t, emitter.batches[0], 1, "duplicate ids in one batch emit once")
	require.Len(t, emitter.batches[1], 1)
	require.Empty(t, emitter.batches[2], "suppression copies emit no finding-created webhook")
	require.Equal(t, emitter.batches[0][0].Event.ID, emitter.batches[1][0].Event.ID, "redelivery keeps one Svix idempotency key")
	require.Equal(t, f.GetId(), emitter.batches[0][0].Event.Payload.ID.String())
}

// TestFindingCHWriter_ProcessBatch_MapsShadow pins the engine-comparison
// marker: a shadow finding (the LLM analyzer's verdict recorded under the
// shadow risk engine mode) is persisted with the flag set, so the read paths
// can hide it, while an enforcing finding in the same batch stays unmarked.
func TestFindingCHWriter_ProcessBatch_MapsShadow(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	enforcing := chFinding()
	shadow := chFinding()
	shadow.SetShadow(true)

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{enforcing, shadow}))

	rows := chRows(t, ins)
	require.Len(t, rows, 2)
	require.False(t, rows[0].Shadow)
	require.True(t, rows[1].Shadow)
}

func TestFindingCHWriter_ProcessBatch_CarriedAttributionNeedsNoAnchor(t *testing.T) {
	t.Parallel()
	w, ins := newCHWriter(t)
	f := chFinding()
	f.SetChatMessageId("")
	f.SetAttribution(riskv1.Finding_Attribution_builder{
		ChatId:           new(""),
		UserId:           new("validated-user"),
		ExternalUserId:   new("external-user"),
		AssistantId:      new("assistant"),
		MessageCreatedAt: new("2026-06-27T14:00:00+02:00"),
		ChatSource:       new("carried-source"),
		Team:             new("security"),
		UserEmail:        new("user@example.com"),
	}.Build())
	f.SetExecution(riskv1.Finding_Execution_builder{
		ExecutionId:      new("execution"),
		McpServerId:      new("server"),
		MetaMcpServerId:  new("meta-server"),
		ToolsetId:        new("toolset"),
		ToolName:         new("run"),
		Phase:            new("request"),
		MediationSurface: new("hosted_mcp"),
		Method:           new("tools/call"),
		PrincipalKind:    new("user_session"),
		IdentityStamped:  new(true),
	}.Build())
	f.SetEnforcementOutcome(riskv1.Finding_ENFORCEMENT_OUTCOME_DENIED)

	requireNoRejects(t, processBatch(t, w, t.Context(), []*riskv1.Finding{f}))
	rows := chRows(t, ins)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Empty(t, row.ChatMessageID)
	require.Empty(t, row.ChatID)
	require.Equal(t, "validated-user", row.UserID)
	require.Equal(t, "external-user", row.ExternalUserID)
	require.Equal(t, "assistant", row.AssistantID)
	require.Equal(t, "carried-source", row.ChatSource)
	require.Equal(t, "security", row.Team)
	require.Equal(t, "user@example.com", row.UserEmail)
	require.Equal(t, time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC), row.MessageCreatedAt)
	require.Equal(t, "execution", row.ExecutionID)
	require.Equal(t, "server", row.MCPServerID)
	require.Equal(t, "meta-server", row.MetaMCPServerID)
	require.Equal(t, "toolset", row.ToolsetID)
	require.Equal(t, "run", row.ToolName)
	require.Equal(t, "request", row.Phase)
	require.Equal(t, "hosted_mcp", row.MediationSurface)
	require.Equal(t, "tools/call", row.MCPMethod)
	require.Equal(t, "user_session", row.PrincipalKind)
	require.True(t, row.IdentityStamped)
	require.Equal(t, "denied", row.EnforcementOutcome)
}

// match_redacted is the shared maskdisplay partial mask, per source: an
// account_identity email keeps only the domain (the local part — the PII —
// is never stored), a judge match displays as nothing, and shadow_mcp passes
// its non-secret server identifier through verbatim as maskdisplay's
// documented carve-out. Storing boundary characters of real matches is the
// signed-off relaxation from the reveal-from-ClickHouse design.
func TestFindingCHWriter_ProcessBatch_MaskDisplayPerSource(t *testing.T) {
	t.Parallel()

	accountIdentity := chFinding()
	accountIdentity.SetSource(ra.SourceAccountIdentity)
	accountIdentity.SetMatch("user@example.com")

	judge := chFinding()
	judge.SetSource("prompt_injection")
	judge.SetMatch("the whole scanned content")

	shadowMCP := chFinding()
	shadowMCP.SetSource(shadowmcp.SourceShadowMCP)
	shadowMCP.SetMatch("mcp.internal.example")

	w, ins := newCHWriter(t)
	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{accountIdentity, judge, shadowMCP}))

	rows := chRows(t, ins)
	require.Len(t, rows, 3)
	byID := map[uuid.UUID]chrepo.RiskFindingRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}

	require.Equal(t, "***@example.com", byID[uuid.MustParse(accountIdentity.GetId())].MatchRedacted,
		"account_identity stores only the email domain")
	require.Empty(t, byID[uuid.MustParse(judge.GetId())].MatchRedacted,
		"judge matches are rendered artifacts; nothing worth displaying")
	require.Equal(t, "mcp.internal.example", byID[uuid.MustParse(shadowMCP.GetId())].MatchRedacted,
		"shadow_mcp server identifiers are the documented verbatim carve-out")
}

func TestFindingCHWriter_ProcessBatch_NoMatchYieldsNoFingerprintsOrRedaction(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	f := chFinding()
	f.SetMatch("")

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{f}))

	row := chRows(t, ins)[0]
	require.Empty(t, row.FingerprintGlobalHS256)
	require.Empty(t, row.FingerprintTenantHS256)
	require.Empty(t, row.MatchRedacted)
	require.Equal(t, uint32(0), row.MatchLen)
}

func TestFindingCHWriter_ProcessBatch_DeadLetterSuppressesFingerprintsAndRedaction(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	f := chFinding()
	f.SetDeadLetterReason("malformed")

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{f}))

	row := chRows(t, ins)[0]
	require.Equal(t, "malformed", row.DeadLetterReason)
	require.Empty(t, row.FingerprintGlobalHS256)
	require.Empty(t, row.FingerprintTenantHS256)
	require.Empty(t, row.MatchRedacted)
	require.Equal(t, uint32(0), row.MatchLen)
	require.Empty(t, row.Category, "dead-letter sentinels get no category, not the custom fallback")
}

func TestFindingCHWriter_ProcessBatch_ClassifiesCategory(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	pii := chFinding()
	pii.SetSource("presidio")
	pii.SetRuleId("pii.email_address")

	secret := chFinding()
	secret.SetSource("gitleaks")
	secret.SetRuleId("secret.aws_access_key")

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{pii, secret}))

	rows := chRows(t, ins)
	require.Len(t, rows, 2)
	byID := map[uuid.UUID]chrepo.RiskFindingRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	require.Equal(t, "pii", byID[uuid.MustParse(pii.GetId())].Category)
	require.Equal(t, "secrets", byID[uuid.MustParse(secret.GetId())].Category)
}

func TestFindingCHWriter_ProcessBatch_TenantFingerprintRequiresOrg(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	f := chFinding()
	f.SetOrganizationId("   ") // trims to empty

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{f}))

	row := chRows(t, ins)[0]
	require.Equal(t, wantGlobalFingerprint("hunter2"), row.FingerprintGlobalHS256)
	require.Empty(t, row.FingerprintTenantHS256, "no org id means no tenant-qualified fingerprint")
}

func TestFindingCHWriter_ProcessBatch_InvalidTimestampSkipsFinding(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	bad := chFinding()
	bad.SetCreatedAt("not-a-timestamp")

	good := finding()
	goodID := uuid.Must(uuid.NewV7())
	good.SetId(goodID.String())

	failed := processBatch(t, w, context.Background(), []*riskv1.Finding{bad, good})
	require.Error(t, failed[0], "the malformed finding is rejected to redeliver on its own")
	require.NoError(t, failed[1])

	rows := chRows(t, ins)
	require.Len(t, rows, 1, "only the finding with a valid timestamp is inserted")
	require.Equal(t, goodID, rows[0].ID, "the surviving row must be the valid finding, not the skipped one")
}

// TestFindingCHWriter_ProcessBatch_InvalidFalsePositiveAtSkipsFinding guards
// against a real regression: a false_positive_at that fails to parse used to
// fall through with falsePositiveAt left nil, appending the row as if it
// were an active (non-dismissed) finding — silently resurrecting a
// previously-dismissed finding in ClickHouse's dedup instead of dropping the
// malformed message, matching how an invalid created_at is already handled.
func TestFindingCHWriter_ProcessBatch_InvalidFalsePositiveAtSkipsFinding(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	bad := chFinding()
	bad.SetFalsePositiveAt("not-a-timestamp")

	good := finding()
	goodID := uuid.Must(uuid.NewV7())
	good.SetId(goodID.String())

	failed := processBatch(t, w, context.Background(), []*riskv1.Finding{bad, good})
	require.Error(t, failed[0], "the malformed finding is rejected to redeliver on its own")
	require.NoError(t, failed[1])

	rows := chRows(t, ins)
	require.Len(t, rows, 1, "only the finding with a valid (or absent) false_positive_at is inserted")
	require.Equal(t, goodID, rows[0].ID, "the surviving row must be the valid finding, not the skipped one")
}

func TestFindingCHWriter_ProcessBatch_EmptyBatchSkipsInsert(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	requireNoRejects(t, processBatch(t, w, context.Background(), nil))

	require.Zero(t, ins.calls, "an empty batch should not issue an insert")
	require.Nil(t, ins.rows)
}

func TestFindingCHWriter_ProcessBatch_InserterErrorNacksBatch(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)
	ins.err = errors.New("clickhouse unavailable")

	// ClickHouse is the findings store of record: a failed insert must surface
	// so the whole batch nacks and redelivers.
	_, err := w.ProcessBatch(context.Background(), []*riskv1.Finding{chFinding()})
	require.Error(t, err)
}

func TestFindingCHWriter_ProcessBatch_RecordsInsertedMetric(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		inserterErr error
		wantOutcome string
	}{
		{name: "success", inserterErr: nil, wantOutcome: "success"},
		{name: "failure", inserterErr: errors.New("clickhouse down"), wantOutcome: "failure"},
	}

	for _, tt := range tests {
		reader := sdkmetric.NewManualReader()
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

		w, ins := newCHWriterWithMeter(t, mp)
		ins.err = tt.inserterErr

		_, err := w.ProcessBatch(context.Background(), []*riskv1.Finding{chFinding(), chFinding()})
		if tt.inserterErr != nil {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}

		point := chMessagesInsertedPoint(t, reader)
		require.Equal(t, int64(2), point.Value)

		outcome, ok := point.Attributes.Value(attr.OutcomeKey)
		require.True(t, ok, "outcome attribute should be present")
		require.Equal(t, tt.wantOutcome, outcome.AsString())
	}
}

// Integration test against a real Postgres: a going-forward exclusion must drop
// the matching finding before it reaches ClickHouse, mirroring the Postgres
// scan path. Findings from the shadow path are otherwise unfiltered.
func TestFindingCHWriter_ProcessBatch_AnnotatesExcludedFindings(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	// Global exact exclusion suppressing the secret "hunter2" for this project.
	exclusion, err := riskrepo.New(ti.conn).CreateRiskExclusion(t.Context(), riskrepo.CreateRiskExclusionParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		RiskPolicyID:   uuid.NullUUID{}, // global: applies to every policy
		MatchType:      "exact",
		MatchValue:     "hunter2",
		Enabled:        true,
	})
	require.NoError(t, err)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)

	policyID := uuid.Must(uuid.NewV7()).String()

	// Excluded: match "hunter2" (== the exclusion value).
	excluded := chFinding()
	excluded.SetProjectId(authCtx.ProjectID.String())
	excluded.SetRiskPolicyId(policyID)
	excluded.SetMatch("hunter2")

	// Not excluded: a different value the exclusion does not cover.
	kept := chFinding()
	kept.SetProjectId(authCtx.ProjectID.String())
	kept.SetRiskPolicyId(policyID)
	kept.SetMatch("different-secret")

	// Republished manual suppression: matches the exclusion value, but the
	// message-carried state must win over the ingest-time rule check.
	manualAt := time.Now().UTC().Truncate(time.Second)
	manual := chFinding()
	manual.SetProjectId(authCtx.ProjectID.String())
	manual.SetRiskPolicyId(policyID)
	manual.SetMatch("hunter2")
	manual.SetExcludedAt(manualAt.Format(time.RFC3339))
	manual.SetExcludedReason(chrepo.ExcludedReasonManual)
	manual.SetExcludedDetail("dismissed from the dashboard")

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{excluded, kept, manual}))

	// All rows are inserted: excluded findings are annotated, not dropped.
	rows := chRows(t, ins)
	require.Len(t, rows, 3, "excluded findings are annotated, not dropped")

	byID := map[uuid.UUID]chrepo.RiskFindingRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}

	excludedRow := byID[uuid.MustParse(excluded.GetId())]
	require.NotNil(t, excludedRow.ExclusionID, "excluded finding must carry the exclusion id")
	require.Equal(t, exclusion.ID, *excludedRow.ExclusionID)
	require.NotNil(t, excludedRow.ExcludedAt, "excluded finding must carry excluded_at")
	require.Equal(t, chrepo.ExcludedReasonRule, excludedRow.ExcludedReason, "rule exclusion must stamp excluded_reason=rule")
	require.Empty(t, excludedRow.ExcludedDetail, "rule exclusion carries no detail")

	keptRow := byID[uuid.MustParse(kept.GetId())]
	require.Nil(t, keptRow.ExclusionID, "non-excluded finding must not carry an exclusion id")
	require.Nil(t, keptRow.ExcludedAt, "non-excluded finding must not carry excluded_at")
	require.Empty(t, keptRow.ExcludedReason, "non-excluded finding must not carry a reason")

	manualRow := byID[uuid.MustParse(manual.GetId())]
	require.Nil(t, manualRow.ExclusionID, "message-carried suppression carries no exclusion id")
	require.NotNil(t, manualRow.ExcludedAt, "message-carried excluded_at must be preserved")
	require.True(t, manualAt.Equal(*manualRow.ExcludedAt), "message-carried excluded_at wins over the ingest-time rule check")
	require.Equal(t, chrepo.ExcludedReasonManual, manualRow.ExcludedReason)
	require.Equal(t, "dismissed from the dashboard", manualRow.ExcludedDetail)
}

// TestFindingCHWriter_ProcessBatch_InvalidExcludedAtSkipsFinding mirrors the
// false_positive_at guard: an excluded_at that fails to parse must skip the
// message rather than append the row unsuppressed, which would silently
// resurface a suppressed finding in ClickHouse's dedup.
// TestFindingCHWriter_ProcessBatch_StampsEventKind pins the event-kind
// resolution feeding the read-time state ranking: explicit kinds pass
// through, a legacy message carrying a suppression stamp derives suppression,
// and everything else (unknown values included) derives finding.
func TestFindingCHWriter_ProcessBatch_StampsEventKind(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	scanner := chFinding()

	legacySuppression := chFinding()
	legacySuppression.SetExcludedAt("2026-06-27T13:00:00Z")
	legacySuppression.SetExcludedReason(chrepo.ExcludedReasonManual)

	explicitSuppression := chFinding()
	explicitSuppression.SetExcludedAt("2026-06-27T13:00:00Z")
	explicitSuppression.SetExcludedReason(chrepo.ExcludedReasonManual)
	explicitSuppression.SetEventKind(chrepo.EventKindSuppression)

	// An unmark republish: no suppression stamps, but still a state change.
	unsuppression := chFinding()
	unsuppression.SetEventKind(chrepo.EventKindUnsuppression)

	unknown := chFinding()
	unknown.SetEventKind("bogus")

	requireNoRejects(t, processBatch(t, w, context.Background(), []*riskv1.Finding{scanner, legacySuppression, explicitSuppression, unsuppression, unknown}))

	rows := chRows(t, ins)
	require.Len(t, rows, 5)
	require.Equal(t, chrepo.EventKindFinding, rows[0].EventKind)
	require.Equal(t, chrepo.EventKindSuppression, rows[1].EventKind, "a carried suppression stamp derives a suppression copy for legacy producers")
	require.Equal(t, chrepo.EventKindSuppression, rows[2].EventKind)
	require.Equal(t, chrepo.EventKindUnsuppression, rows[3].EventKind)
	require.Equal(t, chrepo.EventKindFinding, rows[4].EventKind, "an unknown kind falls back to derivation")
}

func TestFindingCHWriter_ProcessBatch_InvalidExcludedAtSkipsFinding(t *testing.T) {
	t.Parallel()

	w, ins := newCHWriter(t)

	bad := chFinding()
	bad.SetExcludedAt("not-a-timestamp")

	good := finding()
	goodID := uuid.Must(uuid.NewV7())
	good.SetId(goodID.String())

	failed := processBatch(t, w, context.Background(), []*riskv1.Finding{bad, good})
	require.Error(t, failed[0], "the malformed finding is rejected to redeliver on its own")
	require.NoError(t, failed[1])

	rows := chRows(t, ins)
	require.Len(t, rows, 1, "only the finding with a valid (or absent) excluded_at is inserted")
	require.Equal(t, goodID, rows[0].ID, "the surviving row must be the valid finding, not the skipped one")
}

// Integration test against a real Postgres: the writer batch-resolves the
// denormalized attribution (chat id, user ids) for findings that reference a
// real chat message. Message-level ids win over chat-level ids; unresolvable
// message ids leave the attribution empty without dropping the finding.
func TestFindingCHWriter_ProcessBatch_ResolvesAttribution(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	queries := riskrepo.New(ti.conn)
	chatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("chat-user"),
		ExternalUserID: conv.ToPGText("chat-user@example.com"),
	})
	require.NoError(t, err)

	// Message with its own attribution: message-level ids win over the chat's.
	msgOwn, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         chatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "hello",
		UserID:         conv.ToPGText("msg-user"),
		ExternalUserID: conv.ToPGText("msg-user@example.com"),
	})
	require.NoError(t, err)

	// Message without its own attribution: falls back to the chat's ids.
	msgFallback, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         chatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "hello again",
		UserID:         conv.ToPGTextEmpty(""),
		ExternalUserID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)

	// Live assistant link for the chat: stamped as assistant_id on both
	// resolved findings.
	assistantID, err := queries.CreateAssistantForTest(t.Context(), riskrepo.CreateAssistantForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Name:           "attribution-assistant",
	})
	require.NoError(t, err)
	_, err = queries.CreateAssistantThreadForTest(t.Context(), riskrepo.CreateAssistantThreadForTestParams{
		AssistantID:   assistantID,
		ProjectID:     *authCtx.ProjectID,
		CorrelationID: "attribution-thread",
		ChatID:        chatID,
	})
	require.NoError(t, err)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)

	own := chFinding()
	own.SetChatMessageId(msgOwn.String())
	own.SetProjectId(authCtx.ProjectID.String())

	fallback := chFinding()
	fallback.SetChatMessageId(msgFallback.String())
	fallback.SetProjectId(authCtx.ProjectID.String())

	// Well-formed UUID that matches no chat message: enrichment resolves
	// nothing, the finding still inserts with empty attribution.
	unknown := chFinding()
	unknown.SetChatMessageId(uuid.Must(uuid.NewV7()).String())
	unknown.SetProjectId(authCtx.ProjectID.String())

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{own, fallback, unknown}))

	rows := chRows(t, ins)
	require.Len(t, rows, 3)
	byID := map[uuid.UUID]chrepo.RiskFindingRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}

	ownRow := byID[uuid.MustParse(own.GetId())]
	require.Equal(t, chatID.String(), ownRow.ChatID)
	require.Equal(t, "msg-user", ownRow.UserID)
	require.Equal(t, "msg-user@example.com", ownRow.ExternalUserID)
	require.Equal(t, assistantID.String(), ownRow.AssistantID)
	// The message was inserted moments ago; a resolved finding carries the
	// message's event time, not the finding's fixed scan time.
	require.WithinDuration(t, time.Now().UTC(), ownRow.MessageCreatedAt, time.Minute)

	fallbackRow := byID[uuid.MustParse(fallback.GetId())]
	require.Equal(t, chatID.String(), fallbackRow.ChatID)
	require.Equal(t, "chat-user", fallbackRow.UserID)
	require.Equal(t, "chat-user@example.com", fallbackRow.ExternalUserID)
	require.Equal(t, assistantID.String(), fallbackRow.AssistantID)

	unknownRow := byID[uuid.MustParse(unknown.GetId())]
	require.Empty(t, unknownRow.ChatID)
	require.Empty(t, unknownRow.UserID)
	require.Empty(t, unknownRow.ExternalUserID)
	require.Empty(t, unknownRow.AssistantID)
	// Unresolved attribution: message_created_at falls back to the finding's
	// own scan time.
	require.True(t, unknownRow.CreatedAt.Equal(unknownRow.MessageCreatedAt))

	// A finding claiming a message that belongs to another project must not
	// inherit its chat or user ids. The batch also carries the message's own
	// project's finding so the batch-scoped query does return the message row
	// and only the per-finding project re-check stands between that row and
	// the foreign finding.
	legit := chFinding()
	legit.SetChatMessageId(msgOwn.String())
	legit.SetProjectId(authCtx.ProjectID.String())

	otherProject := chFinding()
	otherProject.SetChatMessageId(msgOwn.String())
	otherProject.SetProjectId(uuid.NewString())

	ins2 := &fakeCHInserter{}
	w2 := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins2, fp, testPresetLibrary(t), nil)
	requireNoRejects(t, processBatch(t, w2, ctx, []*riskv1.Finding{legit, otherProject}))

	crossRows := chRows(t, ins2)
	require.Len(t, crossRows, 2)
	byID2 := map[uuid.UUID]chrepo.RiskFindingRow{}
	for _, r := range crossRows {
		byID2[r.ID] = r
	}

	legitRow := byID2[uuid.MustParse(legit.GetId())]
	require.Equal(t, chatID.String(), legitRow.ChatID)
	require.Equal(t, "msg-user", legitRow.UserID)

	crossRow := byID2[uuid.MustParse(otherProject.GetId())]
	require.Equal(t, msgOwn.String(), crossRow.ChatMessageID)
	require.Empty(t, crossRow.ChatID)
	require.Empty(t, crossRow.UserID)
	require.Empty(t, crossRow.ExternalUserID)
}

func TestFindingCHWriter_ProcessBatch_ResolvesContentPartAttribution(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	queries := riskrepo.New(ti.conn)
	chatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("chat-user"),
		ExternalUserID: conv.ToPGText("chat-user@example.com"),
	})
	require.NoError(t, err)

	parentMessageID, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         chatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "prompt text",
		UserID:         conv.ToPGText("parent-user"),
		ExternalUserID: conv.ToPGText("parent-user@example.com"),
	})
	require.NoError(t, err)

	contentPartID, err := queries.CreateChatContentPartForTest(t.Context(), riskrepo.CreateChatContentPartForTestParams{
		ChatID:              chatID,
		ProjectID:           uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Kind:                "prompt_attachment",
		ContentAssetUrl:     "file:///attachment.txt",
		ParentChatMessageID: uuid.NullUUID{UUID: parentMessageID, Valid: true},
	})
	require.NoError(t, err)
	attributionRows, err := queries.GetChatContentPartAttribution(t.Context(), riskrepo.GetChatContentPartAttributionParams{
		Ids:        []uuid.UUID{contentPartID},
		ProjectIds: []uuid.UUID{*authCtx.ProjectID},
	})
	require.NoError(t, err)
	require.Len(t, attributionRows, 1)
	require.Equal(t, chatID, attributionRows[0].ChatID)
	require.Equal(t, "parent-user", attributionRows[0].UserID)

	// Scoping to a different project returns nothing at all, so a caller that
	// forgot the per-finding project check still cannot read across tenants.
	otherScoped, err := queries.GetChatContentPartAttribution(t.Context(), riskrepo.GetChatContentPartAttributionParams{
		Ids:        []uuid.UUID{contentPartID},
		ProjectIds: []uuid.UUID{uuid.New()},
	})
	require.NoError(t, err)
	require.Empty(t, otherScoped)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)

	f := chFinding()
	f.ClearChatMessageId()
	f.SetContentPartId(contentPartID.String())
	f.SetProjectId(authCtx.ProjectID.String())
	f.SetRiskPolicyId(uuid.NewString())

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{f}))

	rows := chRows(t, ins)
	require.Len(t, rows, 1)
	require.Empty(t, rows[0].ChatMessageID)
	require.Equal(t, contentPartID.String(), rows[0].ContentPartID)
	require.Equal(t, chatID.String(), rows[0].ChatID)
	require.Equal(t, "parent-user", rows[0].UserID)
	require.Equal(t, "parent-user@example.com", rows[0].ExternalUserID)

	// A finding claiming a part that belongs to another project resolves the
	// row but must not inherit its chat or user ids. A findings batch can span
	// projects, so this is enforced per finding rather than by scoping the query.
	otherProject := &riskv1.Finding{}
	otherProject.SetId(uuid.NewString())
	otherProject.SetCreatedAt(time.Now().UTC().Format(time.RFC3339))
	otherProject.SetOrganizationId(authCtx.ActiveOrganizationID)
	otherProject.SetProjectId(uuid.NewString())
	otherProject.SetContentPartId(contentPartID.String())
	otherProject.SetRiskPolicyId(uuid.NewString())

	ins2 := &fakeCHInserter{}
	w2 := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins2, fp, testPresetLibrary(t), nil)
	requireNoRejects(t, processBatch(t, w2, ctx, []*riskv1.Finding{otherProject}))

	crossRows := chRows(t, ins2)
	require.Len(t, crossRows, 1)
	require.Equal(t, contentPartID.String(), crossRows[0].ContentPartID)
	require.Empty(t, crossRows[0].ChatID)
	require.Empty(t, crossRows[0].UserID)
	require.Empty(t, crossRows[0].ExternalUserID)
}

// A part whose parent_chat_message_id points outside its own chat must not
// inherit that message's user ids. The join is what enforces this, so a stale
// or forged parent id falls back to the part's own chat instead of leaking the
// other chat's identifiers.
func TestFindingCHWriter_ProcessBatch_IgnoresParentMessageFromAnotherChat(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	queries := riskrepo.New(ti.conn)
	ownChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("own-chat-user"),
		ExternalUserID: conv.ToPGText("own-chat-user@example.com"),
	})
	require.NoError(t, err)

	foreignChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("foreign-chat-user"),
		ExternalUserID: conv.ToPGText("foreign-chat-user@example.com"),
	})
	require.NoError(t, err)

	foreignMessageID, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         foreignChatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "prompt in another chat",
		UserID:         conv.ToPGText("foreign-message-user"),
		ExternalUserID: conv.ToPGText("foreign-message-user@example.com"),
	})
	require.NoError(t, err)

	contentPartID, err := queries.CreateChatContentPartForTest(t.Context(), riskrepo.CreateChatContentPartForTestParams{
		ChatID:              ownChatID,
		ProjectID:           uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Kind:                "prompt_attachment",
		ContentAssetUrl:     "file:///attachment.txt",
		ParentChatMessageID: uuid.NullUUID{UUID: foreignMessageID, Valid: true},
	})
	require.NoError(t, err)

	rows, err := queries.GetChatContentPartAttribution(t.Context(), riskrepo.GetChatContentPartAttributionParams{
		Ids:        []uuid.UUID{contentPartID},
		ProjectIds: []uuid.UUID{*authCtx.ProjectID},
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, ownChatID, rows[0].ChatID)
	require.Equal(t, "own-chat-user", rows[0].UserID)
	require.Equal(t, "own-chat-user@example.com", rows[0].ExternalUserID)
}

// Nothing in the schema keeps a part's project_id in step with its chat's, so a
// part claiming one project while its chat sits in another must resolve no
// attribution at all: otherwise the caller's per-finding project check would be
// comparing against a project id the chat never belonged to.
func TestFindingCHWriter_ProcessBatch_RejectsPartWhoseChatIsInAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "other-attr-" + uuid.New().String()[:8]
	otherProject, err := projectsRepo.New(ti.conn).CreateProject(ctx, projectsRepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	queries := riskrepo.New(ti.conn)
	// The chat lives in the other project while the part claims the caller's.
	foreignChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      otherProject.ID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("foreign-project-user"),
		ExternalUserID: conv.ToPGText("foreign-project-user@example.com"),
	})
	require.NoError(t, err)

	contentPartID, err := queries.CreateChatContentPartForTest(t.Context(), riskrepo.CreateChatContentPartForTestParams{
		ChatID:              foreignChatID,
		ProjectID:           uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Kind:                "prompt_attachment",
		ContentAssetUrl:     "file:///attachment.txt",
		ParentChatMessageID: uuid.NullUUID{},
	})
	require.NoError(t, err)

	rows, err := queries.GetChatContentPartAttribution(t.Context(), riskrepo.GetChatContentPartAttributionParams{
		Ids:        []uuid.UUID{contentPartID},
		ProjectIds: []uuid.UUID{*authCtx.ProjectID},
	})
	require.NoError(t, err)
	require.Empty(t, rows)
}

// A message whose chat lives in another project must not resolve attribution
// even when the message's own project_id matches the finding's: the chat-level
// user ids, the assistant link, and the directory lookup's organization all
// come from that chat, so the attribution query rejects the mismatched anchor
// outright rather than attributing it.
func TestFindingCHWriter_ProcessBatch_RejectsMessageWhoseChatIsInAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "other-msg-attr-" + uuid.New().String()[:8]
	otherProject, err := projectsRepo.New(ti.conn).CreateProject(ctx, projectsRepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	queries := riskrepo.New(ti.conn)
	// The chat lives in the other project while the message claims the
	// caller's project.
	foreignChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      otherProject.ID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("foreign-project-user"),
		ExternalUserID: conv.ToPGText("foreign-project-user@example.com"),
	})
	require.NoError(t, err)

	msgID, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         foreignChatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "hello",
		UserID:         conv.ToPGTextEmpty(""),
		ExternalUserID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)

	f := chFinding()
	f.SetChatMessageId(msgID.String())
	f.SetProjectId(authCtx.ProjectID.String())

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{f}))

	rows := chRows(t, ins)
	require.Len(t, rows, 1)
	require.Equal(t, msgID.String(), rows[0].ChatMessageID)
	require.Empty(t, rows[0].ChatID)
	require.Empty(t, rows[0].UserID)
	require.Empty(t, rows[0].ExternalUserID)
	require.Empty(t, rows[0].AssistantID)
}

func chMessagesInsertedPoint(t *testing.T, reader *sdkmetric.ManualReader) metricdata.DataPoint[int64] {
	t.Helper()
	return chCounterPoint(t, reader, "gram.risk_findings.ch_messages_inserted")
}

func chFilteredPoint(t *testing.T, reader *sdkmetric.ManualReader) metricdata.DataPoint[int64] {
	t.Helper()
	return chCounterPoint(t, reader, "gram.risk_findings.ch_filtered")
}

func chCounterPoint(t *testing.T, reader *sdkmetric.ManualReader, metricName string) metricdata.DataPoint[int64] {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))

	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricName {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.Truef(t, ok, "metric %q is %T, not Sum[int64]", metricName, m.Data)
			require.Len(t, sum.DataPoints, 1)
			return sum.DataPoints[0]
		}
	}

	require.Failf(t, "metric not found", "missing metric %q", metricName)
	return metricdata.DataPoint[int64]{}
}

// Carried attribution is producer-asserted, so the writer applies the same
// tenancy rule as the anchor lookups: a chat outside the finding's project
// drops every chat-derived field while the finding and its execution metadata
// still land.
func TestFindingCHWriter_ProcessBatch_CarriedChatMustBelongToProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	slug := "carried-attr-" + uuid.New().String()[:8]
	otherProject, err := projectsRepo.New(ti.conn).CreateProject(ctx, projectsRepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	queries := riskrepo.New(ti.conn)
	ownChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("own-user"),
		ExternalUserID: conv.ToPGText("own-user@example.com"),
	})
	require.NoError(t, err)
	foreignChatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      otherProject.ID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("foreign-user"),
		ExternalUserID: conv.ToPGText("foreign-user@example.com"),
	})
	require.NoError(t, err)

	ins := &fakeCHInserter{}
	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)

	carried := func(chatID string) *riskv1.Finding {
		f := chFinding()
		f.SetChatMessageId("")
		f.SetProjectId(authCtx.ProjectID.String())
		f.SetAttribution(riskv1.Finding_Attribution_builder{
			ChatId:         new(chatID),
			UserId:         new("carried-user"),
			ExternalUserId: new("carried-user@example.com"),
			AssistantId:    new(uuid.NewString()),
			ChatSource:     new("claude-code"),
			Team:           new("security"),
			UserEmail:      new("carried-user@example.com"),
		}.Build())
		f.SetExecution(riskv1.Finding_Execution_builder{
			ExecutionId: new("execution"),
			McpServerId: new("server"),
			ToolName:    new("run"),
			Phase:       new("request"),
		}.Build())
		return f
	}
	own := carried(ownChatID.String())
	foreign := carried(foreignChatID.String())
	malformed := carried("not-a-chat-id")

	requireNoRejects(t, processBatch(t, w, ctx, []*riskv1.Finding{own, foreign, malformed}))
	rows := chRows(t, ins)
	require.Len(t, rows, 3)
	byID := make(map[string]chrepo.RiskFindingRow, len(rows))
	for _, row := range rows {
		byID[row.ID.String()] = row
	}

	ownRow := byID[own.GetId()]
	require.Equal(t, ownChatID.String(), ownRow.ChatID)
	require.Equal(t, "carried-user", ownRow.UserID)
	require.Equal(t, "security", ownRow.Team)

	for _, f := range []*riskv1.Finding{foreign, malformed} {
		row := byID[f.GetId()]
		require.Empty(t, row.ChatID)
		require.Empty(t, row.UserID)
		require.Empty(t, row.ExternalUserID)
		require.Empty(t, row.AssistantID)
		require.Empty(t, row.ChatSource)
		require.Empty(t, row.Team)
		require.Empty(t, row.UserEmail)
		require.Equal(t, "server", row.MCPServerID, "execution metadata survives an unverifiable chat")
		require.Equal(t, "run", row.ToolName)
	}
}

func TestFindingCHWriter_ProcessBatch_RedeliversYoungFindingWithUnresolvedMessage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	queries := riskrepo.New(ti.conn)
	chatID, err := queries.CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText("chat-user"),
		ExternalUserID: conv.ToPGText("chat-user@example.com"),
	})
	require.NoError(t, err)
	msgID, err := queries.CreateChatMessageForTest(t.Context(), riskrepo.CreateChatMessageForTestParams{
		ChatID:         chatID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Content:        "hello",
		UserID:         conv.ToPGText("msg-user"),
		ExternalUserID: conv.ToPGText("msg-user@example.com"),
	})
	require.NoError(t, err)

	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, testPepperVersion, map[string][]byte{testPepperVersion: testPepperKey}))
	require.NoError(t, err)

	scannedAt := time.Date(2026, 6, 27, 12, 30, 0, 0, time.UTC)
	newFinding := func(chatMessageID string) *riskv1.Finding {
		f := chFinding()
		f.SetCreatedAt(scannedAt.Format(time.RFC3339))
		f.SetChatMessageId(chatMessageID)
		f.SetProjectId(authCtx.ProjectID.String())
		return f
	}

	// Within the window: the finding whose message is missing nacks on its
	// own, the resolvable one in the same batch still lands attributed.
	resolved := newFinding(msgID.String())
	missing := newFinding(uuid.Must(uuid.NewV7()).String())

	ins := &fakeCHInserter{}
	w := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins, fp, testPresetLibrary(t), nil)
	w.SetClock(func() time.Time { return scannedAt.Add(30 * time.Second) })

	failed := processBatch(t, w, ctx, []*riskv1.Finding{resolved, missing})
	require.NoError(t, failed[0])
	require.Error(t, failed[1])

	rows := chRows(t, ins)
	require.Len(t, rows, 1)
	require.Equal(t, resolved.GetId(), rows[0].ID.String())
	require.Equal(t, chatID.String(), rows[0].ChatID)
	require.Equal(t, "msg-user", rows[0].UserID)

	// Past the window: the miss is final and the finding lands unattributed
	// rather than redelivering forever.
	ins2 := &fakeCHInserter{}
	w2 := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins2, fp, testPresetLibrary(t), nil)
	w2.SetClock(func() time.Time { return scannedAt.Add(5 * time.Minute) })

	requireNoRejects(t, processBatch(t, w2, ctx, []*riskv1.Finding{missing}))
	rows2 := chRows(t, ins2)
	require.Len(t, rows2, 1)
	require.Empty(t, rows2[0].ChatID)
	require.Empty(t, rows2[0].UserID)

	// A message found in another project is a final answer, not a miss: the
	// young finding lands unattributed instead of redelivering.
	foreign := newFinding(msgID.String())
	foreign.SetProjectId(uuid.NewString())
	ins3 := &fakeCHInserter{}
	w3 := risk.NewFindingCHWriter(testenv.NewLogger(t), ti.conn, testenv.NewMeterProvider(t), ins3, fp, testPresetLibrary(t), nil)
	w3.SetClock(func() time.Time { return scannedAt.Add(30 * time.Second) })

	requireNoRejects(t, processBatch(t, w3, ctx, []*riskv1.Finding{resolved, foreign}))
	require.Len(t, chRows(t, ins3), 2)
}
