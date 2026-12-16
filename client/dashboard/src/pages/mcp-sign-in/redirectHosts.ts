export type RedirectClient = {
  id: string;
  name: string;
  source: string;
  usesAssistantCallback?: boolean | undefined;
  hosts: string[];
  hasUnsupportedRedirect: boolean;
};

export const MAX_REDIRECT_HOSTS = 100;
export const sortedHosts = (hosts: Iterable<string>): string[] =>
  [...new Set(hosts)].sort();

// Only filter display names: every registration still counts for policy impact.
export function clientNames(clients: Iterable<RedirectClient>): string {
  const names = new Set<string>();
  let hasAssistant = false;
  for (const { name, usesAssistantCallback } of clients) {
    if (usesAssistantCallback) hasAssistant = true;
    else names.add(name);
  }
  if (hasAssistant && names.size === 0) return "Speakeasy assistants";
  return [...names].join(", ");
}

export function indexRedirectClients(
  clients: RedirectClient[],
): Map<string, RedirectClient[]> {
  const byHost = new Map<string, RedirectClient[]>();
  for (const client of clients) {
    for (const host of new Set(client.hosts)) {
      const already = byHost.get(host);
      if (already) already.push(client);
      else byHost.set(host, [client]);
    }
  }
  return byHost;
}

// Count affected registrations by ID and distinguish clients with a usable
// callback from clients whose callbacks are all blocked.
export function redirectImpact(
  clients: RedirectClient[],
  allowed: Set<string>,
): {
  fullyBlocked: number;
  partiallyBlocked: number;
  blockedByHost: Map<string, RedirectClient[]>;
  unsupportedClients: Map<string, RedirectClient>;
} {
  const blockedClients = new Map<string, RedirectClient>();
  const blockedByHost = new Map<string, RedirectClient[]>();
  const unsupportedClients = new Map<string, RedirectClient>();
  for (const client of clients) {
    if (client.hasUnsupportedRedirect) {
      unsupportedClients.set(client.id, client);
      blockedClients.set(client.id, client);
    }
    for (const host of new Set(client.hosts)) {
      if (allowed.has(host)) continue;
      blockedClients.set(client.id, client);
      const already = blockedByHost.get(host);
      if (already) already.push(client);
      else blockedByHost.set(host, [client]);
    }
  }
  let partiallyBlocked = 0;
  for (const client of blockedClients.values()) {
    if (client.hosts.some((host) => allowed.has(host))) partiallyBlocked++;
  }
  return {
    fullyBlocked: blockedClients.size - partiallyBlocked,
    partiallyBlocked,
    blockedByHost,
    unsupportedClients,
  };
}

export function redirectImpactTitle(
  fullyBlocked: number,
  partiallyBlocked: number,
): string {
  const fully = fullyBlocked
    ? `${fullyBlocked} registered ${fullyBlocked === 1 ? "client has" : "clients have"} no callback on the list`
    : "";
  const partly = partiallyBlocked
    ? `${partiallyBlocked} registered ${partiallyBlocked === 1 ? "client has" : "clients have"} a blocked redirect`
    : "";
  return [fully, partly].filter(Boolean).join("; ");
}

const dnsLabel = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

export function parseRedirectHost(
  raw: string,
): { host: string; fromUrl: boolean } | { error: string } {
  const value = raw.trim();
  if (!value) return { error: "Enter a host." };
  const fromUrl = value.includes("://");
  let host = value;
  if (fromUrl) {
    // Keep the literal authority. URL.hostname would silently rewrite some
    // hosts (including abbreviated IPv4 and Unicode) differently from Go.
    const match = /^https?:\/\/(\[[^\]]+\]|[^:/?#]+)(?::\d+)?(?:[/?#]|$)/i.exec(
      value,
    );
    if (!match?.[1] || /[\\\s@]/.test(match[0])) {
      return {
        error: "Enter a valid HTTP or HTTPS redirect URL without credentials.",
      };
    }
    host = match[1];
  } else if (/[/?#]/.test(value)) {
    return { error: "Enter just the host, without a path." };
  }
  if (host.includes("*")) {
    return { error: "Wildcards aren’t supported. Add each host on its own." };
  }
  if (/[\u0080-\uffff]/.test(host)) {
    return { error: "Use Punycode for internationalized hostnames." };
  }
  if (host.includes(":")) {
    const literal =
      host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
    if (/^[a-f\d:.]+$/i.test(literal)) {
      try {
        const canonical = new URL(`http://[${literal}]/`).hostname.slice(1, -1);
        // Go netip renders IPv4-mapped IPv6 addresses with dotted IPv4.
        const mapped = /^::ffff:([\da-f]{1,4}):([\da-f]{1,4})$/.exec(canonical);
        if (mapped?.[1] && mapped[2]) {
          const high = Number.parseInt(mapped[1], 16);
          const low = Number.parseInt(mapped[2], 16);
          return {
            host: `::ffff:${high >> 8}.${high & 255}.${low >> 8}.${low & 255}`,
            fromUrl,
          };
        }
        return { host: canonical, fromUrl };
      } catch {
        // Keep malformed IPv6 out of the draft.
      }
    }
    return {
      error: "Enter a valid IPv6 address or a hostname without a port.",
    };
  }
  host = host.toLowerCase().replace(/\.$/, "");
  if (
    host.length > 253 ||
    !host.split(".").every((label) => dnsLabel.test(label))
  ) {
    return {
      error: "Enter a hostname like auth.example.com, or an IP address.",
    };
  }
  if (/^(?:[0-9]+|0x[0-9a-f]*)$/.test(host.split(".").at(-1) ?? "")) {
    // The browser rewrites non-canonical IPv4 spellings. Reject rather than
    // store a hostname that a browser interprets as a different destination.
    try {
      if (new URL(`http://${host}/`).hostname === host)
        return { host, fromUrl };
    } catch {
      // A numeric DNS suffix is not a valid browser destination.
    }
    return { error: "Enter a canonical IPv4 address like 127.0.0.1." };
  }
  return { host, fromUrl };
}

export const hostCount = (count: number): string =>
  `${count} ${count === 1 ? "host" : "hosts"}`;
