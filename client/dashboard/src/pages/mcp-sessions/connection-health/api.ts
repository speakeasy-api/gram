import { useProject, useSession } from "@/contexts/Auth";
import { nextScheduleBoundaryDelay } from "@/components/killswitch/killswitch-view-model";
import { useKillswitchAccess } from "@/hooks/useKillswitchAccess";
import { useRBACScopeOverride } from "@/hooks/useRBACScopeOverride";
import { isExpectedAPIError } from "@/lib/errors";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useGramContext } from "@gram/client/react-query/_context.js";
import { useKillswitches } from "@gram/client/react-query/killswitches.js";
import {
  keepPreviousData,
  useInfiniteQuery,
  useQuery,
  type InfiniteData,
  type QueryClient,
  type UseInfiniteQueryResult,
  type UseQueryResult,
} from "@tanstack/react-query";
import { useState } from "react";
import { markConnectionHealthServed } from "./flag";
import { presetWindow } from "./filters";
import * as sdk from "./sdk";
import type {
  ActiveKillswitch,
  AttemptCountsResponse,
  AttemptDetail,
  AttemptFilters,
  DeniedClientsResponse,
  GetAttemptResponse,
  GetSuspectedProblemResponse,
  ListAttemptsResponse,
  ListProjectSuspectedProblemsResponse,
  ListSuspectedProblemsResponse,
  SessionActivityResponse,
  ProblemPart,
  SignInSummaryResponse,
  StepGroup,
  SummaryBucket,
} from "./types";

export const connectionHealthNow = (): Date => new Date();

/** A clock read again when `key` (the chosen range) changes or on `refresh`. */
export function useRangeClock(key: string): [Date, () => void] {
  const [clock, setClock] = useState(() => ({
    key,
    now: connectionHealthNow(),
  }));
  if (clock.key !== key) setClock({ key, now: connectionHealthNow() });
  return [clock.now, () => setClock({ key, now: connectionHealthNow() })];
}

/** A resolved window, as every range read takes it. */
export interface Window {
  from: string;
  to: string;
}

interface Scope {
  providerId: string;
  serverId?: string;
}

export const CONNECTION_HEALTH_QUERY_ROOT = "mcpConnectionHealth";
const ROOT = CONNECTION_HEALTH_QUERY_ROOT;

function useClient() {
  const client = useGramContext();
  const project = useProject();
  const { user, organization } = useSession();
  // A read the server answered proves health is on for this organization.
  const served = <T>(read: Promise<T>): Promise<T> =>
    read.then((result) => {
      markConnectionHealthServed(user.id, organization.id);
      return result;
    });
  return { client, gramProject: project.slug, projectId: project.id, served };
}

// A 4xx (flag off, bad range) will not change on retry.
const retry = (failures: number, error: Error) =>
  failures < 2 && !isExpectedAPIError(error);

export function useConnectionAttempts(
  scope: Scope,
  window: Window,
  filters: AttemptFilters,
  options: { limit?: number; enabled?: boolean } = {},
): UseInfiniteQueryResult<InfiniteData<ListAttemptsResponse>> {
  const { client, gramProject, projectId, served } = useClient();
  return useInfiniteQuery({
    queryKey: [
      ROOT,
      projectId,
      "listAttempts",
      scope,
      window,
      filters,
      options.limit,
    ],
    queryFn: ({ pageParam }) =>
      served(
        sdk.listAttempts(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          ...window,
          filters,
          cursor: pageParam,
          limit: options.limit,
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.nextCursor,
    placeholderData: keepPreviousData,
    enabled: options.enabled ?? true,
    retry,
    throwOnError: false,
  });
}

export function useAttemptCounts(
  scope: Scope,
  window: Window,
  filters: AttemptFilters,
  options: { enabled?: boolean } = {},
): UseQueryResult<AttemptCountsResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "getAttemptCounts", scope, window, filters],
    queryFn: () =>
      served(
        sdk.getAttemptCounts(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          ...window,
          filters,
        }),
      ),
    placeholderData: keepPreviousData,
    enabled: options.enabled ?? true,
    retry,
    throwOnError: false,
  });
}

function useAttempt(
  reference: string | null,
): UseQueryResult<GetAttemptResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "getAttempt", reference],
    queryFn: () => served(sdk.getAttempt(client, gramProject, reference ?? "")),
    enabled: !!reference,
    retry,
    throwOnError: false,
  });
}

export function useSignInSummary(
  scope: Scope,
  window: Window,
  bucket?: SummaryBucket,
  steps?: readonly StepGroup[],
): UseQueryResult<SignInSummaryResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [
      ROOT,
      projectId,
      "getSignInSummary",
      scope,
      window,
      bucket,
      steps,
    ],
    queryFn: () =>
      served(
        sdk.getSignInSummary(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          ...window,
          bucket,
          steps,
        }),
      ),
    retry,
    throwOnError: false,
  });
}

export function useSessionActivity(
  providerId: string,
  window: Window,
  options: { enabled?: boolean } = {},
): UseQueryResult<SessionActivityResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "getSessionActivity", providerId, window],
    queryFn: () =>
      served(
        sdk.getSessionActivity(client, gramProject, {
          userSessionIssuerId: providerId,
          ...window,
        }),
      ),
    enabled: options.enabled ?? true,
    retry,
    throwOnError: false,
  });
}

/** The provider's live session count and 30-day average; the API ignores the range for both. */
export function useSessionSummary(
  providerId: string,
  options: { enabled?: boolean; staleTime?: number } = {},
): UseQueryResult<SessionActivityResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "sessionSummary", providerId],
    queryFn: () =>
      served(
        sdk.getSessionActivity(client, gramProject, {
          userSessionIssuerId: providerId,
          ...presetWindow("1d", connectionHealthNow()),
        }),
      ),
    enabled: options.enabled ?? true,
    staleTime: options.staleTime,
    retry,
    throwOnError: false,
  });
}

export function useDeniedClients(
  scope: Scope,
  window: Window,
): UseQueryResult<DeniedClientsResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "listDeniedClients", scope, window],
    queryFn: () =>
      served(
        sdk.listDeniedClients(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          ...window,
        }),
      ),
    retry,
    throwOnError: false,
  });
}

/**
 * Whether a looked-up attempt belongs to this provider (and locked server).
 * An attempt with no provider of its own belongs to the servers it reached.
 */
function useAttemptBelongs(
  attempt: AttemptDetail | undefined,
  providerId: string,
  lockedServerId?: string,
): { belongs: "yes" | "no" | "pending" | "error"; retry: () => void } {
  const serverId =
    attempt && !attempt.userSessionIssuerId ? attempt.server?.id : undefined;
  // Read per lookup, so the window holds the attempt just found.
  const [now] = useRangeClock(attempt?.id ?? "");
  // The server is this provider's when the provider has attempts on it.
  // The server goes in the read itself, so someone who manages only that
  // server is answered for everyone's attempts on it.
  const counts = useAttemptCounts(
    { providerId, serverId },
    presetWindow("30d", now),
    {},
    { enabled: !!serverId },
  );
  const retry = () => void counts.refetch();
  const belongs = ((): "yes" | "no" | "pending" | "error" => {
    if (!attempt) return "pending";
    if (lockedServerId && attempt.server?.id !== lockedServerId) return "no";
    if (attempt.userSessionIssuerId)
      return attempt.userSessionIssuerId === providerId ? "yes" : "no";
    if (!serverId) return "yes";
    if (counts.isError) return "error";
    if (!counts.data || counts.isPlaceholderData) return "pending";
    return (counts.data.totalAttempts ?? 0) > 0 ? "yes" : "no";
  })();
  return { belongs, retry };
}

/** An attempt looked up project-wide, kept only if it belongs here. */
export function useAttemptHere(
  reference: string | null,
  providerId: string,
  lockedServerId?: string,
): {
  query: UseQueryResult<GetAttemptResponse>;
  attempt: AttemptDetail | undefined;
  elsewhere: boolean;
  failed: boolean;
  isPending: boolean;
  /** Refetches whichever lookup failed. */
  retry: () => void;
} {
  const query = useAttempt(reference);
  const found = query.data?.attempt;
  const { belongs, retry } = useAttemptBelongs(
    found,
    providerId,
    lockedServerId,
  );
  return {
    query,
    attempt: belongs === "yes" ? found : undefined,
    elsewhere: !!found && belongs === "no",
    failed: query.isError || belongs === "error",
    isPending: query.isPending || (!!found && belongs === "pending"),
    retry: query.isError ? () => void query.refetch() : retry,
  };
}

// Grouping is costly and changes slowly; a 503 means it ran out of time and will again right away.
export const problemRetry = (failures: number, error: Error): boolean =>
  retry(failures, error) && !isUnavailable(error);

const PROBLEM_METHODS = new Set([
  "listSuspectedProblems",
  "listProjectSuspectedProblems",
  "getSuspectedProblem",
]);

/** Drops cached problems, which a logging reset makes wrong despite their stale time. */
export function resetSuspectedProblems(
  queryClient: QueryClient,
): Promise<void> {
  return queryClient.resetQueries({
    predicate: ({ queryKey }) =>
      queryKey[0] === ROOT && PROBLEM_METHODS.has(String(queryKey[2])),
  });
}

const PROBLEM_QUERY = {
  staleTime: 60_000,
  refetchOnWindowFocus: false,
  retry: problemRetry,
  throwOnError: false,
} as const;

export function isUnavailable(error: unknown): boolean {
  return error instanceof GramError && error.statusCode === 503;
}

export function useSuspectedProblems(
  scope: Scope,
  part?: ProblemPart,
): UseQueryResult<ListSuspectedProblemsResponse> {
  const { client, gramProject, projectId, served } = useClient();
  return useQuery({
    queryKey: [ROOT, projectId, "listSuspectedProblems", scope, part],
    queryFn: () =>
      served(
        sdk.listSuspectedProblems(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          part,
        }),
      ),
    ...PROBLEM_QUERY,
  });
}

export function useProjectSuspectedProblems(options: {
  limit: number;
  enabled: boolean;
}): UseQueryResult<ListProjectSuspectedProblemsResponse> {
  const { client, gramProject, projectId, served } = useClient();
  // Rows link by the caller's access, so a role preview change must not reuse them.
  const scopeOverride = useRBACScopeOverride();
  return useQuery({
    queryKey: [
      ROOT,
      projectId,
      "listProjectSuspectedProblems",
      options.limit,
      scopeOverride,
    ],
    queryFn: () =>
      served(
        sdk.listProjectSuspectedProblems(client, gramProject, options.limit),
      ),
    enabled: options.enabled,
    ...PROBLEM_QUERY,
    // The overview stays open; a stale list must not look current on return.
    refetchOnWindowFocus: true,
  });
}

export function useSuspectedProblem(
  scope: Scope,
  id: string | null,
): UseQueryResult<GetSuspectedProblemResponse> {
  const { client, gramProject, projectId, served } = useClient();
  // Its server link follows the caller's access, so a role preview change must not reuse it.
  const scopeOverride = useRBACScopeOverride();
  return useQuery({
    queryKey: [
      ROOT,
      projectId,
      "getSuspectedProblem",
      scope,
      id,
      scopeOverride,
    ],
    queryFn: () =>
      served(
        sdk.getSuspectedProblem(client, gramProject, {
          userSessionIssuerId: scope.providerId,
          serverId: scope.serverId,
          id: id ?? "",
        }),
      ),
    enabled: !!id,
    ...PROBLEM_QUERY,
  });
}

/** Killswitches in force now (first 100), for people who can open Killswitches. */
export function useActiveKillswitches(): {
  killswitches: ActiveKillswitch[];
  hasMore: boolean;
  isPending: boolean;
  isError: boolean;
} {
  const session = useSession();
  const { canAccess } = useKillswitchAccess();
  const query = useKillswitches(
    { sessionHeaderGramSession: session.session },
    { status: "active", limit: 100, gramSession: session.session },
    {
      throwOnError: false,
      enabled: canAccess,
      // Refetch when a listed killswitch ends, so none outlives its schedule.
      refetchInterval: (q) =>
        nextScheduleBoundaryDelay(
          q.state.data?.result.items.map((k) => k.schedule) ?? [],
        ) ?? false,
    },
  );
  const items = canAccess ? (query.data?.result.items ?? []) : [];
  const killswitches = items.map((k): ActiveKillswitch => ({
    id: k.id,
    userId: k.userId,
    scope:
      k.scope.type === "all_servers"
        ? { type: "all_servers" }
        : { type: "selected_servers", serverIds: k.scope.serverIds },
    until:
      k.schedule.end === "bounded" ? k.schedule.endsAt.toISOString() : null,
  }));
  // A member who may not read killswitches sees none rather than an error.
  const forbidden =
    typeof query.error === "object" &&
    query.error !== null &&
    "statusCode" in query.error &&
    (query.error.statusCode === 401 || query.error.statusCode === 403);
  return {
    killswitches,
    hasMore: canAccess && !!query.data?.result.nextCursor,
    isPending: canAccess && query.isPending,
    isError: canAccess && query.isError && !forbidden,
  };
}
