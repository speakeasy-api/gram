import type { State } from "./state";

export const pigmentSpecifier = "com.pigment/mcp";
export const pigmentRemoteTemplate = "https://pigment.app/api/mcp/public/{id}";
export const pigmentGuide = "https://kb.pigment.com/docs/mcp-server-1";
export const pigmentCustomClientGuide =
  "https://kb.pigment.com/docs/connect-a-custom-application";

export function pigmentWorkspaceUrl(value: string | undefined): string | null {
  if (!value || value !== value.trim()) return null;
  const match = /^https:\/\/pigment\.app\/api\/mcp\/public\/([^/?#]+)$/.exec(
    value,
  );
  if (!match?.[1]) return null;
  let workspaceId: string;
  try {
    workspaceId = decodeURIComponent(match[1]);
  } catch {
    return null;
  }
  if (
    workspaceId === "." ||
    workspaceId === ".." ||
    workspaceId.toLowerCase() === "{id}" ||
    workspaceId.includes("/")
  )
    return null;
  try {
    const url = new URL(value);
    if (
      url.protocol !== "https:" ||
      url.hostname !== "pigment.app" ||
      url.port ||
      url.search ||
      url.hash ||
      url.username ||
      url.password
    )
      return null;
    return value;
  } catch {
    return null;
  }
}

export function pigmentConnection(
  values: Pick<State["values"], "pigmentWorkspaceUrl">,
): {
  name: string;
  url: string;
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  authMethod: "none";
} | null {
  const url = pigmentWorkspaceUrl(values.pigmentWorkspaceUrl);
  if (!url) return null;
  return {
    name: "Pigment",
    url,
    // Automatic registration discovers Pigment's OAuth metadata from the
    // workspace endpoint before these fallback values can be used.
    issuer: "https://pigment.invalid",
    authorizationEndpoint: "https://pigment.invalid/authorize",
    tokenEndpoint: "https://pigment.invalid/token",
    authMethod: "none",
  };
}

export function pigmentSelectionForUrl(
  value: string | undefined,
): Pick<State["values"], "pigmentWorkspaceUrl"> | null {
  const url = pigmentWorkspaceUrl(value);
  return url ? { pigmentWorkspaceUrl: url } : null;
}
