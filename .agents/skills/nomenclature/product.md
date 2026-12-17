# Product nomenclature

Product nomenclature is the set of names customers see. Use it in anything a customer reads: dashboard copy, toasts, user-facing errors, changesets, customer docs, and API reference text (Goa `Description` strings, OpenAPI, SDK docs, CLI help).

## Names

| Name                      | What it names                                                                                                                                                             | Not                                             |
| ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------- |
| **Speakeasy**             | The brand                                                                                                                                                                 | Gram <!-- brand-ok: names the retired name -->  |
| **MCP Sign-in**           | How a client (an MCP client, agent, or person) signs in to Speakeasy: the inbound direction in [system.md](system.md)                                                     | user session issuer                             |
| **Authorization Servers** | Where Speakeasy gets tokens for a protected resource on a user's or agent's behalf: the outbound direction in [system.md](system.md)                                      | Remote Identity Provider, remote session issuer |
| **MCP Sessions**          | A client's sessions with Speakeasy, started through MCP Sign-in                                                                                                           | User sessions                                   |
| **Credentials**           | What Speakeasy presents to a protected resource, such as a remote MCP server, on a user's or agent's behalf: a token from an Authorization Server, or a static credential | Upstream credentials                            |

- Write **MCP Sign-in** in titles and navigation, as the dashboard does, and "MCP sign-in" in running text.
- Write **Authorization Servers** for the page or section, and "an Authorization Server" for one of them. The page shows an outbound session issuer and its clients together as one Authorization Server.
- "Remote Identity Provider" is a retired name for an Authorization Server. Replace it wherever you touch it.
- Write **MCP Sessions** and **Credentials** in titles and navigation, and "MCP sessions" and "credentials" in running text.
- Customer copy never says "upstream" or "downstream". Say what the thing is instead: the Authorization Server, the protected resource behind the MCP server, or the MCP server itself.
- Speakeasy's own MCP servers are protected resources too: MCP clients sign in to them through MCP sign-in. Write "protected resource" only where the sentence already says which side it is on.
- The OAuth client Speakeasy registers at an Authorization Server is a **Client**, as the Authorization Servers page labels it (**Clients**, **Add Client**, **New Client**). In walkthroughs, use the exact control labels.
- When the product has no name for something, describe it in plain words. Do not put a system term such as "outbound session client" in customer copy.

## Agent Security

Use these definitions in product copy, marketing, demos, and API descriptions. **Agent Security is the product; intent-based policies are one feature, not the product name.** Leave room for other security capabilities.

### Product and positioning

| Term                       | Meaning                                                                                                                                |
| -------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| **Agent Security**         | The security product.                                                                                                                  |
| **Agent-native security**  | Our positioning: security designed around the unique behavior, autonomy, and risks of AI agents.                                       |
| **Agent runtime security** | The industry category focused on governing agent actions as they happen. Use the keyword **runtime** in marketing materials and demos. |

Capitalize **Agent Security** as a product name. Use **agent-native security**, **agent runtime security**, and **intent-based policy** in running text; use sentence/title capitalization where appropriate. Do not substitute the positioning or category for the product name.

### Core concepts

| Term                         | Definition                                                                                                                                                                       |
| ---------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Action**                   | An operation an agent proposes to perform, such as a tool call, API request, or shell command.                                                                                   |
| **Guardrail**                | A reusable security control that evaluates agent behavior for a particular risk.                                                                                                 |
| **Policy**                   | A configuration that determines which guardrails apply, to whom, under what conditions, and with what enforcement behavior.                                                      |
| **Intent-based policy**      | A policy that evaluates whether an agent's proposed action is consistent with the user's authorized task, the surrounding context, and the organization's security requirements. |
| **Intent**                   | The objective the agent has been authorized to accomplish.                                                                                                                       |
| **Session context**          | The instructions, previous actions, results, and other relevant information available when evaluating an action.                                                                 |
| **Intent alignment / drift** | How closely an agent's actions follow its authorized objective and how they diverge from it over time.                                                                           |
| **Enforcement mode**         | Whether a policy observes or enforces.                                                                                                                                           |
| **Policy decision**          | The outcome of evaluating an action, e.g. allow, block, clarify, or require approval.                                                                                            |

### Example and copy checks

A user asks an agent to investigate a production incident. The agent attempts to roll back a deployment:

- **Intent:** Investigate the incident.
- **Action:** Roll back the deployment.
- **Guardrail:** Intent alignment.
- **Policy:** Require approval for production changes outside the authorized task.
- **Policy decision:** Require approval.

This is a conceptual example, not a claim that every integration supports approval.

- A guardrail evaluates a risk; a policy configures how controls apply. Do not describe them as interchangeable objects.
- Intent is the authorized objective, not whatever the agent predicts or wants to do next. Use session context to evaluate alignment; do not present it as authorization for unrelated actions.
- Observation is an enforcement mode, not an allow decision. Keep mode labels distinct from evaluation outcomes.
- Describe only supported behavior on each surface. The decision vocabulary is not a promise that every integration supports clarification or approval. Preserve exact existing mode/control labels in walkthroughs and actual decision values in API contracts.
- Update prose, not existing schema, route, package, API, or generated identifiers. A terminology pass does not authorize a contract rename.

## Speakeasy, not Gram <!-- brand-ok: names the rule -->

`mise run lint:brand` (pre-commit hook and CI) fails on added lines that say "Gram". Still allowed until their own renames land: <!-- brand-ok: states the rule -->

- HTTP headers (`Gram-Key`, `X-Gram-*`). <!-- brand-ok: lists the exceptions -->
- `GRAM_*` environment variables.
- Import lines, and code uses of the SDK `Gram` class in code files. <!-- brand-ok: lists the exceptions -->
- Lowercase `gram` (package names, URLs), which the lint does not check.

For any other intentional use, put `brand-ok: <reason>` on the line.

## Reviewing

Flag customer-facing text that uses a retired name as a current name, a system term, or an internal name where a product name exists. Do not flag an old name quoted to explain a rename or retirement ("Remote Identity Providers are now Authorization Servers").
