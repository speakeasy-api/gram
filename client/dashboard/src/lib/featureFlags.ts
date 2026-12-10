export const FEATURE_FLAGS = {
  // Stored access requests: the Access Requests tab, approving a request for
  // a fixed window, and the pending state on blocked pages. The server
  // enforces the same key on requestAccess and listAccessRequests.
  accessRequests: "access-requests",
  inferenceWorkloadSetup: "inference-workload-setup",
  // UI-only visibility; saved runtime selection and backend authorization are independent.
  assistantKitRuntime: "assistant-kit-runtime",
  // UI-only rollout gate; Channels operations enforce organization grants.
  channels: "channels",
  budgets: "gram-budgets",
  // Gates saving a service's enabled identity provider list; Speakeasy vouching follows its issuer state.
  emaProviders: "ema-providers",
  explore: "gram-explore",
  // Org-targeted, read server-side under the same key: the Gemini
  // Conversations import (setup, org units, retry and syncing) while it is
  // rebuilt to work without an uploaded service account key.
  geminiConversationsImport: "gemini-conversations-import",
  // Org-targeted, read server-side under the same key: the Intent-based
  // policies page and its intentPolicies endpoints.
  intentPolicies: "intent-policies",
  // UI-only rollout gate for the Intune package download on the Windows
  // device agent setup step.
  intunePackageDownload: "intune-package-download",
  // Org-targeted kill switch, read server-side under the same key. The daily
  // job revokes idle API keys (never used within 30 days, or, on the free
  // plan, unused for 30 days) unless this is on for the organization, which
  // makes the job a dry run. Here it only hides the notice about revocation
  // where keys are created.
  idleApiKeyRevocationDryRun: "idle-api-key-revocation-dry-run",
  killswitches: "gram-killswitches",
  // Gates MCP Sign-in connection health (Overview, Connection Logs); the server checks the same key.
  mcpConnectionHealth: "mcp-connection-health",
  // UI-only rollout gate for the MCP scope picker in the risk policy editor;
  // not enforced server-side.
  mcpScopedPolicies: "gram-mcp-scoped-policies",
  // UI-only rollout gate for the Sync from Okta option of Add MCP server; the
  // Okta application and suggestion APIs behind it are not gated.
  oktaMcpImport: "okta-mcp-import",
  // UI-only rollout gate for the Org Memory page and its Context sidebar entry.
  orgMemory: "org-memory",
  // Project-targeted, read server-side under the same key: whether a Shadow
  // MCP server is linked automatically to the project server that proxies its
  // URL. Here it only picks the official server panel's actions.
  shadowMCPAutoLink: "shadow-mcp-auto-link",
  // Multivariate (`off` | `shadow` | `llm`), org-targeted: which risk engine
  // the organization runs. Read through `useFeatureFlagVariant`; the boolean
  // read is true for every variant, `off` included. `useDetectorMode` maps it
  // to the policy editor mode.
  riskLlmAnalyzer: "gram-risk-llm-analyzer",
  // Org-targeted, read server-side under the same key: whether MCP servers
  // and gateways serve their linked skills to connected agents. Gates the MCP
  // server and gateway Skills tabs and the skill page's "Served over MCP".
  skillsOverMcp: "skills-over-mcp",
  // Creating tool approval policies and the Tool approvals tab. The server
  // enforces the same key on policy create and update.
  toolApprovals: "risk-tool-approvals",
  // UI-only rollout gate: the Project Assistant reads the user's recent
  // dashboard activity, infers what they are doing when the dock opens, and
  // sends the activity with each message. assistants.inferIntent is not gated.
  assistantActivityContext: "assistant-activity-context",
  // UI-only rollout gate for the project homepage with the terminal-style
  // Project Assistant.
  terminalHome: "terminal-home",
} as const;

export type FeatureFlag = (typeof FEATURE_FLAGS)[keyof typeof FEATURE_FLAGS];

// Flags the server reads fail-closed, so a missing key means off there. PR
// previews keep a missing key missing for these instead of failing it open,
// so the dashboard never offers a setup the server would refuse, or hides
// a notice about server behavior that is running.
export const SERVER_FAIL_CLOSED_FLAGS: ReadonlySet<FeatureFlag> = new Set([
  FEATURE_FLAGS.geminiConversationsImport,
  FEATURE_FLAGS.idleApiKeyRevocationDryRun,
]);
