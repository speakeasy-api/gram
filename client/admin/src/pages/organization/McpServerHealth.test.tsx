import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { routeTree } from "@/routeTree.gen";
import { anOrganization, aProject } from "@/test/fixtures";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getSession: vi.fn(),
  getOrganization: vi.fn(),
  listOrganizationProjects: vi.fn(),
  healthFetch: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    getSession: mocks.getSession,
    getOrganization: mocks.getOrganization,
    listOrganizationProjects: mocks.listOrganizationProjects,
  };
});

const ORG = anOrganization();
const PROJECT = aProject({ id: "proj_1", name: "default", slug: "default" });
const SERVER_ID = "srv_crm";

// The wire shape, snake_case, as the admin endpoint answers. Invented values.
const CLIENT = {
  id: "rsc_1",
  registration: "static",
  token_endpoint_auth_method: "client_secret_post",
  scope: ["api", "refresh_token"],
  grant_types: ["authorization_code", "refresh_token"],
  has_identity_provider_connection: false,
  attachment_scope: "project",
  session_inactivity_timeout_seconds: 86400,
  session_maximum_duration_seconds: 2592000,
  issuer: {
    id: "rsi_1",
    slug: "crm-upstream",
    name: "Example CRM",
    issuer: "https://login.example.test",
    attachment_scope: "global",
    networking: "public",
    oidc: true,
    passthrough: false,
    pkce: "supported",
    cimd_supported: false,
    metadata_fetched_at: "2026-09-29T07:40:00Z",
  },
  sessions: {
    linked_subjects: 5,
    reauthorizations: 7,
    first_linked_at: "2026-08-14T10:00:00Z",
    validation_status_counts: { valid: 4, rejected_by_member: 1 },
  },
};

const ISSUER = {
  id: "usi_1",
  slug: "crm-login",
  classification: "custom",
  authn_challenge_mode: "interactive",
  session_duration_hours: 1080,
  session_inactivity_timeout_seconds: 604800,
  attachment_scope: "project",
  dynamic_client_registration_admission_mode: "disabled",
  dynamic_client_registration_admission_mode_unrecognized: false,
  use_authentication_host: false,
  authorization_server_mode: "shared",
  issuer_url_pinned: false,
  other_servers_using_issuer: [],
  created_at: "2026-08-12T00:00:00Z",
  sessions: {
    distinct_subjects_ever: 12,
    distinct_subjects_in_window: 4,
    first_issued_at: "2026-08-14T10:00:00Z",
    last_issued_at: "2026-09-29T09:12:00Z",
    live: 3,
  },
  remote_session_clients: [CLIENT],
};

const SERVER = {
  id: SERVER_ID,
  name: "crm",
  source: "remote",
  visibility: "private",
  created_at: "2026-08-12T00:00:00Z",
};

function series(windowDays: number) {
  const weekly = windowDays === 90;
  const step = weekly ? 7 : 1;
  const count = weekly ? 13 : windowDays;
  return {
    bucket_seconds: step * 86_400,
    daily: Array.from({ length: count }, (_, i) => ({
      bucket_start: new Date(Date.UTC(2026, 8, 1 + i * step)).toISOString(),
      total: 30,
      failed: i === 3 ? 6 : 0,
    })),
  };
}

function enabled(windowDays: number) {
  return {
    type: "logging:enabled",
    window_days: windowDays,
    watermark: "2026-09-29T09:10:00Z",
    outcomes: {
      success: 400,
      unauthorized: 3,
      client_error: 5,
      server_error: 6,
      blocked: 1,
      failed: 3,
      unknown: 2,
    },
    ...series(windowDays),
  };
}

type Body = Record<string, unknown>;
let respond: (windowDays: number) => Body;

function withIssuer(windowDays: number): Body {
  return {
    server: SERVER,
    correlation: { url_slug: "crm-9c1e", mcp_server_id: SERVER_ID },
    user_session_issuer: ISSUER,
    tool_calls: enabled(windowDays),
  };
}

function requestUrl(input: RequestInfo | URL): URL {
  if (input instanceof Request) return new URL(input.url);
  return new URL(String(input), window.location.origin);
}

const TOOL_CALLS_PATH = "/admin/project.mcpServerToolCalls";
const SET_PIN_PATH = "/admin/project.setMcpServerScopePin";

const RESOURCE_SCOPES = {
  resource_url: "https://mcp.example.test/mcp",
  pinned_scopes: ["read"],
  advertised_scopes_known: true,
  advertised_scopes: ["read", "write"],
  challenge_scopes: [],
  shared_server_count: 1,
  clients: [
    {
      client_id: "rsc_1",
      scope_source: "client_scope",
      requested_scopes: ["api"],
      unadvertised_pinned_scopes: [],
      pin_would_decide: false,
    },
  ],
};

// Set by a test to hold or fail the telemetry read on its own.
let toolCallsResponse: Promise<Response> | undefined;

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const writeText = vi.fn(() => Promise.resolve());

beforeEach(() => {
  for (const mock of Object.values(mocks)) mock.mockReset();
  mocks.getSession.mockResolvedValue({ email: "ops@example.test", name: "" });
  mocks.getOrganization.mockResolvedValue(ORG);
  mocks.listOrganizationProjects.mockResolvedValue({ projects: [PROJECT] });
  respond = withIssuer;
  toolCallsResponse = undefined;
  // A fixture is written whole, the way a reader thinks of the server; the
  // two endpoints each answer with their half of it.
  mocks.healthFetch.mockImplementation((input: RequestInfo | URL) => {
    const url = requestUrl(input);
    const windowDays = Number(url.searchParams.get("window_days"));
    const { tool_calls: toolCalls, ...config } = respond(windowDays);
    if (url.pathname === "/admin/project.mcpServerHealth") {
      return Promise.resolve(json(config));
    }
    if (url.pathname === "/admin/mcpServerSources") {
      return Promise.resolve(json({ sources: [] }));
    }
    if (url.pathname === TOOL_CALLS_PATH) {
      return toolCallsResponse ?? Promise.resolve(json(toolCalls));
    }
    if (url.pathname === SET_PIN_PATH) {
      return Promise.resolve(json(RESOURCE_SCOPES));
    }
    return Promise.resolve(new Response("not found", { status: 404 }));
  });
  vi.stubGlobal("fetch", mocks.healthFetch);
  writeText.mockClear();
  Object.defineProperty(navigator, "clipboard", {
    value: { writeText },
    configurable: true,
    writable: true,
  });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function open(search = `project=${PROJECT.id}`) {
  return renderRouteTree(routeTree, {
    initialPath: `/organizations/${ORG.slug}/mcp-servers/${SERVER_ID}?${search}`,
  });
}

function requestsTo(pathname: string): URL[] {
  return mocks.healthFetch.mock.calls
    .map(([input]) => requestUrl(input))
    .filter((url) => url.pathname === pathname);
}

function healthRequests(): URL[] {
  return requestsTo("/admin/project.mcpServerHealth");
}

function card(name: string): HTMLElement {
  return screen.getByRole("group", { name });
}

describe("McpServerHealth", () => {
  it("asks for the server in its project over the default window", async () => {
    await open();
    await screen.findByRole("heading", { name: "crm" });

    const [request] = healthRequests();
    expect(Object.fromEntries(request!.searchParams)).toEqual({
      organization_id: ORG.id,
      project_id: PROJECT.id,
      mcp_server_id: SERVER_ID,
      window_days: "14",
    });
  });

  it("draws a server with an issuer and an outbound session client", async () => {
    await open();
    await screen.findByRole("heading", { name: "crm" });

    // The server's header replaces the organization's.
    expect(screen.queryByRole("button", { name: /Open in Dashboard/ })).toBe(
      null,
    );
    expect(card("MCP Sign-in").textContent).toContain("Configured");
    expect(card("MCP Sign-in").textContent).toContain(
      "7 days inactivity, 45 days maximum · 1 Client",
    );
    expect(
      screen.getByText("Shared by the issuer · issuer URL not pinned"),
    ).toBeTruthy();
    const issuerRegion = screen.getByRole("region", {
      name: "MCP Sign-in",
    });
    expect(
      within(issuerRegion).getByText("DCR admission").nextElementSibling
        ?.textContent,
    ).toBe("Disabled");
    expect(
      within(issuerRegion).getByText("Inactivity timeout").nextElementSibling
        ?.textContent,
    ).toBe("7 days");
    expect(
      within(issuerRegion).getByText("Maximum session length")
        .nextElementSibling?.textContent,
    ).toBe("45 days");
    expect(card("People signed in").textContent).toContain("12 ever");
    expect(card("People signed in").textContent).toContain(
      "4 in window · 3 live sessions",
    );
    expect(card("Accounts linked").textContent).toContain("1 invalid");
    expect(card("Tool calls").textContent).toContain("420");
    expect(card("Tool calls").textContent).toContain("4.3% failed");
    expect(card("Tool calls").textContent).toContain(
      "18 failed · 3 unauthorized",
    );

    expect(
      screen.getByRole("heading", { name: "Tool calls per day" }),
    ).toBeTruthy();
    expect(screen.getByText(/failed means status 400 or above/)).toBeTruthy();
    // The chart and the card count different calls, and the page says so.
    expect(
      screen.getByText(/The chart counts calls that reach the server directly/),
    ).toBeTruthy();

    const clients = screen.getByRole("region", {
      name: "Clients",
    });
    expect(within(clients).getByText("Example CRM")).toBeTruthy();
    expect(
      within(clients).getByText("(shared by every organization)"),
    ).toBeTruthy();
    expect(within(clients).getByText("4 valid")).toBeTruthy();
    expect(
      within(clients).getByText("Connection limits").nextElementSibling
        ?.textContent,
    ).toBe("1 day inactivity · 30 days maximum");
    expect(within(clients).getByText("1 rejected by member")).toBeTruthy();
  });

  it("links both logs to Datadog, filtered to the server", async () => {
    await open();
    await screen.findByRole("heading", { name: "crm" });

    const tail = new URL(
      screen
        .getByRole("link", { name: /Tool call tail/ })
        .getAttribute("href")!,
    );
    expect(tail.origin + tail.pathname).toBe(
      "https://app.datadoghq.com/logs/livetail",
    );
    expect(tail.searchParams.get("query")).toContain('"/mcp/crm-9c1e"');

    const login = new URL(
      screen
        .getByRole("link", { name: /Login challenge logs/ })
        .getAttribute("href")!,
    );
    expect(login.searchParams.get("query")).toBe(
      '@gram.toolset.mcp_slug:"crm-9c1e" OR @gram.oauth.issuer:"https://login.example.test"',
    );
    expect(login.searchParams.get("from_ts")).toBeTruthy();
  });

  it("copies the Admin MCP prompt", async () => {
    await open();
    const copy = await screen.findByRole("button", { name: "Copy prompt" });
    expect(
      screen.getByText("Investigate with the Speakeasy Admin MCP server"),
    ).toBeTruthy();
    await act(async () => {
      fireEvent.click(copy);
      await Promise.resolve();
    });

    expect(writeText).toHaveBeenCalledTimes(1);
    const [prompt] = writeText.mock.calls[0] as unknown as [string];
    expect(prompt).toContain("Using the Speakeasy Admin MCP server");
    expect(prompt).not.toContain("Platform MCP");
    expect(prompt).toContain(`MCP server with mcp_id ${SERVER_ID}.`);
    expect(prompt).toContain('named "crm" in the project "default"');
  });

  it("drops the tail and searches login logs by issuer when there is no slug", async () => {
    respond = (windowDays) => ({
      ...withIssuer(windowDays),
      correlation: { mcp_server_id: SERVER_ID },
    });
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(screen.queryByRole("link", { name: /Tool call tail/ })).toBe(null);
    const login = new URL(
      screen
        .getByRole("link", { name: /Login challenge logs/ })
        .getAttribute("href")!,
    );
    expect(login.searchParams.get("query")).toBe(
      '@gram.oauth.issuer:"https://login.example.test"',
    );
  });

  it("reads a sign-in and Client without limits as none", async () => {
    respond = (windowDays) => {
      const body = withIssuer(windowDays);
      const { session_inactivity_timeout_seconds: _issuerTimeout, ...issuer } =
        ISSUER;
      const {
        session_inactivity_timeout_seconds: _clientTimeout,
        session_maximum_duration_seconds: _clientMaximum,
        ...client
      } = CLIENT;
      return {
        ...body,
        user_session_issuer: {
          ...issuer,
          session_duration_hours: 336,
          remote_session_clients: [client],
        },
      };
    };
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(card("MCP Sign-in").textContent).toContain(
      "14 days maximum · 1 Client",
    );
    const issuerRegion = screen.getByRole("region", { name: "MCP Sign-in" });
    expect(
      within(issuerRegion).getByText("Inactivity timeout").nextElementSibling
        ?.textContent,
    ).toBe("None");
    const clients = screen.getByRole("region", { name: "Clients" });
    expect(
      within(clients).getByText("Connection limits").nextElementSibling
        ?.textContent,
    ).toBe("None");
  });

  it("draws no validation badges for a client never validated", async () => {
    respond = (windowDays) => {
      const body = withIssuer(windowDays);
      return {
        ...body,
        user_session_issuer: {
          ...ISSUER,
          remote_session_clients: [
            {
              ...CLIENT,
              sessions: { ...CLIENT.sessions, validation_status_counts: {} },
            },
          ],
        },
      };
    };
    await open();
    await screen.findByRole("heading", { name: "crm" });

    const clients = screen.getByRole("region", {
      name: "Clients",
    });
    expect(within(clients).getByText("Not validated yet")).toBeTruthy();
    expect(within(clients).queryByText(/\bvalid\b/)).toBe(null);
    expect(card("Accounts linked").textContent).not.toContain("invalid");
  });

  it("says so rather than drawing an empty grid when no calls reached the server", async () => {
    respond = (windowDays) => {
      const body = withIssuer(windowDays);
      const toolCalls = enabled(windowDays);
      return {
        ...body,
        tool_calls: {
          ...toolCalls,
          daily: toolCalls.daily.map((d) => ({ ...d, total: 0, failed: 0 })),
        },
      };
    };
    await open();
    await screen.findByText(
      "No calls reached the server directly in this window.",
    );
    // The plot stays, so the page below does not move.
    expect(
      screen.getByRole("img", {
        name: /Tool calls per day.*0 calls, none failed/,
      }),
    ).toBeTruthy();
  });

  it("says a shared issuer's counts cover every project using it", async () => {
    respond = (windowDays) => ({
      ...withIssuer(windowDays),
      user_session_issuer: { ...ISSUER, attachment_scope: "organization" },
    });
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(card("People signed in").textContent).toContain(
      "Counts cover every project using this issuer",
    );
    expect(
      screen.getByRole("region", { name: "MCP Sign-in" }).textContent,
    ).toContain("Counts cover every project using this issuer");
  });

  it("keeps a project issuer's counts unqualified and captions linked accounts", async () => {
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(screen.queryByText(/every project using this issuer/)).toBe(null);
    expect(
      within(screen.getByRole("region", { name: "Clients" })).getByText(
        "Counted for this client across every issuer it serves.",
      ),
    ).toBeTruthy();
  });

  it("draws the configuration while telemetry is still loading", async () => {
    toolCallsResponse = new Promise(() => {});
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(card("People signed in").textContent).toContain("12 ever");
    expect(card("Tool calls").textContent).toContain("Loading...");
    expect(screen.getByText("Loading tool calls...")).toBeTruthy();
    expect(screen.getByRole("region", { name: "Clients" })).toBeTruthy();
  });

  it("keeps the configuration when telemetry fails, and retries telemetry alone", async () => {
    toolCallsResponse = Promise.resolve(
      json(
        { name: "unexpected", message: "upstream said something private" },
        500,
      ),
    );
    await open();
    await screen.findByText("Tool calls couldn't be loaded.");
    // Fixed copy only: the server's error text never reaches the page.
    expect(screen.queryByText(/something private/)).toBe(null);

    expect(card("Tool calls").textContent).toContain("Unavailable");
    expect(card("MCP Sign-in").textContent).toContain("Configured");
    expect(screen.getByRole("region", { name: "MCP Sign-in" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /Tool call tail/ })).toBeTruthy();

    const configReads = healthRequests().length;
    const telemetryReads = requestsTo(TOOL_CALLS_PATH).length;
    toolCallsResponse = undefined;
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));

    await screen.findByRole("heading", { name: "Tool calls per day" });
    await waitFor(() =>
      expect(card("Tool calls").textContent).toContain("420"),
    );
    expect(requestsTo(TOOL_CALLS_PATH).length).toBe(telemetryReads + 1);
    expect(healthRequests().length).toBe(configReads);
  });

  it("offers a retry, not the error text, when the configuration fails", async () => {
    mocks.healthFetch.mockImplementation((input: RequestInfo | URL) =>
      Promise.resolve(
        requestUrl(input).pathname === "/admin/project.mcpServerHealth"
          ? json(
              {
                name: "unexpected",
                message: "upstream said something private",
              },
              500,
            )
          : new Response("not found", { status: 404 }),
      ),
    );
    await open();
    await screen.findByText("Server health couldn't be loaded.");
    expect(screen.queryByText(/something private/)).toBe(null);
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("never shows the last server's report while another server loads", async () => {
    respond = (windowDays) => ({
      ...withIssuer(windowDays),
      user_session_issuer: {
        ...ISSUER,
        other_servers_using_issuer: [{ id: "srv_other", name: "Other" }],
      },
    });
    const { router } = await open();
    await screen.findByRole("heading", { name: "crm" });

    // The next server's reads stay open, so only a stand-in could fill them.
    const answer = mocks.healthFetch.getMockImplementation()!;
    mocks.healthFetch.mockImplementation((input: RequestInfo | URL) =>
      requestUrl(input).searchParams.get("mcp_server_id") === "srv_other"
        ? new Promise(() => {})
        : answer(input),
    );
    fireEvent.click(screen.getByRole("link", { name: "Other" }));

    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        `/organizations/${ORG.slug}/mcp-servers/srv_other`,
      ),
    );
    await screen.findByText("Loading...");
    expect(screen.queryByRole("heading", { name: "crm" })).toBe(null);
  });

  it("keeps the crumb and today's dates while a new window loads", async () => {
    await open();
    await screen.findByRole("heading", { name: "Tool calls per day" });
    const nav = screen.getByRole("navigation", { name: "breadcrumb" });
    await waitFor(() => expect(within(nav).getByText("crm")).toBeTruthy());

    // The 30-day reads stay open, so the 14-day answer stands in for them.
    const answer = mocks.healthFetch.getMockImplementation()!;
    mocks.healthFetch.mockImplementation((input: RequestInfo | URL) =>
      requestUrl(input).searchParams.get("window_days") === "30"
        ? new Promise(() => {})
        : answer(input),
    );
    fireEvent.keyDown(screen.getByRole("combobox", { name: "Window" }), {
      key: "ArrowDown",
    });
    fireEvent.click(
      await screen.findByRole("option", { name: "Last 30 days" }),
    );
    await waitFor(() =>
      expect(healthRequests().at(-1)!.searchParams.get("window_days")).toBe(
        "30",
      ),
    );

    expect(within(nav).getByText("crm")).toBeTruthy();
    // A stand-in has no answer time of its own; the page must not read that
    // as the epoch.
    expect(document.body.textContent).not.toContain("1970");
    const login = new URL(
      screen
        .getByRole("link", { name: /Login challenge logs/ })
        .getAttribute("href")!,
    );
    expect(Number(login.searchParams.get("to_ts"))).toBeGreaterThan(
      Date.UTC(2020, 0, 1),
    );
  });

  it("names a legacy auth mode when there is no issuer", async () => {
    respond = (windowDays) => ({
      server: { ...SERVER, source: "toolset_only", visibility: "public" },
      correlation: { url_slug: "docs" },
      legacy_auth: "external_oauth",
      tool_calls: enabled(windowDays),
    });
    await open();
    await screen.findByRole("heading", { name: "crm" });

    expect(card("MCP Sign-in").textContent).toContain("legacy: external OAuth");
    expect(card("People signed in").textContent).toContain(
      "No issuer, so no sessions to count",
    );
    expect(screen.queryByRole("region", { name: "Clients" })).toBe(null);
  });

  it("says logging is off rather than showing zeros", async () => {
    respond = () => ({
      server: SERVER,
      correlation: { url_slug: "crm-9c1e" },
      legacy_auth: "gram_private",
      tool_calls: { type: "logging:disabled" },
    });
    await open();
    await screen.findByText("Logging is off for this organization");

    expect(card("Tool calls").textContent).toContain("Unknown");
    expect(screen.queryByRole("heading", { name: /Tool calls per/ })).toBe(
      null,
    );
    expect(
      screen
        .getByRole("link", { name: "Review features" })
        .getAttribute("href"),
    ).toBe(`/organizations/${ORG.slug}/features`);
    // The tail works from ingress logs, so it stays with logging off.
    expect(screen.getByRole("link", { name: /Tool call tail/ })).toBeTruthy();
  });

  it("re-queries from the window picker and switches to weekly buckets at 90 days", async () => {
    const { router } = await open();
    await screen.findByRole("heading", { name: "Tool calls per day" });

    fireEvent.keyDown(screen.getByRole("combobox", { name: "Window" }), {
      key: "ArrowDown",
    });
    fireEvent.click(
      await screen.findByRole("option", { name: "Last 90 days" }),
    );

    await screen.findByRole("heading", { name: "Tool calls per week" });
    // Weekly buckets name the week they start, whatever weekday that is.
    expect(
      screen.getByRole("img", { name: /the worst week was the week of Sep/ }),
    ).toBeTruthy();
    expect(router.state.location.search).toEqual({
      project: PROJECT.id,
      window: 90,
    });
    // Both reads take the window: the configuration counts people in it.
    expect(healthRequests().at(-1)!.searchParams.get("window_days")).toBe("90");
    expect(
      requestsTo(TOOL_CALLS_PATH).at(-1)!.searchParams.get("window_days"),
    ).toBe("90");
  });

  it("keeps the project on the MCP Servers crumb and leaves the others bare", async () => {
    await open("project=proj_1&window=30");
    await screen.findByRole("heading", { name: "crm" });

    const nav = screen.getByRole("navigation", { name: "breadcrumb" });
    await waitFor(() => expect(within(nav).getByText("crm")).toBeTruthy());
    expect(
      within(nav)
        .getByRole("link", { name: "MCP Servers" })
        .getAttribute("href"),
    ).toBe(`/organizations/${ORG.slug}/mcp-servers?project=${PROJECT.id}`);
    expect(
      within(nav).getByRole("link", { name: ORG.name }).getAttribute("href"),
    ).toBe(`/organizations/${ORG.slug}`);
    expect(
      within(nav)
        .getByRole("link", { name: "Organizations" })
        .getAttribute("href"),
    ).toBe("/organizations");
  });

  it("sends an address with no project back to the list", async () => {
    const { router } = await open("");
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        `/organizations/${ORG.slug}/mcp-servers`,
      ),
    );
    expect(healthRequests()).toEqual([]);
    expect(requestsTo(TOOL_CALLS_PATH)).toEqual([]);
  });

  describe("login scopes", () => {
    function withScopes(windowDays: number): Body {
      return { ...withIssuer(windowDays), resource_scopes: RESOURCE_SCOPES };
    }

    it("shows the pin and what each client would request", async () => {
      respond = withScopes;
      await open();

      const scopes = await screen.findByRole("region", {
        name: "Login scopes",
      });
      expect(
        (within(scopes).getByLabelText("Pinned scopes") as HTMLInputElement)
          .value,
      ).toBe("read");
      expect(within(scopes).getByText("read write")).toBeTruthy();
      expect(
        within(scopes).getByText("1 other server on this URL"),
      ).toBeTruthy();
      expect(within(scopes).getByText("Client's own scopes")).toBeTruthy();
      expect(within(scopes).getByText(/a pin would not apply/)).toBeTruthy();
      expect(
        within(scopes).getByText(/protected resource metadata/),
      ).toBeTruthy();
    });

    it("saves an edited pin for the server", async () => {
      respond = withScopes;
      await open();
      const scopes = await screen.findByRole("region", {
        name: "Login scopes",
      });

      fireEvent.change(within(scopes).getByLabelText("Pinned scopes"), {
        target: { value: "read write read" },
      });
      const readsBeforeSave = healthRequests().length;
      fireEvent.click(within(scopes).getByRole("button", { name: "Save" }));

      await waitFor(() => expect(requestsTo(SET_PIN_PATH)).toHaveLength(1));
      // A successful write refetches the report.
      await waitFor(() =>
        expect(healthRequests().length).toBeGreaterThan(readsBeforeSave),
      );
      const call = mocks.healthFetch.mock.calls.find(
        ([input]) => requestUrl(input).pathname === SET_PIN_PATH,
      );
      const body = (await (call![0] as Request).json()) as unknown;
      expect(body).toEqual({
        organization_id: ORG.id,
        project_id: PROJECT.id,
        mcp_server_id: SERVER_ID,
        scopes: ["read", "write"],
      });
    });

    it("leaves Save off until the pin changes", async () => {
      respond = withScopes;
      await open();
      const scopes = await screen.findByRole("region", {
        name: "Login scopes",
      });

      const save = within(scopes).getByRole("button", { name: "Save" });
      expect((save as HTMLButtonElement).disabled).toBe(true);
    });

    it("draws no login scopes for a server without a remote backend", async () => {
      respond = (windowDays) => ({
        server: { ...SERVER, source: "toolset_only", visibility: "public" },
        correlation: { url_slug: "docs" },
        tool_calls: enabled(windowDays),
      });
      await open();
      await screen.findByRole("heading", { name: "crm" });

      expect(screen.queryByRole("region", { name: "Login scopes" })).toBe(null);
    });
  });
});

it.each(["toolset", "toolset_only"])(
  "shows Sources below Logs for %s servers",
  async (source) => {
    respond = (days) => ({
      ...withIssuer(days),
      server: { ...SERVER, source },
    });
    await open();
    const heading = await screen.findByRole("heading", { name: "Sources" });
    const logs = screen.getByRole("heading", { name: "Logs" });
    expect(
      logs.compareDocumentPosition(heading) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(await screen.findByText("No OpenAPI sources.")).toBeTruthy();
  },
);

it.each(["remote", "tunneled", "unproxied"])(
  "does not fetch sources for %s servers",
  async (source) => {
    respond = (days) => ({
      ...withIssuer(days),
      server: { ...SERVER, source },
    });
    await open();
    await screen.findByRole("heading", { name: "Logs" });
    expect(screen.queryByRole("heading", { name: "Sources" })).toBeNull();
    expect(requestsTo("/admin/mcpServerSources")).toHaveLength(0);
  },
);
