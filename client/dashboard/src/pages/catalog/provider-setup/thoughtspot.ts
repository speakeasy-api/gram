import type { RemoteMcpServer } from "@gram/client/models/components/remotemcpserver";

const THOUGHTSPOT_ISSUER = "https://agent.thoughtspot.app";

/** Matches the immutable catalogue identity or ThoughtSpot's exact hosted MCP URL. */
export function isThoughtSpotRemote(
  remote: Pick<RemoteMcpServer, "catalogueEntry" | "url">,
): boolean {
  if (remote.catalogueEntry === "com.thoughtspot/mcp") return true;

  try {
    const url = new URL(remote.url);
    return (
      url.protocol === "https:" &&
      url.origin === THOUGHTSPOT_ISSUER &&
      url.pathname.replace(/\/+$/, "") === "/mcp" &&
      !url.search &&
      !url.hash &&
      !url.username &&
      !url.password
    );
  } catch {
    return false;
  }
}
