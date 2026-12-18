// @vitest-environment node
import { describe, expect, it } from "vitest";
import { initialState, reduce, ready, steps, validate } from "./state";

describe("Google BigQuery setup state", () => {
  it("uses cloud access, consent, client, credentials, and verification steps", () => {
    const state = initialState("bigquery");
    expect(steps(state)).toEqual([
      { id: "begin", title: "Setup plan" },
      { id: "access", title: "Prepare Google Cloud" },
      { id: "consent", title: "Configure OAuth consent" },
      { id: "app", title: "Create OAuth client" },
      { id: "credentials", title: "Enter app credentials" },
      { id: "test", title: "Connect and test" },
    ]);
  });

  it("requires a Client ID and Client Secret", () => {
    expect(
      validate({ ...initialState("bigquery"), step: "credentials" }),
    ).toEqual({
      clientId: "Enter Client ID.",
      clientSecret: "Enter Client Secret.",
    });
  });
});

describe("Slack setup state", () => {
  it.each(["slack", "github"] as const)(
    "clears both %s credentials and connection results when the app changes",
    (provider) => {
      const initial = initialState(provider);
      const state = reduce(
        {
          ...initial,
          saved: true,
          authorized: true,
          tested: true,
          values: {
            ...initial.values,
            clientId: "app-id",
            clientSecret: "secret",
          },
        },
        { type: "field", field: "appChoice", value: "existing" },
      );
      expect(state.values.clientId).toBe("");
      expect(state.values.clientSecret).toBe("");
      expect([state.saved, state.authorized, state.tested]).toEqual([
        false,
        false,
        false,
      ]);
    },
  );
  it("keeps saved credentials but invalidates authorization and testing after a permission change", () => {
    const state = reduce(
      { ...initialState("slack"), saved: true, authorized: true, tested: true },
      { type: "field", field: "access", value: "read" },
    );
    expect(state.saved).toBe(true);
    expect(state.authorized).toBe(false);
    expect(state.tested).toBe(false);
  });
  it("requires both credentials before submitting the credentials step", () => {
    expect(validate({ ...initialState("slack"), step: "credentials" })).toEqual(
      { clientId: "Enter Client ID.", clientSecret: "Enter Client Secret." },
    );
  });
  it("does not simulate credential saving when advancing", () => {
    const initial = initialState("slack");
    const state = reduce(
      {
        ...initial,
        step: "credentials",
        values: { ...initial.values, clientId: "id", clientSecret: "secret" },
      },
      { type: "next" },
    );
    expect(ready(state)).toBe(false);
  });
  it("completes only after saved credentials, authorization and connection testing", () => {
    const initial = initialState("slack");
    expect(reduce(initial, { type: "complete" }).screen).toBe("setup");
    expect(
      reduce(
        { ...initial, saved: true, authorized: true },
        { type: "complete" },
      ).screen,
    ).toBe("setup");
    const state = reduce(
      { ...initial, saved: true, authorized: true, tested: true },
      { type: "complete" },
    );
    expect(state.screen).toBe("success");
    expect(state.done).toEqual(steps(state).map((step) => step.id));
  });
  it("returns from permission correction to connection testing", () => {
    const state = reduce(
      { ...initialState("slack"), step: "test" },
      { type: "goto", step: "app", correction: true },
    );
    expect(state.returnToTest).toBe(true);
    expect(reduce(state, { type: "next" }).step).toBe("test");
  });
});

it("validates GitHub organizations and requires one for completion", () => {
  const s = initialState("github");
  for (const org of ["", "https://github.com/example", "bad--org", "-bad"])
    expect(
      validate({ ...s, step: "organization", values: { ...s.values, org } })
        .org,
    ).toBeTruthy();
  for (const org of ["", "bad--org"]) {
    expect(
      reduce(
        {
          ...s,
          saved: true,
          authorized: true,
          tested: true,
          values: { ...s.values, org },
        },
        { type: "complete" },
      ).screen,
    ).toBe("setup");
  }
  const valid = { ...s, values: { ...s.values, org: "example-org" } };
  expect(validate({ ...valid, step: "organization" })).toEqual({});
  expect(
    reduce({ ...valid, saved: true, authorized: true }, { type: "complete" })
      .screen,
  ).toBe("setup");
  expect(
    reduce(
      { ...valid, saved: true, authorized: true, tested: true },
      { type: "complete" },
    ).screen,
  ).toBe("success");
});

it("clears the permission-change reminder only after a successful connection test", () => {
  const changed = reduce(
    { ...initialState("slack"), saved: true },
    { type: "field", field: "access", value: "read" },
  );
  expect(
    reduce(changed, { type: "connection", authorized: true }).configChanged,
  ).toBe(true);
  expect(
    reduce(changed, { type: "connection", tested: false }).configChanged,
  ).toBe(true);
  expect(
    reduce(changed, { type: "connection", authorized: true, tested: true })
      .configChanged,
  ).toBe(false);
});

it("does not treat saved-configuration hydration as a permission change", () => {
  const state = reduce(initialState("slack"), {
    type: "field",
    field: "access",
    value: "read",
    source: "configuration",
  });
  expect(state.values.access).toBe("read");
  expect(state.accessChosen).toBe(false);
  expect(state.configChanged).toBe(false);
});

describe("Snowflake setup state", () => {
  it("prepares a SQL workspace between the account and server details steps", () => {
    const account = { ...initialState("snowflake"), step: "account" };
    account.values.host = "example.snowflakecomputing.com";
    const workspace = reduce(account, { type: "next" });
    expect(workspace.step).toBe("workspace");
    expect(reduce(workspace, { type: "back" }).step).toBe("account");
    expect(reduce(workspace, { type: "next" }).step).toBe("server");
  });
  it("requires confidential credentials and clears them when server details change", () => {
    const initial = initialState("snowflake");
    const values = {
      ...initial.values,
      host: "example.snowflakecomputing.com",
      database: "APP",
      schema: "PUBLIC",
      serverName: "MCP",
      clientId: "id",
    };
    expect(
      validate({ ...initial, step: "credentials", values }).clientSecret,
    ).toBeTruthy();
    const changed = reduce(
      {
        ...initial,
        saved: true,
        authorized: true,
        tested: true,
        values: { ...values, clientSecret: "secret" },
      },
      { type: "field", field: "database", value: "OTHER" },
    );
    expect(changed.values.clientSecret).toBe("");
    expect([changed.saved, changed.authorized, changed.tested]).toEqual([
      false,
      false,
      false,
    ]);
    expect(changed.configChanged).toBe(true);
  });
  it("omits server creation for an existing server", () => {
    const initial = initialState("snowflake");
    expect(steps(initial).map((x) => x.id)).toContain("create");
    expect(steps(initial).map((x) => x.id)).toContain("creator");
    const existing = steps({
      ...initial,
      values: { ...initial.values, method: "existing" },
    }).map((x) => x.id);
    expect(existing).not.toContain("creator");
    expect(existing).not.toContain("create");
  });
  it("requires a creator role before advancing to server creation", () => {
    const state = { ...initialState("snowflake"), step: "creator" };
    expect(reduce(state, { type: "next" }).errors.creatorRole).toBeDefined();
    const ready = reduce(state, {
      type: "field",
      field: "creatorRole",
      value: "EXAMPLE_CREATOR",
    });
    const next = reduce(ready, { type: "next" });
    expect(next.step).toBe("create");
    expect(reduce(next, { type: "back" }).step).toBe("creator");
  });
  it.each(["creator", "create"])(
    "rejects the PUBLIC creator role at the %s step",
    (step) => {
      const initial = initialState("snowflake");
      const state = {
        ...initial,
        step,
        values: { ...initial.values, creatorRole: '"public"' },
      };
      expect(reduce(state, { type: "next" }).errors.creatorRole).toBeDefined();
    },
  );
});

it("requires callback confirmation again when the Pigment workspace changes", () => {
  const initial = initialState("pigment");
  const changed = reduce(
    {
      ...initial,
      saved: true,
      authorized: true,
      tested: true,
      values: {
        ...initial.values,
        pigmentWorkspaceUrl: "https://pigment.app/api/mcp/public/first",
        pigmentCallbackAllowed: "confirmed",
      },
    },
    {
      type: "field",
      field: "pigmentWorkspaceUrl",
      value: "https://pigment.app/api/mcp/public/second",
    },
  );

  expect(changed.values.pigmentCallbackAllowed).toBe("");
  expect(changed.configChanged).toBe(true);
  expect([changed.saved, changed.authorized, changed.tested]).toEqual([
    false,
    false,
    false,
  ]);
});

it("requires callback confirmation again when the callback URL changes", () => {
  const initial = initialState("pigment");
  const changed = reduce(
    {
      ...initial,
      values: {
        ...initial.values,
        pigmentCallbackUrl: "https://old.example/callback",
        pigmentCallbackAllowed: "confirmed",
      },
    },
    {
      type: "field",
      field: "pigmentCallbackUrl",
      value: "https://new.example/callback",
      source: "configuration",
    },
  );

  expect(changed.values.pigmentCallbackUrl).toBe(
    "https://new.example/callback",
  );
  expect(changed.values.pigmentCallbackAllowed).toBe("");
});

it("clears old Snowflake instructions when another editor changes the source", () => {
  const initial = initialState("snowflake");
  const next = reduce(
    {
      ...initial,
      values: {
        ...initial.values,
        agent: "OLD.PUBLIC.AGENT",
        oauthIntegration: "OLD_OAUTH",
      },
      saved: true,
      authorized: true,
      tested: true,
    },
    {
      type: "source",
      values: {
        host: "example.snowflakecomputing.com",
        database: "NEW",
        schema: "PUBLIC",
        serverName: "MCP",
      },
      sourceFingerprint: "new-source",
    },
  );
  expect(next.values.agent).toBe("");
  expect(next.values.oauthIntegration).toBe("");
  expect(next.step).toBe("account");
  expect(next.saved).toBe(false);
});

it("completes Snowflake setup only for the verified current configuration", () => {
  const initial = initialState("snowflake");
  const connected = {
    ...initial,
    saved: true,
    authorized: true,
    tested: true,
    values: {
      ...initial.values,
      host: "example.snowflakecomputing.com",
      database: "APP",
      schema: "PUBLIC",
      serverName: "MCP",
    },
  };
  for (const state of [
    { ...connected, saved: false },
    { ...connected, authorized: false },
    { ...connected, tested: false },
    { ...connected, configChanged: true },
    { ...connected, values: { ...connected.values, host: "" } },
    { ...connected, values: { ...connected.values, database: "" } },
    {
      ...connected,
      values: { ...connected.values, accessRole: "ACCOUNTADMIN" },
    },
  ])
    expect(reduce(state, { type: "complete" }).screen).toBe("setup");
  const complete = reduce(connected, { type: "complete" });
  expect(complete.screen).toBe("success");
  expect(complete.done).toEqual(steps(connected).map((step) => step.id));
});

describe("Lattice setup state", () => {
  it("uses the concise app, Client ID, and connection sequence", () => {
    const state = initialState("lattice");
    expect(steps(state)).toEqual([
      { id: "begin", title: "Setup plan" },
      { id: "app", title: "Add MCP server" },
      { id: "credentials", title: "Enter Client ID" },
      { id: "test", title: "Connect and test" },
    ]);
  });

  it("requires only a Client ID", () => {
    const state = { ...initialState("lattice"), step: "credentials" };
    expect(validate(state)).toEqual({ clientId: "Enter Client ID." });
    expect(
      validate({
        ...state,
        values: { ...state.values, clientId: "lattice-client" },
      }),
    ).toEqual({});
  });
});

it.each(["warehouse", "users", "toolTitle", "creatorRole"] as const)(
  "keeps Snowflake credentials when SQL-only %s changes",
  (field) => {
    const initial = initialState("snowflake");
    const changed = reduce(
      {
        ...initial,
        saved: true,
        authorized: true,
        tested: true,
        values: { ...initial.values, clientId: "app", clientSecret: "secret" },
      },
      { type: "field", field, value: "EXAMPLE_CHANGED" },
    );
    expect(changed.values.clientId).toBe("app");
    expect(changed.values.clientSecret).toBe("secret");
    expect(changed.saved).toBe(true);
    expect(changed.configChanged).toBe(false);
    expect(changed.authorized).toBe(false);
    expect(changed.tested).toBe(false);
  },
);

describe("Greenhouse setup state", () => {
  it("requires client approval before the existing connection test", () => {
    const state = initialState("greenhouse");
    expect(steps(state)).toEqual([
      { id: "begin", title: "Setup plan" },
      { id: "client", title: "Add MCP client" },
      { id: "test", title: "Connect and test" },
    ]);
    expect(reduce(state, { type: "next" }).step).toBe("client");
  });
});

describe("Clay setup state", () => {
  it("uses policy, sign-in, and connection testing without credential entry", () => {
    const state = initialState("clay");
    expect(steps(state)).toEqual([
      { id: "begin", title: "Setup plan" },
      { id: "access", title: "Allow MCP clients" },
      { id: "test", title: "Connect and test" },
    ]);
  });
});

describe("GC AI setup state", () => {
  it("uses the concise enablement and connection flow", () => {
    const state = initialState("gc-ai");
    expect(steps(state)).toEqual([
      { id: "begin", title: "Setup plan" },
      { id: "access", title: "Enable MCP" },
      { id: "test", title: "Connect and test" },
    ]);
  });
});
