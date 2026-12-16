// oxlint-disable react/only-export-components -- compound component (Object.assign) pattern
import {
  columnVisibilityFeature,
  createColumnHelper,
  FlexRender,
  metaHelper,
  rowSelectionFeature,
  tableFeatures,
  type DisplayColumnDef,
  type ReactTable,
  type Row,
  type RowData,
} from "@tanstack/react-table";
// oxlint-disable-next-line no-restricted-imports -- vendored shadcn uses React types through the namespace
import * as React from "react";

import { cn } from "@/lib/utils";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

/**
 * Presentational wrapper around the table primitives, driven by a TanStack
 * table instance.
 *
 * Compose it: `DataTable.Header`, `DataTable.Body`, `DataTable.Row`. A page
 * keeps its own per-row classes and handlers that way. Put the whole table in
 * `DataTable.Frame`, which is what lets it scroll sideways on a phone.
 *
 * The `ui/table` primitives are stock shadcn, so the padding scale lives here
 * rather than in the primitive.
 */

/**
 * Per-column classes, because the header and the body cell are rendered here
 * rather than by the page, and the name a column lists itself under when its
 * header is not a string.
 */
export type DataTableColumnMeta = {
  headClassName?: string;
  cellClassName?: string;
  label?: string;
};

/**
 * The feature registry every admin table shares.
 *
 * Column visibility gates `row.getVisibleCells`, `column.getIsVisible` and
 * `column.getCanHide`, which this wrapper and its header both call. A table
 * with no Columns control still registers it for that reason.
 *
 * Row selection is registered here and drawn nowhere: it adds no column and no
 * state until a table asks for one by putting `selectColumn` in its columns.
 */
export const dataTableFeatures = tableFeatures({
  columnVisibilityFeature,
  rowSelectionFeature,
  columnMeta: metaHelper<DataTableColumnMeta>(),
});

export type DataTableFeatures = typeof dataTableFeatures;

export type DataTableInstance<T extends RowData> = ReactTable<
  DataTableFeatures,
  T
>;

const SELECT_COLUMN_ID = "select";

// Mirrors the pin a page puts on a trailing actions column. `w-px` shrinks the
// column to the checkbox, so the pin does not read as a gutter, and the header
// row is already `z-10`, so this stays under it.
const PINNED_LEFT = "sticky left-0 z-1 w-px";

/**
 * The opt-in select column: a checkbox per row and one in the header that ticks
 * and unticks the rows the table is currently holding.
 *
 * Opt in by putting it first in a page's columns. A page that leaves it out
 * gets no checkbox anywhere, which is why this is a column rather than
 * something the wrapper draws on its own.
 *
 * Both labels are the caller's, because a checkbox has no text of its own and
 * "Select row" repeated down a table tells a screen reader nothing about which
 * record it is on.
 */
export function selectColumn<T extends RowData>({
  allLabel,
  rowLabel,
}: {
  allLabel: string;
  rowLabel: (row: T) => string;
}): DisplayColumnDef<DataTableFeatures, T, unknown> {
  const column = createColumnHelper<DataTableFeatures, T>();
  return column.display({
    id: SELECT_COLUMN_ID,
    meta: {
      label: "Select",
      // Pinned, because an admin list is wider than the window: measured at
      // 1440 down to 768, the checkbox scrolls off the left edge while a pinned
      // actions column keeps its place. A table whose purpose is picking rows
      // cannot let the control that picks them leave the screen.
      headClassName: cn(PINNED_LEFT, "bg-muted"),
      // Inherited, so the pinned cell repaints with the row rather than reading
      // as a flat stripe over a highlighted row's own colour.
      cellClassName: cn(PINNED_LEFT, "bg-inherit"),
    },
    // Hiding it would strand a selection the operator could no longer see or
    // undo, the same reason the row controls opt out.
    enableHiding: false,
    header: ({ table }) => (
      <Checkbox
        aria-label={allLabel}
        // Mixed rather than unchecked while only some rows are ticked. It is
        // the state ARIA has for this, and the next press clears rather than
        // extends, which an unchecked box would misstate.
        checked={
          table.getIsAllPageRowsSelected() ||
          (table.getIsSomePageRowsSelected() && "indeterminate")
        }
        onCheckedChange={(checked) => {
          table.toggleAllPageRowsSelected(checked === true);
        }}
      />
    ),
    cell: ({ row }) => (
      <Checkbox
        aria-label={rowLabel(row.original)}
        checked={row.getIsSelected()}
        onCheckedChange={(checked) => {
          row.toggleSelected(checked === true);
        }}
      />
    ),
  });
}

export type TableCellPadding = "condensed" | "normal" | "spacious";

// Applied to the table root so the scale reaches every th and td, including
// the ones a page composes by hand.
const cellPaddingClasses: Record<TableCellPadding, string> = {
  condensed: "[&_th]:h-8 [&_th]:px-2 [&_td]:px-2 [&_td]:py-1",
  normal: "",
  spacious: "[&_th]:h-12 [&_th]:px-4 [&_td]:px-4 [&_td]:py-3",
};

/**
 * The bordered box a page puts its table in, and the only thing on the page
 * that scrolls sideways. Without it a table wider than the window is either cut
 * off or drags the whole page with it.
 *
 * It scrolls only while the table does not fit. Scrolling one axis makes a box
 * scroll both, which captures the sticky header, so a table that fits is
 * clipped instead and its header stays pinned to the page. One that does not
 * fit gives that up, because clipping would put columns out of reach.
 *
 * A scrolling frame is a tab stop, because a table of plain text has nothing
 * inside to focus and the arrow keys would never reach its far columns. That is
 * also why it has to be named.
 *
 * `shrink-0` because a scroll box in a column flexbox has no minimum height,
 * and the page's other content would squash it to nothing.
 */
function DataTableFrame({
  className,
  tabIndex,
  ...props
}: React.ComponentProps<"div"> & {
  "aria-label": string;
}): React.JSX.Element {
  const [overflows, setOverflows] = React.useState(false);

  const watch = React.useCallback((box: HTMLDivElement | null) => {
    const table = box?.querySelector("table");
    if (!box || !table) return;
    const measure = (): void => {
      // A pixel of slack for widths the browser rounds apart.
      setOverflows(table.offsetWidth > box.clientWidth + 1);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    observer.observe(table);
    return () => observer.disconnect();
  }, []);

  return (
    <div
      ref={watch}
      role="group"
      tabIndex={overflows ? 0 : tabIndex}
      className={cn(
        "focus-visible:ring-ring max-w-full shrink-0 rounded-lg border focus-visible:ring-2 focus-visible:outline-none",
        overflows ? "overflow-x-auto" : "overflow-clip",
        className,
      )}
      {...props}
    />
  );
}

function DataTableRoot({
  cellPadding = "normal",
  className,
  children,
}: {
  cellPadding?: TableCellPadding;
  className?: string;
  children: React.ReactNode;
}) {
  return (
    // The stock table container sets `overflow-x: auto`, which also turns it
    // into a vertical scroll box. The sticky header would then pin to that box
    // instead of the scroll box the page provides. Turn the scroll box off, so
    // the page keeps both the scrolling and the pinned header.
    <div className="[&>[data-slot=table-container]]:overflow-visible">
      <Table className={cn(cellPaddingClasses[cellPadding], className)}>
        {children}
      </Table>
    </div>
  );
}

function DataTableHeader<T extends RowData>({
  table,
  className,
}: {
  table: DataTableInstance<T>;
  className?: string;
}) {
  return (
    <TableHeader className={cn("bg-muted sticky top-0 z-10", className)}>
      {table.getHeaderGroups().map((group) => (
        <TableRow key={group.id}>
          {group.headers.map((header) => (
            // A placeholder header and a colSpan above 1 both appear only when
            // columns are grouped. Handling one and not the other would leave a
            // group heading sitting over a single column.
            <TableHead
              key={header.id}
              colSpan={header.colSpan}
              className={header.column.columnDef.meta?.headClassName}
            >
              {header.isPlaceholder ? null : <FlexRender header={header} />}
            </TableHead>
          ))}
        </TableRow>
      ))}
    </TableHeader>
  );
}

function DataTableRow<T extends RowData>({
  row,
  onClick,
  onAltClick,
  className,
  ref,
}: {
  row: Row<DataTableFeatures, T>;
  onClick?: (row: T, event: React.MouseEvent<HTMLTableRowElement>) => void;
  onAltClick?: (row: T, event: React.MouseEvent<HTMLTableRowElement>) => void;
  className?: string;
  ref?: React.Ref<HTMLTableRowElement>;
}) {
  // The row itself stays a plain row: it takes no focus and it holds no
  // `button` role, because either one breaks the table structure the
  // assistive technology walks. A clickable row instead carries a real link
  // in one of its cells, and that link owns the keyboard path and the
  // accessible name. This handler only widens the mouse target.
  const handleClick =
    onClick || onAltClick
      ? (event: React.MouseEvent<HTMLTableRowElement>) => {
          // The link in the cell already navigates, and it also lets the
          // operator open the record in a new tab.
          const control = (event.target as HTMLElement).closest(
            "a,button,input,label",
          );

          const onRowOrLink = control === null || control.matches("a");

          // Alt turns a link's default into "save link", never a navigation,
          // so a row that claims the gesture cancels that download whatever
          // else is held down. Peeking is the stricter case: Alt on its own,
          // because Alt with a second modifier is a gesture nobody aimed here.
          if (onAltClick && event.altKey) {
            if (onRowOrLink) {
              event.preventDefault();
              if (!event.ctrlKey && !event.metaKey && !event.shiftKey) {
                onAltClick(row.original, event);
              }
            }
            return;
          }

          // Open-in-tab and open-in-window belong to the link in the name
          // cell. Answering them anywhere else in the row would navigate this
          // tab out from under the one the operator is opening.
          if (event.ctrlKey || event.metaKey || event.shiftKey) return;

          if (!onClick || control) return;
          onClick(row.original, event);
        }
      : undefined;

  return (
    <TableRow
      ref={ref}
      className={cn(onClick && "cursor-pointer", className)}
      onClick={handleClick}
    >
      {row.getVisibleCells().map((cell) => (
        <TableCell
          key={cell.id}
          className={cell.column.columnDef.meta?.cellClassName}
        >
          <FlexRender cell={cell} />
        </TableCell>
      ))}
    </TableRow>
  );
}

/**
 * A value whose length nobody controls: a name, an email, a slug, a hostname.
 *
 * Takes its natural width, so a narrow window makes the table scroll rather
 * than folding "amara@example.com" over five lines, and stops at a cap, so one
 * very long value wraps instead of pushing every other column out of reach.
 */
function DataTableText({
  className,
  ...props
}: React.ComponentProps<"div">): React.JSX.Element {
  return (
    <div
      className={cn(
        "w-max max-w-72 text-sm whitespace-normal wrap-break-word",
        className,
      )}
      {...props}
    />
  );
}

function DataTableNoResultsMessage({
  className,
  children,
  ...props
}: React.ComponentProps<"td">) {
  return (
    <TableRow className="hover:bg-transparent">
      {/* The row spans the table, and callers do not know the column count.
          1000 is the maximum colspan the HTML specification allows. */}
      <TableCell
        colSpan={1000}
        className={cn("h-24 text-center", className)}
        {...props}
      >
        {children}
      </TableCell>
    </TableRow>
  );
}

export const DataTable = Object.assign(DataTableRoot, {
  Frame: DataTableFrame,
  Header: DataTableHeader,
  Body: TableBody,
  Row: DataTableRow,
  Cell: TableCell,
  Text: DataTableText,
  NoResultsMessage: DataTableNoResultsMessage,
});
