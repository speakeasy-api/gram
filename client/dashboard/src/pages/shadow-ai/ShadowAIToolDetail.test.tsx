import {
  cleanup,
  fireEvent,
  render as renderView,
  screen,
  within,
} from "@testing-library/react";
import {
  Children,
  isValidElement,
  type ReactElement,
  type ReactNode,
} from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { useRoutes } from "@/routes";
import { detectionHref } from "./detection-link";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AIDetectionDevice } from "@gram/client/models/components/aidetectiondevice.js";
import type { AIDetection } from "@gram/client/models/components/aidetection.js";
import type { ListAIDetectionUsersResult } from "@gram/client/models/components/listaidetectionusersresult.js";
import ShadowAIToolDetail from "./ShadowAIToolDetail";

const mocks = vi.hoisted(() => ({
  useAiDetectionUsers: vi.fn(),
  useParams: vi.fn(),
  refetch: vi.fn(),
}));

vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  useParams: mocks.useParams,
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
  useProjectSlugForRequests: () => "project",
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    can: () => true,
    hasScope: () => true,
    hasAnyScope: () => true,
    hasAllScopes: () => true,
    isLoading: false,
    grants: [],
    error: null,
  }),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-1" }),
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

vi.mock("@/components/page-layout", () => {
  function Page({ children }: { children: ReactNode }) {
    return <div>{children}</div>;
  }

  function Header({ children }: { children?: ReactNode }) {
    return <div>{children}</div>;
  }
  Header.Breadcrumbs = () => null;

  function Body({ children }: { children: ReactNode }) {
    return <main>{children}</main>;
  }

  function Section({ children }: { children: ReactNode }) {
    // Mirror the real compound layout: arbitrary children are not section slots.
    const slots: unknown[] = [
      Section.Title,
      Section.Description,
      Section.Body,
      Section.CTA,
    ];
    return (
      <section>
        {Children.toArray(children).filter(
          (child) => isValidElement(child) && slots.includes(child.type),
        )}
      </section>
    );
  }
  Section.Title = ({ children }: { children: ReactNode }) => (
    <h1>{children}</h1>
  );
  Section.Description = ({ children }: { children: ReactNode }) => (
    <p>{children}</p>
  );
  Section.Body = ({ children }: { children: ReactNode }) => <>{children}</>;
  Section.CTA = ({ children }: { children: ReactNode }) => <>{children}</>;

  return {
    Page: Object.assign(Page, {
      Header,
      Body,
      Section,
    }),
  };
});

vi.mock("@/components/shadow-ai/AIToolDecisionSheet", () => ({
  AIToolDecisionSheet: ({
    detection,
    open,
  }: {
    detection: AIDetection | null;
    open: boolean;
  }) =>
    open && detection ? (
      <div data-testid="decision-sheet" data-target-id={detection.targetId} />
    ) : null,
}));

vi.mock("@gram/client/react-query/aiDetectionUsers.js", () => ({
  useAiDetectionUsers: mocks.useAiDetectionUsers,
}));

function detection(overrides: Partial<AIDetection> = {}): AIDetection {
  return {
    targetId: "cursor",
    displayName: "Cursor",
    category: "harness",
    userCount: 2,
    deviceCount: 3,
    signals: ["installed", "running"],
    versions: ["1.7.49", "1.7.52"],
    firstSeen: new Date("2026-08-01T10:00:00Z"),
    lastSeen: new Date("2026-08-31T10:00:00Z"),
    access: {
      state: "unreviewed",
      decision: "unreviewed",
      enforceable: true,
    },
    ...overrides,
  };
}

function result(
  overrides: Partial<ListAIDetectionUsersResult> = {},
): ListAIDetectionUsersResult {
  return {
    detection: detection(),
    users: [
      {
        userEmail: "sam@example.com",
        deviceCount: 2,
        devicesTruncated: false,
        signals: ["installed", "running"],
        versions: ["1.7.49", "1.7.52"],
        firstSeen: new Date("2026-08-01T10:00:00Z"),
        lastSeen: new Date("2026-08-31T10:00:00Z"),
      },
      {
        userEmail: "alex@example.com",
        deviceCount: 1,
        devicesTruncated: false,
        signals: ["installed"],
        versions: [],
        firstSeen: new Date("2026-08-10T10:00:00Z"),
        lastSeen: new Date("2026-08-20T10:00:00Z"),
      },
    ],
    ...overrides,
  };
}

function loaded(data: ListAIDetectionUsersResult) {
  return {
    data,
    error: null,
    isError: false,
    isPending: false,
    isSuccess: true,
    isPlaceholderData: false,
    refetch: mocks.refetch,
  };
}

// The user column links to the identity page, which reads the location to
// carry the reader's window across.
const render = (ui: ReactElement) =>
  renderView(ui, {
    wrapper: ({ children }) => (
      <MemoryRouter
        initialEntries={["/org/projects/project/shadow-ai/harnesses/cursor"]}
      >
        {children}
      </MemoryRouter>
    ),
  });

describe("ShadowAIToolDetail", () => {
  beforeEach(() => {
    mocks.useParams.mockReturnValue({ targetId: "cursor" });
    mocks.useAiDetectionUsers.mockReturnValue(loaded(result()));
  });

  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it("lists every person the tool was detected for, linked to their identity page", () => {
    render(<ShadowAIToolDetail />);

    expect(mocks.useAiDetectionUsers).toHaveBeenCalledWith(
      { targetId: "cursor", afterEmail: undefined },
      undefined,
      { enabled: true, throwOnError: false },
    );
    expect(screen.getByRole("heading", { name: "Cursor" })).toBeTruthy();
    const summary = within(screen.getByRole("region", { name: "Users" }));
    expect(summary.getByRole("columnheader", { name: "User" })).toBeTruthy();
    expect(
      summary
        .getByRole("link", { name: "sam@example.com" })
        .getAttribute("href"),
    ).toBe(
      "/org/projects/project/identities/email%3Asam%40example.com/overview",
    );
    // The identity page's own evidence columns, per person instead of per tool.
    expect(summary.getByText("2 devices")).toBeTruthy();
    expect(summary.getByText("1 device")).toBeTruthy();
    expect(summary.getByText("Running")).toBeTruthy();
    expect(summary.getAllByText("Installed")).toHaveLength(2);
    expect(summary.getByText("1.7.49 · 1.7.52")).toBeTruthy();
  });

  it("shows all user-device pairs in one table with evidence scoped to each device", () => {
    const data = result();
    const device = (
      deviceSerial: string,
      versions: string[],
      signals: AIDetectionDevice["signals"],
    ) => ({
      deviceSerial,
      versions,
      signals,
      firstSeen: new Date("2026-08-11T10:00:00Z"),
      lastSeen: new Date("2026-08-21T10:00:00Z"),
    });
    data.users[0]!.devices = [
      device("SAM-SERIAL-001", ["1.7.49"], ["running"]),
      device("SAM-SERIAL-002", ["1.7.52"], ["installed"]),
    ];
    data.users[1]!.devices = [
      device("ALEX-SERIAL-003", ["2.0.0"], ["installed"]),
    ];
    mocks.useAiDetectionUsers.mockReturnValue(loaded(data));

    render(<ShadowAIToolDetail />);

    const evidence = within(
      screen.getByRole("region", { name: "Device evidence" }),
    );
    expect(evidence.getAllByRole("table")).toHaveLength(1);
    expect(evidence.getAllByRole("row")).toHaveLength(4);
    for (const [serial, email] of [
      ["SAM-SERIAL-001", "sam@example.com"],
      ["SAM-SERIAL-002", "sam@example.com"],
      ["ALEX-SERIAL-003", "alex@example.com"],
    ] as const) {
      const row = within(evidence.getByText(serial).closest("tr")!);
      expect(row.getByRole("link", { name: email })).toBeTruthy();
      expect(row.getAllByRole("link")).toHaveLength(1);
    }
    const row = within(evidence.getByText("SAM-SERIAL-001").closest("tr")!);
    expect(row.getByText("1.7.49")).toBeTruthy();
    expect(row.getByText("Running")).toBeTruthy();
    expect(row.queryByText("1.7.52")).toBeNull();
    expect(row.queryByText("Installed")).toBeNull();
  });

  it("uses device counts to distinguish unavailable evidence from missing serials", () => {
    const data = result();
    data.users[0]!.devices = [];
    data.users[1]!.devices = [];
    data.users[1]!.deviceCount = 0;
    mocks.useAiDetectionUsers.mockReturnValue(loaded(data));

    render(<ShadowAIToolDetail />);

    const evidence = within(
      screen.getByRole("region", { name: "Device evidence" }),
    );
    const sam = within(
      evidence.getByText("Device details unavailable.").closest("tr")!,
    );
    const alex = within(
      evidence
        .getByText("No device serials reported for these detections.")
        .closest("tr")!,
    );
    expect(sam.getByRole("link", { name: "sam@example.com" })).toBeTruthy();
    expect(alex.getByRole("link", { name: "alex@example.com" })).toBeTruthy();
    expect(
      sam.queryByText("No device serials reported for these detections."),
    ).toBeNull();
    expect(alex.queryByText("Device details unavailable.")).toBeNull();
    expect(sam.getAllByText("—")).toHaveLength(4);
    expect(alex.getAllByText("—")).toHaveLength(4);
  });

  it("treats an omitted zero-count device list as missing serials", () => {
    const data = result();
    data.users = [{ ...data.users[0]!, deviceCount: 0 }];
    delete data.users[0]!.devices;
    mocks.useAiDetectionUsers.mockReturnValue(loaded(data));

    render(<ShadowAIToolDetail />);

    expect(
      screen.getByText("No device serials reported for these detections."),
    ).toBeTruthy();
    expect(screen.queryByText("Device details unavailable.")).toBeNull();
  });

  it("pages through users with the API cursor and supports returning to the first page", () => {
    mocks.useAiDetectionUsers.mockReturnValue(
      loaded({ ...result(), nextCursor: "sam@example.com" }),
    );
    render(<ShadowAIToolDetail />);

    const previous = screen.getByRole("button", { name: "Previous users" });
    expect(previous.hasAttribute("disabled")).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Next users" }));
    expect(mocks.useAiDetectionUsers).toHaveBeenLastCalledWith(
      { targetId: "cursor", afterEmail: "sam@example.com" },
      undefined,
      { enabled: true, throwOnError: false },
    );
    fireEvent.click(previous);
    expect(mocks.useAiDetectionUsers).toHaveBeenLastCalledWith(
      { targetId: "cursor", afterEmail: undefined },
      undefined,
      { enabled: true, throwOnError: false },
    );
  });

  it.each(["error", "empty", "pending", "placeholder"] as const)(
    "keeps previous users available after a %s continuation and disables next",
    (state) => {
      const firstPage = loaded(result({ nextCursor: "sam@example.com" }));
      const continuation =
        state === "empty"
          ? loaded(result({ users: [] }))
          : {
              // Cached/placeholder data must not supply a usable next cursor.
              ...firstPage,
              data: state === "pending" ? undefined : firstPage.data,
              isSuccess: state === "placeholder",
              isError: state === "error",
              isPending: state === "pending",
              isPlaceholderData: state === "placeholder",
              error:
                state === "error" ? new Error("continuation failed") : null,
            };
      mocks.useAiDetectionUsers.mockImplementation(({ afterEmail }) =>
        afterEmail ? continuation : firstPage,
      );
      render(<ShadowAIToolDetail />);
      fireEvent.click(screen.getByRole("button", { name: "Next users" }));

      const previous = screen.getByRole("button", { name: "Previous users" });
      expect(previous.hasAttribute("disabled")).toBe(false);
      expect(
        screen
          .getByRole("button", { name: "Next users" })
          .hasAttribute("disabled"),
      ).toBe(true);
      if (state === "empty") {
        expect(screen.getByText("No more detected users")).toBeTruthy();
        expect(
          screen.queryByText("No enrolled device has reported this tool."),
        ).toBeNull();
      }
      if (state === "error") {
        expect(
          screen.getByText("Unable to load Shadow AI detections"),
        ).toBeTruthy();
        fireEvent.click(screen.getByRole("button", { name: "Retry" }));
        expect(mocks.refetch).toHaveBeenCalledOnce();
      }
      fireEvent.click(previous);
      expect(mocks.useAiDetectionUsers).toHaveBeenLastCalledWith(
        { targetId: "cursor", afterEmail: undefined },
        undefined,
        { enabled: true, throwOnError: false },
      );
      expect(screen.getByRole("region", { name: "Users" })).toBeTruthy();
    },
  );

  it.each([".", "..", "_", "acme/agent_1", "%2E", "%2E%2E"])(
    "requests the original target ID %s after following its detail link",
    async (targetId) => {
      const router =
        await vi.importActual<typeof import("react-router")>("react-router");
      mocks.useParams.mockImplementation(router.useParams);
      function InventoryLink() {
        const routes = useRoutes();
        return (
          <Link to={detectionHref(routes, { category: "assistant", targetId })}>
            Open tool
          </Link>
        );
      }
      renderView(
        <MemoryRouter>
          <Routes>
            <Route path="/" element={<InventoryLink />} />
            <Route
              path="/org/projects/project/shadow-ai/assistants/:targetId"
              element={<ShadowAIToolDetail />}
            />
          </Routes>
        </MemoryRouter>,
      );
      const link = screen.getByRole("link", { name: "Open tool" });
      const href = link.getAttribute("href")!;
      // A real browser must retain the same route rather than remove a dot segment.
      const url = new URL(href, "https://example.test");
      expect(url.pathname + url.search).toBe(href);
      fireEvent.click(link);
      expect(mocks.useAiDetectionUsers).toHaveBeenLastCalledWith(
        { targetId, afterEmail: undefined },
        undefined,
        { enabled: true, throwOnError: false },
      );
    },
  );

  it("explains bounded device evidence without reducing the full device count", () => {
    const data = result();
    data.users[0]!.devicesTruncated = true;
    data.users[0]!.deviceCount = 15;
    mocks.useAiDetectionUsers.mockReturnValue(loaded(data));
    render(<ShadowAIToolDetail />);

    expect(
      screen.getByText(/Device evidence is limited to ten serials/),
    ).toBeTruthy();
    expect(screen.getByText("15 devices")).toBeTruthy();
  });

  it("labels an unknown serial without substituting a hostname or device count", () => {
    const data = result();
    data.users[0]!.devices = [
      {
        deviceSerial: "",
        signals: [],
        versions: [],
        firstSeen: new Date("2026-08-11T10:00:00Z"),
        lastSeen: new Date("2026-08-21T10:00:00Z"),
      },
    ];
    mocks.useAiDetectionUsers.mockReturnValue(loaded(data));

    render(<ShadowAIToolDetail />);

    const evidence = within(
      screen.getByRole("region", { name: "Device evidence" }),
    );
    const sam = within(evidence.getByText("Unknown serial").closest("tr")!);
    expect(sam.getByRole("link", { name: "sam@example.com" })).toBeTruthy();
    expect(sam.getAllByText("—").length).toBeGreaterThan(0);
    expect(sam.queryByText("2 devices")).toBeNull();
  });

  // Opening a row no longer opens the decision form, so the page carries it.
  it("offers the access decision for a tool that speaks MCP", () => {
    render(<ShadowAIToolDetail />);

    fireEvent.click(screen.getByRole("button", { name: "Decide access" }));

    expect(
      screen.getByTestId("decision-sheet").getAttribute("data-target-id"),
    ).toBe("cursor");
  });

  // A local model never reaches the gateway, so there is no decision to
  // offer: the same reason the Local Models tab records none.
  it("offers no decision for a local model", () => {
    mocks.useAiDetectionUsers.mockReturnValue(
      loaded(result({ detection: detection({ category: "local_model" }) })),
    );

    render(<ShadowAIToolDetail />);

    expect(screen.getByRole("heading", { name: "Cursor" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Decide access" })).toBeNull();
  });

  // The target row still comes back for a tool the inventory knows, so the
  // page keeps its name; only the list under it is empty.
  it("says when nobody was detected running the tool", () => {
    mocks.useAiDetectionUsers.mockReturnValue(loaded(result({ users: [] })));

    render(<ShadowAIToolDetail />);

    expect(screen.getByRole("heading", { name: "Cursor" })).toBeTruthy();
    expect(screen.getByText("No detected users")).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: "User" })).toBeNull();
  });

  // While the read is in flight there is no row to name the page by, so it
  // falls back to the id in the URL, and the body is a placeholder table:
  // skeleton bars under no header, rather than the users table with none.
  it("shows a placeholder table while the users load", () => {
    mocks.useAiDetectionUsers.mockReturnValue({
      data: undefined,
      error: null,
      isError: false,
      isPending: true,
    });

    const { container } = render(<ShadowAIToolDetail />);

    expect(screen.getByRole("heading", { name: "cursor" })).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: "User" })).toBeNull();
    expect(
      screen
        .getByRole("link", { name: "Back to Shadow AI" })
        .getAttribute("href"),
    ).toBe("/org/projects/project/shadow-mcp?tab=ai");
    expect(container.querySelector(".skeleton")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Decide access" })).toBeNull();
  });

  it("says when the detections could not be loaded", () => {
    mocks.useAiDetectionUsers.mockReturnValue({
      data: undefined,
      error: new Error("boom"),
      refetch: mocks.refetch,
      isError: true,
      isPending: false,
    });

    render(<ShadowAIToolDetail />);

    expect(
      screen.getByText("Unable to load Shadow AI detections"),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(mocks.refetch).toHaveBeenCalledOnce();
    // With no row to name it by, the page falls back to the id in the URL.
    expect(screen.getByRole("heading", { name: "cursor" })).toBeTruthy();
  });
});
