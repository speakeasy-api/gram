import {
  DURATION_UNIT_HOURS,
  type DurationUnit,
} from "@/pages/mcp/x/tabs/settings/sections/authentication/sessionSettings";

// A session limit as the person types it: an amount and a unit, saved as
// seconds. Shared by an MCP sign-in's session length and a Client's
// connection limits, which take the same bounds on the server.

export type DurationLimitDraft = { amount: string; unit: DurationUnit };

const SECONDS_PER_HOUR = 3600;

/** The shortest limit the server accepts: 1 hour. */
const MINIMUM_LIMIT_SECONDS = SECONDS_PER_HOUR;

/** The longest limit the server stores (the largest 32-bit integer). */
const MAXIMUM_LIMIT_SECONDS = 2_147_483_647;

export const BELOW_MINIMUM_ERROR = "Enter a duration of at least 1 hour.";
export const ABOVE_MAXIMUM_ERROR = "Enter a duration under 3,500 weeks.";
export const NOT_A_NUMBER_ERROR = "Enter a number, such as 12 or 1.5.";

// Digits with an optional decimal part, as typed: "12", "1.5", ".5", "2.".
// Checked on the raw text so a typo is never read as an empty field.
const AMOUNT_PATTERN = /^-?(\d+\.?\d*|\.\d+)$/;

function unitSeconds(unit: DurationUnit): number {
  return DURATION_UNIT_HOURS[unit] * SECONDS_PER_HOUR;
}

/**
 * A saved limit in the largest unit that divides it evenly. No limit (absent
 * or 0) is an empty amount in `emptyUnit`, the unit a person most likely
 * types next.
 */
export function draftFromSeconds(
  seconds: number | undefined,
  emptyUnit: DurationUnit = "day",
): DurationLimitDraft {
  if (seconds === undefined || seconds <= 0) {
    return { amount: "", unit: emptyUnit };
  }
  for (const unit of ["week", "day", "hour"] as const) {
    if (seconds % unitSeconds(unit) === 0) {
      return { amount: String(seconds / unitSeconds(unit)), unit };
    }
  }
  // Set through the API to part of an hour: shown as fractional hours, which
  // round-trip to the same seconds.
  return { amount: String(seconds / SECONDS_PER_HOUR), unit: "hour" };
}

export type ParsedDurationLimit =
  | { ok: true; seconds: number | undefined }
  | { ok: false; error: string };

/**
 * The seconds a draft stands for, or why it can't be saved. Only an empty
 * amount is no limit, and only when the limit isn't required; blank space or
 * any other text that isn't a number is an error, never a cleared limit.
 * The upper bound defaults to the 32-bit seconds the server stores for an
 * inactivity timeout or Client limit.
 */
export function parseDurationLimit(
  draft: DurationLimitDraft,
  {
    required = false,
    maximumSeconds = MAXIMUM_LIMIT_SECONDS,
    aboveMaximumError = ABOVE_MAXIMUM_ERROR,
  }: {
    required?: boolean;
    maximumSeconds?: number;
    aboveMaximumError?: string;
  } = {},
): ParsedDurationLimit {
  if (draft.amount === "") {
    return required
      ? { ok: false, error: BELOW_MINIMUM_ERROR }
      : { ok: true, seconds: undefined };
  }
  const amount = draft.amount.trim();
  if (!AMOUNT_PATTERN.test(amount)) {
    return { ok: false, error: NOT_A_NUMBER_ERROR };
  }
  const value = Number(amount);
  const seconds = Math.round(value * unitSeconds(draft.unit));
  if (seconds < MINIMUM_LIMIT_SECONDS) {
    return { ok: false, error: BELOW_MINIMUM_ERROR };
  }
  if (seconds > maximumSeconds) {
    return { ok: false, error: aboveMaximumError };
  }
  return { ok: true, seconds };
}

/**
 * What to send for a limit: undefined when it is unchanged (the server keeps
 * the stored value), 0 to clear a limit that was set, otherwise the seconds.
 */
export function durationLimitUpdate(
  saved: number | undefined,
  draftSeconds: number | undefined,
): number | undefined {
  const stored = saved !== undefined && saved > 0 ? saved : undefined;
  if (draftSeconds === stored) return undefined;
  return draftSeconds ?? 0;
}

const UNIT_NAMES: Record<DurationUnit, [one: string, many: string]> = {
  hour: ["hour", "hours"],
  day: ["day", "days"],
  week: ["week", "weeks"],
};

/**
 * A saved limit in words, in the unit the limit's own field shows it in:
 * "1 week", "45 days", "1.5 hours". Undefined when no limit is set.
 */
export function formatDurationLimit(
  seconds: number | undefined,
): string | undefined {
  const { amount, unit } = draftFromSeconds(seconds);
  if (amount === "") return undefined;
  const [one, many] = UNIT_NAMES[unit];
  return `${amount} ${amount === "1" ? one : many}`;
}
