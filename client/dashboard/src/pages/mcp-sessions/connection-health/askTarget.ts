import { createContext, useContext } from "react";

/**
 * Where "Ask AI" sends its escaped prompt, set by the page that mounts the panel.
 * Without one it goes to the dock.
 */
export const AskAiTargetContext = createContext<
  ((prompt: string) => void) | null
>(null);

export function useAskAiTarget(): ((prompt: string) => void) | null {
  return useContext(AskAiTargetContext);
}
