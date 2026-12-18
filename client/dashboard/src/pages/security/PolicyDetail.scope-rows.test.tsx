import { useSdkClient } from "@/contexts/Sdk";
import type { FeatureFlagResult } from "@/hooks/useFeatureFlag";
import type { RiskCategoryDefinition } from "@gram/client/models/components/riskcategorydefinition.js";
import type { RiskPolicy } from "@gram/client/models/components/riskpolicy.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { useState, type ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import * as authz from "@/lib/authz.gen";
import { PolicyMCPScopePicker } from "./PolicyMCPScopePicker";
import { StandardPolicyEditor } from "./PolicyDetail";
import { PolicyReadOnlyContext } from "./policy-read-only";
import {
  initialPolicyMCPScopeValue,
  policyMCPScopeComplete,
  policyMCPScopePayload,
  policyMCPScopeValue,
  policyScopeSummary,
  type PolicyMCPScopeValue,
} from "./policy-mcp-scope";

const mocks = vi.hoisted(() => ({
  flagResult: vi.fn(),
  hooksStatus: vi.fn(),
  refetchHooksStatus: vi.fn(),
  extraMcpServers: [] as Array<{
    id: string;
    name: string;
    slug?: string;
    toolsetId?: string;
    remoteMcpServerId?: string;
    tunneledMcpServerId?: string;
    unproxiedMcpServerId?: string;
  }>,
  extraMetaMcpServers: [] as Array<{
    id: string;
    name: string;
    memberCount: number;
  }>,
  step: "scope",
}));

vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: () => mocks.flagResult() as FeatureFlagResult,
}));

vi.mock("@gram/client/react-query/getHooksStatus.js", () => ({
  useGetHooksStatus: () => mocks.hooksStatus(),
}));

// The real dialog reads publish status through the SDK; a stub that can only
// close is enough to prove the Scope step reacts to it closing.
vi.mock("@/pages/hooks/HooksSetupDialog", () => ({
  HooksSetupDialog: ({
    onOpenChange,
  }: {
    onOpenChange: (open: boolean) => void;
  }) => (
    <button type="button" onClick={() => onOpenChange(false)}>
      Close hooks setup
    </button>
  ),
}));

const HOOKS_CONFIGURED = {
  data: {
    configured: true,
    agentHooksKey: true,
    anthropicInferenceHooks: false,
  },
  isPending: false,
  isSuccess: true,
  isError: false,
  refetch: mocks.refetchHooksStatus,
};
const HOOKS_UNCONFIGURED = {
  data: {
    configured: false,
    agentHooksKey: false,
    anthropicInferenceHooks: false,
  },
  isPending: false,
  isSuccess: true,
  isError: false,
  refetch: mocks.refetchHooksStatus,
};

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1" }),
}));

vi.mock("@/components/page-layout", () => ({
  Page: Object.assign(({ children }: { children?: ReactNode }) => children, {
    Header: Object.assign(
      ({ children }: { children?: ReactNode }) => children,
      { Breadcrumbs: () => null },
    ),
    Body: ({ children }: { children?: ReactNode }) => children,
  }),
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((state: { disabled: boolean }) => ReactNode);
  }) =>
    typeof children === "function" ? children({ disabled: false }) : children,
}));

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: vi.fn(),
  useProjectSlugForRequests: () => "test-project",
  useSlugs: () => ({ orgSlug: "org", projectSlug: "test-project" }),
}));

vi.mock("nuqs", () => ({
  useQueryState: (name: string) =>
    name === "step" ? [mocks.step, vi.fn()] : [null, vi.fn()],
}));

vi.mock("@/components/shadow-mcp/ShadowMCPPolicyServerSelector", () => ({
  ShadowMCPPolicyServerSelector: () => null,
}));

vi.mock("@gram/client/react-query/riskCreatePolicy.js", () => ({
  useRiskCreatePolicyMutation: () => ({ isPending: false, mutate: vi.fn() }),
}));

vi.mock("@gram/client/react-query/riskPoliciesUpdate.js", () => ({
  useRiskPoliciesUpdateMutation: () => ({ isPending: false, mutate: vi.fn() }),
}));

vi.mock("@gram/client/react-query/riskListMcpPlatformToolsets.js", () => ({
  useRiskListMcpPlatformToolsets: () => ({
    data: {
      toolsets: [
        {
          id: "33333333-3333-4333-8333-333333333333",
          name: "Speakeasy assistant tools",
          slug: "assistants",
          tools: [
            {
              annotations: { destructiveHint: true },
              name: "forgetMemory",
            },
            {
              annotations: { readOnlyHint: true },
              name: "recallMemory",
            },
          ],
        },
      ],
    },
    isLoading: false,
    isError: false,
  }),
}));
vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: () => ({
    data: {
      mcpServers: [
        // Listed before "Support MCP" and has no tools, so a focus-tracking
        // regression (falling back to the first server in the list instead
        // of staying on the one just deselected) lands here and is visible
        // as an empty tool list rather than silently matching by luck.
        {
          id: "22222222-2222-4222-8222-222222222222",
          name: "Billing MCP",
          toolsetId: "toolset-2",
        },
        {
          id: "11111111-1111-4111-8111-111111111111",
          name: "Support MCP",
          toolsetId: "toolset-1",
        },
        // Remote-backed: its tools come from discovered metadata, and none
        // have been discovered yet.
        {
          id: "44444444-4444-4444-8444-444444444444",
          name: "Docs MCP",
          slug: "docs-mcp",
          remoteMcpServerId: "remote-1",
        },
        // Tunneled: its tools come from discovered metadata too.
        {
          id: "55555555-5555-4555-8555-555555555555",
          name: "Tunnel MCP",
          slug: "tunnel-mcp",
          tunneledMcpServerId: "tunnel-1",
        },
        // Unproxied: never records tool metadata, so it can't be discovered.
        {
          id: "88888888-8888-4888-8888-888888888888",
          name: "Vendor MCP",
          slug: "vendor-mcp",
          unproxiedMcpServerId: "unproxied-1",
        },
        // Remote-backed, but its tool metadata query fails (see the
        // listMcpServerToolMetadata mock below).
        {
          id: "66666666-6666-4666-8666-666666666666",
          name: "Wiki MCP",
          slug: "wiki-mcp",
          remoteMcpServerId: "remote-2",
        },
        ...mocks.extraMcpServers,
      ],
    },
    isLoading: false,
    isError: false,
  }),
}));

vi.mock("@gram/client/react-query/listMcpServerToolMetadata.js", () => ({
  buildListMcpServerToolMetadataQuery: (
    _client: unknown,
    request: { mcpServerId: string },
  ) => ({
    queryKey: ["listMcpServerToolMetadata", request.mcpServerId],
    queryFn: async () => {
      if (request.mcpServerId === "66666666-6666-4666-8666-666666666666") {
        throw new Error("tool metadata unavailable");
      }
      return { tools: [] };
    },
  }),
}));

vi.mock("@gram/client/react-query/metaMcpServers.js", () => ({
  useMetaMcpServers: () => ({
    data: {
      metaMcpServers: [
        { id: "gateway-1", name: "Support gateway", memberCount: 1 },
        ...mocks.extraMetaMcpServers,
      ],
    },
    isLoading: false,
    isError: false,
  }),
}));

vi.mock("@gram/client/react-query/metaMcpMembers.js", () => ({
  useMetaMcpMembers: () => ({
    data: {
      members: [
        {
          mcpServerId: "11111111-1111-4111-8111-111111111111",
          mcpServerName: "Support MCP",
        },
      ],
    },
    isLoading: false,
    isError: false,
  }),
}));

vi.mock("@gram/client/react-query/listToolsets.js", () => ({
  useListToolsets: () => ({
    data: {
      toolsets: [
        {
          id: "toolset-2",
          name: "Billing tools",
          tools: [],
        },
        {
          id: "toolset-1",
          name: "Support tools",
          tools: [
            {
              annotations: { destructiveHint: true },
              id: "tool-1",
              name: "deleteTicket",
              toolUrn: "tools:deleteTicket",
              type: "http",
            },
            {
              annotations: { readOnlyHint: true },
              id: "tool-2",
              name: "listTickets",
              toolUrn: "tools:listTickets",
              type: "http",
            },
          ],
        },
      ],
    },
    isLoading: false,
    isError: false,
  }),
}));

vi.mock("@/hooks/useToolMetadata", () => ({
  useToolMetadata: () => ({
    metadataByTool: {},
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/riskCategories.js", () => ({
  useRiskCategories: () => ({
    data: { categories: CATEGORIES },
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));

vi.mock("./detection-rules-data", () => ({
  useDetectionRulesStore: () => ({ customRules: [] }),
}));

vi.mock("./use-cel-status", () => ({
  useCelStatus: () => ({ kind: "valid" }),
}));

vi.mock("./use-cel-engine", () => ({
  useCelEngine: () => ({ status: "loading" }),
}));

vi.mock("./PolicyCenter", () => ({
  ActionPicker: ({ formAction }: { formAction: string }) => (
    <output data-testid="selected-policy-action">{formAction}</output>
  ),
  CustomizeRulesSheet: () => null,
  PolicyAudiencePicker: () => null,
  RuleSelectList: () => null,
  ScopeCard: () => null,
}));

vi.mock("./DetectorCard", () => ({
  DetectorCard: () => null,
}));

vi.mock("@/pages/chatLogs/ChatTranscript", () => ({
  ChatTranscript: () => null,
}));

vi.mock("@/pages/chatLogs/transcript", () => ({
  buildDisplayItems: () => [],
  buildTranscript: () => [],
}));

vi.mock("@/pages/chatLogs/useChatTranscript", () => ({
  useChatTranscript: () => ({ messages: [] }),
}));

vi.mock("@/pages/chatLogs/claudeUsage", () => ({
  formatUsageCost: () => "$0.00",
}));

function category(
  key: string,
  label: string,
  overrides: Partial<RiskCategoryDefinition> = {},
): RiskCategoryDefinition {
  return {
    key,
    label,
    recommendedScopeApplicable: true,
    recommendedScopeInclude: "",
    recommendedScopeExempt: "",
    recommendedScopeRationale: "",
    ...overrides,
  } as RiskCategoryDefinition;
}

// Three selected categories: one with a registry recommendation, one with
// neither a recommendation nor a stored scope, and custom rules, which the
// registry synthesises as applicable-but-empty.
const CATEGORIES: RiskCategoryDefinition[] = [
  category("secrets", "Secrets", {
    recommendedScopeInclude: 'kind == "tool_response"',
  }),
  category("shadow_mcp", "Shadow AI"),
  category("custom", "Custom rules"),
  category("account_identity", "Account identity", {
    recommendedScopeApplicable: false,
  }),
];

function policy(overrides: Partial<RiskPolicy> = {}): RiskPolicy {
  return {
    name: "Policy",
    action: "flag",
    audiencePrincipalUrns: ["user:all"],
    audienceType: "everyone",
    autoName: false,
    createdAt: new Date("2026-01-01T10:00:00Z"),
    enabled: true,
    id: "policy-1",
    policyType: "standard",
    projectId: "project-1",
    score: 5,
    sources: ["gitleaks", "shadow_mcp"],
    customRuleIds: ["rule-1"],
    updatedAt: new Date("2026-01-01T10:00:00Z"),
    version: 1,
    ...overrides,
  };
}

function testQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function renderEditor(p: RiskPolicy | null, readOnly = false) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={testQueryClient()}>
        <TooltipProvider>
          <PolicyReadOnlyContext.Provider
            value={readOnly ? authz.org("org-1").admin() : null}
          >
            <StandardPolicyEditor policy={p} />
          </PolicyReadOnlyContext.Provider>
        </TooltipProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

function ScopePickerHarness({
  initial,
}: {
  initial?: PolicyMCPScopeValue;
}): JSX.Element {
  const [queryClient] = useState(testQueryClient);
  const [value, setValue] = useState<PolicyMCPScopeValue>(
    initial ?? {
      mode: "mcp",
      allServers: false,
      toolAnnotations: [],
      servers: [],
    },
  );

  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <TooltipProvider>
          <PolicyMCPScopePicker
            value={value}
            onChange={setValue}
            action="flag"
          />
          <output data-testid="mcp-scope-payload">
            {JSON.stringify(policyMCPScopePayload(value))}
          </output>
        </TooltipProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// Inspect rows start collapsed; open every one to reach its checkboxes.
function openInspectRows(): void {
  for (const toggle of screen.queryAllByRole("switch", {
    name: /^Customize /,
  })) {
    if (toggle.getAttribute("aria-checked") === "false")
      fireEvent.click(toggle);
  }
}

function checkbox(name: string): HTMLElement {
  return screen.getByRole("checkbox", { name });
}

describe("StandardPolicyEditor scope rows", () => {
  afterEach(cleanup);

  beforeEach(() => {
    mocks.flagResult.mockReturnValue({ status: "enabled" });
    mocks.hooksStatus.mockReturnValue(HOOKS_CONFIGURED);
    mocks.step = "scope";
    vi.mocked(useSdkClient).mockReturnValue({
      access: { listShadowMCPInventory: vi.fn() },
    } as unknown as ReturnType<typeof useSdkClient>);
  });

  it.each<FeatureFlagResult>([
    { status: "disabled" },
    { status: "loading" },
    { status: "missing" },
    { status: "error" },
  ])("hides the MCP scope picker when the flag is $status", (flag) => {
    mocks.flagResult.mockReturnValue(flag);

    renderEditor(policy());

    expect(screen.queryByText("Specific MCP servers")).toBeNull();
    expect(screen.getByText("Secrets")).toBeTruthy();
  });

  it("keeps the MCP scope picker for a stored scope when the flag is off", () => {
    mocks.flagResult.mockReturnValue({ status: "disabled" });

    renderEditor(
      policy({
        mcpScope: {
          allServers: false,
          toolAnnotations: [],
          servers: [{ mcpServerId: "11111111-1111-4111-8111-111111111111" }],
        },
      }),
    );

    expect(screen.getByText("Specific MCP servers")).toBeTruthy();
  });

  it("keeps the picker after a stored scope is switched back to everywhere", () => {
    mocks.flagResult.mockReturnValue({ status: "disabled" });

    renderEditor(
      policy({
        mcpScope: {
          allServers: false,
          toolAnnotations: [],
          servers: [{ mcpServerId: "11111111-1111-4111-8111-111111111111" }],
        },
      }),
    );
    fireEvent.click(screen.getByText("Client sessions"));

    expect(screen.getByText("Specific MCP servers")).toBeTruthy();
  });

  it("shows a hint instead of an empty card when the picker is hidden and no detector is enabled", () => {
    mocks.flagResult.mockReturnValue({ status: "disabled" });

    renderEditor(policy({ sources: [], customRuleIds: [] }));

    expect(screen.queryByText("Specific MCP servers")).toBeNull();
    expect(
      screen.getByText("Scope options appear here once you enable a detector."),
    ).toBeTruthy();
  });

  it("keeps the picker for an in-progress MCP draft when the flag becomes unavailable", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    mocks.flagResult.mockReturnValue({ status: "error" });
    // Any picker edit re-renders the step under the now-unavailable flag.
    const server = screen.getByRole("checkbox", { name: "Support MCP" });
    fireEvent.click(server);

    await waitFor(() => {
      expect(
        screen
          .getByRole("checkbox", { name: "Support MCP" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
  });
  it("coerces warn to block when switching to MCP scope", () => {
    renderEditor(
      policy({
        action: "warn",
        sources: ["gitleaks"],
        mcpScope: undefined,
      }),
    );

    mocks.step = "action";
    fireEvent.click(screen.getByText("Specific MCP servers"));

    expect(screen.getByTestId("selected-policy-action").textContent).toBe(
      "block",
    );
  });

  it("shows every detector's recommended traffic, locked until customized", () => {
    renderEditor(policy());

    expect(screen.getByText("Secrets")).toBeTruthy();
    expect(screen.getByText("Shadow AI")).toBeTruthy();
    expect(screen.getByText("Custom rules")).toBeTruthy();
    expect(checkbox("Secrets: Tool results").getAttribute("aria-checked")).toBe(
      "true",
    );
    expect(
      checkbox("Secrets: What people type").getAttribute("aria-checked"),
    ).toBe("false");
    expect(checkbox("Secrets: Tool results").hasAttribute("disabled")).toBe(
      true,
    );
    expect(
      screen
        .getByRole("switch", { name: "Customize Secrets" })
        .getAttribute("aria-checked"),
    ).toBe("false");
    expect(screen.queryByText(/customized/)).toBeNull();
  });

  it("keeps the recommendation toggle in the detector column", () => {
    renderEditor(policy());

    expect(screen.queryByText("Customize")).toBeNull();
    const toggle = screen.getByRole("switch", { name: "Customize Secrets" });
    const detectorCell = toggle.parentElement?.parentElement;
    expect(detectorCell?.textContent).toContain("Secrets");
    expect(toggle.parentElement?.textContent).toContain("Recommended");

    fireEvent.click(toggle);
    expect(toggle.parentElement?.textContent).toContain("Customized");
    fireEvent.click(toggle);
    expect(toggle.parentElement?.textContent).toContain("Recommended");
  });

  it("unlocks a detector when customized and resets it when switched off", () => {
    renderEditor(policy());

    const toggle = screen.getByRole("switch", { name: "Customize Secrets" });
    fireEvent.click(toggle);
    expect(checkbox("Secrets: Tool results").hasAttribute("disabled")).toBe(
      false,
    );
    expect(screen.getByText("1 customized")).toBeTruthy();

    fireEvent.click(checkbox("Secrets: What people type"));
    expect(
      checkbox("Secrets: What people type").getAttribute("aria-checked"),
    ).toBe("true");

    fireEvent.click(toggle);
    expect(
      checkbox("Secrets: What people type").getAttribute("aria-checked"),
    ).toBe("false");
    expect(checkbox("Secrets: What people type").hasAttribute("disabled")).toBe(
      true,
    );
    expect(screen.queryByText(/customized/)).toBeNull();
  });

  it("stays customized after a surface is toggled off and back on", () => {
    renderEditor(policy());

    openInspectRows();
    fireEvent.click(checkbox("Secrets: What people type"));
    fireEvent.click(checkbox("Secrets: What people type"));

    expect(
      screen
        .getByRole("switch", { name: "Customize Secrets" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(checkbox("Secrets: Tool results").getAttribute("aria-checked")).toBe(
      "true",
    );
  });

  it("resets every detector with Reset all", () => {
    renderEditor(policy());

    openInspectRows();
    fireEvent.click(checkbox("Secrets: What people type"));
    fireEvent.click(screen.getByRole("button", { name: "Reset all" }));

    expect(screen.queryByText(/customized/)).toBeNull();
    expect(
      checkbox("Secrets: What people type").getAttribute("aria-checked"),
    ).toBe("false");
  });

  it("treats an empty kind list as no traffic, not the unrestricted recommendation", () => {
    renderEditor(
      policy({
        detectionScopes: [
          {
            category: "shadow_mcp",
            scopeInclude: "kind in []",
            scopeExempt: "",
          },
        ],
      }),
    );

    expect(
      screen.getByText("Select at least one kind of traffic."),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("switch", { name: "Customize Shadow AI" })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });

  it("lets an invalid row be fixed from its checkboxes", () => {
    renderEditor(
      policy({
        detectionScopes: [
          {
            category: "secrets",
            scopeInclude: 'kind == "user_message"',
            scopeExempt: "",
          },
        ],
      }),
    );

    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(
      screen.getByText("Select tool calls, tool results or both."),
    ).toBeTruthy();
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Secrets: Tool calls" }),
    );

    expect(
      screen.queryByText("Select tool calls, tool results or both."),
    ).toBeNull();
    expect(
      screen.getByRole("checkbox", { name: "Secrets: Tool calls" }),
    ).toBeTruthy();
  });

  it("keeps the final inspection surface selected", () => {
    renderEditor(policy());

    openInspectRows();
    const response = screen.getByRole("checkbox", {
      name: "Secrets: Tool results",
    });
    expect(response.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(response);
    expect(response.getAttribute("aria-checked")).toBe("true");
  });

  it("disables surfaces outside an MCP call without disabling tool results", () => {
    renderEditor(policy());

    fireEvent.click(screen.getByText("Specific MCP servers"));
    openInspectRows();

    expect(
      screen
        .getByRole("checkbox", { name: "Secrets: What people type" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen
        .getByRole("checkbox", { name: "Secrets: Agent replies" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen
        .getByRole("checkbox", { name: "Secrets: Tool results" })
        .hasAttribute("disabled"),
    ).toBe(false);
    expect(screen.getByText(/aren't part of an MCP call/)).toBeTruthy();
  });

  it("renders inapplicable detectors without editable inspection surfaces", () => {
    renderEditor(
      policy({
        sources: ["account_identity"],
        customRuleIds: [],
      }),
    );

    expect(
      screen.getByText("Checks the whole session, not individual messages."),
    ).toBeTruthy();
    expect(
      screen.queryByRole("switch", { name: "Customize Account identity" }),
    ).toBeNull();
    expect(
      screen.queryByRole("checkbox", { name: /^Account identity:/ }),
    ).toBeNull();

    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(
      screen.getByText("Checks the whole session, not individual messages."),
    ).toBeTruthy();
    expect(
      screen.queryByRole("checkbox", { name: /^Account identity:/ }),
    ).toBeNull();
  });

  it("keeps a server in scope as a wildcard when its last tool is unchecked", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    const server = screen.getByRole("checkbox", { name: "Support MCP" });
    fireEvent.click(server);
    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("true");
    });

    // "Support MCP" has two tools in the fixture: unchecking both empties
    // the tool list, which must not drop the server from scope.
    fireEvent.click(screen.getByRole("checkbox", { name: "deleteTicket" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "listTickets" }));

    expect(server.getAttribute("aria-checked")).toBe("true");
    await waitFor(() => {
      expect(
        screen
          .getByRole("checkbox", { name: "deleteTicket" })
          .getAttribute("aria-checked"),
      ).toBe("true");
      expect(
        screen
          .getByRole("checkbox", { name: "listTickets" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
    expect(screen.getByText(/All tools, unconditionally/)).toBeTruthy();
  });

  it("drops a rule-mode server when its sole rule-matching tool is unchecked, instead of wildcarding", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    fireEvent.click(
      screen.getByRole("button", { name: "Tool rule: All tools" }),
    );
    // Defaults the rule to destructiveHint, which in this fixture matches
    // only "deleteTicket" — genuinely narrower than "every tool".
    fireEvent.click(screen.getByText("Tools with MCP annotations"));
    fireEvent.click(screen.getByRole("button", { name: "Done" }));

    const server = screen.getByRole("checkbox", { name: "Support MCP" });
    fireEvent.click(server);
    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("true");
    });
    await waitFor(() => {
      expect(
        screen
          .getByRole("checkbox", { name: "deleteTicket" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
    expect(
      screen
        .getByRole("checkbox", { name: "listTickets" })
        .getAttribute("aria-checked"),
    ).toBe("false");

    fireEvent.click(screen.getByRole("checkbox", { name: "deleteTicket" }));

    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("false");
    });
  });

  it("drops a custom-selection server when its last tool is unchecked while a top-level rule is set, instead of saving a tool list the backend rejects", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    fireEvent.click(
      screen.getByRole("button", { name: "Tool rule: All tools" }),
    );
    fireEvent.click(screen.getByText("Tools with MCP annotations"));
    fireEvent.click(screen.getByRole("button", { name: "Done" }));

    // Pick a tool the rule (destructiveHint) does NOT match, so this stays a
    // "custom" selection instead of being recognized as tracking the rule.
    fireEvent.click(screen.getByRole("button", { name: /Support MCP/ }));
    const tool = screen.getByRole("checkbox", { name: "listTickets" });
    fireEvent.click(tool);
    await waitFor(() => {
      expect(tool.getAttribute("aria-checked")).toBe("true");
    });

    // NormalizeMCPScope rejects an empty tool list on a server when the
    // scope has a top-level rule, so wildcarding here (as a plain custom
    // selection normally would) would only fail at save time.
    fireEvent.click(tool);

    await waitFor(() => {
      expect(
        screen
          .getByRole("checkbox", { name: "Support MCP" })
          .getAttribute("aria-checked"),
      ).toBe("false");
    });
  });

  it("renders a stored ['*'] tool list as the wildcard, not a custom selection with a phantom tool", () => {
    renderEditor(
      policy({
        sources: ["gitleaks"],
        mcpScope: {
          allServers: false,
          toolAnnotations: [],
          servers: [
            {
              mcpServerId: "11111111-1111-4111-8111-111111111111",
              tools: ["*"],
            },
          ],
        },
      }),
    );

    fireEvent.click(screen.getByText("Specific MCP servers"));

    expect(
      screen
        .getByRole("checkbox", { name: "Support MCP" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(screen.getByText(/All tools, unconditionally/)).toBeTruthy();
    expect(screen.queryByText(/^Custom ·/)).toBeNull();
  });

  it("stops counting a wildcard server with no discovered tools once an annotation rule is set", async () => {
    renderEditor(
      policy({
        sources: ["gitleaks"],
        mcpScope: {
          allServers: false,
          toolAnnotations: [],
          servers: [
            {
              mcpServerId: "44444444-4444-4444-8444-444444444444",
              tools: ["*"],
            },
          ],
        },
      }),
    );

    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(
      await screen.findByText(
        "1 servers · 0 tools in scope · all tools on 1 server with no discovered tools",
      ),
    ).toBeTruthy();

    // The backend rejects a wildcard under an annotation rule, and the pane
    // already says the rule matches nothing here, so the footer must agree.
    fireEvent.click(
      screen.getByRole("button", { name: "Tool rule: All tools" }),
    );
    fireEvent.click(screen.getByText("Tools with MCP annotations"));
    fireEvent.click(screen.getByRole("button", { name: "Done" }));

    expect(screen.getByText("1 servers · 0 tools in scope")).toBeTruthy();
  });

  it("keeps the pane on the deselected server so its tools stay pickable", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    const server = screen.getByRole("checkbox", { name: "Support MCP" });
    fireEvent.click(server);
    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("true");
    });

    // Deselect via the server's own checkbox, the same interaction reported
    // as broken: without focus tracking, the pane falls back to the first
    // server in the list ("Billing MCP", which has no tools) instead of
    // staying on "Support MCP", stranding its tools out of view.
    fireEvent.click(server);
    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("false");
    });
    expect(screen.queryByText("This server has no tools yet.")).toBeNull();

    const tool = screen.getByRole("checkbox", { name: "deleteTicket" });
    fireEvent.click(tool);
    await waitFor(() => {
      expect(tool.getAttribute("aria-checked")).toBe("true");
    });
    expect(server.getAttribute("aria-checked")).not.toBe("false");
  });

  it("preserves server selection across mode switches", async () => {
    renderEditor(policy({ sources: ["gitleaks"] }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    const server = screen.getByRole("checkbox", { name: "Support MCP" });
    fireEvent.click(server);
    await waitFor(() => {
      expect(server.getAttribute("aria-checked")).toBe("true");
    });

    fireEvent.click(screen.getByText("Client sessions"));
    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(
      screen
        .getByRole("checkbox", { name: "Support MCP" })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });

  it("preserves custom CEL across mode switches", () => {
    const expression = 'content.contains("access token")';
    renderEditor(
      policy({
        sources: ["gitleaks"],
        detectionScopes: [
          { category: "secrets", scopeInclude: expression, scopeExempt: "" },
        ],
      }),
    );

    openInspectRows();
    fireEvent.click(screen.getAllByRole("button", { name: "Edit as CEL" })[0]!);
    expect(screen.getByText(expression)).toBeTruthy();
    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(screen.queryByText(expression)).toBeNull();
    fireEvent.click(screen.getByText("Client sessions"));
    expect(screen.getByText(expression)).toBeTruthy();
  });

  it("shows stored CEL scope to a read-only viewer without editing controls", () => {
    const include = 'content.contains("access token")';
    const exempt = 'kind == "tool_response"';
    renderEditor(
      policy({
        sources: ["gitleaks"],
        detectionScopes: [
          { category: "secrets", scopeInclude: include, scopeExempt: exempt },
        ],
      }),
      true,
    );

    expect(screen.getByText(include)).toBeTruthy();
    expect(screen.getByText(exempt)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Edit as CEL" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Edit expression" }),
    ).toBeNull();
  });

  it("configures the global annotation rule", () => {
    renderEditor(policy());

    fireEvent.click(screen.getByText("Specific MCP servers"));
    fireEvent.click(
      screen.getByRole("button", { name: "Tool rule: All tools" }),
    );
    fireEvent.click(screen.getByText("Tools with MCP annotations"));

    expect(
      screen
        .getByRole("checkbox", { name: /^Destructive/ })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });

  it("shows the block latency note in MCP mode", () => {
    renderEditor(policy({ action: "block" }));

    fireEvent.click(screen.getByText("Specific MCP servers"));
    expect(
      screen.getByText(
        "Block runs before each matching call. Detector time adds to call latency.",
      ),
    ).toBeTruthy();
  });
});

describe("StandardPolicyEditor scope choice", () => {
  afterEach(cleanup);

  beforeEach(() => {
    mocks.flagResult.mockReturnValue({ status: "enabled" });
    mocks.hooksStatus.mockReturnValue(HOOKS_CONFIGURED);
    mocks.step = "scope";
    vi.mocked(useSdkClient).mockReturnValue({
      access: { listShadowMCPInventory: vi.fn() },
    } as unknown as ReturnType<typeof useSdkClient>);
  });

  it("starts a new policy with no scope chosen and nothing else on the step", () => {
    renderEditor(null);

    expect(screen.getByRole("radio", { name: "Client sessions" })).toBeTruthy();
    expect(
      screen.getByRole("radio", { name: "Specific MCP servers" }),
    ).toBeTruthy();
    expect(
      screen.getByText("Choose where this policy applies to continue."),
    ).toBeTruthy();
    expect(screen.queryByText("Inspect")).toBeNull();
    expect(screen.queryByText("Servers")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it("reveals the step once Client sessions is chosen", () => {
    renderEditor(null);

    fireEvent.click(screen.getByText("Client sessions"));

    expect(
      screen.queryByText("Choose where this policy applies to continue."),
    ).toBeNull();
    expect(screen.queryByText("Servers")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(false);
  });

  it("reveals the server picker once Specific MCP servers is chosen", async () => {
    renderEditor(null);

    fireEvent.click(screen.getByText("Specific MCP servers"));

    expect(screen.getByText("Servers")).toBeTruthy();
    expect(
      screen.getByText(
        "Select at least one MCP server or apply the policy to all servers.",
      ),
    ).toBeTruthy();
    // Continue follows scope completeness, not just the mode choice.
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);

    fireEvent.click(screen.getByRole("checkbox", { name: "Support MCP" }));

    await waitFor(() => {
      expect(
        screen
          .getByRole("button", { name: "Continue" })
          .hasAttribute("disabled"),
      ).toBe(false);
    });
  });

  it("preselects the stored scope when editing", () => {
    renderEditor(policy());

    expect(
      screen
        .getByRole("radio", { name: "Client sessions" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(screen.getByText("Secrets")).toBeTruthy();
  });

  it("offers only Client sessions when the flag is off and takes it for a new policy", async () => {
    mocks.flagResult.mockReturnValue({ status: "disabled" });

    renderEditor(null);

    expect(screen.queryByText("Specific MCP servers")).toBeNull();
    await waitFor(() => {
      expect(
        screen
          .getByRole("radio", { name: "Client sessions" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
  });
});

describe("StandardPolicyEditor hooks availability", () => {
  afterEach(cleanup);

  beforeEach(() => {
    mocks.flagResult.mockReturnValue({ status: "enabled" });
    mocks.hooksStatus.mockReturnValue(HOOKS_UNCONFIGURED);
    mocks.step = "scope";
    vi.mocked(useSdkClient).mockReturnValue({
      access: { listShadowMCPInventory: vi.fn() },
    } as unknown as ReturnType<typeof useSdkClient>);
  });

  it("hides Client sessions and goes straight to MCP scope when hooks are not configured", async () => {
    renderEditor(null);

    expect(screen.queryByRole("radio", { name: "Client sessions" })).toBeNull();
    await waitFor(() => {
      expect(
        screen
          .getByRole("radio", { name: "Specific MCP servers" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
    expect(screen.getByText("Servers")).toBeTruthy();
    expect(
      screen.getByText(/Client sessions become available once/),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Set up hooks" })).toBeTruthy();
  });

  it("re-scopes a stored Client sessions policy to MCP when hooks are not configured", async () => {
    renderEditor(policy());

    await waitFor(() => {
      expect(
        screen
          .getByRole("radio", { name: "Specific MCP servers" })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });
    expect(screen.queryByRole("radio", { name: "Client sessions" })).toBeNull();
  });

  it("shows an empty state when neither hooks nor MCP scoping are available", () => {
    mocks.flagResult.mockReturnValue({ status: "disabled" });

    renderEditor(null);

    expect(screen.getByText("Nothing to apply this policy to")).toBeTruthy();
    expect(screen.queryByRole("radio")).toBeNull();
    expect(
      screen.queryByText("Choose where this policy applies to continue."),
    ).toBeNull();
  });

  it("offers no cards until the hooks status has loaded", () => {
    mocks.hooksStatus.mockReturnValue({
      data: undefined,
      isPending: true,
      isSuccess: false,
      isError: false,
    });

    renderEditor(null);

    expect(screen.queryByRole("radio")).toBeNull();
    expect(
      screen.queryByText("Choose where this policy applies to continue."),
    ).toBeNull();
  });

  it("re-reads the hooks status after the setup dialog closes", async () => {
    mocks.refetchHooksStatus.mockReset();
    renderEditor(null);

    await waitFor(() => {
      expect(
        screen.getByRole("radio", { name: "Specific MCP servers" }),
      ).toBeTruthy();
    });
    fireEvent.click(screen.getByRole("button", { name: "Set up hooks" }));
    fireEvent.click(screen.getByRole("button", { name: "Close hooks setup" }));

    expect(mocks.refetchHooksStatus).toHaveBeenCalledTimes(1);
  });

  it("offers no cards and asks for a retry when the hooks status cannot be read", () => {
    const refetch = vi.fn();
    mocks.hooksStatus.mockReturnValue({
      data: undefined,
      isPending: false,
      isSuccess: false,
      isError: true,
      refetch,
    });

    renderEditor(null);

    expect(screen.queryByRole("radio")).toBeNull();
    expect(
      screen.getByText("Could not check whether hooks are configured."),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(refetch).toHaveBeenCalledTimes(1);
  });
});

describe("PolicyMCPScopePicker all-server selection", () => {
  afterEach(cleanup);

  it("drops a selected gateway before producing an all-server payload", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("checkbox", { name: "Support gateway" }));
    expect(
      screen
        .getByRole("checkbox", { name: "Support gateway" })
        .getAttribute("aria-checked"),
    ).toBe("true");

    fireEvent.click(screen.getByRole("checkbox", { name: "All MCP servers" }));

    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: true,
      toolAnnotations: [],
      servers: [],
    });
  });

  it("cherry-picks a tool on a server that is not yet in scope", () => {
    render(<ScopePickerHarness />);

    // Focus the server row (not its checkbox, which would select it) before
    // picking a tool — the pane otherwise defaults to the first server in
    // the list, which is not this one.
    fireEvent.click(screen.getByRole("button", { name: /Support MCP/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: "listTickets" }));

    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: false,
      toolAnnotations: [],
      servers: [
        {
          mcpServerId: "11111111-1111-4111-8111-111111111111",
          tools: ["listTickets"],
        },
      ],
    });
  });

  it("selects individual Platform MCP tools", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(
      screen.getByRole("button", { name: /Speakeasy assistant tools/ }),
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "recallMemory" }));

    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: false,
      toolAnnotations: [],
      servers: [
        {
          mcpServerId: "33333333-3333-4333-8333-333333333333",
          tools: ["recallMemory"],
        },
      ],
    });
  });

  it("includes Platform MCP toolsets in all-server selection", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("checkbox", { name: "All MCP servers" }));

    expect(
      screen
        .getByRole("checkbox", { name: "Speakeasy assistant tools" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: true,
      toolAnnotations: [],
      servers: [],
    });
  });

  it("explains discovery and the all-tools scope for a server with no discovered tools", async () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("button", { name: /Docs MCP/ }));

    expect(
      await screen.findByText(/^No tools discovered yet\. MCP tools need/),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Selecting no tools puts every tool on this server in policy scope, including tools discovered later.",
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Discover tools on Docs MCP" })
        .getAttribute("href"),
    ).toBe("/org/projects/test-project/mcp/docs-mcp/inspect");
  });

  it("says when a policy names tools the server has not discovered yet", async () => {
    render(
      <ScopePickerHarness
        initial={{
          mode: "mcp",
          allServers: false,
          toolAnnotations: [],
          servers: [
            {
              mcpServerId: "44444444-4444-4444-8444-444444444444",
              tools: ["send_message"],
            },
          ],
        }}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: /Docs MCP/ }));

    expect(
      await screen.findByText("Custom · 1 tool, not discovered yet"),
    ).toBeTruthy();
    expect(screen.getByText("0 tools discovered")).toBeTruthy();
    expect(screen.queryByText(/^Custom · 1 of 0/)).toBeNull();
  });

  it("counts a selected server with no discovered tools as all tools in scope", async () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("checkbox", { name: "Docs MCP" }));

    expect(
      await screen.findByText(
        "1 servers · 0 tools in scope · all tools on 1 server with no discovered tools",
      ),
    ).toBeTruthy();
    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: false,
      toolAnnotations: [],
      servers: [{ mcpServerId: "44444444-4444-4444-8444-444444444444" }],
    });
  });

  it("warns that an annotation rule matches nothing until tools are discovered", async () => {
    render(<ScopePickerHarness />);

    fireEvent.click(
      screen.getByRole("button", { name: "Tool rule: All tools" }),
    );
    fireEvent.click(screen.getByText("Tools with MCP annotations"));
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Docs MCP" }));

    expect(
      await screen.findByText(
        "The tool rule matches tools by their discovered annotations, so it matches nothing on this server until its tools are discovered.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("1 servers · 0 tools in scope")).toBeTruthy();
  });

  it("reports a failed tool load instead of claiming no tools were discovered", async () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("button", { name: /Wiki MCP/ }));

    expect(
      await screen.findByText("Couldn't load tools for this server."),
    ).toBeTruthy();
    expect(screen.queryByText(/No tools discovered yet/)).toBeNull();
    expect(screen.queryByRole("link", { name: /Discover tools/ })).toBeNull();

    fireEvent.click(screen.getByRole("checkbox", { name: "Wiki MCP" }));
    expect(screen.getByText("1 servers · 0 tools in scope")).toBeTruthy();
  });

  it("does not describe toolset-backed servers as undiscovered", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("button", { name: /Billing MCP/ }));

    expect(screen.getByText("This server has no tools yet.")).toBeTruthy();
    expect(
      screen.getByText(
        "Selecting no tools puts every tool on this server in policy scope, including tools added later.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/No tools discovered yet/)).toBeNull();
    expect(screen.queryByRole("link", { name: /Discover tools/ })).toBeNull();
  });

  it("points tunneled servers with no discovered tools at Inspect discovery", async () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("button", { name: /Tunnel MCP/ }));

    expect(
      await screen.findByText(/^No tools discovered yet\. MCP tools need/),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Discover tools on Tunnel MCP" })
        .getAttribute("href"),
    ).toBe("/org/projects/test-project/mcp/tunnel-mcp/inspect");
  });

  it("does not point servers that never record tools at discovery", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("button", { name: /Vendor MCP/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Vendor MCP" }));

    expect(
      screen.getByText(
        "Tools on this server can't be listed, so they can't be picked individually.",
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Discover tools/ })).toBeNull();
    expect(screen.getByText("1 servers · 0 tools in scope")).toBeTruthy();
  });

  it("clears every server when All MCP servers is unchecked", () => {
    render(<ScopePickerHarness />);

    fireEvent.click(screen.getByRole("checkbox", { name: "All MCP servers" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "All MCP servers" }));

    expect(
      JSON.parse(screen.getByTestId("mcp-scope-payload").textContent ?? "null"),
    ).toEqual({
      allServers: false,
      toolAnnotations: [],
      servers: [],
    });
  });

  it("disambiguates duplicate server display names by slug and gateways by id", () => {
    mocks.extraMcpServers = [
      {
        id: "77777777-7777-4777-8777-777777777771",
        name: "Linear",
        slug: "linear",
        remoteMcpServerId: "remote-3",
      },
      {
        id: "77777777-7777-4777-8777-777777777772",
        name: "Linear",
        slug: "eng-linear",
        remoteMcpServerId: "remote-4",
      },
    ];
    mocks.extraMetaMcpServers = [
      { id: "gateway-2", name: "Support gateway", memberCount: 2 },
    ];
    try {
      render(<ScopePickerHarness />);

      expect(
        screen.getByRole("checkbox", { name: "Linear (linear)" }),
      ).toBeTruthy();
      expect(
        screen.getByRole("checkbox", { name: "Linear (eng-linear)" }),
      ).toBeTruthy();
      expect(
        screen.getByRole("checkbox", { name: "Support gateway (gateway-1)" }),
      ).toBeTruthy();
      expect(
        screen.getByRole("checkbox", { name: "Support gateway (gateway-2)" }),
      ).toBeTruthy();
      // Servers with unique names keep their plain name as their accessible label.
      expect(screen.getByRole("checkbox", { name: "Docs MCP" })).toBeTruthy();
    } finally {
      mocks.extraMcpServers = [];
      mocks.extraMetaMcpServers = [];
    }
  });
});

describe("MCP scope form conversion", () => {
  it("hydrates and serializes all-server annotation rules", () => {
    const value = policyMCPScopeValue({
      allServers: true,
      toolAnnotations: ["destructiveHint"],
      servers: [
        {
          mcpServerId: "11111111-1111-4111-8111-111111111111",
          tools: ["deleteTicket"],
        },
      ],
    });

    expect(value.mode).toBe("mcp");
    expect(policyMCPScopePayload(value)).toEqual({
      allServers: true,
      toolAnnotations: ["destructiveHint"],
      servers: [
        {
          mcpServerId: "11111111-1111-4111-8111-111111111111",
          tools: ["deleteTicket"],
        },
      ],
    });
  });

  it("serializes Client sessions as no MCP scope", () => {
    const value = policyMCPScopeValue({
      allServers: true,
      toolAnnotations: ["readOnlyHint"],
      servers: [],
    });

    expect(policyMCPScopePayload({ ...value, mode: "everywhere" })).toBeNull();
  });

  it("starts a new policy unset and hydrates a stored policy to a real mode", () => {
    const fresh = initialPolicyMCPScopeValue(null);
    expect(fresh.mode).toBe("unset");
    expect(policyMCPScopePayload(fresh)).toBeNull();
    expect(policyMCPScopeComplete(fresh)).toBe(false);

    expect(initialPolicyMCPScopeValue({ mcpScope: null }).mode).toBe(
      "everywhere",
    );
    expect(
      initialPolicyMCPScopeValue({
        mcpScope: { allServers: true, toolAnnotations: [], servers: [] },
      }).mode,
    ).toBe("mcp");
  });

  it("reports completeness and a summary per mode", () => {
    const base: PolicyMCPScopeValue = {
      mode: "mcp",
      allServers: false,
      toolAnnotations: [],
      servers: [],
    };

    expect(policyMCPScopeComplete({ ...base, mode: "everywhere" })).toBe(true);
    expect(policyMCPScopeComplete(base)).toBe(false);
    expect(policyMCPScopeComplete({ ...base, allServers: true })).toBe(true);
    expect(
      policyMCPScopeComplete({
        ...base,
        servers: [{ mcpServerId: "11111111-1111-4111-8111-111111111111" }],
      }),
    ).toBe(true);

    expect(policyScopeSummary({ ...base, mode: "everywhere" })).toBe(
      "Client sessions",
    );
    expect(policyScopeSummary({ ...base, allServers: true })).toBe(
      "Specific MCP servers · all servers",
    );
    expect(
      policyScopeSummary({
        ...base,
        servers: [{ mcpServerId: "11111111-1111-4111-8111-111111111111" }],
      }),
    ).toBe("Specific MCP servers · 1 server");
    expect(policyScopeSummary({ ...base, mode: "unset" })).toBe("Not chosen");
  });
});
