package platformmcp

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var Onboarding = Type("PlatformMCPOnboarding", func() {
	Description("Platform MCP getting-started progress for the current user in the active organization, read from what exists now. Nothing about onboarding is stored. It contains no provider URLs, credentials or OAuth values.")
	Attribute("enabled", Boolean, "Whether the active organization has the Platform MCP product feature enabled.")
	Attribute("mcp_url", String, "Canonical Platform MCP endpoint URL supplied by the server.")
	Attribute("stage", String, "The first getting-started step that is not done yet, or complete. A member's only step is connecting; adding, setting up and sharing a server are administrator steps.", func() {
		Enum("connect", "add_server", "check_server", "share", "complete")
	})
	Attribute("connection_auth_state", String, "Authorization state of the current user's latest Platform MCP connection.", func() {
		Enum("not_connected", "active", "reauthorization_required")
	})
	Attribute("reauthorization_reason", String, "Why interactive Platform MCP authorization is required again.", func() {
		Enum("", "idle_expired", "authorization_expired", "refresh_invalidated", "authorization_changed", "revoked", "security_reset")
	})
	Attribute("server", OnboardingServer, "The newest enabled remote MCP server the current user can read. Reported to organization administrators only; absent for members and when there is none.")
	Attribute("server_set_up", Boolean, "Whether that server needs no more setup: the current user's latest check of it, however old, did not fail. False when there is no server.")
	Attribute("readiness_state", String, "The current user's latest readiness check of that server. Empty when it has not been checked.", func() {
		Enum("", "ready", "needs_provider_setup", "needs_gram_authorization", "needs_configuration", "auth_failed", "unreachable", "unsupported", "unauthorized", "guide_unavailable", "degraded")
	})
	Attribute("readiness_freshness", String, "Whether that readiness check is still current. Empty when it has not been checked.", func() {
		Enum("", "fresh", "stale", "unavailable")
	})
	Attribute("plugin", OnboardingPlugin, "A plugin that carries that server. Reported to organization administrators only; absent for members and when the server is in no plugin.")
	Attribute("organization_setup_complete", Boolean, "Whether any enabled MCP server in a project of the organization is in a plugin. Reported to organization administrators only; false for members.")
	Required("enabled", "mcp_url", "stage", "connection_auth_state", "reauthorization_reason", "server_set_up", "readiness_state", "readiness_freshness", "organization_setup_complete")
})

var OnboardingServer = Type("PlatformMCPOnboardingServer", func() {
	Description("An MCP server shown in Platform MCP getting-started progress.")
	Attribute("id", String, "The server's ID, for linking to it when it has no usable slug.")
	Attribute("project_slug", String, "Slug of the project that holds the server.")
	Attribute("project_name", String, "Display name of the project that holds the server.")
	Attribute("slug", String, "The server's slug.")
	Attribute("name", String, "The server's display name.")
	Required("id", "project_slug", "project_name", "slug", "name")
})

var OnboardingPlugin = Type("PlatformMCPOnboardingPlugin", func() {
	Description("A plugin that carries the MCP server shown in Platform MCP getting-started progress.")
	Attribute("slug", String, "The plugin's slug.")
	Attribute("name", String, "The plugin's display name.")
	Attribute("awaiting_manual_sync", Boolean, "Whether the plugin's auto sync is off and its changes wait for a manual sync, as its publication evidence reports. False when unknown.")
	Required("slug", "name", "awaiting_manual_sync")
})

var _ = Service("platformMcp", func() {
	Description("Session-authenticated getting-started progress for the organization-level Speakeasy Platform MCP.")
	Security(security.Session)
	shared.DeclareErrorResponses()
	Error(string(oops.CodeUnavailable), func() {
		Description(oops.CodeUnavailable.UserMessage())
		Fault()
	})
	HTTP(func() {
		shared.DeclareHTTPErrorResponses()
		Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() { ContentType("application/json") })
	})

	Method("getOnboarding", func() {
		Description("Get the current user's Platform MCP getting-started progress in the active organization, read from what exists now.")
		Payload(func() { security.SessionPayload() })
		Result(Onboarding)
		HTTP(func() {
			GET("/rpc/platformMcp.getOnboarding")
			security.SessionHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "getPlatformMCPOnboarding")
		Meta("openapi:extension:x-speakeasy-name-override", "getOnboarding")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "PlatformMCPOnboarding"}`)
	})
})
