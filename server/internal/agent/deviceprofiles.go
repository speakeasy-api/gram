package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// attachDeviceProfiles fills tool_config from the user-layer device config
// profiles whose rules match the polling person, when the organization has
// device config profiles turned on.
//
// Trouble loading the profiles fails the poll rather than leaving tool_config
// out: the device keeps its cached policy when a poll fails, but removes the
// settings it wrote when a successful poll omits them.
func (s *Service) attachDeviceProfiles(ctx context.Context, authCtx *contextvalues.AuthContext, principals []string, result *gen.GetPluginsResult) error {
	if !s.deviceProfilesEnabled(ctx, authCtx) {
		return nil
	}

	toolConfig, err := deviceprofiles.ToolConfig(ctx, s.db, authCtx.ActiveOrganizationID, principals, deviceprofiles.LayerUser)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error resolving device config profiles").LogError(ctx, s.logger)
	}
	if err := attachToolConfig(result, toolConfig); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error encoding device config profiles").LogError(ctx, s.logger)
	}
	return nil
}

// deviceProfilesEnabled evaluates FlagDeviceConfigProfiles from locally cached
// flag definitions only, because every device poll asks. It fails closed.
func (s *Service) deviceProfilesEnabled(ctx context.Context, authCtx *contextvalues.AuthContext) bool {
	if s.features == nil {
		return false
	}
	groups := feature.OrgProjectGroups(authCtx.OrganizationSlug, "")
	enabled, err := s.features.IsFlagEnabledLocal(ctx, feature.FlagDeviceConfigProfiles, authCtx.ActiveOrganizationID, groups, nil)
	if err != nil {
		s.logger.WarnContext(ctx, "evaluate device config profiles flag; serving no tool_config",
			attr.SlogError(err),
			attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		)
		return false
	}
	return enabled
}

// attachToolConfig sets tool_config and folds it into the policy etag. An
// empty map leaves both untouched, so organizations without profiles keep the
// etag they had before tool_config existed.
func attachToolConfig(result *gen.GetPluginsResult, toolConfig map[string]map[string]any) error {
	if len(toolConfig) == 0 {
		return nil
	}
	// json.Marshal sorts map keys, so equal settings always hash the same.
	encoded, err := json.Marshal(toolConfig)
	if err != nil {
		return fmt.Errorf("encode tool configuration for etag: %w", err)
	}
	result.ToolConfig = toolConfig
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "policy=%s\ntool_config=%s\n", result.Etag, encoded)
	result.Etag = hex.EncodeToString(hash.Sum(nil))
	return nil
}
