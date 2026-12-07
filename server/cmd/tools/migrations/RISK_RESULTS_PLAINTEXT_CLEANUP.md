# Risk results plaintext cleanup

This application-data cleanup deletes the matched text that Postgres `risk_results` still holds (DNO-1650). Nothing in the product reads `match` or `spans` any more, so the text is deleted rather than encrypted. It:

- sets `match` and `spans` to NULL on every finding, and
- removes the server URL or command from shadow-MCP finding descriptions, keeping the rest of the sentence and any trailing `(server: name)` unless that name is the URL or command itself or contains a URL (`://`), and
- removes the account email from personal-account and unapproved-domain finding descriptions.

It does not alter the schema. The columns are dropped by a later migration.

## Before running

The change that stops writing `match` and `spans` is deployed, and no image built before it is still a rollback target. Otherwise new findings can bring the text back; if that happens, run the cleanup again.

The same change removes the `sweep_false_positives` command, which re-checked Postgres findings against the Presidio false-positive catalogs using `match`. Its candidates stopped being written to Postgres in October 2026. To hide a historical false positive in ClickHouse, dismiss it in the dashboard or use `sweep_builtin_presets`.

## Run it from the admin dashboard

Open the temporary **Secret backfills** page under Platform Management. The **Risk results plaintext** card previews the counts below. Counting reads the whole table, so it can take a minute or two. Loading the page writes nothing.

**Apply to all findings** asks for confirmation, then works through the table in id order, 1,000 findings per statement. Each page commits on its own. The table is large, so each request to the admin server works for about 40 seconds and returns where it stopped, and the page sends the next request until the walk reaches the end. Keep the page open until it finishes. Only one request runs at a time across admin replicas; it holds a lock on its own database connection for the whole request.

If a request fails, the pages it finished stay saved. The button changes to **Continue cleanup**, which continues from where it stopped. Starting over is also safe: findings that are already clean are read but not written.

## Counts

- **Findings updated** (after a run): findings this run updated.
- **Findings with matched text** (`plaintext`): findings that still have a `match` or `spans` value.
- **Shadow MCP descriptions with a URL or command** (`shadow_mcp_locations`): shadow-MCP findings whose description still names a URL or command, or ends in a URL-valued server label.
- **Account descriptions with an email** (`account_emails`): personal-account and unapproved-domain findings whose description still names an email.

The card shows **Done** once all three are 0. That shows the text is gone from the live rows. Old row versions stay on disk until vacuum reclaims them, and WAL archives and backups keep the text until they expire.

Each request logs `risk results plaintext cleanup started` with the staff operator's subject once it holds the lock, then `risk results plaintext cleanup applied` or `risk results plaintext cleanup stopped` with the number of findings it updated.

## Recovery

None. The cleanup has no undo.
