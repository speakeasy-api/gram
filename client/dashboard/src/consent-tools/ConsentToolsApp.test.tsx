import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { StreamableHTTPError } from "@modelcontextprotocol/sdk/client/streamableHttp.js";

import {
  CARD_ATTRIBUTE,
  CARD_STATUS_ATTRIBUTE,
  CHAINED_ATTRIBUTE,
  CHAIN_REJECTED_EVENT,
  ConsentToolsApp,
  type ConsentToolsAppProps,
} from "./ConsentToolsApp";
import {
  ACCESS_DENIED_HEADER,
  CONNECTION_FAILED_HEADER,
} from "./consentInventory";
import { parsePrefillBootstrap } from "./prefill";

const listTools = vi.fn();
const connect = vi.fn();
const close = vi.fn();
const terminateSession = vi.fn();
const transportCtor = vi.fn();

vi.mock("@modelcontextprotocol/sdk/client/index.js", () => ({
  Client: class {
    connect = connect;
    listTools = listTools;
    close = close;
  },
}));

vi.mock("@modelcontextprotocol/sdk/client/streamableHttp.js", () => ({
  StreamableHTTPClientTransport: class {
    terminateSession = terminateSession;
    constructor(url: URL, opts: unknown) {
      transportCtor(url, opts);
    }
  },
  StreamableHTTPError: class extends Error {
    code: number | undefined;
    constructor(code: number | undefined, message: string | undefined) {
      super(message);
      this.code = code;
    }
  },
}));

function renderApp(
  overrides: Partial<ConsentToolsAppProps> = {},
  agentSelected = false,
) {
  const button = document.createElement("button");
  button.id = "approve-btn";
  button.disabled = true;
  button.dataset["agentSelected"] = agentSelected ? "true" : "false";
  document.body.appendChild(button);
  const props: ConsentToolsAppProps = {
    toolsUrl: "/mcp/example/connect/mcp",
    state: "state-1",
    csrfToken: "csrf-1",
    formId: "consent-approve-form",
    approveButtonId: "approve-btn",
    consentEnabled: true,
    inventoryDeferred: false,
    serverName: "example",
    prefill: null,
    ...(overrides.gateway
      ? {
          gatewayInventory: {
            attempt: "server-attempt",
            tools: [{ name: "get_thing", annotations: ["read_only"] }],
            roleHiddenTools: { count: 0, names: [] },
          },
        }
      : {}),
    ...overrides,
  };
  return { ...render(<ConsentToolsApp {...props} />), button };
}

type User = ReturnType<typeof userEvent.setup>;

/** Reveal the picker, which sits behind the "Specific tools" mode. */
async function openPicker(user: User): Promise<void> {
  await user.click(
    await screen.findByRole("radio", { name: /Specific tools/ }),
  );
  await screen.findByRole("button", { name: /All/ });
}

function formFieldValues(name: string): string[] {
  return [...document.querySelectorAll('input[form="consent-approve-form"]')]
    .map((f) => f as HTMLInputElement)
    .filter((f) => f.name === name)
    .map((f) => f.value);
}

beforeEach(() => {
  connect.mockResolvedValue(undefined);
  close.mockResolvedValue(undefined);
  terminateSession.mockResolvedValue(undefined);
  listTools.mockResolvedValue({
    tools: [
      { name: "get_thing", annotations: { readOnlyHint: true } },
      { name: "delete_thing", annotations: { destructiveHint: true } },
      { name: "plain_tool" },
    ],
    nextCursor: undefined,
  });
});

afterEach(() => {
  cleanup();
  document.body.innerHTML = "";
  document.documentElement.removeAttribute("data-consent-chain-rejected");
  vi.clearAllMocks();
});

describe("ConsentToolsApp", () => {
  it("discards the old snapshot immediately when the direct identity changes", async () => {
    document.body.insertAdjacentHTML(
      "beforeend",
      `
      <input type="radio" name="auth_client" form="consent-approve-form" value="client-a" checked>
      <input type="radio" name="auth_client" form="consent-approve-form" value="client-b">
    `,
    );
    const { button } = renderApp();
    await waitFor(() => expect(button.disabled).toBe(false));
    const oldAttempt = formFieldValues("tool_inventory_id")[0];
    expect(
      transportCtor.mock.calls[0]![1].requestInit.headers[
        "Gram-Consent-Auth-Client"
      ],
    ).toBe("client-a");
    let finish!: (value: { tools: { name: string }[] }) => void;
    listTools.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
    const next = document.querySelector<HTMLInputElement>(
      'input[value="client-b"]',
    )!;
    next.checked = true;
    fireEvent.change(next);
    expect(button.disabled).toBe(true);
    expect(formFieldValues("tool_inventory_id")).toEqual([]);
    await waitFor(() => expect(transportCtor).toHaveBeenCalledTimes(2));
    expect(
      transportCtor.mock.calls[1]![1].requestInit.headers[
        "Gram-Consent-Auth-Client"
      ],
    ).toBe("client-b");
    await act(async () => finish({ tools: [{ name: "new_identity_tool" }] }));
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(formFieldValues("tool_inventory_id")[0]).not.toBe(oldAttempt);
  });

  it("ignores an old in-flight inventory after the direct identity changes", async () => {
    document.body.insertAdjacentHTML(
      "beforeend",
      `
      <input type="radio" name="auth_client" form="consent-approve-form" value="client-a" checked>
      <input type="radio" name="auth_client" form="consent-approve-form" value="client-b">
    `,
    );
    let finishOld!: (value: { tools: { name: string }[] }) => void;
    listTools.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishOld = resolve;
        }),
    );
    const { button } = renderApp();
    await waitFor(() => expect(listTools).toHaveBeenCalledOnce());
    const next = document.querySelector<HTMLInputElement>(
      'input[value="client-b"]',
    )!;
    next.checked = true;
    fireEvent.change(next);
    await waitFor(() => expect(button.disabled).toBe(false));
    const attempt = formFieldValues("tool_inventory_id")[0];
    await act(async () => finishOld({ tools: [{ name: "stale_tool" }] }));
    expect(formFieldValues("tool_inventory_id")).toEqual([attempt]);
    await openPicker(userEvent.setup());
    expect(screen.queryByText("stale_tool")).toBeNull();
  });

  it("keeps the captured gateway inventory when member identities change", async () => {
    document.body.insertAdjacentHTML(
      "beforeend",
      '<input type="radio" name="auth_client.docs" value="member-client">',
    );
    const { button } = renderApp({ gateway: true });
    await waitFor(() => expect(button.disabled).toBe(false));
    const input = document.querySelector<HTMLInputElement>(
      'input[name="auth_client.docs"]',
    )!;
    input.checked = true;
    fireEvent.change(input);
    expect(button.disabled).toBe(false);
    expect(formFieldValues("tool_inventory_id")).toEqual(["server-attempt"]);
    expect(transportCtor).not.toHaveBeenCalled();
  });

  it("reads a single hidden direct identity", async () => {
    document.body.insertAdjacentHTML(
      "beforeend",
      '<input type="hidden" name="auth_client" form="consent-approve-form" value="client-only">',
    );
    const { button } = renderApp();
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(
      transportCtor.mock.calls[0]![1].requestInit.headers[
        "Gram-Consent-Auth-Client"
      ],
    ).toBe("client-only");
  });

  it("performs an MCP session with the consent headers and enables approval", async () => {
    const { button } = renderApp();
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(button.dataset["consentSelfReady"]).toBe("true");

    expect(connect).toHaveBeenCalledOnce();
    expect(terminateSession).toHaveBeenCalledOnce();
    const [url, opts] = transportCtor.mock.calls[0]!;
    expect((url as URL).pathname).toBe("/mcp/example/connect/mcp");
    const requestInit = (
      opts as {
        requestInit: {
          credentials: RequestCredentials;
          headers: Record<string, string>;
        };
      }
    ).requestInit;
    expect(requestInit.credentials).toBe("same-origin");
    const headers = requestInit.headers;
    expect(headers["Gram-Consent-State"]).toBe("state-1");
    expect(headers["Gram-Consent-Csrf"]).toBe("csrf-1");
    expect(headers["Gram-Consent-Inventory-Attempt"]).toMatch(
      /^[0-9a-f-]{36}$/,
    );
  });

  it("does not override connection readiness while an agent is selected", async () => {
    listTools.mockReturnValue(new Promise(() => {}));

    const { button } = renderApp({}, true);

    await waitFor(() =>
      expect(button.dataset["consentSelfReady"]).toBe("false"),
    );
    expect(button.disabled).toBe(true);
  });

  it("exhausts pagination before becoming ready", async () => {
    listTools
      .mockResolvedValueOnce({ tools: [{ name: "a" }], nextCursor: "next-1" })
      .mockResolvedValueOnce({ tools: [{ name: "b" }], nextCursor: undefined });
    const { button } = renderApp();
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(listTools).toHaveBeenCalledTimes(2);
    expect(listTools).toHaveBeenNthCalledWith(2, { cursor: "next-1" });
  });

  it("keeps approval disabled while consentEnabled is false", async () => {
    const { button } = renderApp({ consentEnabled: false });
    await screen.findByRole("radio", { name: /All tools/ });
    expect(button.disabled).toBe(true);
  });

  it("keeps approval disabled and offers retry on failure", async () => {
    listTools.mockRejectedValue(new Error("boom"));
    const { button } = renderApp();
    await screen.findByText("Retry");
    expect(button.disabled).toBe(true);
  });

  it("requires a page reload when configuration changes, even for deferred inventory", async () => {
    connect.mockRejectedValue(
      new StreamableHTTPError(412, "configuration changed"),
    );
    const { button } = renderApp({ inventoryDeferred: true });
    await screen.findByText(
      "This server’s configuration changed. Reload this page to review access.",
    );
    expect(screen.getByRole("button", { name: "Reload page" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Give access to all tools" }),
    ).toBeNull();
    expect(button.disabled).toBe(true);
  });

  describe("a preview refused for access", () => {
    const refuse = (denied: string | null) => {
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => {
          const headers = new Headers({ "Content-Type": "application/json" });
          if (denied) headers.set(ACCESS_DENIED_HEADER, denied);
          return new Response("{}", { status: 403, headers });
        }),
      );
      connect.mockImplementation(async () => {
        const opts = transportCtor.mock.calls.at(-1)?.[1] as {
          fetch: (input: string, init: RequestInit) => Promise<Response>;
        };
        await opts.fetch("/mcp/example/connect/mcp", { method: "POST" });
        throw new StreamableHTTPError(403, "forbidden");
      });
    };

    it.each([
      [
        "server",
        "You don't have access to this MCP server. Ask your IT administrators for access.",
      ],
      ["connection", "You don't have access to this server."],
    ])("says what the person lacks: %s", async (denied, message) => {
      refuse(denied);
      const { button } = renderApp();
      const alert = await screen.findByText(message);
      expect(alert.closest('[role="alert"]')).not.toBeNull();
      for (const name of ["Reload page", "Retry", "Give access to all tools"]) {
        expect(screen.queryByRole("button", { name })).toBeNull();
      }
      expect(button.disabled).toBe(true);
    });

    it("keeps an unmarked 403 on the general path", async () => {
      refuse(null);
      renderApp();
      await screen.findByText("Couldn't load this server's tools.");
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    });
  });

  it("falls back to all tools when the inventory cannot be captured", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(422, "too many tools"));
    const { button } = renderApp();
    await screen.findByText(/too many tools to choose from here/);
    expect(button.disabled).toBe(false);
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    expect(formFieldValues("tool_inventory_id")).toEqual([]);
  });

  it("asks before widening a stored selection the inventory cannot honor", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(422, "too many tools"));
    const user = userEvent.setup();
    const { button } = renderApp({
      prefill: { annotations: [], tools: ["get_thing"] },
    });
    await screen.findByText(/too many tools to choose from here/);
    expect(button.disabled).toBe(true);
    expect(formFieldValues("tool_filtering")).toEqual([]);

    await user.click(
      screen.getByRole("button", { name: "Give access to all tools" }),
    );
    expect(button.disabled).toBe(false);
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
  });

  it("lets the user give access with all tools after a failed load", async () => {
    listTools.mockRejectedValue(new Error("boom"));
    const user = userEvent.setup();
    const { button } = renderApp();
    await user.click(
      await screen.findByRole("button", { name: "Give access to all tools" }),
    );
    expect(button.disabled).toBe(false);
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    expect(formFieldValues("tool_inventory_id")).toEqual([]);
  });

  it("gives access with all tools when a chained service defers the inventory", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp({ inventoryDeferred: true });
    await screen.findByText(/Tools load after you give access/);
    expect(button.disabled).toBe(false);
    expect(button.dataset["consentSelfReady"]).toBe("true");
    expect(screen.getByRole("button", { name: "Load tools" })).toBeTruthy();
    expect(screen.queryByText("Retry")).toBeNull();
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    expect(formFieldValues("tool_inventory_id")).toEqual([]);
  });

  it("never defers over a stored narrower selection", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp({
      inventoryDeferred: true,
      prefill: { annotations: [], tools: ["get_thing"] },
    });
    await screen.findByText(
      "The resource behind this MCP server is not connected.",
    );
    expect(button.disabled).toBe(true);
    expect(formFieldValues("tool_filtering")).toEqual([]);
  });

  it("blocks approval once every chained service is refused", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp({ inventoryDeferred: true });
    await screen.findByText(/Tools load after you give access/);
    expect(button.disabled).toBe(false);

    document.documentElement.setAttribute(
      "data-consent-chain-rejected",
      "true",
    );
    document.dispatchEvent(new CustomEvent(CHAIN_REJECTED_EVENT));

    await screen.findByText(/couldn't connect this service/);
    expect(button.disabled).toBe(true);
    expect(formFieldValues("tool_filtering")).toEqual([]);
  });

  it("starts blocked when the refusal settled before the island mounted", async () => {
    document.documentElement.setAttribute(
      "data-consent-chain-rejected",
      "true",
    );
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp({ inventoryDeferred: true });
    await screen.findByText(/couldn't connect this service/);
    expect(button.disabled).toBe(true);
  });

  it("keeps a not-connected inventory blocking when nothing is chained", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp();
    await screen.findByText(
      "The resource behind this MCP server is not connected.",
    );
    expect(button.disabled).toBe(true);
    expect(formFieldValues("tool_filtering")).toEqual([]);
  });

  it("asks to connect when a card can connect", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    renderApp();
    await screen.findByText(
      "The resource behind this MCP server is not connected.",
    );
    expect(
      screen.getByText("Connect the service above, then retry."),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  });

  it("asks nothing when no card can connect", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(409, "not connected"));
    const { button } = renderApp({ noCardCanConnect: true });
    await screen.findByText(
      "The resource behind this MCP server is not connected.",
    );
    expect(
      screen.queryByText("Connect the service above, then retry."),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Give access to all tools" }),
    ).toBeNull();
    expect(button.disabled).toBe(true);
  });

  describe("a connection whose card changed", () => {
    const reload = vi.fn();
    let originalLocation: Location;

    beforeEach(() => {
      originalLocation = window.location;
      Object.defineProperty(window, "location", {
        configurable: true,
        value: {
          href: originalLocation.href,
          origin: originalLocation.origin,
          reload,
        },
      });
    });

    afterEach(() => {
      Object.defineProperty(window, "location", {
        configurable: true,
        value: originalLocation,
      });
      vi.unstubAllGlobals();
    });

    const signInChanged =
      "This sign-in needs attention. Reload this page to see what changed.";
    const connectedStatus = `<span ${CARD_STATUS_ATTRIBUTE}>Service connected</span>`;
    const failedStatus =
      '<span data-validation="unavailable">Unavailable · try again shortly</span>';

    function showCard(connection: string, status: string): void {
      const card = document.createElement("li");
      card.setAttribute(CARD_ATTRIBUTE, connection);
      card.innerHTML = status;
      document.body.appendChild(card);
    }

    /** The transport request fails with status, naming connection when given. */
    function failWith(connection: string | null, status = 503): void {
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => {
          const headers = new Headers();
          if (connection) headers.set(CONNECTION_FAILED_HEADER, connection);
          return new Response("{}", { status, headers });
        }),
      );
      connect.mockImplementation(async () => {
        const opts = transportCtor.mock.calls.at(-1)?.[1] as {
          fetch: (input: string, init: RequestInit) => Promise<Response>;
        };
        await opts.fetch("/mcp/example/connect/mcp", { method: "POST" });
        throw new StreamableHTTPError(status, "failed");
      });
    }

    it.each([503, 409, 412])(
      "asks the person to reload when the page still shows it connected (%i)",
      async (status) => {
        showCard("client-1", connectedStatus);
        failWith("client-1", status);
        const { button } = renderApp();
        await screen.findByText(signInChanged);
        expect(
          screen.queryByRole("button", { name: "Give access to all tools" }),
        ).toBeNull();
        expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
        expect(button.disabled).toBe(true);
        expect(reload).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole("button", { name: "Reload page" }));
        expect(reload).toHaveBeenCalledTimes(1);
      },
    );

    it("updates the card in place and points at it, without a reload or a second tools request", async () => {
      Object.defineProperty(window, "location", {
        configurable: true,
        value: {
          href: originalLocation.href,
          origin: originalLocation.origin,
          pathname: "/mcp/example/connect",
          search: "?state=state-1",
          reload,
        },
      });
      const shell = (status: string, count: number) => `
        <input type="radio" name="consent_actor" value="self" checked data-subject-display="you@example.com" />
        <div data-service-connections>
          <p data-connected-summary data-connected-count="${count}" data-connected-total="1">${count} of 1 connected</p>
          <ul><li ${CARD_ATTRIBUTE}="client-1" data-remote-display="Fake Notes" data-card-counted="${count === 1}">${status}</li></ul>
        </div>
        <div data-agent-self-only><div id="consent-tools-root" data-state="state-1"></div></div>
        <div><div><form id="consent-approve-form"><input type="hidden" name="state" value="state-1" /><input type="hidden" name="csrf_token" value="csrf-1" /></form></div></div>`;
      const page = document.createElement("div");
      page.innerHTML = shell(connectedStatus, 1);
      document.body.appendChild(page);
      const fetchMock = vi.fn(async (_input: unknown, init?: RequestInit) => {
        if (init?.method === "GET")
          return new Response(shell(failedStatus, 0), {
            status: 200,
            headers: { "Content-Type": "text/html" },
          });
        return new Response("{}", {
          status: 503,
          headers: { [CONNECTION_FAILED_HEADER]: "client-1" },
        });
      });
      vi.stubGlobal("fetch", fetchMock);
      connect.mockImplementation(async () => {
        const opts = transportCtor.mock.calls.at(-1)?.[1] as {
          fetch: (input: string, init: RequestInit) => Promise<Response>;
        };
        await opts.fetch("/mcp/example/connect/mcp", { method: "POST" });
        throw new StreamableHTTPError(503, "failed");
      });
      const { button } = renderApp();

      const message = await screen.findByText(
        "The connection to Fake Notes stopped working. Its card above says why.",
      );
      expect(message.closest('[role="alert"]')).not.toBeNull();
      expect(document.body.textContent).toContain(
        "Unavailable · try again shortly",
      );
      expect(document.body.textContent).toContain("0 of 1 connected");
      expect(screen.queryByText(signInChanged)).toBeNull();
      for (const name of ["Reload page", "Retry", "Give access to all tools"]) {
        expect(screen.queryByRole("button", { name })).toBeNull();
      }
      expect(button.disabled).toBe(true);
      expect(reload).not.toHaveBeenCalled();
      expect(connect).toHaveBeenCalledTimes(1);
      expect(
        fetchMock.mock.calls.filter(([, init]) => init?.method === "GET"),
      ).toHaveLength(1);
    });

    it("asks for a reload when the fresh card only waits on its identity provider check", async () => {
      Object.defineProperty(window, "location", {
        configurable: true,
        value: {
          href: originalLocation.href,
          origin: originalLocation.origin,
          pathname: "/mcp/example/connect",
          search: "?state=state-1",
          reload,
        },
      });
      const shell = (status: string, count: number) => `
        <input type="radio" name="consent_actor" value="self" checked data-subject-display="you@example.com" />
        <div data-service-connections>
          <p data-connected-summary data-connected-count="${count}" data-connected-total="1">${count} of 1 connected</p>
          <ul><li ${CARD_ATTRIBUTE}="client-1" data-remote-display="Fake Notes" data-card-counted="${count === 1}">${status}</li></ul>
        </div>
        <div data-agent-self-only><div id="consent-tools-root" data-state="state-1"></div></div>
        <div><div><form id="consent-approve-form"><input type="hidden" name="state" value="state-1" /><input type="hidden" name="csrf_token" value="csrf-1" /></form></div></div>`;
      const pendingStatus = `<span ${CARD_STATUS_ATTRIBUTE} ${CHAINED_ATTRIBUTE} data-chain-check="pending">Managed by your identity provider</span>`;
      const page = document.createElement("div");
      page.innerHTML = shell(connectedStatus, 1);
      document.body.appendChild(page);
      const fetchMock = vi.fn(async (_input: unknown, init?: RequestInit) => {
        if (init?.method === "GET")
          return new Response(shell(pendingStatus, 0), {
            status: 200,
            headers: { "Content-Type": "text/html" },
          });
        return new Response("{}", {
          status: 503,
          headers: { [CONNECTION_FAILED_HEADER]: "client-1" },
        });
      });
      vi.stubGlobal("fetch", fetchMock);
      connect.mockImplementation(async () => {
        const opts = transportCtor.mock.calls.at(-1)?.[1] as {
          fetch: (input: string, init: RequestInit) => Promise<Response>;
        };
        await opts.fetch("/mcp/example/connect/mcp", { method: "POST" });
        throw new StreamableHTTPError(503, "failed");
      });
      const { button } = renderApp();

      // No exchange may have run: the card can't say a fallback failed, so a reload shows what happened.
      await screen.findByText(signInChanged);
      expect(screen.getByRole("button", { name: "Reload page" })).toBeTruthy();
      expect(document.body.textContent).not.toContain("didn't work");
      expect(document.body.textContent).not.toContain("stopped working");
      expect(document.body.textContent).toContain("Service connected");
      expect(document.body.textContent).toContain("1 of 1 connected");
      expect(button.disabled).toBe(true);
      expect(connect).toHaveBeenCalledTimes(1);
      expect(
        fetchMock.mock.calls.filter(([, init]) => init?.method === "GET"),
      ).toHaveLength(1);
    });

    it("keeps the usual answer for an identity-chained card", async () => {
      showCard(
        "client-1",
        `<span ${CARD_STATUS_ATTRIBUTE} ${CHAINED_ATTRIBUTE}>Service connected through your identity provider</span>`,
      );
      failWith("client-1");
      renderApp();
      await screen.findByText("Couldn't load this server's tools.");
      expect(screen.queryByText(signInChanged)).toBeNull();
    });

    it("keeps the usual answer for a connection with no card on the page", async () => {
      showCard("client-1", connectedStatus);
      failWith("client-2");
      renderApp();
      await screen.findByText("Couldn't load this server's tools.");
    });

    it("keeps the usual answer when no connection is named", async () => {
      showCard("client-1", connectedStatus);
      failWith(null);
      renderApp();
      await screen.findByText("Couldn't load this server's tools.");
      expect(
        screen.getByRole("button", { name: "Give access to all tools" }),
      ).toBeTruthy();
    });

    describe.each([
      ["the card already shows the failure", "client-1"],
      ["no connection is named", null],
    ])("when %s", (_reason, named) => {
      beforeEach(() => {
        showCard("client-1", named ? failedStatus : connectedStatus);
      });

      it("keeps the 409 answer", async () => {
        failWith(named, 409);
        renderApp();
        await screen.findByText(
          "The resource behind this MCP server is not connected.",
        );
        expect(
          screen.getByText("Connect the service above, then retry."),
        ).toBeTruthy();
        expect(
          screen.queryByRole("button", { name: "Give access to all tools" }),
        ).toBeNull();
      });

      it("keeps the deferred 409 answer", async () => {
        failWith(named, 409);
        renderApp({ inventoryDeferred: true });
        await screen.findByText(/Tools load after you give access/);
      });

      it("keeps the 412 answer", async () => {
        failWith(named, 412);
        renderApp();
        await screen.findByText(
          "This server’s configuration changed. Reload this page to review access.",
        );
      });

      it.each([413, 422])("keeps the %i answer", async (status) => {
        failWith(named, status);
        renderApp();
        await screen.findByText(
          /This server has too many tools to choose from here\./,
        );
      });

      it("keeps the 503 answer", async () => {
        failWith(named, 503);
        renderApp();
        await screen.findByText("Couldn't load this server's tools.");
        expect(
          screen.getByRole("button", { name: "Give access to all tools" }),
        ).toBeTruthy();
      });
    });
  });

  it("keeps other failures blocking even when the inventory may be deferred", async () => {
    connect.mockRejectedValue(new StreamableHTTPError(503, "unavailable"));
    const { button } = renderApp({ inventoryDeferred: true });
    await screen.findByText("Retry");
    expect(button.disabled).toBe(true);
  });

  it("defaults to the unrestricted all-tools grant with the picker collapsed", async () => {
    renderApp();
    await screen.findByRole("radio", { name: /All tools/ });
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    expect(formFieldValues("tools")).toEqual([]);
    expect(formFieldValues("tool_inventory_id")).toHaveLength(1);
    expect(
      screen.getByText("All 3 tools, plus any the server adds later."),
    ).toBeTruthy();
    expect(screen.queryByText("get_thing")).toBeNull();
  });

  it("warns, without blocking, when specific tools grants none", async () => {
    const user = userEvent.setup();
    const { button } = renderApp();
    await openPicker(user);
    const note = /No tools selected/;
    expect(screen.getByText(note)).toBeTruthy();
    expect(button.disabled).toBe(false);

    await user.click(screen.getByRole("checkbox", { name: /get_thing/ }));
    expect(screen.queryByText(note)).toBeNull();
  });

  it("returning to all tools drops the narrowed grant", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("checkbox", { name: /delete_thing/ }));
    expect(formFieldValues("tool_filtering")).toEqual(["on"]);

    await user.click(screen.getByRole("radio", { name: /All tools/ }));
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    expect(formFieldValues("tools")).toEqual([]);
    expect(screen.queryByText("get_thing")).toBeNull();
  });

  it("a group covered by picks shows checked and clears without a grant", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("checkbox", { name: /get_thing/ }));
    await user.click(screen.getByRole("button", { name: /Read/ }));
    const selectAll = screen.getByRole("checkbox", { name: /Select all 1/ });
    expect(selectAll.getAttribute("aria-checked")).toBe("true");

    await user.click(selectAll);
    expect(formFieldValues("tools")).toEqual([]);
    expect(formFieldValues("tool_annotations")).toEqual([]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
  });

  it("navigating groups filters the list without granting anything", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    expect(screen.queryByText("delete_thing")).toBeNull();
    // Narrowing is on the moment the mode is "specific", but browsing a group
    // grants nothing: the scope is still empty.
    expect(formFieldValues("tool_filtering")).toEqual(["on"]);
    expect(formFieldValues("tools")).toEqual([]);
    expect(formFieldValues("tool_annotations")).toEqual([]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
  });

  it("granting a group's annotation submits live intent by default", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));

    expect(formFieldValues("tool_filtering")).toEqual(["on"]);
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);
    expect(formFieldValues("tool_annotations")).toEqual([]);
    expect(formFieldValues("tools")).toEqual([]);
    expect(
      screen.getByText("Live grants include future matching tools"),
    ).toBeTruthy();
    expect(screen.getByText(/read-only \(live\)/)).toBeTruthy();
  });

  it("freezing a granted annotation submits snapshot intent", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));
    await user.click(
      screen.getByRole("checkbox", { name: /Include future matching tools/ }),
    );

    expect(formFieldValues("tool_annotations")).toEqual(["read_only"]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
    expect(screen.getByText("New tools require approval")).toBeTruthy();
    expect(screen.getByText(/read-only \(frozen\)/)).toBeTruthy();
  });

  it("ticking a tool row is a manual pick unioned with annotation grants", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));
    await user.click(screen.getByRole("button", { name: /All/ }));
    await user.click(screen.getByRole("checkbox", { name: /delete_thing/ }));

    expect(formFieldValues("tool_filtering")).toEqual(["on"]);
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);
    expect(formFieldValues("tools")).toEqual(["delete_thing"]);
    expect(screen.getByText(/1 picked/)).toBeTruthy();
  });

  it("locks rows covered by a granted annotation", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));
    const row = screen.getByRole("checkbox", { name: /get_thing/ });
    expect(row.getAttribute("aria-disabled")).toBe("true");
    await user.click(row);
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);
    expect(formFieldValues("tools")).toEqual([]);
  });

  it("clears an all-tools group that an annotation grant fully covers", async () => {
    // Every tool is read-only, so granting that annotation covers the whole
    // inventory. The All tools tick must then be able to turn it back off.
    listTools.mockResolvedValue({
      tools: [
        { name: "get_thing", annotations: { readOnlyHint: true } },
        { name: "list_things", annotations: { readOnlyHint: true } },
      ],
      nextCursor: undefined,
    });
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 2/ }));
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);

    await user.click(screen.getByRole("button", { name: /All/ }));
    const allTick = screen.getByRole("checkbox", { name: /Select all 2/ });
    expect(allTick.getAttribute("aria-checked")).toBe("true");
    await user.click(allTick);

    expect(formFieldValues("tool_annotations_live")).toEqual([]);
    expect(formFieldValues("tools")).toEqual([]);
  });

  it("bulk-picks the no-annotation group from its header tick", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Unannotated/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));

    expect(formFieldValues("tool_filtering")).toEqual(["on"]);
    expect(formFieldValues("tools")).toEqual(["plain_tool"]);
  });

  it("applies a stored-name prefill as picks intersected with the inventory", async () => {
    renderApp({
      prefill: {
        annotations: [{ name: "destructive", mode: "snapshot" }],
        tools: ["get_thing", "vanished"],
      },
    });
    await screen.findByText("get_thing");
    await waitFor(() => {
      expect(formFieldValues("tool_filtering")).toEqual(["on"]);
      expect(formFieldValues("tools")).toEqual(["get_thing"]);
      expect(formFieldValues("tool_annotations")).toEqual(["destructive"]);
    });
  });

  it("shows a role-hidden note listing hidden tool names", async () => {
    listTools.mockResolvedValue({
      tools: [{ name: "get_thing", annotations: { readOnlyHint: true } }],
      nextCursor: undefined,
      _meta: {
        "gram.dev/roleHiddenTools": {
          count: 4,
          names: ["drop_thing", "purge_thing"],
        },
      },
    });
    renderApp();
    expect(
      await screen.findByText(
        "4 tools are hidden by your role and cannot be granted here.",
      ),
    ).toBeTruthy();
    expect(screen.getByRole("tooltip")).toBeTruthy();
    expect(screen.getByText("drop_thing")).toBeTruthy();
    expect(screen.getByText("purge_thing")).toBeTruthy();
    expect(screen.getByText("and 2 more")).toBeTruthy();
  });

  it("filters the viewed group with the search box", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.type(
      screen.getByRole("searchbox", { name: "Search tools" }),
      "delete",
    );
    expect(screen.queryByText("get_thing")).toBeNull();
    expect(screen.getByText("delete_thing")).toBeTruthy();
    await user.clear(screen.getByRole("searchbox", { name: "Search tools" }));
    expect(await screen.findByText("get_thing")).toBeTruthy();
  });

  it("selects only the tools a search shows, keeping earlier picks", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("checkbox", { name: /plain_tool/ }));
    await user.type(screen.getByRole("searchbox"), "thing");

    const selectAll = screen.getByRole("checkbox", { name: /Select all 2/ });
    expect(selectAll.getAttribute("aria-checked")).toBe("false");
    await user.click(selectAll);

    expect(formFieldValues("tools")).toEqual([
      "delete_thing",
      "get_thing",
      "plain_tool",
    ]);
    expect(formFieldValues("tool_annotations")).toEqual([]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
  });

  it("clears only the tools a search shows", async () => {
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("checkbox", { name: /Select all 3/ }));
    await user.type(screen.getByRole("searchbox"), "thing");

    const selectAll = screen.getByRole("checkbox", { name: /Select all 2/ });
    expect(selectAll.getAttribute("aria-checked")).toBe("true");
    await user.click(selectAll);

    expect(formFieldValues("tools")).toEqual(["plain_tool"]);
  });

  it("picks a group's search matches by name instead of granting it", async () => {
    listTools.mockResolvedValue({
      tools: [
        { name: "get_thing", annotations: { readOnlyHint: true } },
        { name: "list_things", annotations: { readOnlyHint: true } },
        { name: "plain_tool" },
      ],
      nextCursor: undefined,
    });
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.type(screen.getByRole("searchbox"), "get");
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));

    expect(formFieldValues("tools")).toEqual(["get_thing"]);
    expect(formFieldValues("tool_annotations")).toEqual([]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
  });

  it("clearing a granted group's search matches keeps its hidden tools", async () => {
    listTools.mockResolvedValue({
      tools: [
        { name: "get_thing", annotations: { readOnlyHint: true } },
        { name: "list_things", annotations: { readOnlyHint: true } },
      ],
      nextCursor: undefined,
    });
    const user = userEvent.setup();
    renderApp();
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 2/ }));
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);

    await user.type(screen.getByRole("searchbox"), "get");
    const selectAll = screen.getByRole("checkbox", { name: /Select all 1/ });
    expect(selectAll.getAttribute("aria-checked")).toBe("true");
    await user.click(selectAll);

    expect(formFieldValues("tool_annotations_live")).toEqual([]);
    expect(formFieldValues("tools")).toEqual(["list_things"]);
  });

  it("discards prefilled grants that no longer match any tool, with notice", async () => {
    renderApp({
      prefill: {
        annotations: [
          { name: "read_only", mode: "live" },
          { name: "open_world", mode: "live" },
        ],
        tools: [],
      },
    });
    await screen.findByText("get_thing");
    expect(formFieldValues("tool_annotations_live")).toEqual(["read_only"]);
    expect(
      screen.getByText(
        "One previously granted annotation no longer matches any tool and was removed.",
      ),
    ).toBeTruthy();
  });

  it("renders hostile tool names as text", async () => {
    const hostile = '<img src=x onerror="window.pwned=true">';
    listTools.mockResolvedValue({
      tools: [{ name: hostile }],
      nextCursor: undefined,
    });
    const user = userEvent.setup();
    renderApp();
    await user.click(
      await screen.findByRole("radio", { name: /Specific tools/ }),
    );
    expect(await screen.findByText(hostile)).toBeTruthy();
    expect(
      (window as unknown as Record<string, unknown>)["pwned"],
    ).toBeUndefined();
  });
});

describe("parsePrefillBootstrap", () => {
  it("parses stored grants and rejects junk", () => {
    expect(parsePrefillBootstrap(undefined)).toBeNull();
    expect(parsePrefillBootstrap("not json")).toBeNull();
    expect(
      parsePrefillBootstrap(
        '{"annotations":[{"name":"read_only","mode":"live"}],"tools":["a"]}',
      ),
    ).toEqual({
      annotations: [{ name: "read_only", mode: "live" }],
      tools: ["a"],
    });
    expect(parsePrefillBootstrap('{"annotations":[],"tools":[1]}')).toBeNull();
    expect(
      parsePrefillBootstrap(
        '{"annotations":[{"name":"bogus","mode":"live"}],"tools":[]}',
      ),
    ).toBeNull();
    expect(
      parsePrefillBootstrap(
        '{"annotations":[{"name":"read_only","mode":"maybe"}],"tools":[]}',
      ),
    ).toBeNull();
    expect(parsePrefillBootstrap('{"tools":["a"]}')).toBeNull();
  });
  it("groups a gateway's tools by source and selects a source at once", async () => {
    const user = userEvent.setup();
    renderApp({
      gateway: true,
      serverName: "gateway",
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [
          {
            name: "github--create_issue",
            annotations: [],
            source: "GitHub",
          },
          {
            name: "github--list_issues",
            annotations: ["read_only"],
            source: "GitHub",
          },
          { name: "docs--search", annotations: [], source: "Docs" },
        ],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await openPicker(user);

    expect(screen.getByRole("group", { name: "GitHub" })).toBeTruthy();
    expect(screen.getByRole("group", { name: "Docs" })).toBeTruthy();
    expect(screen.getByText("create_issue")).toBeTruthy();
    expect(screen.queryByText("github--create_issue")).toBeNull();

    await user.click(screen.getByRole("checkbox", { name: /GitHub/ }));
    expect(formFieldValues("tools")).toEqual([
      "github--create_issue",
      "github--list_issues",
    ]);

    await user.type(screen.getByRole("searchbox"), "docs");
    expect(screen.queryByRole("group", { name: "GitHub" })).toBeNull();
    await user.click(screen.getByText("search"));
    expect(formFieldValues("tools")).toEqual([
      "docs--search",
      "github--create_issue",
      "github--list_issues",
    ]);
  });
  it("shows partially selected sources as mixed and counts scope once", async () => {
    const user = userEvent.setup();
    renderApp({
      gateway: true,
      serverName: "gateway",
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [
          {
            name: "github--create_issue",
            annotations: [],
            source: "GitHub",
          },
          {
            name: "github--list_issues",
            annotations: [],
            source: "GitHub",
          },
          { name: "docs--search", annotations: [], source: "Docs" },
        ],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await openPicker(user);

    await user.click(screen.getByText("create_issue"));
    expect(
      screen
        .getByRole("checkbox", { name: /GitHub/ })
        .getAttribute("aria-checked"),
    ).toBe("mixed");
    expect(
      screen
        .getByRole("checkbox", { name: /Docs/ })
        .getAttribute("aria-checked"),
    ).toBe("false");
    expect(
      screen
        .getByRole("checkbox", { name: /Select all 3/ })
        .getAttribute("aria-checked"),
    ).toBe("mixed");
    const footer = screen.getByText(
      /of 3 tools in scope on gateway/,
    ).textContent;
    expect(footer).toContain("1 of 3 tools in scope on gateway");
    expect(footer).not.toMatch(/picked/);
  });
  it("keeps another source's tools when clearing a source covered by a grant", async () => {
    const user = userEvent.setup();
    renderApp({
      gateway: true,
      serverName: "gateway",
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [
          {
            name: "github--list_issues",
            annotations: ["read_only"],
            source: "GitHub",
          },
          {
            name: "docs--search",
            annotations: ["read_only"],
            source: "Docs",
          },
          { name: "docs--write", annotations: [], source: "Docs" },
        ],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 2/ }));
    expect(formFieldValues("tool_annotations")).toEqual(["read_only"]);

    await user.click(screen.getByRole("checkbox", { name: /GitHub/ }));
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
    expect(formFieldValues("tools")).toEqual(["docs--search"]);
  });

  it("clearing one annotation group keeps an overlapping grant", async () => {
    listTools.mockResolvedValue({
      tools: [
        {
          name: "get_thing",
          annotations: { readOnlyHint: true, idempotentHint: true },
        },
        { name: "put_thing", annotations: { idempotentHint: true } },
      ],
      nextCursor: undefined,
    });
    const user = userEvent.setup();
    renderApp({
      prefill: {
        annotations: [
          { name: "idempotent", mode: "live" },
          { name: "read_only", mode: "live" },
        ],
        tools: [],
      },
    });
    await user.click(await screen.findByRole("button", { name: /Read/ }));

    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));
    expect(formFieldValues("tool_annotations_live")).toEqual(["idempotent"]);
  });

  it("keeps members that share a display name in separate sections", async () => {
    const user = userEvent.setup();
    renderApp({
      gateway: true,
      serverName: "gateway",
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [
          {
            name: "github-prod--create_issue",
            annotations: [],
            source: "GitHub",
          },
          {
            name: "github-sandbox--create_issue",
            annotations: [],
            source: "GitHub",
          },
          { name: "docs--search", annotations: [], source: "Docs" },
        ],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await openPicker(user);

    expect(
      screen.getByRole("group", { name: "GitHub (github-prod)" }),
    ).toBeTruthy();
    expect(screen.getByRole("group", { name: "Docs" })).toBeTruthy();
    await user.click(
      screen.getByRole("checkbox", { name: /GitHub \(github-sandbox\)/ }),
    );
    expect(formFieldValues("tools")).toEqual(["github-sandbox--create_issue"]);
  });
});

describe("gateway consent catalogs", () => {
  it("offers live, frozen and specific access and submits the catalog choice", async () => {
    const user = userEvent.setup();
    renderApp({ gateway: true });
    const cached = await screen.findByRole<HTMLInputElement>("radio", {
      name: /All tools \(frozen\)/,
    });
    expect(cached.checked).toBe(true);
    expect(formFieldValues("tool_catalog_mode")).toEqual(["cached"]);
    expect(formFieldValues("tool_filtering")).toEqual(["off"]);
    await user.click(screen.getByRole("radio", { name: /All tools \(live\)/ }));
    expect(formFieldValues("tool_catalog_mode")).toEqual(["live"]);
    await openPicker(user);
    expect(formFieldValues("tool_catalog_mode")).toEqual(["cached"]);
    expect(formFieldValues("tool_filtering")).toEqual(["on"]);
  });

  it("keeps approval disabled when a gateway inventory cannot be captured", async () => {
    const { button } = renderApp({
      gateway: true,
      gatewayInventory: undefined,
    });
    await screen.findByRole("alert");
    expect(button.disabled).toBe(true);
    expect(
      screen.queryByRole("button", { name: /Give access to all tools/i }),
    ).toBeNull();
    expect(formFieldValues("tool_inventory_id")).toEqual([]);
  });

  it("uses the captured gateway inventory without an outbound session", async () => {
    renderApp({
      gateway: true,
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [{ name: "docs--search", source: "Docs", annotations: [] }],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await screen.findByRole("radio", { name: /All tools \(frozen\)/ });
    expect(formFieldValues("tool_inventory_id")).toEqual(["server-attempt"]);
    expect(listTools).not.toHaveBeenCalled();
    expect(connect).not.toHaveBeenCalled();
  });

  it("freezes annotation selections for a gateway", async () => {
    const user = userEvent.setup();
    renderApp({
      gateway: true,
      gatewayInventory: {
        attempt: "server-attempt",
        tools: [
          { name: "docs--search", source: "Docs", annotations: ["read_only"] },
        ],
        roleHiddenTools: { count: 0, names: [] },
      },
    });
    await openPicker(user);
    await user.click(screen.getByRole("button", { name: /Read/ }));
    await user.click(screen.getByRole("checkbox", { name: /Select all 1/ }));
    expect(formFieldValues("tool_annotations")).toEqual(["read_only"]);
    expect(formFieldValues("tool_annotations_live")).toEqual([]);
    expect(
      screen.queryByRole("checkbox", { name: /Include future matching tools/ }),
    ).toBeNull();
  });

  it("restores a cached all-tools choice when reconnecting", async () => {
    renderApp({
      gateway: true,
      prefill: parsePrefillBootstrap(
        '{"annotations":[],"tools":["get_thing"],"accessMode":"cached"}',
      ),
    });
    const cached = await screen.findByRole<HTMLInputElement>("radio", {
      name: /All tools \(frozen\)/,
    });
    expect(cached.checked).toBe(true);
    expect(formFieldValues("tool_catalog_mode")).toEqual(["cached"]);
  });
  it.each(["all", "specific"] as const)(
    "restores the %s gateway choice",
    async (accessMode) => {
      renderApp({
        gateway: true,
        prefill: { annotations: [], tools: ["get_thing"], accessMode },
      });
      const radio = await screen.findByRole<HTMLInputElement>("radio", {
        name: accessMode === "all" ? /All tools \(live\)/ : /Specific tools/,
      });
      expect(radio.checked).toBe(true);
    },
  );
});
