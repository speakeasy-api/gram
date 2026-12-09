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
import type { ProblemPanel, ProblemScope } from "./useProblemPanel";

const NO_SCOPE: ProblemScope = { providerId: "" };

/**
 * The problem's panel over the Overview. Its Ask AI asks the terminal, not the dock.
 * Opened from the address, the sheet has no trigger to hand focus back to, so on
 * closing focus goes back to the row, or to the terminal after asking it.
 */
export function ConnectionProblemSheet({
  panel,
}: {
  panel: ProblemPanel;
}): JSX.Element {
  const id = panel.open?.id ?? null;
  const { opener } = panel;
  const [now] = useRangeClock(id ?? "");
  // Kept after closing, so the panel does not change while it slides out.
  const [scope, setScope] = useState<ProblemScope | null>(null);
  const current = panel.open?.scope ?? null;
  if (current && current !== scope) setScope(current);

  // A refused read keeps the cached detail, so a refusal drops it from the cache and closes
  // the panel; no later state can show it again.
  const queryClient = useQueryClient();
  const detail = useSuspectedProblem(current ?? NO_SCOPE, id);
  const status = detail.isError ? getHttpStatusCode(detail.error) : undefined;
  const refused = !!id && (status === 403 || status === 404);
  const { close } = panel;
  useEffect(() => {
    if (!refused) return;
    queryClient.removeQueries({
      predicate: ({ queryKey }) =>
        queryKey[0] === CONNECTION_HEALTH_QUERY_ROOT &&
        queryKey[2] === "getSuspectedProblem" &&
        queryKey[4] === id,
    });
    close();
  }, [refused, id, queryClient, close]);

  const { sendPrompt } = useInsightsState();
  const returnTo = useRef<HTMLElement | null>(null);
  const asked = useRef(false);
  useEffect(() => {
    if (id) {
      // Recorded at the click: a pointer click need not focus the row.
      returnTo.current = opener.current;
      opener.current = null;
      asked.current = false;
      return;
    }
    const toTerminal = asked.current;
    const row = returnTo.current;
    returnTo.current = null;
    asked.current = false;
    if (!toTerminal && !row) return;
    return afterSheetCloses(() => {
      if (!toTerminal) {
        row?.focus();
        return;
      }
      const terminal = document.getElementById(HOME_TERMINAL_ID);
      terminal?.scrollIntoView({ behavior: "smooth", block: "nearest" });
      if (terminal) composerIn(terminal)?.focus({ preventScroll: true });
    });
  }, [id, opener]);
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
        id={refused ? null : id}
        providerId={scope?.providerId ?? ""}
        serverId={scope?.serverId}
        now={now}
        onClose={panel.close}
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
