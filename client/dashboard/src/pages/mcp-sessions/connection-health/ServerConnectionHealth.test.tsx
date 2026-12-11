import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, useLocation, useSearchParams } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { serviceDefinition } from "./format";
import { ServerConnectionHealth } from "./ServerConnectionHealth";

const state = vi.hoisted(() => ({
  problems: [] as Record<string, unknown>[],
  problemsError: false,
  loggingEnabled: true,
  logsProps: [] as Record<string, unknown>[],
  peopleHidden: undefined as boolean | undefined,
}));

vi.mock("./api", async (original) => ({
  ...(await original<object>()),
  useSuspectedProblems: () => ({
    data: {
      problems: state.problems,
      problemsTotal: state.problems.length,
      loggingEnabled: state.loggingEnabled,
      viewerScope: "all",
      peopleHidden: state.peopleHidden,
    },
    isPending: false,
    isError: state.problemsError,
  }),
}));

vi.mock("./ConnectionLogsView", () => ({
  ConnectionLogsView: (props: Record<string, unknown>) => {
    state.logsProps.push(props);
    return <div data-testid="logs" />;
  },
}));

vi.mock("./ProblemDetailSheet", () => ({ ProblemDetailSheet: () => null }));
vi.mock("./AskAiButton", () => ({ AskAiButton: () => null }));

function problem(id: string, part: string) {
  return {
    id,
    part,
    headline: `Problem ${id}`,
    fact: "",
    since: "2026-11-20T10:00:00Z",
    lastFailedAt: "2026-11-20T11:00:00Z",
    peopleCount: 2,
    scope: { kind: "server", id: "srv_1", name: "Linear" },
    rule: "same_server",
    filters: { from: "2026-11-20T09:45:00Z" },
  };
}

function Search() {
  return <output data-testid="search">{useLocation().search}</output>;
}

function renderTab(
  url = "/",
  props: Partial<Parameters<typeof ServerConnectionHealth>[0]> = {},
) {
  render(
    <MemoryRouter initialEntries={[url]}>
      <ServerConnectionHealth
        providerId="provider_1"
        serverId="srv_1"
        sessions={<div data-testid="sessions" />}
        {...props}
      />
      <Search />
    </MemoryRouter>,
  );
}

const search = () =>
  new URLSearchParams(screen.getByTestId("search").textContent ?? "");

describe("ServerConnectionHealth", () => {
  afterEach(() => {
    cleanup();
    state.problems = [];
    state.problemsError = false;
    state.loggingEnabled = true;
    state.logsProps = [];
    state.peopleHidden = undefined;
  });

  it("scopes the logs to the server with no link to the provider", () => {
    renderTab();
    expect(screen.getByTestId("logs")).toBeTruthy();
    expect(state.logsProps.at(-1)).toEqual({
      providerId: "provider_1",
      serverId: "srv_1",
      serverNoun: "server",
      peopleNoticeAbove: false,
    });
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByText(/Provider:/)).toBeNull();
  });

  it("shows Active Sessions when asked", () => {
    renderTab("/?view=sessions");
    expect(screen.getByTestId("sessions")).toBeTruthy();
    expect(screen.queryByTestId("logs")).toBeNull();
  });

  it("opens Active Sessions for a registration link", () => {
    renderTab("/?registration=reg_1");
    expect(screen.getByTestId("sessions")).toBeTruthy();
    expect(screen.queryByTestId("logs")).toBeNull();
  });

  it("keeps Active Sessions after a registration link's sheet closes", () => {
    function CloseRegistration() {
      const [, setParams] = useSearchParams();
      return (
        <button
          onClick={() =>
            setParams((prev) => {
              const next = new URLSearchParams(prev);
              next.delete("registration");
              return next;
            })
          }
        >
          Close
        </button>
      );
    }
    renderTab("/?registration=reg_1", { sessions: <CloseRegistration /> });
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.getByRole("button", { name: "Close" })).toBeTruthy();
    expect(screen.queryByTestId("logs")).toBeNull();
    expect(search().get("view")).toBe("sessions");
  });

  it("names a gateway in its logs and problems", () => {
    state.problems = [{ ...problem("p1", "service"), peopleOnServerCount: 1 }];
    renderTab("/", { serverId: "gateway_1", serverNoun: "gateway" });
    expect(state.logsProps.at(-1)).toEqual({
      providerId: "provider_1",
      serverId: "gateway_1",
      serverNoun: "gateway",
      peopleNoticeAbove: false,
    });
    expect(screen.getByText(/1 on this gateway/)).toBeTruthy();
    expect(screen.getByText(serviceDefinition("gateway"))).toBeTruthy();
    expect(screen.queryByText(serviceDefinition())).toBeNull();
  });

  it("drops what both views read on switching, so one view's search does not filter the other", () => {
    renderTab("/?view=sessions&q=Ada&range=7d&status=expired&person=user:1", {
      sessionParams: ["q", "range", "status"],
    });
    fireEvent.click(screen.getByRole("button", { name: "Connection Logs" }));
    expect(screen.getByTestId("logs")).toBeTruthy();
    expect(search().has("q")).toBe(false);
    expect(search().has("range")).toBe(false);
    expect(search().get("status")).toBe("expired");
    expect(search().get("person")).toBe("user:1");
    expect(search().has("view")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Active Sessions" }));
    expect(search().get("view")).toBe("sessions");
  });

  it("keeps the search when the shown view is picked again", () => {
    renderTab("/?view=sessions&q=Ada", { sessionParams: ["q"] });
    fireEvent.click(screen.getByRole("button", { name: "Active Sessions" }));
    expect(search().get("q")).toBe("Ada");
  });

  it("lets an empty registration link leave Active Sessions", () => {
    renderTab("/?registration=");
    expect(screen.getByTestId("logs")).toBeTruthy();
  });

  it("keeps the logs' search and filters across a switch where the sessions read none", () => {
    renderTab("/?q=Ada&range=7d");
    fireEvent.click(screen.getByRole("button", { name: "Active Sessions" }));
    expect(screen.getByTestId("sessions")).toBeTruthy();
    expect(search().get("q")).toBe("Ada");
    expect(search().get("range")).toBe("7d");
  });

  it("explains a service only when a service problem is listed", () => {
    state.problems = [problem("p1", "speakeasy")];
    renderTab();
    expect(screen.queryByText(serviceDefinition())).toBeNull();
    cleanup();
    state.problems = [problem("p2", "service")];
    renderTab();
    expect(screen.getByText(serviceDefinition())).toBeTruthy();
  });

  it("shows no panel and no gap when there are no problems", () => {
    renderTab();
    expect(screen.queryByText(/Suspected problems/)).toBeNull();
    expect(screen.queryByText(/No suspected problems/)).toBeNull();
    expect(screen.queryByText(serviceDefinition())).toBeNull();
    // The view switch is in the tab's first block, so nothing above it leaves a gap.
    const views = screen.getByRole("group", { name: "Connections view" });
    expect(
      views.closest(".space-y-8")?.firstElementChild?.contains(views),
    ).toBe(true);
  });

  it("shows no problems while logging is off", () => {
    state.problems = [problem("p1", "service")];
    state.loggingEnabled = false;
    renderTab();
    expect(screen.queryByText(/Problem p1/)).toBeNull();
  });

  it("says when problems could not load", () => {
    state.problemsError = true;
    renderTab();
    expect(screen.getByText(/Couldn't load suspected problems/)).toBeTruthy();
  });

  it("says once that people are hidden and tells the logs not to repeat it", () => {
    state.peopleHidden = true;
    state.logsProps = [];
    renderTab();
    expect(
      screen.getAllByText("People are hidden during support access."),
    ).toHaveLength(1);
    expect(state.logsProps.at(-1)?.peopleNoticeAbove).toBe(true);
  });

  it("says nothing about people for everyone else", () => {
    state.logsProps = [];
    renderTab();
    expect(
      screen.queryByText("People are hidden during support access."),
    ).toBeNull();
    expect(state.logsProps.at(-1)?.peopleNoticeAbove).toBe(false);
  });
});
