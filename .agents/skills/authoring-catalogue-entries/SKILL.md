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
| `published`                                                       | `true` for a new public entry where every listed remote is installable as written (or through a supported per-account setup flow). Leave out remotes that aren't. | `false` when no remote is installable. Say why in the PR, and name who publishes it later. A missing required secret hides the entry by itself.                    |

## Workflow

Before step 1, read every link in the ticket (vendor docs, help-centre articles, announcements, earlier tickets). In the PR description, account for every source: say what it established or why you couldn't read or use it. Cite a URL only if it is safe to publish. For internal or sensitive sources, use a bare ticket ID when safe or a neutral label such as "internal intake note 1", plus a sanitised summary or reason. Never copy internal URLs, URL slugs or query strings containing customer identifiers, or other confidential details into the PR.

1. **Check for an existing entry.** `git grep -n -i '<vendor domain>' server/internal/mcpregistry/catalogue/entries` for the name, endpoint host and OIN name. If an entry exists, follow "Updating" below (and run the wizard check in "Guided setup wizards" first if `remotes` change). If it already matches the ticket, report its path without changing it, but still handle any assigned guide in step 7. If another entry already claims the endpoint, stop and report the conflict before publishing. Staff-created entries (including unpublished ones) only exist in deployed registries, so ask staff to check the exact `server.name` before merging. A matching promotion overlay is expected; confirm it belongs to this ticket.
2. **Write `entry.json` and `versions/1.0.0.json`** from the README template, following the fields in the quick reference.
3. **Discover auth** (next section) and set the four auth fields only if discovery is complete.
4. **Icon.** Look for both of these; each file is optional, and an entry ships without an icon only when neither yields a usable asset (list that as a follow-up).
   - **PNG:** the vendor's square PNG logo (the largest apple-touch-icon or a brand-kit PNG, not a small favicon), saved as `server-icon.png` and checked with `file server-icon.png`. It must be a PNG, 16 to 1024 px per side and at most 256 KiB. CI decodes it fully. Leave out `server.icons` so the seed publishes the file.
   - **SVG (ideal when a suitable one exists):** check the vendor's brand, press or media page, and the site's SVG favicon (`<link rel="icon" type="image/svg+xml">` or a `favicon*.svg` the page links). Use it only if the artwork itself is the vendor's square mark when rendered at tile size, never a wordmark: `viewBox` or `width`/`height` are clues, but a wordmark padded onto a square canvas still doesn't qualify. Render it on a light and a dark background. Save it as `icon.svg` only if it reads on a light tile. If it disappears on a dark tile, add the vendor's light variant as `icon-dark.svg`; if the vendor publishes none, leave the SVG out and ship the PNG, because in dark mode the dashboard falls back to `icon.svg` before the PNG. SVGs must use only paths and basic shapes (no scripts, styles, links or embedded images); CI checks this.

   In the PR, say where each icon came from (URL and size), or where you looked when you found no suitable SVG.

5. **Validate:** `mise run test:server ./internal/mcpregistry/catalogue/ -run TestEmbeddedCatalogueIsValid`, then `mise run test:server ./internal/mcpregistry/...`. Both start a PostgreSQL test container, so they need a working Docker runtime (the local stack doesn't need to be awake).
6. **Changeset:** for a new entry, or a changed endpoint, auth fields or icon, add `.changeset/<slug>.md` with `"server": patch` and one sentence in the product's voice ("Asana's hosted MCP server is now in the MCP catalogue."). Title, description and docs-link edits need none.
7. **Setup guide from a promotion intake ticket.** Use the ticket's slug and ownership instructions. If promotion is keeping the guide, don't write another, even if no request is visible yet. If assigned to you, check `mcp-setup-docs` for a published guide, an active request issue or an open PR. Reuse active work and record its link on the intake ticket. Keep the guide task open until the guide is live. If a request closes or a PR closes unmerged, check again for published or active work. If none remains, reopen the task if needed and finish the guide using the same slug. Link the catalogue entry to the guide's published URL, even while its PR is still open (step 8). Step 8 decides when to link, even if an older intake ticket says to wait until the guide is live.
8. **PR:** follow the `pull-request` skill. Put the evidence for each auth and Okta decision in the description, along with any endpoints you left out and the follow-ups, and any tickets this skill asks for (see "Tickets to file"). If the setup guide is still in an open `mcp-setup-docs` PR, set the docs link to the URL it will have once published: `https://www.speakeasy.com/docs/ai-control-plane/guides/<slug>`, where `<slug>` is the guide PR's `guides/<slug>/` directory. The two PRs ship together: the guide PR merges first, then this PR, without waiting for the docs site to rebuild. Add a `## Paired setup guide` section to the AICP PR with the guide PR link, that URL, and: "This URL returns 404 until the guide PR merges and the docs site rebuilds a few minutes later. That is expected: review the guide in the linked PR." Link this PR from the guide PR too. Don't hold the entry, drop the link or plan a follow-up because the URL isn't live yet. If a reviewer only reports the 404, reply with the guide PR and slug and resolve the thread. The `mcp-setup-docs/go` version pin is bumped automatically when `mcp-setup-docs` releases, so it doesn't gate this PR either. Fix the link only if it isn't exactly that URL for the guide PR's directory (same host, `/docs/ai-control-plane/guides/` path and slug). If the guide PR closes unmerged, leave the docs link out until a guide is published.
9. **Guided setup wizard:** decide whether one is needed every time, even when the ticket doesn't mention it (see "Guided setup wizards"). When needed, include the catalogue entry and wizard in one draft AICP PR against `main`. If that PR is already open, add the wizard to its branch. Do not open a stacked wizard PR or leave the wizard for a follow-up. When none is needed, explain why in the AICP PR and in your reply, naming the rule that applies.
10. **Before you reply:** check that the paired setup guide matches the entry. It offers the same endpoints as `remotes`, with no choice the catalogue doesn't offer, the same sign-in path, and the same capability claims. Compare against the published guide or its open PR. If the guide is someone else's (step 7), raise a mismatch on its PR or with its owner instead of editing it. If neither exists, say in the reply and the PR that the guide check wasn't done. Check that every PR you owe is open or merged. When a wizard is needed, verify that the AICP PR contains the wizard and screenshots of each step as `implementing-mcp-provider-setup` asks. Otherwise, verify that it explains why none is needed. Only a browser or local stack that won't run excuses missing screenshots, and the PR must say what blocked it; missing provider credentials don't, since those only limit live sign-in and tool discovery, which you report separately as not verified. If you handed work to background tasks, wait for them, or say in your reply what is still running. Your final reply links every PR and lists what wasn't verified. Never end with only "Done".

## Auth discovery

Run the platform's own discovery (`issuers.OutboundClientSetupDiscoverer` under `issuers.CatalogueOutboundClientSetupPolicy`, the same code staff promotion and the dashboard use) with every remote you list:

```sh
mise run catalogue:discover https://mcp.example.com/mcp https://mcp.example.com/other
```

Pass one argument per remote; the second URL above is only an example of a second remote.

- **Exit 0:** paste the printed JSON into `_meta."com.speakeasy.ai/catalog"` unchanged, and quote the output in the PR. It labels remotes by position, not URL.
- **Exit 2:** discovery was partial or unavailable, or the remotes disagree. Leave all four auth fields out and quote the output in the PR. If the remotes disagree, list only the vendor's recommended one, or keep them all without auth fields.
- **Exit 1:** usage or build error. Fix it and re-run.
- Only pass public vendor endpoints. Never put a tenant URL or credentials in the command or the PR.
- Never register an OAuth client while probing: no test `POST` to a `registration_endpoint`, CIMD document, or token endpoint. A successful registration leaves a permanent client in the vendor's system that nobody owns. An advertised `registration_endpoint` is the evidence; read metadata only (`GET` well-known documents and an unauthenticated MCP request for the challenge).
- Don't hand-edit the OAuth output, work it out from `curl`, or set it from vendor docs. Docs saying "DCR not supported" are context for the PR, not a replacement.
- **No auth is the one exception to the command.** `catalogue:discover` only checks OAuth metadata. If the vendor's docs say the tools work without credentials on every listed remote, write `"authSetup": "none", "authDiscoveryStatus": "not_required"` with no capability flags, and link the docs in the PR. A successful unauthenticated `initialize` is not enough.

If the vendor limits DCR to an allowlist of approved clients (its docs say so, or the registration endpoint returns 403), leave the auth fields out even when a `registration_endpoint` is advertised. Say in the PR that Speakeasy has to be allowlisted, and ask the reviewer whether to publish now or set `"published": false` until it is.

## Okta

`oinNames` must be the Okta app `name` (the OIN key), not the okta.com/integrations URL slug. They often differ: Box is `boxnet`, Zoom is `zoomus` and Miro is `realtime_board`. Accept only:

- a key quoted in Okta's own documentation or API examples for that app, or
- a key read from a tenant's `GET /api/v1/apps`.

Each name may belong to one entry across the whole catalogue, and a clash fails the whole seed, so no catalogue change deploys until it is fixed. CI only catches clashes between files. A staff-created entry in a deployed registry can also hold the key, so in the PR, ask staff to confirm that no live entry claims it. If you can't prove the key, leave out the block and add a follow-up: "Confirm the Okta OIN key for <vendor> in a tenant".

## Secrets

Declare a slot only for a value Speakeasy holds per environment. Use lowercase snake case keys, set `"required": true` unless the entry works without the value, and write a description that says where a human gets the value. You never see or write values.

The only supported `kind` is `oauth_client`: an OAuth app Speakeasy registers with the vendor. Its `issuer` names the slug of the global OAuth issuer that holds the app's client, for example `{"key":"oauth_client","description":"...","required":true,"kind":"oauth_client","issuer":"<vendor>"}`. The slot is set in an environment once staff create that global issuer and its global client there. Until then, an entry with a required slot is hidden from the catalogue and installs of it are refused, so it can ship `"published": true`. `kind: "value"` is reserved and fails CI.

Installs don't use the global client yet (AGE-3913 PR 2 is deferred until a vendor needs it). So don't add an entry that only works with a Speakeasy-registered app. Stop, and in your reply flag that the entry needs AGE-3913 PR 2 first.

For every slot added or changed, add a Control Plane ticket to "Tickets to file" using this template:

```md
Title: Set catalogue secret <entry name> / <key> in each environment

<entry name> declares the `<key>` secret slot in PR <link>.

- What: <description from entry.json>
- Where to get it: <vendor console page>
- Set it in: dev, staging, production, by creating the global OAuth issuer `<issuer>` and its global client
- The entry is hidden in an environment until this is set (required slots only). The admin catalogue view shows each slot as set or missing.
```

## Tickets to file

Don't file Linear tickets yourself, even if you have Linear access. The skill's runs include automated ones that are not allowed to write to Linear, so a person files every ticket from your text.

Write each ticket the skill asks for ready to paste: the team, the title, and the body in a fenced block. Always put them in your reply, so whoever started the work sees them. If you open a PR, also put them in a `## Tickets to file` section of its description. When the request ends without a PR (for example, it is blocked before any change), the reply alone is the handoff. Where the skill says to name a ticket in the PR (such as the draft blocker line), write "see Tickets to file" until a person files it and edits the PR to link it.

## Updating an entry

- **Edit the version file in place** for title, description, docs URL, `server.icons` and most `_meta`. Curated SVGs are entry-wide files. To retire one, delete its file and set `clearIcons.light` (for `icon.svg`) or `clearIcons.dark` (for `icon-dark.svg`) to `true` in `entry.json`. Absence alone keeps the stored icon. Remove the flag before adding a replacement file in the same slot.
- **Add a new version file and move `defaultVersion`** when `remotes` or any auth field changes: bump the major version (`1.0.0` becomes `2.0.0`, so `versions/2.0.0.json` with `server.version` `2.0.0`). Keep the old version file. CI fails a PR that changes `remotes` or an auth field in a version file that already exists on main. Run `mise run catalogue:check-edits` before pushing to catch it.
- In the new version, re-run auth discovery for the new endpoint, and never copy the old auth fields. Carry the existing icon (even a transformed hotlink, since the ban only applies to icons you add), Okta block and docs link forward unchanged unless you have evidence that they changed. Replacing a hotlinked icon with `server-icon.png` is a follow-up, not a reason to drop it. If the endpoint host changes, drop `xaaIssuer` unless you can re-verify it. Keep an existing `xaaSignOnModes` restriction (never widen it by omitting it), and list both as a follow-up.
- List the endpoints the vendor currently documents. If the vendor tells users to migrate, list only the recommended endpoint and name the others in the PR.
- **Endpoints on `catalog.speakeasy.com` are Speakeasy-hosted servers** (for example the `com.speakeasy/google-*` entries). That domain is only reachable on Speakeasy's internal network, so an endpoint there that doesn't resolve or connect from your environment is not evidence either way: a failure from your sandbox looks the same whether the server is healthy or broken. Never replace it with the vendor's own MCP endpoint, and don't treat a setup guide for the vendor's server as documenting the same server: they are different products. If a ticket asks for that change, don't make it. Put a ready-to-paste ticket response in your reply explaining why the vendor substitution is wrong. If the ticket only has sandbox reachability failures, say they are inconclusive. If it has credible evidence of an outage (for example, errors reported from inside Speakeasy's network), say so and refer it to the hosted server's owners to verify internally.
- **Every deploy applies the files.** The seed replaces each stored entry with its default version and `published` flag in every environment (older version files stay available to the installs on them), and logs anything it overwrote as drift. Staff can't edit code-owned entries in the registry admin, including either SVG slot. A live promotion overlay stays icon-editable until the seed replaces it with the code-owned entry.
- **When sign-in changes, check a fresh install follows it.** A new auth field value (for example `authSetup` becoming `manual` because the vendor rejects our callback) only helps if Catalogue Add reads it. On the local stack, add the entry fresh from the catalogue and go through every sign-in option it offers. For `manual`, no option may attempt automatic registration, and each one must reach its intended end: credential entry for a customer-owned client, or a documented handoff such as Salesforce's "Use Speakeasy's app" support path. If any option still registers automatically, fix the install path in the same PR or report it as blocked. Don't rely on the field alone.
- **Endpoint and auth-field changes use the new-version steps above.** Okta fields are edited in place. New installs get the new default. Existing installs stay on the version they were installed from, which is why the old version file must stay.
- **Say in the PR what happens to existing installs.** When the entry is published and the new default is a newer version, admins of installs that recorded their version see "Upgrade available" on the server's overview:
  - **One-click upgrade** when all of these hold:
    - Each of the four auth fields (`supportsDcr`, `supportsCimd`, `authSetup`, `authDiscoveryStatus`) has the same value in both versions, or is absent from both.
    - The new version lists no templated URL.
    - The install's remote maps to exactly one remote of the same transport in each version: the same URL (ignoring a trailing slash) if the new version still lists it, otherwise the only remote of that transport.
    - That remote keeps its header definitions.

    If the URL changes, users may need to sign in again.

  - **Reinstall** otherwise. The banner tells admins to reinstall from the catalog. Name what blocks the upgrade: the field or header that changed, or the remote that has no single match.
  - If the new version drops a remote that installs may use, such as a regional one, say what happens to those installs under the rules above: one-click onto the remaining remote, or reinstall.
  - Installs without a recorded version get no prompt. That covers older installs until the version backfill records theirs, and installs whose URL matches no concrete remote of their version, such as account-template URLs.
- **If the vendor is shutting the old endpoint down**, add a Control Plane ticket to "Tickets to file" titled "Move <entry name> installs from <old version> to <new version>". Say in it that the old endpoint stops working on <date, if the vendor gives one>, and that staff should move installs with the Admin MCP catalogue version tools before then. If the PR says installs need a reinstall, say instead that the tool can't move them, so their admins need to reinstall before the cutoff. Don't move installs yourself.
- **Moving an OIN name to another entry:** also delete it from every retained version file of the entry giving it up. CI checks claims across all versions, not only defaults, so a name left in an old version fails as claimed twice. Editing Okta fields in an old version in place is allowed.
- **Publication is `entry.json` only.** Set `published` there, and it applies in every environment on the next deploy. A change for one environment only isn't possible for a code-owned entry: report it as blocked.
- Never rename `server.name`.

## Guided setup wizards

Some entries have a bespoke setup wizard in the dashboard (Slack, GitHub, Salesforce, Snowflake and Okta today). Two functions decide which wizard a URL gets: `setupProviderForUrl` in `client/dashboard/src/pages/mcp/x/setup/provider-setup.ts` and `accountCatalogProvider` in `client/dashboard/src/pages/catalog/account-provider.ts` (plus the helpers they call in `client/dashboard/src/pages/catalog/provider-setup/`). Before changing `remotes`, read those functions and check whether the current or the new URL is recognised. A plain grep isn't enough: unrelated files such as logos mention vendor names, and some matchers use domain suffixes.

For new entries and updates alike, never list a concrete endpoint next to an account-template remote (Okta, Snowflake) in the same entry: account setup can replace the chosen URL with the template. Report it as blocked and add a ticket to "Tickets to file" instead.

After any change to those functions or their helpers, run the cross-provider checks in `implementing-mcp-provider-setup` ("Factory-built wizards"), including on review fixes. A matcher change for one vendor can make unrelated entries show as **Added**.

When changing a catalogue endpoint, include any required matcher and wizard changes in the same AICP PR as the endpoint change. If the existing wizard loads, saves and connects with the new URL unchanged, update only the matching if needed. Some wizards build the URL themselves (Okta builds `<org>/mcp`), so check the save path rather than trusting the matcher. If the new endpoint needs different setup steps, update the wizard in the same PR. Keep matching the old URL for existing installs, cover both URLs in the matcher tests, and verify Catalogue Add → Setup for the new default before publishing it.

Build a guided setup wizard whenever setup involves something vendor-specific that the generic Add flow doesn't guide. Check first that the entry has no wizard (above). Each wizard is bespoke: design it around what setting up that vendor's MCP actually involves, and aim for the best setup experience rather than the shape of an existing wizard. As a starting point:

- **Vendor-side steps** (registering an OAuth app in the vendor's console, choosing scopes, finding an account-specific URL or domain, running SQL or admin commands; usually `authSetup` is `manual` or the endpoint is per-account): guide the user through each step, built from the vendor's docs and linked to them, then sign-in and a connection test.
- **Self-registering sign-in** (DCR or CIMD): the generic Add flow already handles sign-in and registration, so build a wizard only when it would leave vendor-specific setup or troubleshooting unguided. For example: a per-account endpoint whose URL the user has to find (DCR and CIMD only settle how a user signs in), an admin approval, allowlist or toggle in the vendor's console, or a sign-in failure the vendor documents as common. The wizard then covers those, plus sign-in and the connection test. With none of these, build no wizard.
- **No auth:** on a fixed endpoint there is nothing to set up, so build no wizard. On a per-account endpoint, build a wizard that finds the URL, keeps identity mode `none` and checks that tools load without sign-in. Never route it through upstream sign-in or the OAuth connection test. Today the Add flow doesn't reach a wizard for a no-auth install before the URL is known, so the AICP PR must show Add → Setup working for this entry. If it can't, keep the entry unpublished and add a ticket to "Tickets to file".

If setup needs vendor-side steps the vendor doesn't document well enough to turn into instructions, don't guess them. An optional step can be left out and listed as a follow-up in the PR. If a mandatory step has no vendor source, don't build the wizard yet: a wizard hides the written setup-guide callout, so users would reach a dead end. List it as a follow-up instead.

Build and review the catalogue entry and its wizard in the same AICP PR, following the `implementing-mcp-provider-setup` skill. To test an unpublished entry through Catalogue Add → Setup, temporarily set `published: true` in your local checkout and reseed your local stack so the entry appears in the picker. Keep `published: true` in the PR only if the combined flow works and no other publication blocker remains. Otherwise restore `published: false` before committing or pushing and explain the blocker in the PR. If the written setup guide is in `mcp-setup-docs`, link its separate PR to the combined AICP PR and follow the guide publication rule in step 7.

## Not yours to do

- Converting promoted entries (`catalogue:export -convert`): staff only, after a customer-data review.
- Moving existing installs between versions. Staff do it with the Admin MCP (see above).
- Setup guides in `mcp-setup-docs` unless the promotion intake ticket assigns you the guide (step 7). Otherwise list them as follow-ups when `remotes` change, since guides also match entries by endpoint.

## Common mistakes

- Guessing `oinNames` from a URL slug.
- Writing `"supportsDcr": false`, or setting `authSetup` from vendor docs without discovery.
- Registering a test OAuth client to "prove" DCR works.
- Researching from the vendor's main docs and skipping the links in the ticket.
- Hotlinking a transformed CDN icon. It can serve WebP while `mimeType` says PNG.
- Keeping a shut-down `sse` remote because an old guide lists it.
- Changing an auth field without adding the entry fresh to check the install follows it.
- Pairing with a guide that offers endpoints or settings the entry doesn't have.
- Repeating a vendor claim that your own research flagged as contradicted.
- Declaring secrets for OAuth apps that each customer registers themselves.
- Customer names, tenant URLs or credentials anywhere in files, branch names or PR text: the repository is public.
