import { isForbiddenError } from "@/lib/errors";

export const IMPERSONATION_TOOL_LOGS_MESSAGE =
  "Tool logs are hidden while impersonating an organization.";

const GENERIC_TOOL_LOGS_MESSAGE = "Unable to load tool logs. Please try again.";

// Matches the refusal from authz.CheckSensitiveContentAccess, so other 403s
// (such as lost project access) keep the generic message.
const SENSITIVE_CONTENT_DENIAL =
  "sensitive content cannot be accessed while impersonating an organization";

export function toolLogsErrorMessage(error: Error | null): string | null {
  if (!error) return null;
  if (
    isForbiddenError(error) &&
    error.message.includes(SENSITIVE_CONTENT_DENIAL)
  ) {
    return IMPERSONATION_TOOL_LOGS_MESSAGE;
  }
  return GENERIC_TOOL_LOGS_MESSAGE;
}
