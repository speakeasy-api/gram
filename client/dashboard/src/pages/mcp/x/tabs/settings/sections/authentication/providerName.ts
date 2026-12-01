import { providerDisplayName } from "@/lib/remote-identity/model/provider";
import { readableServiceNameFromUrl } from "@/lib/sources";

/** What an administrator calls an authorization server: "Google", not a host. */
export function readableProviderName(issuer: {
  name?: string | null;
  issuer: string;
  slug?: string;
}): string {
  return (
    issuer.name?.trim() ||
    readableServiceNameFromUrl(issuer.issuer) ||
    providerDisplayName(issuer)
  );
}
