export type WelcomeCardId =
  | "demo"
  | "guide"
  | "enterprise"
  | "platformMcp"
  | "defaultProject";

/** Every card the banner can show; the member card is added outside selection. */
export type WelcomeBannerCardId = WelcomeCardId | "memberPlatformMcp";

const BANNER_CARD_IDS: readonly WelcomeBannerCardId[] = [
  "demo",
  "guide",
  "enterprise",
  "platformMcp",
  "defaultProject",
  "memberPlatformMcp",
];

/** The last banner a person saw, shown at once on their next visit. */
export type RememberedWelcomeBanner = {
  cardIds: WelcomeBannerCardId[];
  isZeroData: boolean;
};

export function encodeRememberedWelcomeBanner(
  value: RememberedWelcomeBanner,
): string {
  return JSON.stringify(value);
}

export function decodeRememberedWelcomeBanner(
  stored: string | undefined,
): RememberedWelcomeBanner | undefined {
  if (!stored) return undefined;
  try {
    const parsed: unknown = JSON.parse(stored);
    if (typeof parsed !== "object" || parsed === null) return undefined;
    const { cardIds, isZeroData } = parsed as Record<string, unknown>;
    if (!Array.isArray(cardIds) || typeof isZeroData !== "boolean") {
      return undefined;
    }
    const known = BANNER_CARD_IDS.filter((id) => cardIds.includes(id));
    if (known.length === 0 || known.length !== cardIds.length) return undefined;
    return { cardIds: cardIds as WelcomeBannerCardId[], isZeroData };
  } catch {
    return undefined;
  }
}

export type WelcomeBannerInputs = {
  isTrial: boolean;
  isAdmin: boolean;
  isZeroData: boolean;
  canSetUpOrg: boolean;
  platformMcpEnabled: boolean;
};

export type ProjectActivitySummary = {
  totalToolCalls: number;
  totalChats: number;
  /** "0" when the window holds no telemetry at all. */
  lastSeenUnixNano: string;
};

/**
 * Pick the primary path cards for the org-home welcome banner.
 * Announcements are appended by the banner, not here.
 */
export function selectWelcomeCardIds(
  input: WelcomeBannerInputs,
): WelcomeCardId[] {
  const enterprise: WelcomeCardId[] = input.canSetUpOrg ? ["enterprise"] : [];
  if (input.isTrial) return ["demo", "guide", ...enterprise];
  if (input.isZeroData) return ["guide", ...enterprise];
  if (input.isAdmin) {
    return [input.platformMcpEnabled ? "platformMcp" : "guide", ...enterprise];
  }
  return ["defaultProject"];
}

export function recommendedWelcomeCardId(
  ids: readonly WelcomeBannerCardId[],
): WelcomeBannerCardId | undefined {
  if (ids.includes("platformMcp")) return "platformMcp";
  if (ids.includes("defaultProject")) return "defaultProject";
  if (ids.includes("guide")) return "guide";
  return ids[0];
}

/** Display copy above the cards. One card is a prompt, not a choice. */
export function welcomeHeadline({
  columnCount,
  isTrial,
  isZeroData,
}: {
  columnCount: number;
  isTrial: boolean;
  isZeroData: boolean;
}): readonly string[] {
  if (columnCount === 1 && (isTrial || isZeroData))
    return ["Let’s get started"];
  if (isTrial || isZeroData) return ["Choose your", "first move"];
  return ["Pick up where you left off"];
}

/**
 * True until every input that picks the headline and cards has loaded, so
 * the banner never shows one state and then swaps to another.
 */
export function isWelcomeBannerLoading(input: {
  grantsLoading: boolean;
  memberEligible: boolean;
  onboardingPending: boolean;
  isTrial: boolean;
  hasStartProject: boolean;
  featuresPending: boolean;
  logsEnabled: boolean;
  activityPending: boolean;
}): boolean {
  if (input.grantsLoading) return true;
  if (input.memberEligible && input.onboardingPending) return true;
  // Trial orgs and orgs with no project get fixed cards.
  if (input.isTrial || !input.hasStartProject) return false;
  return input.featuresPending || (input.logsEnabled && input.activityPending);
}

/**
 * A missing summary, or one with no telemetry at all, counts as zero data.
 * Last-seen covers activity that is neither a tool call nor a chat.
 */
export function isActivityZeroData(
  activity: { metrics?: ProjectActivitySummary } | undefined,
): boolean {
  const metrics = activity?.metrics;
  if (metrics === undefined) return true;
  return (
    metrics.totalToolCalls === 0 &&
    metrics.totalChats === 0 &&
    (metrics.lastSeenUnixNano === "" || metrics.lastSeenUnixNano === "0")
  );
}
