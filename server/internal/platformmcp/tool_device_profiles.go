//nolint:exhaustruct_v5 // MCP manifests intentionally rely on optional zero values.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	operationListDeviceProfiles       = "list_device_profiles"
	operationGetDeviceProfile         = "get_device_profile"
	operationSaveDeviceProfile        = "save_device_profile"
	operationDeleteDeviceProfile      = "delete_device_profile"
	operationGetDeviceProfileRules    = "get_device_profile_rules"
	operationSetDeviceProfileRules    = "set_device_profile_rules"
	operationCheckDeviceProfilePerson = "check_device_profile_person"
)

var (
	deviceProfilesReadMeta  = ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: externalOnly, ProjectScope: ProjectScopeNone, DiscoveryScopes: discoveryOrgRead}
	deviceProfilesAdminMeta = ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: externalOnly, ProjectScope: ProjectScopeNone}
)

const deviceProfilesModel = "Device config profiles decide what each harness gets on the organization's managed devices: where Claude Code sends model requests and Claude Code settings such as permissions. A profile has a name, a layer (user writes the harness's user settings, which people can change; managed writes its managed settings, which they cannot override), the harnesses it configures (claude_code) and typed configurations: inference_endpoint and hard_coded_config, at most one of each. Rules are one ordered list per organization, each giving an audience a profile. Every rule that matches a person applies, merged from the top: a higher rule's top-level setting replaces a lower rule's, and env is combined variable by variable, the higher rule winning a variable both set. The inference endpoint is chosen whole: for each harness and layer, the highest matching rule whose profile has one supplies every inference setting, and lower rules' inference endpoints contribute nothing."

const deviceProfileWriteSafeguards = " Show the user the exact change and ask them to confirm it, then call with confirmed:true. Without confirmed:true nothing changes. Organization administrators only; external users only."

func registerDeviceProfileTools(reg *Registrar, service *DeviceProfilesService) {
	var logger *slog.Logger
	if service.valid() {
		logger = service.logger
	}

	addTool(reg, &mcp.Tool{
		Name:        operationListDeviceProfiles,
		Title:       "List Device Profiles",
		Description: deviceProfilesModel + " List the organization's profiles with their layer, harnesses, configurations, how many rules apply each, and the version a write must pass as expected_version. Requires org:read.",
		Annotations: readOnlyAnnotations(),
	}, deviceProfilesReadMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input ListDeviceProfilesInput) (*mcp.CallToolResult, ListDeviceProfilesOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (ListDeviceProfilesOutput, error) {
			return service.ListProfiles(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:        operationGetDeviceProfile,
		Title:       "Read a Device Profile",
		Description: "Read one device profile by id: its name, layer, harnesses, configurations, rule count and version. Read it immediately before save_device_profile or delete_device_profile and pass its version as expected_version. Requires org:read.",
		Annotations: readOnlyAnnotations(),
	}, deviceProfilesReadMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input GetDeviceProfileInput) (*mcp.CallToolResult, DeviceProfileView, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (DeviceProfileView, error) {
			return service.GetProfile(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:  operationSaveDeviceProfile,
		Title: "Save a Device Profile",
		Description: "Create a device profile when profile_id is omitted, or replace the named profile's name, layer, harnesses and configurations. " +
			"inference_endpoint sets where Claude Code sends model requests: provider bedrock (region, aws_profile), vertex (region, vertex_project_id) or gateway (base_url), and optionally models.main and models.fast. It holds no credentials. " +
			"hard_coded_config is Claude Code settings limited to the env and permissions keys; it is not meant for credentials or other sensitive values. It is refused when it sets a key that runs a command (apiKeyHelper, awsAuthRefresh, awsCredentialExport, gcpAuthRefresh, hooks, statusLine, otelHeadersHelper), a credential variable, or a variable the inference endpoint manages; the refusal's reason names the field, so tell the user that reason as given. " +
			"Devices receive profiles only once device config profiles are turned on for the organization; until then a save changes what Check a person shows, not any device. When they are on, replacing a profile changes the settings of everyone its rules match at their next check-in. Pass the version get_device_profile returned as expected_version; a profile changed since then is refused as conflict." + deviceProfileWriteSafeguards,
		Annotations: writeAnnotations(true, false, false),
	}, deviceProfilesAdminMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input SaveDeviceProfileInput) (*mcp.CallToolResult, DeviceProfileWriteOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (DeviceProfileWriteOutput, error) {
			return service.SaveProfile(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:        operationDeleteDeviceProfile,
		Title:       "Delete a Device Profile",
		Description: "Delete a device profile that no rule applies. A profile still used by a rule is refused as conflict: remove its rules with set_device_profile_rules first. Pass the version get_device_profile returned as expected_version." + deviceProfileWriteSafeguards,
		Annotations: writeAnnotations(true, true, false),
	}, deviceProfilesAdminMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input DeleteDeviceProfileInput) (*mcp.CallToolResult, DeleteDeviceProfileOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (DeleteDeviceProfileOutput, error) {
			return service.DeleteProfile(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:        operationGetDeviceProfileRules,
		Title:       "Read Device Profile Rules",
		Description: deviceProfilesModel + " Read the organization's rules top first (position 0 is the top), each with its audience as a principal URN and its profile, plus warnings such as rule_contributes_nothing, and the version set_device_profile_rules must pass as expected_version. Requires org:read.",
		Annotations: readOnlyAnnotations(),
	}, deviceProfilesReadMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input GetDeviceProfileRulesInput) (*mcp.CallToolResult, DeviceProfileRulesOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (DeviceProfileRulesOutput, error) {
			return service.GetRules(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:  operationSetDeviceProfileRules,
		Title: "Set Device Profile Rules",
		Description: "Replace the organization's whole ordered rule list: add, remove and reorder rules by sending the complete list, top first. Read it with get_device_profile_rules first and pass its version as expected_version; a list changed since then is refused as conflict. " +
			"Audiences are principal URNs as plugin assignments name them: email:<address>, user:<id>, role:<urn>, a directory group or attribute, or * for everyone, usually the last rule. " +
			"The result is the saved list with its warnings. Tell the user each warning's message as given: rule_contributes_nothing means higher rules override every value that rule sets for everyone it matches. Warnings never block the save." + deviceProfileWriteSafeguards,
		Annotations: writeAnnotations(true, true, false),
	}, deviceProfilesAdminMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input SetDeviceProfileRulesInput) (*mcp.CallToolResult, DeviceProfileRulesOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (DeviceProfileRulesOutput, error) {
			return service.SetRules(ctx, principal, input)
		})
	})
	addTool(reg, &mcp.Tool{
		Name:        operationCheckDeviceProfilePerson,
		Title:       "Check a Person's Device Profiles",
		Description: "Preview the organization's matching device profile policy for one person, for each harness and layer: the merged settings, which rule and profile set each value (by JSON Pointer, such as /env/AWS_REGION), and the matching rules that contribute nothing. A person no rule matches gets no resolutions. This does not verify device delivery: devices receive profiles only once device config profiles are turned on for the organization. Organization administrators only; external users only.",
		Annotations: readOnlyAnnotations(),
	}, deviceProfilesAdminMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input CheckDeviceProfilePersonInput) (*mcp.CallToolResult, CheckDeviceProfilePersonOutput, error) {
		return principalToolCall(ctx, deviceProfilesToolResult(ctx, logger), func(principal Principal) (CheckDeviceProfilePersonOutput, error) {
			return service.CheckPerson(ctx, principal, input)
		})
	})
}

type deviceProfileRefusal struct {
	Code    string `json:"code"`
	Feature string `json:"feature"`
	// Reason is the management API's own explanation, passed through
	// verbatim, such as which variable a hard coded config may not set.
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message"`
}

func deviceProfilesToolResult(ctx context.Context, logger *slog.Logger) func(error) (*mcp.CallToolResult, bool) {
	return func(err error) (*mcp.CallToolResult, bool) {
		if result, ok := externalAuthorizationToolResult(err); ok {
			return result, true
		}
		refusal := deviceProfileRefusal{Code: unavailableCode, Feature: deviceProfilesFeature, Reason: "", Message: "Device profiles are temporarily unavailable. Try again shortly."}
		shareable, isShareable := errors.AsType[*oops.ShareableError](err)
		switch {
		case errors.Is(err, errDeviceProfileConfirmationRequired):
			refusal.Code, refusal.Message = "confirmation_required", "Nothing was changed. Show the user the exact change, ask them to confirm it, then retry with confirmed: true."
		case errors.Is(err, errDeviceProfileInvalid):
			refusal.Code, refusal.Reason, refusal.Message = "invalid_request", err.Error(), "Correct what the reason names and retry."
		case errors.Is(err, ErrForbidden):
			refusal.Code, refusal.Message = "permission_denied", "An authorized external user of this organization is required."
		case isShareable && (shareable.Code == oops.CodeBadRequest || shareable.Code == oops.CodeInvalid):
			refusal.Code, refusal.Reason, refusal.Message = "invalid_request", shareable.Error(), "Nothing was saved. Tell the user the reason as given, correct that field and retry."
		case isShareable && shareable.Code == oops.CodeConflict:
			refusal.Code, refusal.Reason, refusal.Message = "conflict", shareable.Error(), "Nothing was changed. Tell the user the reason as given."
		case isShareable && (shareable.Code == oops.CodeForbidden || shareable.Code == oops.CodeUnauthorized):
			refusal.Code, refusal.Message = "permission_denied", "Only organization administrators can change device profiles or check a person."
		case isShareable && shareable.Code == oops.CodeNotFound:
			refusal.Code, refusal.Message = "not_found", "No device profile in this organization has that id. Use an id list_device_profiles returns."
		case errors.Is(err, ErrUnavailable):
		default:
			if result, ok := operationBudgetToolResult(err); ok {
				return result, true
			}
			if logger != nil {
				logger.ErrorContext(ctx, "platform mcp device profiles call failed", attr.SlogError(err))
			}
		}
		data, marshalErr := json.Marshal(refusal)
		if marshalErr != nil {
			return nil, false
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}, IsError: true}, true
	}
}
