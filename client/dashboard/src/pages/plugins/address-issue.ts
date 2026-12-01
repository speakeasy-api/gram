import type { PluginServer } from "@gram/client/models/components/pluginserver.js";

const messages: Record<string, string> = {
  private_network_not_set_up:
    "Set up your organization's private network so this private-only server has an address.",
  no_private_endpoint:
    "Add a private endpoint for this private-only server, or allow public access.",
  no_public_endpoint: "Add an endpoint so this server has a public address.",
  unproxied_not_public:
    "Allow public access: this server connects straight to its vendor, so it can't be private-only.",
  unknown_network_mode:
    "Contact support: this server's network access setting isn't recognized.",
};

/** What an admin should do about a plugin server with no usable address. */
export function addressIssueMessage(issue: string): string {
  return messages[issue] ?? "This server has no usable address.";
}

/** The first address issue among the servers that match, as a message. */
export function memberAddressIssue(
  servers: readonly PluginServer[],
  matches: (server: PluginServer) => boolean,
): string | undefined {
  const issue = servers.find((s) => matches(s) && s.addressIssue)?.addressIssue;
  return issue ? addressIssueMessage(issue) : undefined;
}
