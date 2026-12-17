---
name: nomenclature
description: "Use when writing or editing anything a customer reads (dashboard copy, toasts, user-facing errors, API descriptions, CLI help, docs, changesets, PR titles), and when naming or renaming anything that travels beyond one file or package: a table, column, package, service, API method or field, event, metric, feature flag, product surface, page, or UI label. Also use for Agent Security, agent-native or agent runtime security positioning, guardrails, intent-based policies, intent alignment or drift, enforcement modes, and policy decisions; when reviewing such a change; or when `mise run lint:brand` fails. Skip it for code-only edits inside one package that reuse existing names."
---

# Nomenclature

Use this skill whenever you write text a customer reads, and whenever you decide what something is called and the name will travel: into the schema, an API, the dashboard, docs, or other packages. Code-only edits inside one package that reuse existing names do not need it; reviews catch old wording there.

Speakeasy has two vocabularies. Pick the one that matches who reads the name, then read its file.

| Term                 | Who reads it                                                                                            | Read                     |
| -------------------- | ------------------------------------------------------------------------------------------------------- | ------------------------ |
| Product nomenclature | Customers: dashboard copy, toasts, user-facing errors, changesets, customer docs, API reference text    | [product.md](product.md) |
| System nomenclature  | Engineers: identifiers, tables, packages, comments, log messages, internal errors, design docs, PR text | [system.md](system.md)   |

Both apply to names you add. Fix old wording in any line of prose you edit. Existing schema, package, API, and generated names stay as they are until a dedicated rename.
