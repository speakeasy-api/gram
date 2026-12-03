import { afterEach, describe, expect, it, vi } from "vitest";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";

import { OrgWelcomeBanner } from "./OrgWelcomeBanner";

const announcementOn = vi.hoisted(() => ({ current: false }));
const TEST_ANNOUNCEMENT = vi.hoisted(() => ({
  id: "explore-demo",
  title: "Explore the demo org",
  body: "A read-only organization with simulated traffic.",
  cta: "Enter demo org",
  to: "/explore-demo",
}));

const projects = vi.hoisted(() => ({
  current: [{ id: "p1", name: "Alpha", slug: "alpha" }],
}));
const setupEligible = vi.hoisted(() => ({ current: true }));
const isAdmin = vi.hoisted(() => ({ current: true }));
const trial = vi.hoisted(() => ({
  current: null as { startedAt: Date; endsAt: Date } | null,
}));
const logsEnabled = vi.hoisted(() => ({ current: false }));
const overview = vi.hoisted(() => ({
  data: undefined as
    | {
        metrics: {
          totalToolCalls: number;
          totalChats: number;
          lastSeenUnixNano: string;
        };
      }
    | undefined,
  isPending: false,
  errorCount: 0,
}));
const platformMcpEnabled = vi.hoisted(() => ({ current: true }));
const featuresPending = vi.hoisted(() => ({ current: false }));
const recordCta = vi.hoisted(() => ({ mutate: vi.fn() }));
const member = vi.hoisted(() => ({
  enabled: false,
  connectionAuthorized: false,
  connectionAuthState: "unauthorized",
  isError: false,
  grantLoading: false,
  grantError: false,
  allowed: true,
  queryEnabled: false,
  pending: false,
  capture: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => true,
  useOrganization: () => ({
    id: "org1",
    slug: "acme",
    projects: projects.current,
  }),
  useSession: () => ({ trial: trial.current }),
  useUser: () => ({ id: "user1" }),
}));
vi.mock("@/contexts/Telemetry", () => ({
  useTelemetry: () => ({ capture: member.capture }),
}));
vi.mock("@/hooks/useOrganizationPlatformMCPOnboarding", () => ({
  useOrganizationPlatformMCPOnboarding: (
    _id: string,
    options: { enabled: boolean },
  ) => {
    member.queryEnabled = options.enabled;
    return {
      data: member.pending
        ? undefined
        : {
            enabled: member.enabled,
            connectionAuthorized: member.connectionAuthorized,
            connectionAuthState: member.connectionAuthState,
          },
      isError: member.isError,
      isPending: member.pending,
    };
  },
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "acme" }),
}));
vi.mock("@/hooks/useProductTier", () => ({
  useProductTier: () => (setupEligible.current ? "enterprise" : "base"),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) =>
      scope === "org:admin" ? isAdmin.current : member.allowed,
    isLoading: member.grantLoading,
    error: member.grantError ? new Error("grants unavailable") : null,
  }),
}));
vi.mock("@/hooks/useOrgWelcomeBanner", () => ({
  useOrgWelcomeBanner: () => ({ visible: true }),
}));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: () => ({
    data: featuresPending.current
      ? undefined
      : {
          logsEnabled: logsEnabled.current,
          platformMcpEnabled: platformMcpEnabled.current,
        },
    isPending: featuresPending.current,
  }),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
vi.mock(
  "@gram/client/react-query/recordPlatformMCPDashboardCtaEvent.js",
  () => ({
    useRecordPlatformMCPDashboardCtaEventMutation: () => recordCta,
  }),
);
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQuery: () => ({
    data: overview.isPending ? undefined : overview.data,
    isPending: overview.isPending,
    errorUpdateCount: overview.errorCount,
  }),
}));
vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  Link: ({
    to,
    children,
    onClick,
  }: {
    to: string;
    children: React.ReactNode;
    onClick?: () => void;
  }) => (
    <a href={to} onClick={onClick}>
      {children}
    </a>
  ),
}));
vi.mock("@/components/ui/Button", () => ({
  Button: ({
    children,
    onClick,
    ...props
  }: React.ButtonHTMLAttributes<HTMLButtonElement>) => (
    <button type="button" onClick={onClick} {...props}>
      {children}
    </button>
  ),
}));
vi.mock("./orgHomeAnnouncements", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("./orgHomeAnnouncements")>();
  return {
    ...actual,
    activeOrgHomeAnnouncement: () =>
      announcementOn.current ? TEST_ANNOUNCEMENT : null,
  };
});

const renderBanner = () =>
  render(<OrgWelcomeBanner />, { wrapper: MemoryRouter });

const hrefFor = (cta: string) =>
  screen.getByText(cta).closest("a")?.getAttribute("href");

const activeTrial = () => {
  const now = Date.now();
  return {
    startedAt: new Date(now - 24 * 60 * 60 * 1000),
    endsAt: new Date(now + 6 * 24 * 60 * 60 * 1000),
  };
};

const expiredTrial = () => {
  const now = Date.now();
  return {
    startedAt: new Date(now - 14 * 24 * 60 * 60 * 1000),
    endsAt: new Date(now - 24 * 60 * 60 * 1000),
  };
};

function withData() {
  logsEnabled.current = true;
  overview.isPending = false;
  overview.data = {
    metrics: { totalToolCalls: 10, totalChats: 2, lastSeenUnixNano: "1" },
  };
}

afterEach(() => {
  // Clears the storage stores' in-memory copies while a banner is mounted.
  act(() => {
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
  });
  cleanup();
  localStorage.clear();
  projects.current = [{ id: "p1", name: "Alpha", slug: "alpha" }];
  setupEligible.current = true;
  isAdmin.current = true;
  trial.current = null;
  logsEnabled.current = false;
  overview.data = undefined;
  overview.isPending = false;
  overview.errorCount = 0;
  platformMcpEnabled.current = true;
  featuresPending.current = false;
  recordCta.mutate.mockReset();
  member.capture.mockReset();
  member.enabled = false;
  member.connectionAuthorized = false;
  member.connectionAuthState = "unauthorized";
  member.isError = false;
  member.grantLoading = false;
  member.grantError = false;
  member.allowed = true;
  member.queryEnabled = false;
  member.pending = false;
  announcementOn.current = false;
});

describe("OrgWelcomeBanner", () => {
  it("paints the brand mesh on the hero", () => {
    const { container } = renderBanner();
    const section = container.querySelector("section");
    expect(section?.className).toContain("bg-gradient-to-br");
    expect(section?.className).toContain("from-card");
  });

  it("trial admin: demo, guide, enterprise — no announcement", () => {
    announcementOn.current = true;
    trial.current = activeTrial();
    renderBanner();

    expect(hrefFor("Enter demo org")).toBe("/explore-demo");
    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(hrefFor("Begin rollout")).toBe("/acme/setup");
    expect(screen.queryByText("Announcement")).toBeNull();
    expect(
      screen.getByRole("heading", { name: /Choose your\s+first move/ }),
    ).toBeTruthy();
  });

  it("trial member: demo and guide only", () => {
    announcementOn.current = true;
    trial.current = activeTrial();
    isAdmin.current = false;
    setupEligible.current = false;
    renderBanner();

    expect(hrefFor("Enter demo org")).toBe("/explore-demo");
    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(screen.queryByText("Begin rollout")).toBeNull();
    expect(screen.queryByText("Announcement")).toBeNull();
  });

  it("non-trial admin, zero data: guide and enterprise", () => {
    renderBanner();

    expect(screen.queryByText("Enter demo org")).toBeNull();
    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(hrefFor("Begin rollout")).toBe("/acme/setup");
    expect(screen.queryByText("Announcement")).toBeNull();
  });

  it("non-trial admin, has data: platform MCP and enterprise", () => {
    withData();
    renderBanner();

    expect(hrefFor("Set up Platform MCP")).toBe(
      "/acme/headless?entrySource=organization_home",
    );
    expect(hrefFor("Begin rollout")).toBe("/acme/setup");
    expect(screen.queryByText("Announcement")).toBeNull();
    expect(
      screen.getByRole("heading", { name: /Pick up where\s+you left off/ }),
    ).toBeTruthy();
  });

  it("shows no headline or cards until the data that picks them loads", () => {
    featuresPending.current = true;
    const { rerender } = renderBanner();
    expect(screen.getByRole("status")).toBeTruthy();
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByText(/first move/)).toBeNull();
    expect(screen.queryByText("Open the guide")).toBeNull();

    featuresPending.current = false;
    withData();
    overview.isPending = true;
    rerender(<OrgWelcomeBanner />);
    expect(screen.getByRole("status")).toBeTruthy();
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();

    overview.isPending = false;
    rerender(<OrgWelcomeBanner />);
    expect(
      screen.getByRole("heading", { name: "Pick up where you left off" }),
    ).toBeTruthy();
    expect(screen.getByText("Set up Platform MCP")).toBeTruthy();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("shows the last banner at once on a return visit, then refreshes it", () => {
    withData();
    renderBanner().unmount();

    overview.isPending = true;
    const { rerender } = renderBanner();
    expect(screen.queryByRole("status")).toBeNull();
    expect(
      screen.getByRole("heading", { name: "Pick up where you left off" }),
    ).toBeTruthy();
    expect(screen.getByText("Set up Platform MCP")).toBeTruthy();
    // One impression per visit, counted as soon as the remembered card shows.
    expect(recordCta.mutate).toHaveBeenCalledTimes(2);

    overview.isPending = false;
    overview.data = {
      metrics: { totalToolCalls: 0, totalChats: 0, lastSeenUnixNano: "0" },
    };
    rerender(<OrgWelcomeBanner />);
    expect(
      screen.getByRole("heading", { name: /Choose your\s+first move/ }),
    ).toBeTruthy();
    expect(screen.getByText("Open the guide")).toBeTruthy();
  });

  it("writes nothing while loading and drops a dismissed member card from the remembered banner", () => {
    const key = "gram-org-welcome-banner-last:user1:org1";
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    withData();
    overview.isPending = true;
    const first = renderBanner();
    expect(localStorage.getItem(key)).toBeNull();

    overview.isPending = false;
    first.rerender(<OrgWelcomeBanner />);
    expect(JSON.parse(localStorage.getItem(key) ?? "{}")).toEqual({
      cardIds: ["defaultProject", "memberPlatformMcp"],
      isZeroData: false,
    });
    first.unmount();

    overview.isPending = true;
    renderBanner();
    expect(screen.getByText("Connect your agent")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Dismiss Platform MCP suggestion"));
    expect(screen.queryByText("Connect your agent")).toBeNull();
    expect(screen.getByText("Open project")).toBeTruthy();
  });

  it("drops remembered admin cards once grants rule them out", () => {
    withData();
    renderBanner().unmount();

    isAdmin.current = false;
    setupEligible.current = false;
    overview.isPending = true;
    renderBanner();
    expect(screen.queryByText("Set up Platform MCP")).toBeNull();
    expect(screen.queryByText("Begin rollout")).toBeNull();
    expect(screen.getByRole("status")).toBeTruthy();
  });

  it("drops remembered cards that loaded features or onboarding rule out", () => {
    withData();
    renderBanner().unmount();
    recordCta.mutate.mockReset();
    platformMcpEnabled.current = false;
    overview.isPending = true;
    const admin = renderBanner();
    expect(screen.queryByText("Set up Platform MCP")).toBeNull();
    expect(screen.getByText("Begin rollout")).toBeTruthy();
    expect(recordCta.mutate).not.toHaveBeenCalled();

    localStorage.setItem(
      "gram-org-welcome-banner-last:user1:org1",
      JSON.stringify({
        cardIds: ["defaultProject", "memberPlatformMcp"],
        isZeroData: false,
      }),
    );
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: null }));
    });
    admin.unmount();
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    member.connectionAuthorized = true;
    member.connectionAuthState = "active";
    renderBanner();
    expect(screen.getByText("Open project")).toBeTruthy();
    expect(screen.queryByText("Connect your agent")).toBeNull();
    expect(member.capture).not.toHaveBeenCalled();
  });

  it("falls back to the guide when activity fails, and stays there on a refetch", () => {
    const key = "gram-org-welcome-banner-last:user1:org1";
    logsEnabled.current = true;
    overview.errorCount = 1;
    const { rerender } = renderBanner();
    expect(screen.getByText("Open the guide")).toBeTruthy();
    expect(localStorage.getItem(key)).toBeNull();

    overview.isPending = true;
    rerender(<OrgWelcomeBanner />);
    expect(screen.getByText("Open the guide")).toBeTruthy();
    expect(screen.queryByRole("status")).toBeNull();
    expect(localStorage.getItem(key)).toBeNull();
  });

  it("drops a remembered demo card once the trial has ended", () => {
    trial.current = activeTrial();
    renderBanner().unmount();

    trial.current = expiredTrial();
    logsEnabled.current = true;
    overview.isPending = true;
    renderBanner();
    expect(screen.queryByText("Enter demo org")).toBeNull();
    expect(screen.getByText("Open the guide")).toBeTruthy();
  });

  it("waits for product features before a remembered setup impression", () => {
    withData();
    renderBanner().unmount();
    recordCta.mutate.mockReset();

    featuresPending.current = true;
    const { rerender } = renderBanner();
    expect(screen.getByText("Set up Platform MCP")).toBeTruthy();
    expect(recordCta.mutate).not.toHaveBeenCalled();

    featuresPending.current = false;
    rerender(<OrgWelcomeBanner />);
    expect(recordCta.mutate).toHaveBeenCalledTimes(1);
  });

  it("does not write back when another tab changes the remembered banner", () => {
    const key = "gram-org-welcome-banner-last:user1:org1";
    withData();
    renderBanner();
    const mine = localStorage.getItem(key);
    const theirs = JSON.stringify({ cardIds: ["guide"], isZeroData: true });
    act(() => {
      localStorage.setItem(key, theirs);
      window.dispatchEvent(
        new StorageEvent("storage", { key, newValue: theirs }),
      );
    });
    expect(mine).not.toBe(theirs);
    expect(localStorage.getItem(key)).toBe(theirs);
  });

  it("ignores a remembered banner it cannot read", () => {
    localStorage.setItem("gram-org-welcome-banner-last:user1:org1", "{oops");
    featuresPending.current = true;
    renderBanner();
    expect(screen.getByRole("status")).toBeTruthy();
  });

  it("shows one skeleton card per card that will load", () => {
    const skeletonCards = (container: HTMLElement) =>
      container.querySelectorAll(".skeleton:not([role=status])").length;

    withData();
    overview.isPending = true;
    const admin = renderBanner();
    expect(skeletonCards(admin.container)).toBe(2);
    admin.unmount();

    setupEligible.current = false;
    const noRollout = renderBanner();
    expect(skeletonCards(noRollout.container)).toBe(1);
    noRollout.unmount();

    member.grantLoading = true;
    const unknown = renderBanner();
    expect(skeletonCards(unknown.container)).toBe(2);
  });

  it("reserves the member card row while the overview is pending", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    withData();
    overview.isPending = true;
    const { container, rerender } = renderBanner();
    expect(
      container.querySelectorAll(".skeleton:not([role=status])"),
    ).toHaveLength(2);
    expect(screen.queryByText("Connect your agent")).toBeNull();
    expect(member.capture).not.toHaveBeenCalled();

    overview.isPending = false;
    rerender(<OrgWelcomeBanner />);
    expect(screen.getAllByRole("link")).toHaveLength(2);
    expect(screen.getByText("Connect your agent")).toBeTruthy();
  });

  it("shows no headline or cards while grants load", () => {
    member.grantLoading = true;
    renderBanner();
    expect(screen.getByRole("status")).toBeTruthy();
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("holds the banner and the member impression until onboarding loads", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    member.pending = true;
    const { rerender } = renderBanner();
    expect(screen.getByRole("status")).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
    expect(member.capture).not.toHaveBeenCalled();

    member.pending = false;
    rerender(<OrgWelcomeBanner />);
    expect(screen.getByText("Connect your agent")).toBeTruthy();
    expect(member.capture).toHaveBeenCalledTimes(1);
  });

  it("holds the member impression while another input loads", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    featuresPending.current = true;
    const { rerender } = renderBanner();
    expect(screen.getByRole("status")).toBeTruthy();
    expect(member.capture).not.toHaveBeenCalled();

    featuresPending.current = false;
    rerender(<OrgWelcomeBanner />);
    expect(screen.getByText("Connect your agent")).toBeTruthy();
    expect(member.capture).toHaveBeenCalledTimes(1);
  });

  it("does not wait on onboarding once the member card is dismissed", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.pending = true;
    localStorage.setItem(
      "gram:platform-mcp-member-promotion:v1:user1:org1",
      "true",
    );
    renderBanner();
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.getByText("Open the guide")).toBeTruthy();
  });

  it("shows a trial org its cards without waiting for features", () => {
    trial.current = activeTrial();
    featuresPending.current = true;
    renderBanner();
    expect(screen.getByText("Enter demo org")).toBeTruthy();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("substitutes guide when Platform MCP is off", () => {
    withData();
    platformMcpEnabled.current = false;
    renderBanner();

    expect(screen.queryByText("Set up Platform MCP")).toBeNull();
    expect(hrefFor("Open the guide")).toBe("/guide");
  });

  it("shows the member connection as a dismissible hero card without a second banner", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    const { rerender } = renderBanner();

    expect(hrefFor("Connect your agent")).toBe(
      "/acme/headless?entrySource=organization_home",
    );
    expect(screen.getByText("Use Speakeasy from your agent")).toBeTruthy();
    expect(member.queryEnabled).toBe(true);
    expect(member.capture).toHaveBeenCalledWith("platform_mcp_member_cta", {
      action: "impression",
      workflow: "organization_home",
    });
    rerender(<OrgWelcomeBanner />);
    expect(member.capture).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByText("Connect your agent"));
    expect(member.capture).toHaveBeenCalledWith("platform_mcp_member_cta", {
      action: "selected",
      workflow: "organization_home",
    });
    fireEvent.click(screen.getByLabelText("Dismiss Platform MCP suggestion"));
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();
    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(member.capture).toHaveBeenCalledWith("platform_mcp_member_cta", {
      action: "dismissed",
      workflow: "organization_home",
    });
  });

  it("does not show the member card without grants or a usable scope", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    member.grantLoading = true;
    const { rerender } = renderBanner();
    expect(member.queryEnabled).toBe(false);
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();

    member.grantLoading = false;
    member.grantError = true;
    rerender(<OrgWelcomeBanner />);
    expect(member.queryEnabled).toBe(false);
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();

    member.grantError = false;
    member.allowed = false;
    rerender(<OrgWelcomeBanner />);
    expect(member.queryEnabled).toBe(false);
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();
  });

  it("does not show the member card when connected or setup fails", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    member.enabled = true;
    member.connectionAuthorized = true;
    member.connectionAuthState = "active";
    const { rerender } = renderBanner();
    expect(member.queryEnabled).toBe(true);
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();

    member.connectionAuthorized = false;
    member.isError = true;
    rerender(<OrgWelcomeBanner />);
    expect(member.queryEnabled).toBe(true);
    expect(screen.queryByText("Use Speakeasy from your agent")).toBeNull();
  });

  it("non-trial member, zero data: guide only", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    renderBanner();

    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(screen.queryByText("Begin rollout")).toBeNull();
    expect(screen.queryByText("Announcement")).toBeNull();
    expect(
      screen.getByRole("heading", { name: "Let’s get started" }),
    ).toBeTruthy();
  });

  it("non-trial member, has data: default project only", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    withData();
    renderBanner();

    expect(hrefFor("Open project")).toBe("/acme/projects/alpha");
    expect(screen.getByText("Alpha")).toBeTruthy();
    expect(screen.queryByText("Announcement")).toBeNull();
  });

  it("treats an expired trial as non-trial", () => {
    trial.current = expiredTrial();
    renderBanner();

    expect(screen.queryByText("Enter demo org")).toBeNull();
    expect(hrefFor("Open the guide")).toBe("/guide");
  });

  it("shows a dismissible announcement when it is enabled", () => {
    announcementOn.current = true;
    isAdmin.current = false;
    setupEligible.current = false;
    renderBanner();

    expect(screen.getByText("Announcement")).toBeTruthy();
    expect(hrefFor(TEST_ANNOUNCEMENT.cta)).toBe("/explore-demo");
  });

  it("appends the announcement as a third card for a non-trial admin", () => {
    announcementOn.current = true;
    renderBanner();

    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(hrefFor("Begin rollout")).toBe("/acme/setup");
    expect(screen.getByText("Announcement")).toBeTruthy();
  });

  it("records a Platform MCP impression and selection from org home", () => {
    withData();
    renderBanner();

    expect(recordCta.mutate).toHaveBeenCalledWith({
      request: {
        recordDashboardCtaEventRequestBody: {
          action: "impression",
          surface: "organization_home",
        },
      },
    });

    fireEvent.click(screen.getByText("Set up Platform MCP"));

    expect(recordCta.mutate).toHaveBeenCalledWith({
      request: {
        recordDashboardCtaEventRequestBody: {
          action: "selected",
          surface: "organization_home",
        },
      },
    });
  });

  it("records rollout intent when the setup card is clicked", () => {
    trial.current = activeTrial();
    renderBanner();

    expect(screen.getByText("Assignable · resumable")).toBeTruthy();
    fireEvent.click(screen.getByText("Begin rollout"));

    expect(localStorage.getItem("gram-org-welcome-rollout-started:acme")).toBe(
      "true",
    );
  });

  it("shows resume copy after rollout intent is recorded", () => {
    trial.current = activeTrial();
    localStorage.setItem("gram-org-welcome-rollout-started:acme", "true");
    renderBanner();

    expect(screen.getByText("Continue enterprise rollout")).toBeTruthy();
    expect(hrefFor("Resume rollout")).toBe("/acme/setup");
  });

  it("drops the setup card when the org cannot run the wizard", () => {
    trial.current = activeTrial();
    setupEligible.current = false;
    renderBanner();

    expect(screen.queryByText("Begin rollout")).toBeNull();
    expect(screen.getByText("Enter demo org")).toBeTruthy();
  });

  it("treats an org with no projects as zero data", () => {
    projects.current = [];
    renderBanner();

    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(
      (
        screen.queryByText("Begin rollout") ??
        screen.getByText("Resume rollout")
      )
        .closest("a")
        ?.getAttribute("href"),
    ).toBe("/acme/setup");
    expect(screen.queryByText("Open project")).toBeNull();
  });

  it("prefers the last-visited project, then default", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    withData();
    projects.current = [
      { id: "p1", name: "Alpha", slug: "alpha" },
      { id: "p2", name: "Default", slug: "default" },
    ];

    renderBanner();
    expect(hrefFor("Open project")).toBe("/acme/projects/default");

    cleanup();
    localStorage.setItem("preferredProject", "alpha");
    renderBanner();
    expect(hrefFor("Open project")).toBe("/acme/projects/alpha");
  });

  it("dismisses the announcement without removing path cards", () => {
    announcementOn.current = true;
    isAdmin.current = false;
    setupEligible.current = false;
    const { container } = renderBanner();

    fireEvent.click(screen.getByLabelText("Dismiss announcement"));

    expect(screen.queryByText("Announcement")).toBeNull();
    expect(hrefFor("Open the guide")).toBe("/guide");
    expect(
      localStorage.getItem(
        `gram-org-home-announcement:acme:${TEST_ANNOUNCEMENT.id}`,
      ),
    ).toBe("true");
    const grid = [...container.querySelectorAll("div")].find((el) =>
      el.className.includes("lg:grid-cols-2"),
    );
    expect(grid).toBeTruthy();
  });

  it("keeps two cards on a 2-col grid and three on a 3-col grid", () => {
    isAdmin.current = false;
    setupEligible.current = false;
    const two = renderBanner();
    expect(
      [...two.container.querySelectorAll("div")].some((el) =>
        el.className.includes("lg:grid-cols-2"),
      ),
    ).toBe(true);

    two.unmount();
    trial.current = activeTrial();
    isAdmin.current = true;
    setupEligible.current = true;
    const three = renderBanner();
    expect(
      [...three.container.querySelectorAll("div")].some((el) =>
        el.className.includes("lg:grid-cols-3"),
      ),
    ).toBe(true);
  });
});
