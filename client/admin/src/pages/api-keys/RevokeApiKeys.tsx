import { useState, type JSX, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import {
  errorMessage,
  previewAPIKeyRevocation,
  searchAPIKeyRevocationTargets,
  type AdminAPIKeyRevocationTarget,
  type AdminRevocableAPIKey,
  type ApiKeyRevocationScope,
} from "@/lib/gramAdminApi";
import { cn } from "@/lib/utils";

import { SCOPE_IDS } from "./apiKeysSearch";
import { useIdleRevocationRun } from "./useIdleRevocationRun";
import {
  useTargetedRevocation,
  type TargetedRevocationTarget,
} from "./useTargetedRevocation";
import { InternalBadge, TargetPicker } from "./TargetPicker";

const SCOPE_LABELS: Record<ApiKeyRevocationScope, string> = {
  organization: "Organizations",
  project: "Projects",
  key: "Single key",
};

function plural(n: number, one: string, many = `${one}s`): string {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`;
}

// ---------------------------------------------------------------------------
// Times: relative on the page, exact (local and UTC) on hover
// ---------------------------------------------------------------------------

const relativeFormat = new Intl.RelativeTimeFormat("en", { numeric: "auto" });
const relativeUnits: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 365 * 24 * 3600],
  ["month", 30 * 24 * 3600],
  ["week", 7 * 24 * 3600],
  ["day", 24 * 3600],
  ["hour", 3600],
  ["minute", 60],
];

function humanize(date: Date, now = Date.now()): string {
  const seconds = Math.round((date.getTime() - now) / 1000);
  if (Math.abs(seconds) < 45) return "just now";
  for (const [unit, size] of relativeUnits) {
    if (Math.abs(seconds) >= size || unit === "minute") {
      return relativeFormat.format(Math.round(seconds / size), unit);
    }
  }
  return "just now";
}

const localFormat = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZoneName: "short",
});
const utcFormat = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

function RelativeTime({ value }: { value?: string }): JSX.Element {
  if (!value) return <span className="text-muted-foreground">Never</span>;
  const date = new Date(value);
  return (
    <Tooltip delayDuration={150}>
      <TooltipTrigger asChild>
        <span className="cursor-default underline decoration-dotted underline-offset-4">
          <time dateTime={date.toISOString()}>{humanize(date)}</time>
        </span>
      </TooltipTrigger>
      <TooltipContent>
        {localFormat.format(date)} · {utcFormat.format(date)} UTC
      </TooltipContent>
    </Tooltip>
  );
}

// ---------------------------------------------------------------------------
// Layout pieces
// ---------------------------------------------------------------------------

function Section({
  title,
  meta,
  actions,
  children,
  label,
}: {
  title: string;
  meta?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  label: string;
}): JSX.Element {
  return (
    <section
      aria-label={label}
      className="bg-card overflow-hidden rounded-lg border"
    >
      <header className="flex min-h-14 items-center gap-3 border-b px-5 py-3">
        <h2 className="text-sm font-semibold">{title}</h2>
        {meta && <span className="text-muted-foreground text-sm">{meta}</span>}
        {actions && (
          <div className="ml-auto flex items-center gap-2">{actions}</div>
        )}
      </header>
      {children}
    </section>
  );
}

function EmptyState({ children }: { children: ReactNode }): JSX.Element {
  return (
    <div className="text-muted-foreground px-5 py-8 text-center text-sm">
      {children}
    </div>
  );
}

function LoadingRows(): JSX.Element {
  return (
    <div className="divide-y" aria-label="Loading">
      {[0, 1, 2].map((i) => (
        <div key={i} className="px-5 py-3">
          <Skeleton className="h-4 w-full" />
        </div>
      ))}
    </div>
  );
}

// ---------------------------------------------------------------------------
// Keys table
// ---------------------------------------------------------------------------

type KeySelection = {
  selected: ReadonlySet<string>;
  onChange: (next: ReadonlySet<string>) => void;
  // While a revocation runs, its key IDs are already sent, so the boxes lock.
  disabled: boolean;
};

function KeysTable({
  keys,
  revoked = false,
  selection,
}: {
  keys: AdminRevocableAPIKey[];
  revoked?: boolean;
  selection?: KeySelection;
}): JSX.Element {
  const selectedCount = selection
    ? keys.filter((key) => selection.selected.has(key.id)).length
    : 0;
  function toggle(id: string) {
    if (!selection || selection.disabled) return;
    const next = new Set(selection.selected);
    if (next.has(id)) {
      next.delete(id);
      selection.onChange(next);
      return;
    }
    next.add(id);
    selection.onChange(next);
  }
  return (
    <Table>
      <TableHeader>
        <TableRow>
          {selection && (
            <TableHead className="w-10 pl-5">
              <Checkbox
                aria-label="Select all keys"
                disabled={selection.disabled}
                checked={
                  selectedCount === keys.length
                    ? true
                    : selectedCount > 0
                      ? "indeterminate"
                      : false
                }
                onCheckedChange={(checked) =>
                  selection.onChange(
                    checked === true
                      ? new Set(keys.map((key) => key.id))
                      : new Set(),
                  )
                }
              />
            </TableHead>
          )}
          <TableHead className={cn(!selection && "pl-5")}>Name</TableHead>
          <TableHead>Key ID</TableHead>
          <TableHead>Project</TableHead>
          <TableHead>Created by</TableHead>
          <TableHead>Created</TableHead>
          <TableHead className="pr-5">Last used</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {keys.map((key) => (
          <TableRow
            key={key.id}
            data-state={
              selection?.selected.has(key.id) ? "selected" : undefined
            }
            onClick={() => toggle(key.id)}
            className={cn(selection && "cursor-pointer")}
          >
            {selection && (
              <TableCell className="pl-5" onClick={(e) => e.stopPropagation()}>
                <Checkbox
                  aria-label={`Select ${key.name}`}
                  disabled={selection.disabled}
                  checked={selection.selected.has(key.id)}
                  onCheckedChange={() => toggle(key.id)}
                />
              </TableCell>
            )}
            <TableCell className={cn(!selection && "pl-5")}>
              <div className="flex max-w-72 items-center gap-2">
                <span className="truncate font-medium" title={key.name}>
                  {key.name}
                </span>
                {key.kind === "agent" && (
                  <Badge variant="secondary">agent</Badge>
                )}
              </div>
              <div className="text-muted-foreground text-xs">
                {key.scopes.length === 0 ? "No scopes" : key.scopes.join(", ")}
              </div>
              {key.litellm_instance_name && (
                <div className="mt-1 text-xs text-amber-700 dark:text-amber-400">
                  {revoked ? "Retired" : "Retires"} LiteLLM instance{" "}
                  <span className="font-medium">
                    {key.litellm_instance_name}
                  </span>
                </div>
              )}
            </TableCell>
            <TableCell>
              <div className="font-mono text-xs">{key.key_prefix}…</div>
              <div
                className="text-muted-foreground max-w-36 truncate font-mono text-xs"
                title={key.id}
              >
                {key.id}
              </div>
            </TableCell>
            <TableCell>
              <div className="flex items-center gap-2">
                {key.project_name ?? key.project_slug ?? (
                  <span className="text-muted-foreground">No project</span>
                )}
                {key.organization_internal && <InternalBadge />}
              </div>
              <Link
                to="/organizations/$idOrSlug"
                params={{ idOrSlug: key.organization_id }}
                onClick={(e) => e.stopPropagation()}
                className="text-muted-foreground font-mono text-xs hover:underline"
              >
                {key.organization_id}
              </Link>
            </TableCell>

            <TableCell
              className="max-w-56 truncate text-sm"
              title={key.created_by_email}
            >
              {key.created_by_email ?? (
                <span className="text-muted-foreground">—</span>
              )}
            </TableCell>
            <TableCell className="text-sm">
              <RelativeTime value={key.created_at} />
            </TableCell>
            <TableCell className="pr-5 text-sm">
              <RelativeTime value={key.last_accessed_at} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

// ---------------------------------------------------------------------------
// Page
// ---------------------------------------------------------------------------

type Preview = {
  scope: ApiKeyRevocationScope;
  values: string[];
  // The idle run generation the preview was read in.
  generation: number;
  // The targeted revocations settled before the preview was read.
  revision: number;
  keys: AdminRevocableAPIKey[];
};

// Waits out quick edits, so typing a key sends one preview, not one per
// keystroke. A newer target aborts the wait.
function settle(signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, 150);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      reject(signal.reason);
    });
  });
}

// Names the keys a confirmation acts on, so the operator checks names, not
// just a count.
function KeyNames({ keys }: { keys: AdminRevocableAPIKey[] }): JSX.Element {
  const shown = keys.slice(0, 10);
  return (
    <ul className="max-h-48 list-disc space-y-0.5 overflow-auto pl-5 text-sm">
      {shown.map((key) => (
        <li key={key.id}>
          <span className="font-medium">{key.name}</span>{" "}
          <span className="text-muted-foreground font-mono text-xs">
            {key.key_prefix}…
          </span>
        </li>
      ))}
      {keys.length > shown.length && (
        <li className="text-muted-foreground">
          and {plural(keys.length - shown.length, "more key")}
        </li>
      )}
    </ul>
  );
}

function sameValues(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((value, i) => value === b[i]);
}

// Whether the target on screen is the one a kept revocation was submitted
// for: true, false, or null while that is unknown. The kept target never
// holds a pasted key, so a single key is matched by the key ID the current,
// settled preview resolved it to. A selector can name the same key in several
// forms (ID, key, Bearer key), and keys can share a display prefix, so the
// selector itself is never compared.
function isRevocationTarget(
  target: TargetedRevocationTarget,
  scope: ApiKeyRevocationScope,
  values: string[],
  previewedKeyIds: string[] | null,
): boolean | null {
  if (target.scope !== scope) return false;
  if (scope !== "key") return sameValues(target.values, values);
  if (values.length === 0) return false;
  if (previewedKeyIds === null) return null;
  return previewedKeyIds.some((id) => target.keyIds.includes(id));
}

// A kept single-key target names the key by its ID: the selector typed for
// it is not kept, and may not be the form staff see now.
function describeRevocationTarget(target: TargetedRevocationTarget): string {
  if (target.scope !== "key") return target.description;
  return `key ${target.keyIds.join(", ")}`;
}

function describeTargets(
  scope: ApiKeyRevocationScope,
  value: string,
  targets: AdminAPIKeyRevocationTarget[],
): string {
  if (scope === "key") {
    return `key ${value.length > 24 ? `${value.slice(0, 16)}…` : value}`;
  }
  const noun = scope === "project" ? "project" : "organization";
  const names = targets.map((target) => target.name);
  const shown = names.slice(0, 3).join(", ");
  const rest =
    names.length > 3 ? ` and ${(names.length - 3).toLocaleString()} more` : "";
  return `${names.length === 1 ? noun : `${names.length} ${noun}s`} ${shown}${rest}`;
}

// `active` is false while the page stays mounted behind another tab.
export function RevokeApiKeysPage({
  active = true,
}: {
  active?: boolean;
}): JSX.Element {
  const search = useSearch({ from: "/api-keys" });
  const navigate = useNavigate({ from: "/api-keys" });
  const [confirm, confirmDialog, cancelConfirm] = useConfirmDialog();
  // A confirmation never outlives its view: when the page is hidden (another
  // tab, the back button), an unanswered one is cancelled. A revocation
  // already sent carries on. If React discards this render, the next one
  // repeats the check, since the state it sets is discarded with it.
  const [wasActive, setWasActive] = useState(active);
  if (wasActive !== active) {
    setWasActive(active);
    if (!active) cancelConfirm();
  }
  // An idle run that settles may have revoked listed keys. The preview is read
  // again from scratch, and an unanswered confirmation of the old rows is
  // cancelled. If React discards this render, the next one repeats the check,
  // since the state it sets is discarded with it.
  const { generation } = useIdleRevocationRun();
  const [seenGeneration, setSeenGeneration] = useState(generation);
  if (seenGeneration !== generation) {
    setSeenGeneration(generation);
    cancelConfirm();
  }
  const scope: ApiKeyRevocationScope = search.scope ?? "organization";
  const [value, setValue] = useState(
    scope === "key" ? (search.value ?? "") : "",
  );
  // Targets belong to the scope they were picked in. Navigating to another
  // scope without changeScope (a sidebar link, a back button) must never send
  // a project ID as an organization, so another scope's picks read as none.
  const [picked, setPicked] = useState<{
    scope: ApiKeyRevocationScope;
    targets: AdminAPIKeyRevocationTarget[];
  }>({ scope, targets: [] });
  const targets = picked.scope === scope ? picked.targets : [];
  const setTargets = (next: AdminAPIKeyRevocationTarget[]) =>
    setPicked({ scope, targets: next });
  // The keys the operator unticked, across every target picked since the last
  // start over. Every other listed key is selected, so a key that appears on a
  // reload starts selected, and an unticked one stays so even while its
  // target is removed and added back.
  const [unchecked, setUnchecked] = useState<ReadonlySet<string>>(new Set());
  // The revocation, its result and its revision live in the admin layout, so
  // one that settles after staff leave this page still reports, and refreshes
  // the page they come back to.
  const targeted = useTargetedRevocation();
  const { revoking, outcome, error, target, revision } = targeted;

  const trimmed = value.trim();
  const values =
    scope === "key"
      ? trimmed
        ? [trimmed]
        : []
      : targets.map((target) => target.id);
  const description = describeTargets(scope, trimmed, targets);

  // The preview loads 150ms after the target settles. While a new one loads,
  // the last one of the same scope stays on screen, dimmed.
  const previewQuery = useQuery({
    // The generation and revision are part of the key, so a read started
    // before an idle run or a targeted revocation settled never answers for
    // after it.
    queryKey: ["apiKeyRevocationPreview", scope, values, generation, revision],
    queryFn: async ({ signal }): Promise<Preview> => {
      await settle(signal);
      const result = await previewAPIKeyRevocation(scope, values);
      return { scope, values, generation, revision, keys: result.keys };
    },
    enabled: values.length > 0,
    // A settled targeted revocation made the last list stale: its keys are
    // revoked, so they are never shown again while the new list loads.
    placeholderData: (previous) =>
      previous?.scope === scope && previous.revision === revision
        ? previous
        : undefined,
    gcTime: 0,
    retry: false,
    throwOnError: false,
  });
  const previewError =
    previewQuery.isError && values.length > 0
      ? errorMessage(previewQuery.error)
      : null;
  // A failed refresh keeps the last data in the query, but the operator can
  // no longer see those rows, so they are not offered for revocation.
  const preview =
    values.length > 0 && !previewError ? (previewQuery.data ?? null) : null;
  // A read waiting for the network counts as loading, so a paused read never
  // shows the last list as current.
  const loading = previewQuery.fetchStatus !== "idle";
  // A revocation only acts on exactly what the operator reviewed: a settled,
  // successful preview of the current target.
  const previewIsCurrent =
    preview !== null &&
    previewQuery.isSuccess &&
    !loading &&
    !previewQuery.isPlaceholderData &&
    preview.generation === generation &&
    preview.revision === revision &&
    preview.scope === scope &&
    sameValues(preview.values, values);
  // An open confirmation names the rows on screen. When a refresh withdraws
  // them (it failed) or changes them, an unanswered confirmation is cancelled,
  // so it never sends keys the operator can no longer see. If React discards
  // this render, the next one repeats the check.
  const shownRows = previewError
    ? "error"
    : (preview?.keys.map((key) => key.id).join(",") ?? "none");
  const [seenRows, setSeenRows] = useState(shownRows);
  if (seenRows !== shownRows) {
    setSeenRows(shownRows);
    cancelConfirm();
  }

  // A link from an organization or project page names its target by ID or
  // slug; look it up so it arrives selected, with its name and badge. The
  // match is applied once, during render, when the lookup answers.
  const prefill = scope === "key" ? undefined : search.value;
  const prefillLookup = useQuery({
    // Its own key, so a picker search cached earlier never answers for it.
    queryKey: ["apiKeyRevocationPrefill", scope, prefill],
    queryFn: ({ signal }) =>
      searchAPIKeyRevocationTargets(
        scope === "project" ? "project" : "organization",
        prefill ?? "",
        signal,
      ),
    enabled: prefill !== undefined,
    throwOnError: false,
  });
  const [appliedPrefill, setAppliedPrefill] = useState<string | undefined>();
  if (
    prefill &&
    prefillLookup.data &&
    // Only a lookup this visit made and that succeeded; never a cached
    // answer kept after a failed refetch.
    prefillLookup.isSuccess &&
    prefillLookup.isFetchedAfterMount &&
    !prefillLookup.isFetching &&
    appliedPrefill !== prefill
  ) {
    setAppliedPrefill(prefill);
    // An ID match wins over another organization whose slug equals it.
    const found = prefillLookup.data.targets;
    const match =
      found.find((target) => target.id === prefill) ??
      found.find(
        (target) => scope === "organization" && target.slug === prefill,
      );
    if (match) setTargets([match]);
  }

  function clearOutcome() {
    targeted.clear();
  }

  function changeValue(next: string) {
    clearOutcome();
    setValue(next);
  }

  // A pick made before the deep-link lookup answers wins over the link.
  function pickTargets(next: AdminAPIKeyRevocationTarget[]) {
    setAppliedPrefill(prefill);
    clearOutcome();
    setTargets(next);
  }

  function changeScope(next: ApiKeyRevocationScope) {
    clearOutcome();
    setTargets([]);
    setValue("");
    // A pasted key never goes into the address.
    void navigate({ search: { scope: next }, replace: true });
  }

  function startOver() {
    setAppliedPrefill(prefill);
    clearOutcome();
    setTargets([]);
    setValue("");
    setUnchecked(new Set());
  }

  // While a new preview loads, the last one stays on screen, dimmed.
  const keys = preview?.keys ?? [];
  const total = keys.length;
  const chosenKeys = keys.filter((key) => !unchecked.has(key.id));
  const selectedKeys = new Set(chosenKeys.map((key) => key.id));
  const allSelected = total > 0 && chosenKeys.length === total;
  // The selection controls change only the keys in this preview; exclusions
  // for keys of targets not listed now are kept until Start over.
  const changeSelection = (next: ReadonlySet<string>) =>
    setUnchecked((current) => {
      const updated = new Set(current);
      for (const key of keys) {
        if (next.has(key.id)) {
          updated.delete(key.id);
          continue;
        }
        updated.add(key.id);
      }
      return updated;
    });
  const selectAll = () => changeSelection(new Set(keys.map((key) => key.id)));
  const deselectAll = () => changeSelection(new Set());
  // Until the rows on screen are the settled preview of the current target,
  // a click could record the old rows only, so the controls are locked.
  const selectionLocked = revoking || !previewIsCurrent;

  async function revoke() {
    if (!preview || !previewIsCurrent || chosenKeys.length === 0) return;
    const count = chosenKeys.length;
    const untouched = total - count;
    const instances = chosenKeys.flatMap((key) =>
      key.litellm_instance_name ? [key.litellm_instance_name] : [],
    );
    const retirement =
      instances.length === 0
        ? ""
        : ` Revoking also retires ${instances.length === 1 ? `the LiteLLM instance ${instances[0]}, which uses one of these keys` : `the ${instances.length.toLocaleString()} LiteLLM instances that use these keys`}. A retired instance cannot be rotated: the customer must create a replacement.`;
    const internal = chosenKeys.some((key) => key.organization_internal)
      ? " Some of these keys belong to the Speakeasy staff organization."
      : "";
    const ok = await confirm({
      title: `Revoke ${plural(count, "API key")}?`,
      description: `Revokes the ${plural(count, "selected key")} in ${description}, listed below.${untouched > 0 ? ` It leaves the ${plural(untouched, "unselected previewed key")} untouched.` : ""} Every request using ${count === 1 ? "this key" : "these keys"} fails as soon as you confirm. Each key's policy grants are removed and an api_key:revoke audit entry naming you is written to its organization.${retirement}${internal} This cannot be undone.`,
      details: <KeyNames keys={chosenKeys} />,
      confirmLabel: `Revoke ${plural(count, "key")}`,
      destructive: true,
    });
    if (!ok) return;
    await targeted.revoke({
      scope: preview.scope,
      values: preview.values,
      keyIds: chosenKeys.map((key) => key.id),
      description,
      untouched,
    });
  }

  function keysBody(): JSX.Element {
    if (previewError) {
      return (
        <div className="p-5">
          <div className="border-destructive/40 bg-destructive/10 text-destructive rounded-md border px-4 py-3 text-sm">
            {previewError}
          </div>
        </div>
      );
    }
    if (values.length === 0) {
      return (
        <EmptyState>
          {scope === "key"
            ? "Enter a key to find it."
            : `Pick ${SCOPE_LABELS[scope].toLowerCase()} to list their live keys.`}
        </EmptyState>
      );
    }
    if (!preview) return <LoadingRows />;
    if (total === 0) {
      return (
        <EmptyState>
          {loading ? "Loading keys..." : `No live API keys in ${description}.`}
        </EmptyState>
      );
    }
    return (
      <div
        aria-busy={loading}
        className={cn(
          "max-h-[28rem] overflow-auto transition-opacity",
          loading && "pointer-events-none opacity-50",
        )}
      >
        <KeysTable
          keys={keys}
          selection={{
            selected: selectedKeys,
            onChange: changeSelection,
            disabled: selectionLocked,
          }}
        />
      </div>
    );
  }

  // The layout keeps the last revocation's result across visits. It answers
  // for the target it was submitted for only: on another target it stays as a
  // report, and never hides or stands in for that target's own actions.
  const matchesTarget =
    target === null
      ? false
      : isRevocationTarget(
          target,
          scope,
          values,
          previewIsCurrent ? keys.map((key) => key.id) : null,
        );
  const settledHere = matchesTarget === true;
  const showActions = total > 0 && !(outcome && settledHere);
  // An error not known to be about the target on screen names its own, so its
  // recovery steps are never read as being about this one. That includes a
  // single key whose preview has not resolved (it failed, or is loading).
  const errorText =
    error && target && matchesTarget !== true
      ? `The last revocation, in ${describeRevocationTarget(target)}, did not finish: ${error}`
      : error;

  return (
    <TooltipProvider>
      <div className="mx-auto w-full max-w-6xl min-w-0 space-y-5 pb-28 md:p-6 md:pb-28">
        <div className="space-y-1">
          <h1 className="text-2xl font-semibold">Revoke API keys</h1>
          <p className="text-muted-foreground text-sm">
            Pick organizations, projects or a single key, choose the keys, then
            revoke them. Revoked keys stop authenticating immediately.
          </p>
        </div>

        <section
          aria-label="Revoke by"
          className="bg-card space-y-4 rounded-lg border p-5"
        >
          <Tabs
            value={scope}
            onValueChange={(next) => changeScope(next as ApiKeyRevocationScope)}
          >
            <TabsList
              aria-label="Revoke by"
              className="h-auto! max-w-full flex-wrap justify-start"
            >
              {SCOPE_IDS.map((id) => (
                <TabsTrigger key={id} value={id} disabled={revoking}>
                  {SCOPE_LABELS[id]}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
          {scope === "key" ? (
            <div className="space-y-1.5">
              <Input
                aria-label="API key or key ID"
                value={value}
                onChange={(e) => changeValue(e.target.value)}
                disabled={revoking}
                placeholder="Key ID, or paste the full gram_live_… value"
                className="font-mono"
                autoComplete="off"
                spellCheck={false}
              />
              <p className="text-muted-foreground text-xs">
                A pasted key is hashed in the server and never stored.
              </p>
            </div>
          ) : (
            <TargetPicker
              // A picker per scope, so search results never cross scopes.
              key={scope}
              scope={scope}
              selected={targets}
              onChange={pickTargets}
              disabled={revoking}
            />
          )}
        </section>

        {errorText && (!showActions || !settledHere) && (
          <div className="border-destructive/40 bg-destructive/10 text-destructive rounded-md border px-4 py-3 text-sm">
            {errorText}
          </div>
        )}

        <Section
          title="Keys"
          label="Keys"
          meta={
            preview && (
              <span>
                {plural(total, "live key")}
                {loading && " · Updating..."}
              </span>
            )
          }
          actions={
            showActions && (
              <>
                <span
                  className="text-muted-foreground text-sm"
                  aria-live="polite"
                >
                  {chosenKeys.length.toLocaleString()} of{" "}
                  {total.toLocaleString()} selected
                </span>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={selectionLocked}
                  onClick={allSelected ? deselectAll : selectAll}
                >
                  {allSelected ? "Deselect all" : "Select all"}
                </Button>
              </>
            )
          }
        >
          {keysBody()}
        </Section>

        {outcome && (
          <Section
            title="Revoked"
            label="Revoked"
            meta={plural(outcome.keys.length, "key")}
            actions={
              settledHere ? (
                <Button variant="outline" size="sm" onClick={startOver}>
                  Start over
                </Button>
              ) : (
                <Button variant="outline" size="sm" onClick={clearOutcome}>
                  Dismiss
                </Button>
              )
            }
          >
            <div className="p-5">
              <div className="rounded-md border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-sm text-emerald-700 dark:text-emerald-400">
                Revoked {plural(outcome.keys.length, "API key")} in{" "}
                {outcome.description}. They no longer authenticate.
                {outcome.untouched > 0 &&
                  ` It left ${plural(outcome.untouched, "unselected previewed key")} untouched.`}
              </div>
            </div>
            {outcome.keys.length > 0 && (
              <div className="border-t">
                <KeysTable keys={outcome.keys} revoked />
              </div>
            )}
          </Section>
        )}

        {showActions && (
          <div
            role="region"
            aria-label="Revoke selected keys"
            className="bg-card sticky bottom-4 z-20 flex items-center gap-4 rounded-lg border px-5 py-3 shadow-lg"
          >
            <div className="min-w-0 text-sm">
              <div className="font-medium">
                {chosenKeys.length === 0
                  ? "No keys selected"
                  : `${plural(chosenKeys.length, "key")} will be revoked`}
              </div>
              <div className="text-muted-foreground truncate">
                {chosenKeys.length < total
                  ? `${plural(total - chosenKeys.length, "previewed key")} in ${description} left untouched`
                  : `All previewed keys in ${description}`}
              </div>
            </div>
            {error && settledHere && (
              <span className="text-destructive ml-4 max-w-sm text-sm">
                {error}
              </span>
            )}
            <div className="ml-auto flex items-center gap-2">
              <Button
                variant="ghost"
                size="sm"
                disabled={revoking}
                onClick={startOver}
              >
                Start over
              </Button>
              <Button
                variant="destructive"
                size="sm"
                disabled={
                  chosenKeys.length === 0 ||
                  revoking ||
                  loading ||
                  !previewIsCurrent
                }
                onClick={() => void revoke()}
              >
                {revoking
                  ? "Revoking..."
                  : `Revoke ${plural(chosenKeys.length, "key")}`}
              </Button>
            </div>
          </div>
        )}

        {confirmDialog}
      </div>
    </TooltipProvider>
  );
}
