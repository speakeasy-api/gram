import { GramError } from "@gram/client/models/errors/gramerror.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { SelfGrantAccess } from "./temporary-access";

const createGrant = vi.hoisted(() => ({ mutate: vi.fn() }));
const challenges = vi.hoisted(() => ({ value: [] as object[] }));

vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ organizationOverride: false }),
  useUser: () => ({ id: "admin-1" }),
}));

vi.mock("@/hooks/useScopeCatalogue", () => ({
  useScopeCatalogue: () => ({
    catalogue: new Map([
      [
        "chat:read",
        {
          slug: "chat:read",
          label: "View agent sessions",
          resourceType: "chat",
          temporaryGrantable: true,
        },
      ],
    ]),
    tasks: [],
  }),
}));

vi.mock("@gram/client/react-query/challenges.js", () => ({
  useChallenges: () => ({
    data: { challenges: challenges.value, total: challenges.value.length },
    isLoading: false,
  }),
  invalidateAllChallenges: vi.fn(),
}));

vi.mock("@gram/client/react-query/createTemporaryGrant.js", () => ({
  useCreateTemporaryGrantMutation: () => ({
    mutate: createGrant.mutate,
    isPending: false,
  }),
}));

function renderWithClient(ui: React.ReactElement) {
  const client = new QueryClient();
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>{ui}</TooltipProvider>
    </QueryClientProvider>,
  );
}

function openAndFill(reason: string) {
  fireEvent.click(
    screen.getByRole("button", { name: /grant myself temporary access/i }),
  );
  fireEvent.change(screen.getByLabelText("Reason"), {
    target: { value: reason },
  });
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});
beforeEach(() => {
  createGrant.mutate.mockReset();
  challenges.value = [];
});

describe("SelfGrantAccess", () => {
  it("keeps end-of-day access unavailable near midnight", () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(2026, 0, 1, 23, 55));
    renderWithClient(<SelfGrantAccess scope="chat:read" resourceId="chat-1" />);
    openAndFill("Investigate");

    const endOfDay = screen.getByRole("button", { name: "End of day" });
    expect(endOfDay.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(endOfDay);
    expect(endOfDay.getAttribute("aria-pressed")).toBe("false");
    expect(
      screen
        .getByRole("button", { name: "2 hours" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    expect(createGrant.mutate).not.toHaveBeenCalled();
  });

  it("needs a reason before granting", () => {
    renderWithClient(<SelfGrantAccess scope="chat:read" resourceId="chat-1" />);
    fireEvent.click(
      screen.getByRole("button", { name: /grant myself temporary access/i }),
    );
    expect(screen.getByRole("button", { name: "Grant access" })).toHaveProperty(
      "disabled",
      true,
    );
  });

  it("grants the viewer this chat for two hours and resolves their denials", () => {
    challenges.value = [
      {
        id: "denied-here",
        outcome: "deny",
        principalUrn: "user:admin-1",
        scope: "chat:read",
        resourceKind: "chat",
        resourceId: "chat-1",
        selector: { resource_kind: "chat", resource_id: "chat-1" },
      },
      {
        id: "denied-elsewhere",
        outcome: "deny",
        principalUrn: "user:admin-1",
        scope: "chat:read",
        resourceKind: "chat",
        resourceId: "chat-2",
        selector: { resource_kind: "chat", resource_id: "chat-2" },
      },
    ];
    const before = Date.now();
    renderWithClient(
      <SelfGrantAccess
        scope="chat:read"
        resourceId="chat-1"
        coverage={{ one: "This session", all: "All sessions" }}
      />,
    );
    openAndFill("Investigate finding");
    fireEvent.click(screen.getByRole("button", { name: "Grant access" }));

    expect(createGrant.mutate).toHaveBeenCalledTimes(1);
    const form =
      createGrant.mutate.mock.calls[0]![0].request.createTemporaryGrantForm;
    expect(form).toMatchObject({
      principalUrn: "user:admin-1",
      scope: "chat:read",
      selector: { resourceKind: "chat", resourceId: "chat-1" },
      reason: "Investigate finding",
      challengeIds: ["denied-here"],
    });
    const lead = form.expiresAt.getTime() - before;
    expect(lead).toBeGreaterThanOrEqual(2 * 60 * 60_000 - 1000);
    expect(lead).toBeLessThanOrEqual(2 * 60 * 60_000 + 1000);
  });

  it("covers every chat when the admin widens the grant", () => {
    challenges.value = [
      {
        id: "denied-here",
        outcome: "deny",
        principalUrn: "user:admin-1",
        scope: "chat:read",
        resourceKind: "chat",
        resourceId: "chat-1",
        selector: { resource_kind: "chat", resource_id: "chat-1" },
      },
      {
        id: "denied-elsewhere",
        outcome: "deny",
        principalUrn: "user:admin-1",
        scope: "chat:read",
        resourceKind: "chat",
        resourceId: "chat-2",
        selector: { resource_kind: "chat", resource_id: "chat-2" },
      },
    ];
    renderWithClient(
      <SelfGrantAccess
        scope="chat:read"
        resourceId="chat-1"
        coverage={{ one: "This session", all: "All sessions" }}
      />,
    );
    openAndFill("Audit");
    fireEvent.click(screen.getByRole("button", { name: "All sessions" }));
    fireEvent.click(screen.getByRole("button", { name: "Grant access" }));

    const form =
      createGrant.mutate.mock.calls[0]![0].request.createTemporaryGrantForm;
    expect(form.selector).toEqual({ resourceKind: "chat", resourceId: "*" });
    // A grant on every chat answers the denial on the other chat too.
    expect(form.challengeIds).toEqual(["denied-here", "denied-elsewhere"]);
  });

  it("runs onGranted once the grant is created", async () => {
    const onGranted = vi.fn();
    createGrant.mutate.mockImplementation(
      (_req: unknown, opts: { onSuccess: () => void }) => opts.onSuccess(),
    );
    renderWithClient(
      <SelfGrantAccess
        scope="chat:read"
        resourceId="chat-1"
        onGranted={() => {
          onGranted();
        }}
      />,
    );
    openAndFill("Investigate");
    expect(screen.getByRole("dialog")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Grant access" }));
    await waitFor(() => expect(onGranted).toHaveBeenCalledTimes(1));
    // The dialog closes once the grant is created.
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("opens the form in a dialog and closes it on Cancel", async () => {
    renderWithClient(<SelfGrantAccess scope="chat:read" resourceId="chat-1" />);
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(
      screen.getByRole("button", { name: /grant myself temporary access/i }),
    );
    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("Grant yourself temporary access");
    expect(dialog.textContent).toContain("chat:read");

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(createGrant.mutate).not.toHaveBeenCalled();
  });

  it("treats an already-active 409 conflict as granted and runs onGranted", async () => {
    const onGranted = vi.fn();
    createGrant.mutate.mockImplementation(
      (_req: unknown, opts: { onError: (error: unknown) => void }) =>
        opts.onError(
          new GramError("the principal already holds this grant temporarily", {
            response: new Response(null, { status: 409 }),
            request: new Request("https://example.test/rpc"),
            body: `{"message":"the principal already holds this grant temporarily"}`,
          }),
        ),
    );
    renderWithClient(
      <SelfGrantAccess
        scope="chat:read"
        resourceId="chat-1"
        onGranted={() => {
          onGranted();
        }}
      />,
    );
    openAndFill("Investigate");
    expect(screen.getByRole("dialog")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Grant access" }));
    await waitFor(() => expect(onGranted).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("keeps the dialog open on a 409 challenge conflict without running onGranted", async () => {
    const onGranted = vi.fn();
    createGrant.mutate.mockImplementation(
      (_req: unknown, opts: { onError: (error: unknown) => void }) =>
        opts.onError(
          new GramError("some challenges were already resolved", {
            response: new Response(null, { status: 409 }),
            request: new Request("https://example.test/rpc"),
            body: `{"message":"some challenges were already resolved"}`,
          }),
        ),
    );
    renderWithClient(
      <SelfGrantAccess
        scope="chat:read"
        resourceId="chat-1"
        onGranted={() => {
          onGranted();
        }}
      />,
    );
    openAndFill("Investigate");
    fireEvent.click(screen.getByRole("button", { name: "Grant access" }));
    await waitFor(() =>
      expect(screen.getByRole("status").textContent).toContain(
        "Pending access denials changed",
      ),
    );
    expect(onGranted).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog")).toBeTruthy();
  });
});
