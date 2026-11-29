import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { AllowedRedirectHostsSection } from "./AllowedRedirectHostsSection";
import { ClientAccessSection } from "./ClientAccessSection";
import { SessionLengthSection } from "./SessionLengthSection";

const mutations = vi.hoisted(() => ({
  organization: vi.fn(),
  project: vi.fn(),
  disabled: false,
  organizationError: null as Error | null,
}));

vi.mock(
  "@gram/client/react-query/updateOrganizationUserSessionIssuer.js",
  () => ({
    useUpdateOrganizationUserSessionIssuerMutation: () => ({
      mutate: mutations.organization,
      isPending: false,
      error: mutations.organizationError,
    }),
  }),
);
vi.mock("@gram/client/react-query/updateUserSessionIssuer.js", () => ({
  useUpdateUserSessionIssuerMutation: () => ({
    mutate: mutations.project,
    isPending: false,
    error: null,
  }),
}));
vi.mock("@gram/client/react-query/cimdClientPresets.js", () => ({
  useCimdClientPresets: () => ({
    isLoading: false,
    isError: false,
    data: {
      items: [
        {
          displayName: "Zed",
          clientIdMetadataUri: "https://zed.example/client.json",
          enabled: true,
          isPattern: false,
          vendorKey: "zed",
        },
      ],
    },
  }),
}));
vi.mock(
  "@gram/client/react-query/verifyUserSessionIssuerCimdClientURL.js",
  () => ({
    useVerifyUserSessionIssuerCimdClientURLMutation: () => ({
      mutate: vi.fn(),
      isPending: false,
    }),
  }),
);
vi.mock("./useOrganizationClients", () => ({
  useOrganizationClients: () => ({
    items: [],
    isLoading: false,
    isError: false,
    retry: vi.fn(),
    add: vi.fn(),
    adding: false,
    addError: null,
    clearAddError: vi.fn(),
    remove: vi.fn(),
    removing: false,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((state: { disabled: boolean }) => ReactNode);
  }) =>
    typeof children === "function"
      ? children({ disabled: mutations.disabled })
      : children,
}));

afterEach(() => {
  cleanup();
  mutations.organization.mockReset();
  mutations.project.mockReset();
  mutations.disabled = false;
  mutations.organizationError = null;
});

function issuer(projectId: string, mode = "open"): UserSessionIssuer {
  return {
    id: "usi_1",
    slug: "linear",
    projectId,
    projectName: projectId ? "Default" : "",
    sessionDurationHours: 24 * 14,
    clientIdMetadataAdmissionMode: mode,
  } as UserSessionIssuer;
}

function show(node: ReactNode) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      {node}
    </QueryClientProvider>,
  );
}

it("saves session length on its own through the organization for an organization-wide provider", () => {
  show(
    <SessionLengthSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["old.example.com"] }}
      editableProjectId="p_a"
    />,
  );
  const save = screen.getByRole("button", { name: "Save" });
  expect((save as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(screen.getByLabelText("Session length"), {
    target: { value: "3" },
  });
  fireEvent.click(save);
  expect(mutations.organization).toHaveBeenCalledWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        sessionDurationHours: 24 * 7 * 3,
      },
    },
  });
});

it("offers Known clients and Any client only, and warns before narrowing to known clients", () => {
  show(<ClientAccessSection issuer={issuer("p_a")} editableProjectId="p_a" />);
  expect(screen.getAllByRole("radio")).toHaveLength(2);
  expect(screen.queryByText(/can't sign in again/)).toBeNull();

  fireEvent.click(screen.getByLabelText("Known clients"));
  expect(screen.getByText(/can't sign in again/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "See all" }));
  expect(
    within(
      screen.getByRole("list", { name: "Allowed by Speakeasy" }),
    ).getByText("Zed"),
  ).toBeTruthy();
  fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
  expect(screen.getByRole("button", { name: "Add" })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(mutations.project).toHaveBeenCalledWith({
    request: {
      updateUserSessionIssuerForm: {
        id: "usi_1",
        clientIdMetadataAdmissionMode: "presets",
      },
    },
  });
});

it("selects neither option for a provider that refuses client documents", () => {
  show(
    <ClientAccessSection
      issuer={issuer("p_a", "disabled")}
      editableProjectId="p_a"
    />,
  );
  for (const radio of screen.getAllByRole("radio")) {
    expect(radio.getAttribute("data-state")).toBe("unchecked");
  }
  expect(screen.getByText(/each one registers itself/)).toBeTruthy();
});

it("shows another project's provider read-only and says where to change it", () => {
  show(<ClientAccessSection issuer={issuer("p_b", "presets")} />);
  expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Add" })).toBeNull();
  expect(
    screen.getByText(
      "Change this on the MCP Sign-in page of the Default project.",
    ),
  ).toBeTruthy();
});

const registeredClients = [
  {
    id: "1",
    name: "Client A",
    source: "dcr",
    hosts: ["a.example.com", "b.example.com"],
    hasUnsupportedRedirect: true,
  },
  {
    id: "2",
    name: "Client B",
    source: "cimd",
    hosts: ["a.example.com"],
    hasUnsupportedRedirect: false,
  },
  {
    id: "3",
    name: "Client C",
    source: "registered",
    hosts: ["b.example.com"],
    hasUnsupportedRedirect: false,
  },
];

it("selects distinct registered hosts, reports affected clients and sends only explicitly reviewed hosts", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={issuer("p_a")}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  const table = within(screen.getByRole("table"));
  expect(table.getAllByRole("row")).toHaveLength(3);
  expect(table.getAllByText("DCR")).toHaveLength(2);
  expect(table.getByText("CIMD")).toBeTruthy();
  expect(table.getByText("Registered")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  const a = dialog.getByRole("checkbox", {
    name: "a.example.com",
    checked: true,
  });
  expect(
    dialog.getByRole("checkbox", { name: "b.example.com", checked: true }),
  ).toBeTruthy();
  expect(
    dialog.getByText("1 registered client has a blocked redirect"),
  ).toBeTruthy();
  fireEvent.click(a);
  expect(dialog.getByText("1 of 2 selected").getAttribute("role")).toBe(
    "status",
  );
  expect(
    dialog
      .getByText(
        "1 registered client can’t finish signing in; 1 registered client has a blocked redirect",
      )
      .getAttribute("role"),
  ).toBeNull();
  const field = dialog.getByRole("textbox", { name: "Add a host" });
  fireEvent.change(field, { target: { value: "*.example.com" } });
  fireEvent.click(dialog.getByRole("button", { name: "Add" }));
  expect(field.getAttribute("aria-invalid")).toBe("true");
  fireEvent.change(field, {
    target: { value: "https://New.Example.com:8443/callback" },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(
    dialog.getByText("Add this host or clear the field first."),
  ).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Add" }));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(dialog.getByText("What changes")).toBeTruthy();
  expect(dialog.getByText("How matching works")).toBeTruthy();
  expect(
    dialog.getByText(/Dashboard Inspect sign-in also requires/),
  ).toBeTruthy();
  const changes = within(dialog.getByRole("list", { name: "Host changes" }));
  expect(changes.getAllByText("Allow")).toHaveLength(2);
  expect(changes.getByText("Blocked")).toBeTruthy();
  expect(mutations.project).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: "Back" }));
  expect(
    dialog.getByRole("checkbox", { name: "new.example.com", checked: true }),
  ).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  fireEvent.click(dialog.getByRole("button", { name: "Turn on restriction" }));
  expect(mutations.project).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: ["b.example.com", "new.example.com"],
      },
    },
  });
  expect(mutations.organization).not.toHaveBeenCalled();
});

it("prevents empty and unchanged edits and distinguishes changes from already blocked hosts", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={{
        ...issuer(""),
        allowedRedirectHosts: ["a.example.com", "custom.example.com"],
      }}
      registeredClients={registeredClients}
    />,
  );
  const table = within(screen.getByRole("table"));
  expect(table.getByRole("columnheader", { name: "Status" })).toBeTruthy();
  const blockedRow = table.getByRole("row", { name: /b\.example\.com/ });
  expect(within(blockedRow).getByText("Blocked")).toBeTruthy();
  expect(table.getAllByText("Allowed")).toHaveLength(2);
  expect(
    screen.getByText(
      "1 registered client can’t finish signing in; 1 registered client has a blocked redirect",
    ),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Edit hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Save changes" })
      .disabled,
  ).toBe(true);
  fireEvent.click(dialog.getByRole("button", { name: "Back" }));
  fireEvent.click(dialog.getByRole("checkbox", { name: "a.example.com" }));
  fireEvent.click(
    dialog.getByRole("button", { name: "Remove custom.example.com" }),
  );
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Review" }).disabled,
  ).toBe(true);
  fireEvent.click(dialog.getByRole("checkbox", { name: "b.example.com" }));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  const changes = within(dialog.getByRole("list", { name: "Host changes" }));
  expect(changes.getAllByText("Removed")).toHaveLength(2);
  expect(changes.getByText("Added")).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Save changes" }));
  expect(mutations.organization).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: ["b.example.com"],
      },
    },
  });
});

it("only clears redirect hosts when explicitly confirmed", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["old.example.com"] }}
      registeredClients={[]}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Keep it on",
    }),
  );
  expect(mutations.organization).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Turn off",
    }),
  );
  expect(mutations.organization).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: [],
      },
    },
  });
  expect(mutations.project).not.toHaveBeenCalled();
});

it("keeps a turn-off error out of the host editor", () => {
  mutations.organization.mockImplementation(() => {
    mutations.organizationError = new Error("Could not turn off restriction");
  });
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["a.example.com"] }}
      registeredClients={registeredClients}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  const confirmation = within(screen.getByRole("dialog"));
  expect(confirmation.queryByRole("alert")).toBeNull();
  fireEvent.click(confirmation.getByRole("button", { name: "Turn off" }));
  expect(confirmation.getByRole("alert").textContent).toBe(
    "Could not turn off restriction",
  );
  fireEvent.click(confirmation.getByRole("button", { name: "Keep it on" }));
  fireEvent.click(screen.getByRole("button", { name: "Edit hosts" }));
  const editor = within(screen.getByRole("dialog"));
  fireEvent.click(editor.getByRole("checkbox", { name: "b.example.com" }));
  fireEvent.click(editor.getByRole("button", { name: "Review" }));
  expect(editor.queryByRole("alert")).toBeNull();
  mutations.organization.mockImplementation(() => {
    mutations.organizationError = new Error("Could not save hosts");
  });
  fireEvent.click(editor.getByRole("button", { name: "Save changes" }));
  expect(editor.getByRole("alert").textContent).toBe("Could not save hosts");
});

it("does not edit another project's redirect hosts or bypass the write scope", () => {
  const other = show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer("p_b"), allowedRedirectHosts: ["a.example.com"] }}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  expect(screen.getByText("a.example.com")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Edit hosts" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Turn off" })).toBeNull();
  other.unmount();
  mutations.disabled = true;
  const unrestricted = show(
    <AllowedRedirectHostsSection
      issuer={issuer("")}
      registeredClients={registeredClients}
    />,
  );
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Restrict hosts" })
      .disabled,
  ).toBe(true);
  unrestricted.unmount();
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer("p_a"), allowedRedirectHosts: ["a.example.com"] }}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  for (const name of ["Edit hosts", "Turn off"]) {
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name }).disabled,
    ).toBe(true);
  }
});

it("explains an unreadable inventory without offering a retry", () => {
  show(<AllowedRedirectHostsSection issuer={issuer("")} />);
  expect(screen.getByRole("status").textContent).toContain(
    "You don’t have access to the complete redirect inventory",
  );
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

it("treats unavailable inventory differently from an empty inventory", () => {
  const retry = vi.fn<() => void>();
  const section = show(
    <AllowedRedirectHostsSection issuer={issuer("")} retryInventory={retry} />,
  );
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Restrict hosts" })
      .disabled,
  ).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(retry).toHaveBeenCalledOnce();
  section.unmount();
  show(
    <AllowedRedirectHostsSection issuer={issuer("")} registeredClients={[]} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  expect(dialog.getByText("No registered redirect hosts yet.")).toBeTruthy();
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Review" }).disabled,
  ).toBe(true);
});
