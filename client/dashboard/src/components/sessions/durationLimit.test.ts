// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  ABOVE_MAXIMUM_ERROR,
  ABOVE_MAXIMUM_SESSION_ERROR,
  MAXIMUM_SESSION_HOURS,
  SESSION_LENGTH_BOUND,
  BELOW_MINIMUM_ERROR,
  NOT_A_NUMBER_ERROR,
  draftFromSeconds,
  durationLimitUpdate,
  formatDurationLimit,
  parseDurationLimit,
  sessionLengthSummary,
} from "./durationLimit";

const HOUR = 3600;
const DAY = 24 * HOUR;

describe("draftFromSeconds", () => {
  it("shows no limit as an empty amount", () => {
    expect(draftFromSeconds(undefined)).toEqual({ amount: "", unit: "day" });
    expect(draftFromSeconds(0, "hour")).toEqual({ amount: "", unit: "hour" });
  });

  it("picks the largest unit that divides the limit evenly", () => {
    expect(draftFromSeconds(14 * DAY)).toEqual({ amount: "2", unit: "week" });
    expect(draftFromSeconds(30 * DAY)).toEqual({ amount: "30", unit: "day" });
    expect(draftFromSeconds(36 * HOUR)).toEqual({ amount: "36", unit: "hour" });
  });

  it("round-trips a limit set to part of an hour", () => {
    const draft = draftFromSeconds(5400);
    expect(draft).toEqual({ amount: "1.5", unit: "hour" });
    expect(parseDurationLimit(draft)).toEqual({ ok: true, seconds: 5400 });
  });
});

describe("parseDurationLimit", () => {
  it("treats an empty optional limit as no limit", () => {
    expect(parseDurationLimit({ amount: "", unit: "day" })).toEqual({
      ok: true,
      seconds: undefined,
    });
  });

  it("refuses blank space instead of reading it as no limit", () => {
    for (const amount of [" ", "  ", "\t"]) {
      expect(parseDurationLimit({ amount, unit: "day" })).toEqual({
        ok: false,
        error: NOT_A_NUMBER_ERROR,
      });
      expect(
        parseDurationLimit({ amount, unit: "hour" }, { required: true }),
      ).toEqual({ ok: false, error: NOT_A_NUMBER_ERROR });
    }
  });

  it("requires a value when the limit is required", () => {
    expect(
      parseDurationLimit({ amount: "", unit: "hour" }, { required: true }),
    ).toEqual({ ok: false, error: BELOW_MINIMUM_ERROR });
  });

  it("converts the unit to seconds", () => {
    expect(parseDurationLimit({ amount: "2", unit: "week" })).toEqual({
      ok: true,
      seconds: 14 * DAY,
    });
  });

  it("refuses less than an hour and more than the server stores", () => {
    expect(parseDurationLimit({ amount: "0", unit: "day" })).toEqual({
      ok: false,
      error: BELOW_MINIMUM_ERROR,
    });
    expect(parseDurationLimit({ amount: "0.9", unit: "hour" })).toEqual({
      ok: false,
      error: BELOW_MINIMUM_ERROR,
    });
    expect(parseDurationLimit({ amount: "1", unit: "hour" })).toEqual({
      ok: true,
      seconds: HOUR,
    });
    expect(parseDurationLimit({ amount: "4000", unit: "week" })).toEqual({
      ok: false,
      error: ABOVE_MAXIMUM_ERROR,
    });
  });
});

describe("parseDurationLimit with the maximum session length's bound", () => {
  it("accepts any whole number of hours the server accepts", () => {
    expect(
      parseDurationLimit(
        { amount: String(MAXIMUM_SESSION_HOURS), unit: "hour" },
        { required: true, ...SESSION_LENGTH_BOUND },
      ),
    ).toEqual({ ok: true, seconds: MAXIMUM_SESSION_HOURS * HOUR });
    // Past the 32-bit seconds an inactivity timeout is held to.
    expect(
      parseDurationLimit(
        { amount: "4000", unit: "week" },
        { required: true, ...SESSION_LENGTH_BOUND },
      ),
    ).toEqual({ ok: true, seconds: 4000 * 7 * DAY });
  });

  it("refuses more hours than the server accepts", () => {
    expect(
      parseDurationLimit(
        { amount: String(MAXIMUM_SESSION_HOURS + 1), unit: "hour" },
        { required: true, ...SESSION_LENGTH_BOUND },
      ),
    ).toEqual({ ok: false, error: ABOVE_MAXIMUM_SESSION_ERROR });
  });
});

describe("parseDurationLimit with malformed text", () => {
  it("refuses text that isn't a number instead of reading it as no limit", () => {
    for (const amount of ["abc", "1e3", "1..5", "12h", "0x10", "--1", "."]) {
      expect(parseDurationLimit({ amount, unit: "day" })).toEqual({
        ok: false,
        error: NOT_A_NUMBER_ERROR,
      });
    }
  });

  it("accepts the ways a decimal is typed", () => {
    expect(parseDurationLimit({ amount: " 1.5 ", unit: "hour" })).toEqual({
      ok: true,
      seconds: 5400,
    });
    expect(parseDurationLimit({ amount: "2.", unit: "hour" })).toEqual({
      ok: true,
      seconds: 2 * HOUR,
    });
    expect(parseDurationLimit({ amount: ".5", unit: "day" })).toEqual({
      ok: true,
      seconds: 12 * HOUR,
    });
  });

  it("treats a negative amount as under the minimum", () => {
    expect(parseDurationLimit({ amount: "-1", unit: "day" })).toEqual({
      ok: false,
      error: BELOW_MINIMUM_ERROR,
    });
  });
});

describe("durationLimitUpdate", () => {
  it("leaves an unchanged limit out", () => {
    expect(durationLimitUpdate(DAY, DAY)).toBeUndefined();
    expect(durationLimitUpdate(undefined, undefined)).toBeUndefined();
    expect(durationLimitUpdate(0, undefined)).toBeUndefined();
  });

  it("sends 0 to clear a limit that was set", () => {
    expect(durationLimitUpdate(DAY, undefined)).toBe(0);
  });

  it("sends the new seconds otherwise", () => {
    expect(durationLimitUpdate(undefined, DAY)).toBe(DAY);
    expect(durationLimitUpdate(DAY, 2 * DAY)).toBe(2 * DAY);
  });
});

describe("formatDurationLimit", () => {
  it("names a limit in the unit its field shows", () => {
    expect(formatDurationLimit(7 * DAY)).toBe("1 week");
    expect(formatDurationLimit(45 * DAY)).toBe("45 days");
    expect(formatDurationLimit(HOUR)).toBe("1 hour");
    expect(formatDurationLimit(1.5 * HOUR)).toBe("1.5 hours");
  });

  it("names no limit as undefined", () => {
    expect(formatDurationLimit(undefined)).toBeUndefined();
    expect(formatDurationLimit(0)).toBeUndefined();
  });
});

describe("sessionLengthSummary", () => {
  it("names both limits", () => {
    expect(
      sessionLengthSummary({
        sessionDurationHours: 45 * 24,
        sessionInactivityTimeoutSeconds: 7 * DAY,
      }),
    ).toBe(
      "New MCP sessions end after 1 week without a token refresh, and last at most 45 days.",
    );
  });

  it("says when there is no inactivity timeout", () => {
    expect(sessionLengthSummary({ sessionDurationHours: 24 })).toBe(
      "New MCP sessions last at most 1 day, with no inactivity timeout.",
    );
  });
});
