export const COMPUTE_ENGINE_CATALOGUE_ENTRY = "com.googleapis.compute/mcp";
export const COMPUTE_ENGINE_MCP_URL = "https://compute.googleapis.com/mcp";
const GOOGLE_ISSUER = "https://accounts.google.com";
const GOOGLE_AUTHORIZATION_ENDPOINT =
  "https://accounts.google.com/o/oauth2/v2/auth";
const GOOGLE_TOKEN_ENDPOINT = "https://oauth2.googleapis.com/token";
export const COMPUTE_ENGINE_SCOPE = "https://www.googleapis.com/auth/compute";

export const computeEngineOAuth = {
  name: "Google",
  issuer: GOOGLE_ISSUER,
  authorizationEndpoint: GOOGLE_AUTHORIZATION_ENDPOINT,
  tokenEndpoint: GOOGLE_TOKEN_ENDPOINT,
  scopes: [COMPUTE_ENGINE_SCOPE],
} as const;
