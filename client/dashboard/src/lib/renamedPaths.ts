/**
 * Project pages whose address changed. Old links, bookmarks and emails still
 * name the old segment, so it is rewritten to the new one.
 */
const RENAMED_PROJECT_SEGMENTS: Readonly<Record<string, string>> = {
  "mcp-sessions": "mcp-sign-in",
  "remote-identity-providers": "authorization-servers",
};

/**
 * The router matches static segments case-insensitively and after decoding,
 * so the lookup must too, or a redirect could land back on itself.
 */
function normalizeSegment(segment: string): string {
  try {
    return decodeURIComponent(segment).toLowerCase();
  } catch {
    return segment.toLowerCase();
  }
}

/**
 * Rewrite the page segment of `/:org/:page/...` or
 * `/:org/projects/:project/:page/...` when that page was renamed. Everything
 * after it is kept, so sub-pages still resolve.
 */
export function renameProjectSegment(pathname: string): string {
  const segments = pathname.split("/");
  const index = segments[2] === "projects" ? 4 : 2;
  const page = normalizeSegment(segments[index] ?? "");
  if (!Object.hasOwn(RENAMED_PROJECT_SEGMENTS, page)) {
    return pathname;
  }
  segments[index] = RENAMED_PROJECT_SEGMENTS[page]!;
  return segments.join("/");
}
