import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { ShadowMCPPolicySummary } from "./ShadowMCPPolicySummary";

const mocks = vi.hoisted(() => ({ support: false }));
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({
    impersonatorEmail: mocks.support ? "staff@example.com" : undefined,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => children,
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({}),
}));
vi.mock("@gram/client/react-query/roles.js", () => ({ useRoles: () => ({}) }));
vi.mock("@gram/client/react-query/riskListPolicies.js", () => ({
  useRiskListPolicies: () => ({ data: { policies: [] } }),
}));
vi.mock("./EditShadowMCPPolicyDialog", () => ({
  EditShadowMCPPolicyDialog: () => null,
}));

afterEach(cleanup);

it.each([false, true])(
  "shows the policy summary with support mode %s",
  (support) => {
    mocks.support = support;
    render(<ShadowMCPPolicySummary />);

    expect(
      screen.getByText("All Shadow MCPs are allowed by default."),
    ).toBeTruthy();
    expect(Boolean(screen.queryByRole("button", { name: "Edit policy" }))).toBe(
      !support,
    );
  },
);
