import { cleanup, renderHook } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import {
  useAssistantsAvailability,
  useAssistantsAvailable,
  useProjectAssistantAvailable,
} from "./useAssistantsAvailability";

const mocks = vi.hoisted(() => ({
  features: vi.fn(),
  orgSlug: "org-one",
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-one", slug: mocks.orgSlug }),
}));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: mocks.features,
}));
afterEach(cleanup);

it.each([
  [{ data: { assistantsAvailable: true } }, "available", true],
  [{ data: { assistantsAvailable: false } }, "unavailable", false],
  // A server that predates the setting always runs assistants.
  [{ data: {} }, "available", true],
  [{ data: undefined, isPending: true }, "loading", false],
  // Refused the organization's features: nothing is known about the
  // deployment, so assistants keep their usual gating.
  [{ isError: true, error: { statusCode: 403 } }, "available", true],
  [{ isError: true, error: { statusCode: 500 } }, "unavailable", false],
] as const)(
  "reads the deployment's assistant availability %j",
  (query, availability, available) => {
    mocks.features.mockReturnValue(query);
    expect(renderHook(() => useAssistantsAvailability()).result.current).toBe(
      availability,
    );
    expect(renderHook(() => useAssistantsAvailable()).result.current).toBe(
      available,
    );
  },
);

// The read-only demo cannot run a Project Assistant, so its entry points are
// hidden there even though the deployment runs assistants.
it.each([
  ["org-one", true],
  ["acme-demo", false],
])("offers the Project Assistant in %s: %s", (slug, available) => {
  mocks.orgSlug = slug;
  mocks.features.mockReturnValue({ data: { assistantsAvailable: true } });
  expect(renderHook(() => useProjectAssistantAvailable()).result.current).toBe(
    available,
  );
  expect(renderHook(() => useAssistantsAvailable()).result.current).toBe(true);
  mocks.orgSlug = "org-one";
});
