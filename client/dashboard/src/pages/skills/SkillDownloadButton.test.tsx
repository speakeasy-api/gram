import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { strFromU8, unzipSync } from "fflate";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SkillDownloadButton } from "./SkillDownloadButton";

function makeVersion(id: string, paths: string[]): SkillVersion {
  return {
    id,
    canonicalSha256: `${id}0000000000`,
    content: `manifest of ${id}`,
    createdAt: new Date("2026-01-02T00:00:00Z"),
    files: paths.map((path) => ({ path })),
  } as unknown as SkillVersion;
}

const current = makeVersion("version_current", ["notes.md"]);
const older = makeVersion("version_older", ["notes.md", "old-only.bin"]);

const testState = vi.hoisted(() => ({
  versionParam: null as string | null,
  pages: undefined as SkillVersion[][] | undefined,
  hasNextPage: false,
  isError: false,
  saveBytes: vi.fn<(name: string, bytes: Uint8Array, type: string) => void>(),
}));

vi.mock("@gram/client/react-query/skillVersions.js", () => ({
  useSkillVersionsInfinite: () => ({
    data: testState.pages && {
      pages: testState.pages.map((versions) => ({ result: { versions } })),
    },
    isPending: !testState.pages,
    isError: testState.isError,
    isFetching: false,
    hasNextPage: testState.hasNextPage,
    fetchNextPage: vi.fn<() => void>(),
  }),
}));
// Each file's bytes name the version and path they were fetched for.
vi.mock("@gram/client/react-query/skillVersionFile.core.js", () => ({
  buildSkillVersionFileQuery: (
    _client: unknown,
    request: { skillId: string; versionId: string; path: string },
  ) => ({
    queryKey: ["skill-version-file", request],
    queryFn: () =>
      Promise.resolve({
        content: new TextEncoder().encode(
          `${request.versionId}:${request.path}`,
        ),
      }),
  }),
}));
vi.mock("nuqs", () => ({
  useQueryState: (name: string) => [
    name === "version" ? testState.versionParam : null,
    vi.fn<() => void>(),
  ],
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
}));
vi.mock("./skill-files", async () => ({
  ...(await vi.importActual<typeof import("./skill-files")>("./skill-files")),
  saveBytes: testState.saveBytes,
}));

function renderButton(): void {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SkillDownloadButton
        skillId="skill_a"
        skillName="example"
        currentVersion={current}
      />
    </QueryClientProvider>,
  );
}

/** Clicks the button and returns the saved archive's files as text. */
async function downloadArchive(): Promise<Record<string, string>> {
  fireEvent.click(screen.getByRole("button", { name: "Download skill" }));
  await waitFor(() => expect(testState.saveBytes).toHaveBeenCalledTimes(1));
  const [name, bytes] = testState.saveBytes.mock.calls[0]!;
  expect(name).toBe("example.zip");
  return Object.fromEntries(
    Object.entries(unzipSync(bytes)).map(([path, content]) => [
      path,
      strFromU8(content),
    ]),
  );
}

beforeEach(() => {
  testState.versionParam = null;
  testState.pages = [[current, older]];
  testState.hasNextPage = false;
  testState.isError = false;
  testState.saveBytes.mockReset();
});
afterEach(cleanup);

describe("SkillDownloadButton", () => {
  it("downloads the older version when the Content tab shows it", async () => {
    testState.versionParam = older.id;
    renderButton();

    expect(await downloadArchive()).toEqual({
      "example/SKILL.md": "manifest of version_older",
      "example/notes.md": "version_older:notes.md",
      "example/old-only.bin": "version_older:old-only.bin",
    });
  });

  it("downloads the current version when no other version is picked", async () => {
    renderButton();

    expect(await downloadArchive()).toEqual({
      "example/SKILL.md": "manifest of version_current",
      "example/notes.md": "version_current:notes.md",
    });
  });

  it("waits while the linked version is still being looked up", () => {
    testState.versionParam = older.id;
    testState.pages = [[current]];
    testState.hasNextPage = true;
    renderButton();

    const button = screen.getByRole("button", { name: "Download skill" });
    expect(button).toHaveProperty("disabled", true);
    fireEvent.click(button);
    expect(testState.saveBytes).not.toHaveBeenCalled();
  });

  it("stays disabled when the lookup of the linked version failed", () => {
    testState.versionParam = older.id;
    testState.pages = [[current]];
    testState.hasNextPage = true;
    testState.isError = true;
    renderButton();

    const button = screen.getByRole("button", { name: "Download skill" });
    expect(button).toHaveProperty("disabled", true);
    fireEvent.click(button);
    expect(testState.saveBytes).not.toHaveBeenCalled();
  });
});
