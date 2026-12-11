import { useInsightsState } from "@/components/insights-context";
import { getHttpStatusCode } from "@/lib/route-errors";
import {
  CONNECTION_HEALTH_QUERY_ROOT,
  useRangeClock,
  useSuspectedProblem,
} from "@/pages/mcp-sessions/connection-health/api";
import { useQueryClient } from "@tanstack/react-query";
import { AskAiTargetContext } from "@/pages/mcp-sessions/connection-health/askTarget";
import { ProblemDetailSheet } from "@/pages/mcp-sessions/connection-health/ProblemDetailSheet";
import { useCallback, useEffect, useRef, useState } from "react";
import { HOME_TERMINAL_ID } from "./home-widget-hooks";
import {
  sameScope,
  type ProblemPanel,
  type ProblemScope,
} from "./useProblemPanel";

const NO_SCOPE: ProblemScope = { providerId: "" };

/**
 * The problem's panel over the Overview. Its Ask AI asks the terminal, not the dock,
 * and focus then goes to the terminal; otherwise the sheet hands it back to the row.
 */
export function ConnectionProblemSheet({
  panel,
}: {
  panel: ProblemPanel;
}): JSX.Element {
  const id = panel.open?.id ?? null;
  const [now] = useRangeClock(id ?? "");
  // Kept after closing, so the panel does not change while it slides out.
  const [scope, setScope] = useState<ProblemScope | null>(null);
  const current = panel.open?.scope ?? null;
  if (current && current !== scope) setScope(current);

  // A refused read keeps the cached detail, so a refusal drops that read from the cache and
  // closes the panel; no later state can show it again.
  const queryClient = useQueryClient();
  const detail = useSuspectedProblem(current ?? NO_SCOPE, id);
  const status = detail.isError ? getHttpStatusCode(detail.error) : undefined;
  // 400: a link whose sign-in or server is not a valid id.
  const refused = !!id && (status === 400 || status === 403 || status === 404);
  const { refuse } = panel;
  // A refusal of the link's place waits for the list, which may place it elsewhere.
  const placing = panel.open?.placing ?? false;
  const evict = useRef<{ id: string; scope: ProblemScope } | null>(null);
  useEffect(() => {
    if (!refused || placing || !id || !current) return;
    evict.current = { id, scope: current };
    refuse(id, current);
  }, [refused, placing, id, current, refuse]);
  // Dropped once closed, so the open panel does not read it again.
  useEffect(() => {
    const gone = evict.current;
    if (!gone || gone.id === id) return;
    evict.current = null;
    queryClient.removeQueries({
      predicate: ({ queryKey }) =>
        queryKey[0] === CONNECTION_HEALTH_QUERY_ROOT &&
        queryKey[2] === "getSuspectedProblem" &&
        queryKey[4] === gone.id &&
        sameScope(queryKey[3] as ProblemScope, gone.scope),
    });
  }, [id, queryClient]);

  const { sendPrompt } = useInsightsState();
  const asked = useRef(false);
  const toTerminal = useRef(false);
  useEffect(() => {
    toTerminal.current = !id && asked.current;
    asked.current = false;
    if (!toTerminal.current) return;
    const cancel = afterSheetCloses(() => {
      toTerminal.current = false;
      const terminal = document.getElementById(HOME_TERMINAL_ID);
      terminal?.scrollIntoView({ behavior: "smooth", block: "nearest" });
      if (terminal) composerIn(terminal)?.focus({ preventScroll: true });
    });
    return () => {
      toTerminal.current = false;
      cancel();
    };
  }, [id]);
  // Continues the terminal's conversation, as the card's own rows do.
  const ask = useCallback(
    (prompt: string) => {
      asked.current = true;
      sendPrompt(prompt, { newConversation: false });
    },
    [sendPrompt],
  );

  return (
    <AskAiTargetContext.Provider value={ask}>
      <ProblemDetailSheet
        id={refused && !placing ? null : id}
        locating={refused && placing}
        providerId={scope?.providerId ?? ""}
        serverId={scope?.serverId}
        now={now}
        onClose={panel.close}
        skipReturnFocus={() =>
          toTerminal.current && !!document.getElementById(HOME_TERMINAL_ID)
        }
      />
    </AskAiTargetContext.Provider>
  );
}

/** Runs once the sheet has slid out and released focus, or after a second. */
function afterSheetCloses(run: () => void): () => void {
  const until = performance.now() + 1000;
  let frame = requestAnimationFrame(function check() {
    const open = document.querySelector('[data-slot="sheet-content"]');
    if (open && performance.now() < until) {
      frame = requestAnimationFrame(check);
      return;
    }
    run();
  });
  return () => cancelAnimationFrame(frame);
}

// The new-message box; a message being edited has its own, differently named input.
const COMPOSER = ".aui-composer-input";

/** The terminal's message box; the chat renders inside a shadow root. */
function composerIn(root: ParentNode): HTMLElement | null {
  const found = root.querySelector<HTMLElement>(COMPOSER);
  if (found) return found;
  for (const el of root.querySelectorAll("*")) {
    const inner = el.shadowRoot && composerIn(el.shadowRoot);
    if (inner) return inner;
  }
  return null;
}
