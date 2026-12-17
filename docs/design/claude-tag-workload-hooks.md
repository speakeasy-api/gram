# Claude Tag: hooks and OTEL from workload identity alone

Ticket: DNO-1440. Status: the server path and the hooks binary setting are implemented and covered by tests. It has not been run against a live Claude Tag workspace; the questions under "Live test" must be answered there before the ticket's first acceptance item is met. OTEL export with workload identity is not supported yet and is left out of the setup below; see "OTEL export".

## Goal

A Claude Tag channel sends its hooks and OTEL with its workload identity and no Speakeasy API key. This work delivers hooks; OTEL is not supported yet. Its session and tool-log rows name the agent the channel is assigned to, never a human and never nobody.

Today a Claude Tag plugin sends hooks with the organization's shared hooks key. The server then has no agent to attribute them to, so `chats.agent_id` stays empty and the agent's page shows no sessions.

## How Claude Tag authenticates outbound requests

Claude Tag runs Claude in a sandbox. Federated access is handled by Anthropic's Agent Proxy, outside the sandbox. From Anthropic's documentation ([Connect an authorization server](https://claude.com/docs/claude-tag/admins/federated-access/authorization-server), with its overview, token reference and limits pages):

- An admin registers an authorization server: a token endpoint, an optional issuer identifier, and the API hosts Claude may call with the returned token. Allowed API paths are needed only when an allowed host is also the token endpoint's host.
- "The exchange happens in Agent Proxy, outside Claude's sandbox, so Claude can't perform it itself." Agent Proxy sends an RFC 7523 JWT bearer grant carrying the channel's identity token (`iss` `https://identity.anthropic.com/agents`, `sub` `wimse://identity.anthropic.com/org/<ANTHROPIC_ORG_ID>/agent/<AGENT_ID>`) and "attaches the access token as an `Authorization: Bearer` header to every request Claude makes to those hosts".
- The assertion's `aud` is the issuer identifier as entered, or the token endpoint URL exactly as registered when the identifier is empty.
- A token is cached when `expires_in` is between 5 minutes and 1 day. A `401` from the API, or a `403` with a `WWW-Authenticate: Bearer` challenge whose error is `invalid_token`, drops the cached token; a plain `403` does not.
- A token endpoint can be connected once per organization, in one bundle. Gateways and authorization-server audience addresses share a limit of 5.

So nothing in the sandbox, including the Speakeasy plugin's hook binary, can perform the exchange. The binary can only send its requests with no credential and rely on Agent Proxy to attach one.

## Design

### Exchange

The organization's device-agent token endpoint, `POST <SERVER_URL>/oauth/workload/device-agent/<SPEAKEASY_ORG_ID>/token`, exchanges a workload assertion for a 15-minute device-agent token. It admits Anthropic's assertions through the same organization-tier trusted issuer, wildcard access rule (`wimse://identity.anthropic.com/org/<ANTHROPIC_ORG_ID>/agent/*`) and agent assignment that the Claude Tag guided setup writes for `/mcp/<slug>`. A 15-minute token is inside Agent Proxy's cache window, and an expired one is refused with `401`, which makes Agent Proxy exchange again.

### Hooks and OTEL on the server

`/rpc/hooks.ingest` reads a device-agent token from `Authorization` before any key. `/rpc/hooks.otel/v1/logs` and `/rpc/hooks.otel/v1/metrics` try the device-agent token first. The workload stays the authenticated actor and the agent it is assigned to is the effective actor:

- sessions are namespaced under the agent and `chats.agent_id` is stamped;
- telemetry rows carry `gram.authorization.actor.{type,id}` for the agent, plus the workload issuer and subject;
- identity the sender reports about itself (user email, account UUID, provider organization ID, device ID) is stripped from the rows, and an agent session never seeds the session-metadata cache.

A hooks request with no credential is refused with `401` at the HTTP boundary, before its body is read. Every response to a request the server authenticated with a device-agent token, whatever the decision, carries the effect `workload_authenticated: true`. The server sets it from the authenticated actor, so it is the same whether the request was authenticated at the HTTP boundary or inside the handler.

A sender that holds no credential of its own requires the mark. It guards against older servers: a server that predates the `401` answers a credential-less request with an `allow` it evaluated nothing for, and that same server never sends the mark. With the mark required, a proxy that attached no token cannot turn such a server's `allow` into a permitted action.

Such a sender cannot see whose token the proxy attached either. `Gram-Project` is resolved in the token's organization, so a proxy pointed at another organization would deliver the events there. The sender therefore names the organization it is configured for in the `X-Gram-Expected-Organization` request header. When the header is present and the request is authenticated, by a token or by a key, the server compares it with the authenticated organization before policy is evaluated, anything is stored or the organization's settings are returned. A mismatch is refused with `403` and names neither organization. A match adds the effect `expected_organization_matched: true` to the response. A request that sends no header is served as before.

The server does not require the header from a workload token. If Agent Proxy strips it, the server evaluates and stores the event, and the binary, seeing no `expected_organization_matched`, blocks the action. Requiring the header on the server for workload tokens would close that gap. It is held until the live test shows whether Agent Proxy forwards the header (see "Live test").

### OTEL export

OTEL export with workload identity is not supported yet. The setup below does not route it through Agent Proxy.

The organization check covers `/rpc/hooks.ingest` only. The OTEL endpoints accept a device-agent token and resolve `Gram-Project` in the token's organization, with nothing naming the organization the sender expects: Claude Code's exporter sends those requests, not the hooks binary. A proxy that attached a token for another organization would write telemetry to a same-named project there, where hook ingest refuses the same misconfiguration. Until the OTEL endpoints hold a request to an expected organization, keep `/rpc/hooks.otel` out of the Agent Proxy connection's allowed paths. A Claude Tag channel then sends hooks with its workload identity and no OTEL.

### The hooks binary

The binary gains a `workload_auth` setting: the `workload_auth` key in the plugin's `speakeasy.json`, `SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1` in the environment, or `speakeasy-hooks install --workload-auth`. With it set:

- Events are sent with no `Gram-Key` and no `Authorization`. The setting is exclusive: a key in the environment, the sign-in cache or the plugin is not sent. The server reads the token before any key, so a key would only be used when Agent Proxy attached nothing, and would then record the agent's events under the key's owner. That is the failure this work removes.
- Every request names the plugin's organization in `X-Gram-Expected-Organization`. A workload plugin with no organization configured sends nothing and blocks gated actions.
- A `401` or `403` fails closed with a message that names the platform connection, since no sign-in can fix a workload identity. This includes the `403` for a token that belongs to another organization. The organization's fail-open setting is cached only from an accepted response, so a refused one never sets it.
- An `allow` or `ask` without both `workload_authenticated: true` and `expected_organization_matched: true` fails closed the same way. The server predates the acknowledgement, or the header was lost on the way; in each case the binary has no confirmation that this workload's event was evaluated for its organization. The organization's fail-open setting does not apply. A `deny` without both marks is treated the same way: it blocks and its message is shown, but its settings are not cached.
- Nothing is queued, and an outage blocks (see "No offline queue in workload mode").
- An insecure server URL or an unreadable plugin config blocks gated actions when the setting is known to be on. A workload that delivers leaves no credential cache behind, so the opt-in itself counts as a configured install. When the setting lives only in a `speakeasy.json` that cannot be read, the binary does not know it is on and treats the sandbox as one that never signed in, which allows the action. Set `SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1` in the sandbox environment as well, so the setting does not depend on the file.
- Browser sign-in is never opened, and the `login` command refuses.
- Skill content and transcript uploads are skipped, because those endpoints accept only API keys.

A device agent's token command still takes precedence over the setting.

### No offline queue in workload mode

Workload mode has no offline queue in this release. The queue format and its behaviour for API keys and token commands are unchanged.

- An event that could not be delivered in workload mode is dropped. It is not written to the queue.
- Decision: an outage blocks. When the server cannot be reached or answers `5xx`, a gated action is blocked and the message says why. This holds when the organization has fail-open on, when `SPEAKEASY_AI_HOOKS_FAIL_OPEN` is set, when the plugin carries the legacy non-blocking flag, and in a sandbox that has never cached a setting. The reason: fail-open under a key is safe to offer because the event is queued and delivered later. In workload mode it cannot be queued, so an allowed action would leave no record.
- Workload mode suspends replay: the drain sends nothing. With the setting in the environment it exits before reading any entry. With the setting in a queued entry's plugin config it skips that entry. Anything in the queue was captured under a key, and the server reads the proxy's token before any key, so replaying it would record the event under the agent.
- Queued entries still expire. Entries older than the queue's 14-day age cap are removed by filename, without being opened or sent, by any drain and, at most once an hour, by a normal workload exchange, which also sweeps writer temp files left for over an hour by an interrupted keyed write. Only unexpired entries remain for keyed delivery once the setting is off and the proxy no longer attaches a token (see "Switching a channel back to a hooks key").

Agent Proxy's status for a failed token exchange decides which of these applies. A `401` or `403` is a refusal and names the platform connection. A `5xx` reads as an outage; in workload mode both block, so the status changes only the message.

### Version compatibility

- An older hooks binary against a new server: unaffected. It has no workload mode, sends no `X-Gram-Expected-Organization`, and ignores the new effects. The server holds a request to an organization only when the header is present, so a device agent's token command and every key are served as before.
- A new hooks binary in workload mode against an older server: every gated action is denied, because the older server sends neither acknowledgement. Deploy the server before turning the setting on.
- A new hooks binary with a key, or with a device agent's token command, against any server: unchanged. It sends no new header and requires no acknowledgement.
- Rolling the hooks binary back on a workload channel: do not, while the channel has no key. A binary that predates the `workload_auth` setting ignores it, in the plugin config and in the environment. It finds no credential, treats the sandbox as one that never signed in, sends nothing and allows every gated action, with no policy and no record. Keep a binary with workload mode on the channel, or first switch the channel back to a hooks key as described in the next item. The server's supported-version rating cannot enforce this: it is advisory and arrives in a hooks response, and this older binary never sends a request. Nothing needs migrating in the queue: workload mode writes no entries and the format is unchanged.
- Switching a channel back to a hooks key: first stop Agent Proxy attaching a token to hooks. Remove `/rpc/hooks.ingest` from the hooks authorization server's allowed API paths, or disconnect that authorization server. Adding a hooks key or turning the `workload_auth` setting off changes nothing in Agent Proxy, and the server reads the proxy's token before any key. While the proxy still attaches one, live hooks are evaluated and recorded under the agent, and a drain records the keyed backlog under the agent and then deletes its copies. Only after the proxy stops attaching a token, add the key and turn the setting off, in the plugin config and in the environment.
- Rolling the server back while workload mode is on: the binary gets no acknowledgement and blocks gated actions until the server is restored.

### Claude Tag configuration

1. In Speakeasy, the Claude Tag guided setup (issuer, access rule, agent assignment) is unchanged. Grant the agent `org:hooks_ingest` for the project its hooks name. Workload admission also bounds every request by the agent owner's live permissions, so the owner needs the same reach.
2. In Claude Tag, connect a second authorization server in the same bundle as the MCP one:
   - Token endpoint: `<SERVER_URL>/oauth/workload/device-agent/<SPEAKEASY_ORG_ID>/token`.
   - Issuer identifier: empty. The device-agent endpoint requires the token endpoint URL as the audience.
   - Allowed API hosts: the Speakeasy host.
   - Allowed API paths: `/rpc/hooks.ingest` only. Do not add `/rpc/hooks.otel` (see "OTEL export").
3. Configure the Speakeasy plugin for Claude Tag with `workload_auth`, the Speakeasy organization ID, the project, and no hooks key: `speakeasy-hooks install --provider claude-code --dir <PLUGIN_DIR> --server-url <HOOKS_SERVER_URL> --workload-auth --org <SPEAKEASY_ORG_ID> --project <PROJECT_SLUG>`. `--provider` and `--dir` are required. `<HOOKS_SERVER_URL>` must be on the allowed API host from step 2: the install bakes the URL into the plugin, and without `--server-url` it bakes the default Speakeasy host, which Agent Proxy attaches no token for when hooks are served from another host. Use the project granted in step 1: the plugin sends that slug with every hook, and the server refuses a project the agent may not send hooks to. Without `--project` the plugin names the project `default`. The install refuses `--workload-auth` without `--org`.

   The install renders a plugin for the machine it runs on. Each hook command it writes starts with the binary's path and `--config=<PLUGIN_DIR>/speakeasy.json`, quoted for that machine's shell. The binary path is the running `speakeasy-hooks` executable unless `--binary <PATH>` names another. The config path is always the `--dir` value as given; no flag sets it separately. Claude Tag runs those commands as written, so both paths must exist at the same locations in the Claude Tag sandbox. Run the install in the sandbox image itself, or on a macOS or Linux machine with `--dir` set to the plugin's path in the sandbox and `--binary` set to the binary's path in the sandbox. A plugin rendered on a workstation with the defaults and then uploaded points at the workstation's paths, and its hooks do not start in the sandbox. A plugin that locates its binary and config relative to its own directory is not supported yet.

4. Set `SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1` in the sandbox environment. The setting then holds when the plugin's `speakeasy.json` cannot be read, and gated actions are blocked instead of allowed.
5. Do not configure Claude Code's OTLP exporter for the channel.

### Evidence

- `server/internal/mcp/authnchallenge_workloadgrant_deviceagent_claudetag_test.go`: the guided-setup rule admits a channel at the device-agent endpoint, another Anthropic organization and an MCP-audienced assertion are refused, and a token from that exchange sends a hook with no API key that a real hooks service attributes to the agent on `chats.agent_id`. The token wins over a key sent beside it, and an expired token is answered with `401`. Nobody can sign as Anthropic in a test, so a local issuer stands in for it; the subjects and the access rule are Claude Tag's.
- `server/internal/hooks/workload_otel_test.go`: a Claude OTEL export sent with a workload token is stored under the agent's session with the agent as actor and the workload's issuer and subject, keeps none of the export's self-reported identity, and seeds no session metadata. This is the server's existing behaviour for a device-agent token; it is not part of the recommended Claude Tag setup.
- `server/internal/hooks/workload_plugin_hooks_test.go`: a response is marked `workload_authenticated` when a device-agent token authenticated the request, on a denial too, never for a key, and a request with no credential is refused. Through the mounted HTTP route, where the request is authenticated before the handler runs, a workload token's response carries both marks and a token for another organization than the one named gets `403`. A token or key for another organization than the one the sender named is refused before policy is consulted and leaves no session behind; the same request naming its own organization is evaluated and marked `expected_organization_matched`.
- `hooks/relay/workload_auth_test.go`: the binary's behaviour listed above, including the blocked outage under each source of fail-open, the drain that does not run, and a normal workload exchange that removes an expired queued entry, keeps a fresh one and replays neither, sweeps a stale writer temp file, and skips the queue inside the hourly window.
- `hooks/cmd/speakeasy-hooks/main_test.go`: `install --workload-auth` without `--org` renders nothing.

## Live test

These are not answered by Anthropic's documentation or by this repository. A live Claude Tag workspace must answer them:

- Does Agent Proxy attach the bearer token on `/rpc/hooks.ingest`? The documentation says "every request Claude makes to those hosts" and does not say whether a plugin's hook binary, another process in the sandbox, counts. If it does not, the server answers `401` and every gated action is blocked.
- Does Agent Proxy forward `X-Gram-Expected-Organization` unchanged? If it strips the header, the server stores the event without the organization check and the binary blocks every gated action, because it requires `expected_organization_matched`. The answer decides whether the server should require the header for workload tokens.
- What status does Agent Proxy return when the token exchange fails? A `5xx` is read as an outage and a `401` or `403` as a refusal. Both block in workload mode.

One more question the setup depends on: whether two authorization servers can share one allowed host with different allowed paths, as step 2 requires alongside the MCP connection. If they cannot, serve hooks from a different Speakeasy host than MCP so the two connections name different hosts.

The hooks connection uses a second of the 5 gateway and audience addresses.

Until the first question is answered, turning `workload_auth` on for a Claude Tag channel can leave every gating hook failing closed. That is the intended outcome when no token arrives, and it is why the setting is opt-in.

Publishing a Claude Tag variant of the plugin with `workload_auth` set is a follow-up. Today it is set through the environment or by editing the plugin's `speakeasy.json`.

## Decision: gateway MCP endpoints

Workload sessions are admitted at stored gateways and project gateways, behind a per-organization rollout flag for each (`gateway_machine_access_disabled` is the refusal when it is off). The token grant admits the gateway itself, and each member is still authorized by the agent's own `mcp:connect`. A stored gateway that would reach no member is refused; a project gateway is not, so a new agent can connect before its grants exist.

This work changes nothing there. A Claude Tag channel can reach MCP through each server's `/mcp/<slug>`, through an issuer-wide session, or through a gateway where the organization has machine access enabled.

## Decision: Platform MCP

Platform MCP keeps refusing workload sessions. No tool is added or changed.

- Actor: a workload acting for its assigned agent. Target: the Platform MCP server.
- Platform MCP admits only a principal with a human user, organization, OAuth connection, generation and client, and checks live organization membership when the connection is made. A workload has none of these, so it is refused before any tool runs.
- Platform MCP tools manage organization configuration, and their mutations rely on a human confirming the exact target and impact. An unattended Slack channel cannot give that confirmation.
- The Claude Tag hooks connection is one-time setup in Anthropic's console, which Platform MCP cannot reach. Workload trust and credentials stay dashboard and management-API operations, as the server instructions say.

The staff Admin MCP is unaffected for the same reason: this work adds no admin workflow, admin API or staff permission.
