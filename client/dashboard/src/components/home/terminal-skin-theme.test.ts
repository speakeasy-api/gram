// @vitest-environment node
import { describe, expect, it } from "vitest";

import { TERMINAL_SKIN_CSS } from "./terminal-skin-theme";

describe("TERMINAL_SKIN_CSS", () => {
  it("draws no star glyph, which would read as Claude's mark", () => {
    expect(TERMINAL_SKIN_CSS).not.toMatch(/[✻✢✳✶✽]/);
  });

  // :host-context() is unsupported in Safari and Firefox, so a spinner drawn
  // or hidden by the skin would be missing or doubled there.
  it("leaves the working line's spinner to the component", () => {
    expect(TERMINAL_SKIN_CSS).not.toContain(".aui-thinking::before");
    expect(TERMINAL_SKIN_CSS).not.toMatch(/\.aui-thinking >/);
  });

  it("draws no reply bullet on an empty part or the working line", () => {
    expect(TERMINAL_SKIN_CSS).toContain(
      "> :not(.gram-term-tools, .aui-thinking, :empty):first-child::before",
    );
  });
});
