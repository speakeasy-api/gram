import { readFileSync } from "node:fs";
import path from "node:path";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AskAiButton } from "./AskAiButton";

const state = vi.hoisted(() => ({
  available: true,
  needsAdmin: false,
  error: null as string | null,
  found: true,
  scope: true,
  grants: ["org:admin", "assistant:read"] as string[],
  // When set, hasScope runs the dashboard's own grant check over these grants.
  realGrants: null as unknown[] | null,
  grantsCurrent: true,
  impersonatorEmail: undefined as string | undefined,
  organizationOverride: false,
  sent: [] as string[],
  calls: [] as string[],
}));

vi.mock("@/components/insights-context", () => ({
  useInsightsState: () => ({
    available: true,
    assistantNeedsAdmin: state.needsAdmin,
    assistantError: state.error,
    canUseProjectAssistant: state.found,
    setIsExpanded: () => state.calls.push("expand"),
    sendPrompt: (p: string) => {
      state.calls.push("send");
      state.sent.push(p);
    },
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "proj_1" }),
  useOrganization: () => ({ id: "org-a" }),
  useSession: () => ({
    impersonatorEmail: state.impersonatorEmail,
    organizationOverride: state.organizationOverride,
  }),
}));
vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useProjectAssistantAvailable: () => state.available,
}));
vi.mock("@/hooks/useRBAC", async (original) => {
  const { hasScopeInGrants } =
    await original<typeof import("@/hooks/useRBAC")>();
  return {
    useRBAC: () => ({
      grantsCurrent: state.grantsCurrent,
      hasScope: (scope: string, resourceId?: string, projectId?: string) =>
        state.realGrants
          ? hasScopeInGrants(
              state.realGrants as Parameters<typeof hasScopeInGrants>[0],
              scope as Parameters<typeof hasScopeInGrants>[1],
              resourceId,
              projectId,
            )
          : state.scope && state.grants.includes(scope),
    }),
  };
});
vi.mock("@/routes", () => ({
  useRoutes: () => ({ chat: { conversation: { href: () => "/chat/new" } } }),
}));

const INVESTIGATION = { question: "How do I fix it?", context: "Facts" };

function renderButton(props: Partial<Parameters<typeof AskAiButton>[0]> = {}) {
  render(
    <MemoryRouter>
      <AskAiButton investigation={INVESTIGATION} {...props} />
    </MemoryRouter>,
  );
}

describe("AskAiButton", () => {
  afterEach(() => {
    cleanup();
    Object.assign(state, {
      available: true,
      needsAdmin: false,
      error: null,
      found: true,
      scope: true,
      grants: ["org:admin", "assistant:read"],
      realGrants: null,
      grantsCurrent: true,
      impersonatorEmail: undefined,
      organizationOverride: false,
      sent: [],
      calls: [],
    });
  });

  it("is the brand button with the sparkle and the fix label", () => {
    renderButton({
      "aria-label": "Ask AI to help fix: 2 people can't sign in",
    });
    const button = screen.getByRole("button", {
      name: "Ask AI to help fix: 2 people can't sign in",
    });
    expect(button.textContent).toBe("Ask AI to help fix this");
    expect(button.className).toContain("ask-ai-button");
    expect(button.querySelector(".ask-ai-sparkle")).toBeTruthy();
  });

  it("moves at rest only when live", () => {
    renderButton();
    expect(
      screen
        .getByRole("button")
        .closest(".ask-ai")
        ?.classList.contains("ask-ai-live"),
    ).toBe(false);
    cleanup();
    renderButton({ live: true });
    expect(
      screen
        .getByRole("button")
        .closest(".ask-ai")
        ?.classList.contains("ask-ai-live"),
    ).toBe(true);
  });

  it("closes the sheet first, then sends the question with its context", () => {
    const onLaunched = vi.fn(() => {
      state.calls.push("close");
    });
    renderButton({ onLaunched });
    fireEvent.click(screen.getByRole("button"));
    expect(state.calls).toEqual(["close", "expand", "send"]);
    expect(state.sent[0]).toBe(
      "<dashboard_context>\nFacts\n</dashboard_context>\n\nHow do I fix it?",
    );
  });

  // The assistant's platform tools need an organization admin, so only admins get the button.
  it.each([
    ["an organization admin", ["org:admin", "assistant:read"], true],
    ["a log reader who is not an admin", ["assistant:read", "log:read"], false],
    ["an admin without assistant:read", ["org:admin"], false],
  ] as const)("shows for %s: %s", (_, grants, shown) => {
    state.grants = [...grants];
    renderButton();
    expect(screen.queryByRole("button") !== null).toBe(shown);
  });

  it("hides when role preview drops organization admin", () => {
    const { rerender } = render(
      <MemoryRouter>
        <AskAiButton investigation={INVESTIGATION} />
      </MemoryRouter>,
    );
    expect(screen.getByRole("button")).toBeTruthy();
    // Role preview swaps the grants useRBAC reads.
    state.grants = ["assistant:read", "log:read"];
    rerender(
      <MemoryRouter>
        <AskAiButton investigation={INVESTIGATION} />
      </MemoryRouter>,
    );
    expect(screen.queryByRole("button")).toBeNull();
  });

  // An admin role inherited for every organization does not outrank a block on this one.
  it("is hidden when this organization blocks the admin grant", () => {
    const anywhere = (
      scope: string,
      kind: string,
      subScopes: string[] = [],
    ) => ({
      scope,
      subScopes,
      selectors: [{ resourceId: "*", resourceKind: kind }],
    });
    const admin = anywhere("org:admin", "org", ["org:read"]);
    const assistant = anywhere("assistant:read", "assistant");
    state.realGrants = [admin, assistant];
    renderButton();
    expect(screen.getByRole("button")).toBeTruthy();
    cleanup();
    state.realGrants = [
      admin,
      assistant,
      {
        scope: "org:blocked_read",
        subScopes: [],
        selectors: [{ resourceId: "org-a", resourceKind: "org" }],
      },
    ];
    renderButton();
    expect(screen.queryByRole("button")).toBeNull();
  });

  // The assistant's tools need a live member; support access and impersonation are not one.
  it.each([
    ["an impersonation session", { impersonatorEmail: "staff@example.com" }],
    ["a support session", { organizationOverride: true }],
  ])("is hidden in %s", (_, change) => {
    Object.assign(state, change);
    renderButton();
    expect(screen.queryByRole("button")).toBeNull();
  });

  // Grants fetched before a role preview change do not count until the new ones arrive.
  it("hides while the grants still belong to the previous role preview", () => {
    const view = () => (
      <MemoryRouter>
        <AskAiButton investigation={INVESTIGATION} />
      </MemoryRouter>
    );
    const { rerender } = render(view());
    expect(screen.getByRole("button")).toBeTruthy();
    // The preview switched; the admin grants are still cached while the new ones load.
    state.grantsCurrent = false;
    rerender(view());
    expect(screen.queryByRole("button")).toBeNull();
    // The new role's grants arrive without admin.
    state.grantsCurrent = true;
    state.grants = ["assistant:read", "log:read"];
    rerender(view());
    expect(screen.queryByRole("button")).toBeNull();
  });

  it.each([
    ["no project assistant", { available: false }],
    // A missing Project Assistant has no id, so it is not found.
    ["an assistant that needs an admin", { needsAdmin: true, found: false }],
    ["no assistant:read", { scope: false }],
    // A grant on another assistant only: reading the Project Assistant fails.
    [
      "a Project Assistant it cannot read",
      { error: "unavailable", found: false },
    ],
    // Until the lookup answers, a grant on another assistant looks the same as access.
    ["the Project Assistant still loading", { found: false }],
  ])("is hidden with %s", (_, change) => {
    Object.assign(state, change);
    renderButton();
    expect(screen.queryByRole("button")).toBeNull();
  });
});

// Every animation sits behind prefers-reduced-motion: no-preference, so reduce means no motion.
describe("Ask AI motion CSS", () => {
  const css = readFileSync(
    path.resolve(import.meta.dirname, "../../../App.css"),
    "utf8",
  );
  const start = css.indexOf("@property --ask-ai-angle");
  const own = css.slice(start, css.indexOf("@keyframes ask-ai-turn", start));
  const motion = own.indexOf("@media (prefers-reduced-motion: no-preference)");

  it("animates only inside the no-preference block", () => {
    expect(start).toBeGreaterThan(-1);
    expect(motion).toBeGreaterThan(-1);
    expect(own.slice(0, motion)).not.toMatch(/animation/);
    expect(own.slice(motion)).toMatch(
      /animation: ask-ai-turn 6s linear infinite/,
    );
  });

  it("keeps the tuned timings", () => {
    const block = own.slice(motion);
    for (const rule of [
      "ask-ai-turn 6s",
      "ask-ai-glow 4s",
      "ask-ai-twinkle 4s",
      "ask-ai-turn 2.5s",
      "ask-ai-breathe-row 1.5s",
      "ask-ai-cheer 1.5s",
      "ask-ai-wash 1.5s",
    ])
      expect(block).toContain(rule);
  });
});
