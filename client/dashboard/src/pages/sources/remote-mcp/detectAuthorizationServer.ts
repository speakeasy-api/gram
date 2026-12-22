import { isNotFoundError } from "@/lib/errors";
import { buildUserSessionResourceSlug } from "@/lib/externalMcpUserSessions";
import { readableServiceNameFromUrl } from "@/lib/sources";
import type { Gram } from "@gram/client";
import type { RequestOptions } from "@gram/client/lib/sdks.js";
import type { CreateRemoteSessionIssuerForm } from "@gram/client/models/components/createremotesessionissuerform.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { RemoteSessionIssuerDraft } from "@gram/client/models/components/remotesessionissuerdraft.js";

/**
 * Which authorization server a remote MCP server's people sign in with, as
 * the server itself advertises it.
 *
 * - `existing`: the project already has that authorization server.
 * - `new`: it does not; `draft` holds its discovered metadata, ready to be
 *   added.
 * - `unavailable`: it could not be worked out, and `reason` says which step
 *   failed.
 */
export type DetectedAuthorizationServer =
  | { kind: "existing"; issuer: RemoteSessionIssuer }
  | { kind: "new"; draft: RemoteSessionIssuerDraft }
  | {
      kind: "unavailable";
      reason: DetectionFailure;
      advertisedIssuer?: string;
    };

export type DetectionFailure =
  /** The server advertises no OAuth protected-resource metadata. */
  | "no_metadata"
  /** Existing authorization servers could not be checked. */
  | "lookup_failed"
  /** The matching authorization server has no OAuth endpoints. */
  | "existing_incomplete"
  /** The authorization server's own metadata could not be fetched. */
  | "metadata_failed"
  /** The metadata named a different issuer than the server pointed at. */
  | "issuer_mismatch"
  /** The metadata lacks an endpoint required by the caller. */
  | "missing_endpoints";

export type DetectAuthorizationServerOptions = RequestOptions & {
  /** Only select an issuer that supports dynamic client registration. */
  requireRegistrationEndpoint?: boolean;
};

/**
 * Looks up the authorization server a remote MCP server advertises. A server
 * may advertise several: the first that can be used wins, and when none can,
 * the first one's failure is reported.
 */
export async function detectAuthorizationServer(
  client: Gram,
  remoteMcpServerId: string,
  options?: DetectAuthorizationServerOptions,
): Promise<DetectedAuthorizationServer> {
  let requireRegistrationEndpoint = false;
  let requestOptions: RequestOptions | undefined;
  if (options) {
    ({ requireRegistrationEndpoint = false, ...requestOptions } = options);
  }
  let advertised: string[] = [];
  try {
    const resource = await client.remoteMcp.discoverProtectedResourceMetadata(
      {
        discoverProtectedResourceMetadataRequestBody: { remoteMcpServerId },
      },
      undefined,
      requestOptions,
    );
    advertised = resource.available
      ? (resource.metadata?.authorizationServers ?? [])
          .map((server) => server.trim())
          .filter(Boolean)
      : [];
  } catch {
    advertised = [];
  }

  let firstFailure: DetectedAuthorizationServer | undefined;
  for (const authorizationServer of advertised) {
    const detected = await resolveAuthorizationServer(
      client,
      authorizationServer,
      requestOptions,
      requireRegistrationEndpoint,
    );
    if (detected.kind !== "unavailable") return detected;
    firstFailure ??= detected;
  }
  return firstFailure ?? { kind: "unavailable", reason: "no_metadata" };
}

/**
 * One advertised authorization server: an existing one first, since a saved
 * one carries what sign-in needs and a private issuer cannot be discovered
 * from the browser at all, then its metadata when the project does not have
 * it yet.
 */
async function resolveAuthorizationServer(
  client: Gram,
  authorizationServer: string,
  options: RequestOptions | undefined,
  requireRegistrationEndpoint: boolean,
): Promise<DetectedAuthorizationServer> {
  let issuer: RemoteSessionIssuer | null;
  try {
    issuer = await client.remoteSessionIssuers.get(
      { issuer: authorizationServer },
      undefined,
      options,
    );
  } catch (error) {
    if (!isNotFoundError(error)) {
      return { kind: "unavailable", reason: "lookup_failed" };
    }
    issuer = null;
  }
  if (issuer) {
    if (!issuer.authorizationEndpoint || !issuer.tokenEndpoint) {
      return { kind: "unavailable", reason: "existing_incomplete" };
    }
    if (!requireRegistrationEndpoint || issuer.registrationEndpoint) {
      return { kind: "existing", issuer };
    }

    // Saved metadata can predate the issuer enabling DCR. Refresh through the
    // dedicated endpoint so the discovered endpoint is persisted for the
    // registration request that follows.
    try {
      const refreshed = await client.remoteSessionIssuers.refreshMetadata(
        { riskIDRequestBody: { id: issuer.id } },
        undefined,
        options,
      );
      if (
        refreshed.issuer.authorizationEndpoint &&
        refreshed.issuer.tokenEndpoint &&
        refreshed.issuer.registrationEndpoint
      ) {
        return { kind: "existing", issuer: refreshed.issuer };
      }
      return { kind: "unavailable", reason: "missing_endpoints" };
    } catch {
      return { kind: "unavailable", reason: "metadata_failed" };
    }
  }

  return discoverIssuerDraft(
    client,
    authorizationServer,
    undefined,
    options,
    requireRegistrationEndpoint,
  );
}

// Retry only the exact issuer shown to the operator. Never send temporary
// credentials to other servers in the protected resource's advertised list.
export async function discoverIssuerDraft(
  client: Gram,
  authorizationServer: string,
  staticHeaders?: Record<string, string>,
  options?: RequestOptions,
  requireRegistrationEndpoint = false,
): Promise<DetectedAuthorizationServer> {
  let draft: RemoteSessionIssuerDraft;
  try {
    draft = await client.remoteSessionIssuers.fetchMetadata(
      {
        fetchIssuerMetadataRequestBody: {
          issuer: authorizationServer,
          staticHeaders,
        },
      },
      undefined,
      options,
    );
  } catch {
    return {
      kind: "unavailable",
      reason: "metadata_failed",
      advertisedIssuer: authorizationServer,
    };
  }
  // RFC 8414 requires the document to name the issuer it was fetched for. A
  // mismatch means the resource pointed at one authorization server and got
  // another's metadata, and the server is created from `draft.issuer`, so
  // accepting it would bind sign-in to whichever issuer the document claimed.
  // Exact equality, deliberately: no trailing-slash normalization, which
  // belongs to readers and not to a write like this.
  if (draft.issuer !== authorizationServer) {
    return { kind: "unavailable", reason: "issuer_mismatch" };
  }
  if (!draft.authorizationEndpoint || !draft.tokenEndpoint) {
    return { kind: "unavailable", reason: "missing_endpoints" };
  }
  if (requireRegistrationEndpoint && !draft.registrationEndpoint) {
    return { kind: "unavailable", reason: "missing_endpoints" };
  }
  return { kind: "new", draft };
}

/** The form that adds a discovered authorization server to the project. */
export function issuerFormFromDraft(
  draft: RemoteSessionIssuerDraft,
  baseSlug: string,
): CreateRemoteSessionIssuerForm {
  return {
    slug: buildUserSessionResourceSlug(baseSlug),
    issuer: draft.issuer,
    name: readableServiceNameFromUrl(draft.issuer) ?? undefined,
    authorizationEndpoint: draft.authorizationEndpoint,
    tokenEndpoint: draft.tokenEndpoint,
    registrationEndpoint: draft.registrationEndpoint,
    jwksUri: draft.jwksUri,
    scopesSupported: draft.scopesSupported ?? [],
    grantTypesSupported: draft.grantTypesSupported ?? [],
    authorizationGrantProfilesSupported:
      draft.authorizationGrantProfilesSupported ?? [],
    responseTypesSupported: draft.responseTypesSupported ?? [],
    tokenEndpointAuthMethodsSupported:
      draft.tokenEndpointAuthMethodsSupported ?? [],
    codeChallengeMethodsSupported:
      draft.codeChallengeMethodsSupported ?? undefined,
    clientIdMetadataDocumentSupported: draft.clientIdMetadataDocumentSupported,
    revocationEndpoint: draft.revocationEndpoint,
    serviceDocumentation: draft.serviceDocumentation,
    opPolicyUri: draft.opPolicyUri,
    opTosUri: draft.opTosUri,
    userinfoEndpoint: draft.userinfoEndpoint,
    introspectionEndpoint: draft.introspectionEndpoint,
    introspectionEndpointAuthMethodsSupported:
      draft.introspectionEndpointAuthMethodsSupported ?? undefined,
    idTokenSigningAlgValuesSupported:
      draft.idTokenSigningAlgValuesSupported ?? undefined,
    claimsSupported: draft.claimsSupported ?? undefined,
    backchannelLogoutSupported: draft.backchannelLogoutSupported,
    authorizationResponseIssParameterSupported:
      draft.authorizationResponseIssParameterSupported,
    oidc: draft.oidc,
    passthrough: draft.passthrough,
  };
}
