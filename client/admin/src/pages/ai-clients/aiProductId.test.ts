import { expect, it } from "vitest";

import { aiProductIdFromName, MAX_AI_PRODUCT_ID_LENGTH } from "./aiProductId";

const SERVER_RULE = /^[a-z0-9][a-z0-9-]{0,63}$/;

it("turns a name into a readable ID", () => {
  expect(aiProductIdFromName("Demo Coding Agent")).toBe("demo-coding-agent");
  expect(aiProductIdFromName("  Claude   Code  ")).toBe("claude-code");
});

it("makes each run of punctuation one hyphen", () => {
  expect(aiProductIdFromName("Foo.Bar / Baz (beta)!")).toBe("foo-bar-baz-beta");
  expect(aiProductIdFromName("a__b--c")).toBe("a-b-c");
});

it("drops accents and other letters it cannot keep", () => {
  expect(aiProductIdFromName("Café Agent")).toBe("cafe-agent");
  expect(aiProductIdFromName("Ünïcødé 2")).toBe("unic-de-2");
  expect(aiProductIdFromName("日本語 Tool")).toBe("tool");
});

it("trims hyphens from both ends", () => {
  expect(aiProductIdFromName("--Agent--")).toBe("agent");
  expect(aiProductIdFromName("!!! 42 ???")).toBe("42");
});

it("is empty when nothing can be kept", () => {
  expect(aiProductIdFromName("")).toBe("");
  expect(aiProductIdFromName("!@#$%")).toBe("");
  expect(aiProductIdFromName("日本語")).toBe("");
});

it("caps the length and never ends on a hyphen", () => {
  const id = aiProductIdFromName(`${"a".repeat(63)} b`);
  expect(id).toBe("a".repeat(63));
  expect(aiProductIdFromName("x".repeat(200))).toHaveLength(
    MAX_AI_PRODUCT_ID_LENGTH,
  );
  for (const name of [`${"a".repeat(63)} b`, "x".repeat(200), "Hello, World"]) {
    expect(aiProductIdFromName(name)).toMatch(SERVER_RULE);
  }
});
