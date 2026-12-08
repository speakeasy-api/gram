import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { CfWorkerJsonSchemaValidator } from "@modelcontextprotocol/sdk/validation/cfworker";

import type { ToolAnnotation } from "@/components/tool-selection/annotations";
import { isToolAnnotation } from "@/components/tool-selection/annotations";
import { isRecord } from "./prefill";

export interface ConsentTool {
  name: string;
  annotations: ToolAnnotation[];
  /** The gateway member server the tool comes from; absent on single servers. */
  source?: string;
}

export interface RoleHiddenTools {
  /** Full count of tools the caller's role hides from this inventory. */
  count: number;
  /** Hidden tool names; the server caps the list, so it may trail count. */
  names: string[];
}

export interface ConsentInventory {
  tools: ConsentTool[];
  roleHiddenTools: RoleHiddenTools;
}

/**
 * Parses the server-rendered gateway capture. Every tool is validated, so a
 * malformed bootstrap fails initialization (approval stays disabled and the
 * page offers a reload) instead of reaching the picker and crashing it.
 */
export function parseGatewayInventoryBootstrap(
  raw: string | undefined,
): (ConsentInventory & { attempt: string }) | null {
  let value: unknown;
  try {
    value = JSON.parse(raw ?? "");
  } catch {
    return null;
  }
  if (
    !isRecord(value) ||
    typeof value.attempt !== "string" ||
    value.attempt === "" ||
    !Array.isArray(value.tools)
  )
    return null;
  const tools: ConsentTool[] = [];
  const seen = new Set<string>();
  for (const entry of value.tools) {
    if (!isRecord(entry)) return null;
    const { name, annotations, source } = entry;
    if (typeof name !== "string" || name === "" || seen.has(name)) return null;
    if (!Array.isArray(annotations) || !annotations.every(isToolAnnotation))
      return null;
    if (source !== undefined && typeof source !== "string") return null;
    seen.add(name);
    tools.push({
      name,
      annotations,
      ...(source ? { source } : {}),
    });
  }
  return {
    attempt: value.attempt,
    tools,
    roleHiddenTools: { count: 0, names: [] },
  };
}

/**
 * A failed consent transport response carries this header when the named
 * connection's card, as the server now renders it, no longer says it is
 * connected.
 */
export const CONNECTION_FAILED_HEADER = "Gram-Consent-Connection-Failed";

/**
 * A refused consent transport response carries this header, set only by the
 * server, naming what the person lacks access to: "server" or "connection".
 */
export const ACCESS_DENIED_HEADER = "Gram-Consent-Access-Denied";

/** What a refused preview says the person lacks access to. */
export type ConsentAccessDenied = "server" | "connection";

/** The inventory was refused because the person lacks access. */
export class ConsentAccessDeniedError extends Error {
  readonly denied: ConsentAccessDenied;
  constructor(denied: ConsentAccessDenied, options?: ErrorOptions) {
    super("consent access denied", options);
    this.name = "ConsentAccessDeniedError";
    this.denied = denied;
  }
}

/** The inventory failed and the server named a connection whose card changed. */
export class ConsentConnectionFailedError extends Error {
  readonly connection: string;
  constructor(connection: string, options?: ErrorOptions) {
    super("consent connection failed", options);
    this.name = "ConsentConnectionFailedError";
    this.connection = connection;
  }
}

/**
 * The island is an ordinary MCP client of the consent-scoped transport: the
 * official SDK performs initialize, paginated tools/list, and session
 * termination against the URL the page provided; state and CSRF ride
 * headers so every message stays pure MCP. The attempt id keys the
 * server-side inventory snapshot this session accumulates — approval later
 * binds to it, so the caller must submit it only after this resolves. Direct
 * typed clients pass their selected auth client on every transport request.
 */
export async function fetchConsentInventory(
  toolsUrl: string,
  state: string,
  csrfToken: string,
  attempt: string,
  signal?: AbortSignal,
  authClient?: string,
): Promise<ConsentInventory> {
  let failedConnection = "";
  let accessDenied: ConsentAccessDenied | "" = "";
  const transport = new StreamableHTTPClientTransport(
    new URL(toolsUrl, window.location.origin),
    {
      // The SDK replaces requestInit.signal with its own controller. Combine
      // the discovery deadline at the fetch boundary. Session termination must
      // survive discovery cancellation, but gets its own bounded deadline.
      fetch: async (input, init) => {
        const response = await fetch(input, {
          ...init,
          // Credentialed requests must never follow a redirect.
          redirect: "error",
          signal:
            init?.method === "DELETE"
              ? AbortSignal.timeout(2000)
              : signal
                ? AbortSignal.any([
                    signal,
                    ...(init?.signal ? [init.signal] : []),
                  ])
                : init?.signal,
        });
        // Only a failed POST names a connection; the SDK's optional stream GET must not clear it.
        if (!response.ok && init?.method === "POST") {
          failedConnection =
            response.headers.get(CONNECTION_FAILED_HEADER) ?? "";
          const denied = response.headers.get(ACCESS_DENIED_HEADER);
          accessDenied =
            denied === "server" || denied === "connection" ? denied : "";
        }
        return response;
      },
      requestInit: {
        // Federated sign-ins bind the challenge to a host-only browser cookie.
        credentials: "same-origin",
        headers: {
          "Gram-Consent-State": state,
          "Gram-Consent-Csrf": csrfToken,
          "Gram-Consent-Inventory-Attempt": attempt,
          ...(authClient ? { "Gram-Consent-Auth-Client": authClient } : {}),
        },
      },
    },
  );
  // The consent page CSP has no unsafe-eval, so the SDK's default Ajv
  // validator (new Function codegen) throws on any upstream tool that
  // declares an outputSchema. The cfworker validator interprets schemas
  // instead of compiling them.
  const client = new Client(
    { name: "gram-consent", version: "1.0.0" },
    { jsonSchemaValidator: new CfWorkerJsonSchemaValidator() },
  );
  try {
    await client.connect(transport);
    const tools: ConsentTool[] = [];
    const seen = new Set<string>();
    const roleHiddenTools: RoleHiddenTools = { count: 0, names: [] };
    let cursor: string | undefined = undefined;
    do {
      const page = await client.listTools(cursor ? { cursor } : undefined);
      for (const tool of page.tools) {
        if (seen.has(tool.name)) throw new Error("duplicate tool name");
        seen.add(tool.name);
        tools.push({
          name: tool.name,
          annotations: annotationsFromHints(tool.annotations),
        });
      }
      const meta = (page as { _meta?: Record<string, unknown> })._meta;
      const hidden = meta?.["gram.dev/roleHiddenTools"];
      if (isRecord(hidden)) {
        if (typeof hidden.count === "number" && hidden.count > 0) {
          roleHiddenTools.count += hidden.count;
        }
        if (Array.isArray(hidden.names)) {
          for (const name of hidden.names) {
            if (typeof name === "string" && name !== "") {
              roleHiddenTools.names.push(name);
            }
          }
        }
      }
      cursor = page.nextCursor;
    } while (cursor);
    return { tools, roleHiddenTools };
  } catch (err) {
    if (accessDenied)
      throw new ConsentAccessDeniedError(accessDenied, { cause: err });
    if (failedConnection)
      throw new ConsentConnectionFailedError(failedConnection, { cause: err });
    throw err;
  } finally {
    await transport.terminateSession().catch(() => undefined);
    await client.close().catch(() => undefined);
  }
}

const HINT_TO_ANNOTATION: ReadonlyArray<[string, ToolAnnotation]> = [
  ["readOnlyHint", "read_only"],
  ["destructiveHint", "destructive"],
  ["idempotentHint", "idempotent"],
  ["openWorldHint", "open_world"],
];

function annotationsFromHints(value: unknown): ToolAnnotation[] {
  if (!isRecord(value)) return [];
  return HINT_TO_ANNOTATION.filter(([hint]) => value[hint] === true).map(
    ([, annotation]) => annotation,
  );
}
