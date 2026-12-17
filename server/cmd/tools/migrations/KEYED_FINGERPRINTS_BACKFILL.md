# Keyed fingerprints backfill

This offline application-data backfill clears the unkeyed SHA-256 digests of call content that rows written before keyed fingerprints (DNO-1664, DNO-1665, DNO-1666) still hold:

- `risk_policy_approvals.call_fingerprint`: server, tool and canonical arguments of a held call.
- `risk_policy_challenges.call_fingerprint`: the exact text of a warned prompt or call.
- `platform_mcp_feedback.input_hash`: the fields and note of a feedback submission.

An unkeyed digest lets anyone with the database confirm a guess at the content. New rows store a per-organization HMAC (`<version>:<hex>`). Readers accepted the legacy digest until this backfill replaced it with `cleared:<row id>`, which no call matches; the legacy reads have since been removed, so a legacy digest left by a restore or an old image no longer matches anything. Run the backfill again in that case to clear it.

A legacy value is exactly 64 lowercase hex characters. Keyed, cleared and `unkeyed:` values all carry a prefix, so the run never touches them. A NULL challenge fingerprint stays NULL: it is the acknowledgement of a call that has no fingerprint, and writing NULL into a fingerprinted row would change which calls it matches.

A row is cleared when:

- **Approvals**: it has not been updated for `-min-age` (default 24 hours, at least 1 hour), and it is closed (consumed, denied, expired), its expiry has passed, or its policy has been deleted. A request under a deleted policy can no longer release a call, whatever its status. A request under a live policy that is still blocked, pending or approved and unexpired keeps its digest, and is counted as `approvals_open`. A blocked request has no expiry until the agent asks for approval, so it can stay open indefinitely; the change that removes the legacy reads has to decide what happens to those.
- **Challenges**: it has not been updated for `-min-age` and has no expiry, or its expiry has passed. An acknowledgement still in its remember window keeps its digest until a later run.
- **Feedback**: it was created more than `-min-age` ago. A retry of a cleared row is matched on the row's stored fields, so an identical retry still replays and a different one is still a conflict. The digest is not recomputed under the key, so the run needs no pepper. This needs the release that includes this backfill: deploy it before running.

Deleted rows are cleared too: their digest is still at rest. The run does not touch `updated_at`, alter the schema, write audit entries, or publish events. Gemini import message ids (DNO-1663) are out of scope: a legacy content digest there has the same shape as the request-id digest, so it can only be rewritten from the message content.

Run from `server/`. `GRAM_DATABASE_URL` must point directly at the intended PostgreSQL database.

## When to run

1. The releases that write keyed fingerprints and read both forms are deployed.
2. No image built before them is still a rollback target. An older image writes and reads only the legacy digest. If one was rolled back to, run the backfill again.
3. At least 24 hours have passed since that deploy, so every approval request opened before it has expired.
4. Run the backfill, then check the `after` line. Every `*_clearable` count must be 0; an apply that leaves one exits with status 3 and says to run again. What remains in `approvals`, `challenges` and `feedback` is still live: run again later. `approvals_open` can stay above 0 (see above).
5. Only then merge the change that removes the legacy reads.

## Preview (default)

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations keyed-fingerprints \
  -environment=staging
```

Counts legacy values. Writes nothing. A preview still sends credentials, so it requires TLS too unless every host in `GRAM_DATABASE_URL` is on this machine (loopback, `localhost`, or a Unix socket).

## Apply

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations keyed-fingerprints \
  -apply \
  -environment=staging \
  -confirm-environment=staging \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-apply=keyed-fingerprints
```

`-confirm-target` must exactly match the host, port, and database parsed from `GRAM_DATABASE_URL`. The URL must name a database and a single host, and require TLS (`sslmode=require`, `verify-ca` or `verify-full`) unless every host is a loopback address or a Unix socket and no password is set: the Cloud SQL Auth Proxy with automatic IAM authentication. `localhost` does not count: write `127.0.0.1`. Through a proxy, run each write in a fresh tunnel opened for the confirmed environment, such as `mise gcp:db:master <env> -- …`.

Each statement clears up to `-batch-size` rows (default 500, at most 5000) of one table, in id order after the last row the previous statement cleared, and commits on its own. Rows another transaction holds are skipped; the run then exits with status 3 so it can be run again. An interrupted run continues correctly when run again, and a repeat run changes nothing.

## Output

```
mode=… environment=… cutoff=… cleared_approvals=N cleared_challenges=N cleared_feedback=N
before: approvals=N approvals_clearable=N approvals_open=N challenges=N challenges_clearable=N feedback=N feedback_clearable=N
after: …   (apply only)
```

- `cutoff`: rows updated (approvals, challenges) or created (feedback) after it are left alone.
- `approvals`, `challenges`, `feedback`: legacy values still stored. `*_clearable`: how many of them a run would clear now. `approvals_open`: legacy requests under a live policy that can still be asked for, decided or used, which a run never clears.
- `incomplete: …`: an apply left clearable rows that other transactions held. Run again.
- `cleared_*`: rows an apply cleared. All 0 in a preview.

## Recovery

A cleared value cannot be restored from the database, and none needs to be: it only stops a legacy row from matching a retry. If a still-live row was cleared anyway, the next identical call is held or warned again and gets a new request.

The run clears the current rows only. Backups and point-in-time recovery from before the run still hold the digests, and old row versions stay on disk until vacuum reclaims them. After restoring the database to a point before the run, preview again and rerun the backfill.
