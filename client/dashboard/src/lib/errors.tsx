import { Text } from "@/components/ui/Text";
import { Stack } from "@/components/ui/Stack";
import { toast } from "sonner";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { recordActivity } from "./activity-journal";
import { describeApiError } from "./api-error";
import { denialFromError, denialMessage } from "./denial";
import {
  DEMO_READ_ONLY_MESSAGE,
  DEMO_READ_ONLY_TITLE,
  isDemoOrgPath,
} from "./demo";

interface ErrorHandlerOptions {
  title?: string;
  persist?: boolean;
  customAction?: {
    label: string;
    onClick: () => void;
  };
  silent?: boolean;
}

export function toError(error: unknown): Error {
  if (error instanceof Error) return error;
  if (typeof error === "string") return new Error(error);
  if (error == null) return new Error("Unknown error");
  if (typeof error === "symbol" || typeof error === "bigint") {
    return new Error(String(error));
  }
  try {
    return new Error(JSON.stringify(error));
  } catch {
    return new Error("Unknown error");
  }
}

// isNotFoundError reports whether an SDK call failed with a 404. Some lookups
// treat "not found" as a normal answer rather than a failure — asking whether a
// record exists before creating it — so they catch the rejection and branch on
// this instead of surfacing an error.
export function isNotFoundError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  return "statusCode" in error && error.statusCode === 404;
}

// isForbiddenError reports whether an SDK call failed with a 403.
export function isForbiddenError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  return "statusCode" in error && error.statusCode === 403;
}

// isExpectedAPIError reports whether the server refused a request (a 4xx), as
// opposed to a network failure, a timeout or a server fault.
export function isExpectedAPIError(error: unknown): boolean {
  return (
    error instanceof GramError &&
    error.statusCode >= 400 &&
    error.statusCode < 500
  );
}

export function handleError(
  error: unknown,
  options: ErrorHandlerOptions = {},
): void {
  const { persist = false, customAction, silent = false } = options;

  // Every refusal in the demo org is the demo being read-only, so it gets the
  // same plain message instead of "permission denied" or a grant to ask for.
  const readOnlyDemo = isForbiddenError(error) && isDemoOrgPath();
  // A refusal the authz engine explained is shown as the permission that is
  // missing, not as "permission denied".
  const denial = readOnlyDemo ? null : denialFromError(error);
  // The SDK's fallback message is a dump of the raw response ("API error
  // occurred: …"); describeApiError keeps the API's own message and swaps a
  // dump for plain fallback copy.
  const errorMessage = readOnlyDemo
    ? DEMO_READ_ONLY_MESSAGE
    : denial
      ? denialMessage(denial)
      : typeof error === "string"
        ? error
        : describeApiError(error).message;
  const title = readOnlyDemo
    ? DEMO_READ_ONLY_TITLE
    : (options.title ?? (denial ? "Permission needed" : "Error"));

  // A 4xx from the API is the server answering a request it understood —
  // permission denied, not found, conflict — and the toast is the whole
  // response. Log it below error level so it does not count as a frontend
  // error in RUM; anything else is still an error worth alerting on.
  if (isExpectedAPIError(error)) {
    console.warn("Error handled:", error);
  } else {
    console.error("Error handled:", error);
  }

  // Show toast notification unless silent
  if (!silent) {
    // The Project Assistant reads what the user was just shown, so it can
    // explain an error without asking which one.
    recordActivity("error", `${title}: ${errorMessage}`);
    toast.error(
      <Stack gap={1}>
        <Text variant="subheading" className="text-destructive!">
          {title}
        </Text>
        <Text small muted>
          {errorMessage}
        </Text>
      </Stack>,
      {
        // One read-only toast at a time, however many clicks were refused.
        id: readOnlyDemo ? "demo-read-only" : undefined,
        duration: persist ? Infinity : 5000,
        action: customAction
          ? {
              label: customAction.label,
              onClick: customAction.onClick,
            }
          : undefined,
      },
    );
  }
}

/** The read-only demo's toast, for a change refused before any request. */
export function showDemoReadOnlyToast(): void {
  recordActivity("error", `${DEMO_READ_ONLY_TITLE}: ${DEMO_READ_ONLY_MESSAGE}`);
  toast.error(
    <Stack gap={1}>
      <Text variant="subheading" className="text-destructive!">
        {DEMO_READ_ONLY_TITLE}
      </Text>
      <Text small muted>
        {DEMO_READ_ONLY_MESSAGE}
      </Text>
    </Stack>,
    { id: "demo-read-only", duration: 5000 },
  );
}

export function handleAPIError(error: unknown, defaultMessage?: string): void {
  // Keep the SDK error itself so an expected 4xx is logged as such.
  if (error instanceof GramError) {
    handleError(error);
    return;
  }

  let errorMessage = defaultMessage || "An unexpected error occurred";

  if (error instanceof Error) {
    errorMessage = error.message;
  } else if (typeof error === "string") {
    errorMessage = error;
  } else if (error && typeof error === "object") {
    // Handle API response errors
    if ("message" in error && typeof error.message === "string") {
      errorMessage = error.message;
    } else if ("error" in error && typeof error.error === "string") {
      errorMessage = error.error;
    }
  }

  handleError(errorMessage);
}
