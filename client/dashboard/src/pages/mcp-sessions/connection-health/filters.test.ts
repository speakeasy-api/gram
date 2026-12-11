// @vitest-environment node
import { safeBase64Decode } from "@/components/observe/observeFilterUtils";
import { describe, expect, it } from "vitest";
import {
  isVersionOfApp,
  logsSearch,
  presetWindow,
  resolveWindow,
  RETENTION_MS,
  startsBeforeRetention,
  toAttemptFilters,
  UNLISTED_APP,
  versionsOfApp,
  withVersionOfApp,
  type LogFilterValues,
} from "./filters";

const NOW = new Date(2026, 10, 17, 11, 5, 0);

function values(overrides: Partial<LogFilterValues> = {}): LogFilterValues {
  return {
    date: { preset: "1d", customRange: null, customLabel: null },
    outcome: [],
    server: [],
    person: [],
    service: null,
    app: null,
    appVersion: null,
    step: [],
    message: [],
    network: null,
    ...overrides,
  };
}

describe("toAttemptFilters", () => {
  it("leaves unset dimensions out so the API reads them as all", () => {
    expect(toAttemptFilters(values())).toEqual({
      outcomes: undefined,
      serverIds: undefined,
      services: undefined,
      people: undefined,
      apps: undefined,
      appVersions: undefined,
      steps: undefined,
      reasons: undefined,
      networks: undefined,
    });
  });

  it("maps URL values to the contract's filter names and drops unknown enums", () => {
    const filters = toAttemptFilters(
      values({
        outcome: ["failed", "exploded"],
        step: ["sign_in_renewal", "nope"],
        person: ["user:user_dana"],
        message: ["session_expired"],
        app: "unlisted",
      }),
    );
    expect(filters.outcomes).toEqual(["failed"]);
    expect(filters.steps).toEqual(["sign_in_renewal"]);
    expect(filters.people).toEqual(["user:user_dana"]);
    expect(filters.reasons).toEqual(["session_expired"]);
    expect(filters.apps).toEqual([""]);
  });

  it("round-trips the unlisted app through the URL", () => {
    const params = new URLSearchParams(logsSearch({ apps: [""] }, NOW));
    expect(params.get("app")).toBe("unlisted");
  });
});

describe("logsSearch", () => {
  it("opens an open-ended window labeled from its start", () => {
    const params = new URLSearchParams(
      logsSearch(
        {
          from: new Date(2026, 10, 17, 9, 48).toISOString(),
          services: ["linear.app"],
          outcomes: ["failed"],
          reasons: ["a", "b", "c"],
        },
        NOW,
      ),
    );
    expect(params.get("to")).toBe(NOW.toISOString());
    expect(safeBase64Decode(params.get("label")!)).toBe("Since 09:48");
    expect(params.get("service")).toBe("linear.app");
    expect(params.get("outcome")).toBe("failed");
    expect(params.get("message")).toBe("a,b,c");
  });

  it("keeps single-value dimensions to one value", () => {
    const params = new URLSearchParams(
      logsSearch({ apps: ["cursor", "codex"], range: "7d" }, NOW),
    );
    expect(params.get("app")).toBe("cursor");
    expect(params.get("range")).toBe("7d");
  });

  it("keeps every server and person, as a problem's filters list them", () => {
    const params = new URLSearchParams(
      logsSearch(
        { serverIds: ["one", "two"], people: ["user:a", "user:b"] },
        NOW,
      ),
    );
    expect(params.get("server")).toBe("one,two");
    expect(params.get("person")).toBe("user:a,user:b");
  });

  it("writes nothing for the default range", () => {
    expect(logsSearch({ range: "1d" }, NOW)).toBe("");
  });
});

describe("retention", () => {
  it("accepts the last 30 days and refuses anything older", () => {
    expect(startsBeforeRetention(presetWindow("30d", NOW), NOW)).toBe(false);
    const older = {
      from: new Date(NOW.getTime() - RETENTION_MS - 3_600_000).toISOString(),
      to: NOW.toISOString(),
    };
    expect(startsBeforeRetention(older, NOW)).toBe(true);
  });
});

describe("resolveWindow", () => {
  it("ends a picked range that runs past now at now", () => {
    const from = new Date(NOW.getTime() - 2 * 24 * 60 * 60 * 1000);
    const to = new Date(NOW.getTime() + 12 * 60 * 60 * 1000);
    const window = resolveWindow(
      { preset: null, customRange: { from, to }, customLabel: "Picked" },
      NOW,
    );
    expect(window).toEqual({
      from: from.toISOString(),
      to: NOW.toISOString(),
    });
  });
});

describe("app versions", () => {
  it("belong to the app named before the @", () => {
    expect(isVersionOfApp("cursor@1.2", "cursor")).toBe(true);
    expect(isVersionOfApp("cursor@1.2", "claude-code")).toBe(false);
    expect(isVersionOfApp("cursor-nightly@1.2", "cursor")).toBe(false);
    expect(isVersionOfApp("@1.2", UNLISTED_APP)).toBe(true);
    expect(isVersionOfApp("cursor@1.2", UNLISTED_APP)).toBe(false);
  });

  it("drops a version of another app, and keeps a version alone or of the chosen app", () => {
    const foreign = values({ app: "claude-code", appVersion: "cursor@1.2" });
    expect(withVersionOfApp(foreign).appVersion).toBeNull();
    expect(withVersionOfApp(foreign).app).toBe("claude-code");
    const alone = values({ appVersion: "cursor@1.2" });
    expect(withVersionOfApp(alone)).toBe(alone);
    const own = values({ app: "cursor", appVersion: "cursor@1.2" });
    expect(withVersionOfApp(own)).toBe(own);
  });

  it("lists only the chosen app's versions", () => {
    const all = [
      { value: "cursor@1.2" },
      { value: "claude-code@2.0" },
      { value: "@0.1" },
    ];
    expect(versionsOfApp(all, "cursor")).toEqual([{ value: "cursor@1.2" }]);
    expect(versionsOfApp(all, UNLISTED_APP)).toEqual([{ value: "@0.1" }]);
    expect(versionsOfApp(all, null)).toBe(all);
  });
});
