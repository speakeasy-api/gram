import {
  cleanup,
  createEvent,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { resolveSkillFileLink } from "./skill-files";
import { SkillMarkdown } from "./SkillMarkdown";

afterEach(cleanup);

describe("SkillMarkdown", () => {
  it("shows images as links instead of loading them", () => {
    const { container } = render(
      <SkillMarkdown>
        {[
          "Notes",
          "",
          "![Example diagram](https://example.invalid/diagram.png)",
          "",
          "![ref][logo]",
          "",
          "[logo]: https://example.invalid/logo.png",
        ].join("\n")}
      </SkillMarkdown>,
    );
    expect(screen.getByText("Notes")).toBeTruthy();
    expect(container.querySelector("img")).toBeNull();
    expect(
      screen
        .getByRole("link", { name: "Image: Example diagram" })
        .getAttribute("href"),
    ).toBe("https://example.invalid/diagram.png");
    expect(
      screen.getByRole("link", { name: "Image: ref" }).getAttribute("href"),
    ).toBe("https://example.invalid/logo.png");
  });

  it("keeps the destination of an image inside a link", () => {
    const { container } = render(
      <SkillMarkdown>
        {"[![Badge](badge.png)](https://example.invalid/guide)"}
      </SkillMarkdown>,
    );
    const links = screen.getAllByRole("link");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(
      "https://example.invalid/guide",
    );
    expect(links[0]?.textContent).toBe("Image: Badge");
    expect(container.querySelector("img")).toBeNull();
  });

  it("opens relative links to files in the same version", () => {
    const onOpen = vi.fn<(path: string) => void>();
    render(
      <SkillMarkdown
        fileLinks={{
          fromPath: "references/overview.md",
          paths: new Set(["SKILL.md", "references/setup.md"]),
          onOpen,
        }}
      >
        {
          "[Setup](./setup.md#install) [Manifest](../SKILL.md) [Web](https://example.invalid/x) [Missing](./gone.md)"
        }
      </SkillMarkdown>,
    );
    fireEvent.click(screen.getByRole("link", { name: "Setup" }));
    fireEvent.click(screen.getByRole("link", { name: "Manifest" }));
    expect(onOpen.mock.calls).toEqual([["references/setup.md"], ["SKILL.md"]]);

    // External and unknown links stay ordinary anchors.
    const web = screen.getByRole("link", { name: "Web" });
    const external = createEvent.click(web);
    fireEvent(web, external);
    expect(external.defaultPrevented).toBe(false);
    const missing = screen.getByRole("link", { name: "Missing" });
    const unknown = createEvent.click(missing);
    fireEvent(missing, unknown);
    expect(unknown.defaultPrevented).toBe(false);
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("gives file links a dashboard URL and leaves modified clicks to the browser", () => {
    window.history.replaceState(
      null,
      "",
      "/skills/example?skill=example&tab=files",
    );
    const onOpen = vi.fn<(path: string) => void>();
    render(
      <SkillMarkdown
        fileLinks={{
          fromPath: "references/overview.md",
          paths: new Set(["SKILL.md", "references/setup.md"]),
          onOpen,
        }}
      >
        {"[Setup](./setup.md) [Manifest](../SKILL.md)"}
      </SkillMarkdown>,
    );
    const setup = screen.getByRole("link", { name: "Setup" });
    const url = new URL(setup.getAttribute("href") ?? "", window.location.href);
    expect(url.pathname).toBe("/skills/example");
    expect(url.searchParams.get("skill")).toBe("example");
    expect(url.searchParams.get("tab")).toBe("files");
    expect(url.searchParams.get("file")).toBe("references/setup.md");
    const manifest = new URL(
      screen.getByRole("link", { name: "Manifest" }).getAttribute("href") ?? "",
      window.location.href,
    );
    expect(manifest.searchParams.has("file")).toBe(false);

    for (const modifier of [
      { metaKey: true },
      { ctrlKey: true },
      { shiftKey: true },
      { button: 1 },
    ]) {
      const event = createEvent.click(setup, modifier);
      fireEvent(setup, event);
      expect(event.defaultPrevented).toBe(false);
    }
    expect(onOpen).not.toHaveBeenCalled();
    fireEvent.click(setup);
    expect(onOpen).toHaveBeenCalledWith("references/setup.md");
  });
});

describe("resolveSkillFileLink", () => {
  it.each(["refs#draft", "refs?draft", "refs%20draft"])(
    "resolves siblings of %s from its literal path",
    (dir) => {
      const sibling = `${dir}/setup.md`;
      const files = new Set([sibling, "setup.md"]);
      expect(
        resolveSkillFileLink(`${dir}/overview.md`, "./setup.md", files),
      ).toBe(sibling);
    },
  );

  const paths = new Set(["SKILL.md", "references/setup.md", "a b.md"]);

  it.each([
    ["references/overview.md", "setup.md", "references/setup.md"],
    ["references/overview.md", "./setup.md?x=1", "references/setup.md"],
    ["references/overview.md", "../SKILL.md", "SKILL.md"],
    ["SKILL.md", "references/setup.md", "references/setup.md"],
    ["SKILL.md", "a%20b.md", "a b.md"],
    ["SKILL.md", "../SKILL.md", null],
    ["SKILL.md", "%2e%2e/SKILL.md", null],
    ["SKILL.md", ".%2E/SKILL.md", null],
    ["references/overview.md", "%2e%2e/SKILL.md", "SKILL.md"],
    ["references/overview.md", "../../SKILL.md", null],
    ["SKILL.md", "#section", null],
    ["SKILL.md", "/references/setup.md", null],
    ["SKILL.md", "https://example.invalid/SKILL.md", null],
    ["SKILL.md", "mailto:someone@example.invalid", null],
    ["SKILL.md", "missing.md", null],
    // Directory-form links name a folder, not the file of the same name.
    ["references/overview.md", "./setup.md/", null],
    ["references/overview.md", "./setup.md/.", null],
    ["references/overview.md", "./setup.md/%2e", null],
    ["references/overview.md", "../", null],
    ["references/overview.md", "./setup.md/..", null],
    // An encoded slash is part of one segment, not a folder separator.
    ["SKILL.md", "references%2Fsetup.md", null],
    ["SKILL.md", "references%2fsetup.md", null],
  ])("from %s, %s resolves to %s", (from, href, expected) => {
    expect(resolveSkillFileLink(from, href, paths)).toBe(expected);
  });
});
