import { apiErrorMessage } from "@/lib/api-error";
import { getHttpStatusCode } from "@/lib/route-errors";

// The 412 carries only a name and a message, so the address refusal is told
// apart by the start of its message (resolvePluginInfosInTx in
// server/internal/plugins/impl.go; its tests pin the full sentence).
const ADDRESS_REFUSAL_PREFIX = "Plugin packages can't include server ";

/**
 * Rotation failures the customer can act on. The server's own message names
 * internals ("published MCP packages", "previous key fate"), so it is never
 * shown; the status carries enough to pick the next step. The exception is a
 * plugin server with no usable address: publishing first can't help, so that
 * message, which names the server and what is wrong, is shown. Every case here left
 * the project unchanged — a rotation that half-completed reports itself on the
 * success path instead.
 */
export function rotationErrorCopy(error: unknown): string {
  switch (getHttpStatusCode(error) ?? 0) {
    case 412: {
      const message = apiErrorMessage(error);
      if (message?.startsWith(ADDRESS_REFUSAL_PREFIX)) {
        return `${message} Nothing was changed.`;
      }
      return "Publish your marketplace package before creating a new observability key. Nothing was changed.";
    }
    case 400:
      return "Turn on the Observability plugin for this project before creating a new key. Nothing was changed.";
    case 403:
      return "You need to be an organization admin to create a new observability key.";
    default:
      return "The new key could not be created. Nothing was changed — try again.";
  }
}
