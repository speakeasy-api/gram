import { InlineEmptyState } from "@/components/inline-empty-state";
import { ErrorAlert } from "@/components/ui/Alert";
import { CopyButton } from "@/components/ui/CopyButton";
import { SkeletonParagraph } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { SimpleTooltip } from "@/components/ui/Tooltip";

import { useConfig } from "@/components/ui/hooks/useConfig";
import type { SkillFile } from "@gram/client/models/components/skillfile.js";
import { useSkillVersionFile } from "@gram/client/react-query/skillVersionFile.js";
import { FileTree, useFileTree } from "@pierre/trees/react";
import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import {
  bytesFromContent,
  decodeTextContent,
  describeContentType,
  formatFileSize,
  isLikelyTextFile,
  isMarkdownFile,
  languageForPath,
  SKILL_SCRIPT_HINT,
  compareSkillTreeEntries,
  skillTreePaths,
  type SkillFileState,
} from "./skill-files";
import {
  MarkdownViewToggle,
  SkillCodeView,
  SkillFileToolbar,
  type MarkdownViewMode,
} from "./SkillCodeView";
import { SkillMarkdown, type SkillFileLinks } from "./SkillMarkdown";

// Highlighting a multi-megabyte file freezes the tab; larger text files are
// offered as a download instead.
export const MAX_PREVIEW_BYTES = 512 * 1024;

export function ScriptLabel(): JSX.Element {
  return (
    <SimpleTooltip tooltip={SKILL_SCRIPT_HINT}>
      <span className="text-muted-foreground shrink-0 font-mono text-[11px] tracking-wide uppercase">
        Script
      </span>
    </SimpleTooltip>
  );
}

const TREE_ROW_HEIGHT = 30;
const TREE_MAX_ROWS = 16;

// The tree draws only an arrow on a folder row. Move the arrow to the end of
// the row and draw a folder at the start, so every row leads with an icon of
// what it is, as file rows already do.
const FOLDER_ICON = encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="black" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>',
);
const TREE_FOLDER_CSS = `
[data-item-type="folder"] > [data-item-section="spacing"] { order: -1; }
[data-item-type="folder"]::before {
  content: "";
  flex: none;
  width: 16px;
  height: 16px;
  background: currentColor;
  opacity: 0.7;
  -webkit-mask: url("data:image/svg+xml,${FOLDER_ICON}") center / contain no-repeat;
  mask: url("data:image/svg+xml,${FOLDER_ICON}") center / contain no-repeat;
}
[data-item-type="folder"] > [data-item-section="content"] { flex: 1 1 auto; }
[data-item-type="folder"] > [data-item-section="icon"] { order: 3; }
[data-item-type="folder"] > [data-item-section="git"] { order: 2; }
`;

/** Rows shown when every folder is open: each file plus each folder. */
function countTreeRows(paths: readonly string[]): number {
  const folders = new Set<string>();
  for (const path of paths) {
    const segments = path.split("/");
    for (let i = 1; i < segments.length; i++) {
      folders.add(segments.slice(0, i).join("/"));
    }
  }
  return paths.length + folders.size;
}

// The marks compare skill content, so the tooltips say so, not "git". Only a
// review of a change marks its files; a version's own tree carries no marks.
const STATE_TITLES = {
  gitStatusTitles: {
    added: "Added by this change",
    modified: "Changed by this change",
    deleted: "Removed by this change",
  },
  containsGitStatusTitle: "Holds files this change touches",
};

/**
 * The navigable tree of a skill's files, SKILL.md first. It lists a whole
 * version by default; a review of a change lists only the files that differ.
 */
export function SkillFileList({
  files,
  selectedPath,
  onSelect,
  states,
  manifest = true,
  label = "Skill files",
}: {
  files: readonly { path: string }[];
  selectedPath: string;
  onSelect: (path: string) => void;
  /** Files a change adds, modifies or removes, marked at the row end. */
  states?: ReadonlyMap<string, SkillFileState>;
  /** Whether SKILL.md is listed. Off when the list holds only changed files and SKILL.md is not one. */
  manifest?: boolean;
  /** Names the tree for assistive technology. */
  label?: string;
}): JSX.Element {
  const { theme } = useConfig();
  const paths = useMemo(
    () => (manifest ? skillTreePaths(files) : files.map((file) => file.path)),
    [files, manifest],
  );
  const known = useMemo(() => new Set(paths), [paths]);

  // The model is created once, so its callbacks read the latest props here.
  const latest = useRef({ known, selectedPath, onSelect });
  latest.current = { known, selectedPath, onSelect };

  const { model } = useFileTree({
    paths,
    sort: compareSkillTreeEntries,
    initialExpansion: "open",
    initialSelectedPaths: [selectedPath],
    itemHeight: TREE_ROW_HEIGHT,
    unsafeCSS: TREE_FOLDER_CSS,
    labels: STATE_TITLES,
    onSelectionChange: (selected) => {
      const path = selected.length === 1 ? selected[0] : undefined;
      if (
        path !== undefined &&
        path !== latest.current.selectedPath &&
        latest.current.known.has(path)
      ) {
        latest.current.onSelect(path);
      }
    },
  });

  const firstPaths = useRef(paths);
  useEffect(() => {
    if (firstPaths.current === paths) return;
    firstPaths.current = paths;
    model.resetPaths(paths);
  }, [model, paths]);

  // The tree's status lane draws a coloured letter at the end of a row, and
  // a dot on each folder that holds a marked file.
  useEffect(() => {
    model.setGitStatus(
      [...(states ?? [])].map(([path, status]) => ({ path, status })),
    );
  }, [model, states, paths]);

  // A link inside a file can change the selection from outside the tree.
  useEffect(() => {
    const current = model.getSelectedPaths();
    if (current.length === 1 && current[0] === selectedPath) return;
    for (const path of current) model.getItem(path)?.deselect();
    model.getItem(selectedPath)?.select();
    model.scrollToPath(selectedPath, { offset: "nearest" });
  }, [model, selectedPath, paths]);

  const rows = Math.min(countTreeRows(paths), TREE_MAX_ROWS);
  return (
    <nav aria-label={label}>
      <FileTree
        model={model}
        style={
          {
            height: rows * TREE_ROW_HEIGHT + 8,
            colorScheme: theme,
            "--trees-bg-override": "transparent",
            "--trees-fg-override": "var(--color-foreground)",
            "--trees-fg-muted-override": "var(--color-muted-foreground)",
            "--trees-selected-bg-override": "var(--color-muted)",
            "--trees-selected-fg-override": "var(--color-foreground)",
            "--trees-border-color-override": "var(--color-border)",
            "--trees-focus-ring-color-override": "var(--color-ring)",
            "--trees-accent-override": "var(--color-ring)",
            "--trees-border-radius-override": "0px",
            "--trees-padding-inline-override": "0px",
            "--trees-font-family-override": "var(--font-sans)",
          } as CSSProperties
        }
      />
    </nav>
  );
}

/** Fetches a supporting file and shows it as Markdown, code, an image, or metadata. */
export function SkillFileViewer({
  skillId,
  versionId,
  file,
  filePaths,
  onOpenFile,
  actions,
}: {
  skillId: string;
  versionId: string;
  file: SkillFile;
  /** Every path in the version, including SKILL.md, for relative links. */
  filePaths?: ReadonlySet<string>;
  /** Opens another file of the version when a relative link points to it. */
  onOpenFile?: (path: string) => void;
  /** Skill-level controls shown after the file's own. */
  actions?: ReactNode;
}): JSX.Element {
  const query = useSkillVersionFile(
    { skillId, versionId, path: file.path },
    undefined,
    // A version's files never change, so a fetched file stays fresh.
    { staleTime: Infinity, throwOnError: false },
  );
  const bytes = useMemo(
    () => (query.data ? bytesFromContent(query.data.content) : null),
    [query.data],
  );
  const [mode, setMode] = useState<MarkdownViewMode>("rendered");
  const text = useMemo(
    () =>
      bytes && isPreviewableText(file, bytes) ? decodeTextContent(bytes) : null,
    [bytes, file],
  );

  const showsSource =
    text !== null &&
    text.trim() !== "" &&
    !(isMarkdownFile(file.path) && mode === "rendered");

  return (
    <div className="relative min-w-0">
      <SkillFileToolbar>
        {text !== null && isMarkdownFile(file.path) && (
          <MarkdownViewToggle value={mode} onChange={setMode} />
        )}
        {text !== null && (
          <CopyButton text={text} size="sm" tooltip="Copy file contents" />
        )}
        {actions}
      </SkillFileToolbar>
      {/* Source brings its own gutter and padding; everything else is padded. */}
      <div className={showsSource ? "py-2" : "p-5"}>
        {query.isPending && <SkeletonParagraph lines={8} />}
        {query.error && !query.data && (
          <ErrorAlert title="Unable to load this file" error={query.error} />
        )}
        {bytes && (
          <FilePreview
            file={file}
            bytes={bytes}
            showSource={mode === "source"}
            fileLinks={
              filePaths && onOpenFile
                ? { fromPath: file.path, paths: filePaths, onOpen: onOpenFile }
                : undefined
            }
          />
        )}
      </div>
    </div>
  );
}

/** Text small enough to highlight in the page. */
function isPreviewableText(file: SkillFile, bytes: Uint8Array): boolean {
  return isLikelyTextFile(file) && bytes.byteLength <= MAX_PREVIEW_BYTES;
}

function FilePreview({
  file,
  bytes,
  showSource,
  fileLinks,
}: {
  file: SkillFile;
  bytes: Uint8Array;
  /** Show a Markdown file as source instead of rendering it. */
  showSource: boolean;
  fileLinks?: SkillFileLinks;
}): JSX.Element {
  const text = isLikelyTextFile(file) ? decodeTextContent(bytes) : null;
  const rasterType = previewableImageType(file);
  if (rasterType) {
    return <ImagePreview file={file} bytes={bytes} type={rasterType} />;
  }
  if (text === null) {
    return (
      <InlineEmptyState
        icon="file"
        heading="No preview for this file type"
        description="Download the skill to inspect it."
      />
    );
  }
  if (bytes.byteLength > MAX_PREVIEW_BYTES) {
    return (
      <InlineEmptyState
        icon="file-text"
        heading="Too large to preview"
        description={`Files over ${formatFileSize(MAX_PREVIEW_BYTES)} are not shown here. Download the skill to read it.`}
      />
    );
  }
  if (text.trim() === "") {
    return (
      <Text small muted>
        This file is empty.
      </Text>
    );
  }
  if (isMarkdownFile(file.path) && !showSource) {
    return (
      <div className="overflow-x-auto">
        <SkillMarkdown fileLinks={fileLinks}>{text}</SkillMarkdown>
      </div>
    );
  }
  return (
    <SkillCodeView
      path={file.path}
      text={text}
      lang={languageForPath(file.path)}
    />
  );
}

// Raster formats only. SVG can carry scripts, so it is shown as source or
// offered as a download, whatever its file name says.
const RASTER_IMAGE_TYPES = new Set([
  "image/png",
  "image/jpeg",
  "image/gif",
  "image/webp",
  "image/avif",
]);

/** The normalized media type to preview a file as an image, or null. */
function previewableImageType(file: SkillFile): string | null {
  const type = describeContentType(file.contentType).toLowerCase();
  return RASTER_IMAGE_TYPES.has(type) ? type : null;
}

function ImagePreview({
  file,
  bytes,
  type,
}: {
  file: SkillFile;
  bytes: Uint8Array;
  type: string;
}): JSX.Element | null {
  const [url, setUrl] = useState<string | null>(null);
  useEffect(() => {
    const next = URL.createObjectURL(
      new Blob([bytes.slice().buffer], { type }),
    );
    setUrl(next);
    return () => URL.revokeObjectURL(next);
  }, [bytes, type]);
  if (!url) return null;
  return (
    <img
      src={url}
      alt={file.path}
      className="max-h-96 max-w-full border object-contain"
    />
  );
}
