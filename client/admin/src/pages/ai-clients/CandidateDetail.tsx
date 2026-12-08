import { useRef, useState, type JSX, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "@tanstack/react-router";
import type { AdminCIMDClientCandidate } from "@gram/admin-client/models/components/admincimdclientcandidate";
import type { AdminCIMDClientCandidateDetail } from "@gram/admin-client/models/components/admincimdclientcandidatedetail";
import type { Decision } from "@gram/admin-client/models/components/decidecimdclientcandidaterequestbody";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { CopyValue } from "@/components/CopyValue";
import { DataTable } from "@/components/data-table";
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
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { cimdCandidateQuery, cimdCandidatesListKey } from "@/lib/adminQueries";
import { badgeTone } from "@/lib/badgeTone";
import { cimdCandidateName } from "@/lib/cimdCandidateName";
import { errorMessage } from "@/lib/gramAdminApi";
import { decideCIMDClientCandidate } from "@/lib/gramAdminClient";

import { staffLabel } from "./aiProductLabels";
import { ApproveCandidate } from "./ApproveCandidate";
import {
  DELETED_ISSUERS_ONLY,
  fmtDateTimeUtc,
  reachLabel,
  reachSummary,
  statusLabel,
  statusTone,
} from "./candidateLabels";

// The API accepts at most this many characters of reason.
const MAX_REASON_LENGTH = 1000;

const RECORD_LINK =
  "underline [overflow-wrap:anywhere] decoration-muted-foreground/40 underline-offset-4 hover:decoration-foreground";

function Field({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="grid gap-1 py-2 text-sm sm:grid-cols-[12rem_minmax(0,1fr)] sm:gap-4">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </div>
  );
}

function Timestamp({ value }: { value: Date }): JSX.Element {
  return <time dateTime={value.toISOString()}>{fmtDateTimeUtc(value)}</time>;
}

const DECISIONS: Record<
  Decision,
  {
    action: string;
    title: (name: string) => string;
    consequence: string;
    reasonLabel: string;
    reasonRequired: boolean;
    destructive: boolean;
  }
> = {
  customer_specific: {
    action: "Mark customer-specific",
    title: (name) => `Mark ${name} customer-specific?`,
    consequence:
      "This client belongs to one customer. It stays out of the shared catalog and won't return for review. You can't undo this.",
    reasonLabel: "Note (optional)",
    reasonRequired: false,
    destructive: false,
  },
  dismissed: {
    action: "Dismiss",
    title: (name) => `Dismiss ${name}?`,
    consequence:
      "This client won't be added to the shared catalog or return for review. You can't undo this.",
    reasonLabel: "Reason (required)",
    reasonRequired: true,
    destructive: true,
  },
};

function isConflict(error: unknown): boolean {
  return (
    error instanceof ServiceError &&
    error.statusCode === 409 &&
    error.data$.name === "conflict"
  );
}

function Decide({
  candidate,
  detailKey,
  onDecided,
}: {
  candidate: AdminCIMDClientCandidate;
  // The key the page reads, which follows the address rather than the
  // canonical ID.
  detailKey: ReturnType<typeof cimdCandidateQuery>["queryKey"];
  onDecided: (notice: string) => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const [choice, setChoiceState] = useState<Decision>();
  const [reason, setReason] = useState("");
  // The button that opened the dialog, so Cancel and Escape can return to it.
  const openedFrom = useRef<HTMLElement | null>(null);
  // Each dialog starts with an empty reason, so text typed for one decision
  // never carries into another.
  const setChoice = (next: Decision | undefined): void => {
    setChoiceState(next);
    setReason("");
  };

  const decide = useMutation({
    mutationFn: (decision: Decision) =>
      decideCIMDClientCandidate({
        id: candidate.id,
        decision,
        reason: reason.trim() || undefined,
      }),
    onSuccess: async (decided) => {
      // A detail read already in flight would land on top of the decision.
      await queryClient.cancelQueries({ queryKey: detailKey });
      queryClient.setQueryData(detailKey, decided);
      onDecided("Decision saved.");
    },
    onError: (error) => {
      // The client was decided already, possibly by another staff member;
      // show the decision that stands.
      if (isConflict(error)) {
        setChoice(undefined);
        onDecided("This client was already decided.");
        void queryClient.invalidateQueries({ queryKey: detailKey });
      }
    },
    onSettled: async () => {
      // A first read in flight would otherwise land with pre-decision rows.
      await queryClient.cancelQueries({ queryKey: cimdCandidatesListKey });
      await queryClient.invalidateQueries({ queryKey: cimdCandidatesListKey });
    },
  });

  const open = (decision: Decision, from: HTMLElement): void => {
    openedFrom.current = from;
    decide.reset();
    setChoice(decision);
  };
  const cancel = (): void => {
    if (decide.isPending) return;
    flushSync(() => setChoice(undefined));
    decide.reset();
    openedFrom.current?.focus();
  };

  const shown = choice ? DECISIONS[choice] : undefined;
  const missingReason = !!shown?.reasonRequired && reason.trim() === "";
  const name = cimdCandidateName(candidate);

  return (
    <div className="flex shrink-0 flex-wrap gap-2">
      <ApproveCandidate
        candidate={candidate}
        detailKey={detailKey}
        onApproved={onDecided}
      />
      <Button
        variant="outline"
        size="sm"
        onClick={(event) => open("customer_specific", event.currentTarget)}
      >
        {DECISIONS.customer_specific.action}
      </Button>
      <Button
        variant="outline"
        size="sm"
        onClick={(event) => open("dismissed", event.currentTarget)}
      >
        {DECISIONS.dismissed.action}
      </Button>
      <Dialog
        open={!!shown}
        onOpenChange={(next) => {
          if (!next) cancel();
        }}
      >
        {shown && choice && (
          <DialogContent
            // A long address must not push the reason and buttons off a phone
            // screen.
            className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
            showCloseButton={!decide.isPending}
            onCloseAutoFocus={(event) => {
              if (openedFrom.current?.isConnected) {
                event.preventDefault();
                openedFrom.current.focus();
              }
            }}
          >
            <DialogHeader className="min-w-0">
              <DialogTitle className="[overflow-wrap:anywhere]">
                {shown.title(name)}
              </DialogTitle>
              <DialogDescription asChild>
                <div className="flex flex-col gap-2">
                  {name !== candidate.url && (
                    <code className="text-foreground text-xs break-all">
                      {candidate.url}
                    </code>
                  )}
                  <span>{reachSummary(candidate)}</span>
                  <span>{shown.consequence}</span>
                </div>
              </DialogDescription>
            </DialogHeader>
            <label className="grid gap-2 text-sm">
              {shown.reasonLabel}
              <Textarea
                value={reason}
                maxLength={MAX_REASON_LENGTH}
                disabled={decide.isPending}
                onChange={(event) => setReason(event.target.value)}
              />
            </label>
            {decide.error && (
              <p role="alert" className="text-destructive text-sm">
                Could not save the decision. {errorMessage(decide.error)}
              </p>
            )}
            <DialogFooter>
              <Button
                variant="ghost"
                size="sm"
                disabled={decide.isPending}
                onClick={cancel}
              >
                Cancel
              </Button>
              <Button
                variant={shown.destructive ? "destructive" : "default"}
                size="sm"
                disabled={decide.isPending || missingReason}
                onClick={() => decide.mutate(choice)}
              >
                {decide.isPending ? "Saving…" : shown.action}
              </Button>
            </DialogFooter>
          </DialogContent>
        )}
      </Dialog>
    </div>
  );
}

function Overview({
  candidate,
}: {
  candidate: AdminCIMDClientCandidate;
}): JSX.Element {
  return (
    <section className="flex flex-col gap-2">
      <h2 className="text-base font-semibold">Overview</h2>
      <dl className="divide-y">
        <Field label="CIMD URL">
          <CopyValue
            label="CIMD URL"
            value={candidate.url}
            className="min-w-0 break-all whitespace-normal"
          />
        </Field>
        <Field label="Seen by">
          {candidate.issuerCount === 0 ? (
            <span className="text-muted-foreground">
              {DELETED_ISSUERS_ONLY}
            </span>
          ) : (
            reachLabel(candidate.organizationCount, candidate.issuerCount)
          )}
          {candidate.platformWide && (
            <div className="text-muted-foreground">
              Also seen by a shared Speakeasy sign-in that is not tied to one
              organization.
            </div>
          )}
        </Field>
        <Field label="First seen">
          <Timestamp value={candidate.firstSeenAt} />
        </Field>
        <Field label="Last seen">
          <Timestamp value={candidate.lastSeenAt} />
        </Field>
      </dl>
    </section>
  );
}

function SavedDecision({
  detail,
}: {
  detail: AdminCIMDClientCandidateDetail;
}): JSX.Element {
  const { candidate } = detail;
  return (
    <section className="flex flex-col gap-2">
      <h2 className="text-base font-semibold">Decision</h2>
      <dl className="divide-y">
        <Field label="Decision">{statusLabel(candidate.status)}</Field>
        {candidate.reviewedAt && (
          <Field label="Decided">
            <Timestamp value={candidate.reviewedAt} />
          </Field>
        )}
        {detail.reviewedBy && (
          <Field label="Decided by">{staffLabel(detail.reviewedBy)}</Field>
        )}
        {detail.productId && (
          <Field label="AI product">
            <Link
              to="/ai-clients/products/$productId"
              params={{ productId: detail.productId }}
              className={RECORD_LINK}
            >
              {detail.productName ?? detail.productId}
            </Link>
          </Field>
        )}
        {detail.reason && (
          <Field label="Reason">
            <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">
              {detail.reason}
            </p>
          </Field>
        )}
      </dl>
    </section>
  );
}

function Sightings({
  detail,
}: {
  detail: AdminCIMDClientCandidateDetail;
}): JSX.Element {
  return (
    <section className="flex flex-col gap-2">
      <h2 className="text-base font-semibold">Where this client was seen</h2>
      <div className="overflow-x-auto rounded-lg border">
        <DataTable cellPadding="condensed">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead scope="col" className="sm:w-1/3">
                Issuer
              </TableHead>
              <TableHead scope="col">Organization</TableHead>
              <TableHead scope="col" className="sm:w-56">
                Last seen
              </TableHead>
            </TableRow>
          </TableHeader>
          <DataTable.Body>
            {detail.sightings.length === 0 ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                The issuers that saw this client no longer exist.
              </DataTable.NoResultsMessage>
            ) : (
              detail.sightings.map((sighting) => (
                <TableRow key={sighting.userSessionIssuerId}>
                  <TableCell>
                    <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                      <code className="text-xs">{sighting.issuerSlug}</code>
                      {sighting.issuerDeleted && (
                        <Badge variant="outline" className={badgeTone.neutral}>
                          Deleted
                        </Badge>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    {sighting.organizationId ? (
                      <Link
                        to="/organizations/$idOrSlug"
                        params={{ idOrSlug: sighting.organizationId }}
                        className={RECORD_LINK}
                      >
                        {sighting.organizationName ?? sighting.organizationId}
                      </Link>
                    ) : (
                      <Badge variant="outline" className={badgeTone.neutral}>
                        Platform-wide
                      </Badge>
                    )}
                  </TableCell>
                  <TableCell className="text-muted-foreground whitespace-normal sm:whitespace-nowrap">
                    <Timestamp value={sighting.lastSeenAt} />
                  </TableCell>
                </TableRow>
              ))
            )}
          </DataTable.Body>
        </DataTable>
      </div>
      {detail.sightingsTruncated && (
        <p className="text-muted-foreground text-sm">
          Only the {detail.sightings.length} most recent issuers are shown.
        </p>
      )}
    </section>
  );
}

export function CandidateDetail(): JSX.Element {
  const { candidateId } = useParams({
    from: "/ai-clients/review/$candidateId",
  });
  const detailQuery = cimdCandidateQuery(candidateId);
  const candidate = useQuery(detailQuery);
  // Outlives the decision buttons, which leave once the client is decided.
  const [notice, setNotice] = useState<{ id: string; text: string }>();
  // Where the keyboard lands when a decision removes the buttons.
  const heading = useRef<HTMLHeadingElement>(null);

  if (candidate.isPending) {
    return <p className="text-muted-foreground text-sm">Loading client…</p>;
  }

  if (candidate.error) {
    // Only the server's own not-found answer means the ID is unknown; a 404
    // from anything in front of it is an ordinary failure.
    const missing =
      candidate.error instanceof ServiceError &&
      candidate.error.statusCode === 404 &&
      candidate.error.data$.name === "not_found";
    return (
      <div role="alert" className="flex flex-col gap-3">
        <p className="text-sm">
          {missing
            ? "No client in the client review queue has this ID."
            : `Could not load this client. ${errorMessage(candidate.error)}`}
        </p>
        <div className="flex gap-2">
          {!missing && (
            <Button
              variant="outline"
              size="sm"
              disabled={candidate.isFetching}
              onClick={() => void candidate.refetch()}
            >
              Try again
            </Button>
          )}
          <Button variant="ghost" size="sm" asChild>
            <Link to="/ai-clients/review" search={(previous) => previous}>
              Back to the client review queue
            </Link>
          </Button>
        </div>
      </div>
    );
  }

  const detail = candidate.data;
  const data = detail.candidate;
  const pending = data.status === "pending";
  return (
    <div className="flex max-w-5xl flex-col gap-6">
      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h1
              ref={heading}
              tabIndex={-1}
              data-candidate-id={data.id}
              className="text-xl font-semibold break-all outline-none"
            >
              {cimdCandidateName(data)}
            </h1>
            <Badge variant="outline" className={statusTone(data.status)}>
              {statusLabel(data.status)}
            </Badge>
          </div>
          {pending && (
            <Decide
              // A new candidate gets a fresh form, so a dialog open for one is
              // never submitted for another.
              key={data.id}
              candidate={data}
              detailKey={detailQuery.queryKey}
              onDecided={(text) => {
                const decidedId = data.id;
                setNotice({ id: decidedId, text });
                // Staff may have moved to another client while it saved.
                setTimeout(() => {
                  const target = heading.current;
                  if (
                    target?.isConnected &&
                    target.dataset.candidateId === decidedId
                  ) {
                    target.focus();
                  }
                });
              }}
            />
          )}
        </div>
        {pending && (
          <p className="text-muted-foreground text-sm">
            This client presented this CIMD URL as its client_id at MCP sign-in
            and is waiting for review. Approve runs a live check, then adds an
            enabled exact-URL CIMD to an AI product, or links the AI product's
            existing CIMD with this URL and leaves it on or off. Dismiss tests
            or unwanted clients. Choose customer-specific for a client built for
            one customer.
          </p>
        )}
        {notice?.id === data.id && (
          <p role="status" className="text-sm">
            {notice.text}
          </p>
        )}
      </div>
      <Overview candidate={data} />
      <Sightings detail={detail} />
      {!pending && <SavedDecision detail={detail} />}
    </div>
  );
}
