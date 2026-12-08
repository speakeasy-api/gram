import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import {
  QueryCache,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { invalidateAgentsListPolicyGrants } from "@gram/client/react-query/agentsListPolicyGrants.js";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AssistantKitMCPAccess } from "./AssistantKitMCPAccess";

const state = vi.hoisted(() => ({
  create: vi.fn().mockResolvedValue(undefined),
  remove: vi.fn().mockResolvedValue(undefined),
  canWrite: true,
  loadAudience: vi.fn(),
  grants: [] as unknown[],
  checkPolicyGrants: vi.fn(),
  servers: [] as unknown[],
}));
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ activeOrganizationId: "org", user: { id: "user" } }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useProjectSlugForRequests: () => "project",
  useSdkClient: () => ({
    agents: { checkPolicyGrants: state.checkPolicyGrants },
  }),
}));
vi.mock("@gram/client/react-query/agent.js", () => ({
  useAgent: () => ({
    data: {
      permissions: { write: state.canWrite },
      ownerProfile: { displayName: "Ada Owner" },
    },
  }),
}));
vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: () => ({ data: { mcpServers: state.servers } }),
}));
vi.mock("@gram/client/react-query/agentsListPolicyGrants.js", () => ({
  useAgentsListPolicyGrants: () => ({ data: state.grants }),
  invalidateAgentsListPolicyGrants: vi.fn(),
}));
vi.mock("@gram/client/react-query/resourceAudience.js", () => ({
  useResourceAudience: (request: unknown) => {
    state.loadAudience(request);
    return {
      data: {
        entries: [
          {
            principalUrn: "role:research",
            displayName: "Research",
            kind: "role",
            appliesTo: "resource",
            level: "use",
            agentIds: ["agent"],
          },
        ],
      },
    };
  },
  invalidateResourceAudience: vi.fn(),
}));
vi.mock("@gram/client/react-query/agentsCreatePolicyGrant.js", () => ({
  useAgentsCreatePolicyGrantMutation: () => ({ mutateAsync: state.create }),
}));
vi.mock("@gram/client/react-query/agentsDeletePolicyGrant.js", () => ({
  useAgentsDeletePolicyGrantMutation: () => ({ mutateAsync: state.remove }),
}));

beforeEach(() => {
  state.canWrite = true;
  state.grants = [];
  state.servers = [hostedServer(0)];
  vi.clearAllMocks();
  state.checkPolicyGrants.mockResolvedValue({
    results: [{ allowed: true }],
  });
});
afterEach(cleanup);

const selector = {
  resourceKind: "mcp",
  resourceId: "toolset",
  projectId: "project",
};

function hostedServer(n: number) {
  const suffix = n === 0 ? "" : ` ${n}`;
  return {
    id: `server${suffix}`,
    toolsetId: n === 0 ? "toolset" : `toolset-${n}`,
    projectId: "project",
    name: `Hosted server${suffix}`,
  };
}

function renderEditor(client = new QueryClient()) {
  return render(
    <QueryClientProvider client={client}>
      <AssistantKitMCPAccess agentId="agent" />
    </QueryClientProvider>,
  );
}

function connectBox(name = "Hosted server") {
  return screen.getByRole("checkbox", {
    name: `Direct Connect access to ${name}`,
  });
}

it("keeps inherited access separate from the checkbox and grants on the hosted resource ID", async () => {
  renderEditor();
  expect(state.loadAudience).not.toHaveBeenCalled();
  fireEvent.click(
    screen.getByRole("button", { name: "Check agent access to Hosted server" }),
  );
  expect(state.loadAudience).toHaveBeenCalledWith({
    resourceKind: "mcp",
    resourceId: "toolset",
  });
  expect(
    screen.getByText("Agent access: All tools · via Research"),
  ).toBeTruthy();
  const checkbox = screen.getByRole("checkbox", {
    name: "Direct Connect access to Hosted server",
  });
  expect(checkbox.getAttribute("aria-checked")).toBe("false");
  await waitFor(() => expect(checkbox.hasAttribute("disabled")).toBe(false));
  fireEvent.click(checkbox);
  await waitFor(() =>
    expect(state.create).toHaveBeenCalledWith({
      request: {
        createAgentPolicyGrantForm: {
          agentId: "agent",
          effect: "allow",
          scope: "mcp:connect",
          selector,
        },
      },
    }),
  );
});

it("removes only the direct Connect grant using its expected policy", async () => {
  state.grants = [
    {
      id: "unscoped",
      effect: "allow",
      scope: "mcp:connect",
      selector: { ...selector, projectId: undefined },
    },
    { id: "direct", effect: "allow", scope: "mcp:connect", selector },
    {
      id: "conditioned",
      effect: "allow",
      scope: "mcp:connect",
      selector: { ...selector, tool: "search" },
    },
    { id: "auth", effect: "allow", scope: "mcp:auth", selector },
  ];
  renderEditor();
  const checkbox = screen.getByRole("checkbox");
  expect(checkbox.getAttribute("aria-checked")).toBe("true");
  fireEvent.click(checkbox);
  await waitFor(() => expect(state.remove).toHaveBeenCalledOnce());
  expect(state.remove).toHaveBeenCalledWith({
    request: {
      deleteAgentPolicyGrantForm: {
        agentId: "agent",
        grantId: "direct",
        expectedPolicy: { scope: "mcp:connect", selector },
      },
    },
  });
});

it("leaves the access explanation visible without showing write controls to readers", () => {
  state.canWrite = false;
  renderEditor();
  expect(state.loadAudience).not.toHaveBeenCalled();
  fireEvent.click(
    screen.getByRole("button", { name: "Check agent access to Hosted server" }),
  );
  expect(state.loadAudience).toHaveBeenCalledWith({
    resourceKind: "mcp",
    resourceId: "toolset",
  });
  expect(
    screen.getByText("Agent access: All tools · via Research"),
  ).toBeTruthy();
  expect(screen.queryByRole("checkbox")).toBeNull();
});

it("disables a server the owner cannot connect to and says why", async () => {
  state.checkPolicyGrants.mockResolvedValue({
    results: [{ allowed: false, limitedBy: "owner" }],
  });
  renderEditor();
  expect(
    await screen.findByText(
      "Ada Owner owns this agent and doesn't have full Connect access to Hosted server, so the agent can't be given it.",
    ),
  ).toBeTruthy();
  expect(state.checkPolicyGrants).toHaveBeenCalledWith(
    {
      checkAgentPolicyGrantsForm: {
        agentId: "agent",
        policyGrants: [{ effect: "allow", scope: "mcp:connect", selector }],
      },
    },
    undefined,
    expect.anything(),
  );
  const checkbox = screen.getByRole("checkbox", {
    name: "Direct Connect access to Hosted server",
  });
  expect(checkbox.hasAttribute("disabled")).toBe(true);
});

it("names the editor when their own access is what is missing", async () => {
  state.checkPolicyGrants.mockResolvedValue({
    results: [{ allowed: false, limitedBy: "caller" }],
  });
  renderEditor();
  expect(
    await screen.findByText(
      "You don't have full Connect access to Hosted server, so you can't give it to the agent.",
    ),
  ).toBeTruthy();
});

it("does not check servers the agent already has directly", async () => {
  state.grants = [
    { id: "direct", effect: "allow", scope: "mcp:connect", selector },
  ];
  renderEditor();
  await waitFor(() =>
    expect(
      screen
        .getByRole("checkbox", {
          name: "Direct Connect access to Hosted server",
        })
        .getAttribute("aria-checked"),
    ).toBe("true"),
  );
  expect(state.checkPolicyGrants).not.toHaveBeenCalled();
});

it("holds new Connect grants until the check answers, and falls back to the save if it fails", async () => {
  let reject: (error: Error) => void = () => {};
  state.checkPolicyGrants.mockReturnValue(
    new Promise((_, fail) => {
      reject = fail;
    }),
  );
  renderEditor();
  const checkbox = screen.getByRole("checkbox", {
    name: "Direct Connect access to Hosted server",
  });
  expect(checkbox.hasAttribute("disabled")).toBe(true);
  fireEvent.click(checkbox);
  expect(state.create).not.toHaveBeenCalled();
  reject(new Error("Check failed"));
  await waitFor(() => expect(checkbox.hasAttribute("disabled")).toBe(false));
});

it("lets a checked batch's rows through while a later batch is still pending", async () => {
  state.servers = Array.from({ length: 101 }, (_, i) => hostedServer(i + 1));
  state.checkPolicyGrants
    .mockResolvedValueOnce({
      results: Array.from({ length: 100 }, () => ({ allowed: true })),
    })
    .mockReturnValueOnce(new Promise(() => {}));
  renderEditor();
  await waitFor(() =>
    expect(connectBox("Hosted server 1").hasAttribute("disabled")).toBe(false),
  );
  expect(connectBox("Hosted server 101").hasAttribute("disabled")).toBe(true);
});

it("holds new Connect grants while a cached answer is rechecked", async () => {
  const client = new QueryClient();
  const first = renderEditor(client);
  await waitFor(() =>
    expect(connectBox().hasAttribute("disabled")).toBe(false),
  );
  first.unmount();
  state.checkPolicyGrants.mockReturnValue(new Promise(() => {}));
  renderEditor(client);
  expect(connectBox().hasAttribute("disabled")).toBe(true);
  fireEvent.click(connectBox());
  expect(state.create).not.toHaveBeenCalled();
});

it("passes an expired session on instead of falling back to the save", async () => {
  const onError = vi.fn();
  state.checkPolicyGrants.mockRejectedValue(
    new GramError("unauthorized", {
      response: new Response(null, { status: 401 }),
      request: new Request(
        "https://app.getgram.ai/rpc/agents.checkPolicyGrants",
      ),
      body: "",
    }),
  );
  renderEditor(
    new QueryClient({
      queryCache: new QueryCache({
        onError: (error) => {
          onError(error);
        },
      }),
    }),
  );
  await waitFor(() => {
    expect(onError).toHaveBeenCalled();
  });
});

it("keeps new grants off when the check itself is refused", async () => {
  state.checkPolicyGrants.mockRejectedValue(
    new GramError("forbidden", {
      response: new Response(null, { status: 403 }),
      request: new Request(
        "https://app.getgram.ai/rpc/agents.checkPolicyGrants",
      ),
      body: "",
    }),
  );
  renderEditor();
  expect(
    await screen.findByText(/can't be given to the agent right now/),
  ).toBeTruthy();
  expect(connectBox().hasAttribute("disabled")).toBe(true);
  fireEvent.click(connectBox());
  expect(state.create).not.toHaveBeenCalled();
});

it("checks again after a refused save", async () => {
  renderEditor();
  await waitFor(() => {
    expect(connectBox().hasAttribute("disabled")).toBe(false);
  });
  state.checkPolicyGrants.mockResolvedValue({
    results: [{ allowed: false, limitedBy: "owner" }],
  });
  state.create.mockRejectedValueOnce(new Error("Grant refused"));
  fireEvent.click(connectBox());
  expect(
    await screen.findByText(/Ada Owner owns this agent and doesn't have full/),
  ).toBeTruthy();
  expect(connectBox().hasAttribute("disabled")).toBe(true);
});

it("does not blame the owner for a refused check", async () => {
  state.checkPolicyGrants.mockRejectedValue(
    new GramError("forbidden", {
      response: new Response(null, { status: 403 }),
      request: new Request(
        "https://app.getgram.ai/rpc/agents.checkPolicyGrants",
      ),
      body: "",
    }),
  );
  renderEditor();
  expect(await screen.findByText(/the access check was refused/)).toBeTruthy();
  expect(screen.queryByText(/no longer an active member/)).toBeNull();
});

it("does not recheck other servers after a successful save", async () => {
  state.servers = [hostedServer(1), hostedServer(2)];
  state.checkPolicyGrants.mockImplementation(
    (request: { checkAgentPolicyGrantsForm: { policyGrants: unknown[] } }) =>
      Promise.resolve({
        results: request.checkAgentPolicyGrantsForm.policyGrants.map(() => ({
          allowed: true,
        })),
      }),
  );
  renderEditor();
  await waitFor(() => {
    expect(connectBox("Hosted server 1").hasAttribute("disabled")).toBe(false);
  });
  const calls = state.checkPolicyGrants.mock.calls.length;
  fireEvent.click(connectBox("Hosted server 1"));
  await waitFor(() => {
    expect(state.create).toHaveBeenCalled();
  });
  await waitFor(() => {
    expect(connectBox("Hosted server 2").hasAttribute("disabled")).toBe(false);
  });
  expect(state.checkPolicyGrants.mock.calls.length).toBe(calls);
});

it("keeps a refusal when a later recheck fails", async () => {
  const client = new QueryClient();
  state.checkPolicyGrants.mockResolvedValue({
    results: [{ allowed: false, limitedBy: "owner" }],
  });
  renderEditor(client);
  expect(
    await screen.findByText(/Ada Owner owns this agent and doesn't have full/),
  ).toBeTruthy();
  state.checkPolicyGrants.mockRejectedValue(new Error("Network unavailable"));
  await client.invalidateQueries({ queryKey: ["agent-policy-check", "agent"] });
  await waitFor(() => {
    expect(client.isFetching({ queryKey: ["agent-policy-check"] })).toBe(0);
  });
  expect(
    screen.getByText(/Ada Owner owns this agent and doesn't have full/),
  ).toBeTruthy();
  expect(connectBox().hasAttribute("disabled")).toBe(true);
});

it("keeps a newer allow from another batch when a recheck fails", async () => {
  const client = new QueryClient();
  client.setQueryData(
    ["agent-policy-check", "agent", "mcp-connect", ["toolset"]],
    [{ allowed: false, limitedBy: "owner" }],
    { updatedAt: 1 },
  );
  client.setQueryData(
    ["agent-policy-check", "agent", "mcp-connect", ["toolset", "toolset-9"]],
    [{ allowed: true }, { allowed: true }],
    { updatedAt: 2 },
  );
  state.checkPolicyGrants.mockRejectedValue(new Error("Network unavailable"));
  renderEditor(client);
  await waitFor(() => {
    expect(connectBox().hasAttribute("disabled")).toBe(false);
  });
  expect(screen.queryByText(/doesn't have full Connect access/)).toBeNull();
});

it("refreshes the grant list after a failed save without waiting for checks", async () => {
  state.servers = [hostedServer(1), hostedServer(2)];
  state.grants = [
    {
      id: "direct",
      effect: "allow",
      scope: "mcp:connect",
      selector: { ...selector, resourceId: "toolset-1" },
    },
  ];
  renderEditor();
  await waitFor(() => {
    expect(connectBox("Hosted server 2").hasAttribute("disabled")).toBe(false);
  });
  state.checkPolicyGrants.mockReturnValue(new Promise(() => {}));
  state.remove.mockRejectedValueOnce(new Error("Not found"));
  fireEvent.click(connectBox("Hosted server 1"));
  await waitFor(() => {
    expect(invalidateAgentsListPolicyGrants).toHaveBeenCalled();
  });
});

it("asks once for two servers in front of the same toolset", async () => {
  state.servers = [
    hostedServer(0),
    { ...hostedServer(0), id: "wrapper", name: "Second wrapper" },
  ];
  renderEditor();
  await waitFor(() => {
    expect(connectBox("Second wrapper").hasAttribute("disabled")).toBe(false);
  });
  expect(state.checkPolicyGrants).toHaveBeenCalledOnce();
  expect(
    state.checkPolicyGrants.mock.calls[0]?.[0].checkAgentPolicyGrantsForm
      .policyGrants,
  ).toHaveLength(1);
});
