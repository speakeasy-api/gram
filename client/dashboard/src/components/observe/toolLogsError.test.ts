// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  IMPERSONATION_TOOL_LOGS_MESSAGE,
  toolLogsErrorMessage,
} from "./toolLogsError";

const GENERIC = "Unable to load tool logs. Please try again.";
const SENSITIVE =
  "sensitive content cannot be accessed while impersonating an organization";

const withStatus = (statusCode: number, message: string) =>
  Object.assign(new Error(message), { statusCode });

describe("toolLogsErrorMessage", () => {
  it("returns null without an error", () => {
    expect(toolLogsErrorMessage(null)).toBeNull();
  });

  it("explains the impersonation refusal", () => {
    expect(toolLogsErrorMessage(withStatus(403, SENSITIVE))).toBe(
      IMPERSONATION_TOOL_LOGS_MESSAGE,
    );
  });

  it("keeps other 403s generic", () => {
    expect(toolLogsErrorMessage(withStatus(403, "forbidden"))).toBe(GENERIC);
  });

  it("keeps non-403 failures generic", () => {
    expect(toolLogsErrorMessage(withStatus(500, SENSITIVE))).toBe(GENERIC);
  });
});
