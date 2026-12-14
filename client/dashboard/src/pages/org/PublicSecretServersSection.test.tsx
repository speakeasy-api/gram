import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// A time after any check the component starts, and one before.
const FRESH = Number.MAX_SAFE_INTEGER;
const STALE = 1;

const testState = vi.hoisted(() => ({
  blocked: false as boolean | undefined,
  isAdmin: true,
  servers: [] as Array<{
    id: string;
    name: string;
    slug?: string;
    projectId: string;
    projectSlug: string;
    projectName: string;
  }>,
  // The impact check's state as the component last saw it.
  check: {
    isFetching: false,
    isSuccess: true,
    isError: false,
    dataUpdatedAt: 0,
    errorUpdatedAt: 0,
  },
  mutate: vi.fn(),
  mutationOptions: undefined as
    | undefined
    | { onSuccess: (data: unknown, variables: unknown) => Promise<void> },
  serversQuery: vi.fn(),
  refetch: vi.fn(),
  setQueryData: vi.fn(),
}));

vi.mock("@/components/page-templates", async () => {
  const actual = await vi.importActual<
    typeof import("@/components/detail/settings-section")
  >("@/components/detail/settings-section");
  return { SettingsSection: actual.SettingsSection };
});

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) => scope !== "org:admin" || testState.isAdmin,
  }),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-active" }),
}));

vi.mock("@/hooks/useIsCurrentOrganization", () => ({
  useIsCurrentOrganization: () => () => true,
}));

vi.mock("@/lib/errors", () => ({ handleAPIError: vi.fn() }));

vi.mock("@gram/client/react-query/featuresSet.js", () => ({
  useFeaturesSetMutation: (options: typeof testState.mutationOptions) => {
    testState.mutationOptions = options;
    return { isPending: false, mutate: testState.mutate };
  },
}));

vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  invalidateAllProductFeatures: vi.fn(),
  queryKeyProductFeatures: (parameters: { organizationId: string }) => [
    "@gram/client",
    "features",
    "get",
    parameters,
  ],
  useProductFeatures: () => ({
    isPending: false,
    data:
      testState.blocked === undefined
        ? undefined
        : { publicSecretServersBlocked: testState.blocked },
  }),
}));

vi.mock("@gram/client/react-query/publicSecretServers.js", () => ({
  usePublicSecretServers: (...args: unknown[]) => {
    testState.serversQuery(...args);
    return {
      ...testState.check,
      data: testState.check.isSuccess
        ? { servers: testState.servers }
        : undefined,
      refetch: testState.refetch,
    };
  },
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({ setQueryData: testState.setQueryData }),
}));

import { PublicSecretServersSection } from "./PublicSecretServersSection";

const SERVER = {
  id: "00000000-0000-0000-0000-000000000001",
  name: "Weather",
  slug: "weather",
  projectId: "00000000-0000-0000-0000-000000000002",
  projectSlug: "default",
  projectName: "Default",
};

const SWITCH_NAME = "Block public MCP servers that use stored secrets";

function openTurnOn() {
  fireEvent.click(screen.getByRole("switch", { name: SWITCH_NAME }));
  return screen.getByRole("dialog");
}

function renderSection() {
  return render(<PublicSecretServersSection />);
}

beforeEach(() => {
  testState.blocked = false;
  testState.isAdmin = true;
  testState.servers = [SERVER];
  testState.check = {
    isFetching: false,
    isSuccess: true,
    isError: false,
    dataUpdatedAt: FRESH,
    errorUpdatedAt: 0,
  };
  testState.mutate.mockReset();
  testState.mutationOptions = undefined;
  testState.serversQuery.mockReset();
  testState.refetch.mockReset();
  testState.setQueryData.mockReset();
});

afterEach(cleanup);

describe("PublicSecretServersSection", () => {
  it("shows the setting without checking servers on page load", () => {
    renderSection();

    expect(
      screen.getByRole("heading", { name: "Public MCP servers" }),
    ).toBeTruthy();
    expect(screen.queryByText("Weather")).toBeNull();
    expect(testState.serversQuery).toHaveBeenCalledWith(
      { organizationId: "org-active" },
      undefined,
      { enabled: false, throwOnError: false },
    );
    expect(testState.refetch).not.toHaveBeenCalled();
  });

  it("checks afresh and names the affected servers before turning the block on", () => {
    renderSection();

    const dialog = openTurnOn();
    expect(testState.refetch).toHaveBeenCalledTimes(1);
    expect(
      within(dialog).getByText(
        "1 public server uses stored secrets. People outside your organization can no longer use the tools that need them.",
      ),
    ).toBeTruthy();
    expect(within(dialog).getByText("Weather (Default)")).toBeTruthy();
    expect(testState.mutate).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on" }));
    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        setProductFeatureRequestBody: {
          organizationId: "org-active",
          featureName: "public_secret_servers_blocked",
          enabled: true,
        },
      },
    });
  });

  it("does not trust a list loaded before the dialog opened", () => {
    testState.check = { ...testState.check, dataUpdatedAt: STALE };
    renderSection();

    const dialog = openTurnOn();
    expect(
      within(dialog).getByRole("status", { name: "Checking impact" }),
    ).toBeTruthy();
    expect(within(dialog).queryByText("Weather (Default)")).toBeNull();
    expect(
      within(dialog)
        .getByRole("button", { name: "Turn on" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("keeps the block off when the check fails, and lets the admin retry", () => {
    testState.check = {
      isFetching: false,
      isSuccess: false,
      isError: true,
      dataUpdatedAt: 0,
      errorUpdatedAt: FRESH,
    };
    renderSection();

    const dialog = openTurnOn();
    expect(
      within(dialog).getByText(
        /Couldn.t check which public servers use stored secrets\./,
      ),
    ).toBeTruthy();
    const turnOn = within(dialog).getByRole("button", { name: "Turn on" });
    expect(turnOn.hasAttribute("disabled")).toBe(true);
    fireEvent.click(turnOn);
    expect(testState.mutate).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Try again" }));
    expect(testState.refetch).toHaveBeenCalledTimes(2);
  });

  it("warns before turning the block off, without checking servers", () => {
    testState.blocked = true;
    renderSection();

    fireEvent.click(screen.getByRole("switch", { name: SWITCH_NAME }));
    const dialog = screen.getByRole("dialog");
    expect(
      within(dialog).getByText("Let public servers use stored secrets?"),
    ).toBeTruthy();
    expect(testState.refetch).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(testState.mutate).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("switch", { name: SWITCH_NAME }));
    fireEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Turn off",
      }),
    );
    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        setProductFeatureRequestBody: {
          organizationId: "org-active",
          featureName: "public_secret_servers_blocked",
          enabled: false,
        },
      },
    });
  });

  it("shows a saved change even if the refresh after it fails", async () => {
    testState.blocked = true;
    renderSection();

    await testState.mutationOptions?.onSuccess(undefined, {
      request: {
        setProductFeatureRequestBody: {
          organizationId: "org-active",
          featureName: "public_secret_servers_blocked",
          enabled: false,
        },
      },
    });
    expect(testState.setQueryData).toHaveBeenCalledTimes(1);
    const [key, update] = testState.setQueryData.mock.calls[0] as [
      unknown,
      (current: unknown) => unknown,
    ];
    expect(key).toEqual([
      "@gram/client",
      "features",
      "get",
      { organizationId: "org-active" },
    ]);
    expect(
      update({ publicSecretServersBlocked: true, logsEnabled: true }),
    ).toEqual({ publicSecretServersBlocked: false, logsEnabled: true });
  });

  it("shows readers the setting without checking servers", () => {
    testState.isAdmin = false;
    renderSection();

    expect(testState.serversQuery).not.toHaveBeenCalled();
    expect(
      screen
        .getByRole("switch", { name: SWITCH_NAME })
        .hasAttribute("disabled"),
    ).toBe(true);
  });
});
