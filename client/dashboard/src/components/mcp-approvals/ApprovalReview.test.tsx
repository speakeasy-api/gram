import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApprovalReview, RefreshEvidenceButton } from "./ApprovalReview";

const mocks = vi.hoisted(() => ({
  detail: undefined as unknown,
  support: false,
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-id", slug: "test-project" }),
  useSession: () => ({
    organizationOverride: mocks.support ? "org-id" : undefined,
  }),
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
    disallowSupport,
  }: {
    children: ReactNode;
    disallowSupport?: boolean;
  }) => (disallowSupport && mocks.support ? null : <>{children}</>),
}));

vi.mock("@/components/identity-link", () => ({
  IdentityLink: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

vi.mock("@/lib/dates", () => ({
  HumanizeDateTime: () => <>14 Aug</>,
}));

// The evidence panel has its own tests; this file is about who asked.
vi.mock("@/components/mcp-approvals/EvidencePanel", () => ({
  EvidenceGroup: ({
    children,
    note,
  }: {
    children: ReactNode;
    note?: ReactNode;
  }) => (
    <>
      {note}
      {children}
    </>
  ),
  EvidencePanel: () => <div>Evidence groups</div>,
  StatusBadge: ({ status }: { status: string }) => <span>{status}</span>,
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({}),
}));

vi.mock("@gram/client/react-query/getMcpApprovalRequest.js", () => ({
  invalidateGetMcpApprovalRequest: vi.fn(),
  useGetMcpApprovalRequest: () => ({
    data: mocks.detail,
    error: null,
    refetch: vi.fn(),
  }),
}));

vi.mock("@gram/client/react-query/listMcpApprovalRequests.js", () => ({
  invalidateAllListMcpApprovalRequests: vi.fn(),
}));

vi.mock("@gram/client/react-query/refreshMcpApprovalEvidence.js", () => ({
  useRefreshMcpApprovalEvidenceMutation: () => ({
    isPending: false,
    mutateAsync: vi.fn(),
  }),
}));

vi.mock("@gram/client/react-query/startMcpResearch.js", () => ({
  useStartMcpResearchMutation: () => ({ isPending: false, mutate: vi.fn() }),
}));

const createdAt = new Date("2026-08-14T10:00:00Z");

function detail({
  status,
  requesters = [],
  decisions = [],
  versionPinned = true,
}: {
  status: string;
  requesters?: unknown[];
  decisions?: unknown[];
  versionPinned?: boolean;
}) {
  return {
    request: {
      id: "request-id",
      status,
      createdAt,
      versionPinned,
    },
    requesters,
    decisions,
    researchReports: [],
  };
}

const denial = {
  id: "decision-id",
  decision: "denied",
  decidedAt: createdAt,
  rationale: "Not needed here.",
};

describe("ApprovalReview requesters", () => {
  beforeEach(() => {
    mocks.detail = undefined;
  });

  afterEach(() => {
    cleanup();
  });

  it("says no one asked when an admin decided a review nobody requested", () => {
    mocks.detail = detail({ status: "denied", decisions: [denial] });

    render(<ApprovalReview requestId="request-id" />);

    expect(
      screen.getByText(
        "No one has asked for it. An admin decided without a request.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/identifiable user/)).toBeNull();
    // Nobody raised it, so the header must not date a request.
    expect(screen.queryByText(/raised/)).toBeNull();
    expect(screen.getByText('"Not needed here."')).toBeTruthy();
  });

  it("says no one asked when a review without requesters has no decision", () => {
    mocks.detail = detail({ status: "requested" });

    render(<ApprovalReview requestId="request-id" />);

    expect(screen.getByText("No one has asked for it.")).toBeTruthy();
    expect(screen.queryByText(/raised/)).toBeNull();
  });

  it("lists who asked and when the request was raised", () => {
    mocks.detail = detail({
      status: "requested",
      requesters: [
        {
          userId: "user-id",
          userEmail: "person@example.com",
          note: "Needed for the release.",
          requestedAt: createdAt,
        },
      ],
    });

    render(<ApprovalReview requestId="request-id" />);

    expect(screen.getByText("person@example.com")).toBeTruthy();
    expect(screen.getByText('"Needed for the release."')).toBeTruthy();
    expect(screen.getByText(/raised/)).toBeTruthy();
    expect(screen.queryByText(/No one has asked for it/)).toBeNull();
  });
});

describe("ApprovalReview collapsed evidence", () => {
  beforeEach(() => {
    mocks.detail = undefined;
  });

  afterEach(() => {
    cleanup();
  });

  it("keeps the evidence inline by default, as the review sheet shows it", () => {
    mocks.detail = detail({ status: "denied", decisions: [denial] });

    render(<ApprovalReview requestId="request-id" />);

    expect(screen.getByText("Evidence groups")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Evidence/ })).toBeNull();
  });

  it("folds decided evidence behind a disclosure with its action on the row", () => {
    mocks.detail = detail({ status: "denied", decisions: [denial] });

    render(
      <ApprovalReview
        requestId="request-id"
        title="Access review"
        collapseEvidence
        evidenceAction={<button type="button">Refresh evidence</button>}
      />,
    );

    expect(screen.queryByText("Evidence groups")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Refresh evidence" }),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Evidence/ }));

    expect(screen.getByText("Evidence groups")).toBeTruthy();
  });

  it("keeps the evidence closed even while a decision is awaited", () => {
    mocks.detail = detail({ status: "requested" });

    render(
      <ApprovalReview
        requestId="request-id"
        title="Access review"
        collapseEvidence
      />,
    );

    expect(screen.queryByText("Evidence groups")).toBeNull();
  });

  it("keeps the unpinned-version caveat visible with the evidence closed", () => {
    mocks.detail = detail({ status: "denied", versionPinned: false });

    render(
      <ApprovalReview
        requestId="request-id"
        title="Access review"
        collapseEvidence
      />,
    );

    expect(
      screen.getAllByText(/No version is pinned, so what runs may differ\./),
    ).toHaveLength(1);
  });

  it("keeps the evidence action while the review is still loading", () => {
    mocks.detail = undefined;

    render(
      <ApprovalReview
        requestId="request-id"
        title="Access review"
        collapseEvidence
        evidenceAction={<button type="button">Refresh evidence</button>}
      />,
    );

    expect(
      screen.getByRole("button", { name: "Refresh evidence" }),
    ).toBeTruthy();
  });
});

describe("ApprovalReview mutation controls", () => {
  afterEach(() => {
    cleanup();
    mocks.support = false;
  });

  it.each([false, true])(
    "keeps evidence readable with support mode %s",
    (support) => {
      mocks.support = support;
      mocks.detail = detail({ status: "pending" });

      render(
        <>
          <ApprovalReview requestId="request-id" />
          <RefreshEvidenceButton
            requestId="request-id"
            projectSlug="test-project"
            ready
          />
        </>,
      );

      expect(screen.getByText("Evidence groups")).toBeTruthy();
      expect(
        Boolean(screen.queryByRole("button", { name: "Refresh evidence" })),
      ).toBe(!support);
      expect(Boolean(screen.queryByRole("button", { name: /research/i }))).toBe(
        !support,
      );
    },
  );
});
