import { cleanup, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useConnectionHealthAccess } from "./access";
import { useConnectionHealthVisible } from "./visible";

const state = vi.hoisted(() => ({
  flag: "on" as "pending" | "on" | "off",
  scopes: ["project:read"] as string[],
  loading: false,
  restricted: false,
  projectId: "project-1",
}));

vi.mock("./flag", () => ({ useConnectionHealthFlag: () => state.flag }));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: state.projectId }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    isLoading: state.loading,
    hasScope: (scope: string, resourceId?: string) =>
      !state.loading &&
      state.scopes.includes(scope) &&
      resourceId === state.projectId,
  }),
}));
vi.mock("@/pages/security/use-risk-content-restricted", () => ({
  useRiskContentRestricted: () => state.restricted,
}));

afterEach(() => {
  cleanup();
  state.flag = "on";
  state.scopes = ["project:read"];
  state.loading = false;
  state.restricted = false;
  state.projectId = "project-1";
});

const access = () =>
  renderHook(() => useConnectionHealthAccess()).result.current;
const visible = () =>
  renderHook(() => useConnectionHealthVisible()).result.current;

describe("useConnectionHealthAccess", () => {
  it("reads everyone's with View tool logs", () => {
    state.scopes = ["project:read", "log:read"];
    expect(access()).toBe("all");
  });

  it("reads everyone's with Manage MCP servers on the project", () => {
    state.scopes = ["project:read", "mcp:write"];
    expect(access()).toBe("all");
  });

  it("reads only their own for any member who can view the project", () => {
    expect(access()).toBe("own");
  });

  it("reads none without the project", () => {
    state.scopes = ["log:read"];
    expect(access()).toBe("none");
  });

  it("reads none outside a project", () => {
    state.projectId = "";
    expect(access()).toBe("none");
  });

  it("reads by its grants in a support or impersonated session", () => {
    state.restricted = true;
    state.scopes = ["project:read", "log:read"];
    expect(access()).toBe("all");
    state.scopes = ["project:read"];
    expect(access()).toBe("own");
    state.scopes = [];
    expect(access()).toBe("none");
    state.loading = true;
    expect(access()).toBe("pending");
  });

  it("waits while permissions load", () => {
    state.loading = true;
    expect(access()).toBe("pending");
  });
});

describe("useConnectionHealthVisible", () => {
  it("shows health to a support or impersonated session", () => {
    state.restricted = true;
    state.scopes = ["project:read", "log:read"];
    expect(visible()).toBe("on");
  });

  it.each([
    ["on", "own", "on"],
    ["on", "all", "on"],
    ["on", "none", "off"],
    ["on", "pending", "pending"],
    ["off", "pending", "off"],
    ["pending", "none", "off"],
    ["pending", "own", "pending"],
  ] as const)("flag %s with access %s is %s", (flag, reads, expected) => {
    state.flag = flag;
    state.loading = reads === "pending";
    state.scopes =
      reads === "none"
        ? []
        : reads === "all"
          ? ["project:read", "log:read"]
          : ["project:read"];
    expect(visible()).toBe(expected);
  });
});
