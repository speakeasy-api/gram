import { useRiskContentRestricted } from "./use-risk-content-restricted";
import { useRiskUnmaskResultMutation } from "@gram/client/react-query/riskUnmaskResult.js";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import { useRBAC } from "@/hooks/useRBAC";
import { invalidateAllLoadChat } from "@gram/client/react-query/loadChat.js";
import { invalidateAllRiskGetBlock } from "@gram/client/react-query/riskGetBlock.js";
import { invalidateAllRiskListDismissedResults } from "@gram/client/react-query/riskListDismissedResults.js";
import { invalidateAllRiskListPolicyBypassRequests } from "@gram/client/react-query/riskListPolicyBypassRequests.js";
import { invalidateAllRiskListResults } from "@gram/client/react-query/riskListResults.js";
import { invalidateAllRiskListResultsByChat } from "@gram/client/react-query/riskListResultsByChat.js";
import { invalidateAllRiskListSessionQuarantines } from "@gram/client/react-query/riskListSessionQuarantines.js";
import { invalidateAllRiskSignals } from "@gram/client/react-query/riskSignals.js";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useState } from "react";

// Revealing a flagged secret exposes the raw value captured from agent/chat
// traffic, so it is gated behind the same `chat:read` scope that grants access
// to other members' session transcripts. hasScope short-circuits to true when
// RBAC is disabled, preserving existing behavior for non-RBAC orgs.
export const REVEAL_SCOPE: Scope = "chat:read";
export const REVEAL_DENIED_REASON =
  "You need the chat:read scope to reveal flagged values.";
// Shown wherever a finding's session transcript would open but the same scope
// is missing, so the missing link or the sheet's 403 doesn't pass silently.
// The way in (ChatReadAccess) sits right below it, so it does not tell an
// admin who can grant themselves access to ask an admin.
export const TRANSCRIPT_DENIED_NOTE =
  "You need the chat:read scope to view this session's transcript.";

// The "covers" choice when an admin gives themselves chat:read from a finding.
export const CHAT_READ_COVERAGE = {
  one: "This session",
  all: "All sessions",
} as const;

/**
 * Re-reads transcripts once access was granted, so a transcript that answered
 * 403 loads without reopening the finding. Both the SDK chat load and the
 * transcript sheet's own paged query are refreshed, along with the risk reads
 * that withhold content without chat:read.
 */
export function useRetryChatReads(): () => void {
  const queryClient = useQueryClient();
  return useCallback(() => {
    void invalidateAllLoadChat(queryClient);
    void queryClient.invalidateQueries({ queryKey: ["chat"] });
    // Risk Events and the transcript's findings use hand-written keys under
    // this prefix; the rest use the SDK's own keys.
    void queryClient.invalidateQueries({ queryKey: ["risk", "results"] });
    void invalidateAllRiskListResults(queryClient);
    void invalidateAllRiskListResultsByChat(queryClient);
    void invalidateAllRiskListDismissedResults(queryClient);
    void invalidateAllRiskSignals(queryClient);
    void invalidateAllRiskListSessionQuarantines(queryClient);
    void invalidateAllRiskListPolicyBypassRequests(queryClient);
    void invalidateAllRiskGetBlock(queryClient);
  }, [queryClient]);
}

/**
 * Whether the viewer may read a finding's chat: its transcript, links and
 * flagged message. Checked against that chat, since an unscoped check passes
 * on a grant for any chat. No chat means nothing to read.
 */
export function useCanReadFindingChat(): (
  chatId: string | undefined,
) => chatId is string {
  const { hasScope } = useRBAC();
  return (chatId): chatId is string =>
    !!chatId && hasScope(REVEAL_SCOPE, chatId);
}

/**
 * The resource a reveal of a finding's content is checked against: its chat,
 * or every chat when it has none, as the server requires an unrestricted grant
 * then. An unscoped check would pass on a grant for any one chat.
 */
export function revealTarget(chatId: string | undefined): string {
  return chatId ?? "*";
}

/**
 * Whether the viewer may reveal a listed finding's content. The server's own
 * answer for the finding (`contentWithheld`) wins, since it also admits a
 * session owner who holds no grant; without one, the grants decide. That answer
 * dates from when the list was read, so losing a grant held since then ends
 * the reveal.
 */
export function useCanRevealFinding(
  chatId: string | undefined,
  contentWithheld: boolean | undefined,
): boolean {
  const { hasScope, isLoading } = useRBAC();
  const restricted = useRiskContentRestricted();
  const granted = hasScope(REVEAL_SCOPE, revealTarget(chatId));
  // A finding with no chat of its own can still belong to one the server
  // resolved, so losing the last grant for any chat ends its reveal too, as
  // does losing the grant on its target.
  const anyChat = chatId === undefined ? hasScope(REVEAL_SCOPE) : granted;
  const [seen, setSeen] = useState({ chatId, granted, anyChat, lost: false });
  // Grants read as missing while they load, so a change only counts once they
  // have. Set during render so the plaintext never paints after the loss.
  if (
    !isLoading &&
    (seen.chatId !== chatId ||
      seen.granted !== granted ||
      seen.anyChat !== anyChat)
  ) {
    const same = seen.chatId === chatId;
    setSeen({
      chatId,
      granted,
      anyChat,
      lost: same && ((seen.granted && !granted) || (seen.anyChat && !anyChat)),
    });
  }
  if (restricted || (seen.chatId === chatId && seen.lost)) return false;
  return contentWithheld === undefined ? granted : !contentWithheld;
}

// The server redacts an absent match to this exact sentinel (no sha segment,
// unlike a real fingerprint). A prompt-based policy finding records the judge's
// verdict rather than a span of the message, so it lands here: there is no
// event behind the reveal, and offering one opens an empty dialog.
const NO_MATCH_FINGERPRINT = "<redacted len=0>";

export function hasRevealableEvent(matchRedacted: string | undefined): boolean {
  return Boolean(matchRedacted) && matchRedacted !== NO_MATCH_FINGERPRINT;
}

// The general shape the server redacts a match to: the byte length, plus the
// first 8 hex of sha256(match) when there was anything to hash. Matching it is
// how a caller tells a fingerprint apart from a value passed through verbatim
// — which only shadow_mcp does, and only for rows written since that carve-out
// landed. Older shadow_mcp rows still carry a fingerprint, so source alone
// can't decide whether the value on screen is readable.
const REDACTION_FINGERPRINT = /^<redacted len=\d+( sha=[0-9a-f]+)?>$/;

export function isRedactionFingerprint(
  matchRedacted: string | undefined,
): boolean {
  return (
    matchRedacted !== undefined && REDACTION_FINGERPRINT.test(matchRedacted)
  );
}

// useUnmaskedMatch backs a single revealable value — a MaskedMatch row, or the
// exact-value option in the exclusion picker. It calls risk.unmaskResult on
// reveal and caches the plaintext locally so re-toggling visibility (or a
// second "reveal all" pass) never re-fetches or re-audits an already-seen
// value. Each reveal is a real, audited server call — there is no client-side
// stand-in for the plaintext until this resolves. MCP findings recorded before
// evidence storage existed resolve to evidenceNotStored instead.
export function useUnmaskedMatch(resultId: string): {
  value: string | null;
  isLoading: boolean;
  /** The last reveal failed; calling reveal() again retries. */
  isError: boolean;
  evidenceNotStored: boolean;
  reveal: () => void;
} {
  const restricted = useRiskContentRestricted();
  const { mutate, isPending, isError } = useRiskUnmaskResultMutation();
  const [value, setValue] = useState<string | null>(null);
  const [evidenceNotStored, setEvidenceNotStored] = useState(false);
  const reveal = useCallback(() => {
    if (restricted || value !== null || evidenceNotStored || isPending) return;
    mutate(
      { request: { riskIDRequestBody: { id: resultId } } },
      {
        onSuccess: (res) => {
          if (res.revealState === "evidence_not_stored") {
            setEvidenceNotStored(true);
            return;
          }
          setValue(res.match);
        },
      },
    );
  }, [mutate, resultId, value, evidenceNotStored, isPending, restricted]);
  return {
    value: restricted ? null : value,
    evidenceNotStored,
    isLoading: isPending,
    isError,
    reveal,
  };
}
