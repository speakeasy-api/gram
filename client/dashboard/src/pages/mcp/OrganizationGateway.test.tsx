import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/Tooltip";
import {
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
} from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { MemoryRouter, useSearchParams } from "react-router";
import type { ReactNode } from "react";

function render(ui: ReactNode, entry = "/") {
  return rtlRender(ui, {
    wrapper: ({ children }) => (
      <MemoryRouter initialEntries={[entry]}>{children}</MemoryRouter>
    ),
  });
}
const state = vi.hoisted(() => ({
  setOn: vi.fn(),
  error: false,
  admin: true,
  orgRead: true,
  projectRead: true,
  permissionsLoading: false,
  featuresLoading: false,
  gatewayLoading: false,
  available: true,
  projectGatewayServed: false,
  unavailableReason: "turned_off" as string | undefined,
  on: false as boolean | undefined,
  health: "on" as "pending" | "on" | "off",
}));
vi.mock("@/pages/mcp-sessions/connection-health/flag", () => ({
  useConnectionHealthFlag: () => state.health,
}));

const connectionAccess = vi.hoisted(() => ({
  value: "all" as "pending" | "none" | "own" | "all",
}));
vi.mock("@/pages/mcp-sessions/connection-health/access", async (original) => ({
  ...(await original<object>()),
  useConnectionHealthAccess: () => connectionAccess.value,
}));
vi.mock("@/components/sessions/ClientsAndSessionsTab", () => ({
  ClientsAndSessionsTab: ({
    gateway,
    issuerId,
    serverName,
  }: {
    gateway?: { projectId?: string; projectGatewayId?: string };
    issuerId?: string;
    serverName?: string;
  }) => {
    const [params] = useSearchParams();
    return (
      <div>
        Shared gateway connections<output>{params.toString()}</output>
        <span aria-label="Connections scope">{gateway?.projectId}</span>
        <span aria-label="Connections health ids">
          {gateway?.projectGatewayId ?? "none"}:{issuerId ?? "none"}:
          {serverName}
        </span>
      </div>
    );
  },
}));
vi.mock("./gateway/GatewayActivitySection", () => ({
  GatewayActivitySection: ({
    scope,
  }: {
    scope: { kind: string; projectId?: string };
  }) => (
    <div>
      Project gateway activity
      <output aria-label="Activity scope">
        {scope.kind}:{scope.projectId}
      </output>
    </div>
  ),
}));
vi.mock("@/components/page-templates", () => ({
  SettingsPage: ({
    children,
    primaryAction,
    renderHeader,
  }: {
    children: ReactNode;
    primaryAction: ReactNode;
    renderHeader?: (header: ReactNode) => ReactNode;
  }) => (
    <TooltipProvider>
      <div>
        {renderHeader ? renderHeader(primaryAction) : primaryAction}
        {children}
      </div>
    </TooltipProvider>
  ),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
    scope,
    level,
    resourceId,
  }: {
    children: ReactNode;
    scope: string;
    level: string;
    resourceId?: string;
  }) => {
    if (scope === "project:read") return state.projectRead ? children : null;
    if (scope !== "org:admin" || (state.admin && !state.permissionsLoading))
      return <>{children}</>;
    if (level === "component")
      return (
        <div
          aria-disabled="true"
          data-resource-id={resourceId}
          onClickCapture={(event) => {
            event.preventDefault();
            event.stopPropagation();
          }}
        >
          {children}
        </div>
      );
    return null;
  },
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string, resourceId: string) =>
      (scope === "org:admin" && resourceId === "test-org" && state.admin) ||
      (scope === "org:read" && resourceId === "test-org" && state.orgRead) ||
      (scope === "project:read" &&
        resourceId === "test-project" &&
        state.projectRead),
    isLoading: state.permissionsLoading,
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "test-org", slug: "test" }),
  useProject: () => ({ id: "test-project", slug: "sales", name: "Sales" }),
}));
vi.mock("@/contexts/Sdk", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/contexts/Sdk")>()),
  useProjectSlugForRequests: () => "sales",
}));
vi.mock("@gram/client/react-query/deviceAgentConfiguration.js", () => ({
  useDeviceAgentConfiguration: () => ({
    data: { config: { organization_gateway: "preferred" } },
  }),
}));
vi.mock("@/hooks/useIsCurrentOrganization", () => ({
  useIsCurrentOrganization: () => () => true,
}));
vi.mock("@/components/mcp/useOrganizationGatewaySetting", () => ({
  useOrganizationGatewaySetting: () => ({
    features: {
      data: {},
      error: state.error,
      isLoading: state.featuresLoading,
    },
    gateway: {
      isLoading: state.gatewayLoading,
      data:
        state.on && state.available
          ? {
              available: true,
              url: "https://api.example.test/mcp/gateway/test",
            }
          : { available: false, unavailableReason: state.unavailableReason },
    },
    on: state.on,
    setOn: state.setOn,
    isPending: false,
  }),
}));
vi.mock("@gram/client/react-query/projectGateway.js", () => ({
  useProjectGateway: () => ({
    isLoading: state.gatewayLoading,
    isFetching: false,
    error: null,
    refetch: vi.fn(),
    data:
      (state.on && state.available) || state.projectGatewayServed
        ? {
            available: true,
            url: "https://api.example.test/mcp/gateway/test/projects/sales",
            id: "project-gateway-id",
            userSessionIssuerId: "organization-issuer-id",
          }
        : { available: false, unavailableReason: state.unavailableReason },
  }),
}));
vi.mock(
  "@/components/mcp/organization-gateway-setting",
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import("@/components/mcp/organization-gateway-setting")
    >()),
    GatewayNotServed: () => null,
  }),
);
vi.mock("@/components/mcp/ProjectGatewayCard", () => ({
  SpeakeasyMark: () => null,
}));
vi.mock("@/pages/setup/components/platform-instrumentation-sheet", () => ({
  PlatformInstrumentationSheet: () => null,
}));
vi.mock("../access/MCPAssignments", () => ({
  MCPAssignments: ({ onReady }: { onReady?: (ready: boolean) => void }) => (
    <button onClick={() => onReady?.(true)}>Assignments loaded</button>
  ),
}));
import OrganizationGateway, { ProjectGatewayPage } from "./OrganizationGateway";
afterEach(cleanup);
beforeEach(() => {
  state.error = false;
  state.admin = true;
  state.orgRead = true;
  state.projectRead = true;
  state.permissionsLoading = false;
  state.featuresLoading = false;
  state.gatewayLoading = false;
  state.available = true;
  state.projectGatewayServed = false;
  state.unavailableReason = "turned_off";
  state.on = false;
  state.health = "on";
  connectionAccess.value = "all";
  vi.clearAllMocks();
});

it("confirms before turning the gateway on", () => {
  render(<OrganizationGateway />);
  fireEvent.click(screen.getByRole("switch", { name: "Organization Gateway" }));
  expect(state.setOn).not.toHaveBeenCalled();
  expect(screen.getByText(/recommend reviewing MCP assignments/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
  expect(state.setOn).toHaveBeenCalledWith(
    true,
    expect.objectContaining({ onSuccess: expect.any(Function) }),
  );
});

it("does not offer mutation when the gateway setting failed to load", () => {
  state.error = true;
  render(<OrganizationGateway />);
  expect(
    screen.queryByRole("switch", { name: "Organization Gateway" }),
  ).toBeNull();
  expect(screen.getByText(/load the gateway setting/)).toBeDefined();
});

it.each([false, true])(
  "shows assignments from the gateway card destination when enabled=%s",
  async (on) => {
    state.on = on;
    render(<ProjectGatewayPage />);
    expect(
      screen
        .getByRole("tab", { name: on ? "Install" : "View assignments" })
        .getAttribute("aria-selected"),
    ).toBe("true");
    await userEvent.click(
      screen.getByRole("tab", { name: "View assignments" }),
    );
    expect(
      screen.getByRole("button", { name: "Assignments loaded" }),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Enable Organization Gateway" }),
    ).toBeNull();
  },
);

it("keeps the copyable endpoint above both tabs", async () => {
  state.on = true;
  render(<ProjectGatewayPage />);
  expect(screen.getByRole("region", { name: "Gateway endpoint" })).toBeTruthy();
  expect(
    screen.getByText(
      "https://api.example.test/mcp/gateway/test/projects/sales",
    ),
  ).toBeTruthy();
  expect(screen.getByRole("button", { name: "Copy endpoint" })).toBeTruthy();
  await userEvent.click(screen.getByRole("tab", { name: "View assignments" }));
  expect(
    screen.getByText(
      "https://api.example.test/mcp/gateway/test/projects/sales",
    ),
  ).toBeTruthy();
  expect(
    screen.getByRole("tab", { name: "Install" }).getAttribute("aria-selected"),
  ).toBe("false");
  expect(
    screen.getByRole("button", { name: "Assignments loaded" }),
  ).toBeTruthy();
});

it("selects assignments after a disabled setting loads, preserving an explicit tab choice", async () => {
  state.on = undefined;
  const { rerender } = render(<ProjectGatewayPage />);
  state.on = false;
  rerender(<ProjectGatewayPage />);
  expect(
    screen
      .getByRole("tab", { name: "View assignments" })
      .getAttribute("aria-selected"),
  ).toBe("true");
  await userEvent.click(screen.getByRole("tab", { name: "Install" }));
  rerender(<ProjectGatewayPage />);
  expect(
    screen.getByRole("tab", { name: "Install" }).getAttribute("aria-selected"),
  ).toBe("true");
});

it("keeps non-admin members on install after the disabled setting loads", async () => {
  state.admin = false;
  state.on = undefined;
  const { rerender } = render(<ProjectGatewayPage />);
  state.on = false;
  rerender(<ProjectGatewayPage />);
  expect(
    screen.getByRole("tab", { name: "Install" }).getAttribute("aria-selected"),
  ).toBe("true");
  expect(screen.getByText(/An organization admin must turn on/)).toBeTruthy();
  const gatewaySwitch = screen.getByRole("switch", {
    name: "Organization Gateway",
  });
  expect(gatewaySwitch.closest('[aria-disabled="true"]')).toBeTruthy();
  await userEvent.click(gatewaySwitch);
  expect(state.setOn).not.toHaveBeenCalled();
  expect(
    screen.queryByRole("button", { name: "Enable Organization Gateway" }),
  ).toBeNull();
  expect(
    screen.queryByRole("button", { name: "Assignments loaded" }),
  ).toBeNull();
});

it("waits for administrator permissions before defaulting to assignments", () => {
  state.permissionsLoading = true;
  const { rerender } = render(<ProjectGatewayPage />);
  expect(
    screen.getByRole("tab", { name: "Install" }).getAttribute("aria-selected"),
  ).toBe("true");
  state.permissionsLoading = false;
  rerender(<ProjectGatewayPage />);
  expect(
    screen
      .getByRole("tab", { name: "View assignments" })
      .getAttribute("aria-selected"),
  ).toBe("true");
});

it.each([true, false])(
  "shows loading or unavailable installation status while enabled (loading=%s)",
  async (loading) => {
    state.on = true;
    state.gatewayLoading = loading;
    state.available = false;
    render(<ProjectGatewayPage />);
    expect(screen.queryByText(/Turn on gateways to get/)).toBeNull();
    expect(
      screen.getByText(
        loading
          ? /Loading Project Gateway installation/
          : /installation is unavailable/,
      ),
    ).toBeTruthy();
  },
);

it("offers shared connection history to non-admins while the gateway is off", async () => {
  state.on = false;
  state.admin = false;
  render(<ProjectGatewayPage />);
  await userEvent.click(screen.getByRole("tab", { name: "Connections" }));
  expect(screen.getByText("Shared gateway connections")).toBeTruthy();
  expect(screen.getByLabelText("Connections scope").textContent).toBe(
    "test-project",
  );
});

it("restores a shared Connections URL while the gateway is disabled", () => {
  render(<ProjectGatewayPage />, "/?tab=connections&q=example&sort=expiry");
  expect(screen.getByRole("status").textContent).toBe(
    "tab=connections&q=example&sort=expiry",
  );
  expect(screen.getByText("Shared gateway connections")).toBeTruthy();
  expect(
    screen
      .getByRole("tab", { name: "Connections" })
      .getAttribute("aria-selected"),
  ).toBe("true");
});

it.each([
  [true, "project-gateway-id:organization-issuer-id:Project Gateway"],
  [false, "none:none:Project Gateway"],
])(
  "hands the Connections tab the gateway's health ids only when served (served=%s)",
  async (served, ids) => {
    state.on = served;
    render(<ProjectGatewayPage />);
    await userEvent.click(screen.getByRole("tab", { name: "Connections" }));
    expect(screen.getByLabelText("Connections health ids").textContent).toBe(
      ids,
    );
    expect(screen.getByLabelText("Connections scope").textContent).toBe(
      "test-project",
    );
  },
);

it("waits for the project gateway before opening Connections", () => {
  state.on = true;
  state.gatewayLoading = true;
  const { rerender } = render(<ProjectGatewayPage />, "/?tab=connections");
  expect(
    screen.getByRole("status", { name: "Loading connections" }),
  ).toBeTruthy();
  expect(screen.queryByText("Shared gateway connections")).toBeNull();
  state.gatewayLoading = false;
  rerender(<ProjectGatewayPage />);
  expect(screen.getByLabelText("Connections health ids").textContent).toBe(
    "project-gateway-id:organization-issuer-id:Project Gateway",
  );
});

it("hands Connections no health ids while the setting says gateways are off", () => {
  state.on = false;
  state.projectGatewayServed = true;
  render(<ProjectGatewayPage />, "/?tab=connections");
  expect(screen.getByLabelText("Connections health ids").textContent).toBe(
    "none:none:Project Gateway",
  );
});

it.each([
  ["connection health is off", true, "off" as const],
  ["the setting says gateways are off", false, "on" as const],
])("opens Connections without waiting when %s", (_name, on, health) => {
  state.on = on;
  state.health = health;
  state.gatewayLoading = true;
  render(<ProjectGatewayPage />, "/?tab=connections");
  expect(
    screen.queryByRole("status", { name: "Loading connections" }),
  ).toBeNull();
  expect(screen.getByText("Shared gateway connections")).toBeTruthy();
});

it("opens Connections without waiting for a member who reads no connections", () => {
  state.on = true;
  connectionAccess.value = "none";
  state.gatewayLoading = true;
  render(<ProjectGatewayPage />, "/?tab=connections");
  expect(
    screen.queryByRole("status", { name: "Loading connections" }),
  ).toBeNull();
  expect(screen.getByText("Shared gateway connections")).toBeTruthy();
});

it("hands Connections the health ids while the setting is unknown", () => {
  state.on = undefined;
  state.projectGatewayServed = true;
  render(<ProjectGatewayPage />, "/?tab=connections");
  expect(screen.getByLabelText("Connections health ids").textContent).toBe(
    "project-gateway-id:organization-issuer-id:Project Gateway",
  );
});

it("leaves a tab's filters behind when switching tabs", async () => {
  render(
    <ProjectGatewayPage />,
    "/?tab=connections&view=sessions&range=1h&q=example&server=s1",
  );
  await userEvent.click(screen.getByRole("tab", { name: "Activity" }));
  await userEvent.click(screen.getByRole("tab", { name: "Connections" }));
  expect(screen.getByRole("status").textContent).toBe("tab=connections");
});

it("shows the project's activity to non-admins", async () => {
  state.admin = false;
  render(<ProjectGatewayPage />);
  await userEvent.click(screen.getByRole("tab", { name: "Activity" }));
  expect(screen.getByText("Project gateway activity")).toBeTruthy();
  expect(screen.getByLabelText("Activity scope").textContent).toBe(
    "project:test-project",
  );
});

it("restores a shared Activity URL", () => {
  render(<ProjectGatewayPage />, "/?tab=activity&range=7d");
  expect(
    screen.getByRole("tab", { name: "Activity" }).getAttribute("aria-selected"),
  ).toBe("true");
  expect(screen.getByText("Project gateway activity")).toBeTruthy();
});

it("lets an admin turn every gateway off from a project page", () => {
  state.on = true;
  render(<ProjectGatewayPage />);
  fireEvent.click(screen.getByRole("switch", { name: "Organization Gateway" }));
  expect(
    screen.getByText(/turns off every project's Project Gateway/),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  expect(state.setOn).toHaveBeenCalledWith(
    false,
    expect.objectContaining({ onSuccess: expect.any(Function) }),
  );
});

it("explains the project page while every gateway is off", () => {
  render(<ProjectGatewayPage />);
  expect(screen.getByText(/Gateways are off for every project/)).toBeTruthy();
});

it("points the Organization Gateway page at Project Gateways", () => {
  state.on = true;
  render(<OrganizationGateway />);
  expect(
    screen.getByText("https://api.example.test/mcp/gateway/test"),
  ).toBeTruthy();
  expect(screen.getByText("Use Project Gateways instead")).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Open Project Gateway" }),
  ).toBeTruthy();
  expect(screen.queryByRole("tab")).toBeNull();
});

it("links an admin to the device agent distribution setting", () => {
  state.on = true;
  render(<OrganizationGateway />);
  expect(screen.getByText("Preferred")).toBeTruthy();
  const link = screen.getByRole("link", {
    name: "Manage device agent distribution",
  });
  expect(link.getAttribute("href")).toContain("device-agent/configuration");
});

it("shows non-admins the device agent distribution link greyed out", () => {
  state.on = true;
  state.admin = false;
  render(<OrganizationGateway />);
  expect(
    screen.queryByRole("link", { name: "Manage device agent distribution" }),
  ).toBeNull();
  const button = screen.getByRole("button", {
    name: "Manage device agent distribution",
  });
  const prompt = button.closest('[aria-disabled="true"]');
  expect(prompt).toBeTruthy();
  // The prompt checks and requests access for this organization, so a block
  // on it is seen even when a wildcard admin grant would match.
  expect(prompt?.getAttribute("data-resource-id")).toBe("test-org");
  expect(screen.queryByText("Preferred")).toBeNull();
});

it("serves a project member without organization access their project's gateway", async () => {
  state.on = true;
  state.admin = false;
  state.orgRead = false;
  render(<ProjectGatewayPage />);
  expect(
    screen.getByText(
      "https://api.example.test/mcp/gateway/test/projects/sales",
    ),
  ).toBeTruthy();
  // The switch turns every gateway on or off, so it needs organization access.
  expect(
    screen.queryByRole("switch", { name: "Organization Gateway" }),
  ).toBeNull();
  await userEvent.click(screen.getByRole("tab", { name: "Activity" }));
  expect(screen.getByText("Project gateway activity")).toBeTruthy();
});

it("shows loading install status while the organization setting is still loading", () => {
  state.on = undefined;
  state.featuresLoading = true;
  state.available = false;
  state.admin = false;
  state.orgRead = true;
  render(<ProjectGatewayPage />);
  expect(
    screen.getByText("Loading Project Gateway installation details…"),
  ).toBeTruthy();
});

it("shows unavailable install status instead of loading for a project member without org:read when not served", () => {
  state.on = true;
  state.available = false;
  state.unavailableReason = "no_organization_issuer";
  state.admin = false;
  state.orgRead = false;
  render(<ProjectGatewayPage />);
  expect(
    screen.getByText(
      "Project Gateway installation is unavailable. Check the gateway status above.",
    ),
  ).toBeTruthy();
  expect(screen.queryByText(/Loading Project Gateway installation/)).toBeNull();
});

it("keeps a project's gateway from people without access to the project", () => {
  state.on = true;
  state.projectRead = false;
  render(<ProjectGatewayPage />);
  expect(
    screen.queryByText(
      "https://api.example.test/mcp/gateway/test/projects/sales",
    ),
  ).toBeNull();
  expect(screen.queryByRole("tab")).toBeNull();
});
