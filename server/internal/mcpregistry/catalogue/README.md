# MCP catalogue entries

The Speakeasy MCP catalogue is authored here as files. Each entry is a directory under `entries/` named after its server name, so `app.linear/mcp` lives in `entries/app.linear/mcp/`. The files are embedded in the server binary and applied to the registry at worker startup (the `mcp-catalogue` startup seed, also runnable with `gram app-seed --name mcp-catalogue`).

See `docs/design/code-driven-mcp-catalogue.md` for the wider plan. Today the seed creates missing entries and fills gaps in existing ones. It does not yet overwrite staff edits, change publication of an existing entry, or remove entries.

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
         "documentationUrl": "https://example.com/docs/mcp",
         "supportsDcr": true
       }
     }
   }
   ```

4. Run `mise run test:server ./internal/mcpregistry/catalogue/`. `TestEmbeddedCatalogueIsValid` is the gate.

## Files in an entry

| File                        | Required | Contents                                                                                                           |
| --------------------------- | -------- | ------------------------------------------------------------------------------------------------------------------ |
| `entry.json`                | yes      | `published`, `defaultVersion`, optional `secrets`. Unknown fields fail.                                            |
| `versions/<version>.json`   | yes      | One record per version. `server.name` and `server.version` must match the directory and file name.                 |
| `icon.svg`, `icon-dark.svg` | no       | Curated light and dark SVG icons, at most 256 KiB, one well-formed SVG-namespace root, no DOCTYPE. Not served yet. |

Any other file fails validation.

## Records

Records are checked against `../contract/record.schema.json` and the Speakeasy extensions in `../contract/speakeasy-registry.schema.json`, plus the rules in `../validation.go`. Every version must list at least one `https://` `streamable-http` endpoint in `server.remotes`, the only kind the dashboard installer connects to; other transports may be listed too. Keys are matched exactly as written, so `Name` or `Remotes` do not count as `name` or `remotes`. The startup seed validates every version before its first write, so an invalid file stops the seed before it changes anything. Errors that only the database can detect, such as an Okta name another entry already claims or a record over the stored size limit, still stop the seed part way, after earlier entries are written. The useful `_meta` namespaces are:

- `com.speakeasy.ai/catalog`: `documentationUrl`, `supportsDcr`, `supportsCimd`, `authSetup`, `authDiscoveryStatus`. Only set `supportsDcr` when the authorization server metadata publishes a registration endpoint; omit it rather than writing `false`.
- `com.speakeasy.ai/okta`: Okta Integration Network mapping. `oinNames` are the public OIN catalogue keys (`linear`) or integrator keys (`integrator-<id>_<key>_<n>`). Each name may be claimed by one entry across the catalogue. `xaaIssuer` is the authorization server Okta accepts as the Cross App Access audience; leave Cross App Access fields out until verified against a tenant.
- `com.speakeasy.ai/icons` and `com.speakeasy.ai/registry` are managed by the server. Validation rejects them in any version.

Use only public vendor information: never customer names, tenant data, private endpoints or credentials.

## Versions

Edit an existing version in place for inconsequential changes: title, description, documentation URL and most `_meta`. Add a new version file and move `defaultVersion` for consequential changes: server URLs (`remotes`) or `supportsDcr`. Existing installations keep the version they were created from once version history is served (AGE-3912). Until then only the default version is applied.

## Secrets

Declare values an entry needs per environment, never the values themselves:

```json
{
  "published": true,
  "defaultVersion": "1.0.0",
  "secrets": [
    {
      "key": "oauth_client_secret",
      "description": "Client secret of the Speakeasy OAuth app in the vendor's developer console.",
      "required": true
    }
  ]
}
```

Keys are lowercase snake case and unique within the entry. Storing and enforcing values lands in AGE-3913. When you add or change a slot, file a Linear ticket for a human to set the value in each environment.
