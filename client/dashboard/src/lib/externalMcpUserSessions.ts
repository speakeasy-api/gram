import { randomSlugSuffix } from "@/lib/slug";

// New MCP sign-ins end after 1 week without a token refresh, and 45 days after
// sign-in at most. Project members may create sign-ins with these limits without
// org:admin.
const DEFAULT_USER_SESSION_DURATION_HOURS = 24 * 45;
const DEFAULT_USER_SESSION_INACTIVITY_TIMEOUT_SECONDS = 7 * 24 * 60 * 60;

export const DEFAULT_USER_SESSION_LIMITS = {
  sessionDurationHours: DEFAULT_USER_SESSION_DURATION_HOURS,
  sessionInactivityTimeoutSeconds:
    DEFAULT_USER_SESSION_INACTIVITY_TIMEOUT_SECONDS,
} as const;

const MAX_SLUG_LENGTH = 40;

export function buildUserSessionResourceSlug(baseSlug: string): string {
  const suffix = randomSlugSuffix();
  const normalizedBase = slugify(baseSlug) || "mcp";
  const maxBaseLength = MAX_SLUG_LENGTH - suffix.length - 1;
  const trimmedBase =
    normalizedBase.slice(0, maxBaseLength).replace(/-+$/g, "") || "mcp";
  return `${trimmedBase}-${suffix}`;
}

function slugify(value: string): string {
  return value
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
}
