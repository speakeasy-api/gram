// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  inactivityDraft,
  lifetimePhrase,
  maximumDraft,
  parseInactivity,
  parseMaximum,
  sessionLifetimeSentence,
  sessionLifetimeShort,
} from "./sessionLifetime";

describe("drafts from saved values", () => {
  it("picks the largest unit that divides the value, never months", () => {
    expect(inactivityDraft(14 * 86400)).toEqual({
      amount: "2",
      unit: 168,
    });
    expect(inactivityDraft(30 * 86400)).toEqual({
      amount: "30",
      unit: 24,
    });
    expect(maximumDraft(365 * 24)).toEqual({
      amount: "1",
      unit: 8760,
    });
    expect(maximumDraft(45 * 24)).toEqual({
      amount: "45",
      unit: 24,
    });
  });

  it("round-trips a maximum that isn't whole days", () => {
    const draft = maximumDraft(12);
    expect(draft).toEqual({ amount: "0.5", unit: 24 });
    expect(parseMaximum(draft)).toEqual({ ok: true, value: 12 });
  });

  it("reads an unset timeout as an empty amount", () => {
    expect(inactivityDraft(undefined)).toEqual({ amount: "", unit: 168 });
  });
});

describe("parsing", () => {
  it("converts to seconds and whole hours", () => {
    expect(parseInactivity({ amount: "1.5", unit: 24 })).toEqual({
      ok: true,
      value: 36 * 3600,
    });
    expect(parseMaximum({ amount: "90", unit: 24 })).toEqual({
      ok: true,
      value: 2160,
    });
  });

  it("refuses less than an hour, text, and part of an hour", () => {
    expect(parseInactivity({ amount: "0.5", unit: 1 }).ok).toBe(false);
    expect(parseInactivity({ amount: " ", unit: 24 }).ok).toBe(false);
    expect(parseMaximum({ amount: "0.3", unit: 24 })).toEqual({
      ok: false,
      error: "Enter a whole number of hours.",
    });
  });
});

describe("words", () => {
  it("phrases a draft the way the sentence reads", () => {
    expect(lifetimePhrase({ amount: "1", unit: 24 })).toBe("1 day");
    expect(lifetimePhrase({ amount: "", unit: 24 })).toBe("not set");
    expect(lifetimePhrase({ amount: "x", unit: 24 })).toBe("…");
  });

  it("summarizes a saved lifetime", () => {
    const issuer = {
      sessionInactivityTimeoutSeconds: 14 * 86400,
      sessionDurationHours: 45 * 24,
    };
    expect(sessionLifetimeSentence(issuer)).toBe(
      "After 2 weeks inactive and a maximum of 45 days.",
    );
    expect(sessionLifetimeShort(issuer)).toBe(
      "2 weeks inactive, 45 days maximum",
    );
    expect(sessionLifetimeShort({ sessionDurationHours: 24 })).toBe(
      "1 day maximum",
    );
  });
});
