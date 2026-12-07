-- Every query pins both organization_id and project_id. Resource UUIDs and
-- tenant-pinned foreign keys are integrity controls, not authorization bounds.

-- Resolve the active OTEL destination for one project data source.
-- Disabled organizations and deleted projects resolve to no destination.
-- name: GetActiveOtelRouteDestination :one
SELECT
  destination.endpoint_url,
  destination.headers_encrypted,
  COALESCE(destination.sensitive_data, 'exclude') = 'include' AS include_sensitive_data,
  COALESCE(settings.min_severity, @default_min_severity::text)::text AS min_severity
FROM data_export_routes AS route
JOIN projects AS project
  ON project.id = route.project_id
 AND project.organization_id = route.organization_id
JOIN organization_metadata AS org
  ON org.id = route.organization_id
JOIN otel_destinations AS destination
  ON destination.organization_id = route.organization_id
 AND destination.project_id = route.project_id
 AND destination.id = route.otel_destination_id
LEFT JOIN mcp_connection_log_routes AS settings
  ON settings.organization_id = route.organization_id
 AND settings.project_id = route.project_id
 AND settings.data_export_route_id = route.id
WHERE route.organization_id = @organization_id
  AND route.project_id = @project_id
  AND route.data_source = @data_source
  AND route.enabled IS TRUE
  AND route.deleted IS FALSE
  AND route.otel_destination_id IS NOT NULL
  AND project.deleted IS FALSE
  AND org.disabled_at IS NULL
  AND destination.deleted IS FALSE;

-- Verify that an organization is active and its project is not deleted before
-- reusing a cached relay destination.
-- name: IsDataExportProjectActive :one
SELECT EXISTS (
  SELECT 1
  FROM projects AS project
  JOIN organization_metadata AS org
    ON org.id = project.organization_id
  WHERE project.id = @project_id
    AND project.organization_id = @organization_id
    AND project.deleted IS FALSE
    AND org.disabled_at IS NULL
);

-- List active destinations in stable creation order for the management API.
-- name: ListOtelDestinations :many
SELECT *
FROM otel_destinations
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
ORDER BY created_at, id;

-- List active destinations across live projects in one organization.
-- name: ListOtelDestinationsByOrganizationID :many
SELECT destination.*
FROM otel_destinations AS destination
JOIN projects AS project
  ON project.id = destination.project_id
 AND project.organization_id = destination.organization_id
WHERE project.organization_id = @organization_id
  AND project.deleted IS FALSE
  AND destination.deleted IS FALSE
ORDER BY destination.created_at, destination.id;

-- List a bounded destination inventory with project metadata in one snapshot.
-- name: ListOtelDestinationsWithProjectMetadata :many
SELECT destination.*, project.name AS project_name, project.slug AS project_slug
FROM otel_destinations AS destination
JOIN projects AS project
  ON project.id = destination.project_id
 AND project.organization_id = destination.organization_id
WHERE project.organization_id = @organization_id
  AND project.deleted IS FALSE
  AND destination.deleted IS FALSE
  AND (sqlc.narg('project_id')::uuid IS NULL OR destination.project_id = sqlc.narg('project_id')::uuid)
ORDER BY destination.created_at, destination.id
LIMIT @result_limit;


-- Lock a destination before merging preserved header secrets or deleting it.
-- The lock keeps the before snapshot and subsequent mutation on one row version.
-- name: GetOtelDestinationForUpdate :one
SELECT *
FROM otel_destinations
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- Hold a shared destination lock while a route is validated and written.
-- Concurrent route writes may share it, but destination updates/deletes wait,
-- closing the soft-delete race that the foreign key cannot prevent.
-- name: GetOtelDestinationForRoute :one
SELECT *
FROM otel_destinations
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
FOR SHARE;

-- Create a tenant-pinned destination and return its API/audit representation.
-- name: CreateOtelDestination :one
INSERT INTO otel_destinations (
  organization_id,
  project_id,
  name,
  endpoint_url,
  headers_encrypted,
  sensitive_data
) VALUES (
  @organization_id,
  @project_id,
  @name,
  @endpoint_url,
  @headers_encrypted,
  @sensitive_data
)
RETURNING *;

-- Replace validated destination configuration and return the after snapshot.
-- name: UpdateOtelDestination :one
UPDATE otel_destinations
SET name = @name,
    endpoint_url = @endpoint_url,
    headers_encrypted = @headers_encrypted,
    sensitive_data = @sensitive_data,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- Detect any non-deleted route reference before destination soft deletion.
-- Disabled routes count because they remain configured and can be re-enabled.
-- name: OtelDestinationHasActiveRoutes :one
SELECT EXISTS (
  SELECT 1
  FROM data_export_routes
  WHERE organization_id = @organization_id
    AND project_id = @project_id
    AND otel_destination_id = @otel_destination_id
    AND deleted IS FALSE
);

-- Tombstone an unreferenced destination while its FOR UPDATE lock is held.
-- name: SoftDeleteOtelDestination :one
UPDATE otel_destinations
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- List active routes in stable creation order for the management API.
-- MCP connection logs routes carry their minimum level; NULL means the default.
-- name: ListDataExportRoutes :many
SELECT sqlc.embed(route), settings.min_severity AS min_severity
FROM data_export_routes AS route
LEFT JOIN mcp_connection_log_routes AS settings
  ON settings.organization_id = route.organization_id
 AND settings.project_id = route.project_id
 AND settings.data_export_route_id = route.id
WHERE route.organization_id = @organization_id
  AND route.project_id = @project_id
  AND route.deleted IS FALSE
ORDER BY route.created_at, route.id;

-- List active routes across live projects in one organization.
-- name: ListDataExportRoutesByOrganizationID :many
SELECT sqlc.embed(route), settings.min_severity AS min_severity
FROM data_export_routes AS route
JOIN projects AS project
  ON project.id = route.project_id
 AND project.organization_id = route.organization_id
LEFT JOIN mcp_connection_log_routes AS settings
  ON settings.organization_id = route.organization_id
 AND settings.project_id = route.project_id
 AND settings.data_export_route_id = route.id
WHERE project.organization_id = @organization_id
  AND project.deleted IS FALSE
  AND route.deleted IS FALSE
ORDER BY route.created_at, route.id;

-- List a bounded route inventory with project metadata in one snapshot.
-- MCP connection logs routes carry their minimum level; NULL means the default.
-- name: ListDataExportRoutesWithProjectMetadata :many
SELECT route.*, project.name AS project_name, project.slug AS project_slug, settings.min_severity AS min_severity
FROM data_export_routes AS route
JOIN projects AS project
  ON project.id = route.project_id
 AND project.organization_id = route.organization_id
LEFT JOIN mcp_connection_log_routes AS settings
  ON settings.organization_id = route.organization_id
 AND settings.project_id = route.project_id
 AND settings.data_export_route_id = route.id
WHERE project.organization_id = @organization_id
  AND project.deleted IS FALSE
  AND route.deleted IS FALSE
  AND (sqlc.narg('project_id')::uuid IS NULL OR route.project_id = sqlc.narg('project_id')::uuid)
ORDER BY route.created_at, route.id
LIMIT @result_limit;

-- Serialize route update/delete transitions so audit snapshots describe the
-- exact row version mutated by the transaction.
-- name: GetDataExportRouteForUpdate :one
SELECT *
FROM data_export_routes
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- Read one live route without locking it, for a test send that waits on the network.
-- Disabled organizations and deleted projects resolve to no route.
-- name: GetDataExportRoute :one
SELECT route.*
FROM data_export_routes AS route
JOIN projects AS project
  ON project.id = route.project_id
 AND project.organization_id = route.organization_id
JOIN organization_metadata AS org
  ON org.id = route.organization_id
WHERE route.organization_id = @organization_id
  AND route.project_id = @project_id
  AND route.id = @id
  AND route.deleted IS FALSE
  AND project.deleted IS FALSE
  AND org.disabled_at IS NULL;

-- Create a route with a nullable OTEL destination. The partial unique index
-- atomically enforces one non-deleted route per project and data source.
-- name: CreateDataExportRoute :one
INSERT INTO data_export_routes (
  organization_id,
  project_id,
  data_source,
  enabled,
  otel_destination_id
) VALUES (
  @organization_id,
  @project_id,
  @data_source,
  @enabled,
  sqlc.narg('otel_destination_id')::uuid
)
RETURNING *;

-- Replace route configuration after locking the route and validating any
-- destination under a shared lock.
-- name: UpdateDataExportRoute :one
UPDATE data_export_routes
SET data_source = @data_source,
    enabled = @enabled,
    otel_destination_id = sqlc.narg('otel_destination_id')::uuid,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- Flip only a locked route's enabled flag. Pausing and resuming carry no
-- configuration, so the data source and destination are deliberately absent
-- from the SET list and can never be overwritten by this statement.
-- name: SetDataExportRouteEnabled :one
UPDATE data_export_routes
SET enabled = @enabled,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- Atomically lock and tombstone a route, returning the deleted audit subject.
-- name: SoftDeleteDataExportRoute :one
UPDATE data_export_routes
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- Minimum level of one live MCP connection logs route.
-- name: GetMCPConnectionLogRouteMinSeverity :one
SELECT COALESCE(settings.min_severity, @default_min_severity::text)::text AS min_severity
FROM data_export_routes AS route
LEFT JOIN mcp_connection_log_routes AS settings
  ON settings.organization_id = route.organization_id
 AND settings.project_id = route.project_id
 AND settings.data_export_route_id = route.id
WHERE route.organization_id = @organization_id
  AND route.project_id = @project_id
  AND route.id = @data_export_route_id
  AND route.data_source = 'mcp_connection_logs'
  AND route.deleted IS FALSE;

-- Set a live MCP connection logs route's minimum level. The tenant comes from
-- the caller, never from the route row, and must match the route.
-- name: UpsertMCPConnectionLogRouteSettings :one
INSERT INTO mcp_connection_log_routes (
  data_export_route_id,
  organization_id,
  project_id,
  min_severity
)
SELECT route.id, @organization_id, @project_id, @min_severity
FROM data_export_routes AS route
WHERE route.organization_id = @organization_id
  AND route.project_id = @project_id
  AND route.id = @data_export_route_id
  AND route.data_source = 'mcp_connection_logs'
  AND route.deleted IS FALSE
ON CONFLICT (data_export_route_id) DO UPDATE
SET min_severity = EXCLUDED.min_severity,
    updated_at = clock_timestamp()
WHERE mcp_connection_log_routes.organization_id = EXCLUDED.organization_id
  AND mcp_connection_log_routes.project_id = EXCLUDED.project_id
RETURNING min_severity;

-- Remove a live route's MCP connection logs settings before its data source
-- changes, which the settings foreign key would otherwise refuse.
-- name: DeleteMCPConnectionLogRouteSettings :exec
DELETE FROM mcp_connection_log_routes AS settings
USING data_export_routes AS route
WHERE settings.organization_id = @organization_id
  AND settings.project_id = @project_id
  AND settings.data_export_route_id = @data_export_route_id
  AND route.organization_id = settings.organization_id
  AND route.project_id = settings.project_id
  AND route.id = settings.data_export_route_id
  AND route.deleted IS FALSE;
