import type { RemoteMcpServer } from "@gram/client/models/components/remotemcpserver";

export const AIRTABLE_ISSUER = "https://airtable.com/oauth2/v1";

/** Matches the immutable catalogue identity or Airtable's exact hosted MCP URL. */
export function isAirtableRemote(
  remote: Pick<RemoteMcpServer, "catalogueEntry" | "url">,
): boolean {
  if (remote.catalogueEntry === "com.airtable/mcp") return true;

  try {
    const url = new URL(remote.url);
    return (
      url.protocol === "https:" &&
      url.origin === "https://mcp.airtable.com" &&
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
