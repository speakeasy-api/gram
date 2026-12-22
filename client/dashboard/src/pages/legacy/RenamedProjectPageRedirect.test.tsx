import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, expect, it } from "vitest";
import RenamedProjectPageRedirect from "./RenamedProjectPageRedirect";

afterEach(cleanup);

function Destination() {
  const location = useLocation();
  return (
    <div>
      {location.pathname}
      {location.search}
      {location.hash}
    </div>
  );
}

it.each([
  ["/org/projects/p/mcp-sessions", "/org/projects/p/mcp-sign-in"],
  [
    "/org/projects/p/mcp-sessions/usi_1/connections?status=failed#row",
    "/org/projects/p/mcp-sign-in/usi_1/connections?status=failed#row",
  ],
  [
    "/org/projects/p/remote-identity-providers/issuer-1/clients/client-1/overview",
    "/org/projects/p/authorization-servers/issuer-1/clients/client-1/overview",
  ],
  [
    "/org/projects/p/remote-identity-providers?tab=clients",
    "/org/projects/p/authorization-servers?tab=clients",
  ],
  ["/org/projects/p/MCP-Sessions", "/org/projects/p/mcp-sign-in"],
  ["/org/projects/p/mcp%2Dsessions/usi_1", "/org/projects/p/mcp-sign-in/usi_1"],
])("redirects %s", (source, destination) => {
  render(
    <MemoryRouter initialEntries={[source]}>
      <Routes>
        <Route
          path="/:orgSlug/projects/:projectSlug/mcp-sessions/*"
          element={<RenamedProjectPageRedirect />}
        />
        <Route
          path="/:orgSlug/projects/:projectSlug/remote-identity-providers/*"
          element={<RenamedProjectPageRedirect />}
        />
        <Route path="*" element={<Destination />} />
      </Routes>
    </MemoryRouter>,
  );
  expect(screen.getByText(destination)).toBeTruthy();
});
