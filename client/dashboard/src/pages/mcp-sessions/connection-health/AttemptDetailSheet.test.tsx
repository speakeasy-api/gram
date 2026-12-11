import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { afterEach, expect, it, vi } from "vitest";
import { AttemptDetailSheet, ContextFacts } from "./AttemptDetailSheet";
import type { AttemptDetail } from "./types";

const failedAttempt: AttemptDetail = {
  id: "ref_1",
  time: "2026-11-20T12:00:00Z",
  firstStartedAt: "2026-11-20T12:00:00Z",
  startedAt: "2026-11-20T12:00:00Z",
  count: 1,
  outcome: "failed",
  step: "sign_in",
  reason: "invalid_grant",
  app: { family: "", name: "Unlisted app" },
  steps: [],
  context: { retries: 0 },
};

const state = vi.hoisted(() => ({
  attempt: undefined as unknown,
  asks: [] as { label?: string; question: string }[],
  canAsk: true,
  answer: undefined as { peopleHidden?: boolean } | undefined,
}));

vi.mock("./askAi", () => ({
  ASK_AI_LABEL: "Ask AI to help fix this",
  useCanAskAi: () => state.canAsk,
}));

vi.mock("./AskAiButton", () => ({
  AskAiButton: ({
    label,
    investigation,
  }: {
    label?: string;
    investigation: { question: string };
  }) => {
    state.asks.push({ label, question: investigation.question });
    return <button type="button">{label}</button>;
  },
}));

vi.mock("@/routes", () => ({
  useRoutes: () => ({
    mcpSessions: {
      provider: {
        connectionLogs: { href: (id: string) => `/providers/${id}/logs` },
        connections: { href: (id: string) => `/providers/${id}/sessions` },
      },
    },
  }),
}));

vi.mock("./api", async (original) => ({
  ...(await original<object>()),
  useAttemptHere: () => ({
    query: { data: state.answer },
    attempt: state.attempt,
    elsewhere: !state.attempt,
    failed: false,
    isPending: false,
    retry: () => {},
  }),
}));

afterEach(() => {
  cleanup();
  state.attempt = undefined;
  state.asks = [];
  state.canAsk = true;
  state.answer = undefined;
});

// A failed attempt never signed in, so the fact names where it tried.
it("names the MCP sign-in of an attempt that did not sign in", () => {
  render(<ContextFacts attempt={failedAttempt} providerName="default" />);

  const label = screen.getByText("MCP sign-in");
  expect(label.tagName).toBe("DT");
  expect(label.nextElementSibling?.textContent).toBe("default");
  expect(screen.queryByText("Signed in through")).toBeNull();
});

it("names the sign-in provider on the attempt's ending", () => {
  render(
    <ContextFacts
      attempt={{
        ...failedAttempt,
        signInProvider: { id: "provider_a", name: "Example Docs" },
      }}
    />,
  );

  const label = screen.getByText("Sign-in provider");
  expect(label.tagName).toBe("DT");
  expect(label.nextElementSibling?.textContent).toBe("Example Docs");
});

it("shows no sign-in provider when the attempt names none", () => {
  render(<ContextFacts attempt={failedAttempt} providerName="default" />);

  expect(screen.queryByText("Sign-in provider")).toBeNull();
});

it.each(["server", "gateway"] as const)(
  "says an attempt is not on this %s",
  (serverNoun) => {
    render(
      <AttemptDetailSheet
        reference="ref_1"
        providerId="provider_1"
        lockedServerId="srv_1"
        serverNoun={serverNoun}
        onClose={() => {}}
      />,
    );
    expect(
      screen.getByText(`This attempt is not on this ${serverNoun}`),
    ).toBeTruthy();
  },
);

function renderAttempt(attempt: AttemptDetail, inConnectionLogs = false) {
  state.attempt = attempt;
  render(
    <MemoryRouter>
      <TooltipProvider>
        <AttemptDetailSheet
          reference={attempt.id}
          providerId="provider_1"
          inConnectionLogs={inConnectionLogs}
          onClose={() => {}}
        />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

const footer = () => document.querySelector("[data-slot=sheet-footer]");
const card = () =>
  screen.getByRole("region", { name: "Message" }) as HTMLElement;

// "Help fix" only where something broke; the button is in the message card, never the footer.
it.each([
  ["failed", "Ask AI to help fix this", /how do I fix it\?/, "failure"],
  ["blocked", "Ask AI to help fix this", /how do I fix it\?/, "failure"],
  ["didnt_finish", "Ask AI to help fix this", /how do I fix it\?/, "neutral"],
  [
    "declined",
    "Ask AI about this",
    /is there anything I should change\?/,
    "neutral",
  ],
  ["in_progress", "Ask AI about this", /What has happened so far\?/, "neutral"],
] as const)(
  "puts the Ask AI button in the card for a %s attempt",
  (outcome, label, question, tone) => {
    renderAttempt({ ...failedAttempt, outcome, message: "It failed." });
    const ask = screen.getByRole("button", { name: label });
    expect(card().contains(ask)).toBe(true);
    expect(footer()?.contains(ask) ?? false).toBe(false);
    expect(state.asks.at(-1)?.question).toMatch(question);
    // Red only for the outcomes the logs show in red.
    expect(card().className).toContain(
      tone === "failure" ? "border-l-destructive" : "border-l-foreground",
    );
  },
);

it("keeps the message card without an action row for a connected attempt", () => {
  renderAttempt({
    ...failedAttempt,
    outcome: "connected",
    message: "Signed in.",
  });
  expect(card().textContent).toBe("MessageSigned in.");
  expect(screen.queryByRole("button", { name: /Ask AI/ })).toBeNull();
});

it("keeps the message card without an action row without assistant access", () => {
  state.canAsk = false;
  renderAttempt({ ...failedAttempt, message: "It failed." });
  expect(card().textContent).toBe("MessageIt failed.");
  expect(screen.queryByRole("button", { name: /Ask AI/ })).toBeNull();
});

it("has only the Connection Logs link in the footer, outside Connection Logs", () => {
  renderAttempt(failedAttempt);
  const link = screen.getByRole("link", { name: "Open in Connection Logs" });
  const url = new URL(link.getAttribute("href") ?? "", "http://x");
  expect(url.pathname).toBe("/providers/provider_1/logs");
  expect(url.searchParams.get("attempt")).toBe("ref_1");
  expect(link.className).toContain("border");
  expect(footer()?.textContent).toBe("Open in Connection Logs");
});

it("has no footer in Connection Logs", () => {
  renderAttempt(failedAttempt, true);
  expect(footer()).toBeNull();
  expect(
    screen.getByRole("button", { name: "Ask AI to help fix this" }),
  ).toBeTruthy();
});

// Outside the tabs, so it shows on Details and Raw data alike.
it("puts the card above the tabs", () => {
  renderAttempt({ ...failedAttempt, message: "It failed." });
  expect(screen.getByRole("tabpanel").contains(card())).toBe(false);
  expect(card().compareDocumentPosition(screen.getByRole("tablist"))).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING,
  );
});

// An attempt with no message: the card is the action row alone, with no empty body above it.
it("leaves out the card's body when the attempt has no message", () => {
  renderAttempt({
    ...failedAttempt,
    message: undefined,
    technicalMessage: undefined,
  });
  const region = screen.getByRole("region", { name: "Ask AI" });
  expect(region.children).toHaveLength(1);
  expect(region.firstElementChild?.className).not.toContain("border-t");
  expect(region.textContent).toBe("Ask AI to help fix this");
});

const withPerson: AttemptDetail = {
  ...failedAttempt,
  person: { subjectUrn: "hidden", kind: "user", name: "A person" },
  server: { id: "srv_1", kind: "mcp", name: "Linear" },
};
const PEOPLE_HIDDEN = "People are hidden during support access.";

it("says people are hidden and drops person links while they are", () => {
  state.answer = { peopleHidden: true };
  renderAttempt(withPerson);
  expect(screen.getAllByText(PEOPLE_HIDDEN)).toHaveLength(1);
  expect(screen.getAllByText("A person").length).toBeGreaterThan(0);
  expect(screen.queryByText("Related")).toBeNull();
  const link = screen.getByRole("link", { name: "Open in Connection Logs" });
  const url = new URL(link.getAttribute("href") ?? "", "http://x");
  expect(url.searchParams.get("person")).toBeNull();
  expect(url.searchParams.get("server")).toBe("srv_1");
});

it("keeps person links and no note for everyone else", () => {
  state.answer = { peopleHidden: false };
  renderAttempt(withPerson);
  expect(screen.queryByText(PEOPLE_HIDDEN)).toBeNull();
  expect(screen.getByText("Related")).toBeTruthy();
  const link = screen.getByRole("link", { name: "Open in Connection Logs" });
  const url = new URL(link.getAttribute("href") ?? "", "http://x");
  expect(url.searchParams.get("person")).toBe("hidden");
});
