import { createFileRoute } from "@tanstack/react-router";

import { McpSignInLayout } from "@/pages/organization/McpSignInLayout";

// The section layout for the organization's MCP sign-in views.
export const Route = createFileRoute("/organizations/$idOrSlug/mcp-sign-in")({
  component: McpSignInLayout,
  staticData: { crumb: "MCP Sign-in" },
});
