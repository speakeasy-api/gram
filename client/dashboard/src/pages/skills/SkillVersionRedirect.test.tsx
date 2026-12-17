import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import SkillVersionRedirect from "./SkillVersionRedirect";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

afterEach(cleanup);

function Landed(): JSX.Element {
  const location = useLocation();
  return <p>{`${location.pathname}${location.search}`}</p>;
}

function renderAt(path: string): void {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route
          path="/org/projects/project/skills/:skillId/versions"
          element={<SkillVersionRedirect />}
        />
        <Route
          path="/org/projects/project/skills/:skillId/versions/:versionId"
          element={<SkillVersionRedirect />}
        />
        <Route path="*" element={<Landed />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("SkillVersionRedirect", () => {
  it("opens a linked version in the Content tab, where it can be restored", () => {
    renderAt("/org/projects/project/skills/skill_a/versions/version_previous");
    expect(
      screen.getByText(
        "/org/projects/project/skills/skill_a/content?version=version_previous",
      ),
    ).toBeTruthy();
  });

  it("opens the Content tab for the old version list link", () => {
    renderAt("/org/projects/project/skills/skill_a/versions");
    expect(
      screen.getByText("/org/projects/project/skills/skill_a/content"),
    ).toBeTruthy();
  });
});
