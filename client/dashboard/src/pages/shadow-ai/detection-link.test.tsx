import { render, screen } from "@testing-library/react";
import { Link, MemoryRouter, Route, Routes, useParams } from "react-router";
import { describe, expect, it, vi } from "vitest";
import userEvent from "@testing-library/user-event";
import { useRoutes } from "@/routes";
import { detectionHref } from "./detection-link";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));

function Inventory() {
  const routes = useRoutes();
  return (
    <Link
      to={detectionHref(routes, {
        category: "assistant",
        targetId: "acme/agent_1",
      })}
    >
      Agent One
    </Link>
  );
}
function Detail() {
  return <div data-testid="target">{useParams().targetId}</div>;
}
describe("detectionHref", () => {
  it("encodes a valid slash-containing ID and delivers the decoded original to detail", async () => {
    render(
      <MemoryRouter>
        <Routes>
          <Route path="/" element={<Inventory />} />
          <Route
            path="/org/projects/project/shadow-ai/assistants/:targetId"
            element={<Detail />}
          />
        </Routes>
      </MemoryRouter>,
    );
    expect(
      screen.getByRole("link", { name: "Agent One" }).getAttribute("href"),
    ).toBe("/org/projects/project/shadow-ai/assistants/acme%2Fagent_1");
    await userEvent.click(screen.getByRole("link", { name: "Agent One" }));
    expect(screen.getByTestId("target").textContent).toBe("acme/agent_1");
  });
});
