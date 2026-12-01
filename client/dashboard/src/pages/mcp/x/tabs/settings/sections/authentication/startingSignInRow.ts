import { serverLabel } from "@/lib/auth-clients";
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import { readableProviderName } from "./providerName";

/** How a stored sign-in reads in "Start from": which one it is, and where. */
export type StartingSignInRow = {
  /** The credential's own name, else the provider's. */
  title: string;
  providerName: string;
  /** The servers whose credentials use this sign-in. */
  servers: string[];
  clientId: string;
};

const listFormat = new Intl.ListFormat("en", { type: "conjunction" });

export function startingSignInRow(
  choice: {
    registration: RemoteSessionClient;
    issuer: RemoteSessionIssuer | undefined;
    label: string;
  },
  credentials: AuthClient[],
): StartingSignInRow {
  const owners = credentials.filter(
    (credential) => credential.remoteSessionClientId === choice.registration.id,
  );
  const servers = new Map<string, string>();
  for (const credential of owners) {
    for (const server of credential.servers) {
      servers.set(server.id, serverLabel(server));
    }
  }
  const providerName = choice.issuer
    ? readableProviderName(choice.issuer)
    : choice.label;
  return {
    title:
      owners.find((owner) => owner.name.trim())?.name.trim() ?? providerName,
    providerName,
    servers: [...servers.values()],
    clientId: choice.registration.clientId,
  };
}

/** "Used on Calendar and Drive", or that no server uses it. */
export function usedOnLabel(servers: string[]): string {
  return servers.length === 0
    ? "Not used on any server"
    : `Used on ${listFormat.format(servers)}`;
}
