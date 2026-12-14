# MCP sign-in defaults migration

This offline application-data migration moves existing MCP sign-ins (`user_session_issuers`) that still have an old default length to the current defaults: a 1-week inactivity timeout and a 45-day maximum (AIM-1177). New sign-ins already get these defaults.

## What it changes

A live sign-in that belongs to an organization and has no inactivity timeout changes when either:

- **14-day:** its length is 14 days, the old default for new sign-ins.
- **Unedited setup:** guided provider setup created it, and no administrator has changed its limits. Origin comes from its create entry in the audit log, not its current slug, which can be renamed: the entry must record a 24-hour project sign-in whose slug was `<provider>-setup-<12 hex characters>`, where the 12 characters end the id of an MCP server in the project it was created in. A sign-in moved to another project since still qualifies. Lengths are compared exactly: a length a fraction of a second off 14 days or 24 hours is kept. An administrator change is any update entry, other than this migration's own, whose snapshots show the length or inactivity timeout changing.

Everything else is kept:

- **Already configured:** sign-ins with an inactivity timeout.
- **Edited setup:** a setup sign-in whose limits an administrator changed at some point, even if they later changed them back.
- **Unverified setup:** a 24-hour sign-in with a setup-shaped slug but no create entry proving guided setup made it.
- **Deferred:** a sign-in that would change, but a live session on it recorded an inactivity timeout longer than 1 week, for example before an administrator removed the sign-in's timeout. That session's next refresh would take the shorter of the two, so the sign-in waits. Run the migration again once those sessions have ended.
- **No organization:** a platform-global sign-in. No audit entry can record a change to it.
- **Other fixed lengths:** any other length, including 24 hours without proof of guided setup.
- Deleted sign-ins.

Each sign-in changes in its own transaction. The run takes the same locks as a management API update, classifies the sign-in again under them, and skips it if it no longer qualifies. Each change writes a customer-visible `user-session-issuer:update` audit entry with before and after snapshots. The actor is the system principal `mcp-sign-in-default-limits`, shown as "Speakeasy: MCP sign-in default limits". The entries publish no webhooks.

## Effect on sessions

Sessions that exist when the migration runs keep their current deadlines: a session that recorded no inactivity timeout at sign-in never gains one, its absolute deadline was fixed at sign-in, and sign-ins where a session recorded a longer timeout are deferred. The new limits apply to sign-ins after the migration. Someone who signs in again on a 24-hour setup sign-in gets a longer session than before; someone on a 14-day sign-in whose client goes more than a week without a token refresh has to sign in again.

## Before running

1. The change that gives new sign-ins these defaults is deployed (speakeasy-api/aicp#495), so no new sign-in needs migrating after the run.
2. Confirm audit coverage in the target environment, and record it in AIM-1177. "No administrator change" is only true if every limit change was audited and kept. Check that every writer that changes a sign-in's length or inactivity timeout has written a `user-session-issuer:update` entry with before and after snapshots since before the oldest guided setup sign-in was created, and that no audit retention has removed entries since. If that can't be confirmed, do not apply until it is: the 14-day sign-ins don't depend on it, but the unedited setup ones do.
3. Run a preview in the target environment and record the counts in AIM-1177. Decide what to do about the sessions it reports before applying.

## Preview (default)

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations mcp-sign-in-defaults \
  -environment=prod
```

Counts sign-ins and sessions. Writes nothing. A preview still sends credentials, so it requires TLS unless every host in `GRAM_DATABASE_URL` is on this machine.

## Apply

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations mcp-sign-in-defaults \
  -apply \
  -environment=prod \
  -confirm-environment=prod \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-apply=mcp-sign-in-defaults
```

`-confirm-target` must exactly match the host, port and database parsed from `GRAM_DATABASE_URL`. The URL must name a single host and require TLS unless every host is a loopback address or a Unix socket and no password is set: the Cloud SQL Auth Proxy with automatic IAM authentication, which listens on `127.0.0.1` and adds a short-lived IAM token on its encrypted connection to the instance. `localhost` does not count: write `127.0.0.1`. A password, in the URL, `PGPASSWORD` or a password file, always requires TLS. Through a proxy, `-confirm-target` names only the local listener, not the instance behind it, so run each write in a fresh tunnel opened for the confirmed environment, such as `mise gcp:db:master <env> -- …`, never in a listener left running for another environment. `-batch-size` sets how many sign-ins each listing returns (default 200, at most 5000).

The run is idempotent: a sign-in it changed has an inactivity timeout and no longer qualifies. An interrupted run continues where it stopped when run again. After applying, run the preview again and confirm `fourteen_day=0` and `unedited_setup=0`. `deferred` sign-ins stay until their longer-timeout sessions end; run again later to move them.

## Output

```
mode=… environment=… changed=N skipped=N
before: fourteen_day=N unedited_setup=N already_configured=N edited_setup=N unverified_setup=N deferred=N no_organization=N other_fixed_length=N
target sessions: issued_over_7_days_ago=N issued_within_7_days=N organizations=N
after: …
```

- `changed`: sign-ins this run updated. Always 0 in a preview.
- `skipped`: sign-ins that no longer qualified once locked and were left alone.
- `before` and `after`: sign-ins by category, as listed above. `fourteen_day` and `unedited_setup` are what an apply changes. `after` is printed for apply and revert only.
- `target sessions`: live, refreshable sessions on the sign-ins an apply changes, counted before the run. A refreshable session's inactivity window starts when it is issued and restarts when a refresh rotates it, so `issued_over_7_days_ago` are sessions that would already have ended under a 1-week timeout, however recently their access tokens were used. `organizations` is how many organizations have one. Use these to judge how many people, or agents that run less often than weekly, will have to sign in again more often. Sessions without a refresh token are not counted: the inactivity timeout never applies to them.

Counts never name sign-ins or organizations. Do not record identifiers in tickets or pull requests.

## Revert

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations mcp-sign-in-defaults \
  -revert \
  -environment=prod \
  -confirm-environment=prod \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-revert=mcp-sign-in-defaults
```

Restores each sign-in whose most recent update entry was written by this migration and that still has 1 week and 45 days. Both are checked, and the before snapshot is read, under the sign-in's lock. Its length comes from that entry's before snapshot, and its inactivity timeout is removed. A sign-in an admin changed since is left alone. Revert writes its own audit entries with the same actor and is safe to repeat. Sessions signed in after the apply keep the limits they started with.
