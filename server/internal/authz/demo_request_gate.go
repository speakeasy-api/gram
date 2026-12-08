package authz

import (
	"context"
	"net/http"

	goa "goa.design/goa/v3/pkg"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// demoReadMethods lists the Goa methods that take a non-GET request but
// change nothing, so the read-only demo still allows them. Each entry is
// "<goa service>.<goa method>", as goa.ServiceKey and goa.MethodKey carry
// them. A method missing from this list is refused in the demo when it is
// called with anything but GET: a new write is refused by default, and a new
// read that uses POST must be added here. TestDemoReadMethodsExist keeps every
// entry pointing at a real route.
//
// Some entries do more than read when asked to (chat.summarize generates a
// summary when none is stored). Those handlers call RequireWritable before
// that part.
var demoReadMethods = map[string]struct{}{
	"agents.checkPolicyGrants":                                 {},
	"agents.checkServerAccess":                                 {},
	"analytics.dimensionValues":                                {},
	"analytics.query":                                          {},
	"analytics.signalFindings":                                 {},
	"assets.createSignedChatAttachmentURL":                     {},
	"businessMemories.searchBusinessMemories":                  {},
	"chat.generateTitle":                                       {},
	"chat.summarize":                                           {},
	"chat.summarizeToolCall":                                   {},
	"chatSessions.create":                                      {},
	"deployments.evaluateOpenAPIv3":                            {},
	"killswitches.batchUserBadges":                             {},
	"killswitches.previewOverlaps":                             {},
	"mcpConnectionHealth.getAttempt":                           {},
	"mcpConnectionHealth.getAttemptCounts":                     {},
	"mcpConnectionHealth.getSessionActivity":                   {},
	"mcpConnectionHealth.getSignInSummary":                     {},
	"mcpConnectionHealth.getSuspectedProblem":                  {},
	"mcpConnectionHealth.listAttempts":                         {},
	"mcpConnectionHealth.listDeniedClients":                    {},
	"mcpConnectionHealth.listProjectSuspectedProblems":         {},
	"mcpConnectionHealth.listSuspectedProblems":                {},
	"mcpMetadata.exportMcpMetadata":                            {},
	"organizationUserSessionIssuers.getIssuerMigratePreflight": {},
	"otel.getEventFacets":                                      {},
	"otel.getEventVolume":                                      {},
	"otel.listEventLog":                                        {},
	"remoteSessionClients.readEMA":                             {},
	"risk.getRiskPolicyBypassRequestTarget":                    {},
	"risk.getRiskPolicyChallenge":                              {},
	"risk.revealRiskResultPayload":                             {},
	"risk.unmaskRiskResult":                                    {},
	"spendRules.previewSpendRule":                              {},
	"telemetry.captureEvent":                                   {},
	"telemetry.getEmployeeDataFlowGraph":                       {},
	"telemetry.getHooksSummary":                                {},
	"telemetry.getMcpNetworkTraffic":                           {},
	"telemetry.getMcpServerActivity":                           {},
	"telemetry.getMetaMcpServerUsage":                          {},
	"telemetry.getObservabilityOverview":                       {},
	"telemetry.getOrgMcpServerActivity":                        {},
	"telemetry.getProjectGatewayOverview":                      {},
	"telemetry.getProjectGatewayUsage":                         {},
	"telemetry.getProjectMetricsSummary":                       {},
	"telemetry.getProjectOverview":                             {},
	"telemetry.getToolUsageClientToolBreakdown":                {},
	"telemetry.getToolUsageClients":                            {},
	"telemetry.getToolUsageFilterOptions":                      {},
	"telemetry.getToolUsageSummary":                            {},
	"telemetry.getToolUsageTargetTimeSeries":                   {},
	"telemetry.getToolUsageTargetToolBreakdown":                {},
	"telemetry.getToolUsageTargets":                            {},
	"telemetry.getToolUsageTotals":                             {},
	"telemetry.getToolUsageUserTimeSeries":                     {},
	"telemetry.getToolUsageUsers":                              {},
	"telemetry.getToolUsageUsersByTarget":                      {},
	"telemetry.getUnproxiedMcpServerClientUsage":               {},
	"telemetry.getUnproxiedMcpServerToolUsage":                 {},
	"telemetry.getUnproxiedMcpServerUsage":                     {},
	"telemetry.getUnproxiedMcpServerUserUsage":                 {},
	"telemetry.getUserMetricsSummary":                          {},
	"telemetry.listAttributeKeys":                              {},
	"telemetry.listFilterOptions":                              {},
	"telemetry.listHooksTraces":                                {},
	"telemetry.listSessions":                                   {},
	"telemetry.listToolUsageTraces":                            {},
	"telemetry.query":                                          {},
	"telemetry.queryTumDetails":                                {},
	"telemetry.searchChats":                                    {},
	"telemetry.searchLogs":                                     {},
	"telemetry.searchToolCalls":                                {},
	"telemetry.searchUsers":                                    {},
	"templates.renderTemplate":                                 {},
	"templates.renderTemplateByID":                             {},
}

// RequireWritableRequest refuses a Goa request that may change state when the
// caller is in the read-only demo organization. It runs once a request is
// authenticated, in every shared authorizer, so a write is refused even where
// its handler checks no write scope. A GET request, a method on the
// demoReadMethods list, and anything that is not a Goa HTTP request (a
// background job, or a route outside Goa that guards itself) pass.
func RequireWritableRequest(ctx context.Context) error {
	request, ok := contextvalues.GetRequestContext(ctx)
	if !ok || request == nil {
		return nil
	}
	switch request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	service, _ := ctx.Value(goa.ServiceKey).(string)
	method, _ := ctx.Value(goa.MethodKey).(string)
	if service == "" || method == "" {
		return nil
	}
	if _, ok := demoReadMethods[service+"."+method]; ok {
		return nil
	}
	return RequireWritable(ctx)
}

type readOnlyRefusalKey struct{}

// GateWritableRequest runs RequireWritableRequest and, when it refuses,
// returns a context that remembers the refusal. A Goa method with several
// security schemes tries the next scheme with that context when one fails; the
// shared authorizers call PriorReadOnlyRefusal first, so a demo session's
// write is answered with the read-only refusal and not with whatever the next
// scheme says about a missing API key.
func GateWritableRequest(ctx context.Context) (context.Context, error) {
	if err := RequireWritableRequest(ctx); err != nil {
		return context.WithValue(ctx, readOnlyRefusalKey{}, err), err
	}
	return ctx, nil
}

// PriorReadOnlyRefusal returns the read-only refusal an earlier security
// scheme of this request recorded, or nil.
func PriorReadOnlyRefusal(ctx context.Context) error {
	err, _ := ctx.Value(readOnlyRefusalKey{}).(error)
	return err
}
