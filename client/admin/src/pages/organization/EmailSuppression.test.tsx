import { QueryClient } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { organizationQuery } from "@/lib/adminQueries";
import { anOrganization } from "@/test/fixtures";
import { renderWithApp } from "@/test/harness";
import { EmailSuppression } from "./EmailSuppression";

const mocks = vi.hoisted(() => ({ set: vi.fn() }));
vi.mock("@/lib/gramAdminApi", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  setOrganizationEmailSuppression: mocks.set,
}));
afterEach(cleanup);
beforeEach(() => {
  mocks.set.mockReset();
});

it("shows independent causes and confirms clearing only the manual setting", async () => {
  const org = anOrganization({
    non_marketing_email_suppressed_at: "2026-01-01T00:00:00Z",
    non_marketing_email_automatically_suppressed: true,
  });
  const updated = {
    ...org,
    non_marketing_email_suppressed_at: undefined,
  };
  mocks.set.mockResolvedValue(updated);
  const queryClient = new QueryClient();
  await renderWithApp(<EmailSuppression org={org} />, { queryClient });
  expect(
    screen.getByText(`Active since ${org.non_marketing_email_suppressed_at}`),
  ).not.toBeNull();
  expect(
    screen.getByText("Active — demoted, unconverted trial"),
  ).not.toBeNull();
  fireEvent.click(
    screen.getByRole("button", { name: "Clear manual suppression" }),
  );
  const dialog = await screen.findByRole("dialog");
  expect(mocks.set).not.toHaveBeenCalled();
  expect(
    within(dialog).getByText(
      /Clearing manual suppression never clears automatic trial suppression/,
    ),
  ).not.toBeNull();
  fireEvent.click(
    within(dialog).getByRole("button", { name: "Clear manual suppression" }),
  );
  await waitFor(() => expect(mocks.set).toHaveBeenCalled());
  await waitFor(() => {
    for (const key of [org.id, org.slug]) {
      const queryKey = organizationQuery(key).queryKey;
      expect(queryClient.getQueryData(queryKey)).toEqual(updated);
      expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);
    }
  });
  expect(mocks.set.mock.calls[0]?.[0]).toEqual({
    id: org.id,
    suppressed: false,
  });
  expect(
    screen.getByText("Active — demoted, unconverted trial"),
  ).not.toBeNull();
});

it("does not submit a cancelled change", async () => {
  await renderWithApp(
    <EmailSuppression
      org={anOrganization({
        non_marketing_email_automatically_suppressed: false,
      })}
    />,
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Suppress routine email" }),
  );
  fireEvent.click(
    within(await screen.findByRole("dialog")).getByRole("button", {
      name: "Cancel",
    }),
  );
  expect(mocks.set).not.toHaveBeenCalled();
});

it("does not allow changing an unavailable suppression state", async () => {
  await renderWithApp(<EmailSuppression org={anOrganization()} />);
  expect(screen.getAllByText("Unavailable")).toHaveLength(2);
  expect(screen.queryByText("Inactive")).toBeNull();
  expect(
    screen
      .getByRole("button", { name: "Suppress routine email" })
      .hasAttribute("disabled"),
  ).toBe(true);
});

it("shows known clear suppression settings as inactive", async () => {
  await renderWithApp(
    <EmailSuppression
      org={anOrganization({
        non_marketing_email_automatically_suppressed: false,
      })}
    />,
  );
  expect(screen.getAllByText("Inactive")).toHaveLength(2);
  expect(screen.queryByText("Unavailable")).toBeNull();
  expect(
    screen
      .getByRole("button", { name: "Suppress routine email" })
      .hasAttribute("disabled"),
  ).toBe(false);
});
