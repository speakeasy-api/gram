# Code-driven MCP catalogue

## Problem

The MCP catalogue is runtime database state. Entries live as JSON in `mcp_registry_entries` and reach it through the admin JSON editor, Admin MCP write tools, catalogue promotion, or the Okta starter seed (`server/internal/mcpregistry/oktaseed`). Most entries have no copy in the repository, so they cannot be reviewed, diffed, validated in CI or rebuilt from source. The only repository data is a Go table that requires an Okta mapping, only fills gaps, and never corrects or removes anything.

The software factory is blocked on this. It needs to add and update catalogue entries the same way it changes code: open a PR, run checks, merge, deploy. Tailored onboarding for popular MCPs (setup wizards, docs, icons) also needs the catalogue to be something agents can develop against.

## Proposal

Catalogue content lives in the repository. The database keeps only state that is operational, per-environment, or per-organization.

### In code

- **Entries.** One directory per entry under `server/internal/mcpregistry/catalogue/entries/<server name>/`:
  - `entry.json`: entry-level state that is not part of the published record: `published`, `defaultVersion` and secret slot declarations.
  - `versions/<version>.json`: one published record per version, in the MCP Registry `ServerResponse` shape with Speakeasy `_meta` extensions. Validated by the existing contract schemas and record rules.
  - `icon.svg`, `icon-dark.svg` (optional): curated light and dark icons, served from the binary.
- **Versions.** Inconsequential changes (title, description, documentation URL, most `_meta`) edit a version file in place. Consequential changes (`server.name`, `server.remotes`, `supportsDcr`) add a new version file. CI rejects consequential edits to an existing version by comparing against the base branch. `defaultVersion` is used for new installs; existing installs keep the version they were created from.
- **Okta mappings** stay in the version records (`com.speakeasy.ai/okta`). The project brief lists OINs as confidential, but they are already public in the repository history and OIN keys are listed publicly by Okta. Revisit only if the curated mapping itself is judged sensitive.
- **The native catalogue source** definition.
- **Presentation data** the dashboard hard-codes today, such as the list of logos to invert in dark mode, replaced by the entry's light and dark icons.
- **Setup wizards** stay as bespoke dashboard code, so agents can build a first-class wizard for each popular MCP. They are not reduced to generic entry metadata. A wizard finds the installs it serves by the catalogue entry name the install records, not by its URL, so a provider changing its URL does not break the wizard. URL matching remains only as a fallback for installs that record no entry.

Entries are embedded with `go:embed`, validated by a Go test in CI, and loaded at startup.

### In the database

| State                      | Why it stays                                                                                                                                                                                 |
| -------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Promoted entries (overlay) | Promotion must be instant. A promoted entry is served from the database until the factory converts it into a code entry. A code entry with the same name or endpoint supersedes the overlay. |
| Secret values              | Per-environment and never in git. Code declares the slots; values live in an encrypted table.                                                                                                |
| Promotion workflow         | Candidates, evidence and guide delivery jobs are operational records.                                                                                                                        |
| Per-organization state     | Installs, attachments, Okta suggestion dismissals, hidden servers.                                                                                                                           |

### Secrets

An entry declares the secrets it needs in `entry.json` (key, description, required or optional, and a kind). The first kind is `oauth_client`: the slot names a global OAuth issuer, and it is set in an environment when that issuer has a live global client, so the existing encrypted client storage holds the value. An entry missing a required secret in an environment is hidden from discovery there and installs of it are refused, rather than served broken. The admin catalogue view and Admin MCP `get_registry_entry` show each slot as set or missing. A generic `value` kind with its own encrypted table, write-only admin UI and Admin MCP tool is reserved until an entry needs one.

The factory never handles secret values. When it adds or changes a slot, it files a Linear ticket for a human to set the value in each environment. A scoped write-only API for the factory can follow once that flow is proven.

### Promotion

Promotion keeps publishing immediately, now as an overlay entry marked as promoted. Approval also files a factory intake ticket. The factory then authors the code entry, setup wizard, docs and icons. When that entry deploys, it supersedes the overlay and the overlay row is retired.

### Ownership rules

- Code entries are authoritative, including `published`. A deploy overwrites their database projection, and the admin editor and Admin MCP writes are read-only for them.
- Overlay entries remain editable by staff until superseded.
- Removing a code entry unpublishes it. It does not delete per-organization installs.

## Slices

Each slice ships on its own. Slice 1 unblocks the factory; slices 2 and 3 make code authoritative; slices 4 to 9 can then proceed in parallel.

1. **Foundation.** Entry directory format with versions, embedded loader, CI validation (schema, record rules, name matches path, default version exists, catalogue-wide OIN uniqueness, icon checks, consequential-edit check against the base branch) and an authoring README. Move the `oktaseed` vendors into entry files with no behaviour change.
2. **Export.** A command that exports existing entries from an environment into entry files. Staff review promoted entries for customer details before committing; those stay overlay entries unless explicitly converted.
3. **Code is the source of truth.** The startup seed syncs each code entry's default version and `published` state into `mcp_registry_entries` as a read-only projection keyed by name (existing IDs preserved), marks each row's source, disables editor and Admin MCP writes for code entries, publishes each entry's optional `server-icon.png` as a fallback `server.icons` (only on the synced default version, when it declares no icons of its own, and only when an icon store is configured), and reports drift. Curated `icon.svg`/`icon-dark.svg` catalogue icons are separate (slice 8).
4. **Version history.** Serve historical versions to the installs that were created from them, record the installed version on new installs, and let the catalogue reader resolve a server by name and version. This is the supported path for rolling out a provider's MCP server URL change, which has already happened with Atlassian and Datadog: the new URL becomes a new version for new installs, and staff run a coordinated migration that moves existing installs onto it. Today the shared registry record cannot change its endpoints at all (`ErrEndpointStructureImmutable`). A single broken install does not need to wait for this slice, though: installs copy the URL into a project-owned remote, and a project operator can already replace it in the remote's URL settings without reinstalling. Installs created before version tracking record neither their registry entry nor their version, and a manually configured remote can share a catalogue URL. For those, the old URL only suggests candidates: staff explicitly select the project and remote to move. Automatic matching by entry and version applies only to installs that record those fields. Installs that record their version are also offered an upgrade when the entry's default version moves on: in place when both versions sign in the same way and the installed endpoint maps unambiguously to one in the new version, otherwise by reinstalling. An install with no recorded entry and version, or whose entry has no newer published default, is not offered one. Staff moves remain the path for forced URL changes and for installs with no recorded version.
5. **Secrets.** Encrypted per-environment table, slot declarations, write-only admin UI and Admin MCP tool, and hiding of entries with missing required secrets.
6. **Promotion as overlay.** Promoted entries are marked as overlay, superseded by matching code entries, and approval files a factory intake ticket. The intake ticket is keyed to the published registry entry, not the promotion candidate, because the candidate's source can be deleted after approval. The factory reads the approved public record from that entry through an Admin MCP lookup or export added in this slice, and reads traffic evidence from `list_registry_promotion_candidates` with `status=promoted`, without seeing the source's private configuration. Guide ownership is decided per guide when intake begins: a guide request or guide PR already in flight stays with the promotion workflow until it finishes; otherwise the factory owns the guide, and promotion stops filing new drafts and refuses delivery retries for it. Either way only one workflow ever writes a given guide.
7. **Shrink the database to the overlay.** Readers merge in-memory code entries with overlay rows. Move the SQL joins (Okta suggestions, admin Okta lists, promotion endpoint checks) and the `okta_server_suggestion_dismissals` foreign key to entry names. Remove legacy catalogue sources.
8. **Icons and wizard matching.** The seed serves `icon.svg` and `icon-dark.svg` from the repository, replacing staff uploads and `DARK_MODE_INVERTED_LOGOS`. Setup wizards match installs by catalogue entry name, falling back to URL matching for installs with no recorded entry. The account-provider checks for Okta and Snowflake stay in their wizards.
9. **Factory enablement.** A catalogue authoring skill with golden examples, updated factory instructions, a secrets follow-up ticket template, and moving the intake project out of pilot.

## Out of scope

- Making `mcp-setup-docs` private. The server depends on its Go module (`server/internal/setupguides`), so that change needs its own plan to keep open-source builds working.
- Customer-facing changes to catalogue discovery or installation.

## Open questions

- Should removing a code entry also hide it from organizations that already installed it, or only from discovery?
- Does staging need its own entry set, or is per-environment variation limited to secrets?
