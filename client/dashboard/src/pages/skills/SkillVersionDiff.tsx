import { InlineEmptyState } from "@/components/inline-empty-state";
import { Alert, AlertDescription, ErrorAlert } from "@/components/ui/Alert";
import { SkeletonParagraph } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { useSkillChangeRequestFile } from "@gram/client/react-query/skillChangeRequestFile.js";
import { useSkillVersionFile } from "@gram/client/react-query/skillVersionFile.js";
import { ChevronDown, ChevronRight } from "lucide-react";
import {
  lazy,
  Suspense,
  useId,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { ErrorBoundary } from "react-error-boundary";
import { MAX_PREVIEW_BYTES, ScriptLabel, SkillFileList } from "./SkillFiles";
import {
  bytesFromContent,
  compareSkillPaths,
  decodeTextContent,
  diffSkillFiles,
  type SkillFileMeta,
  formatFileSize,
  isLikelyTextFile,
  isMediaTypeOnlyChange,
  isSkillScript,
  languageForPath,
  SKILL_MANIFEST_PATH,
  type SkillFileChange,
  type SkillFileChangeStatus,
  type SkillFileState,
} from "./skill-files";
import {
  proposalSide,
  type SkillDiffSide,
  versionSide,
} from "./skill-diff-sides";
import type { SkillDiffStats } from "./SkillTextDiff";

const SkillTextDiff = lazy(() => import("./SkillTextDiff"));

const STATUS_LABEL: Record<SkillFileChangeStatus, string> = {
  added: "Added",
  removed: "Removed",
  changed: "Changed",
  unchanged: "Unchanged",
};

// The default-* text tokens are the readable status inks (the ones Badge
// uses) in light and dark themes; text-success and text-warning are fill
// tints and nearly vanish on a white card.
const STATUS_CLASS: Record<SkillFileChangeStatus, string> = {
  added: "text-default-success",
  removed: "text-default-destructive",
  changed: "text-default-warning",
  unchanged: "text-muted-foreground",
};

/**
 * Compares two skill versions: which files were added, removed, or changed,
 * and a line diff of the selected file.
 */
export function SkillVersionDiff({
  skillId,
  older,
  newer,
}: {
  skillId: string;
  older: SkillVersion;
  newer: SkillVersion;
}): JSX.Element {
  return (
    <SkillTreeDiff
      skillId={skillId}
      older={versionSide(older)}
      newer={versionSide(newer)}
    />
  );
}

/** A file a change touches, in the order the tree lists it. */
type ReviewEntry = {
  path: string;
  status: Exclude<SkillFileChangeStatus, "unchanged">;
  /** Absent for SKILL.md, whose text both sides already hold. */
  change?: SkillFileChange;
};

const REVIEW_STATES: Record<ReviewEntry["status"], SkillFileState> = {
  added: "added",
  changed: "modified",
  removed: "deleted",
};

// A change can touch up to a hundred files, and each open diff loads both
// sides of its file. The first few open straight away; the rest open when
// the reviewer picks them.
const AUTO_OPEN_FILES = 10;

function reviewEntries(
  older: SkillDiffSide,
  newer: SkillDiffSide,
): { entries: ReviewEntry[]; unchangedCount: number } {
  const entries: ReviewEntry[] = [];
  let unchangedCount = 0;
  if (older.content === newer.content) unchangedCount += 1;
  else entries.push({ path: SKILL_MANIFEST_PATH, status: "changed" });
  for (const change of diffSkillFiles(older.files, newer.files)) {
    if (change.status === "unchanged") unchangedCount += 1;
    else entries.push({ path: change.path, status: change.status, change });
  }
  entries.sort((a, b) => compareSkillPaths(a.path, b.path));
  return { entries, unchangedCount };
}

/**
 * Reviews what a change request proposes against a skill version. See
 * SkillChangeReview for the layout.
 */
export function SkillProposalReview({
  skillId,
  base,
  proposal,
}: {
  skillId: string;
  base: SkillVersion;
  proposal: {
    id: string;
    content: string;
    files: ReadonlyArray<SkillFileMeta>;
  };
}): JSX.Element {
  const older = useMemo(() => versionSide(base), [base]);
  const newer = useMemo(
    () =>
      proposalSide({
        id: proposal.id,
        content: proposal.content,
        files: proposal.files,
      }),
    [proposal.id, proposal.content, proposal.files],
  );
  return (
    <SkillChangeReview
      skillId={skillId}
      older={older}
      newer={newer}
      emptyHeading="Nothing differs from the current version"
      emptyDescription="The skill already holds everything this change proposes."
    />
  );
}

/**
 * Reviews one side of a skill against another, laid out like the Content
 * tab: a tree of the files that differ beside their diffs, one after
 * another. Picking a file in the tree jumps to its diff. The newer side is a
 * version, or what a change request proposes.
 */
export function SkillChangeReview({
  skillId,
  older,
  newer,
  emptyHeading = "Nothing differs",
  emptyDescription,
}: {
  skillId: string;
  older: SkillDiffSide;
  newer: SkillDiffSide;
  /** Shown when the two sides hold the same files. */
  emptyHeading?: string;
  emptyDescription?: string;
}): JSX.Element {
  const { entries, unchangedCount } = useMemo(
    () => reviewEntries(older, newer),
    [older, newer],
  );
  const [selectedPath, setSelectedPath] = useState(
    () => entries[0]?.path ?? SKILL_MANIFEST_PATH,
  );
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(
    () => new Set(entries.slice(AUTO_OPEN_FILES).map((entry) => entry.path)),
  );
  const cards = useRef(new Map<string, HTMLElement>());

  const treeFiles = useMemo(
    () => entries.filter((entry) => entry.path !== SKILL_MANIFEST_PATH),
    [entries],
  );
  const states = useMemo(
    () =>
      new Map(
        entries.map((entry) => [entry.path, REVIEW_STATES[entry.status]]),
      ),
    [entries],
  );

  const toggle = (path: string): void => {
    setCollapsed((previous) => {
      const next = new Set(previous);
      if (!next.delete(path)) next.add(path);
      return next;
    });
  };
  const openFile = (path: string): void => {
    setSelectedPath(path);
    setCollapsed((previous) => {
      if (!previous.has(path)) return previous;
      const next = new Set(previous);
      next.delete(path);
      return next;
    });
    cards.current
      .get(path)
      ?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  };

  if (entries.length === 0) {
    return (
      <InlineEmptyState
        icon="file-diff"
        heading={emptyHeading}
        description={emptyDescription}
      />
    );
  }

  return (
    <div className="bg-card border">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5">
        <Text small className="font-medium">
          {entries.length} {entries.length === 1 ? "file" : "files"} changed
        </Text>
        <Text small muted mono className="text-xs tracking-wider">
          {older.label} → {newer.label}
        </Text>
      </div>
      <div className="grid md:grid-cols-[minmax(0,16rem)_minmax(0,1fr)]">
        <div className="border-b p-2 md:border-r md:border-b-0">
          <div className="md:sticky md:top-2">
            <p className="text-muted-foreground mt-1 mb-2 pl-2 font-mono text-[11px] tracking-wide uppercase">
              Files changed
            </p>
            <SkillFileList
              files={treeFiles}
              manifest={entries.length !== treeFiles.length}
              selectedPath={selectedPath}
              onSelect={openFile}
              states={states}
              label="Changed files"
            />
            {unchangedCount > 0 && (
              <Text small muted className="mt-2 block px-2">
                {unchangedCount} unchanged{" "}
                {unchangedCount === 1 ? "file" : "files"} not shown.
              </Text>
            )}
          </div>
        </div>
        <div className="min-w-0 space-y-4 p-4">
          {entries.map((entry) => (
            <ReviewFileCard
              key={entry.path}
              skillId={skillId}
              older={older}
              newer={newer}
              entry={entry}
              collapsed={collapsed.has(entry.path)}
              onToggle={() => toggle(entry.path)}
              cardRef={(element) => {
                if (element) cards.current.set(entry.path, element);
                else cards.current.delete(entry.path);
              }}
            />
          ))}
        </div>
      </div>
    </div>
  );
}

/** One changed file in a review: a header that names it, and its diff. */
function ReviewFileCard({
  skillId,
  older,
  newer,
  entry,
  collapsed,
  onToggle,
  cardRef,
}: {
  skillId: string;
  older: SkillDiffSide;
  newer: SkillDiffSide;
  entry: ReviewEntry;
  collapsed: boolean;
  onToggle: () => void;
  cardRef: (element: HTMLElement | null) => void;
}): JSX.Element {
  // The line counts come from the diff itself, so they are known only once
  // the file has been opened and compared.
  const [stats, setStats] = useState<SkillDiffStats | null>(null);
  const bodyId = useId();
  const size = entry.change ? sizeDetail(entry.change) : "";
  const Chevron = collapsed ? ChevronRight : ChevronDown;

  return (
    <section
      ref={cardRef}
      aria-label={entry.path}
      className="scroll-mt-4 border"
    >
      <div
        className={cn(
          "bg-muted/40 flex items-center gap-3 px-3 py-2",
          !collapsed && "border-b",
        )}
      >
        <button
          type="button"
          aria-expanded={!collapsed}
          aria-controls={collapsed ? undefined : bodyId}
          onClick={onToggle}
          className="focus-visible:ring-ring flex min-w-0 flex-1 items-center gap-2 text-left focus-visible:ring-2 focus-visible:outline-none"
        >
          <Chevron className="size-4 shrink-0" aria-hidden />
          <span className="truncate font-mono text-sm" title={entry.path}>
            {entry.path}
          </span>
        </button>
        {isSkillScript(entry.path) && <ScriptLabel />}
        {stats ? (
          <span
            className="shrink-0 font-mono text-xs"
            aria-label={`${stats.additions} lines added, ${stats.deletions} lines removed`}
          >
            <span className="text-default-success">+{stats.additions}</span>{" "}
            <span className="text-default-destructive">−{stats.deletions}</span>
          </span>
        ) : (
          size && (
            <span className="text-muted-foreground shrink-0 font-mono text-xs">
              {size}
            </span>
          )
        )}
        <span
          className={cn(
            "shrink-0 font-mono text-xs uppercase",
            STATUS_CLASS[entry.status],
          )}
        >
          {STATUS_LABEL[entry.status]}
        </span>
      </div>
      {!collapsed && (
        <div id={bodyId}>
          <DiffBoundary>
            {entry.change ? (
              <SkillFileDiff
                skillId={skillId}
                older={older}
                newer={newer}
                change={entry.change}
                embedded
                onStats={setStats}
              />
            ) : (
              <SkillTextDiff
                oldContent={older.content}
                newContent={newer.content}
                oldLabel={SKILL_MANIFEST_PATH}
                newLabel={SKILL_MANIFEST_PATH}
                embedded
                onStats={setStats}
              />
            )}
          </DiffBoundary>
        </div>
      )}
    </section>
  );
}

function SkillTreeDiff({
  skillId,
  older,
  newer,
}: {
  skillId: string;
  older: SkillDiffSide;
  newer: SkillDiffSide;
}): JSX.Element {
  const [selectedPath, setSelectedPath] = useState(SKILL_MANIFEST_PATH);
  const oldLabel = older.label;
  const newLabel = newer.label;
  const fileChanges = diffSkillFiles(older.files, newer.files);
  const hasFiles = fileChanges.length > 0;
  const manifestChanged = older.content !== newer.content;
  const changedFiles = fileChanges.filter((c) => c.status !== "unchanged");
  const unchangedCount = fileChanges.length - changedFiles.length;
  const selectedChange = changedFiles.find((c) => c.path === selectedPath);
  // The diff falls back to SKILL.md when the selected file is no longer in
  // the changed list (for example after the compared versions change), so
  // mark the row for what is actually shown.
  const shownPath = selectedChange?.path ?? SKILL_MANIFEST_PATH;

  return (
    <div className="space-y-3">
      <Text small muted mono className="text-xs tracking-wider">
        Diff · {oldLabel} → {newLabel}
      </Text>
      {hasFiles && (
        <div className="space-y-2">
          <ul
            aria-label="Changed files"
            className="divide-border divide-y border"
          >
            <ChangeRow
              path={SKILL_MANIFEST_PATH}
              status={manifestChanged ? "changed" : "unchanged"}
              selected={shownPath === SKILL_MANIFEST_PATH}
              onSelect={() => setSelectedPath(SKILL_MANIFEST_PATH)}
            />
            {changedFiles.map((change) => (
              <ChangeRow
                key={change.path}
                path={change.path}
                status={change.status}
                selected={shownPath === change.path}
                onSelect={() => setSelectedPath(change.path)}
                detail={sizeDetail(change)}
              />
            ))}
          </ul>
          {unchangedCount > 0 && (
            <Text small muted>
              {unchangedCount} unchanged supporting{" "}
              {unchangedCount === 1 ? "file" : "files"} not shown.
            </Text>
          )}
        </div>
      )}
      <DiffBoundary>
        {selectedChange ? (
          <SkillFileDiff
            key={selectedChange.path}
            skillId={skillId}
            older={older}
            newer={newer}
            change={selectedChange}
          />
        ) : (
          <SkillTextDiff
            oldContent={older.content}
            newContent={newer.content}
            oldLabel={
              hasFiles ? `${SKILL_MANIFEST_PATH} @ ${oldLabel}` : oldLabel
            }
            newLabel={
              hasFiles ? `${SKILL_MANIFEST_PATH} @ ${newLabel}` : newLabel
            }
          />
        )}
      </DiffBoundary>
    </div>
  );
}

function sizeDetail(change: SkillFileChange): string {
  if (isMediaTypeOnlyChange(change) && change.before && change.after)
    return `${change.before.contentType} → ${change.after.contentType}`;
  if (change.status === "added" && change.after)
    return formatFileSize(change.after.sizeBytes);
  if (change.status === "removed" && change.before)
    return formatFileSize(change.before.sizeBytes);
  if (change.before && change.after) {
    const size = `${formatFileSize(change.before.sizeBytes)} → ${formatFileSize(change.after.sizeBytes)}`;
    // A media-type change alters how the file is previewed, so show it even
    // when the bytes changed too.
    return change.before.contentType === change.after.contentType
      ? size
      : `${size} · ${change.before.contentType} → ${change.after.contentType}`;
  }
  return "";
}

const UTF8_BOM = [0xef, 0xbb, 0xbf];

function hasUtf8Bom(bytes: Uint8Array): boolean {
  return UTF8_BOM.every((byte, i) => bytes[i] === byte);
}

function ChangeRow({
  path,
  status,
  selected,
  onSelect,
  detail,
}: {
  path: string;
  status: SkillFileChangeStatus;
  selected: boolean;
  onSelect: () => void;
  detail?: string;
}): JSX.Element {
  return (
    <li>
      <button
        type="button"
        aria-current={selected ? "true" : undefined}
        onClick={onSelect}
        className={cn(
          "flex w-full items-center gap-3 px-3 py-1.5 text-left text-sm",
          "hover:bg-muted/60 focus-visible:ring-ring focus-visible:ring-2 focus-visible:outline-none",
          selected && "bg-muted font-medium",
        )}
      >
        <span
          className={cn(
            "w-20 shrink-0 font-mono text-xs uppercase",
            STATUS_CLASS[status],
          )}
        >
          {STATUS_LABEL[status]}
        </span>
        <span className="min-w-0 flex-1 truncate font-mono" title={path}>
          {path}
        </span>
        {isSkillScript(path) && <ScriptLabel />}
        {detail && (
          <span className="text-muted-foreground shrink-0 font-mono text-xs">
            {detail}
          </span>
        )}
      </button>
    </li>
  );
}

function DiffBoundary({ children }: { children: ReactNode }): JSX.Element {
  return (
    <ErrorBoundary
      fallback={
        <Alert variant="warning">
          <AlertDescription>
            Unable to load the diff. Try again.
          </AlertDescription>
        </Alert>
      }
    >
      <Suspense fallback={<div className="h-80 w-full" />}>{children}</Suspense>
    </ErrorBoundary>
  );
}

function useSideFileText(
  skillId: string,
  side: SkillDiffSide,
  file: SkillFileChange["before"],
  enabled: boolean,
) {
  const fetchFile = enabled && !!file;
  const path = file?.path ?? "";
  const { source } = side;
  // Both hooks are always called; only the one for this side's source runs.
  const versionQuery = useSkillVersionFile(
    {
      skillId,
      versionId: source.kind === "version" ? source.versionId : "",
      path,
    },
    undefined,
    {
      enabled: fetchFile && source.kind === "version",
      staleTime: Infinity,
      throwOnError: false,
    },
  );
  const proposalQuery = useSkillChangeRequestFile(
    {
      skillId,
      changeRequestId:
        source.kind === "change-request" ? source.changeRequestId : "",
      path,
    },
    undefined,
    {
      enabled: fetchFile && source.kind === "change-request",
      // A change request can be edited, so its files are not cached forever.
      throwOnError: false,
    },
  );
  const query = source.kind === "version" ? versionQuery : proposalQuery;
  const bytes = query.data ? bytesFromContent(query.data.content) : null;
  const text = bytes ? decodeTextContent(bytes) : null;
  return {
    loading: fetchFile && query.isPending,
    error: query.error,
    // A missing side diffs against an empty file.
    text: file ? text : "",
    // Decoding strips a leading UTF-8 BOM, so record it separately.
    bom: file && bytes ? hasUtf8Bom(bytes) : false,
  };
}

function NoLineDiff({ change }: { change: SkillFileChange }): JSX.Element {
  return (
    <Text small muted>
      {change.path} is not a text file, so there is no line diff. Size:{" "}
      {sizeDetail(change)}.
    </Text>
  );
}

/** Pads a message shown where a diff would be, inside a review card. */
function FileNote({
  embedded,
  children,
}: {
  embedded: boolean;
  children: ReactNode;
}): JSX.Element {
  return embedded ? <div className="p-3">{children}</div> : <>{children}</>;
}

/** A line diff of one supporting file between two versions. */
function SkillFileDiff({
  skillId,
  older,
  newer,
  change,
  embedded = false,
  onStats,
}: {
  skillId: string;
  older: SkillDiffSide;
  newer: SkillDiffSide;
  change: SkillFileChange;
  /** Drawn inside a review card that already names the file. */
  embedded?: boolean;
  onStats?: (stats: SkillDiffStats) => void;
}): JSX.Element {
  // Decide from the metadata whether a line diff is possible, so binaries and
  // large files are never downloaded just to be discarded.
  const typeOnly = isMediaTypeOnlyChange(change);
  const sides = [change.before, change.after].filter((f) => f !== undefined);
  const notText = sides.some((f) => !isLikelyTextFile(f));
  const tooLarge = sides.some((f) => f.sizeBytes > MAX_PREVIEW_BYTES);
  const canDiff = !typeOnly && !notText && !tooLarge;
  const before = useSideFileText(skillId, older, change.before, canDiff);
  const after = useSideFileText(skillId, newer, change.after, canDiff);
  const error = before.error ?? after.error;

  if (typeOnly) {
    return (
      <Text small muted>
        {change.path} has the same content; only its media type changed:{" "}
        {sizeDetail(change)}.
      </Text>
    );
  }
  if (notText) {
    return (
      <FileNote embedded={embedded}>
        <NoLineDiff change={change} />
      </FileNote>
    );
  }
  if (tooLarge) {
    return (
      <FileNote embedded={embedded}>
        <Text small muted>
          {change.path} is too large to diff here. Files over{" "}
          {formatFileSize(MAX_PREVIEW_BYTES)} have no line diff. Size:{" "}
          {sizeDetail(change)}.
        </Text>
      </FileNote>
    );
  }
  if (error) {
    return (
      <FileNote embedded={embedded}>
        <ErrorAlert title="Unable to load this file" error={error} />
      </FileNote>
    );
  }
  if (before.loading || after.loading) {
    return (
      <FileNote embedded={embedded}>
        <SkeletonParagraph lines={8} />
      </FileNote>
    );
  }
  if (before.text === null || after.text === null) {
    return (
      <FileNote embedded={embedded}>
        <NoLineDiff change={change} />
      </FileNote>
    );
  }
  // Only a file present on both sides can gain or lose the mark.
  const bomChange =
    change.before && change.after && before.bom !== after.bom
      ? after.bom
        ? "added"
        : "removed"
      : null;
  return (
    <div className="space-y-2">
      {bomChange && (
        <Text small muted>
          UTF-8 BOM {bomChange}. The line diff does not show the byte-order
          mark.
          {bomChange === "added" &&
            isSkillScript(change.path) &&
            " A script that starts with a BOM may not run directly."}
        </Text>
      )}
      <SkillTextDiff
        oldContent={before.text}
        newContent={after.text}
        // A review card names the file once, so both sides carry the plain path.
        oldLabel={embedded ? change.path : `${change.path} @ ${older.label}`}
        newLabel={embedded ? change.path : `${change.path} @ ${newer.label}`}
        lang={languageForPath(change.path)}
        embedded={embedded}
        onStats={onStats}
      />
    </div>
  );
}
