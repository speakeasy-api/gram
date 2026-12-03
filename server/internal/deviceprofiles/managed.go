package deviceprofiles

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The managed layer is written by the device helper, which refuses anything
// outside its allow-lists. The lists below mirror the helper's
// (core/managed/claude_settings.go in the device agent repository) so admins
// see a refusal when they save a profile instead of on every device. Keep
// them identical: a name the helper does not know fails on the device, and
// adding one needs a helper release.

// ManagedEnvAllowList is every environment variable a managed-layer profile
// may set, matching the helper's claudeEnvAllowed.
var ManagedEnvAllowList = []string{
	// Inference endpoint: provider selection.
	envUseBedrock,
	envUseVertex,
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH",
	"CLAUDE_CODE_SKIP_VERTEX_AUTH",
	// Inference endpoint: region, profile and project.
	envAWSRegion,
	envAWSProfile,
	envVertexRegion,
	envVertexProjectID,
	// Inference endpoint: models.
	envModel,
	envSmallFastModel,
	"ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL",
	// Inference endpoint: gateway and provider base URLs.
	envBaseURL,
	envBedrockBaseURL,
	envVertexBaseURL,
	// Behavior switches.
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CODE_MAX_OUTPUT_TOKENS",
	"DISABLE_AUTOUPDATER",
	"DISABLE_BUG_COMMAND",
	"DISABLE_COST_WARNINGS",
	"DISABLE_ERROR_REPORTING",
	"DISABLE_NON_ESSENTIAL_MODEL_CALLS",
	"DISABLE_PROMPT_CACHING",
	"DISABLE_TELEMETRY",
	"MAX_THINKING_TOKENS",
	"MAX_MCP_OUTPUT_TOKENS",
	"MCP_TIMEOUT",
	"MCP_TOOL_TIMEOUT",
	"BASH_DEFAULT_TIMEOUT_MS",
	"BASH_MAX_TIMEOUT_MS",
	"BASH_MAX_OUTPUT_LENGTH",
}

// managedEnvAllowedPrefixes are the families the helper admits by prefix:
// per-model Vertex AI region overrides.
var managedEnvAllowedPrefixes = []string{"VERTEX_REGION_"}

// managedEnvPrefixName is the shape the helper requires of a name admitted
// by prefix.
var managedEnvPrefixName = regexp.MustCompile(`^[A-Z0-9_]+$`)

// managedPermissionModes are the defaultMode values the helper accepts.
// bypassPermissions is refused: forcing every session to skip permission
// prompts is not something a profile decides.
var managedPermissionModes = []string{"default", "acceptEdits", "plan", "dontAsk"}

// managedPermissionListKeys are the permissions keys that hold rule lists.
var managedPermissionListKeys = []string{"allow", "ask", "deny", "additionalDirectories"}

const (
	// maxEnvValueBytes is the longest environment variable value the helper
	// writes. Model ids, regions and URLs are far shorter.
	maxEnvValueBytes = 2048

	// maxPermissionRules is the most entries the helper accepts in one
	// permissions list.
	maxPermissionRules = 512

	// maxPermissionRuleBytes is the longest single permissions entry the
	// helper accepts.
	maxPermissionRuleBytes = 1024

	// disableBypassPermissionsValue is the only value the helper accepts for
	// permissions.disableBypassPermissionsMode.
	disableBypassPermissionsValue = "disable"
)

func isManagedEnvAllowed(name string) bool {
	if slices.Contains(ManagedEnvAllowList, name) {
		return true
	}
	return slices.ContainsFunc(managedEnvAllowedPrefixes, func(prefix string) bool {
		return strings.HasPrefix(name, prefix) && len(name) > len(prefix) && managedEnvPrefixName.MatchString(name)
	})
}

// validatePlainString refuses control characters and values over limit
// bytes, as the helper does for every string it writes.
func validatePlainString(field string, value string, limit int) error {
	if len(value) > limit {
		return invalidf(field, "is longer than %d bytes", limit)
	}
	if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return invalidf(field, "contains a control character")
	}
	return nil
}

// validateManagedPermissions checks a managed-layer permissions object
// against the shapes the helper accepts.
func validateManagedPermissions(permissions map[string]any) error {
	for _, key := range slices.Sorted(maps.Keys(permissions)) {
		field := settingsPermissions + "." + key
		value := permissions[key]
		switch {
		case slices.Contains(managedPermissionListKeys, key):
			items, ok := value.([]any)
			if !ok {
				return invalidf(field, "must be an array of strings")
			}
			if len(items) > maxPermissionRules {
				return invalidf(field, "has more than %d entries", maxPermissionRules)
			}
			for i, item := range items {
				itemField := fmt.Sprintf("%s[%d]", field, i)
				rule, ok := item.(string)
				if !ok || rule == "" {
					return invalidf(itemField, "must be a non-empty string")
				}
				if err := validatePlainString(itemField, rule, maxPermissionRuleBytes); err != nil {
					return err
				}
			}
		case key == "defaultMode":
			mode, _ := value.(string)
			if !slices.Contains(managedPermissionModes, mode) {
				return invalidf(field, "must be one of %s in managed settings; bypassPermissions is not allowed", strings.Join(managedPermissionModes, ", "))
			}
		case key == "disableBypassPermissionsMode":
			if value != disableBypassPermissionsValue {
				return invalidf(field, "must be %q", disableBypassPermissionsValue)
			}
		default:
			return invalidf(field, "managed settings accept only allow, ask, deny, additionalDirectories, defaultMode and disableBypassPermissionsMode")
		}
	}
	return nil
}
