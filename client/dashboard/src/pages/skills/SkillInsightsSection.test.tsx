import { cleanup, render } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { GetSkillResult } from "@gram/client/models/components/getskillresult.js";
const state = vi.hoisted(() => ({
  grants: [] as Array<{
    scope: string;
    selectors?: Array<Record<string, string>>;
  }>,
  query: vi.fn((): Record<string, unknown> => ({ isPending: true })),
  canReadContent: true,
}));
vi.mock("@/hooks/useCanReadContent", () => ({
  useCanReadContent: () => state.canReadContent,
}));
vi.mock("@/contexts/Auth", () => ({ useProject: () => ({ id: "project-a" }) }));
vi.mock("@/hooks/useRBAC", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/hooks/useRBAC")>();
  return {
    ...actual,
    useRBAC: () => ({
      isLoading: false,
      grants: state.grants,
      hasScope: (scope: Parameters<typeof actual.hasScopeInGrants>[1]) =>
        actual.hasScopeInGrants(
          state.grants as Parameters<typeof actual.hasScopeInGrants>[0],
          scope,
        ),
    }),
  };
});
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@gram/client/react-query/skillEfficacyInsights.js", () => ({
  useSkillEfficacyInsights: state.query,
}));
import { ScoredSessions, SkillInsightsSection } from "./SkillInsightsSection";
afterEach(cleanup);
beforeEach(() => {
  state.query.mockReset();
  state.query.mockImplementation(() => ({ isPending: true }));
  state.canReadContent = true;
  state.grants = [
    {
      scope: "skill:read",
      selectors: [{ resourceKind: "skill", resourceId: "skill-a" }],
    },
  ];
});
describe("skill insight collection permissions", () => {
  it("does not request project analytics with only a concrete skill grant", () => {
    const { container } = render(
      <SkillInsightsSection
        data={{ skill: { id: "skill-a" } } as GetSkillResult}
        versionLabels={new Map()}
        versionsLoading={false}
        versionsError={null}
      />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenCalledWith(
      { skillIds: ["skill-a"], includeVersions: true },
      undefined,
      { throwOnError: false, enabled: false },
    );
    expect(container.textContent).toBe("");
  });
  it("suppresses analytics for unrestricted skill readers without project read", () => {
    state.grants = [{ scope: "skill:read" }, { scope: "skill:write" }];
    render(
      <SkillInsightsSection
        data={{ skill: { id: "skill-a" } } as GetSkillResult}
        versionLabels={new Map()}
        versionsLoading={false}
        versionsError={null}
      />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      { throwOnError: false, enabled: false },
    );
  });
  it("preserves analytics for administrators with both required reads", () => {
    state.grants = [{ scope: "project:read" }, { scope: "skill:read" }];
    render(
      <SkillInsightsSection
        data={{ skill: { id: "skill-a" } } as GetSkillResult}
        versionLabels={new Map()}
        versionsLoading={false}
        versionsError={null}
      />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      { throwOnError: false, enabled: true },
    );
  });
  it("does not borrow project read from another project", () => {
    state.grants = [
      { scope: "skill:read" },
      { scope: "project:read", selectors: [{ projectId: "project-b" }] },
    ];
    render(
      <SkillInsightsSection
        data={{ skill: { id: "skill-a" } } as GetSkillResult}
        versionLabels={new Map()}
        versionsLoading={false}
        versionsError={null}
      />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      { throwOnError: false, enabled: false },
    );
  });
});

describe("scored sessions", () => {
  const failed = () => ({
    isPending: false,
    isFetching: false,
    error: new Error("forbidden"),
    refetch: vi.fn(),
  });

  it("offers Retry when a readable request fails", () => {
    state.grants = [{ scope: "chat:read" }];
    state.query.mockImplementation(failed);
    const { getByRole } = render(
      <ScoredSessions skillId="skill-a" versionLabels={new Map()} />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      { throwOnError: false, enabled: true },
    );
    expect(getByRole("button", { name: "Retry" })).toBeTruthy();
  });

  it("does not request or offer Retry when the session cannot read content", () => {
    state.grants = [{ scope: "chat:read" }];
    state.canReadContent = false;
    state.query.mockImplementation(failed);
    const { container, queryByRole } = render(
      <ScoredSessions skillId="skill-a" versionLabels={new Map()} />,
      { wrapper: MemoryRouter },
    );
    expect(state.query).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      { throwOnError: false, enabled: false },
    );
    expect(queryByRole("button", { name: "Retry" })).toBeNull();
    expect(container.textContent).toContain(
      "Session rationale isn't available in a support session.",
    );
  });
});
