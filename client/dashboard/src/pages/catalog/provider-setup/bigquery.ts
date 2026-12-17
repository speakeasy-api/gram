export const BIGQUERY_CATALOGUE_ENTRY = "com.googleapis.bigquery/mcp";
export const BIGQUERY_MCP_URL = "https://bigquery.googleapis.com/mcp";
const BIGQUERY_ISSUER = "https://accounts.google.com";
const BIGQUERY_AUTHORIZATION_ENDPOINT =
  "https://accounts.google.com/o/oauth2/v2/auth";
const BIGQUERY_TOKEN_ENDPOINT = "https://oauth2.googleapis.com/token";
export const BIGQUERY_SCOPE = "https://www.googleapis.com/auth/bigquery";

export const bigQueryOAuth = {
  name: "Google BigQuery",
  issuer: BIGQUERY_ISSUER,
  authorizationEndpoint: BIGQUERY_AUTHORIZATION_ENDPOINT,
  tokenEndpoint: BIGQUERY_TOKEN_ENDPOINT,
  scopes: [BIGQUERY_SCOPE],
} as const;
