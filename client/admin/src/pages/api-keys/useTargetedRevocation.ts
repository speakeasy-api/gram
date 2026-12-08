import { useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useState } from "react";

import {
  errorMessage,
  GramAdminError,
  revokeAPIKeys,
  type AdminRevocableAPIKey,
  type ApiKeyRevocationScope,
} from "@/lib/gramAdminApi";

export type TargetedRevocationOutcome = {
  keys: AdminRevocableAPIKey[];
  description: string;
  // The previewed keys the operator left unchecked, which this revocation
  // did not touch.
  untouched: number;
};

export type TargetedRevocationRequest = {
  scope: ApiKeyRevocationScope;
  values: string[];
  keyIds: string[];
  description: string;
  untouched: number;
};

// The target a revocation was submitted for. The outcome and error answer for
// this target only, so a page showing another target can tell them apart.
export type TargetedRevocationTarget = {
  scope: ApiKeyRevocationScope;
  // The organization or project IDs. Empty for a single key: a pasted key
  // may still authenticate (a refused or lost revocation), so it is never
  // kept. The key is recognized by its resolved ID in keyIds instead.
  values: string[];
  keyIds: string[];
  description: string;
};

export type TargetedRevocation = {
  revoking: boolean;
  outcome: TargetedRevocationOutcome | null;
  error: string | null;
  // The target of the last revocation, kept while its outcome or error is.
  target: TargetedRevocationTarget | null;
  // Counts the targeted revocations that settled. Each one starts a fresh
  // preview read, so a read in flight while it ran never answers for after it.
  revision: number;
  revoke: (request: TargetedRevocationRequest) => Promise<void>;
  clear: () => void;
};

// A 4xx answer means the server refused the revocation before committing
// anything. Any other failure (no answer, a 5xx, a body that did not decode)
// can come after the commit, so the outcome is unknown.
function refusedBeforeCommit(err: unknown): boolean {
  return err instanceof GramAdminError && err.status >= 400 && err.status < 500;
}

// Holds the targeted revocation for the whole admin session. The admin layout
// owns it, so a revocation that settles after staff leave the API keys page
// still shows its result, or its lost-answer guidance, when they come back,
// and the page they come back to reads its keys again.
export function useTargetedRevocationState(): TargetedRevocation {
  const queryClient = useQueryClient();
  const [revoking, setRevoking] = useState(false);
  const [outcome, setOutcome] = useState<TargetedRevocationOutcome | null>(
    null,
  );
  const [error, setError] = useState<string | null>(null);
  const [target, setTarget] = useState<TargetedRevocationTarget | null>(null);
  const [revision, setRevision] = useState(0);

  const revoke = useCallback(
    async (request: TargetedRevocationRequest) => {
      setRevoking(true);
      setOutcome(null);
      setError(null);
      setTarget({
        scope: request.scope,
        values: request.scope === "key" ? [] : request.values,
        keyIds: request.keyIds,
        description: request.description,
      });
      try {
        const result = await revokeAPIKeys(
          request.scope,
          request.values,
          request.keyIds,
        );
        setOutcome({
          keys: result.revoked_keys,
          description: request.description,
          untouched: request.untouched,
        });
      } catch (err) {
        if (refusedBeforeCommit(err)) {
          // A selected key changed since the list loaded, or the request was
          // invalid. The server revoked nothing.
          setError(
            `${errorMessage(err)} Nothing was revoked. The list is refreshed: check the selection and try again.`,
          );
          return;
        }
        // The answer was lost or failed after the server may have committed.
        setError(
          `${errorMessage(err)} The outcome is unknown: some or all of the selected keys may have been revoked. Check the refreshed list and the organization's audit log (api_key:revoke entries) before trying again.`,
        );
      } finally {
        setRevoking(false);
        // Read the list again from scratch so it shows only the keys that
        // are still live. A refetch could reuse a read that started before
        // the revocation committed.
        setRevision((r) => r + 1);
        // Cached search results carry the old live key counts; drop them so
        // the picker never offers a target with a count from before.
        void queryClient.resetQueries({
          queryKey: ["apiKeyRevocationTargets"],
        });
      }
    },
    [queryClient],
  );

  const clear = useCallback(() => {
    setOutcome(null);
    setError(null);
    setTarget(null);
  }, []);

  return { revoking, outcome, error, target, revision, revoke, clear };
}

export const TargetedRevocationContext =
  createContext<TargetedRevocation | null>(null);

// The targeted revocation, from IdleRevocationRunProvider.
export function useTargetedRevocation(): TargetedRevocation {
  const revocation = useContext(TargetedRevocationContext);
  if (!revocation) {
    throw new Error("useTargetedRevocation needs an IdleRevocationRunProvider");
  }
  return revocation;
}
