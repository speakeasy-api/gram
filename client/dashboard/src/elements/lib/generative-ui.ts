import { z } from "zod";

// Type for json-render tree structure
export interface JsonRenderNode {
  type: string;
  props?: Record<string, unknown>;
  children?: JsonRenderNode[];
}

/**
 * Check if content is a json-render compatible tree structure
 */
export function isJsonRenderTree(content: unknown): content is JsonRenderNode {
  return (
    typeof content === "object" &&
    content !== null &&
    "type" in content &&
    typeof (content as JsonRenderNode).type === "string"
  );
}

/**
 * The JSON of a `ui` block is written by a model, and a tool result or a
 * document can steer what the model writes. It is untrusted input. Everything
 * below turns that JSON into a tree that holds only known component names and
 * only the props declared for each component, each checked against its type.
 */

/** Deepest nesting a `ui` tree may have. The root node is depth 1. */
export const MAX_TREE_DEPTH = 20;
/**
 * Most entries a `ui` tree may visit: every node, and every child entry that
 * is dropped because it is not a node.
 */
export const MAX_TREE_NODES = 2000;
/** Most columns a `Grid` renders. A larger count renders this many. */
export const MAX_GRID_COLUMNS = 12;

const UNKNOWN_TYPE_DISPLAY_LENGTH = 64;

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null) return false;
  if (Array.isArray(value)) return false;
  const proto: unknown = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/** True only for an absolute `http:` or `https:` URL. */
export function isHttpUrl(value: string): boolean {
  if (!/^https?:\/\//i.test(value)) return false;
  try {
    const { protocol } = new URL(value);
    return protocol === "http:" || protocol === "https:";
  } catch {
    return false;
  }
}

const FORBIDDEN_PROP_NAMES = new Set([
  "dangerouslySetInnerHTML",
  "ref",
  "key",
  "children",
  "style",
  "className",
  "id",
  "__proto__",
  "constructor",
  "prototype",
]);

/**
 * Prop names that never reach a component, whatever the allowlist says:
 * raw HTML, React internals, inline style, class and id, and every event
 * handler (`on...`).
 */
export function isForbiddenPropName(name: string): boolean {
  if (FORBIDDEN_PROP_NAMES.has(name)) return true;
  return /^on/i.test(name);
}

const text = z.string();
const flag = z.boolean();
const gap = z.enum(["sm", "md", "lg"]);
const cell = z.union([z.string(), z.number(), z.boolean(), z.null()]);
const cssLength = z.string().regex(/^\d{1,4}(\.\d{1,2})?(px|rem|em|%)$/);
const httpUrl = z.string().refine(isHttpUrl);
const valueAndLabel = z.object({ value: z.string().min(1), label: z.string() });
const jsonObject = z.custom<Record<string, unknown>>(isPlainObject);
const separatorProps = { orientation: z.enum(["horizontal", "vertical"]) };

/**
 * An array prop that keeps each entry that passes `entry` and drops the rest,
 * so one bad entry does not remove its valid siblings. A missing value or a
 * value that is not an array becomes an empty array.
 */
function validEntries<T extends z.ZodType>(entry: T) {
  return z
    .array(z.unknown())
    .catch([])
    .transform((items) =>
      items.flatMap((item) => {
        const parsed = entry.safeParse(item);
        return parsed.success ? [parsed.data] : [];
      }),
    );
}

/**
 * The props each `ui` component accepts from JSON. A prop that is not listed
 * here, or that fails its check, is dropped. Array props that a component
 * reads without a guard keep their valid entries and fall back to an empty
 * array.
 */
export const GENERATIVE_UI_PROP_SCHEMAS = {
  // Layout
  Card: { title: text },
  Grid: {
    columns: z
      .int()
      .min(1)
      .transform((count) => Math.min(count, MAX_GRID_COLUMNS)),
    gap,
  },
  Stack: {
    direction: z.enum(["horizontal", "vertical"]),
    gap,
    align: z.enum(["start", "center", "end", "stretch"]),
    justify: z.enum(["start", "center", "end", "between", "around"]),
  },
  // Typography
  Text: {
    content: text,
    variant: z.enum(["heading", "body", "caption", "code"]),
  },
  // Data display
  Metric: {
    label: text,
    value: z.union([z.string(), z.number()]),
    format: z.enum(["number", "currency", "percent"]),
  },
  Badge: {
    content: text,
    variant: z.enum([
      "default",
      "secondary",
      "success",
      "warning",
      "error",
      "destructive",
      "outline",
    ]),
  },
  Table: {
    headers: z.array(z.union([z.string(), z.number()])),
    rows: validEntries(z.array(cell)),
  },
  List: {
    items: validEntries(z.union([z.string(), z.number()])),
    ordered: flag,
  },
  Progress: {
    value: z.number().min(0),
    max: z.number().positive(),
    label: text,
  },
  Avatar: { src: httpUrl, alt: text, fallback: text },
  Skeleton: { width: cssLength, height: cssLength },
  // Feedback
  Alert: {
    title: text,
    description: text,
    variant: z.enum(["default", "destructive"]),
  },
  // Structure
  Divider: separatorProps,
  Separator: separatorProps,
  // Interactive
  Accordion: { type: z.enum(["single", "multiple"]) },
  AccordionItem: { value: text, title: text },
  Tabs: { defaultValue: text, tabs: validEntries(valueAndLabel) },
  TabContent: { value: text },
  // Actions
  Button: {
    label: text,
    variant: z.enum([
      "default",
      "secondary",
      "destructive",
      "outline",
      "ghost",
    ]),
    size: z.enum(["default", "sm", "lg", "icon"]),
    disabled: flag,
  },
  ActionButton: {
    label: text,
    action: text,
    args: jsonObject,
    variant: z.enum([
      "default",
      "secondary",
      "destructive",
      "outline",
      "ghost",
      "link",
    ]),
    size: z.enum(["default", "xs", "sm", "lg", "icon"]),
    disabled: flag,
  },
  // Form elements
  Input: {
    label: text,
    placeholder: text,
    type: z.enum(["text", "email", "password", "number", "tel"]),
    valuePath: text,
  },
  Checkbox: { label: text, valuePath: text, defaultChecked: flag },
  Select: {
    placeholder: text,
    valuePath: text,
    options: validEntries(valueAndLabel),
  },
} as const satisfies Record<string, Record<string, z.ZodType>>;

export type GenerativeUIComponentName = keyof typeof GENERATIVE_UI_PROP_SCHEMAS;

/** A node that is safe to render: a known component with checked props. */
export interface SanitizedComponentNode {
  kind: "component";
  type: GenerativeUIComponentName;
  props: Record<string, unknown>;
  children?: SanitizedJsonRenderNode[];
}

/** A node whose `type` is not a registered component. It renders as a note. */
export interface SanitizedUnknownNode {
  kind: "unknown";
  type: string;
}

export type SanitizedJsonRenderNode =
  | SanitizedComponentNode
  | SanitizedUnknownNode;

function isComponentName(type: string): type is GenerativeUIComponentName {
  // Own keys only, so `__proto__`, `constructor` and `toString` do not match.
  return Object.hasOwn(GENERATIVE_UI_PROP_SCHEMAS, type);
}

function sanitizeProps(
  type: GenerativeUIComponentName,
  rawProps: unknown,
): Record<string, unknown> {
  const props: Record<string, unknown> = {};
  const source = isPlainObject(rawProps) ? rawProps : {};
  const schemas: Record<string, z.ZodType> = GENERATIVE_UI_PROP_SCHEMAS[type];

  // Walk the allowlist, not the input, so an undeclared name cannot pass.
  for (const [name, schema] of Object.entries(schemas)) {
    if (isForbiddenPropName(name)) continue;
    const raw = Object.hasOwn(source, name) ? source[name] : undefined;
    const parsed = schema.safeParse(raw);
    if (!parsed.success) continue;
    if (parsed.data === undefined) continue;
    props[name] = parsed.data;
  }

  return props;
}

interface TreeBudget {
  nodes: number;
  exceeded: boolean;
}

function sanitizeNode(
  raw: unknown,
  depth: number,
  budget: TreeBudget,
): SanitizedJsonRenderNode | null {
  if (budget.exceeded) return null;

  // Charge every visit, including entries dropped below, so a long run of
  // non-node children cannot make the walk scan past the limit.
  budget.nodes += 1;
  if (budget.nodes > MAX_TREE_NODES) {
    budget.exceeded = true;
    return null;
  }

  if (!isPlainObject(raw)) return null;

  const type = Object.hasOwn(raw, "type") ? raw["type"] : undefined;
  if (typeof type !== "string") return null;

  if (depth > MAX_TREE_DEPTH) {
    budget.exceeded = true;
    return null;
  }

  if (!isComponentName(type)) {
    return {
      kind: "unknown",
      type: type.slice(0, UNKNOWN_TYPE_DISPLAY_LENGTH),
    };
  }

  const node: SanitizedComponentNode = {
    kind: "component",
    type,
    props: sanitizeProps(type, Object.hasOwn(raw, "props") ? raw["props"] : {}),
  };

  const rawChildren = Object.hasOwn(raw, "children") ? raw["children"] : null;
  if (!Array.isArray(rawChildren)) return node;

  const children: SanitizedJsonRenderNode[] = [];
  for (const rawChild of rawChildren) {
    const child = sanitizeNode(rawChild, depth + 1, budget);
    if (budget.exceeded) return null;
    if (child) children.push(child);
  }
  node.children = children;

  return node;
}

/**
 * Turn untrusted `ui` block JSON into a tree that is safe to render.
 *
 * Returns null when the root is not a node, or when the tree is deeper than
 * MAX_TREE_DEPTH or visits more than MAX_TREE_NODES entries. Inside a valid
 * tree, a child that is not a node is dropped, `props` that is not a plain
 * object counts as empty, and `children` that is not an array is ignored.
 */
export function sanitizeJsonRenderTree(
  content: unknown,
): SanitizedJsonRenderNode | null {
  const budget: TreeBudget = { nodes: 0, exceeded: false };
  const root = sanitizeNode(content, 1, budget);
  if (budget.exceeded) return null;
  return root;
}
