import { ToolUsageIdentity } from "@/components/tool-usage-identity";
import { useReadableAgents } from "@/hooks/useReadableAgents";
import { WidgetEmptyState } from "@/components/chart/WidgetEmptyState";
import { Heading } from "@/components/ui/Heading";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Text } from "@/components/ui/Text";
import { useLogsEnabledErrorCheck } from "@/hooks/useLogsEnabled";
import { telemetryGetToolUsageUsers } from "@gram/client/funcs/telemetryGetToolUsageUsers";
import type { GetToolUsageUsersResult } from "@gram/client/models/components/gettoolusageusersresult.js";
import { useGramContext } from "@gram/client/react-query/_context";
import { unwrapAsync } from "@gram/client/types/fp";
import type { Column } from "@/components/ui/Table";
import { Table } from "@/components/ui/Table";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import type { HostedServerRef, OverviewRange } from "./MCPOverviewTab";
import { OVERVIEW_STALE_TIME_MS } from "./MCPOverviewTab";

type UserRow = GetToolUsageUsersResult["users"][number] & {
  agent?: { id: string; name: string };
};

const columns: Column<UserRow>[] = [
  {
    key: "userLabel",
    header: "User",
    render: (row) => (
      <Text className="truncate">
        <ToolUsageIdentity
          kind={row.userKind}
          identityKey={row.userKey}
          label={row.userLabel}
          agent={row.agent}
        />
      </Text>
    ),
  },
  {
    key: "eventCount",
    header: "Calls",
    width: "100px",
    render: (row) => <Text>{row.eventCount}</Text>,
  },
  {
    key: "failureCount",
    header: "Failures",
    width: "100px",
    render: (row) => <Text>{row.failureCount}</Text>,
  },
  {
    key: "uniqueTools",
    header: "Unique tools",
    width: "120px",
    render: (row) => <Text>{row.uniqueTools}</Text>,
  },
];

export function TopUsersTable({
  server,
  range,
}: {
  server: HostedServerRef;
  range: OverviewRange;
}): React.JSX.Element {
  const client = useGramContext();

  const { data, isLoading, error, isLogsDisabled } = useLogsEnabledErrorCheck(
    useQuery({
      queryKey: [
        "mcp-detail-top-users",
        server.kind,
        server.id,
        server.slug,
        ...range.key,
      ],
      queryFn: () =>
        unwrapAsync(
          telemetryGetToolUsageUsers(client, {
            getToolUsageSummaryPayload: {
              ...range.resolve(),
              ...(server.kind === "mcp-server"
                ? { mcpServerIds: [server.id] }
                : { hostedToolsetSlugs: [server.slug] }),
            },
          }),
        ),
      staleTime: OVERVIEW_STALE_TIME_MS,
      throwOnError: false,
    }),
  );

  const agents = useReadableAgents(
    data?.users.some((row) => row.userKind === "agent_id") ?? false,
  );
  const agentsById = useMemo(
    () =>
      new Map(
        (agents.isError ? [] : (agents.data ?? [])).map((agent) => [
          agent.id,
          agent,
        ]),
      ),
    [agents.data, agents.isError],
  );
  const users = useMemo(
    () =>
      [...(data?.users ?? [])]
        .sort((a, b) => b.eventCount - a.eventCount)
        .slice(0, 10)
        .map((row) => ({
          ...row,
          agent:
            row.userKind === "agent_id"
              ? agentsById.get(row.userKey)
              : undefined,
        })),
    [data, agentsById],
  );

  let content: React.JSX.Element;
  if (isLogsDisabled) {
    content = (
      <Text muted small>
        Observability is not enabled for this organization.
      </Text>
    );
  } else if (isLoading) {
    content = <SkeletonTable />;
  } else if (error) {
    // A real failure (not the expected "logs disabled" 404) — surface it
    // instead of rendering the empty-results state, which would otherwise
    // read as "no usage" rather than "couldn't load usage".
    content = (
      <Text muted small className="text-destructive">
        Failed to load top users.
      </Text>
    );
  } else {
    content = (
      <Table
        columns={columns}
        data={users}
        rowKey={(row) => row.userKey}
        // The key is the user's email: keep it out of the DOM.
        exposeRowKey={false}
        noResultsMessage={<WidgetEmptyState message="No usage yet." />}
      />
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <Heading variant="h5">Top users</Heading>
      {content}
    </div>
  );
}
