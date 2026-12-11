import {
  ActionIconTile,
  AuditFeedFooter,
  DateGroupHeader,
  FacetSelect,
} from "@/components/auditlogs/feed";
import {
  formatTimeOnly,
  groupLogsByDate,
  type TimestampMode,
} from "@/lib/audit-log-feed";
import { PageEyebrow } from "@/components/page-eyebrow";
import { Heading } from "@/components/ui/Heading";
import { Text } from "@/components/ui/Text";
import { Skeleton } from "@/components/ui/Skeleton";
import { useSlugs } from "@/contexts/Sdk";
import { agentSessionHref } from "@/pages/chatLogs/agentSessionLink";
import { useRoutes } from "@/routes";
import type { AuditLog } from "@gram/client/models/components/auditlog.js";
import { useAssistantsList } from "@gram/client/react-query/assistantsList.js";
import { useAuditLogsInfinite } from "@gram/client/react-query/auditLogs.js";
import React, { useMemo } from "react";
import { Link } from "react-router";
import { IdentityLink } from "@/components/identity-link";
import { useMembers } from "@gram/client/react-query/members.js";
import { useQueryState } from "nuqs";

const TIMESTAMP_MODE: TimestampMode = "local";

function metadataString(log: AuditLog, key: string): string | undefined {
  const value = log.metadata?.[key];
  return typeof value === "string" && value !== "" ? value : undefined;
}

function AssistantAuditLogRow({
  log,
  assistantName,
  agentSessionsHref,
  authorizerName,
}: {
  log: AuditLog;
  assistantName: string;
  agentSessionsHref: string;
  /** Resolves a user id to a name; the row carries only the urn. */
  authorizerName?: (userId: string) => string | undefined;
}) {
  const toolName = metadataString(log, "tool_name") ?? log.subjectDisplayName;
  // Written by LogAssistantToolCallEvent. A call with no authorizer ran
  // under the assistant's own identity, so it names nobody rather than
  // implying a person we failed to look up.
  const authorizer = metadataString(log, "authorizer_urn");
  const authorizerLabel = authorizer?.startsWith("user:")
    ? authorizerName?.(authorizer.slice("user:".length))
    : undefined;
  const toolsetSlug = metadataString(log, "toolset_slug") ?? log.subjectSlug;
  const threadId = metadataString(log, "thread_id");
  const chatId = metadataString(log, "chat_id");
  // Historical platform tool-call rows recorded thread_id as chat_id when no
  // chat header was sent; suppress links whose chat_id matches thread_id.
  const conversationHref =
    chatId && chatId !== threadId
      ? agentSessionHref(agentSessionsHref, chatId)
      : undefined;

  return (
    <div className="bg-card transition-colors">
      <div className="flex items-center gap-3 px-4 py-2.5">
        <ActionIconTile action={log.action} />
        <div className="min-w-0 flex-1 text-sm leading-5">
          <span>
            <strong className="text-foreground font-semibold">
              {assistantName}
            </strong>
            {/* The one audit family that records who approved the call:
                `authorizer_urn` is stamped on assistant tool calls and was
                being thrown away here. Everywhere else the audit log keeps
                only the actor. */}
            {authorizer && (
              <>
                <span className="text-muted-foreground"> on behalf of </span>
                <IdentityLink identifier={{ urn: authorizer }}>
                  {authorizerLabel ?? authorizer}
                </IdentityLink>
              </>
            )}{" "}
            <span className="text-muted-foreground">called</span>{" "}
            <span className="text-muted-foreground font-mono text-xs">
              {toolName}
            </span>
            {toolsetSlug && (
              <>
                {" "}
                <span className="text-muted-foreground">in</span>{" "}
                <span className="text-muted-foreground font-mono text-xs">
                  {toolsetSlug}
                </span>
              </>
            )}
          </span>
          {conversationHref && (
            <Link
              to={conversationHref}
              className="text-link-primary ml-2 text-xs hover:underline"
            >
              View conversation
            </Link>
          )}
        </div>
        <span className="text-muted-foreground shrink-0 font-mono text-xs">
          {formatTimeOnly(log.createdAt, TIMESTAMP_MODE)}
        </span>
      </div>
    </div>
  );
}

/**
 * Audit trail of assistant activity: one entry per tool call an assistant
 * has made, filterable by assistant. Mirrors the styling of the platform
 * audit logs page, which intentionally hides these events.
 */
export function AssistantsAuditLog(): React.JSX.Element {
  const { projectSlug } = useSlugs();
  const routes = useRoutes();
  const agentSessionsHref = routes.agentSessions.href();
  const [selectedAssistant, setSelectedAssistant] = useQueryState("assistant", {
    defaultValue: "all",
  });

  const { data: assistantsData } = useAssistantsList(
    { gramProject: projectSlug },
    undefined,
    {
      retry: false,
      throwOnError: false,
    },
  );
  const assistants = useMemo(
    () =>
      [...(assistantsData?.assistants ?? [])].sort((a, b) =>
        a.name.localeCompare(b.name),
      ),
    [assistantsData?.assistants],
  );

  // Names for the humans whose calls these were. A failed read leaves the
  // urn, which still identifies them.
  const members = useMembers(undefined, undefined, { throwOnError: false });
  const assistantNameById = useMemo(
    () =>
      new Map(assistants.map((assistant) => [assistant.id, assistant.name])),
    [assistants],
  );

  const {
    data,
    error,
    fetchNextPage,
    hasNextPage,
    isFetching,
    isFetchingNextPage,
    isLoading,
  } = useAuditLogsInfinite({
    projectSlug,
    subjectType: "assistant",
    subjectId: selectedAssistant === "all" ? undefined : selectedAssistant,
  });

  const logs = useMemo(
    () => data?.pages.flatMap((page) => page.result.logs) ?? [],
    [data],
  );

  const dateGroups = useMemo(
    () => groupLogsByDate(logs, TIMESTAMP_MODE),
    [logs],
  );

  return (
    <div className="flex w-full flex-col gap-4">
      <div>
        <PageEyebrow className="mb-2" />
        <Heading variant="h4" className="mb-2 text-display-sm font-thin">
          Assistant activity
        </Heading>
        <Text muted small className="mt-1">
          Every autonomous tool call your assistants make, with the assistant,
          tool, MCP, and a link to the conversation. These events are kept out
          of the organization audit log; filter by assistant below.
        </Text>
      </div>

      <div className="flex flex-wrap items-end gap-3">
        <FacetSelect
          label="Assistant"
          value={selectedAssistant}
          onValueChange={(value) => {
            void setSelectedAssistant(value);
          }}
          placeholder="All assistants"
          allLabel="All assistants"
          options={assistants.map((assistant) => ({
            value: assistant.id,
            displayName: assistant.name,
          }))}
        />
      </div>

      <div className="bg-card overflow-hidden border">
        {isLoading ? (
          <div
            role="status"
            aria-label="Loading assistant activity"
            className="space-y-3 p-4"
          >
            <Skeleton className="h-4 w-32" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
          </div>
        ) : error ? (
          <div className="flex flex-col items-center gap-2 py-12 text-center">
            <Text className="font-medium">
              Error loading assistant activity
            </Text>
            <Text muted small>
              {error.message}
            </Text>
          </div>
        ) : logs.length === 0 ? (
          <div className="flex flex-col items-center gap-2 py-12 text-center">
            <Text className="font-medium">No assistant activity yet</Text>
            <Text muted small>
              {selectedAssistant === "all"
                ? "Tool calls made by your assistants will appear here."
                : "This assistant has not made any tool calls yet."}
            </Text>
          </div>
        ) : (
          <div className="divide-border divide-y">
            {dateGroups.map((group) => (
              <React.Fragment key={group.key}>
                <DateGroupHeader date={group.date} mode={TIMESTAMP_MODE} />
                {group.logs.map((log) => (
                  <AssistantAuditLogRow
                    key={log.id}
                    log={log}
                    agentSessionsHref={agentSessionsHref}
                    assistantName={
                      assistantNameById.get(log.subjectId) ??
                      "Deleted assistant"
                    }
                    authorizerName={(userId) =>
                      members.data?.members.find(
                        (member) => member.id === userId,
                      )?.name
                    }
                  />
                ))}
              </React.Fragment>
            ))}
          </div>
        )}

        <AuditFeedFooter
          count={logs.length}
          noun="tool call"
          hasNextPage={hasNextPage ?? false}
          isFetching={isFetching}
          isFetchingNextPage={isFetchingNextPage}
          onLoadMore={() => {
            void fetchNextPage();
          }}
          endLabel="End of assistant activity"
        />
      </div>
    </div>
  );
}
