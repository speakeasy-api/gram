package repo

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Masterminds/squirrel"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// AIDetectionSearchRow contains no per-device or per-user scan evidence.
type AIDetectionSearchRow struct {
	TargetID string `ch:"target_id"`
	Category string `ch:"detected_category"`
}

func buildSearchAIDetectionsQuery(orgID, query string, matchingTargetIDs, exactNameTargetIDs []string) (string, []any, error) {
	if orgID == "" || strings.TrimSpace(query) == "" {
		return "", nil, fmt.Errorf("organization and search query are required")
	}
	idMatch := squirrel.Expr("lowerUTF8(target_id) = lowerUTF8(?)", query)
	if utf8.RuneCountInString(query) >= 2 {
		idMatch = squirrel.Expr("positionCaseInsensitiveUTF8(target_id, ?) > 0", query)
	}
	matches := squirrel.Or{idMatch}
	// Exact IDs outrank exact catalog names, then substrings, before LIMIT.
	exactNameSQL, exactNameArgs, err := (squirrel.Eq{"target_id": exactNameTargetIDs}).ToSql()
	if err != nil {
		return "", nil, fmt.Errorf("building exact name match: %w", err)
	}
	rankArgs := append([]any{query}, exactNameArgs...)
	rank := squirrel.Expr("multiIf(lowerUTF8(target_id) = lowerUTF8(?), 0, "+exactNameSQL+", 1, 2)", rankArgs...)
	if len(matchingTargetIDs) > 0 {
		matches = append(matches, squirrel.Eq{"target_id": matchingTargetIDs})
	}
	// Ranking depends only on target IDs. Cap candidates before reading and
	// resolving their storage-key metadata, using the organization/target prefix.
	candidates := sq.Select("target_id").Distinct().From("ai_detections").
		Where("organization_id = ?", orgID).Where(matches).
		OrderByClause(rank).OrderBy("target_id").Limit(20)
	// Match inventory semantics: resolve each storage key by write time, then
	// choose the category from the key with the latest sighting. Only metadata
	// is projected; storage-key evidence is used solely for grouping.
	resolved := sq.Select("target_id",
		"argMax(category, updated_at) AS resolved_category",
		"max(last_seen) AS resolved_last_seen").
		From("ai_detections").Where("organization_id = ?", orgID).
		Where(squirrel.Expr("target_id IN (?)", candidates)).
		GroupBy("organization_id", "target_id", "device_serial", "user_email", "signal") //nolint:glint // norawuseremailfilter: resolve exact storage keys, matching inventory before canonical identity folding
	sql, args, err := sq.Select("target_id", "argMax(resolved_category, resolved_last_seen) AS detected_category").
		FromSelect(resolved, "resolved_ai_detections").
		GroupBy("target_id").OrderByClause(rank).OrderBy("target_id").Limit(20).ToSql()
	if err != nil {
		return "", nil, fmt.Errorf("building ai detection search query: %w", err)
	}
	return sql, args, nil
}

// SearchAIDetections filters before grouping and caps results in ClickHouse.
// Catalog name matches are supplied as IDs, keeping names out of telemetry.
func (q *Queries) SearchAIDetections(ctx context.Context, orgID, query string, matchingTargetIDs, exactNameTargetIDs []string) ([]AIDetectionSearchRow, error) {
	sql, args, err := buildSearchAIDetectionsQuery(orgID, query, matchingTargetIDs, exactNameTargetIDs)
	if err != nil {
		return nil, err
	}
	rows, err := q.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("searching ai detection targets: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })
	result := []AIDetectionSearchRow{}
	for rows.Next() {
		var row AIDetectionSearchRow
		if err := rows.ScanStruct(&row); err != nil {
			return nil, fmt.Errorf("scanning ai detection search row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ai detection search rows: %w", err)
	}
	return result, nil
}
