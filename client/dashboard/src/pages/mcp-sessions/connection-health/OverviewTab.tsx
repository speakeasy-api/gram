import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import { Skeleton } from "@/components/ui/Skeleton";
import { Table, type Column } from "@/components/ui/Table";
import { authorizationServerModeLabel } from "@/pages/mcp-sign-in/issuerDisplay";
import { useOrgRoutes, useRoutes } from "@/routes";
import { scopeLabel } from "@/components/killswitch/killswitch-view-model";
import { useSession } from "@/contexts/Auth";
import { useKillswitchMCPServers } from "@gram/client/react-query/killswitchMCPServers.js";
import { useMembers } from "@gram/client/react-query/members.js";
import {
  effectiveClientAccessLabel,
  selfRegistrationLabel,
} from "../providers";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { ArrowRight, Pencil } from "lucide-react";
import { useMemo, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";
import {
  useActiveKillswitches,
  useConnectionAttempts,
  useDeniedClients,
  useRangeClock,
  useSuspectedProblems,
} from "./api";
import { AttemptDetailSheet } from "./AttemptDetailSheet";
import { AttemptsTable } from "./AttemptsTable";
import { OwnAttemptsNotice } from "./ConnectionLogsView";
import {
  ATTEMPT_PARAM,
  logsSearch,
  presetWindow,
  PROBLEM_PARAM,
  useSetSearchParam,
  type TimeRangePreset,
} from "./filters";
import {
  appKeyLabel,
  formatDayMonth,
  formatLast,
  formatSessionLength,
  plural,
} from "./format";
import { deniedClientsSearch } from "./links";
import { usePeopleHidden } from "./peopleHidden";
import { PeopleHiddenNotice } from "./PeopleHiddenNotice";
import { ProblemDetailSheet } from "./ProblemDetailSheet";
import { SummaryPanel, type SummaryMetric } from "./SummaryPanel";
import {
  ServiceProblemsNote,
  SIGN_IN_PROBLEMS_RULE,
  SuspectedProblems,
} from "./SuspectedProblems";
import {
  SIGN_IN_STEPS,
  type ActiveKillswitch,
  type AttemptFilters,
  type DeniedClient,
} from "./types";

const RANGES: { value: TimeRangePreset; label: string; days: number }[] = [
  { value: "1d", label: "Last 24 hours", days: 1 },
  { value: "7d", label: "Last 7 days", days: 7 },
  { value: "30d", label: "Last 30 days", days: 30 },
];
const DEFAULT_RANGE: TimeRangePreset = "7d";
const RANGE_PARAM = "range";
const CHART_PARAM = "chart";
const SHEET_PARAMS = [ATTEMPT_PARAM, PROBLEM_PARAM];

/** The most denied clients the API lists. */
const MAX_DENIED_CLIENTS = 50;

const SIGN_IN_ACTIVITY_FILTERS: AttemptFilters = {
  steps: [...SIGN_IN_STEPS],
};

/**
 * Stretches the last fact of the Configuration grid across the empty columns of
 * its row, at 2 columns and at 4 from `lg`, so no row ends in a gap. Each rule
 * matches the last child by its position in the row.
 */
const FILL_LAST_ROW = [
  "[&>:last-child:nth-child(2n+1)]:col-span-2",
  "lg:[&>:last-child:nth-child(4n+1)]:col-span-4",
  "lg:[&>:last-child:nth-child(4n+2)]:col-span-3",
  "lg:[&>:last-child:nth-child(4n+3)]:col-span-2",
].join(" ");

/** MCP Sign-in › Overview: how sign-in through this MCP sign-in is going. */
export function OverviewTab({
  provider,
}: {
  provider: UserSessionIssuer;
}): JSX.Element {
  const routes = useRoutes();
  const [searchParams] = useSearchParams();
  const rangeParam = searchParams.get(RANGE_PARAM);
  const range =
    RANGES.find((r) => r.value === rangeParam) ??
    RANGES.find((r) => r.value === DEFAULT_RANGE)!;
  const [now] = useRangeClock(range.value);
  const metric: SummaryMetric =
    searchParams.get(CHART_PARAM) === "sessions" ? "sessions" : "sign-ins";
  const window = useMemo(
    () => presetWindow(range.value, now),
    [range.value, now],
  );
  const rangeLabel = range.label.toLowerCase();
  const providerId = provider.id;
  const scope = useMemo(() => ({ providerId }), [providerId]);

  const setParam = useSetSearchParam(SHEET_PARAMS);

  const problems = useSuspectedProblems(scope, "speakeasy");
  const killswitches = useActiveKillswitches();
  const denied = useDeniedClients(scope, window);
  const activity = useConnectionAttempts(
    scope,
    window,
    SIGN_IN_ACTIVITY_FILTERS,
    { limit: 5 },
  );

  const logsHref = (search: string) =>
    `${routes.mcpSessions.provider.connectionLogs.href(providerId)}${search}`;
  const activeKillswitches = killswitches.killswitches;
  const activityPage = activity.data?.pages[0];
  const activityRows = activityPage?.attempts ?? [];
  const peopleHidden = usePeopleHidden(
    problems.data,
    activityPage,
    denied.data,
  );

  return (
    <div className="space-y-10 pb-8">
      <SuspectedProblems
        query={problems}
        now={now}
        onOpen={(problem) => setParam(PROBLEM_PARAM, problem.id)}
        rule={SIGN_IN_PROBLEMS_RULE}
        note={
          <ServiceProblemsNote
            serversHref={routes.mcpSessions.provider.mcpServers.href(
              providerId,
            )}
          />
        }
      />

      {activityPage?.viewerScope === "own" ? <OwnAttemptsNotice /> : null}
      {peopleHidden ? <PeopleHiddenNotice /> : null}

      <SummaryPanel
        providerId={providerId}
        window={window}
        days={range.days}
        rangeLabel={rangeLabel}
        metric={metric}
        onMetricChange={(next) =>
          setParam(CHART_PARAM, next === "sessions" ? "sessions" : null)
        }
        rangeControl={
          <Select
            value={range.value}
            onValueChange={(value) =>
              setParam(RANGE_PARAM, value === DEFAULT_RANGE ? null : value)
            }
          >
            <SelectTrigger className="w-40" aria-label="Summary time range">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {RANGES.map((r) => (
                <SelectItem key={r.value} value={r.value}>
                  {r.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        }
        logsHref={logsHref(
          logsSearch({ range: range.value, steps: [...SIGN_IN_STEPS] }, now),
        )}
        sessionsHref={routes.mcpSessions.provider.connections.href(providerId)}
        steps={SIGN_IN_STEPS}
      />

      {killswitches.isError ? (
        <p className="text-muted-foreground text-sm">
          Couldn&apos;t load killswitches.
        </p>
      ) : null}

      <div className="grid gap-6 lg:grid-cols-2 [&>*:only-child]:lg:col-span-2">
        {activeKillswitches.length > 0 ? (
          <KillswitchesInForce
            killswitches={activeKillswitches}
            hasMore={killswitches.hasMore}
          />
        ) : null}
        <DeniedClients
          query={denied}
          now={now}
          rangeLabel={rangeLabel}
          href={logsHref(deniedClientsSearch(range.value, now))}
        />
      </div>

      <OverviewSection
        title="Sign-in activity"
        description={`Latest first. Sign-ins and renewals in the ${rangeLabel}.`}
        action={
          <ArrowLink
            to={logsHref(
              logsSearch(
                { steps: [...SIGN_IN_STEPS], range: range.value },
                now,
              ),
            )}
          >
            Open in Connection Logs
          </ArrowLink>
        }
      >
        {/* A previous range's rows stay as placeholder data until the new range loads. */}
        {activity.isPending || activity.isPlaceholderData ? (
          <Skeleton className="h-64 w-full" />
        ) : activityPage && !activityPage.loggingEnabled ? (
          <p className="text-muted-foreground border px-4 py-6 text-sm">
            Sign-in activity needs logging, which is off for this organization.
          </p>
        ) : activity.isError ? (
          <p className="text-muted-foreground border px-4 py-6 text-sm">
            Couldn&apos;t load sign-in activity.
          </p>
        ) : activityRows.length === 0 ? (
          <p className="text-muted-foreground border px-4 py-6 text-sm">
            No sign-ins or renewals in the {rangeLabel}.
          </p>
        ) : (
          <AttemptsTable
            rows={activityRows}
            now={now}
            onOpen={(row) => setParam(ATTEMPT_PARAM, row.id)}
            selectedId={searchParams.get(ATTEMPT_PARAM)}
            connectedLabel="Signed in"
          />
        )}
      </OverviewSection>

      <Configuration
        provider={provider}
        settingsHref={routes.mcpSessions.provider.settings.href(providerId)}
      />

      <AttemptDetailSheet
        reference={searchParams.get(ATTEMPT_PARAM)}
        providerId={providerId}
        providerName={provider.slug}
        onClose={() => setParam(ATTEMPT_PARAM, null)}
      />
      <ProblemDetailSheet
        id={searchParams.get(PROBLEM_PARAM)}
        providerId={providerId}
        now={now}
        onClose={() => setParam(PROBLEM_PARAM, null)}
      />
    </div>
  );
}

function OverviewSection({
  title,
  description,
  action,
  children,
}: {
  title: string;
  description: string;
  action?: ReactNode;
  children: ReactNode;
}): JSX.Element {
  return (
    <section className="space-y-3">
      <div>
        <div className="flex items-center justify-between gap-4">
          <h2 className="text-eyebrow">{title}</h2>
          {action}
        </div>
        <p className="text-muted-foreground mt-1 text-sm">{description}</p>
      </div>
      {children}
    </section>
  );
}

function ArrowLink({
  to,
  children,
}: {
  to: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <Link
      to={to}
      className="inline-flex shrink-0 items-center gap-1 text-sm hover:underline"
    >
      {children}
      <ArrowRight className="size-3.5" aria-hidden />
    </Link>
  );
}

function KillswitchesInForce({
  killswitches,
  hasMore,
}: {
  killswitches: ActiveKillswitch[];
  hasMore: boolean;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();
  const session = useSession();
  const members = useMembers(undefined, undefined, { throwOnError: false });
  const servers = useKillswitchMCPServers(
    { sessionHeaderGramSession: session.session },
    { gramSession: session.session },
    { throwOnError: false },
  );
  const columns = useMemo<Column<ActiveKillswitch>[]>(() => {
    const names = new Map(
      (members.data?.members ?? []).map((m) => [m.id, m.name || m.email]),
    );
    const serverNames = new Map(
      (servers.data?.servers ?? []).map((s) => [s.id, s.name]),
    );
    return [
      {
        key: "who",
        header: "Blocked",
        width: "1.4fr",
        render: (k) => (
          <div>
            <div>
              {names.get(k.userId) ??
                (members.isPending
                  ? ""
                  : members.isError
                    ? "Unknown"
                    : "Former member")}
            </div>
            <div className="text-muted-foreground text-xs">Person</div>
          </div>
        ),
      },
      {
        key: "servers",
        header: "Servers",
        width: "1fr",
        render: (k) =>
          k.scope.type === "selected_servers" && !servers.isSuccess
            ? servers.isPending
              ? ""
              : "Unknown servers"
            : scopeLabel(k.scope, serverNames),
      },
      {
        key: "until",
        header: "Until",
        width: "1fr",
        render: (k) => (k.until ? formatDayMonth(k.until) : "No end date"),
      },
    ];
  }, [
    members.data,
    members.isPending,
    members.isError,
    servers.data,
    servers.isSuccess,
    servers.isPending,
  ]);
  return (
    <OverviewSection
      title={`Killswitches in force · ${killswitches.length}${hasMore ? "+" : ""}`}
      description="Across this organization, not only this MCP sign-in. They block tool calls right now."
      action={<ArrowLink to={orgRoutes.killswitch.href()}>View all</ArrowLink>}
    >
      <Table columns={columns} data={killswitches} rowKey={(k) => k.id} />
    </OverviewSection>
  );
}

function DeniedClients({
  query,
  now,
  rangeLabel,
  href,
}: {
  query: ReturnType<typeof useDeniedClients>;
  now: Date;
  rangeLabel: string;
  href: string;
}): JSX.Element {
  const clients = query.data?.clients ?? [];
  const columns = useMemo<Column<DeniedClient>[]>(
    () => [
      {
        key: "client",
        header: "Client",
        width: "1.2fr",
        render: (c) => (
          <div>
            <div>
              {c.app.name}
              {!c.app.family && appKeyLabel(c.app) ? (
                <span className="text-muted-foreground">
                  {" "}
                  · {appKeyLabel(c.app)}
                </span>
              ) : null}
            </div>
            <div className="text-muted-foreground text-xs">
              {[
                plural(c.attempts, "time"),
                c.people > 0 ? plural(c.people, "person", "people") : null,
                c.networks > 0 ? `from ${plural(c.networks, "network")}` : null,
              ]
                .filter(Boolean)
                .join(", ")}
            </div>
          </div>
        ),
      },
      {
        key: "reason",
        header: "Reason",
        width: "1.4fr",
        render: (c) => (
          <div title={c.technicalMessage ?? undefined}>
            {c.message}
            {c.technicalMessage ? (
              <span className="sr-only"> {c.technicalMessage}</span>
            ) : null}
          </div>
        ),
      },
      {
        key: "last",
        header: "Last",
        width: "120px",
        render: (c) => formatLast(c.lastAt, now),
      },
    ],
    [now],
  );
  const attempts = clients.reduce((sum, c) => sum + c.attempts, 0);
  const loaded = query.isSuccess && query.data.loggingEnabled;
  const capped = clients.length >= MAX_DENIED_CLIENTS;
  const own = query.data?.viewerScope === "own";
  return (
    <OverviewSection
      title={
        loaded && clients.length > 0
          ? `Denied clients · ${clients.length}`
          : "Denied clients"
      }
      description={
        !loaded || clients.length === 0
          ? `Apps refused in the ${rangeLabel}.`
          : capped
            ? `Showing the ${clients.length} most recent apps and reasons refused in the ${rangeLabel}.`
            : `${plural(attempts, "attempt")} refused in the ${rangeLabel}.`
      }
      action={<ArrowLink to={href}>Open in Connection Logs</ArrowLink>}
    >
      {query.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : query.isError ? (
        <p className="text-muted-foreground border px-4 py-6 text-sm">
          Couldn&apos;t load denied clients.
        </p>
      ) : !query.data.loggingEnabled ? (
        <p className="text-muted-foreground border px-4 py-6 text-sm">
          Denied clients need logging, which is off for this organization.
        </p>
      ) : clients.length === 0 ? (
        <p className="text-muted-foreground border px-4 py-6 text-sm">
          {own
            ? `None of your apps were refused in the ${rangeLabel}.`
            : `No apps refused in the ${rangeLabel}.`}
        </p>
      ) : (
        <Table
          columns={columns}
          data={clients}
          rowKey={(c) => `${c.app.family}|${c.app.appKey ?? ""}|${c.reason}`}
        />
      )}
    </OverviewSection>
  );
}

function Configuration({
  provider,
  settingsHref,
}: {
  provider: UserSessionIssuer;
  settingsHref: string;
}): JSX.Element {
  const facts: [string, string][] = [
    [
      "Session duration",
      formatSessionLength(provider.sessionDurationHours * 3_600),
    ],
    ["Client access", effectiveClientAccessLabel(provider)],
    [
      "Self-registration",
      selfRegistrationLabel(provider.dynamicClientRegistrationAdmissionMode),
    ],
    ["Mode", authorizationServerModeLabel(provider)],
    [
      "Enterprise Managed Auth",
      provider.trustedRemoteSessionIssuerId ? "On" : "Off",
    ],
  ];
  return (
    <OverviewSection
      title="Configuration"
      description="How people sign in here."
      action={
        <Link
          to={settingsHref}
          className="inline-flex items-center gap-1 text-sm hover:underline"
        >
          <Pencil className="size-3.5" aria-hidden />
          Edit in Settings
        </Link>
      }
    >
      {/* Each fact draws its own top and left hairline; the grid is pulled
          up and left by one pixel under the clipped outer border, so the
          first row and column lose theirs. The last fact fills the rest of
          its row, so a wrapped row's top hairline runs the full width. */}
      <div className="bg-card overflow-hidden border">
        <dl
          className={`-mt-px -ml-px grid grid-cols-2 lg:grid-cols-4 ${FILL_LAST_ROW}`}
        >
          {facts.map(([label, value]) => (
            <div key={label} className="space-y-2 border-t border-l px-6 py-5">
              <dt className="text-eyebrow">{label}</dt>
              <dd className="text-sm">{value}</dd>
            </div>
          ))}
        </dl>
      </div>
    </OverviewSection>
  );
}
