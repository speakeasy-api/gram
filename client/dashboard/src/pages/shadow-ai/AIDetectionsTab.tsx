import { InlineEmptyState } from "@/components/inline-empty-state";
import { formatShortDate } from "@/components/access/shadow-mcp-utils";
import { SignalBadges } from "@/components/shadow-ai/SignalBadges";
import { Badge } from "@/components/ui/Badge";
import { Toolbar } from "@/components/ui/Toolbar";
import { sortTableData } from "@/components/ui/Table/sorting";
import { ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Input } from "@/components/ui/Input";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { type Column, type SortDescriptor, Table } from "@/components/ui/Table";
import { Text } from "@/components/ui/Text";
import { pluralize } from "@/lib/format";
import { categoryLabel } from "@/pages/device-agent/ai-scan-target-draft";
import type { AIDetection } from "@gram/client/models/components/aidetection.js";
import { useAiDetections } from "@gram/client/react-query/aiDetections.js";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useRoutes } from "@/routes";
import { detectionHref } from "./detection-link";

const DEFAULT_SORT: SortDescriptor = { id: "users", direction: "desc" };
const SORT_OPTIONS = [
  { value: "users", label: "Users" },
  { value: "devices", label: "Devices" },
  { value: "tool", label: "Tool name" },
  { value: "category", label: "Category" },
  { value: "signals", label: "Signals" },
  { value: "firstSeen", label: "First seen" },
  { value: "lastSeen", label: "Last seen" },
];

export function AIDetectionsTab(): JSX.Element {
  const routes = useRoutes();
  const navigate = useNavigate();
  const query = useAiDetections(undefined, undefined, { throwOnError: false });
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState<SortDescriptor>(DEFAULT_SORT);
  const detections = query.data?.detections ?? [];
  const term = search.trim().toLowerCase();
  const filtered = detections.filter((row) =>
    `${row.displayName} ${row.targetId} ${categoryLabel(row.category)}`
      .toLowerCase()
      .includes(term),
  );
  const columns: Column<AIDetection>[] = [
    {
      key: "tool",
      header: "Tool",
      width: "2fr",
      sortable: true,
      sortValue: (row) => row.displayName,
      render: (row) => (
        <div className="flex min-w-0 items-center gap-2">
          <Link
            to={detectionHref(routes, row)}
            className="truncate cursor-pointer text-left text-sm font-medium hover:underline"
          >
            {row.displayName}
          </Link>
          <Badge variant="neutral" size="sm">
            <Badge.Text>{categoryLabel(row.category)}</Badge.Text>
          </Badge>
        </div>
      ),
    },
    {
      key: "users",
      header: "Users & devices",
      sortLabel: "Users",
      width: "1.4fr",
      sortable: true,
      sortValue: (row) => row.userCount,
      render: (row) => (
        <Text
          small
          className="flex flex-wrap items-center gap-x-1 tabular-nums"
        >
          <span>{pluralize(row.userCount, "user")}</span>
          <span aria-hidden="true" className="text-muted-foreground">
            ·
          </span>
          <span className="text-muted-foreground">
            {pluralize(row.deviceCount, "device")}
          </span>
        </Text>
      ),
    },
    {
      key: "signals",
      header: "Signals",
      width: "1fr",
      sortable: true,
      sortValue: (row) => [...row.signals].sort().join(", "),
      render: (row) => <SignalBadges signals={row.signals} />,
    },
    ...(["firstSeen", "lastSeen"] as const).map((key): Column<AIDetection> => ({
      key,
      header: key === "firstSeen" ? "First seen" : "Last seen",
      width: "1fr",
      sortable: true,
      sortValue: (row) => row[key],
      render: (row) => (
        <Text small className="whitespace-nowrap">
          {formatShortDate(row[key])}
        </Text>
      ),
    })),
  ];
  // Fields folded into another cell stay independently sortable from the menu.
  const sortColumns: Column<AIDetection>[] = [
    ...columns,
    {
      key: "devices",
      header: "Devices",
      sortable: true,
      sortValue: (row) => row.deviceCount,
    },
    {
      key: "category",
      header: "Category",
      sortable: true,
      sortValue: (row) => categoryLabel(row.category),
    },
  ];
  const sorted = sortTableData(filtered, sortColumns, sort);

  if (query.isPending) return <SkeletonTable />;
  if (query.isError) {
    return (
      <div className="space-y-4">
        <ErrorAlert title="Unable to load AI detections" error={query.error} />
        <Button onClick={() => void query.refetch()}>Retry</Button>
      </div>
    );
  }
  if (detections.length === 0) {
    return (
      <InlineEmptyState
        icon="radar"
        heading="No detected AI tools"
        description="No AI harnesses, assistants, or open models have been detected on enrolled devices."
        orientation="horizontal"
      />
    );
  }
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Input
          aria-label="Search AI detections"
          placeholder="Search detected tools…"
          value={search}
          onChange={setSearch}
          className="max-w-sm"
        />
        <Toolbar.SortBy
          value={sort.id}
          direction={sort.direction}
          options={SORT_OPTIONS}
          onChange={(id) =>
            setSort({
              id,
              direction: ["users", "devices", "firstSeen", "lastSeen"].includes(
                id,
              )
                ? "desc"
                : "asc",
            })
          }
          onDirectionChange={(direction) => setSort({ ...sort, direction })}
        />
      </div>
      {filtered.length === 0 ? (
        <InlineEmptyState
          icon="search"
          heading="No matching AI tools"
          description="Try a different tool name or category."
          orientation="horizontal"
        />
      ) : (
        <div className="overflow-x-auto">
          <Table
            columns={columns}
            data={sorted}
            sort={sort}
            onSortChange={(next) => setSort(next ?? DEFAULT_SORT)}
            rowKey={(row) => row.targetId}
            onRowClick={(row) => {
              void navigate(detectionHref(routes, row));
            }}
            className="min-w-[800px]"
          />
        </div>
      )}
    </div>
  );
}
