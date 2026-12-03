import { IdentityLink } from "@/components/identity-link";
import { Link, useNavigate } from "react-router";
import { useOrganization } from "@/contexts/Auth";
import {
  StatTile,
  StatTileGroup,
  StatTileSkeleton,
} from "@/components/chart/stat-tile";
import { RankedBarList } from "@/components/chart/RankedBarList";
import { Page } from "@/components/page-layout";
import { Avatar, AvatarFallback } from "@/components/ui/Avatar";
import { getIdentityTint, useIsDarkTheme } from "@/components/gradient-colors";
import { Skeleton } from "@/components/ui/Skeleton";
import { useProject } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import { useProjectAssistantAvailable } from "@/hooks/useAssistantsAvailability";
import { useSlugs } from "@/contexts/Sdk";
import { useOrgRoutes, useRoutes } from "@/routes";
import { useGramContext } from "@gram/client/react-query/_context.js";
import { useAuditLogs } from "@gram/client/react-query/auditLogs.js";
import { useMembers } from "@gram/client/react-query/members.js";
import { useProductFeatures } from "@gram/client/react-query/productFeatures.js";
import { chatCountByUser } from "@gram/client/funcs/chatCountByUser";
import { unwrapAsync } from "@gram/client/types/fp";
import type { QueryMeasures } from "@gram/client/models/components/querymeasures.js";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { formatPlatform } from "@/lib/formatPlatform";
import { cn } from "@/lib/utils";
import { useCallback, useEffect, useMemo, type ReactNode } from "react";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { Icon } from "@/components/ui/Icon";
import { TimeRangePicker } from "@/components/DashboardTimeRangePicker";
import { Wand2 } from "lucide-react";
import {
  INSIGHTS_AI_RAINBOW_CLASS,
  type InsightsConfigOptions,
} from "@/components/insights-dock";
import { useInsightsState } from "@/components/insights-context";
import { INSIGHTS_SUGGESTIONS } from "@/lib/insights-suggestions";
import {
  formatDateRangeLabel,
  useDateRangeFilter,
} from "@/components/observe/useDateRangeFilter";
import { safeBase64Encode } from "@/components/observe/observeFilterUtils";
import { llmTokens } from "@/pages/costs/taxonomy";
import { ActivityTimelineCard } from "./ActivityTimelineCard";
import {
  buildProjectOverviewQuery,
  PROJECT_OVERVIEW_STALE_TIME_MS,
} from "./projectOverviewQuery";
import { getPresetRange } from "@/elements";

export function ProjectDashboard(): JSX.Element {
  const isDark = useIsDarkTheme();
  const { orgSlug, projectSlug } = useSlugs();
  const routes = useRoutes();
  const orgRoutes = useOrgRoutes();
  const { hasScope } = useRBAC();

  const {
    dateRange,
    customRange,
    customRangeLabel,
    from,
    to,
    setDateRangeParam,
    setCustomRangeParam,
    clearCustomRange,
  } = useDateRangeFilter();

  const rangeLabel = useMemo(
    () => formatDateRangeLabel(dateRange, customRangeLabel),
    [dateRange, customRangeLabel],
  );

  // "View all" links carry the selected window so the destination opens on the
  // same data the card summarized. The range is spelled out rather than left to
  // the destination: every target reads the shared range/from/to/label params,
  // but their default presets differ (7d here and on MCP & Tools, 30d on the
  // employee and agent-session tables), so an absent param silently widens it.
  const withRange = useCallback(
    (href: string, extra?: Record<string, string>) => {
      const params = new URLSearchParams(extra);
      if (customRange) {
        params.set("from", customRange.from.toISOString());
        params.set("to", customRange.to.toISOString());
        if (customRangeLabel) {
          params.set("label", safeBase64Encode(customRangeLabel));
        }
      } else {
        params.set("range", dateRange);
      }
      return `${href}?${params.toString()}`;
    },
    [customRange, customRangeLabel, dateRange],
  );

  const organization = useOrganization();
  const {
    data: featuresData,
    isPending: isFeaturesPending,
    isError: isFeaturesError,
  } = useProductFeatures({ organizationId: organization.id });
  const logsEnabled = featuresData?.logsEnabled === true;

  // The SDK's useGetProjectOverview omits the request body from its query
  // key; the shared builder keys by org/project/range instead and is also
  // used by the org-home prefetch.
  const client = useGramContext();
  const {
    data: overview,
    isPending: isOverviewPending,
    isError: isOverviewError,
    isFetching: isOverviewFetching,
  } = useQuery({
    ...buildProjectOverviewQuery(client, {
      organization: orgSlug ?? "",
      project: projectSlug ?? "",
      range: customRange
        ? {
            from: customRange.from.toISOString(),
            to: customRange.to.toISOString(),
          }
        : { preset: dateRange },
    }),
    enabled: logsEnabled && !!orgSlug && !!projectSlug,
    placeholderData: keepPreviousData,
  });
  // Cached (possibly stale or previous-range) data is on screen while a
  // refetch runs; the overview cards swap their icon for a spinner.
  const isOverviewRefreshing = isOverviewFetching && !isOverviewPending;

  const { data: membersData, isPending: isMembersPending } = useMembers();
  const members = useMemo(() => membersData?.members ?? [], [membersData]);
  const memberByEmail = useMemo(
    () => new Map(members.map((m) => [m.email, m])),
    [members],
  );

  // Usage sections ride along with the overview (include_usage), so the page
  // loads with one request. The server picks the view: usageByUser is absent
  // when the caller lacks org:read, which falls back to the MCP view.
  const usageByUserData = overview?.usageByUser;
  const isUsageByUserPending = isOverviewPending;
  const isUsageByUserError = !!overview && !overview.usageByUser;
  const usageByUserRows = usageByUserData?.table;

  // Mode detection: attribute_metrics_summaries only admits agent-surface
  // telemetry (Claude/Codex/Cursor), so any row with usage means the project
  // has hook data. A project that only hosts MCP servers produces none, and
  // falls back to the MCP-hosting view.
  const hasHookData = (usageByUserRows ?? []).some((r) => hasUsage(r.measures));

  // Per-user rows suitable for ranking: drop the unattributed '' bucket and
  // the synthetic "Other" rollup. Both still count toward the totals below.
  const rankableUserRows = useMemo(
    () =>
      (usageByUserRows ?? []).filter(
        (r) => r.groupValue !== "" && r.groupValue !== "Other",
      ),
    [usageByUserRows],
  );

  const topUsersByTokens = useMemo(() => {
    return [...rankableUserRows]
      .sort((a, b) => llmTokens(b.measures) - llmTokens(a.measures))
      .slice(0, 5)
      .filter((r) => llmTokens(r.measures) > 0)
      .map((r) => ({
        key: r.groupValue,
        label: memberByEmail.get(r.groupValue)?.name ?? r.groupValue,
        value: llmTokens(r.measures),
        // Group keys are emails, which is exactly what the email: URN form
        // exists for.
        identifier: r.groupValue ? { email: r.groupValue } : null,
      }));
  }, [rankableUserRows, memberByEmail]);

  // Session counts come from the captured chats in Postgres (chat.countByUser),
  // not telemetry conversation ids: the card and the Sessions tile drill into
  // the Agent Sessions list, and the endpoint shares that list's population
  // and visibility so the numbers line up. Telemetry also carries ids for
  // sessions that were never captured (OTel-only clients, Cursor usage
  // polling, LiteLLM per-request ids), which made the counts disagree.
  // Keyed like the overview query: presets by name, so the cache matches
  // across mounts; the range is resolved when the request runs.
  const {
    data: sessionCountsData,
    isPending: isSessionCountsPending,
    isError: isSessionCountsError,
    isFetching: isSessionCountsFetching,
  } = useQuery({
    queryKey: [
      "project",
      "sessionCountsByUser",
      orgSlug,
      projectSlug,
      customRange
        ? {
            from: customRange.from.toISOString(),
            to: customRange.to.toISOString(),
          }
        : { preset: dateRange },
    ],
    queryFn: () => {
      const range = customRange ?? getPresetRange(dateRange);
      return unwrapAsync(
        chatCountByUser(client, {
          from: range.from,
          to: range.to,
          limit: 6,
          gramProject: projectSlug,
        }),
      );
    },
    enabled: logsEnabled && !!projectSlug && hasHookData,
    placeholderData: keepPreviousData,
    staleTime: PROJECT_OVERVIEW_STALE_TIME_MS,
    throwOnError: false,
  });
  const isSessionCountsRefreshing =
    isSessionCountsFetching && !isSessionCountsPending;

  // Sessions without a Speakeasy user (external users, agent actors) count
  // toward the total but are not ranked.
  const topUsersBySessions = useMemo(() => {
    return (sessionCountsData?.users ?? [])
      .filter((u) => u.userId !== "" && u.count > 0)
      .slice(0, 5)
      .map((u) => {
        const member = u.email ? memberByEmail.get(u.email) : undefined;
        return {
          userId: u.userId,
          email: u.email,
          name: member?.name || u.displayName || u.email || u.userId,
          initialsSource: u.email || u.userId,
          sessions: u.count,
        };
      });
  }, [sessionCountsData, memberByEmail]);

  const totalSessions = sessionCountsData?.total ?? 0;

  // Total Spend sums per-user cost across every row (including '' and
  // "Other"), matching the Costs page's figure for this project since both
  // read the same aggregate.
  const totalSpend = (usageByUserRows ?? []).reduce(
    (sum, r) => sum + r.measures.totalCost,
    0,
  );

  // Most Used Agents: grouped by hook_source, ranked by token volume. Only
  // returned in the hook/agent view.
  const usageByAgentData = overview?.usageByAgent;
  const isUsageByAgentPending = isOverviewPending;

  const mostUsedAgents = useMemo(() => {
    return (
      (usageByAgentData?.table ?? [])
        .filter(
          (r) =>
            r.groupValue !== "" &&
            r.groupValue !== "Other" &&
            llmTokens(r.measures) > 0,
        )
        // Server already ranks by llm_tokens; kept as a formality.
        .sort((a, b) => llmTokens(b.measures) - llmTokens(a.measures))
        .slice(0, 5)
        .map((r) => ({
          key: r.groupValue,
          label: formatPlatform(r.groupValue),
          value: llmTokens(r.measures),
        }))
    );
  }, [usageByAgentData]);

  // MCP-hosting fallback: external end users (customer-supplied IDs) and
  // their tool-call activity, ranked by the server. Only returned when the
  // project has no hook data, so a loaded overview without it means no
  // activity, not a pending fetch. A failed overview settles it too, so the
  // MCP cards never wait forever.
  const mcpUsage = useMemo(
    () =>
      overview || isOverviewError
        ? (overview?.mcpUsage ?? {
            endUsersCount: 0,
            topEndUsers: [],
            topTools: [],
            topFailingTools: [],
          })
        : undefined,
    [overview, isOverviewError],
  );

  // External IDs are customer-supplied, not Speakeasy members, so they render
  // raw (no member resolution).
  const topEndUsers = useMemo(
    () =>
      (mcpUsage?.topEndUsers ?? []).map((u) => ({
        key: u.userId,
        label: u.userId,
        value: u.toolCalls,
      })),
    [mcpUsage],
  );

  const mostUsedTools = useMemo(
    () =>
      (mcpUsage?.topTools ?? []).map((t) => ({
        key: t.urn,
        label: toolLabelFromUrn(t.urn),
        value: t.calls,
      })),
    [mcpUsage],
  );

  const topToolsByFailureRate = useMemo(
    () =>
      (mcpUsage?.topFailingTools ?? []).map((t) => {
        const rate = t.calls > 0 ? (t.failures / t.calls) * 100 : 0;
        return {
          key: t.urn,
          label: toolLabelFromUrn(t.urn),
          // Keep the raw rate for the bar width: every tool here has ≥1
          // failure, so rounding (e.g. 0.4% → 0) would zero out the bar and
          // the label.
          value: rate,
          // Never render "0%" in a failures-only list; show "<1%" below 1%.
          valueLabel: rate < 1 ? "<1%" : `${Math.round(rate)}%`,
        };
      }),
    [mcpUsage],
  );

  const endUsersCount = mcpUsage?.endUsersCount ?? 0;

  const isTopUsersLoading =
    logsEnabled &&
    ((isUsageByUserPending && !isUsageByUserError) || isMembersPending);

  // Mode is unknown until the per-user usage fetch + members settle.
  const modePending = isTopUsersLoading;
  // Agent breakdown (hook view) / external users (MCP view) still loading
  // after mode is known.
  const isAgentsLoading = hasHookData && isUsageByAgentPending;
  const mcpUsersPending = !hasHookData && mcpUsage === undefined;

  const featuresSettled = !isFeaturesPending || isFeaturesError;
  const isOverviewLoading =
    !featuresSettled || (logsEnabled && isOverviewPending);

  const { data: auditLogsData, isPending: isAuditLogsPending } = useAuditLogs({
    projectSlug,
  });

  const recentLogs = useMemo(
    () => (auditLogsData?.result.logs ?? []).slice(0, 10),
    [auditLogsData],
  );

  const isProjectEmpty =
    logsEnabled &&
    !isOverviewLoading &&
    !isAuditLogsPending &&
    !!overview &&
    overview?.summary?.activeServersCount === 0 &&
    overview?.summary?.totalToolCalls === 0;

  const showDisabledBanner =
    !isFeaturesPending && !isFeaturesError && !logsEnabled;

  const {
    available: insightsDockAvailable,
    isExpanded: isInsightsExpanded,
    setIsExpanded: setInsightsExpanded,
    setOverride: setInsightsOverride,
    sendPrompt: sendInsightsPrompt,
  } = useInsightsState();
  const navigate = useNavigate();

  const exploreWithAI = useCallback(
    (opts: InsightsConfigOptions) => {
      // Apply the override synchronously so it lands in the same commit as
      // setIsExpanded + sendPrompt. Routing through <InsightsConfig> adds a
      // useEffect-deferred setOverride, which (a) loses the chart contextInfo
      // on the first runtime.append call and (b) triggered a click-outside
      // crash via the unmount→cleanup chain.
      setInsightsOverride(opts);
      const firstPrompt = opts.suggestions?.[0]?.prompt;
      // When the dock is hidden (e.g. the home page provides its own chat
      // widget), there's no panel to expand into — drop the user into the
      // full-page chat with the prompt instead.
      if (!insightsDockAvailable) {
        if (firstPrompt) sendInsightsPrompt(firstPrompt);
        void navigate(routes.chat.conversation.href("new"));
        return;
      }
      setInsightsExpanded(true);
      if (firstPrompt) sendInsightsPrompt(firstPrompt);
    },
    [
      insightsDockAvailable,
      setInsightsOverride,
      setInsightsExpanded,
      sendInsightsPrompt,
      navigate,
      routes,
    ],
  );

  // Clear the per-chart override when the panel is closed so the next opening
  // (e.g. via the header trigger) falls back to the page defaults.
  useEffect(() => {
    if (!isInsightsExpanded) setInsightsOverride(null);
  }, [isInsightsExpanded, setInsightsOverride]);

  // Also clear on unmount: otherwise navigating away with the sidebar still
  // open leaves a stale chart-specific override in InsightsProvider state,
  // which would leak into pages that don't mount their own <InsightsConfig>.
  // Kept as a separate effect so the cleanup fires only on unmount, not on
  // every isInsightsExpanded transition.
  useEffect(() => {
    return () => setInsightsOverride(null);
  }, [setInsightsOverride]);

  const timeWindowContext = `The user is on the Project Overview dashboard. The selected period is the ${rangeLabel} (from ${from.toISOString()} to ${to.toISOString()}).`;

  return (
    <Page.Section>
      <Page.Section.Title>Project Overview</Page.Section.Title>
      <Page.Section.CTA>
        {logsEnabled && (
          <TimeRangePicker
            preset={customRange ? null : dateRange}
            customRange={customRange}
            customRangeLabel={customRangeLabel}
            onPresetChange={setDateRangeParam}
            onCustomRangeChange={setCustomRangeParam}
            onClearCustomRange={clearCustomRange}
          />
        )}
      </Page.Section.CTA>

      <Page.Section.Body>
        <div className="space-y-8">
          {showDisabledBanner && (
            <LoggingDisabledBanner
              settingsHref={
                hasScope("org:admin") ? orgRoutes.logs.href() : undefined
              }
            />
          )}

          {logsEnabled && (
            <>
              {/* Row 0: KPI Cards */}
              <StatTileGroup>
                {isOverviewPending ? (
                  <StatTileSkeleton />
                ) : (
                  <StatTile
                    title="Active Servers"
                    value={overview?.summary.activeServersCount ?? 0}
                    tone="information"
                    icon="server"
                    isRefreshing={isOverviewRefreshing}
                    tooltip="Unique MCP servers used by project members that received at least one tool call in the selected period. Servers with no activity in the window are not counted."
                  />
                )}
                {isOverviewPending ? (
                  <StatTileSkeleton />
                ) : (
                  <StatTile
                    title="Tool Calls"
                    value={overview?.summary.totalToolCalls ?? 0}
                    tone="information"
                    icon="wrench"
                    isRefreshing={isOverviewRefreshing}
                    tooltip="Total tool invocations recorded across all servers and sources in the selected period."
                  />
                )}
                {modePending || (!hasHookData && mcpUsersPending) ? (
                  <StatTileSkeleton />
                ) : hasHookData ? (
                  <StatTile
                    title="Total Spend"
                    value={totalSpend}
                    tone="information"
                    format="currency"
                    icon="dollar-sign"
                    tooltip="Total LLM spend recorded for this project in the selected period. Matches the figure on the Costs page."
                  />
                ) : (
                  <StatTile
                    title="End Users"
                    value={endUsersCount}
                    tone="information"
                    icon="users"
                    tooltip="Distinct external end users that made MCP tool calls in the selected period."
                  />
                )}
                {modePending ||
                isOverviewPending ||
                (hasHookData && isSessionCountsPending) ? (
                  <StatTileSkeleton />
                ) : hasHookData ? (
                  <StatTile
                    title="Sessions"
                    value={totalSessions}
                    displayValue={isSessionCountsError ? "-" : undefined}
                    isRefreshing={isSessionCountsRefreshing}
                    tone="information"
                    icon="message-circle"
                    tooltip="Agent sessions captured in this project in the selected period. Matches the Agent Sessions list."
                  />
                ) : (
                  <StatTile
                    title="Failed Tool Calls"
                    value={overview?.summary.failedToolCalls ?? 0}
                    tone={
                      (overview?.summary.failedToolCalls ?? 0) > 0
                        ? "destructive"
                        : "neutral"
                    }
                    icon="circle-alert"
                    isRefreshing={isOverviewRefreshing}
                    tooltip="MCP tool calls that returned an error (HTTP 4xx/5xx) in the selected period."
                  />
                )}
              </StatTileGroup>

              {/* Row 1: Top Activity */}
              <div className="grid grid-cols-1 gap-6 md:grid-cols-2">
                <Card.Dashboard
                  title={hasHookData ? "Top Users" : "Top End Users"}
                  tooltip={
                    hasHookData
                      ? "Employees ranked by total token consumption in the selected period."
                      : "External end users ranked by MCP tool calls in the selected period."
                  }
                  action={
                    <CardActions>
                      <ExploreWithAIButton
                        onClick={() =>
                          exploreWithAI({
                            title: "Analyze your top users",
                            subtitle:
                              "Dig into who is driving the most activity.",
                            contextInfo: `${timeWindowContext} The user clicked "Explore with AI" on the Top Users chart.`,
                            suggestions:
                              INSIGHTS_SUGGESTIONS["home#top-users"](
                                rangeLabel,
                              ),
                          })
                        }
                      />
                      <ViewAllLink
                        to={withRange(routes.identities.href(), {
                          // Column key on the identities table, which reads
                          // this param; "tokenCount" was the old employees
                          // list's key and matched nothing here.
                          sort: "tokens:desc",
                        })}
                      />
                    </CardActions>
                  }
                >
                  {modePending || (!hasHookData && mcpUsersPending) ? (
                    <SkeletonList />
                  ) : (hasHookData ? topUsersByTokens : topEndUsers).length ===
                    0 ? (
                    <EmptyState message="No user activity recorded" />
                  ) : (
                    <RankedBarList
                      items={hasHookData ? topUsersByTokens : topEndUsers}
                    />
                  )}
                </Card.Dashboard>

                <Card.Dashboard
                  title="Top Servers"
                  tooltip="Servers ranked by the number of tool calls they served in the selected period, based on logs captured from user sessions in addition to MCP servers hosted in your project."
                  action={
                    <CardActions>
                      <ExploreWithAIButton
                        onClick={() =>
                          exploreWithAI({
                            title: "Analyze your top servers",
                            subtitle:
                              "See which MCP servers are driving the most traffic.",
                            contextInfo: `${timeWindowContext} The user clicked "Explore with AI" on the Top Servers chart.`,
                            suggestions:
                              INSIGHTS_SUGGESTIONS["home#top-servers"](
                                rangeLabel,
                              ),
                          })
                        }
                      />
                      <ViewAllLink to={withRange(routes.insights.href())} />
                    </CardActions>
                  }
                >
                  {isOverviewPending ? (
                    <SkeletonList />
                  ) : (overview?.summary.topServers.length ?? 0) === 0 ? (
                    <EmptyState message="No server activity recorded" />
                  ) : (
                    <RankedBarList
                      items={(overview?.summary.topServers ?? [])
                        .slice(0, 5)
                        .map((s) => ({
                          key: s.serverName,
                          label: s.serverName,
                          value: s.toolCallCount,
                        }))}
                    />
                  )}
                </Card.Dashboard>
              </div>

              {/* Row 2: Sessions (hook view) / Tools (MCP view) */}
              <div className="grid grid-cols-1 gap-6 md:grid-cols-2">
                {hasHookData ? (
                  <>
                    <Card.Dashboard
                      title="Most Agent Sessions by User"
                      tooltip="Employees ranked by the number of distinct agent sessions in the selected period."
                      action={
                        <CardActions>
                          <ExploreWithAIButton
                            onClick={() =>
                              exploreWithAI({
                                title: "Analyze agent sessions",
                                subtitle:
                                  "Understand how your power users interact with agents.",
                                contextInfo: `${timeWindowContext} The user clicked "Explore with AI" on the Most Agent Sessions by User chart.`,
                                suggestions:
                                  INSIGHTS_SUGGESTIONS["home#agent-sessions"](
                                    rangeLabel,
                                  ),
                              })
                            }
                          />
                          <ViewAllLink
                            to={withRange(
                              // no hooks data and no chat sessions
                              isProjectEmpty &&
                                overview?.summary.totalChats === 0
                                ? routes.insights.href()
                                : // has hooks data but no chat sessions
                                  !isProjectEmpty &&
                                    overview?.summary.totalChats === 0
                                  ? routes.insights.href()
                                  : routes.agentSessions.href(),
                            )}
                          />
                        </CardActions>
                      }
                    >
                      {isTopUsersLoading || isSessionCountsPending ? (
                        <SkeletonList />
                      ) : isSessionCountsError ? (
                        <EmptyState message="Session counts could not be loaded" />
                      ) : topUsersBySessions.length === 0 ? (
                        <EmptyState message="No session activity recorded" />
                      ) : (
                        <ul className="divide-border divide-y">
                          {topUsersBySessions.map((user) => (
                            <li
                              key={user.userId}
                              className="flex items-center gap-3 py-2.5 first:pt-0 last:pb-0"
                            >
                              <Avatar className="size-8 shrink-0">
                                <AvatarFallback
                                  className="text-xs font-medium"
                                  style={getIdentityTint(
                                    user.initialsSource,
                                    isDark,
                                  )}
                                >
                                  {emailInitials(user.initialsSource)}
                                </AvatarFallback>
                              </Avatar>
                              <div className="min-w-0 flex-1">
                                <p className="truncate text-sm font-medium">
                                  <IdentityLink
                                    identifier={
                                      user.email ? { email: user.email } : null
                                    }
                                  >
                                    {user.name}
                                  </IdentityLink>
                                </p>
                                <p className="text-muted-foreground text-xs">
                                  {user.sessions.toLocaleString()}{" "}
                                  {user.sessions === 1 ? "session" : "sessions"}
                                </p>
                              </div>
                            </li>
                          ))}
                        </ul>
                      )}
                    </Card.Dashboard>

                    <Card.Dashboard
                      title="Most Used Agents"
                      tooltip="Coding agents ranked by token volume in the selected period, identified from client metadata sent with each call."
                      action={
                        <CardActions>
                          <ExploreWithAIButton
                            onClick={() =>
                              exploreWithAI({
                                title: "Analyze LLM client usage",
                                subtitle:
                                  "Compare how different LLM clients exercise your tools.",
                                contextInfo: `${timeWindowContext} The user clicked "Explore with AI" on the Most Used LLM Clients chart.`,
                                suggestions:
                                  INSIGHTS_SUGGESTIONS["home#llm-clients"](
                                    rangeLabel,
                                  ),
                              })
                            }
                          />
                          <ViewAllLink to={withRange(routes.insights.href())} />
                        </CardActions>
                      }
                    >
                      {modePending || isAgentsLoading ? (
                        <SkeletonList />
                      ) : mostUsedAgents.length === 0 ? (
                        <EmptyState message="No agent activity recorded" />
                      ) : (
                        <RankedBarList items={mostUsedAgents} />
                      )}
                    </Card.Dashboard>
                  </>
                ) : (
                  <>
                    <Card.Dashboard
                      title="Most Used Tools"
                      tooltip="Tools ranked by the number of MCP calls they served in the selected period."
                      action={
                        <CardActions>
                          <ViewAllLink to={withRange(routes.insights.href())} />
                        </CardActions>
                      }
                    >
                      {modePending || mcpUsersPending ? (
                        <SkeletonList />
                      ) : mostUsedTools.length === 0 ? (
                        <EmptyState message="No tool activity recorded" />
                      ) : (
                        <RankedBarList items={mostUsedTools} />
                      )}
                    </Card.Dashboard>

                    <Card.Dashboard
                      title="Top Tools by Failure Rate"
                      tooltip="Tools with the highest share of failed MCP calls (HTTP 4xx/5xx) in the selected period. Only tools with at least one failure are shown."
                      action={
                        <CardActions>
                          <ViewAllLink to={withRange(routes.insights.href())} />
                        </CardActions>
                      }
                    >
                      {modePending || mcpUsersPending ? (
                        <SkeletonList />
                      ) : topToolsByFailureRate.length === 0 ? (
                        <EmptyState message="No tool failures recorded" />
                      ) : (
                        <RankedBarList items={topToolsByFailureRate} />
                      )}
                    </Card.Dashboard>
                  </>
                )}
              </div>
            </>
          )}

          <ActivityTimelineCard
            logs={recentLogs}
            isPending={isAuditLogsPending}
            viewAllHref={
              hasScope("org:read") ? orgRoutes.auditLogs.href() : undefined
            }
          />
        </div>
      </Page.Section.Body>
    </Page.Section>
  );
}

function ViewAllLink({ to }: { to: string }) {
  return (
    <Link
      to={to}
      className="text-muted-foreground hover:text-foreground flex items-center gap-0.5 text-xs no-underline"
    >
      View all
      <Icon name="arrow-right" />
    </Link>
  );
}

function CardActions({ children }: { children: ReactNode }) {
  return <div className="flex items-center gap-3">{children}</div>;
}

function ExploreWithAIButton({ onClick }: { onClick: () => void }) {
  const project = useProject();
  const { hasScope } = useRBAC();
  const assistantsAvailable = useProjectAssistantAvailable();
  if (
    !assistantsAvailable ||
    !hasScope("assistant:read", undefined, project.id)
  )
    return null;

  return (
    <button
      type="button"
      onClick={onClick}
      aria-label="Explore with AI"
      title="Explore with AI"
      className={cn(
        "text-muted-foreground inline-flex items-center justify-center p-1 transition-colors",
        INSIGHTS_AI_RAINBOW_CLASS,
      )}
    >
      <Wand2 className="size-3.5" />
    </button>
  );
}

function LoggingDisabledBanner({ settingsHref }: { settingsHref?: string }) {
  return (
    <Card>
      <Card.Content className="flex flex-col items-start gap-6">
        <div className="space-y-1">
          <h3 className="text-lg font-medium">Logging is disabled</h3>
          <p className="text-muted-foreground text-sm">
            {settingsHref
              ? "Enable logging to see an overview of your project metrics, top activity, and session data."
              : "Ask an organization admin to enable logging to see an overview of your project metrics, top activity, and session data."}
          </p>
        </div>
        {settingsHref && (
          <Link to={settingsHref}>
            <Button variant="secondary" size="sm">
              <Button.Text>Enable in settings</Button.Text>
              <Button.RightIcon>
                <Icon name="arrow-right" />
              </Button.RightIcon>
            </Button>
          </Link>
        )}
      </Card.Content>
    </Card>
  );
}

function SkeletonList() {
  return (
    <div className="space-y-2">
      {Array.from({ length: 5 }).map((_, i) => (
        <Skeleton key={i} className="h-6 w-full" />
      ))}
    </div>
  );
}

function EmptyState({ message }: { message: string }) {
  return <p className="text-muted-foreground text-sm">{message}</p>;
}

// A row "has usage" when any measure is nonzero — used to detect whether the
// project has agent (hook) telemetry at all, since attribute_metrics_summaries
// only admits agent-surface rows.
function hasUsage(m: QueryMeasures): boolean {
  return (
    m.totalTokens > 0 ||
    m.totalCost > 0 ||
    m.totalChats > 0 ||
    m.totalToolCalls > 0
  );
}

// Tool URNs look like `tools:externalmcp:<server>:<tool>`; show the trailing
// tool segment, falling back to the full URN.
function toolLabelFromUrn(urn: string): string {
  const parts = urn.split(":");
  return parts[parts.length - 1] || urn;
}

function emailInitials(email: string): string {
  const name = email.split("@")[0] ?? "";
  const parts = name.split(/[._-]/).filter(Boolean);
  if (parts.length >= 2) {
    return `${parts[0]![0]}${parts[1]![0]}`.toUpperCase();
  }
  if (parts.length === 1) {
    return parts[0]!.slice(0, 2).toUpperCase();
  }
  return "??";
}
