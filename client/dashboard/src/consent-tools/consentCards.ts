/** A service card on the consent page, named by its connection id. */
export const CARD_ATTRIBUTE = "data-remote-client";

/** A card's status line; without CHAINED_ATTRIBUTE it says the service is connected. */
export const CARD_STATUS_ATTRIBUTE = "data-card-status";

/** Marks the status line of a service connected through the identity provider. */
export const CHAINED_ATTRIBUTE = "data-identity-chained";

/** Asks the server for the consent page without starting a provider sign-in. */
export const CARD_REFRESH_HEADER = "Gram-Consent-Card-Refresh";

/** Fired on a card the island replaced, so the page script binds its buttons. */
export const CARD_REPLACED_EVENT = "gram:consent-card-replaced";

function findCard(root: ParentNode, connection: string): HTMLElement | null {
  return (
    [...root.querySelectorAll<HTMLElement>(`[${CARD_ATTRIBUTE}]`)].find(
      (el) => el.getAttribute(CARD_ATTRIBUTE) === connection,
    ) ?? null
  );
}

function showsConnected(card: Element | null): boolean {
  return Boolean(
    card?.querySelector(
      `[${CARD_STATUS_ATTRIBUTE}]:not([${CHAINED_ATTRIBUTE}])`,
    ),
  );
}

/** Whether the page still shows connection as connected. */
export function cardShowsConnected(connection: string): boolean {
  return showsConnected(findCard(document, connection));
}

function cardIDs(root: ParentNode): string {
  return [...root.querySelectorAll(`[${CARD_ATTRIBUTE}]`)]
    .map((el) => el.getAttribute(CARD_ATTRIBUTE) ?? "")
    .join("\n");
}

/** Who and what the page approves; a re-read page must match it exactly. */
function approval(root: ParentNode): string | null {
  const form = root.querySelector("#consent-approve-form");
  const state = form?.querySelector<HTMLInputElement>('input[name="state"]');
  const csrf = form?.querySelector<HTMLInputElement>(
    'input[name="csrf_token"]',
  );
  const island = root.querySelector("#consent-tools-root");
  if (!state || !csrf || !island) return null;
  // The script relabels the summary line in agent mode; the Myself choice keeps the server's value.
  const self = root.querySelector('input[name="consent_actor"][value="self"]');
  const subject =
    self?.getAttribute("data-subject-display") ??
    root.querySelector("[data-consent-subject-display]")?.textContent?.trim() ??
    "";
  return JSON.stringify([
    state.value,
    csrf.value,
    island.getAttribute("data-state"),
    subject,
  ]);
}

/** How long the background read may take, headers and body together. */
const CARD_REFRESH_TIMEOUT_MS = 5000;

/** Whether the person is authorizing an agent; the tools panel and this update are for Myself only. */
function authorizingAgent(): boolean {
  return Boolean(
    document.querySelector('input[data-agent-mode][value="agent"]:checked'),
  );
}

function counted(card: Element): number | null {
  const value = card.getAttribute("data-card-counted");
  if (value === "true") return 1;
  if (value === "false") return 0;
  return null;
}

/**
 * A fresh card the panel's message is true beside, or null. A card still
 * waiting on its identity provider check, or connected through it, says
 * nothing about why the sign-in stopped; only a reload shows that.
 */
function failedCard(card: HTMLElement): HTMLElement | null {
  if (showsConnected(card)) return null;
  const chained = card.querySelector(
    `[${CARD_STATUS_ATTRIBUTE}][${CHAINED_ATTRIBUTE}]`,
  );
  if (chained && chained.getAttribute("data-chain-check") !== "rejected")
    return null;
  return card;
}

/**
 * Re-reads this consent page and swaps in connection's card when the server
 * no longer shows it as connected. A page read never renews a sign-in, and
 * the header keeps it from starting one. Returns the card's service name, or
 * null when nothing was changed and the page needs a reload instead.
 */
export async function replaceFailedCard(
  connection: string,
  signal?: AbortSignal,
  timeoutMs = CARD_REFRESH_TIMEOUT_MS,
): Promise<{ service: string } | null> {
  const deadline = new AbortController();
  const timer = window.setTimeout(() => deadline.abort(), timeoutMs);
  try {
    const current = findCard(document, connection);
    const summary = document.querySelector("[data-connected-summary]");
    const expected = approval(document);
    if (
      !current ||
      !summary ||
      !expected ||
      !showsConnected(current) ||
      authorizingAgent()
    )
      return null;

    // The page's own query, so the read renders what a reload would (consent=required included).
    const url = new URL(
      window.location.pathname + window.location.search,
      window.location.origin,
    );
    const response = await fetch(url, {
      method: "GET",
      credentials: "same-origin",
      redirect: "manual",
      cache: "no-store",
      headers: { Accept: "text/html", [CARD_REFRESH_HEADER]: "1" },
      signal: signal
        ? AbortSignal.any([signal, deadline.signal])
        : deadline.signal,
    });
    if (
      response.type === "opaqueredirect" ||
      response.redirected ||
      response.status !== 200 ||
      !(response.headers.get("Content-Type") ?? "").includes("text/html")
    )
      return null;
    const fresh = new DOMParser().parseFromString(
      await response.text(),
      "text/html",
    );

    // Never swap in a page for another person, approval or set of services.
    if (approval(fresh) !== expected) return null;
    if (cardIDs(fresh) !== cardIDs(document)) return null;
    const found = findCard(fresh, connection);
    const freshSummary = fresh.querySelector("[data-connected-summary]");
    const card = found && failedCard(found);
    if (!card || !freshSummary) return null;
    const shown = count(summary, "data-connected-count");
    const total = count(freshSummary, "data-connected-total");
    const before = counted(current);
    const after = counted(card);
    if (shown === null || total === null || before === null || after === null)
      return null;
    // The person may have switched to an agent while the page was read.
    if (authorizingAgent() || deadline.signal.aborted) return null;

    const replacement = document.importNode(card, true);
    current.replaceWith(replacement);
    // Only this card's change applies; identity checks the page script settled stay as they are.
    const connected = Math.max(0, shown - before + after);
    summary.setAttribute("data-connected-count", String(connected));
    summary.textContent = `${connected} of ${total} connected`;

    const hint = fresh.querySelector("[data-connect-hint]");
    const row = document.querySelector("#consent-approve-form")?.parentElement;
    if (hint && row && !document.querySelector("[data-connect-hint]")) {
      row.after(document.importNode(hint, true));
    }

    replacement.dispatchEvent(
      new CustomEvent(CARD_REPLACED_EVENT, { bubbles: true }),
    );
    return { service: replacement.getAttribute("data-remote-display") ?? "" };
  } catch {
    return null;
  } finally {
    window.clearTimeout(timer);
  }
}

function count(el: Element, name: string): number | null {
  const value = Number(el.getAttribute(name));
  return el.hasAttribute(name) && Number.isInteger(value) ? value : null;
}
