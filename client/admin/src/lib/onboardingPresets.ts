/** Built-in starting points; selecting one stages an editable tenant-only draft. */
export const onboardingPresets = [
  {
    id: "anthropic-enterprise",
    name: "Anthropic Enterprise Rollout",
    description:
      "Connect identity and configure Claude administration, then distribute approved MCP servers to Claude Desktop. Finish with initial security policies. Add observability separately when needed.",
    stepSlugs: [
      "identity-provider",
      "anthropic-admin-controls",
      "distribute-servers",
      "claude-plugin-registration",
      "configure-policies",
    ],
  },
  {
    id: "coding-agent-observability",
    name: "Coding-Agent Observability",
    description:
      "Connect identity, enable logging, instrument coding agents, and confirm traffic. Configure initial security policies last.",
    stepSlugs: [
      "identity-provider",
      "enable-logging",
      "agent-observability",
      "configure-policies",
    ],
  },
  {
    id: "managed-mcp-distribution",
    name: "Managed MCP Distribution",
    description:
      "Connect identity, then publish and distribute approved MCP servers through a marketplace without requiring observability setup. Configure initial security policies last.",
    stepSlugs: [
      "identity-provider",
      "distribute-servers",
      "configure-policies",
    ],
  },
] as const;
