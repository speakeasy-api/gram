import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { JourneyStepsProvider } from "./journey-steps-provider";
import { useJourneyView } from "./journey-steps";
import { PublishObservabilitySection } from "./publish-observability-section";
import { AnthropicAdminControlsStep } from "./steps/anthropic-admin-controls-step";
import { CursorAdminControlsStep } from "./steps/cursor-admin-controls-step";
import { ClaudeOrgInstructionsStep } from "./steps/claude-org-instructions-step";
import { InstrumentAgentsStep } from "./steps/instrument-agents-step";

const publication = vi.hoisted(() => ({
  listeners: new Set<() => void>(),
  status: {
    connected: true,
    marketplaceUrl: "https://example.com/marketplace.git",
    observabilityPublished: false as boolean | undefined,
    hasCollaborators: true,
  },
  update: vi.fn(),
  publish: vi.fn(),
  refetch: vi.fn(),
}));
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({}) }));
vi.mock("@gram/client/react-query/publishStatus", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    usePublishStatus: () => ({
      data: useSyncExternalStore(
        (listener) => {
          publication.listeners.add(listener);
          return () => {
            publication.listeners.delete(listener);
          };
        },
        () => publication.status,
      ),
      refetch: async (options: unknown) => {
        const result = await publication.refetch(options);
        if (!result.isError) {
          publication.status = { ...publication.status, ...result.data };
          for (const listener of publication.listeners) listener();
        }
        return result;
      },
    }),
    invalidateAllPublishStatus: vi.fn(),
  };
});
vi.mock("@gram/client/react-query/updateMarketplaceSettings", () => ({
  useUpdateMarketplaceSettingsMutation: () => ({
    mutateAsync: publication.update,
  }),
}));
vi.mock("@gram/client/react-query/publishPlugins", () => ({
  usePublishPluginsMutation: () => ({ mutateAsync: publication.publish }),
}));
vi.mock("@gram/client/react-query/marketplaceSettings", () => ({
  useMarketplaceSettings: () => ({ data: { effectiveName: "Example" } }),
  invalidateAllMarketplaceSettings: vi.fn(),
}));
vi.mock("./marketplace-section", () => ({ MarketplaceSection: () => null }));
vi.mock("./enable-logging-section", () => ({
  EnableLoggingSection: () => null,
}));
vi.mock("./confirm-traffic-section", () => ({
  ConfirmTrafficSection: () => null,
}));
vi.mock("./organization-gateway-section", () => ({
  OrganizationGatewayConnectorSection: () => null,
}));
vi.mock("./mdm-rollout-table", () => ({ MdmRolloutTable: () => null }));
vi.mock("./mdm-rollout-requirements", () => ({
  MdmRolloutRequirements: () => null,
}));
vi.mock("./platform-setup-values", () => ({
  usePlatformApiKeys: () => ({
    keys: {},
    pending: {},
    errors: {},
    ensure: vi.fn(),
  }),
}));
vi.mock("./platform-setup-flow", () => ({
  PlatformSetupFlow: ({
    platformId,
    heldBack,
  }: {
    platformId: string;
    heldBack?: string;
  }) => <p>{heldBack ?? `${platformId} plugin instructions`}</p>,
}));
vi.mock("./platform-step-list", () => ({
  PlatformStepList: ({
    heldBack,
    steps,
  }: {
    heldBack?: string;
    steps?: Array<{ title: string }>;
  }) => (
    <div>
      {heldBack ?? (
        <>
          <p>capture instructions</p>
          {steps?.map((step) => (
            <span key={step.title}>{step.title}</span>
          ))}
        </>
      )}
    </div>
  ),
}));
vi.mock("@/pages/device-agent/device-agent-setup", () => ({
  DeviceAgentOsPicker: () => null,
  DeviceAgentInstallStep: () => <p>device installer</p>,
}));

afterEach(cleanup);
beforeEach(() => {
  publication.status = {
    connected: true,
    marketplaceUrl: "https://example.com/marketplace.git",
    observabilityPublished: false,
    hasCollaborators: true,
  };
  // An unchanged config can leave an older release pinned without deferral.
  publication.update
    .mockReset()
    .mockResolvedValue({ republished: false, hooksUpdateDeferred: false });
  publication.publish.mockReset().mockResolvedValue({});
  publication.refetch.mockReset().mockResolvedValue({
    data: { observabilityPublished: true },
    isError: false,
  });
});
const enable = () =>
  fireEvent.click(
    screen.getByRole("button", {
      name: "Enable and publish observability plugin",
    }),
  );
const renderSection = (onPublished = vi.fn<() => void>()) => {
  render(
    <PublishObservabilitySection
      index={1}
      onPublished={onPublished}
      publishedHint="Continue setup"
    />,
  );
  return onPublished;
};

describe("authoritative publication confirmation", () => {
  it.each([false, undefined])(
    "does not report success for a pinned release with current flag %s",
    async (confirmed) => {
      // Even a positive initial snapshot cannot replace the post-action read.
      publication.status.observabilityPublished = true;
      publication.refetch.mockResolvedValue({
        data: { observabilityPublished: confirmed },
        isError: false,
      });
      const onPublished = renderSection();
      enable();
      await screen.findByRole("alert");
      expect(publication.publish).not.toHaveBeenCalled();
      expect(publication.refetch).toHaveBeenCalledWith({ throwOnError: true });
      expect(onPublished).not.toHaveBeenCalled();
      expect(screen.queryByText(/Observability plugin published/)).toBeNull();
    },
  );

  it.each(["refetch error", "rejected read"])(
    "fails closed on %s",
    async (failure) => {
      if (failure === "refetch error") {
        publication.refetch.mockResolvedValue({
          data: { observabilityPublished: true },
          isError: true,
        });
      } else {
        publication.refetch.mockRejectedValue(new Error("Status unavailable"));
      }
      const onPublished = renderSection();
      enable();
      await screen.findByRole("alert");
      expect(onPublished).not.toHaveBeenCalled();
      expect(screen.queryByText(/Observability plugin published/)).toBeNull();
    },
  );

  it.each(["existing", "republished", "fallback"])(
    "waits for fresh confirmation after %s success",
    async (path) => {
      if (path === "republished")
        publication.update.mockResolvedValue({ republished: true });
      if (path === "fallback") publication.status.connected = false;
      const confirmation = Promise.withResolvers<{
        data: { observabilityPublished: boolean };
        isError: boolean;
      }>();
      publication.refetch.mockReturnValue(confirmation.promise);
      const onPublished = renderSection();
      enable();
      await waitFor(() => expect(publication.refetch).toHaveBeenCalledOnce());
      expect(onPublished).not.toHaveBeenCalled();
      expect(screen.queryByText(/Observability plugin published/)).toBeNull();
      expect(publication.update.mock.invocationCallOrder[0]).toBeLessThan(
        publication.refetch.mock.invocationCallOrder[0]!,
      );
      if (path === "fallback") {
        expect(publication.publish.mock.invocationCallOrder[0]).toBeLessThan(
          publication.refetch.mock.invocationCallOrder[0]!,
        );
      }
      await act(async () =>
        confirmation.resolve({
          data: { observabilityPublished: true },
          isError: false,
        }),
      );
      await screen.findByText(/Observability plugin published/);
      expect(onPublished).toHaveBeenCalledOnce();
    },
  );
});

// Exercise each real consumer with the shared section, not an onPublished button stub.
describe.each([
  {
    name: "Anthropic",
    Component: AnthropicAdminControlsStep,
    optIn: "Also set up optional Anthropic observability",
    instructions: "claude plugin instructions",
  },
  {
    name: "Cursor",
    Component: CursorAdminControlsStep,
    optIn: "Also set up optional Cursor observability",
    instructions: "cursor plugin instructions",
  },
  {
    name: "Cowork capture",
    Component: ClaudeOrgInstructionsStep,
    optIn: undefined,
    instructions: "capture instructions",
  },
  {
    name: "device",
    Component: InstrumentAgentsStep,
    optIn: undefined,
    instructions: "device installer",
  },
])("$name publication gate", ({ Component, optIn, instructions }) => {
  it.each([false, true])(
    "unlocks only when the post-action flag is true (%s)",
    async (confirmed) => {
      publication.refetch.mockResolvedValue({
        data: { observabilityPublished: confirmed },
        isError: false,
      });
      render(
        <MemoryRouter>
          <Component onComplete={() => {}} />
        </MemoryRouter>,
      );
      if (optIn) fireEvent.click(screen.getByRole("checkbox", { name: optIn }));
      expect(screen.queryByText(instructions)).toBeNull();
      enable();
      if (confirmed) {
        await screen.findByText(/Observability plugin published/);
        expect(screen.getAllByText(instructions).length).toBeGreaterThan(0);
      } else {
        await screen.findByRole("alert");
        expect(screen.queryByText(instructions)).toBeNull();
      }
      expect(publication.refetch).toHaveBeenCalledOnce();
    },
  );
});

describe.each([
  {
    name: "Cowork capture",
    Component: ClaudeOrgInstructionsStep,
    instructions: "capture instructions",
  },
  {
    name: "device",
    Component: InstrumentAgentsStep,
    instructions: "device installer",
  },
])("delegated $name assignee", ({ Component, instructions }) => {
  it.each([true, false, undefined])(
    "resumes confirmed readiness %s without an admin mutation",
    (confirmed) => {
      publication.status.observabilityPublished = confirmed;
      // A delegated read-only member can read the assigned task and publication,
      // but the server refuses the administrator-only settings write.
      publication.update.mockRejectedValue(
        new Error("Organization admin required"),
      );
      const mount = () =>
        render(
          <MemoryRouter>
            <Component onComplete={() => {}} />
          </MemoryRouter>,
        );
      const first = mount();
      first.unmount();
      mount();
      if (confirmed) {
        expect(screen.getAllByText(instructions).length).toBeGreaterThan(0);
      } else {
        expect(screen.queryByText(instructions)).toBeNull();
      }
      expect(publication.update).not.toHaveBeenCalled();
      expect(publication.publish).not.toHaveBeenCalled();
      expect(publication.refetch).not.toHaveBeenCalled();
    },
  );
});

function JourneyProbe() {
  const view = useJourneyView();
  return (
    <output data-testid="publication-journey">
      {view.steps.map((step) => `${step.slug}:${step.complete}`).join(",")}
    </output>
  );
}

describe.each([
  {
    name: "Anthropic",
    Component: AnthropicAdminControlsStep,
    optIn: "Also set up optional Anthropic observability",
    instructions: "claude plugin instructions",
  },
  {
    name: "Cursor",
    Component: CursorAdminControlsStep,
    optIn: "Also set up optional Cursor observability",
    instructions: "cursor plugin instructions",
  },
  {
    name: "Cowork",
    Component: ClaudeOrgInstructionsStep,
    optIn: undefined,
    instructions: "capture instructions",
  },
  {
    name: "device",
    Component: InstrumentAgentsStep,
    optIn: undefined,
    instructions: "device installer",
  },
])(
  "live $name publication journey",
  ({ name, Component, optIn, instructions }) => {
    it("closes the checklist and install gate when readiness is lost after publication", async () => {
      render(
        <MemoryRouter initialEntries={["/?step=publish-observability"]}>
          <JourneyStepsProvider>
            <JourneyProbe />
            <Component onComplete={() => {}} />
          </JourneyStepsProvider>
        </MemoryRouter>,
      );
      if (optIn) fireEvent.click(screen.getByRole("checkbox", { name: optIn }));
      expect(screen.getByTestId("publication-journey").textContent).toContain(
        "publish-observability:false",
      );
      enable();
      await screen.findByText(/Observability plugin published/);
      expect(screen.getByTestId("publication-journey").textContent).toContain(
        "publish-observability:true",
      );
      expect(screen.getAllByText(instructions).length).toBeGreaterThan(0);
      act(() => {
        publication.status = {
          ...publication.status,
          observabilityPublished: false,
        };
        for (const listener of publication.listeners) listener();
      });
      expect(screen.getByTestId("publication-journey").textContent).toContain(
        "publish-observability:false",
      );
      expect(screen.queryByText(/Observability plugin published/)).toBeNull();
      expect(screen.queryByText(instructions)).toBeNull();
      if (name === "Anthropic") {
        expect(screen.getByTestId("publication-journey").textContent).toContain(
          "claude-code-native-telemetry",
        );
        expect(
          screen.getByText("Enable native Claude Code telemetry"),
        ).toBeTruthy();
      }
    });
  },
);

it("marks the publication checklist complete for returning assignees without a write", () => {
  publication.status.observabilityPublished = true;
  render(
    <MemoryRouter>
      <JourneyStepsProvider>
        <JourneyProbe />
        <InstrumentAgentsStep onComplete={() => {}} />
      </JourneyStepsProvider>
    </MemoryRouter>,
  );
  expect(screen.getByTestId("publication-journey").textContent).toContain(
    "publish-observability:true",
  );
  expect(screen.getByText(/Observability plugin published/)).toBeTruthy();
  expect(publication.update).not.toHaveBeenCalled();
});

it("holds private Claude.ai registration until the repository has collaborators", () => {
  publication.status = {
    ...publication.status,
    observabilityPublished: true,
    hasCollaborators: false,
  };
  render(
    <MemoryRouter>
      <ClaudeOrgInstructionsStep onComplete={() => {}} />
    </MemoryRouter>,
  );
  expect(screen.queryByText("Click Add plugins → Sync from GitHub")).toBeNull();
  expect(
    screen.getByText(/Add a collaborator to the marketplace repo above first/),
  ).toBeTruthy();
  act(() => {
    publication.status = { ...publication.status, hasCollaborators: true };
    for (const listener of publication.listeners) listener();
  });
  expect(screen.getByText("Click Add plugins → Sync from GitHub")).toBeTruthy();
  expect(publication.update).not.toHaveBeenCalled();
});

it.each([false, true])(
  "lets Next reach capture verification but refuses Mark done without evidence (published %s)",
  (ready) => {
    publication.status.observabilityPublished = ready;
    const onComplete = vi.fn<() => void>();
    const card = (completionConfirmed: boolean) => (
      <MemoryRouter>
        <JourneyStepsProvider>
          <ClaudeOrgInstructionsStep
            onComplete={onComplete}
            completionConfirmed={completionConfirmed}
          />
        </JourneyStepsProvider>
      </MemoryRouter>
    );
    const view = render(card(false));
    while (screen.queryByRole("button", { name: "Next step" })) {
      const next = screen.getByRole("button", { name: "Next step" });
      expect(next.hasAttribute("disabled")).toBe(false);
      fireEvent.click(next);
    }
    const done = screen.getByRole("button", { name: "Mark done" });
    expect(done.hasAttribute("disabled")).toBe(true);
    fireEvent.click(done);
    expect(onComplete).not.toHaveBeenCalled();
    // The server's completion fact (or historical Done) enables only the final action.
    view.rerender(card(true));
    expect(
      screen
        .getByRole("button", { name: "Mark done" })
        .hasAttribute("disabled"),
    ).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
    expect(onComplete).toHaveBeenCalledOnce();
  },
);
