package mcpmetrics

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
)

// InstrumentMCPRequestRejected is the OTel instrument name for the counter of
// requests rejected before dispatch, by the Session OAuth authentication gate
// or by request validation.
const InstrumentMCPRequestRejected = "mcp.request.rejected"

const (
	// InstrumentMCPGatewayAdmission counts completed gateway admission decisions.
	InstrumentMCPGatewayAdmission = "mcp.gateway.admission"
	// InstrumentMCPAgentGatewayRequest counts authenticated legacy agent gateway requests.
	InstrumentMCPAgentGatewayRequest = "mcp.agent_gateway.request"
)

// InstrumentOAuthIDJAGExchange is the OTel instrument name for the counter of
// ID-JAG redemptions (jwt-bearer grant) by outcome and rejection reason. Only redemptions that
// reach the jwt-bearer grant handler are counted, plus a shared token
// endpoint's refusal of one naming no resource. Refusals during client
// authentication, client admission, AI tool blocking, or another shared
// resource check happen earlier and are not counted.
const InstrumentOAuthIDJAGExchange = "oauth.id_jag.exchange"

// InstrumentOAuthIDJAGReleaseFailed counts assertions a failed exchange could not give back.
const InstrumentOAuthIDJAGReleaseFailed = "oauth.id_jag.release_failed"

// RequestRejectionReason is the closed set of reasons [Metrics] records on
// mcp.request.rejected under gram.mcp.rejection_reason. It stays coarse so
// the counter's per-server URL dimension does not multiply into many series.
type RequestRejectionReason string

const (
	// RequestRejectionReasonAuthentication: the Session OAuth gate rejected
	// the request; gram.oauth.failure_reason carries the detail.
	RequestRejectionReasonAuthentication RequestRejectionReason = "authentication"

	// RequestRejectionReasonHeaderMismatch: an MCP standard request header
	// was missing, malformed, or disagreed with the body (-32020).
	RequestRejectionReasonHeaderMismatch RequestRejectionReason = "header_mismatch"

	// RequestRejectionReasonMetadataInvalid: required per-request `_meta`
	// was missing or malformed (-32602).
	RequestRejectionReasonMetadataInvalid RequestRejectionReason = "metadata_invalid"

	// RequestRejectionReasonProtocolVersionUnsupported: the declared protocol
	// revision is outside the surface's supported set (-32022). These
	// requests are also counted by mcp.request.protocol_version_rejected.
	RequestRejectionReasonProtocolVersionUnsupported RequestRejectionReason = "protocol_version_unsupported"
)

// InstrumentMCPProtocolVersionRejected is the OTel instrument name for the
// counter of otherwise valid requests rejected before authentication because
// their declared protocol revision is outside the terminating surface's
// supported set.
const InstrumentMCPProtocolVersionRejected = "mcp.request.protocol_version_rejected"

// InstrumentMCPSkillRead is the OTel instrument name for the counter of
// skill files served over MCP: one increment per successful `resources/read`
// of a `skill://` URI, a skill's SKILL.md or one of its supporting files.
const InstrumentMCPSkillRead = "mcp.skill.read"

// SkillResource is the closed set of skill files [Metrics.RecordSkillRead]
// tells apart on mcp.skill.read under gram.mcp.skill.resource.
type SkillResource string

const (
	// SkillResourceManifest: the skill's SKILL.md, the read that loads the
	// skill. It is recorded without the gram.mcp.skill.resource attribute, so
	// SKILL.md reads keep the series they had before supporting files were
	// served.
	SkillResourceManifest SkillResource = "manifest"

	// SkillResourceSupportingFile: a supporting file of the skill (a
	// scripts/, references/ or assets/ entry, or any other file beside
	// SKILL.md). It is not an activation.
	SkillResourceSupportingFile SkillResource = "supporting_file"
)

// SkillOrigin is the closed set of origins [Metrics.RecordSkillRead] records
// on mcp.skill.read under gram.mcp.skill.origin. It names where the served
// bytes came from, not which surface served them; the surface is a separate
// dimension because the platform surface may one day serve distributed
// skills too.
type SkillOrigin string

const (
	// SkillOriginDistribution: a managed skill reached the endpoint through
	// an active plugin skill distribution.
	SkillOriginDistribution SkillOrigin = "distribution"

	// SkillOriginEmbedded: a reviewed skill compiled into the server and
	// served by the platform toolset.
	SkillOriginEmbedded SkillOrigin = "embedded"
)

// OAuthFlowStage is the closed set of coarse stages at which a user-facing
// OAuth flow can terminally resolve to a non-completion outcome (failed or
// declined). It names the handler leg where the flow ended. Kept as a bounded
// enum — and deliberately decoupled from the free-form reason strings the
// handlers log — so the `gram.oauth.flow_stage` metric dimension stays
// low-cardinality. Add a value here only when a new terminal point is
// instrumented.
type OAuthFlowStage string

const (
	// OAuthFlowStageAuthorize: the flow died in /authorize after the challenge
	// was minted (e.g. building the IDP authorization URL failed, which
	// surfaces a misconfigured IDP).
	OAuthFlowStageAuthorize OAuthFlowStage = "authorize"
	// OAuthFlowStageIDPCallback: the flow ended on the private-toolset IDP
	// return leg (HandleIDPCallback) — an IDP error, a failed code exchange,
	// an org-membership denial, or the user cancelling at the IDP.
	OAuthFlowStageIDPCallback OAuthFlowStage = "idp_callback"
	// OAuthFlowStageConsent: the flow ended at the consent step (HandleConsent
	// POST) — the user declined, or the approval could not be persisted.
	OAuthFlowStageConsent OAuthFlowStage = "consent"
	// OAuthFlowStageToken: the authorization_code token exchange was rejected
	// (HandleToken). Refresh-token grants are NOT part of a flow and never
	// record here.
	OAuthFlowStageToken OAuthFlowStage = "token"
)

// RegistrationKind is how the inbound session client behind an OAuth flow came
// to exist, the `gram.inbound_session_client.registration_kind` dimension on the
// oauth.flow.* counters. It is read from the shape of the flow's client_id, so
// every stage can record it without loading the client row.
type RegistrationKind string

const (
	// RegistrationKindDCR: a client_id Speakeasy minted. That is an RFC 7591
	// dynamic registration, or an operator-created client, which shares its
	// client_id shape and storage.
	RegistrationKindDCR RegistrationKind = "dcr"

	// RegistrationKindCIMD: a URL-shaped client_id naming a Client ID
	// Metadata Document.
	RegistrationKindCIMD RegistrationKind = "cimd"

	// RegistrationKindOperator is reserved for operator-created clients,
	// which are counted as RegistrationKindDCR until their rows can be told
	// apart.
	RegistrationKindOperator RegistrationKind = "operator"

	// RegistrationKindFirstParty: a flow Speakeasy itself started, such as a
	// dashboard sign-in, whether or not it presents a client_id.
	RegistrationKindFirstParty RegistrationKind = "first_party"
)

// OAuthFlow carries the dimensions every oauth.flow.* point records. Each
// handler builds one as soon as it knows the flow's issuer, endpoint, and
// client_id, and passes it to every record call it makes.
type OAuthFlow struct {
	// IssuerID is the inbound session issuer the flow signs in to.
	IssuerID string

	// MCPSlug is the slug of the MCP endpoint the flow is for.
	MCPSlug string

	// RegistrationKind is how the flow's client came to exist.
	RegistrationKind RegistrationKind
}

// attributes returns the flow's attributes.
func (f OAuthFlow) attributes() []attribute.KeyValue {
	return append(oauthFlowDimensions(f.IssuerID, f.MCPSlug), attr.InboundSessionClientRegistrationKind(f.RegistrationKind))
}

// Metrics is the mcp service's full instrument set. A nil *Metrics is valid —
// metric recording becomes a no-op. Each method is also
// nil-instrument-safe, so a partially constructed value still records what it can.
type Metrics struct {
	// mcpInitializeCounter is the unsampled census of observed handshakes by
	// protocol revision. A counter rather than a span attribute because traces
	// are sampled and so cannot be counted, and separate from
	// mcpRequestDuration because that histogram carries a per-server URL
	// dimension this must not be multiplied by.
	mcpInitializeCounter metric.Int64Counter

	// requestCensus is the unsampled per-request census (mcp.request) emitted
	// at the JSON-RPC dispatch sites for the hosted and platform surfaces. The
	// remote/tunnel /mcp backends publish the same instrument from the
	// proxy's request interceptor, which constructs its own [RequestCounter].
	requestCensus *RequestCounter

	// metaMemberDispatchCounter counts proxied meta member dials by backend
	// kind and credential routing outcome. No per-gateway dimension: that
	// view lives in ClickHouse.
	metaMemberDispatchCounter metric.Int64Counter

	// mcpRequestRejectedCounter is the unsampled census of requests turned
	// away before dispatch, by the issuer gate or by request validation: the
	// population that never reaches requestCensus. It carries a per-server
	// URL because "which server is rejecting" is the operational question;
	// the URL is built from the resolved endpoint's path rather than the raw
	// request URL so an unauthenticated caller cannot mint series through the
	// query string.
	mcpRequestRejectedCounter     metric.Int64Counter
	mcpGatewayAdmissionCounter    metric.Int64Counter
	mcpAgentGatewayRequestCounter metric.Int64Counter

	// upstreamIssuerParityCounter counts comparisons of a server's column
	// outbound issuer against the one its client associations give, by
	// surface, site, outcome, and authoritative source.
	upstreamIssuerParityCounter metric.Int64Counter
	// upstreamIssuerReconsentCounter counts consent checks by whether taking
	// the outbound issuer from the other source would have forced a new consent.
	upstreamIssuerReconsentCounter metric.Int64Counter
	// metaStaleChoiceRefusalCounter counts gateway member calls and describes refused for a stale choice, by reason.
	metaStaleChoiceRefusalCounter metric.Int64Counter
	// mandatoryAuthzShadowCounter counts shadowed mandatory checks.
	mandatoryAuthzShadowCounter metric.Int64Counter

	// mcpProtocolVersionRejectedCounter partitions terminating-surface traffic
	// with requestCensus: rejected declarations land here before authentication,
	// while accepted declarations reach requestCensus at dispatch. Remote and
	// tunneled proxy traffic is outside this counter by design.
	mcpProtocolVersionRejectedCounter metric.Int64Counter

	// mcpSkillReadCounter is the unsampled census of skills served over MCP
	// (mcp.skill.read), by serving surface, skill origin, and, for supporting
	// files, the resource kind. It deliberately
	// carries no per-server, per-skill, or per-organization dimension: the
	// activation question ("are agents loading skills over MCP at all, and
	// from which surface?") needs fleet-wide aggregation, and per-skill
	// activation is recorded durably as skill observations instead.
	mcpSkillReadCounter metric.Int64Counter

	mcpToolCallCounter metric.Int64Counter
	mcpRequestDuration metric.Float64Histogram
	identityCoverage   *IdentityCoverageCounter

	// oauthFlow{Started,Completed,Failed,Declined}Counter instrument the
	// user-facing OAuth flow as a unit. They decompose a flow's terminal
	// outcome by intent:
	//   - started:   /authorize minted a challenge (fires once per flow).
	//   - completed: a token was issued (authorization_code grant succeeded).
	//   - failed:    the user wanted in but config/code/policy refused or
	//     errored (grant/PKCE/redirect mismatch, IDP error, org-membership
	//     denial, internal 5xx) — the alertable bucket, tagged by stage.
	//   - declined:  the user reached a decision point and chose "no" (consent
	//     deny, IDP access_denied) — the machinery worked; not alertable.
	// The remainder (started - completed - failed - declined) is silent
	// abandonment (user vanished mid-flow), observable only as a ratio gap.
	// The companion Datadog monitor can therefore alert on a clean signal
	// (failed/started, or completed/(completed+failed)) instead of per-URL
	// status.
	oauthFlowStartedCounter   metric.Int64Counter
	oauthFlowCompletedCounter metric.Int64Counter
	oauthFlowFailedCounter    metric.Int64Counter
	oauthFlowDeclinedCounter  metric.Int64Counter

	// connectionRefusalsWithoutRow counts requests with no proof of a real flow.
	// These write no connection attempt row and are not OAuth flow endings.
	connectionRefusalsWithoutRow metric.Int64Counter

	// oauthRefreshTokenReplayServedCounter counts refresh responses served from
	// the encrypted replay cache rather than by rotating the database session.
	oauthRefreshTokenReplayServedCounter metric.Int64Counter

	// oauthAuthorityUnavailableCounter counts transient private-authority lookup
	// failures. These remain retryable and are therefore intentionally separate
	// from the terminal oauth.flow.failed population.
	oauthAuthorityUnavailableCounter metric.Int64Counter

	// oauthResourceRejectedCounter counts RFC 8707 resource indicators a
	// shared authorization server refused, by issuer, reason, and stage.
	oauthResourceRejectedCounter metric.Int64Counter

	// oauthIDJAGExchangeCounter counts ID-JAG jwt-bearer redemptions by issuer,
	// outcome, and rejection reason.
	oauthIDJAGExchangeCounter metric.Int64Counter

	// oauthIDJAGReleaseFailedCounter counts assertions left spent by a failed release.
	oauthIDJAGReleaseFailedCounter metric.Int64Counter

	// tunnelPublicRejectedCounter counts anonymous public tunnel requests the
	// admission gate rejected with 429 before they reached the tunnel gateway.
	tunnelPublicRejectedCounter metric.Int64Counter

	// shutdownInterruptedCounter counts tool calls and resource reads the
	// gateway was running when the shutdown drain abandoned them, by MCP
	// method and tool kind. It carries no per-organization, per-server or
	// per-tool dimension: the question it answers is how often deploys cut
	// calls short, and the warning log names each one.
	shutdownInterruptedCounter metric.Int64Counter
}

// NewMetrics constructs every instrument the mcp service publishes. Each
// instrument creation failure is logged and leaves that instrument nil; the
// Record methods handle nil instruments so partial construction still
// produces a usable value.
func NewMetrics(meter metric.Meter, logger *slog.Logger) *Metrics {
	mcpGatewayAdmissionCounter, err := meter.Int64Counter(
		InstrumentMCPGatewayAdmission,
		metric.WithDescription("Gateway admission decisions by caller and gateway policy type"),
		metric.WithUnit("{decision}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create gateway admission counter", attr.SlogError(err))
	}

	mcpAgentGatewayRequestCounter, err := meter.Int64Counter(
		InstrumentMCPAgentGatewayRequest,
		metric.WithDescription("Authenticated agent gateway requests by organization and agent"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create agent gateway request counter", attr.SlogError(err))
	}

	mcpToolCallCounter, err := meter.Int64Counter(
		"mcp.tool.call",
		metric.WithDescription("MCP tool call"),
		metric.WithUnit("{call}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create mcp tool call counter", attr.SlogError(err))
	}

	mcpRequestDuration, err := meter.Float64Histogram(
		"mcp.request.duration",
		metric.WithDescription("Duration of MCP requests by server URL and public/private network surface"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.1, 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 240),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create mcp request duration", attr.SlogError(err))
	}

	metaMemberDispatchCounter, err := meter.Int64Counter(
		"mcp.meta.member.dispatch",
		metric.WithDescription("Proxied meta MCP member dispatch attempts by backend kind and credential routing outcome"),
		metric.WithUnit("{dispatch}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create meta member dispatch counter", attr.SlogError(err))
	}

	mcpInitializeCounter, err := meter.Int64Counter(
		"mcp.initialize",
		metric.WithDescription("MCP handshakes observed, by requested and negotiated protocol revision"),
		metric.WithUnit("{handshake}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create mcp initialize counter", attr.SlogError(err))
	}

	oauthFlowStartedCounter, err := meter.Int64Counter(
		"oauth.flow.started",
		metric.WithDescription("User-facing OAuth flow initiated at /authorize"),
		metric.WithUnit("{flow}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth flow started counter", attr.SlogError(err))
	}

	oauthFlowCompletedCounter, err := meter.Int64Counter(
		"oauth.flow.completed",
		metric.WithDescription("User-facing OAuth flow completed via successful authorization_code token exchange"),
		metric.WithUnit("{flow}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth flow completed counter", attr.SlogError(err))
	}

	oauthFlowFailedCounter, err := meter.Int64Counter(
		"oauth.flow.failed",
		metric.WithDescription("User-facing OAuth flow terminally failed after a challenge was minted (config/code/policy)"),
		metric.WithUnit("{flow}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth flow failed counter", attr.SlogError(err))
	}

	connectionRefusalsWithoutRow, err := meter.Int64Counter(
		"mcp.connection.refusals_without_row",
		metric.WithDescription("Sign-in requests refused with no proof of a real flow, so no connection attempt row was written."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName("mcp.connection.refusals_without_row"), attr.SlogError(err))
	}

	oauthFlowDeclinedCounter, err := meter.Int64Counter(
		"oauth.flow.declined",
		metric.WithDescription("User-facing OAuth flow declined by the user at a decision point (consent deny, IDP access_denied)"),
		metric.WithUnit("{flow}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth flow declined counter", attr.SlogError(err))
	}

	oauthRefreshTokenReplayServedCounter, err := meter.Int64Counter(
		"oauth.refresh_token.replay.served",
		metric.WithDescription("OAuth refresh-token responses served from the replay cache"),
		metric.WithUnit("{response}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth refresh token replay served counter", attr.SlogError(err))
	}

	oauthAuthorityUnavailableCounter, err := meter.Int64Counter(
		"oauth.authority.unavailable",
		metric.WithDescription("Retryable private OAuth endpoint authority lookup failures by issuer, MCP slug, and OAuth flow stage"),
		metric.WithUnit("{failure}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth authority unavailable counter", attr.SlogError(err))
	}

	oauthResourceRejectedCounter, err := meter.Int64Counter(
		"oauth.resource.rejected",
		metric.WithDescription("RFC 8707 resource indicators a shared authorization server refused, by issuer, reason, and OAuth flow stage"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create oauth resource rejected counter", attr.SlogError(err))
	}

	oauthIDJAGExchangeCounter, err := meter.Int64Counter(
		InstrumentOAuthIDJAGExchange,
		metric.WithDescription("ID-JAG redemptions reaching Speakeasy's jwt-bearer grant handler, by inbound session issuer, outcome, and rejection reason; refusals during client authentication, client admission, AI tool blocking, or a shared token endpoint's resource check happen earlier and are not counted, except a request naming no resource"),
		metric.WithUnit("{exchange}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create metric", attr.SlogMetricName(InstrumentOAuthIDJAGExchange), attr.SlogError(err))
	}

	oauthIDJAGReleaseFailedCounter, err := meter.Int64Counter(
		InstrumentOAuthIDJAGReleaseFailed,
		metric.WithDescription("ID-JAG assertions a failed exchange could not return to unused, so their retry is refused as a replay"),
		metric.WithUnit("{assertion}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create metric", attr.SlogMetricName(InstrumentOAuthIDJAGReleaseFailed), attr.SlogError(err))
	}

	mcpRequestRejectedCounter, err := meter.Int64Counter(
		InstrumentMCPRequestRejected,
		metric.WithDescription("MCP requests rejected before dispatch by the Session OAuth authentication gate or by request validation, by rejection reason, OAuth failure reason, server URL, serving surface, and public/private network surface"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create metric", attr.SlogMetricName(InstrumentMCPRequestRejected), attr.SlogError(err))
	}

	mcpProtocolVersionRejectedCounter, err := meter.Int64Counter(
		InstrumentMCPProtocolVersionRejected,
		metric.WithDescription("MCP requests rejected before authentication because the declared protocol revision is unsupported, by revision, method, serving surface, and public/private network surface"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create metric", attr.SlogMetricName(InstrumentMCPProtocolVersionRejected), attr.SlogError(err))
	}

	mcpSkillReadCounter, err := meter.Int64Counter(
		InstrumentMCPSkillRead,
		metric.WithDescription("Skill files served over MCP through resources/read of a skill:// URI, by serving surface, skill origin, public/private network surface, and gram.mcp.skill.resource=supporting_file for files other than SKILL.md"),
		metric.WithUnit("{read}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create metric", attr.SlogMetricName(InstrumentMCPSkillRead), attr.SlogError(err))
	}

	upstreamIssuerParityCounter, err := meter.Int64Counter(
		"mcp.upstream_issuer.parity",
		metric.WithDescription("Comparisons of an MCP server's column outbound issuer against its client associations' provider, by surface, site, outcome, and authoritative source"),
		metric.WithUnit("{comparison}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create outbound issuer parity counter", attr.SlogError(err))
	}

	upstreamIssuerReconsentCounter, err := meter.Int64Counter(
		"mcp.upstream_issuer.reconsent_forecast",
		metric.WithDescription("Consent checks by whether taking the outbound issuer from the other source would force a new consent, by site and outcome"),
		metric.WithUnit("{check}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create outbound issuer re-consent forecast counter", attr.SlogError(err))
	}

	metaStaleChoiceRefusalCounter, err := meter.Int64Counter(
		"mcp.meta.stale_choice_refusal",
		metric.WithDescription("Calls and describes on a gateway member refused because its stored connection choice is stale, by reason"),
		metric.WithUnit("{attempt}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create meta stale choice refusal counter", attr.SlogError(err))
	}

	mandatoryAuthzShadowCounter, err := meter.Int64Counter(
		"mcp.authz.mandatory_shadow",
		metric.WithDescription("Shadowed mandatory server and auth client checks beside today's decision, by organization, surface, caller, both outcomes, policy source and deny reason"),
		metric.WithUnit("{check}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create mandatory authz shadow counter", attr.SlogError(err))
	}

	tunnelPublicRejectedCounter, err := meter.Int64Counter(
		"mcp.tunnel_public.rejected",
		metric.WithDescription("Anonymous public tunnel requests rejected before proxying, by MCP server and reason"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create tunnel public rejected counter", attr.SlogError(err))
	}

	shutdownInterruptedCounter, err := meter.Int64Counter(
		"mcp.tool_call.shutdown_interrupted",
		metric.WithDescription("Tool calls and resource reads abandoned by the shutdown drain, by MCP method and tool kind"),
		metric.WithUnit("{call}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "failed to create shutdown interrupted counter", attr.SlogError(err))
	}

	return &Metrics{
		mcpToolCallCounter:                   mcpToolCallCounter,
		mcpRequestDuration:                   mcpRequestDuration,
		mcpInitializeCounter:                 mcpInitializeCounter,
		metaMemberDispatchCounter:            metaMemberDispatchCounter,
		mcpRequestRejectedCounter:            mcpRequestRejectedCounter,
		mcpGatewayAdmissionCounter:           mcpGatewayAdmissionCounter,
		mcpAgentGatewayRequestCounter:        mcpAgentGatewayRequestCounter,
		upstreamIssuerParityCounter:          upstreamIssuerParityCounter,
		upstreamIssuerReconsentCounter:       upstreamIssuerReconsentCounter,
		metaStaleChoiceRefusalCounter:        metaStaleChoiceRefusalCounter,
		mandatoryAuthzShadowCounter:          mandatoryAuthzShadowCounter,
		mcpProtocolVersionRejectedCounter:    mcpProtocolVersionRejectedCounter,
		mcpSkillReadCounter:                  mcpSkillReadCounter,
		requestCensus:                        NewRequestCounter(meter, logger),
		identityCoverage:                     NewIdentityCoverageCounter(meter, logger),
		oauthFlowStartedCounter:              oauthFlowStartedCounter,
		oauthFlowCompletedCounter:            oauthFlowCompletedCounter,
		oauthFlowFailedCounter:               oauthFlowFailedCounter,
		oauthFlowDeclinedCounter:             oauthFlowDeclinedCounter,
		connectionRefusalsWithoutRow:         connectionRefusalsWithoutRow,
		oauthRefreshTokenReplayServedCounter: oauthRefreshTokenReplayServedCounter,
		oauthAuthorityUnavailableCounter:     oauthAuthorityUnavailableCounter,
		oauthResourceRejectedCounter:         oauthResourceRejectedCounter,
		oauthIDJAGExchangeCounter:            oauthIDJAGExchangeCounter,
		oauthIDJAGReleaseFailedCounter:       oauthIDJAGReleaseFailedCounter,
		tunnelPublicRejectedCounter:          tunnelPublicRejectedCounter,
		shutdownInterruptedCounter:           shutdownInterruptedCounter,
	}
}

// RecordGatewayAdmission counts one completed shared gateway admission decision.
func (m *Metrics) RecordGatewayAdmission(ctx context.Context, callerKind, gatewayType string, admitted bool, refusalReason string) {
	if m == nil || m.mcpGatewayAdmissionCounter == nil {
		return
	}
	outcome := "refused"
	if admitted {
		outcome = "admitted"
	}
	attrs := []attribute.KeyValue{
		attr.McpGatewayCallerKind(callerKind),
		attr.McpGatewayType(gatewayType),
		attr.Outcome(outcome),
	}
	if !admitted {
		attrs = append(attrs, attr.McpGatewayRefusalReason(refusalReason))
	}
	m.mcpGatewayAdmissionCounter.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordAgentGatewayRequest counts one authenticated request to the legacy agent gateway.
func (m *Metrics) RecordAgentGatewayRequest(ctx context.Context, organizationID, agentID string) {
	if m == nil || m.mcpAgentGatewayRequestCounter == nil {
		return
	}
	m.mcpAgentGatewayRequestCounter.Add(ctx, 1, metric.WithAttributes(
		attr.OrganizationID(organizationID),
		attr.AgentID(agentID),
	))
}

// RecordShutdownInterrupted counts one tool call or resource read the
// shutdown drain abandoned. method is the MCP method that ran it and toolKind
// the kind of tool or resource the gateway was calling.
func (m *Metrics) RecordShutdownInterrupted(ctx context.Context, method string, toolKind string) {
	if m == nil || m.shutdownInterruptedCounter == nil {
		return
	}

	m.shutdownInterruptedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.McpMethod(method),
		attr.ToolCallKind(toolKind),
	))
}

// TunnelPublicRejectReason is the closed set of pre-proxy rejection causes on
// the anonymous public tunnel path. Bounded so the metric dimension stays
// low-cardinality; add a value only when a new admission gate is instrumented.
type TunnelPublicRejectReason string

const (
	// TunnelPublicRejectRequestRate: the per-tunnel all-request bucket was empty.
	TunnelPublicRejectRequestRate TunnelPublicRejectReason = "request_rate"
	// TunnelPublicRejectInitializeRate: the per-tunnel initialize bucket was empty.
	TunnelPublicRejectInitializeRate TunnelPublicRejectReason = "initialize_rate"
	// TunnelPublicRejectSessionCapacity: the tunnel is at its live anonymous
	// session cap.
	TunnelPublicRejectSessionCapacity TunnelPublicRejectReason = "session_capacity"
)

// RecordTunnelPublicRejection counts one anonymous public tunnel request the
// admission gate rejected with 429 before it reached the tunnel gateway.
// ratelimit.decisions already counts limiter throttles by limiter name; this
// counter adds the endpoint slug and the rejection reason (which also covers
// the session cap, not a limiter) so a saturated tunnel is attributable.
func (m *Metrics) RecordTunnelPublicRejection(ctx context.Context, mcpSlug string, reason TunnelPublicRejectReason) {
	if m == nil || m.tunnelPublicRejectedCounter == nil {
		return
	}

	m.tunnelPublicRejectedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.ToolsetMCPSlug(mcpSlug),
		attr.TunnelPublicRejectionReason(string(reason)),
	))
}

// RecordMCPToolCall omits an empty mcpServerID; each URL fronts one server, so series stay bounded.
func (m *Metrics) RecordMCPToolCall(ctx context.Context, orgID string, mcpURL string, mcpServerID string, toolName string) {
	if m == nil || m.mcpToolCallCounter == nil {
		return
	}

	kv := []attribute.KeyValue{
		attr.McpURL(mcpURL),
		attr.ToolName(toolName),
		attr.OrganizationID(orgID),
	}
	if mcpServerID != "" {
		kv = append(kv, attr.McpServerID(mcpServerID))
	}
	m.mcpToolCallCounter.Add(ctx, 1, metric.WithAttributes(kv...))
}

// RecordSkillRead counts one file of a skill served over MCP: a
// `resources/read` of a `skill://` URI on the given surface, from the given
// origin. A SKILL.md read carries no gram.mcp.skill.resource attribute, so
// its series are the ones the counter has always had; a supporting-file read
// carries gram.mcp.skill.resource=supporting_file. Reads that fail (unknown
// URI, caller not assigned, extension not enabled) are not counted; they stay
// on the span. Like `mcp.request` it carries the network surface so
// private-network and public activation can be told apart, and nothing per
// server or per skill.
func (m *Metrics) RecordSkillRead(ctx context.Context, surface Surface, origin SkillOrigin, resource SkillResource) {
	if m == nil || m.mcpSkillReadCounter == nil {
		return
	}

	attrs := []attribute.KeyValue{
		attr.McpSurface(string(surface)),
		attr.McpSkillOrigin(origin),
		attr.NetworkSurface(NetworkSurfaceFromContext(ctx)),
	}
	if resource == SkillResourceSupportingFile {
		attrs = append(attrs, attr.McpSkillResource(resource))
	}
	m.mcpSkillReadCounter.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordKillswitchIdentityCoverage records the bounded coverage classes for
// one tools/call observed at a registered MCP checkpoint.
func (m *Metrics) RecordKillswitchIdentityCoverage(ctx context.Context, surface KillswitchCoverageSurface, identity KillswitchIdentityClass, resource KillswitchResourceClass) {
	if m == nil {
		return
	}
	m.identityCoverage.Record(ctx, surface, identity, resource)
}

// RecordMCPInitialize counts one observed MCP handshake, dimensioned by the
// protocol revision the client requested and the one it was answered with.
//
// This is deliberately a counter and deliberately carries no per-server
// dimension. Traces are sampled at a low fixed rate service-wide, so span
// attributes answer "what version was this failing request?" but cannot answer
// "how many clients are still on 2024-11-05?" — which is the census question
// protocol-version gating decisions depend on. Omitting gram.mcp.url keeps this
// instrument aggregatable across the whole fleet and keeps its series count
// bounded to the version cross-product.
//
// Both dimensions are clamped to the known revision set so a hostile or broken
// client cannot mint unbounded series; the unclamped values remain on the span.
// Both are always recorded, so a breakdown by version accounts for every
// handshake — including clients that named an unknown revision or none at all,
// which are the two cohorts most likely to break under a version ceiling.
func (m *Metrics) RecordMCPInitialize(ctx context.Context, requested, negotiated string) {
	if m == nil || m.mcpInitializeCounter == nil {
		return
	}

	m.mcpInitializeCounter.Add(ctx, 1, metric.WithAttributes(
		attr.MCPRequestedProtocolVersion(mcpversions.Clamp(mcpversions.Sanitize(requested))),
		attr.MCPNegotiatedProtocolVersion(mcpversions.Clamp(mcpversions.Sanitize(negotiated))),
	))
}

// RecordMCPRequest counts one dispatched MCP request on the per-request
// census, dimensioned by clamped protocol revision, clamped method, and
// surface. The census semantics — what counts, what the version dimension
// means, and how this relates to `mcp.initialize` and `mcp.request.duration` —
// are documented on [RequestCounter.Record], which the remote proxy's
// interceptor invokes directly for the proxied traffic that never reaches the
// mcp dispatch.
func (m *Metrics) RecordMCPRequest(ctx context.Context, protocolVersion, method string, surface Surface) {
	if m == nil {
		return
	}

	m.requestCensus.Record(ctx, protocolVersion, method, surface)
}

// RecordMCPProtocolVersionRejected counts one parsed, non-initialize request
// rejected before authentication because its declared revision is outside the
// terminating surface's supported set. Its bounded dimensions match the
// request census, so accepted and version-rejected traffic can be combined
// without introducing client-controlled cardinality.
func (m *Metrics) RecordMCPProtocolVersionRejected(ctx context.Context, protocolVersion, method string, surface Surface) {
	if m == nil || m.mcpProtocolVersionRejectedCounter == nil {
		return
	}

	m.mcpProtocolVersionRejectedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.MCPNegotiatedProtocolVersion(mcpversions.Clamp(mcpversions.Sanitize(protocolVersion))),
		attr.McpMethod(mcprequests.ClampMethod(method)),
		attr.McpSurface(string(surface)),
		attr.NetworkSurface(NetworkSurfaceFromContext(ctx)),
	))
}

// UpstreamIssuerParity is one comparison of a server's column outbound issuer
// against its associations' provider. Every field is a closed set; there is
// no organization label because every organization reports.
type UpstreamIssuerParity struct {
	// Surface is the serving surface the comparison ran on.
	Surface string

	// Site is the code site within the surface.
	Site string

	// Outcome is how the two sources compared.
	Outcome string

	// Source is which outbound issuer was authoritative: column or associations.
	Source string
}

// RecordUpstreamIssuerParity counts one outbound issuer comparison.
func (m *Metrics) RecordUpstreamIssuerParity(ctx context.Context, p UpstreamIssuerParity) {
	if m == nil || m.upstreamIssuerParityCounter == nil {
		return
	}
	m.upstreamIssuerParityCounter.Add(ctx, 1, metric.WithAttributes(
		attr.UpstreamIssuerSurface(p.Surface),
		attr.UpstreamIssuerSite(p.Site),
		attr.UpstreamIssuerOutcome(p.Outcome),
		attr.UpstreamIssuerSource(p.Source),
	))
}

// RecordUpstreamIssuerReconsent counts one consent check of the re-consent
// forecast. Sites and outcomes are closed sets.
func (m *Metrics) RecordUpstreamIssuerReconsent(ctx context.Context, site, outcome string) {
	if m == nil || m.upstreamIssuerReconsentCounter == nil {
		return
	}
	m.upstreamIssuerReconsentCounter.Add(ctx, 1, metric.WithAttributes(
		attr.UpstreamIssuerSite(site),
		attr.UpstreamIssuerOutcome(outcome),
	))
}

// RecordMetaStaleChoiceRefusal counts one call or describe refused for a stale choice. Reasons are a closed set.
func (m *Metrics) RecordMetaStaleChoiceRefusal(ctx context.Context, reason string) {
	if m == nil || m.metaStaleChoiceRefusalCounter == nil {
		return
	}
	m.metaStaleChoiceRefusalCounter.Add(ctx, 1, metric.WithAttributes(attr.AuthClientReason(reason)))
}

// MandatoryAuthzShadow is one shadowed mandatory check. Every field but
// OrganizationID is a closed set, and organizations only report while the
// shadow flag targets them, so the series stay bounded.
type MandatoryAuthzShadow struct {
	OrganizationID string
	Surface        string
	Caller         string
	Principal      string
	LegacyAllowed  bool
	// LegacyAuthCeiling separates coverage resting on a pre-version-5
	// credential's derived auth client ceiling from explicit grants.
	LegacyAuthCeiling bool
	Outcome           string
	Source            string
	Reason            string
}

// RecordMandatoryAuthzShadow counts one shadowed mandatory check.
func (m *Metrics) RecordMandatoryAuthzShadow(ctx context.Context, shadow MandatoryAuthzShadow) {
	if m == nil || m.mandatoryAuthzShadowCounter == nil {
		return
	}
	m.mandatoryAuthzShadowCounter.Add(ctx, 1, metric.WithAttributes(
		attr.OrganizationID(shadow.OrganizationID),
		attr.MandatoryAuthzSurface(shadow.Surface),
		attr.MandatoryAuthzCaller(shadow.Caller),
		attr.MandatoryAuthzPrincipal(shadow.Principal),
		attr.MandatoryAuthzLegacyAllowed(shadow.LegacyAllowed),
		attr.MandatoryAuthzLegacyAuthCeiling(shadow.LegacyAuthCeiling),
		attr.MandatoryAuthzOutcome(shadow.Outcome),
		attr.MandatoryAuthzSource(shadow.Source),
		attr.MandatoryAuthzReason(shadow.Reason),
	))
}

// RecordMCPRequestRejected counts one MCP request the Session OAuth
// authentication gate turned away before dispatch, under the rejection reason
// [RequestRejectionReasonAuthentication]. reason is the closed set
// the gate logs under gram.oauth.failure_reason; mcpURL is the same
// gram.mcp.url key `mcp.request.duration` and `mcp.tool.call` carry, so every
// per-server MCP metric groups the same way; surface is the same value the
// `mcp.request` census carries, so `rejected / (rejected + request)` is well
// defined per surface.
//
// Rejected requests are absent from every other instrument: the census and
// the duration histogram record after the gate has passed a request. This
// counter therefore partitions traffic at the gate rather than overlapping
// with them.
func (m *Metrics) RecordMCPRequestRejected(ctx context.Context, reason string, mcpURL string, surface Surface) {
	if m == nil || m.mcpRequestRejectedCounter == nil {
		return
	}

	m.mcpRequestRejectedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.McpRejectionReason(RequestRejectionReasonAuthentication),
		attr.OAuthFailureReason(reason),
		attr.McpURL(mcpURL),
		attr.McpSurface(string(surface)),
		attr.NetworkSurface(NetworkSurfaceFromContext(ctx)),
	))
}

// RecordMCPRequestValidationRejected counts one MCP request rejected before
// dispatch because it failed request validation. It shares
// mcp.request.rejected with the authentication gate, so a single query by
// gram.mcp.rejection_reason answers how often, and why, each server refuses
// requests; mcpURL and surface follow [Metrics.RecordMCPRequestRejected].
func (m *Metrics) RecordMCPRequestValidationRejected(ctx context.Context, reason RequestRejectionReason, mcpURL string, surface Surface) {
	if m == nil || m.mcpRequestRejectedCounter == nil {
		return
	}

	m.mcpRequestRejectedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.McpRejectionReason(reason),
		attr.McpURL(mcpURL),
		attr.McpSurface(string(surface)),
		attr.NetworkSurface(NetworkSurfaceFromContext(ctx)),
	))
}

// RecordMCPRequestDuration records one dispatched request's duration. The
// method label is clamped to the known method set: it is client-supplied
// JSON-RPC input, and unclamped it would let a client mint unbounded series
// against a histogram that already carries a per-server URL dimension. The
// histogram count by URL and network surface shows public/private traffic per
// endpoint without another per-server counter. Empty mcpServerID is omitted.
func (m *Metrics) RecordMCPRequestDuration(ctx context.Context, mcpMethod string, mcpURL string, mcpServerID string, duration time.Duration) {
	if m == nil || m.mcpRequestDuration == nil {
		return
	}

	kv := []attribute.KeyValue{
		attr.McpMethod(mcprequests.ClampMethod(mcpMethod)),
		attr.McpURL(mcpURL),
		attr.NetworkSurface(NetworkSurfaceFromContext(ctx)),
	}
	if mcpServerID != "" {
		kv = append(kv, attr.McpServerID(mcpServerID))
	}

	m.mcpRequestDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(kv...))
}

// oauthFlowDimensions are the low-cardinality attributes shared by every
// OAuth flow counter — enough to group by OAuth configuration without tagging
// per-flow / per-user / per-client values (those belong in logs, not metrics).
func oauthFlowDimensions(issuerID, mcpSlug string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attr.UserSessionIssuerID(issuerID),
		attr.ToolsetMCPSlug(mcpSlug),
	}
}

// RecordOAuthFlowStarted records that a user-facing OAuth flow was initiated
// — emitted once per minted challenge at /authorize.
func (m *Metrics) RecordOAuthFlowStarted(ctx context.Context, flow OAuthFlow) {
	if m == nil || m.oauthFlowStartedCounter == nil {
		return
	}
	m.oauthFlowStartedCounter.Add(ctx, 1, metric.WithAttributes(flow.attributes()...))
}

// RecordOAuthFlowCompleted records that a user-facing OAuth flow resolved
// successfully — emitted when the authorization_code token exchange succeeds.
func (m *Metrics) RecordOAuthFlowCompleted(ctx context.Context, flow OAuthFlow) {
	if m == nil || m.oauthFlowCompletedCounter == nil {
		return
	}
	m.oauthFlowCompletedCounter.Add(ctx, 1, metric.WithAttributes(flow.attributes()...))
}

// RecordOAuthFlowFailed records that a user-facing OAuth flow terminally
// failed after a challenge was minted — the user wanted in but config, code,
// or policy refused or errored — tagged with the coarse stage where it died.
// Not emitted for pre-mint /authorize rejections (no started counted), for
// deliberate user declines (see RecordOAuthFlowDeclined), or for refresh_token
// grants (not part of a flow).
func (m *Metrics) RecordOAuthFlowFailed(ctx context.Context, flow OAuthFlow, stage OAuthFlowStage) {
	if m == nil || m.oauthFlowFailedCounter == nil {
		return
	}
	kv := append(flow.attributes(), attr.OAuthFlowStage(string(stage)))
	m.oauthFlowFailedCounter.Add(ctx, 1, metric.WithAttributes(kv...))
}

// RecordOAuthFlowDeclined records that a user-facing OAuth flow ended because
// the user deliberately declined at a decision point (consent deny, IDP
// access_denied), tagged with the coarse stage. The machinery worked; this is
// a user choice, not an errant config — kept separate from failed so the
// alertable failure signal stays clean.
func (m *Metrics) RecordOAuthFlowDeclined(ctx context.Context, flow OAuthFlow, stage OAuthFlowStage) {
	if m == nil || m.oauthFlowDeclinedCounter == nil {
		return
	}
	kv := append(flow.attributes(), attr.OAuthFlowStage(string(stage)))
	m.oauthFlowDeclinedCounter.Add(ctx, 1, metric.WithAttributes(kv...))
}

// RecordConnectionRefusalWithoutRow counts a sign-in request refused with no proof
// of a real flow. Reason is a fixed label.
func (m *Metrics) RecordConnectionRefusalWithoutRow(ctx context.Context, reason string) {
	if m == nil || m.connectionRefusalsWithoutRow == nil {
		return
	}
	m.connectionRefusalsWithoutRow.Add(ctx, 1, metric.WithAttributes(attr.OAuthFailureReason(reason)))
}

// RecordOAuthAuthorityUnavailable records a retryable private endpoint
// authority lookup failure. It is separate from terminal flow failures because
// the in-flight challenge or grant remains available for a later retry.
func (m *Metrics) RecordOAuthAuthorityUnavailable(ctx context.Context, issuerID, mcpSlug string, stage OAuthFlowStage) {
	if m == nil || m.oauthAuthorityUnavailableCounter == nil {
		return
	}
	kv := append(oauthFlowDimensions(issuerID, mcpSlug), attr.OAuthFlowStage(string(stage)))
	m.oauthAuthorityUnavailableCounter.Add(ctx, 1, metric.WithAttributes(kv...))
}

// RecordOAuthResourceRejected records an RFC 8707 resource indicator a shared
// authorization server refused. reason is one of a closed set of rejection
// reasons and issuerID is recorded only once the issuer has been resolved, so
// both dimensions stay bounded.
func (m *Metrics) RecordOAuthResourceRejected(ctx context.Context, issuerID, reason string, stage OAuthFlowStage) {
	if m == nil || m.oauthResourceRejectedCounter == nil {
		return
	}
	m.oauthResourceRejectedCounter.Add(ctx, 1, metric.WithAttributes(
		attr.UserSessionIssuerID(issuerID),
		attr.OAuthFailureReason(reason),
		attr.OAuthFlowStage(string(stage)),
	))
}

// RecordOAuthRefreshTokenReplayServed records a successful response from the
// refresh replay cache, dimensioned by issuer and MCP endpoint.
func (m *Metrics) RecordOAuthRefreshTokenReplayServed(ctx context.Context, issuerID, mcpSlug string) {
	if m == nil || m.oauthRefreshTokenReplayServedCounter == nil {
		return
	}
	m.oauthRefreshTokenReplayServedCounter.Add(ctx, 1, metric.WithAttributes(oauthFlowDimensions(issuerID, mcpSlug)...))
}

// MetaDispatchOutcome classifies how a meta member dispatch was credentialed.
type MetaDispatchOutcome string

const (
	// MetaDispatchCredentialed: a member-qualified credential was forwarded.
	MetaDispatchCredentialed MetaDispatchOutcome = "credentialed"
	// MetaDispatchAnonymous: no credential matched; the call went out bare.
	MetaDispatchAnonymous MetaDispatchOutcome = "anonymous"
	// MetaDispatchAmbiguous: several credentials claimed the member; the
	// dispatch failed closed.
	MetaDispatchAmbiguous MetaDispatchOutcome = "ambiguous"
)

// RecordMetaMemberDispatch counts one meta member dispatch.
func (m *Metrics) RecordMetaMemberDispatch(ctx context.Context, backend string, outcome MetaDispatchOutcome) {
	if m == nil || m.metaMemberDispatchCounter == nil {
		return
	}
	m.metaMemberDispatchCounter.Add(ctx, 1, metric.WithAttributes(
		attr.MetaMemberBackend(backend),
		attr.MetaDispatchOutcome(outcome),
	))
}
