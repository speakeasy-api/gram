import {
  lazy,
  Suspense,
  useLayoutEffect,
  useRef,
  useState,
  type JSX,
} from "react";
import {
  splitManagedMetadata,
  mergeManagedMetadata,
  managedMetadataIssues,
} from "./registryManagedMetadata";
import { RegistryIcons } from "./RegistryIcons.tsx";
import { readCatalogIcons, replaceCatalogIcons } from "./registryIcons";
import {
  registryEntryName,
  registryEntryNameKey,
} from "@/lib/registryEntryName";
import { RegistryOktaCandidates } from "./RegistryOktaCandidates";
import { RegistrySecretSlots } from "./RegistrySecretSlots";
import { addOinName } from "./registryOktaNames";
import { useBlocker } from "@tanstack/react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { AdminRegistryEntry } from "@gram/admin-client/models/components/adminregistryentry";
import { Button } from "@/components/ui/button";
import {
  registryEntryQuery,
  useCreateRegistryEntryMutation,
  useSaveRegistryEntryMutation,
  useSetRegistryEntryPublishedMutation,
} from "@/lib/gramAdminClient";
import {
  type ValidationIssue,
  validateRegistryText,
} from "@/lib/registryValidation";

import {
  formatRegistryJson,
  serverValidationIssues,
} from "@/lib/registryJsonEditor";

const RegistryJsonEditor = lazy(() => import("./RegistryJsonEditor"));

export const CATALOG_NOTICE = "Edits affect the Speakeasy catalog.";
const EMPTY =
  '{\n  "server": {\n    "name": "",\n    "description": "",\n    "version": "1.0.0",\n    "remotes": []\n  }\n}';
type Props = {
  id: string | null;
  // Called once a discard is confirmed; leaving must not prompt again.
  onClose: () => void;
  onCreated?: (id: string) => void;
};

function errorStatus(error: unknown): number | undefined {
  return error &&
    typeof error === "object" &&
    "statusCode" in error &&
    typeof error.statusCode === "number"
    ? error.statusCode
    : undefined;
}

function errorText(error: unknown): string {
  return error instanceof Error
    ? error.message
    : "Request failed. Your text has been retained.";
}

function entryPermissions(entry: AdminRegistryEntry | null) {
  const codeOwned = entry?.codeOwned === true;
  return { codeOwned, iconsWritable: entry?.iconsWritable ?? !codeOwned };
}

function ownershipChanged(
  base: AdminRegistryEntry,
  latest: AdminRegistryEntry,
): boolean {
  const previous = entryPermissions(base);
  const next = entryPermissions(latest);
  return (
    previous.codeOwned !== next.codeOwned ||
    previous.iconsWritable !== next.iconsWritable
  );
}

// Mount a fresh editor per entry (key by id). An ordinary background refetch
// does not advance the revision the draft was based on.
export function RegistryEntryEditor({
  id,
  onClose,
  onCreated,
}: Props): JSX.Element {
  const queryClient = useQueryClient();
  const [base, setBase] = useState<AdminRegistryEntry | null>(null);
  const detail = useQuery(registryEntryQuery(base?.id ?? id ?? ""));
  const create = useCreateRegistryEntryMutation();
  const save = useSaveRegistryEntryMutation();
  const visibility = useSetRegistryEntryPublishedMutation();
  const [baseline, setBaseline] = useState(EMPTY);
  const [managed, setManaged] = useState("{}");
  const [managedBaseline, setManagedBaseline] = useState("{}");
  const [text, setText] = useState(id ? "" : EMPTY);
  const [serverIssues, setServerIssues] = useState<ValidationIssue[]>([]);
  const [edited, setEdited] = useState(false);
  const [failure, setFailure] = useState<unknown>(null);
  const [requestBusy, setBusy] = useState(false);
  const [iconBusy, setIconBusy] = useState(false);
  const iconInFlight = useRef(false);
  const busy = requestBusy || iconBusy;
  const [conflict, setConflict] = useState<"revision" | "ownership" | null>(
    null,
  );
  const [issues, setIssues] = useState<ValidationIssue[]>([]);
  const inFlight = useRef(false);
  const ownershipConflict = conflict === "ownership";
  const ownershipConflictRef = useRef(false);
  useLayoutEffect(() => {
    // A request started before the permission change must see the lock too.
    ownershipConflictRef.current = ownershipConflict;
  }, [ownershipConflict]);

  const { codeOwned, iconsWritable } = entryPermissions(base);
  const loaded = id === null || base !== null;
  const textDirty = text !== baseline;
  const iconsDirty = managed !== managedBaseline;
  const dirty = loaded && (textDirty || iconsDirty);
  const metadataLocked = busy || codeOwned || ownershipConflict;
  const saveDisabled =
    !loaded ||
    busy ||
    conflict !== null ||
    (codeOwned
      ? !iconsWritable || !iconsDirty || textDirty
      : base !== null && !dirty);
  const visibilityDisabled = dirty || metadataLocked || conflict !== null;
  useBlocker({
    shouldBlockFn: () =>
      busy || (dirty && !window.confirm("Discard unsaved registry edits?")),
    enableBeforeUnload: dirty || busy,
  });

  const setSnapshot = (entry: AdminRegistryEntry): void => {
    setBase(entry);
    const split = splitManagedMetadata(entry.dataJson);
    const formatted = formatRegistryJson(split.text) ?? split.text;
    setManaged(split.managed);
    setManagedBaseline(split.managed);
    setBaseline(formatted);
    setText(formatted);
    setIssues([]);
    setServerIssues([]);
    setEdited(false);
    setFailure(null);
    setConflict(null);
  };
  if (id && !base && detail.data && !detail.isFetching && !detail.isError) {
    setSnapshot(detail.data);
  } else if (
    base &&
    detail.data &&
    !ownershipConflict &&
    ownershipChanged(base, detail.data)
  ) {
    if (dirty || busy || conflict) setConflict("ownership");
    else setSnapshot(detail.data);
  }

  const name = base ? registryEntryName(base.dataJson) : undefined;
  const close = (): void => {
    if (
      !inFlight.current &&
      !iconInFlight.current &&
      (!dirty || window.confirm("Discard unsaved registry edits?"))
    )
      onClose();
  };

  const ownershipDiffersFromCache = (entry: AdminRegistryEntry): boolean => {
    const cached = queryClient.getQueryData<AdminRegistryEntry>(
      registryEntryQuery(entry.id).queryKey,
    );
    return cached !== undefined && ownershipChanged(entry, cached);
  };

  const accept = async (entry: AdminRegistryEntry): Promise<void> => {
    const preserveDraft = () => {
      if (
        base &&
        (ownershipConflictRef.current ||
          ownershipDiffersFromCache(base) ||
          ownershipChanged(base, entry))
      ) {
        setConflict("ownership");
        return true;
      }
      return false;
    };
    const queryKey = registryEntryQuery(entry.id).queryKey;
    if (!preserveDraft()) {
      await queryClient.cancelQueries({ queryKey });
      if (!preserveDraft()) {
        queryClient.setQueryData(queryKey, entry);
        const name = registryEntryName(entry.dataJson);
        queryClient.setQueryData(registryEntryNameKey(entry.id), { name });
        setSnapshot(entry);
      }
    }
    await queryClient.invalidateQueries({
      predicate: (query) =>
        query.queryKey.some(
          (part) =>
            typeof part === "string" &&
            (part.includes("RegistryEntries") || part.includes("RegistryOkta")),
        ),
    });
  };

  const perform = async (
    kind: "save" | "visibility" | "reload",
  ): Promise<void> => {
    if (inFlight.current || iconInFlight.current) return;
    if (kind === "save" && saveDisabled) return;
    if (kind === "visibility" && visibilityDisabled) return;
    // The cache can be updated before React renders the new query result.
    if (kind !== "reload" && base && ownershipDiffersFromCache(base)) {
      if (dirty) setConflict("ownership");
      return;
    }
    if (kind === "save" && !codeOwned) {
      const checked = [
        ...validateRegistryText(text, base ?? undefined),
        ...managedMetadataIssues(text),
      ];
      setIssues(checked);
      if (checked.length > 0) return;
    }
    if (
      kind === "reload" &&
      !window.confirm("Reload the current entry and discard your edits?")
    )
      return;

    inFlight.current = true;
    setBusy(true);
    setFailure(null);
    setServerIssues([]);
    let created: string | undefined;

    try {
      if (kind === "reload") {
        const result = await detail.refetch();
        if (result.error) throw result.error;
        if (result.data) setSnapshot(result.data);
      } else if (kind === "visibility" && base) {
        await accept(
          await visibility.mutateAsync({
            request: {
              id: base.id,
              updatedAt: base.updatedAt,
              published: !base.published,
            },
          }),
        );
      } else if (kind === "save") {
        const dataJson =
          base && codeOwned
            ? replaceCatalogIcons(base.dataJson, readCatalogIcons(managed))
            : mergeManagedMetadata(text, managed);
        const checked = validateRegistryText(dataJson, base ?? undefined);
        if (checked.length > 0) {
          setIssues(checked);
          return;
        }
        const entry = base
          ? await save.mutateAsync({
              request: {
                id: base.id,
                dataJson,
                updatedAt: base.updatedAt,
              },
            })
          : await create.mutateAsync({ request: { dataJson } });
        await accept(entry);
        if (!base) created = entry.id;
      }
    } catch (error) {
      setFailure(error);
      const status = errorStatus(error);
      if (status === 422)
        setServerIssues(serverValidationIssues(errorText(error), text));
      // A source-only takeover changes permissions without changing the edit
      // token. Refresh the cache, but leave the draft intact until Reload.
      if (
        status === 403 &&
        base &&
        kind !== "reload" &&
        !ownershipDiffersFromCache(base)
      ) {
        await detail.refetch({ throwOnError: false });
      }
      if (kind !== "reload" && base && ownershipDiffersFromCache(base))
        setConflict("ownership");
      else if (status === 409 && base)
        setConflict((current) => current ?? "revision");
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
    // The created entry is accepted and clean, so its page can take over.
    if (created) onCreated?.(created);
  };

  return (
    <div className="flex flex-1 flex-col">
      <div className="flex flex-1 flex-col gap-3 py-6">
        <header className="shrink-0 space-y-1">
          <h1 className="text-2xl font-semibold break-all">
            {name ??
              (base || id ? "Edit registry entry" : "New registry entry")}
          </h1>
          <p className="text-muted-foreground text-sm">{CATALOG_NOTICE}</p>
        </header>
        <p className="text-muted-foreground shrink-0 text-sm">
          {codeOwned ? (
            <>
              This entry is managed in code.{" "}
              {iconsWritable ? (
                "Only the curated icons can be edited here."
              ) : (
                <>
                  Change <code>icon.svg</code> or <code>icon-dark.svg</code> in{" "}
                  <code>
                    server/internal/mcpregistry/catalogue/entries/{name}
                  </code>
                  .
                </>
              )}
            </>
          ) : (
            <>
              Stage A: existing server names and ordered endpoint structure are
              immutable. Do not add, remove, reorder, or change remote
              transports or URLs. Metadata edits remain available. Create
              publishes; Save preserves publication status.
            </>
          )}
        </p>
        {(failure !== null || ownershipConflict) && (
          <div
            id="registry-request-error"
            role="alert"
            className="max-h-28 shrink-0 overflow-y-auto whitespace-pre-wrap text-sm"
          >
            {serverIssues.length > 0 ? (
              <ul>
                {serverIssues.map((issue, index) => (
                  <li key={index}>
                    {issue.path}: {issue.message}
                  </li>
                ))}
              </ul>
            ) : (
              failure !== null && errorText(failure)
            )}{" "}
            {conflict === "revision" &&
              "This entry changed. Reload explicitly before retrying."}
            {ownershipConflict &&
              "Editing permissions changed. Reload explicitly before retrying."}
          </div>
        )}
        {!loaded ? (
          detail.error ? (
            <div role="alert">
              <p>{errorText(detail.error)}</p>
              <Button
                variant="outline"
                disabled={detail.isFetching}
                onClick={() => void detail.refetch()}
              >
                Retry
              </Button>
            </div>
          ) : (
            <p>Loading entry…</p>
          )
        ) : (
          <>
            {/* Slot status is read-only, so it follows the latest detail
                rather than the snapshot kept for unsaved edits. */}
            {base && (
              <RegistrySecretSlots
                slots={(detail.data ?? base).secretSlots ?? []}
              />
            )}
            {base && (
              <RegistryOktaCandidates
                entryId={base.id}
                text={text}
                disabled={metadataLocked}
                onAdd={(name) => {
                  if (metadataLocked) return;
                  const next = addOinName(text, name);
                  if ("error" in next) {
                    setFailure(new Error(next.error));
                    return;
                  }
                  setText(next.text);
                  setIssues([]);
                  setServerIssues([]);
                  // A conflict keeps its explanation; Save stays disabled
                  // until the entry is reloaded.
                  if (!conflict) setFailure(null);
                  setEdited(true);
                }}
              />
            )}
            <RegistryIcons
              value={managed}
              disabled={busy || !iconsWritable || ownershipConflict}
              onBusyChange={(value) => {
                if (!value && base && ownershipDiffersFromCache(base))
                  setConflict("ownership");
                iconInFlight.current = value;
                setIconBusy(value);
              }}
              onChange={(value) => {
                setManaged(value);
                setIssues([]);
                setServerIssues([]);
                setEdited(true);
                if (errorStatus(failure) === 422) setFailure(null);
              }}
            />
            <p className="text-muted-foreground text-xs">
              Icons and publication metadata are managed separately.
            </p>
            <Suspense fallback={<p role="status">Loading JSON editor…</p>}>
              <RegistryJsonEditor
                value={text}
                onChange={(value) => {
                  if (metadataLocked) return;
                  setText(value);
                  setIssues([]);
                  setServerIssues([]);
                  setEdited(true);
                  if (errorStatus(failure) === 422) setFailure(null);
                }}
                onBlur={() =>
                  setIssues([
                    ...validateRegistryText(text, base ?? undefined),
                    ...managedMetadataIssues(text),
                  ])
                }
                disabled={metadataLocked}
                invalid={issues.length > 0 || serverIssues.length > 0}
                describedBy={
                  failure !== null || ownershipConflict
                    ? "registry-feedback registry-request-error"
                    : "registry-feedback"
                }
                issues={
                  serverIssues.length > 0
                    ? serverIssues
                    : !edited
                      ? (base?.issues ?? [])
                      : []
                }
              />
            </Suspense>
            <div
              id="registry-feedback"
              className="max-h-28 shrink-0 overflow-y-auto text-sm"
            >
              <p>
                Syntax and schema feedback appear while editing. Suggestions are
                optional; values are never applied automatically. Size is
                checked on blur and Save. Browser schema checks can differ from
                the server, which validates records when you save.
              </p>
              {issues.length > 0 && (
                <ul role="alert">
                  {issues.map((issue, index) => (
                    <li key={index}>
                      {issue.path}: {issue.message}
                    </li>
                  ))}
                </ul>
              )}
              {base?.issues.map((issue, index) => (
                <p key={index}>
                  Stored record {issue.path}: {issue.message}
                </p>
              ))}
            </div>
          </>
        )}
      </div>
      <div className="bg-background sticky bottom-0 shrink-0 space-y-2 border-t py-4">
        <div className="flex flex-wrap gap-2">
          <Button disabled={saveDisabled} onClick={() => void perform("save")}>
            Save
          </Button>
          <Button variant="outline" disabled={busy} onClick={close}>
            Cancel
          </Button>
          {conflict && (
            <Button
              variant="outline"
              disabled={busy}
              onClick={() => void perform("reload")}
            >
              Reload
            </Button>
          )}
          {base && (
            <Button
              variant="outline"
              disabled={visibilityDisabled}
              onClick={() => void perform("visibility")}
            >
              {base.published ? "Unpublish" : "Republish"}
            </Button>
          )}
        </div>
        {dirty && base && !codeOwned && !ownershipConflict && (
          <p className="text-muted-foreground shrink-0 text-sm">
            Save or cancel edits before changing visibility.
          </p>
        )}
      </div>
    </div>
  );
}
