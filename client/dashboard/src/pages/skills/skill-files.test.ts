// @vitest-environment node
import { strFromU8, strToU8, unzipSync, zipSync } from "fflate";
import { describe, expect, it } from "vitest";
import {
  buildSkillArchive,
  compareSkillPaths,
  countChangedFiles,
  diffSkillFiles,
  isLikelyTextFile,
  isMediaTypeOnlyChange,
  isSkillScript,
  languageForPath,
  loadDraftFileContent,
  loadUploadedFileContents,
  manifestNameFromContent,
  MAX_SKILL_FILE_BYTES,
  MAX_SKILL_FILES,
  parseSkillUpload,
  MAX_SKILL_ZIP_BYTES,
  readSkillFolder,
  readSkillZip,
  readSkillZipFile,
  rootNameWarning,
  skillFileStates,
  type SkillUploadEntry,
  SkillUploadError,
  summarizeFileChanges,
  validateSkillFilePath,
  validateSkillFiles,
} from "./skill-files";

const MANIFEST = "---\nname: pdf-tools\ndescription: Work with PDFs.\n---\n";

function entry(path: string, text = "x"): SkillUploadEntry {
  const content = strToU8(text);
  return { path, content, sizeBytes: content.byteLength };
}

describe("parseSkillUpload", () => {
  it("strips a single wrapping folder and splits out SKILL.md", () => {
    const parsed = parseSkillUpload([
      entry("pdf-tools/SKILL.md", MANIFEST),
      entry("pdf-tools/scripts/extract.py", "print(1)"),
      entry("pdf-tools/references/REFERENCE.md", "# Ref"),
    ]);
    expect(parsed.rootDir).toBe("pdf-tools");
    expect(parsed.manifest).toBe(MANIFEST);
    expect(parsed.files.map((f) => f.path)).toEqual([
      "references/REFERENCE.md",
      "scripts/extract.py",
    ]);
  });

  it("keeps paths as-is when files sit at the top level", () => {
    const parsed = parseSkillUpload([
      entry("SKILL.md", MANIFEST),
      entry("scripts/run.sh"),
    ]);
    expect(parsed.rootDir).toBeNull();
    expect(parsed.files.map((f) => f.path)).toEqual(["scripts/run.sh"]);
  });

  it("drops folder entries and operating system junk", () => {
    const parsed = parseSkillUpload([
      entry("skill/"),
      entry("skill/SKILL.md", MANIFEST),
      entry("skill/.DS_Store"),
      entry("__MACOSX/skill/._SKILL.md"),
      entry("skill/assets/logo.png"),
    ]);
    expect(parsed.rootDir).toBe("skill");
    expect(parsed.files.map((f) => f.path)).toEqual(["assets/logo.png"]);
  });

  it("normalizes Windows separators from zip tools", () => {
    const parsed = parseSkillUpload([
      entry("skill\\SKILL.md", MANIFEST),
      entry("skill\\scripts\\a.ps1"),
    ]);
    expect(parsed.files.map((f) => f.path)).toEqual(["scripts/a.ps1"]);
  });

  it("requires SKILL.md at the top of the skill", () => {
    expect(() =>
      parseSkillUpload([entry("skill/nested/SKILL.md"), entry("other.md")]),
    ).toThrow(SkillUploadError);
    expect(() => parseSkillUpload([])).toThrow("The upload is empty.");
  });

  it("rejects an upload with more than one SKILL.md, in either order", () => {
    const entries = [entry("ſkill.md", "other"), entry("SKILL.md", MANIFEST)];
    for (const ordered of [entries, entries.toReversed()]) {
      expect(() => parseSkillUpload(ordered)).toThrow(
        /multiple SKILL\.md files \(.*ſkill\.md.*\)/,
      );
    }
    expect(() =>
      parseSkillUpload([
        entry("skill/SKILL.md", MANIFEST),
        entry("skill/skill.md", "other"),
      ]),
    ).toThrow(SkillUploadError);
  });

  it("rejects an oversized or non-UTF-8 manifest", () => {
    expect(() =>
      parseSkillUpload([
        { path: "SKILL.md", content: null, sizeBytes: 70_000 },
      ]),
    ).toThrow(/65,536 bytes/);
    expect(() =>
      parseSkillUpload([
        {
          path: "SKILL.md",
          content: new Uint8Array([0xff, 0xfe, 0xfd]),
          sizeBytes: 3,
        },
      ]),
    ).toThrow("SKILL.md is not valid UTF-8.");
  });
});

describe("readSkillZip", () => {
  it("reads entries from a zip archive", () => {
    const zip = zipSync({
      "pdf-tools/SKILL.md": strToU8(MANIFEST),
      "pdf-tools/scripts/extract.py": strToU8("print(1)"),
    });
    const parsed = parseSkillUpload(readSkillZip(zip));
    expect(parsed.rootDir).toBe("pdf-tools");
    expect(parsed.files).toHaveLength(1);
    expect(parsed.files[0]).toMatchObject({
      path: "scripts/extract.py",
      sizeBytes: 8,
    });
  });

  it("does not inflate files over the per-file cap", () => {
    const big = new Uint8Array(MAX_SKILL_FILE_BYTES + 1);
    const zip = zipSync({
      "SKILL.md": strToU8(MANIFEST),
      "assets/big.bin": big,
    });
    const entries = readSkillZip(zip);
    const bigEntry = entries.find((e) => e.path === "assets/big.bin");
    expect(bigEntry?.content).toBeNull();
    expect(bigEntry?.sizeBytes).toBe(MAX_SKILL_FILE_BYTES + 1);
    const parsed = parseSkillUpload(entries);
    expect(validateSkillFiles(parsed.files)).toEqual([
      "assets/big.bin is 5.0 MB. Each file must be 5 MB or smaller.",
    ]);
  });

  it("inflates no supporting files when the set breaks the total limit", () => {
    // Each file is under the per-file cap, but together they exceed 10 MB.
    const chunk = new Uint8Array(4 * 1024 * 1024);
    const zip = zipSync(
      {
        "SKILL.md": strToU8(MANIFEST),
        "assets/a.bin": chunk,
        "assets/b.bin": chunk,
        "assets/c.bin": chunk,
      },
      { level: 0 },
    );
    const entries = readSkillZip(zip);
    expect(entries.find((e) => e.path === "SKILL.md")?.content).not.toBeNull();
    for (const name of ["a", "b", "c"]) {
      const found = entries.find((e) => e.path === `assets/${name}.bin`);
      expect(found?.content).toBeNull();
      expect(found?.sizeBytes).toBe(chunk.byteLength);
    }
    const parsed = parseSkillUpload(entries);
    expect(validateSkillFiles(parsed.files)).toEqual([
      "Supporting files add up to 12 MB. The total must be 10 MB or smaller.",
    ]);
  });

  it("inflates no supporting files when there are too many", () => {
    const files: Record<string, Uint8Array> = {
      "my-skill/SKILL.md": strToU8(MANIFEST),
    };
    for (let i = 0; i <= MAX_SKILL_FILES; i += 1) {
      files[`my-skill/refs/${i}.md`] = strToU8("x");
    }
    const entries = readSkillZip(zipSync(files));
    const parsed = parseSkillUpload(entries);
    expect(parsed.manifest).toBe(MANIFEST);
    expect(parsed.files).toHaveLength(MAX_SKILL_FILES + 1);
    expect(
      parsed.files.every((f) => f.kind === "new" && f.content === null),
    ).toBe(true);
  });

  it("reads deferred entries from the archive once needed", async () => {
    const files: Record<string, Uint8Array> = { "SKILL.md": strToU8(MANIFEST) };
    for (let i = 0; i <= MAX_SKILL_FILES; i += 1) {
      files[`refs/${i}.md`] = strToU8(`ref ${i}`);
    }
    const zip = zipSync(files);
    const archive = {
      size: zip.byteLength,
      arrayBuffer: () => Promise.resolve(zip.slice().buffer),
    };
    const parsed = parseSkillUpload(await readSkillZipFile(archive));
    const ref = parsed.files.find((f) => f.path === "refs/7.md");
    if (ref?.kind !== "new") throw new Error("expected an uploaded file");
    expect(ref.content).toBeNull();
    expect(new TextDecoder().decode(await loadDraftFileContent(ref))).toBe(
      "ref 7",
    );
  });

  it("reads a trimmed archive once for all its deferred entries", async () => {
    const files: Record<string, Uint8Array> = { "SKILL.md": strToU8(MANIFEST) };
    for (let i = 0; i <= MAX_SKILL_FILES; i += 1) {
      files[`refs/${i}.md`] = strToU8(`ref ${i}`);
    }
    const zip = zipSync(files);
    let reads = 0;
    const archive = {
      size: zip.byteLength,
      arrayBuffer: () => {
        reads += 1;
        return Promise.resolve(zip.slice().buffer);
      },
    };
    const parsed = parseSkillUpload(await readSkillZipFile(archive));
    expect(reads).toBe(1);
    const trimmed = parsed.files.filter((f) => f.path !== "refs/100.md");

    const contents = await loadUploadedFileContents(trimmed);
    expect(reads).toBe(2);
    expect(contents.size).toBe(MAX_SKILL_FILES);
    expect(new TextDecoder().decode(contents.get("refs/42.md"))).toBe("ref 42");
    expect(contents.has("refs/100.md")).toBe(false);
  });

  it("never returns empty bytes for an unread file", async () => {
    await expect(
      loadDraftFileContent({
        kind: "new",
        path: "assets/a.bin",
        content: null,
        sizeBytes: 4,
      }),
    ).rejects.toThrow("Unable to read assets/a.bin. Upload the skill again.");
  });

  it("refuses an archive over the size cap without reading it", async () => {
    let read = false;
    const file = {
      size: MAX_SKILL_ZIP_BYTES + 1,
      arrayBuffer: () => {
        read = true;
        return Promise.resolve(new ArrayBuffer(0));
      },
    };
    await expect(readSkillZipFile(file)).rejects.toThrow(SkillUploadError);
    expect(read).toBe(false);
  });

  // fflate cannot write duplicate names, so build two entries whose names
  // have the same length and rewrite the second name to match the first.
  function zipWithDuplicateName(first: string, second: string): Uint8Array {
    const placeholder = first.replace(/.$/, "~");
    const zip = zipSync({
      "SKILL.md": strToU8(MANIFEST),
      [first]: strToU8("small"),
      [placeholder]: new Uint8Array(MAX_SKILL_FILE_BYTES + 1),
    });
    const from = strToU8(placeholder);
    const to = strToU8(second);
    for (let i = 0; i <= zip.length - from.length; i += 1) {
      if (from.every((byte, j) => zip[i + j] === byte)) zip.set(to, i);
    }
    return zip;
  }

  it("rejects a zip with a duplicate entry name", async () => {
    const zip = zipWithDuplicateName("refs/a.md", "refs/a.md");
    expect(() => readSkillZip(zip)).toThrow(
      "The .zip contains refs/a.md more than once.",
    );
    await expect(
      readSkillZipFile({
        size: zip.byteLength,
        arrayBuffer: () => Promise.resolve(zip.slice().buffer),
      }),
    ).rejects.toThrow("The .zip contains refs/a.md more than once.");
  });

  it("treats backslash and slash names as duplicates", () => {
    const zip = zipWithDuplicateName("refs/a.md", "refs\\a.md");
    expect(() => readSkillZip(zip)).toThrow(
      "The .zip contains refs/a.md more than once.",
    );
  });

  it("reports a file that is not a zip", () => {
    expect(() => readSkillZip(strToU8("not a zip"))).toThrow(
      "The selected file is not a valid .zip archive.",
    );
  });
});

describe("readSkillFolder", () => {
  function pickedFile(path: string, size: number, text = "x") {
    const reads: string[] = [];
    const file = {
      name: path.split("/").pop(),
      webkitRelativePath: path,
      size,
      arrayBuffer: () => {
        reads.push(path);
        return Promise.resolve(strToU8(text).slice().buffer);
      },
    } as unknown as File;
    return { file, reads };
  }

  it("reads the manifest and supporting files within the limits", async () => {
    const manifest = pickedFile("my-skill/SKILL.md", MANIFEST.length, MANIFEST);
    const ref = pickedFile("my-skill/refs/a.md", 1);
    const parsed = parseSkillUpload(
      await readSkillFolder([manifest.file, ref.file]),
    );
    expect(parsed.manifest).toBe(MANIFEST);
    expect(ref.reads).toEqual(["my-skill/refs/a.md"]);
  });

  it("reads only the manifest when the folder breaks the total limit", async () => {
    const manifest = pickedFile("my-skill/SKILL.md", MANIFEST.length, MANIFEST);
    const big = [0, 1, 2].map((i) =>
      pickedFile(`my-skill/assets/${i}.bin`, 4 * 1024 * 1024),
    );
    const entries = await readSkillFolder([
      manifest.file,
      ...big.map((b) => b.file),
    ]);
    expect(manifest.reads).toHaveLength(1);
    expect(big.flatMap((b) => b.reads)).toEqual([]);
    expect(validateSkillFiles(parseSkillUpload(entries).files)).toEqual([
      "Supporting files add up to 12 MB. The total must be 10 MB or smaller.",
    ]);
  });
});

describe("validateSkillFilePath", () => {
  it.each([
    ["scripts/run.sh", null],
    ["", "A file path is empty."],
    ["/etc/passwd", "/etc/passwd must be relative to the skill folder."],
    ["a\\b", "a\\b must use forward slashes."],
    ["../up", "../up points outside the skill folder."],
    ["a//b", 'a//b has an empty or "." folder in its path.'],
    ["./a", './a has an empty or "." folder in its path.'],
    ["skill.md", "skill.md is the skill manifest, not a supporting file."],
    ["a\u0001", "a\u0001 contains a control character."],
  ])("%j", (path, expected) => {
    expect(validateSkillFilePath(path)).toBe(expected);
  });

  it("counts path length in UTF-8 bytes", () => {
    const folder = "é".repeat(127);
    expect(validateSkillFilePath(`${folder}/${folder}/é`)).toBeNull();
    expect(validateSkillFilePath(`${folder}/${folder}/éa`)).toMatch(
      /512 bytes/,
    );
  });

  it("refuses names a plugin package cannot carry", () => {
    expect(validateSkillFilePath(".git/config")).toMatch(/reserved Git name/);
    expect(validateSkillFilePath("assets/.GIT")).toMatch(/reserved Git name/);
    expect(validateSkillFilePath(".gitignore")).toBeNull();
    expect(validateSkillFilePath(`a/${"x".repeat(255)}`)).toBeNull();
    expect(validateSkillFilePath(`a/${"é".repeat(128)}`)).toMatch(
      /longer than 255 bytes/,
    );
  });
});

describe("validateSkillFiles", () => {
  it("folds letter case per code point, like the server", () => {
    const files = (paths: string[]) =>
      paths.map((path) => ({ path, sizeBytes: 1 }));
    // Whole-string lowercasing turns a final capital sigma into a final
    // sigma; the server folds it to an ordinary sigma.
    expect(validateSkillFiles(files(["ΟΣ.txt", "ος.txt"]))).toEqual([]);
    expect(validateSkillFiles(files(["A.txt", "a.txt"]))).toEqual([
      "A.txt and a.txt differ only by letter case. Rename one of them.",
    ]);
    // Go maps İ (U+0130) to a plain i; JavaScript expands it to i plus a
    // combining dot.
    expect(validateSkillFiles(files(["İ.txt", "i.txt"]))).toEqual([
      "İ.txt and i.txt differ only by letter case. Rename one of them.",
    ]);
    expect(validateSkillFiles(files(["İ.txt", "i̇.txt"]))).toEqual([]);
  });

  it("accepts a valid set", () => {
    expect(validateSkillFiles([{ path: "a.md", sizeBytes: 10 }])).toEqual([]);
  });

  it("reports a file whose path is another file's folder, in any order", () => {
    const files = ["Scripts", "scripts/run.sh"].map((path) => ({
      path,
      sizeBytes: 1,
    }));
    const expected = [
      "Scripts is a file, so scripts/run.sh cannot be inside it. Rename one of them.",
    ];
    expect(validateSkillFiles(files)).toEqual(expected);
    expect(validateSkillFiles([...files].reverse())).toEqual(expected);
    expect(
      validateSkillFiles([
        { path: "scripts", sizeBytes: 1 },
        { path: "scripts-extra/run.sh", sizeBytes: 1 },
      ]),
    ).toEqual([]);
  });

  it("rejects reserved and invisible paths like the server", () => {
    expect(validateSkillFilePath("SKILL.md/notes.txt")).toContain(
      "reserved for the skill manifest",
    );
    expect(validateSkillFilePath("skill.md/notes.txt")).not.toBeNull();
    expect(validateSkillFilePath("references/SKILL.md/notes.txt")).toBeNull();
    // The server compares with Unicode simple folding, which pairs the long s
    // with "s" and the Kelvin sign with "k".
    expect(validateSkillFilePath("ſkill.md/notes.txt")).not.toBeNull();
    expect(validateSkillFilePath("s\u212Aill.md/notes.txt")).not.toBeNull();
    expect(validateSkillFilePath("ſkill.md")).toContain("skill manifest");
    expect(validateSkillFilePath("references/ſkill.md/notes.txt")).toBeNull();
    expect(validateSkillFilePath("notes‍.txt")).toContain(
      "invisible format character",
    );
    expect(validateSkillFilePath("‮evil.sh")).not.toBeNull();
  });

  it("rejects case-only duplicates", () => {
    expect(
      validateSkillFiles([
        { path: "Ref.md", sizeBytes: 1 },
        { path: "ref.md", sizeBytes: 1 },
      ]),
    ).toEqual([
      "Ref.md and ref.md differ only by letter case. Rename one of them.",
    ]);
  });

  it("enforces the file count and total size caps", () => {
    const many = Array.from({ length: MAX_SKILL_FILES + 1 }, (_, i) => ({
      path: `f${i}.txt`,
      sizeBytes: 1,
    }));
    expect(validateSkillFiles(many)[0]).toMatch(/at most 100 supporting files/);

    const heavy = [0, 1, 2].map((i) => ({
      path: `f${i}.bin`,
      sizeBytes: 4 * 1024 * 1024,
    }));
    expect(validateSkillFiles(heavy)).toEqual([
      "Supporting files add up to 12 MB. The total must be 10 MB or smaller.",
    ]);
  });
});

describe("manifest name", () => {
  it("reads the frontmatter name, unquoting it", () => {
    expect(manifestNameFromContent(MANIFEST)).toBe("pdf-tools");
    expect(manifestNameFromContent('---\nname: "quoted"\n---\n')).toBe(
      "quoted",
    );
    expect(manifestNameFromContent("# no frontmatter")).toBeNull();
    expect(manifestNameFromContent("---\ndescription: x\n---\nname: y")).toBe(
      null,
    );
  });

  it("ignores YAML comments after the name", () => {
    expect(
      manifestNameFromContent("---\nname: pdf-tools # the folder\n---\n"),
    ).toBe("pdf-tools");
    expect(
      manifestNameFromContent("---\nname: 'pdf-tools'  # quoted\n---\n"),
    ).toBe("pdf-tools");
    expect(manifestNameFromContent("---\nname: a#b\n---\n")).toBe("a#b");
    expect(manifestNameFromContent("---\nname: # none\n---\n")).toBeNull();
    expect(
      rootNameWarning("---\nname: pdf-tools # c\n---\n", "pdf-tools"),
    ).toBeNull();
  });

  it("does not warn about a block scalar name it cannot decode", () => {
    const folded =
      "---\nname: >-\n  pdf-tools\ndescription: PDF tools\n---\nInstructions";
    expect(manifestNameFromContent(folded)).toBeNull();
    expect(rootNameWarning(folded, "pdf-tools")).toBeNull();
    expect(rootNameWarning(folded.replace(">-", "|"), "pdf-tools")).toBeNull();
  });

  it("warns only when the folder name differs", () => {
    expect(rootNameWarning(MANIFEST, "pdf-tools")).toBeNull();
    expect(rootNameWarning(MANIFEST, null)).toBeNull();
    expect(rootNameWarning(MANIFEST, "pdf-tools-main")).toContain(
      '"pdf-tools-main"',
    );
  });
});

describe("diffSkillFiles", () => {
  const meta = (path: string, sha256: string) => ({
    path,
    sha256,
    sizeBytes: 1,
    contentType: "text/plain",
  });

  it("classifies files by path and digest", () => {
    const changes = diffSkillFiles(
      [meta("a.md", "1"), meta("b.md", "2"), meta("c.md", "3")],
      [meta("b.md", "2"), meta("c.md", "4"), meta("d.md", "5")],
    );
    expect(changes.map((c) => [c.path, c.status])).toEqual([
      ["a.md", "removed"],
      ["b.md", "unchanged"],
      ["c.md", "changed"],
      ["d.md", "added"],
    ]);
    expect(summarizeFileChanges(changes)).toEqual({
      added: 1,
      removed: 1,
      changed: 1,
    });
  });

  it("counts a media-type change with the same bytes as changed", () => {
    const before = {
      ...meta("asset.bin", "1"),
      contentType: "application/octet-stream",
    };
    const after = { ...before, contentType: "image/png" };
    const [change] = diffSkillFiles([before], [after]);
    expect(change?.status).toBe("changed");
    expect(change && isMediaTypeOnlyChange(change)).toBe(true);
  });
});

describe("file kinds", () => {
  it("detects text files from type or extension", () => {
    expect(isLikelyTextFile({ path: "a.bin", contentType: "text/plain" })).toBe(
      true,
    );
    expect(
      isLikelyTextFile({ path: "a.yaml", contentType: "application/yaml" }),
    ).toBe(true);
    expect(
      isLikelyTextFile({
        path: "run.py",
        contentType: "application/octet-stream",
      }),
    ).toBe(true);
    expect(
      isLikelyTextFile({ path: "logo.png", contentType: "image/png" }),
    ).toBe(false);
  });

  it("maps languages and flags scripts", () => {
    expect(languageForPath("scripts/x.py")).toBe("python");
    expect(languageForPath("LICENSE")).toBe("text");
    expect(isSkillScript("scripts/x.py")).toBe(true);
    expect(isSkillScript("references/scripts.md")).toBe(false);
  });

  it("uses plain text for extensions that are also Object.prototype names", () => {
    expect(languageForPath("notes.constructor")).toBe("text");
    expect(languageForPath("notes.__proto__")).toBe("text");
    expect(languageForPath("notes.unknown")).toBe("text");
  });
});

describe("buildSkillArchive", () => {
  it("packs SKILL.md and every file under one folder named after the skill", () => {
    const archive = unzipSync(
      buildSkillArchive("runbook", "# Runbook", [
        { path: "scripts/run.sh", bytes: strToU8("echo hi") },
      ]),
    );
    expect(Object.keys(archive).sort()).toEqual([
      "runbook/SKILL.md",
      "runbook/scripts/run.sh",
    ]);
    expect(strFromU8(archive["runbook/SKILL.md"]!)).toBe("# Runbook");
    expect(strFromU8(archive["runbook/scripts/run.sh"]!)).toBe("echo hi");
  });

  it("marks scripts executable and other files plain", () => {
    const entries = zipEntryModes(
      buildSkillArchive("runbook", "# Runbook", [
        { path: "scripts/check.py", bytes: strToU8("print('hi')") },
        { path: "tools/setup.sh", bytes: strToU8("echo hi") },
        { path: "references/notes.md", bytes: strToU8("notes") },
      ]),
    );
    // Creator 3 is Unix; extractors ignore the mode for any other creator.
    expect(entries).toEqual({
      "runbook/SKILL.md": { creator: 3, mode: 0o644 },
      "runbook/scripts/check.py": { creator: 3, mode: 0o755 },
      "runbook/tools/setup.sh": { creator: 3, mode: 0o755 },
      "runbook/references/notes.md": { creator: 3, mode: 0o644 },
    });
  });
});

/**
 * Reads each entry's creator system and Unix permission bits from a ZIP's
 * central directory. fflate's unzipSync does not return them.
 */
function zipEntryModes(
  zip: Uint8Array,
): Record<string, { creator: number; mode: number }> {
  const view = new DataView(zip.buffer, zip.byteOffset, zip.byteLength);
  // The end record is the last thing in an archive without a comment.
  const end = zip.byteLength - 22;
  expect(view.getUint32(end, true)).toBe(0x06054b50);
  const count = view.getUint16(end + 10, true);
  let offset = view.getUint32(end + 16, true);
  const entries: Record<string, { creator: number; mode: number }> = {};
  for (let i = 0; i < count; i++) {
    expect(view.getUint32(offset, true)).toBe(0x02014b50);
    const nameLength = view.getUint16(offset + 28, true);
    const name = strFromU8(zip.subarray(offset + 46, offset + 46 + nameLength));
    entries[name] = {
      creator: view.getUint8(offset + 5),
      mode: (view.getUint32(offset + 38, true) >>> 16) & 0o777,
    };
    offset +=
      46 +
      nameLength +
      view.getUint16(offset + 30, true) +
      view.getUint16(offset + 32, true);
  }
  return entries;
}

describe("skillFileStates", () => {
  const meta = (path: string, sha256: string) => ({
    path,
    sha256,
    sizeBytes: 1,
    contentType: "text/plain",
  });

  it("marks added and changed files against the version before", () => {
    const states = skillFileStates(
      {
        content: "# v2",
        files: [meta("a.md", "1"), meta("b.sh", "9"), meta("c.md", "3")],
      },
      { content: "# v1", files: [meta("a.md", "1"), meta("b.sh", "2")] },
    );
    expect([...states]).toEqual([
      ["SKILL.md", "modified"],
      ["b.sh", "modified"],
      ["c.md", "added"],
    ]);
  });
});

describe("countChangedFiles", () => {
  const meta = (path: string, sha256: string) => ({
    path,
    sha256,
    sizeBytes: 1,
    contentType: "text/plain",
  });

  it("counts added, removed and changed files, and SKILL.md when it differs", () => {
    const before = {
      content: "old",
      files: [meta("a.md", "1"), meta("b.sh", "1"), meta("gone.md", "1")],
    };
    const after = {
      content: "new",
      files: [meta("a.md", "1"), meta("b.sh", "2"), meta("c.md", "1")],
    };
    // b.sh changed, gone.md removed, c.md added, and SKILL.md.
    expect(countChangedFiles(before, after)).toBe(4);
    expect(countChangedFiles(before, { ...after, content: "old" })).toBe(3);
  });

  it("is zero when both sides hold the same files", () => {
    const side = { content: "same", files: [meta("a.md", "1")] };
    expect(countChangedFiles(side, { ...side })).toBe(0);
  });
});

describe("compareSkillPaths", () => {
  it("orders paths as the file tree does", () => {
    const paths = [
      "zeta.md",
      "scripts/run.sh",
      "alpha.md",
      "SKILL.md",
      "references/deep/note.md",
      "references/a.md",
    ];
    expect([...paths].sort(compareSkillPaths)).toEqual([
      "SKILL.md",
      "references/deep/note.md",
      "references/a.md",
      "scripts/run.sh",
      "alpha.md",
      "zeta.md",
    ]);
  });
});
