import { useSession } from "@/contexts/Auth";
import {
  prepareInspectAuthorization,
  readInspectGrant,
} from "@/lib/inspect-oauth";
import { mcpConnectionUrl } from "@/lib/utils";
import { useEffect, useRef, useState } from "react";

type InspectOAuthConnection = {
  accessToken: string | undefined;
  serverUrl: string | undefined;
  /** Starts sign-in, ending the current Inspect session if there is one. */
  connect: (() => void) | undefined;
  isConnecting: boolean;
  error: boolean;
};

export function useInspectOAuth({
  serverUrl,
  issuerId,
  serverId,
}: {
  /** Address resolved from a registered MCP endpoint. */
  serverUrl: string | undefined;
  issuerId: string | undefined;
  serverId: string | undefined;
}): InspectOAuthConnection {
  const session = useSession();
  const userId = session.user.id;
  const grantKey =
    serverUrl && issuerId && serverId && userId
      ? `inspect-oauth:${JSON.stringify([session.organization.id, userId, issuerId, serverId, serverUrl])}`
      : undefined;
  const grant = readInspectGrant(grantKey);
  const [, expire] = useState(0);
  const [isConnecting, setConnecting] = useState(false);
  const [error, setError] = useState(false);
  const expiresAt = grant?.expiresAt;
  useEffect(() => {
    if (!expiresAt) return;
    const timer = window.setTimeout(
      () => expire((n) => n + 1),
      Math.max(0, expiresAt - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [expiresAt]);

  // Each attempt overwrites the pending sign-in, so only one may run at a time.
  const connecting = useRef(false);
  // Going back from sign-in can restore this page as it was left, mid-connect.
  useEffect(() => {
    const onPageShow = (event: PageTransitionEvent) => {
      if (!event.persisted) return;
      connecting.current = false;
      setConnecting(false);
      expire((n) => n + 1);
    };
    window.addEventListener("pageshow", onPageShow);
    return () => window.removeEventListener("pageshow", onPageShow);
  }, []);

  const tokenUrl = serverUrl && mcpConnectionUrl(`${serverUrl}/token`);
  const revokeUrl = serverUrl && mcpConnectionUrl(`${serverUrl}/revoke`);
  const connect =
    serverUrl && tokenUrl && revokeUrl && grantKey
      ? () => {
          if (connecting.current) return;
          connecting.current = true;
          setConnecting(true);
          setError(false);
          void prepareInspectAuthorization({
            serverUrl,
            tokenUrl,
            revokeUrl,
            grantKey,
            userId,
          })
            .then((authorize) => location.assign(authorize))
            .catch(() => {
              connecting.current = false;
              setConnecting(false);
              setError(true);
            });
        }
      : undefined;

  return {
    accessToken: grant?.accessToken,
    serverUrl,
    connect,
    isConnecting,
    error,
  };
}
