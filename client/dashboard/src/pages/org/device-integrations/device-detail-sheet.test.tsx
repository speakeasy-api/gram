import { TooltipProvider } from "@/components/ui/Tooltip";
import type { FleetDevice } from "@gram/client/models/components/fleetdevice.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  orgAdmin: true,
  error: null as unknown,
  options: undefined as
    | { onSuccess?: () => Promise<void>; onError?: (error: unknown) => void }
    | undefined,
  mutate: vi.fn(),
}));
const toastSuccess = vi.hoisted(() => vi.fn());

// Mirrors RequireScope's levels: only "section" hides denied children; the
// "component" level still renders them, disabled.
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
    level,
  }: {
    children: React.ReactNode;
    level: "page" | "section" | "component";
  }) => (state.orgAdmin || level === "component" ? children : null),
}));
vi.mock("sonner", () => ({
  toast: Object.assign(vi.fn(), { success: toastSuccess, error: vi.fn() }),
}));
vi.mock("@gram/client/react-query/removeFleetDevice.js", () => ({
  useRemoveFleetDeviceMutation: (options: typeof state.options) => {
    state.options = options;
    return {
      mutate: state.mutate,
      reset: vi.fn(),
      isPending: false,
      error: state.error,
    };
  },
}));
vi.mock("@gram/client/react-query/fleetDevices.js", () => ({
  invalidateAllFleetDevices: vi.fn(),
}));
vi.mock("@gram/client/react-query/fleetCoverage.js", () => ({
  invalidateAllFleetCoverage: vi.fn(),
}));
vi.mock("@gram/client/react-query/managedDevices.js", () => ({
  invalidateAllManagedDevices: vi.fn(),
}));
vi.mock("@gram/client/react-query/deviceIntegrationCoverage.js", () => ({
  invalidateAllDeviceIntegrationCoverage: vi.fn(),
}));

import { DeviceDetailSheet } from "./device-detail-sheet";

function device(overrides: Partial<FleetDevice> = {}): FleetDevice {
  return {
    id: "mdm:0193a1b2-0000-7000-8000-000000000001",
    inInventory: true,
    provider: "jamf",
    hostname: "old-laptop",
    coverageBucket: "missing",
    missingSince: new Date("2026-11-01T00:00:00Z"),
    removable: true,
    firstSeenAt: new Date("2026-10-01T00:00:00Z"),
    lastSeenAt: new Date("2026-10-29T00:00:00Z"),
    ...overrides,
  } as FleetDevice;
}

function renderSheet(
  d: FleetDevice,
  onOpenChange = vi.fn<(open: boolean) => void>(),
) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <TooltipProvider>
          <DeviceDetailSheet device={d} open onOpenChange={onOpenChange} />
        </TooltipProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return onOpenChange;
}

afterEach(() => {
  cleanup();
  state.orgAdmin = true;
  state.error = null;
  state.mutate.mockReset();
  toastSuccess.mockReset();
});

describe("removing a device from its panel", () => {
  it("removes a device that stopped reporting after confirmation, then closes the panel", async () => {
    const onOpenChange = renderSheet(device());

    fireEvent.click(screen.getByRole("button", { name: "Remove device" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Remove old-laptop?",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Remove device" }),
    );
    expect(state.mutate).toHaveBeenCalledWith({
      request: {
        removeFleetDeviceRequestBody: {
          id: "mdm:0193a1b2-0000-7000-8000-000000000001",
        },
      },
    });

    await act(async () => {
      await state.options?.onSuccess?.();
    });
    expect(toastSuccess).toHaveBeenCalledWith("Removed old-laptop");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("offers nothing for a device that still reports", () => {
    renderSheet(
      device({
        coverageBucket: "agent_active",
        missingSince: undefined,
        removable: false,
      }),
    );
    expect(screen.queryByRole("button", { name: "Remove device" })).toBeNull();
  });

  it("offers nothing to someone who is not an org admin", () => {
    state.orgAdmin = false;
    renderSheet(device());
    expect(screen.queryByRole("button", { name: "Remove device" })).toBeNull();
  });

  it("explains a refusal when the device is still reporting", async () => {
    state.error = new GramError("conflict", {
      response: new Response(null, { status: 409 }),
      request: new Request("https://example.test"),
      body: "",
    });
    renderSheet(device({ inInventory: false, coverageBucket: "agent_stale" }));

    fireEvent.click(screen.getByRole("button", { name: "Remove device" }));
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(
        "This device is still reporting, so it can't be removed.",
      ),
    ).toBeTruthy();
  });

  it("closes the panel when someone else removed the device first", async () => {
    const onOpenChange = renderSheet(device());
    fireEvent.click(screen.getByRole("button", { name: "Remove device" }));
    await screen.findByRole("dialog");

    await act(async () => {
      state.options?.onError?.(
        new GramError("not found", {
          response: new Response(null, { status: 404 }),
          request: new Request("https://example.test"),
          body: "",
        }),
      );
      await Promise.resolve();
    });
    expect(toastSuccess).toHaveBeenCalledWith("old-laptop was already removed");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });
});
