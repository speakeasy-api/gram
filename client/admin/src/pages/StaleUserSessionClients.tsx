import { useState, type JSX } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Loader2Icon, RefreshCwIcon } from "lucide-react";
import { toast } from "sonner";

import type { AdminStaleUserSessionClients } from "@gram/admin-client/models/components/adminstaleusersessionclients";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { errorMessage } from "@/lib/gramAdminApi";
import {
  revokeStaleUserSessionClients,
  staleUserSessionClientsQuery,
} from "@/lib/gramAdminClient";

const MIN_IDLE_DAYS = 30;
const MAX_IDLE_DAYS = 3650;

function plural(n: number, one: string, many: string): string {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`;
}

// Where the revoke reaches: its organizations, and its platform-wide clients,
// which belong to none.
function revokeScope(preview: AdminStaleUserSessionClients): string {
  const parts: string[] = [];
  if (preview.organizationCount > 0) {
    parts.push(
      plural(preview.organizationCount, "organization", "organizations"),
    );
  }
  if (preview.platformGlobal > 0) {
    parts.push(
      plural(
        preview.platformGlobal,
        "platform-wide client",
        "platform-wide clients",
      ),
    );
  }
  return parts.join(" plus ");
}

export function StaleUserSessionClientsPage(): JSX.Element {
  const client = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const [idleDaysInput, setIdleDaysInput] = useState(String(MIN_IDLE_DAYS));
  const [idleDays, setIdleDays] = useState(MIN_IDLE_DAYS);
  const [revoking, setRevoking] = useState(false);
  const [lastRun, setLastRun] = useState<string | undefined>();
  const preview = useQuery(staleUserSessionClientsQuery(idleDays));
  const data = preview.data;

  const parsedIdleDays = Number(idleDaysInput);
  const idleDaysValid =
    Number.isInteger(parsedIdleDays) &&
    parsedIdleDays >= MIN_IDLE_DAYS &&
    parsedIdleDays <= MAX_IDLE_DAYS;

  async function revoke(previewed: AdminStaleUserSessionClients) {
    const ok = await confirm({
      title: `Revoke ${plural(previewed.revocable, "stale client", "stale clients")}?`,
      description: `Revokes every user session client not used since ${previewed.cutoff.toISOString()} (${previewed.idleDays} days), across ${revokeScope(previewed)}, and closes their remaining sessions, all of which have expired tokens. Upstream grants are left alone. An app that still holds one of these registrations gets invalid_client and has to register again. Nothing is written to customer audit logs. If the clients have changed since this preview, nothing is revoked.`,
      confirmLabel: "Revoke",
      destructive: true,
    });
    if (!ok) return;
    setRevoking(true);
    try {
      const run = await revokeStaleUserSessionClients(
        previewed.cutoff,
        previewed.revocable,
        previewed.fingerprint,
      );
      const summary = `Revoked ${plural(run.revokedClients, "client", "clients")} and closed ${plural(run.closedSessions, "session", "sessions")}.`;
      setLastRun(summary);
      toast.success(summary);
    } catch (e) {
      // A refused or failed revoke changes nothing: it runs in one transaction.
      toast.error(errorMessage(e));
    } finally {
      setRevoking(false);
      void client.invalidateQueries({
        queryKey: staleUserSessionClientsQuery(idleDays).queryKey,
      });
    }
  }

  return (
    <div className="space-y-6 p-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold">Stale session clients</h1>
          <p className="text-muted-foreground max-w-3xl">
            OAuth clients registered on user session issuers pile up: many apps
            register a new client every time they connect. This revokes every
            client nobody has used for the idle period: no sign-in, refresh,
            token use or consent since the cutoff. Clients bound to assistant
            runtimes or workloads, clients resolved from a Client ID Metadata
            Document, and clients with a refresh token that hasn't expired are
            never revoked here.
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          disabled={preview.isFetching || revoking}
          onClick={() => void preview.refetch()}
        >
          <RefreshCwIcon className="size-4" />
          Refresh
        </Button>
      </div>

      <form
        className="flex flex-wrap items-end gap-3"
        onSubmit={(event) => {
          event.preventDefault();
          if (idleDaysValid) setIdleDays(parsedIdleDays);
        }}
      >
        <label className="space-y-1 text-sm">
          <span className="text-muted-foreground block">
            Idle for at least (days)
          </span>
          <Input
            aria-label="Idle days"
            type="number"
            min={MIN_IDLE_DAYS}
            max={MAX_IDLE_DAYS}
            value={idleDaysInput}
            onChange={(event) => setIdleDaysInput(event.target.value)}
            className="w-32"
          />
        </label>
        <Button
          type="submit"
          variant="outline"
          size="sm"
          disabled={!idleDaysValid || revoking}
        >
          Preview
        </Button>
        {!idleDaysValid && (
          <span className="text-destructive text-sm">
            Enter a whole number from {MIN_IDLE_DAYS} to {MAX_IDLE_DAYS}.
          </span>
        )}
      </form>

      {preview.isLoading ? (
        <div className="text-muted-foreground flex items-center gap-2">
          <Loader2Icon className="size-4 animate-spin" /> Counting
        </div>
      ) : preview.error ? (
        <p className="text-destructive">{errorMessage(preview.error)}</p>
      ) : data ? (
        <>
          <section className="flex flex-col gap-4 rounded-lg border p-4">
            <div className="space-y-1">
              <h2 className="text-lg font-semibold">
                {plural(data.revocable, "client", "clients")} to revoke
              </h2>
              <p className="text-muted-foreground text-sm">
                Not used since {data.cutoff.toISOString()} ({data.idleDays} days
                ago).
              </p>
            </div>

            <dl className="grid max-w-md grid-cols-[1fr_auto] gap-x-6 gap-y-1 text-sm">
              {(
                [
                  ["Never used", data.neverUsed],
                  ["Used, but not since the cutoff", data.usedBeforeCutoff],
                  ["Kept: assistant runtime or workload", data.skippedWorkload],
                  [
                    "Kept: Client ID Metadata Document",
                    data.skippedMetadataDocument,
                  ],
                  ["Kept: session still live", data.skippedLiveRefresh],
                ] as Array<[string, number]>
              ).map(([label, value]) => (
                <div key={label} className="contents">
                  <dt className="text-muted-foreground">{label}</dt>
                  <dd className="text-right tabular-nums">
                    {value.toLocaleString()}
                  </dd>
                </div>
              ))}
            </dl>

            <div className="flex flex-wrap items-center gap-3">
              <Button
                variant="destructive"
                size="sm"
                disabled={
                  revoking || preview.isFetching || data.revocable === 0
                }
                onClick={() => void revoke(data)}
              >
                {revoking && <Loader2Icon className="size-4 animate-spin" />}
                {data.revocable === 0
                  ? "Nothing to revoke"
                  : `Revoke ${plural(data.revocable, "client", "clients")}`}
              </Button>
              {lastRun && (
                <span className="text-muted-foreground text-sm">
                  Last run: {lastRun}
                </span>
              )}
            </div>
          </section>

          <section className="space-y-3">
            <div className="space-y-1">
              <h2 className="text-lg font-semibold">By organization</h2>
              <p className="text-muted-foreground max-w-3xl text-sm">
                {plural(
                  data.organizationCount,
                  "organization has",
                  "organizations have",
                )}{" "}
                clients to revoke, most first.
                {data.platformGlobal > 0 &&
                  ` Another ${plural(data.platformGlobal, "platform-wide client belongs", "platform-wide clients belong")} to no organization.`}
                {data.organizationCount + (data.platformGlobal > 0 ? 1 : 0) >
                  data.organizations.length &&
                  ` Showing the first ${data.organizations.length.toLocaleString()} rows.`}
              </p>
            </div>
            {data.organizations.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                No organization has stale clients to revoke.
              </p>
            ) : (
              <div className="rounded-lg border">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Organization</TableHead>
                      <TableHead className="text-right">
                        Clients to revoke
                      </TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {data.organizations.map((organization) => (
                      <TableRow key={organization.organizationId}>
                        <TableCell>
                          {organization.name ? (
                            <Link
                              to="/organizations/$idOrSlug"
                              params={{ idOrSlug: organization.organizationId }}
                              className="font-medium underline-offset-4 hover:underline"
                            >
                              {organization.name}
                            </Link>
                          ) : (
                            <span className="text-muted-foreground">
                              {organization.organizationId || "No organization"}
                            </span>
                          )}
                          <div className="text-muted-foreground text-xs">
                            {organization.slug}
                          </div>
                        </TableCell>
                        <TableCell className="text-right tabular-nums">
                          {organization.revocable.toLocaleString()}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </section>
        </>
      ) : null}
      {confirmDialog}
    </div>
  );
}
