// @vitest-environment node
import { describe, expect, it } from "vitest";

import {
  apiErrorMessage,
  describeApiError,
  responseErrorMessage,
} from "./api-error";

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("describeApiError", () => {
  it("maps 412 to a precondition with the API message", () => {
    const described = describeApiError({
      statusCode: 412,
      message: "submit the Okta client id before verifying",
    });
    expect(described.kind).toBe("precondition");
    expect(described.message).toBe(
      "submit the Okta client id before verifying",
    );
  });

  it("treats 409 like a precondition", () => {
    expect(describeApiError({ statusCode: 409, message: "" }).kind).toBe(
      "precondition",
    );
  });

  it("maps 429 to rate limited and keeps the API message", () => {
    const described = describeApiError({
      statusCode: 429,
      message: "rate limit exceeded",
    });
    expect(described.kind).toBe("rate_limited");
    expect(described.message).toBe("rate limit exceeded");
  });

  it("maps 400 to a bad request", () => {
    const described = describeApiError({
      statusCode: 400,
      message: "client_id must be an Okta application client id",
    });
    expect(described.kind).toBe("bad_request");
    expect(described.title).toBe("Check the value");
  });

  it("maps 403 and 503 to their own kinds", () => {
    expect(describeApiError({ statusCode: 403, message: "" }).kind).toBe(
      "forbidden",
    );
    expect(describeApiError({ statusCode: 503, message: "" }).kind).toBe(
      "unavailable",
    );
    expect(describeApiError({ statusCode: 502, message: "" }).kind).toBe(
      "unavailable",
    );
    expect(describeApiError({ statusCode: 504, message: "" }).kind).toBe(
      "unavailable",
    );
  });

  it("falls back to fixed copy when the API message is empty or generic", () => {
    expect(describeApiError({ statusCode: 429, message: "  " }).message).toBe(
      "Too many attempts. Wait a minute and try again.",
    );
    expect(
      describeApiError({
        statusCode: 412,
        message: "API error occurred: {}",
      }).message,
    ).toBe("This is not possible in the current state.");
  });

  it("treats non-HTTP errors as other", () => {
    const described = describeApiError(new Error("network down"));
    expect(described.kind).toBe("other");
    expect(described.message).toBe("network down");
    expect(describeApiError(undefined).message).toBe(
      "The request failed. Try again.",
    );
  });
});

describe("apiErrorMessage", () => {
  it("returns the API's message for a response error", () => {
    expect(
      apiErrorMessage({ statusCode: 412, message: "Plugin packages can't." }),
    ).toBe("Plugin packages can't.");
  });

  it("returns nothing for a dump, an empty message, or a non-API error", () => {
    expect(
      apiErrorMessage({ statusCode: 500, message: "API error occurred: {}" }),
    ).toBeUndefined();
    expect(apiErrorMessage({ statusCode: 412, message: " " })).toBeUndefined();
    expect(apiErrorMessage(new TypeError("Failed to fetch"))).toBeUndefined();
  });
});

describe("responseErrorMessage", () => {
  it("returns the API's message for a client error and leaves the body readable", async () => {
    const response = jsonResponse(400, {
      name: "bad_request",
      message: "Observability is turned off for this project.",
    });
    expect(await responseErrorMessage(response)).toBe(
      "Observability is turned off for this project.",
    );
    expect(await response.json()).toMatchObject({ name: "bad_request" });
  });

  it("returns nothing for a server fault, a success, or a body without a message", async () => {
    expect(
      await responseErrorMessage(
        jsonResponse(500, { message: "persist hooks api key" }),
      ),
    ).toBeUndefined();
    expect(
      await responseErrorMessage(jsonResponse(200, { message: "ok" })),
    ).toBeUndefined();
    expect(
      await responseErrorMessage(new Response("not json", { status: 400 })),
    ).toBeUndefined();
    expect(
      await responseErrorMessage(jsonResponse(412, { message: " " })),
    ).toBeUndefined();
  });
});
