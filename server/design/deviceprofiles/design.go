package deviceprofiles

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var Configuration = Type("DeviceProfileConfiguration", func() {
	Description("One typed configuration of a device profile. A profile holds at most one configuration of each type.")
	Required("type", "body")
	Attribute("type", String, "Configuration type.", func() {
		Enum("inference_endpoint", "hard_coded_config")
	})
	Attribute("body", MapOf(String, Any), "The configuration. inference_endpoint: provider (bedrock, vertex or gateway), region, aws_profile, vertex_project_id, models {main, fast} and base_url. hard_coded_config: Claude Code settings limited to the env and permissions keys; keys that run commands, credential variables and the variables an inference endpoint manages are refused.")
})

var Profile = Type("DeviceProfile", func() {
	Description("A named bundle of harness settings that rules assign to audiences.")
	Required("id", "name", "layer", "harnesses", "configurations", "rule_count", "created_at", "updated_at", "version")
	Attribute("id", String, "Profile ID.", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "Admin-facing name, unique in the organization.")
	Attribute("layer", String, "Where devices write the settings: user (the harness's user settings) or managed (its managed settings, which people cannot override).", func() {
		Enum("user", "managed")
	})
	Attribute("harnesses", ArrayOf(String), "Harnesses the profile configures.")
	Attribute("configurations", ArrayOf(Configuration), "The profile's typed configurations.")
	Attribute("rule_count", Int, "How many rules apply this profile.")
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("version", String, "Opaque version of the profile. Pass it as expected_version to updateProfile or deleteProfile to refuse the write if the profile changed since it was read.")
})

var ListProfilesResult = Type("ListDeviceProfilesResult", func() {
	Required("profiles")
	Attribute("profiles", ArrayOf(Profile), "The organization's profiles, by name.")
})

var RuleInput = Type("DeviceProfileRuleInput", func() {
	Description("One rule to save: the profile an audience receives.")
	Required("principal_urn", "profile_id")
	Attribute("principal_urn", String, "Audience, in plugin assignment form: email:<address>, user:<id>, role:<urn>, a directory group or attribute, or * for everyone.")
	Attribute("profile_id", String, "Profile the audience receives.", func() {
		Format(FormatUUID)
	})
})

var Rule = Type("DeviceProfileRule", func() {
	Description("One rule in the organization's ordered list.")
	Required("id", "position", "principal_urn", "profile_id", "profile_name")
	Attribute("id", String, "Rule ID.", func() {
		Format(FormatUUID)
	})
	Attribute("position", Int, "Place in the list, from 0 at the top. Higher rules win.")
	Attribute("principal_urn", String, "Audience the rule matches.")
	Attribute("profile_id", String, "Profile the rule applies.", func() {
		Format(FormatUUID)
	})
	Attribute("profile_name", String, "That profile's name.")
})

var Warning = Type("DeviceProfileRuleWarning", func() {
	Description("A problem with a rule. Warnings never block a save.")
	Required("kind", "rule_id", "position", "message")
	Attribute("kind", String, "Kind of problem. rule_contributes_nothing: higher rules override every value the rule sets for everyone it matches.", func() {
		Enum("rule_contributes_nothing")
	})
	Attribute("rule_id", String, "Rule the warning is about.", func() {
		Format(FormatUUID)
	})
	Attribute("position", Int, "That rule's place in the list.")
	Attribute("message", String, "What is wrong, for the admin.")
})

var RulesResult = Type("DeviceProfileRulesResult", func() {
	Required("rules", "warnings", "version")
	Attribute("rules", ArrayOf(Rule), "The organization's rules, top first.")
	Attribute("version", String, "Opaque version of the rule list. Pass it as expected_version to replaceRules to refuse the write if the list changed since it was read.")
	Attribute("warnings", ArrayOf(Warning), "Problems with the list.")
})

var ValueSource = Type("DeviceProfileValueSource", func() {
	Description("The rule and profile that set a resolved value.")
	Required("rule_id", "position", "principal_urn", "profile_id", "profile_name")
	Attribute("pointer", String, "JSON Pointer of the value: /env/<NAME> for an environment variable, /<key> for any other top-level key. Omitted when the source describes a whole rule.")
	Attribute("rule_id", String, func() {
		Format(FormatUUID)
	})
	Attribute("position", Int, "The rule's place in the list.")
	Attribute("principal_urn", String, "The rule's audience.")
	Attribute("profile_id", String, func() {
		Format(FormatUUID)
	})
	Attribute("profile_name", String)
})

var Resolution = Type("DeviceProfileResolution", func() {
	Description("The settings one harness receives at one layer.")
	Required("harness", "layer", "settings", "provenance", "overridden_rules")
	Attribute("harness", String, "Harness the settings are for.")
	Attribute("layer", String, "Settings layer.", func() {
		Enum("user", "managed")
	})
	Attribute("settings", MapOf(String, Any), "The merged settings, as the device receives them.")
	Attribute("provenance", ArrayOf(ValueSource), "Where each resolved value came from, by pointer.")
	Attribute("overridden_rules", ArrayOf(ValueSource), "Rules that match this person but whose every value higher rules override.")
})

var CheckPersonResult = Type("CheckDeviceProfilePersonResult", func() {
	Required("email", "resolutions")
	Attribute("email", String, "The person checked.")
	Attribute("resolutions", ArrayOf(Resolution), "Resolved settings for each harness and layer that a matching rule configures.")
})

func profileFields() {
	Attribute("name", String, "Admin-facing name, unique in the organization.")
	Attribute("layer", String, "Where devices write the settings.", func() {
		Enum("user", "managed")
	})
	Attribute("harnesses", ArrayOf(String), "Harnesses the profile configures. Supported: claude_code.")
	Attribute("configurations", ArrayOf(Configuration), "Typed configurations, at most one of each type.")
}

var _ = Service("deviceProfiles", func() {
	Description("Manage device config profiles: what each harness gets on managed devices, and the ordered rules that assign profiles to audiences.")

	Security(security.ByKey, func() {
		Scope("consumer")
	})
	Security(security.Session)

	shared.DeclareErrorResponses()

	Method("listProfiles", func() {
		Description("List the organization's device profiles. Requires org:read.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
		})

		Result(ListProfilesResult)

		HTTP(func() {
			GET("/rpc/deviceProfiles.listProfiles")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listDeviceProfiles")
		Meta("openapi:extension:x-speakeasy-name-override", "listProfiles")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeviceProfiles"}`)
	})

	Method("getProfile", func() {
		Description("Get one device profile. Requires org:read.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			Attribute("id", String, "Profile ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(Profile)

		HTTP(func() {
			GET("/rpc/deviceProfiles.getProfile")
			Param("id")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getDeviceProfile")
		Meta("openapi:extension:x-speakeasy-name-override", "getProfile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeviceProfile"}`)
	})

	Method("createProfile", func() {
		Description("Create a device profile. Requires org:admin.")

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			profileFields()
			Required("name", "layer", "harnesses", "configurations")
		})

		Result(Profile)

		HTTP(func() {
			POST("/rpc/deviceProfiles.createProfile")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createDeviceProfile")
		Meta("openapi:extension:x-speakeasy-name-override", "createProfile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateDeviceProfile"}`)
	})

	Method("updateProfile", func() {
		Description("Replace a device profile's name, layer, harnesses and configurations. Requires org:admin.")

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			Attribute("id", String, "Profile ID.", func() {
				Format(FormatUUID)
			})
			profileFields()
			Attribute("expected_version", String, "The version the caller read. When set, a profile that changed since is refused with a conflict.")
			Required("id", "name", "layer", "harnesses", "configurations")
		})

		Result(Profile)

		HTTP(func() {
			POST("/rpc/deviceProfiles.updateProfile")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateDeviceProfile")
		Meta("openapi:extension:x-speakeasy-name-override", "updateProfile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateDeviceProfile"}`)
	})

	Method("deleteProfile", func() {
		Description("Delete a device profile. Refused while any rule applies it. Requires org:admin.")

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			Attribute("id", String, "Profile ID.", func() {
				Format(FormatUUID)
			})
			Attribute("expected_version", String, "The version the caller read. When set, a profile that changed since is refused with a conflict.")
			Required("id")
		})

		HTTP(func() {
			DELETE("/rpc/deviceProfiles.deleteProfile")
			Param("id")
			Param("expected_version")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "deleteDeviceProfile")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteProfile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteDeviceProfile"}`)
	})

	Method("listRules", func() {
		Description("List the organization's device profile rules, top first, with warnings. Requires org:read.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
		})

		Result(RulesResult)

		HTTP(func() {
			GET("/rpc/deviceProfiles.listRules")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listDeviceProfileRules")
		Meta("openapi:extension:x-speakeasy-name-override", "listRules")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeviceProfileRules"}`)
	})

	Method("replaceRules", func() {
		Description("Replace the organization's whole rule list. Rules apply top first: a higher rule's top-level setting replaces a lower rule's, and env is combined per variable, except that the highest inference endpoint for each harness and layer is taken whole and lower inference endpoints contribute nothing. Reorder by sending the list in its new order. Requires org:admin.")

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			Attribute("rules", ArrayOf(RuleInput), "The new list, top first. A rule whose audience is already in the stored list is kept as is, even if that audience no longer resolves, so stale rules can be reordered or removed.")
			Attribute("expected_version", String, "The version the caller read. When set, a list that changed since is refused with a conflict.")
			Required("rules")
		})

		Result(RulesResult)

		HTTP(func() {
			POST("/rpc/deviceProfiles.replaceRules")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "replaceDeviceProfileRules")
		Meta("openapi:extension:x-speakeasy-name-override", "replaceRules")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ReplaceDeviceProfileRules"}`)
	})

	Method("checkPerson", func() {
		Description("Preview the settings the organization's rules select for a person, for each harness and layer: where each value comes from, and which matching rules contribute nothing. It evaluates the rules only and does not confirm that the person's devices receive the settings. Requires org:admin.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			Attribute("email", String, "The person's email address.", func() {
				Format(FormatEmail)
			})
			Required("email")
		})

		Result(CheckPersonResult)

		HTTP(func() {
			GET("/rpc/deviceProfiles.checkPerson")
			Param("email")
			security.ByKeyHeader()
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "checkDeviceProfilePerson")
		Meta("openapi:extension:x-speakeasy-name-override", "checkPerson")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeviceProfilePersonCheck"}`)
	})
})
