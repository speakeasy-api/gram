import { queryKeyRiskListResults } from "@gram/client/react-query/riskListResults.js";
import { queryKeyRiskSignals } from "@gram/client/react-query/riskSignals.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { useRetryChatReads } from "./unmask";

describe("useRetryChatReads", () => {
  it.each([
    ["Watchdog evidence", queryKeyRiskListResults({ ruleId: "pii.us_ssn" })],
    ["Watchdog signals", queryKeyRiskSignals({})],
    ["Risk Events", ["risk", "results", "list", ""]],
    ["transcripts", ["chat", "chat-1"]],
  ])("refreshes %s", (_name, queryKey) => {
    const client = new QueryClient();
    client.setQueryData(queryKey, {});
    const { result } = renderHook(() => useRetryChatReads(), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });

    expect(client.getQueryState(queryKey)?.isInvalidated).toBe(false);
    result.current();
    expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
  });
});
