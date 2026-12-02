import { MessageContent } from "@/elements/components/MessageContent";
import { MAX_GRID_COLUMNS, MAX_TREE_DEPTH } from "@/elements/lib/generative-ui";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";

afterEach(cleanup);

// Render through MessageContent, the path a stored chat log takes: assistant
// text with a fenced `ui` block.
function renderFence(lang: "ui" | "chart", json: string): HTMLElement {
  const fence = "```";
  const { container } = render(
    <MessageContent content={`${fence}${lang}\n${json}\n${fence}`} />,
  );
  return container;
}

function renderUi(tree: unknown): HTMLElement {
  return renderFence("ui", JSON.stringify(tree));
}

const HOSTILE_PROPS = {
  dangerouslySetInnerHTML: { __html: '<img src="x" onerror="alert(1)">' },
  onClick: "alert(1)",
  onError: "alert(1)",
  style: { position: "fixed", backgroundImage: "url(javascript:alert(1))" },
  className: "fixed inset-0",
  id: "pwned",
  href: "javascript:alert(1)",
  src: "javascript:alert(1)",
  formAction: "javascript:alert(1)",
};

function expectNoHostileMarkup(container: HTMLElement): void {
  expect(container.querySelector("img")).toBeNull();
  expect(container.querySelector("#pwned")).toBeNull();
  expect(container.querySelector(".inset-0")).toBeNull();

  for (const element of container.querySelectorAll("*")) {
    for (const attribute of element.attributes) {
      expect(attribute.name.startsWith("on"), attribute.name).toBe(false);
      expect(attribute.value).not.toContain("javascript:");
      expect(attribute.value).not.toContain("alert(1)");
    }
    if (element instanceof HTMLElement) {
      expect(element.style.position).toBe("");
      expect(element.style.backgroundImage).toBe("");
    }
  }
}

function nestedStacks(depth: number): unknown {
  let node: unknown = { type: "Text", props: { content: "deep leaf" } };
  for (let i = 1; i < depth; i++) {
    node = { type: "Stack", children: [node] };
  }
  return node;
}

describe("generative UI rendering of untrusted props", () => {
  it("keeps hostile props off a Grid", () => {
    const container = renderUi({
      type: "Grid",
      props: { columns: 3, ...HOSTILE_PROPS },
    });

    const grid = container.querySelector<HTMLElement>('[data-slot="grid"]');
    expect(grid).not.toBeNull();
    expect(grid?.style.gridTemplateColumns).toBe("repeat(3, minmax(0, 1fr))");
    expect(grid?.childElementCount).toBe(0);
    expectNoHostileMarkup(container);
  });

  it("keeps hostile props off a Text", () => {
    const container = renderUi({
      type: "Text",
      props: { content: "plain words", ...HOSTILE_PROPS },
    });

    expect(screen.getByText("plain words").tagName).toBe("SPAN");
    expectNoHostileMarkup(container);
  });

  it("keeps hostile props off an ActionButton", () => {
    const container = renderUi({
      type: "ActionButton",
      props: { label: "Run", action: "some_tool", ...HOSTILE_PROPS },
    });

    const button = screen.getByRole("button", { name: "Run" });
    expect(button.hasAttribute("formaction")).toBe(false);
    expectNoHostileMarkup(container);
  });

  it("keeps a javascript: URL off an Avatar", () => {
    const container = renderUi({
      type: "Avatar",
      props: { fallback: "AB", ...HOSTILE_PROPS },
    });

    expect(screen.getByText("AB")).toBeTruthy();
    expectNoHostileMarkup(container);
  });

  it("renders a documented tree", () => {
    const container = renderUi({
      type: "Card",
      props: { title: "Stats" },
      children: [
        {
          type: "Grid",
          props: { columns: 2 },
          children: [
            {
              type: "Metric",
              props: { label: "Revenue", value: 50000, format: "currency" },
            },
            { type: "Text", props: { content: "Up this week" } },
          ],
        },
      ],
    });

    expect(screen.getByText("Stats")).toBeTruthy();
    expect(screen.getByText("Revenue")).toBeTruthy();
    expect(screen.getByText("$50,000.00")).toBeTruthy();
    expect(screen.getByText("Up this week")).toBeTruthy();

    const grid = container.querySelector<HTMLElement>('[data-slot="grid"]');
    expect(grid?.style.gridTemplateColumns).toBe("repeat(2, minmax(0, 1fr))");
    expect(grid?.childElementCount).toBe(2);
  });
});

describe("generative UI rendering of imperfect props", () => {
  it("keeps valid tabs when one tab entry is malformed", () => {
    renderUi({
      type: "Tabs",
      props: {
        tabs: [{ value: "overview", label: "Overview" }, { value: "details" }],
      },
      children: [
        {
          type: "TabContent",
          props: { value: "overview" },
          children: [{ type: "Text", props: { content: "Overview panel" } }],
        },
      ],
    });

    expect(screen.getByRole("tab", { name: "Overview" })).toBeTruthy();
    expect(screen.getAllByRole("tab")).toHaveLength(1);
    expect(screen.getByText("Overview panel")).toBeTruthy();
  });

  it("renders a Grid wider than the cap at the cap", () => {
    const container = renderUi({
      type: "Grid",
      props: { columns: MAX_GRID_COLUMNS + 1 },
    });

    const grid = container.querySelector<HTMLElement>('[data-slot="grid"]');
    expect(grid?.style.gridTemplateColumns).toBe(
      `repeat(${MAX_GRID_COLUMNS}, minmax(0, 1fr))`,
    );
  });
});

describe("generative UI rendering of untrusted structure", () => {
  it("does not resolve __proto__ or constructor as a ui component", () => {
    renderFence("ui", '{"type":"__proto__","props":{"content":"x"}}');
    expect(screen.getByText("Unknown component: __proto__")).toBeTruthy();
    cleanup();

    renderFence("ui", '{"type":"constructor"}');
    expect(screen.getByText("Unknown component: constructor")).toBeTruthy();
  });

  it("does not resolve __proto__ or constructor as a chart", () => {
    renderFence("chart", '{"type":"__proto__"}');
    expect(screen.getByText("Unknown chart type: __proto__")).toBeTruthy();
    cleanup();

    renderFence("chart", '{"type":"constructor","props":{"data":[]}}');
    expect(screen.getByText("Unknown chart type: constructor")).toBeTruthy();
  });

  it("renders a tree at the depth limit and rejects one beyond it", () => {
    renderUi(nestedStacks(MAX_TREE_DEPTH));
    expect(screen.getByText("deep leaf")).toBeTruthy();
    cleanup();

    renderUi(nestedStacks(MAX_TREE_DEPTH + 1));
    expect(screen.queryByText("deep leaf")).toBeNull();
    expect(screen.getByText("Invalid generative UI structure")).toBeTruthy();
  });
});
