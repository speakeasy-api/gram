import { useSession } from "@/contexts/Auth";
import { DEMO_ORG_SLUG } from "@/lib/demo";
import { useIsSupportSession } from "./useIsSupportSession";

/**
 * Whether this session may read sensitive content (chat transcripts, tool
 * logs) at all, before RBAC grants are considered. Support and impersonation
 * sessions outside the demo organization cannot, so controls whose requests
 * read that content are hidden for them. The server's answer is
 * authoritative; a session payload without it falls back to the same rule.
 */
export function useCanReadContent(): boolean {
  const session = useSession();
  const isSupportSession = useIsSupportSession();
  if (session.contentReadable !== undefined) return session.contentReadable;
  return !isSupportSession || session.organization?.slug === DEMO_ORG_SLUG;
}
