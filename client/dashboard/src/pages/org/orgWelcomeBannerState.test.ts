// @vitest-environment node
import { describe, expect, it } from "vitest";

import {
  decodeRememberedWelcomeBanner,
  encodeRememberedWelcomeBanner,
  isActivityZeroData,
  isWelcomeBannerLoading,
  recommendedWelcomeCardId,
  selectWelcomeCardIds,
  welcomeHeadline,
  type WelcomeBannerInputs,
  type WelcomeCardId,
} from "./orgWelcomeBannerState";

const base: WelcomeBannerInputs = {
  isTrial: false,
  isAdmin: false,
  isZeroData: false,
  canSetUpOrg: false,
  platformMcpEnabled: false,
};

function ids(overrides: Partial<WelcomeBannerInputs>): WelcomeCardId[] {
  return selectWelcomeCardIds({ ...base, ...overrides });
}

describe("selectWelcomeCardIds", () => {
  it("trial admin: demo, guide, enterprise", () => {
    expect(ids({ isTrial: true, isAdmin: true, canSetUpOrg: true })).toEqual([
      "demo",
      "guide",
      "enterprise",
    ]);
  });

  it("trial member: demo, guide", () => {
    expect(ids({ isTrial: true })).toEqual(["demo", "guide"]);
  });

  it("drops enterprise on trial when the wizard is ineligible", () => {
    expect(ids({ isTrial: true, isAdmin: true, canSetUpOrg: false })).toEqual([
      "demo",
      "guide",
    ]);
  });

  it("non-trial admin, zero data: guide, enterprise", () => {
    expect(
      ids({
        isAdmin: true,
        isZeroData: true,
        canSetUpOrg: true,
        platformMcpEnabled: true,
      }),
    ).toEqual(["guide", "enterprise"]);
  });

  it("non-trial admin, has data: platform MCP, enterprise", () => {
    expect(
      ids({
        isAdmin: true,
        canSetUpOrg: true,
        platformMcpEnabled: true,
      }),
    ).toEqual(["platformMcp", "enterprise"]);
  });

  it("substitutes guide when Platform MCP is not enabled", () => {
    expect(
      ids({
        isAdmin: true,
        canSetUpOrg: true,
        platformMcpEnabled: false,
      }),
    ).toEqual(["guide", "enterprise"]);
  });

  it("non-trial member, zero data: guide", () => {
    expect(ids({ isZeroData: true })).toEqual(["guide"]);
  });

  it("non-trial member, has data: default project", () => {
    expect(ids({})).toEqual(["defaultProject"]);
  });
});

describe("welcomeHeadline", () => {
  it("uses Let’s get started for a single first-move card", () => {
    expect(
      welcomeHeadline({ columnCount: 1, isTrial: false, isZeroData: true }),
    ).toEqual(["Let’s get started"]);
  });

  it("keeps Choose your first move when there is more than one card", () => {
    expect(
      welcomeHeadline({ columnCount: 2, isTrial: true, isZeroData: false }),
    ).toEqual(["Choose your", "first move"]);
  });

  it("keeps Pick up where you left off on one line for a resume card", () => {
    expect(
      welcomeHeadline({ columnCount: 1, isTrial: false, isZeroData: false }),
    ).toEqual(["Pick up where you left off"]);
  });
});

describe("recommendedWelcomeCardId", () => {
  it("prefers platform MCP, then default project, then guide", () => {
    expect(recommendedWelcomeCardId(["platformMcp", "enterprise"])).toBe(
      "platformMcp",
    );
    expect(recommendedWelcomeCardId(["defaultProject"])).toBe("defaultProject");
    expect(recommendedWelcomeCardId(["demo", "guide", "enterprise"])).toBe(
      "guide",
    );
  });
});

describe("isActivityZeroData", () => {
  it("treats a missing summary as zero data", () => {
    expect(isActivityZeroData(undefined)).toBe(true);
    expect(isActivityZeroData({})).toBe(true);
  });

  it("is zero data only with no tool calls, no chats and no telemetry", () => {
    const empty = { totalToolCalls: 0, totalChats: 0, lastSeenUnixNano: "0" };
    expect(isActivityZeroData({ metrics: empty })).toBe(true);
    expect(
      isActivityZeroData({ metrics: { ...empty, totalToolCalls: 1 } }),
    ).toBe(false);
    expect(isActivityZeroData({ metrics: { ...empty, totalChats: 1 } })).toBe(
      false,
    );
    expect(
      isActivityZeroData({
        metrics: { ...empty, lastSeenUnixNano: "1796333479000000000" },
      }),
    ).toBe(false);
  });
});

describe("isWelcomeBannerLoading", () => {
  const loaded = {
    grantsLoading: false,
    memberEligible: false,
    onboardingPending: true,
    isTrial: false,
    hasStartProject: true,
    featuresPending: false,
    logsEnabled: true,
    activityPending: false,
  };

  it("is false once every input has loaded", () => {
    expect(isWelcomeBannerLoading(loaded)).toBe(false);
  });

  it("waits for grants, features, and the overview", () => {
    expect(isWelcomeBannerLoading({ ...loaded, grantsLoading: true })).toBe(
      true,
    );
    expect(isWelcomeBannerLoading({ ...loaded, featuresPending: true })).toBe(
      true,
    );
    expect(isWelcomeBannerLoading({ ...loaded, activityPending: true })).toBe(
      true,
    );
  });

  it("ignores the overview when logs are off", () => {
    expect(
      isWelcomeBannerLoading({
        ...loaded,
        logsEnabled: false,
        activityPending: true,
      }),
    ).toBe(false);
  });

  it("waits for onboarding only for an eligible member", () => {
    expect(isWelcomeBannerLoading({ ...loaded, memberEligible: true })).toBe(
      true,
    );
  });

  it("does not wait on features or the overview for a trial or an org with no project", () => {
    const pending = { ...loaded, featuresPending: true, activityPending: true };
    expect(isWelcomeBannerLoading({ ...pending, isTrial: true })).toBe(false);
    expect(isWelcomeBannerLoading({ ...pending, hasStartProject: false })).toBe(
      false,
    );
    expect(
      isWelcomeBannerLoading({
        ...pending,
        isTrial: true,
        grantsLoading: true,
      }),
    ).toBe(true);
  });
});

describe("remembered welcome banner", () => {
  it("round-trips the cards and the zero-data flag", () => {
    const value = {
      cardIds: ["platformMcp", "enterprise"] as const,
      isZeroData: false,
    };
    expect(
      decodeRememberedWelcomeBanner(
        encodeRememberedWelcomeBanner({
          ...value,
          cardIds: [...value.cardIds],
        }),
      ),
    ).toEqual(value);
  });

  it("rejects anything it does not recognise", () => {
    expect(decodeRememberedWelcomeBanner(undefined)).toBeUndefined();
    expect(decodeRememberedWelcomeBanner("{oops")).toBeUndefined();
    expect(decodeRememberedWelcomeBanner("null")).toBeUndefined();
    expect(
      decodeRememberedWelcomeBanner('{"cardIds":[],"isZeroData":true}'),
    ).toBeUndefined();
    expect(
      decodeRememberedWelcomeBanner('{"cardIds":["nope"],"isZeroData":true}'),
    ).toBeUndefined();
    expect(
      decodeRememberedWelcomeBanner('{"cardIds":["guide"],"isZeroData":"no"}'),
    ).toBeUndefined();
  });
});
