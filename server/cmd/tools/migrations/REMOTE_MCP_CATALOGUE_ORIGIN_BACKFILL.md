# Remote MCP catalogue origin backfill

This offline application-data backfill records which catalogue entry a remote MCP server was installed from, for servers installed before installs recorded it. It sets `remote_mcp_servers.registry_specifier` and `registry_version`. The upgrade prompt and staff migration use them to find installs of an entry version.

A server whose URL is a remote of exactly one entry version is recorded as that entry and version. Most entries have only one version, but it isn't always `1.0.0`. Matching ignores scheme and host case, the hex case of percent escapes, and one trailing slash. Escaped characters such as `%2F` stay distinct from their literal form. Templated remotes are skipped. Servers whose URL matches no entry, or the remotes of more than one entry or version, stay NULL.

The origin is inferred from the server's current URL. A server added by URL after this deploys is recorded too if its URL uniquely matches a catalogue version: it points at that version's endpoint, so it is offered the same upgrades.

The catalogue is read from the binary, so run the build of the commit you intend to match against. The run covers live servers with neither origin column set, and never overwrites one. Each write rechecks the URL it scanned, so a server edited or deleted during the run is skipped. It changes only those two columns: it doesn't touch `updated_at`, alter the schema or publish events. Running it again is safe.

Run from `server/`. `GRAM_DATABASE_URL` must point directly at the intended PostgreSQL database.

## Before running

1. The application change that records an origin on catalogue installs is deployed, so new installs don't need the backfill.

## Preview (default)

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations remote-mcp-catalogue-origin \
  -environment=staging
```

Counts servers by outcome. Writes nothing. A preview still sends credentials, so it requires TLS unless every host in `GRAM_DATABASE_URL` is on this machine.

## Apply

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations remote-mcp-catalogue-origin \
  -apply \
  -environment=staging \
  -confirm-environment=staging \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-apply=remote-mcp-catalogue-origin
```

`-confirm-target` must exactly match the host, port, and database parsed from `GRAM_DATABASE_URL`. The URL must name a single host and require TLS.

Each server is updated by its own statement. An interrupted run continues when run again.

## Output

An apply prints one `recorded server=<id> entry=<name> version=<version>` line as each server's write commits. Keep that output by redirecting it to a new file for each attempt (`> backfill-1.log`, then `> backfill-2.log` on a retry), not through a pipe that would hide the exit status, then check the exit status. Never reuse a log name: a retry skips rows already recorded, so an overwritten log can't be rebuilt, and recovery needs the lines from every attempt. If a line can't be written, the run stops. Then:

`mode=… environment=… matched=N recorded=N changed=N unmatched=N ambiguous=N`

- `matched`: servers whose URL matched one entry version.
- `recorded`: servers an apply wrote. Zero on a dry run.
- `changed`: matched servers an apply skipped because they changed after the scan.
- `unmatched`: servers whose URL is no entry version's remote: servers added by URL, or catalogue installs with an account-specific URL. They stay NULL.
- `ambiguous`: servers whose URL is a remote of more than one entry or version. They stay NULL rather than guessed.

On failure the command prints how many servers it recorded and exits non-zero. A hard kill can lose at most the line for the write in flight; a dry run afterwards (`matched` drops by one) or the SQL below finds it.

## Recovery

Backfilled rows can't be told apart from installs that recorded their origin themselves, so undo only the rows the apply printed. For each `recorded` line, clear the origin if it is still the one the backfill wrote:

```sql
UPDATE remote_mcp_servers SET registry_specifier = NULL, registry_version = NULL
WHERE id = '<server id>' AND registry_specifier = '<entry>' AND registry_version = '<version>';
```

If the output was lost, restore the two columns from a backup taken before the run.
