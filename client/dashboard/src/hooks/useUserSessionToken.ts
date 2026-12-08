import { useProject, useSession } from "@/contexts/Auth";
import { useMintUserSessionMutation } from "@gram/client/react-query/mintUserSession.js";
import type { MintUserSessionRequestBody } from "@gram/client/models/components/mintusersessionrequestbody.js";
import type { MintUserSessionResponseBody } from "@gram/client/models/components/mintusersessionresponsebody.js";
import {
  queryOptions,
  useQuery,
  useQueryClient,
  type QueryClient,
  type UseQueryOptions,
} from "@tanstack/react-query";

/**
 * The resource a minted JWT's audience binds to. The unified mint RPC takes
 * exactly one of these:
 *
 * - `mcpServer` binds to the server's user_session_issuer — proxied MCP
 *   servers are mcp_servers-backed and carry no toolset.
 */
export type UserSessionTokenTarget =
  | { kind: "mcpServer"; id: string | undefined }
  | {
      kind: "metaMcpServer";
      id: string | undefined;
      discoveryMode?: "direct" | "progressive" | "code_mode";
      connectionVersion?: string;
    };

export interface UseUserSessionTokenResult {
  /** The minted user-session JWT, or undefined while loading / not gated. */
  accessToken: string | undefined;
  isLoading: boolean;
  /** Whether minting failed (when the caller handles errors inline). */
  isError: boolean;
  error: Error | null;
  /** Retry minting only when the target is issuer-gated and available. */
  refetch: () => void;
}

function mintRequestBody(
  target: UserSessionTokenTarget,
): MintUserSessionRequestBody {
  switch (target.kind) {
    case "mcpServer":
      return { mcpServerId: target.id };
    case "metaMcpServer":
      return {
        metaMcpServerId: target.id,
        discoveryMode: target.discoveryMode,
      };
  }
}

/**
 * Mints an inbound session JWT scoped to an MCP server or gateway. The
 * minted token is what the dashboard's MCP clients send as
 * `Authorization: Bearer` on the target's MCP surface, so the runtime gateway
 * resolves the dashboard user's stored outbound credentials through the same
 * path a real MCP client would after an OAuth dance — for proxied MCP servers
 * it matches what /mcp/{slug}/token would emit.
 *
 * Only issuer-gated targets get a token; the mint RPC 400s for the rest, so a
 * target with no `userSessionIssuerId` leaves `accessToken` undefined and lets
 * the connection proceed unauthenticated.
 *
 * The issuer id is part of the query key, not just the gate: the minted JWT's
 * audience binds to the issuer, so relinking a target to a different issuer has
 * to invalidate the cached token. Keying on the target alone would keep serving
 * a JWT bound to the old issuer for the full 45-minute staleTime, and the
 * gateway would reject its audience until the entry expired.
 *
 * Consumers sharing a target share the query key, so React Query dedupes the
 * mint across them — e.g. two panels on one page that need a token for the same
 * server issue a single request between them.
 */
export function useUserSessionToken({
  target,
  userSessionIssuerId,
  project: projectOverride,
  throwOnError,
}: {
  target: UserSessionTokenTarget;
  userSessionIssuerId: string | undefined;
  /**
   * The target's project, for org-level pages that have no ambient project
   * (the role editor lists servers from every project).
   */
  project?: { id: string; slug: string };
  /** Opt out of the QueryClient error boundary for inline error handling. */
  throwOnError?: false;
}): UseUserSessionTokenResult {
  const options = useUserSessionTokenOptions(projectOverride);
  const enabled = !!target.id && !!userSessionIssuerId;
  const query = useQuery(options(target, userSessionIssuerId, throwOnError));

  return {
    // Gate on `enabled` so a non-issuer-gated target never surfaces a token
    // (stale or otherwise) that would get attached to an unauthenticated
    // connection.
    accessToken: enabled ? query.data?.accessToken : undefined,
    isLoading:
      enabled && (query.isLoading || (query.isError && query.isFetching)),
    isError: enabled && query.isError,
    error: enabled ? query.error : null,
    refetch: () => {
      if (enabled) void query.refetch({ cancelRefetch: false });
    },
  };
}

type UserSessionTokenOptionsFactory = (
  target: UserSessionTokenTarget,
  userSessionIssuerId: string | undefined,
  throwOnError?: false,
) => UseQueryOptions<MintUserSessionResponseBody | null>;

// Keep an opaque revision per dashboard cache, shared by all token consumers.
// A renewed login never reuses the prior session's tokens or exposes its ID in keys.
const sessionRevisions = new WeakMap<
  QueryClient,
  { session: string; id: string }
>();

function tokenSessionRevision(client: QueryClient, session: string): string {
  const current = sessionRevisions.get(client);
  if (current?.session === session) return current.id;
  const id = crypto.randomUUID();
  sessionRevisions.set(client, { session, id });
  return id;
}

/** Shared token query policy for clients that connect to several targets. */
export function useUserSessionTokenOptions(projectOverride?: {
  id: string;
  slug: string;
}): UserSessionTokenOptionsFactory {
  const session = useSession();
  const ambientProject = useProject();
  const project = projectOverride ?? ambientProject;
  // Minting runs inside a query when a page loads, so the query reports a
  // failure; a toast would fire on mere viewing (the read-only demo refuses
  // every mint).
  const mintMutation = useMintUserSessionMutation({ onError: () => {} });
  const sessionRevision = tokenSessionRevision(
    useQueryClient(),
    session.session,
  );

  return (
    target: UserSessionTokenTarget,
    userSessionIssuerId: string | undefined,
    throwOnError?: false,
  ) => {
    const { kind, id } = target;
    const enabled = !!id && !!userSessionIssuerId;
    return queryOptions<MintUserSessionResponseBody | null>({
      queryKey: [
        "userSessionToken",
        kind,
        project.id,
        id,
        userSessionIssuerId,
        session.user.id,
        sessionRevision,
        ...(target.kind === "metaMcpServer"
          ? [target.discoveryMode, target.connectionVersion]
          : []),
      ],
      queryFn: async () => {
        if (!enabled) return null;
        const result = await mintMutation.mutateAsync({
          request: {
            gramProject: project.id,
            mintUserSessionRequestBody: mintRequestBody(target),
          },
          security: {
            sessionHeaderGramSession: session.session,
            projectSlugHeaderGramProject: project.slug,
          },
        });
        return result;
      },
      enabled,
      // The minted JWT is good for ~1h; refresh well before expiry so the
      // connection always has headroom.
      staleTime: 1000 * 60 * 45,
      refetchInterval: 1000 * 60 * 45,
      refetchOnWindowFocus: false,
      retry: false,
      ...(throwOnError === false ? { throwOnError: false } : {}),
    });
  };
}
