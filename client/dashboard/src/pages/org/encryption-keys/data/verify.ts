// verifyHeadline turns a data encryption key probe outcome into the one line a
// reader needs. The server's detail carries the specifics underneath; this says
// what kind of problem it is, which decides whether the reader fixes the key,
// fixes a grant in their cloud console, or simply tries again.
export function verifyHeadline(outcome: string): string {
  switch (outcome) {
    case "verified":
      return "Speakeasy encrypted and decrypted with this key.";
    case "credential_unusable":
      return "Speakeasy could not authenticate as the backing credential.";
    case "permission_denied":
      return "Speakeasy reached your KMS but is not allowed to use this key.";
    case "key_not_found":
      return "No key exists at this resource name.";
    case "key_unusable":
      return "The key exists but cannot be used right now. It may be disabled.";
    case "invalid_resource_name":
      return "The stored resource name is not a valid crypto key.";
    case "round_trip_failed":
      return "The key encrypted a test value but did not decrypt it back.";
    case "unavailable":
      return "The check could not complete. This one is worth retrying.";
    case "unexpected":
      return "The check failed for an unexpected reason.";
    default:
      // A server that has grown an outcome this build's SDK does not know
      // about. The detail below still explains it.
      return "The check did not succeed.";
  }
}
