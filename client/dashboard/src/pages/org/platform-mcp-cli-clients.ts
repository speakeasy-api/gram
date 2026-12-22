import type { PlatformMCPClientFamily } from "@/lib/platform-mcp-client-choice";

export const ANTIGRAVITY_CLI = {
  id: "antigravity",
  label: "Antigravity (agy)",
  description: "Google’s Antigravity CLI",
} as const;

export function supportsPlatformMCPPackages(
  client: PlatformMCPClientFamily,
): boolean {
  return client !== "other";
}
