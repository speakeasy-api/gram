import { renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Check } from "@/lib/authz.gen";

const granted = vi.hoisted(() => ({ scopes: new Set<string>() }));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org_1" }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    can: (check: Check) =>
      granted.scopes.has(`${check.scope}@${check.resourceId}`),
    isLoading: false,
  }),
}));

import { useSessionLengthAccess } from "./useSessionLengthAccess";

afterEach(() => {
  granted.scopes.clear();
});

describe("useSessionLengthAccess", () => {
  it("needs org admin for an organization-owned MCP sign-in", () => {
    granted.scopes.add("org:admin@org_1");
    expect(
      renderHook(() => useSessionLengthAccess()).result.current.canChange,
    ).toBe(true);
  });

  it("refuses without org admin", () => {
    granted.scopes.add("project:write@p_1");
    expect(
      renderHook(() => useSessionLengthAccess("p_1")).result.current.canChange,
    ).toBe(false);
  });

  it("also needs write access to the project that owns the MCP sign-in", () => {
    granted.scopes.add("org:admin@org_1");
    expect(
      renderHook(() => useSessionLengthAccess("p_1")).result.current.canChange,
    ).toBe(false);

    granted.scopes.add("project:write@p_1");
    expect(
      renderHook(() => useSessionLengthAccess("p_1")).result.current.canChange,
    ).toBe(true);
  });
});
