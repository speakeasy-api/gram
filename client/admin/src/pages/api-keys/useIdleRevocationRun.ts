import { useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useState } from "react";
import { toast } from "sonner";

import type { AdminIdleAPIKeyRevocationRun } from "@gram/admin-client/models/components/adminidleapikeyrevocationrun";

import { errorMessage } from "@/lib/gramAdminApi";
import { runIdleApiKeyRevocation } from "@/lib/gramAdminClient";

function keys(n: number): string {
  return `${n.toLocaleString()} ${n === 1 ? "key" : "keys"}`;
}

// The state of the last run started on demand. "unknown" means the request
// ended without a report: the run may still have revoked keys.
export type IdleRevocationRunState =
  | { status: "idle" }
  | { status: "running" }
  | { status: "done"; run: AdminIdleAPIKeyRevocationRun }
  | { status: "unknown"; error: string };

export type IdleRevocationRun = {
  state: IdleRevocationRunState;
  // Counts the runs on demand that have settled. Each one may have revoked
  // keys, so a targeted revocation reads its keys again for each generation.
  generation: number;
  start: () => Promise<void>;
  clear: () => void;
};

// Holds the run on demand for the whole admin session. The admin layout owns
// it, so a run that finishes while staff are on another tab or page still
// shows its report when they come back, and Run now stays disabled meanwhile.
export function useIdleRevocationRunState(): IdleRevocationRun {
  const queryClient = useQueryClient();
  const [state, setState] = useState<IdleRevocationRunState>({
    status: "idle",
  });
  const [generation, setGeneration] = useState(0);
  const start = useCallback(async () => {
    setState({ status: "running" });
    try {
      const run = await runIdleApiKeyRevocation();
      setState({ status: "done", run });
      if (run.stoppedOnError) {
        toast.warning(
          `Revoked ${keys(run.revoked)}, then stopped on an error.`,
        );
        return;
      }
      toast.success(`Revoked ${keys(run.revoked)}.`);
    } catch (e) {
      setState({ status: "unknown", error: errorMessage(e) });
      toast.error(errorMessage(e));
    } finally {
      // The run may have revoked keys that a targeted revocation lists as
      // live. A new generation makes it read them again, from scratch.
      setGeneration((g) => g + 1);
      void queryClient.resetQueries({ queryKey: ["apiKeyRevocationTargets"] });
    }
  }, [queryClient]);
  const clear = useCallback(() => setState({ status: "idle" }), []);
  return { state, generation, start, clear };
}

export const IdleRevocationRunContext = createContext<IdleRevocationRun | null>(
  null,
);

// The run on demand, from IdleRevocationRunProvider.
export function useIdleRevocationRun(): IdleRevocationRun {
  const run = useContext(IdleRevocationRunContext);
  if (!run) {
    throw new Error("useIdleRevocationRun needs an IdleRevocationRunProvider");
  }
  return run;
}
