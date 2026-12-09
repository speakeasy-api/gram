---
name: authoring-catalogue-entries
description: Use when adding an MCP server to the Speakeasy MCP catalogue, updating an existing catalogue entry (title, description, docs URL, icon, remote URL, OAuth/DCR support, Okta OIN mapping, secrets), or handling a factory or intake ticket such as "Add <vendor>'s MCP server to the catalogue". Covers files under server/internal/mcpregistry/catalogue/entries/, entry.json, versions/<version>.json, server-icon.png, supportsDcr, authSetup, oinNames, TestEmbeddedCatalogueIsValid.
---

# Authoring catalogue entries

A catalogue entry is a directory of files under `server/internal/mcpregistry/catalogue/entries/<server name>/`. `server/internal/mcpregistry/catalogue/README.md` is the format reference: read it first. This skill covers the decisions it leaves open.

**Core rule: every field needs evidence, and anything you cannot prove is left out.** An omitted field degrades gracefully (the dashboard shows "unknown" or skips the feature). A wrong field misleads installers, and a wrong Okta name can stop the startup seed in every environment.

Many existing entries hotlink `server.icons` and have no auth fields. They predate these rules, so don't copy those parts into new entries. Auth fields go in `_meta."com.speakeasy.ai/catalog"` and Okta fields in `_meta."com.speakeasy.ai/okta"` (for example `"com.speakeasy.ai/okta": { "oinNames": ["asana"] }`).

## Quick reference

| Field                                                             | Set it when                                                                                                                                                       | Otherwise                                                                                                                                                          |
| ----------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `server.name`                                                     | Always: vendor's reversed domain + `/mcp` (`com.asana/mcp`). Immutable once deployed.                                                                             | n/a                                                                                                                                                                |
| `server.description`                                              | Always: `"<Vendor>'s hosted MCP server for <a, b, and c>."`, at most 100 characters                                                                               | n/a                                                                                                                                                                |
| `remotes`                                                         | Every current endpoint from vendor docs. At least one `https` `streamable-http`. Leave out deprecated or shut-down endpoints.                                     | n/a                                                                                                                                                                |
| `supportsDcr`, `supportsCimd`, `authSetup`, `authDiscoveryStatus` | `mise run catalogue:discover` exits 0 for every remote                                                                                                            | Leave all four out. Never write `false`.                                                                                                                           |
| Icon                                                              | You downloaded the vendor's PNG and committed it as `server-icon.png`                                                                                             | Leave out `server.icons`. Never add a hotlink to a CDN URL with format transforms (`f_auto`).                                                                      |
| `com.speakeasy.ai/okta`                                           | The OIN app `name` is proven (see Okta)                                                                                                                           | Leave out the whole block                                                                                                                                          |
| `xaaIssuer`, `xaaSignOnModes`                                     | Verified against an Okta tenant                                                                                                                                   | Omit `xaaIssuer`. Omitted `xaaSignOnModes` means SAML **and** OIDC, so with an Okta block and no verified modes write `"xaaSignOnModes": []`. List as a follow-up. |
| `entry.json` `secrets`                                            | Speakeasy itself holds a per-environment value (for example our OAuth app's client secret)                                                                        | No `secrets`. Customer-registered OAuth apps are not secrets.                                                                                                      |
| `published`                                                       | `true` for a new public entry where every listed remote is installable as written (or through a supported per-account setup flow). Leave out remotes that aren't. | `false` when a required secret slot has no way to be set yet (until AGE-3913), or no remote is installable. Say why in the PR, and name who publishes it later.    |

## Workflow

1. **Check for an existing entry.** `git grep -n -i '<vendor domain>' server/internal/mcpregistry/catalogue/entries` for the name, endpoint host and OIN name. If an entry exists, follow "Updating" below (and run the wizard check in "Guided setup wizards" first if `remotes` change), and if it already matches the ticket, change nothing and report its path. If another entry already claims the endpoint, stop and report it. Staff-created entries (including unpublished ones) only exist in deployed registries, so for a new entry, ask staff in the PR to confirm the exact `server.name` is not in any live registry before merging.
2. **Write `entry.json` and `versions/1.0.0.json`** from the README template, following the fields in the quick reference.
3. **Discover auth** (next section) and set the four auth fields only if discovery is complete.
4. **Icon.** Download the vendor's square PNG logo (apple-touch-icon or brand kit), save it as `server-icon.png` and check it with `file server-icon.png`. It must be a PNG, 16 to 1024 px per side and at most 256 KiB. CI decodes it fully. Leave out `server.icons` so the seed publishes the file. If you can't download and check it, ship without an icon and list it as a follow-up.
5. **Validate:** `mise run test:server ./internal/mcpregistry/catalogue/ -run TestEmbeddedCatalogueIsValid`, then `mise run test:server ./internal/mcpregistry/...`. Both start a PostgreSQL test container, so they need a working Docker runtime (the local stack doesn't need to be awake).
6. **Changeset:** for a new entry, or a changed endpoint, auth fields or icon, add `.changeset/<slug>.md` with `"server": patch` and one sentence in the product's voice ("Asana's hosted MCP server is now in the MCP catalogue."). Title, description and docs-link edits need none.
7. **PR:** follow the `pull-request` skill. Put the evidence for each auth and Okta decision in the description, along with any endpoints you left out and the follow-ups.

## Auth discovery

Run the platform's own discovery (`catalogauth.Discover`, the same code staff promotion and the dashboard use) with every remote you list:

```sh
mise run catalogue:discover https://mcp.example.com/mcp https://mcp.example.com/other
```

Pass one argument per remote; the second URL above is only an example of a second remote.

- **Exit 0:** paste the printed JSON into `_meta."com.speakeasy.ai/catalog"` unchanged, and quote the output in the PR. It labels remotes by position, not URL.
- **Exit 2:** discovery was partial or unavailable, or the remotes disagree. Leave all four auth fields out and quote the output in the PR. If the remotes disagree, list only the vendor's recommended one, or keep them all without auth fields.
- **Exit 1:** usage or build error. Fix it and re-run.
- Only pass public vendor endpoints. Never put a tenant URL or credentials in the command or the PR.
- Don't hand-edit the OAuth output, work it out from `curl`, or set it from vendor docs. Docs saying "DCR not supported" are context for the PR, not a replacement.
- **No auth is the one exception to the command.** `catalogue:discover` only checks OAuth metadata. If the vendor's docs say the tools work without credentials on every listed remote, write `"authSetup": "none", "authDiscoveryStatus": "not_required"` with no capability flags, and link the docs in the PR. A successful unauthenticated `initialize` is not enough.

If the vendor limits DCR to an allowlist of approved clients (its docs say so, or the registration endpoint returns 403), leave the auth fields out even when a `registration_endpoint` is advertised. Say in the PR that Speakeasy has to be allowlisted, and ask the reviewer whether to publish now or set `"published": false` until it is.

## Okta

`oinNames` must be the Okta app `name` (the OIN key), not the okta.com/integrations URL slug. They often differ: Box is `boxnet`, Zoom is `zoomus` and Miro is `realtime_board`. Accept only:

- a key quoted in Okta's own documentation or API examples for that app, or
- a key read from a tenant's `GET /api/v1/apps`.

Each name may belong to one entry across the whole catalogue, and a clash stops the seed part way. CI only catches clashes between files. A staff-created entry in a deployed registry can also hold the key, so in the PR, ask staff to confirm that no live entry claims it. If you can't prove the key, leave out the block and add a follow-up: "Confirm the Okta OIN key for <vendor> in a tenant".

## Secrets

Declare a slot only for a value Speakeasy holds per environment. Use lowercase snake case keys, set `"required": true` unless the entry works without the value, and write a description that says where a human gets the value. You never see or write values. Until AGE-3913 lands, the seed publishes an entry regardless of its secrets, so set `"published": false` on a new entry with a required slot. For every slot added or changed, file a Linear ticket (team Control Plane) using this template:

```md
Title: Set catalogue secret <entry name> / <key> in each environment

<entry name> declares the `<key>` secret slot in PR <link>.

- What: <description from entry.json>
- Where to get it: <vendor console page>
- Set it in: dev, staging, production (the write-only admin UI lands with AGE-3913)
- Once AGE-3913 lands, the entry is hidden in an environment until this is set (required slots only).
- If the entry shipped with `"published": false`: publishing is a separate step for the publication owner, who confirms it is intended, every required slot is set, every listed remote installs, and nothing else is holding it.
```

## Updating an entry

- **Edit the version file in place** for title, description, docs URL, icon and most `_meta`.
- **Add a new version file and move `defaultVersion`** when `remotes` or any auth field changes: bump the major version (`1.0.0` becomes `2.0.0`, so `versions/2.0.0.json` with `server.version` `2.0.0`). Keep the old version file.
- In the new version, re-run auth discovery for the new endpoint, and never copy the old auth fields. Carry the existing icon (even a transformed hotlink, since the ban only applies to icons you add), Okta block and docs link forward unchanged unless you have evidence that they changed. Replacing a hotlinked icon with `server-icon.png` is a follow-up, not a reason to drop it. If the endpoint host changes, drop `xaaIssuer` unless you can re-verify it. Keep an existing `xaaSignOnModes` restriction (never widen it by omitting it), and list both as a follow-up.
- List the endpoints the vendor currently documents. If the vendor tells users to migrate, list only the recommended endpoint and name the others in the PR.
- **Deployed environments don't pick up updates yet.** Until code becomes authoritative (AGE-3911), the seed only creates missing entries and fills some empty fields on existing ones, never the stored remotes. Most changes to an existing entry only reach new environments; say so in the PR.
- **Until AGE-3911 ships, endpoint, auth-field and Okta changes to an existing entry are blockers.** The seed could attach metadata verified for a new endpoint, or new Okta names without your `xaaSignOnModes` restriction, to the stored entry, and the registry editor can't change a stored endpoint. Don't make the change: stop and report the entry as blocked on AGE-3911, with your evidence (and file the wizard ticket too if the wizard check failed). The new-version steps above apply once it ships.
- **Publication changes need staff.** For a catalogue-wide decision (take an entry down everywhere, or publish it everywhere), set `published` in `entry.json` so new environments match, and until AGE-3911 ships, ask staff in the PR to change the existing row in each environment. For a change in one environment only, don't edit files: report it for staff to make in the registry admin. Once AGE-3911 ships, `entry.json` is the only switch for code-owned entries (the admin can't change them), so a one-environment change is blocked; report it as such.
- Never rename `server.name`.

## Guided setup wizards

Some entries have a bespoke setup wizard in the dashboard (Slack, GitHub, Salesforce, Snowflake and Okta today). Two functions decide which wizard a URL gets: `setupProviderForUrl` in `client/dashboard/src/pages/mcp/x/setup/provider-setup.ts` and `accountCatalogProvider` in `client/dashboard/src/pages/catalog/account-provider.ts` (plus the helpers they call in `client/dashboard/src/pages/catalog/provider-setup/`). Before changing `remotes`, read those functions and check whether the current or the new URL is recognised. A plain grep isn't enough: unrelated files such as logos mention vendor names, and some matchers use domain suffixes.

For new entries and updates alike, never list a concrete endpoint next to an account-template remote (Okta, Snowflake) in the same entry: account setup can replace the chosen URL with the template. Report it as blocked and file a ticket instead.

If the current URL is recognised and the new one isn't (or would get a different wizard):

- Treat it as a blocker. File a Linear ticket (team Control Plane) titled "Update the <vendor> guided setup wizard for <new endpoint>". Say in it that the wizard must keep recognising the old URL as well as the new one, because installed servers store the URL they were installed with, and that setup should be checked on an existing install and a new one.
- Until AGE-3911 ships, the endpoint change is blocked anyway (see "Updating an entry"): file the ticket, open no catalogue PR, and report the change as blocked on both. After it ships, open the PR as a draft with "Blocked: guided setup wizard matches this endpoint (<ticket>)" at the top, and leave it as a draft until the wizard change merges.
- Don't edit wizard code, even to unblock yourself. Wizard changes need design approval (see the `implementing-mcp-provider-setup` skill).

Wizards are built by people, not by you. First check that the entry has no wizard (above) and no open "Propose a guided setup wizard" ticket. Then, when an entry meets **both** of these, file a Linear ticket (team Control Plane) titled "Propose a guided setup wizard for <vendor>" and link it in the PR:

- Setup needs steps outside Speakeasy that a user can get wrong and the installer doesn't cover: registering an OAuth app in the vendor's console, choosing scopes, finding an account-specific URL or domain, or running SQL or admin commands. Usually that means `authSetup` is `manual` or the endpoint is per-account.
- The vendor documents those steps clearly enough to turn into numbered instructions. Link the vendor pages in the ticket.

Put the steps you found and the vendor links in the ticket, and point it at the `implementing-mcp-provider-setup` skill. DCR, CIMD and no-auth only settle how a user signs in, so they don't count against a per-account endpoint, which still needs a way to find the URL. Don't file one when automatic sign-in is the only step. If setup is manual but the vendor has no usable instructions, don't file a ticket. List it as a follow-up in the PR.

## Not yours to do

- Converting promoted entries (`catalogue:export -convert`): staff only, after a customer-data review.
- Building or changing guided setup wizards (see above).
- Setup guides in `mcp-setup-docs`. They also match entries by endpoint, so list them as follow-ups when `remotes` change.

## Common mistakes

- Guessing `oinNames` from a URL slug.
- Writing `"supportsDcr": false`, or setting `authSetup` from vendor docs without discovery.
- Hotlinking a transformed CDN icon. It can serve WebP while `mimeType` says PNG.
- Keeping a shut-down `sse` remote because an old guide lists it.
- Declaring secrets for OAuth apps that each customer registers themselves.
- Customer names, tenant URLs or credentials anywhere in files, branch names or PR text: the repository is public.
