# Header display names migration

This offline application-data migration rewrites the deprecated `mcp_metadata.header_display_names` column so that every label it keeps passes the rules `mcpMetadata.set` applies to header display names. Nothing writes the column any more. Hosted MCP servers still read it for `MCP-<label>` request header aliases, and the install page and toolset views show its labels.

A label is kept when all of these hold:

- its variable name matches `^[A-Za-z0-9_.-]{1,255}$`;
- it is a non-empty string of at most 128 characters, and its `MCP-<label>` header (spaces written as dashes) is a valid HTTP header name;
- that header is not one the hosted runtime never reads as a variable: `MCP-Protocol-Version`, `Mcp-Method`, `Mcp-Name`, `Mcp-Param-<name>` or `Mcp-Session-Id`.

Every other label is replaced with an empty string. The variable itself stays in the column. Readers skip empty labels, so the variable shows its default display name, and they still list the variable as user-provided, exactly as before. A cleared label stops working as a request header alias, including any spelling the hosted parser still accepts; the canonical `MCP-<VARIABLE>` header keeps working. Check with the owners of affected servers before applying if the preview reports cleared labels. A column that is not a JSON object is replaced with `{}`; readers already ignore such a column.

Each metadata row is rewritten in its own transaction under a row lock, and only when something changes. The run writes nothing else, does not alter the schema, and does not publish events.

Run from `server/`. `GRAM_DATABASE_URL` must point directly at the intended PostgreSQL database.

## Preview (default)

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations header-display-names \
  -environment=staging
```

Counts what an apply would do. Uses read-only transactions, takes no locks and writes nothing. A preview still sends credentials, so it requires TLS too unless every host in `GRAM_DATABASE_URL` is on this machine (loopback, `localhost`, or a Unix socket).

## Apply

```sh
GRAM_DATABASE_URL=... go run ./cmd/tools/migrations header-display-names \
  -apply \
  -environment=staging \
  -confirm-environment=staging \
  -confirm-target=db.example.internal:5432/gram \
  -confirm-apply=header-display-names
```

`-confirm-target` must exactly match the host, port, and database parsed from `GRAM_DATABASE_URL`. The URL must name a single host and require TLS (`sslmode=require`, `verify-ca` or `verify-full`). An interrupted run continues where it stopped when run again.

After applying, run the preview again and confirm `cleared=0`.

## Output

`mode=… environment=… rows=N kept=N cleared=N updated=N`

- `rows`: metadata rows whose column holds anything.
- `kept`: non-empty labels that pass the rules and stay as stored.
- `cleared`: labels replaced with an empty string, plus one for each column that is not a JSON object.
- `updated`: metadata rows this run rewrote. Always 0 in a preview.

Counts never name projects, servers, variables or labels. Do not record them in tickets or pull requests.

On failure the command prints how many rows were rewritten before the error and exits non-zero. The row that failed is rolled back whole.

## Recovery

The previous labels are not kept. A cleared label can be set again from the dashboard, where `mcpMetadata.set` applies the same rules and stores it in the MCP server configuration.
