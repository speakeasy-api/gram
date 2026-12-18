import { connectionFixture } from "./connection-fixture";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { initialState } from "./state";
import { SetupContext } from "./setup-context";
import { ConnectionTask } from "./ConnectionTask";
import { MemoryRouter } from "react-router";

afterEach(cleanup);

it("explains how to verify BigQuery project access after tool discovery", () => {
  const dispatch = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...initialState("bigquery"),
          step: "test",
          saved: true,
          authorized: true,
          tested: true,
        },
        dispatch,
        live: connectionFixture(dispatch, { toolCount: 2 }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  expect(screen.getByText(/does not verify access/)).toBeDefined();
  expect(screen.getByText("list_dataset_ids")).toBeDefined();
  expect(screen.getByText("projectId")).toBeDefined();
  expect(
    screen.getByText(/empty list, no datasets were visible/),
  ).toBeDefined();
  expect(screen.getByText(/known dataset/)).toBeDefined();
});
it("explains the limits of Compute Engine tool discovery", () => {
  const dispatch = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...initialState("compute-engine"),
          step: "test",
          saved: true,
          authorized: true,
          tested: true,
        },
        dispatch,
        live: connectionFixture(dispatch, { toolCount: 1 }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  expect(
    screen.getByText("Connected · 1 tool discovered. No tools were run."),
  ).toBeDefined();
  expect(
    screen.getByText(/does not verify access to your Google Cloud project/),
  ).toBeDefined();
  expect(screen.getByText(/MCP Tool User role/)).toBeDefined();
  expect(screen.getByText(/intended operations/)).toBeDefined();
});

it("returns Okta connection failures to the selected correction step", async () => {
  const { default: userEvent } = await import("@testing-library/user-event");
  const user = userEvent.setup();
  const dispatch = vi.fn<() => void>();
  const state = initialState("okta");
  render(
    <SetupContext
      value={{
        s: state,
        dispatch,
        live: connectionFixture(dispatch, {
          error: "Couldn’t connect Okta.",
          errorStep: "test",
        }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  for (const [name, step] of [
    ["Review organization", "organization"],
    ["Review app settings", "app"],
    ["Review scopes and assignments", "permissions"],
    ["Review credentials", "credentials"],
  ]) {
    await user.click(screen.getByRole("button", { name }));
    expect(dispatch).toHaveBeenLastCalledWith({
      type: "goto",
      step,
      correction: true,
    });
  }
});
describe("connection action errors", () => {
  it.each(["signin", "test"] as const)(
    "keeps a live %s failure in its own action row",
    (errorStep) => {
      const state = initialState("slack");
      const dispatch = vi.fn<() => void>();
      render(
        <SetupContext
          value={{
            s: {
              ...state,
              saved: true,
              authorized: errorStep === "test",
            },
            dispatch,
            live: connectionFixture(dispatch, {
              pending: null,
              error: "Try this action again.",
              errorStep,
              toolCount: null,
              loading: false,
            }),
          }}
        >
          <ConnectionTask />
        </SetupContext>,
      );
      const errorRow = screen.getByText("Try this action again.").closest("tr");
      expect(errorRow?.previousElementSibling?.textContent).toContain(
        errorStep === "signin" ? "Slack sign-in" : "Connection test",
      );
      expect(screen.getAllByText("Try this action again.")).toHaveLength(1);
      const signInRecovery = screen.queryByText(
        "Select Try again on the Slack sign-in row.",
      );
      if (errorStep === "signin") expect(signInRecovery).toBeDefined();
      else expect(signInRecovery).toBeNull();
    },
  );
});

it.each([
  [undefined, /retry the connection test\./i, /sign in again/i],
  ["signin", /sign in again and retry the connection test\./i, null],
] as const)(
  "matches HackerRank recovery guidance to the available action (%s)",
  (recovery, expected, absent) => {
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{
          s: {
            ...initialState("hackerrank"),
            step: "test",
            saved: true,
            authorized: true,
          },
          dispatch,
          live: connectionFixture(dispatch, {
            error: "Couldn’t connect HackerRank.",
            errorStep: "test",
            recovery,
          }),
        }}
      >
        <ConnectionTask />
      </SetupContext>,
    );

    expect(screen.getByText(expected)).toBeDefined();
    if (absent) expect(screen.queryByText(absent)).toBeNull();
  },
);

it("shows Omni organization guidance after a canceled sign-in", () => {
  const dispatch = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...initialState("omni"),
          step: "test",
          saved: true,
          authorized: false,
        },
        dispatch,
        live: connectionFixture(dispatch, {
          error: "Omni sign-in did not finish. Try signing in again.",
          errorStep: "signin",
        }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );

  const retry = screen.getByRole("button", { name: /Try again/ });
  expect(retry.hasAttribute("disabled")).toBe(false);
  expect(screen.getByText(/sign out of Omni/)).toBeTruthy();
  expect(screen.getByText(/intended organization/)).toBeTruthy();
  expect(screen.getByText(/new authorization page/)).toBeTruthy();
});

it("repeats Omni organization selection guidance before signing in again", () => {
  const dispatch = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...initialState("omni"),
          step: "test",
          saved: true,
          authorized: true,
        },
        dispatch,
        live: connectionFixture(dispatch, {
          error: "Sign in is required.",
          errorStep: "test",
          recovery: "signin",
        }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );

  expect(screen.getByText(/sign out of Omni/)).toBeTruthy();
  expect(screen.getByText(/intended organization/)).toBeTruthy();
  expect(screen.getByText(/authorization page/)).toBeTruthy();
});

it("offers sign-in again when the backend requires authorization", async () => {
  const { default: userEvent } = await import("@testing-library/user-event");
  const user = userEvent.setup();
  const dispatch = vi.fn<() => void>();
  const state = initialState("slack");
  const signIn = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...state,
          saved: true,
        },
        dispatch,
        live: connectionFixture(dispatch, {
          pending: null,
          error: "Sign in is required.",
          signIn,
          errorStep: "test",
          recovery: "signin",
          toolCount: null,
          loading: false,
        }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  await user.click(screen.getByRole("button", { name: "Sign in again ↗" }));
  expect(signIn).toHaveBeenCalledTimes(1);
});

it("allows a waiting sign-in to be cancelled", async () => {
  const { default: userEvent } = await import("@testing-library/user-event");
  const user = userEvent.setup();
  const cancelSignIn = vi.fn<() => void>();
  const dispatch = vi.fn<() => void>();
  const state = initialState("slack");
  render(
    <SetupContext
      value={{
        s: { ...state, saved: true },
        dispatch,
        live: connectionFixture(dispatch, {
          pending: "signin",
          error: null,
          errorStep: "signin",
          toolCount: null,
          loading: false,
          cancelSignIn,
        }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  await user.click(screen.getByRole("button", { name: "Cancel sign-in" }));
  expect(cancelSignIn).toHaveBeenCalledTimes(1);
});

it.each(["signin", "test"] as const)(
  "offers GitHub recovery beneath the failed %s action",
  (errorStep) => {
    const state = initialState("github");
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{
          s: {
            ...state,
            saved: true,
            authorized: errorStep === "test",
            values: { ...state.values, org: "example-org" },
          },
          dispatch,
          live: connectionFixture(dispatch, {
            pending: null,
            error: "Couldn’t connect GitHub.",
            errorStep,
            toolCount: null,
            loading: false,
          }),
        }}
      >
        <ConnectionTask />
      </SetupContext>,
    );
    const row = screen.getByText("Couldn’t connect GitHub.").closest("tr");
    expect(row?.previousElementSibling?.textContent).toContain(
      errorStep === "signin" ? "GitHub sign-in" : "Connection test",
    );
    expect(
      screen.getByRole("button", { name: "Review credentials" }),
    ).toBeDefined();
    expect(
      screen.getByRole("button", { name: "Review app settings" }),
    ).toBeDefined();
    expect(screen.getByText("Review organization approval")).toBeDefined();
    expect(screen.getByText("Review SSO sign-in")).toBeDefined();
    expect(
      screen
        .getByRole("link", { name: "Open organization ↗" })
        .getAttribute("href"),
    ).toBe("https://github.com/example-org");
  },
);

it.each([
  [0, "Connected · 0 tools discovered. No tools were run."],
  [1, "Connected · 1 tool discovered. No tools were run."],
  [2, "Connected · 2 tools discovered. No tools were run."],
] as const)("shows the discovery result for %s tools", (count, copy) => {
  const dispatch = vi.fn<() => void>();
  render(
    <SetupContext
      value={{
        s: {
          ...initialState("slack"),
          saved: true,
          authorized: true,
          tested: true,
        },
        dispatch,
        live: connectionFixture(dispatch, { toolCount: count }),
      }}
    >
      <ConnectionTask />
    </SetupContext>,
  );
  screen.getByText(copy);
});

it.each(["airtable", "gc-ai"] as const)(
  "links to identity settings when %s registration is not ready on the test step",
  (provider) => {
    const dispatch = vi.fn<() => void>();
    render(
      <MemoryRouter>
        <SetupContext
          value={{
            s: { ...initialState(provider), step: "test", saved: false },
            dispatch,
            live: connectionFixture(dispatch),
          }}
        >
          <ConnectionTask />
        </SetupContext>
      </MemoryRouter>,
    );

    expect(
      screen.getByText(
        new RegExp(
          `No enabled ${provider === "airtable" ? "Airtable" : "GC AI"} credential is ready`,
          "i",
        ),
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Open identity settings" })
        .getAttribute("href"),
    ).toBe("/settings#authentication");
    expect(screen.queryByText("Enter credentials")).toBeNull();
  },
);

it.each(["clay", "airtable", "gc-ai"] as const)(
  "shows %s automatic registration, browser sign-in, and connection testing",
  (provider) => {
    const state = initialState(provider);
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{
          s: { ...state, saved: true },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ConnectionTask />
      </SetupContext>,
    );
    expect(screen.getByText("Automatic registration")).toBeTruthy();
    expect(
      screen.getByText(
        provider === "clay"
          ? "Clay sign-in"
          : provider === "airtable"
            ? "Airtable sign-in"
            : "GC AI sign-in",
      ),
    ).toBeTruthy();
    expect(screen.getByText("Connection test")).toBeTruthy();
    expect(screen.queryByText("App credentials")).toBeNull();
    expect(screen.queryByText("Enter credentials")).toBeNull();
  },
);
