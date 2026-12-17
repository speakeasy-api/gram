import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { AgentServerAddresses } from "@gram/client/models/components/agentserveraddresses.js";
import type { AgentServerGatewayAddress } from "@gram/client/models/components/agentservergatewayaddress.js";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { ServerAddresses } from "./ServerAddresses";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "page-project" }),
}));

const copied = vi.fn<(text: string) => Promise<void>>(() => Promise.resolve());
beforeEach(() => {
  vi.stubGlobal("navigator", { clipboard: { writeText: copied } });
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  copied.mockClear();
});

const linear = { name: "Linear", projectSlug: "other-project" };
const LINEAR = "https://speakeasy.example.com/mcp/linear";
const ENGINEERING = "https://mcp.example.com/mcp/engineering";

const gateway = (
  id: string,
  name: string,
  extra: Partial<AgentServerGatewayAddress> = {},
): AgentServerGatewayAddress => ({
  id,
  projectId: "project_other",
  name,
  address: {
    url: `https://speakeasy.example.com/mcp/${id}`,
    network: "public",
  },
  admitsMachineCallers: true,
  admissionDependsOnCredential: false,
  dependsOnServerSignIn: false,
  ...extra,
});
const engineering = gateway("gateway_engineering", "Engineering", {
  address: { url: ENGINEERING, network: "public" },
});

// What the server answered for the one server on the line.
function answer(
  extra: Partial<AgentServerAddresses> = {},
): AgentServerAddresses {
  return {
    mcpServerId: "server_linear",
    address: { url: LINEAR, network: "public" },
    privateAddressWithheld: false,
    gateways: [],
    ...extra,
  };
}
function show(addresses: AgentServerAddresses | undefined) {
  return render(
    <TooltipProvider>
      <ServerAddresses server={linear} addresses={addresses} />
    </TooltipProvider>,
    { wrapper: MemoryRouter },
  );
}
const copyEngineering = () =>
  screen.queryByRole("button", { name: "Copy Engineering gateway address" });
const engineeringLink = () =>
  screen.queryByRole("link", { name: "Engineering" });
const copyLinear = () =>
  screen.queryByRole("button", { name: "Copy Linear address" });

it("shows only the server's own address when no gateway serves it", () => {
  show(answer());

  const address = screen.getByText("speakeasy.example.com/mcp/linear");
  // The full address, scheme included, is what hover and copy give.
  expect(address.getAttribute("title")).toBe(LINEAR);
  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith(LINEAR);
  expect(screen.queryByText("Also through")).toBeNull();
  expect(screen.queryAllByRole("link")).toEqual([]);
});

it("gives exactly the address the server answered, whatever its host or network", () => {
  // A private-network address, which nothing here could have worked out.
  const PRIVATE = "https://private.example.com/mcp/linear";
  show(answer({ address: { url: PRIVATE, network: "private" } }));

  fireEvent.click(copyLinear()!);
  expect(copied).toHaveBeenCalledWith(PRIVATE);
});

it("adds a gateway that admits the agent, by name, at the address answered", () => {
  show(answer({ gateways: [engineering] }));

  // Said outright: the runtime answered that the agent can call through it.
  expect(screen.getByText("Also through")).toBeTruthy();
  expect(screen.queryByText("Served by")).toBeNull();
  // The gateway's page, in the server's project rather than the page's.
  expect(engineeringLink()?.getAttribute("href")).toBe(
    "/org/projects/other-project/mcp/gateway/gateway_engineering/overview",
  );
  expect(
    screen.getByText("mcp.example.com/mcp/engineering").getAttribute("title"),
  ).toBe(ENGINEERING);
  fireEvent.click(copyEngineering()!);
  expect(copied).toHaveBeenCalledWith(ENGINEERING);
  // No slug or id stands in for a name.
  expect(screen.queryByText("gateway_engineering")).toBeNull();
});

it("gives no address for a gateway that does not admit the agent, and says so", async () => {
  show(
    answer({
      gateways: [{ ...engineering, admitsMachineCallers: false }],
    }),
  );

  expect(engineeringLink()).toBeTruthy();
  expect(screen.getByText("does not admit this agent")).toBeTruthy();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("mcp.example.com/mcp/engineering")).toBeNull();
  expect(screen.queryByText("Also through")).toBeNull();

  cleanup();
  show(
    answer({
      gateways: [
        { ...engineering, admitsMachineCallers: false },
        gateway("sales", "Sales", { admitsMachineCallers: false }),
      ],
    }),
  );
  // Several of them are counted, and the count lists their names.
  const several = screen.getByRole("button", {
    name: "2 gateways serve it, none admit this agent",
  });
  expect(screen.queryAllByRole("link")).toEqual([]);
  fireEvent.click(several);
  await waitFor(() => expect(engineeringLink()).toBeTruthy());
  expect(screen.getByRole("link", { name: "Sales" })).toBeTruthy();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("mcp.example.com/mcp/engineering")).toBeNull();
});

it("names a refusing gateway beside the usable ones, without an address", async () => {
  show(
    answer({
      gateways: [
        engineering,
        gateway("sales", "Sales", { admitsMachineCallers: false }),
      ],
    }),
  );

  expect(engineeringLink()).toBeTruthy();
  expect(copyEngineering()).toBeTruthy();
  expect(screen.getByRole("link", { name: "Sales" })).toBeTruthy();
  expect(screen.getByText("does not admit this agent")).toBeTruthy();
  expect(
    screen.queryByRole("button", { name: "Copy Sales gateway address" }),
  ).toBeNull();
  expect(screen.queryByText("speakeasy.example.com/mcp/sales")).toBeNull();

  // Several refusing ones beside a usable one are counted.
  cleanup();
  show(
    answer({
      gateways: [
        engineering,
        gateway("sales", "Sales", { admitsMachineCallers: false }),
        gateway("finance", "Finance", { admitsMachineCallers: false }),
      ],
    }),
  );
  expect(copyEngineering()).toBeTruthy();
  // The count reveals which they are, by name and without an address.
  fireEvent.click(
    screen.getByRole("button", {
      name: "2 more gateways do not admit this agent",
    }),
  );
  await waitFor(() =>
    expect(screen.getByRole("link", { name: "Sales" })).toBeTruthy(),
  );
  expect(screen.getByRole("link", { name: "Finance" })).toBeTruthy();
  expect(
    screen.queryByRole("button", { name: "Copy Sales gateway address" }),
  ).toBeNull();
  expect(screen.queryByText("speakeasy.example.com/mcp/finance")).toBeNull();
});

it("names a gateway whose admission depends on the agent's credential, without an address", () => {
  show(
    answer({
      gateways: [
        {
          ...engineering,
          admitsMachineCallers: false,
          admissionDependsOnCredential: true,
        },
      ],
    }),
  );

  expect(engineeringLink()).toBeTruthy();
  expect(screen.getByText("depends on the agent's credential")).toBeTruthy();
  expect(screen.queryByText("does not admit this agent")).toBeNull();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("Also through")).toBeNull();
});

it("names a gateway that depends on the server's sign-in, without an address", () => {
  show(
    answer({
      gateways: [
        {
          ...engineering,
          admitsMachineCallers: true,
          dependsOnServerSignIn: true,
        },
      ],
    }),
  );

  expect(engineeringLink()).toBeTruthy();
  expect(screen.getByText("depends on the server's sign-in")).toBeTruthy();
  expect(screen.queryByText("does not admit this agent")).toBeNull();
  expect(screen.queryByText("depends on the agent's credential")).toBeNull();
  expect(copyEngineering()).toBeNull();
  expect(screen.queryByText("mcp.example.com/mcp/engineering")).toBeNull();
  expect(screen.queryByText("Also through")).toBeNull();
});

it("puts several sign-in dependent gateways behind one control that names them without addresses", async () => {
  show(
    answer({
      gateways: [
        gateway("sales", "Sales", {
          admitsMachineCallers: true,
          dependsOnServerSignIn: true,
        }),
        gateway("finance", "Finance", {
          admitsMachineCallers: true,
          dependsOnServerSignIn: true,
        }),
      ],
    }),
  );

  fireEvent.click(
    screen.getByRole("button", {
      name: "2 gateways depend on the server's sign-in",
    }),
  );
  await waitFor(() =>
    expect(screen.getByRole("link", { name: "Sales" })).toBeTruthy(),
  );
  expect(screen.getByRole("link", { name: "Finance" })).toBeTruthy();
  expect(
    screen.queryByRole("button", { name: "Copy Sales gateway address" }),
  ).toBeNull();
});

it("keeps a named gateway and its control readable in a narrow row", () => {
  const row = show(
    answer({
      gateways: [
        engineering,
        gateway("support", "Support", {
          admitsMachineCallers: false,
          admissionDependsOnCredential: true,
        }),
        gateway("sales", "Sales", {
          admitsMachineCallers: true,
          dependsOnServerSignIn: true,
        }),
        gateway("finance", "Finance", {
          admitsMachineCallers: true,
          dependsOnServerSignIn: true,
        }),
      ],
    }),
  ).container.firstElementChild?.className;

  // Groups that do not fit go to the next line instead of being squeezed.
  expect(row).toContain("sm:flex-wrap");
  expect(row).not.toContain("overflow-hidden");
  expect(screen.getByRole("link", { name: "Support" }).className).toContain(
    "min-w-16",
  );
  expect(
    screen.getByRole("button", {
      name: "2 gateways depend on the server's sign-in",
    }).className,
  ).toContain("min-w-20");
});

it("says nothing about a server until it is answered", () => {
  // Still out, failed, refused, or a server the answer leaves out.
  show(undefined);

  expect(copyLinear()).toBeNull();
  expect(screen.queryByText("No usable address of its own")).toBeNull();
  expect(screen.queryAllByRole("link")).toEqual([]);
});

it("says so when the server has no address of its own", () => {
  show(answer({ address: undefined, gateways: [engineering] }));

  expect(screen.getByText("No usable address of its own")).toBeTruthy();
  expect(copyLinear()).toBeNull();
  expect(engineeringLink()).toBeTruthy();

  // A disabled server: no address, and no gateway serves it.
  cleanup();
  show(answer({ address: undefined }));
  expect(screen.getByText("No usable address of its own")).toBeTruthy();
  expect(screen.queryAllByRole("link")).toEqual([]);
});

it("says an address exists but is not shown when it is on the private network", () => {
  show(answer({ address: undefined, privateAddressWithheld: true }));

  expect(
    screen.getByText(
      "Its address is on your private network, which only organization admins can see",
    ),
  ).toBeTruthy();
  expect(screen.queryByText("No usable address of its own")).toBeNull();
  expect(copyLinear()).toBeNull();
});

it("lets the server's address wrap on a narrow screen and holds a width only beside a gateway name", () => {
  show(answer({ gateways: [engineering] }));

  const own = screen.getByText("speakeasy.example.com/mcp/linear");
  expect(own.className).toContain("break-all");
  expect(own.className).not.toContain("min-w-48");
  expect(
    screen.getByText("mcp.example.com/mcp/engineering").className,
  ).toContain("min-w-48");
});

it("keeps the same line before the answer, without gateways and with them", () => {
  const waiting = show(undefined).container.firstElementChild?.className;
  cleanup();
  const alone = show(answer()).container.firstElementChild?.className;
  cleanup();
  const served = show(answer({ gateways: [engineering] })).container
    .firstElementChild?.className;

  // The same line in every state: the gateways join it.
  expect(waiting).toContain("sm:min-h-6");
  expect(alone).toBe(waiting);
  expect(served).toBe(waiting);
});

it("puts several gateways behind one control that lists each with its address", () => {
  show(
    answer({
      gateways: [
        engineering,
        gateway("support", "Customer support and success"),
        gateway("finance", "Finance and operations"),
      ],
    }),
  );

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
  show(answer({ gateways: [engineering, gateway("gateway_sales", "Sales")] }));

  fireEvent.click(screen.getByRole("button", { name: "2 gateways" }));

  // The first gateway's name, not a copy button, so Tab runs down the list.
  await waitFor(() => expect(document.activeElement).toBe(engineeringLink()));
  const list = screen.getByRole("dialog", {
    name: "Gateways the agent can call Linear through",
  });
  expect(list.className).toContain(
    "max-h-[var(--radix-popover-content-available-height)]",
  );
  expect(list.className).toContain("overflow-y-auto");
});
