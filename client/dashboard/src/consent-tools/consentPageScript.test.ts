import { afterEach, expect, it, vi } from "vitest";

// The consent page's own script, served by the server beside this island.
import pageScript from "../../../../server/internal/mcp/consent_script.js?raw";

import { CARD_REPLACED_EVENT } from "./consentCards";

function agentPage(): string {
  const card = (id: string) => `
    <li data-remote-client="${id}" data-remote-display="Service ${id}" data-card-counted="true">
      <span data-card-status>Service connected</span>
      <div data-agent-access hidden></div>
    </li>`;
  return `
    <input type="radio" name="consent_actor" value="self" data-agent-mode data-subject-display="you@example.com" />
    <input type="radio" name="consent_actor" value="agent" data-agent-mode checked disabled />
    <input type="hidden" name="agent_id" value="" form="consent-approve-form" data-agent-self />
    <label data-agent-option><input type="radio" name="agent_id" value="agent-1" data-agent-select data-subject-display="Agent one" checked /></label>
    <div data-service-connections data-action-url="/mcp/example/connect/remote-session">
      <p data-connected-summary data-connected-count="2" data-connected-total="2">2 of 2 connected</p>
      <ul>${card("client-1")}${card("client-2")}</ul>
    </div>
    <form id="consent-approve-form" data-approve-form>
      <input type="hidden" name="state" value="state-1" />
      <input type="hidden" name="csrf_token" value="csrf-1" />
      <button type="submit" id="consent-approve-button" data-self-label="Give access" data-agent-label="Authorize agent" data-consent-self-ready="false">Give access</button>
    </form>`;
}

afterEach(() => {
  vi.unstubAllGlobals();
  document.body.innerHTML = "";
  sessionStorage.clear();
});

it("keeps an agent's chosen account when the tools island replaces another card", async () => {
  document.body.innerHTML = agentPage();
  const requests: URLSearchParams[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_input: unknown, init?: RequestInit) => {
      const body =
        init?.body instanceof URLSearchParams
          ? init.body
          : new URLSearchParams();
      requests.push(body);
      if (body.get("action") === "agent_connections") {
        return Response.json({
          bindings: [],
          canManageConnections: true,
          candidates: ["first", "second"].map((name) => ({
            ID: `session-${name}`,
            RemoteSessionClientID: "client-2",
            UpstreamEmail: `${name}@example.com`,
          })),
        });
      }
      return Response.json({});
    }),
  );
  // The script binds the page when it runs, as the browser runs it after the markup.
  // oxlint-disable-next-line no-implied-eval -- runs the shipped page script under test
  new Function(pageScript)();

  const row = () =>
    document.querySelector<HTMLElement>(
      '[data-remote-client="client-2"] [data-agent-access]',
    )!;
  await vi.waitFor(() => expect(row().querySelector("select")).not.toBeNull());
  const select = row().querySelector("select")!;
  select.value = "session-second";
  const reads = requests.length;

  // The island swaps in a fresh copy of the other card.
  const replacement = document.createElement("li");
  replacement.setAttribute("data-remote-client", "client-1");
  replacement.innerHTML = `<span>Unavailable · try again shortly</span><form><button type="submit" data-connect-link>Reconnect</button></form><div data-agent-access hidden></div>`;
  document
    .querySelector('[data-remote-client="client-1"]')!
    .replaceWith(replacement);
  replacement.dispatchEvent(
    new CustomEvent(CARD_REPLACED_EVENT, { bubbles: true }),
  );
  await new Promise((resolve) => {
    setTimeout(resolve, 0);
  });

  // Nothing is re-read or rebuilt: the chooser and its value are the ones the person set.
  expect(requests.length).toBe(reads);
  expect(row().querySelector("select")).toBe(select);
  expect(select.value).toBe("session-second");

  const use = [...row().querySelectorAll("button")].find(
    (button) => button.textContent === "Use this account",
  )!;
  use.click();
  await vi.waitFor(() =>
    expect(requests.some((r) => r.get("action") === "agent_attach")).toBe(true),
  );
  const attach = requests.find((r) => r.get("action") === "agent_attach")!;
  expect(attach.get("remote_session_id")).toBe("session-second");
  expect(attach.get("agent_id")).toBe("agent-1");

  // The replaced card's own buttons still get the page's double-click guard.
  const reconnect = replacement.querySelector<HTMLButtonElement>(
    "button[data-connect-link]",
  )!;
  reconnect.addEventListener("click", (event) => event.preventDefault());
  reconnect.click();
  expect(reconnect.getAttribute("aria-disabled")).toBe("true");
  expect(reconnect.textContent).toContain("Connecting…");
});
