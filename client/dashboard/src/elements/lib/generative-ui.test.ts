// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  GENERATIVE_UI_PROP_SCHEMAS,
  MAX_GRID_COLUMNS,
  MAX_TREE_DEPTH,
  MAX_TREE_NODES,
  isForbiddenPropName,
  isHttpUrl,
  sanitizeJsonRenderTree,
} from "./generative-ui";

function nestedStacks(depth: number): unknown {
  let node: unknown = { type: "Text", props: { content: "leaf" } };
  for (let i = 1; i < depth; i++) {
    node = { type: "Stack", children: [node] };
  }
  return node;
}

describe("sanitizeJsonRenderTree props", () => {
  it("keeps the declared props of a documented tree", () => {
    const tree = sanitizeJsonRenderTree({
      type: "Card",
      props: { title: "Stats" },
      children: [
        {
          type: "Metric",
          props: { label: "Revenue", value: 50000, format: "currency" },
        },
        { type: "Table", props: { headers: ["A"], rows: [["x", 1, null]] } },
        {
          type: "ActionButton",
          props: { label: "Go", action: "run", args: {} },
        },
      ],
    });

    expect(tree).toEqual({
      kind: "component",
      type: "Card",
      props: { title: "Stats" },
      children: [
        {
          kind: "component",
          type: "Metric",
          props: { label: "Revenue", value: 50000, format: "currency" },
        },
        {
          kind: "component",
          type: "Table",
          props: { headers: ["A"], rows: [["x", 1, null]] },
        },
        {
          kind: "component",
          type: "ActionButton",
          props: { label: "Go", action: "run", args: {} },
        },
      ],
    });
  });

  it("drops every prop that is not declared for the component", () => {
    const tree = sanitizeJsonRenderTree({
      type: "Grid",
      props: {
        columns: 3,
        dangerouslySetInnerHTML: { __html: "<img src=x onerror=alert(1)>" },
        onClick: "alert(1)",
        onError: "alert(1)",
        style: { position: "fixed" },
        className: "fixed inset-0",
        id: "pwned",
        ref: "x",
        key: "x",
        children: "x",
        href: "javascript:alert(1)",
        title: "not a Grid prop",
      },
    });

    expect(tree).toEqual({
      kind: "component",
      type: "Grid",
      props: { columns: 3 },
    });
  });

  it("drops a declared prop that fails its type check", () => {
    const tree = sanitizeJsonRenderTree({
      type: "Grid",
      props: { columns: "2, 1fr); background: red", gap: "huge" },
    });

    expect(tree).toMatchObject({ props: {} });
  });

  it("does not copy a __proto__ key from JSON props", () => {
    const tree = sanitizeJsonRenderTree(
      JSON.parse(
        '{"type":"Text","props":{"content":"hi","__proto__":{"polluted":true}}}',
      ),
    );

    expect(tree).toMatchObject({ props: { content: "hi" } });
    expect(Object.hasOwn({}, "polluted")).toBe(false);
    expect(Reflect.get({}, "polluted")).toBeUndefined();
  });

  it("treats props that are not a plain object as empty", () => {
    expect(sanitizeJsonRenderTree({ type: "Text", props: ["x"] })).toEqual({
      kind: "component",
      type: "Text",
      props: {},
    });
    expect(sanitizeJsonRenderTree({ type: "Text", props: "x" })).toEqual({
      kind: "component",
      type: "Text",
      props: {},
    });
  });

  it("gives array props an empty default when missing or invalid", () => {
    expect(sanitizeJsonRenderTree({ type: "Table" })).toMatchObject({
      props: { rows: [] },
    });
    expect(
      sanitizeJsonRenderTree({ type: "List", props: { items: "x" } }),
    ).toMatchObject({ props: { items: [] } });
    expect(
      sanitizeJsonRenderTree({
        type: "Select",
        props: { options: [{ value: "", label: "empty value" }] },
      }),
    ).toMatchObject({ props: { options: [] } });
  });

  it("keeps the valid entries of an array prop and drops the rest", () => {
    expect(
      sanitizeJsonRenderTree({
        type: "Tabs",
        props: {
          tabs: [
            { value: "overview", label: "Overview" },
            { value: "details" },
            "not a tab",
          ],
        },
      }),
    ).toMatchObject({
      props: { tabs: [{ value: "overview", label: "Overview" }] },
    });
    expect(
      sanitizeJsonRenderTree({
        type: "Table",
        props: { headers: ["A"], rows: [["x"], [{ html: "<b>" }], [1]] },
      }),
    ).toMatchObject({ props: { rows: [["x"], [1]] } });
    expect(
      sanitizeJsonRenderTree({
        type: "List",
        props: { items: ["a", { b: 1 }, 2] },
      }),
    ).toMatchObject({ props: { items: ["a", 2] } });
  });

  it("caps Grid columns instead of dropping a larger count", () => {
    const columnsOf = (columns: unknown) => {
      const tree = sanitizeJsonRenderTree({ type: "Grid", props: { columns } });
      if (tree?.kind !== "component") return undefined;
      return tree.props["columns"];
    };

    expect(columnsOf(3)).toBe(3);
    expect(columnsOf(MAX_GRID_COLUMNS)).toBe(MAX_GRID_COLUMNS);
    expect(columnsOf(MAX_GRID_COLUMNS + 1)).toBe(MAX_GRID_COLUMNS);
    expect(columnsOf(Number.MAX_SAFE_INTEGER)).toBe(MAX_GRID_COLUMNS);
    expect(columnsOf(0)).toBeUndefined();
    expect(columnsOf(1.5)).toBeUndefined();
  });

  it("accepts only absolute http and https URLs for an Avatar src", () => {
    const srcOf = (src: string) => {
      const tree = sanitizeJsonRenderTree({ type: "Avatar", props: { src } });
      if (tree?.kind !== "component") return undefined;
      return tree.props["src"];
    };

    expect(srcOf("https://example.com/a.png")).toBe(
      "https://example.com/a.png",
    );
    expect(srcOf("http://example.com/a.png")).toBe("http://example.com/a.png");
    expect(srcOf("javascript:alert(1)")).toBeUndefined();
    expect(srcOf(" javascript:alert(1)")).toBeUndefined();
    expect(srcOf("JaVaScRiPt:alert(1)")).toBeUndefined();
    expect(srcOf("data:image/svg+xml,<svg onload=alert(1)>")).toBeUndefined();
    expect(srcOf("//example.com/a.png")).toBeUndefined();
    expect(srcOf("/relative/a.png")).toBeUndefined();
  });
});

describe("sanitizeJsonRenderTree structure", () => {
  it("rejects a root that is not a node", () => {
    expect(sanitizeJsonRenderTree(null)).toBeNull();
    expect(sanitizeJsonRenderTree("Card")).toBeNull();
    expect(sanitizeJsonRenderTree([{ type: "Card" }])).toBeNull();
    expect(sanitizeJsonRenderTree({ type: 1 })).toBeNull();
    expect(sanitizeJsonRenderTree({ props: {} })).toBeNull();
  });

  it("does not resolve inherited Object members as components", () => {
    for (const type of [
      "__proto__",
      "constructor",
      "toString",
      "hasOwnProperty",
    ]) {
      expect(sanitizeJsonRenderTree({ type })).toEqual({
        kind: "unknown",
        type,
      });
    }
  });

  it("drops children that are not nodes and ignores non-array children", () => {
    expect(
      sanitizeJsonRenderTree({
        type: "Stack",
        children: [null, "text", 1, { type: 2 }, { type: "Text" }],
      }),
    ).toEqual({
      kind: "component",
      type: "Stack",
      props: {},
      children: [{ kind: "component", type: "Text", props: {} }],
    });
    expect(
      sanitizeJsonRenderTree({ type: "Stack", children: { type: "Text" } }),
    ).toEqual({ kind: "component", type: "Stack", props: {} });
  });

  it("rejects a tree deeper than the depth limit", () => {
    expect(sanitizeJsonRenderTree(nestedStacks(MAX_TREE_DEPTH))).not.toBeNull();
    expect(sanitizeJsonRenderTree(nestedStacks(MAX_TREE_DEPTH + 1))).toBeNull();
  });

  it("rejects a tree with more nodes than the node limit", () => {
    const withChildren = (count: number) => ({
      type: "Stack",
      children: Array.from({ length: count }, () => ({ type: "Text" })),
    });

    expect(
      sanitizeJsonRenderTree(withChildren(MAX_TREE_NODES - 1)),
    ).not.toBeNull();
    expect(sanitizeJsonRenderTree(withChildren(MAX_TREE_NODES))).toBeNull();
  });

  it("charges dropped children to the node limit", () => {
    const withDropped = (count: number) => ({
      type: "Stack",
      children: Array.from({ length: count }, () => null),
    });

    expect(sanitizeJsonRenderTree(withDropped(MAX_TREE_NODES - 1))).toEqual({
      kind: "component",
      type: "Stack",
      props: {},
      children: [],
    });
    expect(sanitizeJsonRenderTree(withDropped(MAX_TREE_NODES))).toBeNull();
    expect(
      sanitizeJsonRenderTree({
        type: "Stack",
        children: [
          ...Array.from({ length: MAX_TREE_NODES / 2 }, () => "dropped"),
          ...Array.from({ length: MAX_TREE_NODES / 2 }, () => ({
            type: "Text",
          })),
        ],
      }),
    ).toBeNull();
  });
});

describe("prop allowlist", () => {
  it("declares no forbidden prop name for any component", () => {
    for (const [component, schemas] of Object.entries(
      GENERATIVE_UI_PROP_SCHEMAS,
    )) {
      for (const name of Object.keys(schemas)) {
        expect(isForbiddenPropName(name), `${component}.${name}`).toBe(false);
      }
    }
  });

  it("forbids raw HTML, React internals, style, class, id and handlers", () => {
    for (const name of [
      "dangerouslySetInnerHTML",
      "ref",
      "key",
      "children",
      "style",
      "className",
      "id",
      "onClick",
      "onError",
      "onclick",
      "__proto__",
    ]) {
      expect(isForbiddenPropName(name), name).toBe(true);
    }
    expect(isForbiddenPropName("ordered")).toBe(false);
    expect(isForbiddenPropName("label")).toBe(false);
  });

  it("recognises only http and https URLs", () => {
    expect(isHttpUrl("https://example.com")).toBe(true);
    expect(isHttpUrl("HTTP://example.com")).toBe(true);
    expect(isHttpUrl("javascript:alert(1)")).toBe(false);
    expect(isHttpUrl("https://")).toBe(false);
    expect(isHttpUrl("ftp://example.com")).toBe(false);
  });
});
