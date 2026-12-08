import { serverLabel } from "@/lib/auth-clients";
import { scopeLabels } from "@/lib/authorization-servers/model/scopePrefix";
import { remoteSessionClientShortId } from "@/pages/authorization-servers/clientDisplay";
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";

/** How a stored sign-in reads in "Copy from": which one it is, and where. */
export type StartingSignInRow = {
  title: string;
  /** Unknown until the credentials load, so nothing is claimed before. */
  usedOn: { label: string; full: string } | null;
  /** The client ID's start, where client IDs differ, or a hosted client's
   * short id instead of its metadata URL. */
  shortClientId: string;
  clientId: string;
  /** In stored order, without repeats. */
  scopes: string[];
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
    const scopes = [...new Set(registration.scope ?? [])];
    rows.set(registration.id, {
      title,
      usedOn: credentials ? row : null,
      shortClientId: hosted
        ? remoteSessionClientShortId(registration)
        : startOfClientId(registration.clientId),
      clientId: registration.clientId,
      scopes,
      keywords: [
        ...owners.map((owner) => owner.name),
        registration.displayName ?? "",
        label,
        registration.clientId,
        ...scopes,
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

/** "No scopes set", "1 scope", "23 scopes". */
export function scopeCountLabel(count: number): string {
  return count === 0 ? "No scopes set" : plural(count, "scope", "scopes");
}

export type ScopeListLayout = {
  /** Every scope's short label, in stored order. */
  labels: string[];
  /** The labels that fit, column by column. */
  shown: string[];
  columns: number;
  rows: number;
  /** Scopes left out of `shown`, for "and N more". */
  more: number;
};

const ROWS_PER_COLUMN = 12;
const MAX_COLUMNS = 3;

/**
 * Lays scopes out for a hover card, which cannot scroll: up to twelve to a
 * column, at most three columns, the rest counted.
 */
export function scopeListLayout(scopes: readonly string[]): ScopeListLayout {
  const labels = scopeLabels(scopes);
  const all = scopes.map((scope) => labels.get(scope) ?? scope);
  const max = ROWS_PER_COLUMN * MAX_COLUMNS;
  // Room for the "and N more" line keeps the card at twelve lines.
  const shown = all.length > max ? all.slice(0, max - MAX_COLUMNS) : all;
  const columns = Math.min(
    MAX_COLUMNS,
    Math.max(1, Math.ceil(shown.length / ROWS_PER_COLUMN)),
  );
  return {
    labels: all,
    shown,
    columns,
    rows: Math.ceil(shown.length / columns),
    more: all.length - shown.length,
  };
}

/**
 * The collapsed "Client settings" line in "New from existing", from the
 * values in the form, so it changes when they are edited. The client ID is
 * returned on its own to be shown shortened.
 */
export function clientSettingsSummary({
  from,
  hosted,
  clientId,
  secretEntered,
  sameRegistration,
  authMethod,
  audience,
}: {
  from: string;
  hosted: boolean;
  clientId: string;
  secretEntered: boolean;
  sameRegistration: boolean;
  authMethod: string;
  audience: string;
}): {
  lead: string;
  clientId: string | null;
  /** Short phrases after the client ID, each kept on one line. */
  details: string[];
  audience: string | null;
  text: string;
} {
  const lead = `Copied from ${from}: `;
  const aud = audience.trim() || null;
  const tail = aud ? `, audience ${aud}` : "";
  if (hosted) {
    return {
      lead,
      clientId: null,
      details: ["new hosted client ID"],
      audience: aud,
      text: `${lead}new hosted client ID${tail}`,
    };
  }
  // Plain words for the auth method; a method that sends no secret drops the
  // secret part, and the default with the stored secret says nothing more.
  const secret = secretEntered
    ? "new secret entered"
    : sameRegistration
      ? "stored secret"
      : "no secret";
  const parts =
    authMethod === "none"
      ? ["no client secret"]
      : authMethod === "private_key_jwt"
        ? ["signed key"]
        : authMethod === "client_secret_post"
          ? [secret, "secret in request body"]
          : secret === "stored secret"
            ? [secret]
            : [secret, "secret in auth header"];
  const shortId = startOfClientId(clientId.trim());
  return {
    lead: `${lead}client ID `,
    clientId: shortId,
    details: parts,
    audience: aud,
    text: `${lead}client ID ${shortId}, ${parts.join(", ")}${tail}`,
  };
}

/**
 * A plain match for the "Copy from" search: a row stays when every word of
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
