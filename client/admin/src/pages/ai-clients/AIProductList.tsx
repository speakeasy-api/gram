import { useRef, useState, type JSX } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";

import { DataTable } from "@/components/data-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import { aiProductsListQuery } from "@/lib/adminQueries";
import { badgeTone } from "@/lib/badgeTone";
import { errorMessage } from "@/lib/gramAdminApi";
import { fmtDateShort } from "@/lib/utils";

import {
  aiProductsSearch,
  capQuery,
  SEARCH_DEBOUNCE_MS,
  type AIProductsSearch,
} from "./aiProductsSearch";
import { NewProduct } from "./AIProductEdit";
import { categoryLabel } from "./aiProductLabels";

export function AIProductList(): JSX.Element {
  const location = useLocation();
  const search = aiProductsSearch(location.search);
  const navigate = useNavigate();
  // The box keeps its own text so a mid-string edit keeps the caret. Its own
  // edits replace the current history entry, so it keeps that text only when
  // the entry is still the one it edited; a new entry or a step back or
  // forward takes the address's term. `query` is the term the list was last
  // requested for; typing reaches it debounced.
  const [draft, setDraft] = useState({
    text: search.q ?? "",
    query: search.q,
    key: location.state.__TSR_key,
    index: location.state.__TSR_index,
  });
  const debounce = useRef<ReturnType<typeof setTimeout>>(undefined);
  useOnUnmount(() => clearTimeout(debounce.current));
  if (draft.key !== location.state.__TSR_key) {
    const ownEdit =
      "aiProductsFilter" in location.state &&
      location.state.__TSR_index === draft.index;
    setDraft({
      text: ownEdit ? draft.text : (search.q ?? ""),
      query: ownEdit ? draft.query : search.q,
      key: location.state.__TSR_key,
      index: location.state.__TSR_index,
    });
  }
  const filter = (next: AIProductsSearch): void => {
    void navigate({
      to: ".",
      search: (previous) => ({ ...previous, ...next }),
      state: (previous) => ({ ...previous, aiProductsFilter: true }),
      replace: true,
    });
  };

  const list = useQuery({
    ...aiProductsListQuery({
      query: draft.query,
      includeDeleted: search.deleted ?? false,
    }),
    placeholderData: keepPreviousData,
  });
  const products = list.data?.products;
  // Rows from the previous filters stay on screen until the new ones land, so
  // they are dimmed and cannot be opened.
  const searching = draft.query !== search.q;
  const stale = list.isPlaceholderData || searching;
  const error = searching ? null : list.error;
  const changeSearch = (text: string): void => {
    const query = text || undefined;
    clearTimeout(debounce.current);
    setDraft({ ...draft, text });
    filter({ q: query });
    if (query === draft.query) return;
    debounce.current = setTimeout(() => {
      setDraft((current) =>
        current.text === text ? { ...current, query } : current,
      );
    }, SEARCH_DEBOUNCE_MS);
  };
  const clearSearch = (): void => {
    clearTimeout(debounce.current);
    setDraft({ ...draft, text: "", query: undefined });
    filter({ q: undefined });
  };
  const retry = (
    <Button
      variant="outline"
      size="sm"
      disabled={list.isFetching}
      onClick={() => void list.refetch()}
    >
      Try again
    </Button>
  );

  return (
    <div className="flex flex-col gap-6">
      <div className="space-y-2">
        <p className="text-muted-foreground text-sm">
          These are the AI products saved in the catalog. Servers may still be
          using an earlier or built-in list.
        </p>
        <details className="text-muted-foreground text-sm">
          <summary className="cursor-pointer">
            How servers use the catalog
          </summary>
          <p className="mt-2">
            Servers load the catalog when they start. If it is missing or
            invalid, they use a built-in list. If a later change is invalid,
            they keep their last good copy. The device agent detects an AI
            product by its device signatures. MCP sign-in recognizes it by its
            CIMDs.
          </p>
        </details>
      </div>
      <div className="flex flex-wrap items-center gap-4">
        <Input
          aria-label="Search AI products"
          placeholder="Search by name or ID"
          className="w-full sm:w-80"
          value={draft.text}
          onChange={(event) => changeSearch(capQuery(event.target.value))}
        />
        <label className="flex items-center gap-2 text-sm">
          <Switch
            checked={search.deleted ?? false}
            onCheckedChange={(checked) =>
              filter({ deleted: checked ? true : undefined })
            }
          />
          Show deleted AI products
        </label>
        <div className="sm:ml-auto">
          <NewProduct />
        </div>
      </div>
      {error && products && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 text-sm"
        >
          <p>
            Couldn't refresh AI products.{" "}
            <span className="text-muted-foreground">{errorMessage(error)}</span>
          </p>
          {retry}
        </div>
      )}
      <div role="status" aria-live="polite" className="sr-only">
        {stale ? "Updating results…" : ""}
      </div>
      <div
        className={`overflow-x-auto rounded-lg border transition-opacity ${stale ? "opacity-60" : ""}`}
        aria-busy={stale}
        inert={stale}
      >
        <DataTable cellPadding="condensed">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead scope="col">AI product</TableHead>
              <TableHead scope="col" className="hidden w-40 sm:table-cell">
                ID
              </TableHead>
              <TableHead scope="col" className="w-32">
                Category
              </TableHead>
              <TableHead scope="col" className="hidden w-32 sm:table-cell">
                Vendor key
              </TableHead>
              <TableHead scope="col" className="w-28 text-right">
                CIMDs
              </TableHead>
              <TableHead scope="col" className="hidden w-32 sm:table-cell">
                Last changed
              </TableHead>
            </TableRow>
          </TableHeader>
          <DataTable.Body>
            {list.isPending ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                Loading AI products…
              </DataTable.NoResultsMessage>
            ) : !products && !searching ? (
              <DataTable.NoResultsMessage>
                <div
                  role="alert"
                  className="flex flex-col items-center gap-2 whitespace-normal"
                >
                  <p>
                    Couldn't load AI products.{" "}
                    <span className="text-muted-foreground">
                      {error ? errorMessage(error) : null}
                    </span>
                  </p>
                  {retry}
                </div>
              </DataTable.NoResultsMessage>
            ) : !products || (products.length === 0 && stale) ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                Updating results…
              </DataTable.NoResultsMessage>
            ) : products.length === 0 ? (
              <DataTable.NoResultsMessage className="text-muted-foreground whitespace-normal">
                {search.q ? (
                  <div className="flex flex-col items-center gap-1">
                    <p>No AI products match your search.</p>
                    <Button variant="link" size="sm" onClick={clearSearch}>
                      Clear search
                    </Button>
                  </div>
                ) : search.deleted ? (
                  "No AI products are saved in the catalog."
                ) : (
                  "No active AI products. Turn on Show deleted AI products to see removed ones."
                )}
              </DataTable.NoResultsMessage>
            ) : (
              products.map((product) => (
                <TableRow key={product.id}>
                  <TableCell className="font-medium">
                    <div className="flex items-center gap-2">
                      <Link
                        to="/ai-clients/products/$productId"
                        params={{ productId: product.id }}
                        search={(previous) => previous}
                        className="decoration-muted-foreground/50 hover:decoration-current focus-visible:decoration-current underline underline-offset-4"
                      >
                        {product.displayName}
                      </Link>
                      {product.deleted && (
                        <Badge variant="outline" className={badgeTone.neutral}>
                          Deleted
                        </Badge>
                      )}
                    </div>
                  </TableCell>
                  <TableCell className="hidden font-mono text-xs sm:table-cell">
                    {product.id}
                  </TableCell>
                  <TableCell>{categoryLabel(product.category)}</TableCell>
                  <TableCell className="hidden font-mono text-xs sm:table-cell">
                    {product.vendorKey}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {product.documentCount}
                  </TableCell>
                  <TableCell className="text-muted-foreground hidden tabular-nums sm:table-cell">
                    <time dateTime={product.updatedAt.toISOString()}>
                      {fmtDateShort(product.updatedAt.toISOString())}
                    </time>
                  </TableCell>
                </TableRow>
              ))
            )}
          </DataTable.Body>
        </DataTable>
      </div>
      {list.data?.truncated && (
        <p className="text-muted-foreground text-sm">
          Only the first {products?.length} AI products are shown. Search to
          find the rest.
        </p>
      )}
    </div>
  );
}
