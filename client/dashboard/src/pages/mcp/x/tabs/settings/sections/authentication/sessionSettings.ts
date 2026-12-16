import {
  UpdateUserSessionIssuerFormClientIdMetadataAdmissionMode as WritableMode,
  UpdateUserSessionIssuerFormDynamicClientRegistrationAdmissionMode as SelfRegistrationMode,
} from "@gram/client/models/components/updateusersessionissuerform.js";

// Shared by the MCP server's sign-in rows and an MCP sign-in's
// settings form, so both describe a setting the same way.

export type DurationUnit = "hour" | "day" | "week";

export const DURATION_UNIT_HOURS: Record<DurationUnit, number> = {
  hour: 1,
  day: 24,
  week: 24 * 7,
};

export const DURATION_UNIT_OPTIONS: ReadonlyArray<{
  value: DurationUnit;
  label: string;
}> = [
  { value: "hour", label: "Hours" },
  { value: "day", label: "Days" },
  { value: "week", label: "Weeks" },
];

// The three WRITABLE modes. "open" is what an issuer carries unless someone
// changes it, so it is what a newly created or never-configured issuer shows
// as selected. The read side of the API can also return "reporting", a
// legacy value that admits exactly what "open" admits. It is not writable
// and is deliberately not offered as a fourth option, so an issuer still
// storing it renders with nothing selected.
export const CLIENT_ACCESS_OPTIONS: {
  value: WritableMode;
  label: string;
  /** Shown only while this option is the selection. */
  explanation: string;
}[] = [
  {
    value: WritableMode.Presets,
    label: "Verified clients",
    // Deliberately not "the URLs you add below": the custom URL list only
    // renders in the modes that consult it, so "below" would point at
    // nothing for an issuer currently on Any or Off.
    explanation:
      "Clients Speakeasy has checked, plus any document URLs you allow yourself.",
  },
  {
    value: WritableMode.Open,
    label: "Any client",
    explanation:
      "Any client with a valid document, hosted anywhere on the internet. Nobody vets it first — each user decides at the consent screen.",
  },
  {
    value: WritableMode.Disabled,
    label: "Off",
    explanation:
      "No client connects this way. Speakeasy stops advertising it, so clients register themselves instead, if self-registration is on.",
  },
];

/** The self-registration (DCR) modes, both writable. */
export const SELF_REGISTRATION_OPTIONS: {
  value: SelfRegistrationMode;
  label: string;
  /** Shown only while this option is the selection. */
  explanation: string;
}[] = [
  {
    value: SelfRegistrationMode.Enabled,
    label: "On",
    explanation:
      "Any client without a client ID metadata document can register itself the first time it connects.",
  },
  {
    value: SelfRegistrationMode.Disabled,
    label: "Off",
    explanation:
      "New clients can't register themselves. Clients that already registered keep working.",
  },
];
