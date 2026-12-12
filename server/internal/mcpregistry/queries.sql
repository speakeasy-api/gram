-- name: GetEntry :one
SELECT *
FROM mcp_registry_entries
WHERE id = @id;

-- name: GetEntryByName :one
SELECT *
FROM mcp_registry_entries
WHERE data #>> '{server,name}' = sqlc.arg(name)::text;

-- name: RegistryReady :one
SELECT EXISTS (SELECT 1 FROM mcp_registry_entries LIMIT 1);

-- name: ListEntries :many
-- Budget metadata first; never transfer oversized records or a page of full bodies.
-- Limit candidate metadata before measuring stored bodies.
WITH candidates AS MATERIALIZED (
    SELECT
        id,
        (data #>> '{server,name}')::text AS name,
        published,
        updated_at
    FROM mcp_registry_entries
    WHERE strpos(lower((data #>> '{server,name}')), lower(sqlc.arg(search)::text)) > 0
    AND (sqlc.narg(published)::boolean IS NULL OR published = sqlc.narg(published)::boolean)
    AND (
        NOT sqlc.arg(has_cursor)::boolean
        OR (
            (data #>> '{server,name}') COLLATE "C",
            id
        ) > (
            sqlc.arg(last_name)::text COLLATE "C",
            sqlc.arg(last_id)::uuid
        )
    )
    ORDER BY (data #>> '{server,name}') COLLATE "C", id
    LIMIT @page_limit
), sized AS MATERIALIZED (
    -- Measure only the bounded candidate set.
    SELECT
        c.*,
        octet_length(e.data::text)::bigint AS data_bytes
    FROM candidates c
    JOIN mcp_registry_entries e ON e.id = c.id
), budgeted AS (
    -- Accumulate bytes in cursor order before fetching page bodies.
    SELECT
        *,
        (sum(CASE
            WHEN data_bytes <= sqlc.arg(byte_budget)::bigint THEN data_bytes
            ELSE 0
        END)
        OVER (ORDER BY name COLLATE "C", id))::bigint AS page_bytes
    FROM sized
)
-- Fetch full bodies only when admitted by the byte budget.
SELECT
    b.id,
    b.name,
    b.published,
    b.updated_at,
    b.data_bytes,
    b.page_bytes,
    CASE
        WHEN b.page_bytes <= sqlc.arg(byte_budget)::bigint
            AND b.data_bytes <= sqlc.arg(byte_budget)::bigint
        THEN (SELECT e.data FROM mcp_registry_entries e WHERE e.id = b.id)
        ELSE NULL::jsonb
    END AS data
FROM budgeted b
ORDER BY b.name COLLATE "C", b.id;

-- name: InsertRegistryEntryFixture :exec
-- Test fixture: preserve arbitrary stored records, including invalid records.
INSERT INTO mcp_registry_entries(id, data, published)
VALUES(@id, @data, @published);

-- name: InsertRegistryNamedEntryFixture :exec
INSERT INTO mcp_registry_entries(data)
VALUES(jsonb_build_object('server',jsonb_build_object('name',@name::text)));

-- name: InsertRegistryPublicationFixture :exec
INSERT INTO mcp_registry_entries(data, published)
SELECT
    jsonb_build_object('server',jsonb_build_object('name','io.example/'||n)),
    n%2=0
FROM generate_series(1,60) n;

-- name: CreateEntry :one
INSERT INTO mcp_registry_entries(data, published, published_at, source)
SELECT
    sqlc.arg(data)::jsonb,
    sqlc.arg(published)::boolean,
    sqlc.narg(published_at)::timestamptz,
    sqlc.arg(source)::text
WHERE octet_length(sqlc.arg(data)::jsonb::text) <= sqlc.arg(stored_record_limit)::bigint
RETURNING *;

-- name: SetEntrySource :exec
-- Source is ownership, not record content, so the edit token (updated_at)
-- does not move.
UPDATE mcp_registry_entries
SET source = sqlc.arg(source)::text
WHERE id = @id
AND source <> sqlc.arg(source)::text;

-- name: LockCatalogueSync :exec
-- Serializes catalogue syncs, so two syncs never hold row locks at once.
-- Taken before any row lock.
SELECT pg_advisory_xact_lock(hashtextextended('mcp_registry_entries:catalogue-sync', 0));

-- name: GetCatalogueSyncGeneration :one
-- The generation of the last catalogue sync. Read under LockCatalogueSync.
SELECT applied_generation FROM mcp_catalogue_sync_state WHERE id;

-- name: SetCatalogueSyncGeneration :exec
-- Records the generation a sync applied. Run under LockCatalogueSync.
INSERT INTO mcp_catalogue_sync_state (id, applied_generation)
VALUES (TRUE, @applied_generation)
ON CONFLICT (id) DO UPDATE
SET applied_generation = EXCLUDED.applied_generation,
    updated_at = clock_timestamp();

-- name: ReleaseCodeEntries :many
-- Unpublish every code-owned entry that is no longer in the code catalogue
-- and hand it back to the database, so staff can edit it again. Existing
-- installs are untouched.
UPDATE mcp_registry_entries
SET
    source = 'database',
    published = false,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE source = 'code'
AND NOT ((data #>> '{server,name}') = ANY(sqlc.arg(names)::text[]))
RETURNING (data #>> '{server,name}')::text AS name;

-- name: MarkPromotedEntriesOverlay :exec
-- Marks entries published by catalogue promotion before overlays existed.
-- Idempotent; runs on every catalogue sync.
UPDATE mcp_registry_entries
SET source = 'overlay'
WHERE source = 'database'
AND id IN (
    SELECT registry_entry_id FROM registry_promotion_candidates
    WHERE promoted_at IS NOT NULL AND registry_entry_id IS NOT NULL
);

-- name: ListPublishedOverlayRecords :many
SELECT data FROM mcp_registry_entries WHERE source = 'overlay' AND published;

-- name: ListPublishedCodeRecords :many
SELECT data FROM mcp_registry_entries
WHERE source = 'code' AND published
AND COALESCE(data #>> '{_meta,io.modelcontextprotocol.registry/official,status}', '') <> 'deleted';

-- name: RetireOverlaysByEndpoint :many
-- Unpublishes every published promotion overlay that lists one of the given
-- code catalogue remote URLs, compared the way promotion compares endpoints
-- (scheme and host case-insensitive, default port dropped). The row stays,
-- so existing installs keep working.
WITH code_urls AS (
    SELECT DISTINCT regexp_replace(lower(substring(u FROM '(?i)^https://[^/?#]+')), ':443$', '')
        || COALESCE(substring(u FROM '(?i)^https://[^/?#]+(.*)$'), '') AS url
    FROM unnest(sqlc.arg(urls)::text[]) AS u
)
UPDATE mcp_registry_entries e
SET
    published = false,
    updated_at = GREATEST(clock_timestamp(), e.updated_at + interval '1 microsecond')
WHERE e.source = 'overlay'
AND e.published
AND EXISTS (
    SELECT 1
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(e.data #> '{server,remotes}') = 'array' THEN e.data #> '{server,remotes}' ELSE '[]'::jsonb END) AS remote
    WHERE regexp_replace(lower(substring(remote->>'url' FROM '(?i)^https://[^/?#]+')), ':443$', '')
        || COALESCE(substring(remote->>'url' FROM '(?i)^https://[^/?#]+(.*)$'), '') IN (SELECT url FROM code_urls)
)
RETURNING (e.data #>> '{server,name}')::text AS name;

-- name: LockEntry :one
SELECT *
FROM mcp_registry_entries
WHERE id = @id
FOR UPDATE;

-- name: UpdateEntry :one
UPDATE mcp_registry_entries
SET
    data = @data,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE id = @id
AND octet_length(sqlc.arg(data)::jsonb::text) <= sqlc.arg(stored_record_limit)::bigint
RETURNING *;

-- name: SetEntryPublished :one
UPDATE mcp_registry_entries
SET
    published = @published,
    published_at = CASE WHEN NOT published AND @published THEN COALESCE(published_at, sqlc.narg(published_at)::timestamptz) ELSE published_at END,
    data = sqlc.arg(data)::jsonb,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE id = @id
AND (NOT @published::boolean OR octet_length(sqlc.arg(data)::jsonb::text) <= sqlc.arg(stored_record_limit)::bigint)
RETURNING *;

-- name: SerializedRegistryRecordBytes :one
SELECT octet_length(sqlc.arg(data)::jsonb::text);

-- name: CountRegistryEntries :one
SELECT count(*) FROM mcp_registry_entries;

-- name: LockOktaMappings :exec
-- Serialize writers that claim OIN names; no index can enforce element-wise
-- uniqueness on a jsonb array. The conflict scan below relies on READ COMMITTED
-- taking its snapshot after this lock is granted.
SELECT pg_advisory_xact_lock(hashtextextended('mcp_registry_entries:com.speakeasy.ai/okta', 0));

-- name: ListOktaMappingConflicts :many
-- Invalid historical rows may hold a non-array, non-string elements or no
-- name; none of those can claim or be blamed for a key.
SELECT DISTINCT
    (n.value #>> '{}')::text AS oin_name,
    COALESCE(e.data #>> '{server,name}', '')::text AS entry_name
FROM mcp_registry_entries e
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(e.data #> '{_meta,com.speakeasy.ai/okta,oinNames}') = 'array'
        THEN e.data #> '{_meta,com.speakeasy.ai/okta,oinNames}'
        ELSE '[]'::jsonb
    END
) AS n(value)
WHERE e.id <> sqlc.arg(id)::uuid
-- An unpublished promotion overlay no longer owns a suggestion. A staff
-- draft still reserves its names; overlays recheck conflicts on republish.
AND NOT (e.source = 'overlay' AND NOT e.published)
AND jsonb_typeof(n.value) = 'string'
AND (n.value #>> '{}') = ANY(sqlc.arg(names)::text[]);

-- name: DiscoverEntries :many
-- Limit candidate metadata before measuring stored bodies.
WITH candidates AS MATERIALIZED (
    SELECT
        id,
        source,
        COALESCE(data #>> '{server,name}', '')::text AS discovery_name
    FROM mcp_registry_entries
    WHERE published
    -- Permanently schema-invalid names cannot be cursor keys.
    AND jsonb_typeof(data #> '{server,name}') = 'string'
    AND octet_length(data #>> '{server,name}') BETWEEN 3 AND 200
    AND (data #>> '{server,name}') COLLATE "C" ~ '^[a-zA-Z0-9.-]+/[a-zA-Z0-9._-]+$'
    AND (sqlc.arg(include_deleted)::boolean OR COALESCE(data #>> '{_meta,io.modelcontextprotocol.registry/official,status}', '') <> 'deleted')
    AND strpos(lower(data #>> '{server,name}'), lower(sqlc.arg(search)::text)) > 0
    AND (sqlc.arg(version)::text IN ('', 'latest') OR data #>> '{server,version}' = sqlc.arg(version)::text)
    AND (data #>> '{server,name}') COLLATE "C" > sqlc.arg(after_name)::text COLLATE "C"
    ORDER BY (data #>> '{server,name}') COLLATE "C"
    LIMIT sqlc.arg(page_limit)
), sized AS MATERIALIZED (
    -- Measure only the bounded candidate set.
    SELECT
        c.*,
        octet_length(e.data::text)::bigint AS data_bytes
    FROM candidates c
    JOIN mcp_registry_entries e ON e.id = c.id
), budgeted AS (
    -- Accumulate bytes in cursor order before fetching page bodies.
    SELECT
        *,
        (sum(data_bytes) OVER (ORDER BY discovery_name COLLATE "C"))::bigint AS page_bytes
    FROM sized
)
-- Fetch full bodies only when admitted by the byte budget.
SELECT
    b.discovery_name,
    b.source,
    b.data_bytes,
    b.page_bytes,
    CASE
        WHEN b.page_bytes <= sqlc.arg(byte_budget)::bigint
        THEN (SELECT e.data FROM mcp_registry_entries e WHERE e.id = b.id)
        ELSE NULL::jsonb
    END AS data
FROM budgeted b
ORDER BY b.discovery_name COLLATE "C";

-- name: DiscoverVersion :one
SELECT * FROM mcp_registry_entries
WHERE published
AND data #>> '{server,name}' = sqlc.arg(name)::text
AND (sqlc.arg(include_deleted)::boolean OR COALESCE(data #>> '{_meta,io.modelcontextprotocol.registry/official,status}', '') <> 'deleted')
AND (sqlc.arg(version)::text = 'latest' OR data #>> '{server,version}' = sqlc.arg(version)::text);

-- name: ListGlobalIssuerSlugsWithClient :many
-- The given global OAuth issuer slugs that have a live, usable global client.
-- A code catalogue entry's oauth_client secret slot is set in this environment
-- when its issuer is listed. A client that declares a confidential method
-- without a stored secret doesn't count: sign-in refuses it, as
-- remotesessions.ResolveTokenEndpointAuthMethod does.
SELECT i.slug
FROM remote_session_issuers i
WHERE i.slug = ANY(sqlc.arg(slugs)::text[])
  AND i.project_id IS NULL
  AND i.organization_id IS NULL
  AND i.deleted IS FALSE
  AND EXISTS (
    SELECT 1
    FROM remote_session_clients c
    WHERE c.remote_session_issuer_id = i.id
      AND c.project_id IS NULL
      AND c.organization_id IS NULL
      AND c.deleted IS FALSE
      AND (
        c.client_secret_encrypted IS NOT NULL
        OR COALESCE(c.token_endpoint_auth_method, '') NOT IN ('client_secret_basic', 'client_secret_post')
      )
  );

-- name: InsertGlobalIssuerFixture :one
INSERT INTO remote_session_issuers (slug, issuer)
VALUES (@slug, @issuer)
RETURNING id;

-- name: InsertGlobalIssuerClientFixture :exec
INSERT INTO remote_session_clients (remote_session_issuer_id, client_id, deleted_at, token_endpoint_auth_method, client_secret_encrypted)
VALUES (@remote_session_issuer_id, 'client', CASE WHEN sqlc.arg(deleted)::boolean THEN now() END, sqlc.narg(token_endpoint_auth_method), sqlc.narg(client_secret_encrypted));

-- name: SetRegistryEntryPublishedFixture :exec
UPDATE mcp_registry_entries SET published = @published WHERE id = @id;

-- name: IsCatalogSVGAsset :one
SELECT EXISTS (
    SELECT 1 FROM assets
    WHERE id = @id AND project_id IS NULL AND organization_id IS NULL
      AND kind = 'image' AND content_type = 'image/svg+xml' AND deleted IS FALSE
);

-- name: ExportCatalogueEntries :many
-- Staff catalogue export: every entry with whether catalogue promotion
-- published it. Run inside one read-only snapshot.
SELECT
    e.id,
    (e.data #>> '{server,name}')::text AS name,
    e.published,
    e.data,
    EXISTS (
        SELECT 1 FROM registry_promotion_candidates c
        WHERE c.registry_entry_id = e.id AND c.promoted_at IS NOT NULL
    ) AS promoted
FROM mcp_registry_entries e
ORDER BY (e.data #>> '{server,name}') COLLATE "C", e.id;

-- name: GetCatalogSVGAssetLocation :one
-- Staff catalogue export: where a catalogue icon is stored, under the same
-- eligibility rules as IsCatalogSVGAsset.
SELECT url, content_length FROM assets
WHERE id = @id AND project_id IS NULL AND organization_id IS NULL
  AND kind = 'image' AND content_type = 'image/svg+xml' AND deleted IS FALSE;

-- name: GetCatalogPNGAssetLocation :one
-- Staff catalogue export: where a public PNG listed in server.icons is
-- stored, so it can be exported as the entry's server-icon.png.
SELECT url, content_length FROM assets
WHERE id = @id AND project_id IS NULL AND organization_id IS NULL
  AND kind = 'image' AND content_type = 'image/png' AND deleted IS FALSE;

-- name: InsertPromotionCandidateFixture :exec
-- Test fixture: links a registry entry to a promotion candidate.
INSERT INTO registry_promotion_candidates (organization_id, source_revision, reason, registry_entry_id, promoted_at)
VALUES ('fixture-org', 'fixture', 'eligible', @registry_entry_id, CASE WHEN @promoted::boolean THEN clock_timestamp() END);

-- name: TransactionModeFixture :one
-- Test fixture: reports the current transaction's access mode and isolation.
SELECT
    current_setting('transaction_read_only')::text AS read_only,
    current_setting('transaction_isolation')::text AS isolation;

-- name: SetAssetContentTypeFixture :exec
-- Test fixture: puts a catalog icon asset into an invalid association state.
UPDATE assets SET content_type = @content_type WHERE id = @id;

-- name: SetAssetProjectFixture :exec
-- Test fixture: puts a catalog icon asset into an invalid association state.
UPDATE assets SET project_id = @project_id WHERE id = @id;

-- name: SoftDeleteAssetFixture :exec
-- Test fixture: puts a catalog icon asset into an invalid association state.
UPDATE assets SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: RestorePlatformIconAssetFixture :exec
-- Test fixture: restores a catalog icon asset after an invalid association.
UPDATE assets SET content_type = 'image/svg+xml', project_id = NULL, deleted_at = NULL WHERE id = @id;
