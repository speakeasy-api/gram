package plugins

import (
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// RecoveryObservabilityIntent resolves intent safe to persist in a fresh repository.
// Unlike the legacy delivery policy, tokens and name-only publication metadata
// cannot authorize generating new observability packages. Invalid means unknown.
func RecoveryObservabilityIntent(setting pgtype.Bool, connection repo.PluginGithubConnection) (pgtype.Bool, error) {
	if setting.Valid {
		return setting, nil
	}
	var state struct {
		Desired *bool `json:"observability_desired"`
		Absent  *bool `json:"hooks_verified_absent"`
	}
	if len(connection.PublishedHooksConfig) > 0 {
		if err := json.Unmarshal(connection.PublishedHooksConfig, &state); err != nil {
			return pgtype.Bool{Bool: false, Valid: false}, fmt.Errorf("decode recovery observability intent: %w", err)
		}
	}
	if state.Desired != nil {
		return pgtype.Bool{Bool: *state.Desired, Valid: true}, nil
	}
	if state.Absent != nil && *state.Absent {
		return pgtype.Bool{Bool: false, Valid: true}, nil
	}
	// A recorded hooks publication (including verified legacy publications) is
	// positive evidence. Version zero denotes a deferred, unpublished release.
	version := conv.FromPGTextOrEmpty[string](connection.PublishedHooksVersion)
	if version != "" && version != "0" {
		return pgtype.Bool{Bool: true, Valid: true}, nil
	}
	return pgtype.Bool{Bool: false, Valid: false}, nil
}
