import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { renderWithApp } from "@/test/harness";

import { ConnectionProblems } from "./ConnectionProblems";
import { organizationDashboardUrl } from "@/lib/gramAdminApi";

import {
  cutShortNote,
  enterpriseConnectionProblemsQuery,
  type ConnectionProblems as List,
} from "./connectionProblemsApi";

const api = vi.hoisted(() => ({ fetch: vi.fn() }));
vi.mock("@/lib/gramAdminApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/gramAdminApi")>()),
  gramAdminFetch: api.fetch,
}));

const problem = {
  key: "problem-key",
  organization_id: "org-fixture",
  organization_name: "Fixture Org",
  organization_slug: "fixture-org",
  project_id: "project-fixture",
  project_name: "Default",
  project_slug: "default",
  opens_in_overview: true,
  server: { id: "server-fixture", name: "Example Server" },
  headline: "2 people can't connect to Example Server",
  who_fixes: "admin",
  people_count: 2,
  since: "2026-01-01T08:00:00Z",
  since_at_least: false,
  last_failed_at: "2026-01-01T09:00:00Z",
};

const complete: List = {
  as_of: "2026-01-01T10:00:00Z",
  problems: [problem as List["problems"][number]],
  problems_not_shown: 0,
  projects_read: 1,
  projects_not_read: 0,
  cut_short: false,
};

beforeEach(() => {
  vi.clearAllMocks();
});
afterEach(cleanup);

describe("Connection problems", () => {
  it("lists each problem with links to its organization, project and server", async () => {
    api.fetch.mockResolvedValue(complete);
    await renderWithApp(<ConnectionProblems />);
    const org = await screen.findByRole("link", { name: "Fixture Org" });
    expect(org.getAttribute("href")).toBe("/organizations/org-fixture");
    expect(
      screen.getByRole("link", { name: "Default" }).getAttribute("href"),
    ).toBe("/organizations/org-fixture/projects/project-fixture");
    expect(
      screen.getByRole("link", { name: "Example Server" }).getAttribute("href"),
    ).toBe(
      "/organizations/org-fixture/mcp-servers/server-fixture?project=project-fixture",
    );
    expect(
      screen.getByText("2 people can't connect to Example Server"),
    ).toBeTruthy();
    expect(screen.getByText("Organization admin")).toBeTruthy();
    expect(screen.queryByText(/may be incomplete/)).toBeNull();
    expect(api.fetch).toHaveBeenCalledWith(
      "/admin/connectionProblems.listEnterprise",
      { cache: "no-store", signal: expect.any(AbortSignal) },
    );
  });

  it("shows a dash when the problem is on no one server", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [{ ...problem, server: undefined }],
    });
    await renderWithApp(<ConnectionProblems />);
    await screen.findByText("Fixture Org");
    expect(screen.getByText("–")).toBeTruthy();
  });

  it("says when the list was cut short", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      projects_not_read: 3,
      cut_short: true,
    });
    await renderWithApp(<ConnectionProblems />);
    expect(
      await screen.findByText(
        "This list may be incomplete. 3 projects could not be checked.",
      ),
    ).toBeTruthy();
  });

  it("does not say every organization is fine when the list was cut short", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [],
      projects_not_read: 1,
      cut_short: true,
    });
    await renderWithApp(<ConnectionProblems />);
    expect(
      await screen.findByText(
        "No suspected connection problem was found in the projects that were checked.",
      ),
    ).toBeTruthy();
    expect(
      screen.queryByText(
        "No enterprise organization has a suspected connection problem right now.",
      ),
    ).toBeNull();
  });

  it("says at least when the start is not recorded", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [{ ...complete.problems[0], since_at_least: true }],
    });
    await renderWithApp(<ConnectionProblems />);
    expect(await screen.findByText(/^at least /)).toBeTruthy();
  });

  it("opens a problem in the dashboard, and offers only the links that apply", async () => {
    api.fetch.mockResolvedValue(complete);
    await renderWithApp(<ConnectionProblems />);
    const open = await screen.findByRole("button", {
      name: "Open problem in dashboard (opens in the Speakeasy dashboard)",
    });
    const form = open.closest("form");
    expect(form?.getAttribute("method")).toBe("post");
    expect(form?.getAttribute("target")).toBe("_blank");
    expect(form?.getAttribute("action")).toBe(
      organizationDashboardUrl("org-fixture", {
        projectId: "project-fixture",
        connectionProblemKey: "problem-key",
      }),
    );
    expect(screen.queryByRole("link", { name: /Server logs/ })).toBeNull();
    expect(screen.queryByRole("link", { name: "Sign-in provider" })).toBeNull();
  });

  it("links a problem the Overview cannot place to the project's Overview, without its key", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [{ ...complete.problems[0], opens_in_overview: false }],
    });
    await renderWithApp(<ConnectionProblems />);
    const open = await screen.findByRole("button", {
      name: "Open project overview (opens in the Speakeasy dashboard)",
    });
    const action = open.closest("form")?.getAttribute("action") ?? "";
    expect(action).toBe(
      organizationDashboardUrl("org-fixture", { projectId: "project-fixture" }),
    );
    expect(action).not.toContain("connection_problem_key");
    expect(action).not.toContain("problem-key");
    expect(screen.queryByRole("button", { name: /Open problem/ })).toBeNull();
  });

  it("links a one-person problem to the project alone, and a Speakeasy problem to its server's logs", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [
        { ...complete.problems[0], key: "one_person", who_fixes: "speakeasy" },
      ],
    });
    await renderWithApp(<ConnectionProblems />);
    const open = await screen.findByRole("button", {
      name: /Open project overview/,
    });
    expect(open.closest("form")?.getAttribute("action")).toBe(
      organizationDashboardUrl("org-fixture", { projectId: "project-fixture" }),
    );
    const logs = new URL(
      screen.getByRole("link", { name: /Server logs/ }).getAttribute("href") ??
        "",
    );
    expect(logs.origin).toBe("https://app.datadoghq.com");
    expect(logs.searchParams.get("query")).toBe(
      '@gram.mcp_server.id:"server-fixture"',
    );
    expect(logs.searchParams.get("from_ts")).toBe(
      String(Date.parse("2026-01-01T07:55:00Z")),
    );
  });

  it("links a sign-in problem to its global sign-in provider", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [
        {
          ...complete.problems[0],
          who_fixes: "provider",
          sign_in_provider: { id: "issuer-fixture", slug: "example" },
        },
      ],
    });
    await renderWithApp(<ConnectionProblems />);
    expect(
      (
        await screen.findByRole("link", { name: "Sign-in provider" })
      ).getAttribute("href"),
    ).toBe("/remote-session-issuers/issuer-fixture");
  });

  it("says when no project could be checked", async () => {
    api.fetch.mockResolvedValue({
      ...complete,
      problems: [],
      projects_read: 0,
      projects_not_read: 3,
      cut_short: true,
    });
    await renderWithApp(<ConnectionProblems />);
    expect(
      await screen.findByText(
        "No project could be checked. Try again in a minute.",
      ),
    ).toBeTruthy();
  });

  it("reads again on every visit, not on focus", () => {
    const query = enterpriseConnectionProblemsQuery();
    expect(query.refetchOnMount).toBe("always");
    expect(query.refetchOnWindowFocus).toBe(false);
  });

  it("shows an empty state", async () => {
    api.fetch.mockResolvedValue({ ...complete, problems: [] });
    await renderWithApp(<ConnectionProblems />);
    expect(
      await screen.findByText(
        "No enterprise organization has a suspected connection problem right now.",
      ),
    ).toBeTruthy();
  });

  it("shows loading, then the error, and retries", async () => {
    api.fetch.mockRejectedValueOnce(new Error("Read failed"));
    await renderWithApp(<ConnectionProblems />);
    expect(
      screen.getByText(
        "Reading connection problems. This can take up to 30 seconds.",
      ),
    ).toBeTruthy();
    expect((await screen.findByRole("alert")).textContent).toContain(
      "Read failed",
    );
    api.fetch.mockResolvedValue(complete);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByText("Fixture Org")).toBeTruthy());
  });

  it("keeps one control, disabled while a read runs after a failed refresh", async () => {
    api.fetch.mockResolvedValueOnce(complete);
    await renderWithApp(<ConnectionProblems />);
    await screen.findByText("Fixture Org");
    api.fetch.mockRejectedValueOnce(new Error("Read failed"));
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await screen.findByRole("alert");
    let finish: (list: List) => void = () => {};
    api.fetch.mockReturnValueOnce(
      new Promise<List>((resolve) => {
        finish = resolve;
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    const reading = await screen.findByRole("button", { name: "Reading…" });
    expect((reading as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    finish(complete);
    await screen.findByRole("button", { name: "Refresh" });
  });
});

describe("cutShortNote", () => {
  it("names each reason, and falls back when only the candidates were cut", () => {
    expect(cutShortNote(complete)).toBeUndefined();
    expect(
      cutShortNote({
        ...complete,
        cut_short: true,
        projects_not_read: 1,
        problems_not_shown: 2,
      }),
    ).toBe(
      "This list may be incomplete. 1 project could not be checked. 2 more problems are not shown.",
    );
    expect(cutShortNote({ ...complete, cut_short: true })).toBe(
      "This list may be incomplete. Too many projects had failures to check them all.",
    );
  });
});
