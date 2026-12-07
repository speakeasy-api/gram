/**
 * Whether an MCP sign-in with these client document and self-registration
 * modes leaves no way for a new client to onboard by itself. Raw mode strings,
 * so a caller can pass a saved value or an unsaved selection alike.
 */
export function locksOutNewClients(
  clientDocumentMode: string | null | undefined,
  selfRegistrationMode: string | null | undefined,
): boolean {
  return (
    clientDocumentMode === "disabled" && selfRegistrationMode === "disabled"
  );
}
