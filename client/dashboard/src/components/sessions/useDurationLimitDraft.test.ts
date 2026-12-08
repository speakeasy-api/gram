import { act, renderHook } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { useDurationLimitDraft } from "./useDurationLimitDraft";

const DAY = 24 * 3600;

function renderDraft(saved: number | undefined, resetKey = "a") {
  return renderHook(
    ({ saved, resetKey }) => useDurationLimitDraft(saved, { resetKey }),
    { initialProps: { saved, resetKey } },
  );
}

describe("useDurationLimitDraft", () => {
  it("follows a new saved value when the draft is untouched", () => {
    const { result, rerender } = renderDraft(DAY);
    rerender({ saved: 3 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "3", unit: "day" });
    expect(result.current.edited).toBe(false);
  });

  it("keeps an unsaved edit when the saved value changes", () => {
    const { result, rerender } = renderDraft(DAY);
    act(() => result.current.setDraft({ amount: "5", unit: "day" }));
    rerender({ saved: 3 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "5", unit: "day" });
    expect(result.current.edited).toBe(true);
  });

  it("keeps an edit back to the old value made while a save was pending", () => {
    // Saved 1 day; the person saves 2 days, then types 1 day again before
    // the save's refetch lands.
    const { result, rerender } = renderDraft(DAY);
    act(() => result.current.setDraft({ amount: "2", unit: "day" }));
    act(() => result.current.markSubmitted());
    act(() => result.current.setDraft({ amount: "1", unit: "day" }));
    rerender({ saved: 2 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "1", unit: "day" });
    expect(result.current.edited).toBe(true);
  });

  it("follows another admin's new limit when the draft still means no limit", () => {
    // No timeout saved; the person types an amount and erases it, so the
    // draft is touched but still means no limit. Another admin then sets a
    // timeout: the draft must follow it, or saving an unrelated field would
    // send 0 and clear that timeout.
    const { result, rerender } = renderDraft(undefined);
    act(() => result.current.setDraft({ amount: "2", unit: "day" }));
    act(() => result.current.setDraft({ amount: "", unit: "day" }));
    rerender({ saved: 7200, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "2", unit: "hour" });
    expect(result.current.edited).toBe(false);
  });

  it("follows a new saved value when only the unit was changed", () => {
    const { result, rerender } = renderDraft(undefined);
    act(() => result.current.setDraft({ amount: "", unit: "week" }));
    rerender({ saved: 3 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "3", unit: "day" });
    expect(result.current.edited).toBe(false);
  });

  it("is clean again once the saved value matches the draft", () => {
    const { result, rerender } = renderDraft(undefined);
    act(() => result.current.setDraft({ amount: "7", unit: "day" }));
    rerender({ saved: 7 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "1", unit: "week" });
    expect(result.current.edited).toBe(false);
    // Clean again, so it follows the next saved value.
    rerender({ saved: 2 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "2", unit: "day" });
  });

  it("follows the saved value after a discard", () => {
    const { result, rerender } = renderDraft(DAY);
    act(() => result.current.setDraft({ amount: "5", unit: "day" }));
    act(() => result.current.discard());
    rerender({ saved: 3 * DAY, resetKey: "a" });
    expect(result.current.draft).toEqual({ amount: "3", unit: "day" });
  });

  it("starts over for another record", () => {
    const { result, rerender } = renderDraft(DAY);
    act(() => result.current.setDraft({ amount: "5", unit: "day" }));
    rerender({ saved: 2 * DAY, resetKey: "b" });
    expect(result.current.draft).toEqual({ amount: "2", unit: "day" });
    expect(result.current.edited).toBe(false);
  });
});
