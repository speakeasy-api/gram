package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// errUndecidedDeviceProfilesFlag fails a poll whose flag the cached
// definitions cannot decide.
var errUndecidedDeviceProfilesFlag = errors.New("device config profiles flag cannot be decided from cached definitions")

// attachDeviceProfiles fills tool_config and managed_tool_config from the
// device config profiles whose rules match the polling person, when the
// organization has device config profiles turned on.
//
// Trouble loading the profiles fails the poll rather than leaving either
// field out: the device keeps its cached policy when a poll fails, but
// removes the settings it wrote when a successful poll omits them. For the
// same reason a flag that errors or cannot be decided from the cached
// definitions (not loaded yet, missing, inconclusive) fails the poll when
// the person has settings to lose; with none, the poll goes on as if the
// flag were off.
func (s *Service) attachDeviceProfiles(ctx context.Context, authCtx *contextvalues.AuthContext, principals []string, result *gen.GetPluginsResult) error {
	evaluation, flagErr := feature.EvaluateFlagLocal(ctx, s.features, feature.FlagDeviceConfigProfiles, authCtx.ActiveOrganizationID, feature.OrgProjectGroups(authCtx.OrganizationSlug, ""), nil)
	if flagErr == nil && evaluation == feature.EvaluationDisabled {
		return nil
	}

	configs, err := deviceprofiles.ToolConfig(ctx, s.db, authCtx.ActiveOrganizationID, principals)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error resolving device config profiles").LogError(ctx, s.logger)
	}
	if flagErr != nil || evaluation != feature.EvaluationEnabled {
		if len(configs.User) == 0 && len(configs.Managed) == 0 {
			return nil
		}
		if flagErr != nil {
			return oops.E(oops.CodeUnexpected, flagErr, "error evaluating the device config profiles flag").LogError(ctx, s.logger)
		}
		// Expected briefly after a restart, before flag definitions load, so
		// a warning rather than an error.
		return oops.E(oops.CodeUnexpected, errUndecidedDeviceProfilesFlag, "device config profiles flag is undecided").LogWarn(ctx, s.logger, attr.SlogOrganizationID(authCtx.ActiveOrganizationID))
	}
	if err := attachToolConfig(result, configs.User); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error encoding device config profiles").LogError(ctx, s.logger)
	}
	if err := attachManagedToolConfig(result, configs.Managed); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error encoding managed device config profiles").LogError(ctx, s.logger)
	}
	return nil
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
