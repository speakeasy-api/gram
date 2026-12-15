import { cleanup, render, renderHook, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  Link,
  MemoryRouter,
  Route,
  Routes,
  useParams,
  useSearchParams,
} from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  recordVisit,
  recentPageVisit,
  useRecentlyVisited,
} from "@/components/command-palette/recentlyVisited";
import { detectionTargetId, recentVisitHref } from "./detection-link";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

const BASE = "/org/projects/project/shadow-ai/assistants/_";
beforeEach(() => localStorage.clear());
afterEach(cleanup);

function Detail() {
  const [search] = useSearchParams();
  return <output>{detectionTargetId(useParams().targetId!, search)}</output>;
}

describe("recentVisitHref", () => {
  it("deduplicates encoded placeholder aliases without merging dot targets", () => {
    for (const [segment, target] of [
      ["_", ".."],
      ["%5F", ".."],
      ["%5f", ".."],
      ["_", "."],
    ]) {
      const path = BASE.slice(0, -1) + segment;
      recordVisit(
        "user",
        "org",
        "project",
        recentPageVisit(
          "Shadow AI",
          BASE.slice(0, -2),
          path,
          `?targetId=${target}`,
        ),
      );
    }
    const { result } = renderHook(() =>
      useRecentlyVisited("user", "org", "project", true),
    );
    expect(result.current.map(({ label, href }) => ({ label, href }))).toEqual([
      { label: ".", href: `${BASE}?targetId=.` },
      { label: "..", href: `${BASE}?targetId=..` },
    ]);
  });

  it.each(["harnesses", "assistants", "models", "MoDeLs"])(
    "retains only validated target identity for %s details",
    (category) => {
      const path = `/org/projects/project/shadow-ai/${category}/_`;
      expect(
        recentVisitHref(path, "?targetId=%2E%2E&tab=users&token=secret"),
      ).toBe(`${path}?targetId=..`);
    },
  );

  it.each([
    [BASE, "?targetId=other"],
    [BASE, "?targetId="],
    [BASE, "?tab=users"],
    [BASE.replace("/_", "/ordinary"), "?targetId=.."],
    [BASE.replace("assistants", "mcps"), "?targetId=.."],
    [BASE.replace("/shadow-ai", "/other"), "?targetId=.."],
    [`${BASE}/extra`, "?targetId=.."],
    ["/org/projects/project/policies", "?policy=123&targetId=.."],
  ])("strips unrelated or invalid query state from %s", (path, search) => {
    expect(recentVisitHref(path, search)).toBe(path);
    expect(recentPageVisit("Section", path, path, search)).toEqual({
      href: path,
      label: "Section",
    });
  });

  it.each(
    ["_", "%5F", "%5f"].flatMap((segment) =>
      ["_", ".", ".."].map((targetId) => ({ segment, targetId })),
    ),
  )(
    "keeps $segment entries distinct and reopens original target $targetId",
    async ({ segment, targetId }) => {
      const path = BASE.slice(0, -1) + segment;
      for (const target of ["_", ".", "..", "."]) {
        recordVisit(
          "user",
          "org",
          "project",
          recentPageVisit(
            "Shadow AI",
            path.slice(0, path.lastIndexOf("/")),
            path,
            `?targetId=${target}&tab=users`,
          ),
        );
      }
      const { result } = renderHook(() =>
        useRecentlyVisited("user", "org", "project", true),
      );
      expect(
        result.current.map(({ label, href }) => ({ label, href })),
      ).toEqual([
        { label: ".", href: `${BASE}?targetId=.` },
        { label: "..", href: `${BASE}?targetId=..` },
        { label: "_", href: path },
      ]);
      const entry = result.current.find((entry) => entry.label === targetId)!;
      render(
        <MemoryRouter>
          <Routes>
            <Route path="/" element={<Link to={entry.href}>Reopen</Link>} />
            <Route
              path="/org/projects/project/shadow-ai/assistants/:targetId"
              element={<Detail />}
            />
          </Routes>
        </MemoryRouter>,
      );
      await userEvent.click(screen.getByRole("link", { name: "Reopen" }));
      expect(screen.getByRole("status").textContent).toBe(targetId);
    },
  );
});
