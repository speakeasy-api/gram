import { useSession } from "@/contexts/Auth";
import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";

// Person and organization pairs the server has answered a health read for
// since this page loaded. Module state, so a reload reads the flag afresh.
const served = new Set<string>();

function latchKey(userId: string, organizationId: string): string | null {
  return userId && organizationId ? `${userId}\n${organizationId}` : null;
}

/** Called when a connection health read succeeds for this person and organization. */
export function markConnectionHealthServed(
  userId: string,
  organizationId: string,
): void {
  const key = latchKey(userId, organizationId);
  if (key) served.add(key);
}

/** Test hook: forget every pair. */
export function resetConnectionHealthLatch(): void {
  served.clear();
}

/**
 * Connection health flag; "pending" until PostHog answers. Once a health read
 * has succeeded for this person and organization it stays on until the page
 * reloads, so a flag refresh in another tab or a failed one cannot pull the
 * page away. Before that, missing and error read as off.
 */
export function useConnectionHealthFlag(): "pending" | "on" | "off" {
  const flag = useFeatureFlag(FEATURE_FLAGS.mcpConnectionHealth);
  const { user, organization } = useSession();
  const key = latchKey(user.id, organization.id);
  if (flag.status === "enabled" || (key && served.has(key))) return "on";
  return flag.status === "loading" ? "pending" : "off";
}

/** `/mcp-sessions?view=sessions` opens Connections instead of Overview. */
export const LANDING_VIEW_PARAM = "view";
export const SESSIONS_LANDING_VIEW = "sessions";
