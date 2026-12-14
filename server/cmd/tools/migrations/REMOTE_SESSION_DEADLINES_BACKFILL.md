# Remote session deadlines backfill

This offline application-data backfill stores `remote_sessions.session_expires_at` and `session_idle_expires_at` on grants made before the application began writing them.

A remote session client can carry an inactivity timeout and a maximum duration. Once the application stores deadlines, it sets them when a grant is authorized, moves the inactivity deadline on use, and recomputes them when an administrator changes the client's limits. A grant authorized before that release, on a client whose limits were set before that release, holds NULL for both. NULL means no limit, so once reads switch to the stored columns such a grant would silently stop being limited until the client's limits change again. This backfill closes that gap.

For every live client with a limit, and every live client without one whose grants still store a deadline, the run locks the client row and then its live grants (the locks a limit change takes) and stores what `sessiondeadlines.Compute` gives, the same code a limit change runs:

- `session_expires_at` is the start of the grant plus the maximum, or NULL without a maximum.
- `session_idle_expires_at` is the last use plus the inactivity timeout, never past `session_expires_at`, or NULL without a timeout. A timeout below an hour, stored before the one-hour minimum was validated on save, counts as an hour, as the computed checks enforce.
- A grant created before `authorized_at` existed counts from `created_at`. A grant never used counts its inactivity from the start of the grant.

Grants whose stored deadlines already match are not written, so the run is idempotent. It covers only live grants of live clients. It does not retire grants that are already past a deadline: the computed checks the application runs today already refuse them, and the next limit change retires them. It never touches `updated_at`, alters the schema, writes audit entries, or publishes events.

Run from `server/`. `GRAM_DATABASE_URL` must point directly at the intended PostgreSQL database.

## When to run

1. The release that writes the stored deadlines is deployed (it still reads the limits the old way).
2. No image built before that release is still a rollback target. An older image authorizes grants without deadlines. If one was rolled back to, run the backfill again.
3. Run the backfill, then confirm `limited_pending=0` **and** `unlimited_with_deadlines=0`. Run it again until both are. `busy_clients` is diagnostic only: a skipped client whose deadlines were already current needs nothing, and one that did need work is still counted in one of the two mismatch counts.
4. Only then merge the change that reads the stored deadlines.

## Preview (default)

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations remote-session-deadlines \
  -environment=staging
```

Counts grants. Writes nothing. A preview still sends credentials, so it requires TLS too unless every host in `GRAM_DATABASE_URL` is on this machine (loopback, `localhost`, or a Unix socket).

## Apply

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations remote-session-deadlines \
  -apply \
  -environment=staging \
  -confirm-environment=staging \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-apply=remote-session-deadlines
```

`-confirm-target` must exactly match the host, port, and database parsed from `GRAM_DATABASE_URL`. The URL must name a database and a single host, and require TLS (`sslmode=require`, `verify-ca` or `verify-full`) unless every host is a loopback address or a Unix socket and no password is set: the Cloud SQL Auth Proxy with automatic IAM authentication, which listens on `127.0.0.1` and adds a short-lived IAM token on its encrypted connection to the instance. `localhost` does not count: write `127.0.0.1`. A password, in the URL, `PGPASSWORD` or a password file, always requires TLS. Through a proxy, `-confirm-target` names only the local listener, not the instance behind it, so run each write in a fresh tunnel opened for the confirmed environment, such as `mise gcp:db:master <env> -- …`, never in a listener left running for another environment. The run lists clients with a limit in id order, `-batch-size` per page (default 200, at most 5000), and recomputes each client in its own transaction. An interrupted run continues correctly when run again.

Each client's grants are locked and updated in one short transaction while the client row is locked. That blocks limit changes and new authorizations on that client until it commits, as a limit change does. Use stamps never lock the client row. A stamp on one of the client's grants waits for the commit, then moves the newly stored deadline; it gives up after 500 ms, counted in the `remote_session.use_stamp.skipped` metric, rather than hold up a request.

The run takes a client's grants all at once or not at all, so it never waits for one grant while holding another. When another transaction holds one of them, it retries for up to 30 seconds; that budget covers only the grants, not the wait for the client row before them. A client still busy after that is skipped and listed as `busy client: <id>`. If its grants needed work they stay in `limited_pending` (or `unlimited_with_deadlines` for a client without limits) until a later run covers them.

## Output

```
mode=… environment=… clients=N updated=N busy_clients=N
busy client: <client id>   (one line per busy client)
before: limited_clients=N limited_current=N limited_pending=N limited_pending_legacy=N unlimited=N unlimited_with_deadlines=N
after: …   (apply only)
```

- `busy_clients`: clients an apply skipped because another transaction held one of their grants for 30 seconds. Diagnostic: the two mismatch counts say whether another run is needed.
- `clients`: clients an apply reconciled. `updated`: grants it changed. Both are 0 in a preview.
- `limited_clients`: live clients with an inactivity timeout or a maximum.
- `limited_current`: live grants on those clients whose stored deadlines already match their client's limits.
- `limited_pending`: live grants on those clients whose stored deadlines do not match. An apply brings this to 0. A small nonzero count after an apply means a client's limits or a grant changed during the run; run it again.
- `limited_pending_legacy`: the part of `limited_pending` with no `authorized_at`.
- `unlimited`: live grants on clients without limits, correctly storing no deadlines.
- `unlimited_with_deadlines`: live grants on clients without limits that still store a deadline. A writer from before this release can clear a client's last limit without recomputing, for example during a mixed-version rollout or a rollback. An apply clears them. A nonzero count after an apply means a limit was cleared during the run; run it again.

Counts never name organizations or people; busy clients are listed by internal id so the operator can re-run. Do not record identifiers in tickets or pull requests.

On failure the command prints how many clients and grants it changed before the error and exits non-zero.

## Recovery

Nothing reads the stored deadlines until the change that switches reads to them ships, so before then a bad run has no effect on users. The values are a function of each client's limits and each grant's timestamps, so running the backfill again restores them. To clear them before reads switch, clear in batches, repeating until it updates 0 rows:

```sql
UPDATE remote_sessions SET session_expires_at = NULL, session_idle_expires_at = NULL
WHERE id IN (
  SELECT id FROM remote_sessions
  WHERE session_expires_at IS NOT NULL OR session_idle_expires_at IS NOT NULL
  LIMIT 500
);
```

Once reads use the stored deadlines, do not clear them: a cleared grant would stop being limited. Run the backfill again instead.
