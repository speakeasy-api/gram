package access

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

// SearchAIDetections is the bounded metadata-only Command K projection.
// It never loads full detection inventory or device/user evidence.
func (s *Service) SearchAIDetections(ctx context.Context, payload *gen.SearchAIDetectionsPayload) (*gen.SearchAIDetectionsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "missing auth context")
	}
	if err := s.requireLiveOrgAdminRead(ctx, ac); err != nil {
		return nil, err
	}
	query := strings.TrimSpace(payload.Q)
	if n := utf8.RuneCountInString(query); n < 1 || n > 128 {
		return nil, oops.E(oops.CodeBadRequest, nil, "search query must contain 1-128 characters")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	catalog, err := aitargets.LoadOrganizationList(ctx, agentrepo.New(s.db), ac.ActiveOrganizationID, s.aiCatalog.SnapshotFor(ctx))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load detection target names")
	}
	matchingIDs := []string{}
	exactNameIDs := []string{}
	exactOnly := utf8.RuneCountInString(query) == 1
	needle := strings.ToLower(query)
	for _, entry := range catalog.Entries {
		name, id := strings.ToLower(entry.DisplayName), strings.ToLower(entry.ID)
		if name == needle {
			exactNameIDs = append(exactNameIDs, entry.ID)
		}
		if name == needle || id == needle || (!exactOnly && (strings.Contains(name, needle) || strings.Contains(id, needle))) {
			matchingIDs = append(matchingIDs, entry.ID)
		}
	}
	rows, err := telemetryrepo.New(s.chReadConn).SearchAIDetections(ctx, ac.ActiveOrganizationID, query, matchingIDs, exactNameIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "search detection targets")
	}
	result := &gen.SearchAIDetectionsResult{Detections: []*gen.AIDetectionSearchItem{}}
	for _, row := range rows {
		item := &gen.AIDetectionSearchItem{TargetID: row.TargetID, DisplayName: row.TargetID, Category: row.Category}
		if entry, ok := catalog.Entry(row.TargetID); ok {
			item.DisplayName = entry.DisplayName
			item.Category = string(entry.Category)
		}
		result.Detections = append(result.Detections, item)
	}
	return result, nil
}
