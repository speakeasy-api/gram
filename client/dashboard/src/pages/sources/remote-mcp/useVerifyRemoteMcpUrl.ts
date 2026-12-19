import { useProbeRemoteMcpURLMutation } from "@gram/client/react-query/probeRemoteMcpURL.js";
import { useEffect, useRef, useState } from "react";

type VerifyResult = {
  verified: boolean;
  message: string;
  /**
   * Set when the check failed but the server can still be saved. Left unset for
   * hosts the create API refuses itself (blocked by network policy, or not
   * found in DNS) and for checks that never ran.
   */
  canSaveAnyway?: boolean;
  outcome?: "mcp_available" | "authentication_required";
  /**
   * Set only when the challenge advertised a valid protected resource metadata
   * URL. `authentication_required` on its own says nothing about OAuth — a
   * bare 401 for Basic or an API key reports the same outcome — so this is
   * what distinguishes an upstream that User Identity can actually set up.
   */
  protectedResourceMetadataUrl?: string;
  /** The name the server reports for itself, when it was reachable. */
  serverName?: string;
  /** The URL this result is for. */
  url?: string;
};

function unreachableMessage(reason: string | undefined): string {
  switch (reason) {
    case "timeout":
      return "Request timed out";
    case "rate_limited":
      return "Remote server rate limited the request";
    case "server_error":
      return "Remote server returned an error";
    case "dns_error":
      return "DNS lookup failed";
    case "tls_error":
      return "TLS connection failed";
    case "guardian_rejected":
      return "Network policy rejected the host";
    case undefined:
    default:
      return "Could not connect to the remote server";
  }
}

// Creating a server resolves its host and applies the network policy again, so
// these two would only fail on save.
function refusedOnSave(reason: string | undefined): boolean {
  return reason === "guardian_rejected" || reason === "dns_error";
}

export type VerifyRemoteMcpUrlState = {
  trigger: () => Promise<void>;
  result: VerifyResult | null;
  isPending: boolean;
};

// useVerifyRemoteMcpUrl owns the verify mutation plus its last result, and
// auto-clears the result whenever the URL changes so a stale verdict is never
// shown for a different URL. The state is split from the rendered Button +
// Alert so callers can place the button inside a row of actions and the alert
// next to the input it describes.
export function useVerifyRemoteMcpUrl(url: string): VerifyRemoteMcpUrlState {
  const probe = useProbeRemoteMcpURLMutation();
  const [result, setResult] = useState<VerifyResult | null>(null);
  const resultUrlRef = useRef<string | null>(null);
  // The URL on screen right now. A verify started for one URL must not answer
  // for another: edit the field mid-flight and the reply would otherwise land
  // as a verdict on what is now a different, unverified URL.
  const latestUrlRef = useRef(url);
  // Written during render, not in an effect: a reply can land between the
  // keystroke and the effect, and would find the ref still holding the URL the
  // user has already moved off.
  latestUrlRef.current = url;

  useEffect(() => {
    if (resultUrlRef.current !== null && resultUrlRef.current !== url) {
      setResult(null);
      resultUrlRef.current = null;
    }
  }, [url]);

  const trigger = async () => {
    const trimmed = url.trim();
    if (!trimmed) return;
    try {
      const response = await probe.mutateAsync({
        request: {
          probeURLForm: {
            url: trimmed,
          },
        },
      });
      if (latestUrlRef.current.trim() !== trimmed) return;
      switch (response.outcome) {
        case "mcp_available":
          setResult({
            verified: true,
            message: "MCP server is available",
            outcome: "mcp_available",
            serverName: response.serverName,
            url: trimmed,
          });
          break;
        case "authentication_required":
          setResult({
            verified: true,
            message: "MCP server is available and requires authentication",
            outcome: "authentication_required",
            protectedResourceMetadataUrl: response.protectedResourceMetadataUrl,
            url: trimmed,
          });
          break;
        case "invalid_mcp_response": {
          let status = "";
          if (response.httpStatus !== undefined) {
            status = ` (HTTP ${response.httpStatus})`;
          }
          setResult({
            verified: false,
            message: `MCP endpoint returned an invalid response${status}`,
            canSaveAnyway: true,
          });
          break;
        }
        case "unreachable": {
          let status = "";
          if (response.httpStatus !== undefined) {
            status = ` (HTTP ${response.httpStatus})`;
          }
          setResult({
            verified: false,
            message: `${unreachableMessage(response.reason)}${status}`,
            canSaveAnyway: !refusedOnSave(response.reason),
          });
          break;
        }
        default:
          setResult({
            verified: false,
            message:
              "Verification returned an unknown result. Refresh the page and try again.",
          });
          break;
      }
      resultUrlRef.current = trimmed;
    } catch (error) {
      const message =
        error instanceof Error ? error.message : "Failed to probe URL";
      if (latestUrlRef.current.trim() !== trimmed) return;
      setResult({ verified: false, message });
      resultUrlRef.current = trimmed;
    }
  };

  return { trigger, result, isPending: probe.isPending };
}
