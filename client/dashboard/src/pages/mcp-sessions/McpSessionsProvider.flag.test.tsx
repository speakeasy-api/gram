import { TooltipProvider } from "@/components/ui/Tooltip";
import { TelemetryStateProvider } from "@/contexts/Telemetry";
import { fakePostHog } from "@/test/fakePostHog";
import { cleanup, render, screen } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  markConnectionHealthServed,
  resetConnectionHealthLatch,
} from "./connection-health/flag";
import McpSessionsProvider from "./McpSessionsProvider";

// The real flag hook, fed by a PostHog stand-in; McpSessionsProvider.test
// covers the page with the hook mocked.

const mounts = vi.hoisted(() => ({
  overview: 0,
  logs: 0,
  readsServed: true,
  access: "all" as "pending" | "none" | "own" | "all",
}));

vi.mock("./connection-health/access", async (original) => ({
  ...(await original<object>()),
  useConnectionHealthAccess: () => mounts.access,
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

vi.mock("@/contexts/Auth", async (original) => ({
  ...(await original<object>()),
  useProject: () => ({ id: "project_1", slug: "project" }),
  useSession: () => ({ user: { id: "user_1" }, organization: { id: "org_1" } }),
}));

vi.mock("@/components/detail/detail-frame", async (original) => ({
  ...(await original<object>()),
  DetailFrame: ({ children }: { children: React.ReactNode }) => children,
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => children,
}));

vi.mock("./providers", async (original) => ({
  ...(await original<object>()),
  useLastProvider: () => [null, vi.fn()],
  useProjectProviders: () => ({
    providers: [
      {
        id: "provider_1",
        slug: "acme-sso",
        projectId: "",
        sessionDurationHours: 24,
        clientIdMetadataAdmissionMode: "open",
      },
    ],
    isLoading: false,
    isError: false,
  }),
}));

// Each health view stands in for one that has read health data.
function useCountMount(key: "overview" | "logs") {
  useEffect(() => {
    mounts[key] += 1;
    if (mounts.readsServed) markConnectionHealthServed("user_1", "org_1");
  }, [key]);
}

vi.mock("./connection-health/OverviewTab", () => ({
  OverviewTab: () => {
    useCountMount("overview");
    return <div data-testid="overview" />;
  },
}));
vi.mock("./connection-health/ConnectionsViews", () => ({
  ConnectionsViews: ({ view }: { view: string }) => {
    useCountMount("logs");
    return <div data-testid={`views-${view}`} />;
  },
}));
vi.mock("./ConnectionsTab", () => ({
  ConnectionsTab: () => <div data-testid="old-connections" />,
}));

function Location() {
  const { pathname, search } = useLocation();
  return <output data-testid="location">{`${pathname}${search}`}</output>;
}

function renderProvider(url: string) {
  const posthog = fakePostHog();
  render(
    <TelemetryStateProvider telemetry={posthog.telemetry}>
      <TooltipProvider>
        <MemoryRouter initialEntries={[url]}>
          <Routes>
            <Route
              path="/mcp-sessions/:issuerId/*"
              element={<McpSessionsProvider />}
            />
            <Route
              path="/org/projects/project/mcp-sessions/:issuerId/*"
              element={<McpSessionsProvider />}
            />
          </Routes>
          <Location />
        </MemoryRouter>
      </TooltipProvider>
    </TelemetryStateProvider>,
  );
  return {
    location: () => screen.getByTestId("location").textContent,
    answer: posthog.answer,
    fail: posthog.fail,
  };
}

describe("McpSessionsProvider with a changing flag", () => {
  beforeEach(() => {
    resetConnectionHealthLatch();
    mounts.overview = 0;
    mounts.logs = 0;
    mounts.readsServed = true;
    mounts.access = "all";
  });
  afterEach(() => cleanup());

  it("keeps Overview open when the flag turns off after it loaded", () => {
    const page = renderProvider("/mcp-sessions/provider_1/overview");
    page.answer(true);
    expect(screen.getByTestId("overview")).toBeTruthy();
    page.answer(false);
    page.answer(undefined);
    expect(page.location()).toBe("/mcp-sessions/provider_1/overview");
    expect(screen.getByTestId("overview")).toBeTruthy();
    expect(mounts.overview).toBe(1);
  });

  it("keeps Connection Logs and its filters through a failed refresh", () => {
    const url = "/mcp-sessions/provider_1/connection-logs?status=failed";
    const page = renderProvider(url);
    page.answer(true);
    page.fail();
    page.answer(true);
    expect(page.location()).toBe(url);
    expect(screen.getByTestId("views-logs")).toBeTruthy();
    expect(mounts.logs).toBe(1);
  });

  it("follows the flag when the page's health reads are refused", () => {
    mounts.readsServed = false;
    const page = renderProvider("/mcp-sessions/provider_1/overview");
    page.answer(true);
    expect(screen.getByTestId("overview")).toBeTruthy();
    page.answer(false);
    expect(page.location()).toBe(
      "/org/projects/project/mcp-sessions/provider_1/connections",
    );
  });

  it("never shows health to a viewer who reads none, even once latched", () => {
    markConnectionHealthServed("user_1", "org_1");
    mounts.access = "none";
    const page = renderProvider("/mcp-sessions/provider_1/overview");
    page.answer(true);
    expect(page.location()).toBe(
      "/org/projects/project/mcp-sessions/provider_1/connections",
    );
    expect(mounts.overview).toBe(0);
  });

  it("sends a health URL to Connections, query kept, when the first answer is off", () => {
    const page = renderProvider(
      "/mcp-sessions/provider_1/connection-logs?status=failed",
    );
    page.answer(false);
    expect(page.location()).toBe(
      "/org/projects/project/mcp-sessions/provider_1/connections?status=failed",
    );
    expect(screen.getByTestId("old-connections")).toBeTruthy();
  });

  it("sends a health URL to Connections when the first answer is an error", () => {
    const page = renderProvider("/mcp-sessions/provider_1/overview");
    page.fail();
    expect(page.location()).toBe(
      "/org/projects/project/mcp-sessions/provider_1/connections",
    );
    expect(screen.getByTestId("old-connections")).toBeTruthy();
  });

  it("renders nothing on a health URL until PostHog answers", () => {
    const page = renderProvider("/mcp-sessions/provider_1/overview");
    expect(page.location()).toBe("/mcp-sessions/provider_1/overview");
    expect(screen.queryByTestId("overview")).toBeNull();
  });
});
