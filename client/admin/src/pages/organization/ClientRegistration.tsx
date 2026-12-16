import { Fragment, useRef, useState, type JSX } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { toast } from "sonner";
import type { AdminDcrClientCounts } from "@gram/admin-client/models/components/admindcrclientcounts";
import type { AdminDcrUsageIssuer } from "@gram/admin-client/models/components/admindcrusageissuer";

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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { organizationQuery } from "@/lib/adminQueries";
import { badgeTone } from "@/lib/badgeTone";
import { errorMessage, type AdminOrganization } from "@/lib/gramAdminApi";
import {
  dcrAdmissionPreviewQuery,
  organizationDcrUsageKeyPrefix,
  organizationDcrUsageQuery,
  setDcrAdmissionMode,
  type DcrAdmissionChangeRequest,
} from "@/lib/gramAdminClient";

type DcrMode = DcrAdmissionChangeRequest["dcrMode"];

// Indexed as plain string records: the server can send a value this build has
// never heard of, and it is then shown as sent.
const WARNING_LABELS: Record<string, string | undefined> = {
  cimd_disabled: "CIMD disabled",
  presets_catalog_gap: "Catalog gap",
  dcr_mode_unrecognized: "Unrecognized DCR mode",
  cimd_mode_unrecognized: "Unrecognized CIMD mode",
};

const WARNING_DETAILS: Record<string, string | undefined> = {
  cimd_disabled:
    "CIMD is disabled, so with DCR disabled too, new MCP clients have no automatic way to register. Staff can still create clients manually.",
  presets_catalog_gap:
    "CIMD admits only catalog clients, and an active DCR client's product has no enabled catalog document or custom CIMD URL.",
  dcr_mode_unrecognized:
    "The stored DCR mode is not one this server knows, so it resolves to enabled.",
  cimd_mode_unrecognized:
    "The stored CIMD mode is not one this server knows, so it resolves to disabled.",
};

const KIND_LABELS: Record<string, string | undefined> = {
  dcr: "DCR",
  operator: "Operator",
  cimd: "CIMD",
  first_party: "First party",
};

const COVERAGE_LABELS: Record<string, string | undefined> = {
  not_applicable: "",
  catalog: "In catalog",
  custom_url: "Custom CIMD URL",
  not_in_catalog: "Not in catalog",
  unidentified: "Unidentified",
};

function warningLabel(warning: string): string {
  return WARNING_LABELS[warning] ?? warning;
}

function warningDetail(warning: string): string {
  return WARNING_DETAILS[warning] ?? warning;
}

function formatDate(value: Date | undefined): string {
  return value
    ? value.toLocaleString(undefined, {
        dateStyle: "short",
        timeStyle: "short",
      })
    : "Never";
}

function clientTotal(counts: AdminDcrClientCounts): number {
  return counts.dcr + counts.operator + counts.cimd + counts.firstParty;
}

// Only the kinds present are listed, so the column stays narrow enough for
// the row actions to fit beside it.
function Counts({ counts }: { counts: AdminDcrClientCounts }): JSX.Element {
  const parts = [
    { count: counts.dcr, label: "DCR" },
    { count: counts.operator, label: "operator" },
    { count: counts.cimd, label: "CIMD" },
    { count: counts.firstParty, label: "first party" },
  ].filter((part) => part.count > 0);
  return (
    <span className="tabular-nums">
      {parts.length === 0
        ? "None"
        : parts.map((part) => `${part.count} ${part.label}`).join(" · ")}
    </span>
  );
}

function ModeBadge({
  mode,
  stored,
  unrecognized,
}: {
  mode: string;
  stored: string | undefined;
  unrecognized: boolean;
}): JSX.Element {
  const tone = mode === "disabled" ? badgeTone.neutral : badgeTone.warning;
  return (
    <span className="flex flex-col items-start gap-0.5">
      <Badge variant="outline" className={tone}>
        {mode}
      </Badge>
      <span className="text-muted-foreground text-xs">
        {stored === undefined
          ? "unset"
          : unrecognized
            ? `stored ${stored}`
            : "stored"}
      </span>
    </span>
  );
}

function Warnings({ warnings }: { warnings: string[] }): JSX.Element | null {
  if (warnings.length === 0) return null;
  return (
    <span className="flex flex-wrap gap-1">
      {warnings.map((warning) => (
        <Badge
          key={warning}
          variant="outline"
          className={badgeTone.destructive}
          title={warningDetail(warning)}
        >
          {warningLabel(warning)}
        </Badge>
      ))}
    </span>
  );
}

// Project names repeat across projects, so the slug, which does not, is shown
// with the name to keep two MCP sign-ins called the same apart.
function owner(issuer: {
  owner: string;
  projectId?: string | undefined;
  projectName?: string | undefined;
  projectSlug?: string | undefined;
}): string {
  if (issuer.owner !== "project") return "Organization";
  const name = issuer.projectName ?? issuer.projectId ?? "";
  const slug = issuer.projectSlug;
  return `Project ${name}${slug && slug !== name ? ` (${slug})` : ""}`.trim();
}

// The warnings' meanings in visible text, since a badge's title is out of
// reach of keyboard and screen-reader users.
function WarningLegend({
  warnings,
}: {
  warnings: string[];
}): JSX.Element | null {
  const distinct = [...new Set(warnings)];
  if (distinct.length === 0) return null;
  return (
    <dl className="text-sm">
      {distinct.map((warning) => (
        <div key={warning} className="flex flex-wrap gap-1">
          <dt className="font-medium">{warningLabel(warning)}:</dt>
          <dd className="text-muted-foreground">{warningDetail(warning)}</dd>
        </div>
      ))}
    </dl>
  );
}

export function ClientRegistrationRoute(): JSX.Element | null {
  const { idOrSlug } = useParams({ from: "/organizations/$idOrSlug" });
  const { data } = useQuery(organizationQuery(idOrSlug));
  if (!data) return null;
  return <ClientRegistration key={data.id} org={data} />;
}

export function ClientRegistration({
  org,
}: {
  org: AdminOrganization;
}): JSX.Element {
  const query = useQuery(organizationDcrUsageQuery(org.id));
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(new Set());
  const [change, setChange] = useState<DcrAdmissionChangeRequest | null>(null);
  const opener = useRef<HTMLElement | null>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const openChange = (next: DcrAdmissionChangeRequest): void => {
    opener.current =
      document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
    setChange(next);
  };
  const closeChange = (): void => {
    const target = opener.current;
    opener.current = null;
    setChange(null);
    // Once the dialog has unmounted, return focus to what opened it, or to
    // the heading when an applied change re-rendered that away.
    requestAnimationFrame(() => {
      if (target?.isConnected) target.focus();
      else heading.current?.focus();
    });
  };

  if (query.isPending) {
    return (
      <p role="status" className="text-muted-foreground text-sm">
        Loading...
      </p>
    );
  }
  if (query.isError) {
    return (
      <p role="alert" className="text-sm">
        Unable to load Dynamic Client Registration usage.{" "}
        {errorMessage(query.error)}
        <Button variant="ghost" onClick={() => void query.refetch()}>
          Retry
        </Button>
      </p>
    );
  }

  const report = query.data;
  const toggle = (id: string): void => {
    setExpanded((current) => {
      const next = new Set(current);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex max-w-3xl flex-col gap-1">
          <h3 ref={heading} tabIndex={-1} className="text-base font-semibold">
            Dynamic Client Registration
          </h3>
          <p className="text-muted-foreground text-sm">
            Active means a live session created or used since{" "}
            {report.windowStart.toLocaleDateString()}, and last activity counts
            live sessions only. Disabling DCR refuses new registrations; clients
            already registered keep working. Operator clients created before
            2026-11-20 are counted as DCR. CIMD coverage is judged by product,
            not by the exact document each client presents.
          </p>
        </div>
        {report.issuers.length > 0 && (
          <div className="flex flex-wrap gap-2">
            <Button
              variant="outline"
              disabled={report.issuersTruncated}
              onClick={() =>
                openChange({ organizationId: org.id, dcrMode: "enabled" })
              }
            >
              Enable DCR everywhere
            </Button>
            <Button
              variant="destructive"
              disabled={report.issuersTruncated}
              onClick={() =>
                openChange({ organizationId: org.id, dcrMode: "disabled" })
              }
            >
              Disable DCR everywhere
            </Button>
          </div>
        )}
      </div>

      {report.issuersTruncated && (
        <p role="note" className="text-sm">
          This organization has more MCP sign-ins than one report covers, so
          organization-wide changes are refused. Change MCP sign-ins one at a
          time.
        </p>
      )}
      {report.clientsTruncated && (
        <p role="note" className="text-sm">
          The report reached its client limit, so the last MCP sign-ins&apos;
          client counts, activity and warnings may be incomplete.
        </p>
      )}

      {report.issuers.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          This organization has no MCP sign-ins.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>MCP sign-in</TableHead>
              <TableHead>DCR</TableHead>
              <TableHead>CIMD</TableHead>
              <TableHead>Active clients</TableHead>
              <TableHead>DCR registrations</TableHead>
              <TableHead>Last activity</TableHead>
              <TableHead>Warnings</TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {report.issuers.map((issuer) => (
              <IssuerRows
                key={issuer.id}
                issuer={issuer}
                expanded={expanded.has(issuer.id)}
                onToggle={() => toggle(issuer.id)}
                onChange={(dcrMode) =>
                  openChange({
                    organizationId: org.id,
                    issuerId: issuer.id,
                    dcrMode,
                  })
                }
              />
            ))}
          </TableBody>
        </Table>
      )}

      <WarningLegend
        warnings={report.issuers.flatMap((issuer) => issuer.warnings)}
      />

      {change && <ChangeDialog change={change} onClose={closeChange} />}
    </div>
  );
}

function IssuerRows({
  issuer,
  expanded,
  onToggle,
  onChange,
}: {
  issuer: AdminDcrUsageIssuer;
  expanded: boolean;
  onToggle: () => void;
  onChange: (mode: DcrMode) => void;
}): JSX.Element {
  const target: DcrMode =
    issuer.dcrMode === "disabled" ? "enabled" : "disabled";
  return (
    <Fragment>
      <TableRow>
        <TableCell>
          <div className="flex flex-col">
            <span className="font-medium">{issuer.slug}</span>
            <span className="text-muted-foreground text-xs">
              {owner(issuer)}
            </span>
          </div>
        </TableCell>
        <TableCell>
          <ModeBadge
            mode={issuer.dcrMode}
            stored={issuer.dcrModeStored}
            unrecognized={issuer.dcrModeUnrecognized}
          />
        </TableCell>
        <TableCell>
          <ModeBadge
            mode={issuer.cimdMode}
            stored={issuer.cimdModeStored}
            unrecognized={issuer.cimdModeUnrecognized}
          />
          {issuer.customCimdClientCount > 0 && (
            <span className="text-muted-foreground block text-xs">
              {issuer.customCimdClientCount} custom URLs
            </span>
          )}
        </TableCell>
        <TableCell className="text-sm">
          <Counts counts={issuer.activeClients} />
          {clientTotal(issuer.clients) > 0 && (
            <span className="text-muted-foreground block text-xs">
              of <Counts counts={issuer.clients} />
            </span>
          )}
        </TableCell>
        <TableCell className="tabular-nums">
          {issuer.dcrRegistrationsInWindow}
        </TableCell>
        <TableCell className="text-sm">
          {formatDate(issuer.lastActivityAt)}
        </TableCell>
        <TableCell>
          <Warnings warnings={issuer.warnings} />
        </TableCell>
        <TableCell>
          <div className="flex justify-end gap-2">
            <Button
              variant="ghost"
              size="sm"
              aria-expanded={expanded}
              onClick={onToggle}
              disabled={issuer.clientGroups.length === 0}
            >
              Clients
            </Button>
            <Button
              variant={target === "disabled" ? "destructive" : "outline"}
              size="sm"
              onClick={() => onChange(target)}
            >
              {target === "disabled" ? "Disable DCR" : "Enable DCR"}
            </Button>
          </div>
        </TableCell>
      </TableRow>
      {expanded && (
        <TableRow>
          <TableCell colSpan={8} className="bg-muted/40">
            <Table aria-label={`Clients of ${issuer.slug}`}>
              <TableHeader>
                <TableRow>
                  <TableHead>Client name</TableHead>
                  <TableHead>Kind</TableHead>
                  <TableHead>Active</TableHead>
                  <TableHead>Clients</TableHead>
                  <TableHead>Last activity</TableHead>
                  <TableHead>CIMD alternative</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {issuer.clientGroups.map((group) => (
                  <TableRow key={`${group.kind}:${group.name}`}>
                    <TableCell>{group.name || "(unnamed)"}</TableCell>
                    <TableCell>
                      {KIND_LABELS[group.kind] ?? group.kind}
                    </TableCell>
                    <TableCell className="tabular-nums">
                      {group.activeClients}
                    </TableCell>
                    <TableCell className="tabular-nums">
                      {group.clients}
                    </TableCell>
                    <TableCell>{formatDate(group.lastActivityAt)}</TableCell>
                    <TableCell>
                      {COVERAGE_LABELS[group.cimdCoverage] ??
                        group.cimdCoverage}
                      {group.productId && (
                        <span className="text-muted-foreground block text-xs">
                          {group.productId}
                        </span>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {issuer.clientGroupsTruncated && (
              <p className="text-muted-foreground mt-2 text-xs">
                More client names exist than are listed; the counts cover all of
                them.
              </p>
            )}
          </TableCell>
        </TableRow>
      )}
    </Fragment>
  );
}

function ChangeDialog({
  change,
  onClose,
}: {
  change: DcrAdmissionChangeRequest;
  onClose: () => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const preview = useQuery(dcrAdmissionPreviewQuery(change));
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const changing = preview.data?.issuers.filter((issuer) => issuer.changed);
  const disabling = change.dcrMode === "disabled";
  const scope = change.issuerId ? "this MCP sign-in" : "every MCP sign-in";

  const apply = async (): Promise<void> => {
    if (!preview.data) return;
    setPending(true);
    setError(null);
    try {
      const result = await setDcrAdmissionMode(
        change,
        preview.data.fingerprint,
      );
      const count = result.issuers.filter((issuer) => issuer.changed).length;
      toast.success(
        `DCR ${change.dcrMode} on ${count} MCP sign-in${count === 1 ? "" : "s"}`,
      );
      await queryClient.invalidateQueries({
        queryKey: organizationDcrUsageKeyPrefix,
      });
      onClose();
    } catch (e) {
      // The change may have committed even though its answer was lost, so
      // read the report again as well as the preview.
      setError(errorMessage(e));
      await Promise.all([
        preview.refetch(),
        queryClient.invalidateQueries({
          queryKey: organizationDcrUsageKeyPrefix,
        }),
      ]);
    } finally {
      setPending(false);
    }
  };

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) onClose();
      }}
    >
      <DialogContent className="flex max-h-[calc(100dvh-2rem)] flex-col sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>
            {disabling ? "Disable" : "Enable"} DCR on {scope}?
          </DialogTitle>
          <DialogDescription>
            {disabling
              ? "New MCP clients will not be able to register through DCR. Clients already registered keep working. "
              : "New MCP clients will be able to register through DCR again. "}
            Each changed MCP sign-in records an update in the
            organization&apos;s audit log.
          </DialogDescription>
        </DialogHeader>

        {preview.isPending && (
          <p role="status" className="text-muted-foreground text-sm">
            Loading preview...
          </p>
        )}
        {preview.isError && (
          <p role="alert" className="text-sm">
            Unable to preview this change. {errorMessage(preview.error)}
          </p>
        )}
        <div className="min-h-0 flex-1 overflow-y-auto">
          {preview.data && (
            <Table aria-label="Preview">
              <TableHeader>
                <TableRow>
                  <TableHead>MCP sign-in</TableHead>
                  <TableHead>Before</TableHead>
                  <TableHead>After</TableHead>
                  <TableHead>Warnings</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {preview.data.issuers.map((issuer) => (
                  <TableRow key={issuer.id}>
                    <TableCell>
                      <span className="font-medium">{issuer.slug}</span>
                      <span className="text-muted-foreground block text-xs">
                        {owner(issuer)}
                      </span>
                    </TableCell>
                    <TableCell>
                      {issuer.before}
                      {issuer.beforeStored === undefined && (
                        <span className="text-muted-foreground text-xs">
                          {" "}
                          (unset)
                        </span>
                      )}
                    </TableCell>
                    <TableCell>
                      {issuer.changed ? issuer.after : "No change"}
                    </TableCell>
                    <TableCell>
                      <Warnings warnings={issuer.warnings} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {preview.data && (
            <WarningLegend
              warnings={preview.data.issuers.flatMap(
                (issuer) => issuer.warnings,
              )}
            />
          )}
        </div>

        {error && (
          <p role="alert" className="text-sm">
            {error}
          </p>
        )}

        <DialogFooter>
          <Button variant="ghost" disabled={pending} onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant={disabling ? "destructive" : "default"}
            disabled={
              pending ||
              !preview.data ||
              preview.isFetching ||
              preview.isError ||
              changing?.length === 0
            }
            onClick={() => void apply()}
          >
            {changing === undefined
              ? `${disabling ? "Disable" : "Enable"} DCR`
              : changing.length === 0
                ? "Nothing to change"
                : `${disabling ? "Disable" : "Enable"} DCR on ${changing.length} MCP sign-in${changing.length === 1 ? "" : "s"}`}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
