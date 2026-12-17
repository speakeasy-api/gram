import { defineFilters, useFilterState } from "@/components/filters";
import type { FilterValue } from "@/components/filters/filter-schema";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { Page } from "@/components/page-layout";
import { ErrorAlert } from "@/components/ui/Alert";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { type Column, type SortDescriptor, Table } from "@/components/ui/Table";
import { sortTableData } from "@/components/ui/Table/sorting";
import { Text } from "@/components/ui/Text";
import { dateTimeFormatters, HumanizeDateTime } from "@/lib/dates";
import { useRoutes } from "@/routes";
import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import type { SkillEditSuggestion } from "@gram/client/models/components/skilleditsuggestion.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { useMembers } from "@gram/client/react-query/members.js";
import { useDeferredValue, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { changedScriptPaths } from "./change-request-scripts";
import { ChangeStatusBadge, StaleBadge } from "./change-status-badges";
import { countChangedFiles } from "./skill-files";
import SkillChangeDetail from "./SkillChangeDetail";
import { useSkillDetailContext } from "./SkillDetailContext";
import {
  type ChangeRequestStatus,
  isChangeRequestStatus,
  SUGGESTION_CHANGE_ID,
  useSkillChangeRequestList,
} from "./use-skill-change-requests";
import { useSkillSuggestionReview } from "./use-skill-suggestion";

/**
 * The changes proposed to a skill: change requests, and the suggested edit.
 * Each row opens the change on its own page, where it is reviewed. Published
 * versions are not listed here; the version picker on the Content tab shows
 * those.
 */
export default function SkillChanges(): JSX.Element {
  // The detail route is nested under this one and both render this
  // component, so the id in the URL decides which page shows.
  const { changeRequestId: changeId } = useParams<{
    changeRequestId?: string;
  }>();
  return changeId ? <SkillChangeDetail /> : <SkillChangeList />;
}

const CHANGE_FILTERS = defineFilters([
  // The API lists one status at a time, so there is always exactly one.
  {
    id: "status",
    label: "Status",
    kind: "select",
    pinned: true,
    required: true,
  },
  {
    id: "proposedBy",
    label: "Proposed by",
    kind: "multiselect",
    pinned: true,
    allLabel: "Anyone",
  },
]);

const STATUS_OPTIONS: { value: ChangeRequestStatus; label: string }[] = [
  { value: "open", label: "Open" },
  { value: "merged", label: "Merged" },
  { value: "closed", label: "Closed" },
];

// The order the API returns, said out loud so the header shows it.
const DEFAULT_SORT: SortDescriptor = { id: "updated", direction: "desc" };

const SUGGESTION_PROPOSER = "Agent feedback";

/** One line of the table: a change request, or the suggested edit. */
type ChangeRow = {
  /** The change request id, or the id that names the suggested edit. */
  id: string;
  title: string;
  /** Why the change is proposed. */
  detail: string;
  status: string;
  stale: boolean;
  /** Absent for the suggested edit, which no person proposed. */
  proposerId: string | undefined;
  proposer: string;
  updatedAt: Date;
  /**
   * How many files an open change request changes in the current version.
   * Unknown for the rest: a merged one keeps no files of its own, and a
   * closed one was proposed against a version that may be long gone.
   */
  filesChanged: number | undefined;
  /** An open change request that adds or changes a script agents can run. */
  changesScripts: boolean;
};

function changeRequestRow(
  changeRequest: SkillChangeRequest,
  current: SkillVersion | undefined,
  nameOf: (userId: string) => string,
): ChangeRow {
  const reviewable = changeRequest.status === "open" && current !== undefined;
  return {
    id: changeRequest.id,
    title: changeRequest.title,
    detail: changeRequest.description ?? "",
    status: changeRequest.status,
    stale: changeRequest.outOfDate,
    proposerId: changeRequest.createdByUserId,
    proposer: nameOf(changeRequest.createdByUserId),
    updatedAt: changeRequest.updatedAt,
    filesChanged: reviewable
      ? countChangedFiles(current, changeRequest)
      : undefined,
    changesScripts:
      reviewable && changedScriptPaths(changeRequest, current).length > 0,
  };
}

function suggestionRow(suggestion: SkillEditSuggestion): ChangeRow {
  return {
    id: SUGGESTION_CHANGE_ID,
    title: "Suggested edit",
    detail: suggestion.rationale,
    status: suggestion.status,
    stale: false,
    proposerId: undefined,
    proposer: SUGGESTION_PROPOSER,
    updatedAt: suggestion.updatedAt,
    filesChanged: undefined,
    changesScripts: false,
  };
}

function matchesSearch(row: ChangeRow, search: string): boolean {
  if (!search) return true;
  return [row.title, row.detail, row.proposer].some((text) =>
    text.toLocaleLowerCase().includes(search),
  );
}

function SkillChangeList(): JSX.Element {
  const { skillQueryData } = useSkillDetailContext();
  const { skill, latestVersion } = skillQueryData;
  const routes = useRoutes();
  const navigate = useNavigate();
  const filters = useFilterState(CHANGE_FILTERS);
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState<SortDescriptor | null>(DEFAULT_SORT);
  const deferredSearch = useDeferredValue(search).trim().toLocaleLowerCase();

  const status: ChangeRequestStatus = isChangeRequestStatus(
    filters.values.status,
  )
    ? filters.values.status
    : "open";
  const proposedBy = filters.values.proposedBy;
  const list = useSkillChangeRequestList(skill.id, status);
  const suggestionReview = useSkillSuggestionReview(skill.id);
  const membersQuery = useMembers(undefined, undefined, {
    throwOnError: false,
  });
  const members = membersQuery.data?.members;

  const href = (changeId: string): string =>
    routes.skills.detail.changes.change.href(skill.id, changeId);

  const rows = useMemo(() => {
    const names = new Map(
      (members ?? []).map((member) => [member.id, member.name || member.email]),
    );
    const nameOf = (userId: string): string =>
      names.get(userId) ?? "A team member";
    const all = list.changeRequests.map((changeRequest) =>
      changeRequestRow(changeRequest, latestVersion, nameOf),
    );
    // The suggested edit waits for a decision too, so it sits with the open
    // change requests.
    if (status === "open" && suggestionReview.suggestion) {
      all.push(suggestionRow(suggestionReview.suggestion));
    }
    return all;
  }, [
    list.changeRequests,
    latestVersion,
    members,
    status,
    suggestionReview.suggestion,
  ]);

  // Only people who proposed something in this status are offered.
  const proposerOptions = useMemo(() => {
    const byId = new Map<string, string>();
    for (const row of rows) {
      if (row.proposerId) byId.set(row.proposerId, row.proposer);
    }
    return [...byId]
      .map(([value, label]) => ({ value, label }))
      .sort((a, b) => a.label.localeCompare(b.label));
  }, [rows]);

  const filtered = rows.filter(
    (row) =>
      matchesSearch(row, deferredSearch) &&
      (proposedBy.length === 0 ||
        (row.proposerId !== undefined && proposedBy.includes(row.proposerId))),
  );
  const narrowed = deferredSearch.length > 0 || proposedBy.length > 0;

  const columns: Column<ChangeRow>[] = [
    {
      key: "title",
      header: "Change",
      width: "2.2fr",
      sortable: true,
      sortValue: (row) => row.title.toLocaleLowerCase(),
      render: (row) => (
        <div className="min-w-0">
          <Link
            to={href(row.id)}
            className="font-medium hover:underline"
            onClick={(event) => event.stopPropagation()}
          >
            {row.title}
          </Link>
          {row.detail && (
            <Text small muted className="block truncate">
              {row.detail}
            </Text>
          )}
        </div>
      ),
    },
    {
      key: "status",
      header: "Status",
      width: "1fr",
      render: (row) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <ChangeStatusBadge status={row.status} />
          {row.stale && <StaleBadge />}
        </div>
      ),
    },
    {
      key: "proposer",
      header: "Proposed by",
      width: "1fr",
      sortable: true,
      sortValue: (row) => row.proposer.toLocaleLowerCase(),
      render: (row) => (
        <Text small className="block truncate">
          {row.proposer}
        </Text>
      ),
    },
    {
      key: "files",
      header: "Files",
      width: "1fr",
      sortable: true,
      sortValue: (row) => row.filesChanged ?? -1,
      render: (row) =>
        row.filesChanged === undefined ? (
          <Text small muted>
            -
          </Text>
        ) : (
          <div className="flex flex-wrap items-center gap-1.5">
            <Text small className="tabular-nums">
              {row.filesChanged} changed
            </Text>
            {row.changesScripts && (
              <Badge
                variant="warning"
                tooltip="Adds or changes a script that agents can run. Read it before you merge."
              >
                Scripts
              </Badge>
            )}
          </div>
        ),
    },
    {
      key: "updated",
      header: "Updated",
      width: "1fr",
      sortable: true,
      sortValue: (row) => row.updatedAt,
      render: (row) => (
        <Text
          small
          muted
          className="whitespace-nowrap"
          title={dateTimeFormatters.full.format(row.updatedAt)}
        >
          <HumanizeDateTime date={row.updatedAt} />
        </Text>
      ),
    },
    {
      key: "actions",
      header: "",
      width: "48px",
      render: () => (
        <Icon
          name="arrow-right"
          className="text-muted-foreground h-4 w-4"
          aria-hidden
        />
      ),
    },
  ];

  const visible = sortTableData(filtered, columns, sort) as ChangeRow[];
  // The first-run hint belongs to an untouched list of open changes; any
  // other empty list is the answer to a question the reader asked.
  const nothingProposed =
    list.loaded && status === "open" && rows.length === 0 && !narrowed;

  let body: JSX.Element;
  if (list.error) {
    body = (
      <ErrorAlert title="Unable to load change requests" error={list.error} />
    );
  } else if (!list.loaded) {
    body = <SkeletonTable />;
  } else if (nothingProposed) {
    body = (
      <InlineEmptyState
        icon="git-pull-request"
        heading="No open change requests"
        description="Proposed changes and suggested edits show up here. To propose a change, use the pencil on the Content tab."
      />
    );
  } else {
    body = (
      <div className="overflow-x-auto">
        <Table
          columns={columns}
          data={visible}
          rowKey={(row) => row.id}
          sort={sort}
          onSortChange={setSort}
          onRowClick={(row) => void navigate(href(row.id))}
          className="min-w-[860px]"
          noResultsMessage={
            narrowed
              ? "No change requests match these filters."
              : `No ${status} change requests.`
          }
        />
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <Page.Toolbar>
        <Page.Toolbar.Search
          value={search}
          onChange={setSearch}
          placeholder="Search change requests"
          debounceMs={150}
        />
        <Page.Toolbar.Filters
          schema={CHANGE_FILTERS}
          // A link with no status means the open ones, so the chip says so.
          values={{ ...filters.values, status }}
          optionsById={{ status: STATUS_OPTIONS, proposedBy: proposerOptions }}
          onChange={
            filters.setValue as (id: string, value: FilterValue) => void
          }
          onClear={filters.clearValue as (id: string) => void}
          onClearAll={filters.clearAll}
          // Open is where the list starts, so there is nothing to reset
          // until the reader moves off it or narrows by person.
          showClearAll={status !== "open" || proposedBy.length > 0}
        />
        <Page.Toolbar.Refresh
          onRefresh={() => {
            list.refetch();
            void membersQuery.refetch();
          }}
          isRefreshing={list.isFetching}
        />
      </Page.Toolbar>
      {list.loaded && !list.complete && !list.incomplete && (
        <Text small muted role="status" aria-live="polite">
          Loading all {status} change requests...
        </Text>
      )}
      {list.incomplete && (
        <div className="flex flex-wrap items-center gap-3">
          <Text small muted role="status">
            Some {status} change requests could not be loaded, so this list is
            cut short.
          </Text>
          <Button size="sm" variant="secondary" onClick={list.loadMore}>
            Retry
          </Button>
        </div>
      )}
      {body}
    </div>
  );
}
