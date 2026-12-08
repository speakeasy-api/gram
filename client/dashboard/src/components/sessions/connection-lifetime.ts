import { formatDistance } from "date-fns/formatDistance";

import type { RemoteSession } from "@gram/client/models/components/remotesession.js";
import { dateTimeFormatters } from "@/lib/dates";

/**
 * How long a person's upstream connection keeps working without them, read
 * from the expiry fields an outbound session carries.
 *
 * A connection with a refresh token renews its access on use, so the deadline
 * that matters is the refresh token's, and an upstream that issues one with no
 * expiry has no deadline at all. Without a refresh token the access token's
 * expiry is the end, and nothing renews it. The authorization deadline, when
 * present, caps both: tokens cannot keep the connection alive beyond it.
 */
export type ConnectionLifetime =
  /** No readable expiry was recorded, so nothing can be said about its end. */
  | { kind: "unknown" }
  /** The upstream issued an access token with no expiry and nothing ends it. */
  | { kind: "never" }
  | { kind: "refreshes" }
  | { kind: "refreshes-until"; at: Date; soon: boolean }
  | { kind: "expires"; at: Date; soon: boolean }
  | { kind: "ended"; at: Date };

/**
 * How close a deadline must be to read as ending soon. A day is enough warning
 * to sign in again before an agent's calls start failing, and the same window
 * the connection health labels use.
 */
const ENDING_SOON_MS = 24 * 60 * 60 * 1000;

type SessionExpiry = Pick<
  RemoteSession,
  | "accessExpiresAt"
  | "refreshExpiresAt"
  | "authorizationExpiresAt"
  | "hasRefreshToken"
>;

/** A recorded instant, or undefined when it is absent or unreadable. */
function instant(value: Date | string | undefined): Date | undefined {
  if (value === undefined) return undefined;
  const at = value instanceof Date ? value : new Date(value);
  return Number.isNaN(at.getTime()) ? undefined : at;
}

export function connectionLifetime(
  session: SessionExpiry,
  now: number = Date.now(),
): ConnectionLifetime {
  const authorization = instant(session.authorizationExpiresAt);
  const bounded = (at: Date) =>
    authorization && authorization < at ? authorization : at;
  if (session.hasRefreshToken) {
    const refresh = instant(session.refreshExpiresAt);
    if (!refresh || refresh.getTime() > now) {
      const deadline = refresh ? bounded(refresh) : authorization;
      if (!deadline) return { kind: "refreshes" };
      if (deadline.getTime() <= now) return { kind: "ended", at: deadline };
      return {
        kind: "refreshes-until",
        at: deadline,
        soon: deadline.getTime() - now <= ENDING_SOON_MS,
      };
    }
    // A lapsed refresh token still leaves the access token it last minted,
    // which works until its own expiry and is then the end.
  }
  // An absent access expiry means the upstream issued a token that does not
  // expire, so only the authorization deadline can end the connection.
  if (session.accessExpiresAt === undefined) {
    if (!authorization) return { kind: "never" };
    if (authorization.getTime() <= now)
      return { kind: "ended", at: authorization };
    return {
      kind: "expires",
      at: authorization,
      soon: authorization.getTime() - now <= ENDING_SOON_MS,
    };
  }
  const access = instant(session.accessExpiresAt);
  if (!access) {
    if (authorization && authorization.getTime() <= now)
      return { kind: "ended", at: authorization };
    return { kind: "unknown" };
  }
  const deadline = bounded(access);
  if (deadline.getTime() > now)
    return {
      kind: "expires",
      at: deadline,
      soon: deadline.getTime() - now <= ENDING_SOON_MS,
    };
  return { kind: "ended", at: deadline };
}

/** Whether a connection stops working within the day, so it reads as a warning. */
export function lifetimeEndingSoon(
  lifetime: ConnectionLifetime | undefined,
): boolean {
  if (lifetime === undefined) return false;
  if (lifetime.kind === "refreshes-until" || lifetime.kind === "expires")
    return lifetime.soon;
  return false;
}

/** The connection whose deadline comes first, which bounds the whole set. */
export function soonestLifetime(
  lifetimes: ConnectionLifetime[],
): ConnectionLifetime | undefined {
  const rank = (lifetime: ConnectionLifetime) =>
    "at" in lifetime ? lifetime.at.getTime() : Number.POSITIVE_INFINITY;
  return [...lifetimes].sort((a, b) => rank(a) - rank(b))[0];
}

/**
 * One line that says when a connection stops working. Said in the terms a
 * reader acts on: whether it renews itself, and the day it no longer does.
 */
export function connectionLifetimeLabel(
  lifetime: ConnectionLifetime,
  now: number = Date.now(),
): string {
  switch (lifetime.kind) {
    case "unknown":
      return "Expiry not recorded";
    case "refreshes":
    case "never":
      return "Never expires";
    case "refreshes-until":
      return `Expires ${dateTimeFormatters.day.format(lifetime.at)}`;
    case "expires":
      return `Expires ${dateTimeFormatters.day.format(lifetime.at)} (${formatDistance(lifetime.at, now, { addSuffix: true })})`;
    case "ended":
      return `Ended ${formatDistance(lifetime.at, now, { addSuffix: true })}`;
  }
}
