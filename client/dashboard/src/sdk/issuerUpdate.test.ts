// @vitest-environment node
import { expect, it } from "vitest";
import { updateOrganizationRemoteSessionIssuerRequestToJSON } from "./src/models/operations/updateorganizationremotesessionissuer";
import { updateRemoteSessionIssuerRequestToJSON } from "./src/models/operations/updateremotesessionissuer";

it.each([
  ["project", updateRemoteSessionIssuerRequestToJSON],
  ["organization", updateOrganizationRemoteSessionIssuerRequestToJSON],
] as const)("preserves scope overrides on %s issuer updates", (_, serialize) => {
  for (const scopeOverride of [undefined, null, [], ["read"]]) {
    const json = serialize({
      updateIssuerRequestBody: { id: "issuer", scopeOverride },
    });
    expect(JSON.parse(json).UpdateIssuerRequestBody).toStrictEqual(
      scopeOverride === undefined
        ? { id: "issuer" }
        : { id: "issuer", scope_override: scopeOverride },
    );
  }
});
