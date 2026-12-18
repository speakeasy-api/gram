import { scopesFor } from "./provider-data";
import { connectionFixture } from "./connection-fixture";
import { useReducer } from "react";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  initialState,
  reduce,
  validate,
  type State,
  type Action,
  steps,
} from "./state";
import { SetupContext } from "./setup-context";
import { ProviderTask } from "./ProviderTasks";
import { ExternalAction } from "./shared";

const callback = vi.hoisted(() => ({
  data: { callbackUrl: "https://current.example/callback" },
  isError: false,
  refetch: vi.fn(),
}));
vi.mock(
  "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js",
  () => ({
    useNewRemoteSessionClientCallbackUrl: () => callback,
  }),
);
afterEach(() => {
  cleanup();
  callback.data.callbackUrl = "https://current.example/callback";
  callback.isError = false;
  callback.refetch.mockClear();
});

it("disables an external action even when its URL is known", () => {
  render(
    <ExternalAction
      title="Open app"
      label="Open Okta"
      href="https://example.okta.com"
      disabled
    />,
  );
  expect(screen.queryByRole("link", { name: "Open Okta" })).toBeNull();
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Open Okta" })
      .disabled,
  ).toBe(true);
});
function SavedCredentials({ provider }: { provider: "slack" | "github" }) {
  const [s, dispatch] = useReducer(reduce, {
    ...initialState(provider),
    step: "credentials",
    saved: true,
    authorized: true,
    tested: true,
  });
  return (
    <SetupContext
      value={{
        s,
        dispatch,
        live: connectionFixture(dispatch, {
          pending: null,
          error: null,
          errorStep: "save",
          toolCount: null,
          loading: false,
          savedClientId: "saved-app-id",
        }),
      }}
    >
      <ProviderTask serverName="Demo" />
    </SetupContext>
  );
}
describe("saved credentials", () => {
  it.each(["slack", "github"] as const)(
    "shows the full %s form disabled and enables replacement without revealing the secret",
    async (provider) => {
      const user = userEvent.setup();
      render(<SavedCredentials provider={provider} />);
      const clientId = screen.getByLabelText("Client ID") as HTMLInputElement;
      const secret = screen.getByLabelText("Client Secret") as HTMLInputElement;
      expect(clientId.disabled).toBe(true);
      expect(clientId.value).toBe("saved-app-id");
      expect(secret.disabled).toBe(true);
      expect(secret.type).toBe("password");
      expect(secret.value).toBe("••••••••");
      expect(screen.queryByRole("button", { name: "Show" })).toBeNull();
      expect(
        screen.getByText(`In ${provider === "github" ? "GitHub" : "Slack"}`),
      ).toBeDefined();
      await user.click(
        screen.getByRole("button", { name: "Update credentials" }),
      );
      expect(clientId.disabled).toBe(false);
      expect(clientId.value).toBe("saved-app-id");
      expect(secret.disabled).toBe(false);
      expect(secret.value).toBe("");
      expect(screen.getByRole("button", { name: "Show" })).toBeDefined();
    },
  );
});

it.each([false, true])(
  "uses the callback for the actual retained/replacement client (saved=%s)",
  (saved) => {
    const initial = initialState("slack");
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{
          s: {
            ...initial,
            step: "app",
            saved,
            values: { ...initial.values, appChoice: "existing" },
          },
          dispatch,
          live: connectionFixture(dispatch, {
            pending: null,
            error: null,
            errorStep: "save",
            toolCount: null,
            loading: false,
            callbackUrl: "https://previous.example/callback",
          }),
        }}
      >
        <ProviderTask serverName="Slack" />
      </SetupContext>,
    );
    expect(screen.getByLabelText("Redirect URL").getAttribute("value")).toBe(
      saved
        ? "https://previous.example/callback"
        : "https://current.example/callback",
    );
  },
);

it.each(["new", "existing"])(
  "uses the real callback and org-owned GitHub app settings (%s)",
  (appChoice) => {
    const initial = initialState("github");
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{
          s: {
            ...initial,
            step: "app",
            values: { ...initial.values, org: "example-org", appChoice },
          },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ProviderTask serverName="GitHub" />
      </SetupContext>,
    );
    expect(
      screen.getByLabelText("Authorization callback URL").getAttribute("value"),
    ).toBe("https://current.example/callback");
    expect(
      screen
        .getByRole("link", { name: "Open GitHub settings" })
        .getAttribute("href"),
    ).toBe(
      "https://github.com/organizations/example-org/settings/applications",
    );
    expect(screen.getByText("Enable Device Flow")).toBeDefined();
    expect(screen.getByText(/off\./)).toBeDefined();
  },
);

it.each(["all", "read"])(
  "keeps scopes and callback consistent across Slack app instructions for %s access",
  (access) => {
    const initial = initialState("slack");
    const dispatch = vi.fn<() => void>();
    const expected = scopesFor({ values: { access } });
    const content = (appChoice: string) => (
      <SetupContext
        value={{
          s: {
            ...initial,
            step: "app",
            values: { ...initial.values, appChoice, access },
          },
          dispatch,
          live: connectionFixture(dispatch),
        }}
      >
        <ProviderTask serverName="Slack" />
      </SetupContext>
    );
    const view = render(content("new"));
    const manifest = JSON.parse(
      view.container.querySelector("pre")!.textContent!,
    );
    const href = screen
      .getByRole("link", { name: /Create Slack app/ })
      .getAttribute("href")!;
    expect(
      JSON.parse(new URL(href).searchParams.get("manifest_json")!),
    ).toEqual(manifest);
    expect(manifest.oauth_config.scopes.user).toEqual(expected);
    expect(manifest.oauth_config.redirect_urls).toEqual([
      "https://current.example/callback",
    ]);
    if (access === "read")
      expect(expected.some((scope) => scope.endsWith(":write"))).toBe(false);
    else expect(expected).toContain("chat:write");
    view.rerender(content("existing"));
    expect(
      [...view.container.querySelectorAll("code")].map((el) => el.textContent),
    ).toEqual(expected);
    expect(screen.getByLabelText("Redirect URL").getAttribute("value")).toBe(
      manifest.oauth_config.redirect_urls[0],
    );
  },
);

function LatticeFixture({ step }: { step: string }) {
  const [s, dispatch] = useReducer(reduce, {
    ...initialState("lattice"),
    step,
  });
  return (
    <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
      <ProviderTask serverName="Lattice" />
    </SetupContext>
  );
}

describe("Lattice setup tasks", () => {
  it("makes the exact callback prominent and lists every scope", () => {
    render(<LatticeFixture step="app" />);
    expect(screen.getByLabelText("Redirect URL").getAttribute("value")).toBe(
      "https://current.example/callback",
    );
    expect(
      screen.getByText(/most common cause of sign-in failures/),
    ).toBeDefined();
    expect(screen.getByText("Done, I've copied my credentials")).toBeDefined();
    expect(screen.getByText("Add", { exact: true })).toBeDefined();
    expect(screen.getByText("Complete", { exact: true })).toBeDefined();
    expect(
      screen.getByText(/Lattice integrations are disabled by default/),
    ).toBeDefined();
    expect(
      screen.getByText(/Admin → Platform → MCP Integrations/),
    ).toBeDefined();
    expect(screen.getByText("Allowed")).toBeDefined();
    expect(screen.getByText("offline_access")).toBeDefined();
    expect(screen.getByText("mcp:updates.write")).toBeDefined();
  });

  it.each([false, true])(
    "shows callback %s state and retries errors",
    async (failed) => {
      callback.data.callbackUrl = "";
      callback.isError = failed;
      const user = userEvent.setup();
      render(<LatticeFixture step="app" />);
      if (failed) {
        await user.click(screen.getByRole("button", { name: "Retry" }));
        expect(callback.refetch).toHaveBeenCalledOnce();
      } else {
        expect(screen.getByText(/Loading redirect URL/)).toBeDefined();
      }
    },
  );

  it("collects a Client ID without rendering a secret field", () => {
    render(<LatticeFixture step="credentials" />);
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    expect(screen.queryByLabelText("Client Secret")).toBeNull();
    expect(screen.getByText(/client secret is optional/i)).toBeDefined();
  });
});

function SalesforceFixture({
  step,
  integration = "native",
  salesforceServer = "sobject-reads",
  salesforceDomain = "",
  saved = false,
  savedCallbackUrl,
  savedTokenEndpointAuthMethod,
}: {
  step: string;
  integration?: string;
  salesforceServer?: string;
  salesforceDomain?: string;
  saved?: boolean;
  savedCallbackUrl?: string;
  savedTokenEndpointAuthMethod?: string;
}) {
  const [s, dispatch] = useReducer(reduce, {
    ...initialState("salesforce"),
    step,
    saved,
    values: {
      ...initialState("salesforce").values,
      integration,
      salesforceServer,
      salesforceDomain,
    },
  });
  return (
    <SetupContext
      value={{
        s,
        dispatch,
        live: connectionFixture(dispatch, {
          callbackUrl: savedCallbackUrl,
          savedTokenEndpointAuthMethod,
        }),
      }}
    >
      <ProviderTask serverName="Salesforce" />
      <button onClick={() => dispatch({ type: "next" })}>Continue</button>
    </SetupContext>
  );
}
it("offers the documented org types and seven native servers", async () => {
  const user = userEvent.setup();
  render(<SalesforceFixture step="choices" />);
  expect(screen.getByRole("radio", { name: "Production" })).toBeDefined();
  expect(screen.getByRole("radio", { name: "Sandbox" })).toBeDefined();
  expect(
    screen.getAllByRole("option").map((option) => option.textContent),
  ).toEqual([
    "SObject Reads",
    "SObject Mutations",
    "SObject Deletes",
    "SObject All",
    "Data 360",
    "Headless 360 (Beta)",
    "Tableau Next",
  ]);
  expect(
    screen.queryByRole("group", { name: "Salesforce connection" }),
  ).toBeNull();
  expect(screen.queryByRole("group", { name: "Setup method" })).toBeNull();
  expect(screen.queryByLabelText("Salesforce instance URL")).toBeNull();
  await user.selectOptions(
    screen.getByLabelText("Salesforce server"),
    "sobject-mutations",
  );
  await user.click(screen.getByText("Sandbox", { exact: true }));
  await user.click(screen.getByText("View selected endpoint"));
  expect(
    screen.getByText(
      "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-mutations",
    ),
  ).toBeDefined();
});
it("guides agent registration in the Headless Toolkit App", () => {
  render(<SalesforceFixture step="app" />);
  expect(screen.getByText("Headless Toolkit App")).toBeDefined();
  expect(
    screen.getByRole("link", { name: "Open registration instructions" }),
  ).toBeDefined();
  expect(
    screen.getByText(/register this MCP client as a third-party agent/),
  ).toBeDefined();
  expect(screen.getByText(/Manage Headless Toolkit/)).toBeDefined();
  expect(screen.getByText(/usage-based billing/)).toBeDefined();
  expect(screen.getByText(/provider \(hosted\) client/)).toBeDefined();
  expect(screen.getByLabelText("Redirect URL")).toHaveProperty(
    "value",
    "https://current.example/callback",
  );
  expect(screen.queryByText("New External Client App")).toBeNull();
});
it("validates My Domain before opening the app setup in that org", async () => {
  const user = userEvent.setup();
  render(<SalesforceFixture step="salesforce-org" />);
  const input = screen.getByLabelText("Salesforce Domain (optional)");
  await user.type(input, "example.salesforce.com.evil.test");
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByText(/Enter your production org’s Current My Domain URL/),
  ).toBeDefined();
  await user.clear(input);
  await user.type(input, "https://example.my.salesforce.com/");
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByRole("link", {
      name: "Open org preparation instructions",
    }),
  ).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByRole("link", { name: "Open Salesforce" }).getAttribute("href"),
  ).toBe("https://example.my.salesforce.com");
});
it("corrects a pasted Developer Edition Setup URL in the domain field", async () => {
  const user = userEvent.setup();
  render(<SalesforceFixture step="salesforce-org" />);
  const input = screen.getByLabelText("Salesforce Domain (optional)");
  await user.click(input);
  await user.paste(
    "https://example-dev-ed.develop.my.salesforce-setup.com/lightning/setup/SetupOneHome/home",
  );
  await user.tab();
  expect(input).toHaveProperty(
    "value",
    "https://example-dev-ed.develop.my.salesforce.com",
  );
  await user.click(screen.getByRole("button", { name: "Continue" }));
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByRole("link", { name: "Open Salesforce" }).getAttribute("href"),
  ).toBe("https://example-dev-ed.develop.my.salesforce.com");
});
it("keeps standard production login when My Domain is blank", async () => {
  const user = userEvent.setup();
  render(<SalesforceFixture step="salesforce-org" />);
  await user.click(screen.getByRole("button", { name: "Continue" }));
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByRole("link", { name: "Open Salesforce" }).getAttribute("href"),
  ).toBe("https://login.salesforce.com");
});
it("offers domain correction for an invalid Salesforce domain", async () => {
  const user = userEvent.setup();
  render(
    <SalesforceFixture
      step="app"
      salesforceDomain="example--uat.sandbox.my.salesforce.com"
    />,
  );
  expect(
    screen.getByRole("button", { name: "Open Salesforce" }),
  ).toHaveProperty("disabled", true);
  await user.click(
    screen.getByRole("button", { name: "Review Salesforce domain" }),
  );
  expect(screen.getByLabelText("Salesforce Domain (optional)")).toHaveProperty(
    "value",
    "example--uat.sandbox.my.salesforce.com",
  );
});
it("shows the new-client redirect URL during replacement registration", () => {
  render(
    <SalesforceFixture
      step="app"
      saved
      savedCallbackUrl="https://old.example/callback"
    />,
  );
  expect(screen.getByLabelText("Redirect URL")).toHaveProperty(
    "value",
    "https://current.example/callback",
  );
  expect(screen.getByText("mcp_api")).toBeDefined();
  expect(screen.getByText("refresh_token")).toBeDefined();
  expect(screen.queryByDisplayValue("https://old.example/callback")).toBeNull();
});
it.each(["choices", "activation"])(
  "warns that Headless 360 is retiring on the %s step",
  (step) => {
    render(<SalesforceFixture step={step} salesforceServer="headless-360" />);
    expect(
      screen.getByText(/Salesforce will retire Headless 360 on March 8, 2027/),
    ).toBeDefined();
  },
);
it("requires the registered agent Consumer Key and Consumer Secret", async () => {
  const user = userEvent.setup();
  render(<SalesforceFixture step="credentials" />);
  expect(screen.getByLabelText("Consumer Key")).toBeDefined();
  expect(screen.getByLabelText("Consumer Secret")).toBeDefined();
  await user.type(screen.getByLabelText("Consumer Key"), "consumer-key");
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(screen.getByText("Enter Consumer Secret.")).toBeDefined();
});
it("does not invent a saved secret for legacy key-only clients", () => {
  render(
    <SalesforceFixture
      step="credentials"
      saved
      savedTokenEndpointAuthMethod="none"
    />,
  );
  expect(screen.queryByLabelText("Consumer Secret")).toBeNull();
  expect(screen.getByText(/legacy Consumer Key-only flow/)).toBeDefined();
  expect(
    screen.getByRole("button", { name: "Update credentials" }),
  ).toBeDefined();
});
it("shows invalid SObject selection from credentials and offers correction", async () => {
  const user = userEvent.setup();
  render(
    <SalesforceFixture step="credentials" salesforceServer="unsupported" />,
  );
  await user.type(screen.getByLabelText("Consumer Key"), "consumer-key");
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(
    screen.getByText("Choose a documented Salesforce server and environment."),
  ).toBeDefined();
  await user.click(
    screen.getByRole("button", { name: "Review connection choices" }),
  );
  expect(screen.getByLabelText("Salesforce server")).toBeDefined();
  expect(screen.queryByLabelText("Consumer Key")).toBeNull();
});
it.each([
  ["salesforce", "app", "redirect URL"],
  ["github", "app", "authorization callback URL"],
  ["slack", "app", "redirect URL"],
] as const)(
  "shows callback loading, failure and retry consistently for %s",
  async (provider, step, label) => {
    callback.data.callbackUrl = "";
    const user = userEvent.setup();
    const s = { ...initialState(provider), step };
    const dispatch = vi.fn<(action: Action) => void>();
    const task = (
      <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
        <ProviderTask serverName="Demo" />
      </SetupContext>
    );
    const view = render(task);
    expect(screen.getByText(`Loading ${label}…`)).toBeDefined();
    callback.isError = true;
    view.rerender(
      <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
        <ProviderTask serverName="Demo" />
      </SetupContext>,
    );
    expect(screen.getByText(`Couldn’t load the ${label}.`)).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(callback.refetch).toHaveBeenCalledOnce();
  },
);

describe("Snowflake instructions", () => {
  it("keeps SQL workspace instructions on their own step without input fields", () => {
    const account = task("account");
    expect(screen.queryByText(/Projects → Workspaces/)).toBeNull();
    account.unmount();
    task("workspace");
    expect(screen.getByText("Projects → Workspaces")).toBeDefined();
    expect(screen.getByText("SQL File")).toBeDefined();
    expect(screen.getByText(/Choose an available warehouse/)).toBeDefined();
    expect(screen.queryByRole("textbox")).toBeNull();
  });
  it("normalizes a pasted account URL to its hostname when leaving the field", async () => {
    function Account() {
      const [s, dispatch] = useReducer(reduce, {
        ...initialState("snowflake"),
        step: "account",
      });
      return (
        <SetupContext
          value={{ s, dispatch, live: connectionFixture(dispatch) }}
        >
          <ProviderTask serverName="Snowflake" />
        </SetupContext>
      );
    }
    const user = userEvent.setup();
    render(<Account />);
    const input = screen.getByLabelText("Public Account/Server URL");
    await user.click(input);
    await user.paste("https://EXAMPLE-ACCOUNT.snowflakecomputing.com/");
    await user.tab();
    expect(input).toHaveProperty(
      "value",
      "example-account.snowflakecomputing.com",
    );
  });
  function task(
    step: string,
    values = {},
    saved = false,
    errors: State["errors"] = {},
  ) {
    const initial = initialState("snowflake"),
      dispatch = vi.fn<() => void>();
    return render(
      <SetupContext
        value={{
          s: {
            ...initial,
            step,
            saved,
            errors,
            values: { ...initial.values, ...values },
          },
          dispatch,
          live: connectionFixture(dispatch, {
            loading: false,
            callbackUrl: "https://retained.example/callback",
          }),
        }}
      >
        <ProviderTask serverName="Snowflake" />
      </SetupContext>,
    );
  }

  it("uses the approved shared plan card before collecting account details", () => {
    task("begin");
    expect(
      screen.getByRole("heading", {
        name: "Let’s connect Snowflake to Speakeasy.",
      }),
    ).toBeDefined();
    expect(
      screen.getByText("Check permissions and region availability"),
    ).toBeDefined();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByText("Identity")).toBeNull();
  });

  it("routes credentials to the Snowflake SQL and required fields", () => {
    const { container } = task("credentials", {
      oauthIntegration: "EXAMPLE_OAUTH",
    });
    expect(
      container.querySelector('[data-sql="credentials"]')?.textContent,
    ).toContain("SYSTEM$SHOW_OAUTH_CLIENT_SECRETS('EXAMPLE_OAUTH')");
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    expect(screen.getByLabelText("Client Secret")).toBeDefined();
  });
  it("shows invalid connection recovery on the credentials step", () => {
    const state = { ...initialState("snowflake"), step: "credentials" };
    task("credentials", {}, false, validate(state));
    expect(
      screen.getByText(/Review the Snowflake account and server details/),
    ).toBeDefined();
    expect(
      screen.getByRole("button", { name: "Review account" }),
    ).toBeDefined();
    expect(
      screen.getByRole("button", { name: "Review server details" }),
    ).toBeDefined();
  });
  it("keeps creation instructions visible while incomplete SQL cannot be copied", () => {
    const { container } = task("create", {
      creatorRole: "EXAMPLE_CREATOR",
      database: "",
      schema: "",
      serverName: "",
    });
    expect(container.querySelector("[data-sql]")).not.toBeNull();
    expect(screen.getByRole("button", { name: "Copy SQL" })).toHaveProperty(
      "disabled",
      true,
    );
    expect(
      screen.getByText(/Copy the SQL below into your SQL file/),
    ).toBeDefined();
  });

  it.each([
    ["creator", "Grant access"],
    ["access", "4. Assign the role and user defaults"],
    ["oauth", "Create the integration in Snowflake"],
  ])(
    "keeps %s instructions visible before inputs are filled",
    (step, heading) => {
      task(step, {
        creatorRole: "",
        accessRole: "",
        warehouse: "",
        users: "",
        oauthIntegration: "",
      });
      expect(screen.getByRole("heading", { name: heading })).toBeDefined();
      for (const button of screen.getAllByRole("button", { name: "Copy SQL" }))
        expect(button).toHaveProperty("disabled", true);
      for (const summary of screen.getAllByText("View SQL"))
        expect(summary.closest("details")).toHaveProperty("open", false);
    },
  );

  it.each([false, true])(
    "keeps OAuth instructions visible during callback recovery (failed=%s)",
    (failed) => {
      callback.data.callbackUrl = "";
      callback.isError = failed;
      const { container } = task("oauth", {
        oauthIntegration: "EXAMPLE_OAUTH",
      });
      expect(container.querySelector('[data-sql="oauth"]')).not.toBeNull();
      expect(
        screen.queryByText("Create the integration in Snowflake"),
      ).not.toBeNull();
      expect(screen.getByRole("button", { name: "Copy SQL" })).toHaveProperty(
        "disabled",
        true,
      );
      expect(
        screen.getByText(
          failed ? /Couldn’t load the callback URL/ : /Loading callback URL/,
        ),
      ).toBeDefined();
    },
  );
  it.each([false, true])("uses the actual callback (saved=%s)", (saved) => {
    const { container } = task(
      "oauth",
      { oauthIntegration: "SPEAKEASY_OAUTH" },
      saved,
    );
    const text = container.querySelector('[data-sql="oauth"]')?.textContent;
    expect(text).toContain(
      saved
        ? "https://retained.example/callback"
        : "https://current.example/callback",
    );
    expect(text).toContain("OAUTH_CLIENT_TYPE = 'CONFIDENTIAL'");
  });
});

it.each([
  ["github", "GitHub", "permission to manage OAuth apps"],
  ["slack", "Slack", "permission to manage an app"],
  ["salesforce", "Salesforce", "Manage Headless Toolkit permission"],
] as const)(
  "uses the shared setup-plan card with %s content",
  (provider, name, requirement) => {
    const s = { ...initialState(provider), step: "begin" };
    const dispatch = vi.fn<(action: Action) => void>();
    render(
      <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
        <ProviderTask serverName={name} />
      </SetupContext>,
    );
    const heading = screen.getByRole("heading", {
      name: `Let’s connect ${name} to Speakeasy.`,
    });
    expect(heading).toBeDefined();
    expect(screen.getByText(requirement, { exact: false })).toBeDefined();
    if (provider === "salesforce") {
      expect(
        screen.getByText("register an agent in the Headless Toolkit App", {
          exact: false,
        }),
      ).toBeDefined();
      expect(
        screen.queryByText("Using an existing app or an IP allowlist?"),
      ).toBeNull();
      expect(screen.queryByText("Organization approval and SSO")).toBeNull();
    }
  },
);

it("explains why Open Okta is disabled on hover and keyboard focus", async () => {
  const { TooltipProvider } = await import("@/components/ui/Tooltip");
  const dispatch = vi.fn<() => void>();
  const s = { ...initialState("okta"), step: "app" };
  render(
    <TooltipProvider delayDuration={0}>
      <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
        <ProviderTask serverName="Okta" />
      </SetupContext>
    </TooltipProvider>,
  );
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Open Okta" })
      .disabled,
  ).toBe(true);
  const user = userEvent.setup();
  const trigger = screen.getByRole("group", { name: "Open Okta unavailable" });
  await user.hover(trigger);
  expect((await screen.findByRole("tooltip")).textContent).toContain(
    "Enter a valid Okta organization URL",
  );
  await user.unhover(trigger);
  trigger.focus();
  expect((await screen.findByRole("tooltip")).textContent).toContain(
    "Okta organization step",
  );
});

function OktaTaskFixture({
  step,
  appType = "web",
  appChoice = "new",
  saved = false,
}: {
  step: string;
  appType?: string;
  appChoice?: string;
  saved?: boolean;
}) {
  const dispatch = vi.fn<() => void>();
  const s = initialState("okta");
  Object.assign(s.values, {
    oktaOrg: "https://example.okta.com",
    oktaAppType: appType,
    appChoice,
  });
  return (
    <SetupContext
      value={{
        s: { ...s, step, saved },
        dispatch,
        live: connectionFixture(dispatch),
      }}
    >
      <ProviderTask serverName="Okta" />
    </SetupContext>
  );
}

it("directs admins to Okta for Managed MCP Server enablement", () => {
  render(<OktaTaskFixture step="enable" />);
  expect(screen.getByText(/Contact your Okta account team/)).toBeDefined();
  expect(
    screen.getByRole("link", {
      name: "Review Okta Managed MCP Server requirements",
    }),
  ).toHaveProperty(
    "href",
    "https://help.okta.com/mcp/en-us/content/topics/mcpserver/mcpserver.htm",
  );
  expect(screen.queryByText(/Settings → Features/)).toBeNull();
});

it.each(["web", "native"])(
  "shows only the chosen %s app creation or editing instructions",
  (appType) => {
    const view = render(<OktaTaskFixture step="app" appType={appType} />);
    expect(screen.getByText("Create App Integration")).toBeDefined();
    expect(screen.getByLabelText("Sign-in redirect URI")).toHaveProperty(
      "value",
      "https://current.example/callback",
    );
    const application =
      appType === "web" ? "Web Application" : "Native Application";
    const alternative =
      appType === "web" ? "Native Application" : "Web Application";
    const creation = within(screen.getByText("In Okta").parentElement!);
    expect(creation.getByText(application)).toBeDefined();
    expect(creation.queryByText(alternative)).toBeNull();
    expect(creation.getByText("Authorization code")).toBeDefined();
    expect(screen.getByLabelText("App integration name")).toHaveProperty(
      "value",
      "Speakeasy AI Control Plane – Okta MCP",
    );
    const fields = [...view.container.querySelectorAll<HTMLElement>("input")];
    expect(
      fields.indexOf(screen.getByLabelText("App integration name")),
    ).toBeLessThan(
      fields.indexOf(screen.getByLabelText("Sign-in redirect URI")),
    );
    const instructions =
      screen.getByText("In Okta").parentElement!.textContent!;
    expect(instructions.indexOf("In Assignments, select")).toBeGreaterThan(-1);
    expect(instructions.indexOf("In Assignments, select")).toBeLessThan(
      instructions.indexOf("Save the app."),
    );
    view.rerender(
      <OktaTaskFixture step="app" appType={appType} appChoice="existing" />,
    );
    expect(screen.queryByText("Create App Integration")).toBeNull();
    expect(screen.queryByText("App integration name")).toBeNull();
    expect(screen.queryByLabelText("App integration name")).toBeNull();
    expect(screen.getByText(/Keep any redirect URIs/)).toBeDefined();
    const editing = within(screen.getByText("In Okta").parentElement!);
    expect(editing.getByText(application)).toBeDefined();
    expect(editing.queryByText(alternative)).toBeNull();
    expect(screen.queryByText(/select the people or groups/)).toBeNull();
  },
);

it("guides granting scopes in Okta without collecting or copying them", () => {
  render(<OktaTaskFixture step="permissions" />);
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("button", { name: /copy/i })).toBeNull();
  const instructions = within(screen.getByText("In Okta").parentElement!);
  expect(
    instructions.getAllByRole("listitem").map((item) => item.textContent),
  ).toEqual([
    "Select the Okta API Scopes tab.",
    "Click Grant for the API scopes required by the tools you want to use.",
    "Go to the General tab and confirm that Proof Key for Code Exchange (PKCE) is selected.",
  ]);
  expect(
    screen
      .getByRole("link", { name: "Find the API scopes for your tools" })
      .getAttribute("href"),
  ).toContain("scope-based-tool-loading");
});

it("keeps later assignment instructions only for existing Okta apps", () => {
  const view = render(
    <OktaTaskFixture step="permissions" appChoice="existing" />,
  );
  expect(screen.getByRole("heading", { name: "Assign people" })).toBeDefined();
  expect(screen.getByText(/Assign the people or groups/)).toBeDefined();
  view.rerender(<OktaTaskFixture step="permissions" appChoice="new" />);
  expect(screen.queryByRole("heading", { name: "Assign people" })).toBeNull();
  expect(screen.queryByText(/Assign the people or groups/)).toBeNull();
});

it.each(["web", "native"])(
  "shows %s credentials and hides instructions after saving",
  (appType) => {
    const view = render(
      <OktaTaskFixture step="credentials" appType={appType} />,
    );
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    if (appType === "web") {
      expect(screen.getByLabelText("Client Secret")).toBeDefined();
      expect(screen.getByText("Client Credentials")).toBeDefined();
    } else {
      expect(screen.queryByLabelText("Client Secret")).toBeNull();
      expect(screen.queryByText(/client secret/i)).toBeNull();
    }
    view.rerender(
      <OktaTaskFixture step="credentials" appType={appType} saved />,
    );
    expect(screen.queryByText("In Okta")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Update credentials" }),
    ).toBeDefined();
  },
);

describe("BambooHR setup tasks", () => {
  it("describes the current AI Connectors gate and broader enforcement guidance", () => {
    const state = { ...initialState("bamboohr"), step: "enable" };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="BambooHR" />
      </SetupContext>,
    );
    expect(
      screen.getByText(/requires AI Connectors for its built-in Claude/),
    ).toBeTruthy();
    expect(screen.getByText(/recommends planning for this gate/)).toBeTruthy();
    expect(screen.getByText(/Settings → Apps/)).toBeTruthy();
    expect(screen.getByText(/existing BambooHR access levels/)).toBeTruthy();
  });

  it.each([
    ["query", false, "https://current.example/callback"],
    ["live saved-client", true, "https://saved.example/callback"],
  ] as const)(
    "shows the %s callback for app configuration",
    (_source, saved, expected) => {
      const state = { ...initialState("bamboohr"), step: "app", saved };
      const dispatch = vi.fn<() => void>();
      render(
        <SetupContext
          value={{
            s: state,
            dispatch,
            live: connectionFixture(dispatch, {
              callbackUrl: "https://saved.example/callback",
            }),
          }}
        >
          <ProviderTask serverName="BambooHR" />
        </SetupContext>,
      );
      expect(screen.getByLabelText("Redirect URI")).toHaveProperty(
        "value",
        expected,
      );
    },
  );

  it("collects administrator-selected entity scopes with the documented default", () => {
    const state = {
      ...initialState("bamboohr"),
      step: "app",
      configChanged: true,
    };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="BambooHR" />
      </SetupContext>,
    );
    expect(screen.getByLabelText("Entity scopes")).toHaveProperty(
      "value",
      "employees",
    );
    expect(screen.getAllByText(/offline_access/).length).toBeGreaterThan(0);
    expect(screen.getByText(/Scopes changed/)).toBeTruthy();
  });

  it("links back to the account when credentials lack a tenant", async () => {
    const state = {
      ...initialState("bamboohr"),
      step: "credentials",
      errors: { bambooHRSubdomain: "Enter a valid BambooHR subdomain." },
    };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="BambooHR" />
      </SetupContext>,
    );
    expect(screen.getByText("Enter a valid BambooHR subdomain.")).toBeTruthy();
    await userEvent.click(
      screen.getByRole("button", { name: "Review account" }),
    );
    expect(dispatch).toHaveBeenCalledWith({
      type: "goto",
      step: "organization",
      correction: true,
    });
  });

  it("links back to entity scopes when credentials have an invalid selection", async () => {
    const state = {
      ...initialState("bamboohr"),
      step: "credentials",
      errors: {
        bambooHREntityScopes: "Enter at least one entity scope.",
      },
    };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="BambooHR" />
      </SetupContext>,
    );
    expect(screen.getByText("Enter at least one entity scope.")).toBeTruthy();
    await userEvent.click(
      screen.getByRole("button", { name: "Review entity scopes" }),
    );
    expect(dispatch).toHaveBeenCalledWith({
      type: "goto",
      step: "app",
      correction: true,
    });
  });
});

describe("Greenhouse setup tasks", () => {
  it("uses the generated callback URL in an exact redirect pattern", () => {
    const state = { ...initialState("greenhouse"), step: "client" };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="Greenhouse" />
      </SetupContext>,
    );
    expect(
      screen.getByText(/sets up the OAuth client automatically/),
    ).toBeTruthy();
    expect(screen.getByText(/Site Admin must allow this client/)).toBeTruthy();
    expect(screen.queryByText(/dynamic client registration after/)).toBeNull();
    expect(screen.getByText("Dev Center → MCP Access → Clients")).toBeTruthy();
    expect(
      screen.getByText(/These settings apply across the organization/),
    ).toBeTruthy();
    expect(
      screen.getByText(/You do not need to change any scopes/),
    ).toBeTruthy();
    expect(screen.queryByText(/Keep write scopes off/)).toBeNull();
    expect(
      screen.getByDisplayValue("^https://current\\.example/callback$"),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Open Greenhouse setup instructions" })
        .getAttribute("href"),
    ).toBe(
      "https://support.greenhouse.io/hc/en-us/articles/52096319906971-Set-up-Greenhouse-MCP-with-supported-AI-tools",
    );
  });
});

describe("NetSuite setup tasks", () => {
  function renderTask(step: string, accountId = "123456-sb1") {
    const dispatch = vi.fn<() => void>();
    const state = initialState("netsuite");
    state.step = step;
    state.values.netSuiteAccountId = accountId;
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="NetSuite" />
      </SetupContext>,
    );
  }

  it("names the required account features and role permissions", () => {
    renderTask("prepare");
    for (const label of [
      "Server SuiteScript",
      "OAUTH 2.0",
      "REST Web Services",
      "MCP Server Connection",
      "Log in using OAuth 2.0 Access Tokens",
    ]) {
      expect(screen.getAllByText(label).length).toBeGreaterThan(0);
    }
    expect(
      screen
        .getByRole("link", { name: "Open NetSuite MCP documentation" })
        .getAttribute("href"),
    ).toBe(
      "https://docs.oracle.com/en/cloud/saas/netsuite/ns-online-help/section_0714080625.html",
    );
  });

  it("shows the normalized fixed Standard Tools endpoint", () => {
    renderTask("account", "123456_SB1");
    expect(screen.getByLabelText("MCP server URL")).toHaveProperty(
      "value",
      "https://123456-sb1.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools",
    );
  });

  it("guides public Authorization Code with PKCE without DCR or a client secret", () => {
    renderTask("app");
    expect(screen.getByText(/Public Client/)).toBeTruthy();
    expect(screen.getByText(/Dynamic Client Registration/)).toBeTruthy();
    expect(screen.getByLabelText("Redirect URI")).toHaveProperty(
      "value",
      "https://current.example/callback",
    );
    expect(
      screen.getAllByText(/NetSuite AI Connector Service/).length,
    ).toBeGreaterThan(0);
    expect(screen.queryByLabelText("Client Secret")).toBeNull();
  });

  it("collects only the public client ID and documents the mcp scope", () => {
    renderTask("credentials");
    expect(screen.getByLabelText("Client ID")).toBeTruthy();
    expect(screen.queryByLabelText("Client Secret")).toBeNull();
    expect(screen.getByText(/public client uses PKCE/)).toBeTruthy();
    expect(screen.getByText(/mcp/)).toBeTruthy();
  });
});

describe("Clay setup tasks", () => {
  it("guides an admin through the dynamic client policy without claiming automation", () => {
    const state = { ...initialState("clay"), step: "access" };
    const dispatch = vi.fn<() => void>();
    render(
      <SetupContext
        value={{ s: state, dispatch, live: connectionFixture(dispatch) }}
      >
        <ProviderTask serverName="Clay" />
      </SetupContext>,
    );
    expect(screen.getByText(/Agent users/)).toBeTruthy();
    expect(screen.getAllByText(/Unknown/).length).toBeGreaterThan(0);
    expect(
      screen.getByText(/blocks both new sign-ins and token refresh/),
    ).toBeTruthy();
    expect(screen.getByText(/do not register a client manually/)).toBeTruthy();
    expect(screen.getByText(/matching enabled credential/)).toBeTruthy();
    expect(
      screen
        .getByRole("link", {
          name: /Clay’s MCP policy and registration guidance/,
        })
        .getAttribute("href"),
    ).toBe("https://university.clay.com/docs/connect-to-clay-mcp");
    expect(screen.getByText(/Retry-After/)).toBeTruthy();
    expect(
      screen.getByText(/Turn on a matching disabled credential/),
    ).toBeTruthy();
  });
});

function ThoughtSpotFixture({ step }: { step: string }) {
  const [s, dispatch] = useReducer(reduce, {
    ...initialState("thoughtspot"),
    step,
  });
  return (
    <SetupContext value={{ s, dispatch, live: connectionFixture(dispatch) }}>
      <ProviderTask serverName="ThoughtSpot" />
    </SetupContext>
  );
}

describe("ThoughtSpot setup", () => {
  it("renders exact registration settings and warns about the one-time secret", () => {
    render(<ThoughtSpotFixture step="app" />);
    expect(
      screen
        .getByRole("link", { name: "Open ThoughtSpot" })
        .getAttribute("href"),
    ).toBe("https://agent.thoughtspot.app/clients");
    expect(
      screen.getByDisplayValue("https://current.example/callback"),
    ).toBeDefined();
    expect(document.body.textContent).toContain("client_secret_basic");
    expect(document.body.textContent).toContain("Leave Scope blank");
    expect(document.body.textContent).toContain("authorization_code");
    expect(document.body.textContent).toMatch(
      /shows the client secret only once/i,
    );
    expect(document.body.textContent).toMatch(
      /does not currently publish protected-resource metadata/i,
    );
  });

  it("collects both one-time credentials before connect and test", () => {
    render(<ThoughtSpotFixture step="credentials" />);
    expect(screen.getByLabelText("Client ID")).toBeDefined();
    expect(screen.getByLabelText("Client Secret")).toBeDefined();
    expect(
      steps(initialState("thoughtspot")).map((step) => step.title),
    ).toEqual([
      "Setup plan",
      "Register OAuth client",
      "Enter app credentials",
      "Connect and test",
    ]);
  });
});
