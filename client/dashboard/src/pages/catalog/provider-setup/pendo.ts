import type { State } from "./state";

export const pendoRegions = [
  { id: "us", name: "US", host: "app.pendo.io" },
  { id: "us1", name: "US1", host: "us1.app.pendo.io" },
  { id: "eu", name: "EU", host: "app.eu.pendo.io" },
  { id: "japan", name: "Japan", host: "app.jpn.pendo.io" },
  { id: "australia", name: "Australia", host: "app.au.pendo.io" },
] as const;

export function pendoConnection(values: Pick<State["values"], "pendoRegion">): {
  name: string;
  url: string;
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  authMethod: "none";
} | null {
  const region = pendoRegions.find(({ id }) => id === values.pendoRegion);
  if (!region) return null;
  const issuer = `https://${region.host}`;
  return {
    name: "Pendo",
    url: `${issuer}/mcp/v0/shttp`,
    issuer,
    authorizationEndpoint: `${issuer}/oauth/authorize`,
    tokenEndpoint: `${issuer}/oauth/v1/token`,
    authMethod: "none",
  };
}

export function pendoSelectionForUrl(
  value: string | undefined,
): Pick<State["values"], "pendoRegion"> | null {
  if (!value) return null;
  const region = pendoRegions.find(
    ({ host }) => value === `https://${host}/mcp/v0/shttp`,
  );
  return region ? { pendoRegion: region.id } : null;
}
