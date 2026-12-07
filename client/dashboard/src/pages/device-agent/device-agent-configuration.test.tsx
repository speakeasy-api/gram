import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DeviceAgentConfiguration } from "@gram/client/models/components/deviceagentconfiguration.js";

const mocks = vi.hoisted(() => ({
  mutate: vi.fn(),
  isPlatformAdmin: false,
  configuration: undefined as unknown,
  gateway: { available: true } as unknown,
}));

vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => mocks.isPlatformAdmin,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope: () => true }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => children,
}));
vi.mock("@gram/client/react-query/deviceAgentConfiguration.js", () => ({
  invalidateAllDeviceAgentConfiguration: vi.fn(),
  useDeviceAgentConfiguration: () => ({
    data: mocks.configuration,
    isLoading: false,
    error: null,
  }),
}));
vi.mock("@gram/client/react-query/updateDeviceAgentConfiguration.js", () => ({
  useUpdateDeviceAgentConfigurationMutation: () => ({
    mutate: mocks.mutate,
    isPending: false,
  }),
}));
vi.mock("@gram/client/react-query/organizationGateway.js", () => ({
  useOrganizationGateway: () => ({ data: mocks.gateway }),
}));
vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({ gateway: { href: () => "/org/gateway" } }),
}));
vi.mock("react-router", () => ({
  Link: ({ to, children }: { to: string; children: React.ReactNode }) => (
    <a href={to}>{children}</a>
  ),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { DeviceAgentConfigurationTab } from "./device-agent-configuration";

// A config a platform administrator has already given release controls.
const storedConfiguration = {
  etag: "etag",
  isConfigured: true,
  config: {
    platforms: { cursor: "user" },
    update_channel: "beta",
    blocked_versions: ["1.2.3"],
    sync_interval_seconds: 60,
  },
} as unknown as DeviceAgentConfiguration;

function sentConfig(): Record<string, unknown> {
  expect(mocks.mutate).toHaveBeenCalledOnce();
  return mocks.mutate.mock.lastCall?.[0].request.updateConfigurationRequestBody
    .config;
}

describe("DeviceAgentConfigurationTab", () => {
  afterEach(cleanup);
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.configuration = storedConfiguration;
    mocks.gateway = { available: true };
  });

  it("drops an unsupported stored gateway mode on an unrelated save", () => {
    mocks.isPlatformAdmin = false;
    mocks.configuration = {
      ...storedConfiguration,
      config: { ...storedConfiguration.config, organization_gateway: "opt-in" },
    };
    renderAndSave();
    expect(
      screen.getByRole("combobox", {
        name: "Organization gateway distribution",
      }).textContent,
    ).toContain("Unavailable");
    const config = sentConfig();
    expect(config.sync_interval_seconds).toBe(120);
    expect(config).not.toHaveProperty("organization_gateway");
  });

  it("keeps a supported stored gateway mode on an unrelated save", () => {
    mocks.isPlatformAdmin = false;
    mocks.configuration = {
      ...storedConfiguration,
      config: { ...storedConfiguration.config, organization_gateway: "opt_in" },
    };
    renderAndSave();
    expect(sentConfig().organization_gateway).toBe("opt_in");
  });

  it("says when a saved gateway mode can't reach devices yet", () => {
    mocks.isPlatformAdmin = false;
    mocks.gateway = { available: false, unavailableReason: "turned_off" };
    mocks.configuration = {
      ...storedConfiguration,
      config: {
        ...storedConfiguration.config,
        organization_gateway: "required",
      },
    };
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeviceAgentConfigurationTab />
      </QueryClientProvider>,
    );
    expect(screen.getByText(/isn.t available yet/).textContent).toContain(
      "Organization Gateway",
    );
    expect(
      screen.getByRole("link", { name: "Organization Gateway" }),
    ).toHaveProperty("href", expect.stringContaining("/org/gateway"));
  });

  function renderAndSave(): void {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeviceAgentConfigurationTab />
      </QueryClientProvider>,
    );
    fireEvent.change(screen.getByLabelText("Sync interval"), {
      target: { value: "120" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save configuration" }));
  }

  it.each([
    [undefined, "User", "user"],
    [false, "Off", false],
    ["user", "User", "user"],
    ["managed", "Managed", "managed"],
  ])("shows and preserves Copilot CLI layer %s", (layer, label, expected) => {
    mocks.isPlatformAdmin = false;
    mocks.configuration = {
      ...storedConfiguration,
      config: {
        ...storedConfiguration.config,
        platforms: {
          cursor: "user",
          ...(layer === undefined ? {} : { copilot: layer }),
        },
      },
    };
    renderAndSave();
    expect(
      screen.getByRole("combobox", {
        name: "GitHub Copilot CLI enforcement layer",
      }).textContent,
    ).toContain(label);
    expect(sentConfig().platforms).toMatchObject({ copilot: expected });
  });

  it("displays Off after selecting it and saves the opt-out", () => {
    mocks.isPlatformAdmin = false;
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeviceAgentConfigurationTab />
      </QueryClientProvider>,
    );
    const trigger = screen.getByRole("combobox", {
      name: "GitHub Copilot CLI enforcement layer",
    });
    fireEvent.keyDown(trigger, { key: "Enter" });
    fireEvent.click(screen.getByRole("option", { name: "Off" }));
    expect(
      trigger.querySelector('[data-slot="select-value"]')?.textContent,
    ).toBe("Off");
    fireEvent.click(screen.getByRole("button", { name: "Save configuration" }));
    expect(sentConfig().platforms).toMatchObject({ copilot: false });
  });

  it("omits platform-admin-only keys when an org admin saves", () => {
    mocks.isPlatformAdmin = false;
    renderAndSave();

    const config = sentConfig();
    expect(config.sync_interval_seconds).toBe(120);
    expect(config).not.toHaveProperty("update_channel");
    expect(config).not.toHaveProperty("blocked_versions");
  });

  it("stores the crash report switch only when it is off", () => {
    mocks.isPlatformAdmin = false;
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeviceAgentConfigurationTab />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("switch", { name: "Crash reports" }));
    fireEvent.click(screen.getByRole("button", { name: "Save configuration" }));
    expect(sentConfig().disable_crash_reports).toBe(true);
  });

  it("drops the crash report switch when it is turned back on", () => {
    mocks.isPlatformAdmin = false;
    mocks.configuration = {
      ...storedConfiguration,
      config: { ...storedConfiguration.config, disable_crash_reports: true },
    };
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeviceAgentConfigurationTab />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("switch", { name: "Crash reports" }));
    fireEvent.click(screen.getByRole("button", { name: "Save configuration" }));
    expect(sentConfig()).not.toHaveProperty("disable_crash_reports");
  });

  it("sends platform-admin-only keys when a platform admin saves", () => {
    mocks.isPlatformAdmin = true;
    renderAndSave();

    const config = sentConfig();
    expect(config.update_channel).toBe("beta");
    expect(config.blocked_versions).toEqual(["1.2.3"]);
  });
});
