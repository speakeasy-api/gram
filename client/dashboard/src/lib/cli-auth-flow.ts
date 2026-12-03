/**
 * Whether a location is the CLI login hand-off
 * ("/?from_cli=true&cli_callback_url=…"), which completes local client
 * sign-in via PKCE after explicit user confirmation.
 */
export function isCliAuthFlowLocation(
  pathname: string,
  search: string,
): boolean {
  if (pathname !== "/") return false;
  const params = new URLSearchParams(search);
  return (
    params.get("from_cli") === "true" && Boolean(params.get("cli_callback_url"))
  );
}
