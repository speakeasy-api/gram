import { problemPartLabel, problemRule, sinceIsStart } from "./format";
import type { SuspectedProblem } from "./types";

export interface Investigation {
  /** What the person asks, as it appears in the chat. */
  question: string;
  /** The facts on screen, sent as Additional context. */
  context: string;
}

/**
 * Context rides in the message's tagged block, which the chat shows as Additional context.
 * Names in it come from other people, so no tag inside it can close the block, whatever its case.
 */
export function investigationPrompt({
  question,
  context,
}: Investigation): string {
  const safe = context
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
  return `<dashboard_context>\n${safe}\n</dashboard_context>\n\n${question}`;
}

/** Asks for a fix, not only a cause: the button says "help fix". */
export const PROBLEM_FIX_QUESTION =
  "Why are the people in this suspected problem failing to connect, and how do I fix it? Use what the connection records show. If someone else has to make the fix, say who and what to ask them for. If the records don't show the cause, say so instead of guessing.";

/** A listed problem's facts, for asking from its row without opening it. */
export function listedProblemInvestigation(
  problem: SuspectedProblem,
  /** The server or gateway page it was asked from. */
  viewedOn?: { id: string; name?: string; noun: "server" | "gateway" },
): Investigation {
  return {
    question: PROBLEM_FIX_QUESTION,
    context: [
      `Suspected problem · ${problem.headline}`,
      problem.scope.kind === "person"
        ? `Person: ${problem.scope.name}`
        : `Where: ${problem.scope.name}`,
      `Part: ${problemPartLabel(problem)}`,
      viewedOn
        ? `Asked from the page of ${viewedOn.noun === "gateway" ? "gateway" : "MCP server"} ${viewedOn.name ? `${viewedOn.name} (${viewedOn.id})` : viewedOn.id}`
        : null,
      viewedOn && problem.peopleOnServerCount !== undefined
        ? `People: ${problem.peopleOnServerCount} on this ${viewedOn.noun === "gateway" ? "gateway" : "MCP server"}, ${problem.peopleCount} in all`
        : `People: ${problem.peopleCount}`,
      `Since ${sinceIsStart(problem.sinceStart) ? "" : "at least "}${problem.since}`,
      problem.fact,
      `Rule: ${problemRule(problem)}`,
    ]
      .filter(Boolean)
      .join("\n"),
  };
}
