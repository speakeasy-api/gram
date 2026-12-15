# Skill summary repair

This staff-run command resets skill summaries that a capture wrote while captured skill versions could outrank authored ones. Before authored-first ranking was deployed, a capture replaced the summary when its version was the newest version of the skill. Captures recorded after the deploy never write the summary. Pass the deploy time as `--captured-before` (RFC 3339). The command changes a skill only when all of these hold:

- The skill is not archived.
- The skill's current version is authored.
- The summary equals the description of a captured version recorded before `--captured-before` and newer than every authored version of the skill. A NULL summary matches a captured version with no description.
- No `skill:update` audit event (an owner details edit) exists for the skill since that captured version was recorded.
- The summary differs from the current version's description.

The summary is set to the current version's description. Every other summary is an owner edit or cannot be attributed to a capture, and is not changed. Summaries are not part of skill audit snapshots, so the command writes no audit events.

A scope is required: `--project-id <PROJECT_ID>` for one project, or `--all-projects`. `--captured-before` is also required. The command rejects positional arguments.

Dry run (default). It only reads and takes no locks:

```sh
cd server
mise exec -- env GRAM_DATABASE_URL=<LOCAL_DATABASE_URL> go run ./cmd/skill-summary-repair --project-id <PROJECT_ID> --captured-before <DEPLOY_TIME>
```

Apply:

```sh
cd server
mise exec -- env GRAM_DATABASE_URL=<LOCAL_DATABASE_URL> go run ./cmd/skill-summary-repair --project-id <PROJECT_ID> --captured-before <DEPLOY_TIME> --apply
```

Set `GRAM_DATABASE_URL` inside `mise exec -- env ...` as shown. `mise.toml` sets the variable itself, so a value set before `mise exec` is replaced.

An apply repairs each skill in its own transaction. It locks the skill row as skill writes do, then checks the conditions again before it updates, so a capture, a new version or an owner edit that runs at the same time is not overwritten.

The JSON report lists the project and skill IDs that the run changed (or would change) and their count. It never prints summaries or skill content. If an apply fails partway, the report lists the repairs already committed. Retain reports in private operator storage, not Git or PR comments.

Run the command after the server that ranks authored versions above captured ones is deployed, so no capture overwrites a repaired summary. The command is idempotent: a second run reports nothing to repair. Only an operator runs it against a shared environment; agents use local databases only.
