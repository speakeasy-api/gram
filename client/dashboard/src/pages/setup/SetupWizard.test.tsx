import type { ReactNode } from "react";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SetupTask } from "@gram/client/models/components/setuptask.js";
import SetupWizard from "./SetupWizard";
import { StepSection } from "./components/step-section";

const mocks = vi.hoisted(() => ({
  setupQuery: vi.fn(),
  update: vi.fn(),
  updatePending: false,
  invalidate: vi.fn(),
  showPylonChat: vi.fn(),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
  navigate: vi.fn(),
  searchParams: new URLSearchParams(),
  setSearchParams: vi.fn(),
}));

vi.mock("react-router", () => ({
  useParams: () => ({ orgSlug: "org" }),
  useSearchParams: () => [mocks.searchParams, mocks.setSearchParams],
  useNavigate: () => mocks.navigate,
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("./components/setup-shell", () => ({
  SetupShell: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
// A stand-in card with two real StepSections, so the rail is fed the same
// way the real cards feed it.
vi.mock("./components/setup-task-content", () => ({
  SetupTaskContent: ({
    taskKey,
    onComplete,
    onSupport,
    onRefreshEvidence,
  }: {
    taskKey: string;
    onComplete: () => void;
    onSupport: () => void;
    onRefreshEvidence: () => Promise<void>;
  }) => (
    <div>
      <p>Content for {taskKey}</p>
      {taskKey !== "anthropic-observability" ? null : (
        <>
          <StepSection
            index={1}
            slug="publish-marketplace"
            title="Publish plugin marketplace"
          >
            <span>marketplace body</span>
          </StepSection>
          <StepSection index={2} slug="confirm-traffic" title="Confirm traffic">
            <span>traffic body</span>
          </StepSection>
        </>
      )}
      <button onClick={() => void onRefreshEvidence()}>Refresh evidence</button>
      <button onClick={onComplete}>Complete</button>
      <button onClick={onSupport}>Get support</button>
    </div>
  ),
}));
vi.mock("@/hooks/useOrganizationSetupTasks", () => ({
  buildOrganizationSetupTasksQuery: (...args: unknown[]) =>
    mocks.setupQuery(...args),
  invalidateOrganizationSetupTasks: (...args: unknown[]) =>
    mocks.invalidate(...args),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => "client",
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-one" }),
  useUser: () => ({ id: "user-one", email: "admin@example.test" }),
}));
// setup-cards pulls in every step, which needs the real module's exports.
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
  useQuery: (query: unknown) => query,
}));
vi.mock("@gram/client/react-query/updateSetupTask.js", () => ({
  useUpdateSetupTaskMutation: () => ({
    mutateAsync: mocks.update,
    isPending: mocks.updatePending,
  }),
}));
vi.mock("@/lib/pylon", () => ({ showPylonChat: mocks.showPylonChat }));
vi.mock("sonner", () => ({
  toast: { success: mocks.toastSuccess, error: mocks.toastError },
}));

function task(
  key: string,
  title: string,
  status: SetupTask["status"] = "todo",
  extra: Partial<SetupTask> = {},
): SetupTask {
  return {
    key,
    title,
    description: `${title} description`,
    status,
    completedByFact: false,
    blockedBy: [],
    hidden: false,
    group: false,
    ...extra,
  };
}

// The agent observability group precedes its card, as the server lists them.
// The wizard walks the cards and shows the group as a section label.
const tasks: SetupTask[] = [
  task("identity-provider", "Set up identity provider", "done"),
  task("anthropic-observability", "Set up Anthropic observability"),
  task("agent-observability", "Set up agent observability", "todo", {
    group: true,
  }),
  task("instrument-agents", "Set up observability in other platforms", "todo", {
    parentKey: "agent-observability",
  }),
];

function loaded(list: SetupTask[] = tasks) {
  return {
    data: { tasks: list },
    isPending: false,
    isSuccess: true,
    isError: false,
    refetch: vi.fn(),
  };
}

function rail(): HTMLElement {
  return screen.getByRole("navigation", { name: "Progress" });
}

/** The ?task= / ?step= the last navigation would have written. */
function lastParams(): URLSearchParams {
  const calls = mocks.setSearchParams.mock.calls;
  const [updater] = calls[calls.length - 1]!;
  return updater(new URLSearchParams("step=confirm-traffic"));
}

afterEach(cleanup);
beforeEach(() => {
  mocks.updatePending = false;
  mocks.searchParams = new URLSearchParams();
  mocks.setSearchParams.mockReset();
  mocks.navigate.mockReset();
  mocks.setupQuery.mockReset().mockReturnValue(loaded());
  mocks.update.mockReset().mockResolvedValue(tasks[1]);
  mocks.invalidate.mockReset();
  mocks.showPylonChat.mockReset();
  mocks.toastSuccess.mockReset();
  mocks.toastError.mockReset();
});

describe("SetupWizard", () => {
  it.each(["Complete", "Get support"])(
    "guards %s when prerequisites are unmet and explains what to finish",
    async (action) => {
      mocks.setupQuery.mockReturnValue(
        loaded(
          tasks.map((t) =>
            t.key === "anthropic-observability"
              ? { ...t, blockedBy: ["identity-provider"] }
              : { ...t, status: "todo" },
          ),
        ),
      );
      mocks.searchParams = new URLSearchParams("task=anthropic-observability");
      render(<SetupWizard />);

      fireEvent.click(screen.getByRole("button", { name: action }));

      await waitFor(() =>
        expect(mocks.toastError).toHaveBeenCalledWith(
          "Complete these prerequisites first: Set up identity provider.",
        ),
      );
      expect(
        screen.getByText(
          "Complete these prerequisites first: Set up identity provider.",
        ),
      ).toBeTruthy();
      expect(mocks.update).not.toHaveBeenCalled();
      expect(mocks.invalidate).not.toHaveBeenCalled();
      expect(mocks.toastSuccess).not.toHaveBeenCalled();
      expect(mocks.showPylonChat).not.toHaveBeenCalled();
      expect(mocks.setSearchParams).not.toHaveBeenCalled();
      expect(mocks.navigate).not.toHaveBeenCalled();

      // Prerequisites restrict status changes, not navigation through setup.
      fireEvent.click(screen.getByRole("button", { name: "Skip task" }));
      expect(lastParams().get("task")).toBe("other-platforms");
    },
  );

  it("lists every card in the rail and opens on the first one still open", () => {
    render(<SetupWizard />);

    expect(rail().textContent).toContain("Set up identity provider");
    expect(rail().textContent).toContain("Set up Anthropic observability");
    expect(rail().textContent).toContain(
      "Set up observability in other platforms",
    );
    expect(screen.getByText("1 of 3 tasks complete")).toBeTruthy();
    expect(
      screen.getByText("Content for anthropic-observability"),
    ).toBeTruthy();
  });

  it("walks the selected cards, without hidden ones", () => {
    render(<SetupWizard />);

    expect(mocks.setupQuery).toHaveBeenCalledWith("client", "org-one", false, {
      retry: false,
    });
  });

  it("leaves optional capture out of the default required walk", () => {
    mocks.setupQuery.mockReturnValue(
      loaded([
        ...tasks,
        task("claude-org-instructions", "Optional Cowork capture", "todo", {
          hidden: true,
        }),
      ]),
    );
    render(<SetupWizard />);
    expect(screen.queryByText("Optional Cowork capture")).toBeNull();
    expect(mocks.setupQuery).toHaveBeenCalledWith("client", "org-one", false, {
      retry: false,
    });
  });

  it.each(["claude-instructions", "claude-org-instructions", "claude-desktop"])(
    "opens hidden capture explicitly via %s without including other hidden cards",
    (slug) => {
      mocks.searchParams = new URLSearchParams(`task=${slug}`);
      mocks.setupQuery.mockImplementation((...args: unknown[]) =>
        args[4] === "claude-org-instructions"
          ? loaded([
              task(
                "claude-org-instructions",
                "Optional Cowork capture",
                "todo",
                { hidden: true, parentKey: "claude-desktop" },
              ),
            ])
          : loaded([
              ...tasks,
              task("configure-policies", "Configure policies", "todo"),
            ]),
      );
      render(<SetupWizard />);
      expect(mocks.setupQuery).toHaveBeenCalledWith(
        "client",
        "org-one",
        false,
        {
          retry: false,
          enabled: true,
        },
        "claude-org-instructions",
      );
      expect(rail().textContent).toContain("Set up identity provider");
      expect(rail().textContent).toContain("Set up Anthropic observability");
      expect(
        screen.getByText("Content for claude-org-instructions"),
      ).toBeTruthy();
      expect(screen.queryByText("Unrelated hidden card")).toBeNull();
      expect(
        rail().textContent!.indexOf("Optional Cowork capture"),
      ).toBeLessThan(rail().textContent!.indexOf("Configure policies"));
    },
  );

  it("shows unavailable instead of an unrelated task for an ineligible optional capture route", () => {
    mocks.searchParams = new URLSearchParams("task=claude-instructions");
    mocks.setupQuery.mockImplementation((...args: unknown[]) =>
      args[4] === "claude-org-instructions" ? loaded([]) : loaded(tasks),
    );
    render(<SetupWizard />);
    expect(screen.getByText("Optional capture setup unavailable")).toBeTruthy();
    expect(
      screen.queryByText("Content for anthropic-observability"),
    ).toBeNull();
    expect(
      screen.queryByText("Content for claude-org-instructions"),
    ).toBeNull();
    expect(rail().textContent).toContain("Set up identity provider");
    expect(rail().textContent).toContain("Set up Anthropic observability");
    expect(screen.queryByRole("button", { name: "Complete" })).toBeNull();
  });

  it("nests the open card's own sub-steps under it in the rail", () => {
    render(<SetupWizard />);

    const steps = screen.getByRole("list", { name: "Steps in this task" });
    expect(steps.textContent).toContain("Publish plugin marketplace");
    expect(steps.textContent).toContain("Confirm traffic");
    expect(rail().contains(steps)).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: /Confirm traffic/ }));

    expect(screen.getByText("traffic body").closest("section")?.hidden).toBe(
      false,
    );
  });

  it("opens on the card named by ?task=, by its URL slug", () => {
    mocks.searchParams = new URLSearchParams("task=other-platforms");
    render(<SetupWizard />);

    expect(screen.getByText("Content for instrument-agents")).toBeTruthy();
  });

  it("falls back to the first open card when ?task= names nothing here", () => {
    mocks.searchParams = new URLSearchParams("task=no-such-card");
    render(<SetupWizard />);

    expect(
      screen.getByText("Content for anthropic-observability"),
    ).toBeTruthy();
  });

  it("lands on the last card once every card is done", () => {
    mocks.setupQuery.mockReturnValue(
      loaded(tasks.map((t) => ({ ...t, status: "done" }))),
    );
    render(<SetupWizard />);

    expect(screen.getByText("Content for instrument-agents")).toBeTruthy();
    expect(screen.getByText("3 of 3 tasks complete")).toBeTruthy();
  });

  it("moves between cards from the rail, dropping the outgoing card's step", () => {
    render(<SetupWizard />);

    // A group's row opens its first open card.
    fireEvent.click(
      screen.getByRole("button", { name: /Set up agent observability/ }),
    );

    const params = lastParams();
    expect(params.get("task")).toBe("other-platforms");
    expect(params.get("step")).toBeNull();
    const [, options] = mocks.setSearchParams.mock.calls.at(-1)!;
    expect(options).toEqual({ replace: true });
  });

  it("skips to the next card without touching its status", () => {
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Skip task" }));

    expect(lastParams().get("task")).toBe("other-platforms");
    expect(mocks.update).not.toHaveBeenCalled();
  });

  it("steps back to the previous card", () => {
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Previous task" }));

    expect(lastParams().get("task")).toBe("idp");
  });

  it("has no previous on the first card and skips to the dashboard from the last", () => {
    mocks.searchParams = new URLSearchParams("task=idp");
    const view = render(<SetupWizard />);
    expect(screen.queryByRole("button", { name: "Previous task" })).toBeNull();

    mocks.searchParams = new URLSearchParams("task=other-platforms");
    view.rerender(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Skip to dashboard" }));
    expect(mocks.navigate).toHaveBeenCalledWith("/org");
  });

  it("completes the card and moves on to the next one", async () => {
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Complete" }));

    await waitFor(() =>
      expect(mocks.update).toHaveBeenCalledWith({
        request: {
          updateSetupTaskRequestBody: {
            taskKey: "anthropic-observability",
            status: "done",
          },
        },
      }),
    );
    await waitFor(() =>
      expect(lastParams().get("task")).toBe("other-platforms"),
    );
    expect(mocks.invalidate).toHaveBeenCalled();
    expect(mocks.toastSuccess).toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it("completes the last card and leaves for the dashboard", async () => {
    mocks.searchParams = new URLSearchParams("task=other-platforms");
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Complete" }));

    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith("/org"));
  });

  it("holds the reader's own moves while a completion is settling", () => {
    mocks.updatePending = true;
    render(<SetupWizard />);

    // Completing advances once its mutation lands; a move made in that
    // window would be overwritten a moment later, so none is taken.
    const previous = screen.getByRole("button", { name: "Previous task" });
    const skip = screen.getByRole("button", { name: "Skip task" });
    expect(previous.hasAttribute("disabled")).toBe(true);
    expect(skip.hasAttribute("disabled")).toBe(true);
    fireEvent.click(previous);
    fireEvent.click(skip);
    // Rail rows stop presenting as buttons rather than ignoring clicks.
    expect(
      screen.queryByRole("button", { name: /Set up identity provider/ }),
    ).toBeNull();
    fireEvent.click(screen.getByText("Set up identity provider"));
    // The nested sub-step list holds too.
    const subStep = screen.getByRole("button", { name: /Confirm traffic/ });
    expect(subStep.hasAttribute("disabled")).toBe(true);
    fireEvent.click(subStep);

    expect(mocks.setSearchParams).not.toHaveBeenCalled();
  });

  it("advances a verified task without rewriting its server-derived status", () => {
    mocks.setupQuery.mockReturnValue(
      loaded(tasks.map((t) => ({ ...t, completedByFact: true }))),
    );
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Complete" }));

    expect(lastParams().get("task")).toBe("other-platforms");
    expect(mocks.update).not.toHaveBeenCalled();
  });

  it("opens support for a verified task without changing its status", () => {
    mocks.setupQuery.mockReturnValue(
      loaded(tasks.map((t) => ({ ...t, completedByFact: true }))),
    );
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Get support" }));

    expect(mocks.showPylonChat).toHaveBeenCalledOnce();
    expect(mocks.update).not.toHaveBeenCalled();
  });

  it("keeps holding after the mutation resolves until the refetch lands", async () => {
    let finishInvalidate = () => {};
    mocks.invalidate.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finishInvalidate = resolve;
      }),
    );
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Complete" }));
    await waitFor(() => expect(mocks.invalidate).toHaveBeenCalled());

    // The mutation is done (isPending is false in this suite) but the
    // completion is still awaiting the refetch before it advances, so a
    // move now would be overwritten a moment later.
    const skip = screen.getByRole("button", { name: "Skip task" });
    expect(skip.hasAttribute("disabled")).toBe(true);
    fireEvent.click(skip);
    expect(
      screen.queryByRole("button", { name: /Set up identity provider/ }),
    ).toBeNull();
    fireEvent.click(screen.getByText("Set up identity provider"));
    expect(mocks.setSearchParams).not.toHaveBeenCalled();

    finishInvalidate();
    await waitFor(() =>
      expect(lastParams().get("task")).toBe("other-platforms"),
    );
    expect(mocks.setSearchParams).toHaveBeenCalledOnce();
  });

  it("stays put when completing fails", async () => {
    mocks.update.mockRejectedValueOnce(new Error("nope"));
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Complete" }));

    await waitFor(() => expect(mocks.toastError).toHaveBeenCalledWith("nope"));
    expect(mocks.setSearchParams).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it("persists awaiting support before opening chat and stays on the card", async () => {
    let finishUpdate = (_value: SetupTask) => {};
    mocks.update.mockReturnValueOnce(
      new Promise<SetupTask>((resolve) => {
        finishUpdate = resolve;
      }),
    );
    render(<SetupWizard />);

    const support = screen.getByRole("button", { name: "Get support" });
    fireEvent.click(support);
    fireEvent.click(support);

    expect(mocks.update).toHaveBeenCalledOnce();
    expect(mocks.showPylonChat).not.toHaveBeenCalled();

    finishUpdate(tasks[1]!);
    await waitFor(() => expect(mocks.showPylonChat).toHaveBeenCalledOnce());
    expect(
      screen.getByText("Content for anthropic-observability"),
    ).toBeTruthy();
    expect(mocks.setSearchParams).not.toHaveBeenCalled();
  });

  it("leaves for the dashboard when no card is selected", () => {
    mocks.setupQuery.mockReturnValue(loaded([]));
    render(<SetupWizard />);

    expect(screen.getByText("Nothing to set up")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Go to dashboard" }));
    expect(mocks.navigate).toHaveBeenCalledWith("/org");
  });

  it("offers a retry when the list fails to load", () => {
    const refetch = vi.fn();
    mocks.setupQuery.mockReturnValue({
      data: undefined,
      isPending: false,
      isSuccess: false,
      isError: true,
      refetch,
    });
    render(<SetupWizard />);

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(refetch).toHaveBeenCalledOnce();
  });
});

it("refuses a new manual capture completion but keeps Skip as navigation only", async () => {
  mocks.setupQuery.mockReturnValue(
    loaded([
      task("claude-org-instructions", "Capture Cowork conversations"),
      task("configure-policies", "Configure policies"),
    ]),
  );
  mocks.searchParams = new URLSearchParams("task=claude-instructions");
  render(<SetupWizard />);
  fireEvent.click(screen.getByRole("button", { name: "Complete" }));
  await waitFor(() =>
    expect(mocks.toastError).toHaveBeenCalledWith(
      "Capture a Cowork conversation before completing this task, or skip it for now.",
    ),
  );
  expect(mocks.update).not.toHaveBeenCalled();
  expect(mocks.setSearchParams).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Skip task" }));
  expect(mocks.setSearchParams).toHaveBeenCalledOnce();
  expect(mocks.update).not.toHaveBeenCalled();
});
it.each(["fact", "legacy"])(
  "allows confirmed %s capture completion",
  async (kind) => {
    mocks.setupQuery.mockReturnValue(
      loaded([
        task(
          "claude-org-instructions",
          "Capture Cowork conversations",
          "done",
          { completedByFact: kind === "fact" },
        ),
        task("configure-policies", "Configure policies"),
      ]),
    );
    mocks.searchParams = new URLSearchParams("task=claude-instructions");
    render(<SetupWizard />);
    fireEvent.click(screen.getByRole("button", { name: "Complete" }));
    await waitFor(() => expect(mocks.setSearchParams).toHaveBeenCalledOnce());
    if (kind === "fact") expect(mocks.update).not.toHaveBeenCalled();
  },
);

it("refreshes organization setup queries and unlocks capture only after observing new evidence", async () => {
  const capture = task(
    "claude-org-instructions",
    "Capture Cowork conversations",
  );
  const remaining = task("configure-policies", "Configure policies");
  mocks.setupQuery.mockReturnValue(loaded([capture, remaining]));
  mocks.searchParams = new URLSearchParams("task=claude-instructions");
  const { rerender } = render(<SetupWizard />);

  fireEvent.click(screen.getByRole("button", { name: "Refresh evidence" }));
  await waitFor(() =>
    expect(mocks.invalidate).toHaveBeenCalledWith({}, "org-one", {
      throwOnError: true,
    }),
  );
  // A successful refresh alone is not evidence of ingestion.
  fireEvent.click(screen.getByRole("button", { name: "Complete" }));
  expect(mocks.update).not.toHaveBeenCalled();
  expect(mocks.setSearchParams).not.toHaveBeenCalled();
  await waitFor(() =>
    expect(
      screen
        .getByRole("button", { name: "Skip task" })
        .hasAttribute("disabled"),
    ).toBe(false),
  );

  mocks.setupQuery.mockReturnValue(
    loaded([{ ...capture, status: "done", completedByFact: true }, remaining]),
  );
  rerender(<SetupWizard />);
  fireEvent.click(screen.getByRole("button", { name: "Complete" }));
  await waitFor(() => expect(mocks.setSearchParams).toHaveBeenCalledOnce());
  expect(mocks.update).not.toHaveBeenCalled();
});

it.each([
  "claude-plugin-registration",
  "claude-mcp-distribution",
  "claude-plugins",
])(
  "resolves assignment link %s without confusing capture and distribution",
  (slug) => {
    mocks.searchParams = new URLSearchParams(`task=${slug}`);
    const capture = task(
      "claude-org-instructions",
      "Optional capture",
      "in_progress",
      {
        hidden: true,
        parentKey: "claude-desktop",
        assignee: {
          userId: "user-one",
          email: "admin@example.test",
        },
      },
    );
    mocks.setupQuery.mockImplementation((...args: unknown[]) =>
      args[4] === "claude-org-instructions"
        ? loaded([capture])
        : loaded([
            task(
              "claude-plugin-registration",
              "Distribute MCP servers",
              "in_progress",
              { assignee: capture.assignee },
            ),
          ]),
    );
    render(<SetupWizard />);
    expect(
      screen.getByText(
        `Content for ${slug === "claude-plugin-registration" ? "claude-org-instructions" : "claude-plugin-registration"}`,
      ),
    ).toBeTruthy();
  },
);

it("does not reinterpret a legacy link using another member's capture assignment", () => {
  mocks.searchParams = new URLSearchParams("task=claude-plugin-registration");
  mocks.setupQuery.mockImplementation((...args: unknown[]) =>
    args[4] === "claude-org-instructions"
      ? loaded([
          task("claude-org-instructions", "Optional capture", "in_progress", {
            hidden: true,
            parentKey: "claude-desktop",
            assignee: {
              userId: "another-user",
              email: "other@example.test",
            },
          }),
        ])
      : loaded([task("claude-plugin-registration", "Distribute MCP servers")]),
  );
  render(<SetupWizard />);
  expect(
    screen.getByText("Content for claude-plugin-registration"),
  ).toBeTruthy();
  expect(screen.queryByText("Optional capture")).toBeNull();
});

it("shows an empty state when neither legacy assignment is available", () => {
  mocks.searchParams = new URLSearchParams("task=claude-plugin-registration");
  mocks.setupQuery.mockReturnValue(loaded([]));
  render(<SetupWizard />);
  expect(screen.getByText("Nothing to set up")).toBeTruthy();
});
