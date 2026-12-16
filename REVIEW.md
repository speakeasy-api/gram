# Code Review Guidelines

This document consolidates the project's coding conventions and review rules so automated reviewers (e.g. Devin Review) have full context without needing to traverse skill files.

## Project Structure

- `server/` — Go backend (Goa HTTP-RPC API, Temporal workflows)
- `client/dashboard/` — React frontend (TypeScript, Tailwind, Moonshine design system)
- `functions/` — Serverless function runner
- `cli/` — CLI for Speakeasy
- `server/database/schema.sql` — DDL-only schema definition
- `server/migrations/` — Atlas-generated migration files (never hand-edit)
- `server/design/` — Goa API design files
- `server/gen/` — Generated code (DO NOT EDIT)
- `server/internal/*/repo/` — SQLc-generated code (DO NOT EDIT)

## Nomenclature

Every change must follow the nomenclature in `.agents/skills/nomenclature/` (`SKILL.md` routes to each vocabulary). Flag added or edited text, identifiers, comments, docs, changesets, and PR titles that break it. Do not flag existing schema, package, API, or generated names, fields that mirror them, or an old name quoted as the thing being renamed.

### Product Nomenclature

Names customers see, in dashboard copy, toasts, user-facing errors, changesets, customer docs, and API reference text (Goa descriptions, OpenAPI, SDK docs, CLI help). Full rule: `.agents/skills/nomenclature/product.md`.

- The product is called Speakeasy, not Gram. Flag any new "Gram" in user-facing text, error messages, comments, docs, or changesets. `mise run lint:brand` enforces this on added lines. <!-- brand-ok: states the naming rule -->
- Still allowed until their own renames land: HTTP headers (`Gram-Key`, `X-Gram-*`), `GRAM_*` environment variables, import lines, and code uses of the SDK/Functions `Gram` class in code files. Lowercase `gram` (package names, URLs) is not checked. Other intentional uses need a `brand-ok: <reason>` comment on the line.
- A client signing in to Speakeasy is **MCP Sign-in**. Where Speakeasy signs in on a user's behalf is **Authorization Servers** ("an Authorization Server" for one). Flag "Remote Identity Provider" used as a current name (it is retired; quoting it to explain the rename is fine) and system terms such as "user session issuer" or "outbound session client" in customer-facing text.

### System Nomenclature

Vocabulary for identifiers, comments, log messages, internal errors, and engineering docs. Full rule and glossary: `.agents/skills/nomenclature/system.md`.

- Name an authentication direction relative to Speakeasy as **inbound** (a client signs in to Speakeasy) or **outbound** (Speakeasy signs in to a server on a user's behalf). Flag user/remote, upstream/downstream, or ingress/egress used for these directions.
- Existing schema and package names (`user_session_issuers`, `remote_session_issuers`, `remote_session_clients`, `upstreamtokens`, and so on) stay until a dedicated rename. Do not flag network ingress/egress, telemetry ingestion types such as `InboundLogRecord`, git upstreams, "upstream" for the server a request is proxied to, or "remote MCP server". When a replaced word names something other than an authentication direction (Device Agent's "Remote sessions" are Claude Code sessions on shared VMs), raise the collision with the author rather than rewriting it or letting it pass.

---

## Go (server/, functions/, cli/)

### General

- Go 1.25+ features are permitted.
- Prefer the standard library over third-party dependencies.
- Avoid editing files with a "DO NOT EDIT" comment.
- Leave NO todos, placeholders, or missing pieces.
- Avoid shallow one-line wrapper helpers that are only used once — inline them.

### Error Handling

- Use concise, unique `fmt.Errorf` wraps. No "failed to" prefix, no generic language:

```go
// Bad: "failed to save user: %w" or "run database query: %w"
// Good: "save user: %w"
return fmt.Errorf("save user: %w", err)
```

- In HTTP handlers, use the `oops` package for user-facing error mapping:

```go
return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
```

### Logging

- Always use `slog` context-aware methods: `DebugContext`, `InfoContext`, `WarnContext`, `ErrorContext`.
- Always include errors via `attr.SlogError(err)` from `server/internal/attr/conventions.go`.
- Never use bare `logger.Error(...)` without context.
- Use logging attributes from `server/internal/attr/conventions.go` — never ad-hoc string keys like `"user_id", userID`.
- Don't spam info-level logs. Focus on errors where appropriate.

### Dependency Injection

- Store dependencies on service structs via constructor-based injection.
- Do NOT hide dependencies in session manager state.
- Do NOT store `repo.Queries` on service structs for new services — inject `*pgxpool.Pool` and call `repo.New(s.db)` in handler methods.

### Third-Party Clients

- Constructors must always return a usable implementation (never nil).
- Provide a stub for local dev; choose real vs stub in `deps.go` based on environment.
- Do NOT expose vendor request/response types — define our own types at the boundary.

### Auth Context

- Assume `ActiveOrganisationID` is always present on `authctx`. Do NOT add defensive empty checks.

### Deferred Cleanup

- Never use bare `defer resource.Close()`.
- Use `o11y.LogDefer(ctx, logger, func() error { ... })` when the error matters.
- Use `o11y.NoLogDefer(func() error { ... })` when the error is inconsequential (tx rollbacks, resp body closes).

### Conversion Utilities

- Use `server/internal/conv` for pointer helpers, ternary expressions, and pgtype conversions. Do NOT reimplement inline.

### Struct Literals

- The `exhaustruct` linter requires all struct fields to be set. When adding fields to a type, update ALL call sites.

### Testing

- Use `require` from `github.com/stretchr/testify/require` exclusively for assertions.
- Use `t.Context()` instead of `context.Background()` (except inside `t.Cleanup` callbacks).
- Avoid `t.Run` subtests — prefer separate test functions.
- Never write bare SQL in tests. Use SQLc queries or service-level helpers.
- Use `testenv.NewLogger(t)`, `testenv.NewTracerProvider(t)`, `testenv.NewMeterProvider(t)` — not inline `slog.New(slog.DiscardHandler)`.
- Use `testify/mock` for mocking third-party integrations.

### Goa API Design

- Service/method names: camelCase. DSL types: PascalCase. Package names: lowercase no separators.
- Read methods: `GET`. Mutations: `POST`. Deletes with only id param: `DELETE`.
- Every method needs three OpenAPI meta keys: `operationId`, `x-speakeasy-name-override`, `x-speakeasy-react-hook`.
- Handlers never return `repo` types — always pass through `mv.Build<Subject>View(...)`.

### RBAC Enforcement

- Every mutating handler must call `s.authz.Require(ctx, authz.Check{...})` before database work.
- Use `RequireAny` only when a handler legitimately satisfies multiple equivalent scopes.
- Use `authz.Filter` for list endpoints — never a per-item `Require` loop.
- Adding a scope requires updates in 6+ places (see skill for checklist).

### Audit Logging

- Every mutation on a project/org-scoped resource must produce an audit entry per affected row.
- Audit writes go inside the same `dbtx` as the mutation — atomicity is non-negotiable.
- Cascading soft-deletes must emit per-row audit entries for each affected child.
- Treat audit-log failures as `oops.CodeUnexpected` — if it fails, fail the request.

### Platform MCP Product Surface

Treat `server/internal/platformmcp/` as a first-party product surface. For changes to backend APIs, dashboard workflows, permissions, or user-facing capabilities:

- Require the implementation or review to record the outcome (update, add, or intentionally omit), target resource, actor, existing-tool comparison, rationale, and success evidence. A new endpoint does not automatically need a tool, but a useful repeatable administrator/member outcome must not be silently omitted.
- Flag existing tools whose names, descriptions, schemas, results, next actions, authorization, discovery scopes, audiences, or behavior are stale relative to the changed product contract.
- Flag new Platform MCP tools that merely mirror implementation endpoints instead of representing a bounded user outcome.
- For mutations, verify explicit target selection, confirmation, idempotency/concurrency controls, audit logging, and post-change verification match the dashboard/API workflow.
- Verify external-client and managed-assistant audiences were considered separately. Assistant tools must work under assistant identity and exact-project scoping without an external OAuth connection.
- Verify unavailable dependencies produce the intended stable, readable contract rather than silently removing a tool.
- If tool names or multi-tool workflows change, verify server instructions and shipped skills under `server/internal/plugins/platform_mcp_skills/` remain accurate.
- For the external endpoint, verify connection-time live organization membership separately from per-tool RBAC and expect tests for both boundaries.
- Expect focused tests for schemas, authorization/discovery, audience admission, unavailable behavior, mutation safety, and sensitive-data boundaries as applicable.

Follow `.agents/skills/maintaining-platform-mcp/SKILL.md` for the implementation and review checklist. Use `.agents/skills/authoring-platform-mcp-skills/SKILL.md` when shipped Platform MCP workflows change.

### Demo Seed Coverage

The demo seed (`server/internal/demoseed/`) populates the shared demo org (`app.getgram.ai/explore-demo`) and every developer's local org. A feature that ships without seed data shows an empty page in both. Follow `.agents/skills/gram-demo-seed/SKILL.md`:

- When a change introduces or reshapes data a dashboard page renders, expect a seed change in the same PR. Signals: a new table or entity kind, a column or field a page reads, a new telemetry dimension or ClickHouse attribute, or a new page or tab backed by new data.
- Check that the seed change covers this feature's data; an unrelated seed edit is not coverage. If it is missing, flag it on the feature code and name the affected page and the rows, fields, or facets it will be missing. Accept an explicit, justified exclusion in the PR description.
- Do not flag internal-only or admin-only data, backend plumbing no page renders, cosmetic UI changes, renames, or data the existing seed already covers.
- When the seed changes, check that ids, users and emails come from `demoseed.Spec`, that nothing hardcodes a demo identifier, and that `seed/demo/PAGES.md` is updated.

### MCP Catalogue Setup Guide Links

A catalogue entry (`server/internal/mcpregistry/catalogue/entries/`) and its setup guide in `speakeasy-api/mcp-setup-docs` are usually separate PRs that ship together, the guide PR first. The entry's `documentationUrl` is `https://www.speakeasy.com/docs/ai-control-plane/guides/<slug>`, which returns 404 until the guide PR merges and the docs site rebuilds. See `.agents/skills/authoring-catalogue-entries/SKILL.md` step 8.

- Do not report a 404 on that URL when the PR description links an `mcp-setup-docs` PR that adds `guides/<slug>/` and is open, or merged within the last hour while the docs site rebuilds. Review the guide in that PR instead of the live URL.
- Compare the whole `documentationUrl` with the URL for the linked guide's directory, not just the slug: a wrong host or path stays broken after the guide publishes.
- Do flag it when no guide PR is linked and the URL 404s, when the URL doesn't match the linked guide's directory, when the linked guide PR closed without merging, or when the guide PR merged more than an hour ago and the URL still 404s.
- The `mcp-setup-docs/go` version in `go.mod` is bumped automatically on release. A catalogue PR does not need to wait for it.

---

## PostgreSQL / Database

### Schema Design

- All tables must have `project_id` (non-nullable, FK to `projects`).
- All tables must have `created_at` and `updated_at` columns with `clock_timestamp()` defaults.
- Prefer soft deletes with `deleted_at` + computed `deleted` column over `DELETE FROM`.
- All foreign key constraints must specify `ON DELETE SET NULL`.
- Use `snake_case` for identifiers, plural nouns for table names.
- Constraint naming: `{tablename}_{columnname(s)}_{suffix}` (key/fkey/idx/check/excl/seq).
- `server/database/schema.sql` is DDL only — no `DO`, `ALTER`, or procedural blocks.

### Backwards Compatibility

Never in a single migration:

- Add a non-nullable column to an existing table.
- Remove or rename a column.
- Change a column's data type or meaning.
- Add unique constraints without considering existing data.

Instead: add nullable columns, deprecate by making nullable, use expand-contract.

### Message Bodies

- The body of a chat message is `content`, `content_raw`, `tool_calls`, `tool_outcome_notes`, `tool_call_summaries` and `storage_error` on `chat_messages`. Projects with encrypted transcripts keep a copy in `chat_message_transcripts`.
- Change the body of an existing message only through `transcriptstore.Transcripts.UpdateChatMessage`. It does not open a transaction: the caller calls `Prepare` before `BEGIN`, passes its transaction, and rolls back on error, so every copy changes together. Flag any new SQL (sqlc query or raw string) that updates these columns elsewhere.
- Read bodies through `transcriptstore.Transcripts`, and insert messages through the chat message writer, which seals them. Flag any new insert of these columns (sqlc query or raw `INSERT INTO chat_messages`) outside that writer and the demo seed. The `noplaintexttranscriptread` glint rule enforces all three; flag new entries in its allowlists that lack a checkable reason.

### SQLc Queries

- All queries live in `**/queries.sql` files.
- Every query MUST be scoped to a `project_id`.
- Use descriptive names.
- Never write bare SQL inline in application code — if a query doesn't exist, add it to SQLc.

### Migrations

- Migrations ship in their own PR. No app code alongside.
- Migration files and `atlas.sum` are produced only by `mise db:diff`. Never hand-edit.
- Follow expand-contract. Never drop a column in the same migration that adds others.
- Never run agents against dev or prod databases. Local only.

---

## ClickHouse (server/internal/telemetry/)

- Squirrel query builder is ONLY permitted for ClickHouse queries in the telemetry package.
- Do NOT use squirrel for PostgreSQL queries — those must use SQLc.
- Use pagination helpers from `pagination.go`.

---

## React Frontend (client/dashboard/)

### General

- Use `pnpm` package manager.
- Use `@gram/sdk` for server interactions.
- Use `@tanstack/react-query` for data fetching — never manual `useEffect`/`useState` for server state.
- When invalidating React Query caches, invalidate ALL relevant query keys (different hooks may use different prefixes).

### Command K Discoverability

For dashboard changes to pages/navigation, named resource lists/details, names, permissions, feature gates, or Command K search candidates/ranking/registration, follow `.agents/skills/maintaining-command-palette/SKILL.md`:

- Check page actions and individual resource candidates separately. A sidebar entry, overview route, or Recently Visited entry does not make named resources searchable. Inspect existing sources and `useLauncherCandidates` registration even when palette files are absent from the diff.
- Flag concrete omissions or stale names/aliases, destinations, pagination/search coverage, tenant-scoped keys, access/product/session gates, closed-palette fetching, failure handling, and identity privacy. Attach findings to the changed feature and describe the failed search.
- Expect coverage or a justified exclusion and focused test evidence. Do not demand indexing secrets, high-volume telemetry/events/logs, transient dialogs, legacy redirects, or internal/admin-only operations not intended for this launcher. Do not require new candidates for cosmetic/field-only changes or flag unrelated pre-existing debt.

### Component Structure

- Check `client/dashboard/src/components/` before writing any UI element. Reuse what exists.
- If the same Tailwind className appears on 3+ elements, extract to a component, `cva` variant, or named const.
- No copy-pasted JSX blocks — extract a parameterized component at 3 occurrences.
- No IIFEs in JSX. Extract to a named sub-component or variable.
- Components past ~150 lines of JSX are doing too much — break up.

### Performance Patterns

- Hoist `new RegExp()` into `useMemo` — never create inside render callbacks.
- Wrap search queries with `useDeferredValue` before expensive `useMemo` computations.
- Derive state during render, not via `useEffect` (prevents stale-value flash).
- Reset navigation state (currentIndex) when underlying data changes.

### Tooltip Usage

- `App.tsx` has a global `TooltipProvider`. NEVER add another `TooltipProvider` inside a component.
- Use `<Tooltip>`, `<TooltipTrigger>`, `<TooltipContent>` directly — they inherit the global provider.

### Styling

- ALWAYS use the design system components in `@/components/ui` and their token-based utilities.
- NEVER use hardcoded Tailwind colors like `bg-neutral-100`, `border-gray-200`, `text-gray-500`.

### RBAC in the Dashboard

- Use `<RequireScope>` component for rendering gates (page/section/component levels).
- Use `useRBAC()` hook for imperative scope checks.
- The `Scope` type comes from `client/dashboard/src/pages/access/types.ts` — must stay in lockstep with server.

---

## Git & PR Conventions

- Commit messages: concise, focus on "why" not "what". Use conventional prefixes (feat, fix, refactor, docs, test, chore).
- Keep commits atomic — one logical change per commit.
- Migrations ship in their own PR, separate from app code.
- Changesets (`.changeset/<slug>.md`) required for server/dashboard/SDK changes.
