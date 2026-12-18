import { Fragment, useMemo, useState, type JSX } from "react";
import {
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  ChevronDownIcon,
  ChevronRightIcon,
  PauseIcon,
  PlayIcon,
  RefreshCwIcon,
  SquareIcon,
} from "lucide-react";
import { toast } from "sonner";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  chatTranscriptBackfillQuery,
  chatTranscriptCompletionQuery,
  chatTranscriptOrganizationsQuery,
  chatTranscriptProjectsKey,
} from "@/lib/adminQueries";
import {
  chatTranscriptBackfillSpeedBounds,
  controlChatTranscriptBackfill,
  errorMessage,
  getChatTranscriptBackfill,
  setChatTranscriptBackfillSpeed,
  startChatTranscriptBackfill,
  type ChatTranscriptBackfillAction,
  type ChatTranscriptBackfillOrganization,
  type ChatTranscriptBackfillState,
} from "@/lib/gramAdminApi";

import {
  count,
  etaLabel,
  isActive,
  isPausable,
  isUnfinished,
  overall,
  percent,
  rows,
  segments,
  type Backfill,
  type Row,
} from "./backfillModel";
import { Completion } from "./Completion";
import { Projects } from "./Projects";

// Each poll asks Temporal for the run's state, which is billed, so the page
// polls fast only while the run is active, and not while its tab is hidden. The
// slow poll finds a run that another staff member started.
const pollMs = 2000;
const idlePollMs = 30_000;

// How many organizations the table shows before "Show more".
const pageRows = 100;

const runQuery = queryOptions({
  ...chatTranscriptBackfillQuery,
  queryFn: async ({ client, queryKey }) => {
    const before =
      client.getQueryData<ChatTranscriptBackfillState>(queryKey)?.run;
    const state = await getChatTranscriptBackfill();
    const run = state.run;
    // The completion counts are from before the run, so count again once it
    // pauses or ends.
    if (before && isActive(before) && !(run && isActive(run))) {
      void client.invalidateQueries({
        queryKey: chatTranscriptCompletionQuery.queryKey,
      });
      void client.invalidateQueries({ queryKey: chatTranscriptProjectsKey });
    }
    return state;
  },
  refetchInterval: (query) =>
    query.state.data?.run && isActive(query.state.data.run)
      ? pollMs
      : idlePollMs,
});

const statusVariant: Record<
  Backfill["backfill_status"],
  "default" | "secondary" | "destructive" | "outline"
> = {
  running: "secondary",
  pausing: "outline",
  paused: "outline",
  stopping: "outline",
  completed: "default",
  stopped: "outline",
  unreachable: "destructive",
};

const actionToast: Record<ChatTranscriptBackfillAction, string> = {
  pause: "Pausing. The chunks in progress finish first.",
  resume: "Resumed.",
  stop: "Stopping. The chunks in progress finish first.",
};

export function ChatTranscriptBackfillsPage(): JSX.Element {
  const state = useQuery(runQuery);
  const run = state.data?.run ?? null;
  const organizations = useQuery(chatTranscriptOrganizationsQuery);
  // Counting every organization takes a while. It fills in behind a page that
  // already works.
  const completion = useQuery(chatTranscriptCompletionQuery);

  const all = useMemo(
    () => rows(organizations.data ?? [], completion.data ?? new Map(), run),
    [organizations.data, completion.data, run],
  );

  return (
    <div className="flex flex-col gap-6 p-6">
      <div className="flex flex-col gap-1">
        <h1 className="text-2xl font-semibold">Chat transcript backfills</h1>
        <p className="max-w-3xl text-sm text-muted-foreground">
          Moves chat messages to encrypted transcripts. Turn on shadow mode for
          a project, so that every new message gets a transcript. Then run a
          backfill to seal its older messages. When all are sealed, turn on
          encrypted mode.
        </p>
        <p className="max-w-3xl text-sm text-muted-foreground">
          One backfill covers every organization you pick and runs in the
          background, also when you close this page. Each chunk of 1,000
          messages commits on its own, so a pause loses no work.
        </p>
      </div>

      {state.error ? (
        <p className="text-sm text-destructive">{errorMessage(state.error)}</p>
      ) : null}
      {state.data && run ? (
        <RunCard run={run} speed={state.data.max_messages_per_second} />
      ) : null}
      {state.data && !run ? (
        <section className="rounded-lg border p-4">
          <SpeedLimit current={state.data.max_messages_per_second} />
        </section>
      ) : null}

      {organizations.error ? (
        <p className="text-sm text-destructive">
          {errorMessage(organizations.error)}
        </p>
      ) : null}
      <Organizations
        all={all}
        loading={organizations.isLoading}
        run={run}
        countError={
          completion.error ? errorMessage(completion.error) : undefined
        }
        counting={completion.isFetching}
        onCount={() => void completion.refetch()}
      />
    </div>
  );
}

function RunCard({ run, speed }: { run: Backfill; speed: number | undefined }) {
  const client = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const control = useMutation({
    mutationFn: controlChatTranscriptBackfill,
    onSuccess: (_, action) => toast.success(actionToast[action]),
    onError: (error) => toast.error(errorMessage(error)),
    onSettled: () =>
      client.invalidateQueries({
        queryKey: chatTranscriptBackfillQuery.queryKey,
      }),
  });
  const resumable =
    run.backfill_status === "pausing" || run.backfill_status === "paused";
  const done = run.organizations.filter(
    (o) => o.organization_status === "done" && o.total_messages > 0,
  ).length;
  const withMessages = run.organizations.filter(
    (o) => o.total_messages > 0,
  ).length;

  return (
    <section
      className="flex flex-col gap-3 rounded-lg border p-4"
      data-testid="backfill-run"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <h2 className="text-lg font-medium">Backfill</h2>
          <Badge variant={statusVariant[run.backfill_status]}>
            {run.backfill_status}
          </Badge>
          <span className="text-sm text-muted-foreground">
            {run.paused_by ? `by ${run.paused_by}` : null}
            {!run.paused_by && run.requested_by
              ? `started by ${run.requested_by}`
              : null}
          </span>
        </div>
        <div className="flex gap-2">
          {isPausable(run) ? (
            <Button
              variant="destructive"
              disabled={control.isPending}
              onClick={() => control.mutate("pause")}
            >
              <PauseIcon />
              Pause
            </Button>
          ) : null}
          {resumable ? (
            <Button
              disabled={control.isPending}
              onClick={() => control.mutate("resume")}
            >
              <PlayIcon />
              Resume
            </Button>
          ) : null}
          {isPausable(run) || resumable ? (
            <Button
              variant="outline"
              disabled={control.isPending}
              onClick={() => {
                void (async () => {
                  const ok = await confirm({
                    title: "Stop this backfill?",
                    description:
                      "It ends after the chunks in progress and cannot be resumed. Sealed messages stay sealed. A new backfill starts again from the first message.",
                    confirmLabel: "Stop",
                    destructive: true,
                  });
                  if (ok) control.mutate("stop");
                })();
              }}
            >
              <SquareIcon />
              Stop
            </Button>
          ) : null}
        </div>
      </div>

      <div className="flex flex-wrap items-baseline justify-between gap-3">
        <span className="text-2xl font-semibold tabular-nums">
          {Math.floor(percent(run))}%
        </span>
        <span className="text-lg font-medium" data-testid="backfill-eta">
          {etaLabel(run)}
        </span>
      </div>
      <ChunkBar run={run} />
      <div className="flex flex-wrap justify-between gap-x-6 gap-y-1 text-sm text-muted-foreground tabular-nums">
        <span>
          {run.processed_messages.toLocaleString()} of{" "}
          {run.total_messages.toLocaleString()} messages,{" "}
          {count(run.chunks_left, "chunk", "chunks")} left
        </span>
        <span>
          {done.toLocaleString()} of {withMessages.toLocaleString()}{" "}
          organizations done
        </span>
        <span>
          {run.concurrency} chunks at once
          {run.messages_per_second === undefined
            ? ""
            : `, ${Math.round(run.messages_per_second).toLocaleString()} messages/s on average`}
        </span>
      </div>
      <SpeedLimit current={speed} />
      {run.last_error ? (
        <p className="text-sm text-destructive">{run.last_error}</p>
      ) : null}
      {run.unsealable_messages > 0 ? (
        <p className="text-sm text-destructive">
          {count(run.unsealable_messages, "message", "messages")} could not be
          sealed: the chat belongs to another project.
        </p>
      ) : null}
      {confirmDialog}
    </section>
  );
}

// The speed limit every run keeps to. A running backfill reads it again every
// few seconds, so a change needs no restart. current is undefined when the
// server could not read it; staff can still save a new one over it.
function SpeedLimit({ current }: { current: number | undefined }) {
  const client = useQueryClient();
  // What the operator typed. null shows the stored limit, which the poll keeps
  // current.
  const [draft, setDraft] = useState<string | null>(null);
  const { min, max } = chatTranscriptBackfillSpeedBounds;
  const stored = current === undefined ? "" : String(current);
  const value = draft ?? stored;
  const limit = Number(value);
  const valid =
    value.trim() !== "" &&
    Number.isInteger(limit) &&
    limit >= min &&
    limit <= max;
  const save = useMutation({
    mutationFn: setChatTranscriptBackfillSpeed,
    onSuccess: (stored) => {
      toast.success(
        `Speed limit set to ${stored.toLocaleString()} messages/s.`,
      );
      setDraft(null);
    },
    onError: (error) => toast.error(errorMessage(error)),
    onSettled: () =>
      client.invalidateQueries({
        queryKey: chatTranscriptBackfillQuery.queryKey,
      }),
  });

  return (
    <form
      className="flex flex-wrap items-center gap-2 text-sm"
      onSubmit={(e) => {
        e.preventDefault();
        if (valid) save.mutate(limit);
      }}
    >
      <label htmlFor="backfill-speed-limit" className="font-medium">
        Speed limit
      </label>
      <Input
        id="backfill-speed-limit"
        type="number"
        inputMode="numeric"
        min={min}
        max={max}
        step={1}
        value={value}
        disabled={save.isPending}
        onChange={(e) =>
          setDraft(e.target.value === stored ? null : e.target.value)
        }
        className="w-28 tabular-nums"
        aria-invalid={draft !== null && !valid}
      />
      <span className="text-muted-foreground">messages/s</span>
      <Button
        type="submit"
        size="sm"
        variant="outline"
        disabled={!valid || limit === current || save.isPending}
      >
        Save
      </Button>
      {current === undefined ? (
        <span className="text-destructive">
          Speed limit unavailable. Save one to replace it.
        </span>
      ) : null}
      <span className="text-muted-foreground">
        {min.toLocaleString()} to {max.toLocaleString()}. A running backfill
        applies it within seconds.
      </span>
    </form>
  );
}

// A bar with one segment per chunk of 1,000 messages. Segments fill in as the
// worker commits their chunks.
function ChunkBar({ run }: { run: Backfill }) {
  const parts = segments(run);
  return (
    <div
      className="flex h-4 gap-[2px]"
      role="progressbar"
      aria-label="Backfill progress"
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.floor(percent(run))}
    >
      {parts.length === 0 ? (
        <div className="h-full w-full animate-pulse rounded-sm bg-muted" />
      ) : (
        parts.map((part, i) => (
          <div
            key={i}
            style={{ flexGrow: part.chunks }}
            className={
              part.state === "done"
                ? "h-full rounded-[2px] bg-emerald-500"
                : "h-full rounded-[2px] bg-muted"
            }
          />
        ))
      )}
    </div>
  );
}

function Organizations({
  all,
  loading,
  run,
  counting,
  countError,
  onCount,
}: {
  all: Row[];
  loading: boolean;
  run: Backfill | null;
  counting: boolean;
  countError: string | undefined;
  onCount: () => void;
}) {
  const client = useQueryClient();
  const [q, setQ] = useState("");
  const [limit, setLimit] = useState(pageRows);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [confirm, confirmDialog] = useConfirmDialog();

  const term = q.trim().toLowerCase();
  const matching = term
    ? all.filter((row) =>
        [row.name, row.slug, row.id].some((v) =>
          v.toLowerCase().includes(term),
        ),
      )
    : all;
  const pickedRows = all.filter((row) => picked.has(row.id));
  const matchingPicked = matching.filter((row) => picked.has(row.id)).length;
  const everyOne = all.length > 0 && pickedRows.length === all.length;
  const busy = run !== null && isUnfinished(run);

  const start = useMutation({
    mutationFn: startChatTranscriptBackfill,
    onSuccess: () => {
      toast.success(
        `Started a backfill for ${count(pickedRows.length, "organization", "organizations")}.`,
      );
      setPicked(new Set());
    },
    onError: (error) => toast.error(errorMessage(error)),
    onSettled: () =>
      client.invalidateQueries({
        queryKey: chatTranscriptBackfillQuery.queryKey,
      }),
  });

  const pick = (ids: string[], on: boolean) =>
    setPicked((current) => {
      const next = new Set(current);
      for (const id of ids) {
        if (on) next.add(id);
        if (!on) next.delete(id);
      }
      return next;
    });

  const toggle = (id: string) =>
    setOpen((current) => {
      const next = new Set(current);
      if (!next.delete(id)) next.add(id);
      return next;
    });

  const sum = overall(all);
  const target = everyOne
    ? `all ${count(all.length, "organization", "organizations")}`
    : count(pickedRows.length, "organization", "organizations");

  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 className="text-lg font-medium">Organizations</h2>
          <div
            className="flex items-center gap-2 text-sm text-muted-foreground tabular-nums"
            data-testid="overall-completion"
          >
            <span>
              {sum.sealed.toLocaleString()} of {sum.total.toLocaleString()}{" "}
              messages encrypted
              {counting
                ? `, counted ${sum.counted.toLocaleString()} of ${all.length.toLocaleString()} organizations`
                : ""}
            </span>
            <Button
              size="sm"
              variant="ghost"
              disabled={counting}
              onClick={onCount}
              aria-label="Count again"
            >
              <RefreshCwIcon className={counting ? "animate-spin" : ""} />
            </Button>
          </div>
        </div>
        <div className="flex items-center gap-3">
          <Input
            placeholder="Search by name, slug or ID"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            className="w-72"
            aria-label="Search organizations"
          />
          <Button
            disabled={pickedRows.length === 0 || start.isPending || busy}
            title={
              busy ? "Wait for the current backfill, or stop it" : undefined
            }
            onClick={() => {
              void (async () => {
                const ok = await confirm({
                  title: `Start a backfill for ${target}?`,
                  description: `Seals their existing chat messages in projects in shadow mode, 1,000 per chunk and 4 chunks at once however many organizations you pick. Other projects are skipped. You can pause or stop it at any time.`,
                  confirmLabel: "Start",
                });
                if (ok) start.mutate(pickedRows.map((row) => row.id));
              })();
            }}
          >
            <PlayIcon />
            {pickedRows.length === 0
              ? "Start backfill"
              : `Start backfill for ${target}`}
          </Button>
        </div>
      </div>
      {countError ? (
        <p className="text-sm text-destructive">
          Could not count every organization: {countError}
        </p>
      ) : null}

      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-10">
              <Checkbox
                checked={
                  matching.length > 0 && matchingPicked === matching.length
                }
                disabled={matching.length === 0}
                onCheckedChange={(v) =>
                  pick(
                    matching.map((row) => row.id),
                    v === true,
                  )
                }
                aria-label={
                  term
                    ? "Select every matching organization"
                    : "Select all organizations"
                }
              />
            </TableHead>
            <TableHead>
              {term
                ? count(matching.length, "match", "matches")
                : `All ${count(all.length, "organization", "organizations")}`}
            </TableHead>
            <TableHead className="w-[45%]">Encrypted</TableHead>
            <TableHead className="w-[24%]">Latest backfill</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {matching.slice(0, limit).map((row) => (
            <Fragment key={row.id}>
              <TableRow data-testid={`organization-${row.slug}`}>
                <TableCell>
                  <Checkbox
                    checked={picked.has(row.id)}
                    onCheckedChange={(v) => pick([row.id], v === true)}
                    aria-label={`Select ${row.name}`}
                  />
                </TableCell>
                <TableCell>
                  <div className="flex items-center gap-2">
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() => toggle(row.id)}
                      aria-expanded={open.has(row.id)}
                      aria-label={`Projects of ${row.name}`}
                    >
                      {open.has(row.id) ? (
                        <ChevronDownIcon />
                      ) : (
                        <ChevronRightIcon />
                      )}
                    </Button>
                    <div>
                      <div className="font-medium">{row.name}</div>
                      <div className="text-xs text-muted-foreground">
                        {row.slug}
                      </div>
                    </div>
                  </div>
                </TableCell>
                <TableCell>
                  <Completion
                    name={row.name}
                    sealed={row.sealed}
                    total={row.total}
                    failed={countError !== undefined}
                  />
                </TableCell>
                <TableCell>
                  <OrganizationRun run={row.run} />
                </TableCell>
              </TableRow>
              {open.has(row.id) ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell />
                  <TableCell colSpan={3} className="whitespace-normal">
                    <Projects organization={row} />
                  </TableCell>
                </TableRow>
              ) : null}
            </Fragment>
          ))}
        </TableBody>
      </Table>
      {loading ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : null}
      {matching.length > limit ? (
        <div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => setLimit(limit + pageRows)}
          >
            Show more, {(matching.length - limit).toLocaleString()} hidden
          </Button>
        </div>
      ) : null}
      {confirmDialog}
    </section>
  );
}

const runStatus: Record<
  ChatTranscriptBackfillOrganization["organization_status"],
  {
    label: string;
    variant: "default" | "secondary" | "destructive" | "outline";
  }
> = {
  waiting: { label: "waiting", variant: "outline" },
  sealing: { label: "sealing", variant: "secondary" },
  failed: { label: "failed", variant: "destructive" },
  done: { label: "done", variant: "default" },
  skipped: { label: "skipped", variant: "outline" },
};

function OrganizationRun({
  run,
}: {
  run: ChatTranscriptBackfillOrganization | undefined;
}) {
  if (!run) return null;
  const { label, variant } = runStatus[run.organization_status];
  return (
    <div className="flex items-center gap-2">
      <Badge variant={variant}>{label}</Badge>
      {run.skipped_projects > 0 ? (
        <span className="text-xs whitespace-normal text-muted-foreground">
          {count(run.skipped_projects, "project", "projects")} not in shadow
          mode
        </span>
      ) : null}
    </div>
  );
}
