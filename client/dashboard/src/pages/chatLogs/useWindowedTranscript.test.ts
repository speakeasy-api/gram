import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { Chat } from "@gram/client/models/components/chat.js";
import type { ChatMessage } from "@gram/client/models/components/chatmessage.js";
import type { RiskSegment } from "@gram/client/models/components/risksegment.js";
import {
  fillRun,
  mergeChunk,
  useWindowedTranscript,
  type WindowState,
} from "./useWindowedTranscript";

const hook = vi.hoisted(() => {
  const load = vi.fn();
  // Stable across renders, as the real SDK client is.
  return {
    base: undefined as Chat | undefined,
    load,
    client: { chat: { load } },
  };
});

vi.mock("@gram/client/react-query/loadChat.js", () => ({
  useLoadChat: () => ({
    data: hook.base,
    error: null,
    isError: false,
    isLoading: false,
  }),
}));

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => hook.client,
}));

// By default a message's timestamp follows its seq. An imported message keeps
// its original timestamp, so `at` can place it out of seq order.
const message = (seq: number, at = seq): ChatMessage =>
  ({
    id: `m${seq}`,
    seq,
    role: "user",
    createdAt: new Date(at * 1000),
  }) as ChatMessage;

const segment = (
  firstSeq: number,
  lastSeq: number,
  hasMoreAfter = true,
): RiskSegment => ({ firstSeq, lastSeq, hasMoreBefore: true, hasMoreAfter });

const chunk = (seqs: number[], segments: RiskSegment[]): Chat =>
  ({
    messages: seqs.map((seq) => message(seq)),
    matchSegments: segments,
  }) as Chat;

const window = (seqs: number[], gaps: number[] = []): WindowState => ({
  messages: seqs.map((seq) => message(seq)),
  gaps: new Set(gaps),
  hasMoreBefore: true,
  hasMoreAfter: true,
});

describe("mergeChunk", () => {
  it("joins a chunk whose first window shares a message with the loaded edge", () => {
    const next = mergeChunk(
      window([10, 11, 12]),
      chunk([12, 13, 14], [segment(12, 14)]),
    );
    expect(next.messages.map((m) => m.seq)).toEqual([10, 11, 12, 13, 14]);
    expect([...next.gaps]).toEqual([]);
  });

  it("opens a gap before a window past the loaded edge and between windows", () => {
    const next = mergeChunk(
      window([10, 11]),
      chunk([20, 21, 30], [segment(20, 21), segment(30, 30, false)]),
    );
    expect([...next.gaps].sort((a, b) => a - b)).toEqual([11, 21]);
    expect(next.hasMoreAfter).toBe(false);
  });

  it("leaves ranges the user already loaded alone", () => {
    const loaded = window([10, 11, 12, 13, 14, 15]);
    loaded.hasMoreAfter = false;
    const next = mergeChunk(
      loaded,
      chunk([11, 12, 14, 15], [segment(11, 12), segment(14, 15)]),
    );
    expect([...next.gaps]).toEqual([]);
    expect(next.hasMoreAfter).toBe(false);
  });

  it("opens the gap after the edge when the window before it ends inside the loaded range", () => {
    const span = (from: number, to: number) =>
      Array.from({ length: to - from + 1 }, (_, i) => from + i);
    const next = mergeChunk(
      window(span(170, 230)),
      chunk(
        [...span(200, 210), ...span(255, 265)],
        [segment(200, 210), segment(255, 265)],
      ),
    );
    expect([...next.gaps]).toEqual([230]);
  });

  it("keeps the window when a chunk has no matches", () => {
    const prev = window([10]);
    expect(mergeChunk(prev, chunk([], []))).toBe(prev);
  });

  it("seeds the window from the first chunk with matches", () => {
    const next = mergeChunk(
      window([]),
      chunk([5, 6, 9], [segment(5, 6), segment(9, 9)]),
    );
    expect(next.messages.map((m) => m.seq)).toEqual([5, 6, 9]);
    expect([...next.gaps]).toEqual([6]);
  });

  it("orders by timestamp, then seq, like the server", () => {
    // seq 900 was written first; seq 100 is a later message imported late.
    const prev: WindowState = {
      messages: [message(900, 1)],
      gaps: new Set(),
      hasMoreBefore: false,
      hasMoreAfter: true,
    };
    const next = mergeChunk(prev, {
      messages: [message(100, 50)],
      matchSegments: [segment(100, 100, false)],
    } as Chat);
    expect(next.messages.map((m) => m.seq)).toEqual([900, 100]);
    expect([...next.gaps]).toEqual([900]);
    expect(next.hasMoreAfter).toBe(false);
  });
});

describe("fillRun", () => {
  it("moves a gap a search chunk opened to the end of an edge page that arrived later", () => {
    // A chunk added the window at 600 while the page after 100 was in flight.
    const prev = window([99, 100, 600, 601], [100]);
    const next = fillRun(
      prev,
      100,
      [101, 102, 150].map((seq) => message(seq)),
      true,
    );
    expect(next.messages.map((m) => m.seq)).toEqual([
      99, 100, 101, 102, 150, 600, 601,
    ]);
    expect([...next.gaps]).toEqual([150]);
    expect(next.hasMoreAfter).toBe(true);
  });

  it("closes the gap when the page reaches the next loaded window", () => {
    const prev = window([100, 102, 103], [100]);
    prev.hasMoreAfter = false;
    const next = fillRun(
      prev,
      100,
      [101, 102].map((seq) => message(seq)),
      true,
    );
    expect([...next.gaps]).toEqual([]);
    expect(next.hasMoreAfter).toBe(false);
  });

  it("clears every gap a full load passes and ends the window", () => {
    const prev = window([100, 200, 201, 300], [100, 201]);
    const run = [150, 200, 201, 250, 300, 301].map((seq) => message(seq));
    const next = fillRun(prev, 100, run, false);
    expect([...next.gaps]).toEqual([]);
    expect(next.hasMoreAfter).toBe(false);
  });

  it("takes the edge page's more-after flag when nothing was loaded past it", () => {
    const prev = window([10, 11]);
    const next = fillRun(
      prev,
      11,
      [12, 13].map((seq) => message(seq)),
      false,
    );
    expect(next.messages.map((m) => m.seq)).toEqual([10, 11, 12, 13]);
    expect(next.hasMoreAfter).toBe(false);
  });
});

describe("useWindowedTranscript scan failures", () => {
  const searchBase = (scanHasMore: boolean): Chat =>
    ({
      ...chunk([10, 11], [segment(10, 10), segment(11, 11)]),
      generation: 0,
      scanHasMore,
      nextScanCursor: scanHasMore ? "cursor-1" : undefined,
      scannedMessages: 2,
      totals: { total: 4 },
    }) as unknown as Chat;

  it("flags the scan as failed when a further search chunk fails", async () => {
    hook.base = searchBase(true);
    hook.load.mockReset().mockRejectedValue(new Error("chunk failed"));

    const { result } = renderHook(() =>
      useWindowedTranscript("chat-1", true, { query: "needle" }),
    );

    await waitFor(() => expect(result.current.scanFailed).toBe(true));
    expect(result.current.isScanning).toBe(false);
    expect(result.current.isError).toBe(true);
  });

  it("keeps a failed context load out of the scan flag after a complete scan", async () => {
    hook.base = searchBase(false);
    hook.load.mockReset().mockRejectedValue(new Error("gap failed"));

    const { result } = renderHook(() =>
      useWindowedTranscript("chat-1", true, { query: "needle" }),
    );
    await waitFor(() => expect(result.current.gaps.has(10)).toBe(true));

    act(() => result.current.loadGap(10));

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.scanFailed).toBe(false);

    // A successful retry clears the context-load failure.
    hook.load.mockReset().mockResolvedValue({
      messages: [],
      hasMoreAfter: false,
    });
    await waitFor(() => expect(result.current.loadingKey).toBeNull());
    act(() => result.current.loadGap(10));
    await waitFor(() => expect(result.current.isError).toBe(false));
  });
});
