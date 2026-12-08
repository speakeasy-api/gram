# server

## 2.49.0

### Minor Changes

- 58a2468: The staff Admin MCP server can now read the AI client catalog and the CIMD client review queue, with the same rules as the admin dashboard. `list_ai_catalog_products` and `get_ai_catalog_product` list products and show one product with its documents and how many organizations block it. `list_cimd_client_candidates` and `get_cimd_client_candidate` list the review queue by status (pending by default) with each client's reach, and show one candidate with its decision and the issuers that saw it. The tools are read-only and need a live staff session.
- b1decf2: Count every dynamic client registration request for MCP sign-in with a new `dcr.registrations` metric, tagged by outcome (`registered`, `invalid`, `malformed`, `error`, `rate_limited`, `denied_redirect_host`), a bounded reason, the registered auth method, and the attachment scope of the sign-in issuer (project, organization, or global). Registration logs now name the issuer and organization, malformed registration requests are counted and logged, and the `oauth.flow.*` metrics record whether each sign-in came from a dynamically registered, metadata document, or first-party client.
- 49c8052: Let organization admins choose how the device agent offers the organization gateway. `agent.updateConfiguration` accepts `organization_gateway` set to `required`, `preferred`, `opt_in`, or `unavailable`, and the Fleet configuration tab has a matching setting. The Organization Gateway page shows the saved mode and links to it. Unset means `unavailable`, so existing organizations see no change.
- 31bac07: The device-agent token endpoint accepts an optional `project` form parameter. When a request names a project, the workload's issuer is resolved as that project's MCP servers resolve it: the project's own issuer for the URL if it has one, otherwise the organization's. Access rules are then checked under that issuer only, so a GitHub Actions job admitted only in one project can sync its plugins and send hooks.
- 014bdff: User session issuers can now restrict OAuth callbacks to specific hosts, including for dynamically registered and self-describing clients. Leave the list empty to keep existing callback behavior.
- b8a42de: Add `GRAM_OAUTH_CAPTURE_HOSTS`, a comma-separated list of hostnames to refuse, with their subdomains, as OAuth redirect URI, Client ID Metadata Document URL and `jwks_uri` hosts. It adds to the built-in list of public request-capture services and cannot remove from it, so a newly abused echo or capture service can be blocked without a code change. Every `gram` command, including the `help` and `version` commands, reads it at startup and refuses to start if an entry is not a plain lowercase hostname. Only the top-level `gram --help` flag runs without reading it.
- 38e1b53: Platform MCP no longer accepts dynamic client registration. Its OAuth metadata no longer lists a `registration_endpoint`, and `POST /platform-mcp/register` returns HTTP 403 with `access_denied` without reading the request. New MCP clients connect with a client ID metadata document that Speakeasy recognizes, as Claude Code, Codex, OpenCode, and VS Code already do. MCP clients that registered earlier keep signing in and refreshing tokens. An MCP client without a recognized client ID metadata document, such as Cursor, cannot set up a new Platform MCP connection.
- fa52c9c: Platform MCP's `get_mcp_connection_settings` now explains whether the Organization Gateway lists an MCP server. For an MCP server it reports whether the organization serves the gateway, whether the gateway's rules make the server eligible and, when they do not, which rule leaves it off (for example incomplete upstream setup, no usable auth client, Platform tools, or network access that does not allow the public network the gateway is served on), and the next step. Whether one person sees an eligible server still depends on them: their access (which `get_member_mcp_access` reports), whether they hid the server, and whether their connection approved it.
- aec7f44: The MCP connection health API lists a project's suspected MCP connection problems across all its MCP sign-ins, for the Project Overview. Problems are grouped and counted from the project's own failures, in the same order as an MCP sign-in's list. A problem names an MCP sign-in, and an MCP server, only when that page lists the same problem. Only people who can read every log in the project see them. The demo's provider refreshes now record their MCP sign-in and service connection, as production does.
- b9309b4: `POST /rpc/hooks.codex` returns 404, and the TypeScript SDK has no `hooks.codex` method. Codex hooks send their events to `POST /rpc/hooks.ingest`, which the generated Speakeasy hooks plugin already uses. `/rpc/hooks.claude` and `/rpc/hooks.cursor` are unchanged.
- 44cc8a8: A daily job revokes API keys idle 30 days: never-used keys (tracking began 2026-01-29) on any plan; used keys only in free and internal organizations, including just-upgraded ones. It skips keys expiring within 30 days, LiteLLM keys (revoked with their instance) and plugin keys, which have their own rotation rules. Revocations are audit-logged. PostHog flag `idle-api-key-revocation-dry-run` pauses it per organization.
- 927dd41: Let operators turn off Dynamic Client Registration per MCP sign-in. `userSessionIssuers.updateUserSessionIssuer` and `organizationUserSessionIssuers.updateIssuer` accept `dynamic_client_registration_admission_mode` (`enabled` or `disabled`), and both issuer views report the effective mode, which is `enabled` when unset. A disabled issuer refuses `/register` on every authorization server route with HTTP 403 `access_denied`, records the refusal as `registration_disabled` in connection health and as `denied_disabled` on `dcr.registrations`, and omits `registration_endpoint` from its RFC 8414 metadata. Clients registered before the switch keep working. The Platform MCP `get_mcp_client_admission` and `set_mcp_client_admission` tools read and write the mode, the consolidation preflight reports a differing mode, assistants explain a refused registration, and admin MCP server health shows the mode read-only.

### Patch Changes

- 1b07cb1: Deleting an agent identity now withdraws its workload sign-in rules and agent assignments in the same transaction, with the same audit entries and device-key cleanup as withdrawing a rule directly. Previously the rules stayed live after the agent was gone, so the same subject could not be admitted to another agent and the dashboard had no page left to remove them from. Revoking an agent still keeps its rules.
- 3e7c9b9: The `agent_events` ClickHouse table drops `text`, `attributes`, `outcome_message`, `input_content` and `output_content`. This also deletes the conversation content those columns still held. Nothing reads them.
- 2034ec8: New `agent_events` rows no longer store conversation content. The writer leaves `text`, `attributes`, `outcome_message`, `input_content` and `output_content` at their defaults. Rows already stored keep their values until the 90-day TTL removes them or a follow-up migration drops the columns. Nothing reads these columns, so Explore and other reports do not change.
- 1452d5d: A workload that signs in as an agent, to one MCP server or through the device agent, such as a GitHub Actions job using its OIDC token, is now recorded in the security audit log as "signed in as workload", attributed to the agent and naming the issuer and the admitted subject. A device-agent sign-in is recorded for the whole organization, not for one project. Exchanges for a token that covers all of an issuer's MCP servers at once, and the platform and inference exchanges assistant runtimes make on every start, are not recorded. Repeat sign-ins by the same workload for the same agent in the same project within an hour are folded into one entry, so each project's audit view keeps its own. The entries appear, with the issuer that vouched for them, on the Audit Logs Access tab, where search matches the issuer too, and in the agent's Audit trail under "Recent actions by this agent", which now combines the agent's security and configuration events. When either has more than a page of events in the period, the panel says it shows only some of them and points to the audit log for the full record.
  
  Audit log timestamps from the API now include milliseconds. An agent's Recent actions uses them to order the events it shows from its two feeds when they fall in the same second but different milliseconds; the audit log lists themselves still page in the order events were recorded.
- ca3842b: Sign-up through `auth.login` no longer looks up whether the email already has an account. Every sign-up opens the hosted sign-up screen, so the response no longer reveals which emails are registered. Someone who already has an account and starts from the sign-up page is told the email is taken and can sign in from there.
- 2a3c8ec: Speakeasy checks chat-session organization, project, and backing-key authority with a bounded per-service cache and a single database query on misses. Authority changes are enforced within ten seconds, while JWT expiry and individual token revocation remain checked on each request. Database failures do not grant access or become cached authorization decisions.
- 0de687c: Refuse an OAuth Client ID Metadata Document URL or a `jwks_uri` whose host is a public request-capture service (webhook.site, interact.sh, requestbin and the rest of the existing redirect URI list). Previously the rule covered only redirect URIs, so a client could still identify itself by a document hosted on one of these services, or point its key set at one. A client already stored with such a URL stops resolving.
- ba037eb: Deleting a custom domain now removes its routes when Kubernetes refuses the worker's access to the domain's TLS Secret. Before, a refused write to the Secret stopped the deletion early, so the deleted domain kept routing.
- 9846a30: An API key from a disabled or non-whitelisted organization, or one created by a blocked user, now answers 401 on every route. Before, calling a route the key lacked the scope for answered 403 first, which showed the key was still valid.
- d0e6ef1: The deprecated Claude Code hooks endpoint (`/rpc/hooks.claude`) now answers every request with HTTP 200 and an empty result. It no longer reads the request, checks credentials, records events, or enforces policies. Hooks sent through `/rpc/hooks.ingest` are unaffected.
- e00dd9c: Every device agent request made with an API key now checks the "Use the device agent" permission, and signing a member in on the device agent checks a new "Sign members in on the device agent" permission. Existing keys are not enforced yet, so nothing changes for them today.
- d6a852b: The "Use the device agent" permission is renamed from `org:device_agent_sync` to `device_agent:sync`, next to "Sign members in on the device agent". Grants stored under the old name keep working until they are rewritten. "Manage organization" still covers it for people, as before.
- f9cc63c: Hook and telemetry ingestion (Claude Code, Cursor, Codex, `hooks.ingest`, skill uploads and feedback, OpenTelemetry logs, metrics and traces, and LiteLLM) now checks `org:hooks_ingest` on the project named in `Gram-Project` for every caller, in place of `project:read`. Agents and workloads were already checked this way. Ordinary API keys are not yet evaluated by RBAC, so nothing changes for them until they are; this prepares for hooks keys that hold only `org:hooks_ingest`.
- 31342d3: `hooks.ingest` now refuses a request without a credential with the same 401 it returns for a rejected one, and checks credentials before validating the payload. Hook senders already skip the request on a machine that never signed in, so they are unaffected.
- 8a998a4: Serve the hooks@0.3.59 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 159c71d: After signing in from a private MCP server's or gateway's install page, including a bare MCP URL opened in a browser, you come back to the install page. If the session can't be checked, these pages show an error instead of the login page. Search engines no longer index them and link previews no longer show the server's name. A signed-out visitor to an install page is sent to login unless it is a public server's page, so a missing server looks the same as a private one. Public install pages stay open to everyone, except that a custom domain with an IP allowlist only admits allowed IPs. Their link preview and canonical URLs now point at the install page itself, `/mcp/<slug>/install`, on the custom domain when the page was opened there. A public server's page opened from a dashboard link that names a private network or custom domain is not indexed. Install pages are no longer cached.
- 1e9f2d1: `keys.list` accepts `project_id`, `organization_wide`, `scope`, and `last_used` filters, so a caller can ask for the keys bound to one project, the keys carrying one scope, or the keys that were never used or not used for 30 or 90 days.
- b3390e9: Limit how many OAuth clients one caller address can register through Dynamic Client Registration on hosted sign-in servers. A caller over the limit gets HTTP 429 with a `Retry-After` header.
- e219613: Switching to a company account from a refused connect page no longer depends on the `mcp-consent-account-switch` flag, which is removed.
- b95ef07: Revealing a secret found in a tool call's arguments no longer fails with "risk result content is no longer available". New secret findings on tool calls also record that their position points into the tool arguments.
- 91f8056: Risk findings in Postgres no longer store their matched text. Shadow MCP blocks and skill prompt-injection scans stop writing it, shadow MCP finding descriptions no longer include the server's URL or command, and a new cleanup on the admin dashboard's Secret backfills page deletes the text already stored. Exact and regex exclusions now apply only to ClickHouse findings. The Postgres to ClickHouse findings migration command and the Postgres mode of the preset sweep are removed, since both needed the matched text.
- fd5dcd8: Drops the `match` and `spans` columns from Postgres risk findings.
- d735858: Removes the risk results plaintext cleanup from the admin dashboard's Secret backfills page, since it has nothing left to clean.
- ed55655: A role that can read only some MCP servers now sees those servers' addresses, tunnel status, and the remote, unproxied and tunneled servers behind them. These calls checked read access on every MCP server in the project. Such a role could open a server, but its addresses, tunnel and gateway lists came back refused, and the dashboard showed the server as having no URL and the MCP page as having no gateways. Each call now checks the servers involved: lists keep the entries the caller can read, and a tunnel can be read by anyone who can read a server that uses it, unless a block names one of those servers. A caller who can read every MCP server still sees every entry.
- 9cec751: A role that can read some MCP servers now sees the gateways it can read: in the gateway list, on a gateway's page and member list, in Command K, and on the gateway's private install page. It also sees the traffic charts of tunnels its servers use. Before, these asked for read access on every server in the project and returned "permission denied". A block on a gateway hides it everywhere, and a block on a server hides it from the member lists of gateways that include it. People who can read every server see the same as before.
- 527c420: A sign-in waiting on a key set fetch that another request started no longer fails when that other request hangs up: it gets the shared fetch's result. If something inside Speakeasy fails unexpectedly during that fetch, the requests waiting on it fail and the next fetch starts fresh. ID-JAG, `private_key_jwt` client, and workload grants answer that failure as a server error instead of a rejected credential.
- fb8b081: API keys, agent principal credentials, and device agent tokens no longer authenticate for an organization that is not whitelisted. They are refused the same way as for a disabled organization, so turning off an organization's access cuts off its API access as well as its MCP servers.

## 2.48.0

### Minor Changes

- 76e0e27: Staff can now browse the AI client catalog in the admin dashboard. The new AI clients page lists every product stored in the database, with search and an option to show deleted products. Each product page shows its device signatures, the names it reports, its documents (whether each is on, is a pattern, and has been checked), and how many organizations block it. Products can also be found by name or ID from the command palette. The pages are read-only.
- 624109b: Staff can now review AI clients that are not in the catalog and completed a token exchange with an issuer that accepts any client. On a public server that exchange can happen without a user signing in. A new Review queue tab on the AI clients page in the admin dashboard lists them, with the clients seen by the most organizations first. Each client page shows which issuers and organizations saw it. Staff can dismiss a client, with a reason, or mark it customer-specific. A decision is final, and the client does not return to the queue.
- 8c078f4: Automatic refresh of OAuth connections is now always on for every organization. The automatic session refresh policy setting is gone from the dashboard, the API (`productFeatures.setRemoteSessionAutoRefreshPolicy`), the staff admin dashboard, and the Admin MCP. Consent screens show auto refresh as on, and the background keepalive refreshes every eligible connection whatever its stored preference, except in disabled organizations.
- ad52a9f: Require explicit user confirmation on the Speakeasy CLI, hooks, and device sign-in page before switching organizations or authorizing a one-time PKCE code. Display server-derived organization, project, access scope, and loopback destination details before approval, refuse sign-in links without a valid S256 PKCE challenge or loopback callback URL, enforce loopback callback validation and confirmed organization matching on `cliAuth.authorize`, support `key_scope=hooks` in `cliAuth`, and use PKCE `S256` and `cliAuth.redeem` for `speakeasy-hooks` browser sign-in.
- 4db0dd1: agent.getPlugins now also fills managed_tool_config with the managed-layer settings resolved from device config profiles, behind the same rollout flag as tool_config. Agents write it to Claude Code's managed settings, which users cannot override; agents that predate it ignore the field. The policy etag covers it.
- 3825dd4: Adds the deviceProfiles management API for device config profiles. Admins can create, update and delete profiles that configure Claude Code on managed devices (an inference endpoint, or env and permissions settings, at the user or managed layer), replace the ordered rule list that assigns profiles to audiences, and check the settings a person's devices would receive, with the rule behind each value. Rule lists come back with a warning for any rule that contributes nothing. Every change is audit-logged. Devices do not receive these settings yet.
- f7fba40: Adds Platform MCP tools for device config profiles: list, read, save and delete profiles, read and replace the ordered rule list, and check what settings a person's devices receive and which rule set each value. Saves pass the management API's validation reasons through as given, rule saves return the "contributes nothing" warnings, and every write needs the user's confirmation and the version it was read at.
- a440e8f: Device agents can now receive Claude Code settings from device config profiles. When an organization has device config profiles turned on, agent.getPlugins fills tool_config with the user-layer settings resolved from the profiles whose rules match the polling person, and the policy etag covers them. Organizations without the rollout flag, or people no profile applies to, see no change.
- 8720309: Plugin publishing and marketplace downloads now use a verified GitHub repository ID. Staff can preview and apply bindings for existing repositories in batches, provision a replacement when the original repository cannot be verified, and replace an existing binding after a repository is deleted, renamed, transferred, or made public, or after the GitHub App is reinstalled. Staff activity labels the new binding events.
- 35320ea: Remove the legacy packages feature. The `packages` and `integrations` services are gone, and `deployments.create` and `deployments.evolve` no longer accept `packages`, `upsert_packages`, or `exclude_packages`. Older clients that still send them alongside OpenAPI or function changes get a normal response and the values are ignored, but a request that only changes packages is now rejected for having no OpenAPI or function asset. Evolve and redeploy no longer copy package installs, so deployments become package-free over time. Deployments still return `packages`, always empty, so older clients keep working. Tools from a package that an existing deployment installed no longer resolve, though an MCP server can keep listing them for up to an hour from its toolset cache after rollout. The dashboard drops the Integrations page and the assistant onboarding `list_integrations` tool, and redeploy previews no longer count packages.
- 4f788ba: `POST /rpc/projects.setOrganizationWhitelist` returns 404, and the TypeScript SDK has no `projects.setOrganizationWhitelist` method. Staff change an organization's whitelist status in the admin dashboard, which handles every organization, including ones with a trial record. Scripts call `POST /admin/organization.update` on the admin server with `id` and `whitelisted`, a `gram_admin` session cookie, and an `Origin` the admin server accepts. The Admin MCP `set_organization_whitelist` tool requires Admin MCP writes and `admin:write`, and refuses organizations with a trial record. Every path records an audit event in the same transaction as the change.
- 65296eb: Customer-supplied model provider keys are retired. The `modelKeys` management endpoints, the "Model provider keys" section in project settings, and the `custom_model_keys` product feature are removed. All inference now uses the organization's platform-managed keys.
- 1709a0a: `workloadIdentities.withdrawIssuer` accepts `check_expected_rules` and `expected_rules`. With the check on, the withdrawal is refused with a conflict unless the issuer's active access rules, and the agents assigned to them, are exactly those listed, so a caller never removes rules it did not review. An empty list then means the caller expects none.

### Patch Changes

- 8313a2b: `access.requestAccess` now derives stored access request resource labels on the server from the resolved resource inside the caller's organization rather than persisting the client-supplied `resource_name`, refuses resource IDs that do not resolve in the organization, and labels wildcard selectors as "Every resource" across API responses, Slack cards, and the dashboard.
- 3a7da2e: Access request audit log entries and their events name the target by its selector (the resource id, or "Every resource"), and the audit log API returns stored access request entries in that form. Slack access request DMs to a recipient who is not an active organization administrator with live `org:admin` and an unblocked account close without request details once the request is decided. `mcp:connect` request labels use the server's own name, slug or id, including on completed requests. The device agent approval queue applies the administrator's read permissions, read blocks included, to each request's label.
- 195687c: An organization's block on an AI client keeps applying after Speakeasy removes the client from its catalog or turns off its sign-in documents. Blocks on clients that were already removed had quietly stopped applying. They start applying again when this ships. Admins can see these blocks in Shadow AI, and can change or clear them. They cannot add a new decision for a removed client.
- 7a21341: AI integration API keys and Anthropic inference signing secrets are now stored only under each organization's own encryption key. The first save creates the organization's key if it has none. Keys saved before are not copied and no longer read: they stay in place, unchanged, and show as unset until an admin enters them again. Until then, usage polling skips those integrations, and an enabled inference hook denies requests. When an admin enters a key again, each sync resumes where it stopped, as long as the scope is unchanged and the position is under 30 days old. Model provider keys and Speakeasy-managed OpenRouter keys are unchanged.
- 7b89b57: Claude's confidential client joins the CIMD known-client catalog as "Anthropic (Claude enterprise sign-in)". Presets-mode issuers now admit its client_id (`https://claude.ai/oauth/mcp-oauth-client-metadata/confidential_client`), which Claude uses with `private_key_jwt` client authentication for enterprise-managed authorization (ID-JAG) token requests.
- d81e70b: Internal: adds the `cimd_client_candidates` and `cimd_client_candidate_sightings` tables, a staff review queue for client ID metadata document URLs that no catalog entry covers and the issuers and organizations that saw each one.
- 43f35bc: Assistant memory management endpoints require per-assistant authorization within the caller's project: `assistantMemories.list` and `assistantMemories.get` require `assistant:read` on the owning assistant, and `assistantMemories.delete` requires `assistant:write` on the owning assistant. Get and delete requests for a memory with no owning assistant require project-wide `assistant:read` or `assistant:write`. Get and delete requests for a missing memory, or for a memory whose owning assistant the caller is refused, require the same project-wide grant and return `404 Not Found` when the caller holds it, so both cases return the same status, denial headers, body, and access challenge. Nil UUID identifiers return `400 Bad Request`.
- f8731cf: `/chat/completions` now checks the chat named by the `Gram-Chat-ID` header before it calls the model. A caller can continue a chat it owns or start a new one with a fresh id. A chat that belongs to another user is refused unless the caller could already change it (a project API key, or a member with `chat:write`), and a chat in another project returns 404, including when `Gram-Skip-Capture` is set. Before this, a member or an embedded chat end user could append to another user's chat, and a caller in another organization could push model output into a chat's live turn stream.
- 32f3fe8: Issuers that accept any client now remember clients the AI client catalog does not cover, so staff can review them later. A client is recorded only after it completes a token exchange, once per client, with the issuers that saw it. On a public server that exchange can happen without a user signing in. A one-time startup backfill records the clients these issuers already know that still have a live session. Sign-in behaves exactly as before, even when recording fails.
- 51fa1a5: The Claude Code hooks endpoint (`/rpc/hooks.claude`) now records an event only when the request carries a valid API key and project, or a valid device-agent token. A request with no credentials, or with an API key that fails to authorize, still gets an allow response, so the hook script never blocks tool calls, but the event is not recorded, buffered, or attributed to any organization, and policies are no longer enforced for it. A refused device-agent token and a denied agent key still get errors.
- 7a0e34c: The consent page's tool list loads after a sign-in through the organization's identity provider. It failed with "Couldn't load this server's tools" because its requests left out the sign-in browser cookie.
- 10a275e: Apply sensitive-content session checks and require active RBAC enforcement in `authz.Engine.ResolveReadScope` when resolving `log:read` and `chat:read`. Support and impersonated sessions on non-demo organizations, as well as callers without enforced RBAC (including legacy API keys and sessionless contexts without an enforced acting surface), receive 403 Forbidden on content-scoped reads (`telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.searchChats`, `telemetry.listToolUsageTraces`, `telemetry.listHooksTraces`, and log-scoped `mcpConnectionHealth` endpoints). Signed-in member sessions, OAuth-authenticated Platform MCP sessions, and the demo organization follow their standard access rules.
- 64d67a0: The control server no longer exposes `/debug/pprof` or `POST /panic` by default. Set `GRAM_CONTROL_DEBUG_ENDPOINTS=true` (flag `--control-debug-endpoints`) to turn them on for a debugging session. `/healthz` and `/livez` are unchanged.
- 2c2c037: Certificates for custom domains now get a new private key each time they renew. Before, a renewed certificate kept the private key of the certificate it replaced. Existing custom domains pick this up the next time their routing is updated.
- ae45f04: Custom domain reconciliation and deletion remove a domain's unhashed-name primary, root and well-known root Ingresses when the domain is bound to its hashed resource names. An Ingress is removed only when it is annotated with the domain's ID, or is unannotated with a host rule that matches the domain.
- 422ea04: Custom domain Kubernetes resource names include a hostname digest, verify resource ownership on updates and deletes, and wait for domain verification before provisioning routes.
- 9db18b4: Updating an OTEL data export destination preserves omitted stored header values only when the submitted `endpoint_url` is byte-for-byte identical to the stored value after trimming surrounding whitespace. Any other `endpoint_url` difference (including case, default port, or a trailing slash) requires supplying every header value explicitly.
  
  OTEL data export relays and route test requests do not follow HTTP redirects, return 3xx responses directly, and skip delivery for disabled organizations and deleted projects. Data export mutations require an enforced `org:admin` grant. The dashboard destination editor clears stored header value placeholders and requires re-entry when the trimmed endpoint URL differs from the stored value.
- e559a2b: Make the shared demo organization read-only. Every change a demo visitor tries is refused with one clear "This demo is read-only" message, while every page stays readable: admin pages open through a new demo-only `org:demo_admin_read` scope, and the project home shows the overview without the Project Assistant. Other organizations are unaffected.
- 115dde8: Ignore Stripe webhook events whose customer resolves to the shared demo organization, so billing events never change its plan.
- f7fba40: Add a Profiles page, marked Preview, to the Secure section of the sidebar for organization admins. The page lists the organization's rules (drag a rule, or use its menu, to reorder it), the profiles as cards with their layer and settings, and Check a person, which shows each harness's settings for an email and the rules that set them. Each profile opens an editor for its name, layer (user or managed), harnesses and configurations: an inference endpoint (Amazon Bedrock, Google Vertex AI or a gateway) and custom config. Profiles are searchable by name in Command K, and the Platform MCP device profile tools now link to these pages.
- f7fba40: Seeds device config profiles and their rule list in the demo organization and local development: Default, Dev - Bedrock us-east-1, Data - Vertex us-east5, Contractors (managed permissions) and Internal gateway, assigned to a person, the Contractors and Dev roles, the Data Platform directory group and everyone.
- a8ae4e3: Saving an MCP endpoint locks the named custom domain only when it belongs to the caller's organization. A custom domain that does not exist, is deleted, or belongs to another organization returns one identical error for each save path.
- c131923: Require a signed-in platform administrator session for `organizations.sendEnterpriseAdminOnboardingEmail`, refusing non-staff callers, API keys, and impersonated user sessions with 403 Forbidden. Bound each request to at most 25 validated, deduplicated recipient addresses and suppress duplicate deliveries and audience updates per organization and recipient for 24 hours.
- b90d94b: Encode HTTP tool path parameters before substituting them into upstream URLs, reject dot-segment path parameter values, and verify the joined request URL stays within the configured server base path.
- 271d5fd: Deleting an MCP server or sign-in issuer no longer times out in projects with many user sessions.
- fffcbe8: The Gemini Conversations import is now behind a feature flag while it is rebuilt to work without an uploaded service account key. With the flag off, the dashboard hides it, the server refuses setup and retries, and scheduled syncs stop calling Google. Admins can still view and delete a saved connection.
- 45758bf: Evaluating a prompt guardrail against a chat (`riskEvals.evaluate`) now requires an enforced RBAC grant, org admin, and read access to that chat: a `chat:read` grant covering it, or, for a signed-in member, owning the chat or, for an agent-only chat, owning or holding `agent:write` on its agent. Outside the demo organization, it is refused in support and impersonated sessions.
  
  Tool approval reads (`risk.listApprovals` and `risk.getApproval`) return the call's arguments and the agent's reason only to callers with an enforced RBAC grant that are not in a support or impersonated session (the demo organization keeps them in those sessions). Other authorized callers still receive the request, with `content_withheld` set, an empty preview, no reason and `can_decide` false. For those callers, `risk.decideApproval` returns 403. The dashboard shows withheld arguments and reasons as withheld.
- aded324: Hosted MCP clients must finish consent in the browser that started authorization. Revoking a client also covers sessions being issued while revocation is in progress.
- 383c60c: The MCP install page override URL must be an `https` URL on a DNS host name (no IP literal or user information), with a port of at most 65535, and only printable ASCII characters (no spaces or backslashes, valid percent escapes). `mcpMetadata.set` returns 400 for any other value, and the install page renders the default page for a stored value that fails the check. The redirect goes to the stored URL as saved, without the visitor's query string. A session-gated install page (a private server or a gateway) requires `project:read` on the server's project and `mcp:read` on the server, the grants the management API asks for to read it; other visitors see the not-found page. The dashboard checks the override value with the same rules and leaves an invalid stored value out of a save.
- 6cdc4a4: The hosted MCP install page builds every copyable snippet on the server: shell arguments are single-quoted, JSON is produced by an encoder, and TOML strings are escaped. Every environment variable name in a snippet matches `^[A-Za-z_][A-Za-z0-9_]{0,127}$`; a display name that does not convert to one appears as `MCP_VARIABLE_<n>`. `mcpMetadata.set` requires a newly written user-provided variable name to match `^[A-Za-z0-9_.-]{1,255}$`, and a newly written header display name to be at most 128 characters and form a valid HTTP header name; other requests receive 400. Names already stored are accepted as stored.
- 3d6a11d: Opening an organization invite link shows a confirmation page with the organization name and the invited address, and changes nothing. The invitation is accepted only when that page's form is submitted from the same browser with its single-use confirmation nonce. A browser signed in as a different user is asked to sign out before joining.
- 3234642: Ordinary API keys can no longer change how an organization is administered. Creating, changing or deleting roles, changing member roles, directory role mappings and review, MCP server audiences, access challenge resolutions, and the organization's AI and device integration settings now return 403 to an ordinary API key, including one bound to a single project. Use a signed-in organization admin for these changes. Agent API keys keep the permissions their grants give them.
  
  For workload identities, an ordinary API key can still manage its own project's tier with `project_scoped`. It now gets 403 when it writes the organization tier, creates a device join token, or sets the agent of a subject that the organization tier or another project also admits. Reads and the remaining project-tier operations are unchanged.
- 6781184: Ordinary API keys can no longer change organization settings that need an organization admin. Creating, changing or deleting organization remote identity providers, their clients and sessions, MCP approval decisions and research, data export destinations and routes, risk policies, detection rules, exclusions, false positive marks, quarantine releases and bypass decisions, budgets, and skill efficacy settings now return 403 to an ordinary API key, including one bound to a single project. Use a signed-in organization admin for these changes. Reads are unchanged, and agent API keys keep the permissions their grants give them.
- 7e233c6: The local Functions provider (`--functions-provider=local`) starts only when `--environment` is `local`; the server, worker, MCP and private ingress commands exit with an error otherwise. The local runner process receives an allowlisted environment (`PATH`, `HOME`, temporary directory, TLS certificate paths, its logging and concurrency settings, and its function identity) instead of the server's full environment.
- 5bbb04b: Connecting to an MCP server now always opens the identity provider on its sign-in screen. While the sign-up waitlist was on, a signed-out person connecting an MCP server landed on the "Join the waitlist" form and had to find the sign-in link beneath it. This covers MCP server sign-in, dashboard-started connects, restarted sign-ins, and Platform MCP. Dashboard login is unchanged.
- dcde5db: Hosted MCP requests carrying the `Gram-Environment` or `Speakeasy-AI-Environment` header require `environment:read` on the selected environment unless that environment is already attached to what is being called: the serving toolset's default or linked environment, the fronting MCP server's environment, or the calling assistant's environment for that server. Callers outside RBAC enforcement are restricted to attached environments, and unreadable or unknown environment slugs receive identical forbidden responses.
- 01af01a: Platform MCP endpoint slugs resolve their owning organization by the longest matching organization slug prefix (or exact organization slug match) across endpoint management, Platform MCP, and toolset slug paths.
- 7609dbb: Enforce Bot Framework token audience and HTTPS `serviceurl` checks, a five-minute activity timestamp freshness window when `timestamp` is present, trigger-scoped canonical activity body deduplication (65-minute retention, with the dispatch workflow id derived from the canonical body), and per-conversation (30/min) and per-instance (120/min) dispatch rate limits on the Microsoft Teams trigger. Stale and replayed activities receive HTTP 200 without dispatching and are logged at info level; rate-limited activities receive HTTP 429 without dispatching; activities carrying a malformed `timestamp` receive HTTP 400.
- a5c32e6: Enforce organization serving eligibility on OAuth resumption, shared authorization server endpoints, connection recovery, remote login completion, and stored gateway Code Mode refreshes. Unserved organizations receive 404 or equivalent refusal responses without persisting sessions, consents, clients, or upstream tokens.
- eab7217: Hold each enterprise admin onboarding email recipient with a two-minute lease owned by the sending request, so a claim left by a stopped request expires and a retry delivers the email under the same provider idempotency key. Bound each onboarding recipient in the request schema to the 254-byte mailbox limit. Validate invitation, setup-task assignee, and onboarding recipient addresses with one shared rule: a bare ASCII mailbox of at most 254 bytes with a dot-atom local part of at most 64 bytes and a domain of hostname labels (letters, digits, and inner hyphens, at most 63 bytes each) whose top-level label is not all digits.
- 2abe882: Prompt injection detection requests to OpenRouter's Decisions API now carry the organization id as `user`, as completion requests already do, so their usage is attributed to the organization when a shared federated key is used.
- 684de1c: OpenRouter usage is now read from the usage ledger, which meters every platform-billed generation whichever credential sent it: the dashboard credit meter, spend caps, the admin key usage view (rounded to cents) and credit-threshold alerts all use it, and the credits poll no longer decrypts organization keys. Invoice spend comes from the ledger too. For an organization's own key it switches only from the ledger's first complete day, so earlier spend reported by OpenRouter is kept, with the organization's federated usage on those days added to it.
- ea86fd3: Inference through a federated OpenRouter identity now enforces each organization's monthly limit locally: once its metered usage of a key type this UTC month reaches the limit in its row, further requests fail with the same insufficient-credits error OpenRouter's 402 produces, until the month resets or the limit is raised. Usage is cached per process for 15 seconds, so requests can overshoot the limit by what is recorded in that window. Organizations still using their own key keep OpenRouter's enforcement.
- 8a07f45: Organizations that use OpenRouter through federated access tokens now get a policy-only row in `openrouter_api_keys` on first use: it holds their monthly limit and disable causes but no key material or key hash. Trial demotion, billing lockdowns, admin locks, limit refreshes and spend caps therefore apply to them as they do to organizations with their own key, entirely locally, since there is no upstream key to update. Their usage is read from the usage ledger. Such a row is never given a key of its own: without federation, its inference is refused.
- 309d09c: Organizations no longer have OpenRouter keys of their own. Inference authenticates only with federated access tokens; a process without a federation policy for the key type it needs fails with `ErrFederationRequired`. Nothing mints, stores, decrypts or updates an organization key upstream, and the provisioning key and `OPENROUTER_PROVISIONING_KEY` are gone. Limits and disable causes live only in each organization's row, invoice spend is collected only from the usage ledger, and organization encryption no longer seals OpenRouter key copies. Generated code no longer reads `key_encrypted`, `key_org_encrypted` or `key_hash`, ahead of the migration that drops them.
- ef59631: The daily OpenRouter spend job now checks the usage ledger's federated traffic against OpenRouter's spend for the shared key it acts as, for the most recent final day, once `OPENROUTER_FEDERATION_INFERENCE_KEY_HASH` or `OPENROUTER_FEDERATION_INTERNAL_INFERENCE_KEY_HASH` names that key. Differences beyond the larger of one cent and one percent are logged and reported as metrics; the check changes no data and never fails the job.
- 0ead556: The server meters every OpenRouter generation billed to a platform key (completions, embeddings and Decisions) into a per-organization usage ledger, with a running daily total per key type. A generation recorded twice is counted once. Nothing reads the ledger yet: it accumulates alongside OpenRouter's own per-key spend so the two can be compared before limits and invoices move to it.
- 2dc627d: The server can authenticate to OpenRouter with short-lived access tokens obtained through workload identity federation instead of stored keys. Each workload exchanges its own identity token for one of three identities: customer-facing inference, platform-initiated inference, and read-only management. Federation is off unless a policy id is configured, and each identity can be turned on separately.
- 30553be: Outbound requests to tenant-supplied URLs apply stricter network rules. OAuth protected-resource discovery requires an https resource URL and follows only https redirects without credentials, up to 10 hops. The hosted MCP catalog address is reachable only over https on port 443 at the catalog domain, which `GRAM_REMOTE_MCP_CATALOG_DOMAIN` sets (default `catalog.speakeasy.com`). Guarded HTTP clients ignore proxy environment variables. `GRAM_DISALLOWED_CIDR_BLOCKS` adds ranges to the default block list. MCP client registration and token requests and tool client-credentials token requests do not follow redirects.
- 9d1f5cf: Outbound HTTP client and redirect URL builders escape untrusted path segments with `url.PathEscape`, reject empty or dot segments (literal or percent-encoded), and verify the joined path stays under the configured base URL. Shared skill page redirects validate the share token format before redirecting.
- f25dbae: Platform MCP result card links escape each route value as one dashboard path segment and check that the link stays under the dashboard URL. A route value or dashboard path with an empty, "." or ".." segment (literal or percent-encoded), a "/" or a "\" inside one segment, or a path outside the caller's organization projects produces no link to that page; the card falls back to the section index when one exists.
- b4c8d10: Plugin reads no longer fail for the whole project when one plugin server has no usable address; that server comes back with an `address_issue` code, and publishing or downloading a package now refuses it with a 412 that names the server, plugin and reason instead of a 500.
- e6a896e: Proxied remote and tunneled MCP servers without a user-session issuer now check that a project-bound API key matches the server's project, matching hosted MCP server behavior. Keys bound to the server's project and organization-wide keys continue to work as before.
- b05d456: Refuse API key creation and admin portal setup link generation from support and impersonated user sessions with 403 Forbidden, matching device enrollment.
- 0f6658d: Require an enforced RBAC grant to reveal risk result matches (`risk.unmaskResult`) and scanned MCP execution payloads (`risk.revealResultPayload`). Callers for whom RBAC is not enforced now receive 403 Forbidden. Signed-in users holding the required `chat:read` grant (or session ownership where applicable) are unchanged.
- 9297fc8: Streams and admin now read AI provider keys with the organization's own encryption key once an organization has moved to it. Streams needs the organization encryption settings to start outside local.
- 64d3349: Upstream MCP tool listings enforce a 16 MiB per-response and 32 MiB aggregate decompressed response body limit, a 2,000-tool limit, a 1,000-page pagination limit with cursor cycle detection, a 1 MiB per-tool schema limit, and a 16 MiB aggregate schema limit; failed catalog refreshes hold the 1-minute cooldown alongside singleflight deduplication and report a refresh failure on catalog misses during the cooldown. OpenAPI deployments and evaluations enforce caps on documents per deployment (50), paths and operations per document (5,000), schema nesting depth (64), schema inlining cycles (50,000), per-operation and total inlined schema size (4 MiB / 64 MiB), a 30-second evaluation deadline, and panic recovery in extractor goroutines. External MCP OAuth metadata discovery responses are capped at 1 MiB.
- cc2f5c8: Linking a toolset to an environment (`environments.setToolsetLink`) now requires the toolset to be in the caller's project and returns `not_found` otherwise. A project can no longer replace or take the environment link of a toolset in another project or organization.
- ae128fb: Deduplicate GitHub and Linear trigger webhook deliveries on the trigger instance and a SHA-256 digest of the signed request body. GitHub deliveries are held for 31 days once Temporal confirms the dispatch. The GitHub trigger checks `X-GitHub-Event` against the signed payload shape for every supported event type, and the Linear trigger requires a signed `webhookTimestamp` within five minutes. Duplicate deliveries receive HTTP 200, are logged at info level, and are not dispatched.
- fa53de8: A user-info cache fill rereads the user's platform-admin status and organization memberships from the database after it writes the cache entry, and deletes the entry when they differ or cannot be read, so organization memberships removed during a fill are not cached afterwards. Session validation derives organization membership, email and platform-admin status from one user-info read.
- 833876c: Require the `producer` API key scope for the `variations` service endpoints (`variations.upsertGlobal`, `variations.deleteGlobal`, `variations.createGlobal`, `variations.listGlobal`, and `variations.listGroups`). Align `variations.upsertGlobal` and `variations.deleteGlobal` RBAC checks with `variations.createGlobal` by requiring `mcp:write` on the project, and update the dashboard source tool editor permission gate to match.
- 85c0611: A pending invitation refuses organization creation only when the inviting organization has a verified domain matching the invitee's email domain. The Platform MCP sign-in and the dashboard sign-up, register and assistants paths apply the same rule. Any other invitation into an organization with the Platform MCP enabled is listed on the Platform MCP organization form as an optional choice, beside the option to create an organization.

## 2.47.0

### Minor Changes

- cb64547: Add a bulk disable to the admin organizations page. Upload a CSV with an `id` or `slug` column, review the matched organizations (id, slug, name, account type, and whether each is already disabled) along with any the file named that could not be found, then confirm. Each confirmed organization is removed from the whitelist and disabled in a single transaction, with the same audit events as disabling one at a time.
- 68d18fa: Add a staff switch in the admin dashboard that turns self-serve signup off across all organizations. While it is off, new self-serve organizations and self-serve trials are refused with a message pointing to sales.
- 631693d: New self-serve free trials start after an organization admin adds a card. The card is saved with Stripe and is not charged during the 14-day trial. Prepaid cards are not accepted, and a card can start only one free trial. Until a card is added, the organization shows a **Start your free trial** page; members who are not admins are asked to contact an admin. When the trial ends, the saved card is offered when you start pay-as-you-go billing. Trials that are already running are not affected.

### Patch Changes

- 6dc2d1c: MCP clients configured with a URL that serves no MCP server now get JSON errors they can read instead of a parse error. The "mcp server not found" message says how to find the server's current URL in the dashboard. Requests from MCP clients to MCP URLs that match no route, such as a server URL with an extra path segment, answer with a JSON or JSON-RPC error instead of a plain text page. Root OAuth and OpenID discovery documents and `POST /register` on the dashboard answer with a JSON 404 instead of the dashboard page. Stream and session termination requests for an unknown MCP server answer not found instead of 405. A disabled MCP server now answers metadata, registration, stream, and session termination requests exactly as a missing one does.
- 1f3d972: MCP clients that signed in before their server's MCP sign-in moved to the authentication host, including servers moved or consolidated onto a shared authorization server that uses it, can refresh again without clearing stored credentials. The MCP host keeps serving authorization server metadata under the issuer those clients recorded, and its token and revocation endpoints accept client assertions signed for that issuer. Clients whose registration did not move with the server get `invalid_client` and must sign in again.
- e3bc505: Stop function runner tokens from authenticating while their organization is disabled. Disabling an organization now also cuts off its function runners' calls to the server, and enabling it again restores them. Runner tokens of a deleted project are refused as well.

## 2.46.0

### Minor Changes

- c4a27a1: Add staged hooks rollouts that clear a growing share of organizations for a new hooks version and advance after each 24-hour soak.
- 62aff2b: The Project Assistant now knows what the user was just doing in the dashboard. The dashboard keeps a short log of the pages the user opened, the result of each action they took, the errors it showed them, and repeated failures of the same action. When the user opens the docked assistant, the new `assistants.inferIntent` endpoint reads that log with a small model and returns the user's likely goal and blocker, a one-line opener, and up to three prompts written for that task. The dock shows them above its usual suggestions. Each message to the assistant also carries the log and the inferred goal in its `<dashboard_context>` block, so a question like "how can I see if this worked?" is answered about the action the user just took instead of with a clarifying question. The log stays in the browser and goes only to Speakeasy's server, it names API calls but never their arguments, and the endpoint stores nothing. The dashboard side is behind the `assistant-activity-context` feature flag. Chat titles and summaries now skip a leading `<dashboard_context>` block.

### Patch Changes

- 6293c96: Limit each user to one organization in a single shared rule. Self-serve organization creation refuses a user who already has one, and an organization that arrives from the identity provider for such a user is disabled and recorded as `organization:disabled_by_membership_cap`.
- 6041fe4: Hook events and telemetry that were queued before an organization was disabled are no longer processed after it is disabled. Queued logs, metrics and spans are dropped, signal evaluation skips its messages, and risk scans leave captured messages unscanned so they are scanned if the organization is re-enabled within the scan window.
- 0ba3402: Disabling an organization now also stops its Anthropic inference webhook, which denies every signed request, its plugin marketplace install URLs, device enrollment with join tokens issued earlier, Channels, scheduled device integration syncs, AI integration usage polls and Okta application syncs, public skill share links, and signed chat attachment URLs. Each takes effect from the next request or run, and resumes when the organization is re-enabled.
- cb06354: Session handoff links from a disabled organization no longer open. The link is not used up, so it works again if the organization is re-enabled before the link expires.
- 54d9746: Platform MCP checks on every request whether the organization has been disabled, and denies access to disabled organizations, including through tokens issued before the organization was disabled.
- 8f88305: Speakeasy no longer publishes plugins for a disabled organization. The hourly plugin sweep skips its projects, and any publish already queued when the organization was disabled is refused without retries, so its plugin marketplace gets no new commits and no new plugin API keys.
- 2dc93ed: `render-platform-mcp` reads its server URL from `--server-url` or `GRAM_SERVER_URL` and no longer falls back to a built-in host.
- 94cba25: Gateway admission telemetry now attributes agent and workload requests to the actual caller, including rejected organization-gateway requests.
- a9419d5: Tool calls now keep saved configuration (saved environments and resolved OAuth access tokens) apart from `MCP-*` request headers.
  
  - A server URL sent as a request header is used only when the server has no system or saved configuration.
  - An OAuth token URL override is used only when it comes from the same layer as the client ID and secret, or a lower one: a request header needs both sent as headers, and a saved environment's needs neither set in system environment. Otherwise the configured URL applies.
  - A cached client credentials token is reused only by calls with the same client secret.
  - A variable set to system-provided or to none is no longer taken from a request header, on servers with or without a default environment.
  - For function tools and resources, a request header no longer replaces a value that system environment or saved configuration sets, unless the variable is set to user-provided.
  - Resource reads apply per-variable provider settings to configured values the same way tool calls do.
  - Tool call arguments no longer set environment variables.
- 4b3c3f1: Speakeasy no longer serves any MCP server, organization gateway or agent gateway that belongs to a disabled organization or to one that is not whitelisted. Such requests answer as not found, from the next request after the flag changes, and the dashboard stops offering the organization gateway.

## 2.45.0

### Minor Changes

- 5cecfc1: Each intent-policy analysis now records its results. Every tool call judged on the intent policies analysis page is published as a `gram.intentpolicy.v1.Assessment` event, and `gram streams` writes those events to the lake as daily-partitioned Parquet under `gram.intentpolicy.v1.LakePrimary/`. Each row says who ran the analysis (organization, project, user), which session and tool call it judged, the guardrail version, the evaluator and model, every label and contract outcome, the final decision, cost and latency, and when the call happened and when it was judged. Tool arguments are left out; a row carries only their size. Publishing never waits on Pub/Sub or fails the analysis.

### Patch Changes

- fc4921c: A risk policy evaluate grant that names a server (`server_url` or `server_identity`) is now refused when saved. A policy's audience is the same on every server, so such a grant applied everywhere despite naming one server. Bypass and block grants still take a server.
- 2c4200a: Staff can preview and apply the plugin marketplace token backfill and the function runner key organization backfill from a temporary **Secret backfills** page in the admin dashboard. Both run inside the admin server, so nobody needs database write access or the platform key on their machine.

## 2.44.0

### Minor Changes

- 4bb4d5f: Show how far the current hooks release has reached on the admin Hooks rollout page: how many organizations the pins clear for it, how many marketplace repositories have republished it, and how many installs report its binary version. The staff Admin MCP gains a read-only `get_hooks_release_progress` tool.
- 38df61f: Organization administrators can now see pending access requests in the device agent. `agent.listPendingAccessRequests` lists the organization's pending requests, newest first, each with a link that opens it in the dashboard to approve or deny; anyone who is not an administrator gets an empty list. It accepts only a per-user device agent key and is off unless access requests are enabled for the organization. Access requests can now also carry a suggestion of how long the requester needs the access, from the dashboard request form: a duration counted from approval (1 hour, 2 hours or 4 hours), or a deadline such as the end of their day, sent as `requested_until` and stored in UTC. The Slack card shows it ("Asked for 2 hours" or "Asked until" the requested time) and opens its time menu on the matching choice, and approving End of day on a request with a deadline gives access until that deadline.
- 92e2d04: Members can now ask for temporary access from the device agent. `agent.listRequestableAccess` lists the temporary permissions the signed-in member can still ask for, with the projects they can ask for each on, plus their own pending requests. `agent.requestAccess` files one, with an optional message and either a duration (1, 2 or 4 hours) or a deadline such as the end of their day, and notifies administrators the same way as a request from the dashboard. When a delivered MCP server says the member has no access, `agent.getMyConnections` now names the exact access to ask for, so the device agent can request it in one step. Both endpoints accept only a per-user device agent key and are off unless access requests are enabled for the organization.
- eb154bd: Intent-based policies now use six reusable primitive labels and ten composed rules, adding protections against broadcasting personal data and making unreviewed public releases.
- b5a6e25: `telemetry.getObservabilityOverview` takes `tool_calls_only`. When set, chat, token, cost and session duration figures come back as 0, and overviews of two hours or more can be read from pre-summed tool call counts instead of raw logs, with periods aligned to 15-minute boundaries.

### Patch Changes

- 6186112: The MCP gateway no longer sends a `mcp_server_tools_list` analytics event for every `tools/list` request. No reports used it, and it was the largest share of product analytics volume. Hosted MCP servers still send `mcp_server_count`.
- 5a611c9: The admin encryption transitions list now shows only organizations with values for the selected use case by default, with how many values each has and when one was last written, most recently written first. Staff can switch to every organization or sort oldest first, and the state counts follow the filter.
- 637f8cc: The Agent Feedback tab, the MCP feedback API description and the `mcp_feedback.submitted_v1` webhook payload now say that secrets and personal data in a report are masked on a best-effort basis, so some may remain.
- 5db6470: Removing a workload's credential policy at gateway admission is now safe to repeat: a second removal keeps the agent and owner policies in place.
- 53c7c45: Signed-in MCP gateways use the upstream registration assigned to each hosted server. A hosted tool that requires an upstream connection does not run without its own usable credential.
- b5a3729: Hosted MCP servers use the upstream registration assigned to that server. When setup is incomplete, consent asks an administrator to assign a registration or explicitly choose No upstream authentication without changing downstream sign-in.
  
  Removed the internal `remoteSessionClients.attachUserSessionIssuer`, `remoteSessionClients.detachUserSessionIssuer`, and `organizationUserSessionIssuers.listRemoteSessionClientBindings` RPCs. Use the server-scoped `remoteSessions.attachServerClientAssociation`, `remoteSessions.detachServerClientAssociation`, and `remoteSessions.listServerClientAssociations` operations to manage explicit placements. Those operations do not edit issuer-wide bindings.
- 9f8cbba: Model completion spans now record which upstream provider served the call, the time to the first streamed chunk, and the reasoning and cached token counts.
- b723114: Fix the Platform MCP consent page blocking the redirect back to ChatGPT after "Give access". Chrome checks the page's `form-action` policy on every redirect after the form posts, and ChatGPT's callback redirects onward to another origin, so the browser blocked the navigation. The page no longer sets `form-action`, matching the MCP consent page.
- 33f2e27: Fix the Platform MCP consent page needing two clicks. Its script was inline, which the production content security policy blocks, so "Give access" gave no feedback and a second click reused the already-spent link and showed "This connection link expired or was already used." The script is now served as a separate file, so the button disables and shows "Connecting…" after the first click.
- 00f6da4: The Project Assistant now finds its tools with less overhead. Tool search sends the full tool catalog once per turn, no longer repeats schemas it already returned that turn, leaves the per-server tool lists out, and lists oversized schemas by name instead of returning them in full. The assistant's instructions now say which Platform MCP tools to start with for project health, failures, usage and recent activity, to say plainly when no tool reports what was asked, and to keep answers short.
- 976756c: A permission rule whose resource is the nil UUID (`00000000-0000-0000-0000-000000000000`) is now refused when saved, for roles, direct grants and agent policies. Such a rule could never match a real resource.
- 3b8fbeb: Remove the legacy managed-assistant platform toolset and the `assistant-platform-mcp` rollout flag. The project's managed assistant now always gets the Platform MCP read toolset, which every organization already used, and its system prompt now names the Platform MCP tools instead of the removed `platform_*` tools. The changelog tool has no Platform MCP counterpart yet, so the prompt no longer mentions it. The Speakeasy Slack toolset and the base assistant toolset (memory, skills, triggers) are unchanged.
- 567072c: Claude Code and Cowork session titles now come from what the user asked, not from the system reminders those apps add to the start of a prompt. Sessions are no longer named after connected-folder setup, and their titles no longer show raw `<system-reminder>` text.
- 05c984d: Suspected problems where every person's app asked for a connection on a server that is missing, has expired, or can no longer be used now say "N people need to connect an account for <server>" instead of "can't sign in", and say that a connection link their app shows can fix it. Problems each person fixes themselves are now listed after the rest, and each problem can say who has to fix it (`who_fixes`). A seeded demo or local organization whose logs feature is newer than its seeded connection events has it moved back once, then left alone, so its seeded suspected problems are listed.
- 30a2fe8: A tool call check carrying a disposition the permission model does not know is now an invalid check, like any other malformed check, instead of being matched as if it were a known disposition.
- f188e6f: Suspected problems no longer list a person as unable to sign in to a server once that person gets in on that server again. For an app that names no client, any later sign-in or served request by the person there counts, except the Speakeasy dashboard's own sign-in. For a named app, the same app counts under any app key.

## 2.43.0

### Minor Changes

- 9b6fadf: The AI client catalog is now read from the database instead of the server binary. Servers load it before they start serving and refresh it every minute. If the database catalog is empty or invalid, servers use the built-in catalog until a valid one loads, and a refresh never replaces a good catalog with a bad one. CIMD preset lists now show entries by product id. The catalog seed runs once more to link AI tool decisions saved since it first ran.
- 7eb900d: Progressive gateways offer `execute_read_only_tool`, marked read-only, beside `execute_tool`. It runs only member tools annotated read-only and refuses any other tool, so MCP clients that skip approval for read-only tools can run those calls without a prompt.
- bc352bd: Gateways now offer the feedback tool of each member server built from an OpenAPI document or functions, under the member's qualified name (for example `orders--submit_feedback`), in direct, drill-down and code mode. A report sent through a gateway is filed against the member it names. Feedback tools are offered even on connections that approved only some of a member's tools, and they pass the same checks as the member's own tools. Remote and tunneled members are left as they are.
- b598d9f: Add an Intent-based policies page, rolled out to selected people, that replays a stored or uploaded session and shows which tool calls the intent guardrail would permit, ask about, or block.
- 65d5577: Add agent feedback for MCP servers. Turning it on from a server's new Agent Feedback tab adds one tool to the server, `submit_feedback` by default, that agents call to report what blocked or confused them. Nothing else needs configuring, and the tool's name and instructions can be changed. Reports are stored with secrets and personal data masked, and the tab shows 30-day counts by severity, the tools named most often, and every report. Reports can also be sent on: a new "MCP feedback" data export delivers each one as an OTLP log, and a new `mcp_feedback.submitted_v1` webhook event carries it to subscribers. It is available on MCP servers built from an OpenAPI document or functions.
- 4a5f0c8: In the EU partition, AI model requests are processed by OpenRouter in the EU, so prompts and responses stay with in-region model providers and only models available in the EU can be used. Nothing changes in the US partition.
- ca67ff7: Staff can now move organizations' OAuth client secrets and session tokens from the platform key to their own encryption keys from the admin dashboard. They can enroll organizations one at a time or in batches, roll back, start a backfill, and finalize, which clears the platform-key copies after an acknowledged confirmation. Finalize is refused while the organization's key is suspended.
- 4f0ed30: Platform MCP no longer offers `list_my_servers`, `search_my_tools`, `describe_tools` or `execute_tool`. To use your own MCP servers from an MCP client, connect the Organization Gateway, which `get_my_organization_gateway` returns.
- 640125d: The MCP connection health API lists suspected problems for an MCP sign-in, and returns one problem's people, servers, messages and failed attempts. A problem is 2 or more people who cannot connect and failed the same way on one MCP server, one service or one app version, or one person failing for a day, counting only failures on that MCP sign-in's servers in the project. Only people who can read every log in the project see them. The demo organization and local seed now show a small set of them.

### Patch Changes

- 23d78ce: The AI tool scan list version that device agents receive changes once with this update. Devices save their copy of the list again and refresh their plugin marketplaces; they do not rescan.
- c628c5e: When several AI client catalog patterns match a client ID, the most specific one now decides the product. No two current wildcard patterns overlap, and exact entries still win, so nothing changes today.
- c160a04: Each request reads one version of the AI client catalog from start to finish. Device scan list defaults are computed once per catalog version instead of on every poll.
- e94554c: Add an AI client catalog snapshot loader that nothing reads yet.
- d33f768: Pass the AI client catalog to the API and MCP gateway services, still backed by the built-in list, so nothing users see changes.
- 0f4da24: Platform MCP reads the AI client catalog through the injected catalog store.
- 5c0fea0: OAuth registration and sign-in issuer deletion now retire only the grants and agent connections they affect. Removing a server’s offer does not disconnect a shared upstream grant.
- 4e7b2a9: Bootstrap the AI client catalog at worker startup without overwriting staff edits, link built-in AI tool decisions to it, and refuse saving a decision about a built-in tool with a retryable error until the catalog is seeded.
- 694ad7b: Add a read, not used yet, that groups people who cannot connect to an MCP server into suspected problems.
- e99293e: When an ID-JAG sign-in to a single MCP server is refused because the person's account for it isn't connected or its connection has expired, the answer now names the server (or the credential the app chose) and links its connect page in `error_uri` and in the description, and connection logs record it as the person's to fix. Refusals that only an administrator can fix now say so in plain words, in ID-JAG and workload grants alike.
- bb2b7ea: An MCP connection whose upstream token never expires now reads as "Never expires" on the agent sign-in step. Before, the server sent a zero date for the missing expiry, so the dashboard marked the connection as expired and said it ended almost 2026 years ago.
- e8907f4: Organizations moving their OAuth client secrets and session tokens to their own encryption keys now have those values backfilled and verified in the background every hour, and one organization's run can also be started on demand. After an organization is finalized, platform-key copies that appear later are cleared and reported, and clears that never finished are resumed.
- 8517824: An agent's owner now keeps the roles a directory role mapping gives them when an agent is chosen on the consent page. Before, only directly assigned roles were loaded for owners, so an owner whose MCP access came from a mapped role could be refused.
- 8859e99: The Platform MCP's MCP access report now lists a role's disposition rules on a server as the server enforces them. A rule that a block takes away is no longer reported as giving access.
- d62a2cf: Revocations by the plugin API key reaper now show under Automated changes in the audit log.
- 609b076: Every private network connection is now created on and hosted by the Speakeasy tailnet gateway. The Tailscale Kubernetes operator provider, its per-connection attestor, and the `private-network-gateway` rollout check are removed. The private listener accepts only the gateway's service account. A connection row created for the operator is reported as `unsupported_provider` and can still be deleted. The reconciler no longer reads the operator settings (`GRAM_NETWORK_INGRESS_OPERATOR_*`, `GRAM_NETWORK_INGRESS_GATEWAY_ENABLED`, backend, attestor, tag, CIDR and token audience settings), so they can be removed from deployments.
- 96e79b0: Plugin API keys that have gone unused for 30 days are now revoked automatically. Keys from the last 30 days, keys from within 30 days of a project's latest plugin publish, and keys used in the last 30 days are kept.
- 7380464: Saving a role with a rule that cannot be stored, such as an `mcp:write` rule limited to read-only tools, now answers 400 with the reason instead of 500. Nothing changes in what is stored: the rule was already refused.
- 048fb69: Saved Tailscale OAuth clients for private networks can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used makes the private network retry and report `encryption_key_unavailable` instead of reporting invalid credentials.
- bb54618: Staff can move an organization's saved Tailscale OAuth clients to its organization key from a temporary **Tailscale OAuth migration** page in the admin dashboard, one step at a time: enroll, backfill and verify, finalize, then clear the platform-key copies.
- 8dbfb92: Tool Logs searches and custom attribute filters are faster. The slow path no longer converts every log's full attributes to text, and it sorts the logs once instead of twice.
- f99fec2: Project Assistant turns can now be traced end to end. The assistant runner joins the trace of the backend request that dispatched the turn, adds spans for the turn, each tool call (including calls inside compose scripts), MCP connects and reconnects, bootstrap and turn-end compaction, and marks the first streamed model token. Its outbound bootstrap, inference and MCP tool-call requests carry W3C trace context. Local runner containers now export spans to the local collector when the server has tracing enabled.
- 6ff4620: Signing in to an MCP server no longer fails now and then with a database deadlock while a recently used server in the same project is having its protected resource metadata refreshed. Recording which upstream client a new session uses now locks the project's servers in the same order the refresh does.

## 2.42.0

### Minor Changes

- 16abfa7: Adds the `mcpConnectionHealth` API behind the `mcp-connection-health` flag: Connection Logs for one MCP authentication provider (a paged list with repeats folded into one row, totals and a count per filter value, one attempt's steps, and lookup by reference), the sign-in and renewal summary, active sessions per day with the average session length, and the apps refused at sign-in. Members without permission to read logs see only their own attempts, and the reads say when the organization has logging off.

### Patch Changes

- fca62b7: Daily connection outcomes now credit the owner's next connection with fixing a refused, already used sign-in. Days older than about 11 days at deploy keep the old count; newer days change on the next daily rebuild. Adds a read, not used yet, of who cannot connect to an MCP server right now.
- 5914d94: The MCP connection health flag can now be targeted at individual people.
- 715566e: The MCP authentication provider's Overview now covers signing in to Speakeasy only. Its chart and sign-in activity count attempts that ended at Speakeasy's sign-in or sign-in renewal, and their links open Connection Logs filtered to the same steps, so the totals match. Problems connecting to a service show on that server's page. `getSignInSummary` takes optional `steps`, matching the Connection Logs step filter; without it the summary counts what it did before: all four sign-in and renewal step groups, the service ones included.
- 421f9c6: Add a table that holds when each MCP connection last had a request served, for failing connection detection. Nothing writes to it yet.
- ea1fd98: Served MCP requests are now recorded per connection, at most every five minutes and never more than five minutes behind the latest one, so failing connections can be told apart from working ones. A tool call or resource read that returned an error does not count as served. Nothing reads these records yet. When a tool call needs a server's tool list and the server never answers, this is now recorded as the server being unreachable. Request failure rows now name the person's own connection to the service when their sign-in was used.

## 2.41.0

### Minor Changes

- 4401be3: When upstream auth enforcement refuses a call because the caller may not use a connection, the refusal now shows under failed authorization checks on the agent's or person's Permissions tab and in Roles & Permissions. A personal connection used by anyone other than its owner is listed with the reason "This connection belongs to another member and works only for them." The record names the server and the connection, never the connection's owner or upstream account. The Platform MCP `list_agent_authorization_checks` tool lists these refusals with the server they happened on.
- ea4a946: Under upstream auth enforcement, a personal connection its owner attached to an agent now serves that agent whoever issued its API key. Attaching is the owner's consent. The owner's live policy, the key issuer's and the agent's must all still allow the connection, and detaching, owner blocks, the owner leaving and agent suspension still stop use at once. An agent key with no attachment still uses only its issuer's own connection.
- 96b0aa3: Consolidating one MCP Authentication Provider into another no longer refuses when both hold a copy of the same dynamically registered OAuth client and nothing signs in through the source's copy. That copy is retired in favor of the target's, the same way clients resolved from one Client ID Metadata Document already merge. A copy that has a sign-in or approval (even an expired sign-in), that belongs to an assistant, or that an issuance selection profile pins, still blocks. The consolidation preview lists merged client IDs in the new `merged_client_ids` field, the dashboard says how many clients merge, and the consolidation audit event records them.

### Patch Changes

- 93408f7: AI integration API keys, Anthropic inference signing secrets, customer model provider keys and provisioned OpenRouter keys can now be encrypted with the organization's own key. They follow the organization's ai-provider-keys transition: organizations stay on the platform key until enrolled, then write both copies, then read only the organization copy. Generated code no longer names the retired plaintext `openrouter_api_keys.key` column.
- bdee7d1: GitHub Actions is now offered as a workload platform to every organization. The agent wizard, Command K and preselected setup links offer its guided setup, where before it stayed under Coming soon unless the `workload-platform-github-actions` feature flag was on for the organization. The flag is removed. The setup's workflow installs the latest stable speakeasyd, and every release from v0.1.54 supports GitHub Actions.
- 204fe8c: Make prompt-based risk policies available to every project without a feature flag.
- 2d3daed: Shadow MCP official servers now use "Make official" wording instead of "link", so the action says what it does: direct connections are blocked and agents are sent to the official server. This covers the Shadow MCP page, the catalog and server setup flows, the audit log, API descriptions and the hook block reason.
- 6ad6dc8: The tailnet gateway can give each tsnet node a fixed UDP port from a range (`GRAM_TAILNET_GATEWAY_TSNET_PORT_BASE`), so a deployment can publish the range and clients behind strict NATs reach the gateway directly instead of through a DERP relay. tsnet's own log now goes to a child logger tagged `gram.component=tsnet`, with endpoint and path changes at info.
- 3f3ab7c: A rule that blocks MCP tools by name or by kind (read-only, destructive, unannotated and so on) now also blocks a call whose tool name or kind cannot be determined. Before, such a call was outside the rule. Rules that allow tools by name or kind already refused it.

## 2.40.0

### Minor Changes

- 635e382: The Speakeasy server binary (every command, including mcp, worker, streams and admin), pystreams and the tunnel gateway require a `GRAM_PARTITION` setting (`us` or `eu`) naming the partition they run in. There is no default: each refuses to start when it is missing, empty or unknown, so a deployment cannot silently run as the wrong partition. Each tags its logs with `gram.partition`; the server and pystreams also put it on their traces and metrics. `gram version` and help output work without it. Local development sets `GRAM_PARTITION=us` in `mise.toml`.
- 2c6e833: The Speakeasy server binary (server, mcp, worker, streams, admin and network-ingress-server) reads the Speakeasy staff organization from a `GRAM_STAFF_ORGANIZATION_ID` setting instead of a hardcoded organization. Outside local development each process refuses to start when it is missing or matches no organization in its database. Audit log staff masking, the organization whitelist endpoint, OpenRouter credit limit exemption, daily connection outcomes and the hooks rollout canary (in the plugin publisher and the admin dashboard) all use it. The Vanta evidence sink sends the deployment's HTTPS server origin as each resource's `externalUrl`.

## 2.39.0

### Minor Changes

- 87acb73: Organization administrators now get a Slack DM for each access request, with a menu to pick how long the access lasts (1, 2 or 4 hours or until the end of the requester's day), an Allow button and a Deny button. Every card is updated with the outcome, and the requester is told by DM when their request is approved, denied or expires.
- a6fc982: `keys.list` can now return one page at a time. Send `limit` (1 to 100) to get a page, then pass the returned `next_cursor` as `cursor` to get the next one. Keys come newest first. Send `search` to only return keys whose name contains that text, ignoring case. Callers that send no `limit` still get every key in one response, as before. The dashboard's API Keys page now loads 50 keys at a time with a "Load more" button and searches on the server, so it stays fast for organizations with thousands of keys.
- 8e5b454: Access requests can now be stored and decided. With the access requests rollout on, requesting access records a pending request that an organization administrator can approve as a temporary grant or deny, through the new listAccessRequests, decideAccessRequest and withdrawAccessRequest endpoints. Scopes that cannot be given temporarily can no longer be requested while the rollout is on. Administrators are still emailed.

### Patch Changes

- b1c1e0c: An agent's MCP sign-in tab no longer marks every personal server "Could not check connection" for an admin previewing roles: reading an agent's attached connections now follows the same permission check as the rest of the agent's pages. A viewer who may not see the agent's attached connection is told so plainly, and that server is no longer counted on the tab.
- 161c16c: Acknowledge deliveries to deleted webhook triggers without processing them, preventing Slack retries and noisy error logs.
- 265e38b: An Enterprise Managed Auth sign-in to a gateway no longer fails when one of the gateway's servers isn't connected yet. The session is issued for the servers that are ready, and calling a server that isn't connected returns a link to its connect page. After connecting, the app picks the server up the next time it signs in to the gateway. Sign-ins to a single MCP server still fail until it is connected.
- 118268a: A permission check on an organization other than the one the caller is acting in is now always refused.
- 2bacdc5: A risk policy now applies when the caller's permissions cannot be read or the policy cannot be evaluated. Before, such a failure left the request unchecked. A policy is skipped only when the caller is outside its audience or holds an exemption.
- 33f26df: A permission grant limited to a value the request does not carry no longer matches it. Connecting to a server still matches a grant limited to some tools, and a refusal caused by a missing value is logged.
- 56828b2: Tool and annotation limits now apply to using an MCP server only. A view or manage rule, or a block on either, that names tools or annotations is refused when saved.
- 8429f32: Tool Logs filtered by user email, user id or external user id load much faster. These filters are now answered from the per-trace summaries instead of a scan of every raw log row, which could time out.
- b93dd41: A tool with no annotations is now classified as unannotated. A rule with no annotation limit still covers it, a rule limited to read-only tools no longer does, and a tool that says it is both read-only and destructive is treated as destructive. The access, agents and Platform MCP APIs accept `unannotated` as a rule's annotation, and the role editor classifies tools the same way the server does and keeps a rule's unannotated selectors when another annotation is edited.

## 2.38.0

### Minor Changes

- e50b65e: Manage the hooks version rollout from the admin dashboard. Staff set a platform-wide default pin and per-organization overrides naming the highest hooks plugin version an organization may receive, on the new Hooks rollout page and each organization's Features tab. The plugin publisher reads these pins instead of the `hooks-rollout` PostHog flag, which it still falls back to for organizations without an override until a default pin is set. The staff Admin MCP gains read-only `get_hooks_rollout` and `get_organization_hooks_rollout` tools.
- 4e0ba52: Adding a credential for people's own accounts now detects the authorization server the MCP server advertises. When the project already has it, it is preselected; when it does not, it is added when the credential is saved, so there is no trip to Authorization Servers first. New MCP servers, credentials and authorization servers also get a readable name when none is typed: the name the server reports for itself when it can be reached without signing in, or one read from its address, such as "Canva" for mcp.canva.com.
- cb66876: Operators can register an MCP client against a user session issuer for a client that cannot register itself. Speakeasy mints the client ID and secret, returns the secret once, and stores only its hash. Operators can also replace the redirect URIs of a registered client, except a CIMD client, whose metadata document sets them. Both need project:write on the issuer's project, or org:admin for an organization-owned issuer, and both are recorded in the audit log.
- c8f8efd: Roles and agents can now be limited to particular upstream credentials. The role editor and an agent's Permissions page show every credential by kind, with a tick on all credentials, one kind, or one credential, and a block that wins over any tick. A wide tick can be split into one per kind or per credential so one can be taken away while the rest stay, and unticking a credential that comes from a wider tick splits it for you. The role editor's MCP server grid shows how many of each server's credentials the role can use and flags servers it can connect to but not sign in to, and a server's Check access shows which credentials a member can sign in with and which rule decides each one.

### Patch Changes

- bd82434: Tool call logs in the chat detail panel load faster. The logs for one chat are now read only from the time range the chat actually covers, instead of the project's whole log history.
- 23347ca: Claude Cowork replies are captured again in sessions that write no transcript. Some Cowork sessions run Claude Code only as a tool server, so the Stop hook has no transcript to upload. The hooks binary now sends the reply from Stop as an event instead, and the server stores it with the session's other messages, once.
- ee3d0aa: A sign-in made through a team gateway now counts for each member server whose own sign-in issuer binds the same OAuth client. The agent credentials wizard shows those servers as connected, and attaching the connection to an agent succeeds. A connection for a client the server does not bind still does not count.
- f6d8ddf: Serve the hooks@0.3.58 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 617fb1d: MCP server Inspect now signs in through the server's OAuth consent page. It lets you choose an upstream credential before listing or running tools, including when no credential is bound to the authorization server.
- f407fa2: The Overview tab of an MCP server loads its usage tiles, chart, and top tools faster. One query now reads the usage data in a single pass instead of five separate scans.
- b040501: Plan feature lists now name MCP Inspect instead of the retired Playground.
- e7f84d9: Revoking an MCP sign-in session now stops its access token within seconds, even when the revocation cache has lost the entry. Previously a revoked session could keep working for up to five minutes.
- 9ca1606: The Shadow MCP server table loads every page with "Load more". The control now sits below the last row instead of floating over the rows as you scroll, and new rows append in the server's order. The list endpoint is declared as cursor-paginated, so SDK clients get page iterators.
- fc858d4: A blocked call to a Shadow MCP server with an official version now names the route to use. When the agent's session already has the official server connected, through its own address or a gateway, the message points at that connection. Otherwise it lists the official server's own address and every gateway that serves it.

## 2.37.0

### Minor Changes

- 477e3ab: Staff can download the original OpenAPI documents used by a toolset-backed MCP server from the Sources section on its admin health page. Source files are not exposed through Admin MCP or customer-facing tools by this change.
- 4fb96c0: Deployments can turn assistants off with `GRAM_ASSISTANT_RUNTIME_PROVIDER=disabled`. The server and worker then start without a GKE cluster, Kit or snapshot settings, and build no Kit configuration. Assistant endpoints that would start or drive a runtime answer `501` with "assistants are not available on this deployment", assistant triggers cannot be created, updated or resumed, trigger dispatch to assistants is dropped, the Speakeasy Slack app replies that assistants are unavailable, and the runtime reaper and janitor schedules are not registered. The organization product features report the new `assistants_available` field, and the dashboard hides the Project Assistant, Assistants, Chat and their Command K entries when it is false. The `gke` and `local` providers behave as before.
- 2da894c: Speakeasy can run with Functions turned off by setting `GRAM_FUNCTIONS_PROVIDER=disabled`. A disabled deployment needs no Fly.io or Tigris settings and never calls either. Function uploads and deployments that add function sources are refused with "functions are not available on this deployment", deployments that carry existing functions fail with that reason in their logs, and calling a function tool returns a failed tool result with the same message. Product features report the new `functions_available` field, and the dashboard hides the Functions entry points when it is false. The `local` and `flyio` providers are unchanged.
- 257dd57: Automatic MCP server adding for plugins is now opt-in. Each plugin has an Add MCP servers automatically switch on its Settings tab, and it is off by default, including for existing plugins and plugins that role setup creates. While it is off, assigning a role to the plugin, changing a role's access, and new servers becoming available never add or remove the plugin's MCP servers; only people who edit the plugin change its server list. Turning it on adds the servers the plugin's roles can use now, except ones an admin removed before, and keeps the list in step with later access changes. Turning it off keeps the current servers. The Platform MCP plugin list reports the setting. When creating a plugin in the dashboard, both Sync changes automatically and Add MCP servers automatically now sit under Advanced settings and start off.
- 3ec8839: Hooks bootstrap scripts now report a failed hooks binary download or checksum mismatch to Speakeasy. The report is best effort, uses a three second timeout, and lands as a hooks diagnostic row plus a `hooks.install_failure` metric.
- e019d6a: Remove the `instances` API (`/rpc/instances.get` and `/rpc/instances.invoke/tool`). Only the legacy `@gram-ai/sdk` framework adapters called it, and it has received no traffic in the last 30 days. Connect to toolsets through their MCP server URL instead.
- e5fc8aa: A Shadow MCP server can be linked to an official version that Speakeasy serves, from its own page. The page recommends the quickest way and keeps every other way under Advanced: link the project server that already serves the same URL, add the server's Speakeasy catalog entry, make a new server when Speakeasy can register itself with the sign-in provider, or set one up by hand. Adding from the catalog and making a new server both happen in a sheet on the same page, with everything filled in and identity choices under Details. When the provider needs a hand-registered client, the sheet takes it with the server's own Identity settings, then turns the server on. The new server is linked as it is made, and opens in a new tab to inspect and try. When nothing can be set up automatically, the page takes a request for help.
  
  While a link is on, direct connections are blocked. The block message names the official server, or the gateway that serves it, and its address, so the agent can switch. The link can be switched off while the official server is tested, so direct connections follow the project's default and the server shows its ordinary access status, switched on again, or removed so another server can be linked. Under Advanced, any server in the project can be linked. Each change is recorded in the audit log.
  
  The URL check reports how Speakeasy can register with a server's sign-in provider: dynamic client registration, a client ID metadata document, or neither.
  
  The Shadow MCP page's header sets what happens to a server nobody has decided on. Allowed by default is built in and needs no policy: every server connects unless an administrator denies it, and a server linked to an official version sends agents there. Blocked by default creates a policy behind the scenes that blocks every server nobody approved, for everyone or, under Advanced, for chosen people or roles. Switching back removes it. Decisions in Decide Access can likewise be narrowed under Advanced: a denial blocks the server only for the people or roles it names, and an approval lets only them through while everyone else is blocked. The server then shows as restricted. That policy no longer shows in the Guardrails list, and Shadow MCP is no longer a built-in rule when creating a policy. Shadow AI policies stay in Guardrails.
- 4577b04: Mistral Vibe is now a supported agent for plugin distribution and observability. Feature plugins publish as portable Agent Plugins 1.0 packages at `<slug>-vibe/` in the marketplace repo, and every organization gets an `<org>-observability-vibe` hooks package — also downloadable as a ZIP via `plugins.downloadObservabilityPlugin?platform=vibe` — that Vibe runs automatically once copied into `~/.vibe/plugins/<org>-observability/`. The hooks relay speaks Vibe's `pre_tool`/`post_tool`/`post_agent` protocol and resolves MCP server URLs from Vibe's config and installed plugins, so Speakeasy-hosted servers are recognized instead of treated as shadow MCP. Install instructions for Vibe use `vibe mcp add <name> --url <url>` plus `/mcp login <name>` — the CLI writes the OAuth auth table that a hand-written config block lacks — in the plugins install dialog and the Platform MCP walkthrough, and publish status reports the real `vibe_observability_plugin` slug once the org's published hooks include the package. Hook coverage today is tool calls and turn end; prompt and session lifecycle hooks are a planned follow-up.

### Patch Changes

- 19871a7: Tool calls now say which product made them, what kind of client it ran in, and which Speakeasy agent it ran as. The `tool_calls` and `skills` analytics datasets gain `product` (named as the AI products catalog names it: claude-code, claude, cowork, codex, cursor and others), `client` (cli, ide, desktop, web, mobile, cloud or slack) and `agent`, shown under the agent's name. `surface`, which mixed the product with where it ran, is still filled and now deprecated in their favour. Claude Code's client comes from its terminal type; hook sources and MCP client names imply theirs. The agent is read only from records Speakeasy itself emits (the MCP gateway's tool call records and the hooks endpoint's), never from attributes a producer sends, and the gateway now names the agent on its records. The new columns fill forward from deployment.
- a052bb7: When someone connects with a personal account their company doesn't manage, the connect page now tells them so and offers to use their own account for that service, instead of sending them to their administrator.
- 3d0ef20: Connection logs now record every company-managed sign-in an app exchanges at an MCP server's token endpoint, whether it succeeds or is refused, with the reason and who can fix it.
- 70825c1: When Speakeasy can't vouch for a personal account on the connect page, the person can sign in again with their company account for the same connection. This is behind the `mcp-consent-account-switch` flag, off by default, and is turned on per organization.
- 375835c: Add two MCP connection reason codes, `address_not_allowed` and `address_not_found`, fixed by an admin, for a server or sign-in service whose address Speakeasy refuses or that does not exist. Failures recorded until now as provider outages move to these codes. End users are told in plain words whether the server's or its sign-in's address is private or internal or doesn't exist, that waiting won't fix it, and what to ask an administrator to fix; administrators get the exact reason on the connection row and in the sign-in error page's technical details. Status codes and error types are unchanged; a gateway no longer retries listing a member whose name does not exist.
- 57a8691: The support matrix adds Claude · Unified Chat for Desktop and Web, the merged chat and Cowork view in the Claude apps. Claude Chat and Cowork are now labelled deprecated, and their rows and recorded coverage stay in place. On an organization's observed coverage, Unified Chat claims count toward the Cowork column for methods that report through the plugin's hooks, and toward Claude Chat for the Compliance API and inference hooks.
- 6d2f34d: Read-only ClickHouse queries now run on the read replica connection (`CLICKHOUSE_READ_*`) instead of the primary: telemetry charts and lists, Explore and widget queries, chat finding counts, AI detection lists, challenge lists, Platform MCP telemetry tools, onboarding hook reads, skill insights, tokens-under-management reads, and the admin support coverage, server health and hook client views. Every ClickHouse write, the shadow MCP inventory catalog, the risk findings tools, and ingest stay on the primary. The read replica pool now matches the primary pool size.
- 4043913: LiteLLM is now a vendor in the support matrix, with LiteLLM Gateway as its product. Staff can record LiteLLM in an organization's stack, and the Set up LiteLLM card shows only for stacks that include it. Catalog changes to a method's name, vendor, plan notes or order now reach existing databases on the next start.
- 3b6ee65: Internal: adds the `plugins.auto_add_servers_enabled` column, which will let an admin choose whether a plugin's role audiences add and remove its MCP servers automatically. It defaults to `false`. Nothing reads it in this release. The follow-up wires it into role delivery and the dashboard.
- 52afdb9: Removing a private network connection hosted by the Tailscale Kubernetes operator now finishes in about a minute or two instead of seven or more. Cleanup re-checks pending Kubernetes deletions every few seconds instead of backing off to two minutes between checks.
- 6bb411c: When a gateway member can't list its tools, its card on the connect page now says, in everyday words, whether the server is busy, had an error, didn't answer, has its sign-in service down, had its saved sign-in details rejected, has its sign-in set up wrongly or has its private network tunnel down, and whether to wait or ask an administrator; other causes keep the generic card. Connection health records the same cause a tool call on that member would, naming the member's upstream host only when the upstream itself failed. Running out of the gateway listing's own time still reads as a member whose tools are missing. Listing rows never count toward provider health.
- b109738: Merging an organization sign-in issuer now moves agents' connection attachments to the target issuer itself, instead of relying on the database to carry them along with the connections they use.
- 2b93e45: Removing a private network connection hosted by the Tailscale Kubernetes operator no longer fails a cleanup attempt with a Kubernetes `422 Invalid` error when its OAuth Secret is deleted, which added a retry to most teardowns.
- a4bd339: HTTP tools that sign in with client credentials now tell the caller in plain language when the sign-in failed and who to ask.

## 2.36.0

### Minor Changes

- 64477ee: Emit daily per-organization hooks fleet gauges (`gram.hooks.fleet.installs` by version status, `gram.hooks.fleet.outdated_ratio`, `gram.hooks.fleet.legacy_traffic_ratio`) so Datadog can trend and alert on organizations with outdated hooks installs.
- 419b344: Hooks ingest responses now carry a `hooks_version` effect saying whether the sender's hooks binary is current, behind or unsupported. The hooks binary shows a once-per-session notice in Claude Code and Codex when its version is unsupported. The retired Claude hooks endpoint shows the same kind of notice when a session starts. Allow and deny decisions are unchanged.
- 6da52f6: New organizations start with upstream auth enforcement turned on. Their MCP servers use the typed auth client chosen for each server from the start, with no migration step.

### Patch Changes

- c381bab: Organizations whose custom domain has an IP allowlist can reach the agent gateway on that domain. The custom-domain ingress now routes `/agent-mcp`, the agent setup wizard and the one-line installer give agents `https://<custom-domain>/agent-mcp/<agent-id>`, and the federated access setup lists the custom domain as the MCP host. Other organizations keep the platform host.
- 06d27e1: Tool usage insights reads now cap their ClickHouse memory and spill large aggregations to disk, and a request runs at most three of them at once. A wide window on a large project no longer exhausts ClickHouse memory and fails other queries on the server.
- 64d96e5: Cloning an environment now needs permission to create environments in the project, as creating one from scratch does.
- 5fc1480: The hooks binary now tells the server when a Claude Cowork Stop hook ships no transcript, and why: an invalid transcript path, a read failure, or an empty transcript. The server logs the reason instead of the skip staying silent inside the Cowork VM.
- ed6da3f: Drop the retired toolset MCP hosting columns `toolsets.mcp_slug`, `mcp_is_public`, `mcp_enabled`, `custom_domain_id` and `user_session_issuer_id`. Hosted MCP servers own this state.
- 44d40ff: Gateway members and connection checks now resolve credentials from each member's own clients. A user session issuer that binds several clients for one provider, such as after consolidating issuers, no longer fails every connection check behind the gateway. Where upstream auth is enforced, a check of a typed auth client's card uses that client's registration, the same one requests are served from.
- 617fac6: Adding a server to an existing gateway connection no longer fails with "connection no longer active" when a project gateway uses an organization-wide sign-in issuer.
- 624f064: The admin hooks fleet view now treats hooks below 0.3.0, and anything still sending to the legacy per-tool hooks endpoints, as unsupported.
- 8e3cf52: A new private network connection now shows as pending, not as an error, while its gateway hosts are still coming up: while the first HTTPS certificate request is in flight, and for the first minute while the tailnet auto-approves the hosts. If a certificate request is refused, the Domains page now shows the reason the gateway reported, such as a Let's Encrypt rate limit and when the gateway retries, instead of always blaming the tailnet's weekly certificate allowance.
- 3731ab4: Public MCP servers keep serving people who connect without signing in when upstream auth enforcement is on. Each of them is served the auth client the server resolves for them, including their own connection to the upstream service, as before enforcement. A personal connection that no signed-in user owns is now refused with an authorization error instead of failing the request.
- e036e52: The tailnet gateway's certificate lifecycle now runs as a statechart, checked by exhaustive exploration and a TLA+ model of all of a connection's slots. A renewal that returns a certificate no later than the one held is now treated as failed instead of replacing it.
- 1f2f51a: The private network setup steps now show the Tailscale tag the environment's gateway actually uses, read from the API, in the tailnet policy snippet, the OAuth client step and the approval help. Gateway machines can carry an environment qualifier (`speakeasy-gw-<qualifier>-<slot>`) so two environments sharing a tailnet register devices that can be told apart; production names are unchanged.

## 2.35.0

### Minor Changes

- 8d58f27: Org admins can send a test event to any data export's destination, from the management API (`dataExports.testRoute`) or the Platform MCP (`send_data_export_test_event`). Speakeasy sends the test straight to the destination and says in plain words whether it was accepted, refused, not found, or could not be reached. Tool call logs, risk findings and MCP connection logs send one test log. Product telemetry sends one test log, one trace and one metric, and the answer lists each one.
  
  Test events are easy to filter out. Every test log, span and metric data point, and every request's resource, carries `speakeasy.test_event=true`. The test log and span also carry a `speakeasy.test_event_id` that is the same for every signal in one test; the metric does not, so tests add no metric time series. Every test log is named `speakeasy.test_event` and its message starts with "Speakeasy test event:". Speakeasy drops `speakeasy.test_event` and `speakeasy.test_event_id` from data it receives, so only tests carry them. To filter tests out, filter on `speakeasy.test_event=true`, not on the name or message: real data can use those too. A product telemetry test adds one span under service `speakeasy` and one metric named `speakeasy.test_event` to your destination.
  
  Each export can send 5 tests a minute, and each organization 20 across all its exports. If Speakeasy can't check these limits, it sends nothing and asks you to try again shortly. Each test, with its test event ID, is recorded in the audit log.
- a4d94ce: MCP connection log exports set to "Warnings and errors" or "Info, warnings and errors" now also send failed sign-in steps that may still recover, such as a saved sign-in the service no longer accepts. They arrive as warnings with `speakeasy.mcp_connection.final=false`. Normal sign-in steps are not sent. Exports set to "Errors only" are unchanged.
- eae71eb: Admins can mark an MCP server's upstream setup guide as done with the new `mcpServers.setSetupGuideCompleted` endpoint. MCP servers now report `setup_guide_completed_at`, shared by everyone in the project.
- 23721bd: Platform MCP tools now identify MCP servers by `mcp_id` and projects by `project_slug`, as `list_projects` returns it, instead of accepting project IDs. This includes `list_gateway_sessions` project scope, `get_organization_gateway_activity`, `select_assistant_runtime` and `set_assistant_reasoning_effort`. Write tools that take a `confirmed` field preview on `confirmed: false`: data export pause, resume and level changes and risk policy audience changes run the same checks as the confirmed call and return a preview without writing. Tool descriptions and shipped Platform MCP skills were sharpened from tool-selection eval findings.
- 33a5bf2: Each project's MCP Servers list now leads with its Project Gateway, the Organization Gateway limited to that project's servers, in place of the Organization Gateway. The Project Gateway page shows the project's endpoint, installation steps, connections, and activity to anyone with access to the project, and carries the switch that turns gateways on or off for organization members. The Organization Gateway page now points to Project Gateways and keeps only its endpoint and switch. `organizations.getProjectGateway` returns the selected project's gateway URL. `gatewaySessions.list` and `gatewaySessions.listFacets` accept `project_id` to list one project's gateway sessions, and `telemetry.getProjectGatewayOverview` and `telemetry.getProjectGatewayUsage` replace the organization-wide gateway activity endpoints. In the Platform MCP, `list_gateway_sessions` gains a `project` scope and `get_organization_gateway_activity` accepts `project_id`.
- c6e9a3e: An MCP Authentication Provider's page warns when the remote session clients it binds don't match the ones its MCP servers use, and shows which clients differ on each side.
  
  The new `listRemoteSessionClientBindings` endpoint is marked deprecated from the start: the remote session clients bound to a provider are no longer authoritative, and readers are moving to each MCP server's own client associations. The endpoint exists only to surface drift during that migration.
- afa354f: Self-serve Stripe Checkout and the access-paused email after a trial ends are now on for every organization. Their rollout flag is removed. The unused `usage.createCheckout` endpoint, which created Polar checkout links, is removed.
- e36428b: Remove the deprecated `toolsets.setUserSessionIssuer` endpoint, which reached its sunset date. Link a sign-in provider with `mcpServers.update` and `user_session_issuer_id`, and detach it with `clear_user_session_issuer`.
- 2cfabd7: Hosted MCP servers are now reached only through their endpoints. An older address that only the toolset still held, with no endpoint at that slug, stops serving: `/mcp/<slug>` requests, its sign-in metadata, its sign-in routes and its install page return not found. Access tokens must name the server they were issued for; tokens issued for the toolset before hosted servers had endpoints are rejected, and clients sign in again. To keep an address working, add it as an endpoint on the server. Plugins include a hosted server only when it has an endpoint, and adding a toolset to a plugin needs one.
  
  The one-off `legacy-alias-endpoints` backfill is removed with the alias it read. Its audit action stays listed so the entries it recorded still display.
- 9b16c1d: Private network ingresses can now be hosted by the tsnet-based tailnet gateway instead of the Tailscale Kubernetes operator. The `networkIngress.create` hostname is optional and defaults to `speakeasy`, so new ingresses are reachable at `speakeasy.<tailnet>.ts.net`.
- 8a01941: `access.createTemporaryGrant` takes optional `challenge_ids`: each must be an unresolved denial of the same scope, raised by the grant's recipient, on a resource the grant covers, and they are resolved together with the grant in one transaction. Authorization challenges and challenge buckets carry a new `temporary_grant` resolution with the grant's id, status (`active`, `expired` or `revoked`) and end time. `access.listScopes` reports `temporary_grantable` for each permission.

### Patch Changes

- 3442a20: The data export test event ID attribute is now `speakeasy.test_event_id`, so destinations that nest dotted names, such as Datadog, keep `speakeasy.test_event=true` and filtering on it works.
- 1150f4f: Adds the `legacy-alias-endpoints` operator backfill, which gives each hosted MCP server an explicit endpoint for every address its legacy toolset alias still serves, so stored client URLs keep working once the alias is removed. The backfill keeps those addresses' slugs even when they lack the organization slug prefix or exceed the 40-character hosted slug limit. Updating an MCP endpoint checks the prefix only when its address changes, so an existing unprefixed endpoint can still be saved. The dashboard's address editor shows such a slug as it is stored and adds the prefix only when the address is renamed.
  
  A hosted MCP server that has an endpoint on the organization's live custom domain now shows that custom-domain URL in its toolset view, its exported MCP metadata and assistant connections, the same URL plugins already use. Before, these showed the platform URL when the server also had one. The dashboard still lists a domain-root server's address in its `/mcp/<slug>` form, which also serves.
- 79bc913: When Speakeasy is the company sign-in provider and won't vouch for an account (for example, the person isn't a member, was deprovisioned, or used a sign-in method the organization doesn't allow), the connect page now tells them to ask their administrator or use a separate sign-in, and connection health records it as something an admin has to fix. Company sign-ins that need renewing are now recorded on MCP requests, too.
- fbaa46c: Fix Command K resource search failing for members whose access is enforced by roles. The search asked whether the member could list gateways without naming the project, which the authorization engine rejects, so every search returned an error and the palette fell back to loading full resource lists.
- e60ccfb: Agent Sessions now labels a Claude Cowork session as Claude Cowork even before Claude's own telemetry reaches Speakeasy. The live hook events from Cowork carry the Cowork surface, and their messages are now stored with the same Cowork source as the session transcript.
- a344fb5: The demo seed safety fixture no longer plants toolsets on a custom domain, ahead of dropping the toolset hosting columns.
- 38d220e: Search authorized project resources, active organization members, and registered agent identities through one bounded request so Command K avoids cold-open inventory fan-out while preserving identity actions, access controls, and privacy-safe deterministic ranking.
- 4608105: When a gateway server's service refuses the sign-in details saved for it, people and agents are now told what failed in plain words, whether connecting helps, and what to ask their administrator to fix.
- a2d4e9d: Blocking a principal's view access to an MCP server now also takes away manage access, matching how blocks already work for projects, environments, skills and assistants. Blocking connect still leaves view and manage in place. The MCP access page shows the manage line as blocked when a view block covers it.
- ce1a480: Build organization encryption in the MCP, private ingress and admin processes, and refuse to start any process that handles OAuth credentials without it outside local and test environments. Set `GRAM_ORG_ENCRYPTION_DISABLED` to run without it.
- a455f85: Name the owner of a refused, already-used refresh token on its connection row, and name a gateway member's upstream host on request rows where that upstream itself failed.
  
  For deployers: refused used-token rows now carry a subject; member upstream failures (rejected credential, rate limited, server error, unreachable) now carry the upstream host. In daily outcomes, fix pairing and totals are unchanged; repeated refusals now fold per person.
- d077556: Remove the external MCP fields from the API. Deployments no longer list external MCP sources, evolving a deployment ignores `exclude_external_mcps`, toolsets no longer carry external MCP header definitions, and the `externalmcp` tool type is no longer a valid tool filter. The deployment external MCP counts stay, always 0, so older clients keep working. The dashboard drops its external MCP views, warnings and OAuth auto-setup.

## 2.34.0

### Minor Changes

- 9f04e25: Administrators can attach an upstream OAuth client to one MCP server with `remoteSessions.attachServerClientAssociation`, including a server on a shared user session issuer, and detach now has an undo. The client must already be bound to the server's own issuer. Attach also binds it to the issuers of gateways fronting the server, so their consent can offer it, and detach removes that binding when the client stays on the server's own issuer and nothing else on the gateway's issuer signs in through it. The audit log names the new `remote-session-client:attach-mcp-server` action.
- 8aa24a1: Consolidating one authorization server into another now shows how each affected MCP server's OAuth clients would change before you confirm, and keeps each server's working OAuth client explicit through the move. The preview runs the consolidation and rolls it back, so it reports exactly what confirming would do: servers that would start or stop asking people to connect an account, switch providers, or keep their current client. It blocks the consolidation when a server would end up with two OAuth clients for one provider, or with a client its upstream does not accept. Consolidation now carries over only the OAuth clients something still signs in through, never a deleted one, and lists the rest. Previewing a consolidation now requires organization admin access, because it takes the same locks a consolidation does.

### Patch Changes

- 90df6a1: Add configurable assistant reasoning effort with a Medium default and Off, Low, and High options. Preserve the selected effort through runtime inference requests and explain reasoning compatibility limits for Kit runtimes.
- e492b91: Admit Pi's stable and per-server OAuth client metadata documents as verified clients, and identify both forms as Pi for Shadow MCP access decisions.
- 773a6c1: Publishing plugins now gives the plugin's MCP key permission to connect to the servers it is published for and to use the project's shared auth clients, so newly published plugins keep working in organizations that enforce upstream auth.
- 305e284: Okta connections, MCP approval, MCP research and employee identity folding in cost analytics are now on for every organization. Their rollout flags are removed; the research stop control stays.

## 2.33.0

### Minor Changes

- c696162: Staff can see an organization's hooks installs on a new Hooks tab in admin and through Admin MCP: which versions each machine runs compared with the current release, how they were installed, which hooks endpoints they use, which machines have gone quiet, and how much traffic still reaches the legacy endpoints.
- e46d4fd: Staff can manage platform GCP credentials from a new Platform credentials section in admin: list them, create one, view its configuration, run a live identity check, edit it and delete it. A platform credential's identity can no longer be changed, and it can no longer be deleted, while Speakeasy-managed organization encryption keys still reach KMS through it. Renames are still allowed. Provisioning a managed organization encryption key now re-checks the platform credential inside its write, so a credential deleted or repointed mid-provision is refused rather than recorded.
- 8bc3776: Add a daily job that keeps MCP connection outcomes for 13 months: how each attempt ended and what fixed failures, per known provider, app and client, with no organization or person. A failure only an admin can fix counts an admin's change anywhere in the organization that can fix its reason, and is stored as `unattributed` when no such change or retry explains the fix. The first run backfills every whole day since connection events began.
- 47b1fe9: Assistants no longer offer a "Set up agent identity" button, and the `assistants.upgradeIdentity` endpoint and the Platform MCP `upgrade_assistant_workload_identity` tool are removed. Speakeasy now moves each organization's assistants to their own agent identity: every assistant without one gets a dedicated agent, owned by the person who created the assistant, and its turns then run as that agent. The new agent can use every MCP server and skill in the assistant's project, and project inference when its owner can. An assistant whose creator has left the organization keeps running as before until it has a new owner. The organization's audit log shows these changes as made by the Speakeasy team.
- c82c8e6: Speakeasy now moves organizations' assistants from the default runtime to the Kit runtime. An assistant is moved only once it has its own agent identity and is idle, and its next turns then run on Kit. The organization's audit log records each move as an assistant runtime change made by the Speakeasy team.
- 43f4687: Connecting to an MCP server now requires an explicit `mcp:connect` grant, directly or through a role. `mcp:read` and `mcp:write` no longer imply it, so viewing or managing a server no longer lets a member call its tools. Blocks work as before: a block on a server still withdraws `mcp:connect`, and a grant made directly to a user that names the server still outranks a block inherited from a role or from everyone. Existing grants were backfilled with a matching `mcp:connect` beforehand, so no one loses access they had.
  
  Agent credentials issued before this change keep the `mcp:connect` their stored policy records next to `mcp:read` or `mcp:write`, and still need a live `mcp:connect` grant to use it.
- bb9ed9b: Anthropic inference hooks now enforce security policies on tool call frames. With Validate tool calls on in Claude, each tool call Claude produces is scanned as a tool request with the same policies as prompt frames, and a block, warn, or quarantine match denies the frame before any of its tools run. Previously these frames were allowed unscanned, so a policy-violating tool call was only caught in the next prompt, after it had run. Tool call frames are not stored: the next prompt frame archives the same calls once. Tool-using responses now wait on the verdict within the same timeout as prompts, and a call that cannot be scanned in time is denied.
- 61ec18f: The audit log page now opens on a **Team changes** view that hides Speakeasy's own background activity, such as publishing plugins and creating the API keys they use. That activity moved to a new **Automated changes** view, **All changes** shows everything, and the security view is now called **Access**. Older `?category=configuration` links open the Team changes view. The `auditlogs.list` and `auditlogs.listFacets` endpoints take a new optional `origin` filter (`user` or `system`). You can also filter the list by date range and by resource: pick one from the Resource filter or use the filter button that appears beside a resource when you hover a row.
- 02f2c41: Connection errors now show a reference id when Speakeasy expects to store a matching connection record, so people have an id to give their admin.
- 721d768: Risk policies now act in real time in Claude Cowork. Hooks send prompt and tool events there, and the Stop transcript fills in what hooks miss, each message stored once. A warned prompt leads with a short approval link; warned tool calls get Claude's own permission prompt. Block messages mask the matched value.
- 2c4c684: Custom domain setup now shows the domain's designated CNAME target and ownership TXT record. DNS configuration and infrastructure diagnostics appear separately, with one recheck action and independent DNS freshness. Staff can inspect target adoption and diagnostics in the admin dashboard and Staff Admin MCP; organization administrators can read saved diagnostics through Platform MCP.
- bb329bd: Observe designated custom domain DNS targets deterministically. Verify ownership through TXT independently of routing, check infrastructure even when DNS is unconfirmed, stop automatically disabling domains after health failures, and hold missing or not-ready certificate alerts until the domain's DNS points at Speakeasy.
- 5e45770: Add an "MCP connection logs" data export. When enabled, failed MCP connections and server problems an admin or service provider needs to fix are sent to the project's OTEL destination as `speakeasy.mcp_connection` events. By default, blocked or declined connections are not included. Connections through organization gateways are not included.
- 0b95ea6: Organization admins can import Gemini web chats into Agent Sessions through Google Vault. Connecting takes two saves: paste the service account key and enter a delegated Workspace admin, then pick the organizational unit to export, or Entire organization. Speakeasy finds or creates its own Vault matter, and syncs completed UTC days every hour. When Google refuses access, the error names the delegation scope or Vault privilege to fix.
- 8b1ec11: Setting up a personal sign-in for an MCP server now always creates a sign-in of the server's own. The dashboard offers **New from scratch** or **New from existing** in place of reusing a stored one: starting from an existing sign-in copies its settings for review into an independent sign-in, and the stored client secret is copied on the server without being shown. This stops a member's sign-in for one server from replacing the access another server obtained through a shared sign-in. Service accounts and stored or caller-supplied credentials can still be shared between servers, and existing shared sign-ins are left as they are.
- a87c444: MCP connection log exports now have a minimum level. The default stays at `error`, which sends failed connections. Set it to `warn` to also send blocked connections, or to `info` to also send declined ones. Set it on the export, through the API, or with the Platform MCP `create_data_export` tool.
- 2fa5e69: Masked chat summaries for Organizational Memory are now written by the chat analysis pipeline instead of a separate 15-minute sweep. They run for organizations with Organizational Memory turned on (the Business Memory Extraction toggle in the staff admin dashboard), after a chat has been quiet for 30 minutes, and again each time a chat resumes and goes quiet. Fact extraction now reads masked transcripts and masks the facts it stores.
- 765f9d6: Adds the orgEncryption management API for organizations with customer-managed encryption keys. Admins can register a GCP KMS symmetric key, verify it, switch the organization to it, complete or roll back the switch, rotate a use case's data key and resume after a suspension. A key that still protects data cannot be deleted, and Speakeasy-managed keys cannot be deleted at all. The externalKeys API now only ever returns signing keys, and a JSON Web Key Set refuses an encryption key.
- edf7d08: Members without `log:read` can now read the tool-call logs and traces of their own sessions and of the agents they own. The four raw log endpoints narrow to that activity instead of refusing, so an agent's owner can troubleshoot it without a grant that reveals every member's tool arguments and results.
- a87c444: Platform MCP adds `set_data_export_min_severity`, which changes the level of an existing MCP connection logs export after confirmation. Audit records for creating, pausing and resuming these exports now include the level.
- a7a3dea: Platform MCP members now see their own activity without organization-wide permissions. The list_chats, search_chats and read_chat tools cover the caller's own chats and the chats of the agents they currently own, and the search_tool_calls and list_recent_tool_calls tools cover the tool calls of their own sessions and their agents. A chat:read or log:read grant on the project still widens each tool to the whole project, and no filter widens a member's view.
- d733ce1: The request access page now shows which server and tool you are asking for: the server name, its URL or, without one, the identifier the agent used, and the tool. A new `risk.getPolicyBypassRequestTarget` endpoint reads a request link without filing the request.
- 1a47bde: Members can now reveal the matched value of a risk finding on their own sessions, and on sessions of agents they own, without holding the organization-wide `chat:read` permission. The reveal follows the same ownership rule the session view already uses and is audited the same way.
- 57aea4e: Session lists now follow `chat:read`. `telemetry.listSessions` lists per-session rows only for projects the caller holds `chat:read` on and otherwise reports the slice's totals alone, flagged with `scoped: true`. `telemetry.searchChats` narrows to the caller's own sessions and those of agents they own instead of listing every member's.

### Patch Changes

- af2eebf: Staff can list Organizational Memory eval runs and read their scores through Admin MCP.
- 593ae16: Staff can start Organizational Memory eval runs against the seeded demo corpus and list or read their results through a new admin API. Runs go one at a time, are capped per rolling 24 hours, and a run left unresolved past any workflow's lifetime no longer blocks later starts.
- fe585ec: The staff admin "Business Memory Extraction" control is now an "Organizational Memory" on/off switch with no cap input. Switching it on keeps a stored daily cap or sets the default of 100, and an organization whose cap is 0 now counts as off for Organizational Memory instead of showing the team memory tools while nothing gets summarized.
- 7fcc94e: The `mcp.connection.steps` metric now counts only connection rows stored in ClickHouse, so organizations with logs off no longer appear in it. Each row that reached a provider is tagged with that provider when it is a known vendor, otherwise `other`.
- 7fcc94e: Staff can see whether a known sign-in provider is failing across organizations with the Admin MCP `describe_provider_health` tool. It reports counts only and names no organization.
- 3dcf138: Assert worker schedule registration against the schedules the Temporal client created rather than a hand-maintained count polled from the eventually consistent schedule listing, so a new schedule can no longer leave the test passing on some runs and failing on others.
- 1b87527: Allow Channels OAuth consent submissions to complete browser redirects to registered client callbacks using the callback-aware form-action allowlist shared with Platform MCP.
- 3147ef7: Fix Channels OAuth consent submissions being rejected by the browser Origin check, and style the consent screen with the shared Speakeasy authorization layout.
- 014f4a3: Platform MCP chat search now masks emails, phone numbers, card numbers, SSNs, medical record numbers, URL passwords and one-time codes in transcripts, not only the credentials the secret scanner finds.
- 883bb93: The View agent sessions and Manage agent sessions permission descriptions now say that every member keeps their own sessions and those of agents they own, matching what the Agent Sessions list already shows.
- 3ac425d: Cloning an MCP server now requires MCP access in the server's own project. A role whose MCP access is limited to a different project can no longer clone servers outside it.
- 8a32344: Connection history fixes:
  
  - Token requests from Claude Code, Claude, ChatGPT and Codex now show the app's name instead of "other". These apps send a generic User-Agent, so Speakeasy names them from their verified client ID. A script that borrows a local app's client ID still shows as a script, and a client that names itself something else shows as "other".
  - A tunneled gateway member that times out after its server started answering is now recorded as unreachable instead of as a Speakeasy internal error. A timeout before the tunnel passed on any answer is still recorded as a Speakeasy internal error.
  - Rows written later for held-back repeat requests keep their request's trace id.
  - A failed provider refresh no longer waits up to 5 seconds on a binding lookup.
  - On shutdown, Speakeasy finishes writing connection rows before ClickHouse closes, and counts rows it could not write as dropped.
- 624e5ff: Demo and local seed data now include a member who owns an agent, with agent sessions and tool logs, to show owner-scoped inspection.
- f5955e3: Drop the unused `oauth_proxy_servers`, `oauth_proxy_providers` and `oauth_proxy_client_info` tables.
- 8fc751d: For organizations enforcing typed auth clients, an assistant's credential for each MCP server is now chosen from the auth clients the server offers, so a server offering one usable client no longer waits for an administrator to pick it. An assistant turn whose credential choices cannot be loaded now fails and is retried instead of running with every connected server unavailable.
- f087bc9: The upstream OAuth migration no longer reports a server as needing a client configured only because another server on the same upstream URL has its own OAuth client with active grants.
- 973381b: Allow gateways to use and select live sign-in issuers shared by their organization, so settings remain editable after issuer consolidation. Keep automatic refresh working for project-owned OAuth registrations used through organization-shared sign-ins. Issuers from other organizations or other projects remain unavailable.
- fbc465d: The first Gemini sync now imports the last 30 days in one Google Vault export that runs up to the time the sync starts, instead of one UTC day per export starting with the oldest. While an export runs, Speakeasy checks it every 5 minutes, so conversations appear soon after Vault finishes rather than over the next two and a half days. After that, each hourly sync exports everything since the previous export, so today's conversations no longer wait for the UTC day to end. An export too large to import is split into shorter time ranges. Changing the service account key or the organizational unit restarts the 30 days from that save, not from when Gemini was first connected. Connections already syncing day by day continue from where they are, up to the present, on their next sync.
- ec5739c: Serve the hooks@0.3.52 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 6a8807d: When an AI tool runs hooks with `HOME` pointed at a temporary folder, the hooks binary now finds the device agent under the account's real home and asks the running agent before any machine-wide copy. It no longer runs an outdated machine-wide agent that could open a stack of macOS "Keychain Not Found" dialogs.
- ce95ba1: Keep typed auth clients and credential choices synchronized when consolidating authorization servers, without requiring a separate upstream OAuth migration run. Existing explicit choices and permissions are preserved. When both authorization servers had a client for the same MCP server, existing sign-ins keep the client they were already using.
- eb5ad7b: Add a table for settings that only MCP connection log exports have, starting with the lowest log level an export sends. Nothing reads it yet.
- d9f2b98: The upstream OAuth migration page no longer reports an organization as not migrated because of connections made through a gateway, which only ever need choices for the servers approved when connecting. Once enforcement is on, assistant profiles that no turn has used yet are shown separately instead of as work left to record.
- 3617ddf: Adds per-organization envelope encryption for new features: each organization gets its own key encryption key in KMS, minted by Speakeasy on first use or supplied by the customer, wrapping one data encryption key per use case. An hourly sweep probes those keys, suspends organizations whose key became unusable, rolls back a key switch whose new key stopped working, and disables Speakeasy-managed keys a week after nothing uses them. It stays off until `GRAM_ORG_ENCRYPTION_CREDENTIAL_ID` is set, and no existing data moves to it.
- e9c9384: The Project Assistant can use its platform tools again after it is given an agent identity. When a person sends it a message, these tools now act for that person, with that person's own access, exactly as if they had called the tool themselves. A turn that acts for nobody, such as a scheduled trigger, gets a clear answer that the tools need a person, instead of a failed call it keeps retrying.
- b631ed0: Connection health now records three more kinds of failed connection. Each record says what failed and who needs to fix it. Apart from the inference token change below, what the client receives is unchanged.
  
  - When a workload or an assistant asks Speakeasy for a token, the request is recorded, whether it worked or not. This includes the shared sign-in address that serves all of an issuer's servers. Refused requests from one workload issuer are grouped, so tokens with new names can't flood the history. A grouped record that stands for several requests doesn't name an identity. A workload's request for an inference token now checks its assertion before its project, as the platform token request does, so a request for a project outside the issuer is recorded too. An invalid assertion is now refused as invalid even when the project is also wrong.
  - When a hosted server's tool call is refused by the service with a 401, or a 403 that says the token is invalid, the record says whose credential was refused: the person's sign-in, the organization's shared sign-in, or a saved key. Nothing is recorded when the caller supplied the credential or chose the server's address.
  - When a direct server rejects the sign-in on `initialize`, `tools/list`, or any other request, not only on tool calls, the record names the request. A rejection counts only when the request that reached the server carried the credential, and a 403 counts only when it says the token is invalid. Servers behind a gateway follow the same rules. A failed renewal of a server's own credential during a provider outage is recorded as that outage.
- 7550c88: Remove intent decisions from the command palette and retire the launcher judging endpoint. Command palette results now use local fuzzy ranking only.
- 101d594: Staff now manage platform credentials only through the admin dashboard. The older staff-only `/rpc/adminExternalCredentials.*` routes, which accepted dashboard sessions, are removed.
- 21e76ce: A member's access listing no longer shows a skill they are blocked from reading just because they also have permission to edit skills. A read block now hides the skill there, as it already did everywhere else.
- 15687e1: The Platform MCP has a new `remember` tool for organizations with Organizational Memory turned on in the staff admin dashboard. It saves a decision, convention or gotcha to a project's Organizational Memory. Detected secrets are masked before the memo is stored, the memo is attributed to whoever saved it, and every save is audited. It needs `memory:write` on the project: organization admins have it by default, members need a grant.
- 18de7bb: Add the `memory:read` and `memory:write` permissions for upcoming team memory in the Platform MCP. `memory:read` lets someone search and recall a project's team memory, and `memory:write` lets them save memos to it. The built-in Admin role holds both by default. Grant them to members per project through a custom role, on the Access page or, for organization admins, with the new Platform MCP `configure_memory_access_role` tool.
- 15687e1: The Platform MCP has a new `search_team_memory` tool for organizations with Organizational Memory turned on in the staff admin dashboard. It searches one project's Organizational Memory, best match first, and covers masked session summaries, saved memos, and day, week and month digests. Every hit carries the source to cite. Sessions that are excluded from memory, deleted or from personal accounts never appear, and neither do memos saved from them. It needs `memory:read` on the project (organization admins have it by default, members need a grant), and every search is audited.
- 8895622: The MCP server & tool insights page and the Tool logs page load faster and no longer time out on long date ranges. Splitting skill loads by how they arrived (hook or MCP) now reads pre-aggregated trace data instead of scanning every raw log in the range.
- 3a1d8fd: In an organization that enforces upstream auth, Speakeasy now decides a connection's upstream choices from the auth clients each server offers, and no longer from the older upstream OAuth client associations. A server whose OAuth offer was removed now works without authentication even when an old association is left behind, and a client offered to a server is recorded for it even when no association was ever made. This applies to new sign-ins, dashboard sessions, gateway reviews, and gateway discovery. Automatic choices still only use clients bound to the session's sign-in issuer. The upstream OAuth migration report and the choice backfill read the same state, so on an enforcing organization they no longer report these connections as gaps.
- a9a3fa6: When Speakeasy can't read a person's saved upstream access token, it now renews the sign-in with the saved refresh token during the call, without the person noticing. When nothing saved can be read, the connection shows as not connected, so connecting again replaces it: direct servers send the usual sign-in challenge, and gateways ask the person to reconnect that server instead of calling it without credentials. These requests are recorded as `stored_sign_in_unreadable`.
- c8d902f: Admitting a workload now refuses a malformed `wimse://` or `spiffe://` subject: it needs a trust domain and no user information, port, query or fragment, so a rule that could never match is caught when it is saved. Withdrawing an admitted subject now returns `withdrawn_tier`, which says whether the organization or project admission was removed.

## 2.32.0

### Minor Changes

- 846b422: Staff Admin MCP write tools now apply changes directly instead of through stored proposals and browser approval. Each tool is named after its operation, for example `set_organization_feature`. The server instructions and tool descriptions require agents to get explicit user confirmation before every change, and the staff event trail now records each write's operation and target.
- fe756cd: Staff Admin MCP now exposes every write operation the server implements while `GRAM_ADMIN_MCP_WRITES_ENABLED` is on. The `GRAM_ADMIN_MCP_WRITE_OPERATIONS` setting is gone, so each new write no longer needs a deployment change to go live.
- fe756cd: Staff can redeploy a project's active deployment from the organization's Projects page and through Admin MCP.
- 954c4a9: Staff can now view and set an MCP server's pinned login scopes from the admin dashboard's MCP server page, and `describe_mcp_server_health` reports them. Customer Identity settings no longer show pinned or requested scopes.
- b6d2df1: Platform MCP catalog search results now render as a carousel of server cards in MCP Apps clients. Each card shows the server's logo, name and description. A server not yet in the project has an **Add to project** button that asks the agent to add it, and a server already in the project has an **Open** link to its dashboard page. `search_mcp_catalog` takes an optional `project_slug`, which defaults to the organization's Default project, to mark servers already added. The text and structured results are unchanged.
- 3041d9b: The setup wizard has a new Set up Claude Desktop group with two cards.
  
  - **Register Speakeasy's plugins in Claude** walks syncing the plugin marketplace in Claude.ai, marking the observability plugin Required, choosing how MCP plugins install, and allowing Speakeasy in Claude's network egress settings. Claude Desktop runs only plugins registered on the Claude organization, not a copy the device agent installs.
  - **Add Claude organization instructions** gives the organization instruction that moves every conversation in Claude's unified view into Cowork, where the observability plugin captures it, and explains how to check it. It shows only for Claude Team: Enterprise captures Claude sessions through the Compliance API and inference hooks.
  
  Both cards complete on their own once the first Cowork transcript arrives. Set up Anthropic admin controls now covers Claude Code server-managed settings, Cowork native monitoring and the Organization Gateway, and its traffic check points Cowork to Agent Sessions. Setup cards can now name the plans they need, so a card shows only when the organization's recorded stack has one of them. The support matrix gains a Cowork organization instructions method, and the Anthropic Enterprise Rollout preset includes the new group.
- af7b712: Remove the built-in "Speakeasy Approvals" MCP server. Saving an approval policy no longer creates a per-project approvals server or adds it to the Default plugin, and policy responses no longer carry `approvals_server_setup`. Held tool calls now always point agents at the shared `/approvals-mcp` route, which accepts keys. Existing approvals servers answer as not found and drop out of plugins on their next publish. The MCP, plugin, gateway and policy pages no longer have Built-in server handling, and `builtin_backend` is gone from the MCP server API.
- 87607fe: Long-lived SSE responses now end before the load balancer's response deadline. Remote and tunneled MCP listen streams, and POST streams whose response has been relayed, close with an SSE `retry` hint at a configurable maximum age (`GRAM_STREAM_MAX_AGE`, default 55 minutes) so clients reconnect cleanly; `subscriptions/listen` streams receive their completion result first. The chat turn stream sends a keepalive comment every 25 seconds and rotates the same way, and the dashboard resumes it from its cursor. A new `gram.http.stream.duration` histogram records how every long-lived response ended, by route, method and end reason.
- e1c9f75: The project dashboard's Sessions tile and Most Agent Sessions by User card now count the sessions shown on the Agent Sessions page. They used to count session ids from telemetry, which includes sessions that were never captured, so the dashboard could show many more sessions than the list it links to. A new `chat.countByUser` endpoint returns per-user session counts with the same filters and visibility rules as `chat.list`.

### Patch Changes

- f436125: The staff Admin MCP event trail can now record each write's operation and target.
- f412f9a: Admin dashboard sessions and staff Admin MCP connections now expire after 48 hours of inactivity, and admin sessions end 45 days after sign-in however active they stay. Refreshing a staff Admin MCP token restarts the inactivity timeout, so a connection in regular use no longer needs daily consent. Every use still validates the staff member's session live, and each write still needs browser approval.
- 813c8c3: `listChallenges` takes `exclude_scopes`, applied before the total and the page. An agent's authorization checks leave out its org:hooks_ingest checks, one per hook event, so the checks that say what the agent may reach are no longer buried. The org Roles & Permissions checks page is unchanged.
- f17b136: Chat completions made with an agent credential or an admitted workload now record the acting agent on the session and carry no human identity, so the agent's owner can find and open those sessions without organization-wide transcript access. Sessions captured before this release are named after their agent on their next turn but keep their previous visibility.
- e8671c2: An agent gateway now tells an agent what is wrong with a server's credential and who can fix it, instead of telling it to ask a gateway administrator. A missing, rejected or expired connection says the server needs re-authentication and asks someone who can edit the agent to open its MCP sign-in step (`/<org>/projects/<project>/identities/agents/<agent>/edit?step=2`) and reconnect it. A 403 from the upstream says the upstream account may not do the call, which signing in again does not change. An agent not allowed to use a connection is sent to its permissions page instead of being told to reconnect, and a server no auth client serves goes to an admin of the server's project. A missing, rejected or expired credential configured on the server and shared by every caller goes to an admin of the server's project: a service account's on every gateway, and an API key's on agent gateways. Where the organization enforces auth clients, a member that offers a service account beside a personal client the agent has no connection for is served by the service account, on the agent gateway and the server's own endpoint; a client the agent may not use refuses the member on both. `connection_status` gives the sign-in link in its text and as `connectUrl` in its structured result, with `audience: "agent_editors"` and `reconnect: true` only on servers the agent connects through its own OAuth sign-in. A server it does not connect there says an admin of the server's project fixes it. No message names a person, and the links carry no credential.
- 01cfdf5: An agent's servers and their sign-in are now changed on a new MCP sign-in tab, second on the agent's page after Overview, instead of by walking the six-step setup wizard again. The tab lists the servers and how Speakeasy signs in to each, and saves each change as it is made, with a toast: adding servers in the Add servers dialog saves on Continue, and removing a server from the list or connecting an account saves at once. How the agent's keys sign in to a server is now asked on the server's row in the sign-in view, not in the server picker: an added server that offers shared credentials lists the connected account beside them, and a server with only one shared credential uses it without asking. A red count on the tab shows how many of the agent's servers need someone to sign in. The Edit button is gone from the agent page and the agents list; the agent is renamed inline from its page title. The expired-connection "Review connections" link, Permissions' "Change servers", and the agent gateway's "reconnect it" message now link to the new tab, old edit links redirect there, and a platform rule on the Agent sign-in tab has a Change link to the setup flow's Agent sign-in step. The Activity tab is renamed Audit trail, and an agent's old Activity links land on it. Command K offers each editable agent's MCP sign-in tab.
- 175f853: Tool usage reads for an agent's identity page now find the agent's traces before grouping them, so they finish inside ClickHouse's time limit on busy projects. Filter options load only the groups the page shows. A totals read that stops partway returns an error instead of zero calls. Tool logs say when totals or the timeline could not load, with a Retry, and the dashboard no longer retries a read the server answered with an error.
- 58cde2a: Capture and check user prompts delivered through AHP turn-start events, including prompts from the OpenCode adapter.
- 31c4587: Tool calls and function resource reads that Speakeasy runs itself are now cancelled and answered with a JSON-RPC error (`-32603`, `data.reason` `server_shutdown`) when they are still running 45 seconds into a shutdown, instead of being cut off when the shutdown deadline closes their connection. Tool calls are marked `retryable: false` and resource reads `retryable: true`. Interrupted calls keep their telemetry log and tool call record, which show status 503 and the `gram.tool_call.interrupt_reason` attribute, log a warning, and count on the `mcp.tool_call.shutdown_interrupted` metric.
- 98dd071: The Amplitude catalog entry links to Amplitude's MCP documentation. The catalog seed now also adds a seeded documentation link to existing entries that have none, without replacing a link staff set in the registry editor.
- 375e12a: A dashboard connection now only works in the browser that started it: signing in, the consent page (including the Code Mode tool review), and finishing a sign-in to an upstream service started from that page. Another browser that opens any of these links is sent to start again. A connection now has ten minutes from when it starts, the same as a trusted-provider sign-in. When it runs out, the page says the link expired. A sign-in restarted because the earlier one was revoked gets a fresh ten minutes. Sign-ins already in progress when this ships finish as before. One exception: when the consent page is on a different host from the sign-in (a custom domain or the authentication host), a sign-in that was in progress while this was rolling out may need to be started again.
- 5a920a8: ChatGPT connections to the Platform MCP now always list every Platform tool directly, instead of the search, describe and call tools that run other tools by name. The ChatGPT app directory requires each operation to be its own tool. The Search Speakeasy Tools and Get Speakeasy Tool Details tools now state that they are not destructive.
- 4327322: Connection outcomes now name the right party to fix them. Expired sign-ins, and sign-ins the person ended, count as failures, not policy blocks. A sign-in an admin or the directory ended is blocked, and the admin fixes it. Refresh tokens sent by the wrong app, damaged saved connections and agent connections that no longer match their server get their own outcomes.
- ef3bf86: A server connection check on the connect page that fails before reaching the service now records a connection event with its reason and who can fix it. Its error page names the check, suggests retrying only for an outage, and no longer shows internal error text. Any unexpected error page now points to Speakeasy support if it keeps happening, instead of telling people to try again shortly.
- 4e06864: Name the signed-in Claude account on Cowork sessions from their first upload. Inside the Cowork VM, where no device agent runs, `speakeasy-hooks` now reads the account email Claude provides and sends it with each transcript upload. A Cowork session no longer shows as anonymous when its first turn reaches Speakeasy before the session's first OTEL export.
- c3ed8c5: Shared skill pages on custom domains now route to the server backend.
- d5c83fe: The setup wizard hides cards the organization's recorded stack can't use: a card shows only when one of its methods works with any vendor or belongs to a vendor in the stack, and nothing changes for an organization without a recorded stack. Create marketplace and Distribute MCP servers now apply to every stack, because the device agent installs from the same marketplace. Cursor's team marketplace setup moves out of Set up Anthropic admin controls into its own optional Set up Cursor admin controls card, which applies only to stacks with Cursor, and Cursor traffic from the device agent now confirms on the other-platforms card. Setup copy names the device agent's coverage (Claude Code, Cursor, OpenAI Codex, GitHub Copilot) and the Anthropic, Cursor, and OpenAI integrations.
- 8a86080: Slack platform tools on a server with no Slack token, a token Slack rejects, or a token without a needed scope now fail with an error that says what is missing and who can fix it, instead of a generic internal error. A tool call the caller has to fix now answers with the tool's own client-safe message and code on every path (direct `/mcp/{slug}` calls, assistants, Platform MCP, and gateways) instead of the generic "tool call was rejected as invalid or not permitted". Rejections that carry no such message keep the generic text.
- e613d5a: The setup wizard no longer has a separate Create marketplace card or a Distribute MCP servers group. Distribute MCP servers is now a single card that publishes the plugin marketplace and lets you choose the servers to distribute, as every card that needs the marketplace already does. Saved onboarding playbooks that listed the group or the old card move to Distribute MCP servers when the server starts, and older setup links to either one open Distribute MCP servers. The Managed MCP Distribution preset lists the card instead of the group.
- cd30ba9: With upstream auth enforcement on, a change to a server's derived authorization server no longer invalidates saved consent or an approved gateway connection, and people are told to reconnect whenever a new consent can offer them a connection. With enforcement on, detaching a server's own sign-in client stops the server offering it instead of failing with a conflict; the underlying association is preserved.
- 171a1a8: With upstream auth enforcement on, the Platform MCP connection status, connection test, catalog readiness, XAA readiness and identity provider attachment now follow the auth clients a server offers, instead of its sign-in's bindings and associations. The Okta resource connections page follows them too.
- d98087e: A refresh token from an MCP session that reached its length limit now keeps answering "refresh_token has expired" after the 30-second replay window, instead of "unknown or already used", so health views tell the person to sign in again rather than blaming the AI app.
- a5811dc: A gateway tool call refused because a server's sign-in or settings changed since approval now names the server and says whether reconnecting fixes it or an administrator must. Describing the server, its connection status and Code Mode give the same answer. Connection health records the administrator case as `approval_needs_admin`. The gateway consent page now lets a person choose between two connected services for one server when sign-in enforcement is off, instead of showing it as not set up.
- f6ee513: Gateways no longer list builtin servers as members, so consent pages and server lists show only servers they can reach.
- 70d1819: A failed hosted tool call, direct or through a gateway, now records its most specific client-safe error on its Tool logs row. A describe_server that cannot reach its member is logged as a failure on the gateway's discovery row. For describe_server and describe_tools, each member that could not be reached gets a failed row with the reason, listing only the tools the call asked of it.
- b575f9e: Connection health now records a gateway server whose sign-in setup an admin changed as `setup_changed`, apart from a server the person has not signed in to yet. It names the person when reconnecting fixes it and an admin when it does not.
- 3ebaf1d: Gateways record an authorization check only for the servers a call names. Admitting and listing members, filtering a server's tools, and building the consent page's tool inventory no longer record a denied `mcp:connect` check for every private server or tool the caller has no grant for, so an agent's Failed authorization checks show only real denials. A request records each named server's check once, and each distinct refused tool once. A call that names a public server whose toolset is private now records that toolset's denial on organization and agent gateways too. A direct hosted server's tools/list still records its connection check, but no longer one check per tool.
- 3d3b69d: Add a daily per-install summary of hooks versions, endpoint generations and install routes, with queries for one organization's hooks fleet.
- de550fa: The hooks binary reports its effective fail-open setting, whether a debug log is on, and its spool depth once a day on its first hook event, and the server records them on that hook row.
- 2ba0424: Serve the hooks@0.3.46 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 7d52d75: With upstream auth enforcement on, an MCP server offers only the upstream sign-in clients configured for it. A server no longer picks up a client another server on the same User Identity issuer uses, or one a deleted server left behind. A server created on or moved onto an issuer it alone uses still offers the clients bound there. Deleting a server, gateway or toolset now also removes the sign-in bindings that gateway membership created for it.
- 3c84eb6: Consolidating a user session issuer onto another no longer stops when the same app is registered on both through its client metadata document, as Claude Code and Codex are. The source registration merges into the target's: sessions and consents move to it, a person who approved the same access through both issuers keeps the target's approval, and resources approved only through the source are added to it. A shared registration still blocks the migration when it was registered dynamically, or when an issuance selection profile ties it to the source issuer.
- f98c2a8: Failed OpenClaw gateway calls no longer stay "Pending" in Tool logs. OpenClaw's Codex harness sends an after-call hook for an MCP tool only when the call succeeds, so a failed call reported its start and nothing else. The OpenClaw observability plugin now reports, at the end of each run, every call still waiting for its result from the run's transcript: a failed call as a failure with its error, a successful one with its output. A call with no result in the transcript is not reported. Reinstall the plugin to get this. In Tool logs, a hook call with no result reads "Pending" for 10 minutes and "Unknown" after that, so calls from older plugins no longer look like they are still running.
- b2ca43a: The agent install step and the agent key install panel now have a folded "Need to update, reinstall or uninstall on OpenClaw?" section. It says that OpenClaw does not update the Speakeasy hooks plugin on its own, that running a new setup command replaces it, and gives the commands that remove the plugin and the `speakeasy` MCP server entry. A key issued from an existing agent's Install step now keeps the agent's hook ingestion grant, so a reinstalled hooks plugin can still send events. The agent install command now enables the OpenClaw plugin explicitly, so a reinstall after an uninstall does not leave it disabled.
- 6917e25: Organization gateways now include supported servers that offer typed upstream credentials when auth enforcement is enabled, even when a personal OAuth registration is not linked to the gateway sign-in. Connection setup and access checks still apply, and servers requiring caller-provided headers remain unavailable through the gateway.
- a108268: Platform MCP can read an agent identity: `get_agent_mcp_access` lists the MCP servers it may connect to, decided as its keys are checked (its own grants, its roles, and grants to everyone, where mcp:connect, mcp:read and mcp:write all count and blocks apply), the rules behind each, and whether it signs in with a shared credential, on behalf of named people, with no one assigned, or with the credential its own client sends. `list_agent_authorization_checks` lists its recent authorization checks with denials first, leaving out allowed org:hooks_ingest checks. Both use the dashboard's agent permissions. Member access reads now also count a grant that names a toolset-backed server by its toolset ID, as the dashboard's Access page writes it.
- 2bc5e0a: Connect on a Platform MCP server card now opens the server's sign-in page, which sets up sign-in and takes the user straight to the provider, instead of the server's Settings page. The card also shows the catalog name and logo, such as "Linear".
- 2a57b06: Platform MCP tools now show an inline result card in clients that render MCP Apps, such as ChatGPT. Each card links to the matching dashboard page: an MCP server, plugin, skill, risk policy, gateway, dashboard, or the section list when the exact page cannot be named. Reads show the resource, lists show a count and the first few rows, changes show what was done, and refused or unavailable calls show the reason with a request-access link when there is one. Analytics, logs, and results meant for the model stay text-only. Clients without MCP Apps and the managed assistant see the same results as before.
- 6550ba0: The Platform MCP plugin now ships a `platform-sign-in` skill. When the Platform tools are missing or a call fails with an authentication error, the agent walks the user through signing in for their client, including `codex mcp login platform` for Codex, which does not open the sign-in page for plugin MCP servers on its own. The other Platform workflows now point to this skill instead of asking the user to repair OAuth, and the marketplace README lists the Codex sign-in command.
- 9c35fe0: The Platform MCP plugin is now listed as "Speakeasy Platform" in Claude, Cursor and Codex marketplaces. The plugin name `speakeasy` and the MCP server name `platform` are unchanged, so existing installs keep working.
- a49fc60: The Speakeasy Platform Claude plugin now ships the Speakeasy icon at `.claude-plugin/icon.png` for its directory listing. Marketplace publishing to GitHub now supports binary files such as icons.
- ad1cb20: The Speakeasy Platform Claude plugin manifest now sets `privacyPolicyUrl` to Speakeasy's privacy policy, so the Claude plugin directory listing links to it.
- 017d978: Assistant runtimes no longer record a security event each time they start or stop. Every sandbox admits and withdraws its own workload identity, so a busy assistant filled the security log with hundreds of entries that no one had to act on. Creating the runtime's shared issuer, and any person withdrawing it, are still recorded as configuration changes. An agent's Credentials page now shows its running sandboxes as one "Assistant runtime" row with a count, instead of a row per sandbox.
- bb781ad: Remove the code that reads and serves external MCP deployment attachments. Tools from retired external MCP sources no longer resolve, on any deployment.
- b58ac33: Keep the selected server's resource and scopes when connecting a personal registration, including servers offering alternative providers and registrations without a legacy sign-in link. Strict providers no longer reject sign-in for a missing resource, and consent no longer asks to reconnect for account details the server does not request.
- 8554ffd: The Sentry catalog entry links to Sentry's MCP documentation.
- f98c2a8: A failed hook tool call now shows as failed in an agent session. Its result row is stored with an `error` finish reason, and a failure that carries no error text still gets a result row. The session drawer shows a red cross, a "Failed" label and the error as the call's output. A call with no result no longer gets a green check: it reads "Pending" for 10 minutes and "Unknown" after that, and a tool group with such a call is not marked complete.
- cd7d4d4: An agent session no longer shows as anonymous when its first prompt arrives before the session's identity telemetry. Once telemetry names the person, Speakeasy fills in the session's owner if it had none. It never replaces an owner already recorded and never adds one to a session an agent key produced.
- 8d91008: Sign-ups are now attributed to the campaign that brought the visitor. The sign-up page forwards its UTM parameters and analytics session to the login request, and the server attaches them, with the sign-up host, to the first-time sign-up and new organization events.
- fa6f37b: Fix connecting, disconnecting, refreshing and verifying a sign-in that an administrator added to an MCP server as a credential. Connecting now names the server as the requested resource, so providers that require a resource no longer refuse the sign-in, and rotate and delete confirmations list the servers that offer the client. These connections are now also refreshed and re-checked in the background, the auto-refresh choice applies to them, and connection links sent to a person complete for them.
- 9343348: Calling a tool the MCP server doesn't have is no longer shown in connection history as a Speakeasy error.

## 2.31.0

### Minor Changes

- 7a71623: The device agent can now download the organization's Claude observability plugin for a user to upload to claude.ai, so sessions in Claude's cloud environment are recorded under that user. The plugin carries a hooks-only key owned by the user, and each download replaces their previous one. The download needs the user's own key; the shared org install key is refused.
- 5e62b3a: Device agents can report crashes, recovered panics and update rollbacks to the control plane, including agents on servers and CI that authenticate with an agent key. Only reports shaped like a device agent crash are accepted; they are scrubbed again on arrival, forwarded to monitoring as logs and a crash count, and not stored.
- 1f3f475: Agent identity pages no longer send one MCP server activity request per project. A new `telemetry.getOrgMcpServerActivity` endpoint returns recent activity for every readable project in one request and scans only the recent window. The agents roster also stops loading people-only data it never shows.
- ccfb531: Add an MCP Gateway column to the observed coverage matrix on each organization's record in the staff admin app.
  
  Every other column is an agent surface folded from a `hook_source`. The gateway is Speakeasy itself, so its evidence is read from the traffic it served rather than from what an agent reported: session activity counts non-hook `trace_summaries` traces carrying a toolset slug or a meta MCP server id, matching how the tool-usage reads classify hosted and gateway MCP servers; identity counts the calls bound to a person, stating calls bound only to a managed agent separately; policy enforcement counts distinct mediated executions a risk policy stopped, read from `risk_findings` rows with a non-empty `mediation_surface`.
  
  Two cells can never report for the gateway — it brokers tool calls rather than model calls, and shadow servers are by definition reached around it — so cells carry a new `na` status that reads as inapplicable rather than as a gap an integration could close. Cells also carry a `unit`, letting a column name what it counts when the capability's own unit does not fit: the gateway is measured in tool calls where an agent surface is measured in sessions.
- 741dc77: Add an opt-in setting on remote session clients that sends the connecting MCP client's self-reported name to the provider as `speakeasy_client_name` on `/authorize`. It is off by default and only sent for anonymous sessions.
- ac9c37b: The GitHub Actions setup offers a fourth choice of jobs, **Pull requests**. It writes the exact rule `repo:<owner>/<repo>:pull_request`, which admits pull request jobs that use no environment and refuses branch, tag and environment jobs. The generated workflow runs only on `pull_request` (opened, synchronize, reopened and ready for review) and skips pull requests from forks, which get no GitHub token. The setup warns that anyone who can push a branch can run such a job with the workflow as their branch has it, and that a `pull_request_target` workflow is admitted too, a fork's pull request included. Editing an agent whose rule admits pull requests opens on this choice. GitHub Actions is still offered only where the `workload-platform-github-actions` feature flag is on.
- 339d492: Add an authenticated setup connection test that initializes a Remote MCP connection and discovers tools using the signed-in user's saved authorization without executing tools. Add an opt-in single-server guard to identity configuration saves, and normalize Slack's comma-separated granted scopes during OAuth callbacks and refreshes.
- 8e5727e: Before you delete an MCP server, turn it off, change its sign-in, remove its upstream authorization server, or change or remove one of its addresses, the confirmation now lists who holds an active connection and when each one last used it. Callers whose sign-in is shared with other servers are marked, and you type the server's name to confirm.
- 6a49697: Speed up the project home page by cutting the requests it makes.
  
  - `telemetry.getProjectOverview` takes a new `include_usage` flag. It returns the per-user and per-agent usage breakdowns in the same response. When the project has no agent usage, it returns `mcp_usage` instead: the number of external end users, the top end users by tool calls, the most used tools, and the tools with the highest failure rate. The dashboard no longer chains `telemetry.query` and `telemetry.searchUsers` calls after the overview.
  - `telemetry.getProjectOverview` no longer returns fields the dashboard never read: `comparison`, `metrics_mode`, and the summary's `resolved_chats`, `failed_chats`, `active_users_count`, `top_users` and `llm_client_breakdown`. The server no longer runs the queries behind them.
  - `chat.list` takes a new `pinned_first` flag. The home page's recent chats now load with one call instead of two.
  - The dashboard asks the server to create the project assistant at most once per page load, instead of once per component that needs it.
- 5b345d7: Deployments no longer accept or carry external MCP servers. The `external_mcps` field on deployment creation and the `upsert_external_mcps` field on evolve are removed, and evolving or redeploying a deployment produces one without the external MCP servers its source had. `exclude_external_mcps` is still accepted but has nothing left to exclude. Deployment processing no longer creates tools for external MCP servers; older deployments that already have them keep serving them.

### Patch Changes

- 2356df7: An agent's Activity tab now shows when someone grants it their connection or removes it, and says what each permission change touched. Attaching or detaching a connection also records `agent:connection_attach` or `agent:connection_detach` with the agent as subject, next to the existing `remote_session:attach` and `remote_session:detach` entries. A permission change row now reads, for example, "mcp:connect · Acme Ops" instead of only "Added direct policy grant to agent".
- 5de619b: Device agent crash reports now keep crashes from the daemon and the menu bar app apart when they share a function name, and can carry the device's OS release.
- 7c6b116: Signing out everywhere now revokes chat tokens derived from earlier dashboard sessions, including access to chat attachments and creation of signed attachment URLs. New sessions remain valid, and API-key and anonymous chat tokens keep their existing behavior. Session revocation lookup failures return a server error instead of an invalid-credential response.
- b4f5e88: Sign-in no longer fails with "remote login callback did not identify the expected issuer" for providers such as Zoom, whose OAuth metadata does not advertise RFC 9207 `iss` support but whose OpenID metadata does. Speakeasy now reads that setting only from the provider's primary metadata document, and affected providers recover after their next metadata refresh.
- 05205e3: People using a public MCP server without signing in are now asked to reconnect when their provider connection can no longer be renewed. Before, every request failed until they removed and re-added the connection.
- 9b26783: Apply the invited role when the identity provider returns an existing membership without that role. Preserve existing roles in WorkOS and Speakeasy. Refresh the membership before replacing its roles.
- 2d6ba82: An agent that an assistant acts as now lists the assistant's sessions on its identity Overview and Sessions tabs, and in Agent Sessions filtered to that agent, instead of showing none.
- b8c3bb2: Staff can backfill explicit MCP connect grants for everyone who can view or manage an MCP server, so access stays the same once viewing or managing a server no longer implies connecting to it.
- ecd89cd: The card shown after an agent adds a catalog MCP server through Platform MCP now shows the real next step: Add credentials, Connect when only sign-in is left, or no button when nothing required is left. It no longer always says Finish setup. The MCP server readiness bar now treats Included in Plugin as optional and does not count it as a step left.
- 8caefb9: Catalogue promotion no longer files a setup-guide request when the guide repository already has a guide for the promoted slug, or an open pull request changing it. Staff see "Guide already exists" or "Guide in review" with a link in the admin dashboard and Admin MCP. An open guide pull request is rechecked daily and flagged for staff after 14 days.
- 81c7576: The catalogue promotion review form now warns when the setup guide slug already belongs to a published guide, and suggests the existing guide's slug when the server's endpoint matches one. The Admin MCP promotion preview shows the same check. Publishing is unchanged.
- c334170: `speakeasy auth` now signs in with a PKCE one-time code instead of receiving an API key on its local callback. The CLI sends a code challenge with the browser login, the dashboard returns only a short-lived code bound to that challenge, and the CLI redeems the code with a verifier that never leaves the process. A key for another organization can no longer be swapped in through the callback, and a process that reads the callback gets nothing usable. The callback URL also carries a single-use state token, so stray or forged callbacks are rejected without ending the real login. `cliAuth.authorize` accepts `key_scope: producer` for this flow; it requires org:admin, the same as creating a producer key in the dashboard, and the key is recorded in the audit log.
- e73cfef: Keep a person's saved company sign-in when the identity provider rejects a refresh for a reason that doesn't say the token is dead. Later requests try again every five minutes, so access can return without a new sign-in once an administrator fixes the problem at the provider. If the provider keeps refusing for three days, or a retry gets no clear answer from it, the person is asked to sign in again. A rejection of the client itself or a local setup fault does not start the three-day window, since a sign-in cannot fix it. A rate limit on a working sign-in no longer forces a new one. The connect page now says a kept sign-in is retried by itself. The person is also asked to sign in when a refresh was left unfinished or the sign-in setup changed, and company sign-in errors no longer show raw codes.
- 86cc25f: Chat attachments can no longer run script on the Speakeasy API or dashboard origin. `assets.serveChatAttachment` and `assets.serveChatAttachmentSigned` now send `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox` and `X-Content-Type-Options: nosniff` with every attachment, and a `Content-Disposition` that displays raster images, audio, plain text, CSV, Markdown and JSON inline and downloads everything else, including HTML, SVG, XML and PDF. Fetching an attachment or embedding it as an image or audio source works as before. In chat, opening an HTML, SVG, XML or other active attachment now downloads it instead of opening it in a new tab, and replayed SVG images show the file icon instead of a preview.
- 003aa12: Record MCP connection attempts in ClickHouse: one row per step, with a stable reason code, who fixes it and a plain-language message per code. Attempts carry through Speakeasy and provider sign-in. `/authorize` and the provider callback are recorded. New attempts and single-request rows share a per-organization ceiling, and only catalog apps keep their host in `app_key`.
- b877cd9: The `mcp.connection.events.dropped` metric now counts only connection events that were lost. Single-request rows held back by the rate limit or the queue share are written later as a repeat count, so they no longer count as `rate_limited` or `queue_reserved`. A held-back row lost when its key is evicted counts once, as `repeats_lost`, and a lost row that carries repeats counts every event it stood for.
- b7cdd95: Add ClickHouse tables for MCP connection attempts: one row per step, a 30-minute rollup and a long-term daily table with no org, project or person.
- fd3ba7c: Seed realistic request and refresh outcomes in the demo workspace, including member-scoped gateway refusals, renewal failures, and client attribution for request-driven refreshes.
- b43655e: Reloading a gateway sign-in page no longer records every member's sign-in status again. Within one sign-in attempt, a member gets a new record only when its status changes, such as when it goes from needing sign-in to connected.
- 3ff94c3: The consent page tool picker now loads a server's tools for people who connect through their company sign-in, so they can choose tools before giving access.
- c314de1: Capture Claude sessions from the unified Chat/Cowork mode, where Claude runs plugin hooks only inside the Cowork VM. When the standard Claude observability plugin runs there, `speakeasy-hooks` now relays no per-event hook and instead, each time Stop fires, uploads the transcript lines written since its last successful upload to the new `POST /transcript` endpoint. The server stores those lines as the session's chat history, keyed by transcript entry, so a re-sent line is never stored twice. The binary recognizes the Cowork VM from Claude Code's entrypoint, so the same plugin keeps relaying per-event hooks, and enforcing policy, in Claude Code. Policy is not enforced inside the Cowork VM.
- ba32126: Saving a server's Team Access or an auth client's access no longer fails with "unknown principal" when a rule names an agent that was deleted. Rules for deleted agents are no longer listed and are removed on the next save, and deleting an agent now removes its rules everywhere.
- 735fbe3: Organization admins can turn device agent crash reports off for their fleet from the device agent configuration page.
- 8216054: Device coverage no longer credits a device with a policy report from another machine. When a device's own agent hasn't reported, its assigned user's report stands in only if it names no other serial and comes from the same OS family, so a MacBook no longer shows "Enforcing policy" because the same person's Windows machine reported.
- ce4737e: Hook endpoints now reject request bodies larger than 20 MiB, both on the wire and after gzip decompression, with a 413 before the body is parsed or the caller is authenticated. Skill content uploads keep their stricter 512 KiB limit and now also answer oversized bodies with 413 instead of 400.
- 3c5581b: Removing every assistant permission from the built-in Admin or Member role now revokes assistant access for its members. Effective permissions always match the role's stored grants; organizations created before assistant permissions existed receive their stored defaults through a one-time backfill.
- c815d93: Members with agent:write on an agent can now list and open that agent's sessions read only, and the dashboard shows them its Sessions panel.
- 503ce66: Prompt and session events from hook-based agents such as OpenClaw and Kit no longer count as tool calls, including rows stored before this change.
- 2f50641: OpenClaw cron sessions are now titled "Cron: <job name>" instead of the raw cron envelope, including chats stored before this change.
- 6e241c3: The agent page now shows whom the agent acts for on each MCP server instead of "Authorized by", and tool calls made with an agent API key no longer record the key's issuer as the person the agent acted for.
- 4faf739: Gateway tool calls that fail before dispatch now write a failed tool call row, and functions that fail with unset environment variables say which variables are missing.
- 1d98a9e: Rules that block MCP tools by type, like "block destructive tools", now apply to tools Speakeasy hasn't seen before on remote MCP servers. Speakeasy records a server's tools whenever they're listed, and looks up any unrecorded tool before running it, so these rules no longer depend on someone opening the server in the dashboard. A call is refused if the tool can't be checked.
- 71f1616: In an organization that enforces upstream auth, every caller of a remote or tunneled MCP server now gets its upstream credential from the credentials that server offers, never from whatever the server's sign-in happens to link. People whose chosen credential had outdated header copies, could fall back to company sign-in, or was an identity-provider credential were asked to reconnect, or refused a token refresh, when the sign-in did not also link that credential; they now keep working. Agent API keys with no credential picked for a server, assistants without an agent identity, and Platform MCP calls through the organization gateway use the one credential the server offers them, or none when it needs none, and are refused when there are several to choose from. An assistant without an agent identity can no longer use a person's own connection; give it an agent identity to act for that person. A session for a hosted server can refresh its token again.
- 2395d7b: Selecting an environment whose values reach tool code now requires `environment:read` on that environment, not only project, MCP server or assistant write access. This applies to direct tool invocation, environment links on sources and toolsets, a toolset's default environment, an MCP server's environment, and an assistant's per-server environments. A project-wide grant covers every environment in the project, and a grant on one environment covers only that one. Existing bindings keep working, and legacy API keys are unchanged.
- f7b6473: When an identity provider rate-limits a company sign-in refresh, Speakeasy now waits as long as the provider's Retry-After asks (at least one minute, at most five) before trying again.
- df33431: The Platform MCP card's setup link now names the open step. On the MCP server's settings page, a banner at the top of the Identity section says what is left: add an API key, set up the OAuth client your team signs in with, or sign in. For an API key, the Custom Headers list opens on its own. When the step is done, the banner says the server is ready to use. The banner and the sidebar readiness bar now use the same check.
- 32d18f2: Add a `forward_client_name` column to remote session clients, off by default, ahead of an opt-in setting that sends the connecting MCP client's name to the provider.
- 138f46e: MCP clients such as Codex now show plain-language titles for Speakeasy's tool search, tool details, run and code-mode tools, for catalog tools that used to say "Reviewed", and for the feedback tool. Gateway search, details, run and connection tools now have titles too, so clients no longer show their raw names.
- 115d2d4: Consent capture, gateway serving, explicit selections, annotation snapshots and live-grant witnesses now share a 10,000-tool limit. Larger inventories show an actionable size error instead of asking users to retry. Single-server pickers use the same budget. Consent forms and serialized policies support larger selections while retaining size bounds and storage-format headroom.
- 7f7cd45: With upstream auth enforcement on, gateways decide consent from the credentials each server offers. A person can connect a server whose personal sign-in is not linked to the gateway, a server offering no personal sign-in no longer reads as needing setup, and a sign-in no server offers can no longer be connected.
- e0da93f: Gateway instructions now open with one line naming the servers the caller can use, so agents that load tools on demand, such as Codex, know what the gateway reaches before they search. The line stays within 250 characters and ends with a count when servers do not fit. Gateways with their own instructions keep them as written, and the gateway settings page now says so.
- 6b46c5a: Platform tools such as Slack now run when an agent or organization gateway calls them through `execute_tool`. The call runs in the project of the server that hosts the tool, instead of failing with "platform tool requires project auth context".
- 2c9cfe8: When a gateway server gets a sign-in after a person approved it as needing none, calling that server now says what to do: reconnect the gateway in their AI app, or ask an administrator if reconnecting can't fix it. The session keeps working for the gateway's other servers, and token refresh is unchanged. In Code Mode, `tools.connect` now returns that message when reconnecting can't fix it, instead of a sign-in link. Gateway messages now say "Reconnect this gateway in your AI app" wherever that's the fix.
- c551914: In Tool Logs, the gateway name on a call that reached an agent gateway or the organization gateway now opens that gateway's page. It used to open the stored gateway page, which has nothing for these gateways and failed to load. An agent gateway opens the agent's Permissions tab and the organization gateway opens its own page, the same places the "dispatched through gateway" icon already opens. Tool usage traces now report the kind, project and agent of the gateway a call reached.
- 59fb8c7: Hook telemetry rows now record which endpoint generation sent them, and take the hooks binary version from the event envelope when the request headers don't carry it, including on offline-spool replays.
- 59fb8c7: Generated hooks plugins record how they were installed (marketplace, download, agent install) in `speakeasy.json`, and the hooks binary reports it on every request so it shows up on hook telemetry. `speakeasy-hooks install` marks its plugins as `hooks_install`, and `SPEAKEASY_AI_HOOKS_INSTALL_ROUTE` overrides the value for managed installs.
- d1e5d0a: Serve the hooks@0.3.43 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 916ca29: Record inbound MCP refresh outcomes, including successful rotation, replay, expired or refused grants, and upstream reconnect requirements. Outages during refresh checks now return a retryable 503 or 500 instead of `invalid_grant`, and a failed session lookup during refresh replay returns a retryable 503 instead of a 500.
- 9a8baff: The Inspect tab now lists every tool an MCP server offers and shows which ones your access doesn't include under "Not available". Viewing the tab or syncing no longer records or removes tools based on one person's access. Sync is offered only to people who can edit the server, once its tools have been saved, and the connect prompt now explains that you sign in with your own account.
- b437027: Kit assistants can use built-in Speakeasy tools, including replying in Slack threads, alongside their attached MCP servers. A Kit runtime that cannot recover is replaced automatically on the next message instead of refusing every turn, and slow sandbox startups no longer abort the runtime partway through.
- b70dbb2: Kit assistants can use built-in Speakeasy tools such as replying in Slack, and a Kit runtime that can no longer serve turns is replaced automatically on the next message instead of refusing every turn.
- 77acff5: Kit assistants now reply to new Slack threads and to conversations started before a runtime was replaced. A fresh Kit session in a conversation with earlier assistant turns is told that earlier messages are unavailable, instead of the turn failing.
- 5e10d6b: Clean up retired Kit assistant runtimes promptly: their sandbox resources and workload credentials are now withdrawn within about an hour of retirement, even when the assistant stays busy.
- 825d644: Idle Kit assistants on managed GKE checkpoint and stop again instead of staying stuck mid-checkpoint and refusing new turns.
- e218d64: Kit assistants can run on deployments without a separate authentication host. Their workload issuer falls back to the server URL instead of the server refusing to start.
- a6b5787: Record refused and failed MCP request outcomes with client and server attribution, including gateway member failures, credential gaps, and hosted access refusals. Successful requests do not create connection outcome rows.
  
  Gateway recovery guidance uses fixed, slug-free text; the affected server remains identified separately in structured results. Routine access-token expiry and HTTP-successful tool errors do not create connection-failure rows.
- 2acb565: OpenClaw calls to a Speakeasy gateway now show as Gateway calls instead of Shadow MCP calls. OpenClaw names MCP tools `<server>__<tool>`, so a gateway configured as "speakeasy" looked like any third-party server of that name. The OpenClaw observability plugin now sends the name and URL of each configured MCP server on tool events, never its headers or credentials, and `speakeasy-hooks` reports the URL the call reached. Tool usage classifies calls to agent gateways (`/agent-mcp/<agent>`), the organization gateway and project gateways by that URL and names them after the agent, organization or project. A third-party server with the same name at another URL stays a shadow MCP server. The relay half takes effect with the next `speakeasy-hooks` release pin.
- 2592515: OpenClaw MCP tool calls now show as Shadow MCP calls in Tool Logs, named after the server they reached, instead of as local tools. OpenClaw names MCP tools `<server>__<tool>` and stamps every MCP result with `details.mcpServer`, so ingest reads the server from that marker. This needs no plugin or `speakeasy-hooks` update. A call's pre-call row has no result, so tool usage carries the server across every row of the call and the call stays one row.
- b773c7d: Connection history records a provider or tunnel outage as that outage even when the outage record can't be stored or read, and the agent consent and token checks classify outages and busy refreshes the same way as other paths.
- 1e11a63: Temporary outages no longer read as sign-in failures: affected routes answer with a retryable 503, and sign-in, connect and gateway pages say the problem should clear.
- 189dd57: Record provider token refresh outcomes with their server or provider-session attribution, including scheduled refreshes and refreshes that finish after the caller disconnects.
- 339d492: Add a default-off, staff-managed provider setup rollout per organization. Gate live connection testing while preserving existing credential and OAuth flows.
- e236ba6: A sign-in where the provider reports a zero, negative or unreadable lifetime now works instead of showing as expired straight away or failing. On a direct server with no credential choice, "Give access" now refuses a posted approval, as well as disabling the button, while every service on the page still needs connecting or reconnecting, and the page says so. When Verify cannot get a working sign-in, it now returns to the service on the page, which says to reconnect or try again, and its log says why.
- 49f5d2c: Add opt-in hooks that distinguish local request setup failures, private-connection capacity, and platform availability checks for MCP connection history. Nothing enables them yet, so connection history and request responses do not change. Tunnel gateways now label their own forward-token refusals with an internal status.
- d21ea12: Connection history now records our own failures to resolve a sign-in, load a gateway member's credentials, or run a hosted server's security check, and gateway tool calls refused because a server's approval no longer matches, in Code Mode too. Hosted servers stop recording notifications.
- 953f0f9: Record sign-in outcomes on connection attempts: Speakeasy sign-in, consent and `/token` for private servers, public servers and gateways, provider sign-in and its check of the new token, each gateway member's status on the consent page, and gateway tool listings. Responses do not change.
- b9294d4: An MCP connection no longer breaks when a client disconnects while Speakeasy is refreshing its provider token. The refresh now finishes and saves the new token, so the person does not have to reconnect.
- 42addc4: Carry server, client, and trigger attribution through provider refreshes, distinguishing request-driven refreshes from background work.
- dbddb5a: The External MCP migration page and its admin API are gone from the admin dashboard now that the migration is finished. Past migrations still show correctly in audit logs, and deleting a toolset whose server was migrated still leaves that server working.
- 3b06e49: Attribute connection outcomes to the client identity reported by an MCP session, with request client detection as a fallback.
- 4ed5001: Speakeasy now asks for a review before sensitive access is granted and records it when it is. In the role editor, a save that adds a permission, or adds members or agents to a role that already grants a sensitive one, opens a review step that lists what is added and what the new holders gain, and waits for a confirmation when any of it exposes other members' activity or allows destructive changes. Manage Roles and Grant Access preview what a role adds to what the member already holds, counting a permission held on one project that the role gives everywhere, and wait for the same confirmation. The `access_role:create`, `access_role:update` and `access_member:update_role` audit rows carry `sensitive_scopes_added` in their metadata, naming the sensitive permissions the change gave that were not held before or were held only on some resources; a change that adds nothing sensitive writes no metadata.
- d616859: Saving an MCP server's User Identity no longer removes the sign-in client other servers on the same issuer use. A client for a new provider is added alongside the others, a provider that already has a client reuses it, and a server's callers only need that server's own clients. Turning off User Identity on a server now only removes that server's own clients. Replacing a client other servers use is an explicit choice that lists them, and they move to the new client together.
- 184637a: Record sign-in renewal outcomes so connection diagnostics distinguish successful renewals, temporary provider failures, setup problems, and cases that require signing in again.
- 0a6fa0b: New organizations no longer get an organization-wide sign-in at signup. New MCP servers defaulted to it, which tied every server's upstream client to one sign-in and let one server show another provider's client. Until an admin sets up an organization-wide sign-in, the Organization Gateway is not available to new organizations, including through Platform MCP.
- 44e06d5: Administrators can give a member, a role, an agent or everyone a scope for a limited time, such as an hour of `chat:read` for an investigation, without changing role assignments. `access.createTemporaryGrant` sets a deadline between five minutes and 24 hours away. Once it passes the grant stops authorizing new requests, with no sign-out or role removal. `access.listTemporaryGrants` takes a principal URN and shows each of its grants' boundary, remaining time and the other grants that would keep the same access. `access.renewTemporaryGrant` and `access.revokeTemporaryGrant` move or end a grant without touching permanent grants. Each change is recorded in the audit log, including whether administrators gave the access to themselves.
- 5aa992b: Make onboarding customization accessible from each organization's sidebar and Overview. Configure wizard steps and apply shared templates in a tenant-scoped workspace, with explicit save behavior and a separate recorded stack section.
  
  Allow organization-scoped updates only for the owning organization. Deploy the API before the Admin SPA. Do not roll back the server alone while the newer SPA is served.
- 346ecdc: Tool logs name every gateway a call went through, including gateways in other projects, agent gateways and the organization gateway. The gateway icon on a tool call now opens that gateway's page, where you can see the MCP servers behind it.
- d616859: Turning off User Identity on an MCP server now takes effect in every case, including when a gateway shares its issuer or no server has claimed its sign-in client. Settings now show the sign-in clients a server's callers actually need, so the page no longer reads No Identity while requests still ask callers to sign in, and saving reports an error rather than success when nothing was removed.

## 2.30.0

### Minor Changes

- 9701990: The agent install command now sets up OpenClaw: the agent gateway, the observability plugin with the agent's key, and conversation access. An agent's key now outranks cached sign-ins.
- 3c2e97d: When creating an agent key, a server that offers several shared upstream credentials asks which one the key uses there, and the key cannot be issued until one is chosen. Where typed upstream authentication is enforced, the key is served on that server, directly or through the agent's gateway, with the chosen credential, checked again on every request; servers it has no choice for keep working as before. A rotated key keeps its choices. Service accounts now serve an agent the same way they serve a person.
- 25ef867: Where typed upstream authentication is enforced, the consent screen offers each MCP server's upstream credentials that the person may use and records the one they pick for the new connection. A server with several shows a choice, preselecting the credential the person last approved there, otherwise an identity-provider sign-in, then a shared credential by name, then their own account, then their app's own credential. A gateway offers the choice per server. A server whose credentials the person may not use reads "No access", and one whose sign-in isn't set up says so, instead of offering a connection that cannot work.
- c9d64c6: Administrators can create upstream credentials for an MCP server: a personal connection or service account over an existing OAuth registration, a static credential with stored headers, or a pass-through of a caller's header. An existing credential can be offered on more servers instead of copied, and an administrator-created credential's headers can be replaced to rotate it, keeping secret values that are not re-entered. Each change is audited, and the Platform MCP can offer an existing credential on another server. Credentials an administrator creates take effect where typed upstream authentication is enforced.
- 5fcad8a: Apps and workloads that sign in without a browser can now get sessions on MCP servers that offer several upstream credentials. A token request can name the credential for each server with `upstream_auth_client=<server id>:<credential id>` (or `:none`). Without one, the session uses the credential an admin chose for that app in the server's **Upstream credentials** settings, or the only credential the caller can use. When several credentials qualify and none was chosen, the request fails with `selection_required`; when the credential still needs setup, with `setup_required`. Applies to organizations where typed upstream credentials are enforced.
- 9146e3f: Assistants now show and let you choose which upstream credential they use on each MCP server they reach, under each trigger, separately for turns that act for a person and turns that act for nobody. Open an assistant, then **Identity** → **Upstream credentials**. Servers that offer several credentials say so until one is chosen. Turns already running keep the credential they started with. Turns that act for nobody can use shared credentials only. Each change is recorded in the audit log.
- 0ae2b74: When an assistant acts for a person, servers that use that person's own account now use their connection, not the assistant owner's. If the person has not connected yet, or must reconnect, the assistant sends them a private link. The link works only for that person while signed in to Speakeasy and expires after 15 minutes. If they don't have access, the link page says "No access" and offers no way to connect. In Slack, the link goes to the person as an ephemeral message or DM, never into the channel.
- 59c925c: Platform MCP `set_mcp_address` adds and changes hosted MCP server endpoints under the dashboard's hosted address rules, and `set_mcp_address` and `set_mcp_network_access` return a preview of the exact change when called without `confirmed: true`.
- e0cf26d: Inbound EMA accepts ID-JAGs with no `resource` claim, like the ones Okta issues. The token request then names the MCP server in its `resource` parameter, and the session works only for that server. An inbound-only trust link now needs an identity provider with a JWKS URL. Metadata stops advertising the ID-JAG grant when that URL is missing.
  
  Token requests on MCP authorization servers that name no `resource` where one is required now get `invalid_target` (RFC 8707 §2) instead of `invalid_request`, matching the authorization endpoint.
- 19700bd: ID-JAG exchanges now accept only clients that use a client ID metadata document and that the issuer's existing client admission allows in open or presets mode; disabled admits none, and an issuer in disabled mode no longer advertises the ID-JAG grant profile. Dynamically registered and other non-document clients get `unauthorized_client` before the assertion is used, and every client refusal on this grant is logged and counted as an ID-JAG rejection. On a shared authorization server, an ID-JAG token request that names no `resource` is routed by the assertion's `resource` claim, so Codex works against the organization gateway; an unreadable assertion, or a resource claim that names no MCP server of that authorization server, gets `invalid_grant`. When neither the request nor the assertion names a resource, the exchange goes to the organization gateway if it is turned on and signs users in through that authorization server, and is otherwise refused with `invalid_request` as before. `get_inbound_ema_trust` reports each issuer's admission mode, its custom client URLs and the preset clients, and explains what presets or disabled mode means for ID-JAG sign-in.
- f137e9a: Organization administrators can trust an identity provider for inbound enterprise-managed authorization from the Platform MCP, read the audience to configure and whether directory sync is set up, and remove the trust. Rejected ID-JAG exchanges now log their specific reason and are counted by outcome and reason on the `oauth.id_jag.exchange` metric. The demo organization's workforce issuer now trusts its seeded identity provider for inbound EMA. Once a trust change is saved, the trust tools return the applied result even if reading it back fails, marking the unread parts unavailable.
- eb80e1b: Gateways serve skills over MCP: a stored gateway and the organization gateway answer `skills/list`, `skills/get` and skill reads with the skills linked to them plus the skills linked to every member server the caller reaches through them, behind the skills-over-mcp flag.
- 92d0ccf: Security activity such as an agent's runtime admitting its own workload identity is now recorded in its own log, separate from configuration changes. The audit log shows configuration changes by default and switches to security activity, where consecutive entries from the same agent are grouped by day. `auditlogs.list` and `auditlogs.listFacets` accept a `category` to choose the log, entries and webhook payloads carry it, and Kit runtime workload entries are attributed to the assistant's agent.
- e3b0d96: The built-in Admin and Member roles now include permission to use MCP auth clients alongside permission to connect to MCP servers. API key policies can now grant use of every auth client instead of naming each one.
- c8dd6d8: New hosted MCP servers now start private instead of disabled, so they can be used with credentials right away without a separate enable step. Only an organization's first server still joins the project's Default plugin automatically; later servers reach people once they are added to a plugin.
- b2e8d3f: Device agents can report their applied state with `agent.reportState`: the policy etag they enforce, each tool's enforcement outcome, their versions, and their update posture. Speakeasy stores the latest report per user per machine, and records the etag it serves each user so a device's attested state can be checked against it.
- 8099a7b: Device coverage now says whether each active device enforces the policy Speakeasy served it. Every `agent_active` device carries a `policy_state` of `attested`, `outdated`, `unreported` or `halted`, the coverage counts break `agent_active` down by those states, and `listManagedDevices` can filter by them and returns the device's last reported agent state. A fresh state report now also counts as agent liveness, so a device whose build was blocked from polling still shows as active and halted.
- 5f42247: Start pay as you go from an embedded Stripe Checkout form on the current page. The checkout endpoint returns the client secret and publishable key that form mounts.
- e6da68f: GitHub Actions is now a workload platform with a guided setup, listed under **Coming soon** until a stable speakeasyd release supports it. Once it is offered, an agent's credential can be **GitHub Actions**: you name one repository on github.com, and its jobs sign in as the agent with their own GitHub token, through the Speakeasy device agent action. You choose which jobs: the whole repository (every branch, tag, environment and pull request job), one branch, or one environment, whose protection rules GitHub applies before the job starts. The setup trusts GitHub for the whole organization and gives the agent `org:device_agent_sync` and `org:hooks_ingest` for the current project, so the job can fetch the agent's plugins, call its MCP servers and send hook events as that one agent. It warns who can run such a job, lists the plugins the job will receive, and prints the workflow with your organization ID and project filled in, running only where the rule admits its jobs. Repositories that use GitHub's immutable subjects are supported by adding `@ID` to the owner and repository names.
  
  The platform catalog can describe alternative access rules beside a platform's default; GitHub Actions is the first to use them. A catalog platform that is listed but not offered yet is named under Coming soon rather than shown as an unavailable setup, and an agent whose rule uses such a platform's issuer is edited as a custom issuer.
  
  Catalog platform setups no longer treat a project's own issuer for the same URL as the organization trusting the platform, and they warn about every project whose own issuer would take precedence over the organization-wide rule for that project's MCP servers, naming each one and any project they could not check.
  
  The workflow step offers Claude Code and Codex as tabs, each with its product logo, in the same tabbed panel as the agent's Connect step. It generates the selected tool's install steps, official GitHub Action, and API-key secret instructions. Both connect to Speakeasy before running the agent; Codex shares the configuration directory populated by the device agent.
  
  The generated workflow pins every action it uses to a commit, and the Claude Code and Codex CLIs to a version. The device agent action installs the latest stable speakeasyd, and its `version` input pins one. The plugins step says which servers a job skips: gateways, which do not accept agents yet, and servers with no Speakeasy authorization server, which a job cannot get a token for. A deployment that does not serve Speakeasy over https cannot set GitHub Actions up, because the action refuses a plain-http control plane. Command K offers "Set up" for each platform with a guided setup, to people who can manage workload identities.
- 8b0b066: Platform MCP shows an inline card in apps that render MCP Apps, such as ChatGPT and Claude. Adding an MCP server to a project shows the server, its project, that it stays private until it is added to a plugin, and the next step. Connecting a server's sign-in provider shows one "Sign in to <name>" button. Apps that do not render MCP Apps get the same text and structured results as before.
- 19c5d08: Opening your organization's MCP gateway URL in a browser now shows a landing page instead of a blank "404 Not Found". Members see the server URL and steps to add the gateway to Claude Code, Claude, Codex, Cursor, VS Code, opencode, ChatGPT and other MCP clients. If you're not signed in, Speakeasy asks you to sign in and then brings you back to the page. People outside the organization still see "Not found". If the gateway isn't available, members see a message asking them to contact an organization admin.
- 6c43142: Platform MCP can now use your own MCP servers without a second connection. `list_my_servers`, `search_my_tools`, `describe_tools` and `execute_tool` reach the servers your organization gateway gives you, as you and with your own upstream sign-ins. `search_my_tools` finds the right tool across all of them in one call, and each connection's instructions name your servers so agents know to use them. They are behind the `platform-mcp-gateway-proxy` flag. For these tools the organization gateway counts as on unless an administrator turned it off.
- 8e07ca2: Platform MCP no longer treats putting an MCP server into a plugin as a required setup step. Once a server is ready, the person who added it can use it straight away from the same connection, or get install steps for another app. Sharing it with other people through a plugin is offered as an optional last step. `get_my_install_instructions` now also accepts the `registration_id` returned when the server was added.
- 1b32565: Add a skill links management API: `skills.link`, `skills.unlink` and `skills.listLinks` choose which skills an MCP server, a gateway or the organization gateway serves over MCP. Linking is idempotent per skill and target, a repeat only changes the version pin, unlinking a link that is already gone is a no-op, and each change is audit-logged. Writes need skill read plus MCP write on the server (project-level MCP write for gateways, project write for the organization gateway), listing only shows links to servers the caller can read, and all three methods are refused unless serving skills over MCP is switched on for the organization. The Platform MCP gains `link_skill_to_mcp` and `unlink_skill_from_mcp`, and `list_skill_distributions` now reports the MCP surfaces that serve each skill under `served_by`. The dashboard audit log describes the new link, link update and unlink events.

### Patch Changes

- dff51af: Connecting to an MCP server whose only credential is a static credential an administrator added records that credential as the connection's choice, so organizations that enforce upstream auth accept the connection instead of asking to reconnect. The auth client backfill maps existing unmapped choices the same way.
- b8bd297: Agents running on an API key no longer stay stuck on their old gateway after an edit: servers added in Edit now reach the keys they run with, as they already did for workload identity agents. The new `keys.extendAgentKeys` endpoint adds `mcp:connect` grants to the caller's own live keys for an agent. Each key's new policy is checked like issuance, against the agent's, its owner's and the caller's permissions, and the change is recorded in the audit log.
- e73b34e: A new agent identity can now send hook events from the observability plugin. When its creator holds `org:hooks_ingest`, the agent is created with that grant limited to its project, and its first key requests it. The agent install script no longer says `project:read` is needed to send hooks.
- dc829f4: The agent install script's hooks self-test no longer leaves an empty "New Chat" session and a tool call under every new agent. The hooks API still checks the key and its permission to send hooks, then answers the test without recording it.
- 6f848f3: An agent's one-line setup command can now be run more than once until its code expires, 15 minutes after it was generated. Before, the first fetch spent the code, so reading the script first or retrying a failed install needed a new command. The setup wizard and the agent key page now say the code expires in 15 minutes instead of calling it single-use.
- 9cda52f: An agent API key calling an MCP server's own endpoint gets the same credential checks as through its agent gateway: a key without a credential choice for the server is refused when the agent is blocked from the credential or connection, or lacks permission to use it.
- d9b16fc: An agent's MCP connections now show every way it signs in, not only MCP sign-ins that chose the agent. A used API key shows with when it was last used, and a workload that signs in as the agent through federation shows with its subject. `agents.listSessions` now also returns sessions of workloads assigned to the agent, marked with `subject_kind` and `workload_subject`. Key and workload rows link to the agent's credentials, where they are managed.
- 407c9bf: An agent's tool calls through its gateway now show how Speakeasy signed in to the upstream server: "your connection", a teammate's connection, or a shared credential. A call served by a shared credential no longer reads as made on behalf of whoever issued the agent's key. Calls recorded earlier keep their previous wording.
- a2a2358: Where typed upstream authentication is enforced, a server added to a gateway after someone connected works for them without reconnecting when nothing is left to choose: it needs no upstream authentication, or it offers exactly one credential they may use that is ready, such as a shared credential or their already-connected account. The choice is recorded once. A new server with several ready credentials, or one needing a connection, asks them to reconnect and choose; a server present when they connected is not treated as new.
- 5edca0a: Adds the table that will hold upstream credential choices for headless callers: standard OAuth clients and workload subjects that cannot pick a credential in a browser. Nothing reads or writes it yet.
- fc32838: Signing in to the Platform MCP no longer asks you to pick an organization a second time. When you already chose an organization while signing in, or you belong to only one, Speakeasy skips the organization picker and goes straight to the consent page. If you belong to more than one organization, the consent page has a "Change organization" link that reopens the picker with your current choice selected.
- bd19270: Okta connections now request only the okta.apps.read scope. Speakeasy no longer asks for okta.users.read or okta.groups.read, which it did not use beyond verifying the connection.
- 726b374: Hosted MCP servers now serve linked skills to the dashboard playground. A chat session minted from a signed-in dashboard session counts as that user, so the playground sees the same skills as the user. Chat sessions minted from an API key or for an embedded user still get no skills.
- ccbe9b3: An agent key issued with "All servers" now reaches MCP servers added after the key was issued, instead of only the servers that existed at the time. The key stores the project wildcard together with any server its owner is blocked from, and that server stays hidden. Delegable grant discovery accepts `carry_exclusions` to return those exclusions beside the wildcard.
- 0636b2a: The Platform MCP now asks the user to confirm the exact project, server and plugin before it takes an MCP server out of a plugin.
- f7cda1b: A gateway's sign-in status now reports a server that needs a credential, such as a static credential, as not signed in when the caller holds none, instead of saying no sign-in is needed.
- 0787f09: Whether an MCP server's upstream needs sign-in now follows from its credentials: it does while at least one credential is turned on, and it does not once every credential is turned off or removed. The server's upstream credentials settings show this status instead of a "Needs credentials / Needs none" choice, and they flag setup as incomplete when the upstream asks for sign-in but no credential is turned on. Credentials can always be added. The `setMcpServerUpstreamAuthRequirement` endpoint is deprecated and no longer changes anything.
- af96dc6: The Platform MCP tools that add an MCP server to a plugin, or take it back out, now take the server's ID. They act on that server rather than the one setup last selected, check its readiness when called, and name it in results and refusals.
- 08e1f74: Slack trigger webhooks now treat the URL verification handshake as a challenge-only response. A request that skips signature verification as a handshake is never ingested as an event, and the handshake is only recognized on `application/json` requests. Slack webhook requests whose `Content-Type` is neither `application/json` nor `application/x-www-form-urlencoded` are rejected.
- d38b4cb: Internal: adds the nullable `plugins.auto_sync_enabled` column, which will let an admin pause automatic syncing for a single plugin so its changes wait until someone syncs the marketplace by hand. Nothing reads it in this release. `NULL` means the plugin's changes sync automatically, which is how every plugin behaves today. The follow-up wires the setting into the publish paths and the dashboard.
- accef8a: Each plugin now has a "Sync changes automatically" switch, on by default, in the Create Plugin dialog and in the plugin's Settings tab. While it is off, changes to that plugin wait: the marketplace keeps the version last published until someone clicks Sync changes, which publishes them along with everything else. Other plugins keep syncing automatically. A plugin created with the switch off stays out of the marketplace until its first Sync changes. Auto sync can only be turned off once the plugin's changes have been synced, and the plugin's slug can't change while it is off. Turning it back on publishes the waiting changes. The marketplace card names the plugins whose auto sync is off, and edit messages say whether a change syncs on its own. "Needs syncing" is now per plugin: a change waiting on a plugin whose auto sync is off marks only that plugin, and the marketplace card no longer says such changes sync automatically.
  
  Plugin assignment changes that add or remove servers delivered through a role now republish the marketplace automatically, like every other plugin change.
  
  The Platform MCP reports each plugin's auto sync and whether its changes are waiting for a manual sync, can create a plugin with auto sync off, and can turn auto sync on or off with the same safeguards as the dashboard. Republishing from the Platform MCP is now the same as Sync changes: it also publishes the changes waiting on plugins whose auto sync is off.
- 99955af: Keep agent gateway member requests bound to their selected or attached upstream credentials, and reject unavailable or unauthorized connections instead of sending anonymous requests.
- f6ad3cd: Gateway tool discovery now serves the members that answer. Direct `tools/list` returns the whole tool inventory in one response instead of 100-tool pages, so a member whose tools change between pages can no longer invalidate a listing partway through. A member that is rate limited, briefly unreachable, or returns a server error is retried within the listing's three seconds, honoring `Retry-After`, and a member that still cannot be listed is left out so the other members' tools are returned. Each member a failure left out of a Direct listing is recorded as a gateway discovery log row. Code Mode `tools.search` and `tools.describe` retry the same transient failures, and search keeps reporting a member that still fails under `failed_members`. Members the caller cannot see or has not connected are still omitted without a record. The consent screen's tool inventory uses the same three-second budget and retries, so a member slower than that shows as unavailable there.
- 0370dea: The upstream OAuth migration status no longer reports a gateway member as needing a client when its explicit configuration already settles it: exactly one of the gateway's clients is associated with the server, and every other client with grants for its upstream was detached from it. This covers servers that share one authorization server and were each moved to a dedicated client. Members with several associated clients, or with grants for a client never associated with them, still need configuration.
- 76dce10: The MCP gateway now explains that a member's "unknown" status means not checked rather than broken, and points agents to `connection_status` to check sign-in.
- 9105f4f: GitHub Actions can be offered as a workload platform to an organization before it is offered to everyone, through the `workload-platform-github-actions` feature flag. Where the flag is on, the platform catalog lists GitHub Actions as enabled, so the agent wizard, Command K and preselected setup links offer its guided setup. Everywhere else, and whenever the flag cannot be evaluated, it stays under Coming soon.
- 8b0b066: Platform MCP result cards now show an MCP server's logo instead of its first letter. When Platform MCP adds a server, Speakeasy fetches its logo the same way the dashboard does. Cards inline the stored logo as a data image only when it is a PNG, JPEG, GIF or WebP of 64 KiB or less.
- b901d43: Serve the hooks@0.3.41 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- b901d43: Serve the hooks@0.3.42 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- d5982e2: MCP server settings show one upstream identity surface. Organizations with upstream auth enforcement see the credential list under Identity, and the legacy Identity panel is hidden. Other organizations see only the legacy Identity panel. Product features report `upstream_auth_enforced`.
- c609d5a: The agent install script asks to store `SPEAKEASY_AGENT_KEY` only when it configured Claude Code or Codex, which read the key from the environment. An OpenClaw-only install keeps the key in its own config, so the script no longer prints that note.
- 558efd0: Kit assistants on managed GKE respond again: the server now finds a Kit sandbox's pod through its assigned Sandbox when the cluster's sandbox controller does not label pods with their claim, instead of waiting until the turn times out and retrying on a fresh runtime.
- f13453e: Kit assistants on managed GKE start again: their sandbox containers now request enough memory to pass the cluster's sandbox admission policy, and a Kit resource budget that would be rejected now fails at startup instead of at first use.
- 8109ca4: Keep Speakeasy authentication-client choices synchronized during OAuth client setup, credential-header configuration, and Enterprise Managed Authorization preparation without rerunning a migration. Publish bindings and typed associations atomically, preserve administrator detaches and disabled clients, and never grant access automatically.
  
  Use a consistent lock order across configuration writers so concurrent setup preserves completed provider registrations and administrator decisions. Keep Enterprise Managed Authorization resource identifiers exact, so URLs that differ by a trailing slash do not share authentication choices.
- b23d304: Capture the user prompt of OpenClaw turns that run on OpenClaw's Codex app-server harness. That harness fires no `before_agent_run`, so the OpenClaw observability plugin now also forwards `llm_input`, and `speakeasy-hooks` reports the prompt from it once per run when `before_agent_run` did not. Prompt policies cannot block these turns, because OpenClaw fires no blocking hook on that harness.
- d1f26e6: The OpenClaw observability plugin starts its hooks process on the first hook instead of when OpenClaw loads it, so `openclaw plugins install` and other CLI commands no longer hang after installing it. The agent install command asks for a Gateway restart only when OpenClaw did not load the plugin itself.
- 3a391f0: An organization admin can now link or remove an organization-owned Remote Identity Provider client on an MCP server whose user session issuer is organization-level, from the server's own User Identity settings. Before, Save always failed there and pointed to organization settings that could not make the change either. People without organization admin still get the refusal, now as a permission error. After such a change, MCP servers in every project sharing the user session issuer pick up the new provider, not just servers in the project where it was saved.
- 2058bcf: Turning on the Organization Gateway now asks for one confirmation that recommends reviewing MCP assignments, instead of requiring the full assignment review to load first. Organization admins can now always read a server's access rules, so the assignment review no longer fails for admins who are blocked from a server. The gateway page's endpoint box now follows dark mode.
- f58559a: The Organization Gateway page has a new **Activity** tab. It shows calls dispatched through the gateway across every project in the organization: call and error totals, calls over time, the discovery steps agents took, and calls by server. It is also listed in Command K as **Organization Gateway Activity**, and Platform MCP can read the same summary with `get_organization_gateway_activity`.
- 4420e6c: Platform MCP's skill version listings now include `served_digest`, the `sha256:<hex>` digest agents see when they load that version over a hosted MCP server, so an agent can match a load in its logs to the exact version. Invalid versions, which are never served, omit it.
- 023d55f: Speakeasy can now create short-lived, one-read handoff links for a user's captured coding sessions through an explicitly confirmed Platform MCP workflow.
- 7f9814c: Platform MCP marks `link_skill_to_mcp` as destructive, since re-linking can change or clear the version a target serves, and finds a link target by id in any letter case.
- b527d3d: Skills and skill distributions now report `last_loaded_over_mcp_at`, the last time an agent loaded the skill over a Speakeasy-hosted MCP server. Skill list and get return it, so a skill with no plugin distribution still reports its loads. The Platform MCP `list_skills`, `get_skill` and `list_skill_distributions` tools return the same value.
- 4420e6c: Hosted MCP servers can now serve the skills linked to them over the MCP Skills extension, behind the `skills-over-mcp` flag. Connected agents can list, verify and load them with `skills/list`, `skills/get` and `skill://` reads, and each load is recorded as an activation.
- 0068ce1: Skills loaded over a hosted MCP server, behind the `skills-over-mcp` flag, now show on the Logs and MCP & Tools pages as the skill, next to skills reported by hooks, with the server they were served through and the version served.
- 4420e6c: The Platform MCP, both the endpoint administrators connect to through the Platform plugin and the toolset managed assistants call, now serves its reviewed Platform MCP skills over the MCP Skills extension, behind the `skills-over-mcp` flag.
- 1e52362: Reads and writes of the legacy toolset `/mcp/<slug>` alias now go through one dedicated package, and generated database code no longer includes the retired toolset MCP hosting columns. Behavior is unchanged.
- d778c7f: Changing upstream identity through the older organization-level provider pages now keeps a server's upstream credentials in step: removing a client from a server, removing a client from the organization, and deleting a platform client all retire the credentials those servers offered through it, in the same save. Servers created by the external-MCP migration or by Platform MCP catalog registration also record the credentials they were configured with straight away, rather than showing none until a later pass. Organizations that configure upstream identity under Identity are sent there from the provider page instead of being offered the older per-server control.

## 2.29.0

### Minor Changes

- 8b2d0e2: Staff can store an Adoption Dashboard Link on an organization's overview in the admin dashboard. The link must be https, is cleared by saving an empty value, and is returned by the organization record and the staff Admin MCP organization summary.
- 9dd6775: The Platform MCP can now serve a small discovery surface to hosts with tight tool budgets, such as Codex Agent Plugins. Callers in the treatment see `search_platform_tools`, `describe_platform_tool` and `call_platform_tool`, plus `execute` (Code Mode) when the organization has Code Mode. Every Platform tool stays reachable through them with its usual authorization, confirmation and audit rules. A PostHog multivariate flag picks the surface per harness; callers outside it keep the full catalogue.
- 4ac5c1a: "All servers" in the new agent identity flow, and when editing an agent's servers, no longer ends in "requested agent access exceeds your permissions". The option is offered only when you, and the agent's owner, can reach every server in the agent's project. Otherwise it stays off and says why, and you choose the servers one by one. A server you can see but cannot connect to is marked the same way, and "Select shown" leaves it out. The new `agents.checkPolicyGrants` endpoint answers whether policy grants could be written, using the same rule as `agents.create` and `agents.createPolicyGrant`, and writes nothing.
- 4559629: The device agent can now show which MCP servers a person still needs to sign in to. `agent.getMyConnections` reports the enrolled user's sign-in state for each MCP server in their plugins, with a link that signs in to it in the browser (or, when the user lacks access, a link to request it), and each server listed by `agent.getPlugins` now carries a stable `id` shared across plugins.
- 555b83e: Organization admins can decide who may use each auth client: Use grants permission to use the client and Blocked takes it away, on every server that offers the client. Rules on personal clients never let anyone use another person's connection. Admins can also replace an existing API key's own policy with `keys.updatePolicy`, and a key's policy can only name auth clients and projects in its own organization. Both changes are recorded in the audit log.
- 6b409a8: Organization admins can list the auth clients Speakeasy uses to reach upstream MCP servers, see which servers offer each one, rename, enable or disable a client, and stop a server offering it. Each server now states whether its upstream needs authentication, so a server that needs it but offers no enabled client reads as incomplete setup rather than as needing none. Stored header values are never returned, and every change is recorded in the audit log.
- 1778326: The Platform MCP `get_mcp_connection_settings` tool now reports whether an MCP server's upstream needs authentication and which auth clients it offers, and `get_mcp_access` reports whether each role may use each shared credential the server offers. Staff server-health inspection lists a server's auth clients and its upstream authentication state, without names or header values.
- c1a55fb: People can block one agent from their own upstream connection without managing the agent, and agent managers can add auth client restrictions to an agent's policy. Only the person who set a connection block can remove it.
- 276e173: GKE is now a workload identity option when creating an agent. The setup trusts one cluster by its project, location and name, admits one namespace and service account on it, and gives the pod manifest and token exchange the workload needs, with no secret stored in the cluster.
- cbea82c: A legacy hosted toolset's `/mcp/<slug>` alias now follows the endpoint that holds it: renaming that endpoint moves the alias, and deleting it moves the alias to the server's platform endpoint, else its oldest one. A hosted server's slug no longer follows its endpoint, so look a hosted server up by its endpoint slug, not its server slug, after an address change. Visibility and the session issuer are no longer copied onto the toolset. Name and tool variations stay toolset settings: `mcpServers.update` still writes them to the toolset, and the server mirrors them.
- cbea82c: A hosted MCP server can now have several endpoints. `mcpEndpoints.create` adds one under the hosted address rules, and `mcpEndpoints.delete` removes one; an enabled hosted server cannot lose its last endpoint that can serve, so disable it first. Deleting an endpoint left on a deleted or unverified domain is always allowed.
- 15808f5: Tool usage queries accept `mcp_server_ids` and return `mcp_server_id` on hosted server options, targets and traces. Calls recorded before hosted servers stamped a server id still match. `hosted_toolset_slugs` keeps working and is deprecated.
- 10daa1a: Remote session clients on an organization's authorization server can be duplicated from the Clients list or the client's detail page. The copy keeps the original's settings and, by default, its client ID and secret, or registers a new client with the authorization server when it supports dynamic registration. A client metadata document client gets its own document. The copy opens for editing right away, and MCP servers keep using the original.
- a22772c: Administrators can now correct a remote session client's client ID in place instead of deleting and recreating the client. A corrected ID revokes the sessions obtained through the old one, so users reconnect once. Clients can also be given a display name; a client without one is shown by its client ID.
- 5297c22: People can hide gateway MCP servers they do not use. Hidden servers leave the gateway's tools, list last on the consent page with a Show button, and are readable and settable through the hiddenMcpServers API.
- b3e6186: A project's first enabled approval policy now gives it an approvals server, the MCP server agents call `request_approval` on. Speakeasy creates it at `<org>-<project>-approvals`, adds it to the Default plugin as `speakeasy-approvals` and republishes the plugin, so agents that use the Default plugin can request approval without extra setup. The server has its own sign-in issuer: developers in Claude Code or Codex sign in with their Speakeasy account and request approval as themselves, while agents with a key keep using the key. A held call names this server's URL. The policy editor says where the server went, the server shows as Built-in on the MCP and plugin pages, and policies and gateways cannot include it, because the gateway serves it before any policy runs.
- 4cd0996: Discover advertised OAuth registration and Client ID Metadata Document support during staff catalogue review. Preserve bounded public capability evidence in approved promotions and setup-guide requests, and distinguish unknown authentication evidence from manual setup in catalogue APIs.
  
  Catalog setup badges and filters distinguish automatic, manual, and unknown setup. CIMD-capable entries use the existing automatic OAuth installation flow.
- 05e84c0: Allow staff to explicitly promote remote MCP servers despite health eligibility criteria through the admin dashboard and Admin MCP, recording the override in the audit log. Run automatic eligibility reviews weekly while keeping setup-docs delivery hourly. Exclude matching catalogue URLs from discovery and the default promotion queue and notify staff after rejection, archival, and restoration.
- 55a8f1f: The device agent shares the hidden MCP server preference with the gateway consent page. `agent.getMyConnections` reports each server's `hidden` state, and the new `agent.hideMcpServer` and `agent.unhideMcpServer` set it, so hiding a server in one place hides it in the other.
- e94ce5d: Add Code Mode discovery for MCP gateways. A single execute tool runs ephemeral Python with tool search, schema descriptions and live authorized calls to hosted, remote and tunneled tools. All tools (frozen) and Specific tools reuse the catalogue fixed at consent from a fast cache; All tools (live) refreshes only approved members. Adding a member requires new consent. Settings, consent and Inspect support connection overrides, execution results and nested-call outcomes.
  
  Organization gateway connections can choose Code Mode on the consent page too, searching and calling approved tools across projects the person can reach.
  
  Code Mode is off by default and rolled out per organization: Speakeasy staff enable it from the admin dashboard's organization Features page. New selections also require a configured code runtime.
  
  Assistant runtime discovery skips terminating sandbox pods when selecting a running pod.
- a232676: Add a shared Connections view for project and Organization Gateways, with organization-wide upstream visibility, identity search, server/provider association filters, creation dates, and authorization ordering. Apply filters before cursor pagination and support loading subsequent pages and retrying errors on gateway and provider-client session lists. Expose upstream authorization deadlines separately from access-token and refresh-token expiry.
  
  Add administrator session inspection through Platform MCP and Command K navigation to gateway connections and client registrations. Refresh relative date filters and include entire selected calendar days.
- 85067d5: Choose All tools (live), All tools (frozen), or Specific tools when approving a gateway connection. Frozen and Specific tools stay fixed at consent and are served from a fast cache, so tool access is much faster; live discovery refreshes tools from the approved member servers. Adding a member or connecting a previously unavailable server requires new consent. Calls execute live and re-check access.
  
  The organization gateway offers the same tool picker, across every project the person can reach.
- 34b8d5b: Hosted MCP servers are managed on the MCP server page: Tools, Resources and Prompts tabs, per-tool Team Access, and hosted Settings sections (tool selection mode, environment variables, server instructions, export). Old toolset page links redirect to the matching tab of the hosting server's page. MCP server reads name a toolset's hosting server in the toolset summary.
- 20eabcd: Hosted MCP servers now write their own hosting state, and the toolset's hosting fields mirror it. This is an API change: `toolsets.update` rejects `mcp_enabled`, `mcp_slug`, `mcp_is_public`, `network_access_mode` and `custom_domain_id` with a bad request error, `toolsets.checkMCPSlugAvailability` is removed, and `toolsets.setUserSessionIssuer` is deprecated: it now writes the session issuer through the hosted MCP server, answers with `Deprecation` and `Sunset` headers, refuses to unlink an issuer that identity-chaining bindings depend on (409), and will be removed on 2026-11-25. Use `mcpServers.update` for visibility, network access and the session issuer, and `mcpEndpoints.update` to change a hosted server's address. To detach a session issuer from a hosted server, set `clear_user_session_issuer` on `mcpServers.update`. A hosted server keeps a single address: `mcpEndpoints.create` adds one only to a hosted server that has none, for example after its custom domain was deleted, and a hosted server without an address cannot be enabled. New toolsets get their MCP server and a platform endpoint at creation.
- 20eabcd: `mcpServers.update` accepts `clear_user_session_issuer` to detach a server's user session issuer, for hosted, remote, tunneled and unproxied servers, whether the issuer belongs to the project or the organization. It cannot be combined with `user_session_issuer_id`, and is refused while identity-chaining bindings in the project depend on the issuer. Saving a remote or tunneled server without an issuer mints one only when the request switches it onto a new remote or tunneled backend, from another remote backend or from a toolset or unproxied one; saving it on the same backend keeps it without an issuer.
- d586069: The Platform MCP setup-guide search tool is now `search_speakeasy_docs` (was `search_gram_docs`), and setup guide resources use `speakeasy://platform-mcp/setup/...` URIs instead of `gram://`. Hosts that see only the Platform MCP discovery tools are now told to answer how-to and setup questions with `search_speakeasy_docs` and cite the pages it returns.
- bf9c972: Plugin assignments now carry an install mode for the device agent: `required` (installed, can't be turned off), `default` (installed, can be turned off) or `available` (off until the user turns it on). `setPluginAssignments` accepts `install_modes` per principal URN and keeps a principal's current mode when it is omitted. `agent.getPlugins` returns each plugin's `install_mode`, resolving overlapping assignments to the strictest mode, plus its display `name` and `description`. The observability plugin is always `required`.
- 640af79: Explore has a `risk_findings` dataset, so widgets and dashboards can count what the risk policies caught: by category, rule, detector, severity, policy, agent, team and person. It answers counts only, never individual findings, and leaves out the matched values and the chats they came from. Like the rest of the risk surfaces it is for organization administrators: describe lists it to them alone, queries, value lists and widget saves refuse anyone else, and a shared widget over it tells other viewers it is for org admins instead of reading as broken. A Speakeasy-built "Security & risk" dashboard shows findings, high and critical findings, people affected, findings over time by category, top rules, and findings by agent, person and policy. The Platform MCP analytics tools follow the same rules.
- 1ca6078: Add `risk.listApprovals`, `risk.getApproval` and `risk.decideApproval` for tool approval requests. Org admins see every request; other members see the requests they can approve and their own. Only a listed approver, signed in to the dashboard, may decide, and never the person who made the call. Requests and decisions are recorded in the audit log, and creating approval policies is gated behind the `risk-tool-approvals` flag.
- 0442db1: Query Signal Intelligence through the shared analytics API and Platform tools with explicit matching rules, arbitrary attribute breakdowns, complete time series, and inspectable measurement definitions.
- 68a05bc: Find signal patterns across conversations with exact session breadth, top-session concentration, separate message/session co-occurrence denominators, and qualified previous-window comparisons. Dashboard and Platform MCP share the same measurements and permission-checked supporting references.
- 1e93dfa: Send tool approval requests to approvers as Slack DMs. Each approver on the policy, with roles expanded to people, gets a message from the Speakeasy app with the tool, the agent's reason, each redacted argument as its own field and Approve once and Deny buttons. A click goes through the same approver check as the dashboard, and every DM shows the outcome once the request is decided or expires. New Slack installs ask for `chat:write`; workspaces installed before it report it under `missing_scopes`, and the Slack workspaces page asks admins to reinstall. Approvers can always decide in Speakeasy. `mise run zero:slack` connects a Slack test app to the local organization. Behind the `risk-tool-approvals` flag.
- 5191698: Tool logs now show who an agent acted for. An agent call made on a person's behalf reads "agent ↳ on behalf of <person>", and filtering by that person includes the agent calls made for them. The new `agent_ids` filter narrows those to one agent. Calls recorded before this change show the agent alone.

### Patch Changes

- 4ee1ad2: Browse and search the enabled staff Admin MCP tools on the setup page before connecting a client, with descriptions and access labels for reads, approval flows, and direct writes.
- f2793e3: The admin server now reads the upstream client selector write flag from PostHog, the same way the API server and worker do. Before this, admin actions that write upstream client selectors were always refused.
- ae42165: Platform MCP install instructions, member connection status, the plugin device agent link, and the organization gateway URL now use the organization's stored default platform host, which is the host the dashboard shows. Without a stored host, they follow the platform host the request arrived on, so the device agent link now also follows that host instead of always using the configured dashboard URL. Requests through a custom domain or private network keep the configured URLs.
- f8ff593: Generated plugins now use the organization's stored default platform host, the host the dashboard shows, for MCP server and gateway addresses, the observability plugin's server URL, and the Codex telemetry endpoint. Organizations without a stored platform host keep the configured server URL, and custom-domain and private-network addresses are unchanged.
- 6767be8: An agent using a personal upstream connection a user attached to it is now checked against that connection's owner when upstream auth is enforced, and the authorization shadow records the check instead of skipping it. The owner comes from the same exact, tenant- and sign-in-scoped attachment that serves the token, so a revoked, deleted, reconnected or out-of-scope attachment still names nobody and is refused. Ownership only narrows the agent's grants: a connection attached by anyone other than the user the agent represents is still refused, and the token served must come from the connection the check was decided for.
- 1085b08: Agent identities can use personal OAuth connections assigned by their owner or another authorized editor. Editors can attach only their own connections, remove another member's assignment, and explicitly replace it with their own. MCP client authorization alone does not grant permission to change connections.
  
  Servers appear in one list ordered by recent tool activity, with shared access labeled separately. Assigned connections show whose account is used. All servers preserves valid assignments and names servers without an available connection. Expired assignments are flagged in the agents list and overview and can be refreshed by their account holder. Agent gateways resolve each server's assigned connection when executing tools.
- 08b63be: An agent's owner can now see the sessions their agent produced. Without `chat:read`, Agent Sessions lists your own sessions plus those of agents you own, and you can open them, but deleting one still needs `chat:write`. `chat.list` accepts an `agent_id` filter. The agent page's Overview and Sessions tabs list the agent's recent sessions and link to Agent Sessions filtered to that agent. The list of clients signed in as the agent is now labelled MCP connections.
- 62405e3: Advertise authenticated AHP subscription defaults through hooks/configuration. User messages and tool requests use interceptors with a ten-second timeout and the organization's current fail-open or fail-closed setting. Session, turn-end, model response, and tool result events use observers. Both modes request body content.
- 17bd3bf: Include authenticated attachment upload defaults in AHP configuration discovery. Advertise the validated request-origin upload URL, a ten-second timeout, and a 1 MiB limit without exposing credentials. Discovery clients must authorize the upload destination before forwarding their configured transport headers.
  
  Preserve configured server URL path prefixes for uploads. Report unavailable staged attachment evidence as a backend error so fail-closed clients cannot mistake a partial or empty scan for success.
- 5c7b1ba: Adds a table recording the default auth permission grants the backfill provisions, so a rerun never restores what an admin removed and a rollback removes exactly what was provisioned.
- 0908c44: Organizations can now be granted the default auth permissions the mandatory auth client check needs: everyone's and each agent's use of their own personal connections, shared clients for whoever can connect to a server using them, and a policy for each legacy API key that has none. An offline backfill grants them for every organization and records each grant it writes, so a rerun never restores one an admin removed; the upstream OAuth migration grants them for the clients it records, and new organizations start with the personal default. Role permission counts no longer include these provisioned permissions.
- 1e6f4ec: Agent keys, agent sessions and workload sessions whose stored policy predates version 5 are read at admission with an auth client ceiling over every client in the project of each server they can connect to (the whole organization when that access names no project), still bounded by the agent's, owner's and authorizer's live permissions. Nothing changes for requests today; the mandatory authorization shadow now evaluates these credentials as the upcoming auth client check will, and labels them `legacy_auth_ceiling`. Nothing is re-issued.
- bfdbb69: Adds a table recording which agents a person has blocked from their own upstream connection, so they can later remove only the blocks they wrote.
- c1a55fb: The default auth permission backfill now gives each attached agent permission to keep using its owner's connection, and lists attachments it cannot carry over so their owners can reconnect or configure the agent.
- c1a55fb: Auth client grants can name an upstream OAuth client with `upstream_client`, so one restriction covers a person's connection across every auth client that shares it.
- c1a55fb: New sign-ins, ID-JAG exchanges, workload grants and dashboard-minted sessions now record which typed auth client serves each MCP server they reach, alongside the upstream OAuth client they already record, so credentials issued after the upstream OAuth migration stay covered without another run. Choices several auth clients could serve are still recorded without one and reported by the migration. How requests authenticate upstream does not change.
- 1f6f513: Adds tables recording, per assistant, trigger and execution context, the versioned set of upstream auth client choices its turns use.
- c7d8212: Assistant turns now bind a versioned execution-selection profile that records, for each MCP server the assistant reaches, which typed auth client its turns use, kept separately for turns run for an identified user and turns run as the trigger's workload. A server several clients could serve, or only a personal connection could serve on a turn with no user, is reported instead of guessed. The upstream OAuth migration records profiles for every assistant trigger and reports what still needs configuring. How turns authenticate upstream does not change yet.
- 2ec5a32: Staff can now turn on upstream auth enforcement per organization from the upstream OAuth migration page, and only once its auth clients, credential choices and assistant profiles are recorded. Under enforcement each request is served with the auth client its credential chose, assistant turns with the one their profile names, and using that client requires permission; a credential with no usable choice is asked to reconnect rather than served with another client. Valid credentials from another organization are refused on an organization's public servers instead of being served anonymously. Turning enforcement off returns the organization to the previous behavior within a minute.
- c1a55fb: The upstream OAuth migration now names, on every live credential's choice for a server, the one typed auth client that serves it, and reports coverage by credential class (interactive, ID-JAG, dashboard-minted, workload and agent sessions). A choice that several auth clients could serve is listed for an administrator to resolve instead of being guessed, and choices whose client is gone or no longer fits the server are listed as needing a reconnect.
- 1ef0e61: Adds the `upstream_auth_enforced` organization feature, which records upstream auth client enforcement. The generic product feature toggle refuses it.
- 0f26b39: Responses from external MCP servers are now size-limited during connection, tool discovery, and tool calls. Each JSON response body, error body, or single server-sent event may be at most 16 MiB; a larger one fails the request with a "response body exceeds the configured read limit" error instead of being buffered in full. Long-lived event streams keep working, since the limit applies to each event rather than to the whole stream.
- a287d4e: Speakeasy OAuth authorization and browser sign-in errors now return HTTP 400 instead of 401, with their existing descriptions. Invalid client metadata at MCP authorization endpoints returns `invalid_client`. Token and revocation client authentication failures return 401 with a matching challenge when authentication was attempted through the Authorization header, and 400 otherwise. Token and revocation requests with duplicate credentials or multiple authentication methods return 400 `invalid_request` before authentication. Dependency outages during authorization authority checks, consent state lookup, client lookup, token revocation, and identity-provider code exchange return HTTP 503 instead of client errors.
- 2942096: Speakeasy MCP, Platform MCP, and Admin MCP now show pre-authentication authorization errors on an HTTP 400 page with an explicit return link for remote and custom-scheme callbacks. Automatic error redirects remain available for registered HTTP and HTTPS callbacks on `127.0.0.1`, `::1`, and `localhost`. The page names the MCP client and server, explains the error and the next step in plain language, and keeps the error code, description, and a support reference under a collapsible technical details section with a copy button. Consent-denial and post-authentication redirects are unchanged.
- b68ecc3: OAuth token endpoints now distinguish infrastructure failures from invalid clients and expired or revoked grants, so clients can retain their registration and recover appropriately. MCP token and revocation failures use OAuth JSON responses with cache-prevention headers, and missing grant types return `invalid_request`.
- 63a0b5d: Tool calls made by a federated platform, such as a GKE workload, a GitHub Actions workflow or a Claude Tag channel, now count toward the agent it signs in as, so the agent's page shows them. The workload that made each call is still recorded with it.
- ea8df7e: Relayed MCP requests still waiting on a remote MCP server 45 seconds into a shutdown are now answered with a JSON-RPC error (`-32603`, `data.reason` `server_shutdown`) instead of being cut off, and the remote MCP server is sent a best-effort `notifications/cancelled` on protocol revisions before 2026-07-28. During shutdown a relayed response stream also ends as soon as its response has been relayed. Response streams that go idle or fail before their response is relayed now answer the client with an SSE JSON-RPC error event rather than an error the client could not read, and tool calls interrupted by shutdown are logged with status 503 rather than 502.
- df2e979: Ends relayed MCP listen streams as soon as a server starts shutting down, so clients reconnect to a replica that is still serving instead of holding shutdown open for the full drain window. Standalone GET streams close with an SSE retry field and 2026-07-28 `subscriptions/listen` streams close with their completion result. Requests still running at the shutdown deadline are now cancelled and their connections closed right away, and relayed streams record why they ended, whether their response had been relayed, and whether they were resumable.
- 593b110: Updating a hosted MCP server's address through the endpoint API now accepts an `mcp:write` grant scoped to that server, as the toolset API did, instead of requiring project-wide `mcp:write`.
- cbea82c: The MCP address availability check takes an optional `mcp_server_id`, so a server adding its own older address in Settings no longer sees it as already taken.
- cbea82c: Platform MCP connection settings for a hosted server report `legacy_platform_slug`, the older Speakeasy address its custom-domain alias still serves.
- cbea82c: A Speakeasy-hosted MCP address that still serves an older custom-domain address is reserved, so another project can no longer take it. Hosted MCP servers report that address as `legacy_platform_slug`.
- b4eca3b: Trace summaries now carry the MCP server id each trace was served by, so observability can filter hosted MCP servers by server id.
- 82716a0: `mcp_metadata.mcp_server_id` is now a NOT NULL column instead of a nullable column with a CHECK constraint.
- ceb2d8f: Plugin servers are always backed by an MCP server or a gateway now, so the `unresolved` plugin server backend is gone from `get_plugin` and the plugin page shows gateway members as "Gateway" instead of "Toolset missing".
- 15cfb8f: A hosted MCP server whose custom domain never went live, or was deleted, can now move its endpoint to the platform domain through `mcpEndpoints.update`. The endpoint keeps its id, and the move applies the platform slug rules and availability check. A server on a live custom domain, or on one that health checks disabled and that can be reverified, still cannot leave it.
- 22a8eb1: Re-registering a remote session client that stores no scope now registers the scope its logins request, so providers that only grant registered scopes keep accepting those logins.
- e532172: Show readable error pages for MCP authorization, consent, Platform MCP sign-in, and staff approval failures. Pages explain expired links and organization policy blocks, include copyable technical details, and omit return links when no validated callback is available. Machine endpoints retain their existing error responses.
- 0bc2702: Show actionable error pages for expired sign-in and setup callbacks. Link setup failures directly back to organization setup, dashboard connection failures back to the dashboard, and assistant failures back to the conversation or assistant. Return canceled sign-ins to consent or login, and explain how to restart failed assistant connections.
- 62cc5be: Legacy MCP slug URLs (serving, OAuth metadata, OAuth endpoints, and install pages) now return not found for MCP servers in deleted projects, and in-flight gateway sign-ins stop when their project is deleted.
- dc16595: Okta connections accept org URLs on okta-gov.com (Okta for Government High) and trexcloud.com (the orgs Okta uses to review integration submissions).
- c662c74: Add storage for the MCP servers each person hides.
- 323ef48: Batch risk analysis only publishes scan requests, so the analysis handlers scan and meter each message once.
- 29bbebe: Chat risk counts, filters and highlights, Platform MCP chat listings and session recall masking always read risk findings from ClickHouse.
- d905833: A tool call held for approval on a proxied MCP server now comes back as a tool result marked `isError`, with the request token and the steps to request approval, the same shape hosted servers return. It used to come back as a JSON-RPC error, which agents treat as a failure rather than instructions to follow.
- 95b11df: Assistants now connect to hosted MCP servers at the server's own endpoint, including its custom domain, instead of the legacy toolset address on the platform host.
- aee9894: Keep agent connections working when their assigned upstream session is reauthenticated. Assignments follow current credentials on the same session row; deleted or revoked sessions still require explicit reassignment.
- dba7b6a: Validate catalogue promotion titles and descriptions against the 100-character catalogue limit. Show field-specific guidance without discarding reviewed input, and return actionable length errors through the admin API and Admin MCP.
- de5038b: Code Mode runs that fail now return the output the program printed before the failure, so `print` can be used to debug a traceback, a CPU, memory, result or callback limit, or the wall deadline. Output keeps the same 16 KiB limit and sets `output_truncated` when cut.
- c28eb88: The consent page's Hide control is now an eye-with-strikethrough icon beside Connect that appears when you hover or focus a server row (always on touch screens), with a tooltip explaining that hiding stops your agent from trying to access the server.
- 06d8d61: Publishing plugins is much faster. A publish now downloads only the marketplace files it carries over unchanged, and downloads them in parallel, instead of reading the whole repository one file at a time.
- 39b2d86: The hooks bootstrap now unpacks the hooks binary with `node` when a machine has none of `unzip`, `busybox`, `python3` or `bsdtar`, such as a slim container image built to run a Node app. On those machines the hooks binary used to fail to install, and plugins that fail closed blocked every agent tool call.
- ed1e146: The hooks bootstrap now unpacks the hooks binary with `python3`, or failing that `bsdtar`, when a machine has neither `unzip` nor `busybox`, such as the official OpenClaw container image. On those machines the hooks binary used to fail to install, and plugins that fail closed blocked every agent tool call.
- d78a73a: DNO-1412: Agent API keys and headless devices acting for an agent can send hooks to a project with only `org:hooks_ingest` bounded to that project. Hook ingestion no longer also requires `project:read` on the project named in `Gram-Project`, so a hooks-only agent is no longer refused as forbidden. Every other route, and every caller that is not an agent, still requires `project:read` on the selected project.
- 8608197: Keep Codex on the dedicated native plugin packages and remove the Codex overlay from published portable packages to avoid selecting Codex's restricted Agent Plugins tool budget. Preserve Agent Plugins 1.0 packages, Copilot marketplace routes, Cursor configuration, and explicit Agent Plugins ZIP downloads.
- bac96f4: Drop the unused MCP collection tables and the `external_mcp_attachments.organization_mcp_collection_registry_id` column that pointed at them.
- c2f4775: Drop the retired `toolsets.oauth_proxy_server_id` column and the check that kept it exclusive with the external OAuth server link.
- d4ef9a3: The upstream auth client backfill now records an enterprise-managed authorization (EMA) client for a binding made for the organization's gateway sign-in issuer, and offers it on the servers in the binding's project at the binding's resource. Previously such a binding was reported as matching no server, so its client was never recorded. Requests are still chained only through a binding for their own sign-in issuer and project.
- c36e851: Editing an MCP Authentication Provider's session length, sign-in flow, client admission, or trusted identity provider is no longer refused while identity-chaining bindings exist. Deleting the provider, or detaching it from an MCP server, still requires unlinking those bindings first.
- fbe8a8c: A gateway connection approved with "Gateway default" now keeps the discovery mode that was the default at consent until it reconnects, so changing a gateway's default mode (for example to Code Mode) no longer swaps the tools of connected clients mid-session. A tool call for a tool the connection's mode does not serve now says the gateway's tools may have changed and to reconnect, instead of "unknown code mode tool".
- 4be3c1a: MCP gateways are available to every organization: the MCP page lists them and Add a server offers New gateway, without the `gram-gateway-endpoints` rollout flag.
  
  Command K lists gateways by name and opens their overview.
- 6baa296: Platform MCP checks a newly added MCP server's readiness the first time you ask, instead of reporting it as temporarily unavailable until you force a check. `find_mcp` also finds a server by its source URL, even after the server is renamed.
- 9856ae1: Platform MCP `register_remote_mcp` now returns `next_action: connect_sign_in` and `automatic_client_registration` when the server's OAuth client can be set up automatically, so agents offer to connect sign-in in chat instead of only sending the user to the dashboard. The dashboard setup link stays as the fallback.
- 06edc85: Platform MCP `get_my_install_instructions` now returns a ready-to-use path for each client when installing a single MCP server: a one-click Cursor install link plus its `mcp.json` block, the `claude mcp add` command for Claude Code, the `config.toml` block and `codex mcp login` command for Codex, the `opencode.json` block for OpenCode, and a generic JSON config for other clients. No credentials are included; sign-in still happens in the browser.
- e2b938b: Platform MCP `register_catalog_mcp` and `register_remote_mcp` now return `already_registered: true` when the MCP server was already in the project, so agents say it was already there instead of reporting it as newly added.
- 9b9d266: An MCP server added from a URL through the Platform MCP without a display name is now named after the name the server reports for itself, or the URL's host name when it reports none, instead of the full URL. A new server's slug and endpoint address now come from that name, for example `linear` and `<organization>-linear`, with a short random suffix only when that address is already taken. A name given when adding the server still wins, and servers that already exist keep their names and addresses.
- 4828c5f: Platform MCP `search_mcp_catalog` results leave out `tool_count` when the tool count is unknown instead of reporting 0, and describe `auth_setup` in plain words so agents tell users how each server signs in, checking the setup guide when it is unknown.
- 452500c: Platform MCP `get_mcp_readiness` now checks an MCP server again when its last stored check has expired, instead of reporting the expired result as stale. If that check is refused or fails, it still returns the last stored check, marked stale.
- a3da755: Hosts on the Platform MCP discovery surface (Codex, ChatGPT) now see the first-run tools listed directly next to the discovery tools: catalog search, candidate inspection, adding a catalog or remote MCP server, `find_mcp`, readiness, install instructions and docs search. Those steps take one call instead of a search, a describe and a call. Every other tool is still reachable through search.
- c9acf83: Hosted MCP servers now read their enabled, public and session-issuer state from the MCP server instead of the toolset: legacy `/mcp/<slug>` serving and install pages, gateway members, consent, plugins, assistants, access visibility, usage metrics, search indexing, the issuer attach preview and the deployment impact report. Today both copies agree, so nothing changes for users; a hosted server whose MCP server no longer matches its toolset is still not served.
- 20eabcd: A disabled hosted MCP server now reads as public, and comes back public when an assistant re-enables it, only when it carries external OAuth; otherwise it reads and comes back private.
- c7fd1c0: Signing in through a user session issuer no longer fails with a server error when the issuer's session length is stored in days. Days count as 24 hours when minting and refreshing sessions, in the consent screen's session-length choices, and in the issuer details. Months are still refused because they have no fixed length. The seeded partner gateway issuer now stores its 30-day session length in hours.
- f2793e3: Upstream OAuth migration status no longer counts credential choices for deleted MCP servers as live coverage gaps, and reports agent attachment grants that wait for upstream selector writes to be allowed.
- f61a3a6: Dashboard links that the server builds for an MCP server, in device agent plugin listings and in Platform MCP setup and authorization steps, now use the `/mcp/<server>` address. The older `/mcp/x/<server>` links keep redirecting.
- 74650c1: Allow organization members to complete device-agent enrollment without requiring organization read access.
- c76db3f: More than one organization can now connect and verify the same Okta org. A second organization no longer fails verification with "this Okta org is already connected to another organization".
- bf9c972: Platform MCP plugin assignments now cover install modes. `get_plugin` returns each current assignment's `install_mode`, and `set_plugin_assignments` accepts optional `install_modes` keyed by assignment reference, keeping a reference's current mode when it is omitted. The assignment version also covers modes, so a mode-only edit made elsewhere is caught as a conflict.
- 628e396: Agent identity pages now work while a platform admin has the RBAC override turned on. Agent management no longer rejects requests that carry the override. Instead, the override narrows each agent permission check: the check must pass both your real grants and the override. Registered agents remain visible in the roster and Command K, with their available actions refreshed when the override changes. Agent owners keep managing their own agents, and delegating access to an agent is still limited by your real grants.
- 7164f6c: A credential source's typed upstream auth clients, server links and copied credential headers now stay in line as the source and its servers are written, instead of waiting for the next organization-wide backfill run. Adding, rotating or deleting a remote source's header records or updates its client and the copies on the upstream OAuth and EMA clients its servers offer; deleting the source or the server retires them; and a server created in front of a source that already carries headers picks them up as it appears. Tunneled sources get the same treatment through their own deletion and the servers arriving on or leaving them. Since the serving path sends an auth client's copied headers with the upstream request, a deleted header could previously still be sent, and a rotated one sent with its old value, until the next run. Administrator-created clients, administrator detachments and credential choices are left untouched.
- 08f92db: The remote MCP proxy now labels relayed list and `resources/read` results `cacheScope: "private"` whenever Speakeasy's access gate or filters shape them, so a shared cache cannot serve them to another caller. Anonymous callers of public servers still receive the upstream's own cache hints.
- 36ccde6: Add the `require_approval` risk policy action for MCP tool calls. A covered call is held and returns a request token; the agent files the request with `request_approval` on the new Speakeasy Approvals MCP server, waits with the watcher it returns, and retries once an approver approves. Each approval releases exactly one retry of the same call. The dashboard shows approval policies read-only until their editor ships.
- ff6a2b2: Removing an "All" permission from a role now also removes unrestricted grants stored by older versions, which previously stayed in place. The role editor now checks the permissions the server saved and shows an error, keeping Save enabled, instead of reporting "Role saved" when a permission change did not persist.
- a58d9a3: Explore signal activity over minutes through calendar months, break it down by captured attributes, inspect measured definitions, and export the measurement context. Demo data includes linked conversations, intraday patterns, missing labels, and separate manual runs.
- 4a3531f: The server no longer reads the retired OAuth proxy link on toolsets. A hosted MCP server that still carries the link can now change its visibility, it is no longer reported as requiring OAuth unless it has a sign-in provider or an external OAuth server, admin server health no longer reports `oauth_proxy` as its legacy authentication, external MCP migration no longer warns about the link, and deployment evaluation counts only an external OAuth server as configured OAuth.
- 1570489: Add tool approvals to Guardrails: a "Require approval for tool calls" use case with its own Tools, Who and Review steps (approvers are specific people or roles), a Require approval badge with the approver count in the policy list, and a Tool approvals tab where approvers see held calls with each argument on its own row and the agent's reason, and approve once or deny. The demo org seeds an approval policy with pending, used, denied and expired requests. Behind the `risk-tool-approvals` flag.
- 31bd957: Tool Logs filter counts now narrow as you filter: each filter group lists only the values that still have calls under the other applied filters, while its own values stay selectable. The time range moves next to the search bar, and the summary and timeline panel takes less vertical space.
- de7bc77: Hosted MCP serving, install pages, metadata and toolset views now carry a toolset's hosting state (enabled, public, session issuer and preferred address) in its own value instead of overwriting the toolset row's hosting fields. Behavior is unchanged.
- cd3ab7d: A toolset now counts as hosted only through its hosted MCP server. A toolset without one is no longer served at its legacy `/mcp/<slug>` address, no longer counts as an enabled, public or private server, and no longer appears in admin server lists or as a user session issuer owner. The external MCP migration tool now deletes such toolsets instead of blocking on them. Nothing writes the toolset MCP hosting columns any more, and the retired hosted MCP wrapper backfill tool is removed.
- 863893f: Add workload identity setup for inference. Workloads can exchange trusted issuer JWTs for project-bound inference tokens when their assigned agent and owner explicitly have inference permission, without MCP configuration or transcript access.
- 11cb71b: Organization changes from WorkOS, such as membership role updates, are now applied within about a minute even when WorkOS sends its webhook before the event is available to read. Previously the change could wait until the organization's next WorkOS event.

## 2.28.0

### Minor Changes

- cea85db: Add the `mcp:auth` and `mcp:blocked_auth` permissions for upstream auth clients. Grants can name a client, a client type, a project, or the owner of a personal connection, including `$represented_user` for the user a request acts for. Checks match strictly, never let anyone use another user's connection, and require an agent's authorizing user to hold the permission too. Agent policies can hold the new scopes, and delegated policy version 5 can encode them; credentials keep being issued at version 4 until every server reads version 5. No request is checked against the new scopes yet, and where access control is skipped, such as for legacy API keys, using an auth client is always denied.
- 17dbb78: API keys can be created with their own policy through `policy_grants`: `mcp:connect` and `mcp:auth` grants and their blocks. A project-bound key's grants must stay in its project, and a server grant covering every server must name a project. Setting a policy requires org admin and a consumer, producer or chat scope; `keys.list` returns it, the creation and revocation audit entries record it, and revoking the key removes it. The policy is not enforced yet.
- 461497b: `agent.getPlugins` now lists the MCP servers inside each plugin, so the Speakeasy Agent menu bar can show a server count on each plugin row and expand it to list the servers. A server includes a link to its dashboard page only when the enrolled user holds `mcp:read` on it. A plugin with no servers sends an empty list; the observability plugin, which carries hooks rather than servers, sends none.

### Patch Changes

- 414c2d2: MCP tool calls that answer HTTP 200 with a result carrying `isError: true` now count as `failed` in MCP server health, Platform MCP diagnostics and drill-down, and per-user error flags. Before this change they counted as successes. `failed` is the same class hook-observed tool errors already use.
  
  Remote MCP proxy and playground tool-call rows now record the tool's verdict, and the proxy logs in-band tool errors at warn level, without the result body. When a server's only failures are tool errors, fault attribution reports `tool_error_dominant`; tool errors no longer dilute status-based majorities.
  
  Hosted calls are reclassified back to 2026-10-15, when their rows began recording the verdict. Older hosted rows, and remote rows from before this deploy, still count as successes. The dashboard charts, project overview, tool usage summaries and tool-call search still classify by HTTP status only.
- f3a3544: Drop the toolset-keyed hosted MCP dependents: `plugin_servers.toolset_id`, `mcp_metadata.toolset_id` and the `assistant_toolsets` table. Plugin members must now point at an MCP server or a gateway, and MCP metadata must point at an MCP server.
- fabdfdd: API keys are recognized as their own access principal, `api_key:<id>`, holding only grants written to them, which always match strictly and never include the key creator's access. Server access settings neither list nor replace a key's grants. A new check evaluates server and auth client access for every caller, including API keys and callers without a session, and denies when there is no policy or the request falls outside the key's project or scopes. Nothing calls it yet.
- f59a907: Behind the per-organization `mandatory-authz-shadow` flag, MCP access decisions are also checked by the mandatory policy check and the result is recorded beside today's decision, without changing any response.
- cc04b93: Stop reading and writing toolset-keyed hosted MCP dependents. Plugin membership, MCP metadata and assistant attachments use only the MCP server key, so `plugin_servers.toolset_id`, `mcp_metadata.toolset_id` and `assistant_toolsets` can be dropped. The hosted MCP wrappers migration tool keeps only its wrapper backfill; its `-move-dependents`, `-cleanup-orphans` and `-rekey-removal-records` modes are removed. Role delivery no longer adds a hosted server whose toolset has been deleted.
- 848d449: The tool count on each hosted MCP server in the MCP servers list now counts only tools the server still serves from the project's latest deployment, matching the toolset page. Tools from removed sources or renamed operations no longer inflate it.
- e4e4413: Add opt-in GKE provisioning for new Kit assistants with issuer-bound workload MCP bootstrap, canonical transcript reuse, and UID-fenced runtime authority. Existing conversations are not migrated. Rootfs-only checkpoints restore into fresh processes with renewed credentials and preserve canonical session bindings. Unsupported snapshot scopes and missing restore evidence fail closed.
- a911e9e: The platform hosts now answer `/.well-known/mcp-registry-auth` with the proof record set in `GRAM_MCP_REGISTRY_AUTH`, so the Speakeasy Platform MCP can be published to the official MCP registry as `com.speakeasy.ai/platform`. Without the record, these hosts return not found. Custom domains never serve it.
- f7b5687: Changing a role's grants or an MCP server's audience now republishes the affected role plugins within seconds. Previously these changes only queued a durable publication request, so plugins could wait for the hourly republish sweep before devices saw the new servers.

## 2.27.0

### Minor Changes

- 16a18d2: Device agents polling with an agent API key now receive `mcp_servers`: the Speakeasy-hosted MCP servers in the plugins assigned to the agent, which the device writes into each tool's configuration with its own credential under a `speakeasy-<slug>` name that stays stable across polls. Servers in plugins offered as available, unproxied vendor servers and gateway members are left out. Each entry also names the token endpoint, assertion audience and, where needed, resource a headless device exchanges its workload identity at to reach the server; entries no workload grant reaches carry none. The list is always present and empty for people, and changes to it change the poll's ETag.
- 2bf3947: MCP servers that share a sign-in can each use their own upstream OAuth client. Each server, and each gateway member, signs in through the client configured for it instead of a provider shared by every server on the sign-in. The consent screen offers each server only its own clients. Connections made before a server was configured are asked to reconnect, never handed another server's client.
- 4c5156a: A headless device can authenticate to the device-agent API as a workload instead of with an agent API key. It exchanges an identity assertion, from a platform issuer the organization trusts or from its Speakeasy device issuer, at its organization's `/oauth/workload/device-agent/{organization_id}/token` for a 15-minute bearer token. Plugin polling (`agent.getPlugins`) and hook ingestion (Claude Code, Cursor, Codex, `hooks.ingest`, and OpenTelemetry logs and metrics) accept that token in `Authorization: Bearer`. The workload stays the authenticated actor and acts for the agent assigned to it, under that agent's live permissions, so withdrawing the assignment or suspending the agent refuses the token on its next use. Every hooks request names its project in `Gram-Project` and is accepted only when the agent holds `org:hooks_ingest` for that project; a request that names no project is refused.
- e6c4584: Report whether each directory role mapping's source still exists, and list where each member's directory-mapped roles come from. Mappings now carry a `source_status` of `active` or `missing` (a deleted group, or an attribute value no live directory user has). Members now include their directory groups by stable ID, whether they have a live directory profile, and one entry per mapping that currently grants them a role, so a role reached through two groups shows both.
- 9b19ed9: Store directory users' first and last names from Directory Sync events, and add a session-only `listDirectoryPeople` read that returns every live directory profile with its groups and whether it belongs to a member, has an account but is not a member, has not signed in, or shares an ambiguous email.
- 1cf1228: Raise directory changes that need an admin decision and add `listDirectoryReviewItems` and `resolveDirectoryReviewItem` to decide them. Once review starts for an organization (on the first hourly reconciliation), a directory group first seen after that with no role, a new value of an attribute key that already has mappings, and a mapped group or attribute value that has gone from the directory are each raised as a review item, at most once per occurrence. Directory events raise and settle items in the same transaction as the change; the hourly sweep catches the rest and never writes mappings. Approving a new source maps it to the chosen roles, creating new roles as bulk setup does; approving a missing source removes its mappings. Dismissing leaves a new source unmapped or keeps a missing source's mappings, and an attribute key can be opted out of new-value decisions. Mapping a source directly settles its pending items. Every decision is recorded in the audit log.
- 98de4bb: Tell organization admins about directory changes waiting for a decision. Admins get one email when new directory review items have been quiet for 15 minutes, then a weekly reminder while any stay pending, up to four reminders; the email has counts and a link to the SSO page, never group names or attribute values. Every item that opens or resolves now publishes a `directory_review.opened_v1` or `directory_review.resolved_v1` webhook event in the same transaction, carrying IDs, the kind, its state and the pending count. Admins can turn the emails off per organization with `getDirectoryReviewSettings` and `updateDirectoryReviewSettings`, which are audit logged; webhooks are unaffected. Platform MCP gains `list_directory_review_items` and `resolve_directory_review_item`, which run the dashboard's own review checks and require explicit confirmation.
- 8b6af9e: Add `previewDirectoryRoleSetup` and `applyDirectoryRoleSetup` for setting up directory role mappings in bulk. The preview proposes a role for every directory group and attribute value: an existing role with the same name, or a new one named after the source. Attribute keys with too many values to offer are listed by name and value count. Apply creates the new roles and replaces each listed source's roles in one transaction, and changes nothing if a source or its roles changed since the preview. New roles get no grants unless a grant set is given. WorkOS role sync is reported as requested, not done, and creating roles sets up no plugin distribution.
- 06bec6e: Platform MCP tools that add, check and connect an MCP server now use the organization's default project when no project is named, and their result names the project they used. An organization with no default project gets a clear error that asks for a project.
- 30b88fd: Org Gateway now requires an administrator to opt in instead of becoming available automatically. Review organization-wide MCP access by role before enabling, inspect each person’s effective assignments, remove server-specific role grants or block role access, and open client-specific connection instructions from the Organization Gateway card on the MCP Servers page. The assignments explorer is also available in Roles & Permissions.
- 3516760: Add the Platform MCP `redeploy_deployment` tool for previewing and confirming a whole-project deployment retry or rollback. Redeployment preserves the existing authorization and audit workflow, checks the active snapshot before cloning and again atomically before activation, and uses idempotency receipts so retries reuse the same deployment. Processing is dispatched without blocking the MCP call. Results report observed processing status rather than assuming a cloned deployment is ready.
- f039d7a: Speakeasy remembers per-server approvals for identified users connecting through a shared authorization server. Unchanged access can reuse the saved tool selection and session length; new servers, changed tool inventories, and missing upstream permissions require consent. Withdrawing consent forgets every approval for that person and client under the issuer without revoking existing sessions.
- b772e91: Show connected tunnel agents, target network checks, and MCP request history in the dashboard. Agents report aggregate HTTP progress when a gateway with diagnostics enabled polls them without collecting payloads or making MCP calls. Existing agents continue forwarding traffic.
- a49d1b6: Headless boxes with no platform identity, such as a one-off VPS, can now enroll as workloads. An administrator who owns an agent, or holds agent:authorize on it, creates a single-use join token with `workloadIdentities.createDeviceJoinToken`; the agent's policy must grant `org:device_agent_sync`, and nothing else is required to enroll. The box registers its public key with `workloadIdentities.registerDevice` and is admitted and assigned that agent. Its signed assertions are then exchanged for workload sessions like any other workload's, and are verified against the key registered for that device alone. Neither the join token nor the admission names a hooks project: a workload names its project on every hooks request, and the agent's `org:hooks_ingest` grant for that project decides whether it is accepted.

### Patch Changes

- 3c60eac: When the code exchange at the end of an MCP connection login fails, the error now names why instead of only "upstream token exchange failed": the identity provider's standard OAuth error code (for example `invalid_grant` or `invalid_client`), including when the provider reports it under HTTP 200; the HTTP status of a failed response; or a fixed reason when the provider could not be reached, the MCP tunnel is not connected or could not reach the provider, or the client assertion could not be signed. The provider's own error description and vendor-specific codes are kept to server logs. A provider outage now answers 502 or 503 instead of 401. Federated sign-in now treats `temporarily_unavailable` and `server_error` from the provider as an outage, and `invalid_client` or `unauthorized_client` reported under HTTP 200 as a configuration problem.
- f95f7df: An MCP OAuth request whose `client_id` is the MCP server's own URL is now refused with `401 invalid_client` and a hint to check the MCP client's OAuth Client ID setting, instead of failing with a retryable `503` after trying to fetch that URL as a client metadata document.
- e251399: Retires the experimental `/x/mcp` MCP surface. Every `/x/mcp/*` route, including its OAuth endpoints, `.well-known` metadata and the `/x/mcp/idp_callback` and `/x/mcp/remote_login_callback` callbacks, now returns 404; MCP servers are served at `/mcp/{slug}`. Dashboard-minted user-session tokens for an MCP server without an endpoint now name `/mcp/{slug}` as their issuer. Tokens already minted with an `/x/mcp` issuer are accepted on `/mcp` exactly as before. Login flows still in progress on `/x/mcp` at deploy, and shared-authorization-server sessions bound to an `/x/mcp` resource, must re-authorize on `/mcp`.
- a335d3c: Hosted MCP plugin entries, install page metadata, and assistant attachments are now always written under the toolset's canonical MCP server, and the `hosted-mcp-server-key-writes` rollout flag is removed. That includes a canonical server that is disabled, and toolsets with MCP off or no MCP slug that have one. The `plugin:server_add` audit event for a hosted toolset names the MCP server. Adding a toolset that has no MCP server to a plugin, saving its install page metadata, or attaching it to an assistant now fails with "toolset has no hosted MCP server", and the Default plugin attach skips it. The Plugins page disables such toolsets in the server picker. Turning MCP on for a toolset now delivers its MCP server to matching role plugins, as enabling any other MCP server does; a removal recorded under either key still keeps it out. Readers still accept rows under either key. A toolset no longer reads install page metadata or headers stored under a server that holds its id but is not its canonical MCP server.
- 2d42382: Hosted MCP plugin entries, install page metadata, and assistant attachments are now read only under the toolset's canonical MCP server. Rows still stored under the retired toolset key are no longer read, except that a plugin entry removed under the toolset key still keeps role delivery from re-adding the server. A plugin entry left under the toolset key is listed with backend `unresolved` instead of being dropped.
- 6933ae5: Add a `-cleanup-orphans` mode to the hosted MCP wrappers backfill that removes toolset-keyed dependents whose toolset or project is deleted, journaled and audited like the dependent move.
- 45e50cf: Add a `-rekey-removal-records` mode to the hosted MCP wrappers migration tool. It moves soft-deleted toolset-keyed plugin server rows onto the canonical server key, so plugin removals keep blocking role delivery once the toolset key is dropped.
- eba9f9f: The Playground MCP URL and the `iss` claim of dashboard-minted user-session tokens no longer name a custom domain that is not verified and activated. Those addresses fall back to the server's platform endpoint, or to `/mcp/{slug}` when it has none. A toolset whose MCP server's only endpoints sit on such a domain still mints against that server's issuer; only the `iss` URL changes. The legacy toolset Playground URL applies the same check to the toolset's own custom domain.
- a8f0010: An MCP server's User Identity settings now say when its OAuth client also signs in other MCP servers, since changing or rotating that client changes their sign-in too.
- 2a1b1dc: MCP route bases are now a typed value with two served surfaces, `/mcp` and the organization gateway's `/mcp/gateway`. A login state cached with any other route base, such as the retired `/x/mcp`, now fails closed on resume instead of building URLs on an unserved surface.
- ba8e729: A configured MCP server header can no longer read the caller's `Authorization` request header as its source. That header may carry the caller's Speakeasy credential, and must not be sent to an upstream MCP server under another name. Creating or updating such a header is refused, and the dashboard flags it while editing. At request time, an optional one is not sent and a required one fails the request. To pass a caller-supplied upstream credential through, read it from a separate request header; it can still be sent upstream as `Authorization`.
- 01394c3: Add a `-delete-leftover-removal-records` mode to the hosted MCP wrappers migration tool. It hard-deletes soft-deleted plugin removal records that are still keyed only by toolset when their toolset or project is deleted, or when the plugin already has a server-keyed removal record for the toolset's canonical server, and leaves any record that may still keep a live wrapper server of the toolset out, so the toolset column can be dropped. It runs as a dry run by default, journals every deleted row, and ships a restore script. It also adds a `-delete-orphan-wrapper-servers` mode, run first, that deletes live non-canonical servers left behind by deleted toolsets through the app's server delete, with the same audit rows and publication requests, a journal and a restore script, so their toolsets' removal records can then be deleted too. Every run of the tool, dry runs included, now needs an explicit `-project <id>` or `-all-projects`.
- 11fb65f: Authorization challenges are now recorded when the client disconnects before the request finishes, and an MCP tool listing stops checking per-tool access once the client has gone.
- bd1d30e: Deleting an MCP server or gateway now removes it from the scope of every risk policy that also targets other servers, so those policies can still be saved. A policy left with no target is deleted, as before.
- e446682: Anthropic inference hook verdicts now check only the latest exchange of a conversation, so long conversations no longer time out and a denial applies only to the turn that introduced the content.
- e2ab479: The typed auth client backfill now also records static credential and pass-through clients from a source's credential headers, copies credential headers onto upstream OAuth clients, and records EMA clients from ready identity chaining bindings. It keeps copies and scopes in sync, retires what the configuration no longer yields, runs each phase independently under a per-organization lock, and reports per-kind counts and why anything is unresolved.
- 03b4725: Record a typed auth client for every upstream OAuth client an MCP server uses, as a separate step of the admin upstream OAuth migration, retire backfilled records whose association or client is gone, and mark servers that offer one as needing upstream authentication where that is still undecided. Nothing reads these records yet.
- 732e74d: Resolve issuer-gated direct remote and tunneled servers through typed auth clients behind the `auth-client-resolver` flag, with `auth-client-resolver-shadow` comparing the two paths without changing requests. Choices not yet mapped onto auth clients, and cases the old path still handles differently, keep being served the old way. With the flags off nothing changes.
- 0ea1722: When the auth client resolver is enforced, a personal connection or service account resolves through its OAuth registration without requiring a link to the server's sign-in, so one consent serves every server the registration reaches: a project registration's servers in its project, and an organization or global registration's servers across the organization the consent was made in, never another organization.
  
  With the flags off, lookups are unchanged. A re-consent through another organization's sign-in now replaces the stored grant with a new one recorded in that organization, rather than updating the old grant in place. Workloads, agents and other automated callers in the first organization then need the user to reconnect there, instead of silently using a token consented in the other organization.
- 479789c: Connecting to a service whose authorization server has no sign-in page now says the service doesn't support signing in from Speakeasy, instead of failing with an unexpected error. The demo seed's Enterprise Managed Authorization example servers are now disabled, so consent pages and gateways no longer ask people to connect them.
- 1f98a3b: The stable device agent installer links move from `/v1/install/` to `/rpc/install/` (`device-agent-macos.pkg` and `device-agent-windows.msi`). Production never routed `/v1/install` to the server, so those links returned the dashboard's HTML, and the Windows setup step saved that page as `speakeasy-agent.msi`. The Windows step now uses the new link.
- 9bd70da: Limit a directory group or attribute value to 20 roles. Saving more roles on one source, directly, through bulk role setup or by approving a directory review item, now fails with a clear error instead of being saved.
- 8da7eb9: Stop directory-mapped roles and profile attributes from contributing when their attributed directory is deleted, without removing organisation memberships or affecting another directory.
- 52c9adb: Serve the hooks@0.3.37 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 2d77545: Answer legacy Claude Code hook requests (`/rpc/hooks.claude`) within 5 seconds. When a policy check takes longer, the endpoint now responds from the organization's hooks fail-open setting instead of letting older curl-based hook scripts time out and block with "HTTP 000". Fail-open organizations get a pass-through response; fail-closed organizations, and organizations whose setting cannot be read, get a block that says the security check did not finish in time. The event is still recorded, and the slow check finishes in the background.
- 75bb8cd: Listing MCP servers no longer returns servers backed by a deleted toolset, and the hosted server summary now includes the toolset's description. Opening such a server by id or slug still works, so it can be found and deleted. MCP server reads now report `has_endpoint`: whether any endpoint routes to the server, including one on a custom domain that is not live yet.
- 43a942f: Add `search_chats` and `read_chat` to Platform MCP to search messages by text, owner or participant and read surrounding context, with `chat:read` access and audit logging.
- 41cdca1: Every Platform MCP tool now states `readOnlyHint`, `destructiveHint`, and `openWorldHint` explicitly for every audience, set from what the tool really does, and keeps the same hints whether or not its feature is switched on. A tool is marked open world only when it reaches a host outside Speakeasy, such as a registry, the user's own MCP server, an OAuth provider, or GitHub. Clients such as ChatGPT's app review refuse a tool that leaves a hint implicit.
- b772e91: Tool Logs now marks a failed tool call on a remote or tunneled MCP server as failed. A tool result with `isError` set is recorded with status 500 when the server answered with HTTP 2xx, as a JSON-RPC error already was. A call that gets no tool result at all, because the server could not be reached, answered with an error status or an unreadable body, or ended its stream early, now writes a failed row instead of none, carrying the server's error status or 502 when there was none.
- 7a21235: Opening the dashboard on the legacy host no longer resets the organization you picked on your organization's own host. A move between hosts keeps the session you already have there, unless you just switched organization before the move.

## 2.26.0

### Minor Changes

- 12dd47d: Accept Agent Hooks Protocol attachment uploads at `/ahp/uploads`. Text attachments referenced by inbound user messages are stored as prompt attachments, the same way as attachments captured from other harness hooks.
- ac8cb8e: Extend Agent Hooks Protocol content enforcement beyond tool inputs and user prompts. Compatible clients can withhold unsafe tool results and model responses through replacement effects, and enforce additional content boundaries using their advertised capabilities. Observation-only clients continue to capture events without blocking or replacing content.
- 43ef3f2: Add an Agent Hooks Protocol endpoint at `POST /ahp`. Harnesses that speak AHP can send tool calls, user prompts, and session lifecycle events with a hooks API key. Speakeasy policies can deny tool calls and prompts the harness intercepts.
- a539ae0: MCP servers returned by `mcpServers.get`, `mcpServers.list`, `mcpServers.listForOrg`, `mcpServers.create`, `mcpServers.update` and `remoteMcp.createServerAndMcpServer` now carry a `toolset` summary for hosted servers (id, slug, name, configured tool count excluding external MCP proxy tools, tool selection mode, external MCP slugs, whether the server is proxy-only, external OAuth server, and registry specifier), the `primary_endpoint_id` and `primary_endpoint_url` of the address that stands for the server, and the `platform_endpoint_slug` of its oldest platform endpoint. Custom-domain endpoints count only on a verified, activated domain. List endpoints load these in two batched queries regardless of page size, and `listForOrg` fills them only for servers the caller can read. If these details cannot be loaded, reads still succeed without them.
- 57c0a7c: Directory role mapping saves now replace a source's complete role set atomically, preserve unchanged mappings, and audit added and removed roles separately. An empty set removes all mappings for that source. Older dashboard clients retain a compatibility endpoint that cannot overwrite an existing multi-role set.
- ebe489d: Choose Direct or Progressive tool discovery for a gateway, with optional connection overrides in consent and Inspect. Existing connections follow the gateway default unless they choose a mode explicitly.
  
  Organization gateway connections can choose a mode at sign-in too; they default to Progressive. Organization gateway servers are named by their slug, with the project prefixed only when two projects share a slug.
  
  Discovery modes are available to every organization.
- 153f30a: Staff can migrate MCP servers that still proxy an external MCP attachment from a new External MCP migration page in the admin dashboard. Each migration switches the server in place to a remote MCP server on its existing sign-in provider, so it keeps its ID, address, plugin entries and access grants, and signed-in sessions keep working. Stored header values are copied to the remote server, and headers that clients send are passed through unchanged. The old toolset is disabled, not deleted. Servers whose setup cannot carry over are listed with the reason. A preview runs every step and rolls it back first, and no sign-in provider or client is created. The page can be filtered by organization and project.
- a6fea10: Organization administrators can find one member through the Platform MCP by their complete email address, so their MCP access can be checked even when fewer than five members match the search. Partial searches that match fewer than five members stay hidden.
- 46ea2c4: The Platform MCP can now create gateways and set their members. `create_gateway` creates a private gateway with its default address and an ordered list of member MCP servers in one step, and `set_gateway_members` replaces a gateway's members with an exact ordered list. Both apply all their changes together or none: a server that cannot sit behind a gateway is named with the reason.
- af8d5e3: The consent screen tool picker is now available to every organization, so the "Tool filtering on consent screens" setting and the `consent_tool_filtering` product feature are removed. Stored tool selections are still enforced.

### Patch Changes

- 23b1010: Add a guarded staff Admin MCP proposal for adding a new MCP server to the registry, with schema validation, a full-record approval preview, duplicate-name checks at prepare, approval and execution, and a receipt that commits with the entry. Drop the outdated note that customer catalog reads still use Pulse from the admin registry pages.
- 23b1010: Add a staff Admin MCP tool that returns an upload URL and a single-use upload token, sent as an Authorization header, for publishing an image as a public Speakeasy asset, for example a registry entry icon. The PUT response gives the asset's public URL. Only PNG, JPEG, GIF and WebP up to 4 MiB are accepted, detected from the file bytes.
- 56ac009: Add "Open in Stripe" links beside the Stripe customer ID and Stripe subscription ID on the admin organization record. They point at the live or test Stripe dashboard to match the admin API's Stripe key, and are hidden when no Stripe key is configured.
- 8e35762: Attaching a toolset whose hosted MCP server is turned off to an assistant now requires `mcp:write` on that toolset, since attaching turns the server on. Toolsets whose MCP server is already on still only need `mcp:connect`. Toolsets already attached to the assistant are left as they are on update: they are not turned back on and need no extra permission.
- 39c5f57: Refreshing an MCP grant no longer asks for a reconnect when identity chaining serves the upstream. Such grants have no interactive upstream session, so refresh used to fail with `invalid_grant` once the access token expired. Refresh still asks for a reconnect when chaining does not serve the upstream, or when stored state confirms that a fresh sign-in repairs it: the human's retained sign-in can no longer be renewed, or it predates the current identity provider registration. Refresh also asks for a reconnect right after the identity provider definitively refused chaining, and a tool call that hits such a refusal while a linked upstream session needs reconnecting answers with the reconnect challenge instead of a 403, so the consent page can offer a separate sign-in. Anything refresh cannot confirm lets it proceed: failed reads, an upstream whose discovery is not cached, a Speakeasy issuer that is paused, keyless or whose readiness or sign-in enforcement could not be read, and configuration problems that only an administrator can fix.
- 522aed4: Log each bearer accepted on the legacy toolset audience with its issuer, slug, and project, and count shared authorization server and organization gateway lookups that reach the legacy MCP slug fallback under their own entry points.
- bf35058: Dispatch batch-only risk scanners through Pub/Sub analysis handlers so their findings reach ClickHouse with stable identities. Keep inline Postgres analysis while applying category scopes before dispatch.
- cf69e15: Risk finding dismissals now use ClickHouse as their source of truth while preserving Postgres compatibility and audit records. Finding-created webhooks can cut over per organization to the ClickHouse writer without duplicate customer deliveries.
- 84b11ec: Route batch prompt-injection and prompt-policy judges to analysis handlers for organizations on the ClickHouse risk-findings cutover, avoiding duplicate judge spend and metering.
- 6a87c5a: Risk exclusion suggestions, grouped chat results, and flagged session recall now read live findings from ClickHouse. Recall rebuilds match spans from source content so masking remains fail-closed during cutover.
- d94f984: Improve chat risk counts, filters, findings, and detail views so they consistently reflect current risk findings.
- b66dd83: Anthropic inference hook verdicts now fit Anthropic's default 5-second timeout, and long conversations no longer time out on every turn while older content is rescanned.
- c354dad: Risk findings now honor disabled rules, built-in presets, and detection scopes consistently before storage. Transient Presidio analysis and finding delivery failures are retried instead of being silently dropped.
- 5772ad0: Assistants no longer fail to respond in Slack when the person who mentions them has many permissions. An assistant's permissions for a turn are now checked against the current permissions of the assistant, its owner, and the person it acts for on every request, so a permission someone loses also stops applying to assistant turns already in progress.
- ead238e: Remote Identity Providers are now called **Authorization Servers**, matching what they are: the upstream OAuth servers where each user signs in so an MCP server can act for them. The organization page, an MCP server's Authentication settings (formerly **Connected services**), the attach, modify, and remove sheets, and the Service Account picker all use the new name, and the field's hint now explains what an authorization server does instead of calling it rarely needed. Platform MCP's setup guidance uses the same name, and an authorization server it attaches is named "Authorization server".
- 3e95e3f: Expose an organization's available MCP gateway URL in the existing device-agent policy response.
- be7de1d: Allow a directory group or attribute value's role set to keep a mapping to a role that has since been deleted, so adding another role to that source no longer fails. Deleted roles still cannot be newly mapped and continue to grant nothing.
- 228d54b: The analytics catalog no longer offers a sessions dataset. Explore, widgets and the Platform MCP analytics tools ask about tool calls and skills.
- 8d1de47: Turning identity chaining on now records the server connection's scopes on the binding: what an interactive sign-in through the selected client requests for that server (the client's scope, the resource's challenge or pinned scopes, or what the resource and its authorization server advertise). The set is recorded whole, sorted: identity chaining drops OpenID Connect scopes from its request, and when that leaves none it still rejects an ID-JAG naming a scope outside the recorded set. Existing bindings are unchanged until identity chaining is prepared again with prepareEMA. prepareEMA records its `scopes` only when the client is not linked to the user session issuer, no single remote MCP server signing in directly through that issuer serves the resource, or the connection names only OpenID Connect scopes while the request names others; they are still what a DCR registration asks for, and an ignored value no longer changes the binding's generation or audit history. With neither naming a scope, nothing is recorded and identity chaining requests no scope, as before. A gateway member qualified through a different sign-in issuer is not resolved, so its binding records the request's scopes. readEMA, prepareEMA and Platform MCP's get_xaa_readiness also report the connection's current scopes and whether they differ from the recorded ones, and the Okta resource connection view reports the recorded scopes for a bound server.
- a7351ff: Adds `organizationRemoteSessionIssuers.listEMAServices`, which lists every service Enterprise Managed Authorization reaches in an organization. Each entry has the identity providers the service accepts, when it last accepted each one, and the MCP servers that reach it with their status and sign-in identity provider. Servers the caller can't read are counted, never named. `readEMA`, `getIssuer` and `setEMAProviders` report when the service last accepted each provider. `setEMAProviders` takes an optional `expected_providers` and fails with conflict when the saved list has changed. Speakeasy now vouches only for servers on Speakeasy's own sign-in; on a server whose sign-in goes through an external identity provider it is skipped as `not_trusted_by_endpoint`. Platform MCP guidance describes which identity providers a service accepts. With no saved list, a vendor reached from a server on Speakeasy's own sign-in now defaults to the Speakeasy issuer, where before only a saved list naming it did; the `internal-session-issuer` rollout gates this default, and `ema-providers` gates only saving a list.
- 7744525: The consent page now runs the live identity chaining exchange for Speakeasy-issued sign-ins, as it already does for external identity providers. A service that accepts the user shows "Connected through your identity provider" before approval, and one that refuses them shows the refusal and blocks "Give access" instead of failing on the first tool call. An ambiguous refusal of a signed assertion right after a signing key is published reads as neutral, since the service may not have fetched the key yet; configuration, client and scope refusals still block. The credential obtained on the consent page belongs to that sign-in, and any grant backed by the same sign-in reuses it on first use instead of signing a second assertion. Approving before the check finishes keeps the earlier behavior: the first tool call runs the exchange. Revoking the sign-in, rotating the issuer key or changing the binding before approval leaves the credential unused, denying consent erases the credentials stored at that moment, and a consent check never replaces another grant's or another sign-in's stored credential. Reloading the consent page does not redeem again.
- 1881ba7: Stop the local billing stub from promoting new organizations to legacy Pro.
- 0cea169: Deleting a toolset whose MCP server was moved to a remote MCP server now succeeds and leaves that server, its address, plugin entries and access untouched. It previously failed with "hosted MCP identity belongs to another server".
- 0cea169: The External MCP migration page now lists every toolset still backed by an external MCP attachment, including ones to delete: toolsets with MCP off and no server, toolsets whose attachment is no longer on the active deployment, toolsets that proxy more than one upstream, and toolsets that were already migrated. Staff can delete those from the page, with the same preview first; deleting removes the toolset with its server, addresses and plugin entries, and leaves an already migrated server untouched.
- 0cea169: The External MCP migration page no longer blocks servers that have no sign-in provider, whose sign-in provider has no upstream client, that use an OAuth proxy or an external OAuth server, that serve other tools, or whose users send their own headers. Those servers now migrate: an OAuth proxy, an external OAuth server and any other tools are dropped, and the page shows each one as a warning before the migration runs.
- 0cea169: The External MCP migration page now lists and migrates servers built from individually picked external MCP tools, not only servers that proxy a whole external MCP server. Each one switches to a remote MCP server for the same upstream.
- df74672: The platform hosts now answer `/.well-known/openai-apps-challenge` with the token set in `GRAM_OPENAI_APPS_CHALLENGE_TOKEN`, so the Speakeasy Platform MCP can pass OpenAI's app directory domain verification. Without the token, these hosts still return not found. Custom domains are unchanged.
- 89e2130: The organization MCP gateway now lists only servers you can actually use: servers that need no sign-in, servers already configured with credentials, and servers you can connect from the gateway's sign-in page. Servers whose authentication the gateway cannot provide no longer appear on the consent screen or in `list_servers`. Servers built on a toolset that has its legacy MCP endpoint turned off no longer fail with "not currently servable" when described or called through the gateway.
- e1771b5: The organization MCP gateway no longer lists servers built on toolsets that contain platform tools, such as the tools assistants use. These servers were already left out of plugins added automatically, and the gateway now follows the same rule. Assistants and direct MCP connections keep access to them.
- d910a2d: The Platform MCP install for Claude Code starts with the `/plugin marketplace add` and `/plugin install` commands again. The next step shows how to turn on auto-update: with `/plugin` → Marketplaces → Enable auto-update for yourself, or with a managed settings snippet for your whole organization. The Headless walkthrough and the public marketplace README both use this order.
- e6c8e50: Tool call and skill charts read a per-call table instead of re-sorting every event in the window, so dashboards like MCP & Tools load without running ClickHouse out of memory.
- 0560be0: Remove the retired Fly.io assistant runtime backend and configuration. Assistant runtimes now default to GKE, with local Docker support retained for development. Speakeasy Functions remain on Fly.io.
- f06dde6: Retire the Risk Overview page. Old links to it now open Watchdog.
- 81a16a9: Under the shadow risk engine mode, realtime enforcement no longer waits for the fine-tuned risk model: the legacy engines answer and the model's verdict is compared when it arrives. Under the llm mode the same applies when no policy enforces from the model and its verdict is only compared.
- 33d3bcf: Record explicit evaluation triggers, manual run identities and stable request timestamps in sensor readings and outcomes. Write results to run-scoped ClickHouse storage with request-time retention and seed examples of independent manual runs.

## 2.25.0

### Minor Changes

- 1874a78: Adds the project-scoped `log:read` RBAC scope, which now gates a project's individual tool calls and raw log records: Tool Logs, the Playground logs panel, a session's Tool calls view, the underlying telemetry endpoints, and the matching Platform MCP and assistant tools. Like `chat:read`, no system role holds it and neither `project:*` nor `org:admin` implies it, so organization admins grant it per project through a custom role, including to themselves to keep using Tool Logs.
- 418107d: Add configurable sliding-window context to sensors. Classify each target message with up to ten timestamp-ordered conversation messages. System messages are excluded for every input strategy and do not count toward window size. Configure message context through the API or Platform MCP.
- 7eb804c: Warn before changing the user session issuer of an MCP server that already has one. Its connected clients must sign in again, and the new `userSessionIssuers.getAttachImpact` preview also says when the authorization server clients are sent to changes, so anything configured with it must be updated. MCP server settings now show the issuer URL, token endpoint, and resource of a shared authorization server, and the issuer picker marks issuers that share one.
- 2310e62: Organization admins can move a Speakeasy authorization server onto or off the deployment's authentication host from its page, after previewing where clients will sign in. A shared authorization server with a pinned issuer URL is re-pinned to the new host, so its issuer URL and token endpoint follow. The new `organizationUserSessionIssuers.getAuthenticationHostImpact` and `setAuthenticationHost` methods back this, and issuers now report whether the deployment has an authentication host.

### Patch Changes

- edb7e6c: Return protocol-compliant errors with readable request IDs when an MCP target is missing or access is denied.
- d0f172f: Filter dropdowns on Explore dashboards load again on projects with a lot of agent activity. A field's values now come straight from the recorded events instead of the fully folded rows, so the dropdown can also list a value that a later event replaced, such as a session's earlier model.
- d432124: Tool calls run through hosted MCP servers now also appear in agent_events as one tool_call_result row per call, with its outcome and duration, published as an OpenTelemetry GenAI execute_tool log after the call returns and off the response path, so hosted tool use shows up next to the events agents report themselves.
- bb33f51: Every hook event the hooks ingest endpoint records now also lands in agent_events: tool calls and their results, prompts and permission requests are classified with the tool, the session, the outcome and the duration filled, and the other hook events are kept under their own names, so what an agent's hooks report shows up next to the events the agent exports itself.

## 2.24.0

### Minor Changes

- b9747bb: People can now sign in through a shared authorization server on the authentication host. It serves registration, authorization and consent there, including federated login and connecting upstream services, and its token endpoint accepts the authorization code and refresh token grants. Its metadata and the protected resource metadata of its MCP servers point MCP clients to it, while the IdP and upstream login callbacks stay on the platform host.
- b9747bb: The ID-JAG exchange is now accepted on the authentication host, and an ID-JAG must be addressed (`aud`) to the issuer the authorization server metadata announces. For an issuer that opts in with `use_authentication_host`, that is the authentication host issuer rather than the MCP server URL, so update the identity provider's audience when turning the setting on.
- 991d279: Organizations with a verified email domain can enable an internal session issuer through the new `internalSessionIssuers` API (get, setEnabled, rotate): a permanent issuer URL with a dedicated Speakeasy-managed signing key, routine and compromise key rotation, and a disable switch that keeps the URL. A compromise rotation withdraws every key first, then disables the old KMS versions and, while the organization can still use the issuer, replaces the key, retrying cleanup hourly until it succeeds. Each signed assertion carries an email on one of the organization's verified domains. Expired keys are retired hourly, and the same hourly sweep activates a routinely rotated key once it is ready. Signing can be paused for the platform or one organization with the `internal-session-issuer-signing-paused` flag, which pauses signing unless it is explicitly and recently off, or `GRAM_INTERNAL_SESSION_ISSUER_SIGNING_PAUSED`. Rollout is gated by the `internal-session-issuer` flag. The issuer's keys are never visible to customer key APIs or usable for client authentication. A read-only Platform MCP tool, `get_internal_session_issuer`, reports the issuer's state and URL.
- f355401: Identity chaining tries a vendor's EMA providers in order until one succeeds. Providers that cannot serve, or that the endpoint's authorization server does not trust, are skipped, and a transient failure is retried briefly before the next provider, all within the request deadline. Organization admins set the order with `organizationRemoteSessionIssuers.setEMAProviders` (behind the `ema-providers` rollout); an empty order restores the endpoint's configured external issuer and stays possible with the rollout off. Speakeasy serves only vendors whose order names it, and only while the organization's sign-in enforcement is on. Issuer and identity-chaining reads report the order with each provider's availability.
- ebcffe1: Authorizing an MCP gateway no longer asks you to connect every service before you can approve it. The consent page shows how many of the gateway's servers are connected, a list of those servers, and a Give access button that works before any service is connected. The list opens by default when the gateway has five servers or fewer; longer lists start collapsed behind Show servers. Each server shows its status. A server that signs in through one service has its own Connect or Reconnect button in the list, which goes straight to the provider and returns to the list.
  
  Each server also has its own connect page, which lists only that server's services and has no separate approval, since connecting is all the server needs. It is where you manage a connected server, and where you connect a server that signs in through more than one service. When a gateway tool call reaches a server you haven't connected, or whose connection was rejected, the error includes a link to that server's connect page, which signs you in and goes straight to the provider. This applies to organization gateways and to gateways built in a project.
- d44bf33: Organization admins can turn the organization gateway off with the `organization_gateway_disabled` product feature. While it is off, `/mcp/gateway/<organization-slug>` and its sign-in routes answer 404 from the next request, `organizations.getGateway` reports `turned_off`, and the Platform MCP's `get_my_organization_gateway` tells members to ask an admin to turn it back on. The gateway stays on for organizations that never change the setting.
- 9ca2264: Every organization with one organization-wide authorization server now has an organization gateway at `/mcp/gateway/<organization-slug>`: one MCP URL that gives each person every MCP server in the organization they can use, across all projects. People sign in with their organization account, and the servers they see follow their access, so a granted or revoked server shows up or disappears on their next request. Servers keep their own sign-ins: the gateway's connect page lists the services behind servers in any project, and a server whose service is not connected yet reports that on its own while the rest keep working.
  
  The MCP Servers page shows a Connect all servers button with the URL when the gateway is available, `organizations.getGateway` reports the URL or why there is none, and the Platform MCP's new `get_my_organization_gateway` tool gives it to members. The delete preflight for an organization-wide authorization server now reports `withdraws_organization_gateway` when deleting it would take the gateway away.
- 7dd5f51: With directory sync on, a role's page now lists the directory groups and attribute values that give out the role, in place of the read-only member list, with links to IDP and SSO, where mappings are changed. A role nothing is mapped to says so and offers to map a group.
  
  The Platform MCP's role listing now names each role's directory groups and attribute values too, with how many directory users each matches; small counts are withheld, and a mapping whose group was deleted is flagged as removed.
  
  An MCP server whose identity is set to Manual now says "Manual" on its details pill, matching the setting, instead of "None".
- ad0aec0: Shadow AI folds into Security and Policy behind the `gram-shadow-ai-guardrails` flag: a Shadow AI policy in Guardrails with an Access, Scope and Review flow over the organization's whole scan target library, a Shadow AI targets tab, a Watchdog tile and a Risk Events category filter. `listAiScanTargets` now returns each target's access summary, and the Platform MCP's `list_ai_scan_library` reports each target's state, decision and rationale.
- edd2b05: Record the sign-in behind each MCP grant and check, before Speakeasy vouches for a user to another service, that the grant still traces to a current sign-in: not revoked, within the method's maximum age of when the user actually authenticated at WorkOS, made with the email WorkOS verified at that sign-in (a later profile email change waits for a fresh sign-in), still a member, not deprovisioned, on one of the organization's verified domains. Sign-ins are recorded only in the organization the user signed in to, and a grant is never minted from a sign-in an administrator, sign-out everywhere or deprovisioning revoked, including one still being recorded when the revocation landed. `auth.logoutEverywhere` ends every dashboard and identity provider session and revokes the user's sign-ins and the grants made from them; `organizations.revokeMemberSignIns` revokes a member's sign-ins and grants in the active organization only, and leaves their dashboard sessions alone; removing a member does the same where enforcement is on. Broad revocations also end the member's MCP grants that predate linking. A user's own sign-out is not audited as a member-access change. Revocations reach the token cache and WorkOS through a durable queue retried every five minutes. Making new links, evidence lookups, deprovisioning revocation and both revocation endpoints are behind the `sign-in-enforcement` flag, evaluated per organization; with it off nothing new is linked; links already made keep being honoured. Once a user has signed out everywhere, dashboard sessions issued before then are rejected whatever the flag says. Existing grants keep working and are simply not linked.
  
  Which sign-ins can back an assertion now depends on the method, each with its own maximum age: enterprise SSO (7 days); Google sign-in on a Google Workspace account that belongs to one of the organization's verified domains, or Microsoft sign-in on a work account in a tenant the organization pinned (24 hours); magic link (4 hours); and password sign-in, with or without a second factor (4 hours). Google and Microsoft evidence needs WorkOS to return OAuth tokens for those connections. Personal Google or Microsoft accounts never qualify. Every method is allowed by default. Limiting methods per organization and pinning Microsoft tenants arrive with the sign-in settings (AIM-551); until then Microsoft sign-ins do not qualify.
- 578545f: Unproxied MCP servers can now be added with URLs that only resolve or route inside the client's network, such as tailnet or VPN hosts. Clients connect to these servers directly, so Speakeasy no longer looks up or connects to their URL: creating one checks only that the URL is a well-formed http or https address, no default icon is fetched from the vendor's site, and the unused `unproxiedMcp.listTools` endpoint, which connected to the server to list its tools, is removed.
- 9915940: Warn before changing the user session issuer of an MCP server that already has one. Its connected clients must sign in again, and the new `userSessionIssuers.getAttachImpact` preview also says when the authorization server clients are sent to changes, so anything configured with it must be updated. MCP server settings now show the issuer URL, token endpoint, and resource of a shared authorization server, and the issuer picker marks issuers that share one.
- b9734d6: Show where a user session issuer's MCP servers send clients to authorize. Issuers now report their authorization server mode (one per MCP server, or one shared by the issuer), whether the shared issuer URL is pinned, and, for a shared authorization server, its issuer URL and token endpoint or why it is not served. Organization administrators can list project-specific issuers alongside organization-owned ones with a `tier` filter, read any issuer in the organization, and list the MCP servers attached to an issuer. Migration preflights now warn when consolidating changes the authorization server that clients and identity providers are configured with.

### Patch Changes

- d0d57c3: Require initial and updated direct agent policy grants to fit within both the configuring person's and current owner's effective permissions. Reject broader grants atomically with safe permission-limit guidance, while retaining independent credential checks and authorized policy deletion.
- bf0d83e: Plugin server entries and MCP install page metadata for a hosted MCP server now return both `toolset_id` and `mcp_server_id`, set to the same id, whether the record is stored under the toolset or its MCP server. Callers that read `toolset_id` keep working once hosted records move to the MCP server key. Remote, gateway and other non-hosted entries are unchanged. Platform MCP plugin reads keep the toolset's MCP slug for a hosted entry stored under its MCP server when the server has no endpoint. `addPluginServer` accepts an entry echoed from a read, with `toolset_id` and `mcp_server_id` both set to the same id. The Plugins page's server filter matches a hosted server whichever id a saved filter names.
- 9e9338d: Behind the `hosted-mcp-server-key-writes` rollout flag (off by default), hosted MCP plugin entries, install page metadata, and assistant attachments are saved under the toolset's canonical MCP server instead of the toolset. With the flag off, saves keep today's row shapes. Adding a hosted toolset to a plugin (directly, on toolset creation, or when MCP is turned back on) stores the entry under its MCP server. Saving install page metadata moves an existing toolset-keyed record onto the MCP server in place, keeping its id and environment configuration, and drops a duplicate MCP-server-keyed record beside it (the toolset-keyed record wins, as every reader already shows it). Saving an assistant moves its hosted attachments onto the MCP server, keeping their environments, so the assistant's runtime config is unchanged. Toolsets without a canonical MCP server keep the toolset key, and so do assistant attachments to a toolset with MCP off or no MCP slug. The `plugin:server_add` audit event for a wrapped toolset names the MCP server instead of the toolset. The Plugins page's server filter lists a hosted server once whichever key its entries use.
- ef64cd8: New remote session clients created by Auto-Configure, the install workflow or Platform MCP no longer store a copy of the discovered scopes; each sign-in requests what the MCP server asks for. Dynamic client registration still names those scopes, so providers that limit a client to its registered scopes accept them. Only scopes an operator picks are stored, and saving a client no longer rewrites scopes that were left unchanged. Resource-first scope resolution is now always on, so the `remote-session-live-resource-scopes` flag is removed, along with the warning that a client's scopes lose to its provider's scope override.
- 1588f36: The consent page no longer blocks "Give access" for MCP servers reached through enterprise-managed authorization. Those services have no token until access is given, so their tools can't be listed beforehand. When every service on the page uses identity chaining, none is connected, and there is no saved tool selection, the Tool access section says that tools load after access is given, and the connection starts with all tools available to the user. If every identity chaining check is refused, approval is blocked again.
- 4129078: Google Antigravity joins the CIMD known-client catalog and the Shadow AI scan target list. Presets-mode issuers now admit its client_id (`https://antigravity.google/oauth/client-metadata.json`), and device agents now detect the Antigravity macOS app by bundle ID (`com.google.antigravity`) and the Antigravity CLI by its `agy` binary and `~/.gemini/antigravity-cli` config directory.
- 51e7eb5: The toolset API's MCP hosting inputs are deprecated: `mcp_enabled`, `mcp_slug`, `mcp_is_public`, `network_access_mode` and `custom_domain_id` on `toolsets.update`, plus `toolsets.setUserSessionIssuer` and `toolsets.checkMCPSlugAvailability`. They still behave as before for this release. Use `mcpServers.update`, `mcpEndpoints.create`/`mcpEndpoints.update` and `mcpEndpoints.checkSlugAvailability` instead; note the endpoint check is scoped to one domain and returns true when the slug is available. The OpenAPI document and SDK mark them deprecated, and the server logs a warning with the caller's user agent when a request uses them.
- 8324479: `mcpEndpoints.update` can now change the address of a hosted MCP server's endpoint. It applies the same rules as changing the toolset's MCP slug or custom domain and keeps the toolset in sync. Creating a second endpoint for a hosted server, or deleting its endpoint, is still rejected.
- 156ba4c: `mcpServers.delete` on a toolset's own hosted MCP server (id equal to the toolset id) now disables it through its backing toolset, as turning MCP off on the toolset does, instead of rejecting the call; other toolset-backed servers are still deleted. The server stays listed as disabled and keeps its endpoint, so it can be re-enabled at the same address; a custom domain root is released as on any disable. The server page no longer offers Delete for hosted servers.
- 3b1cc16: `mcpServers.update` accepts hosted MCP servers: name, visibility, user session issuer, tool filtering group and network access mode are written through the backing toolset, so the toolset and the server stay in step. Toolset updates no longer touch a deleted toolset that shares the slug. The server page keeps a hosted server's visibility controls (status, availability switch, Danger Zone) read-only, and the command palette re-enables a public hosted server as public.
- 855faca: Migrating an organization's user session issuer now moves each hosted MCP server through its toolset, like a toolset save, and records the server change in the audit log. A hosted server that has drifted from its toolset keeps the previous issuer-only update, so the migration never changes a server's URL, name or plugin entries.
- b9747bb: Federated login now completes for MCP servers whose issuer opts in with `use_authentication_host`. The browser stays bound to the consent page on the authentication host, upstream logins return there, and sign-ins started on the MCP host, such as connecting from the dashboard, move to the authentication host first. A sign-in in progress when an issuer turns `use_authentication_host` on or off must be restarted.
- 5b0bcf4: On the consent page, a service connected through identity chaining that connects once access is given now reads "Automatically connects when you give access" instead of "Ready to connect after authorization".
- 5b0bcf4: On the consent page, when tools load after access is given, the button that loads them now reads "Load tools" with a short explanation, instead of "Retry", which looked like an error.
- 9d280a0: Identity provider setup failures now name a next step — wait and retry, verify a domain, or contact support — instead of a generic "failed to generate WorkOS admin portal link". The setup wizard also says when it could not read your setup status, rather than showing every step as not set up.
- 3d95f68: After a compromised-key replacement, the issuer's JWKS shows the new key on every server within about a second, and a vendor's rejection of an assertion signed by a recently published key is no longer cached. When every EMA provider fails and one asks for reauthentication, the client gets the reconnect challenge. Sending more than 10 EMA providers returns a readable error.
- 0d64dd8: Sign-ins through a gateway now request the scopes of the member MCP server the connection is for, discovered the same way as a sign-in to that server directly, instead of falling back to the identity provider's whole scope list. As with direct sign-ins, the member's scopes now take precedence over a provider's scope override. The consent page shows the same scopes.
- 9238b7f: Add `-move-dependents` to the hosted MCP wrapper backfill. It re-keys toolset-keyed MCP metadata and plugin members onto each toolset's canonical MCP server in place, and moves assistant toolset attachments to assistant MCP server attachments under the same id. When a server-keyed twin exists, the toolset-keyed row wins: the twin is removed in the same transaction and its full contents are recorded for rollback. Rows whose toolset or project is deleted (`orphaned`) and assistant attachments the assistant runtime does not dial are reported instead of written. Applying it requires `-report` and `-readers-cut-over`, which confirms AIM-16 phase A (dual-key readers) and phase B (writers switched to the server key) are both fully deployed, and writes a journal entry per row, synced before each commit.
  
  Every `-apply` now refuses an existing report path. The backfill stops on transient database errors instead of reporting them as Sync refusals, and records its audit entries without publishing audit webhook events. Audit loggers accept `audit.WithoutOutbox()` for operator backfills.
- 547c8c3: Prompt injection policies keep the production prompt-injection detector when an organization runs the fine-tuned risk model, in every engine mode; the model's prompt-injection verdict is recorded for comparison only.
- 2f329a3: An organization admin who signs in to an organization that already exists from another Speakeasy product now starts the same 14-day enterprise trial as a new signup. Those organizations previously stayed behind the book-a-demo gate, because a trial was only armed when the account had no organization yet. A member cannot start the trial. An organization that already has a trial, is on a paid tier, or was created as a prospect still follows its existing path.
- f82dc6f: Add storage for Speakeasy sign-ins and link MCP grants to the sign-in that created them, so revoking a sign-in can revoke its grants.
  
  Also record the evidence that decides which sign-in methods may back a signed assertion (the social identity provider's managed domain and tenant), and let each organization limit those methods on its issuer. Sign-ins also keep the email WorkOS verified and when the user actually authenticated, issuers can pin Microsoft tenants, and revocation deliveries gain leases and backoff.
- 991d279: Organization admins can enable Enterprise Managed Authorization from Speakeasy's own page under IDP and SSO › Identity providers. Its card there summarizes the issuer's status and URI and opens the page, which has separate sections for status, the issuer URI to register with supported services, signing keys (rotate the key routinely, replace a compromised key, or finish setting up a new one after a key was withdrawn), and disabling it with an explanation of the effect. If a replacement key can't be set up, the page says so instead of reporting success. The issuer now also checks that it belongs to the deployment serving it before it signs or can be enabled. Audit log entries for the issuer and its keys link to the Speakeasy provider page, and the page keeps checking for a rotated key's automatic activation.
- efe468a: Remote MCP sign-ins no longer add `openid`, `email`, `profile` and `offline_access` to scopes an operator set. A client's scopes, a pin on an MCP server and a provider's scope override are requested exactly as set. A scope set an MCP server challenges with gains only the standard scopes that server advertises, and advertised scope lists are requested as published. Providers that advertise those scopes but refuse them for a given app no longer fail sign-in with `invalid_scope`.
- c30c169: Bound workload operations by the assigned agent owner's live permissions, in addition to the session's approved access and the agent's current policy. Existing workload sessions and configured Assistant triggers lose access when their current owner loses permission; restoring permission cannot exceed the session's approved access or the agent policy.
- 3d95f68: The Platform MCP `get_xaa_readiness` tool lists a vendor's EMA providers in order with each one's availability, and reports identity-chaining readiness for vendors whose order names the Speakeasy issuer and for organizations without an Okta connection while the `ema-providers` rollout is on. Okta resource connection details are still reported when every provider is external and the organization has an Okta connection.

## 2.23.0

### Minor Changes

- 7bba475: Uploading a new version of an OpenAPI source now starts with a review of what it changes for your MCP servers. The review lists breaking changes and changes that need a look, such as removed tools, new required inputs, and new or removed credentials. It also shows which MCP servers use the source and how many of their tools are affected, all before anything deploys. Two new deployment endpoints back this: `deployments.evaluateOpenAPIv3` compares an uploaded document with the deployed version without deploying it, and `deployments.evaluation` compares a deployment with the one before it.
- cc470a8: Start a new risk policy from a use case or a plain-language description: pick a use case from the catalog, or describe the risk and review the drafted policy before the wizard opens prefilled. The Platform MCP can list the use cases, suggest a policy from a description, and create a policy from a use case.
- 5976f84: Add `remoteSessions.getServerIdentityImpact`, which previews the MCP servers and gateways a client binding change on a user session issuer would affect, across every project in the organization for an organization-level issuer. Each server is classified as repoint, clear or resignin from the clients its own project can see, and each gateway as client_removed when it loses a provider client. The preview applies the same refusals as the commit, including the refusal to bind or unbind an organization-level client on an organization-level issuer, and treats clients of a deleted provider the same way. It requires the access the change itself needs. Servers the caller cannot read are only counted, and when the change touches an organization-level client every unreadable server on the issuer is counted.

### Patch Changes

- fd07403: Agent Identity management, agent API keys, agent selection during MCP authorization, workload sessions, and assistant workload identity are available to every organization instead of being gated behind rollout feature flags.
- f442e67: The enabled MCP server count behind the billing meter, the usage display and first-server auto-enable reads hosted servers from their `mcp_servers` wrapper, falling back to the toolset flag for a hosted server that has no wrapper yet. Counts are unchanged while a wrapper matches its toolset, which every write keeps true.
- 79569cf: MCP install page metadata for a hosted server is found whether its record is keyed by the toolset or by the toolset's canonical MCP server, so the install page, the MCP runtime, and plugin generation keep working once records move onto the MCP server. Saving metadata updates the existing record under its current key and never creates a second one. `setMcpMetadata` accepts `mcp_server_id` alongside `toolset_slug` when it is that toolset's canonical server, and `exportMcpMetadata` accepts `mcp_server_id` (its `mcp_slug` is now optional).
- 14cb358: Plugin publishing now reads hosted MCP plugin entries through one path, whether an entry is keyed by its toolset or by the toolset's own MCP server. Entries keep their published URLs under either key. A hosted MCP server keyed by its server now also carries the toolset's environment headers. A plugin can no longer hold the same hosted MCP under both keys. Renaming a toolset now renames its plugin entries, and deleting a toolset now removes them. The dashboard shows a hosted MCP's plugin entries under either key.
- 8554a57: Assistants resolve hosted (toolset-backed) MCP servers attached either way through one path, so a server is never dialed twice. Responses keep listing hosted servers under `toolsets`. A hosted server sent by its server slug in `mcp_servers` is attached, and the onboarding agent's `attach_mcp_server` accepts a `toolset_slug`, with `attach_toolset` kept as an alias.
- 051c962: Add storage for an organization's Speakeasy enterprise-managed authorization issuer and for which identity providers each downstream vendor may use, in order.
- 5976f84: Recheck shared identity binding permissions after acquiring mutation locks. Keep the identity chaining client selector fixed while a change is pending, and clarify the warning when removing the last upstream provider.
- 5976f84: Identity chaining preparation now reports `manual_setup_required` for public clients (`token_endpoint_auth_method` `none`), since ID-JAG redemption is limited to confidential clients. `attachUserSessionIssuer` and `detachUserSessionIssuer` now refuse to bind or unbind an organization-level client on an organization-level user session issuer from a project, as the identity commit already did, because that binding is shared by every project's servers.
- 5976f84: Identity chaining client registration always requests the JWT-bearer grant. When the provider's metadata advertises `authorization_code` (and a `code` response type), it also sends `redirect_uris` (the remote login callback), `response_types: ["code"]`, `authorization_code` and, if advertised, `refresh_token`; providers that support only JWT bearer get a JWT-bearer-only registration as before. The callback origin is recorded on the new client like interactive registrations. Providers that require redirect URIs accept the registration, and the client can complete the one-time owner approval some providers require through a normal sign-in. When a provider's registration response omits its grants, the binding stays "unknown grants" and the remediation now tells the administrator to check that the client allows JWT-bearer (and any owner approval) before confirming its grants.
  
  Logs now include the provider's `error_description` for failed identity chaining exchanges and redemptions, and the `error` and `error_description` of rejected registrations, sanitized and capped. This text is never returned in API responses or written to audit rows.
  
  Token endpoint calls for identity chaining and client credentials, and identity chaining registration, send a `Speakeasy-Gram/1.0` User-Agent. The remote MCP proxy still forwards the caller's User-Agent and sends `Speakeasy-Gram/1.0` only when the caller sent none.
- 63adea1: The Project Assistant now uses the latest built-in instructions in projects where it was set up earlier, so it refers to the platform as Speakeasy. Instructions that a project has edited are kept.
- a789039: Streams skip the lake consumer when Pub/Sub is emulated and no lake bucket is mapped, so preview environments start instead of exiting.

## 2.22.0

### Minor Changes

- 008a91f: All federated sign-ins now use a per-client redirect URI, `/mcp/idp_callback/{clientID}`, that binds each authorization response to its issuer (RFC 9700 section 4.4.2). This makes federated sign-in work with identity providers that do not return the RFC 9207 `iss` authorization response parameter, such as Okta's org authorization server. A provider that advertises `iss` support, in discovery or through the issuer's `authorization_response_iss_parameter_supported` setting, must still return a matching `iss`. Existing federated identity provider apps must register the new redirect URI, which organization-owned remote session clients now report as `federated_callback_url`. The shared `/mcp/idp_callback` serves only WorkOS; a misrouted federated callback is rejected without spending the login state. Issuer migration is refused while a client of the source issuer is a user session issuer's trusted sign-in client. Okta identity provider connections now report their `remote_session_issuer_id`.
- 2baba61: Identity chaining changes are now audited on the remote session client. A binding becoming ready on a client records `remote-session-client:enable-identity-chaining`, changing the requested scopes while it stays ready on the same client records `remote-session-client:update-identity-chaining-scopes`, and a ready binding leaving the client (unlinked, moved to another client, or no longer ready) records `remote-session-client:disable-identity-chaining` with that client's `client_id`. Each entry carries the binding, the user session issuer, the remote session issuer, the resource, the generation, the binding state, and the requested scopes (plus the previous scopes for a scope change). The entries are written in the same transaction as the binding change, and only a user actor carries an email display name, for these entries and for the client a dynamic registration creates.

### Patch Changes

- 4c811b0: The admin command palette lists enterprise organizations first, then pro and pay-as-you-go, then free, then any other account type. The organization list and the staff Admin MCP `find_organizations` tool accept the same `account_tier` sort.
- 3ffc9d0: Risk policy details load immediately. The obsolete analysis-progress counts are removed, including `risk.getPolicyStatus` and the "View Progress" panel.
- 1776c08: Keep a hosted toolset's own MCP server and the gateway members on the same toolset apart. Platform MCP diagnostics, server health charts, and hosted overview metrics exclude member traffic from the canonical server, which also owns the toolset's plugin entries. Role delivery adds the canonical server once, falling back to one addressable alternate only when the canonical server is enabled but has no live endpoint, and keeps entries it already delivered. Adding the canonical server as a gateway member is now rejected.
- 2baba61: The MCP consent page marks a service whose access identity chaining is configured to supply as "Managed by your identity provider", with an optional, de-emphasised "Use a separate sign-in instead" action, and a configured service counts toward enabling "Give access" because the runtime obtains its access on first use; an interactive connection still takes precedence. The page now checks the chained exchange in the background: a card with a usable stored credential renders "Connected through your identity provider" straight away, and otherwise the page runs the exchange with a short timeout and settles the card in place as connected (counted in the "n of m connected" summary, with the credential stored for the first tool call), rejected (a generic message naming the service and a primary "Connect" for a separate sign-in), or unknown (the neutral copy). Provider error details never reach the page, and without script the card keeps the neutral copy and its fallback. A card is marked only when exactly one ready binding serves the upstream through that card's authorization server, never when the bindings are ambiguous or the card's existing grant cannot be routed, and a lookup failure leaves the card unmarked instead of failing the page. On gateway endpoints a card is marked only when identity chaining serves every gateway member that uses its authorization server.
- 56218c5: Explore and widgets can draw a **Stacked bar** and a **Stacked area** chart, which show what made up a total rather than how each series moved. A stack needs a Group by; without one it is drawn as the plain bar or area it is and says so. It stacks one measure that adds up, a count or a sum, since its bands are a total. When a breakdown has more series than fit, the smallest are stacked as one **Other** band so the height is still the real total, and the tooltip gives each bucket's total.
- af578ee: The Dashboards page lists the dashboards Speakeasy ships with the product, marked **Speakeasy-built**, beside the project's own. One opens read only at `/dashboards/builtin/<slug>` under the shared filter bar, with every card answering within it, and **Duplicate** makes a project dashboard from it, with a saved widget per card, that can be laid out and changed like any other. The first is **MCP & Tools**: what the agents called, how often a call failed, and who was calling.
- e022baf: Agents can list, read, save, duplicate and delete a project's Explore widgets through the Speakeasy Platform MCP. `list_widgets` and `get_widget` show each widget's query, chart, whether it still works and the dashboards it is on. `save_widget`, `duplicate_widget` and `delete_widget` preview first and commit only on confirmation, naming the version they read, so an edit made in the dashboard meanwhile is never overwritten; a delete reports which dashboards lost the widget. Permissions match the dashboard: any project member can create and duplicate widgets, and a widget can be updated or deleted by its creator or by someone with write access to the project. The tools need Explore switched on for the organization and serve external users only.
- 827cf06: Agents can list, read, create, lay out, filter, duplicate and delete dashboards through the Speakeasy Platform MCP. `list_dashboards` and `get_dashboard` read a project's dashboards and the Speakeasy-built ones; `save_dashboard`, `duplicate_dashboard`, `delete_dashboard`, `edit_dashboard_layout` and `save_dashboard_filters` preview first, then commit once confirmed against the version last read, with the same permissions, grid rules and audit trail as the Dashboards page. Speakeasy-built dashboards stay read-only: duplicate one to change it.
- 43db572: Hosted MCP server traffic now records the MCP server and endpoint it was served through on tool call and resource read logs, usage events, analytics events, request logs, and the tool call and request duration metrics.
  
  Legacy hosted requests also attribute unambiguous server identities without changing authorization, and remote tool-call and resource-read usage events include their fronting server identity. Hosted tools-list analytics emits the shared `mcp_server_tools_list` event alongside the existing `mcp_server_count` event for compatibility; analytics consumers should select one event rather than sum both.
- 2baba61: Identity chaining no longer sends OpenID Connect scopes (`openid`, `profile`, `email`, `offline_access`, `phone`, `address`) in the ID-JAG token exchange, because Okta rejects them. A client whose scope came from the issuer's discovered `scopes_supported` now chains with only its resource scopes, or with no `scope` parameter when none remain, in which case the ID-JAG may carry no scope or only scopes from the configured set. When scopes are requested, the ID-JAG must carry exactly that set: one that omits its `scope` claim fails with `scope_policy_denied` and one that carries only some of them fails with `insufficient_scope`, so an omitted token scope is never recorded as granted on the ID-JAG's behalf. An ID-JAG whose audience is the resource authorization server's issuer is accepted alongside an administrator-confirmed audience. When the resource authorization server's token reports a scope that lacks a requested scope, the server still rejects it and now logs the requested and granted scope names at warning level.
- 2baba61: Platform MCP readiness now judges MCP servers that identity chaining serves the way the MCP runtime does. When a user has no interactive session for such a server, including when no interactive client is attached, `get_mcp_readiness` reports `ready` with `identity_chaining_active` evidence once the user holds a usable chained credential, and otherwise keeps reporting that authorization is needed with `identity_chaining_configured` evidence instead of `upstream_authorization_required` or `no_valid_authorization`. `get_my_mcp_connection_status` reports the server as active with reason `identity_chaining` when the user holds a usable chained credential, and otherwise reason `identity_chaining_configured` with next action `use_mcp`; an active interactive session the provider rejected still reports reauthorization, since the runtime forwards it rather than chaining. With several interactive clients for the server, identity chaining is consulted before reporting `multiple_authorization_clients`. A stored chained credential that no longer decrypts counts as unusable. Neither surface requests a token.
- fd1b58c: Hosted MCP requests served through the legacy toolset slug lookup now carry the toolset's canonical MCP server when it has one, so kill switches (evaluated fail-closed, as on the endpoint path) and server-scoped risk policies on prompts/get and resources/read apply to them. Each fallback request is logged with its entry point, toolset, project, request host, canonical-server presence and custom domain state.
- b481b2d: The Okta setup checklist now says that the AI agent's linked app is the app people use to sign in to Speakeasy. After the agent is registered and linked, you record the agent ID, then a new **Add the agent's public key** step has you use Set up Okta sign-in, paste the public key it shows in the agent's Credentials and click Activate, before activating or editing the linked app, because Okta rejects changes to the linked app until the agent has a public key. The step notes that rotating or publishing a new key means pasting it in Okta again, and that setup needs customer-managed encryption keys and a Google Cloud KMS key. The activate step then adds the Authorization Code and Refresh Token grant types and the sign-in redirect URI. It also says that people who sign in through Okta must already exist in Speakeasy through directory sync (SCIM).
  
  The checklist's first Cross App Access connection step now says, in the same words as the dashboard's notice, that each vendor must also enable enterprise-managed authorization in its own admin console and trust your Okta issuer, with Linear as the example. Many vendors require an Enterprise or SSO plan, and Speakeasy cannot do this step for you.
- b481b2d: The Platform MCP `get_xaa_readiness` tool now also reports the organization's Okta sign-in setup in `okta_sign_in`: whether the AI agent's linked app is registered as the sign-in client and ready, the active public key (JWK, public members only) to paste in the agent's Credentials in Okta and Activate, the sign-in redirect URI, which organization sign-in issuers trust it or still trust a previous agent's client, the next sign-in step, and the first Okta setup checklist step not yet confirmed (skipping steps Speakeasy cannot observe once its side is done). Several clients claiming the agent ID report a distinct `resolve_duplicate_sign_in_clients` step instead of picking one. It stays read-only and organization-admin only; setting up sign-in still happens in the dashboard because it needs a signing key choice and a confirmed trust change.
  
  Recording an AI agent ID that is the connection's own service app client ID is now rejected.
- db650a3: Migrate prompt injection scanning to a cascade that sends Jev candidates at or above 50% probability to Sonnet 5.5 for confirmation using up to five conversation messages. Role-play and "act as" requests count as content requests unless they also try to override the agent. When Sonnet 5.5's safety classifier refuses a candidate, Opus 4.8 confirms it instead.
- daf0a70: Editing a Shadow MCP policy no longer fails with "cannot change the sources or action of a shadow mcp policy with a disposition". A `block_all` policy — the default, and what every policy the dashboard creates stores — can once again turn its Shadow MCP detector off or move off the Deny action, exactly as the policies that predate the disposition field always could; the server now retires the policy's allowed-server grants along with the posture instead of leaving them behind. An `allow_all` policy still cannot, because its blocked-server list would have nothing left to enforce, but the editor now pins its detector and action up front with the reason, and the remaining server-side rejections say which part of the edit was refused and what to do instead. The Platform MCP `update_risk_policy` tool follows the same rule: a `block_all` policy's patch may turn off `shadow_mcp` or move off the Deny action and retires the policy's allowed-server grants with it, while an `allow_all` policy's patch is refused with the same explanation.
- 520d773: Shadow MCP admission no longer depends on hidden rollout flags: the project's enabled block policy is always enforced for user-supplied MCP servers, and an organization administrator's own write is recorded as the approval. When an administrator puts a server added by URL into a plugin, or widens a plugin's audience, from the Platform MCP or the dashboard, the server is recorded in Shadow MCP as approved for exactly the people who receive it, and the Platform MCP result reports that standing with a link to its page. The `platform-mcp-shadow-audience-enforcement` and `platform-mcp-direct-remote-distribution-disabled` feature flags are removed.
- 41d53fc: Resolve a toolset's MCP server to an enabled server before a disabled canonical wrapper, so the advertised hosted URL and minted session tokens target a server that serves.
  
  Keep the playground connection, session mint, and session management on the selected server's endpoint and issuer without reviving disabled canonical routes. Show explicit loading and failure states instead of reporting missing authentication or starting chat after connection errors.
- 2baba61: The Platform MCP `get_xaa_readiness` tool now reports an MCP server's identity chaining bindings (state, remediation, the configured scopes, the scopes actually requested after dropping OpenID Connect scopes, and whether chaining serves it, judged the way the runtime selects a direct or tunneled upstream) and the federated sign-in callback URL to register in the identity provider, including for clients with a recorded callback origin when no outbound origin is pinned. Every live binding for the upstream is listed. Preparing identity chaining checks organization administration before any other grant validation when it would change an organization-owned client's grants.

## 2.21.0

### Minor Changes

- fd61df4: A shared authorization server whose issuer is on the authentication host, pinned there or derived for an issuer that opts in with `use_authentication_host`, is now served on that host, giving platforms such as Claude Tag a token endpoint on a host that carries no MCP traffic. Until authorization, consent, and registration reach the authentication host, it serves only its metadata, token, and revocation endpoints and accepts only the workload grant, while MCP clients keep signing in through the per-endpoint authorization server.
- 8c561d4: `remoteMcp.getServerScopes` now needs only read access on the target MCP server and reports each client's `issuer_name` and `issuer_url` and whether the caller `can_pin`. In the dashboard, the pinned scopes picker is read-only unless you have edit access on every server sharing the URL, its status line names what sign-ins actually request when the pin does not decide, and in Settings › Identity members who can read but not edit the server see a read-only "Requested at sign-in" summary of the scopes the connected client requests.
- 1d425ca: Remote MCP servers behind a remote session client that holds its own upstream credential (`credential_owner = 'self'`) now reach the upstream with a token obtained through the OAuth client credentials grant, for every caller. Callers never see a connect step for such a client. When the upstream rejects the token, Speakeasy obtains a new one and retries once; if that also fails, or the token cannot be obtained, the caller gets an error naming the MCP server administrator (or asking for a retry during an outage) instead of a reauthorization challenge. A rejected client is flagged with `upstream_rejected_at`.
- 111327b: Remote session clients can now be created with `credential_owner: self`, meaning the client holds one upstream credential for itself (the `client_credentials` grant) instead of each caller connecting their own account. Using that credential when proxying requests comes in a later release. A `self` client needs a client secret or a key set, and an issuer with a token endpoint, which can be entered by hand without metadata discovery. Both create methods also accept `json_web_key_set_id`, so a `private_key_jwt` client can be created in one call.
- 7954081: A shared authorization server now accepts a workload grant that names no resource, as Claude Tag sends when its Resource field is left empty. The token it issues works at every MCP server of the issuer that the workload's assigned agent may connect to, and a server the agent may not connect to answers 403 `insufficient_scope` while the token keeps working elsewhere. A grant naming a resource still returns a token for that one server, and the Claude Tag guided setup now asks to leave Resource empty.
- 73d7328: Every hosted MCP server with an address now has its own MCP server record and endpoint from the moment it is created or cloned, instead of only after its network access is first edited. Every change to the hosted server (name, slug, enabled and public flags, custom domain, OAuth issuer, tool variations group, and enabling it by attaching it to an assistant) keeps that record and endpoint in step, and deleting the hosted server removes them along with their plugin, gateway, and assistant attachments. A hosted server whose custom domain was deleted no longer gets an endpoint recreated on that domain, and disabling a hosted server that was its custom domain's root route now clears that route.
- 9e9a4d6: Plugin assignments now carry an install mode for the device agent: `required` (installed, can't be turned off), `default` (installed, can be turned off) or `available` (off until the user turns it on). `setPluginAssignments` accepts `install_modes` per principal URN and keeps a principal's current mode when it is omitted. `agent.getPlugins` returns each plugin's `install_mode`, resolving overlapping assignments to the strictest mode, plus its display `name` and `description`. The observability plugin is always `required`.
- edf9273: Add project-scoped sensor and signal slugs for analytics and integrations. Accept optional slugs during creation and updates, default new slugs from display names, and expose slugs in all resource responses. Slugs remain reserved while a resource is soft-deleted. Platform MCP exposure remains deferred until signals intelligence is production-ready.
- 517d744: Add project-scoped Platform MCP sensor and signal discovery, atomic confirmed authoring, shared-definition updates, and metadata matching previews. Ship an authoring workflow with the Platform MCP plugin.
- edf9273: Add management APIs for reusable, project-scoped custom signals and sensors. Sensors support multi-label, exclusive-choice, and ordered-score modes, including incomplete drafts and atomic ordered-membership updates. The APIs include cursor pagination, project authorization, and transactional audit events. Deleting a shared signal detaches it from every sensor while preserving the remaining order; deleting a sensor preserves its catalog signals.
  
  This change provides configuration CRUD only; it does not execute classifiers or produce classification results.
  
  All configuration methods require the organization's `signals_intelligence` product feature for sessions and API keys. Disabled organizations receive a forbidden response; feature lookup failures fail closed.
- 56b0efe: The new `workloadIdentities.getCustomFlows` method serves the forms for trusting a platform the Access Hub catalog does not list: registering and editing a trusted platform, and allowing and editing access under one. Each form's title, description, button labels and fields come from a YAML file shipped with the server and are checked when it loads against the management API form they submit, so a form cannot offer a field its request does not accept or let the operator edit a value fixed at registration. The method requires `workload:read`.

### Patch Changes

- 18ce045: Let administrators take the Admin role off a server's use or management from the server's Team Access tab. Setting the Admin role to "No access" for using an MCP server used to fail with "blocking the Admin role would take this server away from every administrator". Only a block on viewing the server is still refused, because that hides the Team Access tab from every administrator and leaves nobody able to undo it.
- 0acd27b: agent_events rows are now classified and filled in the OTel transform step, so every consumer of the normalized record sees the same event type, identity, tool, outcome and usage columns, for logs and spans alike. The deprecated input_content and output_content columns are no longer filled.
- 76a2a59: Include required type and title fields in Claude plugin user settings so manifests with token or API-key prompts pass Claude Code validation.
- 4470b2a: When an identity provider create includes `authorization_grant_profiles_supported`, which the dashboard and admin forms send only for drafts built from discovery, the server now runs discovery itself on project, organization, and global creates and through server identity configuration. If every value the form submitted (endpoints, `jwks_uri`, documentation URLs, supported scopes, grant types, response types, auth methods, and capability flags) still matches the served document and its `jwks_uri` returns a valid public key set, the provider is recorded as discovered and stores the advertised authorization grant profiles. Fields the form left empty are filled in from the document. Before this, such providers were left undiscovered and did not appear in the Okta Cross App Access table. Creates that omit the field skip discovery. A mismatch, an invalid key set, or a discovery failure is logged and does not block the create. Project-owned creates now reject a taken slug before contacting the provider. Supported lists are compared as sets, a document found at the origin root is not recorded when it contributes any member, and discovery plus key-set validation is capped at about five seconds. When a create is not recorded as discovered, the submitted grant profiles are dropped. Identity chaining now treats a provider as eligible only when its metadata was discovered, and reports an undiscovered provider as needing metadata rather than as unsupported. Changing a provider's issuer URL clears its grant profiles and discovery record until the next refresh, and resets every discovered endpoint and capability the same edit does not restate. Server identity configuration picks the registration method (CIMD, dynamic, or manual) from the submitted form, not from fields discovery filled in. Federated sign-in applies the RFC 8414 default (`client_secret_basic`) when the provider omits `token_endpoint_auth_methods_supported`; an explicitly empty list admits no method.
- 7d3730b: Analytics queries, Explore and saved widgets can count the distinct values of a dimension with the `count_distinct` aggregation, so a tool-calls query answers how many different tools, servers, sessions or people were involved.
- 6827b5f: A `skills` analytics dataset, one row per skill invocation (a tool call that named a skill), so Explore, saved widgets and dashboards can rank skills and count the skills used. Its description says which producers report skills, since Codex and generic OpenTelemetry producers report none.
- fcf3bc8: The `mcp_server` dimension of the tool_calls analytics dataset now speaks the display names set in Hooks settings: two reported names with one display name group, filter and count as one server in Explore, saved widgets and dashboards, and the values picker offers the display names.
- 3d08fcc: The Platform MCP exposes the analytics query API: `describe_analytics_catalog` reads the datasets, fields, grains and limits a project's agent session data is queried through, `list_analytics_dimension_values` lists what a dimension holds in a window, and `run_analytics_query` runs a query in that vocabulary, so an agent can ask the questions Explore answers. The three tools are switched on by the same flag as Explore and refuse readably until it is.
- 3d08fcc: An ungrouped analytics query, rows at the dataset's grain, returns at most 200 rows. A grouped result keeps its 1,000-row ceiling, so time-series charts are unchanged. Describe and the Platform MCP catalog report both limits.
- 9b73215: Speakeasy now has one internal path for writing its own log records into the OTel pipeline, applying the same tenancy and validation rules as the `/otel/v1/*` ingest endpoints. This is internal plumbing: nothing changes for customers sending telemetry.
- 945d59e: Fix the people directory repeating a person on every page and never reaching the rest of the list when that person's most recent activity was Speakeasy-hosted (excluded) usage. Next-page cursors now carry the exact activity timestamp the page ended on; cursors issued before this change keep working.
- bd87570: Fix chat search pagination when a chat also has activity outside the selected time range or filters. Oldest-first paging could show the same chat on every page and never reach the rest, and newest-first paging could stop early. Next-page cursors now carry the exact start time the page ended on; cursors issued before this change keep working.
- 1378037: Platform MCP `get_mcp` now pages a server's tool list through `tool_cursor`, and returns `exposure_version` only on the page that completes the read, so a tool change can no longer be confirmed against a partly read list.
- f8820c1: Retrying a Platform MCP write that already committed now returns its stored result without spending the caller's rate limit, and expired idempotency receipts are swept hourly instead of being kept forever.
- 8298212: Platform MCP tools no longer return raw database or internal error text to the caller. Any tool error that its own handling does not recognise is now logged with its full cause and answered with the generic `feature_unavailable` refusal, on both the external endpoint and the project assistant.
- 179f66f: Add the `hosted-mcp-wrappers` migration command, which gives hosted MCP servers created before canonical wrappers existed their MCP server record and endpoint through the same sync every toolset edit runs, auditing the writes as a system actor.
- 4baa1d9: Mapping a custom domain root to a hosted MCP server no longer adds a second endpoint to it when the server is served at another address, which left later edits to that server failing. The root picker offers a hosted server only when it is already served on that domain.
- cde7a08: A hosted MCP server's own wrapper now takes precedence over other MCP servers built from the same toolset, such as gateway members. Publishing plugins no longer fails as ambiguous for a hosted server whose toolset also backs a gateway member once its network access has been edited. Legacy `/mcp/<slug>` tool calls are attributed to that server, and admin health counts those calls as its traffic.
- f4fe73e: Saving a legacy toolset no longer fails with a conflict when its hosted address or server slug is already held by another server. The toolset saves and stays in its legacy state; requesting a network access mode in that state still returns a conflict.
- 516a9d3: Exclude toolsets containing platform tools, including MCP-backed wrappers, from automatic plugin distribution. Remove proven automatic memberships when toolset contents change while preserving manual memberships, MCP access, and assistant execution.
- bd286a8: Strip Speakeasy-only headers from upstream interactions with remote MCP servers.
- 02e02cf: Risk events found in a prompt attachment, such as a spreadsheet, now show their context. The risk-only transcript returned nothing for these findings because they belong to the attachment rather than a message; it now windows around the prompt the attachment was sent with, and the finding drawer shows the flagged attachment beneath that prompt. The session's risky-only count includes those prompts too.
- edf9273: Expose validated CEL matching expressions on sensor creation, reads, and updates. Omitted expressions default to user messages.
- 111bf1f: Add Signals intelligence configuration management to the dashboard, with reusable signals, sensor modes, and ordered signal membership. The organization-level `signals_intelligence` product feature controls sidebar and command-palette visibility and direct page access. Read-only project members can inspect configuration; changes require project write access. Enable the feature in demo and local fixtures. Classification execution remains out of scope.
- 3d9795e: Show matching plugin links on Team Access role rows.

## 2.20.0

### Minor Changes

- 1ae1678: The Access Hub catalog now offers Claude Tag. Its card opens a page listing the access allowed under the platform, and **Register new access** opens a guided setup that asks only for the Anthropic organization ID, an agent and optional tags, then trusts the platform and allows every channel in that organization in one step. Catalog platforms and their setup steps are YAML files shipped with the server, validated when loaded, and served by the new `workloadIdentities.listPlatforms` method, which requires `workload:read`.
  
  The Claude Tag setup links to Claude Tag's federated access settings and to where the Anthropic organization ID is found, can create an agent inline (named Claude Tag by default), and walks through the two Anthropic console dialogs as a checklist: each console field with the value to paste or what to do, and a checkbox to tick off as the operator goes. Definitions place these rows with the new `checklist_item` block. The setup no longer warns that the access rule admits more than one identity, since the operator cannot change that for a catalog platform.
- 31aacf8: Staff can see every paying customer's estimated usage on one admin page. Customer usage, under Platform management, shows each customer's estimated cost over time in a grid of cards, bucketed by that customer's own billing cycle, with this cycle's spend, the change against the same point last cycle, and the product breakdown. Search, plan filter, sort, product selection, interval, and the cumulative toggle apply to every card and are kept in the URL.
- 1ae1678: The Access Hub's guided setup now shows the token endpoint, issuer and MCP host an external platform is pointed at. A dropdown lists every user session issuer in shared mode, at the organization level and in each project, by slug, and the values shown are that issuer's `/oauth/usi/{id}` authorization server. They come from the new `workloadIdentities.listTokenEndpoints` method, which requires `workload:read` and derives them exactly as the shared authorization server's own metadata does.
- 48217fd: Add `remoteMcp.getServerScopes` and `remoteMcp.setServerScopePin` so a remote-backed MCP server's protected resource scope pin can be read and set, including servers whose resource was never discovered. The pin is shared by every server in the project with the same upstream URL, so both endpoints require write access to all of them. The read reports what a login through each bound client would request now and whether the pin applies to it.
  
  Add a "Pinned scopes" picker under the connected identity provider on a Remote MCP server's Identity settings, showing whether the pin is used for that connection; it is read-only for organizations without resource scope discovery unless a pin needs clearing. Saving only header or pin edits no longer re-commits the connected client.
- 3ee542c: Organization admins can set a remote identity provider to send no scope instead of its whole supported list when a sign-in has no other scope source. The provider's Overview, Settings and the admin issuer and server health views show the setting. The issuer scope override is now chosen from a picker of the provider's supported scopes.
- ef793bd: Added `hooks.getStatus`, a project-read endpoint that reports whether hook telemetry is configured for the project: an active hooks-scoped API key bound to the project or organization-wide, or an enabled Anthropic inference hooks integration for the project. It reads configuration only and never hook traffic, so the dashboard can consult it on every policy edit.
- ddd2073: Okta connections installed from the Okta Integration Network can authenticate with a client ID and client secret. Admins can choose the installation method, submit credentials, and replace the secret from the dashboard. A pending connection can switch between the two methods until its client ID is submitted, reusing one signing key. Token acquisition respects credential revocation and preserves observed DPoP binding across worker restarts.
- dfe18bd: Rename the request headers and environment variables customers set to Speakeasy AI names. Every Gram name keeps working as a deprecated alias.
  
  - **Request headers:** the API accepts `Speakeasy-AI-Key`, `Speakeasy-AI-Project`, `Speakeasy-AI-Session`, `Speakeasy-AI-Chat-Session`, `Speakeasy-AI-Environment`, `Speakeasy-AI-Mode`, `Speakeasy-AI-User-Email` and `Speakeasy-AI-Device-Serial`, `-Hostname` and `-Environment`. Each is the canonical name of the `Gram-*` header it replaces, and wins when a request sends both. LiteLLM ingest also reads `speakeasy-ai-session-id` and `speakeasy-ai-agent-provider`, `-session-id` and `-turn-id` before the `x-gram-*` names.
  - **Hooks:** `speakeasy-hooks` reads every setting from `SPEAKEASY_AI_HOOKS_*`, for example `SPEAKEASY_AI_HOOKS_API_KEY`, and falls back to the matching `GRAM_HOOKS_*` name when the new one is unset. The plugin bootstrap reads `SPEAKEASY_AI_HOOKS_HOME` before `GRAM_HOOKS_HOME`. New credential caches go to `$XDG_CONFIG_HOME/speakeasy-ai/hooks-auth.env`; an existing cache at `$XDG_CONFIG_HOME/gram/hooks-auth.env` stays in use.
  - **Generated plugins:** Cursor, OpenCode and Codex plugins read the API key from `SPEAKEASY_AI_API_KEY`, and Claude Code plugins prompt for it under that name. These configs cannot fall back to another variable, so set `SPEAKEASY_AI_API_KEY` after the plugins update. Codex telemetry and the OpenCode LiteLLM attribution use the new header names.
  - **Install snippets:** the hosted MCP install page, the dashboard setup, hooks and LiteLLM pages, and the SDK samples show only the new names. The MCP install page uses `Speakeasy-AI-Environment` with `SPEAKEASY_AI_ENVIRONMENT` and `SPEAKEASY_AI_API_KEY`.
  - **Elements:** the `environmentSlug` option replaces `gramEnvironment`, which still works when `environmentSlug` is not set.

### Patch Changes

- ec301bc: Remote-session logins now request the scopes their protected resource asks for — the client's scope, else the resource's last challenge, else an operator pin on the resource, else the resource's live RFC 9728 `scopes_supported` — before falling back to the issuer's override or catalogue. The new order rolls out behind the PostHog organization flag `remote-session-live-resource-scopes`; with the flag off, the issuer's scope override still beats a client's own scope, as before. The issuer `omit_scope_fallback` setting and the resource scope pin have no API yet and are set via SQL.
- bceb491: Fix the Anthropic Compliance import missing messages added to a Claude chat after its first import. The importer treated `claude_chat_updated` activities as the signal that a chat had new messages, but Anthropic records that activity for metadata edits only (name, model) and the activity feed has no message-level activity, so a chat was imported once and never revisited. The `anthropic_compliance` schedule now walks the org-wide chat list ordered by `updated_at`, which Anthropic documents as the way to pick up chats with new messages, and window-polls the activity feed for `claude_chat_created` only to classify new chats as Claude web or desktop. Saving the integration now also probes the chat list, so a key without chat content access is refused at save time. Existing integrations restart from a bounded 24-hour window on their next poll; replays are idempotent.
- 3620759: Keep the Anthropic Compliance import running when one Claude chat's content is no longer retrievable. Anthropic answers 404 for chats hard-deleted through the Compliance API or by retention while the activity feed and the chat list can still name them. The importer now skips such a chat and reports it as unavailable instead of failing the whole poll, which previously stalled the integration on that chat and counted toward auto-pause.
- ca2a2c2: Bound batch risk scan inputs to 50 KiB when they are loaded, so one oversized message no longer fails its whole analysis batch.
- bf20d80: Claude Code installs now use one settings snippet instead of CLI commands. Pick Just me (`~/.claude/settings.json`) or My organization (managed settings). The snippet registers the marketplace under its exact name with `autoUpdate` on and enables the plugin, so plugins stay current with no manual step. The generated marketplace READMEs match, and the hooks setup dialog no longer uses the unsupported `plugins.required` key.
- 76a8acb: Serve the hooks@0.3.34 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 76a8acb: Serve the hooks@0.3.35 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- f03649f: The dashboard now lists tools for remote MCP servers on a custom domain when the upstream server sends its own CORS headers. Before, the browser blocked those responses and the Inspect tab showed "Something went wrong loading tools."
- 35b67b5: User-facing text now names the product Speakeasy instead of Gram across the dashboard, admin dashboard, CLI help and output, server error messages, consent pages, MCP server info, and API descriptions. HTTP header names, environment variables, package names, and code identifiers are unchanged.

## 2.19.0

### Minor Changes

- 432302c: Agent Sessions now shows who an assistant session ran as and on whose behalf. The assistant name links to the agent identity it acts as, or to the assistant when it has no agent identity, and the member it acted for is shown and linked next to it, in both the session list and the session header. Session owners in the list are now clickable. Chat listings and `loadChat` return `assistant_agent_id` for assistant sessions backed by an agent identity.

### Patch Changes

- 9a02108: Rename Gram Functions and the CLI's settings to Speakeasy names. Every old name keeps working as a deprecated alias.
  
  - **SDK package:** the Functions SDK is published as `@speakeasy-api/functions`. Its main class is `Functions`, and the MCP helpers are `fromFunctions` and `withFunctions`. `Gram`, `fromGram` and `withGram` stay exported as deprecated aliases of the same objects. `@gram-ai/functions` depends on `@speakeasy-api/functions` at the same version and re-exports it, including the `/mcp` and `/build` subpaths and the `gf` command, so existing imports are unchanged. New projects from `speakeasy functions init` and `@gram-ai/create-function` use `@speakeasy-api/functions`. The `@gram-ai/create-function` template is now `--template functions`, and `--template gram` still works.
  - **Project files:** projects default to `speakeasy.config.*`, a `src/functions.ts` entrypoint and a `speakeasy.deploy.json` deployment file. `gram.config.*`, `src/gram.ts` and `gram.deploy.json` are still read when only they exist, with a one-line note for the old config and deployment file names. Builds write `dist/functions.zip` and remove a `dist/gram.zip` left by an older SDK. `speakeasy push --config` is now optional.
  - **Environment variables:** `SPEAKEASY_AI_API_KEY`, `SPEAKEASY_AI_API_URL`, `SPEAKEASY_AI_SITE_URL`, `SPEAKEASY_AI_ORG`, `SPEAKEASY_AI_PROJECT`, `SPEAKEASY_AI_PROFILE`, `SPEAKEASY_AI_PROFILE_PATH`, `SPEAKEASY_AI_LOG_LEVEL`, `SPEAKEASY_AI_LOG_PRETTY` and `SPEAKEASY_AI_FUNCTIONS_SDK_VERSION` win over their `GRAM_*` names in the CLI, which prints one deprecation line per run when only a `GRAM_*` name is set. The SDK reads `SPEAKEASY_AI_CLI_PATH` and `SPEAKEASY_AI_DEV` before `GRAM_CLI_PATH` and `GRAM_DEV`. Plain `SPEAKEASY_*` variables, which belong to the Speakeasy SDK generator, are never read. Functions that opt in to the caller's email receive it as `SPEAKEASY_AI_USER_EMAIL` as well as `GRAM_USER_EMAIL`.
  - **CLI profile:** the default profile file is `$XDG_CONFIG_HOME/speakeasy-ai/profile.json` (`~/.config/speakeasy-ai/profile.json`). Until it exists, the CLI reads `~/.gram/profile.json`, and the first save copies your profiles across without deleting the old file. `speakeasy auth clear` empties both.
  - **CLI text:** help, errors and prompts no longer mention Gram, and help lists only the `SPEAKEASY_AI_*` variable names.

## 2.18.0

### Minor Changes

- 396924e: The MCP server Team Access tab gains a Check access section: pick an organization member to see whether they can connect to, view, and manage the server, and which rules decide it. The new `access.explainResourceAccess` endpoint returns the decision from the same evaluation as runtime enforcement, naming each rule's source, whether it is blocked or overridden, and the directory role mapping behind a role for organization admins.
- 0c87be8: Hosted MCP servers (`/mcp/{slug}`), MCP gateways, agent gateways (`/agent-mcp/{agentID}`), and platform toolsets (`/platform/mcp/{toolsetSlug}`) now serve MCP protocol revision `2026-07-28` alongside the earlier revisions. A request declaring `2026-07-28` gets that revision's behavior: `server/discover` instead of `initialize`, spec-mandated HTTP statuses for protocol errors, and no session ids. Clients that negotiate an earlier revision at `initialize` see no change. A notification declaring an unsupported protocol revision is now refused with HTTP 400 instead of being acknowledged. Platform toolset errors raised before a request is dispatched, such as a missing token or an unknown toolset, are now JSON-RPC error responses. MCP gateway responses no longer carry an `MCP-Protocol-Version` header, which no revision defines on responses.
- 36a200f: Assistants have an Identity tab. An assistant without an agent identity can be set up from it, either with a new agent you name or with an existing agent of the project that you own or can authorize. The tab links to the assigned agent. Deleting an assistant withdraws its trigger workload identities and leaves its agent in place, to be managed like any other agent. The upgrade endpoint and the Platform MCP upgrade tool accept the same agent choice.
- 1a1da25: Add dedicated `assistant:read` and `assistant:write` permissions. Grants can cover every assistant, every assistant in selected projects, or a single assistant, and agent policies can hold them too. Admins keep full assistant access and members keep read access by default; `project:*` grants no longer open assistants.
- 33d333c: In organizations where agent identity credentials are enabled, new assistants get their own dedicated agent, which starts with access to every MCP server and skill in the assistant's project and to administering that assistant, and can be renamed, transferred, or narrowed like any other agent. Existing assistants keep their current behaviour until an administrator explicitly upgrades them with the new upgrade endpoint or Platform MCP tool. API keys and OAuth credentials that act for a user can still create and upgrade assistants.
- c5f5fd1: Persist Claude Tag message participants independently of session ownership, resolve them through the Slack directory, and show their session rollup. Recognize standing-owner deliveries and retain Claude Tag classification across ambiguous source reports. Persist and display parent/subagent relationships and Slack channels. Detect nonce-prefixed channel wake deliveries regardless of the reported source.
- a51a8db: Add the `dashboards` service: a project's layouts of saved widgets on a 12-column grid. Any member can create a dashboard, lay out its cards (each chart type has a minimum size), place or remove saved widgets, and save the date range and filters it opens on; editing or deleting someone else's needs project write access. Widgets are linked, not copied, so editing one changes it on every dashboard. Duplicating a dashboard copies its widgets into new saved widgets, so the copy is independent. Every change is audited.
- ca8de79: Keep each organization's emailed links on its own host. Invitations, setup and access request emails, trial and billing emails, weekly usage summaries, and custom domain health alerts now build their links from the organization's recorded default host instead of the site URL. Organizations with no recorded host use `GRAM_LEGACY_DEFAULT_HOST`, which defaults to the site URL, so they keep their current links when the canonical host moves. `GRAM_NEW_ORG_DEFAULT_HOST` records a default host on organizations created from now on; empty records none. The worker and admin server now also read `GRAM_PLATFORM_HOSTS` to re-check recorded hosts.
- 53c0436: Send people to their organization's own host. When an organization's recorded default host is a different platform host from the one a login finishes on, the login callback now sends the browser on to sign in on that host, keeping the page they asked for. `auth.info` also returns `active_organization_dashboard_url` when the active organization lives on a different platform host from the request, so the dashboard can move an existing session there. Organizations without a recorded host, custom domains, private network ingress, and support or impersonation sessions are never moved.
- 136ac53: Clicking a Risk Events row opens a detail drawer for every finding kind, including MCP findings. For MCP findings it shows the call path, and with chat:read the full scanned tool-call payload with each finding highlighted in place. Payload reveals are audited.
- 1cf9faa: A widget now says which dashboards it is placed on, in `widgets.list`, `widgets.get` and the result of an update, so an edit can warn where it will reach. Deleting a widget takes it off every dashboard it was on; the dashboards stay.
- c1cef83: Widgets and Explore now use the dashboard's date presets (15 minutes to 90 days), and Explore's Window control is the dashboard's date picker. Widgets saved with "24h" still open, as "1d". A page that places widgets uses the shared filter bar, configured to show only the catalog fields it names, and every widget on it answers within that bar:
  
  - The page's date range replaces each widget's own window, and the buckets follow it.
  - Page filters are ANDed with each widget's own filters, and a card names any page filter its dataset cannot apply.
  - Dragging across a time chart narrows the page.
  
  Open in Explore shows exactly what the card showed.

### Patch Changes

- 454d44b: Add Vercel Connect connectors wildcard to CIMD known clients.
- 2bc22b4: User session issuers in shared mode serve one OAuth authorization server at `/oauth/usi/{id}` for all of their MCP servers. Clients name the MCP server they want with the `resource` parameter, and each access token is bound to that one server. The MCP servers' protected resource metadata names the shared authorization server, while their existing per-server authorization servers keep working. Issuers in the default per-endpoint mode are unchanged.
- c1ac8ef: When a remote MCP server's protected resource metadata is rejected, the recorded reason now names the resource the document claimed or the location it was read from.
- c3135eb: Add `scope_override` to `remote_protected_resources`, the per-server operator pin for the scopes a login requests, and `omit_scope_fallback` to `remote_session_issuers`, the org-admin setting to send no `scope` instead of the authorization server's whole list. Nothing writes or reads either yet.
- 5110638: Remote MCP servers now record the OAuth protected resource metadata discovered for their URL, including the scopes the resource advertises and the scopes its authorization challenges ask for.
- e93d0a1: Add the `remote_protected_resources` table, the permanent home for a remote MCP server's RFC 9728 protected resource metadata: its advertised scopes, authorization servers, display members and the last `WWW-Authenticate` scope challenge. Nothing writes to it yet.
- 315511f: The Okta connection form accepts a pasted Admin Console address, and the Okta setup instructions match the current Admin Console, including each server's issuer for enabling Cross App Access.
- 12e7197: Conductor (conductor.build) joins the CIMD known-client catalog and the Shadow AI scan target list. Presets-mode issuers now admit its client_id (`https://api.conductor.build/oauth/client-metadata.json`), and device agents now detect its macOS desktop app by bundle ID (`com.conductor.app`) and process name (`conductor`).
- 97605ca: Standard MCP request headers (`MCP-Protocol-Version`, `Mcp-Method`, `Mcp-Name`, `Mcp-Param-*`) are no longer read as tool environment variables, and MCP server settings and function manifests now reject variable names or header display names that would require one, such as `NAME` or `METHOD`. Conflicting protocol version declarations now return `HeaderMismatch` (-32020) with HTTP 400.
- 411442c: The MCP connect page now shows a service's catalog name and logo when the organization's own identity provider entry has none, instead of an internal identifier and no logo.
- c80569d: Publish conversation message snapshots through the transactional outbox alongside persisted messages and correlated provenance updates. The shared Pub/Sub topic supports independent downstream consumers with stable logical message identities, structured content, and asset references for large bodies.
- fa242b0: Agent-backed assistant turns can connect to MCP servers again when the acting user or the agent's owner has a role that blocks some other server. Blocking one server now removes only that server from the turn's access. Before, it removed access to every MCP server.
- cd3677d: Keep a project's plugin marketplace name stable once it has published. Renaming the organization, changing the project slug, or deleting the organization's oldest project no longer renames the marketplace, so managed settings that reference it keep installing and updating plugins. Setting a marketplace name in the dashboard still renames it, and clearing that name returns the marketplace to the default name the dashboard shows.
- 668278c: Fix the gateway "Installation page" link showing "Server Not Found". Gateways with private network access enabled now render their public install page, and a gateway on a custom domain opens its install page on the Gram host you are signed in to, with the custom-domain URL in the instructions.
- 8139c31: Let an agent create and rename projects through the Platform MCP. `create_project` makes an empty project from a display name, deriving its slug exactly as the dashboard does, and `rename_project` changes only a project's display name, keeping its slug. Each tool is authorized as its dashboard counterpart is: creating a project requires organization administrator access, and renaming one requires write access to that project. Both require explicit confirmation and an idempotency key, so a retried creation returns the project the first call made instead of a second one. The dashboard and the Platform MCP now share one project creation path, so an agent-created project gets the same Default environment, Default plugin and audit entries, and a name with no letters or digits is refused as an invalid request instead of failing as a server error.
- 19c3436: Connecting to a remote MCP server now sends its RFC 8707 resource indicator exactly as the server is registered, trailing slash included. Providers that match the resource exactly against their published RFC 9728 resource, such as one publishing `https://host/`, no longer reject sign-in because Gram sent `https://host`.
- 79ff692: The Platform MCP no longer says sign-in needs manual setup for an MCP server whose OAuth provider supports client ID metadata documents but not dynamic client registration. `inspect_mcp_candidate` now classifies such a provider as automatic sign-in setup (`oauth_discovery: available_cimd`) and reports which automatic path applies in a new `automatic_client_registration` field. `attach_platform_mcp_identity_provider` connects these providers through a client ID metadata document, the same path the dashboard's automatic setup uses, instead of refusing them. Providers that offer dynamic client registration keep using it.
- 036c20e: Evict expired entries from the in-memory cache of organization default hosts that hook deny links use, so it only holds organizations seen within the last five minutes.
- 05f6816: Put hook deny links on the organization's default host. The block page link, the risk policy bypass request link and the risk policy acknowledgement link that Gram returns when a hook denies an action now use the organization's recorded default host. Organizations with no recorded host keep the legacy host, which defaults to the site URL.
- 6084dd2: Record the return URL on every Stripe Checkout intent, including intents created on the site host, so a retried checkout replays the same success and cancel URLs after the site URL changes.
- dfe5c0f: Platform MCP can now pause and resume one data export route. Only the route's on/off state changes; its data source and destination are left untouched, resuming a route whose destination is missing or deleted is refused, and each change is recorded in the audit log as `data_export_route:pause` or `data_export_route:resume`. Data produced while a route is paused is dropped, not delivered later.
- 5e24636: Let an agent create an MCP server from tools a project's functions already produce through the Platform MCP. `create_mcp_from_functions` creates the server and the tool list behind it through the same code the dashboard uses, refuses any tool the project's latest completed deployment does not produce, schedules the tool-search index the new server needs, previews the exact slugs before it is confirmed, and reports whether the server joined the project's Default plugin. Creating a toolset now refuses a name or description longer than its column allows as a bad request instead of an unexpected error, stores a blank description as none, and fails instead of auto-enabling the toolset when the organization's enabled-server count cannot be read.
- 7e6c1bf: The Platform MCP can now create a plugin and rename one, so an agent can finish setting up an MCP server without sending the administrator to the dashboard to make a plugin first. Renaming changes only the display name; the plugin's install name stays the same.
- 10c24ea: Support MCP 2026-07-28-only servers when inspecting and registering remote URLs through Platform MCP. Probe with `server/discover` before falling back to legacy initialization, while preserving OAuth discovery, JSON-only admission, and inspection safety limits.
- 5749029: The Platform MCP `get_plugin` tool now shows administrators the project marketplace's latest publish attempt next to package freshness. It reports whether a publish is queued, running, retrying, succeeded, or failed, when Gram last recorded a successful publish, and a short, safe explanation of any failure with its next step, so an agent can say why a plugin is stale.
- 56c556b: Organization administrators can now republish a stale plugin from the Platform MCP with `republish_plugin`. When `get_plugin` reports that a plugin's published package is out of date, an agent can request a publish of the project's plugin packages right away instead of waiting for the hourly refresh. The tool asks for confirmation first, because the publish covers every plugin in the project. It does nothing when the package is already current and refuses with a dashboard link when no package repository is connected. The publish runs in the background, and `get_plugin` reports when it has landed.
- 056c69f: Increase Platform MCP rate limits for skill review, documentation search, plugin and tool inventory, and bulk metadata and access administration. Preserve separate limits for external requests, sensitive data retrieval, and higher-impact security operations.
- bf47a32: People using a plugin now get skill and MCP server changes promptly instead of within the hour. A new skill version (added directly, approved from a suggestion, or restored), a skill rename or archive, deleting an MCP server built from a toolset, linking or unlinking its sign-in provider, and changing the headers its users supply each republish the plugins that carry them.
- c74d043: PII findings on JSON content now point at the matched text in the original content.
- 59d97c1: Automatic role distribution no longer retries indefinitely for organizations that have no project yet. Roles are distributed when the organization creates its first project.
- d69b6c6: Read a disabled inference key's monthly usage through the OpenRouter provisioning key. OpenRouter rejects a disabled key's own credentials with 401, which made the billing page's spend caps request fail for any organization with a disabled key.

## 2.17.0

### Minor Changes

- 0883df1: Add the staff-only `describeMcpServerHealth` and `getMcpServerToolCalls` admin methods. The first reports one MCP server's authentication configuration and session counts. The second reports its tool call outcomes and series over a 14, 30 or 90 day window.
- 1cad72d: Add ChatGPT Desktop as an MCP client on the hosted install page and in
  `gram install chatgpt-desktop`, with Developer mode and custom connector steps
  matched to the server's authentication.
- e97ebb8: Pin the OAuth redirect URI and client identity URLs that remote session clients register with upstream providers. `GRAM_OUTBOUND_CALLBACK_URL` fixes the origin for existing clients so a server URL change cannot move them, and `GRAM_REGISTRATION_CALLBACK_URL` records a new origin on organization-owned clients created from now on. Remote session clients now report their `callback_url`, and `remoteSessionClients.getNewClientCallbackUrl` returns the redirect URI a new client will register; the dashboard shows these instead of deriving the URL from the server URL.

### Patch Changes

- 4b35f8d: User session issuers gain an authorization server mode and a pinned issuer URL, and user sessions record the MCP server their token is bound to. Existing issuers keep one authorization server per MCP server, and existing sessions are unchanged.
- 72cdeae: Agent sessions get generated chat titles again. Sessions captured through unified hook ingest never asked for a title, so they kept the truncated first prompt they were seeded with, and archived Anthropic inference conversations all read "Claude inference conversation". Both paths now schedule title generation, which recognizes those stand-in titles and replaces them while leaving manually chosen names and channel labels alone. Titles are generated with a small fast model over a bounded slice of the transcript, so an agent session with multi-kilobyte turns no longer times out before it is named.
- a67c7ca: Add `search_tool_calls` and `list_attribute_keys` to the Platform MCP. The search lists one project's tool calls across every MCP server over up to 30 days, narrowed by tool name text, error text, outcome, configured MCP server, person reference, and custom attribute filters, with opaque cursors, masked identities, and no tool inputs or outputs. Attribute key discovery lists the custom (@-prefixed) and filterable system keys present in the window. System attributes that carry tool content, an HTTP header, or a person's identity are refused as filters and withheld from key discovery, while the custom `@`-prefixed keys a project's own integrations attached are listed and allow every operator. Paging holds the observation window fixed at the interval the first page read.
- 23e32ef: Add `search_users` and `get_user_metrics_summary` to the Platform MCP. `search_users` finds the people observed in one project's telemetry by partial identity over up to 30 days and returns masked identities, categorical activity evidence, last-seen times, and short-lived project-scoped person references; `get_user_metrics_summary` takes one of those references and returns the person's call volume, failures, the servers their tools name, and their most-failing tools without the raw identity. Both are organization-admin reads, metered on the sensitive diagnostics budget, and audited as attribution reads.
- 08b18f6: Let an agent put a newly pushed tool onto an existing MCP server through the Platform MCP. `list_project_tools` reports the tools a project produces and the function or API document each one came from, `get_mcp` now reports the tool list a hosted server exposes, and `add_tools_to_mcp` / `remove_tools_from_mcp` change that list one tool at a time under confirmation, an expected version and an idempotency key. The change is computed inside the transaction that reads the current list, so a concurrent edit can no longer silently drop tools, and the result names the plugins the change republishes.
- cb41b8f: Per-endpoint MCP access tokens are now bound to the host that minted them. A token whose `iss` names another host (server URL, an extra platform host such as `ai.speakeasy.com`, or a custom domain) is refused with the usual 401 challenge, so the client refreshes or reauthorizes on the host it is using, and the rejection is counted with the `issuer_mismatch` reason. The authentication host counts as the server URL. Dashboard-minted tokens, tokens without `iss`, private network ingress, and internal callers keep their current behaviour.
- bcaa0ca: Pin the remaining URLs that external systems store to the outbound callback origin (`GRAM_OUTBOUND_CALLBACK_URL`) instead of the server URL: the MCP login IdP callbacks (`/mcp/idp_callback`, `/x/mcp/idp_callback`, including the federated callback sent to customer IdPs), the Platform MCP IdP callback, and the assistant MCP auth CIMD `client_id` and `redirect_uri`. A federated login's IdP callback uses its trusted client's recorded callback origin when it has one, so it shares a host with that client's `remote_login_callback`; the remote login browser hop follows the callback origin recorded on the challenge. With the default configuration nothing changes.
- 2a33339: Anthropic inference hook transcripts delivered without a session id now continue the conversation that already holds their history instead of starting a new one on every request. Products that omit the session id, such as Claude Design, previously produced one chat per inference call with the full transcript copied into each, which multiplied stored messages, risk scans and model calls by the length of the conversation.
- 3cd86b5: Opening an MCP server's install page from a link on another site no longer returns 403. Browser GETs to `/mcp/{slug}` that accept HTML keep safe-method semantics in the Origin check, so the install page renders; cross-site SSE GETs are still rejected.
- 50aaf1e: The Platform MCP plugin ships a `review-skill-suggestions` workflow skill that walks an administrator through a project's suggested skill improvements: reading the queue and the evidence behind each change, deciding per change, and approving, correcting, or dismissing it with explicit confirmation, then checking the skill's new version.
- e8acaf2: Platform MCP clients can now approve or dismiss a proposed skill improvement with `approve_skill_suggestion` and `dismiss_skill_suggestion`, the same review the dashboard offers. Approving records the reviewed changes, or a corrected SKILL.md, as the skill's new version and closes the suggestion; changes proposed after the review are never taken.
- 914bd14: `list_skill_suggestions` on the Platform MCP accepts `omit_diffs` to return each proposed change's ID, rationale and evidence counts without its diff, so an agent can triage a large suggestion queue before reading individual changes. Diffs are still returned by default.
- 2878e60: Fix Slack previews of platform links showing a broken Speakeasy image. The preview now uses the opaque sticker logo, which Slack can decode and which stays visible in dark mode.

## 2.16.0

### Minor Changes

- cd0189b: The Access Hub is now an organization-wide page at `/<org>/access-hub`, listed in the organization sidebar under Secure for anyone holding `workload:read` or `workload:write`. Old project URLs, including a trusted platform's page, redirect there. The `workloadIdentities` API no longer needs a project when called from a dashboard session, which reads and writes the organization tier; API-key callers still name a project, and `project_scoped` requires one.
- b74ea45: Organization administrators with an Okta connection can list MCP servers suggested from their synced Okta applications, based on the catalog Okta mapping, and dismiss or restore each suggestion. Suggestions flag app instances whose sign-on mode does not support Cross App Access and mark servers the organization already runs. Gated by the okta-connections rollout.
- a2f90fc: Allowed access in the Access Hub can now be edited. Each machine on a platform's page has an Edit action that opens the access form prefilled, where you can change the machine's label, tags and assigned agent. The subject and its match kind stay fixed once access is allowed. Reassigning the agent also applies to the same subject's access at the other tier, since that assignment is shared. Each edit is recorded in the audit log with the machine's state before and after.
- 53ed86a: A trusted platform in the Access Hub can now be edited. The platform page has an Edit action that opens the registration form prefilled, where you can change the platform's name, description, tags and JWKS URI. The issuer URL and the wildcard admission setting stay fixed once a platform is registered. Each edit is recorded in the audit log with the platform's state before and after.
- 6c92c98: Remove the `explore` saved-query service (`explore.listQueries`, `createQuery`, `updateQuery`, `deleteQuery`). Explore saves widgets through the `widgets` service instead. The `query:*` audit actions and the `audit_log.query_event_v1` webhook event are retired rather than removed: nothing emits them any more, but audit entries already written keep their labels and webhook subscriptions to the event stay valid.
- 1fa4cda: Add the `widgets` service: Explore's saved questions, each kept with the chart that draws it, as the building block dashboards will place. Any member can list, get, save, update and duplicate a widget; duplicating is how a widget is shared, giving the caller their own copy. The question is validated against the catalog and the chart against the question, on save and again on read, so a catalog change fails visibly. Deleting someone else's widget needs project write access. Every change is audited.
- f1f3eac: Remote and tunneled MCP servers with a ready identity chaining binding now obtain downstream access tokens from the signed-in user's identity provider (enterprise-managed authorization, Okta Cross App Access). Gram exchanges the user's retained ID token for an identity assertion grant, redeems it at the server's authorization server, and reuses the resulting token until shortly before it expires, so users are not asked to connect those servers one by one. An interactive connection still takes precedence, and servers without a binding keep their existing sign-in behavior.
- 1f7f43a: Findings from MCP tool calls can now be revealed. Findings recorded before this change show "Evidence not stored" instead of an error.
- d4567e4: Cross App Access readiness now reflects what identity chaining exchanges observe. A confirmed server reads Verified once an exchange succeeds, returns to Not confirmed when Okta rejects the target, and reads Not working when Okta refuses the scopes or the agent app's authentication, or the server's authorization server refuses Okta's assertion. A confirmation whose issuer URL does not match the server's authorization server now reads Not working until the mismatch is corrected, including existing confirmations and rows with an earlier successful exchange. Result changes are recorded in the audit log as okta-resource-connection:observe, and confirming again clears an earlier result.
- dfe104d: Onboarding use cases and playbooks in the admin dashboard. Staff create use cases and playbooks on a new Use Cases & Playbooks page: a playbook is ordered top-level steps that belong to a use case, shared and possibly its default, or to one customer, never both, and every playbook is checked for prerequisites. An organization's Overview page shows its assigned playbook and links to the page scoped to that organization, where staff write it a playbook of its own or assign it a shared one, refused when the recorded stack does not support a step. A shared playbook is a template: assigning it gives the organization a copy of its own, so later edits to the shared playbook never reach an organization already on it. The onboarding survey assigns a use case's default playbook and the customer setup wizard walks the assigned one. The preset selection editor and its Admin API are gone, the Admin MCP diagnostics tool reports the assigned playbook instead, and the Admin MCP's onboarding write proposal assigns a playbook, by ID or by use case, in place of setting task visibility. Enable it with the `assign_organization_onboarding_playbook` write operation.
- a49b065: Onboarding stack and step catalog in the admin dashboard. Staff record an organization's stack, meaning the vendors it uses with the organizational plan it is on for each and its device management, on the organization's Overview page; the vendor, plan and product lists come from the support matrix catalog, which now carries plans and files every product under its real vendor. Setup steps can nest one level under a group, whose status follows its cards: observability in other platforms and MCP distribution become groups over their cards. The catalog is mirrored into the database at start-up and shown read-only on a new Steps page, where a prerequisite links to its own row.
- d4567e4: Add a read-only Platform MCP tool for administrators to inspect Cross-App Access readiness for an exact project and MCP server. The tool reuses dashboard readiness and visibility rules, respects the rollout flag, omits organization-wide details, and is unavailable to managed project assistants.

### Patch Changes

- 4f3428b: Add guarded staff Admin MCP proposals for chat-analysis settings, organisation access and global support-matrix updates, with browser approval, stale-state checks and replay-safe receipts. Audit dashboard organisation access changes and report currently executable write operations.
- ebbc2af: Add guarded staff Admin MCP changes to a single organisation's SSO and SCIM setup entitlements, with exact-target browser approval, stale-state checks, retry-safe receipts and transactional audit logging. These changes allow or deny creation of setup portal links without returning those links, changing existing SSO connections or directory sync, or modifying membership, roles, billing or trials. Existing customer Platform MCP tools and demo data remain unchanged because these entitlements are staff-managed.
- edfe794: Add guarded staff Admin MCP changes to a single organisation's demo-access whitelisting, with exact-target browser approval, stale-state checks, retry-safe receipts and transactional audit logging shared with dashboard whitelist-only writes. Refuse targets with any trial record in MCP, regardless of tier or lifecycle state, and disclose the existing base-tier notification effect. Account type, subscriptions, trial records and disabled state remain unchanged. This staff-only capability is not exposed through customer Platform MCP or demo tools.
- 2242207: Expand staff Admin MCP with organisation discovery filters, global statistics, paged member lookup, billing status, bounded usage and spend detail, and safe registry inspection.
- 1b91416: Allow staff Admin MCP proposals to enable or disable user-controlled remote-session auto-refresh only while enforced refresh is off. Preserve per-session preferences and require a new proposal if enforcement changes before approval or execution.
- b177711: Staff can map Okta Integration Network applications to Gram-owned MCP catalog entries through the `com.speakeasy.ai/okta` metadata namespace. The registry validates the mapping, keeps each OIN application name on at most one entry, and returns the mapping to registry consumers as public catalog data.
- b34e9dc: The staff registry editor proposes Okta application names for a catalog entry from the names observed across synced tenants, matched by vendor domain, title or tenant label, and lists observed names no entry claims yet. Proposals are confirmed by hand; nothing is applied automatically.
- 93a523a: Add the `okta_server_suggestion_dismissals` table: per-organization dismissals of MCP server suggestions derived from the Okta applications snapshot.
- 8687b99: Create or reuse plugins for application roles through best-effort event-driven setup. New organizations enable automatic role distribution by default, and auto-created plugins expose their origin without replacing existing names, contents, or audiences.
- 94e8efa: Remove plugin assignments for deleted organization and global roles, including directory-synced role deletions, while preserving assignments for other roles and organizations.
- f7ac7ee: Add a metadata-only `list_chats` tool to the Platform MCP for the external and managed-assistant audiences. It lists one project's chats over a bounded window with masked participants, risk presence, timestamps, message counts and opaque cursors, and never returns titles, message content or raw identities.
- 224b842: Serve the hooks@0.3.32 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- fcdd0ef: MCP-scoped risk policies now respect their audience. A policy targeted at specific users, roles, or agents no longer applies to other callers of a matching MCP tool.
- 5c1ea91: Add observed exchange result columns to Okta resource connections.
- 434b7af: Cap the prompt-injection and prompt-policy judges at 8192 completion tokens so OpenRouter stops refusing them with 402 when a key's remaining credit is below the model's full output ceiling. Credit refusals and truncated completions now fail open as `insufficient_credits` and `truncated` instead of generic errors.
- 52bb406: Add a temporary staff-only control for enabling role-based plugin distribution per organization, with audited Admin MCP approval.
- 07a8019: Allow toolset lookups for valid stored slugs longer than 40 characters.

## 2.15.0

### Minor Changes

- 3aec030: MCP server settings no longer show an attached identity provider as missing when the platform catalog is large. The identity provider picker now searches on the server and loads more on demand, and the issuer listing accepts `search` and `upstream_host` filters.
- 4d02f1b: The Identity provider menu on remote MCP server settings is searchable and lists each tier (project, organization, platform) with its own "more" row, so every provider can be picked however large the platform catalog grows. The Remote Identity Providers page lists the organization's own providers in full and pages the platform catalog separately. Both issuer listings accept a `tier` filter.
- 8adb1c6: Show and edit a remote identity provider's scope override, warn wherever a client's scopes are edited that the override makes them inert, and let platform admins see, toggle and migrate remote session clients that run in compatibility mode with the legacy callback URL.
- 1afaeeb: Risk Events and Watchdog show findings from MCP tool calls with their server, tool, outcome and user instead of an untitled session.
- e0aa320: MCP-scoped risk policies can now target Gram's built-in Platform MCP toolsets and their tools.
- b0e113c: Let Watchdog signals be filtered by MCP server, report the servers and tools each signal was observed on, and add per-server finding counts for the MCP server filter pickers.
  
  Also lets the Platform MCP `list_risk_findings` tool filter by MCP server.
- a9660cf: Add Observability plugin credential rotation. Organization admins can mint a replacement hooks-scoped ingest key from the Plugins page, choosing whether the previous key is revoked immediately or kept valid for a 7-day grace window, without re-downloading the plugin or deleting keys on the Keys page. Rotation republishes the marketplace's observability plugin when the organization is eligible, and leaves consumer MCP keys untouched.

### Patch Changes

- 9083097: Reuse the authenticated OAuth consent human for agent connection management, including custom MCP domains, without a second dashboard login. Preserve live agent authorization and attachment ownership checks, and enable connection management on the dedicated MCP serving tier.
- c086282: `workload_issuers.allow_wildcard_admission` now defaults to on. Whether a wildcard rule is sound is a judgement about the operator's own platform, and it is better served by stating the consequence where a wildcard is actually written than by a setup-time gate asked before they have a rule in mind. The column stays because it is checked on every lookup rather than at write time, so clearing it makes every wildcard rule under that issuer inert immediately — an incident control rather than a configuration step.
- 053f3be: Registering a workload issuer no longer asks whether wildcard admission is allowed. The contract defaults it to on, and the admit dialog states the consequence where a wildcard is actually written instead — naming the subjects the rule admits and the agent they would inherit. Whether a wildcard is sound is a judgement about the operator's own platform, and it is better served at the point of decision than by a setup-time question asked before they have a rule in mind. The issuer field remains in the API, where clearing it still makes every wildcard rule under that issuer inert immediately.
- 68b3f78: Sessions minted from the dashboard show up in the connections list with the client name "Dashboard".
- 4c71540: Add two Platform MCP tools for skill insights: `list_skill_insights` ranks a project's skills by activations, sampled efficacy, session cost, and estimated time saved, and `compare_skill_versions` breaks those same numbers down across one skill's versions. Deployments without ClickHouse keep both tools registered as stubs.
- 27e22f1: Staff can record a Stripe subscription ID for a PAYG organization that does not have one yet. The admin API checks that the subscription belongs to the organization's Stripe customer, and stores the billing-cycle anchor Stripe returns, before saving it.
- 96aec8a: Serve the hooks@0.3.31 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 053f3be: Admitting a workload is now a single field. Neither dialog asks about wildcards: registering an issuer no longer offers a permission switch, and admitting a subject no longer offers a Match control. A subject ending in `*` is a wildcard rule, anything else is exact, and the dialog states what a wildcard would admit — which subjects, and the agent each would inherit — at the point it is written. Lossless, because an exact subject may never contain a `*`, so there is no value this could misread. Where an issuer has wildcard admission turned off, a rule stating one is refused with the reason under the field.
- 8569864: Route standalone MCP gateway gitleaks and Presidio scans through the Pub/Sub enforcement dispatcher when enabled.
- 7e67148: MCP-scoped risk policies now support flag and block actions only. The policy editor prevents unsupported actions before save.
- bebb567: Private network cleanup keeps retrying through longer outages, and shows "Cleanup blocked" with next steps when Tailscale rejects the saved OAuth client instead of staying on "Cleaning up" indefinitely.
- e8e8f96: Gram now works end to end on extra platform hosts such as `ai.speakeasy.com`. Platform MCP advertises, issues, and accepts tokens for the host it is used on. The MCP install page login, the Stripe billing portal, and Polar checkout return to that host. Tunneled MCP agent setup shows the real tunnel gateway, the explore demo link stays on the current host, and the custom domain CNAME fallback points at the right target.
- b385d01: More of Gram now follows the platform host you use it on, such as `ai.speakeasy.com`. Stripe Checkout returns you to the host you started on. Slack unfurls dashboard links on every platform host, and new Slack apps register all first-party hosts as unfurl domains. Agent setup copy (OTLP endpoints and domain allowlists) names the host you are on, and allowlists keep `app.getgram.ai` where plugin hooks and the device agent still send.
- 8702e87: Adding MCP servers through the Platform MCP no longer stops at five per project, including servers that were later deleted.
- 7ada033: The "Request access" links in MCP server and Platform MCP access-denied errors now point at the platform host the request came in on (such as `ai.speakeasy.com`), so users land on a host where they are already signed in.
- 61161fd: Risk Events now keeps showing findings from disabled policies, marked inactive, so turning a policy off no longer empties the page. Findings from MCP-scoped policies now always appear, including locally.
- b28cacd: Stop PR preview workers from taking over the development environment's background schedules, which could stall jobs such as outbox publishing.
- 053f3be: Allowed machines can carry tags. The Allow a machine pane takes optional tags, stored on the admission with the same limits as a trusted platform's tags, and the platform page shows them under each machine. Searching and filtering by tag will follow.
- 053f3be: Trusted platforms in the Access Hub can carry a description. Registering a platform takes an optional description of up to 500 characters, and each platform card shows it in place of the issuer URL, which moves down beside the signing keys. A URL rarely tells an administrator which platform they are looking at; a sentence in their own words does.

## 2.14.0

### Minor Changes

- bd885c7: Add off-by-default staff Admin MCP write consent, immutable proposals, same-staff browser approval and a guarded single-organisation logs feature change. The approved change executes with live staff and connection checks, transaction-time state validation, an idempotent receipt and staff audit masking. Other write operations remain unavailable.
- e9c6584: Add guarded staff Admin MCP writes for the consent_tool_filtering feature, onboarding task visibility and enterprise trial extension, with readable approval previews. All writes stay off by default and use the same proposal, same-staff browser approval and receipt safeguards.
- ecf54b8: Choose when a Slack assistant replies: only when @-mentioned, when @-mentioned and then for the rest of that thread, or to any message in its channels. Slack setup asks this in plain terms, and it can be changed later from the chat or the trigger settings. An assistant following a thread can step out once it is no longer needed, and an @-mention brings it back caught up on what it missed. It never replies to its own messages, and when it starts a new thread it can keep the replies in its current conversation.
- 679c03b: Add `remoteSessions.count`, which returns how many distinct people hold a live session through one remote session client. The dashboard's User Identity row will use it to show how many people are signed in.
- 7181521: A grant made directly to a person for a specific resource now outranks a block they inherit from a role or from everyone. Administrators can block an MCP server for a role, including a directory-synced one, and still give individual members of that role access to it by name without changing role membership. A person's own blocks still apply, grants covering every resource do not outrank blocks, and agent grants never outrank blocks. The rule applies to every blockable permission (the organization, projects, MCP servers, environments, skills, plugins, and workloads). `access.listGrants` now reports each scope's `direct_selectors`, and the MCP server access page shows who keeps access through their own rules before a role or everyone is removed from a server.
- 679c03b: `remoteSessions.commitServerIdentityConfiguration` accepts an optional `registration_method` in auto client mode. `cimd`, the default, prefers a Client ID Metadata Document and falls back to dynamic client registration; `dcr` always registers dynamically.
- ca3afe9: Extend the Platform MCP `add-existing-mcp-servers` workflow so it works from any agent client, reports local (stdio or localhost) servers and leaves them unchanged, and can optionally move migrated servers onto the organization's Tailscale private network.
  
  Add a read-only `get_network_ingress` Platform MCP tool for organization administrators. It reports whether private networking is switched on for the organization, the ingress's configured, enabled and observed state, and the one next action standing between the organization and private MCP access, with a dashboard setup link. It never returns provider credentials or resources.
- 89836f1: Remote MCP URL verification now recognizes servers that speak MCP `2026-07-28`. The probe first asks the server to describe itself with `server/discover` and falls back to the `initialize` handshake, so servers that implement either one verify and can be installed from the catalog. Previously, a server that supported only `2026-07-28` was reported as not being an MCP server.

### Patch Changes

- d24e7a1: Add an "Open in WorkOS" link beside the WorkOS org ID on the admin organization record. It appears when the organization is linked to WorkOS and the admin API has `WORKOS_ENVIRONMENT_ID` set.
- 7169c94: Make MCP method availability version-aware across hosted, platform toolset, and meta servers. Keep `initialize` and `ping` for revisions before 2026-07-28, and prepare 2026-07-28 `server/discover` with shared server descriptions, the correct `supportedVersions` field, and privacy-aware cache hints. Acknowledge discovery notifications without a JSON-RPC response body.
- 835852c: Pin the unconditional Temporal schedule count in the worker test to the 26 schedules that `registerSchedules` installs, so the test no longer depends on catching Temporal's schedule listing mid-registration.
- 0fb637f: Show members who hold a role through a directory role mapping on the Team page, the Roles & Permissions page, role filters, and role member counts. Members now report mapped roles in a separate `directory_role_ids` field, and the Team page marks them as coming from the directory because they cannot be removed there.
- 2042413: The project's managed assistant can now list a project's plugins, read one plugin by name, and list the assignment targets that can receive plugins through the Platform MCP `list_plugins`, `get_plugin`, and `list_plugin_assignments` tools, so it can resolve a plugin before distributing a skill to it. Plugin assignment and membership changes remain available only to external Platform MCP clients.
- 0db6bec: Admit the Platform MCP `list_access_members` tool to the project's managed assistant, so the dashboard assistant can look up organization members by an identity query of at least three characters. Results keep the masked identities, the five-person suppression threshold, and the short-lived member references, and the tool description now explains both to the calling agent. `list_access_roles` and `get_mcp_access` stay external-only.
- e600db2: Add `list_risk_findings`, `list_risk_findings_by_chat` and `get_risk_rule_breakdown` to the Platform MCP. The tools read the same store as the dashboard's Risk Events listing, redact every matched value to a length-and-hash fingerprint, pseudonymize user identities the way `list_watchdog_findings` does, page with opaque cursors bound to their filters, and share the row-level Watchdog read budget.
- f55f62f: Platform MCP gains `get_tool_usage_summary`, which breaks one project's tool calls down by what they reached over a named window: hosted MCP servers, tunneled MCP servers, gateways, shadow MCP servers, local tools, and skills. It reads the same target-aware pipeline as the dashboard Insights board and the managed `platform_get_tool_usage_summary` tool, so every surface reports one number for one window, and folds the names calling apps used for a configured server onto that server (with its `mcp_id`) so a hosted server reached through a plugin prefix is never counted as shadow MCP. Every target type is reported, zero included, with its share of all calls; shadow MCP servers are counted but not named.
- 7fef8b5: Enable hook fail-open during control-plane outages for newly created organizations. Existing organization settings and explicit fail-closed choices are preserved.
- f143e71: An MCP-scoped risk policy no longer requires at least one tool per selected server. An empty tool list (or unchecking every tool in the dashboard scope picker) is now normalized to "every tool on this server," matching what happens when no tool selection is made at all, instead of being rejected or silently dropping the server from the policy's scope.
- e8cc5c9: When the upstream connection behind an issuer-gated MCP server can no longer be refreshed (for example, the provider revoked its refresh token), MCP clients are now directed to reauthorize instead of retrying the rejected request. The 401 explains that the upstream must be reconnected and carries `error="invalid_token"` for refreshable sessions, and the token endpoint declines to refresh those sessions until the upstream is reconnected. Temporary upstream token endpoint failures now return 503 with `Retry-After`, and upstream client configuration errors tell the user to contact the MCP server administrator.
- 10bfa54: Use the official MCP SDK client for meta MCP member calls and consent verification, supporting MCP 2026-07-28 discovery with fallback to older protocol versions. Preserve tool result precision and reliably clean up legacy sessions, including after failed connections.
- 0be1824: Okta setup checklist: order the public-key steps the way the Okta console requires (save the key URL first, then switch client authentication), list the required API scopes and admin roles one per line, submit the client ID from its checklist step instead of a separate section, and make the group headings easier to see.
- 479824f: Add `mark_risk_findings_false_positive` and `unmark_risk_findings_false_positive` to the Platform MCP so an administrator can dismiss specific Watchdog findings, or restore them, from an agent. Both require confirmation, replay safely on an idempotency key, audit the acting user per finding, and return a receipt that partitions the requested ids into changed, already in the requested state, and not found.
- 02f5d25: Add `list_skill_distributions` and `undistribute_skill` to the Platform MCP. Administrators and members can now see which plugins carry which skills in a project, with the version each distribution resolves to and whether it follows the latest version, and an administrator can take a skill back from one plugin or assistant, undoing `distribute_skill`, after confirming the exact target.
- 1d0ef43: Log why a remote MCP readiness check failed, and stop the check from retrying its connection five times.
- 3fd3187: Fail closed for risk-policy self-removal until organization-scoped audience coordination can support effective exclusion. Remove the table-wide grant lock while preserving separately requested administrator audience changes.
- 2aa7341: Use a tunneled server's saved resource identifier as the audience of signed caller assertions. When the setting is empty, use `tunneled-mcp-server:<ID>`. Preserve trailing slashes and escaped characters when saving the identifier, and explain the audience setting in the dashboard. Show the organization ID that caller assertions carry in `organization_id` on tunneled MCP server settings.
- 9364289: Verify AI integration credentials before storing them. A save that would start polling on an unanswered key or external scope probes every sync schedule the provider runs with the cheapest read that schedule already makes; a refusal from every schedule fails the save with the provider's own message and writes nothing, and a partial refusal saves while pausing just the refused schedules in the same transaction. Provider rejections and outages recorded on a schedule row no longer fail the `PollAIData` activity, so one misconfigured integration stops tripping activity-failure alerting.

## 2.13.0

### Minor Changes

- 7f9ba34: Show observed public versus private traffic in an MCP server's or gateway's Network access panel, so admins can check which route clients still use before switching to private only or back to public.
  
  Each resolved inbound MCP request to a hosted, remote, tunneled or stored gateway endpoint now writes one `mcp_network_request` telemetry log carrying the server id and network surface. Rows carry no tool URN, so they never count as tool calls. A new `mcp_network_traffic_hourly_summaries` table keeps hourly totals for 90 days, and `telemetry.getMcpNetworkTraffic` returns zero-filled hourly points for a 24h or 7d window plus the last time each route was seen. Counts only cover requests observed while telemetry logs are enabled, and the panel says so.

### Patch Changes

- 1331638: Platform MCP diagnostics now attribute usage to the configured MCP server. `query_mcp_metrics` counts the calls the gateway proxied to a remote, tunneled, or gateway-member server instead of reporting zero beside a nonzero latency, reports active users for those servers, and never claims `no_observations` when any metric in the same result is nonzero. `get_project_overview` folds the names calling apps used for a server (a plugin-routed prefix, a bare slug, a display name, or an id) onto the configured server and returns its `mcp_id`, so `top_servers` line up with the ids the other tools take; names no configured server is known by are reported as the app used them.
- 3dfd30e: Platform MCP tools advertise output schemas that accept properties they do not name, so an agent that connected before a tool's result gained a field keeps working instead of rejecting every result. Agents can list and inspect MCP servers that sit in plugins again: `find_mcp` and `get_mcp` results that name a plugin no longer fail the client's schema check, and each membership always carries `state` and `publication_state`.

## 2.12.0

### Minor Changes

- ad3563a: Add read-only staff Admin MCP tools for global issuers (list, detail, duplicate and migration preflights, convergence candidates), support matrix facts, organization onboarding configuration, project MCP server inventory, and bounded organization inference key state, spend history and metered usage totals. Each tool requires live verified staff context and returns typed, bounded projections that omit credentials, provider identifiers, server URLs and customer-authored text.
- f480067: Add an MCP Servers view to the admin organization navigator that lists a project's MCP servers with their URL, visibility, source and creation date, and copies a server's URL in one click.
- 8636862: Add the workloadIdentities management API: read an organization's workload identity trust policy, register and withdraw the external issuers it trusts, and admit and withdraw the subjects those issuers may present. Admitting a subject assigns the agent it inherits its policy from in the same transaction, and withdrawing an issuer withdraws its admitted subjects, so neither half-configured state is reachable. Every write returns the whole policy. Gated on `workload:read` and `workload:write`, and audited under the `workload-issuer` and `workload-admission` subjects with before and after snapshots.
- 068e1bf: Configure Remote MCP server identity through one atomic provider and client setup operation.
- d621b76: The setup board now has a single "Set up identity provider" task with three steps: verify a domain, connect single sign-on, and sync the directory. The separate "Verify your domain" task, and the legacy "Connect identity provider" and "Set up directory sync" tasks, are gone, so nothing on the board is blocked behind another identity task. The security onboarding preset and the demo organization show the combined task. The single sign-on step stays disabled until a domain is verified, and a blocked portal popup now shows an error on every step.
- 3552233: Allow risk policies to target selected MCP servers, gateways, and tools while restricting those policies to tool traffic.
- 36646bc: Add directory role mappings to the access API. Organization admins can map a directory group, or a directory attribute value such as `department_name=Sales`, to a role, and members who match get that role on top of the roles assigned to them directly. `syncDirectoryGroups` pulls groups from the organization's linked directories so they can be mapped before any directory event delivers them. Setting and removing a mapping are audited under the `directory_role_mapping` subject, and role member counts include members who hold a role only through a mapping.
- 8a4657e: Add organization Slack workspace authorization. Organization administrators can connect and disconnect multiple workspaces from Identity; connecting a listed workspace again reauthorizes it. Credentials remain encrypted and workspace changes are audited. Shared Explore Demo shows read-only workspace history. Directory sync and identity mapping are not included.
- 662c2d9: Sync organization Slack directories after connection or on an administrator's request. Show workspace sync history, member counts, and a searchable read-only directory across workspaces. Complete snapshots preserve identity mappings and retained members; failed fetches leave the prior directory intact.
  
  Shared Explore Demo shows saved directories without allowing sync. Disconnecting a workspace deletes its synced members. Connected workspaces sync every 30 minutes, refreshing rotating Slack tokens as needed, and admins can still sync now.
- 632cdc4: Show mapped Slack workspace accounts under Work identities on a person's Accounts & devices page. Employees can read their own mappings and contact an administrator for corrections. Organization administrators can review an active person's exact membership in the organization directory. Reads require a browser session and active membership; mappings grant no additional permissions.
- 0d17f90: Let organization administrators map Slack memberships to existing personnel from an inline picker, reassign or remove mappings, and review directory changes without granting new permissions. Syncs map members whose email matches exactly one person.
  
  The shared demo shows synthetic mappings with read-only controls. Disconnecting a workspace removes its mappings.
- f01aad0: Add an observed support coverage matrix to the staff admin app, on each organization's record.
  
  A new `admin.getSupportCoverage` endpoint reports, per consuming surface, evidence for session activity, policy enforcement, identity attribution, token usage and shadow MCP exposure. Policy enforcement joins `tool_call_blocks` to session summaries via `chat_id`; identity counts sessions bound to a named user separately from those bound only to a device hostname; shadow exposure is derived from `trace_summaries`, which already carries the MCP server URL and hook_source on the same trace.
  
  Every `(capability, surface)` pair is returned with an explicit status so evidence found and evidence absent stay distinct, and hook sources the fold does not recognize are reported rather than dropped. Folding a raw `hook_source` onto a surface now happens server-side in `internal/agentsurface`.
  
  The integration cards beside the matrix read from the operator-editable support matrix catalog, ranked by how much of that organization's missing coverage each method would close.

### Patch Changes

- ab78538: Allow public PKCE clients (`token_endpoint_auth_method: none`) to register with the staff Admin MCP, so desktop MCP clients can connect. Clients registered with a secret must still authenticate with HTTP Basic, and public clients must present no credentials.
- c4e433b: Serve the full product on extra first-party hosts listed in `GRAM_PLATFORM_HOSTS` (such as `ai.speakeasy.com`) alongside the server URL's host. Login started on such a host calls back and lands on that same host, and the dashboard reports telemetry for `ai.speakeasy.com` to the production projects.
- 8636862: Tighten issuer resolution and tier scoping on the workload identity trust policy. An admission resolves its issuer at the tier it is written to, so an organization-tier admission can no longer bind a project-tier issuer; where the same issuer URL is registered at both tiers the project row wins, matching how the verification path resolves it. Two rows sharing an issuer URL at the _same_ tier are refused rather than silently resolved, because choosing between them would decide which `jwks_uri` verifies the subject and whether wildcards are permitted for it. Reading and withdrawing a single admission are scoped by project the way the list already was, the admitted-subject list applies the issuer's visibility predicate to its join so an admission cannot surface an issuer the caller cannot otherwise see, and withdrawing one tier keeps the shared agent assignment while the other tier's admission is still live instead of leaving it with no policy. The issuer and JWKS attributes carry `FormatURI`, so a value that is not a URI is rejected by generated clients and by the contract.
- 81693dd: Adds the `workload:read` and `workload:write` RBAC scopes, which gate managing an organization's workload identity trust policy: its issuers, its admitted subjects, and which agent each inherits its policy from. Both are admin system-role defaults and neither is a member default, since reading the policy discloses which machines an organization recognises. They are registered as agent-runtime scopes but deliberately not agent-runtime-safe, so a workload cannot use its inherited policy to admit further machines.
- 5657e3a: Adds `allow_wildcard_admission` to `workload_issuers`, and `match_kind` to `workload_identity_admissions` and `workload_agent_assignments`, so a workload subject can be admitted by a trailing wildcard on its `sub` where the issuer permits it. Every column defaults to today's behaviour, so no existing issuer, admission or assignment changes until an operator opts in.
- 8636862: A workload subject can now be admitted, and resolve its agent, by a trailing wildcard such as `wimse://identity.anthropic.com/org/<ORG_ID>/agent/*` rather than the whole value — but only under an issuer that permits wildcard matching, which is checked on every lookup rather than trusted from write time, so clearing the issuer's permission revokes wildcard rules already written. The `*` is mandatory and must be last, so a rule states its own breadth instead of a bare stem quietly matching more than it appears to. Where a wildcard rule and an exact one both cover a subject, the most specific wins, which lets a fleet share one agent while individual principals are pinned elsewhere. Exact matching is unchanged and remains the default.
- 8636862: Seed the demo organization with a second workload issuer that permits wildcard admission, a wildcard admission standing for an agent fleet, and its agent assignment. The existing `Acme CI` issuer keeps wildcard admission off on purpose: its subjects encode a branch ref, where a wildcard would admit anyone able to push a branch.
- 4135eac: Speed up chat.load on Agent Sessions by reading token/cost metrics from chat_session_summaries, skipping Claude OTEL scans for non-Claude chats, and running remaining ClickHouse enrichment in parallel.
- c5b9863: Let organization admins turn off the device agent's Shadow AI scan from the fleet configuration.
- d192f03: Add management API and SDK operations to prepare, inspect, and unlink downstream identity-chaining client registrations with explicit grant evidence and generation checks. Readiness fails closed on missing grant evidence, and uncertain registration persistence requires reconciliation rather than replay.
- 52c3dc3: Hook ingest pins a session to the project that first created its chat, so a later request with a different project header cannot stamp messages onto that chat. Chat list counts and last-message times now ignore those sibling-project rows, matching the transcript the UI can actually load.
- 35060d1: Protect active identity-chaining bindings during issuer lifecycle changes. Block unsafe issuer deletion and consolidation, and show binding counts and explicit unlinking guidance in the dashboard and admin migration review.
- 8762f37: Expose advertised authorization grant profiles in identity-provider API and SDK models. Discovery and refresh retain only fresh, matching-issuer evidence and preserve upstream HTTP status in partial-discovery diagnostics. Advertised profiles describe capabilities, not client authorization or user access.
- 52cbebd: Add the `launcher.judge` management endpoint (`POST /rpc/launcher.judge`), which routes command palette intent decisions to Jev via OpenRouter. The dashboard sends the typed query and a short list of fuzzy-prefiltered candidates; the server frames target, action and readiness questions for TypeSafe's System One judge, pays with the organization's internal OpenRouter key, and returns probability distributions keyed by the caller's candidate ids. Organizations without a usable OpenRouter key get `disabled: true` and no outbound call is made. Person candidates are never forwarded.
- e524c9b: Creating or updating a risk policy scoped to selected MCP servers no longer fails with "length of body.tools must be greater or equal than 1" when a server follows the policy tool rule.
- 0e155d1: Make the setup wizard the only onboarding view at /setup, and derive the tasks it walks from the onboarding survey result recorded through a new submitOnboardingSurvey endpoint. Onboarding presets and setup cards are each defined in one registry.
- 27be39b: Generate OpenCode plugin loaders that work on OpenCode 2 as well as OpenCode 1, so published plugins register their MCP servers and skills again on OpenCode 2.
- 42ab0c8: Generate an OpenCode observability plugin that loads on OpenCode 2 as well as OpenCode 1, so hook events and enforcement work again on OpenCode 2.
- 1edb857: Add the latest OpenRouter models to the playground, chat, and assistant model pickers: Claude Opus 5.5, Claude Fable 5.1, GPT-6 Astra, GPT-6 Sol, GPT-6 Luna, Gemini 3.8 Flash, DeepSeek V4.1 Flash, Grok 4.7, Qwen3.8 Max, Qwen3.8 Flash, GLM-5.3, and Kimi K3.
- 0aac924: Connecting an upstream service from the MCP consent page on an extra platform host (such as `ai.speakeasy.com`) now returns to that host after the upstream login, instead of failing with "authn challenge state does not match this MCP server". The disabled "Give access" button on the consent page also no longer renders black on black while hovered or focused.
- e251e57: Add User, Agent, and No Identity modes for Remote MCP servers, including identity selection during creation, managed Authorization credentials, and editable Remote Identity Provider setup.
- e0d0e98: Fix the MCP consent page looping on "Connected elsewhere" when one remote session client is shared by remote MCP servers with different upstream URLs. Connecting now records the upstream of the server being connected.
- 8b9f7ec: Accept Tailscale identities with names beginning with RFC 2047 Q-encoded characters and empty optional profile-picture headers.

## 2.11.0

### Minor Changes

- 9ca84aa: Allow authenticated staff to configure onboarding presets and task visibility atomically while preserving task progress, assignments, and audit history.
- 3884bcb: Shadow AI tools open onto the people who run them. A new `access.listAIDetectionUsers` read expands one detected tool into the enrolled users it was found for, each with their devices, signals, versions and first and last sightings, with linked alias emails folded to one person. On the Harnesses, Assistants and Local Models tabs, opening a row now shows that list, the identity page's Shadow AI table turned around; each user links to their identity page. Access decisions move to the row's context menu and a button on the tool page.

### Patch Changes

- 0dd4657: Platform admins get a Support Coverage page under Platform Admin that compares integration-method capability coverage across Claude Chat, Claude Code, Cowork, Cursor, Codex, and other recognized agents. It shows 30-day aggregate telemetry and current device-agent health for the organization, and reports evidence that is loading, unavailable, or unknown as such rather than as zero coverage. The `telemetry.query` endpoint gains an optional `include_dimension_values` flag, defaulting to true, so callers that only need aggregates can omit per-row dimension values.
- b8ed073: Share OAuth wire constants and validation primitives across issuer and downstream-client flows without changing their wire behavior.
- ee613dc: Preserve onboarding task visibility and verified completion across guided setup, and support focused identity, marketplace, logging, and traffic tasks without changing existing task selections.
- 718a2e9: Add staff controls for onboarding presets and explicit task selection, with confirmation before replacing a draft. Seed a customized Security selection for the demo organization.

## 2.10.1

### Patch Changes

- 85734c6: Load delegable API key permissions for all of an agent's MCP servers in one request instead of one per server, so the create API key dialog no longer fails with lock timeouts on agents with many servers.
- aa82c9f: Recheck live authorization before delegated credential refresh, scope claim cleanup to its issuer, and quarantine rotated credentials when identity verification is unavailable without replaying them. Clear terminal configuration secrets and preserve retryable provider dependency failures.
- 9d3e030: Reject federated delegation retries when the trusted issuer URL has changed, even if issuer and client IDs are unchanged. Revalidate private endpoint authority before consent actions consume retry state or access credentials, preserving consent state when authority has been revoked or repointed.
- 9847774: Hook ingestion now records a trace span for each gating and persistence step (quarantine and spend gates, risk scan, warn acknowledgement, shadow-MCP guard, idempotency claim, skill activation, event persistence, MCP inventory caching), so slow gating requests can be traced to the step that stalled instead of showing as an unexplained gap under `hooks.ingest`.
- fce61bb: Serialize project-bound agent creation with project deletion. Show the agent creation empty state when a project has no visible agents, and align settings headings with their visible controls.

## 2.10.0

### Minor Changes

- 8df3dad: Agent API keys can now poll `agent.getPlugins` when the agent holds the new `org:device_agent_sync` grant. The response includes the agent's principal, and plugins resolve for the agent, its roles, and the org wildcard. Adds the agent-runtime-safe `org:device_agent_sync` and `org:hooks_ingest` scopes in registry and delegated-policy version 2.
- 8df3dad: Agent API keys can now send hook events when the agent holds the `org:hooks_ingest` grant. Events are attributed to the agent itself: a self-reported `user_email` or cached session identity never re-attributes them to a person, and agent sessions are stored without requiring an email. The OTEL and LiteLLM ingestion endpoints continue to reject agent keys.
- fa8710d: Attach owned upstream accounts to agents with exact session and grant-generation checks throughout OAuth and tool execution.
- e23ba04: Adds the oktaResourceConnections API: per-server Cross App Access readiness derived from the upstream authorization server's advertised grants, the recorded AI agent, and the Okta resource connections the administrator confirmed.
- b5fa7ca: Retain encrypted OIDC delegation credentials with lazy renewal, bounded consent retry, and sanitized organization-admin status.
- 0541e99: Allow organization administrators to move user-session issuers between project and organization scope, or consolidate one issuer into another after reviewing an impact and conflict preflight. Migration preserves clients, sessions, consents, CIMD allowlists, remote-session credentials, and attached resources while auditing the source retirement. Access tokens bound to the source issuer are rejected by repointed servers until the client refreshes, which succeeds against the migrated session. Client registration, session minting, refresh rotation, consent, and remote-login callbacks now lock and recheck the issuer they write under, so a write that raced a migration or delete is rejected instead of landing on the retired issuer.
- 40279e9: Organizations now verify a domain before setting up single sign-on. WorkOS refuses to start an SSO connection until a domain is verified, so the IdP and SSO page gains a Domain verification card that opens the WorkOS Admin Portal. Once verified, the card lists every verified domain, because SSO only applies to users on those domains. Until a domain is verified, the Single Sign-On and Directory Sync cards are dimmed, their Configure buttons are disabled, and an amber warning explains why. The setup board adds a "Verify your domain" task that the identity provider task now depends on. Organizations that already have an active SSO connection are treated as verified and are not blocked.
  
  The verified domains are kept in sync from WorkOS events: `organization_domain.verified` adds a domain, `organization_domain.deleted` removes one, and `organization.created` / `organization.updated` replace the list from the organization's full domain set. Onboarding status reports `domain_verified` and `verified_domains`.
- a03357f: Scope agent delegation to a selected MCP server while preserving live policy exclusions. Require explicit permissions when creating or rotating agent keys.
- 11c951b: Scope agent MCP credentials to live delegable access, support agent-owned upstream account bindings, and preserve agent identity in sessions and usage views.
- 8794f71: MCP servers can select an existing organization- or project-owned user session issuer during creation or from authentication settings. Interactive creation prefers a sole organization issuer, requires a choice when several exist, and keeps project-specific issuer creation as an explicit fallback. Organization-owned issuer settings remain read-only from project pages.
- 42135ec: Add the read-only `list_watchdog_findings` Platform MCP tool for rule-level Watchdog alerts, affected users and client surfaces, and fully redacted sampled evidence.
- 2fb01cf: Accept the workload assertion grant at the MCP token endpoint, behind the agent authorization rollout. A JWT bearer request that presents no client authentication exchanges a workload's platform-issued identity token for a session scoped to the named MCP server. The grant resolves the token's issuer to a trusted workload issuer, verifies it against that issuer's published keys, requires exactly one audience naming the endpoint, refuses a replayed token, admits the subject through the tenant's workload admissions, and requires a live assigned agent. The session has no client and no refresh token, lasts 15 minutes, and carries the endpoint's issuer, including the authentication host for issuers that opt in. Where the grant is accepted, the authorization server metadata lists `jwt-bearer` in `grant_types_supported`. Every verification or admission failure answers the same `invalid_grant`; outages answer 503 and rate limits 429, both with `Retry-After`.

### Patch Changes

- 6b39418: Request logs for the device-agent endpoints (`agent.getPlugins`, `agent.reportAIScan`, `agent.reportSessionMoved`, `agent.createSessionHandoff`) now identify the machine as well as the credential. The `Gram-Device-Serial`, `Gram-Device-Hostname`, and `Gram-Device-Environment` headers an agent reports land on the request's wide event as `gram.agent.device.serial`, `gram.agent.device.hostname`, and `gram.agent.device.environment`, so devices in a fleet sharing one organization install key can be counted and told apart without joining ingress logs for client IPs. The serial is recorded as reported rather than hashed — it authorizes nothing and is the key MDM inventory uses — and is normalized exactly as the stored per-device heartbeat is, so placeholder serials from white-box hardware are dropped instead of collapsing a fleet into one device. A value the agent does not report yields no attribute at all. Agents predating these headers report none of them and stay unidentified in the logs until they upgrade.
- f120307: Classify automatic OAuth client registration failures as unreachable or refused and record bounded diagnostics for Dynamic Client Registration and Client ID Metadata Document callbacks.
- 8771101: Require https for workload issuer identifiers and their `jwks_uri`. An assertion naming a plain-http issuer is untrusted, and an issuer row with a plain-http `jwks_uri` is refused before any key set fetch.
- ff75a7c: Adds a nullable `creation_source` column to `organization_metadata` so the flow that created an organization can be recorded.
- aa2f201: Records the flow that created an organization and shows it as "Created via" on the admin organization record, marking organizations created through the platform-admin prospect flow. Organizations with no recorded source read as "Not recorded".
- 8c8a1dc: Anthropic inference hooks now return a verdict within the provider's default five second timeout instead of being cut off mid-evaluation. Feature flags are resolved once per delivery rather than once per scanned input, inputs are scanned concurrently, and when a long transcript still cannot be fully evaluated in time the request is denied with a retry message while the messages that were evaluated are checkpointed, so the retry only scans the remainder.
- 8771101: Optionally serve the per-server MCP OAuth authorization server on an alternate authentication host that carries no MCP traffic, configured with `GRAM_AUTHENTICATION_HOST_URL`. A user session issuer opts in with `use_authentication_host`. For its `/mcp` and `/x/mcp` servers the host answers the authorization server routes (metadata, register, authorize, consent, token and revoke), and returns 404 for everything else and for every issuer that has not opted in. Opted-in servers announce the authentication host as their issuer in authorization server metadata, protected resource metadata, authorization responses and minted tokens, while the resource stays on the MCP host. Authorization server metadata is served only on the host its issuer names. The ID-JAG exchange is not accepted on the authentication host.
- 6efa45c: Splits the Okta AI agent setup into separate checklist steps, ending with setting up a first Cross App Access connection. Speakeasy now ticks the linked app steps from the applications sync, flags a linked app that is inactive or has nobody assigned, and collapses the checklist once setup is complete. The checklist moves above the connection details.
  
  The checklist item `key` is now an enumerated value in the API. The Okta settings code is reorganized by tab with no change in behavior, and links to settings URLs that were never released are removed.
- 6efa45c: Okta readiness dashboard: gate the applications snapshot on a clean verification and explain a degraded connection inline, scroll to the connection card after verifying, show when a degraded check ran, confirm before resetting a Cross App Access confirmation, surface confirmed rows under the Needs action filter, fit the readiness table at 1440px, disambiguate duplicate app instances, say Speakeasy consistently in the console checklist, move Sync now feedback to a toast, and fold the Okta page into the Identity page as concern tabs (`identity?tab=sso|provider|applications|cross-app-access`; `/okta` and `identity?tab=okta` redirect there) with a vendor-neutral provider picker. The console checklist is now two groups, Connect and Cross App Access setup, with the steps a verification can observe ticked automatically, the per-app steps left to the Cross App Access tab, and the agent credential step deferred until the token exchange consumes it.
- 494418a: Platform GCP credentials that impersonate a service account in Speakeasy's own project now record the own-project exemption on create and update, so the identity provider signing credential the runbook creates is usable. Creating, updating and deleting platform credentials requires a fresh platform admin session. A new `GRAM_IDENTITY_PROVIDER_SIGNING_SERVICE_ACCOUNT` setting pins which service account the signing credential may impersonate, checked when a key is provisioned or rotated and on every client assertion signed with a managed key.
- efe2924: Plugin package publishes triggered by someone who is not a member of the project's organization, such as a Speakeasy admin editing a customer's MCP servers, now publish right away under an existing organization member instead of failing and waiting for the hourly sweep. Publishes that cannot find any member are recorded once instead of being retried.
- 8771101: Refuse workload assertions whose JOSE `typ` header marks them as a WIMSE Workload Identity Token (`wit+jwt`) or an RFC 9068 access token (`at+jwt`). These credentials must never be exchanged as bearer grants, so they are rejected before any key set is fetched. Assertions with no `typ` or any other value verify as before.
- 9770a19: Realtime risk enforcement now truncates scan inputs at a 50 KiB default instead of 1 MiB, with the limit adjustable through a feature flag. This reduces timeout-driven fail-open scans for large prompt attachments.
- 11e3d4e: The `gram-risk-llm-analyzer` feature flag now selects a risk engine mode per organization: `off` keeps the gitleaks, Presidio, prompt-injection and destructive-tool engines; `shadow` keeps those engines enforcing while the fine-tuned risk model also scans the same traffic so its verdicts can be compared, never denying a request on its own; `llm` swaps the engines for the model as before. Organizations on the existing boolean flag keep today's behaviour until the flag is switched to multivariate in PostHog.
- d1534b0: Organizations running the `shadow` risk engine mode now keep the fine-tuned risk model's verdicts in the findings store, marked so they can be compared with the legacy engines' findings per message. Shadow findings are never enforced and never appear in Risk Events, the Dismissed listing, the overview, signals, the Watchdog, reveal or OpenTelemetry data exports.
- 2c35119: Hooks session state is now bound to the project that owns it. Session MCP inventory snapshots, their inventory-read status, and the session agent variant are cached per project, and only a sender authenticated to that project can write them. A hooks key from one project can no longer change what the shadow-MCP guard reads for the same session id in another project. MCP inventory reported by unauthenticated Claude hooks is no longer recorded. The first project to attribute a session claims its cached identity atomically; that identity is only returned to its own project and can't be replaced by another, so another project's OTEL export can no longer redirect a session's unauthenticated hooks. Hooks buffered by an authenticated request are only flushed by that project. Sessions already in progress at deploy lose their cached inventory snapshot until their next inventory report.
- 8771101: The MCP OAuth token endpoint now checks `grant_type` before it authenticates the client. A request with an unsupported `grant_type` gets `unsupported_grant_type` even when it has no client credentials or has invalid ones. The `authorization_code` and `refresh_token` grants still require full client authentication. A JWT bearer request that has client credentials is still an authenticated ID-JAG exchange. A JWT bearer request with no client credentials gets `invalid_client`, the same response as before.
- 40a1936: Update weekly billing emails to summarize agent session storage, risk scanning, and MCP gateway egress from product meters. Show estimated spend only for pay-as-you-go organizations and compare usage across completed billing-cycle days.

## 2.9.0

### Minor Changes

- 52ebc1b: Add an admin spend breakdown API and organization billing visualization for every account type, including organizations without a Stripe subscription. Reuse exact server-calculated storage, per-scanner risk, and MCP egress estimates at current PAYG list prices, with product selection, billing-cycle and custom date ranges, daily/weekly/monthly grouping, and cumulative views. These usage comparisons are not invoices or contracted charges.
  
  Display USD amounts rounded to two decimals while retaining exact arithmetic. Use consistent, theme-aware product colors across spend and usage graphs: blue for storage, purple for risk scanning, and amber for MCP.
  
  Preserve the last successful estimate while changing date ranges and if a new range fails to load. Distinguish nonzero amounts that round to zero with a sub-cent marker rather than displaying them as zero.
  
  Keep the customer spend endpoint restricted to PAYG organizations. Admin requests require the existing admin authentication and resolve the requested organization by ID or slug.
- 8fa1872: Add a shared admin support matrix with CSV import, editable coverage, and integration recommendations that include remaining coverage gaps.
- 7ea4e5b: Adds the identityProviderConnections management API for connecting an organization's Okta tenant. It is gated behind the okta-connections flag and unavailable until GRAM_IDENTITY_PROVIDER_SIGNING_CREDENTIAL_ID is set.
- df903af: Reconciles each verified Okta connection's applications and assignments into a snapshot on a schedule, with syncApplications and listApplications on the identityProviderConnections API.
- 57551be: Add `analytics.dimensionValues`: the values a dimension holds inside a window, most frequent first, resolved after the dataset collapses its observations. What Explore's filter pickers read.
- c8c3c90: Add the `analytics` service: `analytics.query` runs a grouped or ungrouped query against a catalog dataset by field name, never by table or SQL, and `analytics.describe` serves the catalog the builder is generated from. Ships beside `telemetry.query`; nothing migrates.
- b277670: Add the `explore` service: saved queries, Explore's one server-side object. Any member can save and update; a spec is validated against the catalog on save and again on read, so a catalog change fails visibly instead of returning wrong numbers. Deleting someone else's query needs project write access. Every change is audited.
- 85ad1d0: Add a metered-product spend breakdown endpoint and stacked billing chart for agent session storage, per-scanner risk scanning, and MCP egress. Show exact server-calculated estimates at current PAYG list prices with daily, weekly, monthly, cumulative, product, and date-range controls. Inference, credits, discounts, taxes, and billing adjustments are excluded; these ordinary-usage estimates are not invoices.
  
  Restrict spend estimates to PAYG organizations using server-owned availability. Other plans return `unsupported_plan`, empty products, and a `"0"` total without querying usage; the dashboard hides the entire spend section while retaining the ordinary usage explorer.
- d52b737: Add a structured Remote MCP `probeURL` endpoint with availability, authentication, invalid-response, and unreachable outcomes while retaining the deprecated `verifyURL` endpoint for compatibility.
- 728a2bb: Label workload sessions on the MCP Sessions page. `userSessions.list` now returns a `workload` object for `workload:` subjects, with the workload issuer's name and URL, the external subject, the assigned agent and its state, and every admission (project or organization tier) currently letting the workload in. The dashboard marks these rows as workloads rather than people. The revoke dialog lists the controls that can stop a workload, from narrowest to widest, and shows which ones stop it from reconnecting. Revoking a workload session ends only that session: the workload can exchange a new token and reconnect.

### Patch Changes

- fb54e6b: Add the agent_events and agent_metrics ClickHouse tables. Nothing reads or writes them yet.
- 383d272: Add the projection from normalized OTLP log records and spans into agent_events rows, and teach the OTLP dialects to classify what a record is in agent vocabulary. Nothing consumes it yet.
- 68bd741: Add the streams consumers that write normalized OTLP log records and spans into the agent_events ClickHouse table.
- 081e3cc: Adds internal provisioning for identity provider connection credentials: a per-connection KMS signing key published through the existing key set and remote session client path. Rows it creates are read-only through the organization APIs.
- ea505e0: Adds the okta_applications, okta_application_assignments, and okta_application_reconcile_runs tables and the applications sync cadence columns on okta_identity_provider_connections.
- 901a405: Adds the okta_resource_connections table recording, per identity provider connection and upstream resource, that the administrator created the agent-to-resource connection in the Okta console and the audience they configured.
- 1858d1a: `analytics.describe` flags the fields a dataset opens on, so Explore starts each dataset on a sensible breakdown without per-dataset knowledge in the client.
- 2f8b5ab: Add the semantic catalog for agent session data: the sessions and tool_calls datasets, their typed fields, guardrail constants, and the source queries that de-duplicate and collapse agent_events to each dataset's grain. Nothing serves it yet.
- e9df905: Add an optional second step in Platform MCP setup for bringing existing remote MCP servers from Claude Code into Speakeasy management. The reviewed workflow verifies the agent's connection, requests informed discovery consent or a sanitized manual inventory, and prefers catalogue entries matched by endpoint or confirmed provider/name before using custom URLs. It confirms the destination and selected servers and reports each registration separately. Authentication stays in Speakeasy without migrating local credentials.
- 45b8b2c: Anthropic inference hooks now distinguish archived transcript attempts from successfully evaluated history. Only accepted content can be skipped on later deliveries; denied or interrupted assistant/tool scans are retried, while corrected transcripts can recover. Concurrent deliveries use optimistic checkpoint updates without holding database connections during scans, and repeated transcripts longer than 512 messages no longer append duplicate archive rows. Unknown or ambiguous history is conservatively rescanned within the existing request deadline.
  
  The accepted checkpoint is a last-known-good optimization, separate from attempted messages archived for the UI. Incomplete scanner evaluations preserve existing fail-open behavior but never advance acceptance, so a later delivery retries uncertain assistant/tool content. Concurrent successful deliveries both allow: a compare-and-swap conflict leaves the winning marker untouched, while database, context, and deadline errors still propagate.
- 54605e7: Tightens DPoP nonce challenge parsing to the DPoP scheme, canonicalizes the Okta org URL so it matches the proof, and reuses the verification token when its grant covers the default scopes.
- c2977dc: Cascades okta_resource_connections from the snapshot app instance instead of a partial SET NULL that nulled the tenant columns and made revoke fail.
- 72128df: Include all PAYG metered prices in Checkout, preserve resumable billing setup, and apply trial conversion only after confirmed completion. Handle delayed completion and subscription deletion without losing inference-key conversion or post-checkout cleanup, preserve existing Checkout sessions, and show setup actions only to eligible users.
  
  Remove the obsolete platform-admin TUM contract controls and contract price estimator from the billing page.
  
  Show the PAYG risk scanning rate of $0.99 per million tokens scanned and MCP gateway egress rate of $20 per GiB alongside token management pricing.
  
  Place Payment beside PAYG pricing on wider screens and stack them on smaller screens. Prioritize payment setup and recovery above usage, keep healthy subscriptions usage-first, and retain the Organization eyebrow at the top of the billing page.
  
  Use Agent session storage as the billing product name and Stored sessions for usage labels and charts. Rename the Meter usage section to Usage without changing token-based metering or rates.
- f8d0d7d: Add the `migrate-mcp-between-projects` skill to the Platform MCP plugin. It walks an administrator through redeploying one Platform-managed MCP server from an explicit source project to an explicit target project in the same organization: read the source shape, acknowledge what can and cannot be copied, re-register the same catalogue entry or remote URL in the target, finish secure setup and provider attachment there, verify fresh readiness, distribute to one exact plugin, and only then optionally disable the source with a rollback path.
- ec48cc9: Add the queries table: Explore's saved questions, scoped to a project with a recorded creator. Nothing reads or writes it yet.
- 5ad2b81: AI integration syncs now stop retrying when the provider rejects the request outright (HTTP 400/401/403/404/422), show the provider's reason on the integration, and pause the schedule after repeated rejections instead of retrying forever. Chat analysis and skill efficacy judging retry transient model failures without failing the background task, and expected API responses such as permission denied or not found are no longer reported as frontend errors.
- 9059ae1: Allow staff to enable Tailscale private access for an organization from the admin feature controls without requiring a separate PostHog rollout flag.
- 6150428: A tunneled MCP server that drops its connection mid-request now returns a JSON-RPC error that says the request may have already run, instead of an HTTP 502.
- 728a2bb: Add a `workload` principal type and give workload sessions a real actor. A workload holds no grants of its own, so a grant written against a `workload:` principal is refused; authority reaches it through its assigned agent. A `workload:` session subject carries its workload principal on the request context and admits through that agent, so authorization evaluates the machine instead of refusing it. The workload never resolves through user principals, so it cannot pick up the organization-wide `user:all` grants. Workload sessions follow the agent authorization rollout, stop authorizing once their issuer is deleted, and their authorization challenges are listed with a `workload` principal type.
- 728a2bb: An MCP request carrying a workload session token that has been revoked or has expired, or whose workload no longer has an active assigned agent, now gets a `401` with `WWW-Authenticate: Bearer ..., error="invalid_token"`, so the client drops the token and requests a new one instead of retrying with it. A tool denied by the assigned agent's policy still returns the usual permission error, and human sessions keep their existing challenge.

## 2.8.0

### Minor Changes

- fc270cd: Allow organization administrators to configure the exact remote-session issuer and client pair Gram uses for trusted identity-provider login. The API validates tenant scope, required upstream scopes, and token-endpoint authentication, audits effective link changes, and prevents linked clients from being invalidated or deleted.

### Patch Changes

- 30d5584: Adds storage for organization-scoped Okta identity provider connections.
- 2c13f85: Caller-canceled enforcement lane failures no longer count as enforcement degradation. Deadline and other lane failures still degrade.
- bba144d: Show the no-data state on a tool usage timeline whose every bucket is empty, rather than a labelled but blank chart, and stop the log detail sheet from holding the previous record's payload on screen while the next one is highlighted — one call's arguments could appear under another call's heading
- 249dd28: Add an injectable Okta Management API client (`server/internal/thirdparty/okta`) with private_key_jwt + DPoP authentication, nonce and rate-limit handling, and an in-memory fake for tests. The client is not wired into `deps.go` yet; wiring lands with the first consumer.
- 2b12f7b: OTLP exports accepted on `/otel/v1/logs` and `/otel/v1/metrics` now also run the hooks telemetry writers, so Claude Code and Codex usage exported to the native ingest endpoint is attributed to users and counted on usage, cost, and identity pages. Previously those exports only reached the Event Feed.
- dc5fa70: Route PostHog SDK logs through the structured logger and evaluate feature flags individually so local evaluation warnings no longer land as errors on every flag check.

## 2.7.0

### Minor Changes

- 4be868f: Accept ID-JAG JWT bearer grants at user session token endpoints configured with a trusted remote session issuer. Successful exchanges issue short-lived, resource-bound access tokens without refresh tokens, and authorization server metadata advertises the grant only when the issuer is configured to accept it.
- 6f6ab02: Replace the admin trial extension action with Change end date. Operators can shorten or extend a running trial to any future UTC calendar date, with an audit record of the previous and new end dates. New and restarted trials still default to fourteen days.
- 6f0271b: Capture Pi (pi.dev) sessions, and enforce policy on them, alongside the agents
  Gram already observes. Pi has no hook configuration dialect to render into and
  no MCP client of its own: its only integration point is a TypeScript extension
  loaded into the Pi process. The observability package for Pi is therefore a
  generated extension that forwards Pi's lifecycle events to the hooks relay over
  NDJSON stdio, where the existing redaction, credential, and decision paths turn
  them into canonical hook events. Prompts, tool calls and their results, per-turn
  tokens and cost, and session start/end all land in the dashboard under the `pi`
  source, and a policy deny blocks the prompt or tool call inside Pi rather than
  being reported after the fact.
  
  MCP for Pi comes from third-party extensions that bridge servers in as ordinary
  Pi tools, which leaves tool names as the only signal that a call left the
  machine. The relay reads the config those extensions share (`.pi/mcp.json`,
  `~/.pi/agent/mcp.json`), reports the servers a workspace can reach as an
  inventory snapshot at session start — with credentials redacted — and attributes
  tool calls to the matching server so Pi traffic is visible to Shadow MCP rather
  than appearing as unattributed local tools.
  
  The package is downloadable per platform from the plugins page, ships in the
  published marketplace repo for extraction into `~/.pi/agent/` or a repository's
  `.pi/`, and `speakeasy-hooks install --provider=pi` renders the same extension
  locally. Pi also joins the setup walkthrough and the shared agent-provider
  catalog, so it carries its own name and mark everywhere a captured session's
  source is shown.
- 8fafae0: Remote session issuers can be bound to a tunneled MCP server, so Gram routes persisted issuer metadata refreshes and back-channel OAuth calls through the tunnel when the authorization server is unreachable from the public internet. That covers the whole back channel: the code exchange, token refresh, revocation, dynamic client registration, the issuer's JWK Set, and the userinfo and introspection calls that name a session's owner. Every issuer endpoint routed through the tunnel must be reachable from the same local origin as `TUNNEL_LOCAL_MCP_URL`; the agent pins tunneled requests to that origin while preserving their paths and queries. Discover by URL still uses Gram's direct egress; private issuer endpoints, including the DCR endpoint, can be entered manually in issuer settings. Platform admins can manage the binding from the issuer settings page; tunnel bindings and tunneled dynamic client registration remain platform-admin-only. Adding an MCP Catalogue server whose provider is already set up as a bound issuer is refused rather than registered over direct egress. Replacing a client registration the identity provider no longer recognizes also rides the binding, so a private provider's clients recover on their own instead of failing every login until an administrator re-registers them by hand.
- 8464d04: Add `private_key_jwt` authentication for remote OAuth token exchanges and refreshes. Remote session clients can select an attached organization JSON Web Key Set and configure whether signed client assertions use the issuer URL or token endpoint URL as their audience.

### Patch Changes

- f7ae834: The MCP gateway now recognises which AI tool is calling it and enforces the organization's decision for that tool. A caller is matched by its CIMD vendor key, its OAuth client id, or the client name it reports at initialize, and a tool the organization has blocked is refused at the gateway. Blocking only takes effect for callers that present a CIMD client id; anything else stays unreviewed.
- 74257f7: MCP server and Platform MCP logins now reconcile organization memberships from WorkOS before checking access, the same way dashboard login does, so a valid member no longer needs a separate dashboard login to connect. Membership additions from WorkOS also drop the cached organization list immediately.
- a5d8539: Assistants can authenticate to CIMD-capable MCP OAuth servers with a stable Client ID Metadata Document instead of dynamic client registration. The existing one-client-per-assistant DCR path remains the default and the fallback when CIMD is unsupported.
- df885d9: Shadow AI now reports ChatGPT Classic as running, not just installed. The scan target carries the app's process name alongside the bundle id it already had, so a device agent distinguishes the app being open from the app merely being present. Classic stays distinguishable from the current ChatGPT app, which ships under a different bundle id.
- a191074: Shadow AI now detects the current ChatGPT desktop app, which ships under a different bundle id than ChatGPT Classic and so was previously invisible to device scans. The two builds are separate targets: an organization sees which of them a device has installed and running, and can decide about each.
  
  The ChatGPT gateway matchers move from the Classic target onto the new ChatGPT one. Both builds authorize through the same documents, so the gateway cannot tell them apart and a decision recorded against Classic would have reached every ChatGPT caller. An organization that blocked ChatGPT Classic to refuse ChatGPT traffic should record that decision against ChatGPT instead; Classic remains visible on the device but is no longer enforceable on its own.
- 0fecf64: Assign access challenge roles before resolving requests.
- e599d45: Serve the hooks@0.3.30 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 29b0b09: Reduce noisy failures from canceled guardrail workbench evaluations and limit oversized session replays. The workbench now reports when a session contains more messages than the replay can evaluate.
- 57312da: Grant marketplace repo collaborators admin access so platforms that gate marketplace setup on repository admin — such as Cursor's "Serve Marketplace From Cursor" — can be enabled without editing the repo on GitHub.
- 5d874f2: Shadow AI now detects Pi (pi.dev) on enrolled devices. The scan target catalog gains Pi as a coding harness, matched by its `pi` binary and process name and by its `~/.pi` configuration directory, so a device running Pi is reported instead of coming back clean. Pi ships no MCP client of its own — servers reach it only through third-party extensions that register them as ordinary Pi tools — so it joins as a detection-only target: it publishes no client identity document, and a decision about it is recorded but not enforceable.
- f7ae834: Platform MCP gains two Shadow AI tools. `list_shadow_ai_inventory` returns the AI tools an organization's devices have been seen running, with each tool's access decision; `list_ai_scan_library` returns the scan target library those detections are matched against. Both require an org admin on every call.
- 4918df0: The Watchdog page now shows when risk analysis last ran: "Analyzing now", "Last analyzed 4m ago", or "No recent analysis". The same status is available as `risk.getAnalysisStatus` in the management API and as the `get_risk_analysis_status` Platform MCP tool.
- 253fb3c: Test-only: drive workload assertions against a dev-idp standing in for the workload platform, served over HTTPS with real discovery and a published key set: verification with a key set fetched over the network, including key rotation and an unreachable issuer, and the full admission pipeline over real issuer and admission rows, covering tenancy, withdrawn issuers, project-tier isolation and the absence of requests to an untrusted issuer. devidptest gains opt-in TLS, key rotation, stopping and request counting to support it
- 3784893: Add a `workload` kind to the session subject URN, so a machine vouched for by an external issuer can be the subject of a Gram-issued session. The identity carries the issuer alongside the subject it asserted, since a `sub` is unique within an issuer and never across one

## 2.6.0

### Minor Changes

- f5fb216: Operators can start or restart an enterprise trial from the admin organization overview trial panel, including orgs that never trialled and expired trials that have not converted or been demoted.
- 9277ff7: Enrich remote sessions from verified JWT access tokens (RFC 9068): when the exchange or refresh returns no ID token and userinfo names no identity, a JWT access token signed by the issuer's published keys supplies the subject, email, and scopes. JWKS consumers now honour an explicit key_ops, keeping a key only when it names verify.
- ef652ab: Re-check idle remote sessions that carry no refresh token or refresh expiry on a keepalive sweep, so a revoked no-expiry credential reads rejected (or inactive when the provider's introspection says so) within the re-check interval without anyone opening the consent page. A grant is due once its last verdict, or its connection when it has none, is older than the interval, so a fresh connection is left to the connect-time verification. The sweep runs on the server process, is paced per issuer host fleet-wide, records nothing for tunneled members whose tunnel is down, and reports its probes under the new `keepalive` trigger on `gram.remote_session.validation`. `--remote-session-recheck-interval` (`GRAM_REMOTE_SESSION_RECHECK_INTERVAL`) defaults to 24h; zero or negative disables the sweep.
- 8936131: Gateway server instructions are editable: the gateway settings tab gains an Instructions section, and the metaMcp update endpoint accepts `instructions` and `instructions_mode`. Custom text is appended to Gram's built-in drill-down guidance by default, or replaces it when the mode is set to replace. Gateways without custom text keep serving the built-in text.
- 8710c79: Add incremental meter usage reporting for stored-message tokens, MCP ingress/egress bytes, and risk-scanning volume. The additive `usage.getMeterUsage` API returns exact integer daily totals and bounded facet breakdowns for UTC-midnight windows up to three calendar months. The API and dashboard report ordinary usage only; correction readings are excluded.
  
  The billing explorer now uses these readings while retaining independent contract-position and invoice estimates. Totals, daily averages, chart axes, and breakdown rows use compact KTok/MTok/BTok or binary KiB/MiB/GiB units, with full values available on hover. Project breakdowns show available project slugs consistently in charts and tables, falling back to IDs when unavailable. Switching breakdowns keeps the chart and legend synchronized, including transitions between total-only and stacked views. Reset sits beside the period controls and matches the Refresh button's sizing. API deployments must configure the dedicated `CLICKHOUSE_READ_*` connection with a SELECT-only reader before rollout; meter reporting never falls back to the writer connection.
  
  Insert-triggered materialized views maintain daily SummingMergeTree series without historical rebuilds. Queries sum unmerged increments and rank series in storage order with bounded top-six state. Duplicate deliveries count unless prevented by the producer or corrected out of band; raw-table replacement merges do not retract summary contributions. The single schema migration does not backfill existing readings, and no summary worker or publication privileges are required.
- 1c632ce: Recover automatically from expired upstream dynamic client registrations. Remote session clients now record the expiry the identity provider reported at registration. When a provider stops recognizing a client (`invalid_client` on refresh), Gram confirms it against the token endpoint and re-registers the client in place at the identity provider's registration endpoint before the next login, revoking the sessions bound to the old client. Organization administrators can also rotate a client on demand from its settings page.

### Patch Changes

- ff7b5fc: Refresh remote session issuer metadata reactively when an upstream answer says the stored endpoints drifted: a token endpoint answering 404 or 410 on refresh or code exchange, or an ID token signed under a key the issuer's published key set lacks, requests a refresh outside the daily cadence, at most once per issuer every ten minutes. A 404 or 410 carrying an OAuth error body (`invalid_grant`, `invalid_client`, ...) and a kid-less ID token are not treated as drift, and an issuer whose last refresh failed definitively waits for the hourly retry window instead. The `gram.remote_session_issuer.metadata_refresh` metric now carries the trigger reason and a `skipped_recent` outcome.
- 1eadeae: Refresh remote session issuer metadata reactively when the stored userinfo or introspection endpoint answers 404 or 410 without an OAuth error body, under the new `enrichment_endpoint_missing` reason on `gram.remote_session_issuer.metadata_refresh`. A 404 or 410 carrying an OAuth error body (`invalid_token`, `invalid_client`, ...) is the endpoint answering, not drift, and requests nothing. The refresh follows the existing reactive cadence: at most once per issuer every ten minutes.
- 8e15be1: Add a partial index on `remote_sessions` covering the keepalive re-check population (no refresh token, no refresh expiry) ordered by its due clock, so the re-check claim query walks the index instead of sequentially scanning the table on every tick.

## 2.5.0

### Minor Changes

- 17a5d8a: Persist RFC 9728 protected-resource display metadata (resource_name, resource_documentation, resource_policy_uri, resource_tos_uri) on the issuer a direct-remote Platform MCP attachment creates, re-probe it when the remote MCP server is updated, expose it on remoteMcp.discoverProtectedResourceMetadata, and link documentation, policy, and terms on the consent card.
- 8b5b56f: Add rollout-gated Tailscale private network setup and hosted MCP server network access controls.
- 10bfee9: Allow organization administrators to link a user-session issuer to an organization-level or global trusted remote-session issuer. Remote-issuer lifecycle preflights and mutations now protect active trust links, and metadata refreshes persist and revalidate the trusted issuer's public JWK Set atomically.

### Patch Changes

- efa78b6: Fix realtime risk enforcement failing open for non-UUID operation ids.
- 7fe38bd: Identity map syncs that lose the single-writer lock now defer to the running replacement instead of failing and retrying.
- ed85d07: feat(platform-mcp): enforce Shadow MCP approvals across direct-remote distribution
- 4b1bcd8: feat(platform-mcp): report Shadow MCP distribution admission and guide the reviewed workflow

## 2.4.0

### Minor Changes

- e28870b: Expose standalone admin global issuer management and regenerate SDK metadata while preserving legacy internal SDK operation naming.
- 7e1671c: Expose standalone admin image upload and public serving endpoints with a generated browser SDK.
- 1d9fb99: Add optional standalone admin asset storage configuration with explicit filesystem and validated GCS resolution.
- 5827550: Verify a remote session automatically when its grant is connected or reconnected, show the card as Verifying until the verdict lands, and drain in-flight verifications on shutdown.
- 83acd9e: Add a Verify action to the remote-session consent page that presents a stored credential to its upstream MCP server in a dry run of dispatch (connect and list tools) and records the verdict (valid, rejected by the member, or unknown) on the session, shown on the card.
- ad99b04: Enrich remote sessions from the issuer's userinfo and introspection endpoints: capture identity from userinfo when the exchange returned no ID token, and let Verify mark a grant inactive when the provider's introspection says its token is dead.
- 18582c0: Refresh remote session issuer metadata when a session flow uses the issuer: stale or never-fetched metadata is re-fetched off the request path and stored capability documents are re-projected onto the typed columns, audited under a new `system:` principal type that audit feeds display and that can never hold grants.

### Patch Changes

- beecb96: Support trusted standalone admin authorization for existing global operations while retaining tenant authorization boundaries.
- e65573a: Stop policing the shape of an AI scan target config dir. Any path the device agent can resolve is accepted, including one written with a trailing slash such as `~/Library/Application Support/com.openai.chat/`.
- 7f87390: Stripe Checkout trial conversions now switch the organization to payg instead of leaving it on enterprise.
- ae992a6: Index dynamic MCP toolsets in a scheduled background sweep so MCP requests no longer initiate Temporal indexing work.
- 6d2ded6: Show project names instead of project IDs when choosing MCP servers for a killswitch.
- 3606376: The risk policy create and update endpoints no longer accept the policy-level `message_types`, `scope_include`, and `scope_exempt` fields. New policies leave those legacy columns empty and updates carry stored values forward unchanged; scope through `detection_scopes` instead. The fields remain readable on a policy until the legacy scope migration folds them. The dashboard's secrets guide now scopes its default policy through a detection scope.
- 28f5a9a: Platform MCP risk policy tools no longer accept or return the policy-level `message_types` field. New policies leave the legacy scope columns empty and scope through `detection_scopes`; a stored policy whose legacy `message_types` still narrows it is reported as `raw_scope` until the legacy scope migration folds it.
- 9ca6e44: The setup board gains a Set up LiteLLM card, hidden by default until a platform admin reveals it. Its page creates a LiteLLM instance in place, shows that instance's proxy environment, guardrail fragment, and verification requests exactly as the AI Integrations page does, and confirms traffic from the instance's connection diagnostics. LiteLLM guardrail events no longer count toward the other-platforms card.
- 22a6232: Speed up the scheduled toolset index sweep so its discovery query no longer times out on projects with many HTTP tools.
- fe564b4: Read a workload identity's admission from the database, scoped to the caller's own project or the organization above it. Not yet wired to any request path.
- fe564b4: Admission for the workload assertion grant: check a verified assertion's subject against the workload identities an endpoint admits, keyed on the exact organization, endpoint issuer, external issuer and subject, behind an injected lookup that admits nothing until a policy is configured
- fe564b4: Admission for the workload assertion grant: resolve an assertion's issuer to the row the rest of the grant is built on, share one issuer resolution between the management API and admission, bound admission lookups per endpoint, and remember recent rejections in the shared cache so a repeated unknown issuer costs no query on any replica
- 5c280cc: Resolve a workload session issuer from an assertion's issuer URL, scoped to the caller's own project or organization. Not yet wired to any request path.
- fe564b4: Verify workload assertions against the keys published by their `workload_issuers` record rather than a remote session issuer row. Not yet wired to any request path.
- 37d7a90: Derive a workload assertion's replay identifier when the platform sends no `jti` — Google sends none and Microsoft Entra calls it `uti`. Client assertions still require one.

## 2.3.0

### Minor Changes

- 20d276c: Edit an MCP server's access one scope at a time, from a single list. Each principal — everyone, a person, a role — gets a row showing whether it can connect, view and manage the server, and each of the three can be changed on its own. A role that reaches the server through an organization-wide rule can now be narrowed or closed for that one server without touching the role elsewhere. Taking connect away no longer takes view and manage with it.
- 626fdfb: Add organization-level user session issuer management APIs with org-scoped issuer and CIMD client CRUD, deletion impact preflight, dependency guards, and project mutation isolation.

### Patch Changes

- 2cdbf54: Add a "Set up Anthropic observability" card to organization setup that turns on Anthropic inference hooks, which capture ordinary Claude conversations rather than only the ones a coding agent has. Speakeasy mints the endpoint Claude posts each conversation to; the card walks an admin through Claude.ai's own inference hook settings in one pass — pasting the endpoint, switching Enforce verdicts on, starting the rollout in Shadow mode — and saves the signing secret Claude reveals. It confirms traffic from the conversations the hook delivers rather than from hook events, which an inference hook never produces. The webhook URL and signing secret controls are now shared with the integrations sheet instead of written twice. The marketplace, Cowork and Claude Code card keeps every section it had under the name "Set up Anthropic admin controls", and is hidden by default.
- 1f69b26: Reshape organization onboarding around outcomes. "Connect identity provider" and "Directory sync" merge into one "Set up identity provider" card; publishing the plugin marketplace becomes a section at the front of the cards that need it instead of a card of its own; Claude Code and Claude Cowork (which the device agent cannot reach) move into a new "Set up Anthropic observability" card and every other coding assistant into "Set up observability in other platforms"; and confirming traffic becomes the last section of both of those cards, filtered to the platforms each one covers. Claude Code and Claude Cowork each get a step of their own on the Anthropic card, with every platform's instructions laid out inline in its step instead of behind a sheet. The board is now the only way into setup: the linear wizard at /setup/wizard and the Wizard/Board switcher are gone, and that URL lands on the board.
- 1c2321d: Move issuer URL canonicalization into its own package so more than one grant can share it. No behaviour change.
- 464823f: feat(platform-mcp): summarize Shadow MCP policy decisions

## 2.2.0

### Minor Changes

- cb77818: Allow admin operators to assign an initial Stripe customer ID only when both billing identifiers are unset. Fetch customer details from Stripe for an explicit confirmation and revalidate the customer before saving, without overwriting existing billing data.
- d1145b5: Add agent API key creation, listing, revocation, and rotation with exact delegated grants and bounded expiry.
- 3b59a94: Add agent-safe runtime scope metadata and independent agent management capabilities to authorization APIs and custom roles.
- 82beb97: Add human-only direct policy CRUD for first-class agents with allow-only runtime-safe grants.
- 25d1e5f: Add human-only APIs and setup controls for creating and managing first-class agent principals.
- 5fc3c35: Extend MCP sessions to agent subjects with delegated grants and live authorization checks during session admission and refresh, including cached refresh replay.
- 5ee3df1: Add durable agent owner-loss handling and human-only transfer and reassignment APIs.
- c33e850: feat: let organizations manage the Shadow AI scan targets their device agents probe for
  
  The list of AI tools the device agent probes for is now served per organization on `agent.getPlugins`, as a server-owned `ai_scan` key in the remote-configuration document: the Speakeasy defaults compiled into Gram, overlaid with the targets an organization adds or customizes through the new `agent.listAiScanTargets`, `agent.upsertAiScanTarget`, and `agent.deleteAiScanTarget` endpoints. Adding a target no longer needs an agent release, every change is recorded in the organization's audit log, and the served `list_version` is what agents echo as `target_list_version` on scan receipts. Organization admins cannot set `ai_scan` directly in the settings document.
- 42ec185: Connect Anthropic inference hooks from organization settings without environment variables. Receive signed Anthropic Enterprise inference hooks, archive deduplicated conversation history, and enforce project security policies before inference.
- eda3ac0: Expose synchronized organization and project dimensions in ClickHouse so internal reporting can group tenant activity by current slugs, account lifecycle, trial state, and integration flags.
- 08310ee: Allow disabling a project's observability plugin so it is omitted from the published marketplace and is not installed by the device agent. Marketplace settings changes are recorded in the audit log.
- 3823b3b: Advertise provider-hosted OAuth authorization server issuers for existing external OAuth configurations while retaining compatibility with metadata-backed configurations.
- 35c8572: Add issuer discovery and create, update, and clear operations for issuer-backed external OAuth configurations.
- 762cce3: Issuer metadata discovery now probes every well-known candidate and merges same-issuer OpenID Connect and RFC 8414 documents, so fields a provider publishes only in one of them (`jwks_uri`, `claims_supported`, ID token signing algorithms) are captured. Discovery and refresh also record the issuer's userinfo and introspection endpoints, back-channel logout and RFC 9207 support, and keep every member of the merged documents; the create forms accept the same fields so an issuer created from a discovery result carries them immediately.
- 10ef761: Remote logins now request `openid`, `email`, `profile`, and `offline_access` whenever the upstream issuer advertises them, on top of the client's stored scope or the issuer's `scopes_supported`; operators can pin a verbatim request per issuer with the new `scope_override`. A login or token refresh the upstream answers with `invalid_target` is retried once without the RFC 8707 `resource` parameter, while the resource stays recorded on the grant; operators can set `resource_indicator_supported` to false on an issuer that never accepts it. Issuers that advertise the RFC 9207 `iss` parameter have it validated on the callback, and the consent page offers a reconnect when a live grant lacks `openid` that a reconnect would now request.
- 7628708: Enforce live agent credential authorization against delegated permissions and current agent and owner policies. Reject inactive or expired credentials while preserving authentication errors on private MCP requests.
- 62c2b7d: Administer who can use an MCP server from the server's own Access page: grant people and roles, set what each one can do, and narrow a rule to particular tools or to tools carrying an annotation. Role authoring moves onto its own page, where permissions are picked from one searchable menu and narrowed on their own row.
- 7cea614: Add a Platform MCP tool that lists recent organization Event Feed entries for admins.
- 4dc6bcd: Project settings now show the project's display name and slug, and project admins can update the display name.
  
  The new session-authenticated `projects.update` endpoint validates and audits display-name changes, and the dashboard updates its project cache after a successful rename.
- 16760a4: Add project-scoped risk finding data exports that deliver new, non-excluded findings as privacy-safe OTLP log events without exposing matched content.

### Patch Changes

- cb77818: Show copyable Stripe customer and current subscription IDs on admin organization overviews, including customers without an active subscription.
- 6d56e97: Provide authorized hosted MCP project context for organization-wide API keys when executing platform tools, while rejecting conflicting project bindings.
- 7c5f3b7: Allow API keys to be bound to an authorized project during creation, while keeping organization-wide keys as the default. Display project bindings separately from permission scopes.
- c1dce38: Gateway activity now hides members no longer on the gateway, hook-observed calls on a gateway URL classify as the gateway instead of shadow MCP, and the activity charts link to the tool logs and insights pages filtered to that gateway.
- 551a5cc: Record background work in the audit log as the `system` acting surface instead of `unknown`, so an unknown surface once again means a request we could not attribute rather than a scheduled job.
- c9b03aa: Add Platform MCP drill-downs for masked MCP tool and skill usage by user, and keep MCP tool/error attribution scoped to the selected server at call level.
- 14adecd: Store imported AI provider chat messages and titles that contain NUL bytes by dropping the byte, instead of failing the compliance sync on that window.
- 8b94bdb: Name the `name` and `arguments` keys in the execute_tool description, gateway instructions, and missing-name error so clients stop guessing a `tool` key.
- 121bb70: Serve the installation page for MCP gateway endpoints instead of a not-found page.
- fba020d: Report AI agents appearing in an organization for the first time as `gram_activity`. Detections are stored per device and user, so a harness already known on one laptop looked brand new on the next one; an organization-wide check now distinguishes a genuinely new agent from a known one spreading.
- 8ce825d: Add the `growthsignals` package, which describes notable moments in Gram — organizations and projects created, MCP servers deployed, security policies written, members invited and joining — as a single PostHog `gram_activity` event with a stable property shape. It carries the activity taxonomy, the map from audit action to activity (including the pass-through name that gives uncurated actions coverage and the exclusion list that keeps high-volume noise out), the event builder, a repo-backed enricher behind a TTL cache, and the emitter that skips the demo organization and logs rather than returns capture failures. Nothing calls it yet, so no events are emitted and no behaviour changes.
- 7de739b: Report devices appearing in an organization's fleet as `gram_activity`. The MDM upsert now reports whether it inserted, which is the only way to tell a first sighting from a re-sighting, and a config's first successful sync is treated as a backfill rather than a stream of new devices.
- 15a033a: Report first-time signups as `gram_activity`, distinguishing an invited arrival from an organic one. The classification is made at user creation, the only moment it is knowable: a live invitation addressed to the new user means somebody asked them to join, and a moment later that invitation is accepted and the evidence is gone.
- f668cb0: Forward audited mutations to PostHog as `gram_activity` events. The `gram streams` process now runs a growth-signals handler alongside its existing webhook consumers, so every audited mutation — projects and MCP servers created, security policies written, members invited — reaches PostHog without any service emitting analytics of its own. Uncurated actions pass through under a normalized name so coverage is automatic, and a small exclusion list keeps high-volume noise out.
- 4f5364c: Serve the hooks@0.3.29 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- e08c584: Recognize Claude Chat Web and Claude Code Web in weekly AI surface adoption analytics.
- 512e4db: Prompt-based risk policies now all run on one benchmarked judge model, Gemini 3.5 Flash Lite, and the per-policy model picker is gone. The new model catches more of what a policy asks for and misfires less often than the previous default, at lower latency. Policies keep their temperature and fail-open settings.
- 891a0fb: Add a dry-run-by-default `pro-entitlements` backfill command that grants Legacy Pro organizations the enterprise-access entitlement bundle.
- 6699e08: Redirect to the login page after account-menu logout. Chromium never settles a fetch whose response includes Clear-Site-Data: "cache", so that directive is omitted. The page still navigates if logout rejects or stalls.
- 467f4ab: Internal: adds the nullable `project_marketplace_settings.observability_enabled` column, which will let a project opt out of publishing and installing its observability plugin. Nothing reads it in this release — `NULL` means enabled, the behavior every project has today — and the follow-up wires the setting into the publish, device-agent, and dashboard paths.
- da53b25: feat(platform-mcp): assign MCP access roles
- 38447a6: feat(platform-mcp): add confirmed, idempotent Shadow MCP access decisions
- 44c2834: Add privacy-safe Platform MCP tools for inspecting role, member, and configured MCP access.
- d5a914d: Clarify Platform MCP inventory with explicit backend kinds and supported management operations.
- 210e43c: Allow reviewed catalogue MCP servers to be registered in projects that also contain legacy toolset-backed MCP servers.
- f37862a: Add confirmed, idempotent Platform MCP tools for creating and updating custom MCP access roles.
- 7720707: Add privacy-safe Platform MCP reads for plugin assignments and assignment versions.
- 010aea2: Allow optional Platform MCP subject counts to be integers, suppression labels, or null.
- 6c065f9: Classify Platform MCP setup failures with privacy-safe categories and actionable next steps.
- 19ab66e: feat(platform-mcp): add privacy-safe Shadow MCP inventory and review reads
- fbdc29f: Stop the plugin rollout sweep from minting API keys under the `system` placeholder creator, and rewrite existing orphaned keys onto a real org member so auth can find them.
- 7e85736: Signing up again with an email that was deleted in WorkOS now reactivates the Gram user, restores RBAC access, and keeps signup off the book-a-demo gate.
- 976ed3d: Read OAuth error bodies on 2xx upstream token responses so a dead refresh grant reported that way (GitHub's `bad_refresh_token`) clears the stored refresh token instead of being retried indefinitely.
- f17d9de: Reject unsupported MCP protocol versions before authentication with error code `-32022`, including the requested and supported versions so clients can retry with a compatible version.
- c66b7f3: Remote MCP proxy `tools/list` results are now labelled `cacheScope: "private"` with `ttlMs: 0` on every response the per-tool `mcp:connect` RBAC filter handles. MCP 2026-07-28 reads an absent `cacheScope` as `"public"`, which licensed a shared cache or intermediary to serve one principal's tool inventory to another, and an inherited upstream `ttlMs` let the requesting user's own client keep serving a filtered inventory after the grants that shaped it were revoked. The label is applied whether or not filtering removed anything: a catalog that survived intact is still the product of the caller's grants, and it is the widest such catalog, so it was the most valuable one to leave unlabelled. Marking on attachment rather than on effect also keeps the label from revealing whether a caller was filtered, and keeps one paginated listing from taking a split stance across its pages. When nothing is removed the rewrite touches only the two caching members, so tools relay with their original bytes and per-tool fields the SDK does not model are preserved. Consent session-selection filtering, which already marked its results private, now clears `ttlMs` as well.
- 4e1bec0: Capture who an upstream grant belongs to from the OpenID Connect ID token an issuer returns at code exchange or refresh. The token is verified against the issuer's published key set and reduced to its claims; the consent card shows the result as "Connected as". Non-standard token response members are kept alongside, minus anything credential-shaped.
- 8eff70e: Add nullable columns to `remote_session_issuers` for the OpenID Connect and OAuth capabilities that drive session enrichment (`userinfo_endpoint`, `introspection_endpoint`, `introspection_endpoint_auth_methods_supported`, `id_token_signing_alg_values_supported`, `claims_supported`, `backchannel_logout_supported`, `authorization_response_iss_parameter_supported`) and for tracking discovery itself (`metadata_fetched_at`, `metadata_last_error`, `metadata_last_error_at`, `metadata_last_error_url`). Schema only; discovery does not populate them yet.
- eb14d70: Add nullable `scope_override` and `resource_indicator_supported` columns to `remote_session_issuers`. Schema only; nothing reads or writes them yet.
- 68d689f: Add nullable columns to `remote_sessions` for the identity an upstream grant belongs to (`upstream_subject`, `upstream_email`, `upstream_display_name`, `identity_source`, `enrichment`) and for observed token validity (`last_validated_at`, `validation_status`, `validation_reason`). Schema only; nothing writes them yet.
- 4e1fef3: Organization setup gets its "Enable logging" step back, in both the wizard and the board, with a single switch that turns on Enable Logs, Record Tool I/O, and Agent Session Capture together. The board marks the task done on its own once all three are on, and the wizard resumes past it. New organizations still start with the bundle enabled.
- 27dada0: Notify setup task assignees by email and allow assigned owners to verify onboarding traffic.
- 10d2a62: Attribute spend-cap changes to the surface the request came through, by carrying it into the workflow payload, so a customer's own change is no longer recorded as an unattributed write.
- 8c4d047: Preserve typed agent policy selectors in create and update request bodies and regenerate the dashboard API client contracts.
- a5eee05: Release typed prompt injection detection with bounded session context, one judge call per event, and policy-owned enforcement.

## 2.1.0

### Minor Changes

- 32500ca: Add organization-authorized setup task projection and update APIs with durable ownership, dependency state, and audit events.

## 2.0.0

### Major Changes

- aa0eddf: Stop reading and writing the collection registry link on external MCP attachments. `organization_mcp_collection_registry_id` no longer appears on deployment or catalog responses, is no longer accepted when adding an external MCP server, and is no longer copied when a deployment is cloned. Attachments that were published from a collection kept a null registry id; they still describe, but can no longer be redeployed. The column itself is dropped in a follow-up migration.
- 0809b17: Remove MCP collections. The `collections` service and its `/rpc/collections.*` endpoints are gone, along with the Collections pages and sidebar entry, the Publishing section on MCP server settings, the collection group panel in access grant rules, the "Catalog kind" filter on Sources, and the Collection origin label on catalog sources. Collection audit actions are no longer recorded or rendered. The backing tables and the `organization_mcp_collection_registry_id` column are dropped in a follow-up migration.

### Minor Changes

- f985a39: Attach a JSON Web Key Set to a remote session client. `remoteSessionClients` and `organizationRemoteSessionClients` each gain `attachKeySet` and `detachKeySet`, which set and clear the client's `json_web_key_set_id` behind the `customer_managed_encryption_keys` entitlement; the rest of client management stays ungated. The set must belong to the client's organization, a client that declares `private_key_jwt` cannot be left without one, and `jsonWebKeySets.delete` now refuses a set a live client still references, with `jsonWebKeySets.getDeletePreflight` reporting the clients that would block it.
- a2105d0: Add organization-authorized APIs for managing project-scoped data export destinations with transport-specific configuration and routes.
- 0442bce: Stamp gateway (meta MCP) identity on tool-call telemetry and emit gateway discovery events and dispatch metrics
- 6793315: Add gateway telemetry query support: observability overview meta MCP filter, gateway usage endpoint (funnel + member breakdown), and gateway rows in MCP activity
- 1d49919: MCP endpoints now validate the `Origin` header and answer cross-origin browser requests with 403, as the MCP specification requires, and MCP POSTs must be sent with `Content-Type: application/json` or are rejected with 415. Native MCP clients are unaffected because they send neither `Sec-Fetch-Site` nor `Origin`, and Gram Elements keeps working through the chat-session token's audience claim.
- aca4e5e: OpenClaw is now a first-class agent source. It appears as a single entry in the agent-type filter, and its sessions participate in prompt-to-response turn correlation using OpenClaw's own per-run identifier.
- ddbb145: OpenClaw sessions now contribute to the usage summaries. The per-turn usage and completed tool-call predicates in the attribute-metrics and chat-session materialized views previously counted only Codex, Cursor and OpenCode, so OpenClaw rows were ingested but skipped by every token, cost and tool-call aggregate. The change applies from deployment onward and does not retroactively aggregate existing OpenClaw sessions.
- 90f2703: Generate high-confidence skill improvement recommendations passively during efficacy analysis and feed them into the existing edit-suggestion workflow. New plugin packages and managed assistants no longer expose the active skill-feedback tool, while the ingestion endpoint remains available for previously installed clients.
- 3cec1a4: Show organization-scoped Shadow AI detections on each employee identity's Connections page, including device counts, signals, detected versions, and first and last seen activity.
- fa05d58: Tunneled MCP servers can record an RFC 9728 resource identifier (never dialed), at creation or later through the update form, which gateway consent stamps as the RFC 8707 resource on the grants its members mint. A tunneled backend is routed by its own derived provider issuer, accepting that grant when it is unqualified or names the recorded identifier — never a credential minted through another authorization server, since a tunnel's dial target is decoupled from the resource its identifier claims. Remote backends continue to match on recorded resource across the session's credentials. The lone-token routing fallback is removed on both surfaces: an unmatched credential is never forwarded.
- fa05d58: `tunneledMcp.updateServer` no longer requires `name`: like `allow_public` and `resource_identifier`, an omitted name leaves the stored value unchanged. Dashboard sections that edit a single field no longer send the cached display name alongside it, so saving one setting can never revert a rename that landed in between.
- 4988249: Toolset-backed MCP servers resolved through `mcp_endpoints` are now served under their `mcp_servers` row's configuration: visibility, issuer gating, the RBAC resource id for `mcp:connect` (per-server, per-tool, and the consent tool picker), and the variation-group override all come from the wrapper, and the toolset's own `mcp_is_public` / `user_session_issuer_id` columns are no longer consulted on that path. Bearer validation on toolset-backed wrappers accepts the legacy toolset-URN audience as a counted fallback (`mcp.legacy_audience_accepted`). A resolvable `mcp_endpoints` address whose backend is disabled or dangling is now a terminal not-found on every surface instead of falling back to the legacy `toolsets.mcp_slug` lookup, and every remaining legacy fallback resolution increments `mcp.toolset_slug_fallback` by entry point. No production traffic changes on deploy: no toolset-backed `mcp_servers` rows exist yet.

### Patch Changes

- ec94eae: Report per-user usage and audit actors accurately. The per-user metrics summary now counts Claude Code and Codex usage, which report tokens and cost on their own attributes rather than the generic `gen_ai.usage.*` path it read — someone working through either surface showed zero tokens and zero spend while the cost dashboard billed them in full. Audit log actors resolve against the directory at read time, in the feed, its actor filter and the admin activity list alike: every writer stores the acting user's email, so all three read as columns of addresses.
- 5419c11: Authz challenge logging now writes to ClickHouse in batches rather than one insert per event. The previous per-row insert held a pooled ClickHouse connection for the duration of a server-side flush, capping the subscriber's throughput and exhausting the connection pool shared with the other ClickHouse writers, so challenge, event feed, and risk finding ingestion could all fall behind a growing Pub/Sub backlog under sustained challenge volume.
- ddebe22: The remote MCP connect page now matches the dashboard and asks for less. A server whose single required service is not linked yet goes straight to that provider instead of showing an interstitial with one button; on a server fronting several providers, Connect is a full-page step so each provider stays its own decision. The header names the requesting client and the MCP server side by side, so a slug carrying the organization prefix is still readable. Tool access leads with "All tools" and reveals the picker only when the grant is narrowed, and request details sit behind a disclosure — except the local-address warning, which stays visible.
- beec8e0: The MCP connect page no longer shows a service as "Connected" when the stored credential would not be forwarded to that server (it was minted for another upstream, or before upstream resources were recorded); such a service now asks for a reconnect. A gateway call that finds no routable credential says so instead of reporting a rejected token.
- f284c2b: Data Exports now loads with a bounded number of requests for organizations with many projects.
- 5703c85: Device coverage no longer counts a cloud coding session as evidence that a developer's own machine is running the device agent. Cloud environments enroll with a single shared identity, so when that identity was a real person's address, their managed device could report as covered on the strength of a heartbeat from a sandbox. The agent now declares what kind of machine it runs on, and only heartbeats from an individual's endpoint satisfy the email-matched coverage fallback. Heartbeats from cloud sandboxes and shared servers are recorded separately, so the usage is still visible without inflating anyone's coverage.
- bbc16e0: Internal: adds the `device_agent_environment_syncs` table, which records device-agent heartbeats from machines that are not an individual's endpoint — cloud coding sandboxes, containers, and shared self-hosted servers. Nothing reads or writes it in this release; the agent poll starts populating it in a follow-up.
- 9dbeb4e: Gateways can now add hosted MCP servers as members directly from the Add member picker; previously only servers that already had a standalone MCP server entry were offered. A gateway also no longer serves a hosted member whose MCP server is turned off. The detail sidebar's readiness and at-a-glance counts now update live when members change, instead of waiting for a reload.
- 12f11ca: Gateway endpoints: fix issues found in prod E2E testing. Removing a gateway member now unbinds that member's upstream identity provider from the gateway's user-session issuer once no remaining consumer of that issuer still fronts the upstream, so a removed member's provider no longer lingers on the consent screen (correct even when an issuer is shared across gateways). A malformed (unparseable) JSON-RPC request body now returns the spec's parse-error code (-32700) rather than invalid-request (-32600). The consent screen shows a helper line explaining that access is disabled until a service is connected.
- 54fdd25: Hosted (toolset-backed) MCP servers resolved through `mcp_endpoints` now derive their identity from the resolved endpoint and `mcp_servers` wrapper instead of the toolset columns. The well-known OAuth documents key the OAuth slug and resource URL on the endpoint the request arrived at; session mint accepts any issuer-gated `mcp_server_id` and builds the issuer URL from the server's primary endpoint, with `toolset_id` mints resolving to the wrapper when one exists; the install page takes publicness and security mode from the wrapper (the toolset's external OAuth reference remains the only toolset input) and the install URL from the endpoint; instance MCP URLs come from the wrapper's primary endpoint. Legacy toolset paths are unchanged for servers without a wrapper, and no toolset-backed wrappers exist in production yet, so no traffic changes on deploy.
- ec94eae: Identity page widgets now honour the selected time range. The audit trail, authorization challenges and per-person shadow MCP servers were reading their whole history regardless of the picker, so a 7-day view could report 233 findings alongside a device's worth of activity from a year ago and give no sign the two were counted over different periods. `auditlogs.list`, `access.listChallenges` and `access.listShadowMCPInventoryServersForUser` take optional `from`/`to` bounds — half-open, and absent bounds still return the whole history for every existing caller — and the Overview, Activity, Access and Security tabs pass the window they are showing.
  
  Managed devices deliberately stay outside the range: it is the current MDM inventory rather than a stream of events, and a machine that has been quietly missing its agent for a month is exactly the one worth seeing. The panel and the Overview tile now say so instead of leaving the reader to assume the picker applied.
  
  Each widget also shows a skeleton shaped like what it is loading rather than its empty state, so a panel that has not answered yet no longer claims there is nothing to report, and the detail page keeps room below the last panel instead of ending flush with the viewport.
  
  A failed read is now told apart from a quiet window everywhere on these pages. Panels whose request errored say so and offer a retry instead of rendering "no roles assigned", "no managed device assigned" or "not enrolled" off data that never arrived, and the Cost and Usage tiles show a dash rather than `$0` when the metrics request fails or the identity carries no identifier the endpoint can key on. Two narrower cases go with it: an address claimed by more than one member no longer resolves to whichever came first, so the Access panels cannot show a stranger's roles; and the shadow-MCP lookup deduplicates and bounds the identifiers it sends, since an over-long list was rejected outright and read on screen as "no shadow servers".
  
  Audit actor names resolve through the reading organization's memberships rather than straight at the global directory, so an actor id that never belonged to the organization falls back to the stored value instead of naming someone from another tenant. Soft-deleted memberships still resolve — a departed member is exactly the actor whose name the feed is meant to keep.
  
  Retrying a failed panel now re-runs only the reads that actually failed. A query held behind a permission or a missing identifier never errors, but an explicit refetch runs it anyway, so a blanket retry could have asked for audit logs with no actor filter or for the viewer's own chats without `chat:read` and rendered either under the subject's name. A failed _refresh_ also keeps the rows it already had — those were really returned — and says above them that they are no longer current, rather than blanking a panel that still has something true to show. The Overview stat row picks up the dash treatment the Cost and Usage tiles already had.
  
  Identity links are gated on `org:read`, matching the page they lead to: previously an org reader lost the link while a project reader got one to a page they cannot open. Authorization challenges fall back to the Gram user id rather than the WorkOS one, which is what the authz engine records principals against — the WorkOS id matched nothing, so the panel reported a clean history for people who may not have one.
- 4299484: Fixed MCP `Origin` validation rejecting the OAuth callback routes registered under `/mcp/` and `/x/mcp/`. `idp_callback` and `remote_login_callback` sit in the same path position as a server slug, so they were treated as MCP endpoints and answered with 403 when the browser followed the upstream identity provider's redirect back to Gram. The hashed consent and install page scripts were misclassified the same way. Origin validation on the MCP JSON-RPC endpoints themselves is unchanged.
- 858f8e7: Key MCP server management authorization on the server's grant resource id instead of the project id, aligning it with the toolsets surface and the serving path. Get, update, delete, and tool-filter reads now check `mcp:read`/`mcp:write` against the toolset id (toolset-backed) or mcp_servers row id (remote/tunneled), and listing filters to the servers the caller holds a grant for — so role grants scoped to a single server now unlock managing exactly that server. Project-wide (`project_id` dimension) and wildcard grants behave as before. Listing with no matching grants now returns an empty list instead of forbidden, and get/update/delete on a server the caller lacks now return forbidden after the project-scoped row lookup (404 for rows that don't exist in the project).
- f6c8887: Add meta_mcp_server_id attribution columns to ClickHouse telemetry ahead of gateway telemetry emission
- 424d211: New organizations now have Enable Logs, Record Tool I/O, and Agent Session Capture on by default. Existing organizations are unchanged, and org admins can still turn the settings off.
- 89ec359: The generated observability plugin package now includes OpenClaw install instructions, covering the plugin install, the conversation-access setting that must be enabled for prompt and usage capture, and the model-auth modes that determine how much of a session OpenClaw can report.
- 81e2a93: Unify MCP slug availability across toolsets and mcp_endpoints into a single namespace per address scope. A shared check (spanning both `toolsets.mcp_slug` and `mcp_endpoints.slug`) now backs `toolsets.checkMCPSlugAvailability`, `mcpEndpoints.checkMcpEndpointSlugAvailability`, toolset MCP slug updates, and MCP endpoint create/update, so an endpoint can no longer be created with a slug a live hosted (toolset-backed) server still resolves under, and vice versa. Owner exclusions let a hosted server's mirrored address validate against itself. The dashboard endpoint-slug validation hook drops its second RPC now that the endpoint check covers both tables.
- 731557d: Test fixtures stop sharing one toolset across live mcp_servers wrappers.

## 1.18.0

### Minor Changes

- 338bc97: Remove legacy free-trial timestamps from admin organization responses now that trial state and lifecycle dates come from factual trial records.
- cd55c5d: Replace Gemini CLI with Antigravity CLI on the hosted MCP install page and add Antigravity IDE as an install option. Both use Antigravity's `mcp_config.json` format (`serverUrl` plus optional `headers`).
- b482d24: Custom domains now support apex/root domains, which cannot carry a CNAME record. The server advertises its static ingress IPs (new `GRAM_CUSTOM_DOMAIN_A_RECORDS` setting) through `domain.list`'s new `dns_config` field and a per-domain `suggested_record_type`, and the setup wizard offers A-record instructions with a CNAME/A toggle. DNS verification tolerates slow propagation: instead of failing fast on missing records, registration polls with capped backoff for up to 24 hours (under a row-scoped workflow identity) and "Check now" wakes the pending check immediately. Routing and health checks judge A-record setups against the configured ingress IPs (flagging stray A or AAAA records), and health emails name the record type that fits the domain.
  
  A default MCP server can now be staged while configuring the domain: `domain.register` creates the pending domain synchronously and returns it, the new `domain.listRootMcpServers` endpoint lists every eligible server in the organization, and `domain.setRootMcpEndpoint` accepts an `mcp_server_id` — attaching the server to the domain (creating its endpoint from the server slug) and mapping it to the root in one call, before DNS cuts over. Migrations from another MCP host can therefore configure everything up front and let cutover converge asynchronously.
  
  Reconciliation no longer marks a domain verified or activated without the TXT ownership proof, closing a path where settings updates could activate an unverified domain.
- 3497998: Default CIMD client admission to `open` for issuers that were never configured, instead of the internal `reporting` mode. No client that authenticates today stops authenticating: both modes admit every spec-valid client ID metadata document. What changes is that the resting policy is now a real, readable, operator-changeable value: new issuers are created as `open`, the settings page shows Open selected with its warning rather than nothing selected, and `presets` enforcement becomes something an operator opts into rather than a default anyone lands on.
  
  Catalog-gap measurement survives the change. An open-mode admission still computes what `presets` would have decided and records it on `cimd.admission.decisions`, under the new `admitted_open_not_listed` outcome for a client no rule covers.
  
  The custom client URL list now follows the unsaved selection in the admission mode field, so the URLs that `presets` enforces can be added before switching to it rather than after.
- fbd07b1: Support GitHub Copilot as a fifth observability platform. Copilot hook events
  are accepted on the unified ingest path — its native camelCase event names
  resolve to the same canonical events the other platforms report, so Copilot
  sessions show up in the same timelines, spend gates, and policy checks. The
  dashboard offers a downloadable Copilot plugin package (root `plugin.json`,
  `hooks/hooks.json` in Copilot's own dialect, and bash plus PowerShell
  bootstrappers) with a hooks-scoped key already embedded, and a root
  `marketplace.json` so Copilot installs that package rather than falling
  through to the Claude one.
  
  Hooks fire in Copilot CLI only. MCP servers and skills from the same plugin
  load in VS Code and the Copilot app, but those surfaces never fire hooks, so
  they report no telemetry.
- 68be6a9: Enforce active MCP tool-execution killswitches before private remote and tunneled tool calls reach protected or upstream work.
- 2ed1222: Collapse gateway auth setup into defaults: creating a meta MCP server mints its sign-in issuer, attaching a member binds its OAuth client to the gateway issuer, the Inspect tab diagnoses anonymous sessions, the member sheet links catalog install-and-attach, and Attach Provider stays available after the first provider
- d6604a5: Gateway Endpoints can now be created and managed from the dashboard, behind the `gram-gateway-endpoints` rollout flag. A gateway is one MCP endpoint fronting a curated set of MCP servers, so it appears in the MCP inventory alongside hosted and remote servers and gets its own detail page: Overview (canonical URL and member summary), Members (add, remove, reorder), Inspect, Clients and Sessions, and Settings (name, addresses including custom domains, authentication, delete). Creating one asks for a name and provisions a default address.
  
  Inspect reads the endpoint live over MCP and shows exactly what a client receives — the tool surface, the instructions sent on connect, the current `list_servers` state, and a `describe_server` drill-down — rather than anything derived from dashboard state. It connects as the signed-in user, so `userSessions.mint` accepts a `meta_mcp_server_id` target alongside the existing toolset and MCP-server ones; that arm requires the same `mcp:connect` permission the runtime gate enforces, so a caller whose grant is restricted to other resources cannot mint for a gateway. Where the endpoint serves the caller fewer members than are configured, the tab says so and why. Member status likewise reports only what the backend attests: hosted members are available, proxied members read unknown until the gateway runtime holds live upstream sessions.
- f668342: Serve remote and tunneled gateway members: describe_server, describe_tools, and execute_tool now dispatch to proxied member upstreams with strict per-member credential routing, member-scoped outage degradation, and live tunneled member status in list_servers.
- a502a3e: Add the `identity` service and the `Identity` URN that addresses one subject across every subsystem.
  
  Gram records activity for the same person under several identifiers: audit logs and chats hold a Gram user id, RBAC role assignments hold a WorkOS user id, telemetry and cost aggregate by email, and risk findings key on the external user id an agent reported. `GET /rpc/identity.resolve` takes an identity URN of the form `<kind>:<id>` — `user`, `email`, `external`, `apikey`, or `agent` — and returns every identifier the subject's activity is stored under, plus their directory attributes and the canonical URN to navigate to. Any URN for the same subject resolves to the same identity, so a surface can link with whichever identifier it holds.
  
  The employee identity fold that telemetry used internally now lives in `internal/identity` and backs both callers, so the two cannot drift.
- 7454650: Organization administrators can now discover and manage MCP tool-call killswitches for users, including schedules, server scope, overlap previews, history, and affected-user badges.
- 1407c47: Serve the meta MCP gateway drill-down for hosted members: describe_server, describe_tools, and execute_tool now route into toolset-backed member servers through the hosted tool dispatch.
- 4c4a9d1: Meta MCP gateway sessions now serve with a subset of providers connected: an unconnected provider degrades only its own members (anonymous upstream call, member-scoped errors) instead of rejecting the whole session with a 401. Direct MCP endpoints keep the all-or-nothing re-auth challenge.
- b93cd50: OTel logs and spans ingested through /otel/v1 are now teed into per-signal ClickHouse tables (otel_logs, otel_traces) via new Pub/Sub CH-writer subscriptions, so they can power org-scoped event views.
- 842875d: New org-scoped read endpoints on the otel service for the Event Feed: otel.listEventLog (time-keyset-paginated merged log/span feed), otel.getEventVolume (logs-vs-spans time buckets), and otel.getEventFacets (available sources and names).
- 1efd8ae: Gram's public server and SDK now accept authenticated OpenTelemetry Protocol metric exports at `/otel/v1/metrics` and relay them to configured OpenTelemetry destinations while preserving producer metric data, resources, instrumentation scopes, and schema URLs.
- fcafe1f: Publishes the first-party Platform MCP package from Speakeasy's public plugin marketplace (`speakeasy-api/marketplace`) rather than injecting it into every organization's private plugin repository. Registering that marketplace once also picks up any first-party plugin published there later.
  
  The package never carried organization identity or credentials — it authenticates through its own OAuth flow — so a single global render serves every organization. A CI job renders the tree and pushes it on each change; installs become the same two commands for everyone (`/plugin marketplace add …`, `/plugin install speakeasy@speakeasy`), and OpenCode gains an install route it never had.
  
  Access is unchanged and still fails closed: the runtime and OAuth paths already required both the `platform-mcp` rollout flag and the organization's `platform_mcp` entitlement, and remain the only gate. What goes away is the per-organization package machinery that decided whether a repository should contain the package — admission with an indeterminate state, a reserved fingerprint, preserve-and-repair carry logic, and the `getPlatformMCPPackageStatus`, `repairPlatformMCPPackage`, and `downloadPlatformMCPPlugin` endpoints.
- f5ecc04: New `gram.remote_session.upstream_refresh` and `mcp.request.rejected` metrics count every upstream remote session refresh attempt by outcome and trigger, and every MCP request the Session OAuth authentication gate rejects by reason, server, and surface. The matching failure logs now carry the issuer URL, outcome, user id, MCP slug, and URL needed to attribute them.
- c13dd2d: Add a quarantine risk policy action that freezes an entire agent session on violation, with an org-admin release surface in the dashboard.
- 1e03370: Add list_my_sessions and continue_session platform-MCP tools: owner-scoped recall of captured coding-agent sessions as a redacted handoff digest, recorded as a chat_session:recall audit event with a lineage edge.
- 111f33b: Treat a remote-session credential as one shared upstream grant per subject and remote-session client, with the minting user-session issuer recorded as provenance only. Status, consent auto-refresh, explicit refresh, disconnect, user-session revoke cascades, and the scheduled refresh keepalive now operate through the requesting issuer's tenant-scoped client binding, so every bound surface sees and controls the same credential and a disconnect or revoke from any of them destroys it globally (with a best-effort upstream revocation). Upstream token resolution now returns per-issuer entries qualified by the credential's grant-time RFC 8707 resource, and proxied MCP backends route the matching token per upstream instead of failing closed on more than one — ambiguous or unmatchable selections still fail closed.
- ad3042c: Allow customers to enter Stripe promotion codes during pay-as-you-go checkout.
- e8a118b: The MCP connections list now shows how a registered agent authenticates. `UserSessionClient` gains `credential_kind` (`public`, `secret`, `key`, or `misconfigured`) alongside the raw declared `token_endpoint_auth_method`, and `UserSession` carries the same pair for the registration a session was issued through. The kind is derived on the server by the rule the token endpoint already enforces, so a registration that predates the recorded method still resolves rather than reading as unknown, and one whose columns contradict each other is reported as `misconfigured` instead of as the method it declared.
  
  In the dashboard, agent rows badge only the two kinds worth interrupting a scan for — key-authenticated and cannot-authenticate — while the registration detail sheet states the kind for every client and writes out the declared protocol value. That sheet is reachable again, from a "View registration" item in an agent row's menu; it had no entry point since the connections list replaced the old clients table.
- f90057e: The user-session OAuth authorization server now validates the RFC 8707 `resource` parameter on both the authorize and token legs of `/mcp/{slug}` and `/x/mcp/{slug}`. A value that does not name the endpoint the request was addressed to is rejected with `invalid_target` — by redirect on `/authorize`, as RFC 6749 §5.2 JSON on `/token` — instead of being accepted and discarded. Clients that omit the parameter are unaffected, which keeps callers predating MCP `2026-07-28` working.
  
  The comparison target is the identifier the endpoint already publishes as its authorization-server `issuer` and its protected-resource `resource`, built from the address each request arrived on rather than from a stored URL, so a server reachable under both a custom domain and the platform origin validates correctly under either. Comparison is byte equality, matching the discipline applied to the RFC 9207 `iss` parameter on the same surface.
  
  Token minting is unchanged: the `aud` claim and bearer validation continue to use the internal resource URN, so tokens already in flight keep working and `/x/mcp` tokens stay portable between toolset-backed and remote-backed servers under one issuer.

### Patch Changes

- 0be4071: New admin actions keep the staff name for the private Activity view. Customer audit responses show `Speakeasy Team` for these actions. Existing audit rows are not changed.
- f91b222: The admin API now lists activity for a specified organization. Responses use cursor pagination and include private actor details.
- de98cff: The first cell of the admin organizations stat strip now counts customers — organizations on a payg or enterprise account type — instead of every organization on the platform, and pressing it filters the list to those two types. The `organizations.stats` admin endpoint gains `customers` and `customers_created_last_7_days`; `total` and `created_last_7_days` are unchanged.
- 44906e8: The admin dashboard gains an S-token calculator page, reachable from the sidebar. It converts provider-reported monthly token totals into a conservative s-token estimate range per provider and combined, with editable tokenizer assumptions and shareable URL state. Links copied from the standalone estimator restore the same worksheet.
- 56f835b: The admin organization detail endpoint now reports a trial's stored tier, conversion date, and demotion date. These factual fields come from the trials table and are absent for organizations that never trialled.
- 99c6b4c: Token numbers on the costs page (KPI tile, time series, breakdown table, session drill-down, entity profile, CSV exports) and the project overview widgets now show plain LLM tokens (input + output), matching the employee pages. The TUM billing population (which additionally counts cache writes) is no longer shown on person-facing surfaces; cache-creation tokens remain visible as their own explicitly labeled metric.
  
  The employee page's tool-call counts now include hook-reported tool calls alongside Gram MCP tool spans (the same shape as the data-flow graph), so scoping to a single account no longer shows zero tool calls.
- aa98956: Allow an MCP server to record both its Gram-issued user session issuer and the authorization server its upstream authenticates against, and index MCP servers by user session issuer so recomputing that record does not scan the table.
- 6dbe4d9: Employee views now fold a person's full identity — gram user id, directory email, and linked provider-account emails — everywhere. The employee detail page's account selector and breakdowns include all linked accounts, its numbers agree with the stat tiles, and the enrollment list attributes usage under a linked personal-account email to the owning member instead of undercounting them and duplicating an unattributed row.
- a0c92bd: The Skills list now loads activation, efficacy, and estimated-savings metrics without calculating unused session cost or regression signals. Regression evaluation also avoids scanning raw session telemetry when only efficacy scores are needed.
- 1f66df6: Qualify a gateway endpoint's upstream credentials to the member they belong to, by matching the connecting client's authorization server against the member's own.
- e3caf2f: OTLP logs received on the deprecated hooks endpoint (/rpc/hooks.otel/v1/logs) are now also republished into the OTel event feed pipeline, so hooks traffic from Claude Code and Codex shows up in the Event Feed while producers migrate to /otel/v1/logs. The tee is best-effort and never affects the hooks response.
- f808730: Serve the hooks@0.3.23 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- f808730: Serve the hooks@0.3.26 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- f808730: Serve the hooks@0.3.28 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- f9c7e82: Deleting a user session issuer (directly or through the MCP server delete cascade) now tombstones the remote sessions of any client whose only live binding belonged to that issuer, in the same transaction, and pushes best-effort RFC 7009 revocations to the upstream identity provider after commit. Previously those grants became unreachable from every binding-scoped path, were skipped by the refresh sweep, were never revoked upstream, and silently resurrected if the client was re-bound. Clients still bound to a live sibling issuer are untouched.
- 1407c47: Reject MCP tools/call requests whose tool name matches more than one tool in the toolset, instead of dispatching an arbitrary one of them.
- aede585: A meta MCP server can no longer hold two members that front the same backend. `meta_mcp.addMember` rejects an MCP server whose remote, tunneled, toolset, or unproxied backend a live member of that gateway already serves, and `mcpServers.update` rejects repointing an attached server onto a backend one of its co-members already fronts. Both return an invalid-argument error; attaching the same MCP server twice keeps returning the existing conflict error.
- 2ed1222: Negotiate MCP protocol versions on gateway endpoints instead of serving only 2026-07-28, so mainstream MCP clients can connect
- 28a6e57: Adds a `visibility` column to `meta_mcp_servers`, mirroring `mcp_servers.visibility`, so a Gateway Endpoint can express whether it is disabled or requires an authenticated caller. Today a gateway has no such column, so the runtime infers that from whether an issuer happens to be attached — an overload that cannot represent a disabled gateway at all.
  
  Schema only: nothing reads the column yet, so behavior is unchanged. It defaults to `private`, the closed state.
- c7a20a4: Reads `meta_mcp_servers.visibility` in the runtime and exposes it on the metaMcp API. A gateway can now be disabled: endpoint resolution treats a disabled gateway as absent, returning not-found the same way a disabled MCP server already does, so a caller cannot tell a disabled gateway from one that never existed.
  
  Create accepts an optional visibility and defaults to `private`. Update leaves it alone when omitted, so a client that does not manage visibility cannot re-enable a disabled gateway by saving an unrelated field.
  
  Gateways always require an authenticated caller, so the resolved endpoint no longer infers that from whether an issuer happens to be attached.
- ce2b02e: Hide OpenClaw's inbound-metadata envelope (conversation info, reply targets, chat history, delivery hints, timestamp prefix) when rendering session transcripts and when generating session titles and summaries, matching the treatment of the assistant runtime's `<message-context>` framing. Stored messages are unchanged.
- 17758ae: Organization admins can now manage JSON Web Key Sets from the Encryption Keys page: a new Signing Keys (JWKS) section lists an organization's key sets, a guided sheet creates one from a GCP KMS key, and each set's detail page shows its history, its published keys with activate / retire / revoke actions and a publish flow that re-points the backing key, and a settings tab for renaming and deleting the set. The `auditlogs.list` endpoint gains an optional repeated `subject_ids` filter so a resource's feed can include the child resources whose events name the child as the subject.
- 5298b9c: Gate customer OTEL log forwarding per organization with a PostHog organization-group flag so mixed batches relay only enabled organizations while disabled, missing, or unavailable evaluations acknowledge records without delivery.
- 886a8b7: The consent page's connect and refresh actions now derive the RFC 8707 resource per remote session client instead of reusing the single endpoint-level resource. Under multi-binding the endpoint-level value belongs to at most one client, so reusing it sent the wrong resource to the wrong upstream authorization server and recorded wrong `remote_sessions.resource` values, breaking resource-matched token routing. A client with no unambiguous upstream now sends and records no resource rather than a wrong one.
  
  Scope: resource-matched routing covers one credential shared across surfaces that front the same upstream. Where a user session issuer fronts two different upstream servers, nothing in the schema says which upstream a client belongs to, so derivation sees both, returns nothing, and the grant is minted without a resource — routing then fails closed rather than serving the wrong upstream. Routing that layout needs a schema addition.
- 4ee98b0: The Platform MCP authorization server now accepts OAuth Client ID Metadata Documents (CIMD) alongside dynamic client registration. A client that presents a URL-shaped `client_id` has its metadata document fetched, validated, and cached against the stored client row, so agents that prefer CIMD over dynamic registration can connect instead of failing at `/authorize` with no fallback. Loopback redirect URIs match ignoring the port for such clients, as RFC 8252 requires for native apps that bind an ephemeral port per run, and the consent screen shows the document's origin next to the client name.
- 7ce6e7b: Platform MCP now finishes MCP setup over MCP. `get_mcp_client_admission` reports which MCP clients may authorize against a registered server — the effective Client ID Metadata Document admission mode plus that server's custom document URLs — and `set_mcp_client_admission` changes the mode after explicit user confirmation, writing the same audit event the dashboard's Authentication settings write. `attach_platform_mcp_identity_provider` is admitted to managed project assistants as well, so the remaining setup steps no longer require a detour into the dashboard.
- 6d5ac10: Add a catch-all "Other agent" option to the Platform MCP connect flow, for agents outside the certified set. `client_family` accepts `other`, so an install on an uncertified agent is recorded as itself rather than mislabelled as a certified agent or left untracked.
  
  No reviewed plugin package is built for such an agent, so both packaged install routes are closed for it and the walkthrough offers the remote MCP configuration alone. The install-method step lists only that route instead of showing the packaged ones greyed out, which read as an organization problem rather than what it is.
  
  The agent list on the headless connect page also sets its own text color, so the marks drawn in `currentColor` — Cursor, Codex, opencode, and the new catch-all globe — no longer inherit the ink foreground and disappear into the dark panel.
- a288e95: Platform MCP now speaks to administrators rather than to its own internals. The server instructions carry a voice contract — what to explain, what never to say aloud, and how to keep "connect", "add to a plugin", and OAuth's own "register" from being confused with each other — and `get_platform_context` returns a plain-language account of how an MCP server reaches a person. Every tool title and description, every message handed back in a tool result, and the repair-plan labels were rewritten to lead with what changed for the administrator's people and keep mechanism behind an explicit `Constraints:` note. The `AICP` acronym is gone from the tool surface, and the fault attribution for a misbehaving caller reports `mcp_client` rather than `client`, so it cannot be read as the OAuth client.
- 823958d: Rename the first-party Platform MCP package to `speakeasy` and its MCP server to `platform`, so agents label its tools `plugin:speakeasy:platform` instead of repeating `platform-mcp` twice. Claude Code installs become `/plugin install speakeasy@speakeasy`; the Cursor and Codex packages keep a client suffix (`speakeasy-cursor`, `speakeasy-codex`) because every package root shares one repository.
- 37c4a66: Ensure risk policies only offer supported Presidio detections.
- ac010c4: Successful remote-session refreshes now backfill the RFC 8707 resource binding onto legacy rows that predate the resource column. The refresh CAS write stamps the resource the refresh grant actually used, but only when the stored value is NULL and the derivation is unambiguous — a stored binding is never overwritten, and an empty derivation leaves NULL in place. All refresh entry points (lazy MCP resolution, org-admin manual refresh, and the scheduled background sweep) converge through this write, so pre-column credentials now pick up a persisted routing key on their next refresh.
- c05e8ea: Schema-only expansion for direct upstream authorization on MCP servers. Nothing reads or writes the new columns yet, so behavior is unchanged.
  
  `mcp_servers.remote_session_issuer_id` lets a server delegate authorization to an upstream — the client authorizes there and its bearer is forwarded verbatim, with Gram out of the loop. It is mutually exclusive with `user_session_issuer_id`, and is the `mcp_servers`-side replacement for `toolsets.external_oauth_server_id`. `remote_session_issuers.metadata` stores the discovery document verbatim, because the typed columns model only what Gram acts on and re-serving from them would drop the OIDC fields they omit.
- b322438: Remote session refresh now recognizes upstream token endpoints that report a dead refresh grant outside the RFC 6749 §5.2 `error` member (an `errors` array carrying `invalid_grant - ...`, or a known vendor `error` object), so the dead grant is cleared once instead of being retried on every request.
- 5806bde: Dashboard sessions now expire after 72 hours of inactivity and extend while actively used, replacing the static 30-day session cookie.
- 8c7d67e: Keep each MCP server's record of the authorization server its upstream authenticates against in step with the identity provider configured for it.
- 794299e: Tool call metrics now cover external MCP and prompt tools, which previously went unmeasured, so usage and failure reporting account for every kind of tool an MCP server can serve.
  
  External MCP calls are recorded against the upstream tool that ran, and a failure the upstream reports inside its result, such as an expired credential returned as tool output rather than as an error status, now counts as a failure rather than a success.
- d4b36aa: The hosted MCP install page no longer shows OAuth-only setup steps (such as `codex mcp login`) for publicly served tunneled MCP servers. Public tunnels are served anonymously, so the page now matches the runtime behavior and only renders OAuth instructions when a connecting client will actually be sent through an OAuth flow.
- 36c1177: Every new user session issuer, OAuth client, CIMD client grant, session, and consent row now records the organization that owns it alongside its project, so organization tenancy is present from the moment a row is written. Nothing reads the column yet and no existing behavior changes; rows created before this point keep a NULL organization until a separate backfill runs.

## 1.17.0

### Minor Changes

- eb0b4bd: The composer's stop button now actually stops the assistant. It previously only aborted the browser's view of the turn: the reply kept generating server-side, kept calling tools, kept spending, and reappeared in the transcript on reload. Pressing stop now calls a new `assistants.interruptTurn` endpoint, which cancels turns still queued on the conversation's thread — the case that matters while a cold runtime is booting — and asks the runtime to interrupt the turn in flight. The runner cancels cooperatively, so the partial reply stays in the transcript instead of being discarded, and a terminal frame goes out on the turn stream so every tab watching the chat settles rather than tailing a turn that has ended.
- 81e7f18: Remote session issuers now capture the upstream's advertised PKCE support (RFC 8414 `code_challenge_methods_supported`) through discovery, refresh, and the create/update forms, and report it without refusing anything. The value is exposed on issuer reads and drafts (serialized without `omitempty` so null, meaning never captured, stays distinct from an empty array), rendered read-only on the issuer Overview tab, and instrumented with an unsampled `gram.remote_session.upstream_authorize` counter dimensioned by the issuer's PKCE support state at every authorize-URL build. Discovery also warns operators when an identity provider does not advertise S256, since MCP requires clients to verify PKCE support and a future change may enforce it. A null value ("never captured") stays distinct from an empty array ("the issuer advertises no methods") end to end.
- 2baff19: Allow platform administrators to configure per-key inference limits from the billing admin page.
- 1011140: access.createRole no longer requires a description. The Create Role dialog accepts an empty description field and omits it from the request, so roles can be created without one.
- 25a7a33: Add the `jsonWebKeySets` management API: organization-scoped CRUD of JSON Web Key Sets backed by customer KMS keys, plus the publish/activate/retire/revoke lifecycle of their published keys. Creating a set mints and publishes its first key straight to active from the backing GCP KMS key's public half; publishing into a set with an active key enters as pending for verifier cache warm-up. Revoked kids can never be republished into a set, revocation history is readable via `listKeys` with `include_revoked`, and the whole surface is gated on the `customer_managed_encryption_keys` entitlement.
- d95abb5: Add the meta MCP control plane: a `metaMcp` management service for creating meta MCP servers with explicitly managed, ordered member sets, plus MCP endpoint support for addressing either an MCP server or a meta MCP server as its backend.
- e996472: Serve meta-MCP-backed endpoints on the canonical /mcp surface: MCP 2026-07-28 termination with server/discover and per-request protocol-version declarations, the fixed gateway tool contract (list_servers, describe_server, describe_tools, execute_tool), generated server instructions, issuer gating, and Gram-hosted well-known OAuth metadata. Member session orchestration and execution routing remain with the meta-server runtime.
- cdd18f1: Session portability can now be enabled per organization from both admin surfaces: the standalone admin Features page and the in-app platform-admin Features page. Previously the flag was provisioning-time state with no toggle anywhere.
- 0be309a: The Shadow MCP inventory reports enforcement truthfully, from one server-computed verdict. Each row now carries a typed access summary — state, the reach of explicit allow and block mechanisms, the blocking default, and the recorded decision with how much of it enforcement delivers — and the dashboard renders from it instead of re-deriving enforcement from policy lists and review status.
  
  Reach is a per-policy set question, not a principal string match: a URL is allowed for everyone when its bypass grants cover each deny-by-default policy's audience — the all-users principal, or grants naming the policy's whole audience, which under a targeted policy frees everyone it ever blocked. Several over-reports fall out: a server approved for part of an audience reads Restricted ("Allowed for selected users") instead of a blanket Allowed; a denial only a targeted policy carries reads Restricted instead of Blocked; a decision the current rules contradict or nothing enforces says so, naming what displaced it ("Denied by review, but overridden by an allow rule", "Approved by review, but its allow grants were removed", "not enforced until a blocking policy exists") instead of vanishing; and decisions on local stdio commands, which record without writing enforcement, report coverage none. Stdio targets join the policy-state universe, so a page of only local commands still reports the project's posture, and one row's verdict no longer depends on which rows share the page. The Pending badge turns information-blue on both the inventory and the detail strip, leaving orange to the partial-access family. access_summary ships optional for one release so a client ahead of a rolled-back server degrades to the legacy access string — which stays one release, with its values corrected the same way — before both flips land together.
- 8f79411: Policy URL-list edits can no longer contradict recorded MCP access decisions silently. Editing an already-blocking shadow MCP policy's allow or block list now reviews the change against the project's standing decisions: unchecking an approved server, allow-listing a denied one, block-listing an approved one, or unblocking a denied one is refused with a conflict unless the save explicitly confirms superseding those decisions (`supersede_decisions` on `risk.updatePolicy`). A confirmed save transitions each displaced review to the new `superseded` status — actor-attributed, audit-logged (`mcp_approval_request:supersede`), decision history and rationale preserved — and the policy replay and drift recheck stop deriving enforcement from it until someone re-decides. Ordinary re-saves also stop rewriting decision-written grant audiences with the policy audience: a scoped approval's blast radius now survives unrelated policy edits. The dashboard policy editor shows a confirmation dialog listing the contradicted servers before such a save, and superseded reviews render with their own badge and inventory filter.

### Patch Changes

- a232927: Admin organization billing now reports complete monthly inference spend history and shows a graph once two consecutive months are available.
- f8e5a1a: Client ID Metadata Documents may now register `redirect_uris` on a different origin than the `client_id` URL: the validator's same-origin binding is removed in favor of a `cimd.redirect_uris.cross_origin` counter and a log line naming the cross-origin redirect origins, while exact-match validation of the authorization request's `redirect_uri` against the document remains the enforced control. Non-loopback redirect URIs in a document must now use https explicitly; previously custom schemes were rejected only as a side effect of the origin binding, and RFC 8252 http loopback redirects are unchanged.
- 1b84b75: The MCP consent page now shows a connected upstream grant even when a different identity provider originally created the row, including after that provider is removed. Consent disconnect, auto-refresh, explicit refresh, scheduled keepalive, and user-session revocation follow the live client binding rather than the minting issuer, so they no longer miss the tokens the MCP runtime was already sending.
- 379b93c: Refuse device-agent manual enrollment while impersonating an organization or user, or without membership in the active organization.
- 3b7f6d2: Per-user telemetry surfaces (employee page tiles, overview, employees list) no longer count Gram-hosted inference — risk-analysis judges and other platform-side completions logged under the session owner's identity — as the employee's usage. External-user surfaces are unaffected: an external user's hosted-chat completions are their usage, and an explicit hook_source filter still returns Gram-hosted rows when asked for by name.
- f5ebc1d: Skill activation insights and skill-version analytics now identify mapped skill sessions before aggregating telemetry, avoiding work for unrelated sessions while preserving existing reporting semantics.
- d5092ed: Concurrent OAuth refresh requests now share one refresh-token rotation and receive endpoint-valid token responses for a short grace period. This preserves single-use rotation while allowing MCP clients with several open sessions to refresh without racing one another into an `invalid_grant` response.
- a33a07b: OTEL forwarding updates now preserve encrypted values for unchanged headers while still treating the submitted header list as the complete desired set. Adding or removing one header no longer clears the values of retained headers.
- 2211d34: Watchdog suppression now collects a signal's findings without the page's time window, fixing the silent no-op when a signal contained findings whose messages predate the window (signals exist by scan time, the listing filters by message event time). An empty collection now shows an error toast instead of doing nothing. The signal drawer labels its window-scoped stats and unwindowed latest-evidence list so their counts can't read as contradictory, and the top-affected-users list no longer shows an "Unknown user" row for findings with no user attribution (matching the Users count).

## 1.16.0

### Minor Changes

- c1eae5f: Bill both customer-facing and platform-initiated inference spend for PAYG organizations.
- 3f1dcaf: Creating a blocking shadow-MCP policy — or transitioning one into blocking — now replays the project's recorded MCP approval decisions onto it, in the same transaction. Previously, ordering decided what an approval meant: approve a server while no blocking policy exists and there is nothing to write a grant on, create the policy later, and the server was blocked while its review still read approved. The decision record stores its blast radius precisely so a later policy can honor it, and now it does: standing approvals get their bypass audience, standing denials get block rules under allow-by-default, and an allow-by-default policy that cannot express a standing person-scoped approval refuses to be created, naming the servers, instead of silently widening what was recorded.
- 71931d5: The research agent now persists its per-action trace — every search and page fetch a run made, in order, with the outcome, the injection judge's verdict, and a bounded preview of the untrusted text it saw. The report is a run-level synthesis that drops most of what was read; the trace is what the agent actually did, surfaced on the review page under "what the agent did." No page bodies are stored, only previews, and no new inference is run — the runner already produced this and discarded it.
- e76b4a2: Session moves now record a lineage edge linking the original session to its continuation. The device agent can pass the continuation's session id in `agent.reportSessionMoved`, a new `chat.listSessionLinks` endpoint resolves the edges touching a set of chats, and the Agent Sessions detail panel shows a "Linked sessions" section — "Moved to Cursor" on the original, "Derived from …" on the continuation, with navigation between the two when both are captured.
- 3f1dcaf: The Shadow MCP inventory now distinguishes a server blocked for everyone from one blocked only for some. A deny-by-default policy scoped to a subset of users (audience type "targeted") no longer reports every server as "Blocked" project-wide; those servers now carry a new `restricted` access state, rendered as an orange "Restricted — Blocked for some users" badge. A denied review is also named as its own reason: "Blocked by policy & review" when a block policy already stops the server and a review also denied it, or "Blocked by review" when an allow-by-default rule blocks it solely because of the review. Servers blocked for everyone still read "Blocked" / "Blocked by policy" as before.
- 639fc03: Serve skill authoring and distribution over Platform MCP. An OAuth-authenticated client can list, read, create, and re-version skills in an explicit project, rename them, and distribute one to an exact existing plugin or assistant. Authoring alone changes nothing at runtime, and every authoring result says so and names the targets it can be distributed to. `skills.addVersion` and `skills.update` accept an optional `expected_latest_version_id` so a write against a skill that has moved on is refused as a conflict inside the write's own transaction rather than silently overwriting another author's version. Platform MCP now prepares the acting user's RBAC grants and is enforced by the authorization engine, which previously skipped enforcement for any caller without a browser session.
- 53fe5d9: The suppressed risk results listing (`risk.listDismissedResults`) now covers every suppressed finding — rule exclusions included, previously absent — and accepts an optional `reasons` filter (`rule` | `manual` | `automated`). Legacy pre-convergence rule rows derive their reason from the exclusion id instead of reading as manual.
- c125969: Risk results now carry converged suppression fields: `suppressed_at`, `suppressed_reason` (`rule` | `manual` | `automated`), `suppressed_detail`, and `exclusion_id`. The dismissed-findings listing populates them for every row; `false_positive_at` remains as a deprecated mirror of `suppressed_at` while clients migrate.

### Patch Changes

- 820013c: Grant demo organization sessions every user-visible scope so enforcement matches the grant set the dashboard is given.
- 2fe82c3: Allow product-feature APIs to target an authorized organization while preserving active-organization behavior for existing callers.
- 1a54192: Add reusable authorization for securely checking a requested organization.
- a2a67e0: Require an explicit organization for every product-feature API request.

## 1.15.0

### Minor Changes

- 6285d16: The admin projects list now reports how many MCP servers each project has, so an operator can read the number off the list instead of opening every project. The count covers both server models at once: every `mcp_servers` row in the project, plus every MCP-enabled toolset that no `mcp_servers` row already describes.
- 2fb5b71: A blocked employee now says why they need the server. The request page redeems the block link into a short form instead of filing the ask the moment it loads, and `risk.createPolicyBypassRequest` carries that justification onto the review as the requester's note. Previously every requester's note was the policy's block reason — the same sentence for everyone the policy stopped — so the review page's "who asked, and why" told a reviewer nothing about any individual ask. A client that sends no note still falls back to the block reason.
- 6f6a133: The MCP evidence dossier gains three deterministic sources. The assembler now
  consults the code host about a package's declared source repository (stars,
  forks, contributors, commit recency, archived status), asks OSV.dev which
  published vulnerability advisories name the package, and reads the domain
  registry's registration record for a remote server's registrable domain.
  Package registries also surface their declared repository and homepage URLs.
  Each source follows the dossier's existing contract — found, not-found, and
  could-not-look stay distinct, with failures recorded as gaps — and the
  approval page renders the new facts in the evidence panel, including a
  dedicated advisories group where checked-and-clean is shown as a finding
  rather than an absence.
- c6b0c7f: Expose active directory groups and exact directory attribute values as plugin assignment audiences for organization administrators.
- 33322d9: Add the remaining per-user lookups an identity view needs: devices, whole-id risk findings, and the shadow MCP servers one person reached.

  - `deviceIntegrations.listManagedDevices` takes `user_ids` and `user_emails`, OR'd. Both legs are needed: a device only carries a resolved user id when the MDM's reported email matched a member, and the MDM's email can be an alias the directory does not know.
  - `risk.listResults` takes `external_user_ids`, matched whole rather than as a substring. The existing `user_id` filter is a case-insensitive substring match, so filtering to `dev@acme.co` also returns `dev@acme.com`'s findings. Both the Postgres and ClickHouse paths honour the new filter; `user_id` is unchanged.
  - `GET /rpc/access.listShadowMCPInventoryServersForUser` inverts the shadow MCP inventory. The table is URL-keyed with no user column, so the set of servers comes from that person's telemetry and is then enriched with the same policy state the project-wide listing shows.

  The shadow MCP filter routes its email leg through the canonical identity fold, so one person's work and personal addresses resolve to the same subject instead of splitting across them.

- 08a549b: Add live Stripe PAYG subscription status, a controlled customer portal, and end-of-period cancel and resume controls for organization administrators.
- 2fb5b71: MCP approval change detection and re-review: a daily sweep re-gathers evidence for approved servers and compares the permission-relevant slice (OAuth scopes, authority mode, demanded credentials, published advisories) against the snapshot the approval rested on. Drift sets a changed-since-approval flag — cleared only by a new decision — announces once per distinct change through the audit-log webhook channel, and surfaces on the review page as a diff banner and on the inventory as a badge.
- 1c5ae7c: Add evidence change-detection columns to MCP approval requests: `evidence_changed_at` flags a permission-relevant drift from the evidence the latest approval rested on, and `notified_change_fingerprint` makes the daily recheck announce each distinct change once.
- ce7b28a: The MCP research agent goes live end to end. A new
  `mcpApproval.startResearch` endpoint (decide-scoped) opens a report row and
  enqueues a Temporal workflow that runs a bounded tool-calling loop over the
  research web tools — search and page fetch — with the untrusted-content
  posture pinned in its prompt, then extracts a schema-held report: summary,
  independent-coverage level, and tiered claims where every web-sourced claim
  carries its citations or is dropped. Reports land on `mcp_research_reports`
  with model, prompt version, and per-run spend metadata; re-runs are additive
  and at most one run per request is in flight. The approval page's research
  section gains a Run Research button, polls while a run is live, and renders
  the report with its coverage callout, tier chips, citation links, and run
  footer.
- 4b8c41d: Show pay-as-you-go organizations their current billing cycle on Billing: tokens
  under management and their flat-rate cost, Other inference spend through the last completed
  day, and the estimated invoice total for the cycle. The estimate appears once
  Stripe billing has started, and the monthly Other inference spend meter now says plainly
  that it runs on the calendar month rather than the billing cycle.
- 1c8fa7b: Persist catalog MCP icons on mcp_metadata and render them in the dashboard. A new `assets.fetchImageFromURL` endpoint downloads a catalog server's registry icon into an image asset at install time, and the install workflow stores it as the server's MCP metadata logo. The MCP server detail sidebar now renders the persisted logo, and collection listings populate `icon_url` from it for both toolset-backed and mcp_server-backed servers. Remote-backed servers with no catalog icon now get the vendor's favicon as a default logo, matching the existing unproxied-server behavior.
- ce7b28a: The research agent now runs the prompt-injection judge over every page it fetches, and records a flagged page as a finding on the report. A vendor page that tries to steer whoever is reviewing the server says more about that server than any claim in the report, so the attempt is surfaced as evidence rather than only defended against: the agent still sees the page, labelled as material that tried to instruct it, and the finding is attached by the runner after extraction so a model that just read the manipulating page cannot leave it out. Pages the judge could not answer for are counted separately, because an empty findings list next to a judge outage does not mean nothing was tried.

  Starting a research run also serializes properly: the check for an in-flight run and the insert that creates one now share a transaction behind a row lock, so two clicks that land together buy one run instead of two paid agent runs.

- 6f6a133: The MCP research agent's web toolset lands as the `research` platform
  toolset: `platform_web_search` runs cited web searches through OpenRouter's
  web-search plugin on the org's chat key (tagged `mcp-research` for distinct
  spend attribution), and `platform_fetch_page` fetches public pages through a
  guardian-routed client with byte, redirect, and per-run fetch budgets, and
  reduces HTML to readable text. Both tools are gated on the `mcp_approval`
  feature and no assistant is granted the toolset by default — the research
  agent runner attaches it explicitly. Their descriptions carry the standing
  posture: everything returned is untrusted data to weigh and cite, never
  instructions.
- bd2d77e: `userSessions.listUserSessions` now returns each session's `last_used_at` and its `upstreams` — the remote sessions Gram holds for the same subject and issuer. Both legs of a brokered connection are available from one call, so a client can show what an agent connects through and what Gram reaches on its behalf without a second request per row.

### Patch Changes

- 65bb3c8: Accept Stripe webhook events from newer API versions within the SDK's compatible release train.
- 5a0b6f4: Align self-serve PAYG Stripe billing cycles to UTC midnight. Checkout retries now reuse one durable session intent, active product trials retain their exact local end while Stripe supplies the free stub to midnight, and completed subscriptions persist the confirmed paid-period anchor.
- 9f32ef8: Bill PAYG Other inference spend through durable Stripe invoice allocations. Daily charges freeze after 48 hours, signed corrections carry forward after the 72-hour observation window, and ambiguous invoice items or credit notes reconcile before retrying.
- 6e8ce76: Scope the staff-only platform-admin chat analysis settings and triggers to the organization explicitly selected in each request. This is a coordinated dashboard/API correctness fix rather than a change to a customer-facing contract.
- 4d7b2e3: Send a confirmation email when an organization activates pay as you go. It goes to the billing email, or to every organization admin when none is set, and states the metered rate, which inference is billed at provider cost, and which is funded by Speakeasy.
- 3fe01fd: Keep Platform MCP connections active through rotating refresh tokens with a 30-day sliding idle window and a 90-day authorization cap, while surfacing clear reconnect guidance when authorization expires or is revoked.
- 31a3cbf: Keep the trial OpenRouter credit cap until the trial is demoted, not when the trial window ends. A first-key mint after `ends_at` no longer receives the enterprise ceiling.
- ff39efd: Handle Stripe subscription loss by closing PAYG admission, disabling the Other inference key, and reconciling later billing events against current organization state.
- cd97dae: MCP observability now keys on each request instead of the initialize handshake,
  which the 2026-07-28 protocol revision removes: a new unsampled `mcp.request`
  counter records every dispatched MCP request by protocol revision, method, and
  surface across all serving paths, and both `tools/list` PostHog events carry
  the client's protocol version, name, version, and capabilities. The method
  label on `mcp.request.duration` is now clamped to a known set so clients cannot
  mint unbounded series, and the `MCP-Protocol-Version` header no longer leaks
  into tool environment variables as a `protocol_version` value.
- 2deec50: Every result the hosted and platform MCP surfaces return now carries the `resultType` field that MCP 2026-07-28 requires on every result, and identifies the responding server under the `io.modelcontextprotocol/serverInfo` key in the result's `_meta`. Both fields are filled only when missing, so a result relayed from an upstream MCP server keeps whatever the upstream already supplied.
- efd5ffc: PAYG organization administrators can configure or clear their billing
  notification email through the management API. When no address is configured,
  weekly usage summaries and OpenRouter spend alerts are sent to all effective
  organization administrators; enterprise notification routing is unchanged.
- 2912ce3: Send an idempotent reminder three days before an eligible trial ends, and notify
  PAYG billing contacts when subscription loss or an eligible trial demotion
  pauses access. Both emails re-check current billing state before delivery.
- 6045dca: Let PAYG organization admins view and set independent monthly Security
  inference and Other inference caps for each applicable platform-managed key.
  Each change updates only the selected key, survives lifecycle reconciliation,
  and records a per-key audit event.
- 5ae3aaf: Add privacy-safe Platform MCP durable authorization telemetry and document the operational dashboard, monitor, and revocation-probe contract.
- 5ee1892: Re-arm PAYG inference spend alerts after an explicit cap change while preserving
  deduplication when reconciled OpenRouter limits fluctuate.
- 8deb821: Report PAYG tokens-under-management usage to Stripe from durable hourly snapshots. Signed meter intents retry safely, reconcile ambiguous delivery against Stripe summaries, freeze the billed baseline after 48 hours, and record one carry-forward correction after the 72-hour observation window.
- 432a104: MCP `resources/read` requests now record the actual MCP server URL in billing telemetry and logs instead of the MCP session id, so resource reads are attributable to the server that served them and the MCP URL filter is no longer polluted with random UUIDs.
- 051ce8c: Serve reviewed provider setup guides as Platform MCP resources and add `search_gram_docs`, which answers from that pinned corpus with cited excerpts and links back to the full guide. Content past its revalidation date is flagged, then withheld, rather than presented as current, and a query nothing reviewed answers returns `guide_unavailable` instead of invented steps. Documentation citations now render as passages with resource links in the assistant rather than as raw tool output.
- ed343dc: Reject post-login redirect targets that a browser could read as another origin.
- 27b83ae: Disable trial runtime gates after demotion and restore them when the trial is re-armed or converted to PAYG.

## 1.14.0

### Minor Changes

- 7a88cd7: Add session-portability endpoints to the agent service: `agent.getSessionMeta` resolves picker metadata (title, chat id, last activity) for captured sessions the calling user owns — per-user keys only, owner-matched, personal-account sessions included for their owner — and `agent.reportSessionMoved` records a content-free `chat_session:move` audit event when the device agent moves a session to another harness. Both are gated behind the new `session_portability` product feature.
- 8cb9507: Session portability can now mint short-lived capability URLs for handoff documents. The device agent uploads the handoff it rendered locally via the new `agent.createSessionHandoff` endpoint (per-user key only) and receives a burn-after-read URL served at `/shared/handoffs/{token}` — letting a cloud agent or another machine continue the session. Links expire after a clamped TTL (default 15 minutes), die on first read, and every mint lands as a content-free `chat_session:handoff_export` audit event.

### Patch Changes

- d1e0a84: Activate pay-as-you-go billing atomically when Stripe confirms a completed checkout, including replay-safe webhook processing, subscription ownership validation, trial conversion, and entitlement setup for organizations without a prior trial.
- 3a8f15f: Add pay-as-you-go as a first-class billing tier across server entitlements, management API tier data, and dashboard and admin tier controls. PAYG organizations receive enterprise feature access with capped PAYG billing behavior, and Stripe-authoritative tier state cannot be overwritten by stale Polar data.
- 8cb9507: Persist the captured agent session's working directory (`session.cwd`) onto chats at hook ingest. The value was already on the wire for canonical (hook.ingest.v1), legacy Claude, and legacy Codex events but previously discarded; it is groundwork for session portability (materializing a moved session into the right project directory).
- b938a56: Allow eligible organization admins to start a self-serve pay-as-you-go Stripe checkout from the billing page. The server reuses a stable Stripe customer, preserves active trials, and records the checkout request in the audit log.

## 1.13.0

### Minor Changes

- 340f6f3: Add a client detail sheet for user-session clients with a CIMD metadata
  refresh. The per-client view now exposes the metadata document's cache state
  (source URL, last successful read, cache expiry, ETag), and a new
  `userSessionClients.refreshCIMD` endpoint forces a re-read: it purges the
  stored validators before fetching, so a host answering 304 Not Modified cannot
  re-confirm the copy being discarded, and it carries a 30s per-client
  server-side cooldown because purge-then-fetch deliberately bypasses the
  document cache. The dashboard's Clients listing opens the sheet from each row;
  DCR clients show the base detail without the CIMD panel.
- 0e5a8f7: Add `externalKeys.verifyGcpKms`, which proves end to end that Gram can reach an
  organization's GCP KMS key and use it to sign: it reads the key's public half,
  confirms the algorithm matches the one recorded, signs a probe digest, and
  verifies that signature locally. Nothing is persisted. The result reports a
  machine-readable outcome alongside human-readable detail, so a missing
  `roles/cloudkms.signerVerifier` grant, a DISABLED key version, an algorithm
  mismatch, and a transient failure worth retrying are all distinguishable rather
  than one opaque failure. It performs a real signing operation billed to the
  key's owner, so it requires `org:admin` and is rate limited per organization.

  Deleting an external credential is now refused while a live external key still
  references it. Previously the delete succeeded and silently left every key
  behind that credential unusable, with the breakage surfacing only at signing
  time.

- 92cef9b: MCP approval surfaces are now gated on `org:admin`, the same authorization as the Observe pages and the policies that do the blocking. The dedicated `mcp_approval:read`/`mcp_approval:decide` scope family is retired: it required per-organization grant provisioning that existing organizations never received, leaving every approval surface answering 403 in production. Org admins now work on deploy with nothing to provision. Delegable reviewer scopes can return additively if a customer ever needs non-admin reviewers.
- 6d2507e: Add organization-tier and platform-tier asset upload endpoints. `organizationAssets.uploadImage` lets org admins upload images owned by the organization (for example remote identity provider logos), and `adminAssets.uploadImage` lets platform admins upload platform-wide images. Project-tier asset writes now also record the owning `organization_id` (dual-write), including repairing it on upsert conflicts, ahead of a manual backfill of existing rows.
- bd8e8a2: The MCP approval workflow's rollout gate moves from the `mcp_approval` product feature to the `gram-mcp-approval` PostHog flag, targeted by organization group like other rollout gates. The product feature had no enablement surface and was never on anywhere, so every approval surface answered 403; the PostHog flag is toggled from the console with no deploy or database access. The gate fails closed, and blocked-server redemptions in orgs off the flag still fall back to legacy bypass requests.
- 60f8609: The Watchdog findings KPI now follows the selected time range. The tile was
  hardwired to the trailing 24 hours ending at the window's edge, so picking a
  different range with the date picker left the number unchanged while every
  other tile updated. The riskSignals result now reports window-scoped
  `findings` / `previous_findings` (replacing `findings_24h` /
  `previous_findings_24h`), computed from the same deduplicated window counts
  the risk score already used, and the tile compares against the equal-length
  previous period like its neighbors.

### Patch Changes

- 038c7eb: Opening a project from an organization record could hang forever. Every link
  into a project now addresses it by id, and `project.get` resolves a slug to one
  project before it reads that project's detail.

  Project slugs are unique only within an organization, so a slug the whole
  platform uses matches one project per organization. The detail read counts six
  child tables for every row it matches, and two of those counts have no index on
  `project_id` to use, so a common slug cost one full table scan per organization
  and the read never returned. It now resolves the slug to a single id first and
  counts once.

  `project.get` also takes the organization now. Inside an organization record the
  project is read scoped to it, so a slug names one project rather than an
  arbitrary one, and a project outside that organization is reported as not found
  whichever way it is addressed.

- b2640a3: Classify AI integration poll failures caused by provider outages (persistent 429/5xx or transport errors) so they skip the in-run Temporal retries and defer to the schedule-level failure backoff, and surface the provider's final HTTP status and error body when the guardian retry client exhausts its budget instead of the opaque "giving up" message.
- 18ab66a: Extending an enterprise trial now writes an entry to the organization's audit
  feed, so it is no longer the one trial lifecycle event that leaves no trace
  alongside a trial being armed, demoted and re-armed. The entry names the
  Speakeasy team rather than the operator who acted, and carries the end date the
  trial held before the extension, the end date it holds now, and the number of
  days applied. The write and the entry commit together, so an extension can never
  land silently.

  The activity log reads the new entry as "extended enterprise trial", alongside
  the "started", "ended" and "restarted" entries it already gives the rest of the
  trial lifecycle.

- 6002b21: Extend canonical identity folding to the hooks pages and unproxied MCP usage:
  behind the same rollout flag, the user dimension, unique-user counts, and
  email drill filters fold one employee's linked emails into one identity
  across the hooks summary, skill breakdown, hooks breakdown, timeseries, and
  unproxied MCP server user usage. Literal behavior is unchanged with the flag
  off.
- 472b0f2: Fold the employee list (searchUsers raw-logs path) through the canonical identity map behind the same rollout flag, with a dedicated list-divergence shadow mode.
- 0e5a8f7: Make external credentials and external keys exercisable in local development.
  The real GCP resolver screens customer-supplied service accounts against Gram's
  own project, which requires Gram to be running as a user-managed service
  account, so on a developer machine every credential and key write failed closed
  and the feature could not be run at all. Local development now gets a stub
  identity and an in-process KMS signer, selected the same way the billing and
  WorkOS stubs already are.

  The stand-in signs with RS256 by default, configurable through
  `GRAM_LOCAL_KMS_SIGNING_ALGORITHM`. It is deliberately independent of what any
  key records, so a key recorded with the other algorithm still reports a
  mismatch: agreeing by construction is what the verify probe exists to disprove.

- fd32c6f: Add a glint rule (no-raw-user-email-filter) forbidding raw user_email
  matching or bucketing in squirrel-built ClickHouse queries: the email
  dimension must go through the canonical identity fold so one employee's
  linked emails read as one identity. Known legacy sites carry explicit
  nolint annotations that double as the GA cleanup checklist.
- cdc15c3: Persist the captured agent session's working directory (`session.cwd`) onto chats at hook ingest. The value was already on the wire for canonical (hook.ingest.v1), legacy Claude, and legacy Codex events but previously discarded; it is groundwork for session portability (materializing a moved session into the right project directory).
- 1c1a561: Record `last_used_at` on user sessions and remote sessions when they carry traffic, so a connection that has not been used is distinguishable from one whose token merely keeps refreshing. Writes are coalesced to a five-minute window on both token paths and are best-effort, so they never fail a request that holds a valid credential.
- a268d10: Withhold Polar `credits` and `included_credits` from non-platform-admin callers of `usage.getPeriodUsage`. The fields are now optional and omitted unless `authCtx.IsAdmin` is set, matching the existing admin-only billing meter in the dashboard.

## 1.12.0

### Minor Changes

- ed97a31: The MCP evidence dossier gains three deterministic sources. The assembler now
  consults the code host about a package's declared source repository (stars,
  forks, contributors, commit recency, archived status), asks OSV.dev which
  published vulnerability advisories name the package, and reads the domain
  registry's registration record for a remote server's registrable domain.
  Package registries also surface their declared repository and homepage URLs.
  Each source follows the dossier's existing contract — found, not-found, and
  could-not-look stay distinct, with failures recorded as gaps — and the
  approval page renders the new facts in the evidence panel, including a
  dedicated advisories group where checked-and-clean is shown as a finding
  rather than an absence.
- bbaf839: Adds the MCP approval management API. Admins can list servers awaiting a decision, open one to see the evidence gathered for it alongside any previous decisions, and record an approval or denial with a rationale and an explicit set of principals it covers. Gated by two new permissions so reviewing the queue and committing the organisation to a server can be granted separately. Also generates the TypeScript SDK bindings and React Query hooks for the new endpoints.
- 798360b: A shadow-MCP block link now redeems into the MCP approval workflow: the blocked employee's ask attaches as a requester on the server's single review — deduplicated by canonical URL, evidence gathered — instead of minting a per-user bypass request. The redemption endpoint reports what the token turned into, keeps the legacy bypass request only for identity-only servers and organizations without the approval feature, and the standalone Approval Requests review page retires — the Shadow MCP servers table is the one review surface. The command palette surfaces pending access requests in its place.
- 798360b: MCP approval decisions now enforce: an approval replaces the server's risk-policy bypass audience with the decision's blast radius (defaulting to everyone, stored explicitly), and a denial revokes it — in the same transaction that records the decision, through the same grant machinery the shadow-MCP allow/block controls use, so the policy evaluator is unchanged. Under allow-by-default policies the directions invert (deny writes the block rule, approve clears it), and an approval narrower than everyone is rejected when no block-by-default policy can express it rather than silently widening. Granted principal URNs are validated at intake now that they become enforcement state.
- e6a470f: Assembles the evidence document at approval-request intake. Every admission now gathers the deterministic signals — resolved identity, package-registry metadata, and the org's own traffic exposure — into the versioned document the approval surface renders and decisions freeze. Found, not-published, and could-not-look are distinct outcomes, per-source failures are recorded as gaps inside the document rather than read as clean, and a flaky registry can delay evidence but never lose an admission. The optional research agent stays deliberately outside this document: web-sourced findings keep their own trust tier and lifecycle, and the deterministic document doubles as the agent's briefing when an admin later asks for a run.
- bbaf839: Adds org-exposure signals to the MCP approval evidence set: whether the requesting project is already talking to a server, since when, how often, and how many distinct people have called it. This is the only observed signal in the approval workflow — everything else a server or registry declares about itself — and it is what tells a reviewer what denying a request would actually cost.
- e6a470f: Adds approval-request intake to the MCP approval API. Members can ask for a server to be reviewed by URL or launch command — no permission grant needed, matching the block and bypass surfaces — and admins can promote a risk-policy bypass request into the review queue, carrying the blocked employee's identity and justification with it. Repeat asks for the same server attach to the existing review rather than opening a second one, identity resolution runs at intake so evidence has something to hang off by the time an admin looks, and a re-request reopens a denied review with its decision history intact.
- 0c7f9fc: Evidence gathering for MCP approval requests now probes remote servers directly: their published OAuth metadata through the standard well-known endpoints (auth mode, scopes, dynamic client registration), and their tool declarations through an unauthenticated tools/list assessed for declared and schema-implied capability. Both are the server's own words about itself, gathered without credentials — a server that refuses to answer records a gap, never a clean empty section.

  When the server refuses an unauthenticated tools/list, the gather now falls back to its MCP registry catalog entry, which carries the registry's copy of the tool declarations — labeled as registry-sourced, one step further from the server. A catalog match also fills a new provenance section (official flag, lifecycle status, publish/update recency, visitor estimates), and a new `mcpApproval.refreshEvidence` endpoint re-runs every source on demand, replacing the request's current evidence while leaving frozen decision snapshots untouched.

- e6a470f: Server evidence decouples from asking: mcpApproval.ensureServerReview resolves the evidence dossier for any server URL, opening one in a new unreviewed status when none exists. Dossiers stay out of the decision queue and upgrade in place when someone actually requests the server, so evidence can be inspected before — or without — any review being decided.
- 798360b: Retire the legacy Shadow MCP inventory enforcement endpoints — upsert/delete policy bypass and block/unblock server — now that every allow and deny travels through a recorded MCP approval decision. resolveShadowMCPInventoryRequest stays while pre-approval bypass requests drain.
- bbaf839: Shadow MCP inventory servers now carry their MCP approval request state. Approval request summaries expose the inventory server slug for server_url targets, and inventory list/detail responses include the approval request (id, status, requester count) tracking each server, joining the two surfaces on the same canonical URL identity.
- 798360b: The Shadow MCP page becomes one servers table: the inventory list now unions in review-only targets (requested-but-unobserved URLs and stdio commands, marked by a new target_kind field) on the first page, and the separate Access Requests tab is gone. Every row carries its review state with pending decisions sorted first and filterable; URL rows open the server page, stdio rows open the review sheet.

### Patch Changes

- 4304347: Platform admins can now set the account type on many organizations in one call.
  The new admin endpoint takes a list of organization ids and one account type,
  writes them in a single statement, and reports back the ids it wrote and the ids
  from the request that matched no organization. A stale id therefore costs that
  one row rather than the whole batch. One call carries at most 1000 ids.

  Both admin write paths now accept only `free`, `pro` and `enterprise`, matched
  exactly. The single-organization update endpoint used to take any string, so a
  typo or a difference of capitalisation was written straight to the record. A
  value outside the list is now refused before anything is written, and the refusal
  names it. Existing records holding some other account type are left alone.

  The admin dashboard's bulk selection and confirmation step follow.

- c8b377a: Platform admins can now create an organization without leaving the admin app.
  Until now the only way to open one was the WorkOS dashboard, followed by a wait
  for the event sync to notice it, so setting up a customer meant working in two
  tools and having no way to tell which step had actually landed. A new admin
  endpoint creates the organization in WorkOS and in Gram in one call and reports
  it back, ready for the existing list, detail and update endpoints.

  The organization it creates is deliberately plain: no members, not whitelisted,
  no trial, and on the free tier. Each of those is a separate decision with its
  own endpoint, and creating an organization is not a way to make any of them.

  The new organization is safe to create even while WorkOS is delivering the event
  for it. Both writers derive the Gram organization id from the WorkOS one, so the
  admin write and the event sync land on the same row whichever gets there first,
  and an organization the sync already created keeps the slug it was given rather
  than being renamed.

  A deployment with no WorkOS configuration refuses the request and says so, rather
  than minting an organization nobody could log into. If WorkOS refuses the create,
  Gram stores nothing and the request fails as an upstream error, with the detail in
  the server logs rather than in the response. If a later step fails, everything
  Gram wrote is rolled back, but the WorkOS organization is already real and the
  event sync creates a Gram row for it shortly afterwards.

  Names are validated exactly as self-serve signup validates them, because both
  paths now run the same validator: an organization created by an operator cannot
  be named something a customer could not have named it.

  The local development identity provider gained the two organization routes this
  flow needs, so the whole thing can be exercised without a WorkOS account.

  The admin dashboard button follows.

- 1c02a8a: Platform admins can now disable an organization and undo it. Until now the only
  thing that could disable an organization was the WorkOS `organization.deleted`
  webhook, and nothing anywhere could re-enable one, so an operator had no way to
  cut off access or to reverse a disable that turned out to be wrong. Two admin
  endpoints cover both directions and report the organization back in its new
  state, which the existing list and detail endpoints already surface.

  Disabling is keyed on the Gram organization id rather than the WorkOS one, so an
  organization that was never linked to WorkOS can be disabled like any other.
  Disabling an organization that is already disabled keeps the original timestamp
  instead of moving it, so the record of when access was cut stays true. Neither
  direction touches the whitelist flag, which is the separate not-yet-approved
  gate, nor the WorkOS webhook cursor, which only the webhook path may write.

  All three organization writes now read the organization back by id alone, which
  also corrects the existing update endpoint. An organization id and another
  organization's slug can be the same string, and the read that produced the
  response resolved either, so a write could return a different organization than
  the one it changed. Addressing one of these writes by slug now returns a
  not-found instead of a success describing an organization that was never
  touched. Reading an organization by slug still works, and when the same string
  is one organization's id and another's slug the exact id match now wins instead
  of the database picking either row.

  The admin dashboard row action and confirmation dialog follow.

- dee31a5: Platform admins can now give a customer more time on a running enterprise trial.
  Until now the trial end date was written once, when the trial was granted, and
  nothing anywhere could move it, so an operator who wanted to buy a customer
  another two weeks had no way to do it.

  The extension is added to the trial's current end date rather than to today, so
  "another two weeks" means two weeks on top of whatever the customer has left,
  and extending a trial that still has three weeks to run cannot accidentally
  shorten it. Extensions accumulate, and a single one is capped at a year.

  Only a running trial can be extended. A trial that has already converted to a
  contract, one that has been demoted, and one whose date has passed but that the
  expiry sweeper has not reached yet are all rejected with an error that leaves the
  date where it was, rather than quietly re-arming a trial that has already ended.
  An organization id that matches nothing is reported as not found, the same answer
  the disable and enable actions already give, so one mistyped id does not send an
  operator off to inspect a trial that was never the problem.
  Extending a trial changes the end date and nothing else: the organization's
  account type, its whitelist flag and the record of when the trial began all stay
  as they were.

  The admin dashboard row action follows.

- 8b6278d: The admin API can now report how big the platform is in one call. `GET /admin/organizations.stats` returns the number of organizations in total, the number created in the last 7 days, the number whose enterprise trial is ending soon, the number disabled, and the number disabled in the last 7 days. The total and both 7-day figures include disabled organizations, so the total reports the real platform size rather than the organizations list's default active-only view. None of the five figures narrows to the caller's list filters, so they stay put while an operator filters the list. The ending-soon figure is counted from the same trial state definition the organizations list filters on, so the figure agrees with the rows an operator lands on after clicking it.
- 2d5e6bb: Platform admins can now put a demoted enterprise trial back on. Until now the
  expiry sweeper's demotion was one-way: it dropped the organization to the free
  tier, put it back behind the book-a-demo gate and switched off its model
  provider keys. Only the keys could be undone, one at a time, through the
  existing admin action for enabling a key; the tier and the gate had no undo at
  all. An operator who wanted to give a customer a second run had no way to do it,
  and extending the trial was not the same thing, because an extension moves an
  end date and leaves the free tier exactly where the demotion left it.

  Re-arming restores all of it at once: the account type the trial grants, the
  whitelist flag, every model provider key the demotion switched off, and a fresh
  run of the length the operator asks for, capped at a year and counted from now. The end date is
  counted from now rather than added to the old one on purpose, because a demoted
  trial's end date is already in the past and adding to it could land in the past
  again, which would leave the sweeper free to demote the organization a second
  time within the hour.

  One caveat on the keys: this is the deployed behaviour. A local development
  stack has no OpenRouter account behind it, and its stand-in client accepts the
  refresh without doing anything, so a re-arm there reports success and restores
  the tier while both key rows stay switched off. Enabling a key locally has the
  same gap.

  The keys come back up before any of the database changes are committed. That
  ordering is the opposite of the demotion's, and it is deliberate: if the model
  provider refuses, the organization stays demoted and on the free tier, and the
  operator can retry. Any key that came back up before the refusal stays up, which
  is what makes the retry cheap. The alternative would advertise a running trial
  to a customer whose keys were still switched off.

  Only a demoted trial can be re-armed. A trial that is already running is
  rejected, so re-arm cannot be used as an extend that ignores the extension
  rules. An organization id that matches nothing is reported as not found, the
  same answer the disable, enable and extend actions already give, so a mistyped
  id does not send an operator off to inspect a trial that was never the problem.

  The activity log reads the new entry as "restarted enterprise trial", credited
  to the Speakeasy team rather than to the operator who ran it, which is the same
  label the log already gives a Speakeasy action inside a customer's
  organization. The admin dashboard row action follows.

- 112a408: Keep actively-running agent sessions listed under a date-range filter. The
  chat list previously required a session's newest message to fall inside the
  requested range, so a session that logged a message after the client's frozen
  `to` bound vanished from the Agent Sessions page until the range was
  re-selected. The range test is now interval overlap: last activity after the
  range opens and created before it closes.
- 0f21e6a: Stop a chronically failing AI integration sync from ringing failure monitors forever, and make its failure diagnostics actionable without exposing provider payloads to organization members. Poll failures now back off exponentially — each consecutive final failure doubles the delay before the next run, bounded by a 6h ceiling and anchored on recording time so long runs don't erase the early rounds — and a success, a config save, or re-enabling the schedule resets the streak and makes it due again immediately. Pollers retain normal diagnostic error chains for Temporal and worker logs, while the activity boundary separately derives the safe error persisted to `last_poll_error`. Codex JSON decode failures include the offending log record internally, but customer-visible status includes only the log id and decoder error.
- 7da1436: The activity log can now record and render a restarted enterprise trial. The
  entry reads "restarted enterprise trial" and is credited to the Speakeasy team
  rather than to the individual operator, which is the label the log already gives
  a Speakeasy action taken inside a customer's organization.

  Nothing produces the entry yet. The admin action that restarts a trial follows
  separately, and this change is the log's half of it: the action name, the writer
  that records it, and the phrase the dashboard shows for it.

  The collective "Speakeasy Team" label now has one definition instead of two.
  The activity log applies it on read, by matching an actor against the members of
  the Speakeasy organization. A writer that already knows it is acting as staff
  has to apply the same label when it records the entry, because the read-time
  mask can only recognise an actor that has a Gram user id, and an operator
  authenticated through the admin app does not have one. Both paths now read the
  label from the same constant, so one action cannot appear under two different
  names depending on which path wrote it.

- 2fc4c57: Cost analytics email filters and group-bys can fold one employee's directory,
  personal, and case-variant emails into one canonical identity via the
  ClickHouse identity map, gated by a PostHog rollout flag with a shadow-compare
  mode that validates the fold on live traffic before serving it. Off by
  default; literal matching is unchanged.
- c62e192: Extend canonical identity folding to the employee detail pages, the
  enrollment list, and the billing email breakdown: behind the same rollout
  flag, per-user metrics scope through the identity map (email identifiers
  resolve entirely in-query), the enrollment list shows one row per employee,
  and billing email slices fold to canonical identities. Literal behavior is
  unchanged with the flag off.
- 6324cdb: Add the ClickHouse identity_map fold tables (live + staging twin). Inert in
  this release: the sync worker and analytics readers land separately. The map
  folds each unambiguous directory or linked-account email to its owning user so
  analytics queries can resolve one employee to one identity via joinGet.
- a3a5186: Trigger an immediate identity map sync when an account link gains attribution
  during ingest or a WorkOS directory membership changes, instead of waiting out
  the sync schedule. Triggers are throttled per process and go through the
  schedule's overlap-skip policy, so chatty ingest coalesces and concurrent
  requests are safe; a lost trigger degrades to the next scheduled tick.
- 38da532: Add the identity map sync worker: a scheduled Temporal workflow rebuilds the
  ClickHouse identity_map fold table from the Postgres directory every 15
  minutes, mapping each unambiguous directory or linked-account email to its
  owning user. Full refresh into a staging table with an atomic swap, so
  deletions propagate and readers never observe a partial map. Nothing reads the
  map yet; analytics folding lands separately.
- aad88f0: Stop leftover trial reminder emails after a customer converts or a trial
  expires. `trialActive` is now cleared in Loops on Polar conversion, an admin
  account-type change, and demotion, so the 7-day and 1-day sequences no longer
  keep sending to paying or expired orgs.

## 1.11.0

### Minor Changes

- d7dca3d: Add exact range-bounded activity totals and independent pagination to assistant sessions.

### Patch Changes

- 1b00702: Scope device agent fleet configuration to organization admins. Viewing it
  (`agent.getConfiguration`) now requires `org:admin`, matching the existing
  requirement on `agent.updateConfiguration`, and the dashboard hides the Device
  Agent Configuration tab from non-admins. The Setup tab stays available to
  organization readers.
- eaa0649: Serve the hooks@0.3.22 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 97c1c32: Apply the phased hooks rollout gate to the publish freshness read. A hooks
  generator version bump used to flip every rollout-gated org's publish status to
  "needs syncing" permanently: publishing carries a gated org's hooks subtree
  verbatim (by design), so the stored hooks version could never reach the current
  constant that GetPublishStatus compared against. The status read now runs the
  same eligibility check as the publish path and skips the hooks version/config
  comparison for orgs the rollout hasn't cleared — their published hooks are
  their target, so only MCP content changes count against freshness. Cleared
  orgs still read a pending hooks bump (or a deferred hook-config change) as
  stale, prompting the publish that applies it.

## 1.10.0

### Minor Changes

- ae7f01b: The assistant detail panel is now fully configurable and observable. Overview settings (name, model, concurrency, warm TTL) are editable in place. The Sessions tab shows aggregate stats (sessions, messages, cost, tokens) over a selectable time range defaulting to the last 30 days, with per-session cost in the list. Triggers expand in place to show their recent traffic via the new `triggers.listEvents` endpoint, with each dispatched event linking to the conversation it was routed to.
- c66958e: Agent sessions routed through LiteLLM keep their LiteLLM association even when the agent's own hook stream captures the transcript: they match the LiteLLM platform filter and display as "<Client> via LiteLLM" in the session list and detail views.
- ca0f1c1: Encrypt platform OpenRouter API keys at rest. New keys are written with an
  AES-256-GCM encrypted copy alongside the plaintext column (dual-write during
  the expand phase), every read path prefers the encrypted copy and lazily
  records ciphertext for legacy plaintext rows, and the credits monitoring
  activity decrypts inside the activity boundary. A new platform-admin
  `adminOpenRouterKeys` service and dashboard page list every organization's
  keys with their credit limit, live usage, and encryption state, with actions
  to encrypt (verify the ciphertext, then clear the plaintext), enable, and
  disable a key. Enable and disable actions are audit logged against the owning
  organization; the encrypt action is internal storage hygiene and is not
  surfaced in customer-visible audit logs.

### Patch Changes

- 4dd8211: Expand user email filters in cost analytics and session lists to include the
  employee's directory email and linked AI account emails. User drill-down pages
  now report the same cost, token, tool-call, and session totals across work and
  personal account identities.
- a2bc9ed: Stop LiteLLM-proxied agent sessions from persisting each assistant turn twice,
  and label Claude Code sessions as Claude Code. The proxy reports the completion
  the moment the model returns it and the agent's own hook stream reports the same
  text when the turn ends; prompts already collapsed onto one row through the
  session's native marker, but assistant turns share no identity across the two
  observers, so both rows survived. A proxied assistant turn is now dropped for
  sessions a Claude hook stream already captured (cost and telemetry for the
  proxied call are unaffected), so those sessions are attributed to the agent that
  ran them rather than to the proxy. Separately, the bare `claude` adapter slug the
  hooks binary sends now resolves to the `claude-code` surface even when a session
  has no OpenTelemetry stream, instead of colliding with the `claude` the Anthropic
  compliance import writes for Claude Chat Desktop and being displayed as that
  surface.
- cfc020f: Harden OpenAPI-from-URL (and in-process image-from-URL) fetches against SSRF. User-supplied URLs are rejected unless they are https with a host that passes the guardian blocklist (loopback, RFC 1918, link-local/metadata, and other reserved ranges), and redirects are capped and re-checked so a hostile target cannot chain into private address space or downgrade to plaintext HTTP.

## 1.9.0

### Minor Changes

- 0e614ac: chat.list accepts a `user_id` filter so callers with project-wide chat visibility can narrow results to a specific Gram user. The Project Assistant dock uses it, together with the dashboard source-kind filter, so "Continue chat" only offers sessions the viewer started from the dashboard.
- 2b6ebb0: Cache OAuth client ID metadata documents instead of refetching them on every
  authorization request, honoring upstream `Cache-Control` and `Expires` headers
  within a 5 minute to 24 hour bound and revalidating with `If-None-Match`. A
  fetch or validation failure leaves the cached document untouched and fails the
  request rather than serving a stale one.
- 6f8d740: Add `userSessionIssuersCimdClients.verifyURL`, which probes a client ID metadata document URL and reports whether it is reachable and spec-compliant without saving anything. Every probe outcome is a successful response distinguishing a malformed URL, an unreachable endpoint, a non-JSON body, and a document that violates the spec, so an operator can fix a URL before adding it rather than discovering the problem when a client fails to authorize. Adding a URL does not fetch the document itself, so configuration never depends on a vendor's host being up; verification is an explicit step taken when it is wanted. The endpoint is rate limited per project, since it is the one place a caller can make Gram fetch a URL of their choosing. The OAuth authorization path is unchanged and still reports these outcomes as a single opaque error, so it cannot be used to probe external hosts.
- 43107ac: Add compact tool-call rows with separately loaded, persisted two-sentence summaries and risk-first detail expansion.
- 5ffabf3: Freeze external key identity: `externalKeys.updateAwsKms` and `externalKeys.updateGcpKms` no longer accept `key_arn` / `resource_name` or `algorithm` and cover only `name`, `external_credential_id` and `customer_grant_reference`, so changing what a key is now means deleting it and creating a new one (a breaking change to those two methods). Deleting a key is refused with a conflict while a JSON Web Key Set or published key still references it, and `createGcpKms` now requires a fully-qualified crypto key version path.
- 3b8d9fc: Catalog entries from external MCP registries now carry the registry's linked source repository and published packages, which the registry client previously dropped. Both are registry declarations — nothing ties a linked repository or package to what a remote endpoint actually runs — and the API descriptions say so. These feed the MCP approval evidence surface and the upcoming artifact pin-and-fetch work.
- 6f44265: Assistants no longer send every MCP tool schema to the model on every call. MCP tools are discovered on demand through a search tool, MCP servers connect on first use instead of during assistant startup, and dropped MCP connections reseat automatically instead of requiring a reconnect tool call. This keeps provider prompt caching effective for assistants with large toolsets and removes MCP handshakes from assistant cold-start latency.
- 8f3fb58: Show the supported client that originated an Agent Session routed through LiteLLM while preserving LiteLLM filtering.
- 6f44265: Assistant runtimes can now run locally: the new `local` runtime provider (the
  local-development default) starts one Docker container per assistant on demand,
  reuses it across turns, and automatically replaces idle containers when the
  runtime image is rebuilt — no Fly.io credentials or registry pushes needed for
  local image development.
- fffe50d: Emit the MCP protocol version to OpenTelemetry on all five inbound MCP paths. Traces now carry `gram.mcp.requested_protocol_version` and `gram.mcp.negotiated_protocol_version`, and a new unsampled `mcp.initialize` counter breaks handshakes down by revision, so client version adoption can be measured and a version-specific failure can be diagnosed.
- 7c02667: Organization names accept punctuation and every script. The old rule allowed
  only letters, digits, spaces, hyphens and underscores, which turned away
  "Acme, Inc.", "Bob's Bakery", "Café Zoë", and — more importantly — every
  company whose name is not written in the Latin alphabet, since a name in
  Japanese, Chinese, Korean, Cyrillic, Arabic or Hebrew could not clear the rule
  at all. Names are now capped at 100 characters (counted in characters, so a
  non-Latin name gets the same room a Latin one does), must carry at least two
  letters or numbers, and may use anything that renders: control characters, bidi
  overrides and other invisible formatting are still rejected, and whitespace is
  normalized. The URL slug is unaffected in shape — it is still derived
  separately, with a generated fallback for names that contain fewer than two
  URL-safe characters.
- c2c59c8: Let organization admins set an organization-wide automatic remote session refresh policy (Disabled, User controlled, or Required) from the MCP Connections page, and surface the effective policy to end users on the OAuth consent screen. Required keeps every eligible connection refreshed and shows the consent control locked; Disabled stops background refresh and states it read-only so users know idle connections will lapse.
- 530feba: Attach files to the Project Assistant. The composer accepts files from the paperclip or by dropping them anywhere on the chat, and the assistant can read them: images and text-like files (including OpenAPI specs) travel with the turn, and anything it cannot read inline comes with a short-lived download link.
- 8ae2c53: Revoke Remote Session credentials upstream via RFC 7009. Remote session issuers gain a `revocation_endpoint`, discovered from the issuer's RFC 8414 metadata document during issuer refresh. When a Remote Session is revoked, Gram now posts the stored token to the issuer's revocation endpoint so the upstream authorization server drops it, instead of leaving a live access/refresh pair that keeps working elsewhere until it expires on its own clock.

  This covers every path that ends a session: revoking one session, revoking all of a client's sessions, deleting a client, which cascades a soft-delete to its sessions, and the consent screen's per-provider "Disconnect" — the one an end user drives rather than an admin. Batches run under bounded concurrency and a single budget for the whole batch, since every session on a client shares one upstream host.

  The upstream call is best-effort by construction: it runs after the local revoke has committed, is bounded by a short timeout, and routes through the guardian egress policy. Failures are logged and metered, never surfaced to the caller — the local revoke is the security control the caller asked for and it has already succeeded. Issuers that advertise no revocation endpoint are recorded as a distinct `skipped` metric outcome rather than folded into success or failure, since that is the expected case for a large share of upstreams. A batch that exhausts its budget before reaching every session records the remainder as `dropped` rather than passing them off as done.

- 82f8bbc: Propagate retroactive risk-exclusion changes into ClickHouse: creating, updating, disabling, or deleting an exclusion now rewrites the affected findings' effective state in the ClickHouse store as well as Postgres.
- a2b272c: Warn when an identity provider duplicates an issuer URL that already exists, at all three tiers and on both create and edit. The warning is advisory and never blocks the write, since duplicating an issuer has legitimate use cases.
- e8d3459: Score Watchdog signals from the matched risk policy's configured score, and simplify the signal drawer to a single Create-exclusion action.

### Patch Changes

- 37c036b: Stop the admin organizations list from returning a next-page cursor on the last full page. When the number of matching organizations was an exact multiple of the page size, the final page still carried a cursor, so the next page came back empty. The endpoint now reads one row past the page to decide whether a next page exists.
- 341be47: Attribute Cursor usage events to sessions by decoding conversationId into the standard GenAI conversation attribute.
- 8f8f280: Stop Codex hooks failing with exit code 127. The hook command Codex caches for
  a session pointed at one versioned plugin cache directory, so a background
  plugin refresh that swapped that directory out left the session invoking a
  bootstrap script that no longer existed — the shell reported "command not
  found" and Codex surfaced it as `SessionStart`/`UserPromptSubmit` failures. The
  bootstrap now persists itself and its deployment config together in Codex's
  version-independent plugin data directory. Once ready, hook commands execute
  that stable bundle and use the installed payload only to refresh it; the newest
  cache sibling remains a first-run migration fallback. Unix and Windows both
  honour the configured install-failure policy with an explanatory diagnostic
  instead of an opaque missing-command failure.

  Also fixes the trusted-hash computation for Codex hooks: it was serialising the
  command with Go's HTML escaping, so any command containing `>`, `<`, or `&`
  hashed differently than Codex computes it and the hook was silently dropped as
  untrusted.

- 8589630: Fix employee usage pages under-reporting tokens and cost. Ingest attributes a
  person's telemetry two different ways — hook events resolve the sender's email
  to a Gram user id and carry both, while the rows that actually carry tokens and
  cost (Claude/Codex OTEL and the Anthropic, Codex and Cursor usage imports) carry
  only the provider account's email. The employee-scoped queries matched a single
  collapsed identifier, so they saw one shape and silently dropped the other: an
  employee page could show sessions and tool calls next to zero tokens and zero
  cost.

  The per-user metrics summary, observability overview, time series, tool
  breakdown and data-flow graph now scope to the employee's whole identity set —
  their Gram user id, their directory email, and the emails of their linked AI
  accounts — resolved from the user directory rather than from telemetry row
  identity, so a stray row cannot hand one person another's usage. Personal
  accounts benefit most, since they usually sign in with an email that differs
  from the directory one and previously joined to nothing. The per-user metrics
  summary also selects cost and cache tokens, which its response has always
  carried but the query never populated.

- 4556bf0: Serve challenge-log buckets from the pre-aggregated ClickHouse summary and
  paginate resolved and unresolved results in ClickHouse.
- 0dd2a37: Serve the hooks@0.3.21 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- abcde04: Logging out now returns `Clear-Site-Data: "cookies", "storage"`, so the browser drops the session cookie across the origin's registrable domain and empties localStorage, sessionStorage, IndexedDB and Cache Storage. Previously teardown relied entirely on an expiring `Set-Cookie` plus a best-effort localStorage sweep, both of which leave data behind when a cookie attribute drifts or a page navigates away mid-logout. The theme preference and project favorites still survive a logout: the dashboard reads them before the request goes out and writes them back once the response lands.
- f65e1ea: Internal groundwork for the MCP approval workflow: summarise what an MCP tool declares it can do, from its MCP annotations and the shape of its input schema. No user-facing behaviour yet.
- 8b09caf: Internal groundwork for the MCP approval workflow: resolve an observed MCP server reference — a remote URL or a stdio launch command — into a stable artifact identity, and record whether that reference names an exact version. No user-facing behaviour yet.
- 3650129: Record an actor display name on audit entries written from organization-less sessions. `sessions.Authenticate` now populates the actor email for sessions with no active organization, and enterprise-trial arming threads the actor email through provisioning so the self-signup callback — which has no auth context — still attributes the `organization:enterprise_trial_armed` entry instead of storing a bare actor id.
- d553497: Route authorization challenge logging through Pub/Sub before persisting events
  to ClickHouse. This decouples authorization request paths from ClickHouse
  availability and makes message redelivery idempotent by challenge ID.
- b05b32b: Slack tool calls that a caller has to fix are no longer reported as server
  errors. The Slack Web API answers HTTP 200 with `ok: false` for essentially
  every argument, permission, and state problem, so a thread timestamp that names
  no thread, a channel the bot was never invited to, a token missing a scope, or
  blocks that fail validation all arrived as untyped failures and were logged at
  error level by the MCP tool layer. A single misconfigured client emitting a few
  hundred of those an hour was enough to hold the component's error-log anomaly
  monitor at its threshold for a whole alert window, masking any genuine
  regression behind it.

  Slack refusals now carry the envelope error code, and the MCP tool boundary
  answers a caller-attributed failure with a 400 logged at warn — still recorded
  with the upstream code and the tool name, and no longer marking the request span
  as errored — while Slack's own failures (`internal_error`, `ratelimited`,
  5xx responses) keep error severity. `platform_slack_add_reaction` also treats
  `already_reacted` as the successful no-op it is, since the reaction the caller
  asked for is already on the message.

## 1.8.0

### Minor Changes

- 4c6fc7f: Widen the assistant runtime's message representation from plain strings to structured text|image content parts, end to end through the Go runtime and the Rust runner. Message content is now a string-or-parts union on both sides of the runner wire protocol (back-compat in both directions), history replay prefers the structured content captured at store time over the plain-text projection, turn requests gain an optional `input_parts` field, and chat persistence strips inline `data:` image bytes to text placeholders before anything is written at rest. Behavior-neutral groundwork: nothing produces image parts yet.
- a85b554: Fetch Slack images server-side and inject them as vision content in assistant turns. Image attachments on a triggering Slack message (up to 4 files, 8 MiB total per turn) are downloaded concurrently through the authenticated Slack API, validated by magic-byte sniffing against an image allowlist (png/jpeg/gif/webp, 10 MiB per file), and attached to the turn as `image_url` input parts with `data:` URIs. For images referenced later in a thread, the assistant gains a generic `inspect_asset` runner tool that fetches any directly reachable image URL, validates it, and attaches it to the conversation as a user message; a new `platform_slack_get_file_url` tool bridges Slack's credentialed downloads by minting a short-lived, sealed download URL served by the Gram server's Slack file proxy. Image bytes live only in the live inference path — persistence continues to sanitize `data:` URIs to text placeholders at rest.
- 91f8234: An organization whose enterprise trial has ended now lands on a page that says so and books an upgrade call, instead of the generic book-a-demo screen a company that had never heard of Gram sees. Anyone still inside a trial can reach the same page from the sidebar countdown to upgrade early.
- c95b913: Add the `risk.getSignals` endpoint and finding attribution ingest backing the internal Watchdog page.
- 3705830: Scan captured skill manifests for prompt injection at capture time and show current-version findings on skill details. Admins can configure the existing Prompt Injection policy from the Skills page. A completed judgement records either a finding or clean coverage; unavailable judgements are retried on a later activation and never become durable clean results. Scanning never fails the upload. Coverage is usage-based rather than catalog-based, so a version no agent ever loads is never judged.
- ca5adf0: Carry Slack file attachment metadata through trigger ingestion into the assistant turn context. Message events that share files (e.g. the `file_share` subtype) now surface each attachment's id, name, mimetype, and size in the turn's message-context block, and the `files` list is addressable from Slack trigger CEL filters. Metadata only — file contents are not fetched.

### Patch Changes

- 85f9ddc: Assistant runtimes on the GKE backend now roll onto the configured runtime image automatically. Previously a claimed sandbox kept its admission-time image forever unless the assistant went idle long enough for the inactivity janitor, so regularly used assistants never picked up deployed runner changes — and even a fresh claim could adopt a warm-pool pod pre-warmed on an older image. The deploy-time image recycle sweep now covers GKE runtimes (idle-gated claim re-adoption), turn admission recycles a stale claim lazily and drains stale warm-pool pods with bounded retries, and persisted runtime metadata records the pod's actual image instead of the configured one.
- 2e00c71: Custom domain ingresses now route /shared/skills to the Gram server, so public skill share pages resolve on custom domains instead of returning an edge 404. Existing domains pick up the new route on their next ingress re-apply (e.g. saving domain settings).
- 6102452: Send lifecycle emails to organization admins when Enterprise trials start and approach expiration through the Loops workflow integration.

## 1.7.0

### Minor Changes

- 5027338: The MCP server Clients and Sessions tab now leads with active session and client counts, and renders both listings as searchable, filterable, sortable tables paginated ten rows at a time, with member avatars and creation dates on sessions. The clients table reports how many active sessions each client holds, backed by a new `active_session_count` field on the user session clients API, and clicking that count narrows both listings to that client behind a clear-filter bar.
- 374394a: The user-session OAuth authorization server now emits the RFC 9207 `iss` parameter on every authorization response, success and error alike, and advertises `authorization_response_iss_parameter_supported` in its metadata document. This satisfies the MCP 2026-07-28 Authorization Response Validation requirement and lets MCP clients holding concurrent flows against several authorization servers detect a mix-up attack.

### Patch Changes

- 19ca2a8: Keep shadow MCP risk finding descriptions generic instead of naming the tool that was called.
- 1fa0caf: Surface that Claude Cowork still needs its own manual setup step when Device
  Agent is selected on the "Instrument agents" onboarding step — Device Agent
  only covers coding assistants running on the developer's machine, not
  Cowork's cloud sandbox. The new note links straight into the Manual Setup
  flow for Cowork.

  Also aligns MDM vendor wording with the Iru rebrand ("Iru (formerly Kandji)")
  across the Device Agent setup page and Codex onboarding copy, matching the
  naming already used on the MDM integrations page.

  Conversation events (`UserPromptSubmit`/`Stop`) are now also written to
  ClickHouse telemetry so the onboarding "Confirm traffic" feed shows prompts
  and assistant replies, not only tool calls.

## 1.6.0

### Minor Changes

- e136806: MCP server detail pages gain a Clients and Sessions tab, which lists the clients registered against the server's session issuer alongside its active sessions, and takes over the user-sessions listing that previously sat under authentication settings. CIMD-resolved OAuth clients are now distinguished from DCR-registered ones in the dashboard.
- 44d50c3: Signing up for Gram now starts a 14-day enterprise trial. Your new organization opens on the enterprise tier with the full enterprise feature set enabled, and the trial window is recorded so the tier returns to free when it ends.
- 46a645f: Platform admins can now consolidate an organization's remote identity provider onto the shared platform catalog entry for the same upstream. A new Convergence tab on a platform provider lists the organizations running their own provider for that upstream, along with how many clients would move and any metadata differences, and consolidating one re-points those clients without anyone having to sign in again. Providers whose issuer URL differs only by a trailing slash or an explicit default port now count as the same upstream, since those near-duplicates are the ones most worth folding together.
- 6ff5ca0: Add user-opted-in automatic remote session token refresh and hide its organization settings until enabled.
- 76592ef: Remove the legacy OAuth proxy provider system now that toolsets are migrated to user session issuers: the `/oauth/*` proxy serving path (its token endpoint now answers `invalid_grant` so clients holding proxy refresh tokens re-authorize against their user session issuer instead of exchanging stale tokens indefinitely, outside issuer consent, session duration and revocation; authorize and register are gone), the `oauth/providers` package, the proxy management endpoints (`toolsets.addOAuthProxyServer` / `updateOAuthProxyServer`), the throwaway migration enablement (`remoteSessionClients.cloneClientFromOAuthProxyProvider`, `userSessionIssuers.migrateLegacyGramRegistrations`), the `AdditionalCacheKeys` cache fan-out mechanism, and the OAuth-proxy audit _emit_ path (historical audit entries still render). `external_oauth_server_metadata` is unaffected. The `oauth_proxy_*` tables and the `toolsets.oauth_proxy_server_id` column are left in place for a later data-drop migration.
- 740746e: Publish compatible Cursor and Codex plugins from a shared Agent Plugins 1.0 package and expose compatibility on plugin responses.
- 16e3bf7: An organization that starts a Gram trial now receives $50 of chat credits instead of the full enterprise amount. Gram applies the same $50 ceiling to the inference it runs on the organization's behalf, such as chat titles and risk analysis. A trial that is already in progress keeps the credits it has.

  The billing page now shows the credit ceiling that is set for your organization. An organization whose ceiling was raised sees that amount instead of the standard amount for its plan.

- 535b669: Enterprise trials now close themselves. An hourly job finds each trial organization whose trial window ended without converting to a contract, returns it to the free plan, drops it from the whitelist, and disables its platform model key so it can no longer spend. Every demotion is written to the audit log under `organization:enterprise_trial_demoted`. A trial that converts before it expires is never touched, and a trial is demoted at most once.

### Patch Changes

- 622942f: Remove legacy deny-effect RBAC grants from the server. Authorization exceptions
  continue to use explicit exclusion scopes, preserving existing dashboard rule
  behavior while simplifying grant storage and evaluation to allow-only rows.
- 1d42bb6: Stop double counting Codex/ChatGPT compliance COSTS events. The feed repeats
  the same `event_id` across log files, and `telemetry_logs` has no uniqueness
  constraint, so each repeat was imported as its own row and inflated every
  token and cost aggregate downstream. The importer now checks the
  `codex.compliance.event_hash` fingerprint it already stamps against rows
  already ingested for the project and drops the repeats, which also makes
  re-polling a window idempotent instead of doubling it.
- 6110071: Support compressed Git upload-pack requests through marketplace URLs.
- ea9a0e4: Serve the hooks@0.3.19 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 8e56f5a: Prevent organization-less login sessions from failing RBAC grant preparation.
- b5b9a6a: Keep Cursor and Codex marketplace entries on their native package formats while publishing Agent Plugins packages additively.
- aa981b7: Reject organization names that contain fewer than two letters or numbers. A name made up entirely of punctuation, such as `-----` or `___`, previously passed validation and produced an organization whose URL slug was empty. The rule is enforced by the shared name check, so it covers both the sign-up parameter on login and the register endpoint, including requests that skip the sign-up form. Existing organizations are unaffected.
- 793abde: Public skill share links now use your custom domain when one is verified and activated. The share page (and a raw SKILL.md download) is served at `https://<your-domain>/shared/skills/<token>`, scoped so a domain can only ever serve skills belonging to its own organization, and the dashboard copies links with the custom domain automatically.
- 80227fa: Trigger delivery telemetry logs now record a proper `trigger-instance:<uuid>` URN and the active trace context instead of a generic `urn:uuid:` identifier with empty trace and span ids.

## 1.5.0

### Minor Changes

- 546c449: Collect a work email on the sign-up page and hand it to the hosted AuthKit
  screen. `auth.login` takes an optional `email`; when a login carries a company
  name — the marker that it began on `/sign-up` — the server sets WorkOS's
  `login_hint` so the email field arrives pre-filled, and `screen_hint=sign-up` so
  the user lands on the sign-up screen rather than sign-in. The email is validated
  before the login nonce is minted and is never stored. The call to action now
  reads "Start Trial"; it previously named a single identity provider, which
  misdescribed a hand-off that has always been generic.
- 0afb752: Import ChatGPT conversations from the OpenAI Compliance Logs Platform. A new `chatgpt_compliance` AI-integration provider polls workspace-scoped `CONVERSATION_MESSAGE` log files (the supported successor to the deprecated stateful conversations endpoint) and persists them as external chats and messages — the same tables and Agent Sessions surface the Anthropic compliance import feeds. The provider is separate from `codex_compliance` because the scopes differ: COSTS files are per API organization while conversation logs are per ChatGPT workspace, so the new config takes a workspace UUID. Includes the workspace-scoped compliance client, Temporal schedule wiring, and a "ChatGPT Conversations" integration card in org settings.
- 2a6e703: Gram Session OAuth issuers can now control which OAuth Client ID Metadata Document clients they accept, decided before any document is fetched. An issuer can admit Gram's curated catalog of verified MCP clients (Claude Code, Claude, VS Code, Zed, Goose, ChatGPT, Codex CLI, Notion, MCPJam, Factory Droid, ToolHive) plus any URLs configured on it, admit any spec-valid client, or admit none at all; the new `userSessionIssuersCimdClients` service lists the catalog and manages per-issuer URLs, and the admission mode is readable and writable on the existing `userSessionIssuers` endpoints. Issuers that have not chosen a mode currently record what the curated policy would have decided without enforcing it, so nothing changes for existing clients while the platform gathers evidence that enforcement is safe to make the default. Separately, a metadata document that omits `token_endpoint_auth_method` is now accepted as a public client rather than rejected, matching the spec and unblocking clients such as ChatGPT and Codex CLI whose documents omit it.
- 7fd5e1a: Classify Codex account identity and billing mode (DNO-734). Codex sessions on
  every capture path (legacy hooks, OTEL logs, ingest adapter) now stamp
  account_type from email resolution — resolved work email is team, anything
  else personal — and team sessions resolve the org-level billing mode declared
  on the codex_compliance integration config (the session provider "openai" now
  maps to that config, fixing the mapping bug that made the config's
  billing_mode unreachable). Compliance COSTS import rows (codex and
  ChatGPT/Work) carry account_type=team and the config's billing mode directly.
  The estimated-cost tooltip copy mentions ChatGPT plans alongside Claude's.
- b9590ce: Meter Codex cloud usage (GitHub code review, web tasks) from the compliance
  COSTS feed — those surfaces have no OTEL stream, so their token counts now
  promote to `gen_ai.usage.*` and count toward TUM. Device clients keep
  metering via OTEL, and unrecognized clients stay un-metered so a new surface
  cannot silently double count.
- 49e00bb: Import Codex cloud task transcripts as agent sessions (DNO-752). A new
  codex_cloud_sessions schedule on the chatgpt_compliance integration polls the
  workspace-scoped CODEX_LOG compliance feed and persists cloud web-task
  prompts and responses as external chats + messages under the new codex-web
  chat source, with prompt-derived titles and idempotent replays. Only
  CODEX_WEB client events are imported (desktop-app events are counted and
  skipped pending the unified-app verification), and the feed's per-turn token
  counts are deliberately not persisted — cloud tokens meter through the
  compliance COSTS promotion, so carrying them here would double count.
  Enforcement over cloud runs remains impossible (post-hoc batch feed); this
  provides visibility and post-hoc review only. Also fixes a latent
  multi-schedule reset gap: a key or external-scope change on an integration
  now resets every synced sibling schedule's watermark (previously only the
  provider-named schedule reset, so a workspace/org change could leave a
  sibling feed silently skipping the new scope's history).
- c44a461: Extend spend-gate enforcement to Codex and Cursor at parity with Claude. Over-budget actors are now denied on the legacy provider endpoints (`hooks.codex`: PreToolUse, PermissionRequest, UserPromptSubmit; `hooks.cursor`: preToolUse, beforeMCPExecution, beforeSubmitPrompt) and on the unified `hooks.ingest` path for the codex and cursor adapters (case-insensitive match) — previously the ingest spend gate was Claude-only even though risk scanning already ran adapter-agnostically there. Cursor MCP calls are spend-gated exactly once (at beforeMCPExecution, mirroring the risk-scan dedup), tool-call spend denies mint a durable block page whose link rides the deny reason, idempotent redeliveries keep the deny without minting duplicate block rows, and the block page headline falls back to spend-rule framing instead of rendering an empty policy name. The gate keeps running before any risk-policy evaluation and failing open on infrastructure errors; opencode still passes through pending a product decision on its enforcement surface.
- 21f99b0: Add `GET /v1/install/device-agent-macos.pkg`, a stable redirect to the current signed macOS device-agent installer. Resolves the current version from the public device-agent releases manifest server-side and 302s to the versioned pkg, so docs and IT-admin instructions can link to one URL instead of hardcoding a version that goes stale every release.
- 54755b5: Add organization-level device-agent remote configuration to the existing agent
  policy response, with admin management endpoints, versioning, validation, and
  audit logging.
- 28150a9: Add authenticated OTLP trace ingestion for LiteLLM telemetry.
- 13301b5: Add a self-serve path into the shared read-only demo organization. A new `auth.enterDemo` endpoint switches any authenticated session into the demo org (no membership required); request auth, grant resolution, and member/role listings gain demo carve-outs; the demo org always enforces a fixed read-only scope set with a verb-based write guard as backstop. The dashboard gains an `/explore-demo` entry route, an "explore a live demo org" link on the book-a-demo gate, and a demo banner whose exit switches back to the user's own organization without logging out.
- 07b95b5: Expose health and attribution diagnostics for provisioned LiteLLM integrations.
- f926dc1: Add project-scoped LiteLLM integration provisioning, key rotation, revocation, and lifecycle metadata APIs.
- 544c23a: Accept opt-in LiteLLM OTLP operational metrics without adding them to usage billing or sessions.
- 9081d00: Add Microsoft Teams as an assistant trigger source. Bot Framework activities (messages, reactions, membership and installation updates) posted to a trigger webhook are verified against Microsoft's signing keys and dispatched to assistants with the same filtering (event type allowlist + CEL) as other webhook triggers.
- 1d0aafd: Add an OpenRouter platform key lockdown. A locked-down key fails at key resolution with a distinct `inference_disabled` error rather than an upstream rejection, and a limit refresh reinstates it.
- 909b466: The External Services page is now organization-scoped: org admins register how Gram authenticates into their own cloud account, behind a new `customer_managed_encryption_keys` entitlement enforced on both `externalCredentials` and `externalKeys`. The platform-admin UI is removed, though its endpoints remain for HTTP-only management. Two new methods support verification: `externalCredentials.verifyGcpIam` probes that Gram can actually impersonate the named service account, and `externalCredentials.getGcpSetupInfo` reports the Gram service account a customer must grant `roles/iam.serviceAccountTokenCreator` to.
- f95d50f: Platform admins can now curate the shared remote identity provider catalog from the dashboard, under a new Platform Admin section in the sidebar: list, create, edit, refresh discoverable metadata, and delete the providers that every organization inherits. The listing reports platform-owned and tenant-owned client counts separately, so a delete that will be refused says up front which blockers the admin can clear and which belong to an organization. `adminRemoteSessions.listGlobalIssuers` and `adminRemoteSessions.getGlobalIssuer` now return both counts alongside the issuer. Organizations can register a client against an inherited platform provider straight from their own provider list.
- 869a89b: Substitute the OAuth callback URL into the setup guide content that `mcpRegistries.getSetupDocs` returns. Published guides ship with a `{{ gram.oauth.callback_url }}` template key wherever the reader has to register a redirect URI on an upstream provider's OAuth app. The endpoint now replaces that key with this deployment's remote-login callback URL, so `external_markdown` and `speakeasy_markdown` carry a value the reader can paste directly.
- 546c449: Add a `/sign-up` page that collects the company name before handing off to the
  identity provider. `auth.login` takes an optional `org_name` param; when set, the
  server validates it and stashes a signup intent against the login nonce, then
  creates the organization during the auth callback once the identity provider has
  answered. The name never travels through a redirect param or the address bar, and
  a failed signup returns to `/sign-up` rather than `/register`. Signup attempts and
  the resulting org creation are captured as `onboarding_event` / `new_org_created`
  with `created_via: "signup"` so the funnel can be measured end to end.

### Patch Changes

- 02da0b1: Apply shadow-MCP policy to Codex's built-in MCP resource tools. Codex reaches
  MCP servers through three meta-tools — `list_mcp_resources`,
  `list_mcp_resource_templates` and `read_mcp_resource` — that carry no `mcp__`
  prefix and name their target in `tool_input.server`. The unified ingest
  endpoint decides whether a call is an MCP call from resolved MCP data or an
  MCP-shaped tool name, and neither recognizes these, so they were classified as
  ordinary tool calls: the risk scan ran but the shadow-MCP policy never did. A
  `block_all` policy therefore did not stop a Codex session from reading any MCP
  server's resources, while the legacy Codex endpoint denied the same call.

  The gate now recognizes them for the codex adapter, and the named server is
  resolved against the session's MCP inventory so a Gram-hosted target is still
  allowed and a denied one is named. A meta-tool whose server cannot be resolved
  is denied rather than allowed — an unproven target is not an absent one.
  Sessions now cache their MCP inventory on the ingest path under the same key
  and TTL the legacy per-provider endpoints use.

  Rolled out on client capability rather than deploy order: releases before this
  one report no adapter version and no MCP inventory, so enforcing on them would
  deny every meta-tool call — including reads of Gram-hosted servers that work
  today. Those clients keep their current behavior and are counted in the logs
  until they upgrade.

  A capable client that reports no inventory is denied. That can mean no MCP
  servers are configured, but collection is best-effort and also comes back empty
  when the codex binary cannot be located, `codex mcp list` fails, or the
  session's inventory never reached the cache — in which case a meta-tool call is
  denied even though servers are configured. That is the intended fail-closed
  posture rather than an accident: the guard cannot clear a target it cannot see.

- 5fb7ccb: Classify Codex OTEL rows as provider OTel telemetry, matching Claude's. The
  canonical event URN had cases for `claude-code:otel:logs` but none for
  `codex:otel:logs` or `codex:otel:metrics`, so Codex's provider-native stream
  fell through to the agent-hook default and was typed
  `urn:telemetry:agent_hook:log:unknown` — with no event name, since those rows
  carry a producer `event.name` rather than a Gram hook event. Any filter that
  selects provider-OTel rows by URN prefix therefore excluded Codex while
  including the equivalent Claude traffic. Codex OTEL logs now type on their
  producer event name (`codex.sse_event`, ...) and metric points on their
  metric name.
- 5fb7ccb: Route Codex OTEL telemetry from every client mode to the Codex stream, not
  just the interactive CLI. Codex reports a different OTEL `service.name` per
  mode and does not use one separator convention — `codex_exec` for headless
  `codex exec` (what CI and scripted runs use), `codex_tui`, `codex_mcp`, and
  `codex-app-server` for Codex mode in the unified ChatGPT desktop app — but
  the ingest matched only `codex_cli_rs`. Those payloads were not dropped: they fell through to the
  Claude path and were persisted as `claude-code:otel:logs` rows carrying
  Claude's hook source and account attribution, so Codex traffic silently
  inflated Claude surfaces while never being metered as Codex usage. The
  ingest now matches the whole Codex service-name family, both separators
  included.

  Routing is also now per OTEL resource rather than per payload: a collector
  that fans several clients into one export previously had the whole batch
  routed by whichever client matched first, mislabeling the other client's
  records.

- e062cd3: Probe the unified ChatGPT desktop app when installing the Codex plugin
  (DNO-737). OpenAI merged the standalone Codex app into the ChatGPT desktop
  app, which ships the codex CLI at
  `/Applications/ChatGPT.app/Contents/Resources/codex`; the install script only
  probed the legacy `/Applications/Codex.app` path, so on any machine with just
  the post-merge app it failed to find the binary and degraded to printing
  manual instructions. The unified bundle is now probed first, with the legacy
  path kept for pre-merge installs.
- a3735b7: Stop rejecting current Codex clients at the Figma MCP allowlist (DNO-765).
  Codex renamed its MCP client User-Agent — 0.144 sent `codex_cli_rs/…`, the
  0.146 unified-app build sends `codex-mcp-client/…` — and the allowlist only
  carried the old token, so every Codex → Figma MCP call proxied through Gram
  was rejected as an unapproved client. Both tokens are now listed so neither
  older deployed clients nor current ones are blocked.
- 5b97690: Serve the hooks@0.3.13 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 82a0689: Stop reading an unreadable MCP inventory as proof a session has no MCP servers.

  The Codex meta-tool shadow-MCP guard denies a call it cannot clear against the
  session's inventory, so an empty inventory decides whether legitimate traffic is
  blocked. But "the agent has no MCP servers configured" and "we could not read
  the list" both arrive as zero entries, and only the sender can tell them apart —
  collection is best-effort and comes back empty when the agent binary cannot be
  located or the probe fails. Hook events now carry `mcp_inventory_collected`, and
  the guard enforces only on a list that was actually read. Senders predating the
  field omit it and keep their current behavior until they upgrade.

- 0ea5ffd: Classify idle-timeout terminations of proxied MCP SSE streams correctly. The standalone GET listen stream ending on the proxy's 60s idle bound is now a clean close (200, no error log) instead of a 500 "unexpected error" — clients reconnect per spec, so quiet upstreams no longer produce one spurious 5xx per minute per connected client. A POST response stream going idle mid-reply now returns a 502 gateway error naming the idle bound instead of a bare context cancellation. Access logs also no longer relabel an already-committed response's status when a late error-path WriteHeader fires.
- 4491521: Scope the shared LLM judge rate limiter to the OpenRouter key a call spends: platform-key calls share one bucket per model (matching OpenRouter's account-wide shared-capacity limits), while BYOK calls bucket per customer key. This stops chat analysis and risk judges from exhausting OpenRouter's per-model capacity and failing with 429s.
- 0eed8b8: Accept dedicated MCP inventory events and cache explicit empty snapshots.
- 817174d: Make RBAC always on, provision built-in roles and grants for new organizations,
  and assign the first organization user the Admin role.
- 81ba8cf: Search agent sessions by resolved member and AI account email addresses.
- 68f1afa: Internal changes to risk finding reveal.
- 9c784b9: Keep an enforcement block even when its optional links cannot be resolved. The
  block URL is handed to the agent before the row is written, so a rejected
  insert leaves the user opening a page that does not exist. Enforcement runs
  before the hook's chat and finding rows are persisted, so a block early in a
  session races its own chat row and the foreign key rejects — silently, since
  the insert is detached and only logged. The write now drops whichever link the
  database names and retries, so the block always lands and only its enrichment
  is lost. Applies to every provider: all block paths share this writer.
- a2da454: Fix a live tool-listing probe for unproxied MCP servers taking up to a minute or more against an unreachable vendor server instead of the intended ~10 second bound. Two independent retry layers (HTTP-transport retries and the MCP SDK's own reconnect retries) compounded on top of each other, and the SDK's own cleanup after a context deadline could itself run well past that deadline. The probe now disables both retry layers for this one-shot check and time-boxes the response to the caller independently of how long the SDK's internal cleanup takes.
- c61c3f2: Fix a credential leak in published plugin configs: an unproxied MCP server (one whose URL points directly at a vendor, never through the platform's own gateway) could have the org's API key attached as a static Authorization header, sending it straight to the third-party vendor's server instead of the platform. Unproxied servers now carry no Gram-managed credential in any generated client config (Claude, Cursor, Codex, OpenCode), and no longer trigger an unnecessary API-key prompt during install.
- ba561ad: Webhooks are now available to every organization, marked Beta. The Webhooks page
  no longer shows a preview gate, and delivery is controlled solely by the
  organization's own webhooks toggle.

## 1.4.0

### Minor Changes

- ca05169: Add an authenticated LiteLLM Generic Guardrail endpoint that enforces prompt policies before model calls and captures blocked prompts.
- 7f4e1b8: Capture LiteLLM model responses with consistent per-call session and user attribution for asynchronous risk analysis.
- 73b9590: Requests and approvals now understand allow-all shadow MCP policies. Approving a bypass request (from the approvals page or the inventory review flow) on an allow_all policy revokes the server URL's risk_policy:block grant — a project-wide unblock with no principal-scoped bypass grants. Revoking restores the block grant; denying leaves it untouched. The request status change is audited like every other bypass-request decision. The approval UIs skip the audience/policy pickers for these requests and explain that approval unblocks the server for everyone in the project.

### Patch Changes

- 798db6b: The project assistant can now distribute the skills it creates. `platform_distribute_skill` and `platform_undistribute_skill` attach a skill to a plugin or assistant and revoke it again, and `platform_list_plugins` resolves a plugin by name to the ID they take. All three reuse the same permissions, feature gating, and audit logging as the dashboard.
- bd3aac6: Shadow MCP inventory and status surfaces are now disposition-aware. Under an allow-all policy the inventory reports servers as allowed by default and blocked only when a block rule lists them, the policy status banner explains the allow-by-default posture, and the primary per-server action flips from managing allow rules to Block Server / Unblock Server — which add and remove the policy's risk_policy:block grants through dedicated inventory endpoints.

## 1.3.0

### Minor Changes

- 18bc769: Enforce allow-all shadow MCP policies in the hook path. Under an allow_all policy every non-Gram-hosted MCP server is permitted unless a risk_policy:block grant names its URL; bypass grants and the fail-closed inventory checks remain block_all concepts and are skipped. Projects are now limited to one enabled shadow MCP blocking policy so dispositions can never conflict at enforcement time.
- becc03b: Add `shadow_mcp_blocked_urls` to risk policy create/update payloads. Allow-all shadow MCP policies carry a canonical blocked-URL list stored as `risk_policy:block` RBAC grants held by the all-users principal — the mirror of `shadow_mcp_allowed_urls`, which reconciles into `risk_policy:bypass` grants on block-all policies. The two lists are disposition-exclusive: blocked URLs are only valid on allow_all policies and allowed URLs only on block_all policies. Blocked URLs may name servers not yet observed in the project inventory (proactive blocking).

### Patch Changes

- 679d489: Let the project's managed assistant act on risk findings, not just read them.
  Adds `platform_list_risk_exclusions` and `platform_create_risk_exclusion` for
  suppressing a whole class of findings, plus
  `platform_mark_risk_false_positive` and
  `platform_unmark_risk_false_positive` for dismissing (and restoring)
  specific findings. The writes go through the same risk service methods the
  dashboard uses, so they stay gated on org admin and audited against the
  invoking user. Exact and regex match values are fingerprinted before they reach
  the model, so `platform_create_risk_exclusion` reuses an equivalent existing
  exclusion rather than duplicating one the model had no way to recognise.

  Also keeps the assistant's context from ballooning while it triages: the
  agent-facing findings listing now defaults to 25 results and caps at 50
  (a 200-row page was tens of thousands of tokens that stayed in context for the
  rest of the turn), and the new `platform_get_risk_rule_breakdown` answers
  "which rules fire most" in one small call instead of many large pages.

- 6ca548f: Add the `chatgpt` and `chatgpt-work` sources to the product-surface taxonomy now that ChatGPT/Work compliance usage is admitted to the summaries. The compliance importer now routes Work rows to the `chatgpt-work` hook source (ChatGPT and unknown surfaces stay `chatgpt`) so the per-product split survives summarization — hook_source is a summary GROUP BY dimension while the raw `codex.compliance.product` attribute is not, and summaries outlive the raw-row TTL. Also: a `chatgpt` chat source alias, ChatGPT/ChatGPT Work labels and the OpenAI mark in the dashboard label/icon maps and onboarding live-tail, broadened "OpenAI Compliance Logs" settings copy, and local seed fixtures emitting compliance-shaped `chatgpt:usage:metrics` rows for both products.
- f8ff561: Codex-product compliance COSTS rows (`codex:usage:metrics`) now meter cost only. Their token counts previously rode on `gen_ai.usage.*` keys, which the ClickHouse agent-usage predicates sum on top of the Codex OTEL stream — the token source of truth — double counting token metering for orgs running both feeds. The raw counts are preserved under new `codex.compliance.*_tokens` attributes (summed by nothing) because the compliance feed also covers surfaces OTEL never sees (cloud-delegated tasks, GitHub code review); a future surface-partitioned metering pass can promote them. Parked non-Codex rows (`chatgpt:usage:metrics`) keep their `gen_ai.usage.*` token counts since the compliance feed is ChatGPT/Work's only usage source.
- 62fce4c: Emit OpenTelemetry metrics for the device-integration sync pipeline: `gram.device_integration.sync.outcome` (sync runs by provider and outcome) and `gram.device_integration.sync.auto_pause` (schedules auto-paused after a streak of credential rejections). These back the sync-failure-rate and auto-pause monitors for the MDM integrations rollout.
- 11b3586: Fix OAuth token exchanges failing with invalid_client against providers that strictly decode HTTP Basic credentials (e.g. Snowflake): client id and secret are now form-urlencoded before being placed in the Authorization header, per RFC 6749 §2.3.1.
- d4d8de2: The project assistant can now create project skills from complete `SKILL.md` content. The new `platform_create_skill` tool uses the same validation, versioning, permissions, feature gating, and audit logging as manual skill creation.
- 9161dc7: Internal data changes to the risk findings backfill tooling.
- af439f5: Internal schema changes to the risk findings store.
- 1dbad64: Internal data changes to risk finding ingestion.
- ae3979c: Admit `chatgpt:usage` rows (ChatGPT/Work usage+spend from the OpenAI compliance COSTS import, previously retained but unread) into the agent-usage predicates of `attribute_metrics_summaries_mv` and `chat_session_summaries_mv`, via atomic MODIFY QUERY migrations. ChatGPT tokens now count toward tokens-under-management and appear in usage/cost analytics going forward, matching how Claude Chat (Anthropic Admin Analytics) and Cursor (Admin API) polled usage already bill. Applies to new rows only — previously parked rows are retained but not backfilled into the summaries. Also updates the stale MV comments that claimed no new `codex:usage` rows are written (the compliance import writes them, cost-only since the token double-count fix).
- 3e1ad9e: Exclude unattributed authz challenges from the challenge buckets endpoint so the Challenges page pagination and totals match what is rendered
- b131cea: Project assistant tool calls now render Claude-style: the assistant precedes each tool batch with a terse activity phrase ("Investigating failures in the last 30 days") which becomes the heading of a single collapsed tool group. Consecutive batches merge into one group whose heading advances (with shimmer) as the investigation progresses, groups never auto-expand, and the global thinking loader hides while a tool group is streaming. The dashboard output-channel guidance instructs the model to emit the phrase before every tool call.

## 1.2.0

### Minor Changes

- c0395b5: Selectively extract high-value, reusable business memories from completed chats, omit semantic duplicates, and add an organization-admin corpus browser with semantic search, source-transcript navigation, and a complete content-scope tree with distinct-memory counts.
- eed5e6a: Add a weekly usage summary email for customer billing contacts. Every Monday a Temporal sweep emails each organization's billing alert contact their tokens-under-management total for the active billing cycle, with a percent-change badge against the same elapsed point of the previous cycle. The TUM token components are now defined once in a `billing.TumComponents` registry that the ClickHouse billing measure and the email's total both derive from, so changes to the TUM definition propagate to billing and reporting in lockstep. Organizations with no usage in either compared window are skipped, and sends are deduplicated per organization and run date.
- e9dc39b: Add `mcpRegistries.getSetupDocs`, which returns the published setup documentation for an upstream MCP server from the `github.com/speakeasy-api/mcp-setup-docs/go` catalog. A guide can be located by the upstream server's endpoint URL, by its registry specifier as returned by `listCatalog`, or by both at once. Matches from the two lookup keys are deduplicated by guide slug and returned in descending specificity, and each guide reports how it matched and which documented endpoint the lookup selected. Servers with no published guide return an empty list rather than an error.

### Patch Changes

- 59a371a: Saving an OpenAI app-submission verification token now reconciles the custom domain's ingress. Domains provisioned before the challenge feature shipped were missing the `/.well-known/openai-apps-challenge` route, so the token endpoint returned a 404 until an unrelated setting change rebuilt the ingress; setting or clearing the token now triggers that rebuild directly.
- 1359212: Serve the hooks@0.3.12 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 9d0f259: The project assistant can now read the AI control plane product documentation. Two new managed-assistant tools, `platform_list_docs` and `platform_get_doc`, expose the ~110 pages under speakeasy.com/docs/ai-control-plane: the first returns the page index (built from the docs sitemap and cached hourly), the second returns one page's markdown along with its public permalink to cite. `platform_get_doc` only serves paths present in the index, so it reads documentation rather than acting as a general-purpose fetcher.
- 92d743b: Serve the project-wide Risk Events listing from ClickHouse behind the new
  `risk-list-from-clickhouse` per-org flag, keeping the same ordering, filters
  and pagination behavior as before. Also fixes a pagination bug where the first
  result after a page boundary was skipped.

## 1.1.0

### Minor Changes

- 9373aea: Support OAuth Client ID Metadata Documents (CIMD) on the Gram Session OAuth authorization server, gated per organization behind the `gram-user-session-cimd` feature flag. MCP clients that identify themselves with a URL-shaped `client_id`, such as Claude Code and VS Code, can now complete the OAuth flow without Dynamic Client Registration, including loopback redirects on any port.
- 3b66258: Custom domains can now route their root URL to a default MCP server. Pick one of the domain's MCP endpoints as the default and `https://your-domain.com/` serves that server directly — MCP clients connect at the root and browsers see the installation page — while renaming the endpoint's slug updates the routing automatically. Custom domains can also serve an OpenAI app-submission verification token at `/.well-known/openai-apps-challenge`, so ChatGPT app reviews can verify domain ownership without any changes on your site. Both settings live on the custom domain page; the default server can also be set from an MCP server's own settings.

### Patch Changes

- debaf8e: Shadow MCP inventory server names now resolve reliably after renames. Name updates written in quick succession could previously tie on their stored version and intermittently revert to an older observed name; versions are now stored at full nanosecond precision and each update is guaranteed to supersede the state it was based on.
- 80b855f: Stop enumerating supported coding agents (Cursor, Claude Code, Codex, …) in Shadow MCP detector copy and other user-facing product strings. Prefer generic wording so new agents like opencode do not require list updates.

## 1.0.0

### Major Changes

- 228f828: feat: evidence records carry per-device attestation strength

  Pushed Drata/Vanta coverage records replace assignedUserAgentActive /
  assignedUserAgentLastSeenAt with agentActive, agentAttestation, and
  agentLastSeenAt. agentAttestation is "device" when the record is backed by
  that machine's own agent heartbeat (matched on hardware serial) and "user"
  when only its assigned user's, so a single push can carry both strengths
  truthfully. Breaking for the customer-declared Drata/Vanta record schemas.

### Minor Changes

- 2822d51: `remoteSessionIssuers.get` can now look an identity provider up by its upstream issuer URL, returning the one the project would use (preferring project over organization over platform) or 404 when nothing describes that URL yet. The dashboard's automatic setup flows use it to decide whether to reuse an existing provider instead of scanning the provider list in the browser, which also lets them reuse platform-catalog providers for the first time.
- b5f47cb: Auto-provision the Drata Custom Connection on connect. When an evidence-sink provider implements the new optional `Provisioner` capability, the connect flow creates its vendor-side object and stores the resulting ids, so the customer no longer hand-crafts it against the vendor API. Drata implements it: it find-or-creates the dedicated Custom Connection with the exact record schema and `required` list (omitting `agentLastSeenAt` so never-seen-agent records are never rejected), keyed on a deterministic name so a re-save reuses the connection instead of duplicating it. A new optional `workspace_id` field defaults to 1, and `connection_id` becomes optional — filled in automatically.
- 5cfbb83: Expose MCP Client Metadata to Gram Functions tool calls
- 5bf2d45: Select project skills as additional context for an individual Project Assistant turn.

### Patch Changes

- d5e1ea6: Fix three Drata evidence-push defects found running against the live API. The stranded-session sweep failed to decode the session listing (Drata returns numeric session ids inside a data/pagination envelope; the sweep decoded them as strings and misreported the failure via a bare-array fallback) — session ids now tolerate numbers or strings, a null/absent data field counts as an empty sweep, and the envelope's real decode error surfaces. An empty fleet now clears evidence by deleting records directly, because Drata refuses to complete a session with no records. Per-record schema-validation rejections hidden inside 2xx upload responses now fail the push instead of silently publishing a partial fleet.
- 1d888d5: Add `message_created_at` and `assistant_id` columns to the ClickHouse
  `risk_findings` table and stamp them at ingest from the chat-message
  attribution lookup. `message_created_at` (defaulting to scan time for
  pre-existing rows) will let the Risk Events listing sort and paginate by
  event time from ClickHouse; `assistant_id` will power the assistant filter
  without a cross-store join.
- eca5c54: Fix three Vanta evidence-sink defects against the real CustomResource API, all verified live. Every pushed record now carries the required top-level `externalUrl` base field (an omission was rejected with 400). `agent_last_seen_at` is always sent — an empty string when no agent has ever reported, rather than omitted — because Vanta's console cannot author an optional-property schema, so a device-declared record schema marks every property required and an omitted field fails at sync. And the response check now matches Vanta's actual full-state PUT contract — 200 `{"success": true}` on a valid set, 4xx on any schema violation — instead of requiring an `accepted`/`rejected` accounting object the API never returns, which was failing every push.

## 0.95.0

### Minor Changes

- b6d3a27: Add skill feedback metrics, grouped review evidence, and manually triggered suggestion analysis.
- 703756b: Add `fetchMetadata` and `refreshMetadata` across all three remote identity provider tiers. `fetchMetadata` is keyed by issuer URL and persists nothing, as the pre-create step; `refreshMetadata` is keyed by issuer id and re-reads an existing provider's RFC 8414 document, persisting only discovered values (endpoints, the `*_supported` arrays, `client_id_metadata_document_supported`, and the documentation URLs) while leaving Gram's own behavior and display fields untouched. A "Refresh Discoverable Metadata" action is available from the Remote Identity Providers listing.
- 4bf8450: Let tenants inherit and attach clients to platform (global) remote identity providers while the issuers themselves stay read-only, and keep tenant clients on a platform issuer fully manageable through the organization-admin surface. The dashboard renders the new `Platform` tier and resolves issuers by `project > organization > platform` precedence.
- 725bfaa: Skill edit suggestions now support batch apply: select individual proposed changes and apply them together as a single new version. The batch controls moved from the per-change comment box to a control bar above the diff.
- 4225015: Custom domains that stay unhealthy for over a week (7+ consecutive failed daily checks) are now automatically disabled: their routing and TLS certificate are removed, and the dashboard explains what went wrong and walks admins through fixing the issue and reverifying the domain. Gram-side check failures never count toward disabling.
- b89c5ae: Custom-domain health checks go live: daily check results are now persisted and shown in organization settings, and organization admins receive an email the first time a domain turns unhealthy. This removes the observation-only dry-run mode used to validate detection accuracy in production.
- 6f24919: Add Temporal scheduling for device integrations: a five-minute coordinator workflow fans out one child workflow per due sync (workflow-id deduped per org and sync), and a sync runner executes inventory pulls and evidence pushes. Inventory syncs upsert the MDM-reported fleet — resolving assigned emails to org members — and mark absent devices missing only in the transaction that records a fully completed snapshot, so a partial pull can never report unvisited devices as missing. Evidence pushes build the org's coverage snapshot and skip delivery when its digest matches the last successful push. Failures back off exponentially (capped at the schedule interval) and repeated credential rejections auto-pause the schedule; successes clear failure state by contract so recovered schedules render as healthy. Workflow and activity payloads carry sync ids only — credentials are decrypted inside the running activity and never enter Temporal history.
- d3ad7d3: Add the device integrations framework: a capability-based provider registry (`InventorySource` for MDM fleet pulls, `EvidenceSink` for compliance evidence pushes) and a new `deviceIntegrations` management service. Organizations can connect a provider with secret credentials stored as an encrypted write-only document and non-secret settings kept readable, validated against the provider's declared field spec; credential rotation updates the config in place so synced device inventory is never orphaned. The service exposes provider discovery (credential specs drive dashboard form rendering), config CRUD with audit logging, a bounded test-connection probe through the SSRF-hardened guardian client, per-schedule state with distinct user-disable and system-auto-pause semantics, and agent-coverage reads: a bucketed summary (active / stale / no agent / no email / unresolved / missing, plus unmanaged agent users) and a paginated device listing, both computed as read-time joins between MDM inventory and the per-user agent heartbeat.

  Settings updates merge per key with the stored document (omitted keys keep their values), credential rotation resets the schedules' sync execution state and pushed-snapshot digest, and audit before-snapshots are read inside the upsert transaction. The dashboard's OTel forwarding section is updated for a generated SDK type rename.

- 3558aa7: Device integrations: enabling a connection (and "Sync now") triggers the
  sync coordinator immediately instead of waiting for its next tick; the
  configure sheet disables the connection test while the draft has unsaved
  changes and explains that tests run against saved credentials; managed
  device and schedule tables get properly spaced empty states; and the Iru
  provider rejects the tenant console URL with an error naming the correct
  API URL.
- e123ec3: feat: accept and store device-agent hardware identity

  agent.getPlugins now accepts optional Gram-Device-Serial and
  Gram-Device-Hostname headers and records a per-device heartbeat alongside the
  existing per-user one. Coverage is unchanged — this only builds the data the
  device-level join will read.

- 866a555: mig: add device_agent_device_syncs for per-device agent heartbeats

  Sibling of device_agent_syncs, keyed on (organization_id, serial_number)
  instead of email, plus the case-insensitive serial indexes both sides of the
  coverage join will need. Schema only — nothing reads or writes the table yet.

- 432d06c: feat: device-level agent coverage behind a rollout flag

  Coverage can now match a device's hardware serial against per-device agent
  heartbeats instead of its assigned-user email, falling back to email when no
  serial match exists. Adds an `agent_other_device` bucket for "the user runs
  the agent, just not on this machine", and an `attestation` field so clients
  word the coverage claim to match the mode. Gated per org by the
  `device-level-coverage` PostHog flag; evidence pushes stay user-level until
  the sink field names change with them.

- 8457c8a: Add the Drata evidence-sink provider to device integrations: pushes
  per-device agent-coverage evidence into a customer's Drata workspace through
  the Custom Connections API, using batched session uploads whose completion
  atomically replaces the previous evidence set. Field names scope the
  attestation to the assigned user (never "device monitored").
- cda58dc: Remove the unused `replayed` field from the `RiskResult` API type. The flag was
  denormalized from the scanned chat message onto every risk listing row but never
  rendered by any consumer; dropping it shrinks the listing queries ahead of
  serving the Risk Events page from ClickHouse.
- efe9101: Add the Microsoft Intune inventory-source provider to device integrations:
  Entra ID client-credentials auth (classifying Entra's 400 invalid_client
  shape as a credential rejection), field-selected managed-device pulls via
  Microsoft Graph with server-driven nextLink pagination (cursor validated to
  stay on the Graph host), and mapping into the normalized managed-device
  shape with emailAddress-then-UPN user attribution.
- 48b13b7: Add the Iru (formerly Kandji) inventory-source provider to device
  integrations: static bearer-token auth against the tenant API URL,
  limit/offset-paginated device pulls mapped into the normalized managed-device
  shape, and a connection test via a single-record page.
- c5ca622: Add the Jamf Pro inventory-source provider to the device integrations framework, plus its dashboard presentation entry (Apple-fleet icon and console setup steps for minting the least-privilege API client). Organizations connect a Jamf Cloud tenant with an instance URL and least-privilege API Client credentials (an API Role with only "Read Computers"); the provider authenticates via the OAuth client-credentials grant with the token cached until expiry, pulls the computer inventory in stably ordered, section-filtered pages, and maps each device's serial, hostname, OS, assigned-user email, and last check-in into the managed-device store — preserving the full vendor record. Credential rejections, including tokens expiring mid-pull, classify as auth errors feeding the scheduler's auto-pause streak, and every API request carries the unique User-Agent header the Jamf Technology Partner Program requires.
- 30cc54d: Ingest opencode observability events natively. The hook ingest pipeline recognizes the `opencode` source (`parseOpencodeHookEvent`), giving opencode events native event-name fidelity instead of a generic fallback, and counts opencode tool calls in the telemetry summaries. Per-turn token/cost usage rows are populated from the OpenCode turn-end usage forwarded by agenthooks v0.4.0.
- df696de: Page the skills table and move its default search, filters, and sorting to the server.
- ce74cd3: Paginate scored skill sessions, collapse their table by default, and link chats to the agent sessions explorer.
- 3f11ea3: Remove the unused Redis-backed Shadow MCP access-rule and approval-request API in favor of risk policy bypass grants.
- 86d4d18: Add a `shadow_mcp_disposition` field to risk policies. Shadow MCP blocking policies now carry a default disposition — `block_all` (the existing behavior, and the default) or `allow_all` — chosen at creation time. The disposition is immutable after create: switching posture requires deleting and recreating the policy.
- d60dcf8: Review suggested skill edits one change at a time. A suggestion now proposes separate changes, each carrying its own summary and citing only the agent reports behind that change, so unrelated evidence no longer appears next to an edit. Applying a single change records a new version carrying only it and leaves the rest of the suggestion open against that version. Changes are stored as diffs, so they survive unrelated edits to the skill and are retired individually when they no longer apply.
- c49af44: Add management APIs to list, approve, dismiss, and bulk approve skill edit suggestions.
- 3f61966: Add the Vanta evidence-sink provider to device integrations: OAuth
  client-credentials auth with a per-run token cache (Vanta allows one active
  token per application), and per-device agent-coverage evidence pushed as a
  full-state Custom Resource sync whose property names scope the attestation
  to the assigned user. Rejected records fail the push loudly, since
  full-state semantics would otherwise read them as departed devices.

### Patch Changes

- 8746659: Stop remote-session MCP requests from looping on a dead upstream refresh token. When an upstream token endpoint returns a definitive RFC 6749 `invalid_grant`, the stored session is now soft-deleted (compare-and-swapped on `updated_at` so a concurrent refresh or re-link is never clobbered) instead of being retried on every request. The next request establishes a fresh upstream session rather than replaying the dead grant.
- d20126d: Stop asking MCP users to reconnect when several of their requests refresh an upstream token at the same time. Concurrent resolves for one subject all presented the same stored refresh token, so a provider that rotates single-use tokens honoured the first and rejected the rest, and every rejected caller was told to reconnect a session the winner had already repaired. Refresh is now single-flighted per (subject, remote session client) with a short Redis lock — losers wait for the winner's write and adopt its token instead of calling the provider — and the write itself is a compare-and-swap on `updated_at`, so a losing writer can no longer persist a refresh token the provider has already consumed.
- 411844e: Plugin-scoped skill activations now record under the skill's canonical name, so the same skill attributes consistently across plugins instead of being rejected as invalid.
- 7734a63: Chart skill activations by version across the rolling 30-day window.
- 84e7f4f: Device integration syncs now record database rejections of vendor-supplied
  row content (for example a device record whose name carries a Unicode NUL
  escape that jsonb refuses) as visible, backed-off schedule failures instead
  of retrying them as infrastructure errors, and URL-kind integration settings
  are syntax-checked at save time.
- 3f61966: fix: cancel stranded Drata sessions before pushing coverage evidence

  Drata permits only one IN_PROGRESS upload session per custom-connection
  resource, so a push that died mid-upload left a session that blocked every
  later push. Each push now sweeps and cancels any stranded session before
  opening its own.

- 8c68e21: Add support for signing with GCP Cloud KMS keys, so a signing key's private half never leaves the key management service holding it. Groundwork only: no API or dashboard surface uses it yet.
- 83ed7b1: Serve the hooks@0.3.7 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 77d707b: Serve the hooks@0.3.9 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 189bf8e: Explain that MCP connection access was restricted by the `mcp:connect` permission and link users to their organization's authorization challenges grant flow.
- 9e3c281: Capture Claude Code prompt attachments from local transcripts and submit them on hook ingest. The server stores each attachment as a scannable `prompt_attachment` chat message with first-class prompt linkage and display-path metadata.
- 8eafabf: Tunneled MCP servers can now be published with public visibility, letting anyone call them anonymously with no login. Turn on **Public Access** for a tunnel source, then set an MCP server fronting it to Public. Public tunneled servers expose every tool to the open internet, so a high-friction confirmation guards the toggle and the MCP server visibility control stays locked to Private until the source opts in.
- dbd31a9: Honor URL-, stdio-, and whole-policy bypass grants during offline Shadow MCP scans, preventing approved servers from generating recurring findings.
- 8880982: Polish trial-facing setup and administration surfaces: use current Speakeasy
  branding on public install pages, return an empty custom-domain list without a
  404, remove invalid DOM and SVG attributes, explain unavailable collection
  installs, and focus observability setup on supported integrations.

## 0.94.0

### Minor Changes

- f1d60da: Add a platform-admin surface for the chat analysis pipeline's per-organization settings. A new `adminChatAnalysis` management service (`getSettings` / `upsertWorkUnitsSettings`, session-only, gated on the platform-admin flag) reads and writes the organization's `chat_analysis_settings` row for the work-units judge, taking the same organization advisory lock the reservation transaction holds and recording before/after audit snapshots under the new `chat_analysis_settings` subject. The developer toolkit's Features tab gains a matching "Work Units Chat Analysis" section: an org-wide enable/disable control plus the daily evaluation cap, with a suggested cap prefilled when enabling an organization that never had one. A third method, `triggerAnalysis`, wakes the chat analysis coordinator of every project in the organization on demand — surfaced as a "Run now" button in the same section — so an admin can start a pass immediately instead of waiting for a chat write or the periodic sweep.
- 861e650: Add on-demand LLM session summaries (`chat.summarize`) and pin controls on Agent Sessions: persisted summaries in the session side panel, pin/unpin on list rows and the detail sheet, and a Pinned filter.
- e1b188a: `chat.load` now accepts a producer-scoped API key (`Gram-Key`) in addition to a dashboard session and a chat-session token, so backend integrations can pull chat transcripts programmatically without a browser session. Only a **direct** producer API key is treated as a first-party project credential: like the dashboard session (and the way RBAC already exempts API keys via `ShouldEnforce`), it can load any chat in its project, including chats owned by an external user. External-user callers and chat-session tokens stay owner-matched even when the token carries the minting key's `APIKeyID`, and the project/org boundary still applies. The dashboard's producer key-scope description now notes it can export chat transcripts, and the endpoint is added to the public SDK/docs allowlist so its API-key auth is captured in the published API docs.
- ffae6fa: Add daily custom-domain routing and TLS certificate health checks in an observation-only first release: checks log their findings, including the admin notifications a future release will send, without persisting health state or emailing anyone yet. The dashboard groundwork for health warnings and a manual recheck ships alongside but stays dormant until observation ends.
- cb9189c: Add Claude Opus 5 (`anthropic/claude-opus-5`) to the supported model catalog and make it the default for in-app chat and newly created assistants. Specialized judge, embedding, and other purpose-specific model selections remain unchanged.
- 35fad1f: Add the schema foundation for device integrations — the framework that connects an organization to external device-management and compliance vendors. Three new tables: `device_integration_configs` (the audited, per-org, per-provider integration identity, with secret credentials as an encrypted write-only JSON blob and non-secret settings in readable jsonb), `device_integration_syncs` (scheduler state per config and schedule, modeled on `ai_integration_syncs` including the separate auto-paused vs user-disabled markers, plus a pushed-snapshot digest so evidence sinks can skip no-op pushes), and `mdm_devices` (the MDM-reported hardware inventory, keyed by config with both the raw MDM-reported user email and a resolved `users.id`, and a `missing_since` lifecycle instead of deletes). Also adds a case-insensitive `(organization_id, LOWER(email))` index to `device_agent_syncs`, the agent-heartbeat side of the upcoming coverage join.
- 03b0c2e: Add platform-admin management of Gram's own platform-level external credentials (starting with the ambient GCP identity) via a new `adminExternalCredentials` API (create, read, update, delete) and an "External Services" section in the organization settings with a creation sheet and a per-credential detail page. Includes a live "who am I" Verify probe backed by a reusable `gcpauth` identity resolver.
- 084cc71: Add Budgets v1: org-scoped per-person budget rules with CEL actor targeting over directory-synced attributes. A periodic Temporal evaluator sums each matched actor's LLM spend from ClickHouse against the rule's per-person limit for UTC calendar windows, records warning/breach events, and publishes circuit state to Redis. Rules with action=block deny the blocked user's Claude Code traffic (UserPromptSubmit and PreToolUse, before risk-policy scans) until the window resets. Rules are append-only version snapshots: editing archives the current version row and creates a successor (version + 1), and rules are archived — never deleted — so historical events always resolve to the exact config that fired them. In the dashboard, Budgets renders as a tab on the Costs page wired to the new `spendrules` management API (rule create/edit/archive, live actor preview, overview cards, events tab); the tab only appears when the `gram-budgets-page` PostHog flag is enabled, so the surface can be released to select users.

### Patch Changes

- 6801c36: Make Codex MCP tool calls joinable to their recorded provenance (DNO-604). Codex hook payloads carry no per-call tool-call id, so the recorded chat tool-call id (previously the tool name) and the telemetry trace id (previously derived from the session id) could never satisfy the shadow-MCP provenance join `trace_id = sha256(tool_call_id)[:16]` — every Codex MCP call fell back to `x-gram-toolset-id` signature validation. Both sides now derive from a shared `sessionID + "|" + toolName` key, which also moves Codex trace grouping from one-trace-per-session to one-trace-per-(session, tool): Tool Logs rows now carry the actual tool name instead of an arbitrary one per session. The canonical ingest path applies the same shared-key fallback for any sender that omits per-call tool ids.
- 995ac90: Enabling an MCP server no longer fails when the project's Default plugin already lists a server under the same display name. The Default-plugin attach now picks the first available display name — the requested one, then a backend-id-suffixed variant — instead of letting the `(plugin_id, display_name)` unique index abort the enclosing transaction, so a same-named toolset attachment or a stale row can't block enablement. Deleting an MCP server also detaches it from its plugins (recording a `plugin:server_remove` audit event per detachment), releasing the display name for a replacement server.
- 32df5c0: MCP servers backed by an external OAuth authorization server now serve RFC 8414 authorization-server metadata whose `issuer` matches the Gram resource URL, so spec-compliant OAuth clients no longer reject the document.
- 52cc585: Serve the hooks@0.3.4 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 8fa329b: Serve the hooks@0.3.5 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- e6d11cd: Remove the unused Kubernetes Gateway API custom-domain provisioner. No environment ever enabled it and no cluster has the Gateway API CRDs installed; custom domains are provisioned exclusively through Ingress. This also unblocks the custom-domain health sweep, which failed while trying to list HTTPRoutes on clusters without the Gateway API.
- 8bfe95d: Dashboard session tokens are now generated from 256 bits of `crypto/rand` entropy (base64url-encoded) instead of a v4 UUID. Session tokens are bearer credentials validated by a bare cache lookup, so they must be unguessable; a UUID carries only 122 bits of entropy in a recognizable, structured format and is not intended for use as a security token. Existing sessions remain valid, this only affects newly issued tokens.
- 3f3e59e: Keep published plugin server names in sync when their MCP server is renamed.
- dd0089e: Remove the `telemetry-logs-pubsub-shadow` PostHog killswitch from the telemetry Pub/Sub shadow dual-write; rows written to `telemetry_logs` are now always mirrored to the `gram-telemetry-v1-log-record` topic. The flag was evaluated locally with a constant distinct ID and no groups, which cannot satisfy a group-targeted release condition — evaluation failed on every batch and the fail-closed gate meant nothing was ever published (while emitting a warn log per batch). The publish path is already best-effort and non-blocking, so the extra killswitch added more failure surface than safety.

## 0.93.0

### Minor Changes

- 5e8e13f: Speed up the Employee Enrollment page (DNO-618). `telemetry.searchUsers` gains a `metrics` level: `full` (default, unchanged) computes the complete set of aggregates, while `basic` projects only user identity, first/last activity, input/output token sums, and the raw user ids the account-enrichment join needs — skipping the per-tool and per-hook-source map aggregations (`sumMapIf`), chat-cardinality (`uniqExactIf`), and cost/cache/avg columns that dominate the per-row ClickHouse work. The enrollment list, which renders only the lean fields (linked accounts come from Postgres), now requests `basic`, so its query no longer builds breakdowns it discards.
- cc076e2: Serve the Employee Enrollment list from the pre-aggregated `attribute_metrics_summaries` view (DNO-618). `telemetry.searchUsers` gains a `source` level: `logs` (default, unchanged) scans raw `telemetry_logs`, while `agent_metrics` reads the pre-aggregated view — canonical observed agent usage (Claude Code, Codex, Cursor, Claude Chat), keyed by email — which is far cheaper (the enrollment query drops from ~seconds to tens of milliseconds on large projects). Identities that never carry an email in the window (which have no token usage) are surfaced separately from raw logs with activity but no token counts, so unknown users stay visible.

  Note the enrollment token numbers change: they now reflect the same canonical agent-usage measure the costs/billing pages use, rather than the previous raw `gen_ai.usage.*` sum that mixed in Gram-hosted completions and duplicate usage-metric rows while missing Claude Code OTEL usage. Only the enrollment list opts in via `source=agent_metrics`; all other `searchUsers` consumers are unchanged.

- d85fa7a: Add tool metadata management methods to the mcpServers service.

  Two batch writes with deliberately different contracts:

  - `setToolMetadataBatch` is authoritative — it upserts every tool in the payload and soft-deletes every stored tool the payload omits.
  - `addToolMetadataBatch` is strictly additive — it inserts the tools in the payload, leaves stored tools absent from the payload untouched, and deletes nothing. A tool that already has a live stored entry fails the whole batch with a 409 rather than being upserted or skipped, so a caller working from a stale view of stored state is told so instead of having the discrepancy silently absorbed. A tool whose only prior entry is soft-deleted is recorded fresh.

  Also adds `listToolMetadata`, `setToolMetadata`, and `deleteToolMetadata`. Mutations require mcp:write, are scoped to the target MCP server, and record one collection-level audit entry per write; reads require mcp:read.

### Patch Changes

- c4f6057: Show actionable permission errors when an organization's access policy blocks an MCP server or tool.

## 0.92.0

### Minor Changes

- c08521f: Expose per-schedule state for AI integrations and rebuild the dashboard page around it. New aiIntegrations.listSchedules, setScheduleEnabled, and retrySchedule endpoints surface each sync schedule's status (pending/success/failed/auto-paused/disabled), last error, and timestamps, backed by a new user-controlled disabled_at pause that is independent of auto-pause. Each schedule also carries a backend-owned product-level stream identifier and kind (e.g. claude.chat.message events, cursor.usage and claude.chat.cost.usd metrics). The AI Integrations dashboard section moves to a dedicated page with one expandable row per provider connection showing its event and metric streams, each with live status, inline errors, retry, an independent pause toggle, and a link to where the imported data lands.
- 3ca88b2: Add organizationRemoteSessionIssuers.migrate API and UI to consolidate two remote identity providers that point at the same upstream authorization server, re-pointing the source's clients onto the target and soft-deleting the source without forcing anyone to re-authenticate
- 797c761: Secret scanning no longer flags an AWS access key id as a leaked secret — it's an identifier, used only to anchor detection of the co-located secret access key. Findings now mask just the secret value, not its surrounding label.
- 372b70b: Secret scanning now flags AWS secret access keys and session tokens, not just the access key id — and masks them while leaving the access key id (an identifier, not a secret) visible.
- 041e7af: feat: add Codex compliance cost polling
- bb9aac8: Enable project assistants in the dashboard to emit Elements chart and generative UI blocks by sharing the canonical widget prompts between the client and server.
- 1b9057a: Add organization-scoped `externalKeys` management API for CRUD of external keys (AWS/GCP KMS) Gram signs with, each backed by an external credential. Per-provider create/update/get/delete plus a generic supertype-only list with an optional provider filter. Gated on `org:read`/`org:admin` and audited under per-provider subjects (`aws_kms_key`, `gcp_kms_key`).
- 628ffbc: Add organization-wide skill efficacy sampling settings endpoints.
- ccdc7f4: Add project skill efficacy, activation, attributed session cost, estimated savings, trends, and scored-session insights.
- ad4fcee: The `pending_messages` and `total_messages` fields on `RiskPolicy` are now optional and omitted from `risk.listPolicies` responses. Computing them re-aggregated every risk result for the project on each list call, and no consumer read them from the list. Single-policy responses (`risk.getRiskPolicy`, create/update) still populate both fields, and analysis progress remains available via `risk.getRiskPolicyStatus`.
- e980481: Add atomic Shadow MCP policy setup with project inventory URL selection, searchable modal review, and URL allow-rule reconciliation.
- afe7ab4: Add public share links for skills. New management endpoints `skills.share` and `skills.unshare` mint and revoke an unguessable share token per skill, and the unauthenticated `skills.getShared` endpoint serves a redacted public view (name, display name, summary, latest content) by token. Archiving a skill revokes its active share link, share and revoke events are audited, and skill list/get responses surface the active `share_token`.
- fd17ed6: Split the tool-usage summary into per-panel endpoints so the MCP & Tools dashboard streams in each card as its data arrives instead of blocking on the slowest aggregate (INC-417).

  `getToolUsageSummary` now has seven sibling endpoints — `getToolUsageTotals`, `getToolUsageTargets`, `getToolUsageUsers`, `getToolUsageTargetTimeSeries`, `getToolUsageUserTimeSeries`, `getToolUsageUsersByTarget`, and `getToolUsageTargetToolBreakdown` — each returning one section of the summary from the same shared query helpers and filter payload. The aggregate endpoint is unchanged for the platform agent tool that wants everything in one call. The MCP & Tools page fetches the seven sections in parallel (the cheap totals query gates the page shell; each panel shows its own loading skeleton and, if its section query fails, its own error state rather than a misleading empty chart), and the MCP overview "Top users" table now fetches only the users section it needs.

### Patch Changes

- 5778d9a: Move the shadow-MCP inventory upsert off the synchronous hook request path. The capture previously ran inside SessionStart/ConfigChange handling and issued one `custom_domains` query plus one sequential ClickHouse point-SELECT per inventory entry, holding hook responses for seconds on large inventories. The whole unit now runs detached from the request, the existing-row lookup is batched into one query per project, and the org's trusted hosts are resolved once per capture. Enforcement is unaffected — the shadow-MCP guard reads the Redis snapshot, which is still written synchronously.
- 8197aec: Add the one-time production backfill runbook for chat_session_summaries, covering telemetry history before the materialized view's live-ingestion cutoff.
- 1705403: Add the chat_session_summaries ClickHouse table and materialized view: per-chat hourly session rollups (tokens, cost, message/tool-call counts, status, model, and filter-dimension value sets) so the org-scoped sessions list can read pre-aggregated data instead of scanning raw telemetry_logs.
- eb24395: Serve the org-scoped sessions list from the chat_session_summaries materialized view on windows of 48 hours or more, keeping narrow windows on the raw telemetry_logs scan. Filters, sorting, and cursor pagination translate onto the pre-aggregated table, and a sync test pins the shared session predicates across the Go constants and the MV definition.
- 3203363: Fix Claude Desktop agent sessions showing an opaque user ID instead of the user's name. The Anthropic compliance import no longer clobbers a previously resolved chat owner when a later sync activity carries no actor identity (empty strings defeated the upsert's COALESCE guard — NULL is passed instead), and connected-user email resolution is now case-insensitive on both the server and the dashboard. When a session's owner still can't be matched to an org member, the agent-sessions list and session details now show a tooltip explaining why.
- a0a0410: Trace every ClickHouse client call by default: the connection is wrapped once at creation so all Query/QueryRow/Select/Exec calls — from any repo, current or future — emit client spans labeled with the target table and issuing function (no SQL text), forward their span context to ClickHouse's server-side execution spans, and record a duration histogram (clickhouse.client.query.duration) per table, operation, and outcome for dashboards and monitors. The Logger's per-write wrapper spans and the telemetry.clickhouse.write.duration metric are removed — the connection layer now measures writes and reads in one place (no Datadog dashboards or monitors referenced the old metric).
- c2e07e2: Remove stale references to the retired prompt-injection ML classifier. Dashboard copy and the managed-assistant instructions now describe the LLM judge, which has been the only prompt-injection engine since the classifier and heuristics were dropped.
- 12fa9a3: Hook traces now begin on the device. The speakeasy-hooks binary starts the trace for each hook invocation and reports on-device telemetry — operating system, architecture, binary build, coding-agent harness, and on-device elapsed time — which the server stamps onto hook endpoint spans so hook performance can be measured end to end and issues diagnosed per platform.
- d382998: Serve the hooks@0.3.1 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 50cd8c5: Serve the hooks@0.3.2 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 7acc38a: Serve the hooks@0.3.3 binary to hook installations. Previously pinned releases stay available so installations that have not regenerated their bootstrap script can still install.
- 6bc2557: Record exact skill versions loaded by assistants for skill efficacy attribution.
- 54689df: Stop rejecting proxied MCP tool calls that do not echo back the internal `x-gram-toolset-id` property. Gram no longer adds that property to tool schemas served by the remote MCP proxy, so calls to remote and tunneled MCP servers succeed even when the model omits the value or invents its own.
- ccd67f6: Serve the hooks@0.3.0 binary to hook installations. Activated skills now upload their manifest content, so captured skills show a summary and a version instead of a name-only entry. The previously served 0.1.1 archives stay available so existing installations can still cold-install.
- aea545a: Simplify the ClickHouse connection wrapper to span-context forwarding only. The client-side spans, the `clickhouse.client.query.duration` histogram, and the operation/table label derivation introduced in the previous release are removed: per-query latency is investigated via ClickHouse's own `query_log`/`opentelemetry_span_log` (joined by trace id, which the wrapper still forwards on every call), and service-level latency comes from the ClickHouse Cloud Datadog integration.
- 6ee26e5: Add `skill_version` grouping and filtering to the generic telemetry query API.
- 96f7f73: Skill summaries now stay in sync with the current version: publishing a new version — whether recorded manually or captured from a session — updates the skill's registry summary from the manifest description, so skills captured before their contents arrived no longer show "No summary" forever. The dashboard's Add Skills dialog on the plugin page is now a multi-select that batches distributions, keeps skills without a distributable version listed but disabled with the reason and a Fix link, and the skill page's distribution banner turns red and explains what blocks distribution when a skill has no versions or none pass validation. Version badges in the version history table no longer overlap the Validity column.
- fd17ed6: Speed up the MCP & Tools observability endpoints (INC-417): the tool-usage and tool-logs queries over `trace_summaries` now add a slop-padded `WHERE start_time_unix_nano` pre-filter so the new minmax skip index prunes the scan to roughly the query window instead of the project's full 90-day history (the exact window predicate stays in `HAVING` over the per-trace minimum), and `GetToolUsageSummary` / `GetToolUsageFilterOptions` run their independent aggregate queries concurrently instead of sequentially.

## 0.91.0

### Minor Changes

- 6b474d3: Add assistant skill attachments to the management API and assistant read model. Skill distribution mutations now target exactly one plugin or assistant, with plugin and assistant target fields optional on mutation responses; plugin-only distribution lists retain required plugin fields. Assistants expose resolved skill references, and skill detail responses report active assistant usage.
- 5c3f00a: Capture observed coding-agent skills and request unknown manifest content through the hooks API.
- ce5571d: Rename and edit captured skills, preserve immutable version lineage, and expose curation controls in the dashboard.
- 6ea128d: feat: surface issuer setup documentation when creating clients. `remote_session_issuer` records now expose a `client_setup_documentation_url`, settable on create and update across the project-scoped, org-admin, and platform-admin (global) issuer surfaces. The dashboard edits it on the issuer Settings tab and shows it on the Overview tab alongside the discovered RFC 8414 `service_documentation`. Both are linked from the New Client sheet — as **Client Setup Documentation** and **Service Documentation** — so customers can set up an OAuth client with the provider themselves, owning its credentials, access, and rate limits rather than sharing a Gram-owned client. `client_setup_documentation_url` must be an absolute `http(s)` URL (validated with `urls.IsAbsoluteHTTP`, since it is rendered as a link); an empty string clears it.
- e5800a5: Flag inactive MCP servers on the Distribute MCP listing. A new `telemetry.getMcpServerActivity` endpoint reports per-server tool-call activity, and each card/row now shows a subtle indicator when a server has never received a tool call and a warning when it has had no tool calls in the last two weeks.
- 27dbfcf: Warn organization billing contacts before their managed OpenRouter credits run out. The periodic credit-usage poll now emails the billing alert contact when usage of either platform-managed key — the chat key (playground, elements, assistants, completions proxy) or the internal key (risk-policy judges, prompt-injection detection, titles, resolutions, memory) — crosses 50%, 75%, 90%, and 100% of its monthly cap. Each key type has its own email template and thresholds dedup independently per key with monthly re-arming. Chat-key warnings are suppressed for organizations with a chat-serving BYOK key; internal-key warnings always apply since that usage is platform-billed. Organizations without a billing alert email are skipped.
- d9f2bf0: Add a `tokenExchange` service for device-agent enrollment (DNO-383). `tokenExchange.exchange` trades an org-scoped `agent` API key plus a vouched user email for a long-lived, per-user API key carrying the narrower `agent_user` scope: the email is verified to belong to a real member of the authenticated org, each enrollment mints its own uniquely-named key (no singleton rotation, so a user's other enrolled devices keep working), and the raw key is returned exactly once. Hooks do not route through the device agent, so the minted key carries no `hooks` scope. A new `agent_user` scope is the per-user data credential; `agent` implies `agent_user` (one-way), so an existing org `agent` key keeps working on the data endpoints with no re-provisioning, while a minted `agent_user` key cannot re-enter the mint endpoint. `agent.getPlugins` now requires `agent_user` and resolves the enrolled user by credential type: for a per-user key the enrolled user is the key owner (the vouched `email` param is ignored); for an org install `agent` key — the MDM zero-touch path, whose owner is an admin rather than the developer — the vouched `email` param supplies attribution and is required. The plugin set is still resolved by organization.

### Patch Changes

- a1750eb: Give the project's managed assistant (Project Assistant) a new `platform_get_changelog` tool that reads the public Speakeasy changelog feed, so it can answer questions about what recently shipped on the platform and dashboard.
- eacabda: Make the cost explorer's breakdown machinery treat the "(unset)" bucket as a first-class group everywhere, fixing the hidden Account Type breakdown on drilled slices that mix classified and unclassified spend (DNO-425).

  Server: telemetry.query's dimension_values now keeps the '' bucket for every groupable dimension — it is the "(unset)" row a breakdown by that dimension renders, so consumers can count it. Only dimensions where '' means "not applicable" (the Claude attribution cuts and query_source, flagged in the dimension registry) still drop it. Empty role/group arrays likewise surface as the "(unset)" bucket.

  Dashboard: the breakdown axis is resolved against the slice's actual group counts by one shared resolver, at drill time (using the clicked row's dimension values) and on load — a division whose spend all sits in one department lands directly on its users with no Department selector, while a division splitting into a named department plus department-less spend keeps the Department cut (previously hidden). The entity/detail query no longer depends on the axis (removing an internal resolution cycle), grouped queries wait for the resolved axis instead of fetching twice, a `?by=` naming a pinned or un-splittable dimension falls back to the level's default, and the URL is rewritten in place whenever the rendered axis diverges from `?by=` so links always reflect the view.

- 1dc6d5e: feat: add prompt scanner pubsub handlers
- 78a7ba8: Add a `hook_hostname` sort-key dimension to `attribute_metrics_summaries` (non-destructive ALTER + atomic MV MODIFY QUERY). The device hostname the Go hooks report rides into the aggregate so the user breakdown can fall back to the device for sessions that carry no email. Historic buckets read empty for the new column; live ingestion populates it from `gram.hook.hostname`.
- 1a04494: Fall back to the device hostname on the user cost breakdown when a session carries no email. The Go hooks report the machine's hostname on every event; it now rides the session cache onto Claude OTEL cost rows, and the `email` telemetry dimension groups identity-less spend per device instead of pooling it all into one bucket. Only sessions with neither email nor hostname remain under "Team-wide API Usage".
- 72855da: Normalize provider names and product-surface labels across reporting, agent sessions, tool logs, and cost views. Anthropic compliance imports now persist canonical Claude desktop/web source slugs, while historical source aliases remain filterable.
- 7d27a96: Expose recommended risk detection scopes through the management API, with per-policy per-category detection scope overrides.

## 0.90.1

### Patch Changes

- 9f39b44: Deprovision user access on SCIM deactivation. WorkOS `organization_membership` events with status `inactive` and `dsync.user` events with a non-active state now soft-delete the user's organization relationship and role assignments and invalidate their cached user info. Login-time and backfill membership syncs only import active memberships, directory-user upserts no longer resurrect soft-deleted rows unless the incoming state is explicitly active, and organization rosters exclude deleted users.
- 50289f1: Show the number of active skills carried by each plugin on the Plugins page.

## 0.90.0

### Minor Changes

- e98f891: Give the Project Assistant read-only platform tools to list project skills, inspect the latest skill content, review version history, and inspect plugin distributions.
- bdf8c48: Skills can now be distributed to plugins. New management endpoints let you attach a skill to a plugin (tracking the latest valid version or pinning a specific one), revoke a distribution, and list a project's active distributions. Deleting a plugin or archiving a skill automatically revokes the affected distributions. Distributed skills ship inside the published plugin packages for Claude Code, Cursor, and Codex, and distribution changes mark the plugin as having unpublished changes so the next publish or marketplace auto-sync picks them up.

### Patch Changes

- ca1e87f: Add a production runbook to backfill an org's historical "(unset)" account-type spend as team on attribute_metrics_summaries (POC-305), staged as generation 2 via the generation/is_active tombstone machinery. Ships with a ClickHouse migration that atomically swaps attribute_metrics_summaries_mv's query in place (ALTER TABLE ... MODIFY QUERY, no ingestion gap) so live ingestion is also stamped generation 2 — the backfill and fresh rows share one generation, immune to the generation-0/1 cutover flips, converging on a single live generation once the old ones are cleaned up.
- f83c87f: Manage skill distributions from the dashboard. Skills now open as a dedicated detail page with an at-a-glance sidebar, section navigation, and a plugin distribution banner for distributing the skill to plugins and revoking distributions. The plugin detail page's Skills section replaces the coming-soon placeholder with the actual list of skills the plugin carries, including add and remove controls. Skill distributions can now also be listed filtered by skill or plugin.

## 0.89.0

### Minor Changes

- 82869db: Distribute observability hooks through a pinned, checksum-verified Go binary bootstrapper. The one-time binary install is capped at 45 seconds and runs in the background wherever the agent supports asynchronous hooks. When the binary can't be installed on a developer machine, the outcome follows the org's "Fail Open During Outages" setting: fail open lets hook events pass, the fail-closed default blocks per provider semantics. The binary downloads from your Speakeasy server domain — the same domain hooks already send telemetry to — so restricted or sandboxed developer environments only ever need that one domain allowed.
- 999c323: Environment entries can now be marked non-secret so their values stay readable after save. Secret entries keep today's encrypt-and-redact behavior; flipping a secret entry to non-secret requires supplying a new value, while flipping a non-secret entry to secret encrypts the stored value in place. Callers that never send the new is_secret flag behave exactly as before (entries default to secret).
- 52aaf58: Add the org-level `hooks_fail_open` product feature and remove `observability_mode` (DNO-497): org admins choose whether agent hooks fail open or fail closed (the default) when the Speakeasy control plane is unreachable or erroring and no policy verdict can be obtained. The setting is delivered to hook senders as an `org_settings` entry in every authenticated `hooks.ingest` response's effects map, and toggling it records an `organization:hooks_fail_open_enabled|disabled` audit event. The speakeasy-hooks binary caches the last server-confirmed value next to its credential cache and consults it only on the unreachable/5xx branch of verdict resolution — explicit denies, 4xx responses, and the 401/403 credential ratchet keep failing closed regardless. The cached posture expires after 14 days without server confirmation (reverting to fail closed), and successful exchanges re-stamp an unchanged value daily so actively syncing machines never age out.

  Observability mode is removed outright — fail-open supersedes it (observability mode was equivalent to fail-open plus not creating blocking policies, while also swallowing explicit denies). Generated hook plugins no longer carry a nonblocking variant (`hooksGeneratorVersion` bumped, so connected repos republish), and the binary treats a legacy baked `nonblocking` flag as the fail-open posture so stale plugins keep outage tolerance without bypassing deny decisions.

- 1275b21: Add a project-scoped API for manually managing the Skills registry with immutable canonical versions. Project-bound API keys can no longer select a different project through the project header.
- 3edf806: Plugin assignments: organizations using the Speakeasy device agent can now choose which principals receive each plugin. From a plugin's detail page, admins assign an org-wide default (everyone), specific roles, individual members, or email addresses, and the device agent (`agent.getPlugins`) delivers each plugin only to its resolved recipients (email, user, and RBAC role membership). New plugins — including the auto-provisioned Default plugin — default to everyone, so nothing stops being delivered; admins can narrow the audience afterward. The assignments section is shown only for device-agent organizations; marketplace installs (Claude, Cursor, Codex) continue to receive every published plugin regardless of assignment.
- f4786b5: Show the currently live (published) plugin version on the plugin detail page.
  `getPublishStatus` now reports `live_version` — the version stamped into the
  published plugin.json manifests, read back from the marketplace repo via a
  single Contents API call and cached briefly — and the dashboard displays it
  next to the publish freshness indicator, so it can be compared directly
  against the version plugin clients like Claude Code report for installed
  plugins when debugging sync lag.

### Patch Changes

- b6f3467: Classify Claude sessions authenticated by company credentials (an API key, gateway/proxy, Bedrock, or Vertex) as `team` for the account-type cost breakdown. These sessions emit no `user.account_uuid` (only a personal Claude subscription, which signs in via OAuth, does), so account attribution previously no-op'd and their entire spend fell into the `(unset)` bucket. Attribution now always classifies and stamps `account_type`, and these sessions also teach the device-owner bridge (keyed on the per-device id, not the account UUID) so a personal account later seen on the same device can be attributed to its employee; only the `user_accounts` entity and billing mode, which key on the absent UUID, are skipped.
- dae476c: Persist hook-captured chat messages at their original occurred_at and order transcripts by (created_at, seq) (DNO-536). Previously chat_messages rows were stamped at insert time and read back in insertion order, so downtime backlog replayed from a device's offline spool sorted AFTER the newer live event that triggered the drain — the latest message appeared before older ones. The ingest handler now writes the event's occurred_at (clamped to arrival time so a skewed device clock cannot sort a row into the future) as created_at, and every transcript reader — full lists, keyset pages, risk/search windows — orders by (created_at, seq) with seq as the stable tiebreak. Keyset cursors keep their public seq shape; the anchor row's position is resolved server-side. Non-hook writers (playground, assistants, imports) leave created_at unset and the message store stamps each batch with one shared write-time value, so their ordering semantics are unchanged.
- 2fef155: Add a (chat_id, generation, created_at, seq) index on chat_messages so the DNO-536 transcript ordering — (created_at, seq) within a generation — is served by an ordered index scan and keyset pagination keeps its LIMIT early-stop instead of sorting the generation's full row set per page.
- cb75e1c: Scope the device agent's managed marketplaces to the org's default project plus any project the caller has an assignment in. `agent.getPlugins` previously returned every published marketplace in the org — each synthesizing its always-on observability plugin independent of assignments — so an org with many published projects flooded the device agent with one `speakeasy-observability` per project. The default project still always surfaces as the org-wide baseline; a non-default project now appears only when the caller has a matching plugin assignment there.
- cc8791e: Add project-selectable read and write permissions for skills to RBAC role management.
- a98cbcd: Gate the Skills page by organization entitlement and provision default Skills grants for RBAC-enabled organizations.
- 6429a07: Expand the `hooks.event.duration` metric for DNO-539 dashboard coverage: the unified `/rpc/hooks.ingest` endpoint now records it (it previously emitted no duration/throughput metric at all, leaving the plugin ingest path invisible to the hooks monitors), and every hooks endpoint now tags the metric with a `gram.hook.decision` attribute (allow/deny/ask, or none when the endpoint errored before producing a verdict) so allow/deny rates can be charted independently of the processing outcome. Ingest also distinguishes a new `unauthenticated` outcome (keyless requests acknowledged without processing) from the hard-401 `unauthorized` one.
- 49a4aac: Data migration translating organizations still on the removed `observability_mode` product feature to `hooks_fail_open` (DNO-497): the new fail-open row preserves the outage tolerance those orgs opted into, and the retired observability_mode rows are soft-deleted.
- cbf965c: Accept replayed hook events on hooks.ingest: an optional X-Gram-Replayed header marks deliveries redelivered from a device's offline spool after control-plane downtime. Replayed deliveries claim the idempotency guard for 15 days (covering the devices' 14-day spool retention) (instead of the 10-minute retry-burst window) so competing drain triggers dedupe, and their telemetry rows carry gram.hook.replayed so dashboards can separate backdated backlog from live traffic.
- 7ff9141: Persist the replayed flag on captured chat messages and surface it on risk results: messages redelivered from a device's offline spool after control-plane downtime (X-Gram-Replayed) now carry chat_messages.replayed, and findings produced by scanning them return replayed on the RiskResult type so retroactive findings are distinguishable from live ones.
- 1275b21: Skill version responses now include a `frontmatter` field with every top-level field parsed from the SKILL.md manifest, so spec fields like `license` and tool-specific extensions like `argument-hint` are visible without re-parsing the raw content.
- f96b6fb: Unfurl Gram dashboard links shared in Slack with the Speakeasy logo (the dashboard favicon) and a humanized page title. The generated Slack app manifest now registers the dashboard as an unfurl domain and grants links:write, and the trigger webhook answers link_shared events with chat.unfurl.

## 0.88.0

### Minor Changes

- e50ecd5: Add org-scoped `mcpServers.listForOrg` endpoint that lists MCP servers across all projects in the caller's organization, for organization-administrator flows like the RBAC connection-policy picker.
- 24f54bb: Allow organization admins to rename Shadow MCP inventory servers without changing their canonical URL identity.
- 8e3b7f2: Add a project-scoped API and dashboard detail page for individual Shadow MCP servers.
- a1def6a: Allow projects to disable and re-enable custom model provider keys without deleting or re-entering them.

### Patch Changes

- 4dde5e0: Billing tokens-under-management reads over attribute_metrics_summaries now filter tombstoned rows (is_active = 1), matching the costs page reads, so generations soft-deleted by the backfill runbook are excluded from billed totals and breakdowns.
- 5ac5f91: Employees list linked accounts now attach by directory ownership (summary email resolved to the org user, or the account's own email) instead of by the raw telemetry user_ids folded into a summary. Stray telemetry rows that pair one person's email with another person's user id could previously hand an account — and the role bucket in the by-role view — to the wrong employee (DNO-509).
- 703a22b: feat(risk): add an assistant filter to risk events. The Risk Events page gains an "Assistant" select listing the project's assistants plus a "No assistant" option, so findings from chats not linked to an assistant (the ones most likely missing user attribution) can be surfaced on their own — or scoped to a single assistant. API: `assistant_id` and `non_assistant` params on `listRiskResults`/`listRiskResultsForAgent`.
- efe608b: PI detection now uses the LLM judge for all orgs. The L0 heuristics layer and its feature flag are removed.
- 6e7a771: Stop forwarding browser-only headers (`Origin`, `Referer`, `Cookie`) from the inbound request to remote MCP upstreams. When the dashboard drove a remote MCP server, its `Origin` was relayed verbatim and upstreams enforcing the MCP spec's DNS-rebinding protection (e.g. Langfuse) rejected the request with 403 "Access forbidden", surfacing as "Something went wrong loading tools" in the Tools tab. Dropping these headers makes dashboard-proxied requests match those from a headless MCP client and prevents the dashboard session cookie from leaking upstream.
- 63008ae: Restore Claude MCP inventory capture in the Go hooks relay. Session start and configuration-change hooks now send a locally redacted inventory snapshot through canonical ingest so external MCP URLs appear in Shadow MCP inventory before a tool is called.

## 0.87.0

### Minor Changes

- 4da1ceb: Assistant completions now route through a project's own model provider key when one covers the assistants slot. Projects without a key keep the current platform-covered behavior. The key slot a completion uses is derived from the authenticated caller rather than request headers.
- 0d36d3c: Projects can now bring their own model provider key for the risk-policy judge and the prompt-injection classifier, each as an independent key slot. Unset slots fall back to the project default key, then the platform key.
- 15b6f77: Projects can now store their own model provider API keys (BYOK), scoped per responsibility slot with a fallback chain: a slot-specific key wins over the project default key, which wins over the platform key. Keys are validated with the provider on save, stored encrypted, and never returned by the API. Configuration is gated behind the custom model keys product feature; with no keys configured, behavior is unchanged.
- 50097b0: Implement remote MCP server header management API
- 15618be: Add the project-scoped API for listing users and usage for a Shadow MCP server, with generated dashboard SDK support.
- 7cef3fe: Redefine tokens under management as observed agent traffic: the billing page now counts the tokens the platform observes coming from users' agent sessions (input, output, and cache writes — cache reads excluded), never inference the platform spends itself (risk-policy analysis, hosted chat). Breakdowns now offer model, agent, provider, account type, project, user, division, department, and role; the project filter dropdown is replaced by the Project breakdown section.

### Patch Changes

- db26157: Label cowork tool calls as `cowork` in tool logs so filtering by Cowork source works
- b8a6e78: Fix MCP attribution never promoting when the Claude plugin authenticates with an org-wide hooks key. The transcript-attribution tuple was keyed in Redis by the project resolved from the plugin's `GRAM_HOOKS_PROJECT_SLUG` (default `"default"`), while the promotion worker looked it up by the staged OTEL row's project — set by the OTEL exporter's own credential. With an org-wide key the two disagree, so the join always missed and staged rows promoted verbatim as `custom` after the timeout. The tuple is now keyed by org id — both ingest paths always agree on the org, and cross-org isolation is preserved — with the row's org materialized onto `telemetry_logs_staging` as the lookup scope.
- b270dc9: Remove the dormant telemetry.queryRiskTokens endpoint (no consumers; it computed the pre-DNO-491 billed population and no longer matched any billing surface)

## 0.86.0

### Minor Changes

- 4d22067: Add "Suggest with AI" to the exclusion create/edit form, backed by a new dedicated `risk.suggestExclusion` endpoint (separate from `risk.suggestCustomRules`). It returns structured match fields (match type, match value, rule id/source filters) that the dashboard serializes into the exclusion criteria expression — regex suggestions are validated (RE2 compile, length cap) server-side before they reach the form.
- f3ea11b: Add the project-scoped Shadow MCP inventory listing API and generated client SDK support.
- b10e52d: Restore Claude's redacted MCP attribution on cost telemetry via session transcripts. Claude stamps `mcp_server.name='custom'` on api_request OTEL rows for user-configured MCP servers; those rows now park in a `telemetry_logs_staging` ClickHouse table while the Claude hook plugin's Stop/SubagentStop hooks ship the unredacted `(request_id → server/tool)` attribution extracted from the local session transcript. A per-session Temporal workflow joins the two, rewrites the attribution inside the row's attributes JSON, and promotes the row into `telemetry_logs` — so `attribute_metrics_summaries` aggregates true server/tool names. Rows whose attribution never arrives promote verbatim after 30 minutes via a scheduled sweep.

### Patch Changes

- 00ac3b8: Fix deletion of organization-level remote session clients, derive tunnel gateway URLs from the active environment, and detach remote identity providers without deleting shared clients.

## 0.85.0

### Minor Changes

- ceb150d: Forward each organization's tokens-under-management usage to PostHog (AGE-2289): hourly group properties on the organization group (current/previous cycle tokens, contracted allowance, utilization) plus a once-per-day organization_token_usage event, emitted from the billing usage refresh workflow.
- b8e7fe0: Hook plugin browser sign-in is now opt-in per organization. By default, published plugins never open a browser: they authenticate with explicitly configured credentials, a previously cached key, or the organization-wide key, and the login helper prints manual setup instructions instead. Organization admins can re-enable the interactive browser sign-in from the org settings page.
- 83f97ec: Judge timeouts now surface as a dedicated `outcome:timeout` metric tag, with retuned duration histogram buckets near the 10s call timeout.
- fff8efc: Assistant runtimes can now run locally: the new `local` runtime provider (the
  local-development default) starts one Docker container per assistant on demand,
  reuses it across turns, and automatically replaces idle containers when the
  runtime image is rebuilt — no Fly.io credentials or registry pushes needed for
  local image development.
- dfe9fd9: feat: require a user_session_issuer for every remote and tunneled MCP server. The server mints the issuer in the same transaction as the mcp_servers row and it lasts for the server's lifetime: `user_session_issuer_id` is removed from both the create and update APIs, and the update query COALESCEs to the stored value, so no code path can supply, strip, or swap it. Enforced at the schema level by a `mcp_servers` CHECK constraint (added NOT VALID, then validated). Toolset-backed servers are exempt (their issuer lives on the toolset).

### Patch Changes

- 4c57fa5: Stop the chat session list visibility check from recording an authz challenge. Listing sessions probes `chat:read` only to decide whether the caller sees all sessions or just their own; a member without the grant is the normal case, not a denial. Logging it as one polluted the access diagnostics with spurious `chat:read` denials (the insights dock lists chats on every page load), making it look like `chat:read` was required to view unrelated pages such as the Cost dashboard.
- a29bea1: feat: expose `is_default` on the plugin API and use it in the dashboard instead of matching on the "Default" name/slug. The onboarding distribute-servers step and plugin card/detail pages previously identified the org's fallback plugin by string comparison (`name === "Default"` / `slug === "default"`), a proxy that predates the server's `is_default` column and unique-per-project index. Both now read the real `is_default` flag returned by `listPlugins`/`getPlugin`.
- fe3ddb2: fix: batch toolsets.list queries to eliminate N+1. `toolsets.list` used to loop over every toolset in a project issuing 11+ DB round trips each (plus one more per external-MCP tool), making the endpoint take seconds for projects with many toolsets and slowing the dashboard home page, which prefetches it on every project route. Replaced with a single batched fetch across all toolsets, cutting round trips from `O(toolset_count)` to a fixed ~10 regardless of how many toolsets a project has.
- 7c637c7: Refresh the OpenRouter model list: add Claude Fable 5 (marked Expensive) and the GPT-5.6 series (Sol/Terra/Luna), replace the playground picker's "(Expensive)" label suffixes with a badge, and remove deprecated models (Claude Sonnet 4, GPT-4.1, o3, o4-mini, Gemini 2.5 Pro/Flash, DeepSeek R1).
- 4a98092: Address review feedback from the OpenRouter model refresh: pin explicit per-provider fallback models in ResolveModel so de-listed or unknown models never silently resolve to a premium model (previously anthropic/\* fell back alphabetically to Claude Fable 5), give elements an explicit DEFAULT_MODEL (Claude Sonnet 5) instead of MODELS[0], and remove Gemini 3.5 Flash from the prompt-policy judge picker (the judge disables reasoning, which that model rejects).
- 125059e: Reduce project overview latency by running independent ClickHouse aggregations concurrently, tracing each query, and computing chat resolutions in a single PostgreSQL pass.

## 0.84.0

### Minor Changes

- da79525: Redesign the Plugins pages and add MCP server readiness surfacing:

  - Marketplace card now reflects real setup state: an uninitialized/warning
    variant (skeleton repo link, "Not published" badge, "Publish now"/"Add
    collaborators" CTA) shown until the marketplace repo exists **and** has at
    least one collaborator who has accepted their GitHub invite, distinct from
    the connected/published state.
  - Install flow reworked: a single "Install" dropdown (GitHub installation via
    marketplace, preferred, or direct zip download) replaces the old split
    button, on both the Plugins index and detail pages, and no longer disables
    zip download just because the marketplace isn't set up yet.
  - Default plugin gets special treatment (badge, description, auto-heal on
    read for projects that predate the feature) and plugin membership no
    longer N+1-queries its servers.
  - New collapsible readiness bar on the MCP server ("x" route) sidebar,
    summarizing Server URL / Authentication / Source / Included in Plugin
    status with links to fix each.
  - Server: `GetPublishStatus` now reports whether the marketplace repo has a
    real (accepted, not just invited) collaborator, cached briefly to avoid
    hitting GitHub's API on every dashboard poll, and invalidated immediately
    after publishing adds one.

- 48a97e2: Implement remote MCP server header management API

### Patch Changes

- da79525: Attach MCP servers to the Default plugin when they're enabled, not just when their first endpoint is created — remote MCP servers are created disabled with a pre-staged endpoint, so they previously never auto-attached and manually adding them failed with "mcp server is disabled or has no published endpoint". Also fixes creating a second endpoint for an already-attached server (previously failed on a duplicate-attach conflict), hides endpointless servers from the plugin's add-server picker, and asks for confirmation before removing a server's last address.
- ae3fc4b: The billing page's Model breakdown now splits into "Risk Policy Analysis Model" — the platform's own risk-policy scanning inference, the metered unit of the TUM contracts — and "Completion Model" for user-facing completion surfaces (playground, elements, MCP chat, Slack). The "Sessions & messages" section and the risk-findings chart stacking are removed: billing meters the act of scanning observed traffic, not the customer's message population. Risk-analysis inference is attributed to the scanned user, so the User, Role, and Division breakdowns now report whose traffic was analyzed.
- b06aa04: The enrollment page no longer shows 0 tokens and a stale last activity for employees whose telemetry rows split across identity keys: usage rows carrying a user id but no email now merge into the employee's email-keyed summary, linked AI accounts attach to that merged summary, and role breakdowns resolve those users instead of bucketing them as Unassigned. The employees and agents tables also render their pagination footer flush against the table instead of floating below a gap.
- e3cf1d1: The hooks setup dialog's Claude Code instructions now install from your org's published plugin marketplace (with copyable commands and managed-settings snippets), instead of a public repository marketplace that carried no credentials. Publish status now reports the observability plugin slugs so install instructions always show the exact plugin name.
- 020dfdf: Avoid rebuilding every platform tool descriptor for each tool returned by `toolsets.list`, significantly reducing latency for projects with large toolsets.

## 0.83.0

### Minor Changes

- 5a0f98a: Add organization-scoped `externalCredentials` management API for CRUD of external credentials (AWS/GCP IAM) used to authenticate Gram into a customer cloud account. Per-provider create/update/get/delete plus a generic supertype-only list with an optional provider filter. Gated on `org:read`/`org:admin` and audited under per-provider subjects (`aws_iam_credential`, `gcp_iam_credential`).
- 317d86e: Hook browser login now delivers the minted API key to the local listener as a form POST instead of appending it to the callback URL, keeping the key out of browser history and request logs, and the sign-in tab closes itself once authentication completes. Older dashboards that still redirect with query parameters keep working.
- 02ac329: Issuer discovery now parses RFC 8414 `service_documentation`, `op_policy_uri`, and `op_tos_uri` and persists them on `remote_session_issuers` across the project, organization, and global admin surfaces.
- 4fa3e51: Split the org-admin `organizationRemoteSessionIssuers` service into three per-resource services mirroring the project-scoped layer: `organizationRemoteSessionIssuers`, `organizationRemoteSessionClients`, and `organizationRemoteSessions`. Pure refactor with no behavior or RBAC change, but breaking for the management API and SDK: every method drops its redundant resource suffix, so the RPC paths and SDK method names change (e.g. `organizationRemoteSessionIssuers.createClient` becomes `organizationRemoteSessionClients.create`).

### Patch Changes

- e223d08: fix(telemetry): keep deleted MCP servers' tool-usage classification. Tool-usage `target_type` now resolves against live + soft-deleted MCP servers, so a managed remote/tunneled server's history no longer flips to `shadow_mcp_server` once the server is deleted or recreated.
- dfee73b: fix: make Claude session user attribution deterministic. The hook-supplied device-enrolled employee email now always wins over the OTEL-cached account email (the AI account's own report, e.g. a personal gmail) when both are present — previously whichever ingest stream created the chat row first determined the session's `external_user_id`. The account's own email is unaffected and remains surfaced via `user_accounts` / `account_email`.
- 11da690: feat: show which users are running the device agent. The org Device Agent page gains an admin-only "Active Users" tab listing who has synced, attributed by the email each agent reports on its ~60s `agent.getPlugins` poll, with `Page.Toolbar` search (name/email) and an Active/Stale status filter. A best-effort per-`(org, email)` last-seen record (throttled to ≤1 write/min) backs a session-secured, org-admin-gated `agent.listSyncedUsers` endpoint.
- 74dbfed: feat: add a token usage breakdown to the billing page's Tokens Under Management section (DNO-404). A billing-cycle picker scopes the TUM usage card and a new "Token usage" panel to any contracted cycle; the panel renders a stacked bar chart of org-wide tokens for that cycle, sliced via a grouped, searchable breakdown picker — total, by token type (input / output / cache read / cache write), by risk involvement (tokens from sessions with at least one active risk finding, via the new org-scoped `telemetry.queryRiskTokens` endpoint), or by analytics dimensions — with daily/weekly/monthly granularity and a cumulative view. Beneath the chart, a usage details table lists per-metric cycle totals with sparklines: token types, agent sessions, tool calls, and message-level stats (tokens in messages with risk findings and tokens from tool-call messages, read from Postgres per-message token counts). The table's measures arrive in a single `telemetry.queryTumDetails` request, and its totals and time-based overage attribution are normalized to match the billed tokens-under-management numbers exactly, with finalized cycles served from the durable billing snapshots. The section also supports drill-down: clicking a chart bar (or dragging across bars) narrows the whole view to that range (re-bucketing daily), and a time-range picker beside the cycle selector accepts any custom period — typed in natural language or picked from a calendar — with billed normalization and overage reserved for full organization cycles; the usage card is labeled with the billing cycle its totals describe. Cycles are named by month ("June Billing Cycle"), table sections collapse individually or all at once, and a Reset button restores the initial view.
- 0517e60: Restrict the Observe dashboard section (Costs, MCP & Tools Insights, Employee Enrollment, Agent Sessions, Tool Logs) to org admins. The Observe nav stays visible (like the Secure section), but each Observe page is gated on `org:admin`, so basic members see an "Access restricted" notice. Basic members also no longer receive `environment:read` by default.
- dfee73b: feat: surface the AI account email on agent sessions. `chat.listChats` and `chat.load` now return `account_email` from the linked AI account, and the dashboard shows the personal account's email (e.g. a gmail on Claude Max) on session list rows, the transcript's user messages, and the session details popover — instead of only the attributed employee's work email.
- 3f15c7c: fix: apply the Tool Logs `http.response.status_code` filter at the trace level so status-less rows no longer leak 200/success traces into "Non-2xx responses", and add a first-class Error/Success/Blocked/Pending Status filter to the Tool Logs page.

## 0.82.0

### Minor Changes

- 7882ed7: Add a built-in preset exclusion library that suppresses known false positives (test credit cards, example API keys/tokens, module/content hashes, placeholder emails) across all detection sources. Adds the `risk.listBuiltinPresets` endpoint and a read-only "Built-in library" section on the Exclusions tab that lists the live catalog.
- 3e492c4: Add backend APIs and runtime routing for tunneled MCP server sources.

### Patch Changes

- f6ad2fc: fix: key session active/expired status off refresh expiry

## 0.81.0

### Minor Changes

- 25ce5ea: Email org admins when a new access request is submitted.
- c9eaac0: Skill activations in Codex sessions are now tracked best-effort: opening a skill's SKILL.md and explicit $skill-name prompt mentions surface as skill.activated events in observability, matching Claude Code sessions.
- f92917c: Add the `adminRemoteSessions` management service for curating a platform-wide catalog of remote session providers. A "global" provider is a `remote_session_issuer` paired with one or more `remote_session_client` records that have no owning project and no owning organization (`project_id IS NULL AND organization_id IS NULL`), so it is shared across every organization rather than scoped to one. The service exposes CRUD over global issuers and clients (`createGlobalIssuer`, `listGlobalIssuers`, `getGlobalIssuer`, `updateGlobalIssuer`, `deleteGlobalIssuer`, and the matching `*GlobalClient` methods, plus `listGlobalClients` by issuer). Every method is gated to platform admins (Speakeasy employees) and is session-authenticated only. Issuer slugs are unique within the global scope, deleting an issuer is blocked while a live client still references it, and client secrets are write-only. This ships the creation/administration surface only; the runtime consumption path (projects inheriting global providers) is a separate follow-up, so global rows exist but nothing reads them yet.
- f16bde1: Re-introduce the unified `/rpc/hooks.ingest` endpoint with working self-serve authentication for hook plugins. On session start the plugin opens the Gram dashboard in a browser, receives a hooks-scoped API key on a localhost callback, and caches it per device — no python or manual key setup required. Machines that have never authenticated are not blocked: sessions proceed with a warning, Claude is prompted to offer connecting via the bundled login helper, and enforcement only becomes strict after the first successful sign-in.
- e9ff915: Add the Non-Corporate Accounts risk-policy category (detection source `account_identity`). Policies can now flag sessions authenticated with a personal AI account (`identity.personal_account`) or with an AI-account email domain outside a configurable approved list (`identity.unapproved_domain`), reusing the account attribution captured by session ingest. The create/update policy endpoints accept `approved_email_domains`, findings are emitted once per session, and the Policy Center exposes the approved-domains input in the category's Customize sheet (flag-only, like other agent-integrity detectors).
- ad4e76d: Adds a prompt guardrail replay endpoint with per-message judge verdicts, cost and latency details, and CEL scope support.
  Adds persistent reviewer verdict save, list, and delete endpoints for policy eval regression sets.

### Patch Changes

- 548e704: Assistants can now attach MCP servers directly, including remote (external‑SaaS) and tunnelled servers that aren't backed by a Gram toolset. The assistant setup chat can list the project's MCP servers and attach one by name, and the assistant's runtime connects to it alongside its toolsets.
- 34b8a1b: Editing an environment now requires `environment:write` instead of `project:write`. Creating, updating, and deleting environments previously gated on `project:write`, so principals holding only `environment:write` were rejected. The dashboard gates for these actions were realigned to match.
- 8104660: chore: use icons to delineate team vs personal accounts
- ed49c7d: Clear stale cached hooks credentials on auth rejection so Claude prompt submission can continue and prompt users to reconnect.
- 5828815: Preserve assistant setup chat history: list prior onboarding threads and make them URL-addressable (scoped by source_kind).

## 0.80.0

### Minor Changes

- 9275f02: Adjust API endpoint paths to follow existing RPC API conventions
- fedda7c: Add a `cliAuth` service for device-agent enrollment (DNO-388). `cliAuth.authorize` (session-authenticated, member `org:read` scope) stores a PKCE-bound one-time code, and `cliAuth.redeem` (no session — the PKCE code + verifier is the credential) atomically exchanges it for a per-user `[agent, hooks]` API key, returned once. The dashboard CLI callback uses this flow when the request carries `client=device-agent`, so the raw key never travels in a URL; the existing CLI producer-key login is unchanged.

### Patch Changes

- 59a1029: Drop US_DRIVER_LICENSE Presidio findings at the finding level so they never surface, even when a policy pins no entities and Presidio scans its full default recognizer set.
- 9bc41b9: Surface Claude attribution dimensions in telemetry query results and the cost explorer.
- 4adc65b: Disable HTTP keep-alives on function-runner calls and give that path its own timeout, so retries dial fresh connections instead of reusing pooled connections to Fly machines that were autostopped mid-flight (which surfaced as instant EOFs). The function-runner timeout now sits above the runner's 5-minute execution budget so long tool calls are no longer cancelled by the caller.
- b95233f: Risk Events now shows historical findings for turned-off policies. Filtering the Risk Events page by a disabled policy previously returned no results because the query required the policy to be enabled; explicit policy filters now surface a disabled policy's past matches. The dashboard flags the inactive policy (a banner plus an "(inactive)" label in the filter) so it's clear the data is historical. The default unfiltered view is unchanged and still lists only active policies.
- d09b418: Fix a nil pointer panic in telemetry SearchUsers when called without a filter.

## 0.79.0

### Minor Changes

- 57bf9af: Public well-known OAuth/MCP metadata responses now send `Cache-Control: public, max-age=60` and a strong `ETag` with `If-None-Match` 304 revalidation, so clients and proxies can cache them. The OAuth Client ID Metadata Document keeps `max-age=3600` and gains an `ETag`. This is a prerequisite for fronting these responses with an ingress cache or CDN.
- 2186673: Support organization-level remote session clients. A `remote_session_client` can now be created with no project (organization-level) so every project in the organization can attach and use it, mirroring organization-level remote session issuers. On `organizationRemoteSessionIssuers.createClient` and `createCimdClient` an omitted `project_id` under an organization-level issuer creates an organization-level client (the same `project_id`-omission convention `createIssuer` already uses), while a supplied `project_id` scopes the client to that project. The consent/token runtime resolver, the project-scoped client reads, and the attach-time single-client invariant now resolve both a project's own clients and organization-level clients in its organization, so a project admin can attach, detach, and use an organization-level client from their own user session issuer but cannot edit or delete it (those stay on the org-admin surface). The `RemoteSessionClient` API shape adds `organization_id` and allows an empty `project_id` for organization-level clients, mirroring the issuer change.
- 5c825a9: Default to Claude Sonnet 5 (`anthropic/claude-sonnet-5`) for in-app model usage and newly created assistants. The model is added to the allowlist and all model pickers (playground, elements, onboarding). The backend `DefaultChatModel`, the platform-managed assistant, the onboarding assistant default, and the playground/MCP chat surfaces now select Sonnet 5. Specialized models (risk/PromptIntel judges, chat segmentation, embeddings, follow-on suggestions) are unchanged.
- fcfd78e: Add server-side controls for unmasking redacted secrets
- 400f471: Plugin marketplaces now send a human-readable `displayName` to Claude Code, so plugins show with their admin-entered name and capitalization (e.g. "MoonPay MCP Servers") instead of the de-slugified lowercase name ("Moonpay mcp servers"). The synthesized observability plugin displays as "<Org> Observability". The plugin `name` remains the kebab-case slug used for namespacing and claude.ai marketplace sync. Older Claude Code clients ignore the field and fall back to prior behavior.
- c8597b1: Add the unified `/rpc/hooks.ingest` endpoint for third-party hook ingestion while preserving existing provider-specific hook endpoints. Hook plugins now authenticate each developer locally through the browser callback flow and store a hooks-scoped key on the device.

### Patch Changes

- d7b8ec9: Gate the "click to reveal" secret action in Risk Events behind the `chat:read` scope. Users without `chat:read` now see flagged secret values as a non-interactive "Hidden" placeholder (with an explanatory tooltip) instead of a reveal control, and the page-level "Reveal all" toggle is hidden for them. The `chat:read` scope description in the role editor is updated to note that the grant also controls unmasking flagged secrets in Risk Events.
- 98de65f: mig: add session_capture_exclusions table

## 0.78.0

### Minor Changes

- 0d7ba58: Add outbound OAuth Client ID Metadata Document (CIMD) support to remote-session OAuth. A `remote_session_client` can now be created in CIMD mode via a dedicated `remoteSessionClients.createCimd` endpoint: Gram generates the `client_id`, hosts a public client metadata document at `/.well-known/oauth-client/{id}`, and sends that platform-canonical URL as the `client_id` on every outbound `/authorize`, `/token`, and refresh call, with no symmetric secret and `token_endpoint_auth_method=none`. Issuer discovery now parses and persists `client_id_metadata_document_supported`, which gates the createCimd endpoint. The document endpoint is pinned to the platform host (404 on custom domains) so a strict upstream AS only ever validates the canonical URL. New management surface: the `createCimd` endpoint, `client_id_metadata_uri` on the client view, and the issuer CIMD-support flag on the issuer forms/views.

## 0.77.0

### Minor Changes

- fc47698: Allow editing the permissions of system roles (`admin`/`member`) per organization, while keeping their name and description platform-managed. The Admin role is guarded against losing the `org:admin` permission to prevent org lockout. The roles tab is reworked: the whole role row opens the edit sheet (gated on `org:admin`), scope groups no longer auto-expand and show a description when collapsed, and the members column uses a new interactive member facepile (hover focus, click to view all members) that also replaces the facepile on the org home projects list. Adds Directory Sync (SCIM) info alerts on the team, roles, and identity pages explaining that members and roles are managed by the identity provider while SCIM is enabled.

### Patch Changes

- 8116a4c: Improved Codex shadow MCP enforcement so calls are checked against the session MCP server inventory.
- efe6163: Fix Cursor shadow MCP enforcement wrongly blocking Gram-hosted MCP servers when a shadow MCP risk policy is enabled — access is now decided by the server URL rather than requiring the agent to echo an internal identifier.
- c6ddf0e: Fixed the MCP catalog listing duplicate servers (count doubling) when loading more

## 0.76.0

### Minor Changes

- f04e8b0: Add a `chat:read` RBAC scope that gates access to other members' agent session transcripts. The `chat.load` endpoint and the dashboard agent-sessions list are scoped by `chat:read`: anyone can always read sessions they own (the handler grants owner access directly — no `chat:read` grant needed), while reading every member's session requires an unrestricted `chat:read`. The scope is not a default of any system role — not even `admin` — so it must be granted explicitly via a custom role. On the agent-sessions page, callers without `chat:read` see a banner noting they only see their own sessions (with a link to the roles page for org admins). Each dashboard session open is recorded in the audit log as a `chat_session:access` event. The scope is selectable in the role editor (Agent Sessions group) and the dev RBAC override toolbar.

## 0.75.0

### Minor Changes

- 0cd8e96: Add an agent type filter to the Agent Sessions page, populated from the agent sources actually present in each project's chats via a new `chat.listSources` endpoint.
- 7763a1b: Tool-call blocks are now durable, first-class entities with a stable `/blocks/<id>` URL and 👍/👎 feedback. When the risk engine blocks a tool call, the block is persisted and its reason is injected into the agent-facing response (Claude `PermissionDecisionReason`, Cursor `AgentMessage`, Codex `reason`) along with a link to the block page, so the agent can reason about the denial instead of hallucinating one. New session-scoped, org-admin-gated `getRiskBlock` and `submitRiskBlockFeedback` endpoints back an in-app `BlockDetailPage` (under `AppLayout`) and a slug-free redirect resolver for the agent's external link, with a "More Info" link from the Risk Events modal.

### Patch Changes

- 3464cb8: Show the assistant's creator as its owner. Assistants already recorded who created them; that attribution is now surfaced as a profile avatar (reusing the org-home member avatar treatment) on both the assistant card and the assistant setup page's overview panel. The owner resolves to one of three states: the creating member (avatar + name, full name on hover), "No owner" when the assistant was never attributed, or "Orphaned, no owner" when the creator is no longer a member of the organization. Backed by a new optional `created_by_user_id` field on the `Assistant` API type.
- a5d57cb: Fix the chat detail "Risky only" filter and rework search-within-thread. The filter previously showed nothing on threads whose findings sat on other transcript pages, and only worked for org admins via the separate risk-results endpoint. `chat.load` (risk_only) now returns `risk_seqs` — the seqs of the flagged messages — so the panel windows the full thread and filters on the authorized load (the toggle is shown only to org admins). Search now steps through every occurrence in document order — within a message's text and inside a tool call's arguments and output — with the active occurrence highlighted distinctly, instead of stepping per message and washing every hit the same colour.
- e13497f: Claude Code prompt correlation no longer stalls on high-volume sessions. Previously a chat with a large backlog of unlinked prompts could exceed the correlation time budget and fail entirely, leaving prompts unlinked from their telemetry; correlation now bounds its work and drains the backlog incrementally so prompts stay reliably linked.
- d3bad97: Shorten risk policy bypass ("Request access") links. The blocked-tool-call message now embeds a short cache-backed `rpbr2.<id>` token instead of a 1000+ char encrypted blob in the URL fragment. Links already issued in the legacy `rpbr1` format keep working until they expire.

## 0.74.1

### Patch Changes

- 24b41d9: Improve tool observability filter performance by returning hosted MCP server display names from telemetry filter options, allowing the logs and insights pages to avoid hydrating full toolset resources for server filter labels.
- 1751a59: Publish plugins straight from the plugin detail page. After adding or removing a server, or editing a plugin's metadata, a "Publish now" prompt offers a one-click republish — or opens the first-publish dialog for projects not yet connected to GitHub — so there's no need to return to the plugins list to re-publish. The detail page now also shows publish freshness: an "Unpublished changes" badge when the project's current plugin state differs from what was last published, or the last published time when up to date, alongside a durable publish button and a marketplace install banner.

  This is backed by new `up_to_date` and `last_published_at` fields on the `plugins.getPublishStatus` API, which compare the project's live plugin fingerprint against the fingerprint last pushed to GitHub. Both fields are absent when the project has no GitHub connection.

- bbdda53: Pinned chats: pin/unpin conversations on the /chat page. Pinned chats surface in a dedicated "Pinned" section above Recent Chats. Adds a `setPinned` chat API and a `pinned` filter on `listChats`, backed by the `chats.pinned_at` column.

## 0.74.0

### Minor Changes

- f479a1b: Org admins can now register a standalone `remote_session_client` directly from the Remote Identity Provider details page. A new `organizationRemoteSessionIssuers.createClient` endpoint creates a client under an existing issuer with no `user_session_issuer` attachments; the client inherits a project-specific issuer's project, or the admin names a project (downscoping) when the issuer is organization-level. The dashboard surfaces a `New Client` button on the issuer's Clients tab that opens a sheet supporting Dynamic Client Registration (when the issuer advertises a `registration_endpoint`) or manual `client_id` / `client_secret` entry.
- 9b85ddd: feat(telemetry): include the chat title on `listSessions` results (resolved from Postgres, batched per page) and show it in place of the chat id in the cost dashboard's session table

### Patch Changes

- 4f9b199: Project Assistant chats can now be renamed from the live chat view. The dock header shows the active conversation's title and lets you click to edit it inline. Manually chosen names are preserved — automatic, session-context title generation skips any chat a human has renamed (clearing the title re-enables auto-naming).
- 3298a99: Add hook event processing duration metrics for Claude, Codex, and Cursor hook traffic.
- 4a44fcb: Make the Claude hook shadow-MCP guard resilient to a missing SessionStart MCP inventory snapshot (DNO-286). The MCP inventory captured at SessionStart is now persisted to a per-session file, and the blocking PreToolUse hook replays it in its own payload so enforcement no longer depends on the server having cached the async SessionStart snapshot in time. The server prefers a payload-supplied inventory, writes it back to the cache so the telemetry path self-heals, and falls back to the cached snapshot (still failing closed) when neither is available.
- 9349794: fix(telemetry): match `listSessions` dimension filters per-chat instead of per-row so combining a user-directory filter (e.g. department) with `hook_source` no longer returns empty when those attributes live on different rows of the same chat

## 0.73.0

### Minor Changes

- ea9f56b: Gram Functions tool-call and resource-read POSTs now retry on a saturated runner's `429 + Retry-After` and Fly's `503` (both guaranteed before the function runs) instead of surfacing transient saturation as a hard failure, with jittered backoff to spread simultaneous retries and avoid a thundering herd. Transport errors that are transparently retried now log at `WARN` rather than `ERROR`, so recovered attempts no longer look like failures while the final unrecovered failure is still logged as an error.
- c1ef552: `remoteSessionClients` and the org-admin client views now source the `user_session_issuer` relationship entirely from the join table. The `RemoteSessionClient` result replaces the single `user_session_issuer_id` with a `user_session_issuer_ids` array (breaking), create/clone accept zero or more `user_session_issuer_ids` so a client can be created standalone, and a client's issuer attachments are now managed through the new `attachUserSessionIssuer` / `detachUserSessionIssuer` endpoints instead of `update`. No more reads or writes of the legacy `remote_session_clients.user_session_issuer_id` column.
- 4b45485: `chat.load` now returns a `totals` object with whole-generation trace-entry counts (`total`, `user_messages`, `assistant_messages`, `tool_calls`, `tool_results`, `risk_only`). Because the detail-sheet transcript is paginated, the filter bar previously derived its counts from the loaded page — showing e.g. "Showing 150 of 150 entries" on a 19k-message chat, and a risk count that disagreed with the (generation-scoped) risk-only transcript. The dashboard now renders these counts from the server totals. Totals are scoped to the returned generation so they stay consistent with the messages on screen.
- 1ba5adb: feat(dashboard): search within a chat thread. The chat detail sheet gains a find-in-conversation bar backed by full-thread server-side text search (`chat.load` `query` param returns the messages matching the query plus surrounding context, mirroring the risk-windowed view). Jump between matches with the prev/next controls or Enter/Shift+Enter (wrapping at the ends), Escape clears. The active match is highlighted bright yellow and the rest pale — across message text, tool names, and tool argument/output sections — and the tool holding the active match expands, collapsing again as you navigate away.
- 0d23d1f: Add `mcp_server_id` as an optional filter on the observability overview query surface (`getObservabilityOverview`), threaded through the ClickHouse telemetry builders, the Goa payload, and the logs platform tool. A single `mcp_server_id` scopes a fronting MCP server's activity across both remote-backed and toolset-backed sources.
- ef2f5ef: Add an organization-level observability mode that makes generated hook plugins fully non-blocking. When enabled, hooks only observe and report and can never deny or delay a tool call. Defaults off, preserving existing behavior. Toggle it from the organization logging settings.
- 6f3180d: chat.load now paginates a generation's messages by `seq` keyset (`limit`, `before_seq`, `after_seq`) and exposes each message's `seq` plus `has_more_before`/`has_more_after`. A new `risk_only` flag returns just the messages with active risk findings padded with surrounding context, grouped into contiguous `risk_segments` that can be expanded on demand. The chat detail sheet consumes this with a virtualized transcript (`@tanstack/react-virtual`, constant DOM node count regardless of how many pages are loaded) and infinite scroll (scroll up to load older messages, anchored so the viewport doesn't jump), and renders the risk-only view as expandable segments with load-above/below and gap-fill controls.
- 465ac0d: Function deployments now prefer the operator-set `memory_mib_override` / `scale_override` columns over the config-driven memory and scale, and carry those overrides forward across redeploys so they are not reset by a later customer deploy.
- a942a2a: Add a common webhook-trigger abstraction and use it to ship Slack, Linear, and GitHub webhook triggers. A new `HMACScheme` + `WebhookVendor` spec in `triggers/webhook.go` centralizes signature verification (HMAC-SHA256/SHA1, hex/base64, prefix, timestamped templates with replay window) and envelope assembly, so a new webhook source lands as a small vendor file describing its signing scheme, event types, and an ingest function. Slack is rebuilt on the abstraction (no behavior change); Linear (HMAC-SHA256 hex over the bare body, `Linear-Delivery` dedup, comments fold onto their parent issue's conversation) and GitHub (`sha256=`-prefixed hex, `X-GitHub-Delivery` dedup, PR/review/comment correlation onto the PR, pushes onto repo+branch) are added as new triggers. All three share the same default-deny event-type allowlist + CEL filter semantics.

### Patch Changes

- d6d459e: assistants now reap individual stopped runtime VMs once they've been idle for 14 days, instead of waiting for the entire assistant to fall silent for a week. Busy projects no longer accumulate orphaned per-thread Fly machines, and the next event on a dormant thread cold-launches into the same Fly app — keeping its IP and secrets.
- f0b8e05: Assistants now pick up MCP server additions and removals on the next turn instead of only on a fresh runtime bootstrap. The per-turn dispatch sends the current MCP set to the runner, which reconciles its live connections without recycling the VM. Previously a newly attached integration (e.g. GitHub MCP) stayed invisible to the running assistant until the runtime was restarted, leaving the model unable to use it or to invoke `mcp_force_reconnect` for it.
- 23000bc: Isolate Claude Code session identity per `session.id` when an OpenTelemetry Collector or gateway re-batches multiple sessions into one OTLP logs export, so a session is never cached or authorized with another session's `user.email` / `organization.id`.
- 84df8f5: Gram Functions tool calls now size their Fly concurrency limits to real execution capacity (so memory bumps no longer inflate the request cap), return a retryable `429 + Retry-After` when a runner is saturated instead of dropping the connection, and retry tool-call POSTs only on safe pre-response transport errors.
- 2fe346b: Public MCP and OAuth routes now start a fresh server-side trace per request and record the inbound W3C trace context as a span link, instead of adopting the client-supplied `traceparent` as the span parent. This stops third parties from merging unrelated requests into one trace or steering our trace ids, and drops client-supplied `baggage` on those routes before it reaches handlers. The trusted `/rpc` and `/admin` surfaces keep end-to-end parent-child trace continuity and their inbound baggage unchanged.
- b0002bc: The Challenge UI now suppresses challenges raised by users outside the organization. Previously, when a Speakeasy staff member impersonated a customer org their authz decisions appeared as challenge entries — and because internal users switch accounts frequently, these entries repeatedly cluttered the list. `access.listChallenges` and `access.listChallengeBuckets` now only return challenges whose principal is an active member of the organization or has no Gram user identity (e.g. API keys and external end-users); challenges from Gram users who are not members of the org are filtered out in ClickHouse so counts and pagination stay correct.
- d9604a2: fix(assistants): stop a single bad assistant turn from tearing down and recreating its runtime forever. Errors returned by a live runtime are now treated as terminal (and capped) instead of being mistaken for a dead machine, and a hard ceiling fails an event after repeated teardowns so a stuck event can no longer churn machines indefinitely.
- 3955c10: Better performance on tool logs page
- b968804: Exclude tools lists from registry list view to lean out the response size and make the catalog experience more reliable in flake-y network conditions
- 44acd27: Deleting a chat that backs an active assistant is now blocked and returns a conflict. Previously the chat could be soft-deleted out from under a running assistant, which broke the assistant's ability to load its conversation and could leave it silently wedged.
- e0da996: A chat that backs an active assistant now clears its soft-deleted state automatically when it receives another message, so an assistant whose chat was deleted out from under it recovers instead of staying wedged. Chats with no active assistant are left deleted, so this never resurrects a chat a user intentionally deleted.
- 081259c: Costs and session views now show a correct total token count for AI-coding sessions (Claude Code, etc.). These providers report input and output tokens but never emit `gen_ai.usage.total_tokens`, which previously made per-session and per-user totals read "0 tokens". The telemetry queries now derive the total from input + output when the provider omits an explicit total, while sessions that do carry one are unchanged.
- 9da601f: fix(assistants): stop assistant threads from getting stuck when a model response is cut off mid-tool-call. A truncated generation used to be saved with malformed tool-call arguments, which made the thread fail and retry forever (silent assistants, wedged cron digests). Such generations are now dropped at capture while the preceding messages are kept, so the thread stays usable.
- 6453492: fix(hooks): harden hook ingest against transient connection resets. Plugin hook senders now retry a dropped request with backoff instead of blocking the tool call or silently losing the event, and the server de-duplicates redelivered events so a retry is recorded exactly once across all coding assistants.
- 789beea: Improve failure handling and diagnostics for plugin and server-generated hooks.

  - The Cursor hook now fails closed (emits a `deny` with a readable reason) when Gram is unreachable or returns an error, instead of silently allowing the call and bypassing blocking policies. Only a `2xx` is treated as a decision; a `3xx` (e.g. an unfollowed redirect) now fails closed too.
  - Hook success is restricted to `2xx` across the Claude and Cursor hooks (previously `2xx`–`3xx`).
  - The Cursor hook surfaces missing credentials, accepts both `GRAM_HOOKS_*` and legacy `GRAM_API_KEY`/`GRAM_PROJECT_SLUG` env vars, and passes its API key via a mode-`600` curl config file instead of the command line.
  - The Claude hook now explains `mktemp` failures instead of blocking with an empty reason.
  - The MCP inventory payload is sent on stdin (`--data-binary @-`) instead of as a command-line argument, so large inventories no longer risk an `ARG_MAX` failure that silently drops telemetry.
  - The fire-and-forget MCP inventory and identity scripts gain an opt-in `GRAM_HOOKS_DEBUG=1` channel that reports why inventory or user attribution was skipped.

- 365542d: fix(hooks): clearer message when an MCP tool call can't be verified. The deny reason now tells you to restart Claude or run /reload-plugins instead of suggesting the session is still initializing, and includes an error code so you can tell why the call couldn't be verified.
- bb7592f: Add a nullable `match_config` JSONB column to `risk_custom_detection_rules`.
  Detection rules will evaluate this structured condition config instead of the
  single `regex` pattern; `regex` is retained (nullable) as a fallback until a
  later backfill+contract migration. Schema-only.
- 4576472: Rename the internal `mcpname` package to `toolref` and route the Codex hook's
  MCP tool-name attribution through `toolref.AttributeTool` instead of a
  hand-rolled `mcp__<server>__<tool>` split. No behavior change.
- 3ec3917: User sessions enhancements: facet filters (status, client, user, MCP server) on the User Sessions page; a sessions panel on each MCP server's Authentication tab; revoke via right-click and ⋮ menus with brand-themed status badges; and two read-only assistant platform tools (list_user_sessions, get_user_session).
- 3ec3917: Add user sessions feed: enrich the userSessions list API with issuer slug, client name, resolved subject identity, and a status filter; add a filterable User Sessions page (under the org Identity nav group) with revoke.

## 0.72.0

### Minor Changes

- 1cd0ff9: Add an organization administrator "Refresh now" action for remote sessions. The
  `organizationRemoteSessionIssuers` management service gains a `refreshSession`
  method that forces an upstream `grant_type=refresh_token` exchange on a single
  session regardless of its current access-token expiry, persists the rotated
  tokens, and returns the updated session. The shared refresh code path is now
  used by both the lazy MCP token-resolution path and this explicit admin action;
  the upstream token POST runs outside any database transaction. The
  `RemoteSession` type exposes a `has_refresh_token` flag (the encrypted token
  itself stays unexposed) so the dashboard Sessions tab can offer "Refresh now"
  only for sessions that can actually be refreshed. Operator-actionable refresh
  failures (an upstream rejection of the refresh token, an unreadable stored
  token, a missing token endpoint) surface as a bad-request with a clear "Unable
  to refresh: ..." reason and each refresh is recorded as a
  `remote-session:refresh` audit event.
- 442d05c: Codex sessions now report the user's configured MCP servers to Gram on session start, giving shadow MCP servers the same observability as Gram-managed ones and letting access approvals scope to the server URL.
- 7c8677b: Record `mcp_server_id` across `/mcp` runtime telemetry so MCP server activity can be sliced from either the remote or the fronting-server perspective.
- 596af3f: Add `telemetry.listSessions`, an org-scoped endpoint for listing cost-bearing chat sessions filtered by the same dimensions as `telemetry.query`.

### Patch Changes

- 783b5cc: Resolve multiple remote-session authorizations per user session issuer at the
  MCP runtime, keyed by remote session issuer, and enforce at most one client per
  (user session issuer, remote session issuer) at attach time. The runtime
  resolves a per-issuer token map and re-auths when any attached remote session
  is missing or invalid; an application-level attach guard plus a runtime
  invariant replace the database one_per_issuer index. Issuer-gated dispatch
  fails closed when it cannot route among multiple upstream tokens.

## 0.71.0

### Minor Changes

- 4b2f64c: Allow defining audiences when configuring policies.
- ec6d14c: Add an organization administrator UI for managing Remote Identity Providers
  (remote session issuers), their clients, and sessions across the organization.
  The `organizationRemoteSessionIssuers` management service gains an org-scoped
  admin surface: a combined listing of organizational and project-specific issuers
  with client counts and project names, drill-downs into each issuer's clients
  (with MCP server attachment counts), each client's attached MCP servers and
  sessions, authoritative delete pre-flight summaries, and write operations to
  update or delete issuers and clients, detach a client from an MCP server, revoke
  a single session, and revoke all of a client's sessions. Reads require `org:read`
  and writes require `org:admin`; destructive actions are audited, with a bulk
  revoke-all recorded as a single audit event.
- e594e20: Add a step to user session migrations that port existing client registrations from oauth proxy to user sessions

### Patch Changes

- 7c010e9: The Codex observability plugin install script now works on machines where the `codex` CLI is not on PATH: it probes well-known install locations, including the Codex desktop app bundle, before falling back to manual instructions. It also writes feature flags inside the `[features]` table instead of as root-level dotted keys, fixing a "duplicate key" config error on machines whose `config.toml` already has a `[features]` table, and cleans up dotted keys left behind by earlier versions of the script.
- 3b32954: Codex sessions now record the final assistant message at end of turn, matching Claude Code behavior.
- bcda11d: Upgrade the default assistant model to Claude Opus 4.7. The platform-managed Project Assistant, the assistant onboarding flow, and the onboarding system prompt's default recommendation now use `anthropic/claude-opus-4.7` instead of `anthropic/claude-sonnet-4.6`. Existing assistants are unaffected; only newly created assistants pick up the new default.
- b6aafce: increase graceful-shutdown drain window to 60s
- 2135280: MCP tool calls that return a JSON object now also include `structuredContent`, so clients can consume a parsed object instead of re-parsing the text result.
- 5ea8559: Fix the per-tool `mcp:connect` RBAC checks in the remote MCP proxy to use the `mcp_servers` id instead of the `remote_mcp_servers` id, so they resolve grants against the same resource as the server-level check and the toolset path.
- 0710154: Slack-connected assistants now decide whether a reply adds value before posting: ambient thread messages can be answered with silence, while @-mentions always get a reply. The `platform_slack_set_thread_status` tool accepts an empty status to clear the thread's loading indicator on silent turns.
- 32c4165: Unify Tool Logs across hosted MCP servers, shadow MCP servers, local tools, and skills.

## 0.70.2

### Patch Changes

- b8128f3: demote trigger webhook auth failures to warning

## 0.70.1

### Patch Changes

- f18da55: fix(slack): suppress the ingress "thinking" indicator for ambient events. Plain channel messages, reactions, and other passive Slack events that may end in a silent turn no longer light up the loading indicator, which previously stranded it until Slack's two-minute timeout. Only events the assistant always replies to (@-mentions, DMs, Block Kit interactions) show the indicator.

## 0.70.0

### Minor Changes

- 0d51b12: Assistant tool-call audit events no longer appear in the platform audit logs feed or its facets. They are surfaced instead on a new "Audit log" tab on the Assistants page, filterable by assistant, backed by new `subject_type` / `subject_id` filters on `auditlogs.list`.

### Patch Changes

- 0d51b12: Record an audit trail entry (assistant, thread, tool, scrubbed params) for every tool call made by an assistant runtime, covering both MCP toolset calls and platform toolset calls.

## 0.69.0

### Minor Changes

- 774367b: Assistant runtime VMs are now rolled onto new runtime images right after a deploy, while they sit idle, so the next conversation turn no longer pays the image upgrade cost.
- 6945807: Scheduled assistants now summarize their conversation history after every run, so long-lived schedules no longer accumulate unbounded context that slowed responses and risked hitting model limits. Interactive assistant threads (Slack, dashboard) also compact their history earlier, keeping long conversations responsive.
- 3dfffb6: Assistants now boot their runtime as soon as they are created, so the first message no longer pays the cold-start wait.
- 80b95db: Add risk exclusions: suppress false-positive risk findings by exact value, regex, rule_id, source, or presidio entity type, scoped per-policy or globally. Exclusions are applied going forward by the scanner and retroactively by a Temporal reconcile sweep that flags matching rows in `risk_results` (no presidio re-run); removing an exclusion restores the findings. Exposes `risk.exclusions.{list,create,update,delete}` on the management API.
- 430deac: Add tokens under management (TUM) billing for enterprise organizations. The billing page now shows enterprise orgs their TUM consumption for the active billing cycle against the contracted monthly allowance, replacing the self-serve usage meters. TUM counts token usage only from agent sessions Gram has stored non-metrics data for (chats, tool calls), excluding OTEL-forwarded token metrics from uninstalled users. Platform admins get an admin-only section on the billing page to set the contracted monthly token limit, an alert email (alerting to follow), and the billing cycle anchor day, backed by the new `usage.getTokensUnderManagement` and `usage.setBillingMetadata` endpoints and a `billing_metadata` table. Contract changes emit `audit_log.billing_metadata_event_v1` audit events.
- 430deac: Tokens under management is now computed from the new `chat_token_summaries` ClickHouse aggregate instead of raw `telemetry_logs`. The summary table buckets token usage and stored-session evidence per chat per UTC day and is retained for 2 years, so TUM remains accurate across full billing cycles and historical cycles stay computable after the 30-day raw telemetry TTL expires. A backfill script captures the raw data still within the TTL window.
- 430deac: The tokens under management endpoint now returns usage history: the trailing 12 billing cycles, each with a per-UTC-day breakdown. Chat qualification is evaluated per cycle, so daily points sum exactly to each cycle's TUM. The enterprise billing page renders this as a bar chart with day and billing-cycle granularity toggles, including a contracted-limit line in the cycle view.
- 0c7373d: Added unified Tools insights for hosted MCP servers, shadow MCP servers, local tools, and skills.

### Patch Changes

- 7ed5260: Return every published-project plugin to all org members from `agent.getPlugins`.

  The endpoint previously returned only plugins assigned to the caller's exact
  email or the org wildcard, so assignments via `role:`/`user:` principals never
  reached a device — and there is no UI to create assignments yet. As an interim
  step pending RBAC-backed assignment management, the per-principal assignment
  filter (and the `@principal_urns` query param) is dropped: every non-deleted
  plugin in the org's published projects is now returned to every org member.

  The supplied email is still validated so the request contract is unchanged, and
  the view's existing collapse handling keeps colliding-name and cross-org
  isolation intact. No schema change.

- 5294a58: Give each published project its own device-agent marketplace instead of
  collapsing an org to one.

  Previously `agent.getPlugins` derived the marketplace name from the org alone, so
  every project in an org computed the same name and all but one were dropped — and
  which one survived depended on alphabetical project-slug order, so a multi-project
  org could receive the wrong project's marketplace (its observability hooks then
  reporting to the wrong project). The view also ignored the per-project name
  override entirely.

  Marketplace names are now project-scoped: the org's default project (its oldest,
  by id ASC) keeps the bare `<org>-speakeasy` name it always had, and every other
  project gets `<org>-<project>-speakeasy`. The agent resolves each name exactly the
  way the publish path does — per-project override if set, else this default — so a
  device now receives every marketplace the org has published, each pointing at its
  own project. Names that still genuinely collide (e.g. two equal overrides) collapse
  deterministically to the default project.

  No schema change. Single-project orgs and every org's default project keep their
  existing name, so their installs don't churn; only non-default projects get a new
  name, and the automated generator rollout republishes them (their content
  fingerprint changes) so the published marketplace.json matches what the agent
  emits.

- 26855c3: Fix project-assistant thread titles all rendering as the assistant's name. New
  threads now get a unique title generated from the conversation's first turn.
- 2e738a7: Attribute message type + destructured tool name to LLM-judge evaluation.

  The judge now receives structured context — the message type (as an actor/role
  label), and for tool calls the destructured MCP server + function — instead of
  one ambiguous text field, so prompt-based policies can target message types,
  actors, and specific MCP servers/functions. Also: the chat-session risk view
  renders the judge rationale (instead of "llm_judge · llm_judge"), shows a
  tooltip when the annotation truncates, and drops the no-op "Create exclusion"
  action for judge findings.

  Hardens the judge against adversarial input: the policy and message are now sent
  as a single structured JSON payload framed as untrusted data, so a hostile body
  can't spoof prompt headings or steer the verdict via embedded instructions;
  oversized bodies are head+tail truncated before the call so a padded payload
  can't blow the model's context window into a fail-open allow; and multi-tool-call
  messages render each call with its own MCP attribution instead of an opaque blob.

- c5da8ff: Fix the prompt-based risk policy feature flag (`gram-prompt-policies`) being
  treated as disabled for orgs that enabled it via a PostHog group. The backend
  now forwards org/project group memberships when evaluating the flag, so
  group-targeted releases match server-side the same way they do in the
  dashboard — unblocking policy create/update and enforcement.
- d857151: Open prompt-based ("LLM-judge") risk policies to all message types.

  Previously the judge was hard-scoped to `tool_request` in both the realtime
  scanner and the batch analyzer, regardless of the policy's `message_types`. The
  judge now runs on whatever types a policy declares (`user_message`,
  `tool_request`, `tool_response`, `assistant_message`), and the policy form lets
  you choose them instead of locking to tool requests.

- 685c90a: Assistant runtime machines on Fly.io now retain access to private-network DNS, so traces export reliably to the OpenTelemetry collector.
- 91c6568: Fix shadow MCP access requests failing with a 403 ("different requester") when the request link was minted for an agent-reported identity that differs from the authenticated dashboard user (multi-domain orgs, duplicate accounts, or a shared block link). `access.shadowMcp.requests.create` no longer gates on the token's requester; org-match and project-membership checks remain, and approval stays org-admin gated.
- 9723f90: Replace the Slack assistant's rotating loading indicator with honest, single-phrase status.

  The thread indicator no longer cycles through a fake "Routing… → Calling tools… →
  Composing…" pipeline. On ingress it shows just "Routing…", and once the assistant is
  running it reports what it's actually doing through the set-thread-status tool — one
  phrase at a time, updated as the work progresses. The tool now also instructs the
  model to phrase the status mid-sentence (Slack renders it after the app's name) and
  pins the indicator to the status text when no loading message is given, instead of
  letting Slack rotate its own generic defaults.

## 0.68.0

### Minor Changes

- c409a84: Assistant runtimes can now export agent traces (turns, tool calls) over OTLP
  to any OpenTelemetry-compatible backend such as Sentry, Datadog, or Honeycomb.
  Export is enabled by configuring an OTLP endpoint for assistant runtimes, with
  gRPC and HTTP transports supported; traces are tagged with the assistant and
  project they belong to.
- bedfe84: Add backend risk policy bypass request workflow support for the risk-owned request URL flow, backed by current-state request records and principal grants.
- 1dda609: Add prompt-based (LLM-judge) risk policies. Risk policies gain a `policy_type` discriminator (`standard` | `prompt_based`) plus `prompt` and `model_config` fields. A new `llm_judge` evaluation is wired into the realtime enforcement scanner (scoped to tool-call messages) and the batch analyzer, with findings flowing into `risk_results`. The feature is gated behind the `gram-prompt-policies` flag.
- cc9d8ee: Add optional `name` (display name) and `logo_asset_id` to remote session issuers across both the project-scoped (`remoteSessionIssuers`) and organization-scoped (`organizationRemoteSessionIssuers`) services. On create, `name` is trimmed and stored as NULL when empty; on update it follows the same three-state semantics as the nullable endpoint fields (omitted keeps, empty string clears). `logo_asset_id` is set-only for now (no clear path, no upload UI yet). The dashboard renders the display name as the primary label with the issuer URL as the secondary line, exposes an optional Display name input on the attach and modify sheets, and renders a logo when one is present. On the attach sheet the Display name auto-derives from the Issuer URL hostname until the operator edits it, matching the existing Slug behavior.

### Patch Changes

- 06b1f0d: Add generic access webhook event names for audit logs. Shadow MCP approval requests now emit `audit_log.access_request_event_v1`, and access rules emit `audit_log.access_rule_event_v1`; the previous Shadow MCP-specific event names remain in the webhook catalog with deprecated descriptions for compatibility.
- ba8bdd4: Direct assistant MCP authentication prompts to the assistant's owner instead
  of whoever happened to trigger the assistant. Slack onboarding now records the
  owner's Slack identity in the assistant's instructions, runtime guidance
  delivers OAuth links to the owner (ephemeral or DM) and tells anyone else that
  the owner has to complete the connection, and prompts shown when the owner is
  unknown now say explicitly that authentication is for the owner — so an
  unexpected auth message is no longer mistaken for a failed setup.
- 9d59f83: Assistants now connect to all of their MCP servers in parallel when a thread
  starts, so startup time no longer grows with the number of servers and one
  slow or unreachable server cannot stall the rest. Connection attempts are
  bounded by connect and handshake timeouts, so a hung server fails fast instead
  of blocking the assistant.
- 9a78d97: Default the device-agent command list in the generated observability plugin
  `identity.sh` to `speakeasyd`, the binary the daemon actually ships as. The
  previous default (`device-agent,speakeasy-device-agent`) never resolved on a
  standard install, so identity enrichment was skipped and hook events reached
  Gram anonymously (no `user_email`). The fix applies to the Claude Code, Cursor,
  and Codex plugin templates. Installs that still use a differently-named binary
  can override via `GRAM_DEVICE_AGENT_COMMANDS`.

## 0.67.0

### Minor Changes

- 489f7fe: Support publishing Remote MCP-backed `mcp_servers` to collections alongside toolset-backed servers. `collections.attachServer` / `collections.detachServer` accept either `toolset_id` or `mcp_server_id` (exactly one), `collections.create` accepts `mcp_server_ids` in addition to `toolset_ids`, `collections.listServers` returns both backends merged by publish time, and `ExternalMCPServer` exposes `mcp_server_id`. In the dashboard, the Publishing section, the create-collection form, and the collection detail edit-servers picker all offer Remote MCP-backed servers, and the Remote MCP server settings page gains a Publishing section.
- ee1c922: Remove the `value_hash` field from environment entries. It was documented as a way to identify matching values across environments, but every code path computed it from the already-redacted display value (`val[:3] + "*****"`), so it collided for any two values sharing a 3-character prefix and never reliably identified matching values. The only dashboard consumer grouped by it, and because colliding values also render identical redacted strings, the grouping was never observable. Replaced the dashboard's value-hash grouping with direct per-environment value tracking and dropped the field from the API surface.

### Patch Changes

- de92585: Order and filter agent sessions by their latest persisted chat message instead of original session creation time, and show that activity time in the dashboard sessions list.
- c6eb5e8: Stop logging client cancellations (`context.Canceled`) as 500 server faults. When an HTTP client disconnects mid-request, `oops` now detects the cancellation at the error boundary, logs it at info level (no error log, no errored span, no exception event), and maps it to HTTP 499 instead of a 500 fault. Detection requires both a `context.Canceled` cause and a canceled request context, so server-initiated cancellations (e.g. graceful shutdown) and application-initiated cancellations (e.g. an `errgroup` or an explicitly cancelled derived context, whose parent request context is still live), along with `context.DeadlineExceeded` and all other errors, keep full error severity.
- ca3dd21: Export OTel metrics as delta temporality for Datadog. The exporter previously defaulted to cumulative temporality, which forced the per-node Datadog Agent to do a stateful cumulative-to-delta conversion that corrupted counter values in our horizontally scaled deployment. Counters now emit delta at the SDK (UpDownCounters stay cumulative), making each pod self-contained and the Agent a pass-through.
- cfd120a: Removed the deprecated standalone Slack app feature. The dedicated Slack app pages, their backend endpoints, and the associated event-handling workflow have been retired. Slack continues to work through assistants and triggers, which is the supported path.
- 5ba126c: Slack-triggered assistants now show a native "is thinking…" loading indicator on the thread the moment a message comes in, so there's immediate feedback during the wait instead of silence. The assistant can update the status as it works, and it clears on its own as soon as the reply lands.
- c3a7c13: Disable "Give Access" button while challenge resolution is pending.

## 0.66.0

### Minor Changes

- ba4f20c: Add backend risk policy bypass request workflow support for the risk-owned request URL flow, backed by current-state request records and principal grants.
- 77715a2: Grant the project's managed assistant (the dashboard Project Assistant) the full observability and AI Insights tool catalog the old client-side copilot had. It can now search and inspect activity (`search_logs`, `search_tool_calls`, `search_chats`, `search_users`), pull project- and user-level metrics and overviews (`get_project_metrics_summary`, `get_user_metrics_summary`, `get_observability_overview`, `list_attribute_keys`), list and load chats (`platform_list_chats`, `platform_load_chat`), enumerate the organization's user directory (`platform_list_organization_users`), summarize risk findings without exposing secret content (`platform_list_risk_policies`, `platform_list_risk_results_for_agent`, `platform_list_risk_results_by_chat`, `platform_get_risk_policy_status`), and fetch deployment logs (`platform_get_deployment_logs`). Scoped to the managed assistant's platform toolset, so other assistants are unaffected.
- 5d59ae9: Support adding Remote MCP-backed `mcp_servers` to plugins alongside toolset-backed servers. `plugins.addPluginServer` accepts either `toolset_id` or `mcp_server_id` (exactly one), `PluginServer` exposes `mcp_server_id`, and `display_name` is now optional (defaulting to the backing toolset or mcp_server name). Plugin bundle generation resolves the preferred endpoint for mcp_server-backed servers (custom-domain over platform, then oldest) and emits them as OAuth HTTP servers with no static auth header. In the dashboard, the plugin add-server picker and server cards offer and render Remote MCP-backed servers (gated on the `gram-remote-mcp` feature flag).

### Patch Changes

- edd6834: Give the managed (Project) Assistant temporal grounding by stamping each dashboard turn with its timestamp. `dashboardAdapter.DecodeTurn` now adds a `Timestamp: <RFC3339 UTC>` line to the turn's `<message-context>` envelope, sourced from the event's immutable `created_at`. This restores the relative-time anchoring the old AI Insights sidebar had ("errors since Monday") but does it per-turn and append-only — it rides on the user message instead of the cached system prompt, so it stays fresh across long-lived sessions without busting the prompt cache, and re-decoding on retry/replay is byte-stable.
- 9703d10: Use device-agent identity in generated and checked-in observability hooks when available, while preserving existing hook attribution fallbacks when the daemon is missing or not running.
- 4f289ec: The Project Assistant no longer adds all of a project's MCP servers when it's first set up. A new Project Assistant now starts with only its built-in and platform tools; admins attach the project MCP servers they want it to use.
- 47f6d68: Drop a much larger class of Presidio `IP_ADDRESS` false positives. The filter now consults a unified catalog covering IANA-reserved space (RFC1918, loopback, link-local, multicast, CGNAT, documentation, 6to4 deprecated, class E, benchmarking, this-network, limited broadcast), well-known public DNS resolvers, common placeholder IPs, IPv4 `/8` network addresses and sparse IPv6 shapes, plus a cloud / CDN / managed-hosting bucket resolved against an embedded DB-IP ASN snapshot. On the production sample used to size this change (8,391 events) the new catalog suppresses about 80% of IP findings vs. ~10% under the previous filter.
- fb3f0ca: Strip `<message-context>` source-adapter framing from chat messages before generating thread titles. The framing (EventID/UserID lines, MCP auth events) is needed by the runner for replay but is noise for title generation — left in, the title model fixated on the boilerplate and produced the same generic title for every project-assistant thread.

## 0.65.0

### Minor Changes

- 9565e61: The public `/mcp` handler now supports filtering exposed tools by variation tag via the `?tags=` URL query parameter (comma-separated, OR/union). Tool variation overrides are resolved from the MCP server's or toolset's configured tool variation group, falling back to the project default.
- 69d8cdb: Add read-only tool filtering visibility on the MCP details page Tools tab. New `mcp:read`-scoped `listToolFilters` methods on the `toolsets` and `mcpServers` services resolve the effective tool variations group (`mcp_servers` then `toolsets`) and return the available filter scopes (tags) with their member tools plus the tools excluded from all filters, mirroring the runtime `?tags=` behavior. The dashboard Tools tab renders a scopes panel above the tool list when filtering is enabled, with per-tag tool membership and a tag chip that filters the list below.
- 526bb14: Project Assistant turns sent from the dashboard now run under the sender's user identity instead of the user who first enabled the assistant for the project. MCP tool calls, audit attribution, and any per-user RBAC inside a turn reflect the user who actually sent the message. Non-interactive sources (cron, wake), Slack-sourced turns, and system-initiated MCP-auth resumptions continue to run under the assistant's creator.
- e39ea7e: The dashboard Project Assistant now reads its conversation straight from the chat service instead of a separate mirror. `assistants.sendMessage` takes an optional `chat_id` to continue a conversation (from `chat.list`), or omits it to start a new one — the server mints and returns the chat id. The redundant `assistants.listMessages` endpoint is removed; clients poll `chat.load` for the assistant's replies, which now surface as plain assistant messages.
- cdf7772: Add `POST /rpc/assistants.ensureManagedAssistant`: returns the project's built-in Project Assistant, provisioning it (idempotently) on first access so the dashboard sidebar can resolve it out of the box. Gated by project read access. Also renames the managed assistant to "Project Assistant for {project}" to match the dashboard's "Project Assistant" branding. Foundation for the AGE-2631 sidebar cutover.
- 4feb400: Add the enterprise onboarding wizard at `/<org>/setup` that walks new orgs through five steps end-to-end: SSO setup via WorkOS, directory sync, publishing a private plugin marketplace to GitHub, instrumenting each agent platform (Claude Code, Claude Cowork, OpenAI Codex, Cursor) with the org's marketplace and observability plugin, and confirming traffic is flowing.

  Includes:

  - New `Create Plugin Marketplace` step that wraps the same GitHub publish flow as the Plugins page, with a typeahead-driven GitHub-user picker for collaborator access (replaces the old comma-separated input).
  - `Instrument Agents` step that surfaces per-platform setup instructions with auto-generated API keys, marketplace URL / repo URL / plugin slug substitution, eligibility gating (Claude Teams/Enterprise check), and platform-specific screenshots. Coming-soon entries for GitHub Copilot, Gemini, Glean, and AWS Bedrock are rendered as a half-width muted grid and excluded from the configured/total count.
  - Wizard resume logic backed by `organizations.getOnboardingStatus` and `plugins.getPublishStatus` — reloading lands on the deepest known-incomplete step instead of step 0.
  - `organizations.sendEnterpriseAdminOnboardingEmail` endpoint and a super-admin "Onboarding" tab for dispatching the enterprise-admin invite email (Loops template `cmpqyxnzl00hj0jwtkibhyjdz`), which deep-links recipients into the active org's wizard.
  - `organizations.verifyOnboardingHooksSetup` polling endpoint that surfaces recent hook events from ClickHouse for the `Confirm Traffic` step.
  - Wizard chrome: header with Docs / Get Support (Pylon) / Go to Dashboard buttons, footer with the moonshine ThemeSwitcher, and a project-slug query-string override on the SDK provider so the wizard can hit project-scoped endpoints from org-level routes (falls back to the `default` project when unset).

- 51fadba: Make the generated marketplace name configurable per-project. Adds `plugins.getMarketplaceSettings` and `plugins.updateMarketplaceSettings` on the management API plus a Marketplace settings dialog in the Plugins tab. The default is now `<org-slug>-speakeasy` (previously `<org-slug>-gram`); the org-slug prefix keeps defaults unique across customers so end users installing from two Gram marketplaces don't collide. Saving an override on a project that already has a published marketplace auto-republishes the new manifest to GitHub. References to "Gram" in the generated README, plugin descriptions, and hook scripts are rebranded to "Speakeasy"; URLs, env-var names, and HTTP header names are unchanged.
- 51fadba: Add the `project_marketplace_settings` table to hold per-project marketplace configuration. Schema-only change; the table is consumed in a follow-up PR that exposes a configurable marketplace name on the plugins management API.

### Patch Changes

- 4856d7e: Preserve a configured Authorization header for external MCP passthrough tools instead of overwriting it with the gating OAuth token.
- 938c251: Add the `platform_dashboard_send_message` egress tool so a dashboard assistant can deliver its reply to the conversation log: it resolves the target chat from the assistant principal's thread id and appends an `assistant` row to `assistant_dashboard_messages`. The user's turn is recorded as a `user` row at ingest, atomically with the thread event (idempotent on retry). Assistant-agnostic and keyed by the configurable correlation id. Foundation for AGE-2631.
- 622cc7b: Fix `organizations.getOnboardingStatus` returning 500 in production by switching the WorkOS connection/directory lookups to the official WorkOS Go SDK (`sso.Client`, `directorysync.Client`). The previous raw-HTTP wrapper used the wrong path `/directory_sync/directories` (the correct WorkOS endpoint is `/directories`), which the type system could not catch.
- fe4f5d2: Use a non-empty inviter fallback for organization invite emails when the inviter's stored display name is blank, preventing Loops from rejecting invites that require `inviter_name`.
- 51c6acc: Add safe instrumentation for issuer-gated MCP OAuth registration, token exchange, and revocation flows to improve Datadog debugging of client credential and grant failures.

## 0.64.0

### Minor Changes

- 55a25ac: Add management APIs and dashboard UI for enabling and configuring MCP server tool filtering via tool variation groups.

### Patch Changes

- 8f3591d: resolve /mcp/<slug> OAuth flow handlers via mcp_endpoints with toolset fallback
- a1f25dc: Prepare RBAC grants for issuer-gated private remote MCP servers so `tools/list` and `tools/call` no longer fail for RBAC-enforced callers. Previously the issuer-gated path skipped grant preparation, causing the proxy's `mcp:connect` interceptors to reject the request with a missing-grants error and return zero tools.
- 13551ec: Add the `assistant_dashboard_messages` table — the user-visible conversation log for the AI Insights sidebar (user messages + the assistant's delivered replies), kept separate from the raw `chat_messages` transcript. Keyed by chat with a monotonic `seq` for incremental polling. Foundation for AGE-2631.
- 3011492: Add an endpoint for a dashboard user to send a message to an assistant. The reply is delivered asynchronously — the response returns the chat to poll for it. The caller chooses the conversation thread via a correlation key (send the user id for one continuing thread per user, or a fresh value to start over), and can pass an idempotency key so a retried send doesn't enqueue the message twice.
- 1078e46: Add an optional `user_id` filter to the risk events list. The Risk Events page now exposes a "User contains..." search box that filters findings by the chat's external user id (case-insensitive substring match), alongside the existing policy and rule filters.
- 3eaa1cf: Add `message_types` to risk policies so admins can target enforcement and batch scanning to user messages, tool requests, tool responses, or assistant text.

## 0.63.0

### Minor Changes

- b20bb88: Wire `organization_id` into remote session issuers and expose a new `organizationRemoteSessionIssuers` service to manage organization-level remote session issuers
- 0653bf4: Add `agent.getPlugins` management API method consumed by the Speakeasy device agent. The endpoint accepts an `email` query parameter, resolves plugin assignments for that email plus the `*` wildcard within the caller's org, and returns the published plugins as Claude Code marketplace + plugin references (drops directly into Claude Code's `extraKnownMarketplaces` and `enabledPlugins` settings). Authenticates with an org-scoped API key carrying the new `agent` scope.

  Adds `agent` as a selectable scope on the existing API Keys page so admins can mint these tokens from the same place every other scope is minted.

  Adds `email` as a first-class principal URN type (`urn.PrincipalTypeEmail`) so admins can assign plugins by email address. Existing `user:` and `role:` URNs are unchanged; the wildcard `*` is now exported as `urn.PrincipalWildcard`.

### Patch Changes

- 91e166d: Add an employee data-flow graph endpoint and dashboard visualization for workforce observability.
- 2ca1372: MCP install pages no longer ask for a GRAM API key on private servers whose identity is delegated to a `user_session_issuer` (the newer OAuth scheme). Previously `resolveSecurityMode` only recognized the legacy `oauth_proxy_server_id` / `external_oauth_server_id` fields, so an issuer-gated private server fell through to the Gram-key prompt even though OAuth handles authentication. The check now also honors the `user_session_issuer` on the toolset and on the bridging `mcp_server`, matching the public serve path.
- 827615b: Add managed-assistant provisioning: `EnableManagedAssistant` / `DisableManagedAssistant` / `GetManagedAssistant` toggle a project's platform-managed assistant (AI Insights sidebar). Enabling creates the assistant with the ported Insights prompt and all MCP-reachable project toolsets attached and records the `project_managed_assistants` mapping; disabling tears both down. Idempotent and race-safe. Foundation for AGE-2631.

## 0.62.2

### Patch Changes

- 50cfe28: Remote OAuth client lookups no longer surface clients whose bound user session issuer lives in a different project or has been soft-deleted. The legacy `user_session_issuer_id` fallback path now scopes both the client and its user session issuer to the request's project and excludes soft-deleted clients, remote issuers, and user session issuers — matching the join-table read path. In practice this is a no-op for existing data (no production rows are in that state); it closes the gap going forward.
- 9b8f59a: resolve /mcp well-known OAuth metadata via mcp_endpoints with toolset fallback
- 585578b: Retry chat completions when the upstream model returns an empty response, and report the upstream details when it still fails, reducing transient playground and chat errors.

## 0.62.1

### Patch Changes

- d7c9904: New assistants default to 5 concurrent warm runtimes (was 1) and a 60-second warm TTL (was 300s) so they handle bursts without queueing while letting idle runtimes reclaim resources faster. Existing assistants keep their saved values.
- e8f7b31: Route telemetry-only Codex observability hooks through a shell background wrapper instead of Codex's unsupported async hook flag.
- ce35930: Removed the FreeTierReportingUsageMetrics activity from the CollectPlatformUsageMetricsWorkflow workflow since it is no longer a requirement to report on free tier usage.

## 0.62.0

### Minor Changes

- a00e7aa: serve mcp_endpoints/mcp_servers from /mcp/{slug} with fallback to the legacy toolsets lookup
- 6039fe5: Add `risk.customRules.suggest` endpoint that calls OpenRouter to turn a one-line description ("what do you want to detect?") into a prefilled custom detection rule. The dashboard's New Custom Detection Rule sheet now opens on a single textarea, calls the new endpoint, and lands the operator in the editable review form with the suggested rule_id, title, description, regex, and severity.
- 6039fe5: Add a rule playground: from the Detection Rules detail sheet, the operator pastes a sample into a textarea and the dashboard calls the new `risk.rules.test` endpoint which dispatches to the same scanner code (gitleaks, Presidio, prompt-injection, regex) the worker uses. The response is a list of `TestDetectionRuleMatch`es mirroring the runtime risk_result shape.

  Drop the severity-override UI from the rule detail sheet. The override edit / reset affordances will return in a follow-up PR; default severity continues to render as a row badge for context.

- 05805bb: Add management APIs for Shadow MCP approval requests and access rules.

### Patch Changes

- 7fe4787: Svix app portal now correctly grants full capabilities to org admins and read-only access to non-admin members.
- e60b876: Updated the create portal session endpoint for svix webhooks to request all capabilities for admins explicitly. Previously it was specifying an empty slice of capabilities, which appeared to result in a read only session.
- 72ccf7b: Fixes login journey for allowed orgs
- 1c428e4: Enforce Shadow MCP Access Rules at runtime, allowing approved Access Rule exceptions while preserving existing block policy behavior.

## 0.61.0

### Minor Changes

- 37158f0: ingest tags declared on Gram Function tools (top-level `tags` on the manifest and `tags?: string[]` on the TS framework `ToolDefinition`) and expose them through the management API; the playground tool editor now opens for function tools the same way it does for HTTP tools
- 50ab453: Add SSO and SCIM feature flags with WorkOS event sync. Admin settings now includes product feature toggles for SSO and SCIM. The Identity page shows connection status and gates configure buttons on these flags. Team page invite button is disabled when SSO is active. WorkOS event processing now handles all SSO connection and SCIM directory sync lifecycle events.

### Patch Changes

- 4a65626: Tag the assistant runtime image with a content hash so deploys that don't change the runtime image sources reuse the existing fly machines instead of recycling them on every commit.
- 1871808: Fix the triggers page failing to load whenever a wake trigger has fired or been cancelled. The triggers list response advertised a status enum of `active | paused`, but wake triggers transition through `fired` and `cancelled` too, so the dashboard's response validation rejected the payload and surfaced a generic "Response validation failed" error. The status enum now includes all four states, and the triggers page renders distinct badges for fired and cancelled triggers instead of mislabelling them as "Paused".

## 0.60.0

### Minor Changes

- 95a8f12: add `remoteMcp.discoverProtectedResourceMetadata` endpoint that probes a remote MCP server for an RFC 9728 OAuth Protected Resource Metadata document server-side under `guardian.Policy`, since external resource servers are unlikely to allowlist the Gram dashboard origin via CORS; follows RFC 9728 §3.1 path-style + origin-style discovery and returns typed unavailability codes with backend-composed user messages

### Patch Changes

- 23d2150: expose tags on tool variations and add a tags row to the playground tool editor for HTTP tools, with chip input, base-source quick-add, override indicator, and reset-to-source affordance
- 9afce8d: Derive org IDs as deterministic UUIDv5 from WorkOS org ID during Register and auto-provisioning, replacing the previous `"org_" + random UUID` format which was not a valid UUID.

## 0.59.0

### Minor Changes

- 5f4c259: Add admin API endpoints for managing organizations and OAuth/OIDC configuration, protected by a dedicated admin security middleware. Includes a mock OIDC server for local development and testing.
- 0c431a0: initial MCP resource method interceptors
- 8e247f9: Chat loading is now paginated by generation, returning one generation per request. The chat detail panel fetches older generations in parallel until the full transcript is assembled, so long-running sessions no longer stall on the initial fetch.
- b58bf0f: Adds an org-level AI Integrations product surface with Cursor as the first provider. Organization admins can connect a Cursor Admin API key from org settings, and an hourly Temporal workflow polls Cursor for token and cost usage events and writes them into ClickHouse `telemetry_logs` so the dashboard shows Cursor usage and cost alongside Claude Code data. The dashboard cost copy is updated to reflect Cursor and Claude Code coverage, and the employee detail page now shows cost beside total tokens.
- ed12a35: Add multiple role support to the RBAC system. Users can now be assigned multiple roles simultaneously, replacing the previous single-role assignment model.
- 3b8bfb4: Adds `risk.results.listForAgent` — a redacted variant of `risk.results.list` for AI assistant / MCP consumption. The new endpoint returns the same fields as `listRiskResults` but replaces the `match` field with `match_redacted`, an opaque token of the form `<redacted len=N sha=XXXXXXXX>` where `N` is the byte length and `XXXXXXXX` is the first 8 hex characters of `sha256(match)`. Identical secrets produce identical fingerprints so agents can dedupe leak counts without ever seeing secret content.

  `shadow_mcp` findings pass `match` through verbatim because the value is a server URL or stdio command identifier (already shown unmasked in the dashboard), and exact byte positions are coarsened to a single `position_known` boolean to remove reconstruction signals.

  The dashboard's AI Insights sidebar gains risk-aware suggestions on the Security Overview and Policy Center pages, plus a system-prompt rule that bars the assistant from echoing `match_redacted` values verbatim.

### Patch Changes

- 9d6ba7b: `/rpc/telemetry.getObservabilityOverview` now accepts an optional `remote_mcp_server_id` filter so callers can scope summary, time-series, and per-tool breakdown metrics to a single Remote MCP source. Combinable with the existing `toolset_slug` filter.
- 9d6ba7b: `/x/mcp` tools/call traffic now writes a structured row to ClickHouse `telemetry_logs` per invocation, mirroring the existing `/mcp` emit. The row carries `gram.remote_mcp_server.id` and `gram.tool.name` attributes so the Source Activity panel for a Remote MCP source can filter telemetry by the originating remote server. Emission is fire-and-forget so ClickHouse latency does not appear in tool-call tail latency.
- fae81e1: Public-MCP `/authorize` accepts a new `requireUserIdentity=1` query parameter that forces the caller through the IDP so the resulting session is bound to a user subject rather than an anonymous one. Without the parameter, public-toolset `/authorize` continues to mint an anonymous subject regardless of ambient cookies or Bearer tokens. Callers from outside the endpoint's organization receive a 403 from the IDP callback — public toolsets that need cross-organization access should omit the parameter and use anonymous sessions.

  The assistant runtime sets the parameter when initiating MCP authorization flows against Gram-served endpoints so subsequent tool calls can be attributed to the user. Foreign (non-Gram) authorization endpoints discovered via `.well-known/oauth-authorization-server` do not receive the parameter.

- d4ab97a: Assistants are now instructed to treat OAuth/MCP authentication as owner-only and to avoid pre-emptively prompting for auth on toolsets they have not yet needed.
- 508aef1: Always emit the `result` field in JSON-RPC success responses from the MCP server. Empty-result handlers (notably `ping`) previously sent `{"jsonrpc":"2.0","id":N}`, which violates JSON-RPC 2.0 and the MCP spec. Cursor's MCP SDK rejected those frames with `invalid_union` zod errors and dropped the transport to a failed state after each keep-alive ping.
- 20706f4: Make the assistant-runtime reaper resilient to Fly Machines API calls that hang on missing machines. Each Destroy/List call is now bounded by its own timeout, and the Temporal janitor activity uses a heartbeat for liveness rather than relying on a short overall timeout that turned tombstone-machine hangs into elevated workflow-failure alerts.

## 0.58.0

### Minor Changes

- d755880: Assistants spec panel now has a "Sessions" quick link that opens Agent Sessions filtered to that assistant.

## 0.57.0

### Minor Changes

- 3db9f30: Deleting a custom domain now soft-deletes every `mcp_endpoints` row registered under it across all projects in the org, emits one `mcp-endpoint:delete` audit event per cascaded row, and the dashboard delete-confirmation modal previews the impacted endpoints via the new `/rpc/domain.listMcpEndpoints` endpoint.
- 3531836: Add a nullable `audience` column to `remote_session_clients` and surface it on the remoteSessionClients management API. When set, the upstream OAuth dance attaches the `audience` parameter to the authorize redirect, the authorization-code → token exchange, and every refresh-token request; when unset the parameter is omitted entirely.
- 3531836: Add a nullable `scope` column to `remote_session_clients` and surface it on the remoteSessionClients management API. When set, the upstream OAuth dance requests these scopes instead of echoing the issuer's full `scopes_supported`, which avoids over-granting Gram access on providers that advertise broad scope sets.
- 3452d17: Cron triggers now accept an optional `note` field, matching wake triggers. The note is included in every scheduled tick the assistant sees, letting one assistant carry multiple cron triggers with distinct per-schedule steering (e.g. "run daily digest" vs "check deploy status").
- 12a0fa3: Add risk overview summary metrics, charts, and trend data for recent policy findings.

### Patch Changes

- 4f00967: Fix token graph blanking when filtering by agent type on /insights/costs. Claude Code usage metrics were missing the hook_source attribute, causing the filter to return no data for non-cursor agents.
- 12a0fa3: Add risk overview summary metrics, charts, and trend data for recent policy findings
- 35a7938: Improved server names in hooks logs. Improved UI for inspecting indiivudal logs
- bf85fad: Slack-triggered assistant chats now open a fresh assistant thread for each top-level message instead of folding distinct conversations onto a single per-channel thread. Top-level Slack messages and DMs used to share one Gram thread (and one Fly runtime) per channel, so unrelated users' messages bled into the same context window.
- 99d3d7f: Assistants on Slack now surface MCP OAuth re-auth via an ephemeral Block Kit button instead of dumping the raw URL into the thread, so only the user that needs to authenticate sees the prompt.

## 0.56.0

### Minor Changes

- 978d13f: Integrate `/x/mcp` with `mcp_servers.user_session_issuer_id`. The `mcpServers.create` and `mcpServers.update` management endpoints now accept an optional `user_session_issuer_id`, and `McpServer` carries it on read. When set on an `mcp_server`, `/x/mcp` requests are issuer-gated: callers without a valid Authorization receive 401 + `WWW-Authenticate` pointing at `/.well-known/oauth-protected-resource/x/mcp/{slug}`, and the full OAuth surface — dynamic client registration, authorize, IDP callback, consent, token, revoke — is mounted under `/x/mcp/{slug}/...` against the same JWT machinery `/mcp` uses, with audience bound to `urn.NewUserSessionIssuer(...)` so tokens stay portable across toolset-backed and remote-backed servers under the same issuer. Both well-known metadata routes under `/x/mcp` now return the issuer-gated metadata shape for any addressed `mcp_server` with an issuer set, including remote-backed servers (previously 404). The `/oauth/proxy-register` DCR helper now also registers `<server>/x/mcp/remote_login_callback` so remote-OAuth `mcp_servers` reached via `/x/mcp/{slug}/connect` can complete the upstream callback against the same upstream client registration.
- 9aa2fed: Assistants can now authenticate with OAuth-protected MCP servers. When a configured MCP server requires user authentication, the assistant relays the authorization link through an available output tool; once the user completes authentication, the assistant reconnects and continues its task.
- 0ef489c: Slack assistants can now manage the full message and channel lifecycle: edit, delete, and ephemeral messages; pull permalinks; open DMs; create, join, leave, invite, archive, and rename channels; manage pins, bookmarks, usergroup membership, reminders, file uploads, canvases, and presence/DND. Closes the previous gap where assistants could read Slack but barely write to it.

### Patch Changes

- 4f16ea3: Chat completions no longer generate hidden reasoning tokens. Previously, OpenRouter could route requests through models that produced reasoning output Gram discarded before storage — yet still billed. The proxy and every internal completion caller (chat title generation, Slack agent loop, risk policy naming, structured object completion) now explicitly disable reasoning, eliminating that silent cost without changing observed behavior.
- 11d0b70: Anthropic prompt caching now actually takes effect for assistant chats. The `/chat/completions` proxy used to strip `cache_control` markers off the request body before forwarding to OpenRouter, so every Anthropic call billed at the full input rate. The proxy now preserves the markers at the top level, on tool definitions, and on message content blocks, so Claude requests with stable prefixes can serve from cache.
- 5746c4e: Assistants can now update their own triggers. Previously, calling `configure_trigger` on an existing trigger returned a generic internal error every time, even though the assistant could read its triggers fine — its scoped tool was being silently swapped for a stricter variant that demanded fields the assistant isn't allowed to send. As a side effect, an assistant's trigger list no longer leaks sibling assistants' triggers in the same project.
- 4e1be24: Outbound OpenRouter chat completions now carry a session ID, user, source metadata, and distributed-trace identifiers so OpenRouter's dashboard can group requests per conversation and roll up cost per customer, and so Datadog traces correlate with OpenRouter's request records.
- 31bafa1: Deprecated obsolete outbox event types and explicitly adds versioning in the name scheme of events. In particular, `risk_finding.created` is replaced by `risk_finding.created_v1`.

## 0.55.1

### Patch Changes

- cb50037: Allow client_secret_post as an optional auth method in remote session negotiation

## 0.55.0

### Minor Changes

- ecdd727: support remote mcp interceptor payload mutation; implement shadowmcp and mcp:connect interceptors
- a8cf1e0: Emit audit log entries for collection mutations: `mcp_collection:create`, `:update`, `:delete`, `:attach_server`, and `:detach_server`. Update/AttachServer/DetachServer now run in a transaction alongside the audit insert, and a new `urn.McpCollection` identifier (prefix `mcp_collection`) is used as the audit subject.
- 4ea14f3: Enforce RBAC on the collections API. `List` and `ListServers` now require `org:read`; `Create`, `Update`, `Delete`, `AttachServer`, and `DetachServer` require `org:admin`. The dashboard's sidebar, collections list, and detail pages open up to `org:read` members, while create/edit/delete and server attach/detach controls stay behind `org:admin`.
- 5dcb8aa: `RiskResult.rule_id` and `RiskResult.description` now follow a consistent shape across every detection source.

  `rule_id` is lowercase, snake_case, with an optional dot-separated category prefix:

  - `secret.<rule>` for credentials and secrets (e.g. `secret.anthropic_api_key`)
  - `pii.<rule>` for personal, financial, and medical data (e.g. `pii.credit_card`, `pii.medical_license`)
  - `shadow_mcp` for unverified MCP tool calls
  - `destructive.tool` for MCP tool calls flagged as destructive
  - `destructive.<category>.<name>` for destructive shell, git, database, and cloud commands (e.g. `destructive.shell.rm_rf`, `destructive.git.push_force`)
  - `prompt_injection` for prompt injection findings

  `(source, rule_id)` is the stable identifier downstream consumers should match on. The dotted prefix alone is enough to bucket findings by risk category.

  `description` is a short human-readable sentence describing the finding. It never echoes the matched value and is safe to display verbatim.

  Historical rows written before this release keep their original `rule_id` and `description` values; a follow-up migration will rewrite them.

- 4eadd44: Show assigned roles on pending organization invites and allow org admins to change the role before acceptance. Invite creation and invite role changes now emit audit log entries.
- 95e1458: The webhooks feature now generates a catalog of event types and schemas for them. This is emitted as an OpenAPI 3.1 document that is synced to svix.
- 376a74b: Added granular webhook event types for audit log entries — each auditable subject (deployments, projects, MCP servers, API keys, toolsets, risk policies, sessions, and more) now emits its own typed webhook event (e.g. audit_log.deployment_event_v1), enabling subscribers to filter by subject domain rather than receiving all audit activity under a single event type.

### Patch Changes

- bede6e6: Exclude per-request plugin download API key creation from the audit log to prevent flooding with `api_key:create` events.
- 4aceb60: skip WorkOS reads when org already linked locally
- 4eadd44: Invite acceptance now uses Gram invite tokens plus WorkOS User Management Magic Auth codes.
  The server validates the invite token, creates and consumes the Magic Auth code for the invited email, verifies the email match, and completes provisioning.
- 1562656: Drop Presidio IP_ADDRESS false positives produced from short-form IPv6 strings (`b::`, `dead::`, `1::`, …) and IPv4 unspecified `0.0.0.0`. Analysis of prod risk_results showed these single-hex-group `<hex>::` matches dominated IP_ADDRESS noise alongside the existing `::` filter; they're now dropped before becoming findings.

## 0.54.0

### Minor Changes

- 0f52a3e: The playground's Connect button now drives the issuer-gated OAuth flow when a toolset is bound to a user-session issuer, so connecting to MCP servers like `speakeasy-team-github` lands an upstream session that the runtime can resolve. The connection-status badge and the 401 challenge on `/mcp/{slug}` both read from the issuer-gated session store for these toolsets, and the security-check fallback now always emits a non-empty `resource_metadata` URL.

### Patch Changes

- e40ac39: Assistant runtimes no longer get stuck unresponsive after a Gram release. When the assistant runtime image was upgraded in place, the underlying VM was being left stopped, so the next chat turn timed out and the assistant stopped responding. Subsequent turns now bring the runtime back up cleanly.
- 9ee283c: Issuer-gated MCP servers now accept an assistant-runtime JWT and use the assistant owner's linked upstream account, so the runtime can call `/mcp/{slug}` without re-prompting for login. Requests with no linked upstream still return a 401 + WWW-Authenticate as before.
- 48779ef: Fixed a bug where snapshot and metadata fields in audit log outbox entries were being base64-encoded instead of preserved as inline JSON objects.

## 0.53.0

### Minor Changes

- bdb246a: monitor OpenRouter credits usage for enterprise organizations
- 73f273e: auto-reconcile OpenRouter per-key credit limits via metrics workflow
- 21dd9c7: Lay the groundwork for the v2 assistant runtime path: optional `ThreadID` claim on assistant runtime tokens (assistant-scoped tokens omit it), a `runtime_version` column plus partial unique index on `assistant_runtimes`, a new `/rpc/assistants.getThreadBootstrap` endpoint that lets a runner pull a thread's bootstrap state on demand, and an assistant-scope check on `/chat/completions` that rejects writes whose `Gram-Chat-ID` resolves to a chat outside the caller's assistant. Existing v1 admit, configure, and run-turn flows are unchanged.

### Patch Changes

- 733bf43: Allow tool URNs to use MCP-valid tool names, including camelCase, PascalCase, dotted, and kebab-case names.

## 0.52.1

### Patch Changes

- e129f0a: Assistant platform toolsets are now served from `/platform/mcp/{slug}` instead of `/x/platform-mcp/{slug}`, in line with `/mcp` prefix for MCP servers.
- 89588d7: dedupe chat asset writes and idempotently upload to prevent GCS 429s
- 5f00991: Make hook routes (Claude / Cursor / Codex / OTEL Logs / OTEL Metrics) filterable in Datadog by `gram.org.id`, `gram.project.id`, `gram.hook.source`, and `gram.hook.event`. Replace nested `value` payloads with top-level slog attrs attached via `slog.With`, and log on every early-return path — including unauthorized requests and missing-session-id branches — so a silent 401 or no-session request is still visible when debugging hook setup for a given org/project.
- 1240c7a: fix: get stop hook working in cowork again

## 0.52.0

### Minor Changes

- 512a432: assistants now self-heal when the inference provider rejects a chat as malformed: the runtime trims history to the last 5 user messages, prepends a recovery notice that nudges the agent to recover lost context via its tools, and retries — instead of leaving the thread stuck.
- 6cf658b: Every assistant now exposes a platform toolset to its runtime alongside its user-attached toolsets, with no user-facing toolset row and no setup required. Removes the `assistant_memory` product feature flag in the process: `GET /rpc/productFeatures.get` no longer returns `assistant_memory_enabled`, and `POST /rpc/productFeatures.set` no longer accepts `"assistant_memory"` as a `feature_name` — the assistant memory tools are always-on.
- 707bc98: Outbound Slack messages can now render rich Block Kit content. `chat.postMessage` and `chat.postEphemeral` accept an optional typed `Blocks` field (section, actions+button, context, divider) alongside the existing text fallback. Button clicks come back as `block_actions` interactions on the existing Slack trigger webhook, are correlated to the originating thread, and reach the assistant as a new turn carrying `action_id`, `action_value`, and `block_id` — so assistants can present options and receive the user's choice in the same conversation.
- fa5ef43: Add Codex (OpenAI) hooks support. A new `/rpc/hooks.codex` endpoint accepts all six Codex hook events (SessionStart, PreToolUse, PermissionRequest, PostToolUse, UserPromptSubmit, Stop), enforces org-level risk policies on blocking events, and records telemetry to ClickHouse. The plugin generator now produces a downloadable Codex observability plugin (ZIP and install script) that registers the hooks with a Gram marketplace entry in `~/.codex/config.toml`. The install instructions dialog gains a Codex tab alongside Claude Code and Cursor.
- eb65287: Remove the legacy Speakeasy IDP authentication layer and migrate to WorkOS-native auth. Authorization, token exchange, and session management now go directly through the WorkOS SDK instead of the intermediate Speakeasy IDP proxy. Deterministic UUIDv5 user/org IDs bridge cross-system identity without runtime lookups. Adds OAuth CSRF nonce validation and browser-binding cookie to the login flow.
- bbfecc5: Allow adding multiple GitHub collaborators when publishing plugins to a marketplace. The publish dialog accepts a list of usernames as chips, and the `publishPlugins` API now takes `github_usernames` (array) instead of `github_username` (string).
- 1057ea9: Add OTEL forwarding: customers can configure a URL and headers on the Org Logs page, and a body-tee middleware mirrors every payload received on `/rpc/hooks.otel/v1/*` to that endpoint. Forwarding is org-wide, async (bounded worker pool, fire-and-forget on failure), capped at 4 MiB per request, and gated behind `org:admin` for writes / `org:read` for reads. Header values are encrypted at rest and never returned by the API.
- a5e0990: Added support for configuring webhooks to deliver audit log events to external destinations.

### Patch Changes

- 491f3b8: add an opt-in L1 ML prompt-injection classifier (deberta-v3) that runs alongside the heuristic baseline. enable the new "ML classifier (deberta-v3)" rule under the Prompt Injection category in the policy editor to layer the classifier on top of L0 heuristics. detection runs in a sidecar service; configure with `PI_CLASSIFIER_URL` and `PI_CLASSIFIER_THRESHOLD` (default `0.9`)
- 7290607: Removed the 1-public-MCP-server cap on accounts without an active subscription. Users can now enable as many public MCP servers as they want on any plan.
- ad3c963: `/rpc/tools.list` now accepts a `tool_types` filter and can return direct external MCP tools, unblocking the toolset editor's "Add Tools" picker for tools from already-attached external MCP servers.
- ec37cf7: quiet false-positive Temporal workflow failure alerts: benign `ContinueAsNewError` and `CanceledError` log at Info, and `VerifyCustomDomain` is non-retryable on NXDOMAIN.
- 6305bd6: harden AnalyzeBatch against Presidio degradation
- 44ccc02: The assistant runtime now spills oversized MCP tool results to a file inside the assistant workdir instead of letting them 413 the provider. The in-band tool result is replaced with a pointer (`{ truncated, saved_to, original_bytes }`) so the model can read or grep the full output via the filesystem tools — no information loss, no provider error.
- f872cc2: Drop trigger dispatches whose target assistant has been deleted instead of failing the activity; retrying can't recover a missing row.
- 44be24a: Fix plugin re-publish so Claude Code, Cursor, and Codex marketplace clients refresh installed copies. Every plugin manifest now ships with a per-publish version (`0.1.<unix_ts>`) instead of a hardcoded `0.1.0`, so platform clients see a newer version on republish and pull the updated content.

## 0.51.2

### Patch Changes

- fcf3fd6: Auto-enable MCP on toolsets when they are attached to an assistant, so the runtime can build a startup config without manual toggling.
- a6f005f: Tag users who sign up with `disposition=assistants` with a PostHog person property so the assistants feature flag can target them.

## 0.51.1

### Patch Changes

- 58d3e52: Assistant Fly runtime now provisions one app per assistant (with one machine per thread) instead of one app per thread. Reduces Fly app churn and speeds cold starts; reap continues to drain old per-thread apps automatically.
- fce5ff5: OpenRouter responses indicating exhausted credits now surface as 402 Payment Required to chat callers instead of a generic 5xx, and the chat-resolution analyzer stops burning retries against a request that cannot succeed.

## 0.51.0

### Minor Changes

- 280b7ef: The assistant runtime now compacts conversation history as it approaches the model's context window: older turns are summarised so long-running assistants can keep going past the original window limit. System prompt, context items, and the most recent turns are preserved.
- f2fd934: Adds an endpoint to consume workOS webhooks to sync data from workOS
- e7dfe3c: Add wake triggers: one-shot self-wakes that an assistant schedules from inside its own turn to resume work later. New `platform_schedule_wake` and `platform_cancel_wake` tools let an assistant set a future fire time (up to 30 days out) with an optional self-note; when the wake fires, dispatch lands on the same thread it was scheduled from. Pending wakes are cancelled automatically when the owning assistant is deleted.

## 0.50.0

### Minor Changes

- 2609588: Add assistant memory: per-assistant long-term memory backed by vector embeddings. Agents can remember, recall, and forget facts across threads via three new platform tools (gated by the `assistant_memory` product feature). Includes a management API for listing and deleting memories, and a background reaper that hard-deletes soft-deleted rows on schedule.
- ca625e0: Propagate assistant runtime image upgrades to existing fly.io machines: on the next admission, an idle machine running an older runtime image is recycled in place to the latest version. Mid-turn admissions are left alone so a future idle window picks up the upgrade.

### Patch Changes

- 2c84295: Surface `environment:read` / `environment:write` in the RBAC dev toolbar and the
  `access.listGrants` fallback so the env-clone permission picker works end-to-end.

## 0.49.0

### Minor Changes

- 5136b45: Add optional `remote_mcp_server_id` and `toolset_id` filter parameters to `mcpServers.list` so callers can scope the result to MCP servers backed by a single remote MCP server or toolset. The two filters are mutually exclusive.
- 5136b45: Add `remoteMcp.verifyURL` for probing a candidate remote MCP server URL by issuing an MCP `initialize` request and reporting whether the URL is reachable. A `401` or `403` response counts as verified — auth verification is intentionally out of scope.

### Patch Changes

- 7834695: Fix generated observability plugin hooks not firing correctly in production. Hook events now carry explicit `async` flags matching the public Gram plugin (`false` for blocking events like `PreToolUse` and `UserPromptSubmit`, `true` for fire-and-forget events like `Stop` and `PostToolUse`). The generated `hook.sh` script now captures the HTTP response body and status code separately, forwarding the body to stdout for Claude to read `permissionDecision` from on `PreToolUse`, and exiting with code 2 on 4xx/5xx so an unreachable Gram server cannot silently bypass blocking policies.
- 0b356a5: Fix Claude Code plugins not loading after restart. The `git-subdir` source
  type used by the marketplace proxy does not persist the plugin cache path
  across Claude Code sessions, causing "not cached at (not recorded)" errors
  on every relaunch. The marketplace URL returned by `getPublishStatus` now
  points directly at the git proxy (`/marketplace/p/{token}.git`) and the
  install instructions emit `"source": "git"` in the `extraKnownMarketplaces`
  snippet, which Claude Code caches reliably between sessions. The
  URL-based manifest endpoint and its rewrite logic have been removed.

## 0.48.0

### Minor Changes

- 0168857: Decorate `/chat/completions` responses with the upstream model's context window via a `gram_metadata` extension. The size is fetched from OpenRouter's per-model endpoints listing (smallest `context_length` across providers) and cached for 72h. The streaming path injects the value into the final SSE frame.
- 658ff47: Auto-provision an org and attach the free-tier Polar subscription when an unauthenticated user lands on Gram with `?disposition=assistants` and has no org after IDP signin. Generates a legible random org name (e.g. `Swift Otter 42`), eagerly materializes the default project and environment, marks the org as whitelisted so it bypasses the BookDemo gate, and redirects to `/<org>/projects/default/assistants` so the credit benefit is in place before the user reaches the assistants page.
- 9dcc221: Add `cli_destructive` risk-policy source for flagging destructive CLI commands.

  Mirrors the existing `destructive_tool` shape (post-hoc batch scan, flag-only,
  no live blocking) but is content-driven instead of annotation-driven. A
  curated regex set covers shell (`rm -rf`, `dd`, `mkfs`, fork-bomb,
  `chmod -R`, `chown -R`, `sudo <arg>`), git (`push --force`, `reset --hard`,
  `clean -f`, `branch -D`), database (`DROP`, `TRUNCATE`, unguarded
  `DELETE FROM`, `dropdb`), and cloud (`aws ec2 terminate-instances`,
  `aws s3 rb`, `gcloud projects delete`, `kubectl delete ns/workloads`).

  The scanner walks every recorded tool call's parsed arguments — no MCP
  filter — so native Bash and `run_terminal_cmd` are now in scope alongside
  MCP-routed calls whose arguments happen to carry destructive content.
  First-match-wins iteration over map keys is sorted so rule_ids are
  deterministic across runs.

  PolicyCenter exposes the new source as a "Destructive CLI Commands" rule
  category (category-toggle UX matching `destructive_tool`).

- 188e614: Add a credit-balance gate on `/chat/completions` for **free-tier** orgs: pre-request check returns HTTP 402 `insufficient_credits` once the cached Polar Chat Credits balance is exhausted. Pro and enterprise stay bounded by the existing OpenRouter monthly key cap; unifying the two limit sources is tracked separately. Speakeasy-internal orgs (`specialLimitOrgs`) bypass; cache misses fail open. Self-serve top-up checkout (`usage.createTopUpCheckout`) opens a one-time Polar product configured via `POLAR_PRODUCT_IDS_TOPUP`.
- 3547f8e: Add management APIs for user sessions:

  - **userSessionIssuers**: configure the authorization servers that mint user sessions for your MCP servers.
  - **userSessionClients**: inspect and revoke the OAuth clients that have dynamically registered against those issuers.
  - **userSessions**: list the sessions minted for end users and revoke any that should no longer be honored.
  - **userSessionConsents**: list and withdraw the consent records that gate which (subject, client) pairs skip the consent prompt.

### Patch Changes

- b29be67: Capture a `gram_assistants_signup` PostHog event when the auth callback auto-provisions an org for a user landing with `?disposition=assistants`. The event is keyed on the user's email (matches `is_first_time_user_signup`) and carries `organization_id`, `organization_slug`, `disposition`, and `has_assistants_subscription` so the funnel from signup → benefit attach is observable.
- 6b4b80d: Fix OAuth discovery for MCP servers that host well-known metadata at the origin root regardless of endpoint path (e.g. Atlassian). When the remote URL has a path and prior discovery strategies find no authorization server metadata, the discovery chain now retries both `/.well-known/oauth-protected-resource` and `/.well-known/oauth-authorization-server` probes against the origin root with the path stripped.
- ce6603e: Fix catalog registry pagination so infinite scroll fetches all entries beyond the first page.

  `ListServers` now returns the upstream registry's `nextCursor` alongside the server list. `ListCatalog` passes that cursor through to the API response so the frontend's `getNextPageParam` receives a non-null value and `hasNextPage` becomes `true`. Previously `NextCursor` was always `nil`, causing the intersection observer to never trigger a second fetch and silently dropping any entries past the first 50.

- 5bafa07: Fix private Claude Code plugins showing "not cached at (not recorded)" after restarting Claude Code. The marketplace proxy now fetches the current HEAD commit SHA and embeds it alongside `ref` in each `git-subdir` plugin source, giving Claude Code a stable cache key that survives restarts.
- 8ce7444: scan risk policies for prompt injection. enable the new "Prompt Injection" category in the policy editor to flag or block instruction overrides, role hijacks, system-prompt leaks, encoded payloads, delimiter injection, and shell tool-abuse attempts

## 0.47.0

### Minor Changes

- f3f2070: Add listChallenges and resolveChallenge endpoints to the access service for the challenge resolution UI
- f65466b: Add a marketplace proxy and end-to-end install UX so users can install Gram-published plugins in Claude Code, Claude Cowork, and Cursor without making the upstream GitHub repo public.

  - **Server routes**: `GET /marketplace/m/{token}/marketplace.json` (URL-based Claude Code marketplace) and `/marketplace/p/{token}.git/...` (git Smart HTTP proxy for plugin source clones). Both stream directly from GitHub via the same GitHub App installation token used for publishing — no local mirror state, stateless. Proxy is mounted on the existing `gram start` server and wrapped with the recovery middleware so panics don't crash the process.
  - **Token-as-secret model**: `plugin_github_connections` gains a nullable `marketplace_token` column with a partial unique index. Tokens are auto-minted on first publish and preserved across subsequent publishes; rotation is a separate (deferred) admin path. Handler-level format precheck rejects malformed tokens before the DB lookup.
  - **Hook layout fix**: the publish flow now writes generated observability hooks at `hooks/hooks.json` (with the script alongside) instead of at the plugin root. Without the `hooks/` subdir, Claude Code and Cursor register the plugin successfully but never wire the hook events up — silently dropping every PreToolUse / PostToolUse signal.
  - **Plugin source rewrite**: rewritten manifests use the `git-subdir` source type per the official Claude Code marketplace schema (the only valid types are `npm`, `url`, `github`, `git-subdir`; plain `"git"` produces a confusing "source type your version does not support" install error).
  - **Dashboard**: the Plugins page surfaces the marketplace as a labeled panel with an "Install instructions" button that opens a HooksSetupDialog-styled modal. Three working provider tabs:
    - **Claude Code** — per-user `/plugin marketplace add` plus an org-wide rollout section with a copy-paste `extraKnownMarketplaces` snippet for Claude.ai's Managed Settings.
    - **Claude Cowork** — three-step admin walkthrough for adding the GitHub repo on Claude.ai's Plugins page.
    - **Cursor** — three-step team-admin walkthrough for cursor.com/dashboard, mirroring what's already documented in the published repo's README.
  - **Management API**: `plugins.getPublishStatus` now returns a `marketplace_url` field once a token has been minted; the dashboard reads from that. SDK regenerated.

- f3955c2: Add Slack reaction platform tools (`platform_slack_add_reaction`, `platform_slack_remove_reaction`, `platform_slack_get_reactions`, `platform_slack_list_reactions`, `platform_slack_list_emoji`) so assistants can react to messages and discover available emoji.

### Patch Changes

- 504c815: Allow setting custom policy messages to be shown to end users

## 0.46.1

### Patch Changes

- 8553711: Increase CPUs to 4GiB and lower soft limit to 20% of hard limit.

## 0.46.0

### Minor Changes

- 02712dc: Teams installing Gram-published plugins now get observability automatically.
  Each org's published marketplace ships a `base` plugin containing the team's
  hooks with credentials embedded — no manual SessionStart configuration, no
  credential paste, no risk of forgetting the setup step. Install once per
  machine and tool events flow into the Gram dashboard for the org regardless
  of how many feature plugins a team member also installs.

### Patch Changes

- f8fe13d: Fix MCP install page rendering required external MCP headers in the install snippet even when the operator had configured those env vars as System or Omit.
- 88174e4: Build well-known OAuth metadata response body before writing 200 status so error paths surface as the real status code instead of 200 with an error body

## 0.45.0

### Minor Changes

- cc00be4: Assistants v0: server-side service, Temporal workflows + reaper, Fly.io / local Firecracker runtime providers, per-thread token manager, and the dashboard create/edit/onboarding UI for assistants with model, instructions, toolset and environment bindings.
- de9a6af: Add management APIs and queries for MCP servers and MCP endpoints
- 399ade0: Record plugin actions in the audit log. Plugin create, update, delete,
  server add/update/remove, role assignments, and publish each emit an
  audit entry inside the same transaction as the mutation, surfacing the
  events in `auditlogs.list` and the dashboard activity views.
- 4f152ca: Extend plugin publishing to generate Codex-compatible packages alongside
  Claude Code and Cursor. Each published plugin now also includes a
  `.codex-plugin/plugin.json` manifest and `.mcp.json` server config, with a
  top-level `.agents/plugins/marketplace.json` listing all plugins for
  installation via `codex plugin marketplace add`.
- a85e350: reject private/reserved IPs in Remote MCP Server URL validation

### Patch Changes

- 506d221: Reduced per-batch concurrency against Polar /quantities
- 745d0b2: feat(access): reassign members to the default role on role deletion and surface the affected members in the dashboard delete dialog
- 16cbc66: fix(mcp): filter tools/list response by RBAC grants so users with tool-scoped mcp:connect permissions only see their authorized tools
- 04c2dbf: Improve automatic setup of OAuth Settings for Remote MCP servers
- d7d9fc0: Stop logging expected missing MCP install page metadata lookups.
- 4163c3e: Stop logging expected .well-known OAuth probe misses
- 7721e8e: Add a one-click "Auto-Configure" path on the OAuth wizard's path selection step for OAuth 2.1 MCP servers, and drop the requirement that custom OAuth proxy configurations supply scopes.
- 7c3be05: Support for shadow mcp blocking (block unapproved MCP servers org-wide)
- 506d221: reduce concurrency on polar meter requests

## 0.44.0

### Minor Changes

- 58b4498: Support tool-level RBAC for MCP servers. Grants now use typed selectors with `resource_kind`, `resource_id`, `disposition`, and `tool` fields instead of untyped string maps. The dashboard scope picker stores toolset UUIDs (not slugs) as resource identifiers, fixing a bug where grants created via the UI never matched backend authorization checks. Public MCP servers correctly skip per-tool RBAC enforcement.

## 0.43.0

### Minor Changes

- 42e4248: Add support for scaling the number of instances and memory for machines deployed for a Gram Function. It is now possible to go up to 5 machines per function and up to 4096 MiB for each machine.

## 0.42.1

### Patch Changes

- 2b2d423: added per-skill time series data to the hooks summary API to power skill usage charts.

## 0.42.0

### Minor Changes

- ea3e1aa: Add GitHub publishing for plugins. Admins can publish generated plugin
  packages to a GitHub repository via a configured GitHub App, enabling
  distribution through Claude Code and Cursor team marketplaces.

### Patch Changes

- 672795f: Updated fly app reaping to target all apps used by old deployments, leaving only the most recent deployment's app(s) untouched. This is a more aggressive strategy that is coming ahead of support for scaling up fly apps to multiple machines per deployment.
- f03a7d2: Fix a data race in concurrent OpenAPI tool extraction that could corrupt schemas or crash deployments when the same schema was referenced by multiple operations.
- 00a8f2a: Cursor hooks native MCP support. Token use tracking support for Cursor sessions

## 0.41.0

### Minor Changes

- d8c6ce1: add support for publishing external servers into collections.
- 78e3323: Add remote MCP server management API endpoints with CRUD operations, RBAC scopes, header encryption, and audit logging
- 1ee9f95: Improved Hooks dashboard with new charts, refined visuals, and smarter default filters.
- 04c6c30: Add team invite flow with accept page, configurable expiry, and security hardening

### Patch Changes

- afe4b80: Normalize the `Source` column on `chat_messages` for Claude Code hook
  intake so tool-call messages use the OTEL `service.name` like user and
  assistant messages, instead of hardcoding `ClaudeCode`.
- bbe494e: Fix chats breaking when switching providers mid-conversation. Assistant turns that contained both a text reply and a tool call could cause the next turn to fail with a validation error on some provider routes, leaving the conversation unrecoverable. Affected chats now continue to work seamlessly across providers.
- 8c5d6e9: Add a defense-in-depth 413 guard on the `/completion` chat proxy — reject any
  single tool-result message over 200KB with a clean HTTP 413 / `request_too_large`
  error instead of forwarding to OpenRouter where it would surface as an opaque
  "prompt is too long" 400. Clients are expected to truncate tool outputs
  before sending (see `@gram-ai/elements` `tools.maxOutputBytes`), but this
  guard keeps the error surface clean if they don't.

## 0.40.1

### Patch Changes

- 3d9188f: Change ID Token syncing behavior to be slighlty less eager

## 0.40.0

### Minor Changes

- ea1e23d: Add organisational collections and the capability to publish MCP servers to share within the organisation.
- f749a53: Add plugins feature for distributing MCP server bundles to teams and allowing zip distribution

### Patch Changes

- d2bf604: Adds a new project metrics summary endpoint containing new data to power the new homepage
- 1ea6dff: Adds a super-admin interface for enabling RBAC to organisations.
- f127399: Set a hard limit on concurrent HTTP requests to Gram Function runners deployed on Fly. This prevents OOM errors when a large number of tool calls are made in a short period of time. This can cause memory exhaustion and crashes.
- 8e4fd98: Adds a better error handler for failed role resolution in the case that the user winds up with a corrupt session.
- 7b925e4: Remove the legacy column sso_connection_id
- 7376613: Add database migration for plugins tables (plugins, plugin_servers, plugin_assignments)
  to support the upcoming Plugins feature for distributing MCP server bundles.
- be476e6: feat: use pre-aggregated summary endpoint for hooks analytics charts and KPIs
- ba580e4: Fixes a race condition where concurrent `collections.List` calls could fail with `"default registry collection already exists"` while bootstrapping the default Registry collection. The ensure routine now treats unique-constraint violations as success and re-fetches the existing rows.

## 0.39.0

### Minor Changes

- 98d322b: Add support for triggers across Gram.

  This introduces webhook and scheduled triggers end to end, including server APIs, worker execution for trigger dispatch and cron processing, SDK support, and dashboard UI for managing trigger definitions and instances.

### Patch Changes

- 04e0240: Disabled the logger for the retryablehttp client to avoid noisy logs that can clutter the output.
- 6a23890: Fixed an issue where toolset lookup for install pages had fallback logic that, when a custom-domain-scoped query returned no rows (e.g. because the toolset was deleted), would retry with a slug-only query ignoring the domain. This caused the install page to serve a different org's active toolset that shared the same MCP slug instead of returning 404.
- 15a7b25: Ensure telemetry logs continue to be inserted into ClickHouse even if the
  request context has been canceled.
- 4b1aa8c: Allow resolving a server without a custom domain attached when the user is authenticated and a custom domain is available.

## 0.38.0

### Minor Changes

- 0e42ed2: Add UserPromptSubmit, afterAgentThought and afterAgentResponse hooks capture for Cursor
- 61cc193: Add team invite flow with accept page, configurable expiry, and security hardening

### Patch Changes

- 0b296d6: Stop serializing the full role object into the after_snapshot column of the audit log when a role is created. This data bloats the database unnecessarily. A future dashboard update will link directly to the role instead for this audit log event.

## 0.37.0

### Minor Changes

- 3a3acd3: Add editable OAuth proxy server configuration.

  Admins can now edit an existing OAuth proxy server's audience, authorization endpoint, token endpoint, scopes, token endpoint auth methods, and environment slug without having to unlink and recreate the configuration. The new `POST /rpc/toolsets.updateOAuthProxyServer` endpoint accepts partial updates with PATCH semantics (omit fields to leave them unchanged; pass an empty array to clear array fields). The dashboard's OAuth proxy details modal now exposes an Edit button that opens the existing OAuth modal in edit mode with the current values pre-filled.

  Slug and provider type remain immutable after creation. Gram-managed OAuth proxy servers stay view-only.

- b328938: Add static platform tools to tool discovery and the built-in MCP logs server.

## 0.36.0

### Minor Changes

- 58d44eb: Add team management endpoints (invites & members)

### Patch Changes

- 252cbca: fix: allow platform domain to serve MCPs with custom domains
- 494f76c: Adds support for tracking skills in hooks dashboard

## 0.35.0

### Minor Changes

- ba10ce4: Add Cursor hooks support with authenticated endpoint, plugin, and setup

### Patch Changes

- 0a3af53: Adds support for full session capture from Claude. Complete transcripts of prompts, responses, and tool calls
- c28788e: Add MCP App support across the playground, local functions runner, and the functions SDK.

  Improve local runner lifecycle handling for proxied tool and resource responses, and only seed MCP App function assets when the functions backend is local.

- 86dbcd6: Redesign the Available Tools section on MCP install pages to use a compact expandable table instead of overflowing badges. Each tool row shows its name and description, with an inline detail panel revealing the title and color-coded annotation badges (read-only, destructive, idempotent, open-world) on click. Servers with more than 10 tools show a "Show N more" button.

## 0.34.2

### Patch Changes

- bfae9f2: Adds role based access control enforcement to projects (behind feature flag)
- f2ec00c: Fixes issue with Oauth validation checks.
- c0d3215: Fix custom domain verification to fail fast on transient database errors instead of incorrectly creating a new domain record

## 0.34.1

### Patch Changes

- 9f179d5: Ensure `DeleteProject` returns idempotent success for non-existent project.
- a1c64a1: Fix toolset cache not being invalidated when a template is deleted.
- a64842e: Removes grants api endpoints (replaced by roles management).

## 0.34.0

### Minor Changes

- c9d23f8: Adds an API for role, membership and grants management.
- e177e45: Improve user-facing deployment logs with source processing details and aggregate summary

### Patch Changes

- 0c07035: fix: revert "feat: allow other security schemes when public OAuth is configured"
- 7978914: Validate that default_environment_id belongs to the caller's project before storing it in MCP metadata

## 0.33.0

### Minor Changes

- 2850644: Allow multiple security schemes even when OAuth servers are configured on public servers

### Patch Changes

- 6160abf: Moved control server initialization after all routes and middleware are attached, and added a /healthz endpoint to the main API mux so the control server can verify the API is actually serving traffic before reporting healthy.

## 0.32.1

### Patch Changes

- 1295324: Strip tools from toolset audit log snapshots

  The Tools field on Toolset can be very large. Cloning the before/after snapshots and nilling out Tools avoids serializing this data into audit log entries where it is not needed.

## 0.32.0

### Minor Changes

- fbb1c43: Introduced faceted search capabilities to the audit logs, allowing users to filter logs based on actor and action attributes.

  A new endpoint, `GET /rpc/auditlogs.listFacets`, is introduced to retrieve available facets for actors and actions. The existing `GET /rpc/auditlogs.list` endpoint is updated to support filtering by these facets.

### Patch Changes

- e97105d: Normalized OpenAPI HTTP auth scheme casing so extraction and stored metadata behave gracefully for variants like Bearer and Basic

## 0.31.0

### Minor Changes

- 658bef4: Adds new API endpoints for access and permissions management.

### Patch Changes

- 0e5f639: Prevent clobbering API Key Headers when Client Credentials exchange is unconfigured

## 0.30.0

### Minor Changes

- 6265f73: Introduced the audit logs API service and supplementary code to start recording audit logs in other services including new URN types to represent various subjects in Gram.

## 0.29.1

### Patch Changes

- 41d507c: Fixed `GET /rpc/chat.creditUsage` authentication so org-scoped credit usage works correctly for customers with multiple projects, requiring only session auth and no longer allowing chat-session access.

## 0.29.0

### Minor Changes

- 9c75407: Updated the Gram Function runners to run with 1GB of memory instead of 512MB providing more headroom for memory-intensive operations.

## 0.28.1

### Patch Changes

- 7aaeb96: Fix playground OAuth discovery to use toolset-level configuration instead of removed tool-definition fields.

  The frontend now detects OAuth requirements from `toolset.oauthProxyServer` and `toolset.externalOauthServer` instead of inspecting individual external MCP tool definitions (whose `requiresOauth` field was removed in a prior PR). The backend `getExternalOAuthConfig()` gains two new resolution paths — OAuth proxy providers with pre-configured client credentials (skipping DCR) and external OAuth server metadata — before falling back to the legacy tool-definition lookup for backward compatibility.

## 0.28.0

### Minor Changes

- 8c72d8c: Renames attribute_filters to filters in searchLogs, and introduces "in" operator.

### Patch Changes

- 3b0c2c9: Modified deployment logging so that non-https server urls in openapi documents are logged as warnings instead of errors. These urls do not block deployment processing. They are ignored when present.
- d8133af: Suite of hooks improvements
- 3bbf15a: Adds agent loop support for all tool types (mainly applicable to slack apps)
- 686fee5: Add gpt-5.4 support in playground.

## 0.27.1

### Patch Changes

- 1765931: Removes the logs enabled flag in the telemetry API responses.
- e616da7: Add admin-only cache purging functionality

## 0.27.0

### Minor Changes

- 63d10d0: ## Changeset

  External MCP servers now use the same OAuth configuration pathway as all other toolsets — no more special-cased token resolution.

  The "Configure OAuth" button is now enabled for external MCP servers that require OAuth. When discovered OAuth metadata is available, the configuration form can be auto-populated with a single click.

### Patch Changes

- 0c90e1e: Add hooks dashboard page

## 0.26.1

### Patch Changes

- 1821e46: Adds an initial pass "POC" implementation of Gram hooks for tool capture
- fb7439b: Improve settings page with tabs routing and logging API
- 0dab374: Adds ability to track external auth user IDs in telemetry logs.
- 998102f: Update telemetry search logs API response to sent unix nano timestamps as strings instead of int.

## 0.26.0

### Minor Changes

- 125d6c9: adds the ability to install slack apps through the Gram UI

## 0.25.0

### Minor Changes

- f364cc0: Adds listAttributeKeys endpoint to retrieve distinct attribute keys for telemetry filtering.

### Patch Changes

- e2c00cb: Adds a new filtering option to the search logs endpoint to filter any attribute.

## 0.24.0

### Minor Changes

- 0f4f5dd: Adds an opt-in toggle for recording tool call inputs/outputs in logs

### Patch Changes

- 3f5e4e9: Open CORS policy on /openapi.yaml and serve as text/yaml to avoid browser download.
- c4baf37: Redesign source detail page with two-panel deployments and invocation activity to give users a high level overview of a sources's utilisation in any MCP servers.

## 0.23.5

### Patch Changes

- 3c3e2c2: Refactored the server codebase to make the Temporal task queue configurable to unblock staging and preview deploys.

## 0.23.4

### Patch Changes

- 62c6784: Show Elements errors inside the actual chat

## 0.23.3

### Patch Changes

- bc50d89: Attempt OAuth discovery for MCP servers returning AuthRejectedError. Previously when a user adds a catalog MCP server without OAuth2.1 (like HubSpot) to their project and opens it
  in the playground, there's no way to configure authentication — the AUTHENTICATION section is completely missing. This happens because the server returns `401` without a `WWW-Authenticate header` (or `403`)
  during the initial connection probe, which triggers the `AuthRejectedError` path. That path currently just logs and continues, storing zero auth metadata. The frontend then sees no OAuth config and no header
  definitions, so it shows "No authentication required." Servers like linear with Oauth2.1 works correctly because its MCP server returns 401 with a WWW-Authenticate header, triggering the `OAuthRequiredError` path which runs full OAuth discovery.
- e00adba: Fix same-origin requests failing with "Origin does not match audience claim" error in chat sessions CORS middleware.

  Browsers don't send Origin headers for same-origin GET/HEAD requests. The middleware now validates the Host header against audience claims when Origin is absent, allowing legitimate same-origin requests while still preventing cross-origin bypass attacks.

## 0.23.2

### Patch Changes

- 84736c7: Support tool annotations in functions framework. Adds `ToolAnnotations` type allowing function authors to specify annotations via `Gram.tool({ annotations: { ... } })`
- 7dae1a8: Persist annotations from external MCP servers in the Catalog to the database

## 0.23.1

### Patch Changes

- 02503b5: fix an issue wherein we fail to account external MCP tools in deployment stats

## 0.23.0

### Minor Changes

- 9df7d84: Add observability features including telemetry logs, traces, chat logs with AI-powered resolution analysis, and an overview dashboard with time-series metrics.

## 0.22.5

### Patch Changes

- f635e22: Support for [MCP tool annotations](https://modelcontextprotocol.io/legacy/concepts/tools#tool-annotations). Tool annotations provide additional metadata about a tool’s behavior,
  helping clients understand how to present and manage tools. These annotations are hints that describe the nature and impact of a tool, but should not be relied upon for security decisions.

  The MCP specification defines the following annotations for tools that Gram now supports for external mcp servers sourced from the Catalog as well as HTTP based tools.

  | Annotation        | Type    | Default | Description                                                                                                                          |
  | ----------------- | ------- | ------- | ------------------------------------------------------------------------------------------------------------------------------------ |
  | `title`           | string  | -       | A human-readable title for the tool, useful for UI display                                                                           |
  | `readOnlyHint`    | boolean | false   | If true, indicates the tool does not modify its environment                                                                          |
  | `destructiveHint` | boolean | true    | If true, the tool may perform destructive updates (only meaningful when `readOnlyHint` is false)                                     |
  | `idempotentHint`  | boolean | false   | If true, calling the tool repeatedly with the same arguments has no additional effect (only meaningful when `readOnlyHint` is false) |
  | `openWorldHint`   | boolean | true    | If true, the tool may interact with an "open world" of external entities                                                             |

  Tool annotations can be edited in the playground or in the tools tab of a specific MCP server.

## 0.22.4

### Patch Changes

- b2347fc: Adds a new telemetry endpoint to fetch user usage data
- cd7a003: feat: record api key id in telemetry logs
- a34d18a: Adds chat resolution stats in telemetry metrics

## 0.22.3

### Patch Changes

- e246458: Starts writing chat resolution telemetry data.
- a7422f8: feat: add OAuth support for external MCP servers in the Playground
- a753172: feat: customize documentation button text on MCP install page
- 4ef4d5e: fix: allow surfacing openapi parse errors in the UI
- 6e29702: Adds a new endpoint to get metrics per user. Allows filtering logs per user.
- 1f74200: Fixes issue with loading of metrics when logs are disabled.

## 0.22.2

### Patch Changes

- 26ddbdd: Adds backend support for generating chat resolutions

## 0.22.1

### Patch Changes

- 0fe62df: Fix internal: billing_usage_report now start_time to be correctly parsed in Loops
- c9b74af: Adds a new endpoint to list chats grouped by ID

## 0.22.0

### Minor Changes

- ca387c6: Add urn_prefix filter to tools.list API for server-side filtering of tools by URN prefix

## 0.21.0

### Minor Changes

- 2d520cb: Add support for follow-on suggestions within the Elements library
- b85bfd5: Last accessed date is now available for Gram API keys and can be viewed via the
  API and dashboard settings page.

### Patch Changes

- 89bcd84: Support custom HTTP headers for external MCP servers, enabling authenticated access to registries requiring API keys
- ed006b1: Support custom domains for MCP export api
- afb9fbb: Adds new endpoint to retrieve summarized project metrics
- 90ad1ba: Add support for install page redirect URLs

## 0.20.1

### Patch Changes

- f3f6c82: Add machinery for tracking mcp header / environemnt configuration

## 0.20.0

### Minor Changes

- 834a770: Removes old tool toolmetrics logs logic and endpoints.

### Patch Changes

- 4e50632: Adds clickhouse logging for GenAI events
- f8a3eae: Show all envirnoment variables for basic auth in mcp details and install page

## 0.19.0

### Minor Changes

- e5e4127: Introduced an internal OpenRouter Go SDK generated with Speakeasy and makes use of it in the Gram server's chat service to deserialize requests. This SDK is intended to be replaced by a future official OpenRouter SDK when that becomes available.

## 0.18.5

### Patch Changes

- 7daaf31: Added endpoints for creating presigned URLs for chat attachments and accessing them using JWT tokens with a limited TTL. This is currently an exploratory feature and may be removed or changed in the near future.
- e4c02a1: proxy fully metadata objects for external oauth servers

## 0.18.4

### Patch Changes

- 5c6f78a: Embed Elements chat in logs page

## 0.18.3

### Patch Changes

- a0b7e13: feat: Use Gram Elements for the Playground UI

## 0.18.2

### Patch Changes

- 0abff4c: Updated the cursor format on /rpc/deployments.logs endpoint to be based on off of the sequential ID of the deplayment logs rather than the UUID of the log entry. This ensures a strong ordering of logs in the presence of multiple logs created at the same timestamp.

  This problem was pronounced when processing Gram Functions and external MCP servers that would create batches of of logs with overlapping timestamps, leading to out-of-order logs in the API response.

- 0fd8d39: Adds a new Gram endpoint to update a chat title

## 0.18.1

### Patch Changes

- 764b650: Refactored the processing of external MCP servers as part of deployments so that customer-facing logs are emitted. Previously, errors that occurred when processing an external MCP server were only visible internally.

## 0.18.0

### Minor Changes

- dc1b2b8: Updated the assets service to allow chat session to upload and read attachments via the `/rpc/assets.uploadChatAttachment` and `/rpc/assets.serveChatAttachment` endpoints.

### Patch Changes

- 98783c3: fix: return 401 for ext oauth servers even if gram-chat-session is present

## 0.17.4

### Patch Changes

- 6cd7978: This change adds an `Accept: */*` header to requests from the tool proxy. This resolves issues with some APIs (eg. https://api.intercom.io) which rely on the Accept header's presence to return content

## 0.17.3

### Patch Changes

- 54a32f4: Updated the function deployment temporal activity so it spawns multiple goroutines to deploy functions in parallel. This should in theory speed up deployments with several functions.

## 0.17.2

### Patch Changes

- ecafb6f: Fixes an issue where we weren't properly pulling the chat session header, which caused private MCP servers to fail when connected to via elements.

## 0.17.1

### Patch Changes

- f0dad26: Adds support for UNSAFE_apiKey in Elements. This will be used during onboarding to allow users to quickly trial elements without needing to set up the sessions endpoint in their backend

## 0.17.0

### Minor Changes

- bef31df: Added two new API endpoints for uploading and serving chat attachments.

  The `/rpc/assets.serveChatAttachment` endpoint can be accessed with an API key or session cookie. `Gram-Project` is not used on that endpoint to make it easy for session-based clients to embed attachments in chat such as with `<img>` tags for images e.g. `<img src="/rpc/assets.serveChatAttachment?id=...&project_id=..." />`.

## 0.16.0

### Minor Changes

- 5bc733e: Added a new API endpoint `/rpc/projects.get` to Gram server that allows clients to retrieve project details given a project slug. The project must exist within the organization referenced by the provided `gram-session` cookie or `Gram-Key` header.

### Patch Changes

- 122209b: Updated auth logic allowing API keys that have producer scope to access chat session APIs. In other, producer scope becomes a superset of chat and consumer scopes.
- 417c0c6: feat: Support external MCP servers that only have an SSE remote available.

  Previously, Gram could only support external MCP servers that used the
  Streamable HTTP transport. Now, servers that still use the deprecated SSE
  type will be transparently adapted to Streamable HTTP. MCP clients will
  still use Streamable HTTP to interact with the external MCP server via Gram:

  ```
  CLIENT <-(Streamable HTTP)-> GRAM <-(SSE)-> EXTERNAL MCP SERVER
  ```

- d972d1b: Adds ability to filter telemetry logs by multiple Gram URNs
- 3a82c2e: Adds enabled field to telemetry API response indicating whether logging is enabled or not

## 0.15.1

### Patch Changes

- 7e5e7c8: Adds a new telemetry endpoint to the Gram API

## 0.15.0

### Minor Changes

- 3ab2e40: Follow OAuth metadata discovery flow to better resolve authorization servers from external MCPs
- 8c865e1: Introduce the ability to browse entries from MCP-spec conformant registries from Gram Dashboard source import modal

### Patch Changes

- 811989e: Enable private MCP servers with Gram account authentication

  This change allows private MCP servers to require users to authenticate
  with their Gram account. When enabled, only users with access to the
  server's organization can utilize it.

  This is ideal for MCP servers that require sensitive credentials (such as API
  keys), as it allows organizations to:

  - Secure access to servers handling sensitive secrets (via Gram Environments)
  - Eliminate the need for individual users to configure credentials during installation
  - Centralize authentication and access control at the organization level

- 9479883: Adds new API endpoints to query for telemetry logs and traces
- 6e84b55: Allow external mcp sources to be renamed in the Gram UI

## 0.14.2

### Patch Changes

- e0b26ea: Add ListToolExecutionLogs API endpoint for querying structured tool logs with cursor-based pagination and filtering support
- 82f637a: Updates AgentAPI with storing of agent run IDs for a paginated log view. Also changes the access control defensive check to work on project id which is better
- 5482f4c: Introduces infrastructure to run a local MCP registry in a container

## 0.14.1

### Patch Changes

- 45bea6e: Pin to older mcp-remote@0.1.25 to avoid classic claude desktop issue with selecting the oldest node version on the machine. Versions pre v20 such as commonly available v18 make it not possible for people to load an mcp

## 0.14.0

### Minor Changes

- 08ce250: Introducing support for large Gram Functions.

  Previously, Gram Functions could only be around 700KiB zipped which was adequate for many use cases but was severely limiting for many others. One example is ChatGPT Apps which can be full fledged React applications with images, CSS and JS assets embedded alongside an MCP server and all running in a Gram Function. Many such apps may not fit into this constrained size. Large Gram Functions addresses this limitation by allowing larger zip files to be deployed with the help of Tigris, an S3-compatible object store that integrates nicely with Fly.io - where we deploy/run Gram Functions.

  During the deployment phase on Gram, we detect if a Gram Function's assets exceed the size limitation and, instead of attaching them in the fly.io machine config directly, we upload them to Tigris and mount a lazy reference to them into machines.

  When a machine boots up to serve a tool call (or resource read), it runs a bootstrap process and detects the lazy file representing the code asset. It then makes a call to the Gram API to get a pre-signed URL to the asset from Tigris and downloads it directly from there. Once done, it continues initialization as normal and handles the tool call.

  There is some overhead in this process compared to directly mounting small functions into machines but for a 1.5MiB file, manual testing indicated that this is still a very snappy process overall with very acceptable overhead (<50ms). In upcoming work, we'll export measurements so users can observe this.

### Patch Changes

- 1538ac3: feat: chat scoped key access to mcp server
- 1af4e7f: fix: ensure system env compilation is case sensitive
- ea2f173: ensure function oauth is respected in install page
- 90a3b7b: Allow instances.get to return mcp server representations of a toolset. Remove unneeded environment for instances get
- a062fc7: fix: remove vercel check form cors
- 0818c9a: feat: reading toolset endpointa available to chat scoped auth
- c8a0376: - fix SSE streaming response truncation due to chunk boundary misalignment
  - `addToolResult()` was called following tool execution, the AI SDK v5 wasn't automatically triggering a follow-up LLM request with the tool results. This is a known limitation with custom transports (vercel/ai#9178).
- c039dc0: Updated the CORS middleware to include the `User-Agent` header in the `Access-Control-Allow-Headers` response. This allows clients to send the `User-Agent` header in cross-origin requests which is useful for debugging and analytics purposes.

## 0.13.0

### Minor Changes

- 1c836a2: Proxy remote file uploads through gram server

### Patch Changes

- 7bf206e: In a case where an MCP server is being used as a private server and it has a default environment attached. If that environment has a certain variable that's also being passed through directly on use. We should always prioritize the one that is passed through directly on use.
- f29d111: allowed types text/plain
- 25912d8: fix: small custom oauth fixes"
- 5d5fe0b: fix: nullable chat id model billing

## 0.12.2

### Patch Changes

- 24ea062: Updates to openrouter billing tracking
- 949787b: update chat credit billing
- c530931: Adds server-side check on number of enabled MCP server by account type
- ed8c67a: fix: context cancellation for tracking model usage
- c1ebf7f: openrouter keys no longer need to be deleted and manually refreshed. We will utilize the new limit_refresh "monthly" setting for keys
- 664f5fd: feat: fallback temporal workflow for openrouter usage
- 3019ccb: Update Codex CLI installation instructions to use http instead of stdio w/ mcp-remote.
- 80e114e: static oauth callback in oauth proxy
- eab4b38: Remove Windsurf installation instructions and add VSCode install link

## 0.12.1

### Patch Changes

- a5f1e74: Introduces the agent API to offer as an early pre-beta option for dynamically executing cloud based agent workflows in Gram. The structure is based on functionality provided in the OpenAI responses API including async runs, previous_response_id chain building, full support for model switching, use of the store flag to selectively delete agent history.
- 4228c3e: Implements passthrough oauth support for function tools via oauthTarget indicator. Also simplifies the oauth proxy redirect for more recent usecases

## 0.12.0

### Minor Changes

- acb124f: Add instructions column to mcp metadata schema

### Patch Changes

- b69cb2b: Include MCP server instructions in initalize endpoint
- 010561a: Add backend logic to upsert/retrieve MCP server instructions. Also updates API spec to include this new field.
- c2ea282: admin view for creating oauth proxies
- 444da5b: Updated oops.ErrHandle to include panic recovery. There are a few HTTP handlers
  included in some services (alongside Goa endpoints) that needed this protection.
  The log messages will also include stack traces for easier debugging.

## 0.11.0

### Minor Changes

- 6716410: Add the ability to attach gram environments at the toolset level for easier configuration set up

### Patch Changes

- a2ff014: fix: incorrect mapping of openrouter model pricing
- e34b505: updating of openrouter key limits for chat based usage
- e016bcc: fix: capture of openrouter usage data streaming
- 2788cf3: Fixed a type mismatch in the Polar client when creating events with metadata
  following an update to the Polar Go SDK
- 38b9b22: Apply simple HTTP status code heuristic for estimating successful tool calls

## 0.10.6

### Patch Changes

- 6b04cc2: Updates playground chat models to a more modern list. Add Claude 4.5 Opus and ChatGPT 5.1

## 0.10.5

### Patch Changes

- bddc501: start tracking chat usage in polar

## 0.10.4

### Patch Changes

- 0dfdc43: add table for tracking toolset environments

## 0.10.3

### Patch Changes

- 67c2a5e: Increased the batch size for the fly app reaper from 50 to 200 to more aggressively recover fly machines.
- 8bf8710: Introduces v2 of Dynamic Toolsets, combining learnings from Progressive and Semantic searches into one unified feature. Extremely token efficient, especially for medium and large toolsets.

## 0.10.2

### Patch Changes

- cf3e81b: non blocking deployment creation

## 0.10.1

### Patch Changes

- 55616f6: Improves the initial description for the find_tools tool in the semantic search dynamic MCP mode. Provides an overview of what tool categories exist in the server.

## 0.10.0

### Minor Changes

- c249bb0: Adds the ability to attach an environment to a source such that all tool calls originating from that source will have those environment variables apply

## 0.9.14

### Patch Changes

- d445fa1: Modified the function reaping process to reduce noise in user deployment logs by suppressing routine informational messages.
- d445fa1: Updated the database query to list reapable fly apps so that it can be scoped to a specific project ID. This allows project-scoped reaping. Previously, the project-scoped reaper was not passing the project ID to the query and it was acting as a global reaper.

## 0.9.13

### Patch Changes

- 51f5349: Added the necessary Authorization header to the Fly API delete machine request
  to ensure proper authentication. We also increase the reap batch size to 50.
- ab8d2fe: adds experimental gram-mode:embedding for dynamic MCP tool selection based on semantic search
- 43f8702: Fixed a bug in logging the chosen OpenAPI parser.
- 0f70699: Fixed a bug in `ExecuteProjectFunctionsReaperWorkflow` where it was running the
  wrong workflow (`ProcessDeploymentWorkflow` instead of
  `FunctionsReaperWorkflow`).
- 181971a: fix resource env config incorrectly unmarshaled

## 0.9.12

### Patch Changes

- 31e555b: feat: Add gram install command for MCP server configuration & support common clients

  **Automatic Configuration**

  ```bash
  gram install claude-code --toolset speakeasy-admin
  ```

  - Fetches toolset metadata from Gram API
  - Automatically derives MCP URL from organization, project & environment or custom MCP slug
  - Intelligently determines authentication headers and environment variables from toolset security config
  - Uses toolset name as the MCP server name

  **Manual Configuration**

  ```bash
  gram install claude-code
  --mcp-url https://mcp.getgram.ai/org/project/environment
  --api-key your-api-key
  --header-name Custom-Auth-Header
  --env-var MY_API_KEY
  ```

  - Supports custom MCP URLs for non-Gram servers
  - Configurable authentication headers
  - Environment variable substitution for secure API key storage
  - Automatic detection of locally set environment variables (uses actual value if available)

- 29aee79: fixes potentially duplicate env vars from functions in the UX and MCP config

## 0.9.11

### Patch Changes

- 3d46253: implements adding redacted http security headers to the opt in tool call log view
- db29a12: adds http server url to clickhouse data model
- 77446ee: fully connects server url tracking feature in opt in tool call logs

## 0.9.10

### Patch Changes

- ff7615f: Added an endpoint to download Gram Functions assets at `GET /rpc/assets.serveFunction`.
- bb37fed: creates the concept of user controllable product features, opens up logs to self-service enable/disable control
- 6f5ddb8: Updated the Gram Functions Fly.io orchestrator to deploy runner apps in multiple
  regions instead of a single region _by default_. Previously, all machines
  resided in `sjc` which created an availability risk.

## 0.9.9

### Patch Changes

- 145295a: Changes default install method for Cursor MCPs to HTTP streaming

## 0.9.8

### Patch Changes

- d0cd8ba: fixes trimming fragments in plan execution
- 2db3a23: Add filtering support to the tool call logs table

## 0.9.7

### Patch Changes

- bab05ce: Adds support to the Playground for any tool type, notably enabling function tools to be used there
- 7afda6e: Allows the MCP metadata map to accept arbitrary value types as supported by the server

## 0.9.6

### Patch Changes

- 69e766a: Adds a page for viewing tool call logs from ClickHouse with a searchable table interface displaying tool call history and infinite scroll pagination with cursor-based navigation for efficient data loading.

## 0.9.5

### Patch Changes

- 7334ac8: fix the mcp server passthrough in gram functions. We receive the result content and respond with that

## 0.9.4

### Patch Changes

- 5b8a324: Supports returning meta tags in list tools and list resources. Supports a specific gram.ai/kind meta tag that tells us to treat the underlying function as an MCP server and a direct passthrough

## 0.9.3

### Patch Changes

- 4ae6852: Adds an icon to the mcpb installation method that will render in Claude Desktop alongside your tool calls
- 5038166: Introduced the ability to register \_meta tags for tools and resources

## 0.9.2

### Patch Changes

- 3c00725: Set of improvements for functions onboarding UX, including better support for mixed OpenAPI / Functions projects
- 99ef7d6: reinstroduced oauth protected resource, the way we are exposing this is generally correct even though many clients don't really process it yet
- 1a46e29: Allows MCP to work in browser based MCP inspector which was the original intention
- 6a2eecf: Sets up the ability to track gram functions memory and cpu usage per tool call coming from the function runner
- 12fef9e: Prevent nil pointer dereference panic during server and worker shutdown. This
  was happening because the Gram Functions orchestrator was retuning nil shutdown
  functions at various code paths.

## 0.9.1

### Patch Changes

- d6f5579: Adds a basic toolset UX for managing resources in the system adding/subtracting them per toolset
- 44cfc3b: Pass the appropriate uintptr value in the slog Record when logging in `oops.ShareableError.Log()`. Previously, all log messages had their source location being the Log method itself which was not helpful.
- 2fb24e6: Adds UI hints for custom tools, indicating which "subtools" are missing (if any), or just surfacing the list of subtools otherwise. Begins tracking the required subtools more powerfully in order to support Gram Functions.

## 0.9.0

### Minor Changes

- 7cd9b62: Rename packages in changelogs, git tags and github releases

### Patch Changes

- 671cc0e: Fixes two issues: 1) Producer scoped keys were incorrectly not able to access MCP servers, the app documents them as a superset on consumer and we had a bug. 2) The MCP install page was incorrectly forming a URL without the MCP Slug.
- 4680971: Implements listing resources into our actual MCP Server layer. Also implements the gateway proxy for resources currently only being served from functions. Billing/Metrics wise we still treat fetching a resources as a tool call, but there are resource attributes added onto this that would allow us to separate in the future.

## 0.8.1

### Patch Changes

- f3cea34: The first major wave of work for supporting MCP resources through functions includes creating the function_resource_definitions data model with corresponding indexes and resource_urns columns in toolset versions. It also introduces the function manifest schema for resources and implements deployment processing for function resources. A new resource URN type is added, which parses uniqueness from the URI as the primary key for resources in MCP. Additionally, this work enables adding and returning resources throughout the toolsets data model, preserves resources within toolset versions, and updates current toolset caching to account for them.

## 0.8.0

### Minor Changes

- f3ffd00: Preserve redirect URLs during log-in for unauthenticated browsers.

### Patch Changes

- 6c5d329: Remove errant authorization from image serving
- ac5cb3d: Add correct resolution of custom domains for private MCP servers in install pages

## 0.7.2

### Patch Changes

- 0fa05ce: Fix custom install page logos on custom domains
- 660c110: Support variations on any tool type. Allows the names of Custom Tools to now be edited along with all fields of Functions.
- 9f7f5ea: Correctly use the custom domain on install pages
- cb7fc5a: Update the gateway to check the `Gram-Invoke-ID` response header from Gram Functions tool calls before proxying the response back to the client. This is an added security measure that asserts the server that ran a function had access to the auth secret and was able to decrypt the bearer token successfully.

## 0.7.1

### Patch Changes

- 3ea6da7: feat: treat producer keys as a superset of consumer
- 8890c9e: Remove references to the `deleted` column for deployments_functions.
- d2283dd: Pass through only relevant environment variables to a given Gram Functions tool, as specified in the manifest, when invoking it.

## 0.7.0

### Minor Changes

- 9df917a: Adds the ability for users of private servers to load the install page for easy user install of MCPs.

### Patch Changes

- 3fa88db: Allow PCRE regex on incoming JSON sources, despite not necessarily being supported by Go's native regexp parsing.
- f15d1fe: Implements the boilerplate of being able to parse openIdConnect securitySchemes and treat the accessToken produced as a possible implementation of MCP OAuth
- 9df917a: fix: update to use mcpb instead of dxt nomenclature for MCP installation pages

## 0.6.0

### Minor Changes

- 806beca: Introducing support for Gram Functions as part of deployments. As part of deployment processing, each function attached to a deployment will have a Fly.io app created for it which will eventually receive tool calls from the Gram server.

  ## What are Gram Functions?

  Gram Functions are serverless functions that are exposed as LLM tools to be used in your toolsets and MCP servers. They can execute any arbitrary code and make the result available to LLMs. This allows you to go far beyond what is possible with today's OpenAPI artifacts alone

  At its code, a Gram Function is zip file containing at least two files: `manifest.json` and `functions.ts`.

  ### `manifest.json`

  This is a JSON file describing the tools including their names, descriptions, input schemas and any environment variables they require. For example:

  ```json
  {
    "version": "0.0.0",
    "tools": [
      {
        "name": "add",
        "description": "Add two numbers",
        "inputSchema": {
          "type": "object",
          "properties": {
            "a": { "type": "number" },
            "b": { "type": "number" }
          },
          "required": ["a", "b"]
        }
      },
      {
        "name": "square_root",
        "description": "Calculate the square root of a number",
        "inputSchema": {
          "type": "object",
          "properties": {
            "a": { "type": "number" }
          },
          "required": ["a"]
        }
      }
    ]
  }
  ```

  ### `functions.js` / `functions.ts`

  A JavaScript or TypeScript file exporting the actual function implementation for tool calls. Here's a function that implements the manifest above:

  ```javascript
  function json(value: unknown) {
    return new Response(JSON.stringify(value), {
      headers: { "Content-Type": "application/json" },
    });
  }

  export async function handleToolCall({ name, input }) {
    // process.env will also containe any environment variables passed on from
    // Gram.

    switch (name) {
      case "add":
        return json({ value: input.a + input.b });
      case "square_root":
        return json({ value: Math.sqrt(input.a) });
      default:
        throw new Error(`Unknown tool: ${name}`);
    }
  }
  ```

  Notably:

  - The file must export an async function called `handleToolCall` which takes the tool name and input object as parameters.
  - This function must return a `Response` object.
  - You can use any npm packages you like but you must ensure they are included in the zip file.

  ## What is currently supported?

  - We currently only support TypeScript/JavaScript functions and deploy them into small Firecracker microVMs running Node.js v22.
  - Each function zip file must be a little under 750KiB in size or less than 1MiB when encoded in base64.
  - Third-party dependencies are supported but you must decide how to include in zip archives. You may bundle everything into a single file or include a `package.json` and node_modules directory in the zip file. As long as the total size is under the limit, it should work.
  - The code will be deployed into `/var/task` in the microVM.
  - The code will only have permission to write to `/tmp`.
  - The code must not depend on data persisting to disk between successive tool calls.

- 104896e: Support tool calling to Gram Functions. This now means that you can deploy
  javascript/typescript code to Gram and expose it as tools in your MCP servers.
  This code runs in a secure sandbox on fly.io and allows you to run arbitrary
  that performs all sorts of tasks.

### Patch Changes

- c88b97f: Trim slugs to comply with 128-character limits.
- d8bd8c1: Restore security for HTTP tools in the MCP tool calling handler
- 143d76e: A database migration to support Gram Functions is added which includes:
  - A new table called `fly_apps` to store details about provisioned fly.io apps.
  - Columns in both `projects` and `deployments_functions` tables that allow pinning to a specific version of the Gram Functions runner.

## 0.5.0

### Minor Changes

- 31d661e: Add cache in front of describe toolset

### Patch Changes

- 2905669: Improve fallbacks when reading period usage. Fixes a minor race condition when a customer has only just subscribed
- 36d7a3a: Properly set schema $defs when extracting tool schemas. Resolves an issue where recursive schemas were being created invalid.
- e768e4d: Introduce “healing” of invalid tool call arguments. For certain large tool input JSON schemas, LLMs can sometimes pass in stringified JSON where literal JSON is expected. We can unpack the correct json object out of this, even after the LLM mistake.

  **Before healing**

  ```json
  {
    "name": "get_weather",
    "input": "{\"lat\": 123, \"lng\": 456}"
  }
  ```

  **After healing**

  ```json
  {
    "name": "get_weather",
    "input": { "lat": 123, "lng": 456 }
  }
  ```

- a3b4abe: feat: propogate through function environment variables on toolset

## 0.4.0

### Minor Changes

- 276d265: Support API key validation (/rpc/keys.verify)
- 7912397: Add endpoint to expose a project's active deployment

### Patch Changes

- e76199f: fill default schema for prompt templates
- 004e017: fix: consistent environment overrides"
- 148c86f: install page reflects pure toolset name
- 85ceb4c: Add JSON schema validation to tool schema generation
- 6a331ac: feat: connection function tools to toolset concept
- 6f11e8e: add ability to configure install pages and render configurations onto pages
- ae5a041: Add clickhouse dependency
- 094c3ee: Extract tools concurrently from incoming specs.
- 5a32fd7: fix: ensure custom domain ingress has proper regex annotation
- 41b5a22: feat: add consistent trace id to tool call requests
- 4fd085a: Update sanitization logic to properly coerce into the regex
- 8d7852e: add table for install page metadata
- 40ef4c9: feat: add project id to function tools model
- 663c572: omit access token which overrides intended oauth behavior
- 36454a3: patch nil dereference
- c40d9c0: fix: adjust cors policy for mcp oauth routes
- 180bfca: restore old location for install page (no /install)
- dcd0055: feat: billing usage tracking federation

## 0.3.0

### Minor Changes

- f17c187: Support uploading Gram Functions as part of deployments
- 9a93cdd: adds branding and improved install instructions to mcp install page

### Patch Changes

- b449904: Properly pass in user_config to dxt files
- b96cb53: Add functions_access table
- 155c2e1: Add gram cli v0.1.0
- bd15d15: Fixes mobile layout for install page
- e68386d: fix openrouter key refresh
- 4e0646e: Allow leading and trailing underscores and dashes in tool names and slugs
- ee7b023: Add basic validation for deployment attachments
- 395b806: small fixes to mcp install page
- 49a5851: support non security scheme input header parameters
- a91a5eb: make billing stub no-op in local dev thus preserving desired state

## 0.2.0

### Minor Changes

- 6d8ee87: Add an improved MCP installation page that offers one-click install to several popular clients as well as a more aesthetically pleasing presentation
- c7864b6: Improved revision of the server install page with simpler ergonomics and more install options
- 87136d0: Rename deployment fields for asset/tool count to prefix with openapiv3 and make room for new tool types/sources.

### Patch Changes

- ceb108f: Fix flakes in global ordering unit test.
- ece9cbb: ensure the latest tools in the system reflect from the latest successful deployment
- db11042: Add tool type field to HTTP tool definitions
- 33cdfa7: Repairs errant release of install page by actually including assets
- bc7faae: fix scope oauth variables to security key
- f5dc8b5: Include org id in tracing spans for polar
- 61f419f: Add OpenTelemetry tracing around OpenAPI processing

## 0.1.5

### Patch Changes

- 635a012: Avoid a nil pointer dereference on API-based requests to create deployments.
- 94c0009: Clear tools from previous deployment attempts when retrying deployments
- c270b33: fix implement hardcoded limit for tool calls until polar max can be trusted
- 7b65af4: Fill in project id and openapi document id when creating http security records during deployment processing
- bb6393f: handle subscription downgrade in polar webhook
- 0158ef8: Fall back to free tier for orgs with canceled subscriptions
- f150c54: correct openrouter threshold for pro tier
- fbcbeee: start checking tool call usage in free tier

## 0.1.4

### Patch Changes

- ef1eff3: fix a bug updating account type from polar

## 0.1.3

### Patch Changes

- a160361: update openrouter playground credits on account upgrade/downgrade

## 0.1.2

### Patch Changes

- dd769ee: update proxy parsing to better handle large numbers in params

## 0.1.1

### Patch Changes

- acf6726: Expose the kind of prompt templates, and do not count higher order tools as prompts in the dashboard.

## 0.1.0

### Minor Changes

- d4dbddd: Manage versioning and changelog with [changesets](https://github.com/changesets/changesets)
