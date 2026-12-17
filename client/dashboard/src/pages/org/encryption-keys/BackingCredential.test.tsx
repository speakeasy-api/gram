import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  result: {} as Record<string, unknown>,
}));

vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({
    externalServices: {
      credentialDetail: { href: (p: string, id: string) => `/c/${p}/${id}` },
    },
  }),
}));
vi.mock("react-router", () => ({
  Link: ({ children, to }: { children: ReactNode; to: string }) => (
    <a href={to}>{children}</a>
  ),
}));
vi.mock("@gram/client/react-query/getGcpIamCredential", () => ({
  useGetGcpIamCredential: () => state.result,
}));

import { GramError } from "@gram/client/models/errors/gramerror.js";
import { BackingCredential } from "./BackingCredential";

afterEach(cleanup);

function gramError(statusCode: number): GramError {
  const error = Object.create(GramError.prototype) as GramError;
  Object.assign(error, { statusCode, message: "error" });
  return error;
}

it("explains a deleted credential instead of a lookup failure", () => {
  state.result = {
    data: undefined,
    isLoading: false,
    isError: true,
    error: gramError(404),
  };
  render(
    <BackingCredential
      credentialId="credential-1"
      missingMessage="Credential unavailable"
    />,
  );
  expect(screen.getByText("Credential unavailable")).toBeTruthy();
});

it("reports other failures as a failed lookup", () => {
  state.result = {
    data: undefined,
    isLoading: false,
    isError: true,
    error: gramError(500),
  };
  render(
    <BackingCredential
      credentialId="credential-1"
      missingMessage="Credential unavailable"
    />,
  );
  expect(
    screen.getByText("Could not load this key's credential."),
  ).toBeTruthy();
});
