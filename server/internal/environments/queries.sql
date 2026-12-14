-- name: CreateEnvironment :one
INSERT INTO environments (
    organization_id,
    project_id,
    name,
    slug,
    description
) VALUES (
    @organization_id,
    @project_id,
    @name,
    @slug,
    @description
) RETURNING *;

-- name: ListEnvironments :many
SELECT *
FROM environments e
WHERE e.project_id = $1 AND e.deleted IS FALSE
ORDER BY e.created_at DESC;

-- name: GetEnvironmentBySlug :one
-- returns: GetEnvironmentByIDRow
SELECT *
FROM environments e
WHERE e.slug = $1 AND e.project_id = $2 AND e.deleted IS FALSE;

-- name: GetEnvironmentByID :one
SELECT *
FROM environments e
WHERE e.id = $1 AND e.project_id = $2 AND e.deleted IS FALSE;


-- name: UpdateEnvironment :one
UPDATE environments
SET
    name = COALESCE(@name, name),
    description = COALESCE(@description, description),
    updated_at = now()
WHERE slug = @slug AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: ListEnvironmentEntries :many
SELECT ee.*
FROM environment_entries ee
INNER JOIN environments e ON ee.environment_id = e.id
WHERE
    e.project_id = @project_id AND
    ee.environment_id = @environment_id
ORDER BY ee.name ASC;

-- name: ListEnvironmentEntriesForUpdate :many
-- Same as ListEnvironmentEntries, but holds a row lock on every entry until the
-- transaction ends. An update that omits a value preserves the stored one by
-- reading it and writing it back, so a concurrent rotation landing between the
-- read and the write would otherwise be reverted.
SELECT ee.*
FROM environment_entries ee
INNER JOIN environments e ON ee.environment_id = e.id
WHERE
    e.project_id = @project_id AND
    ee.environment_id = @environment_id
ORDER BY ee.name ASC
FOR UPDATE OF ee;

-- name: DeleteEnvironment :one
WITH deleted_env AS (
    UPDATE environments
    SET deleted_at = now()
    WHERE environments.slug = $1 AND environments.project_id = $2 AND environments.deleted IS FALSE
    RETURNING id, name, slug, project_id
), cleared_toolsets AS (
    UPDATE toolsets
    SET default_environment_slug = NULL
    FROM deleted_env
    WHERE toolsets.default_environment_slug = deleted_env.slug AND toolsets.project_id = deleted_env.project_id
    RETURNING toolsets.id
)
SELECT id, name, slug, project_id
FROM deleted_env;

-- name: CreateEnvironmentEntries :many
INSERT INTO environment_entries (
    environment_id,
    name,
    value,
    is_secret
)
/*
 Parameters:
 - environment_id: uuid
 - names: text[]
 - values: text[]
 - is_secrets: boolean[]
*/
VALUES (
    @environment_id::uuid,
    unnest(@names::text[]),
    unnest(@values::text[]),
    unnest(@is_secrets::boolean[])
)
RETURNING *;

-- name: CloneEnvironmentEntriesWithValues :exec
-- Copy (name, value, is_secret) triples from a source environment to a new environment.
-- Secret values are ciphertext and flow row-to-row inside Postgres without the
-- application decrypting them. Same plaintext + same nonce + same key produces the
-- same ciphertext under AES-GCM, which is cryptographically permissible. Non-secret
-- values are plaintext and copy verbatim.
INSERT INTO environment_entries (environment_id, name, value, is_secret)
SELECT @new_environment_id::uuid, ee.name, ee.value, ee.is_secret
FROM environment_entries ee
INNER JOIN environments e ON ee.environment_id = e.id
WHERE ee.environment_id = @source_environment_id::uuid
  AND e.project_id = @project_id::uuid;

-- name: CloneEnvironmentEntryNames :exec
-- Copy only the variable names from a source environment, using a caller-supplied
-- placeholder ciphertext as the value for every new entry. Used when the user wants
-- the structure of the source environment but not its secrets. Every placeholder row
-- is marked secret regardless of the source flag: the placeholder is ciphertext, and
-- the is_secret ⇔ ciphertext invariant must hold. Users flip the flag when they fill
-- in the real value.
INSERT INTO environment_entries (environment_id, name, value, is_secret)
SELECT @new_environment_id::uuid, ee.name, @placeholder_value::text, TRUE
FROM environment_entries ee
INNER JOIN environments e ON ee.environment_id = e.id
WHERE ee.environment_id = @source_environment_id::uuid
  AND e.project_id = @project_id::uuid;

-- name: UpsertEnvironmentEntry :one
INSERT INTO environment_entries (environment_id, name, value, is_secret, updated_at)
SELECT e.id, @name::text, @value::text, @is_secret::boolean, now()
FROM environments e
WHERE e.id = @environment_id AND e.project_id = @project_id
ON CONFLICT (environment_id, name)
DO UPDATE SET
    value = EXCLUDED.value,
    is_secret = EXCLUDED.is_secret,
    updated_at = now()
RETURNING *;

-- name: DeleteEnvironmentEntry :exec
DELETE FROM environment_entries
WHERE environment_id = $1 AND name = $2;

-- name: GetEnvironmentForSource :one
SELECT e.*
FROM environments e
INNER JOIN source_environments se ON se.environment_id = e.id
WHERE se.source_kind = @source_kind
    AND se.source_slug = @source_slug
    AND se.project_id = @project_id
    AND e.deleted IS FALSE;

-- name: SetSourceEnvironment :one
INSERT INTO source_environments (
    source_kind,
    source_slug,
    project_id,
    environment_id
) VALUES (
    @source_kind,
    @source_slug,
    @project_id,
    @environment_id
)
ON CONFLICT (source_kind, source_slug, project_id)
DO UPDATE SET
    environment_id = EXCLUDED.environment_id,
    updated_at = now()
RETURNING *;

-- name: DeleteSourceEnvironment :execrows
DELETE FROM source_environments
WHERE source_kind = @source_kind
    AND source_slug = @source_slug
    AND project_id = @project_id
    AND environment_id = @environment_id;

-- name: GetEnvironmentForToolset :one
-- The toolset and the environment must both be in the same project as the
-- link. A link that points at another project's environment, or that another
-- project wrote for a toolset it does not own, does not resolve.
SELECT e.*
FROM environments e
INNER JOIN toolset_environments te ON te.environment_id = e.id
INNER JOIN toolsets t ON t.id = te.toolset_id
WHERE te.toolset_id = @toolset_id
    AND te.project_id = @project_id
    AND t.project_id = @project_id
    AND e.project_id = @project_id
    AND e.deleted IS FALSE;

-- name: ListServingEnvironmentIDsForToolset :many
-- The live environments a hosted call to the toolset can run with: the
-- toolset's default, those on the MCP servers that serve it, and those
-- assistants bind to these servers.
SELECT e.id
FROM environments e
WHERE e.project_id = @project_id
    AND e.deleted IS FALSE
    AND (
        e.slug = (
            SELECT lower(t.default_environment_slug)
            FROM toolsets t
            WHERE t.id = @toolset_id AND t.project_id = @project_id
        )
        OR e.id IN (
            SELECT ms.environment_id
            FROM mcp_servers ms
            WHERE ms.toolset_id = @toolset_id
                AND ms.project_id = @project_id
                AND ms.deleted IS FALSE
        )
        OR e.id IN (
            SELECT ams.environment_id
            FROM assistant_mcp_servers ams
            INNER JOIN mcp_servers ms ON ms.id = ams.mcp_server_id AND ms.project_id = ams.project_id
            INNER JOIN assistants a ON a.id = ams.assistant_id AND a.project_id = ams.project_id
            WHERE ms.toolset_id = @toolset_id
                AND ams.project_id = @project_id
                AND ms.deleted IS FALSE
                AND a.deleted IS FALSE
        )
    )
ORDER BY e.id;

-- name: SetToolsetEnvironment :one
-- Writes the link only when the toolset and the environment are both live rows
-- of @project_id, and returns no row otherwise. The unique key is toolset_id
-- alone, so without the toolset check a caller in one project could replace
-- the link of a toolset in another. On conflict the row also takes the
-- toolset's project, which repairs a link that another project wrote.
INSERT INTO toolset_environments (
    toolset_id,
    project_id,
    environment_id
)
SELECT t.id, t.project_id, e.id
FROM toolsets t
INNER JOIN environments e ON e.project_id = t.project_id
WHERE t.id = @toolset_id
    AND t.project_id = @project_id
    AND t.deleted IS FALSE
    AND e.id = @environment_id
    AND e.deleted IS FALSE
ON CONFLICT (toolset_id)
DO UPDATE SET
    environment_id = EXCLUDED.environment_id,
    project_id = EXCLUDED.project_id,
    updated_at = now()
RETURNING *;

-- name: DeleteToolsetEnvironment :execrows
DELETE FROM toolset_environments
WHERE toolset_id = @toolset_id
    AND project_id = @project_id
    AND environment_id = @environment_id;

-- name: WriteToolsetEnvironmentLinkFixture :exec
-- Test fixture. Writes a link row exactly as given, with no check that the
-- toolset and the environment are in @project_id, so tests can build the link
-- rows that SetToolsetEnvironment refuses to write.
INSERT INTO toolset_environments (
    toolset_id,
    project_id,
    environment_id
) VALUES (
    @toolset_id,
    @project_id,
    @environment_id
)
ON CONFLICT (toolset_id)
DO UPDATE SET
    environment_id = EXCLUDED.environment_id,
    project_id = EXCLUDED.project_id,
    updated_at = now();
