# risk_findings attribution backfill

Repairs ClickHouse `risk_findings` rows that are anchored to a chat message
(`chat_message_id != ''`) but carry no attribution (`chat_id = ''`). The
findings writer resolves attribution from Postgres at ingest; when that read
misses (for example on a lagging read replica) the row lands with these columns
empty:

| Column               | Value stamped                                                       |
| -------------------- | ------------------------------------------------------------------- |
| `chat_id`            | The message's chat                                                  |
| `user_id`            | Message user, falling back to the chat's user                       |
| `external_user_id`   | Message external user, falling back to the chat's                   |
| `assistant_id`       | The chat's live assistant link, empty when none                     |
| `chat_source`        | The message's source, canonicalized                                 |
| `team`               | The user's directory department                                     |
| `user_email`         | The user's email                                                    |
| `message_created_at` | The message's event time (the unattributed row holds the scan time) |

Values come from the writer's own query (`GetChatMessageAttribution`) and are
mapped exactly as `FindingCHWriter.ProcessBatch` maps them, including its check
that the message belongs to the finding's own project.

The tool runs in two steps so the change can be reviewed before it is applied:

```
go run ./server/cmd/tools/migrations risk-finding-attribution export   [flags]
go run ./server/cmd/tools/migrations risk-finding-attribution backfill [flags]
```

`mise run backfill:risk-finding-attribution <step> [flags]` runs the same thing.

### Exit codes

| Code  | Meaning                                                                                   |
| ----- | ----------------------------------------------------------------------------------------- |
| `0`   | The step finished.                                                                        |
| `1`   | The step failed.                                                                          |
| `2`   | The arguments were invalid.                                                               |
| `3`   | `backfill` applied every batch, but its post-apply checks failed. Run the same CSV again. |
| `130` | The step was interrupted.                                                                 |

`go run` (and so the mise task) reports every non-zero exit as `1`. When a
script needs the distinct codes, build the binary once and invoke it directly:

```bash
go build -o <PRIVATE_DIR>/gram-migrations ./server/cmd/tools/migrations
<PRIVATE_DIR>/gram-migrations risk-finding-attribution backfill [flags]
echo $?
```

### TLS

This subcommand verifies the ClickHouse server certificate unless
`-ch-insecure` is passed. Unlike the other subcommands it ignores
`CLICKHOUSE_INSECURE`, which `mise.toml` sets to `true` for the local stack and
which a mise run against a remote host would otherwise inherit. Pass
`-ch-insecure` only against the local stack, whose certificate is
self-signed; never against a remote host.

### Before you apply

Run `backfill -dry-run=false` only after the findings writer fix (attribution
read from the primary database, and the message nacked for redelivery when the
read misses) is deployed. Until then the writer keeps producing unattributed
copies, including stale redeliveries of findings this tool has just repaired.

## Export

Lists every finding with at least one message-anchored, unattributed copy whose
`created_at` is inside the `-since`/`-until` window, resolves each one against
Postgres, and writes one CSV row per finding. A finding counts even when a later
copy is attributed: the stale copy can still win the Risk Events listing.
Unresolved findings are written too, with the reason in `status`, so the file
accounts for every candidate. It prints a JSON report once the CSV is complete:

```json
{
  "candidates": 0,
  "resolved": 0,
  "not_found_in_project": 0,
  "invalid_anchor": 0,
  "unencodable_value": 0
}
```

| `status`               | Meaning                                                                                                                   |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `resolved`             | Attribution resolved. Only these rows are applied.                                                                        |
| `not_found_in_project` | The message is gone, or it or its chat belongs to another project than the finding. The writer leaves these unattributed. |
| `invalid_anchor`       | The stored message or project id is not a UUID.                                                                           |
| `unencodable_value`    | The resolved attribution holds a carriage return, which CSV cannot carry unchanged. Not applied.                          |

A rescan publishes the same finding id again with a new `created_at`, so the
copies of one finding can sit in different daily partitions. Each row carries
`first_created_at` and `last_created_at`, the range over every copy of the
finding, inside the window or not, and the backfill bounds its statements by
that range. Measuring it reads the `id` column across the `-org`/`-project`
scope (not just the window) once per export.

Point `GRAM_DATABASE_URL` at the primary, or at a replica you know is caught
up: the rows being repaired came from a lagging replica.

CSV columns: `id`, `organization_id`, `project_id`, `chat_message_id`,
`first_created_at`, `last_created_at`, `status`, `chat_id`, `user_id`,
`external_user_id`, `assistant_id`, `chat_source`, `team`, `user_email`,
`message_created_at`. Timestamps are RFC 3339 with nanoseconds, in UTC, and
must fall between 1678 and 2262 (the range of a nanosecond Unix time); the
same holds for `-since` and `-until`.

**The CSV contains user emails and ids.** The export writes it to a `0600`
temporary file beside `-out` and only links it into place once it is complete,
failing if `-out` exists, so the file is never overwritten or seen half
written. Keep it in private operator storage, never in Git, a ticket or a PR.

### Reviewing the CSV

Review it as text. Do not open it in a spreadsheet application: a cell that
starts with `=`, `+`, `-` or `@` can run as a formula, and the values come from
user records. For example:

```bash
# Rows per status.
python3 -c 'import collections, csv, sys; print(collections.Counter(r["status"] for r in csv.DictReader(open(sys.argv[1]))))' <PRIVATE_DIR>/risk-finding-attribution.csv

# Page through the rows, one per line, without wrapping.
less -S <PRIVATE_DIR>/risk-finding-attribution.csv
```

| Flag          | Default                   | Meaning                                         |
| ------------- | ------------------------- | ----------------------------------------------- |
| `-out`        | (required)                | CSV file to create; must not exist              |
| `-org`        | (all)                     | Scope to one `organization_id`                  |
| `-project`    | (all)                     | Scope to one `project_id` (UUID)                |
| `-since`      | (beginning)               | Inclusive lower bound on `created_at`, RFC 3339 |
| `-until`      | (end)                     | Exclusive upper bound on `created_at`, RFC 3339 |
| `-batch-size` | `200`                     | Findings resolved per Postgres query            |
| `-ch-*`       | see [README](./README.md) | ClickHouse host, database, username, port, TLS  |

An optional flag given an empty value (`-org ""`) is rejected rather than read
as omitted, so a scope variable that failed to expand cannot widen the export.

## Backfill

Reads the CSV and applies the `resolved` rows, sorted by `first_created_at`, in
batches of at most `-batch-size` findings. A batch holds fewer when its values
are long enough that a statement would pass `-max-statement-bytes` once its
arguments are bound; a dry run splits the batches exactly as a real run does,
so a run cannot fail on `max_query_size` partway through after a clean dry run.
Each batch runs these statements:

1. `ALTER TABLE risk_findings UPDATE ...` with `mutations_sync = 2`. It rewrites
   every copy of each finding that is still unattributed and still matches the
   CSV row's `chat_message_id`, `organization_id` and `project_id`. Copies that
   are already attributed are never changed. Within a rewritten copy it only
   fills columns that are empty: a value already stored, such as an
   `assistant_id` an earlier `riskfindingscols` backfill stamped, is kept, and
   an empty CSV value never clears one. `message_created_at` is always set. The
   statement is bounded to the batch's organizations and to the
   `first_created_at`..`last_created_at` range of its findings, so it touches
   only the batch's daily partitions.
2. `INSERT INTO risk_finding_states SELECT ...`, the same fold as
   `risk_finding_states_mv`, over every copy of the batch's findings that
   matches its CSV row. The materialized view does not fire on a mutation, so
   this is what moves the attribution into the analytics states. The fold's
   argMax and min states merge idempotently with the existing ones, so every
   finding still has one state and nothing is counted twice. A finding with no
   matching copy is not refolded.
3. Two checks. It counts the copies of the batch's findings still
   unattributed (`residual`), such as a stale redelivery appended while the
   batch ran, and the findings whose merged `risk_finding_states` attribution
   differs from a fresh fold of their copies (`state_mismatches`). Either being
   non-zero ends the run with exit code `3`; running the same CSV again repairs
   both.

### Why a mutation and not an appended copy

State changes on `risk_findings` append a copy that outranks the old one, and
that would update `risk_finding_states` through the view. It would also leave
the older, unattributed copies in place, and two read paths would see them:

- The Risk Events listing sorts by `message_created_at DESC` before it picks one
  copy per id with `LIMIT 1 BY id`. An unattributed copy holds the scan time,
  which is later than the message's event time, so it would sort first and win.
- Filters applied before that per-id step, such as `assistant_id = ''` for
  findings with no assistant, would still match the unattributed copy.

Rewriting every copy keeps all copies of a finding identical, which is what the
read paths assume. Lightweight `UPDATE` is not an option: it needs table
settings `risk_findings` was not created with.

### Idempotency

A second run finds no unattributed copies left and changes nothing; it reports
them as `already_attributed`. The state refold runs on every batch, so a run
interrupted between a batch's mutation and its refold is repaired by running
the same CSV again.

The checks only cover copies inside each finding's exported `created_at`
range. A rescan after the export lands outside it; run the export again after
the backfill to catch those, and every other finding left unattributed.

It prints a JSON report:

```json
{
  "dry_run": true,
  "records": 0,
  "skipped_unresolved": 0,
  "findings_to_update": 0,
  "copies_to_update": 0,
  "already_attributed": 0,
  "anchor_mismatch": 0,
  "missing": 0,
  "residual": 0,
  "state_mismatches": 0,
  "batches": 0
}
```

`anchor_mismatch` counts resolved findings stored in ClickHouse with no copy
matching the CSV row's message, organization and project, as a CSV from
another environment or a hand edit gives; they are neither rewritten nor
refolded. `missing` counts resolved findings no longer in ClickHouse, for
example because they expired under the 90-day TTL. `residual` and
`state_mismatches` are the post-apply checks, always `0` in a dry run.

| Flag                   | Default                   | Meaning                                                                                    |
| ---------------------- | ------------------------- | ------------------------------------------------------------------------------------------ |
| `-in`                  | (required)                | CSV written by the export step                                                             |
| `-batch-size`          | `200`                     | Most findings per mutation                                                                 |
| `-max-statement-bytes` | `229376` (224 KiB)        | Most bytes per bound statement; keep under the server's `max_query_size` (256 KiB default) |
| `-dry-run`             | `true`                    | Count what would change, read-only; `-dry-run=false` writes                                |
| `-ch-*`                | see [README](./README.md) | ClickHouse connection                                                                      |

Each batch waits for its mutation to finish on every replica, so a large file
takes a while. Watch progress in the log, or in `system.mutations`:

```sql
SELECT mutation_id, parts_to_do, is_done, latest_fail_reason
FROM system.mutations
WHERE table = 'risk_findings' AND NOT is_done;
```

### Attribution values in ClickHouse system tables

The driver binds arguments into the statement text, so each mutation's text
carries the batch's attribution values, user emails and external user ids
included. That text stays in `system.mutations` (the `command` column) until
ClickHouse trims finished mutations, and in `system.query_log` for its
retention. Anyone who can read those tables can read the values. They are the
same values the backfill writes into `risk_findings`, but those system tables
may be readable more broadly or kept on a different schedule.

Keeping the values out of the statement text would mean loading them into a
staging table and reading them from the mutation with `joinGet` or `dictGet`.
Both are non-deterministic functions, which a mutation on a replicated or
ClickHouse Cloud table only accepts with `allow_nondeterministic_mutations = 1`,
and each replica then evaluates them against its own copy of the staging data:
a `Join` engine table is not replicated, and a dictionary needs its own DDL
privileges and source credentials. Neither can be tested against the local
single-node container. The tool therefore binds the values directly. Decide
before applying whether that exposure is acceptable for the target
environment, and if not, who may read those system tables while the run's
entries are retained.

### After applying

The Risk Events listing sorts by `message_created_at`, which the backfill
changes from the scan time to the message's event time, so findings move in
the order. A pagination cursor taken before the run can skip or repeat
findings; restart from the first page.

## Example

The ClickHouse certificate is verified; do not add `-ch-insecure` for a remote
host. The binary is built once so the backfill's exit code survives (see
[Exit codes](#exit-codes)).

```bash
go build -o <PRIVATE_DIR>/gram-migrations ./server/cmd/tools/migrations

GRAM_DATABASE_URL=<DATABASE_URL> CLICKHOUSE_PASSWORD=<CLICKHOUSE_PASSWORD> \
  <PRIVATE_DIR>/gram-migrations risk-finding-attribution export \
  -ch-host <CLICKHOUSE_HOST> -ch-database <DATABASE> -ch-username <USERNAME> \
  -since 2026-11-27T00:00:00Z -out <PRIVATE_DIR>/risk-finding-attribution.csv

CLICKHOUSE_PASSWORD=<CLICKHOUSE_PASSWORD> \
  <PRIVATE_DIR>/gram-migrations risk-finding-attribution backfill \
  -ch-host <CLICKHOUSE_HOST> -ch-database <DATABASE> -ch-username <USERNAME> \
  -in <PRIVATE_DIR>/risk-finding-attribution.csv

# After reviewing the CSV and the dry-run report, and once the writer fix is deployed:
CLICKHOUSE_PASSWORD=<CLICKHOUSE_PASSWORD> \
  <PRIVATE_DIR>/gram-migrations risk-finding-attribution backfill \
  -ch-host <CLICKHOUSE_HOST> -ch-database <DATABASE> -ch-username <USERNAME> \
  -in <PRIVATE_DIR>/risk-finding-attribution.csv -dry-run=false
```

## Validation

The backfill already checks each batch (`residual`, `state_mismatches`). To
re-check afterwards, export again with the same scope: only findings that
cannot be resolved should remain, so `resolved` should be `0`.

To spot-check the analytics states, compare each finding's merged state with a
fresh fold of its copies, using the view's own version key. Scope it to the
repaired organization and window; it lists the findings that disagree and
should return no rows:

```sql
WITH folded AS (
  SELECT organization_id, project_id, id,
    argMaxIf(toString(chat_source), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), chat_source != '') AS f_chat_source,
    argMaxIf(toString(team), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), team != '') AS f_team,
    argMaxIf(user_email, (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), user_email != '') AS f_user_email,
    argMaxIf(external_user_id, (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), external_user_id != '') AS f_external_user_id
  FROM risk_findings
  WHERE shadow = 0 AND organization_id = '<ORG_ID>' AND created_at >= '<SINCE>'
  GROUP BY organization_id, project_id, id
),
merged AS (
  SELECT organization_id, project_id, id,
    argMaxIfMerge(chat_source) AS s_chat_source,
    argMaxIfMerge(team) AS s_team,
    argMaxIfMerge(user_email) AS s_user_email,
    argMaxIfMerge(external_user_id) AS s_external_user_id
  FROM risk_finding_states
  WHERE organization_id = '<ORG_ID>'
  GROUP BY organization_id, project_id, id
)
SELECT id
FROM folded LEFT JOIN merged USING (organization_id, project_id, id)
WHERE f_chat_source != s_chat_source OR f_team != s_team
   OR f_user_email != s_user_email OR f_external_user_id != s_external_user_id
LIMIT 100;
```

A finding with copies before `<SINCE>` folds only part of its copies here; a
mismatch on such a finding is not by itself a failure.
