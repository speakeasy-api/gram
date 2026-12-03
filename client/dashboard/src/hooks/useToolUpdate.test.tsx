import type { Tool } from "@/lib/toolTypes";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useToolUpdate } from "./useToolUpdate";

const mocks = vi.hoisted(() => ({
  updateTemplate: vi.fn(),
  upsertGlobal: vi.fn(),
  capture: vi.fn(),
  invalidateTemplate: vi.fn(),
}));

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    templates: { update: mocks.updateTemplate },
    variations: { upsertGlobal: mocks.upsertGlobal },
  }),
}));

vi.mock("@/contexts/Telemetry", () => ({
  useTelemetry: () => ({ capture: mocks.capture }),
}));

vi.mock("@gram/client/react-query/template.js", () => ({
  invalidateTemplate: mocks.invalidateTemplate,
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

const aliasedPromptTool: Tool = {
  type: "prompt",
  id: "tpl-1",
  projectId: "proj-1",
  historyId: "hist-1",
  toolUrn: "tools:prompt:prompt:canonical_prompt",
  canonicalName: "canonical_prompt",
  name: "aliased_prompt",
  description: "Original description",
  prompt: "Hello {{name}}",
  schema: JSON.stringify({
    type: "object",
    properties: { name: { type: "string" } },
    required: ["name"],
  }),
  engine: "mustache",
  kind: "prompt",
  toolsHint: ["tool_a"],
  toolUrnsHint: ["tools:http:src:tool_a"],
  createdAt: new Date("2026-01-01T00:00:00Z"),
  updatedAt: new Date("2026-01-01T00:00:00Z"),
};

function wrapper({ children }: { children: ReactNode }): JSX.Element {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  });
  return (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  );
}

describe("useToolUpdate", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.updateTemplate.mockResolvedValue({});
    mocks.upsertGlobal.mockResolvedValue({});
  });

  it("omits name on description-only prompt edits so existing aliases are not resubmitted", async () => {
    const { result } = renderHook(
      () => useToolUpdate({ telemetryEvent: "toolset_event" }),
      { wrapper },
    );

    await act(async () => {
      await result.current.updateTool(aliasedPromptTool, {
        description: "Updated description",
      });
    });

    expect(mocks.updateTemplate).toHaveBeenCalledTimes(1);
    const payload = mocks.updateTemplate.mock.calls[0]?.[0]
      .updatePromptTemplateForm as Record<string, unknown>;
    expect(payload.id).toBe("tpl-1");
    expect(payload.description).toBe("Updated description");
    expect(payload.prompt).toBe("Hello {{name}}");
    expect(payload.arguments).toBe(aliasedPromptTool.schema);
    expect(payload.toolsHint).toEqual(["tool_a"]);
    expect(payload.toolUrnsHint).toEqual(["tools:http:src:tool_a"]);
    expect("name" in payload).toBe(false);
  });

  it("includes name when explicitly renaming a prompt tool", async () => {
    const { result } = renderHook(
      () => useToolUpdate({ telemetryEvent: "toolset_event" }),
      { wrapper },
    );

    await act(async () => {
      await result.current.updateTool(aliasedPromptTool, {
        name: "renamed_prompt",
      });
    });

    expect(mocks.updateTemplate).toHaveBeenCalledTimes(1);
    const payload = mocks.updateTemplate.mock.calls[0]?.[0]
      .updatePromptTemplateForm as Record<string, unknown>;
    expect(payload.id).toBe("tpl-1");
    expect(payload.name).toBe("renamed_prompt");
    expect(payload.description).toBe("Original description");
  });
});
