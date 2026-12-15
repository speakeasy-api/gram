import { act, renderHook } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { routeToNavAction } from "@/components/command-palette/navigation-actions";
import type { FeatureFlagResult } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";
import { useRoutes } from "@/routes";
import { useProjectNavRoutes } from "./useProjectNavRoutes";

const testState = vi.hoisted(() => ({
  projectId: "project_a",
  assistantsAvailable: true,
  featureFlags: {} as Record<string, FeatureFlagResult>,
  productFeatures: {
    isSuccess: true,
    data: { signalsIntelligenceEnabled: false },
  },
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: (flag: string) => testState.featureFlags[flag],
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: testState.projectId }),
  useOrganization: () => ({ id: "organization_a" }),
}));

vi.mock("./useAssistantsAvailability", () => ({
  useAssistantsAvailable: () => testState.assistantsAvailable,
  useProjectAssistantAvailable: () => testState.assistantsAvailable,
}));

vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: () => testState.productFeatures,
}));

function unavailableFeatureFlag(
  status: "loading" | "missing" | "error",
): FeatureFlagResult {
  return { status };
}

beforeEach(() => {
  testState.projectId = "project_a";
  testState.assistantsAvailable = true;
  testState.productFeatures = {
    isSuccess: true,
    data: { signalsIntelligenceEnabled: false },
  };
  testState.featureFlags = {
    [FEATURE_FLAGS.channels]: unavailableFeatureFlag("loading"),
    [FEATURE_FLAGS.explore]: unavailableFeatureFlag("loading"),
    [FEATURE_FLAGS.orgMemory]: unavailableFeatureFlag("loading"),
    [FEATURE_FLAGS.intentPolicies]: unavailableFeatureFlag("loading"),
  };
});

// Routes are compared by href: each useRoutes call builds its own objects.
let routes: ReturnType<typeof useRoutes>;
beforeAll(() => {
  routes = renderHook(() => useRoutes(), { wrapper: MemoryRouter }).result
    .current;
});

const renderNav = () =>
  renderHook(() => useProjectNavRoutes(), { wrapper: MemoryRouter });

describe("useProjectNavRoutes", () => {
  it("only includes Channels when its flag is on", () => {
    const { result, rerender } = renderNav();
    const channels = () =>
      result.current.find(
        (entry) => entry.route.href() === routes.channels.href(),
      );
    expect(channels()).toBeUndefined();

    testState.featureFlags[FEATURE_FLAGS.channels] = { status: "enabled" };
    rerender();
    expect(channels()).toEqual(
      expect.objectContaining({
        scope: [],
        resourceId: "project_a",
        projectId: "project_a",
      }),
    );

    testState.featureFlags[FEATURE_FLAGS.channels] = { status: "disabled" };
    rerender();
    expect(channels()).toBeUndefined();
  });

  it("removes Signals Intelligence when entitlement is disabled or a refresh fails", () => {
    testState.productFeatures.data.signalsIntelligenceEnabled = true;
    const { result, rerender } = renderNav();
    const visible = () =>
      result.current.some(
        (entry) => entry.route.href() === routes.signalsIntelligence.href(),
      );
    expect(visible()).toBe(true);

    // Cached enabled data must not keep navigation open after a failed check.
    testState.productFeatures.isSuccess = false;
    rerender();
    expect(visible()).toBe(false);

    testState.productFeatures.isSuccess = true;
    testState.productFeatures.data.signalsIntelligenceEnabled = false;
    rerender();
    expect(visible()).toBe(false);
  });

  it("includes agents, sessions and remote providers in project navigation", () => {
    const { result } = renderNav();
    expect(result.current.map((entry) => entry.route.href())).toEqual(
      expect.arrayContaining([
        routes.identities.agents.href(),
        routes.mcpSessions.href(),
        routes.remoteIdentityProviders.href(),
      ]),
    );
  });

  it("lists the two rosters and keeps the old agents page out of nav", () => {
    const { result } = renderNav();

    expect(
      result.current.find(
        (entry) => entry.route.href() === routes.agents.href(),
      ),
    ).toBeUndefined();
    expect(
      result.current.find(
        (entry) => entry.route.href() === routes.identities.people.href(),
      )?.scope,
    ).toEqual(["project:read"]);
    expect(
      result.current.find(
        (entry) => entry.route.href() === routes.identities.agents.href(),
      ),
    ).toBeTruthy();
  });

  it("uses the selected project's read grant for MCP Sign-in", () => {
    const { result, rerender } = renderNav();
    const sessions = () =>
      result.current.find(
        (entry) => entry.route.href() === routes.mcpSessions.href(),
      );
    expect(sessions()?.scope).toEqual(["project:read"]);
    expect(sessions()?.resourceId).toBe("project_a");
    testState.projectId = "project_b";
    rerender();
    expect(sessions()?.resourceId).toBe("project_b");
  });

  it.each(["enabled", "disabled"] as const)(
    "never marks MCP Sign-in as beta with connection health %s",
    (status) => {
      testState.featureFlags[FEATURE_FLAGS.mcpConnectionHealth] = { status };
      const { result } = renderNav();
      const sessions = result.current.find(
        (entry) => entry.route.href() === routes.mcpSessions.href(),
      );
      expect(sessions).toBeTruthy();
      expect(sessions?.route.stage).toBeUndefined();
    },
  );

  it("keeps Agent Sessions discoverable for members who can read their own history", () => {
    const { result } = renderNav();
    const sessions = result.current.find(
      (entry) => entry.route.href() === routes.agentSessions.href(),
    );
    // Command K registers these routes as page actions. Requiring chat:read
    // here would hide the search destination from owners without that grant.
    expect(sessions?.scope).toEqual(["project:read"]);
  });

  it("keeps Tool Logs reachable for members who can read their own logs", () => {
    const { result } = renderNav();
    const logs = result.current.find(
      (entry) => entry.route.href() === routes.logs.href(),
    );
    // Without log:read the page shows the member's own sessions and agents,
    // so neither the sidebar nor Command K may hide it behind that scope.
    expect(logs?.scope).toEqual(["project:read"]);
    expect(logs?.resourceId).toBe("project_a");
  });

  it("lists Identity before MCP Gateway, Security and Policy, and Observability", () => {
    const { result } = renderNav();
    const navRoutes = result.current.map((entry) => entry.route.href());
    expect(navRoutes.slice(2, 6)).toEqual([
      routes.identities.people.href(),
      routes.identities.agents.href(),
      routes.mcpSessions.href(),
      routes.remoteIdentityProviders.href(),
    ]);
    expect(navRoutes.indexOf(routes.mcp.href())).toBeLessThan(
      navRoutes.indexOf(routes.riskEvents.href()),
    );
    expect(navRoutes.indexOf(routes.policyCenter.href())).toBeLessThan(
      navRoutes.indexOf(routes.costs.href()),
    );
  });

  it("lists Shadow AI after Guardrails with the compatible MCP destination", () => {
    const { result } = renderNav();

    const titles = result.current.map((entry) => entry.route.title);
    expect(titles.indexOf("Shadow AI")).toBe(titles.indexOf("Guardrails") + 1);
    expect(titles.filter((title) => title === "Shadow AI")).toHaveLength(1);
    expect(titles).not.toContain("Shadow MCP");
    const shadowAI = result.current.find(
      (entry) => entry.route.title === "Shadow AI",
    );
    expect(shadowAI?.scope).toEqual(["org:admin"]);
    expect(shadowAI?.route.href()).toBe("/org/projects/project/shadow-mcp");
    expect(shadowAI?.route.href()).not.toBe(routes.shadowAI.href());
    const action = routeToNavAction(
      shadowAI!.route,
      "Project",
      "nav-shadowMCP",
    );
    expect(action.label).toBe("Shadow AI");
    expect(action.keywords).toContain("shadow mcp");
  });

  it.each([
    ["AI Detections", "scan results", "ai"],
    ["Scan Targets", "scan targets", "targets"],
  ])(
    "registers %s as a separate org-admin tab action",
    (title, keyword, tab) => {
      const { result } = renderHook(
        () => ({ routes: useProjectNavRoutes(), location: useLocation() }),
        { wrapper: MemoryRouter },
      );
      const entry = result.current.routes.find(
        (item) => item.route.title === title,
      )!;
      expect(entry.scope).toEqual(["org:admin"]);
      expect(entry.resourceId).toBe("organization_a");
      expect(entry.route.href()).toBe(
        `/org/projects/project/shadow-mcp?tab=${tab}`,
      );
      expect(entry.route.url).toBe(`shadow-mcp?tab=${tab}`);
      const action = routeToNavAction(entry.route, "Project", title);
      expect(action.keywords).toContain(keyword);
      act(() => action.onSelect());
      expect(
        result.current.location.pathname + result.current.location.search,
      ).toBe(`/org/projects/project/shadow-mcp?tab=${tab}`);
    },
  );

  it("lists Intent-based policies only when the org rollout flag is on", () => {
    expect(
      renderNav().result.current.map((entry) => entry.route.title),
    ).not.toContain("Intent-based policies");

    testState.featureFlags[FEATURE_FLAGS.intentPolicies] = {
      status: "enabled",
    };
    const entry = renderNav().result.current.find(
      (e) => e.route.title === "Intent-based policies",
    );
    expect(entry?.scope).toEqual(["chat:read"]);
  });

  it("leaves Approval Requests out of nav", () => {
    const { result } = renderNav();

    const navTitles = result.current.map((entry) => entry.route.title);

    expect(navTitles).not.toContain("Approval Requests");
  });

  it("uses project-scoped skill read for Skills", () => {
    const { result } = renderNav();
    const skills = result.current.find(
      (entry) => entry.route.href() === routes.skills.href(),
    );

    expect(skills?.scope).toEqual(["skill:read"]);
    expect(skills?.resourceId).toBe("project_a");
  });

  it("only includes Org Memory when its flag is enabled", () => {
    const { result, rerender } = renderNav();

    expect(
      result.current.some(
        (entry) => entry.route.href() === routes.orgMemory.href(),
      ),
    ).toBe(false);

    testState.featureFlags[FEATURE_FLAGS.orgMemory] = { status: "enabled" };
    rerender();

    expect(
      result.current.some(
        (entry) => entry.route.href() === routes.orgMemory.href(),
      ),
    ).toBe(true);
  });

  it("lists Context routes after Observability and before Settings", () => {
    testState.featureFlags[FEATURE_FLAGS.channels] = { status: "enabled" };
    testState.featureFlags[FEATURE_FLAGS.orgMemory] = { status: "enabled" };
    testState.productFeatures.data.signalsIntelligenceEnabled = true;

    const { result } = renderNav();
    const navRoutes = result.current.map((entry) => entry.route.href());
    const logsIdx = navRoutes.indexOf(routes.logs.href());
    const channelsIdx = navRoutes.indexOf(routes.channels.href());
    const sigIntIdx = navRoutes.indexOf(routes.signalsIntelligence.href());
    const orgMemoryIdx = navRoutes.indexOf(routes.orgMemory.href());
    const settingsIdx = navRoutes.indexOf(routes.settings.href());

    expect(logsIdx).toBeLessThan(channelsIdx);
    expect(channelsIdx).toBeLessThan(sigIntIdx);
    expect(sigIntIdx).toBeLessThan(orgMemoryIdx);
    expect(orgMemoryIdx).toBeLessThan(settingsIdx);
  });

  it.each(["loading", "missing", "error"] as const)(
    "keeps standard navigation while rollout flags are %s",
    (status) => {
      testState.featureFlags = {
        [FEATURE_FLAGS.channels]: unavailableFeatureFlag(status),
        [FEATURE_FLAGS.explore]: unavailableFeatureFlag(status),
        [FEATURE_FLAGS.orgMemory]: unavailableFeatureFlag(status),
        [FEATURE_FLAGS.intentPolicies]: unavailableFeatureFlag(status),
      };

      const { result } = renderNav();
      const navRoutes = result.current.map((entry) => entry.route.href());

      expect(navRoutes).toContain(routes.assistants.href());
      expect(navRoutes).toContain(routes.watchdog.href());
      expect(navRoutes).not.toContain(routes.channels.href());
      expect(navRoutes).not.toContain(routes.explore.href());
      expect(navRoutes).not.toContain(routes.intentPolicies.href());
      expect(navRoutes).toContain(routes.deployments.href());
      expect(navRoutes).toContain(routes.riskEvents.href());
    },
  );

  it("keeps Explore and Dashboards out of the nav until their flag is released to the organization", () => {
    const { result: hidden } = renderNav();
    const hiddenRoutes = hidden.current.map((entry) => entry.route.href());
    expect(hiddenRoutes).not.toContain(routes.explore.href());
    expect(hiddenRoutes).not.toContain(routes.dashboards.href());

    testState.featureFlags = {
      ...testState.featureFlags,
      [FEATURE_FLAGS.explore]: { status: "enabled" },
    };
    const { result: shown } = renderNav();
    const shownRoutes = shown.current.map((entry) => entry.route.href());
    expect(shownRoutes).toContain(routes.explore.href());
    expect(shownRoutes).toContain(routes.dashboards.href());
  });

  it("requires organization admin for Watchdog navigation, matching its page", () => {
    const { result } = renderNav();
    const watchdog = result.current.find(
      (entry) => entry.route.href() === routes.watchdog.href(),
    );

    expect(watchdog?.scope).toEqual(["org:admin"]);
  });

  it("uses resolved values for feature-gated navigation", () => {
    testState.featureFlags = {
      [FEATURE_FLAGS.channels]: { status: "enabled" },
      [FEATURE_FLAGS.explore]: { status: "enabled" },
      [FEATURE_FLAGS.orgMemory]: { status: "enabled" },
      [FEATURE_FLAGS.intentPolicies]: { status: "enabled" },
    };

    const { result } = renderNav();
    const navRoutes = result.current.map((entry) => entry.route.href());

    expect(navRoutes).toContain(routes.assistants.href());
    expect(navRoutes).toContain(routes.watchdog.href());
    expect(navRoutes).toContain(routes.channels.href());
    expect(navRoutes).toContain(routes.explore.href());
    expect(navRoutes).toContain(routes.deployments.href());
    expect(navRoutes).toContain(routes.riskEvents.href());
    expect(navRoutes).toContain(routes.intentPolicies.href());
  });

  it("uses assistant read on the active project for assistant surfaces", () => {
    const { result } = renderNav();
    const assistantRoutes = result.current.filter(
      (entry) =>
        entry.route.href() === routes.chat.href() ||
        entry.route.href() === routes.assistants.href(),
    );

    expect(assistantRoutes).toHaveLength(2);
    expect(assistantRoutes).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          route: expect.objectContaining({ title: routes.chat.title }),
          scope: ["assistant:read"],
          projectId: "project_a",
        }),
        expect.objectContaining({
          route: expect.objectContaining({ title: routes.assistants.title }),
          scope: ["assistant:read"],
          projectId: "project_a",
        }),
      ]),
    );
  });
  it("hides the Project Assistant and Assistants on a deployment without assistants", () => {
    testState.assistantsAvailable = false;
    const { result } = renderNav();
    const navRoutes = result.current.map((entry) => entry.route.href());

    expect(navRoutes).not.toContain(routes.chat.href());
    expect(navRoutes).not.toContain(routes.assistants.href());
    expect(navRoutes).toContain(routes.home.href());
  });
});
