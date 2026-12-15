import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AIDetection } from "@gram/client/models/components/aidetection.js";
import { AIDetectionsTab } from "./AIDetectionsTab";

const mocks = vi.hoisted(() => ({
  useAiDetections: vi.fn(),
  refetch: vi.fn(),
}));
vi.mock("@gram/client/react-query/aiDetections.js", () => ({
  useAiDetections: mocks.useAiDetections,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
  useProjectSlugForRequests: () => "project",
}));

function detection(overrides: Partial<AIDetection> = {}): AIDetection {
  return {
    targetId: "cursor",
    displayName: "Cursor",
    category: "harness",
    userCount: 2,
    deviceCount: 3,
    signals: ["installed", "running"],
    versions: ["1.7.49", "1.7.52"],
    firstSeen: new Date("2026-08-01T10:00:00Z"),
    lastSeen: new Date("2026-08-31T10:00:00Z"),
    access: { state: "unreviewed", decision: "unreviewed", enforceable: true },
    ...overrides,
  };
}
function LocationPath() {
  return <output data-testid="location">{useLocation().pathname}</output>;
}

function renderTab() {
  return render(
    <MemoryRouter>
      <AIDetectionsTab />
      <LocationPath />
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.useAiDetections.mockReturnValue({
    data: {
      detections: [
        detection(),
        detection({
          targetId: "hermes",
          displayName: "Hermes",
          category: "assistant",
        }),
        detection({
          targetId: "ollama",
          displayName: "Ollama",
          category: "local_model",
        }),
      ],
    },
    isPending: false,
    isError: false,
    error: null,
    refetch: mocks.refetch,
  });
});
afterEach(cleanup);

function sortingFixture() {
  const detections = [
    detection({
      userCount: 1,
      deviceCount: 100,
      lastSeen: new Date("2026-08-30T10:00:00Z"),
    }),
    detection({
      targetId: "hermes",
      displayName: "Hermes",
      category: "assistant",
      userCount: 12,
      deviceCount: 2,
      lastSeen: new Date("2026-08-01T10:00:00Z"),
    }),
    detection({
      targetId: "ollama",
      displayName: "Ollama",
      category: "local_model",
      userCount: 3,
      deviceCount: 4,
      lastSeen: new Date("2026-08-20T10:00:00Z"),
    }),
  ];
  mocks.useAiDetections.mockReturnValue({
    data: { detections },
    isPending: false,
    isError: false,
  });
  return detections;
}
function toolOrder() {
  return screen
    .getAllByRole("row")
    .slice(1)
    .map((row) => within(row).getByRole("link").textContent);
}

describe("AIDetectionsTab", () => {
  it("defaults to most users, comparing counts numerically without mutating query data", () => {
    const source = sortingFixture();
    renderTab();
    expect(toolOrder()).toEqual(["Hermes", "Ollama", "Cursor"]);
    expect(source.map((row) => row.displayName)).toEqual([
      "Cursor",
      "Hermes",
      "Ollama",
    ]);
    expect(
      screen.getAllByRole("columnheader")[1]!.getAttribute("aria-sort"),
    ).toBe("descending");
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by Users ascending" }),
    );
    expect(toolOrder()).toEqual(["Cursor", "Ollama", "Hermes"]);
  });

  it("sorts by most recent sightings and tool name through the headers", () => {
    sortingFixture();
    renderTab();
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by Last seen ascending" }),
    );
    expect(toolOrder()).toEqual(["Hermes", "Ollama", "Cursor"]);
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by Last seen descending" }),
    );
    expect(toolOrder()).toEqual(["Cursor", "Ollama", "Hermes"]);
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by Tool ascending" }),
    );
    expect(toolOrder()).toEqual(["Cursor", "Hermes", "Ollama"]);
  });

  it("sorts by devices independently of the combined users/devices column", () => {
    sortingFixture();
    renderTab();
    fireEvent.keyDown(screen.getByRole("combobox", { name: "Sort by" }), {
      key: "ArrowDown",
    });
    fireEvent.click(screen.getByRole("option", { name: "Devices" }));
    expect(toolOrder()).toEqual(["Cursor", "Ollama", "Hermes"]);
    fireEvent.click(
      screen.getByRole("button", { name: "Toggle sort direction" }),
    );
    expect(toolOrder()).toEqual(["Hermes", "Ollama", "Cursor"]);
  });

  it("sorts by category even though it is displayed as a badge", () => {
    sortingFixture();
    renderTab();
    fireEvent.keyDown(screen.getByRole("combobox", { name: "Sort by" }), {
      key: "ArrowDown",
    });
    fireEvent.click(screen.getByRole("option", { name: "Category" }));
    expect(toolOrder()).toEqual(["Hermes", "Cursor", "Ollama"]);
  });

  it("sorts first-seen timestamps and normalized signals", () => {
    mocks.useAiDetections.mockReturnValue({
      isPending: false,
      isError: false,
      data: {
        detections: [
          detection({
            firstSeen: new Date("2026-08-03T10:00:00Z"),
            signals: ["running"],
          }),
          detection({
            targetId: "hermes",
            displayName: "Hermes",
            firstSeen: new Date("2026-08-02T10:00:00Z"),
            signals: ["installed", "running"],
          }),
          detection({
            targetId: "ollama",
            displayName: "Ollama",
            firstSeen: new Date("2026-08-01T10:00:00Z"),
            signals: ["installed"],
          }),
        ],
      },
    });
    renderTab();
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by First seen ascending" }),
    );
    expect(toolOrder()).toEqual(["Ollama", "Hermes", "Cursor"]);
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by First seen descending" }),
    );
    expect(toolOrder()).toEqual(["Cursor", "Hermes", "Ollama"]);
    fireEvent.click(
      screen.getByRole("button", { name: "Sort by Signals ascending" }),
    );
    expect(toolOrder()).toEqual(["Ollama", "Hermes", "Cursor"]);
  });

  it.each([
    ["Cursor", "harnesses/cursor"],
    ["Hermes", "assistants/hermes"],
    ["Ollama", "models/ollama"],
  ])("opens %s evidence when clicking a non-link cell", (name, path) => {
    renderTab();
    const row = screen.getByRole("link", { name }).closest("tr")!;
    expect(row.getAttribute("tabindex")).toBe("0");
    fireEvent.click(row.querySelectorAll("td")[2]!);
    expect(screen.getByTestId("location").textContent).toBe(
      `/org/projects/project/shadow-ai/${path}`,
    );
  });

  it.each(["Enter", " "])("opens evidence with keyboard %s", (key) => {
    renderTab();
    const row = screen.getByRole("link", { name: "Cursor" }).closest("tr")!;
    fireEvent.keyDown(row, { key });
    expect(screen.getByTestId("location").textContent).toBe(
      "/org/projects/project/shadow-ai/harnesses/cursor",
    );
  });

  it("shows compact rows and links every category to its detail page", () => {
    renderTab();
    expect(mocks.useAiDetections).toHaveBeenCalledWith(undefined, undefined, {
      throwOnError: false,
    });
    for (const [name, path] of [
      ["Cursor", "harnesses/cursor"],
      ["Hermes", "assistants/hermes"],
      ["Ollama", "models/ollama"],
    ]) {
      expect(screen.getByRole("link", { name }).getAttribute("href")).toBe(
        `/org/projects/project/shadow-ai/${path}`,
      );
    }
    expect(
      screen.getAllByRole("columnheader").map((cell) => cell.textContent),
    ).toEqual([
      "Tool",
      "Users & devices",
      "Signals",
      "First seen",
      "Last seen",
    ]);
    expect(screen.queryByText("cursor")).toBeNull();
    expect(screen.queryByText("Versions")).toBeNull();
    for (const label of ["Harness", "Assistant", "Open model"])
      expect(screen.getByText(label)).toBeTruthy();
    expect(screen.getAllByText("2 users")).toHaveLength(3);
    expect(screen.getAllByText("3 devices")).toHaveLength(3);
    expect(screen.queryByText("1.7.49 · 1.7.52")).toBeNull();
    const cursorRow = screen
      .getByRole("link", { name: "Cursor" })
      .closest("tr")!;
    expect(within(cursorRow).getByText("Harness").closest("td")).toBe(
      within(cursorRow).getByRole("link", { name: "Cursor" }).closest("td"),
    );
    expect(within(cursorRow).getByText("2 users").closest("td")).toBe(
      within(cursorRow).getByText("3 devices").closest("td"),
    );
  });

  it("searches names, target ids and categories without changing the API scope", () => {
    renderTab();
    const input = screen.getByRole("textbox", { name: "Search AI detections" });
    fireEvent.change(input, { target: { value: " ASSISTANT " } });
    expect(screen.getByRole("link", { name: "Hermes" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Cursor" })).toBeNull();
    fireEvent.change(input, { target: { value: "missing" } });
    expect(screen.getByText("No matching AI tools")).toBeTruthy();
    expect(screen.queryByText("No detected AI tools")).toBeNull();
    fireEvent.change(input, { target: { value: "" } });
    expect(
      screen.getAllByRole("link", { name: /^(Cursor|Hermes|Ollama)$/ }),
    ).toHaveLength(3);
  });

  it("shows a loading skeleton rather than an empty inventory", () => {
    mocks.useAiDetections.mockReturnValue({ isPending: true, isError: false });
    const { container } = renderTab();
    expect(container.querySelector(".skeleton")).toBeTruthy();
    expect(screen.queryByText("No detected AI tools")).toBeNull();
  });

  it("distinguishes failed reads and retries them", () => {
    mocks.useAiDetections.mockReturnValue({
      isPending: false,
      isError: true,
      error: new Error("boom"),
      refetch: mocks.refetch,
    });
    renderTab();
    expect(screen.getByText("Unable to load AI detections")).toBeTruthy();
    expect(screen.queryByText("No detected AI tools")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(mocks.refetch).toHaveBeenCalledOnce();
  });

  it("shows an empty inventory only after a successful read", () => {
    mocks.useAiDetections.mockReturnValue({
      isPending: false,
      isError: false,
      data: { detections: [] },
    });
    renderTab();
    expect(screen.getByText("No detected AI tools")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });
});
