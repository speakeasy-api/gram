import type { AccessMember } from "@gram/client/models/components/accessmember.js";
import type { RiskPolicyApproval } from "@gram/client/models/components/riskpolicyapproval.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { unrecognized } from "@gram/client/types/unrecognized.js";
import {
  approvalRequester,
  approvalStatusBadge,
  requesterLabel,
} from "./approval-labels";
import { ToolApprovalSheet } from "./ToolApprovalSheet";

const mocks = vi.hoisted(() => ({
  mutate: vi.fn(),
}));

vi.mock("@/contexts/Sdk", () => ({
  useProjectSlugForRequests: () => "payments",
}));

vi.mock("@gram/client/react-query/riskDecideApproval.js", () => ({
  useRiskDecideApprovalMutation: () => ({
    isPending: false,
    mutate: mocks.mutate,
  }),
}));

vi.mock("@gram/client/react-query/riskListApprovals.js", () => ({
  invalidateAllRiskListApprovals: vi.fn(),
}));

vi.mock("@gram/client/react-query/riskGetApproval.js", () => ({
  invalidateAllRiskGetApproval: vi.fn(),
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({}),
}));

vi.mock("sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));

function approval(
  overrides: Partial<RiskPolicyApproval> = {},
): RiskPolicyApproval {
  return {
    id: "00000000-0000-0000-0000-000000000001",
    policyId: "00000000-0000-0000-0000-000000000002",
    policyName: "Approve Slack posts",
    policyVersion: 1,
    status: "pending",
    requesterUrn: "agent:3f6c0d2e-0000-4000-8000-000000000003",
    surface: "hosted_mcp",
    toolName: "slack__post_message",
    argumentsPreview: { channel: "C1", text: "Deploy finished" },
    reason: "Tell the team the deploy finished.",
    canDecide: true,
    contentWithheld: false,
    createdAt: new Date("2026-10-19T10:00:00Z"),
    updatedAt: new Date("2026-10-19T10:00:00Z"),
    ...overrides,
  };
}

afterEach(() => {
  cleanup();
  mocks.mutate.mockReset();
});

describe("ToolApprovalSheet", () => {
  it("shows the arguments and reason and approves with the note", () => {
    render(
      <ToolApprovalSheet
        approval={approval({
          serverName: "Slack",
          requesterName: "Release Bot",
        })}
        members={[]}
        onOpenChange={vi.fn<(open: boolean) => void>()}
      />,
    );

    expect(screen.getByText("slack__post_message")).toBeTruthy();
    expect(screen.getByText("Tell the team the deploy finished.")).toBeTruthy();
    expect(screen.getByText("Slack")).toBeTruthy();
    expect(screen.getByText("Release Bot")).toBeTruthy();
    // Each argument is its own row, with the value as plain text.
    expect(screen.getByText("channel")).toBeTruthy();
    expect(screen.getByText("C1")).toBeTruthy();
    expect(screen.getByText("Deploy finished")).toBeTruthy();

    fireEvent.change(screen.getByPlaceholderText("Optional"), {
      target: { value: "Go ahead." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Approve once" }));

    expect(mocks.mutate).toHaveBeenCalledWith({
      request: {
        gramProject: "payments",
        riskPolicyApprovalDecisionRequestBody: {
          id: "00000000-0000-0000-0000-000000000001",
          decision: "approve",
          note: "Go ahead.",
        },
      },
    });
  });

  it("drops a draft note when the sheet closes", () => {
    const onOpenChange = vi.fn<(open: boolean) => void>();
    const { rerender } = render(
      <ToolApprovalSheet
        approval={approval()}
        members={[]}
        onOpenChange={onOpenChange}
      />,
    );

    fireEvent.change(screen.getByLabelText("Note for the agent"), {
      target: { value: "Not this one." },
    });
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(onOpenChange).toHaveBeenCalledWith(false);

    rerender(
      <ToolApprovalSheet
        approval={null}
        members={[]}
        onOpenChange={onOpenChange}
      />,
    );
    rerender(
      <ToolApprovalSheet
        approval={approval({ id: "00000000-0000-0000-0000-000000000007" })}
        members={[]}
        onOpenChange={onOpenChange}
      />,
    );

    expect(
      (screen.getByLabelText("Note for the agent") as HTMLTextAreaElement)
        .value,
    ).toBe("");
  });

  it("hides the decision buttons from people who cannot decide", () => {
    render(
      <ToolApprovalSheet
        approval={approval({ canDecide: false })}
        members={[]}
        onOpenChange={vi.fn<(open: boolean) => void>()}
      />,
    );

    expect(screen.queryByRole("button", { name: "Approve once" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Deny" })).toBeNull();
  });

  it("says why a pending request cannot be decided", () => {
    render(
      <ToolApprovalSheet
        approval={approval({
          canDecide: false,
          cannotDecideReason: "own_request",
        })}
        members={[]}
        onOpenChange={vi.fn<(open: boolean) => void>()}
      />,
    );

    expect(
      screen.getByText(
        "You asked for this call, so another approver must decide it.",
      ),
    ).toBeTruthy();
  });

  it("says when the arguments and reason are withheld", () => {
    render(
      <ToolApprovalSheet
        approval={approval({
          argumentsPreview: {},
          reason: undefined,
          canDecide: false,
          contentWithheld: true,
        })}
        members={[]}
        onOpenChange={vi.fn<(open: boolean) => void>()}
      />,
    );

    expect(screen.getByText("Withheld in this session.")).toBeTruthy();
    expect(
      screen.getByText("The call's arguments are withheld in this session."),
    ).toBeTruthy();
    expect(screen.queryByText("This call has no arguments.")).toBeNull();
    expect(
      screen.queryByText("The agent has not requested approval yet."),
    ).toBeNull();
  });
});

describe("approvalRequester", () => {
  it("names an agent with the person who owns it", () => {
    const owner: AccessMember = {
      id: "u1",
      principalUrn: "user:u1",
      name: "Maya Chen",
      email: "maya@example.com",
      roleIds: [],
      directoryRoleIds: [],
      joinedAt: new Date("2026-10-01T00:00:00Z"),
    };
    expect(
      approvalRequester(
        approval({
          requesterName: "Release Bot",
          requesterOwnerUrn: "user:u1",
        }),
        [owner],
      ),
    ).toEqual({ name: "Release Bot", owner: "Maya Chen" });
  });

  it("falls back to the short id when the agent is gone", () => {
    expect(approvalRequester(approval(), [])).toEqual({
      name: "Agent 3f6c0d2e",
      owner: null,
    });
  });
});

describe("requesterLabel", () => {
  it("names agents by a short id and falls back to the URN", () => {
    expect(
      requesterLabel("agent:3f6c0d2e-0000-4000-8000-000000000003", []),
    ).toBe("Agent 3f6c0d2e");
    expect(requesterLabel("user:someone", [])).toBe("user:someone");
  });
});

describe("approvalStatusBadge", () => {
  it("reads a status the dashboard does not know yet as Unknown", () => {
    expect(approvalStatusBadge("consumed")).toEqual({
      label: "Used",
      variant: "success",
    });
    expect(approvalStatusBadge(unrecognized("paused"))).toEqual({
      label: "Unknown",
      variant: "neutral",
    });
  });
});
