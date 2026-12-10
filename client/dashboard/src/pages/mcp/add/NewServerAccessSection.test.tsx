import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NewServerAccessSection } from "./NewServerAccessSection";
import type { NewServerAccess } from "./useNewServerAccess";

// moonshine's bundle imports lucide-react/dynamicIconImports which can't be
// resolved in the test environment.
vi.mock("@/components/ui/Icon", () => ({
  Icon: ({ name }: { name: string }) => <span>{name}</span>,
}));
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
    creatorKey: "user:creator",
    everyServerRules: [],
    everyServerAgents: [],
    agentPicker: { blockedReason: () => undefined, alreadyReaches: [] },
    agentsOffered: true,
    picked: { use: [], view: [], manage: [] },
    setPicked: () => {},
    nobodyCanConnect: true,
    canShare: false,
    validation: { ok: true },
    applyTo: vi.fn(),
    ...overrides,
  };
}

afterEach(cleanup);

describe("NewServerAccessSection", () => {
  it("puts the creator under manage only and warns that nobody can connect", () => {
    render(<NewServerAccessSection access={access()} serverName="Docs" />);
    expect(screen.getAllByText("creator@example.com (you)")).toHaveLength(1);
    expect(screen.getByText("Nobody can connect to it yet")).toBeTruthy();
    expect(
      screen.getByText(/Only an org admin can share a server/),
    ).toBeTruthy();
  });

  it("drops the warning once the creator picks themselves to use it", () => {
    render(
      <NewServerAccessSection
        access={access({
          picked: { use: ["user:creator"], view: [], manage: [] },
          creatorConnects: true,
          nobodyCanConnect: false,
        })}
        serverName="Docs"
      />,
    );
    expect(screen.getAllByText("creator@example.com (you)")).toHaveLength(2);
    expect(screen.queryByText("Nobody can connect to it yet")).toBeNull();
  });

  it("lists a rule on every server below the boxes", () => {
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
    expect(screen.getByText("Already has access")).toBeTruthy();
    expect(screen.getByText("Engineering")).toBeTruthy();
    expect(screen.queryByText("Nobody can connect to it yet")).toBeNull();
  });

  it("names agents set up for every server in one line, not as rows", () => {
    const agent = (name: string) => ({
      key: `agent:${name}`,
      name,
      kind: "agent",
      level: "Use" as const,
    });
    render(
      <NewServerAccessSection
        access={access({
          everyServerAgents: [
            "Assistant",
            "Bookkeeper",
            "Claweasy",
            "Sniffer",
          ].map(agent),
        })}
        serverName="Docs"
      />,
    );
    expect(
      screen.getByText("Assistant, Bookkeeper, Claweasy and 1 more"),
    ).toBeTruthy();
    expect(
      screen.getByText(/only where each one's owner can connect/),
    ).toBeTruthy();
    expect(screen.queryByText("Use")).toBeNull();
  });

  it("does not suggest picking yourself when a block covers connecting", () => {
    render(
      <NewServerAccessSection
        access={access({ blocked: { manage: false, connect: true } })}
        serverName="Docs"
      />,
    );
    expect(screen.getByText(/Ask an admin to share it/)).toBeTruthy();
    expect(screen.queryByText(/Pick yourself under/)).toBeNull();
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
    expect(screen.queryByText("Who can use it?")).toBeNull();
  });

  it("gives admins a use, view and manage box", () => {
    render(
      <NewServerAccessSection
        access={access({ canShare: true })}
        serverName="Docs"
      />,
    );
    expect(screen.getByText("Who can use it?")).toBeTruthy();
    expect(screen.getByText("Who can view it?")).toBeTruthy();
    expect(screen.getByText("Who can manage it?")).toBeTruthy();
    expect(screen.getByText(/Prefer roles/)).toBeTruthy();
  });

  it("gives others no view box", () => {
    render(<NewServerAccessSection access={access()} serverName="Docs" />);
    expect(screen.queryByText("Who can view it?")).toBeNull();
  });
});
