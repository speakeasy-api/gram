// @vitest-environment node
import { afterEach, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  result: {} as {
    data?: { customerManagedEncryptionKeysEnabled?: boolean };
    isError: boolean;
  },
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-one" }),
}));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: () => state.result,
}));

import {
  useCustomerManagedKeysRequestsAllowed,
  useCustomerManagedKeysStatus,
} from "./useCustomerManagedKeysStatus";

afterEach(() => {
  state.result = { isError: false };
});

it.each([
  [
    { data: { customerManagedEncryptionKeysEnabled: true }, isError: false },
    "enabled",
    true,
  ],
  [
    { data: { customerManagedEncryptionKeysEnabled: false }, isError: false },
    "disabled",
    false,
  ],
  [{ data: undefined, isError: false }, "loading", false],
  [{ data: undefined, isError: true }, "unknown", true],
] as const)("reports %o as %s", (result, status, allowed) => {
  state.result = result;
  expect(useCustomerManagedKeysStatus()).toBe(status);
  expect(useCustomerManagedKeysRequestsAllowed()).toBe(allowed);
});
