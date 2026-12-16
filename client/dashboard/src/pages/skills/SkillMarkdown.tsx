import { Markdown } from "@/elements/components/Markdown";
import { cn } from "@/lib/utils";
import type { MarkdownLinkComponent } from "@/elements/types";
import { useMemo, useRef } from "react";
import { resolveSkillFileLink, SKILL_MANIFEST_PATH } from "./skill-files";

type MarkdownNode = {
  type: string;
  children?: MarkdownNode[];
  url?: string;
  title?: string | null;
  alt?: string | null;
  label?: string | null;
  identifier?: string;
  referenceType?: string;
  value?: string;
};

function imageLabel(node: MarkdownNode, fallback: string): MarkdownNode[] {
  return [{ type: "text", value: `Image: ${node.alt || fallback}` }];
}

/**
 * Turns Markdown images into links, so opening a skill file never makes the
 * browser fetch a remote image. A third-party image would otherwise learn the
 * reviewer's IP address and that the file was opened. An image that is
 * already inside a link becomes plain text, so the author's link destination
 * is kept and anchors never nest.
 */
function linkImagesInstead(
  node: MarkdownNode,
  insideLink: boolean,
): MarkdownNode {
  if (node.type === "image" || node.type === "imageReference") {
    const fallback = (node.type === "image" ? node.url : node.label) ?? "image";
    const label = imageLabel(node, fallback);
    if (insideLink) return label[0] as MarkdownNode;
    if (node.type === "image") {
      return {
        type: "link",
        url: node.url,
        title: node.title,
        children: label,
      };
    }
    return {
      type: "linkReference",
      identifier: node.identifier,
      label: node.label,
      referenceType: node.referenceType,
      children: label,
    };
  }
  if (node.children) {
    const childInsideLink =
      insideLink || node.type === "link" || node.type === "linkReference";
    node.children = node.children.map((child) =>
      linkImagesInstead(child, childInsideLink),
    );
  }
  return node;
}

function remarkLinkImages() {
  return (tree: MarkdownNode) => {
    linkImagesInstead(tree, false);
  };
}

// Module-level so the memoized Markdown renderer keeps a stable plugin list.
const SKILL_REMARK_PLUGINS = [remarkLinkImages];

// The shared Markdown renderer is sized for chat. A skill file is a document
// read next to a file tree, so headings step down and the text stays compact.
const DOCUMENT_CLASS = [
  "text-sm",
  "[&_.aui-md-h1]:mb-4 [&_.aui-md-h1]:text-2xl [&_.aui-md-h1]:font-semibold",
  "[&_.aui-md-h2]:mt-8 [&_.aui-md-h2]:mb-3 [&_.aui-md-h2]:text-xl",
  "[&_.aui-md-h3]:mt-6 [&_.aui-md-h3]:mb-2 [&_.aui-md-h3]:text-lg",
  "[&_.aui-md-h4]:mt-5 [&_.aui-md-h4]:mb-2 [&_.aui-md-h4]:text-base",
  "[&_.aui-md-h5]:text-sm [&_.aui-md-h6]:text-sm",
  "[&_.aui-md-p]:my-3 [&_.aui-md-p]:leading-6",
  "[&_.aui-md-ul]:my-3 [&_.aui-md-ol]:my-3",
  "[&_.aui-md-inline-code]:font-normal",
  "[&_.aui-md-pre]:text-xs",
].join(" ");

const ANCHOR_CLASS =
  "aui-md-a font-medium text-primary underline underline-offset-4";

export type SkillFileLinks = {
  /** The path of the file being rendered, relative to the skill folder. */
  fromPath: string;
  /** Every file in the viewed version, including SKILL.md. */
  paths: ReadonlySet<string>;
  /** Opens a file of the same version in the file browser. */
  onOpen: (path: string) => void;
};

/**
 * The dashboard URL that shows a skill file: the current page with its `file`
 * query parameter set, keeping the other selection parameters. SKILL.md is
 * the default selection, so it clears the parameter.
 */
function skillFileHref(path: string): string {
  const url = new URL(window.location.href);
  if (path === SKILL_MANIFEST_PATH) url.searchParams.delete("file");
  else url.searchParams.set("file", path);
  return `${url.pathname}${url.search}`;
}

/**
 * Renders skill Markdown (SKILL.md and supporting files) without loading
 * images. With `fileLinks`, relative links to files in the same version open
 * them in the file browser instead of navigating the page.
 */
export function SkillMarkdown({
  children,
  className,
  fileLinks,
}: {
  children: string;
  className?: string;
  fileLinks?: SkillFileLinks;
}): JSX.Element {
  // The handler can change every render; read it through a ref so the link
  // component stays stable for the memoized renderer.
  const onOpen = useRef(fileLinks?.onOpen);
  onOpen.current = fileLinks?.onOpen;
  const fromPath = fileLinks?.fromPath;
  const paths = fileLinks?.paths;

  const linkComponent = useMemo<MarkdownLinkComponent | undefined>(() => {
    if (fromPath === undefined || !paths) return undefined;
    return function SkillFileLink({ className: linkClass, href, ...props }) {
      const file = href ? resolveSkillFileLink(fromPath, href, paths) : null;
      return (
        <a
          {...props}
          // A file link points at the dashboard URL that selects the file,
          // so copying it or opening it in a new tab lands on that file.
          href={file === null ? href : skillFileHref(file)}
          className={[ANCHOR_CLASS, linkClass].filter(Boolean).join(" ")}
          onClick={(event) => {
            if (file === null) return;
            // Modified or non-primary clicks keep the browser's behavior,
            // such as opening the link in a new tab.
            if (
              event.button !== 0 ||
              event.metaKey ||
              event.ctrlKey ||
              event.shiftKey ||
              event.altKey
            ) {
              return;
            }
            event.preventDefault();
            onOpen.current?.(file);
          }}
        />
      );
    };
  }, [fromPath, paths]);

  return (
    <Markdown
      className={cn(DOCUMENT_CLASS, className)}
      extraRemarkPlugins={SKILL_REMARK_PLUGINS}
      linkComponent={linkComponent}
    >
      {children}
    </Markdown>
  );
}
