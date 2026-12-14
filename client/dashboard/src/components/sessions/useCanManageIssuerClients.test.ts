import { renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  useCanManageIssuerClients,
  useIssuerClientManagement,
} from "./useCanManageIssuerClients";

const state = vi.hoisted(() => ({
  issuer: undefined as { projectId?: string } | undefined,
  issuerError: false,
  scopes: [] as string[],
  supportSession: {} as {
    organizationOverride?: boolean;
    impersonatorEmail?: string;
  },
  grantsLoading: false,
}));

vi.mock("@gram/client/react-query/userSessionIssuer.js", () => ({
  useUserSessionIssuer: () => ({
    data: state.issuer,
    isError: state.issuerError,
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org_1" }),
  useSession: () => state.supportSession,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string, resource: string) =>
      state.scopes.includes(`${scope}@${resource}`),
    isLoading: state.grantsLoading,
  }),
}));

describe("useCanManageIssuerClients", () => {
  afterEach(() => {
    state.issuer = undefined;
    state.issuerError = false;
    state.scopes = [];
    state.supportSession = {};
    state.grantsLoading = false;
  });

  it.each([
    { organizationOverride: true },
    { impersonatorEmail: "support@example.test" },
  ])(
    "disallows managing sign-in clients in a support session (%j)",
    (session) => {
      state.supportSession = session;
      state.issuer = { projectId: "project_1" };
      state.scopes = ["project:write@project_1", "org:admin@org_1"];
      expect(
        renderHook(() => useCanManageIssuerClients("issuer_1")).result.current,
      ).toBe(false);
    },
  );

  it("reads false until the issuer has loaded", () => {
    state.scopes = ["project:write@project_1", "org:admin@org_1"];
    const { result } = renderHook(() => useCanManageIssuerClients("issuer_1"));
    expect(result.current).toBe(false);
  });

  it("needs project:write on the project that owns the issuer", () => {
    state.issuer = { projectId: "project_1" };
    state.scopes = ["org:admin@org_1"];
    expect(
      renderHook(() => useCanManageIssuerClients("issuer_1")).result.current,
    ).toBe(false);

    state.scopes = ["project:write@project_1"];
    expect(
      renderHook(() => useCanManageIssuerClients("issuer_1")).result.current,
    ).toBe(true);
  });

  it("needs org:admin for an organization-owned issuer", () => {
    state.issuer = { projectId: "" };
    state.scopes = ["project:write@project_1"];
    expect(
      renderHook(() => useCanManageIssuerClients("issuer_1")).result.current,
    ).toBe(false);

    state.scopes = ["org:admin@org_1"];
    expect(
      renderHook(() => useCanManageIssuerClients("issuer_1")).result.current,
    ).toBe(true);
  });
});

describe("useIssuerClientManagement", () => {
  afterEach(() => {
    state.issuer = undefined;
    state.issuerError = false;
    state.scopes = [];
    state.grantsLoading = false;
  });

  it("is unresolved while the issuer loads", () => {
    expect(
      renderHook(() => useIssuerClientManagement("issuer_1")).result.current,
    ).toEqual({ canManage: false, resolved: false });
  });

  it("is unresolved while the viewer's grants load", () => {
    state.issuer = { projectId: "project_1" };
    state.scopes = ["project:write@project_1"];
    state.grantsLoading = true;
    expect(
      renderHook(() => useIssuerClientManagement("issuer_1")).result.current,
    ).toEqual({ canManage: false, resolved: false });
  });

  it("resolves to the answer once both have loaded", () => {
    state.issuer = { projectId: "project_1" };
    state.scopes = ["project:write@project_1"];
    expect(
      renderHook(() => useIssuerClientManagement("issuer_1")).result.current,
    ).toEqual({ canManage: true, resolved: true });
  });

  it("resolves to no when the issuer cannot be read", () => {
    state.issuerError = true;
    expect(
      renderHook(() => useIssuerClientManagement("issuer_1")).result.current,
    ).toEqual({ canManage: false, resolved: true });
  });
});
