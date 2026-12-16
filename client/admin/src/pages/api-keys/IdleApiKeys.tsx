import { useState, type JSX } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  DownloadIcon,
  Loader2Icon,
  PlayIcon,
  SearchCheckIcon,
} from "lucide-react";

import type { AdminIdleAPIKeyOrganization } from "@gram/admin-client/models/components/adminidleapikeyorganization";
import type { AdminIdleAPIKeyRevocationPreview } from "@gram/admin-client/models/components/adminidleapikeyrevocationpreview";
import type { AdminIdleAPIKeyRevocationRun } from "@gram/admin-client/models/components/adminidleapikeyrevocationrun";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { errorMessage } from "@/lib/gramAdminApi";
import { idleApiKeyRevocationPreviewQuery } from "@/lib/gramAdminClient";

import { useIdleRevocationRun } from "./useIdleRevocationRun";

function plural(n: number, one: string, many: string): string {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`;
}

function formatDate(date: Date | undefined): string {
  if (!date) return "Never";
  return date.toISOString().slice(0, 10);
}

function downloadJSON(
  name: string,
  content: AdminIdleAPIKeyRevocationPreview | AdminIdleAPIKeyRevocationRun,
) {
  const blob = new Blob([JSON.stringify(content, null, 2)], {
    type: "application/json",
  });
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = `${name}-${new Date().toISOString().slice(0, 10)}.json`;
  link.click();
  URL.revokeObjectURL(url);
}

function OrganizationKeys({
  organization,
}: {
  organization: AdminIdleAPIKeyOrganization;
}): JSX.Element {
  return (
    <section className="space-y-2 rounded-md border p-4">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="font-medium">{organization.name}</h2>
        <span className="text-muted-foreground text-sm">
          {organization.slug}
        </span>
        <Badge variant="outline">{organization.accountType || "unknown"}</Badge>
        {organization.internal && <Badge variant="secondary">Internal</Badge>}
        {organization.enforced ? (
          <Badge variant="destructive">Kill switch off</Badge>
        ) : (
          <Badge variant="outline">
            Logs only: kill switch on or unreadable
          </Badge>
        )}
        <span className="ml-auto text-sm">
          {plural(organization.idleKeys, "idle key", "idle keys")}
        </span>
      </div>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Prefix</TableHead>
            <TableHead>Created</TableHead>
            <TableHead>Last used</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {organization.keys.map((key) => (
            <TableRow key={key.id}>
              <TableCell>{key.name}</TableCell>
              <TableCell className="font-mono text-xs">
                {key.keyPrefix}
              </TableCell>
              <TableCell>{formatDate(key.createdAt)}</TableCell>
              <TableCell>{formatDate(key.lastUsedAt)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {organization.keys.length < organization.idleKeys && (
        <p className="text-muted-foreground text-sm">
          {plural(
            organization.idleKeys - organization.keys.length,
            "more key is",
            "more keys are",
          )}{" "}
          not listed.
        </p>
      )}
    </section>
  );
}

function RunResult({
  run,
}: {
  run: AdminIdleAPIKeyRevocationRun;
}): JSX.Element {
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-4">
        <p>
          Revoked {plural(run.revoked, "key", "keys")}.{" "}
          {run.loggedOnly > 0 &&
            `${plural(run.loggedOnly, "idle key was", "idle keys were")} counted but not revoked because the organization's kill switch was on or unreadable. `}
          {run.stoppedOnError &&
            "The run stopped on an error after revoking these keys, so eligible idle keys may remain. Run again to continue."}
          {!run.stoppedOnError &&
            run.outOfTime &&
            "The run stopped at its time budget, so eligible idle keys may remain. Run again to continue."}
        </p>
        <Button
          variant="outline"
          size="sm"
          className="ml-auto"
          onClick={() => downloadJSON("revoked-idle-api-keys", run)}
        >
          <DownloadIcon className="size-4" />
          Download JSON
        </Button>
      </div>
      {run.revokedKeys.length > 0 && (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Organization</TableHead>
              <TableHead>Name</TableHead>
              <TableHead>Prefix</TableHead>
              <TableHead>Created</TableHead>
              <TableHead>Last used</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {run.revokedKeys.map((key) => (
              <TableRow key={key.id}>
                <TableCell>
                  <div>{key.organizationName}</div>
                  <div className="text-muted-foreground text-xs">
                    {key.organizationSlug}
                  </div>
                </TableCell>
                <TableCell className="max-w-80 break-words whitespace-normal">
                  {key.name}
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {key.keyPrefix}
                </TableCell>
                <TableCell>{formatDate(key.createdAt)}</TableCell>
                <TableCell>{formatDate(key.lastUsedAt)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

export function IdleApiKeysPage(): JSX.Element {
  const idleRun = useIdleRevocationRun();
  const [confirm, confirmDialog] = useConfirmDialog();
  const [requested, setRequested] = useState(false);
  const running = idleRun.state.status === "running";
  const preview = useQuery({
    ...idleApiKeyRevocationPreviewQuery(),
    enabled: requested,
  });

  function dryRun() {
    idleRun.clear();
    if (!requested) {
      setRequested(true);
      return;
    }
    void preview.refetch();
  }

  async function runNow() {
    const ok = await confirm({
      title: "Run the idle API key revocation now?",
      description:
        "Runs the job now and lists every key it revokes. It stops after about two minutes, and eligible idle keys may then remain; the result says so and you can run again. It revokes idle keys in every organization whose kill switch is off, and only logs them where it is on. Each revocation is in the audit log. Revoked keys stop working at once and cannot be restored. The daily run at 00:00 UTC is unchanged.",
      confirmLabel: "Run now",
      destructive: true,
    });
    if (!ok) return;
    // An earlier dry run or report no longer describes the keys once a run
    // starts, so neither stays on screen.
    setRequested(false);
    await idleRun.start();
  }

  // Show only a dry run that finished in this visit. A cached result from an
  // earlier visit, or the previous result while a new dry run loads, is not
  // the current state.
  const current = requested && !preview.isFetching;
  const data = current && preview.isSuccess ? preview.data : undefined;
  const error = current ? preview.error : null;
  const enforced = (data?.organizations ?? [])
    .filter((organization) => organization.enforced)
    .reduce((sum, organization) => sum + organization.idleKeys, 0);

  return (
    <div className="mx-auto w-full max-w-6xl min-w-0 space-y-6 md:p-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold">Idle API keys</h1>
          <p className="text-muted-foreground max-w-3xl">
            Every day at 00:00 UTC a job revokes API keys older than 30 days
            that were never used. In free organizations and the Speakeasy staff
            organization it also revokes keys not used in the last 30 days.
            Where an organization&apos;s kill switch is on, the job only logs
            its keys. A dry run is a snapshot of idle keys, with each kill
            switch read after it, and changes nothing.
          </p>
        </div>
        <div className="flex gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={preview.isFetching || running}
            onClick={dryRun}
          >
            {preview.isFetching ? (
              <Loader2Icon className="size-4 animate-spin" />
            ) : (
              <SearchCheckIcon className="size-4" />
            )}
            Dry run
          </Button>
          <Button
            variant="destructive"
            size="sm"
            disabled={running}
            onClick={() => void runNow()}
          >
            {running ? (
              <Loader2Icon className="size-4 animate-spin" />
            ) : (
              <PlayIcon className="size-4" />
            )}
            Run now
          </Button>
        </div>
      </div>

      {running ? (
        <p className="text-muted-foreground">
          Running. This can take a few minutes.
        </p>
      ) : idleRun.state.status === "done" ? (
        <RunResult run={idleRun.state.run} />
      ) : idleRun.state.status === "unknown" ? (
        <p className="text-destructive">
          The run returned no report: {idleRun.state.error}. It may still have
          revoked keys. Each revocation is in its organization&apos;s audit log,
          and a dry run shows the idle keys left.
        </p>
      ) : error ? (
        <p className="text-destructive">{errorMessage(error)}</p>
      ) : data ? (
        <div className="space-y-4">
          <div className="flex flex-wrap items-center gap-4">
            <p>
              {plural(data.idleKeys, "idle key", "idle keys")} in{" "}
              {plural(
                data.organizations.length,
                "organization",
                "organizations",
              )}
              . Of these, {plural(enforced, "key is", "keys are")} in
              organizations whose kill switch is off. Snapshot from{" "}
              {data.asOf.toISOString().slice(11, 19)} UTC.
            </p>
            <Button
              variant="outline"
              size="sm"
              className="ml-auto"
              onClick={() => downloadJSON("idle-api-keys", data)}
            >
              <DownloadIcon className="size-4" />
              Download JSON
            </Button>
          </div>
          {data.truncated && (
            <p className="text-muted-foreground text-sm">
              The listing stopped at its limit. The counts cover every key.
            </p>
          )}
          {data.organizations.map((organization) => (
            <OrganizationKeys
              key={organization.id}
              organization={organization}
            />
          ))}
        </div>
      ) : (
        !preview.isFetching && (
          <p className="text-muted-foreground">
            Run a dry run to see a snapshot of idle keys.
          </p>
        )
      )}
      {confirmDialog}
    </div>
  );
}
