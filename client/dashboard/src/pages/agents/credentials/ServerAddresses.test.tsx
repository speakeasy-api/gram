import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { ServerAddresses } from "./ServerAddresses";
import type { ServerGateway } from "./useServerGateways";
import type { InventoryServer } from "./useServerInventory";

const gateways = vi.hoisted(() => ({
  byServer: new Map<string, unknown[]>(),
  projects: [] as string[],
}));
vi.mock("./useServerGateways", () => ({
  useServerGateways: (projectSlug: string) => {
    gateways.projects.push(projectSlug);
    return gateways.byServer;
  },
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "page-project" }),
}));
// The organization's custom domains, as far as the viewer can read them.
const domains = vi.hoisted(() => ({
  list: [] as Array<{
    id: string;
    domain: string;
    verified: boolean;
    activated: boolean;
    ipAllowlist: string[];
  }>,
  // "paused" is a first request that never left, as when offline: it is
  // neither loading nor failed, and has no answer.
  status: "success" as "success" | "pending" | "paused" | "error",
  // A later read of an answer already held: under way, or unable to leave.
  refetch: "idle" as "idle" | "fetching" | "paused",
}));
// The options each read was last made with.
const reads = vi.hoisted(() => ({
  domains: {} as object,
  endpoints: {} as object,
}));
vi.mock("@gram/client/react-query/listDomains.js", () => ({
  useListDomains: (_request: unknown, _security: unknown, options: object) => {
    reads.domains = options;
    return {
      data:
        domains.status === "success" ? { domains: domains.list } : undefined,
      isSuccess: domains.status === "success",
      fetchStatus: domains.status === "paused" ? "paused" : domains.refetch,
      isPending: domains.status === "pending" || domains.status === "paused",
      isLoading: domains.status === "pending",
      isError: domains.status === "error",
    };
  },
}));
// The endpoints of the server's project, which hold the server's own.
const endpoints = vi.hoisted(() => ({
  list: [] as unknown[],
  status: "success" as "success" | "pending" | "error",
}));
vi.mock("@gram/client/react-query/mcpEndpoints.js", () => ({
  useMcpEndpoints: (_request: unknown, _security: unknown, options: object) => {
    reads.endpoints = options;
    return {
      data:
        endpoints.status === "success"
          ? { mcpEndpoints: endpoints.list }
          : undefined,
      isSuccess: endpoints.status === "success",
      isPending: endpoints.status === "pending",
      isError: endpoints.status === "error",
    };
  },
}));
// The organization's private network, and whether the viewer may read it.
const network = vi.hoisted(() => ({
  canManageIngress: true,
  ingress: undefined as unknown,
  requests: [] as boolean[],
}));
vi.mock("@/hooks/useNetworkIngressRollout", () => ({
  useNetworkIngressRollout: () => ({
    status: "enabled",
    rolloutEnabled: true,
    canManageIngress: network.canManageIngress,
  }),
}));
vi.mock("@gram/client/react-query/networkIngress.js", () => ({
  useNetworkIngress: (
    _request: unknown,
    _security: unknown,
    options: { enabled: boolean },
  ) => {
    network.requests.push(options.enabled);
    return options.enabled
      ? {
          data: { ingress: network.ingress },
          isSuccess: true,
          isPending: false,
        }
      : { data: undefined, isSuccess: false, isPending: true };
  },
}));
vi.mock("@/lib/utils", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/utils")>()),
  getServerURL: () => "https://speakeasy.example.com",
}));

const copied = vi.fn<(text: string) => Promise<void>>(() => Promise.resolve());
beforeEach(() => {
  vi.stubGlobal("navigator", { clipboard: { writeText: copied } });
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  copied.mockClear();
  gateways.byServer = new Map();
  gateways.projects = [];
  domains.list = [];
  domains.status = "success";
  domains.refetch = "idle";
  endpoints.list = [linearEndpoint];
  endpoints.status = "success";
  network.canManageIngress = true;
  network.ingress = undefined;
  network.requests = [];
});

const linear: InventoryServer = {
  id: "server_linear",
  resourceId: "server_linear",
  name: "Linear",
  slug: "linear",
  mcpUrl: "https://speakeasy.example.com/mcp/linear",
  networkAccessMode: "public_only",
  projectId: "project_other",
  projectName: "Other",
  projectSlug: "other-project",
  kind: "Remote",
};
// The server's own endpoint, on the Speakeasy host.
const linearEndpoint = {
  id: "endpoint_linear",
  slug: "linear",
  isDomainRoot: false,
  mcpServerId: "server_linear",
  projectId: "project_other",
  createdAt: new Date(0),
  updatedAt: new Date(0),
};
const LINEAR = "https://speakeasy.example.com/mcp/linear";
beforeEach(() => {
  endpoints.list = [linearEndpoint];
});
const engineering: ServerGateway = {
  id: "gateway_engineering",
  name: "Engineering",
  networkAccessMode: "public_only",
  endpoints: [
    {
      id: "endpoint_custom",
      slug: "engineering",
      customDomainId: "domain_example",
      isDomainRoot: false,
      metaMcpServerId: "gateway_engineering",
      projectId: "project_other",
      createdAt: new Date(0),
      updatedAt: new Date(0),
    },
    {
      id: "endpoint_platform",
      slug: "engineering-platform",
      isDomainRoot: false,
      metaMcpServerId: "gateway_engineering",
      projectId: "project_other",
      createdAt: new Date(0),
      updatedAt: new Date(0),
    },
  ],
};
const servingDomain = {
  id: "domain_example",
  domain: "mcp.example.com",
  verified: true,
  activated: true,
  ipAllowlist: [] as string[],
};
const privateNetwork = {
  dnsName: "private.example.com",
  endpointNamespaceKind: "platform",
  enabled: true,
  status: "online",
};
const CUSTOM = "https://mcp.example.com/mcp/engineering";
const PLATFORM = "https://speakeasy.example.com/mcp/engineering-platform";
const PRIVATE = "https://private.example.com/mcp/engineering-platform";

function show(server: InventoryServer = linear) {
  return render(
    <TooltipProvider>
      <ServerAddresses server={server} />
    </TooltipProvider>,
    { wrapper: MemoryRouter },
  );
}
function serve(...serving: ServerGateway[]) {
  gateways.byServer = new Map([["server_linear", serving]]);
}
const copyEngineering = () =>
  screen.queryByRole("button", { name: "Copy Engineering gateway address" });
const engineeringLink = () =>
  screen.queryByRole("link", { name: "Engineering" });
const copyLinear = () =>
  screen.queryByRole("button", { name: "Copy Linear address" });

it("shows only the server's own address when no gateway serves it", () => {
  show();

  const address = screen.getByText("speakeasy.example.com/mcp/linear");
  // The full address, scheme included, is what hover and copy give.
  expect(address.getAttribute("title")).toBe(
    "https://speakeasy.example.com/mcp/linear",
  );
  fireEvent.click(screen.getByRole("button", { name: "Copy Linear address" }));
  expect(copied).toHaveBeenCalledWith(
    "https://speakeasy.example.com/mcp/linear",
  );
  expect(screen.queryByText("Served by")).toBeNull();
  expect(screen.queryAllByRole("link")).toEqual([]);
});

it("adds the gateway that serves the server, by name, on its serving custom domain", () => {
  domains.list = [servingDomain];
  serve(engineering);

  show();

  expect(screen.getByText("Served by")).toBeTruthy();
  // The gateway's page, in the server's project rather than the page's.
  expect(engineeringLink()?.getAttribute("href")).toBe(
    "/org/projects/other-project/mcp/gateway/gateway_engineering/overview",
  );
  expect(gateways.projects).toContain("other-project");
  expect(
    screen.getByText("mcp.example.com/mcp/engineering").getAttribute("title"),
  ).toBe(CUSTOM);
  fireEvent.click(copyEngineering()!);
  expect(copied).toHaveBeenCalledWith(CUSTOM);
  // No slug or id stands in for a name.
  expect(screen.queryByText("gateway_engineering")).toBeNull();
});

it("uses the Speakeasy address while the custom domain is not serving yet", () => {
  domains.list = [{ ...servingDomain, activated: false }];
  serve(engineering);

  show();

  fireEvent.click(copyEngineering()!);
  expect(copied).toHaveBeenCalledWith(PLATFORM);
  expect(screen.queryByText("mcp.example.com/mcp/engineering")).toBeNull();
});

it("never offers the Speakeasy address when the custom domain has an IP allowlist", () => {
  // Serving: the custom domain is the address.
  domains.list = [{ ...servingDomain, ipAllowlist: ["203.0.113.0/24"] }];
  serve(engineering);
  show();
  fireEvent.click(copyEngineering()!);
  expect(copied).toHaveBeenCalledWith(CUSTOM);

  // Not serving yet: the Speakeasy hosts are closed all the same, so there is
  // no address to give and the gateway is left out.
  cleanup();
  domains.list = [
    { ...servingDomain, verified: false, ipAllowlist: ["203.0.113.0/24"] },
  ];
  show();
  expect(engineeringLink()).toBeNull();
  expect(copyEngineering()).toBeNull();
});

it("offers no public address until the organization's domains are read", () => {
  serve(engineering);
  // Out, paused before it left (offline), and refused: none is an answer.
  for (const status of ["pending", "paused", "error"] as const) {
    domains.status = status;
    show();
    expect(engineeringLink()).toBeNull();
    expect(copyEngineering()).toBeNull();
    expect(copyLinear()).toBeNull();
    // Nothing is claimed about the server while the answer is still out.
    expect(screen.queryByText("No usable address of its own") !== null).toBe(
      status === "error",
    );
    cleanup();
  }
});

it("keeps the addresses through a refetch of the domains, but not one that cannot leave", () => {
  serve(engineering);
  // Under way: the last answer stands, so nothing blinks on window focus.
  domains.refetch = "fetching";
  show();
  expect(copyLinear()).toBeTruthy();
  expect(copyEngineering()).toBeTruthy();

  // Offline: it may never answer, so the old answer is not relied on, and
  // nothing is claimed about the server either.
  cleanup();
  domains.refetch = "paused";
  show();
  expect(copyLinear()).toBeNull();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("No usable address of its own")).toBeNull();
});

it("leaves out the server's public address when it answers only privately", () => {
  // The endpoint is registered, but the public network refuses the server.
  show({ ...linear, networkAccessMode: "private_only" });
  expect(copyLinear()).toBeNull();
  expect(screen.getByText("No usable address of its own")).toBeTruthy();

  // With a private network up, its private address is the one to give.
  cleanup();
  network.ingress = privateNetwork;
  show({ ...linear, networkAccessMode: "private_only" });
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledTimes(1);
  expect(copied).not.toHaveBeenCalledWith(LINEAR);
});

it("leaves out the server's Speakeasy address when the custom domain has an IP allowlist", () => {
  domains.list = [
    { ...servingDomain, verified: false, ipAllowlist: ["203.0.113.0/24"] },
  ];
  show();
  expect(copyLinear()).toBeNull();

  // The same holds for a toolset, which has only a Speakeasy address.
  cleanup();
  show({ ...linear, kind: "Toolset", networkAccessMode: undefined });
  expect(copyLinear()).toBeNull();

  cleanup();
  domains.list = [];
  show({ ...linear, kind: "Toolset", networkAccessMode: undefined });
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith(LINEAR);
});

it("gives the server's custom domain address once the domain serves", () => {
  endpoints.list = [
    linearEndpoint,
    {
      ...linearEndpoint,
      id: "endpoint_linear_custom",
      customDomainId: servingDomain.id,
    },
  ];
  domains.list = [servingDomain];
  show();
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith("https://mcp.example.com/mcp/linear");

  cleanup();
  copied.mockClear();
  domains.list = [{ ...servingDomain, activated: false }];
  show();
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith(LINEAR);
});

it("waits for the server's endpoints before giving or denying an address", () => {
  endpoints.status = "pending";
  show();
  expect(copyLinear()).toBeNull();
  expect(screen.queryByText("No usable address of its own")).toBeNull();

  // Both reads keep the window the gateways' read of the endpoints keeps,
  // and the domains are read again when the viewer returns to the window.
  expect(reads.endpoints).toMatchObject({ staleTime: 60_000 });
  expect(reads.domains).toMatchObject({
    staleTime: 0,
    refetchOnWindowFocus: true,
  });
});

it("falls back to the listed address when the endpoints may not be read", () => {
  // A viewer who may read the server but not its project's endpoints.
  endpoints.status = "error";
  show();
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith(LINEAR);

  // Only where the same rules show it is served.
  const refused: Array<[Partial<InventoryServer>, typeof domains.list]> = [
    [{ networkAccessMode: "private_only" }, []],
    [
      {},
      [{ ...servingDomain, verified: false, ipAllowlist: ["203.0.113.0/24"] }],
    ],
    [{ mcpUrl: "https://mcp.example.com/mcp/linear" }, []],
    [{ mcpUrl: "https://mcp.example.com" }, [servingDomain]],
    [{ mcpUrl: undefined }, []],
  ];
  for (const [server, list] of refused) {
    cleanup();
    domains.list = list;
    show({ ...linear, ...server });
    expect(copyLinear()).toBeNull();
    expect(screen.getByText("No usable address of its own")).toBeTruthy();
  }

  cleanup();
  copied.mockClear();
  domains.list = [servingDomain];
  show({ ...linear, mcpUrl: "https://mcp.example.com/mcp/linear" });
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith("https://mcp.example.com/mcp/linear");
});

it("gives the endpoint's path, not the bare domain, for a domain's root endpoint", () => {
  endpoints.list = [
    {
      ...linearEndpoint,
      customDomainId: servingDomain.id,
      isDomainRoot: true,
    },
  ];
  domains.list = [servingDomain];
  show();
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith("https://mcp.example.com/mcp/linear");
});

it("lets the server's address wrap on a narrow screen and holds a width only beside a gateway name", () => {
  domains.list = [servingDomain];
  serve(engineering);
  show();
  const own = screen.getByTitle(LINEAR).className;
  expect(own).toContain("min-w-0");
  expect(own).not.toContain("min-w-48");
  expect(screen.getByTitle(CUSTOM).className).toContain("min-w-48");
});

it("gives a private-only gateway's private address, never its public one", () => {
  network.ingress = privateNetwork;
  serve({ ...engineering, networkAccessMode: "private_only" });

  // The server answers on both networks, so the private one is shared.
  show({ ...linear, networkAccessMode: "dual" });

  fireEvent.click(copyEngineering()!);
  expect(copied).toHaveBeenCalledWith(PRIVATE);
  expect(copied).not.toHaveBeenCalledWith(PLATFORM);
});

it("leaves a private-only gateway out when no private address can be shown", () => {
  serve({ ...engineering, networkAccessMode: "private_only" });

  // The viewer may not read the private network.
  network.canManageIngress = false;
  network.ingress = privateNetwork;
  show({ ...linear, networkAccessMode: "dual" });
  expect(engineeringLink()).toBeNull();
  expect(network.requests).not.toContain(true);

  // The private network is not up.
  cleanup();
  network.canManageIngress = true;
  network.ingress = { ...privateNetwork, status: "offline" };
  show({ ...linear, networkAccessMode: "dual" });
  expect(engineeringLink()).toBeNull();
});

it("leaves a gateway out when it and the server share no network", () => {
  network.ingress = privateNetwork;
  serve({ ...engineering, networkAccessMode: "private_only" });

  // A public-only server is not served on the gateway's private address.
  show();
  expect(engineeringLink()).toBeNull();

  cleanup();
  serve(engineering);
  show({ ...linear, networkAccessMode: "private_only" });
  expect(engineeringLink()).toBeNull();
});

it("lists no gateway for a server without a slug, which a gateway does not serve", () => {
  serve(engineering);

  show({ ...linear, slug: "" });

  expect(engineeringLink()).toBeNull();
  expect(copyEngineering()).toBeNull();
  // Its own address does not depend on the slug.
  expect(copyLinear()).toBeTruthy();
});

it("leaves out a gateway that has no address", () => {
  serve({ ...engineering, endpoints: [] });

  show();

  expect(engineeringLink()).toBeNull();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("Served by")).toBeNull();
});

it("keeps the same line before the gateways are known and after", () => {
  // Nothing is known yet: the server's own address is already there.
  const { container } = show();
  const before = container.firstElementChild?.className;
  expect(screen.getByText("speakeasy.example.com/mcp/linear")).toBeTruthy();

  cleanup();
  serve(engineering);
  const after = show().container.firstElementChild?.className;
  // One fixed-height line in both states: the gateways join it.
  expect(before).toContain("sm:h-6");
  expect(after).toBe(before);
});

it("puts several gateways behind one control that lists each with its address", () => {
  const named = (id: string, name: string): ServerGateway => ({
    ...engineering,
    id,
    name,
    endpoints: [
      { ...engineering.endpoints[1]!, id: `endpoint_${id}`, slug: id },
    ],
  });
  serve(
    engineering,
    named("support", "Customer support and success"),
    named("finance", "Finance and operations"),
  );

  show();

  // One control on the line, whatever the number or length of the names.
  expect(engineeringLink()).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "3 gateways" }));

  expect(engineeringLink()?.getAttribute("href")).toBe(
    "/org/projects/other-project/mcp/gateway/gateway_engineering/overview",
  );
  expect(
    screen.getByRole("link", { name: "Finance and operations" }),
  ).toBeTruthy();
  // Each address written out in full, with its own copy button.
  expect(screen.getByText("speakeasy.example.com/mcp/support")).toBeTruthy();
  fireEvent.click(
    screen.getByRole("button", {
      name: "Copy Finance and operations gateway address",
    }),
  );
  expect(copied).toHaveBeenCalledWith(
    "https://speakeasy.example.com/mcp/finance",
  );
});

it("moves focus into the gateway list and keeps a long one scrollable", async () => {
  serve(engineering, { ...engineering, id: "gateway_sales", name: "Sales" });
  show();

  fireEvent.click(screen.getByRole("button", { name: "2 gateways" }));

  // The first gateway's name, not a copy button, so Tab runs down the list.
  await waitFor(() => expect(document.activeElement).toBe(engineeringLink()));
  const list = screen.getByRole("dialog", {
    name: "Gateways that serve Linear",
  });
  expect(list.className).toContain(
    "max-h-[var(--radix-popover-content-available-height)]",
  );
  expect(list.className).toContain("overflow-y-auto");
});

it("says so when the server has no address of its own", () => {
  serve(engineering);
  endpoints.list = [];

  show();

  expect(screen.getByText("No usable address of its own")).toBeTruthy();
  expect(copyLinear()).toBeNull();
  expect(engineeringLink()).toBeTruthy();
});
