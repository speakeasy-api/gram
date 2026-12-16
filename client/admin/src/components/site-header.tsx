import {
  Fragment,
  useCallback,
  useRef,
  useState,
  type ComponentProps,
  type JSX,
} from "react";
import { useQueries, type QueryKey } from "@tanstack/react-query";
import {
  useLinkProps,
  useMatches,
  useRouter,
  type LinkProps,
} from "@tanstack/react-router";

import { CommandPalette } from "@/components/command-palette";
import {
  Breadcrumb,
  BreadcrumbEllipsis,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { cn } from "@/lib/utils";

// Given as the query that holds the record, not as a name: the bar renders
// before a cold record's fetch lands, so it needs something to watch.
type CrumbRecord = { queryKey: QueryKey };

// The cache hands back `unknown` for a key whose data tag the crumb type drops.
function recordName(data: unknown): string | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const record = data as {
    name?: unknown;
    issuer?: { name?: unknown; slug?: unknown };
    server?: { name?: unknown };
  };
  const name =
    record.name ??
    record.issuer?.name ??
    record.issuer?.slug ??
    record.server?.name;
  return typeof name === "string" ? name : undefined;
}

/**
 * What a route contributes to the bar: the words for a view, or the record the
 * route is about.
 */
export type Crumb =
  | string
  | ((
      params: Record<string, string | undefined>,
      search: Record<string, unknown>,
    ) => CrumbRecord | undefined);

declare module "@tanstack/react-router" {
  interface StaticDataRouteOption {
    crumb?: Crumb;
  }
}

// Position is the whole answer: a crumb that is not the last is not the current
// page, whatever the address says. `Link` insists on deciding that for itself
// and writes its answer last, over a handed-in `aria-current` and over
// `activeProps` alike, so the guess is taken back off rather than argued with.
// record-nav.tsx:46 keeps the same rule for the nav's items.
function CrumbLink({
  to,
  search,
  children,
  ...props
}: Omit<ComponentProps<typeof BreadcrumbLink>, "asChild" | "children"> & {
  to: LinkProps["to"];
  search: Record<string, unknown> | undefined;
  children: string;
}): JSX.Element {
  // `exact` still earns its line, for the half of the guess this cannot take
  // back: every crumb's target is an ancestor of the address, so without it
  // every crumb would carry `data-status="active"` and the `active` class.
  const linkProps = useLinkProps({
    to,
    // Without `search` the link carries none, which is what every crumb did
    // before a route could keep its own.
    // Cast for the reason `to` is: the bar only links to a route the operator
    // is standing in, and this is that route's own validated search.
    ...(search && { search: search as LinkProps["search"] }),
    activeOptions: { exact: true },
  });

  return (
    <BreadcrumbLink asChild {...props}>
      <a {...linkProps} aria-current={undefined}>
        {children}
      </a>
    </BreadcrumbLink>
  );
}

// Only the search a route validates for itself, so a crumb returns to its view
// as it was left (the MCP servers list keeps its project) without dragging a
// deeper page's search along. A route that validates none gets none, which
// leaves every other crumb as it was.
function ownSearch(
  route: { options: { validateSearch?: unknown } } | undefined,
  search: Record<string, unknown>,
): Record<string, unknown> | undefined {
  const validate = route?.options.validateSearch;
  if (typeof validate !== "function") return undefined;
  return (validate as (s: Record<string, unknown>) => Record<string, unknown>)(
    search,
  );
}

type ShownCrumb = {
  id: string;
  to: LinkProps["to"];
  search: Record<string, unknown> | undefined;
  label: string;
};

// The crumbs a narrow bar has no room for.
function ParentPagesMenu({ crumbs }: { crumbs: ShownCrumb[] }): JSX.Element {
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);

  // The bar's width hides the trigger, but an open menu is drawn elsewhere and
  // would stay, blocking a page that already shows every crumb.
  const watch = useCallback((node: HTMLDivElement | null) => {
    box.current = node;
    if (!node) return;
    const observer = new ResizeObserver(() => {
      if (getComputedStyle(node).display === "none") setOpen(false);
    });
    observer.observe(node);
    return () => {
      observer.disconnect();
      box.current = null;
    };
  }, []);

  return (
    <div ref={watch} className="flex shrink-0 items-center @3xl/header:hidden">
      <DropdownMenu open={open} onOpenChange={setOpen}>
        <DropdownMenuTrigger
          aria-label="Show parent pages"
          className="rounded-md"
        >
          <BreadcrumbEllipsis className="w-6" />
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="start"
          className="max-w-(--radix-dropdown-menu-content-available-width)"
          onCloseAutoFocus={(event) => {
            const node = box.current;
            if (!node || getComputedStyle(node).display !== "none") return;
            // The trigger is hidden and cannot take the keyboard back.
            event.preventDefault();
            node.parentElement?.querySelector<HTMLElement>("ol a")?.focus();
          }}
        >
          {crumbs.map(({ id, to, search, label }) => (
            <DropdownMenuItem
              key={id}
              asChild
              className="wrap-anywhere"
              // Closed by hand: the router cancels the click to navigate in
              // place, which the menu reads as a request to stay open.
              onClick={() => setOpen(false)}
            >
              <CrumbLink to={to} search={search}>
                {label}
              </CrumbLink>
            </DropdownMenuItem>
          ))}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}

export function SiteHeader(): JSX.Element {
  const matches = useMatches();
  const router = useRouter();

  // Each source keeps the index of the match that asked for it, so a resolved
  // name goes back to the right crumb.
  const sources = matches.flatMap((match, index) => {
    const { crumb } = match.staticData;
    if (typeof crumb !== "function") return [];
    const query = crumb(match.params, match.search);
    return query ? [{ index, query }] : [];
  });

  // Watched, never fetched: the view under the bar owns the request for the
  // record it is about, so the bar costs no second call.
  const results = useQueries({
    queries: sources.map(({ query }) => ({
      queryKey: query.queryKey,
      enabled: false,
    })),
  });

  const names = new Map(
    sources.map(({ index }, position) => [
      index,
      recordName(results[position]?.data),
    ]),
  );

  const crumbs = matches.flatMap((match, index) => {
    const { crumb } = match.staticData;
    const label = typeof crumb === "function" ? names.get(index) : crumb;
    // One crumb short for a frame beats `Organizations / Loading... / Members`.
    if (!label) return [];
    // The cast holds because the bar only links to a route the operator is
    // already standing in; `useMatches` types the pathname as a plain string.
    return [
      {
        id: match.id,
        to: match.pathname as LinkProps["to"],
        search: ownSearch(router.routesById[match.routeId], match.search),
        label,
      },
    ];
  });

  // The bar is one line tall. A narrow one has room for the view and the record
  // it belongs to, so anything further up moves into a menu. Both are rendered
  // and the bar's own width picks, because an open sidebar takes as much from a
  // tablet as a phone never had.
  const collapsed = crumbs.slice(0, -2);

  return (
    <header className="@container/header flex h-(--header-height) shrink-0 items-center gap-2 border-b transition-[width,height] ease-linear group-has-data-[collapsible=icon]/sidebar-wrapper:h-(--header-height)">
      <div className="flex w-full items-center gap-1 px-4 lg:gap-2 lg:px-6">
        <SidebarTrigger className="-ml-1 max-md:size-9" />
        <Separator
          orientation="vertical"
          className="mr-2 data-[orientation=vertical]:h-4 md:mx-2"
        />
        <Breadcrumb className="flex min-w-0 items-center gap-1.5">
          {/* Beside the list, not in it: a menu is not a step on the path. */}
          {collapsed.length > 0 && <ParentPagesMenu crumbs={collapsed} />}
          <BreadcrumbList className="min-w-0 flex-nowrap text-base">
            {crumbs.map(({ id, to, search, label }, index) => (
              <Fragment key={id}>
                {index > 0 && (
                  <BreadcrumbSeparator
                    className={cn(
                      "shrink-0",
                      index < collapsed.length && "hidden @3xl/header:block",
                    )}
                  />
                )}
                {/* A long name gives up its own tail rather than wrapping the
                    bar or pushing search out of it. The parents give way
                    first, because the current page is the one that says where
                    the operator is. */}
                <BreadcrumbItem
                  className={cn(
                    index === crumbs.length - 1
                      ? "min-w-0"
                      : "min-w-12 shrink-[999]",
                    index < collapsed.length &&
                      "hidden @3xl/header:inline-flex",
                  )}
                >
                  {index === crumbs.length - 1 ? (
                    <BreadcrumbPage className="truncate font-medium">
                      {label}
                    </BreadcrumbPage>
                  ) : (
                    <CrumbLink to={to} search={search} className="truncate">
                      {label}
                    </CrumbLink>
                  )}
                </BreadcrumbItem>
              </Fragment>
            ))}
          </BreadcrumbList>
        </Breadcrumb>

        {/* Last in the bar and pushed right by its own margin, so it keeps its
            place whatever the breadcrumb above it is currently reading. */}
        <CommandPalette />
      </div>
    </header>
  );
}
