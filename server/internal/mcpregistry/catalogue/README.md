# MCP catalogue entries

The Speakeasy MCP catalogue is authored here as files. Each entry is a directory under `entries/` named after its server name, so `app.linear/mcp` lives in `entries/app.linear/mcp/`. The files are embedded in the server binary and applied to the registry at worker startup (the `mcp-catalogue` startup seed, also runnable with `gram app-seed --name mcp-catalogue`).

Agents adding or updating entries should also follow the `authoring-catalogue-entries` skill (`.agents/skills/authoring-catalogue-entries/SKILL.md`), which covers auth discovery, icons, Okta names and secrets follow-ups.

See `docs/design/code-driven-mcp-catalogue.md` for the wider plan.

This directory is the source of truth for every entry in it. On each deploy that changes these files, the seed makes each entry's registry record match its default version and `published` flag. It keeps the row ID, which installations reference, and the first publication time. Anything stored that differs is replaced and logged as drift (`mcp catalogue seed replaced registry drift`). All entries are written in one transaction, so one invalid entry, an Okta name another entry claims or a record over the stored size limit changes nothing.

The admin registry editor and Admin MCP refuse to create, edit, publish or unpublish entries named here, and point at this directory instead. The seed publishes `icon.svg` and `icon-dark.svg` as the light and dark catalogue icons (`com.speakeasy.ai/icons`). Both slots are read-only for staff once the stored entry is code-owned, even when the files are absent. A live promotion overlay keeps its icon controls until code takes over. The seed never removes entries: deleting an entry's directory unpublishes the entry on the next deploy and hands it back to staff, and existing installs keep working.

## Add an entry

1. Pick the server name. Use the vendor's reversed domain and `mcp`, for example `com.example/mcp`. Names are immutable once deployed.
2. Create `entries/<name>/entry.json`:

   ```json
   {
     "published": true,
     "defaultVersion": "1.0.0"
   }
   ```

3. Create `entries/<name>/versions/1.0.0.json` with the record, in the MCP Registry `ServerResponse` shape:

   ```json
   {
     "server": {
       "name": "com.example/mcp",
       "title": "Example",
       "description": "Example's hosted MCP server for widgets.",
       "version": "1.0.0",
       "websiteUrl": "https://example.com",
       "remotes": [
         { "type": "streamable-http", "url": "https://mcp.example.com/mcp" }
       ]
     },
     "_meta": {
       "com.speakeasy.ai/catalog": {
         "documentationUrl": "https://example.com/docs/mcp"
       }
     }
   }
   ```

   Add OAuth fields such as `supportsDcr` only from `mise run catalogue:discover <endpoint> [<endpoint>...]`, which runs the platform's own discovery (see the skill). Pass every listed remote in one invocation, because the fields apply to the whole entry.

4. Run `mise run test:server ./internal/mcpregistry/catalogue/`. `TestEmbeddedCatalogueIsValid` is the gate.

## Files in an entry

| File                        | Required | Contents                                                                                                                                                                                                                                                                                                                                                 |
| --------------------------- | -------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `entry.json`                | yes      | `published`, `defaultVersion`, optional `secrets` and `clearIcons`. Unknown fields fail.                                                                                                                                                                                                                                                                 |
| `versions/<version>.json`   | yes      | One record per version. `server.name` and `server.version` must match the directory and file name.                                                                                                                                                                                                                                                       |
| `icon.svg`, `icon-dark.svg` | no       | Curated light and dark SVG icons, at most 256 KiB, one well-formed SVG-namespace root, no DOCTYPE. They must also pass the platform image upload allowlist: paths, basic shapes and local clip paths only, with no scripts, event handlers, styles, links, embedded content or external references. The dashboard shows them in place of `server.icons`. |
| `server-icon.png`           | no       | PNG the seed publishes as `server.icons` on versions that list none: at most 256 KiB, 16 to 1024 pixels per side, a complete PNG. Each environment stores it under its own asset URL, so none is committed. It is an error if every version lists its own icons.                                                                                         |

Any other file fails validation.

### Clear a curated SVG icon

To remove a published dark icon, delete `icon-dark.svg` if present and add `"clearIcons": { "dark": true }` to `entry.json`. Use `"light": true` for `icon.svg`, or set both to `true` to clear both. An entry can't supply a file and clear that same slot. To publish a new file in a cleared slot, remove that slot's clear flag.

A slot with neither a file nor a clear flag keeps its stored icon. If there's no icon store, explicit clears still apply, but slots with files keep their stored icons instead of being replaced. If an upload fails, the seed fails before updating the registry. The flags don't affect the `server.icons` fallback or `server-icon.png`.

## Records

Records are checked against `../contract/record.schema.json` and the Speakeasy extensions in `../contract/speakeasy-registry.schema.json`, plus the rules in `../validation.go`. Every version must list at least one `https://` `streamable-http` endpoint in `server.remotes`, the only kind the dashboard installer connects to; other transports may be listed too. Keys are matched exactly as written, so `Name` or `Remotes` do not count as `name` or `remotes`. The startup seed validates every version before its first write, so an invalid file stops the seed before it changes anything. Errors that only the database can detect, such as an Okta name another entry already claims or a record over the stored size limit, fail the whole sync and write nothing. The useful `_meta` namespaces are:

- `com.speakeasy.ai/catalog`: `documentationUrl`, `supportsDcr`, `supportsCimd`, `authSetup`, `authDiscoveryStatus`. Only set `supportsDcr` when the authorization server metadata publishes a registration endpoint; omit it rather than writing `false`.
- `com.speakeasy.ai/okta`: Okta Integration Network mapping. `oinNames` are the public OIN catalogue keys (`linear`) or integrator keys (`integrator-<id>_<key>_<n>`). Each name may be claimed by one entry across the catalogue. `xaaIssuer` is the authorization server Okta accepts as the Cross App Access audience; leave Cross App Access fields out until verified against a tenant.
- `com.speakeasy.ai/icons` and `com.speakeasy.ai/registry` are managed by the server. Validation rejects them in any version.

Use only public vendor information: never customer names, tenant data, private endpoints or credentials.

## Versions

Edit an existing version in place for inconsequential changes: title, description, documentation URL and most `_meta`. Add a new version file and move `defaultVersion` for consequential changes: server URLs (`server.remotes`) or the auth fields in `_meta."com.speakeasy.ai/catalog"` (`supportsDcr`, `supportsCimd`, `authSetup`, `authDiscoveryStatus`). An install records the version it was created from when its URL matches a concrete remote of that version, and keeps it. When a published entry's default moves to a newer version, admins of recorded installs are offered an upgrade, either in place or by reinstalling. The `authoring-catalogue-entries` skill lists the exact rules. Staff can move installs between versions with the Admin MCP catalogue version tools, for example before a vendor shuts an old endpoint down. Keep every version file that installs may still use.

CI enforces this: `mise run catalogue:check-edits -base <ref>` fails when a version file that exists on the base has any of those fields changed in place. Formatting, key order and every other field may change freely, and new version files are not compared.

## Export entries from an environment

`mise run catalogue:export` copies the entries in an environment's registry into this directory, so entries staff created in the admin editor, through Admin MCP or by promotion can be reviewed and committed. It reads the environment's database and asset storage directly, inside one read-only, repeatable-read transaction, so entries, promotion state and icon eligibility all come from the same snapshot. It never writes to the environment. It is an offline operator tool (`server/cmd/tools/catalogue_export`), not part of the server binary or image.

1. Get temporary read-only access to the environment's database and to read objects in its assets bucket (for production, request it through Conductor 1). Use a read-only database role.
2. Sign in with `gcloud auth application-default login`, so the asset storage client can read the bucket, and connect to the database (for example through the Cloud SQL Auth Proxy, with IAM database authentication).
3. From the repository root, run the export. Every target is a flag with no environment fallback, so it cannot silently pick up your local stack's settings:

   ```sh
   mise run catalogue:export \
     -database-url 'postgres://<read-only user>@127.0.0.1:<proxy port>/<database>' \
     -assets-uri gs://<assets bucket> \
     -asset-url https://<public asset host>
   ```

   `-database-url` must name the host, port and database, and the tool refuses to run while `PGHOST`, `PGPORT`, `PGDATABASE`, `PGSERVICE`, `PGOPTIONS`, `STORAGE_EMULATOR_HOST` or similar target variables are set. It reads the `public` schema unless `-schema` names another one; production keeps these tables in `gram`, so add `-schema gram` there. If the role needs a password, set it in `PGPASSWORD` rather than in `-database-url`, so it stays out of shell history and process listings. Add `-convert <name>` (repeatable) for promoted entries you have reviewed.

4. Read the report and review the diff before committing. The command exits non-zero if any entry was refused or failed, a stored icon is missing, or the result does not validate.

What the export does:

- Writes `entry.json`, `versions/<version>.json` and the stored icons for every entry, published or not. The server-managed `_meta` namespaces are removed; everything else is kept as stored.
- Updates existing entries in place. Secret declarations, icon clear flags, other versions and icons it does not replace are kept, and files whose content already matches are not rewritten. If the environment still has an icon in a slot that `entry.json` clears, the export warns and leaves that slot empty. It also warns when a version changes in place or `defaultVersion` moves, so a reviewer can check whether the change needs a new version instead. Version files and icons are written before `entry.json`, so a failed run leaves every entry loadable.
- Never writes a platform image URL (`/rpc/assets.serveImage?id=…`), because asset IDs belong to one environment. A platform-hosted PNG that is a version's only `server.icons` item is saved as `server-icon.png` and removed from the version; it is read under the same rules as SVG icons below, with PNG in place of SVG, and must pass the `server-icon.png` checks. Any other platform-hosted icon is dropped and reported as missing, and an entry with a platform image URL anywhere else fails.
- Lists promoted entries without writing them. They came from customer deployments, so they stay database entries until someone reviews them for customer details and passes each name to `-convert`.
- Refuses any entry that could put private details in the repository. It checks the whole record, not only the endpoints: any input marked secret that has a value, default or choices; any connection header value; any URL with credentials, a credential-like or malformed query, or a host that is not a public DNS name, including remote URLs after substituting their configured variable values; non-https remotes; and connection fields it cannot inspect, such as a malformed `headers` or a key that differs only in case. Reasons name the field, never the value. Fix those in the environment, or author the entry by hand.
- Fails entries it cannot represent as files, such as a version longer than the file name rule allows, and stops before writing anything if two paths would differ only in case.
- Validates the result like CI does, leaving the files in place to fix.

An icon is read only when its metadata names an SVG, its source is the canonical image URL for an asset on `-asset-url`, and that asset is a public, non-deleted platform SVG: the same rules the registry applies when an icon is saved. The bytes come straight from asset storage, and then pass the same SVG checks as authored icons. A stored icon that fails any of this is reported as missing; the rest of the entry is still written, and the run exits non-zero so the icon is fixed in the environment or added by hand.

## Secrets

Declare values an entry needs per environment, never the values themselves:

```json
{
  "published": true,
  "defaultVersion": "1.0.0",
  "secrets": [
    {
      "key": "oauth_client",
      "description": "The Speakeasy OAuth app registered in the vendor's developer console.",
      "required": true,
      "kind": "oauth_client",
      "issuer": "vendor"
    }
  ]
}
```

Keys are lowercase snake case and unique within the entry, and an entry declares at most 20 slots. The only supported `kind` is `oauth_client`: `issuer` is the slug of the global OAuth issuer whose global client holds the app's credentials. Staff create that issuer and client in each environment. `kind: "value"` is reserved and fails CI.

A slot is set in an environment once its issuer has a live global client that can sign in (a confidential client needs its secret stored). Until every required slot is set, the entry is hidden from the catalogue and Okta suggestions, and installs of it are refused. Installs don't use the global client yet: that is deferred to AGE-3913 PR 2.

When you add or change a slot, a human needs to set it up in each environment: agents write the ticket for it under "Tickets to file" (see the `authoring-catalogue-entries` skill) instead of filing it, and a person files it.
