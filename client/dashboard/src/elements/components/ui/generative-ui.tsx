"use client";

import { useDensity } from "@/elements/hooks/useDensity";
import { cn } from "@/lib/utils";
import {
  sanitizeJsonRenderTree,
  type GenerativeUIComponentName,
  type SanitizedJsonRenderNode,
} from "@/elements/lib/generative-ui";
import { AlertCircleIcon } from "lucide-react";
import type { ElementType, FC, PropsWithChildren } from "react";
import { useMemo } from "react";

// Import all components from the generative-ui plugin ui directory
import {
  AccordionWrapper,
  AccordionItemWrapper,
  ActionButton,
  AlertWrapper,
  AvatarWrapper,
  Badge,
  ButtonWrapper,
  CardWrapper,
  CheckboxWrapper,
  DataTable,
  Grid,
  InputWrapper,
  List,
  Metric,
  Progress,
  SelectWrapper,
  Separator,
  SkeletonWrapper,
  Stack,
  TabsWrapper,
  TabContentWrapper,
  Text,
} from "@/elements/plugins/generative-ui/ui";

interface GenerativeUIProps {
  /** The JSON content to render - can be a json-render tree or raw object */
  content: unknown;
  /** Additional class names */
  className?: string;
}

/**
 * Built-in components for rendering json-render trees.
 * These provide a default set of UI primitives for tool results.
 * Each entry has its own prop shape; the registry erases those generics via
 * `ElementType` so heterogeneous components can coexist under one map.
 *
 * The keys are the component names of the prop allowlist in
 * `@/elements/lib/generative-ui`, so a component cannot be registered here
 * without a declared set of accepted props.
 */
const components: Record<GenerativeUIComponentName, ElementType> = {
  // Layout
  Card: CardWrapper,
  Grid,
  Stack,
  // Typography
  Text,
  // Data Display
  Metric,
  Badge,
  Table: DataTable,
  List,
  Progress,
  Avatar: AvatarWrapper,
  Skeleton: SkeletonWrapper,
  // Feedback
  Alert: AlertWrapper,
  // Structure
  Divider: Separator,
  Separator,
  // Interactive
  Accordion: AccordionWrapper,
  AccordionItem: AccordionItemWrapper,
  Tabs: TabsWrapper,
  TabContent: TabContentWrapper,
  // Actions
  Button: ButtonWrapper,
  ActionButton,
  // Form Elements
  Input: InputWrapper,
  Checkbox: CheckboxWrapper,
  Select: SelectWrapper,
};

/**
 * Recursively render a sanitized json-render tree node. The node holds only
 * a registered component name and the props its allowlist accepts, so the
 * spread below cannot carry raw HTML, event handlers, or other DOM props.
 */
function renderNode(
  node: SanitizedJsonRenderNode,
  key?: number,
): React.ReactNode {
  if (node.kind === "unknown") {
    // Unknown component type - render as debug info
    return (
      <div key={key} className="text-xs text-muted-foreground">
        Unknown component: {node.type}
      </div>
    );
  }

  // Registry entries are heterogeneous (`ElementType` erases each component's
  // prop shape), so re-widen to an untyped-props component for the dynamic
  // JSON-driven render below.
  const Component = components[node.type] as FC<
    PropsWithChildren<Record<string, unknown>>
  >;

  const children = node.children?.map((child, i) => renderNode(child, i));

  return (
    <Component key={key} {...node.props}>
      {children}
    </Component>
  );
}

/**
 * GenerativeUI component renders json-render compatible JSON as dynamic UI widgets.
 * This is used by the generativeUI plugin to render `ui` code blocks.
 */
export const GenerativeUI: FC<GenerativeUIProps> = ({ content, className }) => {
  const d = useDensity();

  // Untrusted JSON in, sanitized tree out. Null when the structure is invalid
  // or over the depth and node limits.
  const tree = useMemo(() => sanitizeJsonRenderTree(content), [content]);

  if (!tree) {
    return (
      <div
        className={cn(
          "flex items-center gap-2 text-sm text-muted-foreground",
          d("p-md"),
          className,
        )}
      >
        <AlertCircleIcon className="size-4" />
        <span>Invalid generative UI structure</span>
      </div>
    );
  }

  return <div className={cn("w-full", className)}>{renderNode(tree)}</div>;
};

export type { GenerativeUIProps };
