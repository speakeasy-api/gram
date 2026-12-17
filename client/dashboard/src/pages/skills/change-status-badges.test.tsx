import { TooltipProvider } from "@/components/ui/Tooltip";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { ChangeStatusBadge, StaleBadge } from "./change-status-badges";

afterEach(cleanup);

describe("change status badges", () => {
  it("shows the stored status as it is recorded", () => {
    render(
      <>
        <ChangeStatusBadge status="open" />
        <ChangeStatusBadge status="merged" />
        <ChangeStatusBadge status="closed" />
      </>,
    );
    expect(screen.getByText("Open")).toBeTruthy();
    expect(screen.getByText("Merged")).toBeTruthy();
    expect(screen.getByText("Closed")).toBeTruthy();
  });

  it("still shows a status it does not know", () => {
    render(<ChangeStatusBadge status="superseded" />);
    expect(screen.getByText("Superseded")).toBeTruthy();
  });

  it("names an out of date change request stale", () => {
    render(
      <TooltipProvider>
        <StaleBadge />
      </TooltipProvider>,
    );
    expect(screen.getByText("Stale")).toBeTruthy();
    expect(screen.queryByText(/out of date/i)).toBeNull();
  });
});
