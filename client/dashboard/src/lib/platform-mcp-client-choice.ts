import { useOrganization, useUser } from "@/contexts/Auth";
import { useLocalStorageState } from "@/hooks/useLocalStorageState";

/** The agents the Platform MCP setup guide has install steps for. */
export type PlatformMCPClientFamily =
  | "claude_code"
  | "claude_cowork"
  | "codex"
  | "cursor"
  | "opencode"
  | "vibe"
  | "antigravity"
  | "other";

/**
 * The agent this person last picked in the Platform MCP setup guide, in this
 * organization. It only preselects a tab, so it lives in this browser and is
 * never sent to the server.
 */
export function usePlatformMCPClientChoice(): readonly [
  PlatformMCPClientFamily | null,
  (client: PlatformMCPClientFamily) => void,
] {
  const organization = useOrganization();
  const user = useUser();
  return useLocalStorageState<PlatformMCPClientFamily | null>(
    `platform-mcp-client:${organization.id}:${user.id}`,
    null,
  );
}
