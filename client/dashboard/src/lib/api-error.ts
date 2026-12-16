import { getHttpStatusCode } from "@/lib/route-errors";

export type ApiErrorKind =
  | "bad_request"
  | "precondition"
  | "rate_limited"
  | "forbidden"
  | "unavailable"
  | "other";

export type ApiErrorDescription = {
  kind: ApiErrorKind;
  title: string;
  message: string;
};

const TITLES: Record<ApiErrorKind, string> = {
  bad_request: "Check the value",
  precondition: "Cannot continue",
  rate_limited: "Rate limited",
  forbidden: "Not allowed",
  unavailable: "Speakeasy could not complete this right now",
  other: "Something went wrong",
};

const FALLBACK_MESSAGES: Record<ApiErrorKind, string> = {
  bad_request: "Speakeasy could not accept that value.",
  precondition: "This is not possible in the current state.",
  rate_limited: "Too many attempts. Wait a minute and try again.",
  forbidden: "You do not have permission to do this.",
  unavailable: "The service could not be reached. Try again shortly.",
  other: "The request failed. Try again.",
};

const KIND_BY_STATUS: Record<number, ApiErrorKind> = {
  400: "bad_request",
  409: "precondition",
  412: "precondition",
  429: "rate_limited",
  403: "forbidden",
  502: "unavailable",
  503: "unavailable",
  504: "unavailable",
};

function kindForStatus(status: number | undefined): ApiErrorKind {
  if (status === undefined) return "other";
  return KIND_BY_STATUS[status] ?? "other";
}

function readMessage(error: unknown): string | undefined {
  if (typeof error !== "object" || error === null) return undefined;
  const message = (error as { message?: unknown }).message;
  if (typeof message !== "string") return undefined;
  const trimmed = message.trim();
  if (trimmed === "" || trimmed.startsWith("API error occurred")) {
    return undefined;
  }
  return trimmed;
}

/** The API's own message for a failed request, if it sent one. */
export function apiErrorMessage(error: unknown): string | undefined {
  if (getHttpStatusCode(error) === undefined) return undefined;
  return readMessage(error);
}

/**
 * The API's own message from a failed raw `fetch` response, if it sent one.
 * Only client errors (4xx) count: a server fault's message names an internal
 * step, not something the user can act on. Reads a clone, so the caller can
 * still consume the body.
 */
export async function responseErrorMessage(
  response: Response,
): Promise<string | undefined> {
  if (response.status < 400 || response.status >= 500) return undefined;
  try {
    return readMessage(await response.clone().json());
  } catch {
    return undefined;
  }
}

/** Turn an SDK error into inline copy; the API's own message wins when it has one. */
export function describeApiError(error: unknown): ApiErrorDescription {
  const kind = kindForStatus(getHttpStatusCode(error));
  return {
    kind,
    title: TITLES[kind],
    message: readMessage(error) ?? FALLBACK_MESSAGES[kind],
  };
}
