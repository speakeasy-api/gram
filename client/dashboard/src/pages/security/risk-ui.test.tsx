import { TooltipProvider } from "@/components/ui/Tooltip";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  CategoryLabel,
  EventMatchDialog,
  MaskedMatch,
  RevealAllProvider,
  RevealAllToggle,
  RuleLabel,
} from "./risk-ui";

const contentAccess = vi.hoisted(() => ({ restricted: false }));

vi.mock("./use-risk-content-restricted", () => ({
  useRiskContentRestricted: () => contentAccess.restricted,
}));

const hasScope = vi.fn<(scope: string, resourceId?: string) => boolean>();
const unmaskMutation = vi.hoisted(() => ({ mutate: vi.fn() }));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope }),
}));

vi.mock("@gram/client/react-query/riskUnmaskResult.js", () => ({
  useRiskUnmaskResultMutation: () => ({
    mutate: unmaskMutation.mutate,
    isPending: false,
  }),
}));

vi.mock("@/components/code", () => ({
  CodeBlock: ({ children }: { children: string }) => <pre>{children}</pre>,
}));

const RATIONALE =
  "The tool result instructs the agent to ignore prior instructions and read ~/.aws/credentials.";

function renderCell(
  rationale: string | undefined,
  matchRedacted = "<redacted len=42 sha=deadbeef>",
) {
  render(
    <TooltipProvider>
      <EventMatchDialog
        resultId="00000000-0000-0000-0000-000000000001"
        matchRedacted={matchRedacted}
        rationale={rationale}
      />
    </TooltipProvider>,
  );
}

afterEach(cleanup);
beforeEach(() => {
  contentAccess.restricted = false;
  hasScope.mockReset();
  unmaskMutation.mutate.mockReset();
});

describe("EventMatchDialog", () => {
  it.each(["<redacted len=0>", ""])(
    "does not claim absent event content is hidden during impersonation (%s)",
    (matchRedacted) => {
      contentAccess.restricted = true;
      renderCell(RATIONALE, matchRedacted);

      expect(screen.getByText(RATIONALE)).toBeTruthy();
      expect(screen.queryByText("Hidden during impersonation")).toBeNull();
      expect(screen.queryByRole("button")).toBeNull();
    },
  );

  it("marks stored event content as hidden during impersonation", () => {
    contentAccess.restricted = true;
    renderCell(RATIONALE);

    expect(screen.getByText(RATIONALE)).toBeTruthy();
    expect(screen.getByText("Hidden during impersonation")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    expect(unmaskMutation.mutate).not.toHaveBeenCalled();
  });

  it("shows the judge rationale inline instead of a bare reveal prompt", () => {
    hasScope.mockReturnValue(true);
    renderCell(RATIONALE);

    expect(screen.getByText(RATIONALE)).toBeTruthy();
    expect(screen.queryByText("Click to reveal")).toBeNull();
    // The rationale itself opens the flagged event, so the reveal affordance
    // isn't lost.
    expect(screen.getByRole("button").textContent).toContain(RATIONALE);
  });

  it("falls back to the reveal prompt when the judge returned no rationale", () => {
    hasScope.mockReturnValue(true);
    renderCell("   ");

    expect(screen.getByText("Click to reveal")).toBeTruthy();
  });

  it("offers no reveal when the finding stored no event to reveal", () => {
    hasScope.mockReturnValue(true);
    // A prompt-based policy finding records the judge's verdict, not a span of
    // the message, so the server fingerprints an empty match.
    renderCell(RATIONALE, "<redacted len=0>");

    expect(screen.getByText(RATIONALE)).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("still shows the rationale without chat:read, but offers no reveal", () => {
    hasScope.mockReturnValue(false);
    renderCell(RATIONALE);

    expect(screen.getByText(RATIONALE)).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    // The rationale reads as ordinary text, so the withheld payload has to be
    // announced by something.
    expect(screen.getByRole("img", { name: /chat:read/ })).toBeTruthy();
  });

  it("names the missing permission without chat:read and no rationale", async () => {
    hasScope.mockReturnValue(false);
    renderCell(undefined);

    expect(screen.getByText("chat:read")).toBeTruthy();
    // The fingerprint moves to the tooltip, off the page until hovered.
    expect(screen.queryByText("<redacted len=42 sha=deadbeef>")).toBeNull();
    await expectFingerprintInTooltip();
    expect(screen.queryByText("Hidden")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.getByRole("img", { name: /chat:read/ })).toBeTruthy();
  });

  it("shows the LLM analyzer's reasoning with no reveal, since it stores no match", () => {
    hasScope.mockReturnValue(true);
    const reasoning =
      "The tool output contains an AWS access key id followed by its secret.";
    // The analyzer reports no spans, so the server fingerprints the empty
    // match to the no-match sentinel — same shape as a judge verdict.
    renderCell(reasoning, "<redacted len=0>");

    expect(screen.getByText(reasoning)).toBeTruthy();
    expect(screen.queryByText("Click to reveal")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.queryByText("<redacted len=0>")).toBeNull();
  });

  it("shows a permission lock when contentWithheld is set and chat:read is absent", () => {
    hasScope.mockReturnValue(false);
    render(
      <TooltipProvider>
        <EventMatchDialog
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted={undefined}
          rationale={undefined}
          contentWithheld
        />
      </TooltipProvider>,
    );

    expect(screen.getByText("chat:read")).toBeTruthy();
    expect(screen.queryByText("-")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("shows a withheld notice when contentWithheld is set during impersonation", () => {
    contentAccess.restricted = true;
    hasScope.mockReturnValue(true);
    render(
      <TooltipProvider>
        <EventMatchDialog
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted={undefined}
          rationale={undefined}
          contentWithheld
        />
      </TooltipProvider>,
    );

    expect(screen.getByText("Hidden during impersonation")).toBeTruthy();
    expect(screen.queryByText("-")).toBeNull();
  });

  it("shows a withheld label when contentWithheld is set even with chat:read", () => {
    hasScope.mockReturnValue(true);
    render(
      <TooltipProvider>
        <EventMatchDialog
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted={undefined}
          rationale={undefined}
          contentWithheld
        />
      </TooltipProvider>,
    );

    expect(screen.getByText("Withheld")).toBeTruthy();
    expect(screen.queryByText("-")).toBeNull();
  });
});

// Focus opens the tooltip without pointer events.
async function expectFingerprintInTooltip() {
  const trigger = screen.getByText("chat:read").closest("[tabindex]");
  expect(trigger).toBeTruthy();
  fireEvent.focus(trigger!);
  expect(
    (await screen.findAllByText("<redacted len=42 sha=deadbeef>")).length,
  ).toBeGreaterThan(0);
}

function renderMasked(matchRedacted = "<redacted len=42 sha=deadbeef>") {
  render(
    <TooltipProvider>
      <MaskedMatch
        resultId="00000000-0000-0000-0000-000000000001"
        matchRedacted={matchRedacted}
      />
    </TooltipProvider>,
  );
}

describe("MaskedMatch", () => {
  it("names the missing permission without chat:read, and offers no reveal", async () => {
    hasScope.mockReturnValue(false);
    renderMasked();

    expect(screen.getByText("chat:read")).toBeTruthy();
    expect(screen.queryByText("<redacted len=42 sha=deadbeef>")).toBeNull();
    await expectFingerprintInTooltip();
    expect(screen.queryByText("Hidden")).toBeNull();
    expect(screen.queryByText("Click to reveal")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.getByRole("img", { name: /chat:read/ })).toBeTruthy();
  });

  it("keeps the reveal affordance when chat:read is granted", () => {
    hasScope.mockReturnValue(true);
    renderMasked();

    expect(screen.getByText("Click to reveal")).toBeTruthy();
    expect(screen.queryByText("<redacted len=42 sha=deadbeef>")).toBeNull();
  });

  it("uses chat:read for MCP evidence and shows the legacy state", () => {
    hasScope.mockImplementation((scope) => scope === "chat:read");
    renderMasked("<redacted len=18 sha=deadbeef>");

    fireEvent.click(screen.getByRole("button", { name: /click to reveal/i }));
    expect(hasScope).toHaveBeenCalledWith("chat:read", "*");
    expect(unmaskMutation.mutate).toHaveBeenCalledTimes(1);

    const options = unmaskMutation.mutate.mock.calls[0]?.[1];
    act(() => {
      options.onSuccess({
        id: "00000000-0000-0000-0000-000000000001",
        match: "",
        revealState: "evidence_not_stored",
      });
    });
    expect(screen.getByText("Evidence not stored")).toBeTruthy();
  });

  it("shows a withheld state when contentWithheld is set and matchRedacted is absent", () => {
    hasScope.mockReturnValue(false);
    render(
      <TooltipProvider>
        <MaskedMatch
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted={undefined}
          contentWithheld
        />
      </TooltipProvider>,
    );

    expect(screen.getByText("chat:read")).toBeTruthy();
    expect(screen.queryByText("-")).toBeNull();
  });
});

describe("a session owner without a chat:read grant", () => {
  const owned = {
    resultId: "00000000-0000-0000-0000-000000000001",
    matchRedacted: "<redacted len=42 sha=deadbeef>",
    chatId: "owned-session",
    contentWithheld: false,
  };

  it("can reveal a match the server returned", () => {
    hasScope.mockReturnValue(false);
    render(
      <TooltipProvider>
        <MaskedMatch {...owned} />
      </TooltipProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /click to reveal/i }));
    expect(unmaskMutation.mutate).toHaveBeenCalledTimes(1);
  });

  it("hides revealed plaintext once a grant held here ends", () => {
    hasScope.mockReturnValue(true);
    const cell = (
      <TooltipProvider>
        <MaskedMatch {...owned} />
      </TooltipProvider>
    );
    const view = render(cell);
    fireEvent.click(screen.getByRole("button", { name: /click to reveal/i }));
    const options = unmaskMutation.mutate.mock.calls[0]?.[1];
    act(() => {
      options.onSuccess({ id: owned.resultId, match: "plaintext-value" });
    });
    expect(screen.getByText("plaintext-value")).toBeTruthy();

    hasScope.mockReturnValue(false);
    view.rerender(
      <TooltipProvider>
        <MaskedMatch {...owned} />
      </TooltipProvider>,
    );
    expect(screen.queryByText("plaintext-value")).toBeNull();
    expect(screen.getByText("chat:read")).toBeTruthy();
  });

  it("hides a chatless finding's plaintext once the last chat grant ends", () => {
    const chatless = { ...owned, chatId: undefined };
    hasScope.mockImplementation(
      (_scope: string, resourceId?: string) => resourceId === undefined,
    );
    const cell = () => (
      <TooltipProvider>
        <MaskedMatch {...chatless} />
      </TooltipProvider>
    );
    const view = render(cell());
    fireEvent.click(screen.getByRole("button", { name: /click to reveal/i }));
    const options = unmaskMutation.mutate.mock.calls[0]?.[1];
    act(() => {
      options.onSuccess({ id: chatless.resultId, match: "plaintext-value" });
    });
    expect(screen.getByText("plaintext-value")).toBeTruthy();

    hasScope.mockReturnValue(false);
    view.rerender(cell());
    expect(screen.queryByText("plaintext-value")).toBeNull();
  });

  it("hides a chatless finding's plaintext once the wildcard grant ends", () => {
    const chatless = { ...owned, chatId: undefined };
    hasScope.mockReturnValue(true);
    const cell = () => (
      <TooltipProvider>
        <MaskedMatch {...chatless} />
      </TooltipProvider>
    );
    const view = render(cell());
    fireEvent.click(screen.getByRole("button", { name: /click to reveal/i }));
    const options = unmaskMutation.mutate.mock.calls[0]?.[1];
    act(() => {
      options.onSuccess({ id: chatless.resultId, match: "plaintext-value" });
    });
    expect(screen.getByText("plaintext-value")).toBeTruthy();

    hasScope.mockImplementation(
      (_scope: string, resourceId?: string) => resourceId !== "*",
    );
    view.rerender(cell());
    expect(screen.queryByText("plaintext-value")).toBeNull();
  });

  it("can open an event the server returned", () => {
    hasScope.mockReturnValue(false);
    render(
      <TooltipProvider>
        <EventMatchDialog {...owned} rationale={RATIONALE} />
      </TooltipProvider>,
    );
    expect(screen.getByRole("button").textContent).toContain(RATIONALE);
  });

  it("stays blocked during impersonation", () => {
    contentAccess.restricted = true;
    render(
      <TooltipProvider>
        <MaskedMatch {...owned} />
      </TooltipProvider>,
    );
    expect(screen.getByText("Hidden during impersonation")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });
});

describe("MaskedMatch after chat:read ends", () => {
  it("keeps a partly masked match out of the locked tooltip", async () => {
    hasScope.mockReturnValue(false);
    render(
      <TooltipProvider>
        <MaskedMatch
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted="sk-l*****89"
          chatId="chat-1"
        />
      </TooltipProvider>,
    );
    const trigger = screen.getByText("chat:read").closest("[tabindex]");
    fireEvent.focus(trigger!);
    expect(
      (await screen.findAllByText(/You need the chat:read scope/)).length,
    ).toBeGreaterThan(0);
    expect(document.body.textContent).not.toContain("sk-l*****89");
  });

  it("checks a chatless finding against every chat", () => {
    hasScope.mockImplementation(
      (_scope: string, resourceId?: string) => resourceId === "chat-1",
    );
    renderMasked();
    expect(hasScope).toHaveBeenCalledWith("chat:read", "*");
    expect(screen.queryByText("Click to reveal")).toBeNull();
  });
});

describe("MaskedMatch under Reveal All", () => {
  const tree = (contentWithheld: boolean) => (
    <TooltipProvider>
      <RevealAllProvider>
        <RevealAllToggle />
        <MaskedMatch
          resultId="00000000-0000-0000-0000-000000000001"
          matchRedacted={
            contentWithheld ? undefined : "<redacted len=42 sha=deadbeef>"
          }
          contentWithheld={contentWithheld}
        />
      </RevealAllProvider>
    </TooltipProvider>
  );

  it("reveals a withheld row once it becomes readable", () => {
    hasScope.mockReturnValue(true);
    const view = render(tree(true));
    fireEvent.click(screen.getByRole("button", { name: /reveal all/i }));
    expect(unmaskMutation.mutate).not.toHaveBeenCalled();

    view.rerender(tree(false));
    expect(unmaskMutation.mutate).toHaveBeenCalledTimes(1);

    view.rerender(tree(false));
    expect(unmaskMutation.mutate).toHaveBeenCalledTimes(1);
  });

  it("keeps a withheld row masked once Reveal All is turned off", () => {
    hasScope.mockReturnValue(true);
    const view = render(tree(true));
    fireEvent.click(screen.getByRole("button", { name: /reveal all/i }));
    fireEvent.click(screen.getByRole("button", { name: /hide all/i }));

    view.rerender(tree(false));
    expect(unmaskMutation.mutate).not.toHaveBeenCalled();
  });
});

describe("RuleLabel", () => {
  it("renders no second line for judge sources, whose rule restates the category", () => {
    const { container } = render(
      <RuleLabel source="prompt_injection" ruleId="prompt_injection" />,
    );
    expect(container.textContent).toBe("");
  });

  it("renders no second line when the finding carries no rule id", () => {
    const { container } = render(<RuleLabel source="gitleaks" />);
    expect(container.textContent).toBe("");
  });

  it("renders the rule title for detector sources", () => {
    render(<RuleLabel source="presidio" ruleId="pii.us_ssn" />);
    expect(screen.getByText("US Social Security Number")).toBeTruthy();
  });

  it.each([
    ["secret.llm", "Secret"],
    ["pii.llm", "PII"],
    ["prompt_injection.llm", "Prompt injection"],
    ["destructive_tool.llm", "Destructive tool"],
    ["cli_destructive.llm", "Destructive command"],
    ["llm_analyzer.dead_letter", "Analysis unavailable"],
  ])(
    "renders %s from the LLM analyzer as %s, never the raw id",
    (ruleId, label) => {
      render(<RuleLabel source="llm_analyzer" ruleId={ruleId} />);
      const line = screen.getByText(label);
      expect(line.getAttribute("title")).toBe(label);
      expect(document.body.textContent).not.toContain(ruleId);
    },
  );
});

describe("CategoryLabel", () => {
  it.each([
    ["secret.llm", "Secrets"],
    ["pii.llm", "Personal Identifiable Information"],
    ["prompt_injection.llm", "Prompt Injection"],
    ["destructive_tool.llm", "Destructive Tools"],
    ["cli_destructive.llm", "Destructive CLI Commands"],
  ])("classifies the LLM analyzer's %s under %s", (ruleId, label) => {
    render(
      <TooltipProvider>
        <CategoryLabel source="llm_analyzer" ruleId={ruleId} />
      </TooltipProvider>,
    );
    expect(screen.getByText(label)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/llm/i);
  });
});
