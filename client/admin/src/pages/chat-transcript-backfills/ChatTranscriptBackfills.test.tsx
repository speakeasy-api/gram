import {
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ChatTranscriptBackfill } from "@/lib/gramAdminApi";
import { renderWithApp } from "@/test/harness";

import { ChatTranscriptBackfillsPage } from "./ChatTranscriptBackfills";

const http = vi.hoisted(() => ({ fetch: vi.fn() }));

const organizations = Array.from({ length: 120 }, (_, i) => ({
  id: `org_${i}`,
  name: `Example ${String(i).padStart(3, "0")}`,
  slug: `example-${i}`,
}));

const running: ChatTranscriptBackfill = {
  backfill_status: "running",
  chunk_size: 1000,
  concurrency: 4,
  total_messages: 10_000,
  processed_messages: 4_000,
  sealed_messages: 4_000,
  unsealable_messages: 0,
  chunks_completed: 4,
  chunks_left: 6,
  unplanned_organizations: 0,
  organizations: [],
  eta_seconds: 90,
  requested_by: "staff@example.com",
  started_at: "2026-01-02T03:04:05Z",
};

// Answers each endpoint from the routes a test sets, by path.
let routes: Record<string, (url: URL, body: string) => unknown>;

const json = (body: unknown) =>
  new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
  });

beforeEach(() => {
  routes = {
    get: () => ({}),
    organizations: () => ({ organizations }),
    completion: () => ({ organizations: [] }),
  };
  http.fetch.mockReset();
  http.fetch.mockImplementation(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = input instanceof Request ? input.url : String(input);
      const url = new URL(raw, "https://admin.example.com");
      const name =
        url.pathname.split(/chatTranscript(?:Backfill|Mode)\./)[1] ?? "";
      const answer = await routes[name]?.(
        url,
        typeof init?.body === "string" ? init.body : "",
      );
      return json(answer ?? {});
    },
  );
  vi.stubGlobal("fetch", http.fetch);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("Chat transcript backfills", () => {
  it("starts one backfill over every organization, also those not shown", async () => {
    let sent: unknown;
    routes.start = (_, body) => {
      sent = JSON.parse(body);
      return running;
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    await screen.findByText("Example 000");
    expect(screen.queryByText("Example 119")).toBeNull();

    fireEvent.click(screen.getByLabelText("Select all organizations"));
    fireEvent.click(
      screen.getByRole("button", {
        name: "Start backfill for all 120 organizations",
      }),
    );
    expect(sent).toBeUndefined();
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Start" }));

    await waitFor(() =>
      expect(sent).toEqual({
        organization_ids: organizations.map((o) => o.id),
      }),
    );
  });

  it("lists the organizations before their completion is counted", async () => {
    let answerSecond: (body: unknown) => void = () => {};
    routes.completion = (url) => {
      if (url.searchParams.get("cursor") === "next")
        return new Promise((resolve) => {
          answerSecond = resolve;
        });
      return {
        organizations: [
          {
            organization_id: "org_0",
            total_messages: 200,
            sealed_messages: 50,
          },
        ],
        next_cursor: "next",
      };
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const first = await screen.findByTestId("organization-example-0");
    const second = await screen.findByTestId("organization-example-1");
    await waitFor(() => expect(within(first).getByText("25%")).toBeTruthy());
    expect(within(second).queryByRole("progressbar")).toBeNull();

    answerSecond({
      organizations: [
        { organization_id: "org_1", total_messages: 10, sealed_messages: 10 },
      ],
    });
    await waitFor(() => expect(within(second).getByText("100%")).toBeTruthy());
    expect(screen.getByTestId("overall-completion").textContent).toContain(
      "60 of 210 messages encrypted",
    );
  });

  it("pauses the run, and lets no other start meanwhile", async () => {
    let action: unknown;
    let current = running;
    routes.get = () => ({ run: current });
    routes.control = (_, body) => {
      action = JSON.parse(body);
      current = { ...running, backfill_status: "paused" };
      return current;
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    expect((await screen.findByTestId("backfill-eta")).textContent).toBe(
      "About 1m 30s left",
    );
    await screen.findByText("Example 000");
    fireEvent.click(screen.getByLabelText("Select Example 000"));
    expect(
      screen
        .getByRole("button", { name: "Start backfill for 1 organization" })
        .hasAttribute("disabled"),
    ).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    expect(await screen.findByRole("button", { name: "Resume" })).toBeTruthy();
    expect(action).toEqual({ action: "pause" });
  });

  it("moves plaintext projects to shadow mode", async () => {
    const project = (id: string, mode: string, sealed: number) => ({
      id,
      name: `Project ${id}`,
      slug: id,
      transcript_mode: mode,
      total_messages: 10,
      sealed_messages: sealed,
    });
    let projects = [
      project("one", "plaintext", 0),
      project("two", "plaintext", 0),
      project("partial", "shadow", 4),
      project("done", "encrypted", 10),
    ];
    let asked: string | null = null;
    routes.projects = (url) => {
      asked = url.searchParams.get("organization_id");
      return { projects };
    };
    const sent: unknown[] = [];
    routes.set = (_, body) => {
      sent.push(JSON.parse(body));
      projects = projects.map((p) =>
        p.transcript_mode === "plaintext"
          ? { ...p, transcript_mode: "shadow" }
          : p,
      );
      return {
        changes: [
          { project_id: "one", changed: true },
          { project_id: "two", changed: true },
        ],
      };
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const toggle = await screen.findByLabelText("Projects of Example 000");
    expect(asked).toBeNull();
    fireEvent.click(toggle);

    const list = await screen.findByTestId("projects-example-0");
    expect(asked).toBe("org_0");
    expect(
      within(screen.getByTestId("project-partial")).getByText("40%"),
    ).toBeTruthy();
    expect(
      within(screen.getByTestId("project-partial")).queryByRole("button"),
    ).toBeNull();
    expect(
      within(screen.getByTestId("project-done")).queryByRole("button"),
    ).toBeNull();
    expect(
      within(screen.getByTestId("project-one")).getByRole("button", {
        name: "Turn on shadow mode for Project one",
      }),
    ).toBeTruthy();
    expect(within(list).queryByRole("button", { name: /encrypt/i })).toBeNull();

    fireEvent.click(
      within(list).getByRole("button", { name: "Shadow all (2)" }),
    );
    expect(sent).toEqual([]);
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Turn on shadow mode" }),
    );
    await waitFor(() =>
      expect(sent).toEqual([
        {
          organization_id: "org_0",
          project_ids: ["one", "two"],
          transcript_mode: "shadow",
        },
      ]),
    );
    await waitFor(() =>
      expect(
        within(screen.getByTestId("project-one")).getByText("shadow"),
      ).toBeTruthy(),
    );
  });
});
