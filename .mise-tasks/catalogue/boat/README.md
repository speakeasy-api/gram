# Catalogue screenshots in Boat

Run these tasks **only in a new disposable Linux Boat guest** (`boat new --no-env --no-snapshots`). The caller handles authenticated checkout and verifies the intended revision. Do not copy a developer's config, keys, caches or database volumes. Use the standard guest with system Chrome, Docker Compose, Go, passwordless sudo for local TLS setup, and a verified `mise` on PATH. Review and trust the checkout before running its tasks.

```bash
# From the repository root. Don't auto-install unrelated tools such as Atlas.
export MISE_AUTO_INSTALL=false
mise run catalogue:boat:init
mise run catalogue:boat:capture --entry com.github/mcp --step 'Enter app credentials'
```

Run `init` once, **after** making the catalogue changes to test. It builds the API and local IDP, generates guest keys, starts dedicated containers and loads `server/database/schema.sql` into empty PostgreSQL. ClickHouse uses `golang-migrate`. Neither database follows the normal Atlas migration history. Never reuse these volumes for development or run normal migration, seed, wake or reset tasks against them.

The seed and IDP use the same synthetic Git identity without writing Git configuration. Both Docker and Compose use `/var/run/docker.sock`. Readiness checks connect through the published PostgreSQL and ClickHouse ports.

- `mise run catalogue:boat:resume` starts missing services using the original binaries and containers. It checks Go sources and embedded inputs (including catalogue and seed data), binaries, configuration, schema inputs, mounts, IDP database identity and seed counts. It only reuses application listeners owned by this stack. For changed inputs, missing databases or partial initialisation, use a new guest.
- `capture` runs `resume`, signs in locally in a new sandboxed Chrome session and adds the guided entry to the seeded default project. It selects an endpoint if prompted, skips Guardrails if offered and stops at the setup plan. Use the exact step label. Failures before the install action are retryable. Repeat captures reuse the saved setup route. If installation was interrupted with a `pending` marker, use a new guest to avoid duplicates. Review reported RPC errors separately from the visual assertion.
- Retrieve only the resulting PNG from `.playwright-cli/` and inspect it before sharing. Logs and state in `local/cache/boat/` are private to the guest. Delete the exact disposable sandbox when finished, including after failure. Never publish a snapshot containing generated keys.

If Configure offers multiple endpoints, capture stops before installation and prints the labels. Verify which endpoint opens guided setup, then retry with `--endpoint '<exact label>'`. Missing, unknown or duplicate choices never default to the first endpoint. A saved route cannot be switched to another endpoint in the same guest.

Run the refusal tests without Docker: `mise exec -- node --test .mise-tasks/catalogue/boat/stack.test.mts`.
