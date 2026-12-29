# dashboard

## 0.162.0

### Minor Changes

- 9b0ec72: New `agents.checkServerAccess` answers, for each MCP server, whether an agent's runs may connect to it now: whether the agent's own rules allow Connect, and whether its owner's live access allows it, is missing, or is blocked. An agent can only do what its owner can, so a run is refused when the owner lacks Connect even if the agent has it. The assistant panel uses it to warn about servers that check Connect (private ones, and public ones in front of a toolset whose own server is not public) that the agent cannot use because of its owner, and says to remove the block when a rule blocks the owner. Fully public servers admit runs without Connect and are not flagged. It is open to people who can change the agent's policy and writes nothing.
- 5fe53ba: "Ask AI to help fix this" is now the main action on a suspected MCP connection problem. The problem panel opens with a "What's wrong" card that holds the button, and the rule moved behind "Why this is listed". The suspected problems lists on the MCP sign-in and server pages have the button on each row. The button shows only to organization admins who can use the Project Assistant. Suspected problems no longer list failures on removed gateways, and a problem's chart and message counts leave them out; those attempts stay in Connection Logs. The problem panel names the one MCP server a problem is on and links to it only for people who can open it.
- f1b5bb7: Searching a conversation in a project that keeps encrypted transcripts now scans it in chunks. `chat.load` with `query` accepts `scan_cursor` and returns `scan_has_more`, `next_scan_cursor` and `scanned_messages`, and the dashboard shows each chunk's matches as they arrive with the scan's progress. The Platform MCP `search_chats` tool scans a bounded number of messages per call in those projects and returns `scan_incomplete` with a note, so the agent decides whether to continue with `next_cursor`. Other projects are searched in one request, as before.
- 49fe2aa: A Client's Overview tab on the Authorization Servers page now has an Advanced section with connection limits. An inactivity timeout ends a person's connection to the authorization server after it goes unused that long, and a maximum session length ends it that long after they connected. An ended connection is refused, and the person connects again; the authorization server's own session rules still apply and can end a connection sooner. Both are optional, at least 1 hour when set, and apply to existing connections too. Only org admins can change them.
- b7d239f: Add a Context sidebar navigation group containing Channels, Signals Intelligence, and Org Memory, shown automatically whenever any of those gated features is enabled, and switch Org Memory from a browser session toggle to the `org-memory` feature flag.
- e511ff5: Adds a Data encryption keys section to the Encryption Keys page. Organization admins can register a customer-managed Google Cloud KMS key, verify that Speakeasy can encrypt and decrypt with it, and delete it from its own detail page. Each data encryption key can also be found by name in Command K.
- 33675c7: Setting up GitHub Actions for an agent in a project now trusts GitHub for that project by default. Organization admins can still choose to trust it for every project in the organization.
- 4970788: New MCP sign-ins now default to a 1-week inactivity timeout and a 45-day maximum. A session ends after 1 week without a token refresh, and at most 45 days after sign-in, or sooner if the person chooses a shorter length when they sign in. Refreshing only resets the inactivity timer, so a client that refreshes in the background stays signed in until the maximum. This applies to sign-ins created by MCP server setup, provider setup, the OAuth wizard, Okta sign-in setup and the Platform MCP. Project members can create an MCP sign-in with these limits or tighter ones without `org:admin`; a longer inactivity timeout or maximum still needs `org:admin`. Existing MCP sign-ins are unchanged.
- d0e4fbc: Organization admins can switch an MCP sign-in between one sign-in per MCP server and a shared sign-in from its Advanced section. Before the switch, a confirmation lists what changes: the new sign-in address, the sessions that must sign in again, the workload sessions that stop, whether Project Gateway assistants stop working, and whether the Enterprise Managed Auth identity provider needs updating. Adds `organizationUserSessionIssuers.getAuthorizationServerModeImpact` and `organizationUserSessionIssuers.setAuthorizationServerMode`.
- 49fe2aa: An MCP sign-in's Session length section now sets an inactivity timeout next to the maximum session length. An MCP session ends once its client goes longer than the inactivity timeout without refreshing it, or when it reaches the maximum session length, whichever comes first. Pick No timeout, 1 day, 1 week, 2 weeks or 30 days, or enter any length of at least 1 hour. A shorter inactivity timeout applies at the next refresh to MCP sessions that already have a timeout. Setting a timeout for the first time, lengthening or removing it, or changing the maximum session length affects only new sign-ins. The section also says how many MCP servers use the sign-in, and only org admins can change it.
- b34ab31: The project overview's Needs attention card now lists MCP connection problems first. Each row says who can't connect, to what, and since when, and opens the page that shows the problem.
- 7878cc0: The Platform MCP setup checklist now reads what exists in the organization: whether your agent is connected, the newest MCP server you can see, whether its last check passed, and the plugin that carries it. Servers added in the dashboard or by another administrator count, and the checklist no longer depends on a guided workflow being started first. When a server's check fails, the checklist links to that server's settings.
  
  `platformMcp.getOnboarding` returns this live progress. The agent you pick in the setup guide is remembered in your browser instead of on the server.
- e34ef5d: Add the setting "Block public MCP servers that use stored secrets" to the organization's **Network Access** page (DNO-1697). Organization admins can turn the block on or off. Before turning it on, they see which public servers use stored secrets. People outside the organization can then no longer use those servers' tools that need the secrets. Before turning it off, they are warned that anyone with a public server's URL could use its stored secrets. A new endpoint, `mcpServers.listPublicSecretServers`, returns those servers and their projects, and requires organization admin. It takes the organization's ID and refuses a session whose active organization is different, so the confirmation always describes the organization being changed. It returns no secret names. The confirmation checks afresh each time it opens, and the block can be turned on only once that check succeeds.
- d87b8e6: An MCP server installed from the catalogue now shows an "Upgrade available" banner on its overview when the catalogue entry has a newer default version. When the new version signs in the same way, admins can upgrade in place; the confirmation warns that people who signed in through the old URL may need to sign in again if the server's URL changes. When the versions sign in differently, the banner explains why and points to reinstalling from the catalog. The remote MCP API adds `catalogue_version` and `upgrade` to remote MCP servers and a `remoteMcp.upgradeServer` method.
- b61725f: Organization admins can now remove a device that stopped reporting from the device list: an MDM device the MDM no longer lists, or a machine whose agent went quiet. A device that still reports can't be removed, because it would come back on its next sync or report. A removed agent machine comes back if its agent reports again. Devices that stopped reporting more than 90 days ago are now removed automatically every day. Each removal is recorded in the audit log, as `device:remove` for an admin and `device:expire` for automatic removal. The coverage total no longer counts devices the MDM has stopped listing; they are still counted under missing.
- e11ace4: Removes the Event Feed. The dashboard no longer has the **Data → Event Feed** page, and the old `/data` link now opens **Data → Exports**. The `otel.listEventLog`, `otel.getEventVolume` and `otel.getEventFacets` endpoints are gone, and so is the Platform MCP `list_organization_events` tool. OTLP ingest, `agent_events`, Explore and data exports are unchanged.
- f7e2661: Changes to a skill now go through change requests. Anyone who can edit a skill proposes a change, with a title, an optional description, and the new SKILL.md and files. Reviewers see it on the skill's new **Change Requests** tab, with a diff against the version it was based on, and can edit, merge or close it. Merging records the change as the skill's next version. A change request whose base is no longer the current version is marked out of date. The `add_skill_version` Platform MCP tool is replaced by `propose_skill_change`.
- 66be1fa: A skill's files now show as a folder tree on the Content tab. Files open in a code viewer with line numbers, and Markdown files can be read rendered or as source. A version picker on the Content tab shows older versions of the skill and offers to roll back to one, and a single **Download skill** button downloads the whole skill.
- 7f1972e: A public MCP server can now serve its linked skills to everyone who connects, not only members of your organization. Turn on "Serve to everyone who connects" on the server's Skills tab, or call `mcpServers.setSkillsAudience`, so people who sign in through your own OAuth provider get the skills too. It's off by default, and only applies while the server is public.
- f3e769c: Tool approval requests now name the agent, its owner and the server, show how long each pending call has left, and count waiting calls on the Tool approvals tab. An approver's note reaches the agent through the approval watcher, and a request the viewer cannot decide says why.

### Patch Changes

- daabbfd: Request Access now shows **Request recorded** when the request was saved but no administrator email was sent. Loops errors retain the HTTP status code and omit provider response text that could contain email addresses.
- 47a49cc: Access requests refuse targets the checked routes do not accept: approving a concrete MCP management request needs a live server, toolset, gateway or project, and `skill:write` requests name a project or every resource. Decided and withdrawn requests store the target's server-resolved name, which each viewer sees only with read access to the target. Setting a hosted MCP server to need no upstream authentication accepts `mcp:write` on the server or on the toolset it serves, refuses a block on either, and the dashboard gates the action the same way.
- 760fa13: GC AI's hosted MCP server is now in the MCP catalogue with guided OAuth setup.
- 3839622: Google's hosted BigQuery MCP server is now in the MCP catalogue with guided OAuth setup.
- 106e4a4: Omni's hosted MCP server is now in the MCP catalogue.
- 037e820: X's hosted MCP server is now in the MCP catalogue, and Add defaults it to a bearer-token shared credential.
- e1b4f54: On an agent-backed assistant's MCP servers list, a server the agent cannot be given is now disabled before anyone ticks it, with the reason under its name: the agent's owner, or the person editing, does not have full Connect access to it. While that check is loading, servers the agent does not have yet cannot be ticked. Previously the box could be ticked and the save failed with "Couldn't update the agent's Connect access." and no reason.
- f991287: An agent's MCP sign-in tab now shows, under each server, the server's own address and the address of each gateway that serves it. Every address can be copied and each gateway's name opens the gateway. Previously the tab named only the server, so nothing said that a gateway serves it or which addresses exist to register on the agent's side. A gateway is listed because it serves the server; whether it admits the agent is decided when the agent connects.
- cd152c8: An agent's MCP sign-in tab now gets the addresses the agent can call each server at from the server, in one request, instead of working them out in the browser. A gateway is listed with its address only when it admits the agent; a gateway that serves the server but turns agent credentials away is named as such, alongside any gateway that admits it. For an agent tied to no project, a gateway that checks the credential's project is named as depending on the agent's credential. A server served only on the organization's private network shows that its address exists but is visible to organization admins only. Adds `agents.listServerAddresses` to the management API.
- e01a18e: In the role editor, find **Agent session capture** under **Activity**. The **Send agent session data** permission lets agents send session data and telemetry to a project. You still manage organization-wide capture in **Logs**. Existing grants are unchanged.
- 96fb7ff: The GitHub Actions setup now checks whether the project the generated workflow names has its own GitHub issuer, even while the agent's servers are still loading or could not be read. Only the projects those servers are in wait for them, and a failed read still says those projects were not checked.
- cbb7735: GitHub Actions setup fixes:
  
  - An agent's Sign-in tab now says which jobs a GitHub Actions rule admits, for example "Every job in acme/app", instead of calling a repository rule "Any workload in the connected organization". Branch and pull request rules say they do not cover jobs that use an environment, and an environment rule names the environment as GitHub shows it, with a colon rather than `%3A`. A rule pinned to a repository ID shows the ID, since a new repository that reuses the name cannot sign in under it, and a rule by name says it is matched by name, since jobs whose tokens name the repository by ID do not match it. Only GitHub's own uppercase `%3A` is shown as a colon. A rule that cannot be read back exactly, for example while the catalog loads, when only one of the owner and repository carries an ID, or when reading it back would change it, is described neutrally, and a wildcard rule its issuer no longer accepts says it admits nothing rather than as covering the whole organization. The label wraps rather than being cut short, so these qualifiers stay visible.
  - The setup warns that another project's own GitHub issuer overrides the new rule only for projects that hold the agent's servers, including servers with no MCP URL, and for the project the generated workflow names, and checks no project until an existing agent's servers have loaded. A failed read of them says the check could not be made.
  - The note under the steps after connecting no longer calls them the platform's own settings. When an edited rule has not been saved, it says so, and Done stays locked until it is, including when the edit replaces a rule that admits nothing. A saved wildcard rule that its issuer no longer accepts is not called set up, and the setup stops at the rule rather than going on to the workflow: the note says it admits nothing, tells someone who can manage workload identities to save a narrower rule where the form can make one (Save stays off while the replacement is still a wildcard under the same issuer, and a setup that only makes wildcard rules says it cannot save a replacement), and tells anyone else to ask someone who can. Someone who cannot manage workload identities also stops at a rule the setup cannot read back exactly.
  - The role form refuses a name the server would refuse, such as one with parentheses or with no letter or number, before you press Create. A role's saved name, such as one imported from the directory, shows no error and is not sent again when only its permissions change.
- e6b8869: Cursor and Grok join the known AI client catalog. MCP sign-in that admits only catalog clients, including Platform MCP, now accepts Cursor's client ID (`https://cursor.com/oauth/mcp-client.json`) and xAI's Grok client ID (`https://grok.com/oauth/mcp-client.json`), and attributes each to its product. An access decision about Cursor now applies to hosted MCP sign-ins that use its client ID; Platform MCP sign-ins and Cursor sign-ins that register a new client are unaffected, and the decision sheet and Security policy editor say so. A custom AI tool target can match Grok by its `xai` vendor key. Cursor, including its Grok Build app, only presents its client ID when its `mcp.json` sets it as `auth.CLIENT_ID`, so the Platform MCP install guide's Cursor configuration now includes it, along with the minimum Cursor versions that support it. The guide's Cursor marketplace steps also show that configuration as a fallback if plugin sign-in fails.
- ce2e374: "Ask AI to help fix this" on a suspected connection problem or a connection attempt now asks the assistant to answer from what the connection records show, and to say so when they don't show the cause.
- a1d72e9: A connection attempt's detail in Connection Logs now names the sign-in provider on the step that ended it, and the Platform MCP `explain_mcp_connection` tool names it on each connection for people who read every connection log. Attempts whose ending names no provider show none.
- 1fd5880: An attempt's steps each have their own label: approval and the token request no longer both read "Sign-in". A new gateway's address is cut at a whole word when its name is too long to fit, instead of mid-word.
- f4d5509: Assistant tool-call audit entries and audit webhooks omit tool-call arguments. The Assistants audit tab links each tool call to its conversation, which requires `chat:read`. Platform MCP sign-in refuses impersonated sessions. Granting yourself temporary access you already hold now closes the dialog and reloads the page content.
- 9b9047c: BambooHR’s hosted MCP server is now available in the catalogue with guided setup for account-specific endpoints and OAuth app credentials.
- d339062: Enforce a shared trailing one-hour send budget per organization and per recipient on access-request, invitation, and setup-task assignment emails; require a signed-in user session for `access.requestAccess`; return `429 rate_limit_exceeded` from `organizations.sendInvite` and leave no pending invitation when the invitation email exceeds the budget; deduplicate setup-task assignment emails by a timestamp-free idempotency key before they spend send budget; and enroll invited users in the mailing audience after invitation acceptance.
- 3a6f4fd: Show a generic server icon in catalog cards and rows when no logo can be loaded. If a curated logo is broken, try the server's own icon first.
- 9cc2763: MCP catalogue entries now publish the light and dark SVG icons committed with them, and staff can no longer replace an icon the entry ships. The dashboard no longer inverts a hard-coded list of catalogue logos in dark mode.
- 673dc22: Authorization challenges from a workload that signs in as an agent now show that agent: its name and avatar, with a link to the agent's identity page. The workload identifier appears only in the tooltip. A workload whose agent is no longer assigned or has been deleted shows as "Unknown agent".
  
  - Challenges and challenge buckets return `agent_id` for agent principals and for workloads that resolve to a live agent.
  - Choosing an agent in the Everyone filter also returns the challenges its workloads raised, and the agent's identity page and the `list_agent_authorization_checks` Platform MCP tool count them as the agent's.
  - The review drawer for a workload challenge names the agent and links to its access settings. Dismissing the challenge works as before.
- c4f3e21: Chat messages in Speakeasy Elements and in the dashboard's chat logs no longer load images from markdown. A markdown image now shows as a link with its host, and the image opens only when the viewer clicks it. Before, a prompt-injected model reply could put chat data in an image URL and the viewer's browser sent it to that host as soon as the message rendered.
- 0b56297: Claude Tag setup now asks for the organization ID in the form Claude's tokens carry, which starts with `org_`, and refuses anything else. The step links to Claude Tag's Federated agent access settings and names the field to copy, Tenant ID for tokens. Previously it pointed at Claude's organization settings, whose UUID was accepted while the `org_` form was refused, so the rule saved cleanly and every sign-in from Claude was then refused.
- 3751d32: The last step of Claude Tag setup, "Check it worked", now watches for Claude from Speakeasy's side instead of only describing what to do. It shows Waiting until a Claude Tag sign-in that matches the agent's access rule arrives after the step was opened, then Confirmed, which is what shows the setup works. It separately confirms when a Claude Tag conversation is listed under the agent. When Claude Tag conversations are reaching the project without being linked to any agent, it warns and says why: Claude's hooks sign in with a key shared by the whole organization, so the conversations are recorded without being listed under an agent, and linking them needs hooks that sign in as the agent. Previously the agent's sessions stayed empty and nothing explained it.
- 4e41762: The connect page disables Connect and Reconnect when they can't work for this person, and says why in one line: "You don't have access to this server." or "Ask your administrator." A service whose sign-in isn't set up yet reads "Can't connect". A click from an older page returns to the page instead of starting a sign-in that fails. A gateway's approval page and a catalog review show the no-access page to a person without access to the gateway, an organization gateway does so when the person can't connect to any of its servers, and approving refuses a capture that lists a server the person may no longer use. A gateway row the person fixes by choosing a credential reads "Choose how to sign in".
- 6e75c37: The connect page no longer leaves a stopped sign-in looking connected. When loading a server's tools fails because a sign-in the page still shows as connected can no longer be used, the page updates that service's card in place to show what happened, such as "Unavailable · try again shortly" or "Expired — reconnect to continue". The tools panel then says "The sign-in for <Service> stopped working. Its card above says what to do." and does not offer to give access to all tools. Your other choices on the page stay as they were. If the card can't be updated safely, the panel asks you to reload the page instead. On a gateway's server list, the Reconnect button and Manage link now follow what that page load found, so the first load and a reload show the same action.
- bad955f: A person who doesn't have access to a private MCP server now sees a page that says so when they open its connect page, instead of a connect page whose Verify, Connect and tool list could never work. The page tells them to ask their IT administrators for access, offers a Request access button, and shows a reference their administrator can look up in the connection log.
  
  - Someone signed in with a personal account that has no access, whose company account can sign in through their identity provider, is offered "Sign in with your company account" and nothing else.
  - Someone approving for an agent that can use the server still gets the connect page, without a tool list of their own, and can approve only for the agent.
  - Approving for yourself is refused if your access was removed after the page loaded.
  - A person staff blocked gets the same refusal as at sign-in.
  - If Speakeasy can't check access, the connect page shows as before. Approving for yourself then asks you to try again, and nothing is approved until the check works.
  
  When the tool preview is refused because the person lacks access to the server or to the connection it uses, the tool list says which, and Speakeasy records it once in the connection log for the administrator and logs it, as Verify already did.
- 537b2ac: The connect page says in one sentence why a service connection can't be used: when the service stopped renewing or accepting it, which session limit or deadline ended it, or that the person's last connection ended on a date (in UTC). The cause of a removal is never shown. A card whose new connection needs an administrator keeps that history and then says what stops a new one. A gateway row that signs in through one service shows its card's status and, where it can be said truthfully, the same sentence, including on the page load that ended the connection. The tool panel no longer says the server's configuration changed when nothing usable is connected or the person has no access to any of the server's connections, and it no longer asks to connect when no Connect button can work. Under a disabled Give access, the page says "You can't give access yet." instead of pointing at a Connect button that is disabled.
- 4e499ac: The MCP sign-in Overview and Connection Logs pages no longer jump to Connections when another dashboard tab loads or a feature flag refresh fails. Once connection health data has loaded in a tab, the tab keeps showing it until the page reloads.
- c73e111: Connection Logs: changing or clearing the App filter now drops an app version from another app, and the version list shows only the chosen app's versions. Searching part of a reference now says to paste the whole reference instead of reporting no attempts, and a reference pasted with its "Reference:" label is found.
- da2f8ba: Accept only dashboard sessions on `telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.searchChats`, `telemetry.listToolUsageTraces`, and `telemetry.listHooksTraces`; the API description no longer lists API-key auth for them. `auth.info` reports `content_readable`, and the dashboard uses it to hide Intent Workbench replay and the Scored sessions Retry in sessions that cannot read session content. The Costs Explorer session list states how many sessions exist when their details are withheld.
- aaf22e8: Copy buttons now show the tick only after the text is on the clipboard. When the browser refuses the write, the button shows a cross and says "Couldn't copy" for two seconds instead of claiming success.
- 39d8671: The Access step when adding an MCP server now has three boxes: who can use it, who can view it and who can manage it. Each one takes several roles or people, so you can share a new server with a role instead of one person at a time. Agents can be picked to use it. The creator is listed under manage and only gets use if they pick themselves.
  
  Below the boxes, "Already has access" lists the rules that apply to every server. Agents set up to use every server in the project are named on one line, with a note that each one only connects where its owner can. Those agents no longer count when the step warns that nobody can connect.
- 3a50952: Allowed redirect hosts now list each client name once instead of repeating the name for every registration.
- 3c3cc59: Managing a gateway now checks Manage on that gateway: renaming it, changing its settings, deleting it, and adding, reordering or removing its servers. Before, each of these asked for Manage on every MCP server in the project, so Manage given on one gateway in its Team access tab did nothing. In the dashboard and the management API, adding a server to a gateway also needs View on that server, and reordering one needs the server to be visible in the gateway's member list; removing one does not. The Platform MCP gateway tools don't apply these View checks yet. People with Manage on all servers, or on every server in the project, keep the access they had. An older grant whose resource is the project id itself no longer manages gateways; give Manage on the gateway, or on every server in the project, instead. The same holds for a block whose resource is the project id: to keep someone from changing a project's gateways, block Manage on every server in the project or on the gateway. A person's own Manage grant on a gateway still outranks a block they get from a role, so remove that grant too. A block on a gateway now refuses these changes to it, and a block on a server refuses adding it to a gateway.
- e785752: People who manage a gateway can now add skills from its Skills tab. Viewers without that permission see a disabled **Add skill** button that explains what's missing, rather than no button at all.
- 4e5c4c0: Okta guided setup now directs admins to their Okta account team for Managed MCP Server enablement.
- 7815547: Support and impersonated sessions now see MCP connection health with people hidden. People show as numbered labels, the People and Network filters and person links are gone, and each health view says "People are hidden during support access." Members who cannot read MCP connection activity still see no connection health. Members who read only their own connections see what they saw before.
- 1d1c398: Staff can mark an organization as internal through the admin API and filter the admin organization list by it. Internal organizations belong to Speakeasy employees for testing and dogfooding. The label grants nothing; it is mirrored to PostHog as the `is_internal` property on the organization group so analytics can leave these organizations out. Each change is recorded as a staff-only audit entry that the organization cannot see.
- b3264e7: MCP sign-ins that Platform MCP setup created can now be moved to the authentication host and consolidated like any other. The issuer migration preflight no longer returns `platform_owned`, and the consolidation dialog no longer shows that blocker. Dashboard tabs opened before this change need a reload to run a consolidation preflight.
- 80fedb6: In Authorization Servers, you can add, replace, or clear encrypted static headers on a project or organization Authorization Server. Speakeasy sends them with every request it makes to that server, including discovery, registration, token exchange, refresh, user info, introspection, and revocation. Every endpoint except the authorization endpoint must use HTTPS on the issuer’s host. Header values are encrypted only with your organization’s encryption key, and Speakeasy never sends a request without them when that key is unavailable. The API returns header names without their values.
  
  The Authorization Server forms now look up an issuer’s endpoints automatically. Endpoints the issuer publishes are kept up to date and can’t be edited; when none can be read, the form says why and you can enter them. Each section of the settings page has its own Save button.
- 9b0da11: People who manage MCP servers can now see MCP connection activity: every member's connection attempts and suspected connection problems. Manage MCP servers on every server of a project shows the whole project, so organization admins see it through the built-in Admin role. Manage MCP servers on one server shows that server's connection logs, and the details of attempts that ran only on servers the person manages, but not suspected problems, which can span servers. People who hold View tool logs keep seeing everything. Everyone else still sees only their own attempts, and the notice now says to ask an admin for Manage MCP servers on this project. API keys, agents and other non-human callers still need View tool logs. A role with an exception on one server sees only its own attempts on the project-wide pages. Manage MCP servers never opens tool logs.
- 00b4e46: An Authorization Server's Clients can now limit how long the connections made through them stay usable, once limits are set on the Client. Setting them arrives with the session controls in the management API and dashboard; until then nothing changes. There are two limits. The inactivity timeout (at least one hour) counts from the last time Speakeasy sent the connection's token to the resource behind the MCP server. The maximum duration counts from when the person authorized the connection. A connection past either limit is refused and the person is asked to reconnect, and Connections shows it as needing reconnection. Expired connections are no longer refreshed in the background or attached to agents. For connections authorized before this release, the inactivity timeout counts from their last recorded use, or else from when they were authorized or created, and the maximum duration counts from when they were authorized, or from when they were created if that is unknown.
- c62ac42: Saving MCP install page metadata (`mcpMetadata.set`) now requires `mcp:write` on the MCP server, the same permission as updating the server, for sessions and principal-backed API keys. Legacy API keys need the `producer` scope; legacy `consumer` keys can still read the metadata.
  
  The dashboard enables name, icon, hosted instructions, and environment editing only when the caller can write the displayed MCP server in its project.
- 9f5571d: An MCP server's settings no longer change session length. Session length belongs to the MCP sign-in, so the server's Sign-in method section only picks the MCP sign-in, shows the session length it gives new sign-ins (for example "New MCP sessions end after 1 week without a token refresh, and last at most 45 days."), and links to that MCP sign-in's settings, where org admins change it. The summary and link follow the MCP sign-in chosen in the picker, so they describe a new choice before it is saved. Client access and self-registration stay on the server page; while a different MCP sign-in is picked but not saved, they are locked and name the saved MCP sign-in they would change.
- c8c64d9: The management API now reads and writes MCP session limits. MCP sign-ins (`userSessionIssuers` and `organizationUserSessionIssuers` create, update, get and list) carry `session_inactivity_timeout_seconds`, which ends a session that goes that long without a token refresh; `session_duration_hours` stays the maximum session length. An Authorization Server's Clients (`remoteSessionClients` and `organizationRemoteSessionClients` update, get and list) carry `session_inactivity_timeout_seconds` and `session_maximum_duration_seconds` for the connections made through them. On update, omit a limit to keep it and pass 0 to remove it; a set limit must be at least 3600 seconds. Changing any of these limits, or `session_duration_hours`, now requires `org:admin`. Project members can still create a sign-in with a session length of up to 14 days and no inactivity timeout, which covers the dashboard's setup flows. A new MCP sign-in timeout applies to new sign-ins; an MCP session already signed in keeps the timeout it started with, shortened to a tighter new value from its next refresh, so a longer or removed timeout affects only new sign-ins. Raising or removing a Client's limit does not revive connections it has already ended: those are revoked, each recorded as a connection revocation, and their users reconnect. Duplicating a Client copies its limits, and consolidating MCP sign-ins asks to confirm a differing inactivity timeout. Each change is recorded in the existing update audit events with the values before and after. In the dashboard, session length controls are read-only for members without `org:admin`, so saving other MCP sign-in settings no longer fails on it.
- b806071: Headers on the Clients and Sessions tab of MCP servers and gateways name what sits under them. **Your accounts for agents** is now **Your accounts**, its **Attached agents** list is **Agents**, and the gateway filter **Server association** is **Server**. In connection lists, unused connections sit under **Inactive**, with the explanation on its own line. For workloads, **Admitted by** is now **Admissions**, and the revoke dialog's list of options is headed **Stop controls**.
- 7eff494: A refused observability plugin download now shows the server's reason instead of "Failed to download observability plugin". When observability is turned off for the project, the message says so and explains how to turn it back on.
- f2bb2cf: On the Project Overview, a connection problem in **Needs attention** now opens its suspected problem panel in place instead of switching to another page. The address keeps the open problem, so reload, shared links and Back work. Ask AI in that panel sends the question to the Overview's assistant terminal. A problem that no single MCP sign-in lists still links to MCP Sign-in.
- 267732a: Every section of an MCP sign-in's Overview now covers the range picked at the top of the page. Sign-in activity used to stay on the last 30 days, and its empty message said so beside a chart for another range. Denied clients no longer disappears when nothing was refused: it says no apps were refused in the selected range, or that logging is off. It also says how many attempts were refused, and its Connection Logs link opens on exactly those attempts, at the steps the list counts.
- 4b31638: Platform MCP no longer keeps its own record of setup or of which plugin it added a server to. Plugin membership is the only record, and it is governed by plugin permissions alone.
  
  `distribute_mcp_to_plugin` now takes an exact server and an exact plugin, reports a server that is already in the plugin as success, and retries a failed publish when called again. `remove_mcp_from_plugin` is removed: use `get_plugin` and `remove_plugin_server`, which removes any membership you may change, however it was added. The dashboard-only onboarding write endpoints are removed.
- bae1f59: Removes the Platform MCP provider setup handoff and the local test provider it served. `get_setup_handoff` now needs only `project_slug` and `mcp_id` and returns the dashboard setup URL; callers that still send `provider_key` or `catalog_ref` keep working, as both are ignored, and `POST /platform-mcp/provider-setup` is gone. Readiness checks always use the generic MCP probe.
- 6f9cff7: Postman is available in the MCP catalogue with its US Minimal toolset selected by default. The installer labels the US Minimal and Full choices explicitly and only installs Full when it is selected.
- 0d4d146: A link to a suspected problem on Project Overview now opens its panel at once and loads the problem alongside the list, instead of waiting for the list first. Links made from the panel name the MCP sign-in, and the server when there is one, so the problem can be read straight away. A linked problem that is no longer listed shows "This problem is no longer listed". Links with only the problem id still open once the list finds them.
- 176ee82: Closing a suspected problem or connection attempt sheet now gives focus back to the row that opened it, on server, gateway and MCP sign-in pages as well as Project Overview. A sheet opened from a link gives focus to its row in the list. On Project Overview, the focus outline on a row is no longer cut off by the scrolling list.
- 8e37472: Suspected connection problems no longer say people "have not signed in since" or "not connected since": they have had no success since. The problem details say when "the app's connection to Speakeasy", not "the failing sign-in", last worked.
- 34b7295: Suspected connection problems say "since at least" when the start of the failing is not recorded, and the problem panel says why. The panel's header and its messages no longer show two different start times.
- 6d923ba: The Project Gateway's Connections tab now shows connection health, like a gateway's Clients and Sessions tab. When connection health is on and the gateway is served, the tab lists suspected problems and opens on the Project Gateway's Connection Logs, with a switch to Active Sessions. Switching between the page's tabs no longer carries a search, filter or date range into the next tab.
- 63dadd4: Making a hosted MCP server public now warns first when the server uses stored environment values. Anyone with the URL could call its tools with those values, acting as your account. You now type the server name to confirm. Servers without stored values still make public in one click.
- cb81250: An agent's **Federated access** rows no longer show the token reuse setting and its **Issuer policy** button. Single-use is the default, so a row is marked **Token reuse allowed** only when its platform allows reuse. The setting is now under each row's **⋯** menu, for the platform on that row, and is available to anyone who can manage platforms, even without permission to edit the agent. Speakeasy's own assistant runtime no longer offers it, and Claude Tag offers it only to turn an existing opt-in off. New platforms choose it under **Advanced** while being set up.
- bb54508: Reconnect from an MCP server's Inspect tab: it ends your current Inspect session and takes you through sign-in again, so you can test changed sign-in settings without leaving the dashboard. Your other MCP clients stay signed in.
- 4019828: Allowed redirect hosts now hides individual Speakeasy assistant names and IDs. Hosts used only by assistants show “Speakeasy assistants” in the Used by column.
- 1ed5f17: Installing an MCP server from the catalogue now records which catalogue entry and version it came from, so later work can offer admins an upgrade when a newer version is published. A `remote-mcp-catalogue-origin` operator command backfills existing installs whose URL matches a catalogue version's remote.
- 6996ec8: Removes the `mcpRegistries.clearCache` and `mcpRegistries.listRegistries` endpoints and the registry cache controls from the project settings page. Nothing writes the registry cache any more, so clearing it had no effect.
- 5a793de: Remove the Tailscale OAuth migration admin page and what was left of the retired Tailscale Kubernetes operator ingress. Every private network ingress runs on the tailnet gateway, so the network ingress `runtime` field now only reports `gateway`. Tailscale OAuth clients are now always sealed under the organization's own key: an organization's first private network connection creates its key, and the shared platform key is never used for them.
- cc5dcd0: A remote MCP server's **Custom headers** are back in its settings, in **Credentials** under **Advanced**. Add, edit, and delete the headers sent to the server on every call: secret or plain text, stored or copied from a header on the caller's request, and required or not. A warning shows when a credential sets the same header, because the credential's value is sent instead.
- c76e780: Gate chat-derived content fields (`description`, `match_redacted`, `chat_title`, `reason`, `note`, challenge `message`) across Speakeasy risk endpoints on the shared content read rule (no impersonated session, enforced RBAC) plus a `chat:read` grant or, on finding listings, ownership of the session, returning `content_withheld: true` when withheld. Finding listings attribute a finding to a chat the way the reveal does. Tool-call blocks of another organization are readable only by their owner, and unowned blocks need organization admin with `chat:read`. Audit entries and webhooks for bypass requests omit the requester's note. The dashboard renders withheld states and checks reveals against the finding's own chat.
- 7d64d4f: The role editor now lists every gateway in the organization, including gateways the admin editing the role cannot see themselves. Before, unticking one server in a project-wide View rule rewrote the rule without the gateways the admin could not see, so the role silently lost access to them. The list comes from a new `metaMcp.listForOrg` endpoint that only organization admins can call; it returns each gateway's id, name and project.
- af6d78f: The role editor now says that Manage MCP servers and View tool logs also show everyone's MCP connection activity. A person with Manage MCP servers sees everyone's connection attempts on the servers it covers, and all of the project's connection activity, suspected problems included, when it is set on the whole project with no server left out. The same wording appears wherever these permissions are described, including the Platform MCP's permission descriptions. What each permission grants is unchanged.
- 18e9b00: The role editor now lists each project's gateways in their own Gateways group, so a role can be given View on a gateway the same way as from the gateway's Team access tab.
  
  Adding a server or gateway (the remote, tunnel and existing-source forms, and the New gateway card on the Add MCP server page) now needs permission to manage every MCP server in the project, the same check the server applies when creating one. Before, permission to manage any one server showed these options, and creating then failed with "permission denied". Uploading an OpenAPI document and writing functions stay available to project writers.
- 1f8e04e: Token endpoint auth method and scope values on an Authorization Server's pages can be selected and copied.
- b806071: Headers on an MCP server's Tools tab and the Prompts pages name what sits under them. The prompt editor's help panel now has a Variables section, a tool's tag editor lists its Source tags, and the tool picker lists Selected tools. Prompt templates, Behavior hints and Tool source deleted now use sentence case.
- b806071: Headers on an MCP server's Agent Feedback tab name what sits under them. The list of reports is headed **Reports**, the ranking is **Most reported tools**, and the **From** column is **Reporter**. An open report shows its **Report**, **Goal**, **Workaround**, **Reporter**, **Agent-reported model**, and **Identity provider user ID**.
- b806071: Headers on an MCP server's Guardrails tab name what sits under them. Guardrails scoped to the server are listed under Server guardrails, and those that apply to every server under Inherited guardrails. The guardrail form, also used when adding a remote or tunneled server, now heads its sections Detectors and Tool traffic.
- 5f22491: Agent Sessions now shows prompt injection findings for the skill versions reported for a session, even when a newer version has since replaced them.
- 727f4d9: Remote MCP servers now report the catalogue entry they were installed from (`catalogue_entry`). Guided setup for Slack, GitHub and Salesforce finds installs by that entry, so it keeps working after an upgrade to a catalogue version with a new URL.
- 6a7393d: MCP servers whose setup guide has nothing to finish, at the provider or in Speakeasy, no longer show a "Set up" step, banner or "Mark done" button. The guide is still on the Setup page.
- 20f52af: A skill distribution or MCP link that follows the latest version no longer falls back to a captured version when the skill has an authored version. It resolves only to a valid authored version. A skill with only captured versions still follows its newest valid captured version, and a pin can name any valid version. A distribution with nothing to serve stays listed, can be removed, and is revoked when its skill, plugin or assistant is removed. `skills.listDistributions` and the assistant skill attachments omit its `resolved_version_id`, and the dashboard shows a "No valid version" badge on it. `has_valid_version` follows the same rule, and an unpinned `skills.link` is refused when the skill has no version to serve. `skills.listLinks` reports `has_valid_version` on each link, and the dashboard shows the same badge on MCP skill links with nothing to serve. Adds the `skill-summary-repair` operator command, which resets summaries a capture wrote over an authored skill's summary.
- 275b461: Skills with supporting files are distributed whole: plugin packages, the MCP Skills extension and the assistant skills load tool now carry every file of the skill, not only SKILL.md. Public share links still serve SKILL.md only, and the dashboard notes this in the Public visibility option.
- e5b8df3: Rank authored skill versions above captured versions across shared skill endpoints and skill state reads (`skills.get`, `skills.list`, `skills.getShared`, and custom-domain share pages), and update a skill's summary from a captured version only when that version is the skill's ranked current version. Re-recording a captured version promotes it to authored and writes a `skill:promote_version` audit event.
- 62cfbde: Remote MCP servers and private tunneled MCP servers now serve the skills linked to them at their own URL, to signed-in members of the organization, next to the upstream server's own skills. Tunneled MCP servers also get a Skills tab, so skills can be linked to them from the dashboard. A public tunneled server serves its linked skills through gateways only.
- daec555: Slack workspace tokens can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used leaves the workspace connected: syncs retry and report `encryption_key_unavailable`, tokens are not refreshed until the key can store the new ones, and connecting a workspace asks you to try again later.
- f3d332a: A suspected problem for account connections that stopped being accepted now opens with what was found, not with the general message that lists every cause of a missing connection.
- 938ff67: Refuse approval changes, MCP server identity bindings, and plugin configuration changes that can republish a connected marketplace from support and impersonated sessions. Hide dashboard controls for operations those sessions cannot perform.
- e7ccad8: Suspected problems on **MCP Sign-in** and on each MCP server's connections page now show a skeleton of the panel while they first load. The skeleton folds away when there is nothing to list, and the panel opens smoothly when there is.
- 9563306: An agent's MCP sign-in tab lets an editor use their own connection in place of another member's working one again. The row offers **Use your connection instead**, and signing in from a row showing another member's connection swaps in the new account. Only the connection the row shows is replaced.
- 61a1203: The project overview's assistant terminal now shows a braille dot spinner while it works, and a still dot mark in its welcome box, in place of the "✻" mark. It no longer draws a reply bullet before there is a reply. While the assistant works, it now shows short plain phrases such as "Looking into it…", here and in the Project Assistant chat and dock.
- 3f761c5: Tool Logs explains that log content is hidden while impersonating an organization, instead of asking staff to try again.
- ea022ed: Staff now set each project's chat transcript mode on the Chat transcript backfills page of the admin dashboard, and the database stores it. Open an organization to see its projects, their mode and how much of each is encrypted. Move one project or all of them to shadow mode, then to encrypted mode once every message is sealed, which the server checks first. Every change is recorded for staff. The `GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS` setting only carries over the projects it lists, for one release. `GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS` and the `chat-transcript-shadow` and `chat-transcript-encrypted` PostHog flags are gone.
- e165102: A project holds at most 100 triggers. Deleted triggers, wakes that fired or were cancelled, and the system-managed dashboard and Speakeasy Slack triggers do not count. Creating a trigger or a wake past the limit returns HTTP 400 naming the limit. Wakes cannot be paused or resumed; cancel a wake instead. Cron schedules must fire at least 5 minutes apart when a trigger is created or its schedule is changed; a trigger saved with a shorter schedule keeps running and stays editable while its schedule stays the same. Creating a project through the management API is metered per user (5 a minute) and per organization (50 a minute, shared with the Platform MCP `create_project` tool), and requests past either allowance receive HTTP 429. When the allowance cannot be checked, project creation returns HTTP 500.
- 94e165e: Speakeasy now records tool annotations for tunneled MCP servers. Administrators can review changes in Inspect and sync the tools they can see without removing unlisted tools. Gateways verify read-only tools against the tunnel agent that executes the call.
- 4fea9cf: Adding a remote MCP server that Speakeasy can't connect to now shows a warning instead of blocking. The dashboard offers **Save anyway** after a failed connection check, and the Platform MCP explains the problem and adds the server when `register_remote_mcp` is called again with `force: true`. Invalid URLs, hosts that can't be found, and addresses blocked by network policy are still refused.
- 33675c7: `workloadIdentities.admitSubject` accepts an optional `issuer_id` to admit under exactly that trusted issuer. The issuer must be at the tier being written, or an organization issuer a project-scoped rule inherits. Its stored URL must be the request's issuer URL exactly as written, because a token's iss is verified against the stored URL exactly, it must be the only issuer at its tier those assertions match, and an inherited issuer must not be overridden by a matching project issuer. These checks run inside the admission's transaction; when one fails, nothing is written. The returned ids are optional, so a client can read a response from a server that predates them. `admitSubject` now also returns the ids of the admission it created and the issuer it bound, and `registerIssuer` returns the id of the issuer it registered. The dashboard's GitHub Actions setup uses these to bind every rule to the issuer it expects, including an inherited organization issuer, to refuse an issuer whose stored URL GitHub's tokens would not match exactly, and to roll back and replace exactly the rows it created.
- 33675c7: Add `workloadIdentities.agentSignIn`, which lists every rule that signs a workload in as one agent, at the organization tier and in every project, with each rule's project slug, whether a wildcard rule is dormant, and whether a project rule under the organization's issuer is shadowed by the project's own issuer at a matching URL. Rules in deleted projects are left out. `complete` is true when every project was read; an API key reads only its own project and the organization tier, so its answer is incomplete. It requires workload:read and read access to the agent. The dashboard's credentials wizard and agent identity page use it to decide whether the agent can be issued a key and whether its rule lives in another project, instead of reading two projects' policies.

## 0.161.0

### Minor Changes

- 927dd41: Add a self-registration setting to MCP sign-in client access and to an MCP server's authentication settings, which turns Dynamic Client Registration on or off. When client documents and self-registration are both off, the page warns that no new client can connect by itself and offers to register one. Copy that said self-registration is always open is corrected.
- 49c8052: Let organization admins choose how the device agent offers the organization gateway. `agent.updateConfiguration` accepts `organization_gateway` set to `required`, `preferred`, `opt_in`, or `unavailable`, and the Fleet configuration tab has a matching setting. The Organization Gateway page shows the saved mode and links to it. Unset means `unavailable`, so existing organizations see no change.
- 9a208e8: MCP Sign-in settings gain an Allowed redirect hosts section to review the callback hosts an issuer's clients have registered, see which clients a change would block, and turn the host restriction on, edit it, or turn it off.
- f48412c: Skill and plugin detail pages now use the same header-and-tabs layout as MCP server pages, and clicking a skill card on a plugin opens that skill.

### Patch Changes

- 1452d5d: A workload that signs in as an agent, to one MCP server or through the device agent, such as a GitHub Actions job using its OIDC token, is now recorded in the security audit log as "signed in as workload", attributed to the agent and naming the issuer and the admitted subject. A device-agent sign-in is recorded for the whole organization, not for one project. Exchanges for a token that covers all of an issuer's MCP servers at once, and the platform and inference exchanges assistant runtimes make on every start, are not recorded. Repeat sign-ins by the same workload for the same agent in the same project within an hour are folded into one entry, so each project's audit view keeps its own. The entries appear, with the issuer that vouched for them, on the Audit Logs Access tab, where search matches the issuer too, and in the agent's Audit trail under "Recent actions by this agent", which now combines the agent's security and configuration events. When either has more than a page of events in the period, the panel says it shows only some of them and points to the audit log for the full record.
  
  Audit log timestamps from the API now include milliseconds. An agent's Recent actions uses them to order the events it shows from its two feeds when they fall in the same second but different milliseconds; the audit log lists themselves still page in the order events were recorded.
- 1e9f2d1: The API keys table can now be sorted by name, project binding, created date, and last used date, filtered by project binding, scope, and when a key was last used, and keys can be selected with checkboxes and revoked together. Revoking shows the affected keys before confirming, and the header stays in view while the list scrolls.
- 971b209: Command K opens the right provider's Allowed redirect hosts settings when two sign-in providers' slugs share words.
- d6a852b: The "Use the device agent" permission is renamed from `org:device_agent_sync` to `device_agent:sync`, next to "Sign members in on the device agent". Grants stored under the old name keep working until they are rewritten. "Manage organization" still covers it for people, as before.
- 40a3e87: A gateway's Clients and Sessions tab now shows connection health, like an MCP server's. When connection health is on, the tab lists suspected problems and opens on the gateway's Connection Logs, with a switch to Active Sessions. Its text says "this gateway". Switching views does not carry a search or date range across. Closing a client registration opened from search now leaves you on Active Sessions. The Organization Gateway and Project Gateway are unchanged.
- 159c71d: Install page links for private MCP servers now open on the Speakeasy domain, where you are signed in. A link for a server or gateway on a custom domain names that domain, so it opens the same server for anyone in the owning organization who can read it. Public server links still open on their own address, custom domain included, so you can share them with people who have no Speakeasy account. The exception is a custom domain with an IP allowlist: its install link opens on the Speakeasy domain and needs sign-in to the organization that owns the domain, while the page on the custom domain itself stays open to visitors from allowed IPs. A gateway's install link now points at the same address its header shows.
- aec7f44: The dashboard's API client can read a project's suspected MCP connection problems.
- b9309b4: `POST /rpc/hooks.codex` returns 404, and the TypeScript SDK has no `hooks.codex` method. Codex hooks send their events to `POST /rpc/hooks.ingest`, which the generated Speakeasy hooks plugin already uses. `/rpc/hooks.claude` and `/rpc/hooks.cursor` are unchanged.
- 44cc8a8: A daily job revokes API keys idle 30 days: never-used keys (tracking began 2026-01-29) on any plan; used keys only in free and internal organizations, including just-upgraded ones. It skips keys expiring within 30 days, LiteLLM keys (revoked with their instance) and plugin keys, which have their own rotation rules. Revocations are audit-logged. PostHog flag `idle-api-key-revocation-dry-run` pauses it per organization.
- 92b10f8: When the viewer's role does not let them read a server's address list, the server page now says the addresses could not be loaded instead of showing "No hosted address" with an Add button and marking the Server URL step as needing action.

## 0.160.0

### Minor Changes

- 8c078f4: Automatic refresh of OAuth connections is now always on for every organization. The automatic session refresh policy setting is gone from the dashboard, the API (`productFeatures.setRemoteSessionAutoRefreshPolicy`), the staff admin dashboard, and the Admin MCP. Consent screens show auto refresh as on, and the background keepalive refreshes every eligible connection whatever its stored preference, except in disabled organizations.
- ad52a9f: Require explicit user confirmation on the Speakeasy CLI, hooks, and device sign-in page before switching organizations or authorizing a one-time PKCE code. Display server-derived organization, project, access scope, and loopback destination details before approval, refuse sign-in links without a valid S256 PKCE challenge or loopback callback URL, enforce loopback callback validation and confirmed organization matching on `cliAuth.authorize`, support `key_scope=hooks` in `cliAuth`, and use PKCE `S256` and `cliAuth.redeem` for `speakeasy-hooks` browser sign-in.
- f7fba40: Add a Profiles page, marked Preview, to the Secure section of the sidebar for organization admins. The page lists the organization's rules (drag a rule, or use its menu, to reorder it), the profiles as cards with their layer and settings, and Check a person, which shows each harness's settings for an email and the rules that set them. Each profile opens an editor for its name, layer (user or managed), harnesses and configurations: an inference endpoint (Amazon Bedrock, Google Vertex AI or a gateway) and custom config. Profiles are searchable by name in Command K, and the Platform MCP device profile tools now link to these pages.
- 1709a0a: When a project's own GitHub Actions setup would override the rule being saved, the setup wizard now lists the access rules and agents that depend on it and lets you withdraw it after confirming, instead of pointing to an API call.
- 9d537bd: Detect OpenWhispr as a built-in Shadow AI scan target on macOS.
- 65296eb: Customer-supplied model provider keys are retired. The `modelKeys` management endpoints, the "Model provider keys" section in project settings, and the `custom_model_keys` product feature are removed. All inference now uses the organization's platform-managed keys.

### Patch Changes

- 8313a2b: `access.requestAccess` now derives stored access request resource labels on the server from the resolved resource inside the caller's organization rather than persisting the client-supplied `resource_name`, refuses resource IDs that do not resolve in the organization, and labels wildcard selectors as "Every resource" across API responses, Slack cards, and the dashboard.
- 0b5eef9: Each sign-in in "Copy from" now shows its credential's name, the servers that use it, its client ID, and how many scopes it requests (listed on hover and searchable), so copies of one OAuth client no longer look the same. Picking one shows its copied scopes right under the picker with a prompt to check them, and every sign-in form now edits scopes with a scope picker instead of a comma-separated text box. The copied client ID, secret, auth method and audience now sit in a collapsed "Client settings" section under the scopes, with a one-line summary of what was copied.
- 7a0e34c: The consent page's tool list loads after a sign-in through the organization's identity provider. It failed with "Couldn't load this server's tools" because its requests left out the sign-in browser cookie.
- dd38bad: The audit log now describes device config profile events (created, updated, deleted, and rules replaced) with readable phrases.
- 9db18b4: Updating an OTEL data export destination preserves omitted stored header values only when the submitted `endpoint_url` is byte-for-byte identical to the stored value after trimming surrounding whitespace. Any other `endpoint_url` difference (including case, default port, or a trailing slash) requires supplying every header value explicitly.
  
  OTEL data export relays and route test requests do not follow HTTP redirects, return 3xx responses directly, and skip delivery for disabled organizations and deleted projects. Data export mutations require an enforced `org:admin` grant. The dashboard destination editor clears stored header value placeholders and requires re-entry when the trimmed endpoint URL differs from the stored value.
- e559a2b: Make the shared demo organization read-only. Every change a demo visitor tries is refused with one clear "This demo is read-only" message, while every page stays readable: admin pages open through a new demo-only `org:demo_admin_read` scope, and the project home shows the overview without the Project Assistant. Other organizations are unaffected.
- fffcbe8: The Gemini Conversations import is now behind a feature flag while it is rebuilt to work without an uploaded service account key. With the flag off, the dashboard hides it, the server refuses setup and retries, and scheduled syncs stop calling Google. Admins can still view and delete a saved connection.
- a4a66ab: Harden the generative UI renderer in Speakeasy Elements. A `ui` code block in an assistant message can now set only the documented props of each component, and each prop is checked against its type. Raw HTML, event handlers, inline styles, `className`, `id`, and URLs that are not `http:` or `https:` are dropped. A block that nests deeper than 20 levels or holds more than 2000 components shows the invalid structure notice instead of rendering.
- 510f664: The warning shown when a project already has its own GitHub Actions setup now says plainly that the rule being saved will not work for that project's MCP servers, why, and what to do about it.
- 45758bf: Evaluating a prompt guardrail against a chat (`riskEvals.evaluate`) now requires an enforced RBAC grant, org admin, and read access to that chat: a `chat:read` grant covering it, or, for a signed-in member, owning the chat or, for an agent-only chat, owning or holding `agent:write` on its agent. Outside the demo organization, it is refused in support and impersonated sessions.
  
  Tool approval reads (`risk.listApprovals` and `risk.getApproval`) return the call's arguments and the agent's reason only to callers with an enforced RBAC grant that are not in a support or impersonated session (the demo organization keeps them in those sessions). Other authorized callers still receive the request, with `content_withheld` set, an empty preview, no reason and `can_decide` false. For those callers, `risk.decideApproval` returns 403. The dashboard shows withheld arguments and reasons as withheld.
- 383c60c: The MCP install page override URL must be an `https` URL on a DNS host name (no IP literal or user information), with a port of at most 65535, and only printable ASCII characters (no spaces or backslashes, valid percent escapes). `mcpMetadata.set` returns 400 for any other value, and the install page renders the default page for a stored value that fails the check. The redirect goes to the stored URL as saved, without the visitor's query string. A session-gated install page (a private server or a gateway) requires `project:read` on the server's project and `mcp:read` on the server, the grants the management API asks for to read it; other visitors see the not-found page. The dashboard checks the override value with the same rules and leaves an invalid stored value out of a save.
- 84c29f1: The organization home banner no longer briefly shows the wrong headline and cards while it loads, and it no longer changes height when it finishes. It also loads faster: it shows the banner from your last visit right away, and it no longer waits for the full project overview.
- 65e02ff: On a tunneled MCP server's overview, the plugin status line now sits at the top, above the tunnel status, instead of below it. Wherever the line appears, people who cannot edit plugins now see it greyed out with an explanation of the permission it needs, instead of not seeing it at all.
- 8720309: Plugin publishing and marketplace downloads now use a verified GitHub repository ID. Staff can preview and apply bindings for existing repositories in batches, provision a replacement when the original repository cannot be verified, and replace an existing binding after a repository is deleted, renamed, transferred, or made public, or after the GitHub App is reinstalled. Staff activity labels the new binding events.
- b4c8d10: Plugin server cards, the MCP server Overview and its Plugins settings now say what to fix when a server has no usable address, and refresh after a refused publish or a network access change.
- 35320ea: Remove the legacy packages feature. The `packages` and `integrations` services are gone, and `deployments.create` and `deployments.evolve` no longer accept `packages`, `upsert_packages`, or `exclude_packages`. Older clients that still send them alongside OpenAPI or function changes get a normal response and the values are ignored, but a request that only changes packages is now rejected for having no OpenAPI or function asset. Evolve and redeploy no longer copy package installs, so deployments become package-free over time. Deployments still return `packages`, always empty, so older clients keep working. Tools from a package that an existing deployment installed no longer resolve, though an MCP server can keep listing them for up to an hour from its toolset cache after rollout. The dashboard drops the Integrations page and the assistant onboarding `list_integrations` tool, and redeploy previews no longer count packages.
- 4f788ba: `POST /rpc/projects.setOrganizationWhitelist` returns 404, and the TypeScript SDK has no `projects.setOrganizationWhitelist` method. Staff change an organization's whitelist status in the admin dashboard, which handles every organization, including ones with a trial record. Scripts call `POST /admin/organization.update` on the admin server with `id` and `whitelisted`, a `gram_admin` session cookie, and an `Origin` the admin server accepts. The Admin MCP `set_organization_whitelist` tool requires Admin MCP writes and `admin:write`, and refuses organizations with a trial record. Every path records an audit event in the same transaction as the change.
- 195687c: Shadow AI now shows blocks on AI clients that Speakeasy removed from its catalog, or whose sign-in documents are turned off. Each one has a note saying the block still applies, and admins can change or clear it. A client with no known kind is listed under Other. The scan library no longer lists removed clients, because devices do not scan for them.
- eb21be6: Beta and Preview pages in the sidebar are grouped under their "In Beta" and "In Preview" sections again. The small colored dot next to each page is gone, because it looked like an unread notification.
- 833876c: Require the `producer` API key scope for the `variations` service endpoints (`variations.upsertGlobal`, `variations.deleteGlobal`, `variations.createGlobal`, `variations.listGlobal`, and `variations.listGroups`). Align `variations.upsertGlobal` and `variations.deleteGlobal` RBAC checks with `variations.createGlobal` by requiring `mcp:write` on the project, and update the dashboard source tool editor permission gate to match.
- 436e606: On a Watchdog signal page, MCP findings whose matched value is locked behind chat:read now offer a way in above the evidence: the admin viewing the page can grant themselves temporary chat:read access. Before, these rows showed only "Requires chat:read" with no way in.
- 85c0611: A pending invitation refuses organization creation only when the inviting organization has a verified domain matching the invitee's email domain. The Platform MCP sign-in and the dashboard sign-up, register and assistants paths apply the same rule. Any other invitation into an organization with the Platform MCP enabled is listed on the Platform MCP organization form as an optional choice, beside the option to create an organization.

## 0.159.0

### Minor Changes

- 631693d: New self-serve free trials start after an organization admin adds a card. The card is saved with Stripe and is not charged during the 14-day trial. Prepaid cards are not accepted, and a card can start only one free trial. Until a card is added, the organization shows a **Start your free trial** page; members who are not admins are asked to contact an admin. When the trial ends, the saved card is offered when you start pay-as-you-go billing. Trials that are already running are not affected.

### Patch Changes

- 6dc2d1c: MCP clients configured with a URL that serves no MCP server now get JSON errors they can read instead of a parse error. The "mcp server not found" message says how to find the server's current URL in the dashboard. Requests from MCP clients to MCP URLs that match no route, such as a server URL with an extra path segment, answer with a JSON or JSON-RPC error instead of a plain text page. Root OAuth and OpenID discovery documents and `POST /register` on the dashboard answer with a JSON 404 instead of the dashboard page. Stream and session termination requests for an unknown MCP server answer not found instead of 405. A disabled MCP server now answers metadata, registration, stream, and session termination requests exactly as a missing one does.
- 68d18fa: Add a staff switch in the admin dashboard that turns self-serve signup off across all organizations. While it is off, new self-serve organizations and self-serve trials are refused with a message pointing to sales.

## 0.158.0

### Minor Changes

- 62aff2b: The Project Assistant now knows what the user was just doing in the dashboard. The dashboard keeps a short log of the pages the user opened, the result of each action they took, the errors it showed them, and repeated failures of the same action. When the user opens the docked assistant, the new `assistants.inferIntent` endpoint reads that log with a small model and returns the user's likely goal and blocker, a one-line opener, and up to three prompts written for that task. The dock shows them above its usual suggestions. Each message to the assistant also carries the log and the inferred goal in its `<dashboard_context>` block, so a question like "how can I see if this worked?" is answered about the action the user just took instead of with a clarifying question. The log stays in the browser and goes only to Speakeasy's server, it names API calls but never their arguments, and the endpoint stores nothing. The dashboard side is behind the `assistant-activity-context` feature flag. Chat titles and summaries now skip a leading `<dashboard_context>` block.
- 4907847: The project homepage now has widgets for more product areas: **MCP servers** (servers waiting for review, gateway sign-ins, plugins), **Risk** (findings, policies, unreviewed servers), **Devices and cost** (device agent coverage, budgets), and **Skills and assistants** (most used skills, suggested skill edits, assistants). The Project Assistant stays pinned as you scroll, and the slot under it crossfades to the widget for the section you are reading. A fade with a down arrow shows there is more below.

### Patch Changes

- 2dc93ed: Setup instructions the dashboard generates now name the Speakeasy host they were generated on when a client's default host would not reach it, for example on another region's deployment. This covers the device agent `managed.json`, macOS configuration profile, Intune package and cloud environment script (`_control_plane_url`), the `speakeasy-hooks install` commands (`--server-url`), and the CLI instructions (a `speakeasy auth --api-url` step). On such a host, personal device agent sign-in now warns that it reaches only the agent's default host and points to `managed.json`, and the CI push instructions mention `SPEAKEASY_AI_API_URL`. Instructions generated on the US hosts are unchanged.
- fd1559f: Disambiguate MCP servers that share a display name by showing their slug in the guardrail scope picker, and add a `Project Overview` page heading to the terminal project homepage.
- ea3ec63: Manage MCP access for Kit assistants from their overview. Kit connects to the Project Gateway as its single MCP endpoint for both project servers and built-in toolsets, so server grants take effect without restarting the runtime, and the MCP servers panel shows when another rule allows or blocks access.
- 3148949: The project homepage shows each **Needs attention** problem in full, and every widget row asks the Project Assistant instead of opening a page. Asking from several widgets continues one conversation, and a new question interrupts a running reply. The terminal lists your five most recent chats, any widget can be expanded, and the **Spend** line now follows the same week-over-week change as its percentage.

## 0.157.1

### Patch Changes

- 5eef061: Gateway edit controls now check write access in the gateway's own project, so a grant limited to another project no longer shows them as editable.

## 0.157.0

### Minor Changes

- eb154bd: Intent-based policies now use six reusable primitive labels and ten composed rules, adding protections against broadcasting personal data and making unreviewed public releases.
- f69af0d: Members can now ask for time-based access. Requesting access opens a dialog that shows what is being asked for, asks how long it is needed (1 hour, 2 hours, 4 hours or end of day on the member's own clock) and takes an optional note for the administrators. The Access Requests tab shows what each requester asked for in a new "Wants it" column, and the decide dialog suggests the matching window, or offers the requester's own deadline.
- 1702f18: Behind the `terminal-home` flag, the project homepage puts the Project Assistant in a terminal-style panel beside five widgets: what needs attention, spend against last week, the servers whose usage changed most, live and recent agent sessions, and tool calls by hour. Clicking a row in a widget asks the assistant about it.

### Patch Changes

- 637f8cc: The Agent Feedback tab, the MCP feedback API description and the `mcp_feedback.submitted_v1` webhook payload now say that secrets and personal data in a report are masked on a best-effort basis, so some may remain.
- b5a6e25: `telemetry.getObservabilityOverview` takes `tool_calls_only`. When set, chat, token, cost and session duration figures come back as 0, and overviews of two hours or more can be read from pre-summed tool call counts instead of raw logs, with periods aligned to 15-minute boundaries.
- 3570e4d: The MCP server Overview tab, a gateway's activity section and a source's activity panel now ask only for tool-call figures, so the server can answer them faster.
- 6261b60: An agent's tab and setup step for its MCP servers and how Speakeasy signs in to them is called MCP sign-in again, instead of Server sign-in.
- 8a39bb4: The Shadow MCP page and server pages show progress and explain failures. Retry buttons spin while they work, gathering evidence and saving a server name show a spinner, and the decision button reads "Approving…" or "Blocking…". Failed loads show the reason under a plain title. Failed actions raise one toast with a plain title, the reason, and Retry where it helps, instead of a generic "Request failed" toast beside a second one with no reason. A successful rename is now confirmed.
- 7e487f9: Beta and Preview pages in the sidebar now show a small blue or orange dot instead of a boxed section with an "In Beta" or "In Preview" caption. The dot grows into the Beta or Preview tag when that page is open, so the current page is the only row that stands out.
- 05c984d: The suspected problem sheet says in a plain sentence where the failures came from, names the app only when every person in the problem shows it, and dates times that are not today, including in the chart's tooltips. When there are no suspected problems, the provider Overview and a server's Clients and Sessions tab no longer show an empty panel.

## 0.156.0

### Minor Changes

- b598d9f: Add an Intent-based policies page, rolled out to selected people, that replays a stored or uploaded session and shows which tool calls the intent guardrail would permit, ask about, or block.
- 65d5577: Add agent feedback for MCP servers. Turning it on from a server's new Agent Feedback tab adds one tool to the server, `submit_feedback` by default, that agents call to report what blocked or confused them. Nothing else needs configuring, and the tool's name and instructions can be changed. Reports are stored with secrets and personal data masked, and the tab shows 30-day counts by severity, the tools named most often, and every report. Reports can also be sent on: a new "MCP feedback" data export delivers each one as an OTLP log, and a new `mcp_feedback.submitted_v1` webhook event carries it to subscribers. It is available on MCP servers built from an OpenAPI document or functions.
- 640125d: The Suspected problems panel on an MCP sign-in's Overview and on an MCP server's page now shows real problems instead of sample data. Each problem counts only the MCP sign-in's own servers. A problem that is no longer listed says so. Connection Logs can filter by more than one server or person, so a problem's link shows its attempts.

### Patch Changes

- bd8bc93: The shared authorization server step of agent setup now says where the chosen server is managed (the MCP Sign-in page) and links to it. It also no longer claims the agent's servers already use the recommended server when none of them do.
- 4e7b2a9: When the Shadow AI policy saves but an AI tool decision does not, one toast now says the tool keeps the decision it had before, instead of calling it unreviewed and showing a second raw error.
- e9190f0: A click anywhere inside a filter chip, including its padding, now opens it. Before, only a click on its text or coloured square did.
- 8859e99: The MCP access pages count each tool under the one disposition the server matches it by. A read-only tool that is also idempotent no longer shows as covered by an idempotent rule, and role suggestions now leave out a role whose broader block takes the requested access away.
- 4f04cf7: The MCP access pages now count and match each tool under its one disposition everywhere, including the tool picker and the Team Access narrowing dialog. A rule for unannotated tools now covers tools that declare no annotation.
- 47a777e: The refresh button on an MCP sign-in connection now spins while it checks, then says what it found: still expired (reauthenticate), working, not connected yet, or that the check failed.
- bb2b7ea: An MCP connection whose upstream token never expires now reads as "Never expires" on the agent sign-in step. Before, the server sent a zero date for the missing expiry, so the dashboard marked the connection as expired and said it ended almost 2026 years ago.
- a14fba5: The Platform MCP install-method cards are clearer: the marketplace option shows a "Recommended" badge beside its title, and the manual option no longer labels itself a recovery option.
- 609b076: The private network setup sheet always shows the tailnet gateway's Tailscale steps. It no longer waits for a rollout flag or switches to the Kubernetes operator's policy and tags.
- 3a22595: The MCP Sessions page and the organization's MCP Authentication page are now both called MCP Sign-in, and what they list, formerly an MCP Authentication Provider or user session issuer, is now an MCP sign-in; page addresses stay the same.
  
  An agent's step and tab for how Speakeasy signs in to its MCP servers is now called Server sign-in, so it is not confused with MCP sign-in.
- 74c0a9f: In the role editor, ticking one more tool on an MCP server whose Connect is limited to tool kinds (for example read-only and unannotated tools) now adds that tool beside the kinds instead of turning them into a list of tool names, so tools of those kinds added later stay covered. When a save does remove a kind rule, the review dialog lists it.
- 23d78ce: The Shadow AI scan targets page no longer shows a library version number, and saving a target now simply confirms the save.
- 2f31319: Opening a Shadow MCP server shows the app's page loader until the server is loaded, instead of a placeholder title, the raw URL slug and a skeleton table.
- 1ebbf66: Clicking "Make official" on a Shadow MCP server no longer shifts the buttons beside it. The button keeps its size and shows a spinner while the link saves, and the official server panel fades in when it replaces the options.
- 14c6536: On a Shadow MCP server's access review, "Who asked, and why" and "Have we decided on this before?" now end at the same height. An empty list is drawn in the same frame as a full one, so the two columns read as a matching pair.
- 9a86ffe: MCP server Identity settings and agent setup now show the upstream credentials offered by each proxied server. Catalog setup shows a warning when upstream sign-in cannot be verified.

## 0.155.0

### Minor Changes

- 715566e: Adds MCP connection health to MCP Sessions behind the `mcp-connection-health` flag: an Overview tab with the sign-in summary, denied clients and recent sign-in activity, Connection Logs beside Active Sessions with filters, reference search and an attempt's details, the same view locked to one server on its Clients and Sessions tab, and an "Ask AI to investigate" button. Suspected problems show sample data until their API ships.

### Patch Changes

- 715566e: The MCP authentication provider's Overview now covers signing in to Speakeasy only. Its chart and sign-in activity count attempts that ended at Speakeasy's sign-in or sign-in renewal, and their links open Connection Logs filtered to the same steps, so the totals match. Problems connecting to a service show on that server's page. `getSignInSummary` takes optional `steps`, matching the Connection Logs step filter; without it the summary counts what it did before: all four sign-in and renewal step groups, the service ones included.
- 16abfa7: Adds the `mcpConnectionHealth` API behind the `mcp-connection-health` flag: Connection Logs for one MCP authentication provider (a paged list with repeats folded into one row, totals and a count per filter value, one attempt's steps, and lookup by reference), the sign-in and renewal summary, active sessions per day with the average session length, and the apps refused at sign-in. Members without permission to read logs see only their own attempts, and the reads say when the organization has logging off.
- 1d69491: MCP Sessions is no longer listed under In Beta.
- bb368b3: The time range picker now shows the times of a custom range that doesn't start and end at midnight, so a range dragged across the Tool Logs timeline reads "Nov 16, 11:34 AM – Nov 17, 11:34 PM" instead of "Nov 16 – Nov 17", matching the rows below it. Picking days in the Tool Logs calendar now includes the last selected day; before, "Nov 16 – Nov 17" listed only Nov 16.

## 0.154.2

### Patch Changes

- 4401be3: When upstream auth enforcement refuses a call because the caller may not use a connection, the refusal now shows under failed authorization checks on the agent's or person's Permissions tab and in Roles & Permissions. A personal connection used by anyone other than its owner is listed with the reason "This connection belongs to another member and works only for them." The record names the server and the connection, never the connection's owner or upstream account. The Platform MCP `list_agent_authorization_checks` tool lists these refusals with the server they happened on.
- bed51b1: Full-page Project Assistant conversations now fill the window, with the composer pinned to the bottom instead of scrolling with the transcript.
- 204fe8c: Make prompt-based risk policies available to every project without a feature flag.
- 05c5f3f: The tool narrowing dialog on an MCP server's Team Access tab now counts each tool once, under the one annotation access is checked against, so an OpenAPI GET that is also idempotent and open-world counts only as read-only. A selected annotation stays visible even when no tool carries it, so it can still be cleared.
- 96b0aa3: Consolidating one MCP Authentication Provider into another no longer refuses when both hold a copy of the same dynamically registered OAuth client and nothing signs in through the source's copy. That copy is retired in favor of the target's, the same way clients resolved from one Client ID Metadata Document already merge. A copy that has a sign-in or approval (even an expired sign-in), that belongs to an assistant, or that an issuance selection profile pins, still blocks. The consolidation preview lists merged client IDs in the new `merged_client_ids` field, the dashboard says how many clients merge, and the consolidation audit event records them.
- 2d3daed: Shadow MCP official servers now use "Make official" wording instead of "link", so the action says what it does: direct connections are blocked and agents are sent to the official server. This covers the Shadow MCP page, the catalog and server setup flows, the audit log, API descriptions and the hook block reason.
- bed51b1: Keep the assistant's working indicator on screen for the whole turn. The chat no longer looks idle after the assistant finishes a paragraph and before its next step starts, or while it writes the heading for its first batch of tool calls.

## 0.154.1

### Patch Changes

- 9a5d737: The MCP Authentication Provider's Connections tab button that registers a client by hand now reads "Register OAuth client" instead of "Register agent", and its sheet explains that it is for MCP clients that can't register themselves through dynamic client registration (DCR) or a client ID metadata document (CIMD). The old wording read as creating a new agent identity.

## 0.154.0

### Minor Changes

- eacd2ef: Read deployment-specific dashboard settings (PostHog, Datadog RUM, tunnel host, custom domain target, Pylon app and first-party hosts) from runtime configuration supplied by the deployment instead of matching the browser host against a list of production hosts, so one dashboard image serves every partition. Removes the unused Elements Datadog RUM error tracking.

## 0.153.0

### Minor Changes

- 2a23053: Roles & Permissions has an Access Requests tab listing members' pending requests. Reviewing one, or opening it from the email or Slack link, lets an administrator approve it for 1, 2 or 4 hours or until the end of the day, deny it, or assign a role. A member who has asked sees their request as pending on the page they were blocked on, and access that can't be given temporarily tells them to ask an administrator instead.

### Patch Changes

- a62cd80: A member waiting on an access request now sees the page open up as soon as an administrator decides it, wherever they asked: a banner, the popover on a disabled button such as Create MCP server, or a full page. Previously, closing the popover stopped the check until the page was reloaded.
- b1c1e0c: An agent's MCP sign-in tab no longer marks every personal server "Could not check connection" for an admin previewing roles: reading an agent's attached connections now follows the same permission check as the rest of the agent's pages. A viewer who may not see the agent's attached connection is told so plainly, and that server is no longer counted on the tab.
- a6fc982: `keys.list` can now return one page at a time. Send `limit` (1 to 100) to get a page, then pass the returned `next_cursor` as `cursor` to get the next one. Keys come newest first. Send `search` to only return keys whose name contains that text, ignoring case. Callers that send no `limit` still get every key in one response, as before. The dashboard's API Keys page now loads 50 keys at a time with a "Load more" button and searches on the server, so it stays fast for organizations with thousands of keys.
- 427498d: Setting up Enterprise Managed Auth on an MCP Authentication Provider now asks for one thing: the identity provider's issuer URL. "Set up EMA" opens the field in place, with no choice between providers and no trip to the Okta page. An Okta org URL such as `https://acme.okta.com` works, and a pasted Okta admin console URL is read as the org URL.
- 07717cf: On an MCP server's Team access page, giving someone connect access to a set of tool annotations, such as "Read-only", now works when they hold no connect access yet. The choice used to save as blocks on the other annotations only, which left the person with no access at all.
- 95c9bbb: The MCP server Overview keeps its labels while usage loads, so only the figures shimmer, and coming back to the tab within a few minutes shows the last figures at once instead of reloading them.
- e01f674: Changing the time range on the MCP server Overview shows the loading state in the top-tools lists until the new range arrives, instead of the previous range's tools.
- a92b906: The dashboard no longer records screen sessions. PostHog session recording and Datadog session replay are switched off, and the Claire de Fermat tracking pixel is removed. Product analytics events and Datadog performance and error monitoring are unchanged.
- cba49d7: Opening an MCP server's pages no longer creates a client session for the viewer. The readiness check only asks an issuer-gated server whether it answers after you connect your account in Inspect.
- 8e5b454: Access requests can now be stored and decided. With the access requests rollout on, requesting access records a pending request that an organization administrator can approve as a temporary grant or deny, through the new listAccessRequests, decideAccessRequest and withdrawAccessRequest endpoints. Scopes that cannot be given temporarily can no longer be requested while the rollout is on. Administrators are still emailed.
- b93dd41: A tool with no annotations is now classified as unannotated. A rule with no annotation limit still covers it, a rule limited to read-only tools no longer does, and a tool that says it is both read-only and destructive is treated as destructive. The access, agents and Platform MCP APIs accept `unannotated` as a rule's annotation, and the role editor classifies tools the same way the server does and keeps a rule's unannotated selectors when another annotation is edited.

## 0.152.0

### Minor Changes

- 1f606ba: Catalog cards now show how much your team already uses each server, from Shadow MCP: "Used by 5 people · 51 calls". The table view has a matching "Your team" column, and a "Most used by your team" sort puts those servers first. Org admins see this. The usage loads after the catalog, so the cards never wait for it.
- b0ce6aa: Remove the Playground page in favor of each MCP server's Inspect tab, which has the same test chat. Old Playground links open the MCP page, and a tool's "Test in Playground" action is now "Test in Inspect". The unlinked SDKs page is also removed. The "Playground" model key slot is now labelled "Dashboard chat" and keeps covering the same completions.
- 4e0ba52: Adding a credential for people's own accounts now detects the authorization server the MCP server advertises. When the project already has it, it is preselected; when it does not, it is added when the credential is saved, so there is no trip to Authorization Servers first. New MCP servers, credentials and authorization servers also get a readable name when none is typed: the name the server reports for itself when it can be reached without signing in, or one read from its address, such as "Canva" for mcp.canva.com.
- 6bd7deb: The Windows device agent setup now has a "Download Intune package" button. It builds the three Win32 apps Intune needs (the identity config, the agent msi and the tray startup shortcut) as ready-to-upload `.intunewin` files, with a fresh agent token and the org's settings already filled in. A README in the bundle lists each app's install commands and detection rules, so admins no longer need IntuneWinAppUtil.
- cb66876: An MCP Authentication Provider's Connections tab, under Identity > MCP Sessions, has a Register agent button for agents that cannot register themselves. It asks for a name, redirect URIs and the token endpoint auth method, then shows the minted client ID and secret once. The tab now also lists the provider's registered agents before they have signed in. A registration's redirect URIs can be edited from its detail sheet, except for CIMD agents, whose metadata document sets them. Both are shown only to people who can manage the provider's agents.
- c8f8efd: Roles and agents can now be limited to particular upstream credentials. The role editor and an agent's Permissions page show every credential by kind, with a tick on all credentials, one kind, or one credential, and a block that wins over any tick. A wide tick can be split into one per kind or per credential so one can be taken away while the rest stay, and unticking a credential that comes from a wider tick splits it for you. The role editor's MCP server grid shows how many of each server's credentials the role can use and flags servers it can connect to but not sign in to, and a server's Check access shows which credentials a member can sign in with and which rule decides each one.

### Patch Changes

- ee3d0aa: A sign-in made through a team gateway now counts for each member server whose own sign-in issuer binds the same OAuth client. The agent credentials wizard shows those servers as connected, and attaching the connection to an agent succeeds. A connection for a client the server does not bind still does not count.
- 617fb1d: MCP server Inspect now signs in through the server's OAuth consent page. It lets you choose an upstream credential before listing or running tools, including when no credential is bound to the authorization server.
- 945db76: MCP server detail pages give more room to the tab content on short screens. The header is shorter, with its controls in one row, and it scrolls away while the tabs stay at the top.
- 9ca1606: The Shadow MCP server table loads every page with "Load more". The control now sits below the last row instead of floating over the rows as you scroll, and new rows append in the server's order. The list endpoint is declared as cursor-paginated, so SDK clients get page iterators.
- b337155: The Shadow MCP default-mode dialog now closes as soon as the change is saved, instead of waiting for the server inventory to reload.
- b5aaecd: Simplify the Shadow MCP page. The header is one short line and the Project Assistant no longer floats over these pages. The table's two date columns become one Last active column: the last call, with when an agent last listed the server under it, sorted by the later of the two. A server's page now leads with its status, then a pending access review, the official server, and who uses it, with the gathered evidence and web research behind one Evidence row.

## 0.151.0

### Minor Changes

- 257dd57: Automatic MCP server adding for plugins is now opt-in. Each plugin has an Add MCP servers automatically switch on its Settings tab, and it is off by default, including for existing plugins and plugins that role setup creates. While it is off, assigning a role to the plugin, changing a role's access, and new servers becoming available never add or remove the plugin's MCP servers; only people who edit the plugin change its server list. Turning it on adds the servers the plugin's roles can use now, except ones an admin removed before, and keeps the list in step with later access changes. Turning it off keeps the current servers. The Platform MCP plugin list reports the setting. When creating a plugin in the dashboard, both Sync changes automatically and Add MCP servers automatically now sit under Advanced settings and start off.
- e5fc8aa: A Shadow MCP server can be linked to an official version that Speakeasy serves, from its own page. The page recommends the quickest way and keeps every other way under Advanced: link the project server that already serves the same URL, add the server's Speakeasy catalog entry, make a new server when Speakeasy can register itself with the sign-in provider, or set one up by hand. Adding from the catalog and making a new server both happen in a sheet on the same page, with everything filled in and identity choices under Details. When the provider needs a hand-registered client, the sheet takes it with the server's own Identity settings, then turns the server on. The new server is linked as it is made, and opens in a new tab to inspect and try. When nothing can be set up automatically, the page takes a request for help.
  
  While a link is on, direct connections are blocked. The block message names the official server, or the gateway that serves it, and its address, so the agent can switch. The link can be switched off while the official server is tested, so direct connections follow the project's default and the server shows its ordinary access status, switched on again, or removed so another server can be linked. Under Advanced, any server in the project can be linked. Each change is recorded in the audit log.
  
  The URL check reports how Speakeasy can register with a server's sign-in provider: dynamic client registration, a client ID metadata document, or neither.
  
  The Shadow MCP page's header sets what happens to a server nobody has decided on. Allowed by default is built in and needs no policy: every server connects unless an administrator denies it, and a server linked to an official version sends agents there. Blocked by default creates a policy behind the scenes that blocks every server nobody approved, for everyone or, under Advanced, for chosen people or roles. Switching back removes it. Decisions in Decide Access can likewise be narrowed under Advanced: a denial blocks the server only for the people or roles it names, and an approval lets only them through while everyone else is blocked. The server then shows as restricted. That policy no longer shows in the Guardrails list, and Shadow MCP is no longer a built-in rule when creating a policy. Shadow AI policies stay in Guardrails.
- e5fc8aa: Shadow MCP has its own page in the sidebar, next to Guardrails: the MCP server inventory and its approvals. The page header opens the project's Shadow AI policy, or sets one up when there is none. Guardrails no longer has the MCP approvals tab; links to it open the Shadow MCP page. Shadow AI targets stay in Guardrails. Command K finds the Shadow MCP page and each Shadow MCP server by name.
- 4577b04: Mistral Vibe is now a supported agent for plugin distribution and observability. Feature plugins publish as portable Agent Plugins 1.0 packages at `<slug>-vibe/` in the marketplace repo, and every organization gets an `<org>-observability-vibe` hooks package — also downloadable as a ZIP via `plugins.downloadObservabilityPlugin?platform=vibe` — that Vibe runs automatically once copied into `~/.vibe/plugins/<org>-observability/`. The hooks relay speaks Vibe's `pre_tool`/`post_tool`/`post_agent` protocol and resolves MCP server URLs from Vibe's config and installed plugins, so Speakeasy-hosted servers are recognized instead of treated as shadow MCP. Install instructions for Vibe use `vibe mcp add <name> --url <url>` plus `/mcp login <name>` — the CLI writes the OAuth auth table that a hand-written config block lacks — in the plugins install dialog and the Platform MCP walkthrough, and publish status reports the real `vibe_observability_plugin` slug once the org's published hooks include the package. Hook coverage today is tool calls and turn end; prompt and session lifecycle hooks are a planned follow-up.

### Patch Changes

- bb3aa2b: Keep broad Command K searches responsive by rendering only the top 40 deterministically ranked results, including catalog entries and specialized local actions.
- 4fb96c0: Deployments can turn assistants off with `GRAM_ASSISTANT_RUNTIME_PROVIDER=disabled`. The server and worker then start without a GKE cluster, Kit or snapshot settings, and build no Kit configuration. Assistant endpoints that would start or drive a runtime answer `501` with "assistants are not available on this deployment", assistant triggers cannot be created, updated or resumed, trigger dispatch to assistants is dropped, the Speakeasy Slack app replies that assistants are unavailable, and the runtime reaper and janitor schedules are not registered. The organization product features report the new `assistants_available` field, and the dashboard hides the Project Assistant, Assistants, Chat and their Command K entries when it is false. The `gke` and `local` providers behave as before.
- 2da894c: Speakeasy can run with Functions turned off by setting `GRAM_FUNCTIONS_PROVIDER=disabled`. A disabled deployment needs no Fly.io or Tigris settings and never calls either. Function uploads and deployments that add function sources are refused with "functions are not available on this deployment", deployments that carry existing functions fail with that reason in their logs, and calling a function tool returns a failed tool result with the same message. Product features report the new `functions_available` field, and the dashboard hides the Functions entry points when it is false. The `local` and `flyio` providers are unchanged.
- 375835c: Show the gateway's built-in instructions telling AI apps that a connection status marked as needing an administrator won't clear by retrying.
- 7ca7e47: MCP server setup is its own page again instead of a modal over Overview. It keeps the server's header, with a link back to the server in place of the tabs.

## 0.150.0

### Minor Changes

- 6b81913: MCP Sessions opens on one MCP Authentication Provider, chosen from the picker in the page header, with its session length and client access beside the name. Its tabs are Connections (the sessions signed in through that provider), MCP servers (the servers and gateways that use it), and Settings (session length, client access, Enterprise Managed Auth, advanced details, and actions such as Make organization-wide). The page remembers the last provider you opened. Links to the old Configuration tab and provider pages still work.

### Patch Changes

- c381bab: Organizations whose custom domain has an IP allowlist can reach the agent gateway on that domain. The custom-domain ingress now routes `/agent-mcp`, the agent setup wizard and the one-line installer give agents `https://<custom-domain>/agent-mcp/<agent-id>`, and the federated access setup lists the custom domain as the MCP host. Other organizations keep the platform host.
- 13f5d9d: Search for a GitHub organization by handle or paste its URL during MCP server setup.
- 78f303e: The row actions on the Guardrails policies, exclusion rules, and quarantines tables are no longer cut off at the table's right edge. The actions column now keeps a fixed width that fits its button.
- 8e3cf52: A new private network connection now shows as pending, not as an error, while its gateway hosts are still coming up: while the first HTTPS certificate request is in flight, and for the first minute while the tailnet auto-approves the hosts. If a certificate request is refused, the Domains page now shows the reason the gateway reported, such as a Let's Encrypt rate limit and when the gateway retries, instead of always blaming the tailnet's weekly certificate allowance.
- 00c0e22: Icons rendered through the shared `Icon` component now appear immediately instead of popping in a moment after the page loads.
- 1f2f51a: The private network setup steps now show the Tailscale tag the environment's gateway actually uses, read from the API, in the tailnet policy snippet, the OAuth client step and the approval help. Gateway machines can carry an environment qualifier (`speakeasy-gw-<qualifier>-<slot>`) so two environments sharing a tailnet register devices that can be told apart; production names are unchanged.

## 0.149.0

### Minor Changes

- 853aa66: Organization admins can give themselves temporary access where a page refuses it. Wherever the dashboard says a permission is missing, an admin now sees **Grant myself temporary access** for permissions that can be given for a limited time: they pick 30 minutes, 2 hours, 4 hours, end of day or 24 hours, give a reason, and the access applies at once and is recorded in the audit log as self-granted. Members still ask an admin. Risk Events, the transcript sheet, Agent Sessions, skill insights and Watchdog evidence offer this where `chat:read` is missing, for one session or for every session. While any temporary access is active, a **Temporary access** panel floats in the bottom-right corner of every page, listing each grant with what it covers, when it ends and the time left, and a Revoke button that asks once. The Authorization Challenges view shows denials answered by temporary access as **Temporary** until the access ends.
- 8d58f27: Every saved data export now has a Send test event button in its settings, for org admins. It sends a test event to the destination and shows the answer right there, such as a refused API key or a wrong URL. For product telemetry it sends a test log, trace and metric, and shows the answer for each. After a test, the dashboard shows the test event ID with a copy button, so you can find the test in your destination.
- 9489cb9: Turn on Enterprise Managed Auth from an MCP Authentication Provider's page. Choose Okta, which checks the Okta domain and brings you back, or any identity provider that publishes signing keys. A project-specific provider is offered the move to organization-wide first, and a provider whose browser sign-in already goes through Okta is changed from the Okta connection.
- 9489cb9: An MCP Authentication Provider's page sets session length and client access in their own sections. Client access offers Known clients and Any client, each with when to pick it, and warns before narrowing to known clients that this can drop active connections. Known clients shows the clients Speakeasy allows, each opening the documents it allows, and the clients your organization added, which you can add after checking their document, or remove.
- a4d94ce: MCP connection log exports set to "Warnings and errors" or "Info, warnings and errors" now also send failed sign-in steps that may still recover, such as a saved sign-in the service no longer accepts. They arrive as warnings with `speakeasy.mcp_connection.final=false`. Normal sign-in steps are not sent. Exports set to "Errors only" are unchanged.
- 9489cb9: MCP Sessions gains Overview and Configuration tabs. Overview lists connections as before. Configuration lists every MCP Authentication Provider this project's servers can use in one list. The automatic session refresh policy moves from MCP Sessions to Authorization Servers. A provider's own page now holds its session settings, and an MCP server's Sessions section picks a provider and links to it instead of editing them.
- 9489cb9: Open the Okta identity provider on an overview: enter the Okta domain and see what Okta can do here. Enterprise Managed Auth is ready from the domain alone, application sync asks for an Okta connection, and Cross App Access follows sync. Arriving from Enterprise Managed Auth setup shows where to return, and a deployment that cannot hold Okta connections says so instead of showing an error.
- 9489cb9: Okta applications move to Add MCP server as a Sync from Okta option, behind the `okta-mcp-import` rollout flag. Suggested servers are added to the current project. Before Okta is connected the page explains what syncing does and links to Okta setup, and a deployment that cannot hold an Okta connection points to the catalog instead.
- 33a5bf2: Each project's MCP Servers list now leads with its Project Gateway, the Organization Gateway limited to that project's servers, in place of the Organization Gateway. The Project Gateway page shows the project's endpoint, installation steps, connections, and activity to anyone with access to the project, and carries the switch that turns gateways on or off for organization members. The Organization Gateway page now points to Project Gateways and keeps only its endpoint and switch. `organizations.getProjectGateway` returns the selected project's gateway URL. `gatewaySessions.list` and `gatewaySessions.listFacets` accept `project_id` to list one project's gateway sessions, and `telemetry.getProjectGatewayOverview` and `telemetry.getProjectGatewayUsage` replace the organization-wide gateway activity endpoints. In the Platform MCP, `list_gateway_sessions` gains a `project` scope and `get_organization_gateway_activity` accepts `project_id`.
- c6e9a3e: An MCP Authentication Provider's page warns when the remote session clients it binds don't match the ones its MCP servers use, and shows which clients differ on each side.
  
  The new `listRemoteSessionClientBindings` endpoint is marked deprecated from the start: the remote session clients bound to a provider are no longer authoritative, and readers are moving to each MCP server's own client associations. The endpoint exists only to surface drift during that migration.

### Patch Changes

- 106f30b: The agent setup wizard now says which sign-ins an MCP server still needs, so "Requires connection" after a successful sign-in comes with the services left to connect. Set up Claude Tag is offered only to people who can manage workload identities, and a direct link to it warns everyone else up front.
- 3442a20: The data export test event ID attribute is now `speakeasy.test_event_id`, so destinations that nest dotted names, such as Datadog, keep `speakeasy.test_event=true` and filtering on it works.
- 1150f4f: Adds the `legacy-alias-endpoints` operator backfill, which gives each hosted MCP server an explicit endpoint for every address its legacy toolset alias still serves, so stored client URLs keep working once the alias is removed. The backfill keeps those addresses' slugs even when they lack the organization slug prefix or exceed the 40-character hosted slug limit. Updating an MCP endpoint checks the prefix only when its address changes, so an existing unprefixed endpoint can still be saved. The dashboard's address editor shows such a slug as it is stored and adds the prefix only when the address is renamed.
  
  A hosted MCP server that has an endpoint on the organization's live custom domain now shows that custom-domain URL in its toolset view, its exported MCP metadata and assistant connections, the same URL plugins already use. Before, these showed the platform URL when the server also had one. The dashboard still lists a domain-root server's address in its `/mcp/<slug>` form, which also serves.
- 38d220e: Search authorized project resources, active organization members, and registered agent identities through one bounded request so Command K avoids cold-open inventory fan-out while preserving identity actions, access controls, and privacy-safe deterministic ranking.
- 8000318: Long role names on an identity's Access tab no longer run over the role's description. The role column now widens to fit the longest name.
- a2d4e9d: Blocking a principal's view access to an MCP server now also takes away manage access, matching how blocks already work for projects, environments, skills and assistants. Blocking connect still leaves view and manage in place. The MCP access page shows the manage line as blocked when a view block covers it.
- c10d4df: The Playground shows the chat credit limit message again when a model request is refused for lack of credits, instead of "An error occurred."
- d077556: Remove the external MCP fields from the API. Deployments no longer list external MCP sources, evolving a deployment ignores `exclude_external_mcps`, toolsets no longer carry external MCP header definitions, and the `externalmcp` tool type is no longer a valid tool filter. The deployment external MCP counts stay, always 0, so older clients keep working. The dashboard drops its external MCP views, warnings and OAuth auto-setup.
- afa354f: The Billing page no longer opens an unused Polar checkout session for legacy paid organizations, and Stripe Checkout no longer waits on a rollout flag. Organization admins on a free plan always see the option to add a payment method.
- e36428b: Remove the deprecated `toolsets.setUserSessionIssuer` endpoint, which reached its sunset date. Link a sign-in provider with `mcpServers.update` and `user_session_issuer_id`, and detach it with `clear_user_session_issuer`.
- 2cfabd7: The server address settings no longer show the older Speakeasy address that only a toolset held, since that address no longer serves.

## 0.148.1

### Patch Changes

- ec8198a: Disable browser translation to prevent React DOM crashes and restore cross-origin font loading for embedded pages.

## 0.148.0

### Minor Changes

- b1631cf: Add guided setup for Okta Managed MCP Server with organization configuration, Web and Native app credentials, instructions for granting access in Okta, sign-in, and connection testing.

### Patch Changes

- 9f04e25: Administrators can attach an upstream OAuth client to one MCP server with `remoteSessions.attachServerClientAssociation`, including a server on a shared user session issuer, and detach now has an undo. The client must already be bound to the server's own issuer. Attach also binds it to the issuers of gateways fronting the server, so their consent can offer it, and detach removes that binding when the client stays on the server's own issuer and nothing else on the gateway's issuer signs in through it. The audit log names the new `remote-session-client:attach-mcp-server` action.
- e62fc27: Clearly mark required fields in credential setup and explain why incomplete credentials cannot be added.
- 8e10356: Add a one-click Gateways quick filter to the MCP servers list, and give each source badge (Gateway, Hosted, Remote, Tunneled, Unproxied) its own color on MCP cards and table rows.
- 997f8d0: OpenCode plugin install instructions now install the plugin's MCP servers and skills, and offer observability as a separate optional step. The OpenCode observability setup now leads with the ZIP download and keeps the CLI as an alternative.
- 8aa24a1: Consolidating one authorization server into another now shows how each affected MCP server's OAuth clients would change before you confirm, and keeps each server's working OAuth client explicit through the move. The preview runs the consolidation and rolls it back, so it reports exactly what confirming would do: servers that would start or stop asking people to connect an account, switch providers, or keep their current client. It blocks the consolidation when a server would end up with two OAuth clients for one provider, or with a client its upstream does not accept. Consolidation now carries over only the OAuth clients something still signs in through, never a deleted one, and lists the rest. Previewing a consolidation now requires organization admin access, because it takes the same locks a consolidation does.
- 305e284: Okta identity providers, identity chaining through Okta and MCP research no longer wait on a rollout flag.
- 5853fc9: Shorten the no-authentication identity label to fit the server overview sidebar.

## 0.147.0

### Minor Changes

- 47b1fe9: Assistants no longer offer a "Set up agent identity" button, and the `assistants.upgradeIdentity` endpoint and the Platform MCP `upgrade_assistant_workload_identity` tool are removed. Speakeasy now moves each organization's assistants to their own agent identity: every assistant without one gets a dedicated agent, owned by the person who created the assistant, and its turns then run as that agent. The new agent can use every MCP server and skill in the assistant's project, and project inference when its owner can. An assistant whose creator has left the organization keeps running as before until it has a new owner. The organization's audit log shows these changes as made by the Speakeasy team.
- 61ec18f: The audit log page now opens on a **Team changes** view that hides Speakeasy's own background activity, such as publishing plugins and creating the API keys they use. That activity moved to a new **Automated changes** view, **All changes** shows everything, and the security view is now called **Access**. Older `?category=configuration` links open the Team changes view. The `auditlogs.list` and `auditlogs.listFacets` endpoints take a new optional `origin` filter (`user` or `system`). You can also filter the list by date range and by resource: pick one from the Resource filter or use the filter button that appears beside a resource when you hover a row.
- 8d61d27: Channels no longer appears in the sidebar or the command palette while it is in preview.
  
  For organizations in the preview, opening the Channels page directly now shows a **Home** view instead of the newest conversation. On a new project, Home walks through connecting agents until two of them are talking in a thread. Afterwards, it shows how many agents are online, what is unread, and the latest unread messages from each conversation. Agents are listed and shown by the name they chose when connecting, with the person who connected them as secondary detail. The steps to connect an agent moved from Channels settings to Home. Messages from agents you connected now count as unread.
- 2c4c684: Custom domain setup now shows the domain's designated CNAME target and ownership TXT record. DNS configuration and infrastructure diagnostics appear separately, with one recheck action and independent DNS freshness. Staff can inspect target adoption and diagnostics in the admin dashboard and Staff Admin MCP; organization administrators can read saved diagnostics through Platform MCP.
- 2f6177b: Tool Logs now opens for every member: without the View tool logs permission you see your own sessions and your agents' activity, with a notice that says so and a way to request wider access, and session details show the Tool calls view for your own and your agents' sessions.
- 5e45770: Add an "MCP connection logs" data export. When enabled, failed MCP connections and server problems an admin or service provider needs to fix are sent to the project's OTEL destination as `speakeasy.mcp_connection` events. By default, blocked or declined connections are not included. Connections through organization gateways are not included.
- 0b95ea6: Organization admins can import Gemini web chats into Agent Sessions through Google Vault. Connecting takes two saves: paste the service account key and enter a delegated Workspace admin, then pick the organizational unit to export, or Entire organization. Speakeasy finds or creates its own Vault matter, and syncs completed UTC days every hour. When Google refuses access, the error names the delegation scope or Vault privilege to fix.
- 8b1ec11: Setting up a personal sign-in for an MCP server now always creates a sign-in of the server's own. The dashboard offers **New from scratch** or **New from existing** in place of reusing a stored one: starting from an existing sign-in copies its settings for review into an independent sign-in, and the stored client secret is copied on the server without being shown. This stops a member's sign-in for one server from replacing the access another server obtained through a shared sign-in. Service accounts and stored or caller-supplied credentials can still be shared between servers, and existing shared sign-ins are left as they are.
- a87c444: The export sheet now lets you choose the lowest level of MCP connection logs to send: errors only (recommended), warnings and errors, or info, warnings and errors. Errors are failed connections. Warnings are blocked connections, such as someone without access to a server. Info is declined connections, such as a canceled sign-in.
- d733ce1: The request access page now shows which server and tool you are asking for: the server name, its URL or, without one, the identifier the agent used, and the tool. A new `risk.getPolicyBypassRequestTarget` endpoint reads a request link without filing the request.
- 28c5487: The role editor now shows a role's permissions on one page instead of two tabs. **MCP access** is a grid of projects and servers by Connect, View and Manage, with an **All tools** checkbox per row; click a server to unfold its tools and tick them one by one. **Platform access** is a card per area with one level each. Blocking moved out of the grid: **Deny explicitly…** is the last item of a row's, tool's or card's menu, asks for a confirmation, and every deny a role holds is listed in one **Explicit denies** box and counted beside Save. A new role can start from a template, and an existing role has a **Reset** button that puts it back as saved.

### Patch Changes

- c82c8e6: Speakeasy now moves organizations' assistants from the default runtime to the Kit runtime. An assistant is moved only once it has its own agent identity and is idle, and its next turns then run on Kit. The organization's audit log records each move as an assistant runtime change made by the Speakeasy team.
- 43f4687: The role permissions table, a server's Access tab and its access summary no longer show View or Manage as including Connect. A role that can view or manage a server now shows Connect as off until it is granted, and the Connect cell can be ticked to grant it.
- af6974e: Channels no longer shows up under **Recently visited** in the command palette. On the Channels Home view, the setup checklist no longer counts an agent that reconnects as a second agent, catch-up messages show how long ago they were sent, and the counts say when they only cover the conversations loaded so far. Messages from people show their name again.
- c2e2fbe: The dashboard now respects workload access blocks. A member whose workload access is blocked no longer sees workload identity controls the server would refuse.
- 973381b: Allow gateways to use and select live sign-in issuers shared by their organization, so settings remain editable after issuer consolidation. Keep automatic refresh working for project-owned OAuth registrations used through organization-shared sign-ins. Issuers from other organizations or other projects remain unavailable.
- 412b47e: The Inspect grid on a guardrail's Scope step is easier to read. Columns now say "What people type", "Tool calls", "Tool results" and "Agent replies". Each detector shows its recommended traffic, locked, until you turn on Customize for that row. Turning Customize off restores the recommendation. In Specific MCP servers mode the grid says which kinds of traffic aren't part of an MCP call.
- 7550c88: Remove intent decisions from the command palette and retire the launcher judging endpoint. Command palette results now use local fuzzy ranking only.
- 03679f1: The role editor lists the first 10 projects under MCP Access and folds the rest behind a "Show more projects" control, so a long project list no longer pushes Platform Access far down the page. Every project, Default included, now starts collapsed. Searching servers still covers every project.
- ef22e3b: A Shadow MCP server review that nobody requested now says "No one has asked for it" (and that an admin decided, when one did) instead of claiming an ask arrived from an unidentifiable user, and no longer shows a "raised" date for it.
- 6f51748: The breadcrumb on a Shadow MCP server page now reads Guardrails > MCP approvals > server and links back to that tab, matching the sidebar and where the page is opened from.
- 18de7bb: Add the `memory:read` and `memory:write` permissions for upcoming team memory in the Platform MCP. `memory:read` lets someone search and recall a project's team memory, and `memory:write` lets them save memos to it. The built-in Admin role holds both by default. Grant them to members per project through a custom role, on the Access page or, for organization admins, with the new Platform MCP `configure_memory_access_role` tool.
- e442638: The tool logs timeline tooltip is no longer cut off, and a new maximise button stretches the timeline across the panel with the summary stats in a row above it.
- c8d902f: Admitting a workload now refuses a malformed `wimse://` or `spiffe://` subject: it needs a trust domain and no user information, port, query or fragment, so a rule that could never match is caught when it is saved. Withdrawing an admitted subject now returns `withdrawn_tier`, which says whether the organization or project admission was removed.

## 0.146.0

### Minor Changes

- 3041d9b: The setup wizard has a new Set up Claude Desktop group with two cards.
  
  - **Register Speakeasy's plugins in Claude** walks syncing the plugin marketplace in Claude.ai, marking the observability plugin Required, choosing how MCP plugins install, and allowing Speakeasy in Claude's network egress settings. Claude Desktop runs only plugins registered on the Claude organization, not a copy the device agent installs.
  - **Add Claude organization instructions** gives the organization instruction that moves every conversation in Claude's unified view into Cowork, where the observability plugin captures it, and explains how to check it. It shows only for Claude Team: Enterprise captures Claude sessions through the Compliance API and inference hooks.
  
  Both cards complete on their own once the first Cowork transcript arrives. Set up Anthropic admin controls now covers Claude Code server-managed settings, Cowork native monitoring and the Organization Gateway, and its traffic check points Cowork to Agent Sessions. Setup cards can now name the plans they need, so a card shows only when the organization's recorded stack has one of them. The support matrix gains a Cowork organization instructions method, and the Anthropic Enterprise Rollout preset includes the new group.
- af7b712: Remove the built-in "Speakeasy Approvals" MCP server. Saving an approval policy no longer creates a per-project approvals server or adds it to the Default plugin, and policy responses no longer carry `approvals_server_setup`. Held tool calls now always point agents at the shared `/approvals-mcp` route, which accepts keys. Existing approvals servers answer as not found and drop out of plugins on their next publish. The MCP, plugin, gateway and policy pages no longer have Built-in server handling, and `builtin_backend` is gone from the MCP server API.
- 9f7b0f5: On a server's Team Access tab, each Connect, View, and Manage line offers Clear, which removes that role's or person's own grant or block for the line on this server without writing anything in its place. A line no rule decides reads "Not set".
- 9f7b0f5: On a server's Team Access tab, Clear and Remove also work on a role whose rule covers every server. After a confirmation, the role names this project's other servers individually instead, and other projects keep access to every server.

### Patch Changes

- 954c4a9: Staff can now view and set an MCP server's pinned login scopes from the admin dashboard's MCP server page, and `describe_mcp_server_health` reports them. Customer Identity settings no longer show pinned or requested scopes.
- 28e0be3: An agent's "Acting on behalf of" panel now lists every MCP server it may connect to, whose credential it uses there (named people, or a shared credential that acts for no one) and its calls in the period. A server it can reach but did not call shows 0 calls.
- 813c8c3: `listChallenges` takes `exclude_scopes`, applied before the total and the page. An agent's authorization checks leave out its org:hooks_ingest checks, one per hook event, so the checks that say what the agent may reach are no longer buried. The org Roles & Permissions checks page is unchanged.
- 0c9bab5: An agent's authorization checks now show the MCP servers it was allowed to connect to, its allowed mcp:connect checks, in their own section below failed checks and named by server. Other allowed checks follow.
- e4308ed: Edit permissions on an agent now loads every grant as stored, including grants on a single MCP server or a whole project, and saves only the scopes you changed. A scope the picker cannot show is kept as stored, with a Remove control that removes all its grants, and the dialog lists every grant a save adds or removes before saving.
- 0c9bab5: An agent's authorization checks now list failed checks first, grouped by scope and resource with how often and when last, then allowed checks. Each section says when its own read failed instead of showing it empty.
- b957a17: Every MCP server grant on an agent's Permissions tab now names its project, including grants saved from the permission picker without one, which now read the project from the server.
- 7f085b9: An agent's Permissions tab now lists the MCP servers it may connect to first, in a section of their own with an Edit servers button that opens the agent's MCP server step. The Edit permissions dialog no longer shows or rewrites mcp:connect.
- 01cfdf5: An agent's servers and their sign-in are now changed on a new MCP sign-in tab, second on the agent's page after Overview, instead of by walking the six-step setup wizard again. The tab lists the servers and how Speakeasy signs in to each, and saves each change as it is made, with a toast: adding servers in the Add servers dialog saves on Continue, and removing a server from the list or connecting an account saves at once. How the agent's keys sign in to a server is now asked on the server's row in the sign-in view, not in the server picker: an added server that offers shared credentials lists the connected account beside them, and a server with only one shared credential uses it without asking. A red count on the tab shows how many of the agent's servers need someone to sign in. The Edit button is gone from the agent page and the agents list; the agent is renamed inline from its page title. The expired-connection "Review connections" link, Permissions' "Change servers", and the agent gateway's "reconnect it" message now link to the new tab, old edit links redirect there, and a platform rule on the Agent sign-in tab has a Change link to the setup flow's Agent sign-in step. The Activity tab is renamed Audit trail, and an agent's old Activity links land on it. Command K offers each editable agent's MCP sign-in tab.
- 3e38734: An agent's Overview now sends its usage totals and tool time series once and shares them with its Tool logs, instead of sending the same reads twice with windows milliseconds apart.
- 7416025: The resource picker in an agent's Edit permissions dialog now talks about "this agent" instead of a role, and shows the plugins note only when editing a role.
- 916b5a0: Opening a session from an agent's Overview or Sessions tab now opens it in a drawer over the identity page, so the sidebar, the tab and the agent's session list stay in place. The open session is kept in the URL as `?chatId=`, so it can be linked and back and forward work.
- 9a8bb28: An agent's Credentials tab is now called Agent sign-in, at `/sign-in`, and shows the same sign-in diagram as the creation wizard. Issue a key there now runs the creation wizard's own Agent sign-in, Install and Verify steps for the servers the agent already reaches. It no longer asks you to pick servers, connect accounts, or name the key and set its expiry. Old links to the Credentials, Provisioning and Devices sections of an agent now open Agent sign-in instead of "Identity not found".
- 175f853: Tool usage reads for an agent's identity page now find the agent's traces before grouping them, so they finish inside ClickHouse's time limit on busy projects. Filter options load only the groups the page shows. A totals read that stops partway returns an error instead of zero calls. Tool logs say when totals or the timeline could not load, with a Retry, and the dashboard no longer retries a read the server answered with an error.
- ed1d9db: An agent's Tool calls chart now splits calls by outcome (succeeded, failed, blocked, pending) with a legend and a failed count, in the same success, error and warning colors as the Tool logs status dots. Pending calls share one neutral color in charts and dots.
- d5c83fe: The setup wizard hides cards the organization's recorded stack can't use: a card shows only when one of its methods works with any vendor or belongs to a vendor in the stack, and nothing changes for an organization without a recorded stack. Create marketplace and Distribute MCP servers now apply to every stack, because the device agent installs from the same marketplace. Cursor's team marketplace setup moves out of Set up Anthropic admin controls into its own optional Set up Cursor admin controls card, which applies only to stacks with Cursor, and Cursor traffic from the device agent now confirms on the other-platforms card. Setup copy names the device agent's coverage (Claude Code, Cursor, OpenAI Codex, GitHub Copilot) and the Anthropic, Cursor, and OpenAI integrations.
- e613d5a: The setup wizard no longer has a separate Create marketplace card or a Distribute MCP servers group. Distribute MCP servers is now a single card that publishes the plugin marketplace and lets you choose the servers to distribute, as every card that needs the marketplace already does. Saved onboarding playbooks that listed the group or the old card move to Distribute MCP servers when the server starts, and older setup links to either one open Distribute MCP servers. The Managed MCP Distribution preset lists the card instead of the group.
- 57647ea: Grants on a hosted MCP server now link to the server's /mcp page instead of the old /toolsets/ redirect, on an agent's Permissions tab and in its authorization checks.
- 398084f: An identity's breadcrumb now names its section the way its tab does, for example "Controls & Safety" on an agent and "Accounts & devices" on a person, instead of title-casing the URL segment.
- b99f89f: Returning to the tab no longer clears what you typed into an MCP server's client ID, client secret or shared credential fields. The issuer URL correction form now appears only when OAuth discovery fails.
- f98c2a8: Failed OpenClaw gateway calls no longer stay "Pending" in Tool logs. OpenClaw's Codex harness sends an after-call hook for an MCP tool only when the call succeeds, so a failed call reported its start and nothing else. The OpenClaw observability plugin now reports, at the end of each run, every call still waiting for its result from the run's transcript: a failed call as a failure with its error, a successful one with its output. A call with no result in the transcript is not reported. Reinstall the plugin to get this. In Tool logs, a hook call with no result reads "Pending" for 10 minutes and "Unknown" after that, so calls from older plugins no longer look like they are still running.
- b2ca43a: The agent install step and the agent key install panel now have a folded "Need to update, reinstall or uninstall on OpenClaw?" section. It says that OpenClaw does not update the Speakeasy hooks plugin on its own, that running a new setup command replaces it, and gives the commands that remove the plugin and the `speakeasy` MCP server entry. A key issued from an existing agent's Install step now keeps the agent's hook ingestion grant, so a reinstalled hooks plugin can still send events. The agent install command now enables the OpenClaw plugin explicitly, so a reinstall after an uninstall does not leave it disabled.
- 020b45e: Pages you don't have permission to view now keep the bar at the top of the page, so the project switcher is always there. On organization pages that switcher now opens a list of the projects you can open, as it does inside a project. Members whose access covers only some projects can get from an organization page they can't view into one of their projects. With no projects, the list says to ask an admin to add you to one. Members of several organizations can switch organization from the same menu.
- 13ffe5d: The plugin banner on an MCP server's overview now lists each plugin the server is published to and why it's there. The Default plugin takes every enabled server, and a plugin assigned to a role takes the servers that role can use, including servers added later when the role can use all servers. Role reasons are shown to organization admins.
- 017d978: Assistant runtimes no longer record a security event each time they start or stop. Every sandbox admits and withdraws its own workload identity, so a busy assistant filled the security log with hundreds of entries that no one had to act on. Creating the runtime's shared issuer, and any person withdrawing it, are still recorded as configuration changes. An agent's Credentials page now shows its running sandboxes as one "Assistant runtime" row with a count, instead of a row per sandbox.
- 3601c74: Every checkbox in the resource picker now has its own accessible name, "<name> in <project>", so a screen reader can tell rows apart, including a pinned selected row.
- 9f7b0f5: On a server's Team Access tab, the Admin role row is locked and links to Role Manager, where Admin access is changed.
- e1c9f75: The project dashboard's Sessions tile and Most Agent Sessions by User card now count the sessions shown on the Agent Sessions page. They used to count session ids from telemetry, which includes sessions that were never captured, so the dashboard could show many more sessions than the list it links to. A new `chat.countByUser` endpoint returns per-user session counts with the same filters and visibility rules as `chat.list`.
- 2f2e8c2: Agent sessions of a day or more now show their duration in days and hours, such as "3d 20h", in session lists, the Costs session table, the session CSV and turn cost badges. Shorter durations keep their format.
- f98c2a8: A failed hook tool call now shows as failed in an agent session. Its result row is stored with an `error` finish reason, and a failure that carries no error text still gets a result row. The session drawer shows a red cross, a "Failed" label and the error as the call's output. A call with no result no longer gets a green check: it reads "Pending" for 10 minutes and "Unknown" after that, and a tool group with such a call is not marked complete.
- 12529f4: The Speakeasy logo at the top left of the organization setup screen now links to the organization home page.
- 8d91008: Sign-ups are now attributed to the campaign that brought the visitor. The sign-up page forwards its UTM parameters and analytics session to the login request, and the server attaches them, with the sign-up host, to the first-time sign-up and new organization events.
- f060d28: Tool logs now open every day in the list with its own date header, in local time, so rows from earlier days no longer sit under the first day's date. This applies to project Tool logs and to an identity's Tool logs.

## 0.145.0

### Minor Changes

- ac9c37b: The GitHub Actions setup offers a fourth choice of jobs, **Pull requests**. It writes the exact rule `repo:<owner>/<repo>:pull_request`, which admits pull request jobs that use no environment and refuses branch, tag and environment jobs. The generated workflow runs only on `pull_request` (opened, synchronize, reopened and ready for review) and skips pull requests from forks, which get no GitHub token. The setup warns that anyone who can push a branch can run such a job with the workflow as their branch has it, and that a `pull_request_target` workflow is admitted too, a fork's pull request included. Editing an agent whose rule admits pull requests opens on this choice. GitHub Actions is still offered only where the `workload-platform-github-actions` feature flag is on.
- ec05cce: Guide GitHub User Identity installations through organization-owned OAuth app setup, credential saving, sign-in, and connection testing. Preserve setup progress without storing credentials or connection results.
- d39fe87: Guide Slack User Identity installations through app configuration, credential saving, sign-in, and connection testing. Require fresh authorization after permission changes and keep credentials and connection results out of saved browser progress.
- 8e5727e: Before you delete an MCP server, turn it off, change its sign-in, remove its upstream authorization server, or change or remove one of its addresses, the confirmation now lists who holds an active connection and when each one last used it. Callers whose sign-in is shared with other servers are marked, and you type the server's name to confirm.

### Patch Changes

- e4a0ec9: The Added to Project dialog no longer spills past its edges when a server has a long MCP URL. The URL now shortens to fit, and the guardrail notice and next steps stay inside the dialog.
- 2356df7: An agent's Activity tab now shows when someone grants it their connection or removes it, and says what each permission change touched. Attaching or detaching a connection also records `agent:connection_attach` or `agent:connection_detach` with the agent as subject, next to the existing `remote_session:attach` and `remote_session:detach` entries. A permission change row now reads, for example, "mcp:connect · Acme Ops" instead of only "Added direct policy grant to agent".
- a7fb791: An agent's Permissions tab now says in plain words which upstream credentials each `mcp:auth` grant covers, for example "Every upstream credential in the organization", "Content calendar · Service account", "Personal connections of the person the agent acts for" or "Ada Lovelace's Grain connection". It used to show "All resources" for every grant on all credentials, even when the grant was narrowed to one person's connection or to the agent's own user, and a raw id for a single credential. The `mcp:auth` heading also gets a description.
- 246c1d9: On the agent wizard's MCP sign-in step, a server row that uses another member's connection no longer shows a grey band inset from the row's edges. The band looked like a misplaced hover. The lock on the row's badge still marks the connection as someone else's.
- 5de619b: Device agent crash reports now keep crashes from the daemon and the menu bar app apart when they share a function name, and can carry the device's OS release.
- 032b80f: An agent's Permissions tab now says, on each MCP server under `mcp:connect`, whom the agent acts for there: "On behalf of" with the person's avatar and name, linked to their identity page, when the agent signs in with that person's own connection. Servers with a shared credential show nothing extra. It reads the agent's assigned connections, so it is right before the agent makes its first call.
- 5e62b3a: Device agents can report crashes, recovered panics and update rollbacks to the control plane, including agents on servers and CI that authenticate with an agent key. Only reports shaped like a device agent crash are accepted; they are scrubbed again on arrival, forwarded to monitoring as logs and a crash count, and not stored.
- 1f3f475: Agent identity pages no longer send one MCP server activity request per project. A new `telemetry.getOrgMcpServerActivity` endpoint returns recent activity for every readable project in one request and scans only the recent window. The agents roster also stops loading people-only data it never shows.
- ecd89cd: The card shown after an agent adds a catalog MCP server through Platform MCP now shows the real next step: Add credentials, Connect when only sign-in is left, or no button when nothing required is left. It no longer always says Finish setup. The MCP server readiness bar now treats Included in Plugin as optional and does not count it as a step left.
- c334170: `speakeasy auth` now signs in with a PKCE one-time code instead of receiving an API key on its local callback. The CLI sends a code challenge with the browser login, the dashboard returns only a short-lived code bound to that challenge, and the CLI redeems the code with a verifier that never leaves the process. A key for another organization can no longer be swapped in through the callback, and a process that reads the callback gets nothing usable. The callback URL also carries a single-use state token, so stray or forged callbacks are rejected without ending the real login. `cliAuth.authorize` accepts `key_scope: producer` for this flow; it requires org:admin, the same as creating a producer key in the dashboard, and the key is recorded in the audit log.
- 86cc25f: Chat attachments can no longer run script on the Speakeasy API or dashboard origin. `assets.serveChatAttachment` and `assets.serveChatAttachmentSigned` now send `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox` and `X-Content-Type-Options: nosniff` with every attachment, and a `Content-Disposition` that displays raster images, audio, plain text, CSV, Markdown and JSON inline and downloads everything else, including HTML, SVG, XML and PDF. Fetching an attachment or embedding it as an image or audio source works as before. In chat, opening an HTML, SVG, XML or other active attachment now downloads it instead of opening it in a new tab, and replayed SVG images show the file icon instead of a preview.
- a323b85: Claude Cowork onboarding now has a dedicated step for allowing Speakeasy in Claude's network egress settings, placed before OTEL export, on both the Team/Enterprise and Pro/Max paths. It names the exact Claude settings (Capabilities → Code execution and file creation → Allow network egress → Additional allowed domains), lists every Speakeasy domain to copy, and notes that the hooks binary download also comes from those domains, so nothing else needs allowing. A separate final step covers verifying hook events in a new Cowork session.
- 735fbe3: Organization admins can turn device agent crash reports off for their fleet from the device agent configuration page.
- f013657: For organizations enforcing typed upstream credentials, direct MCP server consent now shows only the server's linked personal connections and previews tools with the selected credential. Changing credentials refreshes the preview, and approval cannot reuse a tool inventory captured with a different credential.
- c815d93: Members with agent:write on an agent can now list and open that agent's sessions read only, and the dashboard shows them its Sessions panel.
- 49bce6f: Sessions and summaries from agents that report tokens but no cost, such as OpenClaw and Codex, now show an unknown cost with the reason instead of $0.
- 6e241c3: The agent page now shows whom the agent acts for on each MCP server instead of "Authorized by", and tool calls made with an agent API key no longer record the key's issuer as the person the agent acted for.
- d2d08a3: The docked Project Assistant now stays at the bottom of the page on short or loading pages, instead of appearing near the top.
- 95bf80c: On organizations with upstream auth enforcement, the Enterprise Managed Authorization section of an MCP server's settings now offers the sign-in registrations behind the server's credentials, instead of saying no client is linked.
- 2c58e45: The message a session transcript is opened on (from a risk finding or a provenance citation) is now visibly highlighted in light mode.
- df33431: The Platform MCP card's setup link now names the open step. On the MCP server's settings page, a banner at the top of the Identity section says what is left: add an API key, set up the OAuth client your team signs in with, or sign in. For an API key, the Custom Headers list opens on its own. When the step is done, the banner says the server is ready to use. The banner and the sidebar readiness bar now use the same check.
- 6039087: Add a setting on provider clients that sends the connecting MCP client's name to the authorization server, so it can label each connection.
- e0da93f: Gateway instructions now open with one line naming the servers the caller can use, so agents that load tools on demand, such as Codex, know what the gateway reaches before they search. The line stays within 250 characters and ends with a count when servers do not fit. Gateways with their own instructions keep them as written, and the gateway settings page now says so.
- 2c9cfe8: When a gateway server gets a sign-in after a person approved it as needing none, calling that server now says what to do: reconnect the gateway in their AI app, or ask an administrator if reconnecting can't fix it. The session keeps working for the gateway's other servers, and token refresh is unchanged. In Code Mode, `tools.connect` now returns that message when reconnecting can't fix it, instead of a sign-in link. Gateway messages now say "Reconnect this gateway in your AI app" wherever that's the fix.
- c551914: In Tool Logs, the gateway name on a call that reached an agent gateway or the organization gateway now opens that gateway's page. It used to open the stored gateway page, which has nothing for these gateways and failed to load. An agent gateway opens the agent's Permissions tab and the organization gateway opens its own page, the same places the "dispatched through gateway" icon already opens. Tool usage traces now report the kind, project and agent of the gateway a call reached.
- b182e4b: The GitHub Actions setup's workflow now uses the device agent action's `v0.1` tag, which moves to each 0.1.x release, instead of a pre-release commit, so a job picks up new releases of the action without its workflow being edited. The setup notes that a team that requires commit pins can pin a release commit instead. The workflow still sets no speakeasyd `version`, so the action installs the latest stable speakeasyd.
- b1002a8: An identity's Tool logs now include local tool calls by default, so agents that only run through hooks no longer show an empty panel. An agent's overview has a "Show local tools" switch that applies to its Tool calls card and its Tool logs together.
- 9a8baff: The Inspect tab now lists every tool an MCP server offers and shows which ones your access doesn't include under "Not available". Viewing the tab or syncing no longer records or removes tools based on one person's access. Sync is offered only to people who can edit the server, once its tools have been saved, and the connect prompt now explains that you sign in with your own account.
- b8439d9: The agent setup and edit flows no longer say a connected agent "needs a key". When the agent already has a key, the install step says when that key was last used and offers to issue another key for a new runtime.
- 282c878: Project pages keep what you are doing when the Project Assistant finishes connecting or when you start a new conversation with it. Open dialogs stay open and typed values stay in place, where they used to reset without warning. Text typed into the assistant box while it connects now moves into the composer instead of disappearing.
- ba2707f: Use live theme-aware catalog logos across dashboard surfaces while preserving custom server logos and legacy icon fallbacks.
- f43e71e: Update npm dependencies to address high-severity Dependabot security alerts. `@speakeasy-api/functions` and `@gram-ai/functions` now require `@modelcontextprotocol/sdk` 1.32.0 or later as a peer dependency.
- 1e11a63: Temporary outages no longer read as sign-in failures: affected routes answer with a retryable 503, and sign-in, connect and gateway pages say the problem should clear.
- 6a49697: Speed up the project home page by cutting the requests it makes.
  
  - `telemetry.getProjectOverview` takes a new `include_usage` flag. It returns the per-user and per-agent usage breakdowns in the same response. When the project has no agent usage, it returns `mcp_usage` instead: the number of external end users, the top end users by tool calls, the most used tools, and the tools with the highest failure rate. The dashboard no longer chains `telemetry.query` and `telemetry.searchUsers` calls after the overview.
  - `telemetry.getProjectOverview` no longer returns fields the dashboard never read: `comparison`, `metrics_mode`, and the summary's `resolved_chats`, `failed_chats`, `active_users_count`, `top_users` and `llm_client_breakdown`. The server no longer runs the queries behind them.
  - `chat.list` takes a new `pinned_first` flag. The home page's recent chats now load with one call instead of two.
  - The dashboard asks the server to create the project assistant at most once per page load, instead of once per component that needs it.
- 4ed5001: Speakeasy now asks for a review before sensitive access is granted and records it when it is. In the role editor, a save that adds a permission, or adds members or agents to a role that already grants a sensitive one, opens a review step that lists what is added and what the new holders gain, and waits for a confirmation when any of it exposes other members' activity or allows destructive changes. Manage Roles and Grant Access preview what a role adds to what the member already holds, counting a permission held on one project that the role gives everywhere, and wait for the same confirmation. The `access_role:create`, `access_role:update` and `access_member:update_role` audit rows carry `sensitive_scopes_added` in their metadata, naming the sensitive permissions the change gave that were not held before or were held only on some resources; a change that adds nothing sensitive writes no metadata.
- d616859: Saving an MCP server's User Identity no longer removes the sign-in client other servers on the same issuer use. A client for a new provider is added alongside the others, a provider that already has a client reuses it, and a server's callers only need that server's own clients. Turning off User Identity on a server now only removes that server's own clients. Replacing a client other servers use is an explicit choice that lists them, and they move to the new client together.
- effcbb3: With upstream auth enforced, two remote MCP servers that share one organization-wide sign-in no longer show each other's upstream. The agent wizard's connection check, the connection it assigns when you create or save an agent, its Connect and Reauthenticate links, and the server's Enterprise Managed Authorization section now read each server's own credentials. Without enforcement they still read the sign-in's registrations, which route the call.
- c4168eb: When adding a credential to an MCP server, the sign-in list shows only sign-ins for that server's authorization server, each with its name, logo and URL. A "Show all" link brings back the rest.
- 346ecdc: Tool logs name every gateway a call went through, including gateways in other projects, agent gateways and the organization gateway. The gateway icon on a tool call now opens that gateway's page, where you can see the MCP servers behind it.
- 73925f6: Search boxes on list pages no longer drop characters when you type quickly.
- d616859: Turning off User Identity on an MCP server now takes effect in every case, including when a gateway shares its issuer or no server has claimed its sign-in client. Settings now show the sign-in clients a server's callers actually need, so the page no longer reads No Identity while requests still ask callers to sign in, and saving reports an error rather than success when nothing was removed.
- 8ba97be: While the dashboard starts or a page loads, an animated Speakeasy logo now fills the page. Before, the page showed a spinner, "Loading…" text, or nothing. Cards, tables, tabs, sheets and dialogs now show placeholder shapes of their content while it loads, so the layout no longer jumps when data arrives. Buttons and small fields use one spinner style everywhere.
- 802711d: Setting up an agent that runs on a platform now uses the MCP authentication provider its servers share. The token endpoint and audience come from that provider, where the wizard used to preselect the organization's first shared provider whatever the servers used, and the servers then refused the token. When a server uses its own per-server provider, or the agent's servers are split across providers, the Credential step names each one with a link to its authentication settings and won't continue until they share one, so no agent is created with a token its servers refuse. GitHub Actions jobs are unaffected: the device agent gets their tokens from each server.

## 0.144.0

### Minor Changes

- 9701990: The agent install command now sets up OpenClaw: the agent gateway, the observability plugin with the agent's key, and conversation access. An agent's key now outranks cached sign-ins.
- 3c2e97d: When creating an agent key, a server that offers several shared upstream credentials asks which one the key uses there, and the key cannot be issued until one is chosen. Where typed upstream authentication is enforced, the key is served on that server, directly or through the agent's gateway, with the chosen credential, checked again on every request; servers it has no choice for keep working as before. A rotated key keeps its choices. Service accounts now serve an agent the same way they serve a person.
- d25de0e: MCP server settings let administrators add upstream credentials: reuse one another server already offers, or create a service account, a static credential, a caller-supplied header or each person's own account. A credential's sheet edits and rotates its headers, and warns before a change that applies on other servers. The static Authorization identity choice is now called a shared credential, with "Static credential" and "Service account" as its formats. Agent pages list the credentials an agent may not use: agent managers block a kind of credential or one credential, and anyone can block the agent from their own connections.
- 5fcad8a: Apps and workloads that sign in without a browser can now get sessions on MCP servers that offer several upstream credentials. A token request can name the credential for each server with `upstream_auth_client=<server id>:<credential id>` (or `:none`). Without one, the session uses the credential an admin chose for that app in the server's **Upstream credentials** settings, or the only credential the caller can use. When several credentials qualify and none was chosen, the request fails with `selection_required`; when the credential still needs setup, with `setup_required`. Applies to organizations where typed upstream credentials are enforced.
- 9146e3f: Assistants now show and let you choose which upstream credential they use on each MCP server they reach, under each trigger, separately for turns that act for a person and turns that act for nobody. Open an assistant, then **Identity** → **Upstream credentials**. Servers that offer several credentials say so until one is chosen. Turns already running keep the credential they started with. Turns that act for nobody can use shared credentials only. Each change is recorded in the audit log.
- eb80e1b: The gateway Skills tab lists the skills the gateway inherits from its member servers, with the servers each one comes from.
- 92d0ccf: Security activity such as an agent's runtime admitting its own workload identity is now recorded in its own log, separate from configuration changes. The audit log shows configuration changes by default and switches to security activity, where consecutive entries from the same agent are grouped by day. `auditlogs.list` and `auditlogs.listFacets` accept a `category` to choose the log, entries and webhook payloads carry it, and Kit runtime workload entries are attributed to the assistant's agent.
- 458d3d7: The managed devices table on an MDM integration page now says whether each device with an active agent enforces its policy: enforcing, behind, not reporting, or paused by a blocked agent version. The coverage tiles break active devices down the same way. Clicking a device opens a panel with each tool's enforcement state and what is holding it back, the agent's versions, and a prominent notice when enforcement is paused. The identity page flags a device that is behind or paused.
- e6da68f: GitHub Actions is now a workload platform with a guided setup, listed under **Coming soon** until a stable speakeasyd release supports it. Once it is offered, an agent's credential can be **GitHub Actions**: you name one repository on github.com, and its jobs sign in as the agent with their own GitHub token, through the Speakeasy device agent action. You choose which jobs: the whole repository (every branch, tag, environment and pull request job), one branch, or one environment, whose protection rules GitHub applies before the job starts. The setup trusts GitHub for the whole organization and gives the agent `org:device_agent_sync` and `org:hooks_ingest` for the current project, so the job can fetch the agent's plugins, call its MCP servers and send hook events as that one agent. It warns who can run such a job, lists the plugins the job will receive, and prints the workflow with your organization ID and project filled in, running only where the rule admits its jobs. Repositories that use GitHub's immutable subjects are supported by adding `@ID` to the owner and repository names.
  
  The platform catalog can describe alternative access rules beside a platform's default; GitHub Actions is the first to use them. A catalog platform that is listed but not offered yet is named under Coming soon rather than shown as an unavailable setup, and an agent whose rule uses such a platform's issuer is edited as a custom issuer.
  
  Catalog platform setups no longer treat a project's own issuer for the same URL as the organization trusting the platform, and they warn about every project whose own issuer would take precedence over the organization-wide rule for that project's MCP servers, naming each one and any project they could not check.
  
  The workflow step offers Claude Code and Codex as tabs, each with its product logo, in the same tabbed panel as the agent's Connect step. It generates the selected tool's install steps, official GitHub Action, and API-key secret instructions. Both connect to Speakeasy before running the agent; Codex shares the configuration directory populated by the device agent.
  
  The generated workflow pins every action it uses to a commit, and the Claude Code and Codex CLIs to a version. The device agent action installs the latest stable speakeasyd, and its `version` input pins one. The plugins step says which servers a job skips: gateways, which do not accept agents yet, and servers with no Speakeasy authorization server, which a job cannot get a token for. A deployment that does not serve Speakeasy over https cannot set GitHub Actions up, because the action refuses a plain-http control plane. Command K offers "Set up" for each platform with a guided setup, to people who can manage workload identities.
- 5f7cb16: The Add server dialog can set up a Service Account OAuth client (Client Secret or Signing Key) and connects it once the server is created. The Guardrails step has a Skip button, and the final step shows the new server as a card linking to its page. A person's Usage tab and an agent's Overview now end with that identity's tool logs, and the full Findings list now sits at the bottom of the Security tab.

### Patch Changes

- 2a44137: The agent wizard now checks whether you may give the agent `mcp:auth` as soon as you choose a server, on create and on edit. Where the organization enforces upstream sign-in, a refusal stops the wizard on the server step and says who lacks the permission, instead of failing when the agent is saved. Elsewhere the agent is created without the grant, since sign-in does not need it yet.
- ddd2910: An agent's connections table fits its panel and says who authorized each session, including who issued each key. Sessions no person approved show "No one" with a note on how they sign in.
- 846cd7e: An agent's permission editor now offers `org:device_agent_sync` and `org:hooks_ingest` under Platform access, so an agent running the device agent can be given what it needs to enroll devices, fetch its plugins and send hook events without going through Access. Both apply to the whole organization. A stored `org:hooks_ingest` grant limited to particular projects is kept exactly as it is and cannot be edited here.
- 04eded6: Editing an agent's MCP Authentication step now looks and works like creating one, and saving assigns your connection the same way.
- b8bd297: Agents running on an API key no longer stay stuck on their old gateway after an edit: servers added in Edit now reach the keys they run with, as they already did for workload identity agents. The new `keys.extendAgentKeys` endpoint adds `mcp:connect` grants to the caller's own live keys for an agent. Each key's new policy is checked like issuance, against the agent's, its owner's and the caller's permissions, and the change is recorded in the audit log.
- 482a5d0: Saving an edited agent returns to that agent's page instead of the list of all agents.
- e73b34e: A new agent identity can now send hook events from the observability plugin. When its creator holds `org:hooks_ingest`, the agent is created with that grant limited to its project, and its first key requests it. The agent install script no longer says `project:read` is needed to send hooks.
- 6f848f3: An agent's one-line setup command can now be run more than once until its code expires, 15 minutes after it was generated. Before, the first fetch spent the code, so reading the script first or retrying a failed install needed a new command. The setup wizard and the agent key page now say the code expires in 15 minutes instead of calling it single-use.
- c8e6946: Issuing an agent key now asks which shared credential it uses on a server whose only way in is a single shared credential, instead of issuing a key that server never authenticates. A server that also offers accounts keeps using the agent's connected account unless a shared credential is picked.
- d9b16fc: An agent's MCP connections now show every way it signs in, not only MCP sign-ins that chose the agent. A used API key shows with when it was last used, and a workload that signs in as the agent through federation shows with its subject. `agents.listSessions` now also returns sessions of workloads assigned to the agent, marked with `subject_kind` and `workload_subject`. Key and workload rows link to the agent's credentials, where they are managed.
- 2b0bb45: The agent wizard now checks that a name is free on its first step, case aside, and holds Continue with a warning when another agent already has it. Before, a taken name was only refused on Create agent.
- 769fae7: An agent's recent changes read in words, with the audit code behind each one on hover.
- f8b9758: The server info popover in the agent wizard now says how each server signs in: each way it offers (a shared credential, each person's own sign-in, and so on), no sign-in needed, hosted by Speakeasy, or not set up.
- 5a6e54c: The new agent wizard's summary now says what the agent can do ("Call its servers") instead of listing raw grants, and shows the exact scopes on hover or focus. The setup command step now names OpenClaw among the runtimes it supports.
- 407c9bf: An agent's tool calls through its gateway now show how Speakeasy signed in to the upstream server: "your connection", a teammate's connection, or a shared credential. A call served by a shared credential no longer reads as made on behalf of whoever issued the agent's key. Calls recorded earlier keep their previous wording.
- aa489ce: The agent setup verify step shows its green checks and hides the troubleshooting tips once the agent connects.
- 2cf2243: Ticking a remote server in the agent wizard no longer grows its row when the server has no credential to choose.
- 94c9b65: When you set up an agent, a remote MCP server that signs in upstream with a shared credential now shows "Shared credential" and can be selected right away. Before, it could show "Requires connection" and keep Continue locked, because sign-ins that belong to other servers were counted against it.
- b5a4bb5: The agent wizard's MCP Authentication and Credential steps are now MCP sign-in and Agent sign-in. Each shows a path from the agent through Speakeasy to the MCP servers with its own hop lit, so it is clear that the agent's key only gets it into Speakeasy, and the MCP sign-in badges are blue to match.
- f137e9a: An identity provider trusted only for inbound ID-JAGs no longer shows as a server's sign-in or as an enterprise-managed authorization provider a service can accept. Only a sign-in that is federated through the provider counts.
- 726b374: The playground and other Elements chats can now load skills from the MCP server they're connected to. When the server serves skills over the MCP Skills extension, the chat gets a `load_skill` tool that lists the skills by name and description and reads a skill's SKILL.md when the model needs it.
- ccbe9b3: An agent key issued with "All servers" now reaches MCP servers added after the key was issued, instead of only the servers that existed at the time. The key stores the project wildcard together with any server its owner is blocked from, and that server stays hidden. Delegable grant discovery accepts `carry_exclusions` to return those exclusions beside the wildcard.
- 946cb6a: Polishes the MCP assignments page and the agent identity pages. Project names on the assignments page carry the project's colored initial. The "+N more" server badge is now round. Check user access rows are more compact. On identity detail pages, rename is a pencil beside the agent's name, Edit sits top right, and the time range picker moved into the sections it scopes. In the new agent flow, MCP rows show the URL beside the name, the list scrolls inside a capped height, the first authentication row starts expanded, and the step names are title case. The agent sessions list is less crowded: the chat ID and its copy button moved to the top of the session drawer, message count sits beside the duration under the start time, and risk and subagent markers go under a one-line title.
- 0787f09: Whether an MCP server's upstream needs sign-in now follows from its credentials: it does while at least one credential is turned on, and it does not once every credential is turned off or removed. The server's upstream credentials settings show this status instead of a "Needs credentials / Needs none" choice, and they flag setup as incomplete when the upstream asks for sign-in but no credential is turned on. Credentials can always be added. The `setMcpServerUpstreamAuthRequirement` endpoint is deprecated and no longer changes anything.
- accef8a: Each plugin now has a "Sync changes automatically" switch, on by default, in the Create Plugin dialog and in the plugin's Settings tab. While it is off, changes to that plugin wait: the marketplace keeps the version last published until someone clicks Sync changes, which publishes them along with everything else. Other plugins keep syncing automatically. A plugin created with the switch off stays out of the marketplace until its first Sync changes. Auto sync can only be turned off once the plugin's changes have been synced, and the plugin's slug can't change while it is off. Turning it back on publishes the waiting changes. The marketplace card names the plugins whose auto sync is off, and edit messages say whether a change syncs on its own. "Needs syncing" is now per plugin: a change waiting on a plugin whose auto sync is off marks only that plugin, and the marketplace card no longer says such changes sync automatically.
  
  Plugin assignment changes that add or remove servers delivered through a role now republish the marketplace automatically, like every other plugin change.
  
  The Platform MCP reports each plugin's auto sync and whether its changes are waiting for a manual sync, can create a plugin with auto sync off, and can turn auto sync on or off with the same safeguards as the dashboard. Republishing from the Platform MCP is now the same as Sync changes: it also publishes the changes waiting on plugins whose auto sync is off.
- b2e8d3f: Device agents can report their applied state with `agent.reportState`: the policy etag they enforce, each tool's enforcement outcome, their versions, and their update posture. Speakeasy stores the latest report per user per machine, and records the etag it serves each user so a device's attested state can be checked against it.
- 8099a7b: Device coverage now says whether each active device enforces the policy Speakeasy served it. Every `agent_active` device carries a `policy_state` of `attested`, `outdated`, `unreported` or `halted`, the coverage counts break `agent_active` down by those states, and `listManagedDevices` can filter by them and returns the device's last reported agent state. A fresh state report now also counts as agent liveness, so a device whose build was blocked from polling still shows as active and halted.
- 5f42247: Start pay as you go from an embedded Stripe Checkout form on the current page. The checkout endpoint returns the client secret and publishable key that form mounts.
- 76dce10: The MCP gateway now explains that a member's "unknown" status means not checked rather than broken, and points agents to `connection_status` to check sign-in.
- 371d934: Losing access to an agent now removes only that agent from recently visited pages. Previously it also removed recent visits to every other identity in the project.
- d5982e2: MCP server settings show one upstream identity surface. Organizations with upstream auth enforcement see the credential list under Identity, and the legacy Identity panel is hidden. Other organizations see only the legacy Identity panel. Product features report `upstream_auth_enforced`.
- 0068ce1: The log detail drawer reads numeric HTTP status codes, so a completed skill read over MCP shows as a success instead of Pending.
- a4ab463: Agent sessions now show the request a person typed in OpenClaw instead of the context OpenClaw wraps around it. The requester profile and the replayed earlier conversation move into a collapsed "OpenClaw context" section on the message. Searching a conversation still matches the full stored text.
- 0dce9e7: The manual OpenClaw setup is now one `openclaw mcp add` command that keeps the key out of the command line.
- 3a391f0: An organization admin can now link or remove an organization-owned Remote Identity Provider client on an MCP server whose user session issuer is organization-level, from the server's own User Identity settings. Before, Save always failed there and pointed to organization settings that could not make the change either. People without organization admin still get the refusal, now as a permission error. After such a change, MCP servers in every project sharing the user session issuer pick up the new provider, not just servers in the project where it was saved.
- 2058bcf: Turning on the Organization Gateway now asks for one confirmation that recommends reviewing MCP assignments, instead of requiring the full assignment review to load first. Organization admins can now always read a server's access rules, so the assignment review no longer fails for admins who are blocked from a server. The gateway page's endpoint box now follows dark mode.
- d9269a1: The endpoint box on the Organization Gateway page now follows the dashboard theme. In dark mode it was always white, which hid the Enabled or Disabled label next to the gateway switch.
- f58559a: The Organization Gateway page has a new **Activity** tab. It shows calls dispatched through the gateway across every project in the organization: call and error totals, calls over time, the discovery steps agents took, and calls by server. It is also listed in Command K as **Organization Gateway Activity**, and Platform MCP can read the same summary with `get_organization_gateway_activity`.
- 7067d35: The role editor now follows the role as it is stored for anything you have not changed, so a permission or upstream credential rule the role gained while the editor was open shows up instead of appearing switched off, and saving an unrelated change no longer takes it away.
- 1b32565: Add a skill links management API: `skills.link`, `skills.unlink` and `skills.listLinks` choose which skills an MCP server, a gateway or the organization gateway serves over MCP. Linking is idempotent per skill and target, a repeat only changes the version pin, unlinking a link that is already gone is a no-op, and each change is audit-logged. Writes need skill read plus MCP write on the server (project-level MCP write for gateways, project write for the organization gateway), listing only shows links to servers the caller can read, and all three methods are refused unless serving skills over MCP is switched on for the organization. The Platform MCP gains `link_skill_to_mcp` and `unlink_skill_from_mcp`, and `list_skill_distributions` now reports the MCP surfaces that serve each skill under `served_by`. The dashboard audit log describes the new link, link update and unlink events.
- d4579bb: Behind the `skills-over-mcp` flag, MCP server and gateway pages gain a Skills tab that lists the skills linked to them, with when each was last loaded over MCP, and lets writers add project skills or stop serving one. The skill page gains a "Served over MCP" section listing the servers and gateways that serve the skill, with its served digest and an action to add it to the organization gateway.
- ec209f6: Behind the `skills-over-mcp` flag, Logs marks each skill load as loaded over MCP or reported by a hook and gains a "Loaded via" filter, and MCP & Tools adds a Skill loads card and splits the most used skills bars by MCP and hooks.
- ba9bf65: Behind the `skills-over-mcp` flag, remote MCP server pages gain a Skills tab that lists the skills linked to the server, with the same add and remove controls as hosted servers, and a note that the remote server's own skills pass through while linked skills reach agents through gateways that include the server.
- d778c7f: Changing upstream identity through the older organization-level provider pages now keeps a server's upstream credentials in step: removing a client from a server, removing a client from the organization, and deleting a platform client all retire the credentials those servers offered through it, in the same save. Servers created by the external-MCP migration or by Platform MCP catalog registration also record the credentials they were configured with straight away, rather than showing none until a later pass. Organizations that configure upstream identity under Identity are sent there from the provider page instead of being offered the older per-server control.
- bc8b758: Editing an agent's platform sign-in now saves a changed workload, such as a new namespace or service account for a GKE cluster. The setup step shows Save changes, which adds the new access rule for the agent and then removes the old one. Previously the fields could be edited and the setup instructions showed the new values, but nothing was saved, so the platform's tokens were still refused.

## 0.143.0

### Minor Changes

- b253145: When choosing how a new agent signs in, an API key stays the default, and the platforms Speakeasy already trusts, such as Claude Tag, now appear beside it as presets that need no key. A custom OIDC issuer moved under an Advanced section on the same step.
- 1085b08: Agent identities can use personal OAuth connections assigned by their owner or another authorized editor. Editors can attach only their own connections, remove another member's assignment, and explicitly replace it with their own. MCP client authorization alone does not grant permission to change connections.
  
  Servers appear in one list ordered by recent tool activity, with shared access labeled separately. Assigned connections show whose account is used. All servers preserves valid assignments and names servers without an available connection. Expired assignments are flagged in the agents list and overview and can be refreshed by their account holder. Agent gateways resolve each server's assigned connection when executing tools.
- 0620b1a: MCP server settings now list the upstream credentials Speakeasy uses to reach the upstream: which kind each is, whether it is on, and which other servers share it. Admins can say whether the upstream needs credentials at all, turn a credential on or off, remove it from one server, and choose who can use it with Can use and Blocked rules that apply wherever the credential is used. Roles can allow or block each kind of upstream credential, and API keys show and edit the servers and credentials they may use.
- 276e173: GKE is now a workload identity option when creating an agent. The setup trusts one cluster by its project, location and name, admits one namespace and service account on it, and gives the pod manifest and token exchange the workload needs, with no secret stored in the cluster.
- 10daa1a: Remote session clients on an organization's authorization server can be duplicated from the Clients list or the client's detail page. The copy keeps the original's settings and, by default, its client ID and secret, or registers a new client with the authorization server when it supports dynamic registration. A client metadata document client gets its own document. The copy opens for editing right away, and MCP servers keep using the original.
- a22772c: Administrators can now correct a remote session client's client ID in place instead of deleting and recreating the client. A corrected ID revokes the sessions obtained through the old one, so users reconnect once. Clients can also be given a display name; a client without one is shown by its client ID.
- b3e6186: A project's first enabled approval policy now gives it an approvals server, the MCP server agents call `request_approval` on. Speakeasy creates it at `<org>-<project>-approvals`, adds it to the Default plugin as `speakeasy-approvals` and republishes the plugin, so agents that use the Default plugin can request approval without extra setup. The server has its own sign-in issuer: developers in Claude Code or Codex sign in with their Speakeasy account and request approval as themselves, while agents with a key keep using the key. A held call names this server's URL. The policy editor says where the server went, the server shows as Built-in on the MCP and plugin pages, and policies and gateways cannot include it, because the gateway serves it before any policy runs.
- 4cd0996: Discover advertised OAuth registration and Client ID Metadata Document support during staff catalogue review. Preserve bounded public capability evidence in approved promotions and setup-guide requests, and distinguish unknown authentication evidence from manual setup in catalogue APIs.
  
  Catalog setup badges and filters distinguish automatic, manual, and unknown setup. CIMD-capable entries use the existing automatic OAuth installation flow.
- e94ce5d: Add Code Mode discovery for MCP gateways. A single execute tool runs ephemeral Python with tool search, schema descriptions and live authorized calls to hosted, remote and tunneled tools. All tools (frozen) and Specific tools reuse the catalogue fixed at consent from a fast cache; All tools (live) refreshes only approved members. Adding a member requires new consent. Settings, consent and Inspect support connection overrides, execution results and nested-call outcomes.
  
  Organization gateway connections can choose Code Mode on the consent page too, searching and calling approved tools across projects the person can reach.
  
  Code Mode is off by default and rolled out per organization: Speakeasy staff enable it from the admin dashboard's organization Features page. New selections also require a configured code runtime.
  
  Assistant runtime discovery skips terminating sandbox pods when selecting a running pod.
- 85067d5: Choose All tools (live), All tools (frozen), or Specific tools when approving a gateway connection. Frozen and Specific tools stay fixed at consent and are served from a fast cache, so tool access is much faster; live discovery refreshes tools from the approved member servers. Adding a member or connecting a previously unavailable server requires new consent. Calls execute live and re-check access.
  
  The organization gateway offers the same tool picker, across every project the person can reach.
- 4be3c1a: MCP gateways are available to every organization: the MCP page lists them and Add a server offers New gateway, without the `gram-gateway-endpoints` rollout flag.
  
  Command K lists gateways by name and opens their overview.
- 34b8d5b: Hosted MCP servers are managed on the MCP server page: Tools, Resources and Prompts tabs, per-tool Team Access, and hosted Settings sections (tool selection mode, environment variables, server instructions, export). Old toolset page links redirect to the matching tab of the hosting server's page. MCP server reads name a toolset's hosting server in the toolset summary.
- 640af79: Explore has a `risk_findings` dataset, so widgets and dashboards can count what the risk policies caught: by category, rule, detector, severity, policy, agent, team and person. It answers counts only, never individual findings, and leaves out the matched values and the chats they came from. Like the rest of the risk surfaces it is for organization administrators: describe lists it to them alone, queries, value lists and widget saves refuse anyone else, and a shared widget over it tells other viewers it is for org admins instead of reading as broken. A Speakeasy-built "Security & risk" dashboard shows findings, high and critical findings, people affected, findings over time by category, top rules, and findings by agent, person and policy. The Platform MCP analytics tools follow the same rules.
- a58d9a3: Explore signal activity over minutes through calendar months, break it down by captured attributes, inspect measured definitions, and export the measurement context. Demo data includes linked conversations, intraday patterns, missing labels, and separate manual runs.
- 68a05bc: Find signal patterns across conversations with exact session breadth, top-session concentration, separate message/session co-occurrence denominators, and qualified previous-window comparisons. Dashboard and Platform MCP share the same measurements and permission-checked supporting references.
- 1e93dfa: Send tool approval requests to approvers as Slack DMs. Each approver on the policy, with roles expanded to people, gets a message from the Speakeasy app with the tool, the agent's reason, each redacted argument as its own field and Approve once and Deny buttons. A click goes through the same approver check as the dashboard, and every DM shows the outcome once the request is decided or expires. New Slack installs ask for `chat:write`; workspaces installed before it report it under `missing_scopes`, and the Slack workspaces page asks admins to reinstall. Approvers can always decide in Speakeasy. `mise run zero:slack` connects a Slack test app to the local organization. Behind the `risk-tool-approvals` flag.
- 1570489: Add tool approvals to Guardrails: a "Require approval for tool calls" use case with its own Tools, Who and Review steps (approvers are specific people or roles), a Require approval badge with the approver count in the policy list, and a Tool approvals tab where approvers see held calls with each argument on its own row and the agent's reason, and approve once or deny. The demo org seeds an approval policy with pending, used, denied and expired requests. Behind the `risk-tool-approvals` flag.
- 5191698: Tool logs now show who an agent acted for. An agent call made on a person's behalf reads "agent ↳ on behalf of <person>", and filtering by that person includes the agent calls made for them. The new `agent_ids` filter narrows those to one agent. Calls recorded before this change show the agent alone.

### Patch Changes

- 1f3a9b8: When a CLI or hooks sign-in link names an organization the user belongs to but is not currently using, the dashboard now switches to that organization and finishes the sign-in. The error page only appears when the account is not a member of that organization.
- 4ac5c1a: "All servers" in the new agent identity flow, and when editing an agent's servers, no longer ends in "requested agent access exceeds your permissions". The option is offered only when you, and the agent's owner, can reach every server in the agent's project. Otherwise it stays off and says why, and you choose the servers one by one. A server you can see but cannot connect to is marked the same way, and "Select shown" leaves it out. The new `agents.checkPolicyGrants` endpoint answers whether policy grants could be written, using the same rule as `agents.create` and `agents.createPolicyGrant`, and writes nothing.
- 08b63be: An agent's owner can now see the sessions their agent produced. Without `chat:read`, Agent Sessions lists your own sessions plus those of agents you own, and you can open them, but deleting one still needs `chat:write`. `chat.list` accepts an `agent_id` filter. The agent page's Overview and Sessions tabs list the agent's recent sessions and link to Agent Sessions filtered to that agent. The list of clients signed in as the agent is now labelled MCP connections.
- 726bab9: The Agent Sessions detail panel now names the agent that ran a session sent with an agent API key, in its header and in Session details, the same way the session list does. It names a person as "on behalf of" only when the session reports one, and user messages in a session with no person read "User" instead of "anonymous".
- 0908c44: Organizations can now be granted the default auth permissions the mandatory auth client check needs: everyone's and each agent's use of their own personal connections, shared clients for whoever can connect to a server using them, and a policy for each legacy API key that has none. An offline backfill grants them for every organization and records each grant it writes, so a rerun never restores one an admin removed; the upstream OAuth migration grants them for the clients it records, and new organizations start with the personal default. Role permission counts no longer include these provisioned permissions.
- 555b83e: Organization admins can decide who may use each auth client: Use grants permission to use the client and Blocked takes it away, on every server that offers the client. Rules on personal clients never let anyone use another person's connection. Admins can also replace an existing API key's own policy with `keys.updatePolicy`, and a key's policy can only name auth clients and projects in its own organization. Both changes are recorded in the audit log.
- 6b409a8: Organization admins can list the auth clients Speakeasy uses to reach upstream MCP servers, see which servers offer each one, rename, enable or disable a client, and stop a server offering it. Each server now states whether its upstream needs authentication, so a server that needs it but offers no enabled client reads as incomplete setup rather than as needing none. Stored header values are never returned, and every change is recorded in the audit log.
- c1a55fb: People can block one agent from their own upstream connection without managing the agent, and agent managers can add auth client restrictions to an agent's policy. Only the person who set a connection block can remove it.
- c1a55fb: Auth client grants can name an upstream OAuth client with `upstream_client`, so one restriction covers a person's connection across every auth client that shares it.
- a85e73d: The Playground and the MCP tool listing now connect to MCP servers that reject the `2026-07-28` protocol version. When a server answers protocol discovery with an unsupported protocol version error, the dashboard retries with the `initialize` handshake on an older version instead of failing to list tools. Servers that accept `2026-07-28` keep using it.
- cbea82c: Hosted MCP server settings list every address and offer to add or remove them, including another Speakeasy-hosted address. Removing the last address of an enabled hosted server asks you to disable it first.
- 593b110: Hosted MCP server settings now save the slug, custom domain, network access and the linked sign-in issuer through the MCP server and endpoint APIs instead of the deprecated toolset hosting endpoints, and slug checks use the endpoint slug availability check. Toolsets without a hosted MCP server still link their issuer through the toolset. After a save that changes the server's slug, the page now moves to the new address instead of showing "not found".
- cbea82c: The MCP address availability check takes an optional `mcp_server_id`, so a server adding its own older address in Settings no longer sees it as already taken.
- cbea82c: Hosted MCP server settings show the older Speakeasy-hosted address a custom-domain address still serves, instead of saying there is no hosted address.
- 177fcd9: Observability filters select hosted MCP servers by server id. Links that still carry a toolset slug keep working. The MCP server overview now lists top users for every hosted server.
- ceb2d8f: Plugin servers are always backed by an MCP server or a gateway now, so the `unresolved` plugin server backend is gone from `get_plugin` and the plugin page shows gateway members as "Gateway" instead of "Toolset missing".
- 0bc2702: Show actionable error pages for expired sign-in and setup callbacks. Link setup failures directly back to organization setup, dashboard connection failures back to the dashboard, and assistant failures back to the conversation or assistant. Return canceled sign-ins to consent or login, and explain how to restart failed assistant connections.
- dc16595: Okta connections accept org URLs on okta-gov.com (Okta for Government High) and trexcloud.com (the orgs Okta uses to review integration submissions).
- 5297c22: People can hide gateway MCP servers they do not use. Hidden servers leave the gateway's tools, list last on the consent page with a Show button, and are readable and settable through the hiddenMcpServers API.
- a6c7113: The gateway Tool discovery setting explains that Code Mode is not enabled for the organization in a tooltip on the disabled Code Mode option, instead of a note that always shows under the field.
- 2fecbce: The Device Agent macOS install command downloads the pkg from the Speakeasy server's stable link, so a copied command always installs the current version, and a failed version lookup offers that link instead of manual steps.
- a232676: Add a shared Connections view for project and Organization Gateways, with organization-wide upstream visibility, identity search, server/provider association filters, creation dates, and authorization ordering. Apply filters before cursor pagination and support loading subsequent pages and retrying errors on gateway and provider-client session lists. Expose upstream authorization deadlines separately from access-token and refresh-token expiry.
  
  Add administrator session inspection through Platform MCP and Command K navigation to gateway connections and client registrations. Refresh relative date filters and include entire selected calendar days.
- fbe8a8c: A gateway connection approved with "Gateway default" now keeps the discovery mode that was the default at consent until it reconnects, so changing a gateway's default mode (for example to Code Mode) no longer swaps the tools of connected clients mid-session. A tool call for a tool the connection's mode does not serve now says the gateway's tools may have changed and to reconnect, instead of "unknown code mode tool".
- c060f27: The GKE workload identity setup in the agent wizard now shows the audience, token endpoint and MCP server URL a workload needs as labeled, copyable values, and says which placeholders remain when Speakeasy cannot fill them in. Its example call targets one of the agent's own servers, served over HTTPS, instead of a placeholder URL.
- 1a78d88: Use valid table rows and cells for expandable content while preserving expansion and collapse behavior.
- 20eabcd: Hosted MCP servers now edit their address in the same endpoints table as other servers. A hosted server keeps one address, so settings no longer offer to add or remove one, except to add an address to a server that lost its own. The address moves onto the verified custom domain in place, and back to the Speakeasy domain once that domain can no longer serve.
- 3412532: MCP server pages now live at `/mcp/<server>/<tab>`. Older links keep working: `/mcp/x/<server>/...` redirects to the new address, and `/mcp/<toolset>/...` opens the page of the server that hosts the toolset. When a server and a toolset share a slug, the server wins.
- d586069: The Platform MCP setup-guide search tool is now `search_speakeasy_docs` (was `search_gram_docs`), and setup guide resources use `speakeasy://platform-mcp/setup/...` URIs instead of `gram://`. Hosts that see only the Platform MCP discovery tools are now told to answer how-to and setup questions with `search_speakeasy_docs` and cite the pages it returns.
- 628e396: Agent identity pages now work while a platform admin has the RBAC override turned on. Agent management no longer rejects requests that carry the override. Instead, the override narrows each agent permission check: the check must pass both your real grants and the override. Registered agents remain visible in the roster and Command K, with their available actions refreshed when the override changes. Agent owners keep managing their own agents, and delegating access to an agent is still limited by your real grants.
- 1ca6078: Add `risk.listApprovals`, `risk.getApproval` and `risk.decideApproval` for tool approval requests. Org admins see every request; other members see the requests they can approve and their own. Only a listed approver, signed in to the dashboard, may decide, and never the person who made the call. Requests and decisions are recorded in the audit log, and creating approval policies is gated behind the `risk-tool-approvals` flag.
- 36ccde6: Add the `require_approval` risk policy action for MCP tool calls. A covered call is held and returns a request token; the agent files the request with `request_approval` on the new Speakeasy Approvals MCP server, waits with the watcher it returns, and retries once an approver approves. Each approval releases exactly one retry of the same call. The dashboard shows approval policies read-only until their editor ships.
- ff6a2b2: Removing an "All" permission from a role now also removes unrestricted grants stored by older versions, which previously stayed in place. The role editor now checks the permissions the server saved and shows an error, keeping Save enabled, instead of reporting "Role saved" when a permission change did not persist.
- f28c59d: Filter Tool Logs by agent identity, alone or together with a user to see the calls an agent made on that person's behalf. The old Agent facet is now Harness, the User column is now Identity, the facet rail is narrower, and the assistant dock no longer covers the table. Agent and person names in "on behalf of" lines underline on hover.
- 31bd957: Tool Logs filter counts now narrow as you filter: each filter group lists only the values that still have calls under the other applied filters, while its own values stay selectable. The time range moves next to the search bar, and the summary and timeline panel takes less vertical space.
- 000bc5d: The overview of an unproxied MCP server no longer shows a visibility setting. Clients connect to these servers at the vendor's own URL, so the setting had no effect.
- 863893f: Add workload identity setup for inference. Workloads can exchange trusted issuer JWTs for project-bound inference tokens when their assigned agent and owner explicitly have inference permission, without MCP configuration or transcript access.

## 0.142.0

### Minor Changes

- 2dc6d74: The plugin assignments sheet sets an install mode per audience (Required, On by default, Available), with individually assigned members sharing one control and a summary of who gets what. Everyone can now be assigned alongside other audiences so they can carry different modes. The plugin detail page shows each assignment's mode.

### Patch Changes

- 53a88c4: Reloading the new-agent wizard past its first step now starts the draft over at the name step. The draft is kept only in the page, so a reload left the install step with no name and no key, and "Issue a key" failed with `length of body.name must be greater or equal than 1`.
- cea85db: Add the `mcp:auth` and `mcp:blocked_auth` permissions for upstream auth clients. Grants can name a client, a client type, a project, or the owner of a personal connection, including `$represented_user` for the user a request acts for. Checks match strictly, never let anyone use another user's connection, and require an agent's authorizing user to hold the permission too. Agent policies can hold the new scopes, and delegated policy version 5 can encode them; credentials keep being issued at version 4 until every server reads version 5. No request is checked against the new scopes yet, and where access control is skipped, such as for legacy API keys, using an auth client is always denied.
- 17dbb78: API keys can be created with their own policy through `policy_grants`: `mcp:connect` and `mcp:auth` grants and their blocks. A project-bound key's grants must stay in its project, and a server grant covering every server must name a project. Setting a policy requires org admin and a consumer, producer or chat scope; `keys.list` returns it, the creation and revocation audit entries record it, and revoking the key removes it. The policy is not enforced yet.

## 0.141.0

### Minor Changes

- 2fc006d: Identities now lists people from your directory who aren't members yet, with a Directory column and filter showing whether each person is a member, has an account but isn't a member, hasn't signed in, or shares an email with another profile. Team and the IDP and SSO tab show how many directory people aren't members yet, linking to that filtered list.
- 98de4bb: Add a switch under the directory changes to review on the SSO page that turns admin emails about them on or off for the organization.
- 1cf1228: Review directory changes on the SSO tab. When the directory gains a group or attribute value that may need a role, or loses one that still has roles, it is listed above the role mappings with what it affects. Map a new group or value to a role, leave it unmapped, or stop being asked about new values of an attribute; remove a missing source's roles or keep them for when it returns.
- 8b6af9e: Set up directory role mappings in bulk from the SSO tab. "Set up in bulk" lists every group and attribute value with no role yet, proposes an existing role with the same name or a new role named after it, shows what access reused roles bring, and lets admins give new roles no access or a copy of another role's grants. Attributes with too many values to set up in bulk are named so they can be mapped one value at a time. Role chips in the mappings table no longer collapse into "N roles" after a mapping is saved or removed.
- 993f47f: Show where the directory hands out each role on an MCP server's access list. Organization admins now see the directory groups and attribute values that give out a role under its name, and a source removed from the directory links to the review list on the IDP and SSO tab.
- b772e91: Show connected tunnel agents, target network checks, and MCP request history in the dashboard. Agents report aggregate HTTP progress when a gateway with diagnostics enabled polls them without collecting payloads or making MCP calls. Existing agents continue forwarding traffic.

### Patch Changes

- 95df49e: Wherever the dashboard shows work an agent did for someone, it now names both: the agent, and the person whose authority it borrowed, on a second line beneath. Naming only the person hid that a machine made the call; naming only the agent hid who was accountable. An agent that acted on nobody's behalf is still shown alone.
  
  The agent setup wizard dropped its scope question, which offered a choice that changed nothing about what an agent could reach, and gained an **All servers** toggle in its place — which is how an agent that may use every server is actually described. Before, such an agent showed a warning and no way to see or change what it held. The last step is now called **Install**, since that is what it does.
  
  An agent's overview page shows what the agent has been doing — tool calls over time, the servers it used most, and who it has been acting for — instead of restating its configuration.
  
  Agent Sessions is a table with named columns. Activity and Messages sort from their own headers, ordering the whole list rather than the page in front of you, and the order is kept in the address so it can be shared.
  
  The people list leaves out anonymous identities unless you ask for them, and every alert now says how serious it is.
- 16a18d2: Device agents polling with an agent API key now receive `mcp_servers`: the Speakeasy-hosted MCP servers in the plugins assigned to the agent, which the device writes into each tool's configuration with its own credential under a `speakeasy-<slug>` name that stays stable across polls. Servers in plugins offered as available, unproxied vendor servers and gateway members are left out. Each entry also names the token endpoint, assertion audience and, where needed, resource a headless device exchanges its workload identity at to reach the server; entries no workload grant reaches carry none. The list is always present and empty for people, and changes to it change the poll's ETag.
- a335d3c: Hosted MCP plugin entries, install page metadata, and assistant attachments are now always written under the toolset's canonical MCP server, and the `hosted-mcp-server-key-writes` rollout flag is removed. That includes a canonical server that is disabled, and toolsets with MCP off or no MCP slug that have one. The `plugin:server_add` audit event for a hosted toolset names the MCP server. Adding a toolset that has no MCP server to a plugin, saving its install page metadata, or attaching it to an assistant now fails with "toolset has no hosted MCP server", and the Default plugin attach skips it. The Plugins page disables such toolsets in the server picker. Turning MCP on for a toolset now delivers its MCP server to matching role plugins, as enabling any other MCP server does; a removal recorded under either key still keeps it out. Readers still accept rows under either key. A toolset no longer reads install page metadata or headers stored under a server that holds its id but is not its canonical MCP server.
- a8f0010: An MCP server's User Identity settings now say when its OAuth client also signs in other MCP servers, since changing or rotating that client changes their sign-in too.
- ba8e729: A configured MCP server header can no longer read the caller's `Authorization` request header as its source. That header may carry the caller's Speakeasy credential, and must not be sent to an upstream MCP server under another name. Creating or updating such a header is refused, and the dashboard flags it while editing. At request time, an optional one is not sent and a required one fails the request. To pass a caller-supplied upstream credential through, read it from a separate request header; it can still be sent upstream as `Authorization`.
- fb541e9: Find skills and registered agent identities by name in Command K and open their overview pages directly. Skill search includes all available pages of results, and agent identity search preserves existing access restrictions and keeps identity names out of intent-service requests.
- 2ddcaa8: Keep dashboard pages usable when the API returns newer enum values, with safe display fallbacks and editing restrictions for unsupported settings. Grants with unknown scopes cannot authorize dashboard actions.
- 1f98a3b: The stable device agent installer links move from `/v1/install/` to `/rpc/install/` (`device-agent-macos.pkg` and `device-agent-windows.msi`). Production never routed `/v1/install` to the server, so those links returned the dashboard's HTML, and the Windows setup step saved that page as `speakeasy-agent.msi`. The Windows step now uses the new link.
- 548cd13: The Device Agent Linux steps now match the Linux install guide. The service step adds the systemd user unit to `default.target`, so the agent starts again after a reboot or logout. Before, it never came back. The step also turns on self-update for single machines through `local.json` and suggests lingering for machines nobody logs in to. The verify step points to the guide for the optional tray icon. The fleet identity step asks for a `managed.json` the user can read (`0644`, or `0640` with the user's group), and its troubleshooting note says to restart the agent after changing the file.
- 548cd13: The example `managed.json` in the Device Agent setup now sets `auto_update` to `"automatic"` for macOS and Linux, so fleets that copy it get self-updating agents, matching the install steps and the docs. Windows keeps `"notify"` until its self-update is validated, and the onboarding MDM card, which covers every platform, says so.
- 87683be: Keep the device agent off `PATH` in the Linux setup steps. Both binaries now go into `~/.local/state/speakeasy/bin` without `sudo`, so they no longer overwrite another `speakeasy` binary in `/usr/local/bin` or share the SDK generator's `~/.speakeasy` folder, and the agent can update itself there. The hooks find `speakeasyd` in that folder too, and in `/opt/speakeasy/bin` for root-owned fleet installs, so managed identity attribution works without it on `PATH`. The verify and personal enrollment steps call `speakeasy status` and `speakeasy enroll` by that path, which fixes the invalid `speakeasyd status` step. With a resolved version, the Linux and macOS install commands use no shell variables, and the macOS verify step no longer sets one, so they also run in fish. On macOS and Windows the install step now leads with deploying the pkg or msi through MDM, with single-machine and scripted installs collapsed underneath, and the manual download URL appears only when the version lookup fails. macOS verifies after sign-in by showing a picture of a healthy menu bar panel, with the troubleshooting and terminal checks collapsed.
- 665df9c: Identities no longer shows a single "Enrolled" status, which meant different things on the list and the detail page. It now shows three separate facts, each with its own filter: in the synced directory, a member of the organization, and seen working through hooks or MCP. The identity detail page's Status panel answers each one on its own row.
- fb3befd: Show directory groups that were deleted but still have roles mapped, so admins can remove those roles, and mark attribute values nobody holds any more. Team, Manage Roles and the role editor now name the groups a directory-mapped role comes from, including when the member also holds it directly, and match members to groups by group ID rather than name. The Roles list shows how many of a role's members hold it directly and how many only through directory mappings.
- e537882: Show Enterprise Managed Authorization on an MCP server whenever Speakeasy's identity provider is rolled out, not only when the provider-list rollout is on.
- a34c86a: Enterprise Managed Authorization is now its own section on a remote MCP server's settings. It reads as a chain: the sign-in, who vouches, what the service trusts, and the remote session client, each linking to where it is changed, with one Turn on or Turn off action. The Identity providers tab gains a Connected services table and a page per service with what the service trusts, the identity providers enabled for it (one checkbox each), and the servers that connect to it. The Speakeasy provider page lists the services that trust Speakeasy. When the server connection's scopes change after Enterprise Managed Authorization is on, the section says so and offers Apply connection scopes.
- 30b88fd: Org Gateway now requires an administrator to opt in instead of becoming available automatically. Review organization-wide MCP access by role before enabling, inspect each person’s effective assignments, remove server-specific role grants or block role access, and open client-specific connection instructions from the Organization Gateway card on the MCP Servers page. The assignments explorer is also available in Roles & Permissions.
- 7a21235: Opening the dashboard on the legacy host no longer resets the organization you picked on your organization's own host. A move between hosts keeps the session you already have there, unless you just switched organization before the move.
- 75bb8cd: The MCP Servers page and the command palette now show hosted servers in the same list as remote, tunneled and unproxied servers, with one card and one table row for every kind. A toolset is listed once. An extra server on top of a toolset is listed as its own server only when it has its own endpoint; one without, such as a gateway's member server, shows under that gateway instead.

## 0.140.0

### Minor Changes

- 5298d58: Add servers to a plugin from a side sheet instead of a dropdown. Search by name or slug, see each server's logo and kind, and pick several at once. If some fail, the sheet stays open with the failed servers still selected and the reason shown on each row. The sheet is shared with the organization gateway's add-servers sheet.
- ebe489d: Choose Direct or Progressive tool discovery for a gateway, with optional connection overrides in consent and Inspect. Existing connections follow the gateway default unless they choose a mode explicitly.
  
  Organization gateway connections can choose a mode at sign-in too; they default to Progressive. Organization gateway servers are named by their slug, with the project prefixed only when two projects share a slug.
  
  Discovery modes are available to every organization.
- af8d5e3: The consent screen tool picker is now available to every organization, so the "Tool filtering on consent screens" setting and the `consent_tool_filtering` product feature are removed. Stored tool selections are still enforced.

### Patch Changes

- a539ae0: MCP servers returned by `mcpServers.get`, `mcpServers.list`, `mcpServers.listForOrg`, `mcpServers.create`, `mcpServers.update` and `remoteMcp.createServerAndMcpServer` now carry a `toolset` summary for hosted servers (id, slug, name, configured tool count excluding external MCP proxy tools, tool selection mode, external MCP slugs, whether the server is proxy-only, external OAuth server, and registry specifier), the `primary_endpoint_id` and `primary_endpoint_url` of the address that stands for the server, and the `platform_endpoint_slug` of its oldest platform endpoint. Custom-domain endpoints count only on a verified, activated domain. List endpoints load these in two batched queries regardless of page size, and `listForOrg` fills them only for servers the caller can read. If these details cannot be loaded, reads still succeed without them.
- ead238e: Remote Identity Providers are now called **Authorization Servers**, matching what they are: the upstream OAuth servers where each user signs in so an MCP server can act for them. The organization page, an MCP server's Authentication settings (formerly **Connected services**), the attach, modify, and remove sheets, and the Service Account picker all use the new name, and the field's hint now explains what an authorization server does instead of calling it rarely needed. Platform MCP's setup guidance uses the same name, and an authorization server it attaches is named "Authorization server".
- d20964a: Clarify pay-as-you-go billing copy right after activation so a short first period is not described as the monthly renewal.
- 532503e: A dashboard card whose query fails now shows the error on that card instead of taking the whole page down with it.
- 4f9d31e: A filter whose values fail to load no longer takes the whole dashboard page down; its dropdown just shows no values.
- dfa7181: Fix directory role mapping rows collapsing a source's roles into "N roles" after a mapping is saved or removed, even when there is room to show them. Role chips now use the full width of the row.
- 57c0a7c: Directory role mapping saves now replace a source's complete role set atomically, preserve unchanged mappings, and audit added and removed roles separately. An empty set removes all mappings for that source. Older dashboard clients retain a compatibility endpoint that cannot overwrite an existing multi-role set.
- be7de1d: Let directory groups and attribute values grant several roles, with explicit add and remove controls that preserve the other roles on the source. Roles that don't fit on a mapping row collapse into a "+N more" chip that opens the full list.
- 438757e: The plugin's add-servers sheet now shows hosted servers with MCP turned off as unavailable, with a note to turn MCP on first, instead of letting you pick them and fail. Its retry button no longer reloads server lists you have lost access to.
- d910a2d: The Platform MCP install for Claude Code starts with the `/plugin marketplace add` and `/plugin install` commands again. The next step shows how to turn on auto-update: with `/plugin` → Marketplaces → Enable auto-update for yourself, or with a managed settings snippet for your whole organization. The Headless walkthrough and the public marketplace README both use this order.
- 3296cfc: Platform MCP setup no longer flashes when you pick an agent or move between steps. The agent picker, install method, and setup steps now share one sheet instead of closing one and opening the next.
- f06dde6: Retire the Risk Overview page. Old links to it now open Watchdog.

## 0.139.0

### Minor Changes

- 1874a78: Adds the project-scoped `log:read` RBAC scope, which now gates a project's individual tool calls and raw log records: Tool Logs, the Playground logs panel, a session's Tool calls view, the underlying telemetry endpoints, and the matching Platform MCP and assistant tools. Like `chat:read`, no system role holds it and neither `project:*` nor `org:admin` implies it, so organization admins grant it per project through a custom role, including to themselves to keep using Tool Logs.
- 92f2e71: Configure sensor message context in the dashboard with a sliding window of two to ten messages, and see each sensor's context setting in the sensor list.
- 7eb804c: Add a Speakeasy authorization servers page to organization settings, behind the `gram-user-session-issuer-dashboard` rollout flag. It lists the organization-wide and project authorization servers MCP servers sign clients in with, shows each one's mode, issuer URL, token endpoint, MCP servers, and settings, and lets organization admins make a project's authorization server organization-wide or consolidate one into another after reviewing what changes.
- 7eb804c: Warn before changing the user session issuer of an MCP server that already has one. Its connected clients must sign in again, and the new `userSessionIssuers.getAttachImpact` preview also says when the authorization server clients are sent to changes, so anything configured with it must be updated. MCP server settings now show the issuer URL, token endpoint, and resource of a shared authorization server, and the issuer picker marks issuers that share one.
- 2310e62: Organization admins can move a Speakeasy authorization server onto or off the deployment's authentication host from its page, after previewing where clients will sign in. A shared authorization server with a pinned issuer URL is re-pinned to the new host, so its issuer URL and token endpoint follow. The new `organizationUserSessionIssuers.getAuthenticationHostImpact` and `setAuthenticationHost` methods back this, and issuers now report whether the deployment has an authentication host.

### Patch Changes

- 9f15f07: The service account panel no longer shows a disabled "Speakeasy-created" client ID choice marked "Coming soon". Identity providers that support client ID metadata documents, such as Okta, do not accept them for service account (client credentials) clients, so service account clients always use a client ID the provider issues.
- 5253cf1: The consent page's approve button now updates in the same render as the tool access panel, so it is never briefly enabled while the panel already shows a blocking error.

## 0.138.0

### Minor Changes

- ef64cd8: New remote session clients created by Auto-Configure, the install workflow or Platform MCP no longer store a copy of the discovered scopes; each sign-in requests what the MCP server asks for. Dynamic client registration still names those scopes, so providers that limit a client to its registered scopes accept them. Only scopes an operator picks are stored, and saving a client no longer rewrites scopes that were left unchanged. Resource-first scope resolution is now always on, so the `remote-session-live-resource-scopes` flag is removed, along with the warning that a client's scopes lose to its provider's scope override.
- a8db682: Guardrails has an MCP approvals tab: every MCP server the project knows about with its review state, pending access requests first, where admins review the evidence and decide access. Local command requests open their review in a sheet on the row again. The old Shadow AI MCPs and Shadow MCP links land on the tab, and the command palette's access requests open there.
- d44bf33: Organization settings have a new **Gateway** page where organization admins turn the organization gateway on or off. When the gateway is on but can't be served yet, the page says why and links to the setting that fixes it.
- 9ca2264: Every organization with one organization-wide authorization server now has an organization gateway at `/mcp/gateway/<organization-slug>`: one MCP URL that gives each person every MCP server in the organization they can use, across all projects. People sign in with their organization account, and the servers they see follow their access, so a granted or revoked server shows up or disappears on their next request. Servers keep their own sign-ins: the gateway's connect page lists the services behind servers in any project, and a server whose service is not connected yet reports that on its own while the rest keep working.
  
  The MCP Servers page shows a Connect all servers button with the URL when the gateway is available, `organizations.getGateway` reports the URL or why there is none, and the Platform MCP's new `get_my_organization_gateway` tool gives it to members. The delete preflight for an organization-wide authorization server now reports `withdraws_organization_gateway` when deleting it would take the gateway away.
- 4c2b8a6: The role editor now shows a role's access as grids on two tabs: MCP servers by Connect, View, Manage and Blocked, and platform access by View, Manage and Blocked. Ticks a role gets from a higher level or a broader row are dashed, so you can see where access comes from.
- 7dd5f51: With directory sync on, a role's page now lists the directory groups and attribute values that give out the role, in place of the read-only member list, with links to IDP and SSO, where mappings are changed. A role nothing is mapped to says so and offers to map a group.
  
  The Platform MCP's role listing now names each role's directory groups and attribute values too, with how many directory users each matches; small counts are withheld, and a mapping whose group was deleted is flagged as removed.
  
  An MCP server whose identity is set to Manual now says "Manual" on its details pill, matching the setting, instead of "None".
- ad0aec0: Shadow AI folds into Security and Policy behind the `gram-shadow-ai-guardrails` flag: a Shadow AI policy in Guardrails with an Access, Scope and Review flow over the organization's whole scan target library, a Shadow AI targets tab, a Watchdog tile and a Risk Events category filter. `listAiScanTargets` now returns each target's access summary, and the Platform MCP's `list_ai_scan_library` reports each target's state, decision and rationale.
- 993067d: Shadow AI now lives in Security and Policy for every organization. Guardrails has a Shadow AI policy and a Shadow AI targets tab, and Watchdog shows the AI tools still waiting on a decision. The standalone Shadow AI section is gone from the sidebar, and its links redirect to Guardrails; tool and MCP server detail pages still open.
- 991d279: Organization admins can enable Enterprise Managed Authorization from Speakeasy's own page under IDP and SSO › Identity providers. Its card there summarizes the issuer's status and URI and opens the page, which has separate sections for status, the issuer URI to register with supported services, signing keys (rotate the key routinely, replace a compromised key, or finish setting up a new one after a key was withdrawn), and disabling it with an explanation of the effect. If a replacement key can't be set up, the page says so instead of reporting success. The issuer now also checks that it belongs to the deployment serving it before it signs or can be enabled. Audit log entries for the issuer and its keys link to the Speakeasy provider page, and the page keeps checking for a rotated key's automatic activation.
- 9915940: Warn before changing the user session issuer of an MCP server that already has one. Its connected clients must sign in again, and the new `userSessionIssuers.getAttachImpact` preview also says when the authorization server clients are sent to changes, so anything configured with it must be updated. MCP server settings now show the issuer URL, token endpoint, and resource of a shared authorization server, and the issuer picker marks issuers that share one.

### Patch Changes

- bf0d83e: Plugin server entries and MCP install page metadata for a hosted MCP server now return both `toolset_id` and `mcp_server_id`, set to the same id, whether the record is stored under the toolset or its MCP server. Callers that read `toolset_id` keep working once hosted records move to the MCP server key. Remote, gateway and other non-hosted entries are unchanged. Platform MCP plugin reads keep the toolset's MCP slug for a hosted entry stored under its MCP server when the server has no endpoint. `addPluginServer` accepts an entry echoed from a read, with `toolset_id` and `mcp_server_id` both set to the same id. The Plugins page's server filter matches a hosted server whichever id a saved filter names.
- 9e9338d: Behind the `hosted-mcp-server-key-writes` rollout flag (off by default), hosted MCP plugin entries, install page metadata, and assistant attachments are saved under the toolset's canonical MCP server instead of the toolset. With the flag off, saves keep today's row shapes. Adding a hosted toolset to a plugin (directly, on toolset creation, or when MCP is turned back on) stores the entry under its MCP server. Saving install page metadata moves an existing toolset-keyed record onto the MCP server in place, keeping its id and environment configuration, and drops a duplicate MCP-server-keyed record beside it (the toolset-keyed record wins, as every reader already shows it). Saving an assistant moves its hosted attachments onto the MCP server, keeping their environments, so the assistant's runtime config is unchanged. Toolsets without a canonical MCP server keep the toolset key, and so do assistant attachments to a toolset with MCP off or no MCP slug. The `plugin:server_add` audit event for a wrapped toolset names the MCP server instead of the toolset. The Plugins page's server filter lists a hosted server once whichever key its entries use.
- 1588f36: The consent page no longer blocks "Give access" for MCP servers reached through enterprise-managed authorization. Those services have no token until access is given, so their tools can't be listed beforehand. When every service on the page uses identity chaining, none is connected, and there is no saved tool selection, the Tool access section says that tools load after access is given, and the connection starts with all tools available to the user. If every identity chaining check is refused, approval is blocked again.
- 51e7eb5: The toolset API's MCP hosting inputs are deprecated: `mcp_enabled`, `mcp_slug`, `mcp_is_public`, `network_access_mode` and `custom_domain_id` on `toolsets.update`, plus `toolsets.setUserSessionIssuer` and `toolsets.checkMCPSlugAvailability`. They still behave as before for this release. Use `mcpServers.update`, `mcpEndpoints.create`/`mcpEndpoints.update` and `mcpEndpoints.checkSlugAvailability` instead; note the endpoint check is scoped to one domain and returns true when the slug is available. The OpenAPI document and SDK mark them deprecated, and the server logs a warning with the caller's user agent when a request uses them.
- 156ba4c: `mcpServers.delete` on a toolset's own hosted MCP server (id equal to the toolset id) now disables it through its backing toolset, as turning MCP off on the toolset does, instead of rejecting the call; other toolset-backed servers are still deleted. The server stays listed as disabled and keeps its endpoint, so it can be re-enabled at the same address; a custom domain root is released as on any disable. The server page no longer offers Delete for hosted servers.
- 3b1cc16: `mcpServers.update` accepts hosted MCP servers: name, visibility, user session issuer, tool filtering group and network access mode are written through the backing toolset, so the toolset and the server stay in step. Toolset updates no longer touch a deleted toolset that shares the slug. The server page keeps a hosted server's visibility controls (status, availability switch, Danger Zone) read-only, and the command palette re-enables a public hosted server as public.
- 5b0bcf4: On the consent page, when tools load after access is given, the button that loads them now reads "Load tools" with a short explanation, instead of "Retry", which looked like an error.
- 9d280a0: Identity provider setup failures now name a next step — wait and retry, verify a domain, or contact support — instead of a generic "failed to generate WorkOS admin portal link". The setup wizard also says when it could not read your setup status, rather than showing every step as not set up.
- 991d279: Organizations with a verified email domain can enable an internal session issuer through the new `internalSessionIssuers` API (get, setEnabled, rotate): a permanent issuer URL with a dedicated Speakeasy-managed signing key, routine and compromise key rotation, and a disable switch that keeps the URL. A compromise rotation withdraws every key first, then disables the old KMS versions and, while the organization can still use the issuer, replaces the key, retrying cleanup hourly until it succeeds. Each signed assertion carries an email on one of the organization's verified domains. Expired keys are retired hourly, and the same hourly sweep activates a routinely rotated key once it is ready. Signing can be paused for the platform or one organization with the `internal-session-issuer-signing-paused` flag, which pauses signing unless it is explicitly and recently off, or `GRAM_INTERNAL_SESSION_ISSUER_SIGNING_PAUSED`. Rollout is gated by the `internal-session-issuer` flag. The issuer's keys are never visible to customer key APIs or usable for client authentication. A read-only Platform MCP tool, `get_internal_session_issuer`, reports the issuer's state and URL.
- f355401: Identity chaining tries a vendor's EMA providers in order until one succeeds. Providers that cannot serve, or that the endpoint's authorization server does not trust, are skipped, and a transient failure is retried briefly before the next provider, all within the request deadline. Organization admins set the order with `organizationRemoteSessionIssuers.setEMAProviders` (behind the `ema-providers` rollout); an empty order restores the endpoint's configured external issuer and stays possible with the rollout off. Speakeasy serves only vendors whose order names it, and only while the organization's sign-in enforcement is on. Issuer and identity-chaining reads report the order with each provider's availability.
- be71ace: The Add servers sheet on a gateway now has a Select all button that selects every server shown that can be added. Once everything is selected, the button changes to Clear selection.
- edd2b05: Record the sign-in behind each MCP grant and check, before Speakeasy vouches for a user to another service, that the grant still traces to a current sign-in: not revoked, within the method's maximum age of when the user actually authenticated at WorkOS, made with the email WorkOS verified at that sign-in (a later profile email change waits for a fresh sign-in), still a member, not deprovisioned, on one of the organization's verified domains. Sign-ins are recorded only in the organization the user signed in to, and a grant is never minted from a sign-in an administrator, sign-out everywhere or deprovisioning revoked, including one still being recorded when the revocation landed. `auth.logoutEverywhere` ends every dashboard and identity provider session and revokes the user's sign-ins and the grants made from them; `organizations.revokeMemberSignIns` revokes a member's sign-ins and grants in the active organization only, and leaves their dashboard sessions alone; removing a member does the same where enforcement is on. Broad revocations also end the member's MCP grants that predate linking. A user's own sign-out is not audited as a member-access change. Revocations reach the token cache and WorkOS through a durable queue retried every five minutes. Making new links, evidence lookups, deprovisioning revocation and both revocation endpoints are behind the `sign-in-enforcement` flag, evaluated per organization; with it off nothing new is linked; links already made keep being honoured. Once a user has signed out everywhere, dashboard sessions issued before then are rejected whatever the flag says. Existing grants keep working and are simply not linked.
  
  Which sign-ins can back an assertion now depends on the method, each with its own maximum age: enterprise SSO (7 days); Google sign-in on a Google Workspace account that belongs to one of the organization's verified domains, or Microsoft sign-in on a work account in a tenant the organization pinned (24 hours); magic link (4 hours); and password sign-in, with or without a second factor (4 hours). Google and Microsoft evidence needs WorkOS to return OAuth tokens for those connections. Personal Google or Microsoft accounts never qualify. Every method is allowed by default. Limiting methods per organization and pinning Microsoft tenants arrive with the sign-in settings (AIM-551); until then Microsoft sign-ins do not qualify.
- edd2b05: Show a sign-in error on the login page when it lands on another dashboard page, and explain a revoked sign-in.
- efe468a: Remote MCP sign-ins no longer add `openid`, `email`, `profile` and `offline_access` to scopes an operator set. A client's scopes, a pin on an MCP server and a provider's scope override are requested exactly as set. A scope set an MCP server challenges with gains only the standard scopes that server advertises, and advertised scope lists are requested as published. Providers that advertise those scopes but refuse them for a given app no longer fail sign-in with `invalid_scope`.
- b9734d6: Show where a user session issuer's MCP servers send clients to authorize. Issuers now report their authorization server mode (one per MCP server, or one shared by the issuer), whether the shared issuer URL is pinned, and, for a shared authorization server, its issuer URL and token endpoint or why it is not served. Organization administrators can list project-specific issuers alongside organization-owned ones with a `tier` filter, read any issuer in the organization, and list the MCP servers attached to an issuer. Migration preflights now warn when consolidating changes the authorization server that clients and identity providers are configured with.

## 0.137.0

### Minor Changes

- 5976f84: Behind the `okta-connections` flag, remote MCP servers on an organization user session issuer that trusts an identity provider sign-in client get an **Identity chaining** control. It reads the server's identity chaining state, enables it for a linked client with `prepareEMA`, and disables it with `unlinkEMA` after a confirmation explaining that everyone falls back to interactive sign-in. It shows the state and the server's remediation.
  
  A **Requested scopes** picker is shown before enabling and while enabled (**Update scopes** re-prepares at the current generation). It defaults to the linked client's scopes minus sign-in scopes (openid, profile, email, offline_access, phone, address), shows the binding's stored scopes once enabled, and lists the server's advertised scopes, disabling any that are not on the client's scope with a link to the client's settings. An empty selection requests no scope, and the identity provider and the server's authorization server apply their defaults or may reject the request. Stored scopes are compared after removing sign-in scopes, so older bindings that stored `openid` do not keep showing **Update scopes**.
  
  Until identity chaining is enabled, the control notes that each vendor must also enable enterprise-managed authorization in its own admin console and trust the identity provider's issuer, naming that issuer when it is known and using Okta and Linear as the example. The Cross App Access tab shows the same note with the organization's Okta issuer.
  
  Enabling is blocked for a public client, since identity chaining needs a confidential client. For a client that publishes a Client ID Metadata Document, enabling publishes the grants in that document; for other clients with no recorded grants it declares `authorization_code` plus JWT-bearer. When the server's protected resource metadata was probed, enabling sends its resource and authorization servers so a mismatch is refused.
- 7bba475: Uploading a new version of an OpenAPI source now starts with a review of what it changes for your MCP servers. The review lists breaking changes and changes that need a look, such as removed tools, new required inputs, and new or removed credentials. It also shows which MCP servers use the source and how many of their tools are affected, all before anything deploys. Two new deployment endpoints back this: `deployments.evaluateOpenAPIv3` compares an uploaded document with the deployed version without deploying it, and `deployments.evaluation` compares a deployment with the one before it.
- cc470a8: Start a new risk policy from a use case or a plain-language description: pick a use case from the catalog, or describe the risk and review the drafted policy before the wizard opens prefilled. The Platform MCP can list the use cases, suggest a policy from a description, and create a policy from a use case.

### Patch Changes

- fd07403: Agent Identity management, agent API keys, agent selection during MCP authorization, workload sessions, and assistant workload identity are available to every organization instead of being gated behind rollout feature flags.
- 79569cf: MCP install page metadata for a hosted server is found whether its record is keyed by the toolset or by the toolset's canonical MCP server, so the install page, the MCP runtime, and plugin generation keep working once records move onto the MCP server. Saving metadata updates the existing record under its current key and never creates a second one. `setMcpMetadata` accepts `mcp_server_id` alongside `toolset_slug` when it is that toolset's canonical server, and `exportMcpMetadata` accepts `mcp_server_id` (its `mcp_slug` is now optional).
- 14cb358: Plugin publishing now reads hosted MCP plugin entries through one path, whether an entry is keyed by its toolset or by the toolset's own MCP server. Entries keep their published URLs under either key. A hosted MCP server keyed by its server now also carries the toolset's environment headers. A plugin can no longer hold the same hosted MCP under both keys. Renaming a toolset now renames its plugin entries, and deleting a toolset now removes them. The dashboard shows a hosted MCP's plugin entries under either key.
- 8554a57: Assistants resolve hosted (toolset-backed) MCP servers attached either way through one path, so a server is never dialed twice. Responses keep listing hosted servers under `toolsets`. A hosted server sent by its server slug in `mcp_servers` is attached, and the onboarding agent's `attach_mcp_server` accepts a `toolset_slug`, with `attach_toolset` kept as an alias.
- 5976f84: Recheck shared identity binding permissions after acquiring mutation locks. Keep the identity chaining client selector fixed while a change is pending, and clarify the warning when removing the last upstream provider.
- 5976f84: The identity chaining control on an MCP server's authentication settings now selects the client the binding actually uses. Picking a different client shows "Use this client instead" rather than silently replacing the bound client through "Update scopes". The Enable, Update scopes, Disable and grant confirmation controls now require `project:write`, matching the API.
- 5976f84: Saving a remote MCP server's User Identity, or attaching another identity provider to a server's user session issuer, now asks for confirmation when other servers share that user session issuer and would be affected: their upstream authorization server moves or is cleared, or their client is replaced and everyone signs in again. The confirmation lists those servers and any gateways that lose a provider client, including those in other projects on an organization user session issuer, and suggests a dedicated user session issuer. It cannot be confirmed when servers the user cannot view share the issuer, or when the server refuses the change, and it waits for a fresh check rather than trusting a cached one.

## 0.136.0

### Minor Changes

- b481b2d: The Okta identity provider page has an **Okta sign-in** section. Once the connection is verified and the AI agent is recorded, **Set up Okta sign-in** registers the agent's linked app (its Client ID is the agent ID) as an organization client on the Okta issuer and signs it with private_key_jwt from a signing key set with an active key. The key picker does not offer the Okta connection's managed KMS key. The section shows the active public key (JWK, public members only) with a copy button: paste it in the agent's Credentials in Okta and click Activate. Okta stores the key itself, so rotating the key set or publishing a new key means registering the new public key in Okta again. It also shows the sign-in redirect URI for the linked app.
  
  Setup needs customer-managed encryption keys and a Google Cloud KMS key; without the entitlement the section says so and blocks setup. If several organization clients claim the agent ID, the section names the problem and blocks setup until the extras are deleted, and the connection's own managed client is never treated as the sign-in client.
  
  A table lists every organization sign-in issuer and whether it trusts Okta sign-in, including issuers that still trust the sign-in client of a previous agent ID. Changing the agent ID warns that those issuers need to be moved. When none trusts Okta sign-in, **Set up Okta sign-in** creates a new `okta-sign-in` sign-in issuer (or the next free numbered slug) instead of reusing an existing one. Admins pick an existing sign-in issuer explicitly with **Trust Okta sign-in** on its row, which asks for confirmation when the issuer trusts another sign-in client or MCP servers or toolsets use it, lists them, and warns that people must already exist through SCIM. If trusting fails, the dialog stays open with the error so a retry trusts the same issuer. **Add sign-in issuer** creates a dedicated sign-in issuer per vendor, checking the slug against every organization sign-in issuer.

### Patch Changes

- 3ffc9d0: Risk policy details load immediately. The obsolete analysis-progress counts are removed, including `risk.getPolicyStatus` and the "View Progress" panel.
- e5e28d7: Connecting an issuer-gated MCP server from the dashboard now starts the sign-in flow on the `/mcp` routes instead of the legacy `/x/mcp` routes.
- 56218c5: Explore and widgets can draw a **Stacked bar** and a **Stacked area** chart, which show what made up a total rather than how each series moved. A stack needs a Group by; without one it is drawn as the plain bar or area it is and says so. It stacks one measure that adds up, a count or a sum, since its bands are a total. When a breakdown has more series than fit, the smallest are stacked as one **Other** band so the height is still the real total, and the tooltip gives each bucket's total.
- af578ee: The Dashboards page lists the dashboards Speakeasy ships with the product, marked **Speakeasy-built**, beside the project's own. One opens read only at `/dashboards/builtin/<slug>` under the shared filter bar, with every card answering within it, and **Duplicate** makes a project dashboard from it, with a saved widget per card, that can be laid out and changed like any other. The first is **MCP & Tools**: what the agents called, how often a call failed, and who was calling.
- 74a96dd: Fix saving a remote session client with no audience, which the API rejected.
- 7f35277: Links to a hosted MCP server now open its toolset page instead of the generic server page, which showed controls that do not apply to it.
- b4c4904: Identity providers with long scope lists or uploaded logos now read cleanly. Scopes show as chips, URL-style scopes drop their shared base and reveal it on hover, and the client page cuts the list after three lines. Logos keep their shape at full height, providers without a logo show their initial, and long endpoint URLs stay on one line with the full value on hover.
- 52fb54c: The private network setup sheet now suggests `acme-speakeasy` instead of `acme-gram` as an example organization private hostname.
- fae8c34: The role editor now shows a permission the role only blocks as blocked. The row names the blocked server and says that the block applies even when another role grants the permission. It no longer reads as a grant. Adding that permission from the picker now grants it next to the block and keeps the block. Before, the picker deleted the block.
- daf0a70: Editing a Shadow MCP policy no longer fails with "cannot change the sources or action of a shadow mcp policy with a disposition". A `block_all` policy — the default, and what every policy the dashboard creates stores — can once again turn its Shadow MCP detector off or move off the Deny action, exactly as the policies that predate the disposition field always could; the server now retires the policy's allowed-server grants along with the posture instead of leaving them behind. An `allow_all` policy still cannot, because its blocked-server list would have nothing left to enforce, but the editor now pins its detector and action up front with the reason, and the remaining server-side rejections say which part of the edit was refused and what to do instead. The Platform MCP `update_risk_policy` tool follows the same rule: a `block_all` policy's patch may turn off `shadow_mcp` or move off the Deny action and retires the policy's allowed-server grants with it, while an `allow_all` policy's patch is refused with the same explanation.

## 0.135.0

### Minor Changes

- 8c561d4: `remoteMcp.getServerScopes` now needs only read access on the target MCP server and reports each client's `issuer_name` and `issuer_url` and whether the caller `can_pin`. In the dashboard, the pinned scopes picker is read-only unless you have edit access on every server sharing the URL, its status line names what sign-ins actually request when the pin does not decide, and in Settings › Identity members who can read but not edit the server see a read-only "Requested at sign-in" summary of the scopes the connected client requests.
- 8763550: The remote session client page folds Settings into Overview, which shows the identity provider's endpoints, registration methods and supported scopes above the client's editable settings, with scopes chosen from those the provider advertises.
- 111bf1f: Add Signals intelligence configuration management to the dashboard, with reusable signals, sensor modes, and ordered signal membership. The organization-level `signals_intelligence` product feature controls sidebar and command-palette visibility and direct page access. Read-only project members can inspect configuration; changes require project write access. Enable the feature in demo and local fixtures. Classification execution remains out of scope.

### Patch Changes

- 4ff622b: The Access Hub's forms for registering and editing a custom platform, and for allowing and editing access under one, now take their copy and fields from the server's custom flows. They keep the same fields, checks and wording, and show a loading state, or a message with a retry, while the form is not yet available.
- fe988df: A widget can be put on a dashboard from wherever it is: **Add to dashboard** on a Widgets tab row or card and in the widget bar picks one of the dashboards you can change, or makes a new one with the widget as its first card, and the toast offers to open it. Saving the builder as a new widget has an **Advanced** section to place it on a dashboard straight away.
- 502a8b6: A dashboard has the shared filter bar above its cards, offering a date range and the fields (user, agent, model, MCP server, status) some card can be filtered by; every card answers within it. A dashboard opens on its saved filters, or on the past seven days, unless the link says otherwise. Picking in the bar is the viewer's own view until **Save filters** stores it as what the dashboard opens on for everyone; **Reset filters** returns to what is saved.
- 4470b2a: Identity providers created or refreshed in the dashboard from discovered metadata keep the authorization grant profiles they advertise (including the ID-JAG profile), so identity chaining no longer reports them as unsupported. A discovered issuer that advertises no profiles sends an empty list, so it is still recorded as discovered; providers entered by hand omit the field. Changing a provider's issuer URL without rediscovering clears its grant profiles. The Settings tab does the same, and the OAuth proxy wizard no longer substitutes its defaults for lists a discovered document omits, while still keeping the scopes the operator entered.
- fe988df: Dashboards moved out of an Explore tab into their own **Dashboards** page in the sidebar, under Observability beside Explore. Each dashboard has its own address, `/dashboards/<id>`. A card's **Open in Explore** and a widget's **Add to dashboard** go between the two pages.
- fe988df: The Explore query builder is laid out as Datadog's query editor is, and takes two lines instead of a form.
  
  - **First line:** the dataset, then the filters as one search field of `field:value` pills. Click a pill to edit it, or the empty field to add one.
  - **Second line:** hangs from the search icon and reads as a sentence: **Show** | Count of | all rows — **by** | user | + — then **limit to top** | 100 | by | the order for a whole-window chart, or **rollup** | every | 1h (auto) for a timeseries.
  - **Results header:** the chart type (as icons), the window and **Run query** move here.
- 73d7328: Adding a source to an MCP gateway never reuses that source's own hosted MCP server as the gateway member. The gateway keeps its own private member server, independent of whether the hosted server is enabled or public.
- a4ed7f5: The search term on the MCP page is kept in the URL, so going back from a server keeps your search instead of clearing it.
- 02e02cf: Risk events found in a prompt attachment, such as a spreadsheet, now show their context. The risk-only transcript returned nothing for these findings because they belong to the attachment rather than a message; it now windows around the prompt the attachment was sent with, and the finding drawer shows the flagged attachment beneath that prompt. The session's risky-only count includes those prompts too.
- 111bf1f: Allow creating and editing sensor and signal slugs in their dashboard forms, with validation for the shared slug format.
- 3d9795e: Show matching plugin links on Team Access role rows.
- 0273ee4: Toasts now follow the dashboard's light/dark setting instead of the operating system's, so description text such as the repository link after adding marketplace collaborators is readable in light mode when the OS is in dark mode.

## 0.134.0

### Minor Changes

- 1ae1678: The Access Hub catalog now offers Claude Tag. Its card opens a page listing the access allowed under the platform, and **Register new access** opens a guided setup that asks only for the Anthropic organization ID, an agent and optional tags, then trusts the platform and allows every channel in that organization in one step. Catalog platforms and their setup steps are YAML files shipped with the server, validated when loaded, and served by the new `workloadIdentities.listPlatforms` method, which requires `workload:read`.
  
  The Claude Tag setup links to Claude Tag's federated access settings and to where the Anthropic organization ID is found, can create an agent inline (named Claude Tag by default), and walks through the two Anthropic console dialogs as a checklist: each console field with the value to paste or what to do, and a checkbox to tick off as the operator goes. Definitions place these rows with the new `checklist_item` block. The setup no longer warns that the access rule admits more than one identity, since the operator cannot change that for a catalog platform.
- 1ae1678: The Access Hub's guided setup now shows the token endpoint, issuer and MCP host an external platform is pointed at. A dropdown lists every user session issuer in shared mode, at the organization level and in each project, by slug, and the values shown are that issuer's `/oauth/usi/{id}` authorization server. They come from the new `workloadIdentities.listTokenEndpoints` method, which requires `workload:read` and derives them exactly as the shared authorization server's own metadata does.
- 48217fd: Add `remoteMcp.getServerScopes` and `remoteMcp.setServerScopePin` so a remote-backed MCP server's protected resource scope pin can be read and set, including servers whose resource was never discovered. The pin is shared by every server in the project with the same upstream URL, so both endpoints require write access to all of them. The read reports what a login through each bound client would request now and whether the pin applies to it.
  
  Add a "Pinned scopes" picker under the connected identity provider on a Remote MCP server's Identity settings, showing whether the pin is used for that connection; it is read-only for organizations without resource scope discovery unless a pin needs clearing. Saving only header or pin edits no longer re-commits the connected client.
- 3ee542c: Organization admins can set a remote identity provider to send no scope instead of its whole supported list when a sign-in has no other scope source. The provider's Overview, Settings and the admin issuer and server health views show the setting. The issuer scope override is now chosen from a picker of the provider's supported scopes.
- 5661e01: The role editor's MCP access tab is now a server picker. It opens with a Specific servers / All servers choice; Specific servers lists every MCP server grouped by project, with the Default project pinned first, fuzzy search, collapsible projects that count their chosen servers, and Select all / Clear all. Clicking a server's row ticks it; its badges and ellipsis menu open a side sheet that limits its tools to all tools, a searchable hand-picked list, or tools carrying chosen annotations, and the menu also forbids the server. Forbidden servers sit in their own section, each with Remove. Servers the role already administers through `mcp:read` or `mcp:write` show as ticked and locked, with a hover card that links to Platform access. Rules the picker cannot show, such as access to a whole project, are kept as stored, and the editor now notices when one server is swapped for another.
- dfe18bd: Rename the request headers and environment variables customers set to Speakeasy AI names. Every Gram name keeps working as a deprecated alias.
  
  - **Request headers:** the API accepts `Speakeasy-AI-Key`, `Speakeasy-AI-Project`, `Speakeasy-AI-Session`, `Speakeasy-AI-Chat-Session`, `Speakeasy-AI-Environment`, `Speakeasy-AI-Mode`, `Speakeasy-AI-User-Email` and `Speakeasy-AI-Device-Serial`, `-Hostname` and `-Environment`. Each is the canonical name of the `Gram-*` header it replaces, and wins when a request sends both. LiteLLM ingest also reads `speakeasy-ai-session-id` and `speakeasy-ai-agent-provider`, `-session-id` and `-turn-id` before the `x-gram-*` names.
  - **Hooks:** `speakeasy-hooks` reads every setting from `SPEAKEASY_AI_HOOKS_*`, for example `SPEAKEASY_AI_HOOKS_API_KEY`, and falls back to the matching `GRAM_HOOKS_*` name when the new one is unset. The plugin bootstrap reads `SPEAKEASY_AI_HOOKS_HOME` before `GRAM_HOOKS_HOME`. New credential caches go to `$XDG_CONFIG_HOME/speakeasy-ai/hooks-auth.env`; an existing cache at `$XDG_CONFIG_HOME/gram/hooks-auth.env` stays in use.
  - **Generated plugins:** Cursor, OpenCode and Codex plugins read the API key from `SPEAKEASY_AI_API_KEY`, and Claude Code plugins prompt for it under that name. These configs cannot fall back to another variable, so set `SPEAKEASY_AI_API_KEY` after the plugins update. Codex telemetry and the OpenCode LiteLLM attribution use the new header names.
  - **Install snippets:** the hosted MCP install page, the dashboard setup, hooks and LiteLLM pages, and the SDK samples show only the new names. The MCP install page uses `Speakeasy-AI-Environment` with `SPEAKEASY_AI_ENVIRONMENT` and `SPEAKEASY_AI_API_KEY`.
  - **Elements:** the `environmentSlug` option replaces `gramEnvironment`, which still works when `environmentSlug` is not set.

### Patch Changes

- ef793bd: The policy Scope step now asks where a policy applies before showing any other controls: Client sessions, which requires the Speakeasy plugin and hooks on each workstation, or Specific MCP servers, which the gateway enforces. New policies no longer default to an unexplained "Everywhere" scope.
- 23981c4: Assistant permissions on roles and agents can now be narrowed to specific assistants, and an assistant's own write permission is now editable in the agent policy editor.
- d210c58: Hovering an MCP server, catalog, or source card now shows a quiet black-and-white halftone of rolling waves behind the icon instead of a confetti burst. The pattern follows the theme's foreground colour, is rolled fresh on every hover, and stays off when reduced motion is requested.
- bf20d80: Claude Code installs now use one settings snippet instead of CLI commands. Pick Just me (`~/.claude/settings.json`) or My organization (managed settings). The snippet registers the marketplace under its exact name with `autoUpdate` on and enables the plugin, so plugins stay current with no manual step. The generated marketplace READMEs match, and the hooks setup dialog no longer uses the unsupported `plugins.required` key.
- 5661e01: The role editor's tool access sheet can now connect a remote MCP server itself. For a server with no stored tool list, an editor with `mcp:write` on it gets the tools listed through a live session; with no upstream session yet, **Connect** opens the server's connect page in a new tab, and coming back lists the tools and records them. An editor without `mcp:write` is told that setting tool-level permissions requires it, and no session is opened. The Inspect tab and the sheet share one connection hook.
- 5661e01: The role and agent permission editors now list `mcp:read` and `mcp:write` under Platform access, so MCP access holds only `mcp:connect`. Each of the two rows notes that it also allows connecting to the servers it covers with every tool.
- 5661e01: Saving a role on its edit page keeps you on the page and confirms with a "Role saved" toast, and creating a role opens the new role's edit page instead of returning to the roles list.
- 5661e01: Role names now link to the role's edit page on the identity page's Roles panel, the Usage by Role table in agent insights, the grant access dialog's suggested roles, the change role dialog's directory-mapped roles, and plugin audience rows, joining the MCP access pages that already did.
- ad78247: Rename the "No Identity" option for Remote MCP servers to "Manual", including the warnings that refer to it.
- ddd2073: Okta connections installed from the Okta Integration Network can authenticate with a client ID and client secret. Admins can choose the installation method, submit credentials, and replace the secret from the dashboard. A pending connection can switch between the two methods until its client ID is submitted, reusing one signing key. Token acquisition respects credential revocation and preserves observed DPoP binding across worker restarts.
- 81f48f1: Okta connections that authenticate with a client secret get a "Replace client secret" dialog on the connection card, and the Okta Integration Network checklist step links straight to Okta's API Service Integrations page. The Setup tab opens right after the organization URL is entered and lets admins switch between the recommended Okta Integration Network install and a custom API Services app.
- 35b67b5: User-facing text now names the product Speakeasy instead of Gram across the dashboard, admin dashboard, CLI help and output, server error messages, consent pages, MCP server info, and API descriptions. HTTP header names, environment variables, package names, and code identifiers are unchanged.

## 0.133.0

### Minor Changes

- 432302c: Agent Sessions now shows who an assistant session ran as and on whose behalf. The assistant name links to the agent identity it acts as, or to the assistant when it has no agent identity, and the member it acted for is shown and linked next to it, in both the session list and the session header. Session owners in the list are now clickable. Chat listings and `loadChat` return `assistant_agent_id` for assistant sessions backed by an agent identity.

## 0.132.0

### Minor Changes

- 396924e: The MCP server Team Access tab gains a Check access section: pick an organization member to see whether they can connect to, view, and manage the server, and which rules decide it. The new `access.explainResourceAccess` endpoint returns the decision from the same evaluation as runtime enforcement, naming each rule's source, whether it is blocked or overridden, and the directory role mapping behind a role for organization admins.
- 36a200f: Assistants have an Identity tab. An assistant without an agent identity can be set up from it, either with a new agent you name or with an existing agent of the project that you own or can authorize. The tab links to the assigned agent. Deleting an assistant withdraws its trigger workload identities and leaves its agent in place, to be managed like any other agent. The upgrade endpoint and the Platform MCP upgrade tool accept the same agent choice.
- 1a1da25: Add dedicated `assistant:read` and `assistant:write` permissions. Grants can cover every assistant, every assistant in selected projects, or a single assistant, and agent policies can hold them too. Admins keep full assistant access and members keep read access by default; `project:*` grants no longer open assistants.
- c5f5fd1: Persist Claude Tag message participants independently of session ownership, resolve them through the Slack directory, and show their session rollup. Recognize standing-owner deliveries and retain Claude Tag classification across ambiguous source reports. Persist and display parent/subagent relationships and Slack channels. Detect nonce-prefixed channel wake deliveries regardless of the reported source.
- 53c0436: Move the dashboard to the active organization's own host. When `auth.info` reports that the active organization lives on a different platform host, the dashboard replaces the page with the same path, query, and hash on that host, where the user signs in once. Each tab moves to a given host at most once, so hosts can never bounce a tab back and forth, and support or impersonation sessions never move.
- 7f4e1c9: Moving to your organization's own host no longer asks you to sign in again. When your organization lives on a different platform host from the one you are using, the dashboard and the login page now hand your session over to that host and open the same page there. If the hand-over cannot finish, you land on that host's sign-in page instead of an error. Organizations without a recorded host stay where they are.
- 136ac53: Clicking a Risk Events row opens a detail drawer for every finding kind, including MCP findings. For MCP findings it shows the call path, and with chat:read the full scanned tool-call payload with each finding highlighted in place. Payload reveals are audited.

### Patch Changes

- 23d750a: Agent network allowlists now list both platform hosts, `app.getgram.ai` and `ai.speakeasy.com` (`dev.getgram.ai` and `dev.ai.speakeasy.com` on dev), on whichever host you open the setup page from. Published plugins send to the server URL from their last publish, so an allowlist with both hosts keeps working when the server URL changes and plugins republish.
- 315511f: The Okta connection form accepts a pasted Admin Console address, and the Okta setup instructions match the current Admin Console, including each server's issuer for enabling Cross App Access.
- 80e692a: Link MCP overview tools to filtered logs
- 2eace0c: `https://ai.speakeasy.com/cli.sh` and `/cli.ps1` now redirect to the CLI install scripts, so `curl -fsSL https://ai.speakeasy.com/cli.sh | bash` works. Before, those paths returned the dashboard page.
- 8f0a3c2: Explore has a Dashboards tab. A dashboard lays saved widgets out on a 12-column grid for everyone in the project:
  
  - Any member makes one and adds the project's saved widgets to it; the same widget may be placed more than once, and editing it changes it on every dashboard it is on.
  - Its creator, or anyone with write access to the project, drags cards by their header and resizes them by their corner. Each move is saved as it lands.
  - A dashboard can be renamed, duplicated (which copies its widgets too) and deleted from its page or the list; a card opens its question in Explore.
- 668278c: Fix the gateway "Installation page" link showing "Server Not Found". Gateways with private network access enabled now render their public install page, and a gateway on a custom domain opens its install page on the Gram host you are signed in to, with the custom-domain URL in the instructions.
- fd3148b: Switching between Dashboard and Headless no longer leaves a band of frozen starfield streaks along the right edge of the Headless page, or an empty strip beside its scrollbar, and the switch animation now lays its two cards out within the visible viewport instead of off the bottom of a long dashboard page.
- 261c304: Show `speakeasy` instead of `gram` in the CLI commands for OpenAPI uploads.
- 261c304: Show the `speakeasy functions` commands in the Gram Functions getting started steps.
- 33867cc: Opening an MCP install page (`/mcp/<slug>/install`) while already signed in now loads the page instead of landing on the organization's home page. The login return target for that page is server-rendered, and the dashboard was routing to it client-side.
- bd3827f: Simplify the Okta identity provider page. On the Cross App Access tab the setup checklist collapses to a single line once every step is complete, the server list gets its own "Server connections" heading, and the explanatory copy is shorter and sits next to the thing it describes. The Setup tab drops its checklist heading, a checklist you expand or collapse stays that way when you switch tabs, and the page intro is reworded.
- 4fab2ab: Returning to the old dashboard host in the same tab moves you to your organization's host again. The guard that stops a redirect loop now lasts 15 seconds instead of the life of the tab.
- e150a29: The tunneled MCP setup no longer shows a CLI tab. Its `gram tunnel run` command never existed. Run the tunnel agent with the Kubernetes or Docker snippet instead.
- b083989: The Widgets tab can draw each widget as a card. A List | Cards toggle switches views and is kept in the URL. Each card has the same actions as its row and runs its query only once it scrolls into view. Above the cards sits the dashboard's shared filter bar, offering only the fields (user, agent, model, MCP server, status) some widget can be filtered by:
  
  - Each card keeps its own saved window until a date range is picked.
  - A card opens in Explore as the question it ran.
- c1cef83: Widgets and Explore now use the dashboard's date presets (15 minutes to 90 days), and Explore's Window control is the dashboard's date picker. Widgets saved with "24h" still open, as "1d". A page that places widgets uses the shared filter bar, configured to show only the catalog fields it names, and every widget on it answers within that bar:
  
  - The page's date range replaces each widget's own window, and the buckets follow it.
  - Page filters are ANDed with each widget's own filters, and a card names any page filter its dataset cannot apply.
  - Dragging across a time chart narrows the page.
  
  Open in Explore shows exactly what the card showed.
- 1fd4e0b: The Widgets tab says where each widget is used. A Dashboards column counts the dashboards a widget is on and names them on hover; saving edits to a widget that is on dashboards says so beside Save, since its card changes on each of them; and deleting one names the dashboards its card leaves.
- 24e7b01: A widget can be drawn on its own, outside Explore: it runs its own query, names itself, links back into Explore with exactly its query, and says why when it no longer works instead of showing stale or empty numbers.

## 0.131.0

### Minor Changes

- cf3bdc7: Add a Findings page to each identity, listing the person's risk findings with filters by category and rule. Clicking a category or rule on the Security tab opens it filtered. An identity's Open in Risk Events link now filters on every identifier the person reports. Without chat:read, a locked match now says which permission it needs.

### Patch Changes

- 1cad72d: Add ChatGPT Desktop as an MCP client on the hosted install page and in
  `gram install chatgpt-desktop`, with Developer mode and custom connector steps
  matched to the server's authentication.
- e97ebb8: Pin the OAuth redirect URI and client identity URLs that remote session clients register with upstream providers. `GRAM_OUTBOUND_CALLBACK_URL` fixes the origin for existing clients so a server URL change cannot move them, and `GRAM_REGISTRATION_CALLBACK_URL` records a new origin on organization-owned clients created from now on. Remote session clients now report their `callback_url`, and `remoteSessionClients.getNewClientCallbackUrl` returns the redirect URI a new client will register; the dashboard shows these instead of deriving the URL from the server URL.
- c52cc0b: Keep project favorites when a logged-out visit is sent to the login page. The session-expiry cleanup now snapshots theme and favorites after auth confirms there is no session, instead of deleting them because that document was never classified.
- 2878e60: Fix Slack previews of platform links showing a broken Speakeasy image. The preview now uses the opaque sticker logo, which Slack can decode and which stays visible in dark mode.

## 0.130.0

### Minor Changes

- cd0189b: The Access Hub is now an organization-wide page at `/<org>/access-hub`, listed in the organization sidebar under Secure for anyone holding `workload:read` or `workload:write`. Old project URLs, including a trusted platform's page, redirect there. The `workloadIdentities` API no longer needs a project when called from a dashboard session, which reads and writes the organization tier; API-key callers still name a project, and `project_scoped` requires one.
- a2f90fc: Allowed access in the Access Hub can now be edited. Each machine on a platform's page has an Edit action that opens the access form prefilled, where you can change the machine's label, tags and assigned agent. The subject and its match kind stay fixed once access is allowed. Reassigning the agent also applies to the same subject's access at the other tier, since that assignment is shared. Each edit is recorded in the audit log with the machine's state before and after.
- 53ed86a: A trusted platform in the Access Hub can now be edited. The platform page has an Edit action that opens the registration form prefilled, where you can change the platform's name, description, tags and JWKS URI. The issuer URL and the wildcard admission setting stay fixed once a platform is registered. Each edit is recorded in the audit log with the platform's state before and after.
- 1f7f43a: Findings from MCP tool calls can now be revealed. Findings recorded before this change show "Evidence not stored" instead of an error.
- d4567e4: Cross App Access readiness now reflects what identity chaining exchanges observe. A confirmed server reads Verified once an exchange succeeds, returns to Not confirmed when Okta rejects the target, and reads Not working when Okta refuses the scopes or the agent app's authentication, or the server's authorization server refuses Okta's assertion. A confirmation whose issuer URL does not match the server's authorization server now reads Not working until the mismatch is corrected, including existing confirmations and rows with an earlier successful exchange. Result changes are recorded in the audit log as okta-resource-connection:observe, and confirming again clears an earlier result.

### Patch Changes

- a566fab: The Access Hub reads more plainly. The page opens with a one-line summary of what it is for, and each platform card shows only its name, description (or issuer URL) and tags. On a platform's page the issuer and keys URLs sit on labeled lines of their own, machine tags get their own column, and the machines table shows ten rows a page. Allowing a machine is now "Allow access", withdrawing one is now "Remove", and "Stop trusting" moves out of the header into a danger-zone section below the machines.
- 8d48ab4: The IDP and SSO page now has an Identity providers tab in place of Enterprise Managed Auth, since providers such as Okta are connected first and Enterprise Managed Auth is one use of the connection. On the Okta page the Setup tab keeps only the connection checklist, and the Enterprise Managed Auth steps (register the agent, connect it to servers) moved to the Cross App Access tab above the server readiness table.
- b74ea45: Organization administrators with an Okta connection can list MCP servers suggested from their synced Okta applications, based on the catalog Okta mapping, and dismiss or restore each suggestion. Suggestions flag app instances whose sign-on mode does not support Cross App Access and mark servers the organization already runs. Gated by the okta-connections rollout.
- d66209e: Suggest catalog MCP servers from the Okta applications snapshot on the Okta Applications tab, with add, dismiss, and restore actions.
- ce4f3bd: Remove the redundant "Skip for now" button from the catalog install's Guardrails step; switching the recommended policy off and adding the server already installs it without one.
- d8f2d7b: Choosing scopes for a manually configured identity provider client is now a multi-select. It lists the scopes the server and provider advertise, and a scope that is not listed can still be typed in and added.
- 4ee99fd: Organizations that staff have enabled for Tailscale private access can use it on any plan, instead of the dashboard warning that private access is no longer enabled after a move off Enterprise. Enterprise organizations without the feature are now pointed to support.
- dfe104d: Onboarding use cases and playbooks in the admin dashboard. Staff create use cases and playbooks on a new Use Cases & Playbooks page: a playbook is ordered top-level steps that belong to a use case, shared and possibly its default, or to one customer, never both, and every playbook is checked for prerequisites. An organization's Overview page shows its assigned playbook and links to the page scoped to that organization, where staff write it a playbook of its own or assign it a shared one, refused when the recorded stack does not support a step. A shared playbook is a template: assigning it gives the organization a copy of its own, so later edits to the shared playbook never reach an organization already on it. The onboarding survey assigns a use case's default playbook and the customer setup wizard walks the assigned one. The preset selection editor and its Admin API are gone, the Admin MCP diagnostics tool reports the assigned playbook instead, and the Admin MCP's onboarding write proposal assigns a playbook, by ID or by use case, in place of setting task visibility. Enable it with the `assign_organization_onboarding_playbook` write operation.
- a49b065: Onboarding stack and step catalog in the admin dashboard. Staff record an organization's stack, meaning the vendors it uses with the organizational plan it is on for each and its device management, on the organization's Overview page; the vendor, plan and product lists come from the support matrix catalog, which now carries plans and files every product under its real vendor. Setup steps can nest one level under a group, whose status follows its cards: observability in other platforms and MCP distribution become groups over their cards. The catalog is mirrored into the database at start-up and shown read-only on a new Steps page, where a prerequisite links to its own row.

## 0.129.0

### Minor Changes

- 8adb1c6: Show and edit a remote identity provider's scope override, warn wherever a client's scopes are edited that the override makes them inert, and let platform admins see, toggle and migrate remote session clients that run in compatibility mode with the legacy callback URL.
- 0119db3: Add an Organization values card to the Device Agent Setup tab with copy buttons for `org_slug` and `org_token`, so admins can get both without opening a platform walkthrough. Once an agent token exists, the button to mint one now reads "Re-generate token" and creates an additional token instead of rotating: tokens already deployed to devices keep working until they are revoked under Settings → API Keys.
- c5bf7c0: Add a Ranked chart type to Explore: whole-window results drawn as the horizontal bars used on MCP & Tools, one bar per group, largest first, ranked by the ordered measure.
- 1afaeeb: Risk Events and Watchdog show findings from MCP tool calls with their server, tool, outcome and user instead of an untitled session.
- c52d7b8: Let admins configure MCP-scoped guardrails where servers are created and edited: an opt-in Guardrails section when adding a remote or tunneled server, a skippable Guardrails step in the catalog install, and a Guardrails tab on the MCP server page listing scoped and inherited policies and recent risk events. Gated behind the MCP-scoped policies flag.
- e0aa320: MCP-scoped risk policies can now target Gram's built-in Platform MCP toolsets and their tools.
- b0e113c: Add an MCP server filter with per-server finding counts to Risk Events and Watchdog, a Server group-by mode and server/tool line on Watchdog signals, and show the tool and enforcement outcome on Risk Events rows. Gated behind the MCP-scoped policies flag, except the MCP server filter now being pinned on Risk Events.

### Patch Changes

- 053f3be: The Access Hub's forms and lists read more easily. Registering a platform and allowing a machine now open in a side pane instead of a dialog, and the machine pane admits under the platform whose page opened it rather than asking for an issuer. Both lists gain a full-width search in place of tag buttons, so a platform or machine is found by typing part of its name, URL, subject, label, tag or agent. Withdrawing a machine or stopping trust in a platform now asks the operator to type the subject or issuer URL first, and says what the action does and does not revoke. The platform tab is renamed Custom, the organization badge and Admitted by column are gone now that platforms are organization-wide, and a machine's label leads its row.
- 3aec030: MCP server settings no longer show an attached identity provider as missing when the platform catalog is large. The identity provider picker now searches on the server and loads more on demand, and the issuer listing accepts `search` and `upstream_host` filters.
- 4d02f1b: The Identity provider menu on remote MCP server settings is searchable and lists each tier (project, organization, platform) with its own "more" row, so every provider can be picked however large the platform catalog grows. The Remote Identity Providers page lists the organization's own providers in full and pages the platform catalog separately. Both issuer listings accept a `tier` filter.
- 053f3be: Registering a workload issuer no longer asks whether wildcard admission is allowed. The contract defaults it to on, and the admit dialog states the consequence where a wildcard is actually written instead — naming the subjects the rule admits and the agent they would inherit. Whether a wildcard is sound is a judgement about the operator's own platform, and it is better served at the point of decision than by a setup-time question asked before they have a rule in mind. The issuer field remains in the API, where clearing it still makes every wildcard rule under that issuer inert immediately.
- 68b61fb: Organization admins can save the device agent fleet configuration again after a Speakeasy administrator has set the update channel or blocked versions. Saving previously failed with "update_channel can only be set by a platform administrator".
- 053f3be: Admitting a workload is now a single field. Neither dialog asks about wildcards: registering an issuer no longer offers a permission switch, and admitting a subject no longer offers a Match control. A subject ending in `*` is a wildcard rule, anything else is exact, and the dialog states what a wildcard would admit — which subjects, and the agent each would inherit — at the point it is written. Lossless, because an exact subject may never contain a `*`, so there is no value this could misread. Where an issuer has wildcard admission turned off, a rule stating one is refused with the reason under the field.
- 7e67148: MCP-scoped risk policies now support flag and block actions only. The policy editor prevents unsupported actions before save.
- bebb567: Private network cleanup keeps retrying through longer outages, and shows "Cleanup blocked" with next steps when Tailscale rejects the saved OAuth client instead of staying on "Cleaning up" indefinitely.
- e8e8f96: Gram now works end to end on extra platform hosts such as `ai.speakeasy.com`. Platform MCP advertises, issues, and accepts tokens for the host it is used on. The MCP install page login, the Stripe billing portal, and Polar checkout return to that host. Tunneled MCP agent setup shows the real tunnel gateway, the explore demo link stays on the current host, and the custom domain CNAME fallback points at the right target.
- b385d01: More of Gram now follows the platform host you use it on, such as `ai.speakeasy.com`. Stripe Checkout returns you to the host you started on. Slack unfurls dashboard links on every platform host, and new Slack apps register all first-party hosts as unfurl domains. Agent setup copy (OTLP endpoints and domain allowlists) names the host you are on, and allowlists keep `app.getgram.ai` where plugin hooks and the device agent still send.
- 61161fd: Risk Events now keeps showing findings from disabled policies, marked inactive, so turning a policy off no longer empties the page. Findings from MCP-scoped policies now always appear, including locally.
- a9660cf: Add Observability plugin credential rotation. Organization admins can mint a replacement hooks-scoped ingest key from the Plugins page, choosing whether the previous key is revoked immediately or kept valid for a 7-day grace window, without re-downloading the plugin or deleting keys on the Keys page. Rotation republishes the marketplace's observability plugin when the organization is eligible, and leaves consumer MCP keys untouched.
- 5e3fd6b: Remote MCP servers that clients connect to directly can be saved without first passing the connectivity check, since those servers are often unreachable from our infrastructure.
- 053f3be: Allowed machines can carry tags. The Allow a machine pane takes optional tags, stored on the admission with the same limits as a trusted platform's tags, and the platform page shows them under each machine. Searching and filtering by tag will follow.
- 053f3be: Trusted platforms in the Access Hub can carry a description. Registering a platform takes an optional description of up to 500 characters, and each platform card shows it in place of the issuer URL, which moves down beside the signing keys. A URL rarely tells an administrator which platform they are looking at; a sentence in their own words does.

## 0.128.0

### Minor Changes

- ecf54b8: Choose when a Slack assistant replies: only when @-mentioned, when @-mentioned and then for the rest of that thread, or to any message in its channels. Slack setup asks this in plain terms, and it can be changed later from the chat or the trigger settings. An assistant following a thread can step out once it is no longer needed, and an @-mention brings it back caught up on what it missed. It never replies to its own messages, and when it starts a new thread it can keep the replies in its current conversation.
- 7181521: A grant made directly to a person for a specific resource now outranks a block they inherit from a role or from everyone. Administrators can block an MCP server for a role, including a directory-synced one, and still give individual members of that role access to it by name without changing role membership. A person's own blocks still apply, grants covering every resource do not outrank blocks, and agent grants never outrank blocks. The rule applies to every blockable permission (the organization, projects, MCP servers, environments, skills, plugins, and workloads). `access.listGrants` now reports each scope's `direct_selectors`, and the MCP server access page shows who keeps access through their own rules before a role or everyone is removed from a server.
- 679c03b: Redesign how a remote MCP server's User Identity client is shown and changed. A connected client reads as "Connected" with how many people are signed in and its scopes, plus an Advanced link to the client. Clearing it offers an existing client, Auto-Configure or Manual credentials. Auto-Configure can choose between CIMD and DCR when the provider supports both, Manual can set scopes, and replacing a client asks first because everyone has to sign in again.

### Patch Changes

- 35621c4: Set the command palette's intent-resolved verbs apart under an "Actions" heading, and run reversible ones on the first Enter with an Undo in the toast. Only actions that cannot be undone, such as publishing the plugin marketplace, still ask for a second Enter.
- 679c03b: Add `remoteSessions.count`, which returns how many distinct people hold a live session through one remote session client. The dashboard's User Identity row will use it to show how many people are signed in.
- 0fb637f: Show members who hold a role through a directory role mapping on the Team page, the Roles & Permissions page, role filters, and role member counts. Members now report mapped roles in a separate `directory_role_ids` field, and the Team page marks them as coming from the directory because they cannot be removed there.
- 7fef8b5: Enable hook fail-open during control-plane outages for newly created organizations. Existing organization settings and explicit fail-closed choices are preserved.
- 679c03b: `remoteSessions.commitServerIdentityConfiguration` accepts an optional `registration_method` in auto client mode. `cimd`, the default, prefers a Client ID Metadata Document and falls back to dynamic client registration; `dcr` always registers dynamically.
- f143e71: An MCP-scoped risk policy no longer requires at least one tool per selected server. An empty tool list (or unchecking every tool in the dashboard scope picker) is now normalized to "every tool on this server," matching what happens when no tool selection is made at all, instead of being rejected or silently dropping the server from the policy's scope.
- f143e71: Fix the MCP scope picker losing focus on the server a user just deselected, jumping to whichever server happens to be first in the list instead. This made it look like individual tools could no longer be picked after unchecking a server with many tools.
- 0be1824: Okta setup checklist: order the public-key steps the way the Okta console requires (save the key URL first, then switch client authentication), list the required API scopes and admin roles one per line, submit the client ID from its checklist step instead of a separate section, and make the group headings easier to see.
- 2aa7341: Use a tunneled server's saved resource identifier as the audience of signed caller assertions. When the setting is empty, use `tunneled-mcp-server:<ID>`. Preserve trailing slashes and escaped characters when saving the identifier, and explain the audience setting in the dashboard. Show the organization ID that caller assertions carry in `organization_id` on tunneled MCP server settings.

## 0.127.0

### Minor Changes

- 7f9ba34: Show observed public versus private traffic in an MCP server's or gateway's Network access panel, so admins can check which route clients still use before switching to private only or back to public.
  
  Each resolved inbound MCP request to a hosted, remote, tunneled or stored gateway endpoint now writes one `mcp_network_request` telemetry log carrying the server id and network surface. Rows carry no tool URN, so they never count as tool calls. A new `mcp_network_traffic_hourly_summaries` table keeps hourly totals for 90 days, and `telemetry.getMcpNetworkTraffic` returns zero-filled hourly points for a 24h or 7d window plus the last time each route was seen. Counts only cover requests observed while telemetry logs are enabled, and the panel says so.

### Patch Changes

- 5d1d293: The Inspect Connect button no longer opens a first-party route that returns not found. Connect is offered only for issuer-gated servers on a Gram-hosted address; other servers point at authentication settings.

## 0.126.0

### Minor Changes

- 8636862: Add the Workload Identities page: trust an external issuer, admit the subjects it asserts, and assign the agent each admitted workload inherits its policy from. Admitting a subject and assigning its agent happen in one action, and withdrawing an issuer withdraws the subjects admitted under it. Wildcard admission is offered only where the issuer permits it, and a rule that would match nothing — a `*` in an exact subject, a missing or misplaced terminator, a stem ending in whitespace — is flagged next to the field in the destructive color rather than refused on submit. Issuer and JWKS URLs are checked against the server's https and fully-qualified-domain rules before submit. Only active agents are offered, since a suspended or revoked one contributes no policy, and an organization whose agents are all inactive is told to reactivate one rather than create another. The page stays usable where agent management is not rolled out: the agent lookup returns `404` there, so listing and withdrawing still work and only the admit action is disabled, with the reason. `workload:read` to view, `workload:write` to change.
- d621b76: The setup board now has a single "Set up identity provider" task with three steps: verify a domain, connect single sign-on, and sync the directory. The separate "Verify your domain" task, and the legacy "Connect identity provider" and "Set up directory sync" tasks, are gone, so nothing on the board is blocked behind another identity task. The security onboarding preset and the demo organization show the combined task. The single sign-on step stays disabled until a domain is verified, and a blocked portal popup now shows an error on every step.
- 3552233: Allow risk policies to target selected MCP servers, gateways, and tools while restricting those policies to tool traffic.
- e251e57: Add User, Agent, and No Identity modes for Remote MCP servers, including identity selection during creation, managed Authorization credentials, and editable Remote Identity Provider setup.
- 4769ce6: Manage directory role mappings on the IDP and SSO page. Every directory group is listed with its own role picker, unmapped groups first, and picking a role saves it. Attribute values are available as a collapsed fallback, and "Create role…" opens the role editor and maps the new role on return. The role editor no longer fails when the agents service is unavailable, the active navigation item drops its box border, and Team rows no longer show the killswitch status icon.
- 8a4657e: Add organization Slack workspace authorization. Organization administrators can connect and disconnect multiple workspaces from Identity; connecting a listed workspace again reauthorizes it. Credentials remain encrypted and workspace changes are audited. Shared Explore Demo shows read-only workspace history. Directory sync and identity mapping are not included.
- 662c2d9: Sync organization Slack directories after connection or on an administrator's request. Show workspace sync history, member counts, and a searchable read-only directory across workspaces. Complete snapshots preserve identity mappings and retained members; failed fetches leave the prior directory intact.
  
  Shared Explore Demo shows saved directories without allowing sync. Disconnecting a workspace deletes its synced members. Connected workspaces sync every 30 minutes, refreshing rotating Slack tokens as needed, and admins can still sync now.
- 0d17f90: Let organization administrators map Slack memberships to existing personnel from an inline picker, reassign or remove mappings, and review directory changes without granting new permissions. Syncs map members whose email matches exactly one person.
  
  The shared demo shows synthetic mappings with read-only controls. Disconnecting a workspace removes its mappings.

### Patch Changes

- c4e433b: Serve the full product on extra first-party hosts listed in `GRAM_PLATFORM_HOSTS` (such as `ai.speakeasy.com`) alongside the server URL's host. Login started on such a host calls back and lands on that same host, and the dashboard reports telemetry for `ai.speakeasy.com` to the production projects.
- ada7519: Make API key scopes readable at a glance. Creating a key now opens in a side pane rather than a modal, so the form is no longer boxed in by a fixed height, and each scope is a card that leads with the integration it exists for — calling MCP servers at runtime, setup automation, plugin telemetry, device agent rollout — with its exact grants and exclusions one click away instead of crowding the page. The descriptions were also corrected against what the API enforces: a Consumer key does not reach the toolsets service, a Producer key covers everything a Consumer key can do, and the Agent key's setup instructions are now separate from its permissions. The Chat scope is no longer offered, since nothing is provisioned against it any more; keys that already carry it keep working. The project binding list is now alphabetical rather than newest-first.
- 068e1bf: Configure Remote MCP server identity through one atomic provider and client setup operation.
- 52cbebd: Rank command palette (⌘K) results by intent. On every keystroke the palette sends the typed text and a short list of prefiltered candidates to `launcher.judge`, re-orders the list from Jev's probability distributions, and shows a green ↵ on the top row when the intent is settled. Jev can also pick a verb per row: open, enable or disable an MCP server, or publish the plugin marketplace; mutating verbs always require a second Enter inside the palette. Without a resolvable OpenRouter key the palette behaves as before.
- c5b9863: Let organization admins turn off the device agent's Shadow AI scan from the fleet configuration.
- d192f03: Add management API and SDK operations to prepare, inspect, and unlink downstream identity-chaining client registrations with explicit grant evidence and generation checks. Readiness fails closed on missing grant evidence, and uncertain registration persistence requires reconciliation rather than replay.
- 1bae108: Gate the MCP scope picker in the risk policy editor behind the `gram-mcp-scoped-policies` rollout flag. Policies that already have an MCP scope keep the picker.
- 35060d1: Protect active identity-chaining bindings during issuer lifecycle changes. Block unsafe issuer deletion and consolidation, and show binding counts and explicit unlinking guidance in the dashboard and admin migration review.
- bcc9952: In the MCP scope picker for risk policies, unchecking "All MCP servers" now clears the selection, and tools can be picked on a server that is not yet in scope.
- 0e155d1: Make the setup wizard the only onboarding view at /setup, and derive the tasks it walks from the onboarding survey result recorded through a new submitOnboardingSurvey endpoint. Onboarding presets and setup cards are each defined in one registry.
- 1edb857: Add the latest OpenRouter models to the playground, chat, and assistant model pickers: Claude Opus 5.5, Claude Fable 5.1, GPT-6 Astra, GPT-6 Sol, GPT-6 Luna, Gemini 3.8 Flash, DeepSeek V4.1 Flash, Grok 4.7, Qwen3.8 Max, Qwen3.8 Flash, GLM-5.3, and Kimi K3.
- 632cdc4: Show mapped Slack workspace accounts under Work identities on a person's Accounts & devices page. Employees can read their own mappings and contact an administrator for corrections. Organization administrators can review an active person's exact membership in the organization directory. Reads require a browser session and active membership; mappings grant no additional permissions.

## 0.125.0

### Minor Changes

- 0dd4657: Platform admins get a Support Coverage page under Platform Admin that compares integration-method capability coverage across Claude Chat, Claude Code, Cowork, Cursor, Codex, and other recognized agents. It shows 30-day aggregate telemetry and current device-agent health for the organization, and reports evidence that is loading, unavailable, or unknown as such rather than as zero coverage. The `telemetry.query` endpoint gains an optional `include_dimension_values` flag, defaulting to true, so callers that only need aggregates can omit per-row dimension values.
- 3884bcb: Shadow AI tools open onto the people who run them. A new `access.listAIDetectionUsers` read expands one detected tool into the enrolled users it was found for, each with their devices, signals, versions and first and last sightings, with linked alias emails folded to one person. On the Harnesses, Assistants and Local Models tabs, opening a row now shows that list, the identity page's Shadow AI table turned around; each user links to their identity page. Access decisions move to the row's context menu and a button on the tool page.

### Patch Changes

- ee613dc: Preserve onboarding task visibility and verified completion across guided setup, and support focused identity, marketplace, logging, and traffic tasks without changing existing task selections.

## 0.124.0

### Minor Changes

- 1c9ceab: Jump into a project from Cmd+K. The palette now carries a Projects group that matches on a project's name, slug, or id — offered from the moment the palette opens at the organization level, where picking a project is its main job, and once you start typing inside a project, where it doubles as the fastest way to switch.

### Patch Changes

- 85734c6: Load delegable API key permissions for all of an agent's MCP servers in one request instead of one per server, so the create API key dialog no longer fails with lock timeouts on agents with many servers.
- fce61bb: Serialize project-bound agent creation with project deletion. Show the agent creation empty state when a project has no visible agents, and align settings headings with their visible controls.

## 0.123.0

### Minor Changes

- 36cee24: Create agent keys with a server-scoped permission wizard and manage agent access to MCP servers.
- 5757d84: Show agent identities and their attached upstream accounts in session management.
- 6efa45c: Adds the Okta page to organization settings: the connection card with the console checklist, client ID and verification steps, the applications snapshot with on-demand sync, and the Cross App Access readiness checklist with bulk confirmation.
- 1768893: Offer permission-aware Platform MCP setup and task prompts to non-admin members from MCP troubleshooting, skill workflows, Plugins and organisation home.
- 40279e9: Organizations now verify a domain before setting up single sign-on. WorkOS refuses to start an SSO connection until a domain is verified, so the IdP and SSO page gains a Domain verification card that opens the WorkOS Admin Portal. Once verified, the card lists every verified domain, because SSO only applies to users on those domains. Until a domain is verified, the Single Sign-On and Directory Sync cards are dimmed, their Configure buttons are disabled, and an amber warning explains why. The setup board adds a "Verify your domain" task that the identity provider task now depends on. Organizations that already have an active SSO connection are treated as verified and are not blocked.
  
  The verified domains are kept in sync from WorkOS events: `organization_domain.verified` adds a domain, `organization_domain.deleted` removes one, and `organization.created` / `organization.updated` replace the list from the organization's full domain set. Onboarding status reports `domain_verified` and `verified_domains`.
- 11c951b: Scope agent MCP credentials to live delegable access, support agent-owned upstream account bindings, and preserve agent identity in sessions and usage views.
- 8794f71: MCP servers can select an existing organization- or project-owned user session issuer during creation or from authentication settings. Interactive creation prefers a sole organization issuer, requires a choice when several exist, and keeps project-specific issuer creation as an explicit fallback. Organization-owned issuer settings remain read-only from project pages.
- 391d796: Open your own profile from the sidebar account menu. The avatar and name in the sidebar footer are now the menu's only trigger — the separate dots button is gone — and the menu carries a "View user profile" item that opens your identity page. The item appears only for readers who can open that page.

### Patch Changes

- 8df3dad: Agent API keys can now poll `agent.getPlugins` when the agent holds the new `org:device_agent_sync` grant. The response includes the agent's principal, and plugins resolve for the agent, its roles, and the org wildcard. Adds the agent-runtime-safe `org:device_agent_sync` and `org:hooks_ingest` scopes in registry and delegated-policy version 2.
- e23ba04: Adds audit feed phrases for Cross App Access readiness confirmations and resets.
- 5db7eef: Dashboard pages scroll with the browser's own scrollbar. The page header, mode switcher, and assistant composer stay pinned with `position: sticky` / `fixed` instead of living inside an inner `overflow-y: auto` container.
- de55aca: Allow MCP gateways to use private network ingress from their dashboard settings.
- 6efa45c: Make the applications list footer an explicit, centered expand/collapse button and keep empty snapshots within their container. Correct Okta admin-console links and verification guidance without presenting unrelated edits as verification times. Describe an existing Okta connection without prompting the admin to connect again. Group Cross App Access configuration into compact labelled rows with consistent spacing, aligned copy controls, and quieter confirmation metadata. Long values remain available in full on hover and copy without breaking the table layout. Correct small copy-button padding and accessible labels. Highlight the entire copied value line when its copy button is hovered or keyboard-focused.
  
  Distinguish saved Cross App Access confirmations from actual Okta connections. Guide admins to review and reuse existing connections before creating new ones, edit saved settings without clearing them first, and recover cleared confirmations with Undo while staying on the page. Preserve recorded application references when editing without a replacement. Vertically center Cross App Access row content alongside the multi-line Okta configuration.
  
  Link issuer-URL guidance directly to Okta Applications and include the Resource Server → Cross App Access navigation path, distinguishing Issuer URL from Okta’s separate Audience/tenant ID.
  
  Clarify that saved confirmations do not verify Okta configuration or access, without implying that Okta has no connection API.
  
  Complete the Connect checklist from existing authentication and API-read verification results. Distinguish unchecked steps from those needing attention, and show fully verified setup as six of six complete without claiming specific Okta role assignments were inspected.
  
  Simplify setup, application updates, and Cross App Access wording for organization administrators. Explain permissions and token protection, retain exact Okta field names, and distinguish unverified settings from successful access checks.
  
  Organize Enterprise Managed Auth under Team → IDP and SSO, separate from employee single sign-on. Add a provider overview and an Okta workspace for Setup, Applications, and Cross App Access and independent provider-specific setup flows.
  
  Clarify that the AI Agent setup registers Speakeasy in Okta rather than creating a Speakeasy assistant. Restrict Okta console links to HTTPS on supported tenant domains, keep Undo independent across upstream issuer identities, and use consistent application-update labels. Strengthen checklist evidence, provider delegation, and tab navigation regression coverage.
  
  Keep initial Okta onboarding focused on adding the organization URL. Hide workspace tabs, setup progress, and Cross App Access instructions until a connection exists, and offer only the custom-app creation path until catalog availability is verified.
  
  Move the AI agent ID fields and Save action into the agent-creation checklist step, preserving draft edits when collapsed and opening the step for existing agent setup links.
  
  Replace obsolete agent Delegations instructions with the current registration, permanent user-access app binding, Client registration, User access, and Resource connections sequence. Explicitly distinguish the API Services management credential from agent authentication, require separate runtime configuration before activation, and clarify that recorded IDs do not provision or verify delegated access.
  
  Replace the non-actionable agent registration checklist with optional existing-agent ID recording. State that this setup does not connect agent authentication, and remove prompts to configure unsupported client registration or user access settings.
- 6efa45c: Show seven applications initially with expand and collapse controls. Clarify Okta setup next steps and verification recovery, validate client IDs before submission, and preserve unfinished Cross App Access confirmations for retry after partial failures.
- 6efa45c: Splits the Okta AI agent setup into separate checklist steps, ending with setting up a first Cross App Access connection. Speakeasy now ticks the linked app steps from the applications sync, flags a linked app that is inactive or has nobody assigned, and collapses the checklist once setup is complete. The checklist moves above the connection details.
  
  The checklist item `key` is now an enumerated value in the API. The Okta settings code is reorganized by tab with no change in behavior, and links to settings URLs that were never released are removed.
- 6efa45c: Okta readiness dashboard: gate the applications snapshot on a clean verification and explain a degraded connection inline, scroll to the connection card after verifying, show when a degraded check ran, confirm before resetting a Cross App Access confirmation, surface confirmed rows under the Needs action filter, fit the readiness table at 1440px, disambiguate duplicate app instances, say Speakeasy consistently in the console checklist, move Sync now feedback to a toast, and fold the Okta page into the Identity page as concern tabs (`identity?tab=sso|provider|applications|cross-app-access`; `/okta` and `identity?tab=okta` redirect there) with a vendor-neutral provider picker. The console checklist is now two groups, Connect and Cross App Access setup, with the steps a verification can observe ticked automatically, the per-app steps left to the Cross App Access tab, and the agent credential step deferred until the token exchange consumes it.
- 7ce576e: Open your identity overview by clicking your name inside the sidebar account menu.
- 9a08893: Risk Events can be filtered by MCP server, and findings from MCP tool calls now show up there with their server, tool and enforcement outcome even when no chat is attached.
- 1d2bc0f: Watchdog evidence cards can now show the message behind a finding. In the signal drawer, a chevron after each card's session title shows the full message the finding was flagged in, clicking the title opens the session transcript scrolled to that finding, and a link opens the session in Agent Sessions. Flagged secrets and PII stay masked in the expanded message. These controls only appear for users with the `chat:read` scope.

## 0.122.0

### Minor Changes

- ddc0c6c: Explore filters pick their values from what the dimension holds inside the window, with a count beside each, instead of being typed blind. A value that is not listed can still be typed.
- db02c08: Explore runs a query when you press Run: a run scans the dataset across its whole window, so nothing runs as a side effect of editing. The window opens on the last 24 hours, filters sit above the measures in the builder, and the results panel names the query it answers. Timeseries charts draw with a summary table beneath them; tables and number tiles draw the whole-window figures.
- a5c64f9: Add the Explore page (preview) to the Observability navigation, behind the `gram-explore` rollout flag: a query builder generated from the analytics catalog, so each dataset reconfigures the measures, filters, and breakdowns it offers.
- 85ad1d0: Add a metered-product spend breakdown endpoint and stacked billing chart for agent session storage, per-scanner risk scanning, and MCP egress. Show exact server-calculated estimates at current PAYG list prices with daily, weekly, monthly, cumulative, product, and date-range controls. Inference, credits, discounts, taxes, and billing adjustments are excluded; these ordinary-usage estimates are not invoices.
  
  Restrict spend estimates to PAYG organizations using server-owned availability. Other plans return `unsupported_plan`, empty products, and a `"0"` total without querying usage; the dashboard hides the entire spend section while retaining the ordinary usage explorer.
- 728a2bb: Label workload sessions on the MCP Sessions page. `userSessions.list` now returns a `workload` object for `workload:` subjects, with the workload issuer's name and URL, the external subject, the assigned agent and its state, and every admission (project or organization tier) currently letting the workload in. The dashboard marks these rows as workloads rather than people. The revoke dialog lists the controls that can stop a workload, from narrowest to widest, and shows which ones stop it from reconnecting. Revoking a workload session ends only that session: the workload can exchange a new token and reconnect.

### Patch Changes

- 7ea4e5b: Adds audit feed phrases for identity provider connection actions.
- df903af: Adds the audit feed phrase for identity provider applications sync requests.
- ac147cd: Link the cost breakdown chart to the table beneath it: rows carry their bar segment's swatch, hovering either one spotlights the other, and clicking a bar segment drills into that group without throwing away your scroll position. Retune the shared chart palette so the Costs and MCP & Tools boards read as one system, and give trend colours their own dark-mode steps.
- f8e5896: Open project links in their owning organization instead of combining the active organization with a project from another workspace.
- e9df905: Add an optional second step in Platform MCP setup for bringing existing remote MCP servers from Claude Code into Speakeasy management. The reviewed workflow verifies the agent's connection, requests informed discovery consent or a sanitized manual inventory, and prefers catalogue entries matched by endpoint or confirmed provider/name before using custom URLs. It confirms the destination and selected servers and reports each registration separately. Authentication stays in Speakeasy without migrating local credentials.
- 72128df: Include all PAYG metered prices in Checkout, preserve resumable billing setup, and apply trial conversion only after confirmed completion. Handle delayed completion and subscription deletion without losing inference-key conversion or post-checkout cleanup, preserve existing Checkout sessions, and show setup actions only to eligible users.
  
  Remove the obsolete platform-admin TUM contract controls and contract price estimator from the billing page.
  
  Show the PAYG risk scanning rate of $0.99 per million tokens scanned and MCP gateway egress rate of $20 per GiB alongside token management pricing.
  
  Place Payment beside PAYG pricing on wider screens and stack them on smaller screens. Prioritize payment setup and recovery above usage, keep healthy subscriptions usage-first, and retain the Organization eyebrow at the top of the billing page.
  
  Use Agent session storage as the billing product name and Stored sessions for usage labels and charts. Rename the Meter usage section to Usage without changing token-based metering or rates.
- 5ad2b81: AI integration syncs now stop retrying when the provider rejects the request outright (HTTP 400/401/403/404/422), show the provider's reason on the integration, and pause the schedule after repeated rejections instead of retrying forever. Chat analysis and skill efficacy judging retry transient model failures without failing the background task, and expected API responses such as permission denied or not found are no longer reported as frontend errors.
- d52b737: Add a structured Remote MCP `probeURL` endpoint with availability, authentication, invalid-response, and unreachable outcomes while retaining the deprecated `verifyURL` endpoint for compatibility.
- b5e9295: Restore the source management surfaces lost when Sources moved under MCP: source deletion, uploading a new OpenAPI version, the usage, format and deployment-error filters, failed-deployment signalling and row actions on the sources list; the activity panel, editable tools list, versions log and danger zone on the source page; public access, tunnel key rotation, live connections, resource identifier and setup snippets for tunneled servers; upstream URL and source name editing for remote servers; a cascading delete for source-backed servers; and legacy source URLs that resolve to the right page.
- 9059ae1: Allow staff to enable Tailscale private access for an organization from the admin feature controls without requiring a separate PostHog rollout flag.

## 0.121.1

### Patch Changes

- bba144d: Show the no-data state on a tool usage timeline whose every bucket is empty, rather than a labelled but blank chart, and stop the log detail sheet from holding the previous record's payload on screen while the next one is highlighted — one call's arguments could appear under another call's heading

## 0.121.0

### Minor Changes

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
- 8464d04: Add `private_key_jwt` authentication for remote OAuth token exchanges and refreshes. Remote session clients can select an attached organization JSON Web Key Set and configure whether signed client assertions use the issuer URL or token endpoint URL as their audience.

### Patch Changes

- 6f6ab02: Replace the admin trial extension action with Change end date. Operators can shorten or extend a running trial to any future UTC calendar date, with an audit record of the previous and new end dates. New and restarted trials still default to fourteen days.
- 0fecf64: Assign access challenge roles before resolving requests.
- 29b0b09: Reduce noisy failures from canceled guardrail workbench evaluations and limit oversized session replays. The workbench now reports when a session contains more messages than the replay can evaluate.
- 57312da: Grant marketplace repo collaborators admin access so platforms that gate marketplace setup on repository admin — such as Cursor's "Serve Marketplace From Cursor" — can be enabled without editing the repo on GitHub.
- 57312da: Report adding marketplace collaborators as "Collaborators added" instead of "Plugins published to GitHub" on the plugins list and plugin detail pages.
- 8fafae0: Remote session issuers can be bound to a tunneled MCP server, so Gram routes persisted issuer metadata refreshes and back-channel OAuth calls through the tunnel when the authorization server is unreachable from the public internet. That covers the whole back channel: the code exchange, token refresh, revocation, dynamic client registration, the issuer's JWK Set, and the userinfo and introspection calls that name a session's owner. Every issuer endpoint routed through the tunnel must be reachable from the same local origin as `TUNNEL_LOCAL_MCP_URL`; the agent pins tunneled requests to that origin while preserving their paths and queries. Discover by URL still uses Gram's direct egress; private issuer endpoints, including the DCR endpoint, can be entered manually in issuer settings. Platform admins can manage the binding from the issuer settings page; tunnel bindings and tunneled dynamic client registration remain platform-admin-only. Adding an MCP Catalogue server whose provider is already set up as a bound issuer is refused rather than registered over direct egress. Replacing a client registration the identity provider no longer recognizes also rides the binding, so a private provider's clients recover on their own instead of failing every login until an administrator re-registers them by hand.
- e116bae: The dashboard gains a Shadow AI section listing the AI tools running on an organization's devices, split into coding harnesses, assistants, and open model runners, with each tool's logo and its access decision. A new AI scan targets page shows the detection library behind it — built-in targets grouped by kind and collapsed by default, an organization's own targets above them — and lets an admin add a target by pasting its JSON or by fetching it from a URL.
- 4918df0: The Watchdog page now shows when risk analysis last ran: "Analyzing now", "Last analyzed 4m ago", or "No recent analysis". The same status is available as `risk.getAnalysisStatus` in the management API and as the `get_risk_analysis_status` Platform MCP tool.

## 0.120.0

### Minor Changes

- c7fa413: Surface the MCP catalog as a tab on the MCP page, next to MCP Servers, Sources and Deployments. The catalog keeps the same Add-from-catalog flow and now lives at `/mcp/catalog` rather than inside the add flow; `/catalog`, `/sources/add-from-catalog` and `/mcp/add/catalog` all redirect there, and "From the catalog" on the Add MCP server page still leads to it.
  
  Catalog entries are also searchable from the command palette, in an "MCP Catalog" group kept separate from the "MCP Servers" group so a third-party server you could add is never mistaken for one the project already runs. The group appears once you start typing, and selecting an entry opens its catalog page.
- 8710c79: Add incremental meter usage reporting for stored-message tokens, MCP ingress/egress bytes, and risk-scanning volume. The additive `usage.getMeterUsage` API returns exact integer daily totals and bounded facet breakdowns for UTC-midnight windows up to three calendar months. The API and dashboard report ordinary usage only; correction readings are excluded.
  
  The billing explorer now uses these readings while retaining independent contract-position and invoice estimates. Totals, daily averages, chart axes, and breakdown rows use compact KTok/MTok/BTok or binary KiB/MiB/GiB units, with full values available on hover. Project breakdowns show available project slugs consistently in charts and tables, falling back to IDs when unavailable. Switching breakdowns keeps the chart and legend synchronized, including transitions between total-only and stacked views. Reset sits beside the period controls and matches the Refresh button's sizing. API deployments must configure the dedicated `CLICKHOUSE_READ_*` connection with a SELECT-only reader before rollout; meter reporting never falls back to the writer connection.
  
  Insert-triggered materialized views maintain daily SummingMergeTree series without historical rebuilds. Queries sum unmerged increments and rank series in storage order with bounded top-six state. Duplicate deliveries count unless prevented by the producer or corrected out of band; raw-table replacement merges do not retract summary contributions. The single schema migration does not backfill existing readings, and no summary worker or publication privileges are required.

### Patch Changes

- f5fb216: Operators can start or restart an enterprise trial from the admin organization overview trial panel, including orgs that never trialled and expired trials that have not converted or been demoted.
- 8936131: Gateway server instructions are editable: the gateway settings tab gains an Instructions section, and the metaMcp update endpoint accepts `instructions` and `instructions_mode`. Custom text is appended to Gram's built-in drill-down guidance by default, or replaces it when the mode is set to replace. Gateways without custom text keep serving the built-in text.
- 1c632ce: Recover automatically from expired upstream dynamic client registrations. Remote session clients now record the expiry the identity provider reported at registration. When a provider stops recognizing a client (`invalid_client` on refresh), Gram confirms it against the token endpoint and re-registers the client in place at the identity provider's registration endpoint before the next login, revoking the sessions bound to the old client. Organization administrators can also rotate a client on demand from its settings page.

## 0.119.0

### Minor Changes

- 8b5b56f: Add rollout-gated Tailscale private network setup and hosted MCP server network access controls.

## 0.118.0

### Minor Changes

- 4147092: Setup's Enable logging step now says that an admin sees only their own agent sessions by default, and offers to create a Session Auditor role carrying chat:read and add the admin to it, so the Confirm traffic step can see the conversation an Anthropic inference hook delivers. Once traffic is confirmed, the step offers to take the role back off them again. Directory-synced organizations create the role and map it from a directory group instead.
- 67f9908: Move platform issuer management out of the dashboard to standalone admin, while preserving tenant issuer management and read-only access to inherited platform providers.
- cfe318b: Bring back the linear setup wizard at /setup/wizard, walking the board's cards in order, with a header button that swaps between the board and the wizard.

### Patch Changes

- e28870b: Expose standalone admin global issuer management and regenerate SDK metadata while preserving legacy internal SDK operation naming.
- e65573a: Stop policing the shape of an AI scan target config dir. Any path the device agent can resolve is accepted, including one written with a trailing slash such as `~/Library/Application Support/com.openai.chat/`.
- 6d2ded6: Show project names instead of project IDs when choosing MCP servers for a killswitch.
- 3606376: The risk policy create and update endpoints no longer accept the policy-level `message_types`, `scope_include`, and `scope_exempt` fields. New policies leave those legacy columns empty and updates carry stored values forward unchanged; scope through `detection_scopes` instead. The fields remain readable on a policy until the legacy scope migration folds them. The dashboard's secrets guide now scopes its default policy through a detection scope.
- 9ca6e44: The setup board gains a Set up LiteLLM card, hidden by default until a platform admin reveals it. Its page creates a LiteLLM instance in place, shows that instance's proxy environment, guardrail fragment, and verification requests exactly as the AI Integrations page does, and confirms traffic from the instance's connection diagnostics. LiteLLM guardrail events no longer count toward the other-platforms card.
- b2454d5: Setup wizard rail rows are no longer focusable or announced as buttons while a card's completion is settling.

## 0.117.0

### Minor Changes

- 2cdbf54: Add a "Set up Anthropic observability" card to organization setup that turns on Anthropic inference hooks, which capture ordinary Claude conversations rather than only the ones a coding agent has. Speakeasy mints the endpoint Claude posts each conversation to; the card walks an admin through Claude.ai's own inference hook settings in one pass — pasting the endpoint, switching Enforce verdicts on, starting the rollout in Shadow mode — and saves the signing secret Claude reveals. It confirms traffic from the conversations the hook delivers rather than from hook events, which an inference hook never produces. The webhook URL and signing secret controls are now shared with the integrations sheet instead of written twice. The marketplace, Cowork and Claude Code card keeps every section it had under the name "Set up Anthropic admin controls", and is hidden by default.
- 1f69b26: Reshape organization onboarding around outcomes. "Connect identity provider" and "Directory sync" merge into one "Set up identity provider" card; publishing the plugin marketplace becomes a section at the front of the cards that need it instead of a card of its own; Claude Code and Claude Cowork (which the device agent cannot reach) move into a new "Set up Anthropic observability" card and every other coding assistant into "Set up observability in other platforms"; and confirming traffic becomes the last section of both of those cards, filtered to the platforms each one covers. Claude Code and Claude Cowork each get a step of their own on the Anthropic card, with every platform's instructions laid out inline in its step instead of behind a sheet. The board is now the only way into setup: the linear wizard at /setup/wizard and the Wizard/Board switcher are gone, and that URL lands on the board.
- 20d276c: Edit an MCP server's access one scope at a time, from a single list. Each principal — everyone, a person, a role — gets a row showing whether it can connect, view and manage the server, and each of the three can be changed on its own. A role that reaches the server through an organization-wide rule can now be narrowed or closed for that one server without touching the role elsewhere. Taking connect away no longer takes view and manage with it.

### Patch Changes

- fd2c0c1: Remove the Beta badge from the Risk Events and Shadow MCP page headers. The sidebar entries for both pages dropped their Beta label earlier, so the page titles now match the navigation.

## 0.116.0

### Minor Changes

- 3b59a94: Add agent-safe runtime scope metadata and independent agent management capabilities to authorization APIs and custom roles.
- 82beb97: Add human-only direct policy CRUD for first-class agents with allow-only runtime-safe grants.
- 25d1e5f: Add human-only APIs and setup controls for creating and managing first-class agent principals.
- 5ee3df1: Add durable agent owner-loss handling and human-only transfer and reassignment APIs.
- 2a8a212: feat: manage the Shadow AI scan targets your device agents probe for from the Device Agent configuration tab
  
  Organization admins can add their own targets, switch a Speakeasy default off and back on, and edit or delete the targets they added, from a new section on the Device Agent Configuration tab. Targets are entered as tags: a comma, Enter, or Tab turns the typed text into a chip.
- 42ec185: Connect Anthropic inference hooks from organization settings without environment variables. Receive signed Anthropic Enterprise inference hooks, archive deduplicated conversation history, and enforce project security policies before inference.
- 08310ee: Allow disabling a project's observability plugin so it is omitted from the published marketplace and is not installed by the device agent. Marketplace settings changes are recorded in the audit log.
- 7df2aa5: Let users choose provider-hosted or Gram-hosted OAuth metadata and safely switch existing configurations after reviewing live discovery results.
- 56b3a81: Set up Platform MCP from headless mode instead of a separate settings page, and keep old `/platform-mcp` links working by redirecting them there.
- 762cce3: Issuer metadata discovery now probes every well-known candidate and merges same-issuer OpenID Connect and RFC 8414 documents, so fields a provider publishes only in one of them (`jwks_uri`, `claims_supported`, ID token signing algorithms) are captured. Discovery and refresh also record the issuer's userinfo and introspection endpoints, back-channel logout and RFC 9207 support, and keep every member of the merged documents; the create forms accept the same fields so an issuer created from a discovery result carries them immediately.
- fbf5d43: Manage killswitches from the Access tab of the person they restrict, instead of a separate organization-wide Killswitch screen. Listing, creating, editing, lifting and the full version history of a killswitch all happen on that person's page; team, connection and session entry points open it. The killswitch mark beside a person's name is now an icon whose hover text says what the state stops. The retired Killswitch addresses redirect: the roster to Identities, and a single killswitch to its subject's Access tab with that record open, so audit-log links still land on the exact record. A link onto a person opens the project and time period it was read from, rather than resetting to the default.
- 03f3311: Unify how MCP servers are added: every way in starts from the MCP page, with the catalog, remote and tunneled servers, and an Advanced group covering OpenAPI documents, functions, and building a server from a source the project already has. Remote servers must verify connectivity before they can be saved.
  
  Sources move under MCP rather than going away: a shelf at `/mcp/sources` and a page per source showing its file, the tools it produced, the deployments it is versioned by, and a download. Deploying a function now offers the flow that builds a server from it, scoped to the right project, instead of the dashboard root.
- 62c2b7d: Administer who can use an MCP server from the server's own Access page: grant people and roles, set what each one can do, and narrow a rule to particular tools or to tools carrying an annotation. Role authoring moves onto its own page, where permissions are picked from one searchable menu and narrowed on their own row.
- 4dc6bcd: Project settings now show the project's display name and slug, and project admins can update the display name.
  
  The new session-authenticated `projects.update` endpoint validates and audits display-name changes, and the dashboard updates its project cache after a successful rename.
- b2975df: Restore the Wizard/Board switcher on organization setup, bringing back the linear setup wizard at /setup/wizard alongside the board.
- 16760a4: Add project-scoped risk finding data exports that deliver new, non-excluded findings as privacy-safe OTLP log events without exposing matched content.

### Patch Changes

- 7c5f3b7: Allow API keys to be bound to an authorized project during creation, while keeping organization-wide keys as the default. Display project bindings separately from permission scopes.
- c1dce38: Gateway activity now hides members no longer on the gateway, hook-observed calls on a gateway URL classify as the gateway instead of shadow MCP, and the activity charts link to the tool logs and insights pages filtered to that gateway.
- de720fa: Keep Dashboard SDK product-feature contracts aligned with the standalone Admin API extraction.
- 60f17e8: Keep the Observability sidebar group open on identity pages, add a breadcrumb back to the roster from an identity, and even out cell sizes and spacing on the identity roster.
- 6699e08: Redirect to the login page after account-menu logout. Chromium never settles a fetch whose response includes Clear-Site-Data: "cache", so that directive is omitted. The page still navigates if logout rejects or stalls.
- 3c10720: Reorganize the MCP server Authentication settings into separate rows for session length, client access and connected services, and move the verified client catalog and your own allowed client URLs into one table.
- fc5aa7b: Replace the full-width organization setup banner at the top of every org page with a persistent "Finish organization setup" entry in the sidebar footer, and put the organization home headline on one line.
- c30bb11: Policy setup now saves message type selections as category detection scopes, preserving the scopes a policy's other categories relied on.
- 7ef5eb3: Show gated features on preview environments when a flag is missing from the dev PostHog project, while still honoring flags that are explicitly turned off.
- 825df72: Removed the legacy session-aware `/register` compatibility flow. Stale links now redirect directly to `/sign-up`.
- 27dada0: Restore the Cowork manual setup callout in organization onboarding.
- f3b7efa: Restore the grid/table view toggle on the MCP servers and sources lists and the plugin skills section, add a search box to the Environments page, and bring back the source page's MCP servers list, OpenAPI document and function manifest viewer, and function runtime and sizing details.
- 4e1fef3: Organization setup gets its "Enable logging" step back, in both the wizard and the board, with a single switch that turns on Enable Logs, Record Tool I/O, and Agent Session Capture together. The board marks the task done on its own once all three are on, and the wizard resumes past it. New organizations still start with the bundle enabled.
- 27dada0: Improve organization setup task ownership, support escalation, completion persistence, traffic verification, and responsive layout.
- 8c4d047: Preserve typed agent policy selectors in create and update request bodies and regenerate the dashboard API client contracts.
- 4257942: Highlight one category at a time in the Watchdog exposure bar by dimming the other slices on hover, and give Custom Rules its own color so no category reads as inactive grey.
- 4e1fef3: The organization home "enterprise rollout" card now opens the linear setup wizard it describes instead of the setup board.

## 0.115.0

### Minor Changes

- 32500ca: Add the feature-flagged multi-owner organization setup board and generated setup task SDK methods.

## 0.114.0

### Minor Changes

- f985a39: Attach a JSON Web Key Set to a remote session client. `remoteSessionClients` and `organizationRemoteSessionClients` each gain `attachKeySet` and `detachKeySet`, which set and clear the client's `json_web_key_set_id` behind the `customer_managed_encryption_keys` entitlement; the rest of client management stays ungated. The set must belong to the client's organization, a client that declares `private_key_jwt` cannot be left without one, and `jsonWebKeySets.delete` now refuses a set a live client still references, with `jsonWebKeySets.getDeletePreflight` reporting the clients that would block it.
- 1629347: Add contextual Killswitch status and actions to Team and MCP session surfaces, with safe member/server prefill and direct audit links.
- 0570bd9: Add project-scoped data export configuration under the organization Data navigation.
- 0809b17: Remove MCP collections. The `collections` service and its `/rpc/collections.*` endpoints are gone, along with the Collections pages and sidebar entry, the Publishing section on MCP server settings, the collection group panel in access grant rules, the "Catalog kind" filter on Sources, and the Collection origin label on catalog sources. Collection audit actions are no longer recorded or rendered. The backing tables and the `organization_mcp_collection_registry_id` column are dropped in a follow-up migration.
- 3cec1a4: Show organization-scoped Shadow AI detections on each employee identity's Connections page, including device counts, signals, detected versions, and first and last seen activity.
- fa05d58: Tunneled MCP source settings gain a Resource Identifier section for recording the server's RFC 9728 protected resource identifier, which routes user credentials to the server by exact match. Clearing the field unsets it. The creation form also accepts the identifier upfront, for operators who already know it.

### Patch Changes

- f284c2b: Data Exports now loads with a bounded number of requests for organizations with many projects.
- 2ac3d62: Keep Explore demo org reachable from the account menu after the trial welcome banner no longer shows it.
- aa0eddf: Stop reading and writing the collection registry link on external MCP attachments. `organization_mcp_collection_registry_id` no longer appears on deployment or catalog responses, is no longer accepted when adding an external MCP server, and is no longer copied when a deployment is cloned. Attachments that were published from a collection kept a null registry id; they still describe, but can no longer be redeployed. The column itself is dropped in a follow-up migration.
- 1014d72: Fix the "Explore demo org" item in the account menu doing nothing when clicked. Route helpers silently stubbed out `goTo` for absolute-path routes such as `/explore-demo`, so the click closed the menu and stayed on the current page. Absolute routes now navigate the same way every other route does.
- 38325d2: The gateway Activity section now labels its stat tiles and time series as dispatched calls, and when agents used the discovery tools without executing anything, the empty states say so instead of reporting no tool calls beside a populated gateway tool usage chart.
- b8d1eea: Show gateway activity on the Gateway Endpoint overview (usage scoped to the gateway, discovery funnel, calls by member) and activity markers on gateway cards in the MCP listing
- 9dbeb4e: Gateways can now add hosted MCP servers as members directly from the Add member picker; previously only servers that already had a standalone MCP server entry were offered. A gateway also no longer serves a hosted member whose MCP server is turned off. The detail sidebar's readiness and at-a-glance counts now update live when members change, instead of waiting for a reload.
- 12f11ca: Gateway endpoints: fix dashboard issues found in prod E2E testing. Deleting a tunneled MCP source no longer leaves its confirm dialog stuck on "Deleting…" — the mutation no longer blocks on refetching the just-deleted resource, so the dialog closes and navigates on success. The gateway add-member sheet no longer implies unproxied or slugless servers can be added: the copy is corrected and their Add button is disabled (the backend rejects them), while disabled servers can still be added but stay excluded from serving.
- b2defd1: Polish the gateway UX on the MCP listing and detail pages: gateway cards show their member servers' logos and a status dot consistent with server rows, the listing copy and table columns account for gateways, member management (reorder, add, remove) moves onto the Overview tab and the separate Members tab is removed (its URL redirects to overview), detail-page tab switches scroll back to the top, the gateway sidebar URL truncates instead of wrapping mid-token, absent MCP metadata no longer replays 404 requests on every remount, and team-access rows (gateways and MCP servers alike) click through to the Access page's pre-filled grant dialog — "No access" cells deep-link the specific missing scope. Clickable table rows across the dashboard now highlight more strongly on hover.
- 6793315: Add gateway telemetry query support: observability overview meta MCP filter, gateway usage endpoint (funnel + member breakdown), and gateway rows in MCP activity
- 54fdd25: Hosted (toolset-backed) MCP servers resolved through `mcp_endpoints` now derive their identity from the resolved endpoint and `mcp_servers` wrapper instead of the toolset columns. The well-known OAuth documents key the OAuth slug and resource URL on the endpoint the request arrived at; session mint accepts any issuer-gated `mcp_server_id` and builds the issuer URL from the server's primary endpoint, with `toolset_id` mints resolving to the wrapper when one exists; the install page takes publicness and security mode from the wrapper (the toolset's external OAuth reference remains the only toolset input) and the install URL from the endpoint; instance MCP URLs come from the wrapper's primary endpoint. Legacy toolset paths are unchanged for servers without a wrapper, and no toolset-backed wrappers exist in production yet, so no traffic changes on deploy.
- ec94eae: Add Identities as an org-level section: an index of every person and agent the organization has seen, whether or not they have an account here, and a page per identity gathering their access, usage, security, cost, devices and activity from every subsystem. Each tab answers its own question rather than repeating a list — tool calls carry their failure share, cost shows where the tokens went and what came from cache, activity plots the rhythm a row list cannot — and figures are ranked against peers for the same window, since a bare number cannot be read without one. Overview flags anyone working through a personal AI account rather than the team one.
  
  Person references across the dashboard link here, including the budgets tables, project home top-user cards, chat transcripts and killswitch detail; names on row-click surfaces are now real anchors, so they support cmd+click and copy-link. Employee Enrollment folds into the index and its old URL redirects.
  
  Also fixes shared chrome this surfaced: avatar tints follow the theme instead of always emitting light-theme values, and the sidebar's current page keeps its own marker so hovering elsewhere no longer hides where you are.
  
  The Usage tab filters by AI account class — all, team, or personal — so the work someone puts through a subscription the organization does not govern can be read on its own, and the choice rides in the URL. Linked accounts and managed devices carry their provider and platform marks, and ranked figures are written compactly so a ten-digit token count no longer overruns its column onto the bar beside it.
- f3375dc: Filter the Identities index by the things an administrator actually asks it: enrollment, how recently someone was last seen working, the agent coverage on their managed devices, the roles they hold, and the department and team their identity provider reports. Personal-account usage gains its own yes/no question, so the people holding an account the organization does not govern — and the people holding none — can each be read on their own.
  
  A filter only appears when the data behind it has something to say: an organization with no device integration connected sees no device filter, and one with no directory synced sees neither department nor team, rather than a control whose every option empties the table.
- ec94eae: Identity page widgets now honour the selected time range. The audit trail, authorization challenges and per-person shadow MCP servers were reading their whole history regardless of the picker, so a 7-day view could report 233 findings alongside a device's worth of activity from a year ago and give no sign the two were counted over different periods. `auditlogs.list`, `access.listChallenges` and `access.listShadowMCPInventoryServersForUser` take optional `from`/`to` bounds — half-open, and absent bounds still return the whole history for every existing caller — and the Overview, Activity, Access and Security tabs pass the window they are showing.
  
  Managed devices deliberately stay outside the range: it is the current MDM inventory rather than a stream of events, and a machine that has been quietly missing its agent for a month is exactly the one worth seeing. The panel and the Overview tile now say so instead of leaving the reader to assume the picker applied.
  
  Each widget also shows a skeleton shaped like what it is loading rather than its empty state, so a panel that has not answered yet no longer claims there is nothing to report, and the detail page keeps room below the last panel instead of ending flush with the viewport.
  
  A failed read is now told apart from a quiet window everywhere on these pages. Panels whose request errored say so and offer a retry instead of rendering "no roles assigned", "no managed device assigned" or "not enrolled" off data that never arrived, and the Cost and Usage tiles show a dash rather than `$0` when the metrics request fails or the identity carries no identifier the endpoint can key on. Two narrower cases go with it: an address claimed by more than one member no longer resolves to whichever came first, so the Access panels cannot show a stranger's roles; and the shadow-MCP lookup deduplicates and bounds the identifiers it sends, since an over-long list was rejected outright and read on screen as "no shadow servers".
  
  Audit actor names resolve through the reading organization's memberships rather than straight at the global directory, so an actor id that never belonged to the organization falls back to the stored value instead of naming someone from another tenant. Soft-deleted memberships still resolve — a departed member is exactly the actor whose name the feed is meant to keep.
  
  Retrying a failed panel now re-runs only the reads that actually failed. A query held behind a permission or a missing identifier never errors, but an explicit refetch runs it anyway, so a blanket retry could have asked for audit logs with no actor filter or for the viewer's own chats without `chat:read` and rendered either under the subject's name. A failed _refresh_ also keeps the rows it already had — those were really returned — and says above them that they are no longer current, rather than blanking a panel that still has something true to show. The Overview stat row picks up the dash treatment the Cost and Usage tiles already had.
  
  Identity links are gated on `org:read`, matching the page they lead to: previously an org reader lost the link while a project reader got one to a page they cannot open. Authorization challenges fall back to the Gram user id rather than the WorkOS one, which is what the authz engine records principals against — the WorkOS id matched nothing, so the panel reported a clean history for people who may not have one.
- 470d6d6: Give Platform MCP onboarding sheets a visible bottom gutter so the last card no longer sits flush against the sheet edge.
- 424d211: New organizations now have Enable Logs, Record Tool I/O, and Agent Session Capture on by default. Existing organizations are unchanged, and org admins can still turn the settings off.
- 81e2a93: Unify MCP slug availability across toolsets and mcp_endpoints into a single namespace per address scope. A shared check (spanning both `toolsets.mcp_slug` and `mcp_endpoints.slug`) now backs `toolsets.checkMCPSlugAvailability`, `mcpEndpoints.checkMcpEndpointSlugAvailability`, toolset MCP slug updates, and MCP endpoint create/update, so an endpoint can no longer be created with a slug a live hosted (toolset-backed) server still resolves under, and vice versa. Owner exclusions let a hosted server's mirrored address validate against itself. The dashboard endpoint-slug validation hook drops its second RPC now that the endpoint check covers both tables.
- 12b280d: The Watchdog page now explains the org risk score with an info tooltip: each signal's score is inherited from its policy, and the overall score weights the most severe signal, the average of the top signals, and the total number of findings rather than a plain average.

## 0.113.0

### Minor Changes

- b482d24: Custom domains now support apex/root domains, which cannot carry a CNAME record. The server advertises its static ingress IPs (new `GRAM_CUSTOM_DOMAIN_A_RECORDS` setting) through `domain.list`'s new `dns_config` field and a per-domain `suggested_record_type`, and the setup wizard offers A-record instructions with a CNAME/A toggle. DNS verification tolerates slow propagation: instead of failing fast on missing records, registration polls with capped backoff for up to 24 hours (under a row-scoped workflow identity) and "Check now" wakes the pending check immediately. Routing and health checks judge A-record setups against the configured ingress IPs (flagging stray A or AAAA records), and health emails name the record type that fits the domain.
  
  A default MCP server can now be staged while configuring the domain: `domain.register` creates the pending domain synchronously and returns it, the new `domain.listRootMcpServers` endpoint lists every eligible server in the organization, and `domain.setRootMcpEndpoint` accepts an `mcp_server_id` — attaching the server to the domain (creating its endpoint from the server slug) and mapping it to the root in one call, before DNS cuts over. Migrations from another MCP host can therefore configure everything up front and let cutover converge asynchronously.
  
  Reconciliation no longer marks a domain verified or activated without the TXT ownership proof, closing a path where settings updates could activate an unverified domain.
- 3497998: Default CIMD client admission to `open` for issuers that were never configured, instead of the internal `reporting` mode. No client that authenticates today stops authenticating: both modes admit every spec-valid client ID metadata document. What changes is that the resting policy is now a real, readable, operator-changeable value: new issuers are created as `open`, the settings page shows Open selected with its warning rather than nothing selected, and `presets` enforcement becomes something an operator opts into rather than a default anyone lands on.
  
  Catalog-gap measurement survives the change. An open-mode admission still computes what `presets` would have decided and records it on `cimd.admission.decisions`, under the new `admitted_open_not_listed` outcome for a client no rule covers.
  
  The custom client URL list now follows the unsaved selection in the admission mode field, so the URLs that `presets` enforces can be added before switching to it rather than after.
- 912e95b: Consolidate the billing page: pay-as-you-go organizations now get the same token usage view as enterprise (usage card, breakdown chart, details table) with the invoice estimate at its head, sections are ordered Usage → Inference caps → Plan → Billing notifications, and organizations with no recorded usage see an explicit empty state instead of a blank chart.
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
- 2ed1222: Collapse gateway auth setup into defaults: creating a meta MCP server mints its sign-in issuer, attaching a member binds its OAuth client to the gateway issuer, the Inspect tab diagnoses anonymous sessions, the member sheet links catalog install-and-attach, and Attach Provider stays available after the first provider
- d6604a5: Gateway Endpoints can now be created and managed from the dashboard, behind the `gram-gateway-endpoints` rollout flag. A gateway is one MCP endpoint fronting a curated set of MCP servers, so it appears in the MCP inventory alongside hosted and remote servers and gets its own detail page: Overview (canonical URL and member summary), Members (add, remove, reorder), Inspect, Clients and Sessions, and Settings (name, addresses including custom domains, authentication, delete). Creating one asks for a name and provisions a default address.
  
  Inspect reads the endpoint live over MCP and shows exactly what a client receives — the tool surface, the instructions sent on connect, the current `list_servers` state, and a `describe_server` drill-down — rather than anything derived from dashboard state. It connects as the signed-in user, so `userSessions.mint` accepts a `meta_mcp_server_id` target alongside the existing toolset and MCP-server ones; that arm requires the same `mcp:connect` permission the runtime gate enforces, so a caller whose grant is restricted to other resources cannot mint for a gateway. Where the endpoint serves the caller fewer members than are configured, the tab says so and why. Member status likewise reports only what the backend attests: hosted members are available, proxied members read unknown until the gateway runtime holds live upstream sessions.
- a90994d: Add the restricted organization Killswitch list, detail, and principal-first management flows.
- 17758ae: Organization admins can now manage JSON Web Key Sets from the Encryption Keys page: a new Signing Keys (JWKS) section lists an organization's key sets, a guided sheet creates one from a GCP KMS key, and each set's detail page shows its history, its published keys with activate / retire / revoke actions and a publish flow that re-points the backing key, and a settings tab for renaming and deleting the set. The `auditlogs.list` endpoint gains an optional repeated `subject_ids` filter so a resource's feed can include the child resources whose events name the child as the subject.
- ef765d4: New org-level Data > Event Feed page showing every OTel signal ingested through Gram: search and kind/source/name filters, a stacked logs-vs-spans volume chart, an infinite-scrolling event table, and a detail sheet with Parsed and Raw views.
- c13dd2d: Add a quarantine risk policy action that freezes an entire agent session on violation, with an org-admin release surface in the dashboard.
- 1e03370: Add list_my_sessions and continue_session platform-MCP tools: owner-scoped recall of captured coding-agent sessions as a redacted handoff digest, recorded as a chat_session:recall audit event with a lineage edge.
- e8a118b: The MCP connections list now shows how a registered agent authenticates. `UserSessionClient` gains `credential_kind` (`public`, `secret`, `key`, or `misconfigured`) alongside the raw declared `token_endpoint_auth_method`, and `UserSession` carries the same pair for the registration a session was issued through. The kind is derived on the server by the rule the token endpoint already enforces, so a registration that predates the recorded method still resolves rather than reading as unknown, and one whose columns contradict each other is reported as `misconfigured` instead of as the method it declared.
  
  In the dashboard, agent rows badge only the two kinds worth interrupting a scan for — key-authenticated and cannot-authenticate — while the registration detail sheet states the kind for every client and writes out the declared protocol value. That sheet is reachable again, from a "View registration" item in an agent row's menu; it had no entry point since the connections list replaced the old clients table.

### Patch Changes

- 1f4321c: Assistant surfaces now count MCP servers attached directly to the assistant, not only through a toolset. The composer @-picker stays visible and explains empty tools (no servers, list failed, or zero tools) instead of hiding the Tools section.
- 2ed1222: Keep the Attach Provider action available after the first remote identity provider is attached
- 99c6b4c: Token numbers on the costs page (KPI tile, time series, breakdown table, session drill-down, entity profile, CSV exports) and the project overview widgets now show plain LLM tokens (input + output), matching the employee pages. The TUM billing population (which additionally counts cache writes) is no longer shown on person-facing surfaces; cache-creation tokens remain visible as their own explicitly labeled metric.
  
  The employee page's tool-call counts now include hook-reported tool calls alongside Gram MCP tool spans (the same shape as the data-flow graph), so scoping to a single account no longer shows zero tool calls.
- 6dbe4d9: Employee views now fold a person's full identity — gram user id, directory email, and linked provider-account emails — everywhere. The employee detail page's account selector and breakdowns include all linked accounts, its numbers agree with the stat tiles, and the enrollment list attributes usage under a linked personal-account email to the owning member instead of undercounting them and duplicating an unattributed row.
- 0d4459f: Event Feed description now says Speakeasy's /otel/v1 endpoints, matching product branding.
- a0c92bd: The Skills list now loads activation, efficacy, and estimated-savings metrics without calculating unused session cost or regression signals. Regression evaluation also avoids scanning raw session telemetry when only efficacy scores are needed.
- 6b8de96: The browser tab icon now follows the browser's own light/dark setting instead of the theme selected inside the dashboard, so it no longer disappears when the two disagree.
- ca22ca9: The login page now links to sign-up so visitors can start a 14-day trial.
- 4c4a9d1: Meta MCP gateway sessions now serve with a subset of providers connected: an unconnected provider degrades only its own members (anonymous upstream call, member-scoped errors) instead of rejecting the whole session with a 401. Direct MCP endpoints keep the all-or-nothing re-auth challenge.
- ce2b02e: Hide OpenClaw's inbound-metadata envelope (conversation info, reply targets, chat history, delivery hints, timestamp prefix) when rendering session transcripts and when generating session titles and summaries, matching the treatment of the assistant runtime's `<message-context>` framing. Stored messages are unchanged.
- 6d5ac10: Add a catch-all "Other agent" option to the Platform MCP connect flow, for agents outside the certified set. `client_family` accepts `other`, so an install on an uncertified agent is recorded as itself rather than mislabelled as a certified agent or left untracked.
  
  No reviewed plugin package is built for such an agent, so both packaged install routes are closed for it and the walkthrough offers the remote MCP configuration alone. The install-method step lists only that route instead of showing the packaged ones greyed out, which read as an organization problem rather than what it is.
  
  The agent list on the headless connect page also sets its own text color, so the marks drawn in `currentColor` — Cursor, Codex, opencode, and the new catch-all globe — no longer inherit the ink foreground and disappear into the dark panel.
- 37c4a66: Ensure risk policies only offer supported Presidio detections.
- 24d1e8d: Deleting a project now returns the user to the organization home instead of the default project's settings.

## 0.112.0

### Minor Changes

- eb0b4bd: The composer's stop button now actually stops the assistant. It previously only aborted the browser's view of the turn: the reply kept generating server-side, kept calling tools, kept spending, and reappeared in the transcript on reload. Pressing stop now calls a new `assistants.interruptTurn` endpoint, which cancels turns still queued on the conversation's thread — the case that matters while a cold runtime is booting — and asks the runtime to interrupt the turn in flight. The runner cancels cooperatively, so the partial reply stays in the transcript instead of being discarded, and a terminal frame goes out on the turn stream so every tab watching the chat settles rather than tailing a turn that has ended.
- 0be309a: The Shadow MCP inventory reports enforcement truthfully, from one server-computed verdict. Each row now carries a typed access summary — state, the reach of explicit allow and block mechanisms, the blocking default, and the recorded decision with how much of it enforcement delivers — and the dashboard renders from it instead of re-deriving enforcement from policy lists and review status.
  
  Reach is a per-policy set question, not a principal string match: a URL is allowed for everyone when its bypass grants cover each deny-by-default policy's audience — the all-users principal, or grants naming the policy's whole audience, which under a targeted policy frees everyone it ever blocked. Several over-reports fall out: a server approved for part of an audience reads Restricted ("Allowed for selected users") instead of a blanket Allowed; a denial only a targeted policy carries reads Restricted instead of Blocked; a decision the current rules contradict or nothing enforces says so, naming what displaced it ("Denied by review, but overridden by an allow rule", "Approved by review, but its allow grants were removed", "not enforced until a blocking policy exists") instead of vanishing; and decisions on local stdio commands, which record without writing enforcement, report coverage none. Stdio targets join the policy-state universe, so a page of only local commands still reports the project's posture, and one row's verdict no longer depends on which rows share the page. The Pending badge turns information-blue on both the inventory and the detail strip, leaving orange to the partial-access family. access_summary ships optional for one release so a client ahead of a rolled-back server degrades to the legacy access string — which stays one release, with its values corrected the same way — before both flips land together.
- 8f79411: Policy URL-list edits can no longer contradict recorded MCP access decisions silently. Editing an already-blocking shadow MCP policy's allow or block list now reviews the change against the project's standing decisions: unchecking an approved server, allow-listing a denied one, block-listing an approved one, or unblocking a denied one is refused with a conflict unless the save explicitly confirms superseding those decisions (`supersede_decisions` on `risk.updatePolicy`). A confirmed save transitions each displaced review to the new `superseded` status — actor-attributed, audit-logged (`mcp_approval_request:supersede`), decision history and rationale preserved — and the policy replay and drift recheck stop deriving enforcement from it until someone re-decides. Ordinary re-saves also stop rewriting decision-written grant audiences with the policy audience: a scoped approval's blast radius now survives unrelated policy edits. The dashboard policy editor shows a confirmation dialog listing the contradicted servers before such a save, and superseded reviews render with their own badge and inventory filter.
- 4bd52d2: Rework the Shadow MCP server detail page around a summary strip and remove the repetition beneath it. Status, calls, people and last-called now read as one bordered strip of metric tiles sharing a row with the review's own header, replacing a status badge and two lines of prose that left most of the row empty. The figures the strip reports no longer appear a second time as an "Are we already exposed?" fact list — the traffic table answers that question directly, and the one thing it cannot say, what a denial would cost, rides beside its heading instead. Per-source counts drop out of the traffic table when a user has a single source, where they only restated the call count next to them.
  
  The evidence groups line up: the caveats that used to sit as paragraphs under each question now hang off an icon beside it, so every box in a row starts at the same top edge, and a group whose whole answer is one sentence stretches to its row's height with that sentence centred rather than stranded in a corner. The gaps banner no longer repeats failures that the group beneath it already reports as unknown, and the "unreviewed" badge reads Unreviewed instead of "Review requested", which contradicted the notice under it saying no one had asked. Long user lists collapse behind a toggle, and the web research panel drops its intro, its credits warning and its empty state when research is not part of the plan.

### Patch Changes

- 9f53288: Loading the assistant onboarding page directly — a fresh navigation or a browser refresh on `/assistants/new` or `/assistants/:id` — no longer crashes the page with "Rendered more hooks than during the previous render". `FrontendTools` called each tool component inline instead of rendering it, so every tool's hooks ran inside `FrontendTools`' own hook list. The onboarding tool set is gated on RBAC grants and `hasScope` returns false until those grants load, so the first render after a hard load saw a trimmed set and a later render saw the full one — growing the component's hook count and tripping React's hook-order invariant. Reaching the page by in-app navigation happened to work because the grants query was already cached. Each tool now renders as its own keyed element, giving it its own hook list.
- 81e7f18: Remote session issuers now capture the upstream's advertised PKCE support (RFC 8414 `code_challenge_methods_supported`) through discovery, refresh, and the create/update forms, and report it without refusing anything. The value is exposed on issuer reads and drafts (serialized without `omitempty` so null, meaning never captured, stays distinct from an empty array), rendered read-only on the issuer Overview tab, and instrumented with an unsampled `gram.remote_session.upstream_authorize` counter dimensioned by the issuer's PKCE support state at every authorize-URL build. Discovery also warns operators when an identity provider does not advertise S256, since MCP requires clients to verify PKCE support and a future change may enforce it. A null value ("never captured") stays distinct from an empty array ("the issuer advertises no methods") end to end.
- 2198e8b: The command palette's "MCP Servers" group now searches `mcp_servers`-backed servers as well as toolset-backed ones. Previously the group was built entirely from toolsets, so a remote-, tunneled-, or unproxied-backed server never appeared in ⌘K and could only be reached by navigating to the MCP list by hand. Both kinds are listed under the one heading, matching how the MCP list page presents them, and each row still matches on name and slug.
- 82582b2: The Secure section's navigation is now Watchdog, Guardrails, and Shadow MCP: the Risk Policies page is renamed Guardrails and gains a Detection Rules tab alongside Policies and Exclusion Rules, replacing the standalone Detection Rules page (its old URL redirects, deep links included).
- 1011140: access.createRole no longer requires a description. The Create Role dialog accepts an empty description field and omits it from the request, so roles can be created without one.
- d95abb5: Add the meta MCP control plane: a `metaMcp` management service for creating meta MCP servers with explicitly managed, ordered member sets, plus MCP endpoint support for addressing either an MCP server or a meta MCP server as its backend.
- a33a07b: OTEL forwarding updates now preserve encrypted values for unchanged headers while still treating the submitted header list as the complete desired set. Adding or removing one header no longer clears the values of retained headers.
- d3d58fe: The Risk Events page is back in the Secure navigation, directly below Watchdog (previously it was hidden whenever Watchdog was enabled).
- cdd18f1: Session portability can now be enabled per organization from both admin surfaces: the standalone admin Features page and the in-app platform-admin Features page. Previously the flag was provisioning-time state with no toggle anywhere.
- 9a19eb0: Proxy `/shared/handoffs` to the Go server in local dashboard dev so session-handoff capability URLs return markdown instead of the SPA shell. `/shared/skills` stays on the dashboard — it is a public React page, not a server document.
- 1c55b90: The signal drawer and the signal list's multi-select toolbar now offer one "Suppress" dropdown in place of the separate suppress and exclusion-rule buttons, with "Suppress Once" (manual suppression) and "Create Rule" (exclusion rule creation) options.
- 2211d34: Watchdog suppression now collects a signal's findings without the page's time window, fixing the silent no-op when a signal contained findings whose messages predate the window (signals exist by scan time, the listing filters by message event time). An empty collection now shows an error toast instead of doing nothing. The signal drawer labels its window-scoped stats and unwindowed latest-evidence list so their counts can't read as contradictory, and the top-affected-users list no longer shows an "Unknown user" row for findings with no user attribution (matching the Users count).
- e09ea80: The Windows device-agent setup walkthrough now installs from the signed MSI instead of raw binaries. The install step downloads the installer from a stable link that always resolves to the current signed version, and `msiexec` registers the machine-wide service itself — no separate service-registration step. The raw-binary PowerShell script remains available as an alternative for scripted installs, an Intune Win32/LOB note covers fleet deployment, and the enroll/verify commands now invoke the CLI by its install path (the MSI does not add it to PATH).

## 0.111.0

### Minor Changes

- 92c1087: Add a Remote sessions platform walkthrough to Device Agent setup for Anthropic-hosted Claude Code on the web: network access, a verified pinned daemon install with managed enrollment, a SessionStart hook that revives the agent each session, and organization-default guidance.
- 71931d5: The research agent now persists its per-action trace — every search and page fetch a run made, in order, with the outcome, the injection judge's verdict, and a bounded preview of the untrusted text it saw. The report is a run-level synthesis that drops most of what was read; the trace is what the agent actually did, surfaced on the review page under "what the agent did." No page bodies are stored, only previews, and no new inference is run — the runner already produced this and discarded it.
- 55032f2: Suppressed findings now live in a collapsible section on the Watchdog page instead of a "False Positives" tab under Risk Policies. The section lists every suppressed finding — exclusion rule, manual dismissal, or automated sweep — with the provenance behind each one, a restore action for manual and automated suppressions (single or bulk), and a link to the rule behind an exclusion-suppressed finding. Clicking a row opens a detail drawer with the finding's details, its redacted match, its session, and the same restore or view-rule action. Suppression copy across the Watchdog now says "Suppress" / "Restore" rather than "Mark as false positive".

### Patch Changes

- c1eae5f: Bill both customer-facing and platform-initiated inference spend for PAYG organizations.
- b22a844: Stack the Device Agent platform tiles vertically (logo on top, name and subtitle underneath) so all four tiles fit a row without the labels wrapping one word per line, and drop the "Cowork needs separate setup" callout from the onboarding instrument-agents step.
- 2fe82c3: Allow product-feature APIs to target an authorized organization while preserving active-organization behavior for existing callers.
- f4a077d: Scope product-feature requests and organization-owned form state to the active organization.
- a2a67e0: Require an explicit organization for every product-feature API request.
- e76b4a2: Session moves now record a lineage edge linking the original session to its continuation. The device agent can pass the continuation's session id in `agent.reportSessionMoved`, a new `chat.listSessionLinks` endpoint resolves the edges touching a set of chats, and the Agent Sessions detail panel shows a "Linked sessions" section — "Moved to Cursor" on the original, "Derived from …" on the continuation, with navigation between the two when both are captured.
- 3f1dcaf: The Shadow MCP inventory now distinguishes a server blocked for everyone from one blocked only for some. A deny-by-default policy scoped to a subset of users (audience type "targeted") no longer reports every server as "Blocked" project-wide; those servers now carry a new `restricted` access state, rendered as an orange "Restricted — Blocked for some users" badge. A denied review is also named as its own reason: "Blocked by policy & review" when a block policy already stops the server and a review also denied it, or "Blocked by review" when an allow-by-default rule blocks it solely because of the review. Servers blocked for everyone still read "Blocked" / "Blocked by policy" as before.

## 0.110.0

### Minor Changes

- 2fb5b71: A blocked employee now says why they need the server. The request page redeems the block link into a short form instead of filing the ask the moment it loads, and `risk.createPolicyBypassRequest` carries that justification onto the review as the requester's note. Previously every requester's note was the policy's block reason — the same sentence for everyone the policy stopped — so the review page's "who asked, and why" told a reviewer nothing about any individual ask. A client that sends no note still falls back to the block reason.
- ae6a17c: MCP Connections now reads as a graph: a row names a person, provider, or client, and opening it shows the nodes on the other side of its edges — a person's clients, a client's people — on the same columns. Rows are ordered by when they last carried traffic, and the list splits into active connections and the inactive ones (dormant for over a week, or no longer usable), which stay visible and revocable rather than filtered away. The same list renders on the MCP server detail tab and the employee page, replacing the drill-down that filtered a separate table.

  The shared list toolbar is restyled to match: a white bar, filter chips carrying a per-dimension colour from the brand spectrum, and no result count.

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
- 1c8fa7b: Persist catalog MCP icons on mcp_metadata and render them in the dashboard. A new `assets.fetchImageFromURL` endpoint downloads a catalog server's registry icon into an image asset at install time, and the install workflow stores it as the server's MCP metadata logo. The MCP server detail sidebar now renders the persisted logo, and collection listings populate `icon_url` from it for both toolset-backed and mcp_server-backed servers. Remote-backed servers with no catalog icon now get the vendor's favicon as a default logo, matching the existing unproxied-server behavior.
- ce7b28a: The research agent now runs the prompt-injection judge over every page it fetches, and records a flagged page as a finding on the report. A vendor page that tries to steer whoever is reviewing the server says more about that server than any claim in the report, so the attempt is surfaced as evidence rather than only defended against: the agent still sees the page, labelled as material that tried to instruct it, and the finding is attached by the runner after extraction so a model that just read the manipulating page cannot leave it out. Pages the judge could not answer for are counted separately, because an empty findings list next to a judge outage does not mean nothing was tried.

  Starting a research run also serializes properly: the check for an in-flight run and the insert that creates one now share a transaction behind a row lock, so two clicks that land together buy one run instead of two paid agent runs.

### Patch Changes

- 6e8ce76: Scope the staff-only platform-admin chat analysis settings and triggers to the organization explicitly selected in each request. This is a coordinated dashboard/API correctness fix rather than a change to a customer-facing contract.
- 3fe01fd: Keep Platform MCP connections active through rotating refresh tokens with a 30-day sliding idle window and a 90-day authorization cap, while surfacing clear reconnect guidance when authorization expires or is revoked.
- ff39efd: Handle Stripe subscription loss by closing PAYG admission, disabling the Other inference key, and reconciling later billing events against current organization state.
- a06a859: Remote identity providers listed on an MCP server's Authentication settings now link through to their detail page. The rows were inert text, so reaching a provider's detail page meant navigating to Remote Identity Providers separately and finding it again by hand. Providers of every tenancy tier resolve through the same tenant-scoped detail page, which already renders an inherited platform provider read-only, and the name falls back to plain text for a viewer without organization read access.
- 08a549b: Add live Stripe PAYG subscription status, a controlled customer portal, and end-of-period cancel and resume controls for organization administrators.
- 2fb5b71: MCP approval change detection and re-review: a daily sweep re-gathers evidence for approved servers and compares the permission-relevant slice (OAuth scopes, authority mode, demanded credentials, published advisories) against the snapshot the approval rested on. Drift sets a changed-since-approval flag — cleared only by a new decision — announces once per distinct change through the audit-log webhook channel, and surfaces on the review page as a diff banner and on the inventory as a badge.
- 2fb5b71: Condense the MCP access review so a full dossier fits in far less scrolling. The request's status now rides beside the section heading instead of a card of its own, requesters and prior decisions sit side by side as framed lists, and the evidence questions lay out in two columns — each fact list picking its column count from the width it actually got. Observed traffic joins the evidence as "Who is currently using it?", beside the tools the server declares, and that tool list sizes itself to whatever it shares the row with rather than a fixed preview count.
- d41ba4a: The MCP connection listings now carry a status dot — green live, amber expiring, red needs re-auth, grey idle or revoked — so a roster is scanned by colour rather than read row by row; healthy rows state Live or Idle where the status column used to be blank. The OAuth client on the other side of a connection is called an agent throughout, matching the rest of the product, and the organization page moves from `/user-sessions` to `/mcp-sessions` with the nav entry and title to match.
- 4b8c41d: Show pay-as-you-go organizations their current billing cycle on Billing: tokens
  under management and their flat-rate cost, Other inference spend through the last completed
  day, and the estimated invoice total for the cycle. The estimate appears once
  Stripe billing has started, and the monthly Other inference spend meter now says plainly
  that it runs on the calendar month rather than the billing cycle.
- efd5ffc: PAYG organization administrators can configure or clear their billing
  notification email through the management API. When no address is configured,
  weekly usage summaries and OpenRouter spend alerts are sent to all effective
  organization administrators; enterprise notification routing is unchanged.
- 6bf1537: Surface pay-as-you-go billing problems where they're felt: a failed payment now heads the billing page with a direct link into the Stripe portal, and an organization that has reached a monthly inference cap gets a banner on every page naming what stopped, with a link straight to that cap's control.
- 6045dca: Let PAYG organization admins view and set independent monthly Security
  inference and Other inference caps for each applicable platform-managed key.
  Each change updates only the selected key, survives lifecycle reconciliation,
  and records a per-key audit event.
- 9533c6a: Add Platform MCP setup recommendations to dashboard empty states and organization navigation.
- 051ce8c: Serve reviewed provider setup guides as Platform MCP resources and add `search_gram_docs`, which answers from that pinned corpus with cited excerpts and links back to the full guide. Content past its revalidation date is flagged, then withheld, rather than presented as current, and a query nothing reviewed answers returns `guide_unavailable` instead of invented steps. Documentation citations now render as passages with resource links in the assistant rather than as raw tool output.
- 9eb0f94: The terse activity phrase the assistant emits before a batch of tool calls no longer flashes into the chat as prose before moving into the tool group's heading. The phrase was classified by looking at whether the next message part was a tool call, but that part does not exist until after the phrase has finished streaming, so it rendered as a paragraph and was then yanked into the group. A still-streaming phrase is now held back until the group opens, and ordinary prose is released as soon as its opening word rules out an activity phrase. Long answers streaming in after the tools finish are judged as a whole rather than by their last line, which previously blinked each new line out of the render as it arrived.

## 0.109.1

### Patch Changes

- d1e0a84: Activate pay-as-you-go billing atomically when Stripe confirms a completed checkout, including replay-safe webhook processing, subscription ownership validation, trial conversion, and entitlement setup for organizations without a prior trial.
- e635665: Offer the self-serve pay-as-you-go checkout above the booking calendar on both dashboard lockout gates, so an organization admin whose organization never trialed or whose trial expired can unlock the workspace with a card instead of only booking a call. Members, organizations that are not walled off, and every unresolved state of the rollout flag keep the booking-only gate.
- e935bdb: Two refinements to the PAYG rate adjustment in the TUM contract price estimator: a cheaper-than-committed PAYG outcome is only attributed to the adjustment when it is a discount — under an uplift the modelling-error warning ("check the platform fee against the baseline") is kept, since an uplift only raises PAYG above list rates; and adjustments at or past -100% are now ignored (list rates) at every layer instead of pricing PAYG as free.
- 3a8f15f: Add pay-as-you-go as a first-class billing tier across server entitlements, management API tier data, and dashboard and admin tier controls. PAYG organizations receive enterprise feature access with capped PAYG billing behavior, and Stripe-authoritative tier state cannot be overwritten by stale Polar data.
- b938a56: Allow eligible organization admins to start a self-serve pay-as-you-go Stripe checkout from the billing page. The server reuses a stable Stripe customer, preserves active trials, and records the checkout request in the audit log.

## 0.109.0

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
- 0e5a8f7: Add an Encryption Keys page where organization admins register the keys in
  their own cloud KMS that Gram signs with. Keys list with their provider and
  algorithm, and each has a detail page with a Verify action that proves Gram can
  reach the key and sign with it, reporting what to fix when it cannot. Editing
  covers the name, the backing credential, and the granted identity; the resource
  name and algorithm are shown read-only, because a key record names one key
  permanently. The page sits behind the same `customer_managed_encryption_keys`
  entitlement as External Services.

  External credential detail pages gain a KMS Keys tab listing the keys that
  credential reaches, which is also where a refused credential delete explains
  itself.

### Patch Changes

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

- 61d4baa: Fleet configuration now reports a managed tool that is absent from the
  `platforms` map as `User` rather than `Off`. The device agent's `platforms`
  map is opt-out — a tool with no entry is managed at the user layer, and only
  an explicit `false` disables it — but this page defaulted three of the four
  tools to `Off`, so an organization whose configuration predated a tool being
  added here saw it reported as unmanaged while every enrolled device was
  enforcing it. Saving the page then wrote that incorrect reading back, turning
  the tool off for the fleet as a side effect of editing an unrelated field.
  The per-tool default is now a single constant that mirrors the agent's own
  resolution, so a tool added to this list later cannot reintroduce the skew.
- 0e5a8f7: Address review feedback on the organization Encryption Keys page. User-facing
  copy now says Speakeasy rather than Gram, matching the branding convention the
  dashboard already follows, and External Services and Encryption Keys sit
  together directly under API Keys in the Settings nav.

  Overview tabs lay short fields out in columns instead of giving each one a
  full-width stacked block, which had turned a handful of scalar values into a
  long scroll. Long machine values such as a crypto key version path stay full
  width, where they read on one line rather than wrapping in a narrow column.

  An external credential can now be created from the key form itself. A key is
  unusable without one, so an organization's first key previously dead-ended on an
  empty picker linking to another page, losing whatever had been filled in.

- 92cef9b: MCP approval surfaces are now gated on `org:admin`, the same authorization as the Observe pages and the policies that do the blocking. The dedicated `mcp_approval:read`/`mcp_approval:decide` scope family is retired: it required per-organization grant provisioning that existing organizations never received, leaving every approval surface answering 403 in production. Org admins now work on deploy with nothing to provision. Delegable reviewer scopes can return additively if a customer ever needs non-admin reviewers.
- 95177df: Improve org home banner copy after enterprise setup has been started.
- 92cef9b: Clicking a user in the Shadow MCP server page's Top users table now opens their employee detail page instead of the costs explorer.
- 048e1b6: Watchdog signal drawer evidence rows now offer a single action each. Judge
  findings keep the False positive button — they cannot be excluded, since their
  rule id covers the whole detector. Every other detector's rows now show only
  Exclude, where they previously offered both actions side by side, which made
  one-off false-positive dismissal the path of least resistance over creating a
  reviewed exclusion rule.
- 60f8609: The Watchdog findings KPI now follows the selected time range. The tile was
  hardwired to the trailing 24 hours ending at the window's edge, so picking a
  different range with the date picker left the number unchanged while every
  other tile updated. The riskSignals result now reports window-scoped
  `findings` / `previous_findings` (replacing `findings_24h` /
  `previous_findings_24h`), computed from the same deduplicated window counts
  the risk score already used, and the tile compares against the equal-length
  previous period like its neighbors.
- a268d10: Withhold Polar `credits` and `included_credits` from non-platform-admin callers of `usage.getPeriodUsage`. The fields are now optional and omitted unless `authCtx.IsAdmin` is set, matching the existing admin-only billing meter in the dashboard.

## 0.108.0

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
- 798360b: A shadow-MCP block link now redeems into the MCP approval workflow: the blocked employee's ask attaches as a requester on the server's single review — deduplicated by canonical URL, evidence gathered — instead of minting a per-user bypass request. The redemption endpoint reports what the token turned into, keeps the legacy bypass request only for identity-only servers and organizations without the approval feature, and the standalone Approval Requests review page retires — the Shadow MCP servers table is the one review surface. The command palette surfaces pending access requests in its place.
- 798360b: Adds the MCP approval review surface, unified into the Shadow MCP servers table: every server row carries its review state, and each server's page renders the gathered evidence grouped by the question an admin is actually asking — who am I trusting, what is it asking me to hand over, what does it say it can do, is it real and maintained, are we already exposed, and what has been decided before. Every not-yet-gathered group renders as an explicitly unknown state rather than an empty one, and decisions are made in place with a required rationale.
- 523d6b1: Allow risk policies to be disabled and re-enabled from Policy Center and the policy detail page, so operators can pause enforcement without deleting the policy.
- 798360b: Unify Shadow MCP server pages with the MCP approval flow. The server detail page absorbs the approval review (evidence, requesters, decision history, decide form) and every allow/deny travels one write path: a recorded approval decision, opened on the spot for servers with no pending request. The standalone allow-rule/block/unblock/bypass action sheets are retired, approval queue rows and command-palette results land on the server page, and request links for URL targets redirect there.
- 798360b: The Shadow MCP page becomes one servers table: the inventory list now unions in review-only targets (requested-but-unobserved URLs and stdio commands, marked by a new target_kind field) on the first page, and the separate Access Requests tab is gone. Every row carries its review state with pending decisions sorted first and filterable; URL rows open the server page, stdio rows open the review sheet.

### Patch Changes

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

- bbaf839: Registers the MCP approval resource type in the role editor's scope picker so the new mcp_approval:read and mcp_approval:decide permissions can be discovered and granted.
- 5016dca: Org home now opens with a welcome banner offering three first moves: enter the
  demo org, get started in a project, or start the enterprise rollout. The third
  card needs an enterprise admin; the other two are open to any member. The
  header's "Finish setup" banner stands down while the banner shows. It appears
  for everyone for now; which orgs count as new is follow-up work.

  Below it, the project search, view toggle, and Add New move into the column they
  act on, and the two rails cap their height and scroll.

## 0.107.1

### Patch Changes

- d7dca3d: Add exact range-bounded activity totals and independent pagination to assistant sessions.
- 5737ee7: Add three browser hardening headers to the dashboard HTML responses: `Cross-Origin-Resource-Policy: same-origin`, `Cross-Origin-Opener-Policy: same-origin`, and `X-Permitted-Cross-Domain-Policies: none`. A penetration test reported all three as missing. Each one is set per location, because an `add_header` inside an nginx location discards every `add_header` inherited from the server block. Static assets under `/assets` and `/external` keep `Access-Control-Allow-Origin: *` and receive no cross-origin policy, so cross-origin image loads continue to work.
- dda81c1: Land `/explore-demo` on the demo org's default project instead of org home, so new visitors see sample data without having to click into the project themselves.
- 1b00702: Scope device agent fleet configuration to organization admins. Viewing it
  (`agent.getConfiguration`) now requires `org:admin`, matching the existing
  requirement on `agent.updateConfiguration`, and the dashboard hides the Device
  Agent Configuration tab from non-admins. The Setup tab stays available to
  organization readers.
- 1fb8f18: Fix "Suggest with AI" exclusion suggestions being rejected as invalid regexes. The exclusion form now validates regex criteria with the same RE2 engine the platform matches with, so valid suggestions like `(?i)`-prefixed patterns save instead of failing with "Invalid regex pattern", server-side validation errors surface in the form, and a suggestion that fails validation is retried once with corrective feedback before falling back.

## 0.107.0

### Minor Changes

- ae7f01b: The assistant detail panel is now fully configurable and observable. Overview settings (name, model, concurrency, warm TTL) are editable in place. The Sessions tab shows aggregate stats (sessions, messages, cost, tokens) over a selectable time range defaulting to the last 30 days, with per-session cost in the list. Triggers expand in place to show their recent traffic via the new `triggers.listEvents` endpoint, with each dispatched event linking to the conversation it was routed to.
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

- e3bb138: Render `@tool` and `/skill` references in the assistant composer as colored
  chips, and make the composer a contenteditable so they can be real inline
  elements rather than paint under a transparent textarea.

  A textarea holds one flat string, so a reference inside a draft could only be
  mirrored underneath the input — and anything painted there that occupied width
  slid the caret off the glyphs after it. The input is now a `plaintext-only`
  contenteditable whose chips are `contentEditable={false}` spans with real
  padding, so the browser places the caret around them. The draft still lives on
  the runtime as a string: the element reports edits as text and exposes
  `value` / `selectionStart` / `selectionEnd` / `setSelectionRange`, so the
  mention autocomplete, prompt recall, and dictation are unchanged.

  Skills move into the draft with them. Picking a skill writes its `/name` token
  into the text (and focuses the input, caret at the end) instead of only
  toggling hidden state, and the composer derives the attached-skill set back out
  of the draft — so deleting the token detaches the skill, and a message carrying
  nothing but a reference can be sent. Tool names containing hyphens now match at
  all; hyphenated source-slug names previously stopped at the first hyphen and
  resolved to nothing. The badge rows above the input are gone, since the tokens
  name themselves, and sent messages render the same chips in a bordered
  white bubble.

- c66958e: Agent sessions routed through LiteLLM keep their LiteLLM association even when the agent's own hook stream captures the transcript: they match the LiteLLM platform filter and display as "<Client> via LiteLLM" in the session list and detail views.
- d893bcb: Fix natural-language input in the dashboard time range picker. The picker's
  "type any date" parsing POSTs to `/chat/completions`, which requires both
  `Gram-Session` and `Gram-Project` headers, but most pages rendered the picker
  without a `projectSlug`, so the request 401ed and parsing silently did nothing.
  The `DashboardTimeRangePicker` wrapper now injects the request project slug
  via `useProjectSlugForRequests()` (callers can still override it), fixing the
  project home, MCP overview, security overview, watchdog, and risk overview
  pages in one place — and org-scoped pages like Billing through the same
  default-project fallback every other SDK request uses.

## 0.106.0

### Minor Changes

- 6f8d740: Configure which OAuth Client ID Metadata Document clients an MCP server accepts, directly from its authentication settings: choose between Gram's verified client catalog (viewable inline), any spec-valid client, or none at all, and allow additional document URLs beyond the catalog. Custom URLs can be verified before they are added, confirming the document is reachable and valid and naming the client it belongs to.
- 8ae2c53: Revoke Remote Session credentials upstream via RFC 7009. Remote session issuers gain a `revocation_endpoint`, discovered from the issuer's RFC 8414 metadata document during issuer refresh. When a Remote Session is revoked, Gram now posts the stored token to the issuer's revocation endpoint so the upstream authorization server drops it, instead of leaving a live access/refresh pair that keeps working elsewhere until it expires on its own clock.

  This covers every path that ends a session: revoking one session, revoking all of a client's sessions, deleting a client, which cascades a soft-delete to its sessions, and the consent screen's per-provider "Disconnect" — the one an end user drives rather than an admin. Batches run under bounded concurrency and a single budget for the whole batch, since every session on a client shares one upstream host.

  The upstream call is best-effort by construction: it runs after the local revoke has committed, is bounded by a short timeout, and routes through the guardian egress policy. Failures are logged and metered, never surfaced to the caller — the local revoke is the security control the caller asked for and it has already succeeded. Issuers that advertise no revocation endpoint are recorded as a distinct `skipped` metric outcome rather than folded into success or failure, since that is the expected case for a large share of upstreams. A batch that exhausts its budget before reaching every session records the remainder as `dropped` rather than passing them off as done.

- 7df6ad7: Add a new UI for the Watchdog page.
- a2b272c: Warn when an identity provider duplicates an issuer URL that already exists, at all three tiers and on both create and edit. The warning is advisory and never blocks the write, since duplicating an issuer has legitimate use cases.

### Patch Changes

- 0e614ac: chat.list accepts a `user_id` filter so callers with project-wide chat visibility can narrow results to a specific Gram user. The Project Assistant dock uses it, together with the dashboard source-kind filter, so "Continue chat" only offers sessions the viewer started from the dashboard.
- 3fb5ea2: Make skill and environment resources clickable on the access challenges page. Skill rows now link to the project's Skills page and environment rows link to the project's Environments page, instead of rendering a bare resource id.
- 43107ac: Add compact tool-call rows with separately loaded, persisted two-sentence summaries and risk-first detail expansion.
- 07e96cf: Hide the composer's cycling example prompts once a file is attached.
- f552a11: The chat composer recalls past prompts terminal-style: Up walks back through prompts sent from this browser, Down walks forward, and the walk wraps around through the empty draft. History is kept in localStorage, scoped per project.
- 0e7eb7f: Give the composer's "Add context" picker room to read: a wider pane, tool rows titled by their unqualified name so they stop truncating into identical ellipses, a single type scale across both halves, and a labelled header over the results so skills and tools are told apart while browsing, not only while searching.

  The slash-command menu now drops below the composer when there is not enough room above it, so it stays on screen on the welcome surface instead of opening past the top edge.

- 8589630: Read the employee page's usage stat tiles from the per-user metrics query
  instead of the employees-list summary. The list query groups a
  person's telemetry by identity, so those tiles were showing one identity's slice
  of the usage — for someone on a personal AI account, often the slice with no
  tokens or cost in it. The metrics query aggregates the same person's rows
  without grouping them, so the tiles now show their whole total. A failed usage
  query also surfaces as an error instead of rendering as a legitimate-looking
  zero.
- 5ffabf3: Freeze external key identity: `externalKeys.updateAwsKms` and `externalKeys.updateGcpKms` no longer accept `key_arn` / `resource_name` or `algorithm` and cover only `name`, `external_credential_id` and `customer_grant_reference`, so changing what a key is now means deleting it and creating a new one (a breaking change to those two methods). Deleting a key is refused with a conflict while a JSON Web Key Set or published key still references it, and `createGcpKms` now requires a fully-qualified crypto key version path.
- 8540e53: Link durable block pages to the owning project's risk event log.
- 8f3fb58: Show the supported client that originated an Agent Session routed through LiteLLM while preserving LiteLLM filtering.
- abcde04: Logging out now returns `Clear-Site-Data: "cookies", "storage"`, so the browser drops the session cookie across the origin's registrable domain and empties localStorage, sessionStorage, IndexedDB and Cache Storage. Previously teardown relied entirely on an expiring `Set-Cookie` plus a best-effort localStorage sweep, both of which leave data behind when a cookie attribute drifts or a page navigates away mid-logout. The theme preference and project favorites still survive a logout: the dashboard reads them before the request goes out and writes them back once the response lands.
- 164f45d: Merge the composer's two `@` buttons into a single "Add context" picker covering both skills and tool mentions.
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
- af354b1: Add a PAYG rate adjustment (%) input to the platform-admin TUM contract price estimator on the billing page. A positive percentage uplifts every pay-as-you-go band rate and a negative one discounts them, so an admin can price a negotiated swing off the list rates without retyping the bands. The adjustment is reflected in the PAYG card's tier table, blended rate, and the committed-vs-PAYG comparison, and a discount-driven "PAYG is cheaper" outcome is attributed to the adjustment instead of being flagged as a pricing-model error.
- 530feba: Attach files to the Project Assistant. The composer accepts files from the paperclip or by dropping them anywhere on the chat, and the assistant can read them: images and text-like files (including OpenAPI specs) travel with the turn, and anything it cannot read inline comes with a short-lived download link.
- c07751f: Split skill details into focused pages for content, usage, feedback, versions, and settings.
- e8d3459: Score Watchdog signals from the matched risk policy's configured score, and simplify the signal drawer to a single Create-exclusion action.
- 748871c: Watchdog trend percentages now measure change within the current window so
  they move with the sparkline. Fix category badge labels rendering with
  clipped glyphs.

## 0.105.0

### Minor Changes

- 6228ad5: Introduce a paint-by-numbers page-template layer so dashboard pages share one structure. Adds `ResourceListPage`, `DetailPage`, `TabbedPage`, `FormPage`, `SettingsPage`, `OverviewPage`, `WorkbenchPage`, `WizardPage`, `CenteredPage`, and a `FullBleedPage` escape hatch (in `@/components/page-templates`), plus composite widgets `InlineEmptyState`, `StatRow`, `SummaryCard`, and `DetailBody`. Migrates ~34 pages onto the templates.

  Consolidates the design-system primitives: removes the dead `Modal`/`IconButton` subsystem, folds `PrivateInput` into `Input` (new `reveal` prop), `DashboardCard` into `Card.Dashboard`, `ToggleButton` into the `SegmentedControl` module, and `Editable` into `editable-text`; renames the analytics tile `chart/MetricCard` to `StatTile` so `MetricCard` is the sole primitive; and promotes the shared detail-page primitives (`SettingsSection`, `DetailSidebarNav`) out of the mcp path into `@/components/detail`.

- 91f8234: An organization whose enterprise trial has ended now lands on a page that says so and books an upgrade call, instead of the generic book-a-demo screen a company that had never heard of Gram sees. Anyone still inside a trial can reach the same page from the sidebar countdown to upgrade early.
- 3705830: Scan captured skill manifests for prompt injection at capture time and show current-version findings on skill details. Admins can configure the existing Prompt Injection policy from the Skills page. A completed judgement records either a finding or clean coverage; unavailable judgements are retried on a later activation and never become durable clean results. Scanning never fails the upload. Coverage is usage-based rather than catalog-based, so a version no agent ever loads is never judged.

## 0.104.0

### Minor Changes

- 5027338: The MCP server Clients and Sessions tab now leads with active session and client counts, and renders both listings as searchable, filterable, sortable tables paginated ten rows at a time, with member avatars and creation dates on sessions. The clients table reports how many active sessions each client holds, backed by a new `active_session_count` field on the user session clients API, and clicking that count narrows both listings to that client behind a clear-filter bar.

### Patch Changes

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

## 0.103.0

### Minor Changes

- e136806: MCP server detail pages gain a Clients and Sessions tab, which lists the clients registered against the server's session issuer alongside its active sessions, and takes over the user-sessions listing that previously sat under authentication settings. CIMD-resolved OAuth clients are now distinguished from DCR-registered ones in the dashboard.
- 76592ef: Rework the toolset OAuth configuration UI now that the OAuth proxy provider system is removed. The "Configure OAuth" wizard keeps its structure, but its custom path now provisions a user session issuer (creating a remote_session_issuer + remote_session_client and linking the toolset) instead of an OAuth proxy server; the external-OAuth path is unchanged. The separate migrate-from-proxy modal and the Platform/Edit OAuth-proxy modals are removed.
- f6df724: Add opencode to the managed tools list on the device agent fleet
  configuration page, with the same off/user/managed enforcement layer
  selection as the other supported tools.
- d80c633: Restyle the dashboard to the new editorial design language: flat square
  surfaces with hairline borders, serif display page titles with area
  micro-labels, unified uppercase table headers, colorized metric tiles, a
  restrained ink-and-brand chart palette with a dark-mode ramp, muted avatar
  tints, and a styled not-found page for unmatched routes.
- 46a645f: Platform admins can now consolidate an organization's remote identity provider onto the shared platform catalog entry for the same upstream. A new Convergence tab on a platform provider lists the organizations running their own provider for that upstream, along with how many clients would move and any metadata differences, and consolidating one re-points those clients without anyone having to sign in again. Providers whose issuer URL differs only by a trailing slash or an explicit default port now count as the same upstream, since those near-duplicates are the ones most worth folding together.

### Patch Changes

- 04679cd: Show Agent Plugins compatibility status and portable ZIP downloads on plugin list and detail pages.
- 7b746d3: Fix AI Integrations poll-cadence labels to match actual sync intervals: Anthropic Compliance activity feed now reads "Every 5m" (was "Every 10m"), Claude Chat usage/cost metrics now read "Every 4h" (was "Hourly"), and Codex & ChatGPT cost metrics now read "Every 5m" (was "Hourly").
- a9dd912: Clean up the floating "Bulk actions" toolbar on Risk Events and Risk
  Overview category tables: removed the doubled border (the toolbar and its
  "Bulk actions" trigger button each had their own), which read as a boxy
  nested-border look, in favor of a single borderless pill with just a
  shadow. Also insets the toolbar a few pixels from the table's header row
  instead of sitting flush against its top edge.
- b6e2941: Extend the brand-mesh surface treatment from the project home assistant
  card to the full `/chat` landing page: the same neutral card-to-background
  gradient with the brand rainbow breathing in from the top-right corner and
  a film-grain wash. The decorative layers are now a shared `BrandMeshLayers`
  component so the two surfaces can't drift apart, and the landing's scroll
  container moved to an inner wrapper so the mesh and the back button stay
  pinned while the content scrolls.
- 0c1e8b6: Update the macOS setup walkthrough on the Device Agent page to install from
  the signed `.pkg` instead of the retired curl-download-and-chmod script. The pkg installs the daemon, CLI, menu-bar UI, and privileged
  helper together and registers its own LaunchAgents, so the walkthrough now
  covers a manual `installer` run or a normal MDM Package push instead of a
  separate download/chmod/service-register sequence. Windows and Linux are
  unaffected — they still ship as raw binaries.

  Also makes Device Agent the default choice (instead of Manual Setup) on the
  "Instrument agent platforms" onboarding step, and drops its "Preview"
  badge — it's out of preview.

- 8a85b99: Relabel the amber badge that marks platform-admin-only UI from "Dev" to
  "Internal Admin". The badge appears on the platform admin toolbar and on
  admin-only fields of the device agent configuration page; "Dev" read as
  "development build" rather than "visible to Speakeasy staff only", which
  is what it actually means. Renamed the component to `InternalAdminBadge`
  to match.
- 0fad940: Stop the Policy Center table from printing the same thing twice per row. The "Categories / Prompt" column has been folded into the policy column as a second line that only appears when the policy name doesn't already convey it — so "Secrets Exposure Flagger" no longer sits next to "Secrets", and a prompt-based policy whose name is an excerpt of its guardrail shows the name alone. Policies whose name omits a category (or whose guardrail says more than its name) still show the detail, now with the freed-up width.
- 6ff5ca0: Add user-opted-in automatic remote session token refresh and hide its organization settings until enabled.
- 793abde: Public skill share links now use your custom domain when one is verified and activated. The share page (and a raw SKILL.md download) is served at `https://<your-domain>/shared/skills/<token>`, scoped so a domain can only ever serve skills belonging to its own organization, and the dashboard copies links with the custom domain automatically.
- bb83418: Make clickable table rows keyboard-focusable and activatable with Enter or Space.

## 0.102.0

### Minor Changes

- 546c449: Collect a work email on the sign-up page and hand it to the hosted AuthKit
  screen. `auth.login` takes an optional `email`; when a login carries a company
  name — the marker that it began on `/sign-up` — the server sets WorkOS's
  `login_hint` so the email field arrives pre-filled, and `screen_hint=sign-up` so
  the user lands on the sign-up screen rather than sign-in. The email is validated
  before the login nonce is minted and is never stored. The call to action now
  reads "Start Trial"; it previously named a single identity provider, which
  misdescribed a hand-off that has always been generic.
- 54755b5: Add a Device Agent configuration tab for organization administrators to choose
  per-tool enforcement layers, release policy, and reconciliation cadence.
- 13301b5: Add a self-serve path into the shared read-only demo organization. A new `auth.enterDemo` endpoint switches any authenticated session into the demo org (no membership required); request auth, grant resolution, and member/role listings gain demo carve-outs; the demo org always enforces a fixed read-only scope set with a verb-based write guard as backstop. The dashboard gains an `/explore-demo` entry route, an "explore a live demo org" link on the book-a-demo gate, and a demo banner whose exit switches back to the user's own organization without logging out.
- 909b466: The External Services page is now organization-scoped: org admins register how Gram authenticates into their own cloud account, behind a new `customer_managed_encryption_keys` entitlement enforced on both `externalCredentials` and `externalKeys`. The platform-admin UI is removed, though its endpoints remain for HTTP-only management. Two new methods support verification: `externalCredentials.verifyGcpIam` probes that Gram can actually impersonate the named service account, and `externalCredentials.getGcpSetupInfo` reports the Gram service account a customer must grant `roles/iam.serviceAccountTokenCreator` to.
- f95d50f: Platform admins can now curate the shared remote identity provider catalog from the dashboard, under a new Platform Admin section in the sidebar: list, create, edit, refresh discoverable metadata, and delete the providers that every organization inherits. The listing reports platform-owned and tenant-owned client counts separately, so a delete that will be refused says up front which blockers the admin can clear and which belong to an organization. `adminRemoteSessions.listGlobalIssuers` and `adminRemoteSessions.getGlobalIssuer` now return both counts alongside the issuer. Organizations can register a client against an inherited platform provider straight from their own provider list.
- 546c449: Add a `/sign-up` page that collects the company name before handing off to the
  identity provider. `auth.login` takes an optional `org_name` param; when set, the
  server validates it and stashes a signup intent against the login nonce, then
  creates the organization during the auth callback once the identity provider has
  answered. The name never travels through a redirect param or the address bar, and
  a failed signup returns to `/sign-up` rather than `/register`. Signup attempts and
  the resulting org creation are captured as `onboarding_event` / `new_org_created`
  with `created_via: "signup"` so the funnel can be measured end to end.
- ca3e972: Show active trial status in the project and organization navigation, including the current trial day, remaining days, elapsed progress, and a link to Sales.

### Patch Changes

- 847a496: Adding Figma from the MCP catalog now connects your project directly to Figma's official server instead of routing through a proxy, so there's nothing to authorize or allowlist.
- 0afb752: Import ChatGPT conversations from the OpenAI Compliance Logs Platform. A new `chatgpt_compliance` AI-integration provider polls workspace-scoped `CONVERSATION_MESSAGE` log files (the supported successor to the deprecated stateful conversations endpoint) and persists them as external chats and messages — the same tables and Agent Sessions surface the Anthropic compliance import feeds. The provider is separate from `codex_compliance` because the scopes differ: COSTS files are per API organization while conversation logs are per ChatGPT workspace, so the new config takes a workspace UUID. Includes the workspace-scoped compliance client, Temporal schedule wiring, and a "ChatGPT Conversations" integration card in org settings.
- 7fd5e1a: Classify Codex account identity and billing mode (DNO-734). Codex sessions on
  every capture path (legacy hooks, OTEL logs, ingest adapter) now stamp
  account_type from email resolution — resolved work email is team, anything
  else personal — and team sessions resolve the org-level billing mode declared
  on the codex_compliance integration config (the session provider "openai" now
  maps to that config, fixing the mapping bug that made the config's
  billing_mode unreachable). Compliance COSTS import rows (codex and
  ChatGPT/Work) carry account_type=team and the config's billing mode directly.
  The estimated-cost tooltip copy mentions ChatGPT plans alongside Claude's.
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
- 230744c: Refresh the Codex setup copy for the unified ChatGPT desktop app (DNO-737).
  The tile referred to a standalone "Codex desktop app" that OpenAI has since
  merged into the ChatGPT app, and now states that Codex mode there is covered
  while Chat and Work modes are not — those are captured through the OpenAI
  Compliance API integration instead. The two OpenAI hook/plugin doc links were
  redirecting and now point at their current destinations.
- 547bb72: Reduce the Skills table to its most useful overview columns and rebalance their widths for easier scanning.
- da7e758: Display enabled warning policies in the Shadow MCP inventory status card.
- f926dc1: Add project-scoped LiteLLM integration provisioning, key rotation, revocation, and lifecycle metadata APIs.
- 20662cc: The project sidebar now keeps nav groups collapsed by default: only the group containing the current page opens automatically, and a new chevron on each group header lets you pin other groups open without navigating. Vertical spacing between and within groups is tighter, so more of the nav fits on screen.
- ff02538: Make the root TypeScript check pass and keep generated SDK warnings out of dashboard linting.
- 817174d: Make RBAC always on, provision built-in roles and grants for new organizations,
  and assign the first organization user the Admin role.
- 9f35728: Make Skills table columns sortable from their headers while preserving recently updated as the default order.
- ba561ad: Webhooks are now available to every organization, marked Beta. The Webhooks page
  no longer shows a preview gate, and delivery is controlled solely by the
  organization's own webhooks toggle.

## 0.101.0

### Minor Changes

- 73b9590: Requests and approvals now understand allow-all shadow MCP policies. Approving a bypass request (from the approvals page or the inventory review flow) on an allow_all policy revokes the server URL's risk_policy:block grant — a project-wide unblock with no principal-scoped bypass grants. Revoking restores the block grant; denying leaves it untouched. The request status change is audited like every other bypass-request decision. The approval UIs skip the audience/policy pickers for these requests and explain that approval unblocks the server for everyone in the project.
- bd3aac6: Shadow MCP inventory and status surfaces are now disposition-aware. Under an allow-all policy the inventory reports servers as allowed by default and blocked only when a block rule lists them, the policy status banner explains the allow-by-default posture, and the primary per-server action flips from managing allow rules to Block Server / Unblock Server — which add and remove the policy's risk_policy:block grants through dedicated inventory endpoints.

## 0.100.0

### Minor Changes

- 944c4df: Shadow MCP policy creation now offers a default-disposition choice: Block all servers (allow exceptions) or Allow all servers (block exceptions). The server selector flips between picking allowed and blocked servers to match, and the disposition is shown read-only when editing since switching posture requires deleting and recreating the policy.
- b131cea: Project assistant tool calls now render Claude-style: the assistant precedes each tool batch with a terse activity phrase ("Investigating failures in the last 30 days") which becomes the heading of a single collapsed tool group. Consecutive batches merge into one group whose heading advances (with shimmer) as the investigation progresses, groups never auto-expand, and the global thinking loader hides while a tool group is streaming. The dashboard output-channel guidance instructs the model to emit the phrase before every tool call.
- 41626e6: Add a contract value estimator to the TUM Contract section of the billing page (platform admin only). It approximates what an enterprise account is worth under either commercial model — a committed platform fee with tiered overage, or uncommitted pay-as-you-go — off the org's observed tokens under management, and flags accounts whose overage has grown large enough relative to their base contract to warrant an expansion conversation.

### Patch Changes

- 6ca548f: Add the `chatgpt` and `chatgpt-work` sources to the product-surface taxonomy now that ChatGPT/Work compliance usage is admitted to the summaries. The compliance importer now routes Work rows to the `chatgpt-work` hook source (ChatGPT and unknown surfaces stay `chatgpt`) so the per-product split survives summarization — hook_source is a summary GROUP BY dimension while the raw `codex.compliance.product` attribute is not, and summaries outlive the raw-row TTL. Also: a `chatgpt` chat source alias, ChatGPT/ChatGPT Work labels and the OpenAI mark in the dashboard label/icon maps and onboarding live-tail, broadened "OpenAI Compliance Logs" settings copy, and local seed fixtures emitting compliance-shaped `chatgpt:usage:metrics` rows for both products.
- dd9e519: Announce the contract estimator's load failure to screen readers. The message replaces a loading skeleton after the page has settled, so without a live region there was no indication the estimate had failed or that reloading was the way to recover.

## 0.99.0

### Minor Changes

- c0395b5: Selectively extract high-value, reusable business memories from completed chats, omit semantic duplicates, and add an organization-admin corpus browser with semantic search, source-transcript navigation, and a complete content-scope tree with distinct-memory counts.

### Patch Changes

- d243364: The billing page's usage card now follows the selected time range instead of always showing the full billing cycle. A custom range (typed, calendar-picked, or bar-click drill-down) shows the range's billed tokens, a time-attributed overage figure (tokens recorded after the cycle's cumulative usage crossed the allowance, crossing day prorated), and the per-unit average over the range window; the allowance figure, percentage, and meter remain cycle-only concepts and hide on partial ranges. The details table's Overage column uses the same attribution for ranges instead of showing an em dash, so the card and table always agree.
- 57ff66a: Add a typed, reactive PostHog feature-flag hook that distinguishes loading, enabled, disabled, missing, and error states. Project navigation now uses the hook as an integration proof while preserving existing opt-in and opt-out behavior.

## 0.98.0

### Minor Changes

- 3b66258: Custom domains can now route their root URL to a default MCP server. Pick one of the domain's MCP endpoints as the default and `https://your-domain.com/` serves that server directly — MCP clients connect at the root and browsers see the installation page — while renaming the endpoint's slug updates the routing automatically. Custom domains can also serve an OpenAI app-submission verification token at `/.well-known/openai-apps-challenge`, so ChatGPT app reviews can verify domain ownership without any changes on your site. Both settings live on the custom domain page; the default server can also be set from an MCP server's own settings.

### Patch Changes

- 80b855f: Stop enumerating supported coding agents (Cursor, Claude Code, Codex, …) in Shadow MCP detector copy and other user-facing product strings. Prefer generic wording so new agents like opencode do not require list updates.

## 0.97.0

### Minor Changes

- 2822d51: `remoteSessionIssuers.get` can now look an identity provider up by its upstream issuer URL, returning the one the project would use (preferring project over organization over platform) or 404 when nothing describes that URL yet. The dashboard's automatic setup flows use it to decide whether to reuse an existing provider instead of scanning the provider list in the browser, which also lets them reuse platform-catalog providers for the first time.
- 56aa9f2: Restructure the Device Agent MDM integrations page around the source → coverage → destination pipeline. A pipeline banner shows live connected counts (updating as connections are enabled/disabled) and the org-wide fleet coverage, over two role-labeled groups. Detail pages are now role-specific: inventory sources keep their device inventory and "synced" language, while evidence destinations drop the inventory table (a sink owns no devices), show what they publish org-wide, use "pushed" language, and surface a "Fleet sourced from" breakdown linking to the sources that feed them.
- 5bf2d45: Select project skills as additional context for an individual Project Assistant turn.

### Patch Changes

- 936828a: Fix the agent-coverage meter reading as far more filled than its real percentage in dark mode. The track used `bg-muted`, which collapses to the card color in dark mode, hiding the uncovered remainder so the filled portion looked much larger than its true share. The track now uses a foreground tint that stays visible on both light and dark grounds.
- b5f47cb: Tuck optional device-integration settings behind an "Advanced" disclosure in the connect/configure sheet, so the default view shows only the required fields (e.g. Drata is just Region + API Key + Test — the Custom Connection ID is created automatically). Driven by the descriptor's `required` flag, so it applies to every provider; the section auto-expands when an optional field already holds a value.
- 19f2841: Apply RBAC grants regardless of account tier and remove the dashboard rollout flag.
- 1a74d9d: Restore external OAuth configuration on eligible MCP server authentication pages.
- 36aa306: Improve external OAuth setup with automatic metadata discovery, inline validation, connection testing, and clearer authentication actions.
- 1ad71b0: Hide Microsoft Intune from the MDM integrations UI until it is fully supported — a central `isProviderVisible` filter removes hidden providers from the list, the pipeline source count, the fleet-source breakdown, and direct-URL access, while leaving backend registration untouched. Also pluralize the pipeline agent-input label to "Active agents" and label its source as "reported by device agent".
- b5f47cb: Hide the Vanta evidence-push provider from the MDM integrations UI until a supported path exists — Vanta does not support custom resources for partner-built integrations. Uses the existing `isProviderVisible` frontend gate, so backend registration is untouched and revealing it later is a one-line change.

## 0.96.0

### Minor Changes

- 4bf8450: Let tenants inherit and attach clients to platform (global) remote identity providers while the issuers themselves stay read-only, and keep tenant clients on a platform issuer fully manageable through the organization-admin surface. The dashboard renders the new `Platform` tier and resolves issuers by `project > organization > platform` precedence.
- 725bfaa: Skill edit suggestions now support batch apply: select individual proposed changes and apply them together as a single new version. The batch controls moved from the per-change comment box to a control bar above the diff.
- 598799f: Add the MDM Integrations dashboard: an org-level catalog page listing MDM
  and compliance providers from the backend registry, with a credential sheet
  rendered from each provider's field spec (secret values masked and
  write-only), a save → test-connection → enable flow, and per-schedule sync
  status with pause/resume and sync-now controls. The Device Agent page gains a
  coverage section joining MDM-managed devices against agent heartbeats, with
  per-bucket summary tiles and a filterable device list that visually
  distinguishes the stale-agent drift case. Both surfaces are gated behind the
  `gram-device-integrations` PostHog flag.
- 432d06c: feat: device-level agent coverage behind a rollout flag

  Coverage can now match a device's hardware serial against per-device agent
  heartbeats instead of its assigned-user email, falling back to email when no
  serial match exists. Adds an `agent_other_device` bucket for "the user runs
  the agent, just not on this machine", and an `attestation` field so clients
  word the coverage claim to match the mode. Gated per org by the
  `device-level-coverage` PostHog flag; evidence pushes stay user-level until
  the sink field names change with them.

- 811d494: automatically publish tool metadata from dashboard
- a1e2015: opencode observability: surface opencode as a hook source in the dashboard (icon, platform filters) and add its install instructions to the setup flow.
- ce74cd3: Paginate scored skill sessions, collapse their table by default, and link chats to the agent sessions explorer.
- 43018c5: permission remote MCP tools by name in the role editor

### Patch Changes

- 7147f70: Persist edits made from the Playground's Add/Manage Tools dialog. Failed edits remain open for retry instead of reporting success before the update is saved.
- b6d3a27: Add skill feedback metrics, grouped review evidence, and manually triggered suggestion analysis.
- 703756b: Add `fetchMetadata` and `refreshMetadata` across all three remote identity provider tiers. `fetchMetadata` is keyed by issuer URL and persists nothing, as the pre-create step; `refreshMetadata` is keyed by issuer id and re-reads an existing provider's RFC 8414 document, persisting only discovered values (endpoints, the `*_supported` arrays, `client_id_metadata_document_supported`, and the documentation URLs) while leaving Gram's own behavior and display fields untouched. A "Refresh Discoverable Metadata" action is available from the Remote Identity Providers listing.
- c93a9e1: Show the judge's rationale for prompt injection and prompt-based policy findings in Risk Events and the risk overview category drill-down, and drop the rule label for those findings since it only restated the category.
- 023bec6: Use the searchable multi-select skill picker when attaching skills to assistants.
- 6cc0201: Redesign the "Book a demo" enterprise gate on the shared auth shell, so it matches the login, register, and switch-organization screens. The page now carries the brand gradient strip, the control-plane header with a Log out action, and the animated governed-agent session alongside the booking card. The Cal.com embed is framed as a native booking card — its own theme variables are set from the auth-brand palette so the calendar reads as part of the page rather than an embedded iframe — and the details handed to the calendar are footnoted underneath.

  The embed's appearance settings are now sent through Cal's `ui` instruction. They were previously passed as prefill config, where Cal ignored them, so the embed had been rendering its own event-title block over the card header and none of the brand colors were applied.

- 7734a63: Chart skill activations by version across the rolling 30-day window.
- 4225015: Custom domains that stay unhealthy for over a week (7+ consecutive failed daily checks) are now automatically disabled: their routing and TLS certificate are removed, and the dashboard explains what went wrong and walks admins through fixing the issue and reverifying the domain. Gram-side check failures never count toward disabling.
- d3ad7d3: Add the device integrations framework: a capability-based provider registry (`InventorySource` for MDM fleet pulls, `EvidenceSink` for compliance evidence pushes) and a new `deviceIntegrations` management service. Organizations can connect a provider with secret credentials stored as an encrypted write-only document and non-secret settings kept readable, validated against the provider's declared field spec; credential rotation updates the config in place so synced device inventory is never orphaned. The service exposes provider discovery (credential specs drive dashboard form rendering), config CRUD with audit logging, a bounded test-connection probe through the SSRF-hardened guardian client, per-schedule state with distinct user-disable and system-auto-pause semantics, and agent-coverage reads: a bucketed summary (active / stale / no agent / no email / unresolved / missing, plus unmanaged agent users) and a paginated device listing, both computed as read-time joins between MDM inventory and the per-user agent heartbeat.

  Settings updates merge per key with the stored document (omitted keys keep their values), credential rotation resets the schedules' sync execution state and pushed-snapshot digest, and audit before-snapshots are read inside the upsert transaction. The dashboard's OTel forwarding section is updated for a generated SDK type rename.

- 3558aa7: Device integrations: enabling a connection (and "Sync now") triggers the
  sync coordinator immediately instead of waiting for its next tick; the
  configure sheet disables the connection test while the draft has unsaved
  changes and explains that tests run against saved credentials; managed
  device and schedule tables get properly spaced empty states; and the Iru
  provider rejects the tenant console URL with an error naming the correct
  API URL.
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
- c5ca622: Add the Jamf Pro inventory-source provider to the device integrations framework, plus its dashboard presentation entry (Apple-fleet icon and console setup steps for minting the least-privilege API client). Organizations connect a Jamf Cloud tenant with an instance URL and least-privilege API Client credentials (an API Role with only "Read Computers"); the provider authenticates via the OAuth client-credentials grant with the token cached until expiry, pulls the computer inventory in stably ordered, section-filtered pages, and maps each device's serial, hostname, OS, assigned-user email, and last check-in into the managed-device store — preserving the full vendor record. Credential rejections, including tokens expiring mid-pull, classify as auth errors feeding the scheduler's auto-pause streak, and every API request carries the unique User-Agent header the Jamf Technology Partner Program requires.
- df696de: Page the skills table and move its default search, filters, and sorting to the server.
- 8eafabf: Tunneled MCP servers can now be published with public visibility, letting anyone call them anonymously with no login. Turn on **Public Access** for a tunnel source, then set an MCP server fronting it to Public. Public tunneled servers expose every tool to the open internet, so a high-friction confirmation guards the toggle and the MCP server visibility control stays locked to Private until the source opts in.
- 3f11ea3: Remove the unused Redis-backed Shadow MCP access-rule and approval-request API in favor of risk policy bypass grants.
- d960f03: Show the required permission on the page-level access-restricted screen. A "What access do I need?" disclosure expands into a bordered panel naming the scopes an organization admin can grant, so a blocked user knows what to ask for instead of just being told they lack access.
- ea27950: Prioritize addable skills and add search to the plugin skill picker.
- 074cb4b: Show the skill efficacy methodology in the dashboard instead of linking to GitHub.
- 4f941e2: Label skill version history actions as rollbacks or roll-forwards relative to the current version.
- d9fe35f: Redesign the switch-organization screen and the no-access gate on the new auth shell. The dropdown is replaced with a selectable organization list that pins the current org under a "Current" chip, the gate variant shows a no-access banner for the blocked org above the switchable list, and both screens get a Log out link in the shell header.
- 8880982: Polish trial-facing setup and administration surfaces: use current Speakeasy
  branding on public install pages, return an empty custom-domain list without a
  404, remove invalid DOM and SVG attributes, explain unavailable collection
  installs, and focus observability setup on supported integrations.
- b3d06d1: Explain tokens under management on the billing page with the same definition as the public billing docs, and link the info affordances straight to that docs section.

## 0.95.0

### Minor Changes

- 861e650: Add on-demand LLM session summaries (`chat.summarize`) and pin controls on Agent Sessions: persisted summaries in the session side panel, pin/unpin on list rows and the detail sheet, and a Pinned filter.
- 03b0c2e: Add platform-admin management of Gram's own platform-level external credentials (starting with the ambient GCP identity) via a new `adminExternalCredentials` API (create, read, update, delete) and an "External Services" section in the organization settings with a creation sheet and a per-credential detail page. Includes a live "who am I" Verify probe backed by a reusable `gcpauth` identity resolver.
- 084cc71: Add Budgets v1: org-scoped per-person budget rules with CEL actor targeting over directory-synced attributes. A periodic Temporal evaluator sums each matched actor's LLM spend from ClickHouse against the rule's per-person limit for UTC calendar windows, records warning/breach events, and publishes circuit state to Redis. Rules with action=block deny the blocked user's Claude Code traffic (UserPromptSubmit and PreToolUse, before risk-policy scans) until the window resets. Rules are append-only version snapshots: editing archives the current version row and creates a successor (version + 1), and rules are archived — never deleted — so historical events always resolve to the exact config that fired them. In the dashboard, Budgets renders as a tab on the Costs page wired to the new `spendrules` management API (rule create/edit/archive, live actor preview, overview cards, events tab); the tab only appears when the `gram-budgets-page` PostHog flag is enabled, so the surface can be released to select users.
- 5aaea21: Upgrade the dashboard chat runtime to AI SDK 7, including matching major
  versions of the AI SDK integrations and OpenRouter provider plus the AI SDK
  7-compatible assistant-ui adapter.

### Patch Changes

- f1d60da: Add a platform-admin surface for the chat analysis pipeline's per-organization settings. A new `adminChatAnalysis` management service (`getSettings` / `upsertWorkUnitsSettings`, session-only, gated on the platform-admin flag) reads and writes the organization's `chat_analysis_settings` row for the work-units judge, taking the same organization advisory lock the reservation transaction holds and recording before/after audit snapshots under the new `chat_analysis_settings` subject. The developer toolkit's Features tab gains a matching "Work Units Chat Analysis" section: an org-wide enable/disable control plus the daily evaluation cap, with a suggested cap prefilled when enabling an organization that never had one. A third method, `triggerAnalysis`, wakes the chat analysis coordinator of every project in the organization on demand — surfaced as a "Run now" button in the same section — so an admin can start a pass immediately instead of waiting for a chat write or the periodic sweep.
- 465c861: Add an All / Pinned view toggle on Agent Sessions so pinned sessions have a dedicated list instead of living only behind a filter chip.
- 118b7bc: Make common relative date ranges on the Billing page work without an AI request, including "this month", "this year", and "since July 1".
- e1b188a: `chat.load` now accepts a producer-scoped API key (`Gram-Key`) in addition to a dashboard session and a chat-session token, so backend integrations can pull chat transcripts programmatically without a browser session. Only a **direct** producer API key is treated as a first-party project credential: like the dashboard session (and the way RBAC already exempts API keys via `ShouldEnforce`), it can load any chat in its project, including chats owned by an external user. External-user callers and chat-session tokens stay owner-matched even when the token carries the minting key's `APIKeyID`, and the project/org boundary still applies. The dashboard's producer key-scope description now notes it can export chat transcripts, and the endpoint is added to the public SDK/docs allowlist so its API-key auth is captured in the published API docs.
- ffae6fa: Add daily custom-domain routing and TLS certificate health checks in an observation-only first release: checks log their findings, including the admin notifications a future release will send, without persisting health state or emailing anyone yet. The dashboard groundwork for health warnings and a manual recheck ships alongside but stays dormant until observation ends.
- cb9189c: Add Claude Opus 5 (`anthropic/claude-opus-5`) to the supported model catalog and make it the default for in-app chat and newly created assistants. Specialized judge, embedding, and other purpose-specific model selections remain unchanged.
- 5ebeba4: Redesign the login and register screens with the Speakeasy website styling. The left pane replaces the static platform diagram with an animated agent-session walkthrough — a Connected-to-Speakeasy banner followed by five governed policy decisions (grant, flag, deny, hold, audit) lighting up on a loop under a Tobias display headline — and the right pane becomes a white panel with the Speakeasy lockup, pill CTA for SSO login (or the organization creation form on register), and the brand gradient strip across the top of the screen.
- b87e3a4: Make the MCP environment variable "Import .env" control open a local file picker, populate one secret row per assignment, and report invalid files instead of doing nothing.
- 16d009d: Point the profile menu's "Platform Status" link at `https://status.speakeasy.com/`, matching the domain the status page now lives on (the neighbouring Roadmap link already uses `speakeasy.com`).
- 74cf920: Move the detection sensitivity slider from its own policy-editor stage into the Detect stage. The slider now appears as a card below the detector categories, only while a confidence-scored category (Financial, PII, Government IDs, Healthcare, or Off-Policy) is enabled, and the standard policy flow shrinks to Detect → Scope → Action → Review. The slider help text no longer references internal engine names.
- ad71caf: Dead or mistyped public skill share links now show the page's friendly "This skill isn't available" state instead of the full-page crash screen. The crash screen's debug details also redact capability tokens from error messages and request URLs so a share token is never displayed verbatim.
- ffd219f: Send a robots noindex signal for the whole dashboard host: the app shell now carries `<meta name="robots" content="noindex, nofollow">` and nginx adds a matching `X-Robots-Tag` header (including on error responses). Nothing on the host wants search indexing — the app is behind login and `/shared/*` pages are tokenized public share links.

## 0.94.0

### Minor Changes

- cc076e2: Serve the Employee Enrollment list from the pre-aggregated `attribute_metrics_summaries` view (DNO-618). `telemetry.searchUsers` gains a `source` level: `logs` (default, unchanged) scans raw `telemetry_logs`, while `agent_metrics` reads the pre-aggregated view — canonical observed agent usage (Claude Code, Codex, Cursor, Claude Chat), keyed by email — which is far cheaper (the enrollment query drops from ~seconds to tens of milliseconds on large projects). Identities that never carry an email in the window (which have no token usage) are surfaced separately from raw logs with activity but no token counts, so unknown users stay visible.

  Note the enrollment token numbers change: they now reflect the same canonical agent-usage measure the costs/billing pages use, rather than the previous raw `gen_ai.usage.*` sum that mixed in Gram-hosted completions and duplicate usage-metric rows while missing Claude Code OTEL usage. Only the enrollment list opts in via `source=agent_metrics`; all other `searchUsers` consumers are unchanged.

### Patch Changes

- 5e8e13f: Speed up the Employee Enrollment page (DNO-618). `telemetry.searchUsers` gains a `metrics` level: `full` (default, unchanged) computes the complete set of aggregates, while `basic` projects only user identity, first/last activity, input/output token sums, and the raw user ids the account-enrichment join needs — skipping the per-tool and per-hook-source map aggregations (`sumMapIf`), chat-cardinality (`uniqExactIf`), and cost/cache/avg columns that dominate the per-row ClickHouse work. The enrollment list, which renders only the lean fields (linked accounts come from Postgres), now requests `basic`, so its query no longer builds breakdowns it discards.
- b8d43ac: Fix the Employee Enrollment page showing enrolled employees with 0 tokens (their usage appearing under "Unknown users" instead). When a member's telemetry splits across identity keys — an opaque user_id with no email (e.g. Gram tool calls) plus their email (Claude/Cursor usage) — the id-keyed, token-less summary was shadowing the member's token-bearing email summary. `buildEmployees` now matches a member against both their id and their email and merges the results, so their tokens, activity, and linked accounts are attributed correctly and their usage is no longer orphaned into the unattributed list.
- c773dae: Keep MultiSelect trigger controls inside the container: selected badges now
  shrink and truncate long labels with an ellipsis instead of pushing the
  clear "X" and dropdown chevron past the right edge, as seen on the plugin
  Manage assignments sheet.
- e62d157: Add organization Skills settings for content upload and efficacy sampling.

## 0.93.0

### Minor Changes

- c08521f: Expose per-schedule state for AI integrations and rebuild the dashboard page around it. New aiIntegrations.listSchedules, setScheduleEnabled, and retrySchedule endpoints surface each sync schedule's status (pending/success/failed/auto-paused/disabled), last error, and timestamps, backed by a new user-controlled disabled_at pause that is independent of auto-pause. Each schedule also carries a backend-owned product-level stream identifier and kind (e.g. claude.chat.message events, cursor.usage and claude.chat.cost.usd metrics). The AI Integrations dashboard section moves to a dedicated page with one expandable row per provider connection showing its event and metric streams, each with live status, inline errors, retry, an independent pause toggle, and a link to where the imported data lands.
- 8567fb6: Promote OpenAI Codex to a supported platform in the onboarding "Instrument agent platforms" step. The tile now covers both the Codex CLI and the Codex desktop app, and its walkthrough documents the two required steps: deploying the Speakeasy device agent via MDM (linking out to the device agent setup page) and forwarding Codex OpenTelemetry logs to Speakeasy. Also refreshes the "coming soon" list (adds opencode, Devin, and Mistral; drops AWS Bedrock) ahead of those integrations landing, and makes the onboarding stepper's step numbers clickable to preview any step (forward or back) without advancing onboarding progress.
- 572392a: Restructure the costs explorer around a stacked cost-over-time chart and one unified control bar. The chart (the billing token-usage panel generalized into a shared `StackedTimeSeriesPanel`) stacks daily spend by the current breakdown axis, with weekly/monthly bars for week-over-week comparison and click/drag drill-down into a date range. The search box, breakdown axis track, CSV export, a new Reset button, the dataset selector, and the date-range picker now form a two-row control bar under the headline stats that pins to the top of the page when scrolled past. Re-pivoting or drilling updates the page in place instead of flashing back to skeletons. The billing page renders through the same shared chart with no visual change, and `Page.Toolbar` gains multi-row (`Row`/`Leading`) composition.
- ccdc7f4: Add project skill efficacy, activation, attributed session cost, estimated savings, trends, and scored-session insights.
- a07dcff: Make the Shadow MCP detector mutually exclusive with other built-in policy detectors in create and edit flows, with disabled-switch tooltips explaining how to change the selection.
- e980481: Add atomic Shadow MCP policy setup with project inventory URL selection, searchable modal review, and URL allow-rule reconciliation.
- fd17ed6: Split the tool-usage summary into per-panel endpoints so the MCP & Tools dashboard streams in each card as its data arrives instead of blocking on the slowest aggregate (INC-417).

  `getToolUsageSummary` now has seven sibling endpoints — `getToolUsageTotals`, `getToolUsageTargets`, `getToolUsageUsers`, `getToolUsageTargetTimeSeries`, `getToolUsageUserTimeSeries`, `getToolUsageUsersByTarget`, and `getToolUsageTargetToolBreakdown` — each returning one section of the summary from the same shared query helpers and filter payload. The aggregate endpoint is unchanged for the platform agent tool that wants everything in one call. The MCP & Tools page fetches the seven sections in parallel (the cheap totals query gates the page shell; each panel shows its own loading skeleton and, if its section query fails, its own error state rather than a misleading empty chart), and the MCP overview "Top users" table now fetches only the users section it needs.

### Patch Changes

- 3ca88b2: Add organizationRemoteSessionIssuers.migrate API and UI to consolidate two remote identity providers that point at the same upstream authorization server, re-pointing the source's clients onto the target and soft-deleting the source without forcing anyone to re-authenticate
- 3203363: Fix Claude Desktop agent sessions showing an opaque user ID instead of the user's name. The Anthropic compliance import no longer clobbers a previously resolved chat owner when a later sync activity carries no actor identity (empty strings defeated the upsert's COALESCE guard — NULL is passed instead), and connected-user email resolution is now case-insensitive on both the server and the dashboard. When a session's owner still can't be matched to an org member, the agent-sessions list and session details now show a tooltip explaining why.
- 041e7af: feat: add Codex compliance cost polling
- c2e07e2: Remove stale references to the retired prompt-injection ML classifier. Dashboard copy and the managed-assistant instructions now describe the LLM judge, which has been the only prompt-injection engine since the classifier and heuristics were dropped.
- bb9aac8: Enable project assistants in the dashboard to emit Elements chart and generative UI blocks by sharing the canonical widget prompts between the client and server.
- 96f7f73: Skill summaries now stay in sync with the current version: publishing a new version — whether recorded manually or captured from a session — updates the skill's registry summary from the manifest description, so skills captured before their contents arrived no longer show "No summary" forever. The dashboard's Add Skills dialog on the plugin page is now a multi-select that batches distributions, keeps skills without a distributable version listed but disabled with the reason and a Fix link, and the skill page's distribution banner turns red and explains what blocks distribution when a skill has no versions or none pass validation. Version badges in the version history table no longer overlap the Validity column.

## 0.92.0

### Minor Changes

- ce5571d: Rename and edit captured skills, preserve immutable version lineage, and expose curation controls in the dashboard.
- 7728555: Playground: tunneled MCP servers can now be selected and chatted with (behind the `gram-tunneled-mcp` flag).

### Patch Changes

- 792f487: Fix a crash in the policy scope traffic preview when a matched message produced no highlight spans.
- 2d80662: Add a "What's shipped this week on the platform?" suggestion to the chat landing page and the project assistant's slash-command menu. Picking it starts a session that asks the assistant to check the changelog for the week's platform releases.
- eacabda: Make the cost explorer's breakdown machinery treat the "(unset)" bucket as a first-class group everywhere, fixing the hidden Account Type breakdown on drilled slices that mix classified and unclassified spend (DNO-425).

  Server: telemetry.query's dimension_values now keeps the '' bucket for every groupable dimension — it is the "(unset)" row a breakdown by that dimension renders, so consumers can count it. Only dimensions where '' means "not applicable" (the Claude attribution cuts and query_source, flagged in the dimension registry) still drop it. Empty role/group arrays likewise surface as the "(unset)" bucket.

  Dashboard: the breakdown axis is resolved against the slice's actual group counts by one shared resolver, at drill time (using the clicked row's dimension values) and on load — a division whose spend all sits in one department lands directly on its users with no Department selector, while a division splitting into a named department plus department-less spend keeps the Department cut (previously hidden). The entity/detail query no longer depends on the axis (removing an internal resolution cycle), grouped queries wait for the resolved axis instead of fetching twice, a `?by=` naming a pinned or un-splittable dimension falls back to the level's default, and the URL is rewritten in place whenever the rendered axis diverges from `?by=` so links always reflect the view.

- 8571971: Add the standard toolbar search box to the costs breakdown section, filtering the visible breakdown rows (or sessions) client-side while keeping the preset breakdown-axis controls in place.
- afdca04: Polish the Device Agent install page: replace the distorted Linux mascot with the official Tux, add an MDM rollout recommendation, and drop the preview badges on the page title and sidebar nav item.
- 86f8a76: Serve the project homepage's hook/agent-view metrics (Total Spend, Sessions, Top Users, Most Agent Sessions by User, Most Used Agents) from the pre-aggregated `attribute_metrics_summaries` table via `telemetry.query` instead of paginating every user through `telemetry.searchUsers` (which scanned raw `telemetry_logs`). This is the same source the Costs page uses, so the homepage and Costs figures now agree. The MCP-hosting fallback view is unchanged.
- 1a04494: Fall back to the device hostname on the user cost breakdown when a session carries no email. The Go hooks report the machine's hostname on every event; it now rides the session cache onto Claude OTEL cost rows, and the `email` telemetry dimension groups identity-less spend per device instead of pooling it all into one bucket. Only sessions with neither email nor hostname remain under "Team-wide API Usage".
- 6ea128d: feat: surface issuer setup documentation when creating clients. `remote_session_issuer` records now expose a `client_setup_documentation_url`, settable on create and update across the project-scoped, org-admin, and platform-admin (global) issuer surfaces. The dashboard edits it on the issuer Settings tab and shows it on the Overview tab alongside the discovered RFC 8414 `service_documentation`. Both are linked from the New Client sheet — as **Client Setup Documentation** and **Service Documentation** — so customers can set up an OAuth client with the provider themselves, owning its credentials, access, and rate limits rather than sharing a Gram-owned client. `client_setup_documentation_url` must be an absolute `http(s)` URL (validated with `urls.IsAbsoluteHTTP`, since it is rendered as a link); an empty string clears it.
- e5800a5: Flag inactive MCP servers on the Distribute MCP listing. A new `telemetry.getMcpServerActivity` endpoint reports per-server tool-call activity, and each card/row now shows a subtle indicator when a server has never received a tool call and a warning when it has had no tool calls in the last two weeks.
- 72855da: Normalize provider names and product-surface labels across reporting, agent sessions, tool logs, and cost views. Anthropic compliance imports now persist canonical Claude desktop/web source slugs, while historical source aliases remain filterable.
- 223394c: Add a search bar to the plugin detail page that filters the plugin's MCP servers, assignments, and skills, with distinct empty states for "nothing added yet" vs "no search matches".
- 0f7a061: Fix dashboard React warnings caused by nested log controls, duplicate risk-rule keys, command-palette focus restoration, and unsupported Moonshine button children.
- 1a04494: Label the empty user bucket on cost breakdowns as "Team-wide API Usage" instead of "(unset)". Claude Code sessions authenticated with a company API key or gateway emit no user identity, so their pooled spend is the shared team account's usage, not a data gap. The label applies everywhere the user dimension renders — the cost table, the Top spenders widget (which now includes the bucket instead of hiding it), the drill-in profile, breadcrumbs, and the billing token-usage breakdown — while other dimensions keep "(unset)".
- 1dc4aec: Upgrade recharts from v2 to v3 in the Elements chart plugins, migrating off the deprecated Cell component with no visual changes.

## 0.91.1

### Patch Changes

- 50289f1: Show the number of active skills carried by each plugin on the Plugins page.

## 0.91.0

### Minor Changes

- f83c87f: Manage skill distributions from the dashboard. Skills now open as a dedicated detail page with an at-a-glance sidebar, section navigation, and a plugin distribution banner for distributing the skill to plugins and revoking distributions. The plugin detail page's Skills section replaces the coming-soon placeholder with the actual list of skills the plugin carries, including add and remove controls. Skill distributions can now also be listed filtered by skill or plugin.

### Patch Changes

- b1e392a: Fix the plugin assignments dropdown not scrolling when it contains many users/roles. The multi-select popover is portaled inside the modal assignments sheet, so make its popover modal to restore mouse-wheel scrolling of the options list.
- f4f4f92: Add a copy-to-clipboard button next to the plugin version badge on the plugin detail page so the version string can be copied in one click.
- 4f4eff9: Resolve chat session owners from organization members instead of displaying opaque external user IDs.

## 0.90.0

### Minor Changes

- 2afa6cf: Include device agent setup instructions in onboarding and revamp device agent page
- 5d1ed01: Environment variable values can now be viewed after save when they are not secret. Both the environment detail page and the MCP server environment settings gain a Secret toggle, masked values with an eye reveal, a copy action for readable values, and a shared edit dialog with per-row edit and delete actions. Secret values keep today's redacted-preview behavior.
- 52aaf58: Add a "Fail Open During Outages" toggle to the org Logging & Telemetry page and remove the Observability Mode toggle it supersedes (DNO-497). Org admins can choose to let agent tool calls proceed when Speakeasy is unreachable instead of blocking them, with copy spelling out the trade-off: blocking policies are not enforced during the outage, events are still recorded and scanned after recovery, and broken credentials always block regardless.
- 67d672a: Inline the Gram Elements library into the dashboard as application code at `src/elements/`. The `elements/` workspace package is removed and `@gram-ai/elements` is no longer published from this repo; the dashboard now imports Elements via `@/elements`.
- 9b7b385: The catalog "Add to Project" flow now installs servers as Remote MCP servers: one remote MCP server per selected endpoint, a linked private MCP server with a pre-staged default endpoint, OAuth auto-configuration when the upstream supports dynamic client registration, and optional upstream header values collected in the dialog. This replaces the deployment/toolset pipeline (no deployment polling, tool URNs, or fork naming); collection installs and onboarding distribution bundle MCP servers directly, and catalog Added indicators match installed servers by endpoint URL.
- 3edf806: Plugin assignments: organizations using the Speakeasy device agent can now choose which principals receive each plugin. From a plugin's detail page, admins assign an org-wide default (everyone), specific roles, individual members, or email addresses, and the device agent (`agent.getPlugins`) delivers each plugin only to its resolved recipients (email, user, and RBAC role membership). New plugins — including the auto-provisioned Default plugin — default to everyone, so nothing stops being delivered; admins can narrow the audience afterward. The assignments section is shown only for device-agent organizations; marketplace installs (Claude, Cursor, Codex) continue to receive every published plugin regardless of assignment.
- d3eb9ca: Add a Skills registry page at /skills for recording, inspecting, comparing, and archiving project skill manifests.
- d32a5ed: Add right-click context menus to every table row, card, and list entry with per-entry actions, mirroring each entry's "⋯" menu: sources, deployments, exclusions, policy center, shadow MCP inventory, team members, roles, remote identity provider tabs, tool lists, chat logs, project cards, and plugin cards. Menus share one action definition with the visible kebab so the two stay in sync, and sources table rows are now real links (native open-in-new-tab and copy-link).

### Patch Changes

- cc8791e: Add project-selectable read and write permissions for skills to RBAC role management.
- a98cbcd: Gate the Skills page by organization entitlement and provision default Skills grants for RBAC-enabled organizations.
- f4786b5: Show the currently live (published) plugin version on the plugin detail page.
  `getPublishStatus` now reports `live_version` — the version stamped into the
  published plugin.json manifests, read back from the marketplace repo via a
  single Contents API call and cached briefly — and the dashboard displays it
  next to the publish freshness indicator, so it can be compared directly
  against the version plugin clients like Claude Code report for installed
  plugins when debugging sync lag.
- 7ff9141: Persist the replayed flag on captured chat messages and surface it on risk results: messages redelivered from a device's offline spool after control-plane downtime (X-Gram-Replayed) now carry chat_messages.replayed, and findings produced by scanning them return replayed on the RiskResult type so retroactive findings are distinguishable from live ones.
- f96b6fb: Unfurl Gram dashboard links shared in Slack with the Speakeasy logo (the dashboard favicon) and a humanized page title. The generated Slack app manifest now registers the dashboard as an unfurl domain and grants links:write, and the trigger webhook answers link_shared events with chat.unfurl.

## 0.89.0

### Minor Changes

- e50ecd5: The Roles & Permissions "Specific Servers" picker for `mcp:connect` now lists remote and tunneled MCP servers alongside toolset-backed ones, storing the id each backend's enforcement actually checks (mcp_servers id for remote/tunneled, toolset id otherwise). The challenge view resolves mcp_servers ids to server names, and the "Specific tools" panel explains that remote/tunneled servers resolve tools dynamically and cannot be tool-permissioned.
- 24f54bb: Allow organization admins to rename Shadow MCP inventory servers without changing their canonical URL identity.
- 8e3b7f2: Add a project-scoped API and dashboard detail page for individual Shadow MCP servers.
- a1def6a: Allow projects to disable and re-enable custom model provider keys without deleting or re-entering them.

### Patch Changes

- b92d93d: Improve model provider key table alignment and make disabled keys easier to identify.
- 079ec92: Replace the remaining user-visible "Gram" product mentions in dashboard UI copy with "Speakeasy" (auth descriptions, onboarding steps, insights tooltips, detection rule description, tunneled MCP setup). Add an accessible `aria-label` to the brand logo so screen readers announce it.
- 16c8fa3: Improve model provider key editing and row actions.
- 703a22b: feat(risk): add an assistant filter to risk events. The Risk Events page gains an "Assistant" select listing the project's assistants plus a "No assistant" option, so findings from chats not linked to an assistant (the ones most likely missing user attribution) can be surfaced on their own — or scoped to a single assistant. API: `assistant_id` and `non_assistant` params on `listRiskResults`/`listRiskResultsForAgent`.
- c06dab9: The risk policies table now shows Created and Updated columns with compact relative dates; hovering either reveals the exact timestamp.
- Updated dependencies [b931eb5]
  - @gram-ai/elements@1.42.2

## 0.88.0

### Minor Changes

- bbdd764: Manage bring-your-own model provider keys from project settings: set a project default OpenRouter key, override individual surfaces, and see which surfaces run on your key versus the platform key.
- 15618be: Add the project-scoped API for listing users and usage for a Shadow MCP server, with generated dashboard SDK support.
- 7cef3fe: Redefine tokens under management as observed agent traffic: the billing page now counts the tokens the platform observes coming from users' agent sessions (input, output, and cache writes — cache reads excluded), never inference the platform spends itself (risk-policy analysis, hosted chat). Breakdowns now offer model, agent, provider, account type, project, user, division, department, and role; the project filter dropdown is replaced by the Project breakdown section.

### Patch Changes

- 60653f7: The billing cycle panel gains an average tokens-under-management stat with a per hour / day / week unit toggle (defaulting to per day, computed over the elapsed window for the active cycle), and its headline stat is now labeled "Tokens Managed" instead of "Tokens consumed".
- e33b788: Model provider key settings list the risk policy judge and prompt injection classifier slots.
- d50a779: Fix the MCP server Authentication tab persisting the server-redacted placeholder (e.g. `sup*****`) as the real environment variable value. Saving now only writes a value the user actually typed, removes on an intentional clear, and otherwise leaves the stored secret untouched — covering both the state-toggle path and untouched saves that swept in unmapped required variables.
- 22111d5: Show actionable guidance with a Configure authentication deep link when MCP tools fail to load on a server with no authentication configured, instead of a generic error.
- 124b3eb: Assistant onboarding now finds integrations that are already set up in your project instead of telling you they aren't available yet. It checks your existing toolsets first, and its tool search now includes tools proxied from external MCP servers.
- b270dc9: Remove the dormant telemetry.queryRiskTokens endpoint (no consumers; it computed the pre-DNO-491 billed population and no longer matched any billing surface)
- 9023fd1: Fix the environment variables table on the MCP server page reordering its rows on every page refresh and tab focus change. The toolset API now returns security, server, and function environment variables in a stable sorted order.

## 0.87.0

### Minor Changes

- 4d22067: Add "Suggest with AI" to the exclusion create/edit form, backed by a new dedicated `risk.suggestExclusion` endpoint (separate from `risk.suggestCustomRules`). It returns structured match fields (match type, match value, rule id/source filters) that the dashboard serializes into the exclusion criteria expression — regex suggestions are validated (RE2 compile, length cap) server-side before they reach the form.
- f3ea11b: Add the project-scoped Shadow MCP inventory listing API and generated client SDK support.

### Patch Changes

- 00ac3b8: Fix deletion of organization-level remote session clients, derive tunnel gateway URLs from the active environment, and detach remote identity providers without deleting shared clients.

## 0.86.0

### Minor Changes

- b8e7fe0: Hook plugin browser sign-in is now opt-in per organization. By default, published plugins never open a browser: they authenticate with explicitly configured credentials, a previously cached key, or the organization-wide key, and the login helper prints manual setup instructions instead. Organization admins can re-enable the interactive browser sign-in from the org settings page.

### Patch Changes

- 78898af: Include Codex alongside Claude Code and Cursor in example agent lists across risk policies, logging, insights, and the connect-server dialog.
- a29bea1: feat: expose `is_default` on the plugin API and use it in the dashboard instead of matching on the "Default" name/slug. The onboarding distribute-servers step and plugin card/detail pages previously identified the org's fallback plugin by string comparison (`name === "Default"` / `slug === "default"`), a proxy that predates the server's `is_default` column and unique-per-project index. Both now read the real `is_default` flag returned by `listPlugins`/`getPlugin`.
- 7c637c7: Refresh the OpenRouter model list: add Claude Fable 5 (marked Expensive) and the GPT-5.6 series (Sol/Terra/Luna), replace the playground picker's "(Expensive)" label suffixes with a badge, and remove deprecated models (Claude Sonnet 4, GPT-4.1, o3, o4-mini, Gemini 2.5 Pro/Flash, DeepSeek R1).
- 4a98092: Address review feedback from the OpenRouter model refresh: pin explicit per-provider fallback models in ResolveModel so de-listed or unknown models never silently resolve to a premium model (previously anthropic/\* fell back alphabetically to Claude Fable 5), give elements an explicit DEFAULT_MODEL (Claude Sonnet 5) instead of MODELS[0], and remove Gemini 3.5 Flash from the prompt-policy judge picker (the judge disables reasoning, which that model rejects).
- Updated dependencies [7c637c7]
- Updated dependencies [4a98092]
  - @gram-ai/elements@1.42.1

## 0.85.0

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

### Patch Changes

- da79525: Attach MCP servers to the Default plugin when they're enabled, not just when their first endpoint is created — remote MCP servers are created disabled with a pre-staged endpoint, so they previously never auto-attached and manually adding them failed with "mcp server is disabled or has no published endpoint". Also fixes creating a second endpoint for an already-attached server (previously failed on a duplicate-attach conflict), hides endpointless servers from the plugin's add-server picker, and asks for confirmation before removing a server's last address.
- ae3fc4b: The billing page's Model breakdown now splits into "Risk Policy Analysis Model" — the platform's own risk-policy scanning inference, the metered unit of the TUM contracts — and "Completion Model" for user-facing completion surfaces (playground, elements, MCP chat, Slack). The "Sessions & messages" section and the risk-findings chart stacking are removed: billing meters the act of scanning observed traffic, not the customer's message population. Risk-analysis inference is attributed to the scanned user, so the User, Role, and Division breakdowns now report whose traffic was analyzed.
- b06aa04: The enrollment page no longer shows 0 tokens and a stale last activity for employees whose telemetry rows split across identity keys: usage rows carrying a user id but no email now merge into the employee's email-keyed summary, linked AI accounts attach to that merged summary, and role breakdowns resolve those users instead of bucketing them as Unassigned. The employees and agents tables also render their pagination footer flush against the table instead of floating below a gap.
- e3cf1d1: The hooks setup dialog's Claude Code instructions now install from your org's published plugin marketplace (with copyable commands and managed-settings snippets), instead of a public repository marketplace that carried no credentials. Publish status now reports the observability plugin slugs so install instructions always show the exact plugin name.

## 0.84.0

### Minor Changes

- 317d86e: Hook browser login now delivers the minted API key to the local listener as a form POST instead of appending it to the callback URL, keeping the key out of browser history and request logs, and the sign-in tab closes itself once authentication completes. Older dashboards that still redirect with query parameters keep working.

### Patch Changes

- e3760a0: add confirmation dialog for deleting risk policies
- 11da690: feat: show which users are running the device agent. The org Device Agent page gains an admin-only "Active Users" tab listing who has synced, attributed by the email each agent reports on its ~60s `agent.getPlugins` poll, with `Page.Toolbar` search (name/email) and an Active/Stale status filter. A best-effort per-`(org, email)` last-seen record (throttled to ≤1 write/min) backs a session-secured, org-admin-gated `agent.listSyncedUsers` endpoint.
- 832f997: feat(observe): show device agent status on the Employee Enrollment table. A new admin-only "Device Agent" column surfaces whether each member's Speakeasy device agent has checked in — Active (synced recently), Stale (enrolled but not seen lately), or Not Enrolled (no agent activity) — attributed by email via the org-scoped `agent.listSyncedUsers` endpoint. The column only appears when the `gram-device-agent` feature is enabled, self-refreshes on a 30s tick, and is sortable so admins can surface who is (or isn't) running the agent alongside their telemetry enrollment.

  The standalone "Active Users" tab on the org-level Device Agent page is removed in favor of this column, so per-user agent activity lives in one place next to telemetry enrollment. The Device Agent page now shows only setup/installation instructions.

- 74dbfed: feat: add a token usage breakdown to the billing page's Tokens Under Management section (DNO-404). A billing-cycle picker scopes the TUM usage card and a new "Token usage" panel to any contracted cycle; the panel renders a stacked bar chart of org-wide tokens for that cycle, sliced via a grouped, searchable breakdown picker — total, by token type (input / output / cache read / cache write), by risk involvement (tokens from sessions with at least one active risk finding, via the new org-scoped `telemetry.queryRiskTokens` endpoint), or by analytics dimensions — with daily/weekly/monthly granularity and a cumulative view. Beneath the chart, a usage details table lists per-metric cycle totals with sparklines: token types, agent sessions, tool calls, and message-level stats (tokens in messages with risk findings and tokens from tool-call messages, read from Postgres per-message token counts). The table's measures arrive in a single `telemetry.queryTumDetails` request, and its totals and time-based overage attribution are normalized to match the billed tokens-under-management numbers exactly, with finalized cycles served from the durable billing snapshots. The section also supports drill-down: clicking a chart bar (or dragging across bars) narrows the whole view to that range (re-bucketing daily), and a time-range picker beside the cycle selector accepts any custom period — typed in natural language or picked from a calendar — with billed normalization and overage reserved for full organization cycles; the usage card is labeled with the billing cycle its totals describe. Cycles are named by month ("June Billing Cycle"), table sections collapse individually or all at once, and a Reset button restores the initial view.
- 93c2cee: The billing page now reports the billed population exactly. The chart's headline total plots the billed per-day series behind the usage card (matching it to the token), and every breakdown — model, user, division, role, source, token type — reads the new dimensioned billing aggregate with the same qualification and registry-driven source scoping as the billed totals, instead of org-wide analytics aggregates dominated by unbilled agent-fleet telemetry (cache reads included) that overstated usage by orders of magnitude. Assistants usage is tagged but excluded from the billed scope until BYOK. Dimensions billed completions don't carry (provider, account type, skill, MCP server/tool, cache token types) leave the billing page; they live on the costs/insights pages.
- b0b0ef9: fix(insights): count employee "Agent Sessions" from telemetry instead of the Postgres chat list. The card previously counted chats matched by an email substring search, which only reflected sessions mirrored into Postgres via `session_capture` and under-reported real activity. It now uses `summary.totalChats` (distinct `chat_id`s in telemetry, keyed by the same user), so the count is consistent with every other metric on the employee detail page.
- 02ac329: Issuer discovery now parses RFC 8414 `service_documentation`, `op_policy_uri`, and `op_tos_uri` and persists them on `remote_session_issuers` across the project, organization, and global admin surfaces.
- 0517e60: Restrict the Observe dashboard section (Costs, MCP & Tools Insights, Employee Enrollment, Agent Sessions, Tool Logs) to org admins. The Observe nav stays visible (like the Secure section), but each Observe page is gated on `org:admin`, so basic members see an "Access restricted" notice. Basic members also no longer receive `environment:read` by default.
- dfee73b: feat: surface the AI account email on agent sessions. `chat.listChats` and `chat.load` now return `account_email` from the linked AI account, and the dashboard shows the personal account's email (e.g. a gmail on Claude Max) on session list rows, the transcript's user messages, and the session details popover — instead of only the attributed employee's work email.
- 4fa3e51: Split the org-admin `organizationRemoteSessionIssuers` service into three per-resource services mirroring the project-scoped layer: `organizationRemoteSessionIssuers`, `organizationRemoteSessionClients`, and `organizationRemoteSessions`. Pure refactor with no behavior or RBAC change, but breaking for the management API and SDK: every method drops its redundant resource suffix, so the RPC paths and SDK method names change (e.g. `organizationRemoteSessionIssuers.createClient` becomes `organizationRemoteSessionClients.create`).
- c7edd5a: Link entities mentioned in Project Assistant replies to their dashboard pages, styled in Moonshine blue with an external-link icon
- 3f15c7c: fix: apply the Tool Logs `http.response.status_code` filter at the trace level so status-less rows no longer leak 200/success traces into "Non-2xx responses", and add a first-class Error/Success/Blocked/Pending Status filter to the Tool Logs page.
- Updated dependencies [608940e]
- Updated dependencies [c7edd5a]
  - @gram-ai/elements@1.42.0

## 0.83.1

### Patch Changes

- 956bde5: fix: restore Non-Corporate Accounts risk-policy card and remove duplicate Off-Policy Content card

  The risk-policy eval refactor dropped the Non-Corporate Accounts detector (including its approved-email-domains config) from the new policy detail form and rendered Off-Policy Content twice. This re-adds `account_identity` to the available/display/flag-only category sets and payload mapping, restores the approved-domains state and Customize-sheet UI, and de-duplicates Off-Policy Content.

- 7882ed7: Add a built-in preset exclusion library that suppresses known false positives (test credit cards, example API keys/tokens, module/content hashes, placeholder emails) across all detection sources. Adds the `risk.listBuiltinPresets` endpoint and a read-only "Built-in library" section on the Exclusions tab that lists the live catalog.

## 0.83.0

### Minor Changes

- e9ff915: Add the Non-Corporate Accounts risk-policy category (detection source `account_identity`). Policies can now flag sessions authenticated with a personal AI account (`identity.personal_account`) or with an AI-account email domain outside a configurable approved list (`identity.unapproved_domain`), reusing the account attribution captured by session ingest. The create/update policy endpoints accept `approved_email_domains`, findings are emitted once per session, and the Policy Center exposes the approved-domains input in the category's Customize sheet (flag-only, like other agent-integrity detectors).
- ad4e76d: Adds a policy evaluation workbench for prompt guardrails with real chat replay, saved review verdicts, and transcript-level judge results.
- 747b1ba: Add a manual refresh button to the shared list-page toolbar (`Page.Toolbar.Refresh`) and wire it into every page using it: Catalog, MCP, Agent Sessions, Employee Insights, User Sessions, Risk Events, and the Observe Tools/Agents log pages. Restores the refresh control that Tool Logs previously had before it was merged into the unified logs page.

### Patch Changes

- 548e704: Assistants can now attach MCP servers directly, including remote (external‑SaaS) and tunnelled servers that aren't backed by a Gram toolset. The assistant setup chat can list the project's MCP servers and attach one by name, and the assistant's runtime connects to it alongside its toolsets.
- 548e704: Fixed chat MCP tool connections failing with an "Illegal invocation" fetch error, which left chats without their configured MCP tools (including the assistant setup chat, which could no longer call the assistant's own tools). Also fixed opening a chat via a shared `?threadId=` URL sometimes silently landing on a new empty thread instead of restoring the linked conversation.
- 4ab62e6: feat: show most recently used account as a dropdown on the employees Last Activity column
- 34b8a1b: Editing an environment now requires `environment:write` instead of `project:write`. Creating, updating, and deleting environments previously gated on `project:write`, so principals holding only `environment:write` were rejected. The dashboard gates for these actions were realigned to match.
- 2034568: Hide the chat composer for project assistant threads the signed-in caller didn't create. Elements gains an opt-in `history.isOwnChat` callback (mirrors `resolveCreator`) that reports whether the caller owns a thread-list chat; the dashboard wires it up so admins who open another member's chat via their `chat:read` grant see a read-only transcript instead of a "chat not found" error on send — the backend has always rejected replies into a chat you don't own, this just stops the UI offering an action that was never going to succeed.
- 8104660: chore: use icons to delineate team vs personal accounts
- f16bde1: Re-introduce the unified `/rpc/hooks.ingest` endpoint with working self-serve authentication for hook plugins. On session start the plugin opens the Gram dashboard in a browser, receives a hooks-scoped API key on a localhost callback, and caches it per device — no python or manual key setup required. Machines that have never authenticated are not blocked: sessions proceed with a warning, Claude is prompted to offer connecting via the bundled login helper, and enforcement only becomes strict after the first successful sign-in.
- 5828815: Preserve assistant setup chat history: list prior onboarding threads and make them URL-addressable (scoped by source_kind).
- 155ec48: Attribute project assistant chats to the user who created them. Elements gains an opt-in `history.resolveCreator` callback that resolves a chat's `userId`/`externalUserId` to a displayable name/avatar, shown on thread-list rows and above each user turn in the transcript. The dashboard wires this up for the Project Assistant using its existing org member list — no new network requests, and no identity data is fetched from inside Elements itself (avoids leaking org member data into customer-facing embeds, which don't opt in). Also adds the same avatar to the "Recent Chats" list on the assistant home page, and gives user message bubbles an iMessage-style blue treatment.
- Updated dependencies [548e704]
- Updated dependencies [2034568]
- Updated dependencies [155ec48]
- Updated dependencies [730353d]
  - @gram-ai/elements@1.41.0

## 0.82.0

### Minor Changes

- fedda7c: Add a `cliAuth` service for device-agent enrollment (DNO-388). `cliAuth.authorize` (session-authenticated, member `org:read` scope) stores a PKCE-bound one-time code, and `cliAuth.redeem` (no session — the PKCE code + verifier is the credential) atomically exchanges it for a per-user `[agent, hooks]` API key, returned once. The dashboard CLI callback uses this flow when the request carries `client=device-agent`, so the raw key never travels in a URL; the existing CLI producer-key login is unchanged.

### Patch Changes

- ab1450f: Break down and filter AI usage by account type — Team (enterprise) vs Personal (individual, e.g. Claude Max) — and by provider (Claude, Codex, Cursor) across Costs, Insights, Agent Sessions, Tool Logs, and Employees. Personal usage is flagged at a glance on sessions and logs, and each employee's linked AI accounts are listed with the option to scope their metrics to a single account.
- ab1450f: Cost is now shown as an estimate ("Est. cost", with an explanation on hover) wherever it appears in Costs and insights, because the figure is derived from token usage at standard API rates — which only reflects real spend on metered (pay-per-token) accounts, not flat-fee subscription plans like Claude Max/Pro/Team/Enterprise. Admins can declare a provider integration's billing mode (Metered / Flat rate / Unknown) under Settings → Logging & Telemetry; once an account is declared metered, its cost reads as a confident "Cost".
- 9bc41b9: Surface Claude attribution dimensions in telemetry query results and the cost explorer.
- b95233f: Risk Events now shows historical findings for turned-off policies. Filtering the Risk Events page by a disabled policy previously returned no results because the query required the policy to be enabled; explicit policy filters now surface a disabled policy's past matches. The dashboard flags the inactive policy (a banner plus an "(inactive)" label in the filter) so it's clear the data is historical. The default unfiltered view is unchanged and still lists only active policies.
- Updated dependencies [7ce4d76]
  - @gram-ai/elements@1.40.1

## 0.81.0

### Minor Changes

- 2186673: Support organization-level remote session clients. A `remote_session_client` can now be created with no project (organization-level) so every project in the organization can attach and use it, mirroring organization-level remote session issuers. On `organizationRemoteSessionIssuers.createClient` and `createCimdClient` an omitted `project_id` under an organization-level issuer creates an organization-level client (the same `project_id`-omission convention `createIssuer` already uses), while a supplied `project_id` scopes the client to that project. The consent/token runtime resolver, the project-scoped client reads, and the attach-time single-client invariant now resolve both a project's own clients and organization-level clients in its organization, so a project admin can attach, detach, and use an organization-level client from their own user session issuer but cannot edit or delete it (those stay on the org-admin surface). The `RemoteSessionClient` API shape adds `organization_id` and allows an empty `project_id` for organization-level clients, mirroring the issuer change.

### Patch Changes

- d7b8ec9: Gate the "click to reveal" secret action in Risk Events behind the `chat:read` scope. Users without `chat:read` now see flagged secret values as a non-interactive "Hidden" placeholder (with an explanatory tooltip) instead of a reveal control, and the page-level "Reveal all" toggle is hidden for them. The `chat:read` scope description in the role editor is updated to note that the grant also controls unmasking flagged secrets in Risk Events.
- fcfd78e: Add server-side controls for unmasking redacted secrets
- c8597b1: Add the unified `/rpc/hooks.ingest` endpoint for third-party hook ingestion while preserving existing provider-specific hook endpoints. Hook plugins now authenticate each developer locally through the browser callback flow and store a hooks-scoped key on the device.
- c9da9e5: Add callback URL to the Remote Session Client form
- Updated dependencies [5c825a9]
  - @gram-ai/elements@1.40.0

## 0.80.0

### Minor Changes

- fc47698: Allow editing the permissions of system roles (`admin`/`member`) per organization, while keeping their name and description platform-managed. The Admin role is guarded against losing the `org:admin` permission to prevent org lockout. The roles tab is reworked: the whole role row opens the edit sheet (gated on `org:admin`), scope groups no longer auto-expand and show a description when collapsed, and the members column uses a new interactive member facepile (hover focus, click to view all members) that also replaces the facepile on the org home projects list. Adds Directory Sync (SCIM) info alerts on the team, roles, and identity pages explaining that members and roles are managed by the identity provider while SCIM is enabled.
- c637f6b: Risk policies: configurable detection sensitivity. Adds a per-policy minimum
  match-confidence threshold with a "Sensitivity" slider in the policy wizard, and
  lowers the default to 0.5.

### Patch Changes

- c6ddf0e: Fixed the MCP catalog listing duplicate servers (count doubling) when loading more

## 0.79.0

### Minor Changes

- f193c77: Project Assistant: fold the app-injected `<…context>` block in a user turn into a collapsed "Additional context" disclosure (chevron, expand to inspect) instead of rendering the raw tags. The expanded block wraps to the message-bubble width, so opening it no longer widens the bubble.
- f04e8b0: Add a `chat:read` RBAC scope that gates access to other members' agent session transcripts. The `chat.load` endpoint and the dashboard agent-sessions list are scoped by `chat:read`: anyone can always read sessions they own (the handler grants owner access directly — no `chat:read` grant needed), while reading every member's session requires an unrestricted `chat:read`. The scope is not a default of any system role — not even `admin` — so it must be granted explicitly via a custom role. On the agent-sessions page, callers without `chat:read` see a banner noting they only see their own sessions (with a link to the roles page for org admins). Each dashboard session open is recorded in the audit log as a `chat_session:access` event. The scope is selectable in the role editor (Agent Sessions group) and the dev RBAC override toolbar.

### Patch Changes

- Updated dependencies [f193c77]
  - @gram-ai/elements@1.39.0

## 0.78.0

### Minor Changes

- 0cd8e96: Add an agent type filter to the Agent Sessions page, populated from the agent sources actually present in each project's chats via a new `chat.listSources` endpoint.
- 7763a1b: Tool-call blocks are now durable, first-class entities with a stable `/blocks/<id>` URL and 👍/👎 feedback. When the risk engine blocks a tool call, the block is persisted and its reason is injected into the agent-facing response (Claude `PermissionDecisionReason`, Cursor `AgentMessage`, Codex `reason`) along with a link to the block page, so the agent can reason about the denial instead of hallucinating one. New session-scoped, org-admin-gated `getRiskBlock` and `submitRiskBlockFeedback` endpoints back an in-app `BlockDetailPage` (under `AppLayout`) and a slug-free redirect resolver for the agent's external link, with a "More Info" link from the Risk Events modal.

### Patch Changes

- 0405ac9: Distribute → MCP → Tools now shows the same text permission labels (Read-only, Destructive, Idempotent) as Connect → Catalog → MCP, instead of icon-only badges, for quicker at-a-glance access to a tool's behavior hints.
- 3464cb8: Show the assistant's creator as its owner. Assistants already recorded who created them; that attribution is now surfaced as a profile avatar (reusing the org-home member avatar treatment) on both the assistant card and the assistant setup page's overview panel. The owner resolves to one of three states: the creating member (avatar + name, full name on hover), "No owner" when the assistant was never attributed, or "Orphaned, no owner" when the creator is no longer a member of the organization. Backed by a new optional `created_by_user_id` field on the `Assistant` API type.
- dd03a11: Plugin detail now shows an explicit "Up to date" badge and surfaces the last-published time even when there are unpublished changes, rounding out the publish-freshness affordance.
- a5d57cb: Fix the chat detail "Risky only" filter and rework search-within-thread. The filter previously showed nothing on threads whose findings sat on other transcript pages, and only worked for org admins via the separate risk-results endpoint. `chat.load` (risk_only) now returns `risk_seqs` — the seqs of the flagged messages — so the panel windows the full thread and filters on the authorized load (the toggle is shown only to org admins). Search now steps through every occurrence in document order — within a message's text and inside a tool call's arguments and output — with the active occurrence highlighted distinctly, instead of stepping per message and washing every hit the same colour.
- b6a94ad: Fix the risk policy creation Detect step so the Continue button enables when only category-level detectors (Prompt Injection, Shadow MCP, Destructive Tools, Destructive CLI Commands) are selected. These categories have no individual sub-rules, so the previous `hasEnabledDetector` check treated them as empty and kept Continue/Save disabled.
- Updated dependencies [a5d57cb]
  - @gram-ai/elements@1.38.2

## 0.77.1

### Patch Changes

- 24b41d9: Improve tool observability filter performance by returning hosted MCP server display names from telemetry filter options, allowing the logs and insights pages to avoid hydrating full toolset resources for server filter labels.
- 1751a59: Publish plugins straight from the plugin detail page. After adding or removing a server, or editing a plugin's metadata, a "Publish now" prompt offers a one-click republish — or opens the first-publish dialog for projects not yet connected to GitHub — so there's no need to return to the plugins list to re-publish. The detail page now also shows publish freshness: an "Unpublished changes" badge when the project's current plugin state differs from what was last published, or the last published time when up to date, alongside a durable publish button and a marketplace install banner.

  This is backed by new `up_to_date` and `last_published_at` fields on the `plugins.getPublishStatus` API, which compare the project's live plugin fingerprint against the fingerprint last pushed to GitHub. Both fields are absent when the project has no GitHub connection.

- 045b0ae: Stop chat-conversation search from erroring on long queries. The `chat.load` API caps `query` at 200 characters, but the find-in-conversation bar sent whatever was typed, so a long query failed with a hard validation error. The bar now gates the request at 200 characters and flags the over-limit state inline: the search icon turns into a red warning icon (with a tooltip) and the match counter shows the live `length/200` count in red.
- 1751a59: Fix toast notifications rendering twice. A second `<Toaster>` was mounted at the app root in addition to the one inside the provider tree, so every toast appeared (and dismissed) as a duplicate. Removed the redundant root-level Toaster.
- bbdda53: Pinned chats: pin/unpin conversations on the /chat page. Pinned chats surface in a dedicated "Pinned" section above Recent Chats. Adds a `setPinned` chat API and a `pinned` filter on `listChats`, backed by the `chats.pinned_at` column.

## 0.77.0

### Minor Changes

- f479a1b: Org admins can now register a standalone `remote_session_client` directly from the Remote Identity Provider details page. A new `organizationRemoteSessionIssuers.createClient` endpoint creates a client under an existing issuer with no `user_session_issuer` attachments; the client inherits a project-specific issuer's project, or the admin names a project (downscoping) when the issuer is organization-level. The dashboard surfaces a `New Client` button on the issuer's Clients tab that opens a sheet supporting Dynamic Client Registration (when the issuer advertises a `registration_endpoint`) or manual `client_id` / `client_secret` entry.

### Patch Changes

- 81bc532: Audit trail subjects now link to their detail pages. MCP servers, risk policies, environments, assistants, roles, members, and collections render as links in the org audit log, alongside the deployments, toolsets, projects, plugins, and API keys that were already linked. Project-scoped subjects route under the entry's own project (which may differ from the project in the current URL), and risk policies and roles deep-link to open the specific item.
- 4f9b199: Project Assistant chats can now be renamed from the live chat view. The dock header shows the active conversation's title and lets you click to edit it inline. Manually chosen names are preserved — automatic, session-context title generation skips any chat a human has renamed (clearing the title re-enables auto-naming).
- 9b85ddd: feat(telemetry): include the chat title on `listSessions` results (resolved from Postgres, batched per page) and show it in place of the chat id in the cost dashboard's session table
- Updated dependencies [4f9b199]
  - @gram-ai/elements@1.38.1

## 0.76.0

### Minor Changes

- 66fcd5a: feat(assistants): add a search box to the Assistants list. The shared `SearchBar` is always shown above the list and filters the grid by name and model (case-insensitive), with a "no matches" message when a query returns nothing.
- 1ba5adb: feat(dashboard): search within a chat thread. The chat detail sheet gains a find-in-conversation bar backed by full-thread server-side text search (`chat.load` `query` param returns the messages matching the query plus surrounding context, mirroring the risk-windowed view). Jump between matches with the prev/next controls or Enter/Shift+Enter (wrapping at the ends), Escape clears. The active match is highlighted bright yellow and the rest pale — across message text, tool names, and tool argument/output sections — and the tool holding the active match expands, collapsing again as you navigate away.
- 0d23d1f: Add an Analytics tab to the MCP Server details page with observability scoped by `mcp_server_id`, spanning both remote-backed and toolset-backed activity: a time-range picker, trend metric cards (tool calls, failed calls, error rate, average latency), a tool-calls time-series chart, and top tools by call count and by failure rate.
- ef2f5ef: Add an organization-level observability mode that makes generated hook plugins fully non-blocking. When enabled, hooks only observe and report and can never deny or delay a tool call. Defaults off, preserving existing behavior. Toggle it from the organization logging settings.
- 6f3180d: chat.load now paginates a generation's messages by `seq` keyset (`limit`, `before_seq`, `after_seq`) and exposes each message's `seq` plus `has_more_before`/`has_more_after`. A new `risk_only` flag returns just the messages with active risk findings padded with surrounding context, grouped into contiguous `risk_segments` that can be expanded on demand. The chat detail sheet consumes this with a virtualized transcript (`@tanstack/react-virtual`, constant DOM node count regardless of how many pages are loaded) and infinite scroll (scroll up to load older messages, anchored so the viewport doesn't jump), and renders the risk-only view as expandable segments with load-above/below and gap-fill controls.

### Patch Changes

- c1ef552: `remoteSessionClients` and the org-admin client views now source the `user_session_issuer` relationship entirely from the join table. The `RemoteSessionClient` result replaces the single `user_session_issuer_id` with a `user_session_issuer_ids` array (breaking), create/clone accept zero or more `user_session_issuer_ids` so a client can be created standalone, and a client's issuer attachments are now managed through the new `attachUserSessionIssuer` / `detachUserSessionIssuer` endpoints instead of `update`. No more reads or writes of the legacy `remote_session_clients.user_session_issuer_id` column.
- 3955c10: Better performance on tool logs page
- e6c756b: Add drag-to-zoom time window controls to dashboard charts.
- 4b45485: `chat.load` now returns a `totals` object with whole-generation trace-entry counts (`total`, `user_messages`, `assistant_messages`, `tool_calls`, `tool_results`, `risk_only`). Because the detail-sheet transcript is paginated, the filter bar previously derived its counts from the loaded page — showing e.g. "Showing 150 of 150 entries" on a 19k-message chat, and a risk count that disagreed with the (generation-scoped) risk-only transcript. The dashboard now renders these counts from the server totals. Totals are scoped to the returned generation so they stay consistent with the messages on screen.
- b968804: Exclude tools lists from registry list view to lean out the response size and make the catalog experience more reliable in flake-y network conditions
- 03cf22a: Fix two Cmd+K command palette glitches. Recently Visited is now only shown when the search box is empty, so a closer text match always ranks ahead of a recently visited page (AGE-2808). The "Ask AI" row drops below the results while searching, so the closest match keeps the auto-selected highlight instead of requiring an extra ↓ keypress to reach it (AGE-2807).
- b0a9186: Fix filter sheet options not applying when clicked. The multiselect controls in the unified filter sheet opened their dropdown but never registered option clicks, so filters on the MCP & Tools and Insights pages did not respond.
- cd3738b: Link the SSO and Directory Sync (SCIM) "Configure" buttons on the org Identity page to the in-product setup wizard (`/setup?step=connect-idp` and `/setup?step=directory-sync`) when no connection has been set up yet, instead of bouncing admins straight to the WorkOS admin portal. Once a connection exists, the buttons continue to open the WorkOS portal to manage it. The entitled-org configure buttons no longer emit `identity_provider_interest` PostHog tracking events; the non-entitled upsell button still does (it backs the "our team has been contacted" notification).
- d53899a: Fix the Agent filter on the MCP & Tools insights page not reloading data. Selecting an agent updated the filter chip but the tool usage summary ignored the hook source, so the graphs never changed.
- 5917df2: Enhance the org-level MCP Connections page: multi-select with select-all to revoke sessions in bulk, a search box in the filter bar, brand status badges, and a status filter (removed the OAuth Client filter).
- Updated dependencies [1ba5adb]
  - @gram-ai/elements@1.38.0

## 0.75.0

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

### Patch Changes

- 0b4e42b: Unify the search, filters, sort, and view-as controls on every list page into a single `Page.Toolbar` component, replacing the per-page mix of bespoke search boxes, filter sidebars, sort dropdowns, and view toggles.

  - One contained control bar per page (search + filters on the left, sort + count + view on the right), with uniform control heights.
  - Filter chips and sheet share a typed schema (`defineFilters`/`useFilterState`); adds Status + Source filters to the MCP page.
  - Folds in fixes: "Reset to default" now clears every filter atomically, the date picker opens inside the filter sheet, and empty filter labels are pluralized ("All servers").

## 0.74.0

### Minor Changes

- bf94bd2: Add a full-page Project Assistant chat as a second way into the assistant, alongside the docked composer.

  - New **Project Assistant** entry in the project sidebar (under Home) opening a `/chat` landing: a personalized "Ask your Project Assistant about your AI usage" composer with a cycling, crossfading placeholder, a `/` slash menu of starter prompts, your recent conversations grouped by time period ("Show all" to expand), and a set of enterprise-focused starter prompts.
  - A `/chat/:id` conversation view with a back/new-chat bar and the conversation's title in the header, which updates live as the backend generates it.
  - The project home page now embeds the same "Ask anything" widget.
  - The dock and the full-page chat share **one** assistant runtime, so an in-flight conversation continues seamlessly when you expand the dock into the page (no lost response). The docked pill offers "Continue chat" to reopen a recent conversation, and pages that host their own chat runtime (Playground, Elements, assistant onboarding) hide the dock to avoid duplicate composers.
  - A decorative rainbow "powder burst" header on the chat landing.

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

### Patch Changes

- 94f624d: Add Beta badges to the Project Assistant (sidebar nav item, footer resume button, and `/chat` landing page) and promote the Assistants surface from Preview to Beta. Both use the shared `ReleaseStageBadge` so the label stays consistent across every surface.
- 672d9bc: Add optional onboarding for configuring Cursor and Anthropic Compliance API integrations, and show Codex instrumentation plus OpenAI Compliance API configuration as coming soon.
- bcda11d: Upgrade the default assistant model to Claude Opus 4.7. The platform-managed Project Assistant, the assistant onboarding flow, and the onboarding system prompt's default recommendation now use `anthropic/claude-opus-4.7` instead of `anthropic/claude-sonnet-4.6`. Existing assistants are unaffected; only newly created assistants pick up the new default.
- 2adba2f: Add employee detail metric drilldowns for tool logs, agent sessions, and risk events.
- 94c551b: Fix the Project Assistant chat getting stuck "loading" after a tool-using turn, where the assistant had already replied but the composer stayed disabled.
- bd4261a: Use the Speakeasy marketing site favicon for the dashboard
- dfd4834: The MCP servers screen no longer crashes when a non-critical request fails to load. It now keeps showing the most recently loaded servers with a subtle "couldn't refresh" indicator instead of replacing the whole page with an error.
- e594e20: Add a step to user session migrations that port existing client registrations from oauth proxy to user sessions
- 04ddbd0: Rename and reorder project sidebar navigation groups.
- 88669aa: Update moonshine - design system dependency to latest
- 32c4165: Unify Tool Logs across hosted MCP servers, shadow MCP servers, local tools, and skills.
- Updated dependencies [bf94bd2]
  - @gram-ai/elements@1.37.1

## 0.73.1

### Patch Changes

- 2630d11: Fix the Cmd+K command palette's "Recently Visited" list showing an assistant's opaque id (e.g. "Assistant · 0190abcd") instead of its name. Visits are recorded centrally from the URL, which for the id-keyed assistant detail route fell back to the id. The assistant detail page now registers its name as the recents label, and `App` consults that override (re-recording when the name resolves asynchronously), so the palette shows the assistant name.
- 1e1e9b7: Pin the assistant ⌘/ shortcut hint to the nav bar's right edge on wide screens, and show it in the assistant dock.

## 0.73.0

### Minor Changes

- e81a134: feat(assistants): surface Triggers as a tab on the Assistants page and a filtered Triggers tab per assistant, and rename the Assistants "Audit log" tab to "Activity"
- 4f65d12: Make the Project Assistant dock a continuous experience across the dashboard. The dock stays expanded across page navigation and swaps in the new page's suggestions; every suggestion set is colocated in one route-keyed object with question-phrased titles and per-subject icons, and chips animate in on route change. The expanded composer gets a Granola-style grey tray with a bordered inner input, the Cmd+/ hint moves to the breadcrumb bar, and the chat panel opens as an extension of the pill — including a matching slim composer.

  Elements: add `theme.customCss` to `ElementsConfig` — extra CSS injected into the Elements shadow root after the built-in stylesheet, the supported escape hatch for embedders restyling the stable `aui-*` class hooks (host-page CSS cannot reach into the shadow DOM).

### Patch Changes

- 4f65d12: Fix the Project Assistant dock losing or duplicating the first message sent after a cold page load.

  Elements: the history-enabled runtime now mounts immediately instead of waiting for auth — the previous auth gate swapped the without-history runtime for the history one when the session resolved, replacing the runtime and wiping any message sent into the first. The thread-list adapter resolves request headers through an async `getHeaders` that awaits the session fetch, so its bind-time `chat.list` waits for auth instead of failing. The custom transport is also resolved in its own memo so churn in the default transport's dependencies (MCP tool discovery settling, auth, connection status) no longer changes the transport identity mid-turn, which rebuilt the per-thread runtimes and discarded in-flight optimistic messages.

  Dashboard: the dock's queued-prompt bridge appends exactly once — a throw from the placeholder thread core (before the real core binds) leaves the prompt queued for retry, while a successful append never re-fires, fixing both the dropped first message and the duplicate sends that minted a fresh chat per attempt. The server-assistant transport keeps at most one chat.load poll loop alive per dock: each send aborts the previous turn's poller, so a turn that never reaches a terminal row no longer leaves zombie polling loops behind.

- Updated dependencies [4f65d12]
- Updated dependencies [4f65d12]
  - @gram-ai/elements@1.37.0

## 0.72.0

### Minor Changes

- 0d51b12: Assistants UX: the detail panel is wider and split into Overview and Sessions tabs, system instructions open in an editable modal, the active/paused status toggle is available on the detail panel (shared with the index cards), and index cards show a mini activity sparkline derived from chat session activity.
- 0d51b12: Assistant tool-call audit events no longer appear in the platform audit logs feed or its facets. They are surfaced instead on a new "Audit log" tab on the Assistants page, filterable by assistant, backed by new `subject_type` / `subject_id` filters on `auditlogs.list`.

## 0.71.0

### Minor Changes

- 87cb734: The Project Assistant now cycles a set of whimsical "thinking" verbs while it works and types replies onto the screen token-by-token, emulating an SSE stream over the poll-based transport.
- 430deac: Add tokens under management (TUM) billing for enterprise organizations. The billing page now shows enterprise orgs their TUM consumption for the active billing cycle against the contracted monthly allowance, replacing the self-serve usage meters. TUM counts token usage only from agent sessions Gram has stored non-metrics data for (chats, tool calls), excluding OTEL-forwarded token metrics from uninstalled users. Platform admins get an admin-only section on the billing page to set the contracted monthly token limit, an alert email (alerting to follow), and the billing cycle anchor day, backed by the new `usage.getTokensUnderManagement` and `usage.setBillingMetadata` endpoints and a `billing_metadata` table. Contract changes emit `audit_log.billing_metadata_event_v1` audit events.
- 430deac: The tokens under management endpoint now returns usage history: the trailing 12 billing cycles, each with a per-UTC-day breakdown. Chat qualification is evaluated per cycle, so daily points sum exactly to each cycle's TUM. The enterprise billing page renders this as a bar chart with day and billing-cycle granularity toggles, including a contracted-limit line in the cycle view.

### Patch Changes

- 8759477: Auto-configure remote identity providers for custom remote MCP servers when OAuth
  metadata can be discovered, including reusing existing issuers and deriving a
  display name from the issuer URL.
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

- 850b430: Add a Distribute MCP servers step to onboarding. Teams can search the MCP catalog and distribute selected servers to their organization during setup, running the deploy → bundle → publish flow inline. Servers that require OAuth are auto-configured with Speakeasy OAuth, matching the catalog add-server flow. The onboarding list shows only servers Gram can fully auto-configure (OAuth with dynamic client registration); servers needing manual setup (OAuth without DCR, API keys) remain available in the catalog.
- 657f61c: Add a "Platform Status" link to the profile menu, pointing to the Speakeasy status page.
- 46374b8: Show which tool the Project Assistant is calling while it works. Tool calls
  and their results now render in the side panel as they happen, instead of the
  conversation sitting silent until the final reply lands.
- b5fc99c: Promoted Agent Sessions to top-level Observe navigation.
- b4e32a6: Promoted Employees and Costs to top-level navigation.
- d857151: Open prompt-based ("LLM-judge") risk policies to all message types.

  Previously the judge was hard-scoped to `tool_request` in both the realtime
  scanner and the batch analyzer, regardless of the policy's `message_types`. The
  judge now runs on whatever types a policy declares (`user_message`,
  `tool_request`, `tool_response`, `assistant_message`), and the policy form lets
  you choose them instead of locking to tool requests.

- 4207390: Moved Risk Events into the Secure section.
- 30cefe6: Add a "Source" filter to the Tools logs/insights pages so tool traces can be narrowed by originating agent (Claude Code, Cursor, Codex, …).
- 0c7373d: Added unified Tools insights for hosted MCP servers, shadow MCP servers, local tools, and skills.
- Updated dependencies [87cb734]
- Updated dependencies [9bc9a1d]
  - @gram-ai/elements@1.36.0

## 0.70.1

### Patch Changes

- ba8bdd4: Direct assistant MCP authentication prompts to the assistant's owner instead
  of whoever happened to trigger the assistant. Slack onboarding now records the
  owner's Slack identity in the assistant's instructions, runtime guidance
  delivers OAuth links to the owner (ephemeral or DM) and tells anyone else that
  the owner has to complete the connection, and prompts shown when the owner is
  unknown now say explicitly that authentication is for the owner — so an
  unexpected auth message is no longer mistaken for a failed setup.
- 2a7fbec: Fix a request storm of `GET /rpc/auth.info` 401s introduced by the command
  palette's Recently Visited feature. The user-id lookup issued an unconditional
  `auth.info` request from the always-mounted palette (including on the
  unauthenticated login page). The session lookup is now gated on the palette's
  open state, and the page-visit recorder reuses the session already fetched by
  the auth provider instead of issuing its own request.
- f18938f: Fix dark mode visibility in the enterprise onboarding flow. The onboarding stepper and the instrument-agents step now use theme-aware colors so text and controls remain legible in dark mode.
- 15bb129: Add a Configure policies step to onboarding. Teams can enable the Shadow MCP guardrail and per-category detection policies (secrets, PII, prompt injection) directly during setup, with state persisted via the risk policy API.
- cc9d8ee: Add optional `name` (display name) and `logo_asset_id` to remote session issuers across both the project-scoped (`remoteSessionIssuers`) and organization-scoped (`organizationRemoteSessionIssuers`) services. On create, `name` is trimmed and stored as NULL when empty; on update it follows the same three-state semantics as the nullable endpoint fields (omitted keeps, empty string clears). `logo_asset_id` is set-only for now (no clear path, no upload UI yet). The dashboard renders the display name as the primary label with the issuer URL as the secondary line, exposes an optional Display name input on the attach and modify sheets, and renders a logo when one is present. On the attach sheet the Display name auto-derives from the Issuer URL hostname until the operator edits it, matching the existing Slug behavior.

## 0.70.0

### Minor Changes

- 84240ec: `Cmd+K` — and a new magnifying-glass trigger beside the logo — now searches
  across resources (MCP servers, sources, deployments, environments, assistants,
  plugins, and admin-only risk policies, detection rules and approval requests),
  all app pages (auto-enumerated from the route map), and offers a free-form
  "Ask AI" hand-off to the Project Assistant.
- 489f7fe: Support publishing Remote MCP-backed `mcp_servers` to collections alongside toolset-backed servers. `collections.attachServer` / `collections.detachServer` accept either `toolset_id` or `mcp_server_id` (exactly one), `collections.create` accepts `mcp_server_ids` in addition to `toolset_ids`, `collections.listServers` returns both backends merged by publish time, and `ExternalMCPServer` exposes `mcp_server_id`. In the dashboard, the Publishing section, the create-collection form, and the collection detail edit-servers picker all offer Remote MCP-backed servers, and the Remote MCP server settings page gains a Publishing section.

### Patch Changes

- e99b6fc: Change the Project Assistant keyboard shortcut from Option+Shift+W to Cmd+/ (Ctrl+/ on PC), updating the trigger's hover hint and tooltip to match, and add a hover tooltip to the sidebar collapse button showing its Cmd+B shortcut.
- 327fc15: Fix "Server not found" on the catalog detail page for servers whose `registrySpecifier` was not in the first page of the unfiltered catalog list (e.g. `com.pulsemcp.mirror/datadog`). The backend `ListCatalog` aggregates across registries and caps results at 100, and only emits a `nextCursor` for single-registry queries, so the detail page could never reach deep entries. The lookup now passes the specifier's last path segment as a `search` filter so the upstream registry narrows the result set and the target server lands in the first page.
- de92585: Order and filter agent sessions by their latest persisted chat message instead of original session creation time, and show that activity time in the dashboard sessions list.
- 30a5bb6: Dim inactive access rules when no blocking Shadow MCP policy exists while keeping rule actions available
- a1038ec: Fix feature-flag gated UI (e.g. the Device Agent nav link) staying hidden even when the flag is on. PostHog loads feature flags asynchronously, but `useTelemetry()` consumers never re-rendered once flags resolved, so `isFeatureEnabled(...)` reads were stuck on their pre-load value. `useTelemetry` now subscribes to PostHog's `onFeatureFlags` event and re-renders consumers when flags resolve or change, making every `isFeatureEnabled` call site reactive.
- a0a0ebe: Align Risk Policies page title with design system
- ee1c922: Remove the `value_hash` field from environment entries. It was documented as a way to identify matching values across environments, but every code path computed it from the already-redacted display value (`val[:3] + "*****"`), so it collided for any two values sharing a 3-character prefix and never reliably identified matching values. The only dashboard consumer grouped by it, and because colliding values also render identical redacted strings, the grouping was never observable. Replaced the dashboard's value-hash grouping with direct per-environment value tracking and dropped the field from the API surface.
- cfd120a: Removed the deprecated standalone Slack app feature. The dedicated Slack app pages, their backend endpoints, and the associated event-handling workflow have been retired. Slack continues to work through assistants and triggers, which is the supported path.

## 0.69.0

### Minor Changes

- 5d59ae9: Support adding Remote MCP-backed `mcp_servers` to plugins alongside toolset-backed servers. `plugins.addPluginServer` accepts either `toolset_id` or `mcp_server_id` (exactly one), `PluginServer` exposes `mcp_server_id`, and `display_name` is now optional (defaulting to the backing toolset or mcp_server name). Plugin bundle generation resolves the preferred endpoint for mcp_server-backed servers (custom-domain over platform, then oldest) and emits them as OAuth HTTP servers with no static auth header. In the dashboard, the plugin add-server picker and server cards offer and render Remote MCP-backed servers (gated on the `gram-remote-mcp` feature flag).

### Patch Changes

- fb3f0ca: Two Project Assistant sidebar fixes:

  - Make the server-assistant transport poll adaptively for replies: poll quickly for the first few iterations (so short turns surface within a few hundred milliseconds instead of waiting a full fixed interval), then back off geometrically to the steady-state interval for long, tool-heavy turns. Reduces the perceived latency of the project assistant relative to the old streaming AI assistant.
  - Strip the backend's `<message-context>` framing (and drop framing-only turns) from the rendered transcript via Elements' new `history.transformChatMessage` hook, so reopening a historical thread no longer shows a raw block exposing internal event/MCP-auth metadata.

- fbd0398: Add right-click (context-menu) support to dashboard cards. Right-clicking a card opens a menu of the same actions shown by the card's visible `⋯` button, driven by one shared `Action[]` so the two never drift. Applied to every card that already exposes an action menu — Plugin, Source, Environment, Assistant, Custom Tool, Prompt, and Resource cards — via a reusable `CardContextMenu` primitive. The right-click menu honors the same RBAC gating as the `⋯` menu (e.g. the Environment "Clone" action stays hidden without `environment:write`).
- b23c7f3: Fix the catalog Add Server dialog rendering duplicate-looking endpoint checkboxes when a registry entry exposes the same streamable-http URL twice (e.g. Datadog publishes an OAuth variant and an API-key variant under one URL). Same-URL remotes are now collapsed in the UI, matching the backend's deploy-time behavior of picking the first URL match.
- 3fd496d: Redesign the app shell as a sidebar-only vertical split. The full-width top nav bar is removed and all of its functionality moves into the sidebar: a combined org/project workspace switcher and the logo in the header, and the account menu in the footer (inline theme toggle, Docs/Changelog/Get Support, and a new **Roadmap** link replacing the old bug/feature link). Light mode is now the default, the brand gradient line sits beneath the main-panel header, and pages gain a `Page.Header.Actions` toolbar slot. Switching projects now shows a nav skeleton instead of flashing empty while permissions reload.
- c6517cb: Redesign the Overview tab of the experimental MCP server details page (`/x/mcp` route) into status-driven cards. Server Address, Authentication, and Source/Tools each render as a consistent card with a Ready / Needs Setup signal: the Server Address card shows the connect URL plus the shareable `/install` page URL, and the Authentication card derives an explicit posture (Gram-only, Gram + remote, remote-only, or open to anyone) so a public server with no remote identity is correctly flagged as unsecured. Adds an early-access banner and an "Enhance your server" section, and wires the install-page Customize action to the Settings tab.
- 989d905: Gate the Device Agent pages and sidebar nav item behind the `gram-device-agent` feature flag (defaults off). The nav link is hidden entirely when the flag is off, and the page redirects away so it can't be reached by direct URL.
- Updated dependencies [fb3f0ca]
- Updated dependencies [7acfbee]
  - @gram-ai/elements@1.35.0

## 0.68.0

### Minor Changes

- 69d8cdb: Add read-only tool filtering visibility on the MCP details page Tools tab. New `mcp:read`-scoped `listToolFilters` methods on the `toolsets` and `mcpServers` services resolve the effective tool variations group (`mcp_servers` then `toolsets`) and return the available filter scopes (tags) with their member tools plus the tools excluded from all filters, mirroring the runtime `?tags=` behavior. The dashboard Tools tab renders a scopes panel above the tool list when filtering is enabled, with per-tag tool membership and a tag chip that filters the list below.
- 4feb400: Add the enterprise onboarding wizard at `/<org>/setup` that walks new orgs through five steps end-to-end: SSO setup via WorkOS, directory sync, publishing a private plugin marketplace to GitHub, instrumenting each agent platform (Claude Code, Claude Cowork, OpenAI Codex, Cursor) with the org's marketplace and observability plugin, and confirming traffic is flowing.

  Includes:

  - New `Create Plugin Marketplace` step that wraps the same GitHub publish flow as the Plugins page, with a typeahead-driven GitHub-user picker for collaborator access (replaces the old comma-separated input).
  - `Instrument Agents` step that surfaces per-platform setup instructions with auto-generated API keys, marketplace URL / repo URL / plugin slug substitution, eligibility gating (Claude Teams/Enterprise check), and platform-specific screenshots. Coming-soon entries for GitHub Copilot, Gemini, Glean, and AWS Bedrock are rendered as a half-width muted grid and excluded from the configured/total count.
  - Wizard resume logic backed by `organizations.getOnboardingStatus` and `plugins.getPublishStatus` — reloading lands on the deepest known-incomplete step instead of step 0.
  - `organizations.sendEnterpriseAdminOnboardingEmail` endpoint and a super-admin "Onboarding" tab for dispatching the enterprise-admin invite email (Loops template `cmpqyxnzl00hj0jwtkibhyjdz`), which deep-links recipients into the active org's wizard.
  - `organizations.verifyOnboardingHooksSetup` polling endpoint that surfaces recent hook events from ClickHouse for the `Confirm Traffic` step.
  - Wizard chrome: header with Docs / Get Support (Pylon) / Go to Dashboard buttons, footer with the moonshine ThemeSwitcher, and a project-slug query-string override on the SDK provider so the wizard can hit project-scoped endpoints from org-level routes (falls back to the `default` project when unset).

- 51fadba: Make the generated marketplace name configurable per-project. Adds `plugins.getMarketplaceSettings` and `plugins.updateMarketplaceSettings` on the management API plus a Marketplace settings dialog in the Plugins tab. The default is now `<org-slug>-speakeasy` (previously `<org-slug>-gram`); the org-slug prefix keeps defaults unique across customers so end users installing from two Gram marketplaces don't collide. Saving an override on a project that already has a published marketplace auto-republishes the new manifest to GitHub. References to "Gram" in the generated README, plugin descriptions, and hook scripts are rebranded to "Speakeasy"; URLs, env-var names, and HTTP header names are unchanged.

### Patch Changes

- f0b17a8: Auto-create a default MCP endpoint when importing a remote MCP server as a source. Previously the import created the server but required the user to add an endpoint by hand before it could serve traffic. The import flow and the detail-page re-link flow now pre-stage a default platform endpoint with slug `{orgSlug}-{random}`. Endpoint creation is best-effort: a failure leaves the source intact and surfaces a warning toast, and the server stays disabled so the endpoint begins serving once the user enables it.
- 9bdb3cd: Fix inconsistent results in the filter dropdowns on the Insights and Logs pages (e.g. "Filter by user email"). `MultiSelect` filtered its own option list while cmdk's built-in filter was also enabled, so the two raced as the user typed: valid matches could fall into the "No results found" empty state and it could stay stuck when characters were deleted. The component's own filter is now the single source of truth.
- d33c557: Fix dashboard release-stage badges so preview/beta labels render consistently in side nav and tab navigation.
- 1b2edcd: Insights now only counts workspace members across the Employees and Role views, excluding activity from impersonating superadmins that previously showed up as a raw UUID.
- f2072b1: Improve confirmation dialog for deleting Shadow MCP access rules
- Updated dependencies [e39ea7e]
  - @gram-ai/elements@1.34.0

## 0.67.0

### Minor Changes

- 55a25ac: Add management APIs and dashboard UI for enabling and configuring MCP server tool filtering via tool variation groups.
- 254158e: Add an org-level Device Agent page (`/<org>/device-agent`) under the Secure nav group: per-OS install instructions for the Speakeasy device agent, `managed.json` MDM configuration reference (schema, paths, example), and self-service `org_token` generation via the new `agent` API-key scope (mint/rotate from the page, with a ready-to-paste `managed.json` copied to the clipboard).

  Also patches the CLI loopback callback (`CliCallback.tsx`) to append `&email=<userEmail>` to the redirect, which the device agent's one-shot OAuth-loopback enrollment requires.

### Patch Changes

- 1078e46: Add an optional `user_id` filter to the risk events list. The Risk Events page now exposes a "User contains..." search box that filters findings by the chat's external user id (case-insensitive substring match), alongside the existing policy and rule filters.
- 1cb069e: Fix the audit logs page AI Insights setup so it no longer calls `toolsets.list` without a project slug from org-level routes.
- a86651b: Fix the shared `Link` component so external links render inline with surrounding text. The external-link icon was wrapped in a block-level flex container, which stretched inline links to full width and pushed trailing punctuation to a new line; the icon now sits inline on the text baseline.

## 0.66.0

### Minor Changes

- 0653bf4: Add `agent.getPlugins` management API method consumed by the Speakeasy device agent. The endpoint accepts an `email` query parameter, resolves plugin assignments for that email plus the `*` wildcard within the caller's org, and returns the published plugins as Claude Code marketplace + plugin references (drops directly into Claude Code's `extraKnownMarketplaces` and `enabledPlugins` settings). Authenticates with an org-scoped API key carrying the new `agent` scope.

  Adds `agent` as a selectable scope on the existing API Keys page so admins can mint these tokens from the same place every other scope is minted.

  Adds `email` as a first-class principal URN type (`urn.PrincipalTypeEmail`) so admins can assign plugins by email address. Existing `user:` and `role:` URNs are unchanged; the wildcard `*` is now exported as `urn.PrincipalWildcard`.

- 598d0d8: Re-target AI Insights sidebar at project toolsets instead of hardcoded Speakeasy MCP. The sidebar now connects to all toolsets configured in the current project.

### Patch Changes

- 91e166d: Add an employee data-flow graph endpoint and dashboard visualization for workforce observability.
- 9fde650: External MCP proxy servers (whose tools cannot be enumerated until a user authenticates) now appear in the "Specific MCP Servers" picker when creating an access role, and no longer display a misleading "No Tools" badge on the MCP list and table views.

## 0.65.1

### Patch Changes

- 3d2afcf: Added a risk-only toggle to trace panels and deep-linked Risk Events to open with risk filtering enabled

## 0.65.0

### Minor Changes

- d7c9904: Assistant onboarding: new Slack setup card lets you pick capabilities (send, read, react, etc.) and which events wake the assistant up, then provisions a dedicated per-assistant Slack toolset instead of reusing a shared one. The card warns about "always-on" event firehoses, and the onboarding agent now offers plain-English filter narrowing after Slack install.

## 0.64.0

### Minor Changes

- 67be909: add tool variations menu to source detail Tools tab
- 6039fe5: Add `risk.customRules.suggest` endpoint that calls OpenRouter to turn a one-line description ("what do you want to detect?") into a prefilled custom detection rule. The dashboard's New Custom Detection Rule sheet now opens on a single textarea, calls the new endpoint, and lands the operator in the editable review form with the suggested rule_id, title, description, regex, and severity.
- 6f176bb: Add dashboard UI for reviewing Shadow MCP requests and managing project-scoped access rules.
- 6039fe5: Add a rule playground: from the Detection Rules detail sheet, the operator pastes a sample into a textarea and the dashboard calls the new `risk.rules.test` endpoint which dispatches to the same scanner code (gitleaks, Presidio, prompt-injection, regex) the worker uses. The response is a list of `TestDetectionRuleMatch`es mirroring the runtime risk_result shape.

  Drop the severity-override UI from the rule detail sheet. The override edit / reset affordances will return in a follow-up PR; default severity continues to render as a row badge for context.

### Patch Changes

- e4c2bfb: Logs filter search bars can now be cleared with the Escape key or by emptying the box, not just the × button. This applies to the MCP Server Logs filter bar and the shared SearchBar (Agent Sessions, etc.). Escape only clears when there is text to clear, so an empty box lets the key bubble to close a surrounding popover.
- 649a7cb: Fixed sidebar nav hover highlight snapping back to active route when moving between items.
- 72ccf7b: Fixes login journey for allowed orgs
- Updated dependencies [faaab73]
  - @gram-ai/elements@1.33.2

## 0.63.0

### Minor Changes

- 37158f0: ingest tags declared on Gram Function tools (top-level `tags` on the manifest and `tags?: string[]` on the TS framework `ToolDefinition`) and expose them through the management API; the playground tool editor now opens for function tools the same way it does for HTTP tools
- 7e4501e: Metric cards now display abbreviated numbers (1.5K, 2.3M) instead of raw comma-separated values.
- 5875739: Added remote-based MCP server authentication UI
- 50ab453: Add SSO and SCIM feature flags with WorkOS event sync. Admin settings now includes product feature toggles for SSO and SCIM. The Identity page shows connection status and gates configure buttons on these flags. Team page invite button is disabled when SSO is active. WorkOS event processing now handles all SSO connection and SCIM directory sync lifecycle events.

### Patch Changes

- 1871808: Fix the triggers page failing to load whenever a wake trigger has fired or been cancelled. The triggers list response advertised a status enum of `active | paused`, but wake triggers transition through `fired` and `cancelled` too, so the dashboard's response validation rejected the payload and surfaced a generic "Response validation failed" error. The status enum now includes all four states, and the triggers page renders distinct badges for fired and cancelled triggers instead of mislabelling them as "Paused".

## 0.62.0

### Minor Changes

- 5b5dc6d: Replace Vaul drawers with Radix sheets for chat detail panels, restoring text selection in trace/log views and removing the unused drawer dependency.

### Patch Changes

- 5a9c1f4: expose the Destructive CLI Commands category in the risk policy form so customers can opt into `cli_destructive` scanning, and stop silently stripping the source when editing policies that had it set via the API
- 217b173: Fix the empty "Logs" panel on a source's Deployments tab. The embedded panel was comparing a kind string (e.g. `"function"`) against log events' `attachmentId` (a UUID) and was also sending the wrong type token (`"function"` instead of the backend's `"functions"`). Now filters on `event.attachmentType` with the correct backend constants (`functions`, `openapi`, `external_mcp`), so per-source deployment logs render as expected.

## 0.61.0

### Minor Changes

- 23d2150: expose tags on tool variations and add a tags row to the playground tool editor for HTTP tools, with chip input, base-source quick-add, override indicator, and reset-to-source affordance
- 46e00ac: Migrate dashboard tables to Moonshine Table with sortable insights columns and remove the legacy table wrapper.

### Patch Changes

- 821f4a2: Redesign the org home page with a two-column layout. Left rail shows compressed Recent challenges (color-coded deny pills, sidebar-friendly width) and Recent activity (sharing the audit-log action color scheme). Right column shows projects as a thin rectangular stack (list view) or a 1/2/3-column card grid (grid view, toggle persisted in localStorage). Each project row/card shows the most recent audit-log action with a hover tooltip for full UTC + local timestamps, a facepile of active contributors (up to 10, sourced from audit-log actors with a deterministic earliest-by-joinedAt fallback), a star to favorite/unfavorite (stored client-side per org), and a kebab menu (favorite toggle, project settings, view audit logs, copy slug). New "Add New" dropdown next to the search bar offers Project / Team member / Role, gated by `org:admin`. Favorites surface in their own section above an "All projects" divider when present.
- 5ded32c: Preserve theme and saved project favorites when logging out.

## 0.60.0

### Minor Changes

- b58bf0f: Adds an org-level AI Integrations product surface with Cursor as the first provider. Organization admins can connect a Cursor Admin API key from org settings, and an hourly Temporal workflow polls Cursor for token and cost usage events and writes them into ClickHouse `telemetry_logs` so the dashboard shows Cursor usage and cost alongside Claude Code data. The dashboard cost copy is updated to reflect Cursor and Claude Code coverage, and the employee detail page now shows cost beside total tokens.
- ed12a35: Add multiple role support to the RBAC system. Users can now be assigned multiple roles simultaneously, replacing the previous single-role assignment model.
- 3b8bfb4: Adds `risk.results.listForAgent` — a redacted variant of `risk.results.list` for AI assistant / MCP consumption. The new endpoint returns the same fields as `listRiskResults` but replaces the `match` field with `match_redacted`, an opaque token of the form `<redacted len=N sha=XXXXXXXX>` where `N` is the byte length and `XXXXXXXX` is the first 8 hex characters of `sha256(match)`. Identical secrets produce identical fingerprints so agents can dedupe leak counts without ever seeing secret content.

  `shadow_mcp` findings pass `match` through verbatim because the value is a server URL or stdio command identifier (already shown unmasked in the dashboard), and exact byte positions are coarsened to a single `position_known` boolean to remove reconstruction signals.

  The dashboard's AI Insights sidebar gains risk-aware suggestions on the Security Overview and Policy Center pages, plus a system-prompt rule that bars the assistant from echoing `match_redacted` values verbatim.

### Patch Changes

- 9d6ba7b: The Source Activity panel on the Remote MCP source overview now shows real telemetry for the last 7 days, scoped to that remote server via the new `remote_mcp_server_id` filter. `TelemetrySummaryRow` and `ToolBarList` are extracted into a shared `SourceActivityPanel` component consumed by both the OpenAPI and Remote MCP source overview tabs.
- 4b49beb: Expand the assistant onboarding personality picker with Brad and Walker, rebalance Quinn against Nolan and Daniel, and group team voices into a compact chip row above the generic preset cards (Friendly / Professional / Playful / Analytical / Teacher).
- 8e247f9: Chat loading is now paginated by generation, returning one generation per request. The chat detail panel fetches older generations in parallel until the full transcript is assembled, so long-running sessions no longer stall on the initial fetch.

## 0.59.0

### Minor Changes

- d755880: Assistants spec panel now has a "Sessions" quick link that opens Agent Sessions filtered to that assistant.

## 0.58.0

### Minor Changes

- 12a0fa3: Add risk overview summary metrics, charts, and trend data for recent policy findings.

### Patch Changes

- 3db9f30: Deleting a custom domain now soft-deletes every `mcp_endpoints` row registered under it across all projects in the org, emits one `mcp-endpoint:delete` audit event per cascaded row, and the dashboard delete-confirmation modal previews the impacted endpoints via the new `/rpc/domain.listMcpEndpoints` endpoint.
- 7b002eb: The Assistants spec panel now links each attached MCP server to its MCP details page, so you can jump straight from the draft view to inspect or configure the server.
- 85790f1: The active/paused indicator on each assistant card is now an interactive switch — you can pause or resume an assistant directly from the assistants list without opening it.
- 12a0fa3: Add risk overview summary metrics, charts, and trend data for recent policy findings
- 35a7938: Improved server names in hooks logs. Improved UI for inspecting indiivudal logs
- Updated dependencies [12a0fa3]
  - @gram-ai/elements@1.33.1

## 0.57.0

### Minor Changes

- 5e00422: Add the initial Remote MCP-backed MCP server management UI under the `gram-remote-mcp` feature flag.
- f9b43d9: Add deny rules (exceptions) to RBAC role editor, allowing admins to grant broad access then carve out specific resources or tools that a role should not access

### Patch Changes

- 2cdae0e: Fix token graph blanking when filtering by agent type on /insights/costs
- 8dcf760: update @speakeasy-api/moonshine dependency to 1.36.1

## 0.56.0

### Minor Changes

- 639952a: Add a beta Risk Events log under Logs for reviewing and managing policy-flagged or blocked findings.

### Patch Changes

- 93d7919: Keep the OAuth wizard auto-configure path on OAuth Proxy setup with DCR credentials, even when user-session onboarding is enabled for the organization.
- 3f928eb: Fixes agent log drawer accessibility warnings

## 0.55.0

### Minor Changes

- 129e642: Add "Install All" button to collection detail page for bulk server installation
- 4ea14f3: Enforce RBAC on the collections API. `List` and `ListServers` now require `org:read`; `Create`, `Update`, `Delete`, `AttachServer`, and `DetachServer` require `org:admin`. The dashboard's sidebar, collections list, and detail pages open up to `org:read` members, while create/edit/delete and server attach/detach controls stay behind `org:admin`.
- 4eadd44: Show assigned roles on pending organization invites and allow org admins to change the role before acceptance. Invite creation and invite role changes now emit audit log entries.
- b8ed614: Adds filtering and clearer presentation for trace entries

### Patch Changes

- 7a82597: Filter the plugin "Add Server" dialog to exclude toolsets already attached to the plugin, preventing duplicate entries.
- fb40041: Show a graceful message in AI Insights and the Playground when an organization runs out of chat credits. Previously the chat would silently stop streaming on a 402 from the gateway because the AI SDK masks stream errors by default. The thread now renders `You've reached the chat credit limit for this account. Click the "Get Support" button at the top of the page to reach out about upgrading.` and the new `describeStreamError` / `CREDITS_EXHAUSTED_MESSAGE` exports are available on `@gram-ai/elements` for downstream consumers that want to react to the same condition.
- Updated dependencies [fb40041]
  - @gram-ai/elements@1.33.0

## 0.54.0

### Minor Changes

- ea88bb7: Add `Preview` and `Beta` release-stage badges so pre-GA features are clearly labeled wherever their name appears. The same badge renders inline on the sidebar nav entry (with a hover tooltip explaining the stage), the page section title, sub-route tabs, and raw `<h1>` headings. Tagged in this release: **Assistants** as preview; **Risk Overview** and **Risk Policies** as beta; **Insights → Employees** and **Insights → Costs** as preview. Also: the Policy Center nav entry is renamed to **Risk Policies** to match its page heading and URL, the Risk Overview empty state now uses the same dashed-border box treatment as Risk Policies, and a handful of pages that were missing a top-level title (SDKs, Integrations, Roles & Permissions, Audit Logs) now have one.

### Patch Changes

- 0f52a3e: The playground's Connect button now drives the issuer-gated OAuth flow when a toolset is bound to a user-session issuer, so connecting to MCP servers like `speakeasy-team-github` lands an upstream session that the runtime can resolve. The connection-status badge and the 401 challenge on `/mcp/{slug}` both read from the issuer-gated session store for these toolsets, and the security-check fallback now always emits a non-empty `resource_metadata` URL.

## 0.53.1

### Patch Changes

- 3eaeb9b: Rename the plugins publish CTA from "Publish to GitHub" to "Publish Private Marketplace".
- 2b15965: Allow users to rename MCP servers from the server detail page without changing the server URL slug.
- f837455: Updated risk overview and policy page headers to match the shared page layout and Moonshine CTA patterns.

## 0.53.0

### Minor Changes

- ff01624: Onboarding now asks for the assistant's name and personality as two separate steps instead of one combined card. When the user has already named the assistant in chat ("call it X"), the agent skips the name picker and goes straight to the personality step.
- 3517705: add search bar to MCP servers listing page
- fa5ef43: Add Codex (OpenAI) hooks support. A new `/rpc/hooks.codex` endpoint accepts all six Codex hook events (SessionStart, PreToolUse, PermissionRequest, PostToolUse, UserPromptSubmit, Stop), enforces org-level risk policies on blocking events, and records telemetry to ClickHouse. The plugin generator now produces a downloadable Codex observability plugin (ZIP and install script) that registers the hooks with a Gram marketplace entry in `~/.codex/config.toml`. The install instructions dialog gains a Codex tab alongside Claude Code and Cursor.
- d807fe6: Rename the org "Security" tab to "Identity" and refresh the SSO / Directory Sync cards: drop the SAML-specific branding (Single Sign-On / SSO instead of SAML SSO), replace the hover popover with a tooltip on a fully clickable Configure button, and capture an `identity_provider_interest` PostHog event on click so the team is pinged in Slack when a customer expresses interest. Clicking now confirms with a success toast.
- bbfecc5: Allow adding multiple GitHub collaborators when publishing plugins to a marketplace. The publish dialog accepts a list of usernames as chips, and the `publishPlugins` API now takes `github_usernames` (array) instead of `github_username` (string).
- 1057ea9: Add OTEL forwarding: customers can configure a URL and headers on the Org Logs page, and a body-tee middleware mirrors every payload received on `/rpc/hooks.otel/v1/*` to that endpoint. Forwarding is org-wide, async (bounded worker pool, fire-and-forget on failure), capped at 4 MiB per request, and gated behind `org:admin` for writes / `org:read` for reads. Header values are encrypted at rest and never returned by the API.
- db033c9: Make the Project Overview page date range configurable via a `TimeRangePicker` in the header, matching the Insights and Logs pages. The selected range is URL-backed (`range`, `from`, `to`, `label`), the default is still the last 7 days, and the "Explore with AI" suggestions reflect the active range.
- a5e0990: Added support for configuring webhooks to deliver audit log events to external destinations.

### Patch Changes

- 491f3b8: add an opt-in L1 ML prompt-injection classifier (deberta-v3) that runs alongside the heuristic baseline. enable the new "ML classifier (deberta-v3)" rule under the Prompt Injection category in the policy editor to layer the classifier on top of L0 heuristics. detection runs in a sidecar service; configure with `PI_CLASSIFIER_URL` and `PI_CLASSIFIER_THRESHOLD` (default `0.9`)
- 055d650: Onboarding now asks for Slack credentials in the order users encounter them in Slack's UI: Signing Secret first (Basic Information), then Bot User OAuth Token, then User OAuth Token (both on the Install App / OAuth & Permissions page). No more pasting `xoxb-` into the signing-secret field.
- 7290607: Removed the 1-public-MCP-server cap on accounts without an active subscription. Users can now enable as many public MCP servers as they want on any plan.
- 86023a0: Prevent a transient "toolset not found" error from appearing immediately after deleting an MCP server's toolset.
- 476e7d2: Disable Create Assistant buttons in the dashboard when the user lacks the permissions needed to create one, with a tooltip explaining why.
- Updated dependencies [4069ffd]
  - @gram-ai/elements@1.32.1

## 0.52.0

### Minor Changes

- 35b4b51: The assistant onboarding chat now connects to every MCP server attached to the assistant, not just the first one, so the agent can call tools across all configured toolsets.
- c6944af: Repurpose the Agents insights tab into an employee token observability dashboard. The new view shows per-employee token consumption, estimated cost, tool usage breakdown, and platform/model distribution. Clicking an employee row opens a detail dialog with model-level usage, time-series charts, and tool breakdown. Results can be scoped to specific coding tools like Cursor or Claude Code, and the outdated Elements setup modal no longer appears on this page.

### Patch Changes

- b2012be: Fix expanding panel animation on the assistant page.
- Updated dependencies [35b4b51]
- Updated dependencies [35b4b51]
  - @gram-ai/elements@1.32.0

## 0.51.0

### Minor Changes

- 1f34b03: Unified the Observe filter bar for Insights Tools and Logs Tools views; server, email, and type filters are now multi-select dropdowns with OR semantics.
- 5d80d8c: Rebuild the assistant-onboarding Slack install step as two separate cards: an install card (workspace pick, install, Event Subscriptions Retry) followed by a tokens card. Copy rewritten for non-technical users, with the Event Subscriptions Retry step called out as the most common silent failure.

## 0.50.0

### Minor Changes

- 575c0ac: Overhauled MultiSelect component: new onValueChange/defaultValue API, option grouping, per-option styling, and singleLine fixed-height mode.

### Patch Changes

- 0ac8dba: Refactor Security Overview to use Page.Section wrappers, scrollable tables, and a lighter category label.

## 0.49.1

### Patch Changes

- 6b070cd: Assistant onboarding now installs a Slack app reliably end-to-end: the install card stays in view until you click "I've installed it", a single approval grants both the bot and user OAuth tokens, and the generated manifest can no longer be rejected by Slack. Slack-touching assistants now get a Slack trigger by default — additive with any cron or other trigger you asked for — so the bot is reachable bidirectionally and you can talk back to it.

## 0.49.0

### Minor Changes

- 5b1da59: Add an Employees tab to the AI Insights section that tracks Gram uptake and compliance across organization members. Shows per-member token usage, compliance status, and last activity over the last 30 days, paginated at 25 per page. Usage is attributed by matching the email reported by each AI coding tool (Claude Code, Cursor) to the member's Gram account.

### Patch Changes

- 79d57ad: Always grant the full Slack bot-scope superset in the assistant onboarding manifest builder, regardless of which platform tools are attached. Slack manifests are static post-install — adding a scope later forces the user to delete the app and re-OAuth — so per-tool scope gating only locked future capabilities behind a forced re-install.
- 2c84295: Surface `environment:read` / `environment:write` in the RBAC dev toolbar and the
  `access.listGrants` fallback so the env-clone permission picker works end-to-end.

## 0.48.0

### Minor Changes

- 5136b45: Add the initial Remote MCP source management UI under the gram-remote-mcp feature flag: a Custom remote server entry in the Add Source dropdown, a URL-only create form, and a detail page with Overview, MCP Servers, and Settings tabs covering URL edit and a delete flow that lists the linked MCP servers and endpoints. Also renames the existing Third party server entry to Registry server.
- 50433e1: Upgraded dashboard and elements Tailwind dependencies to 4.2.4

### Patch Changes

- d1bdd11: Fix a crash in the RBAC dev toolbar when toggling `environment:read` or
  `environment:write` for the first time. The toggle handler spread `undefined`
  into a new state entry, producing an object without the `resources` field;
  the next render then crashed reading `.length` on undefined. Hardened
  `toggleScope` and `setScopeResources` to materialize a known-good baseline
  before spreading, and added a defensive `!= null` at the render site so any
  legacy malformed localStorage state can't crash either.
- 0b356a5: Fix Claude Code plugins not loading after restart. The `git-subdir` source
  type used by the marketplace proxy does not persist the plugin cache path
  across Claude Code sessions, causing "not cached at (not recorded)" errors
  on every relaunch. The marketplace URL returned by `getPublishStatus` now
  points directly at the git proxy (`/marketplace/p/{token}.git`) and the
  install instructions emit `"source": "git"` in the `extraKnownMarketplaces`
  snippet, which Claude Code caches reliably between sessions. The
  URL-based manifest endpoint and its rewrite logic have been removed.
- Updated dependencies [50433e1]
  - @gram-ai/elements@1.31.0

## 0.47.0

### Minor Changes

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

### Patch Changes

- 188e614: Add a credit-balance gate on `/chat/completions` for **free-tier** orgs: pre-request check returns HTTP 402 `insufficient_credits` once the cached Polar Chat Credits balance is exhausted. Pro and enterprise stay bounded by the existing OpenRouter monthly key cap; unifying the two limit sources is tracked separately. Speakeasy-internal orgs (`specialLimitOrgs`) bypass; cache misses fail open. Self-serve top-up checkout (`usage.createTopUpCheckout`) opens a one-time Polar product configured via `POLAR_PRODUCT_IDS_TOPUP`.
- e9f4a92: Add a Clone action to environment cards in the Environments page. The clone
  dialog lets users pick a new name and choose whether to copy only the variable
  names (with empty placeholders) or duplicate the encrypted secret values from
  the source. Encrypted secret values are never decrypted during the clone —
  ciphertext is copied row-to-row inside Postgres. Clone is gated by a project-
  level `environment:write` scope plus a per-resource read check on the source
  environment (either an `environment:read` grant on that specific env or a
  `project:read` grant on the project).
- 8ce7444: scan risk policies for prompt injection. enable the new "Prompt Injection" category in the policy editor to flag or block instruction overrides, role hijacks, system-prompt leaks, encoded payloads, delimiter injection, and shell tool-abuse attempts
- a25df49: Filter the "Recent Challenges" widget on the org home page to only show
  denied, unresolved challenges (previously it listed any challenge in any
  status). When there are no denied challenges, the widget now renders the
  same empty state used on the Denied tab of the Challenges page.

## 0.46.0

### Minor Changes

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

- 0978641: Default-attach Slack reaction tools during assistant onboarding and inject reaction etiquette guidance into the assistant's `# Behavior` section. Slack manifest builder now maps the reaction tool handlers to the `reactions:write`, `reactions:read`, and `emoji:read` bot scopes.

### Patch Changes

- b27c6bd: Allow publishing to GitHub when the org has only the observability plugin (no custom plugins required)
- 504c815: Allow setting custom policy messages to be shown to end users

## 0.45.2

### Patch Changes

- 485e9fa: Tag chat sessions started from the Assistants page with `X-Gram-Source: assistant` (was `assistant-onboarding`). Agent session logs now show `assistant` as the source for these sessions instead of conflating ongoing assistant chats with the onboarding flow.
- abf9f59: fix certain agent session side panel failing to load conversation history
- 07819a8: Show function memory and instances on source overview
- 8701c12: Redesign the MCP servers list on the plugin detail page so each entry
  matches the card pattern from the MCP list page: the Network icon in
  the dot-pattern sidebar, name plus tool-count badge in the header, and
  the Public / Private / Disabled status indicator on the footer left.
  The footer right has a trash icon button that removes the server from
  the plugin, and servers whose toolset has been deleted are flagged
  inline. Also extracts the shared status indicator from MCPCard,
  MCPTableRow, and the new card into a reusable
  `MCPStatusIndicator` component.

## 0.45.1

### Patch Changes

- 02712dc: Teams installing Gram-published plugins now get observability automatically.
  Each org's published marketplace ships a `base` plugin containing the team's
  hooks with credentials embedded — no manual SessionStart configuration, no
  credential paste, no risk of forgetting the setup step. Install once per
  machine and tool events flow into the Gram dashboard for the org regardless
  of how many feature plugins a team member also installs.
- ceaf5a8: Switch the Plugins list from a table to a card grid that matches the Collections
  page. Each plugin card surfaces name, slug, description, server count, and last
  updated time, and the existing delete action moves into a per-card menu. The
  empty state is replaced by the shared "create resource" tile so the layout stays
  consistent with Collections.
- b0726b5: Normalized observe component filenames to (section)(feature) pattern

## 0.45.0

### Minor Changes

- cc00be4: Assistants v0: server-side service, Temporal workflows + reaper, Fly.io / local Firecracker runtime providers, per-thread token manager, and the dashboard create/edit/onboarding UI for assistants with model, instructions, toolset and environment bindings.
- fb726e1: Reorganized Observe into tabbed Insights and Logs sections

### Patch Changes

- c44959b: Handle missing deployment and MCP detail routes with a not-found state instead of surfacing raw errors
- 745d0b2: feat(access): reassign members to the default role on role deletion and surface the affected members in the dashboard delete dialog
- 04c2dbf: Improve automatic setup of OAuth Settings for Remote MCP servers
- f32d4e2: Edit log filter chips on click instead of deleting
- 7721e8e: Add a one-click "Auto-Configure" path on the OAuth wizard's path selection step for OAuth 2.1 MCP servers, and drop the requirement that custom OAuth proxy configurations supply scopes.
- 2fa84af: click-to-reveal for sensitive data in risk findings
- 7c3be05: Support for shadow mcp blocking (block unapproved MCP servers org-wide)
- Updated dependencies [cc00be4]
  - @gram-ai/elements@1.30.1

## 0.44.0

### Minor Changes

- 58b4498: Support tool-level RBAC for MCP servers. Grants now use typed selectors with `resource_kind`, `resource_id`, `disposition`, and `tool` fields instead of untyped string maps. The dashboard scope picker stores toolset UUIDs (not slugs) as resource identifiers, fixing a bug where grants created via the UI never matched backend authorization checks. Public MCP servers correctly skip per-tool RBAC enforcement.

### Patch Changes

- 9ff743e: fix(dashboard): factor impersonation banner into page height calc so the bottom of the page stays reachable when impersonating an organization
- 5efc8d4: dashboard navigation polish: collapse both project- and org-level sidebars to an icon rail, fade-and-slide nav labels on collapse, show a click-loading spinner on nav items, reorder Chat Elements below Plugins, and unify the MCP and Playground empty states to match the Sources card pattern

## 0.43.1

### Patch Changes

- 1b6f532: add skill usage time series and users-per-skill charts
- ac59dac: feat(plugins): replace the Claude-only download button on the plugin detail page with a Download Plugin dropdown offering both Claude and Cursor
- Updated dependencies [2b2d423]
  - @gram/client@0.33.6

## 0.43.0

### Minor Changes

- e8e2d81: deps: lucide-react from 0.554 to 1.8.0
- ea3e1aa: Add GitHub publishing for plugins. Admins can publish generated plugin
  packages to a GitHub repository via a configured GitHub App, enabling
  distribution through Claude Code and Cursor team marketplaces.

### Patch Changes

- a74a72b: fix(ai-insights): stop sidebar crash on rapid Explore-with-AI clicks, and render `chart` / `ui` widgets in the agent session pop-out
- c797e16: fix: resolve ResizeObserver loop errors on navigation hover
- e81699f: Show the published GitHub repo URL on the plugins page, and include it in the publish success toast.
- 00a8f2a: Cursor hooks native MCP support. Token use tracking support for Cursor sessions
- Updated dependencies [3c581aa]
- Updated dependencies [a74a72b]
- Updated dependencies [e8e2d81]
  - @gram-ai/elements@1.30.0

## 0.42.0

### Minor Changes

- d8c6ce1: add support for publishing external servers into collections.
- cd8d31f: charts on the Hooks analytics page can now be expanded to full-width for easier reading
- a20f7df: Add risk analysis system for detecting secrets and sensitive data in chat messages.
- 1ee9f95: Improved Hooks dashboard with new charts, refined visuals, and smarter default filters.
- 04c6c30: Add team invite flow with accept page, configurable expiry, and security hardening

### Patch Changes

- 8c5d6e9: - Add stable URL deep-links for agent sessions in Chat Logs — the selected
  session now syncs to a `chatId` search param so `/logs?chatId=<id>` is
  shareable and survives reload.
  - Upgrade the default AI Insights model from claude-sonnet-4.5 to
    claude-sonnet-4.6.
  - Insights sidebar now opts into tool-output byte capping (50KB per MCP tool
    call) and tighter auto-compaction (60% of the model's context ceiling) to
    avoid "prompt is too long" errors on long tool-heavy conversations.
- 0f687d7: fix: remove gradient from onboarding banner
- 78d4d2b: Fix project onboarding banner to support dark mode by using semantic
  background tokens instead of hardcoded white.
- e1f64de: Add a "blank MCP server" CTA on the empty-project MCP page (create empty server, add built-in tools, connect a data source later). Relabel `TriggerLogRow` counts from "N attempts" to "N events".
- 442223d: Warn users before flipping an MCP server to Public when the attached environment has system-provided values that would be shared with every caller.
- dc4b0f3: Add eight Slack platform tools: read channel messages, read thread messages, read user profile, search channels, search messages and files, search users, send message, and schedule message.
- 5c81e5f: Fix plugin toolset picker to show project-scoped toolsets instead of all
  org toolsets. Uses useListToolsets (project-scoped) instead of
  useListToolsetsForOrg.
- c05690d: Show skeleton loading state for toolset picker in plugin detail instead
  of incorrectly displaying "No toolsets available" while loading.
- 8ea73c8: Add info tooltips to every KPI and chart card on the Project Overview
  dashboard, plus an "Explore with AI" wand on each chart that opens the
  Insights sidebar and auto-submits a chart-specific question through the
  thread runtime. The nav-bar AI Insights trigger also gains a brand
  gradient border on hover.
- f0cf087: Trigger infrastructure additions: `App.RegisterDispatcher` for post-construction dispatcher wiring; short-circuit Slack `url_verification` in `AuthenticateWebhook`; drop the `thread_ts`→`ts` fallback so top-level DM/channel messages correlate on the channel alone; populate `Task.EventJSON` and surface `bot_id`/`app_id` on Slack trigger events.
- 8b698a3: Hooks dashboard bar charts now collapse to the top 6 rows with a "show more" link to expand the full dataset.
- Updated dependencies [8c5d6e9]
- Updated dependencies [d0356b5]
- Updated dependencies [d8c6ce1]
- Updated dependencies [1ee9f95]
  - @gram-ai/elements@1.29.0
  - @gram/client@0.34.0

## 0.41.1

### Patch Changes

- e56314e: Captures token and cost metrics for Claude agent sessions
- Updated dependencies [e56314e]
  - @gram/client@0.32.65

## 0.41.0

### Minor Changes

- 63317cc: feat: replace MCPEnableButton with 3-state status dropdown (Disabled/Private/Public)
- 91f7e0d: Improve OAuth configuration for external MCP servers with a new step-by-step wizard flow. Extracts OAuth setup into a dedicated wizard with state machine (useReducer), supports both proxy and external OAuth paradigms, and adds success/failure result steps.
- ea1e23d: Add organisational collections and the capability to publish MCP servers to share within the organisation.
- f749a53: Add plugins feature for distributing MCP server bundles to teams and allowing zip distribution
- 60fe6ee: feat: replace home placeholder with data-driven project dashboard
- ab0c415: Update for Hooks Dashboard. Hooks now has charts for server activity, source volume, user activity, error rates, and usage over time. A new metric cards row surfaces key KPIs at a glance. Includes a toggle to show/hide the raw trace log list alongside the charts.

### Patch Changes

- 7b34ae4: Add click-to-filter on attribute rows in the MCP logs detail sheet. Click any attribute to filter by equals, exclude, contains, or copy its value. Also fixes attribute filters returning too few results due to a hardcoded event_source filter that didn't account for attributes being spread across multiple log entries per trace.
- 1ea6dff: Adds a super-admin interface for enabling RBAC to organisations.
- dce4595: Surface AI Insights as a static button in the top breadcrumb bar across every project page. Pages that need a custom prompt or tool set declare it with `<InsightsConfig />`; everywhere else the global default applies.
- aa3c846: Redesign MCP logs with color-coded severity badges, left-edge status dots, tighter row density, sample-query popovers on the filter and date-range inputs, and React performance fixes (memoized trace rows and stable callbacks)
- 8e4fd98: Adds a better error handler for failed role resolution in the case that the user winds up with a corrupt session.
- 3a3850e: Restore the rich tool-call rendering in the playground. The MCP Apps integration had replaced Elements' default tool UI for every tool call; now the playground delegates to the default `ToolFallback` and only appends the MCP App iframe when the tool has a UI resource binding. Elements now exports `ToolFallback` from its public API so consumers can compose around it.
- be476e6: feat: use pre-aggregated summary endpoint for hooks analytics charts and KPIs
- Updated dependencies [d2bf604]
- Updated dependencies [f749a53]
- Updated dependencies [3a3850e]
- Updated dependencies [be476e6]
  - @gram/client@0.33.0
  - @gram-ai/elements@1.28.0

## 0.40.0

### Minor Changes

- 98d322b: Add support for triggers across Gram.

  This introduces webhook and scheduled triggers end to end, including server APIs, worker execution for trigger dispatch and cron processing, SDK support, and dashboard UI for managing trigger definitions and instances.

### Patch Changes

- 19fb17f: Add ability to soft-delete chat sessions from the dashboard with confirmation dialog, available from both the chat list table and detail panel
- cdf94a3: Redesign deployment logs with color-coded level badges, dot indicators, inline keyboard hints, and React performance fixes
- b20533b: fix: migrate globals.css to Tailwind CSS v4 syntax
- 4590453: Move oauth config to the "authentication" tab of mcp page and provide indications for type of Oauth connection per MCP.
- Updated dependencies [98d322b]
  - @gram/client@0.33.0

## 0.39.0

### Minor Changes

- 61cc193: Add team invite flow with accept page, configurable expiry, and security hardening

### Patch Changes

- 734c03d: Fix playground credential saving failing with "length of slug must be lesser or equal than 40" error. The environment slug format was shortened to stay within the server's 40-character limit.

## 0.38.0

### Minor Changes

- b328938: Add static platform tools to tool discovery and the built-in MCP logs server.

### Patch Changes

- 3a3acd3: Add editable OAuth proxy server configuration.

  Admins can now edit an existing OAuth proxy server's audience, authorization endpoint, token endpoint, scopes, token endpoint auth methods, and environment slug without having to unlink and recreate the configuration. The new `POST /rpc/toolsets.updateOAuthProxyServer` endpoint accepts partial updates with PATCH semantics (omit fields to leave them unchanged; pass an empty array to clear array fields). The dashboard's OAuth proxy details modal now exposes an Edit button that opens the existing OAuth modal in edit mode with the current values pre-filled.

  Slug and provider type remain immutable after creation. Gram-managed OAuth proxy servers stay view-only.

- Updated dependencies [3a3acd3]
- Updated dependencies [b328938]
  - @gram/client@0.33.0

## 0.37.2

### Patch Changes

- 494f76c: Adds support for tracking skills in hooks dashboard
- baa93c7: Store user-provided playground credentials in encrypted server-side environments instead of localStorage. Credentials are scoped per-user per-toolset and resolved server-side when proxying to MCP servers. Also shows the active environment name in the authentication section and adds a starter suggestion prompt.
- Updated dependencies [494f76c]
  - @gram/client@0.32.38

## 0.37.1

### Patch Changes

- fc19ac9: Rename Chat Sessions, Slack, and CLIs dashboard nav tabs to Agent Sessions, Assistants, and Skills
- 3af7f95: fix install instructions for cursor hooks
- d571001: Fix tool request/result JSON clipping in playground by adding `overflow-auto` to the details container
- 4531f8e: Performance tab for MCP page tool selection mode for static and dynamic toolsets.
- 8c488a2: Restore audit logs sidebar link alongside roles & permissions
- 7a685a7: Update playground models to latest OpenRouter offerings — add Claude Sonnet 4.6, GPT-5.4 Mini, o4-mini, o3, Gemini 3.1 Pro, DeepSeek R1/V3.2, Llama 4 Maverick, Grok 4, Qwen3 Coder and remove superseded models
- Updated dependencies [7a685a7]
  - @gram-ai/elements@1.27.6

## 0.37.0

### Minor Changes

- c28788e: Add MCP App support across the playground, local functions runner, and the functions SDK.

  Improve local runner lifecycle handling for proxied tool and resource responses, and only seed MCP App function assets when the functions backend is local.

### Patch Changes

- 0a3af53: Adds support for full session capture from Claude. Complete transcripts of prompts, responses, and tool calls
- ba10ce4: Add Cursor hooks support with authenticated endpoint, plugin, and setup
- Updated dependencies [0a3af53]
  - @gram/client@0.32.20

## 0.36.4

### Patch Changes

- 5d68b58: Replace browser confirm() with Dialog component for MCP server deletion
- bcc775c: adds feature flagged dashboard for assigning roles

## 0.36.3

### Patch Changes

- 3831ca8: Improve initial page load performance by prefetching key queries in parallel with auth, adding preconnect hints, and switching font-display to swap.
- 19fcd09: when searching mcp logs show available attribute keys

## 0.36.2

### Patch Changes

- b0f341b: Fix Pylon chat widget overlapping playground send button by hiding the default launcher and adding toggle support to the Get Support button.
- c54bf04: Clean up defunct observability seed tool logic

## 0.36.1

### Patch Changes

- 2b7754e: Align built-in MCP detail page header and install section with standard MCP detail page styling

## 0.36.0

### Minor Changes

- 7710d31: Introduced a diff viewer that highlights the changes in audit subjects for update events.

  This establishes a baseline UX for understanding the changes happening in orgs/projects. In future iterations, some of the changes will be promoted to natural language bullet points under each audit log message.

  Additionally this change adds a preprocessing step to rename toolset:_ audit events to mcp:_ since "toolsets" are no longer a visible primitive on the dashboard.

### Patch Changes

- ba94c5a: Make deployment interactions non-blocking by passing `nonBlocking: true` to create/evolve API calls. The UI now polls for deployment completion instead of blocking the request, preventing timeouts on long-running deployments. Added error handling for polling failures so the UI shows an error state instead of getting stuck on a permanent spinner.

## 0.35.0

### Minor Changes

- c4d9bdd: Introduced a new "Audit Logs" page to the organization dashboard, allowing Gram users to view a history of actions taken within the organization.

### Patch Changes

- 3d28f83: Fixes bug with server selection in logs page.

## 0.34.3

### Patch Changes

- 68177ef: Upgrade insights copilot to anthropic/claude-sonnet-4.5 and inject current date into system prompt
- 544fac2: Revamp login page with Speakeasy brand styling, distributed platform diagram, and updated copy.

  - Right pane: new copy, Build/Secure/Observe/Distribute badges, off-white background with moving dot pattern, RGB gradient bar, Terms of Service and Privacy Policy links
  - Left pane: distributed AI agents and product agents view, Control Plane and Tools Platform sections, pulse flow animations, hover-activated dot background, docs social link
  - Accessibility: prefers-reduced-motion support for all animations

- cbc16a9: Suppress skeleton flash on logout by skipping the loading shell on unauthenticated routes
- Updated dependencies [658bef4]
  - @gram/client@0.33.0

## 0.34.2

### Patch Changes

- 045f51a: Replace hardcoded org slugs in MCP URLs for the built in MCP logs server

## 0.34.1

### Patch Changes

- 558c158: Show coming soon placeholder on CLIs page
- 41d507c: Fixed `GET /rpc/chat.creditUsage` authentication so org-scoped credit usage works correctly for customers with multiple projects, requiring only session auth and no longer allowing chat-session access.
- Updated dependencies [7ef727b]
  - @gram/client@0.28.5

## 0.34.0

### Minor Changes

- 30036db: Add table view toggle for list pages (MCP, Sources, Catalog) with grid/table switching, animated dot-pattern rows, and localStorage persistence

### Patch Changes

- 17788a8: fix: MCP environments section shows wrong default when none attached
- b0120d4: Prevent double-back-button on detail pages

## 0.33.2

### Patch Changes

- 7aaeb96: Fix playground OAuth discovery to use toolset-level configuration instead of removed tool-definition fields.

  The frontend now detects OAuth requirements from `toolset.oauthProxyServer` and `toolset.externalOauthServer` instead of inspecting individual external MCP tool definitions (whose `requiresOauth` field was removed in a prior PR). The backend `getExternalOAuthConfig()` gains two new resolution paths — OAuth proxy providers with pre-configured client credentials (skipping DCR) and external OAuth server metadata — before falling back to the legacy tool-definition lookup for backward compatibility.

## 0.33.1

### Patch Changes

- 3b26329: Display audience field in OAuth proxy server details view

## 0.33.0

### Minor Changes

- 8c72d8c: Renames attribute_filters to filters in searchLogs, and introduces "in" operator.

### Patch Changes

- 110f5b1: Replace Claude Desktop mcpb download with Connections instructions on MCP install page
- d8133af: Suite of hooks improvements
- 5c7aa32: Rename MCP environment tab labels for clarity. `Project` tab renamed to `default` to match environment name.
- 76b411d: Update hooks UI to better accomodate many servers/users
- 686fee5: Add gpt-5.4 support in playground.
- Updated dependencies [d8133af]
- Updated dependencies [6108c5a]
- Updated dependencies [686fee5]
- Updated dependencies [8c72d8c]
  - @gram/client@0.28.0
  - @gram-ai/elements@1.27.5

## 0.32.1

### Patch Changes

- 1765931: Removes the logs enabled flag in the telemetry API responses.
- 1500853: Surface correct http status attribute references in MCP logs search
- e616da7: Add admin-only cache purging functionality
- Updated dependencies [1765931]
- Updated dependencies [e616da7]
  - @gram/client@0.27.20

## 0.32.0

### Minor Changes

- 63d10d0: ## Changeset

  External MCP servers now use the same OAuth configuration pathway as all other toolsets — no more special-cased token resolution.

  The "Configure OAuth" button is now enabled for external MCP servers that require OAuth. When discovered OAuth metadata is available, the configuration form can be auto-populated with a single click.

### Patch Changes

- 0c90e1e: Add hooks dashboard page
- Updated dependencies [0c90e1e]
  - @gram/client@0.27.24

## 0.31.0

### Minor Changes

- be6dcae: Upgrade zod to v4 across the monorepo. Bump @modelcontextprotocol/sdk
- f066870: Adds ability to telemetry logs page to filter by dynamic attributes.

### Patch Changes

- 907ea0b: Move server instructions to dedicated section with LLM generation with best practices for mcp server instructions based on [mcp release](https://blog.modelcontextprotocol.io/posts/2025-11-03-using-server-instructions/)
- 1821e46: Adds an initial pass "POC" implementation of Gram hooks for tool capture
- fb7439b: Improve settings page with tabs routing and logging API
- 998102f: Update telemetry search logs API response to sent unix nano timestamps as strings instead of int.
- Updated dependencies [ee711ab]
- Updated dependencies [1821e46]
- Updated dependencies [be6dcae]
- Updated dependencies [fb7439b]
- Updated dependencies [998102f]
  - @gram-ai/elements@1.27.4
  - @gram/client@0.28.0

## 0.30.0

### Minor Changes

- 125d6c9: adds the ability to install slack apps through the Gram UI

### Patch Changes

- 823e7ab: feat(cli): add `gram redeploy` command to clone and redeploy existing deployments

  fix(dashboard): show redeploy button on every deployment detail page and add visible Deployments navigation to sources page

- f293092: fix: tool call logs count shown but empty state

## 0.29.4

### Patch Changes

- Updated dependencies [f364cc0]
- Updated dependencies [e2c00cb]
  - @gram/client@0.28.0

## 0.29.3

### Patch Changes

- 3cae542: Improve logs page timestamp display (no wrapping, remove comma, hide duplicate child timestamps)
  Fix tree line alignment with parent chevron in expanded log rows
  Fix loading state layout shift in expanded logs
  Filter out chat completion logs (urn:uuid:) from tool calls list
  Fix breadcrumb scrolling issue on insights page
  Add click-outside-to-close for AI Insights sidebar
  Remove Beta labels from AI Insights
- Updated dependencies [3cae542]
  - @gram/client@0.28.1

## 0.29.2

### Patch Changes

- 833263c: Prevent source detail page crash when logs are not enabled. The telemetry query now uses useLogsEnabledErrorCheck and throwOnError: false to gracefully degrade without metrics instead of crashing the entire page.

## 0.29.1

### Patch Changes

- 6a585c5: Expose customer's mcp logs as built-in logs mcp server that comes pre deployed for a project. This enables customers to interact with their logs through their favorite LLM client just as they would with
  any MCP server created on the platform

## 0.29.0

### Minor Changes

- 0f4f5dd: Adds an opt-in toggle for recording tool call inputs/outputs in logs

### Patch Changes

- 2c8987d: Wire up add another button in environment variables sheet
- c4baf37: Redesign source detail page with two-panel deployments and invocation activity to give users a high level overview of a sources's utilisation in any MCP servers.
- Updated dependencies [0f4f5dd]
  - @gram/client@0.28.0

## 0.28.5

### Patch Changes

- Updated dependencies [7063e97]
  - @gram-ai/elements@1.27.3

## 0.28.4

### Patch Changes

- 987ce35: Reorder insights dashboard to show tool metrics first
- Updated dependencies [62c6784]
- Updated dependencies [c26afea]
  - @gram-ai/elements@1.27.2

## 0.28.3

### Patch Changes

- bb8f3d2: Add CLI commands tab to OpenAPI version update modal
- Updated dependencies [e5500f7]
  - @gram-ai/elements@1.27.1

## 0.28.2

### Patch Changes

- Updated dependencies [3d0ce56]
  - @gram-ai/elements@1.27.0

## 0.28.1

### Patch Changes

- 78f81f6: Bring back resources and prompts tabs to MCP details page
- d9506c5: Show tool annotation badges in tool list sidebar
- e87ada8:

## 0.28.0

### Minor Changes

- 514fce6: Improve observability chat logs with server-side sorting (sort_by/sort_order params), sticky pagination with page count, N/A score indicator with tooltip for unscored sessions, Shiki syntax highlighting for code blocks, character-based truncation with "Show more" button, System Prompt tab in chat detail panel, and Tool Result labeling for tool messages.
- 9df7d84: Add observability features including telemetry logs, traces, chat logs with AI-powered resolution analysis, and an overview dashboard with time-series metrics.
- ab5142f: fix UI bug where the openapi spec provided by URL upload is not fetched, leading to a blank preview.

### Patch Changes

- 292eab4: Add system prompt instruction to treat 4xx HTTP responses as errors in AI observability analysis.
- Updated dependencies [514fce6]
  - @gram/client@0.27.0

## 0.27.9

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

- Updated dependencies [f635e22]
  - @gram/client@0.27.4
  - @gram-ai/elements@1.26.1

## 0.27.8

### Patch Changes

- 6d195c5: Show date in deployment log line timestamps on the deployments page
- Updated dependencies [b2347fc]
- Updated dependencies [a34d18a]
  - @gram/client@0.27.3

## 0.27.7

### Patch Changes

- Updated dependencies [9cb2f0e]
  - @gram-ai/elements@1.26.0

## 0.27.6

### Patch Changes

- Updated dependencies [e08b45e]
  - @gram/client@0.27.1
  - @gram-ai/elements@1.25.2

## 0.27.5

### Patch Changes

- a7422f8: feat: add OAuth support for external MCP servers in the Playground
- a753172: feat: customize documentation button text on MCP install page
- 7505433: fix: allow creating MCP server when project has sources but no toolsets
- 1f74200: Fixes issue with loading of metrics when logs are disabled.
- Updated dependencies [a7422f8]
- Updated dependencies [a753172]
- Updated dependencies [6e29702]
- Updated dependencies [1f74200]
  - @gram/client@0.26.18

## 0.27.4

### Patch Changes

- a7cb2d9: reinstate deployments access in Sources page UI and make relevant deployment accessible from a source card
- Updated dependencies [63bb328]
  - @gram-ai/elements@1.25.1

## 0.27.3

### Patch Changes

- 85d64ad: Add support links to user dropdown menu (Get Support, Chat with Team, Bug or Feature Request)
- Updated dependencies [feea712]
- Updated dependencies [c9b74af]
  - @gram-ai/elements@1.25.0
  - @gram/client@0.26.13

## 0.27.2

### Patch Changes

- Updated dependencies [46004f8]
  - @gram-ai/elements@1.24.2

## 0.27.1

### Patch Changes

- Updated dependencies [ca387c6]
- Updated dependencies [6793e29]
  - @gram-ai/elements@1.24.1

## 0.27.0

### Minor Changes

- 0a550bc: Adds experimental metrics insights to dashboard.
- 567289d: Major UX overhaul with redesigned MCP cards, pattern-based illustrations, and improved environment variable management
- b85bfd5: Last accessed date is now available for Gram API keys and can be viewed via the
  API and dashboard settings page.

### Patch Changes

- 75eff56: Restored the organization override feature for admin users and ensures that both organization and project IDs are also displayed.
- 6a35424: Various UX improvements to the new dashboard
- 73304b3: UX improvements for Sources and MCP pages: tabbed interfaces, function tools table with runtime column, dynamic tab validation, softer delete warning styling
- 90ad1ba: Add support for install page redirect URLs
- Updated dependencies [659d955]
- Updated dependencies [c17b9f7]
- Updated dependencies [08e4fb5]
- Updated dependencies [438e1a7]
- Updated dependencies [2d520cb]
- Updated dependencies [afb9fbb]
- Updated dependencies [51b9f17]
- Updated dependencies [90ad1ba]
  - @gram/client@0.26.9
  - @gram-ai/elements@1.24.0

## 0.26.19

### Patch Changes

- e1f46b5: feat: add page titles to tab
- Updated dependencies [6744e5d]
  - @gram-ai/elements@1.23.0

## 0.26.18

### Patch Changes

- Updated dependencies [258b503]
  - @gram-ai/elements@1.22.5

## 0.26.17

### Patch Changes

- 156bc66: Fix logs page on dashboard and correct display issues in Elements library
- f8a3eae: Show all envirnoment variables for basic auth in mcp details and install page
- Updated dependencies [a57b307]
- Updated dependencies [156bc66]
- Updated dependencies [834a770]
  - @gram-ai/elements@1.22.4
  - @gram/client@0.27.0

## 0.26.16

### Patch Changes

- 484bbe0: Enable renaming of MCP authorization headers and with user friendly display names. These names are used as the default names of environment variables on the user facing MCP config.
- Updated dependencies [484bbe0]
  - @gram/client@0.25.16

## 0.26.15

### Patch Changes

- Updated dependencies [d733319]
  - @gram-ai/elements@1.22.3

## 0.26.14

### Patch Changes

- 9073203: Fix elements onboarding in dashboard which was broken by shadow DOM changes
- d6ae47c: Always connect to servers in playground through gram domain in order to avoid
  conflicting with CSP connect-src
- Updated dependencies [9073203]
  - @gram-ai/elements@1.22.2

## 0.26.13

### Patch Changes

- ff3ff3e: Restore chat history in the playground using Gram Elements

## 0.26.12

### Patch Changes

- 5c6f78a: Embed Elements chat in logs page
- Updated dependencies [5c6f78a]
  - @gram-ai/elements@1.22.1

## 0.26.11

### Patch Changes

- Updated dependencies [adac3f8]
  - @gram-ai/elements@1.22.0

## 0.26.10

### Patch Changes

- a0b7e13: feat: Use Gram Elements for the Playground UI
- Updated dependencies [a0b7e13]
- Updated dependencies [43500b3]
  - @gram-ai/elements@1.21.3

## 0.26.9

### Patch Changes

- Updated dependencies [0472997]
  - @gram-ai/elements@1.21.2

## 0.26.8

### Patch Changes

- Updated dependencies [ed50d35]
  - @gram-ai/elements@1.21.1

## 0.26.7

### Patch Changes

- 848e623: Fixed a couple of issues in the dashboard that were causing production errors: 1. Setup the monaco editor environment to properly load web workers for different languages 2. Add missing `Dialog.Title` elements in dialog headers to ensure accessibility compliance.
- Updated dependencies [03f7cbe]
- Updated dependencies [5d14e1a]
- Updated dependencies [0fd8d39]
- Updated dependencies [8b20bcf]
- Updated dependencies [3be7ac7]
  - @gram-ai/elements@1.21.0
  - @gram/client@0.25.12

## 0.26.6

### Patch Changes

- Updated dependencies [adc02ce]
  - @gram-ai/elements@1.20.2

## 0.26.5

### Patch Changes

- Updated dependencies [7506a42]
- Updated dependencies [b3ac308]
  - @gram-ai/elements@1.20.1

## 0.26.4

### Patch Changes

- 45dd841: Updated the dashboard and vite config so that monaco editor and various three.js dependencies are not included in the main app bundle. This was causing extreme bloat of that bundle which ultimately slows down loading times of the web app.
- bd81e47: Adds MCP server selection into elements configurator
- Updated dependencies [950419c]
- Updated dependencies [45eb983]
  - @gram-ai/elements@1.20.0

## 0.26.3

### Patch Changes

- 12e825c: Add hide/show toggle for environment variable inputs

## 0.26.2

### Patch Changes

- 81be736: Updates dashboard to only use telemetry API
- Updated dependencies [f2fa135]
  - @gram-ai/elements@1.19.1

## 0.26.1

### Patch Changes

- Updated dependencies [856576b]
- Updated dependencies [a1231be]
- Updated dependencies [748c52e]
  - @gram-ai/elements@1.19.0

## 0.26.0

### Minor Changes

- eefebf6: Add updated elements onboarding

### Patch Changes

- Updated dependencies [f744f2b]
  - @gram-ai/elements@1.18.8

## 0.25.2

### Patch Changes

- f0dad26: Adds support for UNSAFE_apiKey in Elements. This will be used during onboarding to allow users to quickly trial elements without needing to set up the sessions endpoint in their backend

## 0.25.1

### Patch Changes

- 8ad0455: Ensure delete source dialog closes after completion
- 0583dc0: Improves logs side panel to make it wider and more human-readable
- Updated dependencies [d972d1b]
- Updated dependencies [3a82c2e]
  - @gram/client@0.25.8

## 0.25.0

### Minor Changes

- 01932db: Removes legacy logs page, replaced with a new page for improved user experience

### Patch Changes

- c8c45b5: add a source detail page for imported mcp servers

## 0.24.0

### Minor Changes

- 0341739: Add a new telemetry page to view logs grouped by tool calls

### Patch Changes

- b73b92d: Added empty state component for catalog search results

## 0.23.1

### Patch Changes

- Updated dependencies [7e5e7c8]
  - @gram/client@0.24.2

## 0.23.0

### Minor Changes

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

- 6e84b55: Allow external mcp sources to be renamed in the Gram UI
- Updated dependencies [811989e]
- Updated dependencies [76beb93]
- Updated dependencies [8c865e1]
  - @gram/client@0.24.0

## 0.22.3

### Patch Changes

- ba502dc: fix playground tools list now updates immediately when adding/removing tools from a toolset
- abbb9a3: Don't brick page when certain dialogs are closed. Also improves the mcp config dialog to not overflow the entire screen

## 0.22.2

### Patch Changes

- 45bea6e: Pin to older mcp-remote@0.1.25 to avoid classic claude desktop issue with selecting the oldest node version on the machine. Versions pre v20 such as commonly available v18 make it not possible for people to load an mcp

## 0.22.1

### Patch Changes

- a5d6df2: fix playground tool parameters not rendering on initial load and add horizontal scroll to responses
- 013d15d: Restore chat history loading in playground after v5 AI SDK upgrade
- 2667ecf: Fixed radix warning about Dialog.Content not having a Dialog.Title child.
- 90a3b7b: Allow instances.get to return mcp server representations of a toolset. Remove unneeded environment for instances get
- c8a0376: - fix SSE streaming response truncation due to chunk boundary misalignment
  - `addToolResult()` was called following tool execution, the AI SDK v5 wasn't automatically triggering a follow-up LLM request with the tool results. This is a known limitation with custom transports (vercel/ai#9178).
- 1a63676: Replace Shiki with Monaco Editor for viewing large inline specs
- e9988d8: Ensure stable QueryClient is used for lifetime of web app especially during
  development mode hot reloads.

## 0.22.0

### Minor Changes

- 1c836a2: Proxy remote file uploads through gram server
- c213781: Upgrade to AI SDK 5 and improve playground functionality
  - Upgraded to AI SDK 5 with new chat transport and message handling
  - Fixed keyboard shortcuts in playground chat input - Enter now properly submits messages (Shift+Enter for newlines)
  - Fixed TextArea component to properly accept and forward event handlers (onKeyDown, onCompositionStart, onCompositionEnd, onPaste)
  - Fixed AI SDK 5 compatibility by changing maxTokens to maxOutputTokens in CustomChatTransport
  - Fixed Button variant types in EditToolDialog (destructive-secondary, secondary)
  - Fixed Input component onChange handler to use value parameter directly
  - Fixed type mismatches between ToolsetEntry and Toolset in Playground component
  - Added missing Tool type import

### Patch Changes

- Updated dependencies [1c836a2]
  - @gram/client@0.22.0

## 0.21.1

### Patch Changes

- 59f21eb: fix: AddSourceDialog continue button not closing dialog when clicked
- 5f6d646: Allow uploading OpenAPI specs via remote url
- Updated dependencies [949787b]
  - @gram/client@0.21.6

## 0.21.0

### Minor Changes

- a041994: Introduces a new page for each source added to a users project. Source page provides details on the source, which toolsets its used and the abilty to attach an environment to a source.

### Patch Changes

- 4228c3e: Implements passthrough oauth support for function tools via oauthTarget indicator. Also simplifies the oauth proxy redirect for more recent usecases
- Updated dependencies [4228c3e]
  - @gram/client@0.21.2

## 0.20.1

### Patch Changes

- bc147e0: Updated dependencies to address dependabot security alerts
- c2ea282: admin view for creating oauth proxies
- Updated dependencies [c2ea282]
  - @gram/client@0.20.1

## 0.20.0

### Minor Changes

- 6716410: Add the ability to attach gram environments at the toolset level for easier configuration set up

### Patch Changes

- 6716410: restructure MCP authentication form to hide attach environments in advanced section
- e34b505: updating of openrouter key limits for chat based usage
- Updated dependencies [6716410]
  - @gram/client@0.19.0

## 0.19.5

### Patch Changes

- 6b04cc2: Updates playground chat models to a more modern list. Add Claude 4.5 Opus and ChatGPT 5.1

## 0.19.4

### Patch Changes

- 5396fd8: Update login page animation with interactive Gram function demo
  - Redesigned the login page animation from a sequential upload/generate flow to an interactive two-window demo
  - Replaced the generic Pet Store OpenAPI example with a real Gram function showcasing Supabase integration and UK property data querying
  - Added draggable, focusable windows to create a more engaging and realistic demonstration
  - Implemented progressive tool generation animation with reset functionality

## 0.19.3

### Patch Changes

- 8a92350: Fixes automatic closing behavior for Source Dialogs

## 0.19.2

### Patch Changes

- 44d4dca: Update dashboard to fix a few ui issues
- 0d4c7c8: Fix shiki theme in dark mode
- 3210d73: Add annoucement modal for Gram Functions
- 8bf8710: Introduces v2 of Dynamic Toolsets, combining learnings from Progressive and Semantic searches into one unified feature. Extremely token efficient, especially for medium and large toolsets.

## 0.19.1

### Patch Changes

- Updated dependencies [cf3e81b]
  - @gram/client@0.18.1

## 0.19.0

### Minor Changes

- c249bb0: Adds the ability to attach an environment to a source such that all tool calls originating from that source will have those environment variables apply

## 0.18.7

### Patch Changes

- 3552ff0: modifies gram auth so it respects current project context on the initial auth and sets that as defaultProjectSlug
- d9f4980: Fix onboarding steps to use `npm run` prefix

## 0.18.6

### Patch Changes

- 900d4cc: Adds the option to select/deselect all during tool management, for example when adding tools to a toolset
- 4b5a511: fix: logs page dialog content warning

## 0.18.5

### Patch Changes

- faef164: opens up logs to free tier
- 29aee79: fixes potentially duplicate env vars from functions in the UX and MCP config

## 0.18.4

### Patch Changes

- 10140df: Makes tool type filterable on more than just http tools (functions, custom)
- 77446ee: fully connects server url tracking feature in opt in tool call logs
- Updated dependencies [77446ee]
  - @gram/client@0.17.3

## 0.18.3

### Patch Changes

- ff7615f: Fixed a bug where the download link for function assets was incorrect on the Deployment page's Assets tab.
- bb37fed: creates the concept of user controllable product features, opens up logs to self-service enable/disable control
- Updated dependencies [bb37fed]
  - @gram/client@0.17.2

## 0.18.2

### Patch Changes

- 403a2c8: Fixes delete asset confirmation modal visual discrepancy and css fixes

## 0.18.1

### Patch Changes

- 9dd1b7a: Unify code block components

## 0.18.0

### Minor Changes

- 613f10e: Upgrade @speakeasy-api/moonshine to integrate bundle size reduction changes

## 0.17.8

### Patch Changes

- 192d6cb: temporarily clarify node version for functions
- 145295a: Changes default install method for Cursor MCPs to HTTP streaming
- 9963bbd: fix: multiple react versions in dev causes rules of hooks error

## 0.17.7

### Patch Changes

- f79fd52: Open dashboard from gram-build, better completing the flow starting from pnpm create

## 0.17.6

### Patch Changes

- 2db3a23: Add filtering support to the tool call logs table
- Updated dependencies [2db3a23]
  - @gram/client@0.16.7

## 0.17.5

### Patch Changes

- 8df9e59: Polish onboarding wizard with improved animations and code quality. Fixed memory leaks in WebGL particle effects, improved window trail particle density during fast movement, added scrollable content with blur gradients, and removed dead code.

## 0.17.4

### Patch Changes

- bab05ce: Adds support to the Playground for any tool type, notably enabling function tools to be used there
- Updated dependencies [7afda6e]
  - @gram/client@0.16.3

## 0.17.3

### Patch Changes

- 69e766a: Adds a page for viewing tool call logs from ClickHouse with a searchable table interface displaying tool call history and infinite scroll pagination with cursor-based navigation for efficient data loading.

## 0.17.2

### Patch Changes

- 4ae6852: Adds an icon to the mcpb installation method that will render in Claude Desktop alongside your tool calls
- Updated dependencies [5038166]
  - @gram/client@0.15.3

## 0.17.1

### Patch Changes

- 3c00725: Set of improvements for functions onboarding UX, including better support for mixed OpenAPI / Functions projects
- Updated dependencies [3c00725]
  - @gram/client@0.14.17

## 0.17.0

### Minor Changes

- aaad92f: Show Gram Functions on deployment pages

### Patch Changes

- 0b51c20: Add WebGL ASCII shader effects to onboarding wizard with interactive star particles
- d6f5579: Adds a basic toolset UX for managing resources in the system adding/subtracting them per toolset
- 321699e: Function-based tools can now be used in Custom Tools
- 2fb24e6: Adds UI hints for custom tools, indicating which "subtools" are missing (if any), or just surfacing the list of subtools otherwise. Begins tracking the required subtools more powerfully in order to support Gram Functions.
- Updated dependencies [d6f5579]
- Updated dependencies [2fb24e6]
  - @gram/client@0.14.16

## 0.16.0

### Minor Changes

- 7cd9b62: Rename packages in changelogs, git tags and github releases

### Patch Changes

- b6b4ed0: Better custom domain model ordering

## 0.15.1

### Patch Changes

- Updated dependencies [f3cea34]
  - @gram/client@0.14.14

## 0.15.0

### Minor Changes

- f3ffd00: Preserve redirect URLs during log-in for unauthenticated browsers.

### Patch Changes

- 73a7ffc: chore: Make tools dialog is wider, tool name prefixes are muted for easier legibility and mo tools found in search message has been improved for clarity

## 0.14.2

### Patch Changes

- 660c110: Support variations on any tool type. Allows the names of Custom Tools to now be edited along with all fields of Functions.
- Updated dependencies [660c110]
  - @gram/client@0.14.11

## 0.14.1

### Patch Changes

- b53cefb: Ensure all pages have proper bottom padding
- 64b8fc7: feat: Claude 4.5 Haiku available in playground model switcher

## 0.14.0

### Minor Changes

- 9df917a: Adds the ability for users of private servers to load the install page for easy user install of MCPs.

### Patch Changes

- f7a157d: Fix to set srcToolUrn when updating variations
- 9df917a: fix: update to use mcpb instead of dxt nomenclature for MCP installation pages

## 0.13.0

### Minor Changes

- 3cb955a: Dashboard support for the CLI authentication flow.

### Patch Changes

- 8148897: makes gram functions environments variables now account for in the MCP and gram environments UX
- 0f75503: adds a very basic few for displaying gram functions sources

## 0.12.0

### Minor Changes

- e956b16: feat: temperature slider in the playground
- fbdc9bd: feat: add @ symbol tool tagging syntax to playground
- 0e83d56: add new mcp configuration section for setting up install pages

### Patch Changes

- 90daf89: fix: prevent asset names from being cut off in deployments overview
- f312721: fix: only capture cmd-f in logs when logs section is focused
- Updated dependencies [8972d1d]
  - @gram/client@0.14.7

## 0.11.0

### Minor Changes

- 87136d0: Rename deployment fields for asset/tool count to prefix with openapiv3 and make room for new tool types/sources.

### Patch Changes

- 33cdfa7: Repairs errant release of install page by actually including assets
- 5a2214e: add GPT-5 to playground
- 0397ead: Enable cross-origin access to static assets

## 0.10.0

### Minor Changes

- 25b5d18: Migrate buttons from shadcn to design system component

## 0.9.3

### Patch Changes

- a1b3aaa: Revert to zod v3

## 0.9.2

### Patch Changes

- 72978ba: Standardize home page width
- acf6726: Expose the kind of prompt templates, and do not count higher order tools as prompts in the dashboard.

## 0.9.1

### Patch Changes

- d5e7b22: Avoid nil dereference in tool name callbacks used in ChatWindow

## 0.9.0

### Minor Changes

- d4dbddd: Manage versioning and changelog with [changesets](https://github.com/changesets/changesets)
