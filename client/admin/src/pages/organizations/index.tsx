import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import {
  FlexRender,
  useTable,
  type ColumnVisibilityState,
  type RowSelectionState,
} from "@tanstack/react-table";
import {
  useCallback,
  useMemo,
  useRef,
  useState,
  type JSX,
  type KeyboardEvent,
} from "react";

import { dataTableFeatures, DataTable as Table } from "@/components/data-table";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import { TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useAnnouncer } from "@/hooks/use-announcer";
import { useIsMobile } from "@/hooks/use-mobile";
import { organizationsListQuery } from "@/lib/adminQueries";
import {
  errorMessage,
  omitUnset,
  type AdminOrganization,
  type ListOrganizationsParams,
} from "@/lib/gramAdminApi";
import {
  internalParams,
  statusParams,
  whitelistParams,
} from "@/lib/organizationFilters";
import { cn } from "@/lib/utils";

import { BulkAccountType } from "./BulkAccountType";
import { ORG_COLUMNS } from "./columns";
import { WriteReportProvider } from "./OrganizationActions";
import { PeekPanel } from "./PeekPanel";
import { PEEK_TRIGGER_SELECTOR, PeekProvider } from "./PeekTrigger";
import { FiltersApplied, type ApplyOptions } from "./applyFilters";
import { useOpenOrganization } from "./useOpenOrganization";
import { StatStrip } from "./StatStrip";
import { TableActionBar, Toolbar } from "./Toolbar";

const ROUTE_ID = "/organizations/";
const PAGE_SIZE = 50;
const NO_ORGS: AdminOrganization[] = [];

const PEEK_HIDDEN_COLUMNS: ColumnVisibilityState = {
  member_count: false,
  workos_id: false,
  disabled_at: false,
  trial_state: false,
  created_at: false,
};

// Every column peek overrides while it is open, and the value it forces. The
// table's visibility and the Columns menu's guard both read this one map, so
// they cannot disagree about the set: a guard naming only the hidden half
// answers only half the writes the menu cannot satisfy, and the other half land
// and take effect later, when the peek closes.
const PEEK_COLUMN_OVERRIDES: ColumnVisibilityState = {
  ...PEEK_HIDDEN_COLUMNS,
  name: true,
};

const ARROW_STEP: Record<string, number | undefined> = {
  ArrowDown: 1,
  ArrowUp: -1,
};

function emptyStateMessage(isLoading: boolean, isError: boolean): string {
  if (isLoading) return "Loading...";
  if (isError) return "Unable to load organizations";
  return "No organizations found";
}

// Keep the page local; filter or direction changes restart the result set.
type Pager = { filters: string; page: number };

/**
 * Makes everything on the page except `node` inert, and returns the undo.
 * Stops below the body, where dialogs opened from `node` are drawn, and leaves
 * live regions alone because an inert one is announced to nobody.
 */
function isolate(node: HTMLElement): () => void {
  const hidden: Element[] = [];
  let branch: Element = node;
  while (branch.parentElement && branch.parentElement !== document.body) {
    for (const sibling of branch.parentElement.children) {
      if (sibling === branch) continue;
      if (sibling.hasAttribute("inert") || sibling.hasAttribute("aria-live"))
        continue;
      sibling.setAttribute("inert", "");
      hidden.push(sibling);
    }
    branch = branch.parentElement;
  }
  return () => {
    for (const element of hidden) element.removeAttribute("inert");
  };
}

export function OrganizationsList(): JSX.Element {
  const search = useSearch({ from: ROUTE_ID });
  const navigate = useNavigate({ from: ROUTE_ID });
  // Account tier by default, enterprise first. Created is the one column the
  // operator can sort on, and choosing it writes sort=created_at to the URL.
  const sortByCreated = search.sort === "created_at";
  const sort = sortByCreated ? "created_at" : "account_tier";
  const direction = search.dir ?? (sortByCreated ? "desc" : "asc");
  const openOrganization = useOpenOrganization();

  // Column visibility is deliberately not in the URL. It is a per-operator
  // preference, not part of the view a link carries, and it resets on reload.
  const [columnVisibility, setColumnVisibility] =
    useState<ColumnVisibilityState>({});

  // An id and a name, not the record: a page or filter change replaces every
  // row, and the panel renders from the live row. The name is carried only to
  // word the announcement for a record that has already left the list.
  const [peek, setPeek] = useState<{ id: string; name: string }>();
  const peekedId = peek?.id;
  // Chosen when the peek opens and kept until it closes. Swapping on a rotation
  // would remount the panel, and with it any half-filled form or write in
  // flight.
  const [peekInSheet, setPeekInSheet] = useState(false);
  const peekedRow = useRef<HTMLTableRowElement>(null);
  const peekPanel = useRef<HTMLElement>(null);
  const scrollBox = useRef<HTMLDivElement>(null);

  const { announce, announced } = useAnnouncer();

  // Commit-time work is carried by refs from the event/render that requested it
  // to the callback ref for the node whose commit can complete it.
  const peekedRecordLeft = useRef(false);
  const peekTookTheKeyboard = useRef(false);

  // A write that failed with no dialog of its own to report in. Re-enable is
  // the only one, and without this the whole account of it on the page is a
  // sentence inside `sr-only`: the row is unchanged, the banner above covers
  // the list query alone, and a sighted operator presses Re-enable, sees
  // nothing happen and is told nothing about why.
  const [writeFailure, setWriteFailure] = useState<string | null>(null);

  // One object, memoised: it is a context value, and a fresh one on every
  // render would re-render every row's actions on every keystroke in the
  // filter box.
  const writeReporter = useMemo(
    () => ({ announce, showFailure: setWriteFailure }),
    [announce],
  );

  // One object is the source of both the request and the signature below. Two
  // hand-written lists drift: a slice that adds a filter to the request would
  // otherwise have to remember to add it to the reset as well.
  //
  // Every value arrives validated, so nothing is normalised a second time here.
  const listParams: ListOrganizationsParams = {
    sort,
    direction,
    q: search.q,
    account_types: search.type,
    trial_states: search.trial,
    ...statusParams(search),
    ...whitelistParams(search),
    ...internalParams(search),
    created_from: search.createdFrom,
    created_to: search.createdTo,
    min_members: search.minMembers,
    max_members: search.maxMembers,
  };

  // omitUnset, not the raw object: the signature has to call a param unset
  // wherever the request does, or a no-op edit resets the pager.
  const filters = JSON.stringify(omitUnset(listParams));
  const [pager, setPager] = useState<Pager>({ filters, page: 1 });
  // Reset while rendering, so the query below never asks for the stale page.
  // An effect would run after the request had already gone out.
  if (pager.filters !== filters) {
    setPager({ filters, page: 1 });
  }

  // Cleared whenever the operator changes the view: a selection carried across
  // a page, a sort or a filter is how an account type gets set on a record
  // nobody looked at. The whole search, because the sort is in the URL and it
  // reorders the page. A refetch that changes rows under a still view keeps the
  // selection, and the row model is what stops a dropped row being written to.
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({});
  const viewKey = `${JSON.stringify(search)}|${pager.page}`;
  const [selectionView, setSelectionView] = useState(viewKey);
  if (selectionView !== viewKey) {
    setSelectionView(viewKey);
    setRowSelection({});
  }

  const { data, isLoading, isError, error, isPlaceholderData } = useQuery({
    ...organizationsListQuery({
      ...listParams,
      page: pager.filters === filters ? pager.page : 1,
      limit: PAGE_SIZE,
    }),
    // Every filter and every page is a separate cache entry. Without this the
    // table empties on each change and the rows jump.
    placeholderData: keepPreviousData,
  });

  // A token, read only when it changes: the search box drops the draft it is
  // holding whenever a control clears the term.
  const [searchCleared, setSearchCleared] = useState(0);

  // Applying a set the list already carries leaves the signature above
  // untouched, so the control that applies says so itself.
  const onFiltersApplied = useCallback((options: ApplyOptions) => {
    setPager((prev) => ({ ...prev, page: 1 }));
    // A term still inside the debounce is in no URL, so clearing `q` is a
    // no-op the box cannot see, and it would commit the term afterwards.
    if (options.clearSearch) setSearchCleared((token) => token + 1);
  }, []);

  const hasNextPage = pager.page * PAGE_SIZE < (data?.total ?? 0);
  const goNext = () => {
    if (hasNextPage) setPager({ filters, page: pager.page + 1 });
  };

  const goPrev = () => {
    if (pager.page > 1) setPager({ filters, page: pager.page - 1 });
  };

  const toggleCreatedSort = () => {
    void navigate({
      search: (prev) => ({
        ...prev,
        sort: "created_at",
        dir: sortByCreated && direction === "desc" ? "asc" : "desc",
      }),
    });
  };

  const orgs = data?.organizations ?? NO_ORGS;

  // Name carries the row's only anchor, which peek closes back onto. Forcing it
  // also keeps peek's own hiding from emptying the table.
  const effectiveVisibility = useMemo(
    () =>
      peekedId
        ? { ...columnVisibility, ...PEEK_COLUMN_OVERRIDES }
        : columnVisibility,
    [peekedId, columnVisibility],
  );

  const table = useTable({
    features: dataTableFeatures,
    columns: ORG_COLUMNS,
    data: orgs,
    // Without this a row is keyed by its index, and React reuses those keys
    // across a page change and across a filter change.
    getRowId: (org) => org.id,
    state: { columnVisibility: effectiveVisibility, rowSelection },
    onColumnVisibilityChange: setColumnVisibility,
    onRowSelectionChange: setRowSelection,
  });

  const rows = table.getRowModel().rows;

  // The rows themselves, not the ids: the bulk action names the organizations
  // the server could not find, and only the ticked rows carry those names.
  const selectedOrgs = table
    .getSelectedRowModel()
    .rows.map((row) => row.original);

  // findIndex, not table.getRow: getRow throws once a page change drops the id.
  const peekedIndex = peekedId ? rows.findIndex((r) => r.id === peekedId) : -1;
  const peeked = peekedIndex === -1 ? undefined : rows[peekedIndex];

  // During render, not in an effect: an effect paints a dropped record first.
  if (peek && !peeked) {
    setPeek(undefined);
    announce(`Peek closed. ${peek.name} is no longer in the list.`);
    peekedRecordLeft.current = true;
  }

  // After the commit, because the row the peek moved to is drawn in it and the
  // ref only points at that row once it is. Same lookup the close path makes,
  // through the peeked row rather than across the page.
  const mountPeekedRow = useCallback(
    (node: HTMLTableRowElement | null): void => {
      peekedRow.current = node;
      if (!node) return;

      node.scrollIntoView({ block: "nearest" });
      if (!peekTookTheKeyboard.current) return;
      peekTookTheKeyboard.current = false;
      node.querySelector<HTMLElement>(PEEK_TRIGGER_SELECTOR)?.focus();
    },
    [],
  );

  // Set while a side panel covers the page. Focus cannot go back to the list
  // until this has run, so every way out of the panel calls it first.
  const uncoverPage = useRef<() => void>(null);
  // For a marker mounted while a side panel covers the page. The sheet does all
  // this itself, but moving the panel into one would remount it.
  const coverPage = useCallback((marker: HTMLElement | null) => {
    const panel = peekPanel.current;
    if (!marker || !panel) return;
    const focused = document.activeElement;
    const uncover = isolate(panel);
    uncoverPage.current = uncover;
    // A dialog opened over the panel keeps the keyboard it already has.
    if (focused === document.body || focused?.closest("[inert]")) panel.focus();
    return () => {
      uncover();
      uncoverPage.current = null;
    };
  }, []);

  const mountPeekPanel = useCallback((node: HTMLElement | null): void => {
    const focusWasInPanel =
      peekPanel.current?.contains(document.activeElement) === true;
    peekPanel.current = node;
    if (node || !peekedRecordLeft.current) return;
    peekedRecordLeft.current = false;
    uncoverPage.current?.();
    // Only where the panel took its focus down with it. An operator who paged
    // or filtered the record away is already on a live control, and taking
    // their place in the page is worse than the bug this rescues.
    if (focusWasInPanel || document.activeElement === document.body) {
      scrollBox.current?.focus();
    }
  }, []);

  // The same landing place the peek rescue above uses, handed to the bulk
  // dialog because its own trigger leaves the page with the selection.
  const focusList = useCallback((): void => {
    scrollBox.current?.focus();
  }, []);

  const isMobile = useIsMobile();
  // The sheet keeps focus inside itself until it has unmounted, so a focus
  // moved while it closes is taken back. It asks for the landing place after.
  const closedPeekTrigger = useRef<HTMLElement>(null);
  const focusAfterPeekSheet = useCallback((event: Event): void => {
    event.preventDefault();
    (closedPeekTrigger.current ?? scrollBox.current)?.focus();
    closedPeekTrigger.current = null;
  }, []);

  const closePeek = useCallback((): void => {
    const trigger = peekedRow.current?.querySelector<HTMLElement>(
      PEEK_TRIGGER_SELECTOR,
    );
    closedPeekTrigger.current = trigger ?? null;
    setPeek(undefined);
    announce("Peek closed.");
    uncoverPage.current?.();
    trigger?.focus();
  }, [announce]);

  const openPeek = useCallback(
    (org: AdminOrganization): void => {
      if (!peekedId) setPeekInSheet(isMobile);
      setPeek({ id: org.id, name: org.name });
      announce(`Peeking at ${org.name}.`);
    },
    [announce, isMobile, peekedId],
  );

  const togglePeek = useCallback(
    (org: AdminOrganization): void => {
      if (peekedId === org.id) {
        closePeek();
        return;
      }
      openPeek(org);
    },
    [peekedId, closePeek, openPeek],
  );

  const peekControls = useMemo(
    () => ({ peekedId, togglePeek }),
    [peekedId, togglePeek],
  );

  // Peek overrides these columns, so a write the menu makes to one of them is a
  // write nothing on screen answers: the checkbox snaps back with no column, no
  // refusal and no reason. Toggling a column is an unambiguous request about
  // that column, so the panel gives way rather than the request. The column
  // arrives in the commit the panel leaves in, which is the whole explanation,
  // and reopening peek is one click.
  //
  // Both directions, because peek forces some columns off and Name on. The
  // operator unchecking Name is asking to hide it, and refusing that one is the
  // worse half: the write lands under the override and detonates later, when
  // the peek closes and the column the row is anchored on disappears at a
  // moment the operator has no reason to connect to the click.
  //
  // The keyboard is left where it is. The operator is in the Columns menu, and
  // Radix puts them back on its trigger as it closes.
  const handleColumnToggled = useCallback(
    (columnId: string, label: string): void => {
      if (!peekedId || !Object.hasOwn(PEEK_COLUMN_OVERRIDES, columnId)) return;
      setPeek(undefined);
      // Which way the operator was asking. Peek forcing the column visible
      // means the request was to hide it, and one wording for both is false
      // half the time.
      const wasForcedVisible = PEEK_COLUMN_OVERRIDES[columnId] === true;
      announce(
        `Peek closed to ${wasForcedVisible ? "hide" : "show"} the ${label} column.`,
      );
    },
    [peekedId, announce],
  );

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>): void => {
    // Ahead of both allow-lists below. Radix calls preventDefault when it
    // handles Escape itself, so a tooltip or a popover opened from inside the
    // panel takes the first Escape and the panel does not close underneath it.
    if (!peeked || event.defaultPrevented) return;

    // Nothing else under this handler answers either key. The pager and another
    // row's peek control keep their own, and the two keys below are scoped
    // separately because they fail in different ways.
    const fromTrigger =
      event.target instanceof HTMLElement
        ? event.target.closest(PEEK_TRIGGER_SELECTOR)
        : null;
    const fromPeekedTrigger =
      fromTrigger !== null && peekedRow.current?.contains(fromTrigger) === true;

    if (event.key === "Escape") {
      // The whole panel, its contents included. Escape has no reflex of its own
      // for the panel to steal, and it is the dismiss gesture for whichever
      // surface holds focus, so a button in the panel body has to answer it.
      // Closing does not drop the keyboard: closePeek moves it to the peeked
      // row's control, off the subtree that is about to unmount.
      const insidePanel =
        event.target instanceof HTMLElement &&
        peekPanel.current?.contains(event.target) === true;
      if (!fromPeekedTrigger && !insidePanel) return;
      event.preventDefault();
      closePeek();
      return;
    }

    const step = ARROW_STEP[event.key];
    if (!step) return;
    // The panel container only, not its contents. An arrow key on a button in
    // the panel body is a reflex to scroll, and answering it would move the
    // panel to a record the operator is not on and eat the scroll on the way.
    const fromPanel = event.target === peekPanel.current;
    if (!fromPeekedTrigger && !fromPanel) return;
    // Stop at the ends: paging replaces the row nodes the anchor depends on.
    const next = rows[peekedIndex + step];
    if (!next) return;
    event.preventDefault();
    openPeek(next.original);
    // Only where the operator was already on a control. The peek moves out
    // from under this one, and the arrow allow-list above is written in terms
    // of the peeked row, so leaving the keyboard behind would strand it on a
    // control that answers neither the arrow keys nor Escape.
    //
    // Focus stays put for anyone arrowing from the panel. That is the panel's
    // own navigation, and pulling the keyboard out to a row control would take
    // the operator off the record they are reading.
    //
    // Reading only: the arrow allow-list already turned every other trigger
    // away, and the panel is not one, so a non-null fromTrigger here is the
    // peeked row's. Named for the reader rather than to change the set.
    if (fromPeekedTrigger) peekTookTheKeyboard.current = true;
  };

  const peekCoversPage = peeked !== undefined && (peekInSheet || isMobile);
  // Drawn in the panel while it covers the page, or a write that fails from the
  // panel's own buttons would report behind it.
  const notices = (isError || writeFailure) && (
    <>
      {/* A failed refetch keeps the previous rows, so the failure has to show
            outside the empty state or the operator reads stale data as fresh. */}
      {isError && (
        <div className="text-muted-foreground mb-2 text-sm">
          Could not refresh organizations: {errorMessage(error)}
        </div>
      )}

      {/* A write that has no dialog to fail in reports here, where it can be
            read as well as heard, and stays until it is dismissed or a later
            write succeeds. */}
      {writeFailure && (
        <div
          role="alert"
          className="mb-2 flex items-start justify-between gap-2 rounded-md border border-destructive/40 px-3 py-2 text-destructive text-sm"
        >
          <span>{writeFailure}</span>
          <Button
            variant="ghost"
            size="xs"
            aria-label="Dismiss the failure"
            onClick={() => setWriteFailure(null)}
          >
            Dismiss
          </Button>
        </div>
      )}
    </>
  );

  return (
    <div className="flex h-full flex-col">
      <section className="flex min-h-0 flex-1 flex-col">
        <FiltersApplied.Provider value={onFiltersApplied}>
          {/* Outside the table's scroll box, so the figures stay on screen
              while the operator scrolls the rows they lead to. */}
          <StatStrip />

          <Toolbar searchCleared={searchCleared} reporter={writeReporter} />
        </FiltersApplied.Provider>

        {!peekCoversPage && notices}

        {/* The only thing that speaks when the arrow keys swap the record under
            a panel that already holds the focus. Mounted for the life of the
            page: a region that arrives in the same commit as its text is not
            reliably announced.

            `aria-live` is written out as well as implied by the role, and it is
            load-bearing rather than belt and braces: an open Radix modal hides
            the rest of the page with `aria-hidden`, and the one exemption that
            package makes is for elements carrying this attribute by name.
            Without it the region goes down with the app container and a write
            that fails behind a dialog is announced to nobody. */}
        <div role="status" aria-live="polite" className="sr-only">
          {announced}
        </div>

        {/* Both providers wrap the panel as well as the table: the row menu and
            the panel footer are the same actions, and they report through the
            one region above. */}
        <WriteReportProvider value={writeReporter}>
          <PeekProvider value={peekControls}>
            {/* Stretch, so the panel takes its height from the row. */}
            <div
              className="flex min-h-0 flex-1 gap-4"
              onKeyDown={handleKeyDown}
            >
              <div className="flex min-h-0 min-w-0 flex-1 flex-col">
                <div className="flex min-h-0 flex-1 flex-col rounded-lg border">
                  <TableActionBar
                    table={table}
                    onColumnToggled={handleColumnToggled}
                    bulkActions={
                      <BulkAccountType
                        selected={selectedOrgs}
                        reporter={writeReporter}
                        onDone={() => setRowSelection({})}
                        rescueFocus={focusList}
                      />
                    }
                  />

                  <div
                    ref={scrollBox}
                    // Named, because this is where the keyboard lands when the
                    // peeked record leaves the list with the panel holding the
                    // focus. An unnamed div would put the operator somewhere
                    // their screen reader cannot describe.
                    role="region"
                    aria-label="Organizations table"
                    // Programmatic only: -1 takes the box out of the tab order
                    // and still lets that rescue focus it. The focus ring stays,
                    // because nothing else on screen moves when focus arrives
                    // here and the ring is the only sign that it did.
                    tabIndex={-1}
                    className={cn(
                      "min-h-0 flex-1 overflow-auto",
                      isPlaceholderData && "opacity-60",
                    )}
                  >
                    <Table>
                      <TableHeader className="bg-muted sticky top-0 z-10">
                        {table.getHeaderGroups().map((group) => (
                          <TableRow key={group.id}>
                            {group.headers.map((header) => (
                              <TableHead
                                key={header.id}
                                colSpan={header.colSpan}
                                className={
                                  header.column.columnDef.meta?.headClassName
                                }
                                aria-sort={
                                  header.column.id === "created_at" &&
                                  sortByCreated
                                    ? direction === "asc"
                                      ? "ascending"
                                      : "descending"
                                    : undefined
                                }
                              >
                                {header.isPlaceholder ? null : header.column
                                    .id === "created_at" ? (
                                  <button
                                    type="button"
                                    className="inline-flex items-center gap-1 rounded-sm focus-visible:outline-2 focus-visible:outline-ring"
                                    onClick={toggleCreatedSort}
                                  >
                                    Created
                                    {sortByCreated && (
                                      <span aria-hidden="true">
                                        {" "}
                                        {direction === "asc" ? "↑" : "↓"}
                                      </span>
                                    )}
                                  </button>
                                ) : (
                                  <FlexRender header={header} />
                                )}
                              </TableHead>
                            ))}
                          </TableRow>
                        ))}
                      </TableHeader>
                      <Table.Body>
                        {rows.length === 0 ? (
                          <Table.NoResultsMessage>
                            <span className="text-muted-foreground text-sm">
                              {emptyStateMessage(isLoading, isError)}
                            </span>
                          </Table.NoResultsMessage>
                        ) : (
                          rows.map((row) => {
                            const isPeeked = row.id === peekedId;
                            return (
                              <Table.Row
                                key={row.id}
                                row={row}
                                ref={isPeeked ? mountPeekedRow : undefined}
                                // The pinned cell inherits the row's colour and
                                // paints it again, so a translucent row doubles
                                // up and shows the scrolled columns through the
                                // pin. Overriding the two half-alpha states is
                                // a twMerge collapse, not a cascade win: the
                                // emitted CSS puts the `/50` rule last at equal
                                // specificity, so it wins any tie.
                                className={cn(
                                  "bg-background hover:bg-muted has-aria-expanded:bg-muted",
                                  isPeeked && "bg-muted",
                                  // Colour, not opacity: the whole table
                                  // already dims with opacity while a page
                                  // loads.
                                  row.original.internal &&
                                    "text-muted-foreground",
                                )}
                                onClick={openOrganization}
                                onAltClick={togglePeek}
                              />
                            );
                          })
                        )}
                      </Table.Body>
                    </Table>
                  </div>
                </div>

                {/* Inside the table's column, so it does not run under the panel. */}
                <div className="mt-3 flex items-center justify-end gap-2">
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={isPlaceholderData || pager.page === 1}
                    onClick={goPrev}
                  >
                    Previous
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={isPlaceholderData || !hasNextPage}
                    onClick={goNext}
                  >
                    Next
                  </Button>
                </div>
              </div>

              {peeked && !peekInSheet ? (
                <PeekPanel
                  ref={mountPeekPanel}
                  org={peeked.original}
                  onClose={closePeek}
                  notices={peekCoversPage && notices}
                  // Covers the page if the window narrows under it.
                  className="bg-background w-100 max-w-1/2 shrink-0 max-md:fixed max-md:inset-0 max-md:z-40 max-md:w-full max-md:max-w-none max-md:rounded-none max-md:border-0"
                />
              ) : null}
              {peeked && !peekInSheet && isMobile ? (
                <span ref={coverPage} hidden />
              ) : null}
              {/* A phone has no room beside the list, so the panel goes over
                  it. React still bubbles its keys to the handler above. */}
              {peeked && peekInSheet ? (
                <Sheet
                  open
                  onOpenChange={(open) => {
                    if (!open) closePeek();
                  }}
                >
                  <SheetContent
                    className="w-full gap-0 sm:max-w-md"
                    showCloseButton={false}
                    onCloseAutoFocus={focusAfterPeekSheet}
                  >
                    <SheetHeader className="sr-only">
                      <SheetTitle>Organization peek</SheetTitle>
                      <SheetDescription>
                        Details and actions for one organization.
                      </SheetDescription>
                    </SheetHeader>
                    <PeekPanel
                      ref={mountPeekPanel}
                      org={peeked.original}
                      onClose={closePeek}
                      notices={notices}
                      className="min-h-0 flex-1 rounded-none border-0"
                    />
                  </SheetContent>
                </Sheet>
              ) : null}
            </div>
          </PeekProvider>
        </WriteReportProvider>
      </section>
    </div>
  );
}
