// An MCP sign-in's session lifetime as the "After [2 weeks] inactive and a
// maximum of [45 days]" sentence edits it: an inactivity timeout, saved as
// seconds, and a maximum session length, saved as whole hours. Amounts are
// typed text over a unit counted in hours.

const HOUR_SECONDS = 3600;

/** A unit, in hours: a month is 30 days and a year 365. */
export type LifetimeUnit = 1 | 24 | 168 | 720 | 8760;

const UNIT_WORDS: Record<LifetimeUnit, [one: string, many: string]> = {
  1: ["hour", "hours"],
  24: ["day", "days"],
  168: ["week", "weeks"],
  720: ["month", "months"],
  8760: ["year", "years"],
};

export const INACTIVITY_UNITS: readonly LifetimeUnit[] = [1, 24, 168, 720];
export const MAXIMUM_UNITS: readonly LifetimeUnit[] = [24, 168, 720, 8760];

export type LifetimePreset = {
  label: string;
  amount: number;
  unit: LifetimeUnit;
};

export const INACTIVITY_PRESETS: readonly LifetimePreset[] = [
  { label: "1 day", amount: 1, unit: 24 },
  { label: "1 week", amount: 1, unit: 168 },
  { label: "2 weeks", amount: 2, unit: 168 },
  { label: "30 days", amount: 30, unit: 24 },
];

export const MAXIMUM_PRESETS: readonly LifetimePreset[] = [
  { label: "30 days", amount: 30, unit: 24 },
  { label: "90 days", amount: 90, unit: 24 },
  { label: "1 year", amount: 1, unit: 8760 },
];

/** An amount as typed and its unit. An empty amount is not set. */
export type LifetimeDraft = {
  amount: string;
  unit: LifetimeUnit;
};

/** The shortest limit the server accepts: 1 hour. */
const MINIMUM_HOURS = 1;
/** The longest inactivity timeout the server stores, in seconds. */
const MAXIMUM_INACTIVITY_SECONDS = 2_147_483_647;
/** The longest maximum session length the server accepts, in hours. */
const MAXIMUM_SESSION_HOURS = 2_562_047;

const AMOUNT_PATTERN = /^(\d+\.?\d*|\.\d+)$/;

export function unitLabel(unit: LifetimeUnit, amount: string): string {
  const [one, many] = UNIT_WORDS[unit];
  return Number(amount) === 1 ? one : many;
}

/**
 * A draft from saved hours, in the largest of `units` that divides them, or
 * else a fraction of `smallest`. No value is an empty amount over `emptyUnit`.
 */
function draftFromHours(
  hours: number | undefined,
  units: readonly LifetimeUnit[],
  smallest: LifetimeUnit,
  emptyUnit: LifetimeUnit,
): LifetimeDraft {
  if (hours === undefined || hours <= 0) {
    return { amount: "", unit: emptyUnit };
  }
  // Months are 30 days, so a saved "30 days" or "90 days" reads back in days.
  for (const unit of [...units].reverse()) {
    if (unit !== 720 && hours % unit === 0) {
      return { amount: String(hours / unit), unit };
    }
  }
  return { amount: String(hours / smallest), unit: smallest };
}

export function inactivityDraft(seconds: number | undefined): LifetimeDraft {
  return draftFromHours(
    seconds === undefined ? undefined : seconds / HOUR_SECONDS,
    INACTIVITY_UNITS,
    1,
    168,
  );
}

export function maximumDraft(hours: number): LifetimeDraft {
  return draftFromHours(hours, MAXIMUM_UNITS, 24, 24);
}

export type Parsed<T> = { ok: true; value: T } | { ok: false; error: string };

function parseHours(draft: LifetimeDraft): Parsed<number> {
  if (!AMOUNT_PATTERN.test(draft.amount.trim())) {
    return { ok: false, error: "Enter a number, such as 12 or 1.5." };
  }
  const hours = Number(draft.amount.trim()) * draft.unit;
  if (hours < MINIMUM_HOURS) {
    return { ok: false, error: "Enter at least 1 hour." };
  }
  return { ok: true, value: hours };
}

/** Seconds. */
export function parseInactivity(draft: LifetimeDraft): Parsed<number> {
  const hours = parseHours(draft);
  if (!hours.ok) return hours;
  const seconds = Math.round(hours.value * HOUR_SECONDS);
  if (seconds > MAXIMUM_INACTIVITY_SECONDS) {
    return { ok: false, error: "Enter less than 68 years." };
  }
  return { ok: true, value: seconds };
}

/** Whole hours. */
export function parseMaximum(draft: LifetimeDraft): Parsed<number> {
  const hours = parseHours(draft);
  if (!hours.ok) return hours;
  if (!Number.isInteger(Math.round(hours.value * 1e6) / 1e6)) {
    return { ok: false, error: "Enter a whole number of hours." };
  }
  if (hours.value > MAXIMUM_SESSION_HOURS) {
    return { ok: false, error: "Enter less than 292 years." };
  }
  return { ok: true, value: Math.round(hours.value) };
}

/** The draft as the sentence reads it: "2 weeks", "not set", or "…". */
export function lifetimePhrase(draft: LifetimeDraft): string {
  if (draft.amount === "") return "not set";
  const amount = draft.amount.trim();
  if (!AMOUNT_PATTERN.test(amount) || Number(amount) <= 0) return "…";
  return `${Number(amount)} ${unitLabel(draft.unit, amount)}`;
}

/** The saved lifetime in the sentence's words, for read-only surfaces. */
function sessionLifetimeWords(issuer: {
  sessionDurationHours: number;
  sessionInactivityTimeoutSeconds?: number | undefined;
}): { inactivity: string; maximum: string } {
  return {
    inactivity: lifetimePhrase(
      inactivityDraft(issuer.sessionInactivityTimeoutSeconds),
    ),
    maximum: lifetimePhrase(maximumDraft(issuer.sessionDurationHours)),
  };
}

/** The saved lifetime as one sentence. */
export function sessionLifetimeSentence(issuer: {
  sessionDurationHours: number;
  sessionInactivityTimeoutSeconds?: number | undefined;
}): string {
  const words = sessionLifetimeWords(issuer);
  return `After ${words.inactivity} inactive and a maximum of ${words.maximum}.`;
}

/** The saved lifetime in a few words: "2 weeks inactive, 45 days maximum". */
export function sessionLifetimeShort(issuer: {
  sessionDurationHours: number;
  sessionInactivityTimeoutSeconds?: number | undefined;
}): string {
  const words = sessionLifetimeWords(issuer);
  const maximum = `${words.maximum} maximum`;
  return issuer.sessionInactivityTimeoutSeconds === undefined
    ? maximum
    : `${words.inactivity} inactive, ${maximum}`;
}
