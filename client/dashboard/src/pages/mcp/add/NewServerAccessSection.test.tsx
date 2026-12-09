import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NewServerAccessSection } from "./NewServerAccessSection";
import type { NewServerAccess } from "./useNewServerAccess";

vi.mock("@/contexts/Auth", () => ({
  useUser: () => ({ id: "creator", email: "creator@example.com" }),
}));
vi.mock("@gram/client/react-query/audienceOptions.js", () => ({
  useAudienceOptions: () => ({ data: { options: [] } }),
}));

function access(overrides: Partial<NewServerAccess> = {}): NewServerAccess {
  return {
    status: "ready",
    blocked: { manage: false, connect: false },
    creatorConnects: false,
    setCreatorConnects: () => {},
    everyServerRules: [],
    added: [],
    nobodyCanConnect: true,
    canShare: false,
    add: () => {},
    setLevel: () => {},
    remove: () => {},
    validation: { ok: true },
    applyTo: vi.fn(),
    ...overrides,
  };
}

afterEach(cleanup);

describe("NewServerAccessSection", () => {
  it("gives the creator Manage only and warns that nobody can connect", () => {
    render(<NewServerAccessSection access={access()} serverName="Docs" />);
    expect(screen.getByText("Manage")).toBeTruthy();
    expect(screen.getByText("Nobody can connect to it yet")).toBeTruthy();
    expect(
      screen.getByText(/Only an org admin can share a server/),
    ).toBeTruthy();
  });

  it("drops the warning once the creator uses it", () => {
    render(
      <NewServerAccessSection
        access={access({ creatorConnects: true, nobodyCanConnect: false })}
        serverName="Docs"
      />,
    );
    expect(screen.getByText("Manage and use")).toBeTruthy();
    expect(screen.queryByText("Nobody can connect to it yet")).toBeNull();
  });

  it("drops the warning when a rule on every server gives Use", () => {
    render(
      <NewServerAccessSection
        access={access({
          everyServerRules: [
            {
              key: "role:eng",
              name: "Engineering",
              kind: "role",
              level: "Use",
            },
          ],
          nobodyCanConnect: false,
        })}
        serverName="Docs"
      />,
    );
    expect(screen.getByText("Engineering")).toBeTruthy();
    expect(screen.queryByText("Nobody can connect to it yet")).toBeNull();
  });

  it("holds the Use box when a block covers connecting", () => {
    render(
      <NewServerAccessSection
        access={access({ blocked: { manage: false, connect: true } })}
        serverName="Docs"
      />,
    );
    expect(
      screen
        .getByRole("checkbox", { name: "Let me use it too" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(screen.queryByText(/Tick Let me use it too/)).toBeNull();
  });

  it("says the server can't be created when a block covers managing", () => {
    render(
      <NewServerAccessSection
        access={access({
          blocked: { manage: true, connect: false },
          validation: { ok: false },
        })}
        serverName="Docs"
      />,
    );
    expect(screen.getByText("You can't create it")).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("offers admins a way to add people or roles", () => {
    render(
      <NewServerAccessSection
        access={access({ canShare: true })}
        serverName="Docs"
      />,
    );
    expect(
      screen.getByRole("button", { name: "Add people or roles" }),
    ).toBeTruthy();
  });
});
