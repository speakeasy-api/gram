package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminAPIKeyRevocationRequest = Type("AdminAPIKeyRevocationRequest", func() {
	Description("Names the live API keys a staff revocation applies to.")
	Required("scope", "values")

	Attribute("scope", String, "key matches one key by ID or full key value; project matches every key bound to any of the project IDs; organization matches every key in any of the organizations, each named by ID or slug.", func() {
		Enum("key", "project", "organization")
	})
	Attribute("values", ArrayOf(String, func() {
		MinLength(1)
		MaxLength(512)
	}), "For key, exactly one key ID or full key. For project, project IDs. For organization, organization IDs or slugs. At most 100.", func() {
		MinLength(1)
		MaxLength(100)
	})
})

var AdminAPIKeyRevocationTarget = Type("AdminAPIKeyRevocationTarget", func() {
	Description("A project or organization a staff API key revocation can name.")
	Required("id", "name", "slug", "organization_id", "organization_name", "organization_slug", "internal", "live_key_count")

	Attribute("id", String, "Project ID or organization ID, matching the search scope.")
	Attribute("name", String, "Project or organization name.")
	Attribute("slug", String, "Project or organization slug.")
	Attribute("organization_id", String, "Organization that owns the project, or the organization itself.")
	Attribute("organization_name", String, "Name of that organization.")
	Attribute("organization_slug", String, "Slug of that organization.")
	Attribute("internal", Boolean, "True when that organization is the deployment's Speakeasy staff organization.")
	Attribute("live_key_count", Int64, "Live API keys a revocation of this target would match: not revoked and not expired.")
})

var AdminAPIKeyRevocationTargets = Type("AdminAPIKeyRevocationTargets", func() {
	Description("Projects or organizations matching a staff API key revocation search.")
	Required("targets")

	Attribute("targets", ArrayOf(AdminAPIKeyRevocationTarget), "Matching targets. Organizations: an exact ID match first, then an exact slug match, then by name. Projects: an exact ID match first, then by organization name, then project name. The limit applies after ordering.")
})

var AdminRevocableAPIKey = Type("AdminRevocableAPIKey", func() {
	Description("A live API key a staff revocation names. The secret is never returned.")
	Required("id", "organization_id", "organization_internal", "name", "key_prefix", "scopes", "kind", "created_at")

	Attribute("id", String, "API key ID.")
	Attribute("organization_id", String, "Organization that owns the key.")
	Attribute("organization_internal", Boolean, "Whether the owning organization is the configured Speakeasy staff organization.")
	Attribute("project_id", String, "Project the key is bound to, if any.")
	Attribute("project_name", String, "Name of the bound project.")
	Attribute("project_slug", String, "Slug of the bound project.")
	Attribute("name", String, "Key name.")
	Attribute("key_prefix", String, "Displayed key prefix.")
	Attribute("scopes", ArrayOf(String), "Transport scopes the key carries.")
	Attribute("kind", String, "legacy for an ordinary key, agent for an agent principal key.", func() {
		Enum("legacy", "agent")
	})
	Attribute("litellm_instance_name", String, "The live LiteLLM instance this key belongs to, if any. Revoking the key retires that instance; the customer creates a replacement instance rather than rotating this one.")
	Attribute("created_by_email", String, "Email of the user who created the key.")
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("last_accessed_at", String, func() { Format(FormatDateTime) })
	Attribute("expires_at", String, func() { Format(FormatDateTime) })
})

var AdminAPIKeyRevocationPreview = Type("AdminAPIKeyRevocationPreview", func() {
	Description("The live API keys a staff revocation would revoke.")
	Required("keys")

	Attribute("keys", ArrayOf(AdminRevocableAPIKey), "Matching live keys.")
})

var AdminAPIKeyRevocationResult = Type("AdminAPIKeyRevocationResult", func() {
	Description("The API keys a staff revocation revoked. They stopped authenticating when the revocation committed.")
	Required("revoked_count", "revoked_keys")

	Attribute("revoked_count", Int, "Number of keys revoked.")
	Attribute("revoked_keys", ArrayOf(AdminRevocableAPIKey), "Keys revoked.")
})

func apiKeyRevocationMethods() {
	Method("searchAPIKeyRevocationTargets", func() {
		Description("Searches the projects or organizations a staff API key revocation can name, by name or slug substring or by exact ID, with each one's live key count and whether it belongs to the Speakeasy staff organization.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("scope")
			Attribute("scope", String, "project searches projects; organization searches organizations.", func() {
				Enum("project", "organization")
			})
			Attribute("q", String, "Search term: a name or slug substring, or an exact ID. A term matches every target, including targets with no live keys. Omitted, empty or whitespace-only, the call browses instead: it lists only targets that hold at least one live key. Projects are ordered by organization name, then project name; organizations by name. The limit applies after ordering.", func() {
				MaxLength(200)
			})
			Attribute("limit", Int, "Maximum targets to return.", func() {
				Minimum(1)
				Maximum(50)
				Default(20)
			})
		})

		Result(AdminAPIKeyRevocationTargets)

		HTTP(func() {
			GET("/admin/apiKeys.revocationTargets")
			Param("scope")
			Param("q")
			Param("limit")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminSearchAPIKeyRevocationTargets")
		Meta("openapi:extension:x-speakeasy-name-override", "searchAPIKeyRevocationTargets")
	})

	Method("previewAPIKeyRevocation", func() {
		Description("Lists the live API keys matching one key, every key in some projects, or every key in some organizations, for review before revokeAPIKeys. A POST so a full key value never lands in a URL or access log.")

		Payload(func() {
			Meta("openapi:typename", "PreviewAPIKeyRevocationRequestBody")
			security.AdminAuthPayload()
			Extend(AdminAPIKeyRevocationRequest)
		})

		Result(AdminAPIKeyRevocationPreview)

		HTTP(func() {
			POST("/admin/apiKeys.revocationPreview")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminPreviewAPIKeyRevocation")
		Meta("openapi:extension:x-speakeasy-name-override", "previewAPIKeyRevocation")
	})

	Method("revokeAPIKeys", func() {
		Description("Revokes the API keys the operator selected from a preview of a target (one key, every key in some projects, or every key in some organizations): soft-deletes each selected key, removes its policy grants, retires any LiteLLM instance whose key it revokes, and writes audit entries naming the staff operator. Keys the target matches but the operator did not select stay untouched. Answers 409 and revokes nothing when any selected key is no longer live or no longer matches the target.")

		Payload(func() {
			Meta("openapi:typename", "RevokeAPIKeysRequestBody")
			security.AdminAuthPayload()
			Extend(AdminAPIKeyRevocationRequest)
			Required("key_ids")

			Attribute("key_ids", ArrayOf(String), "IDs of the keys to revoke, chosen from what previewAPIKeyRevocation returned. Each must still be live and match the target; otherwise the request fails with a conflict and revokes nothing.", func() {
				MinLength(1)
				MaxLength(5000)
			})
		})

		Result(AdminAPIKeyRevocationResult)

		HTTP(func() {
			POST("/admin/apiKeys.revoke")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminRevokeAPIKeys")
		Meta("openapi:extension:x-speakeasy-name-override", "revokeAPIKeys")
	})
}
