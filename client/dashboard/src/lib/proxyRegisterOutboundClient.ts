export type AuthedFetch = (
  endpoint: string,
  opts: RequestInit,
) => Promise<Response>;

export type ProxyRegisteredClient = {
  clientId: string;
  clientSecret: string;
  tokenEndpointAuthMethod: string | null;
  /** RFC 3339 client_id_issued_at the issuer reported, if any. */
  clientIdIssuedAt: string | null;
  /** RFC 3339 client_secret_expires_at the issuer reported, if any. */
  clientSecretExpiresAt: string | null;
};

// The proxy resolves project issuers and the organization issuers every
// project shares. Platform issuers have neither ID and never carry headers.
// Project issuers may lack an organization ID. The proxy accepts only one
// routing ID, so a tunneled issuer sends its tunnel instead.
export function directRegistrationIssuerId(
  issuer:
    | {
        id: string;
        projectId?: string;
        organizationId?: string;
        tunneledMcpServerId?: string;
      }
    | undefined,
): string | undefined {
  if (!issuer || issuer.tunneledMcpServerId) return undefined;
  return issuer.projectId || issuer.organizationId ? issuer.id : undefined;
}

export type ProxyRegisterUpstreamClientInput = {
  registrationEndpoint: string;
  /** Saved project or organization issuer whose registration endpoint is being used. */
  remoteSessionIssuerId?: string;
  scope?: string;
  tokenEndpointAuthMethod?: string;
  tunneledMcpServerId?: string;
  projectSlug?: string;
};

export class ProxyRegistrationError extends Error {
  readonly title: string;

  constructor(status: number, message?: string) {
    const title = `Registration failed (HTTP ${status})`;
    super(message ?? title);
    this.name = "ProxyRegistrationError";
    this.title = title;
  }
}

export async function proxyRegisterOutboundClient(
  authedFetch: AuthedFetch,
  input: ProxyRegisterUpstreamClientInput,
  { signal }: { signal?: AbortSignal } = {},
): Promise<ProxyRegisteredClient> {
  const body: Record<string, unknown> = {
    registration_endpoint: input.registrationEndpoint,
  };
  if (input.scope !== undefined) body.scope = input.scope;
  if (input.tokenEndpointAuthMethod !== undefined) {
    body.token_endpoint_auth_method = input.tokenEndpointAuthMethod;
  }
  if (input.tunneledMcpServerId !== undefined) {
    body.tunneled_mcp_server_id = input.tunneledMcpServerId;
  } else if (input.remoteSessionIssuerId !== undefined) {
    body.remote_session_issuer_id = input.remoteSessionIssuerId;
  }

  const response = await authedFetch("/oauth/proxy-register", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(input.projectSlug ? { "gram-project": input.projectSlug } : {}),
    },
    body: JSON.stringify(body),
    signal,
    ...(import.meta.env.DEV ? { credentials: "include" } : {}),
  });

  if (!response.ok) {
    const message = await registrationErrorMessage(response);
    throw new ProxyRegistrationError(response.status, message ?? undefined);
  }

  const result = (await response.json()) as {
    client_id?: string;
    client_secret?: string;
    token_endpoint_auth_method?: string;
    client_id_issued_at?: string;
    client_secret_expires_at?: string;
  };

  if (!result.client_id) {
    throw new Error("The Authorization Server did not return a client_id");
  }

  return {
    clientId: result.client_id,
    clientSecret: result.client_secret ?? "",
    tokenEndpointAuthMethod: result.token_endpoint_auth_method ?? null,
    clientIdIssuedAt: result.client_id_issued_at ?? null,
    clientSecretExpiresAt: result.client_secret_expires_at ?? null,
  };
}

/**
 * The lifecycle stamps a create form carries for a dynamically registered
 * client, so the server can track the registration's expiry and re-register
 * it in place at the issuer's registration endpoint when the issuer forgets
 * it.
 */
export type RegistrationProvenance = {
  clientIdIssuedAt?: Date;
  clientSecretExpiresAt?: Date;
};

export function registrationProvenance(
  registered: ProxyRegisteredClient,
): RegistrationProvenance {
  return {
    clientIdIssuedAt: registered.clientIdIssuedAt
      ? new Date(registered.clientIdIssuedAt)
      : undefined,
    clientSecretExpiresAt: registered.clientSecretExpiresAt
      ? new Date(registered.clientSecretExpiresAt)
      : undefined,
  };
}

// registrationErrorMessage pulls the most actionable message out of a failed
// /oauth/proxy-register response. The backend passes an upstream 4xx through as
// a bad request whose `Message` already carries the upstream
// error/error_description; some responses may instead surface the raw RFC 7591
// `error_description`/`error`.
async function registrationErrorMessage(
  response: Response,
): Promise<string | null> {
  let body: unknown;
  try {
    body = await response.json();
  } catch {
    return null;
  }

  if (body && typeof body === "object") {
    const record = body as Record<string, unknown>;
    for (const key of [
      "Message",
      "message",
      "error_description",
      "error",
    ] as const) {
      const value = record[key];
      if (typeof value === "string" && value.trim()) return value;
    }
  }
  return null;
}
