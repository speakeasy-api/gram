import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import RequestAccess from "./RequestAccess";

const { mutateAsync, useFeatureFlag } = vi.hoisted(() => ({
  mutateAsync: vi.fn(),
  useFeatureFlag: vi.fn(),
}));

vi.mock("@gram/client/react-query/requestAccess.js", () => ({
  useRequestAccessMutation: () => ({ mutateAsync, isPending: false }),
}));
vi.mock("@/hooks/useFeatureFlag", () => ({ useFeatureFlag }));
vi.mock("@/hooks/useScopeCatalogue", () => ({
  useScopeCatalogue: () => ({ catalogue: new Map() }),
}));

afterEach(cleanup);

it.each([
  {
    result: { request: { id: "request-1" }, sentToCount: 0 },
    confirmation: "Request recorded",
  },
  {
    result: { request: { id: "request-1" }, sentToCount: 1 },
    confirmation: "Request sent successfully",
  },
  {
    result: { sentToCount: 0 },
    confirmation: /No organization administrator could be notified/,
  },
])(
  "shows $confirmation for the request outcome",
  async ({ result, confirmation }) => {
    useFeatureFlag.mockReturnValue({
      status: result.request ? "enabled" : "disabled",
    });
    mutateAsync.mockResolvedValueOnce(result);
    render(
      <MemoryRouter initialEntries={["/request-access?scope=mcp:connect"]}>
        <RequestAccess />
      </MemoryRouter>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Send request" }));

    expect(await screen.findByText(confirmation)).toBeTruthy();
    const notified = screen.queryByText(/administrators have been notified/);
    if (result.sentToCount > 0) {
      expect(notified).toBeTruthy();
    } else {
      expect(notified).toBeNull();
    }
  },
);
