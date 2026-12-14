import { JourneyStepsProvider } from "../journey-steps-provider";
import { useJourneyView } from "../journey-steps";
import { MemoryRouter } from "react-router";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CursorAdminControlsStep } from "./cursor-admin-controls-step";

const flowMock = vi.hoisted(() => vi.fn());

const publishStatus = vi.hoisted(() => ({
  listeners: new Set<() => void>(),
  current: {
    data: { connected: false } as Record<string, unknown>,
    isLoading: false,
  },
}));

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
    <div>{`Marketplace section, requires collaborators: ${String(requiresCollaborators ?? false)}`}</div>
  ),
}));
vi.mock("../confirm-traffic-section", () => ({
  ConfirmTrafficSection: ({
    matchesSource,
  }: {
    matchesSource: (source: string) => boolean;
  }) => (
    <p>
      Confirms cursor: {String(matchesSource("cursor"))}, claude-code:{" "}
      {String(matchesSource("claude-code"))}
    </p>
  ),
}));
vi.mock("../platform-setup-flow", () => ({
  PlatformSetupFlow: ({
    platformId,
    heldBack,
    orgHeldBack,
    onStatusChange,
  }: {
    onStatusChange: (status: "complete") => void;
    platformId: string;
    heldBack?: string;
    orgHeldBack?: string;
  }) => {
    flowMock(platformId);
    return (
      <div>
        <p>{heldBack ?? `Steps for ${platformId}`}</p>
        <button onClick={() => onStatusChange("complete")}>
          Connect Cursor
        </button>
        {orgHeldBack ? <p>org rollout: {orgHeldBack}</p> : null}
      </div>
    );
  },
}));

afterEach(cleanup);

beforeEach(() => {
  flowMock.mockClear();
  publishStatus.current = { data: { connected: false }, isLoading: false };
});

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

describe("CursorAdminControlsStep", () => {
  it("unregisters opted-out steps with the real journey provider and retains setup state", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://example.com/marketplace.git",
      },
      isLoading: false,
    };
    render(
      <MemoryRouter>
        <JourneyStepsProvider>
          <JourneyProbe />
          <CursorAdminControlsStep onComplete={() => {}} />
        </JourneyStepsProvider>
      </MemoryRouter>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Visit connect-cursor" }),
    );
    const toggle = screen.getByRole("checkbox", {
      name: "Also set up optional Cursor observability",
    });
    fireEvent.click(toggle);
    expect(screen.getByTestId("journey").textContent).toContain(
      "cursor-observability",
    );
    // Publication is an explicit prerequisite, even on an MCP-only marketplace.
    expect(document.body.textContent).toContain(
      "Enable and publish the observability plugin above first.",
    );
    fireEvent.click(
      screen.getByText("Enable and publish observability plugin"),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Visit cursor-observability" }),
    );
    const connect = screen.getByRole("button", { name: "Connect Cursor" });
    fireEvent.click(connect);
    fireEvent.click(toggle);
    expect(screen.getByTestId("journey").textContent).not.toContain(
      "cursor-observability",
    );
    expect(
      screen.queryByRole("button", { name: "Visit cursor-observability" }),
    ).toBeNull();
    expect(connect.isConnected).toBe(true);
    fireEvent.click(toggle);
    fireEvent.click(
      screen.getByRole("button", { name: "Visit cursor-observability" }),
    );
    expect(screen.getByRole("button", { name: "Connect Cursor" })).toBe(
      connect,
    );
    expect(screen.getByText("Complete")).toBeTruthy();
  });

  it("defaults to approved MCP rollout without mounting hooks or credential provisioning", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://app.example.com/marketplace/tok.git",
      },
      isLoading: false,
    };
    render(<CursorAdminControlsStep onComplete={() => {}} />);
    expect(screen.getByText(/Select only approved MCP plugins/)).toBeTruthy();
    expect(flowMock).not.toHaveBeenCalled();
    expect(screen.queryByText("Enable logging section")).toBeNull();
    expect(screen.queryByText(/Confirms cursor:/)).toBeNull();
    expect(screen.queryByText("Steps for cursor")).toBeNull();
    expect(document.body.textContent).not.toMatch(
      /GRAM_CURSOR_PLUGIN_NAME|speakeasy-hooks|hooks-scoped/,
    );
  });

  it("retains optional setup progress while hidden and sequences plugin release first", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://example.com/marketplace.git",
      },
      isLoading: false,
    };
    render(<CursorAdminControlsStep onComplete={() => {}} />);
    expect(screen.getByText(/publish one, then return here/)).toBeTruthy();
    const toggle = screen.getByRole("checkbox", {
      name: "Also set up optional Cursor observability",
    });
    fireEvent.click(toggle);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    const connect = screen.getByRole("button", { name: "Connect Cursor" });
    fireEvent.click(connect);
    fireEvent.click(toggle);
    expect(screen.queryByRole("button", { name: "Connect Cursor" })).toBeNull();
    expect(connect.isConnected).toBe(true);
    fireEvent.click(toggle);
    expect(screen.getByRole("button", { name: "Connect Cursor" })).toBe(
      connect,
    );
    expect(screen.getByText("Complete")).toBeTruthy();
  });

  it("does not gate admin completion on logging or traffic checks", () => {
    const onComplete = vi.fn();
    render(
      <CursorAdminControlsStep
        onComplete={() => {
          onComplete();
        }}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
    expect(onComplete).toHaveBeenCalledOnce();
  });

  it("walks the Cursor team marketplace and confirms only Cursor traffic", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://app.example.com/marketplace/tok.git",
      },
      isLoading: false,
    };

    render(<CursorAdminControlsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Also set up optional Cursor observability",
      }),
    );

    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    expect(screen.getByText("Set up Cursor admin controls")).toBeTruthy();
    expect(
      screen.getByText(
        /Opting in reveals the existing observability-plugin and hooks setup/,
      ),
    ).toBeTruthy();

    // The team marketplace imports the repo through GitHub, so the section
    // must stay incomplete until the repo has a collaborator.
    expect(
      screen.getByText("Marketplace section, requires collaborators: true"),
    ).toBeTruthy();
    expect(
      screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent),
    ).toEqual(["Connect Cursor", "Set up Cursor observability"]);
    expect(screen.getByText("Steps for cursor")).toBeTruthy();
    expect(
      screen.getByText("Confirms cursor: true, claude-code: false"),
    ).toBeTruthy();
  });

  it("holds the instructions until the marketplace is published", () => {
    render(<CursorAdminControlsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Also set up optional Cursor observability",
      }),
    );

    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    expect(
      screen.getAllByText(/Publish the marketplace above first/),
    ).toHaveLength(2);
  });

  it("holds the team import when the repo has no collaborators", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://app.example.com/marketplace/tok.git",
        hasCollaborators: false,
      },
      isLoading: false,
    };

    render(<CursorAdminControlsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Also set up optional Cursor observability",
      }),
    );

    expect(screen.getByText(/^org rollout: Add a collaborator/)).toBeTruthy();
  });
});

// Remounts must use confirmed server publication, not a previous button click.
it.each([true, false, undefined])(
  "resumes cursor publication state %s after remount",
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
        <MemoryRouter>
          <JourneyStepsProvider>
            <CursorAdminControlsStep onComplete={() => {}} />
          </JourneyStepsProvider>
        </MemoryRouter>,
      );
      fireEvent.click(
        screen.getByRole("checkbox", {
          name: "Also set up optional Cursor observability",
        }),
      );
      return view;
    };
    const first = mount();
    first.unmount();
    flowMock.mockClear();
    mount();
    if (confirmed) {
      expect(screen.getByText("Steps for cursor")).toBeTruthy();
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
      expect(screen.queryByText("Steps for cursor")).toBeNull();
    }
  },
);
