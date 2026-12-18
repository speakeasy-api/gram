# A Guide to RBAC

## Context

Speakeasy's role-based access control (RBAC) system answers one question:

> Is this principal allowed to perform this action on this resource?

Authorization is intentionally explicit. Handlers name the permission they need, the resource they are operating on, and any extra dimensions that narrow the operation. The RBAC engine compares that check against the grants loaded for the current request.

RBAC touches almost every part of the product, so the goal of this guide is to make the model predictable. It should help you choose scopes, understand grants, add enforcement to handlers, and reason about allow and deny cases without needing to rediscover the implementation every time.

The most important design choice is that scopes are defined in code and grants are data. Code defines the vocabulary of things Speakeasy can authorize. The database only records which principals have which scopes, and where those scopes apply.

## Domain Concepts

### Principal

A principal is the subject receiving access. Today, Speakeasy represents principals as URNs in the form:

```text
type:id
```

Examples:

```text
user:user_01abc
role:global:00000000-0000-0000-0000-000000000001
role:global:00000000-0000-0000-0000-000000000002
role:organization:00000000-0000-0000-0000-000000000003
agent:00000000-0000-0000-0000-000000000004
```

Role principals use `role:<kind>:<role-uuid>`, where `kind` is `global` or `organization`. Role slugs such as `admin` remain display and lookup metadata; they are not principal identifiers.

Agent Identity is in beta and is available under **Identity → Agents** in the dashboard. Existing rollout gates and authorization requirements still apply.

The current RBAC implementation supports `user`, `role`, `agent`, and `api_key` principals. An `api_key:<api_keys.id>` principal is a legacy API key holding its own server and auth client policy; it is written only through `keys.create` and is not grantable anywhere else (see "API key policies and the mandatory check").

Agent principals are grantable in two places in the RBAC administration surfaces: on a role, through the role editor, and on a single MCP server, through that server's access list. An agent's own direct grants are managed separately, through the agent policy API (`agents.createPolicyGrant` and friends), which is also what agent key issuance delegates from. Role membership for agents lives in `agent_role_assignments` rather than `organization_role_assignments`, because agents have no WorkOS identity and their membership is never reconciled outward.

Initial direct policy grants in `agents.create`, and later writes through `agents.createPolicyGrant` and `agents.updatePolicyGrant`, must fit within both the configuring person's and current owner's effective permissions. Ownership or `agent:write` permits configuration, not delegation of resource access the caller or owner lacks. Each write checks live tenant-bound grants, including implied scopes, selector dimensions, wildcards, exclusions, and direct-grant precedence. A broad allow is rejected when it overlaps a resource or tool block that remains effective after applying direct-grant precedence; choose a narrower allow instead. A direct concrete grant can override an inherited block, but not the user's own block. Existing policies are not rewritten, and credential issuance retains its independent containment checks.

`agents.checkPolicyGrants` answers whether grants would pass that rule without writing them: for a named agent (checked against the caller and its owner, with the authorization a policy write needs), or for an agent the caller is about to create for `owner_user_id` (the caller by default, with the authorization `agents.create` needs). Each answer reports only `allowed` and, when refused, whether the caller's or the owner's permissions are short, never which resource. The dashboard asks it before offering "All servers", and each server the agent does not reach yet, when an agent is created or its servers are edited. "All servers" writes `mcp:connect` on every server in the agent's project, or across the organization for an organization-wide agent. An effective block on one of those servers, or a grant on named servers only, keeps that grant from fitting. The writes still check every grant.

Policy-write denials use the existing forbidden error envelope. The message distinguishes `your permissions` from `the owner's permissions` only after authorizing management of the selected agent. It suggests narrowing the requested scope or asking an administrator to review access, without returning resource names, IDs, grants, or hidden settings. Clients should display the message rather than treat its wording as a machine-readable code. Inactive owners and unauthorized or cross-tenant targets receive the ordinary forbidden response. Rejected writes roll back policy, agent-creation, audit, and webhook state together. Policy deletion remains available to authorized managers even when the policy no longer fits the human permission boundaries.

Direct policy management remains a human-session-only workflow. Platform MCP intentionally does not expose these policy mutations or credential issuance; this containment change does not broaden its audiences or the separate Assistant identity-upgrade workflow.

Agent connection health is currently an authorized dashboard diagnostic on `agents.get` and `agents.list`. Platform MCP has no agent-management read tool to extend. Those endpoints deliberately require an ordinary validated human session and reject OAuth-client, acting-surface, API-key, and assistant contexts; a Platform MCP wrapper cannot safely reuse them by manufacturing dashboard authentication. This change therefore omits a new diagnostic tool pending a separately designed read-only authorization entry point and audience contract. `TestRequireHumanRejectsAlternateAndUntrustedCallers` proves the caller boundary, and `TestAgentConnectionHealth` covers the dashboard diagnostic. This exclusion applies to inspection as well as attachment; human-only connection assignment alone is not the rationale for omitting a read tool.

An agent's grants — its own and the ones it inherits from its roles — are filtered against the agent runtime scope registry (`server/internal/agents/runtimepolicy/scopes.go`) every time they are loaded. Scopes outside that allowlist are dropped rather than honoured, so a role cannot hand an agent a scope it could not have been granted directly. `access.listScopes` reports this per scope as `agent_eligible` so the role editor can mark the difference instead of leaving it invisible. The same rule is why the `*:blocked_*` scopes cannot be written against an agent: nothing would enforce them.

Widening an agent through a role does not raise its ceiling. A request authenticated as an agent still evaluates the intersection of its credential's delegated policy, its agent policy (now including role grants), and its owner's grants.

Workload sessions use the same three independent boundaries: the session's immutable approved policy, the assigned agent's current policy, and the current owner's effective permissions. Admission reads the assignment, agent, owner membership, and policies in one database snapshot on every request. It does not cache owner permissions between requests. Owner permissions include role and `user:all` grants, exclusions, and direct-grant precedence; they do not become grants held by the workload itself.

This restricts existing workload sessions without changing workload authentication. Removing an owner's permission prevents the next operation from using it. Restoring permission can restore access only within the original session ceiling and the current agent policy. Transfers immediately use the new owner's permissions, not the former owner's. A missing or inactive owner, an unresolved assignment, or an unusable agent fails admission with the ordinary unauthorized response. An eligible owner who lacks a required permission produces a forbidden operation instead.

Configured Assistant triggers that use workload identity follow this boundary too, including autonomous turns without a human authorizer. Assistants without configured agent identity retain their existing owner-scoped authentication. No credential format, issuer setup, or stored policy migration is required. Administrators should review the current owner's access if an existing workload can authenticate but can no longer reach a resource.

MCP session withdrawal rules still apply. A session limited to one MCP server is withdrawn when it loses access to that server; restoring permission then requires a new session. An issuer-wide session can remain usable at other servers its three policies still permit.

Platform MCP needs no new tool for this enforcement change: the target is a runtime operation, and the actor is the authenticated workload or agent. The existing Assistant identity-upgrade tool still reports configuration state, not execution permission; its `ACTIVE` qualification remains accurate. Runtime authorization and configured-trigger regression tests verify the boundary. No new dashboard data requires demo seed changes.

A request's effective grants are normally loaded from both:

- the authenticated user principal, such as `user:user_01abc`
- the user's canonical role principal, such as `role:global:<role-uuid>` or `role:organization:<role-uuid>`

This lets us give most access through roles while still allowing direct user grants when needed. A direct grant naming a concrete resource also outranks a block the user inherits from a role or `user:all`; see [Principal Precedence](#principal-precedence).

An agent-authenticated request loads the same way but from the agent's own set: the agent principal, such as `agent:<agent-uuid>`, plus the role principals recorded for it in `agent_role_assignments`. It never loads `user:all`, its owner's user principal, or its owner's roles into that set — those are evaluated as a separate policy the request is also bounded by.

### Scope

A scope is a named permission that describes the capability a caller needs. Scopes are the product-facing vocabulary of authorization, so they should be tied to domains that users and admins already understand.

Examples:

```text
org:read
org:admin
project:read
project:write
assistant:read
assistant:write
mcp:read
mcp:write
mcp:connect
```

Think of a scope as:

```text
<domain>:<action>
```

The domain is the kind of thing being protected. The action is what the caller can do to it. For example, `project:read` means the caller can view a project, while `project:write` means the caller can mutate a project or project-owned resource. `mcp:connect` is intentionally separate from `mcp:read` and `mcp:write` because runtime use of an MCP server is a different customer-facing capability from managing or inspecting the server.

Scopes are code, not database rows. The current vocabulary lives in `server/internal/authz/scopes.go`:

```go
const (
	ScopeRoot               Scope = "root"
	ScopeOrgRead            Scope = "org:read"
	ScopeOrgAdmin           Scope = "org:admin"
	ScopeProjectRead        Scope = "project:read"
	ScopeProjectWrite       Scope = "project:write"
	ScopeAssistantRead      Scope = "assistant:read"
	ScopeAssistantWrite     Scope = "assistant:write"
	ScopeMCPRead            Scope = "mcp:read"
	ScopeMCPWrite           Scope = "mcp:write"
	ScopeMCPConnect         Scope = "mcp:connect"
	ScopeEnvironmentRead    Scope = "environment:read"
	ScopeEnvironmentWrite   Scope = "environment:write"
	ScopeSkillRead          Scope = "skill:read"
	ScopeSkillWrite         Scope = "skill:write"
	ScopePluginWrite        Scope = "plugin:write"
	ScopeRiskPolicyEvaluate Scope = "risk_policy:evaluate"
	ScopeRiskPolicyBypass   Scope = "risk_policy:bypass"
	ScopeRiskPolicyBlock    Scope = "risk_policy:block"
	ScopeChatRead           Scope = "chat:read"
	ScopeChatWrite          Scope = "chat:write"
	ScopeLogRead            Scope = "log:read"
	ScopeMemoryRead         Scope = "memory:read"
	ScopeMemoryWrite        Scope = "memory:write"
)
```

Most Observe dashboard pages (Costs and MCP & Tools Insights) are gated on **`org:admin`** at the page level (no dedicated scope). Agent Sessions requires **`project:read`**, with server-side visibility limited to the caller and the agents they currently own unless they hold `chat:read`. Tool Logs follows the same rule: every member opens it on **`project:read`** and sees their own and their agents' activity, and **`log:read`** widens it to the whole project (see below and [Inspecting your agents' activity](#inspecting-your-agents-activity)). The Identities roster that replaces Employee Enrollment requires **`project:read`**; identity details separately require **`org:read`** because identity resolution includes organization directory data. The per-employee Shadow AI request requires **`project:read`** on the active project and one employee email, so lower-privilege callers cannot broaden it into an organization-wide inventory. The Observe nav group stays visible to project members; opening an admin-only page as a non-admin renders the page-level "Access restricted" notice.

`log:read` protects a project's individual tool calls and raw log records: `telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.listToolUsageTraces`, and `telemetry.listHooksTraces`, which back the Tool Logs page and a session's Tool calls view. Those rows carry every member's tool arguments, results (when the organization records tool input and output), prompt text, and hook payloads, so `log:read` is not a default for any system role, not even `admin`, and neither `project:*` nor `org:admin` implies it. Grant it per project through a custom role. Without it, a member's calls to those four endpoints are narrowed to their own scope: their own sessions and the sessions of agents they own (see [Inspecting your agents' activity](#inspecting-your-agents-activity)). Aggregate telemetry (Insights, project overview, MCP server activity) stays on `project:read`. Content read scopes (`log:read` and `chat:read`) resolved through `authz.Engine.ResolveReadScope` require active RBAC enforcement and reject support or impersonated sessions outside the demo organization; callers without enforced RBAC receive 403 Forbidden. The four Tool Logs endpoints and `telemetry.searchChats` accept dashboard sessions only, not API keys. MCP connection activity (below) is the one exception: support and impersonated sessions read it with people hidden.

MCP connection activity (every member's MCP connection attempts and suspected connection problems: who tried to connect to which server, from which app and network, and how each attempt ended) is read through `authz.Engine.ResolveConnectionReadScope`. A member sees everyone's attempts with **`mcp:write`** on every MCP server of the project (`authz.ConnectionActivityRead`) or with `log:read` on the project, so organization admins see it through the built-in Admin role. A read limited to one server, gateway or toolset (the server's Clients and Sessions tab, or a `server_id` on the read) also accepts `mcp:write` on that one (`authz.ConnectionActivityReadOn`), and an attempt's detail is readable with `mcp:write` on every server, gateway, toolset and gateway member its events name. The project-wide rule needs `mcp:write` covering every server of the project; a grant stored on the project id itself covers none. A caller holding an `mcp:write` (or `mcp:read`) exception on any server of the project (an exception that names no project counts when its server is in the project or cannot be found) reads the whole project only with `log:read`, because exceptions match one server exactly and the project-wide check names none. Suspected problems can describe several servers, so they need the project-wide rule. Everyone else sees only their own attempts and those of agents they own, and no suspected problems. It is a content read: legacy API keys and session-less callers get 403. A support or impersonated session outside the demo organization, reading as a member, is not refused: it reads what its grants give (a support session every member's attempts; a legacy impersonated session exactly what the impersonated member reads, everyone's or only their own), and the scope is marked `PeopleHidden`. The server then removes people from every connection health response: people appear as numbered labels ("Person 1") within one response, with no name, user id, subject, email or network, the people and network facets are empty, a problem about one person is called "One person" and has an id keyed per organization, and people and network filters are refused with 400. Results carry `people_hidden: true`, an optional boolean rather than a `viewer_scope` value, so older clients keep working. The Platform MCP's connection reads, which name people, stay refused to these sessions. Reads are not audited, for any viewer. API keys, agent policies and other non-human callers keep the plain `log:read` check, so a producer key's `mcp:write` opens nothing here. A Project Assistant turn marked as acting for its person with that person's grants (`authz.WithPersonDelegatedAssistantTurn`) reads as that person; no assistant tool reads connection activity yet. `mcp:write` never opens tool logs.

Agents and assistants never hold `log:read` themselves. The scope is not agent-runtime-safe, so an agent's runtime policy can never carry it, and an agent-backed assistant turn never holds it. An agent does not read its own logs; its owner, a human member, reads them through their own scope. The assistant tools that return individual calls (`platform_search_logs`, `platform_search_tool_calls`, and the Platform MCP `search_tool_calls`, `list_recent_tool_calls`, and `query_mcp_traces`) are therefore hidden from any assistant turn without `log:read` on its project, and a direct call returns not found. Where a log tool is still reachable without the grant it returns a structured `log_read_required` response telling the model how the user can get access. The project guide detects its first governed call and blocked secret from `project:read` activity counts and risk findings, so it works without `log:read`.

`chat:read` protects reading _other members'_ agent session transcripts (`chat.load`, `chat.summarize`) and pinning them (`chat.setPinned`). `chat:write` protects destructive mutations — `chat.delete`, `chat.submitFeedback`, and the rename path of `chat.generateTitle`. Neither is a default for any system role — not even `admin` — because session transcripts are sensitive and deleting one is destructive; both must be granted explicitly via a custom role grant.

The two are separate so a session reviewer can be given `chat:read` alone: they can open every transcript in the project and pin one as a shared bookmark, but cannot delete or otherwise alter one. `chat:write` satisfies `chat:read` through the normal expansion rules, so a role that needs both only has to carry `chat:write`.

`memory:read` protects a project's team memory: the masked session summaries, memos and digests that the Platform MCP `search_team_memory` tool returns. `memory:write` lets the holder save memos to it with the `remember` tool, and satisfies `memory:read`. Team memory summarizes members' team sessions (personal-account sessions and sessions excluded from memory are left out), so the `admin` system role holds both by default and `member` holds neither. As scopes, neither `project:*`, `org:admin` nor `chat:read` implies them, and neither is agent-runtime-safe. Grant them to members per project through a custom role, on the Access page or, for organization admins, with the Platform MCP `configure_memory_access_role` tool. Grants load exactly as stored, so admin roles in organizations seeded before this default lack both scopes until an operator backfill adds them. That backfill is a follow-up modeled on `server/cmd/tools/migrations/ASSISTANT_ROLE_GRANTS_BACKFILL.md`; until it ships, grant the scopes through a custom role. Holding `memory:read` never grants access to raw transcripts, which still need `chat:read`.

Everyone (members and admins alike) can always read _and_ mutate sessions they own: the chat handlers bypass the scope check when the caller owns the session (`chat.user_id == caller`, or `chats.agent_id` names an agent the caller owns), and the session list filters to the caller's own scope when they lack `chat:read`. Reaching another user's session — or an ownerless/external session — requires the corresponding unrestricted grant. [Inspecting your agents' activity](#inspecting-your-agents-activity) describes which agent sessions count as the owner's own and how the same scope applies to tool logs, Platform MCP, and risk findings.

**Command K discovery:** the Agent Sessions page is registered through `useProjectNavRoutes` with `project:read`, so owners can reach their scoped history without an unrestricted `chat:read` grant. Individual session titles are intentionally excluded from launcher candidates: they are sensitive, high-volume transcript history, and opening the palette must not crawl all session pages. Search belongs on Agent Sessions, where the server enforces visibility and the selected agent/time window. The agent profile hands off with both filters and links individual rows directly to their transcript.

`useProjectNavRoutes.test.tsx` covers the page gate. `AgentChatSessions.test.tsx` covers the filtered handoff and transcript links; `useIdentityQueries.test.tsx` covers owner access and reassignment. The chat list tests cover owned-agent visibility, latched-owner exclusion, and the `agent_id` filter. These are deliberate page-level discovery and scoped-history flows, rather than an unbounded launcher inventory.

Onboarding makes that gap explicit rather than leaving an admin waiting on it. Sessions delivered by an Anthropic inference hook are attributed to the email the Claude account reports, which need not be the one the admin signed in to Speakeasy with — so the Confirm traffic step on the Anthropic observability card can sit on Waiting forever for a conversation the admin can't see. The Enable logging step therefore says that an admin sees only their own chats by default, and offers to create a **Session Auditor** custom role carrying unrestricted `chat:read` and add the caller to it under their own `org:admin` session. Both writes go through the ordinary role endpoints (`access.createRole`, `access.updateMemberRoles`) and are audited: creating the role with the caller on it emits `access_role:create`, while assigning an existing role and removing the membership each emit `access_member:update_role`; the Confirm traffic step offers to take the role back off the caller once traffic has arrived. The role itself is never deleted — it stays an ordinary custom role, reused by the next admin who needs it. Under directory sync the role is still created, because the identity provider needs something to map a group to, but the membership is left to the identity provider: a self-assignment would be replaced on the next `organization_membership.*` reconciliation.

That is deliberate. Adding a scope changes the product contract: it affects role management, the access API, generated SDK types, the dashboard, and tests. Prefer the small action vocabulary we already use: `read` for viewing or listing, `write` for mutation, and `connect` for runtime connection surfaces. New verbs should be rare. If an action needs multiple words, or describes a very specific operation, that is usually a sign that the behavior should be modeled with an existing scope plus selector dimensions instead of a new scope.

For example, prefer `mcp:connect` plus a `tool` selector dimension over a scope like `mcp:call-search-docs`. Prefer `project:write` for project-owned mutations unless customers genuinely need to delegate that mutation separately. In practice, a new scope should exist only when admins need to assign it independently.

Some scopes imply lower-privilege scopes. The expansion rules also live in `server/internal/authz/scopes.go`:

```go
var scopeExpansions = map[Scope][]Scope{
	ScopeRoot:               nil,
	ScopeOrgRead:            {ScopeOrgAdmin},
	ScopeOrgAdmin:           nil,
	ScopeProjectRead:        {ScopeProjectWrite},
	ScopeProjectWrite:       nil,
	ScopeAssistantRead:      {ScopeAssistantWrite},
	ScopeAssistantWrite:     nil,
	ScopeMCPRead:            {ScopeMCPWrite},
	ScopeMCPWrite:           nil,
	ScopeMCPConnect:         nil,
	ScopeEnvironmentRead:    {ScopeEnvironmentWrite},
	ScopeEnvironmentWrite:   nil,
	ScopeSkillRead:          {ScopeSkillWrite},
	ScopeSkillWrite:         nil,
	ScopeRiskPolicyEvaluate: nil,
	ScopeRiskPolicyBypass:   nil,
	ScopeChatRead:           {ScopeChatWrite},
	ScopeChatWrite:          nil,
	ScopeLogRead:            nil,
	ScopeMemoryRead:         {ScopeMemoryWrite},
	ScopeMemoryWrite:        nil,
}
```

Read this map as "if a handler requires the key scope, any scope in the value list also satisfies the check." A `project:write` grant satisfies a `project:read` check. An `assistant:write` grant satisfies `assistant:read`. An `mcp:write` grant satisfies `mcp:read`. Neither `mcp:read` nor `mcp:write` satisfies `mcp:connect`: only an explicit `mcp:connect` grant (or `root`) lets a caller connect to a server, so viewing or managing a server never implies using it. `environment:write` satisfies `environment:read`, `skill:write` satisfies `skill:read`, and `chat:write` satisfies `chat:read`. `memory:write` satisfies `memory:read`. `org:admin` satisfies `org:read`, and `root` satisfies every check.

Expansion happens when the engine evaluates a check. If code asks for `project:read`, the engine checks for `root`, `project:read`, and `project:write` against the same resource selector. The API also exposes the inverse relationship as `sub_scopes` so role UIs can show what a broader grant implies; those sub-scopes are derived from code and are not additional database rows.

#### Scope catalogue

What a person reads about a scope lives in one place, `server/internal/authz/catalog.go`, beside the tables that define its semantics. `access.listScopes` projects the catalogue, so every entry carries:

- `label`: the short name shown instead of the slug (`log:read` is "View tool logs").
- `description`: what a holder can do and, where it matters, what the scope does not include.
- `category`: how the dashboard groups the scope. It differs from `resource_type` where one resource kind carries several permission families: `plugin:write` and `log:read` are checked against a project, but a role editor lists them under plugins and tool logs, not under projects.
- `sensitive` and `sensitivity`: whether granting the scope deserves a warning, and why. The set is a product decision: `chat:read` and `chat:write` (`conversations`, other members' transcripts), `log:read` (`tool_logs`, every member's tool arguments, results and prompt text), and `org:admin` (`destructive_admin`, removes members and rewrites every role). Secrets and credentials are deliberately not in it. A scope that includes a sensitive scope is itself sensitive, so a broader grant never loses the warning.
- `sub_scopes`: the scopes a grant of this one also satisfies, from `scopeExpansions`.

`TestScopeCatalog_CoversEveryRegisteredScope` fails when a scope is added without an entry, and `TestService_ListScopes_CategoriesAndSensitivitiesAreInTheDesignEnum` fails when the catalogue emits a category or reason the Goa design does not declare; generated clients would otherwise reject the whole `listScopes` response. Dashboard copy for a permission comes from these fields; the client keeps no list of its own. Platform MCP serves the same catalogue through `describe_access_permissions`, so an agent explains a permission in the same words. `access.listAgentPolicyScopes` serves the agent-eligible, user-visible subset to any session without an organization grant, because an owner configuring their own agent holds none; the agent permission editor reads it instead of keeping a copy of the runtime-safe set. It leaves out the `mcp_auth_client` category (`mcp:auth`), which the auth client editor provisions rather than a permission an owner picks.

The table below is rendered from the catalogue. `TestScopeCatalog_DocTableIsCurrent` fails when it drifts; run `go test ./internal/authz -run DocTable -update-docs` from `server/` after changing the catalogue.

<!-- scope-table:begin -->

| Scope                       | Label                                 | Category        | Visibility   | Sensitive         | Includes                                              | Description                                                                                                                                                                                                                                                                                                                                |
| --------------------------- | ------------------------------------- | --------------- | ------------ | ----------------- | ----------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `org:read`                  | View organization                     | org             | user_visible | no                | —                                                     | View organization settings and members.                                                                                                                                                                                                                                                                                                    |
| `org:blocked_read`          | Exception: view organization          | org             | internal     | no                | —                                                     | Store exceptions for organization read access.                                                                                                                                                                                                                                                                                             |
| `org:admin`                 | Manage organization                   | org             | user_visible | destructive_admin | `org:demo_admin_read`, `org:hooks_ingest`, `org:read` | Manage organization settings, members, roles and access. Includes removing members and changing what every role can do.                                                                                                                                                                                                                    |
| `org:blocked_admin`         | Exception: manage organization        | org             | internal     | no                | —                                                     | Store exceptions for organization admin access.                                                                                                                                                                                                                                                                                            |
| `org:demo_admin_read`       | View organization admin data (demo)   | org             | internal     | no                | —                                                     | View what an organization admin can view, such as costs and risk findings, without changing anything. Only the read-only demo organization holds it.                                                                                                                                                                                       |
| `org:hooks_ingest`          | Send agent session data               | org             | user_visible | no                | —                                                     | Send session data and telemetry from coding agents to a project.                                                                                                                                                                                                                                                                           |
| `device_agent:authorize`    | Sign members in on the device agent   | org             | user_visible | no                | —                                                     | Issue a member's device agent key from the organization's install key, given only the member's email.                                                                                                                                                                                                                                      |
| `device_agent:sync`         | Use the device agent                  | org             | user_visible | no                | —                                                     | Let a device agent sync its plugins and report back for the member or agent it runs as.                                                                                                                                                                                                                                                    |
| `channels:connect`          | Connect to Channels                   | project         | user_visible | no                | —                                                     | Connect to Channels and exchange messages as an authorized instance.                                                                                                                                                                                                                                                                       |
| `channels:admin`            | Manage Channels                       | project         | user_visible | no                | —                                                     | Manage Channels settings and member access without reading other members' messages.                                                                                                                                                                                                                                                        |
| `channels:read_all`         | Read all Channels messages            | project         | user_visible | conversations     | —                                                     | Read other members' private Channels conversations in the project.                                                                                                                                                                                                                                                                         |
| `project:read`              | View projects                         | project         | user_visible | no                | —                                                     | View projects and project-related resources.                                                                                                                                                                                                                                                                                               |
| `project:blocked_read`      | Exception: view projects              | project         | internal     | no                | —                                                     | Store exceptions for project read access.                                                                                                                                                                                                                                                                                                  |
| `project:write`             | Manage projects                       | project         | user_visible | no                | `project:read`                                        | Create and modify projects and project-related resources.                                                                                                                                                                                                                                                                                  |
| `project:blocked_write`     | Exception: manage projects            | project         | internal     | no                | —                                                     | Store exceptions for project write access.                                                                                                                                                                                                                                                                                                 |
| `mcp:read`                  | View MCP servers                      | mcp             | user_visible | no                | —                                                     | View MCP servers and their configuration.                                                                                                                                                                                                                                                                                                  |
| `mcp:blocked_read`          | Exception: view MCP servers           | mcp             | internal     | no                | —                                                     | Store exceptions for MCP read access.                                                                                                                                                                                                                                                                                                      |
| `mcp:write`                 | Manage MCP servers                    | mcp             | user_visible | no                | `mcp:read`                                            | Change and delete MCP servers and their configuration. Set on the whole project, it also allows adding servers. A person holding it also sees everyone's MCP connection attempts on those servers, and all of the project's connection activity, suspected problems included, when it is set on the whole project with no server left out. |
| `mcp:blocked_write`         | Exception: manage MCP servers         | mcp             | internal     | no                | —                                                     | Store exceptions for MCP write access.                                                                                                                                                                                                                                                                                                     |
| `mcp:create`                | Create MCP servers                    | mcp             | user_visible | no                | —                                                     | Add new MCP servers to a project. The creator can manage each server they add.                                                                                                                                                                                                                                                             |
| `mcp:connect`               | Connect to MCP servers                | mcp             | user_visible | no                | —                                                     | Connect to MCP servers and call their tools.                                                                                                                                                                                                                                                                                               |
| `mcp:blocked_connect`       | Exception: connect to MCP servers     | mcp             | internal     | no                | —                                                     | Store exceptions for MCP connect access.                                                                                                                                                                                                                                                                                                   |
| `mcp:auth`                  | Use shared auth clients               | mcp_auth_client | user_visible | no                | —                                                     | Use an upstream auth client to reach MCP servers. Applies on every server that shares the client.                                                                                                                                                                                                                                          |
| `mcp:blocked_auth`          | Exception: use shared auth clients    | mcp_auth_client | internal     | no                | —                                                     | Store exceptions for auth client use.                                                                                                                                                                                                                                                                                                      |
| `environment:read`          | View environments                     | environment     | user_visible | no                | —                                                     | View environments and their entries within the project, including secret values.                                                                                                                                                                                                                                                           |
| `environment:blocked_read`  | Exception: view environments          | environment     | internal     | no                | —                                                     | Store exceptions for environment read access.                                                                                                                                                                                                                                                                                              |
| `environment:write`         | Manage environments                   | environment     | user_visible | no                | `environment:read`                                    | Add, edit, clone, and remove environments within the project.                                                                                                                                                                                                                                                                              |
| `environment:blocked_write` | Exception: manage environments        | environment     | internal     | no                | —                                                     | Store exceptions for environment write access.                                                                                                                                                                                                                                                                                             |
| `skill:read`                | View skills                           | skill           | user_visible | no                | —                                                     | View skills within the project.                                                                                                                                                                                                                                                                                                            |
| `skill:blocked_read`        | Exception: view skills                | skill           | internal     | no                | —                                                     | Store exceptions for skill read access.                                                                                                                                                                                                                                                                                                    |
| `skill:write`               | Manage skills                         | skill           | user_visible | no                | `skill:read`                                          | Create and modify skills within the project.                                                                                                                                                                                                                                                                                               |
| `skill:blocked_write`       | Exception: manage skills              | skill           | internal     | no                | —                                                     | Store exceptions for skill write access.                                                                                                                                                                                                                                                                                                   |
| `plugin:write`              | Publish plugins                       | plugin          | user_visible | no                | —                                                     | Manage plugin contents and publish plugins within the project, without editing referenced skills or MCP servers.                                                                                                                                                                                                                           |
| `plugin:blocked_write`      | Exception: publish plugins            | plugin          | internal     | no                | —                                                     | Store exceptions for plugin write access.                                                                                                                                                                                                                                                                                                  |
| `assistant:read`            | View assistants                       | assistant       | user_visible | no                | —                                                     | View and interact with assistants within the project.                                                                                                                                                                                                                                                                                      |
| `assistant:blocked_read`    | Exception: view assistants            | assistant       | internal     | no                | —                                                     | Store exceptions for assistant read access.                                                                                                                                                                                                                                                                                                |
| `assistant:write`           | Manage assistants                     | assistant       | user_visible | no                | `assistant:read`                                      | Create and modify assistants within the project.                                                                                                                                                                                                                                                                                           |
| `assistant:blocked_write`   | Exception: manage assistants          | assistant       | internal     | no                | —                                                     | Store exceptions for assistant write access.                                                                                                                                                                                                                                                                                               |
| `risk_policy:evaluate`      | Evaluate risk policies                | risk_policy     | user_visible | no                | —                                                     | Put the holder in the named risk policy's audience, so the policy is evaluated against their requests unless a bypass grant for the same policy exempts the request.                                                                                                                                                                       |
| `risk_policy:bypass`        | Bypass risk policies                  | risk_policy     | user_visible | no                | —                                                     | Exempt the holder from the named risk policy for the exact server the grant names, by URL or identity. It only subtracts from a matching evaluate grant and never puts anyone in a policy's audience.                                                                                                                                      |
| `risk_policy:block`         | Block shadow MCP servers              | risk_policy     | user_visible | no                | —                                                     | Block specific shadow MCP servers under allow-by-default risk policies.                                                                                                                                                                                                                                                                    |
| `chat:read`                 | View agent sessions                   | session         | user_visible | conversations     | —                                                     | Read and pin other members' agent session transcripts, and reveal secrets flagged in Risk Events. Everyone keeps their own sessions and those of agents they own or edit.                                                                                                                                                                  |
| `chat:write`                | Manage agent sessions                 | session         | user_visible | conversations     | `chat:read`                                           | Rename, delete, and give feedback on other members' agent sessions, and read their transcripts. Everyone keeps their own sessions and those of agents they own or edit.                                                                                                                                                                    |
| `memory:read`               | Team memory                           | session         | user_visible | no                | —                                                     | Search and recall the project's team memory: masked session summaries, memos and digests from every member. The built-in Admin role holds it by default; other roles need an explicit grant.                                                                                                                                               |
| `memory:write`              | Team memos                            | session         | user_visible | no                | `memory:read`                                         | Save memos to the project's team memory, attributed to you.                                                                                                                                                                                                                                                                                |
| `inference:execute`         | Run inference                         | inference       | user_visible | no                | —                                                     | Run model inference without accessing chat transcripts.                                                                                                                                                                                                                                                                                    |
| `log:read`                  | View tool logs                        | log             | user_visible | tool_logs         | —                                                     | View every member's tool-call logs and traces in the project, including tool arguments, results, and prompt text. Also shows everyone's MCP connection activity in the project. Everyone keeps the logs of their own sessions and of agents they own. Not implied by project or organization admin access.                                 |
| `agent:read`                | View agents                           | agent           | user_visible | no                | —                                                     | View agents and their settings.                                                                                                                                                                                                                                                                                                            |
| `agent:write`               | Manage agents                         | agent           | user_visible | no                | —                                                     | Create, configure, and manage agents.                                                                                                                                                                                                                                                                                                      |
| `agent:authorize`           | Authorize agent credentials           | agent           | user_visible | no                | —                                                     | Authorize agents and manage their credentials.                                                                                                                                                                                                                                                                                             |
| `agent:transfer`            | Transfer agent ownership              | agent           | user_visible | no                | —                                                     | Hand an agent to another owner. The previous owner loses control of it.                                                                                                                                                                                                                                                                    |
| `workload:read`             | View workload identities              | workload        | user_visible | no                | —                                                     | View workload identity trust policy: issuers, admitted subjects, and assigned agents.                                                                                                                                                                                                                                                      |
| `workload:blocked_read`     | Exception: view workload identities   | workload        | internal     | no                | —                                                     | Store exceptions for workload read access.                                                                                                                                                                                                                                                                                                 |
| `workload:write`            | Manage workload identities            | workload        | user_visible | no                | `workload:read`                                       | Register workload issuers, admit and withdraw subjects, and assign agents to workloads.                                                                                                                                                                                                                                                    |
| `workload:blocked_write`    | Exception: manage workload identities | workload        | internal     | no                | —                                                     | Store exceptions for workload write access.                                                                                                                                                                                                                                                                                                |

<!-- scope-table:end -->

#### Tasks

A task usually needs more than one scope, and a person who is refused one of them is better told "this is part of setting up an agent, which also needs `environment:read`" than shown a slug. `server/internal/authz/catalog.go` lists those tasks by hand (`scopeTasks`): a slug, a label, and every scope the task needs end to end. `access.listScopes` serves the list as `tasks`, and the dashboard uses it in the access-restricted page and in the grant dialog. `TestTasks_StayInsideTheCatalogue` keeps every listed scope catalogued, user-visible and not already implied by another scope in the same task. The handlers that call `Require` are the source of truth for what a task needs; update the list when a flow starts or stops enforcing a scope.

#### Explaining a 403

The body of a refused request stays the generic `forbidden` error. The detail travels in two response headers added by `middleware.DenialHeaders` when the authz engine refused a scope and the handler answered 403:

- `Gram-Required-Scope`: the scope slug the check lacked, such as `log:read`.
- `Gram-Required-Resource-Kind`: the kind of resource it was checked against, such as `project` or `mcp`.

Only the slug and the kind leave the server; the resource id and the caller's grants do not. A handler may probe a scope, swallow the refusal and continue, so the engine records the most recent denial and the middleware only reads it on a 403. The dashboard maps the slug to the catalogue (`client/dashboard/src/lib/denial.ts`) so a failed mutation says which permission is needed and where, and an access request email names the permission with its catalogue label and description.

#### Sensitive access

A scope is sensitive when granting it exposes other members' private activity (`chat:read`, `chat:write`, `log:read`) or allows destructive administration (`org:admin`). The catalogue carries the flag and the reason (`sensitivity`), and three places act on it:

- **Role editor.** A save that adds a permission shows a review step first, listing each added permission with what it includes (`sub_scopes`) and where it applies. The confirmation checkbox is required only when a sensitive permission is among them. Saves that only remove permissions or rename the role skip the step.
- **Assignment.** Changing a member's roles previews what the new roles add that the member did not have, and asks for confirmation when any of it is sensitive. The grant dialog opened from an access request previews a role that gives sensitive access before assigning it.
- **Audit log.** `access_role:create`, `access_role:update` and `access_member:update_role` rows carry `sensitive_scopes_added` in their metadata: the sensitive scopes the change newly satisfies, computed by `authz.SensitiveScopesAdded` over the implication closure of the grants before and after. Adding `org:admin` to a holder of `org:read` records `org:admin`; widening `chat:read` to `chat:write` records `chat:write` alone; a change that adds nothing sensitive writes no metadata, so older rows and plain changes look alike. The audit log page shows the scopes on the row.

### Grant

A grant gives a principal a scope for some resource selector.

Conceptually:

```text
principal + scope + selector = grant
```

Example:

```text
role:global:00000000-0000-0000-0000-000000000002 has project:read on project 018f...
```

In database shape:

```json
{
  "principal_urn": "role:global:00000000-0000-0000-0000-000000000002",
  "scope": "project:read",
  "selectors": {
    "resource_kind": "project",
    "resource_id": "018f..."
  }
}
```

A scope says what operation is allowed. A grant says who receives that scope and where it applies.

### Selector

A selector narrows a grant to the resource it applies to. Every persisted selector must include:

```json
{
  "resource_kind": "project",
  "resource_id": "018f..."
}
```

`resource_kind` is typically derived from the scope family, but there may be some exceptions:

- `org:*` -> `org`
- `project:*` -> `project`
- `assistant:*` -> `assistant` (the `resource_id` is the assistant UUID, or `*` with a `project_id` dimension for every assistant in a project; see [Assistant scopes](#assistant-scopes))
- `mcp:*` -> `mcp`
- `mcp:*` -> `external_mcp` (differentiator between MCPs hosted by us and external ones)
- `skill:*` -> `skill` (the `resource_id` is the project UUID)
- `root` -> `*`

`resource_id` is the concrete resource ID, or `*` for unrestricted access within the scope.

Examples:

```json
{
  "resource_kind": "project",
  "resource_id": "018f..."
}
```

```json
{
  "resource_kind": "mcp",
  "resource_id": "toolset_123"
}
```

```json
{
  "resource_kind": "project",
  "resource_id": "*"
}
```

Selectors can also include extra dimensions for scope families that allow them. Today, `mcp` selectors can use:

- `tool`
- `disposition`

Example:

```json
{
  "resource_kind": "mcp",
  "resource_id": "toolset_123",
  "tool": "search_docs",
  "disposition": "read_only",
  "project_id": "project_456"
}
```

That grant is narrower than a plain `mcp:connect` grant on the whole toolset.

### Check

A check is what code asks the RBAC engine to enforce. It names the required `Scope`, the `ResourceID` being accessed, and optionally a `ResourceKind` or `Dimensions`. Most checks leave `ResourceKind` empty so it can be derived from the scope, and use dimensions only when the operation needs to be narrower than the resource itself.

Example:

```go
authz.Check{
	Scope:        authz.ScopeProjectWrite,
	ResourceKind: "",
	ResourceID:   authCtx.ProjectID.String(),
	Dimensions:   nil,
}
```

A grant lives in data. A check lives in code. Authorization succeeds when at least one loaded grant satisfies the check.

## Grant Expressions and Set Difference

Some authorization questions are not answered by one grant. They are answered by
starting with a base grant set and subtracting an exclusion set:

```text
effective result = base - exclusion
```

This is the same shape as a Zanzibar-style userset difference such as:

```text
viewer = allowed - blocked
```

In Speakeasy, the main example today is risk policy evaluation:

```text
risk_policy_applies =
  risk_policy:evaluate(policy_id)
  - risk_policy:bypass(policy_id, runtime_dimensions)
```

Read that as:

> Apply the policy if the user can evaluate the policy, unless the user also has
> a bypass grant for this exact policy and this exact runtime target.

The most important rule: **exclusion grants do not create access by themselves**.
They only subtract from something that the base side already proved.

A `risk_policy:evaluate` grant cannot name a server: a policy's audience is the
same on every server, so saving one with `server_url` or `server_identity` is
refused. Only bypass and block grants are limited to a server.

`risk_policy:block` is the inverse rule store for allow-by-default (allow_all)
shadow MCP blocking policies: each grant names a policy and a `server_url`
selector and is always held by the all-users principal (`user:all`), meaning
"this server is blocked for everyone in the project". The shadow MCP hook path
reads these grants directly; they are never evaluated through `Require` and do
not participate in grant expressions.

### Risk Policy Example

Assume the user has these grants:

```text
1. risk_policy:evaluate
   selector: {resource_kind: "risk_policy", resource_id: "policy_123"}

2. risk_policy:bypass
   selector: {
     resource_kind: "risk_policy",
     resource_id: "policy_123",
     server_url: "https://abc.com"
   }
```

There are two related questions, and their answers point in opposite directions:

```text
Question A: Does the bypass grant match this request?
Question B: Does the policy still apply after subtracting bypass?
```

| Request being evaluated                    | Bypass grant matches?                                 | `risk_policy:evaluate - risk_policy:bypass` result                              |
| ------------------------------------------ | ----------------------------------------------------- | ------------------------------------------------------------------------------- |
| `policy_123`, `server_url=https://bcd.com` | No. The bypass is only for `https://abc.com`.         | Policy applies. Base evaluate grant matches, and nothing subtracts it.          |
| `policy_123`, `server_url=https://abc.com` | Yes. Same policy and same server URL.                 | Policy does not apply. The bypass subtracts the exact policy/server instance.   |
| `policy_345`, `server_url=https://abc.com` | No. The bypass is for `policy_123`, not `policy_345`. | Policy does not apply because there is no base evaluate grant for `policy_345`. |

The second row is the core set-difference case:

```text
base set:
  {policy_id: policy_123, server_url: https://abc.com}

exclusion set:
  {policy_id: policy_123, server_url: https://abc.com}

base - exclusion:
  {}
```

The expression result is empty, so the policy is not applied for that request.

The first row keeps the base result:

```text
base set:
  {policy_id: policy_123, server_url: https://bcd.com}

exclusion set:
  {policy_id: policy_123, server_url: https://abc.com}

base - exclusion:
  {policy_id: policy_123, server_url: https://bcd.com}
```

The exclusion grant is real, but it is for a different concrete permission instance.
It does not subtract the `https://bcd.com` decision.

### MCP Example

The same model can express "allow broad access except a narrow blocklisted target."
For example:

```text
mcp_tool_call_allowed =
  mcp:connect(toolset_id, tool)
  - mcp:blocked_connect(toolset_id, tool)
```

Assume the user has:

```text
1. mcp:connect
   selector: {resource_kind: "mcp", resource_id: "toolset_123"}

2. mcp:blocked_connect
   selector: {
     resource_kind: "mcp",
     resource_id: "toolset_123",
     tool: "delete_database"
   }
```

| Tool call being evaluated             | Blocklist grant matches?                               | `mcp:connect - mcp:blocked_connect` result                                             |
| ------------------------------------- | ------------------------------------------------------ | -------------------------------------------------------------------------------------- |
| `toolset_123`, `tool=search_docs`     | No. The blocklist grant is only for `delete_database`. | Tool call is allowed.                                                                  |
| `toolset_123`, `tool=delete_database` | Yes. Same toolset and same tool.                       | Tool call is not allowed. The blocklist grant subtracts the exact tool-call instance.  |
| `toolset_456`, `tool=delete_database` | No. The blocklist grant is for `toolset_123`.          | Tool call is not allowed unless another base `mcp:connect` grant covers `toolset_456`. |

Again, the exclusion side only subtracts. A blocklist/bypass grant without a
matching base grant never grants anything.

### Principal Precedence

A caller's grants come from principals of different specificity: `user:all`
(everyone), the roles they hold, and the user or agent itself. Allows from all
of them combine, and a blocklist exclusion (`*:blocked_*`) from any of them
normally subtracts. One case is decided by specificity instead:

> A grant made directly to the user that names a concrete resource outranks a
> blocklist exclusion that reaches them only through a role or `user:all`.

This lets an administrator block a server for a role, including a
directory-synced one, and still give individual members of that role access to
it by name, without changing role membership.

| Grants held                                                                         | `mcp:connect` on `server_1` |
| ----------------------------------------------------------------------------------- | --------------------------- |
| role: `mcp:connect *`, `mcp:blocked_connect server_1`                               | Denied                      |
| role: `mcp:connect *`, `mcp:blocked_connect server_1`; user: `mcp:connect server_1` | Allowed                     |
| `user:all`: `mcp:blocked_connect server_1`; user: `mcp:connect server_1`            | Allowed                     |
| role: `mcp:blocked_connect server_1`; user: `mcp:connect *`                         | Denied                      |
| user: `mcp:connect server_1`, `mcp:blocked_connect server_1`                        | Denied                      |
| `user:all`: `mcp:blocked_connect server_1`; role: `mcp:connect server_1`            | Denied                      |

The rules behind that table:

- The user's own blocks always apply, including to their own grants.
- A direct grant spanning every resource (`resource_id: "*"`) does not
  outrank, so a broad user grant can still be revoked on one resource by a
  role or organization-wide block.
- Agent grants never outrank. An agent's owner can write its policy
  (`agents.createPolicyGrant`) without being an administrator, so letting those
  grants outrank would let owners lift a block an administrator put on the
  agent's role or on `user:all`.
- Roles and `user:all` share one level: a role grant does not outrank a
  `user:all` block, and the reverse. The built-in member role grants
  `mcp:connect` on every server, so letting roles outrank `user:all` would
  silently lift every "everyone: no access" rule for ordinary members.
- A narrowed direct grant outranks only as far as it reaches. A direct grant for
  one tool proves server-level access and that tool; every other tool stays
  blocked.
- Non-blocklist exclusions are unaffected. `risk_policy:bypass` exempts a
  principal from a policy rather than taking access away, so a direct
  `risk_policy:evaluate` grant never cancels it.
- Each admitted policy (credential, agent, owner) is evaluated on its own
  grants, and every policy must still allow.

The engine implements this in `server/internal/authz/precedence.go`. The same
rule is mirrored in `ListAccessibleMCPServersForUser` and
`ListAccessibleSkillsForUser` (`server/internal/access/queries.sql`),
`runtimepolicy.DelegationContained`, and the dashboard's `useRBAC` and
per-server access list. `access.listGrants` reports each scope's
`direct_selectors` so clients can apply it.

## Scopes vs Grants

Scopes and grants are easy to confuse, but they answer different questions.

Scopes define the permission vocabulary:

```text
project:write
mcp:connect
org:admin
```

Grants assign that vocabulary to principals:

```text
role:global:00000000-0000-0000-0000-000000000001 has project:write on every project
role:global:00000000-0000-0000-0000-000000000002 has mcp:connect on every MCP server
role:organization:00000000-0000-0000-0000-000000000003 has mcp:connect on toolset_123, tool=search_docs
agent:00000000-0000-0000-0000-000000000004 has mcp:connect on toolset_123
```

The practical distinction is simple: add a grant when the permission already exists but another principal needs it. Add a scope only when the product needs a new kind of permission that should be independently assignable. Most changes should add or modify grants, not scopes.

## Data Model: Grants

RBAC grants are stored in `principal_grants`.

```sql
CREATE TABLE IF NOT EXISTS principal_grants (
  id uuid NOT NULL DEFAULT generate_uuidv7(),
  organization_id TEXT NOT NULL,
  principal_urn TEXT NOT NULL,
  principal_type TEXT NOT NULL GENERATED ALWAYS AS (split_part(principal_urn, ':', 1)) STORED,
  scope TEXT NOT NULL,
  drop_resource TEXT,
  selectors JSONB NOT NULL,
  expires_at timestamptz,

  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),

  CONSTRAINT principal_grants_pkey PRIMARY KEY (id),
  CONSTRAINT principal_grants_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organization_metadata (id) ON DELETE CASCADE,
  CONSTRAINT principal_grants_selectors_check CHECK (jsonb_typeof(selectors) = 'object' AND selectors != '{}')
);
```

The important columns mirror the authorization model. `organization_id` keeps every grant inside one organization. `principal_urn` identifies the user, role, or agent receiving the grant, and `principal_type` is generated from that URN prefix. `scope` stores the permission being granted, while `selectors` stores the JSONB constraints that describe where the grant applies. `drop_resource` is deprecated and scheduled for removal. `expires_at` is `NULL` for a permanent grant and set for a temporary one (see [Temporary grants](#temporary-grants)).

There are two important indexes:

```sql
CREATE UNIQUE INDEX IF NOT EXISTS principal_grants_org_principal_scope_selector_key
ON principal_grants (organization_id, principal_urn, scope, selectors);

CREATE INDEX IF NOT EXISTS principal_grants_selectors_idx
ON principal_grants
USING GIN (selectors);
```

The unique index prevents duplicate grants for the same organization, principal, scope, and selector. The GIN index supports selector-oriented query patterns as the model grows.

### Why selectors are JSONB

Selectors need to represent a stable core shape plus optional narrowing fields. Every selector has `resource_kind` and `resource_id`, but some resource types need more detail.

For example, MCP authorization may need to distinguish access to the whole toolset from access to one tool in that toolset, or from access only to tools with a `read_only` disposition. JSONB keeps the table normalized around grants while allowing resource families to introduce narrowly scoped dimensions without adding sparse columns for every possible resource type.

### Wildcards

Wildcard grants use explicit wildcard values. A global wildcard uses:

```json
{
  "resource_kind": "*",
  "resource_id": "*"
}
```

For normal non-root scopes, use a resource-family wildcard instead. Create these through helpers such as `authz.NewSelector(scope, authz.WildcardResource)`, which derives the correct `resource_kind` and sets:

```json
{
  "resource_kind": "project",
  "resource_id": "*"
}
```

That means "all projects" for a `project:*` scope. An `mcp:*` wildcard would use `"resource_kind": "mcp"` and `"resource_id": "*"`.

Do not represent wildcard grants as `{}`. The database rejects empty selector objects, and normal scopes validate that `resource_kind` matches the scope family.

### Query pattern

Grant loading is intentionally simple. For a request, the engine builds the list of principals and loads all matching grants in one query:

```sql
SELECT scope, selectors
FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = ANY(@principal_urns::text[])
  AND (expires_at IS NULL OR expires_at > clock_timestamp());
```

The principal list usually contains the user and their role:

```text
user:user_01abc
role:global:00000000-0000-0000-0000-000000000002
```

The engine then evaluates checks in memory against the loaded grants.

### Temporary grants

A temporary grant is an ordinary `principal_grants` row with `expires_at` set, given to one principal: a member (`user:<id>`), everyone (`user:all`), a role (`role:organization:<id>` or `role:global:<id>`) or an active agent (`agent:<id>`). API key, workload, system and email principals cannot hold one, and a suspended or revoked agent cannot be given one. Administrators with `org:admin` give, renew and revoke them through `access.createTemporaryGrant`, `access.renewTemporaryGrant` and `access.revokeTemporaryGrant`; a member may also revoke a grant given directly to their own `user:<id>`. `access.listTemporaryGrants` takes a required `principal_urn` and shows the grants given to that principal directly, with each one's boundary and remaining time. Administrators may list any principal; members may list only their own `user:<id>`. A grant given to a role a member holds is listed under the role, not the member. It returns active grants by default and at most 500, soonest deadline first; `include_expired` adds expired rows as history. A window is between five minutes and 24 hours; longer access is a role assignment. Only the read, use and manage scopes in `access.temporaryGrantScopes` can be given temporarily. `org:admin` cannot, because it authorizes role, member and audience changes that a holder could use to give themselves permanent access before the deadline. Blocklist scopes, `mcp:auth`, risk policy, plugin, inference, agent credential and machine scopes cannot either, because other subsystems derive standing configuration from who holds them.

The rules that keep a temporary grant from changing other access:

- **Expiry is enforced at load time.** Grants are loaded for each request, so once `expires_at` passes the next request is not authorized by that row. No sign-out, role change or cleanup job is involved. Every read used for authorization or for showing current access filters out expired rows, including `ListAccessibleMCPServersForUser` and `ListAccessibleSkillsForUser`. The only read of expired rows is `access.listTemporaryGrants` with `include_expired`, as history. Provisioning checks such as system role seeding count permanent grants only, so a temporary grant to a role never stands in for its defaults.
- **One operation is one request.** Authorization is prepared once per HTTP request, so an already-authorized request may finish, including a streamed response or download, but nothing renews it. A long-lived MCP session is not one operation: each JSON-RPC message arrives as its own HTTP request and is authorized afresh, so an open session cannot keep expired access alive.
- **One row per target.** The unique index still holds, so a temporary and a permanent grant for the same principal, scope and selector never coexist. Giving a temporary grant over a permanent one, or over a live temporary one, is a conflict. A permanent write of the same grant (`UpsertPrincipalGrant`, `InsertPrincipalGrantIfAbsent`) takes the row over by clearing `expires_at`; an expired row never blocks one.
- **Ending a grant removes only that grant.** Revocation deletes the row only while `expires_at` is set and in the future, so it can never remove a permanent grant. Role grants and other routes to the same access are untouched; `other_access` on each listed grant names them.
- **Audiences ignore temporary grants.** Resource audience reads and replacements (`ListPrincipalGrantsByResource*`, `DeletePrincipalGrantsByTarget`, `DeletePrincipalGrantsByResource`) see permanent rows only, so saving an audience leaves a temporary grant in place. Adding the same principal to the audience is a permanent grant of that access and takes the row over, like any other permanent write. Default auth permission backfills never derive a permanent `mcp:auth` from a temporary `mcp:connect`.
- **Temporary grants evaluate like any grant to their principal.** The row belongs to the principal it was given to, so [principal precedence](#principal-precedence) applies as it would to a permanent grant made to that principal: a grant to a member is a direct grant, a grant to a role reaches the role's holders as a role grant, and a grant to `user:all` reaches everyone.
- **The audit log is the record.** `access_grant:create_temporary`, `:renew_temporary` and `:revoke_temporary` events (subject `access_grant`, the grant row) carry the recipient, scope, deadline, optional reason, and `self_granted` when the actor is the recipient. Administrators may give themselves temporary access; the event makes that visible.

## System Roles

Speakeasy ships with two system roles, `admin` and `member`, and their grants are defined in `authz.SystemRoleGrants`.

`admin` receives all standard scopes:

```text
org:admin
org:read
project:read
project:write
assistant:read
assistant:write
mcp:read
mcp:write
mcp:connect
environment:read
environment:write
skill:read
skill:write
plugin:write
```

`member` receives read and connect access by default:

```text
org:read
project:read
assistant:read
mcp:read
mcp:connect
skill:read
```

`member` intentionally does not receive `environment:read` (environment values include secrets, so viewing them must be granted explicitly through a custom role; admins keep `environment:read`/`environment:write`). Selecting an environment so its values reach code the caller can run also requires `environment:read` on that environment, not just `project:write`: linking an environment to a source or toolset (and removing that link), a toolset's `default_environment_slug`, an MCP server's `environment_id`, and an assistant's per-server environment all go through `environments.ResolveReadableEnvironment` or the same check. Updating a toolset's `default_environment_slug`, an MCP server's `environment_id`, or an assistant's per-server environment to the environment already bound there needs no new grant; source and toolset environment links are re-checked on every write. A new toolset only autofills the `default` environment, and a cloned toolset only keeps its source's default environment, when the caller can read it. Legacy API keys skip RBAC and keep their existing access. Skills use an independent project-selectable scope family: members receive `skill:read`, while admins receive both `skill:read` and `skill:write`; `project:*` does not imply either skill scope. These Skills defaults are provisioned when the org-level `skills` product feature is enabled. Repeated provisioning intentionally does not restore customized or removed system-role grants. Disabling Skills does not remove grants. Most Observe pages remain `org:admin`-only, while the Identities roster uses the member role's default `project:read` grant; members also receive `org:read`, which opens identity detail pages.

`plugin:write` is a separate project-selected capability for plugin CRUD, skill and MCP references, and publishing. It does not imply `skill:write`, `mcp:write`, or any read scope; skill authoring permissions and defaults are unchanged. Skill distribution additionally requires `skill:read` for the referenced skill. Full plugin reads retain `org:read` (and normal project admission); minimal skill distribution discovery retains `skill:read`. Audience assignments and marketplace settings remain `org:admin`-only. Admin defaults include `plugin:write`; existing `org:admin` grants remain an explicit alternative, without rewriting customized roles. `plugin:blocked_write` excludes plugin mutations even when an admin alternative is available. Members do not receive plugin write access by default.

### Assistant scopes

`assistant:read` lets a caller list, open, and talk to assistants (including the Project Assistant and stopping a turn it started), and list or read an assistant's memories. `assistant:write` lets a caller create, update, delete, and provision assistants and delete their memories, and implies `assistant:read`. `project:*` does not imply either; assistant triggers stay on `project:read`/`project:write`. `assistant:blocked_read` and `assistant:blocked_write` store exceptions.

Assistant memory endpoints (`assistantMemories.list`, `assistantMemories.get`, `assistantMemories.delete`) run two checks. Project admission requires `project:read` on the project selected by `Gram-Project`, as for every project-scoped endpoint. The handler then checks the owning assistant: `assistant:read` for list and get, `assistant:write` for delete. A get or delete of a memory with no owning assistant requires the project-wide grant (`assistant:read` or `assistant:write` on every assistant of the project) and succeeds when the caller holds it. When a get or delete names a memory that is missing, or one whose owning assistant the caller is refused, the handler requires the same project-wide grant and answers `404 Not Found` when the caller holds it, so both cases return the same status, denial headers, body, and access challenge.

Assistant checks follow the MCP pattern: the check names the assistant and carries the project as a `project_id` dimension (`authz.Assistant(authz.AssistantIDOf(assistant.ID), authz.ProjectIDOf(projectID)).Read()` or `.Write()`). Project-level operations (creating an assistant, provisioning the Project Assistant) name the project itself as the resource. List results are filtered per assistant with `authz.Engine.Decide`. Grant selectors therefore take one of three shapes:

```json
{ "resource_kind": "assistant", "resource_id": "*" }
{ "resource_kind": "assistant", "resource_id": "*", "project_id": "<PROJECT_ID>" }
{ "resource_kind": "assistant", "resource_id": "<ASSISTANT_ID>" }
```

The first covers every assistant in the organization, the second every assistant in one project (including creating new ones there), and the third exactly one assistant. A grant naming one assistant cannot create assistants or see its siblings. Attaching a toolset or MCP server to an assistant (on create or update) additionally requires `mcp:connect` on each attached server, so an assistant grant cannot widen what the assistant reaches beyond what the caller can connect to. The same selectors are valid in agent policy grants: `assistant:read` and `assistant:write` are agent-runtime-safe from runtime scope registry version 3, so an agent can hold `assistant:write` restricted to its own assistant. The role editor offers the organization-wide and per-project shapes; grants naming one assistant are created through the API and kept as stored.

Admin defaults include `assistant:read` and `assistant:write`; Member defaults include `assistant:read`. `authz.LoadGrants` returns exactly the stored grants and never synthesizes defaults, so removing every assistant grant from a built-in role revokes assistant access for its members. Organizations whose system-role grants were seeded before these scopes existed need the one-time `assistant-role-grants` operator backfill (`server/cmd/tools/migrations/ASSISTANT_ROLE_GRANTS_BACKFILL.md`) applied with or before the deploy; until it runs, their built-in roles have no assistant access. The backfill skips any role whose audit history shows an assistant grant change.

System roles are seeded when an organization is provisioned, and the first user is assigned the Admin role. WorkOS organization reconciliation also seeds the defaults as an idempotent backstop. System roles are not meant to be edited like custom roles. Changing their default grants is a product behavior change and should be treated carefully, especially for existing organizations.

## Dashboard Grant Reference

Embedded onboarding configuration requires `org:admin` independently of task assignment. Distributing servers additionally requires `project:write` and `mcp:write`; Anthropic observability requires `project:read`. These gates target the SDK request project (the route project, then explicit `projectSlug` query parameter, then `default`), not the preferred project in the sidebar. Missing projects or grants show a handoff message without mounting protected configuration queries. Entitlement checks remain unchanged.

Use this table when answering "what grant is required to use this dashboard feature?" It records the dashboard's page and action gates, but server-side checks remain authoritative. When a row lists multiple scopes separated by `OR`, any one of those grants can open the surface. Scope expansion still applies: `org:admin` implies `org:read`, `project:write` implies `project:read`, `assistant:write` implies `assistant:read`, `mcp:write` implies `mcp:read` (but not `mcp:connect`), `environment:write` implies `environment:read`, `skill:write` implies `skill:read`, and `workload:write` implies `workload:read`.

Selectors matter. A project-scoped or assistant feature needs the grant selector to match the active project. An MCP feature needs the selector to match the target MCP server or toolset. An unrestricted selector for the scope family covers every resource in that family.

| Dashboard feature or question                                                                                       | Required grant(s)                                                                                            | Selector target                                                                     | Notes                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| ------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Open organization home and see project entry points                                                                 | `org:read` OR `project:read` OR `org:admin`                                                                  | Org or project selector, depending on grant                                         | The page can render for org readers, project readers, or admins. Project visibility still depends on backend filtering and loaded organization data.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| Create a project                                                                                                    | `org:admin`                                                                                                  | Organization ID                                                                     | The `/rpc/projects.create` handler requires `org:admin`. `project:write` is not enough because the project does not exist yet.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Invite members, change member roles, create/update/delete roles                                                     | `org:admin`                                                                                                  | Organization ID                                                                     | Access management mutations are organization administration. The role editor's Upstream credentials table reads the organization's auth clients and writes the role's `mcp:auth` and `mcp:blocked_auth` grants with its other grants; a save that lets the role use a credential it could not before goes through the review step.                                                                                                                                                                                                                                                                                                                                                                                                                        |
| Open Access / RBAC page                                                                                             | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Viewing access state can be read-only; role, grant, member-role, and challenge-resolution actions are `org:admin`. Granting a challenge adds the selected matching custom role without replacing the member's existing roles, then records the challenge resolution in the same local transaction. System-role assignment remains in member management. The Grant button is disabled without `org:admin`; the granter need not hold the challenged scope (no system role holds `chat:read`).                                                                                                                                                                                                                                                              |
| Open Team page and manage members                                                                                   | `org:admin`                                                                                                  | Organization ID                                                                     | The current Team page is page-gated on `org:admin`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| Open Billing                                                                                                        | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Billing management sections and portal actions are `org:admin`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| See billing status banners (failed payment, inference cap reached)                                                  | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Per-key inference-cap banners ride the page header, so they appear on every organization and project page except Billing, where the failed-payment banner and cap banners are composed together. Stripe subscription state and per-key inference caps are read only after a pay-as-you-go tier check and an `org:read` gate. Their actions require `org:admin`; other readers see an ask-an-admin note instead.                                                                                                                                                                                                                                                                                                                                           |
| Read per-key inference usage and monthly caps (`usage.getInferenceSpendCaps`)                                       | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Enforced server-side against the active organization. The endpoint enumerates only the materialized Speakeasy-managed Security and Other inference keys; BYOK provider keys are excluded. The billing page's inference cap controls read it. Setting one selected key's cap (`usage.setSpendCap`) is `org:admin`.                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| Manage organization API keys or generate agent tokens                                                               | `org:admin`                                                                                                  | Organization ID                                                                     | API key listing and creation are admin-only in the dashboard.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| View organization domains, org logs, webhooks, identity, audit logs, device agent                                   | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Mutating settings on these pages, including domains, forwarding, webhooks, identity providers, and device-agent token generation, requires `org:admin`. The Device Agent Setup tab stays readable for org readers, but the fleet Configuration tab is admin-only to both view and change: its Configuration tab is hidden from non-admins and `agent.getConfiguration`/`agent.updateConfiguration` both require `org:admin`.                                                                                                                                                                                                                                                                                                                              |
| List audit log entries through Platform MCP (`list_audit_log_entries`)                                              | `org:read` for admission; `org:admin` for organization-wide visibility                                       | Exact organization                                                                  | External users only. Without `org:admin`, callers see only their own user events. This limit applies to the MCP tool; `/rpc/auditlogs.list` remains organization-wide.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| Open data exports                                                                                                   | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Creating, changing, pausing, resuming, or deleting exports and destinations requires `org:admin`. So does Send test event, which the dashboard shows only to org admins and only on a saved export (`dataExports.testRoute`).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| View MCP Connections                                                                                                | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Revoking connections requires `project:write` for the selected project.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| View organization collections                                                                                       | `org:read` OR `org:admin`                                                                                    | Organization ID                                                                     | Collection create/update/delete and MCP server attach/detach actions require `org:admin`. Adding collection content to a project can additionally require `project:write` for that project.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Open project home                                                                                                   | `project:read`                                                                                               | Project ID                                                                          | `project:write` also opens it through scope expansion.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| Open Sources and source detail pages                                                                                | `project:read` OR `project:write`                                                                            | Project ID                                                                          | Creating, importing, reconnecting, deleting, or editing sources requires `project:write`. Creating custom remote MCP servers is gated by `mcp:write`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| Add OpenAPI, add Function, or add from Catalog through Sources                                                      | `project:write`                                                                                              | Project ID                                                                          | These routes create project-owned resources.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| Open Catalog                                                                                                        | `project:read` OR `mcp:write`                                                                                | Project ID or MCP selector, depending on entry point                                | Browsing from the main nav can be available to project readers. Adding a catalog server to a project is a write action and is gated at the add flow. User Identity linking requires `mcp:write` on the target MCP server and on every other MCP server in the project that shares its inbound session issuer; only creating a provider or OAuth client additionally requires `project:write`.                                                                                                                                                                                                                                                                                                                                                             |
| Open MCP server/toolset pages                                                                                       | `mcp:read` OR `mcp:write`                                                                                    | MCP server or toolset ID                                                            | Creating, editing, deleting, publishing, authentication, team-access, prompt/resource, OAuth, tool filtering, and settings actions generally require `mcp:write`; collection publishing can require `org:admin`. Authentication settings pass the selected MCP resource when listing attachable inbound session issuers, so exact resource grants and project-scoped grants authorize the same settings flow.                                                                                                                                                                                                                                                                                                                                             |
| View MCP team access                                                                                                | `mcp:read` AND `org:read`                                                                                    | MCP server or toolset ID; active organization                                       | Team access reads the organization member and role lists in addition to the MCP resource. Check access (`access.explainResourceAccess`) uses the same gate to explain any member's access and accepts a session only, not API keys; which directory role mapping gave them a role is shown only with `org:admin`. It also explains, for each outbound credential the server offers, whether the member may use it, and which `mcp:auth` or `mcp:blocked_auth` rule decides it; personal credentials are evaluated against the member's own connection.                                                                                                                                                                                                    |
| View an MCP server's agent feedback, or change it                                                                   | `mcp:read` to view; `mcp:write` to change                                                                    | MCP server or toolset ID                                                            | The Agent Feedback tab and the reports it lists (`mcpFeedback.getSettings`, `mcpFeedback.list`) need `mcp:read`. Turning the feedback tool on or off and changing its name or instructions (`mcpFeedback.updateSettings`) need `mcp:write`; readers see the state without the controls. A hosted server is checked on its toolset ID. Agents need no grant of their own to call the tool: whoever can connect to the server can send a report.                                                                                                                                                                                                                                                                                                            |
| Create a custom remote MCP server                                                                                   | `mcp:write`                                                                                                  | MCP selector, usually unrestricted or target server ID after creation               | The create route is page-gated on `mcp:write`. Project-scoped `mcp:write` also permits listing attachable inbound session issuers for the creation form.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| Open Deployments                                                                                                    | `project:read` OR `project:write`                                                                            | Project ID                                                                          | Deployment-triggering and failed-source retry actions require `project:write`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Open Assistants and the assistant chat pages                                                                        | `assistant:read`                                                                                             | Any assistant in the active project                                                 | Lists only the assistants the caller holds `assistant:read` for. Creating an assistant requires a project-wide `assistant:write`; editing, deleting, status, and instructions require `assistant:write` on that assistant; attaching MCP servers additionally requires `mcp:connect` on each attached server. Attaching skills additionally requires `skill:read` and `project:write`. The Triggers tab requires `project:write`; the Activity tab requires `org:read`.                                                                                                                                                                                                                                                                                   |
| Use the Project Assistant (dock, home widget, command palette, Explore with AI)                                     | `assistant:read`                                                                                             | Any assistant in the active project; the server checks the Project Assistant itself | Provisioning a missing Project Assistant requires a project-wide `assistant:write`; without it the dock shows the ask-an-admin notice.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| Open Skills / CLIs                                                                                                  | `org:read` to load the entitlement, plus `project:read` when Skills is disabled or `skill:read` when enabled | Organization ID and active project ID                                               | The org-level `skills` product feature controls both the page and navigation gate. Standard Admin and Member roles already include `org:read`. Loading or failed feature checks degrade to the disabled Coming Soon surface and its `project:read` gate. Enabled Skills checks use the active project as the `skill:read` selector. Enabling Skills provisions wildcard `skill:read` for Member and wildcard `skill:read`/`skill:write` for Admin when RBAC is already active; disabling Skills leaves those grants intact.                                                                                                                                                                                                                               |
| Open Plugins                                                                                                        | `project:read` OR `project:write`                                                                            | Project ID                                                                          | Page admission is separate from actions: full plugin reads require `org:read`; plugin CRUD, contents/references, and publishing require project-scoped `plugin:write` or the existing `org:admin` alternative. `project:write` does not grant plugin mutations. Skill distribution also requires `skill:read`; assignments and marketplace settings remain `org:admin`-only. Rotating the Observability plugin credential (`plugins.rotateObservabilityCredential`) is `org:admin`, matching the download path that also mints the hooks-scoped ingest key. `plugin:blocked_write` overrides either mutation grant.                                                                                                                                       |
| Open Environments list                                                                                              | `project:read` OR `project:write`                                                                            | Project ID                                                                          | Creating an environment requires `environment:write` (project-scoped); environment card clone actions are `environment:write`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Open an Environment detail page                                                                                     | `project:read`                                                                                               | Project ID                                                                          | Adding, editing, or deleting variables requires `environment:write` (the environment scope family is independent from `project:*` because env values include secrets). The "Fill for MCP Server" action also requires `environment:write`: it prefills placeholder variables through the environment update path. Environment-specific clone checks use `environment:read` for the source and `environment:write` for the destination.                                                                                                                                                                                                                                                                                                                    |
| Open Observe pages: Costs, MCP & Tools Insights                                                                     | `org:admin`                                                                                                  | Organization ID                                                                     | The Observe nav group and command-palette entries stay visible to project members; opening one of these pages as a non-admin renders the page-level "Access restricted" notice.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| Open Agent Sessions                                                                                                 | `project:read`                                                                                               | Active project                                                                      | Lists the caller’s own sessions, sessions produced by agents they own without an owner-reassignment latch, and agent-only sessions of agents they hold `agent:write` on. An explicit `chat:read` grant widens visibility; the server applies this filter before pagination.                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Open Tool Logs                                                                                                      | `project:read`; `log:read` widens it                                                                         | Active project ID                                                                   | The page, its nav entry, its Command K entry, and the links into it (Insights, MCP server overview, gateway activity, Triggers, identity Usage, project guide) are visible to every member. Without `log:read` the server narrows the four `telemetry` log endpoints to the caller's own sessions and the sessions of agents they own, and the page says the view is limited to their own and their agents' activity. `log:read` is not a default for any system role and not implied by `project:*` or `org:admin`; grant it per project through a custom role to see every member's calls.                                                                                                                                                              |
| Open a session's Tool calls view                                                                                    | `log:read` (or owner)                                                                                        | Active project ID                                                                   | In a session detail panel the Tool calls entry follows the same rule as the transcript: the owner of the session, or of the agent that produced it, sees its tool calls without `log:read`; for another member's session the entry and count are hidden and the logs request is never sent. The transcript itself still follows `chat:read` (or owner).                                                                                                                                                                                                                                                                                                                                                                                                   |
| List individual tool calls through Platform MCP (`search_tool_calls`, `list_recent_tool_calls`, `query_mcp_traces`) | `log:read` (or owner for `search_tool_calls` and `list_recent_tool_calls`)                                   | Target project ID                                                                   | `search_tool_calls` and `list_recent_tool_calls` apply the dashboard rule: a member without `log:read` gets their own sessions and the sessions of agents they own; `log:read` on the named project widens it. `query_mcp_traces` still requires `log:read` and visibility of the MCP server. Managed assistant calls also require live `org:admin`, as every assistant platform tool does.                                                                                                                                                                                                                                                                                                                                                               |
| Open the Identities roster (the Employee Enrollment replacement)                                                    | `project:read`                                                                                               | Active project ID                                                                   | The roster reads project telemetry and remains project-scoped.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Open Agent Identity management                                                                                      | Active organization membership; no navigation scope gate                                                     | Organization / owned agent                                                          | The agent-management rollout must be enabled. The API authorizes ownership independently of RBAC and filters the inventory accordingly.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Let an agent use your own connection to a person-sign-in server (agent wizard, key Accounts step, consent)          | Agent ownership or `agent:write`; dashboard discovery also needs `project:read`                              | Selected agent; the server's project                                                | An owner or editor may attach only their own remote sessions and may remove another member's assignment. `agent:authorize` alone permits MCP client authorization and read-only inspection, not attachment or removal. Runtime uses the current credentials of the exact attached session while the lender remains an active member. Reauthentication of that same session preserves access; deletion and a new session row require explicit attachment. The dashboard reads the caller's own candidates, preserves valid assignments during All servers, and names servers without usable connections.                                                                                                                                                   |
| View the Access Hub: trusted platforms, the machines allowed under each, assigned agents                            | `workload:read` OR `workload:write`                                                                          | Unrestricted (organization-wide)                                                    | The trust policy is configured for the organization as a whole, so the grant names no individual resource. Member default so that team members can access the Access Hub in preview deployments and development environments. The organization sidebar shows the Access Hub (under Secure) behind the same gate.                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| Trust, edit or stop trusting a platform; allow, edit, withdraw a machine; set its agent                             | `workload:write`                                                                                             | Unrestricted (organization-wide)                                                    | Allowing a machine is itself the grant of its access, and assigning an agent hands a machine that agent's authority without requiring anything on the agent (decided on AIM-291). Admin system-role default; members need an explicit grant through a custom role. Both tiers share one agent assignment for a subject, so withdrawing a machine removes it only once no admission at either tier still names that subject.                                                                                                                                                                                                                                                                                                                               |
| Connect GitHub Actions jobs to an agent (wizard GitHub Actions setup; Command K "Set up <platform>")                | `workload:write`; caller and agent owner hold `device_agent:sync`, `org:hooks_ingest`                        | Organization-wide; `org:hooks_ingest` names the hook-events project                 | Trusting GitHub and admitting the repository are organization-tier writes. The two agent grants let the job poll for the agent's plugins and send hook events to one project; the wizard checks them with `agents.checkPolicyGrants` before writing anything, and asks an existing agent only for what it lacks. Command K offers "Set up" per catalog platform with a guided setup, in a project, to `workload:write` holders.                                                                                                                                                                                                                                                                                                                           |
| Open MCP Sign-in                                                                                                    | `project:read`                                                                                               | Active project ID                                                                   | The sessions rollout must be enabled. Listing and facets check the project; revocation requires `project:write` on that project. Connection Logs, the Overview and suspected problems show every member's attempts with `mcp:write` on every server of the project or `log:read`, and otherwise only the caller's own attempts with no suspected problems; a server's Clients and Sessions tab also accepts `mcp:write` on that server. The Project Overview's Needs attention card asks for problems only with project-wide `mcp:write` or `log:read`. Support and impersonated sessions outside the demo see the same pages with people hidden and the people and network filters removed.                                                              |
| Create a project MCP sign-in                                                                                        | `project:write`; also `org:admin` beyond the defaults                                                        | Active project ID; organization ID for `org:admin`                                  | Without `org:admin`, a member may create a sign-in with an inactivity timeout of at most 1 week and a maximum of at most 45 days, or no inactivity timeout and a maximum of at most 14 days. Longer limits also need `org:admin`. New sign-ins default to 1 week and 45 days, so setup flows and Platform MCP registration work for members.                                                                                                                                                                                                                                                                                                                                                                                                              |
| Create an organization MCP sign-in                                                                                  | `org:admin`                                                                                                  | Organization ID                                                                     | The organization route requires `org:admin` for every create, whatever the limits.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| Change a project MCP sign-in's session length                                                                       | `project:write` AND `org:admin`                                                                              | Active project ID; organization ID for `org:admin`                                  | `userSessionIssuers.update` checks `project:write`, then `org:admin` when `session_inactivity_timeout_seconds` or `session_duration_hours` changes; other fields need only `project:write`, and resending a stored value is not a change. A new maximum or a longer, removed or first timeout applies to new sign-ins. A shorter timeout applies at the next refresh only to sessions that recorded one; a session signed in with a fixed deadline keeps it. The maximum is an upper bound: people may choose a shorter length at consent.                                                                                                                                                                                                                |
| Change an organization MCP sign-in's session length                                                                 | `org:admin`                                                                                                  | Organization ID                                                                     | The organization route requires `org:admin` for every update. A new maximum or a longer, removed or first timeout applies to new sign-ins. A shorter timeout applies at the next refresh only to sessions that recorded one; a session signed in with a fixed deadline keeps it.                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| Change a project Client's connection limits                                                                         | `project:write` AND `org:admin`                                                                              | Active project ID; organization ID for `org:admin`                                  | `remoteSessionClients.update` checks `project:write`, then `org:admin` when `session_inactivity_timeout_seconds` or `session_maximum_duration_seconds` changes; other fields need only `project:write`. Both limits are optional and at least 1 hour when set. They apply to existing connections: one past a limit is refused and the person reconnects. Raising or removing a limit does not revive a connection it had already ended before the change began; a connection still live then follows the new limits from the change on. A change that cannot tell whether a connection just past its old inactivity timeout was used, or that cannot take the connections within 10 seconds, fails with a retryable "busy" conflict and changes nothing. |
| Edit an organization Client, including its connection limits                                                        | `org:admin`                                                                                                  | Organization ID                                                                     | `organizationRemoteSessionClients.update` requires `org:admin` for every edit, ordinary fields included. Limits work as on a project Client.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| Open an identity detail page                                                                                        | `org:read`                                                                                                   | Organization ID                                                                     | Identity resolution includes organization directory attributes and linked account identifiers. Registered-agent links redirect owners without `org:read` to Agent Identity management. Individual panels apply additional project or admin checks.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| Open an identity's Findings page (listed under Security)                                                            | `org:admin`                                                                                                  | Organization ID; each finding's chat for `chat:read`                                | Same rule as Watchdog evidence cards. The nav entry is hidden without `org:admin`, and `risk.listResults` enforces it on the server. Per row, the clickable session title, the Agent Sessions link, and expanding the row to the flagged message need `chat:read` on that finding's chat; without it the title is plain text and the chat is never requested. Revealing a masked match also needs `chat:read` and is audited.                                                                                                                                                                                                                                                                                                                             |
| Read one employee's Shadow AI detections                                                                            | `project:read`                                                                                               | Active project ID                                                                   | The server validates that the active project belongs to the active organization. The endpoint requires an employee email, canonical-folds linked aliases, and cannot be called without an employee identifier to enumerate organization-wide detections.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| Change a gateway discovery default                                                                                  | `mcp:write`                                                                                                  | Project ID                                                                          | Settings follows the existing gateway update permission. Inspect mode overrides require `mcp:connect` on the gateway and do not change the owner default.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Open a Shadow AI tool onto the users it was detected for                                                            | `org:admin`                                                                                                  | Organization ID                                                                     | The read behind the page names people across the organization, so it is gated at the page level like the Shadow AI inventory tabs it is opened from. The page for a local model offers no access decision, since a local model never reaches the gateway.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Open or summarize an individual agent session transcript (`chat.load`, `chat.summarize`)                            | `chat:read` (or owner)                                                                                       | Chat session                                                                        | Reaching the Agent Sessions list first requires `project:read` (row above). Anyone can always open sessions they own (the session belongs to the caller or an agent they own without a reassignment latch), with no `chat:read` grant. Opening another user's session requires an explicit unrestricted `chat:read` — not a default of any system role, so even admins must be granted it. Both are recorded in the audit log (`chat_session:access`), including a cached summary.                                                                                                                                                                                                                                                                        |
| Search chats or read message context through Platform MCP (`list_chats`, `search_chats`, `read_chat`)               | `chat:read` (or owner; `chat:write` also satisfies it)                                                       | Exact organization and project; chat and optional message                           | External authenticated users only. Admin alone does not grant transcript access. Without `chat:read` the tools follow the Agent Sessions rule: `list_chats` and `search_chats` return the caller's own sessions and the sessions of agents they own, and `read_chat` opens one of those. An explicit unrestricted `chat:read` covers every organization-captured account type. Results are sanitized and chat access is audited.                                                                                                                                                                                                                                                                                                                          |
| Confirm traffic on the Set up Anthropic observability card                                                          | `org:admin` AND (`chat:read` OR own the delivered conversation)                                              | Chat session                                                                        | The setup card itself is page-gated on `org:admin`. The step polls `chat.listChats`, which degrades to the caller's own sessions without `chat:read`. A hook-delivered conversation is attributed to the email Claude reports, so an admin whose Claude account differs from their Speakeasy login sees nothing until they hold `chat:read` — which the Session Auditor role in the row below exists to give them, temporarily.                                                                                                                                                                                                                                                                                                                           |
| Create the Session Auditor role, or add and remove your own membership during setup                                 | `org:admin`                                                                                                  | Organization ID                                                                     | Uses `access.createRole` and `access.updateMemberRoles`, so every write is audited. Creating the role with the caller already on it emits `access_role:create` alone — `assignMembersToRoleTx` runs inside role creation and logs no event of its own; assigning a role that already exists, and the later removal, each emit `access_member:update_role`. Directory-synced organizations create the role but cannot self-assign: membership is mapped from a directory group in Identity → SCIM → Configure, because a local assignment is replaced on the next membership reconciliation.                                                                                                                                                               |
| Pin or unpin an agent session (`chat.setPinned`)                                                                    | `chat:read` (or owner)                                                                                       | Chat session                                                                        | Pinning is a shared project bookmark, not a destructive mutation of the transcript. Anyone who can open a session can pin it. Members without `chat:read` can still pin sessions they own.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| Rename, delete, or submit feedback on an agent session                                                              | `chat:write` (or owner)                                                                                      | Chat session                                                                        | Deliberately separate from `chat:read` so a session reviewer can read and pin transcripts without being able to destroy one. `chat:write` satisfies `chat:read` by expansion. Anyone can always mutate sessions they own; doing it to another user's session needs an explicit unrestricted `chat:write`, which no system role holds. Deleting a chat that backs a live assistant thread is refused regardless.                                                                                                                                                                                                                                                                                                                                           |
| Open Project Settings                                                                                               | `project:write`                                                                                              | Project ID                                                                          | Settings are treated as project mutation/admin surface.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| View mapped Slack accounts on a person’s Accounts & devices page                                                    | `org:read` to open the identity page; exact caller ID or `org:admin` for the Slack read                      | Organization ID and exact Speakeasy user ID                                         | Requires a browser session and active caller/subject organization memberships. Shared Explore Demo waives only the caller membership check. No email fallback. Employees see only their own mappings, with contact-admin guidance. Admin links open the member table filtered to the membership; corrections require `org:admin`. Inactive people are reviewed through the org table. Mappings grant no extra permissions.                                                                                                                                                                                                                                                                                                                                |
| Open Slack workspaces under Organization Identity                                                                   | `org:admin`                                                                                                  | Organization ID                                                                     | List, begin, callback, disconnect, sync, member reads and mapping decisions independently enforce `org:admin`. Mapping targets must be active same-organization people; mappings grant no permissions. Only browser sessions are accepted; support sessions and API keys cannot manage connections. The shared demo can list connections but cannot begin or complete authorization, disconnect, sync or change mappings.                                                                                                                                                                                                                                                                                                                                 |
| Open Secure pages: Risk Overview, Risk Policies, Approval Requests, Detection Rules                                 | `org:admin`                                                                                                  | Organization ID                                                                     | The dashboard pages are admin-only today. `risk_policy:evaluate` and `risk_policy:bypass` are policy runtime/request-flow scopes, not general dashboard page grants.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| Open Watchdog                                                                                                       | `org:admin`                                                                                                  | Organization ID                                                                     | Both navigation and page admission require organization admin access. The risk signals and analysis status APIs enforce the same scope.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Reveal a finding's plaintext match in Risk Events, Risk Overview, or Watchdog                                       | `chat:read` (or owner of the attributed chat)                                                                | Attributed chat ID; unrestricted for MCP findings with an empty or invalid chat ID  | Page admission remains `org:admin`, but reveal authorization follows the finding's chat attribution. The owner of the attributed session, or of the agent that produced it, may reveal without `chat:read`. Successful plaintext reveals are audited.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| Reveal an MCP finding's full scanned tool-call payload in the risk event drawer                                     | `chat:read`                                                                                                  | Unrestricted                                                                        | The Risk Events page requires `org:admin`; the API itself requires unrestricted `chat:read`, since the payload can hold content from any chat or none. Successful payload reveals are audited.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |

| Open Signals intelligence | `project:read` | Active project ID | Requires the organization's `signals_intelligence` product feature. Disabled or unavailable entitlement checks hide sidebar/command-palette navigation and prevent feature data from mounting; a disabled direct URL redirects to the project overview. |
| Query signal trends, discover reading attributes, or inspect a measured definition | `project:read` | Exact project ID | Analytics RPC uses the active project; Platform MCP authorizes the explicitly named project. Both require `signals_intelligence`, independently of the Explore rollout. Results contain aggregate measurements and sensor-definition context; conversation content retains chat access checks. |
| Analyze cross-session signal patterns and supporting references | `project:read`; underlying chat access for each evidence reference | Exact project and conversation | Both analytics RPC and `find_signal_sessions` use the same aggregate contract. Evidence is a bounded sample filtered through the transcript service's owner/grant, external-user, managed-runtime and support-impersonation checks. OAuth-authenticated Platform members use the same owner/grant boundary as dashboard members. Managed assistants also require live `org:admin` and retain managed-runtime chat checks. Opening a transcript checks access again. |
| Create, edit, or delete signals and sensors | `project:write` | Active project ID | Read-only users can inspect configuration. Mutation controls and submit handlers require write access. The API calls `Require` with the same project scope, subject to `ShouldEnforce`: legacy API-key authentication bypasses grant enforcement and retains producer-key/project authorization. All ten management methods independently require the organization's `signals_intelligence` product feature, including API-key calls. Disabled/missing features return forbidden; lookup errors fail closed. |

## Inspecting your agents' activity

A member who owns an agent can inspect what that agent did without holding `chat:read` or `log:read`. The rule is the one the Agent Sessions list already uses: a member's _own scope_ is their own sessions plus the sessions of the agents they own. Every surface below applies that scope when the caller lacks the project-wide grant, and the grant widens the view to every member's activity. The server applies the scope before pagination; the dashboard never filters on the client.

An agent session is a row in `chats` with `agent_id` set and no human identity. The server writes `agent_id` itself: hooks attribute the sessions they deliver to the agent whose credential sent them, and `/chat/completions` called with an agent credential stores the agent and leaves the user ids empty. A caller cannot claim a session for an agent by sending the id. A session that carries a human identity belongs to that human, even when an agent took part in it.

Which agents count as yours follows the agent-management rule: you are the current owner, the agent is not deleted, and `owner_reassignment_required_at` is empty. That owner rule is shared by every surface. The dashboard chat surfaces (`chat.listChats`, `chat.load`, `chat.summarize`) and guardrail replay (`risk.evaluatePromptGuardrail`), which share the `chat.SessionAccess` transcript gate, additionally admit a member holding `agent:write` on an agent to its agent-only sessions, latched or not; tool logs, session search, risk finding listings and reveal, and the Platform MCP stay owner-only. The surfaces:

| Surface                                                                                                                       | Without the grant                                                                                                                              | With the grant                                   |
| ----------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------ |
| Agent Sessions list and point reads (`chat.listChats`, `chat.load`, `chat.summarize`)                                         | Own sessions, agent-only sessions of owned agents, and agent-only sessions of agents the caller holds `agent:write` on, latched ones included. | `chat:read`: every session in the project.       |
| Tool Logs (`telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.listToolUsageTraces`, `telemetry.listHooksTraces`) | Narrowed to own scope. The page is open to every member and says the view is limited to their own and their agents' activity.                  | `log:read`: every member's calls in the project. |
| Session aggregates (`telemetry.listSessions`)                                                                                 | Aggregates only, no per-session rows.                                                                                                          | `chat:read`: per-session rows.                   |
| Session search (`telemetry.searchChats`)                                                                                      | Narrowed to own scope.                                                                                                                         | `chat:read`: every session in the project.       |
| Platform MCP `list_chats`, `search_chats`, `read_chat`                                                                        | Own sessions and agent-only sessions of owned agents, owner-only: no `agent:write` editor path, latched and deleted agents excluded.           | `chat:read`: every session in the project.       |
| Platform MCP `search_tool_calls`, `list_recent_tool_calls`                                                                    | Same scope as Tool Logs.                                                                                                                       | `log:read`: every member's calls in the project. |
| Risk finding unmask and reveal                                                                                                | The owner of the attributed session or the owner of the agent that produced it may reveal the finding. `agent:write` on the agent does not.    | `chat:read` on the attributed chat.              |

Not every caller gets the own-scope fallback. API keys, the assistant runtime, and embedded chat-session tokens have no member to scope to, so they keep the plain scope check: they either hold the grant or are refused. Legacy API keys skip RBAC entirely and keep their existing access. The agent itself never reads its own history; `chat:read` and `log:read` are not agent-runtime-safe, and an owner reads through their own session.

For tool logs and session search the decision lives in the authorization engine, not in the telemetry service: `Engine.ResolveReadScope` (`server/internal/authz/read_scope.go`) answers with an explicit read scope, unrestricted when the caller holds the grant or RBAC is off, _own_ (the member id, email and currently owned agents) for a member without it, or the plain denial for every non-member caller. Only `log:read` and `chat:read` allow the fallback. Telemetry and the Platform MCP translate that answer into query predicates (`OwnScopeFor`) and decide nothing themselves. The chat handlers (`chat.listChats`, `chat.load`) and guardrail replay still evaluate ownership in `chat.SessionAccess`, and their rule is deliberately wider in one respect: a member with `agent:write` may also open an agent-only session of an agent they do not own, and the owner-reassignment latch does not block that editor check, while tool logs and session search stay owner-only. The two also differ in grain: a session is the caller's own as a whole when its author or agent matches, whereas tool-log rows are matched one by one, so a human-attributed row inside an agent session is the human's. Folding `SessionAccess` onto `ResolveReadScope` is a follow-up.

### Ownership transfer

When an agent is transferred or reassigned (`agents.transfer`, `agents.reassign`, and the ownership transfer flow in Agent Identity management), the whole history of its sessions, tool logs, and risk findings follows the new owner immediately. There is no cutoff: the new owner sees everything the agent ever did, and the previous owner loses access to all of it. Ownership is looked up at read time from the agent row, so nothing is copied or re-attributed.

A latched agent, one with `owner_reassignment_required_at` set and awaiting reassignment, belongs to nobody through ownership. Its tool logs and session search are reachable only with the project-wide grants, while its agent-only sessions stay open to members holding `agent:write` on it. Once `agent:transfer` hands it to a new owner, the new owner sees all of it. A suspended or revoked agent stays visible to its owner: suspension stops the agent, not the owner's view of what it did. A deleted agent's history is reachable only with the project-wide grants.

## Enforcing RBAC in Code

### Request preparation

Before handlers run, the auth middleware prepares an auth context. RBAC grant loading is handled by `authz.Engine.PrepareContext`. For an eligible request, the engine reads the auth context, builds principal URNs for the user and their organization role, loads the matching rows from `principal_grants`, and stores those grants back on the request context.

Handlers do not query grants directly. Their job is to describe the access they need and ask the engine to enforce it.

### When RBAC is enforced

`authz.Engine.ShouldEnforce` decides whether checks should actually be applied. RBAC is always enforced for authenticated requests, regardless of account tier, as long as the request is not using an API key. The request also needs a session, except for assistant-token requests, which are allowed through this path.

Scope overrides are a special case. In local development, authenticated users can use override headers. In production, only platform admins can. When valid overrides are present, RBAC is enforced so the overridden grant set is what the request experiences.

Agent identity management (the `agents` service, agent API keys, and assigning an agent to a workload) always authorizes from live database grants. There, a valid override only narrows: each `agent:*` check must pass both the live grants and the override, so an override can never widen agent access. The agent roster uses live read grants or ownership for visibility, so narrowing an override keeps registered agents visible while their returned permissions and selected-agent operations are restricted. Ownership is not an RBAC grant, so owners keep managing their own agents under any override. Delegation containment still uses live grants. An override that is not valid is ignored, as it is elsewhere.

RBAC is not currently enforced for API key requests. Unauthenticated contexts are handled as authorization errors by the normal auth path. This may change as the RBAC model expands, especially when API keys move into RBAC.

Because `Require` evaluates no grants for a legacy API key, a handler that changes what `org:admin` gates refuses one itself. `Engine.RequireOrgAdminMutation` requires `org:admin` and then returns 403 to a legacy key. Every write that accepts a key and checks `org:admin` uses it: `access` (roles, role assignments, directory role mappings and review, audiences, challenge resolution), `aiIntegrations`, `deviceIntegrations`, the organization tier of the outbound session issuer, client and session services, `mcpApproval`, `dataExports`, `risk`, `spendRules` and `skillEfficacy`. A handler that checks an organization prerequisite first, such as the WorkOS link, calls `Engine.RefuseLegacyAPIKey` before it so the key still gets the 403. A project-tier write that needs `org:admin` only when it reaches other projects (an organization-level outbound session client, or the bindings of an organization-level inbound session issuer) refuses the key on that branch alone. `workloadIdentities` keeps accepting a legacy key for the project tier of the project it names and refuses it on the organization tier, on device join tokens, and on an agent assignment that a subject admitted outside that project shares, because assignments resolve with no project boundary. Reads that check `org:admin` stay open to a legacy key. `TestOrgAdminChecks_ReachableByAPIKeyAreClassified` in `server/internal/authz` reads every Goa method that accepts an API key and fails when its handler reaches an `org:admin` check without refusing a legacy key, unless `orgAdminChecksOpenToLegacyKeys` lists it with a reason. Use `authz.IsLegacyAPIKey` for a new handler that needs the same refusal under another scope. Principal API keys carry grants and are decided by the scope check alone.

### Add checks at the handler boundary

The normal pattern is to check authorization near the top of a handler, before doing work with side effects.

Project write example:

```go
if err := s.authz.Require(ctx, authz.Check{
	Scope:        authz.ScopeProjectWrite,
	ResourceKind: "",
	ResourceID:   authCtx.ProjectID.String(),
	Dimensions:   nil,
}); err != nil {
	return nil, err
}
```

For most checks, leave `ResourceKind` empty so it is derived from the scope, set `ResourceID` to the concrete resource being protected, and leave `Dimensions` nil. The exception is when the handler intentionally needs a more specific resource kind, such as external MCP, or needs to narrow the check with dimensions.

The engine rejects empty resource IDs and wildcard resource IDs in checks. Wildcards are for grants, not for runtime checks.

### Dimensions

Dimensions are extra selector fields that narrow a check beyond resource kind and resource ID.

Today, dimensions are used for MCP tool calls:

```go
server := authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(toolset.ProjectID))
if err := authzEngine.Require(ctx, server.ToolCall(params.Name, disposition)); err != nil {
	return nil, err
}
```

That check becomes a selector like:

```json
{
  "resource_kind": "mcp",
  "resource_id": "toolset_123",
  "tool": "search_docs",
  "disposition": "read_only",
  "project_id": "project_456"
}
```

MCP disposition values come from tool annotations (`authz.DispositionFromHints`, used for both calling and listing tools) and are normalized to:

```text
read_only
destructive
idempotent
open_world
unannotated
```

A tool with no annotations, or with every hint false, is `unannotated`, a value of its own: a grant with no disposition limit covers it, a grant limited to `read_only` does not, and a rule can allow or block it by name. A tool that says it is both read-only and destructive is `destructive`; calling it logs a warning. A tool whose annotations are unknown, such as one missing from the tool catalog, carries no disposition, so only a grant with no disposition limit covers it.

Only add a dimension when the resource family needs finer-grained grants without creating a new scope for every variation. New dimensions must be explicitly allowed in `authz.ValidateSelector`; otherwise role grants using them will be rejected.

### Selector matching

A grant selector satisfies a check selector when every key constrained by the grant either equals the check value or is the wildcard `*`.

Examples:

Grant:

```json
{
  "resource_kind": "project",
  "resource_id": "*"
}
```

Check:

```json
{
  "resource_kind": "project",
  "resource_id": "018f..."
}
```

Result: allowed.

Grant:

```json
{
  "resource_kind": "mcp",
  "resource_id": "toolset_123",
  "tool": "search_docs"
}
```

Check:

```json
{
  "resource_kind": "mcp",
  "resource_id": "toolset_123",
  "tool": "delete_customer"
}
```

Result: denied.

A grant key the check does not include never matches: absence is not permission. Three checks may leave a key out, each set by how the check is built (`Check.mayOmit` in `server/internal/authz/access.go`):

- a probe (`Check.Probe()`), which asks whether the caller could act on some resource and never gates an action;
- a connection to a server (`authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(projectID)).Connect()`), which names no tool, so a grant limited to some tools or dispositions still lets the caller connect;
- the risk policy audience question (`authz.RiskPolicyEvaluateCheck`), which names no server, so an audience grant limited to a server still places the caller under the policy.

Blocks, auth client checks and `WithStrictSelectorMatch` allow none of them. A `Require` refusal caused only by a missing key is logged as an error naming the key, so a call site that should carry it shows up.

Some resource kinds also require a dimension on every check. `requiredCheckDimensions` in `server/internal/authz/checks.go` lists them, and the engine rejects a check of that kind that omits one, or sets it to `*`, as an invalid check (it fails closed). Today only `mcp` is listed, with `project_id`: an MCP grant can be bounded to one project (`{"resource_kind":"mcp","resource_id":"*","project_id":"<PROJECT_ID>"}`), and a check without the project should be refused as invalid rather than match no project-bounded grant. Build MCP checks with `authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(projectID))`, which always carries the project. Project-level operations use `authz.MCPServers(authz.ProjectIDOf(projectID))`, which names the project as both the resource and the `project_id`.

#### Auth client checks

`mcp:auth` and `mcp:blocked_auth` protect the `mcp_auth_client` resource kind: the outbound identity Speakeasy presents to an MCP server. They have no server dimension, so a block on a shared client applies on every server that uses it. A caller needs `mcp:connect` on the server and `mcp:auth` on the selected client; neither implies the other, except that a delegated policy older than version 5 reads its `mcp:connect` grants as an auth client ceiling (below). Typed serving enforces this check. `Require` denies every auth-client check where the engine does not enforce RBAC, such as for legacy API keys; the mandatory check evaluates them against their own policy (below).

Auth client checks always match strictly, for allows and blocks: a grant key the check does not carry never matches. Build them with `authz.MCPAuthClientCheck`. Every check carries `client_type` and `project_id` (the project of the server using the client); `remote_session` checks also carry `connection_owner` and `upstream_client` (the `remote_session_clients` id the connection uses), and no other type may. Evaluation rejects a check missing any of these. Checks never carry a wildcard, but grant selectors may: a grant may set `upstream_client` with `client_type` omitted, `*`, or `remote_session`, and is rejected with any other concrete type.

`upstream_client` identifies an outbound session client. Combined with `connection_owner` it names one logical connection, one person's connection to that outbound client, across every auth client that shares it. Without an owner it applies to every person's `remote_session` connection through that outbound client. It is optional: a `connection_owner` grant without it applies across every outbound client, and adding it narrows the grant to one.

`connection_owner` accepts a user ID, `*`, or `$represented_user`. The engine binds `$represented_user` once per request from trusted context: the signed-in user, or the user an agent credential acts for, never the agent owner, and never an API key's or assistant token's owner. Embedded chat sessions bind no represented user, so they cannot use a `remote_session` connection. A `remote_session` check is denied unless its owner is that represented user, whatever grants match, so an allow never lets anyone use another user's connection. An agent acting for a user must also pass that user's own policy.

One exception: a connection its owner attached to an agent. Attaching is the owner's consent, so the agent may use that connection whoever issued its key or approved its session. The gateway reads the attachment through the same exact binding lookup token resolution uses, which serves only a live attachment the connection's owner made (`attached_by_subject_id` is the connection's subject), to an active agent, while the owner is still a member. For that one connection the mandatory `mcp:auth` decision binds `$represented_user` to the owner instead of the represented user, and adds the owner's live policy to the policies the check must pass: the credential, the agent, the agent owner and the represented user's own policy still bound which auth clients, projects and outbound clients the agent may use, and any block on the connection still applies. The owner's policy is read on every decision, so detaching, the owner leaving or being deactivated, the owner revoking their `mcp:auth`, an owner block on the agent, and agent suspension all stop use at once. Unattached fallbacks keep the rule above: an agent key with no attachment uses only its issuer's own connection. Workloads represent no user and get no consent (`authz.AttachedConnectionConsent`, `MandatoryAuthorization.WithAttachedConnection`).

Agent managers set which auth clients an agent may use with `mcp:auth` and `mcp:blocked_auth` grants in its policy (`agents.createPolicyGrant`), through the agent's Upstream credentials panel. An allow is contained by the caller's and the owner's authority like any other policy grant; a restriction only withdraws access, so writing one needs no containment check. Splitting a wide allow into narrower ones writes the narrower grants before deleting the wide one, so the agent keeps its access throughout.

A connection owner can also block one agent from their own connection without any authority over the agent (`agents.blockOnConnection`). The server writes the grant itself: principal `agent:<id>`, scope `mcp:blocked_auth`, any `remote_session` client with `upstream_client` set to the connection's outbound session client and `connection_owner` set to the caller. The caller must hold a live connection through that outbound client in the organization, and can name nothing else. `agent_connection_blocks` records the owner's authority: owners list and remove only their own blocks, and agent policy edits refuse to update or delete a grant an owner recorded. If an agent manager already held the identical grant, removing the owner's block leaves that grant in place. The block names a concrete owner, so it never affects the agent acting for another user, and it pins no grant generation, so it survives refresh and reconnect.

Delegated policies keep `$represented_user` symbolic. Without a known represented user, containment accepts it only under a parent grant that is symbolic too or does not pin the owner, and intersecting it with a concrete owner yields no allow. When issuance knows the represented user, a grant pinned to that user's ID is the same owner: it contains the symbolic grant and intersects with it to `$represented_user`, while any other concrete owner yields no allow. A parent restriction pinned to a concrete owner is treated as overlapping a symbolic grant, so it must be carried, unless issuance knows the represented user and it is someone else. An inherited block that overlaps a direct grant on the represented user's connection is overridden rather than carried, as at runtime, once issuance knows the represented user; the principal's own block always remains restrictive. Without a known represented user, the block is carried, which can only narrow.

The new scopes are safe from delegated policy version 5, but credentials are issued at version 4 (`IssuedDelegatedPolicyVersion`) until every server reads version 5, so no credential carries them yet.

Policies older than version 5 are prepared in place at admission (`runtimepolicy.admitStoredPolicy`). They could not name auth clients, and under them connecting to a server meant using its outbound identity, so each `mcp:connect` grant is read with an `mcp:auth` ceiling over every client in that grant's project. A grant on one server that names no project reaches that server's project, and nothing if the server is gone. Only a grant on every server that names no project reaches the whole organization. It is only a ceiling. The live policies of the agent, owner and authorizer must still allow the client. The represented-user binding still limits personal connections to the authorizer's own. For personal `remote_session` connections, a workload can use only the owner connection bound by live admission, subject to its credential ceiling, agent policy, and owner policy. Shared clients do not have a connection owner. Auth client checks name no server: callers pair each with an `mcp:connect` check on the server, and that pairing is what ties the ceiling to it. Stored policies, refresh and session encodings are unchanged, and nothing is re-issued. The mandatory shadow sets `legacy_auth_ceiling=true` when admission derived a ceiling, so coverage resting on it is visible. A personal-connection check with no connection owner, such as an agent session with no attached connection, is refused (`not_granted`, or `unauthenticated` for an anonymous caller), and the shadow records that refusal. An anonymous caller on a public server is admitted to the auth client the server resolved for it on visibility (`source=visibility`), as it is admitted to the server. Credentials derived at admission are built at version 5 and need nothing. Every credential is issued at version 4 until `IssuedDelegatedPolicyVersion` is raised, so this path stays live until no stored row is older than version 5. Raise it only once every server reads version 5 and the agent session, workload and device agent encoders state `mcp:auth` themselves; `TestIssuedPolicyVersionWaitsForAuthClientIssuers` fails until then. Version 4 rows stay readable.

#### API key policies and the mandatory check

A legacy API key is its own principal, `api_key:<api_keys.id>`. Its policy is `mcp:connect` and `mcp:auth` grants, and their blocks, written when the key is created (`keys.create` `policy_grants`, org admin only) and deleted when it is revoked. An `mcp:auth` grant must name its client, and a key represents no user, so it never uses a personal connection. API key grants always match strictly, and no key grant matches an MCP check that lacks a project. A project-bound key's grants must name its project, and a grant on every server must name a project. A key never inherits `user:all`, its creator's roles, or a direct-user override. Audience, assignment and policy APIs neither list nor accept `api_key` principals.

`Engine.AuthorizeMandatory` evaluates `mcp:connect` and `mcp:auth` for any caller, including legacy keys and sessionless callers that `Require` skips. A legacy key is evaluated against its own live policy; every other caller against the policy its request already holds. A caller with no policy, an inactive credential, a key check without a project, or a check outside the key's own project or transport scopes is denied, and the decision says which policy it used and why it denied. `Engine.PrepareMandatory` admits the caller once and `Decide` then evaluates checks for a server's organization with no further I/O; a caller from another organization is denied with `organization_mismatch`.

#### Shadowing the mandatory check

For organizations with the `mandatory-authz-shadow` flag, MCP serving runs the mandatory check beside today's decision and records the comparison. It never changes a response. Covered: hosted and proxied server access (including denials before the RBAC check, such as a caller outside the organization), gateway members and hosted member toolsets, consent inventory, and ID-JAG token issuance. Auth clients the typed resolver chooses are not shadowed: the mandatory check decides them, and its refusals are in the authorization challenge records. User session minting is not covered.

The `mcp.authz.mandatory_shadow` counter is labelled by organization, `surface`, `caller` (`anonymous`, `represented`, `unrepresented`, `cross_org`), `principal` (`anonymous`, `user`, `agent`, `workload`, `api_key`, `assistant`, `chat_session`), today's decision, and the mandatory `outcome` (`allow`, `deny`, `error`), `source`, `reason` and `legacy_auth_ceiling` (`true`, `false`). Disagreements and errors are also logged with the principal, resource and project ids, once per distinct disagreement every ten minutes and at debug level otherwise. Until key policies are provisioned (see below), every legacy key reads `api_key`/`no_policy`, and anonymous callers on public servers read `unauthenticated`; both are expected.

#### Default auth permissions

`mcp:auth` is mandatory, so every organization needs grants that keep today's access working:

- **Personal default.** `user:all` holds `mcp:auth` on `remote_session` clients for `$represented_user`'s own connection: everyone can use their own personal connections and no one else's. Agents get the same grant, on the agent and on roles assigned to agents, because `user:all` is not in an agent's policy. New organizations get the `user:all` grant at creation; reconciling an existing organization never adds it back. An organization whose row a login's membership sync inserts before its WorkOS creation event gets it from that sync, which provisions it as new; the later event finds the row and skips creation.
- **Shared clients.** Every principal that holds `mcp:connect` on a server using a shared client (service account, static credential, pass-through or EMA) gets `mcp:auth` naming each client linked to a server that grant reaches when the run happens, whether it names the server or is a wildcard. It never names a client type, so clients created later and clients of servers the principal cannot reach stay unauthorized, and granting server access later grants no client. These grants are recorded in `auth_permission_provisions`; while the ledger row is not taken over, grant loading marks the grant inferred, and an inferred grant never outranks an inherited block, even though it names one client. An admin writing the same grant takes it over, and it then outranks inherited blocks like any direct grant. Shared client grants wait while any recorded client or link awaits retirement, or an earlier phase failed, so a client's stable id never carries a grant into a later revival.
- **Legacy API keys.** A live key that reaches MCP and has no policy gets `mcp:connect` on every server in its project (or in every existing project, for an organization-wide key) and `mcp:auth` on those servers' shared clients, never EMA clients, since a key represents no user. A key whose live policy is entirely provisioned gets clients recorded since, in the projects it covers. A key holding any grant an admin wrote, or whose provisioned policy was removed, is left alone. Key policies wait until every auth client is recorded (the upstream OAuth migration has nothing left to record and no failed phase or gap), so none is written from an incomplete set of clients.
- **Agent attachments.** An unrevoked attachment of a live agent to its owner's connection becomes `mcp:auth` for the agent on that connection: `upstream_client` is the attached outbound session client and `connection_owner` is the owner, concretely, so the grant covers every auth client sharing that outbound client and never another user's connection. The attachment keeps working until the attachment runtime is retired. An attachment the runtime would no longer serve (no user made it, the attacher no longer owns the agent, the connection is someone else's, the agent is suspended, revoked or waiting for a new owner, its owner is no longer an active member, the connection was removed or authorized again, or its sign-in, project, outbound client or issuer was removed or no longer reaches the attachment's project) or whose outbound client no personal auth client uses yet is reported for remediation by id, never carried over to another user or a broader grant.

The upstream OAuth migration and offline grant backfill are retired. The existing grants and their records in `auth_permission_provisions` remain. An admin writing the same grant takes it over: every explicit grant write (`UpsertPrincipalGrant`, used by role, resource-audience and key policy writes, and agent policy create and update) marks the ledger row as taken over so the grant is no longer treated as inferred. A new explicit write path must do the same. New organizations' personal default is recorded as `creation_default`.

The historical backfill did not cover keys, server links, agents, connect grants, and projects created after it ran. It also did not cover stored delegated policies on agent and workload credentials, demo-org sessions, or anonymous callers on public servers.

Before enabling enforcement, check typed auth coverage and enforcement readiness in the staff dashboard. Review `mcp.authz.mandatory_shadow` outcomes where available. Investigate `no_policy` and unexplained `deny` outcomes and correct missing permissions through the current grant-management paths.

#### Typed upstream authentication

Issuer-gated direct remote and tunneled servers, gateway members, and applicable principal and agent key routes use the typed resolver regardless of organization enrollment. Using a resolved client requires the mandatory `mcp:auth` check; an unavailable check refuses the request. An unmapped, missing, or stale choice asks the caller to reconnect instead of falling back to another client. An explicit, still-valid no-auth choice remains anonymous. Named EMA and header compatibility use only the registration or server headers validated by the resolver, subject to the same permission check.

An authenticated caller from another organization is refused on typed routes before outbound credentials are used and is not retried anonymously. An organization-less caller is evaluated as anonymous, without tenant grants; normal server visibility still applies. Hosted and ordinary ungated admission retain their existing policy. The mandatory server authorization shadow and the outbound issuer-routing rollout are separate. During a rolling deployment, replicas on an older release may still use the previous outbound client resolver. A rollback that must preserve typed-only serving needs a release that already enforces it.

Consent, refresh, and issuance retain their existing organization enrollment. Staff can still record readiness and inspect coverage but cannot disable enforcement to roll serving back. No legacy schema is removed here.

### `Require`

Use `Require` when the caller must satisfy every check passed to it.

Example from toolset cloning:

```go
if err := s.authz.Require(
	ctx,
	authz.Check{Scope: authz.ScopeMCPWrite, ResourceKind: "", ResourceID: authCtx.ProjectID.String(), Dimensions: nil},
	authz.Check{Scope: authz.ScopeMCPRead, ResourceKind: "", ResourceID: originalToolset.ID.String(), Dimensions: nil},
); err != nil {
	return nil, err
}
```

This requires both write access where the clone will be created and read access to the source toolset. That is the right shape for operations that combine multiple resources or multiple permissions. Cloning is not just "read source" and not just "write destination"; it needs both.

### `Either`

Use `Require(ctx, authz.Either(...))` when several scopes are legitimate alternatives and any one of them should authorize the operation. A block on any alternative still refuses the request, unless a direct user grant on the concrete resource outranks it.

For example, a handler reached by either an organization admin or a project writer:

```go
if err := s.authz.Require(ctx, authz.Either(
	authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin(),
	authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
)); err != nil {
	return nil, err
}
```

With org admin granted and a block on project write, this is refused.

Do not use `Either` to avoid deciding what permission an operation needs. Use it only when the alternatives are intentionally equivalent authorization paths.

### `Decide`

Use `Decide` where a "no" is a branch rather than a refusal, such as a list endpoint where the caller may have access to some resources but not all of them. It returns one decision per check, in the order the checks were passed. `AllAllowed` is true when at least one check was passed and every check is allowed, so an empty list of checks gives `AllAllowed: false`.

Example shape:

```go
checks := make([]authz.Check, len(projects))
for i, project := range projects {
	checks[i] = authz.Project(authz.ProjectIDOf(project.ID)).Read()
}

decisions, err := s.authz.Decide(ctx, checks...)
if err != nil {
	return nil, err
}
for i, project := range projects {
	if decisions.Each[i].Allowed {
		entries = append(entries, project)
	}
}
```

A list records one challenge row for the whole call. A branch whose "no" is the expected case, such as showing a member only their own sessions, passes `authz.WithoutChallenges(ctx)` so nothing is recorded.

Use `Decide` when the correct result is "return the subset this caller can see." Use `Require` when the correct result is "deny the whole operation unless the caller can access this resource."

## Choosing the Right Scope in Handlers

Use the narrowest scope that describes the operation. GET and list handlers usually need a `*:read` scope. Mutations usually need `*:write`. Runtime MCP usage needs `mcp:connect`, while role and RBAC management usually need `org:admin`.

A few operations deserve extra thought. Creating a project-owned child resource usually requires `project:write`, even if the child resource has its own read scope. Cloning a toolset needs destination write access and source read access. Calling a private MCP tool should use `mcp:connect`, narrowed by tool and disposition when available. Listing resources should usually use `Decide`, because the correct behavior is often to return the visible subset instead of failing the whole list because one resource is inaccessible.

## Examples

### Example 1: Project reader can view one project

Grant row:

```json
{
  "organization_id": "org_123",
  "principal_urn": "role:organization:00000000-0000-0000-0000-000000000010",
  "scope": "project:read",
  "selectors": {
    "resource_kind": "project",
    "resource_id": "project_a"
  }
}
```

Handler check:

```go
authz.Check{
	Scope:        authz.ScopeProjectRead,
	ResourceKind: "",
	ResourceID:   "project_a",
	Dimensions:   nil,
}
```

Result: allowed.

The scope matches, and the selector matches `project_a`.

### Example 2: Same reader cannot view another project

Grant row:

```json
{
  "principal_urn": "role:organization:00000000-0000-0000-0000-000000000010",
  "scope": "project:read",
  "selectors": {
    "resource_kind": "project",
    "resource_id": "project_a"
  }
}
```

Handler check:

```go
authz.Check{
	Scope:        authz.ScopeProjectRead,
	ResourceKind: "",
	ResourceID:   "project_b",
	Dimensions:   nil,
}
```

Result: denied.

The scope matches, but the selector does not.

### Example 3: Project writer can read the project

Grant row:

```json
{
  "principal_urn": "role:organization:00000000-0000-0000-0000-000000000011",
  "scope": "project:write",
  "selectors": {
    "resource_kind": "project",
    "resource_id": "project_a"
  }
}
```

Handler check:

```go
authz.Check{
	Scope:        authz.ScopeProjectRead,
	ResourceKind: "",
	ResourceID:   "project_a",
	Dimensions:   nil,
}
```

Result: allowed.

`project:write` satisfies `project:read` through scope expansion.

### Example 4: MCP connect grant for one toolset

Grant row:

```json
{
  "principal_urn": "role:organization:00000000-0000-0000-0000-000000000012",
  "scope": "mcp:connect",
  "selectors": {
    "resource_kind": "mcp",
    "resource_id": "toolset_a"
  }
}
```

Handler check:

```go
authz.MCPServer(authz.MCPServerIDFrom("toolset_a"), authz.ProjectIDFrom("project_a")).ToolCall("search_docs", "read_only")
```

Result: allowed.

The grant does not constrain `tool` or `disposition`, so it covers any tool call inside `toolset_a`.

### Example 5: MCP grant for one tool only

Grant row:

```json
{
  "principal_urn": "role:organization:00000000-0000-0000-0000-000000000012",
  "scope": "mcp:connect",
  "selectors": {
    "resource_kind": "mcp",
    "resource_id": "toolset_a",
    "tool": "search_docs"
  }
}
```

Allowed check:

```go
authz.MCPServer(authz.MCPServerIDFrom("toolset_a"), authz.ProjectIDFrom("project_a")).ToolCall("search_docs", "read_only")
```

Denied check:

```go
authz.MCPServer(authz.MCPServerIDFrom("toolset_a"), authz.ProjectIDFrom("project_a")).ToolCall("delete_customer", "destructive")
```

The first check matches the constrained tool. The second does not.

### Example 6: Filtering a project list

Grant rows:

```json
[
  {
    "principal_urn": "role:organization:00000000-0000-0000-0000-000000000010",
    "scope": "project:read",
    "selectors": {
      "resource_kind": "project",
      "resource_id": "project_a"
    }
  },
  {
    "principal_urn": "role:organization:00000000-0000-0000-0000-000000000010",
    "scope": "project:read",
    "selectors": {
      "resource_kind": "project",
      "resource_id": "project_c"
    }
  }
]
```

Candidate projects:

```text
project_a
project_b
project_c
```

Checks passed to `Decide`:

```go
[]authz.Check{
	{Scope: authz.ScopeProjectRead, ResourceID: "project_a", ResourceKind: "", Dimensions: nil},
	{Scope: authz.ScopeProjectRead, ResourceID: "project_b", ResourceKind: "", Dimensions: nil},
	{Scope: authz.ScopeProjectRead, ResourceID: "project_c", ResourceKind: "", Dimensions: nil},
}
```

Result:

```text
project_a
project_c
```

`Decide` marks the checks for `project_a` and `project_c` allowed and `project_b` not allowed. The handler then rebuilds the response from the allowed rows.

## Practical Rules

When adding RBAC to a handler:

1. Decide whether the handler should be all-or-nothing (`Require`) or subset-returning (`Decide`).
2. Choose the narrowest existing scope.
3. Use the concrete resource ID being protected.
4. Add dimensions only when the grant model already supports them or you are deliberately extending it.
5. Add tests for both allowed and denied cases.

When adding a new scope:

1. Confirm a customer needs to assign it independently.
2. Add the scope constant in `authz/scopes.go`.
3. Add scope expansion rules.
4. Update system role defaults if appropriate.
5. Update the access API scope metadata and Goa enums.
6. Regenerate server and SDK code.
7. Update the dashboard scope type mirror.
8. Update tests that assert the full scope list.

When adding a new selector dimension:

1. Add it to the typed ref in the registry (as `ToolCall` carries `tool` and `disposition`) instead of raw maps at call sites.
2. Add the dimension to `allowedSelectorKeys`.
3. Validate allowed values if the dimension has an enum.
4. Update API and dashboard types if the dimension is user-facing.
5. Add allow and deny tests showing how selector matching should behave.

## Final Mental Model

RBAC in Speakeasy is a small set of moving pieces. Scopes define what can be done. Selectors define where a grant applies. Principals receive grants. Handlers create checks. The engine compares the request's grants to the handler's checks.

Keep scopes coarse and customer-meaningful. Use selectors and dimensions for resource-specific narrowing. Put authorization checks close to the handler boundary. Use `Decide` for partial visibility. Treat every new scope as a product contract, not just a code constant.

## Resources

Please refer to the original [RFC](https://www.notion.so/speakeasyapi/RFC-Gram-RBAC-Scope-Permission-Design-319726c497cc8177b7e9dea65a91ff10) which contains the original decision making process during RBAC
planning. Please note that this might be slightly outdated, and this guide should be the actual source of truth.

### Gateway discovery configuration

Every organization can set gateway defaults and per-connection discovery choices. Gateway defaults require project `mcp:write`; Inspect overrides require gateway `mcp:connect`. The organization gateway has no gateway default (it serves Progressive); each connection can choose its mode on the sign-in consent page. Progressive clients use `list_servers`, Direct clients use qualified `server--tool` names, and Code Mode clients use `tools.search`, `tools.describe`, and `tools.call` inside `execute`. A connection approved on the consent page stores its mode, including a gateway default chosen there, and keeps it until it reconnects. Sessions without a stored mode, such as ones approved before modes were stored or minted through the management API without `discovery_mode`, follow the gateway's current default.

Platform MCP's `get_mcp_connection_settings` includes a gateway's discovery mode. During preview, mode changes use the dashboard or management API. The existing Platform MCP address and network mutations remain limited to those settings; an agent-facing mode mutation is deferred until it has its own confirmation and concurrency contract.

Agent connection refresh uses a short-lived, single-use browser attempt bound to the initiating human, agent, issuer, and existing attachment. The OAuth callback records the exact session and grant generation for that attempt. Completion rechecks agent write permission and replaces the attachment atomically only while that generation still matches; cancellation, unrelated sign-ins, and replay cannot attach a connection. The internal begin/complete endpoints intentionally have no Platform MCP tool: they require a validated dashboard session and preserve human browser consent rather than introducing another machine-actor authorization path.
