/**
 * Short status phrases cycled while the assistant is working — i.e. the
 * message is running but no answer text has streamed in yet (or it is waiting
 * on a tool call / reasoning). They are NOT tied to the actual work being done,
 * so keep them generic: a phrase must never claim a specific action. Keep them
 * plain too — lists of whimsical one-word verbs ("Pondering", "Noodling") read
 * as Claude's indicator (AIM-1349). To reflect the real action instead, map
 * from the streamed tool name in `ThinkingIndicator` (thinking-indicator.tsx).
 */
export const THINKING_VERBS = [
  "Working on it",
  "Looking into it",
  "Reviewing your request",
  "Taking a closer look",
  "Working through the details",
  "Narrowing it down",
  "Sorting it out",
  "Lining things up",
  "Putting it together",
  "Preparing a reply",
] as const;
