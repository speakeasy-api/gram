# AI client catalog snapshots

`Load` reads one database snapshot of the AI client catalog. The API, MCP
gateway, private ingress and streams processes load it before serving. If the database
cannot be read, the process does not start. If the catalog is empty or invalid,
`Load` logs an error and returns the built-in catalog minus what the database
removed: a soft-deleted product is dropped, a URL whose only live rows are
disabled is disabled, and a URL with no live row is dropped. A live row with the
same id or URL is not a removal. If the removals would leave no product at all,
they are ignored and the full built-in catalog is served, so recorded blocks
keep applying. Other edits, such as a renamed product or
changed signatures, are not carried into the fallback. Reading the removals is
part of the read, so if it fails the process does not start. A process still
on the fallback applies later removals on its next refresh; a process serving a
database snapshot keeps that snapshot while the table is invalid. A fresh
environment that has not run the seed has nothing removed and serves
`CompiledSnapshot` itself. Only the `ai-client-catalog` startup seed and the
demo seed write catalog rows.

`CompiledSnapshot` lists the built-in registry in database order, so it gives
the same answers in the same order as a freshly seeded database.

`Store.Run` refreshes the store on a minute timer. Each refresh reads live
products and documents in a read-only, repeatable-read transaction. A full
content fingerprint detects changes, including edits that do not update
timestamps. A refresh that fails, panics, or finds an empty or invalid catalog
keeps the current snapshot. The first refresh that validates replaces the
built-in catalog. Each pod refreshes on its own timer, so for up to a minute
after an edit pods can serve different snapshots.

While the table is invalid, pods can disagree for longer than that. A running
pod keeps its last database snapshot, and a pod that boots meanwhile serves the
built-in catalog. If the two differ in a served field, a device that moves
between pods sees the scan list version change and refetches the list on each
poll until the table is fixed. Alert on `ai_catalog.built_in` being 1 on any
pod of a seeded environment, and fix the table; the pods converge on their next
refresh.

## Removing a product or document

A removed or disabled row stops admitting its client on presets issuers, stops
attributing it, and leaves the scan list and the presets list. An
organization's block on the product keeps applying.

Each load also reads, in the same transaction, the soft-deleted documents and
every document of a soft-deleted product, newest removal first, up to
`maxRemovedDocuments`, which is `maxProducts * maxDocumentsPerProduct` (500 ×
32 = 16,000): the most documents one catalog within the caps can hold, so
removing all of one such catalog never reaches it. A URL removed more than once
(removed, added back, removed again) is read once, from its most recent
removal, so it counts once toward the cap. A removed document that a live
document of a live product covers is left out, so its URL is never credited to
its old product, not even by the built-in fallback. Any live document covers a
removed exact URL with the same text. Only a live pattern covers a removed
pattern: an exact document reusing a retired pattern's text matches just that
one client ID, so the pattern's other client IDs still resolve to its old
product. These documents are read only to keep blocks applying:
they never admit, never appear in presets, scan lists or device payloads,
never change attribution, and never count in validation. A malformed removed
pattern can never match, so it is dropped and reported like a malformed live
row: logged once, as a skipped row. The built-in fallback keeps them too, except when nothing
is removed or the removals would leave no product, where the built-in catalog
lists every product.

When no served target matches a client at sign-in, `Snapshot.LastKnown` names
the product that last published its client ID, by one rule. An enabled live
match always decides, including for a product devices do not scan for.
Otherwise the candidates are the disabled live
documents and removed documents that match the client: exact before pattern;
within one kind, a disabled live document before a removed one; among removed
ones, the most recently removed. A URL added back under another product
follows that product, and a removed URL a later removal claims credits only
that later product, so the earlier owner does not read as still enforced; so
does a removed exact URL another product's enabled pattern now admits. One case this rule cannot see: if a product's exact URL
was removed while another product's enabled pattern covered it, and that
pattern was removed later, the exact URL's product still decides, because the
index does not record which pattern covered a URL when.

The organization's own targets are matched first, against the last product's
document URL and its vendor key. The vendor key is left out while another live
product carries it, so a block aimed at that product never reaches a removed
or disabled sibling. Then the product id decides. The same goes for an
admitted client devices do not scan for whose product has its own block: a
vendor key another live product shares is left out of the first match, so an
organization matcher saved before the key was shared does not outrank that
block. Otherwise, including when the product's own decision is an approval,
the vendor key still matches, so the gateway never allows what that matcher
blocks.

The rule for decisions: for a removed product, or a live one no document
admits (its documents are disabled or removed), a decision can be changed or
cleared only while one other than unreviewed is on file. Such a product is
listed in Shadow AI with `catalog_status` set and its block shown as in force,
including a live one devices do not scan for. A live product devices do not
scan for whose document is enabled is listed the same way, without
`catalog_status`, while a decision other than unreviewed is on file. Devices
still probe for a live one with signatures; the scan library leaves out the
rest. A product with no category is sent with category `other`. Once cleared
it drops out of the list (removed, or live with nothing to scan for) or reads
as not enforceable (live and scanned for), and a new decision is refused. The
stored decision of a live product whose only URL moved to another product no
longer applies and is not listed; it can still be cleared through the API,
which accepts clearing any live built-in's stored decision. A removed product
the served catalog no longer names (its URLs moved to other products) can
only be cleared.

The built-in fallback is a degraded mode and keeps its own rules after a cold
start with an invalid catalog: it does not know a URL moved between live
products, a database-only disabled document, or that every built-in product
was removed. A pod also takes up to a minute to see a document change, so a
new block recorded in that minute after a product's last document is disabled
can still be accepted.

Remove a row only by soft-deleting it: set `deleted_at`. Never `DELETE` a row
from `ai_product_cimd_documents` or `ai_products`. A hard-deleted row is gone
from the removed-document read, so organizations' blocks on it stop applying
with nothing logged.

```sql
-- A document
UPDATE ai_product_cimd_documents SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE id = '<DOCUMENT_ID>' AND deleted_at IS NULL;

-- A product and, through it, all its documents
UPDATE ai_products SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE id = '<PRODUCT_ID>' AND deleted_at IS NULL;
```

Before removing a row, check how many organizations block the product:

```sql
SELECT count(*) FROM ai_scan_targets
WHERE (ai_product_id = '<PRODUCT_ID>' OR id = '<PRODUCT_ID>') AND status = 'blocked';
```

Those blocks keep applying, and the organizations can see and clear them.
Blocks stop applying when the removed document passes the cap, when the row
is hard-deleted, or when the URL is added back under another product. A load
asks for one row past the cap, and only when more than the cap come back does
it keep the newest ones and log an error, once per change, and mark the
snapshot it builds, the built-in fallback included, as truncated; it never
refuses the catalog for it. `ai_catalog.removed_documents.truncated` reports
the snapshot being served. A rejected read that keeps the served snapshot
neither sets nor clears it. A rejected read while the built-in fallback is
served can publish a new fallback, and the gauge then follows that fallback.

Every load rejects an empty catalog, a malformed enabled pattern, more
products, documents per product, client info names or enabled patterns than the
caps, and two enabled patterns of different products that one client ID can
match unless one is strictly narrower. Then the consumer validator runs; the
`aitargets` one also checks every enabled document URL against the CIMD
client_id rules. Pattern hosts are not tied to the hosts a vendor already uses.
NULL elements in array columns are dropped and nested arrays are flattened when
read, so no single row can fail the read itself.

Metrics: `ai_catalog.refresh.failures` counts failed refreshes,
`ai_catalog.snapshot.age` is the seconds since the served snapshot last matched
the database (not reported while the built-in catalog is served), and `ai_catalog.built_in` is 1 while a process serves the
built-in catalog, and `ai_catalog.removed_documents.truncated` is 1 while the
served snapshot dropped removed documents past the cap, so blocks on the oldest
removals no longer apply; alert on it being 1. A skipped row is logged by the load that first sees it, and a
refresh error is logged when it changes, not every minute.

Snapshots own their data and return copies. A compound operation should capture
one snapshot and use it throughout. Snapshots keep input order for products
and listings; database reads sort by id, then URL, in byte order. Listing order
is content, so it is part of the fingerprint. Exact URLs win over patterns;
among matching patterns the one with the most literal path segments wins.
A disabled document still wins its match, so its client is unknown rather than
a broader pattern's product; an enabled document with the same URL or
specificity wins over it.
Validation keeps overlapping patterns of different products strictly nested,
so a tie can only be between one product's own patterns, and goes to the lower
URL. The database's `is_pattern` discriminator is authoritative. A malformed
disabled pattern is logged and omitted; that is a successful partial load,
distinct from a database failure. Documents of soft-deleted products are read
only to keep blocks applying.

Full fingerprints drive refresh detection. The device scan list version is
derived from the served targets in `agent/aitargets`, not from the snapshot.

Product families and reported-name aliases stay in the compiled registry by
design, keyed by product id: they change with plugin and telemetry code, so the
database does not store them and snapshots leave them empty. `FamilyOf` reads a
family; a product the registry does not know is its own family.
`Snapshot.Identify` matches the compiled aliases first, then that snapshot's
clientInfo names.

Runtime code reads the served snapshot. Telemetry identity in `streams`
resolves each record with the snapshot current at that moment, so a staff edit
to reported names reaches new telemetry within a refresh. Analytics reads
vendors from the snapshot, with the built-in vendor keys as backup for
products no longer listed; vendor keys are fixed at creation. Only two runtime
files read the compiled catalog, and a test lists them: the new-product id
check, since aliases and families are keyed on those ids, and the CIMD
candidate backfill, which can run before the catalog seed.

A built-in product's catalog data is frozen once seeded: the seed only inserts.
Change an existing product's clientInfo names, documents or signatures in the
admin catalog or with a data migration; add new products to the registry.
Aliases and families stay in code.

What telemetry attribution means:

- Identity is resolved when a record is processed, so a backlog is attributed
  with the catalog current at processing time.
- Each process refreshes on its own timer, so for about a minute after an edit
  processes can attribute the same name differently.
- Gateway blocks match by sign-in document; telemetry identifies by reported
  name. A reported name pointed at a different product than the client's
  document makes the two disagree by design.
- Stored rows keep the product id they were written with.
- A reported name is matched case-folded with spaces, tabs, underscores and
  hyphens removed, so "Open Code" and "opencode" are one name. Each name has
  one winner for every spelling: a compiled alias first, with its client, then
  the live product with the lower id. A clientInfo name another product already
  claims is logged once per change, naming that winner; the catalog still loads.
- A refresh that serves a changed revision logs its product and document
  counts.
- Rolling back after staff moved names leaves rows with ids the old code shows
  as raw ids.

Known limit: analytics finds the vendor of a removed product only through its
removed documents or the built-in list, so a staff-added product with no
documents shows its raw id once soft-deleted, and while the catalog is rejected.

Other tables keyed by product id: `productFamilies` in
`mcpconnectionattempts/client.go`, `chatGPTProductID` in
`platformmcp/discovery.go`, `OpenWhisprID` in `agent/aitargets/organization.go`,
`bySource` in `agentsurface/surface.go`, and the dashboard's
`components/ai-tools/ai-tool-icon-sources.ts` and `lib/formatPlatform.ts`.

Platform MCP parity: Platform MCP only lists the inventory and library; it has
no decision tool. Both list a removed product that still has a decision on
file, flagged with `catalog_status`, and leave other removed products out.
