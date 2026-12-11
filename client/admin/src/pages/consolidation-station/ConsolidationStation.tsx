// Consolidation Station: a temporary, one-time tool that moves one
// organization's MCP sign-ins onto a single organization MCP sign-in named
// "default". Delete this folder, its route, and its nav entry to remove it.

import { useDeferredValue, useRef, useState, type JSX } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Loader2Icon } from "lucide-react";
import { toast } from "sonner";

import { adminCountOrganizationsWithoutUserSessionIssuer } from "@gram/admin-client/funcs/adminCountOrganizationsWithoutUserSessionIssuer";
import { adminCreateDefaultUserSessionIssuers } from "@gram/admin-client/funcs/adminCreateDefaultUserSessionIssuers";
import { adminCreateOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminCreateOrganizationUserSessionIssuer";
import { adminGetOrganizationUserSessionIssuerMigratePreflight } from "@gram/admin-client/funcs/adminGetOrganizationUserSessionIssuerMigratePreflight";
import { adminListOrganizationUserSessionIssuers } from "@gram/admin-client/funcs/adminListOrganizationUserSessionIssuers";
import { adminMigrateOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminMigrateOrganizationUserSessionIssuer";
import { adminRenameOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminRenameOrganizationUserSessionIssuer";
import type { DefaultUserSessionIssuerFailure } from "@gram/admin-client/models/components/defaultusersessionissuerfailure";
import type { AdminOrganizationUserSessionIssuer } from "@gram/admin-client/models/components/adminorganizationusersessionissuer";
import type { OrganizationUserSessionIssuerMigratePreflight } from "@gram/admin-client/models/components/organizationusersessionissuermigratepreflight";
import type { UserSessionIssuer } from "@gram/admin-client/models/components/usersessionissuer";
import { unwrapAsync } from "@gram/admin-client/types/fp";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { organizationsListQuery } from "@/lib/adminQueries";
import { redirecting, redirectingClient } from "@/lib/adminSdkClient";
import { errorMessage } from "@/lib/gramAdminApi";

/** The slug every organization's MCP sign-in ends up with. */
const DEFAULT_SLUG = "default";

const noRetries = { retries: { strategy: "none" } } as const;

async function listAllIssuers(
  organizationId: string,
): Promise<AdminOrganizationUserSessionIssuer[]> {
  const items: AdminOrganizationUserSessionIssuer[] = [];
  let cursor: string | undefined;
  do {
    const { result: page } = await redirecting(
      unwrapAsync(
        adminListOrganizationUserSessionIssuers(redirectingClient(), {
          organizationId,
          cursor,
          limit: 100,
        }),
      ),
    );
    items.push(...page.items);
    cursor = page.nextCursor || undefined;
  } while (cursor);
  return items;
}

/** Every Station query key starts with this, so one invalidation refreshes all. */
const stationQueryKey = ["consolidation-station"] as const;

function issuersQueryKey(organizationId: string) {
  return [...stationQueryKey, organizationId] as const;
}

function isOrganizationLevel(issuer: UserSessionIssuer): boolean {
  return issuer.projectId === "";
}

/** The organization the issuer panel acts on. */
type PickedOrganization = { id: string; name: string; slug: string };

export function ConsolidationStationPage(): JSX.Element {
  const [organization, setOrganization] = useState<PickedOrganization | null>(
    null,
  );

  return (
    <div className="space-y-6 p-6">
      <div>
        <h1 className="text-2xl font-semibold">Consolidation Station</h1>
        <p className="text-muted-foreground max-w-3xl">
          Move an organization's MCP sign-ins onto one organization MCP sign-in
          named "default", one at a time, or give every organization without one
          a "default". Each consolidation is previewed first and recorded in the
          organization's audit log under your name. Only available in prod.
        </p>
      </div>

      <BulkCreateDefaults />

      <OrganizationPicker onPick={setOrganization} />

      {organization && (
        <div className="space-y-4">
          <div className="rounded-md border p-4">
            <p className="text-muted-foreground text-xs">Organization</p>
            <p className="font-medium">
              {organization.name}{" "}
              <span className="text-muted-foreground text-sm">
                {organization.slug}
              </span>
            </p>
            <p className="text-muted-foreground font-mono text-xs">
              {organization.id}
            </p>
          </div>
          <OrganizationIssuers
            key={organization.id}
            organization={organization}
          />
        </div>
      )}
    </div>
  );
}

/** How many organizations a search lists. */
const PICKER_RESULT_LIMIT = 10;

function OrganizationPicker({
  onPick,
}: {
  onPick: (organization: PickedOrganization) => void;
}): JSX.Element {
  const [search, setSearch] = useState("");
  const query = useDeferredValue(search.trim());
  const results = useQuery({
    ...organizationsListQuery({
      q: query,
      // Disabled organizations stay findable for inspection; the bulk create
      // covers active ones only.
      disabled_status: "all",
      sort: "account_tier",
      limit: PICKER_RESULT_LIMIT,
    }),
    enabled: query.length > 0,
  });

  return (
    <div className="max-w-xl space-y-2">
      <Input
        aria-label="Find an organization"
        placeholder="Find an organization by name, slug or ID"
        value={search}
        onChange={(event) => setSearch(event.target.value)}
      />
      {query.length > 0 && (
        <div className="divide-y rounded-md border">
          {results.isPending && (
            <p className="text-muted-foreground flex items-center gap-2 p-3 text-sm">
              <Loader2Icon className="size-4 animate-spin" /> Searching
            </p>
          )}
          {results.isError && (
            <p className="text-destructive p-3 text-sm">
              {errorMessage(results.error)}
            </p>
          )}
          {results.data?.organizations.length === 0 && (
            <p className="text-muted-foreground p-3 text-sm">
              No organization matches.
            </p>
          )}
          {results.data?.organizations.map((organization) => (
            <button
              key={organization.id}
              type="button"
              className="hover:bg-muted block w-full p-3 text-left"
              onClick={() => {
                onPick({
                  id: organization.id,
                  name: organization.name,
                  slug: organization.slug,
                });
                setSearch("");
              }}
            >
              <span className="font-medium">{organization.name}</span>{" "}
              <span className="text-muted-foreground text-sm">
                {organization.slug}
              </span>
              {organization.disabled_at && (
                <Badge variant="secondary" className="ml-2">
                  Disabled
                </Badge>
              )}
              <span className="text-muted-foreground block font-mono text-xs">
                {organization.id}
              </span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

const missingDefaultsQueryKey = [...stationQueryKey, "missing-defaults"];

type BulkProgress = {
  total: number;
  processed: number;
  created: number;
  skipped: number;
  failures: DefaultUserSessionIssuerFailure[];
  running: boolean;
};

function BulkCreateDefaults(): JSX.Element {
  const queryClient = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const [progress, setProgress] = useState<BulkProgress | null>(null);
  const stopRequested = useRef(false);
  // Leaving the Station lets the batch in flight finish but starts no more.
  useOnUnmount(() => {
    stopRequested.current = true;
  });
  const missing = useQuery({
    queryKey: missingDefaultsQueryKey,
    queryFn: async () => {
      const result = await redirecting(
        unwrapAsync(
          adminCountOrganizationsWithoutUserSessionIssuer(
            redirectingClient(),
            {},
          ),
        ),
      );
      return result;
    },
    retry: false,
  });

  async function run(total: number) {
    const ok = await confirm({
      title: `Create "${DEFAULT_SLUG}" for ${total.toLocaleString()} organizations?`,
      description:
        "Each active organization without an organization MCP sign-in gets one, exactly as a new organization does: a shared authorization server on the Speakeasy host with the default session limits. Each is recorded in that organization's audit log under your name. Organizations that already have one are skipped, so it is safe to run again.",
      confirmLabel: "Create all",
    });
    if (!ok) return;

    stopRequested.current = false;
    let state: BulkProgress = {
      total,
      processed: 0,
      created: 0,
      skipped: 0,
      failures: [],
      running: true,
    };
    setProgress(state);
    let cursor: string | undefined;
    try {
      do {
        const batch = await redirecting(
          unwrapAsync(
            adminCreateDefaultUserSessionIssuers(
              redirectingClient(),
              { cursor },
              noRetries,
            ),
          ),
        );
        state = {
          ...state,
          processed: state.processed + batch.processed,
          created: state.created + batch.created,
          skipped: state.skipped + batch.skipped,
          failures: [...state.failures, ...batch.failures],
        };
        setProgress(state);
        cursor = batch.nextCursor || undefined;
      } while (cursor && !stopRequested.current);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setProgress({ ...state, running: false });
      await queryClient.invalidateQueries({ queryKey: stationQueryKey });
    }
  }

  const running = progress?.running ?? false;
  const percent =
    progress && progress.total > 0
      ? Math.min(100, Math.round((progress.processed / progress.total) * 100))
      : 0;

  return (
    <div className="max-w-3xl space-y-3 rounded-md border p-4">
      {confirmDialog}
      <div className="flex flex-wrap items-center gap-3">
        <p className="text-sm">
          {missing.isPending && "Counting organizations without one…"}
          {missing.isError && (
            <span className="text-destructive">
              {errorMessage(missing.error)}
            </span>
          )}
          {missing.isSuccess &&
            `${missing.data.count.toLocaleString()} active organizations have no organization MCP sign-in.`}
        </p>
        {missing.isSuccess && missing.data.count > 0 && !running && (
          <Button size="sm" onClick={() => void run(missing.data.count)}>
            Create "{DEFAULT_SLUG}" for all
          </Button>
        )}
        {running && (
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              stopRequested.current = true;
            }}
          >
            Stop after this batch
          </Button>
        )}
      </div>
      {progress && (
        <div className="space-y-2">
          <div
            className="bg-muted h-2 overflow-hidden rounded-full"
            role="progressbar"
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={percent}
          >
            <div
              className="bg-primary h-full"
              style={{ width: `${percent}%` }}
            />
          </div>
          <p className="text-muted-foreground text-sm">
            {progress.processed.toLocaleString()} of{" "}
            {progress.total.toLocaleString()} processed:{" "}
            {progress.created.toLocaleString()} created,{" "}
            {progress.skipped.toLocaleString()} skipped,{" "}
            {progress.failures.length.toLocaleString()} failed
            {running && "…"}
          </p>
          {progress.failures.length > 0 && (
            <ul className="max-h-48 space-y-1 overflow-auto text-xs">
              {progress.failures.map((failure) => (
                <li key={failure.organizationId}>
                  <span className="font-mono">{failure.organizationId}</span>:{" "}
                  <span className="text-destructive">{failure.error}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  );
}

function OrganizationIssuers({
  organization,
}: {
  organization: PickedOrganization;
}): JSX.Element {
  const organizationId = organization.id;
  const organizationLabel = `${organization.name} (${organization.id})`;
  const queryClient = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const [busy, setBusy] = useState(false);
  const [source, setSource] = useState<UserSessionIssuer | null>(null);
  const issuers = useQuery({
    queryKey: issuersQueryKey(organizationId),
    queryFn: () => listAllIssuers(organizationId),
    retry: false,
  });

  // Creating a default also changes the bulk count, so refresh the whole Station.
  const refresh = () =>
    queryClient.invalidateQueries({ queryKey: stationQueryKey });

  if (issuers.isPending) {
    return (
      <p className="text-muted-foreground flex items-center gap-2 text-sm">
        <Loader2Icon className="size-4 animate-spin" /> Loading MCP sign-ins
      </p>
    );
  }
  if (issuers.isError) {
    return (
      <p className="text-destructive text-sm">{errorMessage(issuers.error)}</p>
    );
  }

  const rows = issuers.data;
  const organizationLevel = rows.filter((row) =>
    isOrganizationLevel(row.issuer),
  );
  const target = organizationLevel.find(
    (row) => row.issuer.slug === DEFAULT_SLUG,
  )?.issuer;

  async function createDefault() {
    const ok = await confirm({
      title: `Create the "${DEFAULT_SLUG}" organization MCP sign-in?`,
      description: `For ${organizationLabel}. It is a shared authorization server on the Speakeasy host, with the default session limits: a 1-week inactivity timeout and a 45-day maximum.`,
      confirmLabel: "Create",
    });
    if (!ok) return;
    setBusy(true);
    try {
      await redirecting(
        unwrapAsync(
          adminCreateOrganizationUserSessionIssuer(
            redirectingClient(),
            { organizationId, slug: DEFAULT_SLUG },
            noRetries,
          ),
        ),
      );
      toast.success(`Created "${DEFAULT_SLUG}"`);
      await refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  async function renameToDefault(issuer: UserSessionIssuer) {
    const ok = await confirm({
      title: `Rename "${issuer.slug}" to "${DEFAULT_SLUG}"?`,
      description: `${organizationLabel}, MCP sign-in ${issuer.id}. Only the name changes. Its issuer URL, clients and sessions stay the same.`,
      confirmLabel: "Rename",
    });
    if (!ok) return;
    setBusy(true);
    try {
      await redirecting(
        unwrapAsync(
          adminRenameOrganizationUserSessionIssuer(
            redirectingClient(),
            { organizationId, id: issuer.id, slug: DEFAULT_SLUG },
            noRetries,
          ),
        ),
      );
      toast.success(`Renamed "${issuer.slug}" to "${DEFAULT_SLUG}"`);
      await refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="space-y-4">
      {confirmDialog}
      {organizationLevel.length === 0 ? (
        <div className="flex flex-wrap items-center gap-3 rounded-md border p-4">
          <p className="text-sm">
            This organization has no organization MCP sign-in.
          </p>
          <Button
            size="sm"
            disabled={busy}
            onClick={() => void createDefault()}
          >
            Create "{DEFAULT_SLUG}"
          </Button>
        </div>
      ) : (
        !target && (
          <p className="rounded-md border p-4 text-sm">
            This organization already has an organization MCP sign-in. Rename it
            to "{DEFAULT_SLUG}" below to consolidate into it.
          </p>
        )
      )}

      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>MCP sign-in</TableHead>
            <TableHead>Project</TableHead>
            <TableHead className="text-right">MCP servers</TableHead>
            <TableHead>Hosted</TableHead>
            <TableHead>Platform MCP</TableHead>
            <TableHead className="text-right">Action</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.length === 0 && (
            <TableRow>
              <TableCell colSpan={6} className="text-muted-foreground">
                This organization has no MCP sign-ins.
              </TableCell>
            </TableRow>
          )}
          {rows.map((row) => {
            const { issuer } = row;
            const isTarget = issuer.id === target?.id;
            return (
              <TableRow key={issuer.id}>
                <TableCell className="font-mono">
                  {issuer.slug}
                  <div className="text-muted-foreground text-xs">
                    {issuer.id}
                  </div>
                  {isTarget && (
                    <Badge variant="secondary" className="ml-2">
                      Target
                    </Badge>
                  )}
                </TableCell>
                <TableCell>
                  {isOrganizationLevel(issuer)
                    ? "Organization"
                    : (issuer.projectName ?? issuer.projectId)}
                </TableCell>
                <TableCell className="text-right">
                  {row.mcpServerCount}
                </TableCell>
                <TableCell>
                  {row.hostedMcpServerCount > 0
                    ? `Yes (${row.hostedMcpServerCount})`
                    : "No"}
                </TableCell>
                <TableCell>
                  {row.createdByPlatformMcpSetup ? "Yes" : "No"}
                </TableCell>
                <TableCell className="text-right">
                  {isTarget ? null : target ? (
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={busy}
                      onClick={() => setSource(issuer)}
                    >
                      Consolidate
                    </Button>
                  ) : isOrganizationLevel(issuer) ? (
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={busy}
                      onClick={() => void renameToDefault(issuer)}
                    >
                      Rename to default
                    </Button>
                  ) : null}
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>

      {source && target && (
        <ConsolidateDialog
          organizationId={organizationId}
          organizationLabel={organizationLabel}
          source={source}
          target={target}
          onClose={() => setSource(null)}
          onConsolidated={() => {
            setSource(null);
            void refresh();
          }}
        />
      )}
    </div>
  );
}

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

/** Why the preflight refuses the consolidation, in plain words. */
function preflightBlockers(
  preflight: OrganizationUserSessionIssuerMigratePreflight,
): string[] {
  const blockers: string[] = [];
  if (preflight.conflictingClientIds.length > 0) {
    blockers.push(
      `${plural(preflight.conflictingClientIds.length, "client is", "clients are")} registered with both and can't be merged: ${preflight.conflictingClientIds.join(", ")}.`,
    );
  }
  if (preflight.principalBindingConflictCount > 0) {
    blockers.push(
      `${plural(preflight.principalBindingConflictCount, "person is", "people are")} linked to an identity provider account through both.`,
    );
  }
  if (preflight.emaBindingConflictCount > 0) {
    blockers.push(
      `The target already has ${plural(preflight.emaBindingConflictCount, "enterprise-managed authorization link", "enterprise-managed authorization links")}.`,
    );
  }
  for (const impact of preflight.serverImpacts) {
    if (impact.impactSeverity === "blocker") {
      blockers.push(
        `${impact.mcpServerName} (${impact.projectName}): ${impact.reasons.join(", ")}.`,
      );
    }
  }
  // The server is the authority; never offer a consolidation it refuses.
  if (blockers.length === 0 && !preflight.canMigrate) {
    blockers.push("The preview reports a blocker.");
  }
  return blockers;
}

function ConsolidateDialog({
  organizationId,
  organizationLabel,
  source,
  target,
  onClose,
  onConsolidated,
}: {
  organizationId: string;
  organizationLabel: string;
  source: UserSessionIssuer;
  target: UserSessionIssuer;
  onClose: () => void;
  onConsolidated: () => void;
}): JSX.Element {
  const [consolidating, setConsolidating] = useState(false);
  const [migrateError, setMigrateError] = useState<string | null>(null);
  // The preview takes the consolidation's locks, so it runs only when asked
  // and is never cached.
  const preflight = useQuery({
    queryKey: [
      "consolidation-station-preflight",
      organizationId,
      source.id,
      target.id,
    ],
    queryFn: () =>
      redirecting(
        unwrapAsync(
          adminGetOrganizationUserSessionIssuerMigratePreflight(
            redirectingClient(),
            { organizationId, sourceId: source.id, targetId: target.id },
            noRetries,
          ),
        ),
      ),
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: Infinity,
    gcTime: 0,
  });

  const current =
    preflight.isFetching || preflight.isError ? undefined : preflight.data;
  const blockers = current ? preflightBlockers(current) : [];
  const canConsolidate =
    current !== undefined &&
    current.canMigrate &&
    blockers.length === 0 &&
    !consolidating;

  async function consolidate() {
    if (!current) return;
    setConsolidating(true);
    setMigrateError(null);
    try {
      const result = await redirecting(
        unwrapAsync(
          adminMigrateOrganizationUserSessionIssuer(
            redirectingClient(),
            {
              organizationId,
              sourceId: source.id,
              targetId: target.id,
              // Confirms exactly the warnings shown above.
              confirmedWarningsFingerprint:
                current.warningsFingerprint || undefined,
            },
            noRetries,
          ),
        ),
      );
      toast.success(
        `Consolidated "${source.slug}" into "${result.issuer.slug}": ${plural(result.clientsMigrated, "client", "clients")}, ${plural(result.sessionsMigrated, "session", "sessions")}`,
      );
      onConsolidated();
    } catch (error) {
      setMigrateError(errorMessage(error));
      // Settings may have changed since the preview; show the current one.
      void preflight.refetch();
    } finally {
      setConsolidating(false);
    }
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !consolidating) onClose();
      }}
    >
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            Consolidate "{source.slug}" into "{target.slug}"
          </DialogTitle>
          <DialogDescription>
            <span className="block text-xs">{organizationLabel}</span>
            <span className="block font-mono text-xs">
              {source.id} → {target.id}
            </span>
            Its clients, sessions and MCP servers move to "{target.slug}", then
            it is removed. Existing sessions keep working.
          </DialogDescription>
        </DialogHeader>

        {preflight.isFetching ? (
          <p className="text-muted-foreground flex items-center gap-2 text-sm">
            <Loader2Icon className="size-4 animate-spin" /> Checking what
            changes
          </p>
        ) : preflight.isError ? (
          <div className="space-y-2">
            <p className="text-destructive text-sm">
              {errorMessage(preflight.error)}
            </p>
            <Button
              size="sm"
              variant="outline"
              onClick={() => void preflight.refetch()}
            >
              Retry
            </Button>
          </div>
        ) : current ? (
          <PreflightSummary preflight={current} blockers={blockers} />
        ) : null}

        {migrateError && (
          <p className="text-destructive text-sm">{migrateError}</p>
        )}

        <DialogFooter>
          <Button variant="ghost" onClick={onClose} disabled={consolidating}>
            Cancel
          </Button>
          <Button disabled={!canConsolidate} onClick={() => void consolidate()}>
            {consolidating ? "Consolidating…" : "Consolidate"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function PreflightSummary({
  preflight,
  blockers,
}: {
  preflight: OrganizationUserSessionIssuerMigratePreflight;
  blockers: string[];
}): JSX.Element {
  const changed = preflight.serverImpacts.filter(
    (impact) => impact.impactSeverity === "warning",
  );
  return (
    <div className="space-y-3 text-sm">
      <p className="text-muted-foreground">
        {plural(preflight.clientCount, "client", "clients")},{" "}
        {plural(preflight.sessionCount, "session", "sessions")},{" "}
        {plural(
          preflight.consentCount,
          "sign-in approval",
          "sign-in approvals",
        )}{" "}
        and{" "}
        {plural(
          preflight.remoteSessionCount,
          "linked account",
          "linked accounts",
        )}{" "}
        move.
        {preflight.mergedClientIds.length > 0 &&
          ` ${plural(preflight.mergedClientIds.length, "client registered with both merges", "clients registered with both merge")} into the target's copy.`}
      </p>

      {blockers.length > 0 && (
        <div
          role="alert"
          className="border-destructive text-destructive rounded-md border p-3"
        >
          <p className="mb-1 font-medium">Can't consolidate:</p>
          <ul className="list-disc space-y-1 pl-4">
            {blockers.map((blocker) => (
              <li key={blocker}>{blocker}</li>
            ))}
          </ul>
        </div>
      )}

      {preflight.warnings.length > 0 && (
        <div className="rounded-md border p-3">
          <p className="mb-1 font-medium">
            The target's settings apply from now on:
          </p>
          <ul className="space-y-1">
            {preflight.warnings.map((warning) => (
              <li key={warning.field} className="break-all">
                <span className="font-medium">{warning.field}</span>:{" "}
                {warning.sourceValue || "(none)"} →{" "}
                {warning.targetValue || "(none)"}
              </li>
            ))}
          </ul>
        </div>
      )}

      {changed.length > 0 && (
        <div className="rounded-md border p-3">
          <p className="mb-1 font-medium">
            These MCP servers would change which accounts people connect:
          </p>
          <ul className="space-y-1">
            {changed.map((impact) => (
              <li key={impact.mcpServerId}>
                {impact.mcpServerName}{" "}
                <span className="text-muted-foreground">
                  · {impact.projectName}
                </span>
                : {impact.reasons.join(", ")}
              </li>
            ))}
          </ul>
        </div>
      )}

      {preflight.droppedClientLinks.length > 0 && (
        <p>
          {plural(
            preflight.droppedClientLinks.length,
            "OAuth client won't move",
            "OAuth clients won't move",
          )}
          , because nothing signs in through them afterwards:{" "}
          {preflight.droppedClientLinks
            .map((client) => client.clientId)
            .join(", ")}
          .
        </p>
      )}
    </div>
  );
}
