import { CreateRemoteSessionClientFormTokenEndpointAuthMethod } from "@gram/client/models/components/createremotesessionclientform.js";
import type { RemoteSessionIssuerDraft } from "@gram/client/models/components/remotesessionissuerdraft.js";

// Snapshot of the issuer + RFC 8414 metadata for a given Issuer URL. Created
// fresh on every successful discovery and seeded from saved records in the
// Modify sheet. Drives the Discover/Reset slot and the URL-change reset.
export type DiscoveredEndpoints = {
  url: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  registrationEndpoint: string;
  jwksUri: string;
  scopesSupported: string[];
  grantTypesSupported: string[];
  // RFC 7523bis profiles; the ID-JAG profile gates identity chaining.
  authorizationGrantProfilesSupported: string[];
  responseTypesSupported: string[];
  tokenEndpointAuthMethodsSupported: string[];
  // PKCE methods (RFC 8414 code_challenge_methods_supported). Unlike the
  // arrays above this is tri-state, mirroring the nullable column: null means
  // the saved record was never captured, and it must round-trip as null so a
  // settings save does not turn "never captured" into "advertises no methods"
  // (an empty array — a refusal state under future PKCE enforcement). A
  // fresh-discovery snapshot is never null: an omitted field captures as [].
  codeChallengeMethodsSupported: string[] | null;
  // OAuth CIMD draft capability parsed from the discovery document: whether the
  // issuer accepts a Client ID Metadata Document URL as client_id. Persisted on
  // create/update so the CIMD client type can be offered for this issuer.
  clientIdMetadataDocumentSupported: boolean;
  // RFC 7009 revocation endpoint parsed from the discovery document. Carried
  // through create/update but not rendered as an input, like the capability
  // arrays above and the documentation URLs below: an operator never needs to
  // hand-write it, and re-running discovery is the way to correct a stale one.
  // An empty string means the issuer advertised none, which is common — the
  // sessions minted against such an issuer simply revoke locally.
  revocationEndpoint: string;
  // RFC 8414 documentation URLs parsed from the discovery document. An empty
  // string means the issuer advertised nothing usable — the update payload sends
  // it through verbatim, which the server reads as "clear to NULL", so a URL the
  // issuer stopped advertising does not linger.
  serviceDocumentation: string;
  opPolicyUri: string;
  opTosUri: string;
  // OIDC userinfo / RFC 7662 introspection endpoints; "" = not advertised.
  userinfoEndpoint: string;
  introspectionEndpoint: string;
  // Tri-state like codeChallengeMethodsSupported: null = never captured.
  introspectionEndpointAuthMethodsSupported: string[] | null;
  idTokenSigningAlgValuesSupported: string[] | null;
  claimsSupported: string[] | null;
  backchannelLogoutSupported: boolean | null;
  authorizationResponseIssParameterSupported: boolean | null;
};

// Matches the OAuth Proxy wizard's parseScopes helper: split on commas, trim,
// drop empties. Kept local rather than imported across feature folders so the
// authentication module stays self-contained.
export function parseScopes(raw: string): string[] {
  return raw
    .split(",")
    .map((scope) => scope.trim())
    .filter((scope) => scope.length > 0);
}

// DCR callers leave private_key_jwt disabled because a newly registered client
// cannot already have Speakeasy's JWKS attached. Existing-client settings opt in
// after the key set has been attached through its dedicated endpoint.
export function narrowTokenEndpointAuthMethod(
  value: string | null | undefined,
  allowPrivateKeyJwt = false,
): CreateRemoteSessionClientFormTokenEndpointAuthMethod | undefined {
  if (
    value ===
      CreateRemoteSessionClientFormTokenEndpointAuthMethod.ClientSecretBasic ||
    value ===
      CreateRemoteSessionClientFormTokenEndpointAuthMethod.ClientSecretPost ||
    value === CreateRemoteSessionClientFormTokenEndpointAuthMethod.None ||
    (allowPrivateKeyJwt &&
      value ===
        CreateRemoteSessionClientFormTokenEndpointAuthMethod.PrivateKeyJwt)
  ) {
    return value;
  }
  return undefined;
}

export function isPrivateKeyJwtAuthMethod(
  method: CreateRemoteSessionClientFormTokenEndpointAuthMethod | "",
): boolean {
  return (
    method ===
    CreateRemoteSessionClientFormTokenEndpointAuthMethod.PrivateKeyJwt
  );
}

// The server retains an existing secret when this update omits clientSecret.
// Never rotate a dormant secret while private_key_jwt is selected, even if a
// value was typed before switching authentication methods in the form.
export function clientSecretUpdateValue(
  method: CreateRemoteSessionClientFormTokenEndpointAuthMethod | "",
  secret: string,
): string | undefined {
  if (isPrivateKeyJwtAuthMethod(method)) return undefined;
  return secret.trim() || undefined;
}

// Derive a unique slug from the Issuer URL's hostname. Mirrors the hyphen-style
// transform an operator would reasonably hand-write so the auto-filled value
// looks natural. Returns null for unparseable URLs — callers keep the prior slug
// in that case so partial typing doesn't blow it away.
export function deriveSlugFromUrl(url: string): string | null {
  const trimmed = url.trim();
  if (!trimmed) return null;
  try {
    const host = new URL(trimmed).hostname;
    if (!host) return null;
    const slug = host
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "");
    return slug || null;
  } catch {
    return null;
  }
}

// Derive a default Display name from the Issuer URL's hostname. Unlike the slug
// transform this keeps the hostname human-readable (no hyphenation/lowercasing).
// Returns null for unparseable URLs so callers leave the prior value intact while
// a partial URL is being typed.
export function deriveNameFromUrl(url: string): string | null {
  const trimmed = url.trim();
  if (!trimmed) return null;
  try {
    const host = new URL(trimmed).hostname;
    return host || null;
  } catch {
    return null;
  }
}

// ClientType selects how a new remote_session_client is created. It is a
// UI-only choice that routes to the matching create endpoint: DCR proxies a
// registration to obtain credentials, Manual takes caller-supplied
// credentials, and CIMD (Client ID Metadata Document) creates a
// credential-less client whose client_id is a Speakeasy-hosted document URL.
export type ClientType = "dcr" | "manual" | "cimd";

export const TUNNELED_DCR_PERMISSION_MESSAGE =
  "Dynamic client registration through this authorization server's tunnel requires platform admin access. Use Manual, or CIMD when supported.";

export function dynamicClientRegistrationAvailability({
  registrationEndpoint,
  tunneled,
  isPlatformAdmin,
}: {
  registrationEndpoint: string | null | undefined;
  tunneled: boolean;
  isPlatformAdmin: boolean;
}): { available: boolean; permissionRestricted: boolean } {
  const hasRegistrationEndpoint = !!registrationEndpoint?.trim();
  const permissionRestricted =
    hasRegistrationEndpoint && tunneled && !isPlatformAdmin;
  return {
    available: hasRegistrationEndpoint && !permissionRestricted,
    permissionRestricted,
  };
}

export const CLIENT_TYPE_LABELS: Record<ClientType, string> = {
  dcr: "Dynamic Client Registration (DCR)",
  cimd: "Client ID Metadata Document (CIMD)",
  manual: "Manual",
};

// The selectable client types for an issuer. DCR and CIMD appear only when the
// issuer supports them; Manual is always available. The first entry is the
// default — an automatic type (CIMD, then DCR) when one is available, so the
// recommended path stays pre-selected while remaining switchable.
export function availableClientTypes({
  dcrAvailable,
  cimdAvailable,
}: {
  dcrAvailable: boolean;
  cimdAvailable: boolean;
}): ClientType[] {
  const types: ClientType[] = [];
  if (cimdAvailable) types.push("cimd");
  if (dcrAvailable) types.push("dcr");
  types.push("manual");
  return types;
}

// Help text shown under the Client Type selector. It explains the active type
// and, in Manual mode, points at DCR when the issuer supports it.
export function clientTypeHelp(
  clientType: ClientType,
  available: ClientType[],
): string {
  switch (clientType) {
    case "dcr":
      return "A registration endpoint (RFC 7591) is configured, so the platform can automatically register a client on save. You can also choose to manually define an existing client.";
    case "cimd":
      return "The issuer supports Client ID Metadata Documents, so the platform hosts a public document and uses its URL as the client_id. No credentials are stored; the issuer authenticates the client by dereferencing that URL.";
    case "manual": {
      let help =
        "The platform acts as an OAuth client against the Authorization Server. Register a client with the issuer out-of-band and paste the credentials here.";
      if (available.includes("dcr")) {
        help +=
          " You can also choose Dynamic Client Registration (DCR) to register a client automatically.";
      }
      return help;
    }
  }
}

// legacyCallbackURL is the callback clients registered before
// /mcp/remote_login_callback existed, on the same origin as the client's
// current callbackURL (the server reports it per client, since a client keeps
// the origin it was registered with). The server still mounts it and forwards
// into the current callback, for clients in legacy callback compatibility mode.
export function legacyCallbackURL(callbackURL: string): string {
  // Swap only the path: URL.origin would drop an explicit default port the
  // server keeps.
  return callbackURL.replace(
    /\/mcp\/remote_login_callback$/,
    "/oauth/callback",
  );
}

/** The snapshot a fresh discovery of `url` captured from its metadata. */
export function discoveredFromDraft(
  url: string,
  draft: RemoteSessionIssuerDraft,
): DiscoveredEndpoints {
  return {
    url,
    authorizationEndpoint: draft.authorizationEndpoint ?? "",
    tokenEndpoint: draft.tokenEndpoint ?? "",
    registrationEndpoint: draft.registrationEndpoint ?? "",
    jwksUri: draft.jwksUri ?? "",
    scopesSupported: draft.scopesSupported ?? [],
    grantTypesSupported: draft.grantTypesSupported ?? [],
    authorizationGrantProfilesSupported:
      draft.authorizationGrantProfilesSupported ?? [],
    responseTypesSupported: draft.responseTypesSupported ?? [],
    tokenEndpointAuthMethodsSupported:
      draft.tokenEndpointAuthMethodsSupported ?? [],
    // Discovery ran, so a document that omits the field captures as [] —
    // never null, which is reserved for "never captured" seeded records.
    codeChallengeMethodsSupported: draft.codeChallengeMethodsSupported ?? [],
    clientIdMetadataDocumentSupported: draft.clientIdMetadataDocumentSupported,
    revocationEndpoint: draft.revocationEndpoint ?? "",
    serviceDocumentation: draft.serviceDocumentation ?? "",
    opPolicyUri: draft.opPolicyUri ?? "",
    opTosUri: draft.opTosUri ?? "",
    userinfoEndpoint: draft.userinfoEndpoint ?? "",
    introspectionEndpoint: draft.introspectionEndpoint ?? "",
    introspectionEndpointAuthMethodsSupported:
      draft.introspectionEndpointAuthMethodsSupported ?? [],
    idTokenSigningAlgValuesSupported:
      draft.idTokenSigningAlgValuesSupported ?? [],
    claimsSupported: draft.claimsSupported ?? [],
    backchannelLogoutSupported: draft.backchannelLogoutSupported,
    authorizationResponseIssParameterSupported:
      draft.authorizationResponseIssParameterSupported,
  };
}
