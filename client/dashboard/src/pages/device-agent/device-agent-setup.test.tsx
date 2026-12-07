import { TooltipProvider } from "@/components/ui/Tooltip";
import type { UseAgentToken } from "@/hooks/useAgentToken";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DeviceAgentSetup, ManagedProfileExample } from "./device-agent-setup";

// buildCopyText is what useAgentToken writes to the clipboard after minting,
// captured so tests can check the copied managed.json.
const agentToken = vi.hoisted(() => ({
  current: {} as UseAgentToken,
  buildCopyText: (_token: string): string => "",
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ slug: "example-corp", name: "Example Corp" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "example-corp", projectSlug: "default" }),
}));
// Install commands use the server's stable links only over HTTPS. Tests set
// serverURL.current to cover the other forms.
const serverURL = vi.hoisted(() => ({ current: "" }));
vi.mock("@/lib/utils", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/utils")>()),
  getServerURL: () => serverURL.current,
}));
vi.mock("@/components/code", () => ({
  CodeBlock: ({ children }: { children: string }) => <pre>{children}</pre>,
}));
// The idle API key revocation dry-run switch, which hides the notice beside
// minted agent tokens; every other flag reads as disabled.
const flags = vi.hoisted(() => ({ idleKeyRevocationDryRun: "disabled" }));
vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: (flag: string) => ({
    status:
      flag === "idle-api-key-revocation-dry-run"
        ? flags.idleKeyRevocationDryRun
        : "disabled",
  }),
}));
vi.mock("@/hooks/useAgentToken", () => ({
  useAgentToken: (opts: { buildCopyText?: (token: string) => string }) => {
    if (opts.buildCopyText) agentToken.buildCopyText = opts.buildCopyText;
    return agentToken.current;
  },
}));

function renderSetup(
  token: Partial<UseAgentToken>,
  ui: React.ReactElement = <DeviceAgentSetup />,
) {
  agentToken.current = {
    generatedToken: null,
    autoCopied: false,
    isPending: false,
    isError: false,
    canGenerate: true,
    hasExistingAgentKey: false,
    generate: vi.fn<() => void>(),
    generateAsync: vi
      .fn<() => Promise<{ token: string; id: string }>>()
      .mockResolvedValue({ token: "spk_org_test", id: "key_test" }),
    ...token,
  };
  // The release lookup retries once; no delay keeps a failed lookup fast.
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retryDelay: 0 } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <MemoryRouter>{ui}</MemoryRouter>
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return agentToken.current;
}

// The release manifest the setup sheet fetches, stubbed so tests stay off the
// network and always resolve the same version.
const RELEASE_VERSION = "1.2.3";

beforeEach(() => {
  serverURL.current = "https://app.example.com";
  vi.stubGlobal("fetch", async () =>
    Response.json({
      latest: { speakeasyd: { version: RELEASE_VERSION, artifacts: [] } },
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  flags.idleKeyRevocationDryRun = "disabled";
});

describe("DeviceAgentSetup organization values", () => {
  it("shows org_slug with a copy button outside the platform walkthroughs", () => {
    renderSetup({});

    expect(screen.getByText("example-corp")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy org_slug" })).toBeTruthy();
  });

  it("mints a token directly when none exists", () => {
    const token = renderSetup({});

    fireEvent.click(screen.getByRole("button", { name: /Generate token/ }));

    expect(token.generate).toHaveBeenCalledOnce();
  });

  it("re-generates without a confirmation when a token already exists", () => {
    const token = renderSetup({ hasExistingAgentKey: true });

    fireEvent.click(screen.getByRole("button", { name: /Re-generate token/ }));

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(token.generate).toHaveBeenCalledOnce();
  });

  it("shows a minted token once with a copy button", () => {
    renderSetup({ generatedToken: "spk_org_test" });

    expect(screen.getByText("spk_org_test")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy org_token" })).toBeTruthy();
    expect(screen.getByText(/shown only once/)).toBeTruthy();
  });

  it("disables minting without org:admin", () => {
    renderSetup({ canGenerate: false });

    const button = screen.getByRole("button", { name: /Generate token/ });
    expect((button as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("ManagedProfileExample auto_update", () => {
  it.each([
    ["macos", "automatic"],
    ["linux", "automatic"],
    ["windows", "notify"],
  ] as const)("ships %s fleets with %s", (os, mode) => {
    renderSetup({}, <ManagedProfileExample os={os} />);

    expect(document.body.textContent).toContain(`"auto_update": "${mode}"`);
    expect(screen.queryByText(/On Windows, set/)).toBeNull();
  });

  it.each([
    ["macos", "automatic"],
    ["linux", "automatic"],
    ["windows", "notify"],
  ] as const)(
    "shows and copies a minted token with %s's %s mode",
    (os, mode) => {
      renderSetup(
        { generatedToken: "spk_org_test" },
        <ManagedProfileExample os={os} />,
      );

      expect(document.body.textContent).toContain(
        `"org_token": "spk_org_test"`,
      );
      expect(document.body.textContent).toContain(`"auto_update": "${mode}"`);
      expect(
        JSON.parse(agentToken.buildCopyText("spk_org_test")),
      ).toMatchObject({ org_token: "spk_org_test", auto_update: mode });
    },
  );

  it("points the agent at a host its default does not reach", () => {
    renderSetup({}, <ManagedProfileExample os="macos" />);

    expect(JSON.parse(agentToken.buildCopyText("spk_org_test"))).toMatchObject({
      _control_plane_url: "https://app.example.com",
    });
    expect(screen.getByText(/Keep/).textContent).toContain(
      "_control_plane_url",
    );
  });

  it("leaves the agent on its default host", () => {
    serverURL.current = "https://app.getgram.ai";
    renderSetup({}, <ManagedProfileExample os="macos" />);

    expect(agentToken.buildCopyText("spk_org_test")).not.toContain(
      "_control_plane_url",
    );
    expect(document.body.textContent).not.toContain("_control_plane_url");
  });

  it("uses automatic and calls out Windows when no OS is given", () => {
    renderSetup({}, <ManagedProfileExample />);

    expect(document.body.textContent).toContain(`"auto_update": "automatic"`);
    expect(screen.getByText(/On Windows, set/)).toBeTruthy();
  });
});

describe("macOS install command", () => {
  it.each(["https://app.example.com", "https://app.example.com/"])(
    "downloads the stable pkg link of %s, even with a resolved version",
    async (url) => {
      serverURL.current = url;
      renderSetup({});

      fireEvent.click(screen.getByRole("img", { name: "macOS logo" }));

      await screen.findByText(`v${RELEASE_VERSION}`);
      expect(document.body.textContent).toContain(
        "curl -fSL -o speakeasy-agent.pkg https://app.example.com/rpc/install/device-agent-macos.pkg",
      );
    },
  );

  it("downloads the versioned bucket pkg without an HTTPS server URL", async () => {
    serverURL.current = "http://localhost:8080";
    renderSetup({});

    fireEvent.click(screen.getByRole("img", { name: "macOS logo" }));

    await screen.findByText(`v${RELEASE_VERSION}`);
    expect(document.body.textContent).toContain(
      `curl -fSL -o speakeasy-agent.pkg https://storage.googleapis.com/speakeasy-device-agent-releases-prod/v${RELEASE_VERSION}/speakeasy-agent_${RELEASE_VERSION}.pkg`,
    );
  });

  it("offers the stable pkg link when the version lookup fails", async () => {
    vi.stubGlobal("fetch", async () => new Response(null, { status: 503 }));
    renderSetup({});

    fireEvent.click(screen.getByRole("img", { name: "macOS logo" }));

    const link = await screen.findByRole("link", {
      name: "stable installer link",
    });
    expect(link.getAttribute("href")).toBe(
      "https://app.example.com/rpc/install/device-agent-macos.pkg",
    );
    // The stable snippet has no shell variables, so it runs in fish too.
    expect(screen.queryByText(/Uses bash syntax/)).toBeNull();
  });
});

describe("personal sign-in", () => {
  async function openPersonalSignIn() {
    renderSetup({});
    fireEvent.click(screen.getByRole("img", { name: "macOS logo" }));
    await screen.findByText(`v${RELEASE_VERSION}`);
    const personal = screen.getByRole("tab", { name: "Personal / PoC" });
    // Radix tabs activate on mouse down, not click.
    fireEvent.mouseDown(personal);
    fireEvent.click(personal);
  }

  it("sends people to managed.json on a host the agent's default does not reach", async () => {
    await openPersonalSignIn();

    expect(
      await screen.findByText("Use managed.json on this Speakeasy host"),
    ).toBeTruthy();
  });

  it("offers sign-in alone on the agent's default host", async () => {
    serverURL.current = "https://app.getgram.ai";
    await openPersonalSignIn();

    await screen.findByText(/set identity by signing in once/);
    expect(
      screen.queryByText("Use managed.json on this Speakeasy host"),
    ).toBeNull();
  });
});

describe("idle API key revocation notice", () => {
  const notice = /Unused keys are revoked after 30 days/;
  const reveals = [
    ["the org_token reveal", () => <DeviceAgentSetup />],
    ["the managed.json reveal", () => <ManagedProfileExample os="macos" />],
  ] as const;

  it.each(reveals)("shows beside %s by default", (_name, ui) => {
    renderSetup({ generatedToken: "spk_org_test" }, ui());

    expect(screen.getAllByText(notice).length).toBeGreaterThan(0);
  });

  it.each(reveals)(
    "stays hidden beside %s while the dry-run switch is on",
    (_name, ui) => {
      flags.idleKeyRevocationDryRun = "enabled";
      renderSetup({ generatedToken: "spk_org_test" }, ui());

      expect(screen.queryByText(notice)).toBeNull();
    },
  );

  it("stays hidden before a token is minted", () => {
    renderSetup({});

    expect(screen.queryByText(notice)).toBeNull();
  });
});
