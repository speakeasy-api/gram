---
"server": patch
---

The hooks binary can now send events as an agent's workload with no Speakeasy API key. Run `speakeasy-hooks install --provider claude-code --dir <PLUGIN_DIR> --server-url <HOOKS_SERVER_URL> --workload-auth --org <ORG_ID> --project <PROJECT_SLUG>`, where `<HOOKS_SERVER_URL>` is the Speakeasy host the egress proxy attaches the token for, and set `SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1` in a sandbox whose egress proxy exchanges the agent's workload identity at the device-agent token endpoint and attaches the token, such as Claude Tag. In that mode no key is sent, and every request names the plugin's organization in the `X-Gram-Expected-Organization` header. `install --workload-auth` fails without `--org`.

When that header is present, the server refuses a request authenticated for any other organization with `403` before it evaluates policy or stores anything, and marks a matching response with `expected_organization_matched: true`. It marks every hooks response it authenticated with a device-agent token with `workload_authenticated: true`. The binary blocks gated actions unless it sees both marks. Requests without the header are served as before.

Workload mode has no offline queue. When Speakeasy cannot be reached, a gated action is blocked and the message says why, even when the organization allows actions during an outage, because the event cannot be kept for later delivery. Events queued under an API key are not replayed while workload authentication is on; those past the 14-day age cap are still removed. Before switching a channel back to an API key, stop the egress proxy attaching its token to `/rpc/hooks.ingest`, because the server reads that token before any key. Queueing and fail-open for API keys are unchanged.

Deploy the server before turning the setting on.
