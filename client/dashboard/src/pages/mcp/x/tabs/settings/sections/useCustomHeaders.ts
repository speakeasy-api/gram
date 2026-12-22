import type { RemoteMcpServerHeader } from "@gram/client/models/components/remotemcpserverheader.js";
import { useCreateRemoteMcpServerHeaderMutation } from "@gram/client/react-query/createRemoteMcpServerHeader.js";
import { useDeleteRemoteMcpServerHeaderMutation } from "@gram/client/react-query/deleteRemoteMcpServerHeader.js";
import {
  invalidateAllRemoteMcpServerHeaders,
  setRemoteMcpServerHeadersData,
  useRemoteMcpServerHeaders,
} from "@gram/client/react-query/remoteMcpServerHeaders.js";
import { useUpdateRemoteMcpServerHeaderMutation } from "@gram/client/react-query/updateRemoteMcpServerHeader.js";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { invalidateAuthClientQueries } from "./authentication/authClientQueries";
import {
  customHeaderDraft,
  customHeaderFields,
  customHeadersProblem,
  matchesSaved,
  newCustomHeaderDraft,
  renameOrder,
  type CustomHeaderDraft,
} from "./customHeaders";

/**
 * Unsaved edits, held apart from the saved list. A header someone else adds
 * meanwhile then just appears, instead of reading as one removed here.
 */
type Edits = {
  changed: Readonly<Record<string, CustomHeaderDraft>>;
  removed: readonly string[];
  added: readonly CustomHeaderDraft[];
};

const NO_EDITS: Edits = { changed: {}, removed: [], added: [] };

/** The section shows a failed save itself, so skip the global error toast. */
const INLINE_ERROR = { onError: () => {} };

export type CustomHeaders = {
  drafts: readonly CustomHeaderDraft[];
  isLoading: boolean;
  isError: boolean;
  retry: () => void;
  dirty: boolean;
  problem: string | null;
  saving: boolean;
  add: () => void;
  change: (draft: CustomHeaderDraft) => void;
  remove: (draft: CustomHeaderDraft) => void;
  discard: () => void;
  save: () => Promise<void>;
};

/** A remote server's own headers, with edits that wait for Save. */
export function useCustomHeaders(remoteMcpServerId: string): CustomHeaders {
  const queryClient = useQueryClient();
  const query = useRemoteMcpServerHeaders({ remoteMcpServerId }, undefined, {
    throwOnError: false,
  });
  const createHeader = useCreateRemoteMcpServerHeaderMutation(INLINE_ERROR);
  const updateHeader = useUpdateRemoteMcpServerHeaderMutation(INLINE_ERROR);
  const deleteHeader = useDeleteRemoteMcpServerHeaderMutation(INLINE_ERROR);
  const [edits, setEdits] = useState(NO_EDITS);
  const [saving, setSaving] = useState(false);

  const saved = query.data?.headers ?? [];
  const removed = saved.filter((header) => edits.removed.includes(header.id));
  const kept = saved.filter((header) => !edits.removed.includes(header.id));
  const changed = kept.flatMap((header) => {
    const draft = edits.changed[header.id];
    return draft && !matchesSaved(draft, header) ? [draft] : [];
  });
  const drafts = [
    ...kept.map(
      (header) => edits.changed[header.id] ?? customHeaderDraft(header),
    ),
    ...edits.added,
  ];

  // Each write lands in the cached list and leaves the edits as it succeeds,
  // so a retry after a failure sends only what is still unsaved.
  const write = async () => {
    let headers = saved;
    const adopt = (next: RemoteMcpServerHeader[]) => {
      headers = next;
      setRemoteMcpServerHeadersData(queryClient, [{ remoteMcpServerId }], {
        headers,
      });
    };
    for (const { id } of removed) {
      await deleteHeader.mutateAsync({ request: { id } });
      adopt(headers.filter((header) => header.id !== id));
    }
    const ordered = renameOrder(drafts, saved) ?? changed;
    for (const draft of ordered.filter((row) => changed.includes(row))) {
      const updated = await updateHeader.mutateAsync({
        request: {
          updateServerHeaderForm: {
            id: draft.key,
            ...customHeaderFields(draft),
          },
        },
      });
      adopt(
        headers.map((header) => (header.id === updated.id ? updated : header)),
      );
      setEdits((current) => {
        const { [draft.key]: _saved, ...rest } = current.changed;
        return { ...current, changed: rest };
      });
    }
    for (const draft of edits.added) {
      const created = await createHeader.mutateAsync({
        request: {
          createServerHeaderForm: {
            remoteMcpServerId,
            ...customHeaderFields(draft),
          },
        },
      });
      adopt([...headers, created]);
      setEdits((current) => ({
        ...current,
        added: current.added.filter((row) => row.key !== draft.key),
      }));
    }
    setEdits(NO_EDITS);
  };

  const save = async () => {
    setSaving(true);
    try {
      await write();
    } finally {
      // A settled mutation keeps its request, which can hold a secret.
      createHeader.reset();
      updateHeader.reset();
      deleteHeader.reset();
      setSaving(false);
      void invalidateAllRemoteMcpServerHeaders(queryClient);
      // The server can update credentials in the same write.
      void invalidateAuthClientQueries(queryClient);
    }
  };

  return {
    drafts,
    isLoading: query.isLoading,
    isError: query.isError && !query.data,
    retry: () => void query.refetch(),
    dirty: removed.length + changed.length + edits.added.length > 0,
    problem: customHeadersProblem(drafts, saved),
    saving,
    add: () =>
      setEdits((current) => ({
        ...current,
        added: [...current.added, newCustomHeaderDraft()],
      })),
    change: (draft) => {
      const header = saved.find(({ id }) => id === draft.id);
      setEdits((current) => {
        if (!header) {
          return {
            ...current,
            added: current.added.map((row) =>
              row.key === draft.key ? draft : row,
            ),
          };
        }
        const { [header.id]: _previous, ...rest } = current.changed;
        // An edit that was undone is dropped, so it can't come back as a
        // change once someone else saves this header.
        return {
          ...current,
          changed: matchesSaved(draft, header)
            ? rest
            : { ...rest, [header.id]: draft },
        };
      });
    },
    remove: ({ id, key }) =>
      setEdits((current) =>
        id
          ? { ...current, removed: [...current.removed, id] }
          : {
              ...current,
              added: current.added.filter((row) => row.key !== key),
            },
      ),
    discard: () => setEdits(NO_EDITS),
    save,
  };
}
