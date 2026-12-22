import { useSdkClient } from "@/contexts/Sdk";
import { useMutation } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  discoveredFromDraft,
  type DiscoveredEndpoints,
} from "./issuerFormUtils";

// Initial form values for the Issuer URL + endpoint fields. Pass `null` for
// the Attach sheet (everything starts blank); pass the loaded record's values
// in the Modify sheet so the snapshot is seeded with the saved state.
export type UseIssuerDiscoveryInitial = {
  issuerUrl: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  registrationEndpoint: string;
  jwksUri: string;
  scopesSupported: string[];
  grantTypesSupported: string[];
  authorizationGrantProfilesSupported: string[];
  responseTypesSupported: string[];
  tokenEndpointAuthMethodsSupported: string[];
  // Null when the saved record has never had the field captured; preserved
  // as-is so the seeded snapshot round-trips it untouched.
  codeChallengeMethodsSupported: string[] | null;
  clientIdMetadataDocumentSupported: boolean;
  revocationEndpoint: string;
  serviceDocumentation: string;
  opPolicyUri: string;
  opTosUri: string;
  userinfoEndpoint: string;
  introspectionEndpoint: string;
  // Null when never captured, same as codeChallengeMethodsSupported.
  introspectionEndpointAuthMethodsSupported: string[] | null;
  idTokenSigningAlgValuesSupported: string[] | null;
  claimsSupported: string[] | null;
  backchannelLogoutSupported: boolean | null;
  authorizationResponseIssParameterSupported: boolean | null;
} | null;

// Which tier's fetchMetadata endpoint the hook calls. All three return the same
// draft; they differ in what they authorize against.
//
// "project" requires an active project and is right for the per-MCP-server
// authentication sheets, which always operate inside one. "organization"
// requires org:admin and no project at all, which is what the org-admin
// Authorization Servers surfaces need: an organization-level issuer has no project
// to authorize against, so calling the project endpoint there authorized
// against whichever project happened to be active in the session. "platform"
// requires the platform-admin flag and no tenant at all, for the platform
// catalog — a global issuer belongs to no organization, so the org endpoint
// would authorize against whichever org the admin happened to be viewing.
type UseIssuerDiscoveryScope = "project" | "organization" | "platform";

// Options controlling how `initial` seeds the hook.
export type UseIssuerDiscoveryOptions = {
  // When false, seed the field values from `initial` but NOT the discovered
  // snapshot, so a save sends discovered metadata only after a new discovery.
  // Defaults to true.
  seedSnapshot?: boolean;
  // Defaults to "project" — the sheets that predate the organization-scoped
  // endpoint all live inside a project.
  scope?: UseIssuerDiscoveryScope;
};

// Encapsulates the Issuer URL + 4 endpoint state, the metadata snapshot, and the
// discovery RPC call. useAutomaticIssuerDiscovery decides when to run it. The
// forms compose their own slug / credentials / override state on top.
function useIssuerDiscoveryImpl(
  initial: UseIssuerDiscoveryInitial,
  options?: UseIssuerDiscoveryOptions,
) {
  const client = useSdkClient();
  const seedSnapshot = options?.seedSnapshot ?? true;
  const scope = options?.scope ?? "project";

  const [issuerUrl, setIssuerUrl] = useState(initial?.issuerUrl ?? "");
  // Tracks the latest Issuer URL so an in-flight discovery's onSuccess can tell
  // whether its result is still relevant — the operator may have edited the URL
  // (or reopened the sheet) while the request was in flight.
  const issuerUrlRef = useRef(issuerUrl);
  issuerUrlRef.current = issuerUrl;
  const [authorizationEndpoint, setAuthorizationEndpoint] = useState(
    initial?.authorizationEndpoint ?? "",
  );
  const [tokenEndpoint, setTokenEndpoint] = useState(
    initial?.tokenEndpoint ?? "",
  );
  const [registrationEndpoint, setRegistrationEndpoint] = useState(
    initial?.registrationEndpoint ?? "",
  );
  const [jwksUri, setJwksUri] = useState(initial?.jwksUri ?? "");
  const [discoveredSnapshot, setDiscoveredSnapshot] =
    useState<DiscoveredEndpoints | null>(() =>
      initial && seedSnapshot
        ? {
            url: initial.issuerUrl,
            authorizationEndpoint: initial.authorizationEndpoint,
            tokenEndpoint: initial.tokenEndpoint,
            registrationEndpoint: initial.registrationEndpoint,
            jwksUri: initial.jwksUri,
            scopesSupported: initial.scopesSupported,
            grantTypesSupported: initial.grantTypesSupported,
            authorizationGrantProfilesSupported:
              initial.authorizationGrantProfilesSupported,
            responseTypesSupported: initial.responseTypesSupported,
            tokenEndpointAuthMethodsSupported:
              initial.tokenEndpointAuthMethodsSupported,
            codeChallengeMethodsSupported:
              initial.codeChallengeMethodsSupported,
            clientIdMetadataDocumentSupported:
              initial.clientIdMetadataDocumentSupported,
            revocationEndpoint: initial.revocationEndpoint,
            serviceDocumentation: initial.serviceDocumentation,
            opPolicyUri: initial.opPolicyUri,
            opTosUri: initial.opTosUri,
            userinfoEndpoint: initial.userinfoEndpoint,
            introspectionEndpoint: initial.introspectionEndpoint,
            introspectionEndpointAuthMethodsSupported:
              initial.introspectionEndpointAuthMethodsSupported,
            idTokenSigningAlgValuesSupported:
              initial.idTokenSigningAlgValuesSupported,
            claimsSupported: initial.claimsSupported,
            backchannelLogoutSupported: initial.backchannelLogoutSupported,
            authorizationResponseIssParameterSupported:
              initial.authorizationResponseIssParameterSupported,
          }
        : null,
    );
  const [discoverRan, setDiscoverRan] = useState(false);

  const headerRevision = useRef(0);
  const discoverMutation = useMutation({
    gcTime: 0,
    mutationFn: async ({
      url,
      staticHeaders,
    }: {
      url: string;
      revision: number;
      staticHeaders?: Record<string, string>;
    }): Promise<DiscoveredEndpoints> => {
      // Returned from the switch rather than assigned in it so the union stays
      // exhaustive: a fourth scope becomes a compile error here instead of
      // silently falling through to the project endpoint.
      const fetchDraft = () => {
        switch (scope) {
          case "platform":
            return client.adminRemoteSessions.fetchGlobalIssuerMetadata({
              fetchGlobalIssuerMetadataRequestBody: { issuer: url },
            });
          case "organization":
            return client.organizationRemoteSessionIssuers.fetchMetadata({
              fetchIssuerMetadataRequestBody: { issuer: url, staticHeaders },
            });
          case "project":
            return client.remoteSessionIssuers.fetchMetadata({
              fetchIssuerMetadataRequestBody: { issuer: url, staticHeaders },
            });
        }
      };
      return discoveredFromDraft(url, await fetchDraft());
    },
    onSuccess: (snapshot, { revision }) => {
      if (revision !== headerRevision.current) return;
      // Discard a stale discovery whose URL no longer matches the field so we
      // never apply one issuer's endpoints to another's URL.
      if (snapshot.url !== issuerUrlRef.current.trim()) return;
      setAuthorizationEndpoint(snapshot.authorizationEndpoint);
      setTokenEndpoint(snapshot.tokenEndpoint);
      setRegistrationEndpoint(snapshot.registrationEndpoint);
      setJwksUri(snapshot.jwksUri);
      setDiscoveredSnapshot(snapshot);
      setDiscoverRan(true);
    },
    // Replaces the default error toast: the Endpoints section shows the reason,
    // and nobody asked for this lookup.
    onError: () => {},
  });

  const discoverError = discoverMutation.error
    ? discoverMutation.error instanceof Error
      ? discoverMutation.error.message
      : "Discovery failed against this issuer URL."
    : null;
  const { reset: resetDiscoverMutation } = discoverMutation;
  const clearDiscoverError = useCallback(() => {
    resetDiscoverMutation();
  }, [resetDiscoverMutation]);

  // Whether the endpoints in the form were read from the metadata of the URL in
  // the form. A document missing either endpoint can't be used for sign-in and
  // is never saved by a refresh, so those stay for the operator to fill in.
  const readMetadata =
    discoverRan && discoveredSnapshot?.url === issuerUrl.trim();
  const endpointsDiscovered =
    readMetadata &&
    !!discoveredSnapshot.authorizationEndpoint &&
    !!discoveredSnapshot.tokenEndpoint;
  const discoverProblem =
    readMetadata && !endpointsDiscovered
      ? "The metadata doesn't list both an authorization and a token endpoint."
      : discoverError;

  const { mutate: triggerDiscover } = discoverMutation;
  const runDiscover = useCallback(
    (url: string, staticHeaders?: Record<string, string>) => {
      const trimmed = url.trim();
      if (!trimmed) return;
      triggerDiscover({
        url: trimmed,
        staticHeaders,
        revision: headerRevision.current,
      });
    },
    [triggerDiscover],
  );

  // Clears the endpoints and the metadata snapshot when the URL changes, so the
  // form never shows one issuer's endpoints under another's URL. Pass the saved
  // values when the URL goes back to the saved one: nothing is looked up there,
  // so cleared fields would stay blank and a save would wipe the record.
  const resetEndpointState = useCallback(
    (
      saved?: Pick<
        DiscoveredEndpoints,
        | "authorizationEndpoint"
        | "tokenEndpoint"
        | "registrationEndpoint"
        | "jwksUri"
      > & { discoveredSnapshot: DiscoveredEndpoints | null },
    ) => {
      setAuthorizationEndpoint(saved?.authorizationEndpoint ?? "");
      setTokenEndpoint(saved?.tokenEndpoint ?? "");
      setRegistrationEndpoint(saved?.registrationEndpoint ?? "");
      setJwksUri(saved?.jwksUri ?? "");
      setDiscoveredSnapshot(saved?.discoveredSnapshot ?? null);
      setDiscoverRan(false);
    },
    [],
  );

  function invalidateHeaderDiscovery() {
    headerRevision.current++;
    resetDiscoverMutation();
    // Preserve manual entries and persisted endpoints. Only revert fields
    // supplied by a discovery against the previous header draft.
    if (discoverRan && discoveredSnapshot) {
      const saved = initial?.issuerUrl === issuerUrl.trim() ? initial : null;
      if (authorizationEndpoint === discoveredSnapshot.authorizationEndpoint)
        setAuthorizationEndpoint(saved?.authorizationEndpoint ?? "");
      if (tokenEndpoint === discoveredSnapshot.tokenEndpoint)
        setTokenEndpoint(saved?.tokenEndpoint ?? "");
      if (registrationEndpoint === discoveredSnapshot.registrationEndpoint)
        setRegistrationEndpoint(saved?.registrationEndpoint ?? "");
      if (jwksUri === discoveredSnapshot.jwksUri)
        setJwksUri(saved?.jwksUri ?? "");
    }
    setDiscoveredSnapshot(null);
    setDiscoverRan(false);
  }

  // Intentionally narrow: setDiscoveredSnapshot and discoverRan stay
  // internal. Parents drive snapshot transitions via runDiscover /
  // resetEndpointState, and read endpointsDiscovered and discoverProblem rather
  // than discoverRan directly. Keeping these out of the return type prevents
  // callers from bypassing the state machine.
  return {
    issuerUrl,
    setIssuerUrl,
    authorizationEndpoint,
    setAuthorizationEndpoint,
    tokenEndpoint,
    setTokenEndpoint,
    registrationEndpoint,
    setRegistrationEndpoint,
    jwksUri,
    setJwksUri,
    discoveredSnapshot,
    discoverProblem,
    discoverPending: discoverMutation.isPending,
    clearDiscoverError,
    runDiscover,
    resetEndpointState,
    invalidateHeaderDiscovery,
    endpointsDiscovered,
  };
}

export function useIssuerDiscovery(
  initial: UseIssuerDiscoveryInitial,
  options?: UseIssuerDiscoveryOptions,
): ReturnType<typeof useIssuerDiscoveryImpl> {
  return useIssuerDiscoveryImpl(initial, options);
}

// Long enough that a URL or header value is rarely read half-typed.
const DISCOVERY_DELAY_MS = 600;

function isHttpUrl(value: string): boolean {
  const url = URL.parse(value);
  return !!url?.hostname && /^https?:$/.test(url.protocol);
}

/**
 * Reads an issuer's metadata whenever its URL or headers change, and says
 * whether the endpoints are the issuer's to set. A refresh replaces endpoints
 * with the published ones, so they are only editable when none could be read.
 */
export function useAutomaticIssuerDiscovery(
  discovery: ReturnType<typeof useIssuerDiscoveryImpl>,
  {
    enabled,
    headers,
    headersValid,
    saved,
  }: {
    enabled: boolean;
    headers?: Record<string, string>;
    headersValid: boolean;
    /** Not read here: saving re-reads it with the saved headers. */
    saved?: {
      issuerUrl: string;
      endpointsFromMetadata?: boolean;
      metadataLastError?: string;
    };
  },
): {
  /** The answer isn't in yet, so the form shouldn't be submitted. */
  checking: boolean;
  /** The endpoints come from the metadata and can't be edited. */
  fromMetadata: boolean;
  /** Why the endpoints have to be typed. */
  problem: string | null;
  retry: (() => void) | undefined;
} {
  const { runDiscover, endpointsDiscovered, discoverProblem, discoverPending } =
    discovery;
  const url = discovery.issuerUrl.trim();
  const isSaved = saved !== undefined && url === saved.issuerUrl.trim();
  const wanted = enabled && !isSaved && headersValid && isHttpUrl(url);
  // Header values are compared by content: the object is new on every render.
  const request = wanted ? JSON.stringify([url, headers]) : null;

  const run = useCallback(() => {
    if (request === null) return;
    const [target, values] = JSON.parse(request) as [
      string,
      Record<string, string> | null,
    ];
    runDiscover(target, values ?? undefined);
  }, [request, runDiscover]);

  // Runs whenever there is no answer, not only when the request changes: an edit
  // that leaves the request the same, like a trailing space, also clears it.
  const checking = wanted && !endpointsDiscovered && !discoverProblem;
  const unasked = checking && !discoverPending;
  useEffect(() => {
    if (!unasked) return;
    const timer = window.setTimeout(run, DISCOVERY_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [run, unasked]);

  if (isSaved) {
    return {
      checking: false,
      fromMetadata: endpointsDiscovered || !!saved.endpointsFromMetadata,
      problem:
        endpointsDiscovered || saved.endpointsFromMetadata
          ? null
          : (saved.metadataLastError ?? null),
      retry: undefined,
    };
  }
  return {
    checking,
    fromMetadata: endpointsDiscovered,
    problem: discoverProblem,
    retry: wanted && discoverProblem ? run : undefined,
  };
}
