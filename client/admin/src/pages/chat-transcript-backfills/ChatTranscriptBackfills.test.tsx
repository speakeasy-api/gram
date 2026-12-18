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
    get: () => ({ max_messages_per_second: 300 }),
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
    routes.get = () => ({ run: current, max_messages_per_second: 300 });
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

  it("changes the speed limit with no run, and keeps it in range", async () => {
    let limit = 300;
    const sent: unknown[] = [];
    routes.get = () => ({ max_messages_per_second: limit });
    routes.speed = (_, body) => {
      const parsed = JSON.parse(body) as { max_messages_per_second: number };
      sent.push(parsed);
      limit = parsed.max_messages_per_second;
      return { max_messages_per_second: limit };
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const input = await screen.findByLabelText("Speed limit");
    await waitFor(() => expect((input as HTMLInputElement).value).toBe("300"));
    const save = screen.getByRole("button", { name: "Save" });
    expect(save.hasAttribute("disabled")).toBe(true);

    fireEvent.change(input, { target: { value: "5000" } });
    expect(save.hasAttribute("disabled")).toBe(true);

    fireEvent.change(input, { target: { value: "800" } });
    fireEvent.click(save);
    await waitFor(() =>
      expect(sent).toEqual([{ max_messages_per_second: 800 }]),
    );
    await waitFor(() => expect(save.hasAttribute("disabled")).toBe(true));
    expect((input as HTMLInputElement).value).toBe("800");
  });

  it("shows the speed limit on the run, apart from its average rate", async () => {
    routes.get = () => ({
      run: { ...running, messages_per_second: 299.4 },
      max_messages_per_second: 1200,
    });
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const card = await screen.findByTestId("backfill-run");
    await waitFor(() =>
      expect(
        (within(card).getByLabelText("Speed limit") as HTMLInputElement).value,
      ).toBe("1200"),
    );
    expect(
      within(card).getByText("4 chunks at once, 299 messages/s on average"),
    ).toBeTruthy();
  });

  it("keeps the run when the speed limit cannot be read, and saves over it", async () => {
    let limit: number | undefined;
    const sent: unknown[] = [];
    routes.get = () => ({ run: running, max_messages_per_second: limit });
    routes.speed = (_, body) => {
      const parsed = JSON.parse(body) as { max_messages_per_second: number };
      sent.push(parsed);
      limit = parsed.max_messages_per_second;
      return { max_messages_per_second: limit };
    };
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const card = await screen.findByTestId("backfill-run");
    expect(within(card).getByRole("button", { name: "Pause" })).toBeTruthy();
    expect(
      within(card).getByText(
        "Speed limit unavailable. Save one to replace it.",
      ),
    ).toBeTruthy();
    const input = within(card).getByLabelText(
      "Speed limit",
    ) as HTMLInputElement;
    expect(input.value).toBe("");

    fireEvent.change(input, { target: { value: "400" } });
    fireEvent.click(within(card).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(sent).toEqual([{ max_messages_per_second: 400 }]),
    );
    await waitFor(() =>
      expect(
        within(card).queryByText(
          "Speed limit unavailable. Save one to replace it.",
        ),
      ).toBeNull(),
    );
    expect(input.value).toBe("400");
  });

  it("locks the speed limit while it saves", async () => {
    let answer: (body: unknown) => void = () => {};
    routes.speed = () =>
      new Promise((resolve) => {
        answer = resolve;
      });
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const input = (await screen.findByLabelText(
      "Speed limit",
    )) as HTMLInputElement;
    await waitFor(() => expect(input.value).toBe("300"));
    fireEvent.change(input, { target: { value: "700" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(input.disabled).toBe(true));

    answer({ max_messages_per_second: 700 });
    await waitFor(() => expect(input.disabled).toBe(false));
  });

  it("follows the stored speed limit again once the input matches it", async () => {
    let limit = 300;
    routes.get = () => ({ run: running, max_messages_per_second: limit });
    routes.control = () => running;
    await renderWithApp(<ChatTranscriptBackfillsPage />);
    const card = await screen.findByTestId("backfill-run");
    const input = within(card).getByLabelText(
      "Speed limit",
    ) as HTMLInputElement;
    await waitFor(() => expect(input.value).toBe("300"));

    fireEvent.change(input, { target: { value: "500" } });
    fireEvent.change(input, { target: { value: "300" } });
    limit = 700;
    // Pausing reloads the run, and with it the stored limit.
    fireEvent.click(within(card).getByRole("button", { name: "Pause" }));
    await waitFor(() => expect(input.value).toBe("700"));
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
