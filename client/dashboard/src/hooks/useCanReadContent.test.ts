import { renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  session: {} as {
    contentReadable?: boolean;
    organizationOverride?: boolean;
    impersonatorEmail?: string;
    organization?: { slug: string };
  },
}));

vi.mock("@/contexts/Auth", () => ({ useSession: () => state.session }));

import { DEMO_ORG_SLUG } from "@/lib/demo";
import { useCanReadContent } from "./useCanReadContent";

beforeEach(() => {
  state.session = {};
});

describe("useCanReadContent", () => {
  it.each([
    [{ contentReadable: true, organizationOverride: true }, true],
    [{ contentReadable: false }, false],
    [{ organizationOverride: true }, false],
    [{ impersonatorEmail: "operator@example.test" }, false],
    [{ organizationOverride: false }, true],
    [
      { organizationOverride: true, organization: { slug: DEMO_ORG_SLUG } },
      true,
    ],
    [
      {
        contentReadable: false,
        organizationOverride: true,
        organization: { slug: DEMO_ORG_SLUG },
      },
      false,
    ],
  ])("reads %o as %s", (session, expected) => {
    state.session = session;
    const { result } = renderHook(() => useCanReadContent());
    expect(result.current).toBe(expected);
  });
});
