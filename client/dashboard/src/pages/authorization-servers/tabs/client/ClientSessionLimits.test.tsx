import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ClientSessionLimits } from "./ClientSessionLimits";

const mutation = vi.hoisted(() => ({ mutate: vi.fn(), options: vi.fn() }));
const access = vi.hoisted(() => ({ canChange: true, resolved: true }));
const NOT_LINKED = { pending: false, failed: false, linked: false };
const chainingCheck = vi.hoisted(() => ({
  current: { pending: false, failed: false, linked: false },
  enabled: [] as boolean[],
  retry: vi.fn(),
}));

vi.mock("@/components/sessions/useSessionLengthAccess", () => ({
  SESSION_LIMITS_ADMIN_ONLY: "Only org admins can change these settings.",
  useSessionLengthAccess: () => access,
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock(
  "@gram/client/react-query/updateOrganizationRemoteSessionClient.js",
  () => ({
    useUpdateOrganizationRemoteSessionClientMutation: (options: unknown) => ({
      options: mutation.options(options),
      mutate: mutation.mutate,
      isPending: false,
    }),
  }),
);

vi.mock("./useIdentityChainingCheck", () => ({
  useIdentityChainingCheck: (
    _id: string,
    { enabled }: { enabled: boolean },
  ) => {
    chainingCheck.enabled.push(enabled);
    return { ...chainingCheck.current, retry: chainingCheck.retry };
  },
}));

afterEach(() => {
  cleanup();
  chainingCheck.current = { ...NOT_LINKED };
  chainingCheck.enabled = [];
  chainingCheck.retry.mockReset();
  mutation.mutate.mockReset();
  mutation.options.mockReset();
  access.canChange = true;
  access.resolved = true;
});

const HOUR = 3600;
const DAY = 24 * HOUR;

function client(overrides: Partial<RemoteSessionClient> = {}) {
  return {
    id: "rsc_1",
    clientId: "client-id",
    createdAt: new Date(0),
    updatedAt: new Date(0),
    credentialOwner: "subject",
    forwardClientName: false,
    grantTypes: null,
    legacyCallbackUrl: false,
    organizationId: "org_1",
    projectId: "",
    remoteSessionIssuerId: "rsi_1",
    userSessionIssuerIds: [],
    ...overrides,
  } as RemoteSessionClient;
}

const issuer = { name: "Acme Identity" } as RemoteSessionIssuer;

function inactivityInput(): HTMLInputElement {
  return screen.getByLabelText("Inactivity timeout") as HTMLInputElement;
}

function maximumInput(): HTMLInputElement {
  return screen.getByLabelText("Maximum session length") as HTMLInputElement;
}

function saveButton(): HTMLButtonElement {
  return screen.getByRole("button", {
    name: "Save changes",
  }) as HTMLButtonElement;
}

function openAdvanced(): void {
  fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
}

it("stays closed without limits and shows No limit when opened", () => {
  render(<ClientSessionLimits client={client()} issuer={issuer} />);
  expect(
    screen.queryByRole("textbox", { name: "Inactivity timeout" }),
  ).toBeNull();
  openAdvanced();
  expect(inactivityInput().value).toBe("");
  expect(inactivityInput().placeholder).toBe("No limit");
  expect(maximumInput().value).toBe("");
  expect(maximumInput().placeholder).toBe("No limit");
  expect(saveButton().disabled).toBe(true);
  expect(
    screen.getByText(/connection to Acme Identity after it goes unused/),
  ).toBeTruthy();
  expect(
    screen.getByText(/Acme Identity's own session rules still apply/),
  ).toBeTruthy();
});

it("opens when a limit is set and shows it in its largest unit", () => {
  render(
    <ClientSessionLimits
      client={client({ sessionMaximumDurationSeconds: 14 * DAY })}
      issuer={issuer}
    />,
  );
  expect(maximumInput().value).toBe("2");
  expect(inactivityInput().value).toBe("");
});

it("saves only the changed limit, in seconds", () => {
  render(
    <ClientSessionLimits
      client={client({ sessionMaximumDurationSeconds: 14 * DAY })}
      issuer={issuer}
    />,
  );
  fireEvent.change(inactivityInput(), { target: { value: "3" } });
  fireEvent.click(saveButton());
  expect(mutation.mutate).toHaveBeenCalledWith({
    request: {
      updateRemoteSessionClientForm: {
        id: "rsc_1",
        // A new field starts in days.
        sessionInactivityTimeoutSeconds: 3 * DAY,
      },
    },
  });
});

it("sends 0 to remove a limit that was set", () => {
  render(
    <ClientSessionLimits
      client={client({
        sessionInactivityTimeoutSeconds: 12 * HOUR,
        sessionMaximumDurationSeconds: 30 * DAY,
      })}
      issuer={issuer}
    />,
  );
  expect(inactivityInput().value).toBe("12");
  fireEvent.change(maximumInput(), { target: { value: "" } });
  fireEvent.click(saveButton());
  expect(mutation.mutate).toHaveBeenCalledWith({
    request: {
      updateRemoteSessionClientForm: {
        id: "rsc_1",
        sessionMaximumDurationSeconds: 0,
      },
    },
  });
});

it("refuses a limit under an hour", () => {
  render(<ClientSessionLimits client={client()} issuer={issuer} />);
  openAdvanced();
  fireEvent.change(maximumInput(), { target: { value: "0.01" } });
  expect(screen.getByText("Enter a duration of at least 1 hour.")).toBeTruthy();
  expect(saveButton().disabled).toBe(true);
  fireEvent.click(saveButton());
  expect(mutation.mutate).not.toHaveBeenCalled();
});

it("is read-only for members who aren't org admins", () => {
  access.canChange = false;
  render(
    <ClientSessionLimits
      client={client({ sessionInactivityTimeoutSeconds: DAY })}
      issuer={issuer}
    />,
  );
  expect(inactivityInput().disabled).toBe(true);
  expect(maximumInput().disabled).toBe(true);
  expect(
    screen.getByText("Only org admins can change these settings."),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
});

it("is read-only for a client an identity provider connection manages", () => {
  render(
    <ClientSessionLimits
      client={client({
        identityProviderConnectionId: "ipc_1",
        sessionInactivityTimeoutSeconds: DAY,
      })}
      issuer={undefined}
    />,
  );
  expect(inactivityInput().disabled).toBe(true);
  expect(
    screen.getByText(/An identity provider connection manages this client/),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
  expect(
    screen.getByText(/connection to the authorization server after/),
  ).toBeTruthy();
  expect(
    screen.getByText(/The authorization server's own session rules/),
  ).toBeTruthy();
});

it("refuses a malformed limit instead of removing the one that is set", () => {
  render(
    <ClientSessionLimits
      client={client({ sessionMaximumDurationSeconds: 30 * DAY })}
      issuer={issuer}
    />,
  );
  fireEvent.change(maximumInput(), { target: { value: "3o" } });
  expect(screen.getByText("Enter a number, such as 12 or 1.5.")).toBeTruthy();
  expect(saveButton().disabled).toBe(true);
  fireEvent.click(saveButton());
  expect(mutation.mutate).not.toHaveBeenCalled();
});

it("is read-only for a client identity chaining uses", () => {
  chainingCheck.current = { ...NOT_LINKED, linked: true };
  render(
    <ClientSessionLimits
      client={client({ sessionInactivityTimeoutSeconds: DAY })}
      issuer={issuer}
    />,
  );
  expect(inactivityInput().disabled).toBe(true);
  expect(maximumInput().disabled).toBe(true);
  expect(screen.getByText(/Identity chaining uses this client/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
});

it("keeps an unsaved edit when the saved limits change underneath it", () => {
  const before = client({
    sessionInactivityTimeoutSeconds: DAY,
    sessionMaximumDurationSeconds: 30 * DAY,
  });
  const { rerender } = render(
    <ClientSessionLimits client={before} issuer={issuer} />,
  );
  fireEvent.change(maximumInput(), { target: { value: "45" } });

  // Another admin changes both limits.
  rerender(
    <ClientSessionLimits
      client={{
        ...before,
        sessionInactivityTimeoutSeconds: 2 * DAY,
        sessionMaximumDurationSeconds: 60 * DAY,
      }}
      issuer={issuer}
    />,
  );
  // The clean field follows; the edited one keeps the unsent edit.
  expect(inactivityInput().value).toBe("2");
  expect(maximumInput().value).toBe("45");
});

it("takes the saved form of a limit once its save comes back", () => {
  const before = client({ sessionMaximumDurationSeconds: 30 * DAY });
  const { rerender } = render(
    <ClientSessionLimits client={before} issuer={issuer} />,
  );
  fireEvent.change(maximumInput(), { target: { value: "14" } });
  rerender(
    <ClientSessionLimits
      client={{ ...before, sessionMaximumDurationSeconds: 14 * DAY }}
      issuer={issuer}
    />,
  );
  expect(maximumInput().value).toBe("2");
  expect(screen.queryByRole("button", { name: "Discard" })).toBeNull();
});

it("keeps a draft while Advanced is closed and reopened", () => {
  render(
    <ClientSessionLimits
      client={client({ sessionMaximumDurationSeconds: 30 * DAY })}
      issuer={issuer}
    />,
  );
  fireEvent.change(maximumInput(), { target: { value: "45" } });
  act(() => openAdvanced());
  expect(
    screen.queryByRole("textbox", { name: "Maximum session length" }),
  ).toBeNull();
  act(() => openAdvanced());
  expect(maximumInput().value).toBe("45");
  expect(saveButton().disabled).toBe(false);
});

it("checks identity chaining only while Advanced is open", () => {
  render(<ClientSessionLimits client={client()} issuer={issuer} />);
  expect(chainingCheck.enabled.at(-1)).toBe(false);
  openAdvanced();
  expect(chainingCheck.enabled.at(-1)).toBe(true);
});

it("stays disabled while the identity-chaining check loads", () => {
  chainingCheck.current = { ...NOT_LINKED, pending: true };
  render(
    <ClientSessionLimits
      client={client({ sessionInactivityTimeoutSeconds: DAY })}
      issuer={issuer}
    />,
  );
  expect(inactivityInput().disabled).toBe(true);
  expect(maximumInput().disabled).toBe(true);
  expect(saveButton().disabled).toBe(true);
  expect(screen.queryByText(/identity chaining/)).toBeNull();
});

it("stays read-only and offers a retry when the identity-chaining check fails", () => {
  chainingCheck.current = { ...NOT_LINKED, failed: true };
  render(
    <ClientSessionLimits
      client={client({ sessionInactivityTimeoutSeconds: DAY })}
      issuer={issuer}
    />,
  );
  expect(inactivityInput().disabled).toBe(true);
  expect(maximumInput().disabled).toBe(true);
  expect(
    screen.getByText(
      "Couldn't check whether identity chaining uses this client, so these settings can't be changed right now.",
    ),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(chainingCheck.retry).toHaveBeenCalled();
});

it("never queues a save to replay once back online", () => {
  render(<ClientSessionLimits client={client()} issuer={issuer} />);
  expect(mutation.options.mock.lastCall?.[0]).toMatchObject({
    networkMode: "always",
  });
});
