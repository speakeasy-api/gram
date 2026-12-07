import type { DeviceAgentConfiguration } from "@gram/client/models/components/deviceagentconfiguration.js";

// How the device agent offers the Organization Gateway, stored as the
// organization_gateway key of the fleet configuration. Unset means
// unavailable, so saving "unavailable" deletes the key.
export const ORGANIZATION_GATEWAY_MODES = [
  {
    value: "unavailable",
    label: "Unavailable",
    description: "Not offered in the device agent",
  },
  {
    value: "opt_in",
    label: "Opt-in",
    description: "Off until a user turns it on",
  },
  {
    value: "preferred",
    label: "Preferred",
    description: "On until a user turns it off",
  },
  {
    value: "required",
    label: "Required",
    description: "On for every user",
  },
] as const;

export type OrganizationGatewayMode =
  (typeof ORGANIZATION_GATEWAY_MODES)[number]["value"];

/**
 * The stored mode. A value this dashboard does not support (for example one
 * saved before the server validated the key) reads as unavailable, so it
 * doesn't block saving unrelated fleet settings; the server still validates
 * every value it is sent.
 */
export function organizationGatewayMode(
  config: DeviceAgentConfiguration,
): OrganizationGatewayMode {
  const value = config.config.organization_gateway;
  return (
    ORGANIZATION_GATEWAY_MODES.find((mode) => mode.value === value)?.value ??
    "unavailable"
  );
}

export function organizationGatewayModeLabel(
  mode: OrganizationGatewayMode,
): string {
  return (
    ORGANIZATION_GATEWAY_MODES.find((m) => m.value === mode)?.label ??
    "Unavailable"
  );
}
