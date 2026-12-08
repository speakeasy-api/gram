import {
  hasExplicitSessionAuth,
  isAnyStaticSession,
  isDangerousApiKeyAuth,
  isStaticSessionAuth,
  isUnifiedFunctionSession,
  isUnifiedStaticSession,
} from "@/elements/lib/auth";
import { getTokenExpiry } from "@/elements/lib/token";
import { getServerURL } from "@/lib/utils";
import { useCallback, useMemo } from "react";
import type { ApiConfig, GetSessionFn } from "../types";
import { getChatSessionQueryKey, useSession } from "./useSession";
import { useQueryClient } from "@tanstack/react-query";

declare const __GRAM_API_URL__: string | undefined;

export type Auth =
  | {
      headers: Record<string, string>;
      isLoading: false;
      ensureValidHeaders: () => Promise<Record<string, string>>;
    }
  | {
      headers?: Record<string, string>;
      isLoading: true;
      ensureValidHeaders: () => Promise<Record<string, string>>;
    };

async function defaultGetSession(init: {
  projectSlug: string;
}): Promise<string> {
  const response = await fetch("/chat/session", {
    method: "POST",
    headers: {
      "Gram-Project": init.projectSlug,
    },
    body: JSON.stringify({
      embedOrigin: window.location.origin,
    }),
  });
  const data = await response.json();
  return data.client_token;
}

function createDangerousApiKeySessionFn(
  apiKey: string,
  apiUrl: string,
): GetSessionFn {
  return async ({ projectSlug }) => {
    const response = await fetch(`${apiUrl}/rpc/chatSessions.create`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Gram-Key": apiKey,
        "Gram-Project": projectSlug,
      },
      body: JSON.stringify({
        embed_origin: window.location.origin,
        user_identifier: "elements-dev",
      }),
    });
    const data = await response.json();
    return data.client_token;
  };
}

/**
 * Hook to fetch or retrieve the session token for the chat.
 * @returns Auth object with headers and ensureValidHeaders for pre-request token refresh
 */
export const useAuth = ({
  projectSlug,
  auth,
}: {
  auth?: ApiConfig;
  projectSlug: string;
}): Auth => {
  const queryClient = useQueryClient();

  const apiUrl = useMemo(() => {
    const envUrl =
      typeof __GRAM_API_URL__ !== "undefined" ? __GRAM_API_URL__ : undefined;
    const url = auth?.url || envUrl || getServerURL();
    return url.replace(/\/+$/, "");
  }, [auth?.url]);

  const getSession = useMemo(() => {
    // dangerousApiKey — exchange key for session via API
    if (isDangerousApiKeyAuth(auth)) {
      return createDangerousApiKeySessionFn(auth.dangerousApiKey, apiUrl);
    }
    // Unified session: static string
    if (isUnifiedStaticSession(auth)) {
      return () => Promise.resolve(auth.session);
    }
    // Unified session: function
    if (isUnifiedFunctionSession(auth)) {
      return auth.session;
    }
    // Legacy: static sessionToken (deprecated)
    if (isStaticSessionAuth(auth)) {
      return () => Promise.resolve(auth.sessionToken);
    }
    // Legacy: explicit sessionFn (deprecated)
    if (hasExplicitSessionAuth(auth)) {
      return auth.sessionFn;
    }
    return defaultGetSession;
  }, [auth, apiUrl]);

  // The session request is only necessary if we are not using static session auth
  // configuration. If a custom session fetcher is provided, we use it,
  // otherwise we fallback to the default session fetcher
  const session = useSession({
    getSession,
    projectSlug,
  });

  const shouldRefresh = !isAnyStaticSession(auth);

  // `api.headers` from ElementsConfig flows here untouched and is merged into
  // every header set the hook returns, so it reaches both /chat/completions
  // (via the OpenRouter model in ElementsProvider) AND /mcp/{slug} (via
  // useMCPTools). Today the dashboard uses this to forward
  // `Authorization: Bearer <inbound session JWT>` so the runtime gateway can
  // resolve the user's outbound credentials for issuer-gated toolsets.
  const authHeaders = auth?.headers;
  const extraHeaders = useMemo(() => authHeaders ?? {}, [authHeaders]);

  const ensureValidHeaders = useCallback(async (): Promise<
    Record<string, string>
  > => {
    const queryKey = getChatSessionQueryKey(projectSlug);
    const cachedToken = queryClient.getQueryData<string>(queryKey);

    if (!shouldRefresh || !getSession) {
      return {
        ...extraHeaders,
        "Gram-Project": projectSlug,
        ...(cachedToken && { "Gram-Chat-Session": cachedToken }),
      };
    }

    // Check if the cached token is expired (or within 30s of expiry).
    // staleTime=0 forces a refetch; Infinity keeps the cached value.
    const exp = cachedToken ? getTokenExpiry(cachedToken) : null;
    const isExpired = exp !== null && Date.now() >= exp * 1000 - 30_000;
    const staleTime = isExpired ? 0 : Infinity;

    try {
      const token = await queryClient.fetchQuery({
        queryKey,
        queryFn: () => getSession({ projectSlug }),
        staleTime,
      });
      return {
        ...extraHeaders,
        "Gram-Project": projectSlug,
        ...(token && { "Gram-Chat-Session": token }),
      };
    } catch {
      return {
        ...extraHeaders,
        "Gram-Project": projectSlug,
        ...(cachedToken && { "Gram-Chat-Session": cachedToken }),
      };
    }
  }, [shouldRefresh, getSession, projectSlug, queryClient, extraHeaders]);

  return !session
    ? {
        isLoading: true,
        ensureValidHeaders,
      }
    : {
        headers: {
          ...extraHeaders,
          "Gram-Project": projectSlug,
          "Gram-Chat-Session": session,
        },
        isLoading: false,
        ensureValidHeaders,
      };
};
