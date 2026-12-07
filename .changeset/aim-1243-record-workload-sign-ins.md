---
"server": patch
"dashboard": patch
---

A workload that signs in as an agent, to one MCP server or through the device agent, such as a GitHub Actions job using its OIDC token, is now recorded in the security audit log as "signed in as workload", attributed to the agent and naming the issuer and the admitted subject. A device-agent sign-in is recorded for the whole organization, not for one project. Exchanges for a token that covers all of an issuer's MCP servers at once, and the platform and inference exchanges assistant runtimes make on every start, are not recorded. Repeat sign-ins by the same workload for the same agent in the same project within an hour are folded into one entry, so each project's audit view keeps its own. The entries appear, with the issuer that vouched for them, on the Audit Logs Access tab, where search matches the issuer too, and in the agent's Audit trail under "Recent actions by this agent", which now combines the agent's security and configuration events. When either has more than a page of events in the period, the panel says it shows only some of them and points to the audit log for the full record.

Audit log timestamps from the API now include milliseconds. An agent's Recent actions uses them to order the events it shows from its two feeds when they fall in the same second but different milliseconds; the audit log lists themselves still page in the order events were recorded.
