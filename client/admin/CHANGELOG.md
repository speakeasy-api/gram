# admin

## 0.18.0

### Minor Changes

- 840ac0f: Staff can now edit the AI client catalog from the admin dashboard. They can add a product, edit its name, category, device signatures and reported names, and delete or restore it. They can add client ID metadata documents (CIMDs) to a product, turn them on or off, and delete them. A change is refused when servers would not load the catalog afterward, when a reported name matches another product's, or when someone changed the product since the form opened. After that last refusal the form keeps what staff typed, takes the other person's version of every field staff left alone, and names any field both changed. A change is also refused when it would collide with an organization's own AI tools: taking over one with the same ID, widening an organization's rule on a vendor to a second product, giving devices an address or vendor an organization's own tool already claims, or pushing an organization's device list over its limit of 200 tools. Adding or turning on a CIMD is refused when its host is one MCP sign-in always rejects. Restoring a product turns off any of its documents on such a host, and the dashboard says how many. Organizations' own scan-target saves now wait for a staff catalog edit in progress and validate against the catalog as saved, falling back to the catalog servers are serving while the saved one would be rejected. Deleting a product skips the organization checks, but servers must still load the catalog afterward. If servers already reject the stored catalog, a change that makes it load again is checked against every organization's own AI tools. Saving a product unchanged writes nothing and says so. Deletes keep the rows, so organizations' saved blocks are kept; a block stops deciding an address if another product's document takes that address. The startup seed only inserts missing rows, so it never reverts a staff edit. Request logs now redact the `query` search parameter. Deploy the server before the admin app.
- c5c11d9: Staff can now approve a client from the AI client review queue. Approving fetches the client's live sign-in document and refuses with the reason when it fails. When it passes, the client's exact address is added to an existing product, or to a new product created in the same step, as an enabled document marked as checked. When the product already lists that address, the approval links to that document and records the check on it, leaving it on or off as it was; this also lets staff approve a client again after restoring a deleted product. The document is named after the client as the queue recorded it. The client is then recognized at sign-in within about a minute. A repeated approval by the same staff member returns the first one. An approval is refused when someone decided the client first or decided it, or returned it to review, while the live check ran, when the product changed since staff chose it, or when the same catalog rules as other edits refuse it. Staff can also check an exact document again from the product page. The check records when it ran and why it failed, and never turns the document on or off. When staff delete a document, or its product, that an approved client depended on and nothing else covers the address, the client returns to the review queue. Deploy the server before the admin app.
- d98b797: Staff can now review how an organization's MCP sign-ins use Dynamic Client Registration (DCR), and turn DCR off or back on, from the **Client registration** view of a new **MCP Sign-in** organization tab in the admin app or with the staff Admin MCP. The report warns when disabling DCR would leave new MCP clients no automatic way to register. Disabling DCR stops new registrations only; clients already registered keep working. Each MCP sign-in a change updates records an update in the organization's audit log.
- e890ba2: Staff can see the suspected MCP connection problems open now in every enterprise organization, on a new Connection problems page in the admin site and through the list_enterprise_connection_problems Admin MCP tool. Each row names the organization, project and, when the problem is on one server, the MCP server, with the dashboard's wording, who fixes it, how many people and since when. People are counted, never named. The list is read when asked, using the same project read as the hourly alerting job, and returns what it read within 30 seconds, saying how many projects it could not read.
  
  Concurrent requests share one read. The hourly alerting job now counts a project whose read was cut off by the job ending as left out rather than failed, and its per-project warning reads "read suspected problems of a project".
  
  Each row links to what helps with that problem: "Open problem in dashboard" starts a support session on the project's Overview with the problem open. Problems the Overview cannot place under one MCP sign-in, and one-person problems, get "Open project overview" instead. "Server logs" opens Datadog filtered to the server's id for problems Speakeasy fixes. "Sign-in provider" opens the global sign-in provider's page when every failure goes through that one provider, chosen as serving chooses it. Opening an organization's dashboard from the admin site can now name one of its live projects, and a suspected problem key on it; the server checks both and builds the destination itself. The Admin MCP tool returns the newest 100 problems and counts the rest, and says which ones the Overview can open.
- dd22bf3: The admin site works on phones and tablets. The sidebar opens as a sheet and closes when a link is followed, breadcrumbs stay on one line with parent pages in a menu, and the organization peek panel opens as a sheet. Tables scroll sideways in their own box instead of widening the page or breaking emails and labels across several lines. Long names no longer push the buttons out of confirmation dialogs.
- dd818c2: Staff can revoke API keys from the admin app: one key by ID or full value, every key in some projects, or every key in some organizations. A new **Revoke API keys** page finds projects and organizations by name, lets staff pick several at once, marks the internal (Speakeasy staff) ones, and lists each selection's members on hover. It loads the matching live keys as soon as a target is picked, all selected, so staff can untick any to keep before revoking, and the organization Danger zone and project detail page link to it. Each revoked key is soft-deleted, loses its policy grants, and gets an `api_key:revoke` audit entry naming the staff operator. A request with a revoked key, on the API, an MCP server or hooks, now gets a 401 that says "api key has been revoked" and to create a new key in the dashboard, and an expired key says "api key has expired", instead of "api key not found".
- ad5551a: Staff can now change the speed limit of the chat transcript backfill from the admin page "Chat transcript backfills": the most messages a run seals a second, all chunks together. A running backfill reads the limit again every few seconds, also while a chunk waits, so a change applies within seconds with no restart. The limit is 300 a second until staff change it, and can be set from 50 to 3,000. When the worker cannot read the limit, it keeps the last one it read, or 300 before it read any. When the page cannot read it, it still shows the run and lets staff save a new limit. The run's rate on the page is now labeled as an average.
- 6e7b205: Staff can seal existing chat messages into encrypted transcripts from the admin dashboard. One backfill covers any number of organizations, or all of them, and seals 4 chunks of 1,000 messages at once in the background. The page shows the progress and the time left of the whole backfill, and how much of every organization is encrypted. Staff can pause, resume or stop the backfill at any time.
- dd818c2: Staff can dry-run the daily idle API key revocation from a new Idle keys tab on the admin app's Revoke API keys page. It shows a snapshot of idle keys by organization, with each kill switch read afterwards, and downloads it as JSON. Staff can also run it now: the run happens in the request with the same kill switch and audit log as the daily run, and the page lists every key it revoked, also when the run stops early. Each key's audit entry is the same as the daily run's. The daily schedule is unchanged.
- af979ec: Staff can pause non-marketing email for an organization from its admin detail page or Admin MCP. Organizations demoted after an enterprise trial are suppressed automatically. Suppressed queued messages stay discarded when eligibility is restored, while critical security notices, customer email preferences, and marketing subscriptions retain their existing behavior. Manual changes are recorded in the staff audit log.
- bf37349: MCP server health in the admin dashboard and the Admin MCP `describe_mcp_server_health` tool now show an MCP sign-in's inactivity timeout next to its configured maximum session length, and each Client's connection limits (inactivity timeout and maximum). The maximum is an upper bound: people may choose a shorter length when they sign in. Limits that are not set read as none. A stored limit that the server would not enforce as written, such as a zero or sub-hour value, makes the health read fail with an error naming the field rather than reading as unset.
  
  The Platform MCP `get_my_mcp_connection_status` tool now returns `connection_inactivity_timeout` or `connection_maximum_reached` when a Client's connection limit currently prevents use of a person's connection, instead of a generic expiry. This includes servers that offer more than one way to connect, when the person had one earlier connection. Reconnecting restores access. The migrate-between-projects workflow now says that session limits are not carried to the target, whose MCP sign-in starts with a 1-week inactivity timeout and a 45-day maximum.
- ea022ed: Staff now set each project's chat transcript mode on the Chat transcript backfills page of the admin dashboard, and the database stores it. Open an organization to see its projects, their mode and how much of each is encrypted. Move one project or all of them to shadow mode, then to encrypted mode once every message is sealed, which the server checks first. Every change is recorded for staff. The `GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS` setting only carries over the projects it lists, for one release. `GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS` and the `chat-transcript-shadow` and `chat-transcript-encrypted` PostHog flags are gone.

### Patch Changes

- b11948e: Filing a catalogue promotion's software factory intake ticket now hands its setup guide to the factory, unless a guide request or guide pull request is already in flight. Promotion then stops requesting or retrying that guide, and the admin catalogue shows its documentation status as "Software factory".
- d0864c5: Code catalogue entries can declare an `oauth_client` secret slot that names a global OAuth issuer. An entry whose required slot has no global client in an environment is hidden from the catalogue there and installs of it are refused. The admin catalogue view and the Admin MCP `get_registry_entry` tool show each slot as set or missing.
- ea23898: Manage light and dark icons for code-backed MCP catalogue entries in the repository, even when no icon has been added yet. Use `clearIcons` in `entry.json` to remove an icon explicitly. Staff can still edit icons for database-managed entries and live promotions until code takes over.
- daec555: Saved device integration credentials (MDM and GRC provider API keys and secrets) can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used makes syncs back off and retry without pausing the integration or asking for the credentials again, and saving new or changed credentials or settings reports that the key is unavailable. Turning the integration on or off still works.
- 9c6a9a6: The admin MCP server health page and the Admin MCP server health tool no longer show an MCP sign-in's classification. Every MCP sign-in is custom, so the field told staff nothing.
- a94f0c0: Staff can move an organization to enterprise in the admin app when its enterprise trial already converted to another tier, such as pay-as-you-go through checkout. Before, the account type change was refused and the trial could not be converted again, so there was no route to enterprise. The move also re-enables a chat key that was disabled because the pay-as-you-go subscription lapsed. An unconverted trial still goes through Mark as converted, and an organization already on enterprise is told so.
  
  When the organization has a linked Stripe subscription, the move opens a dialog that says what happens to billing, then changes the account type and sets the subscription to cancel at the end of its billing period, showing each step. When that subscription ends, its link is cleared and the organization stays on enterprise. A Stripe Checkout success for a contracted enterprise organization is now ignored with a warning in the logs, where before it moved the organization to pay-as-you-go. A contracted enterprise organization can no longer start self-serve Checkout.
- 62ce65e: The admin dashboard has an **Internal** switch on the organization overview for marking organizations that belong to Speakeasy employees. Internal organizations are muted in the organizations list, and the filter sheet can show only them or leave them out.
- bc50cb1: Removes the admin dashboard's Secret backfills page, its admin endpoints and the marketplace token and runner key organization backfill commands, now that both backfills have finished.
- 5a793de: Remove the Tailscale OAuth migration admin page and what was left of the retired Tailscale Kubernetes operator ingress. Every private network ingress runs on the tailnet gateway, so the network ingress `runtime` field now only reports `gateway`. Tailscale OAuth clients are now always sealed under the organization's own key: an organization's first private network connection creates its key, and the shared platform key is never used for them.
- daec555: Slack workspace tokens can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used leaves the workspace connected: syncs retry and report `encryption_key_unavailable`, tokens are not refreshed until the key can store the new ones, and connecting a workspace asks you to try again later.

## 0.17.0

### Minor Changes

- 927dd41: Let operators turn off Dynamic Client Registration per MCP sign-in. `userSessionIssuers.updateUserSessionIssuer` and `organizationUserSessionIssuers.updateIssuer` accept `dynamic_client_registration_admission_mode` (`enabled` or `disabled`), and both issuer views report the effective mode, which is `enabled` when unset. A disabled issuer refuses `/register` on every authorization server route with HTTP 403 `access_denied`, records the refusal as `registration_disabled` in connection health and as `denied_disabled` on `dcr.registrations`, and omits `registration_endpoint` from its RFC 8414 metadata. Clients registered before the switch keep working. The Platform MCP `get_mcp_client_admission` and `set_mcp_client_admission` tools read and write the mode, the consolidation preflight reports a differing mode, assistants explain a refused registration, and admin MCP server health shows the mode read-only.

### Patch Changes

- 91f8056: Risk findings in Postgres no longer store their matched text. Shadow MCP blocks and skill prompt-injection scans stop writing it, shadow MCP finding descriptions no longer include the server's URL or command, and a new cleanup on the admin dashboard's Secret backfills page deletes the text already stored. Exact and regex exclusions now apply only to ClickHouse findings. The Postgres to ClickHouse findings migration command and the Postgres mode of the preset sweep are removed, since both needed the matched text.
- d735858: Removes the risk results plaintext cleanup from the admin dashboard's Secret backfills page, since it has nothing left to clean.

## 0.16.0

### Minor Changes

- 76e0e27: Staff can now browse the AI client catalog in the admin dashboard. The new AI clients page lists every product stored in the database, with search and an option to show deleted products. Each product page shows its device signatures, the names it reports, its documents (whether each is on, is a pattern, and has been checked), and how many organizations block it. Products can also be found by name or ID from the command palette. The pages are read-only.
- 624109b: Staff can now review AI clients that are not in the catalog and completed a token exchange with an issuer that accepts any client. On a public server that exchange can happen without a user signing in. A new Review queue tab on the AI clients page in the admin dashboard lists them, with the clients seen by the most organizations first. Each client page shows which issuers and organizations saw it. Staff can dismiss a client, with a reason, or mark it customer-specific. A decision is final, and the client does not return to the queue.
- 8720309: Plugin publishing and marketplace downloads now use a verified GitHub repository ID. Staff can preview and apply bindings for existing repositories in batches, provision a replacement when the original repository cannot be verified, and replace an existing binding after a repository is deleted, renamed, transferred, or made public, or after the GitHub App is reinstalled. Staff activity labels the new binding events.

### Patch Changes

- 8c078f4: Automatic refresh of OAuth connections is now always on for every organization. The automatic session refresh policy setting is gone from the dashboard, the API (`productFeatures.setRemoteSessionAutoRefreshPolicy`), the staff admin dashboard, and the Admin MCP. Consent screens show auto refresh as on, and the background keepalive refreshes every eligible connection whatever its stored preference, except in disabled organizations.
- 35320ea: Remove the legacy packages feature. The `packages` and `integrations` services are gone, and `deployments.create` and `deployments.evolve` no longer accept `packages`, `upsert_packages`, or `exclude_packages`. Older clients that still send them alongside OpenAPI or function changes get a normal response and the values are ignored, but a request that only changes packages is now rejected for having no OpenAPI or function asset. Evolve and redeploy no longer copy package installs, so deployments become package-free over time. Deployments still return `packages`, always empty, so older clients keep working. Tools from a package that an existing deployment installed no longer resolve, though an MCP server can keep listing them for up to an hour from its toolset cache after rollout. The dashboard drops the Integrations page and the assistant onboarding `list_integrations` tool, and redeploy previews no longer count packages.
- 65296eb: Customer-supplied model provider keys are retired. The `modelKeys` management endpoints, the "Model provider keys" section in project settings, and the `custom_model_keys` product feature are removed. All inference now uses the organization's platform-managed keys.

## 0.15.0

### Minor Changes

- cb64547: Add a bulk disable to the admin organizations page. Upload a CSV with an `id` or `slug` column, review the matched organizations (id, slug, name, account type, and whether each is already disabled) along with any the file named that could not be found, then confirm. Each confirmed organization is removed from the whitelist and disabled in a single transaction, with the same audit events as disabling one at a time.
- 68d18fa: Add a staff switch in the admin dashboard that turns self-serve signup off across all organizations. While it is off, new self-serve organizations and self-serve trials are refused with a message pointing to sales.

## 0.14.3

### Patch Changes

- 2c4200a: Staff can preview and apply the plugin marketplace token backfill and the function runner key organization backfill from a temporary **Secret backfills** page in the admin dashboard. Both run inside the admin server, so nobody needs database write access or the platform key on their machine.

## 0.14.2

### Patch Changes

- 5a611c9: The admin encryption transitions list now shows only organizations with values for the selected use case by default, with how many values each has and when one was last written, most recently written first. Staff can switch to every organization or sort oldest first, and the state counts follow the filter.

## 0.14.1

### Patch Changes

- bb54618: Staff can move an organization's saved Tailscale OAuth clients to its organization key from a temporary **Tailscale OAuth migration** page in the admin dashboard, one step at a time: enroll, backfill and verify, finalize, then clear the platform-key copies.

## 0.14.0

### Minor Changes

- 477e3ab: Staff can download the original OpenAPI documents used by a toolset-backed MCP server from the Sources section on its admin health page. Source files are not exposed through Admin MCP or customer-facing tools by this change.

### Patch Changes

- 57a8691: The support matrix adds Claude · Unified Chat for Desktop and Web, the merged chat and Cowork view in the Claude apps. Claude Chat and Cowork are now labelled deprecated, and their rows and recorded coverage stay in place. On an organization's observed coverage, Unified Chat claims count toward the Cowork column for methods that report through the plugin's hooks, and toward Claude Chat for the Compliance API and inference hooks.

## 0.13.1

### Patch Changes

- d077556: Remove the external MCP fields from the API. Deployments no longer list external MCP sources, evolving a deployment ignores `exclude_external_mcps`, toolsets no longer carry external MCP header definitions, and the `externalmcp` tool type is no longer a valid tool filter. The deployment external MCP counts stay, always 0, so older clients keep working. The dashboard drops its external MCP views, warnings and OAuth auto-setup.

## 0.13.0

### Minor Changes

- c696162: Staff can see an organization's hooks installs on a new Hooks tab in admin and through Admin MCP: which versions each machine runs compared with the current release, how they were installed, which hooks endpoints they use, which machines have gone quiet, and how much traffic still reaches the legacy endpoints.
- e46d4fd: Staff can manage platform GCP credentials from a new Platform credentials section in admin: list them, create one, view its configuration, run a live identity check, edit it and delete it. A platform credential's identity can no longer be changed, and it can no longer be deleted, while Speakeasy-managed organization encryption keys still reach KMS through it. Renames are still allowed. Provisioning a managed organization encryption key now re-checks the platform credential inside its write, so a credential deleted or repointed mid-provision is refused rather than recorded.
- fb7bab2: Adds an Organizational Memory evals page. Staff can start a run against the demo organization's synthetic corpus with chosen answer, judge, summary and digest models, follow it to completion, and compare runs side by side by accuracy, valid citations, leaks, tokens, cost and latency.

### Patch Changes

- 593ae16: Staff can start Organizational Memory eval runs against the seeded demo corpus and list or read their results through a new admin API. Runs go one at a time, are capped per rolling 24 hours, and a run left unresolved past any workflow's lifetime no longer blocks later starts.
- fe585ec: The staff admin "Business Memory Extraction" control is now an "Organizational Memory" on/off switch with no cap input. Switching it on keeps a stored daily cap or sets the default of 100, and an organization whose cap is 0 now counts as off for Organizational Memory instead of showing the team memory tools while nothing gets summarized.
- d9f2b98: The upstream OAuth migration page no longer reports an organization as not migrated because of connections made through a gateway, which only ever need choices for the servers approved when connecting. Once enforcement is on, assistant profiles that no turn has used yet are shown separately instead of as work left to record.

## 0.12.0

### Minor Changes

- fe756cd: Staff can redeploy a project's active deployment from the organization's Projects page and through Admin MCP.
- 954c4a9: Staff can now view and set an MCP server's pinned login scopes from the admin dashboard's MCP server page, and `describe_mcp_server_health` reports them. Customer Identity settings no longer show pinned or requested scopes.

### Patch Changes

- 846b422: Staff Admin MCP write tools now apply changes directly instead of through stored proposals and browser approval. Each tool is named after its operation, for example `set_organization_feature`. The server instructions and tool descriptions require agents to get explicit user confirmation before every change, and the staff event trail now records each write's operation and target.
- 3041d9b: The setup wizard has a new Set up Claude Desktop group with two cards.
  
  - **Register Speakeasy's plugins in Claude** walks syncing the plugin marketplace in Claude.ai, marking the observability plugin Required, choosing how MCP plugins install, and allowing Speakeasy in Claude's network egress settings. Claude Desktop runs only plugins registered on the Claude organization, not a copy the device agent installs.
  - **Add Claude organization instructions** gives the organization instruction that moves every conversation in Claude's unified view into Cowork, where the observability plugin captures it, and explains how to check it. It shows only for Claude Team: Enterprise captures Claude sessions through the Compliance API and inference hooks.
  
  Both cards complete on their own once the first Cowork transcript arrives. Set up Anthropic admin controls now covers Claude Code server-managed settings, Cowork native monitoring and the Organization Gateway, and its traffic check points Cowork to Agent Sessions. Setup cards can now name the plans they need, so a card shows only when the organization's recorded stack has one of them. The support matrix gains a Cowork organization instructions method, and the Anthropic Enterprise Rollout preset includes the new group.
- e613d5a: The setup wizard no longer has a separate Create marketplace card or a Distribute MCP servers group. Distribute MCP servers is now a single card that publishes the plugin marketplace and lets you choose the servers to distribute, as every card that needs the marketplace already does. Saved onboarding playbooks that listed the group or the old card move to Distribute MCP servers when the server starts, and older setup links to either one open Distribute MCP servers. The Managed MCP Distribution preset lists the card instead of the group.

## 0.11.0

### Minor Changes

- ccfb531: Add an MCP Gateway column to the observed coverage matrix on each organization's record in the staff admin app.
  
  Every other column is an agent surface folded from a `hook_source`. The gateway is Speakeasy itself, so its evidence is read from the traffic it served rather than from what an agent reported: session activity counts non-hook `trace_summaries` traces carrying a toolset slug or a meta MCP server id, matching how the tool-usage reads classify hosted and gateway MCP servers; identity counts the calls bound to a person, stating calls bound only to a managed agent separately; policy enforcement counts distinct mediated executions a risk policy stopped, read from `risk_findings` rows with a non-empty `mediation_surface`.
  
  Two cells can never report for the gateway — it brokers tool calls rather than model calls, and shadow servers are by definition reached around it — so cells carry a new `na` status that reads as inapplicable rather than as a gap an integration could close. Cells also carry a `unit`, letting a column name what it counts when the capability's own unit does not fit: the gateway is measured in tool calls where an agent surface is measured in sessions.

### Patch Changes

- 8caefb9: Catalogue promotion no longer files a setup-guide request when the guide repository already has a guide for the promoted slug, or an open pull request changing it. Staff see "Guide already exists" or "Guide in review" with a link in the admin dashboard and Admin MCP. An open guide pull request is rechecked daily and flagged for staff after 14 days.
- 81c7576: The catalogue promotion review form now warns when the setup guide slug already belongs to a published guide, and suggests the existing guide's slug when the server's endpoint matches one. The Admin MCP promotion preview shows the same check. Publishing is unchanged.
- dbddb5a: The External MCP migration page and its admin API are gone from the admin dashboard now that the migration is finished. Past migrations still show correctly in audit logs, and deleting a toolset whose server was migrated still leaves that server working.
- 5aa992b: Make onboarding customization accessible from each organization's sidebar and Overview. Configure wizard steps and apply shared templates in a tenant-scoped workspace, with explicit save behavior and a separate recorded stack section.
  
  Allow organization-scoped updates only for the owning organization. Deploy the API before the Admin SPA. Do not roll back the server alone while the newer SPA is served.

## 0.10.0

### Minor Changes

- 8b2d0e2: Staff can store an Adoption Dashboard Link on an organization's overview in the admin dashboard. The link must be https, is cleared by saving an empty value, and is returned by the organization record and the staff Admin MCP organization summary.
- e94ce5d: Add Code Mode discovery for MCP gateways. A single execute tool runs ephemeral Python with tool search, schema descriptions and live authorized calls to hosted, remote and tunneled tools. All tools (frozen) and Specific tools reuse the catalogue fixed at consent from a fast cache; All tools (live) refreshes only approved members. Adding a member requires new consent. Settings, consent and Inspect support connection overrides, execution results and nested-call outcomes.
  
  Organization gateway connections can choose Code Mode on the consent page too, searching and calling approved tools across projects the person can reach.
  
  Code Mode is off by default and rolled out per organization: Speakeasy staff enable it from the admin dashboard's organization Features page. New selections also require a configured code runtime.
  
  Assistant runtime discovery skips terminating sandbox pods when selecting a running pod.

### Patch Changes

- 4ee1ad2: Browse and search the enabled staff Admin MCP tools on the setup page before connecting a client, with descriptions and access labels for reads, approval flows, and direct writes.
- 0908c44: Organizations can now be granted the default auth permissions the mandatory auth client check needs: everyone's and each agent's use of their own personal connections, shared clients for whoever can connect to a server using them, and a policy for each legacy API key that has none. An offline backfill grants them for every organization and records each grant it writes, so a rerun never restores one an admin removed; the upstream OAuth migration grants them for the clients it records, and new organizations start with the personal default. Role permission counts no longer include these provisioned permissions.
- c7d8212: Assistant turns now bind a versioned execution-selection profile that records, for each MCP server the assistant reaches, which typed auth client its turns use, kept separately for turns run for an identified user and turns run as the trigger's workload. A server several clients could serve, or only a personal connection could serve on a turn with no user, is reported instead of guessed. The upstream OAuth migration records profiles for every assistant trigger and reports what still needs configuring. How turns authenticate upstream does not change yet.
- 2ec5a32: Staff can now turn on upstream auth enforcement per organization from the upstream OAuth migration page, and only once its auth clients, credential choices and assistant profiles are recorded. Under enforcement each request is served with the auth client its credential chose, assistant turns with the one their profile names, and using that client requires permission; a credential with no usable choice is asked to reconnect rather than served with another client. Valid credentials from another organization are refused on an organization's public servers instead of being served anonymously. Turning enforcement off returns the organization to the previous behavior within a minute.
- c1a55fb: The upstream OAuth migration now names, on every live credential's choice for a server, the one typed auth client that serves it, and reports coverage by credential class (interactive, ID-JAG, dashboard-minted, workload and agent sessions). A choice that several auth clients could serve is listed for an administrator to resolve instead of being guessed, and choices whose client is gone or no longer fits the server are listed as needing a reconnect.
- 05e84c0: Allow staff to explicitly promote remote MCP servers despite health eligibility criteria through the admin dashboard and Admin MCP, recording the override in the audit log. Run automatic eligibility reviews weekly while keeping setup-docs delivery hourly. Exclude matching catalogue URLs from discovery and the default promotion queue and notify staff after rejection, archival, and restoration.
- dba7b6a: Validate catalogue promotion titles and descriptions against the 100-character catalogue limit. Show field-specific guidance without discarding reviewed input, and return actionable length errors through the admin API and Admin MCP.
- 4a3531f: The server no longer reads the retired OAuth proxy link on toolsets. A hosted MCP server that still carries the link can now change its visibility, it is no longer reported as requiring OAuth unless it has a sign-in provider or an external OAuth server, admin server health no longer reports `oauth_proxy` as its legacy authentication, external MCP migration no longer warns about the link, and deployment evaluation counts only an external OAuth server as configured OAuth.

## 0.9.5

### Patch Changes

- 414c2d2: MCP tool calls that answer HTTP 200 with a result carrying `isError: true` now count as `failed` in MCP server health, Platform MCP diagnostics and drill-down, and per-user error flags. Before this change they counted as successes. `failed` is the same class hook-observed tool errors already use.
  
  Remote MCP proxy and playground tool-call rows now record the tool's verdict, and the proxy logs in-band tool errors at warn level, without the result body. When a server's only failures are tool errors, fault attribution reports `tool_error_dominant`; tool errors no longer dilute status-based majorities.
  
  Hosted calls are reclassified back to 2026-10-15, when their rows began recording the verdict. Older hosted rows, and remote rows from before this deploy, still count as successes. The dashboard charts, project overview, tool usage summaries and tool-call search still classify by HTTP status only.

## 0.9.4

### Patch Changes

- e2ab479: The typed auth client backfill now also records static credential and pass-through clients from a source's credential headers, copies credential headers onto upstream OAuth clients, and records EMA clients from ready identity chaining bindings. It keeps copies and scopes in sync, retires what the configuration no longer yields, runs each phase independently under a per-organization lock, and reports per-kind counts and why anything is unresolved.
- 03b4725: Record a typed auth client for every upstream OAuth client an MCP server uses, as a separate step of the admin upstream OAuth migration, retire backfilled records whose association or client is gone, and mark servers that offer one as needing upstream authentication where that is still undecided. Nothing reads these records yet.

## 0.9.3

### Patch Changes

- 23b1010: Add a guarded staff Admin MCP proposal for adding a new MCP server to the registry, with schema validation, a full-record approval preview, duplicate-name checks at prepare, approval and execution, and a receipt that commits with the entry. Drop the outdated note that customer catalog reads still use Pulse from the admin registry pages.
- 27d5b6c: The MCP server health page's copied investigation prompt now tells ForgeBot to use the Speakeasy Admin MCP server.
- 56ac009: Add "Open in Stripe" links beside the Stripe customer ID and Stripe subscription ID on the admin organization record. They point at the live or test Stripe dashboard to match the admin API's Stripe key, and are hidden when no Stripe key is configured.

## 0.9.2

### Patch Changes

- 4c811b0: The admin command palette lists enterprise organizations first, then pro and pay-as-you-go, then free, then any other account type. The organization list and the staff Admin MCP `find_organizations` tool accept the same `account_tier` sort.

## 0.9.1

### Patch Changes

- 4470b2a: Global identity providers created or rediscovered in the admin app keep the authorization grant profiles their discovery document advertises (including the ID-JAG profile), so identity chaining no longer reports them as unsupported. Providers entered by hand omit the field, so the server does not treat them as discovered. Saving a global provider with a changed issuer URL and no rediscovery sends an empty grant profile list.

## 0.9.0

### Minor Changes

- 31aacf8: Staff can see every paying customer's estimated usage on one admin page. Customer usage, under Platform management, shows each customer's estimated cost over time in a grid of cards, bucketed by that customer's own billing cycle, with this cycle's spend, the change against the same point last cycle, and the product breakdown. Search, plan filter, sort, product selection, interval, and the cumulative toggle apply to every card and are kept in the URL.

### Patch Changes

- 3ee542c: Organization admins can set a remote identity provider to send no scope instead of its whole supported list when a sign-in has no other scope source. The provider's Overview, Settings and the admin issuer and server health views show the setting. The issuer scope override is now chosen from a picker of the provider's supported scopes.
- 35b67b5: User-facing text now names the product Speakeasy instead of Gram across the dashboard, admin dashboard, CLI help and output, server error messages, consent pages, MCP server info, and API descriptions. HTTP header names, environment variables, package names, and code identifiers are unchanged.

## 0.8.0

### Minor Changes

- 1da2e80: Add a health page for each MCP server in an organization's MCP servers list, showing its authentication setup, sign-ins, linked upstream accounts, tool call outcomes per day, a Platform MCP investigation prompt and Datadog log links.

## 0.7.0

### Minor Changes

- dfe104d: Onboarding use cases and playbooks in the admin dashboard. Staff create use cases and playbooks on a new Use Cases & Playbooks page: a playbook is ordered top-level steps that belong to a use case, shared and possibly its default, or to one customer, never both, and every playbook is checked for prerequisites. An organization's Overview page shows its assigned playbook and links to the page scoped to that organization, where staff write it a playbook of its own or assign it a shared one, refused when the recorded stack does not support a step. A shared playbook is a template: assigning it gives the organization a copy of its own, so later edits to the shared playbook never reach an organization already on it. The onboarding survey assigns a use case's default playbook and the customer setup wizard walks the assigned one. The preset selection editor and its Admin API are gone, the Admin MCP diagnostics tool reports the assigned playbook instead, and the Admin MCP's onboarding write proposal assigns a playbook, by ID or by use case, in place of setting task visibility. Enable it with the `assign_organization_onboarding_playbook` write operation.
- a49b065: Onboarding stack and step catalog in the admin dashboard. Staff record an organization's stack, meaning the vendors it uses with the organizational plan it is on for each and its device management, on the organization's Overview page; the vendor, plan and product lists come from the support matrix catalog, which now carries plans and files every product under its real vendor. Setup steps can nest one level under a group, whose status follows its cards: observability in other platforms and MCP distribution become groups over their cards. The catalog is mirrored into the database at start-up and shown read-only on a new Steps page, where a prerequisite links to its own row.

### Patch Changes

- b177711: Staff can map Okta Integration Network applications to Gram-owned MCP catalog entries through the `com.speakeasy.ai/okta` metadata namespace. The registry validates the mapping, keeps each OIN application name on at most one entry, and returns the mapping to registry consumers as public catalog data.
- b34e9dc: The staff registry editor proposes Okta application names for a catalog entry from the names observed across synced tenants, matched by vendor domain, title or tenant label, and lists observed names no entry claims yet. Proposals are confirmed by hand; nothing is applied automatically.
- 52bb406: Add a temporary staff-only control for enabling role-based plugin distribution per organization, with audited Admin MCP approval.

## 0.6.2

### Patch Changes

- 27e22f1: Staff can record a Stripe subscription ID for a PAYG organization that does not have one yet. The admin API checks that the subscription belongs to the organization's Stripe customer, and stores the billing-cycle anchor Stripe returns, before saving it.

## 0.6.1

### Patch Changes

- d0945f1: Add a Demo organization link to the admin sidebar that opens the explore demo org in a new tab.
- d24e7a1: Add an "Open in WorkOS" link beside the WorkOS org ID on the admin organization record. It appears when the organization is linked to WorkOS and the admin API has `WORKOS_ENVIRONMENT_ID` set.

## 0.6.0

### Minor Changes

- f480067: Add an MCP Servers view to the admin organization navigator that lists a project's MCP servers with their URL, visibility, source and creation date, and copies a server's URL in one click.
- f01aad0: Add an observed support coverage matrix to the staff admin app, on each organization's record.
  
  A new `admin.getSupportCoverage` endpoint reports, per consuming surface, evidence for session activity, policy enforcement, identity attribution, token usage and shadow MCP exposure. Policy enforcement joins `tool_call_blocks` to session summaries via `chat_id`; identity counts sessions bound to a named user separately from those bound only to a device hostname; shadow exposure is derived from `trace_summaries`, which already carries the MCP server URL and hook_source on the same trace.
  
  Every `(capability, surface)` pair is returned with an explicit status so evidence found and evidence absent stay distinct, and hook sources the fold does not recognize are reported rather than dropped. Folding a raw `hook_source` onto a surface now happens server-side in `internal/agentsurface`.
  
  The integration cards beside the matrix read from the operator-editable support matrix catalog, ranked by how much of that organization's missing coverage each method would close.

### Patch Changes

- 35060d1: Protect active identity-chaining bindings during issuer lifecycle changes. Block unsafe issuer deletion and consolidation, and show binding counts and explicit unlinking guidance in the dashboard and admin migration review.

## 0.5.2

### Patch Changes

- 718a2e9: Add staff controls for onboarding presets and explicit task selection, with confirmation before replacing a draft. Seed a customized Security selection for the demo organization.

## 0.5.1

### Patch Changes

- aa2f201: Records the flow that created an organization and shows it as "Created via" on the admin organization record, marking organizations created through the platform-admin prospect flow. Organizations with no recorded source read as "Not recorded".

## 0.5.0

### Minor Changes

- 52ebc1b: Add an admin spend breakdown API and organization billing visualization for every account type, including organizations without a Stripe subscription. Reuse exact server-calculated storage, per-scanner risk, and MCP egress estimates at current PAYG list prices, with product selection, billing-cycle and custom date ranges, daily/weekly/monthly grouping, and cumulative views. These usage comparisons are not invoices or contracted charges.
  
  Display USD amounts rounded to two decimals while retaining exact arithmetic. Use consistent, theme-aware product colors across spend and usage graphs: blue for storage, purple for risk scanning, and amber for MCP.
  
  Preserve the last successful estimate while changing date ranges and if a new range fails to load. Distinguish nonzero amounts that round to zero with a sub-cent marker rather than displaying them as zero.
  
  Keep the customer spend endpoint restricted to PAYG organizations. Admin requests require the existing admin authentication and resolve the requested organization by ID or slug.
- 8fa1872: Add a shared admin support matrix with CSV import, editable coverage, and integration recommendations that include remaining coverage gaps.

### Patch Changes

- 9059ae1: Allow staff to enable Tailscale private access for an organization from the admin feature controls without requiring a separate PostHog rollout flag.

## 0.4.3

### Patch Changes

- 6f6ab02: Replace the admin trial extension action with Change end date. Operators can shorten or extend a running trial to any future UTC calendar date, with an audit record of the previous and new end dates. New and restarted trials still default to fourteen days.

## Unreleased

### Minor Changes

- Add totals-only organization meter usage charts for storage, MCP bandwidth,
  and risk scans, with daily, weekly, monthly, and cumulative views, billing
  cycles, shareable date filters, and an authenticated admin usage endpoint.
  Admin startup now requires primary and read-replica ClickHouse connections;
  meter usage reads from the replica without a telemetry enablement flag.
  Filter changes retain the previous report with an updating indicator and
  matching labels; chart axes use integer ticks for small usage quantities.

## 0.4.2

### Patch Changes

- f5fb216: Operators can start or restart an enterprise trial from the admin organization overview trial panel, including orgs that never trialled and expired trials that have not converted or been demoted.

## 0.4.1

### Patch Changes

- fc61b11: Group standalone admin navigation into Account Management and Platform Management sections.

## 0.4.0

### Minor Changes

- 496e62c: Add a Cmd+K command palette to the admin dashboard for jumping straight to an organization, to a record's own views, or to a top-level page.
- e28870b: Expose standalone admin global issuer management and regenerate SDK metadata while preserving legacy internal SDK operation naming.
- 7e1671c: Expose standalone admin image upload and public serving endpoints with a generated browser SDK.
- 12d48b3: Make the global issuer catalog, configuration editor, and convergence views available in standalone admin navigation.
- 8266e86: Give each organization matched in the admin command palette a nested "Open in Dashboard" row, so the dashboard handoff is reachable without first opening the record.

### Patch Changes

- 3f98bc4: Prepare issuer convergence controls with candidate preflights and migration feedback.
- de99bbf: Prepare issuer form payload helpers that preserve discovery metadata and explicit clearing semantics.
- b25b71c: Prepare issuer configuration rendering with safe documentation links and preserved stored metadata.
- 55f744a: Prepare shared issuer queries and logo loading, evicting deleted issuer cache entries before refreshing lists.
- 58470a1: Prepare shared metadata refresh and confirmed deletion actions with deletion-aware cache invalidation.

## 0.3.2

### Patch Changes

- cb77818: Allow admin operators to assign an initial Stripe customer ID only when both billing identifiers are unset. Fetch customer details from Stripe for an explicit confirmation and revalidate the customer before saving, without overwriting existing billing data.
- cb77818: Show copyable Stripe customer and current subscription IDs on admin organization overviews, including customers without an active subscription.

## 0.3.1

### Patch Changes

- c71902b: Show completed trial status, tier, lifecycle date, and original end date on the organization overview.
- 4adf330: Show live trial state, tier, UTC end date, and automatically updating time remaining on the organization overview.
- e5e23be: Add an organization Activity view showing cursor-loaded audit history with event surfaces, actor and subject details, snapshots, and metadata.
- 338bc97: Remove legacy free-trial timestamps from admin organization responses now that trial state and lifecycle dates come from factual trial records.
- 56f835b: The admin organization detail endpoint now reports a trial's stored tier, conversion date, and demotion date. These factual fields come from the trials table and are absent for organizations that never trialled.

## 0.3.0

### Minor Changes

- 2baff19: Allow platform administrators to configure per-key inference limits from the billing admin page.

### Patch Changes

- a232927: Admin organization billing now reports complete monthly inference spend history and shows a graph once two consecutive months are available.

## 0.2.4

### Patch Changes

- c1eae5f: Bill both customer-facing and platform-initiated inference spend for PAYG organizations.

## 0.2.3

### Patch Changes

- 6ca1771: Work the admin organization record's Projects and Members as proper views. Projects gains an MCP Servers count and drops the raw id column; Members gains a monogram, reads "Never" for a member who has never signed in, and drops the id column. Both draw oldest first, count their rows above the table, and keep their empty state. The Projects nav item keeps its count for every organization except the one-project case it already shortcuts.

## 0.2.2

### Patch Changes

- 3a8f15f: Add pay-as-you-go as a first-class billing tier across server entitlements, management API tier data, and dashboard and admin tier controls. PAYG organizations receive enterprise feature access with capped PAYG billing behavior, and Stripe-authoritative tier state cannot be overwritten by stale Polar data.

## 0.2.1

### Patch Changes

- d375c27: Platform admins can now create an organization from the organizations list. The
  endpoint shipped without a caller, so opening an organization still meant leaving
  Gram for the WorkOS dashboard. A Create organization button sits at the end of
  the toolbar, takes a name, and creates the organization.

  What it creates is deliberately plain: no members, not whitelisted, no trial, and
  on the free tier. The server validates the name exactly as self-serve signup
  validates it, so an operator cannot name an organization something a customer
  could not have named it.

  The list is fetched again after a create rather than having the new row written
  into the page on screen. Where that row belongs depends on the sort, the filters
  and the page the operator is on, so putting it anywhere by hand would put it
  somewhere the server would not have. For the same reason the confirmation names
  the organization that was created and says the list may not show it: a list
  filtered to running trials is right to leave a new free-tier organization out,
  and the operator still needs to be told the write landed.

  A refused name leaves the dialog open with the name still in it and the server's
  reason beside it, because a rejected name is one the operator wants to edit
  rather than retype. A deployment with no WorkOS configuration refuses this way
  too, so it reports that it cannot create organizations instead of failing
  silently. A refusal also leaves the list as it found it, so pressing Create while
  the list is still loading cannot leave the table saying there are no
  organizations. While a create is in flight, the confirm button, the cancel button, the
  close control and the Escape key are all held, so one press creates one
  organization.

- 06d079f: An organization record's Overview now reads as three named groups rather than
  one flat list of facts. Identity carries the name, slug, organization id, WorkOS
  id and the created and updated dates. Plan carries the account type and the
  trial. Access carries Whitelisted and Disabled at.

  Whitelisted keeps its name and sits on its own, because it gates the
  organization's access to the platform rather than expressing a preference.

  The slug, the organization id and the WorkOS id can each be copied with one
  click, the same control the organizations list already uses when you peek at a
  record. An organization with no WorkOS id gets no copy button rather than a
  button that copies a dash.

  The Members row is gone from the Overview. The record's own nav already counts
  members, so the row said the same thing twice.

- a595516: An organization record's editable facts are now committed one at a time. The
  save bar that sat under the whole record is gone, along with the draft it wrote
  into, so the record no longer holds an unsaved change.

  Changing the account type, or the Whitelisted switch, raises a confirmation
  naming that one change and nothing else: "Account type: pro → enterprise." The
  write that follows carries only the field that was changed. A change that is
  not confirmed is never written, and the control goes back to reading the record
  on its own.

  Both controls are held while a write is in flight, so one record cannot take
  two writes at once. Every write now reports through the record's own reporter:
  spoken on success, and both spoken and shown on failure, in place of the error
  line the save bar used to carry.

- 234bbcb: An organization in the admin app is now a record rather than a page. The
  sidebar drops the global nav while an operator is inside one and shows the
  record instead: a row back to all organizations, the organization's name with
  its account type and trial state under it, and Overview, Projects, Features and
  Members, with a count beside Projects and Members. Features is the one item that
  leaves the admin app: it opens that organization's feature list in the Gram
  dashboard, in a new tab, and the row is marked so an operator can tell before
  clicking. An organization with one project
  carries no count and its Projects item opens that project. The breadcrumb above
  reads Organizations, then the organization by name, then the view.

  Each of those views has its own address, so a link to one organization's
  members opens on its members, a refresh stays where it was, and the back button
  walks back through the views rather than out of the record. A project opened
  from the list stays inside the record it belongs to, and the record's name,
  trial and actions stay on screen above it.

  The record's name, account type and trial now sit in a header at the top of
  every view, beside Open in Gram and Disable. An organization on a live trial
  also gets a callout naming the day the trial ends, with Extend trial beside the
  date it acts on. An organization that never trialled shows no trial mark at all.

  The facts themselves are unchanged, apart from one thing worth knowing before
  you read a date: dates in the moved content are now the server's day in UTC with
  no clock time, the same reading the organizations list has always shown. The
  Members table's Last login and Overview's Updated used to carry a time of day in
  the reader's own zone and no longer do.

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

- 0f51b62: Let a platform admin put a demoted enterprise trial back on from the
  organizations list. The endpoint has been there since the demotion sweeper
  shipped, and nothing in the admin app called it, so a demotion was one-way from
  the admin app and undoing one meant a hand-written API call.

  Re-arm trial sits beside Disable and Extend trial, in the row menu and in the
  peek panel footer, and it is offered on a demoted trial and on nothing else. A
  trial that has converted or is still running is refused by the server, an
  expired one has not been demoted yet, and Extend trial covers the trials that
  are running: the two actions are never offered on the same record.

  The confirmation says what the action does rather than what its day count
  suggests. Re-arming restores the organization's account type, brings its model
  provider keys back, takes it out from behind the book-a-demo gate, and starts a
  fresh trial of the given length counted from now, not from the date the old one
  ended on. That is a different action from extending, which only adds days to an
  end date.

  The day count starts at fourteen days, the trial length the rest of the system
  assumes, and a count the server would refuse is refused in the browser instead
  of being sent. A request the server rejects leaves the dialog open with the day
  count intact, so the operator adjusts the attempt rather than retyping it. The
  row repaints from the answer, so an organization does not move out from under
  the operator who just acted on it.

## 0.2.0

### Minor Changes

- 29c9b8b: Peek at an organization beside the list. Every row in the admin organizations
  list carries a peek control that docks a 400px panel next to the table instead
  of leaving the page, so the search term, the filters and the scroll position
  all survive the look-up. The panel shows account type, trial end, member count,
  creation date and both ids, with a copy control beside each id that confirms
  with a check. The table narrows to Name, Slug and Type while the panel is open,
  and gives the operator's own column choices straight back when it closes.

  The control takes the mouse and the keyboard alike. It reports whether its own
  panel is open, and it closes the panel it opened. Arrow Down and Arrow Up walk
  the panel through the rows on screen and scroll each one into view, and Escape
  closes it. Every close puts the keyboard back on the control that opened the
  panel. A screen reader is told which organization the panel is showing, each
  time the panel opens, moves to another row, or closes.

### Patch Changes

- e0baacf: Let a platform admin set one account type on many organizations at once. Ticking
  rows in the organizations list turns the strip above the table into a bulk
  control: it counts what is ticked, offers the account types the server accepts,
  and reads the count and the target type back in a confirmation before anything is
  written. Nothing is written until that confirmation is accepted.

  The ids come from the ticked rows and from nowhere else. There is no field that
  takes an id, because the write matches an id case-sensitively while the list
  search matches case-insensitively: an id pasted in the wrong case would come back
  as missing while the row it names sat on screen.

  An id the server matched no organization to is named on screen after the write,
  by the organization the operator ticked, rather than being counted silently as
  done. The selection is dropped whenever the operator pages, sorts or filters, so
  an account type cannot be set on a record that scrolled out of view.

  Row selection is opt-in for the shared admin table. A page that does not ask for
  it renders exactly as before. The checkbox column is pinned to the left edge, the
  way the actions column is pinned to the right, because the list is wider than the
  window and the control that picks rows would otherwise scroll out of reach.

- e38546e: The admin organizations list now filters on sets rather than one value at a time: `account_types` takes several account types, `trial_states` takes any of running, ending soon, expired, demoted, converted or none, and `disabled_states` takes active, disabled or both. An empty set means no filter, except `disabled_states`, where an empty set still means active only. A value outside the known list matches nothing rather than failing the request, so an operator pasting a colleague's URL gets an empty table instead of an error. The total reported alongside the page counts the same filtered set, trial state included.

  This is an expand step. The single-valued `account_type` and the `include_disabled` boolean both still work: `account_type` joins `account_types` as one more member of the same set, and `disabled_states` overrides `include_disabled` when supplied. Keeping them lets the server ship before the dashboard changes. Retiring them is a separate contraction step.

- 83ca4ea: Gather the organizations list's two row controls into one Actions column, pinned
  to the right edge of the table. Peek and the row menu used to sit in two
  separate columns ahead of the name, which put two controls between the operator
  and the thing they came to read, and left the row's first column carrying
  nothing they could name. They are now one cell at the end of the row, peek
  first, sized to its contents so it does not read as an empty gutter.

  Pinned rather than merely last, because the list is wider than most windows. A
  trailing column that scrolled with the rest would start life off the right edge:
  in a 760 pixel wide window it sat 227 pixels past the edge of the viewport, so
  neither control could be seen or clicked until the operator scrolled the table
  sideways. Pinned, both are on screen from the start and hold their position
  while the columns scroll underneath them.

  The pinned cell takes its colour from the row it belongs to rather than a flat
  one of its own, so it stays invisible as a cell: it matches the highlight on the
  row being peeked at, and it matches the hover. To give it something opaque to
  inherit, rows in the organizations list now carry a background of their own, and
  their hover and open-menu highlights became fully opaque. A translucent
  highlight was painted twice on the pinned cell, once by the row and once by the
  cell stacked above it, which made it visibly darker than the rest of its row and
  let the scrolled columns show through it. Only this list changes; every other
  admin table keeps the highlights it had.

  Alt+click a row to peek at it, which the peek panel's first release had and then
  lost. Plain click still opens the organization, and the peek button in the
  Actions column still peeks, so the gesture is a shortcut rather than the only
  way in. It works on any part of the row including the organization's name, whose
  link would otherwise treat Alt+click as "save link as" and start a download;
  verified in Chromium that the download does not happen. Holding Alt together
  with Ctrl, Cmd or Shift does not peek, but it still cancels that download rather
  than leaving the operator with an HTML file they did not ask for.

  Ctrl, Cmd and Shift without Alt still belong to the link, so opening an
  organization in a new tab or window works as it did. Used anywhere else in the
  row they now do nothing. Until now they fell through and navigated the list away
  in the current tab, which took the list out from under the tab the operator was
  opening.

  The Actions column cannot be hidden from the Columns menu, which would otherwise
  put peek and every write out of reach of the whole list.

- b5c1aa8: Let a platform admin narrow the organizations list by account type, trial state
  and status, picking as many values in each as they need.

  The toolbar carries one control per group. Any of them opens the same sheet, on
  the group that was pressed, and each group is a multi-select: Type takes any of
  free, pro and enterprise, Trial takes any of the six states the rows show, and
  Status takes active, disabled or both. An empty group is a default rather than
  an empty result, and each control says its own: all types, all trial states,
  active only.

  The trial options read from the same map the trial badge on the row renders, so
  the filter and the rows it returns cannot say different words for one state.

  Nothing reaches the table until the operator applies. Picking three values
  otherwise costs three requests and shows two lists nobody asked for on the way
  to the one they did. Escape closes the sheet, discards the edit and puts the
  keyboard back on the control it opened from. Clear all resets every filter and
  leaves the search term alone: the term is not a filter this sheet holds.

  The chosen filters live in the URL, so an operator can paste the view they are
  looking at and get the same rows back. Applying returns to the first page and
  keeps the sort. Values are ordered as the pickers offer them and deduplicated,
  so two operators who chose the same filter in a different order send one request
  and share one cache entry. An account type from outside the offered list is kept
  rather than dropped, because dropping it would widen a link's view while the
  control still read "all types".

  The request now sends `account_types`, `trial_states` and `disabled_states`, each
  repeated once per chosen value, in place of the single `account_type` and the
  `include_disabled` flag.

- 4bc2406: Fix several ways the organizations list left a keyboard operator without an
  answer while the peek panel was open.

  The panel is now a tab stop with a visible focus ring. Arrow Up and Arrow Down
  on it walk the peek from record to record, and before this the only way to reach
  it was the focus it took when it opened: one Tab to the close button and record
  navigation was gone until the operator went back to the row's peek control.

  The panel's arrow keys now reach only the panel itself and the peek control of
  the row it is showing. Every other control under the list keeps its own keys
  back: Arrow Down on the pager, or on a button inside the panel body, scrolls the
  way it does anywhere else instead of walking the panel to a record the operator
  is not looking at and swallowing the scroll on the way.

  Escape is scoped wider, because it has no scrolling of its own to lose. It
  closes the panel from anywhere inside it, the buttons in its body included, and
  puts the keyboard back on the peek control of the row that was open. It still
  does nothing on the pager, and a tooltip or menu opened from inside the panel
  still takes the first Escape for itself.

  The Columns control also works again while the panel is open. The panel
  overrides six columns: it hides five, and it forces Name on. A menu click on
  any of those used to do nothing an operator could see, because the panel's
  override outranked it. Checking one the panel hides snapped the checkbox back
  with no column and nothing said, and unchecking Name was worse: that one looked
  like nothing had happened, then took the Name column away later, when the panel
  closed.

  Toggling any of the six now closes the panel and applies the change in the
  same moment, and says which way it went, because toggling a column is asking
  for that column. A column the panel does not override leaves the panel where it
  is, and the keyboard stays in the Columns menu either way.

- 657bbd6: Show a platform admin how much work the organizations list is holding, in a
  strip of three figures above the table.

  Organizations counts every organization on the platform and says how many were
  created in the last seven days. Trials ending in 7 days counts the trials in the
  `ending_soon` state. Disabled counts the switched-off organizations and says how
  many were switched off in the last seven days.

  Each figure is a control. Pressing one filters the table to the rows behind it,
  replacing whatever was filtered rather than adding to it, and clearing the
  search term the figure never counted.

  The figures describe the whole platform, so they do not change when you filter
  the table. Disabling an organization, re-enabling one or extending a trial moves
  a figure, so each of those refreshes the strip.

  Applying a filter set, from a figure or from the filter sheet, now returns to
  the first page even where the set applied is the one already on.

  The Status control now names the view it is showing, "Active and disabled",
  where it used to count it as "2 selected".

- afb8e53: Let a platform admin disable an organization, re-enable it, and extend its
  enterprise trial without leaving the organizations list.

  Every row carries a menu with those actions, and the peek panel repeats them as
  buttons in its footer, so the operator acts on the record they are already
  reading. The menu offers Disable or Re-enable, never both: which one it shows
  follows the row, so a record disabled a moment ago offers the way back
  immediately. Extend trial is offered only for a trial that is running or ending
  soon, and never for a disabled organization, whose trial runs on while every
  member is locked out.

  Disabling asks for a confirmation first, because it takes Gram away from every
  member of the organization until it is re-enabled. Re-enabling does not: it
  gives access back, and a second press costs a request and nothing else.

  Extending asks for a day count, starting at 14. The days are added to the date
  the trial ends on now rather than to today, so extending it early does not
  shorten it. A count outside 1 to 365 is refused in the dialog, with the reason,
  before a request the server would reject leaves the browser.

  The list repaints from what the write answered, with no second request behind
  it, so the row and the panel show the new state as soon as it lands. A read
  already in flight when the operator acts is dropped rather than left to finish,
  because it answers with the row as it was and would put that back over the
  write.

  A write that failed says why. A write made from a dialog reports inside that
  dialog. Re-enable has no dialog, so its failure raises a message above the list
  that stays until it is dismissed or the next write succeeds. Every outcome also
  goes through the polite region the list already announces the peek with, and the
  keyboard returns to the control that opened the dialog rather than to the top of
  the page.

- 6d39432: A pasted organization id or WorkOS id in the admin organizations search now finds a disabled organization, because investigating a suspended organization is a leading reason to paste an id. Both id matches also ignore casing, so an id that arrived lowercased from a log pipeline still lands on the right organization. The search term is trimmed of surrounding whitespace, and % and \_ inside it match literally instead of acting as wildcards. An id match still respects the account type, trial state and cursor filters.
- d53ce10: The admin organizations search now matches a pasted organization id or WorkOS id, so an engineer who pastes an id lands on that organization instead of an empty list. Both id matches are exact; name and slug keep matching as a case-insensitive substring.
- cff9f27: Scroll a long list in the admin app and the table moves, not the page. The
  search box, the filters and the pagination row hold their places while the rows
  travel under them, and the sidebar and the page header stay on screen
  throughout.

  Until now a list longer than the window grew the whole page instead. Reaching
  the fiftieth organization carried the search controls off the top of the screen
  and left the pagination row somewhere below the fold, so an operator who wanted
  the next page, or wanted to change a filter after reading the rows, had to
  scroll the document back up to find the controls again.

  Every page in the admin app gains the behaviour. Anything taller than the window
  now scrolls within the layout, and the shell around it stays put.

- af17932: The admin organizations endpoint can now sort and page. A caller names a column, a direction and a 1-based page number, and gets that page back together with the number of organizations the filters matched. Sortable columns are name, slug, account type, member count, created date, disabled date and trial end date; an unknown column or direction falls back to the default order rather than failing a shared link. Cursor paging is untouched and still runs the deployed dashboard, so both walks work until the client half lands.
- 5cb678d: Show an organization's real trial state in the admin dashboard. The
  organizations list, the peek panel and the organization detail page all read
  `trial_state` and `trial_ends_at` instead of `free_trial_ends_at`, which was
  defaulted for every organization and so reported a trial that never happened.

  The list column is now headed `Trial` rather than `Trial ends`, and reads as a
  state: a badge carrying `Running`, `Ending soon`, `Expired`, `Demoted` or
  `Converted`, with `ends` and the date beside it only while the trial is still
  live. An organization that never trialled reads as a dash.

  The three surfaces render one shared component, so the same organization cannot
  read one way in the list and another way on its own page. The old fields stay
  on the API for now; a follow-up takes them off the wire.

## 0.1.2

### Patch Changes

- 08414c0: Add the URL contract that opens the customer-facing dashboard already scoped to a chosen organization, replacing the set-a-cookie-and-log-in-again routine. The slug rides in the `redirect` parameter of the login URL, which the server reads back as the first path segment of the destination; both sides are now pinned by tests so the shape cannot drift, because getting it wrong lands the operator on their own organization with no error. The row action that uses this link follows.
- cfc9efd: The admin organizations and organization detail endpoints now report each organization's real trial state and end date, read from the trials table. The state separates a running trial from one that is ending soon, expired, demoted or converted, and from an organization that never trialled. The existing free trial fields default to fourteen days after signup for every organization, so they make every row look like it is trialling. Those fields still ship unchanged, and the admin dashboard starts reading the new ones in a follow-up.

## 0.1.1

### Patch Changes

- 11f6e49: Keep the organizations list's search and filters in the URL, so an operator can paste the view they are looking at to a colleague and get the same rows back. The table gains a persistent toolbar row with a Columns control, and rows return to the standard density.
