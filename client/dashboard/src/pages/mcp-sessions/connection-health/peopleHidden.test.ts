import { renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { usePeopleHidden } from "./peopleHidden";

const state = vi.hoisted(() => ({ supportSession: false }));
vi.mock("@/pages/security/use-risk-content-restricted", () => ({
  useRiskContentRestricted: () => state.supportSession,
}));

type Answer = { peopleHidden?: boolean } | undefined;
const hidden = (...answers: Answer[]) =>
  renderHook(() => usePeopleHidden(...answers)).result.current;

describe("usePeopleHidden", () => {
  it("follows the first answer present", () => {
    state.supportSession = true;
    expect(hidden(undefined, { peopleHidden: false })).toBe(false);
    state.supportSession = false;
    expect(hidden(undefined, { peopleHidden: true })).toBe(true);
    expect(hidden({}, { peopleHidden: true })).toBe(false);
  });

  it("guesses from the session before any answer", () => {
    state.supportSession = true;
    expect(hidden(undefined)).toBe(true);
    state.supportSession = false;
    expect(hidden()).toBe(false);
  });
});
