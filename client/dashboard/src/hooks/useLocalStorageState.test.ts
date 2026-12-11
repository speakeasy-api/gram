import { act, renderHook } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useLocalStorageState } from "./useLocalStorageState";

afterEach(() => {
  vi.restoreAllMocks();
  window.localStorage.clear();
});

it("updates every instance in the same tab when one of them writes", () => {
  const picker = renderHook(() =>
    useLocalStorageState<string | null>("client-choice", null),
  );
  const section = renderHook(() =>
    useLocalStorageState<string | null>("client-choice", null),
  );

  act(() => picker.result.current[1]("claude_code"));
  expect(section.result.current[0]).toBe("claude_code");

  act(() => picker.result.current[1]("cursor"));
  expect(section.result.current[0]).toBe("cursor");
  expect(window.localStorage.getItem("client-choice")).toBe('"cursor"');
});

it("leaves instances with another key alone", () => {
  const writer = renderHook(() => useLocalStorageState("one", 0));
  const other = renderHook(() => useLocalStorageState("two", 0));

  act(() => writer.result.current[1]((previous) => previous + 1));

  expect(writer.result.current[0]).toBe(1);
  expect(other.result.current[0]).toBe(0);
});

it("keeps consecutive functional updates when the browser refuses to store", () => {
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("quota exceeded");
  });
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const stars = renderHook(() => useLocalStorageState<string[]>("stars", []));

  act(() => stars.result.current[1]((previous) => [...previous, "one"]));
  act(() => stars.result.current[1]((previous) => [...previous, "two"]));

  expect(stars.result.current[0]).toEqual(["one", "two"]);
});

it("builds a functional update on a value another tab already stored", () => {
  const stars = renderHook(() => useLocalStorageState<string[]>("stars", []));

  // Another tab stores a star; this tab has not processed its event yet.
  window.localStorage.setItem("stars", JSON.stringify(["from-other-tab"]));
  act(() => stars.result.current[1]((previous) => [...previous, "here"]));

  expect(stars.result.current[0]).toEqual(["from-other-tab", "here"]);
});
