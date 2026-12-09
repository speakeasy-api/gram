import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it, vi } from "vitest";

const dock = vi.hoisted(() => ({
  prompts: [] as unknown[][],
  expanded: [] as boolean[],
}));

vi.mock("@/components/insights-context", () => ({
  useInsightsState: () => ({
    available: true,
    assistantNeedsAdmin: false,
    assistantError: null,
    canUseProjectAssistant: true,
    setIsExpanded: (open: boolean) => dock.expanded.push(open),
    sendPrompt: (...args: unknown[]) => dock.prompts.push(args),
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1", slug: "project" }),
  useOrganization: () => ({ id: "org-1" }),
  useSession: () => ({
    impersonatorEmail: undefined,
    organizationOverride: false,
  }),
}));
vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useProjectAssistantAvailable: () => true,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope: () => true, grantsCurrent: true }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

import { AskAiButton } from "./AskAiButton";
import { AskAiTargetContext } from "./askTarget";

afterEach(() => {
  cleanup();
  dock.prompts = [];
  dock.expanded = [];
});

const investigation = {
  question: "Why are they failing?",
  context: "People: <b>Ann</b>",
};
const ESCAPED =
  "<dashboard_context>\nPeople: &lt;b&gt;Ann&lt;/b&gt;\n</dashboard_context>\n\nWhy are they failing?";

it("asks the dock where the page sets no target", () => {
  const launched = vi.fn<() => void>();
  render(
    <MemoryRouter>
      <AskAiButton investigation={investigation} onLaunched={launched} />
    </MemoryRouter>,
  );
  fireEvent.click(screen.getByRole("button", { name: /Ask AI/ }));
  expect(launched).toHaveBeenCalledOnce();
  expect(dock.expanded).toEqual([true]);
  expect(dock.prompts).toEqual([[ESCAPED]]);
});

it("sends the same escaped prompt to the page's target and leaves the dock shut", () => {
  const target = vi.fn<(prompt: string) => void>();
  const launched = vi.fn<() => void>();
  render(
    <MemoryRouter>
      <AskAiTargetContext.Provider value={target}>
        <AskAiButton investigation={investigation} onLaunched={launched} />
      </AskAiTargetContext.Provider>
    </MemoryRouter>,
  );
  fireEvent.click(screen.getByRole("button", { name: /Ask AI/ }));
  expect(launched).toHaveBeenCalledOnce();
  expect(target).toHaveBeenCalledWith(ESCAPED);
  expect(dock.expanded).toEqual([]);
  expect(dock.prompts).toEqual([]);
});
