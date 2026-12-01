import { serverLabel } from "@/lib/auth-clients";
import { remoteSessionClientShortId } from "@/pages/remote-identity-providers/clientDisplay";
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";

/** How a stored sign-in reads in "Start from": which one it is, and where. */
export type StartingSignInRow = {
  title: string;
  /** Unknown until the credentials load, so nothing is claimed before. */
  usedOn: { label: string; full: string } | null;
  /** The client ID's start, where client IDs differ, or a hosted client's
   * short id instead of its metadata URL. */
  shortClientId: string;
  clientId: string;
  keywords: string[];
};

type Choice = { registration: RemoteSessionClient; label: string };

const SHOWN_SERVERS = 2;
/** "A", "A and B", "A, B and C". */
function joinList(items: string[]): string {
  if (items.length <= 1) return items.join("");
  return `${items.slice(0, -1).join(", ")} and ${items[items.length - 1]}`;
}

const SHOWN_CLIENT_ID = 24;

/**
 * The start of a client ID. Providers share long tails such as
 * ".apps.googleusercontent.com", so the start is what tells two apart.
 */
export function startOfClientId(clientId: string): string {
  return clientId.length <= SHOWN_CLIENT_ID
    ? clientId
    : `${clientId.slice(0, SHOWN_CLIENT_ID)}…`;
}

/** Same order for every admin, whatever their locale. */
function byCodePoint(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function plural(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`;
}

/**
 * Names this project's servers, at most two, and counts the rest. Servers in
 * other projects are only counted: their names mean nothing here.
 */
function usedOn(
  owners: AuthClient[],
  projectId: string,
): StartingSignInRow["usedOn"] {
  const here = new Map<string, string>();
  const elsewhere = new Set<string>();
  for (const owner of owners) {
    for (const server of owner.servers) {
      if (server.projectId === projectId)
        here.set(server.id, serverLabel(server));
      else elsewhere.add(server.id);
    }
  }
  if (here.size === 0 && elsewhere.size === 0) {
    return { label: "Not used on any server", full: "" };
  }
  // One entry per server, so names shown plus "N more" add up to the count.
  const names = [...here.values()].sort(byCodePoint);
  const others =
    elsewhere.size > 0
      ? [
          plural(
            elsewhere.size,
            "server in another project",
            "servers in other projects",
          ),
        ]
      : [];
  const parts = [
    ...names.slice(0, SHOWN_SERVERS),
    ...(names.length > SHOWN_SERVERS
      ? [`${names.length - SHOWN_SERVERS} more`]
      : []),
    ...others,
  ];
  return {
    label: `Used on ${joinList(parts)}`,
    full: joinList([...names, ...others]),
  };
}

/**
 * One row per stored sign-in. Titled by the credential that holds it (one on
 * a server in this project first, then by name), else the sign-in's own name,
 * else the authorization server as the list always showed it.
 * `credentials` is undefined until they load.
 */
export function startingSignInRows(
  choices: Choice[],
  credentials: AuthClient[] | undefined,
  projectId: string,
): Map<string, StartingSignInRow> {
  const rows = new Map<string, StartingSignInRow>();
  for (const { registration, label } of choices) {
    const owners = (credentials ?? []).filter(
      (credential) => credential.remoteSessionClientId === registration.id,
    );
    const inProject = (credential: AuthClient) =>
      credential.servers.some((server) => server.projectId === projectId)
        ? 0
        : 1;
    const named = owners
      .filter((owner) => owner.name.trim())
      .sort(
        (a, b) => inProject(a) - inProject(b) || byCodePoint(a.name, b.name),
      );
    const title =
      named[0]?.name.trim() || registration.displayName?.trim() || label;
    const row = usedOn(owners, projectId);
    const hosted = !!registration.clientIdMetadataUri;
    rows.set(registration.id, {
      title,
      usedOn: credentials ? row : null,
      shortClientId: hosted
        ? remoteSessionClientShortId(registration)
        : startOfClientId(registration.clientId),
      clientId: registration.clientId,
      keywords: [
        ...owners.map((owner) => owner.name),
        registration.displayName ?? "",
        label,
        registration.clientId,
        ...owners.flatMap((owner) =>
          owner.servers
            .filter((server) => server.projectId === projectId)
            .map(serverLabel),
        ),
      ].filter(Boolean),
    });
  }
  return rows;
}

/**
 * A plain match for the "Start from" search: a row stays when every word of
 * the query appears in its searchable text. Fuzzy scoring over client IDs and
 * server lists kept unrelated rows.
 */
export function matchesEveryWord(
  _value: string,
  search: string,
  keywords?: string[],
): number {
  const text = (keywords ?? []).join(" ").toLowerCase();
  const words = search.toLowerCase().split(/\s+/).filter(Boolean);
  return words.every((word) => text.includes(word)) ? 1 : 0;
}
