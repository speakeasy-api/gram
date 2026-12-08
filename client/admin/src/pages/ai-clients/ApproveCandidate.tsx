import { useId, useRef, useState, type JSX } from "react";
import { flushSync } from "react-dom";
import {
  keepPreviousData,
  useMutation,
  useQuery,
  useQueryClient,
  type UseQueryResult,
} from "@tanstack/react-query";
import type { AdminCIMDClientCandidate } from "@gram/admin-client/models/components/admincimdclientcandidate";
import type { ListAIProductsResponseBody } from "@gram/admin-client/models/components/listaiproductsresponsebody";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import {
  aiProductQuery,
  aiProductsListKey,
  aiProductsListQuery,
  cimdCandidateQuery,
  cimdCandidatesListKey,
} from "@/lib/adminQueries";
import {
  cimdCandidateHasName,
  cimdCandidateName,
} from "@/lib/cimdCandidateName";
import { errorMessage } from "@/lib/gramAdminApi";
import { approveCIMDClientCandidate } from "@/lib/gramAdminClient";

import { SEARCH_DEBOUNCE_MS } from "./aiProductsSearch";
import { finishCatalogWrite, startCatalogWrite } from "./catalogWrites";
import { aiProductIdFromName, MAX_AI_PRODUCT_ID_LENGTH } from "./aiProductId";
import { AI_PRODUCT_ID_HINT, VENDOR_KEY_HINT } from "./aiProductLabels";
import { reachSummary } from "./candidateLabels";

// The API accepts at most this many characters of a product ID, vendor or name.
const MAX_KEY_LENGTH = 64;
const MAX_NAME_LENGTH = 128;
// How many matching products the picker lists; a search narrows the rest.
const MAX_PICKER_ROWS = 8;

// The server's rule for a product ID and a vendor.
const KEY_PATTERN = /^[a-z0-9][a-z0-9-]{0,63}$/;

type Mode = "existing" | "new";

function isConflict(error: unknown): boolean {
  return (
    error instanceof ServiceError &&
    error.statusCode === 409 &&
    error.data$.name === "conflict"
  );
}

type ProductList = Pick<
  UseQueryResult<ListAIProductsResponseBody>,
  "data" | "error" | "isPending"
>;

function ProductPicker({
  text,
  list,
  selected,
  disabled,
  onSearch,
  onSelect,
}: {
  text: string;
  list: ProductList;
  selected: string | undefined;
  disabled: boolean;
  onSearch: (text: string) => void;
  onSelect: (id: string) => void;
}): JSX.Element {
  const searchId = useId();
  const products = list.data?.products.slice(0, MAX_PICKER_ROWS) ?? [];
  const more =
    !!list.data &&
    (list.data.truncated || list.data.products.length > MAX_PICKER_ROWS);

  return (
    <div className="grid min-w-0 gap-2">
      <label htmlFor={searchId} className="text-sm">
        Search AI products
      </label>
      <Input
        id={searchId}
        value={text}
        disabled={disabled}
        maxLength={256}
        onChange={(event) => onSearch(event.target.value)}
      />
      {list.error ? (
        <p role="alert" className="text-destructive text-sm">
          Could not load AI products. {errorMessage(list.error)}
        </p>
      ) : list.isPending ? (
        <p className="text-muted-foreground text-sm">Loading AI products…</p>
      ) : products.length === 0 ? (
        <p className="text-muted-foreground text-sm">No AI product matches.</p>
      ) : (
        <fieldset className="grid min-w-0 gap-1" disabled={disabled}>
          <legend className="sr-only">AI product</legend>
          {products.map((product) => (
            <label
              key={product.id}
              className="has-[:checked]:bg-muted flex min-w-0 cursor-pointer items-start gap-2 rounded-md px-2 py-1.5 text-sm"
            >
              <input
                type="radio"
                name="approve-product"
                className="mt-1"
                checked={selected === product.id}
                onChange={() => onSelect(product.id)}
              />
              <span className="min-w-0">
                <span className="block [overflow-wrap:anywhere]">
                  {product.displayName}
                </span>
                <code className="text-muted-foreground block text-xs break-all">
                  {product.id}
                </code>
              </span>
            </label>
          ))}
        </fieldset>
      )}
      {more && (
        <p className="text-muted-foreground text-xs">
          More AI products match. Search to narrow the list.
        </p>
      )}
    </div>
  );
}

function TextInput({
  label,
  value,
  maxLength,
  disabled,
  rule,
  onChange,
}: {
  label: string;
  value: string;
  maxLength?: number;
  disabled: boolean;
  // The allowed shape, shown under the field and flagged once broken.
  rule?: { text: string; valid: boolean };
  onChange: (value: string) => void;
}): JSX.Element {
  const id = useId();
  const ruleId = useId();
  const broken = !!rule && value !== "" && !rule.valid;
  return (
    <div className="grid min-w-0 gap-1">
      <label htmlFor={id} className="text-sm">
        {label}
      </label>
      <Input
        id={id}
        value={value}
        maxLength={maxLength}
        disabled={disabled}
        aria-invalid={broken || undefined}
        aria-describedby={rule ? ruleId : undefined}
        onChange={(event) => onChange(event.target.value)}
      />
      {rule && (
        <p
          id={ruleId}
          className={
            broken
              ? "text-destructive text-xs"
              : "text-muted-foreground text-xs"
          }
        >
          {rule.text}
        </p>
      )}
    </div>
  );
}

// Approve adds the client's exact address to a catalog product after
// Speakeasy checks its live document.
export function ApproveCandidate({
  candidate,
  detailKey,
  onApproved,
}: {
  candidate: AdminCIMDClientCandidate;
  detailKey: ReturnType<typeof cimdCandidateQuery>["queryKey"];
  onApproved: (notice: string) => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const name = cimdCandidateName(candidate);
  // Cut by characters, so a long name never splits one in two.
  const suggestedName = cimdCandidateHasName(candidate)
    ? Array.from(name).slice(0, MAX_NAME_LENGTH).join("").trimEnd()
    : "";
  const [open, setOpen] = useState(false);
  const [mode, setMode] = useState<Mode>("existing");
  const [productId, setProductId] = useState<string>();
  const [newProduct, setNewProduct] = useState({
    displayName: suggestedName,
    id: aiProductIdFromName(suggestedName),
    vendorKey: "",
  });
  // The ID follows the name until staff type their own.
  const [idTyped, setIdTyped] = useState(false);
  const [search, setSearch] = useState<{ text: string; query?: string }>({
    text: "",
  });
  const debounce = useRef<ReturnType<typeof setTimeout>>(undefined);
  useOnUnmount(() => clearTimeout(debounce.current));
  const openedFrom = useRef<HTMLElement | null>(null);

  const list = useQuery({
    ...aiProductsListQuery({ query: search.query, includeDeleted: false }),
    placeholderData: keepPreviousData,
    enabled: open && mode === "existing",
  });
  // A choice the list no longer shows, after a search or a refusal that
  // removed the product, is no choice at all.
  const selected =
    productId &&
    list.data?.products
      .slice(0, MAX_PICKER_ROWS)
      .some((product) => product.id === productId)
      ? productId
      : undefined;

  // The revision staff choose from, so a product changed meanwhile is refused.
  const chosen = useQuery({
    ...aiProductQuery(selected ?? ""),
    enabled: open && mode === "existing" && !!selected,
  });
  const onSearch = (text: string): void => {
    setSearch((current) => ({ ...current, text }));
    clearTimeout(debounce.current);
    debounce.current = setTimeout(
      () =>
        setSearch((current) =>
          current.text === text
            ? { text, query: text.trim() || undefined }
            : current,
        ),
      SEARCH_DEBOUNCE_MS,
    );
  };
  const switchMode = (next: Mode): void => {
    setMode(next);
    setProductId(undefined);
  };

  const approve = useMutation({
    mutationFn: () =>
      approveCIMDClientCandidate(
        mode === "new"
          ? {
              id: candidate.id,
              newProduct: {
                id: newProduct.id.trim(),
                vendorKey: newProduct.vendorKey.trim(),
                displayName: newProduct.displayName.trim(),
              },
            }
          : {
              id: candidate.id,
              productId: chosen.data?.id,
              revision: chosen.data?.revision,
            },
      ),
    // Counts with product edits, so a late edit answer rereads the product.
    onMutate: () => startCatalogWrite(queryClient),
    onSuccess: async (approved) => {
      await queryClient.cancelQueries({ queryKey: detailKey });
      queryClient.setQueryData(detailKey, approved);
      if (approved.productId) {
        void queryClient.invalidateQueries({
          queryKey: aiProductQuery(approved.productId).queryKey,
        });
      }
      setOpen(false);
      onApproved("Client approved.");
    },
    onError: async (error) => {
      if (!isConflict(error)) return;
      // Someone decided first: close and show the decision that stands.
      // Otherwise the product changed or holds a clash; the dialog stays open
      // with the reason and the product's latest revision.
      await queryClient.invalidateQueries({ queryKey: detailKey });
      const fresh = queryClient.getQueryData(detailKey);
      if (fresh && fresh.candidate.status !== "pending") {
        setOpen(false);
        onApproved("This client was already decided.");
        return;
      }
      if (selected) {
        await queryClient.invalidateQueries({
          queryKey: aiProductQuery(selected).queryKey,
        });
      }
    },
    onSettled: async (approved) => {
      finishCatalogWrite(queryClient, approved?.productId ?? selected);
      await queryClient.cancelQueries({ queryKey: cimdCandidatesListKey });
      await queryClient.invalidateQueries({ queryKey: cimdCandidatesListKey });
      await queryClient.cancelQueries({ queryKey: aiProductsListKey });
      await queryClient.invalidateQueries({ queryKey: aiProductsListKey });
    },
  });

  const start = (from: HTMLElement): void => {
    openedFrom.current = from;
    approve.reset();
    switchMode("existing");
    clearTimeout(debounce.current);
    setSearch({ text: "" });
    setNewProduct({
      displayName: suggestedName,
      id: aiProductIdFromName(suggestedName),
      vendorKey: "",
    });
    setIdTyped(false);
    setOpen(true);
  };
  const cancel = (): void => {
    if (approve.isPending) return;
    flushSync(() => setOpen(false));
    approve.reset();
    openedFrom.current?.focus();
  };

  const productName =
    mode === "new" ? newProduct.displayName.trim() : chosen.data?.displayName;
  // Approving links to an exact-URL CIMD the product already has and leaves
  // it on or off as it is.
  const listed =
    mode === "existing" && selected
      ? chosen.data?.documents.find(
          (document) =>
            !document.deleted &&
            !document.isPattern &&
            document.url === candidate.url,
        )
      : undefined;
  // The API counts characters, not UTF-16 units, so no native maxLength.
  const nameLength = Array.from(newProduct.displayName.trim()).length;
  const nameValid = nameLength > 0 && nameLength <= MAX_NAME_LENGTH;
  const idValid = KEY_PATTERN.test(newProduct.id.trim());
  const vendorValid = KEY_PATTERN.test(newProduct.vendorKey.trim());
  const ready =
    mode === "new"
      ? nameValid && idValid && vendorValid
      : !!selected && !!chosen.data?.revision && !chosen.isFetching;

  return (
    <>
      <Button size="sm" onClick={(event) => start(event.currentTarget)}>
        Approve
      </Button>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) cancel();
        }}
      >
        {open && (
          <DialogContent
            // A long address or product list must not push the buttons off a
            // phone screen.
            className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
            showCloseButton={!approve.isPending}
            onCloseAutoFocus={(event) => {
              if (openedFrom.current?.isConnected) {
                event.preventDefault();
                openedFrom.current.focus();
              }
            }}
          >
            <DialogHeader className="min-w-0">
              <DialogTitle className="[overflow-wrap:anywhere]">
                Approve {name}?
              </DialogTitle>
              <DialogDescription asChild>
                <div className="flex flex-col gap-2">
                  <code className="text-foreground text-xs break-all">
                    {candidate.url}
                  </code>
                  <span>{reachSummary(candidate)}</span>
                </div>
              </DialogDescription>
            </DialogHeader>
            <fieldset
              className="flex flex-wrap gap-x-4 gap-y-1 text-sm"
              disabled={approve.isPending}
            >
              <legend className="sr-only">Add to</legend>
              <label className="flex items-center gap-2">
                <input
                  type="radio"
                  name="approve-mode"
                  checked={mode === "existing"}
                  onChange={() => switchMode("existing")}
                />
                Existing AI product
              </label>
              <label className="flex items-center gap-2">
                <input
                  type="radio"
                  name="approve-mode"
                  checked={mode === "new"}
                  onChange={() => switchMode("new")}
                />
                New AI product
              </label>
            </fieldset>
            {mode === "existing" ? (
              <ProductPicker
                text={search.text}
                list={list}
                selected={selected}
                disabled={approve.isPending}
                onSearch={onSearch}
                onSelect={setProductId}
              />
            ) : (
              <div className="grid min-w-0 gap-3">
                <TextInput
                  label="Name"
                  value={newProduct.displayName}
                  disabled={approve.isPending}
                  rule={{
                    text: `Up to ${MAX_NAME_LENGTH} characters.`,
                    valid: nameValid,
                  }}
                  onChange={(displayName) =>
                    setNewProduct({
                      ...newProduct,
                      displayName,
                      ...(!idTyped && { id: aiProductIdFromName(displayName) }),
                    })
                  }
                />
                <TextInput
                  label="ID"
                  value={newProduct.id}
                  maxLength={MAX_AI_PRODUCT_ID_LENGTH}
                  disabled={approve.isPending}
                  rule={{ text: AI_PRODUCT_ID_HINT, valid: idValid }}
                  onChange={(id) => {
                    setIdTyped(id !== "");
                    setNewProduct({ ...newProduct, id });
                  }}
                />
                <TextInput
                  label="Vendor key"
                  value={newProduct.vendorKey}
                  maxLength={MAX_KEY_LENGTH}
                  disabled={approve.isPending}
                  rule={{ text: VENDOR_KEY_HINT, valid: vendorValid }}
                  onChange={(vendorKey) =>
                    setNewProduct({ ...newProduct, vendorKey })
                  }
                />
                <p className="text-muted-foreground text-xs">
                  Add a category and device signatures on the AI product's page
                  afterward.
                </p>
              </div>
            )}
            {chosen.error && mode === "existing" && selected && (
              <p role="alert" className="text-destructive text-sm">
                Could not load this AI product. {errorMessage(chosen.error)}
              </p>
            )}
            <p className="text-sm [overflow-wrap:anywhere]">
              Speakeasy first fetches the CIMD URL and validates the CIMD with
              the rules MCP sign-in applies.{" "}
              {listed && !listed.enabled
                ? `${productName} already has a CIMD with this URL, and it is off. Approving keeps it off. Turn it on from the AI product's page so issuers that only admit catalog clients admit this client.`
                : listed
                  ? `${productName} already has a CIMD with this URL, and it is on. Approving links the client to that existing CIMD and records the check.`
                  : productName
                    ? `Approving adds an enabled exact-URL CIMD to ${productName}. Within about a minute it takes precedence for this client_id: issuers that only admit catalog clients admit it, and MCP sign-in attributes it to ${productName}, even if a URL pattern already matched it.`
                    : "Choose the AI product to add this CIMD URL to."}
            </p>
            {approve.error && (
              <p
                role="alert"
                className="text-destructive text-sm [overflow-wrap:anywhere]"
              >
                Could not approve. {errorMessage(approve.error)}
              </p>
            )}
            <DialogFooter>
              <Button
                variant="ghost"
                size="sm"
                disabled={approve.isPending}
                onClick={cancel}
              >
                Cancel
              </Button>
              <Button
                size="sm"
                disabled={approve.isPending || !ready}
                onClick={() => approve.mutate()}
              >
                {approve.isPending ? "Checking…" : "Approve"}
              </Button>
            </DialogFooter>
          </DialogContent>
        )}
      </Dialog>
    </>
  );
}
