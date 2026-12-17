import type { FileTreeSortComparator } from "@pierre/trees";
import { strToU8, unzipSync, zipSync, type Zippable } from "fflate";
import { decodeManifestFile, MAX_SKILL_MANIFEST_BYTES } from "./skill-manifest";

// These limits mirror the server's skilltree package so an upload is rejected
// before it leaves the browser, with the same rules the API would apply.
export const MAX_SKILL_FILES = 100;
export const MAX_SKILL_FILE_BYTES = 5 * 1024 * 1024;
const MAX_SKILL_FILES_TOTAL_BYTES = 10 * 1024 * 1024;
const MAX_SKILL_FILE_PATH_BYTES = 512;
export const SKILL_MANIFEST_PATH = "SKILL.md";

/** A file read from an uploaded folder or zip, before the skill is parsed. */
export type SkillUploadEntry = {
  path: string;
  /**
   * Bytes, or null when they were not read: the file is over the per-file
   * limit, or the whole upload broke the count or total-size limit.
   */
  content: Uint8Array | null;
  /** Reads the bytes from the original source when `content` is null. */
  read?: () => Promise<Uint8Array>;
  sizeBytes: number;
};

/**
 * A supporting file in the dialog: either an uploaded file or a file kept
 * from the base version. An uploaded file's bytes may be unread (null) when
 * the upload was over the limits; `read` loads them once the set fits.
 */
export type DraftSkillFile =
  | {
      kind: "new";
      path: string;
      content: Uint8Array | null;
      read?: () => Promise<Uint8Array>;
      sizeBytes: number;
    }
  | { kind: "existing"; path: string; sizeBytes: number; contentType: string };

export class SkillUploadError extends Error {}

/**
 * Returns the bytes of an uploaded file, reading them from the original
 * source if they were deferred. Throws rather than return empty bytes, so a
 * file is never saved without its contents.
 */
export async function loadDraftFileContent(
  file: Extract<DraftSkillFile, { kind: "new" }>,
): Promise<Uint8Array> {
  if (file.content) return file.content;
  const bytes = file.read ? await file.read() : null;
  if (!bytes || bytes.byteLength !== file.sizeBytes) {
    throw new SkillUploadError(
      `Unable to read ${file.path}. Upload the skill again.`,
    );
  }
  return bytes;
}

/**
 * Returns the bytes of every uploaded file in files, keyed by path. Deferred
 * files are read together, so the entries of one trimmed .zip share a single
 * read and inflate of the archive rather than one per file.
 */
export async function loadUploadedFileContents(
  files: ReadonlyArray<DraftSkillFile>,
): Promise<Map<string, Uint8Array>> {
  const uploaded = files.filter(
    (file): file is Extract<DraftSkillFile, { kind: "new" }> =>
      file.kind === "new",
  );
  const contents = await Promise.all(
    uploaded.map(
      async (file) => [file.path, await loadDraftFileContent(file)] as const,
    ),
  );
  return new Map(contents);
}

export type ParsedSkillUpload = {
  manifest: string;
  files: DraftSkillFile[];
  /** The single top-level folder the upload was wrapped in, if any. */
  rootDir: string | null;
};

/** Metadata the dashboard needs to compare or list files. */
export type SkillFileMeta = {
  path: string;
  sha256: string;
  sizeBytes: number;
  contentType: string;
};

const encoder = new TextEncoder();

function byteLength(value: string): number {
  return encoder.encode(value).byteLength;
}

// Files operating systems add to folders and archives. They are never part of
// a skill, so they are dropped rather than reported.
function isSystemJunk(path: string): boolean {
  const segments = path.split("/");
  const base = segments[segments.length - 1] ?? "";
  return (
    segments[0] === "__MACOSX" ||
    base === ".DS_Store" ||
    base === "Thumbs.db" ||
    base === "desktop.ini"
  );
}

/**
 * Compares a path to SKILL.md the way the server's strings.EqualFold does.
 * Simple case folding also matches the long s (ſ) to "s", which lowercasing
 * leaves alone; the Kelvin sign (K) already lowercases to "k". No other letter
 * of SKILL.md has a fold partner outside ASCII.
 */
function isManifestPath(path: string): boolean {
  return (
    path.toLowerCase().replace(/ſ/g, "s") === SKILL_MANIFEST_PATH.toLowerCase()
  );
}

/**
 * Normalizes separators, drops folders and system files, and strips a single
 * wrapping folder. Each entry keeps the path it was read under in `source`.
 */
function normalizeUploadEntries<T extends { path: string }>(
  rawEntries: ReadonlyArray<T>,
): { entries: Array<T & { source: string }>; rootDir: string | null } {
  const entries = rawEntries
    .map((entry) => ({
      ...entry,
      source: entry.path,
      path: entry.path.replace(/\\/g, "/"),
    }))
    .filter((entry) => entry.path !== "" && !entry.path.endsWith("/"))
    .filter((entry) => !isSystemJunk(entry.path));

  let rootDir: string | null = null;
  const firstSegments = new Set(entries.map((e) => e.path.split("/")[0]));
  const allNested = entries.every((e) => e.path.includes("/"));
  if (entries.length > 0 && firstSegments.size === 1 && allNested) {
    rootDir = [...firstSegments][0] ?? null;
  }
  return {
    entries: entries.map((entry) => ({
      ...entry,
      path: rootDir ? entry.path.slice(rootDir.length + 1) : entry.path,
    })),
    rootDir,
  };
}

/**
 * Picks which entries of a folder or zip to read, from their sizes alone, so
 * an upload that breaks the count or size limits never has its bytes loaded.
 * SKILL.md is read whenever it fits. Supporting files are read only when the
 * whole set is within the limits; otherwise validation rejects the upload
 * from the sizes alone. Returns the original paths to read.
 */
function selectEntriesToRead(
  listing: ReadonlyArray<{ path: string; sizeBytes: number }>,
): Set<string> {
  const { entries } = normalizeUploadEntries(listing);
  const toRead = new Set<string>();
  const supporting: typeof entries = [];
  for (const entry of entries) {
    if (isManifestPath(entry.path)) {
      if (entry.sizeBytes <= MAX_SKILL_MANIFEST_BYTES) toRead.add(entry.source);
    } else {
      supporting.push(entry);
    }
  }
  const total = supporting.reduce((sum, entry) => sum + entry.sizeBytes, 0);
  if (
    supporting.length > MAX_SKILL_FILES ||
    total > MAX_SKILL_FILES_TOTAL_BYTES
  ) {
    return toRead;
  }
  for (const entry of supporting) {
    if (entry.sizeBytes <= MAX_SKILL_FILE_BYTES) toRead.add(entry.source);
  }
  return toRead;
}

/**
 * Turns the raw entries of a folder or zip into a SKILL.md plus supporting
 * files. A single wrapping folder is stripped, so `my-skill/SKILL.md` and
 * `SKILL.md` both work. Throws SkillUploadError when there is no manifest.
 */
export function parseSkillUpload(
  rawEntries: SkillUploadEntry[],
): ParsedSkillUpload {
  const { entries: relative, rootDir } = normalizeUploadEntries(rawEntries);

  if (relative.length === 0) {
    throw new SkillUploadError("The upload is empty.");
  }

  const manifestEntries = relative.filter((entry) =>
    isManifestPath(entry.path),
  );
  const manifestEntry = manifestEntries[0];
  if (!manifestEntry) {
    throw new SkillUploadError(
      "No SKILL.md found at the top of the upload. A skill folder must contain SKILL.md.",
    );
  }
  // Names that differ only by letter case all count as SKILL.md. Picking one
  // would depend on the order the files arrive in, so the upload is refused.
  if (manifestEntries.length > 1) {
    throw new SkillUploadError(
      `The upload has multiple SKILL.md files (${manifestEntries.map((entry) => entry.path).join(", ")}). Keep one and upload again.`,
    );
  }
  if (
    manifestEntry.content === null ||
    manifestEntry.sizeBytes > MAX_SKILL_MANIFEST_BYTES
  ) {
    throw new SkillUploadError(
      `SKILL.md must be 65,536 bytes or fewer (currently ${manifestEntry.sizeBytes.toLocaleString()} bytes).`,
    );
  }
  let manifest: string;
  try {
    manifest = decodeManifestFile(manifestEntry.content.slice().buffer);
  } catch {
    throw new SkillUploadError("SKILL.md is not valid UTF-8.");
  }

  const files: DraftSkillFile[] = relative
    .filter((entry) => entry !== manifestEntry)
    .map((entry) => ({
      kind: "new" as const,
      path: entry.path,
      // Unread files keep their size so validation can name them, and a way
      // to read them later once the set fits the limits.
      content: entry.content,
      read: entry.read,
      sizeBytes: entry.sizeBytes,
    }))
    .sort((a, b) => compareStrings(a.path, b.path));

  return { manifest, files, rootDir };
}

function compareStrings(a: string, b: string): number {
  if (a < b) return -1;
  if (a > b) return 1;
  return 0;
}

/** Mirrors skilltree.ValidatePath. Returns a message, or null when valid. */
export function validateSkillFilePath(path: string): string | null {
  if (path === "") return "A file path is empty.";
  if (byteLength(path) > MAX_SKILL_FILE_PATH_BYTES)
    return `${path} has a path longer than ${MAX_SKILL_FILE_PATH_BYTES} bytes.`;
  if (path.startsWith("/"))
    return `${path} must be relative to the skill folder.`;
  if (path.includes("\\")) return `${path} must use forward slashes.`;
  // Control characters are never valid in a path.
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(path))
    return `${path} contains a control character.`;
  // Unicode format characters (category Cf), such as zero-width joiners and
  // bidirectional overrides, hide what a path really says.
  if (/\p{Cf}/u.test(path))
    return `${path} contains an invisible format character.`;
  const segments = path.split("/");
  if (segments.some((s) => s === ".."))
    return `${path} points outside the skill folder.`;
  if (segments.some((s) => s === "" || s === "."))
    return `${path} has an empty or "." folder in its path.`;
  if (isManifestPath(path))
    return `${path} is the skill manifest, not a supporting file.`;
  if (isManifestPath(segments[0] ?? ""))
    return `${path} is inside a folder named ${SKILL_MANIFEST_PATH}, which is reserved for the skill manifest.`;
  // Plugin packages ship skills through Git and as extracted archives.
  if (segments.some((s) => s.toLowerCase() === ".git"))
    return `${path} uses the reserved Git name .git, which a plugin package cannot contain.`;
  if (segments.some((s) => byteLength(s) > MAX_SKILL_FILE_PATH_COMPONENT_BYTES))
    return `${path} has a folder or file name longer than ${MAX_SKILL_FILE_PATH_COMPONENT_BYTES} bytes.`;
  return null;
}

/** The longest file or folder name common filesystems such as ext4 hold. */
const MAX_SKILL_FILE_PATH_COMPONENT_BYTES = 255;

/**
 * Mirrors skilltree's path conflict check: a file cannot share a path, letter
 * case aside, with a folder that holds other files.
 */
function pathConflictErrors(seen: ReadonlyMap<string, string>): string[] {
  const errors: string[] = [];
  for (const [folded, original] of seen) {
    for (
      let i = folded.indexOf("/");
      i !== -1;
      i = folded.indexOf("/", i + 1)
    ) {
      const file = seen.get(folded.slice(0, i));
      if (file !== undefined) {
        errors.push(
          `${file} is a file, so ${original} cannot be inside it. Rename one of them.`,
        );
      }
    }
  }
  return errors;
}

export function formatFileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KB", "MB", "GB"];
  let value = bytes / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value.toFixed(value >= 10 ? 0 : 1)} ${units[unit]}`;
}

/**
 * Folds a path the way the server compares paths (Go's strings.ToLower):
 * each code point on its own, with Unicode's simple lowercase mapping.
 * Lowercasing the whole string would apply context rules such as the final
 * sigma, so ΟΣ.txt and ος.txt, distinct on the server, would read as
 * duplicates. U+0130 (İ) is the one code point whose JavaScript lowercase
 * expands (to i plus a combining dot); its simple mapping is a plain i.
 */
function foldSkillFilePath(path: string): string {
  return Array.from(path, (char) =>
    char === "İ" ? "i" : char.toLowerCase(),
  ).join("");
}

/**
 * Mirrors skilltree.Validate: file count, path rules, case-only duplicates,
 * per-file size, and total size. Returns every problem found.
 */
export function validateSkillFiles(
  files: ReadonlyArray<{ path: string; sizeBytes: number }>,
): string[] {
  const errors: string[] = [];
  if (files.length > MAX_SKILL_FILES) {
    errors.push(
      `A skill can have at most ${MAX_SKILL_FILES} supporting files (this one has ${files.length}).`,
    );
  }
  const seen = new Map<string, string>();
  let total = 0;
  for (const file of files) {
    const pathError = validateSkillFilePath(file.path);
    if (pathError) errors.push(pathError);
    const folded = foldSkillFilePath(file.path);
    const previous = seen.get(folded);
    if (previous !== undefined) {
      errors.push(
        `${previous} and ${file.path} differ only by letter case. Rename one of them.`,
      );
    } else {
      seen.set(folded, file.path);
    }
    if (file.sizeBytes > MAX_SKILL_FILE_BYTES) {
      errors.push(
        `${file.path} is ${formatFileSize(file.sizeBytes)}. Each file must be 5 MB or smaller.`,
      );
    }
    total += file.sizeBytes;
  }
  errors.push(...pathConflictErrors(seen));
  if (total > MAX_SKILL_FILES_TOTAL_BYTES) {
    errors.push(
      `Supporting files add up to ${formatFileSize(total)}. The total must be 10 MB or smaller.`,
    );
  }
  return errors;
}

/** Reads the `name` field from SKILL.md frontmatter, if present. */
export function manifestNameFromContent(content: string): string | null {
  const normalized = content.replace(/^﻿/, "").replace(/\r\n?/g, "\n");
  const lines = normalized.split("\n");
  if (lines[0]?.trimEnd() !== "---") return null;
  for (let i = 1; i < lines.length; i += 1) {
    const line = lines[i] ?? "";
    if (line.trimEnd() === "---") return null;
    const match = /^name:\s*(.*?)\s*$/.exec(line);
    if (match) {
      const value = match[1] ?? "";
      // A block scalar ("|" or ">") holds the name on the lines below it,
      // which this reader does not decode. A plain name cannot start with
      // either indicator, so report no name instead of the indicator itself.
      if (/^[|>]/.test(value)) return null;
      // A quoted scalar may be followed by a comment; a plain scalar ends
      // where a comment (" #") begins.
      const quoted = /^(["'])(.*?)\1(?:\s+#.*)?$/.exec(value);
      const name = quoted
        ? (quoted[2] ?? "")
        : value.replace(/(?:^|\s+)#.*$/, "").trim();
      return name === "" ? null : name;
    }
  }
  return null;
}

/**
 * The Agent Skills spec requires a skill's name to match its folder name.
 * Returns a warning when an uploaded folder's name disagrees with SKILL.md.
 */
export function rootNameWarning(
  manifest: string,
  rootDir: string | null,
): string | null {
  if (!rootDir) return null;
  const name = manifestNameFromContent(manifest);
  if (!name || name === rootDir) return null;
  return `The skill is named "${name}" but its folder is "${rootDir}". The Agent Skills spec expects them to match.`;
}

/**
 * The largest .zip the dashboard will open. A valid skill holds at most about
 * 10 MB of files, so this leaves room for archive overhead and system files
 * while refusing to load an arbitrarily large archive into memory.
 */
export const MAX_SKILL_ZIP_BYTES = 32 * 1024 * 1024;

/**
 * Reads an uploaded .zip into entries. The archive is listed first and only
 * the entries selectEntriesToRead allows are inflated, so an oversized upload
 * or a zip bomb cannot exhaust memory before validation rejects it.
 */
export function readSkillZip(bytes: Uint8Array): SkillUploadEntry[] {
  const sizes = new Map<string, number>();
  const normalizedNames = new Set<string>();
  let unzipped: Record<string, Uint8Array>;
  try {
    unzipSync(bytes, {
      filter: (file) => {
        // Entries are looked up by name, so a repeated name could swap in a
        // different (possibly oversized) entry. Reject the archive instead.
        const normalized = file.name.replace(/\\/g, "/");
        if (!normalized.endsWith("/")) {
          if (normalizedNames.has(normalized)) {
            throw new SkillUploadError(
              `The .zip contains ${normalized} more than once.`,
            );
          }
          normalizedNames.add(normalized);
        }
        sizes.set(file.name, file.originalSize);
        return false;
      },
    });
    const toRead = selectEntriesToRead(
      [...sizes].map(([path, sizeBytes]) => ({ path, sizeBytes })),
    );
    unzipped = unzipSync(bytes, {
      filter: (file) =>
        toRead.has(file.name) && file.originalSize <= MAX_SKILL_FILE_BYTES,
    });
  } catch (error) {
    if (error instanceof SkillUploadError) throw error;
    throw new SkillUploadError(
      "The selected file is not a valid .zip archive.",
    );
  }
  return [...sizes.entries()].map(([path, sizeBytes]) => ({
    path,
    content: unzipped[path] ?? null,
    sizeBytes,
  }));
}

/** Reads a picked .zip file, refusing archives over MAX_SKILL_ZIP_BYTES. */
export async function readSkillZipFile(
  file: Pick<Blob, "size" | "arrayBuffer">,
): Promise<SkillUploadEntry[]> {
  if (file.size > MAX_SKILL_ZIP_BYTES) {
    throw new SkillUploadError(
      `The .zip is ${formatFileSize(file.size)}. Archives must be ${formatFileSize(MAX_SKILL_ZIP_BYTES)} or smaller.`,
    );
  }
  const entries = readSkillZip(new Uint8Array(await file.arrayBuffer()));
  // Entries left unread can be inflated later from the archive, so removing
  // files until the set fits never loses their bytes.
  const readEntry = zipEntryReader(file);
  return entries.map((entry) =>
    entry.content === null && entry.sizeBytes <= MAX_SKILL_FILE_BYTES
      ? { ...entry, read: () => readEntry(entry.path) }
      : entry,
  );
}

type ZipEntryWaiter = {
  resolve: (bytes: Uint8Array) => void;
  reject: (error: unknown) => void;
};

/**
 * Returns a reader for deferred entries of one archive. Reads requested in
 * the same tick are inflated together in one pass over the archive, so a
 * save that needs many deferred entries reads the archive once.
 */
function zipEntryReader(
  file: Pick<Blob, "arrayBuffer">,
): (name: string) => Promise<Uint8Array> {
  let pending: Map<string, ZipEntryWaiter[]> | null = null;

  const inflate = async (batch: Map<string, ZipEntryWaiter[]>) => {
    let unzipped: Record<string, Uint8Array>;
    try {
      unzipped = unzipSync(new Uint8Array(await file.arrayBuffer()), {
        filter: (entry) =>
          batch.has(entry.name) && entry.originalSize <= MAX_SKILL_FILE_BYTES,
      });
    } catch (error) {
      for (const waiters of batch.values()) {
        for (const waiter of waiters) waiter.reject(error);
      }
      return;
    }
    for (const [name, waiters] of batch) {
      const bytes = unzipped[name];
      for (const waiter of waiters) {
        if (bytes) waiter.resolve(bytes);
        else waiter.reject(new SkillUploadError(`Unable to read ${name}.`));
      }
    }
  };

  return (name) =>
    new Promise<Uint8Array>((resolve, reject) => {
      if (pending === null) {
        const batch = new Map<string, ZipEntryWaiter[]>();
        pending = batch;
        queueMicrotask(() => {
          pending = null;
          void inflate(batch);
        });
      }
      const waiters = pending.get(name) ?? [];
      waiters.push({ resolve, reject });
      pending.set(name, waiters);
    });
}

/**
 * Reads the files picked through a folder input. Sizes are known before any
 * bytes are read, so only the files selectEntriesToRead allows are loaded.
 */
export async function readSkillFolder(
  files: ArrayLike<File>,
): Promise<SkillUploadEntry[]> {
  const picked = Array.from(files).map((file) => ({
    file,
    path: file.webkitRelativePath || file.name,
    sizeBytes: file.size,
  }));
  const toRead = selectEntriesToRead(picked);
  return Promise.all(
    picked.map(async ({ file, path, sizeBytes }) => ({
      path,
      content: toRead.has(path)
        ? new Uint8Array(await file.arrayBuffer())
        : null,
      read: async () => new Uint8Array(await file.arrayBuffer()),
      sizeBytes,
    })),
  );
}

export type SkillFileChangeStatus =
  | "added"
  | "removed"
  | "changed"
  | "unchanged";

export type SkillFileChange = {
  path: string;
  status: SkillFileChangeStatus;
  before?: SkillFileMeta;
  after?: SkillFileMeta;
};

/**
 * Compares two versions' supporting files by path, SHA-256 and declared media
 * type. A media-type change alone counts as a change: it decides how the file
 * is previewed and served.
 */
export function diffSkillFiles(
  before: ReadonlyArray<SkillFileMeta>,
  after: ReadonlyArray<SkillFileMeta>,
): SkillFileChange[] {
  const beforeByPath = new Map(before.map((f) => [f.path, f]));
  const afterByPath = new Map(after.map((f) => [f.path, f]));
  const paths = [...new Set([...beforeByPath.keys(), ...afterByPath.keys()])];
  return paths.sort(compareStrings).map((path) => {
    const b = beforeByPath.get(path);
    const a = afterByPath.get(path);
    let status: SkillFileChangeStatus = "unchanged";
    if (!b) status = "added";
    else if (!a) status = "removed";
    else if (b.sha256 !== a.sha256 || b.contentType !== a.contentType)
      status = "changed";
    return { path, status, before: b, after: a };
  });
}

/** Whether a changed file kept its bytes and changed only its media type. */
export function isMediaTypeOnlyChange(change: SkillFileChange): boolean {
  return (
    change.status === "changed" &&
    !!change.before &&
    !!change.after &&
    change.before.sha256 === change.after.sha256
  );
}

export function summarizeFileChanges(changes: SkillFileChange[]): {
  added: number;
  removed: number;
  changed: number;
} {
  return {
    added: changes.filter((c) => c.status === "added").length,
    removed: changes.filter((c) => c.status === "removed").length,
    changed: changes.filter((c) => c.status === "changed").length,
  };
}

/**
 * The spec reserves scripts/ for code agents can run. The dashboard marks those
 * files so reviewers know to read them before distributing a skill.
 */
export function isSkillScript(path: string): boolean {
  return path.startsWith("scripts/");
}

const TEXT_EXTENSIONS = new Set([
  "md",
  "markdown",
  "txt",
  "py",
  "sh",
  "bash",
  "zsh",
  "js",
  "mjs",
  "cjs",
  "ts",
  "tsx",
  "jsx",
  "json",
  "yaml",
  "yml",
  "toml",
  "ini",
  "cfg",
  "csv",
  "tsv",
  "xml",
  "html",
  "css",
  "sql",
  "rb",
  "go",
  "rs",
  "java",
  "kt",
  "swift",
  "c",
  "h",
  "cpp",
  "ps1",
  "env",
  "svg",
]);

function extension(path: string): string {
  const base = path.split("/").pop() ?? "";
  const dot = base.lastIndexOf(".");
  return dot > 0 ? base.slice(dot + 1).toLowerCase() : "";
}

/** Whether a file is likely text, from its media type or extension. */
export function isLikelyTextFile(file: {
  path: string;
  contentType: string;
}): boolean {
  const type = file.contentType.toLowerCase();
  if (type.startsWith("text/")) return true;
  if (
    /^application\/(json|yaml|x-yaml|xml|javascript|toml|x-sh|x-python)\b/.test(
      type,
    ) ||
    /\+(json|xml)\b/.test(type)
  ) {
    return true;
  }
  return TEXT_EXTENSIONS.has(extension(file.path));
}

/** A short label for a media type, without parameters such as charset. */
export function describeContentType(contentType: string): string {
  return contentType.split(";")[0]?.trim() || "unknown type";
}

export function isMarkdownFile(path: string): boolean {
  const ext = extension(path);
  return ext === "md" || ext === "markdown";
}

/** Decodes bytes as UTF-8, or returns null when they are not valid text. */
export function decodeTextContent(bytes: Uint8Array): string | null {
  try {
    const text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
    // NUL bytes mean a binary file that happens to decode.
    return text.includes("\u0000") ? null : text;
  } catch {
    return null;
  }
}

const LANGUAGES: Record<string, string> = {
  md: "markdown",
  markdown: "markdown",
  py: "python",
  sh: "bash",
  bash: "bash",
  zsh: "bash",
  js: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  jsx: "jsx",
  ts: "typescript",
  tsx: "tsx",
  json: "json",
  yaml: "yaml",
  yml: "yaml",
  toml: "toml",
  xml: "xml",
  svg: "xml",
  html: "html",
  css: "css",
  sql: "sql",
  rb: "ruby",
  go: "go",
  rs: "rust",
  java: "java",
  kt: "kotlin",
  swift: "swift",
  c: "c",
  h: "c",
  cpp: "cpp",
  ps1: "powershell",
  csv: "csv",
  ini: "ini",
};

/** The syntax highlighting language for a file path. */
export function languageForPath(path: string): string {
  // Own keys only: an extension such as "constructor" would otherwise read a
  // value inherited from Object.prototype.
  const ext = extension(path);
  return (Object.hasOwn(LANGUAGES, ext) ? LANGUAGES[ext] : undefined) ?? "text";
}

export function bytesFromContent(content: Uint8Array | string): Uint8Array {
  if (typeof content !== "string") return content;
  const binary = atob(content);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

/**
 * Resolves a relative Markdown link written in `fromPath` to a file in the
 * same skill version. Returns null for external links, absolute paths,
 * same-document anchors, links that leave the skill folder, and paths that are
 * not in `paths`.
 */
export function resolveSkillFileLink(
  fromPath: string,
  href: string,
  paths: ReadonlySet<string>,
): string | null {
  if (
    href === "" ||
    href.startsWith("#") ||
    href.startsWith("/") ||
    /^[a-z][a-z0-9+.-]*:/i.test(href)
  ) {
    return null;
  }
  const target = href.split(/[?#]/)[0] ?? "";
  if (target === "") return null;
  // Resolve segment by segment against the literal stored path. Each link
  // segment is percent-decoded before dot segments are recognized, so an
  // encoded "%2e%2e" climbs like "..", and a link that climbs above the
  // skill root is left unresolved rather than clamped onto a root file.
  const resolved = fromPath.split("/").slice(0, -1);
  const raws = target.split("/");
  for (const [index, raw] of raws.entries()) {
    let segment: string;
    try {
      segment = decodeURIComponent(raw);
    } catch {
      return null;
    }
    // An encoded slash ("%2F") belongs to one link segment. Decoded, it would
    // read as a folder separator and point the link at a different file.
    if (segment.includes("/")) return null;
    // A link ending in "/", "/." or "/.." names a directory, never a file, so
    // it is left as an ordinary link rather than rewritten to a file whose
    // name happens to match the preceding segment.
    const last = index === raws.length - 1;
    if (last && (segment === "" || segment === "." || segment === ".."))
      return null;
    if (segment === "" || segment === ".") continue;
    if (segment === "..") {
      if (resolved.length === 0) return null;
      resolved.pop();
      continue;
    }
    resolved.push(segment);
  }
  const path = resolved.join("/");
  return paths.has(path) ? path : null;
}

export const SKILL_SCRIPT_HINT =
  "Agents can run files in scripts/. Review them before distributing this skill.";

/** Tree input: SKILL.md plus every supporting file path. */
export function skillTreePaths(files: readonly { path: string }[]): string[] {
  return [SKILL_MANIFEST_PATH, ...files.map((file) => file.path)];
}

/**
 * Orders the tree: SKILL.md first, then folders before files, then by name.
 * It compares the first segment where two paths differ, so it holds for
 * entries at any depth.
 */
export const compareSkillTreeEntries: FileTreeSortComparator = (a, b) => {
  if (a.path === b.path) return 0;
  if (a.path === SKILL_MANIFEST_PATH) return -1;
  if (b.path === SKILL_MANIFEST_PATH) return 1;
  const shared = Math.min(a.segments.length, b.segments.length);
  for (let i = 0; i < shared; i++) {
    const left = a.segments[i]!;
    const right = b.segments[i]!;
    if (left === right) continue;
    const leftIsDir = i < a.segments.length - 1 || a.isDirectory;
    const rightIsDir = i < b.segments.length - 1 || b.isDirectory;
    if (leftIsDir !== rightIsDir) return leftIsDir ? -1 : 1;
    return left < right ? -1 : 1;
  }
  return a.segments.length - b.segments.length;
};

/** How many files, SKILL.md included, differ between two sides of a skill. */
export function countChangedFiles(
  before: { content: string; files: ReadonlyArray<SkillFileMeta> },
  after: { content: string; files: ReadonlyArray<SkillFileMeta> },
): number {
  const supporting = diffSkillFiles(before.files, after.files).filter(
    (change) => change.status !== "unchanged",
  ).length;
  return supporting + (before.content === after.content ? 0 : 1);
}

/** Orders file paths the way the file tree lists them. */
export function compareSkillPaths(a: string, b: string): number {
  const entry = (path: string) => {
    const segments = path.split("/");
    return {
      path,
      segments,
      basename: segments[segments.length - 1] ?? path,
      depth: segments.length - 1,
      isDirectory: false,
    };
  };
  return compareSkillTreeEntries(entry(a), entry(b));
}

/**
 * Packs a skill version as a ZIP holding one folder named after the skill:
 * SKILL.md plus every supporting file at its own path.
 */
export function buildSkillArchive(
  skillName: string,
  manifest: string,
  files: readonly { path: string; bytes: Uint8Array }[],
): Uint8Array {
  const entries: Zippable = {
    [`${skillName}/${SKILL_MANIFEST_PATH}`]: [
      strToU8(manifest),
      unixFileMode(0o644),
    ],
  };
  for (const file of files) {
    // Same rule as IsExecutable in the server's internal/agentskills package:
    // a script must still run after the archive is unpacked.
    const executable = isSkillScript(file.path) || file.path.endsWith(".sh");
    entries[`${skillName}/${file.path}`] = [
      file.bytes,
      unixFileMode(executable ? 0o755 : 0o644),
    ];
  }
  return zipSync(entries);
}

/** ZIP attributes that give a regular file a Unix permission mode. */
function unixFileMode(mode: number): { os: number; attrs: number } {
  // os 3 is Unix. The mode sits in the high 16 bits; 0o100000 marks a regular
  // file. `>>> 0` keeps the shifted value unsigned.
  return { os: 3, attrs: ((0o100000 | mode) << 16) >>> 0 };
}

/** Saves bytes to the user's computer under the given file name. */
export function saveBytes(
  name: string,
  bytes: Uint8Array,
  contentType: string,
): void {
  const url = URL.createObjectURL(
    new Blob([bytes.slice().buffer], { type: contentType }),
  );
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
  URL.revokeObjectURL(url);
}

/** How a change touches a file, shown as a mark on it in the file tree. */
export type SkillFileState = "added" | "modified" | "deleted";

/**
 * How each file of a version differs from the version before it, for the
 * state marks in the file tree. Unchanged files are left out, and so are
 * removed files: the tree lists only what the version holds.
 */
export function skillFileStates(
  version: { content: string; files: ReadonlyArray<SkillFileMeta> },
  previous: { content: string; files: ReadonlyArray<SkillFileMeta> },
): Map<string, SkillFileState> {
  const states = new Map<string, SkillFileState>();
  if (version.content !== previous.content) {
    states.set(SKILL_MANIFEST_PATH, "modified");
  }
  for (const change of diffSkillFiles(previous.files, version.files)) {
    if (change.status === "added") states.set(change.path, "added");
    if (change.status === "changed") states.set(change.path, "modified");
  }
  return states;
}
