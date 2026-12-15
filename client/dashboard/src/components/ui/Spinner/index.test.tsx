import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { BrailleSpinner } from ".";

function stubReducedMotion(matches: boolean) {
  vi.stubGlobal("matchMedia", () => ({
    matches,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
}

describe("BrailleSpinner", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("advances through its frames, hidden from screen readers", () => {
    stubReducedMotion(false);
    const { container } = render(<BrailleSpinner />);
    expect(container.textContent).toBe("⠋");
    act(() => {
      vi.advanceTimersByTime(80);
    });
    expect(container.textContent).toBe("⠙");
    act(() => {
      vi.advanceTimersByTime(80 * 9);
    });
    expect(container.textContent).toBe("⠋");
    expect(container.querySelector("[aria-hidden='true']")).toBeTruthy();
  });

  it("stays still under reduced motion", () => {
    stubReducedMotion(true);
    const { container } = render(<BrailleSpinner />);
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(container.textContent).toBe("⠿");
  });
});
