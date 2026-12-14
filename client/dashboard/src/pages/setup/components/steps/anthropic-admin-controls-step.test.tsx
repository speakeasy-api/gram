import { JourneyStepsProvider } from "../journey-steps-provider";
import { useJourneyView } from "../journey-steps";
import { MemoryRouter } from "react-router";
import { useState, type ReactNode } from "react";
import {
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AnthropicAdminControlsStep } from "./anthropic-admin-controls-step";

function render(ui: ReactNode) {
  return rtlRender(ui, { wrapper: MemoryRouter });
}

vi.mock("../publish-observability-section", () => ({
  PublishObservabilitySection: () => (
    <button
      onClick={() => {
        publishStatus.current = {
          ...publishStatus.current,
          data: { ...publishStatus.current.data, observabilityPublished: true },
        };
        for (const listener of publishStatus.listeners) listener();
      }}
    >
      Enable and publish observability plugin
    </button>
  ),
}));

vi.mock("@gram/client/react-query/marketplaceSettings", () => ({
  useMarketplaceSettings: () => ({
    data: { effectiveName: "custom-marketplace" },
  }),
}));

const keyMocks = vi.hoisted(() => ({
  reserveKey: vi.fn(() => "test-hooks-token"),
  usePlatformApiKeys: vi.fn(() => {
    const [token] = useState(() => keyMocks.reserveKey());
    return {
      keys: { claude: token, "claude-cowork": token },
      pending: {},
      errors: {},
      ensure: vi.fn(),
    };
  }),
  flow: vi.fn(),
  stepList: vi.fn(),
}));
vi.mock("../platform-setup-values", () => ({
  usePlatformApiKeys: keyMocks.usePlatformApiKeys,
}));

const publishStatus = vi.hoisted(() => ({
  listeners: new Set<() => void>(),
  current: {
    data: { connected: false } as Record<string, unknown>,
    isLoading: false,
  },
}));

vi.mock("@gram/client/react-query/publishStatus", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    usePublishStatus: () =>
      useSyncExternalStore(
        (listener) => {
          publishStatus.listeners.add(listener);
          return () => {
            publishStatus.listeners.delete(listener);
          };
        },
        () => publishStatus.current,
      ),
  };
});
vi.mock("../enable-logging-section", () => ({
  EnableLoggingSection: () => <div>Enable logging section</div>,
}));
vi.mock("../marketplace-section", () => ({
  MarketplaceSection: ({
    requiresCollaborators,
  }: {
    requiresCollaborators?: boolean;
  }) => (
    <div>
      Marketplace section
      {requiresCollaborators ? " (needs a collaborator)" : ""}
    </div>
  ),
}));
vi.mock("../confirm-traffic-section", () => ({
  ConfirmTrafficSection: ({
    description,
    callout,
  }: {
    description: string;
    callout?: { title: string; body: string };
  }) => (
    <div>
      <p>Confirm traffic section: {description}</p>
      <p>{callout?.title}</p>
      <p>{callout?.body}</p>
    </div>
  ),
}));
vi.mock("../organization-gateway-section", () => ({
  OrganizationGatewayConnectorSection: () => (
    <div>Organization Gateway connector section</div>
  ),
}));
vi.mock("../platform-setup-flow", () => ({
  PlatformSetupFlow: ({
    platformId,
    heldBack,
    onStatusChange,
    apiKeys,
  }: {
    apiKeys?: unknown;
    platformId: string;
    heldBack?: string;
    onStatusChange: (status: string) => void;
  }) => {
    keyMocks.flow(platformId, apiKeys);
    return (
      <div>
        <p>{heldBack ?? `Steps for ${platformId}`}</p>
        <button onClick={() => onStatusChange("complete")}>
          Connect {platformId}
        </button>
      </div>
    );
  },
}));
vi.mock("../platform-step-list", () => ({
  PlatformStepList: ({
    platformId,
    steps,
    heldBack,
    apiKeys,
  }: {
    platformId: string;
    steps: Array<{ title: string }>;
    heldBack?: string;
    apiKeys?: unknown;
  }) => {
    keyMocks.stepList(platformId, apiKeys);
    return (
      <p>
        {heldBack ??
          `${platformId} steps: ${steps.map(({ title }) => title).join(" | ")}`}
      </p>
    );
  },
}));

afterEach(cleanup);

beforeEach(() => {
  keyMocks.usePlatformApiKeys.mockClear();
  keyMocks.reserveKey.mockClear();
  keyMocks.flow.mockClear();
  keyMocks.stepList.mockClear();
  publishStatus.current = { data: { connected: false }, isLoading: false };
});

function renderStep() {
  const view = render(<AnthropicAdminControlsStep onComplete={() => {}} />);
  fireEvent.click(
    screen.getByRole("checkbox", {
      name: "Also set up optional Anthropic observability",
    }),
  );
  fireEvent.click(
    screen.getByRole("button", {
      name: "Enable and publish observability plugin",
    }),
  );
  return view;
}

const published = {
  connected: true,
  repoUrl: "https://github.com/acme/acme-plugins",
  marketplaceUrl: "https://app.example.com/marketplace/tok.git",
};

function JourneyProbe() {
  const view = useJourneyView();
  return (
    <div>
      <output data-testid="journey">
        {view.steps.map((step) => step.slug).join(",")} active:
        {view.activeIndex}
      </output>
      {view.steps.map((step) => (
        <button key={step.slug} onClick={() => view.setActiveIndex(step.index)}>
          Visit {step.slug}
        </button>
      ))}
    </div>
  );
}

describe("AnthropicAdminControlsStep", () => {
  it("keeps native telemetry independent while plugin instructions await explicit publication", () => {
    publishStatus.current = { data: published, isLoading: false };
    render(<AnthropicAdminControlsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Also set up optional Anthropic observability",
      }),
    );
    expect(
      screen.getByText("claude steps: Enable native Claude Code telemetry"),
    ).toBeTruthy();
    expect(
      screen.getByText("claude-cowork steps: Enable OTEL export"),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Enable and publish the observability plugin above first.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText("Steps for claude")).toBeNull();
  });

  it("unregisters opted-out steps with the real journey provider and retains setup state", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://example.com/marketplace.git",
      },
      isLoading: false,
    };
    render(
      <JourneyStepsProvider>
        <JourneyProbe />
        <AnthropicAdminControlsStep onComplete={() => {}} />
      </JourneyStepsProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Visit connect-claude-code" }),
    );
    const toggle = screen.getByRole("checkbox", {
      name: "Also set up optional Anthropic observability",
    });
    fireEvent.click(toggle);
    expect(screen.getByTestId("journey").textContent).toContain(
      "claude-code-observability",
    );
    // Publication is an explicit prerequisite, even on an MCP-only marketplace.
    expect(document.body.textContent).toContain(
      "Enable and publish the observability plugin above first.",
    );
    fireEvent.click(
      screen.getByText("Enable and publish observability plugin"),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Visit claude-code-observability" }),
    );
    const connect = screen.getByRole("button", { name: "Connect claude" });
    fireEvent.click(connect);
    fireEvent.click(toggle);
    expect(screen.getByTestId("journey").textContent).not.toContain(
      "claude-code-observability",
    );
    expect(
      screen.queryByRole("button", { name: "Visit claude-code-observability" }),
    ).toBeNull();
    expect(connect.isConnected).toBe(true);
    fireEvent.click(toggle);
    fireEvent.click(
      screen.getByRole("button", { name: "Visit claude-code-observability" }),
    );
    expect(screen.getByRole("button", { name: "Connect claude" })).toBe(
      connect,
    );
    expect(screen.getByText("Complete")).toBeTruthy();
  });

  it("defaults to approved MCP rollout without mounting telemetry or API-key provisioning", () => {
    publishStatus.current = { data: published, isLoading: false };
    render(<AnthropicAdminControlsStep onComplete={() => {}} />);
    expect(
      screen.getByText(
        /In enabledPlugins, enable only the approved MCP plugin IDs/,
      ),
    ).toBeTruthy();
    expect(screen.getByText(published.marketplaceUrl)).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Set up Claude Desktop observability" })
        .getAttribute("href"),
    ).toBe("/?task=claude-instructions");
    expect(keyMocks.usePlatformApiKeys).not.toHaveBeenCalled();
    expect(keyMocks.flow).not.toHaveBeenCalled();
    expect(keyMocks.stepList).not.toHaveBeenCalled();
    expect(screen.queryByText("Enable logging section")).toBeNull();
    expect(screen.queryByText(/Confirm traffic section:/)).toBeNull();
    expect(
      screen.queryByText(/One Hooks API key is generated automatically/),
    ).toBeNull();
    expect(screen.queryByText("Turn on Cowork monitoring")).toBeNull();
    expect(
      screen.getByText("Organization Gateway connector section"),
    ).toBeTruthy();
    expect(document.body.textContent).not.toMatch(
      /OTEL_EXPORTER|CLAUDE_CODE_ENABLE_TELEMETRY|speakeasy-hooks/,
    );
  });

  it("keeps the lazy observability flow and its completed state across toggles", () => {
    publishStatus.current = { data: published, isLoading: false };
    renderStep();
    const toggle = screen.getByRole("checkbox", {
      name: "Also set up optional Anthropic observability",
    });
    const connect = screen.getByRole("button", { name: "Connect claude" });
    fireEvent.click(connect);
    fireEvent.click(toggle);
    expect(screen.queryByRole("button", { name: "Connect claude" })).toBeNull();
    expect(connect.isConnected).toBe(true);
    fireEvent.click(toggle);
    expect(screen.getByRole("button", { name: "Connect claude" })).toBe(
      connect,
    );
    expect(screen.getByText("Complete")).toBeTruthy();
    expect(keyMocks.reserveKey).toHaveBeenCalledOnce();
  });

  it("shows the effective custom marketplace name and release-and-return path without provisioning keys", () => {
    publishStatus.current = { data: published, isLoading: false };
    render(<AnthropicAdminControlsStep onComplete={() => {}} />);
    expect(screen.getByText("custom-marketplace")).toBeTruthy();
    expect(screen.getByText(/publish one, then return here/)).toBeTruthy();
    expect(keyMocks.usePlatformApiKeys).not.toHaveBeenCalled();
  });

  it("does not gate admin completion on logging or traffic checks", () => {
    const onComplete = vi.fn();
    render(
      <AnthropicAdminControlsStep
        onComplete={() => {
          onComplete();
        }}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
    expect(onComplete).toHaveBeenCalledOnce();
  });

  it("distinguishes admin rollout from standalone MCP distribution and optional observability", () => {
    publishStatus.current = { data: published, isLoading: false };

    renderStep();

    expect(keyMocks.usePlatformApiKeys).toHaveBeenCalledWith({
      shareAnthropicKey: true,
    });
    const [, claudeKeys] = keyMocks.flow.mock.calls.find(
      ([id]) => id === "claude",
    )!;
    const [, coworkKeys] = keyMocks.stepList.mock.calls.find(
      ([id]) => id === "claude-cowork",
    )!;
    expect(claudeKeys).toBeDefined();
    expect(coworkKeys).toBe(claudeKeys);
    expect(
      screen.getByText(/One Hooks API key is generated automatically/),
    ).toBeTruthy();
    expect(screen.getByText("Set up Anthropic admin controls")).toBeTruthy();
    expect(
      screen.getByText(
        /Distribute MCP servers to Claude Desktop is a separate, manually completed task/,
      ),
    ).toBeTruthy();
    expect(screen.getByText("Enable logging section")).toBeTruthy();
    expect(screen.getByText("Marketplace section")).toBeTruthy();
    expect(
      screen.getByText("Organization Gateway connector section"),
    ).toBeTruthy();
    expect(screen.getAllByText("Optional")).toHaveLength(3);
    expect(
      screen.getByText(
        /Opting in reveals the existing telemetry and hooks configuration/,
      ),
    ).toBeTruthy();

    expect(
      screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent),
    ).toEqual([
      "Connect Claude Code",
      "Add the Organization Gateway to Claude",
      "Set up native Claude Code telemetry",
      "Set up Claude Code observability",
      "Turn on Cowork monitoring",
    ]);

    expect(screen.getByText("Steps for claude")).toBeTruthy();
    expect(
      screen.getByText("claude-cowork steps: Enable OTEL export"),
    ).toBeTruthy();
    expect(screen.queryByText(/Sync from GitHub/)).toBeNull();
    expect(
      keyMocks.flow.mock.calls.some(([id]) => id === "claude-cowork"),
    ).toBe(false);
    expect(screen.queryByText(/Cursor/)).toBeNull();
  });

  it("sends Cowork checks to Agent Sessions instead of the traffic list", () => {
    publishStatus.current = { data: published, isLoading: false };

    renderStep();

    expect(screen.getByText("Check Cowork in Agent Sessions")).toBeTruthy();
    expect(
      screen.getByText(/Cowork conversations don't appear in this list/),
    ).toBeTruthy();
    expect(
      screen.getByText(
        /Look for them in Agent Sessions after Claude's first reply/,
      ),
    ).toBeTruthy();
  });

  it("tracks Claude Code's connected badge", () => {
    publishStatus.current = { data: published, isLoading: false };

    renderStep();

    expect(screen.queryByText("Complete")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Connect claude" }));

    expect(screen.getAllByText("Complete")).toHaveLength(1);
  });

  it("doesn't wait on a GitHub collaborator, which only Claude.ai's plugin sync needs", () => {
    // Claude Code clones through Speakeasy's proxy. Registering the plugins in
    // Claude.ai, which syncs through GitHub, is its own card.
    publishStatus.current = {
      data: { ...published, hasCollaborators: false },
      isLoading: false,
    };

    renderStep();

    expect(screen.queryByText(/Add a collaborator/)).toBeNull();
    expect(screen.queryByText(/needs a collaborator/)).toBeNull();
    expect(screen.getByText("Steps for claude")).toBeTruthy();
  });

  it("holds Claude Code's instructions until the marketplace is published", () => {
    renderStep();

    expect(
      screen.getAllByText(/Publish the marketplace above first/),
    ).toHaveLength(2);
    // Native monitoring doesn't read the marketplace.
    expect(
      screen.getByText("claude-cowork steps: Enable OTEL export"),
    ).toBeTruthy();
  });

  it("still holds them when a connection has no marketplace URL yet", () => {
    // A GitHub connection written before marketplace tokens were minted
    // reports connected with a repo and no marketplace URL; the snippets all
    // interpolate that URL, so the card must keep prompting for a publish.
    publishStatus.current = {
      data: {
        connected: true,
        repoUrl: "https://github.com/acme/acme-plugins",
      },
      isLoading: false,
    };

    renderStep();

    expect(
      screen.getAllByText(/Publish the marketplace above first/),
    ).toHaveLength(2);
  });
});

// Remounts must use confirmed server publication, not a previous button click.
it.each([true, false, undefined])(
  "resumes anthropic publication state %s after remount",
  (confirmed) => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://example.com/marketplace.git",
        observabilityPublished: confirmed,
      },
      isLoading: false,
    };
    const mount = () => {
      const view = render(
        <JourneyStepsProvider>
          <AnthropicAdminControlsStep onComplete={() => {}} />
        </JourneyStepsProvider>,
      );
      fireEvent.click(
        screen.getByRole("checkbox", {
          name: "Also set up optional Anthropic observability",
        }),
      );
      return view;
    };
    const first = mount();
    first.unmount();
    keyMocks.flow.mockClear();
    mount();
    if (confirmed) {
      expect(screen.getByText("Steps for claude")).toBeTruthy();
      expect(
        screen.queryByText(
          "Enable and publish the observability plugin above first.",
        ),
      ).toBeNull();
    } else {
      expect(
        screen.getByText(
          "Enable and publish the observability plugin above first.",
        ),
      ).toBeTruthy();
      expect(screen.queryByText("Steps for claude")).toBeNull();
    }
  },
);
