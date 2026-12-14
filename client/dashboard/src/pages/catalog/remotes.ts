import type { CatalogServer } from "@/pages/catalog/hooks";
import type { ExternalMCPRemote } from "@gram/client/models/components/externalmcpremote.js";
import type { ExternalMCPRemoteHeader } from "@gram/client/models/components/externalmcpremoteheader.js";

// Catalog specifier for Figma's remote MCP server.
// Installing this catalog entry creates an unproxied MCP server (see
// useRemoteMcpInstallWorkflow) instead of a Speakeasy-proxied remote one, since
// Speakeasy never needs to manage OAuth for it.
const FIGMA_REGISTRY_SPECIFIER = "com.figma.mcp/mcp";

export function isFigmaCatalogServer(server: CatalogServer): boolean {
  return server.registrySpecifier === FIGMA_REGISTRY_SPECIFIER;
}

export function filterToHttpRemotes(server: CatalogServer): CatalogServer {
  const httpRemotes = server.remotes?.filter(
    (r) =>
      r.transportType === "streamable-http" && r.url.startsWith("https://"),
  );
  return {
    ...server,
    remotes: httpRemotes ? dedupeRemotesByUrl(httpRemotes) : httpRemotes,
  };
}

// Some registry entries publish multiple remotes with the same URL that differ
// only by their `headers` array (e.g. one variant for OAuth, another for
// static API-key auth). Only one remote MCP server is created per URL, so the
// second variant is unreachable — collapse the duplicate so users do not see
// two identical-looking checkboxes.
export function dedupeRemotesByUrl(
  remotes: ExternalMCPRemote[],
): ExternalMCPRemote[] {
  const byUrl = new Map<string, ExternalMCPRemote>();
  for (const r of remotes) {
    if (!byUrl.has(r.url)) byUrl.set(r.url, r);
  }
  return Array.from(byUrl.values());
}

// Remote MCP server URLs are stored canonically without trailing slashes;
// normalize catalog URLs the same way before comparing.
export function normalizeRemoteUrl(url: string): string {
  return url.replace(/\/+$/g, "");
}

// Headers worth collecting from the user when installing a catalog remote.
// The Authorization header is never collected: on DCR-capable servers auth
// auto-configuration owns it, and everywhere else auth is better set up from
// the server's Settings tab than by pasting a static bearer value here.
export function collectibleHeaders(
  remote: ExternalMCPRemote,
): ExternalMCPRemoteHeader[] {
  return (remote.headers ?? []).filter(
    (header) => header.name.toLowerCase() !== "authorization",
  );
}

// Header requirements the catalog publishes for a given remote endpoint URL.
// Used to suggest header rows for remote MCP servers that were created from
// (or happen to match) a catalog entry. Registries may list the same URL under
// several servers or remote variants; the first variant that actually carries
// collectible headers wins.
export function catalogHeadersForRemoteUrl(
  servers: CatalogServer[],
  url: string,
): ExternalMCPRemoteHeader[] {
  const normalized = normalizeRemoteUrl(url);
  for (const server of servers) {
    for (const remote of server.remotes ?? []) {
      if (normalizeRemoteUrl(remote.url) !== normalized) continue;
      const headers = collectibleHeaders(remote);
      if (headers.length > 0) return headers;
    }
  }
  return [];
}

const MODERNLOOP_READ_ONLY_URL = "https://api.modernloop.io/mcp/readonly";
const POSTMAN_US_MINIMAL_URL = "https://mcp.postman.com/minimal";

/** Return endpoint URLs that should be preselected for a multi-remote server. */
export function getDefaultRemoteUrls(
  remotes: ExternalMCPRemote[],
): Set<string> {
  return new Set(
    remotes.some((remote) => remote.url === POSTMAN_US_MINIMAL_URL)
      ? [POSTMAN_US_MINIMAL_URL]
      : [],
  );
}

/** Limit automatic installs to the least-privileged known endpoint. */
export function getAutomaticRemotes(
  remotes: ExternalMCPRemote[],
): ExternalMCPRemote[] {
  const modernLoopReadOnly = remotes.find(
    (remote) => remote.url === MODERNLOOP_READ_ONLY_URL,
  );
  if (modernLoopReadOnly) return [modernLoopReadOnly];

  const postmanMinimal = remotes.find(
    (remote) => remote.url === POSTMAN_US_MINIMAL_URL,
  );
  return postmanMinimal ? [postmanMinimal] : remotes;
}

/** Friendly display names and descriptions for known remote endpoints */
const REMOTE_DISPLAY_INFO: Record<
  string,
  { name: string; description: string }
> = {
  // Salesforce Industry Clouds
  "insurance-cloud": {
    name: "Insurance Cloud",
    description: "Policy management, claims processing, and underwriting",
  },
  "health-cloud": {
    name: "Health Cloud",
    description: "Patient care coordination and healthcare management",
  },
  "consumer-goods-cloud": {
    name: "Consumer Goods Cloud",
    description: "Retail execution, trade promotion, and field operations",
  },
  "manufacturing-cloud": {
    name: "Manufacturing Cloud",
    description: "Sales agreements, account forecasting, and production",
  },
  "automotive-cloud": {
    name: "Automotive Cloud",
    description: "Vehicle sales, service, and driver engagement",
  },
  "communications-cloud": {
    name: "Communications Cloud",
    description: "Order management and telecom service configuration",
  },
  "media-cloud": {
    name: "Media Cloud",
    description: "Ad sales, content distribution, and subscriber management",
  },
  "financial-services-cloud": {
    name: "Financial Services Cloud",
    description: "Wealth management, banking, and financial planning",
  },
  "nonprofit-cloud": {
    name: "Nonprofit Cloud",
    description: "Fundraising, grants, and program management",
  },
  "education-cloud": {
    name: "Education Cloud",
    description: "Student lifecycle, admissions, and learning management",
  },
  "public-sector": {
    name: "Public Sector",
    description: "Government services, permits, and case management",
  },
  "energy-utilities-cloud": {
    name: "Energy & Utilities Cloud",
    description: "Meter data, field service, and customer programs",
  },
  "loyalty-management": {
    name: "Loyalty Management",
    description: "Points, rewards, and member engagement programs",
  },
  "pricing-ngp": {
    name: "Industries Pricing",
    description: "Dynamic pricing, quotes, and product configuration",
  },
  "rebate-management": {
    name: "Rebate Management",
    description: "Rebate programs, calculations, and payouts",
  },
  "document-generation": {
    name: "Document Generation",
    description: "Automated document creation and templates",
  },
  omnistudio: {
    name: "OmniStudio",
    description: "Guided flows, data integration, and UI components",
  },
  core: {
    name: "Salesforce Core",
    description: "Standard CRM objects and platform features",
  },
  // Salesforce Platform APIs
  "sobject-all": {
    name: "SObject All",
    description: "Full CRUD access to all Salesforce objects",
  },
  "sobject-reads": {
    name: "SObject Reads",
    description: "Read-only access to Salesforce objects",
  },
  "sobject-mutations": {
    name: "SObject Mutations",
    description: "Create and update Salesforce records",
  },
  "sobject-deletes": {
    name: "SObject Deletes",
    description: "Delete Salesforce records",
  },
  "invocable-actions": {
    name: "Invocable Actions",
    description: "Execute Flows, Apex actions, and quick actions",
  },
  invocable_actions: {
    name: "Invocable Actions",
    description: "Execute Flows, Apex actions, and quick actions",
  },
  "salesforce-api-context": {
    name: "API Context",
    description: "Org info, user details, and API limits",
  },
  "data-cloud-queries": {
    name: "Data Cloud Queries",
    description: "Query unified customer profiles and segments",
  },
  "tableau-next": {
    name: "Tableau Next",
    description: "Analytics, dashboards, and data visualization",
  },
  "revenue-cloud": {
    name: "Revenue Cloud",
    description: "CPQ, billing, and subscription management",
  },
};

/** Get friendly display info for a remote URL */
export function getRemoteDisplayInfo(url: string): {
  name: string;
  description: string;
} {
  try {
    const parsedUrl = new URL(url);
    const pathParts = parsedUrl.pathname.split("/").filter(Boolean);
    const endpoint = pathParts[pathParts.length - 1] || "";

    // Salesforce publishes production and sandbox variants of the same server.
    // Keep the environment visible when selecting among those catalog remotes.
    const salesforce =
      parsedUrl.origin === "https://api.salesforce.com" &&
      parsedUrl.pathname.startsWith("/platform/mcp/v1/");
    const environment = pathParts.includes("sandbox")
      ? "Sandbox"
      : "Production";
    if (parsedUrl.origin === "https://api.modernloop.io") {
      if (parsedUrl.pathname === "/mcp/readonly") {
        return {
          name: "Read-only",
          description: "Read access to ModernLoop recruiting data",
        };
      }
      if (parsedUrl.pathname === "/mcp") {
        return {
          name: "Write-capable",
          description: "Read and write access to ModernLoop recruiting data",
        };
      }
    }

    if (parsedUrl.origin === "https://mcp.postman.com") {
      if (endpoint === "minimal") {
        return {
          name: "US · Minimal (recommended)",
          description: "Essential Postman tools with per-user OAuth",
        };
      }
      if (endpoint === "mcp") {
        return {
          name: "US · Full",
          description: "All Postman API tools with per-user OAuth",
        };
      }
    }

    const info = REMOTE_DISPLAY_INFO[endpoint.toLowerCase()];
    if (info)
      return salesforce
        ? { ...info, name: `${info.name} · ${environment}` }
        : info;

    // Fallback: format the endpoint name nicely
    const formattedName = endpoint
      .split("-")
      .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
      .join(" ");

    return {
      name: salesforce
        ? `${formattedName || endpoint} · ${environment}`
        : formattedName || endpoint,
      description: parsedUrl.host,
    };
  } catch {
    return { name: url, description: "" };
  }
}
