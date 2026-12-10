import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { CodeBlock } from "./CodeBlock";

afterEach(() => {
  cleanup();
  document.documentElement.classList.remove("dark", "light");
});

it.each(["light", "dark"])(
  "gives plain text a light foreground on the dark surface in %s mode",
  (theme) => {
    document.documentElement.classList.add(theme);
    render(
      <CodeBlock
        value="Paste this prompt"
        label="Grokbot prompt"
        language="text"
      />,
    );

    const block = screen.getByRole("group", { name: "Grokbot prompt" });
    // Plain-text tokens have no syntax color: they must inherit the block's
    // scoped foreground rather than the surrounding page's text color.
    expect(block.classList.contains("text-body")).toBe(true);
    expect(block.style.getPropertyValue("--text-body")).toBe(
      "var(--color-neutral-200)",
    );
    expect(block.style.getPropertyValue("--card")).toBe(
      "var(--color-neutral-900)",
    );
  },
);
