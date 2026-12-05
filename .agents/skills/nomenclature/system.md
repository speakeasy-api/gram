# System nomenclature

System nomenclature is the vocabulary engineers read: identifiers, comments, log messages, internal errors, design docs, and PR text. Customer-facing text uses [product nomenclature](product.md) instead.

## Authentication direction

Name an authentication direction relative to Speakeasy, with one word pair: **inbound** and **outbound**.

- **Inbound**: a client (an MCP client, agent, or person) signs in to Speakeasy. The product calls this MCP Sign-in.
- **Outbound**: Speakeasy gets credentials for a protected resource behind an MCP server, such as a remote MCP server, on a user's or agent's behalf: a token from its authorization server, or a static credential. The product calls the servers that issue those tokens Authorization Servers, and what Speakeasy presents Credentials.

Do not introduce another pair for these directions. In particular, do not write user/remote, upstream/downstream, or ingress/egress to mean inbound/outbound. Short forms such as `outboundIssuer` or `inboundClient` are fine in code.

| Concept                                        | System term             | Not                                                                             | Existing schema and code name (kept)                                             |
| ---------------------------------------------- | ----------------------- | ------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| What a client signs in to                      | inbound session issuer  | user session issuer, downstream issuer, ingress issuer                          | `user_session_issuers`, `usersessions`                                           |
| A client registered with that issuer           | inbound session client  | user session client                                                             | `user_session_clients`, `user_session_issuer_cimd_clients`                       |
| A client's session with Speakeasy              | inbound session         | user session, ingress session                                                   | `user_sessions`                                                                  |
| The authorization server Speakeasy signs in to | outbound session issuer | remote session issuer, upstream issuer, egress issuer, Remote Identity Provider | `remote_session_issuers`                                                         |
| Speakeasy's OAuth client at that server        | outbound session client | remote session client, upstream OAuth client                                    | `remote_session_clients`, `mcp_server_remote_session_clients`, `upstreamclients` |
| Speakeasy's session at that server             | outbound session        | remote session, egress session                                                  | `remote_sessions`                                                                |
| Tokens Speakeasy holds for that server         | outbound credentials    | upstream tokens, upstream credentials                                           | `upstreamtokens`                                                                 |

A `remote_session_issuers` record can also play an inbound role: an identity provider that a user session issuer trusts for inbound EMA becomes an `InboundEMAIdentityProvider`. Name the record by the role it plays in your code, not by its table: outbound session issuer when Speakeasy signs in to it, and inbound identity provider when Speakeasy trusts it to vouch for a client.

Names that already say inbound or outbound, such as `InboundEMAIdentityProvider`, already follow this rule.

## Existing names

Tables, columns, packages, Goa services, generated code, API fields, and audit event names keep their current names until a dedicated rename changes them. Renaming any of them is a migration or a breaking API change, not a wording fix. Keep using them where they are the interface, for example a `repo.GetRemoteSessionIssuerByID` call or a `user_session_issuer_id` column, and do not wrap them just to rename them.

Prose is different: when you edit a comment, log message, or doc line that uses an old term, fix the term in that line.

In new code:

- Name new identifiers, functions, variables, log messages, comments, and docs with inbound or outbound.
- A new column on a table whose name already sets the direction leaves the direction out: `idle_timeout_seconds` on `user_session_issuers`, not `inbound_idle_timeout_seconds` or `ingress_idle_timeout_seconds`. Elsewhere, prefix it with `inbound_` or `outbound_`.
- A new field that carries a kept column or API field one to one keeps that name: a `UserSessionIssuerID` field mapped from `user_session_issuer_id` stays as it is. Use inbound or outbound for new concepts, not for mirrors of kept names.
- Do not mix pairs inside one name, such as `outboundUserSession`.

```go
// Good: the variable says the direction; the query keeps its schema name.
outboundIssuer, err := repo.New(s.db).GetRemoteSessionIssuerByID(ctx, issuerParams)

// Bad: a new name that introduces another word pair.
egressIssuer, err := repo.New(s.db).GetRemoteSessionIssuerByID(ctx, issuerParams)
```

## In scope or not

The test: text about sign-in, OAuth, tokens, clients, or sessions is in scope. Text about network traffic, ports, load balancers, or byte counts is not.

Out of scope, leave alone:

- Network ingress and egress: Kubernetes Ingress, private network ingress (`netingress`, `networkingress`), egress policies, and ingress or egress byte meters.
- Telemetry ingestion types such as `InboundLogRecord` and `InboundSpan`.
- Git upstreams, and "upstream" for the server an MCP request is proxied to when the text is about transport rather than sign-in (`upstreamURL`).
- "Remote MCP server", which names a kind of MCP server (one hosted outside Speakeasy), not a direction.
- Words that only describe a person, such as "user" in "user-facing".

## Reviewing

Flag added or edited engineer-facing text that names an authentication direction with any pair other than inbound/outbound. Do not flag existing schema, package, API, or generated names, fields that mirror them, an old term quoted as the thing being renamed or retired ("rename ingress session expiry to inbound"), or the out-of-scope uses above.

Before suggesting a rewrite, confirm which direction the text actually means. Old text sometimes uses the wrong direction as well as the wrong word: "egress sessions expire when idle" may really be about inbound sessions.

The scope test is a guide, not a filter. When text uses one of the replaced words for something that is not an authentication direction, do not rewrite it and do not pass over it: raise it with the author as a naming collision. For example, the Device Agent setup calls Claude Code sessions on shared VMs "Remote sessions", which a reader can confuse with outbound sessions.
