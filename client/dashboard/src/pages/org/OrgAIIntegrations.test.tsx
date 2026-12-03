import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { OrgAIIntegrationsInner } from "./OrgAIIntegrations";

const state = vi.hoisted(() => ({
  isAdmin: false,
  geminiEnabled: false,
}));

vi.mock("@/components/page-layout", () => {
  const Section = ({ children }: { children: React.ReactNode }) => (
    <section>{children}</section>
  );
  Section.Title = ({ children }: { children: React.ReactNode }) => (
    <h1>{children}</h1>
  );
  Section.Description = ({ children }: { children: React.ReactNode }) => (
    <p>{children}</p>
  );
  Section.Body = ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  );
  return { Page: { Section } };
});

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) => scope === "org:admin" && state.isAdmin,
  }),
}));

vi.mock("@/pages/org/ai-integration-connection-row", () => ({
  AIIntegrationConnectionRow: ({
    provider,
    deleteOnly,
  }: {
    provider: { name: string };
    deleteOnly?: boolean;
  }) => (
    <div>{deleteOnly ? `${provider.name} (delete only)` : provider.name}</div>
  ),
}));

vi.mock(
  "@/pages/org/use-visible-ai-integration-providers",
  async (importOriginal) => {
    const actual =
      await importOriginal<
        typeof import("@/pages/org/use-visible-ai-integration-providers")
      >();
    const { AI_INTEGRATION_PROVIDERS } =
      await import("@/pages/org/ai-integration-providers");
    return {
      ...actual,
      useAIIntegrationProviderRows: () =>
        actual.aiIntegrationProviderRows(
          AI_INTEGRATION_PROVIDERS,
          state.geminiEnabled,
        ),
    };
  },
);

vi.mock("@/pages/org/litellm-integration-row", () => ({
  LiteLLMIntegrationRow: () => <div>LiteLLM push integration</div>,
}));

vi.mock("./anthropic-inference-integration-row", () => ({
  AnthropicInferenceIntegrationRow: () => <div>Anthropic inference hooks</div>,
}));

beforeEach(() => {
  state.isAdmin = false;
  state.geminiEnabled = false;
});

afterEach(cleanup);

describe("OrgAIIntegrationsInner", () => {
  it("hides LiteLLM from non-admins without mounting its query surface", () => {
    render(<OrgAIIntegrationsInner />);

    expect(screen.queryByText("LiteLLM push integration")).toBeNull();
    expect(screen.queryByText("Anthropic inference hooks")).toBeNull();
  });

  it("keeps Gemini as a delete-only row while its import flag is off", () => {
    render(<OrgAIIntegrationsInner />);
    expect(
      screen.getByText("Gemini Conversations (delete only)"),
    ).toBeDefined();

    cleanup();
    state.geminiEnabled = true;
    render(<OrgAIIntegrationsInner />);
    expect(screen.getByText("Gemini Conversations")).toBeDefined();
  });

  it("shows LiteLLM to admins", () => {
    state.isAdmin = true;

    render(<OrgAIIntegrationsInner />);

    expect(screen.getByText("LiteLLM push integration")).toBeDefined();
    expect(screen.getByText("Anthropic inference hooks")).toBeDefined();
  });
});
