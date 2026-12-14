import type { RiskPolicy } from "@gram/client/models/components/riskpolicy.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import * as authz from "@/lib/authz.gen";
import { PolicyReadOnlyContext } from "./policy-read-only";
import { accessLibrary, detection } from "./shadow-ai/access-fixtures";
import { ShadowAIPolicyEditor } from "./ShadowAIPolicyEditor";

const mocks = vi.hoisted(() => ({
  mutateCreate: vi.fn<(variables: unknown) => Promise<{ id: string }>>(),
  mutateUpdate: vi.fn<(variables: unknown) => Promise<unknown>>(),
  setDecision: vi.fn<(variables: unknown) => Promise<unknown>>(),
  decisionOptions: undefined as
    | { onError?: (error: Error) => void }
    | undefined,
  step: null as string | null,
  setStep: vi.fn(),
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("nuqs", () => ({
  useQueryState: () => [mocks.step, mocks.setStep],
}));

// The real gate reads grants and the access-request API; a marker is enough
// to show which controls sit behind it.
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((state: { disabled: boolean }) => ReactNode);
  }) => (
    <div data-testid="read-only-gate">
      {typeof children === "function" ? children({ disabled: true }) : children}
    </div>
  ),
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

vi.mock("./use-toggle-policy-enabled", () => ({
  useTogglePolicyEnabled: () => ({ mutate: vi.fn(), isPending: false }),
  togglePolicyEnabledVariables: vi.fn(),
}));

vi.mock("./PolicyCenter", () => ({
  ActionPicker: () => null,
  PolicyAudiencePicker: () => <p>audience picker</p>,
}));

vi.mock("@gram/client/react-query/riskCreatePolicy.js", () => ({
  useRiskCreatePolicyMutation: () => ({
    isPending: false,
    mutateAsync: mocks.mutateCreate,
  }),
}));

vi.mock("@gram/client/react-query/riskPoliciesUpdate.js", () => ({
  useRiskPoliciesUpdateMutation: () => ({
    isPending: false,
    mutateAsync: mocks.mutateUpdate,
  }),
}));

vi.mock("@gram/client/react-query/setAIToolDecision.js", () => ({
  useSetAIToolDecisionMutation: (options?: {
    onError?: (error: Error) => void;
  }) => {
    mocks.decisionOptions = options;
    return { mutateAsync: mocks.setDecision };
  },
}));

vi.mock("@gram/client/react-query/aiScanTargets.js", () => ({
  useAiScanTargets: () => ({
    data: { listVersion: 7, targets: accessLibrary() },
    isPending: false,
    isError: false,
  }),
  invalidateAllAiScanTargets: vi.fn(),
}));

vi.mock("@gram/client/react-query/aiDetections.js", () => ({
  useAiDetections: () => ({
    data: { detections: [detection()] },
    isPending: false,
    isError: false,
  }),
  invalidateAllAiDetections: vi.fn(),
}));

vi.mock("@gram/client/react-query/aiDetectionUsers.js", () => ({
  invalidateAllAiDetectionUsers: vi.fn(),
}));

vi.mock("@gram/client/react-query/riskListPolicies.js", () => ({
  invalidateAllRiskListPolicies: vi.fn(),
}));

vi.mock("@gram/client/react-query/riskPoliciesGet.js", () => ({
  invalidateAllRiskPoliciesGet: vi.fn(),
}));

vi.mock("@gram/client/react-query/shadowMCPInventory.js", () => ({
  invalidateAllShadowMCPInventory: vi.fn(),
}));

function policy(overrides: Partial<RiskPolicy> = {}): RiskPolicy {
  return {
    id: "policy-1",
    projectId: "project-1",
    name: "Shadow AI",
    policyType: "standard",
    sources: ["shadow_mcp"],
    action: "block",
    enabled: true,
    audienceType: "everyone",
    score: 8,
    version: 1,
    createdAt: new Date("2026-09-01T00:00:00Z"),
    updatedAt: new Date("2026-09-01T00:00:00Z"),
    shadowMcpDisposition: "allow_all",
    ...overrides,
  } as RiskPolicy;
}

const DETAIL_PATH = "/org/projects/project/risk-policies/policy-new";

function LocationDisplay() {
  const location = useLocation();
  return <output data-testid="location">{location.pathname}</output>;
}

const currentPath = () => screen.getByTestId("location").textContent;

function renderEditor(
  target: RiskPolicy | null,
  readOnly: boolean | "support" = false,
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <PolicyReadOnlyContext.Provider
            value={
              readOnly === "support"
                ? "support"
                : readOnly
                  ? authz.org("org-1").admin()
                  : null
            }
          >
            <ShadowAIPolicyEditor policy={target} />
          </PolicyReadOnlyContext.Provider>
        </TooltipProvider>
      </QueryClientProvider>
      <LocationDisplay />
    </MemoryRouter>,
  );
}

const cursorControl = () =>
  screen.getByRole("group", { name: "Access decision for Cursor" });

describe("ShadowAIPolicyEditor", () => {
  beforeEach(() => {
    mocks.mutateCreate.mockResolvedValue({ id: "policy-new" });
    mocks.mutateUpdate.mockResolvedValue({});
    mocks.setDecision.mockResolvedValue({});
  });

  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
    mocks.step = null;
  });

  it("walks Access, Scope and Review over the whole target library", () => {
    renderEditor(null);

    for (const title of ["Access", "Scope", "Review"]) {
      expect(screen.getAllByText(title).length).toBeGreaterThan(0);
    }
    expect(screen.getByText("Cursor")).toBeTruthy();
    expect(screen.getByText("Acme Tool")).toBeTruthy();
    expect(screen.getByText("Not seen yet")).toBeTruthy();
  });

  it("creates the policy, then applies the changed decisions", async () => {
    renderEditor(null);

    fireEvent.click(within(cursorControl()).getByText("Deny"));
    fireEvent.click(screen.getByText("Create policy"));

    await waitFor(() => expect(currentPath()).toBe(DETAIL_PATH));
    expect(mocks.mutateCreate).toHaveBeenCalledTimes(1);
    const created = mocks.mutateCreate.mock.calls[0]?.[0] as
      | { request: { createRiskPolicyRequestBody: unknown } }
      | undefined;
    expect(created?.request.createRiskPolicyRequestBody).toEqual(
      expect.objectContaining({
        name: "Shadow AI",
        enabled: true,
        sources: ["shadow_mcp"],
        action: "block",
        audienceType: "everyone",
        audiencePrincipalUrns: [],
        autoName: false,
        shadowMcpDisposition: "allow_all",
      }),
    );
    expect(mocks.setDecision).toHaveBeenCalledTimes(1);
    expect(mocks.setDecision).toHaveBeenCalledWith({
      request: {
        setAIToolDecisionRequestBody: {
          targetId: "cursor",
          decision: "blocked",
          rationale: undefined,
        },
      },
    });
    expect(mocks.setDecision.mock.invocationCallOrder[0]).toBeGreaterThan(
      mocks.mutateCreate.mock.invocationCallOrder[0] ?? 0,
    );
  });

  it("locks the draft and holds the decisions until the policy write resolves", async () => {
    let resolveCreate: (value: { id: string }) => void = () => {};
    mocks.mutateCreate.mockImplementation(
      () =>
        new Promise<{ id: string }>((resolve) => {
          resolveCreate = resolve;
        }),
    );
    renderEditor(null);

    fireEvent.click(within(cursorControl()).getByText("Deny"));
    fireEvent.click(screen.getByText("Create policy"));

    await waitFor(() => expect(mocks.mutateCreate).toHaveBeenCalledTimes(1));
    expect(mocks.setDecision).not.toHaveBeenCalled();
    expect(
      within(cursorControl()).getByText("Deny").hasAttribute("disabled"),
    ).toBe(true);

    resolveCreate({ id: "policy-new" });

    await waitFor(() => expect(mocks.setDecision).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(currentPath()).toBe(DETAIL_PATH));
  });

  const httpError = (status: number) =>
    new GramError("failed", {
      response: new Response("", { status }),
      request: new Request("http://localhost/rpc"),
      body: "",
    });

  it.each([
    [
      "an unavailable catalog",
      httpError(503),
      "Shadow AI policy created, but the decision for Cursor could not be saved. It keeps the decision it had before. Try again in a few minutes.",
    ],
    [
      "a rate-limited request",
      httpError(429),
      "Shadow AI policy created, but the decision for Cursor could not be saved. It keeps the decision it had before. Try again in a few minutes.",
    ],
    [
      "a refused request",
      httpError(400),
      "Shadow AI policy created, but the decision for Cursor could not be saved. It keeps the decision it had before.",
    ],
    [
      "an unknown outcome",
      new Error("network down"),
      "Shadow AI policy created, but Speakeasy could not confirm whether the decision for Cursor was saved. Refresh the page to see the current decision.",
    ],
  ])(
    "names the target and says what happened for %s",
    async (_case, error, message) => {
      mocks.setDecision.mockRejectedValue(error);
      renderEditor(null);

      fireEvent.click(within(cursorControl()).getByText("Deny"));
      fireEvent.click(screen.getByText("Create policy"));

      await waitFor(() => expect(currentPath()).toBe(DETAIL_PATH));
      expect(vi.mocked(toast.error)).toHaveBeenCalledWith(message);
      expect(vi.mocked(toast.success)).not.toHaveBeenCalled();
    },
  );

  it("replaces the generic error toast for a failed decision", () => {
    renderEditor(null);

    mocks.decisionOptions?.onError?.(new Error("boom"));

    expect(mocks.decisionOptions?.onError).toBeTypeOf("function");
    expect(vi.mocked(toast.error)).not.toHaveBeenCalled();
  });

  it("writes nothing until the policy is created", () => {
    renderEditor(null);

    fireEvent.click(within(cursorControl()).getByText("Deny"));

    expect(mocks.setDecision).not.toHaveBeenCalled();
    expect(mocks.mutateCreate).not.toHaveBeenCalled();
  });

  it("writes nothing for a decision withdrawn before Create", async () => {
    renderEditor(null);

    fireEvent.click(within(cursorControl()).getByText("Deny"));
    fireEvent.click(within(cursorControl()).getByText("Deny"));
    fireEvent.click(screen.getByText("Create policy"));

    await waitFor(() => expect(currentPath()).toBe(DETAIL_PATH));
    expect(mocks.setDecision).not.toHaveBeenCalled();
  });

  it("saves an existing policy before applying its changed decisions", async () => {
    renderEditor(policy());

    fireEvent.click(within(cursorControl()).getByText("Approve"));
    fireEvent.click(screen.getByText("Save changes"));

    await waitFor(() => expect(mocks.setDecision).toHaveBeenCalledTimes(1));
    expect(mocks.mutateUpdate).toHaveBeenCalledTimes(1);
    expect(mocks.setDecision.mock.invocationCallOrder[0]).toBeGreaterThan(
      mocks.mutateUpdate.mock.invocationCallOrder[0] ?? 0,
    );
    expect(currentPath()).toBe("/");
  });

  it("scopes the audience to MCP enforcement and names the refusal message", () => {
    mocks.step = "scope";
    renderEditor(null);

    expect(screen.getByText("audience picker")).toBeTruthy();
    expect(
      screen.getByText(/Audience applies to MCP server enforcement/),
    ).toBeTruthy();
    expect(
      screen.getByText("Message shown when a server is refused"),
    ).toBeTruthy();
    expect(screen.getByText(/Harness refusals at sign-in/)).toBeTruthy();
    expect(screen.queryByText("Deny the request")).toBeNull();
    expect(screen.getByText("Severity")).toBeTruthy();
  });

  it("counts the drafted decisions on the review step", () => {
    mocks.step = "review";
    renderEditor(policy({ shadowMcpDisposition: "block_all" }));

    expect(
      screen.getByText("0 approved · 0 denied · 2 unreviewed"),
    ).toBeTruthy();
    expect(screen.getByText("1 inventory only")).toBeTruthy();
    expect(screen.getByText("MCP servers blocked until allowed")).toBeTruthy();
  });

  it("lets a read-only viewer step through the policy without editing it", () => {
    renderEditor(policy(), true);

    // happy-dom does not apply a disabled fieldset to its controls, so check
    // the fieldset itself; browsers disable every control inside it.

    expect(
      within(cursorControl()).getByText("Deny").closest("fieldset")?.disabled,
    ).toBe(true);
    expect(screen.queryByTestId("read-only-gate")).not.toBeNull();
    expect(
      within(screen.getByTestId("read-only-gate")).getByRole("switch"),
    ).toBeTruthy();

    const continueButton = screen.getByRole("button", { name: "Continue" });
    expect(continueButton.matches(":disabled")).toBe(false);
    fireEvent.click(continueButton);
    expect(mocks.setStep).toHaveBeenLastCalledWith("scope");

    fireEvent.click(screen.getByRole("button", { name: /Review/ }));
    expect(mocks.setStep).toHaveBeenLastCalledWith("review");
  });

  it("disables the policy switch for support without rechecking org-admin grants", () => {
    renderEditor(policy(), "support");

    const policySwitch = screen.getByRole("switch", { name: /policy/i });
    expect(policySwitch.matches(":disabled")).toBe(true);
    expect(screen.queryByTestId("read-only-gate")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Continue" }).matches(":disabled"),
    ).toBe(false);
  });

  it("leaves the editor editable without a read-only check", () => {
    renderEditor(policy());

    expect(
      within(cursorControl()).getByText("Deny").closest("fieldset")?.disabled,
    ).toBe(false);
    expect(screen.queryByTestId("read-only-gate")).toBeNull();
  });
});
