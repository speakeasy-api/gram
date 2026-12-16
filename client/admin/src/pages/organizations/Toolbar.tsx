import { useNavigate, useSearch } from "@tanstack/react-router";
import type { Column, RowData } from "@tanstack/react-table";
import { FilterIcon, SearchIcon, XIcon } from "lucide-react";
import { useRef, useState, type JSX, type ReactNode } from "react";

import type {
  DataTableFeatures,
  DataTableInstance,
} from "@/components/data-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import {
  FILTER_GROUPS,
  internalSelection,
  statusSelection,
  optionsFor,
  WHITELIST_LABELS,
  type FilterControlKey,
  type FilterGroup,
  type FilterSelection,
} from "@/lib/organizationFilters";
import { CREATED_PRESETS, createdPresetMetadata } from "@/lib/createdRange";
import { cn } from "@/lib/utils";
import type { OrganizationsSearch } from "@/lib/organizationSearch";

import { useApplyFilters } from "./applyFilters";
import { BulkDisable } from "./BulkDisable";
import { CreateOrganization } from "./CreateOrganization";
import { FilterSheet } from "./FilterSheet";
import type { WriteReporter } from "./OrganizationActions";

const ROUTE_ID = "/organizations/";
const SEARCH_DEBOUNCE_MS = 300;

type ToolbarProps = {
  /**
   * Changes whenever a control cleared the search term. A draft still inside
   * the debounce reached no URL, so the box has nothing else to notice by.
   */
  searchCleared: number;
  // Passed straight through to the create control. This row sits outside the
  // provider the row menu reads, and the live region it speaks through belongs
  // to the page.
  reporter: WriteReporter;
};

export function Toolbar({
  searchCleared,
  reporter,
}: ToolbarProps): JSX.Element {
  const search = useSearch({ from: ROUTE_ID });
  const navigate = useNavigate({ from: ROUTE_ID });

  // The input holds a draft. The URL holds the committed term, and the draft
  // reaches it debounced.
  const committed = search.q ?? "";
  const [draft, setDraft] = useState(committed);
  const draftRef = useRef(draft);
  const committedRef = useRef(committed);
  const searchTimer = useRef<ReturnType<typeof setTimeout>>(undefined);
  committedRef.current = committed;
  useOnUnmount(() => clearTimeout(searchTimer.current));
  const [lastCommitted, setLastCommitted] = useState(committed);

  // The back button, and a link an operator pasted, both move `q` under the
  // input. Following it while rendering repaints the input in the same commit,
  // where an effect would leave the stale term on screen for a frame and then
  // debounce it straight back into the URL.
  if (committed !== lastCommitted) {
    setLastCommitted(committed);
    // The draft reaches the URL trimmed, so the debounce's own commit lands
    // back here as a change. Repainting on that one would eat a space the
    // operator just typed. `lastCommitted` still moves either way, or this
    // block runs on every render.
    if (draft.trim() !== committed) {
      draftRef.current = committed;
      setDraft(committed);
    }
  }

  const [lastCleared, setLastCleared] = useState(searchCleared);
  if (searchCleared !== lastCleared) {
    setLastCleared(searchCleared);
    // Invalidate any event-owned debounce that has not reached the URL yet.
    clearTimeout(searchTimer.current);
    if (draft !== "") {
      draftRef.current = "";
      setDraft("");
    }
  }

  const changeSearch = (value: string): void => {
    draftRef.current = value;
    setDraft(value);

    clearTimeout(searchTimer.current);
    const next = value.trim();
    if (next === committedRef.current) return;

    searchTimer.current = setTimeout(() => {
      // Later input, a clear action, or Router navigation supersedes this event.
      if (draftRef.current !== value || committedRef.current === next) return;
      void navigate({
        search: (prev: OrganizationsSearch) => ({
          ...prev,
          q: next || undefined,
        }),
        // Keystroke rate. One history entry per burst of typing, not one per
        // keystroke.
        replace: true,
      });
    }, SEARCH_DEBOUNCE_MS);
  };

  const [openGroup, setOpenGroup] = useState<FilterControlKey | null>(null);
  const filterTrigger = useRef<HTMLButtonElement>(null);

  const filters: FilterSelection = {
    type: search.type ?? [],
    trial: search.trial ?? [],
    disabled: statusSelection(search),
    internal: internalSelection(search),
    createdFrom: search.createdFrom,
    createdTo: search.createdTo,
    createdPreset: search.createdPreset,
    minMembers: search.minMembers,
    maxMembers: search.maxMembers,
    whitelisted: search.whitelisted,
  };

  const relativePreset = createdPresetMetadata(filters);
  const applyFilters = useApplyFilters();

  const clearFilter = (next: FilterSelection): void => {
    applyFilters(next);
    // The chip disappears; return the keyboard to the stable panel trigger.
    filterTrigger.current?.focus();
  };

  return (
    <div className="mb-2 flex flex-wrap items-center gap-2">
      <div className="relative w-full shrink-0 sm:w-80">
        <SearchIcon className="text-muted-foreground pointer-events-none absolute top-1/2 left-2 size-4 -translate-y-1/2" />
        <Input
          aria-label="Search organizations"
          placeholder="Search by name, slug or id..."
          value={draft}
          onChange={(event) => changeSearch(event.target.value)}
          className="w-full py-1.5 pr-2 pl-8"
        />
      </div>

      <Button
        ref={filterTrigger}
        variant="outline"
        size="default"
        aria-haspopup="dialog"
        aria-expanded={openGroup !== null}
        onClick={() => setOpenGroup("type")}
      >
        <FilterIcon aria-hidden="true" />
        Filters
      </Button>
      {FILTER_GROUPS.flatMap((group) =>
        filters[group.key].map((value) => {
          const label =
            optionsFor(group, filters[group.key]).find(
              (option) => option.value === value,
            )?.label ?? value;
          return (
            <AppliedFilterChip
              key={`${group.key}:${value}`}
              clearLabel={`Clear ${group.label} ${label}`}
              onClear={() =>
                clearFilter({
                  ...filters,
                  [group.key]: filters[group.key].filter(
                    (selected) => selected !== value,
                  ),
                })
              }
            >
              {chipText(group, value, label)}
            </AppliedFilterChip>
          );
        }),
      )}
      {filters.whitelisted && (
        <AppliedFilterChip
          clearLabel="Clear Whitelist"
          onClear={() => clearFilter({ ...filters, whitelisted: undefined })}
        >
          Whitelist: {WHITELIST_LABELS[filters.whitelisted]}
        </AppliedFilterChip>
      )}
      {(["minMembers", "maxMembers"] as const).map(
        (key) =>
          filters[key] !== undefined && (
            <AppliedFilterChip
              key={key}
              clearLabel={`Clear ${key === "minMembers" ? "minimum" : "maximum"} members`}
              onClear={() => clearFilter({ ...filters, [key]: undefined })}
            >
              Members: {key === "minMembers" ? "≥" : "≤"} {filters[key]}
            </AppliedFilterChip>
          ),
      )}
      {relativePreset ? (
        <AppliedFilterChip
          clearLabel="Clear created date"
          onClear={() =>
            clearFilter({
              ...filters,
              createdFrom: undefined,
              createdTo: undefined,
              createdPreset: undefined,
            })
          }
        >
          Created:{" "}
          {
            CREATED_PRESETS.find((preset) => preset.value === relativePreset)
              ?.label
          }
        </AppliedFilterChip>
      ) : (
        (["createdFrom", "createdTo"] as const).map(
          (key) =>
            filters[key] && (
              <AppliedFilterChip
                key={key}
                clearLabel={`Clear created ${key === "createdFrom" ? "from" : "to"}`}
                onClear={() =>
                  clearFilter({
                    ...filters,
                    [key]: undefined,
                    createdPreset: undefined,
                  })
                }
              >
                Created: {key === "createdFrom" ? "From ≥" : "To ≤"}{" "}
                {filters[key]} UTC
              </AppliedFilterChip>
            ),
        )
      )}

      <FilterSheet
        value={filters}
        openGroup={openGroup}
        onOpenChange={(open) => {
          if (!open) setOpenGroup(null);
        }}
        onApply={applyFilters}
        onReturnFocus={() => filterTrigger.current?.focus()}
      />

      {/* Last in the row and the only filled control in it, so it reads as the
          page's primary action rather than another way to narrow the list. */}
      <span className="min-w-0 flex-1" />
      <BulkDisable reporter={reporter} />
      <CreateOrganization reporter={reporter} />
    </div>
  );
}

// The sheet's options are phrased as choices ("Exclude internal"); a chip
// states what is already in force, so two groups word it differently.
function chipText(group: FilterGroup, value: string, label: string): string {
  if (group.key === "disabled") return `Status: ${label}`;
  if (group.key === "internal") {
    return value === "internal" ? "Internal: only" : "Internal: excluded";
  }
  return `${group.label}: ${label}`;
}

function AppliedFilterChip({
  children,
  clearLabel,
  onClear,
}: {
  children: ReactNode;
  clearLabel: string;
  onClear: () => void;
}): JSX.Element {
  return (
    <Badge variant="secondary" className="gap-1 pr-0">
      <span>{children}</span>
      <Button
        variant="ghost"
        size="icon-xs"
        aria-label={clearLabel}
        onClick={onClear}
      >
        <XIcon aria-hidden="true" />
      </Button>
    </Badge>
  );
}

/**
 * The strip above the header row. It is mounted whether or not rows are
 * selected, so the slice that adds bulk actions swaps its contents in place
 * and no row moves under the pointer.
 */
export function TableActionBar<T extends RowData>({
  table,
  onColumnToggled,
  bulkActions,
}: {
  table: DataTableInstance<T>;
  // Told after a toggle lands, so a page that overrides what this menu writes
  // can answer a request the menu cannot satisfy on its own.
  onColumnToggled?: (columnId: string, label: string) => void;
  // Shown in place of "Nothing selected", so the strip keeps its height and no
  // row moves under the pointer. A table with no select column never has a
  // selection, so it never shows these.
  bulkActions?: ReactNode;
}): JSX.Element {
  // The row model, not the selection state: the state is a map of row ids and
  // it can name a row this page no longer holds, which would count a record
  // that is not on screen and not in what the bulk action sends.
  const selectedCount = table.getSelectedRowModel().rows.length;

  // Read off the table rather than walked a second time here, so the menu
  // cannot disagree with the table about how many columns are left.
  //
  // Only the hideable ones count. A column that opts out of hiding is visible
  // whatever the operator does, so counting it holds this total off the floor
  // and the guard below never fires: the operator can then hide every column
  // that carries data and be left with a table of controls and no records.
  const visibleCount = table
    .getVisibleLeafColumns()
    .filter((column) => column.getCanHide()).length;

  return (
    <div className="flex items-center gap-3 border-b px-3 py-2">
      {selectedCount === 0 ? (
        <span className="text-muted-foreground text-xs">Nothing selected</span>
      ) : (
        <>
          {/* The bar is generic over the record, so the count is bare here and
              the confirmation names what is being counted. */}
          <span className="text-xs">{selectedCount} selected</span>
          {bulkActions}
          <Button
            variant="ghost"
            size="xs"
            onClick={() => table.resetRowSelection()}
          >
            Clear selection
          </Button>
        </>
      )}
      <span className="flex-1" />
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="xs">
            Columns
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {table.getAllLeafColumns().map((column) => {
            const checked = column.getIsVisible();
            // Hiding the last one leaves a header with no cells above rows with
            // no cells. This menu still lists every column, so the operator can
            // climb back out, but the table is unreadable until they do.
            const locked =
              !column.getCanHide() || (checked && visibleCount === 1);
            return (
              <DropdownMenuCheckboxItem
                key={column.id}
                checked={checked}
                // Radix drops a `disabled` item out of the menu's roving focus,
                // so a keyboard or a screen reader never reaches it. Marking it
                // instead keeps it reachable, and moves the dimming here.
                aria-disabled={locked}
                className={cn(locked && "opacity-50")}
                // Radix fires onCheckedChange even when onSelect prevents the
                // default, so the guard has to sit on both.
                onSelect={(event) => {
                  if (locked) event.preventDefault();
                }}
                onCheckedChange={() => {
                  if (locked) return;
                  column.toggleVisibility();
                  onColumnToggled?.(column.id, columnLabel(column));
                }}
              >
                {columnLabel(column)}
              </DropdownMenuCheckboxItem>
            );
          })}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}

// A header is a renderable in general, and only a string carries a label a
// screen reader can announce here. A column drawing a control instead names
// itself through its meta, and the id is the readable fallback.
function columnLabel<T extends RowData>(
  column: Column<DataTableFeatures, T>,
): string {
  const { header, meta } = column.columnDef;
  if (meta?.label) return meta.label;
  return typeof header === "string" ? header : column.id;
}
