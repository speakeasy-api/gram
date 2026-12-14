import type { GramCore } from "@gram/client/core.js";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import {
  buildOrganizationSetupTasksQuery,
  invalidateOrganizationSetupTasks,
} from "@/hooks/useOrganizationSetupTasks";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RegistryContext, ViewContext } from "../journey-steps";
import { ClaudeOrgInstructionsStep } from "./claude-org-instructions-step";
import { ClaudePluginRegistrationStep } from "./claude-plugin-registration-step";

const publication = vi.hoisted(() => ({
  update: vi.fn(),
  publish: vi.fn(),
  refetchStatus: vi.fn(),
  invalidateSettings: vi.fn(),
  invalidateStatus: vi.fn(),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/updateMarketplaceSettings", () => ({
  useUpdateMarketplaceSettingsMutation: () => ({
    mutateAsync: publication.update,
  }),
}));
vi.mock("@gram/client/react-query/marketplaceSettings", () => ({
  invalidateAllMarketplaceSettings: publication.invalidateSettings,
}));
vi.mock("@gram/client/react-query/publishPlugins", () => ({
  usePublishPluginsMutation: () => ({ mutateAsync: publication.publish }),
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
    usePublishStatus: () => ({
      ...useSyncExternalStore(
        (listener) => {
          publishStatus.listeners.add(listener);
          return () => {
            publishStatus.listeners.delete(listener);
          };
        },
        () => publishStatus.current,
      ),
      refetch: async (options: unknown) => {
        const result = await publication.refetchStatus(options);
        publishStatus.current = {
          ...publishStatus.current,
          data: { ...publishStatus.current.data, ...result.data },
        };
        for (const listener of publishStatus.listeners) listener();
        return result;
      },
    }),
    invalidateAllPublishStatus: publication.invalidateStatus,
  };
});
vi.mock("react-router", () => ({
  Link: ({ to, children }: { to: string; children: React.ReactNode }) => (
    <a href={to}>{children}</a>
  ),
}));
vi.mock("../enable-logging-section", () => ({
  EnableLoggingSection: ({ index }: { index: number }) => (
    <section aria-label="Session capture setting">
      {index}. Enable logging and session capture
    </section>
  ),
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
vi.mock("../platform-step-list", () => ({
  PlatformStepList: ({
    platformId,
    steps,
    heldBack,
  }: {
    platformId: string;
    steps: Array<{ title: string; code?: string }>;
    heldBack?: string;
  }) =>
    heldBack ? (
      <p>{heldBack}</p>
    ) : (
      <ol aria-label={`${platformId} steps`}>
        {steps.map(({ title, code }) => (
          <li key={title}>
            {title}
            {code ? <pre>{code}</pre> : null}
          </li>
        ))}
      </ol>
    ),
}));

afterEach(cleanup);

beforeEach(() => {
  publication.refetchStatus.mockReset().mockResolvedValue({
    data: { observabilityPublished: true },
    isError: false,
  });
  publishStatus.current = { data: { connected: false }, isLoading: false };
  publication.update.mockReset().mockResolvedValue({ republished: true });
  publication.publish
    .mockReset()
    .mockResolvedValue({ repoUrl: "https://example.com/marketplace" });
  publication.invalidateSettings.mockReset();
  publication.invalidateStatus.mockReset();
});

const stepTitles = () =>
  screen
    .getAllByRole("listitem")
    .map((item) => item.firstChild?.textContent ?? "");

describe("ClaudePluginRegistrationStep", () => {
  it("completes manually without waiting for a captured conversation", () => {
    const onComplete = vi.fn<() => void>();
    render(<ClaudePluginRegistrationStep onComplete={onComplete} />);
    fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
    expect(onComplete).toHaveBeenCalledOnce();
  });

  it("walks the registration steps once the marketplace is published", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://app.example.com/marketplace/tok.git",
      },
      isLoading: false,
    };

    render(<ClaudePluginRegistrationStep onComplete={() => {}} />);

    expect(
      screen.getByText("Distribute MCP servers to Claude Desktop"),
    ).toBeTruthy();
    expect(screen.getByText(/A copy the device agent installs/)).toBeTruthy();
    expect(
      screen.getByText("Marketplace section (needs a collaborator)"),
    ).toBeTruthy();
    expect(stepTitles()).toEqual([
      "Open Organization settings on Claude.ai",
      "Click Add plugins → Sync from GitHub",
      "Install Claude's GitHub App, then select your repo",
      "Set access for your MCP plugins",
      "Verify MCP access with an organization member",
    ]);
    expect(screen.getByText(/not Claude Chat/)).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Set up Claude Desktop observability" })
        .getAttribute("href"),
    ).toBe("?task=claude-instructions");
    expect(
      screen.getByText(/This task does not require the observability plugin/),
    ).toBeTruthy();
    expect(
      screen.queryByText("Mark the observability plugin as Required"),
    ).toBeNull();
    expect(
      screen.queryByText("Allow Speakeasy in Claude's network egress settings"),
    ).toBeNull();
    expect(screen.queryByText(/echo "Speakeasy session check-in"/)).toBeNull();
  });

  it("holds the steps until the marketplace is published", () => {
    render(<ClaudePluginRegistrationStep onComplete={() => {}} />);

    expect(
      screen.getByText(/Publish the marketplace above first/),
    ).toBeTruthy();
    expect(screen.queryAllByRole("listitem")).toHaveLength(0);
  });

  it("holds the steps until the repo has a collaborator", () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://app.example.com/marketplace/tok.git",
        hasCollaborators: false,
      },
      isLoading: false,
    };

    render(<ClaudePluginRegistrationStep onComplete={() => {}} />);

    expect(screen.getByText(/Add a collaborator/)).toBeTruthy();
  });
});

describe("ClaudeOrgInstructionsStep", () => {
  it("keeps MCP-only capture held until explicit opt-in republishes the plugin", async () => {
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    expect(publication.update).not.toHaveBeenCalled();
    expect(publication.publish).not.toHaveBeenCalled();
    expect(
      screen.queryByText("Mark the observability plugin as Required"),
    ).toBeNull();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    expect(publication.update).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: {
        updateMarketplaceSettingsRequestBody: { observabilityEnabled: true },
      },
    });
    expect(publication.publish).not.toHaveBeenCalled();
    expect(
      screen.getByText("Mark the observability plugin as Required"),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: "Claude Team" }));
    expect(screen.getByText("Check it in a new conversation")).toBeTruthy();
  });

  it("does not manually publish paused MCP edits for an already-current marketplace", async () => {
    publishStatus.current = {
      data: {
        connected: true,
        marketplaceUrl: "https://example.com/marketplace.git",
      },
      isLoading: false,
    };
    publication.update.mockResolvedValue({ republished: false });
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    expect(publication.publish).not.toHaveBeenCalled();
  });

  it("safely publishes when a stale disconnected snapshot misses another admin publication", async () => {
    publication.update.mockResolvedValue({ republished: false });
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    expect(publication.publish).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: {
        publishPluginsRequestBody: {
          githubUsernames: [],
          includePausedPlugins: false,
        },
      },
    });
    expect(publication.update.mock.invocationCallOrder[0]).toBeLessThan(
      publication.publish.mock.invocationCallOrder[0]!,
    );
  });

  it("allows retry when settings saved but publication failed", async () => {
    publication.update.mockResolvedValue({ republished: false });
    publication.publish.mockRejectedValueOnce(new Error("Publication failed"));
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    const enable = screen.getByRole("button", {
      name: "Enable and publish observability plugin",
    });
    fireEvent.click(enable);
    await screen.findByRole("alert");
    expect(
      screen.queryByText("Mark the observability plugin as Required"),
    ).toBeNull();
    fireEvent.click(enable);
    await screen.findByText(/Observability plugin published/);
    expect(publication.publish).toHaveBeenCalledTimes(2);
    await waitFor(() =>
      expect(publication.invalidateSettings).toHaveBeenCalledTimes(2),
    );
  });

  it("does not proceed when the hooks update is deferred", async () => {
    publication.update.mockResolvedValue({
      republished: true,
      hooksUpdateDeferred: true,
    });
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByRole("alert");
    expect(
      screen.queryByText("Mark the observability plugin as Required"),
    ).toBeNull();
    expect(publication.publish).not.toHaveBeenCalled();
  });

  it("checks Speakeasy logging and session capture before configuring Cowork", async () => {
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    expect(
      screen.getByRole("region", { name: "Session capture setting" })
        .textContent,
    ).toBe("1. Enable logging and session capture");
  });
  it("keeps Enterprise capture registration and verification without the Team redirect", async () => {
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    fireEvent.click(screen.getByRole("radio", { name: "Claude Enterprise" }));
    expect(stepTitles()).toEqual([
      "Open Organization settings on Claude.ai",
      "Click Add plugins → Sync from GitHub",
      "Install Claude's GitHub App, then select your repo",
      "Mark the observability plugin as Required",
      "Allow Speakeasy in Claude's network egress settings",
      "Verify in a new Cowork session",
    ]);
    expect(screen.queryByText(/echo "Speakeasy session check-in"/)).toBeNull();
    expect(screen.queryByText("Add the organization instruction")).toBeNull();
  });

  it("does not show Team-only redirect instructions until the plan is chosen", async () => {
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    expect(screen.queryByText(/echo "Speakeasy session check-in"/)).toBeNull();
    expect(
      screen.getByText("Mark the observability plugin as Required"),
    ).toBeTruthy();
    expect(screen.getByText("Verify in a new Cowork session")).toBeTruthy();
  });

  it("gives the instruction to paste, how to check it, and what Cowork capture leaves out", async () => {
    render(<ClaudeOrgInstructionsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);
    fireEvent.click(screen.getByRole("radio", { name: "Claude Team" }));

    expect(
      screen.getByText("Set up Claude Desktop observability"),
    ).toBeTruthy();
    expect(
      screen.getByText(/Claude Chat is not captured by this plugin/),
    ).toBeTruthy();
    expect(stepTitles()).toEqual([
      "Open Organization settings on Claude.ai",
      "Click Add plugins → Sync from GitHub",
      "Install Claude's GitHub App, then select your repo",
      "Mark the observability plugin as Required",
      "Allow Speakeasy in Claude's network egress settings",
      "Add the organization instruction",
      "Check it in a new conversation",
    ]);
    expect(screen.getByText(/echo "Speakeasy session check-in"/)).toBeTruthy();
    expect(
      screen.getByText(
        /check for its conversation in Speakeasy to unlock completion/,
      ),
    ).toBeTruthy();
    expect(screen.getByText(/Policies aren't enforced in Cowork/)).toBeTruthy();
  });
});

it("checks for new Cowork evidence without treating a refresh as completion", async () => {
  const onRefreshEvidence = vi.fn().mockResolvedValue(undefined);
  const onComplete = vi.fn<() => void>();
  const { rerender } = render(
    <ClaudeOrgInstructionsStep
      onComplete={onComplete}
      onRefreshEvidence={onRefreshEvidence}
    />,
  );
  expect(onRefreshEvidence).not.toHaveBeenCalled();
  expect(
    screen.getByRole("button", { name: "Mark done" }).hasAttribute("disabled"),
  ).toBe(true);
  fireEvent.click(
    screen.getByRole("button", { name: "Check for conversation" }),
  );
  await waitFor(() => expect(onRefreshEvidence).toHaveBeenCalledOnce());
  await screen.findByRole("button", { name: "Check for conversation" });
  expect(
    screen.getByRole("button", { name: "Mark done" }).hasAttribute("disabled"),
  ).toBe(true);
  expect(onComplete).not.toHaveBeenCalled();

  rerender(
    <ClaudeOrgInstructionsStep
      onComplete={onComplete}
      onRefreshEvidence={onRefreshEvidence}
      completionConfirmed
    />,
  );
  expect(
    screen.queryByRole("button", { name: "Check for conversation" }),
  ).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
  expect(onComplete).toHaveBeenCalledOnce();
});

it("shows an alert for an actual query refetch failure and keeps completion blocked", async () => {
  const queryClient = new QueryClient();
  const query = buildOrganizationSetupTasksQuery(
    {} as GramCore,
    "org-example",
    false,
    {},
    "claude-org-instructions",
  );
  const queryFn = vi.fn().mockRejectedValue(new Error("unavailable"));
  const observer = new QueryObserver(queryClient, {
    queryKey: query.queryKey,
    queryFn,
    initialData: { completedByFact: false },
    staleTime: Infinity,
    retry: false,
  });
  const unsubscribe = observer.subscribe(() => {});
  const onComplete = vi.fn<() => void>();
  try {
    render(
      <ClaudeOrgInstructionsStep
        onComplete={onComplete}
        onRefreshEvidence={() =>
          invalidateOrganizationSetupTasks(queryClient, "org-example", {
            throwOnError: true,
          })
        }
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Check for conversation" }),
    );
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Could not check for a conversation. Try again.",
    );
    expect(queryFn).toHaveBeenCalledOnce();
    expect(
      screen
        .getByRole("button", { name: "Mark done" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen
        .getByRole("button", { name: "Check for conversation" })
        .hasAttribute("disabled"),
    ).toBe(false);
    expect(onComplete).not.toHaveBeenCalled();
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});

it("offers an on-demand check only in the active final section, leaving earlier Next navigation available", () => {
  const onRefreshEvidence = vi
    .fn<() => Promise<void>>()
    .mockResolvedValue(undefined);
  const setActiveIndex = vi.fn<(index: number) => void>();
  const registry = {
    register: vi.fn<() => void>(),
    unregister: vi.fn<() => void>(),
  };
  const steps = [
    {
      index: 5,
      slug: "add-org-instruction",
      title: "Choose your Claude plan",
      complete: false,
    },
    {
      index: 6,
      slug: "verify-cowork-capture",
      title: "Verify conversation capture",
      complete: false,
    },
  ];
  const content = (activeIndex: number) => (
    <RegistryContext.Provider value={registry}>
      <ViewContext.Provider value={{ steps, activeIndex, setActiveIndex }}>
        <ClaudeOrgInstructionsStep
          onComplete={() => {}}
          onRefreshEvidence={onRefreshEvidence}
        />
      </ViewContext.Provider>
    </RegistryContext.Provider>
  );
  const { rerender } = render(content(5));
  expect(
    screen.queryByRole("button", { name: "Check for conversation" }),
  ).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Next step" }));
  expect(setActiveIndex).toHaveBeenCalledWith(6);
  expect(onRefreshEvidence).not.toHaveBeenCalled();
  rerender(content(6));
  expect(
    screen.getByRole("button", { name: "Check for conversation" }),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Mark done" }).hasAttribute("disabled"),
  ).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Back" }));
  expect(setActiveIndex).toHaveBeenLastCalledWith(5);
  expect(onRefreshEvidence).not.toHaveBeenCalled();
});
