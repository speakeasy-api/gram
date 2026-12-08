import { afterEach, expect, it, vi } from "vitest";

import {
  CARD_REFRESH_HEADER,
  CARD_REPLACED_EVENT,
  replaceFailedCard,
} from "./consentCards";

type Card =
  | "connected"
  | "unavailable"
  | "expired"
  | "chain-pending"
  | "chain-connected"
  | "chain-rejected";

interface PageOptions {
  state?: string;
  csrf?: string;
  subject?: string;
  cards?: Record<string, Card>;
  /** The summary's count as shown, after any identity check the script settled. */
  shown?: number;
  hint?: boolean;
  island?: boolean;
  agent?: boolean;
}

const COUNTED: Record<Card, boolean> = {
  connected: true,
  unavailable: false,
  expired: false,
  "chain-pending": false,
  "chain-connected": true,
  "chain-rejected": false,
};

function cardHTML(id: string, card: Card): string {
  const status = {
    connected: `<span data-card-status>Service connected</span>`,
    unavailable: `<span>Unavailable · try again shortly</span>`,
    expired: `<span data-validation="expired">Expired — reconnect to continue</span>`,
    "chain-pending": `<span class="text-xs text-muted-foreground" data-card-status data-identity-chained data-chain-check="pending">Managed by your identity provider</span>`,
    "chain-connected": `<span data-card-status data-identity-chained data-chain-check="connected">Service connected through your identity provider</span>`,
    "chain-rejected": `<span data-card-status data-identity-chained data-chain-check="rejected">Your identity provider sign-in wasn't accepted. Use your own account.</span>`,
  }[card];
  const action =
    card === "connected" || card === "chain-connected"
      ? `<button data-refresh-link>Refresh</button>`
      : card.startsWith("chain-")
        ? `<form method="POST"><button data-connect-link data-connect-fallback>Use your own account</button></form>`
        : `<form method="POST"><input type="hidden" name="state" value="s" /><button data-connect-link>Reconnect</button></form>`;
  return `<li data-remote-client="${id}" data-remote-display="Fake Notes" data-card-counted="${COUNTED[card]}">${status}${action}</li>`;
}

function page({
  state = "s",
  csrf = "c",
  subject = "you@example.com",
  cards = { "client-1": "connected" },
  shown,
  hint = false,
  island = true,
  agent = false,
}: PageOptions = {}): string {
  const ids = Object.keys(cards);
  const count = shown ?? Object.values(cards).filter((c) => COUNTED[c]).length;
  return `
    <input type="radio" name="consent_actor" value="self" data-agent-mode ${agent ? "" : "checked"} data-subject-display="${subject}" />
    <input type="radio" name="consent_actor" value="agent" data-agent-mode ${agent ? "checked" : ""} />
    <div data-service-connections>
      <p data-connected-summary data-connected-count="${count}" data-connected-total="${ids.length}">${count} of ${ids.length} connected</p>
      <ul>${Object.entries(cards)
        .map(([id, card]) => cardHTML(id, card))
        .join("")}</ul>
    </div>
    ${island ? `<div data-agent-self-only><div id="consent-tools-root" data-state="${state}"></div></div>` : ""}
    <div>
      <div data-approve-row>
        <form id="consent-approve-form">
          <input type="hidden" name="state" value="${state}" />
          <input type="hidden" name="csrf_token" value="${csrf}" />
        </form>
      </div>
      ${hint ? `<p data-agent-self-only data-connect-hint>Connect or reconnect a service above to give access.</p>` : ""}
    </div>`;
}

function serve(body: string, init: ResponseInit = {}): void {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(body, {
          status: 200,
          headers: { "Content-Type": "text/html; charset=utf-8" },
          ...init,
        }),
    ),
  );
}

function card(id = "client-1"): Element {
  return document.querySelector(`[data-remote-client="${id}"]`)!;
}

afterEach(() => {
  vi.unstubAllGlobals();
  document.body.innerHTML = "";
  window.history.replaceState(null, "", "/");
});

it("swaps in the failed card, its count and the approval hint", async () => {
  window.history.replaceState(null, "", "/connect?state=s&consent=required");
  document.body.innerHTML = page({
    cards: { "client-1": "connected", "client-2": "connected" },
  });
  serve(
    page({
      cards: { "client-1": "unavailable", "client-2": "connected" },
      hint: true,
    }),
  );
  const replaced = vi.fn<(event: Event) => void>();
  document.addEventListener(CARD_REPLACED_EVENT, replaced);

  const result = await replaceFailedCard("client-1");

  expect(result).toEqual({ service: "Fake Notes" });
  expect(card().textContent).toContain("Unavailable · try again shortly");
  expect(card().querySelector("[data-connect-link]")).not.toBeNull();
  expect(card("client-2").textContent).toContain("Service connected");
  const summary = document.querySelector("[data-connected-summary]")!;
  expect(summary.textContent).toBe("1 of 2 connected");
  expect(summary.getAttribute("data-connected-count")).toBe("1");
  expect(document.querySelector("[data-connect-hint]")).not.toBeNull();
  expect(replaced).toHaveBeenCalledOnce();
  expect(replaced.mock.calls[0]?.[0].target).toBe(card());
  document.removeEventListener(CARD_REPLACED_EVENT, replaced);

  const [url, init] = vi.mocked(fetch).mock.calls[0] ?? [];
  // The page's own query, so a page reached with consent=required reads the full page again.
  expect(url instanceof URL ? url.href : url).toBe(
    `${window.location.origin}/connect?state=s&consent=required`,
  );
  expect(init?.method).toBe("GET");
  expect(init?.redirect).toBe("manual");
  expect(init?.credentials).toBe("same-origin");
  expect(new Headers(init?.headers).get(CARD_REFRESH_HEADER)).toBe("1");
});

it("changes the count by the replaced card alone", async () => {
  // A sibling's identity check settled after render (shown 2); the server now caches it as connected.
  document.body.innerHTML = page({
    cards: { "client-1": "connected", "client-2": "chain-pending" },
    shown: 2,
  });
  serve(
    page({
      cards: { "client-1": "unavailable", "client-2": "chain-connected" },
    }),
  );

  expect(await replaceFailedCard("client-1")).not.toBeNull();
  expect(document.querySelector("[data-connected-summary]")!.textContent).toBe(
    "1 of 2 connected",
  );
});

it("swaps in an identity sign-in the server already refused, as it says", async () => {
  document.body.innerHTML = page();
  serve(page({ cards: { "client-1": "chain-rejected" } }));

  expect(await replaceFailedCard("client-1")).not.toBeNull();
  expect(card().textContent).toContain("wasn't accepted");
});

it("leaves the page alone when the person switches to an agent during the read", async () => {
  document.body.innerHTML = page();
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      document.querySelector<HTMLInputElement>(
        'input[data-agent-mode][value="agent"]',
      )!.checked = true;
      return new Response(page({ cards: { "client-1": "unavailable" } }), {
        status: 200,
        headers: { "Content-Type": "text/html" },
      });
    }),
  );
  const before = card().outerHTML;

  expect(await replaceFailedCard("client-1")).toBeNull();
  expect(card().outerHTML).toBe(before);
});

it("does not read the page while an agent is being authorized", async () => {
  document.body.innerHTML = page({ agent: true });
  serve(page({ cards: { "client-1": "unavailable" }, agent: true }));
  expect(await replaceFailedCard("client-1")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});

it("gives up when the page's body stalls past the deadline", async () => {
  document.body.innerHTML = page();
  const before = document.body.innerHTML;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_input: unknown, init?: RequestInit) => {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          init?.signal?.addEventListener("abort", () =>
            controller.error(init.signal?.reason),
          );
        },
      });
      return new Response(body, {
        status: 200,
        headers: { "Content-Type": "text/html" },
      });
    }),
  );

  expect(await replaceFailedCard("client-1", undefined, 30)).toBeNull();
  expect(document.body.innerHTML).toBe(before);
});

it.each<[string, string | (() => void)]>([
  [
    "the page is for another person",
    page({
      subject: "other@example.com",
      cards: { "client-1": "unavailable" },
    }),
  ],
  [
    "the page is for another approval",
    page({ state: "other", cards: { "client-1": "unavailable" } }),
  ],
  [
    "the page has another form token",
    page({ csrf: "other", cards: { "client-1": "unavailable" } }),
  ],
  [
    "the page lists other services",
    page({ cards: { "client-1": "unavailable", "client-3": "connected" } }),
  ],
  ["the page is not the consent page", "<p>Sign in</p>"],
  [
    "the page has no tools panel",
    page({ island: false, cards: { "client-1": "unavailable" } }),
  ],
  ["the card still says connected", page()],
  [
    "the card waits on its identity provider check",
    page({ cards: { "client-1": "chain-pending" } }),
  ],
  [
    "the card is now connected through the identity provider",
    page({ cards: { "client-1": "chain-connected" } }),
  ],
  [
    "the answer is a redirect",
    () => {
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => {
          const redirect = new Response(null, { status: 200 });
          Object.defineProperty(redirect, "type", { value: "opaqueredirect" });
          return redirect;
        }),
      );
    },
  ],
  ["the answer is an error", () => serve("oops", { status: 500 })],
  [
    "the answer is not a page",
    () => serve("{}", { headers: { "Content-Type": "application/json" } }),
  ],
  [
    "the read fails",
    () => {
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => {
          throw new TypeError("network");
        }),
      );
    },
  ],
])("changes nothing when %s", async (_case, answer) => {
  document.body.innerHTML = page();
  const before = document.body.innerHTML;
  if (typeof answer === "string") serve(answer);
  else answer();

  expect(await replaceFailedCard("client-1")).toBeNull();
  expect(document.body.innerHTML).toBe(before);
});

it("does not read the page when the card no longer says connected", async () => {
  document.body.innerHTML = page({ cards: { "client-1": "unavailable" } });
  serve(page({ cards: { "client-1": "unavailable" } }));
  expect(await replaceFailedCard("client-1")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});
