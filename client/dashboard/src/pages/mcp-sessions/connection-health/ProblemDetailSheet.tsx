import { OUTCOME } from "@/components/chart/palette";
import { HealthBarChart } from "./HealthBarChart";
import { IdentityAvatar } from "@/components/identity-avatar";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { Button } from "@/components/ui/Button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Skeleton } from "@/components/ui/Skeleton";
import { useRoutes } from "@/routes";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { mcpServerRouteParam } from "@/lib/sources";
import { cn } from "@/lib/utils";
import { ArrowRight, ChevronDown, Network } from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { isUnavailable, useSuspectedProblem } from "./api";
import { ActionCard } from "./ActionCard";
import { AskAiButton } from "./AskAiButton";
import { useCanAskAi } from "./askAi";
import { PROBLEM_FIX_QUESTION, type Investigation } from "./investigation";
import { logsSearch, PROBLEM_LINK_PARAMS } from "./filters";
import { usePeopleHidden } from "./peopleHidden";
import { PeopleHiddenNotice } from "./PeopleHiddenNotice";
import {
  appLabel,
  axisLabels,
  formatAt,
  formatCount,
  formatDuration,
  formatSince,
  personLabel,
  problemPartLabel,
  problemRule,
  serverLabel,
  sinceIsStart,
  sinceNote,
  SOURCE_LABELS,
  sourceSentence,
} from "./format";
import { useReturnFocus } from "./sheetFocus";
import type { SuspectedProblemDetail } from "./types";

/** One suspected problem, opened from the Overview's panel or a server's tab. */
export function ProblemDetailSheet({
  id,
  providerId,
  serverId,
  now,
  onClose,
  skipReturnFocus,
  locating = false,
}: {
  id: string | null;
  providerId: string;
  /** The server tab it was opened from. */
  serverId?: string;
  now: Date;
  onClose: () => void;
  /** True when the closing hands focus somewhere else. */
  skipReturnFocus?: () => boolean;
  /** Its read was refused where it is open while another place is still being found. */
  locating?: boolean;
}): JSX.Element {
  const query = useSuspectedProblem({ providerId, serverId }, id);
  const problem = locating ? undefined : query.data?.problem;
  const data = query.data;
  const peopleHidden = usePeopleHidden(data);
  const returnFocus = useReturnFocus(
    id,
    "data-problem-row",
    PROBLEM_LINK_PARAMS,
    skipReturnFocus,
  );
  return (
    <Sheet
      open={!!id}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <SheetContent
        className="bg-card w-full gap-0 overflow-y-auto p-0 sm:max-w-[600px]"
        {...returnFocus}
      >
        {problem ? (
          <ProblemBody
            problem={problem}
            providerId={providerId}
            now={now}
            peopleHidden={peopleHidden}
            onClose={onClose}
          />
        ) : (
          <>
            <SheetHeader className="border-b px-6 py-5">
              <SheetTitle className="sr-only">Suspected problem</SheetTitle>
              <SheetDescription className="sr-only">
                One suspected problem
              </SheetDescription>
            </SheetHeader>
            <div className="p-6">
              {locating ? (
                <div className="space-y-3">
                  <Skeleton className="h-6 w-2/3" />
                  <Skeleton className="h-32 w-full" />
                </div>
              ) : query.isError ? (
                <InlineEmptyState
                  icon="triangle-alert"
                  heading="Couldn't load this problem"
                  description={
                    isUnavailable(query.error)
                      ? "It took too long to load. Try again in a minute."
                      : "Close it and open it again."
                  }
                />
              ) : query.isPending ? (
                <div className="space-y-3">
                  <Skeleton className="h-6 w-2/3" />
                  <Skeleton className="h-32 w-full" />
                </div>
              ) : data && !data.loggingEnabled ? (
                <InlineEmptyState
                  icon="file-x"
                  heading="Logging is off"
                  description="Connection attempt logs are not kept while logging is off for this organization."
                />
              ) : data?.viewerScope === "own" ? (
                <InlineEmptyState
                  icon="lock"
                  heading="You can't see suspected problems"
                  description="Suspected problems name other people. To see them, ask an admin for Manage MCP servers on this project."
                />
              ) : (
                <InlineEmptyState
                  icon="circle-check"
                  heading="This problem is no longer listed"
                />
              )}
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

/** What the people could not reach. */
function problemTarget(problem: SuspectedProblemDetail): string | undefined {
  if (problem.scope.kind === "service" || problem.scope.kind === "server")
    return problem.scope.name;
  const server = problem.servers[0];
  return server ? serverLabel(server) : undefined;
}

/**
 * What is wrong now. The counted messages start an hour before the first failure and include
 * failures people recovered from, so a message leads only when it is the one every counted
 * failure had and no filter was left out; otherwise the fact drawn from the open failures leads.
 * For stopped account connections the fact always leads: it says what the evidence found.
 */
function leadMessage(problem: SuspectedProblemDetail): string {
  const only =
    problem.messages.length === 1 &&
    !problem.countsWidened &&
    !problem.stoppedConnections
      ? problem.messages[0]
      : undefined;
  return (
    only?.adminMessage || only?.message || problem.fact || problem.headline
  );
}

/**
 * Who has hit it and since when, then when the app's connection to Speakeasy last worked. That time is the
 * latest any of them last had that part working. It is not said for a
 * connection to a service: for a server that stopped answering it is when the server last
 * answered anyone, not one of these people.
 */
function whoLine(
  problem: SuspectedProblemDetail,
  sinceLabel: string,
  now: Date,
): string {
  const one = problem.peopleCount === 1 ? problem.people[0] : undefined;
  const sentences = [
    one
      ? `${personLabel(one)} has hit this problem since ${sinceLabel}.`
      : `${formatCount(problem.peopleCount)} people have hit this problem since ${sinceLabel}.`,
  ];
  const note = sinceNote(problem.sinceStart);
  if (note) sentences.push(note);
  if (problem.lastConnectedAt && problem.part === "speakeasy") {
    const at = formatSince(problem.lastConnectedAt, now);
    sentences.push(
      one
        ? `The app's connection to Speakeasy last worked at ${at}.`
        : `The app's connection to Speakeasy last worked for one of them at ${at}.`,
    );
  }
  return sentences.join(" ");
}

type PlaceChip =
  | { kind: "one"; label: string; name: string; href?: string }
  | { kind: "many"; label: string; count: number };

/** The MCP server the failures reached, named only when it is one; linked only when the viewer may open it. */
function problemPlaceChip(
  problem: SuspectedProblemDetail,
  routes: ReturnType<typeof useRoutes>,
): PlaceChip | null {
  const count = problem.serverCount;
  if (count === undefined || count < 1) return null;
  if (count > 1) return { kind: "many", label: "MCP servers", count };
  const only = problem.servers[0];
  // A gateway member is its MCP server, however it was reached.
  const target = only?.member ?? only?.server;
  const link = problem.serverLink;
  const name =
    link?.name ??
    target?.name ??
    (target?.kind === "gateway" ? "Unnamed gateway" : "Removed server");
  return {
    kind: "one",
    label: target?.kind === "gateway" ? "Gateway" : "MCP server",
    name,
    href: link ? routes.mcp.details.href(mcpServerRouteParam(link)) : undefined,
  };
}

/** The service or app the failures came from, when the problem names one. */
function sourceName(problem: SuspectedProblemDetail): string | undefined {
  if (problem.source === "service")
    return problem.scope.kind === "service" ? problem.scope.name : undefined;
  if (problem.source !== "app") return undefined;
  // Name the app only when every person in the problem is in the rows and shows it.
  if (
    problem.peopleTotal > problem.people.length ||
    problem.people.some(
      (p) => p.apps.length === 0 || p.appsTotal > p.apps.length,
    )
  )
    return undefined;
  // Two unlisted apps share a label, so they are told apart by family, version and key.
  const apps = new Map(
    problem.people
      .flatMap((p) => p.apps)
      .map((a) => [
        `${a.family}\u0000${a.version ?? ""}\u0000${a.appKey ?? ""}`,
        a,
      ]),
  );
  const [only] = apps.values();
  return apps.size === 1 && only ? appLabel(only) : undefined;
}

/** A fixed question; every name and label goes in the escaped context, never in the question. */
function investigationFor(problem: SuspectedProblemDetail): Investigation {
  const target = problemTarget(problem);
  return {
    question: PROBLEM_FIX_QUESTION,
    context: [
      `Suspected problem · ${problem.headline}`,
      `People: ${problem.people.map((p) => personLabel(p)).join("; ")}`,
      target ? `Where: ${target}` : null,
      `Part: ${problemPartLabel(problem)}`,
      `Since ${sinceIsStart(problem.sinceStart) ? "" : "at least "}${problem.since}`,
      problem.fact,
      `Rule: ${problemRule(problem)}`,
      problem.source
        ? `Failures came from: ${SOURCE_LABELS[problem.source]}${sourceName(problem) ? ` (${sourceName(problem)})` : ""}`
        : null,
      `Messages: ${problem.messages.map((m) => `${m.adminMessage ?? m.message} (${m.reason}, ${m.attempts})`).join("; ")}`,
      `Servers: ${problem.servers.map((s) => `${serverLabel(s)} (${s.attempts})`).join("; ")}`,
      problem.lastConnectedAt
        ? `${problem.part === "speakeasy" ? "Last success connecting to Speakeasy" : "Last successful connection"}: ${problem.lastConnectedAt}`
        : null,
    ]
      .filter(Boolean)
      .join("\n"),
  };
}

function ProblemBody({
  problem,
  providerId,
  now,
  peopleHidden,
  onClose,
}: {
  problem: SuspectedProblemDetail;
  providerId: string;
  now: Date;
  peopleHidden: boolean;
  onClose: () => void;
}): JSX.Element {
  const routes = useRoutes();
  const canAsk = useCanAskAi();
  const [whyOpen, setWhyOpen] = useState(false);
  const failed = problem.failedPer10Minutes.reduce(
    (sum, b) => sum + b.attempts,
    0,
  );
  // One snapshot: the chart, the messages and both links end when the problem was read.
  const asOf = new Date(problem.asOf);
  // Counting starts an hour before the first failure, so attempts already under way are included.
  // Only the explanation shows that time: the header's since is the problem's.
  const countedFrom = formatSince(problem.filters.from, now);
  // The chart shows at most the last 24 hours; the messages and links cover the whole problem.
  const chartIsCut =
    asOf.getTime() - Date.parse(problem.filters.from) > 24 * 60 * 60 * 1000;
  const logsHref = `${routes.mcpSessions.provider.connectionLogs.href(providerId)}${logsSearch(problem.filters, asOf)}`;
  const peopleCount = problem.peopleCount;
  // Dates show against the day the sheet renders, not the day the page opened.
  const today = new Date();
  const atLeast = sinceIsStart(problem.sinceStart) ? "" : "at least ";
  const sinceLabel = `${atLeast}${formatSince(problem.since, today)}`;
  const place = problemPlaceChip(problem, routes);
  return (
    <div className="flex min-h-full flex-col">
      <SheetHeader className="gap-1.5 border-b px-6 py-5 pr-12">
        <div className="text-eyebrow flex items-center gap-2">
          <span className="bg-destructive size-2 rounded-full" aria-hidden />
          Suspected problem
        </div>
        <SheetTitle className="font-mono text-lg font-normal">
          {problem.headline}
        </SheetTitle>
        <SheetDescription>
          Since {sinceLabel} · latest failure{" "}
          {formatAt(problem.lastFailedAt, today)} · {atLeast}
          {formatDuration(
            // A lower bound is not rounded up.
            atLeast
              ? Math.floor(
                  (Date.parse(problem.lastFailedAt) -
                    Date.parse(problem.since)) /
                    60_000,
                ) * 60_000
              : Date.parse(problem.lastFailedAt) - Date.parse(problem.since),
          )}
        </SheetDescription>
        {place ? (
          <div className="mt-1 flex min-w-0 items-center gap-2">
            <span className="text-eyebrow text-trim-cap shrink-0">
              {place.label}
            </span>
            {place.kind === "many" ? (
              <span className="text-trim-cap text-sm">{place.count}</span>
            ) : place.href ? (
              <Link
                to={place.href}
                className="bg-muted/40 hover:bg-muted flex h-6 min-w-0 items-center gap-1.5 border px-2 text-[13px] no-underline"
              >
                <Network
                  className="text-muted-foreground size-3.5 shrink-0"
                  aria-hidden
                />
                <span className="truncate">{place.name}</span>
              </Link>
            ) : (
              <span className="bg-muted/40 flex h-6 min-w-0 items-center gap-1.5 border px-2 text-[13px]">
                <Network
                  className="text-muted-foreground size-3.5 shrink-0"
                  aria-hidden
                />
                <span className="truncate">{place.name}</span>
              </span>
            )}
          </div>
        ) : null}
      </SheetHeader>

      <div className="flex-1 space-y-6 px-6 py-5">
        {peopleHidden ? <PeopleHiddenNotice /> : null}
        <Collapsible open={whyOpen} onOpenChange={setWhyOpen}>
          <ActionCard
            title="What's wrong"
            tone="failure"
            action={
              canAsk ? (
                <AskAiButton
                  live
                  investigation={investigationFor(problem)}
                  onLaunched={onClose}
                />
              ) : null
            }
            aside={
              <CollapsibleTrigger className="text-muted-foreground hover:text-foreground inline-flex items-center gap-1 text-xs underline underline-offset-2">
                Why this is listed
                <ChevronDown
                  className={cn(
                    "size-3.5 transition-transform",
                    whyOpen && "rotate-180",
                  )}
                  aria-hidden
                />
              </CollapsibleTrigger>
            }
            footer={
              <CollapsibleContent className="text-muted-foreground space-y-2 border-t px-5 py-4 text-sm">
                <p>Rule: {problemRule(problem)}</p>
                {problem.source ? (
                  <p>{sourceSentence(problem.source, sourceName(problem))}</p>
                ) : null}
                <p>
                  {chartIsCut
                    ? peopleHidden
                      ? "The messages"
                      : "The messages and Connection Logs links"
                    : peopleHidden
                      ? "The chart and messages"
                      : "The chart, messages and Connection Logs links"}{" "}
                  count every failed attempt by{" "}
                  {peopleCount === 1 ? "this person" : "these people"} on these
                  servers with these messages since {countedFrom}, an hour
                  before{" "}
                  {atLeast
                    ? formatSince(problem.since, today)
                    : "the first failure"}
                  , including failures they later recovered from.
                  {chartIsCut
                    ? " The chart shows the last 24 hours of them."
                    : ""}
                  {problem.countsWidened
                    ? " Some filters could not be applied, so unrelated failures may be included."
                    : ""}
                </p>
              </CollapsibleContent>
            }
          >
            <p className="text-[15px] leading-snug">{leadMessage(problem)}</p>
            <p className="text-muted-foreground text-sm">
              {whoLine(problem, sinceLabel, now)}
            </p>
          </ActionCard>
        </Collapsible>

        <Block
          title={`Failed attempts${chartIsCut ? " in the last 24 hours" : ""} · ${formatCount(failed)}`}
          aside="10-minute intervals"
        >
          <div className="border p-3">
            <FailureBars buckets={problem.failedPer10Minutes} now={asOf} />
          </div>
        </Block>

        <Block title={`People · ${peopleCount}`} aside="Attempts">
          <div className="divide-y border">
            {problem.people.map((p) => (
              <PersonRow
                key={p.person.subjectUrn}
                to={
                  peopleHidden
                    ? undefined
                    : `${routes.mcpSessions.provider.connectionLogs.href(providerId)}${logsSearch(
                        { ...problem.filters, people: [p.person.subjectUrn] },
                        asOf,
                      )}`
                }
              >
                <div className="flex min-w-0 items-center gap-2">
                  <IdentityAvatar label={personLabel(p)} />
                  <div className="min-w-0">
                    <div className="truncate text-sm">{personLabel(p)}</div>
                    <div className="text-muted-foreground flex min-w-0 gap-1 text-xs">
                      <Folded
                        labels={p.apps.map(appLabel)}
                        total={p.appsTotal}
                      />
                      {p.servers.length > 0 ? (
                        <>
                          <span aria-hidden>·</span>
                          <Folded
                            labels={p.servers.map(serverLabel)}
                            total={p.serversTotal}
                          />
                        </>
                      ) : null}
                    </div>
                  </div>
                </div>
                <span className="text-destructive text-xs">
                  {!sinceIsStart(p.firstFailedStart)
                    ? "since at least"
                    : p.attempts > 1
                      ? "started"
                      : "at"}{" "}
                  {formatAt(p.firstFailedAt, today)}
                </span>
                <span className="text-right text-sm">{p.attempts}</span>
              </PersonRow>
            ))}
          </div>
          {problem.peopleTotal > problem.people.length ? (
            <p className="text-muted-foreground text-sm">
              Showing the first {problem.people.length} of{" "}
              {formatCount(problem.peopleTotal)}. Open Connection Logs to see
              the rest.
            </p>
          ) : null}
        </Block>

        <Block title={`Servers · ${problem.serversTotal}`} aside="Attempts">
          <div className="divide-y border">
            {problem.servers.map((s) => (
              <div
                key={`${s.server.id}-${s.member?.id ?? ""}`}
                className="flex items-center justify-between px-4 py-2.5 text-sm"
              >
                <span>{serverLabel(s)}</span>
                <span>{s.attempts}</span>
              </div>
            ))}
          </div>
          {problem.serversTotal > problem.servers.length ? (
            <p className="text-muted-foreground text-sm">
              Showing the {problem.servers.length} with the most attempts.
            </p>
          ) : null}
        </Block>

        <Block title={`Messages · ${problem.messages.length}`} aside="Attempts">
          <div className="divide-y border">
            {problem.messages.map((m) => (
              <div
                key={m.reason}
                className="flex justify-between gap-4 px-4 py-3"
              >
                <div className="min-w-0">
                  <div className="text-sm">{m.adminMessage ?? m.message}</div>
                  <div className="text-muted-foreground font-mono text-xs">
                    {m.reason}
                  </div>
                </div>
                <span className="text-sm">{m.attempts}</span>
              </div>
            ))}
          </div>
        </Block>
        {problem.otherFailuresOnService > 0 ? (
          <p className="text-muted-foreground text-sm">
            {problem.otherFailuresOnService === 1
              ? "1 other person"
              : `${formatCount(problem.otherFailuresOnService)} other people`}{" "}
            failing on {problem.scope.name}{" "}
            {problem.otherFailuresOnService === 1 ? "is" : "are"} not part of
            this.
          </p>
        ) : null}
      </div>

      {/* Without its people the link would list everyone's failures. */}
      {peopleHidden ? null : (
        <SheetFooter className="bg-card sticky bottom-0 flex-row justify-end border-t px-6 py-4">
          <Button variant="secondary" asChild>
            <Link to={logsHref}>Open in Connection Logs</Link>
          </Button>
        </SheetFooter>
      )}
    </div>
  );
}

/** "Linear, GitHub +3": the list truncates, the count never does, and the title has them all. */
function Folded({
  labels,
  total,
}: {
  labels: string[];
  total: number;
}): JSX.Element {
  const more = total - labels.length;
  const list = labels.join(", ");
  return (
    <span
      className="flex min-w-0 gap-1"
      title={more > 0 ? `${list} and ${more} more` : list}
    >
      <span className="min-w-0 truncate">{list}</span>
      {more > 0 ? <span className="shrink-0">+{more}</span> : null}
    </span>
  );
}

const PERSON_ROW =
  "grid grid-cols-[1fr_auto_40px_16px] items-center gap-3 px-4 py-2.5";

/** Links to the person's rows, when there is a link. */
function PersonRow({
  to,
  children,
}: {
  to?: string;
  children: ReactNode;
}): JSX.Element {
  if (!to) return <div className={PERSON_ROW}>{children}</div>;
  return (
    <Link to={to} className={`hover:bg-muted/40 ${PERSON_ROW}`}>
      {children}
      <ArrowRight className="text-muted-foreground size-4" aria-hidden />
    </Link>
  );
}

function Block({
  title,
  aside,
  children,
}: {
  title: string;
  aside?: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <section className="space-y-2">
      <div className="text-eyebrow flex justify-between">
        <h3>{title}</h3>
        {aside ? <span>{aside}</span> : null}
      </div>
      {children}
    </section>
  );
}

function FailureBars({
  buckets,
  now,
}: {
  buckets: { start: string; attempts: number }[];
  now: Date;
}): JSX.Element {
  const rendered = new Date();
  // Midnight today, so the tooltips re-date after midnight.
  const today = new Date(
    rendered.getFullYear(),
    rendered.getMonth(),
    rendered.getDate(),
  ).getTime();
  const chart = useMemo(
    () => ({
      labels: axisLabels(buckets.map((b) => b.start)),
      timestamps: buckets.map((b) => Date.parse(b.start)),
      tooltipLabels: buckets.map((b) => formatAt(b.start, new Date(today))),
      series: [
        {
          label: "Failed",
          data: buckets.map((b) => b.attempts),
          color: OUTCOME.blocked,
        },
      ],
    }),
    [buckets, today],
  );
  return (
    <HealthBarChart
      label="Failed attempts in 10-minute intervals"
      labels={chart.labels}
      timestamps={chart.timestamps}
      bucketMs={10 * 60_000}
      tooltipLabels={chart.tooltipLabels}
      series={chart.series}
      now={now}
      height={120}
    />
  );
}
