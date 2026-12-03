package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// attachDeviceProfiles fills tool_config and managed_tool_config from the
// device config profiles whose rules match the polling person, when the
// organization has device config profiles turned on.
//
// Trouble loading the profiles fails the poll rather than leaving either
// field out: the device keeps its cached policy when a poll fails, but
// removes the settings it wrote when a successful poll omits them. For the
// same reason a flag evaluation error fails the poll when the person has
// settings to lose; with none, the poll goes on as if the flag were off.
func (s *Service) attachDeviceProfiles(ctx context.Context, authCtx *contextvalues.AuthContext, principals []string, result *gen.GetPluginsResult) error {
	enabled, flagErr := s.deviceProfilesEnabled(ctx, authCtx)
	if flagErr == nil && !enabled {
		return nil
	}

	configs, err := deviceprofiles.ToolConfig(ctx, s.db, authCtx.ActiveOrganizationID, principals)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error resolving device config profiles").LogError(ctx, s.logger)
	}
	if flagErr != nil {
		if len(configs.User) == 0 && len(configs.Managed) == 0 {
			return nil
		}
		return oops.E(oops.CodeUnexpected, flagErr, "error evaluating the device config profiles flag").LogError(ctx, s.logger)
	}
	if err := attachToolConfig(result, configs.User); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error encoding device config profiles").LogError(ctx, s.logger)
	}
	if err := attachManagedToolConfig(result, configs.Managed); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error encoding managed device config profiles").LogError(ctx, s.logger)
	}
	return nil
}

// deviceProfilesEnabled evaluates FlagDeviceConfigProfiles from locally cached
// flag definitions only, because every device poll asks. A missing flag or
// an undecidable condition reads as off.
func (s *Service) deviceProfilesEnabled(ctx context.Context, authCtx *contextvalues.AuthContext) (bool, error) {
	if s.features == nil {
		return false, nil
	}
	groups := feature.OrgProjectGroups(authCtx.OrganizationSlug, "")
	enabled, err := s.features.IsFlagEnabledLocal(ctx, feature.FlagDeviceConfigProfiles, authCtx.ActiveOrganizationID, groups, nil)
	if err != nil {
		return false, fmt.Errorf("evaluate device config profiles flag: %w", err)
	}
	return enabled, nil
}

// attachToolConfig sets tool_config and folds it into the policy etag. An
// empty map leaves both untouched, so organizations without profiles keep the
// etag they had before tool_config existed.
func attachToolConfig(result *gen.GetPluginsResult, toolConfig map[string]map[string]any) error {
	if len(toolConfig) == 0 {
		return nil
	}
	if err := foldToolConfigETag(result, "tool_config", toolConfig); err != nil {
		return err
	}
	result.ToolConfig = toolConfig
	return nil
}

// attachManagedToolConfig sets managed_tool_config and folds it into the
// policy etag, leaving both untouched when the map is empty.
func attachManagedToolConfig(result *gen.GetPluginsResult, toolConfig map[string]map[string]any) error {
	if len(toolConfig) == 0 {
		return nil
	}
	if err := foldToolConfigETag(result, "managed_tool_config", toolConfig); err != nil {
		return err
	}
	result.ManagedToolConfig = toolConfig
	return nil
}

// foldToolConfigETag hashes one tool configuration field into the policy
// etag under its field name, so moving the same settings between layers
// changes the etag.
func foldToolConfigETag(result *gen.GetPluginsResult, field string, toolConfig map[string]map[string]any) error {
	// json.Marshal sorts map keys, so equal settings always hash the same.
	encoded, err := json.Marshal(toolConfig)
	if err != nil {
		return fmt.Errorf("encode %s for etag: %w", field, err)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "policy=%s\n%s=%s\n", result.Etag, field, encoded)
	result.Etag = hex.EncodeToString(hash.Sum(nil))
	return nil
}
