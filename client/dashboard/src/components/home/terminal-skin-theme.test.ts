// @vitest-environment node
import { describe, expect, it } from "vitest";

import { TERMINAL_SKIN_CSS } from "./terminal-skin-theme";

describe("TERMINAL_SKIN_CSS", () => {
  it("draws no star glyph as the working mark", () => {
    expect(TERMINAL_SKIN_CSS).not.toMatch(/[✻✢✳✶✽]/);
    expect(TERMINAL_SKIN_CSS).not.toContain(".aui-thinking::before");
  });

  it("leaves the rainbow spinner visible in the working line", () => {
    expect(TERMINAL_SKIN_CSS).not.toMatch(
      /\.aui-thinking > :not\(\.aui-thinking-label\)[^{]*{\s*display: none/,
    );
  });
});
