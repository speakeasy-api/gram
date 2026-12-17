// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  BIGQUERY_CATALOGUE_ENTRY,
  BIGQUERY_MCP_URL,
  BIGQUERY_SCOPE,
  bigQueryOAuth,
} from "./bigquery";

describe("Google BigQuery provider contract", () => {
  it("uses the approved catalogue entry and fixed endpoint", () => {
    expect(BIGQUERY_CATALOGUE_ENTRY).toBe("com.googleapis.bigquery/mcp");
    expect(BIGQUERY_MCP_URL).toBe("https://bigquery.googleapis.com/mcp");
  });

  it("uses Google's OAuth endpoints and exact BigQuery scope", () => {
    expect(bigQueryOAuth).toEqual({
      name: "Google BigQuery",
      issuer: "https://accounts.google.com",
      authorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
      tokenEndpoint: "https://oauth2.googleapis.com/token",
      scopes: ["https://www.googleapis.com/auth/bigquery"],
    });
    expect(BIGQUERY_SCOPE).toBe("https://www.googleapis.com/auth/bigquery");
  });
});
