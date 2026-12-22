import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import type { RemoteMcpServerHeader } from "@gram/client/models/components/remotemcpserverheader.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CustomHeadersPanel } from "./CustomHeadersPanel";

const api = vi.hoisted(() => ({
  headers: [] as unknown[],
  servers: [] as unknown[],
  writable: new Set<string>(),
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
  credentials: [] as unknown[],
  invalidateCredentials: vi.fn(async () => {}),
}));

vi.mock("@gram/client/react-query/remoteMcpServerHeaders.js", async () => {
  const { useQuery } = await import("@tanstack/react-query");
  const key = ["headers"];
  return {
    useRemoteMcpServerHeaders: () =>
      useQuery({ queryKey: key, queryFn: () => ({ headers: api.headers }) }),
    setRemoteMcpServerHeadersData: (
      client: QueryClient,
      _key: unknown,
      data: unknown,
    ) => client.setQueryData(key, data),
    invalidateAllRemoteMcpServerHeaders: (client: QueryClient) =>
      client.invalidateQueries({ queryKey: key }),
  };
});
vi.mock("@gram/client/react-query/createRemoteMcpServerHeader.js", () => ({
  useCreateRemoteMcpServerHeaderMutation: () => ({
    mutateAsync: api.create,
    reset: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/updateRemoteMcpServerHeader.js", () => ({
  useUpdateRemoteMcpServerHeaderMutation: () => ({
    mutateAsync: api.update,
    reset: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/deleteRemoteMcpServerHeader.js", () => ({
  useDeleteRemoteMcpServerHeaderMutation: () => ({
    mutateAsync: api.remove,
    reset: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: () => ({
    data: { mcpServers: api.servers },
    isLoading: false,
    isError: false,
  }),
}));
vi.mock("@gram/client/react-query/mcpServerAuthentication.js", () => ({
  useMcpServerAuthentication: () => ({ data: { clients: api.credentials } }),
}));
vi.mock("./authentication/authClientQueries", () => ({
  invalidateAuthClientQueries: api.invalidateCredentials,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (_scope: string, id: string) => api.writable.has(id),
  }),
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    mcp: { details: { settings: { href: (id: string) => `/mcp/${id}` } } },
  }),
}));

type Fields = Partial<RemoteMcpServerHeader> & { id: string; name: string };

function header(fields: Fields): RemoteMcpServerHeader {
  return {
    value: "acme",
    isRequired: false,
    isSecret: false,
    createdAt: new Date(0),
    updatedAt: new Date(0),
    ...fields,
  };
}

function server(id: string, name: string): McpServer {
  return {
    id,
    name,
    projectId: "project-1",
    remoteMcpServerId: "remote-1",
  } as McpServer;
}

const tenant = header({ id: "h-tenant", name: "X-Tenant" });
const secret = header({
  id: "h-key",
  name: "X-Api-Key",
  isSecret: true,
  value: "***",
});

let queryClient: QueryClient;

async function renderSection(
  headers: RemoteMcpServerHeader[],
  hash = "#custom-headers",
): Promise<void> {
  api.headers = headers;
  queryClient = new QueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/settings${hash}`]}>
        <CustomHeadersPanel
          mcpServer={server("server-1", "Primary")}
          remoteMcpServerId="remote-1"
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  await waitFor(() => expect(screen.queryByText("Loading…")).toBeNull());
}

const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const click = (name: string) =>
  fireEvent.click(screen.getByRole("button", { name }));

beforeEach(() => {
  api.servers = [server("server-1", "Primary")];
  api.credentials = [];
  api.writable = new Set(["server-1", "server-2"]);
  api.create.mockImplementation(async ({ request }) => {
    const created = header({
      id: "h-new",
      ...request.createServerHeaderForm,
    });
    api.headers = [...api.headers, created];
    return created;
  });
  api.update.mockImplementation(async ({ request }) => {
    const { value, ...form } = request.updateServerHeaderForm;
    const updated = header({ ...form, value: form.isSecret ? "***" : value });
    api.headers = api.headers.map((row) =>
      (row as RemoteMcpServerHeader).id === updated.id ? updated : row,
    );
    return updated;
  });
  api.remove.mockImplementation(async ({ request }) => {
    api.headers = api.headers.filter(
      (row) => (row as RemoteMcpServerHeader).id !== request.id,
    );
  });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("CustomHeadersPanel", () => {
  it("adds, edits and removes headers in one save", async () => {
    await renderSection([
      tenant,
      header({ id: "h-old", name: "X-Old", value: "1" }),
    ]);
    type("Value for X-Tenant", "globex");
    click("Remove X-Old");
    click("Add header");
    const rows = screen.getAllByRole("listitem");
    const added = within(rows[rows.length - 1]!);
    fireEvent.change(added.getByLabelText("Header name"), {
      target: { value: "X-Region" },
    });
    type("Value for X-Region", "eu");
    click("Save");

    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Save" })).toBeNull(),
    );
    expect(api.remove).toHaveBeenCalledWith({ request: { id: "h-old" } });
    expect(api.update).toHaveBeenCalledWith({
      request: {
        updateServerHeaderForm: expect.objectContaining({
          id: "h-tenant",
          value: "globex",
        }),
      },
    });
    expect(api.create).toHaveBeenCalledWith({
      request: {
        createServerHeaderForm: expect.objectContaining({
          remoteMcpServerId: "remote-1",
          name: "X-Region",
          value: "eu",
          isSecret: true,
        }),
      },
    });
    expect(screen.getByDisplayValue("globex")).toBeTruthy();
    // New headers start out secret, and a saved secret is never shown again.
    expect(screen.getByLabelText("Value for X-Region")).toBeTruthy();
    expect(screen.queryByDisplayValue("eu")).toBeNull();
  });

  it("retries only what a failed save left unsaved", async () => {
    await renderSection([tenant]);
    type("Value for X-Tenant", "globex");
    click("Add header");
    fireEvent.change(screen.getAllByLabelText("Header name")[1]!, {
      target: { value: "X-Region" },
    });
    type("Value for X-Region", "eu");
    api.create.mockRejectedValueOnce(new Error("Name already in use"));
    click("Save");
    await screen.findByText("Name already in use");
    expect(screen.getByDisplayValue("eu")).toBeTruthy();

    click("Save");
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Save" })).toBeNull(),
    );
    expect(api.update).toHaveBeenCalledTimes(1);
    expect(api.create).toHaveBeenCalledTimes(2);
  });

  it("replaces a secret without ever showing the stored one", async () => {
    await renderSection([secret]);
    const value = screen.getByLabelText<HTMLInputElement>(
      "Value for X-Api-Key",
    );
    expect(value.value).toBe("");
    expect(value.type).toBe("password");
    fireEvent.click(screen.getByRole("checkbox", { name: /^Secret/ }));
    expect(screen.getByText(/again to store it as plain text/)).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: /^Secret/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: /^Required/ }));
    click("Save");
    await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));
    expect(api.update.mock.calls[0]![0].request.updateServerHeaderForm).toEqual(
      {
        id: "h-key",
        name: "X-Api-Key",
        description: undefined,
        isRequired: true,
        isSecret: true,
        value: undefined,
      },
    );
  });

  it("keeps a new secret masked while it saves", async () => {
    await renderSection([secret]);
    let finish = () => {};
    api.update.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = () => resolve(secret);
        }),
    );
    type("Value for X-Api-Key", "replacement");
    click("Save");
    const value = screen.getByLabelText<HTMLInputElement>(
      "Value for X-Api-Key",
    );
    await waitFor(() => expect(value.disabled).toBe(true));
    expect(
      screen.getByLabelText<HTMLInputElement>("Value for X-Api-Key").type,
    ).toBe("password");
    finish();
    await screen.findByPlaceholderText(/Enter a new value/);
  });

  it("removes a secret header without a second question", async () => {
    await renderSection([secret]);
    click("Remove X-Api-Key");
    click("Save");
    await waitFor(() => expect(api.remove).toHaveBeenCalledTimes(1));
    await screen.findByText("No custom headers.");
  });

  it("warns that a credential's value wins, and still saves", async () => {
    api.credentials = [
      {
        name: "Acme sign-in",
        enabled: true,
        clientType: "remote_session",
        authClientSource: "admin",
        headers: [],
      },
    ];
    await renderSection([]);
    click("Add header");
    type("Header name", "authorization");
    type("Value for authorization", "Bearer token");
    expect(
      screen.getByText(/Acme sign-in also sets authorization/),
    ).toBeTruthy();
    click("Save");
    await waitFor(() => expect(api.create).toHaveBeenCalledTimes(1));
  });

  it("stays closed under Advanced until headers, a link or edits open it", async () => {
    await renderSection([], "");
    const advanced = () =>
      screen.getByRole<HTMLButtonElement>("button", { name: "Advanced" });
    expect(screen.queryByRole("button", { name: "Add header" })).toBeNull();
    click("Advanced");
    click("Add header");
    expect(advanced().disabled).toBe(true);
    click("Cancel");
    click("Advanced");
    expect(screen.queryByRole("button", { name: "Add header" })).toBeNull();
    cleanup();

    await renderSection([], "#custom-headers");
    expect(screen.getByRole("button", { name: "Add header" })).toBeTruthy();
    cleanup();

    await renderSection([tenant], "");
    expect(await screen.findByLabelText("Value for X-Tenant")).toBeTruthy();
  });

  it("drops an edit that was undone, so a later refresh wins", async () => {
    await renderSection([tenant]);
    type("Value for X-Tenant", "globex");
    type("Value for X-Tenant", "acme");
    api.headers = [{ ...tenant, value: "initech" }];
    await queryClient.invalidateQueries({ queryKey: ["headers"] });
    expect(await screen.findByDisplayValue("initech")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  });

  it("blocks Save and says why while a header is incomplete", async () => {
    await renderSection([]);
    click("Add header");
    expect(screen.getByText("Every header needs a name.")).toBeTruthy();
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Save" }).disabled,
    ).toBe(true);
    click("Cancel");
    expect(screen.getByText("No custom headers.")).toBeTruthy();
  });

  it("names the other servers that share the headers", async () => {
    api.servers = [
      server("server-1", "Primary"),
      server("server-2", "Secondary"),
    ];
    await renderSection([tenant]);
    expect(
      screen.getByRole("link", { name: "Secondary" }).getAttribute("href"),
    ).toBe("/mcp/server-2");
    expect(screen.getByRole("button", { name: "Add header" })).toBeTruthy();
  });

  it("is read-only without write on every server that shares the headers", async () => {
    api.servers = [
      server("server-1", "Primary"),
      server("server-2", "Secondary"),
    ];
    api.writable = new Set(["server-1"]);
    await renderSection([tenant]);
    expect(
      screen.getByLabelText<HTMLInputElement>("Value for X-Tenant").disabled,
    ).toBe(true);
    expect(screen.queryByRole("button", { name: "Add header" })).toBeNull();
    expect(screen.getByText(/Only people who can edit every/)).toBeTruthy();
  });
});
