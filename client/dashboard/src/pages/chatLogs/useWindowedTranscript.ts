import { useCallback, useEffect, useRef, useState } from "react";
import type { Chat } from "@gram/client/models/components/chat.js";
import type { ChatMessage } from "@gram/client/models/components/chatmessage.js";
import type { RiskSegment } from "@gram/client/models/components/risksegment.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useLoadChat } from "@gram/client/react-query/loadChat.js";
import { useSdkClient } from "@/contexts/Sdk";
import { TRANSCRIPT_PAGE_SIZE } from "./useChatTranscript";
import { fetchFullTranscript, FULL_LOAD_PAGE_SIZE } from "./transcriptFull";

// Initial window is generous so most matches + context arrive in one request;
// gaps between disjoint windows are expanded on demand.
export const WINDOW_INITIAL_LIMIT = 200;

type WindowLoadKey = "before" | "after" | "all" | `gap:${number}`;

export interface WindowedTranscript {
  chat: Chat | undefined;
  messages: ChatMessage[];
  /** seqs after which an un-loaded gap remains, between disjoint windows. */
  gaps: Set<number>;
  hasMoreBefore: boolean;
  hasMoreAfter: boolean;
  /** Single-page edge loads, for scroll-driven streaming. */
  loadBefore: () => void;
  loadAfter: () => void;
  /** Full-range loads: everything above / below the window, the entirety of
   * one gap, or the chat's whole remaining history. */
  loadAllBefore: () => void;
  loadAllAfter: () => void;
  loadGap: (afterSeq: number) => void;
  loadAll: () => void;
  loadingKey: WindowLoadKey | null;
  isLoading: boolean;
  /** A `query` search is still scanning the conversation. In projects that
   * keep encrypted transcripts the server scans one chunk per request, and
   * each chunk's matches are merged in as it arrives. */
  isScanning: boolean;
  /** Messages scanned so far and the generation's total, for progress. */
  scannedMessages: number;
  totalMessages: number;
  /** A request of the chunked search scan failed, so the matches cover only
   * the part of the conversation scanned before it. Failed context loads
   * (edges, gaps, load all) do not set it; they surface through isError. */
  scanFailed: boolean;
  isError: boolean;
  /** True when the load failed specifically because the caller lacks
   * chat:read for this chat, so callers can show a permission message
   * instead of a generic error. */
  isForbidden: boolean;
}

export interface WindowState {
  /** Loaded messages in transcript order. */
  messages: ChatMessage[];
  gaps: Set<number>;
  hasMoreBefore: boolean;
  hasMoreAfter: boolean;
}

/** The initial windowed request (everything but the chat id). Exactly one mode
 * is used: `{ riskOnly: true }` windows around risk findings, `{ query }`
 * windows around text-search matches. */
export interface WindowedRequest {
  riskOnly?: boolean;
  query?: string;
}

// compareMessages orders messages as the server does: by (created_at, seq).
// An imported message keeps its original timestamp, so a later seq can sit
// earlier in the transcript.
function compareMessages(a: ChatMessage, b: ChatMessage): number {
  return a.createdAt.getTime() - b.createdAt.getTime() || a.seq - b.seq;
}

// mergeSorted unions two message lists, dedupes by seq, and keeps transcript order.
function mergeSorted(a: ChatMessage[], b: ChatMessage[]): ChatMessage[] {
  const bySeq = new Map<number, ChatMessage>();
  for (const m of a) bySeq.set(m.seq, m);
  for (const m of b) bySeq.set(m.seq, m);
  return Array.from(bySeq.values()).sort(compareMessages);
}

// fillRun merges a run of messages loaded right after the message `anchorSeq`
// with no gap between them. A gap marker inside the run's range is dropped,
// since that range is now loaded. When the run stops short of the next loaded
// message, the gap that led to it moves to the run's end. A response that
// arrives after a search chunk already loaded past the run keeps the window's
// later edge.
export function fillRun(
  prev: WindowState,
  anchorSeq: number,
  run: ChatMessage[],
  runHasMore: boolean,
): WindowState {
  const messages = mergeSorted(prev.messages, run);
  const anchor = prev.messages.find((m) => m.seq === anchorSeq);
  const tail = prev.messages[prev.messages.length - 1];
  const runEnd = run[run.length - 1];
  if (!anchor || !tail) return { ...prev, messages };
  if (!runEnd) {
    const atTail = compareMessages(anchor, tail) >= 0;
    return {
      ...prev,
      messages,
      hasMoreAfter: atTail ? runHasMore : prev.hasMoreAfter,
    };
  }
  const nextIndex = prev.messages.findIndex(
    (m) => compareMessages(m, runEnd) > 0,
  );
  const beforeNext = nextIndex > 0 ? prev.messages[nextIndex - 1] : undefined;
  const gaps = new Set(prev.gaps);
  let gapReachesNext = false;
  for (const m of prev.messages) {
    const inRun =
      compareMessages(m, anchor) >= 0 && compareMessages(m, runEnd) < 0;
    if (inRun && gaps.delete(m.seq) && m === beforeNext) gapReachesNext = true;
  }
  if (gapReachesNext) gaps.add(runEnd.seq);
  return {
    ...prev,
    messages,
    gaps,
    hasMoreAfter:
      compareMessages(runEnd, tail) >= 0 ? runHasMore : prev.hasMoreAfter,
  };
}

// buildInitial seeds state from a windowed response: the flat windowed message
// list plus one gap marker per boundary between disjoint segments.
function buildInitial(chat: Chat, segments: RiskSegment[]): WindowState {
  const gaps = new Set<number>();
  for (let i = 0; i < segments.length - 1; i++) {
    gaps.add(segments[i]!.lastSeq);
  }
  return {
    messages: chat.messages,
    gaps,
    hasMoreBefore: segments[0]?.hasMoreBefore ?? false,
    hasMoreAfter: segments[segments.length - 1]?.hasMoreAfter ?? false,
  };
}

// mergeChunk folds one further search chunk into the window. Chunks arrive in
// conversation order and each one's windows may share messages with what is
// already loaded; a new window that starts past the loaded edge is separated
// from it by a gap, and so is every break between the chunk's own windows that
// lies past that edge. Ranges the user already expanded are left alone.
export function mergeChunk(prev: WindowState, chat: Chat): WindowState {
  const segments = chat.matchSegments ?? [];
  if (segments.length === 0) return prev;
  if (prev.messages.length === 0) return buildInitial(chat, segments);
  const edge = prev.messages[prev.messages.length - 1]!;
  const bySeq = new Map(chat.messages.map((m) => [m.seq, m]));
  // Segments name their ends by seq; their position is the message's.
  const pastEdge = (seq: number) => {
    const m = bySeq.get(seq);
    return m !== undefined && compareMessages(m, edge) > 0;
  };
  // A gap opens before each window that starts past the edge. It follows the
  // previous window, or the edge when that window ends inside what is loaded.
  const gaps = new Set(prev.gaps);
  if (pastEdge(segments[0]!.firstSeq)) gaps.add(edge.seq);
  for (let i = 0; i < segments.length - 1; i++) {
    if (!pastEdge(segments[i + 1]!.firstSeq)) continue;
    const before = segments[i]!.lastSeq;
    gaps.add(pastEdge(before) ? before : edge.seq);
  }
  const last = segments[segments.length - 1]!;
  return {
    messages: mergeSorted(prev.messages, chat.messages),
    gaps,
    hasMoreBefore: prev.hasMoreBefore,
    hasMoreAfter: pastEdge(last.lastSeq)
      ? last.hasMoreAfter
      : prev.hasMoreAfter,
  };
}

interface ScanProgress {
  scanning: boolean;
  scanned: number;
  total: number;
}

function scanProgressOf(chat: Chat): ScanProgress {
  return {
    scanning: chat.scanHasMore ?? false,
    scanned: chat.scannedMessages ?? 0,
    total: chat.totals?.total ?? 0,
  };
}

const IDLE_SCAN: ScanProgress = { scanning: false, scanned: 0, total: 0 };

// useWindowedTranscript loads a windowed slice of a chat plus surrounding
// context, then lets the user expand the edges and fill the gaps between
// disjoint windows. The mode is decided by `request`: `{ riskOnly: true }`
// windows around risk findings (segments in `risk_segments`), `{ query }`
// windows around text-search matches (segments in `match_segments`). The
// incremental expansion is identical for both modes: scrolling streams
// single pages at the edges, while the divider buttons load a full range
// (the whole gap / everything above or below) in one action.
export function useWindowedTranscript(
  chatId: string,
  enabled: boolean,
  request: WindowedRequest,
): WindowedTranscript {
  const client = useSdkClient();
  // Which response field carries the window segments depends on the mode. A
  // primitive (not a derived array) so it's a stable effect dependency.
  const riskOnly = request.riskOnly ?? false;
  const base = useLoadChat(
    { id: chatId, limit: WINDOW_INITIAL_LIMIT, ...request },
    undefined,
    {
      enabled,
      // Let 404s and 403s fall through to the panel's "Not found" /
      // "Permission denied" UI instead of throwing to the nearest error
      // boundary — both are anticipated outcomes of opening an arbitrary
      // chat_id, not unexpected failures.
      throwOnError: (error) =>
        !(
          error instanceof GramError &&
          (error.statusCode === 404 || error.statusCode === 403)
        ),
    },
  );

  const [state, setState] = useState<WindowState | null>(null);
  const [loadingKey, setLoadingKey] = useState<WindowLoadKey | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [scan, setScan] = useState<ScanProgress>(IDLE_SCAN);
  const [scanFailed, setScanFailed] = useState(false);
  const query = request.query;

  // A stable key for the active windowed request (chat + mode). A slow in-flight
  // page from a previous chat OR a previous query/risk request must not apply its
  // response into the now-current transcript, so each load captures this key and
  // drops its result/error if the key changed mid-flight.
  const requestKey = `${chatId}|${JSON.stringify(request)}`;
  const requestKeyRef = useRef(requestKey);
  requestKeyRef.current = requestKey;

  // Clear in-flight loading state when the request changes (chat switch or new
  // query). The previous request's in-flight load is guarded out of its own
  // finally (it checks requestKeyRef), so without this reset `loadingKey` could
  // stay stuck and permanently disable the incremental loads.
  useEffect(() => {
    setLoadingKey(null);
    setLoadError(false);
    setScanFailed(false);
  }, [requestKey]);

  // Re-seed whenever a fresh base response arrives (chat switch, query change,
  // or refetch). User expansions and any prior incremental-load error are reset.
  useEffect(() => {
    if (base.data) {
      const segments =
        (riskOnly ? base.data.riskSegments : base.data.matchSegments) ?? [];
      setState(buildInitial(base.data, segments));
      setLoadError(false);
    }
  }, [base.data, riskOnly]);

  // A chunked search: while the server reports more to scan, request the next
  // chunk and merge its matches in as they arrive. A new query, chat, or base
  // response stops the loop; its late responses are dropped.
  useEffect(() => {
    const first = base.data;
    if (!first || !query) {
      setScan(IDLE_SCAN);
      setScanFailed(false);
      return;
    }
    setScan(scanProgressOf(first));
    setScanFailed(false);
    if (!first.scanHasMore || !first.nextScanCursor) return;
    let cancelled = false;
    const startKey = requestKeyRef.current;
    const stale = () => cancelled || requestKeyRef.current !== startKey;
    void (async () => {
      let cursor: string | undefined = first.nextScanCursor;
      try {
        while (cursor && !stale()) {
          const chunk = await client.chat.load({
            id: chatId,
            query,
            generation: first.generation,
            scanCursor: cursor,
          });
          if (stale()) return;
          setState((prev) => (prev ? mergeChunk(prev, chunk) : prev));
          setScan(scanProgressOf(chunk));
          cursor = chunk.scanHasMore ? chunk.nextScanCursor : undefined;
        }
      } catch {
        if (stale()) return;
        setScanFailed(true);
        setScan((prev) => ({ ...prev, scanning: false }));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [base.data, query, client, chatId]);

  // Runs one incremental load: `run` fetches (one page or a whole range) and
  // returns the state update to apply. The result is ignored if the active
  // request changed mid-flight (chat switch or new query), and failures are
  // recorded so they surface via isError instead of silently no-opping.
  const runIncrementalLoad = useCallback(
    (
      key: WindowLoadKey,
      run: () => Promise<(prev: WindowState) => WindowState>,
    ) => {
      if (loadingKey) return;
      const startKey = requestKeyRef.current;
      setLoadingKey(key);
      void run()
        .then((apply) => {
          if (requestKeyRef.current !== startKey) return; // request changed
          setState((prev) => (prev ? apply(prev) : prev));
          // A successful retry clears an earlier context-load failure.
          setLoadError(false);
        })
        .catch(() => {
          if (requestKeyRef.current === startKey) setLoadError(true);
        })
        .finally(() => {
          if (requestKeyRef.current === startKey) setLoadingKey(null);
        });
    },
    [loadingKey],
  );

  const loadBefore = useCallback(() => {
    if (!state || !state.hasMoreBefore) return;
    const oldest = state.messages[0];
    if (!oldest) return;
    runIncrementalLoad("before", async () => {
      const page = await client.chat.load({
        id: chatId,
        beforeSeq: oldest.seq,
        limit: TRANSCRIPT_PAGE_SIZE,
      });
      return (prev) => ({
        ...prev,
        messages: mergeSorted(page.messages, prev.messages),
        hasMoreBefore: page.hasMoreBefore,
      });
    });
  }, [state, runIncrementalLoad, client, chatId]);

  const loadAfter = useCallback(() => {
    if (!state || !state.hasMoreAfter) return;
    const newest = state.messages[state.messages.length - 1];
    if (!newest) return;
    runIncrementalLoad("after", async () => {
      const page = await client.chat.load({
        id: chatId,
        afterSeq: newest.seq,
        limit: TRANSCRIPT_PAGE_SIZE,
      });
      return (prev) =>
        fillRun(prev, newest.seq, page.messages, page.hasMoreAfter);
    });
  }, [state, runIncrementalLoad, client, chatId]);

  const loadAllBefore = useCallback(() => {
    if (!state || !state.hasMoreBefore) return;
    const oldest = state.messages[0];
    if (!oldest) return;
    runIncrementalLoad("before", async () => {
      const collected: ChatMessage[] = [];
      let cursor = oldest.seq;
      let more = true;
      while (more) {
        const page = await client.chat.load({
          id: chatId,
          beforeSeq: cursor,
          limit: FULL_LOAD_PAGE_SIZE,
        });
        collected.push(...page.messages);
        // Pages arrive ascending; the first row is the new oldest edge.
        const pageOldest = page.messages[0];
        more = page.hasMoreBefore && !!pageOldest && pageOldest.seq !== cursor;
        cursor = pageOldest?.seq ?? cursor;
      }
      return (prev) => ({
        ...prev,
        messages: mergeSorted(collected, prev.messages),
        hasMoreBefore: false,
      });
    });
  }, [state, runIncrementalLoad, client, chatId]);

  const loadAllAfter = useCallback(() => {
    if (!state || !state.hasMoreAfter) return;
    const newest = state.messages[state.messages.length - 1];
    if (!newest) return;
    runIncrementalLoad("after", async () => {
      const collected: ChatMessage[] = [];
      let cursor = newest.seq;
      let more = true;
      while (more) {
        const page = await client.chat.load({
          id: chatId,
          afterSeq: cursor,
          limit: FULL_LOAD_PAGE_SIZE,
        });
        collected.push(...page.messages);
        const pageNewest = page.messages[page.messages.length - 1];
        more = page.hasMoreAfter && !!pageNewest && pageNewest.seq !== cursor;
        cursor = pageNewest?.seq ?? cursor;
      }
      return (prev) => fillRun(prev, newest.seq, collected, false);
    });
  }, [state, runIncrementalLoad, client, chatId]);

  // Loads the ENTIRE gap after `afterSeq`: pages forward until the walk
  // reaches the next already-loaded message, so one click closes the break.
  const loadGap = useCallback(
    (afterSeq: number) => {
      if (!state) return;
      // The message immediately after the gap (messages stay in transcript
      // order via mergeSorted).
      const gapIndex = state.messages.findIndex((m) => m.seq === afterSeq);
      const next = gapIndex === -1 ? undefined : state.messages[gapIndex + 1];
      runIncrementalLoad(`gap:${afterSeq}`, async () => {
        const collected: ChatMessage[] = [];
        let cursor = afterSeq;
        let more = true;
        let pageHasMore = false;
        while (more) {
          const page = await client.chat.load({
            id: chatId,
            afterSeq: cursor,
            limit: FULL_LOAD_PAGE_SIZE,
          });
          collected.push(...page.messages);
          pageHasMore = page.hasMoreAfter;
          const pageNewest = page.messages[page.messages.length - 1];
          const reachedNext =
            next !== undefined &&
            !!pageNewest &&
            compareMessages(pageNewest, next) >= 0;
          more =
            !reachedNext &&
            page.hasMoreAfter &&
            !!pageNewest &&
            pageNewest.seq !== cursor;
          cursor = pageNewest?.seq ?? cursor;
        }
        return (prev) => {
          const filled = fillRun(prev, afterSeq, collected, pageHasMore);
          const gaps = new Set(filled.gaps);
          gaps.delete(afterSeq);
          return { ...filled, gaps };
        };
      });
    },
    [state, runIncrementalLoad, client, chatId],
  );

  // Loads the chat's complete history in one action: full from-start walk
  // merged over the window, clearing every gap and both edges.
  const loadAll = useCallback(() => {
    if (!state) return;
    runIncrementalLoad("all", async () => {
      const all = await fetchFullTranscript(client, chatId);
      return (prev) => ({
        messages: mergeSorted(prev.messages, all),
        gaps: new Set<number>(),
        hasMoreBefore: false,
        hasMoreAfter: false,
      });
    });
  }, [state, runIncrementalLoad, client, chatId]);

  return {
    chat: base.data,
    messages: state?.messages ?? [],
    gaps: state?.gaps ?? new Set(),
    hasMoreBefore: state?.hasMoreBefore ?? false,
    hasMoreAfter: state?.hasMoreAfter ?? false,
    isForbidden:
      base.error instanceof GramError && base.error.statusCode === 403,
    loadBefore,
    loadAfter,
    loadAllBefore,
    loadAllAfter,
    loadGap,
    loadAll,
    loadingKey,
    isLoading: base.isLoading,
    isScanning: scan.scanning,
    scannedMessages: scan.scanned,
    totalMessages: scan.total,
    scanFailed,
    isError: base.isError || loadError || scanFailed,
  };
}
