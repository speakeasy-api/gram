import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

// Registering a palette entry must not fetch billing state. The page owns that.
vi.mock("@/components/billing/use-billing-state", () => ({
  useBillingState: () => {
    throw new Error("palette registration fetched billing state");
  },
}));

import { withOrgPages } from "@/route-pages";
import { useOrgRoutes } from "@/routes";
import { orgRoutesToNavActions } from "./navigation-actions";

const grant =
  (granted: string[]) =>
  (scopes: string[]): boolean =>
    scopes.some((scope) => granted.includes(scope));

function wrapper({ children }: { children: ReactNode }) {
  return <MemoryRouter initialEntries={["/org"]}>{children}</MemoryRouter>;
}

describe("organization navigation registration", () => {
  it("registers both billing destinations without navigating until selected", () => {
    const { result } = renderHook(
      () => {
        const routes = withOrgPages(useOrgRoutes());
        const location = useLocation();
        return {
          actions: orgRoutesToNavActions(routes, false, grant(["org:read"])),
          pathname: location.pathname,
        };
      },
      { wrapper },
    );

    expect(result.current.pathname).toBe("/org");
    const billing = result.current.actions.filter((action) =>
      action.id.startsWith("nav-org-billing"),
    );
    expect(
      billing.map(({ id, label, group }) => ({ id, label, group })),
    ).toEqual([
      { id: "nav-org-billing", label: "Billing", group: "Organization" },
      {
        id: "nav-org-billing-setup",
        label: "Billing setup",
        group: "Organization",
      },
      {
        id: "nav-org-billing-payment-method",
        label: "Payment method",
        group: "Organization",
      },
    ]);
    act(() => {
      billing[1]!.onSelect();
    });
    expect(result.current.pathname).toBe("/org/billing/setup");
    act(() => {
      billing[2]!.onSelect();
    });
    expect(result.current.pathname).toBe("/org/billing/payment-method");
  });

  it("finds the page holding the public MCP servers setting by the words admins search for", () => {
    const { result } = renderHook(
      () => {
        const routes = withOrgPages(useOrgRoutes());
        const location = useLocation();
        return {
          actions: orgRoutesToNavActions(routes, false, grant(["org:read"])),
          pathname: location.pathname,
        };
      },
      { wrapper },
    );

    const action = result.current.actions.find(
      ({ id }) => id === "nav-org-domains",
    );
    expect(action?.keywords).toEqual(
      expect.arrayContaining(["public mcp servers", "stored secrets"]),
    );
    act(() => {
      action!.onSelect();
    });
    expect(result.current.pathname).toBe("/org/domains");
  });

  it("requires ordinary billing route access and does not expand unrelated nested routes", () => {
    const { result } = renderHook(() => withOrgPages(useOrgRoutes()), {
      wrapper,
    });
    const denied = orgRoutesToNavActions(
      result.current,
      false,
      grant(["project:read"]),
    );
    const allowed = orgRoutesToNavActions(
      result.current,
      false,
      grant(["org:admin"]),
    );
    expect(denied.some(({ id }) => id === "nav-org-billing-setup")).toBe(false);
    expect(
      denied.some(({ id }) => id === "nav-org-billing-payment-method"),
    ).toBe(false);
    expect(
      allowed
        .filter(({ id }) => !denied.some((action) => action.id === id))
        .map(({ id }) => id),
    ).toEqual(["nav-org-billing-setup", "nav-org-billing-payment-method"]);
    // Full-screen onboarding and per-card redirects are not launcher resources.
    for (const id of ["nav-org-setup", "nav-org-setupTask"]) {
      expect(allowed.some((action) => action.id === id)).toBe(false);
    }
    // Tabs of a parent page stay out unless the route opts in.
    for (const id of [
      "nav-org-access-members",
      "nav-org-access-roles",
      "nav-org-access-challenges",
      "nav-org-access-requests",
      "nav-org-access-assignments",
      "nav-org-deviceAgent-configuration",
      "nav-org-deviceAgent-mdm-integrations",
      "nav-org-deviceAgent-scan-targets",
    ]) {
      expect(allowed.some((action) => action.id === id)).toBe(false);
    }
  });
});
