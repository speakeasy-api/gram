import type { useSdkClient } from "@/contexts/Sdk";
import { randomSlugSuffix } from "@/lib/slug";
import type { RequestOptions } from "@gram/client/lib/sdks.js";
import type { McpEndpoint } from "@gram/client/models/components/mcpendpoint.js";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { toast } from "sonner";

type SdkClient = ReturnType<typeof useSdkClient>;

// Shown when the default endpoint can't be created (or attempted — callers
// without an org slug warn with this too and skip the call).
export const DEFAULT_ENDPOINT_FAILED_MESSAGE =
  "MCP server created, but the default endpoint failed. Add one from the server page.";

// Create the default MCP endpoint for a freshly created server. Slugs are
// prefixed with the org slug; a short random suffix keeps them unique.
//
// Best-effort: a failure here leaves the source intact and only surfaces a
// warning. The endpoint is a convenience and can always be added later from
// the server detail page, so it should never roll back the source. Shared by
// the remote-mcp, tunneled-mcp, and catalog install flows. Returns the created
// endpoint so callers can surface its URL, or undefined on failure.
// Platform slugs are capped at 40 chars including the `${orgSlug}-` prefix
// (see useMcpEndpointSlugValidation).
const PLATFORM_SLUG_MAX_LENGTH = 40;

/**
 * A gateway's name as slugs that fit after the prefix, in the order to try them: cut at a
 * word where that keeps most of it, then at the full width when that differs.
 */
export function gatewaySlugsFromName(
  name: string,
  prefixLength: number,
): string[] {
  const slug = name
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "");
  // Math.max: a prefix past the cap would make this a negative-end slice.
  const room = Math.max(0, PLATFORM_SLUG_MAX_LENGTH - prefixLength);
  if (slug.length <= room) return slug ? [slug] : [];
  const cut = slug.slice(0, room);
  const full = cut.replace(/-+$/, "");
  const wordEnd = /[-_]/.test(slug[room] ?? "")
    ? room
    : Math.max(cut.lastIndexOf("-"), cut.lastIndexOf("_"));
  const word = wordEnd > 0 ? cut.slice(0, wordEnd).replace(/[-_]+$/, "") : "";
  // A word cut that keeps less than half the room says less than a mid-word one.
  const slugs = word.length * 2 >= room ? [word] : [];
  if (full && slugs[0] !== full) slugs.push(full);
  return slugs;
}

// Create the default endpoint for a freshly created gateway (meta MCP
// server). The slug is derived from the gateway's name; on a conflict it
// falls back to a random suffix. Same best-effort contract as
// createDefaultMcpEndpoint. Returns undefined on failure.
export async function createDefaultGatewayEndpoint(
  client: SdkClient,
  metaMcpServerId: string,
  name: string,
  orgSlug: string,
): Promise<McpEndpoint | undefined> {
  const prefix = `${orgSlug}-`;
  const create = (slug: string) =>
    client.mcpEndpoints.create({
      createMcpEndpointForm: { metaMcpServerId, slug },
    });

  for (const derived of gatewaySlugsFromName(name, prefix.length)) {
    try {
      return await create(`${prefix}${derived}`);
    } catch {
      // Taken: try the next candidate, then a random suffix.
    }
  }
  try {
    return await create(`${prefix}${randomSlugSuffix()}`);
  } catch {
    toast.warning(
      "Gateway created, but the default endpoint failed. Add one from the gateway page.",
    );
    return undefined;
  }
}

export async function createDefaultMcpEndpoint(
  client: SdkClient,
  mcpServer: McpServer,
  orgSlug: string,
  options?: RequestOptions,
): Promise<McpEndpoint | undefined> {
  try {
    return await client.mcpEndpoints.create(
      {
        createMcpEndpointForm: {
          mcpServerId: mcpServer.id,
          slug: `${orgSlug}-${randomSlugSuffix()}`,
        },
      },
      undefined,
      options,
    );
  } catch {
    toast.warning(DEFAULT_ENDPOINT_FAILED_MESSAGE);
    return undefined;
  }
}
