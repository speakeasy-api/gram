import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AI_INTEGRATION_PROVIDERS } from "./ai-integration-providers";
import { AIIntegrationConnectionRow } from "./ai-integration-connection-row";

const state = vi.hoisted(() => ({
  isConfigured: true,
  remove: vi.fn(),
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}));

vi.mock("./ai-integration-configure-sheet", () => ({
  ConfigureSheet: () => null,
  ConnectionStatusBadge: () => null,
}));

vi.mock("./use-ai-integration-config-form", () => ({
  useAIIntegrationConfigForm: () => ({
    isConfigured: state.isConfigured,
    enabled: true,
    isLoading: false,
    isMutating: false,
    remove: state.remove,
    saveEnabled: vi.fn(),
  }),
}));

vi.mock("./use-ai-integration-schedules", () => ({
  useScheduleRuntimes: () => ({
    runtimes: {},
    toggle: vi.fn(),
    retry: vi.fn(),
  }),
  runtimeOrDefault: () => ({ enabled: true }),
}));

const gemini = AI_INTEGRATION_PROVIDERS.find(
  (provider) => provider.provider === "gemini_compliance",
)!;

beforeEach(() => {
  state.isConfigured = true;
  state.remove.mockReset();
  vi.stubGlobal(
    "confirm",
    vi.fn(() => true),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("AIIntegrationConnectionRow deleteOnly", () => {
  it("offers only Delete for a saved connection", () => {
    render(<AIIntegrationConnectionRow provider={gemini} deleteOnly />);

    expect(screen.queryByText("Configure")).toBeNull();
    expect(screen.queryByText("Connect")).toBeNull();
    expect(screen.queryByRole("switch")).toBeNull();
    fireEvent.click(screen.getByText("Delete connection"));
    expect(state.remove).toHaveBeenCalledOnce();
  });

  it("renders nothing without a saved connection", () => {
    state.isConfigured = false;
    const { container } = render(
      <AIIntegrationConnectionRow provider={gemini} deleteOnly />,
    );
    expect(container.innerHTML).toBe("");
  });
});
