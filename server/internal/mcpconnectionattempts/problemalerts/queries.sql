-- name: ListLiveProjects :many
-- The live projects among the ids in the enabled organizations, with their organization's account tier and when its logs were last turned on, null while they are off.
SELECT
    p.id,
    p.organization_id,
    om.gram_account_type,
    logs.created_at AS logs_on_since
FROM projects AS p
JOIN organization_metadata AS om
    ON om.id = p.organization_id
    AND om.disabled_at IS NULL
LEFT JOIN organization_features AS logs
    ON logs.organization_id = p.organization_id
    AND logs.feature_name = @logs_feature::text
    AND logs.deleted IS FALSE
WHERE p.id = ANY(@project_ids::uuid[])
    AND p.organization_id = ANY(@organization_ids::text[])
    AND p.deleted IS FALSE;
