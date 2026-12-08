import { useState, type JSX } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";

import { DataTable } from "@/components/data-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { cimdCandidatesListQuery } from "@/lib/adminQueries";
import { cimdCandidateLinkText } from "@/lib/cimdCandidateName";
import { badgeTone } from "@/lib/badgeTone";
import { errorMessage } from "@/lib/gramAdminApi";
import { fmtDateShort } from "@/lib/utils";

import { capQuery } from "./aiProductsSearch";
import {
  CANDIDATE_STATUSES,
  DELETED_ISSUERS_ONLY,
  statusLabel,
  type CandidateStatus,
} from "./candidateLabels";
import { candidatesSearch, type CandidatesSearch } from "./candidatesSearch";

const EMPTY_MESSAGES: Record<CandidateStatus, string> = {
  pending:
    "Nothing to review. A client shows up here when it presents a client_id (CIMD URL) at MCP sign-in that no catalog CIMD matches, and an issuer that doesn't require catalog clients admits it.",
  customer_specific: "No clients are marked customer-specific.",
  dismissed: "No clients are dismissed.",
  approved: "No clients are approved.",
};

const INTROS: Record<CandidateStatus, string> = {
  pending:
    "Each client presented a client_id (CIMD URL) at MCP sign-in that no catalog CIMD matches, and an issuer that doesn't require catalog clients admitted it. Clients seen by the most organizations come first.",
  customer_specific:
    "These clients belong to one customer and stay out of the shared catalog. The most recent decisions come first.",
  dismissed:
    "These clients were dismissed and won't be added to the catalog. The most recent decisions come first.",
  approved:
    "These clients were approved and added to the catalog. The most recent decisions come first.",
};

const RECORD_LINK =
  "font-medium underline decoration-muted-foreground/40 underline-offset-4 hover:decoration-foreground";

function Count({
  value,
  deletedOnly,
}: {
  value: number;
  deletedOnly: boolean;
}): JSX.Element {
  if (deletedOnly) {
    return (
      <span title={DELETED_ISSUERS_ONLY}>
        <span aria-hidden="true">–</span>
        <span className="sr-only">{DELETED_ISSUERS_ONLY}</span>
      </span>
    );
  }
  return <>{value}</>;
}

export function CandidateList(): JSX.Element {
  const location = useLocation();
  const search = candidatesSearch(location.search);
  const status: CandidateStatus = search.status ?? "pending";
  const navigate = useNavigate();
  // The box keeps its own text so a mid-string edit keeps the caret. Its own
  // edits replace the current history entry, so it keeps that text only when
  // the entry is still the one it edited; a new entry or a step back or
  // forward takes the address's term.
  const [draft, setDraft] = useState({
    text: search.q ?? "",
    key: location.state.__TSR_key,
    index: location.state.__TSR_index,
  });
  if (draft.key !== location.state.__TSR_key) {
    const ownEdit =
      "candidatesFilter" in location.state &&
      location.state.__TSR_index === draft.index;
    setDraft({
      text: ownEdit ? draft.text : (search.q ?? ""),
      key: location.state.__TSR_key,
      index: location.state.__TSR_index,
    });
  }
  const filter = (next: CandidatesSearch): void => {
    void navigate({
      to: ".",
      search: (previous) => ({ ...previous, ...next }),
      state: (previous) => ({ ...previous, candidatesFilter: true }),
      replace: true,
    });
  };

  const list = useQuery({
    ...cimdCandidatesListQuery({ status, q: search.q }),
    placeholderData: keepPreviousData,
  });
  const candidates = list.data?.candidates;
  // Rows from the previous filters stay on screen until the new ones land, so
  // they are dimmed and cannot be opened.
  const stale = list.isPlaceholderData;
  const decided = status !== "pending";
  const setStatus = (value: CandidateStatus): void =>
    filter({ status: value === "pending" ? undefined : value });
  const clearSearch = (): void => {
    setDraft({ ...draft, text: "" });
    filter({ q: undefined });
  };

  return (
    <div className="flex flex-col gap-6">
      <p className="text-muted-foreground text-sm">{INTROS[status]}</p>
      <div className="flex flex-wrap items-end gap-4">
        <label className="flex w-full flex-col gap-1 text-sm sm:hidden">
          <span className="text-muted-foreground">Review state</span>
          <Select
            value={status}
            onValueChange={(value) => setStatus(value as CandidateStatus)}
          >
            <SelectTrigger
              size="sm"
              aria-label="Review state"
              className="w-full"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent position="popper" align="start">
              {CANDIDATE_STATUSES.map((value) => (
                <SelectItem key={value} value={value}>
                  {statusLabel(value)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </label>
        <div
          role="group"
          aria-label="Review state"
          className="hidden gap-1 rounded-md border p-1 sm:inline-flex"
        >
          {CANDIDATE_STATUSES.map((value) => (
            <Button
              key={value}
              variant={value === status ? "secondary" : "ghost"}
              size="xs"
              aria-pressed={value === status}
              onClick={() => setStatus(value)}
            >
              {statusLabel(value)}
            </Button>
          ))}
        </div>
        <Input
          aria-label="Search clients"
          placeholder="Search by URL or client name"
          className="w-full sm:w-80"
          value={draft.text}
          onChange={(event) => {
            const text = capQuery(event.target.value);
            setDraft({ ...draft, text });
            filter({ q: text || undefined });
          }}
        />
      </div>
      {list.error && candidates && (
        <div role="alert" className="flex flex-wrap items-center gap-2 text-sm">
          <span className="text-destructive">
            Couldn't refresh the client review queue.
          </span>
          <Button
            variant="outline"
            size="xs"
            disabled={list.isFetching}
            onClick={() => void list.refetch()}
          >
            Try again
          </Button>
        </div>
      )}
      {stale && (
        <p role="status" className="text-muted-foreground text-sm">
          Updating results…
        </p>
      )}
      <div
        className={`overflow-x-auto rounded-lg border transition-opacity ${stale ? "opacity-60" : ""}`}
        aria-busy={stale}
        inert={stale}
      >
        <DataTable cellPadding="condensed">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead scope="col">Client</TableHead>
              <TableHead scope="col" className="text-right sm:w-32">
                Organizations
              </TableHead>
              <TableHead
                scope="col"
                className="hidden w-32 text-right sm:table-cell"
              >
                Issuers
              </TableHead>
              <TableHead scope="col" className="hidden w-32 sm:table-cell">
                First seen
              </TableHead>
              <TableHead
                scope="col"
                className={decided ? "hidden w-32 sm:table-cell" : "sm:w-32"}
              >
                Last seen
              </TableHead>
              {decided && (
                <TableHead scope="col" className="sm:w-32">
                  Decided
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <DataTable.Body>
            {list.isPending ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                Loading clients…
              </DataTable.NoResultsMessage>
            ) : !candidates ? (
              <DataTable.NoResultsMessage>
                <div role="alert" className="flex flex-col items-center gap-2">
                  <span className="text-destructive">
                    Couldn't load the client review queue.{" "}
                    {errorMessage(list.error)}
                  </span>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={list.isFetching}
                    onClick={() => void list.refetch()}
                  >
                    Try again
                  </Button>
                </div>
              </DataTable.NoResultsMessage>
            ) : candidates.length === 0 && stale ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                Updating results…
              </DataTable.NoResultsMessage>
            ) : candidates.length === 0 ? (
              <DataTable.NoResultsMessage className="text-muted-foreground whitespace-normal">
                {search.q ? (
                  <div className="flex flex-col items-center gap-1">
                    <span className="break-all whitespace-normal">
                      No clients match "{search.q}".
                    </span>
                    <Button variant="link" size="sm" onClick={clearSearch}>
                      Clear search
                    </Button>
                  </div>
                ) : (
                  EMPTY_MESSAGES[status]
                )}
              </DataTable.NoResultsMessage>
            ) : (
              candidates.map((candidate) => {
                const deletedOnly = candidate.issuerCount === 0;
                return (
                  <TableRow key={candidate.id}>
                    <TableCell>
                      <div className="w-32 sm:w-auto sm:max-w-xl">
                        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                          <Link
                            to="/ai-clients/review/$candidateId"
                            params={{ candidateId: candidate.id }}
                            search={(previous) => previous}
                            className={`block max-w-full min-w-0 truncate ${RECORD_LINK}`}
                          >
                            {cimdCandidateLinkText(candidate)}
                          </Link>
                          {candidate.platformWide && (
                            <Badge
                              variant="outline"
                              className={`shrink-0 ${badgeTone.neutral}`}
                            >
                              Platform-wide
                            </Badge>
                          )}
                        </div>
                        {cimdCandidateLinkText(candidate) !== candidate.url && (
                          <div className="text-muted-foreground truncate font-mono text-xs">
                            {candidate.url}
                          </div>
                        )}
                      </div>
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      <Count
                        value={candidate.organizationCount}
                        deletedOnly={deletedOnly}
                      />
                    </TableCell>
                    <TableCell className="hidden text-right tabular-nums sm:table-cell">
                      <Count
                        value={candidate.issuerCount}
                        deletedOnly={deletedOnly}
                      />
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden sm:table-cell">
                      {fmtDateShort(candidate.firstSeenAt.toISOString())}
                    </TableCell>
                    <TableCell
                      className={`text-muted-foreground ${decided ? "hidden sm:table-cell" : ""}`}
                    >
                      {fmtDateShort(candidate.lastSeenAt.toISOString())}
                    </TableCell>
                    {decided && (
                      <TableCell className="text-muted-foreground">
                        {fmtDateShort(candidate.reviewedAt?.toISOString())}
                      </TableCell>
                    )}
                  </TableRow>
                );
              })
            )}
          </DataTable.Body>
        </DataTable>
      </div>
      {list.data?.truncated && (
        <p className="text-muted-foreground text-sm">
          Only the first {candidates?.length} clients are shown. Search to find
          the rest.
        </p>
      )}
    </div>
  );
}
