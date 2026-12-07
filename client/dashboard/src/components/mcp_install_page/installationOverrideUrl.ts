// The two patterns below are the server's (validateInstallationOverrideURL in
// server/internal/mcpmetadata/impl.go), so both sides accept the same values
// without depending on either URL parser.

// Printable ASCII other than space, "%" and backslash, or a two-digit hex
// escape. Non-ASCII hosts and paths are written in their punycode and
// percent-encoded forms.
const ALLOWED_CHARS = /^(?:[!-$&-[\]-~]|%[0-9A-Fa-f]{2})+$/;

// https, a DNS host name whose last label starts with a letter (so no IP
// literal, userinfo or escape), and an optional port.
const URL_PREFIX =
  /^[Hh][Tt][Tt][Pp][Ss]:\/\/(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?::([0-9]{1,5}))?(?:[/?#]|$)/;

/**
 * Checks an install page override: an https URL on a DNS host name with a
 * port of at most 65535. Returns an error message, or undefined when the
 * value is acceptable. An empty value clears the override.
 */
export function installationOverrideUrlError(
  value: string | undefined,
): string | undefined {
  if (!value) {
    return undefined;
  }
  if (!ALLOWED_CHARS.test(value)) {
    return "The URL must use printable ASCII characters without spaces or backslashes, and valid percent escapes";
  }
  const prefix = URL_PREFIX.exec(value);
  if (!prefix) {
    return "The URL must start with https:// followed by a host name";
  }
  const port = prefix[1];
  if (port && Number(port) > 65535) {
    return "The URL port must be at most 65535";
  }
  return undefined;
}

/**
 * The server refuses an override that fails the check, and the install page
 * ignores a stored one. The settings page has no input for the override, so
 * a save leaves out such a value (clearing it) rather than failing.
 */
export function withoutInvalidInstallationOverrideUrl<
  T extends { installationOverrideUrl?: string | undefined },
>(params: T): T {
  if (installationOverrideUrlError(params.installationOverrideUrl)) {
    return { ...params, installationOverrideUrl: undefined };
  }
  return params;
}
