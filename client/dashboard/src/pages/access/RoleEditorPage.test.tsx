import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { RoleEditorPage } from "./RoleEditorPage";
import { RolesTab } from "./RolesTab";

vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ organizationOverride: "test-org" }),
}));
vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({ access: { roles: { href: () => "/roles" } } }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
    disallowSupport,
  }: {
    children: ReactNode | ((state: { disabled: boolean }) => ReactNode);
    disallowSupport?: boolean;
  }) => {
    if (disallowSupport) return null;
    return typeof children === "function"
      ? children({ disabled: false })
      : children;
  },
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasAnyScope: () => true }),
}));
vi.mock("@/components/table-row-context-menu", () => ({
  TableRowContextMenu: ({
    actions,
    children,
  }: {
    actions: { label: string }[];
    children: ReactNode;
  }) => (
    <>
      {actions.map(({ label }) => (
        <button key={label}>{label}</button>
      ))}
      {children}
    </>
  ),
}));
vi.mock("@/components/member-facepile", () => ({ MemberFacepile: () => null }));
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({}) }));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({}),
}));
vi.mock("@gram/client/react-query/deleteRole.js", () => ({
  useDeleteRoleMutation: () => ({}),
}));
vi.mock("./DeleteRoleDialog", () => ({ DeleteRoleDialog: () => null }));
vi.mock("@/components/page-layout", () => {
  const Slot = ({ children }: { children?: ReactNode }) => (
    <div>{children}</div>
  );
  return {
    Page: Object.assign(Slot, {
      Header: Object.assign(Slot, { Breadcrumbs: Slot }),
      Body: Slot,
      Section: Object.assign(Slot, {
        Title: Slot,
        Description: Slot,
        Body: Slot,
      }),
    }),
  };
});
vi.mock("@gram/client/react-query/roles.js", () => ({
  useRoles: () => ({
    data: {
      roles: [
        {
          id: "example-role",
          name: "Tool log reader",
          description: "Review logs for a single project.",
          grants: [
            {
              scope: "logs:read",
              selectors: [
                { resourceKind: "project", resourceId: "example-project" },
              ],
            },
          ],
        },
      ],
    },
  }),
}));
vi.mock("@gram/client/react-query/listScopes.js", () => ({
  useListScopes: () => ({
    data: { scopes: [{ slug: "logs:read", label: "View tool logs" }] },
  }),
}));
vi.mock("./CreateRoleDialog", () => ({
  CreateRoleDialog: () => <button>Save changes</button>,
}));

afterEach(cleanup);

it("shows the existing grants and their restrictions without a role editor in support sessions", () => {
  render(
    <MemoryRouter initialEntries={["/roles/example-role/edit"]}>
      <Routes>
        <Route path="/roles/:roleId/edit" element={<RoleEditorPage />} />
      </Routes>
    </MemoryRouter>,
  );

  expect(screen.getByText("Tool log reader")).toBeTruthy();
  expect(screen.getByText("View tool logs")).toBeTruthy();
  expect(screen.getByText("project: example-project")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
});

it("opens a role from the list while keeping creation and both row menus unavailable", () => {
  render(
    <MemoryRouter initialEntries={["/roles"]}>
      <Routes>
        <Route path="/roles" element={<RolesTab />} />
        <Route path="/roles/:roleId/edit" element={<RoleEditorPage />} />
      </Routes>
    </MemoryRouter>,
  );

  const row = screen.getByRole("button", { name: /Tool log reader/ });
  expect(screen.getAllByRole("button")).toEqual([
    screen.getByRole("button", { name: "Add Role" }),
    row,
  ]);
  expect(
    screen.getByRole("button", { name: "Add Role" }).matches(":disabled"),
  ).toBe(true);
  fireEvent.click(row);
  expect(screen.getByText("View tool logs")).toBeTruthy();
});
