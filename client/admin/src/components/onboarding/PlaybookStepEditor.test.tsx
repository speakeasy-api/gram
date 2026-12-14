import type { AdminOnboardingStep } from "@gram/admin-client/models/components/adminonboardingstep";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { PlaybookStepEditor } from "./PlaybookStepEditor";

const step = (
  slug: string,
  title: string,
  parentSlug?: string,
): AdminOnboardingStep => ({
  slug,
  title,
  parentSlug,
  completion: "manual",
  description: "",
  hiddenByDefault: false,
  methodSlugs: [],
  requires: [],
});
const steps = [
  step("claude-plugin-registration", "Distribute MCP servers"),
  step("claude-desktop", "Claude Desktop capture"),
  step(
    "claude-org-instructions",
    "Verify conversation capture",
    "claude-desktop",
  ),
];
afterEach(cleanup);

it("previews implicit distribution for a legacy Desktop group", () => {
  render(
    <PlaybookStepEditor
      steps={steps}
      value={["claude-desktop"]}
      onChange={vi.fn<() => void>()}
    />,
  );
  expect(
    screen.getByText("Distribute MCP servers · Verify conversation capture"),
  ).toBeTruthy();
});

it("does not duplicate explicitly selected distribution", () => {
  render(
    <PlaybookStepEditor
      steps={steps}
      value={["claude-plugin-registration", "claude-desktop"]}
      onChange={vi.fn<() => void>()}
    />,
  );
  expect(screen.getAllByText("Distribute MCP servers")).toHaveLength(1);
  expect(screen.getByText("Verify conversation capture")).toBeTruthy();
});

it("keeps normalized capture-only selections independent of distribution", () => {
  render(
    <PlaybookStepEditor
      steps={steps}
      value={["claude-org-instructions"]}
      onChange={vi.fn<() => void>()}
    />,
  );
  expect(screen.queryByText("Distribute MCP servers")).toBeNull();
  expect(screen.getByText("Verify conversation capture")).toBeTruthy();
});

it("adds a new Desktop selection as capture-only, matching backend normalization", () => {
  const onChange = vi.fn<(value: string[]) => void>();
  render(<PlaybookStepEditor steps={steps} value={[]} onChange={onChange} />);
  fireEvent.click(screen.getByRole("combobox", { name: "Add a step" }));
  fireEvent.click(
    screen.getByRole("option", { name: "Claude Desktop capture" }),
  );
  expect(onChange).toHaveBeenCalledWith(["claude-org-instructions"]);
});

it("normalizes the remaining group after removing explicit distribution", () => {
  const onChange = vi.fn<(value: string[]) => void>();
  render(
    <PlaybookStepEditor
      steps={steps}
      value={["claude-plugin-registration", "claude-desktop"]}
      onChange={onChange}
    />,
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Remove Distribute MCP servers" }),
  );
  expect(onChange).toHaveBeenCalledWith(["claude-org-instructions"]);
});

it("preserves implicit distribution when removing another step", () => {
  const onChange = vi.fn<(value: string[]) => void>();
  render(
    <PlaybookStepEditor
      steps={[...steps, step("other", "Other")]}
      value={["other", "claude-desktop"]}
      onChange={onChange}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Remove Other" }));
  expect(onChange).toHaveBeenCalledWith(["claude-desktop"]);
});
