import type { ComponentProps, ReactNode } from "react";
import type { SetupTask } from "@gram/client/models/components/setuptask.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import SetupWizard from "./SetupWizard";
import { buildOrganizationSetupTasksQuery } from "@/hooks/useOrganizationSetupTasks";

const mocks = vi.hoisted(() => ({
  organizationId: "org-first",
  fetch: vi.fn(),
  update: vi.fn(),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: mocks.organizationId }),
  useUser: () => ({ id: "test-member", email: "member@example.invalid" }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("./components/setup-shell", () => ({
  SetupShell: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
// Keep the organization-scoped hook and React Query real; only replace transport.
vi.mock("@gram/client/react-query/listSetupTasks.js", () => ({
  buildListSetupTasksQuery: (
    _client: unknown,
    request: { taskKey?: string },
  ) => ({
    queryKey: ["@gram/client", "organizations", "listSetupTasks", request],
    queryFn: () => mocks.fetch(request.taskKey),
  }),
}));
vi.mock("@gram/client/react-query/updateSetupTask.js", () => ({
  useUpdateSetupTaskMutation: () => ({
    mutateAsync: mocks.update,
    isPending: false,
  }),
}));
vi.mock("./components/setup-task-content", async () => {
  const { ClaudeOrgInstructionsStep } =
    await import("./components/steps/claude-org-instructions-step");
  return {
    SetupTaskContent: ({
      taskKey,
      ...props
    }: ComponentProps<typeof ClaudeOrgInstructionsStep> & {
      taskKey: string;
    }) =>
      taskKey === "claude-org-instructions" ? (
        <ClaudeOrgInstructionsStep {...props} />
      ) : taskKey === "claude-plugin-registration" ? (
        <p>Distribution task</p>
      ) : (
        <p>Unrelated task</p>
      ),
  };
});
vi.mock("@gram/client/react-query/publishStatus", () => ({
  usePublishStatus: () => ({ data: { observabilityPublished: true } }),
}));
vi.mock("./components/enable-logging-section", () => ({
  EnableLoggingSection: () => null,
}));
vi.mock("./components/publish-observability-section", () => ({
  PublishObservabilitySection: () => null,
}));
vi.mock("./components/marketplace-section", () => ({
  MarketplaceSection: () => null,
}));
vi.mock("./components/platform-step-list", () => ({
  PlatformStepList: () => null,
}));

const capture: SetupTask = {
  key: "claude-org-instructions",
  title: "Capture Cowork conversations",
  description: "",
  status: "todo",
  blockedBy: [],
  hidden: false,
  completedByFact: false,
  group: false,
  parentKey: "claude-desktop",
};
const clients: QueryClient[] = [];
afterEach(() => {
  cleanup();
  clients.forEach((client) => client.clear());
  clients.length = 0;
});
beforeEach(() => {
  mocks.organizationId = "org-first";
  mocks.fetch.mockReset().mockImplementation(async (taskKey?: string) => ({
    tasks: taskKey ? [capture] : [],
  }));
  mocks.update.mockReset();
});
function mount(task = "claude-instructions") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  clients.push(client);
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter
        initialEntries={[`/?task=${task}&step=add-org-instruction`]}
      >
        <SetupWizard />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return { client, ...render(tree()), tree };
}

it.each([undefined, "claude-org-instructions", "both"])(
  "retains the mounted capture card and selected plan when %s refetch fails, with inline retry and no completion unlock",
  async (failedQuery) => {
    const { client } = mount();
    const plan = await screen.findByRole("radio", {
      name: "Claude Enterprise",
    });
    fireEvent.click(plan);
    fireEvent.click(
      screen.getByRole("button", { name: "Verify conversation capture" }),
    );
    const check = screen.getByRole("button", {
      name: "Check for conversation",
    });
    mocks.fetch.mockImplementation(async (taskKey?: string) => {
      if (failedQuery === "both" || taskKey === failedQuery)
        throw new Error("unavailable");
      return { tasks: taskKey ? [capture] : [] };
    });
    fireEvent.click(check);
    await screen.findByText("Could not check for a conversation. Try again.");
    expect(screen.queryByText("Could not load setup tasks")).toBeNull();
    expect(screen.getByRole("button", { name: "Check for conversation" })).toBe(
      check,
    );
    expect(
      screen.getByRole("radio", { name: "Claude Enterprise", hidden: true }),
    ).toBe(plan);
    expect((plan as HTMLInputElement).checked).toBe(true);
    const done = screen.getByRole("button", { name: "Mark done" });
    expect(done.hasAttribute("disabled")).toBe(true);
    fireEvent.click(done);
    expect(mocks.update).not.toHaveBeenCalled();
    expect(
      client
        .getQueryCache()
        .findAll()
        .some((query) => query.state.status === "error"),
    ).toBe(true);

    mocks.fetch.mockImplementation(async (taskKey?: string) => ({
      tasks: taskKey ? [capture] : [],
    }));
    fireEvent.click(check);
    await waitFor(() =>
      expect(
        screen.queryByText("Could not check for a conversation. Try again."),
      ).toBeNull(),
    );
    expect(done.hasAttribute("disabled")).toBe(true);
    expect(mocks.update).not.toHaveBeenCalled();
  },
);

it("shows the page error without initial data, even with another organization's cached capture", async () => {
  const { client, rerender, tree } = mount();
  await screen.findByRole("radio", { name: "Claude Enterprise" });
  mocks.organizationId = "org-second";
  mocks.fetch.mockRejectedValue(new Error("unavailable"));
  rerender(tree());
  await screen.findByText("Could not load setup tasks");
  expect(screen.queryByRole("radio", { name: "Claude Enterprise" })).toBeNull();
  expect(
    client.getQueryData(
      buildOrganizationSetupTasksQuery({} as never, "org-second", false)
        .queryKey,
    ),
  ).toBeUndefined();
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
});

it.each([undefined, "claude-org-instructions"])(
  "shows the initial page error when %s has no usable data despite the other query succeeding",
  async (failedQuery) => {
    mocks.fetch.mockImplementation(async (taskKey?: string) => {
      if (taskKey === failedQuery) throw new Error("unavailable");
      return { tasks: taskKey ? [capture] : [] };
    });
    mount();
    await screen.findByText("Could not load setup tasks");
    expect(
      screen.queryByRole("radio", { name: "Claude Enterprise" }),
    ).toBeNull();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  },
);

it("does not treat a cached empty optional lookup as a usable capture task on failure", async () => {
  mocks.fetch.mockResolvedValue({ tasks: [] });
  const { client } = mount();
  await screen.findByText("Optional capture setup unavailable");
  mocks.fetch.mockRejectedValue(new Error("unavailable"));
  await act(async () => {
    await client.refetchQueries();
  });
  await screen.findByText("Could not load setup tasks");
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
});

it("opens hidden capture from a saved Desktop group link instead of an unrelated task", async () => {
  mocks.fetch.mockImplementation(async (taskKey?: string) => ({
    tasks: taskKey
      ? [capture]
      : [
          {
            ...capture,
            key: "identity-provider",
            parentKey: undefined,
            title: "Identity provider",
          },
        ],
  }));
  mount("claude-desktop");
  await screen.findByRole("radio", { name: "Claude Enterprise" });
  expect(mocks.fetch).toHaveBeenCalledWith("claude-org-instructions");
  expect(screen.queryByText("Unrelated task")).toBeNull();
});

it.each(["unavailable", "error"])(
  "falls back to visible Desktop distribution when legacy-group capture is %s",
  async (state) => {
    mocks.fetch.mockImplementation(async (taskKey?: string) => {
      if (taskKey) {
        if (state === "error") throw new Error("capture lookup unavailable");
        return { tasks: [] };
      }
      return {
        tasks: [
          { ...capture, key: "identity-provider", parentKey: undefined },
          {
            ...capture,
            key: "claude-plugin-registration",
            parentKey: undefined,
            title: "Distribute MCP servers to Claude Desktop",
          },
        ],
      };
    });
    mount("claude-desktop");
    await screen.findByText("Distribution task");
    expect(screen.queryByText("Could not load setup tasks")).toBeNull();
    expect(screen.queryByText("Optional capture setup unavailable")).toBeNull();
    expect(screen.queryByText("Unrelated task")).toBeNull();
  },
);

it("requires captured evidence even for a legacy Done instructions task", async () => {
  mocks.fetch.mockImplementation(async (taskKey?: string) => ({
    tasks: taskKey
      ? [{ ...capture, status: "done", completedByFact: false }]
      : [],
  }));
  mount();
  fireEvent.click(
    await screen.findByRole("radio", { name: "Claude Enterprise" }),
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Verify conversation capture" }),
  );
  expect(
    screen.getByRole("button", { name: "Check for conversation" }),
  ).toBeTruthy();
  const done = screen.getByRole("button", { name: "Mark done" });
  expect(done.hasAttribute("disabled")).toBe(true);
  fireEvent.click(done);
  expect(mocks.update).not.toHaveBeenCalled();
});
