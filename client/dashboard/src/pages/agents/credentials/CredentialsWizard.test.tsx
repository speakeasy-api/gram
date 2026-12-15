import {
  QueryClient,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import { ServiceError } from "@gram/client/models/errors/serviceerror.js";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { invalidateAgentPolicy } from "../agent-policy-grants";
import { CredentialsWizard } from "./CredentialsWizard";

const mocks = vi.hoisted(() => ({
  createAgent: vi.fn(),
  createKey: vi.fn(),
  listKeys: vi.fn(),
  // The agent's keys as its own pages read them; `undefined` while that read
  // is pending or has failed. Not called while the read is disabled.
  agentKeys: vi.fn(),
  listDelegableGrants: vi.fn(),
  checkPolicyGrants: vi.fn(),
  checkAuthGrant: vi.fn(),
  mcpServers: vi.fn(),
  // Holds the token endpoints in their loading state.
  tokenEndpointsPending: false,
  getMcpServer: vi.fn(),
  updateMcpServer: vi.fn(),
  toolsets: vi.fn(),
  fetch: vi.fn(),
  platforms: vi.fn(),
  tokenEndpoints: vi.fn(),
  platformsStatus: "success" as "success" | "pending" | "error",
  registerIssuer: vi.fn(),
  admitSubject: vi.fn(),
  withdrawSubject: vi.fn(),
  withdrawIssuer: vi.fn(),
  workloadIssuers: vi.fn(),
  workloadAdmissions: vi.fn(),
  workloadList: vi.fn(),
  projectId: "project_one",
  canFederate: true,
  // A grant that reaches every workload, blocked on this organization's own
  // workload collection, which is what saving a rule is checked against.
  workloadCollectionBlocked: false,
  // Sign-ins as the agent, for the Claude Tag check step.
  listSessions: vi.fn(),
  canReadWorkloads: true,
  canIngestHooks: false,
  renameAgent: vi.fn(),
  createGrant: vi.fn(),
  deleteGrant: vi.fn(),
  extendAgentKeys: vi.fn(),
  // The shared credentials each server offers a key, for every server.
  choices: [] as { id: string; name: string; clientType: string }[],
  agentList: vi.fn(),
  nameCheckFails: false,
  // The project's workload identities have not been read yet, or failed.
  // "stale": a failed refetch that kept its last answer.
  workloadIdentitiesMissing: null as null | "pending" | "error" | "stale",
  // The setup's own policy read alone, while the held rule stays loaded.
  setupPolicyRead: null as null | "pending" | "error",
  // The agent sign-in lookup alone: unanswered, failed, or partial.
  signInLookup: null as null | "pending" | "error" | "incomplete",
  // Rules the lookup no longer lists, though a project's read still does.
  lookupOmits: new Set<string>(),
  refetchWorkloadIdentities: vi.fn(),
  // Bumped to re-read the policy mocks, as a refetch landing would.
  policyVersion: 0,
  policyListeners: new Set<() => void>(),
  sessions: vi.fn(),
  sessionClients: vi.fn(),
  // The registrations the runtime requires of a server, by server id. A
  // server left out requires every registration its issuer lists.
  requiredClientIds: {} as Record<string, string[]>,
  serverAuth: vi.fn(),
  bindings: vi.fn(),
  attach: vi.fn(),
  detach: vi.fn(),
  plugins: vi.fn(),
  getPlugin: vi.fn(),
  listPolicyGrants: vi.fn(),
  // The organization's custom domain, if any.
  projectGatewayURL:
    "https://api.example.test/mcp/gateway/example/projects/main" as
      | string
      | undefined,
  runtimeGatewayReason: undefined as string | undefined,
  runtimeGateway: vi.fn(),
  customDomains: [] as {
    domain: string;
    ipAllowlist: string[];
    verified: boolean;
    activated: boolean;
  }[],
}));

vi.mock("@gram/client/react-query/agentRuntimeGateway.js", () => ({
  useAgentRuntimeGateway: (...args: unknown[]) => {
    mocks.runtimeGateway(...args);
    return {
      isPending: false,
      isError: false,
      data: mocks.projectGatewayURL
        ? { available: true, url: mocks.projectGatewayURL }
        : {
            available: false,
            unavailableReason:
              mocks.runtimeGatewayReason ?? "machine_access_disabled",
          },
    };
  },
}));

vi.mock("@gram/client/react-query/mcpServerAuthClientChoices.js", () => ({
  useMcpServerAuthClientChoices: () => ({
    isError: false,
    isSuccess: true,
    data: { choices: mocks.choices },
  }),
}));

vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({ data: { members: [] } }),
}));
vi.mock("@gram/client/react-query/remoteSessionsAttachBinding.js", () => ({
  useRemoteSessionsAttachBindingMutation: () => ({ mutateAsync: mocks.attach }),
}));
vi.mock("@gram/client/react-query/listDomains.js", () => ({
  useListDomains: () => ({
    data: { domains: mocks.customDomains },
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/remoteSessionsDetachBinding.js", () => ({
  useRemoteSessionsDetachBindingMutation: () => ({ mutateAsync: vi.fn() }),
}));

vi.mock("@/lib/utils", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/utils")>()),
  firstPartyConnectUrl: (url: string | undefined) =>
    url
      ? `${new URL(url, "https://speakeasy.example")}/connect/first-party`
      : undefined,
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({
    id: "org_example",
    name: "Example Org",
    slug: "example",
    // Two, so a wildcard that names no project can be told apart from one
    // scoped to the project the agent is labelled with.
    projects: [
      { id: "project_one", name: "Project one", slug: "project-one" },
      { id: "project_two", name: "Project two", slug: "project-two" },
    ],
  }),
  useProject: () => ({
    id: mocks.projectId,
    name: "Project one",
    slug: "project-one",
  }),
  useSession: () => ({
    user: { id: "user_owner", displayName: "Example Owner", email: "o@e.test" },
  }),
}));
// The name check answers as soon as a name is typed rather than after the
// pause the page waits for.
vi.mock("@/hooks/useDebouncedValue", () => ({
  useDebouncedValue: <T,>(value: T) => value,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    agents: {
      list: async () => {
        if (mocks.nameCheckFails) throw new Error("network down");
        return { result: { items: mocks.agentList() } };
      },
      create: mocks.createAgent,
      listSessions: mocks.listSessions,
      listDelegableGrants: mocks.listDelegableGrants,
      listPolicyGrants: mocks.listPolicyGrants,
      // The up-front sign-in check is answered apart from the server checks,
      // so tests about those count and read only their own requests.
      checkPolicyGrants: (request: CheckRequest) =>
        request.checkAgentPolicyGrantsForm.policyGrants.some(
          (grant) => grant.scope === "mcp:auth",
        )
          ? mocks.checkAuthGrant(request)
          : mocks.checkPolicyGrants(request),
    },
    keys: {
      create: mocks.createKey,
      list: mocks.listKeys,
      extendAgentKeys: mocks.extendAgentKeys,
    },
    plugins: { getPlugin: mocks.getPlugin },
    // Moving a server onto the agent's provider, from the Credential step.
    mcpServers: { get: mocks.getMcpServer, update: mocks.updateMcpServer },
    // Read per project, for the projects that trust a platform on their own.
    // Each project sees its own rows among every issuer listed.
    workloadIdentities: {
      list: mocks.workloadList,
      withdrawIssuer: mocks.withdrawIssuer,
    },
    authClients: {
      listMcpServerChoices: async () => ({ choices: mocks.choices }),
      // How each server signs in upstream, read from its own auth clients.
      getMcpServerAuthentication: mocks.serverAuth,
    },
    // A person's own connections, read once per project before the agent
    // exists and as the agent's candidates once it does.
    remoteSessions: {
      list: async (request: object) => [
        { result: { items: await mocks.sessions(request) } },
      ],
      listBindings: async () => ({ items: await mocks.bindings() }),
      attachBinding: mocks.attach,
      detachBinding: mocks.detach,
      // The runtime requires every registration the issuer lists unless a
      // test says otherwise.
      // Read through the issuer list's own data without recording a call,
      // so tests that count or inspect those calls are unaffected.
      listServerClientAssociations: async (request: {
        gramProject?: string;
        mcpServerId: string;
      }) => {
        const pinned = mocks.requiredClientIds[request.mcpServerId];
        if (pinned) return { associations: [], requiredClientIds: pinned };
        const read = mocks.sessionClients.getMockImplementation();
        const clients = ((read
          ? await read({ gramProject: request.gramProject })
          : []) ?? []) as Array<{ id: string }>;
        return {
          associations: [],
          requiredClientIds: clients.map((client) => client.id),
        };
      },
    },
    remoteSessionClients: {
      list: async (request: object) => [
        { result: { items: await mocks.sessionClients(request) } },
      ],
    },
  }),
  // The server list links out to a server's settings, and routes read the
  // slugs to build that href.
  useSlugs: () => ({ orgSlug: "acme", projectSlug: "default" }),
}));
// The credential step offers workload identity, which reads the catalog the
// server ships and the caller's permission to trust a platform.
vi.mock("@gram/client/react-query/workloadPlatforms.js", () => ({
  // A disabled query never fetches and, like react-query, stays pending.
  useWorkloadPlatforms: (
    _request: unknown,
    _security: unknown,
    options?: { enabled?: boolean },
  ) => {
    if (options?.enabled === false) {
      return {
        data: undefined,
        isPending: true,
        isError: false,
        refetch: vi.fn(),
      };
    }
    return {
      data:
        mocks.platformsStatus === "success"
          ? { platforms: mocks.platforms() }
          : undefined,
      isPending: mocks.platformsStatus === "pending",
      isError: mocks.platformsStatus === "error",
      refetch: vi.fn(),
    };
  },
}));
// Reading the workload catalog and sending hook events are their own
// permissions; everything else this flow checks follows canFederate.
let hasScopeOverride: (scope: string) => boolean | undefined = () => undefined;
function hasScope(scope: string): boolean {
  const overridden = hasScopeOverride(scope);
  if (overridden !== undefined) return overridden;
  if (scope === "workload:read") return mocks.canReadWorkloads;
  if (scope === "org:hooks_ingest") return mocks.canIngestHooks;
  return mocks.canFederate;
}
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    can: (check: { scope: string; collection: boolean }) =>
      !(
        mocks.workloadCollectionBlocked &&
        check.collection &&
        check.scope === "workload:write"
      ) && hasScope(check.scope),
    hasAllScopes: (scopes: string[]) => scopes.every(hasScope),
    hasAnyScope: (scopes: string[]) => scopes.some(hasScope),
    hasScope,
    isLoading: false,
  }),
}));
vi.mock("@gram/client/react-query/workloadIdentities.js", async () => {
  const { useSyncExternalStore } =
    await vi.importActual<typeof import("react")>("react");
  return {
    useWorkloadIdentities: (
      request: { gramProject?: string } | undefined,
      _client: unknown,
      options?: { enabled?: boolean },
    ) => {
      useSyncExternalStore(
        (listener) => {
          mocks.policyListeners.add(listener);
          return () => {
            mocks.policyListeners.delete(listener);
          };
        },
        () => mocks.policyVersion,
      );
      // The held-rule read is the one that can be disabled.
      const setupRead =
        options !== undefined && !("enabled" in options)
          ? mocks.setupPolicyRead
          : null;
      return {
        // A failed refetch keeps the last answer.
        data:
          (mocks.workloadIdentitiesMissing !== null &&
            mocks.workloadIdentitiesMissing !== "stale") ||
          setupRead === "pending"
            ? undefined
            : {
                issuers: mocks.workloadIssuers(),
                // By the project asked about, for a test that tells them apart.
                admissions: mocks.workloadAdmissions(request?.gramProject),
              },
        isError:
          mocks.workloadIdentitiesMissing === "error" ||
          mocks.workloadIdentitiesMissing === "stale" ||
          setupRead === "error",
        dataUpdatedAt: Date.now(),
        refetch: mocks.refetchWorkloadIdentities,
      };
    },
    invalidateAllWorkloadIdentities: vi.fn(),
  };
});
// The server's lookup of every rule naming the agent, in whichever project:
// the union of both test projects' policies, failing with them.
vi.mock("@gram/client/react-query/workloadAgentSignIn.js", async () => {
  const { useSyncExternalStore } =
    await vi.importActual<typeof import("react")>("react");
  const slugs: Record<string, string> = {
    project_one: "project-one",
    project_two: "project-two",
  };
  return {
    useWorkloadAgentSignIn: (request: { agentId: string }) => {
      useSyncExternalStore(
        (listener) => {
          mocks.policyListeners.add(listener);
          return () => {
            mocks.policyListeners.delete(listener);
          };
        },
        () => mocks.policyVersion,
      );
      const rows = new Map<
        string,
        { id: string; agentId: string; projectId: string }
      >();
      for (const slug of ["project-one", "project-two"]) {
        for (const row of mocks.workloadAdmissions(slug) ?? []) {
          rows.set(row.id, row);
        }
      }
      const missing =
        mocks.signInLookup === "pending" ||
        mocks.signInLookup === "error" ||
        mocks.workloadIdentitiesMissing === "pending" ||
        mocks.workloadIdentitiesMissing === "error";
      return {
        data: missing
          ? undefined
          : {
              complete: mocks.signInLookup !== "incomplete",
              admissions: [...rows.values()]
                .filter(
                  (row) =>
                    row.agentId === request.agentId &&
                    !mocks.lookupOmits.has(row.id),
                )
                .map((row) => ({
                  ...row,
                  projectSlug: slugs[row.projectId] ?? "",
                })),
            },
        isError:
          mocks.signInLookup === "error" ||
          mocks.workloadIdentitiesMissing === "error" ||
          mocks.workloadIdentitiesMissing === "stale",
        isFetching: false,
        dataUpdatedAt: Date.now(),
        refetch: mocks.refetchWorkloadIdentities,
      };
    },
    invalidateAllWorkloadAgentSignIn: vi.fn(),
  };
});
// The Claude Tag check step's conversation reads, which find nothing.
vi.mock("@gram/client/react-query/listChats.js", () => ({
  useListChats: () => ({ isSuccess: true, data: { chats: [] } }),
}));
vi.mock("@gram/client/react-query/workloadTokenEndpoints.js", () => ({
  useWorkloadTokenEndpoints: () => ({
    data: mocks.tokenEndpointsPending
      ? undefined
      : { items: mocks.tokenEndpoints() },
    isPending: mocks.tokenEndpointsPending,
    isError: false,
  }),
}));
vi.mock("@gram/client/react-query/registerWorkloadIssuer.js", () => ({
  useRegisterWorkloadIssuerMutation: () => ({
    mutateAsync: mocks.registerIssuer,
  }),
}));
vi.mock("@gram/client/react-query/admitWorkloadSubject.js", () => ({
  useAdmitWorkloadSubjectMutation: () => ({ mutateAsync: mocks.admitSubject }),
}));
vi.mock("@gram/client/react-query/withdrawWorkloadSubject.js", () => ({
  useWithdrawWorkloadSubjectMutation: () => ({
    mutateAsync: mocks.withdrawSubject,
  }),
}));
// Editing writes through these three: the name, and the grants that decide
// which servers the agent reaches.
vi.mock("@gram/client/react-query/renameAgent.js", () => ({
  useRenameAgentMutation: () => ({ mutateAsync: mocks.renameAgent }),
}));
vi.mock("@gram/client/react-query/agentsCreatePolicyGrant.js", () => ({
  useAgentsCreatePolicyGrantMutation: () => ({
    mutateAsync: mocks.createGrant,
  }),
}));
vi.mock("@gram/client/react-query/agentsDeletePolicyGrant.js", () => ({
  useAgentsDeletePolicyGrantMutation: () => ({
    mutateAsync: mocks.deleteGrant,
  }),
}));
// The GitHub Actions setup lists the plugins the job will receive.
vi.mock("@gram/client/react-query/plugins.js", () => ({
  usePlugins: () => ({
    data: { plugins: mocks.plugins() },
    isPending: false,
    isError: false,
  }),
}));
vi.mock("@gram/client/react-query/listAPIKeys.js", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useListAPIKeys: (
    request: unknown,
    _security: unknown,
    options: { enabled?: boolean },
  ) => {
    const keys = options.enabled ? mocks.agentKeys(request) : undefined;
    return keys === undefined
      ? { data: undefined, isSuccess: false }
      : { data: { keys }, isSuccess: true };
  },
}));
// Only read to keep a prefilled name from colliding with one in use.
vi.mock("@gram/client/react-query/agents.js", () => ({
  useAgents: () => ({ data: { result: { items: mocks.agentList() } } }),
}));
// The move's confirmation previews who is connected to the server.
vi.mock("@gram/client/react-query/mcpServerUsageImpact.js", () => ({
  useMcpServerUsageImpact: (
    _request: unknown,
    _security: unknown,
    options?: { enabled?: boolean },
  ) =>
    options?.enabled === false
      ? { data: undefined, isFetching: false, isPending: true, isError: false }
      : {
          data: {
            serverName: "GitHub",
            signInRequired: true,
            sharedSignIn: false,
            activeConnectionCount: 0,
            activeSubjectCount: 0,
            sharedConnectionCount: 0,
            subjects: [],
            subjectsTruncated: false,
          },
          isFetching: false,
          isPending: false,
          isError: false,
        },
}));
// The move's confirmation previews where clients sign in; nothing to show here.
vi.mock("@gram/client/react-query/userSessionIssuerAttachImpact.js", () => ({
  useUserSessionIssuerAttachImpact: () => ({
    data: undefined,
    isError: false,
    isFetching: false,
  }),
}));
vi.mock("@gram/client/react-query/listMcpServersForOrg.js", () => ({
  useListMcpServersForOrg: (_r: unknown, _s: unknown, options: object) =>
    useQuery({
      queryKey: ["org-mcp-servers"],
      queryFn: () => mocks.mcpServers(),
      ...options,
    }),
}));
vi.mock("@gram/client/react-query/listToolsetsForOrg.js", () => ({
  useListToolsetsForOrg: (_r: unknown, _s: unknown, options: object) =>
    useQuery({
      queryKey: ["org-toolsets"],
      queryFn: () => mocks.toolsets(),
      ...options,
    }),
}));
vi.mock("../agent-policy-grants", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../agent-policy-grants")>()),
  invalidateAgentPolicy: vi.fn(),
}));
// The gateways that serve each server are read per row on the MCP sign-in
// tab and have their own tests; here no gateway serves any of them.
vi.mock("./useServerGateways", () => ({
  useServerGateways: () => new Map(),
}));
vi.mock("./useGatewayAddresses", () => ({
  useReachableAddresses: (server: { mcpUrl?: string }) => ({
    server: server.mcpUrl,
    gateways: [],
    settled: true,
  }),
}));
// Highlighting is asynchronous and splits code into token elements; the
// snippet's text is what these tests read.
vi.mock("./CodeBlock", () => ({
  CodeBlock: ({ value, label }: { value: string; label: string }) => (
    <pre aria-label={label}>{value}</pre>
  ),
}));

const grant = {
  effect: "allow",
  scope: "mcp:connect",
  selector: {
    resourceKind: "mcp",
    resourceId: "toolset_one",
    projectId: "project_one",
  },
};

function setup(initialPlatformKey?: string, initialEntry = "/") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const onDone = vi.fn();
  const view = render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={client}>
        <CredentialsWizard
          initialPlatformKey={initialPlatformKey}
          onDone={(id) => {
            onDone(id);
          }}
          // The real cadence is five seconds, which the verify test would have
          // to either outwait or race.
          verifyPollMs={20}
        />
      </QueryClientProvider>
    </MemoryRouter>,
  );
  return { ...view, onDone };
}

async function continueFromAuthentication() {
  await screen.findByRole("heading", { name: "MCP sign-in" });
  const next = screen.getByRole("button", { name: "Continue" });
  await waitFor(() => expect(next.hasAttribute("disabled")).toBe(false));
  fireEvent.click(next);
}

/** Continue, once the typed name has been checked and found free. */
async function nameChecked() {
  await waitFor(() =>
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(false),
  );
}

async function reachCredentialStep() {
  setup();
  fireEvent.change(screen.getByLabelText("Name"), {
    target: { value: "Release Bot" },
  });
  await nameChecked();
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  await continueFromAuthentication();
  return screen.findByRole("button", { name: "Create agent" });
}

type CheckRequest = {
  checkAgentPolicyGrantsForm: {
    policyGrants: { scope: string; selector: { resourceId: string } }[];
  };
};

/**
 * Answers a policy check grant by grant: refused where `refuse` names the
 * grant's resource ("*" for All servers), allowed everywhere else.
 */
function answerChecks(refuse: Record<string, "caller" | "owner"> = {}) {
  return (request: CheckRequest) =>
    Promise.resolve({
      results: request.checkAgentPolicyGrantsForm.policyGrants.map((grant) => {
        const limitedBy = refuse[grant.selector.resourceId];
        return limitedBy === undefined
          ? { allowed: true }
          : { allowed: false, limitedBy };
      }),
    });
}

/**
 * The "All servers" box, once the check of whether it can be saved has
 * answered: until then it cannot be ticked.
 */
async function enabledAllServers() {
  const box = await screen.findByRole("checkbox", { name: "All servers" });
  await waitFor(() => expect(box.hasAttribute("disabled")).toBe(false));
  return box;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
function useProxiedGitHub() {
  mocks.mcpServers.mockResolvedValue({
    mcpServers: [
      {
        id: "server_one",
        name: "GitHub",
        slug: "github",
        projectId: "project_one",
        remoteMcpServerId: "remote_github",
        visibility: "private",
        networkAccessMode: "dual",
        createdAt: new Date(),
        updatedAt: new Date(),
      },
    ],
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.requiredClientIds = {};
  mocks.projectId = "project_one";
  mocks.projectGatewayURL =
    "https://api.example.test/mcp/gateway/example/projects/main";
  mocks.runtimeGatewayReason = undefined;
  mocks.canFederate = true;
  mocks.workloadCollectionBlocked = false;
  mocks.listSessions.mockResolvedValue({ result: { items: [] } });
  mocks.canReadWorkloads = true;
  mocks.canIngestHooks = false;
  mocks.platformsStatus = "success";
  mocks.platforms.mockReturnValue([]);
  mocks.tokenEndpoints.mockReturnValue([]);
  mocks.agentList.mockReturnValue([]);
  mocks.nameCheckFails = false;
  mocks.workloadIdentitiesMissing = null;
  mocks.setupPolicyRead = null;
  mocks.signInLookup = null;
  mocks.lookupOmits = new Set();
  mocks.refetchWorkloadIdentities.mockReset();
  mocks.renameAgent.mockResolvedValue({});
  mocks.createGrant.mockResolvedValue({});
  mocks.deleteGrant.mockResolvedValue({});
  mocks.extendAgentKeys.mockResolvedValue({ keys: [] });
  mocks.choices = [];
  mocks.registerIssuer.mockResolvedValue({ issuerId: "issuer_new" });
  // As the server answers: the rule it created, bound to the issuer pinned.
  mocks.admitSubject.mockImplementation(
    async ({
      request,
    }: {
      request: { admitWorkloadSubjectForm: { issuerId?: string } };
    }) => ({
      admissionId: "admission_new",
      workloadIssuerId: request.admitWorkloadSubjectForm.issuerId,
    }),
  );
  mocks.withdrawSubject.mockResolvedValue({});
  mocks.withdrawIssuer.mockResolvedValue({ issuers: [], admissions: [] });
  mocks.workloadIssuers.mockReturnValue([]);
  mocks.workloadAdmissions.mockReturnValue([]);
  mocks.workloadList.mockImplementation(async () => ({
    issuers: mocks.workloadIssuers(),
    admissions: mocks.workloadAdmissions(),
  }));
  vi.stubGlobal("fetch", mocks.fetch);
  mocks.mcpServers.mockResolvedValue({
    mcpServers: [
      {
        id: "server_one",
        name: "GitHub",
        slug: "github",
        projectId: "project_one",
        toolsetId: "toolset_one",
        visibility: "private",
        networkAccessMode: "dual",
        createdAt: new Date(),
        updatedAt: new Date(),
      },
    ],
  });
  mocks.toolsets.mockResolvedValue({ toolsets: [] });
  mocks.sessions.mockResolvedValue([]);
  mocks.sessionClients.mockResolvedValue([]);
  mocks.serverAuth.mockResolvedValue({
    status: "configured",
    clients: [
      {
        id: "auth_personal",
        clientType: "remote_session",
        enabled: true,
        personal: true,
        remoteSessionClientId: "client_linear",
      },
    ],
  });
  mocks.bindings.mockResolvedValue([]);
  mocks.attach.mockResolvedValue({});
  mocks.plugins.mockReturnValue([]);
  mocks.getPlugin.mockReset();
  mocks.listPolicyGrants.mockResolvedValue([]);
  mocks.customDomains = [];
  mocks.createAgent.mockResolvedValue({ id: "agent_new", name: "Release Bot" });
  mocks.listDelegableGrants.mockResolvedValue([grant]);
  mocks.checkPolicyGrants.mockImplementation(answerChecks());
  mocks.checkAuthGrant.mockResolvedValue({ results: [{ allowed: true }] });
  mocks.createKey.mockResolvedValue({ id: "key_new", key: "gram_secret" });
  mocks.listKeys.mockResolvedValue({ keys: [] });
  mocks.agentKeys.mockReturnValue([]);
  mocks.fetch.mockResolvedValue({
    ok: true,
    json: () => Promise.resolve({ code: "setup_code" }),
  });
});

describe("Provisioning a new agent", () => {
  it("starts the draft over when reloaded past its first step", async () => {
    // Nothing of a new agent's draft survives a reload, so the install step
    // has no name to create an agent with and no key to show.
    setup(undefined, "/?step=3");

    expect(await screen.findByLabelText("Name")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Issue a key" })).toBeNull();
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("starts the draft over from a link past the last step", async () => {
    setup(undefined, "/?step=9");

    expect(await screen.findByLabelText("Name")).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: /Done|Skip for now/ }),
    ).toBeNull();
  });

  it("starts a named platform's draft over at its servers", async () => {
    mocks.platforms.mockReturnValue([platform]);
    setup(platform.key, "/?step=3");

    expect(
      await screen.findByRole("heading", { name: "MCP Selection" }),
    ).toBeTruthy();
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("holds a name another agent has on the first step, whatever its case", async () => {
    mocks.agentList.mockReturnValue([
      { id: "agent_other", name: "Release Bot" },
    ]);
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "release bot" },
    });

    expect((await screen.findByRole("alert")).textContent).toContain(
      "already exists",
    );
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(screen.getByText("Pick a name no other agent has.")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot 2" },
    });
    await nameChecked();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("asks again about a name it already checked before letting it through", async () => {
    setup();
    const field = screen.getByLabelText("Name");
    fireEvent.change(field, { target: { value: "Release Bot" } });
    await nameChecked();
    fireEvent.change(field, { target: { value: "Deploy Bot" } });
    await nameChecked();

    // Taken since it was last asked about.
    mocks.agentList.mockReturnValue([
      { id: "agent_other", name: "Release Bot" },
    ]);
    fireEvent.change(field, { target: { value: "Release Bot" } });
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect((await screen.findByRole("alert")).textContent).toContain(
      "already exists",
    );
  });

  it("lets the server decide when the name check fails", async () => {
    mocks.nameCheckFails = true;
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("will not move on without a name or a server", async () => {
    setup();
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(screen.getByText("Name this agent.")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    await screen.findByRole("heading", { name: "MCP Selection" });
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(screen.getByText("Select at least one MCP server.")).toBeTruthy();
  });

  it("says what the agent can do, with its scopes one focus away", async () => {
    await reachCredentialStep();

    fireEvent.focus(screen.getByText("Call its servers"));
    expect(
      (
        await screen.findAllByText(
          "mcp:auth on all credentials (narrow them on the agent's Permissions page)",
        )
      ).length,
    ).toBeGreaterThan(0);
    expect(
      screen.getAllByText("mcp:connect on the selected servers").length,
    ).toBeGreaterThan(0);
  });

  it("says nothing about what it can do until a server is chosen", async () => {
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    expect(screen.queryByText("Call its servers")).toBeNull();

    fireEvent.click(server);
    expect(screen.getByText("Call its servers")).toBeTruthy();
  });

  it("names all servers in its scopes under All servers", async () => {
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Everything here" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());

    fireEvent.focus(screen.getByText("Call its servers"));
    expect(
      (await screen.findAllByText("mcp:connect on all servers in the project"))
        .length,
    ).toBeGreaterThan(0);
  });

  it("creates the agent, issues its first key and shows the project gateway", async () => {
    fireEvent.click(await reachCredentialStep());

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    // The policy is the servers the user chose, not a wildcard the key would
    // then have to be narrowed back down from.
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants,
    ).toEqual([
      {
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "toolset_one",
          projectId: "project_one",
        },
      },
      {
        effect: "allow",
        scope: "mcp:auth",
        selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
      },
    ]);
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.projectId,
    ).toBe("project_one");
    expect(mocks.createKey.mock.calls[0]?.[0]?.createKeyForm?.agentId).toBe(
      "agent_new",
    );

    const claude = await screen.findByLabelText("Claude Code");
    expect(claude.textContent).toContain(mocks.projectGatewayURL);
    expect(mocks.runtimeGateway).toHaveBeenCalledWith(
      { agentId: "agent_new" },
      undefined,
      expect.objectContaining({ enabled: true }),
    );
    expect(mocks.fetch).not.toHaveBeenCalled();
  });

  it("uses the custom-domain project gateway URL unchanged", async () => {
    mocks.projectGatewayURL =
      "https://mcp.example.com/mcp/gateway/example/projects/main";
    fireEvent.click(await reachCredentialStep());

    expect((await screen.findByLabelText("Claude Code")).textContent).toContain(
      mocks.projectGatewayURL,
    );
    expect(mocks.fetch).not.toHaveBeenCalled();
  });

  it("does not ask about the sign-in grant before a server is chosen", async () => {
    mocks.checkAuthGrant.mockResolvedValue({
      results: [{ allowed: false, limitedBy: "caller" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    expect(mocks.checkAuthGrant).not.toHaveBeenCalled();
  });

  it("stops on the server step when a proxied server needs a sign-in grant its creator cannot give", async () => {
    useProxiedGitHub();
    mocks.checkAuthGrant.mockResolvedValue({
      results: [{ allowed: false, limitedBy: "caller" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));

    expect(
      await screen.findByText(/You cannot give this agent mcp:auth/),
    ).toBeTruthy();
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("can create a hosted-only agent when the optional sign-in grant is refused", async () => {
    mocks.checkAuthGrant.mockResolvedValue({
      results: [{ allowed: false, limitedBy: "caller" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    await waitFor(() => expect(mocks.checkAuthGrant).toHaveBeenCalled());
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    const { policyGrants } =
      mocks.createAgent.mock.calls[0]![0].createAgentForm;
    expect(policyGrants).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ scope: "mcp:auth" })]),
    );
  });

  it("gives a new agent hook ingestion in its project, and asks its first key for it", async () => {
    mocks.canIngestHooks = true;
    const hooksGrant = {
      effect: "allow",
      scope: "org:hooks_ingest",
      selector: { resourceKind: "org", resourceId: "org_example" },
    };
    // Discovery that names servers answers with the server grant; discovery
    // that names none answers with the organization grants.
    mocks.listDelegableGrants.mockImplementation(
      async (request: { toolsetIds?: string[] }) =>
        request.toolsetIds ? [grant] : [hooksGrant],
    );
    fireEvent.click(await reachCredentialStep());

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants,
    ).toContainEqual({
      effect: "allow",
      scope: "org:hooks_ingest",
      selector: {
        resourceKind: "org",
        resourceId: "org_example",
        projectId: "project_one",
      },
    });
    // The key narrows the hooks grant to the agent's project.
    expect(
      mocks.createKey.mock.calls[0]?.[0]?.createKeyForm?.requestedGrants,
    ).toContainEqual({
      ...hooksGrant,
      selector: { ...hooksGrant.selector, projectId: "project_one" },
    });
  });

  it("does not give hook ingestion when its creator cannot grant it", async () => {
    fireEvent.click(await reachCredentialStep());

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    const scopes = (
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants ?? []
    ).map((policy: { scope: string }) => policy.scope);
    expect(scopes).not.toContain("org:hooks_ingest");
  });

  it("keeps the agent when the key fails, and says which part did not happen", async () => {
    mocks.createKey.mockRejectedValue(new Error("key refused"));
    fireEvent.click(await reachCredentialStep());

    expect((await screen.findByRole("alert")).textContent).toContain(
      "key refused",
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
  });

  it("does not count the dashboard's own use of the key as the first call", async () => {
    // Minting the setup command authenticates with the key, so the key's
    // access time moves before any runtime has called.
    mocks.listKeys.mockResolvedValue({
      keys: [{ id: "key_new", lastAccessedAt: new Date(Date.now() - 60_000) }],
    });
    fireEvent.click(await reachCredentialStep());
    fireEvent.click(
      await screen.findByRole("button", { name: "Continue to verification" }),
    );

    expect(await screen.findByText("Waiting for the first call")).toBeTruthy();

    mocks.listKeys.mockResolvedValue({
      keys: [{ id: "key_new", lastAccessedAt: new Date(Date.now() + 60_000) }],
    });
    expect(await screen.findByText("Connected")).toBeTruthy();
  });
});

const platform = {
  key: "claude-tag",
  displayName: "Claude Tag",
  description: "Tokens issued by the platform itself.",
  icon: "",
  enabled: true,
  issuer: { value: "https://issuer.example", visibility: "hidden" },
  jwksUri: { value: "https://issuer.example/jwks", visibility: "hidden" },
  variables: [
    {
      key: "org_id",
      tier: "rule",
      label: "Anthropic organization ID",
      help: "",
      placeholder: "",
      pattern: "[A-Za-z0-9-]+",
      patternMessage: "",
    },
  ],
  // No label or alternatives, as a server that predates them sends.
  subject: {
    template: "spiffe://example/org/{org_id}/agent/",
    wildcard: true,
  },
};

async function reachPlatformSetup(entry: typeof platform = platform) {
  mocks.platforms.mockReturnValue([entry]);
  setup();
  fireEvent.change(screen.getByLabelText("Name"), {
    target: { value: "Release Bot" },
  });
  await nameChecked();
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  await continueFromAuthentication();
  // A preset sits beside the API key, so it is one choice, not two.
  fireEvent.click(await screen.findByRole("radio", { name: /Claude Tag/ }));
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  // The platform's own steps are steps of this wizard, so its first one is
  // simply the next screen.
  return screen.findByRole("heading", {
    name: "Anthropic organization",
  });
}

/** Opens the wizard on a preselected catalog entry's credential step. */
async function reachPreselectedCredentialStep(entry: typeof platform) {
  mocks.platforms.mockReturnValue([entry]);
  setup(entry.key);
  fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  await continueFromAuthentication();
}

/** The preset offers no radio, Continue goes nowhere, and nothing is written. */
function expectNoPresetSetup() {
  expect(screen.queryByRole("radio", { name: /Claude Tag/ })).toBeNull();
  const next = screen.getByRole("button", { name: "Continue" });
  expect(next.hasAttribute("disabled")).toBe(true);
  fireEvent.click(next);
  expect(screen.queryByLabelText("Anthropic organization ID")).toBeNull();
  expect(mocks.createAgent).not.toHaveBeenCalled();
  expect(mocks.registerIssuer).not.toHaveBeenCalled();
  expect(mocks.admitSubject).not.toHaveBeenCalled();
}

describe("Federating a platform's own tokens", () => {
  it.each([
    [
      "unknown issuer visibility",
      { ...platform, issuer: { ...platform.issuer, visibility: "future" } },
    ],
    [
      "prototype issuer visibility",
      {
        ...platform,
        issuer: { ...platform.issuer, visibility: "constructor" },
      },
    ],
    [
      "unknown key visibility",
      { ...platform, jwksUri: { ...platform.jwksUri, visibility: "future" } },
    ],
    [
      "unknown variable tier",
      {
        ...platform,
        variables: platform.variables.map((variable) => ({
          ...variable,
          tier: "future",
        })),
      },
    ],
    [
      "prototype variable tier",
      {
        ...platform,
        variables: platform.variables.map((variable) => ({
          ...variable,
          tier: "toString",
        })),
      },
    ],
    ["unknown platform", { ...platform, key: "constructor" }],
  ])(
    "keeps %s visible without allowing preselected setup",
    async (_case, unavailable) => {
      await reachPreselectedCredentialStep(unavailable);
      expect(await screen.findByText("Unavailable")).toBeTruthy();
      expect(screen.getByText(platform.description)).toBeTruthy();
      expectNoPresetSetup();

      // The independent custom flow remains an available recovery path,
      // under the advanced options.
      fireEvent.click(screen.getByRole("button", { name: /^Advanced:/ }));
      fireEvent.click(
        screen.getByRole("radio", { name: /Custom OIDC issuer/ }),
      );
      expect(
        screen
          .getByRole("button", { name: "Continue" })
          .hasAttribute("disabled"),
      ).toBe(false);
    },
  );

  // A platform listed but not offered yet, such as one waiting on a release,
  // is named among the platforms coming soon rather than shown as a setup
  // that cannot be finished.
  it("names a disabled platform as coming soon without allowing preselected setup", async () => {
    await reachPreselectedCredentialStep({ ...platform, enabled: false });
    expect(await screen.findByText(/Coming soon: .*Claude Tag\./)).toBeTruthy();
    expect(screen.queryByText("Unavailable")).toBeNull();
    expect(screen.queryByText(platform.description)).toBeNull();
    expectNoPresetSetup();
  });

  it("keeps the credential to API keys without permission to trust a platform", async () => {
    mocks.canFederate = false;
    mocks.platforms.mockReturnValue([platform]);
    await reachCredentialStep();

    // The presets and the custom issuer stay on screen, so the reader learns
    // they exist, but none of them can be taken.
    const preset = await screen.findByRole("radio", { name: /Claude Tag/ });
    expect(preset.getAttribute("data-disabled")).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Advanced:/ }));
    const custom = screen.getByRole("radio", { name: /Custom OIDC issuer/ });
    expect(custom.getAttribute("data-disabled")).not.toBeNull();
    const apiKey = screen.getByRole("radio", { name: /API key/ });
    expect(apiKey.getAttribute("data-disabled")).toBeNull();
    expect(
      screen.getByText(/need permission to manage workload identities/),
    ).toBeTruthy();
  });

  it("says up front that a platform's link needs permission to trust it", () => {
    // The Claude Tag button and shared links name the platform. Without
    // workload:write the Agent sign-in step refuses the setup, so the reader
    // learns it before choosing servers and signing in to them.
    mocks.canFederate = false;
    mocks.canReadWorkloads = false;
    setup("claude-tag");
    expect(
      screen.getByText(/Setting up Claude Tag needs permission/),
    ).toBeTruthy();
  });

  it("adds no permission notice for someone who can trust a platform", () => {
    mocks.platforms.mockReturnValue([platform]);
    setup("claude-tag");
    expect(
      screen.queryByText(
        /needs permission to manage workload identities, and your role/,
      ),
    ).toBeNull();
  });

  it("offers the API key alone, with no error, to someone who cannot read the catalog", async () => {
    // Reading the catalog is refused without workload access, so the request
    // is never made. Before the presets moved up front this went unnoticed;
    // shown as a load failure, it read as a broken page.
    mocks.canFederate = false;
    mocks.canReadWorkloads = false;
    mocks.platforms.mockReturnValue([platform]);
    await reachCredentialStep();

    expect(screen.queryByRole("radio", { name: /Claude Tag/ })).toBeNull();
    expect(screen.queryByText(/could not be loaded/)).toBeNull();
    expect(
      screen.queryByRole("status", { name: "Loading platforms" }),
    ).toBeNull();
    const apiKey = screen.getByRole("radio", { name: /API key/ });
    expect(apiKey.getAttribute("data-disabled")).toBeNull();
    expect(
      screen.getByText(/need permission to manage workload identities/),
    ).toBeTruthy();
  });

  it("names the platforms still to come once the catalog has answered", async () => {
    // GitHub Actions is in the catalog but not offered yet.
    mocks.platforms.mockReturnValue([
      platform,
      {
        ...platform,
        key: "github-actions",
        displayName: "GitHub Actions",
        enabled: false,
      },
    ]);
    await reachCredentialStep();

    expect(
      screen.getByText(
        /Coming soon: Kubernetes, SPIFFE, Google Cloud, GitHub Actions\./,
      ),
    ).toBeTruthy();
  });

  it("names no platform as coming soon while the catalog loads", async () => {
    mocks.platformsStatus = "pending";
    await reachCredentialStep();

    expect(
      screen.getByRole("status", { name: "Loading platforms" }),
    ).toBeTruthy();
    expect(screen.queryByText(/Coming soon/)).toBeNull();
  });

  it("still offers the custom issuer when the presets fail to load", async () => {
    mocks.platformsStatus = "error";
    await reachCredentialStep();

    expect(screen.getByRole("alert").textContent).toContain(
      "A custom OIDC issuer, under Advanced, still works.",
    );
    expect(screen.queryByText(/Coming soon/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Advanced:/ }));
    fireEvent.click(screen.getByRole("radio", { name: /Custom OIDC issuer/ }));
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(false);
  });

  it("keeps the advanced options open while the custom issuer is chosen", async () => {
    await reachCredentialStep();
    const advanced = screen.getByRole("button", { name: /^Advanced:/ });
    expect(advanced.getAttribute("aria-expanded")).toBe("false");

    fireEvent.click(advanced);
    fireEvent.click(screen.getByRole("radio", { name: /Custom OIDC issuer/ }));
    // Collapsing now would hide the option that is chosen.
    expect(advanced.hasAttribute("disabled")).toBe(true);
    expect(advanced.getAttribute("aria-expanded")).toBe("true");

    // Choosing another option leaves the section as it was, and free to
    // fold away again.
    fireEvent.click(screen.getByRole("radio", { name: /API key/ }));
    expect(advanced.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(advanced);
    expect(advanced.getAttribute("aria-expanded")).toBe("false");
  });

  it("will not set up a linked preset without permission to trust a platform", async () => {
    mocks.canFederate = false;
    mocks.platforms.mockReturnValue([platform]);
    setup(platform.key);
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    await continueFromAuthentication();
    await screen.findByRole("radio", { name: /Claude Tag/ });
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
    expect(screen.getByText(/Choose an API key instead/)).toBeTruthy();
  });

  it("explains that Claude Tag needs an issuer that accepts wildcard rules", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_tag",
        organizationId: "org_example",
        projectId: "",
        name: "Tag issuer",
        issuer: "https://issuer.example",
        jwksUri: "https://issuer.example/jwks",
        allowWildcardAdmission: false,
      },
    ]);
    await reachPlatformSetup();
    fireEvent.change(screen.getByLabelText("Anthropic organization ID"), {
      target: { value: "org-123" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Connect Claude Tag" }));
    expect(
      (
        await screen.findAllByText(
          "Claude Tag needs an issuer that accepts wildcard rules, and Tag issuer only accepts exact rules. Ask an organization admin to allow wildcard rules on it.",
        )
      ).length,
    ).toBeGreaterThan(0);
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("confirms a Claude Tag sign-in under the rule this wizard saved", async () => {
    const savedRule = {
      id: "admission_new",
      agentName: "Release Bot",
      name: "",
      organizationId: "org_example",
      projectId: "",
      tags: [],
      wildcardActive: true,
      createdAt: new Date(),
      updatedAt: new Date(),
      agentId: "agent_new",
      issuer: "https://issuer.example",
      issuerName: "Claude Tag",
      matchKind: "wildcard",
      subject: "spiffe://example/org/org-123/agent/*",
      workloadIssuerId: "issuer_new",
    };
    mocks.admitSubject.mockImplementation(async () => {
      mocks.workloadAdmissions.mockReturnValue([savedRule]);
      return {
        admissionId: savedRule.id,
        workloadIssuerId: savedRule.workloadIssuerId,
        admissions: [savedRule],
      };
    });
    mocks.listSessions.mockResolvedValue({
      result: {
        items: [
          {
            id: "session_new",
            subjectKind: "workload",
            workloadSubject: "spiffe://example/org/org-123/agent/channel",
            createdAt: new Date(Date.now() + 60_000),
          },
        ],
      },
    });
    await reachPlatformSetup();
    fireEvent.change(screen.getByLabelText("Anthropic organization ID"), {
      target: { value: "org-123" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Connect Claude Tag" }));
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledOnce());
    // On through the steps that finish the setup in Claude.
    await screen.findByRole("heading", { name: "Connect in Claude Tag" });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Where Claude can use it" });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Check it worked" });
    expect(
      await screen.findByRole("status", {
        name: "New Claude Tag sign-in: Confirmed",
      }),
    ).toBeTruthy();
    expect(
      screen.getByText(/A Claude Tag sign-in matched this agent's rule/),
    ).toBeTruthy();
  });

  it.each([false])(
    "creates the agent with issuer assertion reuse %s",
    async (allowAssertionReuse) => {
      await reachPlatformSetup();

      fireEvent.change(screen.getByLabelText("Anthropic organization ID"), {
        target: { value: "org-123" },
      });
      // Saving asked only for the agent, which this wizard answers, so it is
      // not a step of its own: it joined the step that collects.
      expect(
        screen.queryByRole("heading", { name: "Save the access rule" }),
      ).toBeNull();
      expect(screen.queryByLabelText("Agent")).toBeNull();
      // Claude Tag never sends a token twice, so it offers no reuse setting.
      expect(screen.queryByRole("button", { name: "Advanced" })).toBeNull();
      expect(
        screen.queryByRole("checkbox", {
          name: "Let a sign-in token be reused until it expires",
        }),
      ).toBeNull();
      fireEvent.click(
        screen.getByRole("button", { name: "Connect Claude Tag" }),
      );

      await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
      // Nothing is created until the setup's own create step runs, and then the
      // agent comes first: the access rule names it.
      expect(mocks.createAgent).toHaveBeenCalledTimes(1);
      expect(mocks.createKey).not.toHaveBeenCalled();
      expect(
        mocks.admitSubject.mock.calls[0]?.[0]?.request
          ?.admitWorkloadSubjectForm,
      ).toEqual({
        issuer: "https://issuer.example",
        issuerId: "issuer_new",
        subject: "spiffe://example/org/org-123/agent/*",
        matchKind: "wildcard",
        agentId: "agent_new",
        tags: [],
      });
      expect(
        mocks.registerIssuer.mock.calls[0]?.[0]?.request
          ?.registerWorkloadIssuerForm?.issuer,
      ).toBe("https://issuer.example");
      expect(
        mocks.registerIssuer.mock.calls[0]?.[0]?.request
          ?.registerWorkloadIssuerForm?.allowAssertionReuse,
      ).toBe(allowAssertionReuse);
    },
  );
});

const gkeCluster =
  "https://container.googleapis.com/v1/projects/{project}/locations/{location}/clusters/{cluster}";

const gke = {
  key: "gke",
  displayName: "GKE",
  description: "Workloads on one cluster.",
  icon: "",
  enabled: true,
  issuer: { value: gkeCluster, visibility: "read-only" },
  jwksUri: { value: `${gkeCluster}/jwks`, visibility: "hidden" },
  variables: [
    ["project", "platform", "Project ID", "[a-z][a-z0-9-]{4,28}[a-z0-9]"],
    ["location", "platform", "Location", "[a-z0-9-]+"],
    ["cluster", "platform", "Cluster name", "[a-z0-9-]+"],
    ["namespace", "rule", "Namespace", "[a-z0-9-]+"],
    ["service_account", "rule", "Service account", "[a-z0-9.-]+"],
  ].map(([key, tier, label, pattern]) => ({
    key,
    tier,
    label,
    help: "",
    placeholder: "",
    pattern,
    patternMessage: "",
  })),
  subject: {
    template: "system:serviceaccount:{namespace}:{service_account}",
    wildcard: false,
    label: "",
    alternatives: [],
  },
};

describe("Connecting a GKE cluster", () => {
  it("trusts the cluster on its own and admits one service account", async () => {
    mocks.platforms.mockReturnValue([gke]);
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Billing Worker" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your cluster" });

    for (const [label, value] of [
      ["Project ID", "acme-prod"],
      ["Location", "us-central1"],
      ["Cluster name", "payments"],
    ] as const) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your workload" });
    for (const [label, value] of [
      ["Namespace", "billing"],
      ["Service account", "invoice-worker"],
    ] as const) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Connect GKE" }));

    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    const issuer =
      "https://container.googleapis.com/v1/projects/acme-prod/locations/us-central1/clusters/payments";
    // Each cluster signs its own tokens, so it is its own trusted platform,
    // named so a second cluster does not collide with it.
    expect(
      mocks.registerIssuer.mock.calls[0]?.[0]?.request
        ?.registerWorkloadIssuerForm,
    ).toMatchObject({
      name: "GKE payments (acme-prod, us-central1)",
      issuer,
      jwksUri: `${issuer}/jwks`,
    });
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toEqual({
      issuer,
      issuerId: "issuer_new",
      subject: "system:serviceaccount:billing:invoice-worker",
      matchKind: "exact",
      agentId: "agent_new",
      tags: [],
    });
  });

  const sharedServer = {
    userSessionIssuerId: "usi_shared",
    userSessionIssuerSlug: "shared",
    projectId: "",
    projectName: "",
    issuer: "https://app.example.test/oauth/usi/usi_shared",
    tokenEndpoint: "https://app.example.test/oauth/usi/usi_shared/token",
    mcpHost: "app.example.test",
  };

  const githubServer = {
    id: "server_one",
    name: "GitHub",
    slug: "github",
    platformEndpointSlug: "github-mcp",
    projectId: "project_one",
    toolsetId: "toolset_one",
    visibility: "private",
    networkAccessMode: "dual",
    createdAt: new Date(),
    updatedAt: new Date(),
  };

  /** Connects a cluster for an agent that reaches these servers, then shows the pod step. */
  async function reachPodStep(
    servers: (typeof githubServer)[] = [githubServer],
    beforeConnect?: () => void,
  ) {
    mocks.platforms.mockReturnValue([gke]);
    mocks.mcpServers.mockResolvedValue({ mcpServers: servers });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    for (const server of servers) {
      fireEvent.click(
        await screen.findByRole("checkbox", { name: server.name }),
      );
    }
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your cluster" });
    for (const [label, value] of [
      ["Project ID", "example-project"],
      ["Location", "us-west1"],
      ["Cluster name", "example-cluster"],
    ] as const) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your workload" });
    fireEvent.change(screen.getByLabelText("Namespace"), {
      target: { value: "pr-review" },
    });
    fireEvent.change(screen.getByLabelText("Service account"), {
      target: { value: "review-agent" },
    });
    beforeConnect?.();
    fireEvent.click(screen.getByRole("button", { name: "Connect GKE" }));
    await screen.findByRole("heading", {
      name: "Give the pod a Speakeasy token",
    });
  }

  it("will not set up an agent whose server uses its own provider", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [{ ...githubServer, userSessionIssuerId: "usi_private" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

    // Says plainly that the agent signs in through one shared server.
    expect(
      await screen.findByText(
        /signs in through a\s+shared authorization server/,
      ),
    ).toBeTruthy();
    expect(screen.getByText(/This is the only one available\./)).toBeTruthy();
    expect(screen.getByText("These servers aren't on shared")).toBeTruthy();
    expect(
      screen.getByText(
        "Uses its own sign-in, not a shared authorization server.",
      ),
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it("says where the chosen shared authorization server is managed", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([
      {
        ...sharedServer,
        userSessionIssuerId: "usi_project",
        userSessionIssuerSlug: "assistant-shared",
        projectId: "project_two",
        projectName: "Project two",
      },
      {
        ...sharedServer,
        userSessionIssuerId: "usi_inference",
        userSessionIssuerSlug: "inference",
        projectId: "project_two",
        projectName: "Project two",
      },
    ]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [{ ...githubServer, userSessionIssuerId: "usi_private" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

    // No server uses either one, so the step does not claim they do.
    expect(
      await screen.findByText(/None of this agent's servers use one yet/),
    ).toBeTruthy();
    expect(screen.queryByText(/most of this agent's servers/)).toBeNull();
    // It is not on the Authorization Servers page, so the step points at the
    // page that lists it, in the project that owns it.
    expect(
      screen.getByText(
        /listed on the MCP Sign-in page, not on the Authorization/,
      ),
    ).toBeTruthy();
    const link = screen.getByRole("link", {
      name: "Open assistant-shared in MCP Sign-in",
    });
    expect(link.getAttribute("href")).toBe(
      "/acme/projects/project-two/mcp-sessions/usi_project/mcp-servers",
    );
  });

  it("asks for a shared authorization server when there is none", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [{ ...githubServer, userSessionIssuerId: "usi_private" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

    expect(
      await screen.findByText(
        "Set up a shared authorization server for this agent's servers, or remove the ones that sign people in, to continue.",
      ),
    ).toBeTruthy();
    // With none to choose, the step gives no reason to pick one.
    expect(
      screen.queryByText(/None of this agent's servers use one/),
    ).toBeNull();
    expect(screen.queryByText(/The recommended one is/)).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it("waits for the providers to load before letting a new agent continue", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [{ ...githubServer, userSessionIssuerId: "usi_private" }],
    });
    mocks.tokenEndpointsPending = true;
    try {
      setup();
      fireEvent.change(screen.getByLabelText("Name"), {
        target: { value: "Review Agent" },
      });
      await nameChecked();
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await continueFromAuthentication();
      fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

      expect(
        await screen.findByText(
          "Checking which shared authorization server the servers use…",
        ),
      ).toBeTruthy();
      expect(
        screen
          .getByRole("button", { name: "Continue" })
          .hasAttribute("disabled"),
      ).toBe(true);
    } finally {
      mocks.tokenEndpointsPending = false;
    }
  });

  it("moves a server onto the agent's provider without leaving the wizard", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    const onOwnProvider = {
      ...githubServer,
      userSessionIssuerId: "usi_private",
    };
    mocks.mcpServers.mockResolvedValue({ mcpServers: [onOwnProvider] });
    mocks.getMcpServer.mockResolvedValue(onOwnProvider);
    mocks.updateMcpServer.mockImplementation(async () => {
      const moved = { ...onOwnProvider, userSessionIssuerId: "usi_shared" };
      mocks.mcpServers.mockResolvedValue({ mcpServers: [moved] });
      return moved;
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

    fireEvent.click(
      await screen.findByRole("button", { name: "Move to shared" }),
    );
    // The same confirmation as the server's settings: its clients sign in
    // again, and the server's name is typed to confirm.
    fireEvent.change(
      await screen.findByLabelText("Type the server name to confirm"),
      { target: { value: "GitHub" } },
    );
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Change MCP sign-in",
      }),
    );

    await waitFor(() =>
      expect(
        mocks.updateMcpServer.mock.calls.at(-1)?.[0]?.updateMcpServerForm
          ?.userSessionIssuerId,
      ).toBe("usi_shared"),
    );
    await waitFor(() =>
      expect(screen.queryByText("These servers aren't on shared")).toBeNull(),
    );
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(false);
  });

  // GitHub Actions jobs get their tokens through the device agent at each
  // server, so their servers needn't share a provider.
  it("sets up GitHub Actions for an agent whose server uses its own provider", async () => {
    mocks.platforms.mockReturnValue([gke, githubActions]);
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [{ ...githubServer, userSessionIssuerId: "usi_private" }],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("radio", { name: /GitHub Actions/ }),
    );

    await screen.findByRole("radio", { name: /GitHub Actions/, checked: true });
    expect(screen.queryByText(/These servers aren't on/)).toBeNull();
    // The device agent gets its own tokens, so no shared server is chosen.
    expect(screen.queryByLabelText("Shared authorization server")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(false);
  });

  it("offers to move servers on another shared server to the recommended one", async () => {
    mocks.platforms.mockReturnValue([gke]);
    mocks.tokenEndpoints.mockReturnValue([
      sharedServer,
      {
        ...sharedServer,
        userSessionIssuerId: "usi_other",
        userSessionIssuerSlug: "other",
      },
    ]);
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        { ...githubServer, userSessionIssuerId: "usi_shared" },
        {
          ...githubServer,
          id: "server_two",
          name: "Linear",
          slug: "linear",
          toolsetId: "toolset_two",
          userSessionIssuerId: "usi_other",
        },
      ],
    });
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Review Agent" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));

    // One server each, so the organization's first is recommended, and the
    // server on the other one can move there.
    expect(await screen.findByText("Uses other.")).toBeTruthy();
    expect(screen.queryByText("Uses shared.")).toBeNull();
    expect(screen.getByRole("button", { name: "Move to shared" })).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it("offers only the provider the agent's servers use, not the organization's first", async () => {
    mocks.tokenEndpoints.mockReturnValue([
      {
        ...sharedServer,
        userSessionIssuerId: "usi_first",
        userSessionIssuerSlug: "first",
        issuer: "https://app.example.test/oauth/usi/usi_first",
        tokenEndpoint: "https://app.example.test/oauth/usi/usi_first/token",
      },
      sharedServer,
    ]);
    await reachPodStep([
      {
        ...githubServer,
        userSessionIssuerId: "usi_shared",
      } as typeof githubServer,
    ]);

    // The organization's first provider has its own issuer, so offering it
    // would put that issuer on the page instead.
    expect(screen.getAllByText(sharedServer.issuer).length).toBeGreaterThan(0);
    expect(
      screen.queryAllByText("https://app.example.test/oauth/usi/usi_first"),
    ).toHaveLength(0);
  });

  it("names the audience, token endpoint and server URL the pod needs", async () => {
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    await reachPodStep();

    expect(screen.getByText("Audience")).toBeTruthy();
    expect(screen.getAllByText(sharedServer.issuer).length).toBeGreaterThan(0);
    expect(document.body.textContent).toContain(
      `audience: ${sharedServer.issuer}`,
    );
    expect(document.body.textContent).not.toContain("SPEAKEASY_AUDIENCE");

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", {
      name: "Exchange the token and call the server",
    });
    const serverUrl = new URL("/mcp/github-mcp", window.location.origin).href;
    expect(screen.getByText("Call GitHub with the access token")).toBeTruthy();
    expect(
      screen.getAllByText(sharedServer.tokenEndpoint).length,
    ).toBeGreaterThan(0);
    expect(screen.getAllByText(serverUrl).length).toBeGreaterThan(0);
    const text = document.body.textContent ?? "";
    // Quoted, so nothing in a value is read as shell syntax.
    expect(text).toContain(`TOKEN_ENDPOINT='${sharedServer.tokenEndpoint}'`);
    expect(text).toContain(`MCP_URL='${serverUrl}'`);
    // No resource: the shared authorization server then issues one token for
    // all of the agent's servers. Naming one would bind the token to it, and
    // the pod's identity token is accepted only once.
    expect(text).not.toContain("resource=");
    expect(text).not.toContain("SPEAKEASY_TOKEN_ENDPOINT");
  });

  it.each([false, true])(
    "registers the cluster with token reuse %s, set behind Advanced",
    async (allowAssertionReuse) => {
      const reuseName = "Let a sign-in token be reused until it expires";
      await reachPodStep([githubServer], () => {
        // The setting is rare, so it waits behind Advanced, off by default.
        expect(screen.queryByRole("checkbox", { name: reuseName })).toBeNull();
        fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
        const checkbox = screen.getByRole("checkbox", {
          name: reuseName,
        }) as HTMLInputElement;
        expect(checkbox.checked).toBe(false);
        if (allowAssertionReuse) fireEvent.click(checkbox);
      });
      await waitFor(() => expect(mocks.registerIssuer).toHaveBeenCalled());
      expect(
        mocks.registerIssuer.mock.calls[0]?.[0]?.request
          ?.registerWorkloadIssuerForm?.allowAssertionReuse,
      ).toBe(allowAssertionReuse);
    },
  );

  it("says why the values are missing and which placeholders stand in", async () => {
    await reachPodStep();

    expect(
      screen.getByText(/usable shared Speakeasy authorization server/),
    ).toBeTruthy();
    expect(document.body.textContent).toContain("audience: SPEAKEASY_AUDIENCE");
    expect(
      screen.getByText(/Until then, the snippet below shows/),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", {
      name: "Exchange the token and call the server",
    });
    expect(
      screen.getByText(/usable shared Speakeasy authorization server/),
    ).toBeTruthy();
    expect(document.body.textContent).toContain(
      "TOKEN_ENDPOINT='SPEAKEASY_TOKEN_ENDPOINT'",
    );
  });

  async function reachExchangeStep(servers: (typeof githubServer)[]) {
    mocks.tokenEndpoints.mockReturnValue([sharedServer]);
    await reachPodStep(servers);
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", {
      name: "Exchange the token and call the server",
    });
  }

  it("targets the server picked from the agent's servers, at its own public URL", async () => {
    // Radix Select reads pointer capture and scrolls options into view, which
    // jsdom does not implement.
    for (const [name, value] of [
      ["hasPointerCapture", () => false],
      ["releasePointerCapture", () => undefined],
      ["scrollIntoView", () => undefined],
    ] as const) {
      if (!(name in Element.prototype)) {
        Object.defineProperty(Element.prototype, name, {
          value,
          configurable: true,
        });
      }
    }
    const linearUrl = "https://mcp.example.test/mcp/linear";
    await reachExchangeStep([
      githubServer,
      {
        ...githubServer,
        id: "server_two",
        name: "Linear",
        slug: "linear",
        toolsetId: "toolset_two",
        platformEndpointSlug: "linear-platform",
        primaryEndpointUrl: linearUrl,
      } as typeof githubServer,
    ]);

    const githubUrl = new URL("/mcp/github-mcp", window.location.origin).href;
    expect(document.body.textContent).toContain(`MCP_URL='${githubUrl}'`);

    const picker = screen.getByRole("combobox", { name: "MCP server" });
    fireEvent.keyDown(picker, { key: "Enter" });
    fireEvent.click(await screen.findByRole("option", { name: "Linear" }));

    await screen.findByText("Call Linear with the access token");
    expect(screen.getAllByText(linearUrl).length).toBeGreaterThan(0);
    // Its own public URL wins over its platform route.
    expect(document.body.textContent).toContain(`MCP_URL='${linearUrl}'`);
    expect(document.body.textContent).not.toContain("linear-platform");
  });

  it("withholds a server URL that would carry the access token over plaintext", async () => {
    await reachExchangeStep([
      {
        ...githubServer,
        primaryEndpointUrl: "http://mcp.example.test/mcp/github",
      } as typeof githubServer,
    ]);

    expect(screen.getByText(/only served over plaintext HTTP/)).toBeTruthy();
    expect(document.body.textContent).not.toContain("http://mcp.example.test");
    expect(document.body.textContent).toContain("MCP_URL='MCP_SERVER_URL'");
  });

  it("calls a server served at the root of its domain, without naming it as a resource", async () => {
    const domainRoot = "https://mcp.example.test";
    await reachExchangeStep([
      {
        ...githubServer,
        primaryEndpointUrl: domainRoot,
      } as typeof githubServer,
    ]);

    expect(screen.getAllByText(domainRoot).length).toBeGreaterThan(0);
    const text = document.body.textContent ?? "";
    expect(text).toContain(`MCP_URL='${domainRoot}'`);
    expect(text).not.toContain("resource=");
  });
});

describe("Agent project", () => {
  it("binds a new agent to the project it is created in", async () => {
    // Not a choice any more: an agent belongs where it is made. It was once
    // a radio on this step, which asked the same question the server list
    // answers and gave the two somewhere to disagree.
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Project bound" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    const form = mocks.createAgent.mock.calls[0]![0].createAgentForm;
    expect(form.projectId).toBe("project_one");
  });

  it("creates nothing until a project resolves", async () => {
    // useProject yields an empty id first. Creating on it would bind the
    // agent to no project — and under All servers write a wildcard with no
    // project on it, which reaches the whole organization.
    mocks.projectId = "";
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "No project yet" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    const create = (await screen.findByRole("button", {
      name: "Create agent",
    })) as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    fireEvent.click(create);

    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("reports All servers rather than a count of the rows", async () => {
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Everything here" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());

    // The individual rows are not the choice, so counting them would read as
    // "0 of 1 servers selected" beside a toggle that reaches every one.
    expect(screen.getByText("All servers selected.")).toBeTruthy();
  });

  it("does not offer All servers to someone who cannot reach every server", async () => {
    // A wildcard is refused when its creator is kept off any server it covers,
    // including one they never see in this list. Offering it anyway ended in
    // "requested agent access exceeds your permissions" on Create agent.
    mocks.checkPolicyGrants.mockImplementation(answerChecks({ "*": "caller" }));
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Everything here" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    const all = await screen.findByRole("checkbox", { name: "All servers" });
    expect(
      await screen.findByText(
        /You cannot reach every server in Project one, so this agent cannot either/,
      ),
    ).toBeTruthy();
    expect(all.hasAttribute("disabled")).toBe(true);
    fireEvent.click(all);
    expect(all.getAttribute("data-state")).toBe("unchecked");
    expect(screen.getByText("Select at least one MCP server.")).toBeTruthy();
    // Asked about the grants Create agent could write, for an agent that does
    // not exist yet: every server in its project, and each server on its own.
    expect(mocks.checkPolicyGrants.mock.calls[0]?.[0]).toEqual({
      checkAgentPolicyGrantsForm: {
        policyGrants: [
          {
            effect: "allow",
            scope: "mcp:connect",
            selector: {
              resourceKind: "mcp",
              resourceId: "*",
              projectId: "project_one",
            },
          },
          {
            effect: "allow",
            scope: "mcp:connect",
            selector: {
              resourceKind: "mcp",
              resourceId: "toolset_one",
              projectId: "project_one",
            },
          },
        ],
      },
    });

    // The servers it can reach are still a choice.
    fireEvent.click(screen.getByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants?.[0]
        ?.selector?.resourceId,
    ).toBe("toolset_one");
  });

  it("does not offer a server its creator cannot reach", async () => {
    // The same refusal, one server at a time: a server the creator can see
    // but not connect to is listed, and a grant on it is refused just the
    // same. "Select shown" must not walk into it either.
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_one",
          name: "GitHub",
          slug: "github",
          projectId: "project_one",
          toolsetId: "toolset_one",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
        {
          id: "server_two",
          name: "Linear",
          slug: "linear",
          projectId: "project_one",
          toolsetId: "toolset_two",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    mocks.checkPolicyGrants.mockImplementation(
      answerChecks({ "*": "caller", toolset_two: "caller" }),
    );
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Some servers" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    expect(
      await screen.findByText(
        "You cannot reach this server, so this agent cannot either.",
      ),
    ).toBeTruthy();
    expect(
      screen.getByRole("checkbox", { name: "Linear" }).hasAttribute("disabled"),
    ).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Select shown" }));
    expect(screen.getByText("1 of 2 servers selected.")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants?.map(
        (form: { selector: { resourceId: string } }) =>
          form.selector.resourceId,
      ),
    ).toEqual(["toolset_one", "*"]);
  });

  it("saves no server the check has not answered for", async () => {
    // Ticked before the answer arrived, or after the check failed: either way
    // the server has not said the grant fits, so nothing is written yet.
    mocks.checkPolicyGrants.mockRejectedValueOnce(new Error("network down"));
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Unchecked" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      await screen.findByText("Could not check which servers you can reach."),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("checkbox", { name: "GitHub" }));
    const next = screen.getByRole("button", {
      name: "Continue",
    }) as HTMLButtonElement;
    expect(next.disabled).toBe(true);
    expect(
      screen.getByText(
        "Could not check that you can reach the servers you chose. Check again above the list.",
      ),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(next.disabled).toBe(false));
  });

  it.each(["All servers", "GitHub"])(
    "blocks %s after a failed recheck until a retry succeeds",
    async (selection) => {
      setup();
      fireEvent.change(screen.getByLabelText("Name"), {
        target: { value: "Rechecked access" },
      });
      await nameChecked();
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await enabledAllServers();
      fireEvent.click(screen.getByRole("checkbox", { name: selection }));
      const next = screen.getByRole("button", {
        name: "Continue",
      }) as HTMLButtonElement;
      expect(next.disabled).toBe(false);

      mocks.checkPolicyGrants.mockRejectedValueOnce(new Error("network down"));
      fireEvent(document, new Event("visibilitychange"));
      await screen.findByText("Could not check which servers you can reach.");
      expect(next.disabled).toBe(true);
      fireEvent.click(next);
      expect(mocks.createAgent).not.toHaveBeenCalled();

      let resolveRetry!: (answer: { results: { allowed: boolean }[] }) => void;
      mocks.checkPolicyGrants.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveRetry = resolve;
          }),
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() =>
        expect(mocks.checkPolicyGrants).toHaveBeenCalledTimes(3),
      );
      expect(next.disabled).toBe(true);
      resolveRetry({ results: [{ allowed: true }, { allowed: true }] });
      await waitFor(() => expect(next.disabled).toBe(false));

      fireEvent.click(next);
      await continueFromAuthentication();
      fireEvent.click(
        await screen.findByRole("button", { name: "Create agent" }),
      );
      await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
      expect(
        mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants?.[0]
          ?.selector?.resourceId,
      ).toBe(selection === "All servers" ? "*" : "toolset_one");
    },
  );

  it("waits for pending permission checks before continuing or offering All servers", async () => {
    let resolveCheck!: (answer: { results: { allowed: boolean }[] }) => void;
    mocks.checkPolicyGrants.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveCheck = resolve;
        }),
    );
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Waiting for access" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    const all = await screen.findByRole("checkbox", { name: "All servers" });
    expect(all.hasAttribute("disabled")).toBe(true);
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    const next = screen.getByRole("button", {
      name: "Continue",
    }) as HTMLButtonElement;
    expect(next.disabled).toBe(true);
    fireEvent.click(next);
    expect(mocks.createAgent).not.toHaveBeenCalled();

    await waitFor(() =>
      expect(mocks.checkPolicyGrants).toHaveBeenCalledTimes(1),
    );
    resolveCheck({ results: [{ allowed: true }, { allowed: true }] });
    await waitFor(() => expect(next.disabled).toBe(false));
    expect(all.hasAttribute("disabled")).toBe(false);
    fireEvent.click(next);
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
  });

  it("keeps selections unsavable when a later permission batch fails and maps retried answers correctly", async () => {
    mocks.mcpServers.mockResolvedValue({
      mcpServers: Array.from({ length: 101 }, (_, index) => ({
        id: `server_${index}`,
        name: `Server ${index}`,
        slug: `server-${index}`,
        projectId: "project_one",
        toolsetId: `toolset_${index}`,
        visibility: "private",
        networkAccessMode: "dual",
        createdAt: new Date(),
        updatedAt: new Date(),
      })),
    });
    const answer = answerChecks({ "*": "caller", toolset_100: "caller" });
    mocks.checkPolicyGrants
      .mockImplementation(answer)
      .mockImplementationOnce(answer)
      .mockRejectedValueOnce(new Error("second batch unavailable"));
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Several batches" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("Could not check which servers you can reach.");

    fireEvent.click(screen.getByRole("checkbox", { name: "Server 100" }));
    const next = screen.getByRole("button", {
      name: "Continue",
    }) as HTMLButtonElement;
    expect(next.disabled).toBe(true);
    expect(mocks.createAgent).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await screen.findByText(/Deselect Server 100:/);
    expect(next.disabled).toBe(true);
    expect(
      mocks.checkPolicyGrants.mock.calls.map(
        (call) =>
          (call[0] as CheckRequest).checkAgentPolicyGrantsForm.policyGrants
            .length,
      ),
    ).toEqual([100, 2, 100, 2]);

    fireEvent.click(screen.getByRole("checkbox", { name: "Server 100" }));
    expect(
      screen
        .getByRole("checkbox", { name: "Server 100" })
        .hasAttribute("disabled"),
    ).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: "Server 0" }));
    expect(next.disabled).toBe(false);
    fireEvent.click(next);
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants?.map(
        (form: { selector: { resourceId: string } }) =>
          form.selector.resourceId,
      ),
    ).toEqual(["toolset_0", "*"]);
  });

  it("holds All servers until the check answers, and retries one that failed", async () => {
    mocks.checkPolicyGrants.mockRejectedValueOnce(new Error("network down"));
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Everything here" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    const all = await screen.findByRole("checkbox", { name: "All servers" });
    expect(
      await screen.findByText(
        /Could not check that you can reach every server in Project one/,
      ),
    ).toBeTruthy();
    expect(all.hasAttribute("disabled")).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    fireEvent.click(await enabledAllServers());
    expect(screen.getByText("All servers selected.")).toBeTruthy();
  });

  it("gives All servers the project, so it does not reach past the agent", async () => {
    // A wildcard with no project on it reaches every project. The agent
    // belongs to one, so the grant has to say which.
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Everything here" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    await waitFor(() => expect(mocks.createAgent).toHaveBeenCalledTimes(1));
    const form = mocks.createAgent.mock.calls[0]![0].createAgentForm;
    expect(form.policyGrants).toEqual([
      {
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "*",
          projectId: "project_one",
        },
      },
      {
        effect: "allow",
        scope: "mcp:auth",
        selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
      },
    ]);
  });
});

describe("Editing an agent that already exists", () => {
  const agent = {
    id: "agent_one",
    name: "Release Bot",
    lifecycle: "active",
    // Bound to a project, like every agent made since the binding stopped
    // being optional. The grants written for it have to name it.
    projectId: "project_one",
    permissions: { write: true, authorize: true },
  } as never;

  const grants = [
    {
      id: "grant_one",
      effect: "allow",
      scope: "mcp:connect",
      selector: {
        resourceKind: "mcp",
        resourceId: "toolset_one",
        projectId: "project_one",
      },
      createdAt: new Date(),
      updatedAt: new Date(),
    },
  ] as never;

  // Agents the wizard saved hold mcp:auth beside their server grants.
  const AUTH = {
    id: "grant_auth",
    effect: "allow",
    scope: "mcp:auth",
    selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
    createdAt: new Date(),
    updatedAt: new Date(),
  };

  function editing(
    over: {
      grants?: unknown;
      withoutAuth?: boolean;
      permissions?: { write: boolean; authorize: boolean };
      signInOnly?: boolean;
      step?: number;
      projectId?: string;
    } = {},
  ) {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const onDone = vi.fn();
    const view = render(
      <MemoryRouter
        initialEntries={[over.step === undefined ? "/" : `/?step=${over.step}`]}
      >
        <QueryClientProvider client={client}>
          <CredentialsWizard
            agent={
              {
                ...(agent as object),
                ...(over.permissions ? { permissions: over.permissions } : {}),
                ...(over.projectId ? { projectId: over.projectId } : {}),
              } as never
            }
            editing
            signInOnly={over.signInOnly}
            grants={
              [
                ...((over.grants ?? grants) as never[]),
                ...(over.withoutAuth ? [] : [AUTH]),
              ] as never
            }
            onDone={(id) => {
              onDone(id);
            }}
            verifyPollMs={20}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );
    return { ...view, onDone };
  }

  async function authenticationSave() {
    if (screen.queryByRole("heading", { name: "MCP Selection" })) {
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    }
    return screen.findByRole("button", { name: "Save changes and exit" });
  }

  it("does not ask about the sign-in grant an agent already holds", async () => {
    editing();
    await screen.findByLabelText("Name");
    expect(mocks.checkAuthGrant).not.toHaveBeenCalled();
  });

  it("will not save a proxied agent without the sign-in grant its editor cannot give", async () => {
    useProxiedGitHub();
    mocks.checkAuthGrant.mockResolvedValue({
      results: [{ allowed: false, limitedBy: "owner" }],
    });
    const grant = (grants as unknown as { selector: object }[])[0]!;
    editing({
      withoutAuth: true,
      grants: [
        { ...grant, selector: { ...grant.selector, resourceId: "server_one" } },
      ],
    });

    expect(
      await screen.findByText(/This agent's owner cannot give it mcp:auth/),
    ).toBeTruthy();
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(
      mocks.checkAuthGrant.mock.calls[0]?.[0]?.checkAgentPolicyGrantsForm
        ?.agentId,
    ).toBe("agent_one");
  });

  it("holds an edit's save until the sign-in check answers", async () => {
    let answer: (value: unknown) => void = () => {};
    mocks.checkAuthGrant.mockReturnValue(
      new Promise((resolve) => {
        answer = resolve;
      }),
    );
    editing({ withoutAuth: true });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    const save = await authenticationSave();
    expect(
      await screen.findByText(
        "Checking that you can give this agent mcp:auth…",
      ),
    ).toBeTruthy();
    expect((save as HTMLButtonElement).disabled).toBe(true);

    answer({ results: [{ allowed: true }] });
    await waitFor(() =>
      expect((save as HTMLButtonElement).disabled).toBe(false),
    );
  });

  it("gives no sign-in grant to an edited agent that reaches no server", async () => {
    mocks.checkAuthGrant.mockResolvedValue({
      results: [{ allowed: false, limitedBy: "caller" }],
    });
    const { onDone } = editing({ grants: [], withoutAuth: true });
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Renamed Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    const save = await authenticationSave();
    await waitFor(() =>
      expect((save as HTMLButtonElement).disabled).toBe(false),
    );
    fireEvent.click(save);

    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(mocks.checkAuthGrant).not.toHaveBeenCalled();
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  describe("issuing another key from the Agent sign-in tab", () => {
    it("shows only Agent sign-in, Install and Verify, starting on Agent sign-in", async () => {
      editing({ signInOnly: true });
      expect(
        await screen.findByRole("heading", { name: "Agent sign-in" }),
      ).toBeTruthy();
      // The agent's name and servers belong to the agent, not to one key.
      expect(screen.queryByLabelText("Name")).toBeNull();
      expect(
        screen.queryByRole("button", { name: /MCP Selection/ }),
      ).toBeNull();
      expect(screen.queryByRole("button", { name: /MCP sign-in/ })).toBeNull();
      const current = screen.getByRole("button", { name: /Agent sign-in/ });
      expect(current.getAttribute("aria-current")).toBe("step");
      expect(screen.getByRole("button", { name: /Install/ })).toBeTruthy();
      expect(screen.getByRole("button", { name: /Verify/ })).toBeTruthy();
      // Nothing to go back to: the steps before describe the agent.
      expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
      // The API key is the choice and stays live; only platforms are off.
      const apiKey = screen.getByRole("radio", { name: /API key/ });
      expect(apiKey.getAttribute("aria-checked")).toBe("true");
      expect((apiKey as HTMLButtonElement).disabled).toBe(false);
      expect(screen.getByText(/This issues another API key/)).toBeTruthy();
    });

    const heldGkeRule = {
      id: "admission_one",
      agentId: "agent_one",
      agentName: "Release Bot",
      issuer:
        "https://container.googleapis.com/v1/projects/acme-prod/locations/us-central1/clusters/payments",
      issuerName: "GKE payments",
      matchKind: "exact",
      name: "",
      organizationId: "org_example",
      projectId: "",
      subject: "system:serviceaccount:default:my-workload",
      tags: [],
      wildcardActive: false,
      workloadIssuerId: "issuer_one",
      createdAt: new Date(),
      updatedAt: new Date(),
    };

    // The retry lands with the platform rule the agent holds.
    function retryFindsGkeRule() {
      mocks.platforms.mockReturnValue([gke]);
      mocks.refetchWorkloadIdentities.mockImplementation(() => {
        mocks.workloadAdmissions.mockReturnValue([heldGkeRule]);
        mocks.workloadIdentitiesMissing = null;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
      });
    }

    it.each([
      ["the first read fails", "error"],
      ["a refresh fails over a cached answer with no rule", "stale"],
    ] as const)(
      "issues no key while it cannot tell how the agent signs in: %s",
      async (_, read) => {
        mocks.listDelegableGrants.mockResolvedValue([grant]);
        mocks.workloadAdmissions.mockReturnValue([]);
        mocks.workloadIdentitiesMissing = read;
        editing();
        fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
        const retry = await screen.findByRole("button", { name: "Try again" });
        expect(
          screen.getByText(/Could not check how this agent signs in/),
        ).toBeTruthy();
        expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();

        retryFindsGkeRule();
        fireEvent.click(retry);

        await waitFor(() =>
          expect(
            screen
              .getByRole("radio", { name: /GKE/ })
              .getAttribute("aria-checked"),
          ).toBe("true"),
        );
        expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
      },
    );

    // Install's cover offers the key under one of these names.
    const issueButton = () =>
      screen.getByRole("button", { name: /^Issue (a|another) key$/ });
    // The step comes from the URL, so the current one is the address kept.
    const onInstall = () =>
      screen
        .getByRole("button", { current: "step" })
        .textContent?.includes("Install");

    it("keeps a linked Install step from issuing a key while the read has failed", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      mocks.workloadIdentitiesMissing = "error";
      editing({ step: 4 });

      expect(
        await screen.findByRole("button", { name: "Try again" }),
      ).toBeTruthy();
      expect(
        screen.getByText(/Could not check how this agent signs in/),
      ).toBeTruthy();
      expect((issueButton() as HTMLButtonElement).disabled).toBe(true);
      expect(onInstall()).toBe(true);
      expect(mocks.createKey).not.toHaveBeenCalled();
    });

    it("stays on a linked Install step and offers the key once the read finds no rule", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      mocks.workloadAdmissions.mockReturnValue([]);
      mocks.workloadIdentitiesMissing = "pending";
      editing({ step: 4 });

      expect(
        await screen.findByText("Checking how this agent signs in…"),
      ).toBeTruthy();
      expect((issueButton() as HTMLButtonElement).disabled).toBe(true);

      act(() => {
        mocks.workloadIdentitiesMissing = null;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
      });

      await waitFor(() =>
        expect((issueButton() as HTMLButtonElement).disabled).toBe(false),
      );
      expect(onInstall()).toBe(true);
    });

    it("offers no key to an agent that signs in through another project's rule", async () => {
      mocks.platforms.mockReturnValue([gke]);
      // Listed only in the agent's own project, as a project-only rule is.
      mocks.workloadAdmissions.mockImplementation((gramProject?: string) =>
        gramProject === "project-two"
          ? [{ ...heldGkeRule, projectId: "project_two" }]
          : [],
      );
      editing({ projectId: "project_two" });
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));

      expect(
        await screen.findByText(
          "This agent signs in through a rule in project-two. Open that project to change it.",
        ),
      ).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
      // Read only, so the rule is not opened here for a change.
      expect(
        screen
          .getByRole("radio", { name: /API key/ })
          .getAttribute("aria-checked"),
      ).toBe("true");
    });

    it("edits the browsed project's rule when the agent's project lists another", async () => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_one",
          name: "GKE payments",
          issuer: heldGkeRule.issuer,
          jwksUri: `${heldGkeRule.issuer}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      mocks.workloadAdmissions.mockImplementation((gramProject?: string) =>
        gramProject === "project-two"
          ? [
              {
                ...heldGkeRule,
                id: "admission_elsewhere",
                projectId: "project_two",
                subject: "system:serviceaccount:other:elsewhere",
              },
            ]
          : [{ ...heldGkeRule, projectId: "project_one" }],
      );
      editing({ projectId: "project_two" });
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      expect(
        (screen.getByLabelText("Namespace") as HTMLInputElement).value,
      ).toBe("default");

      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_one", gramProject: "project-one" },
      });
    });

    it("keeps saving over the rule it opened with when a later read lists another first", async () => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_one",
          name: "GKE payments",
          issuer: heldGkeRule.issuer,
          jwksUri: `${heldGkeRule.issuer}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      let added = false;
      mocks.workloadAdmissions.mockImplementation(() =>
        added
          ? [
              {
                ...heldGkeRule,
                id: "admission_added",
                subject: "system:serviceaccount:other:added",
              },
              heldGkeRule,
            ]
          : [heldGkeRule],
      );
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });

      act(() => {
        added = true;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
      });

      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_one", gramProject: "project-one" },
      });
    });

    it.each([undefined, 4])(
      "issues no ordinary key while the lookup lists a rule this project's read does not (step %s)",
      async (step) => {
        mocks.listDelegableGrants.mockResolvedValue([grant]);
        mocks.platforms.mockReturnValue([gke]);
        // Only the other project's read has caught up with the rule.
        mocks.workloadAdmissions.mockImplementation((gramProject?: string) =>
          gramProject === "project-two" ? [heldGkeRule] : [],
        );
        editing(step === undefined ? {} : { step });
        if (step === undefined) {
          fireEvent.click(
            screen.getByRole("button", { name: /Agent sign-in/ }),
          );
        }

        expect(
          await screen.findByRole("button", { name: "Try again" }),
        ).toBeTruthy();
        expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
        if (step !== undefined) {
          expect((issueButton() as HTMLButtonElement).disabled).toBe(true);
        }
        expect(mocks.createKey).not.toHaveBeenCalled();
      },
    );

    it("follows the rule it saved through a retry that only withdraws the old one", async () => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_one",
          name: "GKE payments",
          issuer: heldGkeRule.issuer,
          jwksUri: `${heldGkeRule.issuer}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      const replacement = {
        ...heldGkeRule,
        id: "admission_new",
        subject: "system:serviceaccount:default:review-agent",
      };
      let rules = [heldGkeRule];
      const land = (next: (typeof heldGkeRule)[]) => {
        rules = next;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
      };
      mocks.workloadAdmissions.mockImplementation(() => rules);
      mocks.admitSubject.mockImplementation(async () => {
        land([heldGkeRule, replacement]);
        return { admissionId: "admission_new", workloadIssuerId: "issuer_one" };
      });
      mocks.withdrawSubject
        .mockRejectedValueOnce(new Error("withdrawal failed"))
        .mockImplementation(async () => {
          land([replacement]);
          return {};
        });
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      expect(
        await screen.findByText(/the old one could not be removed/),
      ).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() =>
        expect(mocks.withdrawSubject).toHaveBeenCalledTimes(2),
      );
      expect(mocks.admitSubject).toHaveBeenCalledOnce();
      await waitFor(() =>
        expect(
          screen.queryByRole("heading", { name: "Your workload" }),
        ).toBeNull(),
      );
      expect(screen.queryByText(/changed after it was opened/)).toBeNull();
      expect(
        screen.getByRole("button", { name: /^(Continue|Done)$/ }),
      ).toBeTruthy();
    });

    it("follows the rule it saved when the refetch lists only the replacement", async () => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_one",
          name: "GKE payments",
          issuer: heldGkeRule.issuer,
          jwksUri: `${heldGkeRule.issuer}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      let replaced = false;
      mocks.workloadAdmissions.mockImplementation(() =>
        replaced
          ? [
              {
                ...heldGkeRule,
                id: "admission_new",
                subject: "system:serviceaccount:default:review-agent",
              },
            ]
          : [heldGkeRule],
      );
      // The withdrawal's refetch lands with only the new rule.
      mocks.withdrawSubject.mockImplementation(async () => {
        replaced = true;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
        return {};
      });
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      await waitFor(() =>
        expect(
          screen.queryByRole("heading", { name: "Your workload" }),
        ).toBeNull(),
      );
      expect(screen.queryByText(/changed after it was opened/)).toBeNull();
      expect(
        screen.getByRole("button", { name: /^(Continue|Done)$/ }),
      ).toBeTruthy();
    });

    it.each([
      ["withdrawn from this project's read", "withdrawn"],
      ["no longer listed by the lookup", "unlisted"],
    ] as const)(
      "saves nothing over a rule %s after the form opened",
      async (_, change) => {
        mocks.platforms.mockReturnValue([gke]);
        mocks.workloadIssuers.mockReturnValue([
          {
            id: "issuer_one",
            name: "GKE payments",
            issuer: heldGkeRule.issuer,
            jwksUri: `${heldGkeRule.issuer}/jwks`,
            organizationId: "org_example",
            projectId: "",
          },
        ]);
        let withdrawn = false;
        mocks.workloadAdmissions.mockImplementation(() =>
          withdrawn ? [] : [heldGkeRule],
        );
        editing();
        fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
        fireEvent.click(
          await screen.findByRole("button", { name: "Continue" }),
        );
        await screen.findByRole("heading", { name: "Your cluster" });
        fireEvent.click(screen.getByRole("button", { name: "Continue" }));
        await screen.findByRole("heading", { name: "Your workload" });
        fireEvent.change(screen.getByLabelText("Service account"), {
          target: { value: "review-agent" },
        });
        expect(
          screen.getByRole("button", { name: "Save changes" }),
        ).toBeTruthy();

        act(() => {
          if (change === "withdrawn") withdrawn = true;
          else mocks.lookupOmits.add(heldGkeRule.id);
          mocks.policyVersion += 1;
          for (const listener of mocks.policyListeners) listener();
        });

        expect(
          await screen.findByText(/changed after it was opened/),
        ).toBeTruthy();
        expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
        expect(
          screen.queryByRole("button", { name: "Save changes" }),
        ).toBeNull();
        expect(mocks.withdrawSubject).not.toHaveBeenCalled();
        expect(mocks.admitSubject).not.toHaveBeenCalled();
      },
    );

    it("recognises a rule written in the browsed project for an agent of another", async () => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadAdmissions.mockImplementation((gramProject?: string) =>
        gramProject === "project-one"
          ? [{ ...heldGkeRule, projectId: "project_one" }]
          : [],
      );
      editing({ projectId: "project_two" });
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));

      await waitFor(() =>
        expect(
          screen
            .getByRole("radio", { name: /GKE/ })
            .getAttribute("aria-checked"),
        ).toBe("true"),
      );
      expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
    });

    it("issues no key when the sign-in lookup fails, though the browsed project's read found no rule", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      mocks.workloadAdmissions.mockReturnValue([]);
      mocks.signInLookup = "error";
      mocks.refetchWorkloadIdentities.mockImplementation(() => {
        mocks.signInLookup = null;
        mocks.policyVersion += 1;
        for (const listener of mocks.policyListeners) listener();
      });
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));

      const retry = await screen.findByRole("button", { name: "Try again" });
      expect(
        screen.getByText(/Could not check how this agent signs in/),
      ).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();

      fireEvent.click(retry);
      expect(
        await screen.findByRole("button", { name: "Issue key" }),
      ).toBeTruthy();
    });

    it("issues no key when the lookup could not read every project", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      mocks.workloadAdmissions.mockReturnValue([]);
      mocks.signInLookup = "incomplete";
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));

      expect(
        await screen.findByText(/Could not check how this agent signs in/),
      ).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
    });

    it("keeps the policy retry on Install when the gateway withholds its instructions", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      mocks.workloadIdentitiesMissing = "error";
      mocks.projectGatewayURL = undefined;
      mocks.runtimeGatewayReason = "turned_off";
      editing({ step: 4 });

      expect(
        await screen.findByText("The project gateway is turned off."),
      ).toBeTruthy();
      expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
      expect(
        screen.getByText(/Could not check how this agent signs in/),
      ).toBeTruthy();
      expect(
        screen.queryByRole("button", { name: /^Issue (a|another) key$/ }),
      ).toBeNull();
    });

    it("offers a retry instead of reading forever when the server list fails", async () => {
      mocks.mcpServers.mockRejectedValue(new Error("servers unavailable"));
      editing({ signInOnly: true });
      expect(
        await screen.findByText(
          "The server list could not be loaded, so the servers this key would reach are not known.",
        ),
      ).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Issue key" })).toBeNull();
      expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    });

    it("issues the key for the servers the agent already reaches, without asking for a name or expiry", async () => {
      mocks.listDelegableGrants.mockResolvedValue([grant]);
      editing({ signInOnly: true });
      // Held until the servers the key will reach have been read back.
      const issue = screen.getByRole("button", { name: "Issue key" });
      expect((issue as HTMLButtonElement).disabled).toBe(true);
      expect(
        screen.getByText("Reading the servers this agent reaches…"),
      ).toBeTruthy();
      await waitFor(() =>
        expect((issue as HTMLButtonElement).disabled).toBe(false),
      );
      fireEvent.click(issue);

      await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
      const form = mocks.createKey.mock.calls[0]?.[0]?.createKeyForm;
      expect(form?.agentId).toBe("agent_one");
      expect(
        form?.requestedGrants?.map(
          (entry: { selector: { resourceId: string } }) =>
            entry.selector.resourceId,
        ),
      ).toEqual(["toolset_one"]);
      // Named and dated the way the agent's first key was.
      expect(form?.name).toMatch(/^Release Bot key /);
      expect(form?.expiresAt).toBeInstanceOf(Date);
      expect(
        await screen.findByRole("heading", { name: "Connect the agent" }),
      ).toBeTruthy();
    });
  });

  it("opens on the agent's own name, which it lets you change", () => {
    editing();
    const field = screen.getByLabelText("Name") as HTMLInputElement;
    expect(field.value).toBe("Release Bot");
    expect(field.disabled).toBe(false);
  });

  it("ticks off the credential steps, which editing does not revisit", () => {
    editing();
    // Marked done rather than ahead: an agent that exists has settled what
    // it signs in with. The state is asserted, not merely the label: a cell
    // carries its state in its own accessible name.
    const credential = screen.getByRole("button", { name: /Agent sign-in/ });
    expect(credential.getAttribute("aria-label")).toBe("Agent sign-in (done)");
    expect(credential.textContent).not.toContain("Current");
    // The step the reader is on keeps its place even though everything from
    // the credential on is settled.
    const current = screen.getByRole("button", { name: /Name/ });
    expect(current.getAttribute("aria-current")).toBe("step");
    expect(current.textContent).toContain("Current");
  });

  it("marks a settled step the reader jumped to as the one they are on", () => {
    editing();
    // Settled steps are still destinations, and a reader standing on one has
    // to be able to see where they are.
    fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
    const credential = screen.getByRole("button", { name: /Agent sign-in/ });
    expect(credential.getAttribute("aria-current")).toBe("step");
    expect(credential.textContent).toContain("Current");
  });

  it("says an agent whose key is in use is already connected", async () => {
    mocks.agentKeys.mockReturnValue([
      {
        id: "key_one",
        createdAt: new Date(Date.now() - 86_400_000),
        expiresAt: new Date(Date.now() + 86_400_000),
        lastAccessedAt: new Date(Date.now() - 5 * 60_000),
      },
    ]);
    editing();
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText(
        "This agent is already connected. Its key was last used 5m ago.",
      ),
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Issue another key" }),
    ).toBeTruthy();
    expect(
      screen.queryByText("This agent needs a key before it can be connected."),
    ).toBeNull();
  });

  it("says an agent with an unused key is not yet connected", async () => {
    mocks.agentKeys.mockReturnValue([
      {
        id: "key_one",
        createdAt: new Date(Date.now() - 86_400_000),
        expiresAt: new Date(Date.now() + 86_400_000),
      },
    ]);
    editing();
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText("This agent already has a key."),
    ).toBeTruthy();
  });

  it("asks for a key once the agent is confirmed to have none", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText(
        "This agent needs a key before it can be connected.",
      ),
    ).toBeTruthy();
    expect(mocks.agentKeys).toHaveBeenCalledWith({ agentId: "agent_one" });
  });

  it("claims neither state while the agent's keys are loading or failed", async () => {
    mocks.agentKeys.mockReturnValue(undefined);
    editing();
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText(
        "A key that already exists cannot be shown here.",
      ),
    ).toBeTruthy();
  });

  it("does not read the keys of an agent the caller may not authorize", async () => {
    editing({ permissions: { write: true, authorize: false } });
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText(
        "A key that already exists cannot be shown here.",
      ),
    ).toBeTruthy();
    expect(mocks.agentKeys).not.toHaveBeenCalled();
  });

  it("still asks for a key when the agent's only key has expired", async () => {
    mocks.agentKeys.mockReturnValue([
      {
        id: "key_old",
        createdAt: new Date(Date.now() - 100 * 86_400_000),
        expiresAt: new Date(Date.now() - 86_400_000),
        lastAccessedAt: new Date(Date.now() - 2 * 86_400_000),
      },
    ]);
    editing();
    fireEvent.click(screen.getByRole("button", { name: /Install/ }));

    expect(
      await screen.findByText(
        "This agent needs a key before it can be connected.",
      ),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Issue a key" })).toBeTruthy();
  });

  it("checks the servers the agent already reaches", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    await waitFor(() =>
      expect(server.getAttribute("data-state")).toBe("checked"),
    );
  });

  it("does not guess what the agent can do", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    await waitFor(() =>
      expect(server.getAttribute("data-state")).toBe("checked"),
    );
    expect(screen.queryByText("Call its servers")).toBeNull();
  });

  it("saves a rename and leaves without touching the grants", async () => {
    const { onDone } = editing();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Renamed Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.renameAgent).toHaveBeenCalledTimes(1));
    expect(
      mocks.renameAgent.mock.calls[0]?.[0]?.request?.renameAgentForm,
    ).toEqual({ id: "agent_one", name: "Renamed Bot" });
    expect(mocks.createGrant).not.toHaveBeenCalled();
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
  });

  it("lets an agent keep its own name, and holds a rename to another's", async () => {
    mocks.agentList.mockReturnValue([
      { id: "agent_one", name: "Release Bot" },
      { id: "agent_other", name: "Deploy Bot" },
    ]);
    editing();
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(false);

    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Deploy Bot" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain(
      "already exists",
    );
    expect(
      (screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
  });

  it("writes nothing when neither the name nor the servers changed", async () => {
    const { onDone } = editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(mocks.renameAgent).not.toHaveBeenCalled();
    expect(mocks.createGrant).not.toHaveBeenCalled();
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
  });

  it("withdraws the grant for a server that was unchecked", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(server);
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.deleteGrant).toHaveBeenCalledTimes(1));
    expect(
      mocks.deleteGrant.mock.calls[0]?.[0]?.request?.deleteAgentPolicyGrantForm,
    ).toEqual({
      agentId: "agent_one",
      grantId: "grant_one",
      expectedPolicy: {
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "toolset_one",
          projectId: "project_one",
        },
      },
    });
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("grants a server that was not reachable before", async () => {
    editing({ grants: [] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(server);
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.createGrant).toHaveBeenCalledTimes(1));
    expect(
      mocks.createGrant.mock.calls[0]?.[0]?.request?.createAgentPolicyGrantForm,
    ).toEqual({
      agentId: "agent_one",
      effect: "allow",
      scope: "mcp:connect",
      selector: {
        resourceKind: "mcp",
        resourceId: "toolset_one",
        projectId: "project_one",
      },
    });
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
  });

  it("gives the agent's keys the servers it was just granted", async () => {
    const { onDone } = editing({ grants: [] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.extendAgentKeys).toHaveBeenCalledTimes(1));
    // A key stores what it was issued with, so the gateway its runtime calls
    // lists a new server only once the key holds the grant too.
    expect(mocks.extendAgentKeys.mock.calls[0]?.[0]).toEqual({
      extendAgentKeysForm: {
        agentId: "agent_one",
        requestedGrants: [
          {
            effect: "allow",
            scope: "mcp:connect",
            selector: {
              resourceKind: "mcp",
              resourceId: "toolset_one",
              projectId: "project_one",
            },
          },
        ],
        authClientChoices: [],
      },
    });
    expect(mocks.createGrant).toHaveBeenCalledTimes(1);
    expect(mocks.createGrant.mock.invocationCallOrder.at(-1) ?? 0).toBeLessThan(
      mocks.extendAgentKeys.mock.invocationCallOrder[0] ?? 0,
    );
    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
  });

  it("leaves the keys alone when no server was added", async () => {
    const { onDone } = editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(mocks.extendAgentKeys).not.toHaveBeenCalled();
  });

  it("still finishes the edit when the keys cannot follow", async () => {
    mocks.extendAgentKeys.mockRejectedValue(new Error("forbidden"));
    const warning = vi.spyOn(toast, "warning");
    const { onDone } = editing({ grants: [] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());

    // The grants are saved by then, so the edit is not undone over the keys.
    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(mocks.createGrant).toHaveBeenCalled();
    expect(warning).toHaveBeenCalledWith(
      expect.stringContaining(
        "existing keys still reach only their old servers",
      ),
    );
    warning.mockRestore();
  });

  it("leaves an unavailable assignment for an explicit detach when saving", async () => {
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_one",
          name: "GitHub",
          slug: "github",
          projectId: "project_one",
          toolsetId: "toolset_one",
          userSessionIssuerId: "issuer_one",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    mocks.bindings.mockResolvedValue([
      {
        id: "binding_unavailable",
        principalId: "agent_one",
        remoteSessionClientId: "deleted_client",
        remoteSessionId: "deleted_session",
        userSessionIssuerId: "issuer_one",
      },
    ]);
    mocks.sessionClients.mockResolvedValue([]);
    mocks.detach.mockResolvedValue({});
    const { onDone } = editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    const save = await authenticationSave();
    // The row says what is wrong; removing it is an explicit choice on the
    // agent's Credentials page, never a side effect of saving.
    await screen.findByRole("button", { name: /GitHub.*Requires connection/ });
    fireEvent.click(save);
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    expect(mocks.detach).not.toHaveBeenCalled();
  });

  it("creates no agent: this one already exists", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.renameAgent).not.toHaveBeenCalled());
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  const WILDCARD = {
    id: "grant_all",
    effect: "allow",
    scope: "mcp:connect",
    selector: { resourceKind: "mcp", resourceId: "*" },
    createdAt: new Date(),
    updatedAt: new Date(),
  };

  it("opens on All servers when a wildcard grant already reaches every one", async () => {
    // The picker says what the policy allows rather than coming up empty
    // beside a grant that reaches all of them.
    editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const all = (await screen.findByRole("checkbox", {
      name: "All servers",
    })) as HTMLInputElement;
    await waitFor(() => expect(all.getAttribute("data-state")).toBe("checked"));
    // Every row reads as reached, because it is, and none of them is the
    // thing to change while the wildcard stands.
    const github = screen.getByRole("checkbox", {
      name: "GitHub",
    }) as HTMLInputElement;
    expect(github.getAttribute("data-state")).toBe("checked");
    expect(github.hasAttribute("disabled")).toBe(true);
  });

  it("keeps the wildcard grant when All servers is left on", async () => {
    const { onDone } = editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("checkbox", { name: "All servers" });
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(onDone).toHaveBeenCalled());
    // Nothing to write: the stored reach and the chosen one are the same.
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("replaces the wildcard grant with the list when All servers is turned off", async () => {
    editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());
    fireEvent.click(screen.getByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.deleteGrant).toHaveBeenCalledTimes(1));
    expect(
      mocks.deleteGrant.mock.calls[0]?.[0]?.request?.deleteAgentPolicyGrantForm,
    ).toEqual({
      agentId: "agent_one",
      grantId: "grant_all",
      expectedPolicy: { scope: WILDCARD.scope, selector: WILDCARD.selector },
    });
    // The chosen server is granted before the wildcard goes, so a failure
    // between the two leaves too much reach rather than too little.
    expect(mocks.createGrant).toHaveBeenCalledTimes(1);
    expect(mocks.createGrant.mock.invocationCallOrder[0] ?? 0).toBeLessThan(
      mocks.deleteGrant.mock.invocationCallOrder[0] ?? 0,
    );
  });

  it("writes a wildcard grant when All servers is turned on", async () => {
    // One grant, not one per server: the list it would otherwise name is
    // today's inventory, and the promise covers servers added later.
    editing({ grants: [] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.createGrant).toHaveBeenCalledTimes(1));
    // Carries the agent's project: a wildcard with no project on it reaches
    // every project, which is wider than the agent it belongs to.
    expect(
      mocks.createGrant.mock.calls[0]?.[0]?.request?.createAgentPolicyGrantForm
        ?.selector,
    ).toEqual({
      resourceKind: "mcp",
      resourceId: "*",
      projectId: "project_one",
    });
  });

  it("says so when the agent's owner cannot reach every server", async () => {
    mocks.checkPolicyGrants.mockImplementation(answerChecks({ "*": "owner" }));
    editing({ grants: [] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    const all = await screen.findByRole("checkbox", { name: "All servers" });
    expect(
      await screen.findByText(
        /This agent's owner cannot reach every server in Project one/,
      ),
    ).toBeTruthy();
    expect(all.hasAttribute("disabled")).toBe(true);
    // Asked about this agent, so the server weighs its owner's access too.
    expect(
      mocks.checkPolicyGrants.mock.calls[0]?.[0]?.checkAgentPolicyGrantsForm
        ?.agentId,
    ).toBe("agent_one");
  });

  it("does not ask about a wildcard the agent already holds", async () => {
    // Turning All servers off and on again writes nothing, so there is
    // nothing for the check to refuse.
    mocks.checkPolicyGrants.mockImplementation(
      answerChecks({ "*": "caller", toolset_one: "caller" }),
    );
    editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    const all = await screen.findByRole("checkbox", { name: "All servers" });
    await waitFor(() => expect(all.getAttribute("data-state")).toBe("checked"));
    fireEvent.click(all);
    fireEvent.click(all);
    expect(all.getAttribute("data-state")).toBe("checked");
    expect(
      mocks.checkPolicyGrants.mock.calls.flatMap((call) =>
        (call[0] as CheckRequest).checkAgentPolicyGrantsForm.policyGrants.map(
          (grant) => grant.selector.resourceId,
        ),
      ),
    ).not.toContain("*");
  });

  const WILDCARD_TWO = { ...WILDCARD, id: "grant_all_two" };

  it("keeps an organization-wide wildcard's reach when a key is issued", async () => {
    // The agent is labelled with one project but its wildcard carries none,
    // so it reaches every project. Issuing a key must not quietly narrow it.
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_one",
          name: "GitHub",
          slug: "github",
          projectId: "project_one",
          toolsetId: "toolset_one",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
        {
          id: "server_two",
          name: "Linear",
          slug: "linear",
          projectId: "project_two",
          toolsetId: "toolset_two",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    // Both servers delegable, or issuance stops on the one discovery did not
    // cover and the key is never asked for.
    mocks.listDelegableGrants.mockResolvedValue([
      grant,
      {
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "toolset_two",
          projectId: "project_two",
        },
      },
    ]);
    editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const all = await screen.findByRole("checkbox", { name: "All servers" });
    await waitFor(() => expect(all.getAttribute("data-state")).toBe("checked"));
    // "All servers" names the reach it actually has, not the agent's project.
    expect(screen.getByText(/Every server in Example Org/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Issue key" }));

    // Discovery offers no wildcard here, only the servers one by one, so the
    // key falls back to naming every server in reach.
    await waitFor(() =>
      expect(mocks.listDelegableGrants).toHaveBeenCalledTimes(2),
    );
    expect(mocks.listDelegableGrants.mock.calls[0]?.[0]?.carryExclusions).toBe(
      true,
    );
    expect(mocks.listDelegableGrants.mock.calls[1]?.[0]?.toolsetIds).toEqual([
      "toolset_one",
      "toolset_two",
    ]);
    // And the key is issued for both, not just the agent's own project's.
    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(
      mocks.createKey.mock.calls[0]?.[0]?.createKeyForm?.requestedGrants?.map(
        (form: { selector: { resourceId: string } }) =>
          form.selector.resourceId,
      ),
    ).toEqual(["toolset_one", "toolset_two"]);
  });

  it("keeps hook ingestion on a key issued for an agent that holds it", async () => {
    // Reinstalling OpenClaw's hooks plugin with a new setup command issues a
    // key here. Without the agent's hooks grant on it, the plugin can no
    // longer send events.
    const hooksGrant = {
      effect: "allow",
      scope: "org:hooks_ingest",
      selector: { resourceKind: "org", resourceId: "org_example" },
    };
    mocks.listDelegableGrants.mockImplementation(
      async (request: { toolsetIds?: string[] }) =>
        request.toolsetIds ? [grant] : [hooksGrant],
    );
    editing({
      grants: [
        ...(grants as never[]),
        {
          id: "grant_hooks",
          ...hooksGrant,
          selector: { ...hooksGrant.selector, projectId: "project_one" },
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(
      await screen.findByRole("button", { name: /Agent sign-in/ }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Issue key" }));

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(
      mocks.createKey.mock.calls[0]?.[0]?.createKeyForm?.requestedGrants,
    ).toContainEqual({
      ...hooksGrant,
      selector: { ...hooksGrant.selector, projectId: "project_one" },
    });
    // Its policy is left as it is: issuing a key writes no grant.
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("does not ask a key for hook ingestion an existing agent lacks", async () => {
    mocks.listDelegableGrants.mockImplementation(
      async (request: { toolsetIds?: string[] }) =>
        request.toolsetIds
          ? [grant]
          : [
              {
                effect: "allow",
                scope: "org:hooks_ingest",
                selector: { resourceKind: "org", resourceId: "org_example" },
              },
            ],
    );
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(
      await screen.findByRole("button", { name: /Agent sign-in/ }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Issue key" }));

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    const scopes = (
      mocks.createKey.mock.calls[0]?.[0]?.createKeyForm?.requestedGrants ?? []
    ).map((form: { scope: string }) => form.scope);
    expect(scopes).not.toContain("org:hooks_ingest");
  });

  it("issues an All servers key with the wildcard, so it reaches servers added later", async () => {
    // A key reaches only what it stores. Today's servers listed out would
    // leave every server added after this key unreachable.
    const exclusion = {
      effect: "allow",
      scope: "mcp:blocked_connect",
      selector: {
        resourceKind: "mcp",
        resourceId: "toolset_blocked",
        projectId: "project_one",
      },
    };
    const wildcard = {
      effect: "allow",
      scope: "mcp:connect",
      selector: { resourceKind: "mcp", resourceId: "*" },
    };
    mocks.listDelegableGrants.mockResolvedValue([wildcard, exclusion]);
    editing({ grants: [WILDCARD] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const all = await screen.findByRole("checkbox", { name: "All servers" });
    await waitFor(() => expect(all.getAttribute("data-state")).toBe("checked"));

    fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Issue key" }));

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(mocks.listDelegableGrants).toHaveBeenCalledTimes(1);
    const form = mocks.createKey.mock.calls[0]?.[0]?.createKeyForm;
    // The owner's blocked server travels with the wildcard, which needs a
    // version that can store an exclusion.
    expect(form?.requestedGrants).toEqual([wildcard, exclusion]);
    expect(form?.delegatedGrantsVersion).toBe(4);
  });

  it("creates the wildcard once when a later removal fails", async () => {
    // The wildcard goes in first, so a failed removal after it must not make
    // the retry write a second one.
    mocks.deleteGrant.mockRejectedValueOnce(new Error("Grant is locked"));
    mocks.createGrant.mockResolvedValue({ id: "grant_all_new" });
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());
    const save = await authenticationSave();
    fireEvent.click(save);
    expect(await screen.findByText("Grant is locked")).toBeTruthy();

    fireEvent.click(await authenticationSave());
    await waitFor(() => expect(mocks.deleteGrant).toHaveBeenCalledTimes(2));
    expect(mocks.createGrant).toHaveBeenCalledTimes(1);
  });

  it("does not re-delete a wildcard a failed save already removed", async () => {
    // Two wildcard rows, the second delete failing: the retry asks for the
    // one still standing rather than for an id that is already gone.
    mocks.deleteGrant
      .mockResolvedValueOnce({})
      .mockRejectedValueOnce(new Error("Grant is locked"));
    editing({ grants: [WILDCARD, WILDCARD_TWO] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await enabledAllServers());
    fireEvent.click(screen.getByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());
    expect(await screen.findByText("Grant is locked")).toBeTruthy();

    fireEvent.click(await authenticationSave());
    await waitFor(() => expect(mocks.deleteGrant).toHaveBeenCalledTimes(3));
    expect(
      mocks.deleteGrant.mock.calls.map(
        (call) => call[0]?.request?.deleteAgentPolicyGrantForm?.grantId,
      ),
    ).toEqual(["grant_all", "grant_all_two", "grant_all_two"]);
  });

  it("keeps a conflicting deletion pending with its original policy on retry", async () => {
    mocks.deleteGrant.mockRejectedValueOnce(
      Object.assign(new Error("Policy changed; reopen to review"), {
        statusCode: 409,
      }),
    );
    const { onDone } = editing({ grants: [WILDCARD, WILDCARD_TWO] });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(
      await screen.findByRole("checkbox", { name: "All servers" }),
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());
    await screen.findByText("Policy changed; reopen to review");
    expect(mocks.deleteGrant).toHaveBeenCalledTimes(1);
    expect(onDone).not.toHaveBeenCalled();
    expect(
      mocks.deleteGrant.mock.calls[0]?.[0]?.request?.deleteAgentPolicyGrantForm,
    ).toEqual({
      agentId: "agent_one",
      grantId: WILDCARD.id,
      expectedPolicy: { scope: WILDCARD.scope, selector: WILDCARD.selector },
    });
    await waitFor(() =>
      expect(
        (
          screen.getByRole("button", {
            name: "Save changes and exit",
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false),
    );
    fireEvent.click(await authenticationSave());
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
    expect(mocks.createGrant).toHaveBeenCalledTimes(1);
    expect(
      mocks.deleteGrant.mock.calls.map(
        (call) => call[0]?.request?.deleteAgentPolicyGrantForm,
      ),
    ).toEqual([
      {
        agentId: "agent_one",
        grantId: WILDCARD.id,
        expectedPolicy: { scope: WILDCARD.scope, selector: WILDCARD.selector },
      },
      {
        agentId: "agent_one",
        grantId: WILDCARD.id,
        expectedPolicy: { scope: WILDCARD.scope, selector: WILDCARD.selector },
      },
      {
        agentId: "agent_one",
        grantId: WILDCARD_TWO.id,
        expectedPolicy: {
          scope: WILDCARD_TWO.scope,
          selector: WILDCARD_TWO.selector,
        },
      },
    ]);
  });

  it("will not save while the server list has not loaded", async () => {
    // An unread list leaves the selection empty, which is indistinguishable
    // from "no servers chosen" — and saving that withdraws every grant.
    mocks.mcpServers.mockRejectedValue(new Error("server list refused"));
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const save = (await authenticationSave()) as HTMLButtonElement;
    await waitFor(() => expect(save.disabled).toBe(true));
    fireEvent.click(save);
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("drops the agent's cached policy once the grants are written", async () => {
    editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(await authenticationSave());

    await waitFor(() => expect(mocks.deleteGrant).toHaveBeenCalledTimes(1));
    // Saving leads to the agent's own page, which reads its servers from
    // these caches.
    expect(vi.mocked(invalidateAgentPolicy)).toHaveBeenCalledWith(
      expect.anything(),
      "org_example",
      "user_owner",
      "agent_one",
    );
  });

  it("says why a save failed and stays on the step", async () => {
    mocks.deleteGrant.mockRejectedValueOnce(new Error("Grant is locked"));
    const { onDone } = editing();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const server = await screen.findByRole("checkbox", { name: "GitHub" });
    fireEvent.click(server);
    fireEvent.click(await authenticationSave());

    expect(await screen.findByText("Grant is locked")).toBeTruthy();
    expect(onDone).not.toHaveBeenCalled();
  });
  /**
   * An existing agent whose GitHub Actions rule is organization-wide, and a
   * second project that trusts GitHub on its own. Opens the repository step.
   */
  async function reachExistingGitHubRule(
    over: { grants?: unknown; wildcardActive?: boolean; subject?: string } = {},
  ) {
    mocks.platforms.mockReturnValue([githubActions]);
    const github = "https://token.actions.githubusercontent.com";
    const issuer = (id: string, projectId: string) => ({
      id,
      organizationId: "org_example",
      projectId,
      name: "GitHub Actions",
      issuer: github,
      jwksUri: `${github}/.well-known/jwks`,
    });
    mocks.workloadIssuers.mockReturnValue([
      issuer("issuer_org", ""),
      issuer("issuer_two", "project_two"),
    ]);
    mocks.workloadAdmissions.mockReturnValue([
      {
        id: "admission_github",
        agentId: "agent_one",
        agentName: "Release Bot",
        issuer: github,
        issuerName: "GitHub Actions",
        matchKind: "wildcard",
        name: "",
        organizationId: "org_example",
        projectId: "",
        subject: over.subject ?? "repo:acme/payments-api:*",
        tags: [],
        wildcardActive: over.wildcardActive ?? true,
        workloadIssuerId: "issuer_org",
        createdAt: new Date(),
        updatedAt: new Date(),
      },
    ]);
    const view = editing({ grants: over.grants });
    fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your repository" });
    return view;
  }

  // Token reuse belongs to the trusted platform, and Change edits one of the
  // agent's rules, which may not be the platform the reader meant. So an
  // issuer that is already trusted has its reuse changed from its own row.
  it("offers no token reuse when changing a rule under a trusted platform", async () => {
    await reachExistingGitHubRule();
    expect(screen.queryByRole("button", { name: "Advanced" })).toBeNull();
    expect(
      screen.queryByRole("checkbox", {
        name: "Let a sign-in token be reused until it expires",
      }),
    ).toBeNull();
  });

  // An issuer that no longer allows wildcard rules leaves a saved wildcard
  // inert: it is still listed, and it admits nothing.
  it("keeps an editor of an inert wildcard rule on the rule", async () => {
    const { onDone } = await reachExistingGitHubRule({ wildcardActive: false });
    expect(
      screen.getByText(
        "This rule is saved, but Speakeasy no longer accepts wildcard rules from GitHub Actions, so it admits nothing. Save a narrower rule on the “Your repository” step.",
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(screen.queryByText(/Speakeasy is set up/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(onDone).toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  // The stepper reaches every step of an existing agent, so the guard is on
  // the step itself, not only on Continue.
  it("does not show an editor the workflow for an inert wildcard rule", async () => {
    await reachExistingGitHubRule({ wildcardActive: false });
    fireEvent.click(screen.getByRole("button", { name: /Add the workflow/ }));
    expect(await screen.findAllByText(/so it admits nothing/)).toHaveLength(2);
    expect(screen.queryByText(/name: Speakeasy/)).toBeNull();
  });

  // Editing the rule is how an editor replaces it, so the step offers to save,
  // but only a rule the issuer accepts: it refuses another wildcard.
  it("lets an editor save an exact replacement for an inert wildcard rule", async () => {
    await reachExistingGitHubRule({ wildcardActive: false });
    const save = () =>
      screen.getByRole("button", { name: "Save changes" }) as HTMLButtonElement;
    fireEvent.change(screen.getByLabelText("Repository"), {
      target: { value: "billing-api" },
    });
    expect(save().disabled).toBe(true);
    expect(
      screen.getByText(
        "Speakeasy no longer accepts wildcard rules from GitHub Actions. Narrow the rule to save it.",
      ),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: "One branch" }));
    fireEvent.change(screen.getByLabelText("Branch"), {
      target: { value: "main" },
    });
    expect(save().disabled).toBe(false);
    expect(screen.queryByText(/so it admits nothing/)).toBeNull();
  });

  // A replacement edited on the rule step and then jumped past is not saved,
  // and the old rule still admits nothing, so Done must not end there.
  it("does not finish with an unsaved replacement for an inert wildcard rule", async () => {
    const { onDone } = await reachExistingGitHubRule({ wildcardActive: false });
    fireEvent.click(screen.getByRole("radio", { name: "One branch" }));
    fireEvent.change(screen.getByLabelText("Branch"), {
      target: { value: "main" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Add the workflow/ }));
    expect(
      await screen.findByText(
        "Your changes to the sign-in rule are not saved. Go back to the “Your repository” step and save them.",
      ),
    ).toBeTruthy();
    const done = screen.getByRole("button", {
      name: "Done",
    }) as HTMLButtonElement;
    expect(done.disabled).toBe(true);
    fireEvent.click(done);
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  // Someone who cannot manage workload identities cannot fix a rule that
  // admits nothing or that the form cannot read back, so they stop at the
  // rule: the steps after it would tell them to install a job that may never
  // sign in.
  it.each([
    [
      "an inert wildcard the form cannot read back",
      { wildcardActive: false, subject: "repo:acme /payments-api:*" },
      "This rule is saved, but Speakeasy no longer accepts wildcard rules from GitHub Actions, so it admits nothing. Ask someone who can manage workload identities to replace it.",
    ],
    [
      "an inert wildcard",
      { wildcardActive: false },
      "This rule is saved, but Speakeasy no longer accepts wildcard rules from GitHub Actions, so it admits nothing. Ask someone who can manage workload identities to replace it.",
    ],
    [
      "a rule the form cannot read back",
      { subject: "repo:acme /payments-api:*" },
      "This setup cannot read the saved sign-in rule back exactly, so it cannot say whether the rule works. Ask someone who can manage workload identities to check it.",
    ],
  ] as const)("stops a reader at %s", async (_case, over, note) => {
    mocks.canFederate = false;
    const { onDone } = await reachExistingGitHubRule(over);
    expect(screen.getByText(note)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(onDone).toHaveBeenCalled();
    expect(screen.queryByText(/Speakeasy is set up/)).toBeNull();
  });

  // A link straight to a later step shows the reason, not the workflow.
  it("does not show a reader the workflow for a rule they cannot rely on", async () => {
    mocks.canFederate = false;
    await reachExistingGitHubRule({ subject: "repo:acme /payments-api:*" });
    fireEvent.click(screen.getByRole("button", { name: /Add the workflow/ }));
    expect(
      await screen.findAllByText(/cannot read the saved sign-in rule back/),
    ).toHaveLength(2);
    expect(screen.queryByText(/name: Speakeasy/)).toBeNull();
  });

  // A reader whose rule reads back exactly still sees every step.
  it("lets a reader read on past a rule that works", async () => {
    mocks.canFederate = false;
    await reachExistingGitHubRule();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText(/Speakeasy is set up/)).toBeTruthy();
  });

  // Until the agent's servers are read, its reach is unknown, not empty:
  // checking every project then could tell the operator to withdraw an issuer
  // in a project the agent never calls.
  // The workflow's own project does not depend on the servers, so it is
  // checked while they load; the projects they are in wait for them.
  it("checks only the workflow's project before its servers are read", async () => {
    mocks.mcpServers.mockReturnValue(new Promise(() => {}));
    await reachExistingGitHubRule();
    await waitFor(() =>
      expect(
        mocks.workloadList.mock.calls.map(
          (call) => (call[0] as { gramProject: string }).gramProject,
        ),
      ).toEqual(["project-one"]),
    );
    expect(screen.queryByText(/could not read this agent/)).toBeNull();
  });

  it("says it could not check the servers' projects when they could not be read", async () => {
    mocks.mcpServers.mockRejectedValue(new Error("unavailable"));
    await reachExistingGitHubRule();
    expect(
      await screen.findByText(
        "Speakeasy could not read this agent's servers, so it could not check whether a project they are in also trusts GitHub Actions on its own.",
      ),
    ).toBeTruthy();
    // The workflow's own project is still checked.
    expect(
      mocks.workloadList.mock.calls.map(
        (call) => (call[0] as { gramProject: string }).gramProject,
      ),
    ).toEqual(["project-one"]);
  });

  // All servers scoped to one project reaches that project, even when it
  // holds no server yet; another project's issuer is no concern of it.
  it("checks only the project an empty All servers grant is scoped to", async () => {
    mocks.mcpServers.mockResolvedValue({ mcpServers: [] });
    await reachExistingGitHubRule({
      grants: [
        {
          ...WILDCARD,
          selector: {
            resourceKind: "mcp",
            resourceId: "*",
            projectId: "project_one",
          },
        },
      ],
    });
    await waitFor(() =>
      expect(mocks.workloadList).toHaveBeenCalledWith(
        { gramProject: "project-one" },
        undefined,
        expect.anything(),
      ),
    );
    expect(mocks.workloadList).not.toHaveBeenCalledWith(
      { gramProject: "project-two" },
      undefined,
      expect.anything(),
    );
  });

  // A server named on its own keeps its grant beside a wildcard scoped to
  // another project, so its project can override the rule too.
  it("checks the project of a server named beside a scoped All servers grant", async () => {
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_two",
          name: "Linear",
          slug: "linear",
          projectId: "project_two",
          toolsetId: "toolset_two",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    await reachExistingGitHubRule({
      grants: [
        {
          ...WILDCARD,
          selector: {
            resourceKind: "mcp",
            resourceId: "*",
            projectId: "project_one",
          },
        },
        {
          ...grant,
          id: "grant_linear",
          selector: {
            resourceKind: "mcp",
            resourceId: "toolset_two",
            projectId: "project_two",
          },
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    await waitFor(() =>
      expect(mocks.workloadList).toHaveBeenCalledWith(
        { gramProject: "project-two" },
        undefined,
        expect.anything(),
      ),
    );
  });

  // The generated workflow names the project the setup is opened in, and
  // its sign-in resolves that project's own issuer first, so that project is
  // checked even when the agent calls no server there.
  it("checks the project the workflow names without a server there", async () => {
    mocks.mcpServers.mockResolvedValue({ mcpServers: [] });
    await reachExistingGitHubRule({
      grants: [
        {
          ...WILDCARD,
          selector: {
            resourceKind: "mcp",
            resourceId: "*",
            projectId: "project_two",
          },
        },
      ],
    });
    await waitFor(() =>
      expect(mocks.workloadList).toHaveBeenCalledWith(
        { gramProject: "project-one" },
        undefined,
        expect.anything(),
      ),
    );
  });

  describe("its GKE workload", () => {
    const cluster =
      "https://container.googleapis.com/v1/projects/acme-prod/locations/us-central1/clusters/payments";
    const admission = {
      id: "admission_one",
      agentId: "agent_one",
      agentName: "Release Bot",
      issuer: cluster,
      issuerName: "GKE payments (acme-prod, us-central1)",
      matchKind: "exact",
      name: "",
      organizationId: "org_example",
      projectId: "",
      subject: "system:serviceaccount:default:my-workload",
      tags: [],
      wildcardActive: false,
      workloadIssuerId: "issuer_one",
      createdAt: new Date(),
      updatedAt: new Date(),
    };

    beforeEach(() => {
      mocks.platforms.mockReturnValue([gke]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_one",
          name: admission.issuerName,
          issuer: cluster,
          jwksUri: `${cluster}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      mocks.workloadAdmissions.mockReturnValue([admission]);
    });

    async function reachWorkloadStep() {
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
    }

    it("reads an unchanged workload back without writing", async () => {
      await reachWorkloadStep();
      expect(
        (screen.getByLabelText("Namespace") as HTMLInputElement).value,
      ).toBe("default");
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      expect(mocks.admitSubject).not.toHaveBeenCalled();
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    });

    // The stepper lets an existing agent's setup jump ahead, so an edited
    // rule can be left behind without pressing Save changes.
    it("does not call an edited rule set up until it is saved", async () => {
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Namespace"), {
        target: { value: "pr-review" },
      });
      fireEvent.click(screen.getByRole("button", { name: /^Check it worked/ }));
      await screen.findByRole("heading", { name: "Check it worked" });
      expect(
        screen.getByText(
          "Your changes to the sign-in rule are not saved. Go back to the “Your workload” step and save them.",
        ),
      ).toBeTruthy();
      expect(
        screen.getByRole("button", { name: "Done" }).hasAttribute("disabled"),
      ).toBe(true);
      expect(mocks.admitSubject).not.toHaveBeenCalled();
    });

    it("saves a changed service account by replacing the rule", async () => {
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Namespace"), {
        target: { value: "pr-review" },
      });
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      // The cluster is already trusted, so only the rule changes.
      expect(mocks.registerIssuer).not.toHaveBeenCalled();
      expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toEqual({
        admitWorkloadSubjectForm: {
          projectScoped: false,
          issuer: cluster,
          issuerId: "issuer_one",
          subject: "system:serviceaccount:pr-review:review-agent",
          matchKind: "exact",
          agentId: "agent_one",
          tags: [],
        },
      });
      // The new rule first, so the agent is never left without one.
      expect(mocks.admitSubject.mock.invocationCallOrder[0]!).toBeLessThan(
        mocks.withdrawSubject.mock.invocationCallOrder[0]!,
      );
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_one", gramProject: "project-one" },
      });
    });

    it("keeps a project's rule with that project", async () => {
      mocks.workloadAdmissions.mockReturnValue([
        { ...admission, projectId: "project_one" },
      ]);
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      // Pinned to the inherited organization issuer, so a project issuer
      // registered meanwhile is refused rather than silently used.
      expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toMatchObject({
        gramProject: "project-one",
        admitWorkloadSubjectForm: {
          projectScoped: true,
          issuerId: "issuer_one",
        },
      });
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_one", gramProject: "project-one" },
      });
    });

    it("trusts a new cluster and moves the rule to it", async () => {
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.change(screen.getByLabelText("Cluster name"), {
        target: { value: "review" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      const moved = cluster.replace(/payments$/, "review");
      expect(
        mocks.registerIssuer.mock.calls[0]?.[0]?.request
          ?.registerWorkloadIssuerForm?.issuer,
      ).toBe(moved);
      expect(
        mocks.admitSubject.mock.calls[0]?.[0]?.request
          ?.admitWorkloadSubjectForm,
      ).toMatchObject({
        issuer: moved,
        subject: admission.subject,
      });
    });

    async function moveToNewCluster() {
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your cluster" });
      fireEvent.change(screen.getByLabelText("Cluster name"), {
        target: { value: "review" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your workload" });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    }

    it("trusts a project rule's new cluster in that project", async () => {
      mocks.workloadAdmissions.mockReturnValue([
        { ...admission, projectId: "project_one" },
      ]);
      await moveToNewCluster();

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(mocks.registerIssuer.mock.calls[0]?.[0]?.request).toMatchObject({
        gramProject: "project-one",
        registerWorkloadIssuerForm: { projectScoped: true },
      });
      expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toMatchObject({
        gramProject: "project-one",
        admitWorkloadSubjectForm: {
          projectScoped: true,
          issuerId: "issuer_new",
        },
      });
    });

    it("withdraws a project rule's new cluster from that project when the rule is refused", async () => {
      mocks.workloadAdmissions.mockReturnValue([
        { ...admission, projectId: "project_one" },
      ]);
      mocks.admitSubject.mockRejectedValueOnce(new Error("refused"));
      await moveToNewCluster();

      await waitFor(() => expect(mocks.withdrawIssuer).toHaveBeenCalledOnce());
      expect(mocks.withdrawIssuer.mock.calls[0]?.[0]).toMatchObject({
        id: "issuer_new",
        gramProject: "project-one",
      });
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    });

    it("refuses another project's rule left from before switching projects", async () => {
      mocks.workloadAdmissions.mockReturnValue([
        { ...admission, projectId: "project_two" },
      ]);
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      expect(
        await screen.findByText(/belongs to another project/),
      ).toBeTruthy();
      expect(mocks.registerIssuer).not.toHaveBeenCalled();
      expect(mocks.admitSubject).not.toHaveBeenCalled();
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    });

    it.each([
      ["pending", /Still checking/],
      ["error", /Could not check/],
    ] as const)(
      "does not register a project rule's new cluster while the policy read is %s",
      async (read, message) => {
        mocks.workloadAdmissions.mockReturnValue([
          { ...admission, projectId: "project_one" },
        ]);
        mocks.setupPolicyRead = read;
        await moveToNewCluster();

        expect(await screen.findByText(message)).toBeTruthy();
        expect(mocks.registerIssuer).not.toHaveBeenCalled();
        expect(mocks.admitSubject).not.toHaveBeenCalled();
        expect(mocks.withdrawSubject).not.toHaveBeenCalled();
      },
    );

    it("keeps the replaced rule's label and tags", async () => {
      mocks.workloadAdmissions.mockReturnValue([
        { ...admission, name: "Billing pods", tags: ["prod"] },
      ]);
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledOnce());
      expect(
        mocks.admitSubject.mock.calls[0]?.[0]?.request
          ?.admitWorkloadSubjectForm,
      ).toMatchObject({ name: "Billing pods", tags: ["prod"] });
    });

    it("withdraws every superseded rule after a failed withdrawal and another change", async () => {
      mocks.admitSubject.mockImplementation(
        async ({
          request,
        }: {
          request: { admitWorkloadSubjectForm: Record<string, string> };
        }) => {
          const form = request.admitWorkloadSubjectForm;
          const id = `admission_${form["subject"]?.split(":").pop()}`;
          return {
            issuers: [],
            admissionId: id,
            workloadIssuerId: "issuer_one",
            admissions: [
              {
                ...admission,
                id,
                issuer: form["issuer"],
                subject: form["subject"],
                matchKind: form["matchKind"],
              },
            ],
          };
        },
      );
      mocks.withdrawSubject.mockRejectedValueOnce(new Error("boom"));
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "first-try" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await screen.findByText(/the old one could not be removed/);

      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() =>
        expect(mocks.withdrawSubject).toHaveBeenCalledTimes(3),
      );
      expect(mocks.admitSubject).toHaveBeenCalledTimes(2);
      // The original rule, retried, and the first replacement the second
      // change superseded: only the latest rule is left.
      expect(
        mocks.withdrawSubject.mock.calls.slice(1).map((call) => call[0]),
      ).toEqual([
        { request: { id: "admission_one", gramProject: "project-one" } },
        { request: { id: "admission_first-try", gramProject: "project-one" } },
      ]);
    });

    it("lets someone without workload permission read the rule but not change it", async () => {
      mocks.canFederate = false;
      await reachWorkloadStep();
      // Disabled through the fieldset around it. Browsers disable every
      // control inside; jsdom does not reflect that on the input itself.
      expect(
        screen.getByLabelText("Service account").closest("fieldset")?.disabled,
      ).toBe(true);
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      expect(mocks.admitSubject).not.toHaveBeenCalled();
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    });

    it("retries only the withdrawal when that alone failed", async () => {
      mocks.withdrawSubject.mockRejectedValueOnce(new Error("boom"));
      await reachWorkloadStep();
      fireEvent.change(screen.getByLabelText("Service account"), {
        target: { value: "review-agent" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await screen.findByText(/the old one could not be removed/);

      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() =>
        expect(mocks.withdrawSubject).toHaveBeenCalledTimes(2),
      );
      expect(mocks.admitSubject).toHaveBeenCalledOnce();
    });
  });
  describe("its GitHub Actions rule", () => {
    beforeEach(() => {
      mocks.platforms.mockReturnValue([githubActions]);
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_github",
          name: "GitHub Actions",
          issuer: githubActions.issuer.value,
          jwksUri: githubActions.jwksUri.value,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      mocks.workloadAdmissions.mockReturnValue([
        {
          id: "admission_pull_requests",
          agentId: "agent_one",
          agentName: "Release Bot",
          issuer: githubActions.issuer.value,
          issuerName: "GitHub Actions",
          matchKind: "exact",
          name: "",
          organizationId: "org_example",
          projectId: "",
          subject: "repo:acme/payments-api:pull_request",
          tags: [],
          wildcardActive: false,
          workloadIssuerId: "issuer_github",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ]);
    });

    it("reads a saved pull request rule back as its choice", async () => {
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Your repository" });

      expect(
        screen
          .getByRole("radio", { name: "Pull requests" })
          .getAttribute("aria-checked"),
      ).toBe("true");
      expect((screen.getByLabelText("Owner") as HTMLInputElement).value).toBe(
        "acme",
      );
      expect(
        (screen.getByLabelText("Repository") as HTMLInputElement).value,
      ).toBe("payments-api");
      expect(
        screen.getByText("repo:acme/payments-api:pull_request"),
      ).toBeTruthy();
      // Read back as it was saved, so there is nothing to write.
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
    });
  });
  describe("its Claude Tag or custom issuer", () => {
    // These issuers accept wildcard rules, so a saved wildcard is active.
    const base = {
      agentId: "agent_one",
      agentName: "Release Bot",
      name: "",
      organizationId: "org_example",
      projectId: "",
      tags: [],
      wildcardActive: true,
      createdAt: new Date(),
      updatedAt: new Date(),
    };

    function trust(id: string, issuer: string) {
      mocks.workloadIssuers.mockReturnValue([
        {
          id,
          name: "Trusted platform",
          issuer,
          jwksUri: `${issuer}/jwks`,
          organizationId: "org_example",
          projectId: "",
        },
      ]);
    }

    it("replaces a Claude Tag rule when the organization changes", async () => {
      mocks.platforms.mockReturnValue([platform]);
      trust("issuer_tag", "https://issuer.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_tag",
          issuer: "https://issuer.example",
          issuerName: "Claude Tag",
          matchKind: "wildcard",
          subject: "spiffe://example/org/org-123/agent/*",
          workloadIssuerId: "issuer_tag",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Anthropic organization" });
      const field = screen.getByLabelText(
        "Anthropic organization ID",
      ) as HTMLInputElement;
      expect(field.value).toBe("org-123");
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();

      fireEvent.change(field, { target: { value: "org-456" } });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(
        mocks.admitSubject.mock.calls[0]?.[0]?.request
          ?.admitWorkloadSubjectForm,
      ).toMatchObject({
        issuer: "https://issuer.example",
        subject: "spiffe://example/org/org-456/agent/*",
        matchKind: "wildcard",
        agentId: "agent_one",
      });
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_tag", gramProject: "project-one" },
      });
    });

    it("shows a collection-blocked editor the rule without offering to save it", async () => {
      // Every scope probe passes; only the organization's workload
      // collection is blocked, which is what the server checks a save against.
      mocks.workloadCollectionBlocked = true;
      mocks.platforms.mockReturnValue([platform]);
      trust("issuer_tag", "https://issuer.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_tag",
          issuer: "https://issuer.example",
          issuerName: "Claude Tag",
          matchKind: "wildcard",
          subject: "spiffe://example/org/org-123/agent/*",
          workloadIssuerId: "issuer_tag",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Anthropic organization" });
      // The rule is shown, not offered to be saved.
      const field = screen.getByLabelText("Anthropic organization ID");
      expect(field.closest("fieldset")?.disabled).toBe(true);
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
    });

    describe("a rule saved before the organization ID needed org_", () => {
      const legacy = "00000000-0000-4000-8000-000000000000";
      const message =
        "An organization ID starts with org_. Copy Tenant ID for tokens.";

      beforeEach(() => {
        mocks.platforms.mockReturnValue([
          {
            ...platform,
            variables: [
              {
                ...platform.variables[0],
                pattern: "org_[A-Za-z0-9_-]+",
                patternMessage: message,
              },
            ],
          },
        ]);
        trust("issuer_tag", "https://issuer.example");
        mocks.workloadAdmissions.mockReturnValue([
          {
            ...base,
            id: "admission_tag",
            issuer: "https://issuer.example",
            issuerName: "Claude Tag",
            matchKind: "wildcard",
            subject: `spiffe://example/org/${legacy}/agent/*`,
            workloadIssuerId: "issuer_tag",
          },
        ]);
      });

      async function openRule(over: { catalogArrivesLater?: boolean } = {}) {
        if (over.catalogArrivesLater) mocks.platformsStatus = "pending";
        editing();
        if (over.catalogArrivesLater) {
          // The admission is already there on the first render; the catalog
          // lands on a later one, without the wizard remounting.
          await screen.findByRole("button", { name: /Agent sign-in/ });
          mocks.platformsStatus = "success";
        }
        fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
        fireEvent.click(
          await screen.findByRole("button", { name: "Continue" }),
        );
        await screen.findByRole("heading", { name: "Anthropic organization" });
        return screen.getByLabelText(
          "Anthropic organization ID",
        ) as HTMLInputElement;
      }

      it("shows the saved value and blocks saving until it is replaced", async () => {
        const field = await openRule();
        expect(field.value).toBe(legacy);
        expect(field.getAttribute("aria-invalid")).toBe("true");
        expect(screen.getByRole("alert").textContent).toBe(message);
        const save = screen.getByRole("button", {
          name: "Save changes",
        }) as HTMLButtonElement;
        expect(save.disabled).toBe(true);
        fireEvent.click(save);
        expect(mocks.admitSubject).not.toHaveBeenCalled();

        fireEvent.change(field, { target: { value: "org_abc-123" } });
        expect(screen.queryByRole("alert")).toBeNull();
        expect(save.disabled).toBe(false);
        fireEvent.click(save);

        await waitFor(() =>
          expect(mocks.withdrawSubject).toHaveBeenCalledOnce(),
        );
        expect(
          mocks.admitSubject.mock.calls[0]?.[0]?.request
            ?.admitWorkloadSubjectForm,
        ).toMatchObject({
          subject: "spiffe://example/org/org_abc-123/agent/*",
          matchKind: "wildcard",
          agentId: "agent_one",
        });
        expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
          request: { gramProject: "project-one", id: "admission_tag" },
        });
      });

      it("shows the saved value when the catalog arrives after the rule", async () => {
        const field = await openRule({ catalogArrivesLater: true });
        expect(field.value).toBe(legacy);
        expect(screen.getByRole("alert").textContent).toBe(message);
        const save = screen.getByRole("button", {
          name: "Save changes",
        }) as HTMLButtonElement;
        expect(save.disabled).toBe(true);

        fireEvent.change(field, { target: { value: "org_abc-123" } });
        expect(screen.queryByRole("alert")).toBeNull();
        expect(save.disabled).toBe(false);
      });

      it("shows the saved value to a reader when the catalog arrives after the rule", async () => {
        mocks.canFederate = false;
        const field = await openRule({ catalogArrivesLater: true });
        expect(field.value).toBe(legacy);
        expect(field.closest("fieldset")?.disabled).toBe(true);
        expect(screen.getByRole("alert").textContent).toBe(message);
        expect(
          screen.queryByRole("button", { name: "Save changes" }),
        ).toBeNull();
      });

      // The saved rule admits nothing and the form cannot read it back, so
      // a reader stops at it rather than reading on to a workflow that may
      // never sign in.
      it("shows the saved value to someone who can only read it", async () => {
        mocks.canFederate = false;
        const field = await openRule();
        expect(field.value).toBe(legacy);
        expect(field.closest("fieldset")?.disabled).toBe(true);
        expect(screen.getByRole("alert").textContent).toBe(message);
        expect(
          screen.queryByRole("button", { name: "Save changes" }),
        ).toBeNull();
        expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
        expect(
          screen.getByText(/Ask someone who can manage workload identities/),
        ).toBeTruthy();
        fireEvent.click(screen.getByRole("button", { name: "Done" }));
        expect(mocks.admitSubject).not.toHaveBeenCalled();
        expect(mocks.withdrawSubject).not.toHaveBeenCalled();
      });
    });

    // An issuer registered through the custom flow stays editable there when
    // the catalog later lists its platform but does not offer it yet.
    it("edits a rule under a platform not offered yet as a custom issuer's", async () => {
      mocks.platforms.mockReturnValue([{ ...platform, enabled: false }]);
      trust("issuer_tag", "https://issuer.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_tag",
          issuer: "https://issuer.example",
          issuerName: "Trusted platform",
          matchKind: "exact",
          subject: "spiffe://example/org/org-123/agent/one",
          workloadIssuerId: "issuer_tag",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      expect((screen.getByLabelText("Subject") as HTMLInputElement).value).toBe(
        "spiffe://example/org/org-123/agent/one",
      );
    });

    it("warns when a custom GitHub rule matches any repository without blocking saving", async () => {
      const issuer = "https://token.actions.githubusercontent.com";
      trust("issuer_github", issuer);
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_github",
          issuer,
          issuerName: "Trusted platform",
          matchKind: "wildcard",
          subject: "repo*",
          workloadIssuerId: "issuer_github",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      const subject = await screen.findByLabelText("Subject");
      const warning = "This rule can trust any GitHub repository";
      expect(screen.getByText(warning)).toBeTruthy();

      fireEvent.change(subject, { target: { value: "repo:" } });
      expect(screen.getByText(warning)).toBeTruthy();
      const save = screen.getByRole<HTMLButtonElement>("button", {
        name: "Save changes",
      });
      expect(save.disabled).toBe(false);

      fireEvent.change(subject, { target: { value: "repo:my-org/my-repo:" } });
      expect(screen.queryByText(warning)).toBeNull();
      expect(save.disabled).toBe(false);
    });

    it("keeps a custom rule with its project under an organization issuer", async () => {
      trust("issuer_custom", "https://idp.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_custom",
          issuer: "https://idp.example",
          issuerName: "Trusted platform",
          matchKind: "exact",
          subject: "workload-a",
          projectId: "project_one",
          workloadIssuerId: "issuer_custom",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      fireEvent.change(screen.getByLabelText("Subject"), {
        target: { value: "workload-b" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toMatchObject({
        gramProject: "project-one",
        admitWorkloadSubjectForm: {
          projectScoped: true,
          subject: "workload-b",
        },
      });
    });

    // Claude Tag's setup only makes wildcard rules, so it cannot narrow an
    // inert one: the note says so rather than asking for what it cannot do.
    it("says a Claude Tag setup cannot save a replacement for an inert rule", async () => {
      mocks.platforms.mockReturnValue([platform]);
      trust("issuer_tag", "https://issuer.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          wildcardActive: false,
          id: "admission_tag",
          issuer: "https://issuer.example",
          issuerName: "Claude Tag",
          matchKind: "wildcard",
          subject: "spiffe://example/org/org-123/agent/*",
          workloadIssuerId: "issuer_tag",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Anthropic organization" });
      fireEvent.change(screen.getByLabelText("Anthropic organization ID"), {
        target: { value: "org-456" },
      });
      expect(
        (
          screen.getByRole("button", {
            name: "Save changes",
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(true);
      expect(screen.queryByText(/Narrow the rule to save it/)).toBeNull();
      expect(
        screen.getByText(
          "Speakeasy no longer accepts wildcard rules from Claude Tag, and this setup only makes wildcard rules, so it cannot save a replacement.",
        ),
      ).toBeTruthy();
    });

    // Whether a wildcard is refused is the destination issuer's to say, not
    // the inert rule's being replaced.
    it("lets an inert custom rule be replaced by a wildcard under another issuer", async () => {
      mocks.workloadIssuers.mockReturnValue([
        {
          id: "issuer_old",
          name: "Old platform",
          issuer: "https://old.example",
          jwksUri: "https://old.example/jwks",
          organizationId: "org_example",
          projectId: "",
        },
        {
          id: "issuer_new",
          name: "New platform",
          issuer: "https://new.example",
          jwksUri: "https://new.example/jwks",
          organizationId: "org_example",
          projectId: "",
        },
      ]);
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          wildcardActive: false,
          id: "admission_old",
          issuer: "https://old.example",
          issuerName: "Old platform",
          matchKind: "wildcard",
          subject: "workloads/billing/*",
          workloadIssuerId: "issuer_old",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.change(screen.getByLabelText("Workload issuer"), {
        target: { value: "issuer_new" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      fireEvent.change(screen.getByLabelText("Subject"), {
        target: { value: "workloads/review/" },
      });
      expect(
        (
          screen.getByRole("button", {
            name: "Save changes",
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false);
    });

    it("saves a custom rule moved to another issuer sharing its URL", async () => {
      mocks.workloadIssuers.mockReturnValue(
        [
          // One URL once folded, but tokens reach only the second as
          // stored, so the server does not count the two as ambiguous.
          ["issuer_first", "First", "https://IDP.example"],
          ["issuer_second", "Second", "https://idp.example/"],
        ].map(([id, name, issuer]) => ({
          id,
          name,
          issuer,
          jwksUri: "https://idp.example/jwks",
          organizationId: "org_example",
          projectId: "",
        })),
      );
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_custom",
          issuer: "https://IDP.example",
          issuerName: "First",
          matchKind: "exact",
          subject: "workload-a",
          workloadIssuerId: "issuer_first",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.change(screen.getByLabelText("Workload issuer"), {
        target: { value: "issuer_second" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledOnce());
      expect(
        mocks.admitSubject.mock.calls[0]?.[0]?.request
          ?.admitWorkloadSubjectForm,
      ).toMatchObject({ issuerId: "issuer_second", subject: "workload-a" });
    });

    it.each([
      {
        move: "an organization-wide rule to a project's issuer",
        ruleProject: "",
        ruleIssuer: "issuer_org",
        pick: "issuer_project",
        refusal: /needs an organization issuer/,
      },
      {
        move: "a project rule to an organization issuer its project overrides",
        ruleProject: "project_one",
        ruleIssuer: "issuer_project",
        pick: "issuer_org",
        refusal: /takes precedence over/,
      },
    ])(
      "refuses to move $move before writing anything",
      async ({ ruleProject, ruleIssuer, pick, refusal }) => {
        mocks.workloadIssuers.mockReturnValue(
          [
            ["issuer_org", "Organization IdP", ""],
            ["issuer_project", "Project IdP", "project_one"],
          ].map(([id, name, projectId]) => ({
            id,
            name,
            issuer: "https://idp.example",
            jwksUri: "https://idp.example/jwks",
            organizationId: "org_example",
            projectId,
          })),
        );
        mocks.workloadAdmissions.mockReturnValue([
          {
            ...base,
            id: "admission_custom",
            issuer: "https://idp.example",
            issuerName: "IdP",
            matchKind: "exact",
            subject: "workload-a",
            projectId: ruleProject,
            workloadIssuerId: ruleIssuer,
          },
        ]);
        editing();
        fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
        fireEvent.click(
          await screen.findByRole("button", { name: "Continue" }),
        );
        await screen.findByRole("heading", { name: "Identity provider" });
        fireEvent.change(screen.getByLabelText("Workload issuer"), {
          target: { value: pick },
        });
        fireEvent.click(screen.getByRole("button", { name: "Continue" }));
        await screen.findByRole("heading", { name: "Which workloads" });
        fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

        expect((await screen.findAllByText(refusal)).length).toBeGreaterThan(0);
        expect(mocks.admitSubject).not.toHaveBeenCalled();
        expect(mocks.withdrawSubject).not.toHaveBeenCalled();
      },
    );

    it("points a custom issuer that takes exact rules only to This subject only", async () => {
      trust("issuer_custom", "https://idp.example");
      mocks.workloadIssuers.mockReturnValue(
        mocks.workloadIssuers().map((issuer: object) => ({
          ...issuer,
          allowWildcardAdmission: false,
        })),
      );
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_custom",
          issuer: "https://idp.example",
          issuerName: "Trusted platform",
          matchKind: "wildcard",
          subject: "workloads/billing/*",
          workloadIssuerId: "issuer_custom",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      fireEvent.change(screen.getByLabelText("Subject"), {
        target: { value: "workloads/review/" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
      expect(
        (await screen.findAllByText(/Choose "This subject only" instead/))
          .length,
      ).toBeGreaterThan(0);
      expect(mocks.admitSubject).not.toHaveBeenCalled();
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    });

    it("fills in a custom issuer's rule and replaces it when changed", async () => {
      trust("issuer_custom", "https://idp.example");
      mocks.workloadAdmissions.mockReturnValue([
        {
          ...base,
          id: "admission_custom",
          issuer: "https://idp.example",
          issuerName: "Trusted platform",
          matchKind: "wildcard",
          subject: "workloads/billing/*",
          workloadIssuerId: "issuer_custom",
        },
      ]);
      editing();
      fireEvent.click(screen.getByRole("button", { name: /Agent sign-in/ }));
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Identity provider" });
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "Which workloads" });
      const field = screen.getByLabelText("Subject") as HTMLInputElement;
      // The stem as typed: the `*` belongs to the match kind.
      expect(field.value).toBe("workloads/billing/");
      // Unchanged, so the step is read and passed, not saved.
      expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();

      fireEvent.change(field, { target: { value: "workloads/review/" } });
      fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

      await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
      expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toMatchObject({
        gramProject: "project-one",
        admitWorkloadSubjectForm: {
          projectScoped: false,
          issuer: "https://idp.example",
          subject: "workloads/review/*",
          matchKind: "wildcard",
          agentId: "agent_one",
        },
      });
      expect(mocks.withdrawSubject.mock.calls[0]?.[0]).toEqual({
        request: { id: "admission_custom", gramProject: "project-one" },
      });
    });
  });
});

// The agent page's MCP sign-in tab: the servers and their sign-in, changed in
// place rather than by walking the setup wizard again.
describe("The MCP sign-in tab", () => {
  const agent = {
    id: "agent_one",
    name: "Release Bot",
    lifecycle: "active",
    projectId: "project_one",
    permissions: { write: true, authorize: true },
  } as never;

  const grants = [
    {
      id: "grant_one",
      effect: "allow",
      scope: "mcp:connect",
      selector: {
        resourceKind: "mcp",
        resourceId: "toolset_one",
        projectId: "project_one",
      },
      createdAt: new Date(),
      updatedAt: new Date(),
    },
    {
      id: "grant_auth",
      effect: "allow",
      scope: "mcp:auth",
      selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
      createdAt: new Date(),
      updatedAt: new Date(),
    },
  ] as never;

  function tab() {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const onDone = vi.fn();
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {/* The address under each server has a copy button with a tooltip. */}
          <TooltipProvider>
            <CredentialsWizard
              agent={agent}
              section
              grants={grants}
              onDone={(id) => {
                onDone(id);
              }}
            />
          </TooltipProvider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    return { onDone };
  }

  // Enabled once the stored servers are read into the selection.
  async function openPicker() {
    const change = await screen.findByRole("button", {
      name: "Add servers",
    });
    await waitFor(() =>
      expect((change as HTMLButtonElement).disabled).toBe(false),
    );
    fireEvent.click(change);
  }

  it("opens on the servers' sign-in, with no setup steps around it", async () => {
    tab();
    expect(
      await screen.findByRole("button", { name: "Add servers" }),
    ).toBeTruthy();
    // Each change saves as it is made, so there is nothing to press.
    expect(screen.queryByRole("button", { name: /Save/ })).toBeNull();
    // Nothing of setting the agent up: no name, no stepper, no summary.
    expect(screen.queryByLabelText("Name")).toBeNull();
    expect(screen.queryByText(/Step \d of/i)).toBeNull();
    // The tab already says what it is, so the step's own heading is gone,
    // and the diagram marks the tab rather than a step.
    expect(screen.queryByRole("heading", { name: "MCP sign-in" })).toBeNull();
    expect(screen.getAllByText("This tab").length).toBeGreaterThan(0);
    expect(screen.queryByText("This step")).toBeNull();
  });

  it("opens on the sign-in view, with the picker closed", async () => {
    tab();
    await screen.findByRole("button", { name: "Add servers" });
    expect(screen.queryByRole("heading", { name: "MCP Selection" })).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("saves the servers on Continue, back on their sign-in", async () => {
    const { onDone } = tab();
    await openPicker();
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(
      mocks.deleteGrant.mock.calls[0]?.[0]?.request?.deleteAgentPolicyGrantForm
        ?.grantId,
    ).toBe("grant_one");
    expect(mocks.renameAgent).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Add servers" })).toBeTruthy();
  });

  it("drops a change abandoned with Cancel", async () => {
    const { onDone } = tab();
    await openPicker();
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await screen.findByRole("button", { name: "Add servers" });

    await openPicker();
    expect(
      (
        (await screen.findByRole("checkbox", {
          name: "GitHub",
        })) as HTMLInputElement
      ).getAttribute("aria-checked") ?? "",
    ).not.toBe("false");
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.deleteGrant).not.toHaveBeenCalled();
  });

  it("saves as soon as a server is removed from the list", async () => {
    const { onDone } = tab();
    fireEvent.click(
      await screen.findByRole("button", { name: "Remove GitHub" }),
    );
    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(
      mocks.deleteGrant.mock.calls[0]?.[0]?.request?.deleteAgentPolicyGrantForm
        ?.grantId,
    ).toBe("grant_one");
  });
  // A key's credential on a server is fixed when the server is added to it,
  // so the tab asks on the server's row before the keys are extended.
  it("asks how the keys sign in to an added server on its row, then extends them", async () => {
    const remote = {
      id: "server_remote",
      name: "Tracker",
      slug: "tracker",
      platformEndpointSlug: "tracker",
      projectId: "project_one",
      remoteMcpServerId: "remote_tracker",
      visibility: "private",
      networkAccessMode: "dual",
      createdAt: new Date(),
      updatedAt: new Date(),
    };
    mocks.mcpServers.mockResolvedValue({ mcpServers: [remote] });
    mocks.choices = [
      { id: "token_a", name: "Team token", clientType: "static_credential" },
      { id: "token_b", name: "Ops token", clientType: "static_credential" },
    ];
    const { onDone } = tab();
    await openPicker();
    fireEvent.click(await screen.findByRole("checkbox", { name: "Tracker" }));
    expect(
      screen.queryByRole("combobox", { name: /Credential the key uses/ }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
    expect(mocks.extendAgentKeys).not.toHaveBeenCalled();
    // The question sits inside the server's row, which opens to answer it.
    fireEvent.click(await screen.findByRole("button", { name: /^Tracker/ }));
    fireEvent.click(
      await screen.findByRole("combobox", {
        name: "Credential the key uses on Tracker",
      }),
    );
    fireEvent.click(screen.getByRole("option", { name: /Ops token/ }));

    await waitFor(() => expect(mocks.extendAgentKeys).toHaveBeenCalledTimes(1));
    expect(
      mocks.extendAgentKeys.mock.calls[0]?.[0]?.extendAgentKeysForm
        ?.authClientChoices,
    ).toEqual([{ mcpServerId: "server_remote", authClientId: "token_b" }]);
  });
});

describe("Servers that sign in as a person", () => {
  const linear = {
    id: "server_linear",
    name: "Linear",
    slug: "linear",
    platformEndpointSlug: "linear",
    projectId: "project_one",
    remoteMcpServerId: "remote_linear",
    userSessionIssuerId: "issuer_linear",
    visibility: "private",
    networkAccessMode: "dual",
    createdAt: new Date(),
    updatedAt: new Date(),
  };
  const mine = {
    id: "session_mine",
    remoteSessionClientId: "client_linear",
    userSessionIssuerId: "issuer_linear",
    subjectUrn: "user:user_owner",
    upstreamEmail: "owner@upstream.test",
    accessExpiresAt: new Date(Date.now() + 3_600_000),
    hasRefreshToken: true,
    scopes: [],
    createdAt: new Date(),
    updatedAt: new Date(),
  };

  async function reachServers() {
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP Selection" });
    await screen.findByRole("checkbox", { name: "Linear" });
  }

  beforeEach(() => {
    mocks.mcpServers.mockResolvedValue({ mcpServers: [linear] });
    mocks.sessionClients.mockResolvedValue([
      { id: "client_linear", credentialOwner: "subject" },
    ]);
    mocks.listDelegableGrants.mockResolvedValue([
      {
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "server_linear",
          projectId: "project_one",
        },
      },
    ]);
  });

  it("uses the creator's own connection, says when it ends, and attaches it before the key", async () => {
    mocks.sessions.mockResolvedValue([mine]);
    await reachServers();

    expect(screen.queryByText(/owner@upstream.test/)).toBeNull();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP sign-in" });
    expect(
      (await screen.findAllByText(/Your connection|Uses your connection/))
        .length,
    ).toBeGreaterThan(0);
    // Read as the creator, before the agent exists.
    expect(mocks.sessions).toHaveBeenCalledWith(
      expect.objectContaining({
        gramProject: "project-one",
        subjectUrn: "user:user_owner",
      }),
    );
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants,
    ).toEqual([
      {
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "server_linear",
          projectId: "project_one",
        },
      },
      {
        effect: "allow",
        scope: "mcp:auth",
        selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
      },
    ]);
    expect(mocks.sessionClients).not.toHaveBeenCalled();
    expect(mocks.sessions).toHaveBeenCalledWith(
      expect.objectContaining({
        gramProject: "project-one",
        principalId: "agent_new",
        userSessionIssuerId: "issuer_linear",
      }),
    );
    expect(mocks.attach).toHaveBeenCalledWith(
      {
        gramProject: "project-one",
        attachBindingRequestBody: {
          principalId: "agent_new",
          userSessionIssuerId: "issuer_linear",
          remoteSessionId: "session_mine",
        },
      },
      undefined,
      expect.anything(),
    );
    expect(mocks.attach.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.createKey.mock.invocationCallOrder[0]!,
    );
  });

  it("attaches a personal connection before admitting a workload identity", async () => {
    mocks.sessions.mockResolvedValue([mine]);
    mocks.platforms.mockReturnValue([gke]);
    // Linear signs in through a shared provider, so a workload can be given
    // a token it accepts.
    mocks.tokenEndpoints.mockReturnValue([
      {
        userSessionIssuerId: "issuer_linear",
        userSessionIssuerSlug: "linear",
        projectId: "",
        projectName: "",
        issuer: "https://app.example.test/oauth/usi/issuer_linear",
        tokenEndpoint: "https://app.example.test/oauth/usi/issuer_linear/token",
        mcpHost: "app.example.test",
      },
    ]);
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("radio", { name: /GKE/ }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your cluster" });
    for (const [label, value] of [
      ["Project ID", "example-project"],
      ["Location", "us-central1"],
      ["Cluster name", "example-cluster"],
    ] as const) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your workload" });
    fireEvent.change(screen.getByLabelText("Namespace"), {
      target: { value: "example" },
    });
    fireEvent.change(screen.getByLabelText("Service account"), {
      target: { value: "worker" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Connect GKE" }));
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledOnce());
    expect(mocks.attach).toHaveBeenCalledWith(
      expect.objectContaining({
        attachBindingRequestBody: {
          principalId: "agent_new",
          userSessionIssuerId: "issuer_linear",
          remoteSessionId: "session_mine",
        },
      }),
      undefined,
      expect.anything(),
    );
    expect(mocks.attach.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.admitSubject.mock.invocationCallOrder[0]!,
    );
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("withholds a personal server when its policy grant is refused", async () => {
    mocks.sessions.mockResolvedValue([mine]);
    mocks.checkPolicyGrants.mockImplementation(
      answerChecks({ server_linear: "caller" }),
    );
    await reachServers();

    expect(
      await screen.findByText(
        "You cannot reach this server, so this agent cannot either.",
      ),
    ).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "Linear" })).toHaveProperty(
      "disabled",
      true,
    );
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it.each(["missing", "expired"])(
    "allows selecting a %s connection and resolves it on authentication",
    async (state) => {
      if (state === "expired")
        mocks.sessions.mockResolvedValue([
          { ...mine, hasRefreshToken: false, accessExpiresAt: new Date(0) },
        ]);
      await reachServers();
      const server = screen.getByRole("checkbox", { name: "Linear" });
      await waitFor(() => expect(server.hasAttribute("disabled")).toBe(false));
      fireEvent.click(server);
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await screen.findByRole("heading", { name: "MCP sign-in" });
      const next = screen.getByRole("button", { name: "Continue" });
      await waitFor(() => expect(next.hasAttribute("disabled")).toBe(true));
      fireEvent.click(next);
      expect(mocks.createAgent).not.toHaveBeenCalled();
      expect(mocks.createKey).not.toHaveBeenCalled();
      const popup = {
        location: { href: "" },
        closed: false,
        opener: window as Window | null,
        focus: vi.fn(),
      };
      const open = vi
        .spyOn(window, "open")
        .mockReturnValue(popup as unknown as Window);
      // Rows start closed: open Linear's to reach its connection.
      fireEvent.click(
        screen.getByRole("button", {
          name: /Linear.*(?:Expired|Requires connection)/,
        }),
      );
      fireEvent.click(
        await screen.findByRole("button", {
          name: state === "expired" ? "Reauthenticate" : "Connect account",
        }),
      );
      expect(open).toHaveBeenCalled();
      const reads = mocks.sessions.mock.calls.length;
      mocks.sessions.mockResolvedValue([mine]);
      popup.closed = true;
      fireEvent(window, new Event("focus"));
      await waitFor(() =>
        expect(mocks.sessions.mock.calls.length).toBeGreaterThan(reads),
      );
      await waitFor(() => expect(next.hasAttribute("disabled")).toBe(false));
      fireEvent.click(next);
      fireEvent.click(
        await screen.findByRole("button", { name: "Create agent" }),
      );
      await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
      expect(mocks.attach).toHaveBeenCalledWith(
        expect.objectContaining({
          attachBindingRequestBody: expect.objectContaining({
            remoteSessionId: mine.id,
          }),
        }),
        undefined,
        expect.anything(),
      );
      open.mockRestore();
    },
  );

  it("treats a server whose own auth is a shared credential as shared, whatever its issuer lists", async () => {
    // The issuer is shared across the organization: its personal sign-in
    // belongs to another server, not this one.
    mocks.serverAuth.mockResolvedValue({
      status: "configured",
      clients: [
        { id: "auth_token", clientType: "static_credential", enabled: true },
      ],
    });
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP sign-in" });
    expect(
      await screen.findByRole("button", { name: /Linear.*Shared credential/ }),
    ).toBeTruthy();
    expect(screen.queryByText("Requires connection")).toBeNull();
    // The summary does not claim an assigned connection for it either.
    expect(
      screen.queryByText("all tools, using an assigned connection"),
    ).toBeNull();
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );
    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(mocks.serverAuth).toHaveBeenCalledWith(
      { mcpServerId: "server_linear" },
      undefined,
      expect.anything(),
    );
    expect(mocks.attach).not.toHaveBeenCalled();
  });

  it("attaches only the caller session matching the server's typed offer", async () => {
    // The organization-wide issuer also lists another server's sign-in,
    // which the creator happens to have connected.
    mocks.sessionClients.mockResolvedValue([
      { id: "client_linear", credentialOwner: "subject" },
      { id: "client_other", credentialOwner: "subject" },
    ]);
    mocks.sessions.mockResolvedValue([
      mine,
      { ...mine, id: "session_other", remoteSessionClientId: "client_other" },
    ]);
    mocks.serverAuth.mockResolvedValue({
      status: "configured",
      clients: [
        {
          id: "auth_linear",
          clientType: "remote_session",
          enabled: true,
          personal: true,
          remoteSessionClientId: "client_linear",
        },
      ],
    });
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(mocks.attach).toHaveBeenCalledTimes(1);
    expect(mocks.attach).toHaveBeenCalledWith(
      expect.objectContaining({
        attachBindingRequestBody: expect.objectContaining({
          remoteSessionId: "session_mine",
        }),
      }),
      undefined,
      expect.anything(),
    );
  });

  it("asks only for the sign-ins the runtime requires of a server on a shared issuer", async () => {
    // Without enforcement the issuer lists another server's registration
    // too, which the creator never connected. The runtime requires only
    // Linear's own, so Linear is ready and only its connection is attached.
    mocks.sessionClients.mockResolvedValue([
      { id: "client_linear", credentialOwner: "subject" },
      { id: "client_other", credentialOwner: "subject" },
    ]);
    mocks.requiredClientIds = { server_linear: ["client_linear"] };
    mocks.sessions.mockResolvedValue([
      { ...mine, remoteSessionClientId: "client_linear" },
    ]);
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("button", { name: /Linear.*Your connection/ });
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    await waitFor(() => expect(mocks.createKey).toHaveBeenCalledTimes(1));
    expect(mocks.attach).toHaveBeenCalledTimes(1);
  });

  describe("on an existing agent's MCP sign-in tab", () => {
    const agent = {
      id: "agent_one",
      name: "Release Bot",
      lifecycle: "active",
      projectId: "project_one",
      permissions: { write: true, authorize: true },
    } as never;
    const grants = [
      {
        id: "grant_linear",
        effect: "allow",
        scope: "mcp:connect",
        selector: {
          resourceKind: "mcp",
          resourceId: "server_linear",
          projectId: "project_one",
        },
        createdAt: new Date(),
        updatedAt: new Date(),
      },
      {
        id: "grant_auth",
        effect: "allow",
        scope: "mcp:auth",
        selector: { resourceKind: "mcp_auth_client", resourceId: "*" },
        createdAt: new Date(),
        updatedAt: new Date(),
      },
    ] as never;

    function tab() {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false } },
      });
      const onDone = vi.fn();
      render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            {/* The address under each server has a copy button with a tooltip. */}
            <TooltipProvider>
              <CredentialsWizard
                agent={agent}
                section
                grants={grants}
                onDone={(id) => {
                  onDone(id);
                }}
              />
            </TooltipProvider>
          </QueryClientProvider>
        </MemoryRouter>,
      );
      return { onDone };
    }

    it("never shows the editor's connection as the agent's, and assigns it only when asked", async () => {
      mocks.sessions.mockResolvedValue([mine]);
      const { onDone } = tab();
      const row = await screen.findByRole("button", {
        name: /Linear.*Requires connection/,
      });
      expect(screen.queryByText("Your connection")).toBeNull();

      // Another change on the tab saves without assigning any connection.
      const change = screen.getByRole("button", { name: "Add servers" });
      await waitFor(() =>
        expect((change as HTMLButtonElement).disabled).toBe(false),
      );
      fireEvent.click(change);
      fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
      await waitFor(() => expect(onDone).toHaveBeenCalledWith("agent_one"));
      expect(mocks.attach).not.toHaveBeenCalled();

      fireEvent.click(row);
      fireEvent.click(
        await screen.findByRole("button", { name: "Use your connection" }),
      );
      await waitFor(() => expect(mocks.attach).toHaveBeenCalledTimes(1));
      expect(mocks.attach).toHaveBeenCalledWith(
        {
          gramProject: "project-one",
          attachBindingRequestBody: {
            principalId: "agent_one",
            userSessionIssuerId: "issuer_linear",
            remoteSessionId: "session_mine",
          },
        },
        undefined,
        expect.anything(),
      );
    });

    it("puts the editor's connection in place of another member's only when asked", async () => {
      const theirs = {
        ...mine,
        id: "session_theirs",
        subjectUrn: "user:another_member",
        subjectDisplayName: "Another Member",
        upstreamEmail: "another@upstream.test",
      };
      mocks.sessions.mockResolvedValue([mine]);
      mocks.bindings.mockResolvedValue([
        {
          id: "binding_theirs",
          principalId: "agent_one",
          remoteSessionClientId: "client_linear",
          remoteSessionId: "session_theirs",
          userSessionIssuerId: "issuer_linear",
          remoteSession: theirs,
        },
      ]);
      mocks.detach.mockResolvedValue({});
      tab();
      fireEvent.click(
        await screen.findByRole("button", {
          name: /Linear.*Another Member's connection/,
        }),
      );
      fireEvent.click(
        await screen.findByRole("button", {
          name: "Use your connection instead",
        }),
      );
      await waitFor(() => expect(mocks.attach).toHaveBeenCalledTimes(1));
      expect(mocks.detach.mock.calls[0]?.[0]).toMatchObject({
        detachBindingRequestBody: {
          principalId: "agent_one",
          userSessionIssuerId: "issuer_linear",
          id: "binding_theirs",
        },
      });
      expect(mocks.attach.mock.calls[0]?.[0]).toMatchObject({
        attachBindingRequestBody: { remoteSessionId: "session_mine" },
      });
      expect(mocks.detach.mock.invocationCallOrder[0]).toBeLessThan(
        mocks.attach.mock.invocationCallOrder[0]!,
      );
    });
  });

  it("keeps Continue locked when a server's auth cannot be read", async () => {
    mocks.sessions.mockResolvedValue([mine]);
    mocks.serverAuth.mockRejectedValue(new Error("network down"));
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP sign-in" });
    expect(
      await screen.findByRole("button", {
        name: /Linear.*Could not check connection/,
      }),
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it("removes a selected server from authentication without backtracking", async () => {
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP sign-in" });
    fireEvent.click(screen.getByRole("button", { name: "Remove Linear" }));
    expect(screen.getByRole("heading", { name: "MCP sign-in" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Remove Linear" })).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).hasAttribute("disabled"),
    ).toBe(true);
    expect(mocks.createAgent).not.toHaveBeenCalled();
  });

  it("allows All servers through authentication while naming missing connections", async () => {
    await reachServers();
    fireEvent.click(await enabledAllServers());
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "MCP sign-in" });
    expect(
      (await screen.findByText(/No usable connection available for/))
        .textContent,
    ).toContain("Linear");
    await continueFromAuthentication();
    expect(
      await screen.findByRole("button", { name: "Create agent" }),
    ).toBeTruthy();
  });

  it("names the step that failed when the connection cannot be attached", async () => {
    mocks.sessions.mockResolvedValue([mine]);
    mocks.attach.mockRejectedValue(new Error("attachment refused"));
    await reachServers();
    fireEvent.click(screen.getByRole("checkbox", { name: "Linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("button", { name: "Create agent" }),
    );

    expect((await screen.findByRole("alert")).textContent).toBe(
      "The agent was created, but it could not use your connection. attachment refused",
    );
    expect(mocks.createKey).not.toHaveBeenCalled();
  });
});

const githubActions = {
  key: "github-actions",
  displayName: "GitHub Actions",
  description: "Jobs in one repository.",
  icon: "",
  enabled: true,
  issuer: {
    value: "https://token.actions.githubusercontent.com",
    visibility: "read-only",
  },
  jwksUri: {
    value: "https://token.actions.githubusercontent.com/.well-known/jwks",
    visibility: "hidden",
  },
  variables: [
    ["owner", "Owner", "[A-Za-z0-9][A-Za-z0-9-]{0,38}(?:@[0-9]+)?"],
    ["repo", "Repository", "[A-Za-z0-9._-]{1,100}(?:@[0-9]+)?"],
    [
      "branch",
      "Branch",
      "[^\\x00-\\x20\\x7f/:*?\\[\\\\^~]+(?:/[^\\x00-\\x20\\x7f/:*?\\[\\\\^~]+)*",
    ],
    ["environment", "Environment", "[^:*\\x00-\\x1f\\x7f]{1,255}"],
  ].map(([key, label, pattern]) => ({
    key,
    tier: "rule",
    label,
    help: "",
    placeholder: "",
    pattern,
    patternMessage: "",
  })),
  subject: {
    template: "repo:{owner}/{repo}:",
    wildcard: true,
    label: "Whole repository",
    alternatives: [
      {
        key: "branch",
        label: "One branch",
        template: "repo:{owner}/{repo}:ref:refs/heads/{branch}",
        wildcard: false,
      },
      {
        key: "environment",
        label: "One environment",
        template: "repo:{owner}/{repo}:environment:{environment}",
        wildcard: false,
      },
      {
        key: "pull_request",
        label: "Pull requests",
        template: "repo:{owner}/{repo}:pull_request",
        wildcard: false,
      },
    ],
  },
};

describe("Connecting a GitHub repository", () => {
  /** Names acme/payments-api on the repository step. */
  function fillRepository() {
    fireEvent.change(screen.getByLabelText("Owner"), {
      target: { value: "acme" },
    });
    fireEvent.change(screen.getByLabelText("Repository"), {
      target: { value: "payments-api" },
    });
  }

  /**
   * One server in each of two projects, GitHub in one and Linear in two, for
   * an agent bound to no project, which is offered both.
   */
  function serversInTwoProjects() {
    mocks.projectId = "";
    const server = (n: string, name: string) => ({
      id: `server_${n}`,
      name,
      slug: name.toLowerCase(),
      projectId: `project_${n}`,
      toolsetId: `toolset_${n}`,
      visibility: "private",
      networkAccessMode: "dual",
      createdAt: new Date(),
      updatedAt: new Date(),
    });
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        { ...server("one", "GitHub"), platformEndpointSlug: "acme-github" },
        server("two", "Linear"),
      ],
    });
    mocks.listDelegableGrants.mockResolvedValue([
      grant,
      {
        ...grant,
        selector: {
          resourceKind: "mcp",
          resourceId: "toolset_two",
          projectId: "project_two",
        },
      },
    ]);
  }

  /** Chooses GitHub Actions for a new agent and fills in the repository. */
  async function reachRepositoryStep({
    fill = true,
    servers = ["GitHub"],
  } = {}) {
    mocks.platforms.mockReturnValue([githubActions]);
    setup();
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Release Bot" },
    });
    await nameChecked();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    for (const server of servers) {
      fireEvent.click(await screen.findByRole("checkbox", { name: server }));
    }
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(
      await screen.findByRole("radio", { name: /GitHub Actions/ }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your repository" });
    if (fill) fillRepository();
  }

  /** Opts the rule into the whole organization, as an admin may. */
  function chooseOrganizationWide() {
    fireEvent.click(screen.getByRole("radio", { name: /Every project in/ }));
  }

  /** Sets up GitHub Actions for an agent that already exists. */
  async function reachRepositoryStepForExistingAgent() {
    mocks.platforms.mockReturnValue([githubActions]);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <CredentialsWizard
            agent={
              {
                id: "agent_one",
                name: "Release Bot",
                lifecycle: "active",
                projectId: "project_one",
                ownerUserId: "user_owner",
                permissions: { write: true, authorize: true },
              } as never
            }
            initialPlatformKey="github-actions"
            onDone={() => {}}
            verifyPollMs={20}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );
    fireEvent.click(await screen.findByRole("checkbox", { name: "GitHub" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await continueFromAuthentication();
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Your repository" });
    fillRepository();
  }

  it("checks every grant an existing agent lacks before writing any of them", async () => {
    // The agent already polls; it lacks only the hooks grant.
    mocks.listPolicyGrants.mockResolvedValue([
      {
        id: "grant_sync",
        effect: "allow",
        scope: "device_agent:sync",
        selector: { resourceKind: "device_agent", resourceId: "*" },
      },
    ]);
    await reachRepositoryStepForExistingAgent();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.createGrant).toHaveBeenCalledTimes(1));
    const lastCheck = mocks.checkPolicyGrants.mock.calls.at(-1)?.[0];
    expect(lastCheck?.checkAgentPolicyGrantsForm).toEqual({
      agentId: "agent_one",
      policyGrants: [
        {
          effect: "allow",
          scope: "org:hooks_ingest",
          selector: {
            resourceKind: "org",
            resourceId: "org_example",
            projectId: "project_one",
          },
        },
      ],
    });
    expect(
      mocks.createGrant.mock.calls[0]?.[0]?.request?.createAgentPolicyGrantForm
        ?.scope,
    ).toBe("org:hooks_ingest");
  });

  it("asks again on connect what an existing agent lacks, rather than trusting what it lacked on opening", async () => {
    // On opening, the agent lacks both grants; by the time Connect is
    // pressed, something else has given it both.
    mocks.listPolicyGrants.mockResolvedValue([]);
    await reachRepositoryStepForExistingAgent();
    await waitFor(() => expect(mocks.checkPolicyGrants).toHaveBeenCalled());
    mocks.listPolicyGrants.mockResolvedValue([
      {
        id: "grant_sync",
        effect: "allow",
        scope: "device_agent:sync",
        selector: { resourceKind: "device_agent", resourceId: "*" },
      },
      {
        id: "grant_hooks",
        effect: "allow",
        scope: "org:hooks_ingest",
        selector: {
          resourceKind: "org",
          resourceId: "org_example",
          projectId: "project_one",
        },
      },
    ]);
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("writes no grant to an existing agent when one of them would be refused", async () => {
    mocks.checkPolicyGrants.mockImplementation(
      (request: {
        checkAgentPolicyGrantsForm: { policyGrants: { scope: string }[] };
      }) =>
        Promise.resolve({
          results: request.checkAgentPolicyGrantsForm.policyGrants.map(
            (grant) =>
              grant.scope === "org:hooks_ingest"
                ? { allowed: false, limitedBy: "owner" }
                : { allowed: true },
          ),
        }),
    );
    await reachRepositoryStepForExistingAgent();
    await waitFor(() => expect(mocks.checkPolicyGrants).toHaveBeenCalled());
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      await screen.findByText(/owner does not hold org:hooks_ingest/),
    ).toBeTruthy();
    expect(mocks.createGrant).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("trusts GitHub for this project by default and gives the agent what the device agent needs", async () => {
    await reachRepositoryStep();
    expect(screen.getByText("repo:acme/payments-api:*")).toBeTruthy();
    // The summary says what the device agent's grants add, with their scopes
    // one focus away like the agent's own.
    const can = screen.getByText(
      "Call its servers, fetch its plugins, record its sessions",
    );
    fireEvent.focus(can);
    expect(
      (await screen.findAllByText("device_agent:sync")).length,
    ).toBeGreaterThan(0);
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );

    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    // The rule applies to the project the setup runs in, and so does the
    // trust it needs. The workflow names that project, so the job's
    // device-agent exchange reads the project's trust.
    expect(mocks.registerIssuer.mock.calls[0]?.[0]?.request).toEqual({
      gramProject: "project-one",
      registerWorkloadIssuerForm: expect.objectContaining({
        projectScoped: true,
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
      }),
    });
    expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toEqual({
      gramProject: "project-one",
      admitWorkloadSubjectForm: {
        projectScoped: true,
        issuer: "https://token.actions.githubusercontent.com",
        issuerId: "issuer_new",
        subject: "repo:acme/payments-api:*",
        matchKind: "wildcard",
        agentId: "agent_new",
        tags: [],
      },
    });
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants,
    ).toEqual(
      expect.arrayContaining([
        {
          effect: "allow",
          scope: "device_agent:sync",
          selector: { resourceKind: "device_agent", resourceId: "*" },
        },
        {
          effect: "allow",
          scope: "org:hooks_ingest",
          selector: {
            resourceKind: "org",
            resourceId: "org_example",
            projectId: "project_one",
          },
        },
      ]),
    );
    // The hook grant every new agent gets and the one the platform needs are
    // the same grant, sent once.
    expect(
      mocks.createAgent.mock.calls[0]?.[0]?.createAgentForm?.policyGrants.filter(
        (grant: { scope: string }) => grant.scope === "org:hooks_ingest",
      ),
    ).toHaveLength(1);
    await screen.findByRole("heading", { name: "What the job gets" });
  });

  it("trusts GitHub for the whole organization only when an admin chooses it", async () => {
    await reachRepositoryStep();
    expect(
      (
        screen.getByRole("radio", {
          name: /Only Project one/,
        }) as HTMLButtonElement
      ).getAttribute("data-state"),
    ).toBe("checked");
    chooseOrganizationWide();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    // The organization tier names no project on either write.
    expect(mocks.registerIssuer.mock.calls[0]?.[0]?.request).toEqual({
      registerWorkloadIssuerForm: expect.not.objectContaining({
        projectScoped: true,
      }),
    });
    expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toEqual({
      admitWorkloadSubjectForm: {
        issuer: "https://token.actions.githubusercontent.com",
        issuerId: "issuer_new",
        subject: "repo:acme/payments-api:*",
        matchKind: "wildcard",
        agentId: "agent_new",
        tags: [],
      },
    });
  });

  it("offers the whole organization to admins alone", async () => {
    const admin = (scope: string) => scope === "org:admin";
    const original = hasScopeOverride;
    hasScopeOverride = (scope) => (admin(scope) ? false : undefined);
    try {
      await reachRepositoryStep();
      expect(
        (
          screen.getByRole("radio", {
            name: /Every project in/,
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(true);
      expect(
        screen.getByText("Only an organization admin can choose this."),
      ).toBeTruthy();
    } finally {
      hasScopeOverride = original;
    }
  });

  it("gives the project its own issuer even when the organization trusts GitHub", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_org",
        name: "GitHub Actions",
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
        organizationId: "org_example",
        projectId: "",
      },
    ]);
    await reachRepositoryStep();
    expect(
      screen.getByText(
        /Organization-wide GitHub Actions rules will stop applying/,
      ),
    ).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(mocks.registerIssuer.mock.calls[0]?.[0]?.request).toMatchObject({
      gramProject: "project-one",
      registerWorkloadIssuerForm: { projectScoped: true },
    });
  });

  it("refuses a rule the project already has before creating the agent", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_project",
        organizationId: "org_example",
        projectId: "project_one",
        name: "Project GitHub",
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
      },
    ]);
    mocks.workloadAdmissions.mockReturnValue([
      {
        id: "admission_project",
        agentId: "agent_one",
        agentName: "Release Bot",
        issuer: "https://token.actions.githubusercontent.com",
        issuerName: "GitHub Actions",
        matchKind: "wildcard",
        name: "",
        organizationId: "org_example",
        projectId: "project_one",
        subject: "repo:acme/payments-api:*",
        tags: [],
        wildcardActive: false,
        workloadIssuerId: "issuer_project",
        createdAt: new Date(),
        updatedAt: new Date(),
      },
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      (await screen.findAllByText(/already connected to GitHub Actions/))
        .length,
    ).toBeGreaterThan(0);
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("registers the issuer again when a retry switches to the organization", async () => {
    mocks.admitSubject.mockRejectedValueOnce(new Error("admission failed"));
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    chooseOrganizationWide();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(2));
    expect(mocks.registerIssuer).toHaveBeenCalledTimes(2);
    expect(mocks.registerIssuer.mock.calls[1]?.[0]?.request).toEqual({
      registerWorkloadIssuerForm: expect.not.objectContaining({
        projectScoped: true,
      }),
    });
  });

  const github = "https://token.actions.githubusercontent.com";
  const githubIssuer = (id: string, projectId: string, issuer = github) => ({
    id,
    organizationId: "org_example",
    projectId,
    name: "GitHub Actions",
    issuer,
    jwksUri: `${github}/.well-known/jwks`,
  });
  const githubRule = (
    id: string,
    workloadIssuerId: string,
    projectId: string,
    subject = "repo:acme/payments-api:*",
  ) => ({
    id,
    agentId: "agent_one",
    agentName: "Release Bot",
    issuer: github,
    issuerName: "GitHub Actions",
    matchKind: "wildcard",
    name: "",
    organizationId: "org_example",
    projectId,
    subject,
    tags: [],
    // GitHub's issuer here accepts wildcard rules, so a saved one is active.
    wildcardActive: true,
    workloadIssuerId,
    createdAt: new Date(),
    updatedAt: new Date(),
  });

  it.each(["/", ":443"])(
    "finds an issuer URL spelled with %s as lookup does, but connects no rule under it",
    async (suffix) => {
      const spelled =
        suffix === "/" ? `${github}/` : github.replace(".com", `.com${suffix}`);
      mocks.workloadIssuers.mockReturnValue([
        githubIssuer("issuer_org", "", spelled),
      ]);
      await reachRepositoryStep();
      expect(
        screen.getByText(
          /Organization-wide GitHub Actions rules will stop applying/,
        ),
      ).toBeTruthy();
      mocks.workloadIssuers.mockReturnValue([
        githubIssuer("issuer_project", "project_one", spelled),
      ]);
      cleanup();
      await reachRepositoryStep();
      // Lookup reaches it, but verification compares the token's iss with
      // the stored URL exactly, so a rule under it would never sign in.
      fireEvent.click(
        screen.getByRole("button", { name: "Connect GitHub Actions" }),
      );
      expect(
        await screen.findByText(
          new RegExp(`is saved as ${spelled.replace(/[.:/]/g, "\\$&")}, but`),
        ),
      ).toBeTruthy();
      expect(mocks.createAgent).not.toHaveBeenCalled();
      expect(mocks.admitSubject).not.toHaveBeenCalled();
      expect(mocks.registerIssuer).not.toHaveBeenCalled();
    },
  );

  it.each(["pending", "error"] as const)(
    "writes nothing for this project while its policy is %s",
    async (status) => {
      mocks.workloadIdentitiesMissing = status;
      await reachRepositoryStep();
      fireEvent.click(
        screen.getByRole("button", { name: "Connect GitHub Actions" }),
      );
      expect(
        (await screen.findAllByText(/Project one's GitHub Actions setup/))
          .length,
      ).toBeGreaterThan(0);
      expect(mocks.refetchWorkloadIdentities).toHaveBeenCalled();
      expect(mocks.createAgent).not.toHaveBeenCalled();
      expect(mocks.registerIssuer).not.toHaveBeenCalled();
    },
  );

  it("withdraws the project issuer it added when the first rule is refused", async () => {
    mocks.registerIssuer.mockResolvedValue({
      issuers: [githubIssuer("issuer_new", "project_one")],
      admissions: [],
      issuerId: "issuer_new",
    });
    mocks.admitSubject.mockRejectedValueOnce(new Error("admission failed"));
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() =>
      expect(mocks.withdrawIssuer).toHaveBeenCalledWith({
        id: "issuer_new",
        gramProject: "project-one",
        checkExpectedRules: true,
        expectedRules: [],
      }),
    );
  });

  it("finds the issuer it registered when an older server returns no id", async () => {
    mocks.registerIssuer.mockResolvedValue({
      issuers: [githubIssuer("issuer_new", "project_one")],
      admissions: [],
    });
    mocks.admitSubject.mockRejectedValueOnce(new Error("admission failed"));
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() =>
      expect(mocks.withdrawIssuer).toHaveBeenCalledWith({
        id: "issuer_new",
        gramProject: "project-one",
        checkExpectedRules: true,
        expectedRules: [],
      }),
    );
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({ issuerId: "issuer_new" });
  });

  it.each<[string, { workloadIssuerId?: string }]>([
    ["returns no admission id", {}],
    ["binds the organization's issuer", { workloadIssuerId: "issuer_org" }],
  ])(
    "does not count a project-only save as done when the server %s",
    async (_, answer) => {
      mocks.workloadIssuers.mockReturnValue([
        githubIssuer("issuer_org", ""),
        githubIssuer("issuer_project", "project_one"),
      ]);
      mocks.admitSubject.mockResolvedValue({
        issuers: [],
        admissions: [],
        ...(answer.workloadIssuerId ? { admissionId: "rule_misbound" } : {}),
        ...answer,
      });
      await reachRepositoryStep();
      fireEvent.click(
        screen.getByRole("button", { name: "Connect GitHub Actions" }),
      );
      expect(
        (await screen.findAllByText(/could not confirm this rule is bound/))
          .length,
      ).toBeGreaterThan(0);
      expect(
        screen.queryByRole("heading", { name: "What the job gets" }),
      ).toBeNull();
      expect(mocks.withdrawSubject).not.toHaveBeenCalled();
    },
  );

  it("binds to the one issuer GitHub's tokens reach when another differs only in case", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        ...githubIssuer(
          "issuer_shouted",
          "project_one",
          "https://TOKEN.ACTIONS.GITHUBUSERCONTENT.COM",
        ),
        name: "A shouted copy",
      },
      githubIssuer("issuer_project", "project_one"),
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({ issuerId: "issuer_project" });
  });

  it("refuses before creating the agent when two issuers both reach GitHub's tokens", async () => {
    mocks.workloadIssuers.mockReturnValue([
      githubIssuer("issuer_project", "project_one"),
      {
        ...githubIssuer("issuer_slash", "project_one", `${github}/`),
        name: "GitHub with a slash",
      },
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      (await screen.findAllByText(/both accept GitHub Actions tokens here/))
        .length,
    ).toBeGreaterThan(0);
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("does not take a project issuer GitHub's tokens cannot reach as overriding an organization-wide rule", async () => {
    mocks.workloadList.mockImplementation(
      async (request: { gramProject: string }) => ({
        issuers:
          request.gramProject === "project-one"
            ? [
                githubIssuer(
                  "issuer_shouted",
                  "project_one",
                  "https://TOKEN.ACTIONS.GITHUBUSERCONTENT.COM",
                ),
              ]
            : [],
        admissions: [],
      }),
    );
    await reachRepositoryStep();
    chooseOrganizationWide();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(screen.queryByText(/has its own GitHub Actions setup/)).toBeNull();
  });

  it("names the project's rules that use the organization's issuer it overrides", async () => {
    mocks.workloadIssuers.mockReturnValue([githubIssuer("issuer_org", "")]);
    mocks.workloadAdmissions.mockReturnValue([
      githubRule("rule_old", "issuer_org", "project_one", "repo:acme/old:*"),
      githubRule(
        "rule_elsewhere",
        "issuer_org",
        "project_two",
        "repo:acme/other:*",
      ),
    ]);
    await reachRepositoryStep();
    expect(
      screen.getByText(
        /use the organization's\s+setup and will stop working too/,
      ),
    ).toBeTruthy();
    expect(screen.getByText("repo:acme/old:*")).toBeTruthy();
    expect(screen.queryByText("repo:acme/other:*")).toBeNull();
  });

  it("does not take a rule under the organization's issuer as a duplicate of a project-only one", async () => {
    mocks.workloadIssuers.mockReturnValue([githubIssuer("issuer_org", "")]);
    mocks.workloadAdmissions.mockReturnValue([
      githubRule("rule_inherited", "issuer_org", "project_one"),
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
  });

  it("keeps a saved project rule's tier when it is changed, whatever URL spelling the save returned", async () => {
    mocks.admitSubject.mockImplementation(
      async ({
        request,
      }: {
        request: { admitWorkloadSubjectForm: Record<string, string> };
      }) => ({
        issuers: [],
        admissionId: `rule_${request.admitWorkloadSubjectForm["subject"]}`,
        workloadIssuerId: "issuer_new",
        admissions: [
          {
            ...githubRule(
              `rule_${request.admitWorkloadSubjectForm["subject"]}`,
              "issuer_new",
              "project_one",
              request.admitWorkloadSubjectForm["subject"],
            ),
            agentId: "agent_new",
            issuer: `${github}/`,
          },
        ],
      }),
    );
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await screen.findByRole("heading", { name: "What the job gets" });
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    fireEvent.change(await screen.findByLabelText("Repository"), {
      target: { value: "other-api" },
    });
    fireEvent.click(
      await screen.findByRole("button", {
        name: /GitHub Actions|Save changes/,
      }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(2));
    expect(mocks.admitSubject.mock.calls[1]?.[0]?.request).toMatchObject({
      gramProject: "project-one",
      admitWorkloadSubjectForm: { projectScoped: true },
    });
    await waitFor(() =>
      expect(mocks.withdrawSubject).toHaveBeenCalledWith({
        request: {
          id: "rule_repo:acme/payments-api:*",
          gramProject: "project-one",
        },
      }),
    );
  });

  it("rolls back only the issuer this save registered", async () => {
    mocks.registerIssuer.mockResolvedValue({
      issuers: [
        {
          ...githubIssuer("issuer_theirs", "project_one"),
          name: "Someone else's",
        },
        githubIssuer("issuer_ours", "project_one"),
      ],
      admissions: [],
      issuerId: "issuer_ours",
    });
    mocks.admitSubject.mockRejectedValueOnce(new Error("ambiguous issuer"));
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.withdrawIssuer).toHaveBeenCalledTimes(1));
    expect(mocks.withdrawIssuer.mock.calls[0]?.[0]).toMatchObject({
      id: "issuer_ours",
    });
  });

  it("waits for the other projects' issuers before an organization-wide save, and stops to show an override", async () => {
    const releases: (() => void)[] = [];
    const release = () => releases.forEach((resolve) => resolve());
    mocks.workloadList.mockImplementation(
      (request: { gramProject: string }) =>
        new Promise((resolve) => {
          releases.push(() =>
            resolve({
              issuers:
                request.gramProject === "project-one"
                  ? [githubIssuer("issuer_project", "project_one")]
                  : [],
              admissions: [],
            }),
          );
        }),
    );
    await reachRepositoryStep();
    chooseOrganizationWide();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    release();
    expect(
      await screen.findByText(/has its own GitHub Actions setup/),
    ).toBeTruthy();
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("locks the scope and Connect while the organization-wide check runs, and saves once", async () => {
    const releases: (() => void)[] = [];
    mocks.workloadList.mockImplementation(
      () =>
        new Promise((resolve) => {
          releases.push(() => resolve({ issuers: [], admissions: [] }));
        }),
    );
    await reachRepositoryStep();
    chooseOrganizationWide();
    const connect = screen.getByRole("button", {
      name: "Connect GitHub Actions",
    });
    fireEvent.click(connect);
    await waitFor(() =>
      expect(
        (
          screen.getByRole("radio", {
            name: /Only Project one/,
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(true),
    );
    expect(
      screen
        .getByRole("button", { name: /GitHub Actions|Connecting/ })
        .hasAttribute("disabled"),
    ).toBe(true);
    // A second click while the first save is still checking does nothing.
    fireEvent.click(connect);
    releases.forEach((release) => release());
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(mocks.createAgent).toHaveBeenCalledTimes(1);
    expect(mocks.admitSubject.mock.calls[0]?.[0]?.request).toEqual({
      admitWorkloadSubjectForm: expect.not.objectContaining({
        projectScoped: true,
      }),
    });
  });

  it("refuses a wildcard before creating the agent when the issuer takes exact rules only", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        ...githubIssuer("issuer_project", "project_one"),
        name: "Project GitHub",
        allowWildcardAdmission: false,
      },
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      (await screen.findAllByText(/Project GitHub only accepts exact rules/))
        .length,
    ).toBeGreaterThan(0);
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("names the exact rules GitHub offers when the issuer refuses wildcards", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        ...githubIssuer("issuer_project", "project_one"),
        name: "Project GitHub",
        allowWildcardAdmission: false,
      },
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      (
        await screen.findAllByText(
          'Project GitHub only accepts exact rules. Choose "One branch", "One environment" or "Pull requests" instead.',
        )
      ).length,
    ).toBeGreaterThan(0);
  });

  it("locks the submitted rule and Back while the save is pending", async () => {
    const releases: (() => void)[] = [];
    mocks.workloadList.mockImplementation(
      () =>
        new Promise((resolve) => {
          releases.push(() => resolve({ issuers: [], admissions: [] }));
        }),
    );
    await reachRepositoryStep();
    chooseOrganizationWide();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    // A disabled fieldset disables what it holds; jsdom does not report it.
    const locked = (element: HTMLElement) =>
      element.closest("fieldset")?.disabled === true;
    await waitFor(() =>
      expect(locked(screen.getByLabelText("Repository"))).toBe(true),
    );
    expect(locked(screen.getByRole("radio", { name: "One branch" }))).toBe(
      true,
    );
    expect(
      screen.getByRole("button", { name: "Back" }).hasAttribute("disabled"),
    ).toBe(true);
    releases.forEach((release) => release());
    await screen.findByRole("heading", { name: "What the job gets" });
  });

  it("refuses a project issuer stored in a spelling GitHub's tokens do not match", async () => {
    const stored = "https://TOKEN.ACTIONS.GITHUBUSERCONTENT.COM";
    mocks.workloadIssuers.mockReturnValue([
      githubIssuer("issuer_org", ""),
      githubIssuer("issuer_project", "project_one", stored),
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    expect(
      (await screen.findAllByText(new RegExp(`is saved as ${stored}`))).length,
    ).toBeGreaterThan(0);
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("binds a project-only rule to the project's issuer by id", async () => {
    mocks.workloadIssuers.mockReturnValue([
      githubIssuer("issuer_org", ""),
      githubIssuer("issuer_project", "project_one"),
    ]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(mocks.registerIssuer).not.toHaveBeenCalled();
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({ issuer: github, issuerId: "issuer_project" });
  });

  it("binds a project-only rule to the issuer it just registered", async () => {
    mocks.registerIssuer.mockResolvedValue({
      issuers: [],
      admissions: [],
      issuerId: "issuer_new",
    });
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({ issuerId: "issuer_new" });
  });

  it("replaces the rule it created when an equivalent inherited rule is listed first", async () => {
    mocks.workloadIssuers.mockReturnValue([
      githubIssuer("issuer_org", ""),
      githubIssuer("issuer_project", "project_one"),
    ]);
    mocks.admitSubject.mockImplementation(
      async ({
        request,
      }: {
        request: { admitWorkloadSubjectForm: Record<string, string> };
      }) => {
        const subject = request.admitWorkloadSubjectForm["subject"];
        return {
          issuers: [],
          admissionId: `rule_new_${subject}`,
          workloadIssuerId: "issuer_project",
          admissions: [
            {
              ...githubRule("rule_inherited", "issuer_org", "project_one"),
              agentId: "agent_new",
            },
            {
              ...githubRule(
                `rule_new_${subject}`,
                "issuer_project",
                "project_one",
                subject,
              ),
              agentId: "agent_new",
            },
          ],
        };
      },
    );
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await screen.findByRole("heading", { name: "What the job gets" });
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    fireEvent.change(await screen.findByLabelText("Repository"), {
      target: { value: "other-api" },
    });
    fireEvent.click(
      await screen.findByRole("button", {
        name: /GitHub Actions|Save changes/,
      }),
    );
    await waitFor(() => expect(mocks.withdrawSubject).toHaveBeenCalledOnce());
    expect(mocks.withdrawSubject).toHaveBeenCalledWith({
      request: {
        id: "rule_new_repo:acme/payments-api:*",
        gramProject: "project-one",
      },
    });
  });

  it("admits one environment's jobs alone, and runs the workflow in it", async () => {
    await reachRepositoryStep();
    const connect = screen.getByRole("button", {
      name: "Connect GitHub Actions",
    });
    fireEvent.click(screen.getByRole("radio", { name: "One environment" }));
    // The environment is now part of the rule, so it must be named first.
    expect(connect.hasAttribute("disabled")).toBe(true);
    fireEvent.change(screen.getByLabelText("Environment"), {
      target: { value: "production" },
    });
    expect(
      screen.getByText("repo:acme/payments-api:environment:production"),
    ).toBeTruthy();
    expect(screen.getByText(/protection rules pass/)).toBeTruthy();
    fireEvent.click(connect);

    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({
      subject: "repo:acme/payments-api:environment:production",
      matchKind: "exact",
    });
    await screen.findByRole("heading", { name: "What the job gets" });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const workflow = await screen.findByLabelText(
      ".github/workflows/speakeasy.yml",
    );
    expect(workflow.textContent).toMatch(/^ {4}environment: "production" #/m);
    expect(workflow.textContent).not.toContain("pull_request");
  });

  it("admits one branch's jobs alone with an exact rule", async () => {
    await reachRepositoryStep();
    fireEvent.click(screen.getByRole("radio", { name: "One branch" }));
    fireEvent.change(screen.getByLabelText("Branch"), {
      target: { value: "release/v2" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({
      subject: "repo:acme/payments-api:ref:refs/heads/release/v2",
      matchKind: "exact",
    });
  });

  it("admits pull request jobs alone, and runs the workflow on them", async () => {
    await reachRepositoryStep();
    fireEvent.click(screen.getByRole("radio", { name: "Pull requests" }));
    // Nothing more to name: the rule is the repository's pull requests.
    expect(screen.queryByLabelText("Branch")).toBeNull();
    expect(screen.queryByLabelText("Environment")).toBeNull();
    expect(
      screen.getByText("repo:acme/payments-api:pull_request"),
    ).toBeTruthy();
    expect(screen.getByText(/nobody reviews it first/)).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );

    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(
      mocks.admitSubject.mock.calls[0]?.[0]?.request?.admitWorkloadSubjectForm,
    ).toMatchObject({
      subject: "repo:acme/payments-api:pull_request",
      matchKind: "exact",
    });
    await screen.findByRole("heading", { name: "What the job gets" });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const workflow = await screen.findByLabelText(
      ".github/workflows/speakeasy.yml",
    );
    expect(workflow.textContent).toContain(
      "types: [opened, synchronize, reopened, ready_for_review]",
    );
    expect(workflow.textContent).not.toContain("push:");
    expect(workflow.textContent).toContain(
      "github.event.pull_request.head.repo.fork == false",
    );
  });

  it("registers its own issuer when only a project trusts GitHub, and says that project's servers read the project's", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_project",
        organizationId: "org_example",
        projectId: "project_one",
        name: "Project GitHub",
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
      },
    ]);
    await reachRepositoryStep();
    chooseOrganizationWide();
    expect(
      (await screen.findByText(/has its own GitHub Actions setup/)).textContent,
    ).toBe(
      "Project one has its own GitHub Actions setup, so this rule won't work for that project's MCP servers.",
    );
    // The remedy is withdrawing the project's own issuer, not an agent's
    // access, which would leave the issuer shadowing the rule.
    expect(
      screen.getByText(/To fix it, withdraw that setup below/),
    ).toBeTruthy();
    expect(
      screen.getByText(
        /manage your organization's workload identities, and access to that project/,
      ),
    ).toBeTruthy();
    expect(screen.queryByText("Technical details")).toBeNull();
    expect(screen.queryByText(/withdrawIssuer/)).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await waitFor(() => expect(mocks.admitSubject).toHaveBeenCalledTimes(1));
    expect(mocks.registerIssuer).toHaveBeenCalledTimes(1);
  });

  // The rule is organization-wide, so a project the setup is not running in
  // overrides it for that project's servers all the same.
  it("names every project that trusts GitHub on its own, not only this one", async () => {
    const own = (id: string, projectId: string) => ({
      id,
      organizationId: "org_example",
      projectId,
      name: "Project GitHub",
      issuer: "https://token.actions.githubusercontent.com",
      jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
    });
    mocks.workloadIssuers.mockReturnValue([
      own("issuer_one", "project_one"),
      own("issuer_two", "project_two"),
      // Another platform's issuer in a project is no concern of this rule.
      { ...own("issuer_other", "project_two"), issuer: "https://idp.example" },
    ]);
    serversInTwoProjects();
    await reachRepositoryStep({ servers: ["GitHub", "Linear"] });
    expect(
      (await screen.findByText(/each have their own GitHub Actions setup/))
        .textContent,
    ).toBe(
      "Project one, Project two each have their own GitHub Actions setup, so this rule won't work for their MCP servers.",
    );
    expect(
      screen.getByRole("button", { name: "Withdraw the setup in Project one" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Withdraw the setup in Project two" }),
    ).toBeTruthy();
    expect(screen.queryByText(/issuer_other/)).toBeNull();
  });

  // Only a project holding a server the agent calls can override the rule for
  // it: a project the agent reaches nothing in is not worth a warning.
  it("warns only about projects that hold the agent's servers", async () => {
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_one",
          name: "GitHub",
          slug: "github",
          projectId: "project_one",
          toolsetId: "toolset_one",
          platformEndpointSlug: "acme-github",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_two",
        organizationId: "org_example",
        projectId: "project_two",
        name: "Project GitHub",
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
      },
    ]);
    await reachRepositoryStep();
    // Only an organization-wide rule can be overridden by a project.
    chooseOrganizationWide();
    await waitFor(() =>
      expect(mocks.workloadList).toHaveBeenCalledWith(
        { gramProject: "project-one" },
        undefined,
        expect.anything(),
      ),
    );
    expect(mocks.workloadList).not.toHaveBeenCalledWith(
      { gramProject: "project-two" },
      undefined,
      expect.anything(),
    );
    expect(screen.queryByText(/has its own GitHub Actions setup/)).toBeNull();
  });

  // A server with no MCP URL is named in no step, but a project's own issuer
  // still overrides the rule for it.
  it("checks the project of a server that has no MCP URL", async () => {
    serversInTwoProjects();
    await reachRepositoryStep({ servers: ["GitHub", "Linear"] });
    await waitFor(() =>
      expect(mocks.workloadList).toHaveBeenCalledWith(
        { gramProject: "project-two" },
        undefined,
        expect.anything(),
      ),
    );
  });

  it("lists the rules a project's own issuer carries, and withdraws it only once confirmed", async () => {
    const projectIssuer = {
      id: "issuer_project",
      organizationId: "org_example",
      projectId: "project_one",
      name: "Project GitHub",
      issuer: "https://token.actions.githubusercontent.com",
      jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
    };
    const rule = (id: string, agentName: string, subject: string) => ({
      id,
      agentId: `agent_${id}`,
      agentName,
      subject,
      matchKind: "exact",
      issuer: projectIssuer.issuer,
      issuerName: projectIssuer.name,
      workloadIssuerId: projectIssuer.id,
      organizationId: "org_example",
      projectId: "project_one",
      name: "",
      tags: [],
      wildcardActive: false,
      createdAt: new Date(),
      updatedAt: new Date(),
    });
    let withdrawn = false;
    mocks.workloadList.mockImplementation(
      async (request: { gramProject: string }) =>
        request.gramProject === "project-one" && !withdrawn
          ? {
              issuers: [projectIssuer],
              admissions: [
                rule(
                  "rule_deploy",
                  "Deploy bot",
                  "repo:acme/api:ref:refs/heads/main",
                ),
                rule("rule_review", "Review bot", "repo:acme/api:pull_request"),
              ],
            }
          : { issuers: [], admissions: [] },
    );
    mocks.withdrawIssuer.mockImplementation(async () => {
      withdrawn = true;
      return { issuers: [], admissions: [] };
    });
    await reachRepositoryStep();
    chooseOrganizationWide();
    await screen.findByText(/has its own GitHub Actions setup/);
    expect(screen.getByText("2 access rules use it:")).toBeTruthy();
    expect(
      screen.getByText("Deploy bot: repo:acme/api:ref:refs/heads/main"),
    ).toBeTruthy();
    expect(
      screen.getByText("Review bot: repo:acme/api:pull_request"),
    ).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "Withdraw the setup in Project one" }),
    );
    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(dialog.textContent).toContain(
        "These 2 access rules in Project one are removed with it.",
      ),
    );
    expect(dialog.textContent).toContain(
      "Review bot: repo:acme/api:pull_request",
    );
    expect(dialog.textContent).toContain("This takes effect immediately.");
    expect(dialog.textContent).toContain("only after you save it.");
    expect(mocks.withdrawIssuer).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Withdraw" }));
    await waitFor(() =>
      expect(mocks.withdrawIssuer).toHaveBeenCalledWith({
        id: "issuer_project",
        gramProject: "project-one",
        checkExpectedRules: true,
        expectedRules: [
          "rule_deploy:agent_rule_deploy",
          "rule_review:agent_rule_review",
        ],
      }),
    );
    await waitFor(() =>
      expect(screen.queryByText(/has its own GitHub Actions setup/)).toBeNull(),
    );
  });

  it("keeps the confirmation open and says why when withdrawing fails", async () => {
    mocks.workloadIssuers.mockReturnValue([
      {
        id: "issuer_project",
        organizationId: "org_example",
        projectId: "project_one",
        name: "Project GitHub",
        issuer: "https://token.actions.githubusercontent.com",
        jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
      },
    ]);
    mocks.withdrawIssuer.mockRejectedValue(new Error("forbidden"));
    await reachRepositoryStep();
    chooseOrganizationWide();
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Withdraw the setup in Project one",
      }),
    );
    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(dialog.textContent).toContain(
        "No access rules in Project one are removed with it.",
      ),
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Withdraw" }));
    expect(
      await within(dialog).findByText("Could not withdraw it: forbidden"),
    ).toBeTruthy();
  });

  describe("withdrawal impact", () => {
    const projectIssuer = {
      id: "issuer_project",
      organizationId: "org_example",
      projectId: "project_one",
      name: "Project GitHub",
      issuer: "https://token.actions.githubusercontent.com",
      jwksUri: "https://token.actions.githubusercontent.com/.well-known/jwks",
    };
    const rule = (agentId: string, agentName: string) => ({
      id: `rule_${agentName || "none"}`,
      agentId,
      agentName,
      subject: "repo:acme/api:pull_request",
      matchKind: "exact",
      issuer: projectIssuer.issuer,
      issuerName: projectIssuer.name,
      workloadIssuerId: projectIssuer.id,
      organizationId: "org_example",
      projectId: "project_one",
      name: "",
      tags: [],
      wildcardActive: false,
      createdAt: new Date(),
      updatedAt: new Date(),
    });
    const openWithdrawal = async () => {
      fireEvent.click(
        await screen.findByRole("button", {
          name: "Withdraw the setup in Project one",
        }),
      );
      return screen.findByRole("dialog");
    };

    it("lists the rules that exist when the dialog opens", async () => {
      let admissions: ReturnType<typeof rule>[] = [];
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) =>
          request.gramProject === "project-one"
            ? { issuers: [projectIssuer], admissions }
            : { issuers: [], admissions: [] },
      );
      await reachRepositoryStep();
      chooseOrganizationWide();
      await screen.findByText("No access rules use it.");
      admissions = [rule("agent_review", "Review bot")];
      const dialog = await openWithdrawal();
      await waitFor(() =>
        expect(dialog.textContent).toContain(
          "Review bot: repo:acme/api:pull_request",
        ),
      );
    });

    it("cannot be confirmed when the rules cannot be read", async () => {
      let reads = 0;
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) => {
          if (request.gramProject !== "project-one")
            return { issuers: [], admissions: [] };
          if (++reads > 1) throw new Error("denied");
          return { issuers: [projectIssuer], admissions: [] };
        },
      );
      await reachRepositoryStep();
      chooseOrganizationWide();
      const dialog = await openWithdrawal();
      expect(
        await within(dialog).findByText(
          "Could not check which access rules it removes: denied. Close this and try again.",
        ),
      ).toBeTruthy();
      expect(dialog.textContent).not.toContain("No access rules");
      expect(
        within(dialog)
          .getByRole("button", { name: "Withdraw" })
          .hasAttribute("disabled"),
      ).toBe(true);
    });

    it("shows the current rules when they changed before withdrawing", async () => {
      let admissions: ReturnType<typeof rule>[] = [];
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) =>
          request.gramProject === "project-one"
            ? { issuers: [projectIssuer], admissions }
            : { issuers: [], admissions: [] },
      );
      mocks.withdrawIssuer.mockRejectedValue(
        new ServiceError(
          {
            name: "conflict",
            id: "err-1",
            message: "the access rules under this issuer changed",
            temporary: false,
            timeout: false,
            fault: false,
          },
          {
            response: new Response(null, { status: 409 }),
            request: new Request("https://example.test"),
            body: "",
          },
        ),
      );
      await reachRepositoryStep();
      chooseOrganizationWide();
      const dialog = await openWithdrawal();
      const confirm = within(dialog).getByRole("button", { name: "Withdraw" });
      await waitFor(() => expect(confirm.hasAttribute("disabled")).toBe(false));
      admissions = [rule("agent_review", "Review bot")];
      fireEvent.click(confirm);
      expect(
        await within(dialog).findByText(/The access rules changed/),
      ).toBeTruthy();
      await waitFor(() =>
        expect(dialog.textContent).toContain(
          "Review bot: repo:acme/api:pull_request",
        ),
      );
    });

    it("says the refresh failed when it cannot show the changed rules", async () => {
      let fail = false;
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) => {
          if (request.gramProject !== "project-one")
            return { issuers: [], admissions: [] };
          if (fail) throw new Error("unavailable");
          return { issuers: [projectIssuer], admissions: [] };
        },
      );
      mocks.withdrawIssuer.mockImplementation(async () => {
        fail = true;
        throw new ServiceError(
          {
            name: "conflict",
            id: "err-1",
            message: "the access rules under this issuer changed",
            temporary: false,
            timeout: false,
            fault: false,
          },
          {
            response: new Response(null, { status: 409 }),
            request: new Request("https://example.test"),
            body: "",
          },
        );
      });
      await reachRepositoryStep();
      chooseOrganizationWide();
      const dialog = await openWithdrawal();
      const confirm = within(dialog).getByRole("button", { name: "Withdraw" });
      await waitFor(() => expect(confirm.hasAttribute("disabled")).toBe(false));
      fireEvent.click(confirm);
      expect(
        await within(dialog).findByText(
          /Could not check which access rules it removes/,
        ),
      ).toBeTruthy();
      expect(dialog.textContent).not.toContain("Review the updated list");
      expect(confirm.hasAttribute("disabled")).toBe(true);
    });

    it("says when a rule has no agent assigned", async () => {
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) =>
          request.gramProject === "project-one"
            ? { issuers: [projectIssuer], admissions: [rule("", "")] }
            : { issuers: [], admissions: [] },
      );
      await reachRepositoryStep();
      chooseOrganizationWide();
      expect(
        await screen.findByText(
          "No agent assigned: repo:acme/api:pull_request",
        ),
      ).toBeTruthy();
    });

    it("clears the warning from the withdrawal's answer when the refresh fails", async () => {
      let withdrawn = false;
      mocks.workloadList.mockImplementation(
        async (request: { gramProject: string }) => {
          if (request.gramProject !== "project-one")
            return { issuers: [], admissions: [] };
          if (withdrawn) throw new Error("unavailable");
          return { issuers: [projectIssuer], admissions: [] };
        },
      );
      mocks.withdrawIssuer.mockImplementation(async () => {
        withdrawn = true;
        return { issuers: [], admissions: [] };
      });
      await reachRepositoryStep();
      chooseOrganizationWide();
      const dialog = await openWithdrawal();
      const confirm = within(dialog).getByRole("button", { name: "Withdraw" });
      await waitFor(() => expect(confirm.hasAttribute("disabled")).toBe(false));
      fireEvent.click(confirm);
      await waitFor(() =>
        expect(
          screen.queryByRole("button", {
            name: "Withdraw the setup in Project one",
          }),
        ).toBeNull(),
      );
    });
  });

  // Nothing can shadow a rule that does not exist yet, so no project is read
  // until the repository makes one.
  it("reads no project's issuers until the setup makes a rule", async () => {
    serversInTwoProjects();
    await reachRepositoryStep({ fill: false, servers: ["GitHub", "Linear"] });
    expect(mocks.workloadList).not.toHaveBeenCalled();
    fillRepository();
    await waitFor(() => expect(mocks.workloadList).toHaveBeenCalledTimes(2));
  });

  it("says which projects it could not check for an issuer of their own", async () => {
    mocks.workloadList.mockImplementation(
      async (request: { gramProject: string }) => {
        if (request.gramProject === "project-two") throw new Error("denied");
        return { issuers: [], admissions: [] };
      },
    );
    serversInTwoProjects();
    await reachRepositoryStep({ servers: ["GitHub", "Linear"] });
    expect(
      await screen.findByText(
        "Speakeasy could not check whether Project two has its own GitHub Actions setup. Projects you can't open weren't checked either.",
      ),
    ).toBeTruthy();
    expect(
      screen.queryByText(/has its own GitHub Actions setup, so/),
    ).toBeNull();
  });

  it("creates nothing when the device agent's permissions cannot be given", async () => {
    mocks.checkPolicyGrants.mockImplementation(
      (request: {
        checkAgentPolicyGrantsForm: { policyGrants: { scope: string }[] };
      }) =>
        Promise.resolve({
          results: request.checkAgentPolicyGrantsForm.policyGrants.map(
            (grant) =>
              grant.scope === "org:hooks_ingest"
                ? { allowed: false, limitedBy: "caller" }
                : { allowed: true },
          ),
        }),
    );
    await reachRepositoryStep();
    const connect = screen.getByRole("button", {
      name: "Connect GitHub Actions",
    });
    await waitFor(() => expect(mocks.checkPolicyGrants).toHaveBeenCalled());
    fireEvent.click(connect);
    expect(
      await screen.findByText(/You do not hold org:hooks_ingest/),
    ).toBeTruthy();
    expect(mocks.createAgent).not.toHaveBeenCalled();
    expect(mocks.admitSubject).not.toHaveBeenCalled();
  });

  it("lists the plugins the job receives and the servers it cannot use", async () => {
    const everyone = {
      id: "plugin_ci",
      name: "CI tools",
      assignmentCount: 1,
      agentPluginsV1Compatible: true,
      autoCreated: false,
      createdAt: new Date(0),
    };
    mocks.plugins.mockReturnValue([
      everyone,
      {
        ...everyone,
        id: "plugin_none",
        name: "Unassigned",
        assignmentCount: 0,
      },
    ]);
    const servers = [
      {
        id: "s1",
        displayName: "GitHub",
        toolsetId: "toolset_one",
        policy: "required",
        sortOrder: 0,
        createdAt: new Date(0),
      },
      {
        id: "s2",
        displayName: "Billing",
        toolsetId: "toolset_billing",
        policy: "required",
        sortOrder: 1,
        createdAt: new Date(0),
      },
    ];
    // GitHub signs in through Speakeasy; Billing's own row has no
    // authorization server, so the job skips it whether or not it is given.
    mocks.mcpServers.mockResolvedValue({
      mcpServers: [
        {
          id: "server_one",
          name: "GitHub",
          slug: "github",
          projectId: "project_one",
          toolsetId: "toolset_one",
          userSessionIssuerId: "issuer_one",
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
        {
          id: "server_billing",
          name: "Billing",
          slug: "billing",
          projectId: "project_one",
          toolsetId: "toolset_billing",
          toolset: { hostingMcpServerId: "server_billing" },
          visibility: "private",
          networkAccessMode: "dual",
          createdAt: new Date(),
          updatedAt: new Date(),
        },
      ],
    });
    mocks.getPlugin.mockResolvedValue({
      ...everyone,
      assignments: [
        {
          id: "a",
          principalUrn: "*",
          installMode: "required",
          createdAt: new Date(0),
        },
      ],
      servers: [
        ...servers,
        {
          id: "s3",
          displayName: "Analytics",
          toolsetId: "toolset_analytics",
          policy: "required",
          sortOrder: 2,
          createdAt: new Date(0),
        },
      ],
    });
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await screen.findByRole("heading", { name: "What the job gets" });
    expect(await screen.findByText("CI tools")).toBeTruthy();
    expect(mocks.getPlugin).toHaveBeenCalledTimes(1);
    expect((await screen.findByText(/The job skips Billing/)).textContent).toBe(
      "The job skips Billing: a job gets its token from a Speakeasy authorization server, and that server has none.",
    );
    expect(
      await screen.findByText(/Release Bot cannot use Analytics,/),
    ).toBeTruthy();
    expect(screen.queryByText(/cannot use .*Billing/)).toBeNull();
  });

  it("fills the workflow with the organization and the hook events project", async () => {
    mocks.plugins.mockReturnValue([]);
    await reachRepositoryStep();
    fireEvent.click(
      screen.getByRole("button", { name: "Connect GitHub Actions" }),
    );
    await screen.findByRole("heading", { name: "What the job gets" });
    expect(
      screen.getByText(/No plugin in this project is installed for Everyone/),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const workflow = await screen.findByLabelText(
      ".github/workflows/speakeasy.yml",
    );
    expect(workflow.textContent).toContain("organization-id: org_example");
    expect(workflow.textContent).toContain("project: project-one");
    expect(workflow.textContent).toMatch(
      /anthropics\/claude-code-action@[0-9a-f]{40}/,
    );
    // The agents are tabs, like the ways to connect an agent with a key, each
    // labelled with the product's logo and name; the workflow is the panel.
    const tabs = screen.getByRole("tablist", { name: "Workflow agent" });
    const claude = screen.getByRole("tab", { name: "Claude Code" });
    expect(claude.getAttribute("aria-selected")).toBe("true");
    expect(claude.querySelector("svg")).toBeTruthy();
    expect(tabs.contains(claude)).toBe(true);
    expect(screen.getByRole("tabpanel").contains(workflow)).toBe(true);

    const codex = screen.getByRole("tab", { name: "OpenAI Codex" });
    expect(codex.querySelector("svg")).toBeTruthy();
    // Radix tabs select on mouse down, as a pointer press does.
    fireEvent.mouseDown(codex);
    expect(codex.getAttribute("aria-selected")).toBe("true");
    expect(workflow.textContent).toMatch(/openai\/codex-action@[0-9a-f]{40}/);
    expect(workflow.textContent).toContain(
      "openai-api-key: ${{ secrets.OPENAI_API_KEY }}",
    );
    expect(workflow.textContent).toContain("codex-home: ${{ env.CODEX_HOME }}");
    expect(workflow.textContent).not.toContain("anthropics/claude-code-action");
    expect(
      screen.getByRole("link", { name: "Codex action" }).getAttribute("href"),
    ).toBe("https://learn.chatgpt.com/docs/github-action");

    // Arrow keys move between the agents, as in any tab list.
    codex.focus();
    fireEvent.keyDown(codex, { key: "ArrowLeft" });
    await waitFor(() => expect(document.activeElement).toBe(claude));
    await waitFor(() =>
      expect(claude.getAttribute("aria-selected")).toBe("true"),
    );
    expect(workflow.textContent).toMatch(
      /anthropics\/claude-code-action@[0-9a-f]{40}/,
    );
    expect(workflow.textContent).not.toContain("openai/codex-action");
  });
});
