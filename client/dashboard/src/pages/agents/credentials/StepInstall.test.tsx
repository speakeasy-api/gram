import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { StepInstall } from "./StepInstall";

const flags = vi.hoisted(() => ({ idleKeyRevocationDryRun: "disabled" }));
vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: (flag: string) => ({
    status:
      flag === "idle-api-key-revocation-dry-run"
        ? flags.idleKeyRevocationDryRun
        : "disabled",
  }),
}));

afterEach(() => {
  cleanup();
  flags.idleKeyRevocationDryRun = "disabled";
});

const gatewayURL = "https://api.example.test/mcp/gateway/example/projects/main";

it("adds the gateway to OpenClaw by hand with the key from the environment", () => {
  const writeText = vi.fn<(text: string) => Promise<void>>(() =>
    Promise.resolve(),
  );
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  render(
    <StepInstall
      onIssue={vi.fn<() => void>()}
      issuing={false}
      secret="gram_secret"
      existingKey={null}
      gatewayURL={gatewayURL}
      serverCount={1}
    />,
  );

  fireEvent.click(
    screen.getByRole("button", { name: "Copy OpenClaw 2026.10.6 or later" }),
  );

  const copied = writeText.mock.calls[0]?.[0] ?? "";
  // One plain command. The header is
  // single-quoted, so the shell never expands the key into argv: OpenClaw
  // saves the ${VAR} reference and resolves it from its environment.
  expect(copied).toContain(`openclaw mcp add speakeasy --url ${gatewayURL}`);
  expect(copied).toContain("--transport streamable-http --no-probe");
  expect(copied).toContain(
    "--header 'Authorization=Bearer ${SPEAKEASY_AGENT_KEY}'",
  );
  expect(copied).not.toContain('"Authorization=Bearer $SPEAKEASY_AGENT_KEY"');
  expect(copied).not.toContain("gram_secret");
});

it("copies a Grokbot prompt for the assigned gateway without the API key", () => {
  const writeText = vi.fn<(text: string) => Promise<void>>(() =>
    Promise.resolve(),
  );
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  render(
    <StepInstall
      onIssue={vi.fn<() => void>()}
      issuing={false}
      secret="gram_secret"
      existingKey={null}
      gatewayURL={gatewayURL}
      serverCount={1}
    />,
  );

  fireEvent.mouseDown(screen.getByRole("tab", { name: "Grokbot" }), {
    button: 0,
    ctrlKey: false,
  });
  expect(
    screen.getByRole("tab", { name: "Grokbot" }).getAttribute("aria-selected"),
  ).toBe("true");
  expect(
    screen.getByRole("heading", { name: "Personal bots and team bots" }),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /cannot connect multiple personal bots with separate agent identities/,
    ),
  ).toBeTruthy();
  expect(
    screen.getByText(/Each team bot gets its own set of connectors/),
  ).toBeTruthy();
  expect(
    screen
      .getByRole("link", { name: "promote it to a team bot" })
      .getAttribute("href"),
  ).toBe("https://docs.grok.com/grok-bot/create-a-team-bot#share-it");
  expect(
    screen.getByText(
      /Team bots require a Grokbot Team or Enterprise plan and at least one teammate/,
    ),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /Bots running on your computer stay personal; create a cloud team bot instead/,
    ),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /limit both the bot’s sharing audience and the agent identity’s gateway permissions/,
    ),
  ).toBeTruthy();
  expect(screen.getByText("Paste this prompt into Grokbot.")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Copy Grokbot prompt" }));

  const copied = writeText.mock.calls[0]?.[0] ?? "";
  expect(copied).toContain("masked secret input (secret-request)");
  expect(copied).toContain('labeled "Speakeasy Gateway API key"');
  expect(copied).toContain(
    "Don't ask me to paste it in chat, and never print or echo the value.",
  );
  expect(copied).toContain('test -n "$SPEAKEASY_AGENT_KEY"');
  const argsLine = copied
    .split("\n")
    .find((line) => line.startsWith("   args: "));
  expect(JSON.parse(argsLine!.slice("   args: ".length))).toEqual([
    "-y",
    "mcp-remote",
    gatewayURL,
    "--header",
    "Authorization: Bearer ${SPEAKEASY_AGENT_KEY}",
  ]);
  expect(copied).toContain("command: npx");
  expect(copied).not.toContain("command: sh");
  expect(copied).toContain(
    "Ask me which existing Grokbot MCP connection to update",
  );
  expect(copied).toContain(`verify its URL is exactly ${gatewayURL}`);
  expect(copied).toContain(
    "ask me to confirm it belongs to the intended Agent Identity",
  );
  expect(copied).toContain(
    'Keep its name, even if it is not "speakeasy-gateway"',
  );
  expect(copied).toContain(
    "Stop before making changes if the selected entry or URL cannot be verified",
  );
  expect(copied).toContain("Do not create a duplicate when I choose an update");
  expect(copied).toContain("leave every other connection unchanged");
  expect(copied).toContain("Choose a fresh, unused secret slot");
  expect(copied).toContain(
    "Stop before making changes if the slot cannot be verified as unused",
  );
  expect(copied).toContain(
    "Do not read, overwrite, or delete any existing secret",
  );
  expect(copied).toContain(
    "update only the selected entry, binding it to the fresh secret slot",
  );
  expect(copied).toContain(
    "if the bridge requests OAuth or browser sign-in, cancel",
  );
  expect(copied).toContain(
    "do not authorize it or substitute a user-session token",
  );
  expect(copied).toContain(
    "substitute that name in the literal header reference",
  );
  expect(copied).toContain(
    "Do not use a shell to expand the key into process arguments",
  );
  expect(copied).toContain(
    "Verify the intended server's URL and binding to the newly submitted key before connecting",
  );
  expect(copied).toContain("connection_status");
  expect(copied).toContain("sign-in status as a card");
  expect(copied).not.toContain("gram_secret");
});

function covered(existingKey: { lastUsedAt?: Date } | null | undefined) {
  render(
    <StepInstall
      onIssue={vi.fn<() => void>()}
      issuing={false}
      secret={null}
      existingKey={existingKey}
      gatewayURL={gatewayURL}
      serverCount={1}
    />,
  );
}

it("claims neither state while the agent's keys are unknown", () => {
  covered(undefined);
  expect(
    screen.getByText("A key that already exists cannot be shown here."),
  ).toBeTruthy();
  expect(
    screen.getByText(/any key the agent already holds keeps working/),
  ).toBeTruthy();
  expect(
    screen.queryByText("This agent needs a key before it can be connected."),
  ).toBeNull();
  expect(screen.getByRole("button", { name: "Issue a key" })).toBeTruthy();
});

it("asks for a key when the agent has none", () => {
  covered(null);
  expect(
    screen.getByText("This agent needs a key before it can be connected."),
  ).toBeTruthy();
  expect(screen.getByRole("button", { name: "Issue a key" })).toBeTruthy();
});

it("says an agent with a used key is already connected", () => {
  covered({ lastUsedAt: new Date(Date.now() - 3 * 3_600_000) });
  expect(
    screen.getByText(
      "This agent is already connected. Its key was last used 3h ago.",
    ),
  ).toBeTruthy();
  expect(screen.getByText(/the current one keeps working/)).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Issue another key" }),
  ).toBeTruthy();
});

it("says an agent already has a key that nothing has used yet", () => {
  covered({});
  expect(screen.getByText("This agent already has a key.")).toBeTruthy();
  expect(
    screen.getByText(/Nothing has used it yet: issue another only if/),
  ).toBeTruthy();
  expect(screen.queryByText(/the current one keeps working/)).toBeNull();
  expect(
    screen.getByRole("button", { name: "Issue another key" }),
  ).toBeTruthy();
});

it.each([
  [
    "project_assignment_required" as const,
    "This agent is not assigned to a project.",
    "Assign the agent to a project before setting up its runtime.",
  ],
  [
    "machine_access_disabled" as const,
    "Machine access to this project gateway is disabled.",
    "Ask an administrator to enable project gateway machine access, then reload this page.",
  ],
  [
    "turned_off" as const,
    "The project gateway is turned off.",
    "Turn on the project gateway, then reload this page.",
  ],
])(
  "withholds setup with an actionable %s state",
  (reason, description, action) => {
    render(
      <StepInstall
        onIssue={vi.fn<() => void>()}
        issuing={false}
        secret="gram_secret"
        existingKey={null}
        gatewayURL=""
        gatewayUnavailableReason={reason}
        serverCount={1}
      />,
    );

    expect(screen.getByText(description)).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain(action);
    expect(screen.queryByRole("tab", { name: "One-line setup" })).toBeNull();
    expect(screen.queryByLabelText("Claude Code")).toBeNull();
    expect(screen.queryByRole("tab", { name: "Grokbot" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Copy Grokbot prompt" }),
    ).toBeNull();
  },
);

it.each([
  ["enabled", false],
  ["disabled", true],
  ["missing", true],
  ["error", true],
])(
  "with the idle revocation dry-run switch %s, says unused keys are revoked: %s",
  (status, shown) => {
    flags.idleKeyRevocationDryRun = status;
    render(
      <StepInstall
        onIssue={vi.fn<() => void>()}
        issuing={false}
        secret="gram_secret"
        existingKey={null}
        gatewayURL={gatewayURL}
        serverCount={1}
      />,
    );
    const notices = screen.queryAllByText(
      /Unused keys are revoked after 30 days\./,
    );
    expect(notices).toHaveLength(shown ? 2 : 0);
  },
);
