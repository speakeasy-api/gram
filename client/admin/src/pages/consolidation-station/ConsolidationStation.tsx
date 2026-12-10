// Consolidation Station: a temporary, one-time tool that moves one
// organization's MCP sign-ins onto a single organization MCP sign-in named
// "default". Delete this folder, its route, and its nav entry to remove it.

import { useState, type JSX } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Loader2Icon } from "lucide-react";
import { toast } from "sonner";

import { adminCreateOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminCreateOrganizationUserSessionIssuer";
import { adminGetOrganizationUserSessionIssuerMigratePreflight } from "@gram/admin-client/funcs/adminGetOrganizationUserSessionIssuerMigratePreflight";
import { adminListOrganizationUserSessionIssuers } from "@gram/admin-client/funcs/adminListOrganizationUserSessionIssuers";
import { adminMigrateOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminMigrateOrganizationUserSessionIssuer";
import { adminRenameOrganizationUserSessionIssuer } from "@gram/admin-client/funcs/adminRenameOrganizationUserSessionIssuer";
import type { AdminOrganizationUserSessionIssuer } from "@gram/admin-client/models/components/adminorganizationusersessionissuer";
import type { OrganizationUserSessionIssuerMigratePreflight } from "@gram/admin-client/models/components/organizationusersessionissuermigratepreflight";
import type { UserSessionIssuer } from "@gram/admin-client/models/components/usersessionissuer";
import { unwrapAsync } from "@gram/admin-client/types/fp";

import { useConfirmDialog } from "@/components/ConfirmDialog";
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

function issuersQueryKey(organizationId: string) {
  return ["consolidation-station", organizationId] as const;
}

function isOrganizationLevel(issuer: UserSessionIssuer): boolean {
  return issuer.projectId === "";
}

export function ConsolidationStationPage(): JSX.Element {
  const [input, setInput] = useState("");
  const [organizationId, setOrganizationId] = useState("");

  return (
    <div className="space-y-6 p-6">
      <div>
        <h1 className="text-2xl font-semibold">Consolidation Station</h1>
        <p className="text-muted-foreground max-w-3xl">
          Move an organization's MCP sign-ins onto one organization MCP sign-in
          named "default", one at a time. Each consolidation is previewed first
          and recorded in the organization's audit log under your name. Only
          available in prod.
        </p>
      </div>

      <form
        className="flex max-w-xl items-center gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          setOrganizationId(input.trim());
        }}
      >
        <Input
          aria-label="Organization ID"
          placeholder="Organization ID"
          value={input}
          onChange={(event) => setInput(event.target.value)}
        />
        <Button type="submit" disabled={input.trim() === ""}>
          Load
        </Button>
      </form>

      {organizationId !== "" && (
        <OrganizationIssuers
          key={organizationId}
          organizationId={organizationId}
        />
      )}
    </div>
  );
}

function OrganizationIssuers({
  organizationId,
}: {
  organizationId: string;
}): JSX.Element {
  const queryClient = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const [busy, setBusy] = useState(false);
  const [source, setSource] = useState<UserSessionIssuer | null>(null);
  const issuers = useQuery({
    queryKey: issuersQueryKey(organizationId),
    queryFn: () => listAllIssuers(organizationId),
    retry: false,
  });

  const refresh = () =>
    queryClient.invalidateQueries({
      queryKey: issuersQueryKey(organizationId),
    });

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
      description:
        "It gets the default session limits: a 1-week inactivity timeout and a 45-day maximum.",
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
      description: `MCP sign-in ${issuer.id}. Only the name changes. Its issuer URL, clients and sessions stay the same.`,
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
  source,
  target,
  onClose,
  onConsolidated,
}: {
  organizationId: string;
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
