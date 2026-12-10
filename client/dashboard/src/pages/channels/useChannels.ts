import { useOrganization, useProject } from "@/contexts/Auth";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";
import {
  channelsRequest,
  ChannelsRequestError,
  DEFAULT_LIMITS,
  type ChannelsConversationsPage,
  type ChannelsDelta,
  type ChannelsHistoryPage,
  type ChannelsLimits,
  type ChannelsSnapshot,
  type ChannelThread,
  type DashboardSession,
} from "./api";
import { dashboardSessionIn, type ReadMarks } from "./model";
import {
  emptyStore,
  historyOf,
  messageReducer,
  type MessageStore,
} from "./messages";

/**
 * How often new messages are read. Channels has no push transport in the
 * dashboard yet, so the viewer reconciles forward from a cursor: each read
 * carries what arrived since the last one, not the conversation archive.
 */
export const POLL_INTERVAL_MS = 5_000;
/** Presence, conversation list and preferences move far more slowly. */
export const SNAPSHOT_INTERVAL_MS = 10_000;
/** One screenful or so of past messages per request. */
export const HISTORY_PAGE_SIZE = 50;
/** Conversations read per request when the list runs past the snapshot. */
const CONVERSATION_PAGE_SIZE = 100;
/** The most a single catch-up read may carry; the server bounds it too. */
const DELTA_LIMIT = 200;
/** Long enough that a lost tab disappears on its own, short enough to notice. */
const LEASE_SECONDS = 300;
const HEARTBEAT_MS = 120_000;

interface ChannelsAction {
  operation: string;
  args?: Record<string, unknown>;
  /** Operations that speak as the viewer need their browser session first. */
  withSession?: boolean;
}

export interface ChannelsWorkspace {
  data: ChannelsSnapshot | undefined;
  /**
   * What the settings panel shows: the snapshot, or, when the snapshot is
   * unavailable, an administrator's message-free settings read. Channels can
   * then still be managed while its messages cannot be opened.
   */
  settings: ChannelsSnapshot | undefined;
  /**
   * The last settled snapshot failed with 503: messages cannot be opened
   * right now, which is not the same as lacking access.
   */
  messagesUnavailable: boolean;
  /** Messages the viewer has loaded, and how far back each conversation goes. */
  store: MessageStore;
  /** Sizes the server enforces, so the composer never invents its own. */
  limits: ChannelsLimits;
  /** True only before the first snapshot arrives, so refreshes stay quiet. */
  isLoading: boolean;
  isRefreshing: boolean;
  /** Set when a 401/403 means cached content must stop being shown. */
  accessDenied: boolean;
  error: Error | null;
  /** Reads are failing, but what is on screen is still worth showing. */
  reconnecting: boolean;
  /** When the last successful read landed, so staleness can be honest. */
  lastReadAt: number | undefined;
  isActing: boolean;
  /** The current error came from an action, not from reading. */
  actionFailed: boolean;
  canAdmin: boolean;
  canParticipate: boolean;
  sessionInstanceId: string | undefined;
  /** Runs an operation. Resolves to undefined on failure; `error` carries it. */
  run: (action: ChannelsAction) => Promise<unknown>;
  refresh: () => void;
  /** Loads a conversation's newest page the first time it is opened. */
  openConversation: (threadId: string) => void;
  /** Loads the page above what is held, and retries a failed one. */
  loadOlder: (threadId: string) => void;
  /** Whether the project has conversations beyond the ones listed. */
  moreConversations: {
    hasMore: boolean;
    loading: boolean;
    error?: string;
  };
  /** Reads the next page of conversations, and retries a failed one. */
  loadMoreConversations: () => void;
}

/** Conversations read beyond the snapshot's first page. */
interface ConversationPages {
  threads: Record<string, ChannelThread>;
  /** Where the next page starts. Undefined once the list is exhausted. */
  nextAfter?: string;
  /** Undefined until a page has been read; the snapshot answers until then. */
  hasMore?: boolean;
  loading: boolean;
  error?: string;
}

const NO_PAGES: ConversationPages = { threads: {}, loading: false };

function isSnapshot(result: unknown): result is ChannelsSnapshot {
  return (
    typeof result === "object" &&
    result !== null &&
    "viewer" in result &&
    "threads" in result &&
    "messages" in result
  );
}

/** The settings read's result when the viewer may not administer Channels. */
const SETTINGS_REFUSED = "refused";

function revoked(error: unknown): boolean {
  return (
    error instanceof ChannelsRequestError &&
    (error.status === 401 || error.status === 403)
  );
}

/** Retain configuration but never protected content in a denied cache entry. */
function withoutContent(cached: ChannelsSnapshot): ChannelsSnapshot {
  return {
    ...cached,
    instances: {},
    participants: {},
    threads: {},
    messages: [],
    grants: undefined,
    preferences: { followed: [], muted: [] },
    threadsHasMore: false,
    threadsNextAfter: undefined,
    viewer: { ...cached.viewer, canConnect: false, canReadAll: false },
  };
}

/**
 * The Channels data layer: a bounded snapshot for discovery, a cursor-based
 * read for what arrives, per-conversation history for the past, one action
 * path, and the browser session the viewer speaks through — created or
 * reclaimed on demand rather than as a step the person has to take.
 */
export function useChannelsWorkspace(
  organizationId: string,
  userId: string,
): ChannelsWorkspace {
  const organization = useOrganization();
  const project = useProject();
  const target = useMemo(
    () => ({ organizationSlug: organization.slug, projectSlug: project.slug }),
    [organization.slug, project.slug],
  );
  const queryClient = useQueryClient();
  const scopeKey = useMemo(
    () => ["channels", organizationId, userId, project.id],
    [organizationId, userId, project.id],
  );
  const queryKey = scopeKey;
  const settingsKey = useMemo(() => [...scopeKey, "settings"], [scopeKey]);

  const [store, dispatch] = useReducer(messageReducer, emptyStore);
  const [pages, setPages] = useState<ConversationPages>(NO_PAGES);
  const [readError, setReadError] = useState<Error | null>(null);
  const [lastReadAt, setLastReadAt] = useState<number>();
  // Requests begun before an access/retention boundary cannot repopulate it.
  const generation = useRef(0);
  // Administrative outcomes outlive read resets: a change or its refusal
  // stays in force until sign-out, denial or another project, not until the
  // next board reset.
  const authorization = useRef(0);
  // Settings refusals so far: a settings read begun before the latest one
  // cannot publish its result over it.
  const settingsRefusals = useRef(0);
  // Invalidate before useQuery can begin reads for a newly selected project.
  const identity = JSON.stringify(queryKey);
  const activeIdentity = useRef(identity);
  if (activeIdentity.current !== identity) {
    generation.current++;
    authorization.current++;
    activeIdentity.current = identity;
  }
  useEffect(
    () => () => {
      void queryClient.cancelQueries({ queryKey, exact: true });
      queryClient.removeQueries({ queryKey, exact: true });
    },
    [queryClient, queryKey],
  );
  const [readEpoch, setReadEpoch] = useState(0);
  // Set by a snapshot that cannot open messages and cleared only by one that
  // succeeds, so neither a retry in flight nor a different failure switches
  // the page back to a board read under earlier access.
  const [messagesUnavailable, setMessagesUnavailable] = useState(false);
  const denied = useRef(false);
  const loading = useRef(new Map<string, number>());
  const readingConversations = useRef<number | undefined>(undefined);
  const invalidateGeneration = useCallback(() => {
    generation.current++;
    authorization.current++;
  }, []);
  useEffect(() => {
    setReadEpoch(generation.current);
    return invalidateGeneration;
  }, [invalidateGeneration]);
  const resetReads = useCallback(() => {
    generation.current++;
    setReadEpoch(generation.current);
    loading.current.clear();
    readingConversations.current = undefined;
    dispatch({ type: "forget" });
    setPages(NO_PAGES);
  }, []);
  const denyAccess = useCallback(
    (failure: Error) => {
      denied.current = true;
      authorization.current++;
      settingsRefusals.current++;
      resetReads();
      setReadError(failure);
      // Cancel before replacing: even a transport which ignores AbortSignal must
      // not commit an older successful snapshot after this authorization failure.
      void queryClient.cancelQueries({ queryKey: scopeKey });
      queryClient.setQueryData<ChannelsSnapshot>(queryKey, (cached) =>
        cached ? withoutContent(cached) : undefined,
      );
      // Settings read before the denial are not shown again until a settings
      // read made after it succeeds.
      queryClient.setQueryData(settingsKey, SETTINGS_REFUSED);
    },
    [queryClient, scopeKey, queryKey, settingsKey, resetReads],
  );
  // A refused administrative change withdraws administration alone: the
  // viewer may still read, and the next snapshot says what access remains.
  const withholdAdministration = useCallback(() => {
    settingsRefusals.current++;
    queryClient.setQueryData(settingsKey, SETTINGS_REFUSED);
    queryClient.setQueryData<ChannelsSnapshot>(queryKey, (cached) =>
      cached
        ? {
            ...cached,
            grants: undefined,
            viewer: { ...cached.viewer, canAdmin: false },
          }
        : undefined,
    );
    void queryClient.invalidateQueries({ queryKey, exact: true });
  }, [queryClient, queryKey, settingsKey]);
  const acceptSnapshot = useCallback(
    (next: ChannelsSnapshot) => {
      const previous = queryClient.getQueryData<ChannelsSnapshot>(queryKey);
      if (
        previous &&
        ((previous.viewer.canReadAll && !next.viewer.canReadAll) ||
          (previous.enabled && !next.enabled) ||
          (previous.viewer.canConnect && !next.viewer.canConnect))
      ) {
        resetReads();
      }
      return next;
    },
    [queryClient, queryKey, resetReads],
  );
  const snapshot = useQuery({
    queryKey,
    enabled: !revoked(readError),
    queryFn: async ({ signal }) => {
      const started = generation.current;
      try {
        const next = await channelsRequest<ChannelsSnapshot>(
          target,
          undefined,
          undefined,
          signal,
        );
        if (started !== generation.current || signal.aborted)
          return queryClient.getQueryData<ChannelsSnapshot>(queryKey)!;
        setMessagesUnavailable(false);
        return acceptSnapshot(next);
      } catch (failure) {
        if (started === generation.current) {
          if (revoked(failure)) denyAccess(failure as Error);
          // Only a snapshot that succeeds ends an outage: any other failure
          // leaves the page as it was, settings fallback included.
          const outage =
            failure instanceof ChannelsRequestError && failure.status === 503;
          // The failed snapshot may have carried reduced access, so nothing
          // read under the access held before it stays on the page.
          if (outage) {
            setMessagesUnavailable(true);
            resetReads();
            queryClient.setQueryData<ChannelsSnapshot>(queryKey, (cached) =>
              cached ? withoutContent(cached) : undefined,
            );
          }
        }
        throw failure;
      }
    },
    refetchInterval: SNAPSHOT_INTERVAL_MS,
    staleTime: SNAPSHOT_INTERVAL_MS,
    throwOnError: false,
    retry: false,
  });

  // Revocation can be discovered by whichever read happens to run first, so
  // either one closes the page down.
  const accessDenied = revoked(snapshot.error) || revoked(readError);
  // A transient refresh failure can use cached data; revoked access cannot.
  // While messages cannot be opened, the current access is unknown, so the
  // page shows the outage rather than a board read under older access.
  const current =
    accessDenied || messagesUnavailable ? undefined : snapshot.data;
  // Channels being off, or the viewer's own access withheld, leaves only
  // configuration to show: nothing read before that point stays on screen.
  const restricted =
    current !== undefined && !(current.enabled && current.viewer.canConnect);
  const withheld = accessDenied || restricted || messagesUnavailable;
  // The snapshot carries the most recently active conversations; pages read
  // past it fill in the rest. The snapshot's own copy of a conversation is
  // the fresher one, so it wins.
  //
  // This composition is load-bearing, not a convenience. Paging walks a keyset
  // over last activity, which moves: a conversation that receives a message
  // mid-walk jumps ahead of the cursor, and no later page will carry it. The
  // snapshot's first page is what brings it back. Trusting the pages alone
  // would lose exactly the conversations that just became interesting.
  const data = useMemo(() => {
    if (!current || restricted || Object.keys(pages.threads).length === 0)
      return current;
    return { ...current, threads: { ...pages.threads, ...current.threads } };
  }, [current, restricted, pages.threads]);
  // A 503 snapshot can mean the organization's message key is unusable while
  // configuration is still readable. Settings then come from a read that
  // opens no message bodies, even when an older snapshot is still cached, so
  // the panel shows access as it stands now. The read is refused unless the
  // viewer administers Channels: a 403 hides settings without counting as a
  // loss of Channels access, while a 401 is a sign-out like any other.
  const settingsFallbackActive = messagesUnavailable && !accessDenied;
  // Access a settings response reports as reduced is applied to the cached
  // board at once, as a full snapshot would: the full snapshot may keep
  // failing and never deliver the reduction itself.
  const applySettingsAccess = useCallback(
    (next: ChannelsSnapshot) => {
      const board = queryClient.getQueryData<ChannelsSnapshot>(queryKey);
      if (
        !board ||
        !(
          (board.viewer.canReadAll && !next.viewer.canReadAll) ||
          (board.enabled && !next.enabled) ||
          (board.viewer.canConnect && !next.viewer.canConnect)
        )
      )
        return;
      resetReads();
      void queryClient.cancelQueries({ queryKey, exact: true });
      // Only narrow: an answer older than the board cannot restore access
      // the board has already lost.
      queryClient.setQueryData<ChannelsSnapshot>(queryKey, {
        ...withoutContent(board),
        enabled: board.enabled && next.enabled,
        viewer: {
          ...board.viewer,
          canConnect: board.viewer.canConnect && next.viewer.canConnect,
          canReadAll: board.viewer.canReadAll && next.viewer.canReadAll,
          canAdmin: board.viewer.canAdmin && next.viewer.canAdmin,
        },
      });
    },
    [queryClient, queryKey, resetReads],
  );
  // A refusal is stored as the settings read's result rather than its error,
  // so it belongs to this viewer and project, outlives a remount, and only a
  // later successful read replaces it; a transient failure cannot.
  const settingsFallback = useQuery<ChannelsSnapshot | typeof SETTINGS_REFUSED>(
    {
      queryKey: settingsKey,
      enabled: settingsFallbackActive,
      queryFn: async ({ signal }) => {
        const startedFor = activeIdentity.current;
        const refusals = settingsRefusals.current;
        try {
          const next = await channelsRequest<ChannelsSnapshot>(
            target,
            "channels_settings",
            {},
            signal,
          );
          if (startedFor === activeIdentity.current) applySettingsAccess(next);
          // Settings were refused while this read was in flight: only a read
          // begun after the refusal may show them again.
          if (refusals !== settingsRefusals.current) return SETTINGS_REFUSED;
          return next;
        } catch (failure) {
          if (!revoked(failure)) throw failure;
          if (
            startedFor === activeIdentity.current &&
            failure instanceof ChannelsRequestError &&
            failure.status === 401
          )
            denyAccess(failure);
          return SETTINGS_REFUSED;
        }
      },
      refetchInterval: SNAPSHOT_INTERVAL_MS,
      staleTime: SNAPSHOT_INTERVAL_MS,
      throwOnError: false,
      retry: false,
    },
  );
  const settings = !settingsFallbackActive
    ? data
    : settingsFallback.data === SETTINGS_REFUSED
      ? undefined
      : (settingsFallback.data ?? data);
  const limits = useMemo(
    () => ({ ...DEFAULT_LIMITS, ...snapshot.data?.limits }),
    [snapshot.data?.limits],
  );

  // Messages are only ever read, so folding the snapshot's tail in is a
  // reconciliation: it heals a gap the cursor reads missed, and costs nothing
  // when there is none.
  useEffect(() => {
    if (snapshot.data && !withheld)
      dispatch({ type: "snapshot", snapshot: snapshot.data });
  }, [snapshot.data, withheld]);

  useEffect(() => {
    if (withheld) {
      dispatch({ type: "forget" });
      setPages(NO_PAGES);
    }
  }, [withheld]);

  // The snapshot now carries every conversation, so pages read when it did
  // not would only keep conversations alive after they stopped existing.
  const snapshotIsComplete = snapshot.data?.threadsHasMore === false;
  useEffect(() => {
    if (snapshotIsComplete) setPages(NO_PAGES);
  }, [snapshotIsComplete]);

  // When the snapshot's first page ends somewhere new, a conversation can sit
  // between that boundary and the pages already read. Walking again from the
  // snapshot's boundary brings it back; the pages already held stay listed.
  const snapshotBoundary = snapshot.data?.threadsNextAfter;
  const lastBoundary = useRef(snapshotBoundary);
  useEffect(() => {
    if (lastBoundary.current === snapshotBoundary) return;
    lastBoundary.current = snapshotBoundary;
    setPages((held) =>
      held === NO_PAGES
        ? held
        : {
            ...held,
            nextAfter: undefined,
            hasMore: undefined,
            error: undefined,
          },
    );
  }, [snapshotBoundary]);

  const cursor = useRef(0);
  useEffect(() => {
    cursor.current = store.readCursor ?? store.cursor;
  }, [store.cursor, store.readCursor]);

  const refetchSnapshot = snapshot.refetch;
  const live = current !== undefined && !restricted;
  // The retention floor the last stale read reported. Reacting to the same
  // floor twice cannot produce a different answer, and a snapshot and a read
  // that disagree about it would otherwise chase each other.
  const reportedFloor = useRef<number | undefined>(undefined);

  // Reading forward from a cursor, rather than re-reading the archive, is what
  // keeps this bounded as an project's history grows. A read that reports
  // more already waiting is followed at once so catch-up is not paced behind
  // the poll interval.
  useEffect(() => {
    if (!live) return;
    let stopped = false;
    let timer = 0;
    // `read` returns a promise, so every schedule discards it explicitly.
    const later = (delay: number) => {
      timer = window.setTimeout(() => void read(), delay);
    };
    const read = async () => {
      if (denied.current) return;
      if (document.hidden) {
        later(POLL_INTERVAL_MS);
        return;
      }
      const started = generation.current;
      try {
        const page = await channelsRequest<ChannelsDelta>(
          target,
          "channels_read",
          { cursor: cursor.current, limit: DELTA_LIMIT },
        );
        if (stopped) return;
        if (started !== generation.current) {
          later(POLL_INTERVAL_MS);
          return;
        }
        if (page.stale) resetReads();
        dispatch({
          type: "delta",
          delta: {
            messages: page.messages ?? [],
            cursor: page.cursor ?? cursor.current,
            hasMore: page.hasMore,
            stale: page.stale,
          },
        });
        // The cursor fell below retention: what is held may no longer exist,
        // so the snapshot has to re-establish the floor. Asking again for a
        // floor already asked about would only repeat the exchange.
        if (page.stale && reportedFloor.current !== page.cursor) {
          reportedFloor.current = page.cursor;
          void refetchSnapshot();
        }
        if (!page.stale) reportedFloor.current = undefined;
        setReadError(null);
        setLastReadAt(Date.now());
        // "More is waiting" is only worth chasing if the cursor moved, and a
        // stale response is a reset rather than a backlog. Either read at
        // once would otherwise be a tight loop.
        const advanced = (page.cursor ?? 0) > cursor.current;
        later(page.hasMore && advanced && !page.stale ? 0 : POLL_INTERVAL_MS);
      } catch (failure) {
        if (stopped) return;
        if (started === generation.current) {
          if (revoked(failure)) denyAccess(failure as Error);
          else setReadError(failure as Error);
        }
        later(POLL_INTERVAL_MS);
      }
    };
    const catchUp = () => {
      if (document.hidden) return;
      window.clearTimeout(timer);
      later(0);
    };
    document.addEventListener("visibilitychange", catchUp);
    later(POLL_INTERVAL_MS);
    return () => {
      stopped = true;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", catchUp);
    };
  }, [target, live, refetchSnapshot, resetReads, denyAccess]);

  // One history request per conversation at a time: scrolling to the top
  // while a page is still arriving must not ask for the same page twice.
  const loadPage = useCallback(
    async (threadId: string, before?: number, asked = true) => {
      if (
        readEpoch !== generation.current ||
        denied.current ||
        loading.current.has(threadId)
      )
        return;
      const started = generation.current;
      loading.current.set(threadId, started);
      dispatch({ type: "loadingOlder", threadId });
      try {
        const page = await channelsRequest<ChannelsHistoryPage>(
          target,
          "channels_history",
          {
            threadId,
            limit: HISTORY_PAGE_SIZE,
            ...(before === undefined ? {} : { before }),
          },
        );
        if (started !== generation.current) return;
        dispatch({
          type: "olderPage",
          threadId,
          page: { ...page, messages: page.messages ?? [] },
        });
      } catch (failure) {
        if (started !== generation.current) return;
        if (revoked(failure)) denyAccess(failure as Error);
        // Opening a conversation reconciles its history in the background,
        // and the tail is already on screen. Only a page the viewer asked for
        // is worth reporting; the rest leaves the offer to load it in place.
        dispatch({
          type: "olderFailed",
          threadId,
          ...(asked ? { error: (failure as Error).message } : {}),
        });
      } finally {
        if (loading.current.get(threadId) === started)
          loading.current.delete(threadId);
      }
    },
    [target, denyAccess, readEpoch],
  );

  // Effects and scroll handlers call these on every render and every scroll
  // event, so they read the live store from a ref rather than closing over it.
  const held = useRef(store);
  useEffect(() => {
    held.current = store;
  }, [store]);

  const openConversation = useCallback(
    (threadId: string) => {
      if (!threadId) return;
      const history = historyOf(held.current, threadId);
      // `undefined` means this conversation has never been asked about: the
      // snapshot's tail is a summary, not a complete conversation.
      if (history.hasMore !== undefined || history.loading) return;
      void loadPage(threadId, undefined, false);
    },
    [loadPage],
  );

  const loadOlder = useCallback(
    (threadId: string) => {
      if (!threadId) return;
      const history = historyOf(held.current, threadId);
      if (history.loading || history.removedByRetention) return;
      if (history.hasMore === undefined) {
        void loadPage(threadId);
        return;
      }
      if (!history.hasMore || history.nextBefore === undefined) return;
      void loadPage(threadId, history.nextBefore);
    },
    [loadPage],
  );

  const nextAfter = pages.nextAfter ?? current?.threadsNextAfter;
  // The in-flight guard is a ref, not the rendered `loading`: a state updater
  // may be called more than once for one update, and a request is not
  // something that may happen twice.
  const loadMoreConversations = useCallback(() => {
    if (
      denied.current ||
      !nextAfter ||
      readingConversations.current !== undefined
    )
      return;
    const started = generation.current;
    readingConversations.current = started;
    setPages((held) => ({ ...held, loading: true, error: undefined }));
    void channelsRequest<ChannelsConversationsPage>(
      target,
      "channels_conversations",
      { after: nextAfter, limit: CONVERSATION_PAGE_SIZE },
    )
      .then((page) => {
        if (started !== generation.current) return;
        setPages((held) => ({
          threads: { ...held.threads, ...page.threads },
          nextAfter: page.hasMore ? page.nextAfter : undefined,
          hasMore: page.hasMore,
          loading: false,
        }));
      })
      .catch((failure: Error) => {
        if (started !== generation.current) return;
        if (revoked(failure)) denyAccess(failure);
        setPages((held) => ({
          ...held,
          loading: false,
          error: failure.message,
        }));
      })
      .finally(() => {
        if (readingConversations.current === started)
          readingConversations.current = undefined;
      });
  }, [target, nextAfter, denyAccess]);

  // The session the server last handed back, with the lease it came with.
  // The polled snapshot is the real source of truth; this covers the gap
  // before the next poll lands, which is several sends wide.
  const [opened, setOpened] = useState<{ id: string; expiresAt: number }>();
  // Only a session the project can still see is safe to speak through:
  // an abandoned lease has to be reclaimed before it can post again. A lease
  // the server just issued counts until it runs out.
  const sessionAt = useCallback(
    (now: number) => {
      const liveSessionId = dashboardSessionIn(data, userId, now)?.id;
      const heldSessionId =
        opened && opened.expiresAt > now ? opened.id : undefined;
      return liveSessionId ?? heldSessionId;
    },
    [data, userId, opened],
  );
  const sessionInstanceId = sessionAt(Date.now());
  // A background tab can sit idle past its lease without rendering again, so
  // a send checks the lease when it happens, not when the page last drew.
  const currentSession = useRef(sessionAt);
  useEffect(() => {
    currentSession.current = sessionAt;
  }, [sessionAt]);

  // Simultaneous sends, or a send racing a reload, must not each open a
  // session. One request is in flight at a time; the server itself reclaims.
  const opening = useRef<Promise<string> | null>(null);
  const ensureSession = useCallback(() => {
    if (opening.current) return opening.current;
    const started = generation.current;
    const pending = channelsRequest<DashboardSession>(
      target,
      "channels_dashboard_session",
      { leaseSeconds: LEASE_SECONDS },
    )
      .then((session) => {
        if (started !== generation.current)
          throw new Error("Channels project changed");
        setOpened({
          id: session.instanceId,
          expiresAt: Date.parse(session.expiresAt),
        });
        return session.instanceId;
      })
      .finally(() => {
        if (opening.current === pending) opening.current = null;
      });
    opening.current = pending;
    return pending;
  }, [target]);

  const action = useMutation({
    onMutate: () => authorization.current,
    mutationFn: async ({ operation, args, withSession }: ChannelsAction) => {
      const started = authorization.current;
      const speaker = withSession
        ? {
            instanceId:
              currentSession.current(Date.now()) ?? (await ensureSession()),
          }
        : undefined;
      if (started !== authorization.current)
        throw new Error("Channels project changed");
      return channelsRequest<unknown>(target, operation, {
        ...speaker,
        ...args,
      });
    },
    throwOnError: false,
    retry: false,
    onError: (failure, { operation }, started) => {
      if (started !== authorization.current) return;
      if (
        operation === "channels_admin" &&
        failure instanceof ChannelsRequestError &&
        failure.status === 403
      )
        return withholdAdministration();
      if (revoked(failure)) denyAccess(failure);
    },
    onSuccess: (result, { operation }, started) => {
      if (started !== authorization.current) return;
      // An administrative change answers with the message-free settings view
      // as it stands after the change, so a saved change is acknowledged even
      // when messages cannot be opened. The answer may only narrow the board's
      // access at once: it can arrive after a newer snapshot, so anything it
      // would widen waits for the refresh that follows.
      if (operation === "channels_admin" && isSnapshot(result)) {
        applySettingsAccess(result);
        // The exceptions shown before the change are out of date, so none
        // are shown until a read made after it returns them.
        queryClient.setQueryData<ChannelsSnapshot>(queryKey, (cached) =>
          cached ? { ...cached, grants: undefined } : undefined,
        );
        queryClient.setQueryData<ChannelsSnapshot | typeof SETTINGS_REFUSED>(
          settingsKey,
          (cached) =>
            cached && cached !== SETTINGS_REFUSED
              ? { ...cached, grants: undefined }
              : cached,
        );
      }
      return queryClient.invalidateQueries({ queryKey });
    },
  });

  // Renewing the lease keeps the viewer visible to the project while they
  // read. A failure here is not worth reporting: the next poll will show it.
  useEffect(() => {
    if (!sessionInstanceId || !live) return;
    const renew = () => {
      if (document.hidden) return;
      void channelsRequest(target, "channels_presence", {
        instanceId: sessionInstanceId,
        leaseSeconds: LEASE_SECONDS,
      }).catch(() => {});
    };
    const timer = window.setInterval(renew, HEARTBEAT_MS);
    return () => window.clearInterval(timer);
  }, [sessionInstanceId, live, target]);

  // Reset during render: no frame may show another project’s private history.
  // The page also keys the board so its drafts/settings are discarded.
  const [heldIdentity, setHeldIdentity] = useState(identity);
  if (heldIdentity !== identity) {
    setHeldIdentity(identity);
    setReadEpoch(generation.current);
    denied.current = false;
    loading.current.clear();
    readingConversations.current = undefined;
    dispatch({ type: "forget" });
    setPages(NO_PAGES);
    setReadError(null);
    setLastReadAt(undefined);
    setMessagesUnavailable(false);
    setOpened(undefined);
    opening.current = null;
    currentSession.current = () => undefined;
    action.reset();
  }

  return {
    data,
    settings,
    messagesUnavailable: messagesUnavailable && !accessDenied,
    store: withheld ? emptyStore : store,
    limits,
    isLoading: snapshot.isPending && !data && !accessDenied,
    isRefreshing: snapshot.isFetching,
    accessDenied,
    // The read that discovered revocation is the one that can explain it, so
    // it stays reportable even though its content is withheld.
    error: action.error ?? snapshot.error ?? readError,
    reconnecting: !accessDenied && (readError !== null || snapshot.isError),
    lastReadAt,
    isActing: action.isPending,
    actionFailed: action.error !== null,
    canAdmin: settings?.viewer.canAdmin === true,
    canParticipate: live,
    sessionInstanceId,
    run: async (next) => {
      try {
        return await action.mutateAsync(
          next.operation === "channels_admin"
            ? { ...next, args: { ...next.args, settingsOnly: true } }
            : next,
        );
      } catch {
        // Failures are reported inline through `error`, and a failed send must
        // leave the composer's draft alone, so callers branch on the result.
        return undefined;
      }
    },
    refresh: () => {
      denied.current = false;
      setReadError(null);
      void snapshot.refetch();
    },
    openConversation,
    loadOlder,
    moreConversations: {
      hasMore: (pages.hasMore ?? current?.threadsHasMore ?? false) === true,
      loading: pages.loading,
      error: pages.error,
    },
    loadMoreConversations,
  };
}

/**
 * Remembers how far the viewer has read in each conversation so returning to
 * the page shows what moved while they were away.
 */
export function useReadMarks(
  storageKey: string,
): [ReadMarks, (threadId: string, messageId: number) => void] {
  const [marks, setMarks] = useState<ReadMarks>(() => {
    try {
      const stored: unknown = JSON.parse(
        localStorage.getItem(storageKey) ?? "{}",
      );
      if (stored && typeof stored === "object") return stored as ReadMarks;
    } catch {
      /* Storage can be unavailable in a restricted browser. */
    }
    return {};
  });

  const markRead = useCallback(
    (threadId: string, messageId: number) => {
      setMarks((current) => {
        if ((current[threadId] ?? 0) >= messageId) return current;
        const next = { ...current, [threadId]: messageId };
        try {
          localStorage.setItem(storageKey, JSON.stringify(next));
        } catch {
          /* Read state is a convenience, not data worth failing over. */
        }
        return next;
      });
    },
    [storageKey],
  );

  return [marks, markRead];
}

/** Remembers that a person put the setup away, per project and account. */
export function useSetupHidden(storageKey: string): [boolean, () => void] {
  const [hidden, setHidden] = useState(() => {
    try {
      return localStorage.getItem(storageKey) === "1";
    } catch {
      return false;
    }
  });
  const hide = useCallback(() => {
    setHidden(true);
    try {
      localStorage.setItem(storageKey, "1");
    } catch {
      /* Hiding the checklist is a convenience, not data worth failing over. */
    }
  }, [storageKey]);
  return [hidden, hide];
}
