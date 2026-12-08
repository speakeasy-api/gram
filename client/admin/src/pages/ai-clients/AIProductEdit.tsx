import { useId, useRef, useState, type JSX, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import type { AdminAIProduct } from "@gram/admin-client/models/components/adminaiproduct";
import type { AdminAIProductDocument } from "@gram/admin-client/models/components/adminaiproductdocument";
import type { AdminAIProductDocumentCheck } from "@gram/admin-client/models/components/adminaiproductdocumentcheck";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import {
  aiProductNameKey,
  aiProductQuery,
  aiProductsListKey,
  cimdCandidateDetailsKey,
  cimdCandidatesListKey,
} from "@/lib/adminQueries";
import { errorMessage } from "@/lib/gramAdminApi";
import {
  createAIProduct,
  createAIProductDocument,
  deleteAIProduct,
  deleteAIProductDocument,
  restoreAIProduct,
  reverifyAIProductDocument,
  setAIProductDocumentEnabled,
  updateAIProduct,
} from "@/lib/gramAdminClient";

import { aiProductIdFromName, MAX_AI_PRODUCT_ID_LENGTH } from "./aiProductId";
import { AI_PRODUCT_ID_HINT, lines, VENDOR_KEY_HINT } from "./aiProductLabels";
import { finishCatalogWrite, startCatalogWrite } from "./catalogWrites";

// The API accepts at most this many characters of a name.
const MAX_NAME_LENGTH = 128;
// The API accepts at most this many characters of a URL.
const MAX_URL_LENGTH = 512;

const SIGNATURE_REACH =
  "Changes to device signatures reach every organization's devices on their next check-in.";
const SAVED_BLOCKS =
  "Organizations' saved blocks on the AI product are kept. A block stops applying to a client_id that another AI product's CIMD then matches.";
// A turned-off CIMD still wins its client_ids; a deleted one leaves the lookup.
const TURN_OFF_REACH = `Within about a minute, issuers that only admit catalog clients stop admitting client_ids through this CIMD, and servers stop recognizing them through it. An equally specific CIMD that is on can still match the same client_id. A broader URL pattern does not take over. ${SAVED_BLOCKS}`;
const DELETE_REACH = `Within about a minute, this CIMD stops matching client_ids. Another CIMD that matches the same client_id, of this or another AI product, then decides it. With no other match, the client_id is not recognized through the catalog. ${SAVED_BLOCKS}`;

const CATEGORIES = [
  {
    value: "",
    label: "None (MCP sign-in only)",
    description: "No device signatures. Recognized only by its CIMDs.",
  },
  {
    value: "harness",
    label: "Coding agent (harness)",
    description: "An agentic coding tool or AI IDE.",
  },
  {
    value: "assistant",
    label: "Assistant",
    description: "Speaks MCP like a coding agent but is not a coding tool.",
  },
  {
    value: "local_model",
    label: "Local model",
    description: "An open model run locally.",
  },
] as const;

// Turning on reaches only issuers limited to catalog clients; others admit
// any client already.
const TURN_ON_REACH =
  "Issuers that only admit catalog clients start admitting MCP clients whose client_id matches this CIMD within about a minute.";
const STALE_EDIT =
  "This AI product changed while you were editing. Your changes are still here. Check the latest version, then save again.";

function isConflict(error: unknown): boolean {
  return (
    error instanceof ServiceError &&
    error.statusCode === 409 &&
    error.data$.name === "conflict"
  );
}

// Writes answer with the whole product, so the page shows it without a reread.
// Answers to overlapping writes can land out of order, so those reread it.
// A refused write rereads the product, since someone else changed it, and
// hands onConflict the fresh copy or why the reread failed.
function useCatalogWrite<T>(
  write: (input: T) => Promise<AdminAIProduct>,
  onSaved: (product: AdminAIProduct) => void,
  conflict?: {
    productId: string;
    onConflict: (
      error: Error,
      fresh: AdminAIProduct | undefined,
      refreshError?: unknown,
    ) => void;
  },
) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: write,
    onMutate: () => startCatalogWrite(queryClient),
    onError: async (error) => {
      if (!conflict || !isConflict(error)) return;
      const query = aiProductQuery(conflict.productId);
      let fresh: AdminAIProduct | undefined;
      let refreshError: unknown;
      try {
        await queryClient.invalidateQueries({ queryKey: query.queryKey });
        fresh = await queryClient.fetchQuery(query);
      } catch (caught) {
        refreshError = caught;
      }
      conflict.onConflict(error, fresh, refreshError);
    },
    onSuccess: async (product) => {
      const key = aiProductQuery(product.id).queryKey;
      // A read already in flight would land on top of the write.
      await queryClient.cancelQueries({ queryKey: key });
      queryClient.setQueryData(key, product);
      queryClient.setQueryData(aiProductNameKey(product.id), {
        name: product.displayName,
      });
      onSaved(product);
    },
    onSettled: async (product) => {
      finishCatalogWrite(queryClient, product?.id ?? conflict?.productId);
      await queryClient.cancelQueries({ queryKey: aiProductsListKey });
      await queryClient.invalidateQueries({ queryKey: aiProductsListKey });
      // Removing a document or product can return approved clients to the
      // review queue. Reads in flight may predate the write.
      await queryClient.cancelQueries({ queryKey: cimdCandidatesListKey });
      await queryClient.invalidateQueries({ queryKey: cimdCandidatesListKey });
      await queryClient.cancelQueries({ queryKey: cimdCandidateDetailsKey });
      await queryClient.invalidateQueries({
        queryKey: cimdCandidateDetailsKey,
      });
    },
  });
}

// Remembers the control that opened a dialog, so closing it returns focus there.
function useOpener() {
  const openedFrom = useRef<HTMLElement | null>(null);
  return {
    remember: (from: HTMLElement) => {
      openedFrom.current = from;
    },
    restore: () => openedFrom.current?.focus(),
    onCloseAutoFocus: (event: Event) => {
      if (openedFrom.current?.isConnected) {
        event.preventDefault();
        openedFrom.current.focus();
      }
    },
  };
}

function SaveError({
  error,
  action,
}: {
  error: Error | null;
  action: string;
}): JSX.Element | null {
  if (!error) return null;
  return (
    <p role="alert" className="text-destructive text-sm">
      Could not {action}. {errorMessage(error)}
    </p>
  );
}

function ConfirmWrite({
  open,
  title,
  children,
  action,
  destructive,
  pending,
  error,
  onConfirm,
  onCancel,
  onCloseAutoFocus,
}: {
  open: boolean;
  title: string;
  children: ReactNode;
  action: string;
  destructive: boolean;
  pending: boolean;
  error: Error | null;
  onConfirm: () => void;
  onCancel: () => void;
  onCloseAutoFocus: (event: Event) => void;
}): JSX.Element {
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onCancel();
      }}
    >
      {open && (
        <DialogContent
          className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
          showCloseButton={!pending}
          onCloseAutoFocus={onCloseAutoFocus}
        >
          <DialogHeader className="min-w-0">
            <DialogTitle className="[overflow-wrap:anywhere]">
              {title}
            </DialogTitle>
            <DialogDescription asChild>
              <div className="flex flex-col gap-2">{children}</div>
            </DialogDescription>
          </DialogHeader>
          <SaveError error={error} action="save this change" />
          <DialogFooter>
            <Button
              variant="ghost"
              size="sm"
              disabled={pending}
              onClick={onCancel}
            >
              Cancel
            </Button>
            <Button
              variant={destructive ? "destructive" : "default"}
              size="sm"
              disabled={pending}
              onClick={onConfirm}
            >
              {pending ? "Saving…" : action}
            </Button>
          </DialogFooter>
        </DialogContent>
      )}
    </Dialog>
  );
}

type FormValues = {
  id: string;
  vendorKey: string;
  displayName: string;
  category: string;
  bundleIds: string;
  binaries: string;
  configDirs: string;
  processNames: string;
  versionPlistKey: string;
  clientInfoNames: string;
};

function formValues(product?: AdminAIProduct): FormValues {
  return {
    id: product?.id ?? "",
    vendorKey: product?.vendorKey ?? "",
    displayName: product?.displayName ?? "",
    category: product?.category ?? "",
    bundleIds: product?.bundleIds.join("\n") ?? "",
    binaries: product?.binaries.join("\n") ?? "",
    configDirs: product?.configDirs.join("\n") ?? "",
    processNames: product?.processNames.join("\n") ?? "",
    versionPlistKey: product?.versionPlistKey ?? "",
    clientInfoNames: product?.clientInfoNames.join("\n") ?? "",
  };
}

const FIELD_LABELS: Record<keyof FormValues, string> = {
  id: "ID",
  vendorKey: "Vendor key",
  displayName: "Name",
  category: "Category",
  bundleIds: "macOS app bundle IDs",
  binaries: "Binary names (on PATH)",
  configDirs: "Config directories",
  processNames: "Process names",
  versionPlistKey: "Version plist key",
  clientInfoNames: "Reported names",
};

// The value a field saves as, so spacing and blank lines are not a change.
function saved(values: FormValues, field: keyof FormValues): string {
  return lines(values[field]).join("\n");
}

// Takes their value for every field staff left alone, and keeps staff's value
// for every field they changed, naming the ones both changed.
function rebase<T extends { base: FormValues; values: FormValues }>(
  form: T,
  latest: FormValues,
  seq: number,
): T & { seq: number; both: string[] } {
  const values = { ...form.values };
  const both: string[] = [];
  for (const field of Object.keys(FIELD_LABELS) as (keyof FormValues)[]) {
    const mine = saved(form.values, field) !== saved(form.base, field);
    const theirs = saved(latest, field) !== saved(form.base, field);
    if (!mine) values[field] = latest[field];
    else if (theirs && saved(latest, field) !== saved(form.values, field))
      both.push(FIELD_LABELS[field]);
  }
  return { ...form, base: latest, values, seq, both };
}

function signatureKey(values: FormValues): string {
  return JSON.stringify([
    lines(values.bundleIds),
    lines(values.binaries),
    lines(values.configDirs),
    lines(values.processNames),
    values.versionPlistKey.trim(),
  ]);
}

function TextField({
  label,
  hint,
  value,
  onChange,
  disabled,
  maxLength,
  required,
}: {
  label: string;
  hint?: string;
  value: string;
  onChange: (value: string) => void;
  disabled: boolean;
  maxLength?: number;
  required?: boolean;
}): JSX.Element {
  const hintId = useId();
  return (
    <div className="grid gap-1 text-sm">
      <label className="grid gap-1">
        {label}
        <Input
          value={value}
          maxLength={maxLength}
          required={required}
          disabled={disabled}
          aria-describedby={hint ? hintId : undefined}
          onChange={(event) => onChange(event.target.value)}
        />
      </label>
      {hint && (
        <span id={hintId} className="text-muted-foreground text-xs">
          {hint}
        </span>
      )}
    </div>
  );
}

function ListField({
  label,
  hint,
  value,
  onChange,
  disabled,
}: {
  label: string;
  hint?: string;
  value: string;
  onChange: (value: string) => void;
  disabled: boolean;
}): JSX.Element {
  const hintId = useId();
  return (
    <div className="grid gap-1 text-sm">
      <label className="grid gap-1">
        {label}
        <Textarea
          rows={2}
          value={value}
          disabled={disabled}
          className="font-mono text-xs"
          aria-describedby={hint ? hintId : undefined}
          onChange={(event) => onChange(event.target.value)}
        />
      </label>
      {hint && (
        <span id={hintId} className="text-muted-foreground text-xs">
          {hint}
        </span>
      )}
    </div>
  );
}

// Adds a product, or edits one when product is set. The id and vendor are set
// once: decisions and organizations' matchers key on them.
function ProductForm({
  product,
  saveLabel,
  pending,
  error,
  latest,
  stale,
  refreshError,
  onSubmit,
  onCancel,
}: {
  product?: AdminAIProduct;
  saveLabel: string;
  pending: boolean;
  error: Error | null;
  // Someone else's version, reread after their save refused this one. Each new
  // seq rebases the form on it.
  latest?: { product: AdminAIProduct; seq: number };
  // Whether the last refusal was someone else's save rather than a rule.
  stale: boolean;
  // Why the reread after a refused save failed.
  refreshError?: unknown;
  onSubmit: (values: FormValues) => void;
  onCancel: () => void;
}): JSX.Element {
  // base is the saved version the typed values were made from.
  const [form, setForm] = useState(() => ({
    base: formValues(product),
    values: formValues(product),
    seq: 0,
    both: [] as string[],
  }));
  if (latest && latest.seq !== form.seq) {
    setForm(rebase(form, formValues(latest.product), latest.seq));
  }
  const values = form.values;
  const set =
    (field: keyof FormValues) =>
    (value: string): void =>
      setForm((current) => ({
        ...current,
        values: { ...current.values, [field]: value },
      }));
  // A new product's ID follows its name until staff type their own.
  const [idTyped, setIdTyped] = useState(false);
  const setName = (name: string): void =>
    setForm((current) => ({
      ...current,
      values: {
        ...current.values,
        displayName: name,
        ...(!product && !idTyped && { id: aiProductIdFromName(name) }),
      },
    }));
  const setId = (id: string): void => {
    setIdTyped(id !== "");
    set("id")(id);
  };
  const categoryHintId = useId();
  const reachesDevices = signatureKey(values) !== signatureKey(form.base);
  const incomplete =
    values.displayName.trim() === "" ||
    (!product && (values.id.trim() === "" || values.vendorKey.trim() === ""));

  return (
    <form
      className="grid gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        onSubmit(values);
      }}
    >
      <TextField
        label="Name"
        value={values.displayName}
        onChange={setName}
        disabled={pending}
        maxLength={MAX_NAME_LENGTH}
        required
      />
      {!product && (
        <>
          <TextField
            label={FIELD_LABELS.id}
            hint={AI_PRODUCT_ID_HINT}
            value={values.id}
            onChange={setId}
            disabled={pending}
            maxLength={MAX_AI_PRODUCT_ID_LENGTH}
            required
          />
          <TextField
            label={FIELD_LABELS.vendorKey}
            hint={VENDOR_KEY_HINT}
            value={values.vendorKey}
            onChange={set("vendorKey")}
            disabled={pending}
            maxLength={64}
            required
          />
        </>
      )}
      <fieldset className="grid gap-2 text-sm" disabled={pending}>
        <legend className="mb-1">{FIELD_LABELS.category}</legend>
        <p className="text-muted-foreground text-xs">
          Classifies the AI product for device detection. Required when any
          device signature is set.
        </p>
        {CATEGORIES.map((category) => (
          <div
            key={category.value}
            className="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2"
          >
            <input
              id={`${categoryHintId}-input-${category.value}`}
              type="radio"
              name="category"
              value={category.value}
              checked={values.category === category.value}
              onChange={() => set("category")(category.value)}
              aria-describedby={`${categoryHintId}-${category.value}`}
            />
            <label htmlFor={`${categoryHintId}-input-${category.value}`}>
              {category.label}
            </label>
            <span
              id={`${categoryHintId}-${category.value}`}
              className="text-muted-foreground col-start-2 text-xs"
            >
              {category.description}
            </span>
          </div>
        ))}
      </fieldset>
      <fieldset className="grid gap-3" disabled={pending}>
        <legend className="mb-1 text-sm font-medium">Device signatures</legend>
        <p className="text-muted-foreground text-xs">
          What the device agent matches on a managed machine to detect this AI
          product. One per line. Leave all empty for an AI product recognized
          only at MCP sign-in.
        </p>
        <ListField
          label={FIELD_LABELS.bundleIds}
          hint="CFBundleIdentifier values of the app."
          value={values.bundleIds}
          onChange={set("bundleIds")}
          disabled={pending}
        />
        <ListField
          label={FIELD_LABELS.binaries}
          hint="Bare command names looked up on the device PATH."
          value={values.binaries}
          onChange={set("binaries")}
          disabled={pending}
        />
        <ListField
          label={FIELD_LABELS.configDirs}
          hint="Directories whose existence marks the AI product installed."
          value={values.configDirs}
          onChange={set("configDirs")}
          disabled={pending}
        />
        <ListField
          label={FIELD_LABELS.processNames}
          hint="Matched against running processes to report the AI product as running."
          value={values.processNames}
          onChange={set("processNames")}
          disabled={pending}
        />
        <TextField
          label={FIELD_LABELS.versionPlistKey}
          hint="Info.plist key the version is read from when a bundle ID matches. Leave empty to use CFBundleShortVersionString."
          value={values.versionPlistKey}
          onChange={set("versionPlistKey")}
          disabled={pending}
          maxLength={64}
        />
      </fieldset>
      <ListField
        label="Reported names (MCP clientInfo.name, one per line)"
        hint="Values the AI product sends as clientInfo.name in MCP initialize. Self-reported, so they only label traffic."
        value={values.clientInfoNames}
        onChange={set("clientInfoNames")}
        disabled={pending}
      />
      {reachesDevices && (
        <p role="note" className="text-sm font-medium">
          {SIGNATURE_REACH}
        </p>
      )}
      {stale && !pending && isConflict(error) ? (
        <p role="alert" className="text-destructive text-sm">
          {STALE_EDIT}
          {form.both.length > 0 &&
            ` Someone else also changed: ${form.both.join(", ")}. Saving will replace their change.`}
        </p>
      ) : (
        <SaveError error={error} action="save the AI product" />
      )}
      {refreshError !== undefined && !pending && (
        <p role="alert" className="text-destructive text-sm">
          Could not load the latest version. {errorMessage(refreshError)} Your
          changes are still here. Save again to try loading it again.
        </p>
      )}
      <DialogFooter>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={pending}
          onClick={onCancel}
        >
          Cancel
        </Button>
        <Button type="submit" size="sm" disabled={pending || incomplete}>
          {pending ? "Saving…" : saveLabel}
        </Button>
      </DialogFooter>
    </form>
  );
}

function definition(values: FormValues) {
  return {
    displayName: values.displayName.trim(),
    category: values.category || undefined,
    bundleIds: lines(values.bundleIds),
    binaries: lines(values.binaries),
    configDirs: lines(values.configDirs),
    processNames: lines(values.processNames),
    versionPlistKey: values.versionPlistKey.trim() || undefined,
    clientInfoNames: lines(values.clientInfoNames),
  };
}

export function NewProduct(): JSX.Element {
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const opener = useOpener();
  const create = useCatalogWrite(
    (values: FormValues) =>
      createAIProduct({
        id: values.id.trim(),
        vendorKey: values.vendorKey.trim(),
        ...definition(values),
      }),
    (product) => {
      setOpen(false);
      void navigate({
        to: "/ai-clients/products/$productId",
        params: { productId: product.id },
        search: (previous) => previous,
      });
    },
  );
  const cancel = (): void => {
    if (create.isPending) return;
    flushSync(() => setOpen(false));
    create.reset();
    opener.restore();
  };

  return (
    <>
      <Button
        size="sm"
        onClick={(event) => {
          opener.remember(event.currentTarget);
          create.reset();
          setOpen(true);
        }}
      >
        New AI product
      </Button>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) cancel();
        }}
      >
        {open && (
          <DialogContent
            className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
            showCloseButton={!create.isPending}
            onCloseAutoFocus={opener.onCloseAutoFocus}
          >
            <DialogHeader>
              <DialogTitle>New AI product</DialogTitle>
              <DialogDescription>
                An AI product is one catalog entry for a vendor's product. It
                can have device signatures that detect it on managed devices,
                CIMDs that identify it at MCP sign-in, or both. Add CIMDs on its
                page after you create it.
              </DialogDescription>
            </DialogHeader>
            <ProductForm
              saveLabel="Add AI product"
              stale={false}
              pending={create.isPending}
              error={create.error}
              onSubmit={(values) => create.mutate(values)}
              onCancel={cancel}
            />
          </DialogContent>
        )}
      </Dialog>
    </>
  );
}

type ProductAction = "edit" | "delete" | "restore";

// The header actions of a product page. A deleted product offers only Restore.
export function ProductActions({
  product,
  onDone,
}: {
  product: AdminAIProduct;
  onDone: (notice: string) => void;
}): JSX.Element {
  const [action, setAction] = useState<ProductAction>();
  // The revision the edit started from, so a save never overwrites a change
  // that landed while the form was open.
  const [revision, setRevision] = useState("");
  const [latest, setLatest] = useState<{
    product: AdminAIProduct;
    seq: number;
  }>();
  const [stale, setStale] = useState(false);
  const [refreshError, setRefreshError] = useState<unknown>();
  const opener = useOpener();
  const done = (notice: string) => () => {
    setAction(undefined);
    onDone(notice);
  };
  // A refused delete or restore closes, and the page shows why.
  const refused = {
    productId: product.id,
    onConflict: (error: Error) => {
      setAction(undefined);
      onDone(errorMessage(error));
    },
  };
  const edit = useCatalogWrite(
    (values: FormValues) => {
      return updateAIProduct({
        id: product.id,
        revision,
        ...definition(values),
      });
    },
    // An unchanged save writes nothing and answers with the same revision.
    (saved) => {
      setAction(undefined);
      onDone(
        saved.revision === revision ? "No changes to save." : "Changes saved.",
      );
    },
    {
      productId: product.id,
      // A newer revision means someone else saved; the next save starts from
      // it. Otherwise a rule refused the save, and its reason is shown.
      onConflict: (_error, fresh, failure) => {
        const advanced = !!fresh?.revision && fresh.revision !== revision;
        setStale(advanced);
        setRefreshError(failure);
        if (fresh?.revision && advanced) {
          setRevision(fresh.revision);
          setLatest((previous) => ({
            product: fresh,
            seq: (previous?.seq ?? 0) + 1,
          }));
        }
      },
    },
  );
  const remove = useCatalogWrite(
    () => deleteAIProduct(product.id),
    done("AI product deleted."),
    refused,
  );
  const restore = useCatalogWrite(
    () => restoreAIProduct(product.id),
    (restored) => {
      setAction(undefined);
      onDone(restoredNotice(restored));
    },
    refused,
  );
  const pending = edit.isPending || remove.isPending || restore.isPending;
  const editHintId = useId();

  const open = (next: ProductAction, from: HTMLElement): void => {
    opener.remember(from);
    edit.reset();
    remove.reset();
    restore.reset();
    setLatest(undefined);
    setStale(false);
    setRefreshError(undefined);
    setRevision(product.revision ?? "");
    setAction(next);
  };
  const cancel = (): void => {
    if (pending) return;
    flushSync(() => setAction(undefined));
    opener.restore();
  };

  return (
    <div className="flex shrink-0 flex-wrap gap-2">
      {product.deleted ? (
        <Button
          variant="outline"
          size="sm"
          onClick={(event) => open("restore", event.currentTarget)}
        >
          Restore
        </Button>
      ) : (
        <>
          <Button
            variant="outline"
            size="sm"
            // A server from before catalog editing sends no revision.
            disabled={!product.revision}
            aria-describedby={product.revision ? undefined : editHintId}
            onClick={(event) => open("edit", event.currentTarget)}
          >
            Edit
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={(event) => open("delete", event.currentTarget)}
          >
            Delete
          </Button>
          {!product.revision && (
            <p id={editHintId} className="text-muted-foreground w-full text-xs">
              Editing is not available yet. Try again in a few minutes.
            </p>
          )}
        </>
      )}
      <Dialog
        open={action === "edit"}
        onOpenChange={(next) => {
          if (!next) cancel();
        }}
      >
        {action === "edit" && (
          <DialogContent
            className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
            showCloseButton={!edit.isPending}
            onCloseAutoFocus={opener.onCloseAutoFocus}
          >
            <DialogHeader className="min-w-0">
              <DialogTitle className="[overflow-wrap:anywhere]">
                Edit {product.displayName}
              </DialogTitle>
              <DialogDescription>
                The ID and vendor key can't be changed.
              </DialogDescription>
            </DialogHeader>
            <ProductForm
              product={product}
              saveLabel="Save changes"
              pending={edit.isPending}
              error={edit.error}
              latest={latest}
              stale={stale}
              refreshError={refreshError}
              onSubmit={(values) => edit.mutate(values)}
              onCancel={cancel}
            />
          </DialogContent>
        )}
      </Dialog>
      <ConfirmWrite
        open={action === "delete"}
        title={`Delete ${product.displayName}?`}
        action="Delete AI product"
        destructive
        pending={remove.isPending}
        error={remove.error}
        onConfirm={() => remove.mutate(undefined)}
        onCancel={cancel}
        onCloseAutoFocus={opener.onCloseAutoFocus}
      >
        <span>
          Servers stop recognizing this AI product on devices and at MCP sign-in
          within about a minute. Organizations' saved blocks on it are kept. A
          block stops applying to a client_id that another AI product's CIMD
          then matches.
        </span>
        {product.blockedOrganizationCount > 0 && (
          <span>
            {product.blockedOrganizationCount === 1
              ? "1 organization has"
              : `${product.blockedOrganizationCount} organizations have`}{" "}
            a saved block on it.
          </span>
        )}
        <span>
          Its CIMDs stay with it. Another AI product can't add their URLs unless
          you restore this one and delete them.
        </span>
        <span>You can restore it later.</span>
      </ConfirmWrite>
      <ConfirmWrite
        open={action === "restore"}
        title={`Restore ${product.displayName}?`}
        action="Restore"
        destructive={false}
        pending={restore.isPending}
        error={restore.error}
        onConfirm={() => restore.mutate(undefined)}
        onCancel={cancel}
        onCloseAutoFocus={opener.onCloseAutoFocus}
      >
        <span>
          Servers recognize it again within about a minute, with the CIMDs it
          had. {RESTORE_TURNS_OFF}
        </span>
        {(product.bundleIds.length > 0 ||
          product.binaries.length > 0 ||
          product.configDirs.length > 0 ||
          product.processNames.length > 0) && <span>{SIGNATURE_REACH}</span>}
      </ConfirmWrite>
    </div>
  );
}

export function AddDocument({
  product,
  onDone,
}: {
  product: AdminAIProduct;
  onDone: (notice: string) => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const [url, setUrl] = useState("");
  const [pattern, setPattern] = useState(false);
  const [name, setName] = useState("");
  const [enabled, setEnabled] = useState(false);
  const opener = useOpener();
  const add = useCatalogWrite(
    () =>
      createAIProductDocument({
        productId: product.id,
        url: url.trim(),
        isPattern: pattern,
        displayName: name.trim(),
        enabled,
      }),
    () => {
      setOpen(false);
      onDone("CIMD added.");
    },
  );
  const cancel = (): void => {
    if (add.isPending) return;
    flushSync(() => setOpen(false));
    add.reset();
    opener.restore();
  };

  return (
    <>
      <Button
        variant="outline"
        size="sm"
        onClick={(event) => {
          opener.remember(event.currentTarget);
          add.reset();
          setUrl("");
          setPattern(false);
          setName("");
          setEnabled(false);
          setOpen(true);
        }}
      >
        Add CIMD
      </Button>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) cancel();
        }}
      >
        {open && (
          <DialogContent
            className="max-h-[85dvh] grid-cols-1 overflow-y-auto"
            showCloseButton={!add.isPending}
            onCloseAutoFocus={opener.onCloseAutoFocus}
          >
            <DialogHeader className="min-w-0">
              <DialogTitle className="[overflow-wrap:anywhere]">
                Add a CIMD to {product.displayName}
              </DialogTitle>
              <DialogDescription>
                A CIMD URL is the client_id an MCP client presents at OAuth
                sign-in. Speakeasy stores the URL without fetching or validating
                the CIMD.
              </DialogDescription>
            </DialogHeader>
            <form
              className="grid gap-4"
              onSubmit={(event) => {
                event.preventDefault();
                add.mutate(undefined);
              }}
            >
              <fieldset className="grid gap-2 text-sm" disabled={add.isPending}>
                <legend className="mb-1">Match</legend>
                <label className="flex items-center gap-2">
                  <input
                    type="radio"
                    name="document-kind"
                    checked={!pattern}
                    onChange={() => setPattern(false)}
                  />
                  Exact URL
                </label>
                <label className="flex items-center gap-2">
                  <input
                    type="radio"
                    name="document-kind"
                    checked={pattern}
                    onChange={() => setPattern(true)}
                  />
                  URL pattern
                </label>
              </fieldset>
              <TextField
                label="CIMD URL"
                hint={
                  pattern
                    ? "An https URL pattern. Each * matches one path segment, so it matches every client_id of that shape."
                    : "The exact https URL the MCP client presents as its client_id."
                }
                value={url}
                onChange={setUrl}
                disabled={add.isPending}
                maxLength={MAX_URL_LENGTH}
                required
              />
              <TextField
                label="Client name"
                hint="Staff label for this CIMD. Organizations see it when they pick catalog clients for an issuer. It is not read from the CIMD's client_name."
                value={name}
                onChange={setName}
                disabled={add.isPending}
                maxLength={MAX_NAME_LENGTH}
                required
              />
              <label className="flex items-start gap-2 text-sm">
                <Checkbox
                  checked={enabled}
                  disabled={add.isPending}
                  onCheckedChange={(checked) => setEnabled(checked === true)}
                />
                <span className="grid gap-1">
                  Turn on now
                  <span className="text-muted-foreground text-xs">
                    {TURN_ON_REACH}
                  </span>
                </span>
              </label>
              <SaveError error={add.error} action="add the CIMD" />
              <DialogFooter>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={add.isPending}
                  onClick={cancel}
                >
                  Cancel
                </Button>
                <Button
                  type="submit"
                  size="sm"
                  disabled={
                    add.isPending || url.trim() === "" || name.trim() === ""
                  }
                >
                  {add.isPending ? "Saving…" : "Add CIMD"}
                </Button>
              </DialogFooter>
            </form>
          </DialogContent>
        )}
      </Dialog>
    </>
  );
}

const RESTORE_TURNS_OFF =
  "A CIMD whose host MCP sign-in always rejects comes back turned off.";

// Restore turns off CIMDs on hosts MCP sign-in always rejects.
function restoredNotice(restored: AdminAIProduct): string {
  const turnedOff = restored.documentsTurnedOff?.length ?? 0;
  if (turnedOff === 0) return "AI product restored.";
  return turnedOff === 1
    ? "AI product restored. 1 CIMD was turned off because MCP sign-in always rejects its host."
    : `AI product restored. ${turnedOff} CIMDs were turned off because MCP sign-in always rejects their hosts.`;
}

type DocumentAction = "on" | "off" | "delete";

// With no CIMD on, organizations can't add this vendor key to their own
// scan targets. Targets that already name it still save.
const LAST_ON =
  "This is the AI product's last CIMD that is on. While no CIMD is on, organizations can't add its vendor key to their own AI tools. Tools that already name it can still be edited.";

const DOCUMENT_ACTIONS: Record<
  DocumentAction,
  {
    label: string;
    title: (name: string) => string;
    consequence: string;
    destructive: boolean;
    notice: string;
  }
> = {
  on: {
    label: "Turn on",
    title: (name) => `Turn on ${name}?`,
    consequence: TURN_ON_REACH,
    destructive: false,
    notice: "CIMD turned on.",
  },
  off: {
    label: "Turn off",
    title: (name) => `Turn off ${name}?`,
    consequence: TURN_OFF_REACH,
    destructive: true,
    notice: "CIMD turned off.",
  },
  delete: {
    label: "Delete CIMD",
    title: (name) => `Delete ${name}?`,
    consequence: `${DELETE_REACH} The URL can then be added again.`,
    destructive: true,
    notice: "CIMD deleted.",
  },
};

// Turn on or off and delete, for one live document of a live product.
export function DocumentActions({
  productId,
  document,
  lastOn,
  onDone,
}: {
  productId: string;
  document: AdminAIProductDocument;
  // Whether this is the product's only document that is on.
  lastOn: boolean;
  onDone: (notice: string) => void;
}): JSX.Element {
  const [action, setAction] = useState<DocumentAction>();
  const opener = useOpener();
  const write = useCatalogWrite(
    (next: DocumentAction) =>
      next === "delete"
        ? deleteAIProductDocument(document.id)
        : setAIProductDocumentEnabled(document.id, next === "on"),
    () => {
      const notice = action ? DOCUMENT_ACTIONS[action].notice : "";
      setAction(undefined);
      onDone(notice);
    },
    {
      productId,
      onConflict: (error) => {
        setAction(undefined);
        onDone(errorMessage(error));
      },
    },
  );
  const open = (next: DocumentAction, from: HTMLElement): void => {
    opener.remember(from);
    write.reset();
    setAction(next);
  };
  const cancel = (): void => {
    if (write.isPending) return;
    flushSync(() => setAction(undefined));
    opener.restore();
  };
  const toggle: DocumentAction = document.enabled ? "off" : "on";
  const shown = action ? DOCUMENT_ACTIONS[action] : undefined;

  return (
    // Stacked, so the row fits its table without scrolling sideways.
    <div className="flex flex-col items-start gap-1">
      <Button
        variant="outline"
        size="xs"
        aria-label={`${DOCUMENT_ACTIONS[toggle].label} ${document.displayName}`}
        onClick={(event) => open(toggle, event.currentTarget)}
      >
        {DOCUMENT_ACTIONS[toggle].label}
      </Button>
      <Button
        variant="ghost"
        size="xs"
        aria-label={`Delete ${document.displayName}`}
        onClick={(event) => open("delete", event.currentTarget)}
      >
        Delete
      </Button>
      <ConfirmWrite
        open={!!shown}
        title={shown?.title(document.displayName) ?? ""}
        action={shown?.label ?? ""}
        destructive={shown?.destructive ?? false}
        pending={write.isPending}
        error={write.error}
        onConfirm={() => action && write.mutate(action)}
        onCancel={cancel}
        onCloseAutoFocus={opener.onCloseAutoFocus}
      >
        <code className="text-foreground text-xs break-all">
          {document.url}
        </code>
        <span>{shown?.consequence}</span>
        {lastOn && action !== "on" && <span>{LAST_ON}</span>}
      </ConfirmWrite>
    </div>
  );
}

// Fetches one live exact document again and records the result.
export function ReverifyDocument({
  productId,
  document,
  onDone,
}: {
  productId: string;
  document: AdminAIProductDocument;
  onDone: (notice: string) => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const lastCheck = useRef<AdminAIProductDocumentCheck>(undefined);
  const reverify = useCatalogWrite(
    async () => {
      const check = await reverifyAIProductDocument(document.id);
      lastCheck.current = check;
      return check.product;
    },
    () => {
      const check = lastCheck.current;
      onDone(
        check?.passed
          ? "Check passed. The live CIMD is valid."
          : `Check failed. ${check?.detail ?? ""}`.trim(),
      );
    },
    { productId, onConflict: (error) => onDone(errorMessage(error)) },
  );
  return (
    <Button
      variant="outline"
      size="xs"
      className="mt-1"
      aria-label={`Check again: ${document.displayName}`}
      // Not disabled, so keyboard focus stays on the button while it runs.
      aria-disabled={reverify.isPending || undefined}
      onClick={() => {
        if (reverify.isPending) return;
        reverify.mutate(undefined, {
          // Checks can overlap with each other and with other writes, so the
          // product is reread rather than left at whichever answer came last.
          onSettled: () => {
            void queryClient.invalidateQueries({
              queryKey: aiProductQuery(productId).queryKey,
            });
          },
          onError: (error) => {
            if (!isConflict(error)) {
              onDone(`Could not check the CIMD. ${errorMessage(error)}`);
            }
          },
        });
      }}
    >
      {reverify.isPending ? "Checking…" : "Check again"}
    </Button>
  );
}
